package store

import (
	"reflect"
	"testing"
	"time"
)

// b.hb2: mutations during the unlocked process probe must be rechecked by the
// guarded write. A prior proof keeps its original kind/time, even when it races.
func TestBatchProofCandidateRecheck(t *testing.T) {
	for _, change := range []string{"none", "entry id ceiling", "stored agent empty", "stored agent child", "spawn launch", "spawn life", "spawn session", "hook pid", "hook start", "hook namespace", "tool", "input", "admission", "request owner", "pane gate", "proof before read", "proof during probe"} {
		t.Run(change, func(t *testing.T) {
			s, _, id := ctRow(t)
			req := mainReq(tokenA)
			req.ToolUseID = ""
			if _, applied, err := s.InsertRelayRequest(id, agentGate("PermissionRequest", cxSession), req, 0, DefaultLockWait); err != nil || !applied.Applied {
				t.Fatalf("admit: %+v %v", applied, err)
			}
			read := func() PermissionRow {
				r, err := s.GetPermissionRequest(id, tokenA)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			otherProof := func() {
				if n, err := s.ProveRequestsGone(id, agentGate("Stop", cxSession), RequestProof{
					How: ProvenGoneTurnEnd, RecordedBefore: time.Now().Add(2 * time.Second), At: proofAt,
				}); err != nil || n != 1 {
					t.Fatalf("prior turn proof = %d %v", n, err)
				}
			}
			if change == "proof before read" {
				otherProof()
			}
			sample, err := s.SampleClaudeBatch(id)
			if err != nil || sample == nil {
				t.Fatalf("sample = %+v %v", sample, err)
			}
			want := read()
			start := want.AdmittedAt.Add(time.Millisecond)
			injected := false
			var late *PermissionRow
			switch change {
			case "entry id ceiling":
				// Insert after the entry snapshot, before ProveClaudeBatch can
				// materialize candidates. Backdating isolates the ID bound.
				next := req
				next.RequestToken = tokenB
				if _, applied, err := s.InsertRelayRequest(id, agentGate("PermissionRequest", cxSession), next, 0, DefaultLockWait); err != nil || !applied.Applied {
					t.Fatalf("late admission: %+v %v", applied, err)
				}
				if _, err := s.db.Exec("UPDATE permission_requests SET admitted_at=? WHERE instance_id=? AND request_token=?", want.AdmittedAt.UnixMilli(), id, tokenB); err != nil {
					t.Fatal(err)
				}
				r, err := s.GetPermissionRequest(id, tokenB)
				if err != nil || r.RequestID <= sample.Ceiling || !r.AdmittedAt.Before(start) {
					t.Fatalf("late candidate did not cross only the ID ceiling: %+v %v", r, err)
				}
				late, injected = &r, true
			case "stored agent empty", "stored agent child":
				agent := ""
				if change == "stored agent child" {
					agent = "child-batch-proof"
				}
				if _, err := s.db.Exec("UPDATE permission_requests SET agent_id=?, main_turn_end_eligible=1 WHERE instance_id=? AND request_token=?", agent, id, tokenA); err != nil {
					t.Fatal(err)
				}
				var nonNull bool
				if err := s.db.QueryRow("SELECT agent_id IS NOT NULL FROM permission_requests WHERE instance_id=? AND request_token=?", id, tokenA).Scan(&nonNull); err != nil || !nonNull {
					t.Fatalf("stored agent must be SQL non-NULL: %v %v", nonNull, err)
				}
				want, injected = read(), true
				if !want.MainTurnEndEligible {
					t.Fatal("agent test must retain main eligibility")
				}
			}
			probes := 0
			n, err := s.ProveClaudeBatch(id, agentGate("PostToolBatch", cxSession), *sample,
				[]ClaudeBatchCall{{ToolName: req.ToolName, ToolInput: []byte(req.ToolInput)}}, start, proofAt.Add(time.Second), func(PermissionRow) bool {
					probes++
					switch change {
					case "proof during probe":
						otherProof()
					case "none", "entry id ceiling", "stored agent empty", "stored agent child":
					case "spawn launch", "spawn life", "spawn session":
						assignment := map[string]string{"spawn launch": "launch_token='b2b2b2b2b2b2b2b2'", "spawn life": "life_number=COALESCE(life_number,0)+1", "spawn session": "session_id='a420f761-a507-42da-bbb4-4dff25fec1c2'"}[change]
						result, err := s.db.Exec("UPDATE spawns SET "+assignment+" WHERE instance_id=?", id)
						if err != nil {
							t.Fatal(err)
						}
						if n, err := result.RowsAffected(); err != nil || n != 1 {
							t.Fatalf("spawn mutation = %d %v", n, err)
						}
						injected = true
					case "pane gate":
						if _, err := s.db.Exec("UPDATE spawns SET pane_starttime='changed' WHERE instance_id=?", id); err != nil {
							t.Fatal(err)
						}
					default:
						assignment := map[string]string{
							"hook pid": "hook_pid=hook_pid+1", "hook start": "hook_starttime='changed'", "hook namespace": "hook_pidns='pid:[123456]'",
							"tool": "tool_name='Other'", "input": `tool_input='{"cmd":"different"}'`, "admission": "admitted_at=?", "request owner": "owner_life_number=owner_life_number+1",
						}[change]
						args := []any{id, tokenA}
						if change == "admission" {
							args = append([]any{start.UnixMilli()}, args...)
						}
						if _, err := s.db.Exec("UPDATE permission_requests SET "+assignment+" WHERE instance_id=? AND request_token=?", args...); err != nil {
							t.Fatal(err)
						}
					}
					want = read() // retain exactly the competing writer's facts
					return true
				})
			wantN, wantProbes := int64(0), 1
			if change == "none" || change == "entry id ceiling" {
				wantN = 1
				want.ProvenGoneAt, want.ProvenGoneHow = proofAt.Add(time.Second).UTC(), "tool_batch_end"
			}
			if change == "proof before read" || change == "stored agent empty" || change == "stored agent child" {
				wantProbes = 0
			}
			switch change {
			case "entry id ceiling", "stored agent empty", "stored agent child", "spawn launch", "spawn life", "spawn session":
				if !injected {
					t.Fatal("guard-isolating injection did not run")
				}
			}
			if err != nil || n != wantN || probes != wantProbes {
				t.Fatalf("proof = %d %v, probes=%d; want %d nil, probes=%d", n, err, probes, wantN, wantProbes)
			}
			if got := read(); !reflect.DeepEqual(got, want) {
				t.Errorf("guarded proof changed competing facts:\n got %+v\nwant %+v", got, want)
			}
			if late != nil {
				got, err := s.GetPermissionRequest(id, tokenB)
				if err != nil || !reflect.DeepEqual(got, *late) || !got.HoldsDialog(AgentClaude, sample.Token) {
					t.Errorf("higher-ID request changed or lost its hold: %+v %v", got, err)
				}
			}
		})
	}
}
