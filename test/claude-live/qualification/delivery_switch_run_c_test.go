package qualification_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	q "github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
)

// t2.xci.bi.u3: waiting + available + a successful {} send is not submission.
// This regression also compiles against the unchanged b8a6afd3 harness.
func TestDeliverySwitchRunCReplay(t *testing.T) {
	u := newDeliveryUnit(t)
	var fixture struct {
		Get, Send    runner.Row
		Pane, Reason string
	}
	b, err := os.ReadFile("../runner/testdata/delivery-switch-run-c.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	var input runner.Case
	for _, x := range u.c.Manifest.Cases {
		if x.ID == "DS1" {
			input = x
		}
	}
	u.mutatePublic("DS-typed-get", func(row runner.Row) {
		for key, value := range fixture.Get {
			row[key] = value
		}
	})
	u.mutatePublic("DS1", func(row runner.Row) {
		for key := range row {
			delete(row, key)
		}
		for key, value := range fixture.Send {
			row[key] = value
		}
	})
	u.c.Owners[0].Transcript = signals.Transcript{}
	hooks := u.c.Hooks[:0]
	for _, h := range u.c.Hooks {
		if h.Payload["session_id"] != u.c.Owners[0].Owner.SessionID {
			hooks = append(hooks, h)
		}
	}
	u.c.Hooks = hooks
	observations := u.c.Observations[:0]
	for _, ob := range u.c.Observations {
		if ob.Case != "DS1" || ob.Kind != "delivery-switch-raw-mode" && ob.Kind != "delivery-switch-submission" {
			observations = append(observations, ob)
		}
	}
	u.c.Observations = observations
	for i := range u.c.After.Charges {
		if u.c.After.Charges[i].ID == "DS1" {
			u.c.After.Charges[i].Actual = 0
			u.c.After.Charges[i].Reconciled = true
		}
	}
	u.command("cleanup-pane", "read-pane", 20, runner.Row{"pane": strings.ReplaceAll(fixture.Pane, "$TEXT", input.Text)}, "--instance-id", input.InstanceID, "--n-lines", "80")
	got := q.CheckTypedClaudeDelivery(u.c, u.contract)
	encoded, _ := json.Marshal(got)
	if got.Status != "not_completed" || !strings.Contains(string(encoded), fixture.Reason) {
		t.Fatalf("run-c replay: want not_completed/%s, got %s", fixture.Reason, encoded)
	}
}
