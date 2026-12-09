package qualification_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	q "github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
)

// b.7gi/F1: retain an owned absent transcript through the real sealed loader.
func freshTypedAbsent(t *testing.T) (*deliveryUnit, string) {
	t.Helper()
	u := newDeliveryUnit(t)
	// The component fixture retains the original recording's wall clock for
	// copied prerequisite commands. This whole-phase fixture gives those
	// synthetic command intervals a bounded prefix before its owned events.
	u.c.Manifest.Started = evidenceTime(-1000)
	var prior []string
	for key, cmd := range u.c.Commands {
		if cmd.Started.Before(u.c.Manifest.Started) {
			prior = append(prior, key)
		}
	}
	slices.Sort(prior)
	if len(prior) >= 400 {
		t.Fatal("synthetic prerequisite prefix exhausted")
	}
	for i, key := range prior {
		cmd := u.c.Commands[key]
		cmd.Started, cmd.Ended = evidenceTime(int64(-900+2*i)), evidenceTime(int64(-899+2*i))
		u.c.Commands[key] = cmd
	}
	oe := &u.c.Owners[0]
	if err := os.Remove(u.f.Path(oe.TranscriptRef)); err != nil {
		t.Fatal(err)
	}
	delete(u.f.Manifest.Artifacts, oe.TranscriptRef)
	oe.Transcript = signals.Transcript{}
	var kept []q.HookFact
	for _, h := range u.c.Hooks {
		if runner.Text(h.Payload, "session_id") != oe.Owner.SessionID {
			kept = append(kept, h)
			continue
		}
		dir := filepath.Dir(h.Reference)
		if err := os.RemoveAll(u.f.Path(dir)); err != nil {
			t.Fatal(err)
		}
		for ref := range u.f.Manifest.Artifacts {
			if strings.HasPrefix(ref, dir+"/") {
				delete(u.f.Manifest.Artifacts, ref)
			}
		}
	}
	u.c.Hooks = append(kept, unitHook(t, u.f, oe.Owner, "SessionStart", evidenceTime(2), nil))
	u.removeObservation("DS1", "delivery-switch-submission")
	for i := range u.c.After.Charges {
		ch := &u.c.After.Charges[i]
		if ch.ID == "DS1" {
			ch.Actual, ch.Launch, ch.Prompt = 0, "not-issued", u.c.After.Identity.Attempt+"/DS1"
			ch.Evidence = []string{"raw/qualification-observations.json"}
		}
	}
	u.c.Manifest.ObservedTurns = 0
	for _, ch := range u.c.After.Charges {
		u.c.Manifest.ObservedTurns += int64(ch.Actual)
	}
	ref := strings.TrimSuffix(oe.TranscriptRef, "transcript.jsonl") + "transcript-absence.json"
	u.f.Put(ref, runner.Row{"Instance": oe.Owner.InstanceID, "Launch": oe.Owner.LaunchToken, "Session": oe.Owner.SessionID, "Reason": "not_exist", "Observed": evidenceTime(189)})
	return u, ref
}

func freshTypedRefusalResponse(t *testing.T, u *deliveryUnit, name, stream string) (runner.Command, json.RawMessage) {
	t.Helper()
	details := runner.Row{"keys_sent": true, "submission_confirmed": false, "row_state": "waiting"}
	if name == "not_started" {
		details = runner.Row{"keys_sent": false, "submission_confirmed": false, "row_state": "waiting", "outcome": "not_started", "phase": "pre_input", "bytes_attempted": 0, "enter_may_have_been_sent": false, "reason": "synthetic readiness refusal"}
	}
	if name == "bad_details" {
		details["keys_sent"] = "true"
	}
	envelope := runner.Row{"err_name": "ErrSubmissionUnconfirmed", "err_details": details}
	if name == "unrelated" {
		envelope["err_name"] = "ErrInternal"
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if name == "malformed" {
		raw = []byte("{broken")
	}
	for key, cmd := range u.c.Commands {
		if cmd.Name != "DS1" {
			continue
		}
		cmd.ExitCode = 1
		cmd.Stderr = "raw/fresh-DS1.stderr"
		stdout, stderr := raw, []byte{}
		if stream == "stderr" {
			stdout, stderr = nil, raw
		}
		if name == "both_streams" {
			stdout, stderr = raw, raw
		}
		u.f.PutBytes(cmd.Stdout, stdout)
		u.f.PutBytes(cmd.Stderr, stderr)
		for i := range u.c.Observations {
			ob := &u.c.Observations[i]
			if ob.Kind == "delivery-switch-public" && ob.Case == "DS1" {
				ob.Data = string(stdout)
			}
		}
		u.c.Commands[key] = cmd
		return cmd, raw
	}
	t.Fatal("missing DS1 fixture command")
	return runner.Command{}, nil
}

func deliveryNestedResult(t *testing.T, v runner.Verdict, id string) runner.Result {
	t.Helper()
	var visit func([]runner.Result) (runner.Result, bool)
	visit = func(rows []runner.Result) (runner.Result, bool) {
		for _, r := range rows {
			if r.SignalID == id {
				return r, true
			}
			if nested, ok := r.Observed.([]runner.Result); ok {
				if found, yes := visit(nested); yes {
					return found, true
				}
			}
		}
		return runner.Result{}, false
	}
	r, ok := visit(v.Results)
	if !ok {
		t.Fatalf("missing component %s: %+v", id, v)
	}
	return r
}

func TestDeliverySwitchSealedFreshRefusal(t *testing.T) {
	for _, name := range []string{"legacy", "not_started", "malformed", "unrelated", "bad_details", "both_streams", "accounting_contradiction", "ceiling_contradiction", "duplicate_owner", "cleanup_overrun", "coverage_contradiction", "public_copy_contradiction", "trail_contradiction"} {
		for _, stream := range []string{"stdout", "stderr"} {
			t.Run(name+"/"+stream, func(t *testing.T) {
				u, absence := freshTypedAbsent(t)
				cmd, raw := freshTypedRefusalResponse(t, u, name, stream)
				switch name {
				case "accounting_contradiction":
					u.c.Manifest.ObservedTurns++
				case "cleanup_overrun":
					u.c.Manifest.Finished = u.c.Manifest.Started.Add(9 * time.Minute)
				case "ceiling_contradiction":
					u.c.After.Charges[0].Reserved = 7
				case "duplicate_owner":
					u.c.After.Charges[1].Launch = u.c.After.Charges[0].Launch
					u.c.After.Charges[1].Prompt = u.c.After.Charges[0].Prompt
				case "coverage_contradiction":
					u.mutatePublic("DS-typed-get", func(row runner.Row) { row["busy_send"] = "covered" })
					for _, ob := range u.c.Observations {
						if ob.Kind == "delivery-switch-public" && ob.Case == "DS-typed-get" {
							u.f.PutBytes(ob.Command, []byte(ob.Data))
						}
					}
				case "public_copy_contradiction":
					u.mutatePublic("DS-typed-get", func(row runner.Row) { row["extra"] = "copied only" })
				case "trail_contradiction":
					o := u.c.Owners[0].Owner
					u.f.PutBytes("raw/"+o.InstanceID+"-"+o.LaunchToken+"-trail.jsonl", []byte("{\"instance_id\":\"foreign\"}\n"))
				}
				sealUnitCapture(t, u.f, u.c)
				loaded, err := q.LoadCapture(u.f.Root)
				if name == "trail_contradiction" {
					if err == nil || !strings.Contains(err.Error(), "trail contains an unrelated instance") {
						t.Fatalf("trail validation lost: %v", err)
					}
					if got := q.AnalyzePhase(u.f.Root); got.Status != "fail" {
						t.Fatalf("trail corruption hidden: %+v", got)
					}
					return
				}
				if err != nil {
					t.Fatalf("F1 loader blocked classifier: %v", err)
				}
				o := loaded.Owners[0]
				if o.TranscriptRef != absence || o.TranscriptError == nil || len(o.Transcript.Rows) != 0 || len(o.Transcript.Requests) != 0 {
					t.Fatalf("absence not retained as incomplete: %+v", o)
				}
				v := q.AnalyzePhase(u.f.Root)
				if v.Status == "pass" {
					t.Fatal("missing transcript passed qualification")
				}
				missing := deliveryNestedResult(t, v, "transcript/"+o.Owner.InstanceID+"/"+o.Owner.LaunchToken)
				if missing.Status != "not_completed" || !slices.Contains(missing.Evidence, absence) {
					t.Fatalf("missing explicit absence judgment: %+v", missing)
				}
				intake := deliveryNestedResult(t, v, "DS1/intake")
				if intake.Status != "not_completed" {
					t.Fatalf("absence proved intake: %+v", intake)
				}
				command := deliveryNestedResult(t, v, "DS1/command")
				wantCommand := "not_completed"
				if slices.Contains([]string{"malformed", "unrelated", "bad_details", "both_streams"}, name) {
					wantCommand = "fail"
				}
				if command.Status != wantCommand {
					t.Fatalf("command status: want %s got %+v", wantCommand, command)
				}
				if wantCommand == "not_completed" {
					facts, ok := command.Observed.(map[string]any)
					if !ok || !reflect.DeepEqual(facts["command"], cmd) || string(facts["response"].(json.RawMessage)) != string(raw) || !slices.Contains(command.Evidence, cmd.Stdout) || !slices.Contains(command.Evidence, cmd.Stderr) {
						t.Fatalf("structured refusal/identity/references lost: %+v", command)
					}
				}
				accounting := deliveryNestedResult(t, v, "accounting")
				wantAccounting := "pass"
				if slices.Contains([]string{"accounting_contradiction", "ceiling_contradiction", "duplicate_owner"}, name) {
					wantAccounting = "fail"
				}
				if accounting.Status != wantAccounting {
					t.Fatalf("accounting was skipped or changed: %+v", accounting)
				}
				reason := map[string]string{"accounting_contradiction": "raw physical parent starts and observed counter differ", "ceiling_contradiction": "exceeds explicit allowance", "duplicate_owner": "physical prompt charged twice"}[name]
				if reason != "" && !strings.Contains(accounting.Reason, reason) {
					t.Fatalf("wrong accounting contradiction: %+v", accounting)
				}
				cleanup := deliveryNestedResult(t, v, "cleanup")
				wantCleanup := "pass"
				if name == "cleanup_overrun" {
					wantCleanup = "fail"
				}
				if cleanup.Status != wantCleanup {
					t.Fatalf("cleanup status want %s got %+v", wantCleanup, cleanup)
				}
				if name == "cleanup_overrun" && !strings.Contains(cleanup.Reason, "phase exceeded its nine-minute total") {
					t.Fatalf("wrong overrun reason: %+v", cleanup)
				}
				typed := deliveryNestedResult(t, v, "typed-claude-delivery")
				wantTyped := wantCommand
				if name == "coverage_contradiction" {
					wantTyped = "fail"
				}
				if typed.Status != wantTyped {
					deliveryUnitFailures(t, typed)
					t.Fatalf("typed status want %s got %s", wantTyped, typed.Status)
				}
				if name == "public_copy_contradiction" && deliveryNestedResult(t, v, "public-evidence/DS-typed-get").Status != "fail" {
					t.Fatal("raw/copy contradiction hidden")
				}
				if name == "legacy" || name == "not_started" {
					if v.Status != "not_completed" {
						for _, r := range v.Results {
							if r.Status == "fail" {
								t.Log(r.SignalID, r.Reason)
							}
						}
						t.Fatalf("valid refusal should be incomplete, not corrupt: %s", v.Status)
					}
				} else if v.Status != "fail" {
					t.Fatalf("independent contradiction masked by absence: %+v", v)
				}
			})
		}
	}
}

func TestDeliverySwitchFreshAbsenceScope(t *testing.T) {
	for _, name := range []string{"missing_absence", "foreign_absence", "wrong_reason", "outside_interval", "no_SessionStart", "has_prompt_start", "other_phase", "success", "unrelated_command", "foreign_command_owner", "command_after_exit", "timeout"} {
		t.Run(name, func(t *testing.T) {
			u, absence := freshTypedAbsent(t)
			cmd, _ := freshTypedRefusalResponse(t, u, "legacy", "stderr")
			wantError := "missing journal is not a proven fresh no-input reuse"
			switch name {
			case "missing_absence":
				if err := os.Remove(u.f.Path(absence)); err != nil {
					t.Fatal(err)
				}
				delete(u.f.Manifest.Artifacts, absence)
				wantError = "missing transcript lacks its owned absence observation"
			case "foreign_absence", "wrong_reason", "outside_interval":
				var row runner.Row
				u.f.Decode(absence, &row)
				switch name {
				case "foreign_absence":
					row["Launch"] = "foreign"
				case "wrong_reason":
					row["Reason"] = "permission_denied"
				case "outside_interval":
					row["Observed"] = evidenceTime(201)
				}
				u.f.Put(absence, row)
				wantError = "invalid transcript absence scope/interval/exit"
			case "no_SessionStart":
				h := u.c.Hooks[len(u.c.Hooks)-1]
				dir := filepath.Dir(h.Reference)
				if err := os.RemoveAll(u.f.Path(dir)); err != nil {
					t.Fatal(err)
				}
				for ref := range u.f.Manifest.Artifacts {
					if strings.HasPrefix(ref, dir+"/") {
						delete(u.f.Manifest.Artifacts, ref)
					}
				}
				u.c.Hooks = u.c.Hooks[:len(u.c.Hooks)-1]
				wantError = "no-input owner lacks its SessionStart"
			case "has_prompt_start":
				u.c.Hooks = append(u.c.Hooks, unitHook(t, u.f, u.c.Owners[0].Owner, "UserPromptSubmit", evidenceTime(12), runner.Row{"prompt_id": "new", "prompt": "new"}))
				wantError = "missing journal cannot prove requested model input"
			case "other_phase":
				u.c.Manifest.Phase, u.c.Manifest.TurnBudget = "typed-controls", 0
			case "success":
				cmd.ExitCode = 0
			case "unrelated_command":
				cmd.Name = "unrelated"
			case "foreign_command_owner":
				cmd.Argv[3] = "foreign"
			case "command_after_exit":
				cmd.Started, cmd.Ended = evidenceTime(191), evidenceTime(192)
			case "timeout":
				cmd.Timeout = true
			}
			u.c.Commands[cmd.Stdout] = cmd
			sealUnitCapture(t, u.f, u.c)
			_, err := q.LoadCapture(u.f.Root)
			if err == nil || !strings.Contains(err.Error(), wantError) {
				t.Fatalf("absence gate %s: want %q got %v", name, wantError, err)
			}
			if v := q.AnalyzePhase(u.f.Root); v.Status == "pass" {
				t.Fatal("out-of-scope absence passed")
			}
		})
	}
}
