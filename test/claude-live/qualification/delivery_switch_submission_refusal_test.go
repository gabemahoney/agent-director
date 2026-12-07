package qualification_test

import (
	"encoding/json"
	"strings"
	"testing"

	q "github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// b.7gi: refusals preserve evidence and never pass typed qualification.
func TestDeliverySwitchTypedRefusalClassification(t *testing.T) {
	for _, id := range []string{"DS1", "DS3"} {
		for _, name := range []string{"legacy", "not_started", "stderr", "bad_details", "bad_state", "bad_boolean", "bad_count", "wrong_argv", "both_streams", "intake_contradiction"} {
			t.Run(id+"/"+name, func(t *testing.T) {
				u := newDeliveryUnit(t)
				d := runner.Row{"keys_sent": true, "submission_confirmed": false, "row_state": "waiting"}
				if name == "not_started" || name == "bad_count" {
					d = runner.Row{"keys_sent": false, "submission_confirmed": false, "row_state": "waiting", "outcome": "not_started", "phase": "pre_input", "bytes_attempted": 0, "enter_may_have_been_sent": false, "reason": "synthetic cooked terminal"}
				}
				if name == "bad_details" {
					d["outcome"] = "not_started"
				}
				if name == "bad_state" {
					d["row_state"] = "ready"
				}
				if name == "bad_boolean" {
					d["keys_sent"] = "true"
				}
				if name == "bad_count" {
					d["bytes_attempted"] = 1
				}
				b, _ := json.Marshal(runner.Row{"err_name": "ErrSubmissionUnconfirmed", "err_details": d})
				for key, cmd := range u.c.Commands {
					if cmd.Name != id {
						continue
					}
					cmd.ExitCode = 1
					if name == "wrong_argv" {
						cmd.Argv[5] = "different input"
					}
					for i := range u.c.Observations {
						ob := &u.c.Observations[i]
						if ob.Kind != "delivery-switch-public" || ob.Case != id {
							continue
						}
						ob.Data = string(b)
						if name == "stderr" {
							cmd.Stderr = "raw/synthetic-stderr.json"
							ob.Command = cmd.Stderr
						}
						if name == "both_streams" {
							extra := *ob
							cmd.Stderr = "raw/synthetic-stderr.json"
							extra.Command = cmd.Stderr
							u.c.Observations = append(u.c.Observations, extra)
						}
						break
					}
					u.c.Commands[key] = cmd
				}
				owner, check := 0, q.CheckTypedClaudeDelivery
				if id == "DS3" {
					owner, check = 2, q.CheckSwitchToTyped
				}
				if name == "intake_contradiction" {
					u.c.Owners[owner].Transcript.Rows = append(u.c.Owners[owner].Transcript.Rows, u.c.Owners[owner].Transcript.Rows...)
				}
				got := check(u.c, u.contract)
				command := deliveryNestedResult(t, runner.Verdict{Results: []runner.Result{got}}, id+"/command")
				if name == "bad_count" && command.Status != "fail" {
					t.Fatalf("%s/command status=%s want=fail: %+v", id, command.Status, command)
				}
				want := "not_completed"
				if strings.HasPrefix(name, "bad_") || name == "wrong_argv" || name == "both_streams" || name == "intake_contradiction" {
					want = "fail"
				}
				if got.Status != want {
					t.Fatalf("status=%s want=%s: %+v", got.Status, want, got)
				}
				if want == "not_completed" && (command.Status != "not_completed" || command.Observed == nil || len(command.Evidence) == 0) {
					t.Fatalf("lost refusal facts: %+v", command)
				}
				if want == "not_completed" {
					facts := command.Observed.(map[string]any)
					if string(facts["response"].(json.RawMessage)) != string(b) || facts["command"].(runner.Command).ExitCode != 1 {
						t.Fatalf("changed response evidence: %+v", facts)
					}
				}
			})
		}
	}
}
