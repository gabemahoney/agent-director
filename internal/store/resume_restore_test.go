package store_test

// Resume's restore after a failed launch (SR-8.5, SR-5.3, SR-5.6, AC-RES-12):
// the ordinary restore leaves no trace on the row but the move's parent id (NULL once that
// parent is deleted), the advanced version and subagent_tracking written back
// (the move set 1). The restore closes and reopens no subagent entry: what the
// move closed (SR-8.1) stays closed and no claimable launch comes back (SR-8.4).
// Each case drives the real move first. Adoption restores the prior pair
// while keeping the raw archive (session_history_test.go).

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// rsAssertRow fails with each column (and its stored Go type) where got
// differs from want, so a text/number or re-formatted ended_at shows.
func rsAssertRow(t *testing.T, got, want apitest.SpawnColumns) {
	t.Helper()
	gv, wv := reflect.ValueOf(got), reflect.ValueOf(want)
	for i := 0; i < gv.NumField(); i++ {
		if g, w := gv.Field(i).Interface(), wv.Field(i).Interface(); !reflect.DeepEqual(g, w) {
			t.Errorf("%s = %s; want %s", gv.Type().Field(i).Name, rsShow(g), rsShow(w))
		}
	}
}

// rsShow renders a stored value with its Go type; nil is NULL.
func rsShow(v any) string {
	if v == nil {
		return "NULL"
	}
	return fmt.Sprintf("%#v (%T)", v, v)
}

// TestRestoreAfterFailedResumeApplied checks an applied restore leaves the
// pre-move row byte for byte (ended_at text of any layout or NULL, no identity
// or pid included, and the end report the move cleared) except the move's
// parent, no launch start and version + 1; subagent_tracking returns to the
// prior's value, which the move had set by the row's agent (a claude row's 0 to
// 1, a codex row's 1 to 0), as does the earlier Launch's Turn Start counter,
// which the move had reset to 0, and no entry or claimable launch changes from
// what the move left.
func TestRestoreAfterFailedResumeApplied(t *testing.T) {
	cases := []struct {
		name         string
		spec         moveSpec
		deleteParent bool // delete the move's parent before the restore
		priorTracked bool // the prior carries SubagentTracking true over a claude row's seeded 0 (claude rows only)
	}{
		{name: "ended, RFC 3339 ended_at with a fraction"},
		{name: "ended, store-layout ended_at", spec: moveSpec{opts: []apitest.SpawnOption{apitest.WithEndedAt("2026-09-29 01:02:03")}}},
		{name: "missing, NULL ended_at", spec: moveSpec{state: store.StateMissing, opts: []apitest.SpawnOption{apitest.WithNoEndedAt()}}},
		{name: "missing, NULL pid, no token, socket or identity", spec: moveSpec{state: store.StateMissing,
			opts: []apitest.SpawnOption{apitest.WithNoPID(), apitest.WithNoLaunchToken()}}},
		{name: "the move's parent deleted, parent_id NULL", deleteParent: true},
		{name: "prior tracked, flag written back as 1", priorTracked: true},
	}
	for _, agent := range moveAgents {
		for _, tc := range cases {
			if tc.priorTracked && agent != store.AgentClaude {
				continue // a codex row is seeded tracked already, so its base case writes 1 back
			}
			t.Run(agent+", "+tc.name, func(t *testing.T) {
				tc.spec.agent = agent
				testRestoreAfterFailedResumeApplied(t, tc.spec, tc.deleteParent, tc.priorTracked)
			})
		}
	}
}

// testRestoreAfterFailedResumeApplied runs one case of TestRestoreAfterFailedResumeApplied.
func testRestoreAfterFailedResumeApplied(t *testing.T, spec moveSpec, deleteParent, priorTracked bool) {
	t.Helper()
	f := newV5Store(t)
	r := seedMoveRow(t, f, spec)
	mix := f.seedCloseMix(r.id)
	parent := f.seed(store.StateWaiting, "")
	res, v, err := f.move(r, parent)
	if err != nil || res != store.CondApplied {
		t.Fatalf("MoveToPending = %v, %d, %v; want CondApplied", res, v, err)
	}
	movedFlag := launchTracking(r.before.Agent.(string))
	if got := f.rawColumns(r.id).SubagentTracking; r.before.SubagentTracking != 1-movedFlag || got != movedFlag {
		t.Fatalf("subagent_tracking %v -> %v after the move; want %d -> %d, or the restore check is vacuous", r.before.SubagentTracking, got, 1-movedFlag, movedFlag)
	}
	moved := f.subagentRowsOf(r.id)
	if reflect.DeepEqual(moved, mix.rows) || !reflect.DeepEqual(moved, cmClosed(mix.rows, moveLaunchMillis)) {
		t.Fatalf("the move left the entries and launches %+v from %+v; want the close mix closed at the launch start, or the restore check is vacuous", moved, mix.rows)
	}
	if after := f.rawColumns(r.id); r.before.EndReportedAt != moveEndReported || after.EndReportedAt != nil ||
		r.before.TurnStarts != moveTurnStarts || after.TurnStarts != int64(0) {
		t.Fatalf("end_reported_at, turn_starts %v, %v -> %v, %v after the move; want %d, %d -> NULL, 0, or the restore check is vacuous",
			r.before.EndReportedAt, r.before.TurnStarts, after.EndReportedAt, after.TurnStarts, moveEndReported, moveTurnStarts)
	}
	want := r.before
	want.ParentID, want.LaunchStartedAt, want.RowVersion = parent, nil, v+1
	if priorTracked {
		want.SubagentTracking = int64(1)
	}
	if deleteParent {
		if err := storefix.DeleteWithExit(t, f.s, parent); err != nil {
			t.Fatalf("DeleteSpawn(parent): %v", err)
		}
		want.ParentID = nil
	}
	prior := resumePrior(r.examined)
	prior.SubagentTracking = prior.SubagentTracking || priorTracked
	if res, err := f.s.RestoreAfterFailedResume(r.id, v, prior); err != nil || res != store.CondApplied {
		t.Fatalf("RestoreAfterFailedResume = %v, %v; want CondApplied", res, err)
	}
	rsAssertRow(t, f.rawColumns(r.id), want)
	if got := f.historyAllLives(r.id); !reflect.DeepEqual(got, r.history) {
		t.Errorf("history %+v -> %+v; want unchanged", r.history, got)
	}
	if got := f.subagentRowsOf(r.id); !reflect.DeepEqual(got, moved) {
		t.Errorf("subagent rows %+v -> %+v; want unchanged by the restore", moved, got)
	}
	f.assertBystanderKept(mix)
}

// The restore reads no post-move values. Only adoption needs a prior pair.
func (c resumeClaim) prior() store.ResumePrior {
	prior := resumePrior(c.target)
	if c.source != nil {
		prior.Session = &store.ResumeSession{SessionID: c.target.SessionID, JSONLPath: c.target.JSONLPath}
	}
	return prior
}

// H8/H9. Start with an actual adopted candidate, then isolate the state
// guard from the version guard and race an old restore against a new launch.
func TestResumeFromRestoreGuards(t *testing.T) {
	for _, change := range []string{store.StateEnded, store.StateMissing, store.StateWaiting, store.StateWorking,
		store.StateAskUser, store.StateCheckPermission, "deleted", "version only", "second launch", "new life",
		"invalid prior", "close candidate", "commit"} {
		t.Run(change, func(t *testing.T) {
			f := newV5Store(t)
			r := seedMoveRow(t, f, moveSpec{agent: store.AgentClaude, opts: []apitest.SpawnOption{apitest.WithNotes("keep")}})
			c := f.examineResume(r.id, f.seed(store.StateEnded, "adopted"))
			c.launch.Coverage = store.BusySendNotCovered
			prior := c.prior()
			v := c.apply(t, f.s)
			if row := f.rawColumns(r.id); row.SessionID != "adopted" || row.JSONLPath != resolvedTranscript ||
				row.RowVersion != v || row.State != store.StatePending || f.resumeLaunch(r.id, c.token).Phase != "candidate" {
				t.Fatalf("move did not stage adoption: %+v", row)
			}

			want := store.CondChanged
			var fault error
			switch change {
			case "deleted":
				if err := storefix.DeleteWithExit(t, f.s, r.id); err != nil {
					t.Fatal(err)
				}
				want = store.CondAbsent
			case "version only":
				same := f.rawColumns(r.id)
				if err := f.s.SetParentID(r.id, ""); err != nil {
					t.Fatal(err)
				}
				same.RowVersion = v + 1
				rsAssertRow(t, f.rawColumns(r.id), same)
			case "second launch", "new life":
				markMissing(t, f, r.id)
				if change == "new life" {
					fresh := reuseFresh("", false)
					fresh.Agent = store.AgentCodex
					rrDoReset(t, f, r.id, fresh)
				} else {
					// Re-adopt the original session. A stale restore must still
					// leave this new path, candidate and archive intact.
					history := f.historyAllLives(r.id)
					next := f.examineResume(r.id, f.seed(store.StateEnded, r.examined.SessionID))
					next.token = goodToken
					next.apply(t, f.s)
					archived, kept := splitHistory(f.historyAllLives(r.id), "adopted")
					if len(archived) != 1 || archived[0].JSONLPath.String != resolvedTranscript ||
						!reflect.DeepEqual(kept, history) || f.rawColumns(r.id).SessionID != r.before.SessionID {
						t.Fatalf("re-adoption archive = %+v, kept %+v; want prior history %+v", archived, kept, history)
					}
				}
				if now := rvExamine(t, f, r.id); now.State != store.StatePending || now.RowVersion <= v ||
					now.Identity.Token == c.token || (change == "new life" && now.LifeNumber == r.examined.LifeNumber) {
					t.Fatalf("replacement did not start: %+v", now.Snapshot)
				}
			case "invalid prior":
				prior.State, want = store.StateWaiting, 0
			case "close candidate":
				fault, want = f.failResumeSQL("UPDATE busy_send_launches SET phase"), 0
			case "commit":
				fault, want = f.failResumeSQL("COMMIT"), 0
			default:
				storefix.SeedRawLifecycleState(t, f.path, r.id, change)
			}
			before := store.NotesSnapshotForTest(t, f.path)
			got, err := f.s.RestoreAfterFailedResume(r.id, v, prior)
			if got != want || (err != nil) != (want == 0) || (fault != nil && !errors.Is(err, fault)) {
				t.Errorf("restore = %v, %v; want %v, error %t", got, err, want, want == 0)
			}
			f.assertResumeUnchanged(before)
		})
	}
}
