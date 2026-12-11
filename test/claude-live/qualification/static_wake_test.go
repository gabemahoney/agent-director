package qualification

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// b.uc7: new live probes use two isolated physical starts, never historical,
// default full-run/shakedown, Dialog or automatic-rerun authority.
func TestClaudeStaticWakeQualificationAuthority(t *testing.T) {
	i := Identity{Run: "run", Attempt: "a1", Candidate: "candidate", Product: "product", Provider: "provider", Kit: "kit"}
	l, err := NewLedger(i, StaticWakePhase, SignalCharge{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(l.Selected, []string{StaticWakePhase}) || l.Allowances[i.Attempt] != 2 || len(l.DialogCases) != 0 {
		t.Fatalf("static authority = %+v", l)
	}
	for _, id := range []string{"SW1", "SW2"} {
		if err := Reserve(&l, Charge{ID: id, Phase: StaticWakePhase, Attempt: i.Attempt, Reserved: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := Reserve(&l, Charge{ID: "third", Phase: StaticWakePhase, Attempt: i.Attempt, Reserved: 1}); err == nil {
		t.Error("third start authorized")
	}
	if err := NewAttempt(&l, "a2", 2, []string{StaticWakePhase}, nil, "prior-summary"); err == nil {
		t.Error("automatic static-wake rerun authorized")
	}
	if _, err := NewLedger(i, StaticWakePhase, SignalCharge{Actual: 1}); err == nil {
		t.Error("ci charge accepted for isolated probes")
	}
	full, err := NewLedger(i, "full", SignalCharge{})
	if err != nil || slices.Contains(full.Selected, StaticWakePhase) {
		t.Fatalf("historical full selection changed: %+v %v", full, err)
	}
}

// b.uc7: isolated success cannot claim historical full/B3 qualification, and
// neither missing evidence nor an unrelated passing phase can rescue a case.
func TestClaudeStaticWakeQualificationSummary(t *testing.T) {
	p, err := FindPhase(StaticWakePhase)
	if err != nil {
		t.Fatal(err)
	}
	for _, missing := range []bool{false, true} {
		var checks []runner.Result
		for i, id := range p.Checks {
			if missing && i == 1 {
				continue
			}
			checks = append(checks, runner.Result{SignalID: id, Status: "pass"})
		}
		checks = PhaseResult(runner.Manifest{Phase: StaticWakePhase}, checks).Results
		got := AggregatePhaseResults(StaticWakePhase, []string{StaticWakePhase}, map[string][]runner.Result{StaticWakePhase: checks, DeliverySwitchPhase: {{SignalID: "unrelated", Status: "pass"}}}, nil, nil)
		want := "pass"
		if missing {
			want = "not_completed"
		}
		if got.Status != want || got.SelectedStatus != want || got.FullStatus != "not_completed" || got.MeasurementStatus != "not_completed" {
			t.Fatalf("isolated scope = %+v; want %s", got, want)
		}
	}
}

func TestClaudeStaticWakeQualificationReceipt(t *testing.T) {
	at := time.Unix(1700000000, 0)
	good := StaticWakeReceipt{Case: "SW1", Instance: "owned", Session: "session", PID: 123, ProcessStart: "12345678", Started: at, SendStarted: at.Add(time.Millisecond), SendEnded: at.Add(2 * time.Millisecond), Written: at.Add(3 * time.Millisecond), DeliveryClass: "held"}
	if err := validateStaticWakeReceipt(good); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"case", "process", "session", "error", "class", "before-hook", "after-hook"} {
		t.Run(change, func(t *testing.T) {
			r := good
			switch change {
			case "case":
				r.Case = "SW2"
			case "process":
				r.ProcessStart = ""
			case "session":
				r.Session = ""
			case "error":
				r.Error = "injected send failure"
			case "class":
				r.DeliveryClass = "delivered_confirmed"
			case "before-hook":
				r.SendStarted = at.Add(-time.Millisecond)
			case "after-hook":
				r.SendEnded = r.Written.Add(time.Millisecond)
			}
			if err := validateStaticWakeReceipt(r); err == nil {
				t.Errorf("accepted contradictory %s receipt", change)
			}
		})
	}
}
