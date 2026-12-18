package store_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// newCompactionInbox opts into a recorded pane start through the shared seed
// options, leaving the ordinary inbox's NULL-start premise unchanged.
func newCompactionInbox(t *testing.T, texts ...string) *busySendInbox {
	t.Helper()
	identity := store.LaunchIdentity{Token: goodToken, Socket: apitest.TestSocket,
		PaneID: apitest.TestPaneID, PanePID: apitest.TestPanePID, PaneStarttime: storefix.SeedPaneStarttime}
	return newBusySendInboxSeeded(t, nil, []apitest.SpawnOption{apitest.WithLaunchIdentity(identity)}, texts...)
}

// compactionGate checks the seeded owner and captures its pane/session without
// repairing the row; direct hold calls require a recorded nonempty start.
func compactionGate(t *testing.T, in *busySendInbox, event string) store.HookGate {
	t.Helper()
	pid, start, err := storefix.AgentHookParent(in.s, in.id)
	if err != nil {
		t.Fatal(err)
	}
	row, err := in.s.GetSpawn(in.id)
	if err != nil {
		t.Fatal(err)
	}
	if pid <= 0 || start == "" || row.Identity.PanePID != pid || row.Identity.PaneStarttime != start ||
		row.Identity.Token == "" || row.Identity.Token != in.dest.LaunchToken || row.SessionID != in.dest.SessionID {
		t.Fatalf("compaction gate setup identity = %+v, session=%q; want recorded parent %d/%q, published token %q and session %q",
			row.Identity, row.SessionID, pid, start, in.dest.LaunchToken, in.dest.SessionID)
	}
	return store.HookGate{Event: event, ParentPID: pid, ParentStart: start, SessionID: in.dest.SessionID}
}

func setCompaction(t *testing.T, in *busySendInbox) {
	t.Helper()
	if ok, err := in.s.SetClaudeCompactionHold(context.Background(), in.id, compactionGate(t, in, "PreCompact"), in.clock.Now()); err != nil || !ok {
		t.Fatalf("SetClaudeCompactionHold = %v, %v; want a new generation", ok, err)
	}
}

func sampleCompaction(t *testing.T, in *busySendInbox) *store.ClaudeCompactionSample {
	t.Helper()
	sample, err := in.s.SampleClaudeCompaction(in.id)
	if err != nil || sample == nil || !sample.Active {
		t.Fatalf("SampleClaudeCompaction = %+v, %v; want active entry sample", sample, err)
	}
	return sample
}

func clearCompaction(t *testing.T, in *busySendInbox) {
	t.Helper()
	if ok, err := in.s.ClearClaudeCompactionHold(context.Background(), in.id, compactionGate(t, in, "PostCompact"), sampleCompaction(t, in), in.clock.Now()); err != nil || !ok {
		t.Fatalf("clear = %v, %v; want first clear", ok, err)
	}
}

// compactBeforeWrite lets the already-decided writer reach BEGIN, commits
// PreCompact on a second real SQLite connection, then lets the writer proceed.
func compactBeforeWrite(t *testing.T, in *busySendInbox, write func() error) error {
	t.Helper()
	rival, err := store.Open(in.path)
	if err != nil {
		t.Fatal(err)
	}
	defer rival.Close()
	g := compactionGate(t, in, "PreCompact")
	entered, release := make(chan struct{}), make(chan struct{})
	var once, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	store.ObserveDecisionBoundaryForTest(t, in.s, in.path, func(_ context.Context, q string) error {
		if q == "BEGIN IMMEDIATE" {
			once.Do(func() { close(entered); <-release })
		}
		return nil
	}, nil)
	done := make(chan error, 1)
	go func() { done <- write() }()
	awaitSignal(t, entered, "stale writer before BEGIN IMMEDIATE")
	if ok, err := rival.SetClaudeCompactionHold(context.Background(), in.id, g, in.clock.Now()); err != nil || !ok {
		t.Errorf("intervening PreCompact = %v, %v; want a new hold", ok, err)
	}
	unblock()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("writer did not finish after PreCompact committed")
	}
	return nil
}

// b.syg: initial admission and refresh retain lifecycle/dialog/owner/follower
// precedence, while compaction outranks running-turn and readiness waits.
func TestBusySendCompactionAdmission(t *testing.T) {
	for _, state := range []string{store.StateWaiting, store.StateWorking, store.StateCheckPermission, store.StatePending, store.StateEnded} {
		t.Run(state, func(t *testing.T) {
			in := newCompactionInbox(t)
			in.clock = tmuxfix.NewClock(time.Unix(1900000000, 0))
			setCompaction(t, in)
			if state != store.StateWaiting {
				storefix.SeedRawLifecycleState(t, in.path, in.id, state)
			}
			want := store.BusySendWaitCompaction
			switch state {
			case store.StateCheckPermission:
				want = store.BusySendWaitDialog
			case store.StatePending:
				want = store.BusySendWaitAgentStarting
			case store.StateEnded:
				want = store.BusySendWaitLaunchEnded
			}
			res, err := in.s.AdmitBusySend(store.BusySendAdmissionRequest{InstanceID: in.id, Text: []byte("first")})
			if err != nil || res.Outcome != store.BusySendAdmitted || res.Result.Class != store.BusySendClassHeld || res.Result.Wait == nil || res.Result.Wait.Reason != want || res.Result.Final {
				t.Fatalf("admission = %+v, %v; want Held wait %s", res, err, want)
			}
			obs, err := in.s.ReadBusySendObservation(in.id, store.DefaultLockWait)
			if err != nil || obs == nil || obs.FirstWait == nil || obs.FirstWait.Reason != want {
				t.Fatalf("observation = %+v, %v; want first_wait %s", obs, err, want)
			}
		})
	}
	t.Run("existing Held and followers", func(t *testing.T) {
		in := newCompactionInbox(t, "first", "second")
		in.clock = tmuxfix.NewClock(time.Unix(1900000000, 0))
		setCompaction(t, in)
		held := wantBusySendCustody(t, in.path, in.id, "held held compaction reserved", "held held earlier_message reserved")
		in.clock.Advance(time.Second)
		if _, err := in.s.RecordBusySendWait(context.Background(), store.BusySendWaitRequest{InstanceID: in.id, LaunchID: in.dest.LaunchID,
			Reason: store.BusySendWaitCompaction, At: in.clock.Now()}); err != nil {
			t.Fatal(err)
		}
		again := readBusySendCustody(t, in.path, in.id)
		if held[0].since != in.clock.Now().Add(-time.Second).UnixMilli() || again[0].since != held[0].since || again[1].since != held[1].since {
			t.Fatal("unchanged cause restarted its wait clock")
		}
		in.admit(t, store.BusySendWaitTurn, "third")
		wantBusySendCustody(t, in.path, in.id, "held held compaction reserved", "held held earlier_message reserved", "held held earlier_message reserved")
	})
	t.Run("owner before hold", func(t *testing.T) {
		in := newCompactionInbox(t, "claimed")
		in.clock = tmuxfix.NewClock(time.Unix(1900000000, 0))
		in.claim(t, in.clock.Now(), false)
		setCompaction(t, in)
		in.admit(t, store.BusySendWaitTurn, "Held behind owner")
		wantBusySendCustody(t, in.path, in.id, "claimed held handover_in_progress reserved member", "held held handover_in_progress reserved")
	})
}

// b.syg: an old completion samples A, then waits before BEGIN while B commits.
// Clearing A must neither clear B nor refresh B's waits using stale authority.
func TestBusySendCompactionGenerationCrossing(t *testing.T) {
	in := newCompactionInbox(t, "held")
	in.clock = tmuxfix.NewClock(time.Unix(1900000000, 0))
	setCompaction(t, in)
	a := sampleCompaction(t, in)
	rival, err := store.Open(in.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rival.Close() })
	gate := compactionGate(t, in, "PostCompact")
	entered, release := make(chan struct{}), make(chan struct{})
	var once, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	store.ObserveDecisionBoundaryForTest(t, in.s, in.path, func(_ context.Context, q string) error {
		if q == "BEGIN IMMEDIATE" {
			once.Do(func() { close(entered); <-release })
		}
		return nil
	}, nil)
	type result struct {
		ok  bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, err := in.s.ClearClaudeCompactionHold(context.Background(), in.id, gate, a, in.clock.Now())
		done <- result{ok, err}
	}()
	awaitSignal(t, entered, "old clear before write admission")
	gate.Event = "PreCompact"
	if ok, err := rival.SetClaudeCompactionHold(context.Background(), in.id, gate, in.clock.Now().Add(time.Second)); err != nil || !ok {
		t.Fatalf("set B = %v, %v", ok, err)
	}
	b, err := rival.ReadClaudeCompactionHold(in.id)
	if err != nil || b == nil || b.Generation != a.Generation+1 {
		t.Fatalf("B = %+v, %v; A = %+v", b, err, a)
	}
	before := readBusySendTables(t, in.path)
	unblock()
	select {
	case got := <-done:
		if got.err != nil || got.ok {
			t.Fatalf("stale clear = %v, %v; want false", got.ok, got.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("old clear did not finish")
	}
	hold, err := rival.ReadClaudeCompactionHold(in.id)
	if err != nil || !reflect.DeepEqual(hold, b) || !reflect.DeepEqual(before, readBusySendTables(t, in.path)) {
		t.Fatalf("stale clear changed B or inbox: hold=%+v err=%v", hold, err)
	}
}

// b.syg: a route's earlier eligibility is advisory at both ordinary transaction
// boundaries. A force remains authorized to commit its own intent during a hold.
func TestBusySendCompactionClaimAndIssue(t *testing.T) {
	for _, cut := range []string{"claim", "issue", "force"} {
		t.Run(cut, func(t *testing.T) {
			in := newCompactionInbox(t, "one")
			in.clock = tmuxfix.NewClock(time.Unix(1900000000, 0))
			facts, err := in.s.ReadBusySendRouteFacts(context.Background(), in.id, compactionGate(t, in, "FileChanged"))
			if err != nil || !facts.GateHolds || !facts.Covered || facts.Ended || facts.State != store.StateWaiting {
				t.Fatalf("eligible route = %+v, %v", facts, err)
			}
			var h *store.BusySendHandover
			if cut == "issue" {
				h = in.claim(t, in.clock.Now(), false)
			}
			if cut == "claim" {
				var c store.BusySendClaim
				err := compactBeforeWrite(t, in, func() error {
					var err error
					c, err = in.s.ClaimBusySendHandover(context.Background(), in.claimRequest(in.clock.Now(), false))
					return err
				})
				if err != nil || c.Outcome != store.BusySendClaimIneligible || c.Wait != store.BusySendWaitCompaction || c.Handover != nil {
					t.Fatalf("ordinary claim = %+v, %v; want no hand-over, compaction", c, err)
				}
				wantBusySendCustody(t, in.path, in.id, "held held compaction reserved")
				return
			}
			if cut == "force" {
				setCompaction(t, in)
				h = in.forceClaim(t, in.clock.Now()).Handover
				_, err = in.commit(context.Background(), h, 0, h.Revision)
			} else {
				err = compactBeforeWrite(t, in, func() error {
					_, err := in.commit(context.Background(), h, 0, h.Revision)
					return err
				})
			}
			if cut == "force" {
				if err != nil {
					t.Fatalf("force intent refused by hold: %v", err)
				}
				return
			}
			var guard *store.BusySendGuardError
			if !errors.As(err, &guard) || guard.Wait != store.BusySendWaitCompaction {
				t.Fatalf("ordinary issue = %v; want internal guard waiting compaction", err)
			}
			stored, err := in.s.ReadBusySendHandover(context.Background(), h.HandoverID)
			if err != nil || len(stored.Prompts) != 1 || stored.Prompts[0].Emission != store.BusySendEmissionNone {
				t.Fatalf("blocked issue persisted intent: %+v, %v", stored, err)
			}
			if _, err := in.s.ReleaseBusySendClaims(context.Background(), store.BusySendReleaseRequest{HandoverID: h.HandoverID, Revision: h.Revision, At: in.clock.Now()}); err != nil {
				t.Fatal(err)
			}
			wantBusySendCustody(t, in.path, in.id, "held held compaction reserved")
		})
	}
}

// b.syg: a no-issue writer arriving after PreCompact rederives current waits;
// it cannot overwrite compaction with its stale turn_running decision.
func TestBusySendCompactionStaleWaitWriter(t *testing.T) {
	in := newCompactionInbox(t, "first", "second")
	in.clock = tmuxfix.NewClock(time.Unix(1900000000, 0))
	storefix.SeedRawLifecycleState(t, in.path, in.id, store.StateWorking)
	facts, err := in.s.ReadBusySendRouteFacts(context.Background(), in.id, compactionGate(t, in, "FileChanged"))
	if err != nil || facts.State != store.StateWorking {
		t.Fatalf("eligibility = %+v, %v", facts, err)
	}
	stale := store.BusySendWaitRequest{InstanceID: in.id, LaunchID: facts.Destination.LaunchID, Reason: store.BusySendWaitTurnRunning, At: in.clock.Now().Add(time.Second)}
	var changed bool
	err = compactBeforeWrite(t, in, func() error {
		var err error
		changed, err = in.s.RecordBusySendWait(context.Background(), stale)
		return err
	})
	if err != nil || changed {
		t.Fatalf("stale wait write = %v, %v; want unchanged", changed, err)
	}
	after := wantBusySendCustody(t, in.path, in.id, "held held compaction reserved", "held held earlier_message reserved")
	if after[0].since != in.clock.Now().UnixMilli() {
		t.Fatal("stale eligibility restamped compaction since")
	}
}

// b.syg: all independent custody-return writers derive the first Held wait in
// their own transaction, rather than hardcoding readiness_unknown after a hold.
func TestBusySendCompactionSettlement(t *testing.T) {
	for _, writer := range []string{"force end", "abandoned force", "abandoned force after clear", "claim release", "completion", "not submitted"} {
		t.Run(writer, func(t *testing.T) {
			in := newCompactionInbox(t, "first")
			in.clock = tmuxfix.NewClock(time.Unix(1900000000, 0))
			var h *store.BusySendHandover
			var force store.BusySendForceClaim
			if writer == "force end" || writer == "abandoned force" || writer == "abandoned force after clear" {
				force = in.forceClaim(t, in.clock.Now())
				h = force.Handover
			} else {
				h = in.claim(t, in.clock.Now(), false)
			}
			if writer == "completion" || writer == "not submitted" {
				in.issue(t, h, 0, h.Revision)
			}
			in.admit(t, store.BusySendWaitTurn, "follower")
			setCompaction(t, in)
			if writer == "abandoned force after clear" {
				clearCompaction(t, in)
			}
			switch writer {
			case "force end":
				end, err := in.s.EndBusySendForceCall(context.Background(), force.Ref, in.clock.Now())
				if err != nil || !end.Ended || end.HeldMembers != 1 {
					t.Fatalf("force end = %+v, %v", end, err)
				}
			case "abandoned force", "abandoned force after clear":
				at := time.UnixMilli(force.Force.CallDeadlineMillis).Add(time.Millisecond)
				r, err := in.s.ReleaseAbandonedBusySendForce(context.Background(), in.id, at)
				wantHint := ""
				if writer == "abandoned force after clear" {
					facts, err := in.s.ReadBusySendRouteFacts(context.Background(), in.id, compactionGate(t, in, "FileChanged"))
					if err != nil {
						t.Fatal(err)
					}
					wantHint = facts.WakePath
				}
				if err != nil || !r.Released || r.Returned != 1 || r.WakePath != wantHint {
					t.Fatalf("abandoned force = %+v, %v; want returned claim and hint %q", r, err, wantHint)
				}
				if again, err := in.s.ReleaseAbandonedBusySendForce(context.Background(), in.id, at); err != nil || again.Released || again.Returned != 0 {
					t.Fatalf("repeat release = %+v, %v; want no second notification obligation", again, err)
				}
			case "claim release":
				r, err := in.s.ReleaseBusySendClaims(context.Background(), store.BusySendReleaseRequest{HandoverID: h.HandoverID, Revision: h.Revision, At: in.clock.Now()})
				if err != nil || r.Released != 1 {
					t.Fatalf("release = %+v, %v", r, err)
				}
			case "completion":
				in.complete(t, h, 0, in.revision(t, h), store.BusySendOutputComplete, store.BusySendOrderEmissionComplete, true)
			case "not submitted":
				in.complete(t, h, 0, in.revision(t, h), store.BusySendOutputNotSubmitted, "", false)
			}
			if writer == "completion" {
				wantBusySendCustody(t, in.path, in.id, "closed sent_unconfirmed final handed_over_not_proven", "held held compaction reserved")
			} else if writer == "abandoned force after clear" {
				wantBusySendCustody(t, in.path, in.id, "held held readiness_unknown reserved", "held held earlier_message reserved")
			} else {
				wantBusySendCustody(t, in.path, in.id, "held held compaction reserved", "held held earlier_message reserved")
			}
		})
	}
}

// b.syg: end-recovery hints are suppressed while the hold applies. A matched
// clear itself touches nothing; the next eligible end hint performs one touch.
func TestBusySendCompactionEndHint(t *testing.T) {
	in := newCompactionInbox(t, "held")
	in.clock = tmuxfix.NewClock(time.Unix(1900000000, 0))
	facts, err := in.s.ReadBusySendRouteFacts(context.Background(), in.id, compactionGate(t, in, "Stop"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(facts.WakePath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Unix(1000, 0)
	if err := os.Chtimes(facts.WakePath, old, old); err != nil {
		t.Fatal(err)
	}
	mtime := func() time.Time {
		fi, err := os.Stat(facts.WakePath)
		if err != nil {
			t.Fatal(err)
		}
		return fi.ModTime()
	}
	setCompaction(t, in)
	g := compactionGate(t, in, "Stop")
	g.ClaudeEnd, err = in.s.SampleClaudeEnd(in.id)
	if err != nil {
		t.Fatal(err)
	}
	touches := 0
	store.ObserveClaudeEndEffectForTest(in.s, func(effect string) {
		if effect == "wake_touch_locked" {
			touches++
		}
	})
	if err := in.s.ResignalClaudeEndWake(context.Background(), in.id, g, in.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := mtime(); !got.Equal(old) || touches != 0 {
		t.Fatalf("ordinary hint during hold changed wake mtime to %v", got)
	}
	clearCompaction(t, in)
	if got := mtime(); !got.Equal(old) {
		t.Fatalf("store clear emitted a hint: %v", got)
	}
	if err := in.s.ResignalClaudeEndWake(context.Background(), in.id, g, in.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := mtime(); got.Equal(old) || touches != 1 {
		t.Fatalf("eligible end after clear touches=%d, mtime=%v; want exactly one hint", touches, got)
	}
}
