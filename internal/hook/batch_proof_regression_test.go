package hook_test

// b.hb2: replay Claude 2.1.335's native allow/deny/batch callbacks from
// b.hb2: artifacts/claude-batch-qualification/hook-payloads.jsonl,
// job j20261211165633-91e2f7. Safety variants below are explicitly synthetic.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// batchProofPayload selects one unmodified native callback (including its
// recorder timestamp); changes are synthetic overrides, never native evidence.
func batchProofPayload(t *testing.T, scenario, event string, index int, changes map[string]any) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/batch-proof-native-2.1.335.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if !bytes.Contains(line, []byte("hb2-ran-"+scenario+"-")) {
			continue
		}
		var p map[string]any
		if err := json.Unmarshal(line, &p); err != nil {
			t.Fatal(err)
		}
		if p["hook_event_name"] != event {
			continue
		}
		if index > 0 {
			index--
			continue
		}
		for key, value := range changes {
			p[key] = value
		}
		out, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	t.Fatalf("no native %s %s callback at index %d", scenario, event, index)
	return nil
}

func batchProofRow(t *testing.T, scenario string, opts ...apitest.SpawnOption) (*store.Store, string, string) {
	t.Helper()
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(batchProofPayload(t, scenario, "PermissionRequest", 0, nil), &p); err != nil {
		t.Fatal(err)
	}
	id := "batch-proof"
	st, db := ssgSeed(t, id, store.StateWorking, p.SessionID,
		append([]apitest.SpawnOption{apitest.WithRelayMode("on"), apitest.WithBusySendCapabilities(nil)}, opts...)...)
	return st, db, id
}

// batchProofRelay uses the real relay admission, caller decision and relay ack.
func batchProofRelay(t *testing.T, st *store.Store, id string, payload []byte, verdict string, whileWaiting func()) store.PermissionRow {
	t.Helper()
	hc := relayHC(id, agentParent(t, st, id), 10*time.Second)
	var admitted store.PermissionRow
	atSleep(t, hc, 1, func() {
		rows, err := st.PermissionRequestsForSpawn(id)
		if err != nil || len(rows) == 0 {
			t.Fatalf("relay admission: %v %v", rows, err)
		}
		// created_at has whole-second precision; tied rows need not be in ID order.
		for _, r := range rows {
			if r.RequestID > admitted.RequestID {
				admitted = r
			}
		}
		if whileWaiting != nil {
			whileWaiting()
		}
		reason := ""
		if verdict == "deny" {
			reason = store.DecisionReasonOperator
		}
		if ok, err := st.DecideRelayRequest(id, admitted.RequestToken, verdict, reason,
			store.WriterProcessDecide, time.Time{}, store.DefaultLockWait); err != nil || !ok {
			t.Fatalf("decide %s: %v %v", verdict, ok, err)
		}
	})
	out, _ := fireRelay(t, st, hc, string(payload))
	reason := ""
	if verdict == "deny" {
		reason = store.DecisionReasonOperator
	}
	if want := hook.EncodeDecision("PermissionRequest", verdict, reason) + "\n"; out != want {
		t.Fatalf("relay stdout = %q; want %q", out, want)
	}
	return batchProofRequest(t, st, id, admitted.RequestToken)
}

func batchProofRequest(t *testing.T, st *store.Store, id, token string) store.PermissionRow {
	t.Helper()
	r, err := st.GetPermissionRequest(id, token)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// batchProofFire gives ordinary hooks a silent stdout and a positive hook-gone
// probe. A batch never emits a permission decision or fabricates a state change.
func batchProofFire(t *testing.T, st *store.Store, id string, payload []byte, start time.Time, change func(*hook.HandleConfig)) {
	t.Helper()
	hc := hookConfig(envWith(id), agentParent(t, st, id))
	hc.Start, hc.Now = start, func() time.Time { return start }
	hc.RelayHookGone = func(store.PermissionRow) bool { return true }
	if change != nil {
		change(&hc)
	}
	if out, _ := fireRelay(t, st, hc, string(payload)); out != "" {
		t.Errorf("non-delivery hook stdout = %q; want empty", out)
	}
}

func batchProofAdmission(t *testing.T, db string, r store.PermissionRow, at time.Time) {
	t.Helper()
	if err := apitest.SetPermissionFacts(db, r.RequestID,
		apitest.PermissionTimes(at, at, r.SettledAt, r.HookGoneAt, r.FallbackAt, r.FallbackBasis)); err != nil {
		t.Fatal(err)
	}
}

func batchProofAssert(t *testing.T, st *store.Store, db, id string, before store.PermissionRow, want bool) {
	t.Helper()
	after := batchProofRequest(t, st, id, before.RequestToken)
	if want {
		if !after.ProvenGone() || after.ProvenGoneHow != "tool_batch_end" || after.HoldsDialog(store.AgentClaude, before.OwnerLaunchToken) {
			t.Errorf("batch proof: proven=%v how=%q holds_dialog=%v; want true, tool_batch_end, false",
				after.ProvenGone(), after.ProvenGoneHow, after.HoldsDialog(store.AgentClaude, before.OwnerLaunchToken))
		}
	} else if after.ProvenGone() || after.ProvenGoneHow != "" || !after.HoldsDialog(store.AgentClaude, before.OwnerLaunchToken) {
		t.Errorf("unsafe batch proof: proven=%v how=%q; want unproven and held", after.ProvenGone(), after.ProvenGoneHow)
	}
	// Only proof fields may change, including on a fallen-back, unanswered row.
	after.ProvenGoneAt, after.ProvenGoneHow = before.ProvenGoneAt, before.ProvenGoneHow
	if !reflect.DeepEqual(after, before) {
		t.Errorf("batch changed request facts beyond proof:\n got %+v\nwant %+v", after, before)
	}
	raw, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var nullID bool
	if err := raw.QueryRow("SELECT tool_use_id IS NULL FROM permission_requests WHERE request_id=?", before.RequestID).Scan(&nullID); err != nil || !nullID {
		t.Errorf("tool_use_id IS NULL = %v, %v; want true", nullID, err)
	}
}

func TestBatchProofNativeAllowDenyAndSameSecond(t *testing.T) {
	for _, tc := range []struct {
		scenario   string
		sameSecond bool
	}{{"allow", false}, {"deny", false}, {"allow", true}} {
		name := tc.scenario
		if tc.sameSecond {
			name += "-same-second"
		}
		t.Run(name, func(t *testing.T) {
			st, db, id := batchProofRow(t, tc.scenario)
			r := batchProofRelay(t, st, id, batchProofPayload(t, tc.scenario, "PermissionRequest", 0, nil), tc.scenario, nil)
			start := time.Now().Truncate(time.Second).Add(900 * time.Millisecond)
			admitted := start.Add(-2 * time.Second)
			if tc.sameSecond {
				admitted = start.Add(-500 * time.Millisecond)
			}
			batchProofAdmission(t, db, r, admitted)
			if tc.scenario == "allow" {
				batchProofFire(t, st, id, batchProofPayload(t, "allow", "PostToolUse", 0, nil), start.Add(-time.Millisecond), nil)
				r = batchProofRequest(t, st, id, r.RequestToken)
				batchProofAssert(t, st, db, id, r, false) // individual completion is insufficient
			}
			r = batchProofRequest(t, st, id, r.RequestToken)
			state := mustGetSpawn(t, st, id).State
			batchProofFire(t, st, id, batchProofPayload(t, tc.scenario, "PostToolBatch", 0, nil), start, nil)
			batchProofAssert(t, st, db, id, r, true)
			if got := mustGetSpawn(t, st, id).State; got != state {
				t.Errorf("batch state = %q; want unchanged %q", got, state)
			}
		})
	}
}

func TestBatchProofTwoCallsWaitForTheWholeBatch(t *testing.T) {
	for _, scenario := range []string{"batchaa", "batchad"} {
		t.Run(scenario, func(t *testing.T) {
			st, db, id := batchProofRow(t, scenario)
			first := batchProofRelay(t, st, id, batchProofPayload(t, scenario, "PermissionRequest", 0, nil), "allow", nil)
			start := first.AdmittedAt.Add(time.Millisecond)
			batchProofFire(t, st, id, batchProofPayload(t, scenario, "PostToolUse", 0, nil), start, nil)
			verdict := "allow"
			if scenario == "batchad" {
				verdict = "deny"
			}
			second := batchProofRelay(t, st, id, batchProofPayload(t, scenario, "PermissionRequest", 1, nil), verdict, func() {
				rows, err := st.PermissionRequestsForSpawn(id)
				if err != nil || len(rows) != 2 {
					t.Fatalf("second relay must still await an answer: %+v %v", rows, err)
				}
				for _, r := range rows {
					if r.RequestID != first.RequestID && !r.AwaitsAnswer() {
						t.Fatal("second relay no longer awaits an answer")
					}
					batchProofAssert(t, st, db, id, r, false)
				}
			})
			first, second = batchProofRequest(t, st, id, first.RequestToken), batchProofRequest(t, st, id, second.RequestToken)
			start = first.AdmittedAt
			if second.AdmittedAt.After(start) {
				start = second.AdmittedAt
			}
			start = start.Add(time.Millisecond)
			if scenario == "batchaa" {
				batchProofFire(t, st, id, batchProofPayload(t, scenario, "PostToolUse", 1, nil), start, nil)
			}
			batchProofFire(t, st, id, batchProofPayload(t, scenario, "PostToolBatch", 0, nil), start, nil)
			batchProofAssert(t, st, db, id, first, true)
			batchProofAssert(t, st, db, id, second, true)
		})
	}
}

func TestBatchProofSafetyBoundaries(t *testing.T) {
	for _, variant := range []string{"live relay", "unknown relay liveness", "request child", "callback child", "admitted at start", "admitted after start", "missing admission", "tool name", "command whitespace", "input value", "missing input key", "invalid input", "different launch", "different life", "different session", "not main eligible", "Codex row", "foreign gate", "new generation", "other spawn", "malformed calls"} {
		t.Run(variant, func(t *testing.T) {
			var opts []apitest.SpawnOption
			if variant == "Codex row" {
				opts = append(opts, apitest.WithAgent(store.AgentCodex))
			}
			st, db, id := batchProofRow(t, "allow", opts...)
			payload := batchProofPayload(t, "allow", "PermissionRequest", 0, nil)
			if variant == "request child" {
				payload = batchProofPayload(t, "allow", "PermissionRequest", 0, map[string]any{"agent_id": "child-batch-proof"})
			}
			r := batchProofRelay(t, st, id, payload, "allow", nil)
			start := time.UnixMilli(time.Now().Add(time.Second).UnixMilli())
			fields := map[string]any{}
			switch variant {
			case "admitted at start":
				batchProofAdmission(t, db, r, start)
			case "admitted after start":
				batchProofAdmission(t, db, r, start.Add(time.Millisecond))
			case "missing admission":
				fields["admitted_at"] = nil
			case "tool name":
				fields["tool_name"] = "Read"
			case "command whitespace":
				fields["tool_input"] = `{"command":"touch  /sandbox-tmp/hb2-ran-allow-0","description":"hb2 probe 0"}`
			case "input value":
				fields["tool_input"] = `{"command":"touch /sandbox-tmp/hb2-ran-allow-0","description":"changed"}`
			case "missing input key":
				fields["tool_input"] = `{"command":"touch /sandbox-tmp/hb2-ran-allow-0"}`
			case "invalid input":
				fields["tool_input"] = "{"
			case "different launch":
				fields["owner_launch_token"] = "previous-launch"
			case "different life":
				fields["owner_life_number"] = r.OwnerLifeNumber + 1
			case "different session":
				fields["owner_session_id"] = "previous-session"
			case "not main eligible":
				fields["main_turn_end_eligible"] = 0
			}
			if err := apitest.SetPermissionFacts(db, r.RequestID, func(m map[string]any) {
				for k, v := range fields {
					m[k] = v
				}
			}); err != nil {
				t.Fatal(err)
			}
			batch := batchProofPayload(t, "allow", "PostToolBatch", 0, nil)
			if variant == "callback child" {
				batch = batchProofPayload(t, "allow", "PostToolBatch", 0, map[string]any{"agent_id": "child-batch-proof"})
			} else if variant == "malformed calls" {
				batch = batchProofPayload(t, "allow", "PostToolBatch", 0, map[string]any{"tool_calls": "not an array"})
			}
			r = batchProofRequest(t, st, id, r.RequestToken)
			hookID := id
			if variant == "other spawn" {
				hookID = "other-batch-spawn"
				if _, err := apitest.SeedSpawn(db, hookID, store.StateWorking, "", "on", r.OwnerSessionID, false); err != nil {
					t.Fatal(err)
				}
			}
			fired := false
			batchProofFire(t, st, hookID, batch, start, func(hc *hook.HandleConfig) {
				if variant == "live relay" {
					hc.RelayHookGone = func(store.PermissionRow) bool { return false }
				}
				if variant == "unknown relay liveness" {
					hc.RelayHookGone = nil
				}
				if variant == "foreign gate" {
					p := foreignParent(t, st, id)
					hc.ParentPID, hc.ParentProc = func() int { return p.PID }, newParentProc(p)
				}
				if variant == "new generation" {
					hc.RelayHookGone = func(store.PermissionRow) bool {
						if !fired {
							fired = true
							batchProofFire(t, st, id, payloadWith(t, "user-prompt-submit.json", map[string]any{"session_id": r.OwnerSessionID, "transcript_path": "/x/" + r.OwnerSessionID + ".jsonl", "prompt_id": "7a241a52-2d65-45d2-9a24-91e93f2a20e5"}), start, nil)
						}
						return true
					}
				}
			})
			if variant == "new generation" && !fired {
				t.Fatal("generation injection did not run")
			}
			batchProofAssert(t, st, db, id, r, false)
		})
	}
}

func TestBatchProofParsedInputAndFallback(t *testing.T) {
	st, db, id := batchProofRow(t, "allow")
	r := batchProofRelay(t, st, id, batchProofPayload(t, "allow", "PermissionRequest", 0, nil), "allow", nil)
	// JSON key order/spacing must not matter. This is not command normalisation.
	if err := apitest.SetPermissionFacts(db, r.RequestID, func(m map[string]any) {
		m["tool_input"] = `{ "description": "hb2 probe 0", "command": "touch /sandbox-tmp/hb2-ran-allow-0" }`
		m["decision"], m["decided_at"], m["delivered_at"] = nil, nil, nil
		m["decision_origin"], m["response_state"] = nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	r = batchProofRequest(t, st, id, r.RequestToken)
	if !r.AwaitsAnswer() {
		t.Fatal("fixture must still await an answer")
	}
	batchProofFire(t, st, id, batchProofPayload(t, "allow", "PostToolBatch", 0, nil), time.Now().Add(time.Second), nil)
	batchProofAssert(t, st, db, id, r, true)
}

func batchProofCoveredEnv(t *testing.T) (*wakeEnv, store.PermissionRow) {
	t.Helper()
	e := newWakeEnv(t, store.StateWorking)
	e.fire(t, e.payload(t, "user-prompt-submit.json", map[string]any{"prompt": "work"}))
	request := batchProofPayload(t, "allow", "PermissionRequest", 0, map[string]any{"session_id": wakeSession, "transcript_path": "/x/" + wakeSession + ".jsonl"})
	r := batchProofRelay(t, e.st, e.id, request, "allow", nil)
	batchProofFire(t, e.st, e.id, batchProofPayload(t, "allow", "PostToolUse", 0, map[string]any{"session_id": wakeSession, "transcript_path": "/x/" + wakeSession + ".jsonl"}), time.Now(), nil)
	e.admitAs(t, "first", "first note", store.BusySendSteerTurn, true)
	e.admitAs(t, "second", "second note", store.BusySendSteerTurn, true)
	r = batchProofRequest(t, e.st, e.id, r.RequestToken)
	return e, r
}

func batchProofCoveredCallback(t *testing.T, e *wakeEnv, st hook.HookStore, logger *log.Logger) string {
	t.Helper()
	state := mustGetSpawn(t, e.st, e.id).State
	hc := hookConfig(envWith(e.id), e.parent)
	hc.Start = time.Now().Add(time.Second)
	hc.Now = func() time.Time { return hc.Start }
	hc.Self, hc.RelayHookGone = wakeHelper, func(store.PermissionRow) bool { return true }
	var stderr bytes.Buffer
	hc.Stderr = &stderr
	out := &wakeStderr{keep: -1}
	batch := batchProofPayload(t, "allow", "PostToolBatch", 0, map[string]any{"session_id": wakeSession, "transcript_path": "/x/" + wakeSession + ".jsonl"})
	if err := hook.Handle(context.Background(), bytes.NewReader(batch), out, st, hc, logger); err != nil || stderr.Len() != 0 {
		t.Fatalf("covered batch: %v, stderr %q", err, stderr.String())
	}
	if got := mustGetSpawn(t, e.st, e.id).State; got != state {
		t.Errorf("covered batch state = %q; want %q", got, state)
	}
	return steerContext(t, out.String())
}

func TestBatchProofCoveredSteerOrder(t *testing.T) {
	e, r := batchProofCoveredEnv(t)
	want := "[agent-director: message 1 of 2]\nfirst note\n\n[agent-director: message 2 of 2]\nsecond note"
	if got := batchProofCoveredCallback(t, e, e.st, newSilentLogger()); got != want {
		t.Errorf("steer = %q; want %q", got, want)
	}
	batchProofAssert(t, e.st, e.db, e.id, r, true)
}
