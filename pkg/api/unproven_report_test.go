package api_test

// unproven_report_test.go — b.146 step 2c's report (rule 4): get's
// unproven_requests, and proven_gone_at, proven_gone_how and unproven_since on
// get-permission and on every reported request; and a row read outside
// check_permission while a request is still open (b.at1). Fixture:
// pane_answer_fixture_test.go.

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// unprovenTokens is the request tokens of infos, in order.
func unprovenTokens(infos []api.PermissionRequestInfo) []string {
	out := []string{}
	for _, i := range infos {
		out = append(out, i.RequestToken)
	}
	return out
}

// assertOutstanding checks the seven wire fields, including exact nested
// requests in order. Reading JSON also lets the pre-feature revision go red
// on an assertion rather than a missing Go field/type.
func assertOutstanding(t *testing.T, row api.SpawnRow, subagent string, kinds ...string) {
	t.Helper()
	var prompts []map[string]json.RawMessage
	raw, _ := jsonField(t, row, "outstanding_prompts")
	if err := json.Unmarshal(raw, &prompts); err != nil || prompts == nil {
		t.Fatalf("outstanding_prompts = %s, %v; want a non-null array", raw, err)
	}
	if len(prompts) != len(kinds) || len(row.UnprovenRequests) != len(kinds) {
		t.Fatalf("outstanding_prompts = %s, unproven_requests = %s; want %d of each", raw, jsonOf(t, row.UnprovenRequests), len(kinds))
	}
	var agentID any
	if subagent != "" {
		agentID = subagent
	}
	for i, kind := range kinds {
		r := row.UnprovenRequests[i]
		want := map[string]any{
			"prompt_id": fmt.Sprintf("on:%d", r.RequestID), "kind": kind, "subagent_id": agentID,
			"tool_name": r.ToolName, "tool_input": r.ToolInput, "requested_at": r.RequestedAt, "request": r,
		}
		if got, expected := jsonOf(t, prompts[i]), jsonOf(t, want); got != expected {
			t.Errorf("outstanding_prompts[%d] = %s; want %s", i, got, expected)
		}
	}
}

// TestGetReportsUnprovenRequests (b.146 step 2c rule 4): with A acked, B open
// (its relay hook alive) and C acked and proven by its tool's PostToolUse, get
// lists A and B, oldest first, in unproven_requests (A with unproven_since its
// ack's instant, B with none: it still awaits an answer) and B alone in
// permission_requests, with the same facts in both lists (one judged read);
// get-permission gives C's proof (tool_ran, its instant,
// no unproven_since) and A's unproven_since; list's rows carry no
// unproven_requests. Once the row ends, every request is proven agent_gone and
// get lists none.
func TestGetReportsUnprovenRequests(t *testing.T) {
	t.Parallel()
	tokA, tokB, tokC := storefix.TestRequestTokenA, storefix.TestRequestTokenB, storefix.TestRequestTokenC
	p := newPAEnv(t)
	hookB := api.ProcessIdentity{PID: 54322, Starttime: relayEnvHook.Starttime, PIDNamespace: relayNS}
	p.pc.Set(hookB.PID, procfix.Alive(hookB.Starttime))
	p.seedRequest(t, tokB, "toolu_01B", hookB)
	p.seedRequest(t, tokC, "toolu_01C", relayEnvHook)
	r7Acked(t, p)
	if ok, err := p.st.DecideRelayRequest(p.r.ID, tokC, "allow", "", store.WriterProcessDecide, time.Time{}, store.DefaultLockWait); err != nil || !ok {
		t.Fatalf("decide C = %v, %v", ok, err)
	}
	if _, _, ok, err := p.st.AckRelayDecision(p.r.ID, tokC, p.now, store.DefaultLockWait, nil); err != nil || !ok {
		t.Fatalf("ack C = %v, %v", ok, err)
	}
	proof := toolRan("toolu_01C")
	proof.At = p.now.Add(time.Second)
	if n := p.prove(t, proof); n != 1 {
		t.Fatalf("C's PostToolUse proved %d; want C", n)
	}
	acked := p.now
	p.now = p.now.Add(time.Minute)

	row, err := api.Get(p.reads(), p.view(), p.r.ID)

	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got := unprovenTokens(row.UnprovenRequests); len(got) != 2 || got[0] != tokA || got[1] != tokB {
		t.Fatalf("unproven_requests = %v; want [A B]", got)
	}
	a, b := row.UnprovenRequests[0], row.UnprovenRequests[1]
	// b.5to: the acked A and open B survive; proven C does not.
	assertOutstanding(t, row, "", "answered_may_still_show", "open")
	if a.Delivery != api.DeliveryDelivered || a.UnprovenSince == nil || a.UnprovenSince.UnixMilli() != acked.UnixMilli() || a.ProvenGoneAt != nil {
		t.Errorf("unproven A = %s; want delivered, unproven_since its ack %v", jsonOf(t, a), acked)
	}
	if b.Delivery != api.DeliveryNotConfirmed || b.UnprovenSince != nil || b.ProvenGoneAt != nil || b.ProvenGoneHow != nil {
		t.Errorf("unproven B = %s; want not_confirmed, unproven_since null (it awaits an answer)", jsonOf(t, b))
	}
	if got := unprovenTokens(row.PermissionRequests); len(got) != 1 || got[0] != tokB {
		t.Errorf("permission_requests = %v; want [B], the open one", got)
	} else if open := jsonOf(t, row.PermissionRequests[0]); open != jsonOf(t, b) {
		t.Errorf("B in permission_requests = %s; want the same facts as in unproven_requests %s (one read)", open, jsonOf(t, b))
	}

	c, err := api.GetPermission(p.reads(), p.view(), api.GetPermissionParams{RequestToken: tokC})
	if err != nil || c.ProvenGoneAt == nil || c.ProvenGoneAt.UnixMilli() != proof.At.UnixMilli() || c.ProvenGoneHow == nil ||
		*c.ProvenGoneHow != store.ProvenGoneToolRan || c.UnprovenSince != nil {
		t.Errorf("get-permission C = %s, %v; want proven tool_ran at %v, unproven_since null", jsonOf(t, c), err, proof.At)
	}
	ga, err := api.GetPermission(p.reads(), p.view(), api.GetPermissionParams{RequestToken: tokA})
	if err != nil || ga.ProvenGoneAt != nil || ga.UnprovenSince == nil || ga.UnprovenSince.UnixMilli() != acked.UnixMilli() {
		t.Errorf("get-permission A = %s, %v; want unproven since %v", jsonOf(t, ga), err, acked)
	}

	listed, err := api.List(p.reads(), p.view(), api.ListParams{})
	if err != nil || len(listed.Spawns) != 1 {
		t.Fatalf("List = %+v, %v; want the one row", listed.Spawns, err)
	}
	var listRow map[string]json.RawMessage
	if err := json.Unmarshal([]byte(jsonOf(t, listed.Spawns[0])), &listRow); err != nil {
		t.Fatalf("unmarshal list row: %v", err)
	}
	if _, has := listRow["unproven_requests"]; has {
		t.Errorf("list row = %s; want no unproven_requests (get only)", jsonOf(t, listed.Spawns[0]))
	}
	if _, has := listRow["outstanding_prompts"]; has {
		t.Errorf("list row = %s; want no outstanding_prompts (get only)", jsonOf(t, listed.Spawns[0]))
	}

	r7End(t, p)
	ended, err := api.Get(p.reads(), p.view(), p.r.ID)
	if err != nil || ended.UnprovenRequests == nil || len(ended.UnprovenRequests) != 0 {
		t.Errorf("Get of the ended row = unproven_requests %v, %v; want []", ended.UnprovenRequests, err)
	}
	assertOutstanding(t, ended, "")
	for _, tok := range []string{tokA, tokB} {
		if pr := p.request(t, tok); pr.ProvenGoneHow != store.ProvenGoneAgentGone {
			t.Errorf("request %s after the row ended = proven_gone_how %q; want agent_gone", tok, pr.ProvenGoneHow)
		}
	}
}

// TestAskUserRowWithRequestOpen (b.at1): with a background subagent's request
// A open and not proven gone, the main agent's AskUserQuestion moves the row to
// ask_user; get then gives permission_requests [] and list a Light Row, while
// get's unproven_requests and get-permission still report A, undecided.
func TestAskUserRowWithRequestOpen(t *testing.T) {
	t.Parallel()
	tokA := storefix.TestRequestTokenA
	p := newSubagentPAEnv(t)
	pid, start, err := storefix.AgentHookParent(p.st, p.r.ID)
	if err != nil {
		t.Fatalf("AgentHookParent: %v", err)
	}
	gate := store.HookGate{Event: "PreToolUse", ParentPID: pid, ParentStart: start}
	if applied, err := p.st.ApplyHookTransition(p.r.ID, gate, store.StateAskUser, false, "PreToolUse", "", false); err != nil || !applied.Applied {
		t.Fatalf("AskUserQuestion's PreToolUse = %+v, %v; want applied", applied, err)
	}

	row, err := api.Get(p.reads(), p.view(), p.r.ID)

	if err != nil || row.State != store.StateAskUser {
		t.Fatalf("Get = state %q, %v; want ask_user", row.State, err)
	}
	if raw, _ := jsonField(t, row, "permission_requests"); string(raw) != "[]" {
		t.Errorf("get permission_requests = %s; want []", raw)
	}
	if got := unprovenTokens(row.UnprovenRequests); len(got) != 1 || got[0] != tokA {
		t.Errorf("get unproven_requests = %v; want [A]", got)
	}
	assertOutstanding(t, row, paSubagentID, "open")
	listed, err := api.List(p.reads(), p.view(), api.ListParams{})
	if err != nil || len(listed.Spawns) != 1 || listed.Spawns[0].InstanceID != p.r.ID || listed.Spawns[0].State != store.StateAskUser {
		t.Fatalf("List = %+v, %v; want the one row, ask_user", listed.Spawns, err)
	}
	apitest.CheckLightListRow(t, paJSON(t, listed.Spawns[0]))
	a, err := api.GetPermission(p.reads(), p.view(), api.GetPermissionParams{RequestToken: tokA})
	if err != nil || a.Decision != nil || a.ProvenGoneAt != nil {
		t.Errorf("get-permission A = %s, %v; want undecided, not proven gone", jsonOf(t, a), err)
	}
}

// b.5to: verdict/intent are not completed answers. Identity and the recorded
// input survive each kind change; AgentID needs no tracked subagent entry.
func TestOutstandingPromptAnswerKinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, agent, subagent string
		answer                r7Step
	}{
		{"acknowledged verdict", paAgents[0].name, "", func(t *testing.T, p *paEnv) {
			if _, _, ok, err := p.st.AckRelayDecision(p.r.ID, storefix.TestRequestTokenA, p.now, store.DefaultLockWait, nil); err != nil || !ok {
				t.Fatalf("AckRelayDecision = %v, %v", ok, err)
			}
		}},
		{"completed outside answer", paAgents[1].name, paSubagentID, r7Outside},
		{"completed sent answer", paAgents[1].name, "", func(t *testing.T, p *paEnv) {
			intent, ok, err := p.st.RecordPaneIntent(p.r.ID, storefix.TestRequestTokenA, "deny", p.self, func() time.Time { return p.now }, store.DefaultLockWait, nil)
			if err != nil || !ok {
				t.Fatalf("RecordPaneIntent = %v, %v", ok, err)
			}
			row, err := api.Get(p.reads(), p.view(), p.r.ID)
			if err != nil {
				t.Fatal(err)
			}
			assertOutstanding(t, row, "", "open")
			if ok, err := p.st.RecordPaneSent(p.r.ID, storefix.TestRequestTokenA, intent, store.DefaultLockWait); err != nil || !ok {
				t.Fatalf("RecordPaneSent = %v, %v", ok, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newPAEnvAgent(t, tc.agent, tc.subagent)
			read := func(kind string) {
				t.Helper()
				row, err := api.Get(p.reads(), p.view(), p.r.ID)
				if err != nil {
					t.Fatal(err)
				}
				if kind == "open" && row.State != store.StateCheckPermission {
					t.Fatalf("Get = state %q, %v; want check_permission", row.State, err)
				}
				assertOutstanding(t, row, tc.subagent, kind)
				pr := p.request(t, storefix.TestRequestTokenA)
				r := row.UnprovenRequests[0]
				if r.RequestID != pr.RequestID || r.RequestToken != pr.RequestToken || r.ToolInput != pr.ToolInput || r.ToolName != pr.ToolName || !r.RequestedAt.Equal(pr.CreatedAt) {
					t.Errorf("request fields = %s; want recorded request %+v", jsonOf(t, r), pr)
				}
				wantOpen := 0
				if kind == "open" {
					wantOpen = 1
				}
				if len(row.PermissionRequests) != wantOpen {
					t.Errorf("permission_requests = %s; want %d", jsonOf(t, row.PermissionRequests), wantOpen)
				}
			}
			read("open")
			if tc.name == "acknowledged verdict" {
				r7Decided(t, p)
				read("open")
			}
			tc.answer(t, p)
			read("answered_may_still_show")
		})
	}
}

// b.5to/SR-9.2: existing pre-v7 records need no new migration to appear.
// Raw terminal rows exclude retained records; request-free agents return [].
func TestOutstandingPromptLegacyAndEmptyRows(t *testing.T) {
	t.Parallel()
	e := newLegacyRelayEnv(t, 0)
	// This legacy request records no hook identity; observe it without a
	// liveness sweep of the decide fixture's unrecorded agent process.
	row, err := api.Get(e.reads(), api.RelayView{Now: func() time.Time { return e.now }, Window: time.Hour}, e.id)
	if err != nil {
		t.Fatal(err)
	}
	assertOutstanding(t, row, "", "open")
	for _, tc := range []struct {
		state, agent string
		request      bool
	}{
		{store.StateEnded, store.AgentClaude, true},
		{store.StateMissing, store.AgentCodex, true},
		{store.StateWaiting, store.AgentDroid, false},
		{store.StateWaiting, store.AgentOpenCode, false},
	} {
		t.Run(tc.state+"/"+tc.agent, func(t *testing.T) {
			t.Parallel()
			dbPath := filepath.Join(t.TempDir(), "state.db")
			id, err := apitest.SeedSpawn(dbPath, "", tc.state, "", "on", "", true, apitest.WithAgent(tc.agent), apitest.WithNoPane())
			if err != nil {
				t.Fatal(err)
			}
			if tc.request {
				if _, err := apitest.SeedPermissionRequest(dbPath, id, "Bash"); err != nil {
					t.Fatal(err)
				}
			}
			st := openDB(t, dbPath)
			row, err := api.Get(readStoreForTest(st), api.RelayView{}, id)
			if err != nil || row.State != tc.state {
				t.Fatalf("Get = state %q, %v; want %q", row.State, err, tc.state)
			}
			assertOutstanding(t, row, "")
		})
	}
}

// b.5to: while Cursor ships, its requests use the shared HoldsDialog rule.
func TestOutstandingPromptCursorCurrentLaunch(t *testing.T) {
	t.Parallel()
	p := newPAEnvAgent(t, store.AgentCursor, paSubagentID)
	// The synthetic binding prepares request facts, not a running gateway.
	view := api.RelayView{Now: func() time.Time { return p.now }, Window: time.Hour}
	row, err := api.Get(p.reads(), view, p.r.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertOutstanding(t, row, paSubagentID, "open")
	pr := p.request(t, storefix.TestRequestTokenA)
	if err := apitest.SetPermissionFacts(p.dbPath, pr.RequestID, apitest.PermissionOwner("earlier-launch", pr.OwnerPermissionEpoch)); err != nil {
		t.Fatal(err)
	}
	row, err = api.Get(p.reads(), view, p.r.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertOutstanding(t, row, "")
}
