//go:build linux || darwin

package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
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

// snapshotCheckDeadline expires at a chosen synchronous check. Done stays
// disabled so a contended lock's retry timer must win before the next Err.
type snapshotCheckDeadline struct {
	context.Context
	expireAfter         int
	errCalls, doneCalls int
}

func (c *snapshotCheckDeadline) Err() error {
	c.errCalls++
	if c.errCalls > c.expireAfter {
		return context.DeadlineExceeded
	}
	return nil
}

func (c *snapshotCheckDeadline) Done() <-chan struct{} {
	c.doneCalls++
	return nil
}

// b.7vx: a deadline between lock retries is busy; deadlines before waiting
// or during an uncontended copy retain the unreadable classification.
func TestInputMigrationSnapshotDeadlineClassification(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		hold                    bool
		expireAfter, wantChecks int
		wantWaits               int
		wantBusy                bool
		wantText, wantCause     string
	}{
		{
			name: "after_lock_wait", hold: true, expireAfter: 1, wantChecks: 2, wantWaits: 1, wantBusy: true,
			wantText: "readonly SQLite snapshot busy or changed past its timeout: context deadline exceeded", wantCause: CauseStoreBusy,
		},
		{
			name: "during_uncontended_copy", expireAfter: 1, wantChecks: 2,
			wantText: "context deadline exceeded", wantCause: CauseStoreVersionUnreadable,
		},
		{
			name: "before_any_wait", wantChecks: 1,
			wantText: "readonly SQLite snapshot lock timeout: context deadline exceeded", wantCause: CauseStoreVersionUnreadable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// DELETE mode has one database lock check and no SHM check.
			// BEGIN IMMEDIATE in another process conflicts with that lock.
			path := snapshotFixture(t, "DELETE")
			if tc.hold {
				finish := snapshotSQLiteWriter(t, path, "hold")
				defer finish()
			}
			directory := snapshotDirectory(t)
			ctx := &snapshotCheckDeadline{Context: context.Background(), expireAfter: tc.expireAfter}
			err := copyReadSnapshot(ctx, path, filepath.Join(directory, "state.db"))
			// A changed call pattern must fail rather than silently exercising
			// a different phase. Done is consulted only by snapshotWait.
			if ctx.errCalls != tc.wantChecks || ctx.doneCalls != tc.wantWaits {
				t.Fatalf("snapshot schedule: Err checks=%d, retry waits=%d; want %d, %d", ctx.errCalls, ctx.doneCalls, tc.wantChecks, tc.wantWaits)
			}
			if err == nil || err.Error() != tc.wantText {
				t.Errorf("snapshot error = %v; want %q", err, tc.wantText)
			}
			var busy *snapshotBusyError
			if got := errors.As(err, &busy); got != tc.wantBusy {
				t.Errorf("snapshot busy marker = %t; want %t: %v", got, tc.wantBusy, err)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("snapshot error = %v; want wrapped context.DeadlineExceeded", err)
			}
			if got := inputMigrationSnapshotCause(err); got != tc.wantCause {
				t.Errorf("snapshot cause = %q; want %q", got, tc.wantCause)
			}
			if entries, err := os.ReadDir(directory); err != nil || len(entries) != 0 {
				t.Errorf("failed snapshot left destination files: %v, %v", entries, err)
			}
		})
	}
}
