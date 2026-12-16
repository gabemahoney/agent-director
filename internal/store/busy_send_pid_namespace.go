package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
)

// BusySendPIDNamespaceCounts describes the process rows selected by an
// operator's namespace repair. Counts include retained Launches of deleted
// spawns. Empty collections are non-nil.
type BusySendPIDNamespaceCounts struct {
	MatchedRows  int
	ClearedRows  int
	CountsByRole map[string]int
	InstanceIDs  []string
}

func emptyPIDNamespaceCounts() BusySendPIDNamespaceCounts {
	return BusySendPIDNamespaceCounts{CountsByRole: map[string]int{}, InstanceIDs: []string{}}
}

// ForgetBusySendPIDNamespace counts and clears every matching process row in
// one durable transaction. It changes no identity fact except the namespace;
// the caller must first establish the operator's namespace safety checks.
func (s *Store) ForgetBusySendPIDNamespace(ctx context.Context, namespace string) (BusySendPIDNamespaceCounts, error) {
	var out BusySendPIDNamespaceCounts
	err := s.durableWriteWithin(ctx, DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
		held, err := busySendPIDNamespaceLeaseHeld(ctx, conn, s.Path(), s.StoreID(), namespace)
		if err != nil {
			return err
		}
		if held {
			return ErrBusySendPIDNamespaceLeaseHeld
		}
		out, err = readPIDNamespaceCounts(ctx, conn, s.StoreID(), namespace)
		if err != nil {
			return err
		}
		result, err := conn.ExecContext(ctx, `UPDATE busy_send_launch_processes SET pid_namespace = NULL
		    WHERE store_id = ? AND pid_namespace = ?`, s.StoreID(), namespace)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed != int64(out.MatchedRows) {
			return fmt.Errorf("store: namespace repair row count changed within its transaction")
		}
		return nil
	})
	if err != nil {
		return emptyPIDNamespaceCounts(), err
	}
	out.ClearedRows = out.MatchedRows
	return out, nil
}

// CountBusySendPIDNamespaceSnapshot counts from a private consistent copy,
// including committed WAL frames, without opening the source through SQLite.
// The snapshot and all its sidecars are removed before returning. As with
// ReadSnapshot, the calling process must hold no other source descriptors.
func CountBusySendPIDNamespaceSnapshot(ctx context.Context, source, namespace string, busyTimeoutMs int) (out BusySendPIDNamespaceCounts, resultErr error) {
	out = emptyPIDNamespaceCounts()
	directory, err := os.MkdirTemp("", "agent-director-pid-namespace-")
	if err != nil {
		return out, err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(directory)) }()
	path, err := ReadSnapshot(ctx, source, directory, busyTimeoutMs)
	if err != nil {
		return out, err
	}
	// Read only the private copy. Do not use Store.Open here: its schema
	// initialization/migration path can itself emit trail records.
	snapshot, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String())
	if err != nil {
		return out, err
	}
	defer func() { resultErr = errors.Join(resultErr, snapshot.Close()) }()
	snapshot.SetMaxOpenConns(1)
	var version int
	if err := snapshot.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return out, err
	}
	if version > schemaVersion {
		return out, schemaNewerThanRelease(version)
	}
	if version < schemaVersion {
		return out, fmt.Errorf("%w: namespace repair requires the current store schema", ErrSchemaMigrationRequired)
	}
	storeID, err := readStoreID(snapshot)
	if err != nil {
		return out, err
	}
	if err := inputAuthority(ctx, snapshot, storeID); err != nil {
		return out, fmt.Errorf("%w: native input authority is not committed", ErrSchemaMismatch)
	}
	if err := recognizeBusySendCore(ctx, snapshot, storeID); err != nil {
		return out, err
	}
	conn, err := snapshot.Conn(ctx)
	if err != nil {
		return out, err
	}
	defer func() { resultErr = errors.Join(resultErr, conn.Close()) }()
	held, err := busySendPIDNamespaceLeaseHeld(ctx, conn, source, storeID, namespace)
	if err != nil {
		return out, err
	}
	if held {
		return out, ErrBusySendPIDNamespaceLeaseHeld
	}
	return readPIDNamespaceCounts(ctx, conn, storeID, namespace)
}

func readPIDNamespaceCounts(ctx context.Context, conn *sql.Conn, storeID, namespace string) (BusySendPIDNamespaceCounts, error) {
	out := emptyPIDNamespaceCounts()
	rows, err := conn.QueryContext(ctx, `SELECT p.role, l.instance_id, COUNT(*)
	    FROM busy_send_launch_processes AS p
	    LEFT JOIN busy_send_launches AS l ON l.launch_id = p.launch_id AND l.store_id = p.store_id
	    WHERE p.store_id = ? AND p.pid_namespace = ?
	    GROUP BY p.role, l.instance_id`, storeID, namespace)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var role string
		var id sql.NullString
		var count int
		if err := rows.Scan(&role, &id, &count); err != nil {
			return out, err
		}
		out.MatchedRows += count
		out.CountsByRole[role] += count
		if id.Valid {
			ids[id.String] = true
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	for id := range ids {
		out.InstanceIDs = append(out.InstanceIDs, id)
	}
	sort.Strings(out.InstanceIDs)
	return out, nil
}
