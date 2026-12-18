package busysend_test

// The provider-neutral coordinator (Task t2.xis.oo.xe) driven by one fake
// route over real SQLite custody: the invocation-order part of M2 P-C4.3 and
// the coordinator side of M1's order-barrier release and Held-to-Final
// progress, as bounded, conditional event traces, with E4's one prompt per
// tool-boundary output (Task t2.xis.wm.o7). Store guards, partition
// arithmetic, transaction atomicity and evidence repeats are internal/store's
// (t3.xis.oo.xe.58); Claude's actual hook output is internal/hook's.

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/busysend"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// coordCaller is the Caller UUID of every Message these tests admit.
const coordCaller = "6a1f3c2e-9b7d-4e5a-8c1b-2d3e4f5a6b7c"

// helper is the issuer the fake route names for every prompt.
var helper = &store.BusySendIssuer{Role: store.BusySendProcessHelper, PID: 4242, StartTime: "4242"}

// delivered is complete output with Claude's qualified order evidence, from a
// route that can issue the group's next prompt in the same invocation.
var delivered = busysend.Disposition{Output: store.BusySendOutputComplete, Order: store.BusySendOrderEmissionComplete,
	UnprovenBoundary: true, More: true}

// fakeRoute is the one Route here: it records every issued prompt, and its
// optional hooks run outside its lock (issue's nil default is delivered).
// Prompt sizing belongs to the stored Launch, never this fake transport.
type fakeRoute struct {
	elig        busysend.Eligibility
	eligibility func()
	authorize   func(context.Context, busysend.Prepared) busysend.Authority
	issue       func(context.Context, busysend.Prepared) busysend.Disposition
	observe     func(string, context.Context)

	mu     sync.Mutex
	issued []busysend.Prepared
}

func (r *fakeRoute) Eligibility(ctx context.Context, _ busysend.Event) (busysend.Eligibility, error) {
	if r.observe != nil {
		r.observe("eligibility", ctx)
	}
	if r.eligibility != nil {
		r.eligibility()
	}
	return r.elig, nil
}

func (r *fakeRoute) Authorize(ctx context.Context, p busysend.Prepared) (busysend.Authority, error) {
	if r.observe != nil {
		r.observe("authorize", ctx)
	}
	if r.authorize != nil {
		return r.authorize(ctx, p), nil
	}
	return busysend.Authority{Issuer: helper}, nil
}

func (r *fakeRoute) Issue(ctx context.Context, p busysend.Prepared) busysend.Disposition {
	if r.observe != nil {
		r.observe("output", ctx)
	}
	r.mu.Lock()
	r.issued = append(r.issued, p)
	r.mu.Unlock()
	if r.issue != nil {
		return r.issue(ctx, p)
	}
	return delivered
}

// prepared is every prompt Issue was handed, in call order.
func (r *fakeRoute) prepared() []busysend.Prepared {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.issued)
}

// storeSeam is the real Store, recording each committed issue and each
// refused one's error and, when observe is set, the context of each call it
// overrides.
type storeSeam struct {
	*store.Store
	observe func(string, context.Context)
	// forceRead, when set, runs as a forced wake reads its prompt, so the
	// read can consume injected time.
	forceRead func()

	mu       sync.Mutex
	issues   []store.BusySendIssue
	refusals []error
}

func (s *storeSeam) ReadBusySendForcePrompt(ctx context.Context, instanceID string) (store.BusySendForcePrompt, error) {
	if s.forceRead != nil {
		s.forceRead()
	}
	return s.Store.ReadBusySendForcePrompt(ctx, instanceID)
}

func (s *storeSeam) see(name string, ctx context.Context) {
	if s.observe != nil {
		s.observe(name, ctx)
	}
}

func (s *storeSeam) ClaimBusySendHandover(ctx context.Context, req store.BusySendClaimRequest) (store.BusySendClaim, error) {
	s.see("claim", ctx)
	return s.Store.ClaimBusySendHandover(ctx, req)
}

func (s *storeSeam) RecordBusySendCompletion(ctx context.Context, c store.BusySendCompletion) (store.BusySendCompletionResult, error) {
	s.see("completion", ctx)
	return s.Store.RecordBusySendCompletion(ctx, c)
}

func (s *storeSeam) ReleaseBusySendClaims(ctx context.Context, r store.BusySendReleaseRequest) (store.BusySendRelease, error) {
	s.see("release", ctx)
	return s.Store.ReleaseBusySendClaims(ctx, r)
}

func (s *storeSeam) RecordBusySendWait(ctx context.Context, w store.BusySendWaitRequest) (bool, error) {
	s.see("wait", ctx)
	return s.Store.RecordBusySendWait(ctx, w)
}

func (s *storeSeam) CommitBusySendIssue(ctx context.Context, req store.BusySendIssueRequest) (store.BusySendIssue, error) {
	s.see("issue commit", ctx)
	out, err := s.Store.CommitBusySendIssue(ctx, req)
	s.mu.Lock()
	if err == nil {
		s.issues = append(s.issues, out)
	} else {
		s.refusals = append(s.refusals, err)
	}
	s.mu.Unlock()
	return out, err
}

func (s *storeSeam) committed() []store.BusySendIssue {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.issues)
}

// refused is every issue commit's error, in call order.
func (s *storeSeam) refused() []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.refusals)
}

// coordEnv is a covered, waiting Claude agent with a recorded route and Turn
// Start counter 3, the fake route eligible at its destination, and a clock.
type coordEnv struct {
	path, id string
	st       *store.Store
	seam     *storeSeam
	dest     store.BusySendDestination
	route    *fakeRoute
	clock    *tmuxfix.Clock
	start    time.Time
}

func newCoordEnv(t *testing.T, opts ...apitest.SpawnOption) *coordEnv {
	t.Helper()
	st, path := storefix.OpenTempStore(t)
	session := uuid.NewString()
	opts = append([]apitest.SpawnOption{apitest.WithTurnStarts(3)}, opts...)
	id, err := apitest.SeedSpawn(path, "", store.StateWaiting, "", "off", session, false, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := apitest.SeedBusySendRoute(path, id, string(store.BusySendRouteClaudeHooks), filepath.Join(t.TempDir(), "wake")); err != nil {
		t.Fatal(err)
	}
	l, err := st.GetBusySendPublishedLaunch(id)
	if err != nil {
		t.Fatal(err)
	}
	dest := store.BusySendDestination{LaunchID: l.LaunchID, LaunchToken: l.LaunchToken, Provider: l.Provider, SessionID: session,
		RouteKind: store.BusySendRouteClaudeHooks}
	start := time.Now().UTC().Truncate(time.Millisecond)
	return &coordEnv{path: path, id: id, st: st, seam: &storeSeam{Store: st}, dest: dest,
		route: &fakeRoute{elig: busysend.Eligibility{Destination: dest}}, clock: tmuxfix.NewClock(start), start: start}
}

// deliver runs one eligible turn-end event (1 min issue phase, 2 min job) on
// e.clock, which each issue commit also reads (store.BusySendIssueRequest.Now).
func (e *coordEnv) deliver(ctx context.Context) (busysend.Outcome, error) {
	return e.event(ctx, store.BusySendBoundaryTurnEnd)
}

// event runs one eligible event at boundary, as deliver does.
func (e *coordEnv) event(ctx context.Context, boundary store.BusySendBoundary) (busysend.Outcome, error) {
	c := busysend.Coordinator{Store: e.seam, Route: e.route, Budgets: busysend.Budgets{Issue: time.Minute, Job: 2 * time.Minute},
		Now: e.clock.Now}
	return c.Deliver(ctx, busysend.Event{InstanceID: e.id, Boundary: boundary})
}

// admit admits text as a confirmed Message with Message ID request, in the
// agent's default Send Mode.
func (e *coordEnv) admit(t *testing.T, request, text string) {
	t.Helper()
	e.admitIn(t, "", request, text)
}

// admitIn is admit in Send Mode mode ("" for the default).
func (e *coordEnv) admitIn(t *testing.T, mode store.BusySendMode, request, text string) {
	t.Helper()
	confirmed := true
	req := store.BusySendAdmissionRequest{InstanceID: e.id, Text: []byte(text), CallerUUID: coordCaller, DeliveryRequestID: request,
		Confirmed: &confirmed}
	if mode != "" {
		req.SendMode = &mode
	}
	if _, err := e.st.AdmitBusySend(req); err != nil {
		t.Fatalf("admit %s: %v", request, err)
	}
}

// sight records the agent's own sighting of a hand-over's first prompts, the
// evidence it took them (SR-3.3), so a later turn end may claim again.
func (e *coordEnv) sight(t *testing.T, handover string, prompts int) {
	t.Helper()
	for k := range prompts {
		if _, err := e.st.RecordBusySendEvidence(context.Background(), store.BusySendPromptEvidence{HandoverID: handover, PromptIndex: k,
			LaunchID: e.dest.LaunchID, ConnectionGeneration: e.dest.ConnectionGeneration,
			Admission: store.BusySendAdmissionPromptSighting}); err != nil {
			t.Fatalf("sighting of prompt %d: %v", k, err)
		}
	}
}

// result is the stored Result of Message ID request.
func (e *coordEnv) result(t *testing.T, request string) store.BusySendResult {
	t.Helper()
	l, err := e.st.ReadBusySendResult(coordCaller, request)
	if err != nil || l.Result == nil {
		t.Fatalf("ReadBusySendResult(%s) = %+v, %v", request, l, err)
	}
	return *l.Result
}

// places is each Message's custody, in accepted order.
func (e *coordEnv) places(t *testing.T) []string {
	t.Helper()
	facts, err := apitest.ReadBusySendFacts(e.path, e.id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range facts.Messages {
		out = append(out, m.Place)
	}
	return out
}

// reopen closes the store and opens it again, as a later process would.
func (e *coordEnv) reopen(t *testing.T) {
	t.Helper()
	if err := e.st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(e.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e.st, e.seam = st, &storeSeam{Store: st}
}

// TestCoordinatorDeliversFrozenPrompts (SR-2.2 to SR-2.5; M2 P-C4.3 output
// order; M1 Held-to-Final progress): an eligible event claims the Held prefix
// at its cutoff and issues each frozen prompt once, in order, with its exact
// bytes, to the captured destination, each only once its issue is durably
// committed. An eligible callback meanwhile owns and issues nothing; a send
// admitted meanwhile waits outside the cutoff and the next event delivers it;
// an event with nothing Held issues nothing.
func TestCoordinatorDeliversFrozenPrompts(t *testing.T) {
	t.Parallel()
	// Preserve the two-prompt cutoff with an explicit stored budget snapshot.
	e := newCoordEnv(t, apitest.WithBusySendCapabilities(storefix.BusySendWaitOnlyCapabilities()))
	b, c := strings.Repeat("b", 4000), strings.Repeat("c", 4000)
	e.admit(t, "m1", "first")
	e.admit(t, "m2", b)
	e.admit(t, "m3", c)
	var callback busysend.Outcome
	e.route.issue = func(ctx context.Context, p busysend.Prepared) busysend.Disposition {
		// M2 P-C4.3: at its first possible output the prompt's issue is
		// durable. Separate reads find it issued with nothing observed yet,
		// its captured destination, its owned-input obligation and issuer;
		// the commit captured the Turn Start counter and no running turn.
		h, err := e.st.ReadBusySendHandover(ctx, p.HandoverID)
		if err != nil {
			t.Errorf("ReadBusySendHandover at output: %v", err)
			return delivered
		}
		if got := h.Prompts[p.PromptIndex]; got.Emission != store.BusySendEmissionIssued || got.Transport != "" ||
			h.Destination != e.dest || h.ExpectedTurnStarts != 3 {
			t.Errorf("at prompt %d's output its record is %+v, hand-over destination %+v, Turn Starts %d; want issued with nothing observed, %+v, 3",
				p.PromptIndex, got, h.Destination, h.ExpectedTurnStarts, e.dest)
		}
		fence := storefix.ReadLaunchFence(t, e.st, e.dest.LaunchID)
		want := []storefix.FencedPrompt{{HandoverID: p.HandoverID, PromptIndex: p.PromptIndex, Destination: e.dest,
			Emission: store.BusySendEmissionIssued}}
		issuer := store.BusySendLaunchProcess{Role: helper.Role, PID: helper.PID, StartTime: helper.StartTime}
		if !reflect.DeepEqual(fence.Prompts, want) || !slices.Contains(fence.Processes, issuer) {
			t.Errorf("Launch fence at prompt %d's output = %+v; want only its own obligation %+v and the issuer %+v",
				p.PromptIndex, fence, want, issuer)
		}
		if issues := e.seam.committed(); len(issues) != len(e.route.prepared()) || issues[len(issues)-1].TurnStarts != 3 ||
			issues[len(issues)-1].RunningTurn {
			t.Errorf("issue commits before output %d = %+v; want one per output, at Turn Start 3 and no running turn",
				len(e.route.prepared()), issues)
		}
		if len(e.route.prepared()) == 1 {
			e.admit(t, "late", "late")
			done := make(chan busysend.Outcome, 1)
			go func() {
				out, err := e.deliver(context.Background())
				if err != nil {
					t.Errorf("concurrent callback: %v", err)
				}
				done <- out
			}()
			select {
			case callback = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the concurrent callback did not return within 10 s")
			}
		}
		return delivered
	}
	ctx := context.Background()
	out, err := e.deliver(ctx)
	issued := e.route.prepared()
	if err != nil || len(issued) != 2 {
		t.Fatalf("Deliver = %+v, %v with %d prompts issued; want the frozen group's 2", out, err, len(issued))
	}
	if want := (busysend.Outcome{Kind: busysend.OutcomeIssued, HandoverID: issued[0].HandoverID,
		Issued: []busysend.Disposition{delivered, delivered}}); !reflect.DeepEqual(out, want) {
		t.Errorf("Deliver = %+v; want %+v", out, want)
	}
	if callback.Kind != busysend.OutcomeNoIssue || callback.Wait != store.BusySendWaitHandoverInProgress {
		t.Errorf("concurrent callback = %+v; want no issue, waiting handover_in_progress", callback)
	}
	if r := e.result(t, "late"); r.Class != store.BusySendClassHeld || r.Wait == nil || r.Wait.Reason != store.BusySendWaitReadinessUnknown {
		t.Errorf("the send past the cutoff = %+v; want Held, waiting readiness_unknown", r)
	}

	e.sight(t, issued[0].HandoverID, 2)
	if out, err := e.deliver(ctx); err != nil || out.Kind != busysend.OutcomeIssued {
		t.Fatalf("next event = %+v, %v; want the late send issued", out, err)
	}
	if out, err := e.deliver(ctx); err != nil || out.Kind != busysend.OutcomeNoIssue {
		t.Errorf("event with nothing Held = %+v, %v; want no issue", out, err)
	}
	issued = e.route.prepared()
	if len(issued) != 3 {
		t.Fatalf("%d prompts issued; want 3", len(issued))
	}
	deadline := e.start.Add(time.Minute)
	prompt := func(handover string, index, count int, body string) busysend.Prepared {
		return busysend.Prepared{HandoverID: handover, PromptIndex: index, PromptCount: count, Destination: e.dest,
			Body: []byte(body), RenderedBytes: int64(len(body)) + 1567, IssueDeadline: deadline}
	}
	want := []busysend.Prepared{
		prompt(issued[0].HandoverID, 0, 2, "[agent-director: message 1 of 2]\nfirst\n\n[agent-director: message 2 of 2]\n"+b),
		prompt(issued[0].HandoverID, 1, 2, "[agent-director: message 1 of 1]\n"+c),
		prompt(issued[2].HandoverID, 0, 1, "[agent-director: message 1 of 1]\nlate"),
	}
	if !reflect.DeepEqual(issued, want) || issued[2].HandoverID == issued[0].HandoverID {
		for i := range issued {
			t.Errorf("issued prompt %d: %s %d/%d to %+v, %d bytes (%d measured), deadline %v", i, issued[i].HandoverID,
				issued[i].PromptIndex, issued[i].PromptCount, issued[i].Destination, len(issued[i].Body), issued[i].RenderedBytes,
				issued[i].IssueDeadline)
		}
		t.Errorf("want the frozen group's two prompts in order, then the late send alone in a new hand-over, each once with its exact bytes")
	}
	for _, request := range []string{"m1", "m2", "m3", "late"} {
		r := e.result(t, request)
		if r.Class != store.BusySendClassSentUnconfirmed || !r.Final || r.Reason != "handed_over_not_proven" ||
			r.LaunchToken == nil || *r.LaunchToken != e.dest.LaunchToken || r.SessionID != e.dest.SessionID {
			t.Errorf("%s Result = %+v; want Final sent_unconfirmed handed_over_not_proven on the captured Launch and session", request, r)
		}
	}
}

// TestCoordinatorKeepsOrderBarrier (SR-2.4, SR-2.5; M1 RecNs and the order
// barrier): only qualified order evidence lets an invocation go on to its next
// prompt. A partial write, or complete output whose completion is lost with
// its worker, keeps the issued prompt's barrier: no later eligible event,
// after a reopen and past every deadline, outputs anything. Proof that nothing
// was submitted returns both Messages to Held for the next event to deliver.
func TestCoordinatorKeepsOrderBarrier(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		first    func(cancel context.CancelFunc) busysend.Disposition
		kind     busysend.OutcomeKind
		released bool
	}{
		{"partial write", func(context.CancelFunc) busysend.Disposition {
			return busysend.Disposition{Output: store.BusySendOutputPartial, More: true}
		}, busysend.OutcomeIssued, false},
		{"completion lost with its worker", func(cancel context.CancelFunc) busysend.Disposition {
			cancel()
			return delivered
		}, busysend.OutcomeUncertain, false},
		{"proven not submitted", func(context.CancelFunc) busysend.Disposition {
			return busysend.Disposition{Output: store.BusySendOutputNotSubmitted, More: true}
		}, busysend.OutcomeIssued, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Two separate prompts are essential to this custody schedule.
			e := newCoordEnv(t, apitest.WithBusySendCapabilities(storefix.BusySendWaitOnlyCapabilities()))
			e.admit(t, "a", strings.Repeat("a", 4000))
			e.admit(t, "b", strings.Repeat("b", 4000))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.route.issue = func(context.Context, busysend.Prepared) busysend.Disposition { return tc.first(cancel) }
			out, err := e.deliver(ctx)
			if out.Kind != tc.kind || (err != nil && tc.kind != busysend.OutcomeUncertain) || len(e.route.prepared()) != 1 {
				t.Fatalf("first event = %+v, %v with %d prompts issued; want %s after prompt 0 alone", out, err, len(e.route.prepared()), tc.kind)
			}
			wantA := store.BusySendClassSentUnconfirmed
			if tc.released {
				wantA = store.BusySendClassHeld
			}
			if a, b := e.result(t, "a"), e.result(t, "b"); a.Class != wantA || a.Final || b.Class != store.BusySendClassHeld {
				t.Errorf("Results after the first event: a %+v, b %+v; want a non-Final %s, b held", a, b, wantA)
			}

			e.reopen(t)
			e.clock.Advance(time.Hour)
			e.route.issue = nil
			later, err := e.deliver(context.Background())
			issued := e.route.prepared()
			if err != nil {
				t.Fatalf("later event: %v", err)
			}
			if tc.released {
				if later.Kind != busysend.OutcomeIssued || len(issued) != 3 || issued[1].HandoverID == issued[0].HandoverID ||
					!reflect.DeepEqual(issued[1].Body, issued[0].Body) || issued[2].PromptIndex != 1 {
					t.Errorf("later event = %+v with %d prompts issued; want both Messages delivered again in a new hand-over", later, len(issued))
				}
				for _, request := range []string{"a", "b"} {
					if r := e.result(t, request); !r.Final || r.Class != store.BusySendClassSentUnconfirmed {
						t.Errorf("%s Result = %+v; want Final sent_unconfirmed", request, r)
					}
				}
				return
			}
			if later.Kind != busysend.OutcomeNoIssue || later.Wait != store.BusySendWaitHandoverInProgress || len(issued) != 1 {
				t.Errorf("later event = %+v with %d prompts issued in all; want no issue behind the barrier", later, len(issued))
			}
			fence := storefix.ReadLaunchFence(t, e.st, e.dest.LaunchID)
			if len(fence.Prompts) != 1 || fence.Prompts[0].HandoverID != issued[0].HandoverID || fence.Prompts[0].PromptIndex != 0 {
				t.Errorf("Launch fence = %+v; want prompt 0's unresolved issue alone", fence)
			}
			if got := e.places(t); !slices.Equal(got, []string{"issued", "held"}) {
				t.Errorf("custody %v; want a issued and b Held", got)
			}
		})
	}
}

// TestCoordinatorRevalidatesAtIssue (SR-2.4; M1 Revalidate): the agent's
// session rotates after the route prepared a prompt and before its issue
// commit. The commit refuses, so nothing is output to the captured session and
// the claim returns to Held; the old session's next event is stale, and only
// an event from the current session delivers, there.
func TestCoordinatorRevalidatesAtIssue(t *testing.T) {
	t.Parallel()
	e := newCoordEnv(t)
	e.admit(t, "m1", "hello")
	rotated := e.dest
	rotated.SessionID = uuid.NewString()
	e.route.authorize = func(_ context.Context, p busysend.Prepared) busysend.Authority {
		if p.Destination == e.dest {
			if applied := apitest.ApplyAgentHook(t, e.path, e.id, "SessionStart", rotated.SessionID); !applied.Applied {
				t.Errorf("SessionStart %s = %+v; want applied", rotated.SessionID, applied)
			}
		}
		return busysend.Authority{Issuer: helper}
	}
	ctx := context.Background()
	out, err := e.deliver(ctx)
	if err != nil || out.Kind != busysend.OutcomeNoIssue || out.Wait != store.BusySendWaitReadinessUnknown || len(e.route.prepared()) != 0 {
		t.Fatalf("Deliver = %+v, %v with %d prompts issued; want no issue, waiting readiness_unknown", out, err, len(e.route.prepared()))
	}
	if r, got := e.result(t, "m1"), e.places(t); r.Wait == nil || r.Wait.Reason != store.BusySendWaitReadinessUnknown ||
		r.LaunchToken != nil || !slices.Equal(got, []string{"held"}) {
		t.Errorf("after the refusal: Result %+v, custody %v; want Held, unbound, waiting readiness_unknown", r, got)
	}
	if out, err := e.deliver(ctx); err != nil || out.Kind != busysend.OutcomeStale || len(e.route.prepared()) != 0 {
		t.Errorf("old session's event = %+v, %v; want stale, nothing issued", out, err)
	}
	e.route.elig.Destination = rotated
	if out, err := e.deliver(ctx); err != nil || out.Kind != busysend.OutcomeIssued {
		t.Fatalf("current session's event = %+v, %v; want issued", out, err)
	}
	if issued := e.route.prepared(); len(issued) != 1 || issued[0].Destination != rotated {
		t.Errorf("issued %+v; want one prompt, to the current session %+v", issued, rotated)
	}
	if r := e.result(t, "m1"); !r.Final || r.SessionID != rotated.SessionID {
		t.Errorf("Result = %+v; want Final on session %s", r, rotated.SessionID)
	}
}

// TestCoordinatorKeepsOriginalBudgets (SR-3.2; M1 Expire and ReleaseExpired;
// xe-repair-2.md F1, F3): an invocation's issue deadline is fixed when it
// starts and never renewed. Once its clock passes that deadline, whether in
// eligibility or during a prompt's output, it issues no further prompt, and a
// canceled caller issues nothing. An issued
// prompt's own completion still secures its order after a later event expired
// the rest. What was never issued waits Held for the next eligible event:
// at once, or for a claim its job abandoned, once that claim's own deadline
// has passed.
func TestCoordinatorKeepsOriginalBudgets(t *testing.T) {
	t.Parallel()
	late := time.Minute + time.Second // past the issue phase, within the job
	once := func(f func()) func() {
		done := false
		return func() {
			if !done {
				done = true
				f()
			}
		}
	}
	for _, tc := range []struct {
		name    string
		arrange func(*testing.T, *coordEnv, context.CancelFunc)
		issued  int      // prompts the first event issues
		places  []string // custody after it
	}{
		{"deadline passes during prompt 0's output", func(_ *testing.T, e *coordEnv, _ context.CancelFunc) {
			e.route.issue = func(context.Context, busysend.Prepared) busysend.Disposition {
				e.clock.Advance(late)
				return delivered
			}
		}, 1, []string{"closed", "held"}},
		{"a later event expires the rest while prompt 0 is out (F1)", func(t *testing.T, e *coordEnv, _ context.CancelFunc) {
			e.route.issue = func(context.Context, busysend.Prepared) busysend.Disposition {
				if len(e.route.prepared()) == 1 {
					e.clock.Advance(late)
					if out, err := e.deliver(context.Background()); err != nil || out.Kind != busysend.OutcomeNoIssue ||
						out.Wait != store.BusySendWaitHandoverInProgress {
						t.Errorf("event during prompt 0's output = %+v, %v; want no issue, waiting handover_in_progress", out, err)
					}
				}
				return delivered
			}
		}, 1, []string{"closed", "held"}},
		{"eligibility outlasts the issue phase (F3)", func(_ *testing.T, e *coordEnv, _ context.CancelFunc) {
			e.route.eligibility = once(func() { e.clock.Advance(late) })
		}, 0, []string{"held", "held"}},
		{"caller cancels before the issue commit", func(_ *testing.T, e *coordEnv, cancel context.CancelFunc) {
			e.route.authorize = func(context.Context, busysend.Prepared) busysend.Authority {
				cancel()
				return busysend.Authority{Issuer: helper}
			}
		}, 0, []string{"claimed", "claimed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Two separate prompts are essential to this custody schedule.
			e := newCoordEnv(t, apitest.WithBusySendCapabilities(storefix.BusySendWaitOnlyCapabilities()))
			e.admit(t, "a", strings.Repeat("a", 4000))
			e.admit(t, "b", strings.Repeat("b", 4000))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tc.arrange(t, e, cancel)
			out, err := e.deliver(ctx)
			issued := e.route.prepared()
			if got := e.places(t); len(issued) != tc.issued || !slices.Equal(got, tc.places) {
				t.Fatalf("first event = %+v, %v: %d prompts issued, custody %v; want %d issued, custody %v",
					out, err, len(issued), got, tc.issued, tc.places)
			}
			if tc.issued > 0 && !issued[0].IssueDeadline.Equal(e.start.Add(time.Minute)) {
				t.Errorf("prompt 0's issue deadline %v; want the invocation's start plus its issue phase, %v",
					issued[0].IssueDeadline, e.start.Add(time.Minute))
			}
			if tc.places[0] != "claimed" && err != nil {
				t.Errorf("first event: %v", err)
			}
			if tc.places[0] == "claimed" {
				if !errors.Is(err, context.Canceled) {
					t.Errorf("first event = %+v, %v; want the caller's cancellation", out, err)
				}
				// The abandoned claim holds until its own issue deadline.
				if out, err := e.deliver(context.Background()); err != nil || out.Kind != busysend.OutcomeNoIssue ||
					out.Wait != store.BusySendWaitHandoverInProgress || len(e.route.prepared()) != 0 {
					t.Errorf("event before the claim's deadline = %+v, %v; want no issue, waiting handover_in_progress", out, err)
				}
				e.clock.Advance(late)
			}
			if tc.issued > 0 {
				e.sight(t, issued[0].HandoverID, tc.issued)
			}
			if out, err := e.deliver(context.Background()); err != nil || len(e.route.prepared()) != 2 ||
				!slices.Equal(e.places(t), []string{"closed", "closed"}) {
				t.Errorf("next event = %+v, %v: %d prompts issued in all, custody %v; want each Message issued once and closed",
					out, err, len(e.route.prepared()), e.places(t))
			}
		})
	}
}

// TestCoordinatorBoundsEveryCall (SR-3.2; xe-repair-2.md F3): with no
// deadline from its caller, an invocation still bounds every call by phases
// fixed before its eligibility and never renewed: eligibility, the claim, the
// route's authority and the issue commit by the issue phase; the route's
// output by the job; completion, the release and the wait record by the job
// plus its cleanup allowance. An earlier caller deadline bounds them all.
func TestCoordinatorBoundsEveryCall(t *testing.T) {
	t.Parallel()
	b := busysend.Budgets{Issue: time.Minute, Job: 2 * time.Minute, Cleanup: 30 * time.Second}
	for _, tc := range []struct {
		name   string
		caller time.Duration // the caller's own deadline after entry; 0 for none
	}{{"unbounded caller", 0}, {"earlier caller deadline", 30 * time.Second}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Exercise the release deadline with a distinct unissued prompt.
			e := newCoordEnv(t, apitest.WithBusySendCapabilities(storefix.BusySendWaitOnlyCapabilities()))
			e.admit(t, "a", strings.Repeat("a", 4000))
			e.admit(t, "b", strings.Repeat("b", 4000))
			var mu sync.Mutex
			var eligibilityAt time.Time
			seen := map[string][]time.Time{}
			observe := func(name string, ctx context.Context) {
				d, _ := ctx.Deadline()
				mu.Lock()
				defer mu.Unlock()
				if name == "eligibility" {
					eligibilityAt = time.Now()
				}
				seen[name] = append(seen[name], d)
			}
			e.route.observe, e.seam.observe = observe, observe
			// A partial write keeps the barrier, so this one invocation
			// records its completion, releases prompt 1 and records its wait.
			e.route.issue = func(context.Context, busysend.Prepared) busysend.Disposition {
				return busysend.Disposition{Output: store.BusySendOutputPartial, More: true}
			}
			ctx, entry := context.Background(), time.Now()
			if tc.caller > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, entry.Add(tc.caller))
				defer cancel()
			}
			c := busysend.Coordinator{Store: e.seam, Route: e.route, Budgets: b, Now: e.clock.Now}
			if out, err := c.Deliver(ctx, busysend.Event{InstanceID: e.id, Boundary: store.BusySendBoundaryTurnEnd}); err != nil ||
				out.Kind != busysend.OutcomeIssued {
				t.Fatalf("Deliver = %+v, %v; want prompt 0 issued", out, err)
			}
			if got := e.places(t); !slices.Equal(got, []string{"issued", "held"}) {
				t.Fatalf("custody %v; want the partial prompt issued and the separate tail released", got)
			}
			for _, phase := range []struct {
				calls  []string
				budget time.Duration
			}{
				{[]string{"eligibility", "claim", "authorize", "issue commit"}, b.Issue},
				{[]string{"output"}, b.Job},
				{[]string{"completion", "release", "wait"}, b.Job + b.Cleanup},
			} {
				low, high := entry.Add(phase.budget), eligibilityAt.Add(phase.budget)
				if tc.caller > 0 {
					low, high = entry.Add(tc.caller), entry.Add(tc.caller)
				}
				for _, call := range phase.calls {
					if len(seen[call]) == 0 {
						t.Errorf("%s never ran", call)
					}
					for _, d := range seen[call] {
						if d.Before(low) || d.After(high) {
							t.Errorf("%s ran with deadline %v; want one fixed before eligibility, in [%v, %v]", call, d, low, high)
						}
					}
				}
			}
		})
	}
}

// TestCoordinatorIssueCommitBoundary (SR-2.4, SR-3.2; M2 P-C4.3; decision 9):
// the issue deadline is judged once, by the guard inside the issue commit.
// When the issue phase ends at the commit's BEGIN, before the guard reads the
// clock, nothing is issued and the claim returns to Held with the deadline
// wait. When it ends after the guard, before the commit returns, the confirmed
// commit authorizes its one Issue and the completion is recorded. A lost
// acknowledgement grants no output, and the landed issue keeps its barrier
// instead of being released as never issued. A later eligible event, after a
// reopen, delivers what is Held and outputs nothing behind a barrier.
func TestCoordinatorIssueCommitBoundary(t *testing.T) {
	t.Parallel()
	pastIssue := func(e *coordEnv) error {
		e.clock.Advance(2 * time.Minute)
		return nil
	}
	for _, tc := range []struct {
		name          string
		begin, commit func(*coordEnv) error // at the issue commit's BEGIN IMMEDIATE, and once SQLite committed it
		kind          busysend.OutcomeKind
		wait          store.BusySendWaitReason
		issued        int
		places        []string
		later         busysend.OutcomeKind // the reopened later event's outcome
		laterPlaces   []string
	}{
		{"phase ends before the guard", pastIssue, nil, busysend.OutcomeNoIssue, store.BusySendWaitReadinessUnknown, 0,
			[]string{"held", "held"}, busysend.OutcomeIssued, []string{"closed", "closed"}},
		{"phase ends after the guard", nil, pastIssue, busysend.OutcomeIssued, store.BusySendWaitReadinessUnknown, 1,
			[]string{"closed", "held"}, busysend.OutcomeIssued, []string{"closed", "closed"}},
		{"acknowledgement lost", nil, func(*coordEnv) error {
			return errors.New("the issue commit's acknowledgement was lost")
		}, busysend.OutcomeUncertain, "", 0, []string{"issued", "claimed"}, busysend.OutcomeNoIssue, []string{"issued", "held"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Two separate prompts are essential to this custody schedule.
			e := newCoordEnv(t, apitest.WithBusySendCapabilities(storefix.BusySendWaitOnlyCapabilities()))
			e.admit(t, "a", strings.Repeat("a", 4000))
			e.admit(t, "b", strings.Repeat("b", 4000))
			// The route's authority comes just before the issue commit, so the
			// next BEGIN IMMEDIATE and COMMIT are the issue commit's.
			var begin, commit atomic.Bool
			e.route.authorize = func(context.Context, busysend.Prepared) busysend.Authority {
				begin.Store(tc.begin != nil)
				commit.Store(tc.commit != nil)
				return busysend.Authority{Issuer: helper}
			}
			stop, err := store.ObserveSQLiteForTest(e.st, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{
					Before: func(_ context.Context, q string) error {
						if q == "BEGIN IMMEDIATE" && begin.CompareAndSwap(true, false) {
							return tc.begin(e)
						}
						return nil
					},
					AfterCommit: func(context.Context) error {
						if commit.CompareAndSwap(true, false) {
							return tc.commit(e)
						}
						return nil
					},
				})
			})
			if err != nil {
				t.Fatal(err)
			}
			out, err := e.deliver(context.Background())
			if got := e.places(t); err != nil || out.Kind != tc.kind || out.Wait != tc.wait || len(e.route.prepared()) != tc.issued ||
				!slices.Equal(got, tc.places) {
				t.Fatalf("Deliver = %+v, %v: %d prompts issued, custody %v; want %s waiting %q, %d issued, custody %v",
					out, err, len(e.route.prepared()), got, tc.kind, tc.wait, tc.issued, tc.places)
			}
			if tc.wait != "" {
				first := []string{"a", "b"}[slices.Index(tc.places, "held")]
				if r := e.result(t, first); r.Wait == nil || r.Wait.Reason != tc.wait {
					t.Errorf("first Held Message %s's Result = %+v; want it waiting %s", first, r, tc.wait)
				}
			}
			if err := stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			e.reopen(t)
			e.clock.Advance(time.Hour)
			if tc.issued > 0 {
				e.sight(t, e.route.prepared()[0].HandoverID, tc.issued)
			}
			later, err := e.deliver(context.Background())
			if got := e.places(t); err != nil || later.Kind != tc.later || !slices.Equal(got, tc.laterPlaces) ||
				len(e.route.prepared()) != tc.issued+len(later.Issued) {
				t.Errorf("later event = %+v, %v: %d prompts issued in all, custody %v; want %s, custody %v",
					later, err, len(e.route.prepared()), got, tc.later, tc.laterPlaces)
			}
		})
	}
}

// TestCoordinatorHonorsRouteWaits (SR-2.6, SR-3.3): a wait the route reports
// forbids output. At eligibility nothing is claimed; at the route's final
// authority the claim is released. Either way the Message stays Held waiting
// that exact cause, and the next eligible event delivers it.
// b.syg: a compaction wait needs a real owned hold, cleared before the next event.
func TestCoordinatorHonorsRouteWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		arrange  func(*testing.T, *coordEnv)
		wait     store.BusySendWaitReason
		released bool
	}{
		{"eligibility reports compaction", func(t *testing.T, e *coordEnv) {
			e.route.elig.Wait = store.BusySendWaitCompaction
			e.route.authorize = func(context.Context, busysend.Prepared) busysend.Authority {
				t.Error("a prompt was prepared despite the eligibility wait")
				return busysend.Authority{Wait: store.BusySendWaitCompaction}
			}
		}, store.BusySendWaitCompaction, false},
		{"authority reports a running turn", func(_ *testing.T, e *coordEnv) {
			e.route.authorize = func(context.Context, busysend.Prepared) busysend.Authority {
				return busysend.Authority{Wait: store.BusySendWaitTurnRunning}
			}
		}, store.BusySendWaitTurnRunning, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var opts []apitest.SpawnOption
			var owner store.LaunchIdentity
			if tc.wait == store.BusySendWaitCompaction {
				owner = store.LaunchIdentity{Token: strings.ReplaceAll(uuid.NewString(), "-", "")[:16], Socket: apitest.TestSocket,
					PaneID: apitest.TestPaneID, PanePID: apitest.TestPanePID, PaneStarttime: storefix.SeedPaneStarttime}
				opts = append(opts, apitest.WithLaunchIdentity(owner))
			}
			e := newCoordEnv(t, opts...)
			e.admit(t, "m1", "hello")
			gate := store.HookGate{Event: "PreCompact", ParentPID: owner.PanePID, ParentStart: owner.PaneStarttime, SessionID: e.dest.SessionID}
			if tc.wait == store.BusySendWaitCompaction {
				if ok, err := e.st.SetClaudeCompactionHold(context.Background(), e.id, gate, e.clock.Now()); err != nil || !ok {
					t.Fatalf("owned compaction hold = %v, %v; want true", ok, err)
				}
			}
			tc.arrange(t, e)
			var claims atomic.Int32
			if tc.wait == store.BusySendWaitCompaction {
				e.seam.observe = func(name string, _ context.Context) {
					if name == "claim" {
						claims.Add(1)
					}
				}
			}
			out, err := e.deliver(context.Background())
			if err != nil || out.Kind != busysend.OutcomeNoIssue || out.Wait != tc.wait || (out.HandoverID != "") != tc.released ||
				len(e.route.prepared()) != 0 {
				t.Fatalf("Deliver = %+v, %v with %d prompts issued; want no issue, waiting %s", out, err, len(e.route.prepared()), tc.wait)
			}
			if r, got := e.result(t, "m1"), e.places(t); r.Wait == nil || r.Wait.Reason != tc.wait || !slices.Equal(got, []string{"held"}) {
				t.Errorf("Result %+v, custody %v; want Held, waiting %s", r, got, tc.wait)
			}
			if tc.wait == store.BusySendWaitCompaction {
				if got := claims.Load(); got != 0 {
					t.Errorf("eligibility-wait Deliver made %d claim calls; want zero", got)
				}
				entry, err := e.st.SampleClaudeCompaction(e.id)
				if err != nil || entry == nil || !entry.Active {
					t.Fatalf("compaction completion entry = %+v, %v; want active hold", entry, err)
				}
				gate.Event = "PostCompact"
				if ok, err := e.st.ClearClaudeCompactionHold(context.Background(), e.id, gate, entry, e.clock.Now()); err != nil || !ok {
					t.Fatalf("owned compaction completion = %v, %v; want true", ok, err)
				}
			}
			e.route.elig.Wait, e.route.authorize = "", nil
			if out, err := e.deliver(context.Background()); err != nil || out.Kind != busysend.OutcomeIssued || len(e.route.prepared()) != 1 {
				t.Errorf("next eligible event = %+v, %v; want the Message issued", out, err)
			}
			if tc.wait == store.BusySendWaitCompaction {
				if got := claims.Load(); got != 1 {
					t.Errorf("eligible Deliver after clear left %d claim calls; want one observed claim", got)
				}
			}
		})
	}
}

// steered is Claude's PostToolBatch output for a Steer Turn prompt: complete,
// with its emission order at its unproven boundary, and at most one prompt
// per output (More false).
var steered = busysend.Disposition{Output: store.BusySendOutputComplete, Order: store.BusySendOrderEmissionComplete,
	UnprovenBoundary: true}

// TestCoordinatorSteersOnePromptPerBoundary (SR-2.2, SR-2.3, SR-3.3, SR-3.4's
// store side; M1 Held-to-Final progress; M2 P-C4.2): at a working agent's
// parent tool boundary, under the Steer Turn row's own measure, an invocation
// claims only the Steer Turn prefix before the first Wait Turn Message and,
// with a route that hands over one prompt per output, issues the first
// prompt, records its completion and returns only the never-issued remainder
// to Held, still reserved and ahead of every later Message. The next tool
// boundary claims that remainder first, though the first prompt still awaits
// take evidence, and nothing later overtakes it. At turn end the
// AD-owned-work rule waits readiness_unknown until the parent Stop's
// evidence; then the Wait Turn Message and everything after it go in one
// prompt under Wait Turn's measure. Each Message ends with its own Final
// Result.
func TestCoordinatorSteersOnePromptPerBoundary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newCoordEnv(t)
	texts := map[string]string{"s1": strings.Repeat("a", 5000), "s2": strings.Repeat("b", 5000), "s3": "<system-reminder>s3</system-reminder>",
		"w1": "a Wait Turn Message", "s4": "a Steer Turn Message behind it", "late": "a Steer Turn Message sent after the first boundary"}
	requests := []string{"s1", "s2", "s3", "w1", "s4"}
	for _, r := range requests {
		mode := store.BusySendSteerTurn
		if r == "w1" {
			mode = store.BusySendWaitTurn
		}
		e.admitIn(t, mode, r, texts[r])
	}
	if a := apitest.ApplyAgentHook(t, e.path, e.id, "UserPromptSubmit", e.dest.SessionID); !a.Applied {
		t.Fatalf("UserPromptSubmit %+v; want applied", a)
	}
	custody := func() []string {
		facts, err := apitest.ReadBusySendFacts(e.path, e.id)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range facts.Messages {
			out = append(out, fmt.Sprintf("%s reserved=%t", m.Place, m.Reserved))
		}
		return out
	}
	e.route.issue = func(context.Context, busysend.Prepared) busysend.Disposition { return steered }

	out, err := e.event(ctx, store.BusySendBoundaryToolBoundary)
	issued := e.route.prepared()
	if err != nil || len(issued) != 1 {
		t.Fatalf("first tool boundary = %+v, %v with %d prompts issued; want one", out, err, len(issued))
	}
	if want := (busysend.Outcome{Kind: busysend.OutcomeIssued, HandoverID: issued[0].HandoverID,
		Issued: []busysend.Disposition{steered}}); !reflect.DeepEqual(out, want) {
		t.Errorf("first tool boundary = %+v; want %+v", out, want)
	}
	held := "held reserved=true"
	if got := custody(); !slices.Equal(got, []string{"closed reserved=false", held, held, held, held}) {
		t.Fatalf("custody after the first tool boundary %q; want s1 closed and the rest Held and reserved", got)
	}
	e.admitIn(t, store.BusySendSteerTurn, "late", texts["late"])
	out, err = e.event(ctx, store.BusySendBoundaryToolBoundary)
	if issued = e.route.prepared(); err != nil || out.Kind != busysend.OutcomeIssued || len(issued) != 2 {
		t.Fatalf("next tool boundary = %+v, %v with %d prompts issued in all; want the returned remainder issued", out, err, len(issued))
	}
	closed := "closed reserved=false"
	if got := custody(); !slices.Equal(got, []string{closed, closed, closed, held, held, held}) {
		t.Fatalf("custody after the next tool boundary %q; want s1 to s3 closed and the rest Held and reserved", got)
	}

	e.route.issue = nil
	if out, err := e.deliver(ctx); err != nil || out.Kind != busysend.OutcomeNoIssue || out.Wait != store.BusySendWaitReadinessUnknown ||
		len(e.route.prepared()) != 2 {
		t.Fatalf("turn end before the Stop's evidence = %+v, %v; want no issue, waiting readiness_unknown", out, err)
	}
	pid, start, err := storefix.AgentHookParent(e.st, e.id)
	if err != nil {
		t.Fatal(err)
	}
	stop := store.BusySendTurnEnd{InstanceID: e.id, Gate: store.HookGate{Event: "Stop", ParentPID: pid, ParentStart: start,
		SessionID: e.dest.SessionID}, Destination: e.dest, At: e.clock.Now().Add(time.Millisecond)}
	if stop.Prompts, err = e.st.ReadBusySendTurnEndPrompts(ctx, stop); err != nil {
		t.Fatal(err)
	}
	if got, err := e.st.RecordBusySendTurnEnd(ctx, stop); err != nil ||
		got != (store.BusySendTurnEndResult{Outcome: store.BusySendTurnEndRecorded, Recorded: 2}) {
		t.Fatalf("parent Stop = %+v, %v; want both steered prompts admitted", got, err)
	}
	if out, err := e.deliver(ctx); err != nil || out.Kind != busysend.OutcomeIssued {
		t.Fatalf("turn end after the Stop = %+v, %v; want issued", out, err)
	}

	body := func(texts ...string) string {
		var b strings.Builder
		for i, s := range texts {
			if i > 0 {
				b.WriteString("\n\n")
			}
			fmt.Fprintf(&b, "[agent-director: message %d of %d]\n%s", i+1, len(texts), s)
		}
		return b.String()
	}
	issued = e.route.prepared()
	prompt := func(i, count int, rendered int64, texts ...string) busysend.Prepared {
		return busysend.Prepared{HandoverID: issued[i].HandoverID, PromptCount: count, Destination: e.dest, Body: []byte(body(texts...)),
			RenderedBytes: rendered, IssueDeadline: e.start.Add(time.Minute)}
	}
	want := []busysend.Prepared{
		prompt(0, 2, int64(len(body(texts["s1"]))), texts["s1"]),
		// Both system-reminder tags expand by three bytes in Steer Turn.
		prompt(1, 1, int64(len(body(texts["s2"], texts["s3"])))+6, texts["s2"], texts["s3"]),
		prompt(2, 1, int64(len(body(texts["w1"], texts["s4"], texts["late"])))+169, texts["w1"], texts["s4"], texts["late"]),
	}
	if !reflect.DeepEqual(issued, want) || issued[0].HandoverID == issued[1].HandoverID || issued[1].HandoverID == issued[2].HandoverID {
		for i := range issued {
			t.Errorf("issued prompt %d: %s %d/%d, %d bytes (%d measured)", i, issued[i].HandoverID, issued[i].PromptIndex,
				issued[i].PromptCount, len(issued[i].Body), issued[i].RenderedBytes)
		}
		t.Fatal("want s1 alone of two prompts, then s2 and s3, then w1, s4 and late, each in its own hand-over with its exact bytes")
	}
	for _, request := range append(requests, "late") {
		if r := e.result(t, request); r.Class != store.BusySendClassSentUnconfirmed || !r.Final || r.Reason != "handed_over_not_proven" {
			t.Errorf("%s Result = %+v; want Final sent_unconfirmed handed_over_not_proven", request, r)
		}
	}
}

// forceClaim claims a force call on e's agent at the clock's now, under the
// Launch's stored measure, with the API call's 12 s active phase and 3 s cleanup.
func (e *coordEnv) forceClaim(t *testing.T) store.BusySendForceClaim {
	t.Helper()
	l, err := e.st.GetBusySendPublishedLaunch(e.id)
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.st.ClaimBusySendForce(context.Background(), store.BusySendForceClaimRequest{InstanceID: e.id, Launch: l,
		ForceID: uuid.NewString(), OwnerCallID: uuid.NewString(), ActiveBudget: 12 * time.Second,
		CleanupBudget: 3 * time.Second, At: e.clock.Now()})
	if err != nil || c.Handover == nil {
		t.Fatalf("force claim %+v, %v; want a running force", c, err)
	}
	return c
}

// forceBudgets are a forced wake's own phases, wider than the force's.
var forceBudgets = busysend.Budgets{Issue: time.Minute, Job: 2 * time.Minute, Cleanup: 30 * time.Second}

// wake runs one forced wake's finite invocation on e.clock.
func (e *coordEnv) wake(ctx context.Context) (busysend.Outcome, error) {
	c := busysend.Coordinator{Store: e.seam, Route: e.route, Budgets: forceBudgets, Now: e.clock.Now}
	return c.DeliverForcePrompt(ctx, busysend.Event{InstanceID: e.id, Boundary: store.BusySendBoundaryForce})
}

// force reads forceID as get-force does.
func (e *coordEnv) force(t *testing.T, forceID string) store.BusySendForce {
	t.Helper()
	l, err := e.st.ReadBusySendForce(forceID)
	if err != nil || l.ForceResult == nil {
		t.Fatalf("ReadBusySendForce(%s) = %+v, %v", forceID, l, err)
	}
	return *l.ForceResult
}

// pauseRequest is a new pause call's request for e's captured Launch, on the
// clock, with a minute of budget left.
func (e *coordEnv) pauseRequest() store.BusySendPauseRequest {
	return store.BusySendPauseRequest{InstanceID: e.id, LaunchID: e.dest.LaunchID, LaunchToken: e.dest.LaunchToken,
		OwnerCallID: uuid.NewString(), Deadline: e.clock.Now().Add(time.Minute), Now: e.clock.Now}
}

// pause is the real conditional pause's claim attempt (SR-6.5) for a new call.
func (e *coordEnv) pause(t *testing.T) store.BusySendPauseDecision {
	t.Helper()
	d, err := e.st.ClaimBusySendPauseWithin(context.Background(), e.pauseRequest(), 10*time.Second)
	if err != nil {
		t.Fatalf("ClaimBusySendPauseWithin: %v", err)
	}
	return d
}

// TestCoordinatorDrivesForcePrompts (SR-3.4, SR-4.3; M2 P-C4.3 and P-C4.6 at
// the intent and output seam): each forced wake issues at most one frozen
// prompt of the running force. At its only output the prompt's intent is
// durable and its Messages show forced; the remainder stays claimed by the
// force after the wake, and a repeated wake issues nothing. The next prompt
// issues only once the first has both its order secured and its admission
// recorded, each alone being insufficient: a sighting after partial output
// admits without securing order; the fake route's qualified order alone
// supplies no admission. Both allow the next prompt to issue to the original
// destination under the original issue deadline.
func TestCoordinatorDrivesForcePrompts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		order, admit bool
	}{
		{"admission without order", false, true},
		{"order without admission", true, false},
		{"admission and order", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newCoordEnv(t)
			e.admit(t, "a", strings.Repeat("a", 5000))
			e.admit(t, "b", strings.Repeat("b", 5000))
			c := e.forceClaim(t)
			first := delivered
			if !tc.order {
				first = busysend.Disposition{Output: store.BusySendOutputPartial, More: true}
			}
			e.route.issue = func(ctx context.Context, p busysend.Prepared) busysend.Disposition {
				h, err := e.st.ReadBusySendHandover(ctx, p.HandoverID)
				if err != nil {
					t.Errorf("ReadBusySendHandover at output: %v", err)
					return first
				}
				if got := h.Prompts[p.PromptIndex]; got.Emission != store.BusySendEmissionIssued || got.Transport != "" ||
					!e.result(t, "a").Forced {
					t.Errorf("at prompt %d's output its record is %+v, a forced %t; want issued with nothing observed, forced",
						p.PromptIndex, got, e.result(t, "a").Forced)
				}
				return first
			}
			ctx := context.Background()
			out, err := e.wake(ctx)
			if err != nil || out.Kind != busysend.OutcomeIssued || len(out.Issued) != 1 || len(e.route.prepared()) != 1 ||
				e.places(t)[1] != "claimed" {
				t.Fatalf("first wake = %+v, %v with %d prompts issued, custody %v; want prompt 0 alone, b still claimed",
					out, err, len(e.route.prepared()), e.places(t))
			}
			e.route.issue = nil
			if again, err := e.wake(ctx); err != nil || again.Kind != busysend.OutcomeNoIssue || len(e.route.prepared()) != 1 {
				t.Fatalf("repeated wake = %+v, %v; want nothing issued", again, err)
			}
			if tc.admit {
				e.sight(t, c.Handover.HandoverID, 1)
			}
			h, err := e.st.ReadBusySendHandover(ctx, c.Handover.HandoverID)
			if err != nil {
				t.Fatal(err)
			}
			if p := h.Prompts[0]; (p.OrderKind != "") != tc.order || (!tc.order && p.Transport != store.BusySendTransportPartial) {
				t.Fatalf("first prompt before the next wake = %+v; want order %t and partial output when unordered", p, tc.order)
			}
			next, err := e.wake(ctx)
			issued := e.route.prepared()
			if !tc.order || !tc.admit {
				if err != nil || next.Kind != busysend.OutcomeNoIssue || len(issued) != 1 {
					t.Errorf("wake with order %t, admission %t = %+v, %v with %d issued; want nothing more", tc.order, tc.admit, next, err, len(issued))
				}
				return
			}
			if err != nil || next.Kind != busysend.OutcomeIssued || len(issued) != 2 || issued[1].HandoverID != c.Handover.HandoverID ||
				issued[1].PromptIndex != 1 || issued[1].Destination != e.dest || !issued[1].IssueDeadline.Equal(e.start.Add(12*time.Second)) {
				t.Fatalf("wake after order and admission = %+v, %v, issued %+v; want prompt 1 to %+v under the original deadline",
					next, err, issued, e.dest)
			}
			if last, err := e.wake(ctx); err != nil || last.Kind != busysend.OutcomeNoIssue || len(e.route.prepared()) != 2 {
				t.Errorf("wake with nothing left = %+v, %v; want no issue", last, err)
			}
		})
	}
}

// TestCoordinatorClipsForcePhases (SR-3.2; E5 Main Agent decision 1): a
// forced wake's phases are its own budgets clipped to the force's original
// recorded deadlines, never renewed: the route's authority and the issue
// commit end by the 12 s active phase, and the output and the completion
// record by the 15 s call deadline (code review y2 F1). Time the prompt's
// read consumes comes out of them too (test review y2 F2): a wake near the
// active phase's end gets only what remains after its read, and one whose
// read outlasts the active phase calls nothing.
func TestCoordinatorClipsForcePhases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		offset, read time.Duration // the wake's clock after the force's claim, and what its prompt read takes
		issue, job   time.Duration // what remains of the force's phases after the read; 0 for no call
	}{
		{"a wake at the call's entry", 0, 5 * time.Second, 7 * time.Second, 10 * time.Second},
		{"a wake near the active phase's end", 10 * time.Second, time.Second, time.Second, 4 * time.Second},
		{"a read that outlasts the active phase", 11 * time.Second, time.Second + time.Millisecond, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newCoordEnv(t)
			e.admit(t, "a", strings.Repeat("a", 5000))
			e.admit(t, "b", strings.Repeat("b", 5000))
			c := e.forceClaim(t)
			if h := c.Handover; !h.IssueDeadline.Equal(e.start.Add(12*time.Second)) || !h.JobDeadline.Equal(e.start.Add(15*time.Second)) ||
				c.Force.CallDeadlineMillis != e.start.Add(15*time.Second).UnixMilli() {
				t.Fatalf("force %+v with hand-over deadlines %v, %v; want 12 s and 15 s after its entry", c.Force, h.IssueDeadline, h.JobDeadline)
			}
			e.clock.Advance(tc.offset)
			var mu sync.Mutex
			var authorizeAt time.Time
			seen := map[string][]time.Time{}
			observe := func(name string, ctx context.Context) {
				d, _ := ctx.Deadline()
				mu.Lock()
				defer mu.Unlock()
				if name == "authorize" {
					authorizeAt = time.Now()
				}
				seen[name] = append(seen[name], d)
			}
			e.route.observe, e.seam.observe = observe, observe
			e.seam.forceRead = func() { e.clock.Advance(tc.read) }
			entry := time.Now()
			out, err := e.wake(context.Background())
			if tc.issue == 0 {
				if err != nil || out.Kind != busysend.OutcomeNoIssue || len(seen) != 0 || !slices.Equal(e.places(t), []string{"claimed", "claimed"}) {
					t.Errorf("wake whose read outlasts the active phase = %+v, %v, calls %v; want no call and both Messages still claimed",
						out, err, seen)
				}
				return
			}
			if err != nil || out.Kind != busysend.OutcomeIssued {
				t.Fatalf("wake = %+v, %v; want prompt 0 issued", out, err)
			}
			if issued := e.route.prepared(); !issued[0].IssueDeadline.Equal(c.Handover.IssueDeadline) {
				t.Errorf("prompt 0's issue deadline %v; want the force's original %v", issued[0].IssueDeadline, c.Handover.IssueDeadline)
			}
			for _, phase := range []struct {
				calls  []string
				budget time.Duration
			}{
				{[]string{"authorize", "issue commit"}, tc.issue},
				{[]string{"output"}, tc.job},
				{[]string{"completion"}, tc.job},
			} {
				low, high := entry.Add(phase.budget), authorizeAt.Add(phase.budget)
				for _, call := range phase.calls {
					if len(seen[call]) != 1 {
						t.Errorf("%s ran %d times; want once", call, len(seen[call]))
					}
					for _, d := range seen[call] {
						if d.Before(low) || d.After(high) {
							t.Errorf("%s ran with deadline %v; want one fixed at entry, in [%v, %v]", call, d, low, high)
						}
					}
				}
			}
		})
	}
}

// TestCoordinatorForceCallEndFence (SR-4.3, SR-2.4; M1 G3
// ForceFencedAtCallEnd; E2 decision 9): a wake holding the force's prompt
// cannot persist intent once the call has ended, so nothing is output and the
// call's end has returned the Messages to Held. A call end during an
// authorized output leaves that output's completion its meaning: it secures
// order and the pending force keeps waiting for admission. An unacknowledged
// issue commit grants no output and leaves its landed intent in custody.
func TestCoordinatorForceCallEndFence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		endAt   string // "authorize" or "output": where the call ends; "" for none
		lostAck bool
		kind    busysend.OutcomeKind
		issued  int
		places  []string
		outcome store.BusySendForceOutcome
	}{
		{"the call ends before the issue commit", "authorize", false, busysend.OutcomeStale, 0, []string{"held", "held"},
			store.BusySendForceRefused},
		{"the call ends during output", "output", false, busysend.OutcomeIssued, 1, []string{"closed", "held"},
			store.BusySendForcePending},
		{"the issue COMMIT unacknowledged", "", true, busysend.OutcomeUncertain, 0, []string{"issued", "claimed"},
			store.BusySendForceRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newCoordEnv(t)
			e.admit(t, "a", strings.Repeat("a", 5000))
			e.admit(t, "b", strings.Repeat("b", 5000))
			c := e.forceClaim(t)
			end := func() {
				if got, err := e.st.EndBusySendForceCall(context.Background(), c.Ref, e.clock.Now()); err != nil || !got.Ended {
					t.Errorf("call end %+v, %v; want it recorded", got, err)
				}
			}
			var commit atomic.Bool
			e.route.authorize = func(context.Context, busysend.Prepared) busysend.Authority {
				if tc.endAt == "authorize" {
					end()
				}
				commit.Store(tc.lostAck)
				return busysend.Authority{Issuer: helper}
			}
			e.route.issue = func(context.Context, busysend.Prepared) busysend.Disposition {
				if tc.endAt == "output" {
					end()
				}
				return delivered
			}
			stop, err := store.ObserveSQLiteForTest(e.st, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{AfterCommit: func(context.Context) error {
					if commit.CompareAndSwap(true, false) {
						return errors.New("the issue commit's acknowledgement was lost")
					}
					return nil
				}})
			})
			if err != nil {
				t.Fatal(err)
			}
			out, err := e.wake(context.Background())
			if err := stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := e.places(t); err != nil || out.Kind != tc.kind || len(e.route.prepared()) != tc.issued || !slices.Equal(got, tc.places) {
				t.Fatalf("wake = %+v, %v: %d issued, custody %v; want %s, %d issued, custody %v",
					out, err, len(e.route.prepared()), got, tc.kind, tc.issued, tc.places)
			}
			if f := e.force(t, c.Force.ForceID); f.Outcome != tc.outcome {
				t.Errorf("force %+v; want %s", f, tc.outcome)
			}
		})
	}
}

// TestCoordinatorReleasesAbandonedForce (SR-3.2, SR-4.3; E5 Main Agent
// decisions 7 and 8; M1 G3 ForceEndReleases): an eligible event finishes a
// force whose call never ended, once its recorded deadline has strictly
// passed, even while the route then waits: nothing is issued, the issued
// Message keeps its custody and stays forced, and the never-issued one is Held
// again, no longer forced, waiting the route's cause. Once the route is
// eligible, ordinary delivery hands it over in a new hand-over.
func TestCoordinatorReleasesAbandonedForce(t *testing.T) {
	t.Parallel()
	e := newCoordEnv(t)
	e.admit(t, "a", strings.Repeat("a", 5000))
	e.admit(t, "b", strings.Repeat("b", 5000))
	c := e.forceClaim(t)
	ctx := context.Background()
	if out, err := e.wake(ctx); err != nil || out.Kind != busysend.OutcomeIssued {
		t.Fatalf("forced wake = %+v, %v; want prompt 0 issued", out, err)
	}
	e.route.elig.Wait = store.BusySendWaitTurnRunning
	e.clock.Advance(15 * time.Second)
	if out, err := e.deliver(ctx); err != nil || out.Kind != busysend.OutcomeNoIssue || out.Wait != store.BusySendWaitTurnRunning ||
		e.force(t, c.Force.ForceID).Outcome != store.BusySendForceRunning || !slices.Equal(e.places(t), []string{"closed", "claimed"}) {
		t.Fatalf("event at the call's deadline = %+v, %v, custody %v; want the force still running", out, err, e.places(t))
	}
	e.clock.Advance(time.Millisecond)
	out, err := e.deliver(ctx)
	if f := e.force(t, c.Force.ForceID); err != nil || out.Kind != busysend.OutcomeNoIssue || out.Wait != store.BusySendWaitTurnRunning ||
		len(e.route.prepared()) != 1 || f.Outcome != store.BusySendForcePending || f.CallEndedAtMillis != 0 {
		t.Fatalf("event just after the deadline = %+v, %v, force %+v; want the force pending with no call end, nothing issued", out, err, f)
	}
	if a, b := e.result(t, "a"), e.result(t, "b"); !a.Forced || b.Forced || b.Class != store.BusySendClassHeld || b.Wait == nil ||
		b.Wait.Reason != store.BusySendWaitTurnRunning {
		t.Errorf("Results a %+v, b %+v; want a forced, b Held unforced waiting turn_running", a, b)
	}
	e.sight(t, c.Handover.HandoverID, 1)
	e.route.elig.Wait = ""
	if out, err := e.deliver(ctx); err != nil || out.Kind != busysend.OutcomeIssued || out.HandoverID == c.Handover.HandoverID {
		t.Fatalf("eligible event = %+v, %v; want b issued in a new hand-over", out, err)
	}
	if b := e.result(t, "b"); !b.Final || b.Forced || e.force(t, c.Force.ForceID).Outcome != store.BusySendForceHandedOver {
		t.Errorf("b %+v; want Final by ordinary delivery, unforced, and the force handed_over", b)
	}
}

// TestCoordinatorPauseFencesForcePrompts (SR-6.5, SR-2.4, SR-4.3; M2 P-C4.6,
// P-C4.7 issue side): a running force's call is no pending force, so the
// waiting agent's real conditional pause claims it, and the claim fences the
// force's issue commit (force.go's, BusySendGuardPause) for its first prompt,
// and for a later prompt whose cursor the wake read before the claim, after
// prompt 0 was written whole and admitted. The fenced wake writes nothing: no
// output, intent, issuer or forced Message; the force's call then ends by
// E5's rules, refused not_issued, or handed_over admitted with prompt 0's
// Result unchanged, its never-issued Messages Held unforced in order. The
// claim's matrix is internal/store's; the hook routes' fences internal/hook's.
func TestCoordinatorPauseFencesForcePrompts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		later   bool
		places  []string // custody at the call's end
		outcome store.BusySendForceOutcome
		reason  store.BusySendForceReason
	}{
		{"the first prompt", false, []string{"held", "held"}, store.BusySendForceRefused, store.BusySendForceNotIssued},
		{"a later prompt's retained cursor", true, []string{"closed", "held"}, store.BusySendForceHandedOver, store.BusySendForceAdmitted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			e := newCoordEnv(t)
			e.admit(t, "a", strings.Repeat("a", 5000))
			e.admit(t, "b", strings.Repeat("b", 5000))
			c := e.forceClaim(t)
			claim := func() {
				if d := e.pause(t); d.Kind != store.BusySendPauseDecisionClaimed {
					t.Fatalf("pause claim %+v; want claimed beside the running force", d)
				}
			}
			if tc.later {
				if out, err := e.wake(ctx); err != nil || out.Kind != busysend.OutcomeIssued {
					t.Fatalf("first wake = %+v, %v; want prompt 0 issued", out, err)
				}
				e.sight(t, c.Handover.HandoverID, 1)
				e.route.authorize = func(_ context.Context, p busysend.Prepared) busysend.Authority {
					if p.PromptIndex != 1 {
						t.Errorf("the wake read prompt %d; want the next cursor, 1", p.PromptIndex)
					}
					claim()
					return busysend.Authority{Issuer: helper}
				}
			} else {
				claim()
			}
			a, fence, issued := e.result(t, "a"), storefix.ReadLaunchFence(t, e.st, e.dest.LaunchID), len(e.route.prepared())
			out, err := e.wake(ctx)
			var guard *store.BusySendGuardError
			if refusals := e.seam.refused(); len(refusals) != 1 || !errors.As(refusals[0], &guard) || guard.Failure != store.BusySendGuardPause {
				t.Errorf("issue commit refusals %v; want one, by the pause fence", refusals)
			}
			if want := (busysend.Outcome{Kind: busysend.OutcomeNoIssue, Wait: store.BusySendWaitReadinessUnknown,
				HandoverID: c.Handover.HandoverID}); err != nil || !reflect.DeepEqual(out, want) || len(e.route.prepared()) != issued {
				t.Fatalf("fenced wake = %+v, %v with %d prompts issued in all; want %+v and nothing more", out, err, len(e.route.prepared()), want)
			}
			if got := storefix.ReadLaunchFence(t, e.st, e.dest.LaunchID); !reflect.DeepEqual(got, fence) || !reflect.DeepEqual(e.result(t, "a"), a) {
				t.Errorf("after the fenced wake: Launch fence %+v, a %+v; want unchanged %+v, %+v", got, e.result(t, "a"), fence, a)
			}
			end, err := e.st.EndBusySendForceCall(ctx, c.Ref, e.clock.Now())
			if err != nil || !end.Ended || end.Force.Outcome != tc.outcome || end.Force.Reason != tc.reason {
				t.Fatalf("call end %+v, %v; want %s %s", end, err, tc.outcome, tc.reason)
			}
			if got := e.places(t); !slices.Equal(got, tc.places) {
				t.Errorf("custody after the call's end %v; want %v", got, tc.places)
			}
			if r := e.result(t, "b"); r.Class != store.BusySendClassHeld || r.Final || r.Forced {
				t.Errorf("b %+v; want Held, unforced", r)
			}
			if r := e.result(t, "a"); tc.later && !reflect.DeepEqual(r, a) || !tc.later && (r.Class != store.BusySendClassHeld || r.Forced) {
				t.Errorf("a %+v; want prompt 0's Result unchanged, or Held unforced when never issued", r)
			}
		})
	}
}

// TestCoordinatorPauseLosesToIssuedInput (SR-6.5, SR-2.4; M2 P-C4.5, P-C4.6
// issue side): the representative intent-first order at the shared
// issue/claim boundary. Once a prompt's issue commit landed, before its output
// completed, the waiting agent's real conditional pause refuses turn_pending,
// claiming nothing, and the output keeps its meaning: its completion is
// recorded and the Message is Final. The claim's other predicates are
// internal/store's.
func TestCoordinatorPauseLosesToIssuedInput(t *testing.T) {
	t.Parallel()
	e := newCoordEnv(t)
	e.admit(t, "m1", "hello")
	var decision store.BusySendPauseDecision
	e.route.issue = func(context.Context, busysend.Prepared) busysend.Disposition {
		fence := storefix.ReadLaunchFence(t, e.st, e.dest.LaunchID)
		decision = e.pause(t)
		if got := storefix.ReadLaunchFence(t, e.st, e.dest.LaunchID); len(fence.Prompts) != 1 || !reflect.DeepEqual(got, fence) {
			t.Errorf("Launch fence across the pause %+v → %+v; want the issued prompt's unchanged", fence, got)
		}
		return delivered
	}
	ctx := context.Background()
	if out, err := e.deliver(ctx); err != nil || out.Kind != busysend.OutcomeIssued || len(e.route.prepared()) != 1 {
		t.Fatalf("Deliver = %+v, %v; want m1 issued", out, err)
	}
	if want := (store.BusySendPauseDecision{Kind: store.BusySendPauseDecisionRefused, Cause: store.BusySendPauseTurnPending}); !reflect.DeepEqual(decision, want) {
		t.Errorf("pause at the issued prompt = %+v; want %+v", decision, want)
	}
	if row, err := e.st.GetSpawn(e.id); err != nil || row.State != store.StateWaiting {
		t.Errorf("row %+v, %v; want raw state waiting", row, err)
	}
	if d, err := e.st.CheckBusySendPauseWithin(ctx, e.pauseRequest(), 10*time.Second); err != nil ||
		!reflect.DeepEqual(d, store.BusySendPauseDecision{Kind: store.BusySendPauseDecisionClear}) {
		t.Errorf("plain Check = %+v, %v; want clear, with no claim standing or released", d, err)
	}
	if r := e.result(t, "m1"); r.Class != store.BusySendClassSentUnconfirmed || !r.Final || !slices.Equal(e.places(t), []string{"closed"}) {
		t.Errorf("m1 %+v, custody %v; want Final sent_unconfirmed, closed", r, e.places(t))
	}
}
