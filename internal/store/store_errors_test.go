package store_test

// Failed store writes (SR-5.8, SR-20.3): on a closed store, or through
// writefailfix's trigger for the write's kind (storefix.InjectWriteFailure),
// each write returns an error and no outcome and leaves the row as it was.
// Reuse's failures are in reuse_refused_test.go and reuse_restore_test.go.

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"modernc.org/sqlite"
)

// b.n81: neither strict nor creating opens may use a relative HOME, even
// when a valid store is planted there; no DB, directories or initlock change.
func TestN81StoreRefusesRelativeHome(t *testing.T) {
	for _, create := range []bool{false, true} {
		for _, bait := range []bool{false, true} {
			t.Run(fmt.Sprintf("create=%t/bait=%t", create, bait), func(t *testing.T) {
				cwd := cwdfix.Temp(t)
				t.Setenv("HOME", "rel")
				if bait {
					apitest.SeedStore(t, filepath.Join(cwd, "rel", "db", "state.db"))
				}
				snapshot := func() map[string]string {
					out := map[string]string{}
					err := filepath.WalkDir(cwd, func(path string, d fs.DirEntry, err error) error {
						if err != nil {
							return err
						}
						info, err := d.Info()
						if err != nil {
							return err
						}
						out[path] = info.Mode().String()
						if !d.IsDir() {
							b, err := os.ReadFile(path)
							if err != nil {
								return err
							}
							out[path] += fmt.Sprintf(" %x", sha256.Sum256(b))
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					return out
				}
				before := snapshot()
				open := store.Open
				if create {
					open = store.OpenOrInit
				}
				s, err := open("~/db/state.db")
				if s != nil {
					_ = s.Close()
					t.Error("open returned a store for relative HOME")
				}
				if err == nil {
					t.Error("open succeeded; want HOME refusal")
				}
				if after := snapshot(); !reflect.DeepEqual(after, before) {
					t.Errorf("open changed cwd: %v -> %v", before, after)
				}
			})
		}
	}
}

// TestWritesFailClosed checks each write's store-failure path: an error, a
// zero result (no CondResult, prior state, snapshot or version) and the row
// unchanged.
func TestWritesFailClosed(t *testing.T) {
	type result = []any
	cases := []struct {
		name  string
		state string
		kind  storefix.WriteFailureKind // 0: the store is closed instead
		write func(s *store.Store, id string, sp store.Spawn) (result, error)
	}{
		{"SpawnState on a closed store", store.StateWaiting, 0, func(s *store.Store, id string, _ store.Spawn) (result, error) {
			state, found, err := s.SpawnState(id)
			return result{state, found}, err
		}},
		{"AdoptIdentityIfUnchanged on a closed store", store.StateWaiting, 0, func(s *store.Store, id string, sp store.Spawn) (result, error) {
			res, err := s.AdoptIdentityIfUnchanged(id, sp.Snapshot, createdIdentity())
			return result{res}, err
		}},
		{"RecordLaunchIdentity on a closed store", store.StatePending, 0, func(s *store.Store, id string, sp store.Spawn) (result, error) {
			res, err := s.RecordLaunchIdentity(id, sp.RowVersion, goodToken, createdIdentity())
			return result{res}, err
		}},
		{"MoveToPending on a closed store", store.StateEnded, 0, func(s *store.Store, id string, sp store.Spawn) (result, error) {
			res, v, err := s.MoveToPendingWithExit(id, sp.Snapshot, launchStart, goodToken, "/tmp/ad-fail-sock", "", store.LaunchOwner{}, store.BusySendDefaultsChoice{}, storefix.ExitEvidence(t, s, id))
			return result{res, v}, err
		}},
		{"RestoreAfterFailedResume on a closed store", store.StatePending, 0, func(s *store.Store, id string, sp store.Spawn) (result, error) {
			res, err := s.RestoreAfterFailedResume(id, sp.RowVersion, store.ResumePrior{State: store.StateEnded})
			return result{res}, err
		}},
		{"NoteUnreportedIfSameLife on a closed store", store.StatePending, 0, func(s *store.Store, id string, sp store.Spawn) (result, error) {
			res, err := s.NoteUnreportedIfSameLife(id, sp.Snapshot)
			return result{res}, err
		}},
		{"ReleaseLaunchOwner on a closed store", store.StatePending, 0, func(s *store.Store, id string, _ store.Spawn) (result, error) {
			res, err := s.ReleaseLaunchOwner(id, goodToken)
			return result{res}, err
		}},
		{"MarkMissingIfSameLife", store.StatePending, storefix.WriteFailReuseRestore, func(s *store.Store, id string, sp store.Spawn) (result, error) {
			prior, res, err := s.MarkMissingIfSameLife(id, sp.Snapshot)
			return result{prior, res}, err
		}},
		{"AdoptIdentityIfSameLife", store.StatePending, storefix.WriteFailLaunchIdentity, func(s *store.Store, id string, sp store.Spawn) (result, error) {
			res, now, err := s.AdoptIdentityIfSameLife(id, sp.Snapshot, createdIdentity())
			return result{res, now}, err
		}},
		{"EndHeldLaunch", store.StatePending, storefix.WriteFailReuseRestore, func(s *store.Store, id string, sp store.Spawn) (result, error) {
			res, err := s.EndHeldLaunch(id, launchStart, time.Now())
			return result{res}, err
		}},
		{"the agent's SessionEnd hook", store.StatePending, storefix.WriteFailReuseRestore, func(s *store.Store, id string, _ store.Spawn) (result, error) {
			pid, start, err := storefix.AgentHookParent(s, id)
			if err != nil {
				return nil, err
			}
			applied, err := storefix.FireHook(s, id, "SessionEnd", "", pid, start)
			return result{applied}, err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newV5Store(t)
			// b.svg: preserve the original budget for this fail-closed table.
			f.s = f.s.WithImmediateWorkBudgetForTest(0)
			opts := []apitest.SpawnOption{apitest.WithLaunchIdentity(fullIdentity()), apitest.WithLaunchStartedAt(launchStart),
				apitest.WithRowVersion(0)}
			if tc.name == "MarkEndedIfSameLife" {
				opts = append(opts, codexEnded...) // the move applies only to a Codex row holding an end report
			}
			id := f.seed(tc.state, "", opts...)
			sp := rvExamine(t, f, id)
			if tc.kind == 0 {
				if err := f.owner.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}
			} else {
				storefix.InjectWriteFailure(t, f.path, tc.kind, id)
			}
			before := f.rawColumns(id)
			got, err := tc.write(f.s, id, sp)
			if err == nil {
				t.Fatalf("%s succeeded (%v); want a store error", tc.name, got)
			}
			for i, v := range got {
				if !reflect.ValueOf(v).IsZero() {
					t.Errorf("result %d = %#v with the error; want the zero value", i, v)
				}
			}
			if after := f.rawColumns(id); !reflect.DeepEqual(after, before) {
				t.Errorf("row changed:\n before %+v\n after  %+v", before, after)
			}
		})
	}
}

// TestMarkCloseFailureMarksNothing pins b.146 rule 12: when the close of the
// row's open permission requests fails inside the transaction of find-missing's
// mark (to missing) or of its move of a Codex row holding an end report (to
// ended), the write returns the error with no outcome, the row keeps its state
// and version, every request stays as it was and nothing is emitted.
func TestMarkCloseFailureMarksNothing(t *testing.T) {
	cases := []struct {
		name  string
		opts  []apitest.SpawnOption
		write func(s *store.Store, snap store.RowSnapshot, id string) (string, store.CondResult, error)
	}{
		{"MarkMissingIfSameLife", nil, func(s *store.Store, snap store.RowSnapshot, id string) (string, store.CondResult, error) {
			return s.MarkMissingIfSameLife(id, snap)
		}},
		{"MarkEndedIfSameLife", codexEnded, func(s *store.Store, snap store.RowSnapshot, id string) (string, store.CondResult, error) {
			return s.MarkEndedIfSameLife(id, snap)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newV5Store(t)
			id := f.seed(store.StateCheckPermission, "", append([]apitest.SpawnOption{apitest.WithLaunchIdentity(fullIdentity())}, tc.opts...)...)
			decided := seedRequest(t, f, id)
			seedRequest(t, f, id)
			seedRequest(t, f, id)
			ok, err := f.s.DecidePermissionRequest(id, decided, "allow", "", store.WriterProcessDecide)
			wantBool(t, "DecidePermissionRequest", ok, err, true)
			storefix.InjectWriteFailure(t, f.path, storefix.WriteFailPermissionDecision, id)
			sp, before, requests := rvExamine(t, f, id), f.rawColumns(id), f.reuseRequests(t, id)
			mark := store.TrailMark(t)

			prior, res, err := tc.write(f.s, sp.Snapshot, id)

			if want := "injected write failure: " + storefix.WriteFailPermissionDecision.String(); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s err = %v; want it to contain %q", tc.name, err, want)
			}
			if prior != "" || res != 0 {
				t.Errorf("%s = %q, %v with the error; want \"\", 0", tc.name, prior, res)
			}
			if after := f.rawColumns(id); !reflect.DeepEqual(after, before) {
				t.Errorf("row changed:\n before %+v\n after  %+v", before, after)
			}
			if after := f.reuseRequests(t, id); !reflect.DeepEqual(after, requests) {
				t.Errorf("requests changed:\n before %+v\n after  %+v", requests, after)
			}
			for _, ev := range []string{"ad.row_mutation.committed", "ad.find_missing.tick"} {
				if lines := store.TrailEventsSince(t, mark, ev, id); len(lines) != 0 {
					t.Errorf("%s lines = %v; want none", ev, lines)
				}
			}
		})
	}
}

// TestClosingWritesFailWhole checks a write that closes the row's subagent
// entries and claimable launches fails whole when that close fails (SR-8.1):
// the ended write (a SessionEnd hook), the find-missing mark, its move of a
// Codex row holding an end report to ended and resume's move
// return an error with a zero result, and the row, its open permission request,
// its entries and launches (and another row's) stay as they were, the write's
// own change rolled back with them, and no state transition or committed row
// mutation reaches the trail.
func TestClosingWritesFailWhole(t *testing.T) {
	type result = []any
	cases := []struct {
		name  string
		state string
		opts  []apitest.SpawnOption
		write func(t *testing.T, f *v5Store, id string, sp store.Spawn) (result, error)
	}{
		{"ended write", store.StateWaiting, nil, func(t *testing.T, f *v5Store, id string, _ store.Spawn) (result, error) {
			pid, start, err := storefix.AgentHookParent(f.s, id)
			if err != nil {
				t.Fatalf("AgentHookParent: %v", err)
			}
			applied, err := storefix.FireHook(f.s, id, "SessionEnd", "", pid, start)
			return result{applied}, err
		}},
		{"find-missing mark", store.StateWaiting, nil, func(t *testing.T, f *v5Store, id string, sp store.Spawn) (result, error) {
			prior, res, err := f.s.MarkMissingIfSameLife(id, sp.Snapshot)
			return result{prior, res}, err
		}},
		{"find-missing move to ended", store.StateWaiting, codexEnded, func(t *testing.T, f *v5Store, id string, sp store.Spawn) (result, error) {
			prior, res, err := f.s.MarkEndedIfSameLife(id, sp.Snapshot)
			return result{prior, res}, err
		}},
		{"resume's move to pending", store.StateEnded, nil, func(t *testing.T, f *v5Store, id string, sp store.Spawn) (result, error) {
			res, v, err := f.s.MoveToPendingWithExit(id, sp.Snapshot, moveLaunchMillis, moveToken, moveSocket, "", store.LaunchOwner{}, store.BusySendDefaultsChoice{}, storefix.ExitEvidence(t, f.s, id))
			return result{res, v}, err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newV5Store(t)
			id := f.seed(tc.state, "", append([]apitest.SpawnOption{apitest.WithLaunchIdentity(fullIdentity()), apitest.WithLaunchStartedAt(launchStart)}, tc.opts...)...)
			seedRequest(t, f, id)
			mix := f.seedCloseMix(id)
			storefix.InjectWriteFailure(t, f.path, storefix.WriteFailSubagentRecord, id)
			sp, before, requests := rvExamine(t, f, id), f.rawColumns(id), f.reuseRequests(t, id)

			mark := store.TrailMark(t)

			got, err := tc.write(t, f, id, sp)

			if want := "injected write failure: " + storefix.WriteFailSubagentRecord.String(); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s err = %v; want it to contain %q", tc.name, err, want)
			}
			for i, v := range got {
				if !reflect.ValueOf(v).IsZero() {
					t.Errorf("result %d = %#v with the error; want the zero value", i, v)
				}
			}
			if after := f.rawColumns(id); !reflect.DeepEqual(after, before) {
				t.Errorf("row changed:\n before %+v\n after  %+v", before, after)
			}
			if after := f.reuseRequests(t, id); len(requests) == 0 || !reflect.DeepEqual(after, requests) {
				t.Errorf("requests %+v -> %+v; want the seeded open request unchanged", requests, after)
			}
			f.assertMixUnchanged(mix)
			for _, ev := range []string{"ad.spawn.state_transition", "ad.row_mutation.committed"} {
				if lines := store.TrailEventsSince(t, mark, ev, id); len(lines) != 0 {
					t.Errorf("%s lines = %v; want none", ev, lines)
				}
			}
		})
	}
}

// failResumeSQL injects a real driver error before a selected statement.
// Arm after the Target update to distinguish Source reads from Target reads.
// Future scoped resume SQL fault tests must reuse it.
func (f *v5Store) failResumeSQL(statement string) error {
	f.t.Helper()
	fault := errors.New("injected resume failure at " + statement)
	armed := false
	observeBusySendSQL(f.t, f.s, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
		q = strings.Join(strings.Fields(q), " ")
		if armed && strings.Contains(q, statement) {
			return fault
		}
		if strings.HasPrefix(q, "UPDATE spawns SET ") {
			armed = true
		}
		return nil
	}})
	return fault
}

// H1. Each error must survive the move's wrapping and undo even the work
// already done by the time Notes, the closeouts or COMMIT fails.
func TestResumeFromMoveRollback(t *testing.T) {
	for _, tc := range []struct {
		name, statement string
		kind            storefix.WriteFailureKind
	}{
		{name: "Source snapshot", statement: "SELECT EXISTS(SELECT 1 FROM spawns WHERE instance_id = ? AND COALESCE(row_version"},
		{name: "Source exit scope", statement: "FROM busy_send_launch_processes"},
		{name: "archive", kind: storefix.WriteFailReuseArchive},
		{name: "archive before holder", kind: storefix.WriteFailReuseArchive},
		{name: "pair", statement: "UPDATE spawns SET session_id"},
		{name: "holder", statement: "WHERE session_id = ? AND instance_id != ?"},
		{name: "stage", statement: "INSERT INTO busy_send_launches"},
		{name: "Notes copy", kind: storefix.WriteFailNotesInsert},
		{name: "permission", kind: storefix.WriteFailPermissionDecision},
		{name: "subagent", kind: storefix.WriteFailSubagentRecord},
		{name: "commit", statement: "COMMIT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newV5Store(t)
			r := seedMoveRow(t, f, moveSpec{agent: store.AgentClaude, opts: []apitest.SpawnOption{apitest.WithNotes("target")}})
			seedRequest(t, f, r.id)
			claim := f.examineResume(r.id, f.seed(store.StateEnded, "adopted"))
			claim.launch.Coverage = store.BusySendNotCovered // switching copies Notes to a new conversation
			if tc.name == "archive before holder" {
				f.seed(store.StatePending, "adopted")
			}
			var fault error
			if tc.kind != 0 {
				storefix.InjectWriteFailure(t, f.path, tc.kind, r.id)
			} else {
				fault = f.failResumeSQL(tc.statement)
			}
			before := store.NotesSnapshotForTest(t, f.path)
			res, v, err := claim.move(f.s)
			var occupied *store.SessionInUseError
			if res != 0 || v != 0 || err == nil || errors.As(err, &occupied) ||
				errors.Is(err, store.ErrResumeFromChanged) || errors.Is(err, store.ErrBusySendExitNotEstablished) {
				t.Errorf("move = %v, %d, %v; want storage error only", res, v, err)
			}
			if fault != nil {
				if !errors.Is(err, fault) {
					t.Errorf("got %v; want %v", err, fault)
				}
			} else {
				var cause *sqlite.Error
				if !errors.As(err, &cause) || !strings.Contains(cause.Error(), "injected write failure: "+tc.kind.String()) {
					t.Errorf("missing %s injection in %v", tc.kind, err)
				}
			}
			f.assertResumeUnchanged(before)
		})
	}
}

// Compare with the pre-adoption schema, including lazy Notes. A claim needs
// no reservation table, field, index or trigger, even after the first move.
func TestResumeFromSchema(t *testing.T) {
	f := newV5Store(t)
	c := f.examineResume(f.seed(store.StateEnded, "old", apitest.WithNotes("target")), f.seed(store.StateEnded, "adopted"))
	before := store.NotesSnapshotForTest(t, f.path)
	c.apply(t, f.s)
	// This ordinary covered staging may also archive one outgoing key.
	// No other domain (including store_meta) may acquire a reservation.
	for name, now := range store.NotesSnapshotForTest(t, f.path) {
		switch name {
		case "rows spawns", "rows session_history", "rows sqlite_sequence", "rows busy_send_launches",
			"rows busy_send_launch_modes", "rows busy_send_launch_escapes", "rows busy_send_launch_processes":
			continue
		}
		if !reflect.DeepEqual(now, before[name]) {
			t.Errorf("unexpected change to %s during adoption", name)
		}
	}
	var ddl string
	if err := openBusySendRaw(t, f.path).QueryRow(`SELECT group_concat(sql, char(10)) FROM (
		SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL AND name NOT GLOB 'sqlite_*' ORDER BY type, name)`).Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(strings.Fields(ddl), " "))))
	const want = "c31e461c364eab3e7f569df84cffaed318349703adc59b9a83cdc4f5c1553469"
	if got != want {
		t.Errorf("schema digest = %s, want %s (review DDL before updating the pin)", got, want)
	}
}
