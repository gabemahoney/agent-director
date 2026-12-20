package store_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/google/uuid"
	"modernc.org/sqlite"
)

// TestSetNotesRollbackAndPrune (b.oxn SR-4.2) fails cleanup after replacement:
// both the old text and obsolete record survive until a successful retry.
func TestSetNotesRollbackAndPrune(t *testing.T) {
	f := newV5Store(t)
	r := seedReuseRow(t, f, reuseSpec{opts: []apitest.SpawnOption{
		apitest.WithAgent(store.AgentClaude), apitest.WithNotes("published Notes"),
	}})
	fresh := reuseFresh("", false)
	fresh.Notes = "obsolete Notes"
	reset := rrDoReset(t, f, r.id, fresh)
	if res, err := f.rrRestore(reset, reset.version); err != nil || res != store.CondApplied {
		t.Fatalf("prepare obsolete Notes = %v, %v; want CondApplied", res, err)
	}
	if rows := store.NotesSnapshotForTest(t, f.path)["rows notes"].([]string); len(rows) != 2 {
		t.Fatalf("published and obsolete Notes records = %d; want 2", len(rows))
	}
	remove := storefix.InjectWriteFailure(t, f.path, storefix.WriteFailNotesDelete, r.id)
	before := store.NotesSnapshotForTest(t, f.path)
	const replacement = "replacement Notes\n雪"
	err := f.s.SetNotes(r.id, replacement)
	var cause *sqlite.Error
	if err == nil || !errors.As(err, &cause) || !strings.Contains(cause.Error(), "injected write failure: Notes delete") {
		t.Fatalf("SetNotes = %v; want the canonical Notes cleanup failure", err)
	}
	if strings.Contains(err.Error(), replacement) {
		t.Fatal("SetNotes error exposed Notes")
	}
	if !reflect.DeepEqual(before, store.NotesSnapshotForTest(t, f.path)) {
		t.Fatal("failed SetNotes committed replacement, cleanup or core changes")
	}
	remove()
	before = store.NotesSnapshotForTest(t, f.path)
	if err := f.s.SetNotes(r.id, replacement); err != nil {
		t.Fatalf("retry after removing fault: %v", err)
	}
	if text, err := f.s.ReadNotes(r.id, 0); err != nil || text != replacement {
		t.Fatalf("retry Notes = %q, %v; want replacement", text, err)
	}
	after := store.NotesSnapshotForTest(t, f.path)
	if rows := after["rows notes"].([]string); len(rows) != 1 {
		t.Fatalf("retry retained %d Notes records; want only the current record", len(rows))
	}
	delete(before, "rows notes")
	delete(after, "rows notes")
	if !reflect.DeepEqual(before, after) {
		t.Fatal("successful retry changed core facts, row_version or schema")
	}
}

// TestNotesLifecycleRollback (b.oxn SR-2.4/SR-3) fails at the canonical Notes
// writer, after core writes. Pruning failure is after the copy INSERT too.
func TestNotesLifecycleRollback(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind storefix.WriteFailureKind
	}{
		{"fresh", storefix.WriteFailNotesInsert},
		{"reuse", storefix.WriteFailNotesInsert},
		{"switch insert", storefix.WriteFailNotesInsert},
		{"switch prune", storefix.WriteFailNotesDelete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newV5Store(t)
			other := reuseFresh("", false)
			other.InstanceID, other.Notes = uuid.NewString(), "other Row"
			if err := f.s.InsertPending(other); err != nil {
				t.Fatal(err)
			}
			id := uuid.NewString()
			fresh := reuseFresh("", false)
			fresh.InstanceID, fresh.Notes = id, "private rollback Notes\n雪"
			var call func() (store.CondResult, error)
			if tc.name == "fresh" {
				call = func() (store.CondResult, error) { return store.CondApplied, f.s.InsertPending(fresh) }
			} else {
				r := seedReuseRow(t, f, reuseSpec{opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentClaude)}})
				id = r.id
				seed := rrDoReset(t, f, id, fresh)
				if res, err := f.s.RecordLaunchIdentity(id, seed.version, fresh.Identity.Token, store.LaunchIdentity{}); err != nil || res != store.CondApplied {
					t.Fatalf("seed publication = %v, %v", res, err)
				}
				store.NotesFinishForTest(t, f.s, id)
				if strings.HasPrefix(tc.name, "switch") {
					candidate := reuseFresh("", false)
					candidate.Notes, candidate.Identity.Token = "uncertain candidate Notes", "1122334455667788"
					rrDoReset(t, f, id, candidate)
					if err := f.s.MarkBusySendLaunchUncertain(id, candidate.Identity.Token); err != nil {
						t.Fatal(err)
					}
					store.NotesFinishForTest(t, f.s, id)
				}
				// Ensure the move/reset has permission and subagent work to undo.
				seedRequest(t, f, id)
				f.seedCloseMix(id)
				row, err := f.s.GetSpawn(id)
				if err != nil {
					t.Fatal(err)
				}
				if tc.name == "reuse" {
					prior := f.readForReuse(t, id)
					fresh.Identity.Token = "2233445566778899"
					fresh = storefix.WithExit(t, f.s, id, fresh)
					call = func() (store.CondResult, error) {
						res, _, _, err := f.s.ResetForReuse(id, prior.Snapshot, prior.Agent, fresh)
						return res, err
					}
				} else {
					exit := storefix.ExitEvidence(t, f.s, id)
					call = func() (store.CondResult, error) {
						res, _, err := f.s.MoveToPendingWithLaunch(id, row.Snapshot, 3000, "2233445566778899", "", "", store.LaunchOwner{}, store.BusySendResumeLaunch{Coverage: store.BusySendNotCovered}, exit)
						return res, err
					}
				}
			}
			remove := storefix.InjectWriteFailure(t, f.path, tc.kind, id)
			before := store.NotesSnapshotForTest(t, f.path)
			if _, err := call(); err == nil || strings.Contains(err.Error(), "private rollback Notes") || strings.Contains(err.Error(), "uncertain candidate Notes") {
				t.Fatalf("Notes failure did not fail safely: %v", err)
			}
			if !reflect.DeepEqual(before, store.NotesSnapshotForTest(t, f.path)) {
				t.Fatal("Notes failure committed lifecycle, staging, Notes or cleanup")
			}
			// The same kind is scoped to this Row, not the whole table.
			bystander := reuseFresh("", false)
			bystander.InstanceID, bystander.Notes = uuid.NewString(), "unrelated after fault"
			if err := f.s.InsertPending(bystander); err != nil {
				t.Fatal(err)
			}
			if err := storefix.DeleteWithExit(t, f.s, bystander.InstanceID); err != nil {
				t.Fatalf("Notes fault affected another Row's deletion: %v", err)
			}
			remove()
			if res, err := call(); err != nil || res != store.CondApplied {
				t.Fatalf("retry after removing fault = %v, %v; want CondApplied", res, err)
			}
			if text, err := f.s.ReadNotes(id, 0); err != nil || text != fresh.Notes {
				t.Fatalf("retry Notes = %q, %v", text, err)
			}
		})
	}
}

// TestNotesResumeDoesNotWrite (b.oxn SR-2.3) catches even a same-text rewrite
// on implicit or explicit equal coverage: the canonical INSERT fault stays on.
func TestNotesResumeDoesNotWrite(t *testing.T) {
	for _, coverage := range []store.BusySendCoverage{"", store.BusySendCovered, store.BusySendNotCovered} {
		t.Run(string(coverage), func(t *testing.T) {
			s, path := storefix.OpenTempStore(t)
			fresh := reuseFresh("", false)
			fresh.InstanceID, fresh.Notes, fresh.LaunchCoverage = uuid.NewString(), "resume keeps Notes", coverage
			if err := s.InsertPending(fresh); err != nil {
				t.Fatal(err)
			}
			old := store.NotesFinishForTest(t, s, fresh.InstanceID)
			storefix.InjectWriteFailure(t, path, storefix.WriteFailNotesInsert, fresh.InstanceID)
			before := store.NotesSnapshotForTest(t, path)["rows notes"]
			res, v, err := s.MoveToPendingWithLaunch(fresh.InstanceID, old.Snapshot, 3000, "1122334455667788", "", "", store.LaunchOwner{}, store.BusySendResumeLaunch{Coverage: coverage}, storefix.ExitEvidence(t, s, fresh.InstanceID))
			if err != nil || res != store.CondApplied {
				t.Fatalf("same-delivery resume wrote Notes: %v, %v", res, err)
			}
			if res, err := s.RestoreAfterFailedResume(fresh.InstanceID, v, store.ResumePrior{State: old.State, Identity: old.Identity, TurnStarts: old.TurnStarts}); err != nil || res != store.CondApplied {
				t.Fatalf("restore = %v, %v", res, err)
			}
			if !reflect.DeepEqual(before, store.NotesSnapshotForTest(t, path)["rows notes"]) {
				t.Fatal("resume/restore changed Notes records")
			}
			// b.svg: execution time is incidental; keep zero-wait admission.
			if got, err := s.WithImmediateWorkBudgetForTest(30*time.Second).ReadNotes(fresh.InstanceID, 0); got != fresh.Notes || err != nil {
				t.Fatalf("resume/restore Notes = %q, %v", got, err)
			}
		})
	}
}

// TestNotesReadDuringWALWrite (b.oxn SR-5.2) completes before releasing a real
// write lock; readers need neither that lock nor an empty substitute value.
func TestNotesReadDuringWALWrite(t *testing.T) {
	s, path := storefix.OpenTempStore(t)
	fresh := reuseFresh("", false)
	fresh.InstanceID, fresh.Notes = uuid.NewString(), "committed WAL Notes"
	if err := s.InsertPending(fresh); err != nil {
		t.Fatal(err)
	}
	release := apitest.HoldWriteLock(t, path, time.Minute)
	defer release()
	done := make(chan struct{})
	var got string
	var err error
	// b.svg: execution time is incidental; keep zero-wait admission.
	go func() {
		got, err = s.WithImmediateWorkBudgetForTest(30*time.Second).ReadNotes(fresh.InstanceID, 0)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		release()
		<-done
		t.Fatal("Notes read waited for the WAL writer")
	}
	if err != nil || got != fresh.Notes {
		t.Fatalf("WAL Notes = %q, %v", got, err)
	}
}
