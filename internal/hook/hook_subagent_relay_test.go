package hook_test

// Subagent capture on a relay-on row (b.xjn; SRD SR-13, SR-3.3): an Agent
// PreToolUse or PostToolUse still makes the relay proofs it made before (a
// PostToolUse proves its request's dialog gone, a PreToolUse proves nothing),
// and the entry transaction runs after the applied row write, the proofs
// unmoved ahead of it. The store's own rules are internal/store's and the
// relay-off wiring is hook_subagent_records_test.go's.

import (
	"bytes"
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
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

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
