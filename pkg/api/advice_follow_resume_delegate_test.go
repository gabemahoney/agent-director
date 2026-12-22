package api_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/gabemahoney/agent-director/internal/resumedelegate"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// B21: "install a version that covers agent codex and retry resume".
func TestAdviceFollow_B21_ResumeCoveringVersionUnavailable(t *testing.T) {
	// Serial: effective HOME and trail observations.
	e := newDelegateEnv(t)
	p := api.ResumeParams{InstanceID: e.row.ID, ConfirmedDelivery: ptr(false)}
	check := e.untouched(t)
	_, err := e.c.Resume(p)
	adviceAssertAdvice(t, err, api.ErrSpawnNotResumable, "install a version that covers agent codex and retry resume")
	check()
	e.covering(t) // follow the advice in this scratch layout
	e.run(t, func(resumedelegate.Request) ([]byte, bool, error) { return delegateResult(e.row.ID), true, nil })
	check = e.untouched(t)
	res, err := e.c.Resume(p) // same request, including explicit false
	if err != nil || res.InstanceID != p.InstanceID || len(e.calls) != 1 {
		t.Fatalf("literal retry = %+v / %v, calls %d", res, err, len(e.calls))
	}
	check()
}

// B22: "check the agent with get before taking further action".
func TestAdviceFollow_B22_ResumeUnknownOutcomeGet(t *testing.T) {
	// Serial: effective HOME and trail observations; the runner models the recipient.
	e := newDelegateEnv(t)
	e.covering(t)
	var token string
	capabilities := storefix.BusySendWaitOnlyCapabilities()
	e.run(t, func(resumedelegate.Request) ([]byte, bool, error) {
		// Real authoring is covered by TestMixedVersionDelegatedCapabilities and TestBusySendStagedPublication.
		token = storefix.SeedBusySendResumeCandidate(t, e.dbPath, e.row.ID, e.socket, e.clock.Now().UnixMilli(), capabilities)
		return nil, true, errors.New("response lost after recipient move")
	})
	_, err := e.c.Resume(api.ResumeParams{InstanceID: e.row.ID})
	assertOneName(t, err, "ErrInternal")
	e.assertDescription(t, err, apitest.DescResumeOutcomeUnknown(), token, e.home)
	if api.ErrDetails(err) != nil {
		t.Fatalf("unknown advice: %v / %+v", err, api.ErrDetails(err))
	}
	row, err := e.c.Get(e.row.ID) // literally follow get; never repeat Resume
	if err != nil || row.State != store.StatePending {
		t.Fatalf("get after lost reply: %+v / %v", row, err)
	}
	if stored, err := e.st.GetSpawn(e.row.ID); err != nil || stored.Identity.Token != token {
		t.Fatalf("get's pending Launch is not the recipient's: %+v / %v", stored, err)
	}
	if len(e.calls) != 1 || len(e.rec.SocketCalls()) != 0 {
		t.Fatalf("automatic retry/input: calls %d; tmux %+v", len(e.calls), e.rec.SocketCalls())
	}
	// Validate the fixture only after the advice flow: the candidate must
	// publish normally and pass the production capabilities reader unchanged.
	assertBusyLaunchPhase(t, e.dbPath, e.row.ID, "resume", "candidate", store.BusySendCovered)
	if res, err := e.st.PublishBusySendLaunch(e.row.ID, 0, token); err != nil || res != store.CondApplied {
		t.Fatalf("seeded candidate publication: %v / %v", res, err)
	}
	assertBusyLaunchPhase(t, e.dbPath, e.row.ID, "resume", "current", store.BusySendCovered)
	observation, err := e.st.ReadBusySendObservation(e.row.ID, store.DefaultLockWait)
	if err != nil || observation == nil || !reflect.DeepEqual(observation.Capabilities, *capabilities) {
		t.Fatalf("seeded candidate capabilities: %+v / %v", observation, err)
	}
}

// B30: "Retry the same Resume From call when the covering runtime supports it."
func TestAdviceFollow_B30_OlderRuntime(t *testing.T) {
	// Serial: delegateEnv owns HOME and retained-runtime files.
	e := newDelegateEnv(t)
	p := e.adoption(t)
	agents := []string{"claude", "codex"}
	// The rc was installed last. A supporting release behind current
	// cannot substitute for it, even after the first refusal.
	e.ready(t, "0.22.0", 1, agents, "", true, e.probeScript(acceptsAdoption))
	e.current(t, "0.22.0")
	const diagnostic = "private diagnostic: resume_from"
	old := e.ready(t, "0.22.0-rc.2", 2, agents, "", true, e.probeScript("echo "+delegateQuote(diagnostic)+" >&2\nexit 1"))
	var supported string
	e.run(t, func(req resumedelegate.Request) ([]byte, bool, error) {
		e.assertProbes(t, old, old, supported)
		if string(req.Params) != fmt.Sprintf(`{"instance_id":%q,"resume_from":%q}`, p.InstanceID, p.ResumeFrom) {
			t.Fatalf("retry changed Target or Source: %s", req.Params)
		}
		return delegateResult(p.InstanceID), true, nil
	})
	for i := 1; i <= 2; i++ {
		check := e.untouched(t, tmux.CallLookup)
		_, err := e.c.Resume(p)
		e.assertUnsupported(t, err, old, diagnostic)
		adviceAssertAdvice(t, err, api.ErrSpawnNotResumable, "Retry the same Resume From call when the covering runtime supports it.")
		e.assertProbes(t, slices.Repeat([]string{old}, i)...)
		check()
	}
	supported = e.ready(t, "0.22.0-rc.10", 3, agents, "", true, e.probeScript(acceptsAdoption))
	check := e.untouched(t, tmux.CallLookup)
	res, err := e.c.Resume(p)
	if err != nil || res.InstanceID != p.InstanceID || !slices.Equal(e.paths, []string{supported}) {
		t.Fatalf("literal retry = %+v / %v at %q", res, err, e.paths)
	}
	e.assertProbes(t, old, old, supported)
	check()
}
