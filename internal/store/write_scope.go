package store

import (
	"context"
	"database/sql"
	"errors"
	"os"

	"github.com/gabemahoney/agent-director/internal/oplog"
)

// Deferred BEGIN and autocommit statements do not expose the instant they
// acquire the writer lock. Their whole measured scope is an upper bound, never
// a fabricated wait/held split. Keep their existing SQL and commit semantics.
type scopedWriteTx struct {
	*sql.Tx
	store    *Store
	timing   *writeTiming
	finished bool
}

func (s *Store) beginDeferredWrite(operation string) (*scopedWriteTx, error) {
	timing := newWriteTiming(s.readContext(), operation, false)
	if timing != nil {
		timing.beginAt = timing.now()
	}
	tx, err := s.db.Begin()
	if err != nil {
		s.finishWriteScope(timing, "begin_error", false)
		return nil, err
	}
	return &scopedWriteTx{Tx: tx, store: s, timing: timing}, nil
}

func (tx *scopedWriteTx) Commit() error {
	err := tx.Tx.Commit()
	if !tx.finished {
		tx.finished = true
		outcome := "committed"
		if err != nil {
			outcome = "unconfirmed"
		}
		tx.store.finishWriteScope(tx.timing, outcome, err != nil)
	}
	return err
}

func (tx *scopedWriteTx) Rollback() error {
	err := tx.Tx.Rollback()
	if !tx.finished && !errors.Is(err, sql.ErrTxDone) {
		tx.finished = true
		outcome := "rolled_back"
		if err != nil {
			outcome = "rollback_unconfirmed"
		}
		tx.store.finishWriteScope(tx.timing, outcome, err != nil)
	}
	return err
}

func (s *Store) execAutocommit(ctx context.Context, operation, query string, args ...any) (sql.Result, error) {
	timing := newWriteTiming(oplog.Inherit(s.readContext(), ctx), operation, false)
	if timing != nil {
		timing.beginAt = timing.now()
	}
	result, err := s.db.ExecContext(ctx, query, args...)
	outcome := "completed"
	if err != nil {
		outcome = "error"
	}
	s.finishWriteScope(timing, outcome, false)
	return result, err
}

func (s *Store) finishWriteScope(timing *writeTiming, outcome string, uncertain bool) {
	if timing == nil {
		return
	}
	timing.outcome = outcome
	// database/sql ends a Tx even when the driver's COMMIT/ROLLBACK returns
	// an error. It cannot prove SQLite released its lock. Preserve that SQL
	// behavior, but defer this log (and later scope logs) until pool disposal.
	s.cleanup.mu.Lock()
	if uncertain || len(s.cleanup.pendingWriteScopes) != 0 {
		s.cleanup.pendingWriteScopes = append(s.cleanup.pendingWriteScopes, timing)
		s.cleanup.mu.Unlock()
		return
	}
	s.cleanup.mu.Unlock()
	timing.emitScope()
}

func (t *writeTiming) emitScope() {
	scope := t.now().Sub(t.beginAt)
	if scope < slowWriteThreshold {
		return
	}
	t.invocation.Logger.Printf("store: slow write scope pid=%d role=%s verb=%s operation=%s measurement=scope_upper_bound scope_ms=%d durable=%t outcome=%s",
		os.Getpid(), t.invocation.Role, t.invocation.Verb, t.operation, scope.Milliseconds(), t.durable, t.outcome)
}
