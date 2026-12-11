package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// notesConversation holds the Current Conversation and the identities a
// Notes write must retain. The published record survives a pending reuse or
// Switching Resume so a failed launch's restore can expose it again.
type notesConversation struct {
	current, published string
}

// readNotesConversation resolves the binding on the caller's leased
// connection, in the Notes operation's transaction. Busy send's public
// binding reader stays published-only and must not reacquire this connection.
func (s *Store) readNotesConversation(ctx context.Context, conn *sql.Conn, instanceID string) (notesConversation, error) {
	var out notesConversation
	var published, candidate, conversation, publication, owner, identity, coverage, provider any
	err := conn.QueryRowContext(ctx, `SELECT s.busy_conversation_id, candidate.conversation_id,
        c.conversation_id, c.publication, c.instance_id, c.store_id, c.busy_send, c.provider
    FROM spawns s
    LEFT JOIN busy_conversations candidate ON candidate.instance_id = s.instance_id
        AND candidate.publication = 'candidate'
    LEFT JOIN busy_conversations c ON c.conversation_id = COALESCE(candidate.conversation_id, s.busy_conversation_id)
    WHERE s.instance_id = ?`, instanceID).Scan(&published, &candidate, &conversation,
		&publication, &owner, &identity, &coverage, &provider)
	if errors.Is(err, sql.ErrNoRows) {
		return out, fmt.Errorf("%w: %s", ErrSpawnNotFound, instanceID)
	}
	if err != nil {
		return out, notesSQLError{err}
	}
	var ok bool
	out.published, ok = published.(string)
	if !ok || out.published == "" {
		return out, fmt.Errorf("store: invalid busy-send conversation binding")
	}
	out.current = out.published
	expectedPublication := BusySendPublished
	if candidate != nil {
		out.current, ok = candidate.(string)
		if !ok || out.current == "" {
			return out, fmt.Errorf("store: invalid busy-send conversation binding")
		}
		expectedPublication = BusySendCandidate
	}
	if conversation != out.current || publication != string(expectedPublication) || owner != instanceID || identity != s.StoreID() {
		return out, fmt.Errorf("store: invalid busy-send conversation binding")
	}
	agent, ok := provider.(string)
	if !ok || agent == "" {
		return out, fmt.Errorf("store: invalid busy-send conversation provider")
	}
	if _, err := decodeBusySendCoverage(coverage); err != nil {
		return out, err
	}
	return out, nil
}

// notesAbsent distinguishes absence from an unreadable schema or an object
// of the wrong kind, without preparing any statement against the Notes table.
func notesAbsent(ctx context.Context, conn *sql.Conn) (bool, error) {
	var kind string
	err := conn.QueryRowContext(ctx, `SELECT type FROM sqlite_master WHERE name = ? COLLATE NOCASE`, notesTable).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, notesSQLError{err}
	}
	if kind != "table" {
		return false, fmt.Errorf("store: Notes object is not a table")
	}
	return false, nil
}

// writeNotes is the only Notes writer, shared by spawn, reuse, set-notes and
// the Switching Resume's copy. All future Notes writers MUST reuse it.
// It owns no transaction: the caller holds a write
// transaction on conn and must roll it back on any error, including DDL or
// pruning failure. It changes only Notes, never a core row or row_version.
func (s *Store) writeNotes(ctx context.Context, conn *sql.Conn, instanceID, text string) error {
	binding, err := s.readNotesConversation(ctx, conn, instanceID)
	if err != nil {
		return err
	}
	if text == "" {
		absent, err := notesAbsent(ctx, conn)
		if err != nil || absent {
			return err
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM `+notesTable+` WHERE instance_id = ? AND conversation_id = ?`, instanceID, binding.current); err != nil {
			return notesSQLError{err}
		}
	} else {
		if _, err := conn.ExecContext(ctx, notesDDL); err != nil {
			return notesSQLError{err}
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO `+notesTable+` (instance_id, conversation_id, text)
        VALUES (?, ?, ?) ON CONFLICT (instance_id, conversation_id) DO UPDATE SET text = excluded.text`,
			instanceID, binding.current, text); err != nil {
			return notesSQLError{err}
		}
	}
	_, err = conn.ExecContext(ctx, `DELETE FROM `+notesTable+`
    WHERE instance_id = ? AND conversation_id NOT IN (?, ?)`, instanceID, binding.published, binding.current)
	if err != nil {
		return notesSQLError{err}
	}
	return nil
}

// copyNotesForSwitchingResume runs immediately after resume's staging, under
// the move's write lock. Staging has replaced any earlier candidate; only a
// Switching Resume leaves a candidate conversation on this resume-only path.
// Copy the published record, never the replaced candidate's Notes. Checking
// existence under the same lock ensures the shared writer cannot create an
// absent table here. No record to copy means no write or pruning.
func (s *Store) copyNotesForSwitchingResume(ctx context.Context, conn *sql.Conn, instanceID string) error {
	binding, err := s.readNotesConversation(ctx, conn, instanceID)
	if err != nil || binding.current == binding.published {
		return err
	}
	absent, err := notesAbsent(ctx, conn)
	if err != nil || absent {
		return err
	}
	var raw any
	err = conn.QueryRowContext(ctx, `SELECT text FROM `+notesTable+` WHERE instance_id = ? AND conversation_id = ?`,
		instanceID, binding.published).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return notesSQLError{err}
	}
	text, ok := raw.(string)
	if !ok || text == "" {
		return fmt.Errorf("store: invalid Notes record")
	}
	return s.writeNotes(ctx, conn, instanceID, text)
}

// ReadNotes reads the Current Conversation's Notes in its own read snapshot,
// independently of any earlier Row read. A valid binding with no table or
// record returns ""; every other failure is an error. It never writes or
// creates anything, and bounds its waits by maxWait (zero for API readers).
// All future Notes readers MUST reuse it.
func (s *Store) ReadNotes(instanceID string, maxWait time.Duration) (string, error) {
	var text string
	err := s.readWithin(maxWait, "", func(ctx context.Context, conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
			return notesSQLError{err}
		}
		defer rollbackConn(ctx, conn)
		binding, err := s.readNotesConversation(ctx, conn, instanceID)
		if err != nil {
			return err
		}
		absent, err := notesAbsent(ctx, conn)
		if err != nil || absent {
			return err
		}
		var raw any
		err = conn.QueryRowContext(ctx, `SELECT text FROM `+notesTable+` WHERE instance_id = ? AND conversation_id = ?`,
			instanceID, binding.current).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return notesSQLError{err}
		}
		var ok bool
		text, ok = raw.(string)
		if !ok || text == "" {
			return fmt.Errorf("store: invalid Notes record")
		}
		return nil
	})
	if errors.Is(err, ErrSpawnNotFound) {
		return "", err
	}
	if err != nil {
		return "", fmt.Errorf("store: read Notes: %w", err)
	}
	return text, nil
}

// SetNotes replaces the Current Conversation's Notes, or clears them for
// empty text. The shared writer checks the row and binding before any Notes
// DDL or write, on the same connection and under the same write lock.
// No core row or row_version changes, and no trail event is emitted.
func (s *Store) SetNotes(instanceID, notes string) error {
	return s.inWriteTx(DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
		return s.writeNotes(ctx, conn, instanceID, notes)
	})
}

// Keep driver diagnostics (including trigger messages) out of errors that
// may be logged: they can contain Notes text. Preserve the cause for typed
// SQLite classifications and errors.Is, including the bounded-read busy rule.
type notesSQLError struct{ err error }

func (notesSQLError) Error() string { return "store: Notes SQL failed" }

func (e notesSQLError) Unwrap() error { return e.err }
