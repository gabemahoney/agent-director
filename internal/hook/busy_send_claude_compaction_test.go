package hook_test

import (
	"bytes"
	"context"
	"database/sql/driver"
	"maps"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
)

// compactionPayload reuses the route's session fixtures with the measured
// manual-compaction shapes. The prompt_id is shared metadata, not authority.
func (e *wakeEnv) compactionPayload(t *testing.T, event, trigger string, fields map[string]any) []byte {
	t.Helper()
	fixture := "user-prompt-submit.json"
	f := map[string]any{"hook_event_name": event, "prompt": nil, "agent_id": nil,
		"prompt_id": "39d17f6b-1111-4111-8111-111111111111", "trigger": trigger}
	switch event {
	case "SessionStart":
		fixture = "session-start-compact.json"
		f["transcript_path"], f["trigger"] = writeTranscript(t, wakeSession), nil
	case "SubagentStop":
		fixture = "subagent-stop.json"
		f["agent_id"], f["agent_type"], f["trigger"] = "a8d474ecc9b59d3f7", "", nil
		f["agent_transcript_path"] = "/x/" + wakeSession + "/subagents/agent-a8d474ecc9b59d3f7.jsonl"
		f["background_tasks"], f["session_crons"] = nil, nil
	}
	maps.Copy(f, fields)
	return e.payload(t, fixture, f)
}

func (e *wakeEnv) compactionHold(t *testing.T) *store.ClaudeCompactionSample {
	t.Helper()
	hold, err := e.st.ReadClaudeCompactionHold(e.id)
	if err != nil {
		t.Fatalf("ReadClaudeCompactionHold: %v", err)
	}
	return hold
}

func (e *wakeEnv) requireCompactionHold(t *testing.T) *store.ClaudeCompactionSample {
	t.Helper()
	hold := e.compactionHold(t)
	if hold == nil || !hold.Active {
		t.Fatalf("compaction hold = %+v; want an active owned hold", hold)
	}
	return hold
}

func (e *wakeEnv) assertCompactionWait(t *testing.T, request string) {
	t.Helper()
	e.assertHeld(t, request, store.BusySendWaitCompaction)
	if o := e.observe(t); o.FirstWait == nil || o.FirstWait.Reason != store.BusySendWaitCompaction {
		t.Errorf("first_wait = %+v; want compaction", o.FirstWait)
	}
}

// b.syg: manual /compact emits no submit or Stop. Its compaction subagent's
// stop cannot release the inbox; either completion order delivers once.
func TestClaudeCompactionHoldsOrdinaryWake(t *testing.T) {
	for _, first := range []string{"SessionStart", hook.EventNamePostCompact} {
		t.Run(first+"_first", func(t *testing.T) {
			e := newWakeEnv(t, store.StateWaiting)
			e.tick(0)
			touched := e.wakeMtime(t)
			e.fire(t, e.compactionPayload(t, hook.EventNamePreCompact, "manual", nil))
			e.admit(t, "first", "first\n多行 🦋")
			e.assertCompactionWait(t, "first")
			if got := e.wake(t); got != "" {
				t.Errorf("FileChanged during compaction wrote %q; want no output or ErrRewake", got)
			}
			if o := e.observe(t); o.HeldCount != 1 || o.HandoverCount != 0 || o.AwaitingTurnStart != 0 {
				t.Errorf("during compaction: %+v; want one Held, no handover or awaiting", o)
			}
			e.admit(t, "second", "second")
			e.assertHeld(t, "second", store.BusySendWaitEarlierMessage)
			e.fire(t, e.compactionPayload(t, "SubagentStop", "manual", nil))
			e.assertCompactionWait(t, "first")
			if got := e.wake(t); got != "" || touched() {
				t.Errorf("SubagentStop released ordinary work: output %q, hint %t", got, touched())
			}
			if got := mustGetSpawn(t, e.st, e.id).State; got != store.StateWaiting {
				t.Errorf("manual compaction state = %s; want waiting", got)
			}

			e.tick(time.Millisecond)
			e.fire(t, e.compactionPayload(t, first, "manual", nil))
			if hold := e.compactionHold(t); hold != nil {
				t.Errorf("completion retained hold: %+v", hold)
			}
			if !touched() {
				t.Error("eligible completion did not re-signal Held work")
			}
			const want = "[agent-director: message 1 of 2]\nfirst\n多行 🦋\n\n[agent-director: message 2 of 2]\nsecond"
			if got := e.wake(t); got != want {
				t.Fatalf("completed compaction wake = %q; want one whole ordered prompt %q", got, want)
			}
			before := e.observe(t)
			if before.HeldCount != 0 || before.AwaitingTurnStart != 1 {
				t.Fatalf("after output: %+v; want no Held and exactly one awaiting prompt", before)
			}
			late := hook.EventNamePostCompact
			if first == hook.EventNamePostCompact {
				late = "SessionStart"
			}
			touched = e.wakeMtime(t)
			e.fire(t, e.compactionPayload(t, late, "manual", nil))
			if got := e.wake(t); got != "" || touched() {
				t.Errorf("late completion replayed output %q or hint %t", got, touched())
			}
			if after := e.observe(t); after.HeldCount != 0 || after.HandoverCount != before.HandoverCount || after.AwaitingTurnStart != 1 {
				t.Errorf("late completion changed custody: before %+v, after %+v", before, after)
			}
		})
	}
}

// b.syg: PreCompact refreshes already-Held waits atomically, preserving the
// followers' order cause and the first Message's unchanged-cause timestamp.
func TestClaudeCompactionRefreshesHeldWaits(t *testing.T) {
	e := newWakeEnv(t, store.StateWaiting)
	e.tick(0)
	e.admit(t, "first", "already Held")
	e.admit(t, "second", "follower")
	e.tick(time.Second)
	e.fire(t, e.compactionPayload(t, hook.EventNamePreCompact, "manual", nil))
	e.assertCompactionWait(t, "first")
	e.assertHeld(t, "second", store.BusySendWaitEarlierMessage)
	before := e.result(t, "first").Wait
	e.tick(time.Second)
	if got := e.wake(t); got != "" {
		t.Errorf("wake during compaction = %q; want nothing", got)
	}
	if after := e.result(t, "first").Wait; !reflect.DeepEqual(after, before) {
		t.Errorf("unchanged compaction cause restamped wait: before %+v, after %+v", before, after)
	}
}

// b.syg: auto-compaction takes precedence over turn_running and steer's
// early eligibility. Its completion never invents a parent turn end.
func TestClaudeAutoCompactionKeepsRunningTurn(t *testing.T) {
	for _, mode := range []store.BusySendMode{store.BusySendWaitTurn, store.BusySendSteerTurn} {
		for _, first := range []string{"SessionStart", hook.EventNamePostCompact} {
			t.Run(string(mode)+"/"+first+"_first", func(t *testing.T) {
				e := newWakeEnv(t, store.StateWaiting)
				e.tick(0)
				e.fire(t, e.payload(t, "user-prompt-submit.json", map[string]any{"prompt": "the running turn"}))
				e.fire(t, e.compactionPayload(t, hook.EventNamePreCompact, "auto", nil))
				e.admitAs(t, "held", "wait for the real Stop", mode, true)
				e.assertCompactionWait(t, "held")
				touched := e.wakeMtime(t)
				if got := e.steer(t); got != "" {
					t.Errorf("steer during auto-compaction = %q; want nothing", got)
				}
				if got := e.wake(t); got != "" {
					t.Errorf("wake during auto-compaction = %q; want nothing", got)
				}
				e.fire(t, e.compactionPayload(t, "SubagentStop", "auto", nil))
				e.requireCompactionHold(t)
				e.fire(t, e.compactionPayload(t, first, "auto", nil))
				// b.syg B1: observe the stored wait before another callback can
				// repair it. Compaction ended, but the parent turn still runs.
				e.assertHeld(t, "held", store.BusySendWaitTurnRunning)
				if o := e.observe(t); o.FirstWait == nil || o.FirstWait.Reason != store.BusySendWaitTurnRunning {
					t.Errorf("first_wait after %s = %+v; want turn_running before any wake", first, o.FirstWait)
				}
				late := hook.EventNamePostCompact
				if first == hook.EventNamePostCompact {
					late = "SessionStart"
				}
				e.fire(t, e.compactionPayload(t, late, "auto", nil))
				if hold := e.compactionHold(t); hold != nil {
					t.Errorf("completed auto-compaction hold = %+v; want nil", hold)
				}
				if got := mustGetSpawn(t, e.st, e.id).State; got != store.StateWorking {
					t.Errorf("auto-compaction completion state = %s; want working", got)
				}
				if got := e.wake(t); got != "" || touched() {
					t.Errorf("completion before the real Stop: output %q, hint %t; want neither", got, touched())
				}
				e.tick(time.Second)
				e.fire(t, e.payload(t, "stop.json", nil))
				const want = "[agent-director: message 1 of 1]\nwait for the real Stop"
				if got := e.wake(t); got != want {
					t.Errorf("wake after the real Stop = %q; want %q", got, want)
				}
			})
		}
	}
}

// b.syg: child, foreign-session and unowned callbacks cannot establish or
// clear the parent's hold. Every exclusion includes owned positive controls.
func TestClaudeCompactionHookAuthority(t *testing.T) {
	for _, kind := range []string{"child", "wrong_parent", "wrong_start", "foreign_session", "replaced_launch"} {
		t.Run(kind, func(t *testing.T) {
			// b.syg: a different start is foreign only after the pane's
			// start is recorded; NULL would let the first hook bind it.
			e := newWakeEnv(t, store.StateWaiting, gatePane(storefix.SeedPaneStarttime))
			e.tick(0)
			p := e.parent
			fields := map[string]any{}
			switch kind {
			case "child":
				fields["agent_id"] = "ahelper-compacting"
			case "wrong_parent":
				p = foreignParent(t, e.st, e.id)
			case "wrong_start":
				p.Start = "999999999"
			case "foreign_session":
				fields["session_id"] = "11111111-2222-4333-8444-555555555555"
			case "replaced_launch":
				e.fire(t, e.payload(t, "session-end-prompt-input-exit.json", nil))
				e.resume(t, ssgNewPane, nil)
			}
			if row := mustGetSpawn(t, e.st, e.id); row.Identity.PaneStarttime == "" || row.Identity.PaneStarttime != e.parent.Start ||
				row.Identity.Token != e.token {
				t.Fatalf("authority setup identity = %+v; want recorded parent start %q and published token %q", row.Identity, e.parent.Start, e.token)
			}
			fireFrom := func(event string) {
				t.Helper()
				var stderr bytes.Buffer
				out, err := e.handle(context.Background(), p, e.compactionPayload(t, event, "manual", fields), &stderr)
				if err != nil || out != "" || stderr.Len() != 0 {
					t.Fatalf("unowned %s = stdout %q, stderr %q, %v; want nothing", event, out, stderr.String(), err)
				}
			}
			fireFrom(hook.EventNamePreCompact)
			if hold := e.compactionHold(t); hold != nil {
				t.Errorf("unowned PreCompact set hold: %+v", hold)
			}
			e.fire(t, e.compactionPayload(t, hook.EventNamePreCompact, "manual", nil))
			before := *e.requireCompactionHold(t)
			fireFrom(hook.EventNamePostCompact)
			if after := e.compactionHold(t); after == nil || !reflect.DeepEqual(*after, before) {
				t.Errorf("unowned PostCompact changed hold: before %+v, after %+v", before, after)
			}
			e.fire(t, e.compactionPayload(t, hook.EventNamePostCompact, "manual", nil))
			if hold := e.compactionHold(t); hold != nil {
				t.Errorf("owned PostCompact did not clear hold: %+v", hold)
			}
		})
	}
}

// compactionSampleCrossing injects a real competing callback after the
// entry read and before the original callback can commit, without sleeps.
type compactionSampleCrossing struct {
	*store.Store
	after  func()
	fired  bool
	sample *store.ClaudeCompactionSample
	end    *store.ClaudeEndSample
}

func (s *compactionSampleCrossing) SampleClaudeCompaction(id string) (*store.ClaudeCompactionSample, error) {
	sample, err := s.Store.SampleClaudeCompaction(id)
	if err == nil && !s.fired {
		s.fired = true
		s.sample = sample
		s.after()
	}
	return sample, err
}

func (s *compactionSampleCrossing) SampleClaudeEnd(id string) (*store.ClaudeEndSample, error) {
	sample, err := s.Store.SampleClaudeEnd(id)
	s.end = sample
	return sample, err
}

// b.syg: a Stop sampled before PreCompact must not clear the newer hold;
// a subsequently sampled, owned UserPromptSubmit heals an abandoned compact.
func TestClaudeCompactionFencesEarlierStop(t *testing.T) {
	e := newWakeEnv(t, store.StateWaiting)
	e.tick(0)
	e.fire(t, e.payload(t, "user-prompt-submit.json", nil))
	seam := &compactionSampleCrossing{Store: e.st}
	seam.after = func() {
		e.seam = nil
		e.fire(t, e.compactionPayload(t, hook.EventNamePreCompact, "auto", nil))
		e.seam = seam
	}
	e.seam = seam
	e.fire(t, e.payload(t, "stop.json", nil))
	e.seam = nil
	if !seam.fired {
		t.Fatal("Stop did not sample the compaction generation before its writes")
	}
	e.requireCompactionHold(t)
	e.admit(t, "held", "an earlier Stop cannot release this")
	e.assertCompactionWait(t, "held")
	if got := e.wake(t); got != "" {
		t.Errorf("stale Stop released ordinary output %q", got)
	}
	e.tick(time.Second)
	e.fire(t, e.payload(t, "user-prompt-submit.json", map[string]any{"prompt": "a later real turn"}))
	// b.syg B1: the submit itself must refresh the wait; an explicit wake
	// here would hide a stale readiness_unknown cause.
	e.assertHeld(t, "held", store.BusySendWaitTurnRunning)
	if o := e.observe(t); o.FirstWait == nil || o.FirstWait.Reason != store.BusySendWaitTurnRunning {
		t.Errorf("first_wait after later submit = %+v; want turn_running before any wake", o.FirstWait)
	}
	if hold := e.compactionHold(t); hold != nil {
		t.Errorf("later owned submit did not clear hold: %+v", hold)
	}
	if got := mustGetSpawn(t, e.st, e.id).State; got != store.StateWorking {
		t.Errorf("later submit state = %s; want working", got)
	}
}

// b.syg S2: current Stop and StopFailure sampled during an active hold clear
// it. A positively superseded end samples the same hold but cannot clear it.
func TestClaudeCompactionCurrentEndClearsHold(t *testing.T) {
	for _, end := range lateEndFixtures[:2] {
		t.Run(end.event, func(t *testing.T) {
			e := newWakeEnv(t, store.StateWaiting)
			e.tick(0)
			lateStart(t, e, latePromptA)
			lateStart(t, e, latePromptB)
			e.fire(t, e.compactionPayload(t, hook.EventNamePreCompact, "auto", nil))
			before := *e.requireCompactionHold(t)
			e.admit(t, "held", "current end releases the hold")
			for _, prompt := range []string{latePromptA, latePromptB} {
				seam := &compactionSampleCrossing{Store: e.st, after: func() {}}
				e.seam = seam
				e.fire(t, e.payload(t, end.fixture, map[string]any{"prompt_id": prompt}))
				e.seam = nil
				if !seam.fired || seam.sample == nil || !seam.sample.Active || seam.sample.Generation != before.Generation {
					t.Fatalf("%s entry hold = %+v, sampled %t; want active generation %d", end.event, seam.sample, seam.fired, before.Generation)
				}
				if seam.end == nil || *seam.end != before.ClaudeEndSample {
					t.Fatalf("%s separate end sample = %+v; want %+v", end.event, seam.end, before.ClaudeEndSample)
				}
				if prompt == latePromptA {
					if got := e.compactionHold(t); got == nil || !reflect.DeepEqual(*got, before) {
						t.Fatalf("superseded %s changed current hold: %+v; want %+v", end.event, got, before)
					}
					e.assertCompactionWait(t, "held")
					continue
				}
				if hold := e.compactionHold(t); hold != nil {
					t.Errorf("current owned %s retained hold: %+v", end.event, hold)
				}
				if got := mustGetSpawn(t, e.st, e.id).State; got != store.StateWaiting {
					t.Errorf("current %s state = %s; want waiting", end.event, got)
				}
			}
			const want = "[agent-director: message 1 of 1]\ncurrent end releases the hold"
			if got := e.wake(t); got != want {
				t.Errorf("wake after current %s = %q; want %q", end.event, got, want)
			}
		})
	}
}

// b.syg S2: both completion handlers must retain their original entry sample
// across a newer PreCompact. A later current completion is a positive control.
func TestClaudeCompactionFencesEarlierCompletion(t *testing.T) {
	for _, event := range []string{"SessionStart", hook.EventNamePostCompact} {
		t.Run(event, func(t *testing.T) {
			e := newWakeEnv(t, store.StateWaiting)
			e.tick(0)
			e.fire(t, e.compactionPayload(t, hook.EventNamePreCompact, "manual", nil))
			a := *e.requireCompactionHold(t)
			e.admit(t, "held", "the newer compaction must finish")
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			defer unblock()
			seam := &compactionSampleCrossing{Store: e.st, after: func() {
				close(entered)
				<-release
			}}
			payload := e.compactionPayload(t, event, "manual", nil)
			hc := hookConfig(envHook(e.id, ""), e.parent)
			hc.Self, hc.Now = wakeHelper, e.now
			type result struct {
				out, stderr string
				err         error
			}
			done := make(chan result, 1)
			go func() {
				var out, stderr bytes.Buffer
				hc.Stderr = &stderr
				err := hook.Handle(context.Background(), bytes.NewReader(payload), &out, seam, hc, newSilentLogger())
				done <- result{out.String(), stderr.String(), err}
			}()
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("completion did not reach its compaction-entry sample")
			}
			if seam.sample == nil || !seam.sample.Active || seam.sample.Generation != a.Generation {
				t.Fatalf("completion sampled %+v; want active generation %d", seam.sample, a.Generation)
			}
			// The original callback is parked after its read with no write
			// lock. This real Handle commits the newer hold before release.
			e.fire(t, e.compactionPayload(t, hook.EventNamePreCompact, "manual", nil))
			b := *e.requireCompactionHold(t)
			if b.Generation <= a.Generation {
				t.Fatalf("new PreCompact generation = %d; want newer than %d", b.Generation, a.Generation)
			}
			touched := e.wakeMtime(t)
			unblock()
			select {
			case got := <-done:
				if got.err != nil || got.out != "" || got.stderr != "" {
					t.Fatalf("old completion = stdout %q, stderr %q, %v; want nothing", got.out, got.stderr, got.err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("completion did not finish after releasing its entry sample")
			}
			if got := e.compactionHold(t); got == nil || !reflect.DeepEqual(*got, b) {
				t.Fatalf("old %s changed newer hold: %+v; want %+v", event, got, b)
			}
			e.assertCompactionWait(t, "held")
			if got := e.wake(t); got != "" || touched() {
				t.Errorf("old completion released work: output %q, hint %t", got, touched())
			}
			e.fire(t, e.compactionPayload(t, event, "manual", nil))
			if hold := e.compactionHold(t); hold != nil {
				t.Fatalf("current %s did not clear hold: %+v", event, hold)
			}
			const want = "[agent-director: message 1 of 1]\nthe newer compaction must finish"
			if got := e.wake(t); got != want {
				t.Errorf("wake after current completion = %q; want %q", got, want)
			}
		})
	}
}

// compactionHintSnapshot arms the SQL barrier only after the real handler
// has selected an eligible ordinary hint from a noncompacting snapshot.
type compactionHintSnapshot struct {
	*store.Store
	event   string
	armed   *atomic.Bool
	notices *atomic.Int32
}

func (s *compactionHintSnapshot) ReadBusySendRouteFacts(ctx context.Context, id string, gate store.HookGate) (store.BusySendRouteFacts, error) {
	f, err := s.Store.ReadBusySendRouteFacts(ctx, id, gate)
	if err == nil && gate.Event == s.event && f.GateHolds && f.Covered && !f.Ended && !f.Compacting &&
		f.State == store.StateWaiting && f.Held > 0 && f.Awaiting == 0 {
		s.armed.Store(true)
	}
	return f, err
}

func (s *compactionHintSnapshot) ResignalClaudeEndWake(ctx context.Context, id string, gate store.HookGate, at time.Time) error {
	s.notices.Add(1)
	return s.Store.ResignalClaudeEndWake(ctx, id, gate, at)
}

// b.syg S1: a PreCompact committed after hint selection must suppress the
// actual touch. Notification retains its existing guard; SessionStart catches
// the old direct-touch race. A fresh eligible Notification is the control.
func TestClaudeCompactionFencesOrdinaryHint(t *testing.T) {
	for _, event := range []string{"Notification", "SessionStart"} {
		t.Run(event, func(t *testing.T) {
			e := newWakeEnv(t, store.StateWaiting)
			e.tick(0)
			e.admit(t, "held", "ordinary hints must wait for compaction")
			rival, err := store.Open(e.db)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = rival.Close() })
			touched := e.wakeMtime(t)
			entered, directTouch, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var armed, guarded atomic.Bool
			var touches, notices atomic.Int32
			var beginOnce, directOnce, releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			defer unblock()
			// ObserveDecisionBoundaryForTest is store-package test-only.
			// This public adapter uses the same real SQLite driver boundary.
			stop, err := store.ObserveSQLiteForTest(e.st, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
					if q == "BEGIN IMMEDIATE" && armed.Load() {
						beginOnce.Do(func() {
							guarded.Store(true)
							close(entered)
							<-release
						})
					}
					return nil
				}})
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				unblock()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := stop(ctx); err != nil {
					t.Errorf("stop SQLite observer: %v", err)
				}
			})
			seam := &compactionHintSnapshot{Store: e.st, event: event, armed: &armed, notices: &notices}
			hc := hookConfig(envHook(e.id, ""), e.parent)
			hc.Self, hc.Now = wakeHelper, e.now
			hc.TouchBusySendWake = func(path string) error {
				// Keep the test executable on 76729ed0, where SessionStart
				// has no notification BEGIN. Park its real touch instead so
				// the same competing PreCompact causally precedes that touch.
				if armed.Load() && !guarded.Load() {
					directOnce.Do(func() { close(directTouch); <-release })
				}
				touches.Add(1)
				return store.TouchBusySendWake(path)
			}
			payload := e.payload(t, "notification-idle-prompt-id.json", nil)
			if event == "SessionStart" {
				payload = e.payload(t, "session-start-startup.json", map[string]any{"transcript_path": writeTranscript(t, wakeSession)})
			}
			type result struct {
				out, stderr string
				err         error
			}
			done := make(chan result, 1)
			go func() {
				var out, stderr bytes.Buffer
				hc.Stderr = &stderr
				err := hook.Handle(context.Background(), bytes.NewReader(payload), &out, seam, hc, newSilentLogger())
				done <- result{out.String(), stderr.String(), err}
			}()
			select {
			case <-entered:
			case <-directTouch:
			case got := <-done:
				t.Fatalf("%s finished before the selected-hint crossing: %+v", event, got)
			case <-time.After(10 * time.Second):
				t.Fatal("ordinary hint did not reach its write admission or legacy touch")
			}
			gate := store.HookGate{Event: hook.EventNamePreCompact, ParentPID: e.parent.PID,
				ParentStart: e.parent.Start, SessionID: wakeSession}
			if ok, err := rival.SetClaudeCompactionHold(context.Background(), e.id, gate, e.now()); err != nil || !ok {
				t.Fatalf("competing owned PreCompact = %t, %v; want committed hold", ok, err)
			}
			hold, err := rival.ReadClaudeCompactionHold(e.id)
			if err != nil || hold == nil || !hold.Active {
				t.Fatalf("competing hold = %+v, %v; want active", hold, err)
			}
			unblock()
			select {
			case got := <-done:
				if got.err != nil || got.out != "" || got.stderr != "" {
					t.Fatalf("%s = stdout %q, stderr %q, %v; want nothing", event, got.out, got.stderr, got.err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("ordinary hint did not finish after release")
			}
			if after := e.compactionHold(t); !reflect.DeepEqual(after, hold) {
				t.Errorf("ordinary hint changed competing hold: %+v; want %+v", after, hold)
			}
			if n, changed := touches.Load(), touched(); n != 0 || changed {
				t.Errorf("ordinary hint touched during compaction: calls=%d, mtime changed=%t; want 0, false", n, changed)
			}
			gate.Event = hook.EventNamePostCompact
			if ok, err := rival.ClearClaudeCompactionHold(context.Background(), e.id, gate, hold, e.now()); err != nil || !ok {
				t.Fatalf("matching clear = %t, %v; want cleared", ok, err)
			}
			touched = e.wakeMtime(t)
			before := notices.Load()
			e.seam = seam
			e.fire(t, e.payload(t, "notification-idle-prompt-id.json", nil))
			e.seam = nil
			if n, changed := notices.Load()-before, touched(); n != 1 || !changed {
				t.Errorf("fresh eligible Notification: guarded wake calls=%d, mtime changed=%t; want exactly 1, true", n, changed)
			}
		})
	}
}
