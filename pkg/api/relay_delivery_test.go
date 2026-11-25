package api_test

// relay_delivery_test.go — a permission request's delivery facts (b.146 rules
// 5, 14 and 15) as get-permission, get and list report them: rule 14's
// liveness table, the check-before-read order, readers that never wait for
// the write lock (problem 4) and hook_gone_at, the facts on the wire, and
// requests recorded before schema v7, judged by time. Seeds: a relay-on row in
// check_permission whose request a relay hook recorded
// (storefix.SeedRelayRequest), a process fake and a clock to judge it with.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"runtime"
	"sort"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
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

// listed returns request A's element of get's and of list's permission_requests
// (nil when the row lists none).
func (e *relayEnv) listed(t *testing.T) (fromGet, fromList *api.PermissionRequestInfo) {
	t.Helper()
	row, err := api.Get(e.s, e.view(), e.id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	res, err := api.List(e.s, e.view(), api.ListParams{})
	if err != nil || len(res.Spawns) != 1 {
		t.Fatalf("List = %+v, %v; want the one row", res.Spawns, err)
	}
	if len(row.PermissionRequests) == 1 {
		fromGet = &row.PermissionRequests[0]
	}
	if reqs := res.Spawns[0].PermissionRequests; len(reqs) == 1 {
		fromList = &reqs[0]
	}
	return fromGet, fromList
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
// get-permission, get and list report the same facts; a reader that finds a
// request fallen back records hook_gone_at.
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

			fromGet, fromList := e.listed(t)
			res := e.getPermission(t, e.s)

			if res.Delivery != tc.want || aliveIs(res.HookAlive) != tc.alive || !res.ConfirmBy.Equal(e.settled) ||
				res.ToolUseID == nil || *res.ToolUseID != "toolu_01" {
				t.Errorf("get-permission = delivery %q, hook_alive %s, confirm_by %v, tool_use_id %v; want %q, %s, %v, toolu_01",
					res.Delivery, aliveIs(res.HookAlive), res.ConfirmBy, res.ToolUseID, tc.want, tc.alive, e.settled)
			}
			if gone := res.HookGoneAt != nil; gone != (tc.want == api.DeliveryFallenBack) || gone && !res.HookGoneAt.Equal(e.now) {
				t.Errorf("hook_gone_at = %v; want %v only when fallen back", res.HookGoneAt, e.now)
			}
			for reader, got := range map[string]*api.PermissionRequestInfo{"get": fromGet, "list": fromList} {
				switch {
				case tc.acked && got != nil:
					t.Errorf("%s lists the acked request %+v; want none (no request awaits an answer)", reader, got)
				case !tc.acked && (got == nil || got.Delivery != tc.want || aliveIs(got.HookAlive) != tc.alive || !got.ConfirmBy.Equal(e.settled)):
					t.Errorf("%s's request = %+v; want delivery %q, hook_alive %s, confirm_by %v", reader, got, tc.want, tc.alive, e.settled)
				}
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
	res := e.getPermission(t, getPermissionReadsTwice{Store: e.s, reads: &reads, between: func() {
		if _, _, ok, err := e.s.AckRelayDecision(e.id, storefix.TestRequestTokenA, e.now, store.DefaultLockWait, nil); err != nil || !ok {
			t.Errorf("the hook's ack = %v, %v", ok, err)
		}
		e.pc.Set(relayEnvHook.PID, procfix.Gone())
	}})

	if res.Delivery != api.DeliveryDelivered || res.HookGoneAt != nil {
		t.Errorf("get-permission = delivery %q, hook_gone_at %v; want delivered, none", res.Delivery, res.HookGoneAt)
	}
}

// TestReadersNeverWaitForTheWriteLock (b.146 problem 4 and the b.146
// property): with another process holding the write lock and the store's
// busy timeout at its largest, get-permission, get and list return at once
// with the request fallen back and no hook_gone_at, and write none; once the
// lock is free a reader records hook_gone_at, and later readers report that
// first instant.
func TestReadersNeverWaitForTheWriteLock(t *testing.T) {
	t.Parallel()
	e := newRelayEnv(t, relayEnvHook)
	e.pc.Set(relayEnvHook.PID, procfix.Gone())
	slow, err := store.OpenWithBusyTimeout(e.dbPath, config.MaxStoreBusyTimeoutMs)
	if err != nil {
		t.Fatalf("OpenWithBusyTimeout: %v", err)
	}
	defer slow.Close()
	release := apitest.HoldWriteLock(t, e.dbPath, time.Minute)

	readers := map[string]func() (*time.Time, string){
		"get-permission": func() (*time.Time, string) { r := e.getPermission(t, slow); return r.HookGoneAt, r.Delivery },
		"get": func() (*time.Time, string) {
			row, err := api.Get(slow, e.view(), e.id)
			if err != nil || len(row.PermissionRequests) != 1 {
				t.Fatalf("Get = %+v, %v", row.PermissionRequests, err)
			}
			return row.PermissionRequests[0].HookGoneAt, row.PermissionRequests[0].Delivery
		},
		"list": func() (*time.Time, string) {
			res, err := api.List(slow, e.view(), api.ListParams{})
			if err != nil || len(res.Spawns) != 1 || len(res.Spawns[0].PermissionRequests) != 1 {
				t.Fatalf("List = %+v, %v", res.Spawns, err)
			}
			r := res.Spawns[0].PermissionRequests[0]
			return r.HookGoneAt, r.Delivery
		},
	}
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
	release()
	if got := e.request(t).HookGoneAt; !got.IsZero() {
		t.Fatalf("hook_gone_at = %v after readers under a held lock; want none written", got)
	}

	first := e.now
	trace := &hookGoneTrace{Store: slow}
	started := time.Now()
	if got := e.getPermission(t, trace).HookGoneAt; got == nil || !got.Equal(first) {
		publicElapsed := time.Since(started)
		hookGoneFailureDiagnostics(t, e.dbPath, trace)
		t.Logf("first free public read elapsed=%v; RecordHookGone calls=%d at=%v maxWait=%v requestIDs=%v stored=%v elapsed=%v error=(%T) %v; GOMAXPROCS=%d NumCPU=%d",
			publicElapsed, trace.calls, trace.at, trace.maxWait, trace.requestIDs, trace.stored, trace.elapsed, trace.err, trace.err, runtime.GOMAXPROCS(0), runtime.NumCPU())
		t.Errorf("get-permission with the lock free: hook_gone_at = %v; want %v recorded", got, first)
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
// judged read. list shows only requests awaiting an answer, so never a
// pane-answered one.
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
					s = &readLeaseStore{observationReader: e.s}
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
		if _, res, err := s.MarkMissingIfSameLife("id-d-1", sp.Snapshot); err != nil || res != store.CondApplied {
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

			res, err := api.GetPermission(s, view, api.GetPermissionParams{RequestToken: storefix.TestRequestTokenA})

			if err != nil || res.Delivery != tc.want || res.HookAlive != nil || !res.ConfirmBy.Equal(confirmBy) {
				t.Errorf("get-permission = delivery %q, hook_alive %s, confirm_by %v, %v; want %q, null, %v",
					res.Delivery, aliveIs(res.HookAlive), res.ConfirmBy, err, tc.want, confirmBy)
			}
		})
	}
}

// TestDeliveryFactsOnTheWire (b.146 rule 15): get-permission's result and each
// element of get's and list's permission_requests and of get's
// unproven_requests carry every delivery fact as a JSON key, null when unset,
// never omitted; pane_answer is none and pane_as null before any pane answer
// (step 2b); proven_gone_at, proven_gone_how and unproven_since are null on
// an open request no hook has proven gone (step 2c).
func TestDeliveryFactsOnTheWire(t *testing.T) {
	t.Parallel()
	e := newRelayEnv(t, store.ProcessIdentity{})
	fromGet, fromList := e.listed(t)
	row, err := api.Get(e.s, e.view(), e.id)
	if err != nil || len(row.UnprovenRequests) != 1 {
		t.Fatalf("Get = unproven_requests %+v, %v; want request A", row.UnprovenRequests, err)
	}
	facts := []string{"delivery", "confirm_by", "hook_alive", "hook_gone_at", "attempted_decision", "attempted_at", "tool_use_id",
		"pane_answer", "pane_as", "proven_gone_at", "proven_gone_how", "unproven_since"}
	for name, v := range map[string]any{"get-permission": e.getPermission(t, e.s), "get's request": fromGet, "list's request": fromList,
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
			s := &narrowRecoveryStore{s: e.s}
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
			s := &narrowRecoveryStore{s: e.s}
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
				rows, err := api.List(e.s, e.view(), api.ListParams{})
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
			row, err := api.Get(e.s, e.view(), e.id)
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
