package codexreadiness

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"golang.org/x/sys/unix"
)

type FileSize struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

type ExcludedEntry struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type Inventory struct {
	Identity   Identity        `json:"identity"`
	Case       string          `json:"case"`
	Charge     string          `json:"charge"`
	Started    time.Time       `json:"started"`
	Ended      time.Time       `json:"ended"`
	EntryLimit int             `json:"entry_limit"`
	LimitMS    int             `json:"limit_ms"`
	Status     string          `json:"status"`
	Complete   bool            `json:"complete"`
	Files      []FileSize      `json:"files"`
	Excluded   []ExcludedEntry `json:"excluded"`
	Sidecars   []string        `json:"sidecars_present"`
	Total      *int64          `json:"total_bytes,omitempty"`
	Error      string          `json:"error,omitempty"`
	Ref        string          `json:"ref,omitempty"`
}

// InventoryLogFolder observes metadata only. It never opens an entry, recurses,
// follows a link or opens a database. A complete total is a bounded observation
// window, not an atomic snapshot or a bound on future growth.
func InventoryLogFolder(ctx context.Context, c Campaign, identity Identity, caseID, charge string, now func() time.Time) Inventory {
	return inventoryLogFolder(ctx, c, identity, caseID, charge, now, inventoryDeps{})
}

// inventoryDeps supplies per-call fault boundaries for scheduler tests. All
// unset fields use the real OS/context; identity and no-follow checks remain.
type inventoryDeps struct {
	statAt     func(int, string, *unix.Stat_t, int) error
	reopen     func(string) (*os.File, error)
	contextErr func(context.Context) error
}

func inventoryLogFolder(ctx context.Context, c Campaign, identity Identity, caseID, charge string, now func() time.Time, deps inventoryDeps) (v Inventory) {
	if deps.statAt == nil {
		deps.statAt = unix.Fstatat
	}
	if deps.reopen == nil {
		deps.reopen = openDirectory
	}
	if deps.contextErr == nil {
		deps.contextErr = func(ctx context.Context) error { return ctx.Err() }
	}
	v = Inventory{Identity: identity, Case: caseID, Charge: charge, Started: now().UTC(), EntryLimit: 256, LimitMS: 2000, Status: "error"}
	defer func() { v.Ended = now().UTC() }()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	record, found, err := spawn.ReadCodexReadinessRecord(identity.Store, identity.Launch)
	if err != nil || !found || !record.Watched {
		v.Status = "unwatched_or_unsafe"
		if err != nil {
			v.Error = err.Error()
		}
		return
	}
	before, _, err := ReadIdentity(ctx, c, identity.Instance)
	if err != nil || !identity.SameStart(before) {
		v.Status = "identity_changed"
		return
	}
	dir, err := spawn.LaunchDirectory(identity.Store, identity.Launch)
	if err != nil {
		v.Error = err.Error()
		return
	}
	launch, err := openDirectory(dir)
	if err != nil {
		v.Error = err.Error()
		return
	}
	defer launch.Close()
	if err = privateDirectory(launch); err != nil {
		v.Status = "unsafe"
		v.Error = err.Error()
		return
	}
	fd, err := unix.Openat(int(launch.Fd()), "codex-log", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			v.Status = "absent"
		} else {
			v.Status = "unsafe"
		}
		v.Error = err.Error()
		return
	}
	folder := os.NewFile(uintptr(fd), "codex-log")
	defer folder.Close()
	if err = privateDirectory(folder); err != nil {
		v.Status = "unsafe"
		v.Error = err.Error()
		return
	}
	var initial unix.Stat_t
	if err = unix.Fstat(fd, &initial); err != nil {
		v.Error = err.Error()
		return
	}
	var total int64
	entries := 0
	for {
		if deps.contextErr(ctx) != nil {
			v.Status = "timeout"
			return
		}
		names, e := folder.Readdirnames(32)
		for _, name := range names {
			entries++
			if entries > v.EntryLimit {
				v.Status = "truncated"
				return
			}
			if deps.contextErr(ctx) != nil {
				v.Status = "timeout"
				return
			}
			var st unix.Stat_t
			reason := ""
			if e := deps.statAt(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); e != nil {
				reason = "stat_error"
			} else if st.Uid != uint32(os.Geteuid()) {
				reason = "foreign_owner"
			} else if st.Mode&unix.S_IFMT != unix.S_IFREG {
				reason = "non_regular"
			} else if st.Size < 0 || st.Size > math.MaxInt64-total {
				reason = "invalid_size"
			}
			if reason != "" {
				v.Excluded = append(v.Excluded, ExcludedEntry{name, reason})
				continue
			}
			v.Files = append(v.Files, FileSize{name, st.Size})
			total += st.Size
			if strings.HasSuffix(name, "-wal") || strings.HasSuffix(name, "-shm") || strings.HasSuffix(name, "-journal") {
				v.Sidecars = append(v.Sidecars, name)
			}
		}
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			v.Error = e.Error()
			return
		}
	}
	after, _, err := ReadIdentity(ctx, c, identity.Instance)
	if err != nil || !identity.SameStart(after) {
		v.Status = "identity_changed"
		return
	}
	reopened, err := deps.reopen(filepath.Join(dir, "codex-log"))
	if err != nil {
		v.Status = "replaced"
		return
	}
	defer reopened.Close()
	var final unix.Stat_t
	if unix.Fstat(int(reopened.Fd()), &final) != nil || final.Dev != initial.Dev || final.Ino != initial.Ino || privateDirectory(reopened) != nil {
		v.Status = "replaced"
		return
	}
	sort.Slice(v.Files, func(i, j int) bool { return v.Files[i].Name < v.Files[j].Name })
	sort.Strings(v.Sidecars)
	if len(v.Excluded) != 0 {
		v.Status = "partial"
		return
	}
	if deps.contextErr(ctx) != nil {
		v.Status = "timeout"
		return
	}
	v.Status, v.Complete, v.Total = "complete", true, &total
	return
}
