package api_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
)

// assertExitRefusedTrail checks the complete internal record, including nulls
// and the absence of caller identity. Read the real writer after its barrier.
func assertExitRefusedTrail(t *testing.T, id, verb, cause string, role, pid, recorded, reader any) {
	t.Helper()
	drainTrail(t)
	recs := pendTrail(t, "ad.launch.exit_refused", id)
	if len(recs) != 1 {
		t.Errorf("exit refusal records = %+v; want exactly one", recs)
		return
	}
	rec := recs[0]
	ts, ok := rec["ts"].(string)
	if !ok || !apiTSRe.MatchString(ts) {
		t.Errorf("exit refusal timestamp = %v; want UTC timestamp", rec["ts"])
	}
	want := map[string]any{
		"event": "ad.launch.exit_refused", "ts": ts, "source": "ad_busy_send_exit",
		"instance_id": id, "verb": verb, "cause": cause, "role": role, "pid": pid,
		"recorded_pid_namespace": recorded, "reader_pid_namespace": reader,
	}
	if !reflect.DeepEqual(rec, want) {
		t.Errorf("exit refusal = %+v; want exactly %+v (no caller fields)", rec, want)
	}
}

// TestBusySendExitRefusalKillInformational: b.fcp, a helper outside the
// reader's namespace leaves exit unestablished but never changes kill success.
func TestBusySendExitRefusalKillInformational(t *testing.T) {
	// Serial: it replaces the process-wide exit namespace reader.
	t.Cleanup(api.SetBusySendExitNamespaceForTest(func() (string, bool) { return exitNewNamespace, true }))
	issuer := lcHelper
	issuer.PIDNamespace = exitOldNamespace
	l := newLifecycleEnv(t, killRowSpec{State: store.StateWaiting}, procfix.Gone(), issuer)
	l.setAfterCall(tmux.CallKillPane, procfix.Gone(), l.r.AgentPID)
	res, err := l.c.Kill(api.KillParams{InstanceID: l.r.ID})
	if err != nil || !res.KillSent {
		t.Fatalf("kill = %+v, %v; want the unchanged successful pane kill", res, err)
	}
	if got := currentLaunch(t, l.dbPath, l.r.ID).EndCause.String; got != "process_exited" {
		t.Errorf("Launch End = %q; want process_exited", got)
	}
	fence := storefix.ReadLaunchFence(t, l.st, currentLaunch(t, l.dbPath, l.r.ID).ID)
	if len(fence.Prompts) == 0 {
		t.Fatal("kill lifted custody despite the helper's unestablished exit")
	}
	for _, prompt := range fence.Prompts {
		if !prompt.Fenced {
			t.Error("kill lifted an intent-bearing prompt's fence despite the helper refusal")
		}
	}
	assertExitRefusedTrail(t, l.r.ID, "kill", "owned_process_unverifiable", "helper", float64(issuer.PID), exitOldNamespace, exitNewNamespace)
}

// TestBusySendExitRefusalPauseFinalOnly: b.fcp, transient running-helper
// polls produce no records; the final refusal produces exactly one, with
// the final judgement's metadata. A helper exiting in budget produces none.
func TestBusySendExitRefusalPauseFinalOnly(t *testing.T) {
	// Serial: it replaces keyless pause's signal, clock and exit namespace reader.
	for _, tc := range []struct {
		name, recorded, cause string
		afterPoll             procfix.Process
		changeAfterPoll       bool
	}{
		{name: "other namespace", recorded: exitOldNamespace, cause: "owned_process_unverifiable"},
		{name: "running through deadline", cause: "owned_process_running"},
		{name: "running then unreadable", recorded: exitNewNamespace, cause: "owned_process_unverifiable",
			afterPoll: procfix.Unreadable(), changeAfterPoll: true},
		{name: "running then gone", afterPoll: procfix.Gone(), changeAfterPoll: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(api.SetBusySendExitNamespaceForTest(func() (string, bool) { return exitNewNamespace, true }))
			e := newKeylessEnv(t, killRowSpec{})
			e.step = kpStep
			helper := kpHelper
			helper.PIDNamespace = tc.recorded
			e.issueHelper(t, helper)
			polled := false
			e.atSleep = func() {
				polled = true
				if tc.changeAfterPoll {
					e.pc.Set(helper.PID, tc.afterPoll)
				}
			}
			held := e.held(t)
			err := e.pause(context.Background(), nil, kpBudget)
			if tc.cause == "" {
				if err != nil {
					t.Fatalf("pause after helper exit: %v", err)
				}
				drainTrail(t)
				if recs := pendTrail(t, "ad.launch.exit_refused", e.r.ID); len(recs) != 0 {
					t.Errorf("successful pause logged transient refusals: %+v", recs)
				}
			} else {
				assertOneName(t, err, "ErrSpawnNotPausable")
				want := `{"cause":"` + tc.cause + `","signal_sent":true}`
				if got := jsonOf(t, api.ErrDetails(err)); got != want {
					t.Errorf("pause err_details = %s; want unchanged %s", got, want)
				}
				var recorded any
				if tc.recorded != "" {
					recorded = tc.recorded
				}
				assertExitRefusedTrail(t, e.r.ID, "pause", tc.cause, "helper", float64(helper.PID), recorded, exitNewNamespace)
			}
			if polled != (tc.name != "other namespace") {
				t.Errorf("polled = %t; other-namespace refusal must be immediate, other cases must exercise polling", polled)
			}
			e.assertSignals(t, 1)
			e.assertKept(t, held)
		})
	}
}

// TestBusySendExitRefusalPauseWithBlockedTrail: b.fcp, refusal logging uses
// pause's bounded reporting path even when the real trail writer is held.
func TestBusySendExitRefusalPauseWithBlockedTrail(t *testing.T) {
	// Serial: it holds the shared trail writer and replaces pause's process-wide hooks.
	t.Cleanup(api.SetBusySendExitNamespaceForTest(func() (string, bool) { return exitNewNamespace, true }))
	e := newKeylessEnv(t, killRowSpec{})
	helper := kpHelper
	helper.PIDNamespace = exitOldNamespace
	e.issueHelper(t, helper)
	release := holdTrail(t)
	done := make(chan error, 1)
	go func() { done <- e.pause(context.Background(), nil, kpBudget) }()
	select {
	case err := <-done:
		assertOneName(t, err, "ErrSpawnNotPausable")
		if got := jsonOf(t, api.ErrDetails(err)); got != `{"cause":"owned_process_unverifiable","signal_sent":true}` {
			t.Errorf("pause err_details = %s; want unchanged helper refusal", got)
		}
	case <-time.After(5 * time.Second):
		release()
		// Join before cleanup restores the process-wide hooks.
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("pause did not return after the trail writer was released")
		}
		t.Fatal("pause waited for the held trail writer beyond its bounded reporting budget")
	}
	release()
	assertExitRefusedTrail(t, e.r.ID, "pause", "owned_process_unverifiable", "helper", float64(helper.PID), exitOldNamespace, exitNewNamespace)
	e.assertSignals(t, 1)
}

// TestBusySendExitRefusalPauseClaimReplay: b.fcp, replaying a recorded claim
// outcome is not another exit judgement and must not manufacture a refusal event.
func TestBusySendExitRefusalPauseClaimReplay(t *testing.T) {
	// Serial: it replaces keyless pause's process-wide signal and clock hooks.
	e := newKeylessEnv(t, killRowSpec{})
	e.answer = func(kpSignal) error { return errors.New("signal result unknown") }
	for _, only := range []bool{true, false, true} {
		err := e.pauseOpt(context.Background(), nil, kpBudget, only)
		pcAssertErr(t, err, `{"cause":"signal_uncertain"}`)
	}
	e.assertSignals(t, 1)
	drainTrail(t)
	if recs := pendTrail(t, "ad.launch.exit_refused", e.r.ID); len(recs) != 0 {
		t.Errorf("claim outcome/replays manufactured exit judgements: %+v", recs)
	}
}
