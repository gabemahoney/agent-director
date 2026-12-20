package hook_test

// request_proof_test.go — b.146 step 2c through Handle on a real store: which
// hooks of a relayed row's own agent prove its permission requests' dialogs
// gone (a PostToolUse or PostToolUseFailure by tool_use_id, the main agent's
// Stop or idle prompt started after the request, the asking subagent's
// SubagentStop; b.wbs) and which do not, and the row's release once a request
// answered at the pane is proven gone (b.omt).
// The store's rules are internal/store/request_proof_test.go's.

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// proofUseID is the tool_use_id of the request the proof tests record.
const proofUseID = "toolu_01PROOF"

// payloadWith is fixture with fields set (a nil value removes the field).
func payloadWith(t *testing.T, fixture string, fields map[string]any) []byte {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal(readPayloadFixture(t, fixture), &p); err != nil {
		t.Fatalf("parse %s: %v", fixture, err)
	}
	for k, v := range fields {
		if v == nil {
			delete(p, k)
			continue
		}
		p[k] = v
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

// TestHookProvesRequestsGone (b.146 step 2c rule 1): on a relayed row, the
// agent's PostToolUse or PostToolUseFailure carrying a request's tool_use_id
// proves it gone (tool_ran), a subagent's request included, whatever
// agent-director's records say (here its relay hook may still answer, so it is
// not closed); the main agent's Stop or idle-prompt Notification proves every
// request with no agent_id recorded before it started (turn_end;
// b.omt), one recorded before v7 included; a subagent's SubagentStop proves
// its own requests recorded before it started, allowed or denied
// (turn_end; b.wbs: Claude's PermissionRequest carries no tool_use_id, so
// nothing else proves them before the agent ends). Another tool_use_id, a
// PreToolUse, a hook that came before the request, a
// subagent's request at the end of the main turn, a subagent's idle prompt or
// a teammate's Stop (an agent_id), a SubagentStop after another agent's
// request, another Notification, a relay-off hook or another process's hook
// proves nothing.
func TestHookProvesRequestsGone(t *testing.T) {
	const subagent = "a5b92f0e7d3c6184"
	post := func(fixture, id string) func(t *testing.T) []byte {
		return func(t *testing.T) []byte { return payloadWith(t, fixture, map[string]any{"tool_use_id": id}) }
	}
	stop := func(t *testing.T) []byte { return readPayloadFixture(t, "stop.json") }
	stopFailure := func(t *testing.T) []byte { return readPayloadFixture(t, "stop-failure.json") }
	notify := func(ntype, agentID string) func(t *testing.T) []byte {
		return func(t *testing.T) []byte { return notificationPayload(t, ntype, agentID) }
	}
	subagentStop := func(agentID string) func(t *testing.T) []byte {
		return func(t *testing.T) []byte {
			return payloadWith(t, "subagent-stop.json", map[string]any{"agent_id": agentID})
		}
	}
	cases := []struct {
		name     string
		request  string // "main", "subagent" or "pre-v7"
		useID    bool   // the request carries proofUseID; a real Claude request carries none (b.wbs)
		decision string // "allow" or "deny": decided and delivered before the hook; "" undecided
		payload  func(t *testing.T) []byte
		first    bool // the hook fires before the request is recorded
		relayOff bool
		foreign  bool
		want     string // proven_gone_how; "" unproven
	}{
		{name: "PostToolUse, its tool_use_id", request: "main", useID: true, payload: post("post-tool-use.json", proofUseID), want: store.ProvenGoneToolRan},
		{name: "PostToolUseFailure, its tool_use_id", request: "main", useID: true, payload: post("post-tool-use-failure.json", proofUseID),
			want: store.ProvenGoneToolRan},
		{name: "PostToolUse, a subagent's request, its tool_use_id", request: "subagent", useID: true, payload: post("post-tool-use.json", proofUseID),
			want: store.ProvenGoneToolRan},
		{name: "PostToolUse, another tool_use_id", request: "main", useID: true, payload: post("post-tool-use.json", "toolu_01OTHER")},
		{name: "PreToolUse, its tool_use_id", request: "main", useID: true, payload: post("pre-tool-use-bash.json", proofUseID)},
		{name: "Stop after a main-agent request", request: "main", payload: stop, want: store.ProvenGoneTurnEnd},
		// b.zcv: failed main turns prove earlier main requests gone; child failures prove none.
		{name: "StopFailure after a main-agent request", request: "main", payload: stopFailure, want: store.ProvenGoneTurnEnd},
		{name: "StopFailure before a main-agent request", request: "main", payload: stopFailure, first: true},
		{name: "StopFailure after a subagent's request", request: "subagent", payload: stopFailure},
		{name: "StopFailure from another process", request: "main", payload: stopFailure, foreign: true},
		{name: "StopFailure, relay off", request: "main", payload: stopFailure, relayOff: true},
		{name: "child StopFailure after a main-agent request", request: "main", payload: func(t *testing.T) []byte {
			return payloadWith(t, "stop-failure.json", map[string]any{"agent_id": subagent})
		}},
		{name: "child StopFailure after its own request", request: "subagent", payload: func(t *testing.T) []byte {
			return payloadWith(t, "stop-failure.json", map[string]any{"agent_id": subagent})
		}},
		{name: "idle prompt after a main-agent request", request: "main", payload: notify("idle_prompt", ""), want: store.ProvenGoneTurnEnd},
		{name: "Stop after a request recorded before v7", request: "pre-v7", payload: stop, want: store.ProvenGoneTurnEnd},
		{name: "idle prompt after a request recorded before v7", request: "pre-v7", payload: notify("idle_prompt", ""),
			want: store.ProvenGoneTurnEnd},
		{name: "Stop before a main-agent request", request: "main", payload: stop, first: true},
		{name: "idle prompt before a main-agent request", request: "main", payload: notify("idle_prompt", ""), first: true},
		{name: "Stop after a subagent's request", request: "subagent", payload: stop},
		{name: "idle prompt after a subagent's request", request: "subagent", payload: notify("idle_prompt", "")},
		{name: "a subagent's idle prompt after a main-agent request", request: "main", payload: notify("idle_prompt", subagent)},
		{name: "a teammate's Stop after a main-agent request", request: "main", payload: func(t *testing.T) []byte {
			return payloadWith(t, "stop.json", map[string]any{"agent_id": subagent})
		}},
		{name: "SubagentStop after its subagent's allowed request", request: "subagent", decision: "allow", payload: subagentStop(subagent),
			want: store.ProvenGoneTurnEnd},
		{name: "SubagentStop after its subagent's denied request", request: "subagent", decision: "deny", payload: subagentStop(subagent),
			want: store.ProvenGoneTurnEnd},
		{name: "another subagent's SubagentStop after a subagent's request", request: "subagent", decision: "allow",
			payload: subagentStop("a3f9c2e81b7d4056")},
		{name: "SubagentStop after a main-agent request", request: "main", decision: "allow", payload: subagentStop(subagent)},
		{name: "SubagentStop before its subagent's request", request: "subagent", decision: "allow", payload: subagentStop(subagent), first: true},
		{name: "SubagentStop from another process", request: "subagent", decision: "allow", payload: subagentStop(subagent), foreign: true},
		{name: "permission_prompt Notification after a main-agent request", request: "main", payload: notify("permission_prompt", "")},
		{name: "Stop, relay off", request: "main", payload: stop, relayOff: true},
		{name: "PostToolUse, relay off", request: "main", useID: true, payload: post("post-tool-use.json", proofUseID), relayOff: true},
		{name: "Stop from another process", request: "main", payload: stop, foreign: true},
		{name: "PostToolUse from another process", request: "main", useID: true, payload: post("post-tool-use.json", proofUseID), foreign: true},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := "request-proof-" + strconv.Itoa(i)
			st, _ := seedAgentRow(t, id, store.StateWorking)
			record := func() {
				if tc.request == "pre-v7" {
					storefix.SeedOpenPermissionRequests(t, st, id, []string{storefix.TestRequestTokenA})
					return
				}
				req := store.RelayRequest{RequestToken: storefix.TestRequestTokenA, ToolName: "Bash", ToolInput: `{}`,
					Hook: relayHookSelf, SettledAt: time.Now().Add(time.Hour)}
				if tc.useID {
					req.ToolUseID = proofUseID
				}
				if tc.request == "subagent" {
					req.AgentID = subagent
				}
				storefix.SeedRelayRequest(t, st, id, req)
				if tc.decision != "" {
					decideOnly(t, st, id, tc.decision)
					if _, _, ok, err := st.AckRelayDecision(id, storefix.TestRequestTokenA, time.Now(), store.DefaultLockWait, nil); err != nil || !ok {
						t.Fatalf("ack %s = %v, %v", tc.decision, ok, err)
					}
				}
			}
			parent := agentParent(t, st, id)
			if tc.foreign {
				parent = foreignParent(t, st, id)
			}
			env := envWith(id)
			if tc.relayOff {
				env = envHook(id, "")
			}
			hc := hookConfig(env, parent)
			hc.RelayHookGone = func(store.PermissionRow) bool { return false } // its relay hook may still answer
			if !tc.first {
				record()
				hc.Start = onlyRequest(t, st, id).CreatedAt.Add(time.Second)
			}

			ssgHandleWith(t, st, hc, string(tc.payload(t)), newSilentLogger())

			if tc.first {
				record()
			}
			pr := onlyRequest(t, st, id)
			if pr.ProvenGoneHow != tc.want {
				t.Fatalf("proven_gone_how = %q; want %q", pr.ProvenGoneHow, tc.want)
			}
			if tc.want == "" {
				if pr.ProvenGone() {
					t.Errorf("proven_gone_at = %v; want unproven", pr.ProvenGoneAt)
				}
				return
			}
			if at := hc.Now(); pr.ProvenGoneAt.UnixMilli() != at.UnixMilli() {
				t.Errorf("proven_gone_at = %v; want the hook's clock %v", pr.ProvenGoneAt, at)
			}
			if pr.PaneAnswer != store.PaneAnswerNone || pr.Decision != tc.decision {
				t.Errorf("request = pane_answer %q, decision %q; want it as recorded (the proof closes nothing)", pr.PaneAnswer, pr.Decision)
			}
		})
	}
}

// TestTurnEndReleasesARequestAnsweredAtThePane (b.omt): main-agent request A,
// answered at the pane outside agent-director (no ack, no pane answer on
// record), stays open, but a Stop or idle prompt that started a second after
// it proves it gone, the row leaves check_permission and the next move to
// working applies. A subagent's request is not proven and keeps holding; nor
// is one recorded after a slow idle prompt started.
func TestTurnEndReleasesARequestAnsweredAtThePane(t *testing.T) {
	const subagent = "a5b92f0e7d3c6184"
	stop := readPayloadFixture(t, "stop.json")
	idle := notificationPayload(t, "idle_prompt", "")
	prompt := readPayloadFixture(t, "user-prompt-submit.json")
	cases := []struct {
		name     string
		agentID  string // A's agent_id
		turnEnd  []byte
		slow     bool   // the turn end started before A was recorded
		afterEnd string // the row's state after the turn end
		next     []byte // the next hook, a move to working
		want     string // the row's state after it
		proven   bool
	}{
		{"Stop, then UserPromptSubmit", "", stop, false, store.StateWaiting, prompt, store.StateWorking, true},
		{"Stop, then PreToolUse", "", stop, false, store.StateWaiting, readPayloadFixture(t, "pre-tool-use-bash.json"),
			store.StateWorking, true},
		{"idle prompt, then UserPromptSubmit", "", idle, false, store.StateWaiting, prompt, store.StateWorking, true},
		{"a subagent's request: Stop, then UserPromptSubmit", subagent, stop, false, store.StateWaiting, prompt, store.StateWaiting, false},
		{"a slow idle prompt started before A, then a subagent's PreToolUse", "", idle, true, store.StateCheckPermission,
			readPayloadFixture(t, "pre-tool-use-subagent.json"), store.StateCheckPermission, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := "omt-pane-answered-" + string(rune('a'+i))
			st, _ := seedAgentRow(t, id, store.StateWorking, apitest.WithRelayMode("on"))
			fire := func(payload []byte, start time.Time) {
				hc := hookConfig(envWith(id), agentParent(t, st, id))
				hc.Start = start
				ssgHandleWith(t, st, hc, string(payload), newSilentLogger())
			}
			slowStart := time.Now()
			storefix.SeedRelayRequest(t, st, id, store.RelayRequest{RequestToken: storefix.TestRequestTokenA, ToolName: "Bash",
				ToolInput: `{}`, ToolUseID: proofUseID, AgentID: tc.agentID, Hook: relayHookSelf, SettledAt: time.Now().Add(time.Hour)})
			start := onlyRequest(t, st, id).CreatedAt.Add(time.Second)
			if tc.slow {
				start = slowStart
			}

			fire(tc.turnEnd, start)

			if got := mustGetSpawn(t, st, id).State; got != tc.afterEnd {
				t.Fatalf("state after the turn end = %q; want %q", got, tc.afterEnd)
			}
			if pr := onlyRequest(t, st, id); pr.ProvenGone() != tc.proven || !pr.AwaitsAnswer() {
				t.Errorf("request A = proven %v (%q), awaits an answer %v; want proven %v, still awaiting",
					pr.ProvenGone(), pr.ProvenGoneHow, pr.AwaitsAnswer(), tc.proven)
			}

			fire(tc.next, time.Time{})

			if got := mustGetSpawn(t, st, id).State; got != tc.want {
				t.Errorf("state after the next move to working = %q; want %q", got, tc.want)
			}
		})
	}
}

// b.n2z: all turn-end classifications use Start's strict millisecond cut,
// even when Now is much later; a child's end proves only its own requests.
func TestHookTurnEndSameSecondAdmission(t *testing.T) {
	const child = "a5b92f0e7d3c6184"
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, agent, fixture, child string
	}{
		{"Stop", store.AgentClaude, "stop.json", ""},
		{"idle prompt", store.AgentClaude, "", ""},
		{"StopFailure", store.AgentClaude, "stop-failure.json", ""},
		{"Interrupt", store.AgentCodex, "codex/interrupt.json", ""},
		{"SubagentStop", store.AgentClaude, "subagent-stop.json", child},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "same-second-" + uuid.NewString()
			st, path := seedAgentRow(t, id, store.StateWorking, apitest.WithAgent(tc.agent), apitest.WithRelayMode("on"))
			type requestCase struct {
				agent string
				ms    int
				want  bool
			}
			requests := []requestCase{
				{tc.child, 100, true},
				{tc.child, 200, false},
				{tc.child, 300, false},
				{"another-child", 100, false},
			}
			if tc.child != "" {
				requests = append(requests, requestCase{"", 100, false})
			}
			tokens := make([]string, len(requests))
			for i, req := range requests {
				tokens[i] = uuid.NewString()
				storefix.SeedRelayRequest(t, st, id, store.RelayRequest{RequestToken: tokens[i], ToolName: "Bash",
					ToolInput: `{}`, AgentID: req.agent, Hook: relayHookSelf, SettledAt: base.Add(2 * time.Hour)})
				pr, err := st.GetPermissionRequest(id, tokens[i])
				if err != nil {
					t.Fatal(err)
				}
				if err := apitest.SetPermissionFacts(path, pr.RequestID,
					apitest.PermissionTimes(base, base.Add(time.Duration(req.ms)*time.Millisecond), pr.SettledAt,
						pr.HookGoneAt, pr.FallbackAt, pr.FallbackBasis)); err != nil {
					t.Fatal(err)
				}
			}
			hc := hookConfig(envWith(id), cxRelayParent(t, st, id, tc.agent))
			hc.Start = base.Add(200 * time.Millisecond)
			hookClock(t, hc).Advance(base.Add(2 * time.Second).Sub(hc.Now()))
			hc.RelayHookGone = func(store.PermissionRow) bool { return false }
			var payload []byte
			if tc.fixture == "" {
				payload = notificationPayload(t, "idle_prompt", "")
			} else {
				payload = payloadWith(t, tc.fixture, map[string]any{"agent_id": nil})
				if tc.child != "" {
					payload = payloadWith(t, tc.fixture, map[string]any{"agent_id": tc.child})
				}
			}
			before := len(readTrailLines(t, trailFile()))
			if out := ssgHandleWith(t, st, hc, string(payload), newSilentLogger()); out != "" {
				t.Fatalf("turn-end stdout = %q; want empty", out)
			}
			if tc.fixture == "stop.json" {
				assertStr(t, hookFiredAt(t, before), "upsert_outcome", string(store.UpsertUpdated))
			}
			rows, err := st.PermissionRequestsForSpawn(id)
			if err != nil || len(rows) != len(requests) {
				t.Fatalf("request count = %d, %v; want %d", len(rows), err, len(requests))
			}
			proven := 0
			for i, token := range tokens {
				pr, err := st.GetPermissionRequest(id, token)
				if err != nil {
					t.Fatal(err)
				}
				wantHow := ""
				if requests[i].want {
					wantHow = store.ProvenGoneTurnEnd
				}
				if pr.ProvenGone() {
					proven++
				}
				if pr.ProvenGone() != requests[i].want || pr.ProvenGoneHow != wantHow {
					t.Errorf("request %d (agent %q, +%d ms) proof = %v/%q; want %v/%q", i, requests[i].agent,
						requests[i].ms, pr.ProvenGone(), pr.ProvenGoneHow, requests[i].want, wantHow)
				}
				if pr.ProvenGone() && !pr.ProvenGoneAt.Equal(hc.Now()) {
					t.Errorf("proof timestamp = %v; want Now %v", pr.ProvenGoneAt, hc.Now())
				}
			}
			if proven != 1 {
				t.Errorf("proven request count = %d; want 1", proven)
			}
		})
	}
}
