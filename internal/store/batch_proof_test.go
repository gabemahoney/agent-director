package store

import (
	"database/sql"
	"reflect"
	"testing"
)

// b.hb2: v21 readers retain the new proof string independently of response
// authority. The real proof writer is exercised through hook.Handle in
// internal/hook/batch_proof_regression_test.go; this fixture tests persistence.
func TestBatchProofReadKeepsVerdictAndUnansweredFallback(t *testing.T) {
	for _, verdict := range []string{"allow", "deny", "unanswered"} {
		t.Run(verdict, func(t *testing.T) {
			s, path := newRelayRow(t, "on", StateWorking)
			req := mainReq(tokenA)
			req.ToolUseID = ""
			insertRelay(t, s, req)
			if verdict != "unanswered" {
				if ok, err := s.DecideRelayRequest(relayID, tokenA, verdict, DecisionReasonOperator,
					WriterProcessDecide, proofAt, DefaultLockWait); err != nil || !ok {
					t.Fatalf("decide = %v %v", ok, err)
				}
				if _, _, ok, err := s.AckRelayDecision(relayID, tokenA, proofAt, DefaultLockWait, nil); err != nil || !ok {
					t.Fatalf("ack = %v %v", ok, err)
				}
			}
			before := mustRequest(t, s, tokenA)
			if !before.HoldsDialog(AgentClaude, before.OwnerLaunchToken) {
				t.Fatal("decision/ack alone must keep the dialog held")
			}
			withRaw(t, path, func(db *sql.DB) {
				mustExec(t, db, `UPDATE permission_requests SET proven_gone_at=?, proven_gone_how=? WHERE request_token=?`,
					proofAt.UnixMilli(), "tool_batch_end", tokenA)
			})
			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			after := mustRequest(t, reopened, tokenA)
			if after.ProvenGoneHow != "tool_batch_end" || !after.ProvenGoneAt.Equal(proofAt) || after.HoldsDialog(AgentClaude, after.OwnerLaunchToken) {
				t.Fatalf("reopened proof = %q %v; held=%v", after.ProvenGoneHow, after.ProvenGoneAt, after.HoldsDialog(AgentClaude, after.OwnerLaunchToken))
			}
			if after.AwaitsAnswer() != before.AwaitsAnswer() {
				t.Error("batch proof changed whether the request awaits an answer")
			}
			after.ProvenGoneAt, after.ProvenGoneHow = before.ProvenGoneAt, before.ProvenGoneHow
			if !reflect.DeepEqual(after, before) {
				t.Errorf("proof read changed response facts:\n got %+v\nwant %+v", after, before)
			}
		})
	}
}
