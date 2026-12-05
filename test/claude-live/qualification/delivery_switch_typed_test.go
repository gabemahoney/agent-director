package qualification_test

import (
	"encoding/json"
	q "github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"strings"
	"testing"
)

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
