package adminapi

import (
	"context"
	"os"

	"github.com/gabemahoney/agent-director/internal/probe"
)

// PIDNamespaceScan contains only the safe process facts needed by the
// namespace repair. It never carries process arguments or environment.
type PIDNamespaceScan struct {
	LivePIDs          []int
	UnverifiablePIDs  []int
	SkippedOtherUsers int
}

var (
	pidNamespaceSelf     = probe.SelfPIDNamespace
	pidNamespaceSelfUID  = os.Geteuid
	pidNamespaceScanner  = scanPIDNamespace
	pidNamespaceProcRoot = "/proc"
)

// SetPIDNamespaceReadersForTest replaces the namespace reader and inventory
// at the operator boundary. Like SetJournalVerifierForTest, callers must be
// serial and restore both before returning. Nil retains the current reader.
func SetPIDNamespaceReadersForTest(self func() (string, bool), scan func(context.Context, string) (PIDNamespaceScan, error)) (restore func()) {
	oldSelf, oldScan := pidNamespaceSelf, pidNamespaceScanner
	if self != nil {
		pidNamespaceSelf = self
	}
	if scan != nil {
		pidNamespaceScanner = scan
	}
	return func() { pidNamespaceSelf, pidNamespaceScanner = oldSelf, oldScan }
}

// SetPIDNamespaceProcRootForTest points the production scanner at a fabricated
// proc tree. Callers must be serial and restore it before returning.
func SetPIDNamespaceProcRootForTest(root string) (restore func()) {
	old := pidNamespaceProcRoot
	pidNamespaceProcRoot = root
	return func() { pidNamespaceProcRoot = old }
}

// SetPIDNamespaceSelfUIDForTest overrides the scanner's same-user UID so
// fabricated proc entries need no chown. Callers must be serial and restore
// it before returning, normally with t.Cleanup.
func SetPIDNamespaceSelfUIDForTest(uid int) (restore func()) {
	old := pidNamespaceSelfUID
	pidNamespaceSelfUID = func() int { return uid }
	return func() { pidNamespaceSelfUID = old }
}
