package qualification_test

import (
	"encoding/json"
	q "github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"reflect"
	"strings"
	"testing"
)

// CR11-1 (t3.xci.bi.4d.be): a successful raw probe can precede a missing
// or malformed input command; analysis must retain independent judgments.
func TestDeliverySwitchRawInputCommandRegression(t *testing.T) {
	for _, path := range []struct {
		id, verb string
		check    func(q.Capture, q.DeliverySwitchContract) runner.Result
	}{
		{"DS1", "send-keys", q.CheckTypedClaudeDelivery},
		{"DS3", "send-keys", q.CheckSwitchToTyped},
		{"DS4", "pause", q.CheckSwitchToBusySend},
	} {
		for _, shape := range []string{"absent", "empty-argv", "short-argv", "missing-target"} {
			t.Run(path.id+"/"+shape, func(t *testing.T) {
				defer func() {
					if p := recover(); p != nil {
						t.Fatalf("analysis panicked instead of retaining component judgments: %v", p)
					}
				}()
				u := newDeliveryUnit(t)
				before := path.check(u.c, u.contract)
				if before.Status != "pass" {
					t.Fatalf("successful raw/input baseline: %+v", before)
				}
				found := false
				for ref, cmd := range u.c.Commands {
					if cmd.Name != path.id {
						continue
					}
					found = true
					switch shape {
					case "absent":
						delete(u.c.Commands, ref)
						continue
					case "empty-argv":
						cmd.Argv = nil
					case "short-argv":
						cmd.Argv = cmd.Argv[:1]
					case "missing-target":
						cmd.Argv = []string{cmd.Argv[0], path.verb}
					}
					u.c.Commands[ref] = cmd
				}
				if !found {
					t.Fatal("fixture input command missing")
				}
				wantStatus, wantReason := "fail", "raw-mode input command has invalid argv"
				if shape == "absent" {
					wantStatus = "not_completed"
					wantReason = "typed-readiness-unconfirmed: " + path.id + " lacks an input command"
				}
				if path.id == "DS4" {
					// Pause rejects absent/short commands before the shared raw check;
					// a complete verb without its target reaches the shared guard.
					switch shape {
					case "absent":
						wantReason = "command DS4 missing"
					case "empty-argv", "short-argv":
						wantReason = "command DS4 has contradictory verb/time"
					}
				}
				got := path.check(u.c, u.contract)
				if got.Status != wantStatus {
					t.Fatalf("analysis status: got %+v, want %s", got, wantStatus)
				}
				if len(got.Observed.([]runner.Result)) != len(before.Observed.([]runner.Result)) {
					t.Fatalf("lost top-level judgments: %+v", got)
				}
				for _, sibling := range before.Observed.([]runner.Result) {
					if sibling.SignalID != path.id && sibling.SignalID != path.id+"/raw-mode" {
						if actual := typedComponent(t, got, sibling.SignalID); !reflect.DeepEqual(actual, sibling) {
							t.Errorf("independent judgment changed: got %+v, want %+v", actual, sibling)
						}
					}
				}
				components := got
				if path.id != "DS4" {
					components = typedComponent(t, got, path.id)
					if len(components.Observed.([]runner.Result)) != 5 {
						t.Fatalf("lost typed intake judgments: %+v", components)
					}
					if command := typedComponent(t, components, path.id+"/command"); command.Status != wantStatus {
						t.Errorf("input command judgment: %+v", command)
					}
					for _, part := range []string{"intake", "start", "submission"} {
						actual := typedComponent(t, components, path.id+"/"+part)
						want := typedComponent(t, typedComponent(t, before, path.id), path.id+"/"+part)
						if !reflect.DeepEqual(actual, want) {
							t.Errorf("independent %s judgment changed: got %+v, want %+v", part, actual, want)
						}
					}
				} else if pause := typedComponent(t, got, "DS4"); pause.Status != wantStatus {
					t.Errorf("pause judgment: %+v", pause)
				}
				raw := typedComponent(t, components, path.id+"/raw-mode")
				if raw.Status != wantStatus || raw.Reason != wantReason {
					t.Fatalf("raw judgment: got %+v, want %s/%s", raw, wantStatus, wantReason)
				}
			})
		}
	}
}

// t2.xci.bi.u3: raw mode, submission and model intake are independent facts.
func TestDeliverySwitchTypedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		mutate     func(*deliveryUnit)
	}{
		{"exact", "pass", func(u *deliveryUnit) {}},
		{"canonical", "fail", func(u *deliveryUnit) { mutateDeliveryRaw(u, func(p *q.DeliverySwitchRawMode) { p.Canonical = true }) }},
		{"echo", "fail", func(u *deliveryUnit) { mutateDeliveryRaw(u, func(p *q.DeliverySwitchRawMode) { p.Echo = true }) }},
		{"crnl", "fail", func(u *deliveryUnit) { mutateDeliveryRaw(u, func(p *q.DeliverySwitchRawMode) { p.CRToNL = true }) }},
		{"foreign-launch", "fail", func(u *deliveryUnit) {
			mutateDeliveryRaw(u, func(p *q.DeliverySwitchRawMode) { p.Owner.LaunchToken = "foreign" })
		}},
		{"late-raw", "fail", func(u *deliveryUnit) {
			mutateDeliveryRaw(u, func(p *q.DeliverySwitchRawMode) { p.At = evidenceTime(15) })
		}},
		{"foreign-socket", "fail", func(u *deliveryUnit) {
			mutateDeliveryRaw(u, func(p *q.DeliverySwitchRawMode) { p.Owner.Socket = "/other.sock" })
		}},
		{"old-instance-target", "fail", func(u *deliveryUnit) {
			mutateDeliveryRaw(u, func(p *q.DeliverySwitchRawMode) {
				p.Lookup.Argv[6] = "=" + p.Owner.InstanceID
				u.c.Commands[p.Lookup.Stdout] = p.Lookup
			})
		}},
		{"old-terminal-target", "fail", func(u *deliveryUnit) {
			mutateDeliveryRaw(u, func(p *q.DeliverySwitchRawMode) {
				p.Terminal.Argv[6] = p.Pane
				u.c.Commands[p.Terminal.Stdout] = p.Terminal
			})
		}},
		{"foreign-store-pane", "fail", func(u *deliveryUnit) {
			mutateDeliveryRaw(u, func(p *q.DeliverySwitchRawMode) { p.Store.Tables["spawns"][0]["pane_pid"] = 999 })
		}},
		{"pending-despite-start", "not_completed", func(u *deliveryUnit) {
			u.mutatePublic("DS1-submission-pane", func(row runner.Row) {
				row["pane"] = "────────────\n❯ synthetic typed input\n────────────"
			})
		}},
		{"history-not-composer", "pass", func(u *deliveryUnit) {
			u.mutatePublic("DS1-submission-pane", func(row runner.Row) {
				row["pane"] = "❯ synthetic typed input\nREADY\n────────────\n❯\n────────────"
			})
		}},
		{"empty-pane-no-proof", "not_completed", func(u *deliveryUnit) {
			for i := range u.c.Observations {
				if u.c.Observations[i].Kind == "delivery-switch-submission" {
					u.c.Observations[i].Kind = "missing"
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newDeliveryUnit(t)
			tc.mutate(u)
			got := q.CheckTypedClaudeDelivery(u.c, u.contract)
			if got.Status != tc.want {
				b, _ := json.Marshal(got)
				t.Fatalf("want %s got %s", tc.want, b)
			}
		})
	}
}

// t2.xci.bi.4d: copied address/store facts must still match indexed bytes.
func TestDeliverySwitchRawEvidenceBinding(t *testing.T) {
	for _, field := range []string{"get", "store"} {
		t.Run(field, func(t *testing.T) {
			u := newDeliveryUnit(t)
			mutateDeliveryRaw(u, func(p *q.DeliverySwitchRawMode) {
				if field == "get" {
					p.GetOutput += " "
				} else {
					p.Store.ReadCompleted = p.Store.ReadCompleted.Add(1)
				}
			})
			sealUnitCapture(t, u.f, u.c)
			v := q.AnalyzePhase(u.f.Root)
			got := namedResult(t, v.Results, "typed-raw-evidence/DS1")
			want := "raw-mode output differs from indexed command"
			if field == "store" {
				want = "raw-mode store differs from indexed snapshot"
			}
			if got.Status != "fail" || got.Reason != want {
				t.Fatalf("copied %s evidence: %+v", field, got)
			}
		})
	}
}

func mutateDeliveryRaw(u *deliveryUnit, mutate func(*q.DeliverySwitchRawMode)) {
	for i := range u.c.Observations {
		ob := &u.c.Observations[i]
		if ob.Case != "DS1" || ob.Kind != "delivery-switch-raw-mode" {
			continue
		}
		var p q.DeliverySwitchRawMode
		_ = json.Unmarshal([]byte(ob.Data), &p)
		mutate(&p)
		b, _ := json.Marshal(p)
		ob.Data = string(b)
	}
}

func TestDeliverySwitchNoAttemptDoesNotClaimUnsubmitted(t *testing.T) {
	u := newDeliveryUnit(t)
	var cases []runner.Case
	for _, x := range u.c.Manifest.Cases {
		if x.ID != "DS1" {
			cases = append(cases, x)
		}
	}
	u.c.Manifest.Cases = cases
	u.removeObservation("DS1", "delivery-switch-raw-mode")
	u.removeObservation("DS1", "delivery-switch-submission")
	for ref, cmd := range u.c.Commands {
		if cmd.Name == "DS1" {
			delete(u.c.Commands, ref)
		}
	}
	got := q.CheckTypedClaudeDelivery(u.c, u.contract)
	raw, _ := json.Marshal(got)
	if got.Status != "not_completed" || strings.Contains(string(raw), "typed-submission-unconfirmed") || !strings.Contains(string(raw), "was not attempted") {
		t.Fatalf("unattempted input misclassified: %s", raw)
	}
}

func typedComponent(t *testing.T, result runner.Result, id string) runner.Result {
	t.Helper()
	for _, component := range result.Observed.([]runner.Result) {
		if component.SignalID == id {
			return component
		}
	}
	t.Fatalf("missing component %s: %+v", id, result)
	return runner.Result{}
}

func TestDeliverySwitchSubmissionSources(t *testing.T) {
	for _, source := range []string{"hook", "physical-user", "neither"} {
		t.Run(source, func(t *testing.T) {
			u := newDeliveryUnit(t)
			var refs []string
			for i := range u.c.Hooks {
				h := &u.c.Hooks[i]
				if h.Payload["session_id"] == u.c.Owners[0].Owner.SessionID && h.Receipt.Event == "UserPromptSubmit" {
					refs = append(refs, h.Reference)
					if source != "hook" {
						h.Payload["prompt"] = "foreign text"
					}
				}
			}
			if source == "physical-user" {
				refs = []string{u.c.Owners[0].TranscriptRef}
			} else {
				u.c.Owners[0].Transcript.Rows = nil
			}
			for i := range u.c.Observations {
				ob := &u.c.Observations[i]
				if ob.Case == "DS1" && ob.Kind == "delivery-switch-submission" {
					b, _ := json.Marshal(refs)
					ob.Data = string(b)
				}
			}
			got := typedComponent(t, typedComponent(t, q.CheckTypedClaudeDelivery(u.c, u.contract), "DS1"), "DS1/submission")
			want := "pass"
			if source == "neither" {
				want = "fail"
			} // Saved hook reference contradicts its payload.
			if got.Status != want {
				t.Fatalf("%s: want %s, got %+v", source, want, got)
			}
		})
	}
}

func TestDeliverySwitchLegacyPendingPane(t *testing.T) {
	u := newDeliveryUnit(t)
	// Both owners use the same command name, as real cleanup does. The legacy
	// adapter must recover each observation from its own indexed stdout bytes.
	for i, pane := range []string{"────────────\n❯ synthetic typed input\n────────────", "────────────\n❯\n────────────"} {
		name := "legacy-pane-" + []string{"typed", "other"}[i]
		u.command(name, "read-pane", int64(20+i*5), runner.Row{"pane": pane}, "--instance-id", u.c.Owners[i].Owner.InstanceID)
		for ref, cmd := range u.c.Commands {
			if cmd.Name == name {
				cmd.Name = "cleanup-pane"
				u.c.Commands[ref] = cmd
			}
		}
		u.removeObservation(name, "delivery-switch-public")
	}
	sealUnitCapture(t, u.f, u.c)
	v := q.AnalyzePhase(u.f.Root)
	got := typedComponent(t, typedComponent(t, namedResult(t, v.Results, "typed-claude-delivery"), "DS1"), "DS1/submission")
	if got.Status != "not_completed" || got.Reason != "typed-input-pending: DS1 remains in the input box; no retry or extra Enter" {
		t.Fatalf("legacy pending pane not retained: %+v", got)
	}
}
