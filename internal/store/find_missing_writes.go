package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// liveStateGuardSQL is the WHERE fragment that confines a find-missing write
// to a row in a live state (SR-11.6): `state IN (...)` with one placeholder
// per entry of liveStates, whose arguments liveStateGuardArgs returns in
// order. With it a terminal row whose snapshot still equals the examined one
// is refused (CondChanged) rather than written.
var liveStateGuardSQL = `state IN (` + strings.TrimSuffix(strings.Repeat("?,", len(liveStates)), ",") + `)`

// liveStateGuardArgs returns the bound arguments for liveStateGuardSQL.
func liveStateGuardArgs() []any {
	args := make([]any, len(liveStates))
	for i, st := range liveStates {
		args[i] = st
	}
	return args
}

// markMissingIfSameLifeSQL is MarkMissingIfSameLife's one statement: the mark
// with the liveness-field clear and the launch-start clear folded in, and the
// version advance, guarded by a live state and the examined row snapshot
// (SR-5.2, SR-5.3, SR-11.3, SR-11.6). missing is an immediate write
// (immediateStateSet, b.3ie): it reports at once. Its state record
// (markMissingEvidence) names the evidence the mark acted on, and its process
// record is the exited record of the agent process whose proven exit it acted
// on, NULL for any other mark (terminalProcessEvidenceSet); their placeholders
// follow immediateStateSet's (markMissingArgs).
var markMissingSetSQL = `UPDATE spawns
    SET ` + immediateStateSet + `,
        ` + markMissingEvidence + `,
        ` + terminalProcessEvidenceSet + `,
        ended_at                  = CURRENT_TIMESTAMP,
        last_seen_at              = CURRENT_TIMESTAMP,
        liveness_unverified_since = NULL,
        liveness_note             = NULL,
        ` + launchStartClear + `,
        ` + rowVersionAdvance

var markMissingEvidence, _ = currentStateEvidenceSet(StateMissing, "")

// markMissingArgs returns the SET arguments of markMissingSetSQL for a mark
// on evidence from src: process for a gone agent process, tmux for a session
// lookup, "" for a mark whose caller names none (no record). exit is the
// recorded agent process whose proven exit the mark acted on (its exited
// record), the zero ProcessExit for none.
func markMissingArgs(src string, exit ProcessExit) []any {
	_, evidence := currentStateEvidenceSet(StateMissing, src)
	args := append(immediateStateArgs(StateMissing), evidence...)
	return append(args, terminalProcessEvidenceArgs(exit)...)
}

var markMissingIfSameLifeSQL = markMissingSetSQL + `
  WHERE instance_id = ? AND ` + liveStateGuardSQL + ` AND ` + snapshotMatchSQL

// setLivenessNoteIfSameLifeSQL is SetLivenessNoteIfSameLife's one statement:
// the note overwritten, the unverified time kept or set, and the version
// advance, guarded by a live state and the examined row snapshot (SR-5.3,
// SR-11.4, SR-11.6).
var setLivenessNoteIfSameLifeSQL = `UPDATE spawns
    SET liveness_note             = ?,
        liveness_unverified_since = COALESCE(liveness_unverified_since, CURRENT_TIMESTAMP),
        ` + rowVersionAdvance + `
  WHERE instance_id = ? AND ` + liveStateGuardSQL + ` AND ` + snapshotMatchSQL

// clearLivenessIfSameLifeSQL is ClearLivenessIfSameLife's one statement: both
// liveness columns NULLed and the version advance, guarded by a live state and
// the examined row snapshot (SR-5.3, SR-11.4, SR-11.6).
var clearLivenessIfSameLifeSQL = `UPDATE spawns
    SET liveness_unverified_since = NULL,
        liveness_note             = NULL,
        ` + rowVersionAdvance + `
  WHERE instance_id = ? AND ` + liveStateGuardSQL + ` AND ` + snapshotMatchSQL

// MarkMissingIfSameLife is find-missing's mark (SR-11.3, SR-11.6; Appendix
// F.4), with the close of the row's open permission requests (SR-5.4) in the
// same transaction (b.146 rule 12), and the close of the row's running subagent
// entries and claimable launches (SR-8.1): all or nothing.
//
// The transaction is begun with BEGIN IMMEDIATE on the store's one
// connection, so it holds the database write lock before it reads the row;
// under contention it waits up to the store's busy timeout. Inside it:
//
//  1. It reads the row's state, the prior state the caller's tick reports. No
//     row: CondAbsent.
//  2. The mark: one conditional statement that applies only while the row is
//     in a live state and its row snapshot equals examined, the snapshot the
//     sweep read (or the one its adoption produced), compared on the values
//     exactly as stored through the store's one snapshot-match condition
//     (SR-5.3). In that statement it sets state to missing, ended_at and
//     last_seen_at to CURRENT_TIMESTAMP, NULLs liveness_unverified_since and
//     liveness_note (the liveness clear is folded into the mark, because a
//     separate clear after it would be refused by the version the mark just
//     advanced, SR-11.3), NULLs launch_started_at, and advances row_version by
//     exactly one (SR-5.2). It never writes life_number, no_pre_trust,
//     launch_token, tmux_socket, the server or pane identity columns or the
//     launch owner. A row that exists but is terminal or holds another
//     snapshot: CondChanged.
//  3. The close (b.146 rule 12; closeOrphanedRequests, which the ended
//     transition and resume's move share): every request of the row that
//     still awaits an answer (awaitingAnswerSQL: not acked and not answered
//     at the pane, or, recorded before schema v7, undecided) is closed, its
//     closed_at set to the time of the close, so that no request of the row
//     awaits an answer after the mark, and none holds the row's moves to
//     working, shows on get and get-many, or blocks find-missing's
//     check_permission repair once the row is resumed. An undecided one also
//     gets decision deny, decision_reason find_missing and decided_at
//     CURRENT_TIMESTAMP, as before, so a relay polling for the row reads a
//     fail-closed deny rather than spinning to its own timeout. A decided
//     one, whose relay hook has not acked its verdict, keeps its decision,
//     decision_reason and decided_at. Two statements, the deny first; then
//     a third proves every request of the row not yet proven gone, closed
//     now or before, proven_gone_how agent_gone (b.146 step 2c).
//  4. The subagent close (closeSubagentsAgentGone, SR-8.1), only when the mark
//     applied: every running subagent entry of the row, of any launch, turns
//     lost with close_reason agent_gone and every claimable launch of the row is
//     deleted, whatever the row's subagent_tracking flag. The instant is one
//     store-clock read (storeNowMillis, millisecond precision) taken once inside
//     the transaction after the mark applied and shared with step 3's closed_at,
//     so the entries' lost_at and activity_at equal the requests' closed_at.
//     CondChanged and CondAbsent read no clock and close nothing.
//
// Any failure in the read, the mark, the close or the commit rolls the whole
// transaction back: the row keeps its state and snapshot, and its requests,
// entries and claimable launches stay as they were. The mark never applies
// without the closes, and the closes never apply without the mark.
//
// After the commit, and only then, it emits per closed request, in request-id
// order, one ad.row_mutation.committed (writer find_missing) for a request it
// denied, and one ad.find_missing.tick with reconciliation_reason
// permission_orphan_closeout for every request it closed, fail-open
// (SR-A-2.5, SR-A-3.2). It emits nothing for the mark itself: the mark's tick
// stays with the caller.
//
// It returns the prior state and CondApplied when the transaction committed;
// CondChanged or CondAbsent, having written nothing, otherwise. The prior
// state is returned only when applied, and is "" otherwise. A store failure is
// returned as a wrapped error with a zero CondResult, never as a CondResult
// value (SR-5.8).
//
// The prior state read never decides whether the mark applies: the snapshot
// guard alone does. It is taken under the write lock and every write advances
// row_version (SR-5.2), so a mark that applied found the row unchanged since
// the read.
//
// This direct mark names no evidence source, so missing gets no state record
// and the row's process record is cleared; the shared checks' nonwaiting
// writer (RecoveryWrites.MarkMissingIfSameLifeFrom) records the process or
// tmux evidence it acted on, and the exited record of a process proven gone
// (confirmations.go).
func (s *Store) MarkMissingIfSameLife(instanceID string, examined RowSnapshot) (priorState string, res CondResult, err error) {
	args := append(markMissingArgs("", ProcessExit{}), instanceID)
	args = append(args, liveStateGuardArgs()...)
	args = append(args, snapshotMatchArgs(examined)...)
	return s.terminalMarkIfSameLife("store: mark missing if same life", markMissingIfSameLifeSQL, args,
		instanceID, DecisionReasonFindMissing, nil, nil)
}

// markEndedIfSameLifeSQL is MarkEndedIfSameLife's one statement: the mark's
// statement with state ended in place of missing, and with three more
// conditions in its WHERE: the row is a Codex row (agent codex), and it holds
// an end report, read as decodeEndReportedAt reads it (an integer above zero;
// NULL, zero, a negative and any other stored type are no report). The
// statement never writes end_reported_at: the report stays set. ended is an
// immediate write (immediateStateSet, b.3ie): it reports at once. The proven
// process exit, with the verified end report, is its state record (source
// process), and the exited record of that process is its process record in
// the same statement (terminalProcessEvidenceSet; markEndedArgs).
var markEndedEvidence, markEndedEvidenceArgs = currentStateEvidenceSet(StateEnded, EvidenceProcess)

var markEndedSetSQL = `UPDATE spawns
    SET ` + immediateStateSet + `,
        ` + markEndedEvidence + `,
        ` + terminalProcessEvidenceSet + `,
        ended_at                  = CURRENT_TIMESTAMP,
        last_seen_at              = CURRENT_TIMESTAMP,
        liveness_unverified_since = NULL,
        liveness_note             = NULL,
        ` + launchStartClear + `,
        ` + rowVersionAdvance

var markEndedIfSameLifeSQL = markEndedSetSQL + `
  WHERE instance_id = ? AND ` + liveStateGuardSQL + ` AND ` + snapshotMatchSQL + `
    AND agent = '` + AgentCodex + `' AND typeof(end_reported_at) = 'integer' AND end_reported_at > 0`

// MarkEndedIfSameLife is the guarded move of a live Codex row to ended (SR-6.5,
// MC-2, finding F1's fix): find-missing's mark with state ended in place of
// missing, and decision_reason ended in place of find_missing, made once the
// row's agent process is proven gone and the row holds an end report (the
// Codex SessionEnd of its verified process, ApplyHookEndReport). find-missing
// and pause both make this one write, through one outcome writer.
//
// It follows MarkMissingIfSameLife step for step, in one BEGIN IMMEDIATE
// transaction on the store's one connection: the prior state read (no row:
// CondAbsent); the one conditional statement (markEndedIfSameLifeSQL); then,
// only when the statement applied, one store-clock read at (storeNowMillis),
// the close of the row's permission requests (closeOrphanedRequests with
// reason ended and at: an undecided request denied with decision_reason
// ended, a decided one keeping its verdict, every request proven agent_gone;
// b.146 rule 12) and the close of the row's running subagent entries and
// claimable launches (closeSubagentsAgentGone with the same at, so the entries'
// lost_at and activity_at equal the requests' closed_at; SR-8.1, b.xjn); then
// COMMIT. It is a fifth write that closes subagent records, after the
// terminal SessionEnd's move to ended, the mark, resume's move to pending and
// reuse's reset.
//
// The statement applies only while the row is a Codex row, in a live state,
// still holds examined (the snapshot the caller read, compared through the
// store's one snapshot-match condition, SR-5.3) and still holds an end
// report. It sets state to ended with the settle columns of an immediate
// write, ended_at and last_seen_at to CURRENT_TIMESTAMP, NULLs
// liveness_unverified_since, liveness_note and launch_started_at, and advances
// row_version by exactly one. It leaves end_reported_at set and writes no other
// column. A row that exists but is a Claude row (even one whose end_reported_at
// a hand set), is terminal, has no end report (including one cleared between
// the caller's read and this write) or holds another snapshot: CondChanged,
// with nothing written, no clock read, no request closed and no trail.
//
// Any failure in the read, the move, either close or the commit rolls the whole
// transaction back. After the commit, and only then, it emits per closed
// request, in request-id order, one ad.row_mutation.committed (writer
// find_missing) for a request it denied and one ad.find_missing.tick with
// reconciliation_reason permission_orphan_closeout for every request it closed
// (fail-open). It emits no ad.spawn.state_transition and no tick for the move
// itself: the row's tick is the caller's.
//
// It returns the prior state and CondApplied when the transaction committed;
// CondChanged or CondAbsent, with the prior state "", otherwise. A store failure
// is returned as a wrapped error with a zero CondResult (SR-5.8).
//
// This form names no exited process, so the move clears the row's process
// record; MarkEndedIfSameLifeFrom records the exited record of the process
// the caller proved gone.
func (s *Store) MarkEndedIfSameLife(instanceID string, examined RowSnapshot) (priorState string, res CondResult, err error) {
	args := endedIfSameLifeArgs(instanceID, examined, ProcessExit{})
	return s.terminalMarkIfSameLife("store: mark ended if same life", markEndedIfSameLifeSQL, args,
		instanceID, DecisionReasonEnded, nil, nil)
}

// MarkEndedIfSameLifeFrom is MarkEndedIfSameLife recording, in the move's own
// statement, exit's exited record as the row's process record
// (terminalProcessEvidenceSet): exit is the recorded agent process whose
// proven exit the caller acted on. recorded reports that the move applied and
// stored that record; it is false when the statement stored NULL (a Cursor
// row, an exit naming no process the row records, no exit).
func (s *Store) MarkEndedIfSameLifeFrom(instanceID string, examined RowSnapshot, exit ProcessExit) (priorState string, res CondResult, recorded bool, err error) {
	args := endedIfSameLifeArgs(instanceID, examined, exit)
	priorState, res, err = s.terminalMarkIfSameLife("store: mark ended if same life", markEndedIfSameLifeSQL, args,
		instanceID, DecisionReasonEnded, &recorded, nil)
	return priorState, res, recorded && err == nil && res == CondApplied, err
}

// MarkPauseEndedIfSameLifeFrom records a waiting-keys pause's deliberate end
// without requiring SessionEnd. Its caller must have delivered /exit and
// verified the recorded agent's exit on the same Launch. The Codex row must
// still hold examined and record exit's complete pid/start identity. A missing
// row is eligible only with keyless pause's same-Launch process-exit evidence;
// other terminal rows are unchanged.
// Missing exit evidence or a failed guard is CondChanged, with nothing written.
// Reuse this transaction and markEndedSameLife's outcome reporting for this
// pause path: the state, process evidence and terminal cleanup commit together.
// Ordinary recovery must keep using the end-report-gated MarkEndedIfSameLifeFrom.
func (s *Store) MarkPauseEndedIfSameLifeFrom(instanceID string, examined RowSnapshot, exit ProcessExit) (priorState string, res CondResult, recorded bool, err error) {
	if exit.PID <= 0 || exit.Start == "" || exit.AtMillis <= 0 {
		return "", CondChanged, false, nil
	}
	statement := markEndedSetSQL + `
  WHERE instance_id = ? AND (` + liveStateGuardSQL + ` OR state = ?) AND ` + snapshotMatchSQL + `
    AND agent = '` + AgentCodex + `'
    AND ((COALESCE(pid, 0) = ? AND COALESCE(proc_starttime, '') = ?)
      OR (COALESCE(pane_pid, 0) = ? AND COALESCE(pane_starttime, '') = ?))`
	args := append(markEndedArgs(exit), instanceID)
	args = append(args, liveStateGuardArgs()...)
	args = append(args, StateMissing)
	args = append(args, snapshotMatchArgs(examined)...)
	args = append(args, exit.PID, exit.Start, exit.PID, exit.Start)
	priorState, res, err = s.terminalMarkIfSameLife("store: end keys pause if same life", statement, args,
		instanceID, DecisionReasonEnded, &recorded, func(row Spawn) bool {
			return IsLiveState(row.State) || keylessProcessMissing(row, exit)
		})
	return priorState, res, recorded && err == nil && res == CondApplied, err
}

// endedIfSameLifeArgs returns markEndedIfSameLifeSQL's arguments for the move
// of instanceID guarded on examined and proven by exit.
func endedIfSameLifeArgs(instanceID string, examined RowSnapshot, exit ProcessExit) []any {
	args := append(markEndedArgs(exit), instanceID)
	args = append(args, liveStateGuardArgs()...)
	return append(args, snapshotMatchArgs(examined)...)
}

// markEndedArgs returns the SET arguments of markEndedIfSameLifeSQL for a move
// proven by exit.
func markEndedArgs(exit ProcessExit) []any {
	args := append(immediateStateArgs(StateEnded), markEndedEvidenceArgs...)
	return append(args, terminalProcessEvidenceArgs(exit)...)
}

// WithTerminalReportingContext returns a per-call view whose legacy terminal
// writer bounds post-commit reporting by ctx and observationTrailWait. The
// whole batch shares that finite allowance, so no record can wait longer.
// Accepted records remain owned by the existing trail worker after the wait.
// SQL admission, transaction waits and commit outcomes are unchanged. The
// view shares its pool with s and must not be closed independently.
// Callers needing bounded terminal reporting must reuse this view; do not replace the transaction or trail worker.
func (s *Store) WithTerminalReportingContext(ctx context.Context) *Store {
	scoped := *s
	scoped.terminalReportingContext = ctx
	return &scoped
}

// terminalMarkIfSameLife is the transaction MarkMissingIfSameLife and
// MarkEndedIfSameLife share: the prior state read, the one conditional
// statement stmt with args, and, when it applied, the close of the row's
// requests with reason and of its subagent records at one instant, the commit
// and the post-commit emits (writer find_missing). Their docs state each step.
// recorded is terminalMarkOnConn's. An optional guard checks the fresh row
// under the write lock, before any writes: process evidence has no version
// advance, so a guard that reads it must share the terminal transaction.
func (s *Store) terminalMarkIfSameLife(errPrefix, stmt string, args []any, instanceID, reason string, recorded *bool, guard func(Spawn) bool) (priorState string, res CondResult, err error) {
	// The pool has one connection: everything below runs on conn, never
	// through s.db, which would wait for it.
	ctx := context.WithoutCancel(s.readContext())
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return "", 0, fmt.Errorf("%s: connection: %w", errPrefix, err)
	}
	timing := newWriteTiming(ctx, "terminalMarkIfSameLife", false)
	defer timing.dispose(func() { _ = conn.Close() })
	if err := timing.begin(func() error { _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); return err }); err != nil {
		return "", 0, fmt.Errorf("%s: begin: %w", errPrefix, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = timing.rollbackTx(func() error { return rollbackConn(ctx, conn) })
		}
	}()

	if guard != nil {
		row, err := scanSpawn(conn.QueryRowContext(ctx, getSpawnSQL, instanceID), getSpawnErrs)
		if errors.Is(err, sql.ErrNoRows) {
			return "", CondAbsent, nil
		}
		if err != nil {
			return "", 0, fmt.Errorf("%s: guard: %w", errPrefix, err)
		}
		if !guard(row) {
			return "", CondChanged, nil
		}
	}

	prior, res, closed, err := terminalMarkOnConn(ctx, conn, s.StoreID(), errPrefix, stmt, args, instanceID, reason, recorded)
	if err != nil || res != CondApplied {
		return "", res, err
	}
	if err := s.refreshFamilies(connQuerier{ctx, conn}); err != nil {
		return "", 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	exits, err := takeDisplayExits(ctx, conn, instanceID)
	if err != nil {
		return "", 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	if err := timing.commitTx(func() error { _, err := conn.ExecContext(ctx, "COMMIT"); return err }); err != nil {
		return "", 0, fmt.Errorf("%s: commit: %w", errPrefix, err)
	}
	committed = true
	// Keep reporting separate from the transaction context: only callers
	// requesting a bounded reporting view change the legacy emit policy.
	reportCtx := ctx
	if s.terminalReportingContext != nil {
		var cancel context.CancelFunc
		reportCtx, cancel = context.WithTimeout(s.terminalReportingContext, observationTrailWait)
		defer cancel()
	}
	emitDisplayTransitionsContext(reportCtx, exits)

	emitTerminalCloseout(reportCtx, closed, instanceID, reason, s.recoveryTickSource)
	return prior, CondApplied, nil
}

// terminalMarkWithoutWait is the Cursor reconciliation path. One operation
// context bounds SQL, connection cleanup and post-commit audit; inWriteTxContext
// preserves confirmed commits even when cleanup reaches that deadline.
func (s *Store) terminalMarkWithoutWait(errPrefix, stmt string, args []any, instanceID, reason string, recorded *bool) (string, CondResult, error) {
	ctx, cancel := s.operationContext(0)
	defer cancel()
	var prior string
	var res CondResult
	var closed []closedRequest
	var exits []displayTransition
	// A timed-out operation may still scan its result. Keep that storage
	// private until the transaction confirms completion.
	var processRecorded bool
	var recordDest *bool
	if recorded != nil {
		recordDest = &processRecorded
	}
	err := s.inWriteTxContext(ctx, 0, func(ctx context.Context, conn *sql.Conn) error {
		var err error
		prior, res, closed, err = terminalMarkOnConn(ctx, conn, s.StoreID(), errPrefix, stmt, args, instanceID, reason, recordDest)
		if err == nil && res == CondApplied {
			exits, err = takeDisplayExits(ctx, conn, instanceID)
			if err != nil {
				return err
			}
			return s.refreshFamiliesAfterStateChange(connQuerier{ctx, conn}, prior, StateMissing, exits...)
		}
		return err
	})
	if err != nil {
		return "", 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	if recorded != nil {
		*recorded = processRecorded
	}
	if res == CondApplied {
		emitDisplayTransitionsContext(ctx, exits)
		emitTerminalCloseout(ctx, closed, instanceID, reason, s.recoveryTickSource)
	}
	return prior, res, nil
}

// terminalMarkOnConn shares the guarded terminal update, the busy-send Launch
// End it establishes (endBusySendOnTerminalMark, including a covered Launch's
// logical missing mark without proven exit) and atomic request /
// subagent closure. The caller owns the transaction and emits only after commit.
// A non-nil recorded receives, once the update applied, whether it stored a
// process record: the statement's own terminalProcessEvidenceSet decides
// that, so it is read back under the same write lock.
func terminalMarkOnConn(ctx context.Context, conn *sql.Conn, storeID, errPrefix, stmt string, args []any, instanceID, reason string, recorded *bool) (string, CondResult, []closedRequest, error) {
	var prior string
	err := conn.QueryRowContext(ctx, `SELECT state FROM spawns WHERE instance_id = ?`, instanceID).Scan(&prior)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", CondAbsent, nil, nil
	case err != nil:
		return "", 0, nil, fmt.Errorf("%s: prior state: %w", errPrefix, err)
	}

	r, err := conn.ExecContext(ctx, stmt, args...)
	if err != nil {
		return "", 0, nil, fmt.Errorf("%s: %w", errPrefix, err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return "", 0, nil, fmt.Errorf("%s rows affected: %w", errPrefix, err)
	}
	if n == 0 {
		// The row exists (read above, under the write lock), so the guard
		// refused it.
		return "", CondChanged, nil, nil
	}
	if recorded != nil {
		if err := conn.QueryRowContext(ctx, `SELECT process_evidence IS NOT NULL FROM spawns WHERE instance_id = ?`, instanceID).Scan(recorded); err != nil {
			return "", 0, nil, fmt.Errorf("%s: process record: %w", errPrefix, err)
		}
	}

	if err := endBusySendOnTerminalMark(ctx, conn, storeID, instanceID); err != nil {
		return "", 0, nil, fmt.Errorf("%s: %w", errPrefix, err)
	}
	at := storeNowMillis()
	closed, err := closeOrphanedRequests(ctx, conn, instanceID, reason, at)
	if err != nil {
		return "", 0, nil, fmt.Errorf("%s: close permission requests: %w", errPrefix, err)
	}
	if err := deleteRelayOffPrompts(ctx, conn, instanceID); err != nil {
		return "", 0, nil, fmt.Errorf("%s: delete relay-off prompts: %w", errPrefix, err)
	}
	if err := closeSubagentsAgentGone(connQuerier{ctx: ctx, conn: conn}, instanceID, at); err != nil {
		return "", 0, nil, fmt.Errorf("%s: %w", errPrefix, err)
	}
	return prior, CondApplied, closed, nil
}

func emitTerminalCloseout(ctx context.Context, closed []closedRequest, instanceID, reason string, sources ...string) {
	for _, c := range closed {
		c.emitDenyContext(ctx, instanceID, reason, WriterProcessFindMissing)
		emitOrphanCloseoutTickContext(ctx, instanceID, c.token, sources...)
	}
}

// The two liveness notes the store itself names (b.kdf, b.146 rule 10).
// find-missing writes every note; the store compares these two in
// NoteUnreportedIfSameLife.
const (
	// LivenessNoteUnreported is the note find-missing writes on a pending row
	// whose agent is alive but has not reported through any hook since its
	// launch (NoteUnreportedIfSameLife). The agent may sit at a Claude Code
	// startup screen or idle at its prompt, which only something that reads
	// its pane can tell apart. Without a successful Codex Readiness Move,
	// the row stays pending. An applied hook or that move clears the note
	// and its unverified time.
	LivenessNoteUnreported = "unreported"
	// LivenessNoteProvenanceConflict is the note of a row whose lookup found
	// more than one session carrying its launch's label, so which session is
	// the row's own is in doubt. It takes precedence over
	// LivenessNoteUnreported: unreported tells a caller to read the row's
	// pane and type, which is no help while the row's session is in doubt.
	LivenessNoteProvenanceConflict = "provenance_conflict"
)

// noteUnreportedIfSameLifeSQL is NoteUnreportedIfSameLife's one statement:
// the note set, the time first flagged kept or set, and the version advance,
// guarded by pending, a note other than provenance_conflict and the examined
// row snapshot (b.146 rule 10; SR-5.3).
var noteUnreportedIfSameLifeSQL = `UPDATE spawns
    SET liveness_note             = ?,
        liveness_unverified_since = COALESCE(liveness_unverified_since, CURRENT_TIMESTAMP),
        ` + rowVersionAdvance + `
  WHERE instance_id = ? AND state = ? AND COALESCE(liveness_note, '') <> ? AND ` + snapshotMatchSQL

// NoteUnreportedIfSameLife is find-missing's report of a live pending row
// that no hook has reported (b.kdf, b.146 rule 10): a report, not a state
// change. The sweep calls it only for a pending row past its grace period,
// not held by a live launch owner, whose pane is recorded (or was just
// adopted) and whose agent process is alive; the decision is the caller's,
// and this write checks none of it beyond pending, the note precedence and
// the snapshot.
//
// It is one conditional statement that applies only while the row is
// pending, its liveness note is not LivenessNoteProvenanceConflict (which
// unreported never overwrites), and its row snapshot equals examined, the
// snapshot the sweep read (or the one its adoption produced), compared
// through the store's one snapshot-match condition (SR-5.3), so a hook that
// writes first wins. In that statement it sets liveness_note to
// LivenessNoteUnreported; keeps liveness_unverified_since when it is set and
// sets it to CURRENT_TIMESTAMP when it is NULL, as SetLivenessNoteIfSameLife
// does, so it holds the time a note first flagged the row and a change of
// note (unreported to another note and back) keeps it (every launch,
// InsertPending, MoveToPending or ResetForReuse, starts it NULL, and every
// applied hook, the clear and the mark NULL it); and advances row_version by
// exactly one (SR-5.2). The state stays pending, and
// launch_started_at (which send-keys' allow_pending needs), last_seen_at, the
// session id, the transcript path, pid, proc_starttime, life_number,
// no_pre_trust, launch_token, tmux_socket, the server and pane identity, the
// launch owner and every request column are unchanged. It writes even when
// the stored note is already unreported: skipping that write, so repeated
// sweeps do not advance row_version, is the caller's rule. It emits no trail
// event: ticks stay with the caller.
//
// A successful Codex Readiness Move clears the note and its unverified time
// without session or transcript facts. An applied hook also clears the note:
// SessionStart moves the row
// to waiting and records its identity, and a UserPromptSubmit moves it to
// working and records its session id when the row has none.
//
// It returns CondApplied when the write applied; CondChanged, having written
// nothing, when the row exists but is not pending, carries note
// provenance_conflict or its snapshot differs; CondAbsent when no row has
// the id. A store failure is returned as a wrapped error with a zero
// CondResult, never as a CondResult value (SR-5.8).
func (s *Store) NoteUnreportedIfSameLife(instanceID string, examined RowSnapshot) (CondResult, error) {
	const errPrefix = "store: note unreported if same life"
	args := append([]any{
		LivenessNoteUnreported,
		instanceID, StatePending, LivenessNoteProvenanceConflict,
	}, snapshotMatchArgs(examined)...)
	applied, err := s.execGuarded(instanceID, noteUnreportedIfSameLifeSQL, args, errPrefix)
	if err != nil {
		return 0, err
	}
	if applied {
		return CondApplied, nil
	}
	return s.condNotApplied(instanceID, errPrefix)
}

// SetLivenessNoteIfSameLife is find-missing's note write (SR-11.4, SR-11.6;
// Appendix F.4). It is one conditional statement that applies only while the
// row is in a live state and its row snapshot equals examined, compared
// through the store's one snapshot-match condition (SR-5.3). In that
// statement it overwrites liveness_note with note, so the note shows the
// latest reason; keeps liveness_unverified_since when it is set (the time of
// the first unverified sweep) and sets it to CURRENT_TIMESTAMP when it is
// NULL; and advances row_version by exactly one (SR-5.2). It writes it even
// when note equals the stored note: skipping an equal note is the caller's
// rule (SR-11.4). launch_started_at is unchanged, and so are life_number,
// no_pre_trust, launch_token, tmux_socket, the server and pane identity
// columns and every request column. It emits no trail event: ticks stay with
// the caller.
//
// It returns CondApplied when the write applied; CondChanged, having written
// nothing, when the row exists but is terminal or its snapshot differs;
// CondAbsent when no row has the id. A store failure is returned as a wrapped
// error with a zero CondResult, never as a CondResult value (SR-5.8).
func (s *Store) SetLivenessNoteIfSameLife(instanceID string, examined RowSnapshot, note string) (CondResult, error) {
	const errPrefix = "store: set liveness note if same life"
	args := append([]any{note, instanceID}, liveStateGuardArgs()...)
	args = append(args, snapshotMatchArgs(examined)...)
	applied, err := s.execGuarded(instanceID, setLivenessNoteIfSameLifeSQL, args, errPrefix)
	if err != nil {
		return 0, err
	}
	if applied {
		return CondApplied, nil
	}
	return s.condNotApplied(instanceID, errPrefix)
}

// ClearLivenessIfSameLife is find-missing's note clear, for a row whose
// process the sweep found alive (SR-11.4, SR-11.6; Appendix F.4). It is one
// conditional statement that applies only while the row is in a live state
// and its row snapshot equals examined, compared through the store's one
// snapshot-match condition (SR-5.3). In that statement it NULLs
// liveness_unverified_since and liveness_note and advances row_version by
// exactly one (SR-5.2), whether or not a note was set: not writing a row
// without a note is the caller's rule (SR-11.4). launch_started_at is
// unchanged, and so are life_number, no_pre_trust, launch_token, tmux_socket,
// the server and pane identity columns and every request column. It emits no
// trail event.
//
// It returns CondApplied when the write applied; CondChanged, having written
// nothing, when the row exists but is terminal or its snapshot differs;
// CondAbsent when no row has the id. A store failure is returned as a wrapped
// error with a zero CondResult, never as a CondResult value (SR-5.8).
func (s *Store) ClearLivenessIfSameLife(instanceID string, examined RowSnapshot) (CondResult, error) {
	const errPrefix = "store: clear liveness if same life"
	args := append([]any{instanceID}, liveStateGuardArgs()...)
	args = append(args, snapshotMatchArgs(examined)...)
	applied, err := s.execGuarded(instanceID, clearLivenessIfSameLifeSQL, args, errPrefix)
	if err != nil {
		return 0, err
	}
	if applied {
		return CondApplied, nil
	}
	return s.condNotApplied(instanceID, errPrefix)
}

// adoptIdentityIfSameLifeSQL is AdoptIdentityIfSameLife's one statement: the
// shared identity-column assignment (adoptIdentitySet), guarded by a live
// state and the examined row snapshot (SR-3.6, SR-5.3, SR-11.6).
var adoptIdentityIfSameLifeSQL = `UPDATE spawns
    SET ` + adoptIdentitySet + `
  WHERE instance_id = ? AND ` + liveStateGuardSQL + ` AND ` + snapshotMatchSQL

// AdoptIdentityIfSameLife is find-missing's adoption write (SR-3.6, SR-11.6;
// LFR H2; Appendix F.4): when the sweep's lookup found Ours for a row that
// records no server identity or no pane (a lost create reply), the sweep
// records what it found before it judges the row. It is one conditional
// statement that applies only while the row is in a live state (pending
// included) and its row snapshot equals examined, the snapshot the sweep
// read, compared on the values exactly as stored through the store's one
// snapshot-match condition (SR-5.3). In that statement it writes the tmux
// server's identity (tmux_server_pid, tmux_server_started,
// tmux_server_starttime) and the agent's pane (pane_id, pane_pid,
// pane_starttime) from id, a zero value as NULL, and advances row_version by
// exactly one (SR-5.2), through the identity-column assignment it shares with
// AdoptIdentityIfUnchanged. The same statement invalidates pane evidence and
// any idle_screen candidate/display without changing permission_epoch; its
// transaction refreshes families and drains any display exit for emission
// after commit. It never writes id.Token, id.Socket, the state,
// the liveness columns, launch_started_at, life_number, no_pre_trust or any
// request column: the sweep records adopted on
// ad.provenance.disagree (SR-14).
//
// It returns CondApplied and now, the row's snapshot after the write (what
// GetSpawn would return), which then guards the row's verdict write (note,
// clear or mark); CondChanged, having written nothing, when the row exists
// but is terminal or its snapshot differs; CondAbsent when no row has the id.
// On anything but CondApplied, now is the zero RowSnapshot. A store failure
// is returned as a wrapped error with a zero CondResult, never as a
// CondResult value (SR-5.8).
//
// now needs no read: among the snapshot's columns, the applied write changes
// only row_version, by exactly one, from the value the guard matched. The
// guarded statement alone decides whether it applied.
//
// Only find-missing calls it (SR-3.6; LFR H2); kill, send-keys and pause use
// AdoptIdentityIfUnchanged.
// The applied transaction also resolves any busy-send candidate for the
// adopted Launch's token, keeping the single version advance below.
func (s *Store) AdoptIdentityIfSameLife(instanceID string, examined RowSnapshot, id LaunchIdentity) (res CondResult, now RowSnapshot, err error) {
	const errPrefix = "store: adopt identity if same life"
	args := append(adoptIdentityArgs(id), instanceID)
	args = append(args, liveStateGuardArgs()...)
	args = append(args, snapshotMatchArgs(examined)...)
	r, err := s.execBusySendEstablished(instanceID, adoptIdentityIfSameLifeSQL, args...)
	if err != nil {
		return 0, RowSnapshot{}, fmt.Errorf("%s: %w", errPrefix, err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return 0, RowSnapshot{}, fmt.Errorf("%s rows affected: %w", errPrefix, err)
	}
	if n > 0 {
		now = examined
		now.RowVersion++
		return CondApplied, now, nil
	}
	res, err = s.condNotApplied(instanceID, errPrefix)
	return res, RowSnapshot{}, err
}

// repairCheckPermissionSQL is RepairCheckPermissionIfSameLife's one
// statement: the move out of check_permission (on a Claude row waiting when
// idle_since is set, working otherwise; on a Codex row, whose agent sends no
// idle-prompt Notification, always working: SR-8.3), the launch-start clear
// and the version advance,
// guarded by check_permission, relay_mode on, the examined row snapshot and
// no permission request of the row holding it (holdsRowSQL: still awaiting an
// answer and not proven gone, subject to the owner rule).
// The move is an immediate write (b.3ie): settled_state takes the same value
// as state, and state_changed_ms the statement's clock (the WHERE pins
// check_permission, so the value always changes). Like every immediate write
// it advances permission_epoch, advances observation_version, clears the
// display observation and, when the row showed either Displayed State as
// committed, records the display exit that the transaction drains and emits
// after commit, and clears that display's record (keepDisplayEvidence). The durable request records that no longer hold the row
// are its state record's evidence (source store, confirmations.go).
// A repair to working keeps the current Claude prompt in the new confirmation;
// an idle repair to waiting ends that correlation. All predicates use the old row.
var repairCheckPermissionSQL = `UPDATE spawns
    SET state = ` + repairNewStateSQL + `,
        permission_epoch = permission_epoch + 1,
        display_exit = CASE WHEN ` + committedDisplayStateSQL + ` IS NOT NULL
          THEN json_object('prior_state', ` + committedDisplayStateSQL + `, 'new_state', ` + repairNewStateSQL + `, 'at_ms', ` + nowMsSQL + `)
          ELSE display_exit END,
        ` + keepDisplayEvidence + `,
        display_observation = NULL,
        observation_version = observation_version + 1,
        settled_state = ` + repairNewStateSQL + `,
        settled_evidence = NULL,
        ` + claudeCompactionEvidenceSet("state_evidence = "+preserveClaudeEndHistory(`json_patch(json_object('v', `+repairNewStateSQL+`, 'life', life_number, 'token', launch_token,
          'epoch', permission_epoch + 1, 'at', `+nowMsSQL+`, 'src', '`+EvidenceStore+`', 'checked', `+nowMsSQL+`),
          CASE WHEN idle_since IS NULL AND agent IN ('claude', '') AND `+stateEvidenceCurrentSQL+`
            AND `+claudeTurnRecordSQL+` IS NOT NULL
          THEN json_object('claude_turn', json(`+claudeTurnRecordSQL+`)) ELSE '{}' END)`), "") + `,
        state_changed_ms = ` + nowMsSQL + `,
        ` + launchStartClear + `,
        ` + rowVersionAdvance + `
  WHERE instance_id = ? AND state = ? AND relay_mode = 'on' AND ` + snapshotMatchSQL + `
    AND NOT EXISTS (SELECT 1 FROM permission_requests pr
                     WHERE pr.instance_id = spawns.instance_id AND ` + holdsRowSQL + `)
  RETURNING state`

// repairNewStateSQL is the state the repair writes: waiting when idle_since
// is set on a non-Codex row, working otherwise. Its two placeholders are
// waiting and working; the statement uses it four times (state, the display
// exit, the settled value and the state record), so the caller repeats the
// pair.
const repairNewStateSQL = `CASE WHEN idle_since IS NOT NULL AND agent <> '` + AgentCodex + `' THEN ? ELSE ? END`

// RepairCheckPermissionIfSameLife is find-missing's repair of a stale
// check_permission row (b.146 rule 9, problem 3): one conditional statement
// that moves the row out of check_permission, to waiting when idle_since is
// set (the main agent's idle-prompt Notification landed, with no later hook
// except a state-preserving SessionStart), and to working otherwise; a Codex
// row (the row's own agent column, read in
// the same statement) always goes to working whatever idle_since reads, since
// Codex sends no idle-prompt Notification and a hand-set or stale idle_since
// says nothing of its turn (SR-8.3). It writes only while the row is in check_permission with
// relay_mode on (a row with the relay off is in check_permission while
// Claude Code's own dialog waits, with no request on record), still holds
// examined (the snapshot the sweep read; SR-5.3) and none of its permission
// requests holds it (holdsRowSQL's answer/proof and owner rules).
// A request proven gone does not hold the repair off
// even while it awaits an answer in agent-director's records (one a person
// answered at the pane): its dialog is gone (b.146 step 2c).
// In the same statement it NULLs launch_started_at, advances row_version by
// one (SR-5.2) and writes the settle columns of an immediate write (b.3ie:
// the new state reports at once). It writes no other own-state column:
// idle_since is kept until a later hook other than a state-preserving
// SessionStart clears it, and last_seen_at is not bumped, since no hook
// reported. The guarded repair and family-history refresh commit together.
//
// Whether a request's relay hook may still be alive is the caller's to check
// before calling: a process check is no statement. A request recorded after
// that check advances the row's snapshot (its relay hook's transaction moves
// the row to check_permission), so the snapshot guard refuses the repair.
//
// It returns the state written and CondApplied when the write applied;
// CondChanged, having written nothing, when the row exists but is not in
// check_permission, has the relay off, holds another snapshot or has a
// request that holds it; CondAbsent when no row has the id. A
// store failure is
// returned as a wrapped error with a zero CondResult (SR-5.8). It emits no
// trail event: the tick is the caller's.
func (s *Store) RepairCheckPermissionIfSameLife(instanceID string, examined RowSnapshot) (newState string, res CondResult, err error) {
	const errPrefix = "store: repair check_permission if same life"
	var args []any
	for range 4 {
		args = append(args, StateWaiting, StateWorking)
	}
	args = append(args, instanceID, StateCheckPermission)
	args = append(args, snapshotMatchArgs(examined)...)
	err = s.inImmediateTx(instanceID, func(ctx context.Context, conn *sql.Conn) error {
		return conn.QueryRowContext(ctx, repairCheckPermissionSQL, args...).Scan(&newState)
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err = s.condNotApplied(instanceID, errPrefix)
		return "", res, err
	case err != nil:
		return "", 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	return newState, CondApplied, nil
}

// execGuarded runs one guarded UPDATE or DELETE and reports whether it
// matched a row.
// errPrefix names the write in a driver error.
func (s *Store) execGuarded(instanceID, q string, args []any, errPrefix string) (bool, error) {
	r, err := s.execFamily(instanceID, q, args...)
	if err != nil {
		return false, fmt.Errorf("%s: %w", errPrefix, err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("%s rows affected: %w", errPrefix, err)
	}
	return n > 0, nil
}
