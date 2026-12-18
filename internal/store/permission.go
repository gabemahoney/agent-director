package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/gabemahoney/agent-director/internal/trail"
)

// Canonical decision_reason values per SR-1.3. A single source of truth so
// all callers (relay timeout, find-missing reconciler, operator verb, the
// close of an ended Spawn's requests) use the exact string the schema
// expects.
//
// DecisionReasonFindMissing and DecisionReasonEnded are the deny a close
// writes on a request that was still undecided when its asking agent was
// gone (b.146 rule 12; closeOrphanedRequests): find-missing's mark of a
// missing Spawn, and the terminal SessionEnd's move to ended (or, as a
// backstop, resume's move of a finished Spawn to pending). Neither is a
// verdict a caller or a relay hook chose (PermissionRow.CloseDenied).
const (
	DecisionReasonOperator    = "operator"
	DecisionReasonTimeout     = "timeout"
	DecisionReasonFindMissing = "find_missing"
	DecisionReasonEnded       = "ended"
)

// The decision_reason values of a request closed at the pane (b.146 step 2b),
// each recorded with its pane_answer: a pane answer through send-keys
// (DecisionReasonPane, pane_answer sent, decision its claimed verdict), a
// caller's record of an answer made outside agent-director
// (DecisionReasonPaneOutside, pane_answer outside, decision the claim or NULL
// for unknown), and the PostToolUse close or validated Cursor execution proof
// (DecisionReasonToolRan, pane_answer tool_ran, decision allow; the PostToolUse
// close matches no Claude or Codex request, which carries no tool_use_id;
// b.wbs). Each verdict is a claim or an inference, never a reading of Claude
// Code's screen.
const (
	DecisionReasonPane        = "pane"
	DecisionReasonPaneOutside = "pane_outside"
	DecisionReasonToolRan     = "tool_ran"
)

// WriterProcess constants identify which process path wrote a
// permission_requests row. Passed to UpsertOpenPermissionRequest and
// DecidePermissionRequest so ad.row_mutation.committed events carry a
// first-class discriminator. The closed set is:
//
//   - WriterProcessHook              — the hook verb's relay path, the
//     PostToolUse close of a request whose tool ran (b.146 rule 13; it
//     matches no Claude or Codex request, b.wbs), and the terminal
//     SessionEnd's close of its Spawn's requests (b.146 rule 12)
//   - WriterProcessCursorHost        — the Cursor gateway's request admission,
//     timeout decision, native answer claim and correlated execution proof
//   - WriterProcessDecide            — the decide verb
//   - WriterProcessFindMissing       — the find-missing reconciler
//   - WriterProcessSendKeys          — send-keys' pane answer (b.146 rule 8)
//   - WriterProcessRecordPaneAnswer  — the record-pane-answer verb (b.146
//     rule 13)
//   - WriterProcessResume            — resume's move to pending, closing a
//     request an earlier release left open on the finished Spawn (b.146
//     rule 12)
//
// New writers must extend this set deliberately rather than inventing
// ad-hoc strings.
const (
	WriterProcessHook             = "hook"
	WriterProcessCursorHost       = "cursor_host"
	WriterProcessDecide           = "decide"
	WriterProcessFindMissing      = "find_missing"
	WriterProcessSendKeys         = "send_keys"
	WriterProcessRecordPaneAnswer = "record_pane_answer"
	WriterProcessResume           = "resume"
)

// ErrNoOpenPermissionRequest is returned by decide() when no row
// exists in permission_requests for the given (instance_id, request_token)
// pair; when the request is closed (its Spawn is ended or missing, or a close
// of its requests, find-missing's mark or its Spawn's end, closed it before
// its relay hook acked a verdict recorded on it; b.146 rule 12); or when a
// request recorded before schema v7
// is still open past its relay window but the Spawn is not shown to be
// sitting on it alone (pkg/api's decide, b.t6e). SRD §6.2: typically means
// the Spawn isn't currently sitting on a PermissionRequest hook (or one was
// already decided).
var ErrNoOpenPermissionRequest = errors.New("ErrNoOpenPermissionRequest")

// ErrAlreadyDecided is returned by decide() when a row exists but
// its decision column is already non-NULL. SRD §6.2: first decide
// wins; subsequent calls report this so the caller knows their write
// was not applied. The relay hook's fail-closed deny at its timeout
// (DecisionReasonTimeout) is a first decide too. It is also returned when a
// completed pane answer closed the request (pane_answer sent, outside or
// tool_ran; b.146 step 2b), decision set or not (an outside record claiming
// unknown leaves it NULL).
var ErrAlreadyDecided = errors.New("ErrAlreadyDecided")

// ErrRequestTokenCollision is returned by UpsertOpenPermissionRequest when a
// row with the same (instance_id, request_token) pair already exists.
// Callers detect it with errors.Is; the underlying UNIQUE constraint row is
// unmodified.
var ErrRequestTokenCollision = errors.New("ErrRequestTokenCollision")

// ErrPermissionRequestNotFound is returned by GetPermissionRequestByToken when
// no permission_requests row exists for the supplied request_token. Per SR-3.5
// the lookup is token-only (no instance_id filter); per SR-7.4 callers detect
// this sentinel with errors.Is and translate it into the verb-layer
// "not found" response. sql.ErrNoRows must not leak across this boundary.
var ErrPermissionRequestNotFound = errors.New("ErrPermissionRequestNotFound")

// ErrAmbiguousRequest is returned by DecidePermissionRequest when requestToken
// is empty and more than one open row exists for the Spawn. Defense-in-depth
// per SR-6.6; the primary fail-closed boundary is the verb-layer check in
// Task E.
var ErrAmbiguousRequest = errors.New("ErrAmbiguousRequest")

// The pane_answer values (schema v7; b.146 step 2b). PaneAnswerNone is the
// column default: no pane answer recorded through agent-director.
// PaneAnswerIntent is a pane answer through send-keys begun whose key may or
// may not have been typed. Either still leaves a request awaiting an answer.
// The other three close it: PaneAnswerSent, the pane answer's key was sent
// or Cursor recorded a native choice (neither proves ACP delivery or receipt)
// (rule 8); PaneAnswerOutside, a caller recorded it answered outside
// agent-director (record-pane-answer, rule 13); PaneAnswerToolRan, the
// agent's PostToolUse or PostToolUseFailure carried the request's
// tool_use_id, or validated exact-request Cursor execution, so its tool ran
// (rule 13).
const (
	PaneAnswerNone    = "none"
	PaneAnswerIntent  = "intent"
	PaneAnswerSent    = "sent"
	PaneAnswerOutside = "outside"
	PaneAnswerToolRan = "tool_ran"
)

// The proven_gone_how values: how the agent, not
// agent-director's own records, proved a request's permission dialog gone.
// ProvenGoneToolRan: its tool ran, by the Cursor gateway's validated execution
// proof (ProveCursorToolRan) or a Claude PostToolUse or PostToolUseFailure
// carrying the request's tool_use_id, which no Claude or Codex request has
// (b.wbs), so in practice Cursor's only. ProvenGoneToolBatchEnd: a qualified
// main Claude batch resolved the matching request, including a denied call;
// owner, generation, admission/ID cuts and relay liveness are rechecked.
// ProvenGoneTurnEnd:
// the turn of the agent that asked ended after the request was written; the
// main agent's Stop or idle-prompt Notification, or a Codex main agent's
// Interrupt (Esc), or a verified Cursor main Stop/Interrupt, proves only a
// durably main-turn-eligible request; a Claude subagent's SubagentStop proves
// only that subagent's requests (b.wbs). Legacy non-Cursor main requests retain
// eligibility; Cursor unknown origin never acquires it from NULL agent_id.
// Every Cursor request of a prompt turn, answered or not, is proven gone by
// its gateway when that turn completes (ProveCursorTurnEnded; b.gwj, b.7qb),
// unless it is already proven or closed or awaits its deferred tool proof.
// ProvenGoneAgentGone: a close of its Spawn's
// requests (closeOrphanedRequests: find-missing's mark, the terminal
// SessionEnd, resume's backstop) ran while the request was not yet proven, or
// the v6 → v7 migration found its row already ended or missing
// (migrateV6toV7's backfill). A relay hook's ack, a pane answer and
// record-pane-answer prove nothing.
const (
	// ProvenGoneToolBatchEnd is a qualified main Claude batch's resolution,
	// including denied calls. It establishes neither execution nor an answer.
	ProvenGoneToolBatchEnd = "tool_batch_end"
	ProvenGoneToolRan      = "tool_ran"
	ProvenGoneTurnEnd      = "turn_end"
	ProvenGoneAgentGone    = "agent_gone"
)

// PermissionRow is the materialized shape returned by GetPermissionRequest,
// GetPermissionRequestByToken, OpenPermissionRequestsForSpawn and
// PermissionRequestsForSpawn. Empty Decision / DecisionReason mean "not yet
// decided" (the column is NULL); the polling loop treats that as "keep
// waiting". A zero-value DecidedAt likewise means the underlying decided_at
// column is NULL (open row).
//
// The schema-v7 fields (b.146 step 2) follow. Zero values mean NULL.
type PermissionRow struct {
	RequestID      int64
	InstanceID     string
	RequestToken   string
	ToolName       string
	ToolInput      string
	Decision       string
	DecisionReason string
	DecidedAt      time.Time
	CreatedAt      time.Time

	// Hook is the relay hook that recorded the request, as it read itself at
	// its start (rule 14): hook_pid, hook_starttime, hook_pidns. It is zero
	// when the hook could not read its own identity, and a reader then cannot
	// tell whether the hook is gone.
	Hook ProcessIdentity
	// ToolUseID and AgentID are the hook input's tool_use_id and agent_id
	// ("" = none given).
	ToolUseID string
	AgentID   string
	// MainTurnEndEligible is durable proof authority, independent of AgentID.
	// Missing child identity alone never grants it to a Cursor request.
	MainTurnEndEligible bool
	// DeliveredAt is the relay's durable ack (rule 3): committed before any
	// reply enqueue/write. It is not agent receipt, execution or dialog proof.
	// Gateway-local Cursor relays have no Hook process identity and use finite
	// persisted SettledAt, never gateway process liveness.
	DeliveredAt time.Time
	// SettledAt is the hook's kill instant plus the reserve (rule 4): the
	// time a reader falls back to when it cannot check the hook process.
	// Zero on a request recorded before schema v7 (PreV7).
	SettledAt time.Time
	// HookGoneAt is when a reader first found the request fallen back.
	HookGoneAt time.Time
	// AttemptedDecision and AttemptedAt are the verdict a refused decide tried
	// to record, stored and shown, never acted on.
	AttemptedDecision string
	AttemptedAt       time.Time
	// PaneAnswer is pane_answer: PaneAnswerNone unless a pane answer was
	// recorded (b.146 step 2b). PaneAs is that answer's claimed verdict
	// (allow, deny, or unknown for a record-pane-answer that did not see it).
	// Public storage is not screen verification or proof; Cursor additionally
	// requires a sent claim to match the actual selected option verdict.
	// PaneSender is the process that sent a pane answer through send-keys, and
	// PaneIntentAt when that sender wrote its intent; both are zero once the
	// sender released the intent (its call ended without recording sent).
	PaneAnswer   string
	PaneAs       string
	PaneSender   ProcessIdentity
	PaneIntentAt time.Time
	// ClosedAt is when a close of its Spawn's requests closed the request
	// (b.146 rule 12; closeOrphanedRequests): it still awaited an answer when
	// its Spawn was marked missing (find-missing's mark) or ended (the
	// terminal SessionEnd), or when its finished Spawn was resumed (resume's
	// move to pending, for a request an earlier release left open). The close
	// denies such a request when it was undecided, with decision_reason
	// find_missing (the mark) or ended (the others), and keeps the verdict of
	// one that was decided but not acked. Zero when no close closed it.
	ClosedAt time.Time
	// ProvenGoneAt is when Claude Code proved the request's permission dialog
	// gone, and ProvenGoneHow how (ProvenGoneToolRan, ProvenGoneToolBatchEnd,
	// ProvenGoneTurnEnd or ProvenGoneAgentGone); zero and "" until then.
	ProvenGoneAt  time.Time
	ProvenGoneHow string

	// Report ownership and stable fallback clock; never command authority.
	// OwnerLaunchToken also ends a Cursor request's dialog hold once its launch
	// is replaced (HoldsDialog).
	OwnerLaunchToken     string
	OwnerPermissionEpoch int64
	AdmittedAt           time.Time
	FallbackAt           time.Time
	FallbackBasis        string

	// DecisionOrigin is persisted provenance, never inferred from reason.
	// ResponseState is a pre-emission claim/issue marker, not delivery proof.
	// Missing admission ownership is historical and grants no new response.
	DecisionOrigin        string
	ResponseState         string
	OwnerLifeNumber       int64 // -1 when historical ownership is unknown
	OwnerSessionID        string
	OwnerCursorConnection string
}

// ProvenGone reports whether Claude Code proved r's permission dialog gone
// (ProvenGoneAt set; b.146 step 2c). Until it does, r holds plain send-keys
// and pause (b.zdz) to its live Spawn, whatever agent-director's own records
// say of it.
func (r PermissionRow) ProvenGone() bool { return !r.ProvenGoneAt.IsZero() }

// HoldsDialog reports whether r holds its Spawn's dialog guards (plain
// send-keys, pause, Cursor prompt admission and queued-input dispatch) while
// agent and launchToken are the row's agent and current launch token: r is
// not proven gone and is not a request of an earlier Cursor launch
// (OfEarlierCursorLaunch). Every dialog guard must use it, or the shared
// cursorHoldsDialogForSQL rule for a verified Cursor row, so that no guard
// holds on a request another one passes. Family prompt reads use the same
// SQL rule with each owner's agent and current launch token.
func (r PermissionRow) HoldsDialog(agent, launchToken string) bool {
	return !r.ProvenGone() && !r.OfEarlierCursorLaunch(agent, launchToken)
}

// OfEarlierCursorLaunch reports whether r was admitted by a Cursor launch the
// row has since replaced: both launch tokens are known and differ. A
// replaced launch has no pane, gateway binding or ACP connection in the
// row's current launch, so it cannot show a dialog there: its hold ends
// without proving the request gone, and its proof fields stay as recorded.
// A failed resume that restores the old launch token makes the request hold
// again. An unknown owner (NULL, from before schema v14) keeps holding.
func (r PermissionRow) OfEarlierCursorLaunch(agent, launchToken string) bool {
	return agent == AgentCursor && launchToken != "" && r.OwnerLaunchToken != "" && r.OwnerLaunchToken != launchToken
}

// cursorHoldsDialogSQL is PermissionRow.HoldsDialog's WHERE fragment, on a
// permission_requests row named pr, with two placeholders, both the row's
// current launch token. It applies only to a row verified as Cursor's: it
// does not check the agent.
var cursorHoldsDialogSQL = cursorHoldsDialogForSQL("?")

// cursorHoldsDialogForSQL is the shared Cursor dialog rule for guards and
// Family prompt selection. It uses permission_requests alias pr and repeats
// launchTokenExpr at both token sites. The expression must be source-owned,
// never caller text, and must normalize an unknown token to the empty string.
// The caller verifies that the owner is Cursor; this fragment checks no agent.
func cursorHoldsDialogForSQL(launchTokenExpr string) string {
	return `pr.proven_gone_at IS NULL
    AND NOT (` + launchTokenExpr + ` <> '' AND COALESCE(pr.owner_launch_token, '') NOT IN ('', ` + launchTokenExpr + `))`
}

// PreV7 reports whether r was recorded before schema v7, by a relay hook that
// records no settle instant: its relay hook's identity and delivery are not
// on record, and readers judge it by its created_at and the relay window, as
// before (b.146 rule 5's compatibility clause).
func (r PermissionRow) PreV7() bool { return r.SettledAt.IsZero() }

// Closed reports whether a close of its Spawn's requests closed r (ClosedAt
// set): r no longer awaits an answer, whatever its decision and delivery.
func (r PermissionRow) Closed() bool { return !r.ClosedAt.IsZero() }

// CloseDenied reports whether r's verdict is the fail-closed deny a close
// wrote on it while it was undecided (decision_reason find_missing or ended;
// b.146 rule 12): no verdict a caller or a relay hook chose.
func (r PermissionRow) CloseDenied() bool {
	return r.DecisionReason == DecisionReasonFindMissing || r.DecisionReason == DecisionReasonEnded
}

// PaneAnswered reports whether a completed pane answer closed r (b.146 step
// 2b): pane_answer sent, outside or tool_ran. none, intent and the empty
// value of a row built in memory are not.
func (r PermissionRow) PaneAnswered() bool {
	switch r.PaneAnswer {
	case PaneAnswerSent, PaneAnswerOutside, PaneAnswerToolRan:
		return true
	}
	return false
}

// AwaitsAnswer reports whether r still awaits an answer, as awaitingAnswerSQL
// decides in a statement (b.146 rule 9): not closed with its Spawn (Closed),
// no completed pane answer, and, recorded from schema v7 on, not acked, or,
// recorded before v7, undecided.
func (r PermissionRow) AwaitsAnswer() bool {
	if r.Closed() || r.PaneAnswered() {
		return false
	}
	if r.PreV7() {
		return r.Decision == ""
	}
	return r.DeliveredAt.IsZero()
}

// awaitingAnswerSQL is the WHERE fragment, on a permission_requests row
// named pr, that holds while the request still awaits an answer (b.146
// rule 9): one that no close of its Spawn's requests has closed (closed_at
// NULL, rule 12), with no completed pane answer (pane_answer none or intent; b.146 step
// 2b), and that, recorded from schema v7 on, is not acked, or, recorded before
// v7 (no settled_at), is undecided. It has no placeholders. The writes a
// request holds off (the working hold, Cursor's Stop or Interrupt move to
// waiting, the idle-prompt Notification's move
// out of check_permission, a Cursor tool proof's move out of check_permission
// and find-missing's repair) and Cursor rotation's choice of state read
// holdsRowSQL instead, which also excludes proven-gone requests and obsolete
// Claude/Codex owners with a recorded session.
const awaitingAnswerSQL = `pr.closed_at IS NULL AND pr.pane_answer IN ('none', 'intent')
    AND CASE WHEN pr.settled_at IS NULL THEN pr.decision IS NULL
             ELSE pr.delivered_at IS NULL END`

// holdsRowSQL is the WHERE fragment, on a permission_requests row named pr,
// that holds while the request holds its Spawn's row: it still awaits an
// answer and is not proven gone. A Claude/Codex request with a nonempty owner
// session also needs the same launch, life and session (b.5td). Epoch changes
// alone never release this hold. Unknown owner sessions and other agents,
// including Cursor, keep the answer/proof rule. EXISTS/NOT EXISTS keep unknown
// agents and sessions from turning this condition into SQL NULL.
// Its readers: the working hold
// (holdWorkingTransition, through its read holdingRequestSQL, which picks the
// branch for a non-Cursor hook, and in a NOT EXISTS of the move's own UPDATE,
// applyWorkingWrite, so a request recorded after the read still holds the
// row; b.36h), whose UPDATE also carries a verified Cursor Stop or
// Interrupt's move to waiting; in a NOT EXISTS of their own statement, the
// idle-prompt Notification's move from check_permission to waiting
// (ApplyHookWaitingIfWorking), a Cursor tool proof's move from
// check_permission to working (proveCursorTool) and find-missing's repair of
// a stale check_permission row (repairCheckPermissionSQL); and Cursor
// rotation's read (RotateCursorSession), which picks check_permission or
// waiting for the state its transaction writes. Busy-send's issue facts also
// read it directly for the permission hold. All other readers above except
// holdingRequestSQL and the repair use noRequestHoldsRowSQL.
// Excluding an obsolete owner supplies no proof, closure or response authority;
// awaitingAnswerSQL and HoldsDialog retain their separate history/dialog rules.
// It has no placeholders and needs no outer spawns alias. Only the fixed
// request qualifier is adapted from the shared identity definition.
var holdsRowSQL = awaitingAnswerSQL + `
    AND pr.proven_gone_at IS NULL
    AND (NOT EXISTS (SELECT 1 FROM spawns AS owner
          WHERE owner.instance_id = pr.instance_id
          AND owner.agent IN ('claude', 'codex')
          AND NULLIF(pr.owner_session_id, '') IS NOT NULL)
         OR EXISTS (SELECT 1 FROM spawns AS owner
          WHERE ` + strings.ReplaceAll(permissionOwnerIdentitySQL, "permission_requests.", "pr.") + `))`

// permissionColumns is the one column list every read returning a
// PermissionRow selects from a permission_requests row named pr, in
// scanPermissionRow's order.
const permissionColumns = `pr.request_id, pr.instance_id, pr.tool_name, pr.tool_input,
       COALESCE(pr.decision, ''), COALESCE(pr.decision_reason, ''),
       pr.created_at, pr.request_token, pr.decided_at,
       COALESCE(pr.hook_pid, 0), COALESCE(pr.hook_starttime, ''), COALESCE(pr.hook_pidns, ''),
       COALESCE(pr.tool_use_id, ''), COALESCE(pr.agent_id, ''),
       pr.delivered_at, pr.settled_at, pr.hook_gone_at,
       COALESCE(pr.attempted_decision, ''), pr.attempted_at,
       pr.pane_answer, COALESCE(pr.pane_as, ''),
       COALESCE(pr.pane_sender_pid, 0), COALESCE(pr.pane_sender_starttime, ''), COALESCE(pr.pane_sender_pidns, ''),
       pr.pane_intent_at, pr.closed_at,
       pr.proven_gone_at, COALESCE(pr.proven_gone_how, ''), pr.main_turn_end_eligible,
       COALESCE(pr.owner_launch_token, ''), COALESCE(pr.owner_permission_epoch, -1),
       pr.admitted_at, pr.fallback_at, COALESCE(pr.fallback_basis, ''),
       COALESCE(pr.decision_origin, ''), COALESCE(pr.response_state, ''),
       COALESCE(pr.owner_life_number, -1), COALESCE(pr.owner_session_id, ''), COALESCE(pr.owner_cursor_connection, '')`

// scanPermissionRow scans one row selected with permissionColumns. The Scan
// error is returned as is, so callers can still detect sql.ErrNoRows.
func scanPermissionRow(sc rowScanner) (PermissionRow, error) {
	var (
		r                                                                   PermissionRow
		decidedAt                                                           sql.NullTime
		deliveredAt, settledAt, hookGoneAt, attemptedAt, intentAt, closedAt sql.NullInt64
		provenAt                                                            sql.NullInt64
		admittedAt, fallbackAt                                              sql.NullInt64
	)
	err := sc.Scan(&r.RequestID, &r.InstanceID, &r.ToolName, &r.ToolInput,
		&r.Decision, &r.DecisionReason, &r.CreatedAt, &r.RequestToken, &decidedAt,
		&r.Hook.PID, &r.Hook.Starttime, &r.Hook.PIDNamespace,
		&r.ToolUseID, &r.AgentID,
		&deliveredAt, &settledAt, &hookGoneAt,
		&r.AttemptedDecision, &attemptedAt,
		&r.PaneAnswer, &r.PaneAs,
		&r.PaneSender.PID, &r.PaneSender.Starttime, &r.PaneSender.PIDNamespace,
		&intentAt, &closedAt,
		&provenAt, &r.ProvenGoneHow, &r.MainTurnEndEligible,
		&r.OwnerLaunchToken, &r.OwnerPermissionEpoch, &admittedAt, &fallbackAt, &r.FallbackBasis,
		&r.DecisionOrigin, &r.ResponseState, &r.OwnerLifeNumber, &r.OwnerSessionID, &r.OwnerCursorConnection)
	if err != nil {
		return PermissionRow{}, err
	}
	if decidedAt.Valid {
		r.DecidedAt = decidedAt.Time
	}
	r.DeliveredAt = millisTime(deliveredAt)
	r.SettledAt = millisTime(settledAt)
	r.HookGoneAt = millisTime(hookGoneAt)
	r.AttemptedAt = millisTime(attemptedAt)
	r.PaneIntentAt = millisTime(intentAt)
	r.ClosedAt = millisTime(closedAt)
	r.ProvenGoneAt = millisTime(provenAt)
	r.AdmittedAt = millisTime(admittedAt)
	r.FallbackAt = millisTime(fallbackAt)
	return r, nil
}

// queryPermissionRows runs q (selecting permissionColumns) with args through
// query and scans every row; errPrefix names the read in an error. It
// returns an empty slice, not nil, when no row matches.
func queryPermissionRows(query func(string, ...any) (*sql.Rows, error), q, errPrefix string, args ...any) ([]PermissionRow, error) {
	rows, err := query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", errPrefix, err)
	}
	defer rows.Close()
	out := []PermissionRow{}
	for rows.Next() {
		r, err := scanPermissionRow(rows)
		if err != nil {
			return nil, fmt.Errorf("%s scan: %w", errPrefix, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s iterate: %w", errPrefix, err)
	}
	return out, nil
}

// UpsertOpenPermissionRequest INSERTs one row per (instanceID, requestToken)
// pair, gated like every hook write (SR-22.9): the INSERT applies only when
// gate's parent process is the row's recorded pane process, a condition of the
// INSERT's own statement. The v2 schema's composite
// UNIQUE(instance_id, request_token) allows parallel rows for the same
// Spawn to coexist (SR-3.1). A second call with the same pair returns
// ErrRequestTokenCollision; the first row is unmodified.
//
// The new row has decision=NULL and records no relay hook identity and no
// settled_at, so readers judge it as a request recorded before schema v7, by
// its created_at and the relay window. Main-turn eligibility preserves the
// non-Cursor legacy default and is false on Cursor rows. The relay hook
// records its requests
// with InsertRelayRequest instead; this insert is the seeding primitive of
// test support and fixtures.
//
// cap controls post-INSERT eviction of closed requests (evictClosedRequests:
// those no longer awaiting an answer and proven gone or of a finished Spawn,
// oldest decided_at first, with one exempt request per Spawn). cap == 0
// disables eviction entirely. cap < 0 is
// treated identically to cap == 0 (eviction disabled) — negative cap handling
// belongs at the call site.
//
// The INSERT and optional DELETE run inside a single transaction; a collision
// on the UNIQUE constraint causes an immediate rollback and surfaces
// ErrRequestTokenCollision. A gate that does not hold records no request and
// reports why (HookApplied, as ApplyHookTransitionResult).
func (s *Store) UpsertOpenPermissionRequest(instanceID string, gate HookGate, requestToken, toolName, toolInputJSON string, cap int, writerProcess string) (HookApplied, error) {
	_, applied, err := s.UpsertOpenPermissionRequestResult(instanceID, gate, requestToken, toolName, toolInputJSON, cap, writerProcess)
	return applied, err
}

// UpsertOpenPermissionRequestResult is the outcome-aware variant of
// UpsertOpenPermissionRequest. It returns a UpsertOutcome alongside the
// error so callers that emit trail events can record the exact result
// without inferring it from error presence alone (SR-A-2.1).
//
//   - UpsertInserted — the INSERT committed successfully (HookApplied.Applied).
//   - UpsertNoChange — the gate did not hold, or no row has the id: nothing
//     was written, no event is emitted, and HookApplied carries the reason
//     from one read after the statement (notAppliedReason).
//   - UpsertError    — any error (begin, insert, evict, commit, or collision).
//
// The INSERT is INSERT … SELECT … WHERE EXISTS (the row with the gate), so
// the gate is in the write's own statement (SR-22.9; decision A8).
func (s *Store) UpsertOpenPermissionRequestResult(instanceID string, gate HookGate, requestToken, toolName, toolInputJSON string, cap int, writerProcess string) (UpsertOutcome, HookApplied, error) {
	tx, err := s.beginDeferredWrite("UpsertOpenPermissionRequestResult")
	if err != nil {
		return UpsertError, HookApplied{}, fmt.Errorf("store: upsert permission begin tx: %w", err)
	}

	insArgs := append([]any{instanceID, requestToken, toolName, toolInputJSON, instanceID}, hookGateArgs(gate)...)
	insRes, err := tx.Exec(`
		INSERT INTO permission_requests
		  (instance_id, request_token, tool_name, tool_input, main_turn_end_eligible,
           owner_launch_token, owner_permission_epoch, admitted_at, owner_life_number, owner_session_id)
        SELECT ?, ?, ?, ?, agent IS NOT 'cursor', launch_token,
           permission_epoch + CASE WHEN state = 'check_permission' THEN 0 ELSE 1 END, `+nowMsSQL+`, life_number, session_id FROM spawns
		 WHERE instance_id = ? AND `+hookGateSQL+`
	`, insArgs...)
	if err != nil {
		_ = tx.Rollback()
		var serr *sqlite.Error
		if errors.As(err, &serr) && serr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
			return UpsertError, HookApplied{}, fmt.Errorf("%w: (%s, %s)", ErrRequestTokenCollision, instanceID, requestToken)
		}
		return UpsertError, HookApplied{}, fmt.Errorf("store: upsert permission insert: %w", err)
	}
	inserted, err := insRes.RowsAffected()
	if err != nil {
		_ = tx.Rollback()
		return UpsertError, HookApplied{}, fmt.Errorf("store: upsert permission insert rows affected: %w", err)
	}
	if inserted == 0 {
		_ = tx.Rollback()
		applied, err := s.hookNotApplied(instanceID, gate, "store: upsert permission")
		if err != nil {
			return UpsertError, HookApplied{}, err
		}
		return UpsertNoChange, applied, nil
	}

	if err := evictClosedRequests(context.Background(), tx, cap); err != nil {
		_ = tx.Rollback()
		return UpsertError, HookApplied{}, fmt.Errorf("store: upsert permission: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return UpsertError, HookApplied{}, fmt.Errorf("store: upsert permission commit: %w", err)
	}

	// Emit row-mutation event for the successful insert. LastInsertId is
	// captured before returning so the event carries the DB-assigned PK.
	// A trail-emit failure must not fail the store call (SR-A-3.2).
	requestID, _ := insRes.LastInsertId()
	_ = trail.Emit(context.Background(), "ad.row_mutation.committed", map[string]any{
		"instance_id":     instanceID,
		"request_token":   requestToken,
		"request_id":      requestID,
		"tool_name":       toolName,
		"decision":        nil,
		"decision_reason": nil,
		"writer_process":  writerProcess,
		"mutation_kind":   "insert",
		"source":          "ad_store",
	})

	return UpsertInserted, HookApplied{Applied: true}, nil
}

// GetPermissionRequest reads the current state of a specific permission request
// identified by the (instanceID, requestToken) pair. Returns:
//
//   - (row, nil) when a row exists. Decision/DecisionReason are empty strings
//     when the underlying columns are NULL (open row), and DecidedAt is the
//     zero time.Time value when decided_at is NULL.
//   - (zero, sql.ErrNoRows) when no row exists for the pair.
//
// The function is read-only — the polling loop calls it once per iteration
// and never writes here.
func (s *Store) GetPermissionRequest(instanceID, requestToken string) (PermissionRow, error) {
	r, err := scanPermissionRow(s.db.QueryRow(getPermissionRequestSQL, instanceID, requestToken))
	if errors.Is(err, sql.ErrNoRows) {
		return PermissionRow{}, sql.ErrNoRows
	}
	if err != nil {
		return PermissionRow{}, fmt.Errorf("store: get permission: %w", err)
	}
	return r, nil
}

// getPermissionRequestSQL is the read of one request by (instance, token).
const getPermissionRequestSQL = `SELECT ` + permissionColumns + `
	  FROM permission_requests pr
	 WHERE pr.instance_id = ? AND pr.request_token = ?`

// GetPermissionRequestWithin is GetPermissionRequest with its waits bounded
// by maxWait (readWithin: for the store's connection, when another call of
// this process holds it, and for a lock another connection holds;
// DefaultLockWait: as GetPermissionRequest waits), so a caller with its own
// deadline, such as decide under a max_wait_ms bound and its wait for the
// relay hook's ack (b.146 decision 9 B, rule 16), never reads past it. A read
// that waits longer returns an error wrapping ErrStoreBusy. Results otherwise
// as GetPermissionRequest's.
func (s *Store) GetPermissionRequestWithin(instanceID, requestToken string, maxWait time.Duration) (PermissionRow, error) {
	var r PermissionRow
	err := s.readWithin(maxWait, "store: get permission", func(ctx context.Context, conn *sql.Conn) error {
		var err error
		r, err = scanPermissionRow(conn.QueryRowContext(ctx, getPermissionRequestSQL, instanceID, requestToken))
		return err
	})
	if err != nil {
		return PermissionRow{}, err
	}
	return r, nil
}

// GetPermissionRequestByToken reads the current state of a permission request
// identified by request_token alone (no instance_id filter). Per SR-3.5
// the request_token UUIDv4 is globally selective, so callers — notably the
// `get-permission` verb wrapper added in Task B — can resolve a row without
// prior knowledge of the owning Spawn. Returns:
//
//   - (row, nil) when a row exists. Decision/DecisionReason may be empty
//     strings when the column is NULL (not yet decided); DecidedAt is the
//     zero value when decided_at is NULL.
//   - (zero, ErrPermissionRequestNotFound) when no row exists for the token.
//     sql.ErrNoRows is translated here and MUST NOT leak to callers (SR-7.4).
//
// Read-only: no INSERT/UPDATE/DELETE. Parameterized ? placeholder; never
// string-concatenated.
func (s *Store) GetPermissionRequestByToken(requestToken string) (PermissionRow, error) {
	const q = `SELECT ` + permissionColumns + `
		  FROM permission_requests pr
		 WHERE pr.request_token = ?`
	r, err := scanPermissionRow(s.db.QueryRow(q, requestToken))
	if errors.Is(err, sql.ErrNoRows) {
		return PermissionRow{}, ErrPermissionRequestNotFound
	}
	if err != nil {
		return PermissionRow{}, fmt.Errorf("store: get permission by token: %w", err)
	}
	return r, nil
}

// OpenPermissionRequestsForSpawn returns the given Spawn's open requests, the
// ones that still await an answer (b.146 rule 9; awaitingAnswerSQL), ordered
// by created_at ASC: a request recorded from schema v7 on that its relay hook
// has not acked, with no completed pane answer and not closed with its Spawn
// (closed_at), decided or not (a recorded verdict its hook has not
// acked has not reached the agent); a request recorded before v7 while it is
// undecided. Returns an empty slice (not nil) when none exists; nil error on
// the empty-result case.
//
// Used by get's and get-many's permission_requests, list's internal request
// observations and fallback writes, and the ErrAmbiguousRequest guard in
// DecidePermissionRequest. It lists a request proven gone too, as
// long as it awaits an answer; ApplyHookTransitionResult's working hold does
// not read it, but holdsRowSQL, which excludes proven-gone requests and
// obsolete Claude/Codex owners with a recorded session.
func (s *Store) OpenPermissionRequestsForSpawn(instanceID string) ([]PermissionRow, error) {
	const q = `SELECT ` + permissionColumns + `
		  FROM permission_requests pr
		 WHERE pr.instance_id = ? AND ` + awaitingAnswerSQL + `
		 ORDER BY pr.created_at ASC, pr.request_id ASC`
	return queryPermissionRows(s.db.Query, q, "store: open permission requests", instanceID)
}

// PermissionRequestsForSpawn returns ALL permission_requests rows for the given
// Spawn — decided and undecided alike — ordered by created_at ASC. Returns an
// empty slice (not nil) when no rows exist; nil error on the empty-result case.
//
// It differs from OpenPermissionRequestsForSpawn, which filters to
// `decision IS NULL`. The send_keys relay-guard release (Epic t1.kk3.up)
// evaluates deliverability across every row, decided or not (SR-4.2
// "whether or not a decision was recorded"): a row decided in-window may
// still have a live poller about to deliver it, so a decided-in-window row
// keeps the guard shut unless another of the Spawn's requests has fallen
// back (still open after its relay hook settled; b.ceq, see pkg/api
// evaluateRelayGuard). This all-rows variant supplies that evaluation set.
// pkg/api's decide reads it too, to tell whether a fallen-back request is the
// Spawn's newest and only open one (b.t6e, see pkg/api fallenBackUnshown);
// under a max_wait_ms bound through PermissionRequestsForSpawnWithin.
func (s *Store) PermissionRequestsForSpawn(instanceID string) ([]PermissionRow, error) {
	return queryPermissionRows(s.db.Query, permissionRequestsForSpawnSQL, "store: permission requests", instanceID)
}

// permissionRequestsForSpawnSQL is the read of every request of one Spawn.
const permissionRequestsForSpawnSQL = `SELECT ` + permissionColumns + `
	  FROM permission_requests pr
	 WHERE pr.instance_id = ?
	 ORDER BY pr.created_at ASC`

// PermissionRequestsForSpawnWithin is PermissionRequestsForSpawn with its
// waits bounded by maxWait, as GetPermissionRequestWithin's: a read that
// waits longer returns an error wrapping ErrStoreBusy. decide reads it under
// a max_wait_ms bound (b.146 decision 9 B).
func (s *Store) PermissionRequestsForSpawnWithin(instanceID string, maxWait time.Duration) ([]PermissionRow, error) {
	var out []PermissionRow
	err := s.readWithin(maxWait, "", func(ctx context.Context, conn *sql.Conn) error {
		var err error
		out, err = queryPermissionRows(func(q string, args ...any) (*sql.Rows, error) {
			return conn.QueryContext(ctx, q, args...)
		}, permissionRequestsForSpawnSQL, "store: permission requests", instanceID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// decideRelayRequestSQL is DecideRelayRequest's one statement: the verdict,
// guarded by the request being undecided, unacked, without a pane answer and
// not closed, a request recorded before schema v7 also being deliverable by
// its created_at, and its Spawn being live.
const decideRelayRequestSQL = `UPDATE permission_requests
	   SET decision = ?, decision_reason = ?, decided_at = CURRENT_TIMESTAMP, decision_origin = 'caller'
	 WHERE instance_id = ? AND request_token = ? AND decision IS NULL
	   AND delivered_at IS NULL AND pane_answer = 'none' AND response_state IS NULL
	   AND ` + permissionResponseEligibleSQL + `
	   AND (settled_at IS NOT NULL OR created_at > ?)
	   AND NOT EXISTS (SELECT 1 FROM spawns
	                    WHERE instance_id = ? AND ` + finishedStateGuardSQL + `)
	 RETURNING request_id, tool_name`

// DecideRelayRequest is decide's verdict write (SRD §6.2; b.146 rules 6, 16
// and decision 9 B): one statement, in its own transaction, that records
// decision (reason "" as NULL) on the request with requestToken, first call
// wins. It writes only while the request:
//
//   - is undecided (decision IS NULL), not acked (delivered_at IS NULL), has
//     no pane answer recorded (pane_answer 'none') and was not closed with
//     its Spawn (closed_at IS NULL; a close also decides every request it
//     closes undecided, so this only restates rule 12);
//   - for a request recorded before schema v7 (no settled_at), is still
//     deliverable: its created_at is strictly after legacyCutoff, the
//     created_at boundary pkg/api's single authority
//     (api.RelayDeliverabilityCutoff) computes and passes in, never restated
//     here (SR-4.4). A request recorded from v7 on is judged by its relay
//     hook instead, which pkg/api checks before this write;
//   - belongs to a Spawn that is not ended or missing (b.146 rule 12): a
//     request of a finished row is closed.
//
// Every condition is in the same statement, so nothing lands between a check
// and the write.
//
// The write waits at most maxWait for the store's write lock
// (DefaultLockWait: the store's busy timeout). When the lock is not taken in
// that time it returns an error wrapping ErrStoreBusy and has recorded
// nothing (decision 9 B).
//
// Returns (true, nil) on a write, which emits the same
// ad.row_mutation.committed as DecidePermissionRequest's; (false, nil) when
// the request was not written (absent, decided, acked, answered at the pane,
// closed, undeliverable, or its Spawn finished), which the caller tells apart
// with follow-up reads; (_, err) on a failure.
func (s *Store) DecideRelayRequest(instanceID, requestToken, decision, reason, writerProcess string, legacyCutoff time.Time, maxWait time.Duration) (bool, error) {
	var (
		requestID int64
		toolName  string
		written   bool
	)
	// SQLite's CURRENT_TIMESTAMP / created_at columns are stored as UTC text in
	// "2006-01-02 15:04:05" form; compare against the cutoff in the same UTC
	// text form so the string comparison agrees with the stored representation.
	args := append([]any{decision, nullableStringArg(reason), instanceID, requestToken,
		storeTimestamp(legacyCutoff), instanceID}, finishedStateGuardArgs()...)
	err := s.inWriteTx(maxWait, func(ctx context.Context, conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, decideRelayRequestSQL, args...).Scan(&requestID, &toolName)
		if errors.Is(err, sql.ErrNoRows) {
			// No verdict matched the guards. Roll back this transaction rather
			// than attempt a COMMIT whose outcome the caller need not resolve.
			return sql.ErrNoRows
		}
		if err != nil {
			return fmt.Errorf("store: decide permission: %w", err)
		}
		written = true
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) && !errors.Is(err, ErrStoreBusy) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if written {
		emitDecisionCommittedContext(s.callContext, instanceID, requestToken, requestID, toolName, decision, reason, writerProcess)
	}
	return written, nil
}

// emitDecisionCommitted emits the ad.row_mutation.committed event of one
// committed decision write on a permission request (SR-A-2.1): decide's, the
// relay hook's timeout deny, the deny of a close of a Spawn's requests
// (find-missing's mark, the ended transition, resume's move; emitDeny), and
// the closes at the pane
// (b.146 step 2b: a pane answer's sent, record-pane-answer's outside, the
// PostToolUse close), plus the Cursor gateway's timeout decision, native
// claim and correlated execution proof. decision "" (an outside record claiming unknown) and
// reason "" are emitted as null. A trail-emit failure must not fail the store
// call (SR-A-3.2).
func emitDecisionCommitted(instanceID, requestToken string, requestID int64, toolName, decision, reason, writerProcess string) {
	emitDecisionCommittedContext(nil, instanceID, requestToken, requestID, toolName, decision, reason, writerProcess)
}

func emitDecisionCommittedContext(ctx context.Context, instanceID, requestToken string, requestID int64, toolName, decision, reason, writerProcess string) {
	if ctx == nil {
		ctx = context.Background()
	}
	var decisionField, decisionReasonField any
	if decision != "" {
		decisionField = decision
	}
	if reason != "" {
		decisionReasonField = reason
	}
	_ = trail.Emit(ctx, "ad.row_mutation.committed", map[string]any{
		"instance_id":     instanceID,
		"request_token":   requestToken,
		"request_id":      requestID,
		"tool_name":       toolName,
		"decision":        decisionField,
		"decision_reason": decisionReasonField,
		"writer_process":  writerProcess,
		"mutation_kind":   "update",
		"source":          "ad_store",
	})
}

// DecidePermissionRequest is the race-free first-call-wins UPDATE per SRD §6.2.
// The WHERE clause carries `decision IS NULL AND request_token = ?` so a second
// decide on the same request returns RowsAffected()==0 and the caller
// distinguishes ErrAlreadyDecided from ErrNoOpenPermissionRequest via a
// follow-up GetPermissionRequest.
//
// ErrAmbiguousRequest guard (SR-6.6 defense-in-depth): when requestToken is
// empty and N>1 open rows exist for the Spawn, the function refuses rather than
// silently target an arbitrary row. 0 or 1 open rows fall through to the UPDATE
// (0 → existing no-op (false, nil); 1 → legacy single-row path). The primary
// fail-closed boundary is the verb-layer check in Task E.
//
// Returns (true, nil) on a successful write; (false, nil) when no row was
// updated; (_, err) on a hard SQL failure.
func (s *Store) DecidePermissionRequest(instanceID, requestToken, decision, reason string, writerProcess string) (bool, error) {
	if requestToken == "" {
		rows, err := s.OpenPermissionRequestsForSpawn(instanceID)
		if err != nil {
			return false, fmt.Errorf("store: decide permission ambiguity check: %w", err)
		}
		if len(rows) > 1 {
			return false, fmt.Errorf("%w: %s has %d open rows", ErrAmbiguousRequest, instanceID, len(rows))
		}
		// 0 or 1 open rows → fall through to UPDATE; UPDATE matches zero rows when token is
		// empty, returning (false, nil) which callers translate to ErrNoOpenPermissionRequest.
	}

	// RETURNING lets us capture request_id and tool_name in the same round-trip
	// so the trail event carries them without a separate SELECT.
	const q = `
		UPDATE permission_requests
		   SET decision = ?, decision_reason = ?, decided_at = CURRENT_TIMESTAMP, decision_origin = ?
		 WHERE instance_id = ? AND request_token = ? AND decision IS NULL
		   AND delivered_at IS NULL AND pane_answer = 'none' AND response_state IS NULL
		   AND closed_at IS NULL AND proven_gone_at IS NULL
		 RETURNING request_id, tool_name
	`
	var reasonArg any
	if reason != "" {
		reasonArg = reason
	} else {
		reasonArg = nil
	}

	var requestID int64
	var toolName string
	origin := DecisionOriginObservation
	if writerProcess == WriterProcessDecide {
		origin = DecisionOriginCaller
	}
	err := s.db.QueryRow(q, decision, reasonArg, origin, instanceID, requestToken).Scan(&requestID, &toolName)
	if errors.Is(err, sql.ErrNoRows) {
		// RowsAffected == 0: either the row was already decided or no row exists.
		// ErrAlreadyDecided / ErrNoOpenPermissionRequest are distinguished by the
		// caller via a follow-up GetPermissionRequest. Must NOT emit.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: decide permission: %w", err)
	}

	// Emit row-mutation event for the successful first-call-wins update.
	emitDecisionCommitted(instanceID, requestToken, requestID, toolName, decision, reason, writerProcess)
	return true, nil
}
