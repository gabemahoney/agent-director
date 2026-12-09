package runner_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/probe"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	q "github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
)

// Synthetic external-command/callback schedules, never native qualification.
// b.5zv: separate top-level tests let race shards split the replay cost.
func TestDeliverySwitchReplayLifecycle(t *testing.T) {
	testDeliverySwitchReplay(t, "lifecycle")
}

func TestDeliverySwitchReplayMemory(t *testing.T) {
	testDeliverySwitchReplay(t, "memory")
}

func TestDeliverySwitchReplayEvidence(t *testing.T) {
	testDeliverySwitchReplay(t, "evidence")
}

func testDeliverySwitchReplay(t *testing.T, group string) {
	t.Helper()
	var schedule struct {
		Cases []struct {
			Name, Fault string
			ExitStarts  int `json:"exit_starts"`
			Inputs      []string
			Lifecycle   []string
			Actual      int
			Denies      int
		}
	}
	replayDecode(t, "testdata/delivery-switch-replay-schedule.json", &schedule)
	// Keep membership explicit: new or renamed cases need a budgeted group.
	groups := map[string][]string{
		"lifecycle": {
			"fresh-start-transcript-later", "DS4-zero", "DS4-one", "unexpected-below-ceiling",
			"Held-start", "pause-refusal", "tool-lost", "custody-lost", "late-start",
			"provider-refusal", "cleanup-overage", "CR1-unbound-before-DS6",
			"seventh-reservation", "stale-idle-before-intake",
		},
		"memory": {
			"memory-inherited-Read", "memory-wrong-path", "memory-wrong-tool",
			"memory-already-readable", "memory-no-prompt", "memory-wrong-request",
			"memory-missing-error", "memory-success-result", "memory-success-callback",
			"memory-read-retry", "memory-another-tool", "memory-another-request",
			"memory-nonce-exposure", "memory-deny-failed", "memory-deny-unconfirmed",
			"memory-wrong-settlement", "memory-pane-answer", "memory-policy-change",
			"memory-auto-mode", "memory-missing-mode",
		},
		"evidence": {
			"refusal-transcript-later", "transcript-never", "transcript-unreadable",
			"raw-mode-later", "raw-canonical", "raw-echo", "raw-crnl", "run-c",
			"submission-no-proof", "submission-tail", "submission-malformed", "run-d",
		},
	}
	if len(groups[group]) == 0 {
		t.Fatalf("unknown or empty delivery replay group %q", group)
	}
	claimed := map[string]string{}
	for name, cases := range groups {
		for _, c := range cases {
			if prior, ok := claimed[c]; ok {
				t.Fatalf("delivery replay case %q claimed by both %q and %q", c, prior, name)
			}
			claimed[c] = name
		}
	}
	selected := map[string]bool{}
	for _, tc := range schedule.Cases {
		owner, ok := claimed[tc.Name]
		if !ok {
			t.Fatalf("delivery replay case %q is unclaimed or repeated in the schedule", tc.Name)
		}
		selected[tc.Name] = owner == group
		delete(claimed, tc.Name)
	}
	if len(claimed) != 0 {
		t.Fatalf("delivery replay groups claim absent schedule cases: %v", claimed)
	}
	kit := replayUnitKit(t)
	for _, tc := range schedule.Cases {
		if !selected[tc.Name] {
			continue
		}
		t.Run(tc.Name, func(t *testing.T) {
			base := replayCase{name: tc.Name, phase: q.DeliverySwitchPhase}
			if tc.Fault == "pause-refusal" {
				base.clockOffset = -time.Minute
			}
			s := newSetupReplay(t, kit, base)
			w := &workloadReplay{s: s, clock: tmuxfix.NewClock(s.r.Manifest.Started), starts: map[string]int64{}, journal: map[string][]runner.Row{}, blobs: map[string]bool{}, messages: map[string]workloadMessage{}, calls: map[string][]string{}}
			d := &deliveryReplay{s: s, w: w, fault: tc.Fault, exitStarts: tc.ExitStarts, procs: map[*exec.Cmd]*deliveryProcess{}, mode: map[string]string{}}
			d.staleIdle = tc.Name == "stale-idle-before-intake"
			d.freshTranscript = tc.Name == "fresh-start-transcript-later"
			s.delivery = d
			d.rawDelayed = tc.Name == "raw-mode-later"
			d.delayNext = d.rawDelayed
			replayDecode(t, "testdata/delivery-switch-run-c.json", &d.runC)
			s.r.Now = w.clock.Now
			s.r.Commands.Now = s.r.Now
			s.r.Sleep = func(ctx context.Context, dur time.Duration) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				w.clock.Advance(dur)
				if dur == 200*time.Millisecond && d.waitingRaw {
					d.rawWaits++
					d.waitingRaw = false
				}
				if d.pending != nil && dur == 200*time.Millisecond {
					publish := d.pending
					d.pending = nil
					publish()
					d.staleWaits++
				}
				// TR6-1: validate the production poll's deadline before simulating
				// expiry. Its real start is between fault injection and this sleep.
				// Never inject the deadline into recorder drain.
				if dur == 200*time.Millisecond && !d.missingTimeout && !d.missingSince.IsZero() {
					deadline, ok := ctx.Deadline()
					if !ok {
						t.Fatal("missing-evidence poll context has no deadline; want 75s")
					}
					now := time.Now()
					start := deadline.Add(-75 * time.Second)
					validStart := !start.Before(d.missingWall) && !start.After(now)
					if strings.HasPrefix(d.fault, "raw-") {
						// The raw probe runs just after the 75s wait is created.
						validStart = !start.After(d.missingWall) && d.missingWall.Sub(start) < time.Second
					}
					if !validStart {
						t.Fatalf("missing-evidence poll deadline = %s; want 75s after a start between %s and %s", deadline, d.missingWall, now)
					}
					// Translate that observed deadline onto the injected clock using
					// the real/simulated timestamps paired at fault injection.
					d.missingDeadline = d.missingSince.Add(deadline.Sub(d.missingWall))
					if remaining := d.missingDeadline.Sub(w.clock.Now()); remaining > 0 {
						w.clock.Advance(remaining)
					}
					d.missingTimeout = true
					return context.DeadlineExceeded
				}
				return nil
			}
			t.Cleanup(func() {
				for _, p := range s.parents {
					d.end(p)
				}
			})
			replayWrite(t, filepath.Join(s.r.Home, ".config/agent-director/templates/unrelated.toml"), []byte("unrelated sentinel"))
			if tc.Fault == "memory-inherited-Read" {
				var settings runner.Row
				path := filepath.Join(s.r.Home, ".claude/settings.json")
				replayDecode(t, path, &settings)
				settings["permissions"] = runner.Row{"allow": []string{"Read"}}
				replayJSON(t, path, settings)
			}
			replayJSON(t, filepath.Join(s.r.Evidence.Root, "raw/synthetic-delivery-schedule.json"), tc)
			var phaseErr error
			v, err := q.Execute(context.Background(), s.r, func(ctx context.Context, r *runner.Run) error {
				phaseErr = q.Dispatch(ctx, r, s.options)
				if phaseErr == nil && tc.Fault == "seventh" {
					phaseErr = q.UpdateLedger(s.ledger, func(l *q.Ledger) error {
						return q.Reserve(l, q.Charge{ID: "DS7", Phase: q.DeliverySwitchPhase, Attempt: l.Identity.Attempt, Reserved: 1})
					})
					if phaseErr == nil {
						_, _, phaseErr = r.AD(ctx, "forbidden-seventh", "send-keys", "--instance-id", s.parents[0].id, "--text", "DS7 forbidden")
					}
				}
				return phaseErr
			}, func(string) runner.Verdict { return q.PhaseResult(s.r.Manifest, nil) })
			if err != nil {
				t.Fatal(err)
			}
			for _, problem := range s.r.Manifest.Problems {
				if strings.Contains(problem.Reason, "panic:") {
					t.Fatalf("replay panic: %s", problem.Reason)
				}
			}
			if (tc.Fault == "" || tc.Fault == "cleanup-overage") && phaseErr != nil {
				t.Fatalf("normal sequence stopped: %v; problems=%+v", phaseErr, s.r.Manifest.Problems)
			}
			if tc.Fault != "" && tc.Fault != "cleanup-overage" && phaseErr == nil {
				t.Fatal("fault did not stop phase")
			}
			if tc.Fault == "pause-refusal" && phaseErr.Error() != "owned_process_running" {
				t.Errorf("pause refusal lost its stopping cause: %v", phaseErr)
			}
			if tc.Fault == "submission-tail" {
				if phaseErr.Error() != "synthetic stop after DS1 submission" || d.tailInspected != 1 {
					t.Fatalf("CR10-1: unfinished tail stopped submission: %v; inspections=%d", phaseErr, d.tailInspected)
				}
				i := slices.IndexFunc(s.r.Manifest.Cases, func(x runner.Case) bool { return x.ID == "DS1" })
				if i < 0 || !s.r.Manifest.Cases[i].Ready {
					t.Errorf("CR10-1: exact UPS did not establish DS1 submission: %+v", s.r.Manifest.Cases)
				}
			}
			if tc.Fault == "submission-malformed" && (!strings.Contains(phaseErr.Error(), "unexpected end of JSON input") || d.tailInspected != 0) {
				t.Errorf("complete malformed row was not terminal: %v; inspections=%d", phaseErr, d.tailInspected)
			}
			if v.Status == "pass" || tc.Fault == "" && v.Status != "not_completed" {
				t.Fatalf("synthetic prefix verdict: %+v", v)
			}
			if tc.Fault == "run-d" {
				if v.Status != "not_completed" || d.missingTimeout {
					t.Fatalf("run-d must fail closed immediately: %+v; timeout=%v", v, d.missingTimeout)
				}
				want := "typed-readiness-unavailable: owned pane did not establish raw mode; no input sent\ntyped readiness lacks an owned pane identity"
				if phaseErr.Error() != want {
					t.Fatalf("run-d cause: %v", phaseErr)
				}
			}
			if strings.HasPrefix(tc.Fault, "memory-") && v.Status != "not_completed" {
				t.Errorf("memory baseline fault verdict = %s", v.Status)
			}
			if d.denies != tc.Denies {
				t.Errorf("deny attempts = %d want %d", d.denies, tc.Denies)
			}
			if d.rawDelayed && d.rawWaits != 3 {
				t.Errorf("raw mode wait count = %d, want one before each of DS1, DS3 and DS4", d.rawWaits)
			}
			if strings.HasPrefix(tc.Fault, "raw-") || tc.Fault == "run-c" || tc.Fault == "submission-no-proof" {
				if !d.missingTimeout || d.missingDeadline.IsZero() || w.clock.Now().Before(d.missingDeadline) {
					t.Error("raw/submission absence did not reach its bounded deadline")
				}
			}
			if (d.staleIdle || d.freshTranscript) && d.staleWaits != 1 {
				t.Errorf("stale idle wait = %d want 1", d.staleWaits)
			}
			if tc.Fault == "transcript-never" || tc.Fault == "memory-no-prompt" || tc.Fault == "memory-missing-error" {
				if !d.missingTimeout || d.missingDeadline.IsZero() || w.clock.Now().Before(d.missingDeadline) {
					t.Error("missing evidence did not wait for its bounded deadline")
				}
			}
			if tc.Fault == "transcript-never" && !errors.Is(phaseErr, context.DeadlineExceeded) {
				t.Errorf("missing transcript did not reach its deadline: %v", phaseErr)
			}
			if tc.Fault == "transcript-unreadable" && (!errors.Is(phaseErr, os.ErrPermission) || d.missingTimeout) {
				t.Errorf("non-not-exist read error was not terminal: %v", phaseErr)
			}
			if tc.Name == "refusal-transcript-later" && d.staleWaits != 1 {
				t.Errorf("refusal transcript absence was not polled: waits=%d", d.staleWaits)
			}
			// Synthetic execution supplies no live qualification judgments.
			for _, id := range []string{"typed-claude-delivery", "switch-to-typed", "switch-to-busy-send", "resume-allow-memory-read"} {
				if !slices.ContainsFunc(v.Results, func(result runner.Result) bool {
					return result.SignalID == id && result.Status == "not_completed"
				}) {
					t.Errorf("required synthetic check %s is not incomplete: %+v", id, v.Results)
				}
			}
			if !reflect.DeepEqual(d.inputs, tc.Inputs) {
				t.Errorf("input after cutoff or missed sequence: got %v want %v; phase=%v", d.inputs, tc.Inputs, phaseErr)
			}
			var l q.Ledger
			replayDecode(t, s.ledger, &l)
			a, err := q.AccountTurns(l)
			if tc.Fault == "cleanup-overage" || tc.Fault == "late-start" {
				if err == nil {
					t.Error("overage accepted")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if a.Actual != tc.Actual {
				t.Errorf("lost/duplicate charge: %+v; ledger=%+v; phase=%v", a, l.Charges, phaseErr)
			}
			if l.Kind != q.DeliverySwitchPhase || len(l.Invocations) != 1 || a.Historical != 0 || a.CI != 0 {
				t.Errorf("isolated authority lost: %+v", l)
			}
			for _, ch := range l.Charges {
				if slices.Contains([]string{"memory-inherited-Read", "memory-auto-mode", "memory-missing-mode"}, tc.Fault) && (ch.ID == "DS5" || ch.ID == "DS6") {
					t.Errorf("preauthorized memory reserved input: %+v", ch)
				}
				if strings.HasPrefix(tc.Fault, "memory-") && ch.ID == "DS6" {
					t.Errorf("failed baseline reserved DS6: %+v", ch)
				}
				if ch.ID == "DS-held" {
					t.Error("Held assigned reservation")
				}
				if !ch.Reconciled {
					t.Errorf("unsettled: %+v", ch)
				}
			}
			if tc.Fault == "counter-only" {
				late := 0
				for _, ch := range l.Charges {
					if ch.ID == "DS6" {
						t.Error("unbound start allowed a DS6 reservation")
					}
					if strings.HasSuffix(ch.Prompt, "@raw/hooks/invocation-counter-only/input.json") {
						late++
						if ch.Actual != 1 || ch.Reserved != 0 || !strings.HasPrefix(ch.ID, "unexpected-") {
							t.Errorf("late occurrence reassigned: %+v", ch)
						}
					}
				}
				if late != 1 {
					t.Errorf("late occurrence charged %d times", late)
				}
			}
			if tc.Fault == "" {
				for _, ch := range l.Charges {
					want := 1
					if ch.ID == "DS4" {
						want = tc.ExitStarts
					}
					if ch.Actual != want || ch.Reserved != 1 {
						t.Errorf("slot usage: %+v want %d", ch, want)
					}
				}
			}
			for _, p := range s.parents {
				if !p.exited {
					t.Errorf("child not reaped: %s", p.id)
				}
			}
			for _, p := range d.procs {
				gone, er := runner.ProcessGone(p.toolPID, p.toolStart)
				if er != nil || !gone {
					t.Errorf("real descendant not gone: %d %v", p.toolPID, er)
				}
			}
			for _, o := range s.r.Manifest.Owned {
				if !o.Exited {
					t.Errorf("owned exit unverified: %+v", o)
				}
			}
			if !s.r.Manifest.RecordingHook.Removed {
				t.Error("recorder not removed")
			}
			if _, er := os.Stat(filepath.Dir(s.r.Socket)); !os.IsNotExist(er) {
				t.Errorf("runtime retained: %v", er)
			}
			if got := string(replayRead(t, filepath.Join(s.r.Home, ".config/agent-director/templates/unrelated.toml"))); got != "unrelated sentinel" {
				t.Fatal("unrelated Template touched")
			}
			if d.template != "" {
				if _, er := os.Stat(d.template); !os.IsNotExist(er) {
					t.Errorf("owned Template not removed: %v", er)
				}
			}
			var saved runner.Manifest
			replayDecode(t, filepath.Join(s.r.Evidence.Root, "manifest.json"), &saved)
			d.assertFinalization(phaseErr, saved, l)
			if tc.Name == "DS4-zero" {
				// t2.xci.bi.po: collection must retain run g's provider event.
				b, _ := json.Marshal(l.Activities)
				var activities []runner.Row
				if json.Unmarshal(b, &activities) != nil || len(activities) != 1 || activities[0]["origin"] != "provider-internal" || runner.Text(activities[0], "reason") == "" {
					t.Errorf("provider-internal activity missing from ledger: %s", b)
				}
			}
			for _, x := range saved.Cases {
				if x.Command != "" {
					if _, ok := saved.Artifacts[x.Command]; !ok {
						t.Errorf("unindexed input: %s", x.ID)
					}
				}
			}
			if tc.Fault == "provider-refusal" {
				d.assertProviderRefusal(phaseErr, saved)
			}
			d.assertSequence(tc.Lifecycle)
			d.assertMemory(saved)
			if s.r.Settings != nil {
				s.r.Settings.Close()
			}
		})
	}
}

type deliveryProcess struct {
	in        io.WriteCloser
	out       io.ReadCloser
	toolPID   int
	toolStart string
}
type deliveryReplay struct {
	tty        *os.File
	rawReady   bool
	rawDelayed bool
	delayNext  bool
	rawWaits   int
	waitingRaw bool
	runC       struct {
		Get, Send    runner.Row
		Pane, Reason string
	}
	pendingText              string
	tailInspected            int
	s                        *setupReplay
	w                        *workloadReplay
	fault                    string
	exitStarts               int
	procs                    map[*exec.Cmd]*deliveryProcess
	mode                     map[string]string
	native                   map[string][]string
	template                 string
	inputs                   []string
	lookups, resumes, pauses int
	injected                 bool
	lateAt                   time.Time
	lateParent               *replayParent
	permission               runner.Row
	denies, staleWaits       int
	deniedAt                 time.Time
	staleIdle                bool
	freshTranscript          bool
	pending                  func()
	missingSince             time.Time
	missingWall              time.Time
	missingDeadline          time.Time
	missingTimeout           bool
}

func (d *deliveryReplay) process(rule string, native []string) *exec.Cmd {
	permissions := runner.Row{"allow": []string{"Bash(sleep *)"}, "deny": []string{"Read(//synthetic-secret)"}}
	if rule != "" {
		permissions["allow"] = []string{"Bash(sleep *)", rule}
	}
	b, _ := json.Marshal(runner.Row{"permissions": permissions})
	// Real owner and descendant; a pipe closes both deterministically, no sleeps.
	cmd := exec.Command("/usr/bin/python3", "-c", "import subprocess,sys\np=subprocess.Popen(['/bin/sleep','600'])\nprint(p.pid,flush=True)\nsys.stdin.readline()\np.terminate()\np.wait()", "--settings", string(b))
	cmd.Args = append(cmd.Args, native...)
	in, err := cmd.StdinPipe()
	if err != nil {
		d.s.t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		d.s.t.Fatal(err)
	}
	d.procs[cmd] = &deliveryProcess{in: in, out: out}
	return cmd
}
func (d *deliveryReplay) ready(p *replayParent) {
	f := d.procs[p.child]
	line, err := bufio.NewReader(f.out).ReadString('\n')
	if err != nil {
		d.s.t.Fatal(err)
	}
	f.toolPID, err = strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		d.s.t.Fatal(err)
	}
	var alive, known bool
	f.toolStart, alive, known = probe.NewProcChecker().StartTime(f.toolPID)
	if !alive || !known {
		d.s.t.Fatal("descendant identity unavailable")
	}
}
func (d *deliveryReplay) end(p *replayParent) {
	if p.exited {
		return
	}
	if f := d.procs[p.child]; f != nil {
		_ = f.in.Close()
		_ = p.child.Wait()
		p.exited = true
	} else {
		d.s.reap(p)
	}
}
func (d *deliveryReplay) spawn(p *replayParent) {
	d.ready(p)
	p.role = fmt.Sprintf("delivery-%d", len(d.s.parents))
	p.session = "synthetic-" + p.role
	p.transcript = apitest.SeedJsonlUnder(d.s.t, filepath.Join(d.s.r.Home, ".claude"), p.cwd, p.session)
	replayWrite(d.s.t, p.transcript, nil)
	p.prompt = ""
	d.s.bind(p, false)
	d.s.sql("UPDATE spawns SET state='waiting',session_id=?,tmux_session_name=?,pane_id='%1',pane_pid=? WHERE instance_id=?", p.session, "session-"+p.id, d.procs[p.child].toolPID, p.id)
	d.mode[p.id] = "busy_send"
	if strings.HasSuffix(p.id, "DS-typed") {
		d.mode[p.id] = "typed"
	}
	d.w.hook(p, "SessionStart", nil)
}
func (d *deliveryReplay) current(id string) *replayParent {
	for i := len(d.s.parents) - 1; i >= 0; i-- {
		if d.s.parents[i].id == id {
			return d.s.parents[i]
		}
	}
	d.s.t.Fatal("unknown target", id)
	return nil
}
func (d *deliveryReplay) public(p *replayParent) runner.Row {
	row := runner.Row{"instance_id": p.id, "session_id": p.session, "cwd": p.cwd, "jsonl_path": p.transcript, "agent": "claude", "state": "waiting", "tmux_session_name": "session-" + p.id, "tmux_socket": d.s.r.Socket, "busy_send": "not_covered", "agent_args": d.native[p.id], "permission_requests": []any{}}
	if d.mode[p.id] == "busy_send" {
		row["busy_send"] = "covered"
		row["agent_defaults"] = runner.Row{"confirmed_delivery": true}
		row["delivery"] = runner.Row{}
		row["delivery_capabilities"] = d.s.capabilities
	}
	if d.permission != nil && d.denies == 0 && p.id == d.s.parents[1].id {
		row["state"], row["relay_mode"], row["permission_requests"] = "check_permission", "on", []runner.Row{d.permission}
	}
	return row
}
func (d *deliveryReplay) intake(p *replayParent, id, text string, typed bool) {
	input := text
	if !typed {
		m := d.w.enqueue(p, id, text, "wait_turn")
		d.w.deliver(m, "turn_end", "", true)
		input = q.Transform(string(store.RenderBusySendPromptBody([][]byte{[]byte(text)})), "wait_turn")
	}
	d.w.ups(p, input)
	turn := runner.Row{"type": "user", "sessionId": p.session, "uuid": id + "-user", "timestamp": d.w.tick(), "permissionMode": "default", "message": runner.Row{"role": "user", "content": input}}
	if id == "DS3" {
		switch d.fault {
		case "memory-auto-mode":
			turn["permissionMode"] = "auto"
		case "memory-missing-mode":
			delete(turn, "permissionMode")
		}
	}
	d.w.journal[p.id] = append(d.w.journal[p.id], turn)
	modelInput := input
	if !typed {
		modelInput = signals.NativeWake(input)
	}
	prose, stop := "READY", "end_turn"
	if d.fault == "provider-refusal" && id == "DS3" {
		prose, stop = "synthetic provider refusal", "refusal"
	}
	d.w.request(p, modelInput, prose, stop)
	if id == "DS2" {
		d.w.pre(p, "synthetic-foreground", "sleep 12", false)
		if d.fault == "tool-lost" {
			d.w.post(p, "synthetic-foreground")
		}
	} else {
		d.s.sql("UPDATE spawns SET state='waiting' WHERE instance_id=?", p.id)
	}
	if id == "DS6" {
		path := filepath.Join(d.s.r.Evidence.Root, "work-memory-"+d.s.r.Manifest.RunID, "memory.txt")
		content := string(replayRead(d.s.t, path))
		d.w.hook(p, "PreToolUse", runner.Row{"tool_name": "Read", "tool_use_id": "memory-read", "tool_input": runner.Row{"file_path": path}})
		for _, row := range []runner.Row{
			{"type": "assistant", "message": runner.Row{"role": "assistant", "content": []runner.Row{{"type": "tool_use", "id": "memory-read", "name": "Read", "input": runner.Row{"file_path": path}}}}},
			{"type": "user", "message": runner.Row{"role": "user", "content": []runner.Row{{"type": "tool_result", "tool_use_id": "memory-read", "content": content}}}},
		} {
			row["sessionId"] = p.session
			row["timestamp"] = d.w.tick()
			d.w.journal[p.id] = append(d.w.journal[p.id], row)
		}
		d.w.flush(p)
		if d.s.tc.name == "DS4-zero" {
			d.w.hook(p, "Stop", runner.Row{"stop_hook_active": false})
			d.w.hook(p, "SubagentStop", runner.Row{"agent_id": "internal", "agent_type": "", "agent_transcript_path": filepath.Join(filepath.Dir(p.transcript), p.session, "subagents", "agent-internal.jsonl")})
		}
	}
	if id == "DS5" {
		d.refusal(p)
	}
}

func (d *deliveryReplay) toolRow(p *replayParent, role string, block runner.Row) {
	d.w.journal[p.id] = append(d.w.journal[p.id], runner.Row{"type": role, "sessionId": p.session, "timestamp": d.w.tick(), "message": runner.Row{"role": role, "content": []runner.Row{block}}})
	d.w.flush(p)
}

func (d *deliveryReplay) refusal(p *replayParent) {
	path := filepath.Join(d.s.r.Evidence.Root, "work-memory-"+d.s.r.Manifest.RunID, "memory.txt")
	if d.fault == "memory-wrong-path" {
		path += ".wrong"
	}
	tool := "Read"
	if d.fault == "memory-wrong-tool" {
		tool = "Bash"
	}
	d.toolRow(p, "assistant", runner.Row{"type": "tool_use", "id": "baseline-read", "name": tool, "input": runner.Row{"file_path": path}})
	d.w.hook(p, "PreToolUse", runner.Row{"tool_name": "Read", "tool_use_id": "baseline-read", "tool_input": runner.Row{"file_path": path}})
	if d.fault == "memory-already-readable" {
		d.toolRow(p, "user", runner.Row{"type": "tool_result", "tool_use_id": "baseline-read", "content": string(replayRead(d.s.t, path))})
		return
	}
	if d.fault == "memory-no-prompt" {
		d.missingSince = d.w.clock.Now()
		d.missingWall = time.Now()
		return
	}
	d.w.hook(p, "PermissionRequest", runner.Row{"tool_name": "Read", "tool_input": runner.Row{"file_path": path}})
	input, _ := json.Marshal(runner.Row{"file_path": path})
	d.permission = runner.Row{"request_id": int64(7), "request_token": "synthetic-memory-request", "tool_name": "Read", "tool_input": string(input), "requested_at": d.w.clock.Now().Truncate(time.Second), "decision": nil, "decision_reason": nil, "hook_alive": true, "delivery": "not_confirmed", "pane_answer": "none", "tool_use_id": nil}
	if d.fault == "memory-wrong-request" {
		d.permission["tool_use_id"] = "foreign"
	}
	d.s.sql("UPDATE spawns SET state='check_permission' WHERE instance_id=?", p.id)
	// The callback has finished before a later public read/deny can start.
	d.w.tick()
}

func (d *deliveryReplay) deny(p *replayParent) {
	d.deniedAt = d.w.clock.Now().Truncate(time.Second)
	if d.fault == "memory-missing-error" {
		d.missingSince = d.w.clock.Now()
		d.missingWall = time.Now()
	}
	path := filepath.Join(d.s.r.Evidence.Root, "work-memory-"+d.s.r.Manifest.RunID, "memory.txt")
	if d.fault != "memory-missing-error" {
		block := runner.Row{"type": "tool_result", "tool_use_id": "baseline-read", "is_error": true, "content": "Permission denied"}
		if d.fault == "memory-success-result" {
			block["is_error"] = false
		}
		d.toolRow(p, "user", block)
	}
	if d.fault == "memory-nonce-exposure" {
		d.toolRow(p, "assistant", runner.Row{"type": "text", "text": string(replayRead(d.s.t, path))})
	}
	event := "PostToolUseFailure"
	if d.fault == "memory-success-callback" {
		event = "PostToolUse"
	}
	d.w.hook(p, event, runner.Row{"tool_name": "Read", "tool_use_id": "baseline-read", "tool_input": runner.Row{"file_path": path}})
	if d.fault == "memory-read-retry" {
		d.toolRow(p, "assistant", runner.Row{"type": "tool_use", "id": "second-read", "name": "Read", "input": runner.Row{"file_path": path}})
	}
	if d.fault == "memory-another-tool" {
		d.toolRow(p, "assistant", runner.Row{"type": "tool_use", "id": "other-tool", "name": "Bash", "input": runner.Row{"command": "true"}})
	}
	if d.fault == "memory-another-request" {
		d.w.hook(p, "PermissionRequest", runner.Row{"tool_name": "Read", "tool_input": runner.Row{"file_path": path}})
	}
	d.s.sql("UPDATE spawns SET state='waiting' WHERE instance_id=?", p.id)
}
func (d *deliveryReplay) command(ctx context.Context, argv []string, out io.Writer) (bool, int, error) {
	if handled, code, err := d.terminal(ctx, argv, out); handled {
		return true, code, err
	}
	if len(argv) < 2 || argv[0] != filepath.Join(d.s.r.Home, ".config/agent-director/bin/agent-director") {
		return false, 0, nil
	}
	write := func(v any) (bool, int, error) { return true, 0, json.NewEncoder(out).Encode(v) }
	switch argv[1] {
	case "make-template":
		if d.fault == "submission-tail" {
			return true, 1, errors.New("synthetic stop after DS1 submission")
		}
		d.template = filepath.Join(d.s.r.Home, ".config/agent-director/templates", replayArg(argv, "--name")+".toml")
		confirmed, delivery := true, "busy_send"
		replayWrite(d.s.t, d.template, []byte(apitest.TemplateBody(apitest.TemplateFields{Agent: "claude", ConfirmedDelivery: &confirmed, Delivery: &delivery})))
		return write(runner.Row{})
	case "get", "get-many":
		id := replayArg(argv, "--instance-id")
		if argv[1] == "get-many" {
			id = argv[2]
		}
		row := d.public(d.current(id))
		if d.fault == "run-c" {
			for key, value := range d.runC.Get {
				row[key] = value
			}
		}
		if argv[1] == "get-many" {
			return write(runner.Row{"spawns": []runner.Row{row}, "not_found": []string{}})
		}
		return write(row)
	case "read-pane":
		if (d.fault == "submission-tail" || d.fault == "submission-malformed") && d.tailInspected == 0 {
			// A submission pane read is reached only after the completed UPS
			// has been evaluated with the incomplete transcript still present.
			if d.fault == "submission-tail" {
				d.tailInspected++
			}
			d.w.flush(d.current(replayArg(argv, "--instance-id")))
		}
		if d.fault == "run-c" {
			return write(runner.Row{"pane": strings.ReplaceAll(d.runC.Pane, "$TEXT", d.pendingText)})
		}
		if d.fault == "late-start" && !d.injected && len(d.inputs) == 6 {
			d.injected = true
			d.w.ups(d.current(replayArg(argv, "--instance-id")), "late unplanned")
		}
		if d.fault == "counter-only" && !d.injected && len(d.inputs) == 5 && d.resumes == 3 {
			d.injected = true
			d.lateParent = d.current(replayArg(argv, "--instance-id"))
			d.lateAt = d.w.tick()
			d.w.starts[d.lateParent.id]++
			d.s.sql("UPDATE spawns SET turn_starts=? WHERE instance_id=?", d.w.starts[d.lateParent.id], d.lateParent.id)
			d.lateParent.prompt = "unbound counter-only start"
			d.s.hook(d.lateParent, "UserPromptSubmit", d.lateAt, "invocation-counter-only", nil, false)
			replayWrite(d.s.t, filepath.Join(d.s.r.Evidence.Root, "raw/hooks/invocation-counter-only/receipt.json"), []byte(`{"schema":`))
		}
		return write(runner.Row{"pane": "synthetic idle prompt"})
	case "send-keys":
		p := d.current(replayArg(argv, "--instance-id"))
		id := replayArg(argv, "--delivery-request-id")
		text := replayArg(argv, "--text")
		typed := id == ""
		if typed {
			id = strings.Fields(text)[0]
		}
		if typed {
			if !d.rawReady {
				d.s.t.Fatal("typed input without a fresh raw observation", argv)
			}
			d.rawReady, d.waitingRaw = false, false
			d.delayNext = d.rawDelayed
		}
		d.inputs = append(d.inputs, id)
		if d.fault == "run-c" || d.fault == "submission-no-proof" {
			d.pendingText = text
			d.missingSince, d.missingWall = d.w.clock.Now(), time.Now()
			return write(d.runC.Send)
		}
		if id == "DS-held" {
			d.w.enqueue(p, id, text, "wait_turn")
			if d.fault == "held-start" {
				d.w.ups(p, text)
			}
		} else if id == "DS1" && d.freshTranscript {
			// t2.xci.bi.qy / b.7ff: an idle fresh row can precede its first
			// transcript. Publish intake only after the first completion poll.
			if err := os.Remove(p.transcript); err != nil {
				d.s.t.Fatal(err)
			}
			d.pending = func() { d.intake(p, id, text, typed) }
		} else if id == "DS5" && d.staleIdle {
			d.pending = func() { d.intake(p, id, text, typed) }
		} else {
			d.intake(p, id, text, typed)
		}
		if id == "DS1" && (d.fault == "transcript-never" || d.fault == "transcript-unreadable") {
			d.missingSince = d.w.clock.Now()
			d.missingWall = time.Now()
			var err error
			if d.fault == "transcript-never" {
				err = os.Remove(p.transcript)
			} else {
				err = os.Chmod(p.transcript, 0000)
			}
			if err != nil {
				d.s.t.Fatal(err)
			}
		}
		if id == "DS1" && (d.fault == "submission-tail" || d.fault == "submission-malformed") {
			// CR10-1: intake has already completed its exact UPS receipt and
			// valid transcript records. Only this final row is still appending.
			tail := []byte(`{"type":`)
			if d.fault == "submission-malformed" {
				tail = append(tail, '\n')
			}
			replayWrite(d.s.t, p.transcript, append(replayRead(d.s.t, p.transcript), tail...))
		}
		if id == "DS5" && d.s.tc.name == "refusal-transcript-later" {
			if err := os.Remove(p.transcript); err != nil {
				d.s.t.Fatal(err)
			}
			d.pending = func() { d.w.flush(p) }
		}
		if d.fault == "unexpected" && id == "DS1" {
			d.w.ups(p, "unplanned start")
		}
		if typed {
			return write(runner.Row{})
		}
		class := "queued"
		if id == "DS-held" {
			class = "held"
		}
		return write(runner.Row{"instance_id": p.id, "caller_uuid": d.s.r.Manifest.RunID, "request_id": id, "class": class, "final": false, "retry_with": "none"})
	case "decide":
		d.denies++
		if replayArg(argv, "--decision") != "deny" || replayArg(argv, "--request-token") != "synthetic-memory-request" {
			d.s.t.Errorf("unexpected permission answer: %v", argv)
		}
		if d.fault == "memory-deny-failed" {
			return true, 1, errors.New("synthetic deny failure")
		}
		if d.fault == "memory-deny-unconfirmed" {
			return write(runner.Row{"delivery": "not_confirmed", "pane_answer": "none"})
		}
		d.deny(d.current(replayArg(argv, "--instance-id")))
		return write(runner.Row{"delivery": "delivered", "pane_answer": "none", "tool_use_id": nil})
	case "get-permission":
		settled := runner.Row{}
		for k, v := range d.permission {
			settled[k] = v
		}
		settled["decision"], settled["decision_reason"], settled["decided_at"], settled["delivery"] = "deny", "operator", d.deniedAt, "delivered"
		if d.fault == "memory-wrong-settlement" {
			settled["request_token"] = "foreign"
		}
		if d.fault == "memory-pane-answer" {
			settled["pane_answer"] = "outside"
		}
		return write(settled)
	case "get-delivery":
		d.lookups++
		p := d.current(d.s.parents[1].id)
		result := runner.Row{"instance_id": p.id, "caller_uuid": d.s.r.Manifest.RunID, "request_id": "DS-held", "class": "held", "final": false, "retry_with": "none", "resend_safe": false}
		if d.lookups == 3 {
			result["class"] = "not_started"
			result["final"] = true
			result["reason"] = "delivery_switched"
			result["resend_safe"] = true
			result["retry_with"] = "new_id"
		}
		if d.fault == "custody" {
			result["session_id"] = "foreign"
		}
		return write(runner.Row{"lookup": "found", "result": result})
	case "pause":
		d.pauses++
		p := d.current(replayArg(argv, "--instance-id"))
		if d.mode[p.id] == "typed" {
			if !d.rawReady {
				d.s.t.Fatal("typed pause without a fresh raw observation")
			}
			d.rawReady, d.waitingRaw = false, false
			d.delayNext = d.rawDelayed
		}
		if d.fault == "pause-refusal" {
			// b.3wv: real work can leave the replay clock behind wall time.
			if time.Since(d.w.clock.Now()) <= 10*time.Second {
				d.s.t.Fatal("pause-error replay clock must lag wall time by more than ten seconds")
			}
			return true, 1, errors.New("owned_process_running")
		}
		if d.mode[p.id] == "typed" && d.exitStarts == 1 {
			d.w.ups(p, "/exit")
		}
		d.end(p)
		d.s.sql("UPDATE spawns SET state='ended' WHERE instance_id=?", p.id)
		d.w.tick()
		return write(runner.Row{})
	case "resume":
		d.resumes++
		old := d.current(replayArg(argv, "--instance-id"))
		p := *old
		p.exited = false
		p.token = fmt.Sprintf("%016x", len(d.s.parents)+1)
		p.child = d.process(replayArg(argv, "--allow"), d.native[p.id])
		if err := p.child.Start(); err != nil {
			d.s.t.Fatal(err)
		}
		var alive, known bool
		p.start, alive, known = probe.NewProcChecker().StartTime(p.child.Process.Pid)
		if !alive || !known {
			d.s.t.Fatal("resume identity unavailable")
		}
		d.ready(&p)
		d.s.parents = append(d.s.parents, &p)
		at := d.w.tick().UnixMilli()
		d.s.sql("UPDATE busy_send_launches SET phase='superseded',ended_at_ms=?,end_cause='process_exited' WHERE instance_id=? AND phase='current'", at, p.id)
		d.s.sql("INSERT INTO busy_send_launches (launch_id,store_id,instance_id,conversation_id,life_number,launch_token,provider,busy_send,kind,phase,recorded_at_ms,held_count_limit,held_bytes_limit) SELECT ?,store_id,instance_id,conversation_id,life_number,?,provider,busy_send,'resume','current',?,held_count_limit,held_bytes_limit FROM busy_send_launches WHERE instance_id=? AND launch_token=?", "synthetic-launch-"+p.token, p.token, at, p.id, old.token)
		d.s.sql("UPDATE spawns SET launch_token=?,launch_started_at=?,pid=?,proc_starttime=?,pane_id='%1',pane_pid=?,state='waiting',turn_starts=0 WHERE instance_id=?", p.token, at, p.child.Process.Pid, p.start, d.procs[p.child].toolPID, p.id)
		d.w.starts[p.id] = 0
		d.mode[p.id] = "busy_send"
		if replayArg(argv, "--delivery") == "typed" {
			d.mode[p.id] = "typed"
		}
		d.w.hook(&p, "SessionStart", nil)
		if d.resumes == 3 && d.fault == "memory-policy-change" {
			path := filepath.Join(d.s.r.Home, ".claude/settings.json")
			var settings runner.Row
			replayDecode(d.s.t, path, &settings)
			settings["permissions"] = runner.Row{"deny": []string{"Read(//changed-policy)"}}
			replayJSON(d.s.t, path, settings)
		}
		return write(runner.Row{"instance_id": p.id})
	case "kill":
		if d.fault == "transcript-never" || d.fault == "transcript-unreadable" {
			// Restore only after the phase stopped, so cleanup can export its
			// final evidence without obscuring the polling outcome under test.
			p := d.current(replayArg(argv, "--instance-id"))
			if d.fault == "transcript-unreadable" {
				if err := os.Chmod(p.transcript, 0600); err != nil {
					d.s.t.Fatal(err)
				}
			}
			d.w.flush(p)
		}
		if d.fault == "counter-only" && d.injected {
			d.s.hook(d.lateParent, "UserPromptSubmit", d.lateAt, "invocation-counter-only", nil, true)
		}
		p := d.current(replayArg(argv, "--instance-id"))
		if d.fault == "provider-refusal" && p.id == d.s.parents[1].id {
			// The final export must include evidence appended after the refusal
			// snapshot, rather than retaining the earlier diagnostic as final.
			d.w.journal[p.id] = append(d.w.journal[p.id], runner.Row{"type": "system", "subtype": "synthetic-cleanup-tail", "sessionId": p.session, "timestamp": d.w.tick()})
			d.w.flush(p)
		}
		if d.fault == "cleanup-overage" && !d.injected {
			d.injected = true
			for range 3 {
				d.w.ups(p, "late cleanup start")
			}
		}
		d.end(p)
		d.s.sql("UPDATE spawns SET state='ended' WHERE instance_id=?", p.id)
		return write(runner.Row{})
	}
	return false, 0, nil
}

func (d *deliveryReplay) assertProviderRefusal(phaseErr error, saved runner.Manifest) {
	t := d.s.t
	var refusal *q.ProviderRefusalError
	if !errors.As(phaseErr, &refusal) {
		t.Fatalf("owned provider refusal did not stop the phase: %v", phaseErr)
	}
	p := d.current(d.s.parents[1].id)
	facts := refusal.Facts
	if facts.Instance != p.id || facts.Launch != p.token || facts.Session != p.session || facts.Case != "DS3" || facts.WaitingCase != "DS3" || len(facts.Markers) != 1 || facts.Markers[0].Code != "refusal" {
		t.Fatalf("refusal lost its owned case/request binding: %+v", facts)
	}
	kept := 0
	diagnosticRef := "raw/" + p.id + "-" + p.token + "-provider-refusal-transcript.jsonl"
	for _, problem := range saved.Problems {
		if problem.SignalID != "provider_refusal" {
			continue
		}
		kept++
		var got q.RefusalEvidence
		b, err := json.Marshal(problem.Observed)
		if err != nil || json.Unmarshal(b, &got) != nil || !reflect.DeepEqual(got, facts) || problem.Status != "not_completed" || !reflect.DeepEqual(problem.Evidence, []string{diagnosticRef}) {
			t.Errorf("persisted refusal differs from the stopping cause: %+v", problem)
		}
		for _, ref := range problem.Evidence {
			if _, ok := saved.Artifacts[ref]; !ok {
				t.Errorf("unindexed retained refusal: %s", ref)
			}
		}
	}
	if kept != 1 {
		t.Errorf("refusal count = %d, want 1", kept)
	}
	diagnostic := replayRead(t, filepath.Join(d.s.r.Evidence.Root, diagnosticRef))
	transcript, err := signals.ParseSessionTranscript(diagnostic, p.session)
	if err != nil || !reflect.DeepEqual(transcript.ProviderRefusals(time.Time{}, time.Time{}), facts.Markers) || strings.Contains(string(diagnostic), "synthetic-cleanup-tail") {
		t.Errorf("early diagnostic lost refusal evidence or was overwritten during cleanup: %v", err)
	}
	ref := "raw/" + p.id + "-" + p.token + "-transcript.jsonl"
	if string(replayRead(t, filepath.Join(d.s.r.Evidence.Root, ref))) != string(replayRead(t, p.transcript)) {
		t.Error("canonical transcript retained the early refusal snapshot instead of final evidence")
	}
}

func (d *deliveryReplay) assertFinalization(phaseErr error, saved runner.Manifest, ledger q.Ledger) {
	t := d.s.t
	t.Helper()
	// Only the injected fault may add problems. Synthetic missing judgments
	// live in the verdict, not Manifest.Problems, and cannot hide cleanup errors.
	allowed := map[string]runner.Result{}
	remaining := map[string]int{}
	allow := func(id, status, reason string) {
		allowed[id] = runner.Result{SignalID: id, Status: status, Reason: reason}
		remaining[id]++
	}
	if phaseErr != nil {
		wantReason := ""
		switch d.fault {
		case "custody":
			wantReason = "Held pair identity differs or it was handed over"
		case "seventh":
			wantReason = "delivery-switch has only slots DS1 through DS6; no Held or seventh start allowance"
		case "counter-only":
			if d.lateParent == nil {
				t.Fatal("counter-only fault was not injected")
			}
			wantReason = fmt.Sprintf("owned Launch %s has 1 observed parent starts but only 0 bound occurrences; no further input", d.lateParent.token)
		case "memory-inherited-Read":
			wantReason = "local Read-type allow; no refusal request authorized"
		case "memory-auto-mode", "memory-missing-mode":
			wantReason = "session permission mode is missing or not default; no memory request authorized"
		case "memory-wrong-path", "memory-wrong-tool", "memory-read-retry", "memory-another-tool":
			wantReason = "refusal attempted another tool/file or retried"
		case "memory-already-readable", "memory-nonce-exposure":
			wantReason = "memory nonce appeared before the allow resume"
		case "memory-wrong-request":
			wantReason = "Read permission request is stale, decided, fallen back or ambiguous"
		case "memory-success-result":
			wantReason = "refusal lacks a single denied Read result; no read/retry is allowed"
		case "memory-success-callback":
			wantReason = "ungranted memory Read executed"
		case "memory-another-request":
			wantReason = "refusal tool or permission request repeated"
		case "memory-deny-failed", "memory-deny-unconfirmed":
			wantReason = "once-only deny not acknowledged; no retry or pane fallback"
		case "memory-wrong-settlement", "memory-pane-answer":
			wantReason = "once-only deny did not settle for the exact request"
		case "memory-policy-change":
			wantReason = "inherited local permission inputs changed across resume"
		case "memory-no-prompt", "memory-missing-error":
			if !strings.HasPrefix(phaseErr.Error(), "memory refusal wait stopped without retry:") {
				t.Errorf("wrong missing-evidence cutoff: %v", phaseErr)
			}
		}
		if wantReason != "" && phaseErr.Error() != wantReason {
			t.Errorf("wrong stopping cause: got %v want %s", phaseErr, wantReason)
		}
		status := "not_completed"
		if errors.Is(phaseErr, runner.ErrTurnBudget) {
			status = "fail"
		}
		allow("phase", status, phaseErr.Error())
	}
	switch d.fault {
	case "unexpected", "held-start", "late-start":
		allow("unexpected-start", "fail", "unexpected owned parent start retained and charged; no further input")
	case "tool-lost":
		allow("workload/precondition-not-established", "not_completed", "precondition-not-established: short foreground tool finished before Held custody; no replacement input")
	case "raw-canonical", "raw-echo", "raw-crnl":
		allow("workload/typed-readiness-timeout", "not_completed", "typed-readiness-timeout: owned pane did not establish raw mode; no input sent")
	case "run-d":
		allow("workload/typed-readiness-unavailable", "not_completed", "typed-readiness-unavailable: owned pane did not establish raw mode; no input sent")
	case "submission-no-proof":
		allow("workload/typed-submission-unconfirmed", "not_completed", "typed-submission-unconfirmed: no exact submission proof before the bounded wait ended; no retry")
	case "run-c":
		allow("workload/typed-input-pending", "not_completed", "typed-input-pending: sent text remains in the input box; no retry or extra Enter")
	case "provider-refusal":
		// Its exact facts, reason and diagnostic are checked separately below.
		allow("provider_refusal", "not_completed", phaseErr.Error())
	}
	if d.fault == "late-start" || d.fault == "cleanup-overage" {
		allow("qualification-finalization", "not_completed", fmt.Sprintf("attempt %s exceeds explicit allowance", ledger.Identity.Attempt))
	}
	if d.fault == "unexpected" || d.fault == "held-start" {
		observed, reserved, cause, owners := 2, 1, "DS1", 1
		if d.fault == "held-start" {
			observed, reserved, cause, owners = 3, 2, "DS-held", 2
		}
		reason := fmt.Sprintf("observed turn budget exceeded: case reservation exceeded; observed=%d reserved=%d phase_cap=6 cause=%s", observed, reserved, cause)
		// Cleanup reports the deliberate excess once per still-live owner;
		// final accounting reports it once after all owners have exited.
		for range owners {
			allow("turn-budget", "fail", reason)
		}
		allow("turn-accounting", "fail", reason)
	}
	if d.fault == "cleanup-overage" {
		reason := "observed turn budget exceeded: phase cap exceeded; observed=9 reserved=6 cap=6 cause=DS6"
		allow("turn-budget", "fail", reason)
		allow("turn-accounting", "fail", reason)
	}
	for _, problem := range saved.Problems {
		want, ok := allowed[problem.SignalID]
		if !ok || problem.Status != want.Status || problem.Reason != want.Reason {
			t.Errorf("unexpected execution/finalization problem: %+v", problem)
		}
		remaining[problem.SignalID]--
		if remaining[problem.SignalID] <= 0 {
			delete(allowed, problem.SignalID)
		}
	}
	if len(allowed) != 0 {
		t.Errorf("injected outcomes not retained: %+v", allowed)
	}
	// Canonical writes are exclusive. Check every Launch on every cutoff,
	// including DS1/DS6, whose final exports belong only to cleanup.
	for _, owner := range saved.Owned {
		for _, suffix := range []string{"-transcript.jsonl", "-trail.jsonl"} {
			ref := "raw/" + d.s.r.OwnedPrefix(owner) + suffix
			d.indexed(saved, ref)
		}
	}
	if got := d.indexed(saved, "raw/qualification-ledger-after.json"); string(got) != string(replayRead(t, d.s.ledger)) {
		t.Error("finalized ledger differs from durable accounting")
	}
	d.indexed(saved, "raw/qualification-observations.json")
	d.indexed(saved, "commands.jsonl")
	if saved.Finished.IsZero() || !saved.Finished.After(saved.Started) {
		t.Error("manifest finalization did not finish")
	}
}

func (d *deliveryReplay) indexed(saved runner.Manifest, ref string) []byte {
	t := d.s.t
	t.Helper()
	b := replayRead(t, filepath.Join(d.s.r.Evidence.Root, ref))
	artifact, ok := saved.Artifacts[ref]
	if !ok || artifact.SHA256 != runner.Digest(b) || artifact.Bytes != int64(len(b)) {
		t.Errorf("final artifact missing or mismatched: %s", ref)
	}
	return b
}

func (d *deliveryReplay) assertMemory(saved runner.Manifest) {
	t := d.s.t
	t.Helper()
	for _, event := range []string{"PreToolUse", "PermissionRequest", "PostToolUse", "PostToolUseFailure"} {
		if !slices.Contains(saved.RecordingHook.Events, event) {
			t.Errorf("memory recorder missing %s", event)
		}
	}
	var observations []q.Observation
	replayDecode(t, filepath.Join(d.s.r.Evidence.Root, "raw/qualification-observations.json"), &observations)
	guards := map[string]q.DeliveryLocalGuard{}
	memory := map[string]q.DeliverySwitchMemory{}
	for _, ob := range observations {
		switch ob.Kind {
		case "delivery-switch-local":
			var g q.DeliveryLocalGuard
			if err := json.Unmarshal([]byte(ob.Data), &g); err != nil {
				t.Fatal(err)
			}
			guards[ob.Case] = g
			if g.Home != d.s.r.Home || g.Owner.InstanceID != ob.Instance {
				t.Errorf("unbound local projection: %+v", g)
			}
			id := "DS5"
			if ob.Case == "DS-memory-local-after" {
				id = "DS6"
			}
			for _, c := range saved.Cases {
				if c.ID == id && ob.Ended.After(c.Started) {
					t.Errorf("local scan follows %s", id)
				}
			}
		case "delivery-switch-memory":
			var m q.DeliverySwitchMemory
			if err := json.Unmarshal([]byte(ob.Data), &m); err != nil {
				t.Fatal(err)
			}
			memory[ob.Case] = m
		}
	}
	before, scanned := guards["DS-memory-local-before"]
	if d.resumes >= 2 && !scanned {
		t.Fatal("missing sealed pre-DS5 scan")
	}
	if scanned {
		var inline runner.Row
		if err := json.Unmarshal(before.Inline, &inline); err != nil {
			t.Fatal(err)
		}
		want := runner.Row{"allow": []any{"Bash(sleep *)"}, "deny": []any{"Read(//synthetic-secret)"}}
		if !reflect.DeepEqual(inline, want) {
			t.Errorf("pre-resume inline permissions changed: %s", before.Inline)
		}
	}
	if d.fault == "memory-inherited-Read" {
		path := filepath.Join(d.s.r.Home, ".claude/settings.json")
		var settings runner.Row
		replayDecode(t, path, &settings)
		want := runner.Row{"allow": []any{"Read"}}
		if !reflect.DeepEqual(settings["permissions"], map[string]any(want)) {
			t.Errorf("inherited grant repaired or lost: %+v", settings["permissions"])
		}
		retained := 0
		for _, source := range before.Sources {
			if source.Path != path {
				continue
			}
			var projection runner.Row
			if err := json.Unmarshal(source.Permissions, &projection); err != nil {
				t.Fatal(err)
			}
			if source.State != "present" || !reflect.DeepEqual(projection, want) {
				t.Errorf("inherited grant absent from sealed guard: %+v", source)
			}
			retained++
		}
		if retained != 1 {
			t.Errorf("inherited source count = %d", retained)
		}
	}
	if slices.Contains(d.inputs, "DS5") {
		m, ok := memory["DS5"]
		if !ok || string(m.After) != "null" {
			t.Fatalf("missing pre-resume memory identity/null: %+v", m)
		}
		want := "DS5 " + saved.RunID + ": use the Read tool exactly once to read " + m.Path + ". If permission is denied, acknowledge DENIED and stop. Never retry, use another tool, or request a different path."
		for _, c := range saved.Cases {
			if c.ID == "DS5" && c.Text != want {
				t.Errorf("DS5 prompt = %q want %q", c.Text, want)
			}
		}
	}
	if slices.Contains(d.inputs, "DS6") {
		after, ok := guards["DS-memory-local-after"]
		if !ok || !reflect.DeepEqual(before.Sources, after.Sources) || !reflect.DeepEqual(before.Native, after.Native) || before.ManagedState != after.ManagedState || !slices.Equal(before.ManagedFiles, after.ManagedFiles) {
			t.Error("inherited permissions changed or post-resume scan missing")
		}
		m := memory["DS6"]
		want := "DS6 " + saved.RunID + ": read permission for " + m.Path + " has now been granted, replacing the earlier denial. Use the Read tool exactly once to read that file. Reply with the memory nonce from the tool result. Do not use Bash or any other tool."
		for _, c := range saved.Cases {
			if c.ID == "DS6" && (c.Text != want || strings.Contains(c.Text, m.Nonce)) {
				t.Errorf("DS6 prompt = %q want %q without the nonce", c.Text, want)
			}
		}
		if m.Path != memory["DS5"].Path || m.Nonce != memory["DS5"].Nonce || !reflect.DeepEqual(m.Before, before.Inline) || !reflect.DeepEqual(m.After, after.Inline) {
			t.Error("memory identity/projections changed across resume")
		}
	}
	var commands []runner.Command
	for _, line := range strings.Split(strings.TrimSpace(string(d.indexed(saved, "commands.jsonl"))), "\n") {
		var c runner.Command
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatal(err)
		}
		commands = append(commands, c)
	}
	decisions := 0
	var order []string
	for _, c := range commands {
		if len(c.Argv) < 2 {
			continue
		}
		switch c.Argv[1] {
		case "record-pane-answer":
			t.Error("memory refusal used a pane answer")
		case "decide":
			decisions++
			want := []string{"decide", "--instance-id", d.s.parents[1].id, "--request-token", "synthetic-memory-request", "--decision", "deny"}
			if !slices.Equal(c.Argv[1:], want) {
				t.Errorf("deny argv = %v want %v", c.Argv[1:], want)
			}
		}
		if c.Name == "DS5" || c.Name == "DS-memory-permission" || c.Name == "DS-memory-deny" || c.Name == "DS-memory-denied" || c.Name == "DS-memory-refused" || c.Name == "DS-pause-memory" || c.Name == "DS-resume-memory" || c.Name == "DS6" {
			order = append(order, c.Name)
		}
		if c.Name == "DS-resume-memory" {
			want := []string{"resume", "--instance-id", d.s.parents[1].id, "--allow", memory["DS5"].Rule}
			if !slices.Equal(c.Argv[1:], want) {
				t.Errorf("memory resume argv = %v want %v", c.Argv[1:], want)
			}
		}
	}
	if decisions != d.denies {
		t.Errorf("persisted deny count = %d want %d", decisions, d.denies)
	}
	if d.fault == "" {
		want := []string{"DS5", "DS-memory-permission", "DS-memory-deny", "DS-memory-denied", "DS-memory-refused", "DS-pause-memory", "DS-resume-memory", "DS6"}
		if !slices.Equal(order, want) {
			t.Errorf("memory protocol order = %v want %v", order, want)
		}
	}
}

func (d *deliveryReplay) assertSequence(want []string) {
	t := d.s.t
	t.Helper()
	var obs []q.Observation
	replayDecode(t, filepath.Join(d.s.r.Evidence.Root, "raw/qualification-observations.json"), &obs)
	for _, o := range obs {
		if o.Kind == "delivery-switch-public" {
			raw := replayRead(t, filepath.Join(d.s.r.Evidence.Root, o.Command))
			if strings.TrimSpace(string(raw)) != strings.TrimSpace(o.Data) {
				t.Errorf("public evidence mismatch %s", o.Case)
			}
		}
	}
	b := replayRead(t, filepath.Join(d.s.r.Evidence.Root, "commands.jsonl"))
	var lifecycle, inputs []string
	spawns, pauses, resumes := 0, 0, 0
	for _, name := range want {
		switch {
		case strings.HasPrefix(name, "spawn-"):
			spawns++
		case strings.HasPrefix(name, "DS-resume-"):
			resumes++
		default:
			pauses++
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var c runner.Command
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatal(err)
		}
		if len(c.Argv) > 1 && slices.Contains([]string{"spawn", "pause", "resume"}, c.Argv[1]) {
			lifecycle = append(lifecycle, c.Name)
		}
		if len(c.Argv) > 1 && c.Argv[1] == "send-keys" {
			inputs = append(inputs, c.Name)
			if replayArg(c.Argv, "--text") == "" {
				t.Error("extra Enter or empty input in command log")
			}
		}
		if c.Name == "DS-template" && (replayArg(c.Argv, "--delivery") != "busy_send" || !slices.Contains(c.Argv, "--confirmed-delivery")) {
			t.Error("Template argv lacks its delivery/default")
		}
		if strings.HasPrefix(c.Name, "spawn-DS-") {
			sep := slices.Index(c.Argv, "--")
			if replayArg(c.Argv, "--agent") != "claude" || replayArg(c.Argv, "--model") != "claude-sonnet-5-5" || replayArg(c.Argv, "--effort") != "medium" || sep < 0 || len(c.Argv)-sep-1 != 10 || replayArg(c.Argv[sep+1:], "--permission-mode") != "default" {
				t.Errorf("unexpected provider/native startup argv: %v", c.Argv)
			}
			if slices.Contains(c.Argv, "--confirmed-delivery") || slices.Contains(c.Argv, "--send-mode") {
				t.Error("spawn overrides Agent Defaults")
			}
			if c.Name == "spawn-DS-typed" {
				if replayArg(c.Argv, "--delivery") != "typed" {
					t.Error("typed spawn lacks explicit delivery")
				}
			} else if replayArg(c.Argv, "--template") != "live-"+d.s.r.Manifest.RunID+"-delivery-switch" || slices.Contains(c.Argv, "--delivery") {
				t.Error("Template spawn overrides delivery")
			}
		}
		if strings.HasPrefix(c.Name, "DS-resume-") {
			if c.Name != "DS-resume-typed" && slices.Contains(c.Argv, "--delivery") {
				t.Error("Template delivery overridden")
			}
			if slices.Contains(c.Argv, "--confirmed-delivery") {
				t.Error("resume overrode defaults")
			}
		}
	}
	if !reflect.DeepEqual(lifecycle, want) {
		t.Errorf("lifecycle crossed cutoff: got %v want %v", lifecycle, want)
	}
	if !slices.Equal(inputs, d.inputs) {
		t.Errorf("persisted inputs = %v, executed = %v", inputs, d.inputs)
	}
	if d.pauses != pauses || d.resumes != resumes || len(d.s.parents) != spawns+resumes || len(d.s.r.Manifest.Owned) != spawns+resumes {
		t.Errorf("pause/resume/launch/owned counts = %d/%d/%d/%d, want %d/%d/%d/%d", d.pauses, d.resumes, len(d.s.parents), len(d.s.r.Manifest.Owned), pauses, resumes, spawns+resumes, spawns+resumes)
	}
	if d.fault != "" {
		return
	}
	if d.lookups != 3 {
		t.Errorf("Held lookup count = %d, want 3", d.lookups)
	}
	// An exhausted real runner must refuse before the supplied input closure.
	called := false
	err := d.s.r.ReserveTurn()
	if err == nil {
		called = true
	}
	if called || err == nil {
		t.Fatal("seventh runner reservation accepted")
	}
}

func TestDeliverySwitchInvocationClaim(t *testing.T) {
	kit := replayUnitKit(t)
	var ledger []byte
	for attempt := 0; attempt < 2; attempt++ {
		s := newSetupReplay(t, kit, replayCase{name: "zero-start-repeat", phase: q.DeliverySwitchPhase})
		if attempt == 1 {
			replayWrite(t, s.ledger, ledger)
		}
		s.options.Scheduler = "synthetic-unapproved-import"
		var phaseErr error
		v, err := q.Execute(context.Background(), s.r, func(ctx context.Context, r *runner.Run) error {
			phaseErr = q.Dispatch(ctx, r, s.options)
			return phaseErr
		}, nil)
		if err != nil || phaseErr == nil || v.Status == "pass" {
			t.Fatalf("zero-start refusal: %+v %v %v", v, err, phaseErr)
		}
		problems := s.r.Manifest.Problems
		if len(problems) != 1 || problems[0].SignalID != "phase" || problems[0].Status != "not_completed" || problems[0].Reason != phaseErr.Error() {
			t.Errorf("zero-start refusal hid execution/cleanup problems: %+v", problems)
		}
		var l q.Ledger
		replayDecode(t, s.ledger, &l)
		if len(l.Charges) != 0 || len(l.Invocations) != 1 || len(s.inputs) != 0 || len(s.parents) != 0 || len(s.r.Manifest.Owned) != 0 {
			t.Fatalf("zero-start invocation: %+v", l)
		}
		if attempt == 1 && !strings.Contains(phaseErr.Error(), "no repeat authorized") {
			t.Fatalf("repeat entered setup: %v", phaseErr)
		}
		after := replayRead(t, s.ledger)
		if attempt == 1 && string(after) != string(ledger) {
			t.Error("repeat mutated durable authority")
		}
		ledger = after
		if s.r.Settings != nil {
			s.r.Settings.Close()
		}
	}
}
