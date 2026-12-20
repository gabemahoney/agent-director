package hook_test

// Subagent capture on a relay-on row (b.xjn; SRD SR-13, SR-3.3): an Agent
// PreToolUse or PostToolUse still makes the relay proofs it made before (a
// PostToolUse proves its request's dialog gone, a PreToolUse proves nothing),
// and the entry transaction runs after the applied row write, the proofs
// unmoved ahead of it. The store's own rules are internal/store's and the
// relay-off wiring is hook_subagent_records_test.go's.

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// offPrompt is a local read assertion, not a seed: every record below is
// created by Handle. An absent feature table means no recorded prompts.
type offPrompt struct {
	ID               int64
	Launch, Agent    sql.NullString
	Tool, Input      string
	MainTurnEligible bool
	Created          time.Time
}

func readOffPrompts(t *testing.T, path, id string) []offPrompt {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var exists bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE name = 'relay_off_prompts')`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		return nil
	}
	rows, err := db.Query(`SELECT record_id, launch_token, agent_id, tool_name, tool_input,
 main_turn_end_eligible, created_at FROM relay_off_prompts WHERE instance_id = ? ORDER BY record_id`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var records []offPrompt
	for rows.Next() {
		var p offPrompt
		if err := rows.Scan(&p.ID, &p.Launch, &p.Agent, &p.Tool, &p.Input, &p.MainTurnEligible, &p.Created); err != nil {
			t.Fatal(err)
		}
		records = append(records, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

func assertOffPrompts(t *testing.T, path, id string, want []offPrompt) {
	t.Helper()
	if got := readOffPrompts(t, path, id); !reflect.DeepEqual(got, want) {
		t.Fatalf("relay-off records = %+v; want %+v", got, want)
	}
}

// The store calls the order test tells apart.
const (
	callProve    = "prove requests gone"
	callToolRan  = "close tool-ran requests"
	callRowWrite = "row write"
	callEntryTx  = "entry transaction"
)

// orderStore is a real store that records, in order, the calls a hook makes of
// the relay proofs, the ordinary row write and the entry transaction.
type orderStore struct {
	*store.Store
	calls *[]string
	// readErr, when set, is what the skip read of a main-agent Stop returns.
	readErr error
}

func (o orderStore) note(call string) { *o.calls = append(*o.calls, call) }

func (o orderStore) ProveRequestsGone(instanceID string, gate store.HookGate, proof store.RequestProof) (int64, error) {
	o.note(callProve)
	return o.Store.ProveRequestsGone(instanceID, gate, proof)
}

func (o orderStore) CloseToolRanRequests(instanceID string, gate store.HookGate, toolUseID string, at time.Time, gone func(store.PermissionRow) bool) ([]string, error) {
	o.note(callToolRan)
	return o.Store.CloseToolRanRequests(instanceID, gate, toolUseID, at, gone)
}

func (o orderStore) ApplyHookTransitionResult(instanceID string, gate store.HookGate, newState string, softRefresh bool, triggeringEventName, jsonlPath string, jsonlPresent bool) (store.UpsertOutcome, store.HookApplied, error) {
	o.note(callRowWrite)
	return o.Store.ApplyHookTransitionResult(instanceID, gate, newState, softRefresh, triggeringEventName, jsonlPath, jsonlPresent)
}

func (o orderStore) ApplySubagentAfterWrite(instanceID string, gate store.HookGate, w store.SubagentAfterWrite) error {
	o.note(callEntryTx)
	return o.Store.ApplySubagentAfterWrite(instanceID, gate, w)
}

func (o orderStore) SubagentTurnEndHasWork(instanceID string, te store.SubagentTurnEnd) (bool, error) {
	if o.readErr != nil {
		return false, o.readErr
	}
	return o.Store.SubagentTurnEndHasWork(instanceID, te)
}

// TestSubagentRelayOnRowKeepsItsProofsAndOrder: on a relay-on row with one open
// relayed request for the launch's tool_use_id, an Agent PostToolUse proves the
// request gone by tool_ran and leaves it otherwise as recorded, an Agent
// PreToolUse proves nothing, and each opens or fills its entry after its row
// write. Another process's hook, which the gate refuses, writes nothing and
// runs no entry transaction.
func TestSubagentRelayOnRowKeepsItsProofsAndOrder(t *testing.T) {
	cases := []struct {
		name      string
		fixture   string
		foreign   bool
		wantCalls []string
		proven    string // proven_gone_how of the request; "" unproven
		check     func(t *testing.T, r *subRow, ms int64)
	}{
		{name: "PostToolUse(Agent)", fixture: fxResult,
			wantCalls: []string{callProve, callToolRan, callRowWrite, callEntryTx}, proven: store.ProvenGoneToolRan,
			check: func(t *testing.T, r *subRow, ms int64) {
				assertEntries(t, r, filled(r, subAgentID, subType, subLaunchDesc, subModel, subToolUseID, ms))
			}},
		{name: "PreToolUse(Agent)", fixture: fxRequest,
			wantCalls: []string{callRowWrite, callEntryTx},
			check: func(t *testing.T, r *subRow, ms int64) {
				assertLaunches(t, r, wantLaunch{subToolUseID, subType, ms})
			}},
		{name: "PostToolUse(Agent) from another process", fixture: fxResult, foreign: true,
			wantCalls: []string{callProve, callToolRan, callRowWrite}, // the gated store refuses each; no entry transaction follows
			check: func(t *testing.T, r *subRow, _ int64) {
				assertEntries(t, r)
			}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := "subagent-relay-" + string(rune('a'+i))
			r := newSubRow(t, id, apitest.WithRelayMode("on"))
			storefix.SeedRelayRequest(t, r.st, id, store.RelayRequest{RequestToken: storefix.TestRequestTokenA, ToolName: "Agent",
				ToolInput: `{}`, ToolUseID: subToolUseID, Hook: relayHookSelf, SettledAt: time.Now().Add(time.Hour)})
			parent := agentParent(t, r.st, id)
			if tc.foreign {
				parent = foreignParent(t, r.st, id)
			}
			hc := hookConfig(envWith(id), parent)
			hc.RelayHookGone = func(store.PermissionRow) bool { return false } // its relay hook may still answer
			hc.Start = time.UnixMilli(at(1))
			hookClock(t, hc).Advance(hc.Start.Sub(hc.Now()))
			var calls []string

			out := ssgHandleWith(t, orderStore{Store: r.st, calls: &calls}, hc, string(variant(t, tc.fixture)), newSilentLogger())

			if out != "" {
				t.Errorf("stdout = %q; want empty", out)
			}
			if got, want := strings.Join(calls, ", "), strings.Join(tc.wantCalls, ", "); got != want {
				t.Errorf("calls = [%s]; want [%s]", got, want)
			}
			pr := onlyRequest(t, r.st, id)
			if pr.ProvenGoneHow != tc.proven {
				t.Errorf("proven_gone_how = %q; want %q", pr.ProvenGoneHow, tc.proven)
			}
			if tc.proven != "" && pr.ProvenGoneAt.UnixMilli() != hc.Now().UnixMilli() {
				t.Errorf("proven_gone_at = %v; want the hook's clock %v", pr.ProvenGoneAt, hc.Now())
			}
			if pr.PaneAnswer != store.PaneAnswerNone || pr.Decision != "" {
				t.Errorf("request = pane_answer %q, decision %q; want it as recorded (the proof closes nothing)", pr.PaneAnswer, pr.Decision)
			}
			tc.check(t, r, at(1))
		})
	}
}

// TestSubagentMainStopSkipsEntryTransaction (SR-12.2): a main-agent Stop whose
// skip read finds nothing to change runs no entry transaction, and one that can
// change something runs it. A failing skip read logs one line and changes
// nothing, the hook still exiting 0 with empty stdout.
func TestSubagentMainStopSkipsEntryTransaction(t *testing.T) {
	const listedAt, pastGraceAt = 1, 6000
	cases := []struct {
		name     string
		seed     bool // a Stop listing a background subagent runs first, at at(listedAt)
		stop     []byte
		stopAtMs int64
		readErr  error
		wantTx   bool
		want     func(r *subRow) []wantEntry // the entries after the Stop under test
		wantLog  string                      // "" is no log line
	}{
		{name: "nothing to change: an empty snapshot and no entries", stop: mainStop(t), stopAtMs: at(listedAt),
			want: func(*subRow) []wantEntry { return nil }},
		{name: "no snapshot", stop: variant(t, fxMainStop, delKey("background_tasks")), stopAtMs: at(listedAt),
			want: func(*subRow) []wantEntry { return nil }},
		{name: "a listed subagent", stop: variant(t, fxMainStop), stopAtMs: at(listedAt), wantTx: true,
			want: func(*subRow) []wantEntry { return []wantEntry{listedRecord(subAgentID, subType, at(listedAt))} }},
		{name: "a background record within the grace", seed: true, stop: mainStop(t), stopAtMs: at(listedAt) + 1000,
			want: func(*subRow) []wantEntry { return []wantEntry{listedRecord(subAgentID, subType, at(listedAt))} }},
		{name: "a background record past the grace", seed: true, stop: mainStop(t), stopAtMs: at(listedAt) + pastGraceAt, wantTx: true,
			want: func(*subRow) []wantEntry {
				return []wantEntry{listedRecord(subAgentID, subType, at(listedAt)).lostAbsent(at(listedAt) + pastGraceAt)}
			}},
		{name: "the skip read fails", seed: true, stop: mainStop(t), stopAtMs: at(listedAt) + pastGraceAt,
			readErr: errors.New("read failed"), wantLog: "turn-end read",
			want: func(*subRow) []wantEntry { return []wantEntry{listedRecord(subAgentID, subType, at(listedAt))} }},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newSubRow(t, "subagent-skip-"+string(rune('a'+i)))
			if tc.seed {
				r.fire(variant(t, fxMainStop), at(listedAt))
				assertEntries(t, r, listedRecord(subAgentID, subType, at(listedAt)))
			}
			hc := hookConfig(envHook(r.id, ""), agentParent(t, r.st, r.id))
			hc.Start = time.UnixMilli(tc.stopAtMs)
			hookClock(t, hc).Advance(hc.Start.Sub(hc.Now()))
			var calls []string
			var logBuf bytes.Buffer

			out := ssgHandleWith(t, orderStore{Store: r.st, calls: &calls, readErr: tc.readErr}, hc, string(tc.stop), log.New(&logBuf, "", 0))

			if out != "" {
				t.Errorf("stdout = %q; want empty", out)
			}
			ran := false
			for _, c := range calls {
				ran = ran || c == callEntryTx
			}
			if ran != tc.wantTx {
				t.Errorf("calls = [%s]; entry transaction ran = %v, want %v", strings.Join(calls, ", "), ran, tc.wantTx)
			}
			if tc.wantLog == "" && logBuf.Len() != 0 {
				t.Errorf("log = %q; want none", logBuf.String())
			}
			if tc.wantLog != "" && (!strings.Contains(logBuf.String(), tc.wantLog) || strings.Count(logBuf.String(), "\n") != 1) {
				t.Errorf("log = %q; want one line with %q", logBuf.String(), tc.wantLog)
			}
			assertEntries(t, r, tc.want(r)...)
		})
	}
}

var _ hook.HookStore = orderStore{}

// CSCB b.92q / b.5to: a Native Subagent's prompt outlives the main turn.
// Claude's SubagentStop proves it gone; Codex keeps it until the agent ends.
func TestOutstandingPromptSubagentRelayLifecycle(t *testing.T) {
	// Serial: hook fixtures share the package's trail destination.
	for _, agent := range []string{store.AgentClaude, store.AgentCodex} {
		t.Run(agent, func(t *testing.T) {
			id := "outstanding-subagent-" + agent
			st, dbPath := cxRelayRow(t, id, agent, store.StateWorking)
			parent := cxRelayParent(t, st, id, agent)
			hc := relayHC(id, parent, 10*time.Second)
			hc.Agent = agent
			// No process checker: this case observes hook lifecycle facts, not
			// liveness recovery of the fixture's synthetic pane process.
			view := api.RelayView{Now: hc.Now, Window: time.Hour}
			subagent, stopFixture := subAgentID, "stop.json"
			requestPayload := payloadWith(t, "permission-request.json", map[string]any{"agent_id": subagent})
			substopPayload := payloadWith(t, "subagent-stop.json", map[string]any{"agent_id": subagent})
			if agent == store.AgentCodex {
				subagent, stopFixture = cxSubagentID, "codex/interrupt.json"
				requestPayload = readPayloadFixture(t, "codex/permission-request-subagent.json")
				substopPayload = readPayloadFixture(t, "codex/subagent-stop.json")
			}
			mainStopPayload := readPayloadFixture(t, stopFixture)
			var main struct {
				SessionID string `json:"session_id"`
			}
			if err := json.Unmarshal(mainStopPayload, &main); err != nil || main.SessionID == "" {
				t.Fatalf("main hook session = %q, %v; want a parent session", main.SessionID, err)
			}
			// The subagent hook cannot adopt its parent's session. Record that
			// session before admission so the main Stop cannot replace its owner.
			apitest.SeedSessionID(t, dbPath, id, main.SessionID)
			// A main request shares the lifecycle: the main turn must remove only it.
			storefix.SeedRelayRequest(t, st, id, store.RelayRequest{RequestToken: storefix.TestRequestTokenB,
				ToolName: "Bash", ToolInput: `{}`, Hook: relayHookSelf, SettledAt: hc.Now().Add(time.Hour)})
			var request store.PermissionRow
			assertPrompt := func(state, kind string) {
				t.Helper()
				row, err := api.Get(st, view, id)
				if err != nil || row.State != state {
					t.Fatalf("Get = state %q, %v; want %q", row.State, err, state)
				}
				encoded, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				var wire map[string]json.RawMessage
				if err := json.Unmarshal(encoded, &wire); err != nil {
					t.Fatal(err)
				}
				var prompts []map[string]any
				if err := json.Unmarshal(wire["outstanding_prompts"], &prompts); err != nil || prompts == nil {
					t.Fatalf("outstanding_prompts = %s, %v; want a non-null array", wire["outstanding_prompts"], err)
				}
				if kind == "" {
					if len(prompts) != 0 || len(row.UnprovenRequests) != 0 {
						t.Fatalf("after proof: outstanding = %v, unproven = %v; want []", prompts, row.UnprovenRequests)
					}
					return
				}
				if len(prompts) != 1 || len(row.UnprovenRequests) != 1 || row.UnprovenRequests[0].RequestToken != request.RequestToken {
					t.Fatalf("outstanding = %v, unproven = %v; want only subagent request %s", prompts, row.UnprovenRequests, request.RequestToken)
				}
				wantBytes, err := json.Marshal(map[string]any{
					"prompt_id": fmt.Sprintf("on:%d", request.RequestID), "kind": kind, "subagent_id": subagent,
					"tool_name": request.ToolName, "tool_input": request.ToolInput, "requested_at": request.CreatedAt,
					"request": row.UnprovenRequests[0],
				})
				if err != nil {
					t.Fatal(err)
				}
				var want map[string]any
				if err := json.Unmarshal(wantBytes, &want); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(prompts[0], want) {
					t.Errorf("outstanding = %v; want %v", prompts[0], want)
				}
				if len(row.PermissionRequests) != 0 {
					t.Errorf("waiting permission_requests = %+v; want []", row.PermissionRequests)
				}
			}
			fire := func(payload []byte) {
				t.Helper()
				hookClock(t, hc).Advance(time.Second)
				next := hookConfig(envWith(id), parent)
				next.Clock, next.Now, next.Start = hc.Clock, hc.Now, hc.Now()
				next.RelayHookGone = func(store.PermissionRow) bool { return false }
				if out, _ := fireRelay(t, st, next, string(payload)); out != "" {
					t.Fatalf("lifecycle hook stdout = %q; want empty", out)
				}
			}
			atSleep(t, hc, 1, func() {
				rows, err := st.PermissionRequestsForSpawn(id)
				if err != nil || len(rows) != 2 {
					t.Fatalf("PermissionRequestsForSpawn = %+v, %v; want main and subagent requests", rows, err)
				}
				for _, pr := range rows {
					if pr.AgentID == subagent {
						request = pr
					}
				}
				if request.RequestToken == "" {
					t.Fatal("relay hook lost the reported subagent ID")
				}
				// Strictly later than the requests' whole-second timestamps.
				hookClock(t, hc).Advance(request.CreatedAt.Add(2 * time.Second).Sub(hc.Now()))
				fire(mainStopPayload)
				assertPrompt(store.StateWaiting, "open")
				if row := mustGetSpawn(t, st, id); row.SessionID != request.OwnerSessionID || row.SessionID != main.SessionID {
					t.Fatalf("parent session %q, request owner %q; want the admitted parent %q", row.SessionID, request.OwnerSessionID, main.SessionID)
				}
				if ok, err := st.DecideRelayRequest(id, request.RequestToken, "allow", "", store.WriterProcessDecide, time.Time{}, store.DefaultLockWait); err != nil || !ok {
					t.Fatalf("decide subagent = %v, %v", ok, err)
				}
			})
			if out, _ := fireRelay(t, st, hc, string(requestPayload)); out != hook.EncodeDecision(hook.EventNamePermissionRequest, "allow", "")+"\n" {
				t.Fatalf("relay stdout = %q; want the allow envelope", out)
			}
			pr, err := st.GetPermissionRequest(id, request.RequestToken)
			if err != nil || pr.DeliveredAt.IsZero() {
				t.Fatalf("relay acknowledgement = %+v, %v", pr, err)
			}
			assertPrompt(store.StateWaiting, "answered_may_still_show")
			fire(substopPayload)
			if agent == store.AgentClaude {
				assertPrompt(store.StateWaiting, "")
			} else {
				assertPrompt(store.StateWaiting, "answered_may_still_show")
				fire(mainStopPayload)
				assertPrompt(store.StateWaiting, "answered_may_still_show")
			}
			if a := apitest.ApplyAgentHook(t, dbPath, id, "SessionEnd", "", apitest.HookAgent(agent)); !a.Applied {
				t.Fatalf("SessionEnd = %+v; want applied", a)
			}
			if agent == store.AgentCodex {
				// The report alone does not prove exit. Model the observed exit
				// through the same guarded terminal writer as the caller uses.
				assertPrompt(store.StateWaiting, "answered_may_still_show")
				if _, result, err := st.MarkEndedIfSameLife(id, mustGetSpawn(t, st, id).Snapshot); err != nil || result != store.CondApplied {
					t.Fatalf("agent exit = %v, %v; want ended", result, err)
				}
			}
			assertPrompt(store.StateEnded, "")
		})
	}
}

// b.5to: real main and child hooks record distinct, launch-owned raw payloads.
// Main proof leaves both children's prompts; only Claude's child end proves its own.
func TestRelayOffPromptLifecycle(t *testing.T) {
	// Serial: hook fixtures share the package's trail destination.
	for _, agent := range []string{store.AgentClaude, store.AgentCodex} {
		t.Run(agent, func(t *testing.T) {
			id := "off-lifecycle-" + agent
			st, path := seedAgentRow(t, id, store.StateWorking, apitest.WithAgent(agent), apitest.WithRelayMode("off"))
			parent := cxRelayParent(t, st, id, agent)
			hc := hookConfig(envHook(id, "off"), parent)
			request, stop, post, substop, end := "permission-request.json", "stop.json", "post-tool-use.json", "subagent-stop.json", "session-end-prompt-input-exit.json"
			child := subAgentID
			if agent == store.AgentCodex {
				request, stop, post, substop, end = "codex/permission-request-subagent.json", "codex/interrupt.json", "codex/post-tool-use-bash.json", "codex/subagent-stop.json", "codex/session-end-other.json"
				child = cxSubagentID
			}
			mainSession := payloadSessionID(t, readPayloadFixture(t, "stop.json"))
			transcript := writeTranscript(t, mainSession)
			// Adopt the parent's actual path before any child can report its own.
			fire := func(payload []byte) {
				t.Helper()
				if out := ssgHandleWith(t, st, hc, string(payload), newSilentLogger()); out != "" {
					t.Fatalf("relay-off stdout = %q; want empty", out)
				}
			}
			const rawInput = `{"large":9007199254740993,"path":"a\u002fb","items":[null,true,1.20e+3]}`
			fire(payloadWith(t, request, map[string]any{"agent_id": nil, "session_id": mainSession,
				"transcript_path": transcript, "tool_input": json.RawMessage(rawInput)}))
			owner := mustGetSpawn(t, st, id)
			if owner.SessionID != mainSession || owner.JSONLPath != transcript || owner.State != store.StateCheckPermission {
				t.Fatalf("main request ownership/state = %+v", owner)
			}
			fire(payloadWith(t, request, map[string]any{"agent_id": child, "session_id": "child-session", "tool_input": nil}))
			fire(payloadWith(t, request, map[string]any{"agent_id": "another-child", "tool_input": json.RawMessage(rawInput)}))
			records := readOffPrompts(t, path, id)
			if len(records) != 3 {
				t.Fatalf("recorded prompts = %d; want 3 distinct real hooks", len(records))
			}
			for i, p := range records {
				wantAgent := []string{"", child, "another-child"}[i]
				wantInput := rawInput
				if i == 1 {
					wantInput = "null"
				}
				if p.ID <= 0 || (i > 0 && p.ID <= records[i-1].ID) || p.Launch != (sql.NullString{String: owner.Identity.Token, Valid: true}) ||
					p.Agent != (sql.NullString{String: wantAgent, Valid: i != 0}) || p.Tool != "Bash" || p.Input != wantInput || p.MainTurnEligible != (i == 0) || p.Created.IsZero() {
					t.Fatalf("record %d = %+v; want exact payload, origin and current launch", i, p)
				}
			}
			if row := mustGetSpawn(t, st, id); row.SessionID != owner.SessionID || row.JSONLPath != owner.JSONLPath {
				t.Fatalf("child replaced parent session/path: %+v", row)
			}
			assertNoRequests(t, st, id)
			// Advance the hook's clock beyond every real SQLite creation second.
			hc.Start = records[2].Created.Add(2 * time.Second)
			hookClock(t, hc).Advance(hc.Start.Sub(hc.Now()))
			fire(readPayloadFixture(t, post))
			assertOffPrompts(t, path, id, records)
			var calls []string
			observed := offProofStore{orderStore: orderStore{Store: st, calls: &calls}}
			if out := ssgHandleWith(t, observed, hc, string(readPayloadFixture(t, stop)), newSilentLogger()); out != "" {
				t.Fatalf("turn-end stdout = %q; want empty", out)
			}
			if len(calls) < 2 || calls[0] != callProve || calls[1] != callRowWrite {
				t.Fatalf("relay-off proof/state order = %v; want proof before row write", calls)
			}
			assertOffPrompts(t, path, id, records[1:])
			if row := mustGetSpawn(t, st, id); row.State != store.StateWaiting {
				t.Fatalf("main turn state = %q; want waiting despite child prompts", row.State)
			}
			fire(payloadWith(t, substop, map[string]any{"agent_id": child}))
			remaining := records[1:]
			if agent == store.AgentClaude {
				remaining = records[2:]
			}
			assertOffPrompts(t, path, id, remaining)
			fire(readPayloadFixture(t, end))
			if agent == store.AgentCodex {
				assertOffPrompts(t, path, id, remaining)
				row := mustGetSpawn(t, st, id)
				if row.State != store.StateWaiting || row.EndReportedAtMillis <= 0 {
					t.Fatalf("Codex end report = %+v; want waiting with an end report", row)
				}
				if _, result, err := st.MarkEndedIfSameLife(id, row.Snapshot); err != nil || result != store.CondApplied {
					t.Fatalf("agent exit = %v, %v; want applied", result, err)
				}
			}
			assertOffPrompts(t, path, id, nil)
			assertNoRequests(t, st, id)
		})
	}
}

// promptClockDriver changes only the SQL clock at the real driver boundary.
// It retains sqliteobserve's context-aware delegation and production writes.
// This test-local adapter needs no knowledge of the prompt timestamp's schema.
type promptClockDriver struct {
	driver.Driver
	rewrite *strings.Replacer
}

func (d promptClockDriver) Open(path string) (driver.Conn, error) {
	conn, err := d.Driver.Open(path)
	if err != nil {
		return nil, err
	}
	return promptClockConn{Conn: sqliteobserve.WrapConn(conn, sqliteobserve.Hooks{}), rewrite: d.rewrite}, nil
}

type promptClockConn struct {
	*sqliteobserve.Conn
	rewrite *strings.Replacer
}

func (c promptClockConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.ExecContext(ctx, c.rewrite.Replace(query), args)
}

func (c promptClockConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.QueryContext(ctx, c.rewrite.Replace(query), args)
}

// b.n2z (b.5to's delayed-proof guard): precisely timed earlier prompts are
// cleared within the same second; equality and later admission survive late Now.
func TestRelayOffProofUsesHookStart(t *testing.T) {
	for _, tc := range []struct {
		name    string
		startMS int
		cleared bool
	}{
		{"earlier admission", 999, true},
		{"equal admission", 100, false},
		{"later admission despite late Now", 50, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "off-start-cut"
			st, path := seedAgentRow(t, id, store.StateWorking)
			base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
			insertAt := base.Add(100 * time.Millisecond)
			// Inject store's shared nowMsSQL expression and the legacy second
			// clock, like beforeEachExec in the store proof tests. Handle must
			// create and populate whatever precise timestamp storage it uses.
			rewrite := strings.NewReplacer(
				"CAST(ROUND(unixepoch('subsec') * 1000) AS INTEGER)", fmt.Sprint(insertAt.UnixMilli()),
				"CURRENT_TIMESTAMP", "'"+base.Format("2006-01-02 15:04:05")+"'",
			)
			stop, err := store.ObserveSQLiteForTest(st, func(d driver.Driver) driver.Driver {
				return promptClockDriver{Driver: d, rewrite: rewrite}
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := stop(ctx); err != nil {
					t.Errorf("restore SQL clock: %v", err)
				}
			})
			hc := hookConfig(envHook(id, ""), agentParent(t, st, id))
			hookClock(t, hc).Advance(insertAt.Sub(hc.Now()))
			ssgHandleWith(t, st, hc, string(readPayloadFixture(t, "permission-request.json")), newSilentLogger())
			records := readOffPrompts(t, path, id)
			if len(records) != 1 {
				t.Fatalf("recorded prompts = %d; want 1", len(records))
			}
			if !records[0].Created.Equal(base) {
				t.Fatalf("prompt created_at = %v; want injected second %v", records[0].Created, base)
			}
			hc.Start = base.Add(time.Duration(tc.startMS) * time.Millisecond)
			hookClock(t, hc).Advance(base.Add(2 * time.Second).Sub(hc.Now()))
			before := len(readTrailLines(t, trailFile()))
			ssgHandleWith(t, st, hc, string(readPayloadFixture(t, "stop.json")), newSilentLogger())
			assertStr(t, hookFiredAt(t, before), "upsert_outcome", string(store.UpsertUpdated))
			if tc.cleared {
				assertOffPrompts(t, path, id, nil)
			} else {
				assertOffPrompts(t, path, id, records)
			}
			hc.Start = base.Add(time.Second)
			ssgHandleWith(t, st, hc, string(notificationPayload(t, "idle_prompt", "")), newSilentLogger())
			assertOffPrompts(t, path, id, nil)
		})
	}
}

type offProofStore struct {
	orderStore
	proofErr error
}

func (o offProofStore) ProveRelayOffPromptsGone(id string, gate store.HookGate, proof store.RequestProof) (int64, error) {
	o.note(callProve)
	if o.proofErr != nil {
		return 0, o.proofErr
	}
	return o.Store.ProveRelayOffPromptsGone(id, gate, proof)
}

type offRecordFailure struct{ *store.Store }

func (offRecordFailure) ApplyRelayOffPermission(string, store.HookGate, store.RelayOffPrompt, string, bool) (store.UpsertOutcome, store.HookApplied, error) {
	return store.UpsertError, store.HookApplied{}, errors.New("record failed")
}

// b.5to: a failed record emits no successful transition; a failed proof still
// lets the ordinary Stop apply. Both stay fail-open with empty stdout.
func TestRelayOffFailuresStayFailOpen(t *testing.T) {
	const id = "off-fail-open"
	st, path := seedAgentRow(t, id, store.StateWorking)
	hc := hookConfig(envHook(id, "off"), agentParent(t, st, id))
	prior := mustGetSpawn(t, st, id)
	before := len(readTrailLines(t, trailFile()))
	var logs bytes.Buffer
	out := ssgHandleWith(t, offRecordFailure{st}, hc, string(readPayloadFixture(t, "permission-request.json")), log.New(&logs, "", 0))
	if out != "" || logs.String() != "hook: apply transition (instance=off-fail-open, event=PermissionRequest): record failed\n" {
		t.Fatalf("record failure stdout/log = %q/%q", out, logs.String())
	}
	assertRowUnchanged(t, st, id, prior)
	assertOffPrompts(t, path, id, nil)
	assertStr(t, hookFiredAt(t, before), "upsert_outcome", string(store.UpsertError))
	if transitions := linesAfter(t, before, "ad.spawn.state_transition", id); len(transitions) != 0 {
		t.Fatalf("failed record transitions = %v; want none", transitions)
	}
	ssgHandleWith(t, st, hc, string(readPayloadFixture(t, "permission-request.json")), newSilentLogger())
	records := readOffPrompts(t, path, id)
	if len(records) != 1 {
		t.Fatalf("recorded prompts = %d; want 1", len(records))
	}
	hc.Start = records[0].Created.Add(time.Second)
	var calls []string
	broken := offProofStore{orderStore: orderStore{Store: st, calls: &calls}, proofErr: errors.New("proof failed")}
	logs.Reset()
	before = len(readTrailLines(t, trailFile()))
	out = ssgHandleWith(t, broken, hc, string(readPayloadFixture(t, "stop.json")), log.New(&logs, "", 0))
	if out != "" || logs.String() != "hook: prove relay-off prompts gone (instance=off-fail-open, event=Stop): proof failed\n" {
		t.Fatalf("proof failure stdout/log = %q/%q", out, logs.String())
	}
	assertOffPrompts(t, path, id, records)
	if row := mustGetSpawn(t, st, id); row.State != store.StateWaiting || !reflect.DeepEqual(calls, []string{callProve, callRowWrite}) {
		t.Fatalf("failed proof continuation: state %q, calls %v; want waiting after proof then write", row.State, calls)
	}
	assertStr(t, hookFiredAt(t, before), "upsert_outcome", string(store.UpsertUpdated))
	assertNoRequests(t, st, id)
}

// b.5to: the environment selects the relay route; stored ownership excludes
// unsupported agents even when their inherited hook claims Claude or Codex.
func TestRelayOffRecordingRoutes(t *testing.T) {
	cases := []struct {
		name, storedAgent, hookAgent, storedRelay, envRelay string
		wantOff                                             int
	}{
		{"Claude absent environment", "claude", "claude", "on", "", 1},
		{"Codex off environment", "codex", "codex", "on", "off", 1},
		{"Claude relayed", "claude", "claude", "off", "on", 0},
		{"Codex relayed", "codex", "codex", "off", "on", 0},
		{"Cursor hook", "cursor", "cursor", "off", "off", 0},
		{"Cursor claiming Claude", "cursor", "claude", "off", "off", 0},
		{"Cursor claiming Codex", "cursor", "codex", "off", "off", 0},
		{"Droid claiming Claude", "droid", "claude", "off", "off", 0},
		{"OpenCode claiming Codex", "opencode", "codex", "off", "off", 0},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := fmt.Sprintf("off-route-%d", i)
			st, path := seedAgentRow(t, id, store.StateWorking, apitest.WithAgent(tc.storedAgent), apitest.WithRelayMode(tc.storedRelay))
			hc := relayHC(id, cxRelayParent(t, st, id, tc.hookAgent), 10*time.Second)
			hc.Agent, hc.Env = tc.hookAgent, envHook(id, tc.envRelay)
			fixture := "permission-request.json"
			if tc.hookAgent == store.AgentCodex {
				fixture = "codex/permission-request-bash.json"
			}
			wantOut := ""
			if tc.envRelay == "on" {
				atSleep(t, hc, 1, func() { decideOnly(t, st, id, "allow") })
				wantOut = hook.EncodeDecision(hook.EventNamePermissionRequest, "allow", "") + "\n"
			}
			out, _ := fireRelay(t, st, hc, string(readPayloadFixture(t, fixture)))
			if out != wantOut {
				t.Fatalf("route stdout = %q; want %q", out, wantOut)
			}
			if got := readOffPrompts(t, path, id); len(got) != tc.wantOff {
				t.Fatalf("route records = %+v; want %d", got, tc.wantOff)
			}
			if tc.envRelay == "on" {
				if pr := onlyRequest(t, st, id); pr.Decision != "allow" || pr.DeliveredAt.IsZero() {
					t.Fatalf("relay request = %+v; want the unchanged acknowledged allow", pr)
				}
			} else {
				assertNoRequests(t, st, id)
			}
		})
	}
}

// b.5to: compare the atomic path with the existing optional ordinary outcome
// capability, on identically seeded stores and the same hook clock.
func TestRelayOffRecordingPreservesOrdinaryWrite(t *testing.T) {
	type ordinary interface {
		hook.HookStore
		ApplyHookTransitionResult(string, store.HookGate, string, bool, string, string, bool) (store.UpsertOutcome, store.HookApplied, error)
	}
	const id, session = "off-ordinary", "off-parent-session"
	transcript := writeTranscript(t, session)
	payload := payloadWith(t, "permission-request.json", map[string]any{"session_id": session, "transcript_path": transcript})
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	var wantColumns apitest.SpawnColumns
	var wantTrail []map[string]any
	for _, atomic := range []bool{false, true} {
		st, path := seedAgentRow(t, id, store.StateMissing, gatePane(""), apitest.WithStartedAt(now),
			apitest.WithEndedAt(now), apitest.WithLastSeenAt(now), apitest.WithLaunchStartedAt(now.UnixMilli()),
			apitest.WithLivenessNote("unreported"), apitest.WithLivenessUnverifiedSince("2026-11-24 12:00:00"))
		hc := hookConfig(envHook(id, "off"), agentParent(t, st, id))
		hc.Start, hc.Now = now, func() time.Time { return now }
		var target hook.HookStore = struct{ ordinary }{st}
		if atomic {
			target = st
		}
		before := len(readTrailLines(t, trailFile()))
		from := time.Now().UTC().Truncate(time.Second)
		out := ssgHandleWith(t, target, hc, string(payload), newSilentLogger())
		to := time.Now().UTC().Truncate(time.Second)
		if out != "" {
			t.Fatalf("ordinary stdout = %q; want empty", out)
		}
		columns, err := apitest.ReadSpawnColumns(path, id)
		if err != nil {
			t.Fatal(err)
		}
		// SQLite owns CURRENT_TIMESTAMP, independently of HandleConfig.Now.
		// Check its write interval before normalizing that sole raw clock field.
		seen, err := time.Parse("2006-01-02 15:04:05", fmt.Sprint(columns.LastSeenAt))
		if err != nil || seen.Before(from) || seen.After(to) {
			t.Fatalf("last_seen_at = %v, %v; want the write's timestamp", columns.LastSeenAt, err)
		}
		columns.LastSeenAt = nil
		fired := hookFiredAt(t, before)
		for key, value := range map[string]string{"source": "ad_hook", "instance_id": id, "event_name": "PermissionRequest",
			"tool_name": "Bash", "session_id": session, "relay_mode": "off", "upsert_outcome": string(store.UpsertUpdated)} {
			assertStr(t, fired, key, value)
		}
		assertNull(t, fired, "request_token")
		assertNoToolInput(t, fired)
		if !reflect.DeepEqual(fired["matcher"], []any{"*"}) {
			t.Fatalf("matcher = %v; want [*]", fired["matcher"])
		}
		transitions := linesAfter(t, before, "ad.spawn.state_transition", id)
		if len(transitions) != 1 {
			t.Fatalf("ordinary transitions = %v; want one", transitions)
		}
		trail := []map[string]any{fired, transitions[0]}
		for _, line := range trail {
			delete(line, "ts")
		}
		if atomic {
			if !reflect.DeepEqual(columns, wantColumns) || !reflect.DeepEqual(trail, wantTrail) {
				t.Fatalf("atomic/ordinary effects differ:\ncolumns %+v\nwant %+v\ntrail %v\nwant %v", columns, wantColumns, trail, wantTrail)
			}
			if records := readOffPrompts(t, path, id); len(records) != 1 {
				t.Fatalf("atomic records = %v; want one", records)
			}
		} else {
			wantColumns, wantTrail = columns, trail
			assertOffPrompts(t, path, id, nil)
		}
		assertNoRequests(t, st, id)
	}
}
