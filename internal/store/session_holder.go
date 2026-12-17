package store

import (
	"context"
	"database/sql"
	"errors"
)

// LiveSessionHolder is one other row currently recording a session as live.
// It is an observation, not a lease or proof of process liveness.
type LiveSessionHolder struct {
	InstanceID string
	State      string
}

// SessionInUseError refuses a pending resume claim without changing any row.
type SessionInUseError struct {
	SessionID string
	Holder    LiveSessionHolder
}

func (e *SessionInUseError) Error() string { return "store: session is recorded by another live row" }

// FindLiveSessionHolder returns the first other live row by instance id, or
// nil. Resume's preflight and transactional claim share this predicate; only
// the latter serializes claims. History and finished rows are not holders.
// Future session-holder checks must reuse this predicate: use
// FindLiveSessionHolder for preflight and findLiveSessionHolder on the claim
// transaction's connection.
func (s *Store) FindLiveSessionHolder(instanceID, sessionID string) (*LiveSessionHolder, error) {
	var holder *LiveSessionHolder
	err := s.readWithin(DefaultLockWait, "store: find live session holder", func(ctx context.Context, conn *sql.Conn) error {
		var err error
		holder, err = findLiveSessionHolder(ctx, conn, instanceID, sessionID)
		return err
	})
	return holder, err
}

func findLiveSessionHolder(ctx context.Context, conn *sql.Conn, instanceID, sessionID string) (*LiveSessionHolder, error) {
	if sessionID == "" {
		return nil, nil
	}
	const query = `SELECT instance_id, state FROM spawns
		WHERE session_id = ? AND instance_id != ?
		AND state IN (?, ?, ?, ?, ?)
		ORDER BY instance_id LIMIT 1`
	var holder LiveSessionHolder
	err := conn.QueryRowContext(ctx, query, sessionID, instanceID,
		StatePending, StateWaiting, StateWorking, StateAskUser, StateCheckPermission).
		Scan(&holder.InstanceID, &holder.State)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &holder, nil
}
