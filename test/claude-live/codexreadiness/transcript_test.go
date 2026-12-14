package codexreadiness

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func TestCodexReadinessTranscriptControls(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func([]map[string]any) []map[string]any
	}{
		{"deduplicated-projections", "", func(rows []map[string]any) []map[string]any {
			return rows
		}},
		{"duplicate", "first input was duplicated, split, truncated or joined", func(rows []map[string]any) []map[string]any {
			return append(rows, rows[1], rows[2])
		}},
		{"truncated", "first input was duplicated, split, truncated or joined", func(rows []map[string]any) []map[string]any {
			rows[1]["payload"].(map[string]any)["message"] = "Remember"
			return append(rows[:2], rows[3:]...)
		}},
		{"split", "first input was duplicated, split, truncated or joined", func(rows []map[string]any) []map[string]any {
			text := rows[1]["payload"].(map[string]any)["message"].(string)
			rows[1]["payload"].(map[string]any)["message"] = text[:len(text)/2]
			rows[2] = map[string]any{"type": "event_msg", "payload": map[string]any{"type": "user_message", "message": text[len(text)/2:]}}
			return rows
		}},
		{"joined", "first input was duplicated, split, truncated or joined", func(rows []map[string]any) []map[string]any {
			payload := rows[1]["payload"].(map[string]any)
			payload["message"] = payload["message"].(string) + " extra input"
			return append(rows[:2], rows[3:]...)
		}},
		{"projection-mismatch", "rollout user representations differ", func(rows []map[string]any) []map[string]any {
			rows[1]["payload"].(map[string]any)["message"] = "other text"
			return rows
		}},
		{"session", "rollout session/version/cwd mismatch", func(rows []map[string]any) []map[string]any {
			rows[0]["payload"].(map[string]any)["id"] = "another-session"
			return rows
		}},
		{"version", "rollout session/version/cwd mismatch", func(rows []map[string]any) []map[string]any {
			rows[0]["payload"].(map[string]any)["cli_version"] = "0.159.2"
			return rows
		}},
		{"completion-before-input", "turn completion precedes its First Input", func(rows []map[string]any) []map[string]any {
			return []map[string]any{rows[0], rows[3], rows[1], rows[2]}
		}},
		{"echo-only", "required evidence unavailable", func(rows []map[string]any) []map[string]any {
			rows[1]["payload"].(map[string]any)["type"] = "agent_message"
			rows[2]["payload"].(map[string]any)["role"] = "assistant"
			return rows
		}},
		{"additive-fields", "", func(rows []map[string]any) []map[string]any {
			for _, row := range rows {
				row["unrelated_future_field"] = "ignored"
			}
			return rows
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := specimenFor(t, "fresh-ordinary")
			c := &f.b.Cases[0]
			f.rollout(&c.After, func(raw []byte) []byte {
				var rows []map[string]any
				for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte{'\n'}) {
					var row map[string]any
					if err := json.Unmarshal(line, &row); err != nil {
						t.Fatal(err)
					}
					rows = append(rows, row)
				}
				// This capture has native response_item input. Add its equivalent
				// event projection only in this adapter control, never in testdata.
				var header, input, completion map[string]any
				for _, row := range rows {
					payload := row["payload"].(map[string]any)
					if row["type"] == "session_meta" {
						header = row
					} else if row["type"] == "response_item" && payload["role"] == "user" {
						input = row
					} else if row["type"] == "event_msg" && payload["type"] == "task_complete" {
						completion = row
					}
				}
				if header == nil || input == nil || completion == nil {
					t.Fatal("capture lacks the controlled native input/completion")
				}
				event := map[string]any{"type": "event_msg", "timestamp": input["timestamp"], "payload": map[string]any{"type": "user_message", "message": c.Prompt}}
				rows = []map[string]any{header, event, input, completion}
				var out []byte
				for _, row := range tc.change(rows) {
					b, err := json.Marshal(row)
					if err != nil {
						t.Fatal(err)
					}
					out = append(out, append(b, '\n')...)
				}
				return out
			})
			// This table mutates the logical transcript, so keep its ended copy
			// coherent. Ended-only contradictions have their own table below.
			f.rollout(&c.Ended, func([]byte) []byte { return f.Read(c.After.RolloutRef) })
			f.b.Cases = f.b.Cases[:1]
			f.save()
			if _, err := Load(f.Root); err != nil {
				t.Fatal(err)
			}
			status := "fail"
			if tc.reason == "" {
				status = "pass"
			} else if tc.name == "echo-only" {
				status = "not_completed"
			}
			r := Analyze([]string{f.Root}, false)
			row := result(t, r, "fresh-ordinary/item2", status)
			if !strings.Contains(row.Reason, tc.reason) || !reflect.DeepEqual(row.Evidence, []string{c.After.RolloutRef, c.After.TrailRef}) {
				t.Fatalf("unattributed semantic result: %+v", row)
			}
			if r.Coverage["fresh"].Ordinary != (status == "pass") {
				t.Fatal("transcript verdict did not control ordinary coverage")
			}
		})
	}
}

func TestCodexReadinessEndedFixtureBoundary(t *testing.T) {
	// b.e37 CR-3 (and CR-2q-1): activity after After must fail its original
	// case before Ended can be adopted as a later conversation's baseline.
	for _, phase := range []string{"fresh-ordinary", "waiting-path", "startup-prompt", "paused-goal", "completed-goal"} {
		for _, mode := range []string{"valid", "automatic-turn", "second-user", "changed-prefix"} {
			t.Run(phase+"/"+mode, func(t *testing.T) {
				var f *specimen
				suffix := "fixture"
				if phase == "fresh-ordinary" || phase == "waiting-path" {
					f, suffix = specimenFor(t, phase), "item2"
					if phase == "waiting-path" {
						suffix = "item3"
					}
				} else if phase == "startup-prompt" {
					f, suffix = startupSpecimen(t, phase), "startup"
				} else {
					f = goalSpecimen(t, phase)
				}
				c := &f.b.Cases[0]
				counts, err := json.Marshal(f.b.Counts)
				if err != nil {
					t.Fatal(err)
				}
				after := append([]byte(nil), f.Read(c.After.RolloutRef)...)
				reason := ""
				switch mode {
				case "automatic-turn":
					f.rollout(&c.Ended, func(raw []byte) []byte {
						return append(raw, []byte("{\"type\":\"event_msg\",\"payload\":{\"type\":\"task_started\"}}\n{\"type\":\"event_msg\",\"payload\":{\"type\":\"task_complete\"}}\n")...)
					})
					reason = "unexpected additional model turn in a one-prompt fixture"
				case "second-user":
					ended := Case{After: c.Ended}
					duplicateInput(f, &ended)
					c.Ended = ended.After
					reason = "first input was duplicated, split, truncated or joined"
				case "changed-prefix":
					f.rollout(&c.Ended, func(raw []byte) []byte {
						// Only JSON whitespace changes; the parsed prompt, turn,
						// session and metadata remain valid and unchanged.
						return bytes.Replace(raw, []byte(`"type":`), []byte(`"type" :`), 1)
					})
					reason = "ended fixture rollout no longer preserves its completed-input prefix"
				}
				// Keep all duplicated byte-boundary projections coherent. Later
				// semantic joins cannot hide this fixture's named ended failure.
				for n := range f.b.Cases {
					other := &f.b.Cases[n]
					for _, cap := range []*Capture{other.Before, other.Baseline, &other.After, &other.Ended} {
						if cap != nil && cap.RolloutRef == c.Ended.RolloutRef {
							cap.RolloutBytes = c.Ended.RolloutBytes
						}
					}
				}
				if g := f.b.Goal; g != nil {
					g.RPC.Before = c.Ended
					if g.RPC.After.RolloutRef == c.Ended.RolloutRef {
						g.RPC.After.RolloutBytes = c.Ended.RolloutBytes
					}
				}
				f.modeledObservations(t)
				l := f.loaded(t)
				if err := checkWholeInput(l, l.Bundle.Cases[0]); err != nil || !bytes.Equal(after, f.Read(c.After.RolloutRef)) {
					t.Fatalf("ended-only control changed the already completed input: %v", err)
				}
				status := "pass"
				if mode != "valid" {
					status = "fail"
				}
				signal := phase + "/" + suffix
				if phase == "waiting-path" {
					signal = caseSignal(phase, c.ID, suffix)
				}
				row := result(t, Analyze([]string{f.Root}, false), signal, status)
				if !strings.Contains(row.Reason, reason) {
					t.Fatalf("wrong ended-boundary diagnosis: %+v", row)
				}
				got, err := json.Marshal(l.Bundle.Counts)
				if err != nil || !bytes.Equal(got, counts) {
					t.Fatal("rollout safety judgment changed charge history")
				}
			})
		}
	}
}

func TestCodexReadinessFixtureIdentityAvailability(t *testing.T) {
	// CR-2q-3 Repair 3: a missing observation is not a bound row that lost
	// its saved conversation. Exercise both sides through the real analyzer.
	for _, phase := range []string{"startup-prompt", "paused-goal", "completed-goal"} {
		for _, mode := range []string{"zero", "identity-missing", "descriptor-missing", "descriptor-unreadable", "session-cleared", "transcript-cleared", "both-cleared", "wrong-saved"} {
			t.Run(phase+"/"+mode, func(t *testing.T) {
				var f *specimen
				if phase == "startup-prompt" {
					f = startupSpecimen(t, phase)
				} else {
					f = goalSpecimen(t, phase)
				}
				f.loaded(t)
				f.b.Cases = f.b.Cases[:1]
				c := &f.b.Cases[0]
				counts, err := json.Marshal(f.b.Counts)
				if err != nil {
					t.Fatal(err)
				}
				after := append([]byte(nil), f.Read(c.After.RolloutRef)...)
				// The failed collection stops before location lookup, helper or
				// resume; none of those old controlled receipts is an issued call.
				f.keepCommands(t, func(command runner.Command) bool { return !command.Started.After(c.Pause.Ended) })
				var owners []runner.Owned
				for _, owned := range f.m.Owned {
					if owned.Native || owned.LaunchToken == c.After.Identity.Launch {
						owners = append(owners, owned)
					}
				}
				f.m.Owned = owners
				if g := f.b.Goal; g != nil {
					f.b.Goal = &GoalEvidence{Status: g.Status, Fixture: c.ID, Thread: g.Thread, Home: g.Home, CWD: g.CWD}
				}
				bound := strings.HasSuffix(mode, "-cleared") || mode == "wrong-saved"
				switch mode {
				case "zero":
					c.Ended = Capture{}
				case "identity-missing":
					c.Ended = Capture{Errors: []string{"ended identity collection interrupted"}}
				case "descriptor-missing", "descriptor-unreadable":
					c.Ended.IdentityRef = "raw/unavailable-ended-identity.json"
					c.Ended.Errors = []string{"ended identity could not be collected"}
				case "session-cleared":
					c.Ended.Identity.Session = ""
				case "transcript-cleared":
					c.Ended.Identity.Transcript = ""
				case "both-cleared":
					c.Ended.Identity.Session, c.Ended.Identity.Transcript = "", ""
				case "wrong-saved":
					c.Ended.Identity.Session = "40000000-0000-4000-8000-000000000001"
					c.Ended.Identity.Transcript = "/controlled/another-conversation.jsonl"
				}
				if !bound {
					c.Exited, c.ExitedAt, f.b.Cleanup = false, time.Time{}, false
					owned := &f.m.Owned[f.owner(t, *c)]
					owned.Exited, owned.StoppedAt = false, time.Time{}
				}
				f.save()
				if mode == "descriptor-unreadable" {
					// Collection never produced an indexed identity artifact. A
					// directory makes its retained descriptor unreadable as a file
					// under every scheduler UID, without corrupting a sealed file.
					if err := os.Mkdir(filepath.Join(f.Root, c.Ended.IdentityRef), 0700); err != nil {
						t.Fatal(err)
					}
					if _, err := runner.Read(f.Root, c.Ended.IdentityRef); err == nil {
						t.Fatal("unavailable identity descriptor was readable")
					}
				}
				l, err := Load(f.Root)
				if !l.Attributable || err != nil && !isMissing(err) {
					t.Fatalf("fixture control broke attribution: %v", err)
				}
				if err := checkWholeInput(l, l.Bundle.Cases[0]); err != nil || !bytes.Equal(after, f.Read(c.After.RolloutRef)) {
					t.Fatalf("fixture control changed valid After evidence: %v", err)
				}
				status := "not_completed"
				reason := ""
				if bound {
					status = "fail"
					if err := checkCaptureBinding(l, l.Bundle.Cases[0].Ended); err != nil {
						t.Fatalf("saved-field loss deleted or unbound the observed row: %v", err)
					}
					reason = "ended fixture changed its Start/session/transcript"
				}
				whole := verdictResult("ended-boundary", "available bound ended conversation", nil, checkWholeInputThroughExit(l, l.Bundle.Cases[0]))
				result(t, Report{Verdict: runner.Verdict{Results: []runner.Result{whole}}}, whole.SignalID, status)
				r := Analyze([]string{f.Root}, false)
				if phase == "startup-prompt" {
					row := result(t, r, phase+"/startup", status)
					if !strings.Contains(row.Reason, reason) {
						t.Fatalf("startup conversation-loss diagnostic missing: %+v", row)
					}
				} else {
					if bound {
						reason = "goal fixture lost its completed conversation"
					}
					fixture := verdictResult("fixture-boundary", "bound completed fixture", nil, checkGoalFixture(l, l.Bundle.Cases[0], phase))
					result(t, Report{Verdict: runner.Verdict{Results: []runner.Result{fixture}}}, fixture.SignalID, status)
					dependent := "resume"
					if phase == "completed-goal" {
						dependent = "item4"
					}
					for _, suffix := range []string{"fixture", dependent} {
						row := result(t, r, phase+"/"+suffix, status)
						if !strings.Contains(row.Reason, reason) {
							t.Fatalf("fixture conversation-loss diagnostic missing: %+v", row)
						}
					}
				}
				if !bound {
					for _, row := range r.Verdict.Results {
						if strings.Contains(row.Reason, "lost its completed conversation") || strings.Contains(row.Reason, "ended fixture changed") || strings.Contains(row.Reason, "lost its saved session") {
							t.Fatalf("unavailable identity invented conversation loss: %+v", row)
						}
					}
				}
				got, err := json.Marshal(l.Bundle.Counts)
				if err != nil || !bytes.Equal(got, counts) {
					t.Fatal("fixture identity judgment changed the counted send ledger")
				}
				for _, command := range l.Commands {
					if command.Started.After(c.Pause.Ended) || len(command.Argv) > 1 && (command.Argv[1] == "resume" || command.Argv[1] == "app-server") {
						t.Fatalf("unverified fixture continued into local helper or resume: %+v", command)
					}
				}
			})
		}
	}
}

func TestCodexReadinessResumedReplyAndPartialLine(t *testing.T) {
	for _, mode := range []string{"wrong-reply-missing-samples", "changed-prefix", "missing-baseline", "duplicate-no-newline"} {
		t.Run(mode, func(t *testing.T) {
			f := specimenFor(t, "fresh-ordinary")
			c := &f.b.Cases[1]
			status := "fail"
			switch mode {
			case "wrong-reply-missing-samples":
				c.Samples = nil
				f.rollout(&c.After, func(b []byte) []byte {
					at := bytes.LastIndex(b, []byte(c.Nonce))
					if at < 0 {
						t.Fatal("captured completion lacks the remembered word")
					}
					return append(append(append([]byte{}, b[:at]...), []byte("wrong-word")...), b[at+len(c.Nonce):]...)
				})
			case "changed-prefix":
				f.rollout(&c.After, func(b []byte) []byte {
					return bytes.Replace(b, []byte(c.Nonce), []byte("changed-seed"), 1)
				})
			case "missing-baseline":
				c.Baseline = nil
				status = "not_completed"
			case "duplicate-no-newline":
				c = &f.b.Cases[0]
				duplicateInput(f, c)
				f.rollout(&c.After, func(b []byte) []byte {
					return bytes.TrimSuffix(b, []byte{'\n'})
				})
			}
			f.save()
			row := result(t, Analyze([]string{f.Root}, false), caseSignal(f.b.Phase, c.ID, "item2"), status)
			if mode == "wrong-reply-missing-samples" && !strings.Contains(row.Reason, "completed resumed reply did not remember the seed word") {
				t.Fatal(row.Reason)
			}
		})
	}
}

func TestCodexReadinessFirstReadContract(t *testing.T) {
	// b.np2: later err_details.row_state is not the first-read routing oracle.
	for _, tc := range []struct {
		name, path, reply, status string
		exit                      int
		current                   bool
	}{
		{"pending-uncertain-later-waiting", "pending", `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"waiting"}}`, "pass", 1, false},
		{"waiting-empty", "waiting", "{}", "pass", 0, false},
		{"waiting-uncertain", "waiting", `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"pending"}}`, "fail", 1, false},
		{"pending-refused", "pending", `{"err_name":"ErrNotReady"}`, "fail", 1, false},
		{"pending-fabricated-outcome", "pending", `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"waiting","outcome":"ok"}}`, "fail", 1, false},
		// b.jf1: v22 and later admit waiting ordinary uncertainty; v21 above
		// must keep rejecting it. Later row_state cannot select the route.
		{"current-waiting-uncertain", "waiting", `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"waiting"}}`, "pass", 1, true},
		{"current-waiting-uncertain-later-pending", "waiting", `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"pending"}}`, "pass", 1, true},
		{"current-waiting-refused", "waiting", `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":false,"submission_confirmed":false,"row_state":"waiting"}}`, "fail", 1, true},
		{"current-waiting-fabricated-outcome", "waiting", `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"waiting","outcome":"ok"}}`, "fail", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := specimenFor(t, "fresh-immediate")
			profile := Profile{ID: retainedV21ProfileID, Inputs: retainedV21ContractInputs, PendingSeconds: 20}
			if tc.current {
				profile = Profile{ID: currentProfileID, Inputs: contractInputs, PendingSeconds: 20}
			}
			rebindSyntheticProfile(t, f, profile, "synthetic-first-read-profile")
			c := &f.b.Cases[0]
			c.Sends[0].ExitCode = tc.exit
			ref := c.Sends[0].Stdout
			if tc.exit != 0 {
				f.Put(ref, nil)
				ref = c.Sends[0].Stderr
			}
			f.Put(ref, []byte(tc.reply+"\n"))
			f.trail(c, func(events []TrailEvent) []TrailEvent {
				for i := range events {
					if events[i].Event == "ad.send_keys.called" {
						events[i].RowState = tc.path
						events[i].Outcome = "ok"
						if tc.exit != 0 {
							events[i].Outcome = "ErrSubmissionUnconfirmed"
						}
					}
				}
				return events
			})
			f.save()
			r := Analyze([]string{f.Root}, false)
			row := result(t, r, "fresh-immediate/item3", tc.status)
			if tc.status == "fail" && !strings.Contains(row.Reason, "send result violates tested-release path profile") {
				t.Fatal(row.Reason)
			}
		})
	}
}
