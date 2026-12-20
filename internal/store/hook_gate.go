package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// HookGate is what a hook write is conditioned on (SR-22.9; Appendix F.4).
// Every event, SessionStart included: ParentPID and ParentStart must equal the
// row's pane_pid and pane_starttime, or pane_starttime is NULL and the write
// records ParentStart. The store makes the gate part of each write's own
// statement, so no write can land between a check and the write.
type HookGate struct {
	// Invocation-only Stop budget, forwarded unchanged by delegating stores.
	// It is never a SQL predicate, persisted value or provider authority.
	writeContext           context.Context
	CodexStartup           bool           // classified main Codex SessionStart with source=startup
	Cursor                 *CursorRuntime // independently revalidated current connection; nil never authorizes Cursor
	CursorFailureReason    string         // sanitized failed-turn reason, only on a verified Cursor Stop
	ClaudeCapacitySnapshot *string        // capacity writes only: JSON examined before computation; "null" expects SQL NULL

	Event        string      // the Claude Code hook event name
	ParentPID    int         // os.Getppid() of the exec-form hook: the agent process
	ParentStart  string      // its start time from ProcChecker.StartTime; "" when unreadable (never matches then)
	SessionID    string      // recorded, not a gate: SessionStart's new id; an ordinary hook's when the row has none
	SessionStart bool        // true for SessionStart: Examined must still match (SR-5.3)
	Examined     RowSnapshot // SessionStart only

	// SessionStartSoftRefresh is a classified Claude/Codex compact
	// SessionStart: its identity write keeps working/check_permission/ask_user
	// and their state evidence; other states still report in as waiting.
	// It changes no gate predicate.
	SessionStartSoftRefresh bool

	// The Codex turn (b.x72; codex_turn.go). CodexTurn is the turn_id of a
	// Codex hook from the row's main thread ("" when it carried none).
	// CodexTurn, CodexTurnStart and CodexTurnEnd are recorded only, never a
	// gate: CodexTurnStart (UserPromptSubmit) records the turn as the row's
	// current turn, applied or held, and CodexTurnEnd (Stop, Interrupt) as
	// its ended turn, and its current turn unless a newer one is current
	// (codexTurnSet). CodexToolTurn (PreToolUse, PostToolUse) adds a
	// condition to the move to working: the turn must be the row's current,
	// not-ended turn (codexToolTurnCurrentSQL), or the hook is a soft refresh.
	// CodexTurnStart also counts the start in spawns.turn_starts on a Codex
	// row whose session is SessionID or is not bound yet, even when CodexTurn
	// is empty or repeated. A held start counts only when its existing write
	// applies; an absent/repeated turn with nothing to clear remains a no-op.
	// This changes no hook outcome or parent gate.
	CodexTurn      string
	CodexTurnStart bool
	CodexTurnEnd   bool
	CodexToolTurn  bool

	// ClaudeTurnStart marks an owned main-agent Claude UserPromptSubmit (no
	// agent_id, a session id from its transcript path): its applied or held
	// write advances spawns.turn_starts in that same statement (b.7si
	// t1.7si.nc SR-1.4; claudeTurnStartSet), when the row is a Claude row and
	// SessionID is its recorded session or it records none. Recorded only,
	// never a gate: it changes no hook outcome.
	ClaudeTurnStart bool
	ClaudePromptID  string           // optional start identity or main end's predecessor comparison
	ClaudeEnd       *ClaudeEndSample // main Claude end callback's immutable entry generation
	// Compaction is private delivery metadata, sampled before any hook write.
	ClaudeCompaction      *ClaudeCompactionSample
	ClaudeCompactionStart bool
	ClaudeCompactionAt    int64
	// Hook-local result only, consumed after a successful lifecycle commit.
	ClaudeCompactionCleared *bool
}

// HookApplied says whether a gated hook write applied (SR-22.9; Appendix
// F.4). When it did not, the hook handler writes ad.hook.ignored with Reason
// (pid_mismatch, no_pane_recorded or subagent_event), ParentPID and the
// parent's command; no_exec_form is written by the no-verb path, never here
// (WD 2026-09-30b). A store write reports only HookReasonPIDMismatch or
// HookReasonNoPaneRecorded: subagent_event is decided by the handler from the
// payload, before any write. Reason is "" when no row has the id (nothing to
// report) or, for SessionStart, when the row changed after the caller examined
// it. For SessionStart the handler logs no_pane_recorded only after its
// bounded wait for the launch's identity write (SR-22.9, SR-13.4), which ends
// at the launch start plus the pending grace period or 540 s after it began,
// whichever comes first (WD 2026-09-30c): a no_pane_recorded from its first
// write starts the wait, and the result of the gated write after the wait is
// the one reported.
type HookApplied struct {
	Applied bool
	Reason  string
}

// The four reasons of SR-14's ad.hook.ignored: a hook that SR-22.9 did not
// apply. The first two come from a gated store write; the last two are
// decided before any store write (WD 2026-09-30b).
const (
	// HookReasonPIDMismatch: the hook's parent process, with its start time,
	// is not the row's recorded pane process (or its start time could not be
	// read).
	HookReasonPIDMismatch = "pid_mismatch"
	// HookReasonNoPaneRecorded: the row records no pane yet (a lost create
	// reply not yet adopted, SR-3.6), so no hook matches it. SessionStart is
	// logged with it only after its bounded wait for the identity write
	// (SR-22.9).
	HookReasonNoPaneRecorded = "no_pane_recorded"
	// HookReasonSubagentEvent: a SessionStart or SessionEnd whose payload
	// carries a non-empty agent_id (a subagent or an in-process teammate). It
	// changes nothing, even from the pane process.
	HookReasonSubagentEvent = "subagent_event"
	// HookReasonNoExecForm: a no-verb run that received a hook payload on
	// standard input, from a Claude Code that does not run exec-form hooks.
	// Written with no store access.
	HookReasonNoExecForm = "no_exec_form"
)

// hookGateSQL is the parent-process gate (SR-22.9): a WHERE fragment, joined
// with AND, whose placeholders take hookGateArgs in order. It holds when the
// row's pane_pid is the hook's parent pid and its pane_starttime is the
// parent's start time or NULL (then the pid alone decides and the write
// records the start time through hookPaneStartSet). An unreadable parent start
// time ("") never matches, whatever the row holds; a row with no pane_pid
// matches nothing. Historical NULL agents retain the parent gate; actual Cursor
// rows additionally require the complete current runtime binding.
const hookGateSQL = `pane_pid = ? AND ? <> '' AND (pane_starttime = ? OR pane_starttime IS NULL)
 AND (agent IS NOT 'cursor' OR (? = 1 AND EXISTS (SELECT 1 FROM cursor_runtimes cr WHERE
 cr.bound_instance_id = instance_id AND cr.bound_launch_token = launch_token AND cr.bound_life_number = life_number
 AND cr.bound_gateway_pid = pane_pid AND cr.bound_gateway_start = pane_starttime
 AND cr.bound_instance_id=? AND cr.bound_launch_token=? AND cr.bound_life_number=? AND cr.bound_gateway_pid=? AND cr.bound_gateway_start=?
 AND cr.bound_runtime_pid=? AND cr.bound_runtime_start=? AND cr.bound_connection_id=? AND cr.bound_input_pipe=? AND cr.bound_output_pipe=? AND cr.bound_input_fd=? AND cr.bound_output_fd=?
 AND cr.bound_session_id=? AND cr.bound_terminated=?)))`

// hookGateArgs returns the bound arguments for hookGateSQL, in its
// placeholder order. A non-positive parent pid is bound as NULL, which no
// pane_pid equals.
func hookGateArgs(g HookGate) []any {
	args := []any{positiveIntArg(g.ParentPID), g.ParentStart, g.ParentStart}
	b := CursorRuntime{}
	valid := 0
	if g.Cursor != nil {
		b = *g.Cursor
		valid = 1
	}
	args = append(args, valid)
	args = append(args, cursorBindingArgs(b)...)
	return append(args, g.SessionID, b.Terminated)
}

// hookPaneStartSet is the SET fragment every gated hook write carries: when
// the row's pane start time was unreadable at the create (NULL), the first
// applied hook records its parent's (SR-22.9). Its placeholder takes
// HookGate.ParentStart, which is never "" when the gate holds.
const hookPaneStartSet = `pane_starttime = COALESCE(pane_starttime, ?)`

// hookGateRow is the one read that decides why a gated hook write did not
// apply (SR-22.9): whether the row exists, whether it records a pane, and
// whether the gate holds for it now.
type hookGateRow struct {
	found       bool
	state       string
	paneNull    bool
	gateMatches bool
}

// readHookGateRow reads instanceID's state and the gate's standing against
// the row, in one statement. It only reads. errPrefix names the write in a
// driver error.
func (s *Store) readHookGateRow(instanceID string, g HookGate, errPrefix string) (hookGateRow, error) {
	args := append(hookGateArgs(g), instanceID)
	var r hookGateRow
	err := s.db.QueryRow(`SELECT state, pane_pid IS NULL,
	                             CASE WHEN `+hookGateSQL+` THEN 1 ELSE 0 END
	                        FROM spawns WHERE instance_id = ?`, args...,
	).Scan(&r.state, &r.paneNull, &r.gateMatches)
	if errors.Is(err, sql.ErrNoRows) {
		return hookGateRow{}, nil
	}
	if err != nil {
		return hookGateRow{}, fmt.Errorf("%s: gate read: %w", errPrefix, err)
	}
	r.found = true
	return r, nil
}

// notAppliedReason is the reason a gated hook write that matched no row
// reports, from the read taken after its statement (decision A1): no row
// yields no reason; a row that records no pane yields
// HookReasonNoPaneRecorded, even when the parent's start time was unreadable;
// any other row yields HookReasonPIDMismatch. A SessionStart that gets
// HookReasonNoPaneRecorded may wait for the launch's identity write, bounded
// by the pending grace period and by a 540 s cap from when it began waiting,
// whichever ends first (WD 2026-09-30c), and write again; the handler logs
// the reason only after that wait (SR-22.9).
func notAppliedReason(r hookGateRow) HookApplied {
	switch {
	case !r.found:
		return HookApplied{}
	case r.paneNull:
		return HookApplied{Reason: HookReasonNoPaneRecorded}
	default:
		return HookApplied{Reason: HookReasonPIDMismatch}
	}
}

// hookNotApplied reads the row after an ordinary gated hook write matched no
// row and returns the reason (notAppliedReason). It writes nothing.
func (s *Store) hookNotApplied(instanceID string, g HookGate, errPrefix string) (HookApplied, error) {
	r, err := s.readHookGateRow(instanceID, g, errPrefix)
	if err != nil {
		return HookApplied{}, err
	}
	return notAppliedReason(r), nil
}

// hookSessionRecordSet returns the SET fragment, with its arguments, that
// records an ordinary hook's Claude session id and transcript path on a row
// that records no session id yet (SR-22.9: a lost reply adopted after its
// SessionStart was ignored catches up at the agent's next hook). A row that
// already records a session id keeps it and its path. The path follows the
// SessionStart presence rule: set when reported and present, NULL when
// reported but not yet on disk, kept when not reported. A hook with no
// session id records nothing and the fragment is empty. The fragment, when
// not empty, ends with a comma.
func hookSessionRecordSet(g HookGate, jsonlPath string, jsonlPresent bool) (string, []any) {
	if g.SessionID == "" {
		return "", nil
	}
	const noSession = `COALESCE(session_id, '') = ''`
	frag := `session_id = CASE WHEN ` + noSession + ` THEN ? ELSE session_id END, `
	args := []any{g.SessionID}
	switch {
	case jsonlPath != "" && jsonlPresent:
		frag += `jsonl_path = CASE WHEN ` + noSession + ` THEN ? ELSE jsonl_path END, `
		args = append(args, jsonlPath)
	case jsonlPath != "":
		frag += `jsonl_path = CASE WHEN ` + noSession + ` THEN NULL ELSE jsonl_path END, `
	}
	return frag, args
}
