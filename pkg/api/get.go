package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
)

// PermissionRequestInfo is the projection of one permission request with its
// delivery facts: an open one (still awaiting an answer, b.146 rule 9) in the
// permission_requests of a `get` or `get-many` row in state `check_permission`;
// one that holds the dialog (not proven gone, b.146 step 2c, less a Cursor
// request of an earlier launch; PermissionRow.HoldsDialog), open or closed in
// agent-director's own records, in `get`'s unproven_requests (a row in any
// state but ended and missing), outstanding_prompts' nested request and each
// family_outstanding_prompts entry's nested request; and
// the request an err_details names (the
// base of RelayFallenBackDetails and DialogMaybeOpenDetails). ToolInput is
// the raw JSON string from the DB column — callers parse it themselves; the
// verb MUST NOT re-encode it as a nested object. The embedded RequestDelivery
// carries the request's delivery facts (b.146 rule 15) and its proof (b.146
// step 2c).
type PermissionRequestInfo struct {
	// RequestID is the autoincrement primary key of the permission_requests row.
	RequestID int64 `json:"request_id"`
	// RequestToken is the UUIDv4 token minted by runRelay for this request.
	// Callers pass it back to the decide verb to target a specific row.
	RequestToken string `json:"request_token"`
	// ToolName is the agent's tool that triggered the permission request
	// (e.g. "Bash", "Write").
	ToolName string `json:"tool_name"`
	// ToolInput is the raw JSON string of the tool's input as stored in the DB.
	// It is NOT a nested JSON object — callers unmarshal it themselves. Cursor
	// preserves the whole permission/plan params envelope, including raw options
	// and absent/null fields, without adding internal connection context.
	ToolInput string `json:"tool_input"`
	// RequestedAt is the RFC3339 timestamp when the permission request row was
	// created (created_at column).
	RequestedAt time.Time `json:"requested_at"`
	// Decision is the verdict recorded on the request, "allow" or "deny";
	// null while none is. A recorded verdict is not the outcome: Delivery
	// says whether the relay durably acknowledged it; acknowledgement does not
	// establish receipt, execution or dialog closure.
	Decision *string `json:"decision"`
	// DecisionReason is the recorded verdict's decision_reason; null when
	// none is recorded.
	DecisionReason *string `json:"decision_reason"`
	RequestDelivery
}

// OutstandingPrompt is one permission prompt that may still be on the row's
// screen: a relay-on request that holds the dialog or a current-launch relay-off
// record. An answer in agent-director's records does not prove the prompt gone.
type OutstandingPrompt struct {
	// PromptID is the prompt's opaque identity, stable across reads.
	PromptID string `json:"prompt_id"`
	// Kind is "open" while the request awaits an answer, otherwise
	// "answered_may_still_show" until agent evidence proves it gone. A relay-off
	// record stays "open" until proven gone, even if answered at the pane.
	Kind string `json:"kind"`
	// SubagentID is the reported Native Subagent ID, or null when none was
	// reported. Null does not establish that the main agent raised it.
	SubagentID *string `json:"subagent_id"`
	// ToolName is the supplied tool name.
	ToolName string `json:"tool_name"`
	// ToolInput is the tool's raw JSON text, not a nested JSON object.
	ToolInput string `json:"tool_input"`
	// RequestedAt is when the prompt was recorded, as an RFC3339 timestamp.
	RequestedAt time.Time `json:"requested_at"`
	// Request is the full relay-on request, including delivery facts. An own
	// prompt's request equals its unproven_requests entry; a Family entry's
	// later read preserves the hook_gone_at stored then. A relay-off prompt has
	// Request nil (JSON null), no request token and needs its pane read to answer.
	Request *PermissionRequestInfo `json:"request"`
}

// SpawnRow is the JSON-friendly projection of store.Spawn. Field names
// match the SRD §4.2 column names so callers reading the verb output can
// cross-reference against the schema doc without translation.
type SpawnRow struct {
	StateDetail
	// RowVersion is the opaque row version, advanced by every write to the row.
	// Pass it back as IfRowVersion to condition send-keys or kill on this read.
	RowVersion int64 `json:"row_version"`
	// LastTurnErrored observes Codex's latest rollout task boundary: true for
	// task_complete with payload.error present, false for a clean completion
	// or a new task_started, null for other agents or unavailable evidence.
	// It follows live evidence, not state settling, and does not establish
	// whether a menu exists.
	LastTurnErrored *bool `json:"last_turn_errored"`
	// BusySend is the published current Launch's recorded coverage, retained
	// during pending resume/reuse until successful creation publishes its candidate.
	BusySend BusySendCoverage `json:"busy_send,omitempty"`
	// AgentDefaults, Delivery and DeliveryCapabilities are a covered row's
	// published Agent Defaults, inbox facts and offered limits (SR-5.6), read
	// with the published conversation; omitted for an uncovered row.
	AgentDefaults *AgentDefaults `json:"agent_defaults,omitempty"`
	// Delivery is the covered row's published inbox facts; omitted for an
	// uncovered row.
	Delivery *DeliveryFacts `json:"delivery,omitempty"`
	// DeliveryCapabilities is the covered row's offered delivery limits and
	// capabilities.
	DeliveryCapabilities *DeliveryCapabilities `json:"delivery_capabilities,omitempty"`
	// IntegrationMode identifies the fixed pane-only capability contract;
	// omitted for agents with native integration.
	IntegrationMode string `json:"integration_mode,omitempty"`

	// Context is an experimental on-demand reading for the current session.
	Context ContextReading `json:"context"`
	// InstanceID is the stable id of the Spawn (UUID4 or caller-supplied).
	InstanceID string `json:"instance_id"`
	// ParentID is the instance_id of the Spawn that launched this one
	// (read from AGENT_DIRECTOR_INSTANCE_ID env at spawn time). Empty when
	// launched from a plain shell.
	ParentID string `json:"parent_id"`
	// State is the current lifecycle state. One of: pending, waiting, working,
	// ask_user, check_permission, ended, missing; never a Displayed State,
	// which DisplayedState carries beside it. pending means a launch
	// (spawn, reuse or resume) is in progress and the agent has not reported
	// in yet (its SessionStart hook); it may be loading or waiting at a
	// startup prompt. A pending resume records the selected session ID
	// (the Source's for Resume From) and keeps the Target's history.
	// Watched Codex Starts (spawn/reuse without a Startup Prompt, or resume)
	// can reach waiting on
	// readiness before SessionStart; this supplies no session/transcript/provenance.
	// See docs/caller-contract.md#pending-rows-and-startup-screens.
	State string `json:"state"`
	// FailureReason is the sanitized Cursor failure for the reported state's
	// current interval, or null. Waiting records a failed turn; missing records
	// a failed session. Other agents do not record this field's value yet.
	// It follows state settling and clears with the next lifecycle transition.
	FailureReason *string `json:"failure_reason"`
	// FamilyState reports working or waiting for the complete stored family.
	// Both directions settle independently using [state] settle_ms.
	FamilyState string `json:"family_state"`
	// ProcessLiveness is alive, exited or unknown: the recorded agent
	// process at its recorded start identity, never its Helper, tmux session
	// or descendants (Cursor: unknown, unsupported). Present on every row.
	ProcessLiveness string `json:"process_liveness"`
	// Confirmations is exactly the state, process_liveness and
	// displayed_state records (Confirmation). family_state has none.
	Confirmations Confirmations `json:"confirmations"`
	// IdleScreenAvailability is, as StatusResult's, available for Claude and
	// Codex or an absent agent and unavailable for Cursor or pane-only agents. Present on every row;
	// omitted only from the empty result of a failed call.
	IdleScreenAvailability string `json:"idle_screen_availability,omitempty"`
	// CWD is the canonicalized working directory the Spawn's agent was started in.
	CWD string `json:"cwd"`
	// Agent is the agent the row runs: set by the spawn
	// that most recently launched the row, followed by
	// resume, never changed by anything else (SR-1.5).
	Agent string `json:"agent"`
	// TmuxSessionName is the tmux session under which the Spawn is running.
	TmuxSessionName string `json:"tmux_session_name"`
	// TmuxSocket is the absolute path of the tmux socket the row's latest
	// launch recorded, shown for a row in any state (a finished row keeps
	// its latest launch's socket). Empty (and omitted from JSON) for a row
	// with no recorded socket. Display only: no verb
	// reads it back (SR-3.3, SR-16.1).
	TmuxSocket string `json:"tmux_socket,omitempty"`
	// AgentArgs holds the recorded launch arguments. Pane-only Template
	// settings may be delivered separately and omitted from this list.
	// Always a non-nil slice (possibly empty) for JSON-stability.
	AgentArgs []string `json:"agent_args"`
	// RelayMode is "on" or "off" — whether this Spawn participates in the
	// permission-relay flow.
	RelayMode string `json:"relay_mode"`
	// JSONLPath is the current session's recorded transcript path, empty until
	// a present path is recorded. Applied Claude and Codex main-agent hooks can
	// fill a missing path for the same session without replacing a recorded one.
	// Claude state reads and sweeps also try conventional-path recovery.
	// Resume From records the resolved Source path. Resume tries the
	// selected row's recorded path, then for Claude recomputes only the
	// current session's path from cwd + session_id under
	// a usable absolute CLAUDE_CONFIG_DIR (otherwise ~/.claude). Codex uses
	// only the recorded path. Older sessions are never resume candidates.
	JSONLPath string `json:"jsonl_path"`
	// SessionID is the current session, empty until reported or adopted.
	// Claude hooks supply the basename of transcript_path, Codex hooks the
	// session_id. Resume From records the Source's current session at pending.
	SessionID string `json:"session_id"`
	// Labels are the caller-supplied key-value tags set at spawn time.
	// Always a non-nil map (possibly empty) for JSON-stability.
	Labels map[string]string `json:"labels"`
	// Notes is the Current Conversation's text, empty when none is stored.
	// Nil means Notes were not read this time (store busy or no Notes reader);
	// read again. Any other Notes read failure fails the call.
	// Plain text any caller and the agent can read: never store secrets.
	// See https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes.
	Notes *string `json:"notes"`
	// StartedAt is the time the row was inserted (spawn time).
	StartedAt time.Time `json:"started_at"`
	// LastSeenAt is the time of the most recent hook UPSERT for this Spawn.
	LastSeenAt time.Time `json:"last_seen_at"`
	// StateChangedAt is when the raw state last changed, RFC3339 UTC with
	// millisecond precision (b.k6i). Soft refreshes and same-value writes
	// leave it; State may still show the earlier settled value. The Unix
	// epoch for a row whose raw state has not changed since the stamp was
	// added. Present on every row. A Cursor row the read finds lost shows
	// missing at once; this moves when that mark is stored, which can be after
	// the read that first shows missing.
	StateChangedAt time.Time `json:"state_changed_at"`
	// EndedAt is set when state moves to ended. Omitted from JSON (omitempty)
	// while the Spawn is live.
	EndedAt *time.Time `json:"ended_at,omitempty"`
	// LaunchStartedAt is the start of the launch in progress, RFC3339 UTC
	// with millisecond precision. Present only on a pending row; nil (and
	// omitted from JSON) otherwise (SR-22.2).
	LaunchStartedAt *time.Time `json:"launch_started_at,omitempty"`
	// ReadinessUnavailable explains why the current raw-pending Codex Start
	// cannot be watched; omitted without a current record reason. It grants no authority.
	ReadinessUnavailable string `json:"readiness_unavailable,omitempty"`
	// LivenessUnverifiedSince is the RFC3339 timestamp of the first check that
	// noted this live row (left it unverified, or noted it unreported,
	// b.kdf); it is kept while later checks change LivenessNote, unreported
	// included. Nil (and omitted from JSON) when NULL in the store — i.e. no
	// note: a check that finds the agent process alive clears it together
	// with LivenessNote, except on a pending row it notes unreported and a
	// pending row noted provenance_conflict, which keeps it. The store
	// carries it as a COALESCE-scanned string ("" == NULL); Get maps "" to nil
	// per the ended_at nullable precedent.
	LivenessUnverifiedSince *string `json:"liveness_unverified_since,omitempty"`
	// LivenessNote is the reason token of the latest check that left this
	// live row unverified (its agent process could not be checked and tmux
	// did not settle it), for example process_not_seen_session_present,
	// process_not_seen_tmux_unchecked, probe_eacces, tmux_server_changed or
	// provenance_conflict; a later check overwrites it when the reason
	// changes, and a check that finds the agent process alive clears it
	// together with LivenessUnverifiedSince, except on a pending row it notes
	// unreported and a pending row noted provenance_conflict, which keeps it.
	// Or it is unreported, on a pending row past the pending grace period
	// (b.kdf): its agent is alive, but no hook has reported since its launch,
	// so it may sit at a Claude Code startup screen or idle at its prompt.
	// Without a successful Codex Readiness Move the row stays pending;
	// the caller reads its pane and, only having
	// looked, sends keys with allow_pending. A later check that finds the
	// agent alive keeps the note; an applied hook or a successful Codex
	// Readiness Move clears it and LivenessUnverifiedSince.
	// unreported never replaces provenance_conflict. Nil (omitted) when NULL
	// in the store. Same "" == NULL mapping.
	LivenessNote *string `json:"liveness_note,omitempty"`
	// PermissionRequests is the slice of open permission requests: those that
	// still await an answer (not acked by their relay hook and not answered
	// at the pane, decided or not; one recorded before schema v7 while
	// undecided), each with its delivery facts. Populated only when the row's
	// live (raw) state is check_permission, which with [state] settle_ms set
	// State may not show yet (requests are never debounced, b.3ie); always a
	// non-nil slice (encodes as [] when empty, never null, never omitted).
	// Callers use the request_token of each element to target a specific row
	// with the decide verb.
	PermissionRequests []PermissionRequestInfo `json:"permission_requests"`
	// UnprovenRequests is every permission request of the row that the agent
	// has not proven gone (b.146 step 2c: proven_gone_at null), oldest
	// first, each with its delivery facts, in any state but ended and missing
	// ([] for those states). It lists requests that still await an
	// answer and, unlike PermissionRequests, those agent-director's own
	// records read closed: acked (delivery delivered), answered at the pane or
	// recorded answered outside it; such a request carries unproven_since.
	// While it is not empty, plain send-keys without a pane hash, and pause
	// (b.zdz), are refused (ErrDialogMaybeOpen or an earlier relay refusal).
	// A Cursor request of an earlier launch of the row is not listed: the
	// row has since started a newer launch (PermissionRow.HoldsDialog).
	// Always a non-nil slice (encodes as [] when empty).
	UnprovenRequests []PermissionRequestInfo `json:"unproven_requests"`
	// OutstandingPrompts lists the row's own relay-on and relay-off prompts,
	// ordered by requested_at, source (on before off), then numeric record ID.
	// Relay-on nested requests equal UnprovenRequests; relay-off entries come
	// from this call's later Family Read and have Request nil. Raw ended/missing
	// owners have none. A busy Family Read makes this nil (unknown: read again)
	// exactly for a stored relay-off Claude/Codex row. Otherwise non-nil on
	// *store.Store success and every failure ([] when empty); nil on custom-store
	// success without the optional Family Read.
	OutstandingPrompts []OutstandingPrompt `json:"outstanding_prompts"`
	// FamilyOutstandingPrompts lists both sources once each, ordered by
	// requested_at, owner instance_id, source (on before off), then numeric ID.
	// Raw-live owners contribute their own prompts and reach ancestors through
	// ended or missing intermediates. A separate, later read follows the own
	// Judged Request Set and fallback attempt; it writes no hook_gone_at and
	// never waits for a write lock. Own relay-on prompts retain their earlier
	// reading. Nil on a busy Family Read means unknown: read again; earlier
	// row/request fields stay as read. Nil also on unsupported custom stores.
	// Otherwise non-nil, including on every failure ([] when empty).
	FamilyOutstandingPrompts []FamilyPrompt `json:"family_outstanding_prompts"`
	// TranscriptStatus is a derived, operator-facing summary of the current
	// session's transcript state (b.v2c AC8). Session history belongs to a
	// life; "never_written" and "rotated" are decided on the visible history
	// — the current life's history minus the entry for the row's current
	// session id — the same entries PriorSessions lists. One of:
	//   - "present":      jsonl_path is recorded (a verified transcript).
	//   - "never_written": a session id exists but jsonl_path is NULL and the
	//                      visible history is empty — no transcript path is
	//                      recorded in the current life.
	//   - "rotated":       jsonl_path is NULL and the visible history is
	//                      non-empty — the current life has history under a
	//                      different session id (see prior_sessions). This is
	//                      the case a bare jsonl_path could not distinguish
	//                      from "never_written".
	//   - "no_session":    no session_id yet (pre-first-SessionStart).
	// Same-agent reuse retains history; a switch or switch back starts a new
	// life with no history; a failed reuse's restore returns the row to its
	// pre-reuse life, whose history counts again.
	TranscriptStatus string `json:"transcript_status"`
	// PriorSessions is the row's visible history, newest first: the archived
	// sessions of the current life (session history belongs to a life),
	// minus the entry for the row's current session id. It is the queryable
	// link back to sessions displaced by a rotation or Resume From
	// (b.v2c AC6/AC8). Same-agent reuse retains these sessions; a switch or
	// switch back starts a new life and hides earlier lives. Older sessions
	// are never selected from this list. A failed reuse's restore
	// returns the row to its pre-reuse life, whose sessions are listed again. Always
	// a non-nil slice (encodes as []).
	PriorSessions []PriorSession `json:"prior_sessions"`
}

// PriorSession is one archived (session_id, jsonl_path) pair the Spawn
// pointed at before a session rotation (b.v2c). JSONLPath is empty when the
// archived session had no recorded transcript path.
type PriorSession struct {
	// SessionID is the archived session's id.
	SessionID string `json:"session_id"`
	// JSONLPath is the archived session's recorded transcript path (may be empty).
	JSONLPath string `json:"jsonl_path"`
	// RecordedAt is when the archive row was written (the rotation moment).
	RecordedAt string `json:"recorded_at"`
}

// nullableString maps a COALESCE-scanned store string ("" == NULL) to the
// pointer-with-omitempty JSON shape used for nullable, omit-when-NULL fields.
// Returns nil for "" (encodes as omitted), a pointer to the value otherwise.
// Mirrors the ended_at *time.Time nullable precedent for the liveness columns,
// which the store carries as plain strings rather than sql.Null types.
func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// sqliteTimestampLayout is the text layout SQLite's CURRENT_TIMESTAMP writes
// ("2026-09-20 01:38:41"). It carries no timezone; SQLite emits UTC, matching
// how ended_at/started_at (scanned into time.Time via modernc.org/sqlite) land
// in UTC. liveness_unverified_since is COALESCE-scanned as raw text rather than
// time.Time, so it never gets that free RFC3339 normalization — nullableTimestamp
// supplies it.
const sqliteTimestampLayout = "2006-01-02 15:04:05"

// nullableTimestamp maps a COALESCE-scanned store timestamp string ("" == NULL)
// to the pointer-with-omitempty JSON shape, normalizing the value to RFC3339 so
// the wire contract ("RFC3339 timestamp") holds for liveness_unverified_since.
//
// The store column carries SQLite CURRENT_TIMESTAMP text ("2026-09-20 01:38:41",
// UTC). This parses that layout in UTC and formats RFC3339. If that fails it
// tries RFC3339 directly (test seeders may write RFC3339 via apitest options) and
// re-formats it normalized. If both fail it passes the raw string through
// verbatim — fail-open, never dropping data nor erroring the verb.
func nullableTimestamp(s string) *string {
	if s == "" {
		return nil
	}
	if t, err := time.Parse(sqliteTimestampLayout, s); err == nil {
		out := t.UTC().Format(time.RFC3339)
		return &out
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		out := t.UTC().Format(time.RFC3339)
		return &out
	}
	return &s
}

// launchStartedAt maps a row's state and its launch start in milliseconds
// (0 = absent) to the launch_started_at field shared by status, get and
// get-many: nil unless the row is pending with a launch start, otherwise the
// instant in UTC at millisecond precision (SR-22.2).
func launchStartedAt(state string, millis int64) *time.Time {
	if state != store.StatePending || millis == 0 {
		return nil
	}
	t := millisToUTC(millis)
	return &t
}

// millisToUTC maps integer milliseconds since the epoch, as the store holds a
// time, to the instant in UTC. It is the one conversion behind
// launch_started_at, state_changed_at and every time field of a subagent
// record, so they encode alike: RFC3339Nano with the millisecond fraction,
// trailing zeros dropped, no fraction on a whole second, ending Z.
func millisToUTC(millis int64) time.Time {
	return time.UnixMilli(millis).UTC()
}

// GetStore is the narrow store surface Get needs. Matches the existing
// methods on *store.Store; defined as an interface so api.Get's
// permission-fetch branch is testable without raw SQL fixtures. A GetStore
// that also records hook_gone_at (*store.Store does) gets that write from
// Get; one that does not reports the stored value only.
type GetStore interface {
	GetSpawn(instanceID string) (Spawn, error)
	// PermissionRequestsForSpawn reads every permission request of the
	// Spawn: Get reports, from that one read, those that still await an
	// answer (b.146 rule 9) and those that hold the dialog (not proven gone,
	// b.146 step 2c, less a Cursor request of an earlier launch;
	// PermissionRow.HoldsDialog).
	PermissionRequestsForSpawn(instanceID string) ([]PermissionRow, error)
	// ListSessionHistory returns the instance's archived sessions of one
	// life only — life is the LifeNumber of the row Get read — newest
	// first. Session history belongs to a life: each entry is a session that
	// ran while that life's id was current. The read does not apply the
	// current-session rule; Get does, keeping the visible history (that
	// life's entries minus the entry for the row's current session id) to
	// populate PriorSessions and derive TranscriptStatus (b.v2c AC6/AC8).
	// Same-agent reuse retains the history; a switch or switch back starts a
	// new life, so no earlier life's entry is read.
	ListSessionHistory(instanceID string, life int64) ([]SessionHistoryEntry, error)
}

// deriveTranscriptStatus computes the operator-facing transcript-status summary
// (b.v2c AC8) from the row's session id, jsonl_path, and the length of its
// visible history (visibleHistory).
func deriveTranscriptStatus(sessionID, jsonlPath string, historyLen int) string {
	switch {
	case sessionID == "":
		return "no_session"
	case jsonlPath != "":
		return "present"
	case historyLen > 0:
		return "rotated"
	default:
		return "never_written"
	}
}

// emptySpawnRow is the SpawnRow every failure of Get and (c *Client).Get
// returns: every field is zero except AgentArgs, Labels, PermissionRequests,
// UnprovenRequests, OutstandingPrompts, FamilyOutstandingPrompts and PriorSessions,
// which are non-nil and empty, as SpawnRow
// documents, so the result encodes them as [] and {} rather than null (b.4nt).
// It builds a fresh value on each call, so no two results share a slice or
// map.
func emptySpawnRow() SpawnRow {
	return SpawnRow{
		AgentArgs:                []string{},
		Labels:                   map[string]string{},
		PermissionRequests:       []PermissionRequestInfo{},
		UnprovenRequests:         []PermissionRequestInfo{},
		OutstandingPrompts:       []OutstandingPrompt{},
		FamilyOutstandingPrompts: []FamilyPrompt{},
		PriorSessions:            []PriorSession{},
	}
}

// Get returns the full Spawn row for the given instance_id. Missing
// rows surface store.ErrSpawnNotFound for the CLI to translate.
//
// Every failure (the row read's ErrSpawnNotFound or other error, the Notes
// read's, the session-history read's, the permission-request read's, and ErrClientClosed
// from (c *Client).Get) returns emptySpawnRow: AgentArgs, Labels,
// PermissionRequests, UnprovenRequests, OutstandingPrompts,
// FamilyOutstandingPrompts and PriorSessions non-nil and empty,
// every other field zero (b.4nt).
//
// On a row in any state but ended and missing, every permission request of
// the row is read once (PermissionRequestsForSpawn), by the check-before-read
// rule (b.146 rule 5): read, judge each request's relay hook process, read
// again, so a hook that acked and exited between a read and its check is
// never reported fallen back. All request projections come from that one
// read, each request with its delivery facts (b.146 rule 15) judged through
// v, oldest first:
//
//   - PermissionRequests, only when the row's state is `check_permission`:
//     its open requests, those that still await an answer (b.146 rule 9).
//     Closed requests (acked, answered at the pane, or closed with their
//     Spawn by find-missing's mark, the ended transition or resume's move)
//     are never visible in it. In other states it is an empty non-nil slice
//     (encodes as []).
//   - UnprovenRequests: every request Claude Code has not proven gone (b.146
//     step 2c), closed in agent-director's records or not, less a Cursor
//     request of an earlier launch.
//   - OutstandingPrompts: the same requests as UnprovenRequests, with opaque
//     prompt identities, recorded nullable subagent IDs and kind "open" while
//     awaiting an answer, otherwise "answered_may_still_show". Each nested
//     request is identical to the corresponding UnprovenRequests entry, merged
//     with this call's later Family Read's own relay-off records (open, Request
//     nil). Ordering is requested_at, on before off, then numeric source ID.
//
// Eligibility follows raw state without settling. On an ended or missing row
// no own requests are read. PermissionRequests and UnprovenRequests are empty
// and non-nil; OutstandingPrompts is too after a successful supported Family
// Read. Get is a
// reading verb and never waits for the store's write lock (b.146 problem 4):
// it writes hook_gone_at on the requests of either list it found fallen back,
// in one write, only if the lock is free at that moment, and otherwise
// reports them with hook_gone_at as stored.
//
// With the optional Family Read, FamilyOutstandingPrompts comes from a separate
// later read/judge/read operation after that own fallback attempt, including on
// terminal targets and stores that do not observe displays. Raw-live descendants
// can contribute through terminal intermediates. It uses the same judge/clock,
// writes nothing, never waits for a write lock and reports hook_gone_at as stored.
// Entries are ordered by requested_at, owner instance_id, on before off, then
// numeric source ID. Own relay-on prompts keep their earlier reading. A custom-store call without
// the capability leaves both prompt arrays nil (null), regardless of state;
// a busy Family Read leaves FamilyOutstandingPrompts nil (unknown: read again).
// It also makes OutstandingPrompts nil exactly for stored relay-off Claude/Codex
// rows, including terminal rows. Earlier row/request fields remain as read.
// Other Family Read errors and all JRS read errors still fail the whole call.
//
// PriorSessions and TranscriptStatus cover the visible history only.
// Session history belongs to a life: Get reads the entries of the life of
// the row it read, then drops the entry for the row's current session id
// (a row with no current session id drops nothing).
//
// Get reads with no settle time and samples no pane, so a working Claude or
// Codex row keeps its pane's current idle_screen finding as committed; the
// Client applies its [state] settle_ms and samples panes (getSettled).
func Get(s GetStore, v RelayView, instanceID string) (SpawnRow, error) {
	return getSettled(s, v, store.SettleRead{}, instanceID)
}

// settledSpawnReader is the optional read get uses with a settle time
// (b.3ie): the row with its reported state. *store.Store satisfies it; a
// GetStore without it reports the raw state.
type settledSpawnReader interface {
	GetSpawnSettled(instanceID string, r store.SettleRead) (Spawn, error)
}

// notesReader is the optional Notes read, kept outside GetStore so existing
// implementations remain valid. The store resolves the Current Conversation
// and reads its text in one snapshot, independently of the earlier row read.
type notesReader interface {
	ReadNotes(instanceID string, maxWait time.Duration) (string, error)
}

var _ notesReader = (*store.Store)(nil)

func notesOf(s any, instanceID string) (*string, error) {
	if run, ok := s.(*activeReadStore); ok {
		s = run.source
	}
	reader, ok := s.(notesReader)
	if !ok {
		return nil, nil
	}
	text, err := reader.ReadNotes(instanceID, readerLockWait)
	if errors.Is(err, store.ErrStoreBusy) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &text, nil
}

// readSpawnSettled reads instanceID's row and the state get reports: with a
// settle time, and a store that provides the settled read, the row's
// ReportedState (store.SettleRead's derivation, in the read's own statement);
// otherwise the row GetSpawn returns and its raw state, exactly as before
// b.3ie.
func readSpawnSettled(s GetStore, settle store.SettleRead, instanceID string) (Spawn, string, error) {
	if sr, ok := s.(settledSpawnReader); ok && settle.SettleMs > 0 {
		row, err := sr.GetSpawnSettled(instanceID, settle)
		return row, row.ReportedState, err
	}
	row, err := s.GetSpawn(instanceID)
	return row, row.State, err
}

// getSettled is Get with the reader's settle time and clock settle (b.3ie).
// state is the row's settled raw state; a store that observes displays adds
// the committed display as displayed_state, with since and state-specific
// detail, which keeps the previous display's while its exit or move settles.
// family_state is the stored family history, which settles
// independently. launch_started_at, and whether the permission requests are
// read and shown, key on the raw state (permission requests are never
// debounced). Active checks inspect only this row; family state uses stored
// contributions. It never waits for a state to settle.
func getSettled(s GetStore, v RelayView, settle store.SettleRead, instanceID string) (SpawnRow, error) {
	return getSettledSelected(s, v, settle, instanceID, nil)
}

// getSettledSelected also reports successful initial Row selection when selected
// is non-nil. GetMany distinguishes an unknown input ID from a later failure
// without wrapping or replacing errors; getSettled keeps its existing seam.
func getSettledSelected(s GetStore, v RelayView, settle store.SettleRead, instanceID string, selected *bool) (SpawnRow, error) {
	if concrete, ok := s.(*store.Store); ok {
		s = concrete.WithRecoveryTickSource("ad_recovery")
	}
	if _, checked := s.(*activeReadStore); !checked {
		delivery := store.NewBusySendDeliveries()
		refresh := activeRefresh(s, settle, false, delivery)
		rows, err := refresh([]string{instanceID}, nil)
		if err != nil {
			return emptySpawnRow(), err
		}
		if len(rows) != 1 {
			return emptySpawnRow(), fmt.Errorf("%w: %s", store.ErrSpawnNotFound, instanceID)
		}
		if selected != nil {
			*selected = true
		}
		run := checkActiveRows(context.Background(), s, v, settle, rows, refresh, true, delivery)
		out, err := getSettled(run, run.view, settle, instanceID)
		finishErr := run.finish()
		if err != nil {
			return emptySpawnRow(), err
		}
		if finishErr != nil {
			return emptySpawnRow(), finishErr
		}
		return out, nil
	}
	row, reported, err := readSpawnSettled(s, settle, instanceID)
	if err != nil {
		return emptySpawnRow(), err
	}
	notes, err := notesOf(s, row.InstanceID)
	if err != nil {
		return emptySpawnRow(), err
	}
	out := SpawnRow{
		RowVersion:              row.RowVersion,
		LastTurnErrored:         codexLastTurnErrored(row),
		BusySend:                row.BusySend,
		Context:                 contextOf(row.ContextEvidence()),
		InstanceID:              row.InstanceID,
		ParentID:                row.ParentID,
		State:                   reported,
		FailureReason:           nullableField(row.FailureReason(settle)),
		FamilyState:             row.FamilyState,
		IdleScreenAvailability:  idleScreenAvailability(row.Agent),
		CWD:                     row.CWD,
		Agent:                   row.Agent,
		IntegrationMode:         integrationMode(row.Agent),
		TmuxSessionName:         row.TmuxSessionName,
		TmuxSocket:              row.Identity.Socket,
		AgentArgs:               row.AgentArgs,
		RelayMode:               row.RelayMode,
		JSONLPath:               row.JSONLPath,
		SessionID:               row.SessionID,
		Labels:                  row.Labels,
		Notes:                   notes,
		StartedAt:               row.StartedAt,
		LastSeenAt:              row.LastSeenAt,
		StateChangedAt:          millisToUTC(row.StateChangedMillis),
		EndedAt:                 row.EndedAt,
		LaunchStartedAt:         launchStartedAt(row.State, row.LaunchStartedAtMillis),
		LivenessUnverifiedSince: nullableTimestamp(row.LivenessUnverifiedSince),
		LivenessNote:            nullableString(row.LivenessNote),
		PermissionRequests:      []PermissionRequestInfo{},
		UnprovenRequests:        []PermissionRequestInfo{},
		PriorSessions:           []PriorSession{},
	}
	out.ReadinessUnavailable = readinessUnavailable(s, row)
	out.ProcessLiveness, out.Confirmations = mainFields(s, row, settle)
	observation, err := busySendObservationOf(s, row)
	if err != nil {
		return emptySpawnRow(), err
	}
	if observation != nil {
		out.AgentDefaults, out.Delivery = agentDefaultsOf(observation.Defaults), busySendDeliveryOf(observation)
		out.DeliveryCapabilities = deliveryCapabilitiesOf(observation)
	}

	// b.v2c AC6/AC8: surface the visible history (the current life's archived
	// sessions minus the entry for the row's current session id) and derive
	// the operator-facing transcript status from it, so "no history in this
	// life" is distinguishable from "history exists under a different session
	// id".
	lifeHistory, err := s.ListSessionHistory(instanceID, row.LifeNumber)
	if err != nil {
		return emptySpawnRow(), err
	}
	history := visibleHistory(row, lifeHistory)
	for _, h := range history {
		out.PriorSessions = append(out.PriorSessions, PriorSession{
			SessionID:  h.SessionID,
			JSONLPath:  h.JSONLPath,
			RecordedAt: h.RecordedAt,
		})
	}
	out.TranscriptStatus = deriveTranscriptStatus(row.SessionID, row.JSONLPath, len(history))
	// Normalize: callers reading `agent_args:null` cannot distinguish
	// from `[]`; always emit a non-nil slice for the JSON output.
	if out.AgentArgs == nil {
		out.AgentArgs = []string{}
	}
	if out.Labels == nil {
		out.Labels = map[string]string{}
	}

	// The raw state decides the request lists: permission requests are not
	// debounced (b.3ie), so the settled state can be any state, even ended or
	// missing, while the raw check_permission shows its open requests.
	j := newRelayJudge(v)
	familyReader, hasFamily := familyPromptReaderOf(s)
	if hasFamily {
		out.OutstandingPrompts = []OutstandingPrompt{}
	}
	var judged *judgedRequestSet
	if !finishedState(row.State) {
		judged, err = readJudgedRequests(s.PermissionRequestsForSpawn, j, instanceID)
		if err != nil {
			return emptySpawnRow(), err
		}
		open, unproven, prompts := judgedSpawnInfos(judged, j, row)
		if row.State == store.StateCheckPermission {
			out.PermissionRequests = open
		}
		out.UnprovenRequests = unproven
		if hasFamily {
			out.OutstandingPrompts = prompts
		}
	}
	now := j.now()
	slots := goneSlotsOf(nil, out.PermissionRequests, row.Agent, row.RelayMode, now)
	attempted, err := recordGone(s, now, readerLockWait, goneSlotsOf(slots, out.UnprovenRequests, row.Agent, row.RelayMode, now))
	if hasFamily {
		var familyErr error
		out.FamilyOutstandingPrompts, familyErr = readFamilyPromptInfos(familyReader, j, instanceID)
		// D4 retains earlier row/request fields. D6 also makes own prompts
		// unknown for stored relay-off Claude/Codex rows, whose off records
		// are available only from this Family reading, even on terminal rows.
		if errors.Is(familyErr, store.ErrStoreBusy) {
			if row.RelayMode == "off" && (row.Agent == store.AgentClaude || row.Agent == store.AgentCodex) {
				out.OutstandingPrompts = nil
			}
		} else if familyErr != nil {
			return emptySpawnRow(), familyErr
		} else {
			out.OutstandingPrompts = mergeOwnRelayOffPrompts(out.OutstandingPrompts, out.FamilyOutstandingPrompts, instanceID)
		}
	}

	// A store that does not observe permissions keeps the state computed
	// above, with no state detail, as list does.
	if _, observes := s.(needsIntelligenceStore); !observes {
		return out, nil
	}
	// The observation reuses the requests read above while no write has been
	// attempted over them; after a busy write it attempts none of its own.
	read := permissionRead{storeBusy: errors.Is(err, store.ErrStoreBusy)}
	if !attempted {
		read.requests = judged
	}
	display, families, _, _ := observeDisplay(s, v, settle, row, read)
	out.StateDetail, out.FamilyState = stateDetail(display), familyOf(row, families)

	return out, nil
}

// Get returns the full DB row for a tracked Spawn: state, cwd, tmux session
// name, relay mode, session id, labels, timestamps, and (when applicable) the
// open permission-requests slice, each request with its delivery facts
// (delivery, confirm_by, hook_alive, hook_gone_at, attempted_decision,
// attempted_at, tool_use_id, pane_answer, pane_as, proven_gone_at,
// proven_gone_how, unproven_since). On a row that is not ended or missing it
// carries unproven_requests: every permission request Claude Code has not
// proven gone, closed in agent-director's records or not (a Cursor request of
// an earlier launch excepted), each with the same facts; while one is listed,
// a plain send-keys without a pane hash, and pause, are refused. On a
// raw live row outstanding_prompts merges those relay-on requests with its own
// relay-off records from the later Family reading. Each has an opaque identity,
// nullable reported subagent ID and kind open or answered_may_still_show.
// Relay-on entries nest the identical full request; off entries stay open with
// request null. Raw ended and missing owners contribute none. family_outstanding_prompts
// includes own and descendant prompts from raw-live owners, through terminal
// intermediates, ordered by requested_at, owner instance_id, on before off,
// then numeric source ID. Its later read/judge/read follows the own fallback
// attempt, writes nothing and preserves hook_gone_at as stored then; own
// relay-on prompts retain their earlier reading. A busy Family Read leaves
// family_outstanding_prompts null and also outstanding_prompts null exactly on
// stored relay-off Claude/Codex rows (unknown: read again), preserving earlier
// row/request fields. Both arrays are non-null on
// failures; package-level Get leaves both nil on custom-store success without
// the Family Read. Other Family errors and all JRS errors fail the call. On a
// pending row it also carries launch_started_at, when the agent's launch
// began. When the row records one, it carries tmux_socket, the tmux socket
// the row's latest launch uses, in any state. prior_sessions and
// transcript_status come from the current life's history only. Same-agent
// reuse retains it; an agent switch or switch back starts a new life and
// hides earlier lives. Resume selects the current session of the Target
// or the named Source, never an entry from prior_sessions.
// With [state] settle_ms set, state is the settled state: a hook-written
// change shows only once it has held that long, the last settled state until
// then. Entering, leaving or moving between Displayed States instead times
// settle_ms from the read or sweep check that commits its candidate and shows, in
// displayed_state, from a later successful check that commits it; until then
// displayed_state, since and detail stay the previous display's. Terminal
// states and command-driven changes show at once. family_state settles
// independently. The permission requests and launch_started_at follow the
// live state.
// Get never waits for the store's write lock, nor for a state to settle. Like
// [Client.Status] it samples a working Claude or Codex row's own pane for
// idle_screen and carries idle_screen_availability.
//
// CLI: agent-director get
//
// Errors:
//   - [ErrInvalidFlags]: instance_id is empty; no row is read.
//   - [ErrSpawnNotFound]: no row exists for instanceID.
//   - [ErrStoreBusy]: a zero-wait store read selecting the row, or projecting
//     its checked result, did not finish within its bound: another operation
//     of this process held the store's operation slot or connection (another
//     call's, or an earlier one of this call; an operation keeps them until it
//     is disposed), another connection held a lock the read needed, or the
//     read ran out of time.
//
// Nondeterminism: the delivery facts depend on the clock and on whether each
// request's relay hook process runs; with a settle time, so does the state.
func (c *Client) Get(instanceID string) (SpawnRow, error) {
	if err := c.checkClosed(); err != nil {
		return emptySpawnRow(), err
	}
	if instanceID == "" {
		return emptySpawnRow(), fmt.Errorf("%w: get: instance_id is required", ErrInvalidFlags)
	}
	return getSettled(c.readStore(), c.relayView(), c.settleRead(), instanceID)
}

// Compile-time assertion that *store.Store provides the settled read the
// Client's get uses with a settle time.
var _ settledSpawnReader = (*store.Store)(nil)
