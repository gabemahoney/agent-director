//go:build linux || darwin

package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
)

// b.7vx: a snapshot blocked by another process is busy; an unreadable
// snapshot source must retain its separate cause.
func TestInputJournalMigrationSnapshotCauses(t *testing.T) {
	for _, name := range []string{"other_process_writer", "unreadable_source"} {
		t.Run(name, func(t *testing.T) {
			f := newJournalMigrationFixture(t)
			t.Cleanup(SetInputMigrationFaultsForTest(InputMigrationFaults{BusyTimeoutMs: 300}))
			cause := CauseStoreBusy
			if name == "other_process_writer" {
				// Reuse the snapshot tests' real, bounded subprocess writer.
				// Its UPDATE stays uncommitted throughout this attempt.
				withRaw(t, f.path, func(db *sql.DB) {
					mustExec(t, db, "CREATE TABLE evidence(value INTEGER); INSERT INTO evidence VALUES(0)")
				})
				finish := snapshotSQLiteWriter(t, f.path, "hold")
				defer finish()
			} else {
				cause = CauseStoreVersionUnreadable
				t.Cleanup(func() {
					if err := os.Chmod(f.path, 0600); err != nil {
						t.Error(err)
					}
				})
				if err := os.Chmod(f.path, 0); err != nil {
					t.Fatal(err)
				}
			}
			_, err := f.migrate(t, nil)
			var failure *InputMigrationError
			if !errors.As(err, &failure) {
				t.Fatalf("migration error = %T %v; want *InputMigrationError", err, err)
			}
			if failure.Cause != cause {
				t.Errorf("cause = %q; want %q", failure.Cause, cause)
			}
			if failure.Commit.Cutover() != CutoverNotCommitted || failure.Commit.StepsCommitted {
				t.Errorf("snapshot refusal commit = %+v; want not_committed with no steps committed", failure.Commit)
			}
			if name == "other_process_writer" {
				if failure.Err == nil || !strings.Contains(failure.Err.Error(), "readonly SQLite snapshot busy or changed past its timeout") {
					t.Errorf("underlying error = %v; want the existing snapshot busy message", failure.Err)
				}
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("migration error = %v; want wrapped context.DeadlineExceeded", err)
				}
			} else if !errors.Is(err, os.ErrPermission) {
				t.Errorf("migration error = %v; want wrapped source permission error", err)
			}
		})
	}
}
