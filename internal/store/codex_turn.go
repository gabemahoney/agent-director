package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/trail"
)

// The Codex turn of a row (b.x72). Codex runs no Stop hook for a turn that
// ends in an error (a model at capacity, say), but its rollout records the
// turn's end as an event_msg task_complete naming the turn's turn_id, as it
// does for every turn. Every Codex turn hook's payload (all but SessionStart
// and SessionEnd) carries that turn_id, so the row records two turns, both
// from its agent's own hooks or its reads:
//
//   - codex_turn: the turn of the latest UserPromptSubmit from the row's
//     main thread, applied or held by a permission request (NULL when that
//     hook carried none), or of a later Stop or Interrupt of the main thread
//     that carried one, when no newer turn is current (codexTurnSet);
//   - codex_turn_ended: the latest turn recorded as ended, by a Stop or
//     Interrupt of the main thread, or by a read that found the rollout's
//     task_complete for codex_turn (EndCodexTurnSample).
//
// Turn ids are unique, so neither is cleared: a turn recorded in an earlier
// session never matches a later session's hook or rollout line. Only
// codex_turn is ever ended by a read, and only while no later task_started
// follows its task_complete in the rollout, so a stale codex_turn (a turn
// Codex started with no UserPromptSubmit) never ends the newer turn.

// MaxCodexTurnBytes bounds a recorded turn id. A hook's longer turn_id is
// recorded as none.
const MaxCodexTurnBytes = 256

// v15Columns are the columns migrateV14toV15 adds to spawns, in order.
var v15Columns = []string{"codex_turn", "codex_turn_ended"}

// migrateV14toV15 appends the two nullable TEXT turn columns (b.x72) with no
// default and no backfill: an upgraded row records no turn until its agent's
// next UserPromptSubmit, so a turn running across the upgrade ends only by its
// Stop or Interrupt, as before. It validates first: a column of either name
// already present must have exactly that name, type TEXT, no NOT NULL, no
// default and no primary key, and its values must be NULL or non-empty TEXT
// of at most MaxCodexTurnBytes bytes; compatible reentry keeps them. Recovery
// is restore-only, as for v14.
func migrateV14toV15(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	found := make(map[string]bool)
	rows, err := tx.Query("PRAGMA table_info(spawns)")
	if err != nil {
		return err
	}
	for rows.Next() {
		var cid, nn, pk int
		var name, kind string
		var def sql.NullString
		if err := rows.Scan(&cid, &name, &kind, &nn, &def, &pk); err != nil {
			rows.Close()
			return err
		}
		for _, c := range v15Columns {
			if !strings.EqualFold(name, c) {
				continue
			}
			if name != c || kind != "TEXT" || nn != 0 || def.Valid || pk != 0 {
				rows.Close()
				return fmt.Errorf("%w: store: v14→v15 incompatible spawns.%s", ErrSchemaMismatch, c)
			}
			found[c] = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, c := range v15Columns {
		if !found[c] {
			continue
		}
		var invalid bool
		if err := tx.QueryRow(fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM spawns WHERE %[1]s IS NOT NULL
 AND (typeof(%[1]s) <> 'text' OR length(CAST(%[1]s AS BLOB)) NOT BETWEEN 1 AND %[2]d))`, c, MaxCodexTurnBytes)).Scan(&invalid); err != nil {
			return err
		}
		if invalid {
			return fmt.Errorf("%w: store: v14→v15 invalid spawns.%s", ErrSchemaMismatch, c)
		}
	}
	for _, c := range v15Columns {
		if found[c] {
			continue
		}
		if _, err := tx.Exec("ALTER TABLE spawns ADD COLUMN " + c + " TEXT"); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`PRAGMA user_version = 15`); err != nil {
		return err
	}
	return commitMigrationStep(tx)
}

// codexTurnStartSQL limits turn counting to the classified hook's provider and
// current session, or its first session binding. The surrounding hook write
// supplies the parent-process gate. A turn ID is not required for counting.
const codexTurnStartSQL = `agent = 'codex' AND (COALESCE(session_id, '') = '' OR session_id = ?)`

// codexTurnSet is the SET fragment, with its arguments, by which an applied
// hook write records the row's turn (HookGate.CodexTurn): a UserPromptSubmit
// counts an owned start and sets codex_turn, NULL when it carried no turn;
// a Stop or Interrupt that
// carried one sets codex_turn_ended to it, and codex_turn too when the row
// records no current turn, its current turn already ended, or the same turn.
// So a stale codex_turn (a turn Codex started with no UserPromptSubmit after
// one that ended) never lets an older turn's late tool hook count as current,
// while a late Stop or Interrupt of an older turn, landing after the next
// turn's UserPromptSubmit, keeps that newer turn current. Any other hook
// records no turn and the fragment is empty. A turn start also invalidates
// pane evidence and any idle_screen candidate/display (invalidatePaneSet),
// even on an already-working row. applyWorkingWrite supplies only the
// raw-state/settle assignment alongside it; permission_epoch still advances
// only for a raw-state change. The fragment, when not empty, ends with a comma.
func codexTurnSet(g HookGate) (string, []any) {
	switch {
	case g.CodexTurnStart:
		return `turn_starts = turn_starts + CASE WHEN ` + codexTurnStartSQL + ` THEN 1 ELSE 0 END,
 codex_turn = ?, ` + invalidatePaneSet(`'working'`) + `, `, []any{g.SessionID, nullableStringArg(g.CodexTurn)}
	case g.CodexTurnEnd && g.CodexTurn != "":
		return `codex_turn = CASE WHEN codex_turn IS NULL OR codex_turn IS codex_turn_ended OR codex_turn IS ? THEN ? ELSE codex_turn END,
 codex_turn_ended = ?, `, []any{g.CodexTurn, g.CodexTurn, g.CodexTurn}
	}
	return "", nil
}

// codexHeldTurnSQL is the one write of a held working transition
// (reportWorkingHeld) for a main-thread UserPromptSubmit: idle_since NULLed
// and codex_turn recorded and turn_starts counted as an applied one records
// them (codexTurnSet), with the version advance, only on a row whose gate
// holds and that has idle_since set, another turn recorded or pane evidence
// to invalidate. An absent or repeated ID with nothing to clear stays a no-op,
// including its counter: every spawns update must advance row_version, so a
// count cannot be written invisibly without changing that no-op behavior.
// A new turn ID makes this write apply, so normal turn hooks still count.
// A permission request can arrive after Enter and hold the submitted start.
// If that start has no turn ID and nothing to clear, its count is lost;
// submission confirmation can then miss the turn if Stop lands before its
// first successful observation of activity.
// The write invalidates the pane evidence and any
// idle_screen candidate/display without advancing permission_epoch, even
// when the held row is still working. Its placeholders take the session,
// turn (nullableStringArg), instance id, turn again, then hookGateArgs.
var codexHeldTurnSQL = `UPDATE spawns
    SET ` + idleClear + `, turn_starts = turn_starts + CASE WHEN ` + codexTurnStartSQL + ` THEN 1 ELSE 0 END,
        codex_turn = ?, ` + invalidatePaneSet(`state`) + `, ` + rowVersionAdvance + `
  WHERE instance_id = ? AND (idle_since IS NOT NULL OR codex_turn IS NOT ? OR ` + paneEvidencePresentSQL + `) AND ` + hookGateSQL

// codexToolTurn reports whether g is a Codex PreToolUse or PostToolUse from
// the row's main thread carrying its turn: its move to working applies only
// while codexToolTurnCurrentSQL holds.
func codexToolTurn(g HookGate) bool {
	return g.CodexToolTurn && g.CodexTurn != ""
}

// codexToolTurnCurrentSQL is the condition, on a spawns row, under which a
// Codex tool hook of a turn may move the row to working: the turn is the row's
// current turn (codex_turn), not recorded ended. A row that records no
// current turn (upgraded to v15 mid-turn, or its UserPromptSubmit carried
// none) only requires that the turn is not the ended one. Any other tool hook
// is late: a background command of a turn that ended (by Stop, Interrupt or a
// read) or of an earlier turn, finishing after it. A late one is a soft
// refresh, so it never moves the row back to working. Both placeholders take
// HookGate.CodexTurn. ApplyHookTransitionResult's read (codexToolTurnLate)
// and the move's UPDATE (applyWorkingWrite) carry the same condition.
//
// A turn Codex starts with no UserPromptSubmit leaves codex_turn on the
// previous turn until its Stop or Interrupt records it (when the previous
// turn is recorded ended), so that turn's tool hooks keep the row as it is.
const codexToolTurnCurrentSQL = `(CASE WHEN codex_turn IS NULL THEN codex_turn_ended IS NOT ?
 ELSE codex_turn IS ? AND codex_turn IS NOT codex_turn_ended END)`

// codexToolTurnLate reads whether a Codex tool hook of turn is late on
// instanceID's row (codexToolTurnCurrentSQL does not hold). No row reads
// false.
func (s *Store) codexToolTurnLate(instanceID, turn string) (bool, error) {
	var late bool
	err := s.db.QueryRowContext(s.readContext(), `SELECT NOT `+codexToolTurnCurrentSQL+` FROM spawns WHERE instance_id = ?`,
		turn, turn, instanceID).Scan(&late)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: codex turn read: %w", err)
	}
	return late, nil
}

// CodexOpenTurn is a Codex row whose raw state is working and whose current
// turn (codex_turn) is not recorded as ended: a read may end it from the
// rollout at JSONLPath (EndCodexTurnSample).
type CodexOpenTurn struct {
	InstanceID string
	SessionID  string
	JSONLPath  string
	Turn       string
}

// CodexTurnSample retains the identity captured before rollout access.
type CodexTurnSample struct {
	CodexOpenTurn
	Snapshot           RowSnapshot
	Identity           LaunchIdentity
	LifeNumber         int64
	ObservationVersion int64
	PermissionEpoch    int64
}

// codexOpenTurnsSQL selects every CodexOpenTurn.
const codexOpenTurnsSQL = `SELECT instance_id, COALESCE(session_id, ''), jsonl_path, codex_turn, ` + lifeColumns + `, COALESCE(life_number, 0), observation_version, permission_epoch FROM spawns
 WHERE ` + codexOpenTurnSQL

// codexOpenTurnSQL is the condition, on a spawns row, of a CodexOpenTurn. The
// turn end's write repeats it in its own WHERE.
const codexOpenTurnSQL = `agent = '` + AgentCodex + `' AND state = '` + StateWorking + `'
 AND codex_turn IS NOT NULL AND codex_turn IS NOT codex_turn_ended AND COALESCE(jsonl_path, '') <> ''`

// CodexTurnSamples captures the requested row for active recovery, or every
// eligible row for an explicit empty scope. Family membership grants no
// permission to inspect a child.
// An empty scope has no fixed execution deadline; named-row reads retain the
// immediate-work budget. Both retain nonwaiting admission and caller context.
func (s *Store) CodexTurnSamples(instanceID string) ([]CodexTurnSample, error) {
	q, args := codexOpenTurnsSQL, []any(nil)
	if instanceID != "" {
		q, args = q+` AND instance_id = ?`, []any{instanceID}
	}
	read := s.readWithin
	if instanceID == "" {
		read = s.readCollectionWithin
	}
	out := []CodexTurnSample{}
	err := read(0, "store: recovery sample", func(ctx context.Context, conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("store: codex open turns: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var t CodexTurnSample
			var life lifeScan
			dest := append([]any{&t.InstanceID, &t.SessionID, &t.JSONLPath, &t.Turn}, life.dest()...)
			dest = append(dest, &t.LifeNumber, &t.ObservationVersion, &t.PermissionEpoch)
			if err := rows.Scan(dest...); err != nil {
				return fmt.Errorf("store: codex open turns: %w", err)
			}
			t.Snapshot, t.Identity = life.result()
			out = append(out, t)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("store: codex open turns: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CodexTurnEndEvent is the triggering_event_name of the move EndCodexTurnSample
// makes, and CodexTurnEndCause its cause: the rollout's task_complete.
const (
	CodexTurnEndEvent = "task_complete"
	CodexTurnEndCause = "codex_rollout_task_complete"
)

// EndCodexTurnSample is an Active Check's move of t's row to waiting once the caller found
// t.Turn's task_complete in the rollout at t.JSONLPath (b.x72): the turn end a
// Stop would have written, for a turn Codex ran no Stop for. One guarded
// statement, in one transaction with the family refresh, applies only while
// the row is still t: a Codex row, raw working, whose current turn is t.Turn
// and not recorded ended, with t.JSONLPath as its rollout. It writes waiting
// as a hook's write does (hookWriteStateSet, with this store's settle time),
// records t.Turn as ended and advances row_version; it bumps no last_seen_at
// and clears no liveness note, since no hook reported. After the commit it
// emits the row's display exits and one ad.spawn.state_transition, working
// to waiting, with triggering_event_name CodexTurnEndEvent and cause
// CodexTurnEndCause.
//
// The caller must retain t across rollout access: the write also fences
// the sampled launch/life, row, observation and permission revisions.
//
// It waits at most maxWait for the write lock (0: none, as a reading verb
// waits). It reports whether the move applied. A row that is no longer t
// changes nothing and reports false; so does a commit whose outcome is
// unknown, which returns an identifiable error and must not count as applied.
func (s *Store) EndCodexTurnSample(t CodexTurnSample, maxWait time.Duration) (bool, error) {
	// The rollout's task_complete is the state record's evidence (transcript).
	stateSet, stateArgs := s.hookWriteStateEvidenceSet(StateWaiting, EvidenceTranscript)
	q := `UPDATE spawns SET ` + stateSet + `, codex_turn_ended = codex_turn, ` + rowVersionAdvance + `
 WHERE instance_id = ? AND codex_turn = ? AND jsonl_path = ? AND ` + codexOpenTurnSQL + ` AND ` + snapshotMatchSQL + ` AND COALESCE(life_number,0)=? AND observation_version=? AND permission_epoch=?`
	args := append(stateArgs, t.InstanceID, t.Turn, t.JSONLPath)
	args = append(args, snapshotMatchArgs(t.Snapshot)...)
	args = append(args, t.LifeNumber, t.ObservationVersion, t.PermissionEpoch)
	var (
		moved bool
		exits []displayTransition
	)
	ctx, cancel := s.operationContext(maxWait)
	defer cancel()
	err := s.inWriteTxContext(ctx, maxWait, func(ctx context.Context, conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, q, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		moved = true
		if err := s.refreshFamilies(connQuerier{ctx, conn}); err != nil {
			return err
		}
		exits, err = takeDisplayExits(ctx, conn, t.InstanceID)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("store: codex turn end: %w", err)
	}
	if !moved {
		return false, nil
	}
	emitDisplayTransitionsContext(ctx, exits)
	_ = trail.Emit(ctx, "ad.spawn.state_transition", map[string]any{
		"instance_id":           t.InstanceID,
		"prior_state":           StateWorking,
		"new_state":             StateWaiting,
		"triggering_event_name": CodexTurnEndEvent,
		"cause":                 CodexTurnEndCause,
		"soft_refresh":          false,
		"source":                "ad_spawn_store",
	})
	return true, nil
}
