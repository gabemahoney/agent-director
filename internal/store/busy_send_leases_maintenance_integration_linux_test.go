//go:build linux

package store_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"modernc.org/sqlite"
)

// b.tdz CR2: both production GC sites preserve their committed operation on
// unexpected failure, and ordinary absent-directory/SQLite contention is quiet.
func TestBtdzBusySendLeaseMaintenanceProductionGC(t *testing.T) {
	// Serial: process-wide lease directory and test-binary trail mark.
	for _, site := range []string{"issue_gc", "retention_gc"} {
		for _, outcome := range []string{"invalid-directory", "missing-directory", "sqlite-contention"} {
			t.Run(site+"/"+outcome, func(t *testing.T) {
				var in *busySendInbox
				var h *store.BusySendHandover
				var base time.Time
				var ids []string
				if site == "issue_gc" {
					in = newBusySendInbox(t, "message stays durably issued")
					h = in.claim(t, time.Time{}, false)
				} else {
					in, base, ids, _ = newBusySendRetentionInbox(t, 1)
				}
				dir := filepath.Join(t.TempDir(), "private-token-tdz-lease-directory")
				if outcome != "missing-directory" {
					if err := os.Mkdir(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					if outcome == "invalid-directory" {
						// Explicit chmod avoids dependence on the container's umask.
						if err := os.Chmod(dir, 0o755); err != nil {
							t.Fatal(err)
						}
					}
				}
				t.Cleanup(store.SetBusySendLeaseDirectoryForTest(dir))

				var sawBusy atomic.Bool
				finishObservation := func() {}
				releaseLock := func() {}
				if outcome == "sqlite-contention" {
					// A real competing connection takes BEGIN IMMEDIATE after
					// the operation's commit, at GC's own BEGIN boundary. No
					// lock can interfere with the successful issue/expiry itself.
					var committed, held atomic.Bool
					finishObservation = observeBusySendSQL(t, in.s, sqliteobserve.Hooks{
						AfterCommit: func(context.Context) error {
							committed.Store(true)
							return nil
						},
						Before: func(_ context.Context, q string) error {
							if q == "BEGIN IMMEDIATE" && committed.Load() && held.CompareAndSwap(false, true) {
								releaseLock = apitest.HoldWriteLock(t, in.path, 5*time.Second)
							}
							return nil
						},
						AfterExec: func(_ context.Context, q string, err error) {
							if q == "BEGIN IMMEDIATE" && committed.Load() {
								var native *sqlite.Error
								if errors.As(err, &native) && native.Code()&0xff == 5 {
									sawBusy.Store(true)
								}
							}
						},
					})
				}
				mark := store.TrailMark(t)
				if site == "issue_gc" {
					issued := in.issue(t, h, 0, h.Revision)
					if issued.Revision != h.Revision+1 || issued.IssuedAt.IsZero() {
						t.Errorf("issue = %+v; want its committed revision and time", issued)
					}
				} else {
					// This existing helper compares every persisted table/column,
					// including cleared content and the retained pair identity.
					expireBusySend(t, in, base.Add(10*time.Millisecond), base.Add(time.Hour), ids...)
				}
				releaseLock()
				finishObservation()
				if outcome == "sqlite-contention" && !sawBusy.Load() {
					t.Error("production GC never encountered the real SQLite write lock")
				}
				if site == "issue_gc" {
					wantBusySendCustody(t, in.path, in.id, "issued sent_unconfirmed handover_in_progress reserved member")
					var emission string
					if err := openBusySendRaw(t, in.path).QueryRow(`SELECT emission FROM busy_send_prompts
					    WHERE handover_id = ? AND prompt_index = 0`, h.HandoverID).Scan(&emission); err != nil || emission != "issued" {
						t.Errorf("durable emission = %q, %v; want issued", emission, err)
					}
				}
				class := ""
				if outcome == "invalid-directory" {
					class = "unexpected" // private-directory validation, not an errno
				}
				store.AssertBusySendLeaseMaintenanceForTest(t, mark, site, class)
				if outcome == "missing-directory" {
					if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("GC created the missing lease directory: %v", err)
					}
				}
			})
		}
	}
}
