package store

// settle.go — the settle time of the state status, get and list report
// (b.3ie; model: spec/tla/settle/B3ieSettle.tla). Each spawns row keeps three
// columns:
//   - state: the raw state, as every guard reads it;
//   - state_changed_ms: when the raw value last changed (milliseconds);
//   - settled_state: the last settled value as of the last raw change.
//
// The fragments below are the only code that writes the two settle columns,
// and SettleRead.stateExpr is the only code that derives the reported state
// from them. Family history and its independent derivation live in family.go.
// Every write of state sets all three in its own statement, never
// from a Go-side read of the row (a duplicate hook would otherwise restart the
// clock: the model's red_stalebase), with the time taken inside the statement,
// under the write lock (red_nowoutside).

// nowMsSQL is SQLite's own clock in whole milliseconds since the epoch, read
// inside the statement and so under its write lock. SQLite gives every date
// function of one sqlite3_step the same 'now', so two uses in one statement
// agree. unixepoch('subsec') is the clock's whole milliseconds as a float of
// seconds; ROUND before the CAST keeps the float's error from truncating a
// millisecond away. 'subsec' needs SQLite 3.42 or later; modernc.org/sqlite
// v1.34.0 bundles 3.46.0.
const nowMsSQL = `CAST(ROUND(unixepoch('subsec') * 1000) AS INTEGER)`

// committedDisplayStateSQL is the Displayed State the row shows as committed
// (Spawn.CommittedDisplay, through committedDisplayState), NULL when it shows
// none: malformed, shapeless or earlier-encoded report-only data shows none,
// and the function never fails, so such data cannot fail a lifecycle write.
// A lifecycle write that keeps a displayed observation or records
// display_exit must use this, never a json_extract of the observation state.
// Both columns go in as BLOB so the function decodes the bytes a read scans,
// a NUL included (functionText). SET sees the row as it was before the
// statement, so this is the display as it stood before this write. The
// function exists only on this binary's connections, so never use this in a
// trigger, view, index, CHECK or generated column (committedDisplayStateFunc).
const committedDisplayStateSQL = committedDisplayStateFunc + `(CAST(state AS BLOB), CAST(display_observation AS BLOB))`

// hookStateSet is the SET fragment of a hook's write of a non-terminal value
// V, written by the hook process whose settle time is Tw (Store.settleMs). Its
// placeholders are hookStateValueArgs(V), then V twice for the observation
// and its version (hookWriteStateSet). The settled value's record
// (settledEvidenceMove, confirmations.go) follows settled_state exactly.
// SET sees the row as it was before the statement, so the
// same-value test and the base are decided in this one statement. A raw
// change also advances permission_epoch and observation_version; it keeps an
// observation the row shows as a committed display of either Displayed State
// (clearing its candidate, so the display settles out like any other state)
// and drops any other observation, a malformed one included:
//   - V equal to the raw state: no column changes, so a same-value write
//     never restarts the clock;
//   - otherwise the old raw value becomes the base when it had settled (Tw
//     0, or it held at least Tw), else the base is the value the read
//     reports for an unsettled row: the kept base, or the old raw value when
//     there is none (the empty string, as a hand-inserted row has), the same
//     fallback as SettleRead.stateExpr, so the stored base is never empty;
//     state becomes V and state_changed_ms now.
//
// json_set can parse every observation the write keeps, because the Go
// decoder accepts only flat RFC 8259 objects; json_valid guards it as well,
// so json_set cannot fail the write even where SQLite's JSON functions read
// a value differently from that decoder (a BLOB, say).
var hookStateSet = hookStateValueSet + `,
       display_observation = CASE WHEN state = ? THEN display_observation
         WHEN json_valid(display_observation) AND ` + committedDisplayStateSQL + ` IS NOT NULL
         THEN json_set(display_observation, '$.candidate', '', '$.candidate_since_ms', 0)
         ELSE NULL END,
       observation_version = observation_version + CASE WHEN state = ? THEN 0 ELSE 1 END`

// hookStateValueSet is hookStateSet's raw-state, epoch and settle assignment.
// A Codex turn start pairs it with invalidatePaneSet instead of the ordinary
// observation assignment, so each column is assigned once in the statement.
var hookStateValueSet = `permission_epoch = permission_epoch + CASE WHEN state = ? THEN 0 ELSE 1 END,
       settled_state = CASE WHEN state = ? THEN settled_state
                            WHEN ? = 0 OR ` + nowMsSQL + ` - state_changed_ms >= ? THEN state
                            ELSE COALESCE(NULLIF(settled_state, ''), state) END,
       state_changed_ms = CASE WHEN state = ? THEN state_changed_ms ELSE ` + nowMsSQL + ` END,
       state = ?,
       ` + settledEvidenceMove

// hookStateValueArgs binds the raw value and writer's settle time to
// hookStateValueSet, including the settled value's evidence move.
func (s *Store) hookStateValueArgs(v string) []any {
	return []any{v, v, s.settleMs, s.settleMs, v, v, v, s.settleMs, s.settleMs}
}

// immediateSettleSet is the settle-column SET fragment of an immediate write
// of V, for a statement whose own SET writes state = V elsewhere (the reuse
// restore's generated list): settled_state V, so V reports at once, and
// state_changed_ms now when V is not the raw state already (kept when it is).
// Its placeholders are V four times: epoch, exit, settled value and clock.
// settled_state becomes V, so the settled record is cleared: a read of V
// applies the raw record of V, never an earlier value's (confirmations.go).
// Clearing the observation ends any Displayed State, and with it its display
// record (keepDisplayEvidence).
const immediateSettleSet = `permission_epoch = permission_epoch + CASE WHEN state = ? THEN 0 ELSE 1 END,
       display_exit = CASE WHEN ` + committedDisplayStateSQL + ` IS NOT NULL
         THEN json_object('prior_state', ` + committedDisplayStateSQL + `, 'new_state', ?, 'at_ms', ` + nowMsSQL + `)
         ELSE display_exit END,
       ` + keepDisplayEvidence + `,
       display_observation = NULL,
       observation_version = observation_version + 1,
       settled_state = ?,
       settled_evidence = NULL,
       state_changed_ms = CASE WHEN state = ? THEN state_changed_ms ELSE ` + nowMsSQL + ` END`

// immediateStateSet is the SET fragment of an immediate write of V: any
// terminal value (ended, missing), a hook's included, and explicit launch or
// recovery transitions (find-missing's mark, EndHeldLaunch, MoveToPending,
// ResetForReuse, resume's and reuse's restores). Readiness instead uses
// hookStateSet's settling. V reports at once and becomes
// the last settled value. Its placeholders are V five times (immediateStateArgs).
const immediateStateSet = `state = ?, ` + immediateSettleSet

// immediateStateArgs returns immediateStateSet's arguments for the value v.
func immediateStateArgs(v string) []any {
	return []any{v, v, v, v, v}
}

// isTerminalState reports whether v is a terminal state (ended, missing),
// which every write, a hook's included, writes immediately.
func isTerminalState(v string) bool {
	return v == StateEnded || v == StateMissing
}

// hookWriteStateSet returns the SET fragment and its arguments for a hook's
// write of v: hookStateSet with this process's settle time when v is not
// terminal, immediateStateSet when it is (a dead agent never reads as alive
// for the settle time).
func (s *Store) hookWriteStateSet(v string) (string, []any) {
	if isTerminalState(v) {
		return immediateStateSet, immediateStateArgs(v)
	}
	return hookStateSet, append(s.hookStateValueArgs(v), v, v)
}

// hookWriteStateEvidenceSet is hookWriteStateSet followed by the state
// record of the event that writes v (currentStateEvidenceSet), from src: the
// SET list and its arguments, in order. A terminal v also clears the process
// record (clearProcessEvidence): an event proves nothing about the process.
func (s *Store) hookWriteStateEvidenceSet(v, src string) (string, []any) {
	set, args := s.hookWriteStateSet(v)
	evidence, evidenceArgs := currentStateEvidenceSet(v, src)
	if isTerminalState(v) {
		evidence += ",\n       " + clearProcessEvidence
	}
	return set + ",\n       " + evidence, append(args, evidenceArgs...)
}

// A verified Cursor lifecycle report owns the failure metadata along with its
// state write; proof and dialog guards remain the ordinary hook's guards.
func (s *Store) hookWriteCursorStateEvidenceSet(v, reason string) (string, []any) {
	set, args := s.hookWriteStateSet(v)
	evidence, evidenceArgs := cursorStateEvidenceSet(v, EvidenceAgentEvent, reason)
	return set + ",\n       " + evidence, append(args, evidenceArgs...)
}

// SetSettleMs sets the settle time, in whole milliseconds, with which this
// store's hook writes judge whether the raw value they replace had settled
// ([state] settle_ms, config.State.EffectiveSettleMs; b.3ie). 0, the value a
// store opens with, is no settle time; a negative value is taken as 0. Every
// opener that loads the config (the hook handler, pkg/api.New) calls it once,
// right after the open and before the store is shared. Hook writes and family
// aggregate changes read it; reads take their settle time from a SettleRead.
func (s *Store) SetSettleMs(ms int64) {
	s.settleMs = max(ms, 0)
}

// SettleRead is a reader's settle time and its clock, both in milliseconds
// (b.3ie). Take NowMs before the read that uses it, never after (a clock
// taken after the row read can report a value that never settled: the
// model's red_readafter). The zero SettleRead is no settle time: the read
// reports the raw state and its statement is exactly the read without
// settling.
type SettleRead struct {
	// SettleMs is the reader's [state] settle_ms; 0 or less is off.
	SettleMs int64
	// NowMs is the reader's clock, in milliseconds since the epoch; read only
	// when SettleMs is positive.
	NowMs int64
}

// on reports whether r settles: a positive settle time.
func (r SettleRead) on() bool {
	return r.SettleMs > 0
}

// stateExpr is THE derivation of the state status, get and list report (and
// list --state filters on), as a SQL expression over a spawns row, with its
// arguments. With no settle time it is the bare state column and no argument,
// so every read statement is exactly the one without settling. With settle
// time T it is the raw state when it has held at least T (age NowMs minus
// state_changed_ms), and the last settled value otherwise; a negative age (a
// clock behind the stamp) is not settled. A row with no settled value (the
// empty string) reports its raw state. It never waits: it is a pure expression over the row
// and the reader's clock.
func (r SettleRead) stateExpr() (string, []any) {
	if !r.on() {
		return "state", nil
	}
	return "CASE WHEN ? - state_changed_ms >= ? THEN state ELSE COALESCE(NULLIF(settled_state, ''), state) END",
		[]any{r.NowMs, r.SettleMs}
}

// StateConfirmation is the stored record of the lifecycle value this row's
// read reported (ReportedState) under r, the SettleRead the read used. The
// raw record applies to the raw state of its own interval; while a younger
// raw change is still settling, the settled record applies to the settled
// value shown. Any other value, owner or interval has no applicable evidence:
// unknown with no_evidence. A pure read or the passing of time never makes
// a record. Partial readers that select no evidence columns read unknown.
func (sp Spawn) StateConfirmation(r SettleRead) Confirmation {
	if _, ev, ok := sp.stateRecord(r); ok {
		return stateRecordFor(ev)
	}
	return UnknownConfirmation(ReasonNoEvidence)
}

// FailureReason is the recorded Cursor failure for the lifecycle state this
// snapshot reports, including its previous value while a change settles. A
// read creates and clears no evidence. Guards use RawFailureReason instead.
func (sp Spawn) FailureReason(r SettleRead) string {
	raw, _, ok := sp.stateRecord(r)
	if !ok {
		return ""
	}
	return sp.failureReason(raw)
}

// stateRecord selects the same owned, applicable record for confirmation and
// failure metadata, including the previous value while a change settles.
func (sp Spawn) stateRecord(r SettleRead) (string, fieldEvidence, bool) {
	if ev, ok := sp.rawStateRecord(); ok && sp.ReportedState == sp.State {
		return sp.StateEvidence, ev, true
	}
	settling := r.on() && r.NowMs-sp.StateChangedMillis < r.SettleMs
	if ev, ok := decodeFieldEvidence(sp.SettledStateEvidence); ok && settling && ev.Value == sp.ReportedState &&
		ev.owns(sp) && ev.Reason == "" && ev.At > 0 {
		return sp.SettledStateEvidence, ev, true
	}
	return "", fieldEvidence{}, false
}
