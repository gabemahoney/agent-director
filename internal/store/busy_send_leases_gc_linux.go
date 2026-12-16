//go:build linux

package store

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const busySendLeaseGCPageSize = 64

func (s *Store) gcBusySendHelperLeases(ctx context.Context, beforeIdentityCheck func(path string)) error {
	ctx, cancel := s.WithContext(ctx).operationContext(0)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	directory, err := openBusySendLeaseDirectory(s.Path(), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer directory.Close()
	// BEGIN IMMEDIATE excludes registration until every unlink has finished.
	// Zero lock wait makes housekeeping yield to an in-flight store writer.
	return s.inWriteTxContext(ctx, 0, func(ctx context.Context, conn *sql.Conn) error {
		references, err := readBusySendHelperLeaseReferences(ctx, conn, s.StoreID())
		if err != nil {
			return err
		}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries, readErr := directory.ReadDir(busySendLeaseGCPageSize)
			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				name := entry.Name()
				if references[name] || entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
					continue
				}
				if !busySendLeaseGCName(name) {
					continue
				}
				if err := collectBusySendHelperLease(ctx, directory, name, beforeIdentityCheck); err != nil {
					return err
				}
			}
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			if readErr != nil {
				return readErr
			}
		}
	})
}

func readBusySendHelperLeaseReferences(ctx context.Context, conn *sql.Conn, storeID string) (references map[string]bool, err error) {
	rows, err := conn.QueryContext(ctx, `SELECT launch_id, pid, start_time, COALESCE(pid_namespace, '')
	    FROM busy_send_launch_processes WHERE store_id = ? AND role = 'helper'`, storeID)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	references = make(map[string]bool)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var launch string
		process := BusySendLaunchProcess{Role: BusySendProcessHelper}
		if err := rows.Scan(&launch, &process.PID, &process.StartTime, &process.PIDNamespace); err != nil {
			return nil, err
		}
		references[busySendHelperLeaseName(storeID, launch, process)] = true
	}
	return references, rows.Err()
}

func busySendLeaseGCName(name string) bool {
	if strings.HasPrefix(name, busySendLeaseTempPrefix) {
		return len(name) > len(busySendLeaseTempPrefix)
	}
	if len(name) != 64+len(".lease") || !strings.HasSuffix(name, ".lease") {
		return false
	}
	for _, c := range name[:64] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func collectBusySendHelperLease(ctx context.Context, directory *os.File, name string, beforeIdentityCheck func(path string)) error {
	file, err := openBusySendLeaseFile(directory, name)
	if err != nil {
		// Gone, unreadable, replaced by a link, or an unexpected file type:
		// we cannot establish identity, so leave the entry for a later event.
		return nil
	}
	defer file.Close()
	if err := flockBusySendLease(file, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if beforeIdentityCheck != nil {
		beforeIdentityCheck(filepath.Join(directory.Name(), name))
	}
	var opened, named unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &opened); err != nil {
		return err
	}
	if err := unix.Fstatat(int(directory.Fd()), name, &named, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	if named.Mode&unix.S_IFMT != unix.S_IFREG || opened.Dev != named.Dev || opened.Ino != named.Ino {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The exclusive lock is retained through unlink. Metadata need not parse:
	// even incomplete orphan/temp files are safe to collect under these guards.
	if err := unix.Unlinkat(int(directory.Fd()), name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return nil
}
