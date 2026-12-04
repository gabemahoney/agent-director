package codexreadiness

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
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
	}{
		{"pending-uncertain-later-waiting", "pending", `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"waiting"}}`, "pass", 1},
		{"waiting-empty", "waiting", "{}", "pass", 0},
		{"waiting-uncertain", "waiting", `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"pending"}}`, "fail", 1},
		{"pending-refused", "pending", `{"err_name":"ErrNotReady"}`, "fail", 1},
		{"pending-fabricated-outcome", "pending", `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"waiting","outcome":"ok"}}`, "fail", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := specimenFor(t, "fresh-immediate")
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
