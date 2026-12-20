package store

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/testsupport/sqlitelockfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
)

const notesText = "private Notes sentinel: 雪\nsecond line\r\n\tend "

// NotesSnapshotForTest reuses dbDump for the external Notes fault consumers,
// including all lifecycle, history, permission, subagent and Notes facts.
// Future external Notes fault tests must reuse this snapshot.
func NotesSnapshotForTest(t *testing.T, path string) map[string]any { return dbDump(t, path) }

// NotesFinishForTest shares busyLaunchFinish's synthetic terminal evidence
// with cross-package fault consumers; it makes no real process-exit claim.
// Future cross-package Notes fault tests must reuse this terminal fixture.
func NotesFinishForTest(t *testing.T, s *Store, id string) Spawn { return busyLaunchFinish(t, s, id) }

// wantNotes checks exact stored text; future store Notes read tests must reuse it.
func wantNotes(t *testing.T, s *Store, id, want string) {
	t.Helper()
	// b.svg: execution time is incidental; keep zero-wait admission.
	got, err := s.WithImmediateWorkBudgetForTest(30*time.Second).ReadNotes(id, 0)
	if err != nil || got != want {
		t.Fatalf("ReadNotes = %q, %v; want %q", got, err, want)
	}
}

// notesWrite reuses the real write transaction for the private shared writer;
// it is test setup, not a second public Notes operation.
// Future store Notes tests needing private-writer setup must reuse it.
func notesWrite(t *testing.T, s *Store, id, text string) {
	t.Helper()
	if err := notesWriteErr(s, id, text); err != nil {
		t.Fatal(err)
	}
}

// notesWriteErr runs the private writer in a real transaction; future store
// Notes tests observing write errors must reuse it.
func notesWriteErr(s *Store, id, text string) error {
	return s.inWriteTx(DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
		return s.writeNotes(ctx, conn, id, text)
	})
}

// notesRecords snapshots one row's conversation/text records; future store
// Notes record-preservation checks must reuse it.
func notesRecords(t *testing.T, s *Store, id string) []string {
	t.Helper()
	return queryStrings(t, s.db, `SELECT conversation_id || ':' || text FROM notes WHERE instance_id = '`+id+`' ORDER BY conversation_id`)
}

// notesCoreSnapshot keeps all durable facts except the optional Notes table.
// Future Notes tests must reuse this for core-state comparisons.
func notesCoreSnapshot(t *testing.T, path string) map[string]any {
	t.Helper()
	dump := dbDump(t, path)
	for key := range dump {
		if key == "table notes" || key == "rows notes" || key == "fk notes" || strings.Contains(key, "sqlite_autoindex_notes_") {
			delete(dump, key)
		}
	}
	return dump
}

// TestSetNotesStorageContract (b.oxn SR-1.3/SR-4.2) exercises the standalone
// entry point's absent-table refusals, first write, replacement and clear.
func TestSetNotesStorageContract(t *testing.T) {
	s, path := openTempStore(t)
	id := busyLaunchInsert(t, s, AgentClaude)
	before := dbDump(t, path)
	digest, _ := busySendCoreDigest(t, s.db)
	version := userVersion(t, s.db)
	for _, tc := range []struct {
		name, id, text string
		want           error
	}{
		{"unknown replace", "absent", notesText, ErrSpawnNotFound},
		{"unknown clear", "absent", "", ErrSpawnNotFound},
		{"known clear", id, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.SetNotes(tc.id, tc.text); !errors.Is(err, tc.want) {
				t.Fatalf("SetNotes = %v; want %v", err, tc.want)
			}
			if !reflect.DeepEqual(before, dbDump(t, path)) {
				t.Fatal("refused or empty write created a row, Notes table or record")
			}
		})
	}
	for _, text := range []string{notesText, "replacement\n🙂", ""} {
		if err := s.SetNotes(id, text); err != nil {
			t.Fatal(err)
		}
		wantNotes(t, s, id, text)
		want := 1
		if text == "" {
			want = 0
		}
		busyLaunchWantCount(t, s, want, `SELECT count(*) FROM notes WHERE instance_id=?`, id)
		gotDigest, _ := busySendCoreDigest(t, s.db)
		if !reflect.DeepEqual(before, notesCoreSnapshot(t, path)) || gotDigest != digest || userVersion(t, s.db) != version {
			t.Fatal("SetNotes changed core schema, data, identity or row_version")
		}
	}
}

// TestSetNotesBindingFailures (b.oxn SR-2.1/SR-4.2) reuses two representative
// damaged bindings from TestNotesReadBindingFailures, before and after DDL.
func TestSetNotesBindingFailures(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		candidate   bool
	}{
		{"missing binding without table", `UPDATE spawns SET busy_conversation_id=NULL`, false},
		{"invalid candidate with table", `UPDATE busy_conversations SET store_id='0000000000000000' WHERE publication='candidate'`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, path := openTempStore(t)
			id := busyLaunchInsert(t, s, AgentClaude)
			if tc.candidate {
				busyLaunchFinish(t, s, id)
				busyLaunchStageWith(t, s, id, "reuse", AgentClaude, "1122334455667788", func(sp *Spawn) { sp.Notes = notesText })
			}
			// Deliberately corrupt an existing production-created binding.
			mustExec(t, s.db, tc.query)
			before := dbDump(t, path)
			for _, text := range []string{"replacement", ""} {
				if err := s.SetNotes(id, text); err == nil || errors.Is(err, ErrSpawnNotFound) {
					t.Fatalf("SetNotes = %v; want binding error", err)
				}
				if !reflect.DeepEqual(before, dbDump(t, path)) {
					t.Fatal("invalid binding write changed core, Notes or schema")
				}
			}
		})
	}
}

// TestSetNotesPreservesPublished (b.oxn SR-2.2/SR-4.2) changes only the
// candidate's Notes; its published record must still be available to restore.
func TestSetNotesPreservesPublished(t *testing.T) {
	s, path := openTempStore(t)
	id := busyLaunchInsertWith(t, s, AgentClaude, func(sp *Spawn) { sp.Notes = notesText })
	old := busyLaunchFinish(t, s, id)
	prior, _, err := s.ReadForReuse(id)
	if err != nil {
		t.Fatal(err)
	}
	v := busyLaunchStageWith(t, s, id, "reuse", AgentClaude, "1122334455667788", func(sp *Spawn) { sp.Notes = "candidate" })
	before := notesCoreSnapshot(t, path)
	for _, text := range []string{"changed candidate", ""} {
		if err := s.SetNotes(id, text); err != nil {
			t.Fatal(err)
		}
		wantNotes(t, s, id, text)
		busyLaunchWantCount(t, s, 1, `SELECT count(*) FROM notes WHERE instance_id=? AND conversation_id=? AND text=?`, id, old.BusyConversationID, notesText)
		if !reflect.DeepEqual(before, notesCoreSnapshot(t, path)) {
			t.Fatal("candidate Notes write changed core facts or row_version")
		}
	}
	if res, err := s.RestoreAfterFailedReuse(id, v, prior.Life, time.Unix(4, 0)); err != nil || res != CondApplied {
		t.Fatalf("restore = %v, %v; want CondApplied", res, err)
	}
	wantNotes(t, s, id, notesText)
}

// TestNotesStorageContract (b.oxn SR-1): Notes alone cannot change the core,
// and their first DDL must roll back with their caller's transaction.
func TestNotesStorageContract(t *testing.T) {
	s, path := openTempStore(t)
	id := busyLaunchInsert(t, s, AgentClaude)
	other := busyLaunchInsert(t, s, AgentClaude)
	before := dbDump(t, path)
	mark := TrailMark(t)
	digest, _ := busySendCoreDigest(t, s.db)
	version := queryStrings(t, s.db, "PRAGMA user_version")
	wantNotes(t, s, id, "")
	notesWrite(t, s, id, "")
	if !reflect.DeepEqual(before, dbDump(t, path)) {
		t.Fatal("empty read/write changed the store or created Notes")
	}
	abort := errors.New("caller abort")
	err := s.inWriteTx(DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
		if err := s.writeNotes(ctx, conn, id, notesText); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) || !reflect.DeepEqual(before, dbDump(t, path)) {
		t.Fatalf("caller rollback did not remove first Notes DDL/record: %v", err)
	}
	notesWrite(t, s, id, notesText)
	notesWrite(t, s, other, "other Row")
	for _, text := range []string{notesText, "replacement\n🙂", "", notesText} {
		notesWrite(t, s, id, text)
		wantNotes(t, s, id, text)
		wantNotes(t, s, other, "other Row")
		want := 1
		if text == "" {
			want = 0
		}
		busyLaunchWantCount(t, s, want, `SELECT count(*) FROM notes WHERE instance_id=?`, id)
	}
	after := notesCoreSnapshot(t, path)
	gotDigest, _ := busySendCoreDigest(t, s.db)
	if !reflect.DeepEqual(before, after) || gotDigest != digest || !reflect.DeepEqual(version, queryStrings(t, s.db, "PRAGMA user_version")) {
		t.Fatal("Notes changed core schema, data, identity or row_version")
	}
	if len(readStoreTrailLines(t)) != mark {
		t.Fatal("Notes-only operations emitted trail events")
	}
	if got := queryStrings(t, s.db, `SELECT name || ':' || type || ':' || "notnull" || ':' || pk FROM pragma_table_info('notes') ORDER BY cid`); !reflect.DeepEqual(got, []string{"instance_id:TEXT:1:1", "conversation_id:TEXT:1:2", "text:TEXT:1:0"}) {
		t.Fatalf("Notes record shape = %v", got)
	}
	// The declared constraints are behavioral: empty text, duplicate keys and
	// an absent owner must be rejected by SQLite, not just by the helper.
	conv := busyLaunchRow(t, s, id).BusyConversationID
	for _, args := range [][]any{{id, "unused", ""}, {id, conv, "duplicate"}, {"absent", "unused", "orphan"}} {
		if _, err := s.db.Exec(`INSERT INTO notes(instance_id,conversation_id,text) VALUES(?,?,?)`, args...); err == nil {
			t.Errorf("Notes accepted invalid record %v", args)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	wantNotes(t, reopened, id, notesText)
	wantNotes(t, reopened, other, "other Row")
}

// TestNotesPreNotesOpen (b.oxn G1) uses the genuine migration fixture rather
// than changing a current store's version stamp.
func TestNotesPreNotesOpen(t *testing.T) {
	f := makeV20Fixture(t, t.TempDir())
	writeSentinel(t, f.dir, 20, schemaVersion)
	s, err := Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	before := dbDump(t, f.path)
	for _, id := range f.ids {
		wantNotes(t, s, id, "")
	}
	notesWrite(t, s, f.ids[0], "")
	if _, exists := before["table notes"]; exists || !reflect.DeepEqual(before, dbDump(t, f.path)) {
		t.Fatal("migration/open/empty operations created Notes")
	}
	notesWrite(t, s, f.ids[0], notesText)
	wantNotes(t, s, f.ids[0], notesText)
	if s.StoreID() != f.storeID || userVersion(t, s.db) != schemaVersion {
		t.Fatal("Notes changed migrated core identity")
	}
}

// TestNotesDeletion (b.oxn SR-1.4) drives expiry's guarded delete and operator
// deletion. Published, abandoned and candidate records all cascade together.
func TestNotesDeletion(t *testing.T) {
	for _, kind := range []string{"expiry", "operator"} {
		t.Run(kind, func(t *testing.T) {
			s, path := openTempStore(t)
			id := busyLaunchInsertWith(t, s, AgentClaude, func(sp *Spawn) { sp.Notes = notesText })
			other := busyLaunchInsertWith(t, s, AgentClaude, func(sp *Spawn) { sp.Notes = "other Row" })
			busyLaunchFinish(t, s, id)
			v := busyLaunchStageWith(t, s, id, "reuse", AgentClaude, "1122334455667788", func(sp *Spawn) { sp.Notes = "candidate" })
			if err := s.MarkBusySendLaunchUncertain(id, "1122334455667788"); err != nil {
				t.Fatal(err)
			}
			row := busyLaunchFinish(t, s, id)
			mustExec(t, s.db, `UPDATE spawns SET ended_at='2000-01-01 00:00:00' WHERE instance_id=?`, id)
			candidates, err := s.ListExpireCandidates(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC))
			if err != nil || len(candidates) != 1 || candidates[0].InstanceID != id {
				t.Fatalf("expiry selection = %+v, %v", candidates, err)
			}
			before := dbDump(t, path)
			snapshots := busyLaunchSnapshots(t, s, id)
			if kind == "expiry" {
				stale := row.Snapshot
				stale.RowVersion = v - 1
				if res, err := s.DeleteFinishedIfSameLife(id, stale); err != nil || res != CondChanged {
					t.Fatalf("stale expiry = %v, %v", res, err)
				}
				if !reflect.DeepEqual(before, dbDump(t, path)) {
					t.Fatal("stale expiry changed records")
				}
				if res, err := s.DeleteFinishedIfSameLife(id, row.Snapshot); err != nil || res != CondApplied {
					t.Fatalf("expiry = %v, %v", res, err)
				}
			} else if err := busyDeleteWithExit(t, s, id); err != nil {
				t.Fatal(err)
			}
			busyLaunchWantCount(t, s, 0, `SELECT count(*) FROM notes WHERE instance_id=?`, id)
			wantNotes(t, s, other, "other Row")
			// b.svg: execution time is incidental; keep zero-wait admission.
			if _, err := s.WithImmediateWorkBudgetForTest(30*time.Second).ReadNotes(id, 0); !errors.Is(err, ErrSpawnNotFound) {
				t.Fatalf("deleted Row = %v", err)
			}
			// Busy-send immutable capability snapshots/history survive deletion.
			if !reflect.DeepEqual(snapshots, busyLaunchSnapshots(t, s, id)) {
				t.Fatal("deletion changed retained capability history")
			}
		})
	}
}

// TestNotesReadBindingFailures (b.oxn SR-2.1): table absence never conceals a
// damaged binding, and a pending candidate is validated as well as selected.
func TestNotesReadBindingFailures(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		candidate   bool
	}{
		{"missing binding", `UPDATE spawns SET busy_conversation_id=NULL`, false},
		{"orphan binding", `UPDATE spawns SET busy_conversation_id='missing'`, false},
		{"unpublished", `UPDATE busy_conversations SET publication='abandoned'`, false},
		{"wrong owner", `UPDATE busy_conversations SET instance_id='another'`, false},
		{"wrong store", `UPDATE busy_conversations SET store_id='0000000000000000'`, false},
		{"candidate wrong store", `UPDATE busy_conversations SET store_id='0000000000000000' WHERE publication='candidate'`, true},
		{"candidate empty provider", `UPDATE busy_conversations SET provider='' WHERE publication='candidate'`, true},
		{"candidate bad coverage", `UPDATE busy_conversations SET busy_send='invalid' WHERE publication='candidate'`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, path := openTempStore(t)
			id := busyLaunchInsert(t, s, AgentClaude)
			if tc.candidate {
				busyLaunchFinish(t, s, id)
				busyLaunchStage(t, s, id, "reuse", AgentClaude, "1122334455667788")
			}
			mustExec(t, s.db, "PRAGMA ignore_check_constraints=ON")
			mustExec(t, s.db, tc.query)
			before := dbDump(t, path)
			got, err := s.ReadNotes(id, 0)
			if got != "" || err == nil || errors.Is(err, ErrSpawnNotFound) {
				t.Fatalf("invalid binding read = %q, %v; want binding error", got, err)
			}
			if !reflect.DeepEqual(before, dbDump(t, path)) {
				t.Fatal("failed read changed durable data")
			}
		})
	}
	s, _ := openTempStore(t)
	// b.svg: execution time is incidental; keep zero-wait admission.
	if got, err := s.WithImmediateWorkBudgetForTest(30*time.Second).ReadNotes("missing", 0); got != "" || !errors.Is(err, ErrSpawnNotFound) {
		t.Fatalf("missing Row = %q, %v; want ErrSpawnNotFound", got, err)
	}
}

// TestNotesReadSnapshot (b.oxn SR-5.2) commits a second connection's write
// after binding resolution. Both table existence and text retain that snapshot.
func TestNotesReadSnapshot(t *testing.T) {
	for _, initial := range []string{"", notesText} {
		t.Run(map[bool]string{true: "first creation", false: "replacement"}[initial == ""], func(t *testing.T) {
			s, path := openTempStore(t)
			id := busyLaunchInsertWith(t, s, AgentClaude, func(sp *Spawn) { sp.Notes = initial })
			writer, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			var changed atomic.Bool
			writeResult := make(chan error, 1)
			stop, err := ObserveSQLiteForTest(s, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{AfterNext: func(_ context.Context, q string, err error) {
					if err == nil && strings.Contains(q, "FROM spawns s") && changed.CompareAndSwap(false, true) {
						writeResult <- notesWriteErr(writer, id, "committed after binding")
					}
				}})
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := stop(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			// b.svg: execution time is incidental; keep zero-wait admission.
			got, readErr := s.WithImmediateWorkBudgetForTest(30*time.Second).ReadNotes(id, 0)
			select {
			case err := <-writeResult:
				if err != nil {
					t.Fatalf("snapshot callback write: %v", err)
				}
			default:
				t.Fatal("second connection write did not complete at the read boundary")
			}
			if readErr != nil || got != initial {
				t.Fatalf("ReadNotes = %q, %v; want %q", got, readErr, initial)
			}
			before := dbDump(t, path)
			wantNotes(t, s, id, "committed after binding")
			if !reflect.DeepEqual(before, dbDump(t, path)) {
				t.Fatal("Notes read changed durable data")
			}
		})
	}
}

// TestNotesReadErrors (b.oxn SR-5.2/SR-6.7) distinguishes an absent record
// from corrupt SQL/values and preserves error causes without private text.
func TestNotesReadErrors(t *testing.T) {
	for _, q := range []string{
		`DROP TABLE notes; CREATE VIEW notes AS SELECT 1`,
		`ALTER TABLE notes RENAME COLUMN text TO broken`,
		`PRAGMA ignore_check_constraints=ON; UPDATE notes SET text=''`,
		`UPDATE notes SET text=x'706f69736f6e'`,
	} {
		t.Run(q, func(t *testing.T) {
			s, _ := openTempStore(t)
			id := busyLaunchInsertWith(t, s, AgentClaude, func(sp *Spawn) { sp.Notes = notesText })
			mustExec(t, s.db, q)
			if got, err := s.ReadNotes(id, 0); got != "" || err == nil || strings.Contains(err.Error(), notesText) {
				t.Fatalf("damaged Notes read = %q, %v; want safe error", got, err)
			}
		})
	}
	s, _ := openTempStore(t)
	id := busyLaunchInsertWith(t, s, AgentClaude, func(sp *Spawn) { sp.Notes = notesText })
	poison := errors.New(notesText)
	stop, err := ObserveSQLiteForTest(s, func(d driver.Driver) driver.Driver {
		return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
			if strings.Contains(q, "SELECT text FROM") {
				return poison
			}
			return nil
		}})
	})
	if err != nil {
		t.Fatal(err)
	}
	// b.svg: execution time is incidental; keep zero-wait admission.
	got, err := s.WithImmediateWorkBudgetForTest(30*time.Second).ReadNotes(id, 0)
	if got != "" || !errors.Is(err, poison) || strings.Contains(err.Error(), notesText) {
		t.Fatalf("SQL diagnostic not safely propagated: %q, %v", got, err)
	}
	if err := stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReadNotes(id, 0); got != "" || err == nil {
		t.Fatalf("closed-store read = %q, %v; want error", got, err)
	}
}

// TestNotesReadUnavailable (b.oxn SR-5.2) holds each unavailable resource
// until the zero-wait read returns. The watchdog is far below the 10s write
// timeout, but generous enough for a loaded race worker; it is not a speed pin.
func TestNotesReadUnavailable(t *testing.T) {
	for _, kind := range []string{"lease", "exclusive lock"} {
		t.Run(kind, func(t *testing.T) {
			s, path := openTempStore(t)
			id := busyLaunchInsertWith(t, s, AgentClaude, func(sp *Spawn) { sp.Notes = notesText })
			// A bounded call may return before native setup/disposal finishes.
			// The observer's stop drains that work and restores an ordinary pool
			// before the separate post-lock availability assertion below.
			stop, err := ObserveSQLiteForTest(s, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{})
			})
			if err != nil {
				t.Fatal(err)
			}
			var release func()
			if kind == "lease" {
				release = holdConnection(t, s)
			} else {
				s.db.SetMaxIdleConns(0)
				release = sqlitelockfix.HoldExclusive(t, path)
			}
			defer func() {
				release()
				if err := stop(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			done := make(chan error, 1)
			go func() {
				got, err := s.ReadNotes(id, 0)
				if got != "" {
					err = errors.New("unavailable read returned Notes")
				}
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, ErrStoreBusy) {
					t.Errorf("unavailable Notes = %v; want ErrStoreBusy", err)
				}
			case <-time.After(5 * time.Second):
				release()
				<-done
				t.Fatal("zero-wait read waited for held resource")
			}
			release()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := stop(ctx); err != nil {
				t.Fatalf("drain the unavailable-read fixture: %v", err)
			}
			wantNotes(t, s, id, notesText)
		})
	}
}

const notesBaseCommit = "e559f0c7f17c28829f0f7efc05f571af2854df87"

// notesHistoricalDriver reuses TestMixedVersionStoreDriver in the pinned
// historical production tree. Build once before subtests, inside the sandbox;
// a missing revision, failed build or missing supplied driver is a failure.
func notesHistoricalDriver(t *testing.T) string {
	t.Helper()
	return historicalStoreDriver(t, "AD_NOTES_BASE_DRIVER", notesBaseCommit, "busy_send_mixed_version_test.go")
}

// historicalStoreDriver builds an actual pinned production revision with only
// the named test protocol overlays, or uses the scheduler's prebuilt driver.
// Historical-store compatibility tests MUST reuse this builder.
func historicalStoreDriver(t *testing.T, envName, revision string, overlays ...string) string {
	t.Helper()
	if path := os.Getenv(envName); path != "" {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if os.Getenv("AGENT_DIRECTOR_TEST_SANDBOX") != "1" {
		t.Fatal("historical store driver requires sandbox")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "base.tar")
	for _, args := range [][]string{
		{"git", "-C", root, "archive", revision, "-o", archive},
		{"tar", "-xf", archive, "-C", base},
	} {
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("historical source: %v\n%s", err, out)
		}
	}
	for _, name := range overlays {
		protocol, err := os.ReadFile(filepath.Join(root, "internal/store", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "internal/store", name), protocol, 0600); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(dir, "store-driver")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "-C", base, "test", "-c", "-ldflags=-X github.com/gabemahoney/agent-director/internal/version.Commit="+revision, "-o", binary, "./internal/store/")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("required historical driver build: %v\n%s", err, out)
	}
	t.Logf("historical production driver built from %s; only test protocol overlaid: %v", revision, overlays)
	return binary
}

// TestNotesOlderVersionLifecycle (b.oxn SR-2.5/SR-8.4) executes the actual
// pre-Notes Store against current-written Notes, without altering Notes itself.
func TestNotesOlderVersionLifecycle(t *testing.T) {
	binary := notesHistoricalDriver(t)
	for _, tc := range []struct{ kind, end string }{
		{"reuse", "publish"}, {"reuse", "restore"}, {"resume", "publish"}, {"resume", "restore"},
	} {
		t.Run(tc.kind+"/"+tc.end, func(t *testing.T) {
			s, path := openTempStore(t)
			id := busyLaunchInsertWith(t, s, AgentClaude, func(sp *Spawn) { sp.Notes = notesText })
			busyLaunchFinish(t, s, id)
			before := notesRecords(t, s, id)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, "-test.run=^TestMixedVersionStoreDriver$")
			cmd.Env = append(os.Environ(), "AD_MIXED_STORE_PATH="+path)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = in.Close()
				if err := cmd.Wait(); err != nil {
					t.Errorf("historical driver: %v; %s", err, stderr.String())
				}
			}()
			dec, enc := json.NewDecoder(out), json.NewEncoder(in)
			var hello struct {
				Ready  bool
				Commit string
			}
			if err := dec.Decode(&hello); err != nil || !hello.Ready || hello.Commit != notesBaseCommit {
				t.Fatalf("historical handshake = %+v, %v", hello, err)
			}
			t.Logf("historical handshake %s ready=%t", hello.Commit, hello.Ready)
			request := func(op string) {
				t.Helper()
				if err := enc.Encode(map[string]any{"op": "lifecycle-" + op, "params": map[string]string{"ID": id, "Kind": tc.kind, "Token": "1122334455667788", "Coverage": string(BusySendNotCovered)}}); err != nil {
					t.Fatal(err)
				}
				var reply struct {
					Result json.RawMessage
					Error  string
				}
				if err := dec.Decode(&reply); err != nil || reply.Error != "" || len(reply.Result) == 0 {
					t.Fatalf("historical %s = %+v, %v", op, reply, err)
				}
				if op != "stage" && string(reply.Result) != fmt.Sprint(CondApplied) {
					t.Fatalf("historical %s not applied: %s", op, reply.Result)
				}
			}
			request("stage")
			wantNotes(t, s, id, "")
			request(tc.end)
			want := ""
			if tc.end == "restore" {
				want = notesText
			}
			wantNotes(t, s, id, want)
			if !reflect.DeepEqual(before, notesRecords(t, s, id)) {
				t.Fatal("historical lifecycle altered Notes records")
			}
		})
	}
}
