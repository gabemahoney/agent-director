package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ResumePrior holds what resume's move to pending replaces, exactly as stored,
// so a failed launch's restore writes it back byte for byte (SR-8.5, SR-5.3).
// Zero values mean NULL. Every field is on the Spawn GetSpawn returns, so the
// caller builds it from the row it examined before the move.
type ResumePrior struct {
	// Session is present only for Resume From. A nil pointer leaves both
	// columns untouched on ordinary resume, even for an older caller.
	Session                 *ResumeSession
	State                   string // ended or missing
	EndedAtText             string // ended_at as stored text; "" = NULL
	PID                     int    // 0 = NULL
	ProcStarttime           string // "" = NULL
	LivenessUnverifiedSince string // "" = NULL
	LivenessNote            string // "" = NULL
	// EndReportedAtMillis is end_reported_at as stored, milliseconds since the
	// epoch; 0 = NULL (no end report). The move clears it and a failed
	// resume's restore writes it back.
	EndReportedAtMillis int64
	// SubagentTracking is subagent_tracking as the Spawn read it (SR-9): the
	// move sets the flag to 1 for the launch it begins, and a failed resume's
	// restore writes this pre-move value back (1, or 0 for a row from before
	// the v9 migration), since the earlier launch becomes current again. A
	// stored value other than 1 was read as false and is written back as 0.
	SubagentTracking bool
	// Identity is the pre-move launch_token, tmux_socket and server and pane
	// identity, as stored, so the restore writes the previous token back and
	// the label of the row's earlier launch stays current (amendment 1; LFR H3).
	Identity LaunchIdentity
	// StateEvidence and ProcessEvidence are the examined row's applicable
	// state and process records (Spawn.PriorStateEvidence,
	// Spawn.PriorProcessEvidence), "" when none applied: the move replaces the
	// state record and clears the process record, and a failed resume's
	// restore writes them back, the state record rebound to the restore's
	// interval, so the earlier launch's evidence is current again with it
	// and never leaks into the launch the move began.
	StateEvidence   string
	ProcessEvidence string
	// TurnStarts is the earlier Launch's Turn Start counter as the Spawn read
	// it (Spawn.TurnStarts): the move resets turn_starts to 0 for the Launch it
	// begins, and a failed resume's restore writes this value back.
	TurnStarts int64
}

// ResumeSession is the Target's original pair. Either column can be NULL
// independently, represented by an empty string.
type ResumeSession struct {
	SessionID string
	JSONLPath string
}

// ResumeSource pins the Source examined before a Resume From. Snapshot
// supplies the session ID. JSONLPath is the transcript that preflight found,
// which may differ from the path recorded on either row.
type ResumeSource struct {
	InstanceID string
	Snapshot   RowSnapshot
	JSONLPath  string
	Exit       *BusySendExitEvidence
}

// ErrResumeFromChanged means the Source disappeared, changed or no longer
// has the required exit evidence. Target and storage failures stay distinct.
var ErrResumeFromChanged = errors.New("store: resume source changed")

// BusySendResumeLaunch is what a resume's move stages for the busy-send Launch
// it begins (MoveToPendingWithLaunch; b.7ff SR-4.2, SR-5).
type BusySendResumeLaunch struct {
	// Coverage is the Launch's coverage, from a Claude resume's Delivery
	// Setting (SR-4.1). "" keeps the rule of every other resume:
	// ResumeLaunchCoverage of the published conversation's coverage and the
	// row's provider. Equal to the published conversation's coverage, the
	// Launch is staged on that conversation (SR-4.4). Different, it is a
	// Switching Resume (SR-5.1): the Launch is staged on a fresh candidate
	// conversation, which its publication puts in the published one's place,
	// as a fresh reuse's does (SR-5.2).
	Coverage BusySendCoverage
	// Defaults is the Launch's Agent Default choice. On the published
	// conversation they are the call's overrides of its values, staged on the
	// Launch (busy_send_launches.override_*). On a Switching Resume's
	// candidate conversation they are resolved over BusySendOutOfBoxDefaults,
	// as a fresh reuse's are, and the Launch carries no overrides.
	Defaults BusySendDefaultsChoice
}

// validate refuses a Coverage other than "", covered or not_covered, before
// the move writes anything.
func (l BusySendResumeLaunch) validate() error {
	switch l.Coverage {
	case "", BusySendCovered, BusySendNotCovered:
		return nil
	}
	return fmt.Errorf("store: invalid resume launch coverage %q", l.Coverage)
}

// moveToPendingEvidence is the move's state record: the resume command's
// durable admission of pending, for the row's life and the token the move
// writes. Its placeholders are pending twice, the token, pending and the
// source (moveToPendingEvidenceArgs).
var moveToPendingEvidence, _ = moveToPendingEvidenceArgs("")

func moveToPendingEvidenceArgs(token string) (string, []any) {
	return stateEvidenceSet(StatePending, EvidenceCallerCommand, "life_number", "?", nil, []any{nullableStringArg(token)})
}

// moveToPendingSQL is MoveToPending's one statement (SR-8.3, SR-5.6): the
// move to pending with its cleared and set columns and the version advance,
// guarded by a finished state and the examined row snapshot (SR-5.3). pending
// is an immediate write (immediateStateSet, b.3ie): it reports at once.
var moveToPendingSQL = `UPDATE spawns
    SET ` + immediateStateSet + `,
        ` + moveToPendingEvidence + `,
        process_evidence          = NULL,
        pid                       = NULL,
        proc_starttime            = NULL,
        ended_at                  = NULL,
        liveness_unverified_since = NULL,
        liveness_note             = NULL,
        tmux_server_pid           = NULL,
        tmux_server_started       = NULL,
        tmux_server_starttime     = NULL,
        pane_id                   = NULL,
        pane_pid                  = NULL,
        pane_starttime            = NULL,
        end_reported_at           = NULL,
        codex_startup             = NULL,
        claude_capacity           = NULL,
        subagent_tracking         = ` + subagentTrackedColumnSQL + `,
        turn_starts               = 0,
        launch_started_at         = ?,
        launch_token              = ?,
        tmux_socket               = ?,
        parent_id                 = ?,
        launch_owner_pid          = ?,
        launch_owner_starttime    = ?,
        launch_owner_pidns        = ?,
        ` + rowVersionAdvance + `
  WHERE instance_id = ? AND ` + finishedStateGuardSQL + ` AND ` + snapshotMatchSQL

// MoveToPending is resume's move of a finished row to pending, the write that
// begins its launch (SR-8.3), with a backstop close of the row's open
// permission requests (b.146 rule 12) and the close of the row's running subagent
// entries and claimable launches (SR-8.1) in the same transaction, all or
// nothing. The transaction is begun with BEGIN IMMEDIATE (inImmediateTx,
// waiting the store's busy timeout for the write lock).
// After the target CAS matches, another live row recording its session causes
// SessionInUseError and rolls back the whole claim. Pending rows count; session
// history does not. The write lock serializes concurrent guarded resumes.
// It also stages a busy-send candidate Launch in that transaction, retaining
// the published coverage/conversation until successful creation. See
// RecordLaunchIdentity and PublishBusySendLaunch for publication.
// A Switching Resume copies the published conversation's Notes to its fresh
// candidate in this same transaction; other resumes write no Notes.
//
// The move is one conditional statement (SR-5.6) that applies only while the
// row is ended or missing and its row snapshot equals examined, compared on
// the values exactly as stored (SR-5.3). In that statement it sets state
// pending as an immediate write (settled_state pending, state_changed_ms the
// statement's clock; b.3ie: a caller that has just resumed never reads the
// row ended for the settle time); clears pid, proc_starttime, ended_at, liveness_unverified_since,
// liveness_note, end_reported_at and the six server and pane identity columns;
// sets launch_started_at to launchStartedAtMillis (the caller's clock; the store
// reads none), launch_token to token, tmux_socket to socket, parent_id to
// parentID and the three launch-owner columns to owner (the resume records
// itself as the owner of the launch it begins, b.kdf), each zero value
// written as NULL; records the resume command's admission as the state record
// (pending, caller_command, for the row's life and the new token) and clears
// the earlier launch's process record; and advances row_version by one. Every other column
// (session_id, jsonl_path, life_number, no_pre_trust, started_at,
// last_seen_at, agent and the request fields) is unchanged, and session_history
// is not touched. It also sets subagent_tracking, the flag of the launch it
// begins (SR-9; subagentTrackedColumnSQL, no parameter): from the row's own
// agent, which the move keeps, 1 for claude and 0 for codex or cursor, over whatever the
// row held, and resets turn_starts, the Turn Start counter, to 0 for the
// Launch it begins. The statement itself touches no subagent entry; the close below does.
//
// The close (closeOrphanedRequests, as the ended transition's): every request
// of the row that still awaits an answer gets closed_at, an undecided one
// also denied with decision_reason ended, a decided one whose relay hook has
// not acked keeps its verdict. The ended transition and find-missing's mark
// already close a finished row's requests, so this finds one only on a row
// that finished before they did (an earlier release, or any path that missed
// them): no request of the row's earlier launch awaits an answer in the life
// the resume begins. On a non-Cursor row every request not yet proven gone
// is proven gone, agent_gone (b.146 step 2c), so none of the earlier
// launch's holds plain send-keys in the new one. A Cursor request gets no
// proof; one of the earlier launch stops holding (PermissionRow.HoldsDialog)
// once the move writes the new launch token. After the commit it emits one
// ad.row_mutation.committed (writer resume, decision_reason ended) per
// request it denied, in request-id order, fail-open; nothing else.
//
// The subagent close (closeSubagentsAgentGone, SR-8.1), only when the move
// applied: every running subagent entry of the row, of any launch, turns lost
// with close_reason agent_gone and every claimable launch of the row is deleted,
// whatever the row's subagent_tracking flag, so no record of the earlier launch
// reads running in the launch the move begins (a SubagentStart reopens one in
// the new launch). Its instant is launchStartedAtMillis, the new launch's
// launch_started_at the move writes: lost_at and activity_at equal it and the
// store reads no clock for the close (SR-3.5). The request close above keeps its
// own store-clock closed_at, unchanged. A non-positive launchStartedAtMillis is
// refused by the close, so a move that applied with it fails whole. A move that
// did not apply closes nothing.
//
// It returns CondApplied with movedVersion, the version the write produced
// (examined.RowVersion + 1), which the restore's condition takes; CondChanged
// when the row exists but is live, pending or differs from examined; CondAbsent
// when no row has the id. Neither writes anything and both return movedVersion
// 0. A store failure, a foreign-key failure on a parentID that names no row
// included, returns a wrapped error with a zero CondResult and writes nothing,
// the row, its requests, its entries and its claimable launches as they were
// (SR-5.8).
func (s *Store) MoveToPending(instanceID string, examined RowSnapshot, launchStartedAtMillis int64, token, socket, parentID string, owner LaunchOwner) (res CondResult, movedVersion int64, err error) {
	return s.MoveToPendingWithDefaults(instanceID, examined, launchStartedAtMillis, token, socket, parentID, owner, BusySendDefaultsChoice{})
}

// MoveToPendingWithDefaults is MoveToPending for a resume that overrides
// Agent Defaults or confirm_from_transcripts: the move stages defaults on its
// candidate Launch (busy_send_launches.override_*), and only that Launch's
// publication applies them to the published conversation; a failed, uncertain
// or replaced candidate leaves the published values as they are (SR-1.4,
// SR-6.3). An empty choice is MoveToPending exactly.
func (s *Store) MoveToPendingWithDefaults(instanceID string, examined RowSnapshot, launchStartedAtMillis int64, token, socket, parentID string, owner LaunchOwner, defaults BusySendDefaultsChoice) (res CondResult, movedVersion int64, err error) {
	return s.MoveToPendingWithExit(instanceID, examined, launchStartedAtMillis, token, socket, parentID, owner, defaults, nil)
}

// MoveToPendingWithExit is MoveToPendingWithDefaults with exit, the positive
// exit evidence a resume of a covered conversation needs (SR-6.1, SR-6.2;
// M1's Resume): every owned process of the conversation's Launches judged
// gone by identity. In the move's own transaction, before the move clears the
// row's recorded identities, the evidence is validated against the scope read
// under the write lock (prepareBusySendExit); then the staging records the
// current Launch's End if it is not yet recorded and applies its Exit
// (stageBusySendLaunch). An uncovered conversation needs none and ignores it.
// A covered one with no or stale evidence writes nothing and returns an error
// holding ErrBusySendExitNotEstablished.
func (s *Store) MoveToPendingWithExit(instanceID string, examined RowSnapshot, launchStartedAtMillis int64, token, socket, parentID string, owner LaunchOwner, defaults BusySendDefaultsChoice, exit *BusySendExitEvidence) (res CondResult, movedVersion int64, err error) {
	return s.MoveToPendingWithLaunch(instanceID, examined, launchStartedAtMillis, token, socket, parentID, owner, BusySendResumeLaunch{Defaults: defaults}, exit)
}

// MoveToPendingWithLaunch is MoveToPendingWithExit with the busy-send Launch
// the move stages (BusySendResumeLaunch): a Claude resume passes the coverage
// its Delivery Setting gives, which the staging records rather than one
// computed from the agent (b.7ff SR-4.2), and on a Switching Resume a fresh
// candidate conversation (SR-5.2). The exit evidence is validated, and the
// earlier Launch's End and Exit applied, before the candidate exists, whether
// or not the switch drops coverage. After staging, a Switching Resume copies
// any published Notes to its candidate through the shared Notes writer,
// including pruning, under this transaction's write lock (b.oxn SR-2.4).
// A copy failure rolls back the entire move; an absent Notes table or record
// causes no write or table creation. The copy adds no trail event.
// An invalid Coverage is refused before
// anything is written. A launch with no Coverage is MoveToPendingWithExit
// exactly.
func (s *Store) MoveToPendingWithLaunch(instanceID string, examined RowSnapshot, launchStartedAtMillis int64, token, socket, parentID string, owner LaunchOwner, launch BusySendResumeLaunch, exit *BusySendExitEvidence) (res CondResult, movedVersion int64, err error) {
	return s.MoveToPendingFrom(instanceID, examined, launchStartedAtMillis, token, socket, parentID, owner, launch, exit, nil)
}

// MoveToPendingFrom makes the same claim as MoveToPendingWithLaunch. With
// a non-nil source it adopts that row's current session after the Target CAS
// and before the holder check. Only the Target stages a Launch. All resumes
// must share this transaction so ordinary and adopting claims serialize.
func (s *Store) MoveToPendingFrom(instanceID string, examined RowSnapshot, launchStartedAtMillis int64, token, socket, parentID string, owner LaunchOwner, launch BusySendResumeLaunch, exit *BusySendExitEvidence, source *ResumeSource) (res CondResult, movedVersion int64, err error) {
	const errPrefix = "store: move to pending"
	if err := launch.validate(); err != nil {
		return 0, 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	_, evidenceArgs := moveToPendingEvidenceArgs(token)
	args := append(immediateStateArgs(StatePending), evidenceArgs...)
	args = append(args,
		positiveInt64Arg(launchStartedAtMillis),
		nullableStringArg(token), nullableStringArg(socket),
		nullableStringArg(parentID),
	)
	args = append(args, launchOwnerArgs(owner)...)
	args = append(args, instanceID)
	args = append(args, finishedStateGuardArgs()...)
	args = append(args, snapshotMatchArgs(examined)...)
	var (
		moved  bool
		closed []closedRequest
	)
	err = s.inImmediateTx(instanceID, func(ctx context.Context, conn *sql.Conn) error {
		scope, err := s.prepareBusySendExitIfFinished(ctx, conn, instanceID, examined, exit)
		if err != nil {
			return err
		}
		r, err := conn.ExecContext(ctx, moveToPendingSQL, args...)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return fmt.Errorf("rows affected: %w", err)
		}
		if n == 0 {
			return errFamilyWriteNotApplied
		}
		sessionID := examined.SessionID
		if source != nil {
			if err := s.adoptResumeSession(ctx, conn, instanceID, sessionID, *source); err != nil {
				return err
			}
			sessionID = source.Snapshot.SessionID
		}
		// Check the session this launch will use under the write lock so
		// another pending resume claim also counts as live.
		holder, err := findLiveSessionHolder(ctx, conn, instanceID, sessionID)
		if err != nil {
			return err
		}
		if holder != nil {
			return &SessionInUseError{SessionID: sessionID, Holder: *holder}
		}
		moved = true
		if err := s.stageBusySendLaunch(ctx, conn, instanceID, BusySendLaunchResume, launch.Coverage, launch.Defaults, scope, launchStartedAtMillis); err != nil {
			return err
		}
		if err := s.copyNotesForSwitchingResume(ctx, conn, instanceID); err != nil {
			return err
		}
		closed, err = closeOrphanedRequests(ctx, conn, instanceID, DecisionReasonEnded, storeNowMillis())
		if err != nil {
			return fmt.Errorf("close permission requests: %w", err)
		}
		return closeSubagentsAgentGone(connQuerier{ctx: ctx, conn: conn}, instanceID, launchStartedAtMillis)
	})
	if errors.Is(err, errFamilyWriteNotApplied) {
		err = nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	if !moved {
		// Nothing was written: the guarded statement matched no row.
		res, err = s.condNotApplied(instanceID, errPrefix)
		return res, 0, err
	}
	for _, c := range closed {
		c.emitDeny(instanceID, DecisionReasonEnded, WriterProcessResume)
	}
	// The condition pinned row_version to examined.RowVersion and the
	// statement advanced it by exactly one.
	return CondApplied, examined.RowVersion + 1, nil
}

// adoptResumeSession runs after the Target CAS. Its session write belongs
// to that same move and must not advance the version a second time.
func (s *Store) adoptResumeSession(ctx context.Context, conn *sql.Conn, target, outgoing string, source ResumeSource) error {
	// Check the snapshot independently. The shared exit gate deliberately
	// returns nil when its row no longer matches.
	var holds bool
	args := append([]any{source.InstanceID}, snapshotMatchArgs(source.Snapshot)...)
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM spawns
		WHERE instance_id = ? AND `+snapshotMatchSQL+`)`, args...).Scan(&holds); err != nil {
		return err
	}
	if !holds {
		return ErrResumeFromChanged
	}
	// Validate only. Applying the returned scope would change Source custody.
	_, err := s.prepareBusySendExitIfFinished(ctx, conn, source.InstanceID, source.Snapshot, source.Exit)
	if errors.Is(err, ErrBusySendExitNotEstablished) {
		return ErrResumeFromChanged
	}
	if err != nil {
		return err
	}
	adopted := source.Snapshot.SessionID
	if adopted == "" || source.JSONLPath == "" {
		return errors.New("resume source requires a session and resolved transcript")
	}
	if outgoing != "" && outgoing != adopted {
		var path string
		var life int64
		if err := conn.QueryRowContext(ctx, `SELECT COALESCE(jsonl_path, ''), COALESCE(life_number, 0)
			FROM spawns WHERE instance_id = ?`, target).Scan(&path, &life); err != nil {
			return err
		}
		if err := upsertSessionHistoryEntry(connQuerier{ctx, conn}, target, outgoing, path, life); err != nil {
			return fmt.Errorf("archive previous session: %w", err)
		}
	}
	r, err := conn.ExecContext(ctx, `UPDATE spawns SET session_id = ?, jsonl_path = ? WHERE instance_id = ?`,
		adopted, source.JSONLPath, target)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errors.New("resume session update did not apply")
	}
	return nil
}

// restoreAfterFailedResumeSQL is RestoreAfterFailedResume's one statement
// (SR-8.5, SR-5.6): what the move cleared or overwrote, written back, the
// launch start cleared and the version advanced, guarded by pending and the
// move's version. The prior state is an immediate write (immediateStateSet,
// b.3ie): it reports at once, never the move's pending for the settle time.
var restoreAfterFailedResumeSQL = immediateStateSet + `,
        ` + restoredStateEvidence + `,
        process_evidence          = ?,
        ended_at                  = ?,
        pid                       = ?,
        proc_starttime            = ?,
        liveness_unverified_since = ?,
        liveness_note             = ?,
        launch_token              = ?,
        tmux_socket               = ?,
        tmux_server_pid           = ?,
        tmux_server_started       = ?,
        tmux_server_starttime     = ?,
        pane_id                   = ?,
        pane_pid                  = ?,
        pane_starttime            = ?,
        end_reported_at           = ?,
        subagent_tracking         = ?,
        turn_starts               = ?,
        ` + launchStartClear + `,
        ` + rowVersionAdvance + `
  WHERE instance_id = ? AND state = ? AND row_version = ?`

// RestoreAfterFailedResume undoes resume's move after a launch that failed
// other than by a timeout (SR-8.5). It is one conditional statement (SR-5.6)
// that applies only while the row is pending with row_version equal to
// movedVersion, the version MoveToPending produced. In that statement it sets
// state to prior.State as an immediate write (settled_state prior.State,
// state_changed_ms the statement's clock; b.3ie); writes ended_at, pid, proc_starttime,
// liveness_unverified_since, liveness_note, end_reported_at and
// subagent_tracking (1 for prior.SubagentTracking true, else 0; the earlier
// launch's flag, SR-9) and turn_starts (the earlier Launch's Turn Start
// counter) from prior, and
// launch_token, tmux_socket and the six server and pane identity columns from
// prior.Identity, each zero value as NULL; writes back prior.ProcessEvidence
// and prior.StateEvidence, the latter rebound to the restore's raw-state
// interval (restoredStateEvidenceSet; NULL when none applied); sets
// launch_started_at to NULL; and advances row_version by one. The texts are bound as the stored text they
// were read as, never parsed or re-formatted (SR-5.3), so ended_at and
// liveness_unverified_since read back byte for byte. Every other column is
// unchanged except for Resume From, which restores session_id and jsonl_path
// from prior.Session. The restored current session hides its archive from
// visible history again. parent_id keeps the move's value (RR5b T-h), and
// life_number, no_pre_trust, started_at,
// last_seen_at and the request fields are untouched. It never touches
// session_history or permission_requests and emits no trail event. It closes
// no subagent entry and deletes no claimable launch (SR-8.1): the move already
// closed the earlier launch's running entries, a failed launch's own hooks never
// reached a row with no pane, and the earlier launch becoming current again
// does not reopen a closed entry (only a SubagentStart does).
//
// A stored launch_token that was not well formed was read as "" (SR-5.5), so
// the restore writes NULL for it: the row then has no current label, which
// SR-5.5 accepts for a value only a hand edit can store.
//
// A prior.State other than ended or missing is a caller error: an error is
// returned and nothing is written. Otherwise it returns CondApplied when the
// write applied; CondChanged when the row exists but is no longer pending at
// movedVersion (another write came first; no hook can while the row records
// no pane, and the move cleared it, SR-22.9); CondAbsent when no row
// has the id. A store failure returns a wrapped error with a zero CondResult,
// and the row stays as the move left it (SR-5.8).
// In the same transaction an applied restore marks only its busy-send
// candidate failed (creation_failed), abandoning a Switching Resume's
// candidate conversation with it. The published conversation, its coverage,
// Messages and Agent Defaults never changed (b.7ff SR-5.2).
func (s *Store) RestoreAfterFailedResume(instanceID string, movedVersion int64, prior ResumePrior) (CondResult, error) {
	const errPrefix = "store: restore after failed resume"
	if prior.State != StateEnded && prior.State != StateMissing {
		return 0, fmt.Errorf("%s: prior state %q is not %s or %s", errPrefix, prior.State, StateEnded, StateMissing)
	}
	id := prior.Identity
	_, evidenceArgs := restoredStateEvidenceSet(prior.StateEvidence, prior.State)
	query := "UPDATE spawns SET "
	var args []any
	if pair := prior.Session; pair != nil {
		query += "session_id = ?, jsonl_path = ?, "
		args = append(args, nullableStringArg(pair.SessionID), nullableStringArg(pair.JSONLPath))
	}
	args = append(args, immediateStateArgs(prior.State)...)
	args = append(args, evidenceArgs...)
	args = append(args, nullableStringArg(prior.ProcessEvidence),
		nullableStringArg(prior.EndedAtText),
		positiveIntArg(prior.PID),
		nullableStringArg(prior.ProcStarttime),
		nullableStringArg(prior.LivenessUnverifiedSince),
		nullableStringArg(prior.LivenessNote),
		nullableStringArg(id.Token), nullableStringArg(id.Socket),
		positiveIntArg(id.ServerPID), positiveInt64Arg(id.ServerStart),
		nullableStringArg(id.ServerStarttime), nullableStringArg(id.PaneID),
		positiveIntArg(id.PanePID), nullableStringArg(id.PaneStarttime),
		positiveInt64Arg(prior.EndReportedAtMillis),
		boolInt(prior.SubagentTracking),
		prior.TurnStarts,
		instanceID, StatePending, movedVersion,
	)
	r, err := s.execBusySendRestore(instanceID, query+restoreAfterFailedResumeSQL, args...)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("%s rows affected: %w", errPrefix, err)
	}
	if n > 0 {
		return CondApplied, nil
	}
	return s.condNotApplied(instanceID, errPrefix)
}
