package codexreadiness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/probe"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/execfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/test/claude-live/internal/bindingfix"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// Round 8 uses a real process with native-shaped argv. The copied executable
// runs only TestMain's pipe-bound child mode, inside the parent's scheduler.
func goalArgvChild(t *testing.T, native string, args ...string) (int, string, func()) {
	t.Helper()
	if _, err := os.Stat(native); os.IsNotExist(err) {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(executable)
		if err != nil {
			t.Fatal(err)
		}
		if err := execfix.WriteFile(native, raw, 0700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	// b.xdb: the provider path may now hold the shared app-server stand-in.
	// Run this binary's existing pipe-bound child mode with native-shaped argv;
	// the provider path remains executable for actual goal preflight queries.
	childExecutable, err := os.Executable()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, childExecutable, args...)
	cmd.Args[0] = native
	cmd.Env = append(os.Environ(), "READINESS_GOAL_ARGV_CHILD=1")
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = input.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			cancel()
		})
	}
	t.Cleanup(stop)
	ready := make([]byte, len("ready\n"))
	if _, err := io.ReadFull(output, ready); err != nil || string(ready) != "ready\n" {
		t.Fatalf("pane child handshake: %q %v", ready, err)
	}
	start, alive, known := probe.NewProcChecker().StartTime(cmd.Process.Pid)
	if !alive || !known || start == "" {
		t.Fatal("pane child process identity unavailable")
	}
	return cmd.Process.Pid, start, stop
}

// CR-2q-R8-2: observe immutable After evidence at the injected clock/stop
// boundary, then use the real gated SessionStart writer. Paused rows cover a
// NULL transition; completed rows confirm the Readiness Move's recorded PID.
// Fresh transition evidence, when needed, must come from the caller.
type goalLateBinding struct {
	mu        sync.Mutex
	c         Campaign
	root      string
	before    bool
	readiness bool
	current   *goalLateStart
	starts    map[string]*goalLateStart
	err       error
}

type goalLateStart struct {
	instance, token, session, label string
	pid                             int
	start                           string
	original                        []byte
	bound                           bool
}

func (b *goalLateBinding) arm(instance, token, session, label string, pid int, start string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	entry := &goalLateStart{instance: instance, token: token, session: session, label: label, pid: pid, start: start}
	b.current = entry
	b.starts[token] = entry
}

func (b *goalLateBinding) clockBoundary() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.before || b.current == nil || b.current.bound || b.err != nil {
		return
	}
	// Collect seals identity before retaining its trail. Its final injected
	// Now observes both files; a concurrent poller clock call during trail
	// retention is also safe: After's identity is immutable and argv has not
	// started. Both schedules establish the same saved-After/hook boundary.
	if _, err := os.Stat(filepath.Join(b.root, "raw", b.current.label+"-after-trail.jsonl")); err != nil {
		return
	}
	b.bindLocked()
}

func (b *goalLateBinding) stopBoundary() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.current == nil || b.err != nil {
		return b.err
	}
	if !b.before && !b.current.bound {
		if _, err := os.Stat(filepath.Join(b.root, "raw", b.current.label+"-resume-argv.bin")); err != nil {
			return errors.Join(err, errors.New("late hook preceded actual pane argv capture"))
		}
		b.bindLocked()
	}
	return b.err
}

func (b *goalLateBinding) bindLocked() {
	e := b.current
	raw, err := runner.Read(b.root, "raw/"+e.label+"-after-identity.json")
	if err != nil {
		b.err = err
		return
	}
	var original runner.Snapshot
	if err := json.Unmarshal(raw, &original); err != nil || len(original.Tables["spawns"]) != 1 {
		b.err = errors.Join(err, errors.New("late hook lacks its original After capture"))
		return
	}
	row := original.Tables["spawns"][0]
	agentMatches := row["pid"] == nil && row["proc_starttime"] == nil
	if b.readiness {
		agentMatches = runner.Number(row, "pid") == int64(e.pid) && runner.Text(row, "proc_starttime") == e.start
	}
	if !agentMatches || runner.Text(row, "launch_token") != e.token || runner.Number(row, "pane_pid") != int64(e.pid) || runner.Text(row, "pane_starttime") != e.start {
		b.err = errors.New("late hook boundary lost the actual recorded launch/process identity")
		return
	}
	s, err := store.Open(filepath.Join(b.c.Home, ".config/agent-director/state.db"))
	if err != nil {
		b.err = err
		return
	}
	defer s.Close()
	// The PID is independently supplied by the actual owned child and is
	// recorded only by the gated hook writer; it is never copied into Case.
	applied, err := storefix.FireHook(s, e.instance, "SessionStart", e.session, e.pid, e.start, storefix.HookAgent("codex"))
	if err != nil || !applied.Applied {
		b.err = errors.Join(err, errors.New("late real SessionStart was not applied"))
		return
	}
	e.original, e.bound = append([]byte(nil), raw...), true
}

func checkLateGoalEvidence(t *testing.T, l Loaded, b *goalLateBinding) {
	t.Helper()
	if l.Bundle.Counts.Codex != 1 || len(l.Bundle.Counts.Charges) != 1 || !l.Bundle.Cleanup {
		t.Fatal("late no-input binding charged another send or lost cleanup")
	}
	for _, c := range l.Bundle.Cases[1:] {
		i := c.Ended.Identity
		e := b.starts[i.Launch]
		if e == nil || !e.bound || len(e.original) == 0 || i.PID != e.pid || i.ProcessStart != e.start || !c.Exited || len(c.Sends) != 0 || c.Count != nil || c.Prompt != "" || c.Problem != "" {
			t.Fatalf("late hook did not reach this no-input owned exit: %+v hook=%+v", c, e)
		}
		originalRef := "raw/" + e.label + "-after-identity.json"
		oldRaw, err := l.read(originalRef)
		if err != nil || !bytes.Equal(oldRaw, e.original) {
			t.Fatalf("late hook rewrote the original After snapshot %s: %v", originalRef, err)
		}
		var old runner.Snapshot
		if err := json.Unmarshal(oldRaw, &old); err != nil {
			t.Fatal(err)
		}
		owner := runner.Owned{}
		for _, o := range l.Manifest.Owned {
			if o.InstanceID == i.Instance && o.LaunchToken == i.Launch {
				owner = o
			}
		}
		if !owner.Exited || owner.PID != e.pid || owner.ProcessStart != e.start || owner.ObservedTurns != 0 || !owner.AllowPaneExit {
			t.Fatalf("late real agent lost precedence at exit: %+v", owner)
		}
		if gone, err := runner.OwnedProcessGone(owner); err != nil || !gone {
			t.Fatalf("late real agent exit unproved: %t %v", gone, err)
		}
		if b.readiness {
			// The Readiness Move already recorded this exact identity. The
			// later hook confirms it; no NULL-to-agent transition is claimed.
			checkRecordedGoalAgent(t, l, c)
			continue
		}
		freshRefs := []string{c.Ended.IdentityRef}
		if b.before {
			// Either a new complete After capture or separately bound agent
			// argv snapshots can reconcile the immutable original NULL row.
			freshRefs = []string{c.After.IdentityRef}
			if p := c.LaunchProcess; p != nil {
				freshRefs = append(freshRefs, p.BeforeIdentityRef, p.AfterIdentityRef)
			}
		} else {
			p := c.LaunchProcess
			if p == nil || p.Source != "pane" || p.PID != e.pid || p.ProcessStart != e.start {
				t.Fatalf("later hook invalidated or replaced actual earlier pane proof: %+v", p)
			}
			for _, ref := range []string{p.BeforeIdentityRef, p.AfterIdentityRef} {
				var proof runner.Snapshot
				if err := readJSON(l.Root, ref, &proof); err != nil || len(proof.Tables["spawns"]) != 1 || proof.Tables["spawns"][0]["pid"] != nil || proof.Tables["spawns"][0]["proc_starttime"] != nil {
					t.Fatalf("late hook fabricated agent fields in earlier pane proof: %+v %v", proof, err)
				}
			}
		}
		fresh := map[string]bool{}
		for _, ref := range freshRefs {
			if ref == "" || ref == originalRef {
				continue
			}
			raw, err := l.read(ref)
			if err != nil {
				t.Fatal(err)
			}
			var snapshot runner.Snapshot
			if err := json.Unmarshal(raw, &snapshot); err != nil || len(snapshot.Tables["spawns"]) != 1 {
				t.Fatalf("fresh transition snapshot: %+v %v", snapshot, err)
			}
			actual := identityFrom(b.c.Store, snapshot)
			if actual.SameStart(i) && actual.PID == e.pid && actual.ProcessStart == e.start && !snapshot.Observed.Before(old.ReadCompleted) {
				fresh[ref] = true
			}
		}
		if len(fresh) == 0 {
			t.Fatal("NULL to real agent binding has no fresh indexed transition snapshot")
		}
		if err := checkStart(l, c); err != nil {
			t.Fatalf("coherent NULL to real agent Start was rejected: %v", err)
		}
		t.Run(c.Role+"-transition-refusals", func(t *testing.T) {
			// Copying a pane PID into the old normalized projection never
			// creates a hook or fresh snapshot, even when that PID is real.
			forged := c.After
			forged.IdentityRef, forged.Identity = originalRef, identityFrom(b.c.Store, old)
			forged.Identity.PID, forged.Identity.ProcessStart = owner.PanePID, owner.PaneStart
			if err := checkCaptureBinding(l, forged); err == nil || err.Error() != "capture identity differs from raw snapshot" {
				t.Fatalf("pane PID substitution gained agent authority: %v", err)
			}
			unindexed := l
			unindexed.Manifest.Artifacts = map[string]runner.Artifact{}
			for ref, artifact := range l.Manifest.Artifacts {
				if !fresh[ref] {
					unindexed.Manifest.Artifacts[ref] = artifact
				}
			}
			boundary := c.After
			if !b.before {
				boundary = c.Ended
			}
			if err := errors.Join(checkCaptureEvidence(unindexed, boundary), checkStart(unindexed, c)); err == nil || !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "unindexed evidence reference") {
				t.Fatalf("transition without fresh indexed proof was accepted: %v", err)
			}
		})
	}
}

// Waiting completed-goal Starts use the agent identity recorded by the real
// Readiness Move; pane-only proof cannot override that recorded process.
func checkRecordedGoalAgent(t *testing.T, l Loaded, c Case) {
	t.Helper()
	i := c.After.Identity
	if i.PID <= 0 || i.ProcessStart == "" || c.Ended.Identity.PID != i.PID || c.Ended.Identity.ProcessStart != i.ProcessStart || !c.Exited || len(c.Sends) != 0 || c.Count != nil || c.Prompt != "" || c.Problem != "" {
		t.Fatalf("completed goal lost its readiness-recorded no-input agent: %+v", c)
	}
	owner := runner.Owned{}
	for _, o := range l.Manifest.Owned {
		if o.InstanceID == i.Instance && o.LaunchToken == i.Launch {
			owner = o
		}
	}
	if owner.PID != i.PID || owner.ProcessStart != i.ProcessStart || owner.PanePID != i.PID || owner.PaneStart != i.ProcessStart || !owner.Exited || owner.ObservedTurns != 0 {
		t.Fatalf("completed goal ignored the actual Readiness Move identity: %+v", owner)
	}
	if gone, err := runner.OwnedProcessGone(owner); err != nil || !gone {
		t.Fatalf("readiness-recorded agent exit unproved: %t %v", gone, err)
	}
	for _, capture := range []*Capture{c.Before, &c.After, &c.Ended} {
		if capture == nil {
			t.Fatal("completed goal omitted its no-input boundary")
		}
		var raw runner.Snapshot
		if err := readJSON(l.Root, capture.IdentityRef, &raw); err != nil || len(raw.Tables["spawns"]) != 1 {
			t.Fatalf("completed goal agent snapshot unavailable: %+v %v", raw, err)
		}
		row := raw.Tables["spawns"][0]
		_, hasTurns := row["turn_starts"]
		if row["pid"] == nil || row["proc_starttime"] == nil || runner.Number(row, "pid") != int64(i.PID) || runner.Text(row, "proc_starttime") != i.ProcessStart || !hasTurns || row["turn_starts"] == nil || runner.Number(row, "turn_starts") != 0 {
			t.Fatalf("waiting goal rewrote/cleared its real agent or turn evidence: %+v", row)
		}
	}
	if err := checkStart(l, c); err != nil {
		t.Fatalf("readiness-recorded goal Start rejected: %v", err)
	}
	if c.Kind == "resume" {
		if err := checkResumeArgv(l, c, i.Session); err != nil {
			t.Fatal(err)
		}
	} else if err := checkGoalReuseArgv(l, c); err != nil {
		t.Fatal(err)
	}
	t.Run(c.Role+"-recorded-agent-refusals", func(t *testing.T) {
		changed := c.After
		changed.Identity.PID, changed.Identity.ProcessStart, _ = bindingfix.Child(t)
		if err := checkCaptureBinding(l, changed); err == nil || err.Error() != "capture identity differs from raw snapshot" {
			t.Fatalf("changed readiness agent gained authority: %v", err)
		}
		missing := l
		missing.Manifest.Artifacts = map[string]runner.Artifact{}
		for ref, artifact := range l.Manifest.Artifacts {
			if ref != c.After.IdentityRef {
				missing.Manifest.Artifacts[ref] = artifact
			}
		}
		if err := checkCaptureEvidence(missing, c.After); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "unindexed evidence reference") {
			t.Fatalf("unindexed readiness agent snapshot was accepted: %v", err)
		}
	})
}

func (f *specimen) indentGoalRPC(t *testing.T) {
	t.Helper()
	writer, err := runner.NewEvidence(filepath.Join(t.TempDir(), "rpc-writer"))
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.JSON("goal-rpc.json", f.b.Goal.RPC); err != nil {
		t.Fatal(err)
	}
	if err := writer.JSON("readiness.json", f.b); err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{"goal-rpc.json": f.b.Goal.RPC.Ref, "readiness.json": "raw/readiness.json"} {
		raw, err := runner.Read(writer.Root, from)
		if err != nil {
			t.Fatal(err)
		}
		f.Put(to, raw)
	}
	f.Reindex()
}

// Round 8: real MarshalIndent nesting, not manually manufactured whitespace.
func TestCodexReadinessGoalRPCLoad(t *testing.T) {
	for _, phase := range []string{"paused-goal", "completed-goal"} {
		for _, mode := range []string{"indentation", "id", "method", "params", "thread", "status", "objective", "timestamp", "missing-exchange", "extra-exchange", "invalid-raw"} {
			t.Run(phase+"/"+mode, func(t *testing.T) {
				f := goalSpecimen(t, phase)
				f.save()
				f.indentGoalRPC(t)
				var err error
				var standalone GoalRPC
				var bundle Bundle
				if err := json.Unmarshal(f.Read(f.b.Goal.RPC.Ref), &standalone); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(f.Read("raw/readiness.json"), &bundle); err != nil {
					t.Fatal(err)
				}
				if bytes.Equal(standalone.Exchanges[0].Request, bundle.Goal.RPC.Exchanges[0].Request) {
					t.Fatal("fixture erased the standalone/bundle indentation difference")
				}
				if mode != "indentation" {
					switch mode {
					case "id", "method", "params":
						var request map[string]any
						if err := json.Unmarshal(standalone.Exchanges[2].Request, &request); err != nil {
							t.Fatal(err)
						}
						switch mode {
						case "id":
							request["id"] = 42
						case "method":
							request["method"] = "thread/goal/get"
						case "params":
							request["params"].(map[string]any)["extra"] = "must not disappear"
						}
						standalone.Exchanges[2].Request, _ = json.Marshal(request)
					case "thread":
						standalone.Thread = "40000000-0000-4000-8000-000000000009"
					case "status":
						standalone.Status = "active"
					case "objective":
						standalone.Objective += " changed"
					case "timestamp":
						standalone.ExitedAt = standalone.ExitedAt.Add(time.Nanosecond)
					case "missing-exchange":
						standalone.Exchanges = standalone.Exchanges[:3]
					case "extra-exchange":
						standalone.Exchanges = append(standalone.Exchanges, standalone.Exchanges[3])
					}
					if mode == "invalid-raw" {
						// Invalid raw JSON cannot be emitted by MarshalIndent. Corrupt
						// only this private artifact, then reseal its index.
						raw := f.Read(standalone.Ref)
						raw = bytes.Replace(raw, []byte(`"method": "initialize"`), []byte(`"method": ]`), 1)
						if json.Valid(raw) {
							t.Fatal("invalid-fragment control did not alter the artifact")
						}
						f.Put(standalone.Ref, raw)
					} else {
						f.JSON(standalone.Ref, standalone)
					}
					f.Reindex()
				}
				_, err = Load(f.Root)
				if mode == "indentation" {
					if err != nil {
						t.Fatalf("whitespace-only RPC round trip failed: %v", err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "goal RPC differs from retained exchange") {
					t.Fatalf("retained RPC %s escaped exact comparison: %v", mode, err)
				}
				if mode == "invalid-raw" {
					var syntax *json.SyntaxError
					if !errors.As(err, &syntax) {
						t.Fatalf("invalid RPC fragment lost its decode/normalization error: %v", err)
					}
				}
			})
		}
	}
}

// Round 8: keep the old paid charge and its recorded, independent verdict.
func contingencyCampaign(t *testing.T, share, verdict string) Campaign {
	t.Helper()
	f := startupSpecimen(t, "startup-prompt")
	if share == "paused-goal-contingency" {
		f = goalSpecimen(t, "paused-goal")
	}
	// This allowance control deliberately isolates one original-share charge
	// in a private copy; the registered positive retains its full live ledger.
	charge := *f.b.Cases[0].Count
	charge.Share = "startup"
	if share == "paused-goal-contingency" {
		charge.Share = "paused-goal"
	}
	f.b.Cases[0].Count = &charge
	f.b.Counts = Counts{Schema: Schema, Campaign: f.b.Campaign.ID, Codex: 1, Charges: []Charge{charge}}
	if charge.Share == "startup" {
		f.b.Counts.Startup = 1
	} else {
		f.b.Counts.Paused = 1
	}
	c := f.b.Campaign
	c.Root = t.TempDir()
	f.b.Campaign = c
	f.b.Counts.Campaign = c.ID
	f.save()
	if share == "paused-goal-contingency" {
		// Keep the earlier load-only envelope controls specific to the real
		// diagnosed defect when the new admission check validates artifacts.
		f.modeledObservations(t)
		f.indentGoalRPC(t)
	}
	putTestJSON(t, filepath.Join(c.Root, "counts.json"), f.b.Counts)
	receipt := Receipt{Schema: Schema, Campaign: c.ID, Attempt: f.b.Attempt, Evidence: f.Root}
	putTestJSON(t, filepath.Join(c.Root, "attempts", receipt.Attempt+"-started.json"), receipt)
	receipt.Finished, receipt.Exited = true, f.b.Cleanup
	putTestJSON(t, filepath.Join(c.Root, "attempts", receipt.Attempt+"-finished.json"), receipt)
	if err := os.Remove(filepath.Join(f.Root, "verdict.json")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if verdict != "missing" {
		if verdict == "unreadable" {
			if err := os.Mkdir(filepath.Join(f.Root, "verdict.json"), 0700); err != nil {
				t.Fatal(err)
			}
		} else {
			results := []runner.Result{{SignalID: f.b.Phase, Status: verdict}}
			if verdict == "fail" {
				results = []runner.Result{{SignalID: "load/" + f.b.Attempt, Status: "fail"}, {SignalID: f.b.Phase, Status: "not_completed"}}
			}
			putTestJSON(t, filepath.Join(f.Root, "verdict.json"), runner.Verdict{Schema: Schema, RunID: f.b.RunID, Phase: f.m.Phase, Candidate: f.m.Candidate, ProviderVersion: f.m.ProviderVersion, Status: verdict, Results: results})
		}
	}
	f.Reindex()
	return c
}

func TestCodexReadinessContingencyShares(t *testing.T) {
	for _, share := range []string{"startup-contingency", "paused-goal-contingency"} {
		for _, mode := range []string{"not_completed", "fail", "pass", "missing", "unreadable", "uncharged", "another-case", "second-charge"} {
			t.Run(share+"/"+mode, func(t *testing.T) {
				verdict := mode
				if mode == "uncharged" || mode == "another-case" || mode == "second-charge" {
					verdict = "not_completed"
				}
				c := contingencyCampaign(t, share, verdict)
				caseID, counter := "startup-prompt", "startup_contingency"
				if share == "paused-goal-contingency" {
					caseID, counter = "paused-goal-fixture", "paused_goal_contingency"
				}
				if mode == "uncharged" {
					putTestJSON(t, filepath.Join(c.Root, "counts.json"), Counts{Schema: Schema, Campaign: c.ID})
				}
				if mode == "another-case" {
					caseID = "completed-goal-fixture"
				}
				before, err := os.ReadFile(filepath.Join(c.Root, "counts.json"))
				if err != nil {
					t.Fatal(err)
				}
				allowed := mode == "not_completed" || mode == "second-charge" || mode == "fail" && share == "paused-goal-contingency"
				if mode != "another-case" {
					err = checkTaskTwoAllowance(c, share)
					if (err == nil) != allowed {
						t.Errorf("contingency admission allowed=%t: %v", allowed, err)
					}
				}
				n, charge, err := ChargeSend(c, caseID, "round-8-contingency", share, "codex", time.Now())
				if !allowed {
					if err == nil || charge != (Charge{}) {
						t.Fatalf("ineligible contingency got a charge: %+v %v", charge, err)
					}
					after, readErr := os.ReadFile(filepath.Join(c.Root, "counts.json"))
					if readErr != nil || !bytes.Equal(before, after) {
						t.Fatalf("refused contingency changed charged history: %v", readErr)
					}
					return
				}
				if err != nil || charge.Share != share || charge.Case != caseID || n.Codex != len(n.Charges) || n.Codex != 2 || n.Startup+n.Paused != 1 {
					t.Fatalf("separate contingency charge failed: %+v %+v %v", n, charge, err)
				}
				var persisted map[string]any
				if err := readJSON(c.Root, "counts.json", &persisted); err != nil || persisted[counter] != float64(1) {
					t.Fatalf("contingency lost its own counter %s: %v %v", counter, persisted, err)
				}
				if err := checkTaskTwoAllowance(c, share); err == nil {
					t.Error("second contingency passed admission")
				}
				before, _ = os.ReadFile(filepath.Join(c.Root, "counts.json"))
				if _, _, err := ChargeSend(c, caseID, "round-8-third", share, "codex", time.Now()); err == nil {
					t.Error("second contingency was charged")
				}
				after, _ := os.ReadFile(filepath.Join(c.Root, "counts.json"))
				if !bytes.Equal(before, after) {
					t.Fatal("cap refusal rewrote the ledger")
				}
				persisted[counter] = 0
				putTestJSON(t, filepath.Join(c.Root, "counts.json"), persisted)
				if _, err := LoadCounts(c); err == nil {
					t.Fatal("new share's counter/charge mismatch validated")
				}
			})
		}
	}
}

// CR-2q-R8-1: one bound load failure cannot excuse a different contradiction.
// Each private copy holds the same bound attempt/verdict/15-charge history.
func contingencyLoadFixture(t *testing.T) (*specimen, Campaign, Counts, Charge, Receipt, runner.Verdict) {
	t.Helper()
	f := goalSpecimen(t, "paused-goal")
	c := f.b.Campaign
	c.Root = t.TempDir()
	f.b.Campaign = c
	counts := specimenFor(t, "waiting-path").b.Counts
	counts.Campaign = c.ID
	if counts.Codex != 13 || counts.Planned != 12 || counts.Waiting != 1 {
		t.Fatal("control lacks the retained 13-charge matrix history")
	}
	startup := *startupSpecimen(t, "startup-prompt").b.Cases[0].Count
	startup.ID, startup.Attempt = "round18-original-startup", "round18-startup"
	startup.Share = "startup"
	paused := *f.b.Cases[0].Count
	paused.ID = "round18-original-paused"
	paused.Share = "paused-goal"
	f.b.Cases[0].Count = &paused
	counts.Charges = append(counts.Charges, startup, paused)
	counts.Startup, counts.Paused, counts.Codex = 1, 1, 15
	f.b.Counts = counts
	// The original hookless resume never reached argv or an explicit case
	// stop. Retain that behavioral gap while testing independent load proof.
	resumed := &f.b.Cases[1]
	f.bindProcess(t, f.owner(t, *resumed), 0, "")
	resumed.LaunchArgvRef, resumed.LaunchProcess = "", nil
	resumed.Exited, resumed.ExitedAt = false, time.Time{}
	resumed.Pause, resumed.Ended = runner.Command{}, Capture{}
	resumed.Problem = ErrMissing.Error() + ": owned Start has not recorded an agent process identity"
	o := &f.m.Owned[f.owner(t, *resumed)]
	o.Exited, o.StoppedAt, o.AllowPaneExit = false, time.Time{}, false
	pid, start, stop := bindingfix.Child(t)
	stop()
	for ref := range f.m.Artifacts {
		if !strings.HasSuffix(ref, "-identity.json") && !strings.HasSuffix(ref, "-store.json") {
			continue
		}
		var snapshot runner.Snapshot
		if json.Unmarshal(f.Read(ref), &snapshot) != nil {
			continue
		}
		changed := false
		for _, row := range snapshot.Tables["spawns"] {
			if runner.Text(row, "instance_id") == resumed.After.Identity.Instance && runner.Text(row, "launch_token") == resumed.After.Identity.Launch {
				row["pid"], row["proc_starttime"], row["pane_pid"], row["pane_starttime"] = nil, nil, pid, start
				changed = true
			}
		}
		if changed {
			f.JSON(ref, snapshot)
		}
	}
	f.b.Cleanup = false
	// Isolate the RPC representation defect from unobserved rollout absence.
	f.modeledObservations(t)
	f.indentGoalRPC(t)
	var standalone GoalRPC
	var embedded Bundle
	if err := json.Unmarshal(f.Read(f.b.Goal.RPC.Ref), &standalone); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(f.Read("raw/readiness.json"), &embedded); err != nil {
		t.Fatal(err)
	}
	left, err := json.Marshal(standalone)
	if err != nil {
		t.Fatal(err)
	}
	right, err := json.Marshal(embedded.Goal.RPC)
	if err != nil || !bytes.Equal(left, right) || bytes.Equal(standalone.Exchanges[0].Request, embedded.Goal.RPC.Exchanges[0].Request) {
		t.Fatalf("original RPC must differ only in indentation: %v", err)
	}
	if err := counts.Validate(); err != nil {
		t.Fatal(err)
	}
	putTestJSON(t, filepath.Join(c.Root, "counts.json"), counts)
	receipt := Receipt{Schema: Schema, Campaign: c.ID, Attempt: paused.Attempt, Evidence: f.Root}
	putTestJSON(t, filepath.Join(c.Root, "attempts", receipt.Attempt+"-started.json"), receipt)
	receipt.Finished = true
	putTestJSON(t, filepath.Join(c.Root, "attempts", receipt.Attempt+"-finished.json"), receipt)
	load := "load/" + f.Root
	verdict := runner.Verdict{Schema: Schema, Phase: "codex-readiness", Status: "fail", Results: []runner.Result{
		{SignalID: load, Status: "fail", Reason: "goal RPC differs from retained exchange\nrequired evidence unavailable\nrequired evidence unavailable"},
		{SignalID: load + "/runtime/phase", Status: "not_completed", Reason: resumed.Problem},
	}}
	putTestJSON(t, filepath.Join(f.Root, "verdict.json"), verdict)
	return f, c, counts, paused, receipt, verdict
}

func TestCodexReadinessContingencyLoadFailure(t *testing.T) {
	for _, mode := range []string{"artifact-integrity", "rpc-thread", "rpc-status", "rpc-objective", "rpc-malformed", "representation-equal", "missing-root", "different-root", "indentation-only"} {
		t.Run(mode, func(t *testing.T) {
			f, c, counts, paused, _, verdict := contingencyLoadFixture(t)
			sealed := map[string][]byte{}
			for _, ref := range []string{"manifest.json", "raw/readiness.json", f.b.Goal.RPC.Ref, "verdict.json", f.b.Cases[0].Start.Stderr} {
				sealed[ref] = f.Read(ref)
			}
			ledger, err := os.ReadFile(filepath.Join(c.Root, "counts.json"))
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "representation-equal":
				// TR-2q-6: retain the same load-FAIL claim, but remove its
				// actual representation defect from both private artifacts.
				for _, ref := range []string{f.b.Goal.RPC.Ref, "raw/readiness.json"} {
					var compact bytes.Buffer
					if err := json.Compact(&compact, sealed[ref]); err != nil {
						t.Fatal(err)
					}
					f.Put(ref, compact.Bytes())
				}
				f.Reindex()
			case "artifact-integrity":
				// Leave the original index sealed: this must be an integrity
				// failure, not a different semantic specimen or verdict reason.
				ref := f.b.Cases[0].Start.Stderr
				f.Put(ref, append(append([]byte(nil), sealed[ref]...), []byte("altered indexed bytes")...))
			case "rpc-thread", "rpc-status", "rpc-objective", "rpc-malformed":
				var rpc GoalRPC
				if err := json.Unmarshal(sealed[f.b.Goal.RPC.Ref], &rpc); err != nil {
					t.Fatal(err)
				}
				if mode == "rpc-malformed" {
					raw := bytes.Replace(sealed[rpc.Ref], []byte(`"method": "initialize"`), []byte(`"method": ]`), 1)
					if json.Valid(raw) {
						t.Fatal("malformed RPC control remained valid")
					}
					f.Put(rpc.Ref, raw)
				} else {
					var request map[string]any
					if err := json.Unmarshal(rpc.Exchanges[2].Request, &request); err != nil {
						t.Fatal(err)
					}
					field := map[string]string{"rpc-thread": "threadId", "rpc-status": "status", "rpc-objective": "objective"}[mode]
					request["params"].(map[string]any)[field] = "changed semantic value"
					rpc.Exchanges[2].Request, _ = json.Marshal(request)
					f.JSON(rpc.Ref, rpc)
				}
				// Reseal only the changed private RPC artifact. Genuine semantic
				// disagreement must refuse independently of artifact hashing.
				f.Reindex()
			case "missing-root":
				parked := filepath.Join(t.TempDir(), "parked-original")
				if err := os.Rename(f.Root, parked); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := os.Rename(parked, f.Root); err != nil {
						t.Fatal(err)
					}
				}()
			case "different-root":
				changed := verdict
				changed.Results = append([]runner.Result(nil), verdict.Results...)
				changed.Results[0].SignalID = "load/" + filepath.Join(t.TempDir(), "different-root")
				putTestJSON(t, filepath.Join(f.Root, "verdict.json"), changed)
			}
			want := pausedContingencyLoadDiagnostic
			if mode == "representation-equal" {
				want += ": retained RPC has no indentation-only exchange difference"
			}
			if mode == "different-root" {
				want = "contingency refuses a measured product failure"
			}
			refused := func(err error) bool {
				if mode == "missing-root" {
					return errors.Is(err, os.ErrNotExist)
				}
				return err != nil && strings.Contains(err.Error(), want)
			}
			history := map[string][]byte{}
			for _, path := range []string{
				filepath.Join(c.Root, "attempts", paused.Attempt+"-started.json"),
				filepath.Join(c.Root, "attempts", paused.Attempt+"-finished.json"),
				filepath.Join(f.Root, "manifest.json"), filepath.Join(f.Root, "raw/readiness.json"),
				filepath.Join(f.Root, "verdict.json"), filepath.Join(f.Root, f.b.Goal.RPC.Ref),
				filepath.Join(f.Root, f.b.Cases[0].Start.Stderr),
			} {
				raw, err := os.ReadFile(path)
				if mode == "missing-root" && os.IsNotExist(err) {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				history[path] = raw
			}
			if mode == "representation-equal" {
				for ref := range f.m.Artifacts {
					history[filepath.Join(f.Root, ref)] = f.Read(ref)
				}
			}
			admission := checkTaskTwoAllowance(c, "paused-goal-contingency")
			if mode == "indentation-only" {
				if admission != nil {
					t.Fatalf("diagnosed indentation-only failure refused: %v", admission)
				}
			} else if !refused(admission) {
				t.Errorf("unsafe load failure %s admitted or lost diagnostic %q: %v", mode, want, admission)
			}
			after, charge, issueErr := ChargeSend(c, paused.Case, "round18-paused-contingency", "paused-goal-contingency", "codex", paused.At.AddDate(0, 0, 1))
			if mode == "indentation-only" {
				if issueErr != nil || after.Codex != 16 || len(after.Charges) != 16 || after.Paused != 1 || after.PausedContingency != 1 || charge.Share != "paused-goal-contingency" || !reflect.DeepEqual(after.Charges[:15], counts.Charges) || after.Charges[15] != charge {
					t.Fatalf("safe load exception lost send 16/original charges: %+v %+v %v", after, charge, issueErr)
				}
				persisted, err := LoadCounts(c)
				if err != nil || !reflect.DeepEqual(persisted, after) {
					t.Fatalf("safe load exception did not persist the exact 16 charges: %+v %v", persisted, err)
				}
			} else {
				if !refused(issueErr) || charge != (Charge{}) {
					t.Errorf("unsafe load failure issued a charge: %+v %v", charge, issueErr)
				}
				raw, err := os.ReadFile(filepath.Join(c.Root, "counts.json"))
				if err != nil || !bytes.Equal(raw, ledger) {
					t.Fatalf("refused load failure changed the original 15 charges: %v", err)
				}
			}
			for path, before := range history {
				if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, before) {
					t.Fatalf("contingency admission rewrote retained evidence/receipt %s: %v", path, err)
				}
			}
		})
	}
}

// Repair 8: ExecutePhase retains the analyzer's campaign/load-only envelope.
// Keep the same real fixture charge, manifest and immutable attempt receipts.
func TestCodexReadinessContingencyLiveEnvelope(t *testing.T) {
	for _, share := range []string{"startup-contingency", "paused-goal-contingency"} {
		modes := []string{"campaign", "wrong-campaign", "wrong-provider", "product-fail"}
		if share == "paused-goal-contingency" {
			modes = append(modes, "load-only", "load-only-phase", "wrong-root", "wrong-phase-root")
		}
		for _, mode := range modes {
			t.Run(share+"/"+mode, func(t *testing.T) {
				c := contingencyCampaign(t, share, "not_completed")
				before, err := LoadCounts(c)
				if err != nil || len(before.Charges) != 1 {
					t.Fatalf("original charged fixture unavailable: %+v %v", before, err)
				}
				original := before.Charges[0]
				var receipt Receipt
				if err := readJSON(c.Root, "attempts/"+original.Attempt+"-started.json", &receipt); err != nil {
					t.Fatal(err)
				}
				manifest, err := runner.ReadManifest(receipt.Evidence)
				if err != nil {
					t.Fatal(err)
				}
				phase := "startup-prompt"
				if share == "paused-goal-contingency" {
					phase = "paused-goal"
				}
				v := runner.Verdict{Schema: Schema, RunID: c.ID, Phase: "codex-readiness", Candidate: manifest.Candidate, ProviderVersion: c.CodexVersion, Status: "not_completed",
					Results: []runner.Result{
						{SignalID: phase + "/evidence", Status: "pass", Expected: "complete compatible indexed phase evidence", Observed: receipt.Evidence},
						{SignalID: phase + "/exercise", Status: "pass", Observed: true},
						{SignalID: phase + "/runtime/phase", Status: "not_completed", Reason: "process identity unavailable", Evidence: []string{"commands.jsonl"}},
					},
				}
				wantError := ""
				switch mode {
				case "wrong-campaign":
					v.RunID = c.ID + "-foreign"
					wantError = "contingency verdict identity mismatch"
				case "wrong-provider":
					v.ProviderVersion = "codex-cli 0.165.0"
					wantError = "contingency verdict identity mismatch"
				case "product-fail":
					v.Status = "fail"
					v.Results = append(v.Results, runner.Result{SignalID: phase + "/startup", Status: "fail", Reason: "controlled product contradiction"})
					wantError = "contingency refuses a measured product failure"
				case "load-only", "load-only-phase", "wrong-root", "wrong-phase-root":
					// paused-goal-1's metadata-empty analyzer shape. Only the
					// temporary evidence root replaces the live VM path.
					v.RunID, v.Candidate, v.ProviderVersion, v.Status = "", "", "", "fail"
					load := "load/" + receipt.Evidence
					v.Results = []runner.Result{
						{SignalID: load, Status: "fail", Reason: "goal RPC differs from retained exchange\nrequired evidence unavailable\nrequired evidence unavailable", Expected: "complete compatible indexed evidence"},
						{SignalID: load + "/runtime/cleanup", Status: "not_completed", Reason: "owned process exit unverified; inspect before reusing\nprocess identity unavailable", Evidence: []string{"commands.jsonl"}},
						{SignalID: load + "/runtime/phase", Status: "not_completed", Reason: "required evidence unavailable: owned Start has not recorded an agent process identity", Evidence: []string{"commands.jsonl"}},
						{SignalID: load + "/runtime/runtime-cleanup", Status: "not_completed", Reason: "owned process exit unverified; private runtime directory retained", Evidence: []string{"commands.jsonl"}},
					}
					if mode == "load-only-phase" {
						// ExecutePhase may append this raw phase problem instead.
						v.Results[2].SignalID = "phase"
					}
					if mode == "wrong-root" {
						v.Results[0].SignalID = "load/" + filepath.Join(t.TempDir(), "foreign-evidence")
						wantError = "contingency refuses a measured product failure"
					}
					if mode == "wrong-phase-root" {
						v.Results[2].SignalID = "load/" + filepath.Join(t.TempDir(), "foreign-evidence") + "/runtime/phase"
						wantError = "contingency requires an eligible non-PASS verdict"
					}
				}
				putTestJSON(t, filepath.Join(receipt.Evidence, "verdict.json"), v)
				history := map[string][]byte{}
				for _, path := range []string{filepath.Join(c.Root, "counts.json"), filepath.Join(c.Root, "attempts", original.Attempt+"-started.json"), filepath.Join(c.Root, "attempts", original.Attempt+"-finished.json"), filepath.Join(receipt.Evidence, "manifest.json"), filepath.Join(receipt.Evidence, "raw/readiness.json"), filepath.Join(receipt.Evidence, "verdict.json")} {
					raw, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					history[path] = raw
				}
				allowErr := checkTaskTwoAllowance(c, share)
				if wantError == "" && allowErr != nil || wantError != "" && (allowErr == nil || allowErr.Error() != wantError) {
					t.Fatalf("live envelope admission want %q: %v", wantError, allowErr)
				}
				path := filepath.Join(c.Root, "counts.json")
				if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, history[path]) {
					t.Fatalf("read-only admission changed counts: %v", err)
				}
				after, charge, issueErr := ChargeSend(c, original.Case, "live-envelope-contingency", share, "codex", time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))
				if wantError != "" {
					if issueErr == nil || issueErr.Error() != wantError || charge != (Charge{}) {
						t.Fatalf("refused envelope gained issue authority, want %q: %+v %v", wantError, charge, issueErr)
					}
				} else {
					if issueErr != nil || charge.Share != share || charge.Case != original.Case || after.Codex != before.Codex+1 || len(after.Charges) != 2 || after.Charges[0] != original || after.Charges[1] != charge || after.Startup+after.Paused != 1 || after.StartupContingency+after.PausedContingency != 1 {
						t.Fatalf("bound live envelope lost distinct charged history: %+v %+v %v", after, charge, issueErr)
					}
					persisted, err := LoadCounts(c)
					if err != nil || !reflect.DeepEqual(persisted, after) {
						t.Fatalf("issued contingency differs from persisted counts: %+v %v", persisted, err)
					}
					delete(history, path) // Only a successful issue may replace it.
				}
				for path, before := range history {
					if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, before) {
						t.Fatalf("admission/issue changed retained accounting or evidence %s: %v", path, err)
					}
				}
			})
		}
	}
}

func TestCodexReadinessCampaignCap18(t *testing.T) {
	for _, share := range []string{"planned", "waiting", "repair", "startup", "paused-goal", "completed-goal", "startup-contingency", "paused-goal-contingency", "legacy-15"} {
		t.Run(share, func(t *testing.T) {
			c := Campaign{ID: "cap-18", Root: t.TempDir()}
			n := Counts{Schema: Schema, Campaign: c.ID, Planned: 12, Waiting: 1, Repair: 2, Startup: 1, Paused: 1, Complete: 1}
			planned := []string{"fresh-ordinary", "fresh-separate-enter", "fresh-immediate", "reuse-codex-ordinary", "reuse-codex-separate-enter", "reuse-codex-immediate", "reuse-claude-ordinary", "reuse-claude-separate-enter", "reuse-claude-immediate", "resume-ordinary", "resume-separate-enter", "resume-immediate"}
			caseID := taskTwoCase(share)
			switch share {
			case "planned":
				n.Planned, n.Repair, caseID = 11, 3, planned[11]
			case "waiting":
				n.Waiting, n.Repair, caseID = 0, 3, "fresh-waiting-path"
			case "repair":
				caseID = planned[0]
			case "startup":
				n.Startup, n.Repair = 0, 3
			case "paused-goal":
				n.Paused, n.Repair = 0, 3
			case "completed-goal":
				n.Complete, n.Repair = 0, 3
			case "startup-contingency", "paused-goal-contingency":
				base := contingencyCampaign(t, share, "not_completed")
				c = base
				n.Campaign = c.ID
				// Preserve the actual prior attempt/charge; add the matrix history.
				prior, err := LoadCounts(c)
				if err != nil {
					t.Fatal(err)
				}
				n.Charges = append(n.Charges, prior.Charges...)
				caseID = "startup-prompt"
				if share == "paused-goal-contingency" {
					caseID = "paused-goal-fixture"
				}
			case "legacy-15":
				n.Repair, n.Complete = 0, 0
			}
			for _, id := range planned[:n.Planned] {
				n.Charges = append(n.Charges, Charge{Case: id, Share: "planned"})
			}
			for i := 0; i < n.Waiting; i++ {
				n.Charges = append(n.Charges, Charge{Case: "fresh-waiting-path", Share: "waiting"})
			}
			for i := 0; i < n.Repair; i++ {
				n.Charges = append(n.Charges, Charge{Case: planned[0], Share: "repair"})
			}
			for _, extra := range []struct {
				share string
				count int
			}{{"startup", n.Startup}, {"paused-goal", n.Paused}, {"completed-goal", n.Complete}} {
				for i := 0; i < extra.count; i++ {
					if len(n.Charges) > 0 && n.Charges[0].Share == extra.share {
						continue
					}
					n.Charges = append(n.Charges, Charge{Case: taskTwoCase(extra.share), Share: extra.share})
				}
			}
			for i := range n.Charges {
				if n.Charges[i].ID == "" {
					n.Charges[i].ID, n.Charges[i].Attempt, n.Charges[i].At = fmt.Sprintf("cap-%d", i), "cap-history", time.Now().UTC()
				}
			}
			n.Codex = len(n.Charges)
			if err := n.Validate(); err != nil {
				t.Fatalf("valid boundary history: %v", err)
			}
			putTestJSON(t, filepath.Join(c.Root, "counts.json"), n)
			if share == "legacy-15" {
				raw, err := json.Marshal(n)
				if err != nil {
					t.Fatal(err)
				}
				var legacy map[string]any
				if err := json.Unmarshal(raw, &legacy); err != nil {
					t.Fatal(err)
				}
				delete(legacy, "startup_contingency")
				delete(legacy, "paused_goal_contingency")
				putTestJSON(t, filepath.Join(c.Root, "counts.json"), legacy)
			}
			before, _ := os.ReadFile(filepath.Join(c.Root, "counts.json"))
			if share == "legacy-15" {
				if n.Codex != 15 || bytes.Contains(before, []byte("contingency")) {
					t.Fatal("legacy specimen is not the unchanged 15-charge shape")
				}
				if _, err := LoadCounts(c); err != nil {
					t.Fatal(err)
				}
				for _, plain := range []string{"startup", "paused-goal"} {
					if err := checkTaskTwoAllowance(c, plain); err == nil {
						t.Errorf("plain %s cap was expanded", plain)
					}
				}
			} else {
				if n.Codex != 18 {
					t.Fatalf("boundary has %d charges", n.Codex)
				}
				if _, charge, err := ChargeSend(c, caseID, "nineteenth", share, "codex", time.Now()); err == nil || charge != (Charge{}) {
					t.Fatalf("campaign admitted charge 19 from %s: %+v %v", share, charge, err)
				}
				// Validate must reject an otherwise internally consistent 19 too.
				n.Codex++
				n.Repair++
				n.Charges = append(n.Charges, Charge{ID: "nineteenth", Case: planned[0], Share: "repair", Attempt: "nineteenth", At: time.Now().UTC()})
				if err := n.Validate(); err == nil {
					t.Fatal("Validate admitted a consistent total of 19")
				}
			}
			after, _ := os.ReadFile(filepath.Join(c.Root, "counts.json"))
			if !bytes.Equal(before, after) {
				t.Fatal("read/refused charge changed retained counts")
			}
		})
	}
}

// Round 8: the store retains SQL NULL agent identity throughout. Procfs argv
// and pane exit must be separate evidence, never a manufactured agent binding.
func TestCodexReadinessGoalPaneProcess(t *testing.T) {
	for _, mode := range []string{"paused", "completed", "agent-precedence", "partial-agent", "replaced-agent", "pane-changed", "pane-changed-during-read", "argv-read-error", "wrapper", "non-native", "missing-resume", "wrong-thread", "reuse-native", "unreadable", "missing-end", "wrong-end", "alive", "fixture-substitution", "helper-substitution", "default-owner"} {
		t.Run(mode, func(t *testing.T) {
			e := phaseFixture(t)
			t.Setenv("HOME", e.c.Home)
			db := filepath.Join(e.c.Home, ".config/agent-director/state.db")
			if _, err := apitest.InitStore(db); err != nil {
				t.Fatal(err)
			}
			var err error
			e.c.Store, e.c.StoreSchema, err = storeIdentity(context.Background(), e.c.Home)
			if err != nil {
				t.Fatal(err)
			}
			e.c.CodexPath = filepath.Join(t.TempDir(), "codex")
			thread := "30000000-0000-4000-8000-000000000001"
			args := []string{"resume", thread}
			if mode == "missing-resume" {
				args[0] = "exec"
			} else if mode == "wrong-thread" {
				args[1] = "30000000-0000-4000-8000-000000000099"
			} else if mode == "reuse-native" {
				args = nil
			}
			path := e.c.CodexPath
			if mode == "wrapper" || mode == "non-native" || mode == "reuse-native" {
				path = filepath.Join(t.TempDir(), mode)
			}
			pid, start, stop := goalArgvChild(t, path, args...)
			id := "live-" + e.r.Manifest.RunID + "-goal-pane"
			opts := []apitest.SpawnOption{apitest.WithAgent("codex"), apitest.WithNoPID(), apitest.WithLifeNumber(1),
				apitest.WithLaunchIdentity(store.LaunchIdentity{Token: "0123456789abcdef", Socket: e.r.Socket, PaneID: "%0", PanePID: pid, PaneStarttime: start})}
			if mode == "agent-precedence" || mode == "partial-agent" || mode == "replaced-agent" {
				agentPID, agentStart, _ := bindingfix.Child(t)
				opts = append(opts, apitest.WithPID(agentPID), apitest.WithProcStarttime(agentStart))
				if mode == "partial-agent" {
					opts = append(opts, apitest.WithProcStarttime(""))
				}
			}
			if _, err := apitest.SeedSpawn(db, id, "pending", e.c.CWD, "off", thread, false, opts...); err != nil {
				t.Fatal(err)
			}
			i, snapshot, err := ReadIdentity(context.Background(), e.c, id)
			if err != nil {
				t.Fatal(err)
			}
			e.o.Phase, e.b.Phase, e.b.Campaign = "paused-goal", "paused-goal", e.c
			if mode == "completed" || mode == "reuse-native" {
				e.o.Phase, e.b.Phase = "completed-goal", "completed-goal"
			}
			e.r.Manifest.Owned = []runner.Owned{{Agent: "codex", InstanceID: id, Socket: e.r.Socket, CWD: e.c.CWD, Started: e.r.Now().UTC(), AllowPaneExit: mode != "default-owner"}}
			if err := e.r.BindOwned(snapshot); err != nil {
				t.Fatal(err)
			}
			c := Case{ID: "goal-resumed-resume-none", Kind: "resume", Role: "goal-resumed", Form: "none", After: Capture{Identity: i}}
			if mode == "reuse-native" {
				c.ID, c.Kind, c.Role = "goal-reused-reuse-codex-none", "reuse-codex", "goal-reused"
			}
			readFailure := errors.New("controlled goal pane argv read failure")
			if mode == "pane-changed-during-read" || mode == "argv-read-error" {
				e.resumeArgv = func(actual Identity) ([]byte, error) {
					if actual.PID != 0 || actual.ProcessStart != "" || !i.SameStart(actual) {
						t.Fatalf("argv reader was given a fabricated agent identity: %+v", actual)
					}
					if mode == "argv-read-error" {
						return nil, readFailure
					}
					raw, err := readNoFollow("/proc/"+strconv.Itoa(pid)+"/cmdline", 1<<20)
					if err != nil {
						return nil, err
					}
					otherPID, otherStart, _ := bindingfix.Child(t)
					s, err := store.Open(db)
					if err != nil {
						return nil, err
					}
					defer s.Close()
					row, err := s.GetSpawn(id)
					if err != nil {
						return nil, err
					}
					res, err := s.RecordLaunchIdentity(id, row.Snapshot.RowVersion, i.Launch, store.LaunchIdentity{Token: i.Launch, Socket: i.Socket, PaneID: i.Pane, PanePID: otherPID, PaneStarttime: otherStart})
					if err != nil || res != store.CondApplied {
						return nil, errors.Join(err, errors.New("fixture pane replacement was not applied"))
					}
					return raw, nil
				}
			}
			want := ""
			switch mode {
			case "agent-precedence", "wrapper", "non-native", "missing-resume", "wrong-thread":
				want = "resumed launch does not name its saved conversation"
			case "reuse-native":
				want = "goal reuse launch does not name its native executable"
			case "partial-agent":
				want = "goal resume has a partial agent process identity"
			case "replaced-agent":
				otherPID, _, _ := bindingfix.Child(t)
				e.r.Manifest.Owned[0].PID = otherPID
				want = "owned agent process identity changed"
			case "pane-changed":
				e.r.Manifest.Owned[0].PaneStart += "0"
				want = "owned pane process identity changed"
			case "pane-changed-during-read":
				want = "owned pane process identity changed"
			case "argv-read-error":
				want = readFailure.Error()
			case "fixture-substitution", "helper-substitution":
				otherPID, otherStart, _ := bindingfix.Child(t)
				e.r.Manifest.Owned[0].PanePID, e.r.Manifest.Owned[0].PaneStart = otherPID, otherStart
				want = "owned pane process identity changed"
			case "unreadable":
				stop() // procfs cmdline is now absent, without replacing its identity.
				want = "goal resume pane process unavailable for launch-session binding"
			case "default-owner":
				want = ErrMissing.Error() + ": owned Start has not recorded an agent process identity"
			}
			err = e.captureResumeArgv(context.Background(), &c, "goal-pane")
			if want != "" {
				if mode == "argv-read-error" && !errors.Is(err, readFailure) {
					t.Fatalf("argv read error identity lost: %v", err)
				}
				if err == nil || err.Error() != want || c.LaunchArgvRef != "" && mode != "agent-precedence" && mode != "wrapper" && mode != "non-native" && mode != "missing-resume" && mode != "wrong-thread" && mode != "reuse-native" {
					t.Fatalf("unsafe goal argv gained authority, want %q: %v", want, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("legitimate NULL-agent goal argv: %v", err)
			}
			if c.After.Identity.PID != 0 || c.After.Identity.ProcessStart != "" || e.r.Manifest.Owned[0].PID != 0 || e.r.Manifest.Owned[0].ProcessStart != "" {
				t.Fatal("pane process was fabricated into an agent identity")
			}
			raw, err := runner.Read(e.r.Evidence.Root, c.LaunchArgvRef)
			if err != nil || !bytes.Equal(raw, []byte(path+"\x00resume\x00"+thread+"\x00")) {
				t.Fatalf("argv did not come from the actual pane-root process: %q %v", raw, err)
			}
			// JSON pins the separate process proof without depending on a new Go
			// type before the source repair. The writer must retain both reads.
			encoded, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			var row struct {
				Process struct {
					Source string `json:"source"`
					PID    int    `json:"pid"`
					Start  string `json:"process_start"`
					Before string `json:"before_identity_ref"`
					After  string `json:"after_identity_ref"`
				} `json:"launch_process"`
			}
			if err := json.Unmarshal(encoded, &row); err != nil || row.Process.Source != "pane" || row.Process.PID != pid || row.Process.Start != start || row.Process.Before == "" || row.Process.After == "" || row.Process.Before == row.Process.After {
				t.Fatalf("argv lacks separately bound before/after process evidence: %s %v", encoded, err)
			}
			for _, ref := range []string{row.Process.Before, row.Process.After} {
				var retained runner.Snapshot
				if err := readJSON(e.r.Evidence.Root, ref, &retained); err != nil || retained.StoreID != e.c.Store || retained.InstanceID != id || len(retained.Tables["spawns"]) != 1 {
					t.Fatalf("argv binding snapshot unavailable: %+v %v", retained, err)
				}
				r := retained.Tables["spawns"][0]
				if r["pid"] != nil || r["proc_starttime"] != nil || runner.Number(r, "pane_pid") != int64(pid) || runner.Text(r, "pane_starttime") != start || runner.Text(r, "launch_token") != i.Launch || runner.Text(r, "tmux_socket") != i.Socket {
					t.Fatalf("separate argv snapshot fabricated/lost launch identity: %+v", r)
				}
			}
			if mode != "alive" {
				stop()
			}
			o := e.r.Manifest.Owned[0]
			o.EndCause = "process_exited"
			if mode == "missing-end" {
				o.EndCause = ""
			} else if mode == "wrong-end" {
				o.EndCause = "superseded"
			}
			gone, exitErr := runner.OwnedProcessGone(o)
			if mode == "alive" {
				if gone || exitErr != nil {
					t.Fatalf("live pane root was treated as exited: %t %v", gone, exitErr)
				}
			} else if mode == "missing-end" || mode == "wrong-end" {
				if gone || exitErr == nil || exitErr.Error() != "pane exit lacks an owned no-agent launch's process_exited cause" {
					t.Fatalf("gone pane without a matching launch end settled: %t %v", gone, exitErr)
				}
			} else if !gone || exitErr != nil {
				t.Fatalf("real same-launch pane exit was not accepted: %t %v", gone, exitErr)
			}
		})
	}
}

// Run against the caller's retained, successfully loaded proof. A null-PID
// exception in checkStart must not accept a missing or transplanted proof.
func checkGoalStartProcessMutations(t *testing.T, l Loaded, c Case) {
	t.Helper()
	for _, mode := range []string{"missing", "source", "pid", "start", "before", "after", "fixture-pid", "helper-pid"} {
		t.Run(c.Role+"-proof-"+mode, func(t *testing.T) {
			raw, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			var row map[string]any
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatal(err)
			}
			proof, ok := row["launch_process"].(map[string]any)
			if !ok {
				t.Fatal("caller did not retain its separate launch process proof")
			}
			want := "goal Start process proof differs from its recorded launch"
			switch mode {
			case "missing":
				delete(row, "launch_process")
				want = "goal Start lacks separately bound pane process evidence"
			case "source":
				proof["source"] = "agent"
			case "pid":
				otherPID, _, _ := bindingfix.Child(t)
				proof["pid"] = otherPID
			case "start":
				proof["process_start"] = proof["process_start"].(string) + "0"
			case "before":
				proof["before_identity_ref"] = l.Bundle.Cases[0].Ended.IdentityRef
			case "after":
				proof["after_identity_ref"] = l.Bundle.Cases[0].Ended.IdentityRef
			case "fixture-pid":
				proof["pid"], proof["process_start"] = l.Bundle.Cases[0].After.Identity.PID, l.Bundle.Cases[0].After.Identity.ProcessStart
			case "helper-pid":
				proof["pid"], proof["process_start"] = l.Bundle.Goal.RPC.Command.PID, l.Bundle.Goal.RPC.Command.ProcessStart
			}
			raw, err = json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var altered Case
			if err := json.Unmarshal(raw, &altered); err != nil {
				t.Fatal(err)
			}
			if err := checkStart(l, altered); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Start accepted %s proof or lost diagnostic %q: %v", mode, want, err)
			}
		})
	}
}

// Registered cr-e37i RPC, independent fixture and actual no-input lifecycle chain.
func goalSpecimen(t *testing.T, phase string) *specimen {
	t.Helper()
	return specimenFor(t, phase)
}

// Controlled saved-session counterfactual only; real goal positives never use it.
// No provider, store, tmux or second transcript parser is introduced.
func (f *specimen) goalContinuation(t *testing.T, prior Case, role, kind string) Case {
	t.Helper()
	raw, err := json.Marshal(prior)
	if err != nil {
		t.Fatal(err)
	}
	var c Case
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	c.ID, c.Role, c.Kind = role+"-"+kind+"-none", role, kind
	c.Baseline, c.Count, c.Size, c.Sends = nil, nil, nil, nil
	if kind == "resume" {
		baseline := prior.Ended
		c.Baseline = &baseline
	}
	i := prior.After.Identity
	i.Launch, i.Pane, i.PID, i.ProcessStart = role+"-launch", role+"-pane", i.PID+1, role+"-process"
	if kind != "resume" {
		i.Session, i.Transcript = "", ""
	}
	at := prior.ExitedAt.Add(time.Second)
	args := []string{prior.Start.Argv[0], "resume", "--instance-id", i.Instance}
	if kind != "resume" {
		args = []string{args[0], "spawn", "--instance-id", i.Instance, "--agent", "codex", "--template", f.b.Campaign.CodexTemplate, "--reuse-finished"}
	}
	c.Start = f.receipt(role+"-start", at, args, map[string]string{"instance_id": i.Instance})
	c.Pause = f.receipt(role+"-pause", at.Add(time.Second), []string{args[0], "pause", "--instance-id", i.Instance}, map[string]any{})
	c.ExitedAt = c.Pause.Ended.Add(time.Millisecond)
	for n, cap := range []*Capture{c.Before, &c.After, &c.Ended} {
		old := *cap
		cap.Identity = i
		cap.Identity.State = "waiting"
		cap.Started, cap.Ended = at.Add(750*time.Millisecond), at.Add(751*time.Millisecond)
		if n == 2 {
			cap.Identity.State = "ended"
			cap.Started, cap.Ended = c.Pause.Ended, c.Pause.Ended
		}
		cap.IdentityRef = "raw/" + role + "/" + filepath.Base(old.IdentityRef)
		f.Put(cap.IdentityRef, f.Read(old.IdentityRef))
		cap.TrailRef = "raw/" + role + "/" + filepath.Base(old.TrailRef)
		event := TrailEvent{Event: "ad.spawn.state_transition", Time: at.Add(500 * time.Millisecond), Instance: i.Instance,
			Prior: "pending", New: "waiting", Trigger: "codex_ready", Cause: "codex_tui_readiness_marker"}
		b, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		f.Put(cap.TrailRef, append(b, '\n'))
		if kind != "resume" {
			cap.RolloutRef, cap.RolloutBytes, cap.RolloutAbsent = "", 0, true
		} else {
			cap.RolloutRef = "raw/" + role + "/" + filepath.Base(old.RolloutRef)
			f.Put(cap.RolloutRef, f.Read(old.RolloutRef))
		}
	}
	var samples []Sample
	for _, sample := range c.Samples {
		if sample.BeforeIdentityRef != "" && sample.AfterIdentityRef != "" && sample.Error == "" && sample.Identity.SameStart(prior.After.Identity) {
			samples = append(samples, sample)
		}
	}
	if len(samples) < 2 {
		t.Fatal("captured Start lacks two owned status boundaries")
	}
	c.Samples = samples[:2]
	for n := range c.Samples {
		s := &c.Samples[n]
		s.Identity, s.Error, s.Unavailable = i, "", ""
		s.State, s.EvidenceSource = "pending", ""
		if n == 1 {
			s.State, s.EvidenceSource = "waiting", "agent_log"
		}
		s.Identity.State = s.State
		s.Scheduled = at.Add(time.Duration(n+1) * PollInterval)
		s.Command = f.receipt(role+"-status-"+s.State, s.Scheduled, []string{args[0], "status", "--instance-id", i.Instance}, nil)
		for _, ref := range []*string{&s.BeforeIdentityRef, &s.AfterIdentityRef} {
			old := *ref
			*ref = "raw/" + role + "/" + filepath.Base(old)
			f.Put(*ref, f.Read(old))
		}
	}
	c.LaunchArgvRef = ""
	if kind == "resume" {
		c.LaunchArgvRef = "raw/" + role + "-argv.bin"
		f.Put(c.LaunchArgvRef, []byte(f.b.Campaign.CodexPath+"\x00resume\x00"+i.Session+"\x00"))
	}
	owned := f.m.Owned[f.owner(t, prior)]
	owned.LaunchToken, owned.PID, owned.ProcessStart = i.Launch, i.PID, i.ProcessStart
	owned.Started, owned.StoppedAt = at, c.ExitedAt
	f.m.Owned = append(f.m.Owned, owned)
	return c
}

func TestCodexReadinessGoalEvidence(t *testing.T) {
	for _, phase := range []string{"paused-goal", "completed-goal"} {
		for _, mode := range []string{"valid", "fixture-share", "fixture-exit", "rpc-origin", "rpc-active", "rpc-thread", "rpc-method", "rpc-response-id", "rpc-unreaped", "preflight", "argv", "no-input-turn", "unsafe-stop", "lost-session", "missing-later"} {
			if phase == "paused-goal" && (mode == "lost-session" || mode == "missing-later") || phase == "completed-goal" && mode == "unsafe-stop" {
				continue
			}
			t.Run(phase+"/"+mode, func(t *testing.T) {
				f := goalSpecimen(t, phase)
				g := f.b.Goal
				fixture, resumed := &f.b.Cases[0], &f.b.Cases[1]
				status, suffix, reason := "fail", "fixture", ""
				switch mode {
				case "valid":
					status = "pass"
				case "fixture-share":
					fixture.Count.Share = "startup"
					fixture.Count.Case = "startup-prompt"
					reason = "goal fixture charged another share or is unwatched"
				case "fixture-exit":
					fixture.Exited = false
					status = "not_completed"
				case "rpc-origin", "rpc-active", "rpc-thread", "rpc-method":
					var request map[string]any
					if err := json.Unmarshal(g.RPC.Exchanges[2].Request, &request); err != nil {
						t.Fatal(err)
					}
					params := request["params"].(map[string]any)
					switch mode {
					case "rpc-origin":
						params["origin"] = "user"
					case "rpc-active":
						params["status"] = "active"
					case "rpc-thread":
						params["threadId"] = "40000000-0000-4000-8000-000000000001"
					case "rpc-method":
						request["method"] = "turn/start"
					}
					g.RPC.Exchanges[2].Request, _ = json.Marshal(request)
				case "rpc-response-id":
					g.RPC.Exchanges[3].Response = bytes.Replace(g.RPC.Exchanges[3].Response, []byte(`"id":3`), []byte(`"id":2`), 1)
					reason = "local goal response mismatch"
				case "rpc-unreaped":
					g.RPC.Exited = false
					status = "not_completed"
				case "preflight":
					g.Preflight.Result.Cause = "server_unavailable"
					suffix, status, reason = "resume", "not_completed", "goal preflight location/status unavailable"
				case "argv":
					f.Put(resumed.LaunchArgvRef, []byte(f.b.Campaign.CodexPath+"\x00resume\x00another-thread\x00"))
					suffix, reason = "resume", "resumed launch does not name its saved conversation"
				case "no-input-turn":
					f.rollout(&resumed.After, func(raw []byte) []byte {
						return append(raw, []byte("{\"type\":\"event_msg\",\"payload\":{\"type\":\"task_started\"}}\n")...)
					})
					suffix, reason = "resume", "unexpected user message in zero-input boundary"
				case "unsafe-stop":
					resumed.Pause.Argv[1] = "pause"
					suffix, reason = "resume", "paused goal received forbidden pane/input/pause activity"
				case "lost-session":
					resumed.Ended.Identity.Session = ""
					baseline := resumed.Ended
					f.b.Cases[2].Baseline = &baseline
					suffix, reason = "item4", "item 4: paused resumed row lost its saved session ID or transcript"
				case "missing-later":
					f.b.Cases = f.b.Cases[:2]
					suffix, status = "item4", "not_completed"
				}
				if phase == "completed-goal" && suffix == "resume" {
					suffix = "item4"
				}
				f.modeledObservations(t)
				l := f.loaded(t)
				r := Analyze([]string{f.Root}, false)
				row := result(t, r, phase+"/"+suffix, status)
				if !strings.Contains(row.Reason, reason) {
					t.Fatalf("wrong goal diagnosis: %+v", row)
				}
				if mode == "valid" {
					for _, row := range r.Verdict.Results {
						if row.Status != "pass" {
							t.Fatalf("controlled goal does not satisfy its full chain: %+v", row)
						}
					}
					if err := checkGoalRPC(l, g.RPC); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

func TestCodexReadinessGoalHelperIncomplete(t *testing.T) {
	// CR-2q-3: an unperformed dependent stage is incomplete. Retained
	// contradictions still fail when the same capture also has missing steps.
	for _, phase := range []string{"paused-goal", "completed-goal"} {
		for _, mode := range []string{"timeout", "helper-error", "initialize-error", "wrong-thread", "wrong-status", "extra-method", "forbidden-method", "wrong-after", "partial-stop", "missing-ended", "forbidden-send", "forbidden-pane", "forbidden-pause"} {
			if mode == "forbidden-pause" && phase != "paused-goal" {
				continue
			}
			t.Run(phase+"/"+mode, func(t *testing.T) {
				f := goalSpecimen(t, phase)
				f.modeledObservations(t)
				f.loaded(t)
				g := f.b.Goal
				later := "resume"
				if phase == "completed-goal" {
					later = "item4"
				}
				partial := mode == "partial-stop" || mode == "missing-ended" || strings.HasPrefix(mode, "forbidden-") && mode != "forbidden-method"
				fixtureStatus, laterStatus := "not_completed", "not_completed"
				problem := "controlled local helper incomplete: " + mode
				if partial {
					fixtureStatus = "pass"
					f.b.Cases = f.b.Cases[:2]
					c := &f.b.Cases[1]
					f.keepCommands(t, func(command runner.Command) bool { return !command.Started.After(c.Pause.Ended) })
					var owners []runner.Owned
					for _, owned := range f.m.Owned {
						if owned.LaunchToken == c.After.Identity.Launch {
							owned.Exited, owned.StoppedAt = false, time.Time{}
						}
						if owned.Native || owned.LaunchToken == f.b.Cases[0].After.Identity.Launch || owned.LaunchToken == c.After.Identity.Launch {
							owners = append(owners, owned)
						}
					}
					f.m.Owned, f.b.Cleanup = owners, false
					c.Exited, c.ExitedAt = false, time.Time{}
					if mode == "missing-ended" {
						c.Ended = Capture{}
					}
					if strings.HasPrefix(mode, "forbidden-") {
						verb := map[string]string{"forbidden-send": "send-keys", "forbidden-pane": "read-pane", "forbidden-pause": "pause"}[mode]
						f.receipt("forbidden-post-resume", c.Start.Ended, []string{c.Start.Argv[0], verb, "--instance-id", c.After.Identity.Instance, "--text", ""}, map[string]any{})
						laterStatus = "fail"
					}
				} else {
					f.b.Cases = f.b.Cases[:1]
					fixture := &f.b.Cases[0]
					var owners []runner.Owned
					for _, owned := range f.m.Owned {
						if owned.Native || owned.LaunchToken == fixture.After.Identity.Launch {
							owners = append(owners, owned)
						}
					}
					f.m.Owned = owners
					g.Resumed, g.Later, g.Reused = "", "", ""
					g.Preflight = GoalPreflight{Ref: g.Preflight.Ref}
					observedAfter := g.RPC.After
					g.RPC.After, g.RPC.Exited, g.RPC.ExitedAt, g.RPC.Problem = Capture{}, false, time.Time{}, problem
					if mode == "timeout" || mode == "helper-error" || mode == "initialize-error" {
						g.RPC.Exchanges = g.RPC.Exchanges[:1]
						g.RPC.Exchanges[0].Response = nil
						g.RPC.Command.ExitCode = 1
						if mode == "timeout" {
							g.RPC.Command.ExitCode, g.RPC.Command.Timeout = -1, true
							g.RPC.Command.SpawnError = "context deadline exceeded"
						} else if mode == "initialize-error" {
							g.RPC.Exchanges[0].Response = json.RawMessage(`{"id":1,"error":{"code":-32601}}`)
						}
					} else {
						fixtureStatus, laterStatus = "fail", "fail"
						switch mode {
						case "wrong-thread", "wrong-status":
							var response map[string]any
							if err := json.Unmarshal(g.RPC.Exchanges[2].Response, &response); err != nil {
								t.Fatal(err)
							}
							goal := response["result"].(map[string]any)["goal"].(map[string]any)
							if mode == "wrong-thread" {
								goal["threadId"] = "40000000-0000-4000-8000-000000000001"
							} else {
								goal["status"] = "active"
							}
							g.RPC.Exchanges[2].Response, _ = json.Marshal(response)
						case "extra-method":
							g.RPC.Exchanges = append(g.RPC.Exchanges, GoalExchange{Request: json.RawMessage(`{"id":4,"method":"turn/start","params":{}}`)})
						case "forbidden-method":
							g.RPC.Exchanges[2].Request = bytes.Replace(g.RPC.Exchanges[2].Request, []byte("thread/goal/set"), []byte("thread/resume"), 1)
						case "wrong-after":
							g.RPC.After = observedAfter
							g.RPC.After.Identity.Session = "40000000-0000-4000-8000-000000000001"
						}
					}
					f.keepCommands(t, func(command runner.Command) bool { return !command.Started.After(g.RPC.Command.Ended) })
				}
				f.modeledObservations(t)
				l, err := Load(f.Root)
				if err != nil && !isMissing(err) || !l.Attributable {
					f.observationDiffs(t)
					t.Fatalf("partial control broke semantic attribution: %v", err)
				}
				r := Analyze([]string{f.Root}, false)
				fixture := result(t, r, phase+"/fixture", fixtureStatus)
				dependent := result(t, r, phase+"/"+later, laterStatus)
				if !partial {
					if !strings.Contains(fixture.Reason, problem) || !strings.Contains(dependent.Reason, problem) || dependent.Observed != problem {
						t.Fatalf("unfinished helper problem lost: fixture=%+v dependent=%+v", fixture, dependent)
					}
					for _, command := range l.Commands {
						if command.Started.After(g.RPC.Command.Ended) || len(command.Argv) > 1 && command.Argv[1] == "resume" {
							t.Fatalf("unfinished helper retained a later issued control: %+v", command)
						}
					}
				}
			})
		}
	}
}

// goalEnvironmentFixture supplies only the launch environment; caller histories
// execute the product goal RPC against the shared stand-in response fixture (b.xdb).
type goalEnvironmentFixture struct {
	home, codexHome, socket string
}

func (f goalEnvironmentFixture) LaunchEnvironment(socket string, _ []string, extra map[string]string, names []string) (map[string]string, error) {
	if socket != f.socket || names != nil && !reflect.DeepEqual(names, []string{"HOME", "CODEX_HOME", "CODEX_SQLITE_HOME"}) && !reflect.DeepEqual(names, []string{"HOME", "CODEX_HOME"}) {
		return nil, errors.New("goal environment escaped its owned socket or name set")
	}
	values := map[string]string{"HOME": f.home, "CODEX_HOME": f.codexHome, "CODEX_SQLITE_HOME": "", "PATH": os.Getenv("PATH"), "AD_CODEX_GOAL_FILE": filepath.Join(f.codexHome, "ad-stand-in-goal.json")}
	for name, value := range extra {
		values[name] = value
	}
	return values, nil
}

func TestCodexReadinessGoalRPCCommandBoundary(t *testing.T) {
	for _, mode := range []string{"paused", "complete", "active", "unknown", "missing-thread", "loaded-thread", "live-writer", "wrong-response-id", "protocol-error", "helper-error"} {
		t.Run(mode, func(t *testing.T) {
			e := phaseFixture(t)
			e.c.CodexPath, e.c.CodexHome = "/controlled/codex", filepath.Join(e.c.Root, "codex-home")
			pid, start, stop := bindingfix.Child(t)
			before := Capture{Identity: Identity{Session: "30000000-0000-4000-8000-000000000001", Transcript: "/controlled/rollout.jsonl", State: "ended", PID: pid, ProcessStart: start}}
			if mode != "live-writer" {
				stop()
			}
			status := mode
			if mode != "paused" && mode != "complete" && mode != "active" && mode != "unknown" {
				status = "paused"
			}
			switch mode {
			case "missing-thread":
				before.Identity.Session = ""
			case "loaded-thread":
				before.Identity.State = "waiting"
			}
			calls := 0
			var requests bytes.Buffer
			e.r.Commands.Execute = func(ctx context.Context, argv, environment []string, out, errout io.Writer) (int, error) {
				calls++
				if !reflect.DeepEqual(argv, []string{e.c.CodexPath, "app-server"}) || !hasArg(environment, "CODEX_HOME="+e.c.CodexHome) || !hasArg(environment, "CODEX_SQLITE_HOME=") {
					return -1, errors.New("wrong helper identity/environment")
				}
				if mode == "helper-error" {
					return 1, errors.New("controlled helper failure")
				}
				var responses bytes.Buffer
				responses.WriteString("{\"id\":1,\"result\":{\"userAgent\":\"codex/0.166.0\"}}\n")
				objective := "Readiness fixture " + e.r.Manifest.RunID
				for _, id := range []int{2, 3} {
					value := map[string]any{"id": id, "result": map[string]any{"goal": map[string]string{"threadId": before.Identity.Session, "status": status, "objective": objective}}}
					if mode == "wrong-response-id" {
						value["id"] = 99
					}
					if mode == "protocol-error" {
						value["error"] = map[string]int{"code": -32601}
					}
					if err := json.NewEncoder(&responses).Encode(value); err != nil {
						return -1, err
					}
				}
				// Only the four bounded local exchanges, using the existing seam.
				err := runner.DialogueForCommand(ctx)(&responses, &requests)
				_, _ = io.WriteString(errout, "synthetic-secret-canary")
				if err != nil {
					return 1, err
				}
				return 0, nil
			}
			rpc := e.setGoal(context.Background(), before, status)
			refused := mode == "active" || mode == "unknown" || mode == "missing-thread" || mode == "loaded-thread" || mode == "live-writer"
			if refused {
				if calls != 0 || rpc.Problem == "" {
					t.Fatalf("unsafe fixture dispatched helper: calls=%d rpc=%+v", calls, rpc)
				}
				return
			}
			if calls != 1 || rpc.Problem == "" {
				// A seam without a real helper PID cannot claim verified exit.
				t.Fatalf("partial/error helper evidence lost: calls=%d rpc=%+v", calls, rpc)
			}
			if mode == "paused" || mode == "complete" {
				var methods []string
				for _, line := range bytes.Split(bytes.TrimSpace(requests.Bytes()), []byte{'\n'}) {
					var row struct {
						Method string                     `json:"method"`
						Params map[string]json.RawMessage `json:"params"`
					}
					if err := json.Unmarshal(line, &row); err != nil {
						t.Fatal(err)
					}
					methods = append(methods, row.Method)
					if row.Params["origin"] != nil {
						t.Fatal("goal writer sent origin")
					}
				}
				if !reflect.DeepEqual(methods, []string{"initialize", "initialized", "thread/goal/set", "thread/goal/get"}) {
					t.Fatalf("goal adapter methods: %v", methods)
				}
			}
			for _, ref := range []string{rpc.Command.Stdout, rpc.Command.Stderr, rpc.Ref} {
				b, err := runner.Read(e.r.Evidence.Root, ref)
				if err != nil || bytes.Contains(b, []byte("synthetic-secret-canary")) {
					t.Fatalf("helper output retained a canary or lost its receipt: %s %v", ref, err)
				}
			}
		})
	}
}

func TestCodexReadinessPausedResumeErrorRetention(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "resume-error", true: "cancellation"}[canceled], func(t *testing.T) {
			e := phaseFixture(t)
			e.r.NoPaneStops = true
			e.r.KeylessInstances = map[string]bool{"owned-paused": true}
			e.r.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			refusal := errors.New("controlled resume refusal")
			program := filepath.Join(e.r.Home, ".config/agent-director/bin/agent-director")
			resume := []string{program, "resume", "--instance-id", "owned-paused"}
			status := []string{program, "status", "--instance-id", "owned-paused"}
			var mu sync.Mutex
			var calls [][]string
			e.r.Commands.Execute = func(_ context.Context, argv, _ []string, out, _ io.Writer) (int, error) {
				mu.Lock()
				calls = append(calls, append([]string(nil), argv...))
				mu.Unlock()
				// The independent read-only poller may run before or after the
				// failed resume, or stop without ever issuing a status command.
				if reflect.DeepEqual(argv, status) {
					_, err := io.WriteString(out, `{"state":"pending","readiness_unavailable":"resume_goal"}`)
					return 0, err
				}
				if !reflect.DeepEqual(argv, resume) {
					return -1, errors.New("unexpected input, pane or broad cleanup")
				}
				if canceled {
					cancel()
					return -1, context.Canceled
				}
				_, _ = io.WriteString(out, "{}")
				return 1, refusal
			}
			g := &GoalEvidence{}
			err := e.pausedGoalResume(ctx, "owned-paused", Capture{}, g)
			mu.Lock()
			observed := append([][]string(nil), calls...)
			mu.Unlock()
			resumes := 0
			for _, call := range observed {
				switch {
				case reflect.DeepEqual(call, status):
				case reflect.DeepEqual(call, resume):
					resumes++
				default:
					t.Fatalf("failed resume issued forbidden command: %q", call)
				}
			}
			if err == nil || resumes != 1 || len(e.b.Cases) != 1 || len(e.r.Manifest.Owned) != 1 {
				t.Fatalf("failed resume lost bounded evidence/ownership: calls=%v cases=%+v err=%v", observed, e.b.Cases, err)
			}
			c := e.b.Cases[0]
			if c.Problem == "" || c.Start.Stdout == "" || c.Exited || !c.ExitedAt.IsZero() || e.r.Manifest.Owned[0].Exited || len(c.Sends) != 0 || c.Pause.Stdout != "" {
				t.Fatalf("failed resume claimed exit, issued input or lost its attempted command: %+v", c)
			}
		})
	}
}
