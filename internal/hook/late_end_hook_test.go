package hook_test

// b.iyw: each end effect must reject a positively superseded Claude prompt.
// Keep the effects independent so an early state assertion cannot hide a
// permission proof, steer admission, subagent write or filesystem wake.

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

const (
	latePromptA = "11111111-1111-4111-8111-111111111111"
	latePromptB = "22222222-2222-4222-8222-222222222222"
	latePromptC = "33333333-3333-4333-8333-333333333333"
)

var lateEndFixtures = []struct{ event, fixture string }{
	{"Stop", "stop.json"},
	{"StopFailure", "stop-failure-prompt-id.json"},
	{"Notification", "notification-idle-prompt-id.json"},
}

// Keep ownership of this round's fixture additions in this new file. The
// existing fixture inventory also validates these variants in the full suite.
func init() {
	payloadFixtures = append(payloadFixtures, []struct {
		agent, file, event, field, value, agentID string
	}{
		{"claude", "stop-failure-prompt-id.json", "StopFailure", "prompt_id", latePromptA, ""},
		{"claude", "notification-idle-prompt-id.json", "Notification", "prompt_id", latePromptA, ""},
	}...)
}

type lateEndCase struct {
	name    string
	starts  []string
	prompt  any // nil removes the optional field, as the existing fixtures do
	applies bool
}

var lateEndCases = []lateEndCase{
	{"late_A_during_B", []string{latePromptA, latePromptB}, latePromptA, false},
	{"late_A_during_C", []string{latePromptA, latePromptB, latePromptC}, latePromptA, false},
	{"current_B", []string{latePromptA, latePromptB}, latePromptB, true},
	{"missing_ID", []string{latePromptA, latePromptB}, nil, true},
	{"invalid_ID", []string{latePromptA, latePromptB}, "not-a-uuid", true},
	{"non_string_ID", []string{latePromptA, latePromptB}, 42, true},
	// A's end and B's start were lost. Inequality alone is not ordering.
	{"lost_B_start", []string{latePromptA}, latePromptB, true},
}

func lateStart(t *testing.T, e *wakeEnv, prompt string) {
	t.Helper()
	e.fire(t, e.payload(t, "user-prompt-submit.json", map[string]any{"prompt_id": prompt}))
}

func lateEnv(t *testing.T, tc lateEndCase, opts ...apitest.SpawnOption) *wakeEnv {
	t.Helper()
	e := newWakeEnv(t, store.StateWaiting, opts...)
	for _, prompt := range tc.starts {
		lateStart(t, e, prompt)
	}
	e.tick(0)
	if row := mustGetSpawn(t, e.st, e.id); row.State != store.StateWorking || row.TurnStarts != int64(len(tc.starts)) {
		t.Fatalf("starts did not establish the running turn: state %s, starts %d", row.State, row.TurnStarts)
	}
	return e
}

func TestClaudeLateEndState(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, tc := range lateEndCases {
			t.Run(end.event+"/"+tc.name, func(t *testing.T) {
				e := lateEnv(t, tc)
				before := mustGetSpawn(t, e.st, e.id)
				e.fire(t, e.payload(t, end.fixture, map[string]any{"prompt_id": tc.prompt}))
				after := mustGetSpawn(t, e.st, e.id)
				if tc.applies {
					if after.State != store.StateWaiting || after.RowVersion <= before.RowVersion {
						t.Errorf("eligible end: state %s, version %d; want waiting and version > %d", after.State, after.RowVersion, before.RowVersion)
					}
					return
				}
				assertLateStateUnchanged(t, before, after)
			})
		}
	}
}

func assertLateStateUnchanged(t *testing.T, before, after store.Spawn) {
	t.Helper()
	if after.State != before.State {
		t.Errorf("stale end changed state %s -> %s", before.State, after.State)
	}
	if after.RowVersion != before.RowVersion {
		t.Errorf("stale end changed row version %d -> %d", before.RowVersion, after.RowVersion)
	}
	if after.IdleSince != before.IdleSince {
		t.Errorf("stale end changed idle_since %q -> %q", before.IdleSince, after.IdleSince)
	}
	if got, want := after.StateConfirmation(store.SettleRead{}), before.StateConfirmation(store.SettleRead{}); !reflect.DeepEqual(got, want) {
		t.Errorf("stale end changed confirmation: got %+v; want %+v", got, want)
	}
}

// TestClaudeLateEndState covers Notification's working -> waiting attempt;
// these cover unheld check_permission -> waiting and the idle soft refresh.
func TestClaudeLateEndNotificationBranches(t *testing.T) {
	for _, branch := range []string{"unheld_permission", "idle_soft_refresh"} {
		t.Run(branch, func(t *testing.T) {
			e := lateEnv(t, lateEndCases[0], apitest.WithRelayMode("on"))
			switch branch {
			case "unheld_permission":
				storefix.ApplyAgentHook(t, e.st, e.id, "PermissionRequest", wakeSession)
			case "idle_soft_refresh":
				storefix.ApplyAgentHook(t, e.st, e.id, "Stop", wakeSession)
			}
			before := mustGetSpawn(t, e.st, e.id)
			e.fire(t, e.payload(t, "notification-idle-prompt-id.json", map[string]any{"prompt_id": latePromptA}))
			assertLateStateUnchanged(t, before, mustGetSpawn(t, e.st, e.id))
		})
	}
}

func TestClaudeLateEndPermissionProof(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, tc := range lateEndCases {
			t.Run(end.event+"/"+tc.name, func(t *testing.T) {
				e := lateEnv(t, tc, apitest.WithRelayMode("on"))
				storefix.SeedRelayRequest(t, e.st, e.id, store.RelayRequest{
					RequestToken: storefix.TestRequestTokenA, ToolName: "Bash", ToolInput: `{}`,
					Hook: relayHookSelf, SettledAt: e.now().Add(-time.Second),
				})
				request := onlyRequest(t, e.st, e.id)
				if _, err := e.st.RecordPermissionFallbacks(e.now().Add(time.Second), store.DefaultLockWait,
					[]store.FallbackObservation{{RequestID: request.RequestID, ProcessGone: true}}); err != nil {
					t.Fatal(err)
				}
				request = onlyRequest(t, e.st, e.id)
				if request.ProvenGone() || request.Decision != "" || request.FallbackAt.IsZero() || request.HookGoneAt.IsZero() {
					t.Fatalf("want an open, undecided, fallen-back request: %+v", request)
				}
				// Store creation uses SQLite's wall clock. Move the injected hook
				// entry beyond its second instead of sleeping past the proof cut.
				entry := request.CreatedAt.Add(2 * time.Second)
				e.now = func() time.Time { return entry }
				before := mustGetSpawn(t, e.st, e.id)
				lateRelayEnd(t, e, end.fixture, map[string]any{"prompt_id": tc.prompt})
				after := onlyRequest(t, e.st, e.id)
				if after.ProvenGone() != tc.applies {
					t.Errorf("turn_end proof = %v (%s); want %v", after.ProvenGone(), after.ProvenGoneHow, tc.applies)
				}
				if tc.applies && after.ProvenGoneHow != store.ProvenGoneTurnEnd {
					t.Errorf("proof source = %q; want turn_end", after.ProvenGoneHow)
				}
				if !tc.applies {
					assertLateStateUnchanged(t, before, mustGetSpawn(t, e.st, e.id))
				}
			})
		}
	}
}

// b.5to/b.iyw merge: relay-off proof must use the same current-turn fence as
// relay-on proof. Store tests separately interleave sampling and deletion.
func TestClaudeLateEndRelayOffProof(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, mode := range []string{"stale", "current"} {
			t.Run(end.event+"/"+mode, func(t *testing.T) {
				e := lateEnv(t, lateEndCases[0], apitest.WithRelayMode("off"))
				e.fire(t, e.payload(t, "permission-request.json", nil))
				records := readOffPrompts(t, e.db, e.id)
				if len(records) != 1 {
					t.Fatalf("relay-off records = %+v; want one", records)
				}
				entry := records[0].Created.Add(2 * time.Second)
				e.now = func() time.Time { return entry }
				prompt := latePromptB
				if mode == "stale" {
					prompt = latePromptA
				}
				e.fire(t, e.payload(t, end.fixture, map[string]any{"prompt_id": prompt}))
				if mode == "current" {
					assertOffPrompts(t, e.db, e.id, nil)
				} else {
					assertOffPrompts(t, e.db, e.id, records)
				}
			})
		}
	}
}

func lateRelayEnd(t *testing.T, e *wakeEnv, fixture string, fields map[string]any) {
	t.Helper()
	hc := hookConfig(envHook(e.id, "on"), e.parent)
	hc.Now, hc.Start = e.now, e.now()
	hc.RelayHookGone = func(store.PermissionRow) bool { return false }
	ssgHandleWith(t, e.st, hc, string(e.payload(t, fixture, fields)), newSilentLogger())
}

func TestClaudeLateEndWake(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, tc := range lateEndCases {
			t.Run(end.event+"/"+tc.name, func(t *testing.T) {
				e := lateEnv(t, tc)
				e.admit(t, "held", "must wait for the current turn")
				before := e.observe(t)
				if before.HeldCount != 1 || before.AwaitingTurnStart != 0 {
					t.Fatalf("wake setup = %+v; want Held 1, Awaiting 0", before)
				}
				touched := e.wakeMtime(t)
				e.fire(t, e.payload(t, end.fixture, map[string]any{"prompt_id": tc.prompt}))
				if got := touched(); got != tc.applies {
					t.Errorf("wake touched = %v; want %v", got, tc.applies)
				}
				if after := e.observe(t); after.HeldCount != 1 || after.AwaitingTurnStart != 0 {
					t.Errorf("end changed message custody: %+v", after)
				}
			})
		}
	}
}

func TestClaudeLateEndSteerEvidence(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, tc := range lateEndCases {
			t.Run(end.event+"/"+tc.name, func(t *testing.T) {
				e := lateEnv(t, tc)
				e.admitAs(t, "steer", strings.Repeat("a", 5000), store.BusySendSteerTurn, true)
				if e.steer(t) == "" {
					t.Fatal("setup wrote no steer")
				}
				e.tick(time.Second)
				if got := e.observe(t).AwaitingTurnStart; got != 1 {
					t.Fatalf("before end: awaiting %d; want 1", got)
				}
				e.fire(t, e.payload(t, end.fixture, map[string]any{"prompt_id": tc.prompt}))
				want := int64(1)
				if tc.applies && end.event != "Notification" {
					want = 0
				}
				if got := e.observe(t).AwaitingTurnStart; got != want {
					t.Errorf("steer awaiting = %d; want %d (Notification never admits steers)", got, want)
				}
			})
		}
	}
}

func TestClaudeLateEndSubagents(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, tc := range lateEndCases {
			t.Run(end.event+"/"+tc.name, func(t *testing.T) {
				e := lateEnv(t, tc)
				old := e.now().Add(-3 * time.Second).UnixMilli()
				if err := apitest.SeedSubagentLaunch(e.db, e.id, "toolu-current", apitest.WithClaimableOpenedAt(old)); err != nil {
					t.Fatal(err)
				}
				for _, id := range []string{"aconfirm-current", "aabsent-current"} {
					if err := apitest.SeedSubagent(e.db, e.id, id, apitest.WithSubagentConfirmed(false),
						apitest.WithSubagentRunMode("background"), apitest.WithSubagentOpenedAt(old)); err != nil {
						t.Fatal(err)
					}
				}
				before := readGateSubagents(t, e.db, e.id)
				e.fire(t, e.payload(t, end.fixture, map[string]any{
					"prompt_id":        tc.prompt,
					"background_tasks": []any{taskEntry("aconfirm-current", "Explore", nil), taskEntry("astale-only", "Explore", nil)},
				}))
				if !tc.applies || end.event == "Notification" {
					assertGateSubagentsUnchanged(t, e.db, e.id, before)
					return
				}
				after := readGateSubagents(t, e.db, e.id)
				if len(after.Launches) != 0 || len(after.Entries) != 3 {
					t.Errorf("eligible end: launches %d, entries %d; want 0, 3", len(after.Launches), len(after.Entries))
				}
				for _, entry := range after.Entries {
					if entry.SubagentID == "aabsent-current" {
						if entry.State != "lost" || entry.CloseReason != "absent_from_snapshot" {
							t.Errorf("unlisted entry not closed: %+v", entry)
						}
					} else if entry.Confirmed != int64(1) || entry.State != "running" {
						t.Errorf("listed entry not confirmed/running: %+v", entry)
					}
				}
			})
		}
	}
}

// Child events keep today's state behavior and never gain main-turn effects
// merely because their prompt_id happens to name an older prompt. Child Stop
// currently writes waiting; StopFailure and Notification only soft-refresh.
func TestClaudeLateEndChildControls(t *testing.T) {
	for _, end := range lateEndFixtures {
		t.Run(end.event, func(t *testing.T) {
			e := lateEnv(t, lateEndCases[0], apitest.WithRelayMode("on"))
			e.admitAs(t, "steer", "child must not admit this", store.BusySendSteerTurn, true)
			if e.steer(t) == "" {
				t.Fatal("setup wrote no steer")
			}
			e.admit(t, "held", "child must not wake this")
			storefix.SeedRelayRequest(t, e.st, e.id, store.RelayRequest{
				RequestToken: storefix.TestRequestTokenA, ToolName: "Bash", ToolInput: `{}`,
				Hook: relayHookSelf, SettledAt: e.now().Add(-time.Second),
			})
			request := onlyRequest(t, e.st, e.id)
			entry := request.CreatedAt.Add(2 * time.Second)
			e.now = func() time.Time { return entry }
			before := mustGetSpawn(t, e.st, e.id)
			touched := e.wakeMtime(t)
			lateRelayEnd(t, e, end.fixture, map[string]any{"prompt_id": latePromptA, "agent_id": "ahelper-fork"})
			wantState := before.State
			if end.event == "Stop" {
				wantState = store.StateWaiting
			}
			if after := mustGetSpawn(t, e.st, e.id); after.State != wantState {
				t.Errorf("child state = %s; want existing behavior %s", after.State, wantState)
			}
			if onlyRequest(t, e.st, e.id).ProvenGone() || touched() || e.observe(t).AwaitingTurnStart != 1 {
				t.Error("child supplied parent proof, wake, or steer admission")
			}
		})
	}
}

// busyStopStore marks only the ordinary state write: earlier permission-proof
// writes may also meet the held lock, but must not release this test's barrier.
type busyStopStore struct {
	*store.Store
	applying atomic.Bool
}

func (s *busyStopStore) ApplyHookTransitionResult(id string, gate store.HookGate, state string, soft bool, event, path string, present bool) (store.UpsertOutcome, store.HookApplied, error) {
	s.applying.Store(true)
	return s.Store.ApplyHookTransitionResult(id, gate, state, soft, event, path, present)
}

// stopAfterBusy keeps a real writer locked until Stop's ordinary write has
// exhausted SQLite's busy timeout. afterRelease runs before that failure returns
// to Handle, so a competing start deterministically precedes any Stop retry.
func stopAfterBusy(t *testing.T, e *wakeEnv, afterRelease func()) {
	t.Helper()
	st, err := store.OpenWithBusyTimeout(e.db, 200)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	seam := &busyStopStore{Store: st}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	busy, resume := make(chan struct{}), make(chan struct{})
	var blocked atomic.Bool
	var once sync.Once
	unblock := func() { once.Do(func() { close(resume) }) }
	defer unblock()
	stop, err := store.ObserveSQLiteForTest(st, func(d driver.Driver) driver.Driver {
		return sqliteobserve.Wrap(d, sqliteobserve.Hooks{AfterExec: func(_ context.Context, q string, err error) {
			var sqliteErr interface{ Code() int }
			if q == "BEGIN IMMEDIATE" && seam.applying.Load() && errors.As(err, &sqliteErr) &&
				sqliteErr.Code()&0xff == 5 && blocked.CompareAndSwap(false, true) {
				close(busy)
				select {
				case <-resume:
				case <-ctx.Done():
				}
			}
		}})
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		unblock()
		if err := stop(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	// Open the observed connection before locking; connection setup is not
	// the write whose failure this regression exercises.
	mustGetSpawn(t, st, e.id)
	release := apitest.HoldWriteLock(t, e.db, 30*time.Second)
	defer release()
	hc := hookConfig(envHook(e.id, ""), e.parent)
	hc.Start = hc.Now()
	hc.Self = wakeHelper
	var stdout, stderr bytes.Buffer
	hc.Stderr = &stderr
	payload := e.payload(t, "stop.json", map[string]any{"prompt_id": nil})
	done := make(chan struct{})
	var hookErr error
	go func() {
		defer close(done)
		hookErr = hook.Handle(ctx, bytes.NewReader(payload), &stdout, seam, hc, newSilentLogger())
	}()
	defer func() {
		release()
		unblock()
		cancel()
		<-done
	}()
	select {
	case <-busy:
	case <-done:
		t.Fatalf("Stop returned before its state write met SQLITE_BUSY: %v", hookErr)
	case <-ctx.Done():
		t.Fatal("Stop never reached the contended state write")
	}
	release()
	if afterRelease != nil {
		afterRelease()
	}
	unblock()
	select {
	case <-done:
		if hookErr != nil || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("Stop = %v, stdout %q, stderr %q; want nil and no output", hookErr, stdout.String(), stderr.String())
		}
	case <-ctx.Done():
		t.Fatal("Stop did not finish after the writer released its lock")
	}
}

// b.6pa, regression 1: an uncovered Claude Stop must survive a real busy
// failure in the same Handle call, with its normal agent_event confirmation.
func TestClaudeStopRetriesBusyStore(t *testing.T) {
	id := "busy-stop-" + t.Name()
	st, db := ssgSeed(t, id, store.StateWaiting, wakeSession, apitest.WithBusySendCapabilities(nil))
	e := &wakeEnv{st: st, db: db, id: id, parent: agentParent(t, st, id)}
	lateStart(t, e, latePromptA)
	if before := mustGetSpawn(t, st, id); before.State != store.StateWorking || before.TurnStarts != 1 {
		t.Fatalf("start did not establish the running turn: state %s, starts %d", before.State, before.TurnStarts)
	}
	stopAfterBusy(t, e, nil)
	row := mustGetSpawn(t, st, id)
	if confirmation := row.StateConfirmation(store.SettleRead{}); row.State != store.StateWaiting ||
		confirmation.Status != store.ConfirmationConfirmed || confirmation.Source != "agent_event" {
		t.Errorf("Stop after busy: state %s, confirmation %+v; want waiting confirmed by agent_event", row.State, confirmation)
	}
}

// b.6pa, regression 2: recovery must run the ordinary post-write wake path;
// only the owned FileChanged callback emits the one complete Held prompt.
func TestClaudeBusyStopDeliversHeldPrompt(t *testing.T) {
	e := lateEnv(t, lateEndCase{starts: []string{latePromptA}})
	e.admit(t, "held", "deliver after the busy Stop\nwith the complete body")
	e.assertHeld(t, "held", store.BusySendWaitTurnRunning)
	starts := mustGetSpawn(t, e.st, e.id).TurnStarts
	touched := e.wakeMtime(t)
	stopAfterBusy(t, e, nil)
	if !touched() {
		t.Error("Stop after busy did not re-signal the owned wake")
	}
	if got, want := e.wake(t), "[agent-director: message 1 of 1]\ndeliver after the busy Stop\nwith the complete body"; got != want {
		t.Errorf("owned wake wrote %q; want exactly one complete prompt %q", got, want)
	}
	e.assertRaced(t, "held")
	if got := e.wake(t); got != "" {
		t.Errorf("repeated owned wake wrote %q; want no duplicate", got)
	}
	if got := mustGetSpawn(t, e.st, e.id).TurnStarts; got != starts {
		t.Errorf("delivery required a new turn start: got %d, want %d", got, starts)
	}
}

// b.6pa, regression 3: the retry must keep its entry generation even when a
// later main start has the same prompt ID or no ID. The positive control is
// red on main; the stale-start exclusions already pass there.
func TestClaudeBusyStopKeepsEntryGeneration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		later  bool
		prompt any
	}{
		{name: "no_later_start"},
		{name: "same_prompt_ID", later: true, prompt: latePromptA},
		{name: "missing_prompt_ID", later: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := lateEnv(t, lateEndCase{starts: []string{latePromptA}})
			e.admit(t, "held", "must wait for the current turn")
			before := mustGetSpawn(t, e.st, e.id)
			touched := e.wakeMtime(t)
			stopAfterBusy(t, e, func() {
				if tc.later {
					e.fire(t, e.payload(t, "user-prompt-submit.json", map[string]any{"prompt_id": tc.prompt}))
					before = mustGetSpawn(t, e.st, e.id)
					if before.State != store.StateWorking || before.TurnStarts != 2 {
						t.Fatalf("competing start did not commit: state %s, starts %d", before.State, before.TurnStarts)
					}
				}
			})
			after := mustGetSpawn(t, e.st, e.id)
			if !tc.later {
				if after.State != store.StateWaiting || !touched() {
					t.Errorf("positive control: state %s, wake touched %v; want waiting and re-signalled", after.State, touched())
				}
				return
			}
			assertLateStateUnchanged(t, before, after)
			if after.StateChangedMillis != before.StateChangedMillis || touched() {
				t.Errorf("stale Stop changed state clock %d -> %d or re-signalled wake (%v)", before.StateChangedMillis, after.StateChangedMillis, touched())
			}
			if got := e.wake(t); got != "" {
				t.Errorf("stale Stop let the wake deliver %q during the later turn", got)
			}
			e.assertHeld(t, "held", store.BusySendWaitTurnRunning)
		})
	}
}
