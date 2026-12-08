package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/probe"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/test/claude-live/internal/bindingfix"
)

// Repair 6: no-hook startup proof is narrow and never overrides agent proof.
func TestClaudeLivePaneExit(t *testing.T) {
	for _, mode := range []string{"exact", "missing-cause", "other-cause", "no-token", "ordinary", "native", "other-agent", "partial-pane", "reused-pane", "live-agent", "partial-agent"} {
		t.Run(mode, func(t *testing.T) {
			pid, start, stop := bindingfix.Child(t)
			o := Owned{Agent: "codex", AllowPaneExit: true, LaunchToken: "0123456789abcdef", PanePID: pid, PaneStart: start, EndCause: "process_exited"}
			if gone, err := OwnedProcessGone(o); gone || err != nil {
				t.Fatalf("live pane was accepted as exited: gone=%t err=%v", gone, err)
			}
			stop()
			switch mode {
			case "missing-cause":
				o.EndCause = ""
			case "other-cause":
				o.EndCause = "replaced"
			case "no-token":
				o.LaunchToken = ""
			case "ordinary":
				o.AllowPaneExit = false
			case "native":
				o.Native = true
			case "other-agent":
				o.Agent = "claude"
			case "partial-pane":
				o.PaneStart = ""
			case "reused-pane":
				o.PanePID = os.Getpid()
				o.PaneStart = "not-the-current-start"
			case "live-agent":
				o.PID, o.ProcessStart, _ = bindingfix.Child(t)
			case "partial-agent":
				o.PID = os.Getpid()
			}
			gone, err := OwnedProcessGone(o)
			if mode == "exact" {
				if !gone || err != nil {
					t.Fatalf("exact stopped/reaped pane refused: gone=%t err=%v", gone, err)
				}
			} else if gone || mode != "live-agent" && err == nil {
				t.Fatalf("unproved pane fallback accepted (%s): gone=%t err=%v", mode, gone, err)
			}
		})
	}
}

func TestClaudeLivePaneBinding(t *testing.T) {
	for _, mode := range []string{"exact", "agent-cleared", "agent-changed", "pane-cleared", "pane-changed", "token", "socket", "cause-token", "cause-instance", "fill-start"} {
		t.Run(mode, func(t *testing.T) {
			r, _ := runnerFixture(t)
			o, _ := seedStopOwner(t, r)
			r.Manifest.Owned[0].AllowPaneExit = true
			s, err := r.Observe(context.Background(), o.InstanceID)
			if err != nil || Number(s.Tables["spawns"][0], "pane_pid") != int64(o.PID) {
				t.Fatalf("opt-in observation omitted pane columns: %+v err=%v", s, err)
			}
			if err := r.BindOwned(s); err != nil {
				t.Fatal(err)
			}
			row := s.Tables["spawns"][0]
			for _, launch := range s.Tables["launches"] {
				launch["end_cause"] = "process_exited"
				if mode == "cause-token" {
					launch["launch_token"] = "foreign"
				}
				if mode == "cause-instance" {
					launch["instance_id"] = "foreign"
				}
			}
			switch mode {
			case "agent-cleared":
				row["pid"], row["proc_starttime"] = nil, nil
			case "agent-changed":
				row["pid"] = int64(o.PID + 1)
			case "pane-cleared":
				row["pane_pid"], row["pane_starttime"] = nil, nil
			case "pane-changed":
				row["pane_starttime"] = "different"
			case "token":
				row["launch_token"] = "foreign"
			case "socket":
				row["tmux_socket"] = "foreign"
			case "fill-start":
				r.Manifest.Owned[0].ProcessStart, r.Manifest.Owned[0].PaneStart = "", ""
			}
			err = r.BindOwned(s)
			valid := mode == "exact" || mode == "fill-start" || strings.HasPrefix(mode, "cause-")
			if (err == nil) != valid {
				t.Fatalf("binding (%s) err=%v", mode, err)
			}
			if valid {
				bound := r.Manifest.Owned[0]
				wantCause := "process_exited"
				if strings.HasPrefix(mode, "cause-") {
					wantCause = ""
				}
				if bound.PanePID != o.PID || bound.PaneStart != o.ProcessStart || bound.ProcessStart != o.ProcessStart || bound.EndCause != wantCause {
					t.Fatalf("pane/agent/cause incorrectly bound: %+v", bound)
				}
			}
		})
	}
}

func TestClaudeLivePaneProcRead(t *testing.T) {
	for _, mode := range []string{"missing", "ESRCH", "EACCES", "malformed", "short", "reused", "alive", "zombie", "exited"} {
		t.Run(mode, func(t *testing.T) {
			fields := append([]string{"S"}, make([]string, 18)...)
			for n := 1; n < len(fields); n++ {
				fields[n] = "0"
			}
			fields = append(fields, "987")
			if mode == "reused" {
				fields[19] = "988"
			}
			if mode == "zombie" || mode == "exited" {
				fields[0] = map[string]string{"zombie": "Z", "exited": "X"}[mode]
			}
			gone, err := processGoneChecked(1234, "987", func(path string) ([]byte, error) {
				if path != "/proc/1234/stat" {
					t.Fatalf("proc read escaped owned PID: %s", path)
				}
				switch mode {
				case "missing":
					return nil, os.ErrNotExist
				case "ESRCH":
					return nil, &os.PathError{Op: "read", Path: path, Err: syscall.ESRCH}
				case "EACCES":
					return nil, syscall.EACCES
				case "malformed":
					return []byte("not a process stat"), nil
				case "short":
					return []byte("1234 (fixture) S 0"), nil
				}
				return []byte("1234 (fixture) " + strings.Join(fields, " ")), nil
			}, true)
			want := mode == "missing" || mode == "ESRCH" || mode == "zombie" || mode == "exited"
			if gone != want || !want && mode != "alive" && err == nil || mode == "alive" && err != nil {
				t.Fatalf("strict proc proof (%s) gone=%t err=%v", mode, gone, err)
			}
		})
	}
}

func TestClaudeLivePaneCleanup(t *testing.T) {
	for _, mode := range []string{"reaped", "alive", "not-opted-in"} {
		t.Run(mode, func(t *testing.T) {
			r, _ := runnerFixture(t)
			o, stop := seedStopOwner(t, r, apitest.WithNoPID())
			r.Manifest.Owned[0].Agent = "codex"
			r.Manifest.Owned[0].AllowPaneExit = mode != "not-opted-in"
			r.NoPaneStops = true
			kills := 0
			r.Commands.Execute = func(ctx context.Context, argv, _ []string, out, _ io.Writer) (int, error) {
				if len(argv) != 4 || argv[2] != "--instance-id" || argv[3] != o.InstanceID || argv[1] != "get" && argv[1] != "kill" {
					t.Fatalf("pane cleanup dispatched unrelated input: %q", argv)
				}
				if argv[1] == "kill" {
					kills++
					if mode != "alive" {
						stop()
						s, err := store.Open(filepath.Join(r.Home, ".config/agent-director/state.db"))
						if err != nil {
							t.Fatal(err)
						}
						defer s.Close()
						if _, err := s.EndBusySendLaunch(o.InstanceID, o.LaunchToken); err != nil {
							t.Fatal(err)
						}
					}
				}
				_, err := io.WriteString(out, "{}")
				return 0, err
			}
			err := r.Cleanup(context.Background())
			if mode == "reaped" {
				if err != nil || !r.Manifest.Owned[0].Exited || r.Manifest.Owned[0].PID != 0 || r.Manifest.Owned[0].PanePID <= 0 || kills != 1 {
					t.Fatalf("exact no-agent pane cleanup refused/lost proof: %+v kills=%d err=%v", r.Manifest.Owned, kills, err)
				}
			} else if err == nil || r.Manifest.Owned[0].Exited {
				t.Fatalf("unproved no-agent exit completed cleanup: %+v err=%v", r.Manifest.Owned, err)
			}
		})
	}
}

// R11-4: the same Launch publishes its initially absent identity during grace.
func TestClaudeLiveCleanupLateIdentity(t *testing.T) {
	for _, scenario := range []string{"late-identity", "never-identity", "replaced-identity"} {
		t.Run(scenario, func(t *testing.T) {
			r, clock := runnerFixture(t)
			socketFile(t, r.Socket)
			pid, start, halt := bindingfix.Child(t)
			id, session, token := "live-"+r.Manifest.RunID+"-late-start", "unit-late-session", "1111222233334444"
			dbPath := filepath.Join(r.Home, ".config/agent-director/state.db")
			if _, err := apitest.SeedSpawn(dbPath, id, "pending", r.Home, "off", "", true,
				apitest.WithLaunchIdentity(store.LaunchIdentity{Token: token, Socket: r.Socket, PaneID: "%1", PanePID: pid, PaneStarttime: start}),
				apitest.WithNoPID(), apitest.WithLaunchStartedAt(clock.Now().UnixMilli())); err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			path := apitest.SeedJsonlUnder(t, filepath.Join(r.Home, ".claude"), r.Home, session)
			body := []byte("unit cleanup transcript for " + session + "\n")
			putFixture(t, path, body)
			putFixture(t, filepath.Join(r.Home, ".config/agent-director/ad-trail.jsonl"), nil)
			r.Manifest.Owned = []Owned{{InstanceID: id, LaunchToken: token, CWD: r.Home, Socket: r.Socket, Started: clock.Now()}}
			initial, err := r.Observe(context.Background(), id)
			if err != nil || Number(initial.Tables["spawns"][0], "pid") != 0 || Text(initial.Tables["spawns"][0], "session_id") != "" {
				t.Fatalf("late-identity fixture was already bound: %+v %v", initial, err)
			}
			kills, grace := 0, false
			r.Sleep = func(ctx context.Context, d time.Duration) error {
				clock.Advance(d)
				if d == time.Minute {
					grace = true
					if scenario != "never-identity" {
						applied, err := storefix.FireHook(db, id, "SessionStart", session, pid, start, storefix.HookTranscript(path, true))
						if err != nil || !applied.Applied {
							t.Fatalf("same-Launch SessionStart during grace: %+v %v", applied, err)
						}
						if scenario == "replaced-identity" {
							applied, err := storefix.FireHook(db, id, "SessionEnd", session, pid, start)
							if err != nil || !applied.Applied {
								t.Fatal("cannot end old unit Launch", err)
							}
							halt()
							if gone, err := ProcessGone(pid, start); !gone || err != nil {
								t.Fatal("old fixture process must exit before replacement", err)
							}
							row, err := db.GetSpawn(id)
							if err != nil {
								t.Fatal(err)
							}
							changed, _, err := db.MoveToPendingWithExit(id, row.Snapshot, clock.Now().UnixMilli(), "5555666677778888", r.Socket, "", store.LaunchOwner{}, store.BusySendDefaultsChoice{}, storefix.ExitEvidence(t, db, id))
							if err != nil || changed != store.CondApplied {
								t.Fatalf("cannot publish replacement Launch: %v %v", changed, err)
							}
						}
					}
				}
				return ctx.Err()
			}
			r.Commands.Execute = func(_ context.Context, argv, _ []string, _, _ io.Writer) (int, error) {
				if len(argv) < 4 || argv[2] != "--instance-id" || argv[3] != id {
					t.Fatalf("cleanup escaped its owned Launch: %q", argv)
				}
				switch argv[1] {
				case "read-pane", "get":
				case "kill":
					kills++
					if kills == 2 {
						halt() // The initial pending kill deliberately does not stop creation.
					}
				default:
					t.Fatalf("unexpected cleanup command: %q", argv)
				}
				return 0, nil
			}
			v, err := r.ExecutePhase(context.Background(), func(context.Context, *Run) error { return context.Canceled }, nil)
			if err != nil || !grace {
				t.Fatalf("pending grace/retry cleanup did not run: grace=%v kills=%d verdict=%+v error=%v", grace, kills, v, err)
			}
			o := r.Manifest.Owned[0]
			if scenario == "replaced-identity" {
				if kills != 1 || o.Exited || o.LaunchToken != token || v.Status == "pass" {
					t.Errorf("replacement during grace must revoke retry kill and binding: kills=%d owner=%+v status=%s", kills, o, v.Status)
				}
				return
			}
			if kills != 2 {
				t.Errorf("owned pending Launch must receive its retry kill: %d", kills)
			}
			if scenario == "never-identity" {
				if o.Exited || v.Status == "pass" {
					t.Errorf("absent identity was accepted as clean exit: owner=%+v verdict=%+v", o, v)
				}
				if _, err := os.Stat(r.runtimeDir); err != nil {
					t.Error("uncertain cleanup discarded its private runtime", err)
				}
				return
			}
			if !o.Exited || o.SessionID != session || o.PID != pid || o.ProcessStart != start || o.LaunchToken != token {
				t.Errorf("cleanup must refresh and verify the same late-bound Launch after retry kill: %+v", o)
			}
			captured, readErr := os.ReadFile(filepath.Join(r.Evidence.Root, "raw/"+id+"-transcript.jsonl"))
			if readErr != nil || !bytes.Equal(captured, body) {
				t.Errorf("cleanup must collect with the new SessionID: bytes=%q error=%v", captured, readErr)
			}
			if _, err := os.Stat(r.runtimeDir); !os.IsNotExist(err) {
				t.Errorf("verified late-identity exit must remove its private runtime: %v", err)
			}
		})
	}
}

func TestClaudeLiveCleanupOwnedExitAndReserve(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("live runner uses Linux process identity")
	}
	start, alive, known := probe.NewProcChecker().StartTime(os.Getpid())
	if !alive || !known {
		t.Fatal("test process identity unavailable")
	}
	n, err := strconv.ParseUint(start, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"exited", "surviving", "unverified", "kill-failed", "pending-interrupted", "missing-row", "replaced-launch", "over-budget", "over-budget-surviving"} {
		t.Run(scenario, func(t *testing.T) {
			r, clock := runnerFixture(t)
			socketFile(t, r.Socket)
			if filepath.Dir(r.Socket) == r.Evidence.Root {
				t.Fatal("runtime socket is inside evidence")
			}
			st, err := os.Stat(r.runtimeDir)
			if err != nil || st.Mode().Perm() != 0700 {
				t.Fatalf("runtime directory is not private: %v", err)
			}
			state, pid, recordedStart := "missing", os.Getpid(), strconv.FormatUint(n+1, 10)
			if scenario == "surviving" || scenario == "over-budget-surviving" {
				recordedStart = start
			}
			if scenario == "unverified" {
				pid, recordedStart = 0, ""
			}
			if scenario == "pending-interrupted" {
				state = "pending"
			}
			overBudget := scenario == "over-budget" || scenario == "over-budget-surviving"
			var turns int64
			if overBudget {
				turns = int64(r.Manifest.TurnBudget + 1)
			}
			path, owned := seedRunner(t, r, state, true, apitest.WithPID(pid), apitest.WithProcStarttime(recordedStart), apitest.WithTurnStarts(turns))
			foreignSocket := filepath.Join(t.TempDir(), "foreign.sock")
			socketFile(t, foreignSocket)
			_, foreign := seedRunner(t, r, "waiting", true, apitest.WithTmuxSocket(foreignSocket))
			foreignBefore, err := Observe(context.Background(), path, foreign.InstanceID)
			if err != nil {
				t.Fatal(err)
			}
			putFixture(t, owned.Transcript, []byte("owned transcript\n"))
			line, _ := json.Marshal(map[string]string{"instance_id": owned.InstanceID, "event": "owned"})
			other, _ := json.Marshal(map[string]string{"instance_id": foreign.InstanceID, "event": "foreign"})
			putFixture(t, filepath.Join(r.Home, ".config/agent-director/ad-trail.jsonl"), append(append(append(line, '\n'), other...), '\n'))
			if scenario == "missing-row" {
				owned.InstanceID = "unrecorded-owned"
			}
			if scenario == "replaced-launch" {
				owned.LaunchToken = "earlier-owned-launch"
			}
			r.Manifest.Owned = []Owned{owned}
			candidate := filepath.Join(r.Kit, "candidate")
			backup := filepath.Join(t.TempDir(), "backup")
			putFixture(t, candidate, []byte("candidate"))
			putFixture(t, backup, []byte("backup"))
			var calls [][]string
			r.Commands.Execute = func(ctx context.Context, argv, environment []string, out, errout io.Writer) (int, error) {
				if ctx.Err() != nil {
					t.Errorf("cleanup inherited canceled context: %v", ctx.Err())
				}
				deadline, ok := ctx.Deadline()
				if !ok || deadline.After(r.Manifest.Deadline) {
					t.Error("cleanup escaped total deadline")
				}
				if !reflect.DeepEqual(environment, []string{"TMUX=" + owned.Socket + ",0,0"}) {
					t.Error("cleanup changed socket")
				}
				want := []string{filepath.Join(r.Home, ".config/agent-director/bin/agent-director"), argv[1], "--instance-id", owned.InstanceID}
				if argv[1] == "read-pane" {
					want = append(want, "--n-lines", "80")
				}
				if !reflect.DeepEqual(argv, want) || (argv[1] != "read-pane" && argv[1] != "kill" && argv[1] != "get") {
					t.Errorf("unowned/global cleanup: %q", argv)
				}
				calls = append(calls, append([]string(nil), argv...))
				if scenario == "kill-failed" && argv[1] == "kill" {
					return 1, errors.New("kill refused")
				}
				return 0, nil
			}
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			v, err := r.ExecutePhase(parent, func(ctx context.Context, run *Run) error {
				if scenario == "pending-interrupted" {
					cancel()
					return context.Canceled
				}
				if overBudget {
					// R2: exercise work stops at the cap; cleanup must still kill
					// this Launch, prove exit and retain its final evidence.
					s, err := run.Observe(ctx, owned.InstanceID)
					if err != nil {
						t.Fatal(err)
					}
					if err := run.Bind(s); !errors.Is(err, ErrTurnBudget) {
						t.Fatalf("exercise did not refuse excess turn: %v", err)
					}
					return ErrTurnBudget
				}
				return nil
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus := "not_completed"
			if scenario == "exited" {
				wantStatus = "pass"
			}
			if overBudget {
				wantStatus = "fail"
			}
			if v.Status != wantStatus {
				t.Fatalf("cleanup %s verdict %+v; want %s", scenario, v, wantStatus)
			}
			wantExited := scenario == "exited" || scenario == "pending-interrupted" || scenario == "over-budget"
			if r.Manifest.Owned[0].Exited != wantExited {
				t.Fatalf("exit was not proven correctly: %+v", r.Manifest.Owned[0])
			}
			for _, path := range []string{r.Socket, r.runtimeDir} {
				_, err := os.Lstat(path)
				if wantExited && !os.IsNotExist(err) {
					t.Fatalf("verified cleanup retained %s: %v", path, err)
				}
				if !wantExited && err != nil {
					t.Fatalf("uncertain cleanup removed %s: %v", path, err)
				}
			}
			if st, err := os.Lstat(foreignSocket); err != nil || st.Mode()&os.ModeSocket == 0 {
				t.Fatal("unrelated runtime socket removed")
			}
			for _, problem := range r.Manifest.Problems {
				if problem.SignalID == "artifact-index" {
					t.Fatal("runtime socket contaminated evidence")
				}
			}
			if scenario == "missing-row" || scenario == "replaced-launch" {
				if len(calls) != 0 || !reflect.DeepEqual(r.Manifest.Owned, []Owned{owned}) {
					t.Fatal("missing/replaced row authorized cleanup or changed ownership")
				}
			}
			if overBudget {
				kills, reads := 0, 0
				for _, call := range calls {
					if call[1] == "kill" {
						kills++
					}
					if call[1] == "get" {
						reads++
					}
				}
				if kills == 0 || reads == 0 || r.Manifest.ObservedTurns != turns {
					t.Fatalf("budget suppressed cleanup: %q", calls)
				}
				budgetFailure := false
				for _, result := range v.Results {
					if result.SignalID == "turn-budget" && result.Status == "fail" {
						budgetFailure = true
					}
				}
				if !budgetFailure {
					t.Fatal("cleanup lost independent turn-budget failure")
				}
				final := readJSON[Snapshot](t, filepath.Join(r.Evidence.Root, "raw/final-"+owned.InstanceID+"-store.json"))
				if Number(final.Tables["spawns"][0], "turn_starts") != turns {
					t.Fatal("final budget evidence missing")
				}
			}
			if scenario == "pending-interrupted" && clock.Now().Sub(owned.Started) != 60*time.Second {
				t.Fatal("pending grace was not preserved in cleanup reserve")
			}
			if scenario == "surviving" && clock.Now().Sub(owned.Started) != 15*time.Second {
				t.Fatal("exit retry wait is unbounded or missing")
			}
			foreignAfter, err := Observe(context.Background(), path, foreign.InstanceID)
			if err != nil || !reflect.DeepEqual(foreignBefore.Tables, foreignAfter.Tables) {
				t.Fatal("unrelated row/session changed")
			}
			if string(readFixture(t, candidate)) != "candidate" || string(readFixture(t, backup)) != "backup" {
				t.Fatal("candidate or backup removed")
			}
			if scenario == "exited" || overBudget {
				if !bytes.Equal(readFixture(t, filepath.Join(r.Evidence.Root, "raw/"+owned.InstanceID+"-trail.jsonl")), append(line, '\n')) {
					t.Fatal("trail export includes unrelated instance")
				}
				if string(readFixture(t, filepath.Join(r.Evidence.Root, "raw/"+owned.InstanceID+"-transcript.jsonl"))) != "owned transcript\n" {
					t.Fatal("lost transcript")
				}
			}
		})
	}
}

func TestClaudeLiveRuntimeOwnership(t *testing.T) {
	for _, scenario := range []string{"changed-socket", "unexpected-entry"} {
		t.Run(scenario, func(t *testing.T) {
			r, _ := runnerFixture(t)
			original := r.Socket
			socketFile(t, original)
			kept := filepath.Join(t.TempDir(), "unrelated")
			if scenario == "changed-socket" {
				r.Socket = kept
			} else {
				kept = filepath.Join(r.runtimeDir, "unexpected")
			}
			putFixture(t, kept, []byte("retained"))
			v, err := r.ExecutePhase(context.Background(), func(context.Context, *Run) error { return nil }, nil)
			if err != nil || v.Status != "not_completed" {
				t.Fatalf("unsafe runtime cleanup passed: %+v %v", v, err)
			}
			found := false
			for _, result := range v.Results {
				if result.SignalID == "runtime-cleanup" && result.Status == "not_completed" {
					found = true
				}
			}
			if !found || string(readFixture(t, kept)) != "retained" {
				t.Fatal("unexpected runtime content was removed or not reported")
			}
			if _, err := os.Stat(r.runtimeDir); err != nil {
				t.Fatal("runtime directory with unexpected ownership removed")
			}
			if scenario == "changed-socket" {
				if _, err := os.Lstat(original); err != nil {
					t.Fatal("changed socket authorized removal of original")
				}
			}
		})
	}
}

func TestClaudeLiveAwaitCancellationAndDialog(t *testing.T) {
	for _, state := range []string{"waiting", "check_permission", "ask_user"} {
		t.Run(state, func(t *testing.T) {
			r, _ := runnerFixture(t)
			_, owned := seedRunner(t, r, state, true)
			r.Manifest.Owned = []Owned{owned}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			waits := 0
			r.Sleep = func(ctx context.Context, d time.Duration) error {
				waits++
				if d != 200*time.Millisecond {
					t.Errorf("wait = %v", d)
				}
				cancel()
				return ctx.Err()
			}
			_, err := r.Await(ctx, owned.InstanceID, time.Second, func(Snapshot) bool { return false })
			if err == nil {
				t.Fatal("uncompleted observation passed")
			}
			if state == "waiting" && (!errors.Is(err, context.Canceled) || waits != 1) {
				t.Fatalf("cancellation: waits=%d %v", waits, err)
			}
			if state != "waiting" && waits != 0 {
				t.Fatal("dialog was polled instead of refused")
			}
		})
	}
}

// TR10-1: procfs can open a task's stat and then return ESRCH when it exits.
// Exercise the exact reader used by ProcessGone without racing a real exit.
func TestClaudeLiveProcessGoneReadRace(t *testing.T) {
	unknown := errors.New("unit procfs read unavailable")
	for _, tc := range []struct {
		name     string
		pid      int
		start    string
		readErr  error
		wantGone bool
		wantRead bool
	}{
		{name: "wrapped-ESRCH", pid: 1234, start: "987", readErr: &os.PathError{Op: "read", Path: "/proc/1234/stat", Err: syscall.ESRCH}, wantGone: true, wantRead: true},
		{name: "unknown-error", pid: 1234, start: "987", readErr: &os.PathError{Op: "read", Path: "/proc/1234/stat", Err: unknown}, wantRead: true},
		{name: "missing-start", pid: 1234, readErr: syscall.ESRCH},
		{name: "invalid-PID", pid: 0, start: "987", readErr: syscall.ESRCH},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			gone, err := processGone(tc.pid, tc.start, func(path string) ([]byte, error) {
				reads++
				if path != "/proc/1234/stat" {
					t.Errorf("read escaped exact PID stat: %s", path)
				}
				return nil, tc.readErr
			})
			wantReads := 0
			if tc.wantRead {
				wantReads = 1
			}
			if gone != tc.wantGone || reads != wantReads {
				t.Errorf("gone=%t reads=%d; want %t/%d", gone, reads, tc.wantGone, wantReads)
			}
			if tc.wantGone {
				if err != nil {
					t.Errorf("ESRCH must prove exit: %v", err)
				}
			} else if err == nil || (tc.wantRead && !errors.Is(err, unknown)) {
				t.Errorf("unverifiable identity/read must retain its error: %v", err)
			}
		})
	}
	// The public wrapper must still read the actual process start identity.
	start, alive, known := probe.NewProcChecker().StartTime(os.Getpid())
	if !alive || !known {
		t.Fatal("test process start unavailable")
	}
	if gone, err := ProcessGone(os.Getpid(), start); gone || err != nil {
		t.Fatalf("live exact process: gone=%t err=%v", gone, err)
	}
	n, err := strconv.ParseUint(start, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if gone, err := ProcessGone(os.Getpid(), strconv.FormatUint(n+1, 10)); !gone || err != nil {
		t.Fatalf("reused PID proves old identity gone: gone=%t err=%v", gone, err)
	}
}

// b.e37: pause errors must retain diagnostics before cleanup can lose the pane.
func TestClaudeLivePauseErrorInspection(t *testing.T) {
	// b.3wv: injected clocks must bound a real duration, even across clock skew.
	for _, tc := range []struct {
		name          string
		offset, limit time.Duration
	}{
		{"expired-hard-deadline", 0, -time.Second},
		{"phase-hard-deadline", 0, 8 * time.Second},
		{"ten-second-bound", 0, time.Minute},
		{"no-phase-deadline", 0, 0},
		{"clock-behind", -time.Minute, time.Minute},
		{"clock-ahead", time.Minute, time.Minute},
		{"clock-behind-hard-cap", -time.Minute, 8 * time.Second},
		{"clock-ahead-hard-cap", time.Minute, 8 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, clock := runnerFixture(t)
			clock.Advance(tc.offset)
			r.Manifest.Deadline = time.Time{}
			budget := 10 * time.Second
			if tc.limit != 0 {
				r.Manifest.Deadline = clock.Now().Add(tc.limit)
				budget = min(budget, tc.limit)
			}
			parent, cancelParent := context.WithCancel(context.Background())
			cancelParent()
			before := time.Now()
			ctx, cancel := r.InspectionContext(parent)
			defer cancel()
			after := time.Now()
			deadline, ok := ctx.Deadline()
			var wantErr error
			if tc.limit < 0 {
				wantErr = context.DeadlineExceeded
			}
			if !ok || deadline.Before(before.Add(budget)) || deadline.After(after.Add(budget)) || !errors.Is(ctx.Err(), wantErr) {
				t.Fatalf("diagnostic context: deadline=%v error=%v; want real budget %v from [%v, %v], error %v", deadline, ctx.Err(), budget, before, after, wantErr)
			}
		})
	}
	for _, mode := range []string{"success", "ErrPauseTimeout", "ErrDialogMaybeOpen", "subprocess", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			r, clock := runnerFixture(t)
			o, stop := seedStopOwner(t, r)
			r.Manifest.Deadline = clock.Now().Add(8 * time.Second)
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			failure := errors.New("controlled pause subprocess failure")
			if mode == "cancelled" {
				failure = context.Canceled
			}
			var calls []string
			r.Commands.Execute = func(ctx context.Context, argv, _ []string, out, errout io.Writer) (int, error) {
				calls = append(calls, argv[1])
				if argv[3] != o.InstanceID {
					t.Fatalf("inspection escaped owned instance: %v", argv)
				}
				switch argv[1] {
				case "pause":
					_, _ = io.WriteString(out, "original pause output\n")
					if mode == "success" {
						return 0, nil
					}
					if strings.HasPrefix(mode, "Err") {
						_, _ = fmt.Fprintf(errout, `{"err_name":%q}`, mode)
						return 1, failure
					}
					if mode == "cancelled" {
						cancel()
					}
					_, _ = io.WriteString(errout, failure.Error())
					return -1, failure
				case "read-pane", "get":
					deadline, ok := ctx.Deadline()
					if ctx.Err() != nil || !ok || deadline.After(time.Now().Add(8*time.Second)) {
						t.Fatalf("diagnostics inherited cancellation or escaped deadline: %v, %v", ctx.Err(), deadline)
					}
					_, err := fmt.Fprintf(out, "%s %s\n", argv[1], o.InstanceID)
					return 0, err
				case "kill":
					checkStopInspection(t, r, "cleanup-kill-inspection", o.InstanceID, 0)
					stop()
					return 0, nil
				default:
					t.Fatalf("unexpected stop command: %v", argv)
					return -1, errors.New("unexpected command")
				}
			}
			command, data, pauseErr := r.AD(parent, "pause-control", "pause", "--instance-id", o.InstanceID)
			wantCalls := []string{"pause"}
			var ref string
			var retained []byte
			if mode == "success" {
				if pauseErr != nil {
					t.Fatal(pauseErr)
				}
			} else {
				wantCalls = append(wantCalls, "read-pane", "get")
				if !errors.Is(pauseErr, failure) {
					t.Fatalf("pause error lost: %v", pauseErr)
				}
				ref = checkStopInspection(t, r, "pause-control-error", o.InstanceID, 0)
				retained = readFixture(t, filepath.Join(r.Evidence.Root, ref))
			}
			if !reflect.DeepEqual(calls, wantCalls) || !reflect.DeepEqual(command, stopCommand(t, r, "pause-control", o.InstanceID)) || string(data) != "original pause output\n" || string(readFixture(t, filepath.Join(r.Evidence.Root, command.Stdout))) != string(data) {
				t.Fatalf("pause changed/retried or returned before inspection: command=%+v calls=%v", command, calls)
			}
			wantCode, wantStderr := 0, ""
			if strings.HasPrefix(mode, "Err") {
				wantCode, wantStderr = 1, fmt.Sprintf(`{"err_name":%q}`, mode)
			} else if mode != "success" {
				wantCode, wantStderr = -1, failure.Error()
			}
			if command.ExitCode != wantCode || command.Timeout != (mode == "cancelled") || string(readFixture(t, filepath.Join(r.Evidence.Root, command.Stderr))) != wantStderr || wantCode == -1 && command.SpawnError != failure.Error() {
				t.Fatalf("original pause facts lost: %+v", command)
			}
			v, err := r.ExecutePhase(context.Background(), func(context.Context, *Run) error { return pauseErr }, nil)
			wantStatus := "pass"
			if mode != "success" {
				wantStatus = "not_completed"
			}
			if err != nil || v.Status != wantStatus || !r.Manifest.Owned[0].Exited {
				t.Fatalf("pause result/cleanup changed: %+v %v", v, err)
			}
			manifest := readJSON[Manifest](t, filepath.Join(r.Evidence.Root, "manifest.json"))
			if ref != "" {
				if !bytes.Equal(retained, readFixture(t, filepath.Join(r.Evidence.Root, ref))) || manifest.Artifacts[ref].SHA256 != Digest(retained) {
					t.Fatal("finalization changed or omitted the pause inspection")
				}
				for _, name := range []string{"pause-control", "pause-control-error-pane", "pause-control-error-get"} {
					c := stopCommand(t, r, name, o.InstanceID)
					for _, output := range []string{c.Stdout, c.Stderr} {
						b := readFixture(t, filepath.Join(r.Evidence.Root, output))
						if manifest.Artifacts[output] != (Artifact{SHA256: Digest(b), Bytes: int64(len(b))}) {
							t.Fatalf("manifest omitted pause diagnostic %s", output)
						}
					}
				}
			}
		})
	}
}

func TestClaudeLiveStopInspectionOutcomes(t *testing.T) {
	for _, route := range []string{"product", "native"} {
		for _, mode := range []string{"success", "gone", "unavailable", "conflict", "timeout", "malformed", "get-error", "output-write", "index-write", "replacement"} {
			t.Run(route+"/"+mode, func(t *testing.T) {
				r, _ := runnerFixture(t)
				keeper, stopKeeper := seedStopKeeper(t, r)
				o, stopOwner := seedStopOwner(t, r)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				failure := errors.New("controlled inspection failure")
				name := "stop-control-inspection"
				if route == "native" {
					name = "native-stop-inspection"
				}
				allowed := mode == "success" || mode == "gone"
				acceptedErrors := 0
				if mode == "gone" {
					acceptedErrors = 1
				}
				kills, labels := 0, 0
				var calls []string
				var blocked string
				var paneStderr, getStderr string
				r.Commands.Execute = func(_ context.Context, argv, _ []string, out, errout io.Writer) (int, error) {
					if argv[0] == "tmux" {
						if argv[2] != r.Socket {
							t.Fatalf("native stop escaped ownership: %v", argv)
						}
						if argv[3] == "show-option" {
							labels++
							if !reflect.DeepEqual(argv, []string{"tmux", "-S", r.Socket, "show-option", "-v", "-t", keeper.TmuxID, "@claude-live-run"}) {
								t.Fatalf("native label target changed: %v", argv)
							}
							checkStopInspection(t, r, name, o.InstanceID, acceptedErrors)
							_, err := io.WriteString(out, r.Manifest.RunID)
							return 0, err
						}
						if !reflect.DeepEqual(argv, []string{"tmux", "-S", r.Socket, "kill-session", "-t", keeper.TmuxID}) || labels != 1 {
							t.Fatalf("native kill preceded label check: %v", argv)
						}
						kills++
						checkStopInspection(t, r, name, o.InstanceID, acceptedErrors)
						stopKeeper()
						return 0, nil
					}
					calls = append(calls, argv[1])
					if argv[3] != o.InstanceID {
						t.Fatalf("inspection escaped owner: %v", argv)
					}
					if argv[1] == "kill" {
						kills++
						checkStopInspection(t, r, name, o.InstanceID, acceptedErrors)
						return 0, nil // A successful kill is deliberately not exit proof.
					}
					if argv[1] == "read-pane" {
						if mode == "output-write" {
							blocked = fmt.Sprintf("raw/commands/%04d.stdout", r.Commands.seq)
							putFixture(t, filepath.Join(r.Evidence.Root, blocked), []byte("prior immutable evidence"))
						}
						refusal := map[string]string{"gone": "ErrTmuxCaptureFailed", "unavailable": "ErrTmuxUnresponsive", "conflict": "ErrTmuxSessionConflict", "timeout": "ErrTmuxCaptureFailed"}[mode]
						if refusal != "" || mode == "malformed" {
							_, _ = fmt.Fprintf(out, "partial read-pane %s\n", o.InstanceID)
							if mode == "malformed" {
								paneStderr = "not JSON"
							} else {
								paneStderr = fmt.Sprintf(`{"err_name":%q}`, refusal)
							}
							_, _ = io.WriteString(errout, paneStderr)
							if mode == "timeout" {
								cancel() // Deterministically set the command's Timeout flag.
							}
							return 1, failure
						}
					} else if argv[1] == "get" {
						if mode == "get-error" {
							_, _ = fmt.Fprintf(out, "partial get %s\n", o.InstanceID)
							getStderr = "get unavailable"
							_, _ = io.WriteString(errout, getStderr)
							return 1, failure
						}
						if mode == "index-write" {
							pane := stopCommand(t, r, name+"-pane", o.InstanceID)
							blocked = fmt.Sprintf("raw/commands/%04d-inspection.json", pane.Sequence)
							putFixture(t, filepath.Join(r.Evidence.Root, blocked), []byte("prior immutable evidence"))
						}
						if mode == "replacement" {
							stopOwner()
							if gone, err := ProcessGone(o.PID, o.ProcessStart); err != nil || !gone {
								t.Fatalf("original process must exit before replacement: gone=%t err=%v", gone, err)
							}
							db, err := store.Open(filepath.Join(r.Home, ".config/agent-director/state.db"))
							if err != nil {
								t.Fatal(err)
							}
							defer db.Close()
							if applied := storefix.ApplyAgentHook(t, db, o.InstanceID, "SessionEnd", o.SessionID, storefix.HookAgent("codex")); !applied.Applied {
								t.Fatal("fixture could not record original Codex end report")
							}
							row, err := db.GetSpawn(o.InstanceID)
							if err != nil {
								t.Fatal(err)
							}
							// Codex SessionEnd records a report, leaving the row live.
							// Publish its verified exit before the finished-row resume.
							if _, changed, err := db.RecoveryWrites(row).MarkEndedIfSameLife(o.InstanceID, row.Snapshot); err != nil || changed != store.CondApplied {
								t.Fatalf("original Codex exit not published: %v %v", changed, err)
							}
							row, err = db.GetSpawn(o.InstanceID)
							if err != nil {
								t.Fatal(err)
							}
							changed, _, err := db.MoveToPendingWithExit(o.InstanceID, row.Snapshot, r.Now().UnixMilli(), "5555666677778888", r.Socket, "", store.LaunchOwner{}, store.BusySendDefaultsChoice{}, storefix.ExitEvidence(t, db, o.InstanceID))
							if err != nil || changed != store.CondApplied {
								t.Fatalf("replacement not published: %v %v", changed, err)
							}
						}
					} else {
						t.Fatalf("unexpected stop command: %v", argv)
					}
					_, err := fmt.Fprintf(out, "%s %s\n", argv[1], o.InstanceID)
					return 0, err
				}
				var err error
				if route == "product" {
					_, _, err = r.AD(ctx, "stop-control", "kill", "--instance-id", o.InstanceID)
				} else {
					err = r.StopNative(ctx, keeper.InstanceID)
				}
				wantCalls := []string{"read-pane", "get"}
				if allowed && route == "product" {
					wantCalls = append(wantCalls, "kill")
				}
				if !reflect.DeepEqual(calls, wantCalls) || (err == nil) != allowed || kills != map[bool]int{true: 1, false: 0}[allowed] || !allowed && labels != 0 {
					t.Fatalf("stop guard: calls=%v kills=%d labels=%d err=%v", calls, kills, labels, err)
				}
				wantErrors := 0
				if mode == "gone" || mode == "unavailable" || mode == "conflict" || mode == "timeout" || mode == "malformed" || mode == "get-error" {
					wantErrors = 1
				}
				if blocked == "" {
					checkStopInspection(t, r, name, o.InstanceID, wantErrors)
				} else {
					if string(readFixture(t, filepath.Join(r.Evidence.Root, blocked))) != "prior immutable evidence" || !errors.Is(err, os.ErrExist) && mode == "index-write" {
						t.Fatalf("evidence overwrite was accepted: %v", err)
					}
					get := stopCommand(t, r, name+"-get", o.InstanceID)
					if string(readFixture(t, filepath.Join(r.Evidence.Root, get.Stdout))) != "get "+o.InstanceID+"\n" {
						t.Fatal("persistence failure discarded get diagnostics")
					}
					if mode == "output-write" && !strings.Contains(err.Error(), "stop inspection output not retained: "+strconv.Quote(blocked)) {
						t.Fatalf("output failure used the wrong refusal: %v", err)
					}
					if mode == "output-write" {
						pane := stopCommand(t, r, name+"-pane", o.InstanceID)
						ref := fmt.Sprintf("raw/commands/%04d-inspection.json", pane.Sequence)
						if _, err := os.Stat(filepath.Join(r.Evidence.Root, ref)); !os.IsNotExist(err) {
							t.Fatalf("missing output published an inspection index: %v", err)
						}
					}
				}
				for suffix, want := range map[string]string{"-pane": paneStderr, "-get": getStderr} {
					c := stopCommand(t, r, name+suffix, o.InstanceID)
					if string(readFixture(t, filepath.Join(r.Evidence.Root, c.Stderr))) != want {
						t.Fatalf("inspection lost %s error output", suffix)
					}
					wantOutput := c.Argv[1] + " " + o.InstanceID + "\n"
					if c.ExitCode != 0 {
						wantOutput = "partial " + wantOutput
					}
					if c.Stdout == blocked {
						wantOutput = "prior immutable evidence"
					}
					if string(readFixture(t, filepath.Join(r.Evidence.Root, c.Stdout))) != wantOutput {
						t.Fatalf("inspection lost %s partial or complete output", suffix)
					}
				}
				if wantErrors != 0 && mode != "gone" && !errors.Is(err, failure) {
					t.Fatalf("inspection refusal lost its cause: %v", err)
				}
				if mode == "replacement" && err.Error() != fmt.Sprintf("owned Launch replaced for instance=%q", o.InstanceID) {
					t.Fatalf("replacement did not revoke stop authority: %v", err)
				}
				if mode == "timeout" && !stopCommand(t, r, name+"-pane", o.InstanceID).Timeout {
					t.Fatal("timeout control did not expire the pane command")
				}
				if r.Manifest.Owned[1].Exited || r.Manifest.Owned[1].LaunchToken != o.LaunchToken || r.removeRuntime() == nil {
					t.Fatal("pane/kill outcome became exit or replacement authority")
				}
				if _, err := os.Stat(r.runtimeDir); err != nil {
					t.Fatal("unverified managed process lost its runtime", err)
				}
			})
		}
	}
}

func TestClaudeLiveStopInspectionOrdering(t *testing.T) {
	for _, mode := range []string{"retry-exits", "gone-live"} {
		t.Run(mode, func(t *testing.T) {
			r, _ := runnerFixture(t)
			keeper, stopKeeper := seedStopKeeper(t, r)
			stops := map[string]func(){}
			kills := map[string]int{}
			var ids []string
			for i := 0; i < 3; i++ {
				o, stop := seedStopOwner(t, r)
				ids = append(ids, o.InstanceID)
				stops[o.InstanceID] = stop
			}
			retained := map[string][]byte{}
			var order []string
			wantErrors := 0
			if mode == "gone-live" {
				wantErrors = 1
			}
			r.Commands.Execute = func(_ context.Context, argv, _ []string, out, errout io.Writer) (int, error) {
				if argv[0] == "tmux" {
					if argv[2] != r.Socket {
						t.Fatal("native stop changed socket")
					}
					for _, id := range ids {
						if kills[id] != 2 {
							t.Fatal("keeper stopped before all managed first/retry kills")
						}
						if mode == "gone-live" {
							checkStopInspection(t, r, "native-stop-inspection", id, 1)
						}
					}
					switch argv[3] {
					case "show-option":
						order = append(order, "native-label")
						_, err := io.WriteString(out, r.Manifest.RunID)
						return 0, err
					case "kill-session":
						if argv[len(argv)-1] != keeper.TmuxID || len(order) == 0 || order[len(order)-1] != "native-label" {
							t.Fatal("native kill lost its checked target")
						}
						order = append(order, "native-kill")
						stopKeeper()
						return 0, nil
					default:
						t.Fatalf("unexpected native operation: %v", argv)
					}
				}
				id := argv[3]
				if stops[id] == nil {
					t.Fatalf("stop escaped owner list: %v", argv)
				}
				if argv[1] == "kill" {
					kills[id]++
					name := "cleanup-kill-inspection"
					if kills[id] == 2 {
						name = "cleanup-kill-retry-inspection"
					}
					ref := checkStopInspection(t, r, name, id, wantErrors)
					if _, duplicate := retained[ref]; duplicate {
						t.Fatal("retry reused an earlier inspection")
					}
					retained[ref] = readFixture(t, filepath.Join(r.Evidence.Root, ref))
					order = append(order, id)
					if mode == "retry-exits" && kills[id] == 2 {
						stops[id]()
					}
					return 0, nil
				}
				if argv[1] == "read-pane" && mode == "gone-live" {
					_, _ = io.WriteString(errout, `{"err_name":"ErrTmuxCaptureFailed"}`)
					return 1, errors.New("owned pane gone")
				}
				if argv[1] != "read-pane" && argv[1] != "get" {
					t.Fatalf("unexpected cleanup operation: %v", argv)
				}
				_, err := fmt.Fprintf(out, "%s %s\n", argv[1], id)
				return 0, err
			}
			v, err := r.ExecutePhase(context.Background(), func(context.Context, *Run) error { return nil }, nil)
			wantOrder := []string{ids[0], ids[0], ids[1], ids[1], ids[2], ids[2], "native-label", "native-kill"}
			wantStatus := "pass"
			if mode == "gone-live" {
				wantStatus = "not_completed"
			}
			if err != nil || v.Status != wantStatus || !reflect.DeepEqual(order, wantOrder) || len(retained) != 6 || !r.Manifest.Owned[0].Exited {
				t.Fatalf("stop ordering/result: order=%v verdict=%+v err=%v", order, v, err)
			}
			for _, o := range r.Manifest.Owned[1:] {
				if o.Exited != (mode == "retry-exits") {
					t.Fatalf("pane GONE substituted for process exit: %+v", o)
				}
			}
			for ref, before := range retained {
				if !bytes.Equal(before, readFixture(t, filepath.Join(r.Evidence.Root, ref))) || r.Manifest.Artifacts[ref].SHA256 != Digest(before) {
					t.Fatalf("later stops lost earlier inspection %s", ref)
				}
			}
			_, statErr := os.Stat(r.runtimeDir)
			if mode == "gone-live" && statErr != nil || mode == "retry-exits" && !os.IsNotExist(statErr) {
				t.Fatalf("runtime removal ignored real process exit: %v", statErr)
			}
		})
	}
}

func TestClaudeLiveStopInspectionOwnership(t *testing.T) {
	for _, mode := range []string{"unowned-product", "wrong-native-socket", "wrong-native-label"} {
		t.Run(mode, func(t *testing.T) {
			r, _ := runnerFixture(t)
			keeper, _ := seedStopKeeper(t, r)
			if mode == "wrong-native-socket" {
				r.Manifest.Owned[0].Socket = filepath.Join(t.TempDir(), "foreign.sock")
			}
			calls := 0
			r.Commands.Execute = func(_ context.Context, argv, _ []string, out, _ io.Writer) (int, error) {
				calls++
				if mode != "wrong-native-label" || !reflect.DeepEqual(argv, []string{"tmux", "-S", r.Socket, "show-option", "-v", "-t", keeper.TmuxID, "@claude-live-run"}) {
					t.Fatalf("unauthorized stop command: %v", argv)
				}
				_, err := io.WriteString(out, "foreign-run")
				return 0, err
			}
			var err error
			want, wantCalls := "native ownership incomplete; runtime retained", 0
			if mode == "unowned-product" {
				_, _, err = r.AD(context.Background(), "unowned", "kill", "--instance-id", "unowned")
				want = `stop inspection requires an owned product instance: "unowned"`
			} else {
				err = r.StopNative(context.Background(), keeper.InstanceID)
				if mode == "wrong-native-label" {
					want, wantCalls = "native tmux label conflict; no kill sent", 1
				}
			}
			if err == nil || err.Error() != want || calls != wantCalls || r.Manifest.Owned[0].Exited {
				t.Fatalf("ownership refusal: calls=%d err=%v", calls, err)
			}
		})
	}
}
