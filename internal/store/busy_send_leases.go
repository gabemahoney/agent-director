package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/gabemahoney/agent-director/internal/trail"
)

// BusySendLeaseState describes lifetime evidence for a helper identity.
// Only Released proves exit. Absent, Held and Unknown retain the existing
// cross-namespace refusal; no reader creates evidence as a side effect.
type BusySendLeaseState string

const (
	BusySendLeaseAbsent   BusySendLeaseState = "absent"
	BusySendLeaseHeld     BusySendLeaseState = "held"
	BusySendLeaseReleased BusySendLeaseState = "released"
	BusySendLeaseUnknown  BusySendLeaseState = "unknown"
)

// ErrBusySendPIDNamespaceLeaseHeld prevents an operator from clearing the
// namespace of a helper whose kernel-held lease still establishes liveness.
var ErrBusySendPIDNamespaceLeaseHeld = errors.New("store: pid namespace has a held busy-send helper lease")

var busySendLeaseDirectory = func(dbPath string) string {
	physical, err := filepath.EvalSymlinks(dbPath)
	if err != nil {
		return ""
	}
	physical, err = filepath.Abs(physical)
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(physical), ".busy-send-leases", filepath.Base(physical))
}

// Acquisition uses this reserved prefix for unpublished lease files. GC may
// remove temporary entries only when they have this prefix and are unlocked;
// final lease files additionally require the existing reference checks.
const busySendLeaseTempPrefix = ".busy-send-lease-tmp-"

var busySendLeaseGCBeforeIdentityCheck func(path string)
var busySendLeaseBeforePublish func()

// TakeBusySendHelperLease takes lifetime evidence before this hook's issue
// commit. Hook routes must use it before registering their helper identity.
// The Linux implementation retains the descriptor for process lifetime,
// independently of Store.Close. Failure must not prevent issuing.
func (s *Store) TakeBusySendHelperLease(launchID string, issuer BusySendIssuer) error {
	return takeBusySendHelperLease(s.Path(), s.StoreID(), launchID, issuer)
}

// ProbeBusySendHelperLease reads existing evidence beside the physical store.
// It creates nothing. A copy with a different inode or an unreadable record
// supplies no exit proof. All store sharers must use the same kernel and
// filesystem inodes; cross-filesystem copies with equal inode numbers and
// block-level clones are outside this setup.
func (s *Store) ProbeBusySendHelperLease(launchID string, process BusySendLaunchProcess) BusySendLeaseState {
	return probeBusySendHelperLease(s.Path(), s.StoreID(), launchID, process)
}

// TombstoneBusySendHelperLease preserves a caller's same-namespace identity
// proof. Call only after proving this exact helper gone in its recorded,
// known namespace. Publication is fail-soft and never replaces existing proof.
// Deadline-bound calls skip publication because filesystem write/fsync cannot
// be bounded or canceled; the caller's original process proof stays valid.
func (s *Store) TombstoneBusySendHelperLease(ctx context.Context, launchID string, process BusySendLaunchProcess) {
	// Failure leaves the caller's process proof valid, but supplies no new
	// filesystem evidence to a later reader in another namespace.
	err := tombstoneBusySendHelperLease(ctx, s.Path(), s.StoreID(), launchID, process)
	reportBusySendLeaseMaintenance(ctx, "tombstone", err)
}

// reportBusySendLeaseMaintenance uses the existing fail-soft trail, within the
// caller's context and immediate-work cap. Fixed classes exclude raw filesystem
// and SQLite errors, which can contain paths, identities or tokens.
func reportBusySendLeaseMaintenance(ctx context.Context, operation string, err error) {
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrStoreBusy) || isBusy(err) || errors.Is(err, syscall.EWOULDBLOCK) ||
		errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrExist) {
		return
	}
	class := "unexpected"
	switch {
	case errors.Is(err, os.ErrPermission):
		class = "permission"
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		class = "no_space"
	case errors.Is(err, syscall.EROFS):
		class = "read_only"
	case errors.Is(err, syscall.EIO):
		class = "io"
	}
	ctx, cancel := context.WithTimeout(ctx, immediateWorkBudget)
	defer cancel()
	_ = trail.Emit(ctx, "ad.busy_send.lease_maintenance_failed", map[string]any{
		"source":      "ad_store",
		"operation":   operation,
		"error_class": class,
	})
}

// GCBusySendHelperLeases removes only unreferenced, unlocked evidence while
// serialized against issuer registration. Its short transaction and filesystem
// pass share the existing immediate-work budget, cut by the caller's context.
func (s *Store) GCBusySendHelperLeases(ctx context.Context) error {
	return s.gcBusySendHelperLeases(ctx, busySendLeaseGCBeforeIdentityCheck)
}

// busySendPIDNamespaceLeaseHeld checks matched process rows under the
// caller's transaction. dbPath always names the original store, including
// when conn reads a disposable check-only snapshot. Only helpers have leases.
func busySendPIDNamespaceLeaseHeld(ctx context.Context, conn *sql.Conn, dbPath, storeID, namespace string) (held bool, err error) {
	rows, err := conn.QueryContext(ctx, `SELECT launch_id, role, pid, start_time, pid_namespace
	    FROM busy_send_launch_processes WHERE store_id = ? AND pid_namespace = ? AND role = 'helper'`, storeID, namespace)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		var launch string
		var process BusySendLaunchProcess
		if err := rows.Scan(&launch, &process.Role, &process.PID, &process.StartTime, &process.PIDNamespace); err != nil {
			return false, err
		}
		if probeBusySendHelperLease(dbPath, storeID, launch, process) == BusySendLeaseHeld {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return false, nil
}

// SetBusySendLeaseDirectoryForTest routes lease I/O to an isolated directory.
// Tests must be serial and restore it with t.Cleanup. Child helpers must set
// it themselves; it deliberately supplies no environment-variable override.
func SetBusySendLeaseDirectoryForTest(directory string) (restore func()) {
	old := busySendLeaseDirectory
	busySendLeaseDirectory = func(string) string { return directory }
	return func() { busySendLeaseDirectory = old }
}

// SetBusySendLeaseGCBeforeIdentityCheckForTest sets the candidate callback
// after GC's exclusive flock and before its inode check. Nil disables it.
// Tests must be serial and restore it with t.Cleanup.
func SetBusySendLeaseGCBeforeIdentityCheckForTest(before func(path string)) (restore func()) {
	old := busySendLeaseGCBeforeIdentityCheck
	busySendLeaseGCBeforeIdentityCheck = before
	return func() { busySendLeaseGCBeforeIdentityCheck = old }
}

// SetBusySendLeaseBeforePublishForTest observes the staged-publication boundary
// before any temporary file is created. It applies to take and tombstone, but
// an existing tombstone name never reaches it. Tests must be serial and restore
// it with t.Cleanup. A callback may cancel the supplied publication context.
func SetBusySendLeaseBeforePublishForTest(before func()) (restore func()) {
	old := busySendLeaseBeforePublish
	busySendLeaseBeforePublish = before
	return func() { busySendLeaseBeforePublish = old }
}

// BusySendHelperLeaseTempPathForTest returns an unpublished-lease path for a
// test token without creating anything. Its safe, deterministic suffix uses
// the reserved acquisition prefix; GC removes only unlocked temporary files
// with that prefix, preserving unrelated entries. Final leases also require
// reference checks. The directory follows the same override as other seams.
func BusySendHelperLeaseTempPathForTest(dbPath, name string) string {
	directory := busySendLeaseDirectory(dbPath)
	if directory == "" {
		return ""
	}
	return filepath.Join(directory,
		fmt.Sprintf("%s%x", busySendLeaseTempPrefix, sha256.Sum256([]byte(name))))
}

// BusySendHelperLeasePathForTest exposes the deterministic identity mapping
// for real-file fixtures, including unreadable files and publication races.
// Obtaining it creates no directory or file. An unresolved DB gives no path.
func BusySendHelperLeasePathForTest(dbPath, storeID, launchID string, process BusySendLaunchProcess) string {
	directory := busySendLeaseDirectory(dbPath)
	if directory == "" {
		return ""
	}
	return filepath.Join(directory, busySendHelperLeaseName(storeID, launchID, process))
}

func busySendHelperLeaseName(storeID, launchID string, process BusySendLaunchProcess) string {
	// An array of strings has an unambiguous encoding and cannot fail to marshal.
	// Endpoint, timestamps of registration, paths and namespace of the reader
	// are excluded: none is part of the helper's recorded lifetime identity.
	encoded, _ := json.Marshal([]string{"busy-send-helper-lease-v1", storeID, launchID,
		string(process.Role), strconv.Itoa(process.PID), process.StartTime, process.PIDNamespace})
	return fmt.Sprintf("%x.lease", sha256.Sum256(encoded))
}

// HoldBusySendHelperLeaseForTest uses the production acquisition path without
// opening SQLite. Call it in a test helper child, report readiness over a pipe,
// and keep that child alive until the parent finishes probing its lease.
func HoldBusySendHelperLeaseForTest(dbPath, storeID, launchID string, issuer BusySendIssuer) error {
	return takeBusySendHelperLease(dbPath, storeID, launchID, issuer)
}
