package hook_test

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"log"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

type retryStopStore struct {
	hook.HookStore
	fail             error
	failCount, calls int
	want             store.HookGate
	t                *testing.T
}

// b.6pa: without an injected Now, a historical receipt timestamp must not
// expire the main Stop writer before its first uncontended attempt.
func TestStopRetryWithoutNowIgnoresHistoricalStart(t *testing.T) {
	const id = "stop-without-now"
	st, _ := ssgSeed(t, id, store.StateWorking, wakeSession, apitest.WithBusySendCapabilities(nil))
	parent := agentParent(t, st, id)
	before := mustGetSpawn(t, st, id)
	hc := hookConfig(envHook(id, ""), parent)
	hc.Now = nil
	hc.Start = time.UnixMilli(1790000010000)
	gate := store.HookGate{Event: "Stop", ParentPID: parent.PID, ParentStart: parent.Start, SessionID: wakeSession}
	res := hook.ClassifyResult{Agent: store.AgentClaude, EventName: "Stop", NewState: store.StateWaiting}
	outcome, applied, err := hook.ApplyOrdinaryHookWithStopRetryForTest(context.Background(), st, hc, hc.Start, id, gate, res, "", false)
	if err != nil || outcome != store.UpsertUpdated || !applied.Applied {
		t.Errorf("uncontended Stop = %s, %+v, %v; want an applied update", outcome, applied, err)
	}
	after := mustGetSpawn(t, st, id)
	if after.RowVersion <= before.RowVersion || after.State != store.StateWaiting {
		t.Errorf("Stop row version/state = %d/%s; before %d/%s; want a newer waiting row", after.RowVersion, after.State, before.RowVersion, before.State)
	}
}

// b.6pa TR7: a supplied clock's already-expired budget must not be renewed.
func TestStopRetryWithNowKeepsExpiredStart(t *testing.T) {
	const id = "stop-with-expired-now"
	st, _ := ssgSeed(t, id, store.StateWorking, wakeSession, apitest.WithBusySendCapabilities(nil))
	parent := agentParent(t, st, id)
	before := mustGetSpawn(t, st, id)
	hc := hookConfig(envHook(id, ""), parent)
	hc.Start = hc.Now().Add(-hook.StopWriteWaitCapForTest - time.Second)
	gate := store.HookGate{Event: "Stop", ParentPID: parent.PID, ParentStart: parent.Start, SessionID: wakeSession}
	res := hook.ClassifyResult{Agent: store.AgentClaude, EventName: "Stop", NewState: store.StateWaiting}
	outcome, applied, err := hook.ApplyOrdinaryHookWithStopRetryForTest(context.Background(), st, hc, hc.Start, id, gate, res, "", false)
	if !errors.Is(err, context.DeadlineExceeded) || outcome != store.UpsertError || applied.Applied {
		t.Errorf("expired Stop = %s, %+v, %v; want deadline error and no application", outcome, applied, err)
	}
	after := mustGetSpawn(t, st, id)
	if after.RowVersion != before.RowVersion || after.State != before.State {
		t.Errorf("expired Stop changed row version/state = %d/%s; want %d/%s", after.RowVersion, after.State, before.RowVersion, before.State)
	}
	if sleeps := hookClock(t, hc).Sleeps(); len(sleeps) != 0 {
		t.Errorf("expired Stop slept: %v", sleeps)
	}
}

// b.6pa CR2: concrete Handle wiring must install the deadline/cleanup branch,
// survive a real failed attempt, and cut a native wait shorter than its allowance.
func TestConcreteStopRetryProductionWiring(t *testing.T) {
	for _, exhaust := range []bool{false, true} {
		name := "released_after_failed_attempt"
		if exhaust {
			name = "cap_exhausted"
		}
		t.Run(name, func(t *testing.T) {
			id := "concrete-stop-" + name
			seed, path := ssgSeed(t, id, store.StateWorking, wakeSession, apitest.WithBusySendCapabilities(nil))
			parent := agentParent(t, seed, id)
			busyMs := 5
			if exhaust {
				busyMs = 2000
			}
			st, err := store.OpenWithBusyTimeout(path, busyMs)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			var setups, restores, closed atomic.Int32
			var setupArmed, scopedAttempt atomic.Bool
			stop, err := store.ObserveSQLiteForTest(st, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
					if q == "PRAGMA busy_timeout = 0" {
						setupArmed.Store(true)
					}
					if q == "BEGIN IMMEDIATE" && setupArmed.CompareAndSwap(true, false) {
						setups.Add(1)
						scopedAttempt.Store(true)
					}
					if strings.HasPrefix(q, "PRAGMA busy_timeout = ") && q != "PRAGMA busy_timeout = 0" {
						setupArmed.Store(false)
						if scopedAttempt.Swap(false) {
							restores.Add(1)
						}
					}
					return nil
				}, Close: func() { closed.Add(1); setupArmed.Store(false); scopedAttempt.Store(false) }})
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := stop(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			mustGetSpawn(t, st, id)
			setups.Store(0)
			restores.Store(0)
			release := apitest.HoldWriteLock(t, path, 30*time.Second)
			defer release()
			hc := hookConfig(envHook(id, ""), parent)
			hc.Start = hc.Now()
			if exhaust {
				hc.Start = hc.Start.Add(-hook.StopWriteWaitCapForTest + 75*time.Millisecond)
			} else {
				atSleep(t, hc, 1, release)
			}
			e := &wakeEnv{st: st, db: path, id: id, parent: parent}
			payload := e.payload(t, "stop.json", map[string]any{"prompt_id": nil})
			var out, diagnostics bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			start := time.Now()
			err = hook.Handle(ctx, bytes.NewReader(payload), &out, st, hc, log.New(&diagnostics, "", 0))
			elapsed := time.Since(start)
			release()
			if err != nil || out.Len() != 0 {
				t.Fatalf("fail-open output: %q, %v", out.String(), err)
			}
			row := mustGetSpawn(t, st, id)
			if exhaust {
				if elapsed > time.Second || row.State != store.StateWorking || setups.Load() != 1 || closed.Load() == 0 || !strings.Contains(diagnostics.String(), "apply transition") {
					t.Fatalf("cap: elapsed=%v state=%s setups=%d closes=%d log=%q", elapsed, row.State, setups.Load(), closed.Load(), diagnostics.String())
				}
			} else {
				if row.State != store.StateWaiting || len(hookClock(t, hc).Sleeps()) != 1 || setups.Load() != 2 || restores.Load() != 2 {
					t.Fatalf("retry: state=%s sleeps=%v setups=%d restores=%d", row.State, hookClock(t, hc).Sleeps(), setups.Load(), restores.Load())
				}
			}
		})
	}
}

func (s *retryStopStore) ApplyHookTransitionResult(_ string, gate store.HookGate, _ string, _ bool, _, _ string, _ bool) (store.UpsertOutcome, store.HookApplied, error) {
	s.calls++
	if !reflect.DeepEqual(gate.WithWriteContext(nil), s.want) || gate.ClaudeEnd != s.want.ClaudeEnd {
		s.t.Fatal("retry changed the entry gate or sample")
	}
	if s.calls <= s.failCount {
		return store.UpsertError, store.HookApplied{}, s.fail
	}
	// A current-turn refusal is a completed attempt too, never retried.
	return store.UpsertNoChange, store.HookApplied{}, nil
}

// b.6pa: real BEGIN refusal supplies retry authority; fake time covers the cap
// and immediate busy answers without a multi-minute test or timing sleeps.
func TestStopWriteRetryBoundsAndErrors(t *testing.T) {
	st, path := ssgSeed(t, "retry-error", store.StateWorking, wakeSession, apitest.WithBusySendCapabilities(nil))
	parent := agentParent(t, st, "retry-error")
	short, err := store.OpenWithBusyTimeout(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer short.Close()
	gate := store.HookGate{Event: "Stop", ParentPID: parent.PID, ParentStart: parent.Start, SessionID: wakeSession}
	release := apitest.HoldWriteLock(t, path, 30*time.Second)
	_, _, busy := short.ApplyHookTransitionResult("retry-error", gate, store.StateWaiting, false, "Stop", "", false)
	release()
	if !store.BeginImmediateBusy(busy) {
		t.Fatalf("real BEGIN failure = %v", busy)
	}
	gate.ClaudeEnd = &store.ClaudeEndSample{}
	nonBusy := errors.New("commit: database is locked (5) (SQLITE_BUSY)")
	for _, tc := range []struct {
		name, agent string
		err         error
		failures    int
		age         time.Duration
		calls       int
		sleeps      []time.Duration
	}{
		{"refusal_after_busy", store.AgentClaude, busy, 1, 0, 2, []time.Duration{25 * time.Millisecond}},
		{"codex", store.AgentCodex, busy, 1, 0, 2, []time.Duration{25 * time.Millisecond}},
		{"cursor", store.AgentCursor, busy, 1, 0, 2, []time.Duration{25 * time.Millisecond}},
		{"non_busy_and_uncertain_commit", store.AgentClaude, nonBusy, 100, 0, 1, nil},
		{"cap_from_entry", store.AgentClaude, busy, 100, 540*time.Second - 10*time.Millisecond, 1, []time.Duration{10 * time.Millisecond}},
		{"codex_cap_from_entry", store.AgentCodex, busy, 100, 540*time.Second - 10*time.Millisecond, 1, []time.Duration{10 * time.Millisecond}},
		{"cursor_cap", store.AgentCursor, busy, 100, 4*time.Second - 10*time.Millisecond, 1, []time.Duration{10 * time.Millisecond}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hc := hookConfig(nil, parent)
			hc.Start = hc.Now().Add(-tc.age)
			fake := &retryStopStore{fail: tc.err, failCount: tc.failures, want: gate, t: t}
			res := hook.ClassifyResult{Agent: tc.agent, EventName: "Stop", NewState: store.StateWaiting}
			_, applied, err := hook.ApplyOrdinaryHookWithStopRetryForTest(context.Background(), fake, hc, hc.Start, "retry-error", gate, res, "", false)
			if fake.calls != tc.calls || !reflect.DeepEqual(hookClock(t, hc).Sleeps(), tc.sleeps) || applied.Applied {
				t.Fatalf("calls=%d sleeps=%v applied=%v", fake.calls, hookClock(t, hc).Sleeps(), applied)
			}
			if tc.failures >= tc.calls && !errors.Is(err, tc.err) || tc.failures < tc.calls && err != nil {
				t.Fatalf("final error=%v", err)
			}
		})
	}
}
