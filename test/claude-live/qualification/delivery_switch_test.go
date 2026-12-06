package qualification_test

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/test/claude-live/internal/qualificationfix"
	q "github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
)

func deliveryContract(t *testing.T) ([]byte, q.DeliverySwitchContract) {
	t.Helper()
	b, err := os.ReadFile("../../../docs/caller-contract.md")
	if err != nil {
		t.Fatal(err)
	}
	c, err := q.ParseDeliverySwitchContract("delivery-switch-v1", b)
	if err != nil {
		t.Fatal(err)
	}
	return b, c
}
func TestDeliverySwitchContractProfile(t *testing.T) {
	doc, want := deliveryContract(t)
	for _, tc := range []struct {
		name               string
		change             func(string) string
		bad, digestChanged bool
	}{
		{"outside", func(s string) string { return s + "\n## Synthetic unrelated appendix\nOnly unit context.\n" }, false, false},
		{"whitespace", func(s string) string {
			return strings.Replace(s, "overrides the Template", "overrides  the\nTemplate", 1)
		}, false, true},
		{"wording", func(s string) string {
			return strings.Replace(s, "## Delivery Setting\n", "## Delivery Setting\n\nSynthetic editorial introduction.\n", 1)
		}, false, true},
		{"missing", func(s string) string { return strings.Replace(s, "### Typed Claude", "### Unavailable Claude", 1) }, true, false},
		{"duplicate", func(s string) string { return s + "\n## Delivery Setting\n" }, true, false},
		{"changed-semantics", func(s string) string {
			return strings.ReplaceAll(s, "`resend_safe: true`, `retry_with: new_id`", "`resend_safe: false`, `retry_with: new_id`")
		}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := q.ParseDeliverySwitchContract(q.DeliverySwitchProfile, []byte(tc.change(string(doc))))
			if tc.bad {
				if err == nil {
					t.Fatal("missing/changed contract accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			changed := !reflect.DeepEqual(got.Sections, want.Sections)
			if changed != tc.digestChanged {
				t.Fatalf("evidence digests changed=%t", changed)
			}
			got.Sections = want.Sections
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("editorial edit changed expectations: %+v", got)
			}
		})
	}
	if _, err := q.ParseDeliverySwitchContract("delivery-switch-unknown", doc); err == nil {
		t.Fatal("unknown profile accepted")
	}
}

// Small phase-specific adapter over the shared confined capture/recorder/journal
// fixtures. All added facts are labelled synthetic, never native qualification.
type deliveryUnit struct {
	t        *testing.T
	f        *qualificationfix.Fixture
	c        q.Capture
	contract q.DeliverySwitchContract
}

func (u *deliveryUnit) command(name, verb string, at int64, row any, args ...string) {
	ref := putCommand(u.f, &u.c, name, row)
	cmd := u.c.Commands[ref]
	cmd.Argv = append([]string{"ad", verb}, args...)
	cmd.Started = evidenceTime(at)
	cmd.Ended = evidenceTime(at + 1)
	u.c.Commands[ref] = cmd
	b := u.f.Read(ref)
	u.c.Observations = append(u.c.Observations, q.Observation{Kind: "delivery-switch-public", Case: name, Instance: deliveryUnitArg(args, "--instance-id"), Command: ref, Started: cmd.Started, Ended: cmd.Ended, Data: string(b)})
}
func deliveryUnitArg(args []string, key string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == key {
			return args[i+1]
		}
	}
	return ""
}
func (u *deliveryUnit) observation(name, kind string, at int64, value any) {
	b, _ := json.Marshal(value)
	u.c.Observations = append(u.c.Observations, q.Observation{Case: name, Kind: kind, Started: evidenceTime(at), Ended: evidenceTime(at), Data: string(b)})
}
func (u *deliveryUnit) coverage(index int, label string, at int64, covered bool) {
	o := u.c.Owners[index].Owner
	row := runner.Row{"instance_id": o.InstanceID, "agent": "claude", "session_id": o.SessionID, "cwd": o.CWD, "jsonl_path": o.Transcript, "busy_send": "not_covered", "agent_args": []string{"--model", "claude-sonnet-5-5", "--effort", "medium", "--permission-mode", "default"}}
	if covered {
		row["busy_send"] = "covered"
		row["agent_defaults"] = runner.Row{"confirmed_delivery": true}
		row["delivery"] = runner.Row{}
		row["delivery_capabilities"] = runner.Row{}
	}
	u.command(label+"-get", "get", at, row, "--instance-id", o.InstanceID)
	u.command(label+"-get-many", "get-many", at+2, runner.Row{"spawns": []runner.Row{row}, "not_found": []string{}}, o.InstanceID)
}
func (u *deliveryUnit) pause(index int, label string, at int64) {
	o := u.c.Owners[index].Owner
	if label == "DS4" {
		u.typedRaw(index, label, at)
	}
	u.command(label, "pause", at, runner.Row{}, "--instance-id", o.InstanceID)
	u.observation(label, "delivery-switch-exit", at, q.DeliverySwitchExit{Owner: o, Before: evidenceTime(at), After: evidenceTime(at + 2), Processes: []q.DeliverySwitchProcess{{PID: o.PID, Start: o.ProcessStart, Gone: true}}})
}
func (u *deliveryUnit) input(index int, id, text string, at int64, typed bool) {
	oe := &u.c.Owners[index]
	o := oe.Owner
	mode, input := "typed", text
	args := []string{"--instance-id", o.InstanceID, "--text", text}
	if typed {
		u.typedRaw(index, id, at)
	}
	if !typed {
		mode = "wait_turn"
		args = append(args, "--send-mode", mode, "--confirmed-delivery", "--caller-uuid", u.c.Manifest.RunID, "--delivery-request-id", id)
		h := "handover-" + id
		oe.Snapshot.Tables["handovers"] = append(oe.Snapshot.Tables["handovers"], runner.Row{"handover_id": h, "instance_id": o.InstanceID, "session_id": o.SessionID, "launch_token": o.LaunchToken, "boundary": "turn_end"})
		oe.Snapshot.Tables["messages"] = append(oe.Snapshot.Tables["messages"], runner.Row{"message_id": id, "instance_id": o.InstanceID, "text": text, "text_sha256": runner.Digest([]byte(text)), "accepted_seq": int64(1)})
		oe.Snapshot.Tables["members"] = append(oe.Snapshot.Tables["members"], runner.Row{"handover_id": h, "message_id": id, "member_index": int64(0), "prompt_index": int64(0)})
		oe.Snapshot.Tables["prompts"] = append(oe.Snapshot.Tables["prompts"], runner.Row{"handover_id": h, "prompt_index": int64(0), "message_count": int64(1), "emission": "issued"})
		input = q.Transform(string(store.RenderBusySendPromptBody([][]byte{[]byte(text)})), "wait_turn")
	}
	u.command(id, "send-keys", at, runner.Row{}, args...)
	var ref string
	for _, c := range u.c.Commands {
		if c.Name == id {
			ref = c.Stdout
		}
	}
	u.c.Manifest.Cases = append(u.c.Manifest.Cases, runner.Case{ID: id, InstanceID: o.InstanceID, Text: text, Mode: mode, Started: evidenceTime(at), Ended: evidenceTime(at + 1), Command: ref})
	h := unitHook(u.t, u.f, o, "UserPromptSubmit", evidenceTime(at+2), runner.Row{"prompt_id": id, "prompt": input})
	u.c.Hooks = append(u.c.Hooks, h)
	u.c.After.Charges = append(u.c.After.Charges, q.Charge{ID: id, Phase: q.DeliverySwitchPhase, Attempt: u.c.After.Identity.Attempt, Launch: o.LaunchToken, Prompt: id + "@" + h.Reference, Reserved: 1, Actual: 1, Reconciled: true, Evidence: []string{h.Reference}})
	modelInput := input
	if !typed {
		modelInput = signals.NativeWake(input)
	}
	b, _ := unitJournal(u.t, o.SessionID, id, "user", modelInput, evidenceTime(at+3))
	row, _ := json.Marshal(runner.Row{"type": "user", "uuid": id, "sessionId": o.SessionID, "timestamp": evidenceTime(at + 2), "permissionMode": "default", "message": runner.Row{"role": "user", "content": input}})
	b = append(b, append(row, '\n')...)
	if len(oe.Transcript.Rows) != 0 {
		b = append(u.f.Read(oe.TranscriptRef), b...)
	}
	var err error
	oe.Transcript, err = signals.ParseTranscript(b, o.SessionID)
	if err != nil {
		u.t.Fatal(err)
	}
	u.f.PutBytes(oe.TranscriptRef, b)
	if typed {
		u.command(id+"-submission-pane", "read-pane", at+3, runner.Row{"pane": "────────────\n❯\n────────────"}, "--instance-id", o.InstanceID, "--n-lines", "80")
		u.observation(id, "delivery-switch-submission", at+4, []string{h.Reference, oe.TranscriptRef})
		u.c.Observations[len(u.c.Observations)-1].Instance = o.InstanceID
	}
}

func (u *deliveryUnit) typedRaw(index int, id string, at int64) {
	o := u.c.Owners[index].Owner
	o.Exited, o.StoppedAt = false, time.Time{}
	p := q.DeliverySwitchRawMode{Owner: o, Pane: "%1", TTY: "/dev/pts/1", Raw: true, At: evidenceTime(at - 1)}
	name := "session-" + o.InstanceID
	// A pane's process need not be the agent process. Keep these distinct.
	panePID := o.PID + 100
	p.Get = runner.Command{Name: id + "-raw-get", Argv: []string{"ad", "get", "--instance-id", o.InstanceID}, Started: evidenceTime(at - 4), Ended: evidenceTime(at - 3), Stdout: "raw/" + id + "-get.stdout"}
	b, err := json.Marshal(runner.Row{"instance_id": o.InstanceID, "session_id": o.SessionID, "cwd": o.CWD, "agent": "claude", "state": "waiting", "tmux_session_name": name, "tmux_socket": o.Socket})
	if err != nil {
		u.t.Fatal(err)
	}
	p.GetOutput = string(b)
	p.Store = runner.Snapshot{InstanceID: o.InstanceID, Observed: evidenceTime(at - 3), ReadCompleted: evidenceTime(at - 3), Tables: map[string][]runner.Row{"spawns": {{"instance_id": o.InstanceID, "session_id": o.SessionID, "launch_token": o.LaunchToken, "state": "waiting", "tmux_session_name": name, "tmux_socket": o.Socket, "pid": o.PID, "proc_starttime": o.ProcessStart, "pane_id": p.Pane, "pane_pid": panePID}}}}
	p.StoreRef = "raw/" + id + "-raw-store.json"
	u.f.Put(p.StoreRef, p.Store)
	u.c.Snapshots[p.StoreRef] = p.Store
	p.LookupOutput = fmt.Sprintf("%%1\t%d\t%s %%1\n", panePID, o.LaunchToken)
	p.TerminalOutput = strings.TrimSuffix(p.LookupOutput, "\n") + "\t" + p.TTY + "\n"
	p.Lookup = runner.Command{Name: id + "-raw-owner", Argv: []string{"tmux", "-S", o.Socket, "display-message", "-p", "-t", "=" + name + ":", "#{pane_id}\t#{pane_pid}\t#{@ad_pane}"}, Started: evidenceTime(at - 3), Ended: evidenceTime(at - 2), Stdout: "raw/" + id + "-owner.stdout"}
	p.Terminal = runner.Command{Name: id + "-raw-tty", Argv: []string{"tmux", "-S", o.Socket, "display-message", "-p", "-t", "=" + name + ":", "#{pane_id}\t#{pane_pid}\t#{@ad_pane}\t#{pane_tty}"}, Started: evidenceTime(at - 2), Ended: evidenceTime(at - 1), Stdout: "raw/" + id + "-tty.stdout"}
	for _, pair := range []struct {
		cmd    runner.Command
		output string
	}{{p.Get, p.GetOutput}, {p.Lookup, p.LookupOutput}, {p.Terminal, p.TerminalOutput}} {
		u.c.Commands[pair.cmd.Stdout] = pair.cmd
		u.f.PutBytes(pair.cmd.Stdout, []byte(pair.output))
	}
	u.observation(id, "delivery-switch-raw-mode", at-1, p)
	ob := &u.c.Observations[len(u.c.Observations)-1]
	ob.Instance, ob.Command, ob.Started = o.InstanceID, p.Terminal.Stdout, p.Get.Started
}
func newDeliveryUnit(t *testing.T) *deliveryUnit {
	t.Helper()
	doc, contract := deliveryContract(t)
	f := qualificationfix.New(t, "typed-controls")
	var err error
	f.Ledger, err = q.NewLedger(f.Ledger.Identity, q.DeliverySwitchPhase, q.SignalCharge{})
	if err != nil {
		t.Fatal(err)
	}
	f.Manifest.Phase = q.DeliverySwitchPhase
	f.Manifest.TurnBudget = 6
	f.Put("raw/qualification-ledger-before.json", f.Ledger)
	f.Put("raw/qualification-ledger-after.json", f.Ledger)
	c := f.Capture()
	if err := os.RemoveAll(f.Path("raw/hooks")); err != nil {
		t.Fatal(err)
	}
	for ref := range f.Manifest.Artifacts {
		if strings.HasPrefix(ref, "raw/hooks/") {
			delete(f.Manifest.Artifacts, ref)
		}
	}
	c.Owners = nil
	c.Hooks = nil
	c.Observations = nil
	c.Snapshots = map[string]runner.Snapshot{}
	c.Manifest.Owned = nil
	c.Manifest.Cases = nil
	c.Manifest.Finished = evidenceTime(200)
	c.Manifest.RecordingHook.Events = append(c.Manifest.RecordingHook.Events, "PermissionRequest", "PostToolUse", "PostToolUseFailure")
	f.Manifest.RecordingHook.Events = c.Manifest.RecordingHook.Events
	// Retain the capture start: its candidate identity commands predate these
	// synthetic observations and still have to be inside the manifest interval.
	u := &deliveryUnit{t: t, f: f, c: c, contract: contract}
	for i, interval := range [][2]int64{{0, 190}, {20, 62}, {70, 92}, {100, 126}, {130, 180}} {
		suffix := "switch"
		if i == 0 {
			suffix = "typed"
		}
		o := runner.Owned{Agent: "claude", InstanceID: "live-" + c.Manifest.RunID + "-" + suffix, SessionID: "synthetic-" + suffix, LaunchID: fmt.Sprint("launch-", i), LaunchToken: fmt.Sprint("token-", i), CWD: "/unit/" + suffix, Transcript: "/unit/home/.claude/projects/" + suffix + "/journal", Socket: "/unit/kit.sock", PID: i + 1, ProcessStart: "synthetic", Started: evidenceTime(interval[0]), StoppedAt: evidenceTime(interval[1]), Exited: true}
		prefix := o.InstanceID + "-" + o.LaunchToken
		s := runner.Snapshot{InstanceID: o.InstanceID, Observed: evidenceTime(interval[1] - 1), ReadCompleted: evidenceTime(interval[1]), Tables: map[string][]runner.Row{"spawns": {{"instance_id": o.InstanceID, "session_id": o.SessionID, "launch_token": o.LaunchToken, "state": "waiting"}}}}
		u.c.Owners = append(u.c.Owners, q.OwnerEvidence{Owner: o, Snapshot: s, SnapshotRef: "raw/final-" + prefix + "-store.json", TranscriptRef: "raw/" + prefix + "-transcript.jsonl"})
		u.c.Manifest.Owned = append(u.c.Manifest.Owned, o)
		f.PutBytes("raw/"+prefix+"-trail.jsonl", nil)
	}
	template := "live-" + c.Manifest.RunID + "-delivery-switch"
	for i, name := range []string{"DS-typed", "DS-switch"} {
		args := []string{"--agent", "claude", "--instance-id", u.c.Owners[i].Owner.InstanceID}
		if i == 0 {
			args = append(args, "--delivery", "typed")
		} else {
			args = append(args, "--template", template)
		}
		args = append(args, "--", "--model", "claude-sonnet-5-5", "--effort", "medium", "--allowedTools", "Bash", "--permission-mode", "default", "--append-system-prompt", "synthetic harmless instruction")
		u.command("spawn-"+name, "spawn", int64(1+i*20), runner.Row{}, args...)
	}
	u.command("DS-template", "make-template", 18, runner.Row{}, "--name", template, "--agent", "claude", "--delivery", "busy_send", "--confirmed-delivery")
	u.coverage(0, "DS-typed", 3, false)
	u.input(0, "DS1", "synthetic typed input", 10, true)
	u.coverage(1, "DS-covered", 23, true)
	u.input(1, "DS2", "synthetic run `sleep 12`", 40, false)
	o := u.c.Owners[1].Owner
	u.c.Hooks = append(u.c.Hooks, unitHook(t, f, o, "PreToolUse", evidenceTime(45), runner.Row{"tool_name": "Bash", "tool_use_id": "foreground", "tool_input": map[string]any{"command": "sleep 12"}}))
	u.c.Manifest.Cases = append(u.c.Manifest.Cases, runner.Case{ID: "DS-held", InstanceID: o.InstanceID, Text: "synthetic never-start text", Started: evidenceTime(50), Ended: evidenceTime(51)})
	for i, v := range []struct {
		name string
		at   int64
	}{{"DS-held-before-pause", 52}, {"DS-held-after-pause", 64}, {"DS-held-final", 76}} {
		r := runner.Row{"instance_id": o.InstanceID, "caller_uuid": c.Manifest.RunID, "request_id": "DS-held", "class": "held", "final": false, "retry_with": "none"}
		if i == 2 {
			r["class"] = "not_started"
			r["final"] = true
			r["reason"] = "delivery_switched"
			r["resend_safe"] = true
			r["retry_with"] = "new_id"
		}
		u.command(v.name, "get-delivery", v.at, runner.Row{"lookup": "found", "result": r}, "--caller-uuid", c.Manifest.RunID, "--delivery-request-id", "DS-held")
	}
	u.pause(1, "DS-pause-covered", 60)
	u.command("DS-resume-typed", "resume", 70, runner.Row{}, "--instance-id", o.InstanceID, "--delivery", "typed")
	u.coverage(2, "DS-switched-typed", 72, false)
	u.input(2, "DS3", "synthetic switched typed", 80, true)
	u.pause(2, "DS4", 90)
	u.c.After.Charges = append(u.c.After.Charges, q.Charge{ID: "DS4", Phase: q.DeliverySwitchPhase, Attempt: c.After.Identity.Attempt, Launch: u.c.Owners[2].Owner.LaunchToken, Prompt: "no-start", Reserved: 1, Actual: 0, Reconciled: true, Evidence: []string{"synthetic/no-start"}})
	u.command("DS-resume-busy", "resume", 100, runner.Row{}, "--instance-id", o.InstanceID)
	u.coverage(3, "DS-switched-busy", 102, true)
	path := "/unit/evidence/work-memory-" + c.Manifest.RunID + "/memory.txt"
	rule := "Read(/" + path + ")"
	memory := q.DeliverySwitchMemory{Path: path, Nonce: "independent-unit-nonce", Rule: rule, Before: json.RawMessage(`{"deny":["Read(//synthetic-secret)"]}`)}
	u.c.Owners[3].Transcript = u.c.Owners[2].Transcript
	f.PutBytes(u.c.Owners[3].TranscriptRef, f.Read(u.c.Owners[2].TranscriptRef))
	u.local(3, "DS-memory-local-before", 106, memory.Before)
	u.observation("DS5", "delivery-switch-memory", 108, memory)
	u.c.Observations[len(u.c.Observations)-1].Instance = o.InstanceID
	u.input(3, "DS5", "DS5 "+c.Manifest.RunID+": use the Read tool exactly once to read "+path+". If permission is denied, acknowledge DENIED and stop. Never retry, use another tool, or request a different path.", 110, false)
	u.refusedRead(path)
	memory.After, _ = json.Marshal(runner.Row{"deny": []string{"Read(//synthetic-secret)"}, "allow": []string{rule}})
	u.pause(3, "DS-pause-memory", 124)
	u.command("DS-resume-memory", "resume", 130, runner.Row{}, "--instance-id", o.InstanceID, "--allow", rule)
	u.c.Owners[4].Transcript = u.c.Owners[3].Transcript
	f.PutBytes(u.c.Owners[4].TranscriptRef, f.Read(u.c.Owners[3].TranscriptRef))
	u.local(4, "DS-memory-local-after", 132, memory.After)
	u.observation("DS6", "delivery-switch-memory", 132, memory)
	u.coverage(4, "DS-memory-covered", 133, true)
	u.command("DS-memory-pane-before", "read-pane", 137, runner.Row{"pane": "synthetic idle"}, "--instance-id", o.InstanceID)
	u.input(4, "DS6", "DS6 "+c.Manifest.RunID+": read permission for "+path+" has now been granted, replacing the earlier denial. Use the Read tool exactly once to read that file. Reply with the memory nonce from the tool result. Do not use Bash or any other tool.", 140, false)
	oe := &u.c.Owners[4]
	b := f.Read(oe.TranscriptRef)
	for _, row := range []runner.Row{
		{"type": "assistant", "sessionId": o.SessionID, "timestamp": evidenceTime(145), "message": runner.Row{"role": "assistant", "content": []runner.Row{{"type": "tool_use", "id": "memory-read", "name": "Read", "input": runner.Row{"file_path": path}}}}},
		{"type": "user", "sessionId": o.SessionID, "timestamp": evidenceTime(146), "message": runner.Row{"role": "user", "content": []runner.Row{{"type": "tool_result", "tool_use_id": "memory-read", "content": "memory nonce: " + memory.Nonce}}}},
	} {
		raw, _ := json.Marshal(row)
		b = append(b, append(raw, '\n')...)
	}
	oe.Transcript, err = signals.ParseTranscript(b, o.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	f.PutBytes(oe.TranscriptRef, b)
	u.c.Hooks = append(u.c.Hooks, unitHook(t, f, oe.Owner, "PreToolUse", evidenceTime(145), runner.Row{"tool_name": "Read", "tool_use_id": "memory-read", "tool_input": map[string]any{"file_path": path}}))
	u.command("DS-memory-pane-after", "read-pane", 150, runner.Row{"pane": "synthetic idle"}, "--instance-id", o.InstanceID)
	u.command("DS-memory-finished", "get", 152, runner.Row{"instance_id": o.InstanceID, "state": "waiting", "permission_requests": []any{}}, "--instance-id", o.InstanceID)
	f.PutBytes("work-memory-"+c.Manifest.RunID+"/memory.txt", []byte("memory nonce: "+memory.Nonce+"\n"))
	f.PutBytes("raw/docs/caller-contract.md", doc)
	f.Put("raw/delivery-switch-contract.json", contract)
	var installed runner.CandidateEvidence
	f.Decode("raw/candidate-installed.json", &installed)
	installed.Kit.Files["docs/caller-contract.md"] = runner.Artifact{SHA256: runner.Digest(doc), Bytes: int64(len(doc))}
	f.Put("raw/candidate-installed.json", installed)
	return u
}

// Explicit synthetic source inventory, independent of the production scanner.
func (u *deliveryUnit) local(index int, label string, at int64, inline json.RawMessage) {
	g := q.DeliveryLocalGuard{Home: "/unit/home", Owner: u.c.Owners[index].Owner, Inline: inline,
		ManagedState: "present", ManagedFiles: []string{"unit.json"}, Native: map[string][]string{"--allowedTools": {"Bash"}, "--permission-mode": {"default"}}}
	g.SessionMode = q.DeliverySessionPermission{Mode: "default", Turn: "DS3", At: evidenceTime(82)}
	if index == 4 {
		g.SessionMode = q.DeliverySessionPermission{Mode: "default", Turn: "DS5", At: evidenceTime(112)}
	}
	for _, path := range []string{"/unit/home/.claude/settings.json", "/unit/home/.claude/remote-settings.json", "/etc/claude-code/managed-settings.json", "/unit/switch/.claude/settings.json", "/unit/switch/.claude/settings.local.json", "/unit/.claude/settings.json", "/unit/.claude/settings.local.json", "/.claude/settings.json", "/.claude/settings.local.json", "/etc/claude-code/managed-settings.d/unit.json"} {
		g.Sources = append(g.Sources, q.DeliveryPermissionSource{Path: path, State: "absent"})
	}
	g.Sources[0].State, g.Sources[0].Permissions = "present", json.RawMessage(`{"deny":["Read(//unrelated)"]}`)
	g.Sources[9].State, g.Sources[9].Permissions = "present", json.RawMessage(`{}`)
	u.observation(label, "delivery-switch-local", at, g)
	u.c.Observations[len(u.c.Observations)-1].Instance = g.Owner.InstanceID
}

func (u *deliveryUnit) toolRows(index int, rows ...runner.Row) {
	oe := &u.c.Owners[index]
	b := u.f.Read(oe.TranscriptRef)
	for _, row := range rows {
		row["sessionId"] = oe.Owner.SessionID
		data, err := json.Marshal(row)
		if err != nil {
			u.t.Fatal(err)
		}
		b = append(b, append(data, '\n')...)
	}
	var err error
	oe.Transcript, err = signals.ParseTranscript(b, oe.Owner.SessionID)
	if err != nil {
		u.t.Fatal(err)
	}
	u.f.PutBytes(oe.TranscriptRef, b)
}

func (u *deliveryUnit) refusedRead(path string) {
	o := u.c.Owners[3].Owner
	u.toolRows(3,
		runner.Row{"type": "assistant", "timestamp": evidenceTime(112), "message": runner.Row{"role": "assistant", "content": []runner.Row{{"type": "tool_use", "id": "baseline-read", "name": "Read", "input": runner.Row{"file_path": path}}}}},
		runner.Row{"type": "user", "timestamp": evidenceTime(117), "message": runner.Row{"role": "user", "content": []runner.Row{{"type": "tool_result", "tool_use_id": "baseline-read", "is_error": true, "content": "Permission denied"}}}})
	for _, h := range []struct {
		event string
		at    int64
	}{{"PreToolUse", 112}, {"PermissionRequest", 113}, {"PostToolUseFailure", 117}} {
		payload := runner.Row{"tool_name": "Read", "tool_input": map[string]any{"file_path": path}}
		if h.event != "PermissionRequest" {
			payload["tool_use_id"] = "baseline-read"
		}
		u.c.Hooks = append(u.c.Hooks, unitHook(u.t, u.f, o, h.event, evidenceTime(h.at), payload))
	}
	input, _ := json.Marshal(runner.Row{"file_path": path})
	pr := runner.Row{"request_id": int64(7), "request_token": "unit-memory-request", "tool_name": "Read", "tool_input": string(input), "requested_at": evidenceTime(113).Truncate(time.Second), "decision": nil, "decision_reason": nil, "hook_alive": true, "tool_use_id": nil, "delivery": "not_confirmed", "pane_answer": "none"}
	u.command("DS-memory-permission", "get", 114, runner.Row{"instance_id": o.InstanceID, "state": "check_permission", "relay_mode": "on", "permission_requests": []runner.Row{pr}}, "--instance-id", o.InstanceID)
	u.command("DS-memory-deny", "decide", 116, runner.Row{"delivery": "delivered", "pane_answer": "none", "tool_use_id": nil}, "--instance-id", o.InstanceID, "--request-token", "unit-memory-request", "--decision", "deny")
	pr["decision"], pr["decision_reason"], pr["decided_at"], pr["delivery"] = "deny", "operator", evidenceTime(116).Truncate(time.Second), "delivered"
	u.command("DS-memory-denied", "get-permission", 118, pr, "--request-token", "unit-memory-request")
	u.command("DS-memory-refused", "get", 120, runner.Row{"instance_id": o.InstanceID, "state": "waiting", "permission_requests": []any{}}, "--instance-id", o.InstanceID)
}

func (u *deliveryUnit) mutateLocal(label string, change func(*q.DeliveryLocalGuard)) {
	for i := range u.c.Observations {
		ob := &u.c.Observations[i]
		if ob.Case != label || ob.Kind != "delivery-switch-local" {
			continue
		}
		var g q.DeliveryLocalGuard
		if err := json.Unmarshal([]byte(ob.Data), &g); err != nil {
			u.t.Fatal(err)
		}
		change(&g)
		b, err := json.Marshal(g)
		if err != nil {
			u.t.Fatal(err)
		}
		ob.Data = string(b)
		return
	}
	u.t.Fatal("missing local scan", label)
}

func (u *deliveryUnit) mutateInherited(change func(*q.DeliveryLocalGuard)) {
	// Keep the two scans equal so the before/after mismatch guard cannot mask
	// a missing validation of the policy or source inventory being tested.
	for _, label := range []string{"DS-memory-local-before", "DS-memory-local-after"} {
		u.mutateLocal(label, change)
	}
}

func (u *deliveryUnit) mutateTool(index int, kind string, change func(map[string]any)) {
	for i := range u.c.Owners[index].Transcript.Rows {
		row := &u.c.Owners[index].Transcript.Rows[i]
		if row.Timestamp.Before(u.c.Owners[index].Owner.Started) || row.Type != "assistant" && row.Type != "user" {
			continue
		}
		var blocks []map[string]any
		if json.Unmarshal(row.Message.Content, &blocks) != nil {
			continue
		}
		for _, block := range blocks {
			if block["type"] != kind {
				continue
			}
			change(block)
			row.Message.Content, _ = json.Marshal(blocks)
			return
		}
	}
	u.t.Fatal("missing tool row", index, kind)
}

func (u *deliveryUnit) baselineHook(event string) *q.HookFact {
	for i := range u.c.Hooks {
		h := &u.c.Hooks[i]
		if h.Receipt.Event == event && !h.Receipt.Received.Before(evidenceTime(110)) && h.Receipt.Received.Before(evidenceTime(126)) {
			return h
		}
	}
	u.t.Fatal("missing baseline hook", event)
	return nil
}

func (u *deliveryUnit) mutatePublic(name string, fn func(runner.Row)) {
	for i := range u.c.Observations {
		ob := &u.c.Observations[i]
		if ob.Case == name && ob.Kind == "delivery-switch-public" {
			var r runner.Row
			_ = json.Unmarshal([]byte(ob.Data), &r)
			fn(r)
			b, _ := json.Marshal(r)
			ob.Data = string(b)
			return
		}
	}
	u.t.Fatal("public observation missing", name)
}

// t2.xci.bi.61: replay both indexed public responses, not just their decoded
// copies, so a later learned owner path cannot invalidate a fresh read.
func TestDeliverySwitchCoverageAtReadTime(t *testing.T) {
	for _, tc := range []struct {
		name         string
		path         any
		status, want string
		evidence     string
	}{
		{"pre-turn", "", "never_written", "pass", ""},
		{"wrong-path", "/foreign/transcript", "never_written", "fail", "no-request"},
		{"no-first-request", "", "never_written", "not_completed", "no-request"},
		{"undated-user", "", "never_written", "not_completed", "undated"},
		{"empty-present", "", "present", "fail", ""},
		{"empty-rotated", "", "rotated", "fail", ""},
		{"empty-no-session", "", "no_session", "fail", ""},
		{"empty-no-status", "", "", "fail", ""},
		{"already-written", "", "never_written", "fail", "turn"},
		{"known-path-before-turn", "", "never_written", "fail", "path"},
		{"null-path", nil, "never_written", "fail", ""},
		{"non-string-path", 17, "never_written", "fail", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newDeliveryUnit(t)
			for index, label := range []string{"DS-typed", "DS-covered"} {
				for _, verb := range []string{"get", "get-many"} {
					u.mutatePublic(label+"-"+verb, func(row runner.Row) {
						if verb == "get-many" {
							row = row["spawns"].([]any)[0].(map[string]any)
						}
						row["jsonl_path"], row["transcript_status"] = tc.path, tc.status
					})
				}
				if tc.evidence == "path" {
					o := u.c.Owners[index].Owner
					u.command(label+"-known-path", "get", int64(index*20+1), runner.Row{"instance_id": o.InstanceID, "session_id": o.SessionID, "jsonl_path": o.Transcript}, "--instance-id", o.InstanceID)
				}
				if tc.evidence == "turn" {
					u.toolRows(index, runner.Row{"type": "user", "uuid": "earlier-turn", "timestamp": evidenceTime(int64(index*20 + 2)), "message": runner.Row{"role": "user", "content": "earlier conversation"}})
				}
				if tc.evidence == "undated" {
					u.toolRows(index, runner.Row{"type": "user", "uuid": "undated-turn", "message": runner.Row{"role": "user", "content": "synthetic undated conversation"}})
				}
				if tc.evidence == "no-request" {
					// TR1: retain valid physical rows, but remove the request
					// journal from both decoded and indexed evidence.
					oe := &u.c.Owners[index]
					var data []byte
					for _, line := range strings.Split(strings.TrimSpace(string(u.f.Read(oe.TranscriptRef))), "\n") {
						var row runner.Row
						if err := json.Unmarshal([]byte(line), &row); err != nil {
							t.Fatal(err)
						}
						if runner.Text(row, "type") != "api-request" {
							data = append(data, line...)
							data = append(data, '\n')
						}
					}
					var err error
					oe.Transcript, err = signals.ParseSessionTranscript(data, oe.Owner.SessionID)
					if err != nil {
						t.Fatal(err)
					}
					u.f.PutBytes(oe.TranscriptRef, data)
				}
			}
			// Keep the capture's indexed bytes identical to its observations.
			for _, ob := range u.c.Observations {
				if ob.Kind == "delivery-switch-public" {
					u.f.PutBytes(ob.Command, []byte(ob.Data))
				}
			}
			sealUnitCapture(t, u.f, u.c)
			replay, err := q.LoadCapture(u.f.Root)
			if err != nil {
				t.Fatal(err)
			}
			for _, mode := range []struct {
				name string
				c    q.Capture
			}{{"unit", u.c}, {"replay", replay}} {
				for _, check := range []func(q.Capture, q.DeliverySwitchContract) runner.Result{q.CheckTypedClaudeDelivery, q.CheckSwitchToTyped} {
					got := check(mode.c, u.contract)
					label := "DS-typed"
					if got.SignalID == "switch-to-typed" {
						label = "DS-covered"
					}
					coverage := namedResult(t, got.Observed.([]runner.Result), label)
					for _, row := range coverage.Observed.([]runner.Result) {
						if row.Status != tc.want {
							t.Errorf("%s %s: want %s got %s (%s)", mode.name, row.SignalID, tc.want, row.Status, row.Reason)
						}
						if tc.name == "wrong-path" && row.Reason != "public coverage row is not the owned conversation" {
							t.Errorf("%s %s: missing request hid the path contradiction: %s", mode.name, row.SignalID, row.Reason)
						}
					}
					if got.Status != tc.want {
						deliveryUnitFailures(t, got)
						t.Errorf("%s %s: want %s got %s", mode.name, got.SignalID, tc.want, got.Status)
					}
				}
			}
		})
	}
}

func TestDeliverySwitchJudgments(t *testing.T) {
	for _, tc := range []struct {
		name, check, want string
		change            func(*deliveryUnit)
	}{
		{"complete", "all", "pass", func(*deliveryUnit) {}},
		{"missing-request", "typed", "not_completed", func(u *deliveryUnit) { u.c.Owners[0].Transcript.Requests = nil }},
		{"duplicate-typed", "typed", "fail", func(u *deliveryUnit) {
			tr := &u.c.Owners[0].Transcript
			tr.Rows = append(tr.Rows, tr.Rows[len(tr.Rows)-1])
		}},
		{"missing-get-many", "typed", "not_completed", func(u *deliveryUnit) {
			for ref, c := range u.c.Commands {
				if c.Name == "DS-typed-get-many" {
					delete(u.c.Commands, ref)
				}
			}
		}},
		{"foreign-start-launch", "typed", "fail", func(u *deliveryUnit) { u.c.After.Charges[0].Launch = "foreign" }},
		{"foreign-session", "typed", "fail", func(u *deliveryUnit) {
			u.mutatePublic("DS-typed-get", func(r runner.Row) { r["session_id"] = "foreign" })
		}},
		{"typed-default", "typed", "fail", func(u *deliveryUnit) {
			u.mutatePublic("DS-typed-get-many", func(r runner.Row) { r["spawns"].([]any)[0].(map[string]any)["agent_defaults"] = runner.Row{} })
		}},
		{"gap-and-contradiction", "typed", "fail", func(u *deliveryUnit) {
			u.c.Owners[0].Transcript.Requests = nil
			u.mutatePublic("DS-typed-get", func(r runner.Row) { r["busy_send"] = "covered" })
		}},
		{"held-handed-over", "typed-switch", "fail", func(u *deliveryUnit) {
			u.mutatePublic("DS-held-after-pause", func(r runner.Row) { r["result"].(map[string]any)["session_id"] = "foreign" })
		}},
		{"held-unsafe-final", "typed-switch", "fail", func(u *deliveryUnit) {
			u.mutatePublic("DS-held-final", func(r runner.Row) { r["result"].(map[string]any)["resend_safe"] = false })
		}},
		{"missing-pause-proof", "busy-switch", "not_completed", func(u *deliveryUnit) {
			for i, o := range u.c.Observations {
				if o.Case == "DS4" && o.Kind == "delivery-switch-exit" {
					u.c.Observations = append(u.c.Observations[:i], u.c.Observations[i+1:]...)
					break
				}
			}
		}},
		{"lost-template-default", "busy-switch", "fail", func(u *deliveryUnit) {
			u.mutatePublic("DS-switched-busy-get", func(r runner.Row) { r["agent_defaults"] = runner.Row{"confirmed_delivery": false} })
		}},
		{"CR2-memory-missing", "memory", "not_completed", func(u *deliveryUnit) { u.removeMemory() }},
		{"CR2-missing-memory-foreign-callback-path", "memory", "fail", func(u *deliveryUnit) {
			u.removeMemory()
			u.c.Hooks[len(u.c.Hooks)-1].Payload["tool_input"] = map[string]any{"file_path": "/foreign/read-path"}
		}},
		{"CR2-independent-failure", "memory", "fail", func(u *deliveryUnit) {
			u.removeMemory()
			u.mutatePublic("DS-memory-covered-get", func(r runner.Row) { r["busy_send"] = "not_covered" })
		}},
		{"memory-wrong-callback", "memory", "fail", func(u *deliveryUnit) { u.c.Hooks[len(u.c.Hooks)-1].Payload["tool_use_id"] = "foreign" }},
		{"memory-wrong-path", "memory", "fail", func(u *deliveryUnit) {
			u.c.Hooks[len(u.c.Hooks)-1].Payload["tool_input"] = map[string]any{"file_path": "/other"}
		}},
		{"memory-wrong-tool", "memory", "fail", func(u *deliveryUnit) { u.c.Hooks[len(u.c.Hooks)-1].Payload["tool_name"] = "Bash" }},
		{"memory-permission", "memory", "fail", func(u *deliveryUnit) {
			h := u.c.Hooks[len(u.c.Hooks)-1]
			h.Receipt.Event = "PermissionRequest"
			u.c.Hooks = append(u.c.Hooks, h)
		}},
		{"memory-saved-args", "memory", "fail", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-covered-get", func(r runner.Row) { r["agent_args"] = []string{"--dangerously-skip-permissions"} })
		}},
		{"memory-supplied-nonce", "memory", "fail", func(u *deliveryUnit) {
			for i := range u.c.Manifest.Cases {
				if u.c.Manifest.Cases[i].ID == "DS6" {
					u.c.Manifest.Cases[i].Text += " independent-unit-nonce"
				}
			}
		}},
		{"memory-non-keyless", "memory", "fail", func(u *deliveryUnit) {
			o := u.c.Owners[3].Owner
			u.c.Hooks = append(u.c.Hooks, unitHook(u.t, u.f, o, "UserPromptSubmit", evidenceTime(125), runner.Row{"prompt_id": "unexpected-exit", "prompt": "/exit"}))
		}},
		{"memory-wrong-nonce", "memory", "fail", func(u *deliveryUnit) {
			for i := range u.c.Observations {
				ob := &u.c.Observations[i]
				if ob.Kind == "delivery-switch-memory" {
					var p q.DeliverySwitchMemory
					_ = json.Unmarshal([]byte(ob.Data), &p)
					p.Nonce = "wrong-nonce"
					b, _ := json.Marshal(p)
					ob.Data = string(b)
				}
			}
		}},
		{"memory-other-permissions", "memory", "fail", func(u *deliveryUnit) {
			for i := range u.c.Observations {
				ob := &u.c.Observations[i]
				if ob.Kind == "delivery-switch-memory" {
					var p q.DeliverySwitchMemory
					_ = json.Unmarshal([]byte(ob.Data), &p)
					p.After = json.RawMessage(`{"allow":["Read(//other)"]}`)
					b, _ := json.Marshal(p)
					ob.Data = string(b)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newDeliveryUnit(t)
			tc.change(u)
			checks := map[string]func(q.Capture, q.DeliverySwitchContract) runner.Result{"typed": q.CheckTypedClaudeDelivery, "typed-switch": q.CheckSwitchToTyped, "busy-switch": q.CheckSwitchToBusySend, "memory": q.CheckResumeAllowMemoryRead}
			for name, check := range checks {
				if tc.check != "all" && tc.check != name {
					continue
				}
				got := check(u.c, u.contract)
				if got.Status != tc.want {
					deliveryUnitFailures(t, got)
					t.Errorf("%s: want %s got %s", name, tc.want, got.Status)
				}
			}
		})
	}
}
func (u *deliveryUnit) mutateRequest(change func(map[string]any)) {
	u.mutatePublic("DS-memory-permission", func(row runner.Row) { change(row["permission_requests"].([]any)[0].(map[string]any)) })
}

func (u *deliveryUnit) repeatTools(index int, physical bool) {
	rows := append([]signals.TranscriptRow(nil), u.c.Owners[index].Transcript.Rows...)
	for _, row := range rows {
		if row.Timestamp.Before(u.c.Owners[index].Owner.Started) || row.Type != "assistant" && row.Type != "user" || !strings.Contains(string(row.Message.Content), `"tool_`) {
			continue
		}
		if !physical {
			row.Type = "system"
		}
		u.c.Owners[index].Transcript.Rows = append(u.c.Owners[index].Transcript.Rows, row)
	}
}

func (u *deliveryUnit) repeatResult(index int) {
	for _, row := range u.c.Owners[index].Transcript.Rows {
		if !row.Timestamp.Before(u.c.Owners[index].Owner.Started) && row.Type == "user" && strings.Contains(string(row.Message.Content), `"tool_result"`) {
			u.c.Owners[index].Transcript.Rows = append(u.c.Owners[index].Transcript.Rows, row)
			return
		}
	}
	u.t.Fatal("missing physical result", index)
}

func TestDeliverySwitchMemoryBaseline(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*deliveryUnit)
	}{
		{"nil-IDs-second-timestamps-null-before", "pass", func(*deliveryUnit) {}},
		{"journal-history", "pass", func(u *deliveryUnit) { u.repeatTools(3, false); u.repeatTools(4, false) }},
		{"matching-IDs", "pass", func(u *deliveryUnit) {
			u.baselineHook("PermissionRequest").Payload["tool_use_id"] = "baseline-read"
			u.mutateRequest(func(r map[string]any) { r["tool_use_id"] = "baseline-read" })
		}},
		{"missing-baseline", "not_completed", func(u *deliveryUnit) { u.removeObservation("DS5", "delivery-switch-memory") }},
		{"missing-local", "not_completed", func(u *deliveryUnit) { u.removeObservation("DS-memory-local-before", "delivery-switch-local") }},
		{"duplicate-local", "not_completed", func(u *deliveryUnit) {
			for _, o := range u.c.Observations {
				if o.Kind == "delivery-switch-local" {
					u.c.Observations = append(u.c.Observations, o)
					break
				}
			}
		}},
		{"missing-source", "not_completed", func(u *deliveryUnit) { u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Sources = g.Sources[1:] }) }},
		{"duplicate-source", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Sources = append(g.Sources, g.Sources[0]) })
		}},
		{"unreadable-source", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Sources[0].State = "unreadable" })
		}},
		{"malformed-projection", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Sources[0].Permissions = json.RawMessage(`[]`) })
		}},
		{"managed-unreadable", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.ManagedState = "unreadable" })
		}},
		{"managed-inventory-gap", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.ManagedFiles = append(g.ManagedFiles, "missing.json") })
		}},
		{"wrong-HOME", "not_completed", func(u *deliveryUnit) { u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Home = "/other" }) }},
		{"wrong-Launch", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Owner.LaunchToken = "foreign" })
		}},
		{"late-scan", "not_completed", func(u *deliveryUnit) {
			for i := range u.c.Observations {
				if u.c.Observations[i].Case == "DS-memory-local-before" {
					u.c.Observations[i].Ended = evidenceTime(111)
				}
			}
		}},
		{"changed-inherited", "not_completed", func(u *deliveryUnit) {
			u.mutateLocal("DS-memory-local-after", func(g *q.DeliveryLocalGuard) {
				g.Sources[0].Permissions = json.RawMessage(`{"deny":["Read(//changed)"]}`)
			})
		}},
		{"native-unknown", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Native["--project-config-root"] = []string{"unsupported"} })
		}},
		{"native-Read", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Native["--allowedTools"] = []string{"Read"} })
		}},
		{"native-mode", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Native["--permission-mode"] = []string{"acceptEdits"} })
		}},
		{"native-mode-missing", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { delete(g.Native, "--permission-mode") })
		}},
		{"native-mode-repeated", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Native["--permission-mode"] = []string{"default", "default"} })
		}},
		{"native-directory", "not_completed", func(u *deliveryUnit) {
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Native["--add-dir"] = []string{"/unit/evidence"} })
		}},
		{"missing-recorder-event", "not_completed", func(u *deliveryUnit) {
			u.c.Manifest.RecordingHook.Events = slices.DeleteFunc(u.c.Manifest.RecordingHook.Events, func(s string) bool { return s == "PostToolUse" })
		}},
		{"request-tool", "not_completed", func(u *deliveryUnit) { u.mutateRequest(func(r map[string]any) { r["tool_name"] = "Bash" }) }},
		{"request-path", "not_completed", func(u *deliveryUnit) {
			u.mutateRequest(func(r map[string]any) { r["tool_input"] = `{"file_path":"/foreign"}` })
		}},
		{"request-ID", "not_completed", func(u *deliveryUnit) { u.mutateRequest(func(r map[string]any) { r["tool_use_id"] = "foreign" }) }},
		{"callback-ID", "not_completed", func(u *deliveryUnit) { u.baselineHook("PermissionRequest").Payload["tool_use_id"] = "foreign" }},
		{"callback-path", "not_completed", func(u *deliveryUnit) {
			u.baselineHook("PermissionRequest").Payload["tool_input"] = map[string]any{"file_path": "/foreign"}
		}},
		{"stale-request", "not_completed", func(u *deliveryUnit) {
			u.mutateRequest(func(r map[string]any) { r["requested_at"] = evidenceTime(-1000) })
		}},
		{"dead-relay", "not_completed", func(u *deliveryUnit) { u.mutateRequest(func(r map[string]any) { r["hook_alive"] = false }) }},
		{"relay-off", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-permission", func(r runner.Row) { r["relay_mode"] = "off" })
		}},
		{"wrong-public-owner", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-permission", func(r runner.Row) { r["instance_id"] = "foreign" })
		}},
		{"public-not-prompting", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-permission", func(r runner.Row) { r["state"] = "waiting" })
		}},
		{"multiple-open-requests", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-permission", func(r runner.Row) { p := r["permission_requests"].([]any); r["permission_requests"] = append(p, p[0]) })
		}},
		{"request-already-decided", "not_completed", func(u *deliveryUnit) { u.mutateRequest(func(r map[string]any) { r["decision"] = "deny" }) }},
		{"callback-other-Launch", "not_completed", func(u *deliveryUnit) { u.baselineHook("PermissionRequest").Receipt.Received = evidenceTime(99) }},
		{"missing-prompt", "not_completed", func(u *deliveryUnit) { u.baselineHook("PermissionRequest").Receipt.Event = "Stop" }},
		{"missing-terminal-error", "not_completed", func(u *deliveryUnit) { u.mutateTool(3, "tool_result", func(r map[string]any) { r["type"] = "text" }) }},
		{"successful-result", "not_completed", func(u *deliveryUnit) {
			u.mutateTool(3, "tool_result", func(r map[string]any) { r["is_error"] = false })
		}},
		{"nonce-exposure", "not_completed", func(u *deliveryUnit) {
			u.mutateTool(3, "tool_result", func(r map[string]any) { r["content"] = "independent-unit-nonce" })
		}},
		{"successful-PostToolUse", "not_completed", func(u *deliveryUnit) { u.baselineHook("PostToolUseFailure").Receipt.Event = "PostToolUse" }},
		{"physical-read-retry", "not_completed", func(u *deliveryUnit) { u.repeatTools(3, true) }},
		{"physical-result-repeat", "not_completed", func(u *deliveryUnit) { u.repeatResult(3) }},
		{"another-tool", "not_completed", func(u *deliveryUnit) { u.mutateTool(3, "tool_use", func(r map[string]any) { r["name"] = "Bash" }) }},
		{"request-after-denial", "not_completed", func(u *deliveryUnit) {
			h := *u.baselineHook("PermissionRequest")
			h.Receipt.Received = evidenceTime(119)
			u.c.Hooks = append(u.c.Hooks, h)
		}},
		{"deny-unconfirmed", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-deny", func(r runner.Row) { r["delivery"] = "not_confirmed" })
		}},
		{"deny-failed", "not_completed", func(u *deliveryUnit) {
			for k, c := range u.c.Commands {
				if c.Name == "DS-memory-deny" {
					c.ExitCode = 1
					u.c.Commands[k] = c
				}
			}
		}},
		{"settled-other-token", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-denied", func(r runner.Row) { r["request_token"] = "other" })
		}},
		{"settled-other-request", "not_completed", func(u *deliveryUnit) { u.mutatePublic("DS-memory-denied", func(r runner.Row) { r["request_id"] = 8 }) }},
		{"settled-other-input", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-denied", func(r runner.Row) { r["tool_input"] = `{"file_path":"/foreign"}` })
		}},
		{"settled-other-time", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-denied", func(r runner.Row) { r["requested_at"] = evidenceTime(-1000) })
		}},
		{"settled-non-operator", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-denied", func(r runner.Row) { r["decision_reason"] = "timeout" })
		}},
		{"settled-stale-decision", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-denied", func(r runner.Row) { r["decided_at"] = evidenceTime(-1000) })
		}},
		{"settled-allow", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-denied", func(r runner.Row) { r["decision"] = "allow" })
		}},
		{"persistent-answer", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS-memory-denied", func(r runner.Row) { r["pane_answer"] = "outside" })
		}},
		{"extra-send", "not_completed", func(u *deliveryUnit) { u.command("unit-extra", "send-keys", 122, runner.Row{}, "--text", "retry") }},
		{"extra-deny", "not_completed", func(u *deliveryUnit) { u.command("unit-extra", "decide", 122, runner.Row{}, "--decision", "deny") }},
		{"pane-answer", "not_completed", func(u *deliveryUnit) { u.command("unit-extra", "record-pane-answer", 122, runner.Row{}) }},
		{"DS6-physical-call-repeat", "fail", func(u *deliveryUnit) { u.repeatTools(4, true) }},
		{"DS6-physical-result-repeat", "fail", func(u *deliveryUnit) { u.repeatResult(4) }},
		{"missing-baseline-independent-failure", "fail", func(u *deliveryUnit) {
			u.removeObservation("DS5", "delivery-switch-memory")
			u.mutatePublic("DS-memory-covered-get", func(r runner.Row) { r["busy_send"] = "not_covered" })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newDeliveryUnit(t)
			tc.change(u)
			got := q.CheckResumeAllowMemoryRead(u.c, u.contract)
			if got.Status != tc.want {
				deliveryUnitFailures(t, got)
				t.Fatalf("want %s got %s", tc.want, got.Status)
			}
		})
	}
	for _, permission := range []string{`{"allow":["Read"]}`, `{"allow":["Read(//scoped/**)"]}`, `{"allow":["*"]}`, `{"defaultMode":"bypassPermissions"}`, `{"additionalDirectories":["/unit/evidence"]}`} {
		t.Run(permission, func(t *testing.T) {
			u := newDeliveryUnit(t)
			u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Sources[0].Permissions = json.RawMessage(permission) })
			got := q.CheckResumeAllowMemoryRead(u.c, u.contract)
			if got.Status != "not_completed" {
				deliveryUnitFailures(t, got)
				t.Fatalf("preauthorization accepted: %s", got.Status)
			}
		})
	}
}

func TestDeliverySwitchSealedAdapter(t *testing.T) {
	for _, kind := range []string{"indexed", "public-copy", "memory-missing", "memory-wrong", "baseline-missing", "local-missing", "inherited-Read", "mode-mismatch", "turn-mismatch", "time-mismatch"} {
		t.Run(kind, func(t *testing.T) {
			u := newDeliveryUnit(t)
			ref := "work-memory-" + u.c.Manifest.RunID + "/memory.txt"
			switch kind {
			case "baseline-missing":
				u.removeObservation("DS5", "delivery-switch-memory")
			case "local-missing":
				u.removeObservation("DS-memory-local-before", "delivery-switch-local")
			case "mode-mismatch":
				// A plausible default projection cannot override retained auto
				// evidence from a newer parent turn before the scan.
				u.toolRows(3, runner.Row{"type": "user", "uuid": "mode-change", "timestamp": evidenceTime(105), "permissionMode": "auto", "message": runner.Row{"role": "user", "content": "synthetic changed mode"}})
			case "turn-mismatch", "time-mismatch":
				u.mutateLocal("DS-memory-local-before", func(g *q.DeliveryLocalGuard) {
					switch kind {
					case "turn-mismatch":
						g.SessionMode.Turn = "foreign"
					case "time-mismatch":
						g.SessionMode.At = g.SessionMode.At.Add(time.Millisecond)
					}
				})
			case "inherited-Read":
				u.mutateInherited(func(g *q.DeliveryLocalGuard) { g.Sources[0].Permissions = json.RawMessage(`{"allow":["Read"]}`) })
			case "public-copy":
				u.mutatePublic("DS-typed-get", func(r runner.Row) { r["extra"] = "copied-only" })
			case "memory-wrong":
				u.f.PutBytes(ref, []byte("wrong nonce\n"))
			case "memory-missing":
				if err := os.Remove(u.f.Path(ref)); err != nil {
					t.Fatal(err)
				}
				delete(u.f.Manifest.Artifacts, ref)
			}
			sealUnitCapture(t, u.f, u.c)
			if _, err := q.LoadCapture(u.f.Root); err != nil {
				t.Fatal("sealed adapter load:", err)
			}
			v := q.AnalyzePhase(u.f.Root)
			id, want := "delivery-switch-contract", "pass"
			switch kind {
			case "public-copy":
				id, want = "public-evidence/DS-typed-get", "fail"
			case "memory-missing":
				id, want = "memory-file/DS6", "not_completed"
			case "memory-wrong":
				id, want = "memory-file/DS6", "fail"
			case "baseline-missing", "local-missing", "inherited-Read", "mode-mismatch", "turn-mismatch", "time-mismatch":
				id, want = "resume-allow-memory-read", "not_completed"
			}
			if got := namedResult(t, v.Results, id); got.Status != want {
				t.Fatalf("file adapter %s: %+v", kind, got)
			}
			// The serialized capture must retain the complete in-memory fixture's
			// four successful judgments, independently of the synthetic nonpass.
			for _, id := range []string{"typed-claude-delivery", "switch-to-typed", "switch-to-busy-send", "resume-allow-memory-read"} {
				want := "pass"
				if id == "resume-allow-memory-read" && slices.Contains([]string{"baseline-missing", "local-missing", "inherited-Read", "mode-mismatch", "turn-mismatch", "time-mismatch"}, kind) {
					want = "not_completed"
				}
				if got := namedResult(t, v.Results, id); got.Status != want {
					deliveryUnitFailures(t, got)
					t.Errorf("sealed delivery judgment %s: want %s got %s", id, want, got.Status)
				}
			}
			// This synthetic adapter supplies no matching aggregate start counter.
			// That known shared limitation must not mask a missing delivery check.
			if got := namedResult(t, v.Results, "accounting"); got.Status != "fail" || got.Reason != "raw physical parent starts and observed counter differ" {
				t.Errorf("synthetic accounting limitation changed: %+v", got)
			}
			if v.Status == "pass" {
				t.Fatal("synthetic artifact qualified live phase")
			}
		})
	}
}

func (u *deliveryUnit) removeMemory() {
	u.removeObservation("DS6", "delivery-switch-memory")
}

func (u *deliveryUnit) removeObservation(id, kind string) {
	for i, ob := range u.c.Observations {
		if ob.Case == id && ob.Kind == kind {
			u.c.Observations = append(u.c.Observations[:i], u.c.Observations[i+1:]...)
			return
		}
	}
	u.t.Fatal("missing memory fixture")
}

func deliveryUnitFailures(t *testing.T, r runner.Result) {
	if children, ok := r.Observed.([]runner.Result); ok {
		for _, child := range children {
			deliveryUnitFailures(t, child)
		}
		return
	}
	if r.Status != "pass" {
		t.Logf("%s: %s: %s", r.SignalID, r.Status, r.Reason)
	}
}
