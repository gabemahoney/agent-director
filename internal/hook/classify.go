package hook

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/gabemahoney/agent-director/internal/store"
)

// Tool name carve-outs.
//
// AskUserQuestion is the only PreToolUse matcher whose tool_name routes
// to a distinct state (`ask_user`). All other tool names collapse to
// `working` per SRD §5.2.
const ToolAskUserQuestion = "AskUserQuestion"

// NotificationTypeIdlePrompt is the notification_type of Claude Code's
// idle-prompt Notification. Claude Code sends it only while its main agent is
// idle at the prompt, no main-agent turn running, once
// messageIdleNotifThresholdMs (60 s by default) has passed since the last turn
// ended (b.svb). Idle is the main agent's alone: before Claude Code 2.1.288
// (anthropics/claude-code#93672) it also fires while a background subagent is
// still running, and a row that subagent's hook moved to working then reads
// waiting, its tool possibly still running, until the subagent's next tool
// hook. Every other notification_type (permission_prompt, auth_success,
// elicitation_dialog, ...) is a soft refresh.
const NotificationTypeIdlePrompt = "idle_prompt"

// b.syg stub: implemented in the fix round
// EventNamePreCompact names the future covered Claude compaction-start hook.
// It deliberately remains an unknown soft refresh until the fix round.
const EventNamePreCompact = "PreCompact"

// b.syg stub: implemented in the fix round
// EventNamePostCompact names the future covered Claude compaction-end hook.
// It deliberately remains an unknown soft refresh until the fix round.
const EventNamePostCompact = "PostCompact"

// terminalSessionEndReasons enumerates the SessionEnd reason / matcher
// values that indicate the Claude Code session truly exited. Everything
// else — including missing-reason, "clear", "compact", auto-compaction —
// is treated as a soft-refresh.
//
// b.pmn: the original policy ("treat SessionEnd as ended unless reason
// matches a known soft set") caused false-positives because Claude Code's
// actual payload for auto-compaction doesn't include `reason: "compact"`
// in the form the classifier expected. Inverting the policy is safer:
// false-negatives on a real exit are caught by `find-missing` reaping
// the row when the tmux session disappears; false-positives on a soft
// event break monitors and orchestrators that act on `ended`.
var terminalSessionEndReasons = map[string]bool{
	"logout":            true,
	"prompt_input_exit": true,
	"exit":              true,
}

// payload is the common shape the classification tables read and the strict
// wire shape for Codex and Cursor. Missing fields have their zero values;
// non-string values fail decoding, except null, which leaves a string alone.
// Claude's decoder keeps that rule for the ten SR-5.1 classifier fields and
// treats non-string values of the other optional fields as absent.
//
// SessionEnd carries the exit cause in one of several field names across
// Claude Code versions (`reason`, `matcher`, `endReason`). We accept all
// three so the classifier remains stable across upstream payload renames.
type payload struct {
	Source string `json:"source"`
	Origin string `json:"origin"` // Cursor gateway protocol attribution only
	// Claude Code's standard field name. The SRD's test examples use
	// `event_name`; we accept both so the surface is forgiving.
	HookEventName  string `json:"hook_event_name"`
	EventName      string `json:"event_name"`
	ToolName       string `json:"tool_name"`
	Reason         string `json:"reason"`
	Matcher        string `json:"matcher"`
	EndReason      string `json:"endReason"`
	TranscriptPath string `json:"transcript_path"`
	AgentID        string `json:"agent_id"`
	// NotificationType is a Notification's kind; see
	// NotificationTypeIdlePrompt.
	NotificationType string `json:"notification_type"`
	// ToolUseID is a tool event's tool_use_id (PreToolUse, PostToolUse,
	// PostToolUseFailure, PermissionRequest).
	ToolUseID string `json:"tool_use_id"`
	// SessionID is the payload's session_id: Codex's session id (SR-6.3), the
	// one a Codex hook's session is recorded by. Claude's session id is the
	// transcript path's basename; Claude's table passes this one on only as
	// ClassifyResult.PayloadSessionID, for busy send's delivery authority.
	SessionID string `json:"session_id"`
	// TurnID is the payload's turn_id: the Codex turn the hook belongs to
	// (b.x72). Only Codex's table reads it.
	TurnID string `json:"turn_id"`
	// Prompt is a UserPromptSubmit's prompt text. Only Claude's table reads
	// it, for the main agent's take evidence (recordClaudeSighting).
	Prompt   string `json:"prompt"`
	PromptID string `json:"-"` // Decoded only by Claude's tolerant wire type.
}

// decodePayload applies the agent's classification type policy. Cursor and
// invalid agents also use it for peeking; ClassifyEvent rejects invalid agents
// through ResolveAgent before decoding.
func decodePayload(agent string, raw []byte) (payload, error) {
	var p payload
	if agent == "" || agent == store.AgentClaude {
		err := decodeClaudePayload(raw, &p)
		return p, err
	}
	err := json.Unmarshal(raw, &p)
	return p, err
}

// decodeClaudePayload leaves fields outside SR-5.1's closed classifier list
// absent when they are not strings. Keep the local wire type named payload
// and its classifier fields directly declared: encoding/json includes the
// type name and field path in errors, which must match the strict decoder.
func decodeClaudePayload(raw []byte, dst *payload) error {
	type payload struct {
		Source           json.RawMessage `json:"source"`
		Origin           json.RawMessage `json:"origin"`
		HookEventName    string          `json:"hook_event_name"`
		EventName        string          `json:"event_name"`
		ToolName         string          `json:"tool_name"`
		Reason           string          `json:"reason"`
		Matcher          string          `json:"matcher"`
		EndReason        string          `json:"endReason"`
		TranscriptPath   string          `json:"transcript_path"`
		AgentID          string          `json:"agent_id"`
		NotificationType string          `json:"notification_type"`
		ToolUseID        string          `json:"tool_use_id"`
		SessionID        json.RawMessage `json:"session_id"`
		TurnID           json.RawMessage `json:"turn_id"`
		Prompt           json.RawMessage `json:"prompt"`
		PromptID         json.RawMessage `json:"prompt_id"`
	}
	var p payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	dst.Source = rawString(p.Source)
	dst.Origin = rawString(p.Origin)
	dst.HookEventName = p.HookEventName
	dst.EventName = p.EventName
	dst.ToolName = p.ToolName
	dst.Reason = p.Reason
	dst.Matcher = p.Matcher
	dst.EndReason = p.EndReason
	dst.TranscriptPath = p.TranscriptPath
	dst.AgentID = p.AgentID
	dst.NotificationType = p.NotificationType
	dst.ToolUseID = p.ToolUseID
	dst.SessionID = rawString(p.SessionID)
	dst.TurnID = rawString(p.TurnID)
	dst.Prompt = rawString(p.Prompt)
	dst.PromptID = rawString(p.PromptID)
	return nil
}

// sessionEndCause picks the best-available exit-cause field from a
// SessionEnd payload — `reason` first, then `matcher`, then `endReason`.
// Returns the empty string when none are present (in which case the
// classifier defaults to soft-refresh; see terminalSessionEndReasons).
func (p payload) sessionEndCause() string {
	if p.Reason != "" {
		return p.Reason
	}
	if p.Matcher != "" {
		return p.Matcher
	}
	return p.EndReason
}

// eventName picks the best-available event name from the payload — Claude
// Code's `hook_event_name` first, the SRD test fixtures' `event_name`
// second. Empty if neither present.
func (p payload) eventName() string {
	if p.HookEventName != "" {
		return p.HookEventName
	}
	return p.EventName
}

// ErrInvalidAgent is returned (wrapped) by ResolveAgent and ClassifyEvent for
// an agent value other than empty, "claude", "codex" or "cursor".
var ErrInvalidAgent = errors.New("hook: invalid --agent")

// ResolveAgent maps the hook verb's raw --agent value to the agent whose
// classification table applies (SR-6.1): the empty string, which a hook entry
// written before --agent existed carries, is claude; claude, codex and cursor are
// themselves; anything else is ErrInvalidAgent (a hook failure).
func ResolveAgent(raw string) (string, error) {
	switch raw {
	case "", store.AgentClaude:
		return store.AgentClaude, nil
	case store.AgentCodex:
		return store.AgentCodex, nil
	case store.AgentCursor:
		return store.AgentCursor, nil
	}
	return "", fmt.Errorf("%w: %q (want claude, codex or cursor)", ErrInvalidAgent, raw)
}

// ClassifyResult is the typed outcome of one classification pass. Callers
// use NewState / SoftRefresh / SessionID to drive the gated row write, and
// EventName for telemetry / log lines on unknown events.
type ClassifyResult struct {
	// BatchCalls is present only for a valid main Claude batch callback.
	// A batch is completion evidence, never a state report or a tool ID claim.
	BatchCalls []store.ClaudeBatchCall
	// PromptID correlates a main Claude start or end, never input authority.
	PromptID string
	// Agent is the agent whose table classified the hook: store.AgentClaude,
	// store.AgentCodex or store.AgentCursor.
	Agent string

	// SubagentCapture is true when the hook feeds subagent capture (b.xjn;
	// subagent.go): Claude's table sets it, Codex's never does; Codex rows
	// do not track subagents. The subagent helpers read it, so the hook path
	// branches on the agent nowhere but the classifier.
	SubagentCapture bool

	// EndReport is true for a Codex SessionEnd without an agent_id (SR-6.5),
	// whatever its reason: a hook from the row's own agent process says the
	// session ended. The write records it (end_reported_at) and keeps the
	// state; SoftRefresh is true alongside it, so a writer that does not act
	// on EndReport makes the soft refresh.
	EndReport bool

	// HealsTranscript is true when an applied write of the hook may heal the
	// row's NULL jsonl_path from the payload's path: Claude and Codex hooks
	// without an agent_id. Claude state reads and sweeps also try recovery.
	HealsTranscript bool
	// CodexStartup is fresh-history origin, never inferred from rollout metadata.
	CodexStartup bool

	// EventName is the canonical event name as parsed from the payload.
	// Empty when the payload had no event-name field at all.
	EventName string

	// NewState is the post-event row state. Empty when SoftRefresh is true
	// (the row stays in its current state and only last_seen_at is bumped).
	NewState string

	// SoftRefresh is true for events that should bump last_seen_at without
	// changing state — SessionEnd reason=clear|compact, Notification, and unknown events.
	// An idle-prompt Notification keeps it true as well; see WaitingIfWorking.
	// A Claude/Codex SessionStart source=compact also sets it: its identity
	// write keeps working/check_permission/ask_user, but still reports a
	// pending, ended or missing row in as waiting.
	SoftRefresh bool

	// WaitingIfWorking is true for the main agent's idle-prompt Notification
	// (notification_type idle_prompt, no agent_id; b.svb): a row that is
	// working when the write lands returns to waiting, as does a row with
	// relay_mode on in check_permission none of whose permission requests
	// still awaits an answer (b.146 problem 3), a row in any other state gets
	// the soft
	// refresh, and every applied write records idle_since. The idle prompt
	// means the main agent's turn
	// has ended, so a working row was left there by a hook with no Stop after
	// it, such as a PreToolUse from a background fork after the turn's Stop
	// or, before Claude Code 2.1.288, from a background subagent still
	// running (see NotificationTypeIdlePrompt). SoftRefresh stays true alongside it, so a writer that does not act on
	// WaitingIfWorking makes the soft refresh.
	WaitingIfWorking bool

	// SessionID is the basename-without-extension of transcript_path, for
	// every event whose payload carries the path. It is recorded, never a
	// gate (SR-22.9): SessionStart writes it to spawns.session_id
	// (SRD §8.3), an applied ordinary hook writes it when the row records no
	// session id yet and the hook carries no AgentID, and ad.hook.ignored
	// reports it as hook_session_id (SR-14). A Codex result takes it from the
	// payload's session_id instead (SR-6.3), and has none for a hook with an
	// agent_id, which records no session id or path. A Claude result also
	// carries the payload's session_id as PayloadSessionID, for busy send's
	// delivery authority only.
	SessionID string
	// SessionStartSource selects only the measured startup/resume re-wake
	// framing. It supplies no ownership or lifecycle authority.
	SessionStartSource string

	// TranscriptPath is the full hook-reported transcript_path, for every
	// event. It is written verbatim to spawns.jsonl_path (SR-9.1) with the
	// session id it names, independent of whether the basename SessionID
	// extraction succeeded. Empty means "don't write the column".
	TranscriptPath string

	// UnknownEvent is true when the payload's event name does not match
	// any documented value. Production callers log this at info level so
	// upstream Claude Code additions surface in operator logs.
	UnknownEvent bool

	// ToolName is the tool_name field from the payload verbatim. Empty when
	// the payload carried no tool_name. Used by trail emission (SR-A-2.1)
	// to populate the top-level tool_name field.
	ToolName string

	// AgentID is the payload's agent_id verbatim: non-empty when the hook
	// comes from a subagent or an in-process teammate running inside the
	// agent's own process (SR-22.9; WD 2026-09-30b). agent_type alone (a
	// session started with --agent) does not mark one and is not read.
	AgentID string

	// ToolUseID is the payload's tool_use_id verbatim; empty when it carried
	// none. A PostToolUse or PostToolUseFailure carrying it closes the
	// fallen-back permission request with the same tool_use_id (ToolRan;
	// b.146 rule 13) and proves every request with it gone (b.146 step 2c).
	// Claude's PermissionRequest carries none, so neither ever matches a
	// request the relay hook recorded (b.wbs).
	ToolUseID string

	// MainThread is true for a Codex hook from the row's main thread (b.x72):
	// one with no agent_id whose transcript file name carries its session id
	// (a /review thread's hook has its own rollout and is not one). Only such
	// a hook records the row's turn. Never true for a Claude or Cursor result.
	MainThread bool
	// TurnID is a main-thread Codex hook's turn: the payload's turn_id, empty
	// when it carried none or one longer than store.MaxCodexTurnBytes. Handle
	// records it (codexTurnGate).
	TurnID string

	// Prompt is a Claude main-agent UserPromptSubmit's prompt text verbatim
	// (no agent_id), for AD's own sighting of a wake it issued (SR-3.5); empty
	// for every other hook. It is never logged or written to the row.
	Prompt string

	// PayloadSessionID is a Claude payload's own session_id verbatim, which
	// busy send's delivery authority requires to agree with SessionID when
	// present (claudeCallbackSession); lifecycle tracking never reads it.
	PayloadSessionID string
}

// ToolRan reports whether the result is a PostToolUse or PostToolUseFailure
// carrying a tool_use_id: Claude Code ran that tool use, so a permission
// dialog for it was answered allow (b.146 rule 13).
//
// Claude's and Codex's tool hooks carry a tool_use_id, but neither agent's
// PermissionRequest does, so their requests are recorded with none and no
// hook proves one's dialog gone this way (b.wbs; a Claude subagent's request
// is proven by its SubagentStop instead, SubagentStopped). It is never true
// for a Codex result.
func (r ClassifyResult) ToolRan() bool {
	return r.Agent == store.AgentClaude && r.ToolUseID != "" && (r.EventName == EventNamePostToolUse || r.EventName == EventNamePostToolUseFailure)
}

// The tool events whose hook means the tool ran (b.146 rule 13).
const (
	EventNamePostToolUse        = "PostToolUse"
	EventNamePostToolUseFailure = "PostToolUseFailure"
)

// EventNameStop is the main agent's end of turn.
const EventNameStop = "Stop"

// EventNameStopFailure is Claude's end of turn after an API error.
const EventNameStopFailure = "StopFailure"

// TurnEnded reports whether the result is the main agent's end of turn (b.146
// step 2c): a Stop, or the idle-prompt Notification (WaitingIfWorking), with
// no agent_id, a Claude StopFailure with no agent_id, or, for a Codex result,
// an Interrupt with no agent_id (Esc during a running turn, RN-8; SR-8.2).
// Claude Code sends its turn ends only once the main agent's turn has ended,
// and Codex sends its Interrupt
// only once the turn is cancelled, so no permission dialog the main agent
// asked before it is still waiting. A hook carrying an agent_id (a subagent or
// an in-process teammate) is not one: a background subagent can outlive the
// main turn, and an Interrupt that carries an agent_id (Codex never sends one,
// Q3) proves nothing. A Claude subagent's own turn end is SubagentStopped's,
// not this. A Claude result is never an Interrupt turn end:
// Claude's table does not know the event. Verified main Cursor Stop and
// Interrupt also supply turn-end proof; unknown/child origin supplies none.
// It covers no Cursor gateway request, which is never eligible: before the
// turn's Stop or a rotation's publication the gateway itself proves gone the
// turn's requests, answered or not, except one awaiting its deferred tool
// proof (store ProveCursorTurnEnded).
func (r ClassifyResult) TurnEnded() bool {
	if r.Agent == store.AgentCursor && r.UnknownEvent {
		return false
	}
	if r.AgentID != "" {
		return false
	}
	return r.EventName == EventNameStop || r.WaitingIfWorking ||
		(r.Agent == store.AgentClaude && r.EventName == EventNameStopFailure) ||
		((r.Agent == store.AgentCodex || r.Agent == store.AgentCursor) && r.EventName == EventNameInterrupt)
}

// SubagentStopped reports whether the result is a Claude subagent's end of
// turn (b.wbs): a SubagentStop carrying the subagent's agent_id. Claude Code
// sends it once that subagent has finished responding, so no permission dialog
// that subagent asked before it is still waiting; one resumed later starts a
// new turn under the same agent_id, whose requests come after this hook. It is
// never true for a Codex result (Codex rows do not track subagents, and its
// SubagentStop proves nothing) or a Cursor one.
func (r ClassifyResult) SubagentStopped() bool {
	return r.Agent == store.AgentClaude && r.AgentID != "" && r.EventName == EventNameSubagentStop
}

// SubagentLifecycle reports whether the result is a SessionStart or
// SessionEnd from a subagent or an in-process teammate (a non-empty
// AgentID). Such a hook changes nothing and is ignored as subagent_event
// (SR-22.9).
func (r ClassifyResult) SubagentLifecycle() bool {
	return r.AgentID != "" && (r.EventName == "SessionStart" || r.EventName == "SessionEnd")
}

// PeekEventName extracts the event name using Claude's event-only peek policy.
// Production callers with a reporting agent use PeekEventNameForAgent.
func PeekEventName(raw []byte) string {
	return PeekEventNameForAgent(store.AgentClaude, raw)
}

// PeekEventNameForAgent extracts the event name without applying a state
// table. Claude (including an empty agent) and Codex read only hook_event_name,
// falling back to event_name when the primary is empty, missing or null. An
// unrelated field's type error cannot hide a known PermissionRequest. Cursor
// and invalid agents retain their strict full decode. It runs before
// ResolveInstanceID so failClosed can gate its envelope from the first failure
// point. Invalid JSON or a type error in the selected event-name field returns
// "": an envelope for an unknown event risks b.45p. A wrong-typed primary never
// falls back to the alias.
func PeekEventNameForAgent(agent string, raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if agent == "" || agent == store.AgentClaude || agent == store.AgentCodex {
		// Separate typed projections preserve the classifier's case matching
		// and duplicate/null handling without decoding an unused alias.
		var primary struct {
			HookEventName string `json:"hook_event_name"`
		}
		if err := json.Unmarshal(raw, &primary); err != nil {
			return ""
		}
		if primary.HookEventName != "" {
			return primary.HookEventName
		}
		var alias struct {
			EventName string `json:"event_name"`
		}
		if err := json.Unmarshal(raw, &alias); err != nil {
			return ""
		}
		return alias.EventName
	}
	p, err := decodePayload(agent, raw)
	if err != nil {
		return ""
	}
	return p.eventName()
}

// ClassifyEvent applies the hook-event → state table of agent (store.AgentClaude,
// store.AgentCodex or store.AgentCursor; "" is claude): SRD §5.2's for Claude,
// SR-6.2's for Codex, or Cursor's gateway reports. Unknown event names are
// soft refreshes marked UnknownEvent. Claude treats non-string values of
// the optional non-classifier fields as absent; its ten classifier fields and
// all Codex/Cursor fields retain their string decode rules, including null.
//
// JSON syntax/type failures and an agent other than claude, codex or cursor
// (ErrInvalidAgent) are the only errors returned. The handler logs errors
// and exits 0; a relay-on failure emits deny only when the agent-aware peek
// identified PermissionRequest, even if an unrelated field failed decoding.
// An unidentified event still suppresses that envelope.
func ClassifyEvent(agent string, raw json.RawMessage) (ClassifyResult, error) {
	agent, err := ResolveAgent(agent)
	if err != nil {
		return ClassifyResult{}, err
	}
	if len(raw) == 0 {
		return ClassifyResult{Agent: agent, SubagentCapture: agent == store.AgentClaude, SoftRefresh: true}, nil
	}
	p, err := decodePayload(agent, raw)
	if err != nil {
		return ClassifyResult{}, err
	}
	if agent == store.AgentCursor {
		return classifyCursor(p), nil
	}
	if agent == store.AgentCodex {
		return classifyCodex(p), nil
	}
	res := classifyClaude(p)
	if res.EventName == EventNamePostToolBatch {
		res.BatchCalls = decodeClaudeBatch(raw)
	}
	return res, nil
}

// Malformed or unattributed batches retain the existing steer path, but grant
// no permission proof. Presence of agent_id (even null/empty) excludes proof.
func decodeClaudeBatch(raw []byte) []store.ClaudeBatchCall {
	var batch struct {
		AgentID json.RawMessage         `json:"agent_id"`
		Calls   []store.ClaudeBatchCall `json:"tool_calls"`
	}
	if json.Unmarshal(raw, &batch) != nil || len(batch.AgentID) != 0 {
		return nil
	}
	for _, call := range batch.Calls {
		if call.ToolName == "" || !json.Valid(call.ToolInput) {
			return nil
		}
	}
	return batch.Calls
}

// classifyClaude is Claude's table (SRD §5.2). Claude's session id is the
// transcript path's basename.
func classifyClaude(p payload) ClassifyResult {
	res := ClassifyResult{
		Agent:            store.AgentClaude,
		SubagentCapture:  true,
		HealsTranscript:  p.AgentID == "",
		EventName:        p.eventName(),
		ToolName:         p.ToolName,
		SessionID:        extractSessionID(p.TranscriptPath),
		TranscriptPath:   p.TranscriptPath,
		AgentID:          p.AgentID,
		ToolUseID:        p.ToolUseID,
		PayloadSessionID: p.SessionID,
	}

	switch res.EventName {
	case "SessionStart":
		res.SessionStartSource = p.Source
		if p.Source == "compact" {
			// Compaction continues the turn. The SessionStart identity write
			// still applies, preserving a live turn's state.
			res.SoftRefresh = true
		} else {
			res.NewState = store.StateWaiting
		}
	case "UserPromptSubmit":
		res.NewState = store.StateWorking
		if p.AgentID == "" {
			res.Prompt = p.Prompt
			if store.ValidClaudePromptID(p.PromptID) {
				res.PromptID = p.PromptID
			}
		}
	case "PreToolUse":
		if p.ToolName == ToolAskUserQuestion {
			res.NewState = store.StateAskUser
		} else {
			res.NewState = store.StateWorking
		}
	case EventNamePostToolUse, EventNamePostToolUseFailure:
		// The tool ran (and, for PostToolUseFailure, failed): the turn goes
		// on, as after PostToolUse.
		res.NewState = store.StateWorking
	case EventNameStop:
		res.NewState = store.StateWaiting
	case EventNameStopFailure:
		// Child and helper failures carry their own query's agent_id even
		// when they share the parent's session. They do not end its turn.
		if p.AgentID == "" {
			res.NewState = store.StateWaiting
		} else {
			res.SoftRefresh = true
		}
	case "Notification":
		// b.svb: the main agent's idle-prompt Notification returns a working
		// row, or a relayed check_permission row with no request that still
		// awaits an answer (b.146 problem 3), to waiting (before Claude Code 2.1.288
		// also while a background subagent still runs; see
		// NotificationTypeIdlePrompt); any other Notification, and an idle
		// prompt from a subagent or in-process teammate, is a soft refresh.
		res.SoftRefresh = true
		res.WaitingIfWorking = p.NotificationType == NotificationTypeIdlePrompt && p.AgentID == ""
	case "PermissionRequest":
		res.NewState = store.StateCheckPermission
	case EventNameSubagentStart, EventNameSubagentStop:
		// b.xjn: a subagent's start or stop keeps the row's state and bumps
		// last_seen_at, as a soft refresh does. It is a known event (no
		// unknown-event log line); Handle routes it to the subagent write.
		res.SoftRefresh = true
	case EventNameFileChanged:
		// Busy send's owned wake (SR-3.4): not a state report. Handle routes
		// it to handleClaudeWake, which writes no state.
		res.SoftRefresh = true
	case EventNamePostToolBatch:
		// Busy send's owned steer (SR-3.4): a tool boundary, not a state
		// report or turn start/end. Handle proves eligible matching main
		// requests gone before the covered steer, without writing state.
		res.SoftRefresh = true
	case "SessionEnd":
		// b.pmn: soft-refresh by default. Only mark `ended` on known-
		// terminal causes. Empty/unknown causes (which Claude Code emits
		// during auto-compaction and other non-terminal SessionEnd fires)
		// stay at the current state; find-missing reaps the row if the
		// tmux session genuinely disappeared.
		if terminalSessionEndReasons[p.sessionEndCause()] {
			res.NewState = store.StateEnded
		} else {
			res.SoftRefresh = true
		}
	default:
		// Unknown event name. Soft-refresh so we still bump last_seen_at
		// (the Spawn is at least alive enough to fire hooks), and flag for
		// info-log so the operator notices a new Claude Code event.
		res.SoftRefresh = true
		res.UnknownEvent = true
	}
	if p.AgentID == "" && res.TurnEnded() && store.ValidClaudePromptID(p.PromptID) {
		res.PromptID = p.PromptID
	}
	return res
}

// EventNameInterrupt is Codex's Esc during a running turn (RN-8).
const EventNameInterrupt = "Interrupt"

// classifyCodex is Codex's table (SR-6.2, MC-6), for payloads shaped like the
// probe's captures:
//
//   - SessionStart → waiting, or a soft refresh for source=compact (the
//     identity write still reports pending/ended/missing in as waiting);
//     UserPromptSubmit, PreToolUse and PostToolUse →
//     working, whatever the tool (`request_user_input` and
//     `request_user_input_async` included: a Codex row is never ask_user);
//     Stop → waiting;
//   - Interrupt without an agent_id → waiting, and a turn end for the relay's
//     proofs (TurnEnded); with one → a soft refresh that proves nothing
//     (Codex never sends it; the rule is a safety net, Q3);
//   - PermissionRequest → check_permission;
//   - SessionEnd without an agent_id → the end report (EndReport), whatever
//     its reason: no state; with an agent_id it is a subagent lifecycle event
//     Handle ignores;
//   - everything else (Notification, PostToolUseFailure, SubagentStart,
//     SubagentStop, unknown) → a soft refresh, never WaitingIfWorking.
//
// The session id is the payload's session_id, none for a hook with an
// agent_id (it records no session id or path). The transcript path is the
// rollout's, verbatim. The turn is the payload's turn_id, for a main-thread
// hook only (ClassifyResult.MainThread, TurnID). No Codex result is a
// SubagentCapture or a ToolRan: a Codex PostToolUse or PostToolUseFailure
// reaches neither the tool-ran proof nor the PostToolUse close, whatever
// tool_use_id it carries (ToolRan).
func classifyCodex(p payload) ClassifyResult {
	res := ClassifyResult{
		Agent:           store.AgentCodex,
		EventName:       p.eventName(),
		ToolName:        p.ToolName,
		SessionID:       p.SessionID,
		TranscriptPath:  p.TranscriptPath,
		AgentID:         p.AgentID,
		ToolUseID:       p.ToolUseID,
		HealsTranscript: p.AgentID == "",
		CodexStartup:    p.AgentID == "" && p.eventName() == "SessionStart" && p.Source == "startup",
	}
	if p.AgentID != "" {
		res.SessionID = ""
	}
	res.MainThread = res.SessionID != "" && strings.Contains(filepath.Base(p.TranscriptPath), res.SessionID)
	if res.MainThread && len(p.TurnID) <= store.MaxCodexTurnBytes {
		res.TurnID = p.TurnID
	}

	switch res.EventName {
	case "SessionStart":
		if p.Source == "compact" {
			res.SoftRefresh = true
		} else {
			res.NewState = store.StateWaiting
		}
	case EventNameStop:
		res.NewState = store.StateWaiting
	case "UserPromptSubmit", EventNamePreToolUse, EventNamePostToolUse:
		res.NewState = store.StateWorking
	case EventNameInterrupt:
		if p.AgentID == "" {
			res.NewState = store.StateWaiting
		} else {
			res.SoftRefresh = true
		}
	case "PermissionRequest":
		res.NewState = store.StateCheckPermission
	case "SessionEnd":
		res.SoftRefresh = true
		res.EndReport = p.AgentID == ""
	case "Notification", EventNamePostToolUseFailure, EventNameSubagentStart, EventNameSubagentStop:
		res.SoftRefresh = true
	default:
		res.SoftRefresh = true
		res.UnknownEvent = true
	}
	return res
}

// extractSessionID parses the basename-without-extension of transcript_path
// per SRD §8.3. Empty input or a path that's just a dotfile collapses to
// "", which the handler treats as "don't write the column" — we never want
// to overwrite a known session_id with garbage.
func extractSessionID(transcriptPath string) string {
	if transcriptPath == "" {
		return ""
	}
	base := filepath.Base(transcriptPath)
	if base == "/" || base == "." || base == "" {
		return ""
	}
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		base = base[:i]
	}
	// A UUID looks like 8-4-4-4-12 = 36 chars; we don't enforce that here
	// (Claude Code occasionally rotates the format) but reject obviously
	//-bogus values like "..".
	if base == "." || base == ".." {
		return ""
	}
	return base
}

// Cursor reports are a closed lifecycle subset. Child/unknown-origin updates
// never become main-session or main-turn proof.
func classifyCursor(p payload) ClassifyResult {
	r := ClassifyResult{Agent: store.AgentCursor, EventName: p.eventName(), SessionID: p.SessionID, TranscriptPath: p.TranscriptPath, AgentID: p.AgentID}
	if p.AgentID != "" || p.Origin != "main" {
		r.UnknownEvent = true
		r.SessionID = ""
		r.TranscriptPath = ""
		r.SoftRefresh = true
		return r
	}
	switch r.EventName {
	case "SessionStart", "Stop", "Interrupt":
		r.NewState = store.StateWaiting
	case "UserPromptSubmit":
		r.NewState = store.StateWorking
	case "SessionEnd":
		if p.Reason == "prompt_input_exit" {
			r.NewState = store.StateEnded
		} else {
			r.SoftRefresh = true
		}
	default:
		r.SoftRefresh = true
		r.UnknownEvent = true
	}
	return r
}
