//go:build linux

package adminapi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"syscall"
)

// scanPIDNamespace inventories only proc directory ownership and ns/pid
// links. A readable holder wins regardless of UID; unreadable evidence is
// skipped only when another user owns the process or its exit is proven.
func scanPIDNamespace(ctx context.Context, namespace string) (PIDNamespaceScan, error) {
	var out PIDNamespaceScan
	entries, err := os.ReadDir(pidNamespaceProcRoot)
	if err != nil {
		return out, err
	}
	uid := pidNamespaceSelfUID()
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 || strconv.Itoa(pid) != entry.Name() {
			continue
		}
		base := filepath.Join(pidNamespaceProcRoot, entry.Name())
		ns, err := os.Readlink(filepath.Join(base, "ns", "pid"))
		if err == nil && ns != "" {
			if ns == namespace {
				out.LivePIDs = append(out.LivePIDs, pid)
			}
			continue
		}
		// A missing ns/pid alone is not exit evidence. Reread the process
		// directory: it may have exited during the namespace read.
		info, err := os.Stat(base)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err == nil {
			if stat, ok := info.Sys().(*syscall.Stat_t); ok && uint64(stat.Uid) != uint64(uid) {
				out.SkippedOtherUsers++
				continue
			}
		}
		out.UnverifiablePIDs = append(out.UnverifiablePIDs, pid)
	}
	sort.Ints(out.LivePIDs)
	sort.Ints(out.UnverifiablePIDs)
	return out, ctx.Err()
}
