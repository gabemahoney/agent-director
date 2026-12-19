package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/cursorpolicy"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/trail"
)

// HookStore is the narrow store surface the handler needs. Production
// callers pass *store.Store; tests can pass a stub to drive failure
// branches (DB-unreachable, etc.) without scripting SQLite errors.
//
// Every write takes the hook's store.HookGate and reports store.HookApplied
// (SR-22.9): the gate is a condition of each write's own statement. GetSpawn
// gives SessionStart the snapshot it examines (SR-5.3) and ad.hook.ignored
// its row fields (SR-14). A relayed PermissionRequest also needs the relay
// writes (RelayStore), which *store.Store has.
type HookStore interface {
	GetSpawn(instanceID string) (store.Spawn, error)
	ApplyHookTransition(instanceID string, gate store.HookGate, newState string, softRefresh bool, triggeringEventName, jsonlPath string, jsonlPresent bool) (store.HookApplied, error)
	RecordSessionStartIdentity(instanceID string, gate store.HookGate, jsonlPath string, jsonlPresent bool) (applied store.HookApplied, snapshotChanged bool, err error)
	GetPermissionRequest(instanceID, requestToken string) (store.PermissionRow, error)
}

// outcomeTransitioner is an optional extension of HookStore. *store.Store
// satisfies it; test doubles that don't implement it receive
// store.UpsertNoChange as a conservative fallback for the trail field.
type outcomeTransitioner interface {
	ApplyHookTransitionResult(instanceID string, gate store.HookGate, newState string, softRefresh bool, triggeringEventName, jsonlPath string, jsonlPresent bool) (store.UpsertOutcome, store.HookApplied, error)
}

// relayOffRecorder adds prompt recording to the ordinary transition's existing
// transaction. Production always takes it; narrow HookStore doubles retain
// their ordinary transition fallback.
type relayOffRecorder interface {
	ApplyRelayOffPermission(instanceID string, gate store.HookGate, prompt store.RelayOffPrompt, jsonlPath string, jsonlPresent bool) (store.UpsertOutcome, store.HookApplied, error)
}

// relayOffProver deletes observational prompts without touching relay requests.
// A narrow double without it proves nothing.
type relayOffProver interface {
	ProveRelayOffPromptsGone(instanceID string, gate store.HookGate, proof store.RequestProof) (int64, error)
}

var _ relayOffRecorder = (*store.Store)(nil)
var _ relayOffProver = (*store.Store)(nil)

// toolRanCloser is an optional extension of HookStore for the PostToolUse
// close of a request whose tool ran (b.146 rule 13). *store.Store satisfies
// it; a test double that does not closes nothing.
type toolRanCloser interface {
	CloseToolRanRequests(instanceID string, gate store.HookGate, toolUseID string, at time.Time, gone func(store.PermissionRow) bool) ([]string, error)
}

// requestProver is an optional extension of HookStore for a hook's proof that
// permission requests' dialogs are gone (b.146 step 2c). *store.Store
// satisfies it; a test double that does not proves nothing.
type requestProver interface {
	ProveRequestsGone(instanceID string, gate store.HookGate, proof store.RequestProof) (int64, error)
}

// waitingIfWorkingTransitioner is an optional extension of HookStore for the
// main agent's idle-prompt Notification (ClassifyResult.WaitingIfWorking,
// b.svb). *store.Store satisfies it; a test double that does not gets the
// soft refresh the classification also carries.
type waitingIfWorkingTransitioner interface {
	ApplyHookWaitingIfWorking(instanceID string, gate store.HookGate, triggeringEventName, jsonlPath string, jsonlPresent bool) (store.UpsertOutcome, store.HookApplied, error)
}

// endReporter is an optional extension of HookStore for a Codex SessionEnd
// from the verified agent process (ClassifyResult.EndReport, SR-6.5).
// *store.Store satisfies it; a test double that does not gets the plain soft
// refresh the classification also carries.
type endReporter interface {
	ApplyHookEndReport(instanceID string, gate store.HookGate, triggeringEventName, jsonlPath string, jsonlPresent bool) (store.UpsertOutcome, store.HookApplied, error)
}

// jsonlHealer is an optional extension of HookStore for a Claude or Codex hook's
// heal of a NULL jsonl_path (ClassifyResult.HealsTranscript). *store.Store
// satisfies it; a test double that does not heals nothing.
type jsonlHealer interface {
	HealJsonlPath(instanceID, sessionID, jsonlPath string) (bool, error)
}

// HandleConfig bundles the inputs Handle takes beyond the store and
// stdin reader. Bundling them keeps the cmd/-side wiring tidy and
// lets future relay knobs land here without churning the signature.
type HandleConfig struct {
	// Agent is the hook verb's raw --agent value (SR-6.1): "" (the argument is
	// absent) and "claude" select Claude's classification table, "codex"
	// Codex's, and "cursor" Cursor's. Any other value is a hook failure
	// (fail-open; closed for a relayed PermissionRequest), found after
	// ad.hook.fired is armed.
	Agent string
	// ClaudeStartupRewake selects the second SessionStart entry. It repeats
	// the ordinary identity write before one ordinary, file-independent wake.
	ClaudeStartupRewake bool
	// ContextSource selects a native capacity callback, never a lifecycle event.
	ContextSource string
	Env           func(string) string
	Cfg           config.Relay
	Clock         PollClock
	// ParentPID returns the hook's parent pid; with exec-form hooks it is
	// the agent process (SR-22.9). cmd/agent-director wires os.Getppid; tests
	// inject a fixed pid. A nil ParentPID reads as pid 0, which matches no
	// row.
	ParentPID func() int
	// ParentProc reads the parent's start time (the gate), command name
	// (ad.hook.ignored and ad.hook.pane_is_grandparent only) and parent pid
	// (ad.hook.pane_is_grandparent's check only, b.9n6, b.zde).
	// cmd/agent-director wires the per-OS probe readers; tests inject a
	// double. A nil ParentProc leaves the start time unreadable, so the hook
	// matches no row.
	ParentProc ParentProc
	// VerifyCursor independently verifies the registered runtime, protected
	// transcript and current pane ownership. The CLI wires the OS/process and
	// tmux readers, keeping hook free of those dependencies. Nil denies every
	// Cursor report; a payload's connection claim never grants authority.
	VerifyCursor func(*store.Store, store.CursorRuntime, string, bool) error
	// Rotation rechecks independent evidence using the row read under the
	// publication lock; it must not acquire another connection on that store.
	VerifyCursorRotation func(*store.Store, store.CursorRuntime, string, store.Spawn) error
	// Now reads the injected clock that bounds main Stop retries and
	// SessionStart's wait for its launch's identity write (SR-22.9, SR-20.2).
	// The grace bound is compared with it on the wall clock; elapsed time, which
	// sessionStartWaitCap bounds, is the difference between two of its
	// readings. cmd/agent-director wires time.Now, whose readings carry Go's
	// monotonic clock reading, so that difference is monotonic and no
	// wall-clock step moves it; production wiring must keep that reading and
	// never pass it through .UTC, .Local, .Round(0), .Truncate or .In, which
	// strip it.
	// Tests inject a virtual clock that Clock.Sleep advances; the difference
	// between two of its readings is the virtual elapsed time. A nil Now means
	// SessionStart never waits; main Stop anchors its retry cap once at the
	// retry wrapper's entry on time.Now, independently of Start.
	//
	// The relay hook's timing (b.146 rule 4) reads it too: its kill instant
	// (Start plus RelayTimeout), its first write's and its ack's cut, and its
	// poll's deadline. A nil Now gives the relay hook time.Now.
	Now func() time.Time
	// Start is the instant the hook process started. When Now is supplied,
	// Start must be on that clock and main Stop counts its retry cap from it.
	// With nil Now, Stop instead anchors its cap at the retry wrapper's entry
	// on time.Now. cmd/agent-director wires both Start and Now from time.Now,
	// reading Start first thing in the hook verb. The relay hook's kill instant
	// is Start plus RelayTimeout (b.146 rule 4). The main agent's Stop, Claude
	// StopFailure, idle-prompt Notification or (Codex) Interrupt proves gone
	// only the requests recorded before Start's millisecond when their insert time
	// is precise, otherwise before its whole second (the turn_end proof's cut,
	// store.RequestProof.RecordedBefore). Keep Start's precision on the common
	// nondecreasing wall clock used by SQLite. The zero time reads Now at
	// Handle's entry (time.Now when Now is nil).
	Start time.Time
	// RelayTimeout is the per-hook timeout spawn wrote for the relay hook in
	// the agent's settings, its --timeout argument (b.146 rule 4): Claude Code
	// kills the hook at Start plus it. Zero or negative (a hook entry spawned
	// before this argument existed, or an unparseable one) reads Cfg's
	// effective relay window, the value spawn writes there.
	RelayTimeout time.Duration
	// Self reads the hook process's own identity at its start, which the
	// relay hook records with its request (b.146 rules 2 and 14): its pid,
	// its start time (/proc/self/stat field 22) and its pid namespace (the
	// target of /proc/self/ns/pid). It returns the zero identity when it
	// cannot read the start time or the namespace. cmd/agent-director wires
	// the per-OS readers; tests inject a double. A nil Self records no
	// identity: readers then cannot tell whether the hook is gone and fall
	// back to its settle instant.
	Self func() store.ProcessIdentity
	// RelayHookGone judges a permission request's relay hook by rule 5's hook
	// clause (b.146 rules 5 and 14): true when its process is provably gone,
	// or cannot be checked and the request's settle instant has passed. The
	// PostToolUse close of a request whose tool ran calls it for each
	// candidate before its guarded write (b.146 rule 13), so a request whose
	// relay hook may still answer it is never closed. cmd/agent-director
	// wires api.RelayHookGone with the per-OS readers; tests inject a double.
	// A nil RelayHookGone closes no request.
	RelayHookGone func(store.PermissionRow) bool
	// PrepareBusySendWake creates, when missing, a covered Claude Launch's
	// wake endpoint in its private launch directory and returns its path
	// (SR-3.4): the seam to the launch-file code internal/hook does not
	// import. cmd/agent-director wires spawn.PrepareBusySendWake. A nil one
	// returns no legacy watch path. Settings-declared watches need no prepare.
	PrepareBusySendWake func(storeID, token string) (string, error)
	// TouchBusySendWake hints once after SessionStart's write when Messages
	// are Held. Nil uses store.TouchBusySendWake on the wall clock. The store
	// calls it under its writer lock; adapters must not reenter that Store.
	TouchBusySendWake func(string) error
	// ClaudeStartupPrompt reports whether Claude agent arguments carry a
	// startup prompt, which goes first in a fresh or reused Launch's order
	// (SR-6.1): the seam to Claude's argument reader, which internal/hook
	// does not import. cmd/agent-director wires spawn.HasClaudeStartupPrompt.
	// With a nil one no wake issues at all, for any Launch: the wake claims
	// nothing, logs and waits readiness_unknown.
	ClaudeStartupPrompt func(args []string) bool
	// Stderr is the hook's error stream, where an owned FileChanged or
	// startup/resume re-wake writes its one prompt; Handle then returns
	// ErrRewake and the verb exits RewakeExitCode. cmd/agent-director wires
	// os.Stderr and keeps the hook logger off it for that event. A nil Stderr
	// delivers nothing.
	Stderr io.Writer
	// PendingGrace is the effective pending grace period
	// (config.Tmux.EffectivePendingGrace, SR-13.4): SessionStart waits for its
	// launch's identity write until the row's launch start plus PendingGrace,
	// or until sessionStartWaitCap (540 s) after it began waiting, whichever
	// comes first (WD 2026-09-30c). cmd/agent-director wires the loaded
	// config's value, which has no maximum. Zero or negative means
	// SessionStart never waits.
	PendingGrace time.Duration
}

// clock is hc.Now, or time.Now when it is nil.
func (hc HandleConfig) clock() func() time.Time {
	if hc.Now == nil {
		return time.Now
	}
	return hc.Now
}

// self is hc.Self's identity, or the zero identity when it is nil.
func (hc HandleConfig) self() store.ProcessIdentity {
	if hc.Self == nil {
		return store.ProcessIdentity{}
	}
	return hc.Self()
}

// Handle is the entry point cmd/ dispatches into. It captures the hook's
// parent process, reads the payload from stdin, classifies the event and
// applies the gated row write. When the event is PermissionRequest AND
// AGENT_DIRECTOR_RELAY_MODE=on it runs the relay flow instead (runRelay, SRD
// §6.2/§6.3; b.146 step 2): one gated transaction records the request and the
// move to check_permission together, then the polling loop, then the acked
// answer on stdout.
//
// The gate (SR-22.9): the hook's parent pid (HandleConfig.ParentPID) and that
// pid's start time (HandleConfig.ParentProc) are captured once, at entry,
// before any store call, and every store write for this hook carries them as
// its store.HookGate. A hook applies only when they are the row's recorded
// pane process. One that does not apply changes nothing: no state, no
// last_seen_at, no liveness-note clear, no permission request, no relay and
// no decision on stdout; it exits 0 and writes exactly one ad.hook.ignored
// (SR-14; emitIgnored) with the store's reason. A hook for an id with no row
// is today's silent no-op, with no ad.hook.ignored (decision A2). The hook
// path makes no tmux call and walks no process ancestry: past the parent it
// reads only, for a SessionStart refused with pid_mismatch while the row is
// still pending, the parent's own parent pid, once, after the gate has
// decided. When that is the row's pane process (a `claude` launcher that does
// not exec, or a hook run through a shell instead of in exec form; the two
// look alike), an ad.hook.pane_is_grandparent says so, with that process's
// command name (b.9n6, b.zde); the decision, the row and the exit stay those
// of any ignored hook.
//
// Subagents and in-process teammates (SR-22.9; WD 2026-09-30b) run inside the
// agent's process, so their hooks pass the gate; the payload marks them with a
// non-empty agent_id. Their SessionStart and SessionEnd are decided from the
// payload before the gate and any write: nothing is written, stdout stays
// empty, and one ad.hook.ignored with reason subagent_event is written (none
// when no row has the id), with ad.hook.fired's upsert_outcome no_change.
// Their other hooks apply as any hook does but record no session id and no
// transcript path. agent_type alone does not mark a subagent.
//
// SessionStart (SR-22.9, SR-5.3): the row is read for the snapshot the write
// is conditioned on, and one gated RecordSessionStartIdentity records the
// payload's session id and transcript path and the parent as pid and
// proc_starttime, and sets waiting unless a Claude/Codex compact or
// same-session SessionStart preserves working/check_permission/ask_user.
// When only the snapshot changed, the row is re-read and the write retried
// once; a second change logs one line and
// writes no ad.hook.ignored (decision A3). A SessionStart that arrives before
// its launch's identity write (the write does not apply because the row
// records no pane) logs nothing yet: while the row is pending with no pane
// and inside its pending grace period (HandleConfig.PendingGrace, measured
// from the launch start), for at most sessionStartWaitCap (540 s) after it
// began waiting, it re-reads the row every 250 ms on the injected clock, then
// makes the ordinary gated write with the new snapshot; only the result of
// that write is logged, so no_pane_recorded is written for SessionStart only
// after its bounded wait (recordSessionStart). Only
// SessionStart waits, a subagent's never does, and the wait makes no tmux
// call. Ordinary events use one gated ApplyHookTransitionResult with the payload's
// session id, transcript path and its presence on disk; the session id is
// recorded, never a gate. A relayed PermissionRequest uses runRelay; an
// unrelayed Claude/Codex PermissionRequest uses ApplyRelayOffPermission to
// add its record to the same ordinary state transaction. The main agent's
// idle-prompt Notification is
// ApplyHookWaitingIfWorking instead, with the same gate and records: a row
// working, or relayed and in check_permission with no permission request that
// holds it (one that still awaits an answer and is not proven gone; b.omt),
// returns to waiting, any other row is soft refreshed, and
// either way the row records idle_since (applyOrdinaryHook; b.svb, b.146
// problem 3). On a relayed row, a Claude PostToolUse or PostToolUseFailure
// carrying a tool_use_id, the main agent's Stop, Claude StopFailure or idle-prompt
// Notification (Codex: its Stop or Interrupt, with no agent_id), and a Claude
// subagent's SubagentStop (b.wbs) first prove permission requests' dialogs
// gone (proveRequestsGone; b.146 step 2c), with the same gate, a turn end
// only those recorded before the hook's start; a request proven gone no
// longer holds the row's move to working (b.omt). Then such a PostToolUse or
// PostToolUseFailure closes the
// fallen-back request with that tool_use_id (closeToolRan; b.146 rule 13: the
// tool ran, so its dialog was answered allow), with the same gate, before its
// ordinary write. No Codex hook proves by tool_use_id or closes this way
// (ClassifyResult.ToolRan is never true for one): Codex's permission requests
// carry no tool_use_id. Nor do Claude's, so a Claude PostToolUse matches none
// either (b.wbs).
// Without the relay, the same Claude/Codex turn-end predicates delete their
// current-launch relay-off records before the state write, through the shared
// conservative proof cuts. No tool-run proof applies to those records.
//
// The agent (HandleConfig.Agent, the verb's --agent): its raw value is
// validated once ad.hook.fired is armed (ResolveAgent); an invalid one is a
// failure like any other (fail-open, a deny envelope only for a relayed
// PermissionRequest), and the classification table is the agent's
// (ClassifyEvent). A Codex hook is otherwise handled as above, with these
// differences: its session id is the payload's session_id (none recorded for
// a hook with an agent_id); a Codex SessionEnd without an agent_id is one
// gated ApplyHookEndReport (the end report: the state is kept and
// end_reported_at set; SR-6.5), and a marked one is ignored as subagent_event
// like any subagent's; a main-thread Codex hook's write records the row's turn
// from its turn_id, and its PreToolUse or PostToolUse of a turn other than
// the row's current, not-ended one is a soft refresh (codexTurnGate; b.x72).
// After an applied write of a Claude or Codex hook without an agent_id, a NULL
// jsonl_path is healed from the payload's path when that exists and its file
// name carries the hook's session id (healHookTranscript). A Claude
// main-agent UserPromptSubmit with a session id advances the row's Turn Start
// counter in its own gated write, applied or held (claudeTurnGate), and once
// that write applied, a prompt in AD's measured wake wrapping is offered as
// the take evidence of the one awaiting prompt with its exact body
// (recordClaudeSighting; SR-3.3, SR-3.5). A relayed
// PermissionRequest is the exception: runRelay owns its write and reports no
// applied flag, and a heal there would add a store write, with its lock wait,
// to the relay hook's window before its poll for nothing the next applied
// hook does not do (RN-10: the rollout exists at SessionStart), so that hook
// heals nothing.
//
// Subagent capture (b.xjn; subagent.go; Claude hooks only, ClassifyResult.
// SubagentCapture, which Claude's table alone sets): SubagentStart and SubagentStop are one
// store transaction instead of the ordinary write, the soft refresh and the
// entry writes together (applySubagentLifecycle), with HandleConfig.Start as
// the receipt time; without an agent_id they are the soft refresh alone, and
// ad.hook.fired's upsert_outcome is the transaction's. A PreToolUse,
// PostToolUse or PostToolUseFailure whose tool_name is Agent, and a main-agent
// Stop or StopFailure, run the entry transaction after their ordinary write, only when it
// applied (runSubagentAfterWrite); a turn end first reads whether a claimable launch
// is old enough to close. A failure of that transaction logs one line (instance
// id and event name) and leaves upsert_outcome the row write's. No payload
// string is logged and nothing is written to stdout.
//
// State-tracking is fail-open per SRD §3.2: any internal failure logs
// and returns nil. The relay flow is fail-closed per SRD §6.4 and b.146
// rule 3: a failure before its request is recorded (its first write
// included) emits a deny envelope; once the request is recorded, the hook
// writes only an answer it has acked, and every failure ends with an empty
// stdout, so Claude Code's own dialog appears and the
// request falls back. A relayed PermissionRequest that the gate did not apply
// returns no decision (empty stdout), so the process's own Claude Code asks
// as it would with no relay.
//
// Exactly one ad.hook.fired trail event is emitted per invocation
// regardless of exit path (SR-A-2.1); an ignored hook's upsert_outcome is
// no_change (decision A11). Fields are populated incrementally as the
// function progresses; fields not reached before an early exit are
// emitted as null.
//
// Stdout is reserved for the decision envelope; state-tracking events
// (everything except an on-relay PermissionRequest) leave it empty, except
// that a covered Claude Launch's main SessionStart may return legacy
// watchPaths (writeClaudeWatchPath), and its parent PostToolBatch
// may return one Steer Turn prompt as additionalContext (handleClaudeSteer).
//
// Busy send's Claude route A (SR-3.4; decision 10): a covered Claude Launch's
// owned FileChanged hook writes no state and drives one coordinator
// invocation (handleClaudeWake). The separate startup/resume SessionStart
// re-wake entry first repeats recordSessionStart and then makes one ordinary
// invocation without any touch or watchPaths. When either wrote one prompt to
// HandleConfig.Stderr, Handle returns ErrRewake and the verb exits
// RewakeExitCode, so Claude Code takes that prompt; otherwise it returns nil
// and the hook exits 0. While a force's call runs, that invocation is the
// force's forced wake, issuing only its frozen prompt that may issue now. Its
// owned PostToolBatch hook writes no state either and drives one coordinator
// invocation at the parent's tool boundary (handleClaudeSteer), which may
// write one Steer Turn prompt as stdout's additionalContext; Handle then
// returns nil and the hook exits 0, whatever it wrote. A
// main Stop, StopFailure or idle-prompt Notification whose write applied touches the
// Launch's wake endpoint when Messages are Held and no earlier issued input
// awaits take evidence, or when a force was abandoned by its call
// (resignalClaudeWake). A main UserPromptSubmit or SessionStart whose write
// applied finishes such a force itself (recoverClaudeAbandonedForce). A main
// Stop or StopFailure reads, before its own write, which input issued at a tool boundary into
// the turn it ends already had its completion committed, with its output
// observed before the hook's start (readClaudeTurnEnd; the time comparison
// relies on the wall clock), and once its write applied records that as take
// evidence (recordClaudeTurnEnd), with the hook's start as its observation,
// before that re-signal reads the awaiting count. Delivery never answers a
// permission request or writes a decision envelope.
func Handle(ctx context.Context, stdin io.Reader, stdout io.Writer, st HookStore, hc HandleConfig, logger *log.Logger) error {
	// The hook's start, from which the relay hook's kill instant is counted
	// (b.146 rule 4), and before which a turn_end proof's requests were
	// recorded (b.omt).
	start := hc.Start
	if start.IsZero() {
		start = hc.clock()()
	}
	// The gate's identity, captured before any store call (SR-22.9).
	parent := captureParent(hc)

	env := hc.Env
	if env == nil {
		env = func(string) string { return "" }
	}

	relayActive := env(EnvRelayMode) == RelayModeOn

	// Trail fields for ad.hook.fired — populated incrementally as the
	// function progresses. The defer fires exactly once at function exit
	// regardless of exit path (SR-A-2.1). Fields not reached before an
	// early exit are emitted as their zero value (nil → JSON null).
	fields := map[string]any{
		"source":         "ad_hook",
		"relay_mode":     env(EnvRelayMode),
		"matcher":        []string{"*"},
		"instance_id":    nil,
		"event_name":     nil,
		"tool_name":      nil,
		"session_id":     "",
		"upsert_outcome": nil,
		"request_token":  nil,
	}
	defer func() {
		_ = trail.Emit(ctx, "ad.hook.fired", fields)
	}()

	// Rejections expose attribution only, never partial payload contents.
	rejectPayload := func(event string, bound, minimumBytes int64) {
		agent, err := ResolveAgent(hc.Agent)
		if err != nil {
			agent = hc.Agent
		}
		instanceID, _ := ResolveInstanceID(env)
		if instanceID != "" {
			fields["instance_id"] = instanceID
		}
		if event != "" {
			fields["event_name"] = event
		}
		logf(logger, "hook: read payload (instance=%q, agent=%q, event=%q, read_at_least=%d): payload exceeds %d MiB",
			instanceID, agent, event, minimumBytes, bound>>20)
	}

	// Read the payload BEFORE resolving instance id so we can peek the
	// event name from the raw bytes (b.45p). A payload-read failure is
	// the one pre-classify error that genuinely cannot know the event
	// type, so it falls back to silent exit (fail-open) — Claude Code
	// routes hook stdout by file descriptor back to the in-flight tool,
	// so a permission-shaped deny envelope emitted from a PreToolUse
	// process would race and beat the legitimate PermissionRequest
	// process's allow.
	raw, err := ReadPayload(stdin)
	if err != nil {
		if errors.Is(err, ErrPayloadTooLarge) {
			rejectPayload("", MaxPayloadBytes, MaxPayloadBytes+1)
		} else {
			logf(logger, "hook: read payload: %v", err)
		}
		return nil
	}
	// Identify the event before any post-read failure. Claude/Codex peeks
	// ignore unrelated field types; Cursor keeps its strict decode. An
	// unreadable event name still silences the PermissionRequest envelope.
	eventName := PeekEventNameForAgent(hc.Agent, raw)
	if eventName == EventNamePermissionRequest && int64(len(raw)) > MaxPermissionPayloadBytes {
		// Main's former read cap rejected this event without a deny envelope,
		// regardless of relay mode. Preserve that storage/output boundary.
		rejectPayload(eventName, MaxPermissionPayloadBytes, int64(len(raw)))
		return nil
	}
	if hc.ClaudeStartupRewake && (hc.ContextSource != "" || !IsClaudeStartupRewake(hc.Agent, raw)) {
		return nil
	}

	// failClosed emits a deny envelope ONLY when this invocation is a
	// PermissionRequest AND relay mode is on (SRD §6.4). Non-permission
	// events (state-tracking) stay fail-open per SRD §3.2: log and
	// exit 0 with empty stdout. This gate is the b.45p fix — Claude
	// Code routes hook output by fd, not by envelope contents, so an
	// envelope from a PreToolUse process would be applied to the
	// in-flight tool regardless of its hookEventName field. Capacity
	// callbacks have no decision channel, even if their payload names an event.
	failClosed := func(why string) {
		logf(logger, "hook: %s", why)
		if hc.ContextSource == "" && relayActive && eventName == EventNamePermissionRequest {
			_, _ = fmt.Fprintln(stdout, EncodeDecision(eventName, "deny", ""))
		}
	}

	// Children inherit the row's instance ID too. Its stored agent, never
	// the reporting process's --agent or event, determines lane authority.
	// SessionStart uses its existing guarded row read below, preserving its
	// snapshot retry and wait ordering. Other reports are checked before any
	// capacity callback, permission handling or transition.
	if hc.ContextSource != "" || eventName != "SessionStart" || hc.Agent == store.AgentCursor {
		if id, err := ResolveInstanceID(env); err == nil {
			row, err := st.GetSpawn(id)
			if err != nil {
				fields["instance_id"] = id
				fields["event_name"] = eventName
				fields["upsert_outcome"] = string(store.UpsertError)
				if errors.Is(err, store.ErrSpawnNotFound) {
					// Absence is the established no-change outcome. Classify
					// only for its trail metadata; no missing/read-failed row
					// grants authority to any of the report's write paths.
					fields["upsert_outcome"] = string(store.UpsertNoChange)
					if agent, e := ResolveAgent(hc.Agent); e == nil {
						if res, e := ClassifyEvent(agent, raw); e == nil {
							if res.EventName != "" {
								fields["event_name"] = res.EventName
							}
							if res.ToolName != "" {
								fields["tool_name"] = res.ToolName
							}
							fields["session_id"] = res.SessionID
						}
					}
					logf(logger, "hook: row capability lookup found no row (instance=%q); report ignored", id)
				} else {
					failClosed(fmt.Sprintf("row capability lookup failed (instance=%q); report ignored", id))
				}
				return nil
			}
			if config.IsPaneOnly(row.Agent) {
				fields["instance_id"] = id
				fields["event_name"] = eventName
				fields["upsert_outcome"] = string(store.UpsertNoChange)
				return nil
			}
		}
	}

	if hc.ContextSource != "" {
		if err := handleClaudeCapacity(raw, st, hc, parent, start); err != nil {
			logf(logger, "hook: Claude capacity: %v", err)
		}
		return nil
	}

	instanceID, err := ResolveInstanceID(env)
	if err != nil {
		failClosed(fmt.Sprintf("resolve instance id: %v", err))
		return nil
	}
	fields["instance_id"] = instanceID

	agent, err := ResolveAgent(hc.Agent)
	if err != nil {
		failClosed(fmt.Sprintf("agent (instance=%s): %v", instanceID, err))
		return nil
	}
	res, err := ClassifyEvent(agent, raw)
	if err != nil {
		failClosed(fmt.Sprintf("classify (instance=%s, agent=%s, payload_bytes=%d): invalid payload (%T)", instanceID, agent, len(raw), err))
		return nil
	}
	if res.EventName != "" {
		fields["event_name"] = res.EventName
	}
	if res.ToolName != "" {
		fields["tool_name"] = res.ToolName
	}
	if res.SessionID != "" {
		fields["session_id"] = res.SessionID
	}
	var startupLaunchToken string
	if hc.ClaudeStartupRewake {
		sp, err := st.GetSpawn(instanceID)
		if err != nil {
			logf(logger, "hook: startup re-wake row (instance=%s): %v", instanceID, err)
			return nil
		}
		if sp.Agent != store.AgentClaude && sp.Agent != "" {
			return nil
		}
		startupLaunchToken = sp.Identity.Token
	}

	if res.UnknownEvent {
		logf(logger, "hook: unknown event %q (instance=%s) — treating as soft refresh", res.EventName, instanceID)
	}

	if res.SubagentLifecycle() {
		// A subagent's or in-process teammate's SessionStart or SessionEnd
		// (SR-22.9): decided from the payload, before the gate and any write.
		fields["upsert_outcome"] = string(store.UpsertNoChange)
		emitIgnored(ctx, st, hc.ParentProc, ignoredHook{
			instanceID:       instanceID,
			event:            res.EventName,
			sessionID:        res.SessionID,
			parent:           parent,
			reason:           store.HookReasonSubagentEvent,
			silentWithoutRow: true,
		})
		return nil
	}

	// An ordinary hook carrying agent_id applies its transition but records
	// no session id and no transcript path (SR-22.9).
	sessionID, transcriptPath := res.SessionID, res.TranscriptPath
	if res.AgentID != "" {
		sessionID, transcriptPath = "", ""
	}
	gate := store.HookGate{
		Event:        res.EventName,
		ParentPID:    parent.pid,
		ParentStart:  parent.start,
		SessionID:    sessionID,
		CodexStartup: res.CodexStartup,
	}
	gate.SessionStartSoftRefresh = (res.Agent == store.AgentClaude || res.Agent == store.AgentCodex) &&
		res.EventName == "SessionStart" && res.SoftRefresh
	codexTurnGate(&gate, res)
	claudeTurnGate(&gate, res)
	// A manual compact has no turn start. Sample its separate generation at
	// callback entry, before any lifecycle write or write-lock wait.
	compactionCleared := false
	if res.Agent == store.AgentClaude && res.AgentID == "" && claudeCallbackSession(res, res.SessionID) {
		gate.ClaudeCompactionAt = start.UnixMilli()
		gate.ClaudeCompactionStart = res.EventName == EventNamePreCompact
		clearing := res.EventName == EventNamePostCompact || res.EventName == EventNameStop ||
			res.EventName == EventNameStopFailure || res.EventName == "UserPromptSubmit" ||
			res.EventName == "SessionStart" && res.SessionStartSource == "compact"
		if clearing {
			if sampler, ok := st.(interface {
				SampleClaudeCompaction(string) (*store.ClaudeCompactionSample, error)
			}); ok {
				gate.ClaudeCompaction, err = sampler.SampleClaudeCompaction(instanceID)
				if err != nil {
					failClosed(fmt.Sprintf("sample Claude compaction (instance=%s): %v", instanceID, err))
					return nil
				}
				gate.ClaudeCompactionCleared = &compactionCleared
			}
		}
	}
	// Sample before the steer entry read and any end effect. Each writer
	// rechecks this generation and positive predecessor order under its lock.
	if res.Agent == store.AgentClaude && res.TurnEnded() {
		if sampler, ok := st.(interface {
			SampleClaudeEnd(string) (*store.ClaudeEndSample, error)
		}); ok {
			gate.ClaudeEnd, err = sampler.SampleClaudeEnd(instanceID)
			if err != nil {
				failClosed(fmt.Sprintf("sample Claude turn end (instance=%s): %v", instanceID, err))
				return nil
			}
		}
	}
	// SR-3.3: a parent Claude Stop or StopFailure's take evidence counts only steered output
	// whose completion was committed before its entry read, observed before
	// the hook's start, so it reads that before its own write.
	turnEnd := readClaudeTurnEnd(ctx, st, instanceID, gate, res, start, logger)
	if res.Agent == store.AgentCursor {
		reader, ok := st.(interface {
			ReadCursorRuntime(string) (store.CursorRuntime, error)
		})
		if !ok || res.AgentID != "" || res.UnknownEvent {
			return nil
		}
		b, e := reader.ReadCursorRuntime(instanceID)
		var claim struct {
			Connection    string `json:"cursor_connection"`
			Previous      string `json:"cursor_previous_session"`
			Deadline      string `json:"cursor_rotation_deadline"`
			FailureReason string `json:"cursor_failure_reason"`
		}
		if e != nil || json.Unmarshal(raw, &claim) != nil || claim.Connection == "" || claim.Connection != b.Connection || b.SessionID == "" || b.GatewayPID != parent.pid || b.GatewayStart != parent.start {
			return nil
		}
		if claim.Previous == "" && b.SessionID != res.SessionID {
			return nil
		}
		ended := res.EventName == "SessionEnd"
		if b.Terminated != ended || hc.VerifyCursor == nil {
			return nil
		}
		actual, ok := st.(*store.Store)
		if !ok {
			return nil
		}
		if hc.VerifyCursor(actual, b, transcriptPath, ended) != nil {
			return nil
		}
		gate.Cursor = &b
		if res.EventName == "Stop" && len(claim.FailureReason) <= 4096 && !strings.ContainsAny(claim.FailureReason, "\x00\r\n\x1b") {
			gate.CursorFailureReason = claim.FailureReason
		}
		if claim.Previous != "" {
			if ended || res.EventName != "SessionStart" || claim.Previous != b.SessionID || res.SessionID == b.SessionID || hc.VerifyCursorRotation == nil {
				return nil
			}
			examined, e := actual.GetSpawn(instanceID)
			if e != nil {
				return nil
			}
			gate.SessionID = b.SessionID
			until, e := time.Parse(time.RFC3339Nano, claim.Deadline)
			if e != nil || !time.Now().Before(until) || until.After(time.Now().Add(cursorpolicy.MaxCancellationWait)) {
				return nil
			}
			_, e = actual.RotateCursorSession(examined, gate, res.SessionID, transcriptPath, until, func(row store.Spawn) error {
				return hc.VerifyCursorRotation(actual, b, transcriptPath, row)
			})
			if e != nil {
				failClosed(fmt.Sprintf("Cursor rotation publication: %v", e))
			}
			return nil
		}
		if b.SessionID != res.SessionID {
			return nil
		}
	}
	if res.Agent == store.AgentClaude && res.EventName == EventNameFileChanged {
		// SR-3.4: busy send's owned wake writes no state; it delivers one
		// whole prompt on stderr for an exit 2, or nothing.
		fields["upsert_outcome"] = string(store.UpsertNoChange)
		if handleClaudeWake(ctx, hc.Stderr, st, hc, instanceID, gate, res, logger) {
			return ErrRewake
		}
		return nil
	}
	if res.Agent == store.AgentClaude && res.EventName == EventNamePostToolBatch {
		// Proof precedes the steer so its Dialog guard sees this batch's
		// resolved requests. Neither path writes state or answers a request.
		if relayActive && len(res.BatchCalls) > 0 && res.PayloadSessionID == res.SessionID {
			proveClaudeBatch(st, hc, instanceID, gate, res.BatchCalls, start, logger)
		}
		// SR-3.4: busy send's owned steer writes no state; a parent tool
		// boundary may return one Steer Turn prompt on stdout, and the hook
		// exits 0 whatever it wrote.
		fields["upsert_outcome"] = string(store.UpsertNoChange)
		handleClaudeSteer(ctx, stdout, st, hc, instanceID, gate, res, logger)
		return nil
	}
	jsonlPresent := transcriptPresent(transcriptPath)
	onIgnored := func(reason string) {
		emitIgnored(ctx, st, hc.ParentProc, ignoredHook{
			instanceID: instanceID,
			event:      res.EventName,
			sessionID:  res.SessionID,
			parent:     parent,
			reason:     reason,
		})
	}

	var applied store.HookApplied
	switch {
	case res.EventName == "SessionStart":
		var outcome store.UpsertOutcome
		applied, outcome, err = recordSessionStart(ctx, st, hc, instanceID, gate, transcriptPath, jsonlPresent, logger)
		fields["upsert_outcome"] = string(outcome)
		if err != nil {
			failClosed(fmt.Sprintf("record session start identity (instance=%s): %v", instanceID, err))
			return nil
		}
		if applied.Applied {
			if hc.ClaudeStartupRewake {
				// b.ar9: repeat the same identity write (including its finite
				// wait), then claim without a watch, touch or force authority.
				if handleClaudeRewake(ctx, hc.Stderr, st, hc, instanceID, gate, res, claudeStartupRewakeSource(res), startupLaunchToken, logger) {
					return ErrRewake
				}
			} else if res.SessionStartSource != "compact" {
				// SR-3.4: hint Held work, or return the legacy wake watch path.
				writeClaudeWatchPath(ctx, stdout, st, hc, instanceID, gate, res, logger)
			} else {
				// Preserve watch setup/recovery, but only the first completion
				// can hint after a hold. Legacy (pre-compaction-hook) launches
				// retain their existing compact SessionStart hint.
				writeClaudeCompactWatchPath(ctx, stdout, st, hc, instanceID, gate, res, compactionCleared, logger)
			}
		}
	case relayActive && res.EventName == EventNamePermissionRequest:
		// The relay branch (b.146 rule 1): its first write records the
		// request and the move to check_permission in one gated
		// transaction, so no separate state write comes first. It writes
		// the hook's one ad.hook.ignored itself when the gate does not hold.
		runRelay(ctx, stdout, st, hc, newRelayClock(hc, start), logger, relayInput{
			instanceID:        instanceID,
			gate:              gate,
			parent:            parent,
			agentID:           res.AgentID,
			transcriptPath:    transcriptPath,
			transcriptPresent: jsonlPresent,
			raw:               raw,
		}, fields, onIgnored)
		return nil
	default:
		if relayActive {
			proveRequestsGone(st, hc, start, instanceID, gate, res, logger)
		} else if res.Agent == store.AgentClaude || res.Agent == store.AgentCodex {
			proveRelayOffPromptsGone(st, start, instanceID, gate, res, logger)
		}
		if relayActive && res.ToolRan() {
			closeToolRan(st, hc, instanceID, gate, res.ToolUseID, logger)
		}
		var upsertOutcome store.UpsertOutcome
		wrote := false
		if isSubagentLifecycle(res) {
			// b.xjn: SubagentStart and SubagentStop are one transaction, the
			// soft refresh and the entry writes, with the receipt time.
			upsertOutcome, applied, wrote, err = applySubagentLifecycle(st, instanceID, gate, res, raw, start.UnixMilli(), transcriptPath, jsonlPresent)
		}
		if !wrote && err == nil && res.EndReport {
			// SR-6.5: a Codex SessionEnd from the agent process keeps the
			// state and sets end_reported_at; a store without it falls
			// through to the soft refresh.
			upsertOutcome, applied, wrote, err = applyEndReport(st, instanceID, gate, res, transcriptPath, jsonlPresent)
		}
		if !wrote && err == nil && !relayActive && res.EventName == EventNamePermissionRequest &&
			(res.Agent == store.AgentClaude || res.Agent == store.AgentCodex) {
			if recorder, ok := st.(relayOffRecorder); ok {
				pp, decodeErr := readPermissionPayload(raw)
				if decodeErr != nil {
					logf(logger, "hook: unmarshal permission payload (instance=%s, payload_bytes=%d): %T", instanceID, len(raw), decodeErr)
				}
				prompt := store.RelayOffPrompt{ToolName: pp.ToolName, ToolInput: string(pp.ToolInput), AgentID: res.AgentID}
				upsertOutcome, applied, err = recorder.ApplyRelayOffPermission(instanceID, gate, prompt, transcriptPath, jsonlPresent)
				wrote = true
			}
		}
		if !wrote && err == nil {
			upsertOutcome, applied, err = applyOrdinaryHookWithStopRetry(ctx, st, hc, start, instanceID, gate, res, transcriptPath, jsonlPresent)
		}
		fields["upsert_outcome"] = string(upsertOutcome)
		if err != nil {
			failClosed(fmt.Sprintf("apply transition (instance=%s, event=%s): %v", instanceID, res.EventName, err))
			return nil
		}
		if applied.Applied && !isSubagentLifecycle(res) {
			// b.xjn: the Agent tool's launch hooks and a main-agent Stop or StopFailure follow
			// their applied row write with the entry transaction. A held
			// working transition counts as applied.
			runSubagentAfterWrite(st, instanceID, gate, res, raw, start, logger)
		}
		if applied.Applied {
			// SR-3.3, SR-3.5: an owned main-agent Claude UserPromptSubmit
			// carrying AD's own wake is the take evidence for it; as
			// provider-input completion (SR-3.1) it then finishes a force
			// abandoned by its call. A main Stop or StopFailure is the take evidence for
			// input issued into its turn at a tool boundary whose completion
			// its entry read found committed; then it, or an idle
			// prompt, re-signals a covered Launch's wake.
			recordClaudeSighting(ctx, st, instanceID, gate, res, logger)
			recoverClaudeInputForce(ctx, st, hc, instanceID, gate, res, logger)
			recordClaudeTurnEnd(ctx, st, turnEnd, logger)
			resignalClaudeWake(ctx, st, hc, instanceID, gate, res, logger)
			if res.EventName == EventNamePostCompact && compactionCleared {
				resignalClaudeCompactionWake(ctx, st, hc, instanceID, gate, res, logger)
			}
		}
	}

	if applied.Applied {
		// An eligible main-agent hook fills only its session's NULL path.
		healHookTranscript(st, instanceID, gate, res, transcriptPath, logger)
	}

	if !applied.Applied && applied.Reason != "" {
		// Not this row's agent: nothing written, no decision on stdout, exit
		// 0 (SR-22.9). No row: the same, with no ad.hook.ignored.
		onIgnored(applied.Reason)
	}
	return nil
}

type claudeBatchProver interface {
	SampleClaudeBatch(string) (*store.ClaudeBatchSample, error)
	ProveClaudeBatch(string, store.HookGate, store.ClaudeBatchSample, []store.ClaudeBatchCall, time.Time, time.Time, func(store.PermissionRow) bool) (int64, error)
}

func proveClaudeBatch(st HookStore, hc HandleConfig, id string, gate store.HookGate, calls []store.ClaudeBatchCall, start time.Time, logger *log.Logger) {
	p, ok := st.(claudeBatchProver)
	if !ok {
		return
	}
	sample, err := p.SampleClaudeBatch(id)
	if err == nil && sample != nil {
		_, err = p.ProveClaudeBatch(id, gate, *sample, calls, start, hc.clock()(), hc.RelayHookGone)
	}
	if err != nil {
		logf(logger, "hook: Claude batch proof (instance=%s): %v", id, err)
	}
}

// applyOrdinaryHook is Handle's gated write of every event but SessionStart
// and a PermissionRequest recorded by either source, with ad.hook.fired's
// upsert_outcome. Narrow stores without relay-off recording also use it for
// their ordinary PermissionRequest. The
// main agent's idle-prompt Notification (res.WaitingIfWorking) is
// ApplyHookWaitingIfWorking: a row working, or relayed and in
// check_permission with no permission request that holds it (one that still
// awaits an answer and is not proven gone; b.omt), returns to waiting, any
// other row is soft refreshed, and the row records
// idle_since (b.svb, b.146
// problem 3). Every other event is one ApplyHookTransitionResult. A
// store without those (a test double) gets ApplyHookTransition, which for the
// idle-prompt Notification is the soft refresh res also carries, and the
// outcome is store.UpsertNoChange as a conservative sentinel (store.UpsertError
// on an error).
func applyOrdinaryHook(st HookStore, instanceID string, gate store.HookGate, res ClassifyResult, jsonlPath string, jsonlPresent bool) (store.UpsertOutcome, store.HookApplied, error) {
	if res.WaitingIfWorking {
		if wt, ok := st.(waitingIfWorkingTransitioner); ok {
			return wt.ApplyHookWaitingIfWorking(instanceID, gate, res.EventName, jsonlPath, jsonlPresent)
		}
	}
	if ot, ok := st.(outcomeTransitioner); ok {
		return ot.ApplyHookTransitionResult(instanceID, gate, res.NewState, res.SoftRefresh, res.EventName, jsonlPath, jsonlPresent)
	}
	applied, err := st.ApplyHookTransition(instanceID, gate, res.NewState, res.SoftRefresh, res.EventName, jsonlPath, jsonlPresent)
	if err != nil {
		return store.UpsertError, applied, err
	}
	return store.UpsertNoChange, applied, nil
}

// applyEndReport is Handle's gated write of a Codex end report
// (res.EndReport): ApplyHookEndReport, which keeps the state and sets
// end_reported_at. wrote is false when st has no such method, and the caller
// makes the ordinary write, the soft refresh the classification also carries.
func applyEndReport(st HookStore, instanceID string, gate store.HookGate, res ClassifyResult, jsonlPath string, jsonlPresent bool) (outcome store.UpsertOutcome, applied store.HookApplied, wrote bool, err error) {
	er, ok := st.(endReporter)
	if !ok {
		return "", store.HookApplied{}, false, nil
	}
	outcome, applied, err = er.ApplyHookEndReport(instanceID, gate, res.EventName, jsonlPath, jsonlPresent)
	return outcome, applied, true, err
}

// healHookTranscript is the hook heal for a Claude or Codex hook without an
// agent_id (res.HealsTranscript) whose own gated write applied: a NULL
// jsonl_path takes the payload's path through HealJsonlPath, guarded on the
// hook's session id and on the row's NULL path, so it fills a NULL path once
// and never overwrites one. It heals only a path that exists and whose file
// name carries the hook's session id, so a /review thread's hook, which has the
// main session id and its own rollout, never heals to the Review thread's
// rollout. Claude state reads and sweeps also try conventional-path recovery.
// A store without HealJsonlPath heals nothing; an error logs one line (fail-open).
func healHookTranscript(st HookStore, instanceID string, gate store.HookGate, res ClassifyResult, transcriptPath string, logger *log.Logger) {
	if !res.HealsTranscript || res.SessionID == "" || transcriptPath == "" {
		return
	}
	if !strings.Contains(filepath.Base(transcriptPath), res.SessionID) || !transcriptPresent(transcriptPath) {
		return
	}
	if gate.ClaudeEnd != nil {
		if healer, ok := st.(interface {
			HealClaudeEndPath(string, store.HookGate, string) error
		}); ok {
			if err := healer.HealClaudeEndPath(instanceID, gate, transcriptPath); err != nil {
				logf(logger, "hook: heal end transcript (instance=%s): %v", instanceID, err)
			}
		}
		return
	}
	h, ok := st.(jsonlHealer)
	if !ok {
		return
	}
	if _, err := h.HealJsonlPath(instanceID, res.SessionID, transcriptPath); err != nil {
		logf(logger, "hook: heal transcript path (instance=%s, event=%s): %v", instanceID, res.EventName, err)
	}
}

// codexTurnGate sets the Codex turn fields of gate from res (b.x72), for a
// Codex hook from the row's main thread (ClassifyResult.MainThread):
// UserPromptSubmit records res.TurnID as the row's current turn (none when it
// is empty), held or not, Stop and Interrupt record it as the row's ended
// turn, and as its current turn unless a newer one is current, and a
// PreToolUse or PostToolUse of a turn other than the row's current, not-ended
// one is a soft refresh (store.HookGate).
// Every other hook, a /review thread's or a subagent's included, records no
// turn.
func codexTurnGate(gate *store.HookGate, res ClassifyResult) {
	if res.Agent != store.AgentCodex || !res.MainThread {
		return
	}
	gate.CodexTurn = res.TurnID
	switch res.EventName {
	case "UserPromptSubmit":
		gate.CodexTurnStart = true
	case EventNameStop, EventNameInterrupt:
		gate.CodexTurnEnd = true
	case EventNamePreToolUse, EventNamePostToolUse:
		gate.CodexToolTurn = true
	}
}

// closeToolRan is the PostToolUse close (b.146 rule 13): a PostToolUse or
// PostToolUseFailure for toolUseID on a relayed row closes the request of the
// row carrying that tool_use_id that has fallen back (store
// CloseToolRanRequests: pane_answer tool_ran, preserving any prior verdict,
// non-null reason and origin, inferring observational allow only if undecided,
// and filling a missing reason with tool_ran),
// each relay hook judged by hc.RelayHookGone before the guarded
// write, which carries the hook's gate. It runs before the hook's ordinary
// write, so that write's working transition is no longer held by the request
// it closed. It is fail-open: a store without the close, or a failed close,
// logs and changes nothing else. That hook can die too, so the close is a
// help, not a guarantee: record-pane-answer is the other way to close such a
// request. In practice it closes nothing: Claude's PermissionRequest carries
// no tool_use_id, so no Claude request has one to match (b.wbs).
func closeToolRan(st HookStore, hc HandleConfig, instanceID string, gate store.HookGate, toolUseID string, logger *log.Logger) {
	c, ok := st.(toolRanCloser)
	if !ok {
		return
	}
	closed, err := c.CloseToolRanRequests(instanceID, gate, toolUseID, hc.clock()(), hc.RelayHookGone)
	if err != nil {
		logf(logger, "hook: tool-ran close (instance=%s, tool_use_id=%s): %v", instanceID, toolUseID, err)
	}
	for _, token := range closed {
		logf(logger, "hook: request %s of %s closed: its tool ran (tool_use_id=%s)", token, instanceID, toolUseID)
	}
}

// proveRequestsGone is a hook's proof that permission requests' dialogs are
// gone (b.146 step 2c; store ProveRequestsGone, with the hook's gate and
// hc's clock): a Claude PostToolUse or PostToolUseFailure carrying a
// tool_use_id (ToolRan; never a Codex hook) proves the requests with that
// tool_use_id gone, tool_ran (none, in practice: Claude's PermissionRequest
// carries no tool_use_id, so its requests are recorded with none; b.wbs); the
// main agent's Stop, Claude StopFailure or idle-prompt Notification, a Codex Interrupt with no
// agent_id, or a verified Cursor main Stop/Interrupt (TurnEnded; child/unknown
// events prove nothing), proves every durably eligible request recorded
// before start, the hook's start (Handle's, from HandleConfig.Start),
// turn_end: a precise admission must precede start's millisecond; absent
// precision retains the whole-second created_at cut (store.RequestProof).
// A Claude subagent's
// SubagentStop (SubagentStopped; b.wbs) proves that subagent's requests
// recorded before start gone the same way, turn_end, whatever their verdict
// (store.RequestProof.AgentID); a Codex SubagentStop proves nothing. The cut
// is the hook's start, not its read: an idle-prompt Notification whose read
// lands after the next turn's PermissionRequest must not prove that request
// gone while its dialog is up, since a request proven gone no longer holds
// the row's move to working. Any other hook proves nothing. It runs first
// among the hook's writes, so the newest request it may cover is read as near
// the hook's start as possible, and before the hook's own write, which a
// request it proves no longer holds. It is fail-open: a store without it, or
// a failed write, logs and changes nothing else, and the requests stay
// unproven (plain send-keys stays refused, and one still awaiting an answer
// keeps holding the row) until a later proof. A Cursor gateway's request is
// never eligible: at the turn's completion that gateway proves the turn's
// requests gone itself, answered or not (store ProveCursorTurnEnded).
func proveRequestsGone(st HookStore, hc HandleConfig, start time.Time, instanceID string, gate store.HookGate, res ClassifyResult, logger *log.Logger) {
	var proof store.RequestProof
	switch {
	case res.ToolRan():
		proof = store.RequestProof{How: store.ProvenGoneToolRan, ToolUseID: res.ToolUseID}
	case res.TurnEnded():
		proof = store.RequestProof{How: store.ProvenGoneTurnEnd, RecordedBefore: start}
	case res.SubagentStopped():
		proof = store.RequestProof{How: store.ProvenGoneTurnEnd, AgentID: res.AgentID, RecordedBefore: start}
	default:
		return
	}
	p, ok := st.(requestProver)
	if !ok {
		return
	}
	proof.At = hc.clock()()
	n, err := p.ProveRequestsGone(instanceID, gate, proof)
	if err != nil {
		logf(logger, "hook: prove requests gone (instance=%s, event=%s): %v", instanceID, res.EventName, err)
		return
	}
	if n > 0 {
		logf(logger, "hook: %d request(s) of %s proven gone (%s, event=%s)", n, instanceID, proof.How, res.EventName)
	}
}

// proveRelayOffPromptsGone runs at the same before-state-write point as relay
// proof, using the same classification predicates and hook-start time. It has
// no tool-run proof or response authority. Store failures are fail-open: log,
// leave the records and continue the hook's own state/lifecycle write.
func proveRelayOffPromptsGone(st HookStore, start time.Time, instanceID string, gate store.HookGate, res ClassifyResult, logger *log.Logger) {
	proof := store.RequestProof{How: store.ProvenGoneTurnEnd, RecordedBefore: start}
	switch {
	case res.TurnEnded():
	case res.SubagentStopped():
		proof.AgentID = res.AgentID
	default:
		return
	}
	p, ok := st.(relayOffProver)
	if !ok {
		return
	}
	if _, err := p.ProveRelayOffPromptsGone(instanceID, gate, proof); err != nil {
		logf(logger, "hook: prove relay-off prompts gone (instance=%s, event=%s): %v", instanceID, res.EventName, err)
	}
}

// sessionStartWaitInterval is how often SessionStart re-reads its row while it
// waits for its launch's identity write (SR-22.9).
const sessionStartWaitInterval = 250 * time.Millisecond

// sessionStartWaitCap is the longest SessionStart waits for its launch's
// identity write, measured from when it began waiting on HandleConfig.Now
// (monotonic in production), whatever the pending grace period and whatever a
// launch start in the future or a clock step does (SR-22.9, SR-13.4; WD
// 2026-09-30c). It stays below the "timeout" that internal/spawn's
// synthesised settings state on the SessionStart agent-director hook entry
// (sessionStartHookTimeoutSeconds in internal/spawn, 600 s, Claude Code's
// default): cap < timeout. Nothing checks that across the two packages; each
// value is pinned in its own package's tests.
//
// The cap bounds the wait only, not the hook, so it does not guarantee that
// the hook ends itself before Claude Code kills it. Claude Code's timeout
// runs from the hook's start, not from the wait's, and the 60 s between the
// cap and the timeout is all the time left for the hook's store writes
// outside the wait. On a contended store each RecordSessionStartIdentity write
// can wait up to [store] busy_timeout_ms for the write lock, and
// recordSessionStart makes up to four: up to two in the gated write before
// the wait and up to two in the one after it (writeSessionStart's retry on a
// snapshot change). At the default (10 s) that is at most 40 s; from about
// 15 s (4 x 15 s = 60 s) the writes can outlast the headroom, and from 30 s
// the two after the wait alone can. busy_timeout_ms is accepted up to
// math.MaxInt32 ms and is not capped against this headroom (b.c7f, b.146), so
// a long store wait can still get SessionStart killed before it writes its
// result or its no_pane_recorded, with no trail record; so can any other
// death of the hook (OOM, a crash, an overloaded host).
//
// Without a successful Codex Readiness Move, such a death leaves the row
// pending although its agent runs. find-missing
// reports it (b.kdf): once the row is past its pending grace period and no
// longer held by a live launch owner, a find-missing run that finds its pane
// process alive writes liveness note unreported and leaves the row pending,
// within pending_grace_seconds plus one find-missing period, provided
// find-missing is scheduled; it marks the row missing when the agent is
// gone. unreported means the agent is alive but no hook has reported since
// its launch: it may sit at a Claude Code startup screen or idle at its
// prompt, and only something that reads the pane can tell which. The caller
// looks (read-pane) and only a caller that looked types (send-keys
// with allow_pending). A successful Codex Readiness Move clears the note
// and its unverified time without session or transcript facts. The agent's
// next applied hook also clears the note: a
// SessionStart that writes later still records the session identity and
// reports waiting unless it preserves an active state; a UserPromptSubmit
// moves it to working. D1 (ordinary hooks follow SessionStart's write) is an
// ordering assumption, not a harness guarantee: an ordinary hook arriving
// before the pane is recorded is dropped, so SessionStart can then report
// waiting while that prompt runs. Only SessionStart waits; this pane-less
// residual is documented in docs/hooks.md and docs/architecture.md.
const sessionStartWaitCap = 540 * time.Second

// recordSessionStart is Handle's SessionStart write (SR-22.9, SR-5.3): the
// gated write (writeSessionStart), and, when that did not apply only because
// the row records no pane yet, the bounded wait for the launch's identity
// write (waitForLaunchIdentity) followed by the ordinary gated write again.
//
// The wait runs only when the write reported HookReasonNoPaneRecorded and the
// row it examined is pending, records no pane_pid and is inside its pending
// grace period (store.InsidePendingGrace with hc.PendingGrace and hc.Now: the
// launch start is set and the clock reads before launch start plus the
// grace). A row with no launch start, a row past the grace, a zero grace or a
// nil hc.Now never waits. The wait ends at the earlier of two bounds: the
// grace bound (launch start plus the grace) and sessionStartWaitCap after it
// began. After the wait, the ordinary gated write runs with the snapshot it
// reads then (with its one retry on a snapshot change), and its result is the
// hook's: applied when the pane recorded meanwhile is the hook's parent;
// pid_mismatch for a leftover or stray that waited; no_pane_recorded when the
// row still records no pane at either bound (this last gated write, rather
// than a verdict of the wait, gives the reason, so an identity written
// between the last read and the bound still applies); no reason when the row
// is gone. Handle writes the one ad.hook.ignored from that result, so
// SessionStart's no_pane_recorded is written only after its bounded wait.
//
// The outcome is ad.hook.fired's upsert_outcome: updated when applied,
// no_change when not, error on a store error (returned).
func recordSessionStart(ctx context.Context, st HookStore, hc HandleConfig, instanceID string, gate store.HookGate, jsonlPath string, jsonlPresent bool, logger *log.Logger) (store.HookApplied, store.UpsertOutcome, error) {
	gate.SessionStart = true
	applied, outcome, examined, err := writeSessionStart(st, instanceID, gate, jsonlPath, jsonlPresent, logger)
	if err != nil || applied.Applied || applied.Reason != store.HookReasonNoPaneRecorded {
		return applied, outcome, err
	}
	if !waitForLaunchIdentity(ctx, st, hc, instanceID, examined, logger) {
		return applied, outcome, nil
	}
	applied, outcome, _, err = writeSessionStart(st, instanceID, gate, jsonlPath, jsonlPresent, logger)
	return applied, outcome, err
}

// writeSessionStart is one gated SessionStart write (SR-22.9, SR-5.3): read
// the row for the snapshot the write is conditioned on, then one gated
// RecordSessionStartIdentity. When only the snapshot changed (the gate held),
// it re-reads and retries once; a second change logs one line and returns not
// applied with no reason, so no ad.hook.ignored is written (decision A3). No
// row is a silent no-op (decision A2). It also returns the row it last
// examined (zero when none), which decides whether SessionStart waits.
func writeSessionStart(st HookStore, instanceID string, gate store.HookGate, jsonlPath string, jsonlPresent bool, logger *log.Logger) (store.HookApplied, store.UpsertOutcome, store.Spawn, error) {
	for attempt := 0; attempt < 2; attempt++ {
		sp, err := st.GetSpawn(instanceID)
		if errors.Is(err, store.ErrSpawnNotFound) {
			return store.HookApplied{}, store.UpsertNoChange, store.Spawn{}, nil
		}
		if err != nil {
			return store.HookApplied{}, store.UpsertError, store.Spawn{}, err
		}
		if config.IsPaneOnly(sp.Agent) {
			return store.HookApplied{}, store.UpsertNoChange, sp, nil
		}
		gate.Examined = sp.Snapshot
		applied, changed, err := st.RecordSessionStartIdentity(instanceID, gate, jsonlPath, jsonlPresent)
		if err != nil {
			return store.HookApplied{}, store.UpsertError, sp, err
		}
		if applied.Applied {
			return applied, store.UpsertUpdated, sp, nil
		}
		if !changed {
			return applied, store.UpsertNoChange, sp, nil
		}
	}
	logf(logger, "hook: SessionStart not recorded (instance=%s): the row changed twice while it was written", instanceID)
	return store.HookApplied{}, store.UpsertNoChange, store.Spawn{}, nil
}

// waitingForIdentity reports whether sp is a row a SessionStart waits on
// (SR-22.9): pending, no pane_pid recorded, and inside its pending grace
// period at now (store.InsidePendingGrace: a launch start is set and now is
// before launch start plus grace).
func waitingForIdentity(sp store.Spawn, grace time.Duration, now time.Time) bool {
	return sp.Identity.PanePID == 0 && store.InsidePendingGrace(sp.State, sp.LaunchStartedAtMillis, grace, now)
}

// waitForLaunchIdentity is SessionStart's bounded wait for its launch's
// identity write (SR-22.9; SR-13.4): it reports false, having waited not at
// all, unless examined is a row a SessionStart waits on (waitingForIdentity)
// with hc.Now wired and hc.PendingGrace positive. Otherwise it sleeps on
// hc.Clock (the production sleeper when nil) and re-reads the row through
// GetSpawn every sessionStartWaitInterval, a read only that never blocks the
// identity write, and reports true once the wait has ended: when a pane is
// recorded, the row leaves pending or changes version, the row is gone, the
// row is no longer inside its grace period (the grace bound: launch start
// plus hc.PendingGrace on hc.Now), sessionStartWaitCap has passed since the
// wait began (the cap: elapsed is hc.Now at each turn minus hc.Now at the
// start, monotonic in production, virtual in tests), ctx is cancelled, or a
// read fails (fail-open: logged, and the caller's gated write decides). The
// grace bound and the cap form one budget, min(time left to the grace bound
// at the start, sessionStartWaitCap), and each sleep is clipped so that none
// runs past either bound. As the guard against a clock that does not advance
// (or steps back during the wait), the number of re-reads is capped at what
// that budget allows: ⌊budget / sessionStartWaitInterval⌋ + 1. It writes
// nothing and makes no tmux call.
func waitForLaunchIdentity(ctx context.Context, st HookStore, hc HandleConfig, instanceID string, examined store.Spawn, logger *log.Logger) bool {
	grace := hc.PendingGrace
	if hc.Now == nil || grace <= 0 {
		return false
	}
	start := hc.Now() // the wait begins: the cap's elapsed time is measured from here
	if !waitingForIdentity(examined, grace, start) {
		return false
	}
	clock := hc.Clock
	if clock == nil {
		clock = DefaultPollClock()
	}
	bound := time.UnixMilli(examined.LaunchStartedAtMillis).Add(grace) // wall clock
	capEnd := start.Add(sessionStartWaitCap)                           // keeps start's monotonic reading
	budget := min(bound.Sub(start), sessionStartWaitCap)
	maxReads := int(budget/sessionStartWaitInterval) + 1
	for reads := 0; reads < maxReads; reads++ {
		now := hc.Now()
		// Time.Sub saturates, so no clock step can overflow either difference.
		sleep := min(bound.Sub(now), capEnd.Sub(now), sessionStartWaitInterval)
		if sleep <= 0 {
			break
		}
		clock.Sleep(ctx, sleep)
		if ctx.Err() != nil {
			break
		}
		sp, err := st.GetSpawn(instanceID)
		if errors.Is(err, store.ErrSpawnNotFound) {
			break
		}
		if err != nil {
			logf(logger, "hook: SessionStart wait (instance=%s): read row: %v", instanceID, err)
			break
		}
		if sp.State != examined.State || sp.Snapshot.RowVersion != examined.Snapshot.RowVersion ||
			!waitingForIdentity(sp, grace, hc.Now()) {
			break
		}
	}
	return true
}

// transcriptPresent reports whether the hook-reported transcript path exists
// on disk (b.v2c AC1): a fresh Claude session writes no .jsonl transcript
// until its first user turn, so the path a payload reports may not exist yet.
// SessionStart records the path only when present, otherwise NULL. Later
// main-agent hooks can fill that NULL path; Claude state reads and sweeps also
// try recovery (AC3). A stat error other than not-exist (e.g. a
// permission wall) is treated as "not present" — the same conservative
// posture the resume fallback takes. An empty path is not present.
func transcriptPresent(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// logf logs to the supplied logger, falling back to a no-op when nil so
// production hook fires with a stripped-down env (no error_log_path) don't
// crash on the logging path.
func logf(logger *log.Logger, format string, args ...any) {
	if logger == nil {
		return
	}
	logger.Printf(format, args...)
}

// Compile-time assertions that *store.Store satisfies HookStore and the
// optional outcomeTransitioner interface. Keeps the production wiring
// honest if the store or interfaces grow.
var _ HookStore = (*store.Store)(nil)
var _ outcomeTransitioner = (*store.Store)(nil)
var _ waitingIfWorkingTransitioner = (*store.Store)(nil)
var _ toolRanCloser = (*store.Store)(nil)
var _ requestProver = (*store.Store)(nil)
var _ endReporter = (*store.Store)(nil)
var _ jsonlHealer = (*store.Store)(nil)
