package api_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.x9o cb: fresh SQLite stores and independent clocks prevent the first
// alias from performing the second alias's recovery on its behalf.
// b.915: every live state is selected; already ended/missing rows are absent.
func TestSweepAliases(t *testing.T) {
	t.Parallel()
	const workingSocket = apitest.TestSocket + "-working"
	var want api.SweepResult
	for _, entry := range []string{"Sweep", "FindMissing", "Client.Sweep", "Client.FindMissing"} {
		t.Run(entry, func(t *testing.T) {
			e := newKillEnv(t)
			for _, row := range []struct {
				id, state string
				pid       int
			}{
				{"a-live", store.StateWaiting, 9201}, {"b-gone", store.StateMissing, 9202},
				{"c-ended", store.StateEnded, 9203}, {"d-pending", store.StatePending, 9204},
				{"e-working", store.StateWorking, 9205}, {"f-ask", store.StateAskUser, 9206},
				{"g-permission", store.StateCheckPermission, 9207},
			} {
				socket := apitest.TestSocket
				if row.state == store.StateWorking {
					socket = workingSocket
				}
				_, err := apitest.SeedSpawn(e.dbPath, row.id, row.state, "/tmp", "off", "", false,
					apitest.WithNoPane(), apitest.WithTmuxSocket(socket), apitest.WithPID(row.pid), apitest.WithProcStarttime(fmStart),
					apitest.WithLaunchStartedAt(e.clock.Now().UnixMilli()))
				if err != nil {
					t.Fatal(err)
				}
			}
			e.pc.Set(9201, procfix.Alive(fmStart))
			e.pc.Set(9202, procfix.Gone())
			for _, pid := range []int{9205, 9206, 9207} {
				e.pc.Set(pid, procfix.Alive(fmStart))
			}
			var got api.SweepResult
			var err error
			switch entry {
			case "Sweep", "FindMissing":
				got, err = runFindMissing(t, e.st, e.pc, fmSweep{canonical: entry == "Sweep", tmux: e.rec, clock: e.clock})
			default:
				c, _ := e.client(t)
				if entry == "Client.Sweep" {
					got, err = c.Sweep(context.Background())
				} else {
					got, err = c.FindMissing(context.Background())
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			assertLists(t, got, nil, nil)
			apitest.AssertConfirmationsShape(t, jsonOf(t, got))
			if len(got.Checks) != 5 {
				t.Fatalf("checks = %+v; want only rows live at selection", got.Checks)
			}
			for i, state := range []string{store.StateWaiting, store.StatePending, store.StateWorking, store.StateAskUser, store.StateCheckPermission} {
				check := got.Checks[i]
				if check.State != state || check.Completion != "complete" || check.Reason != nil {
					t.Errorf("check %d = %+v; want %s, complete/null", i, check, state)
				}
			}
			var ids []string
			for _, check := range got.Checks {
				ids = append(ids, check.InstanceID)
			}
			if !slices.Equal(ids, []string{"a-live", "d-pending", "e-working", "f-ask", "g-permission"}) {
				t.Errorf("checks IDs = %v; want sorted live-at-selection IDs", ids)
			}
			if got.Checks[1].InstanceID != "d-pending" || got.Checks[1].Confirmations.ProcessLiveness.ConfirmedAt != nil || got.Checks[1].Confirmations.ProcessLiveness.Status != "pending" {
				t.Error("complete pending check must not invent successful process evidence")
			}
			if entry == "Sweep" {
				want = got
			} else if !reflect.DeepEqual(got, want) {
				t.Errorf("%s = %s; Sweep = %s", entry, jsonOf(t, got), jsonOf(t, want))
			}
			if calls := e.pc.StartTimeCalls(); !slices.Equal(calls, []int{9201, 9205, 9206, 9207}) {
				t.Errorf("process calls %v; want one per eligible selected row", calls)
			}
			// Only e-working's idle-screen display adapter attempts a pane lookup.
			// Its distinct socket keeps other rows' unexpected lookups visible.
			e.assertPaneCalls(t, tmux.CallLookup, tmux.CallLookup, tmux.CallLookup)
			if calls, want := e.rec.SocketCalls(), []tmuxfix.SocketCall{{Call: tmux.CallLookup, Socket: workingSocket}, {Call: tmux.CallLookup, Socket: apitest.TestSocket}, {Call: tmux.CallLookup, Socket: reportSocket()}}; !reflect.DeepEqual(calls, want) {
				t.Errorf("socket calls = %+v; want e-working display lookup, then the recorded/default report lookups %+v", calls, want)
			}
		})
	}
}

// b.915: empty and finished-only stores both retain the non-null envelope.
func TestSweepNoLiveRows(t *testing.T) {
	t.Parallel()
	for _, canonical := range []bool{false, true} {
		for _, states := range [][]string{nil, {store.StateEnded, store.StateMissing}} {
			e := newKillEnv(t)
			for _, state := range states {
				e.seedRow(t, killRowSpec{State: state})
			}
			got := mustSweep(t, e.st, e.pc, fmSweep{canonical: canonical, tmux: e.rec, clock: e.clock})
			if raw := jsonOf(t, got); raw != `{"checks":[],"count":0,"ids":[],"unverified":0,"unverified_ids":[],"unowned_sessions":[]}` {
				t.Errorf("canonical=%v states=%v: %s", canonical, states, raw)
			}
			if calls := e.pc.StartTimeCalls(); len(calls) != 0 {
				t.Errorf("finished rows were probed: %v", calls)
			}
			var sockets []string
			if len(states) > 0 {
				sockets = append(sockets, apitest.TestSocket)
			}
			assertReportLookupsOnly(t, e.rec, sockets...) // b.9ps: finished rows contribute sockets only.
		}
	}
}

// b.915: membership uses the selected raw lifecycle state, while the returned
// state keeps its existing settled presentation, including a terminal value.
func TestSweepMembershipUsesRawState(t *testing.T) {
	t.Parallel()
	for _, canonical := range []bool{false, true} {
		e := newKillEnv(t)
		live := e.seedRow(t, killRowSpec{State: store.StateWorking, Opts: []apitest.SpawnOption{
			apitest.WithSettle(store.StateEnded, e.clock.Now().UnixMilli()),
		}})
		e.seedRow(t, killRowSpec{State: store.StateEnded, Opts: []apitest.SpawnOption{
			apitest.WithSettle(store.StateWorking, e.clock.Now().UnixMilli()),
		}})
		c := settleClientFor(t, e.dbPath, settleMax, e.rec, e.clock.Now)
		api.SetProcCheckerForTest(c, e.pc)
		var got api.SweepResult
		var err error
		if canonical {
			got, err = c.Sweep(context.Background())
		} else {
			got, err = c.FindMissing(context.Background())
		}
		if err != nil {
			t.Fatal(err)
		}
		assertLists(t, got, nil, nil)
		if len(got.Checks) != 1 || got.Checks[0].InstanceID != live.ID || got.Checks[0].State != store.StateEnded {
			t.Errorf("raw-live selection with settled state = %+v", got.Checks)
		}
	}
}

// An incomplete row must keep its place even if cancellation prevents every
// attempt. Time passing is not evidence and cannot refresh these records.
func TestSweepCancellationRetainsSelectedEvidence(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	a := e.seedRow(t, killRowSpec{State: store.StateWorking, Opts: []apitest.SpawnOption{apitest.WithIdleScreenTimeout(60)}})
	e.seedRow(t, killRowSpec{State: store.StateEnded}) // b.915: absent even when cancellation prevents all work.
	if hook := apitest.ApplyAgentHook(t, e.dbPath, a.ID, "PreToolUse", ""); !hook.Applied {
		t.Fatalf("PreToolUse = %+v", hook)
	}
	e.rec.SetCapture(a.Socket, a.Spawn.Identity.PaneID, "unchanged pane")
	// The hook owns lifecycle evidence; two real checks establish the process
	// record and an applicable idle-screen pane record on the injected clock.
	fgcSetClock(e.clock, time.Now())
	mustSweep(t, e.st, e.pc, fmSweep{canonical: true, clock: e.clock, tmux: e.rec})
	e.clock.Advance(time.Minute)
	before := mustSweep(t, e.st, e.pc, fmSweep{canonical: true, clock: e.clock, tmux: e.rec})
	wantIDs := []string{a.ID}
	var ids []string
	for _, row := range before.Checks {
		ids = append(ids, row.InstanceID)
		if row.Completion != "complete" || row.Reason != nil {
			t.Fatalf("fixture check incomplete: %s", jsonOf(t, row))
		}
		if row.InstanceID == a.ID {
			if row.State != store.StateWorking || row.DisplayedState != api.StateIdleScreen || row.ProcessLiveness != "alive" {
				t.Fatalf("fixture lacks applicable values: %s", jsonOf(t, row))
			}
			for source, record := range map[string]api.Confirmation{
				"agent_event": row.Confirmations.State, "process": row.Confirmations.ProcessLiveness, "pane": row.Confirmations.DisplayedState,
			} {
				if record.Status != "confirmed" || record.ConfirmedAt == nil || record.CheckedAt == nil || record.Source == nil || *record.Source != source || record.Reason != nil {
					t.Fatalf("fixture lacks populated %s evidence: %s", source, conf(record))
				}
			}
		}
	}
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("fixture IDs = %v; want %v", ids, wantIDs)
	}
	probes, envReads := e.pc.StartTimeCalls(), e.pc.EnvReads()
	e.rec.Reset()
	e.clock.Advance(time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := interleavedStore{Store: fmStore(e.st), between: cancel}
	got, err := runFindMissing(t, s, e.pc, fmSweep{canonical: true, ctx: ctx, clock: e.clock, tmux: e.rec})
	if err != nil {
		t.Fatal(err)
	}
	assertLists(t, got, nil, nil)
	if len(got.Checks) != len(before.Checks) {
		t.Fatalf("checks = %+v; want all rows live at selection", got.Checks)
	}
	for i, row := range got.Checks {
		want := before.Checks[i]
		reason := "deadline"
		want.Completion, want.Reason = "incomplete", &reason
		if !reflect.DeepEqual(row, want) {
			t.Errorf("cancelled row = %s; want unchanged values and evidence %s", jsonOf(t, row), jsonOf(t, want))
		}
	}
	if !slices.Equal(e.pc.StartTimeCalls(), probes) || e.pc.EnvReads() != envReads {
		t.Error("cancelled rows were probed")
	}
	e.assertNoTmuxCall(t)
}

// The permission read is a real per-agent adapter boundary. A failed read
// leaves later eligible adapters unattempted; other rows still make progress.
type sweepPermissionFailure struct {
	*store.Store
	id  string
	err error
}

func (s sweepPermissionFailure) PermissionRequestsForSpawnWithin(id string, wait time.Duration) ([]store.PermissionRow, error) {
	if id == s.id {
		return nil, s.err
	}
	return s.Store.PermissionRequestsForSpawnWithin(id, wait)
}

func TestSweepIncompleteReasonsAndIndependentProgress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"busy", store.ErrStoreBusy}, {"unreadable", errors.New("disk read")},
		{"stale_observation", inputdelivery.ErrStale}, {"commit_unconfirmed", inputdelivery.ErrUnconfirmed},
		{"no_evidence", store.ErrSpawnNotFound}, {"deadline", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			a := e.seedRow(t, killRowSpec{State: store.StateWorking})
			b := e.seedRow(t, killRowSpec{State: store.StateWaiting})
			s := sweepPermissionFailure{Store: fmStore(e.st), id: a.ID, err: tc.err}
			got, err := runFindMissing(t, s, e.pc, fmSweep{canonical: true, clock: e.clock, tmux: e.rec})
			if err != nil {
				t.Fatal(err)
			}
			assertLists(t, got, nil, nil)
			if len(got.Checks) != 2 {
				t.Fatalf("checks = %+v", got.Checks)
			}
			for _, row := range got.Checks {
				if row.InstanceID == a.ID {
					if row.Completion != "incomplete" || row.Reason == nil || *row.Reason != tc.name {
						t.Errorf("failed row = %+v; want incomplete/%s", row, tc.name)
					}
					if row.Confirmations.DisplayedState.CheckedAt != nil {
						t.Error("unattempted display gained a timestamp")
					}
				} else if row.InstanceID != b.ID || row.Completion != "complete" || row.Reason != nil {
					t.Errorf("independent row = %+v; want complete/null", row)
				}
				if row.Confirmations.ProcessLiveness.Status != "confirmed" {
					t.Errorf("process attempt lost: %+v", row)
				}
			}
		})
	}
}

func TestSweepFailedAttemptCanBeComplete(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	a := e.seedRow(t, killRowSpec{State: store.StateWaiting})
	b := e.seedRow(t, killRowSpec{State: store.StateWaiting})
	s := &busyProcessRecordStore{Store: fmStore(e.st), busy: a.ID}
	checkedAt := e.clock.Now() // b.9ps: report scans happen after the process samples.
	got, err := runFindMissing(t, s, e.pc, fmSweep{canonical: true, tmux: e.rec, clock: e.clock})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, row := range got.Checks {
		ids = append(ids, row.InstanceID)
	}
	wantIDs := []string{a.ID, b.ID}
	slices.Sort(wantIDs)
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("selected IDs = %v; want %v once each", ids, wantIDs)
	}
	for _, row := range got.Checks {
		if row.Completion != "complete" || row.Reason != nil {
			t.Errorf("attempted row = %+v; want complete", row)
		}
		want := confirmed(checkedAt, "process")
		if row.InstanceID == a.ID {
			want = "not_confirmed|-|-|" + confAt(checkedAt) + "|busy"
		}
		if conf(row.Confirmations.ProcessLiveness) != want {
			t.Errorf("%s: process = %s; want %s", row.InstanceID, conf(row.Confirmations.ProcessLiveness), want)
		}
	}
	if storedProcess(t, e.st, a.ID) != "" || storedProcess(t, e.st, b.ID) == "" {
		t.Error("failed/independent records were not kept separate")
	}
}

func TestSweepFixedSnapshot(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	removed := e.seedRow(t, killRowSpec{State: store.StateWorking, Agent: agentGone})
	changed := e.seedRow(t, killRowSpec{State: store.StateWorking, Agent: agentGone})
	endedDuring := e.seedRow(t, killRowSpec{State: store.StateWorking})
	e.seedRow(t, killRowSpec{State: store.StateEnded})
	var added killRow
	s := interleavedStore{Store: fmStore(e.st), between: func() {
		// b.915: a row finished by another writer after selection stays represented.
		if hook := apitest.ApplyAgentHook(t, e.dbPath, endedDuring.ID, "SessionEnd", ""); !hook.Applied {
			t.Fatalf("SessionEnd = %+v", hook)
		}
		cursorReadSQL(t, e.dbPath, "DELETE FROM spawns WHERE instance_id=?", removed.ID)
		cursorReadSQL(t, e.dbPath, "UPDATE spawns SET launch_token=?, row_version=row_version+1 WHERE instance_id=?", tmuxfix.OtherToken, changed.ID)
		added = e.seedRow(t, killRowSpec{State: store.StateWorking, Agent: agentGone})
	}}
	got, err := runFindMissing(t, s, e.pc, fmSweep{canonical: true, clock: e.clock, tmux: e.rec})
	if err != nil {
		t.Fatal(err)
	}
	assertLists(t, got, nil, nil)
	var ids []string
	for _, row := range got.Checks {
		ids = append(ids, row.InstanceID)
		if row.InstanceID == removed.ID && (row.Completion != "incomplete" || row.Reason == nil || *row.Reason != "no_evidence") {
			t.Errorf("removed row = %+v", row)
		}
		if row.InstanceID == changed.ID && (row.State != store.StateWorking || row.Confirmations.ProcessLiveness.ConfirmedAt != nil) {
			t.Errorf("old evidence qualified new owner: %+v", row)
		}
	}
	want := []string{removed.ID, changed.ID, endedDuring.ID}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Errorf("selected IDs %v; want %v once each", ids, want)
	}
	if slices.Contains(e.pc.StartTimeCalls(), added.AgentPID) {
		t.Error("row added after selection was probed")
	}
	if e.columns(t, added.ID).State != store.StateWorking {
		t.Error("row added after selection was recovered")
	}
}

// Real BEGIN contention and a COMMIT whose reply is lost must not increment
// legacy counters. Reopen SQLite before any confirming public read.
func TestSweepSQLiteUncertainMarkDoesNotCount(t *testing.T) {
	t.Parallel()
	for _, cut := range []string{"busy", "commit_unconfirmed"} {
		t.Run(cut, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedRow(t, killRowSpec{State: store.StateWorking, Agent: agentGone})
			c, _ := e.client(t)
			var lost atomic.Bool
			release := func() {}
			if cut == "busy" {
				release = apitest.HoldWriteLock(t, e.dbPath, time.Minute)
			} else {
				stop, err := api.ObserveClientSQLiteForTest(c, func(d driver.Driver) driver.Driver {
					return sqliteobserve.Wrap(d, sqliteobserve.Hooks{AfterCommit: func(context.Context) error {
						lost.Store(true)
						return errors.New("lost real COMMIT acknowledgement")
					}})
				})
				if err != nil {
					t.Fatal(err)
				}
				release = func() {
					if err := stop(context.Background()); err != nil {
						t.Error(err)
					}
				}
			}
			got, err := c.Sweep(context.Background())
			release()
			if err != nil {
				t.Fatal(err)
			}
			assertLists(t, got, nil, nil)
			if len(got.Checks) != 1 {
				t.Fatalf("checks = %+v", got.Checks)
			}
			check := got.Checks[0]
			if check.Completion != "incomplete" || check.Reason == nil || *check.Reason != cut {
				t.Errorf("uncertain mark = %+v; want incomplete/%s", check, cut)
			}
			reopened, err := store.Open(e.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			raw, err := reopened.GetSpawn(r.ID)
			if err != nil {
				t.Fatal(err)
			}
			if cut == "busy" {
				if raw.State != store.StateWorking || raw.ProcessEvidence != "" || check.Confirmations.ProcessLiveness.ConfirmedAt != nil {
					t.Errorf("busy mark invented durable success: %+v %+v", raw, check)
				}
			} else {
				value, _ := raw.ProcessConfirmation()
				if !lost.Load() || raw.State != store.StateMissing || value != store.ProcessExited {
					t.Errorf("lost COMMIT reply did not exercise a durable mark: %s %s lost=%v", raw.State, value, lost.Load())
				}
			}
		})
	}
}

func TestSweepNarrowStoreAndFatalSelection(t *testing.T) {
	t.Parallel()
	for _, canonical := range []bool{false, true} {
		pc := procfix.New()
		pc.Set(9301, procfix.Alive(fmStart))
		s := &fakeFindMissingStore{rows: []store.LiveSpawnIdentity{liveRow("legacy", withSessionStart(9301, fmStart))}}
		got, err := runFindMissing(t, s, pc, fmSweep{canonical: canonical})
		if err != nil || len(got.Checks) != 1 {
			t.Fatalf("narrow store: %+v %v", got, err)
		}
		check := got.Checks[0]
		if check.Completion != "incomplete" || check.Reason == nil || *check.Reason != "unsupported" {
			t.Errorf("narrow coverage = %+v; want explicit unsupported", check)
		}
		failed, err := runFindMissing(t, &fakeFindMissingStore{listErr: errSentinel}, pc, fmSweep{canonical: canonical})
		if !errors.Is(err, errSentinel) || jsonOf(t, failed) != `{"checks":[],"count":0,"ids":[],"unverified":0,"unverified_ids":[],"unowned_sessions":[]}` {
			t.Errorf("fatal selection = %+v %v", failed, err)
		}
	}
}

// T1 scopes both the mark and permission closeout, without changing the
// released source on sweep or find-missing. A new Client is used per case.
func TestSweepAndReadPauseTickSources(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{"sweep", "find-missing", "get", "status", "list", "pause"} {
		t.Run(surface, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			spec := codexSpec(store.StateWorking, agentGone, true)
			spec.RelayOn = true
			r := e.seedRow(t, spec)
			tokens := pcxSeedRequests(t, e, r.ID, 1)
			c, _ := e.client(t)
			mark := trailMark(t)
			var err error
			switch surface {
			case "sweep", "find-missing":
				var got api.SweepResult
				if surface == "sweep" {
					got, err = c.Sweep(context.Background())
				} else {
					got, err = c.FindMissing(context.Background())
				}
				if err == nil {
					assertLists(t, got, nil, nil)
					if len(got.Checks) != 1 || got.Checks[0].State != store.StateEnded || got.Checks[0].ProcessLiveness != "exited" || got.Checks[0].Completion != "complete" || got.Checks[0].Reason != nil {
						t.Fatalf("Codex ended must not count missing: %+v", got)
					}
				}
			case "get":
				_, err = c.Get(r.ID)
			case "status":
				_, err = c.Status(r.ID)
			case "list":
				_, err = c.List(api.ListParams{})
			case "pause":
				_, err = c.Pause(context.Background(), pauseParams(r))
			}
			if err != nil {
				t.Fatal(err)
			}
			source := "ad_recovery"
			if surface == "sweep" || surface == "find-missing" {
				source = "ad_find_missing"
			}
			assertMoveRecords(t, mark, r.ID, moveWant{source: source, prior: store.StateWorking, now: store.StateEnded, denyReason: store.DecisionReasonEnded, reason: "proc_absent", tokens: tokens})
			e.assertNothingSent(t)
		})
	}
}

func TestSweepEvidenceRetainsFirstConfirmation(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedRow(t, killRowSpec{State: store.StateWorking})
	c, _ := e.client(t)
	first, err := c.Sweep(context.Background())
	if err != nil || len(first.Checks) != 1 {
		t.Fatalf("first sweep = %+v %v", first, err)
	}
	record := first.Checks[0].Confirmations.ProcessLiveness
	if record.Status != "confirmed" || record.ConfirmedAt == nil {
		t.Fatalf("fixture lacks first confirmation: %+v", record)
	}
	e.clock.Advance(time.Minute)
	secondAt := e.clock.Now()
	second, err := c.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	next := second.Checks[0].Confirmations.ProcessLiveness
	if next.Status != "confirmed" || next.ConfirmedAt == nil || *next.ConfirmedAt != *record.ConfirmedAt || next.CheckedAt == nil || *next.CheckedAt != confAt(secondAt) {
		t.Errorf("same value redated first confirmation: %+v -> %+v", record, next)
	}
	e.clock.Advance(time.Minute)
	e.pc.Set(r.AgentPID, procfix.Unreadable())
	failedAt := e.clock.Now()
	failed, err := c.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	row := failed.Checks[0]
	want := "not_confirmed|" + *record.ConfirmedAt + "|process|" + confAt(failedAt) + "|unreadable"
	if row.ProcessLiveness != "alive" || conf(row.Confirmations.ProcessLiveness) != want {
		t.Errorf("failed latest attempt = %+v; want retained alive and %s", row, want)
	}
	if !reflect.DeepEqual(row.Confirmations.State, first.Checks[0].Confirmations.State) {
		t.Error("process checks refreshed unrelated lifecycle confirmation")
	}
}

// Hide optional writers using an interface view of the existing real store.
// This preserves fixed reads and unrelated adapters without forwarding copies.
type sweepOptionalStore interface {
	api.FindMissingStore
	api.InputProofStore
	RecoveryRows([]string, store.SettleRead) ([]store.Spawn, error)
	PermissionRequestsForSpawn(string) ([]store.PermissionRow, error)
	PermissionRequestsForSpawnWithin(string, time.Duration) ([]store.PermissionRow, error)
	ObserveNeedsIntelligence(store.Spawn, []store.PermissionSample, time.Time, store.SettleRead) (store.DisplayDetail, map[string]string, error)
	ProvisionalTranscriptsFor(string) ([]store.ProvisionalTranscript, error)
	HealProvisionalTranscript(store.ProvisionalTranscript, string) (bool, error)
}
type sweepWithProcess struct {
	sweepOptionalStore
	backing *store.Store
}

func (s sweepWithProcess) RecordProcessEvidence(row store.Spawn, record string) (store.CondResult, error) {
	return s.backing.RecordProcessEvidence(row, record)
}

type sweepWithLegacyRepair struct {
	sweepWithProcess
	calls *int
}

func (s sweepWithLegacyRepair) RepairCheckPermissionIfSameLife(string, store.RowSnapshot) (string, store.CondResult, error) {
	*s.calls++
	return "", store.CondChanged, nil
}

type sweepWithSampleRepair struct {
	sweepWithProcess
	calls *int
}

func (s sweepWithSampleRepair) RepairCheckPermissionSample(store.Spawn, []store.PermissionRow) (string, store.CondResult, error) {
	*s.calls++
	return "", store.CondChanged, nil
}

// sweepCursorNarrowStore is a Go provider that reads Cursor bindings but has no
// provisional-transcript capability.
type sweepCursorNarrowStore interface {
	api.FindMissingStore
	api.InputProofStore
	RecoveryRows([]string, store.SettleRead) ([]store.Spawn, error)
	PermissionRequestsForSpawn(string) ([]store.PermissionRow, error)
	PermissionRequestsForSpawnWithin(string, time.Duration) ([]store.PermissionRow, error)
	ObserveNeedsIntelligence(store.Spawn, []store.PermissionSample, time.Time, store.SettleRead) (store.DisplayDetail, map[string]string, error)
	ReadCursorRuntimeWithin(string, time.Duration) (store.CursorRuntime, error)
}

// b.x9o df review F1: a protected pending Cursor row with an unknown gateway is
// decided by its protection, so its one gateway sample lends the sweep no
// reason: a narrow provider reports incomplete/unsupported (its missing
// transcript capability), never commit_unconfirmed; production is complete.
func TestSweepProtectedCursorUnknownGatewayReason(t *testing.T) {
	t.Parallel()
	for _, protection := range []string{"grace", "owner"} {
		for _, provider := range []string{"narrow", "production"} {
			t.Run(protection+"/"+provider, func(t *testing.T) {
				e, _, b, _ := cursorReadLaunch(t)
				cursorReadSQL(t, e.dbPath, "UPDATE spawns SET state='pending',settled_state='pending' WHERE instance_id=?", b.InstanceID)
				if protection == "grace" {
					cursorReadSQL(t, e.dbPath, "UPDATE spawns SET launch_started_at=? WHERE instance_id=?", e.clock.Now().UnixMilli(), b.InstanceID)
				} else {
					owner := e.newPID()
					e.pc.Set(owner, procfix.Alive(apitest.LinuxProcStarttime))
					cursorReadSQL(t, e.dbPath, "UPDATE spawns SET launch_owner_pid=?,launch_owner_starttime=?,launch_owner_pidns=? WHERE instance_id=?",
						owner, apitest.LinuxProcStarttime, selfPIDNamespace(t), b.InstanceID)
				}
				e.pc.Set(b.GatewayPID, procfix.Unreadable())
				var source api.FindMissingStore = e.st
				if provider == "narrow" {
					var narrow sweepCursorNarrowStore = fmStore(e.st)
					source = struct{ sweepCursorNarrowStore }{narrow}
				}
				before := e.columns(t, b.InstanceID)
				mark, probed := trailMark(t), len(e.pc.StartTimeCalls())
				got, err := runFindMissing(t, source, e.pc, fmSweep{canonical: true, clock: e.clock, tmux: e.rec})
				if err != nil {
					t.Fatal(err)
				}
				assertLists(t, got, nil, nil)
				if len(got.Checks) != 1 || got.Checks[0].State != store.StatePending {
					t.Fatalf("checks=%s", jsonOf(t, got.Checks))
				}
				row := got.Checks[0]
				reason := ""
				if row.Reason != nil {
					reason = *row.Reason
				}
				wantCompletion, wantReason := "incomplete", "unsupported"
				if provider == "production" {
					wantCompletion, wantReason = "complete", ""
				}
				if row.Completion != wantCompletion || reason != wantReason {
					t.Errorf("completion=%s/%q; want %s/%q", row.Completion, reason, wantCompletion, wantReason)
				}
				if r := row.Confirmations.State; r.Reason != nil && (*r.Reason == store.ReasonOperationPending || *r.Reason == "commit_unconfirmed") {
					t.Errorf("protected row carries a state attempt: %s", conf(r))
				}
				e.assertRowUnchanged(t, b.InstanceID, before)
				if _, err := e.st.ReadCursorRuntime(b.InstanceID); err != nil {
					t.Errorf("binding: %v", err)
				}
				if records := ticksSince(t, mark, b.InstanceID); len(records) != 0 {
					t.Errorf("protected row ticked: %+v", records)
				}
				samples := 0
				for _, pid := range e.pc.StartTimeCalls()[probed:] {
					if pid == b.GatewayPID {
						samples++
					}
				}
				if samples != 1 {
					t.Errorf("gateway samples=%d; want 1", samples)
				}
				assertReportLookupsOnly(t, e.rec) // b.9ps: no row fallback, only the default session scan.
			})
		}
	}
}

// b.x9o cb review B3: unavailable writers are different from attempted no-ops.
func TestSweepOptionalWriterCoverage(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"missing process", "missing repair", "legacy unchanged", "sample unchanged", "request still open"} {
		t.Run(mode, func(t *testing.T) {
			e := newKillEnv(t)
			state := store.StateCheckPermission
			if mode == "missing process" {
				state = store.StateWaiting
			}
			r := e.seedRow(t, killRowSpec{State: state, RelayOn: true})
			backing := fmStore(e.st)
			var narrow sweepOptionalStore = backing
			process := sweepWithProcess{sweepOptionalStore: narrow, backing: backing}
			var source api.FindMissingStore = process
			calls := 0
			switch mode {
			case "missing process":
				source = struct{ sweepOptionalStore }{narrow}
			case "legacy unchanged":
				source = sweepWithLegacyRepair{process, &calls}
			case "sample unchanged":
				source = sweepWithSampleRepair{process, &calls}
			case "request still open":
				if _, err := apitest.SeedPermissionRequest(e.dbPath, r.ID, "Bash", apitest.PermissionTimes(e.clock.Now(), time.Time{}, e.clock.Now().Add(time.Hour), time.Time{}, time.Time{}, "")); err != nil {
					t.Fatal(err)
				}
			}
			mark := trailMark(t)
			got, err := runFindMissing(t, source, e.pc, fmSweep{canonical: true, clock: e.clock, tmux: e.rec})
			if err != nil {
				t.Fatal(err)
			}
			assertLists(t, got, nil, nil)
			apitest.AssertConfirmationsShape(t, jsonOf(t, got))
			if len(got.Checks) != 1 {
				t.Fatalf("checks=%+v", got.Checks)
			}
			row := got.Checks[0]
			if mode == "missing process" || mode == "missing repair" {
				if row.Completion != "incomplete" || row.Reason == nil || *row.Reason != "unsupported" {
					t.Errorf("missing capability=%+v", row)
				}
			} else if row.Completion != "complete" || row.Reason != nil {
				t.Errorf("attempted/inapplicable=%s", jsonOf(t, row))
			}
			wantCalls := 0
			if mode == "legacy unchanged" || mode == "sample unchanged" {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Errorf("repair calls=%d; want %d", calls, wantCalls)
			}
			if mode == "missing process" && (row.Confirmations.ProcessLiveness.Status != "not_confirmed" || row.Confirmations.ProcessLiveness.Reason == nil || *row.Confirmations.ProcessLiveness.Reason != "unsupported" || row.Confirmations.ProcessLiveness.ConfirmedAt != nil) {
				t.Errorf("unsupported process writer=%+v", row)
			}
			if probes := e.pc.StartTimeCalls(); !slices.Equal(probes, []int{r.AgentPID}) {
				t.Errorf("probes=%v; want one agent probe", probes)
			}
			if raw, err := e.st.GetSpawn(r.ID); err != nil || raw.State != state {
				t.Fatalf("optional writer changed state: %+v %v", raw, err)
			}
			if records := ticksSince(t, mark, r.ID); len(records) != 0 {
				t.Errorf("unavailable/no-op repair ticked: %+v", records)
			}
			assertReportLookupsOnly(t, e.rec, r.Socket) // b.9ps: keep no-input/no-mutation coverage.
		})
	}
}
