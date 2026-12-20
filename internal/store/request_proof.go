package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// This file holds a hook's proof that permission requests' dialogs are gone
// (b.146 step 2c). agent-director's own records of a request (its relay
// hook's ack, a pane answer, record-pane-answer) say what agent-director did,
// not what the agent shows; only the agent's own hooks, or the end of its
// agent, prove the dialog gone. Until then the request holds plain send-keys
// to its Spawn, and, while it awaits an answer and meets holdsRowSQL's owner
// rule, its Spawn's row (the writes and reads holdsRowSQL lists). The third proof,
// agent_gone, is written by the close of a Spawn's requests
// (closeOrphanedRequests).

// RequestProof is what one hook of a Spawn's agent proves gone (b.146 step
// 2c).
type RequestProof struct {
	// How is ProvenGoneToolRan (a Claude PostToolUse or PostToolUseFailure:
	// the requests carrying ToolUseID; never written for a Codex row, whose
	// requests carry no tool_use_id, and never matching a Claude request,
	// whose PermissionRequest carries none either; b.wbs) or
	// ProvenGoneTurnEnd (with no AgentID, the main agent's Stop or idle-prompt
	// Notification, or a Codex main-agent Interrupt: every durably eligible
	// request recorded before RecordedBefore; with one, a Claude subagent's
	// SubagentStop: that subagent's requests recorded before RecordedBefore).
	How string
	// ToolUseID is, for ProvenGoneToolRan, the hook's tool_use_id.
	ToolUseID string
	// AgentID is, for ProvenGoneTurnEnd, the subagent whose turn ended (the
	// SubagentStop's agent_id; b.wbs); "" is the main agent's turn end.
	AgentID string
	// RecordedBefore is, for ProvenGoneTurnEnd, the instant the hook started
	// (the hook package's HandleConfig.Start, read first thing in the hook
	// process): precise admissions must precede its millisecond; requests
	// without admission time retain the whole-second created_at cut.
	// It is required for ProvenGoneTurnEnd
	// (ProveRequestsGone returns errTurnEndNoStart when it is zero) and
	// unused for ProvenGoneToolRan.
	RecordedBefore time.Time
	// At is the hook's clock reading, recorded as proven_gone_at; the zero
	// time reads time.Now.
	At time.Time
}

// errUnknownProof is ProveRequestsGone's error for a RequestProof whose How
// is neither ProvenGoneToolRan nor ProvenGoneTurnEnd.
var errUnknownProof = errors.New("store: prove requests gone: unknown proof")

// errTurnEndNoStart is ProveRequestsGone's error for a ProvenGoneTurnEnd
// proof with no RecordedBefore: without the hook's start it cannot tell the
// requests its turn end covers from a later turn's (b.omt), so it proves
// nothing.
var errTurnEndNoStart = errors.New("store: prove requests gone: turn_end proof without the hook's start")

// match returns the WHERE fragment, on a permission_requests row named pr,
// that selects the requests p proves gone, with its arguments; ok is false
// when p proves nothing (a tool_ran proof with no tool_use_id).
//
// A turn_end proof uses the precise admitted_at written by each insert, with
// the legacy created_at fallback only for NULL admissions (turnEndCut). A
// subagent's turn end (p.AgentID) matches that agent's requests instead of the
// main agent's eligible ones: a subagent's request is never eligible.
func (p RequestProof) match() (frag string, args []any, ok bool, err error) {
	switch p.How {
	case ProvenGoneToolRan:
		if p.ToolUseID == "" {
			return "", nil, false, nil
		}
		return `pr.tool_use_id = ?`, []any{p.ToolUseID}, true, nil
	case ProvenGoneTurnEnd:
		cut, cutArgs, err := p.turnEndCut("pr.created_at", "pr.admitted_at")
		if err != nil {
			return "", nil, false, err
		}
		if p.AgentID != "" {
			return `pr.agent_id = ? AND ` + cut, append([]any{p.AgentID}, cutArgs...), true, nil
		}
		return `pr.main_turn_end_eligible = 1 AND pr.agent_id IS NULL AND ` + cut, cutArgs, true, nil
	}
	return "", nil, false, fmt.Errorf("%w %q", errUnknownProof, p.How)
}

// turnEndCut owns the time cut for relay request proof and relay-off deletion.
// Both sources MUST reuse it and retain the fragment in the pre-write read
// and guarded write. insertMsSQL supplies integer epoch milliseconds, or NULL
// when precision is absent; only NULL falls back to the UTC whole-second
// created_at cut. Equal milliseconds remain unproven (b.n2z).
//
// Ordering assumes a common nondecreasing wall clock across hook processes
// and SQLite: a backwards step can make a later insert appear earlier. The
// hook's start, never the later proof clock, is the bound. SQL expressions are
// internal, never hook input; eligibility stays with each source. A zero start
// is an error, never an unbounded proof.
func (p RequestProof) turnEndCut(createdAtColumn, insertMsSQL string) (string, []any, error) {
	if p.RecordedBefore.IsZero() {
		return "", nil, errTurnEndNoStart
	}
	return `COALESCE(` + insertMsSQL + ` < ?, ` + createdAtColumn + ` < ?)`,
		[]any{p.RecordedBefore.UnixMilli(), storeTimestamp(p.RecordedBefore)}, nil
}

// readProofIDCut owns the second cut for both proof sources. It MUST run before
// taking a write lock: read the newest matching id, then return the same match
// with that ceiling for the later UPDATE/DELETE. No match means no write.
// Callers supply source-specific SQL (not input-derived identifiers), including
// turnEndCut where needed, and add their own write-time hook gate. q may be a
// connection in a read transaction, but never one already holding a write lock.
func readProofIDCut(ctx context.Context, q contextExecer, from, idColumn, where string, args []any) (string, []any, bool, error) {
	var newest sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT MAX(`+idColumn+`) FROM `+from+` WHERE `+where, args...).Scan(&newest); err != nil {
		return "", nil, false, err
	}
	if !newest.Valid {
		return "", nil, false, nil
	}
	return where + ` AND ` + idColumn + ` <= ?`, append(args, newest.Int64), true, nil
}

// ProveRequestsGone records proof on instanceID's permission requests (b.146
// step 2c): proven_gone_at proof.At and proven_gone_how proof.How on every
// request not yet proven gone that proof covers:
//
//   - ProvenGoneToolRan: the requests whose tool_use_id is proof.ToolUseID
//     (the tool ran, so its dialog was answered and is gone), whether or not
//     agent-director's records say they were answered, and whatever their
//     agent_id. An empty ToolUseID proves nothing.
//   - ProvenGoneTurnEnd with no AgentID (the main agent's turn end): requests
//     with MainTurnEndEligible set and no child identity, written before this
//     hook started. Legacy non-Cursor main requests preserve their
//     eligibility. Cursor unknown origin and child requests remain ineligible
//     even without an AgentID: missing identity is no proof of main origin,
//     and background work can outlive the main turn. A Cursor request's
//     turn_end comes from its gateway instead, at the prompt turn's
//     completion (ProveCursorTurnEnded).
//   - ProvenGoneTurnEnd with an AgentID (a Claude subagent's SubagentStop;
//     b.wbs): the requests carrying that agent_id, written before this hook
//     started, allowed, denied or unanswered: a subagent whose turn has ended
//     shows no dialog of its own. Another agent's request and the main
//     agent's are untouched. It proves nothing on a Cursor row: no Cursor
//     hook reports a child's turn end, and a Cursor child request stays held
//     like an unknown-origin one.
//
// "Written before this hook started" is two cuts, both in the read and in
// the write. The first is the hook's start (proof.RecordedBefore): only a
// precise admission before the hook's start millisecond is covered; NULL
// admissions retain the whole-second created_at cut (turnEndCut). A hook can
// run late: an idle-prompt
// Notification whose read lands after the next turn's PermissionRequest
// would otherwise prove that request gone while its dialog is up, and, as a
// request proven gone holds no working transition (holdsRowSQL), a
// subagent's working hook would then move the row to working with the
// dialog on screen. The second is the newest such request id, taken by one
// read before the write waits for the lock; the write then covers no request
// with a higher id, so a request recorded while this hook waits for the
// write lock (a later turn's) is not proven by it. A turn_end proof with no
// RecordedBefore is an error (errTurnEndNoStart) and proves nothing.
//
// The write is one statement, gated as every hook write is (SR-22.9;
// hookGateSQL on the Spawn's row in its own WHERE): a hook whose parent is not
// the row's recorded pane process proves nothing. It waits for the write lock
// as every hook write does (the store's busy timeout), and writes nothing when
// the read found no such request. It returns how many requests it proved. It
// emits no trail event: the hook's ad.hook.fired records the hook.
func (s *Store) ProveRequestsGone(instanceID string, gate HookGate, proof RequestProof) (int64, error) {
	const errPrefix = "store: prove requests gone"
	frag, matchArgs, ok, err := proof.match()
	if err != nil || !ok {
		return 0, err
	}
	// Cursor tool execution requires validated ACP output and exact request
	// authority through ProveCursorToolRan, never a generic hook tool id; and
	// a subagent's turn end is Claude's alone (b.wbs).
	notCursor := ""
	if proof.How == ProvenGoneToolRan || proof.AgentID != "" {
		notCursor = "agent IS NOT 'cursor' AND "
	}
	where := `pr.instance_id = ? AND pr.proven_gone_at IS NULL AND ` + frag
	cut, cutArgs, found, err := readProofIDCut(context.Background(), s.db, "permission_requests pr", "pr.request_id", where, append([]any{instanceID}, matchArgs...))
	if err != nil {
		return 0, fmt.Errorf("%s: read: %w", errPrefix, err)
	}
	if !found {
		return 0, nil
	}
	at := proof.At
	if at.IsZero() {
		at = time.Now()
	}
	write := `UPDATE permission_requests AS pr
	    SET proven_gone_at = ?, proven_gone_how = ?
	  WHERE ` + cut + `
	    AND EXISTS (SELECT 1 FROM spawns WHERE instance_id = ? AND ` + notCursor + hookGateSQL + `)`
	args := append([]any{millisArg(at), proof.How}, cutArgs...)
	args = append(args, instanceID)
	args = append(args, hookGateArgs(gate)...)
	var res sql.Result
	if gate.ClaudeEnd != nil && proof.How == ProvenGoneTurnEnd && proof.AgentID == "" {
		s.beforeClaudeEndEffect(gate, "proof")
		err = s.inWriteTx(DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
			current, err := claudeEndCurrent(ctx, conn, instanceID, gate)
			if err != nil || !current {
				return err
			}
			res, err = conn.ExecContext(ctx, write, args...)
			return err
		})
	} else {
		res, err = s.execAutocommit(context.Background(), "ProveRequestsGone", write, args...)
	}
	if err != nil {
		return 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	if res == nil {
		return 0, nil
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("%s rows affected: %w", errPrefix, err)
	}
	return n, nil
}
