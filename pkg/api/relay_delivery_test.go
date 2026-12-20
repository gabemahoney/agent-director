package api_test

// relay_delivery_test.go — a permission request's delivery facts (b.146 rules
// 5, 14 and 15) as get-permission and get report them: rule 14's
// liveness table, the check-before-read order, readers that never wait for
// the write lock (problem 4) and hook_gone_at, the facts on the wire, and
// requests recorded before schema v7, judged by time. Seeds: a relay-on row in
// check_permission whose request a relay hook recorded
// (storefix.SeedRelayRequest), a process fake and a clock to judge it with.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqlitelockfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// relayNS is the pid namespace a relayEnv's hook and reader share by default.
const relayNS = "pid:[4026531836]"

// relayEnvHook is the relay hook process a relayEnv's request records.
var relayEnvHook = store.ProcessIdentity{PID: 54321, Starttime: storefix.SeedPaneStarttime, PIDNamespace: relayNS}

// relayEnv is apitest's decide fixture (id-d-1, relay on, check_permission)
// with request A recorded by a relay hook with identity hook and a settle
// instant an hour out, judged with pc, the reader's pid namespace ns ("" =
// unreadable) and the clock now.
type relayEnv struct {
	s       *store.Store
	dbPath  string
	id      string
	pc      *procfix.Checker
	ns      string
	now     time.Time
	settled time.Time
}

// reads borrows a fresh incidental read view; reuse readStoreForTest's rules.
func (e *relayEnv) reads() *store.Store { return readStoreForTest(e.s) }

// newRelayEnv seeds a relayEnv whose hook recorded identity hook and runs
// alive with that identity.
func newRelayEnv(t *testing.T, hook store.ProcessIdentity) *relayEnv {
	t.Helper()
	return newRelayEnvAgent(t, hook, store.AgentClaude)
}

// newRelayEnvAgent is newRelayEnv on a row of agent (store.AgentClaude or
// store.AgentCodex): a Codex row's request A has a null tool_use_id, as
// Codex's PermissionRequest has none.
func newRelayEnvAgent(t *testing.T, hook store.ProcessIdentity, agent string) *relayEnv {
	t.Helper()
	s, dbPath := apitest.SeedDecideFixtureAgent(t, "on", agent)
	now := time.Now().UTC().Truncate(time.Millisecond)
	e := &relayEnv{s: s, dbPath: dbPath, id: "id-d-1", pc: procfix.New(), ns: relayNS, now: now, settled: now.Add(time.Hour)}
	req := store.RelayRequest{RequestToken: storefix.TestRequestTokenA, ToolName: "Bash",
		ToolInput: `{"cmd":"ls"}`, ToolUseID: "toolu_01", Hook: hook, SettledAt: e.settled}
	if agent == store.AgentCodex {
		req.ToolUseID = ""
	}
	storefix.SeedRelayRequest(t, s, e.id, req)
	if hook.PID > 0 {
		e.pc.Set(hook.PID, procfix.Alive(hook.Starttime))
	}
	return e
}

// view is e's RelayView: its fake, namespace and clock, a one-hour window.
func (e *relayEnv) view() api.RelayView {
	return api.RelayView{Procs: e.pc, PIDNamespace: func() (string, bool) { return e.ns, e.ns != "" },
		Now: func() time.Time { return e.now }, Window: time.Hour}
}

// request reads request A from the store.
func (e *relayEnv) request(t *testing.T) store.PermissionRow {
	t.Helper()
	pr, err := e.s.GetPermissionRequest(e.id, storefix.TestRequestTokenA)
	if err != nil {
		t.Fatalf("GetPermissionRequest: %v", err)
	}
	return pr
}

// getPermission runs get-permission on request A through e's view.
func (e *relayEnv) getPermission(t *testing.T, s api.GetPermissionStore) api.GetPermissionResult {
	t.Helper()
	res, err := api.GetPermission(s, e.view(), api.GetPermissionParams{RequestToken: storefix.TestRequestTokenA})
	if err != nil {
		t.Fatalf("GetPermission: %v", err)
	}
	return res
}

// listed checks the real list's Light Row against the same fixture's Full Row
// and returns get's sole open request (nil when no request awaits an answer).
func (e *relayEnv) listed(t *testing.T) *api.PermissionRequestInfo {
	t.Helper()
	row, err := api.Get(e.reads(), e.view(), e.id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	res, err := api.List(e.reads(), e.view(), api.ListParams{})
	if err != nil || len(res.Spawns) != 1 {
		t.Fatalf("List = %+v, %v; want the one row", res.Spawns, err)
	}
	listed := res.Spawns[0]
	apitest.CheckLightListRow(t, paJSON(t, listed))
	if listed.InstanceID != e.id || listed.State != row.State || listed.FamilyState != row.FamilyState || listed.Agent != row.Agent {
		t.Errorf("list = %+v; want %s with get's state %s, family %s and agent %s", listed, e.id, row.State, row.FamilyState, row.Agent)
	}
	owners := []string{}
	if len(row.FamilyOutstandingPrompts) != 0 {
		owners = append(owners, e.id)
	}
	if marker := listed.PromptMarker; marker == nil || marker.Count != len(row.FamilyOutstandingPrompts) || !reflect.DeepEqual(marker.OwnerIDs, owners) {
		t.Errorf("list marker = %+v; want count %d, owners %v", marker, len(row.FamilyOutstandingPrompts), owners)
	}
	if len(row.PermissionRequests) > 1 {
		t.Fatalf("get requests = %+v; want at most one", row.PermissionRequests)
	}
	if len(row.PermissionRequests) == 1 {
		return &row.PermissionRequests[0]
	}
	return nil
}

// aliveIs renders a hook_alive value.
func aliveIs(b *bool) string {
	if b == nil {
		return "null"
	}
	if *b {
		return "true"
	}
	return "false"
}

// TestDeliveryRule14Table (b.146 rules 5, 14, 15): a reader's verdict on the
// recorded relay hook, and the delivery it derives, row by row. Another or an
// unreadable pid namespace, an unreadable /proc or no identity on record is
// "can't tell": not_confirmed until settled_at (confirm_by), fallen_back
// after; no such process or another start time is gone: fallen_back at once
// (the start-time reader answers a zombie as no such process, internal/probe's
// TestLinuxStartTimeReader); the same process alive is not_confirmed; an ack is
// delivered.
// get-permission and get report the same facts; list returns only a Light Row.
// A reader that finds a request fallen back records hook_gone_at.
func TestDeliveryRule14Table(t *testing.T) {
	t.Parallel()
	other := relayEnvHook.Starttime + "1"
	yes, no := "true", "false"
	cases := []struct {
		name  string
		hook  store.ProcessIdentity // recorded
		proc  *procfix.Process      // what the hook's pid answers; nil: alive with its start time
		ns    string                // the reader's pid namespace
		past  bool                  // the clock is at settled_at
		acked bool
		want  string
		alive string
	}{
		{"alive", relayEnvHook, nil, relayNS, false, false, api.DeliveryNotConfirmed, yes},
		{"no such process", relayEnvHook, ptr(procfix.Gone()), relayNS, false, false, api.DeliveryFallenBack, no},
		{"another start time", relayEnvHook, ptr(procfix.Alive(other)), relayNS, false, false, api.DeliveryFallenBack, no},
		{"another pid namespace, before settled_at", relayEnvHook, nil, "pid:[4026532000]", false, false, api.DeliveryNotConfirmed, "null"},
		{"another pid namespace, at settled_at", relayEnvHook, nil, "pid:[4026532000]", true, false, api.DeliveryFallenBack, "null"},
		{"reader's namespace unreadable, before settled_at", relayEnvHook, nil, "", false, false, api.DeliveryNotConfirmed, "null"},
		{"reader's namespace unreadable, at settled_at", relayEnvHook, nil, "", true, false, api.DeliveryFallenBack, "null"},
		{"/proc unreadable, before settled_at", relayEnvHook, ptr(procfix.Unreadable()), relayNS, false, false, api.DeliveryNotConfirmed, "null"},
		{"/proc unreadable, at settled_at", relayEnvHook, ptr(procfix.Unreadable()), relayNS, true, false, api.DeliveryFallenBack, "null"},
		{"no identity recorded, before settled_at", store.ProcessIdentity{}, nil, relayNS, false, false, api.DeliveryNotConfirmed, "null"},
		{"no identity recorded, at settled_at", store.ProcessIdentity{}, nil, relayNS, true, false, api.DeliveryFallenBack, "null"},
		{"acked, hook gone since", relayEnvHook, ptr(procfix.Gone()), relayNS, false, true, api.DeliveryDelivered, no},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newRelayEnv(t, tc.hook)
			if tc.acked { // decide's verdict, acked by the live hook, which then exits
				if _, err := api.Decide(e.s, e.view(), api.DecideParams{InstanceID: e.id, RequestToken: storefix.TestRequestTokenA,
					Decision: "allow", MaxWaitMs: ptr(int64(0))}); err != nil {
					t.Fatalf("decide: %v", err)
				}
				if _, _, ok, err := e.s.AckRelayDecision(e.id, storefix.TestRequestTokenA, e.now, store.DefaultLockWait, nil); err != nil || !ok {
					t.Fatalf("ack = %v, %v", ok, err)
				}
			}
			e.ns = tc.ns
			if tc.proc != nil {
				e.pc.Set(relayEnvHook.PID, *tc.proc)
			}
			if tc.past {
				e.now = e.settled
			}

			fromGet := e.listed(t)
			res := e.getPermission(t, e.reads())

			if res.Delivery != tc.want || aliveIs(res.HookAlive) != tc.alive || !res.ConfirmBy.Equal(e.settled) ||
				res.ToolUseID == nil || *res.ToolUseID != "toolu_01" {
				t.Errorf("get-permission = delivery %q, hook_alive %s, confirm_by %v, tool_use_id %v; want %q, %s, %v, toolu_01",
					res.Delivery, aliveIs(res.HookAlive), res.ConfirmBy, res.ToolUseID, tc.want, tc.alive, e.settled)
			}
			if gone := res.HookGoneAt != nil; gone != (tc.want == api.DeliveryFallenBack) || gone && !res.HookGoneAt.Equal(e.now) {
				t.Errorf("hook_gone_at = %v; want %v only when fallen back", res.HookGoneAt, e.now)
			}
			switch {
			case tc.acked && fromGet != nil:
				t.Errorf("get lists the acked request %+v; want none (no request awaits an answer)", fromGet)
			case !tc.acked && (fromGet == nil || fromGet.Delivery != tc.want || aliveIs(fromGet.HookAlive) != tc.alive || !fromGet.ConfirmBy.Equal(e.settled)):
				t.Errorf("get's request = %+v; want delivery %q, hook_alive %s, confirm_by %v", fromGet, tc.want, tc.alive, e.settled)
			}
		})
	}
}

// ptr returns a pointer to v.
func ptr[T any](v T) *T { return &v }

// getPermissionReadsTwice is a GetPermissionStore that runs between once,
// right after its read number at of the request (0: the first).
type getPermissionReadsTwice struct {
	*store.Store
	between func()
	reads   *int
	at      int
}

func (g getPermissionReadsTwice) GetPermissionRequestByToken(token string) (store.PermissionRow, error) {
	pr, err := g.Store.GetPermissionRequestByToken(token)
	if *g.reads++; *g.reads == max(g.at, 1) {
		g.between()
	}
	return pr, err
}

// TestReaderJudgesTheHookBeforeItsRecord (b.146 rule 5's note): a hook that
// acks its verdict and exits right after a reader's first read is never
// reported fallen back: the reader judges the hook, then reads the record it
// reports (check before read), so it sees the ack.
func TestReaderJudgesTheHookBeforeItsRecord(t *testing.T) {
	t.Parallel()
	e := newRelayEnv(t, relayEnvHook)
	setupBudget := int64(5000)
	if _, err := api.DecideWithSleep(e.s, e.view(), func(d time.Duration) { e.now = e.now.Add(d) }, api.DecideParams{InstanceID: e.id,
		RequestToken: storefix.TestRequestTokenA, Decision: "allow", MaxWaitMs: &setupBudget}); err != nil {
		t.Fatalf("decide: %v", err)
	}
	reads := 0
	res := e.getPermission(t, getPermissionReadsTwice{Store: e.reads(), reads: &reads, between: func() {
		if _, _, ok, err := e.s.AckRelayDecision(e.id, storefix.TestRequestTokenA, e.now, store.DefaultLockWait, nil); err != nil || !ok {
			t.Errorf("the hook's ack = %v, %v", ok, err)
		}
		e.pc.Set(relayEnvHook.PID, procfix.Gone())
	}})

	if res.Delivery != api.DeliveryDelivered || res.HookGoneAt != nil {
		t.Errorf("get-permission = delivery %q, hook_gone_at %v; want delivered, none", res.Delivery, res.HookGoneAt)
	}
}

// Decode the public JSON so these regressions also compile against b.5to's
// pre-feature baseline and fail on the missing field, rather than a type error.
func assertOutstandingRequestCopies(t *testing.T, row api.SpawnRow) []map[string]any {
	t.Helper()
	wire := paJSON(t, row)
	prompts, ok := wire["outstanding_prompts"].([]any)
	if !ok {
		t.Fatalf("outstanding_prompts must be an array: %s", jsonOf(t, row))
	}
	unproven := wire["unproven_requests"].([]any)
	if len(prompts) != len(unproven) {
		t.Fatalf("outstanding/unproven lengths = %d/%d", len(prompts), len(unproven))
	}
	out := make([]map[string]any, len(prompts))
	for i, value := range prompts {
		prompt, ok := value.(map[string]any)
		if !ok || !reflect.DeepEqual(prompt["request"], unproven[i]) {
			t.Fatalf("prompt %d request differs from its unproven request: %v / %v", i, value, unproven[i])
		}
		for _, open := range wire["permission_requests"].([]any) {
			if open.(map[string]any)["request_id"] == unproven[i].(map[string]any)["request_id"] && !reflect.DeepEqual(open, prompt["request"]) {
				t.Fatalf("prompt %d request differs from its permission request: %v / %v", i, prompt["request"], open)
			}
		}
		out[i] = prompt
	}
	return out
}

// b.5to: three distinct requests expose timestamp ordering, equal-time ID
// ordering and delivery-slot aliasing on the call that first records hook loss.
func TestOutstandingPromptsShareFirstFallback(t *testing.T) {
	t.Parallel()
	e := newRelayEnvAgent(t, relayEnvHook, store.AgentCodex)
	e.now = e.now.Truncate(time.Second)
	specs := []struct {
		token, tool, input, subagent string
		created                      time.Time
	}{
		{storefix.TestRequestTokenA, "Bash", `{"cmd":"ls"}`, "", e.now.Add(-time.Minute)},
		{storefix.TestRequestTokenB, "Read", "{\n  \"path\": \"one\"\n}", paSubagentID, e.now.Add(-2 * time.Minute)},
		{storefix.TestRequestTokenC, "Write", `{"path":"two","content":"three"}`, "other-subagent", e.now.Add(-2 * time.Minute)},
	}
	seeds := make([]store.PermissionRow, len(specs))
	for i, spec := range specs {
		if i > 0 {
			storefix.SeedRelayRequest(t, e.s, e.id, store.RelayRequest{RequestToken: spec.token, ToolName: spec.tool,
				ToolInput: spec.input, AgentID: spec.subagent, Hook: relayEnvHook, SettledAt: e.settled})
		}
		pr, err := e.s.GetPermissionRequest(e.id, spec.token)
		if err != nil {
			t.Fatal(err)
		}
		if err := apitest.SetPermissionFacts(e.dbPath, pr.RequestID, apitest.PermissionTimes(spec.created, spec.created, e.settled, time.Time{}, time.Time{}, "")); err != nil {
			t.Fatal(err)
		}
		seeds[i] = pr
	}
	e.pc.Set(relayEnvHook.PID, procfix.Gone())
	attempts, elapsed, committed := apitest.RepeatUntilCommitted(func() bool {
		row, err := api.Get(e.reads(), e.view(), e.id)
		if err != nil {
			t.Fatal(err)
		}
		prompts := assertOutstandingRequestCopies(t, row)
		if len(prompts) != 3 || len(row.PermissionRequests) != 3 {
			t.Fatalf("requests = %+v; prompts = %v; want three open requests", row.PermissionRequests, prompts)
		}
		if len(row.FamilyOutstandingPrompts) != len(prompts) {
			t.Fatalf("first fallback family = %+v; want all three own prompts", row.FamilyOutstandingPrompts)
		}
		allStored := true
		for slot, index := range []int{1, 2, 0} {
			spec, seed := specs[index], seeds[index]
			info := row.UnprovenRequests[slot]
			stored, err := e.s.GetPermissionRequest(e.id, spec.token)
			if err != nil {
				t.Fatal(err)
			}
			if stored.HookGoneAt.IsZero() {
				allStored = false
			} else if !stored.HookGoneAt.Equal(e.now) || info.HookGoneAt == nil || !info.HookGoneAt.Equal(stored.HookGoneAt) {
				t.Fatalf("first fallback: stored=%v public=%v; want %v", stored.HookGoneAt, info.HookGoneAt, e.now)
			}
			if info.RequestID != seed.RequestID || info.RequestToken != spec.token || info.ToolName != spec.tool || info.ToolInput != spec.input ||
				!info.RequestedAt.Equal(spec.created) || info.Decision != nil || info.Delivery != api.DeliveryFallenBack || aliveIs(info.HookAlive) != "false" {
				t.Fatalf("request %d = %+v; want seed %+v", slot, info, spec)
			}
			var subagent any
			if spec.subagent != "" {
				subagent = spec.subagent
			}
			want := map[string]any{"prompt_id": fmt.Sprintf("on:%d", seed.RequestID), "kind": "open", "subagent_id": subagent,
				"tool_name": spec.tool, "tool_input": spec.input, "requested_at": spec.created.Format(time.RFC3339Nano), "request": paJSON(t, info)}
			if !reflect.DeepEqual(prompts[slot], want) {
				t.Fatalf("prompt %d = %v; want %v", slot, prompts[slot], want)
			}
			family := row.FamilyOutstandingPrompts[slot]
			if family.InstanceID != e.id || !reflect.DeepEqual(paJSON(t, family.OutstandingPrompt), want) {
				t.Fatalf("first fallback family %d = %+v; want owner %s and %v", slot, family, e.id, want)
			}
		}
		return allStored
	})
	if !committed {
		t.Fatalf("fallback never committed in %d attempts over %s", attempts, elapsed)
	}
}

// ackBetweenSamplesFamilyStore exposes Family reads only for the causal ack test.
type ackBetweenSamplesFamilyStore struct {
	*readLeaseStore
	family *store.Store
}

func (s *ackBetweenSamplesFamilyStore) ReadFamilyPromptCounts(wait time.Duration) ([]store.FamilyPromptReach, error) {
	return s.family.ReadFamilyPromptCounts(wait)
}

func (s *ackBetweenSamplesFamilyStore) ReadFamilyPrompts(id string, wait time.Duration) (store.FamilyPromptRows, error) {
	return s.family.ReadFamilyPrompts(id, wait)
}

// b.5to: the hook acknowledges between the initial and final samples. Every
// public projection must describe the acknowledged request from that call.
func TestOutstandingPromptsAckBetweenSamples(t *testing.T) {
	t.Parallel()
	e := newRelayEnvAgent(t, relayEnvHook, store.AgentCodex)
	if ok, err := e.s.DecidePermissionRequest(e.id, storefix.TestRequestTokenA, "allow", "", store.WriterProcessDecide); err != nil || !ok {
		t.Fatalf("decide = %v, %v", ok, err)
	}
	acked := false
	s := &readLeaseStore{observationReader: e.reads(), afterFirst: func() error {
		_, _, ok, err := e.s.AckRelayDecision(e.id, storefix.TestRequestTokenA, e.now, store.DefaultLockWait, nil)
		if err != nil || !ok {
			return fmt.Errorf("ack = %v, %v", ok, err)
		}
		acked = true
		e.pc.Set(relayEnvHook.PID, procfix.Gone())
		return nil
	}}
	row, err := api.Get(&ackBetweenSamplesFamilyStore{readLeaseStore: s, family: e.reads()}, e.view(), e.id)
	if err != nil {
		t.Fatal(err)
	}
	if !acked || len(row.PermissionRequests) != 0 || len(row.UnprovenRequests) != 1 {
		t.Fatalf("ack=%v permissions=%+v unproven=%+v", acked, row.PermissionRequests, row.UnprovenRequests)
	}
	info := row.UnprovenRequests[0]
	if info.Decision == nil || *info.Decision != "allow" || info.Delivery != api.DeliveryDelivered || info.HookGoneAt != nil || !e.request(t).DeliveredAt.Equal(e.now) {
		t.Fatalf("acknowledged request = %+v; want delivered allow with no hook_gone_at", info)
	}
	if len(row.OutstandingPrompts) != 1 || row.OutstandingPrompts[0].Kind != "answered_may_still_show" ||
		row.OutstandingPrompts[0].Request == nil || !reflect.DeepEqual(*row.OutstandingPrompts[0].Request, info) {
		t.Fatalf("own prompts = %+v; want answered_may_still_show with final request %+v", row.OutstandingPrompts, info)
	}
	if row.FamilyOutstandingPrompts == nil {
		t.Fatal("family_outstanding_prompts must be non-null with Family reads")
	}
}

// familyBoundaryStore opts a narrow, non-observing provider into Family reads.
// Only the new capability has an injected error or a causal boundary callback.
type familyBoundaryStore struct {
	*narrowRecoveryStore
	familyErr    error
	beforeFamily func()
	afterFamily  func()
}

func (s *familyBoundaryStore) ReadFamilyPromptCounts(wait time.Duration) ([]store.FamilyPromptReach, error) {
	if s.familyErr != nil {
		return nil, s.familyErr
	}
	return s.s.ReadFamilyPromptCounts(wait)
}

func (s *familyBoundaryStore) ReadFamilyPrompts(id string, wait time.Duration) (store.FamilyPromptRows, error) {
	if s.familyErr != nil {
		return store.FamilyPromptRows{}, s.familyErr
	}
	if s.beforeFamily != nil {
		before := s.beforeFamily
		s.beforeFamily = nil
		before()
	}
	rows, err := s.s.ReadFamilyPrompts(id, wait)
	if err == nil && s.afterFamily != nil {
		after := s.afterFamily
		s.afterFamily = nil
		after()
	}
	return rows, err
}

// b.5to: the later Family reading must not replace the captured own reading,
// even on a provider that returns before display observation.
func TestFamilyPromptsReadAfterOwnRequests(t *testing.T) {
	t.Parallel()
	e := newRelayEnvAgent(t, relayEnvHook, store.AgentCodex)
	s := &familyBoundaryStore{narrowRecoveryStore: &narrowRecoveryStore{s: e.reads()}, beforeFamily: func() {
		if ok, err := e.s.DecidePermissionRequest(e.id, storefix.TestRequestTokenA, "allow", "", store.WriterProcessDecide); err != nil || !ok {
			t.Fatalf("decide = %v, %v", ok, err)
		}
		if _, _, ok, err := e.s.AckRelayDecision(e.id, storefix.TestRequestTokenA, e.now, store.DefaultLockWait, nil); err != nil || !ok {
			t.Fatalf("ack = %v, %v", ok, err)
		}
	}}
	row, err := api.Get(s, e.view(), e.id)
	if err != nil {
		t.Fatal(err)
	}
	prompts := assertOutstandingRequestCopies(t, row)
	if len(prompts) != 1 || prompts[0]["kind"] != "open" || len(row.PermissionRequests) != 1 ||
		row.UnprovenRequests[0].Decision != nil || row.UnprovenRequests[0].Delivery != api.DeliveryNotConfirmed {
		t.Fatalf("own reading = %+v / %v; want the earlier open request", row, prompts)
	}
	if len(row.FamilyOutstandingPrompts) != 1 {
		t.Fatalf("later family = %+v; want the acknowledged request", row.FamilyOutstandingPrompts)
	}
	family := row.FamilyOutstandingPrompts[0]
	info := family.Request
	if family.InstanceID != e.id || family.PromptID != prompts[0]["prompt_id"] || family.Kind != "answered_may_still_show" ||
		info == nil || info.RequestToken != storefix.TestRequestTokenA || info.Decision == nil || *info.Decision != "allow" ||
		info.Delivery != api.DeliveryDelivered || info.HookGoneAt != nil || !e.request(t).DeliveredAt.Equal(e.now) {
		t.Fatalf("later family = %+v request=%+v; want delivered allow, answered_may_still_show", family, info)
	}
}

// b.5to: mixed read/judge/read must use the final off container for both
// own and Family prompts, while own relay-on facts retain their earlier JRS.
func TestFamilyPromptsUseFinalRelayOffContainer(t *testing.T) {
	t.Parallel()
	e := newRelayEnv(t, relayEnvHook)
	offPermission(t, e.s, e.dbPath, e.id, true)
	s := &familyBoundaryStore{narrowRecoveryStore: &narrowRecoveryStore{s: e.reads()}, afterFamily: func() {
		if err := storefix.WithSeedPane(e.dbPath, e.id, func(gate store.HookGate) error {
			gate.Event = "SubagentStop"
			n, err := e.s.ProveRelayOffPromptsGone(e.id, gate, store.RequestProof{
				How: store.ProvenGoneTurnEnd, AgentID: paSubagentID, RecordedBefore: time.Now().Add(time.Second),
			})
			if err != nil || n != 1 {
				return fmt.Errorf("replace off proof = %d, %v; want one deleted record", n, err)
			}
			gate.Event = "PermissionRequest"
			_, applied, err := e.s.ApplyRelayOffPermission(e.id, gate, store.RelayOffPrompt{
				ToolName: "Write", ToolInput: `{"path":"final","n":9007199254740993}`, AgentID: "final-child",
			}, "", false)
			if err == nil && !applied.Applied {
				return fmt.Errorf("replacement permission not applied: %+v", applied)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if ok, err := e.s.DecidePermissionRequest(e.id, storefix.TestRequestTokenA, "allow", "", store.WriterProcessDecide); err != nil || !ok {
			t.Fatalf("decide = %v, %v", ok, err)
		}
		if _, _, ok, err := e.s.AckRelayDecision(e.id, storefix.TestRequestTokenA, e.now, store.DefaultLockWait, nil); err != nil || !ok {
			t.Fatalf("ack = %v, %v", ok, err)
		}
	}}
	row, err := api.Get(s, e.view(), e.id)
	if err != nil || len(row.OutstandingPrompts) != 2 || len(row.FamilyOutstandingPrompts) != 2 ||
		len(row.UnprovenRequests) != 1 || len(row.PermissionRequests) != 1 {
		t.Fatalf("mixed final reading = %+v, %v; want two prompts and the earlier request", row, err)
	}
	var ownOff, familyOff *api.OutstandingPrompt
	for i := range row.OutstandingPrompts {
		prompt := &row.OutstandingPrompts[i]
		if prompt.Request == nil {
			ownOff = prompt
		} else if prompt.Kind != "open" || !reflect.DeepEqual(*prompt.Request, row.UnprovenRequests[0]) ||
			prompt.Request.Decision != nil || prompt.Request.Delivery != api.DeliveryNotConfirmed {
			t.Fatalf("mixed own request lost earlier JRS: %+v", prompt)
		}
	}
	for i := range row.FamilyOutstandingPrompts {
		prompt := &row.FamilyOutstandingPrompts[i]
		if prompt.InstanceID != e.id {
			t.Fatalf("mixed Family owner = %q; want %q", prompt.InstanceID, e.id)
		}
		if prompt.Request == nil {
			familyOff = &prompt.OutstandingPrompt
		} else if prompt.Kind != "answered_may_still_show" || prompt.Request.Decision == nil ||
			*prompt.Request.Decision != "allow" || prompt.Request.Delivery != api.DeliveryDelivered {
			t.Fatalf("mixed Family request lost later judgment: %+v", prompt)
		}
	}
	if ownOff == nil || familyOff == nil || !reflect.DeepEqual(ownOff, familyOff) ||
		ownOff.ToolName != "Write" || ownOff.ToolInput != `{"path":"final","n":9007199254740993}` ||
		ownOff.SubagentID == nil || *ownOff.SubagentID != "final-child" || ownOff.Kind != "open" {
		t.Fatalf("final off container = own %+v, Family %+v; want only the replacement Write prompt in both", ownOff, familyOff)
	}
}

// b.5to: non-busy Family read failures retain each verb's original empty envelope.
func TestFamilyPromptReadFailures(t *testing.T) {
	t.Parallel()
	e := newRelayEnv(t, relayEnvHook)
	wantErr := fmt.Errorf("family read: %w", sql.ErrConnDone)
	s := &familyBoundaryStore{narrowRecoveryStore: &narrowRecoveryStore{s: e.reads()}, familyErr: wantErr}
	list, err := api.List(s, e.view(), api.ListParams{})
	if err != wantErr || jsonOf(t, list) != `{"spawns":[]}` {
		t.Errorf("family List failure = %s, %v; want original error and empty list", jsonOf(t, list), err)
	}
	row, err := api.Get(s, e.view(), e.id)
	if err != wantErr || jsonOf(t, row) != emptyGetJSON {
		t.Errorf("family Get failure = %s, %v; want original error and complete empty row", jsonOf(t, row), err)
	}
}

// F15 "read again": a busy Family read preserves earlier results until the retry.
// b.5to D4/D6: a Family query refused with SQLITE_BUSY preserves the
// earlier envelope except for the documented unknown fields;
// following the read-again advice restores the populated result.
func TestAdviceFollow_F15_FamilyPromptsBusyReadAgain(t *testing.T) {
	t.Parallel()
	familyPromptsAvailability(t, false)
}

// b.fd9: a slow, uncontended Family query keeps the populated result, even
// past the former one-second execution allowance, for all three public reads.
func TestFamilyPromptsSlowReadFD9(t *testing.T) {
	t.Parallel()
	familyPromptsAvailability(t, true)
}

// familyPromptsSQLiteBusy obtains a real driver's SQLITE_BUSY for fault injection.
// Its separate temporary store uses the shared exclusive-lock fixture.
func familyPromptsSQLiteBusy(t *testing.T) error {
	t.Helper()
	path, err := apitest.InitStore(filepath.Join(t.TempDir(), "busy.db"))
	if err != nil {
		t.Fatal(err)
	}
	release := sqlitelockfix.HoldExclusive(t, path)
	defer release()
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	err = db.QueryRow("SELECT count(*) FROM store_meta").Scan(&count)
	var busy *sqlite.Error
	if !errors.As(err, &busy) || busy.Code()&0xff != sqlite3.SQLITE_BUSY {
		t.Fatalf("exclusive lock returned %v; want real SQLITE_BUSY", err)
	}
	return err
}

func familyPromptsAvailability(t *testing.T, slow bool) {
	t.Helper()
	var busyErr error
	if !slow {
		busyErr = familyPromptsSQLiteBusy(t)
	}
	for _, tc := range []struct {
		name, agent string
		relayOn     bool
		off         bool
	}{
		{"claude-off", store.AgentClaude, false, true},
		{"codex-off", store.AgentCodex, false, true},
		{"codex-on", store.AgentCodex, true, false},
		{"cursor-off", store.AgentCursor, false, false},
		{"droid-off", store.AgentDroid, false, false},
	} {
		for _, verb := range []string{"get", "get-many", "list"} {
			t.Run(tc.name+"/"+verb, func(t *testing.T) {
				t.Parallel()
				p := newKillEnv(t)
				now := p.clock.Now()
				p.pc.Set(relayEnvHook.PID, procfix.Alive(relayEnvHook.Starttime))
				opts := agentRowOpts(tc.agent, apitest.WithSessionHistory(apitest.SessionHistorySeed{
					SessionID: "earlier", JSONLPath: "/previous", RecordedAt: now.Add(-time.Hour),
				}))
				spec := killRowSpec{State: store.StateCheckPermission, RelayOn: tc.relayOn, Opts: opts}
				if tc.agent == store.AgentCursor {
					spec.SessionID = "synthetic-pane-session"
				}
				r := p.seedRow(t, spec)
				wantCount := 0
				if tc.agent != store.AgentDroid {
					storefix.SeedRelayRequest(t, p.st, r.ID, store.RelayRequest{RequestToken: storefix.TestRequestTokenA,
						ToolName: "Bash", ToolInput: `{"command":"ls"}`, Hook: relayEnvHook, SettledAt: now.Add(time.Hour)})
					wantCount++
				}
				if tc.off {
					offPermission(t, p.st, p.dbPath, r.ID, true)
					wantCount++
					if tc.agent == store.AgentClaude {
						if a := storefix.ApplyAgentHook(t, p.st, r.ID, "Stop", ""); !a.Applied {
							t.Fatalf("Stop = %+v", a)
						}
					}
				}
				sibling := p.seedRow(t, killRowSpec{State: store.StateCheckPermission, RelayOn: true, Opts: agentRowOpts(store.AgentCodex)})
				storefix.SeedRelayRequest(t, p.st, sibling.ID, store.RelayRequest{RequestToken: storefix.TestRequestTokenB,
					ToolName: "Read", ToolInput: `{"path":"sibling"}`, Hook: relayEnvHook, SettledAt: now.Add(time.Hour)})
				cfg := filepath.Join(t.TempDir(), "config.toml")
				// Keep settling and every observation clock fixed across reads.
				apitest.WriteKeysConfig(t, cfg, apitest.ConfigKeys{StateSettleMs: 1})
				c, _, err := p.clientFor(t, cfg)
				if err != nil {
					t.Fatal(err)
				}
				// b.p85: configure the Client before observing or starting its reads.
				restoreBudget := api.SetImmediateWorkBudgetForTest(c, 30*time.Second)
				defer restoreBudget()
				api.SetSelfPIDNSForTest(c, func() (string, bool) { return relayNS, true })
				read := func() (map[string]any, error) {
					switch verb {
					case "get":
						row, err := c.Get(r.ID)
						return paJSON(t, row), err
					case "get-many":
						rows, err := c.GetMany([]string{r.ID, sibling.ID})
						return paJSON(t, rows), err
					default:
						rows, err := c.List(api.ListParams{})
						return paJSON(t, rows), err
					}
				}
				free := make(chan struct{})
				elapsed := make(chan time.Duration, 1)
				var once sync.Once
				release := func() { once.Do(func() { close(free) }) }
				t.Cleanup(release)
				var injected, zeroBusy, watchdogReleased atomic.Bool
				var phase atomic.Int32 // baseline, injected, read-again
				var permissionRead [3]atomic.Bool
				var readWG sync.WaitGroup
				var watchdog *time.Timer
				stop, err := api.ObserveClientSQLiteForTest(c, func(d driver.Driver) driver.Driver {
					return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(ctx context.Context, q string) error {
						// b.p85: pin every phase's real incidental read without sleeping.
						if strings.HasPrefix(q, "SELECT ") && strings.Contains(q, "FROM permission_requests pr") &&
							strings.Contains(q, "WHERE pr.instance_id = ?") {
							current := phase.Load()
							permissionRead[current].Store(true)
							entered := time.Now()
							if deadline, ok := ctx.Deadline(); !ok || !deadline.After(entered.Add(1100*time.Millisecond)) {
								t.Errorf("phase %d permission SQL deadline = %v (bounded=%v); want more than 1.1s from query entry", current, deadline, ok)
							}
						}
						if strings.HasPrefix(q, "PRAGMA busy_timeout = ") {
							zeroBusy.Store(q == "PRAGMA busy_timeout = 0")
						}
						if phase.Load() == 1 && strings.HasPrefix(q, "WITH RECURSIVE family_prompt_source(") && injected.CompareAndSwap(false, true) {
							if !zeroBusy.Load() {
								return errors.New("Family read did not use zero SQLite busy timeout")
							}
							if !slow {
								return busyErr
							}
							// b.p85: a larger incidental budget must not hide a bounded Family scan.
							if deadline, ok := ctx.Deadline(); ok {
								t.Errorf("Family SQL acquired a fixed execution deadline: %v", deadline)
							}
							start := time.Now()
							timer := time.NewTimer(1250 * time.Millisecond)
							defer timer.Stop()
							select {
							case <-timer.C:
							case <-free:
							}
							elapsed <- time.Since(start)
						}
						return nil
					}})
				})
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					release()
					if watchdog != nil {
						watchdog.Stop()
					}
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					if err := stop(ctx); err != nil {
						t.Error(err)
					}
					if watchdogReleased.Load() {
						t.Error("watchdog released slow Family query")
					}
				}()
				// b.p85: join Client and Store work before stopping observation or restoring the field.
				defer func() {
					release()
					readWG.Wait()
					if err := api.WaitClientStoreForTest(c, r.ID, 10*time.Second); err != nil {
						t.Errorf("join Client store before restoring budget: %v", err)
					}
				}()
				baseline, err := read()
				if err != nil {
					t.Fatal(err)
				}
				want := paJSON(t, baseline) // Keep the uncontended result unmodified for the retry.
				if verb == "get" {
					if len(want["outstanding_prompts"].([]any)) != wantCount || len(want["family_outstanding_prompts"].([]any)) != wantCount {
						t.Fatalf("expected %d own and Family prompts: %v", wantCount, want)
					}
					if !slow {
						want["family_outstanding_prompts"] = nil
					}
					if !slow && tc.off {
						want["outstanding_prompts"] = nil
					}
				} else {
					rows := want["spawns"].([]any)
					if len(rows) != 2 {
						t.Fatalf("expected two rows: %v", want)
					}
					for i, value := range rows {
						row := value.(map[string]any)
						count := 1
						if row["instance_id"] == r.ID {
							count = wantCount
						}
						if verb == "list" {
							if row["prompt_marker"].(map[string]any)["count"] != float64(count) {
								t.Fatalf("expected marker count %d: %v", count, row)
							}
							if !slow {
								row["prompt_marker"] = nil
							}
						} else {
							if len(row["outstanding_prompts"].([]any)) != count || len(row["family_outstanding_prompts"].([]any)) != count {
								t.Fatalf("expected %d own and Family prompts: %v", count, row)
							}
							if !slow && i == 0 {
								row["family_outstanding_prompts"] = nil
								if tc.off {
									row["outstanding_prompts"] = nil
								}
							}
						}
					}
				}
				if slow {
					watchdog = time.AfterFunc(30*time.Second, func() { watchdogReleased.Store(true); release() })
					defer watchdog.Stop()
				}
				phase.Store(1)
				var got map[string]any
				if slow {
					type result struct {
						value map[string]any
						err   error
					}
					done := make(chan result, 1)
					readWG.Add(1)
					go func() {
						defer readWG.Done()
						value, err := read()
						done <- result{value, err}
					}()
					select {
					case result := <-done:
						got, err = result.value, result.err
					case <-time.After(10 * time.Second):
						t.Error("slow Family read did not finish within 10 seconds")
						release()
						select {
						case result := <-done:
							got, err = result.value, result.err
						case <-time.After(10 * time.Second):
							t.Fatal("slow Family read did not finish after release")
						}
					}
					select {
					case duration := <-elapsed:
						watchdog.Stop()
						t.Logf("Family query reached; parked %v at production budget", duration)
						if duration < 1250*time.Millisecond {
							t.Errorf("Family query parked only %v", duration)
						}
					case <-time.After(10 * time.Second):
						t.Fatal("Family query never left its targeted park")
					}
				} else {
					got, err = read()
				}
				if !injected.Load() {
					t.Fatal("Family query never reached fault injection")
				}
				if !slow && err == nil && verb != "list" {
					row := got
					if verb == "get-many" {
						rows, ok := got["spawns"].([]any)
						if !ok || len(rows) != 2 {
							t.Fatalf("busy GetMany lost its rows: %v", got)
						}
						row = rows[0].(map[string]any)
					}
					if unknown := row["outstanding_prompts"] == nil; unknown != tc.off {
						t.Errorf("busy own unknown = %v; want %v for stored %s relay_on=%v", unknown, tc.off, tc.agent, tc.relayOn)
					}
				}
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("Family %s slow=%v = %v, %v; want %v", verb, slow, got, err, want)
				}
				switch verb {
				case "get":
					adviceAssertManifest(t, verb, "outstanding_prompts", "read again")
					adviceAssertManifest(t, verb, "family_outstanding_prompts", "read again")
				case "get-many":
					adviceAssertManifest(t, verb, "spawns", "read again")
				case "list":
					adviceAssertManifest(t, verb, "spawns", "read again")
				}
				release()
				if err := api.WaitClientStoreForTest(c, r.ID, 10*time.Second); err != nil {
					t.Fatalf("join released Family read: %v", err)
				}
				phase.Store(2)
				got, err = read()
				if err != nil || !reflect.DeepEqual(got, baseline) {
					t.Errorf("read-again Family %s = %v, %v; want populated uncontended result: %v", verb, got, err, baseline)
				}
				for i, name := range []string{"baseline", "injected", "read-again"} {
					if !permissionRead[i].Load() {
						t.Errorf("%s never reached its non-Family permission SELECT", name)
					}
				}
			})
		}
	}
}

// b.5to: unsupported custom providers report unknown even for terminal rows;
// the existing state and own/unproven request contract remains available.
func TestFamilyPromptsAbsentCapability(t *testing.T) {
	t.Parallel()
	for _, state := range []string{store.StateCheckPermission, store.StateEnded, store.StateMissing} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			e := newRelayEnv(t, relayEnvHook)
			if state != store.StateCheckPermission {
				if err := seedAgentState(e.s, e.dbPath, e.id, state); err != nil {
					t.Fatal(err)
				}
			}
			s := &narrowRecoveryStore{s: e.reads()}
			list, err := api.List(s, e.view(), api.ListParams{})
			if err != nil || len(list.Spawns) != 1 || list.Spawns[0].InstanceID != e.id || list.Spawns[0].State != state {
				t.Fatalf("custom List = %+v, %v", list, err)
			}
			apitest.CheckLightListRow(t, paJSON(t, list.Spawns[0]))
			if marker, present := paJSON(t, list.Spawns[0])["prompt_marker"]; !present || marker != nil {
				t.Fatalf("custom prompt_marker = %v, present=%v; want explicit null", marker, present)
			}
			row, err := api.Get(s, e.view(), e.id)
			if err != nil || row.InstanceID != e.id || row.State != state {
				t.Fatalf("custom Get = %+v, %v", row, err)
			}
			wire := paJSON(t, row)
			for _, field := range []string{"outstanding_prompts", "family_outstanding_prompts"} {
				if value, present := wire[field]; !present || value != nil {
					t.Errorf("custom %s = %v, present=%v; want explicit null", field, value, present)
				}
			}
			wantRequests := 0
			if state == store.StateCheckPermission {
				wantRequests = 1
			}
			if row.PermissionRequests == nil || row.UnprovenRequests == nil || len(row.PermissionRequests) != wantRequests ||
				len(row.UnprovenRequests) != wantRequests {
				t.Fatalf("custom request lists changed: get=%+v list=%+v", row, list)
			}
			if wantRequests == 1 && (row.UnprovenRequests[0].RequestToken != storefix.TestRequestTokenA ||
				row.UnprovenRequests[0].Delivery != api.DeliveryNotConfirmed || !reflect.DeepEqual(row.PermissionRequests, row.UnprovenRequests)) {
				t.Fatalf("custom own request facts changed: %+v", row)
			}
		})
	}
}

// b.5to: judging a descendant never starts its fallback clock on an ancestor
// read; a subsequent owner read can commit it, and later summaries expose it.
func TestFamilyPromptsDoNotRecordDescendantFallback(t *testing.T) {
	t.Parallel()
	p := newCodexPAEnv(t)
	parent, err := apitest.SeedSpawn(p.dbPath, "", store.StateEnded, "", "off", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := apitest.SeedParentChild(p.dbPath, parent, p.r.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := p.client(t)
	api.SetSelfPIDNSForTest(c, func() (string, bool) { return relayNS, true })
	before := p.request(t, storefix.TestRequestTokenA)
	if !before.HookGoneAt.IsZero() || !before.FallbackAt.IsZero() || before.FallbackBasis != "" {
		t.Fatalf("fixture already has fallback facts: %+v", before)
	}
	// b.p85: direct public reads have incidental work too; never close this view.
	readStore := p.reads()
	readAncestor := func(many bool, wantGone *time.Time) {
		t.Helper()
		var row api.SpawnRow
		var err error
		if many {
			res, readErr := c.GetMany([]string{parent})
			if readErr != nil || len(res.Spawns) != 1 || len(res.NotFound) != 0 {
				t.Fatalf("ancestor GetMany = %+v, %v", res, readErr)
			}
			row = res.Spawns[0]
		} else {
			row, err = api.Get(readStore, p.view(), parent)
		}
		if err != nil || row.State != store.StateEnded || len(row.OutstandingPrompts) != 0 || len(row.FamilyOutstandingPrompts) != 1 {
			t.Fatalf("ancestor reading = %+v, %v", row, err)
		}
		family := row.FamilyOutstandingPrompts[0]
		if family.InstanceID != p.r.ID || family.Kind != "open" || family.Request == nil ||
			family.Request.RequestID != before.RequestID || family.Request.Delivery != api.DeliveryFallenBack ||
			aliveIs(family.Request.HookAlive) != "false" || !reflect.DeepEqual(family.Request.HookGoneAt, wantGone) {
			t.Fatalf("ancestor family = %+v request=%+v; want fallen_back with stored hook_gone_at %v", family, family.Request, wantGone)
		}
	}
	for _, many := range []bool{false, true} {
		readAncestor(many, nil)
		if after := p.request(t, storefix.TestRequestTokenA); !reflect.DeepEqual(after, before) {
			t.Fatalf("ancestor changed descendant request: before=%+v after=%+v", before, after)
		}
	}
	attempts, elapsed, committed := apitest.RepeatUntilCommitted(func() bool {
		if _, err := api.Get(readStore, p.view(), p.r.ID); err != nil {
			t.Fatal(err)
		}
		return !p.request(t, storefix.TestRequestTokenA).HookGoneAt.IsZero()
	})
	after := p.request(t, storefix.TestRequestTokenA)
	if !committed || !after.HookGoneAt.Equal(p.now) || !after.FallbackAt.Equal(p.now) || after.FallbackBasis != store.FallbackProcess {
		t.Fatalf("owner fallback = %+v after %d attempts over %s; want both clocks at %v", after, attempts, elapsed, p.now)
	}
	for _, many := range []bool{false, true} {
		readAncestor(many, &p.now)
	}
}

// TestReadersNeverWaitForTheWriteLock (b.146 problem 4 and the b.146
// property): with another process holding the write lock and the store's
// busy timeout at its largest, get-permission, get and get-many return at once
// with the request fallen back and no hook_gone_at; list returns a Light Row.
// All write none; once the lock is free a reader records hook_gone_at, and
// later readers report that first instant.
// b.p85: the held-writer reads and their elapsed bounds keep production Stores.
func TestReadersNeverWaitForTheWriteLock(t *testing.T) {
	t.Parallel()
	p := newPAEnv(t)
	e := &relayEnv{s: p.st, dbPath: p.dbPath, id: p.r.ID, pc: p.pc, ns: relayNS, now: p.now, settled: p.now.Add(time.Hour)}
	e.pc.Set(relayEnvHook.PID, procfix.Gone())
	cfg := filepath.Join(t.TempDir(), "config.toml")
	apitest.WriteKeysConfig(t, cfg, apitest.ConfigKeys{StoreBusyTimeoutMs: config.MaxStoreBusyTimeoutMs})
	c, _, err := p.clientFor(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// b.p85: GetMany's one-second return bound must keep production execution time.
	api.SetImmediateWorkBudgetForTest(c, 0)
	api.SetSelfPIDNSForTest(c, func() (string, bool) { return relayNS, true })
	slow, err := store.OpenWithBusyTimeout(e.dbPath, config.MaxStoreBusyTimeoutMs)
	if err != nil {
		t.Fatalf("OpenWithBusyTimeout: %v", err)
	}
	defer slow.Close()
	before := e.request(t)
	release := apitest.HoldWriteLock(t, e.dbPath, time.Minute)
	assertFamily := func(row api.SpawnRow) {
		t.Helper()
		if len(row.FamilyOutstandingPrompts) != 1 || len(row.UnprovenRequests) != 1 {
			t.Fatalf("held-lock family = %+v; want one request", row.FamilyOutstandingPrompts)
		}
		family := row.FamilyOutstandingPrompts[0]
		if family.InstanceID != e.id || family.Kind != "open" || family.Request == nil ||
			family.Request.HookGoneAt != nil || family.Request.Delivery != api.DeliveryFallenBack ||
			!reflect.DeepEqual(paJSON(t, family.Request), paJSON(t, row.UnprovenRequests[0])) {
			t.Fatalf("held-lock family = %+v; want unchanged fallen-back own request", family)
		}
	}

	readers := map[string]func() (*time.Time, string){
		"get-permission": func() (*time.Time, string) { r := e.getPermission(t, slow); return r.HookGoneAt, r.Delivery },
		"get": func() (*time.Time, string) {
			row, err := api.Get(slow, e.view(), e.id)
			if err != nil || len(row.PermissionRequests) != 1 {
				t.Fatalf("Get = %+v, %v", row.PermissionRequests, err)
			}
			prompts := assertOutstandingRequestCopies(t, row)
			if len(prompts) != 1 || prompts[0]["kind"] != "open" || prompts[0]["subagent_id"] != nil || row.UnprovenRequests[0].HookGoneAt != nil {
				t.Fatalf("held-lock prompts = %v; want one open request without hook_gone_at", prompts)
			}
			assertFamily(row)
			return row.PermissionRequests[0].HookGoneAt, row.PermissionRequests[0].Delivery
		},
		"get-many": func() (*time.Time, string) {
			res, err := c.GetMany([]string{e.id})
			if err != nil || len(res.Spawns) != 1 || len(res.NotFound) != 0 || len(res.Spawns[0].PermissionRequests) != 1 {
				t.Fatalf("GetMany = %+v, %v", res, err)
			}
			assertOutstandingRequestCopies(t, res.Spawns[0])
			assertFamily(res.Spawns[0])
			r := res.Spawns[0].PermissionRequests[0]
			return r.HookGoneAt, r.Delivery
		},
	}
	held := make(chan struct{})
	close(held)
	readUnderLease(t, held, release, func() {
		for name, read := range readers {
			start := time.Now()
			goneAt, delivery := read()
			if took := time.Since(start); took > time.Second {
				t.Errorf("%s took %v under a held write lock; want it at once", name, took)
			}
			if delivery != api.DeliveryFallenBack || goneAt != nil {
				t.Errorf("%s = delivery %q, hook_gone_at %v; want fallen_back with none recorded", name, delivery, goneAt)
			}
		}
		start := time.Now()
		res, err := api.List(slow, e.view(), api.ListParams{})
		if took := time.Since(start); took > time.Second {
			t.Errorf("list took %v under a held write lock; want it at once", took)
		}
		if err != nil || len(res.Spawns) != 1 || res.Spawns[0].InstanceID != e.id || res.Spawns[0].State != store.StateCheckPermission {
			t.Fatalf("List = %+v, %v; want the selected check_permission row", res.Spawns, err)
		}
		apitest.CheckLightListRow(t, paJSON(t, res.Spawns[0]))
		if marker := res.Spawns[0].PromptMarker; marker == nil || marker.Count != 1 || !reflect.DeepEqual(marker.OwnerIDs, []string{e.id}) {
			t.Fatalf("held-lock marker = %+v; want one prompt owned by %s", marker, e.id)
		}
	})
	release()
	if got := e.request(t).HookGoneAt; !got.IsZero() {
		t.Fatalf("hook_gone_at = %v after readers under a held lock; want none written", got)
	}
	if after := e.request(t); !after.FallbackAt.Equal(before.FallbackAt) || after.FallbackBasis != before.FallbackBasis {
		t.Fatalf("fallback clock changed under held writer: before=%+v after=%+v", before, after)
	}

	first := e.now
	trace := &hookGoneTrace{Store: slow}
	started := time.Now()
	var got *time.Time
	attempts, elapsed, committed := apitest.RepeatUntilCommitted(func() bool {
		got = e.getPermission(t, trace).HookGoneAt
		return got != nil && got.Equal(first)
	})
	if !committed {
		publicElapsed := time.Since(started)
		hookGoneFailureDiagnostics(t, e.dbPath, trace)
		t.Logf("first free public read elapsed=%v; RecordHookGone calls=%d at=%v maxWait=%v requestIDs=%v stored=%v elapsed=%v error=(%T) %v; GOMAXPROCS=%d NumCPU=%d",
			publicElapsed, trace.calls, trace.at, trace.maxWait, trace.requestIDs, trace.stored, trace.elapsed, trace.err, trace.err, runtime.GOMAXPROCS(0), runtime.NumCPU())
		t.Errorf("get-permission with the lock free: hook_gone_at = %v after %d attempts over %s; want %v recorded", got, attempts, elapsed, first)
	}
	e.now = e.now.Add(time.Minute)
	row, err := api.Get(e.s, e.view(), e.id)
	if err != nil || len(row.PermissionRequests) != 1 {
		t.Fatalf("get later = %+v, %v; want request A", row.PermissionRequests, err)
	}
	if got := row.PermissionRequests[0].HookGoneAt; got == nil || !got.Equal(first) {
		t.Errorf("get later hook_gone_at = %v; want %v, the first reader's", got, first)
	}
}

// TestReaderSkipsHookGoneWhileTheConnectionIsHeld (b.146 problem 4): when
// another call of this process holds the store's one connection once
// get-permission has read the request, the reader does not wait for it: it
// returns at once with the request fallen back and no hook_gone_at, having
// written none; once the connection is free a reader records it.
// b.p85: keep the slow owning Store for this held-pool deadline control.
func TestReaderSkipsHookGoneWhileTheConnectionIsHeld(t *testing.T) {
	t.Parallel()
	e := newRelayEnv(t, relayEnvHook)
	e.pc.Set(relayEnvHook.PID, procfix.Gone())
	slow, err := store.OpenWithBusyTimeout(e.dbPath, config.MaxStoreBusyTimeoutMs)
	if err != nil {
		t.Fatalf("OpenWithBusyTimeout: %v", err)
	}
	defer slow.Close()
	var (
		release func()
		heldAt  time.Time
		reads   int
	)
	res := e.getPermission(t, getPermissionReadsTwice{Store: slow, reads: &reads, at: 2, between: func() {
		release = holdStoreConnection(t, slow, apitest.HoldWriteLock(t, e.dbPath, time.Minute))
		heldAt = time.Now()
	}})
	took := time.Since(heldAt)
	release()

	if took > time.Second || res.Delivery != api.DeliveryFallenBack || res.HookGoneAt != nil {
		t.Errorf("get-permission = delivery %q, hook_gone_at %v, %v after the connection was taken; want fallen_back, none, at once",
			res.Delivery, res.HookGoneAt, took)
	}
	if got := e.request(t).HookGoneAt; !got.IsZero() {
		t.Fatalf("hook_gone_at = %v; want none written while the connection was held", got)
	}
	trace := &hookGoneTrace{Store: slow}
	if got := e.getPermission(t, trace).HookGoneAt; got == nil || !got.Equal(e.now) {
		if trace.err != nil {
			hookGoneFailureDiagnostics(t, e.dbPath, trace)
		}
		t.Errorf("get-permission with the connection free: hook_gone_at = %v; want %v recorded; RecordHookGone calls=%d at=%v maxWait=%v requestIDs=%v stored=%v elapsed=%v error=(%T) %v",
			got, e.now, trace.calls, trace.at, trace.maxWait, trace.requestIDs, trace.stored, trace.elapsed, trace.err, trace.err)
	}
}

// hookGoneTrace attributes a failed free read without changing the store result.
type hookGoneTrace struct {
	*store.Store
	calls      int
	at         time.Time
	maxWait    time.Duration
	requestIDs []int64
	stored     map[int64]time.Time
	elapsed    time.Duration
	err        error
}

func (s *hookGoneTrace) RecordHookGone(at time.Time, maxWait time.Duration, ids ...int64) (map[int64]time.Time, error) {
	start := time.Now()
	stored, err := s.Store.RecordHookGone(at, maxWait, ids...)
	s.elapsed = time.Since(start)
	s.calls++
	s.at, s.maxWait = at, maxWait
	s.requestIDs = append([]int64(nil), ids...)
	s.stored, s.err = stored, err
	return stored, err
}

// Capture after the failed call; this independent snapshot may observe later progress.
func hookGoneFailureDiagnostics(t *testing.T, path string, trace *hookGoneTrace) {
	t.Helper()
	stacks := make([]byte, 256<<10)
	n := runtime.Stack(stacks, true)
	t.Logf("hook-gone failure goroutines (truncated=%v):\n%s", n == len(stacks), stacks[:n])
	if len(trace.requestIDs) == 0 {
		t.Log("hook-gone raw readback: no request id captured")
		return
	}
	id := trace.requestIDs[0]
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	result := make(chan string, 1)
	go func() {
		db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(0)"}).String())
		if err != nil {
			result <- fmt.Sprintf("open error=%v", err)
			return
		}
		defer db.Close()
		var value sql.NullInt64
		err = db.QueryRowContext(ctx, "SELECT hook_gone_at FROM permission_requests WHERE request_id=?", id).Scan(&value)
		result <- fmt.Sprintf("requestID=%d hook_gone_at(raw milliseconds)=%v error=(%T) %v", id, value, err, err)
	}()
	select {
	case raw := <-result:
		t.Logf("hook-gone independent durable readback (max 200ms): %s", raw)
	case <-ctx.Done():
		t.Logf("hook-gone independent durable readback: diagnostic bound expired: %v; native worker may still be finishing", ctx.Err())
	}
}

// t2.sp6.2z.ej F3 (SR-4.3): a reader attempts the fallback write only when it
// stores something. Over a fallen-back request store.FallbackClock gives no
// clock, the first read records hook_gone_at at its instant in one write; over
// one with hook_gone_at stored and a clock, it records that clock in one write.
// Once stored, later reads attempt none, and get's observation reuses its one
// judged read. List's request assembly reads only requests awaiting an answer,
// so never a pane-answered one; its Light Rows contain no request details.
func TestReadersSkipFallbackWritesThatStoreNothing(t *testing.T) {
	t.Parallel()
	get := func(e *relayEnv, s *readLeaseStore) error {
		_, err := api.Get(s, e.view(), e.id)
		return err
	}
	list := func(e *relayEnv, s *readLeaseStore) error {
		_, err := api.List(s, e.view(), api.ListParams{})
		return err
	}
	answered := []apitest.PermissionOption{apitest.PermissionAnswer(store.PaneAnswerOutside)}
	preV7 := []apitest.PermissionOption{apitest.PermissionTimes(time.Time{}, time.Time{}, time.Time{}, time.Time{}, time.Time{}, ""),
		apitest.PermissionCreation("0001-01-01 00:00:00")}
	goneAt := displayAt.Add(-time.Second)
	goneStored := []apitest.PermissionOption{apitest.PermissionTimes(displayAt.Add(-time.Hour), time.Time{}, displayAt.Add(time.Hour), goneAt, time.Time{}, "")}
	for _, tc := range []struct {
		name                   string
		hook                   store.ProcessIdentity
		dead                   bool // the hook's process is gone
		facts                  []apitest.PermissionOption
		read                   func(*relayEnv, *readLeaseStore) error
		wantGone, wantFallback time.Time // stored once read; a fallback_at has basis process
	}{
		{"get, alive hook answered at the pane", relayEnvHook, false, answered, get, displayAt, time.Time{}},
		{"get, pre-v7 with zero created_at", store.ProcessIdentity{}, false, preV7, get, displayAt, time.Time{}},
		{"list, pre-v7 with zero created_at", store.ProcessIdentity{}, false, preV7, list, displayAt, time.Time{}},
		{"get, gone hook with hook_gone_at stored", relayEnvHook, true, goneStored, get, goneAt, goneAt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newRelayEnv(t, tc.hook)
			if tc.dead {
				e.pc.Set(relayEnvHook.PID, procfix.Gone())
			}
			e.now = displayAt
			requestFacts(t, e, tc.facts...)
			basis := ""
			if !tc.wantFallback.IsZero() {
				basis = store.FallbackProcess
			}
			for i, want := range []int{1, 0} {
				var (
					s        *readLeaseStore
					attempts int
					pr       store.PermissionRow
				)
				stored := func() bool {
					return pr.HookGoneAt.Equal(tc.wantGone) && pr.FallbackAt.Equal(tc.wantFallback) && pr.FallbackBasis == basis
				}
				// Read 1's write is zero-wait best effort and may lose the lock
				// race under load, so it repeats at the same injected time until
				// its write is stored (t2.sp6.2z.rd PM-E2); read 2 runs once.
				tries, elapsed, ok := apitest.RepeatUntilCommitted(func() bool {
					s = &readLeaseStore{observationReader: e.reads()}
					if err := tc.read(e, s); err != nil {
						t.Fatalf("read %d: %v", i+1, err)
					}
					attempts = 0
					for _, w := range s.writes {
						if w == "RecordPermissionFallbacks" {
							attempts++
						}
					}
					pr = e.request(t)
					return want == 0 || stored()
				})
				if !ok {
					t.Fatalf("read 1: fallback write never stored hook_gone_at %v, fallback_at %v %q in %d attempts over %v; "+
						"last attempt made %d fallback writes (writes %v), stored %v, %v %q",
						tc.wantGone, tc.wantFallback, basis, tries, elapsed, attempts, s.writes, pr.HookGoneAt, pr.FallbackAt, pr.FallbackBasis)
				}
				if tries > 1 {
					t.Logf("read 1: fallback write stored on attempt %d after %v", tries, elapsed)
				}
				if attempts != want || (want == 0 && s.reads != 2) || !stored() {
					t.Errorf("read %d: %d fallback writes, %d request reads, stored hook_gone_at %v, fallback_at %v %q; "+
						"want %d writes (2 reads, one judged read, when none), hook_gone_at %v, fallback_at %v %q",
						i+1, attempts, s.reads, pr.HookGoneAt, pr.FallbackAt, pr.FallbackBasis, want, tc.wantGone, tc.wantFallback, basis)
				}
				e.now = e.now.Add(time.Minute)
			}
		})
	}
}

// TestPreV7RequestsFallBackByTime (b.146 rule 5's compatibility clause): a
// request recorded before schema v7 (no hook identity, no settle instant, as
// the v6→v7 migration leaves one: internal/store's
// TestV7MigrationKeepsV6Rows) is judged by its created_at and the relay window:
// not_confirmed until created_at + window + 2 s (its confirm_by), then
// fallen_back while undecided and delivered once decided; a close's deny
// (find-missing's mark, the Spawn's SessionEnd) counts as no verdict, so it
// reads fallen_back too; its hook is never checked (hook_alive null).
func TestPreV7RequestsFallBackByTime(t *testing.T) {
	t.Parallel()
	decide := func(t *testing.T, s *store.Store, _ string) {
		if ok, err := s.DecidePermissionRequest("id-d-1", storefix.TestRequestTokenA, "allow", "", store.WriterProcessDecide); err != nil || !ok {
			t.Fatalf("decide = %v, %v", ok, err)
		}
	}
	end := func(t *testing.T, s *store.Store, dbPath string) {
		if err := seedAgentState(s, dbPath, "id-d-1", store.StateEnded); err != nil {
			t.Fatalf("SessionEnd: %v", err)
		}
	}
	mark := func(t *testing.T, s *store.Store, _ string) {
		sp, err := s.GetSpawn("id-d-1")
		if err != nil {
			t.Fatalf("GetSpawn: %v", err)
		}
		if _, res, err := readStoreForTest(s).MarkMissingIfSameLife("id-d-1", sp.Snapshot); err != nil || res != store.CondApplied {
			t.Fatalf("mark = %v, %v", res, err)
		}
	}
	for _, tc := range []struct {
		name   string
		after  func(t *testing.T, s *store.Store, dbPath string) // after the request is recorded; nil none
		at     time.Duration                                     // after confirm_by
		want   string
		reason string // request A's decision_reason then
	}{
		{"undecided, before confirm_by", nil, -time.Millisecond, api.DeliveryNotConfirmed, ""},
		{"undecided, at confirm_by", nil, 0, api.DeliveryFallenBack, ""},
		{"decided, before confirm_by", decide, -time.Millisecond, api.DeliveryNotConfirmed, ""},
		{"decided, at confirm_by", decide, 0, api.DeliveryDelivered, ""},
		{"the SessionEnd's deny, at confirm_by", end, 0, api.DeliveryFallenBack, store.DecisionReasonEnded},
		{"find-missing's deny, at confirm_by", mark, 0, api.DeliveryFallenBack, store.DecisionReasonFindMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, dbPath := apitest.SeedDecideFixture(t, "on")
			apitest.SeedPermissionRow(t, s, "id-d-1")
			pr, err := s.GetPermissionRequest("id-d-1", storefix.TestRequestTokenA)
			if err != nil || !pr.PreV7() {
				t.Fatalf("seeded request = %+v, %v; want one recorded before v7", pr, err)
			}
			if tc.after != nil {
				tc.after(t, s, dbPath)
			}
			if got, err := s.GetPermissionRequest("id-d-1", storefix.TestRequestTokenA); err != nil || got.DecisionReason != tc.reason {
				t.Fatalf("request A's decision_reason = %q, %v; want %q", got.DecisionReason, err, tc.reason)
			}
			const window = time.Hour
			confirmBy := pr.CreatedAt.Add(window + api.RelayKillSafetyMargin + api.CreatedAtResolution)
			now := confirmBy.Add(tc.at)
			view := api.RelayView{Procs: procfix.New(), PIDNamespace: func() (string, bool) { return relayNS, true },
				Now: func() time.Time { return now }, Window: window}

			res, err := api.GetPermission(readStoreForTest(s), view, api.GetPermissionParams{RequestToken: storefix.TestRequestTokenA})

			if err != nil || res.Delivery != tc.want || res.HookAlive != nil || !res.ConfirmBy.Equal(confirmBy) {
				t.Errorf("get-permission = delivery %q, hook_alive %s, confirm_by %v, %v; want %q, null, %v",
					res.Delivery, aliveIs(res.HookAlive), res.ConfirmBy, err, tc.want, confirmBy)
			}
		})
	}
}

// TestDeliveryFactsOnTheWire (b.146 rule 15): get-permission's result and each
// element of get's permission_requests and of get's
// unproven_requests carry every delivery fact as a JSON key, null when unset,
// never omitted; pane_answer is none and pane_as null before any pane answer
// (step 2b); proven_gone_at, proven_gone_how and unproven_since are null on
// an open request no hook has proven gone (step 2c).
func TestDeliveryFactsOnTheWire(t *testing.T) {
	t.Parallel()
	e := newRelayEnv(t, store.ProcessIdentity{})
	fromGet := e.listed(t)
	row, err := api.Get(e.reads(), e.view(), e.id)
	if err != nil || len(row.UnprovenRequests) != 1 {
		t.Fatalf("Get = unproven_requests %+v, %v; want request A", row.UnprovenRequests, err)
	}
	facts := []string{"delivery", "confirm_by", "hook_alive", "hook_gone_at", "attempted_decision", "attempted_at", "tool_use_id",
		"pane_answer", "pane_as", "proven_gone_at", "proven_gone_how", "unproven_since"}
	for name, v := range map[string]any{"get-permission": e.getPermission(t, e.reads()), "get's request": fromGet,
		"get's unproven request": row.UnprovenRequests[0]} {
		var m map[string]any
		if err := json.Unmarshal([]byte(jsonOf(t, v)), &m); err != nil {
			t.Fatalf("%s: unmarshal: %v", name, err)
		}
		var missing []string
		for _, k := range facts {
			if _, ok := m[k]; !ok {
				missing = append(missing, k)
			}
		}
		sort.Strings(missing)
		if len(missing) != 0 || m["delivery"] != api.DeliveryNotConfirmed || m["hook_alive"] != nil || m["attempted_decision"] != nil ||
			m["pane_answer"] != "none" || m["pane_as"] != nil || m["proven_gone_at"] != nil || m["proven_gone_how"] != nil ||
			m["unproven_since"] != nil {
			t.Errorf("%s JSON = %v; missing %v; want every delivery fact, hook_alive, attempted_decision, pane_as and the "+
				"proof fields null, pane_answer none", name, m, missing)
		}
	}
}

// TestClientJudgesHooksInItsOwnNamespace: the Client judges a recorded relay
// hook with its own start-time reader in its own pid namespace; another
// namespace, or one it cannot read, is "can't tell".
func TestClientJudgesHooksInItsOwnNamespace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ns    func() (string, bool)
		want  string
		alive string
	}{
		{"same namespace, hook gone", func() (string, bool) { return relayNS, true }, api.DeliveryFallenBack, "false"},
		{"another namespace", func() (string, bool) { return "pid:[4026532000]", true }, api.DeliveryNotConfirmed, "null"},
		{"namespace unreadable", func() (string, bool) { return "", false }, api.DeliveryNotConfirmed, "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := seedRelayRow(t, e)
			storefix.SeedRelayRequest(t, e.st, r.ID, store.RelayRequest{RequestToken: storefix.TestRequestTokenA, ToolName: "Bash",
				ToolInput: `{}`, Hook: relayEnvHook, SettledAt: e.clock.Now().Add(time.Hour)})
			c, _ := e.client(t)
			api.SetSelfPIDNSForTest(c, tc.ns) // e.pc lists no process: the hook's pid is gone

			res, err := c.GetPermission(api.GetPermissionParams{RequestToken: storefix.TestRequestTokenA})

			if err != nil || res.Delivery != tc.want || aliveIs(res.HookAlive) != tc.alive {
				t.Errorf("Client.GetPermission = delivery %q, hook_alive %s, %v; want %q, %s", res.Delivery, aliveIs(res.HookAlive), err, tc.want, tc.alive)
			}
		})
	}
}

// The original exported provider seam offers ordinary permission reads and a
// recorder, without opting into bounded reads, display or process recovery.
type narrowRecoveryStore struct {
	s             *store.Store
	beforeRefresh func()
	recorded      [][]int64
}

func (n *narrowRecoveryStore) GetSpawn(id string) (store.Spawn, error) { return n.s.GetSpawn(id) }
func (n *narrowRecoveryStore) ListSpawns(f api.ListFilters) ([]store.Spawn, error) {
	if f.IDs != nil && n.beforeRefresh != nil {
		f := n.beforeRefresh
		n.beforeRefresh = nil
		f()
	}
	return n.s.ListSpawns(f)
}
func (n *narrowRecoveryStore) ListSessionHistory(id string, life int64) ([]store.SessionHistoryEntry, error) {
	return n.s.ListSessionHistory(id, life)
}
func (n *narrowRecoveryStore) PermissionRequestsForSpawn(id string) ([]store.PermissionRow, error) {
	return n.s.PermissionRequestsForSpawn(id)
}
func (n *narrowRecoveryStore) OpenPermissionRequestsForSpawn(id string) ([]store.PermissionRow, error) {
	return n.s.OpenPermissionRequestsForSpawn(id)
}
func (n *narrowRecoveryStore) RecordHookGone(at time.Time, wait time.Duration, ids ...int64) (map[int64]time.Time, error) {
	n.recorded = append(n.recorded, append([]int64(nil), ids...))
	return n.s.RecordHookGone(at, wait, ids...)
}

// b.x9o: active reads must preserve offered persistence on narrow providers.
func TestRelayNarrowReadPersistsHookLoss(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{"get", "list"} {
		t.Run(surface, func(t *testing.T) {
			e := newRelayEnv(t, relayEnvHook)
			e.pc.Set(relayEnvHook.PID, procfix.Gone())
			before := e.request(t)
			s := &narrowRecoveryStore{s: e.reads()}
			readAt := e.now
			var row api.SpawnRow
			var err error
			if surface == "get" {
				row, err = api.Get(s, e.view(), e.id)
			} else {
				_, err = api.List(s, e.view(), api.ListParams{})
			}
			if err != nil {
				t.Fatal(err)
			}
			after := e.request(t)
			if !after.HookGoneAt.Equal(readAt) || after.Decision != before.Decision ||
				!after.DecidedAt.Equal(before.DecidedAt) || !after.DeliveredAt.Equal(before.DeliveredAt) ||
				!after.ProvenGoneAt.Equal(before.ProvenGoneAt) || after.Closed() != before.Closed() {
				t.Fatalf("hook loss not persisted without dispatch: before=%+v after=%+v", before, after)
			}
			if surface == "list" {
				// SR-8.4: get must read list's write, not rescue a missing one.
				e.now = readAt.Add(time.Minute)
				row, err = api.Get(s, e.view(), e.id)
			}
			if err != nil || len(row.PermissionRequests) != 1 {
				t.Fatalf("get readback = %+v, %v; want request A", row.PermissionRequests, err)
			}
			info := row.PermissionRequests[0]
			if info.RequestToken != storefix.TestRequestTokenA || info.Delivery != api.DeliveryFallenBack ||
				aliveIs(info.HookAlive) != "false" || info.HookGoneAt == nil || !info.HookGoneAt.Equal(readAt) {
				t.Fatalf("get readback = %+v; want request A fallen back at subject read %v", info, readAt)
			}
		})
	}
}

// b.x9o R5: final stored refresh invalidates the earlier judged-request cache.
// A newly admitted request must retain the original provider's recorder when
// response construction first judges it. The earlier sample saw a live hook.
func TestRelayNarrowReadPersistsLateHookLoss(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{"get", "list"} {
		t.Run(surface, func(t *testing.T) {
			e := newRelayEnv(t, relayEnvHook)
			readAt := e.now
			before := map[string]store.PermissionRow{storefix.TestRequestTokenA: e.request(t)}
			s := &narrowRecoveryStore{s: e.reads()}
			admitted := false
			s.beforeRefresh = func() {
				if len(s.recorded) != 0 {
					t.Fatalf("alive hook produced fallback persistence: %v", s.recorded)
				}
				storefix.SeedRelayRequest(t, e.s, e.id, store.RelayRequest{RequestToken: storefix.TestRequestTokenB,
					ToolName: "Read", ToolInput: `{}`, Hook: relayEnvHook, SettledAt: e.settled})
				request, err := e.s.GetPermissionRequest(e.id, storefix.TestRequestTokenB)
				if err != nil {
					t.Fatal(err)
				}
				before[storefix.TestRequestTokenB] = request
				e.pc.Set(relayEnvHook.PID, procfix.Gone())
				admitted = true
			}
			var requests []api.PermissionRequestInfo
			if surface == "get" {
				row, err := api.Get(s, e.view(), e.id)
				if err != nil {
					t.Fatal(err)
				}
				requests = row.PermissionRequests
			} else {
				rows, err := api.List(s, e.view(), api.ListParams{})
				if err != nil || len(rows.Spawns) != 1 {
					t.Fatalf("list = %+v %v", rows, err)
				}
				if !admitted || len(s.recorded) != 1 || len(s.recorded[0]) != 2 {
					t.Fatalf("list late admission=%v recorder calls=%v; want both requests recorded before get", admitted, s.recorded)
				}
				// Only the read clock changes: a get write would have a different time.
				e.now = readAt.Add(time.Minute)
				row, err := api.Get(s, e.view(), e.id)
				if err != nil {
					t.Fatal(err)
				}
				requests = row.PermissionRequests
			}
			if !admitted || len(requests) != 2 || len(s.recorded) != 1 || len(s.recorded[0]) != 2 {
				t.Fatalf("late admission=%v requests=%+v recorder calls=%v", admitted, requests, s.recorded)
			}
			seen := map[string]bool{}
			for _, info := range requests {
				prior, ok := before[info.RequestToken]
				if !ok || seen[info.RequestToken] || info.Delivery != api.DeliveryFallenBack || aliveIs(info.HookAlive) != "false" ||
					info.HookGoneAt == nil || !info.HookGoneAt.Equal(readAt) {
					t.Fatalf("late request projection=%+v", info)
				}
				seen[info.RequestToken] = true
				after, err := e.s.GetPermissionRequest(e.id, info.RequestToken)
				if err != nil || !after.HookGoneAt.Equal(readAt) || after.Decision != prior.Decision ||
					!after.DecidedAt.Equal(prior.DecidedAt) || !after.DeliveredAt.Equal(prior.DeliveredAt) ||
					!after.ProvenGoneAt.Equal(prior.ProvenGoneAt) || after.Closed() != prior.Closed() {
					t.Fatalf("late hook loss not persisted without answer authority: before=%+v after=%+v err=%v", prior, after, err)
				}
			}
		})
	}
}

// SR-8.4: list persists fallback clocks for both open and answered-but-unproven
// requests. Inspect the store before get, whose own writes could hide a regression.
func TestListPersistsFallbackBeforeGet(t *testing.T) {
	t.Parallel()
	for _, state := range []string{store.StateCheckPermission, store.StateWorking} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			e := newRelayEnv(t, relayEnvHook)
			if state == store.StateWorking {
				requestFacts(t, e, apitest.PermissionAnswer(store.PaneAnswerOutside))
				if err := storefix.WithSeedPane(e.dbPath, e.id, func(gate store.HookGate) error {
					return storefix.SeedAgentWrites(e.s, gate, e.id, "", state)
				}); err != nil {
					t.Fatal(err)
				}
			}
			e.pc.Set(relayEnvHook.PID, procfix.Gone())
			before := e.request(t)
			if before.AwaitsAnswer() != (state == store.StateCheckPermission) || !before.ProvenGoneAt.IsZero() ||
				!before.HookGoneAt.IsZero() || !before.FallbackAt.IsZero() || before.FallbackBasis != "" {
				t.Fatalf("request setup = %+v; want unproven with no fallback clocks", before)
			}
			listAt := e.now
			var stored store.PermissionRow
			tries, elapsed, committed := apitest.RepeatUntilCommitted(func() bool {
				rows, err := api.List(e.reads(), e.view(), api.ListParams{})
				if err != nil || len(rows.Spawns) != 1 || rows.Spawns[0].InstanceID != e.id || rows.Spawns[0].State != state {
					t.Fatalf("list = %+v, %v; want %s in %s", rows.Spawns, err, e.id, state)
				}
				stored = e.request(t)
				return !stored.HookGoneAt.IsZero() && !stored.FallbackAt.IsZero()
			})
			if !committed || !stored.HookGoneAt.Equal(listAt) || !stored.FallbackAt.Equal(listAt) || stored.FallbackBasis != store.FallbackProcess {
				t.Fatalf("list fallback before get: hook_gone_at=%v fallback_at=%v basis=%q; want %v, %v, %q (%d attempts over %v)",
					stored.HookGoneAt, stored.FallbackAt, stored.FallbackBasis, listAt, listAt, store.FallbackProcess, tries, elapsed)
			}

			e.now = listAt.Add(time.Minute)
			row, err := api.Get(e.reads(), e.view(), e.id)
			if err != nil || row.State != state || len(row.UnprovenRequests) != 1 {
				t.Fatalf("get readback = %+v, %v; want one unproven request in %s", row, err, state)
			}
			requests := row.PermissionRequests
			if state == store.StateWorking {
				if len(requests) != 0 {
					t.Fatalf("answered request still awaits an answer: %+v", requests)
				}
				requests = row.UnprovenRequests
			}
			if len(requests) != 1 || requests[0].RequestToken != before.RequestToken || row.UnprovenRequests[0].RequestToken != before.RequestToken {
				t.Fatalf("get request membership: open=%+v unproven=%+v; want A", row.PermissionRequests, row.UnprovenRequests)
			}
			info := requests[0]
			if info.Delivery != api.DeliveryFallenBack || aliveIs(info.HookAlive) != "false" ||
				info.HookGoneAt == nil || !info.HookGoneAt.Equal(listAt) || !info.ConfirmBy.Equal(e.settled) ||
				info.PaneAnswer != before.PaneAnswer || info.ProvenGoneAt != nil || info.ProvenGoneHow != nil {
				t.Fatalf("get readback = %+v; want saved fallback at list time %v and unchanged answer/proof", info, listAt)
			}
			for _, after := range []store.PermissionRow{stored, e.request(t)} {
				if !after.HookGoneAt.Equal(listAt) || !after.FallbackAt.Equal(listAt) || after.FallbackBasis != store.FallbackProcess ||
					after.Decision != before.Decision || !after.DecidedAt.Equal(before.DecidedAt) ||
					!after.DeliveredAt.Equal(before.DeliveredAt) || !after.ProvenGoneAt.Equal(before.ProvenGoneAt) ||
					after.Closed() != before.Closed() || after.PaneAnswer != before.PaneAnswer {
					t.Fatalf("read changed answer/proof or fallback clocks: before=%+v after=%+v", before, after)
				}
			}
		})
	}
}
