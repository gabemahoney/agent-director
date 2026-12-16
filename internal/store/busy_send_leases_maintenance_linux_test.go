//go:build linux

package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// AssertBusySendLeaseMaintenanceForTest extends the existing store trail
// mark/reader to external lease-maintenance integration tests. Serial only:
// the mark covers the test binary's shared trail. See the reusable busy-send
// helper lease fixtures in docs/architecture-test-harness.md.
func AssertBusySendLeaseMaintenanceForTest(t *testing.T, mark int, operation, class string) {
	t.Helper()
	rows := trailEventsSince(t, mark, "ad.busy_send.lease_maintenance_failed")
	if class == "" {
		if len(rows) != 0 {
			t.Fatalf("ordinary maintenance outcome emitted %v; want no event", rows)
		}
		return
	}
	if len(rows) != 1 {
		t.Fatalf("maintenance events = %v; want exactly one %s event", rows, operation)
	}
	row := rows[0]
	// An exact field whitelist pins redaction, including wrapped PathError
	// paths, helper identities, tokens, and arbitrary raw error text.
	if len(row) != 5 {
		t.Errorf("maintenance event fields = %v; want only ts/event/source/operation/error_class", row)
	}
	for key, want := range map[string]string{
		"event": "ad.busy_send.lease_maintenance_failed", "source": "ad_store",
		"operation": operation, "error_class": class,
	} {
		assertTrailStr(t, row, key, want)
	}
	if ts, ok := row["ts"].(string); !ok || !storeTSRe.MatchString(ts) {
		t.Errorf("maintenance timestamp = %v; want the standard trail timestamp", row["ts"])
	}
}

// b.tdz CR1: canceled and deadline-bearing tombstones never start optional
// publication; canceling at its boundary also stops subsequent helper writes.
func TestBtdzBusySendLeaseMaintenanceCancellation(t *testing.T) {
	// Serial: process-wide lease directory/publication seams and trail mark.
	for _, mode := range []string{"already-canceled", "deadline", "at-publication"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := openTempStore(t)
			dir := filepath.Join(t.TempDir(), "leases")
			t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if mode == "already-canceled" {
				cancel()
			} else if mode == "deadline" {
				var end context.CancelFunc
				ctx, end = context.WithDeadline(ctx, leaseWaitDeadline(t, time.Minute))
				t.Cleanup(end)
			}
			calls := 0
			watch := -1
			if mode == "at-publication" {
				var err error
				watch, err = unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = unix.Close(watch) })
			}
			t.Cleanup(SetBusySendLeaseBeforePublishForTest(func() {
				calls++
				if mode == "at-publication" {
					if _, err := unix.InotifyAddWatch(watch, dir, unix.IN_CREATE); err != nil {
						t.Fatal(err)
					}
				}
				cancel()
			}))
			mark := TrailMark(t)
			for _, launch := range []string{"first-gone-helper", "later-gone-helper"} {
				s.TombstoneBusySendHelperLease(ctx, launch, leaseProcess())
			}
			wantCalls := 0
			if mode == "at-publication" {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Errorf("publication boundaries = %d; want %d", calls, wantCalls)
			}
			if mode == "at-publication" {
				// Creation events are queued before the creating syscall
				// returns. Even a temp created and immediately removed fails;
				// a directory snapshot alone would miss that regression.
				var events [4096]byte
				if n, err := unix.Read(watch, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
					t.Errorf("canceled publication created directory entries: %d event bytes, %v", n, err)
				}
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) != 0 {
					t.Errorf("canceled publication left temporary/final evidence: %v, %v", entries, err)
				}
			} else if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("skipped tombstones created a directory: %v", err)
			}
			AssertBusySendLeaseMaintenanceForTest(t, mark, "tombstone", "")
		})
	}
	// Background callers still preserve valid durable evidence.
	s, _ := openTempStore(t)
	dir := filepath.Join(t.TempDir(), "leases")
	t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
	calls := 0
	t.Cleanup(SetBusySendLeaseBeforePublishForTest(func() { calls++ }))
	mark := TrailMark(t)
	s.TombstoneBusySendHelperLease(context.Background(), "background", leaseProcess())
	if calls != 1 {
		t.Errorf("Background publication boundaries = %d; want 1", calls)
	}
	wantLeaseState(t, s, "background", leaseProcess(), BusySendLeaseReleased)
	AssertBusySendLeaseMaintenanceForTest(t, mark, "tombstone", "")
}

// b.tdz CR1: every existing final entry is immutable without staging or fsync,
// including a dangling link that a following stat would mistake for absence.
func TestBtdzBusySendLeaseMaintenanceExistingFinal(t *testing.T) {
	// Serial: process-wide lease directory/publication seams and trail mark.
	for _, kind := range []string{"released", "held", "malformed", "directory", "dangling-link"} {
		t.Run(kind, func(t *testing.T) {
			s, _ := openTempStore(t)
			dir := filepath.Join(t.TempDir(), "leases")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
			p := leaseProcess()
			path := BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), kind, p)
			switch kind {
			case "released":
				s.TombstoneBusySendHelperLease(context.Background(), kind, p)
				wantLeaseState(t, s, kind, p, BusySendLeaseReleased)
			case "held":
				startLeaseChild(t, leaseConfig(s, dir, kind, p))
				wantLeaseState(t, s, kind, p, BusySendLeaseHeld)
			case "malformed":
				if err := os.WriteFile(path, []byte("existing malformed evidence\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			case "dangling-link":
				if err := os.Symlink("missing-target", path); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			var content []byte
			if before.Mode().IsRegular() {
				content, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			t.Cleanup(SetBusySendLeaseBeforePublishForTest(func() { calls++ }))
			mark := TrailMark(t)
			s.TombstoneBusySendHelperLease(context.Background(), kind, p)
			if calls != 0 {
				t.Errorf("existing %s entered staging %d times; want 0", kind, calls)
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
				t.Fatalf("existing final inode/type/mode changed: %v", err)
			}
			if before.Mode().IsRegular() {
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, content) {
					t.Errorf("existing final content changed: %q, %v", got, err)
				}
			}
			if kind == "held" || kind == "released" {
				want := BusySendLeaseReleased
				if kind == "held" {
					want = BusySendLeaseHeld
				}
				wantLeaseState(t, s, kind, p, want)
			}
			if kind == "dangling-link" {
				if target, err := os.Readlink(path); err != nil || target != "missing-target" {
					t.Errorf("existing link target = %q, %v", target, err)
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
				t.Errorf("unexpected staging entries: %v, %v", entries, err)
			}
			AssertBusySendLeaseMaintenanceForTest(t, mark, "tombstone", "")
		})
	}
}

// b.tdz CR1: a final entry installed after the no-follow precheck wins the
// Linkat race; no replacement or leaked reserved temporary name is allowed.
func TestBtdzBusySendLeaseMaintenancePublishRace(t *testing.T) {
	// Serial: process-wide lease directory/publication seams and trail mark.
	s, _ := openTempStore(t)
	dir := filepath.Join(t.TempDir(), "leases")
	t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
	path := BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "raced", leaseProcess())
	var competing os.FileInfo
	calls := 0
	t.Cleanup(SetBusySendLeaseBeforePublishForTest(func() {
		calls++
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("final entry present before race injection: %v", err)
		}
		if err := os.WriteFile(path, []byte("competing final evidence\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var err error
		competing, err = os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
	}))
	mark := TrailMark(t)
	s.TombstoneBusySendHelperLease(context.Background(), "raced", leaseProcess())
	if calls != 1 {
		t.Fatalf("race boundary calls = %d; want 1", calls)
	}
	if got, err := os.Lstat(path); err != nil || !os.SameFile(competing, got) {
		t.Errorf("Linkat replaced the competing final inode: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "competing final evidence\n" {
		t.Errorf("competing final content = %q, %v", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Errorf("race left reserved temporary evidence: %v, %v", entries, err)
	}
	AssertBusySendLeaseMaintenanceForTest(t, mark, "tombstone", "")
}

// b.tdz CR2: wrapped errors emit only fixed classes; ordinary cancellation,
// contention and absent/existing paths never create maintenance noise.
func TestBtdzBusySendLeaseMaintenanceReporter(t *testing.T) {
	// Serial: observes the test binary's shared trail.
	s, path := openTempStore(t)
	// Obtain a real SQLite busy error without a timeout or fabricated verdict.
	mustExec(t, s.db, "BEGIN IMMEDIATE")
	var sqliteBusy error
	withRaw(t, path, func(db *sql.DB) {
		mustExec(t, db, "PRAGMA busy_timeout = 0")
		_, sqliteBusy = db.Exec("BEGIN IMMEDIATE")
	})
	mustExec(t, s.db, "ROLLBACK")
	if !isBusy(sqliteBusy) {
		t.Fatalf("contention error = %v; want native SQLite busy", sqliteBusy)
	}
	expired, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	t.Cleanup(cancel)
	for _, tc := range []struct {
		name    string
		err     error
		class   string
		expired bool
	}{
		{name: "permission", err: os.ErrPermission, class: "permission"},
		{name: "ENOSPC", err: unix.ENOSPC, class: "no_space"},
		{name: "EDQUOT", err: unix.EDQUOT, class: "no_space"},
		{name: "EROFS", err: unix.EROFS, class: "read_only"},
		{name: "EIO", err: unix.EIO, class: "io"},
		{name: "arbitrary", err: errors.New("private-token-tdz pid:[987654321] pid=919191 sensitive OS text"), class: "unexpected"},
		{name: "nil"},
		{name: "canceled", err: context.Canceled},
		{name: "deadline", err: context.DeadlineExceeded},
		{name: "expired-reporting-context", err: unix.EIO, expired: true},
		{name: "store-busy", err: ErrStoreBusy},
		{name: "sqlite-busy", err: sqliteBusy},
		{name: "EWOULDBLOCK", err: unix.EWOULDBLOCK},
		{name: "not-exist", err: os.ErrNotExist},
		{name: "ENOENT", err: unix.ENOENT},
		{name: "exist", err: os.ErrExist},
		{name: "EEXIST", err: unix.EEXIST},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.expired {
				ctx = expired
			}
			err := tc.err
			if err != nil {
				err = fmt.Errorf("private-token-tdz: %w", &os.PathError{
					Op: "private-operation", Path: "/synthetic/private-token-tdz/pid-919191", Err: err,
				})
			}
			mark := TrailMark(t)
			reportBusySendLeaseMaintenance(ctx, "tombstone", err)
			AssertBusySendLeaseMaintenanceForTest(t, mark, "tombstone", tc.class)
		})
	}
}
