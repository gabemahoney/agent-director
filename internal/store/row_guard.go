package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// RowVersionMismatch carries only the current row version and raw lifecycle
// state when a caller's expected version differs. The API maps it to its
// ErrRowChanged and RowChangedDetails without exposing the row or its identity.
type RowVersionMismatch struct {
	RowVersion int64  `json:"row_version"`
	State      string `json:"state"`
}

func (e *RowVersionMismatch) Error() string { return "store: row version changed" }

// checkRowVersion compares the row's current version on the caller's connection
// inside its existing transaction. A mismatch returns *RowVersionMismatch;
// an absent row wraps ErrSpawnNotFound. It makes no mutation or transaction.
// New action paths must reuse this seam (or CheckRowVersionWithin) rather than
// compare row_version themselves.
func checkRowVersion(ctx context.Context, conn *sql.Conn, instanceID string, expected int64) error {
	var version int64
	var state string
	err := conn.QueryRowContext(ctx, `SELECT row_version,state FROM spawns WHERE instance_id=?`, instanceID).Scan(&version, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrSpawnNotFound, instanceID)
	}
	if err != nil {
		return err
	}
	if version != expected {
		return &RowVersionMismatch{RowVersion: version, State: state}
	}
	return nil
}

// CheckRowVersionWithin takes a bounded write transaction and compares the row
// without changing it. Match returns nil, mismatch *RowVersionMismatch, absence
// an error wrapping ErrSpawnNotFound, and an exhausted lock wait ErrStoreBusy.
func (s *Store) CheckRowVersionWithin(instanceID string, expected int64, maxWait time.Duration) error {
	return s.inWriteTx(maxWait, func(ctx context.Context, conn *sql.Conn) error {
		return checkRowVersion(ctx, conn, instanceID, expected)
	})
}

// AdoptIdentityIfUnchangedGuarded compares expected inside the adoption write
// transaction before its UPDATE, returning *RowVersionMismatch on a stale guard.
// The unguarded adoption method retains its existing contract.
func (s *Store) AdoptIdentityIfUnchangedGuarded(instanceID string, examined RowSnapshot, id LaunchIdentity, expected int64) (CondResult, error) {
	result, err := s.adoptIdentityIfUnchanged(instanceID, examined, id, &expected)
	var mismatch *RowVersionMismatch
	if errors.As(err, &mismatch) {
		return 0, mismatch
	}
	return result, err
}
