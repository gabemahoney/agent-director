package hook_test

import (
	"bytes"
	"context"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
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
		t.Run(string(mode), func(t *testing.T) {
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
			e.fire(t, e.compactionPayload(t, "SessionStart", "auto", nil))
			e.fire(t, e.compactionPayload(t, hook.EventNamePostCompact, "auto", nil))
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

// b.syg: child, foreign-session and unowned callbacks cannot establish or
// clear the parent's hold. Every exclusion includes owned positive controls.
func TestClaudeCompactionHookAuthority(t *testing.T) {
	for _, kind := range []string{"child", "wrong_parent", "wrong_start", "foreign_session", "replaced_launch"} {
		t.Run(kind, func(t *testing.T) {
			e := newWakeEnv(t, store.StateWaiting)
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
	after func()
	fired bool
}

func (s *compactionSampleCrossing) SampleClaudeCompaction(id string) (*store.ClaudeCompactionSample, error) {
	sample, err := s.Store.SampleClaudeCompaction(id)
	if err == nil && !s.fired {
		s.fired = true
		s.after()
	}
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
	if hold := e.compactionHold(t); hold != nil {
		t.Errorf("later owned submit did not clear hold: %+v", hold)
	}
	if got := mustGetSpawn(t, e.st, e.id).State; got != store.StateWorking {
		t.Errorf("later submit state = %s; want working", got)
	}
}
