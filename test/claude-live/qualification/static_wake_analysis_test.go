package qualification_test

import (
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api"
	q "github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
)

// b.uc7: narrow synthetic analysis over the shared physical-output adapter;
// these mutations establish no live qualification or full-phase verdict.
func TestClaudeStaticWakeQualificationEvidence(t *testing.T) {
	for _, id := range []string{"SW1", "SW2"} {
		faults := []string{"none", "missing-file-event", "wrong-file-event", "foreign-session", "rescue-event", "wrong-whole-input", "unindexed-receipt", "forced-handover", "force-id-only", "force-record-only"}
		if id == "SW1" {
			faults = append(faults, "receipt-start-disagreement", "receipt-end-disagreement", "wrong-receipt-reference")
		} else {
			faults = append(faults, "missing-send-command", "wrong-send-command", "wrong-send-instance", "wrong-send-text", "forced-send-command", "failed-send-command", "command-start-disagreement", "command-end-disagreement", "missing-delay", "out-of-window-delay")
		}
		t.Run(id, func(t *testing.T) {
			for _, fault := range faults {
				t.Run(fault, func(t *testing.T) {
					text := "STATIC-WAKE-" + id + ": Acknowledge in at most five words. Use no tools."
					plan := q.GroupPlan{Mode: "wait_turn", Cases: []string{id, "unused"}, Texts: []string{text, "synthetic unused second input"}, Parts: []store.BusySendPromptPart{{First: 0, Count: 1}, {First: 1, Count: 1}}}
					f, c := unitPhysicalCapture(t, "groups", "wait_turn", true, plan)
					o := &c.Owners[len(c.Owners)-1]
					o.Snapshot.Tables["launches"][0]["wake_path"] = "/synthetic/wake"
					owner := o.Owner
					x := &c.Manifest.Cases[0]
					x.Ready, x.RequestID = true, id
					rec := q.StaticWakeReceipt{Case: id, Instance: owner.InstanceID, Session: owner.SessionID, PID: 123, ProcessStart: "synthetic-hook", Started: evidenceTime(0), SendStarted: evidenceTime(1), SendEnded: evidenceTime(2), Written: evidenceTime(3), DeliveryClass: "held"}
					ref := "raw/static-wake/" + id + ".json"
					if id == "SW1" {
						x.Command = ref
						switch fault {
						case "receipt-start-disagreement":
							x.Started = x.Started.Add(time.Millisecond)
						case "receipt-end-disagreement":
							x.Ended = x.Ended.Add(time.Millisecond)
						case "wrong-receipt-reference":
							x.Command = "raw/another-receipt.json"
						}
					} else {
						// Keep physical intake at 14 ms, after the send at 1 ms;
						// the marker-only hook exited 101 ms before that send.
						o.Owner.Started = evidenceTime(-400)
						rec.Started, rec.Written = evidenceTime(-350), evidenceTime(-101)
						rec.SendStarted, rec.SendEnded, rec.DeliveryClass = time.Time{}, time.Time{}, ""
						response := api.SendKeysResult{Delivery: &api.DeliveryResult{Class: "held", InstanceID: x.InstanceID, CallerUUID: c.Manifest.RunID, RequestID: id}}
						commandRef := putCommand(f, &c, id, response)
						x.Command = commandRef
						cmd := c.Commands[commandRef]
						cmd.Argv = []string{"ad", "send-keys", "--instance-id", x.InstanceID, "--text", x.Text, "--send-mode", "wait_turn", "--confirmed-delivery=true", "--caller-uuid", c.Manifest.RunID, "--delivery-request-id", id}
						cmd.Started, cmd.Ended = x.Started, x.Ended
						delay := q.StaticWakeDelay{HookExitObserved: evidenceTime(-100), Target: evidenceTime(0), SendStarted: cmd.Started}
						switch fault {
						case "wrong-send-command":
							cmd.Argv[1] = "get"
						case "wrong-send-instance":
							cmd.Argv[3] = "foreign-instance"
						case "wrong-send-text":
							cmd.Argv[5] = "foreign text"
						case "forced-send-command":
							cmd.Argv = append(cmd.Argv, "--force")
						case "failed-send-command":
							cmd.ExitCode = 1
						case "command-start-disagreement":
							cmd.Started = cmd.Started.Add(time.Millisecond)
						case "command-end-disagreement":
							cmd.Ended = cmd.Ended.Add(time.Millisecond)
						case "out-of-window-delay":
							delay.HookExitObserved = cmd.Started.Add(-201 * time.Millisecond)
							delay.Target = delay.HookExitObserved.Add(100 * time.Millisecond)
							rec.Written = delay.HookExitObserved.Add(-time.Millisecond)
						}
						c.Commands[commandRef] = cmd
						if fault == "missing-send-command" {
							delete(c.Commands, commandRef)
						}
						if fault != "missing-delay" {
							f.Put("raw/static-wake/SW2-delay.json", delay)
						}
					}
					switch fault {
					case "foreign-session":
						rec.Session = "foreign"
					case "forced-handover":
						o.Snapshot.Tables["handovers"][0]["boundary"] = "force"
						fallthrough
					case "force-id-only":
						o.Snapshot.Tables["handovers"][0]["force_id"] = "unit-force"
					case "force-record-only":
						o.Snapshot.Tables["forces"] = []runner.Row{{"force_id": "unit-force", "handover_id": "unit-h", "instance_id": owner.InstanceID, "launch_id": owner.LaunchID, "outcome": "handed_over"}}
					}
					if fault == "forced-handover" {
						o.Snapshot.Tables["forces"] = []runner.Row{{"force_id": "unit-force", "handover_id": "unit-h", "instance_id": owner.InstanceID, "launch_id": owner.LaunchID, "outcome": "handed_over"}}
					}
					f.Put(ref, rec)
					if fault != "missing-file-event" {
						path := "/synthetic/wake"
						if fault == "wrong-file-event" {
							path = "/synthetic/unrelated"
						}
						c.Hooks = append(c.Hooks, unitHook(t, f, owner, "FileChanged", evidenceTime(9), runner.Row{"file_path": path}))
					}
					if fault == "rescue-event" {
						c.Hooks = append(c.Hooks, unitHook(t, f, owner, "Stop", evidenceTime(10), nil))
					}
					if fault == "wrong-whole-input" {
						body, _ := unitJournal(t, owner.SessionID, "synthetic-wrong-input", "user", signals.NativeWake("changed whole input"), evidenceTime(14))
						transcript, err := signals.ParseTranscript(body, owner.SessionID)
						if err != nil {
							t.Fatal(err)
						}
						o.Transcript = transcript
					}
					if fault == "unindexed-receipt" {
						delete(c.Manifest.Artifacts, ref)
					}
					signal := map[string]string{"SW1": "static-session-start", "SW2": "static-send-100ms"}[id]
					got := namedResult(t, q.CheckStaticWake(c), signal)
					if fault == "none" && got.Status != "pass" {
						t.Fatalf("valid physical unit: %+v", got)
					}
					if fault != "none" && got.Status == "pass" {
						t.Fatalf("accepted %s: %+v", fault, got)
					}
				})
			}
		})
	}
}
