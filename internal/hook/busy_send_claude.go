package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gabemahoney/agent-director/internal/busysend"
	"github.com/gabemahoney/agent-director/internal/store"
)

// Claude's busy-send route A (SR-3.4, SR-3.5): a covered Claude Launch's Held
// Messages reach the agent only as the output of one of its owned hooks. At
// turn end, while it is idle, and for a force, that is its FileChanged hook
// with asyncRewake, which Claude Code turns into a queued wake prompt. That
// prompt is the hook's text inside Claude Code's measured wrapping, recorded
// in the Launch's Wait Turn snapshot: a fixed prefix
// naming the hook, the text with two closing tags escaped, and a fixed
// suffix. AD's own UserPromptSubmit hook sees the wrapped prompt; removing the
// exact envelope and rejecting unrecoverable escapes lets the store compare
// each awaiting body in its raw or sighting-only escaped form for SR-3.3's
// take evidence (recordClaudeSighting). Input issued into a running turn at a
// tool boundary is seen by no such hook: the parent Stop or StopFailure ending
// that turn is its take evidence instead (recordClaudeTurnEnd). No marker,
// nonce or id is ever added to the text. A startup/resume SessionStart re-wake
// repeats the identity write then makes the same ordinary claim without a file event,
// using its captured executable's separately measured wrapping.
// A force (SR-3.4, SR-4.2) takes the same wake: while its call runs, each
// wake issues at most its one frozen prompt that may issue now, and the same
// sighting is that prompt's admission. The force's call alone touches the
// wake to advance it.
// Steer Turn (SR-3.4, SR-3.1) goes the same route at a parent tool boundary
// instead: the owned PostToolBatch hook of the running turn returns the next
// prompt of the Steer Turn prefix, its body unchanged, as its stdout's one
// additionalContext (handleClaudeSteer), measured by the Launch's Steer Turn
// snapshot. That is the input issued into a running turn whose
// parent Stop or StopFailure is its take evidence.

// unwrapClaudeWake removes the captured Launch's exact UserPromptSubmit envelope,
// returning the observed body, or false when the prompt is not a wake in that
// wrapping or contains one of w's Raw or Escaped literals: those escaped forms
// cannot distinguish literal input from escaped input, and the raw forms
// should never survive the provider's escaping. Nothing is trimmed or
// normalized; additional measured body
// escapes are forward-matched against all awaiting candidates in the store.
// A changed envelope matches nothing, so it gives no evidence (SR-3.5).
func unwrapClaudeWake(prompt string, w store.BusySendWrapping) ([]byte, bool) {
	if w.Prefix == "" || len(prompt) <= len(w.Prefix)+len(w.Suffix) ||
		!strings.HasPrefix(prompt, w.Prefix) || !strings.HasSuffix(prompt, w.Suffix) {
		return nil, false
	}
	body := prompt[len(w.Prefix) : len(prompt)-len(w.Suffix)]
	for _, e := range w.Escapes {
		if strings.Contains(body, e.Escaped) || strings.Contains(body, e.Raw) {
			return nil, false
		}
	}
	return []byte(body), true
}

// EventNameFileChanged is Claude Code's FileChanged hook, busy send's owned
// wake (SR-3.4): registered with asyncRewake for a covered Claude Launch only.
const EventNameFileChanged = "FileChanged"

// EventNamePostToolBatch is Claude Code's PostToolBatch hook, busy send's
// owned steer (SR-3.4): registered, synchronous, for a covered Claude Launch
// only.
const EventNamePostToolBatch = "PostToolBatch"

// ErrRewake is Handle's result when an owned re-wake hook wrote one whole
// wake prompt to its error stream: the verb exits RewakeExitCode, which is
// what makes Claude Code take that stream as the agent's next input. Any other
// re-wake result exits 0, so a partial or failed write is never taken.
var ErrRewake = errors.New("hook: wake prompt written")

// RewakeExitCode is the exit status of a hook that wrote a wake (ErrRewake).
const RewakeExitCode = 2

// IsClaudeStartupRewake confines the internal hook flag to the two measured
// main-agent SessionStart sources. CLI output setup uses the same check as
// Handle, before any diagnostic or permission-response path can run.
func IsClaudeStartupRewake(agent string, raw json.RawMessage) bool {
	res, err := ClassifyEvent(agent, raw)
	return err == nil && claudeStartupRewakeSource(res) != ""
}

func claudeStartupRewakeSource(res ClassifyResult) store.BusySendClaimSource {
	if res.Agent != store.AgentClaude || res.EventName != "SessionStart" || res.AgentID != "" ||
		!claudeCallbackSession(res, res.SessionID) {
		return ""
	}
	switch res.SessionStartSource {
	case "startup":
		return store.BusySendClaimClaudeStartup
	case "resume":
		return store.BusySendClaimClaudeResume
	}
	return ""
}

// claudeWakeBudgets are one wake's or steer's finite phases (SR-3.2): the
// issue phase bounds eligibility, the claim and the issue commit; the job
// bounds the output write (stderr or stdout); cleanup records what it
// observed. Each is far inside Claude Code's command-hook timeout.
var claudeWakeBudgets = busysend.Budgets{Issue: 30 * time.Second, Job: time.Minute, Cleanup: 30 * time.Second}

// claudeRouteStore is the store surface the Claude route drives: the
// coordinator's guarded steps and the route's own facts. *store.Store has it;
// a store without it delivers nothing.
type claudeRouteStore interface {
	busysend.Store
	ReadBusySendRouteFacts(ctx context.Context, instanceID string, gate store.HookGate) (store.BusySendRouteFacts, error)
}

// routeFactsReader is the route facts read alone, for eligible wake hints
// and legacy SessionStart watch output.
type routeFactsReader interface {
	ReadBusySendRouteFacts(ctx context.Context, instanceID string, gate store.HookGate) (store.BusySendRouteFacts, error)
}

// claudeRouteFacts is the Claude route's delivery authority (SR-3.4): it reads
// the route facts of a main-agent Claude hook and reports whether, for the
// hook's own gate and session, its Launch is a covered Claude Launch with
// route A and a wake endpoint. A callback from another, a missing or a
// changed session has none (claudeCallbackSession), whatever lifecycle
// tracking records from it. Such ordinary refusals are silent; a facts read
// that fails for another reason than a missing row is logged to the hook's
// diagnostic sink, and also authorizes nothing.
func claudeRouteFacts(ctx context.Context, st HookStore, instanceID string, gate store.HookGate, res ClassifyResult, logger *log.Logger) (store.BusySendRouteFacts, bool) {
	f, ok, err := readClaudeRouteFacts(ctx, st, instanceID, gate, res)
	if err != nil && !errors.Is(err, store.ErrSpawnNotFound) {
		logf(logger, "hook: busy-send route facts (instance=%s, event=%s): %v", instanceID, res.EventName, err)
	}
	return f, ok
}

// readClaudeRouteFacts checks callback authority for claudeRouteFacts,
// keeping read failures distinct from ineligibility. claudeRouteFacts silently
// declines ordinary refusals and missing rows, logs other read failures to
// the hook diagnostic sink, and authorizes no delivery on a failed read.
func readClaudeRouteFacts(ctx context.Context, st HookStore, instanceID string, gate store.HookGate, res ClassifyResult) (store.BusySendRouteFacts, bool, error) {
	r, ok := st.(routeFactsReader)
	if !ok || res.Agent != store.AgentClaude || res.AgentID != "" {
		return store.BusySendRouteFacts{}, false, nil
	}
	f, err := r.ReadBusySendRouteFacts(ctx, instanceID, gate)
	if err != nil {
		return store.BusySendRouteFacts{}, false, err
	}
	if !f.GateHolds || !f.Covered || f.Ended || f.WakePath == "" ||
		f.Destination.RouteKind != store.BusySendRouteClaudeHooks || !claudeCallbackSession(res, f.Destination.SessionID) {
		return store.BusySendRouteFacts{}, false, nil
	}
	return f, true, nil
}

// claudeCallbackSession reports whether a Claude callback is from session, the
// current Launch's recorded session: the session its transcript path names
// (the one lifecycle tracking records) is nonempty and session, and a
// session_id the payload also carries is the same.
func claudeCallbackSession(res ClassifyResult, session string) bool {
	return res.SessionID != "" && res.SessionID == session && (res.PayloadSessionID == "" || res.PayloadSessionID == res.SessionID)
}

// writeClaudeWatchPath runs after a covered Claude SessionStart's own write.
// Settings normally register the wake before SessionStart; that route emits
// nothing and hints exactly once iff fresh facts after force recovery show
// Held > 0, regardless of Awaiting. Paths unsafe for the settings matcher keep
// the legacy prepare and watchPaths output. It first finishes a force abandoned
// by its call, without granting force authority.
func writeClaudeWatchPath(ctx context.Context, stdout io.Writer, st HookStore, hc HandleConfig,
	instanceID string, gate store.HookGate, res ClassifyResult, logger *log.Logger) {
	writeClaudeWatchPathHint(ctx, stdout, st, hc, instanceID, gate, res, true, logger)
}

func writeClaudeCompactWatchPath(ctx context.Context, stdout io.Writer, st HookStore, hc HandleConfig,
	instanceID string, gate store.HookGate, res ClassifyResult, cleared bool, logger *log.Logger) {
	legacy := gate.ClaudeCompaction == nil || gate.ClaudeCompaction.Generation == 0
	writeClaudeWatchPathHint(ctx, stdout, st, hc, instanceID, gate, res, legacy, logger)
	if cleared {
		resignalClaudeCompactionWake(ctx, st, hc, instanceID, gate, res, logger)
	}
}

func writeClaudeWatchPathHint(ctx context.Context, stdout io.Writer, st HookStore, hc HandleConfig,
	instanceID string, gate store.HookGate, res ClassifyResult, hint bool, logger *log.Logger) {
	f, ok := claudeRouteFacts(ctx, st, instanceID, gate, res, logger)
	if !ok {
		return
	}
	hint = hint && !f.Compacting
	recoverClaudeAbandonedForce(ctx, st, hc, instanceID, f, hint && !store.ClaudeStaticWakePathSafe(f.WakePath), logger)
	if store.ClaudeStaticWakePathSafe(f.WakePath) {
		// Re-read after force recovery and this SessionStart's durable write.
		if hint {
			resignalClaudeWake(ctx, st, hc, instanceID, gate, res, logger)
		}
		return
	}
	id, ok := st.(interface{ StoreID() string })
	if !ok || hc.PrepareBusySendWake == nil {
		return
	}
	path, err := hc.PrepareBusySendWake(id.StoreID(), f.Destination.LaunchToken)
	if err != nil || path != f.WakePath {
		logf(logger, "hook: busy-send wake endpoint (instance=%s): %v", instanceID, err)
		return
	}
	out, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "SessionStart", "watchPaths": []string{f.WakePath}}})
	if err == nil {
		_, err = fmt.Fprintln(stdout, string(out))
	}
	if err != nil {
		logf(logger, "hook: busy-send watch path (instance=%s): %v", instanceID, err)
		return
	}
}

// Only the first matching completion hints, and only after manual idle
// compaction. Completing an auto-compact does not end its running turn.
func resignalClaudeCompactionWake(ctx context.Context, st HookStore, hc HandleConfig, instanceID string, gate store.HookGate, res ClassifyResult, logger *log.Logger) {
	f, ok := claudeRouteFacts(ctx, st, instanceID, gate, res, logger)
	if !ok || f.Compacting || f.State != store.StateWaiting || f.PermissionHold || f.Held == 0 || f.Awaiting > 0 || claudeForceCallRunning(f, hc.clock()()) {
		return
	}
	if guarded, ok := st.(interface {
		ResignalClaudeEndWake(context.Context, string, store.HookGate, time.Time) error
	}); ok {
		if err := guarded.ResignalClaudeEndWake(ctx, instanceID, gate, hc.clock()()); err != nil {
			logf(logger, "hook: compaction completion wake (instance=%s): %v", instanceID, err)
		}
		return
	}
	if err := notifyClaudeOrdinaryWake(ctx, st, instanceID, f.WakePath, hc.TouchBusySendWake); err != nil {
		logf(logger, "hook: compaction completion wake (instance=%s): %v", instanceID, err)
	}
}

// The caller selects its event's hint eligibility and endpoint. The store
// rechecks the hold at the actual touch, including after a racing PreCompact.
func notifyClaudeOrdinaryWake(ctx context.Context, st HookStore, instanceID, wakePath string, touch func(string) error) error {
	if guarded, ok := st.(interface {
		NotifyBusySendOrdinary(context.Context, string, string, func(string) error) error
	}); ok {
		return guarded.NotifyBusySendOrdinary(ctx, instanceID, wakePath, touch)
	}
	if touch == nil {
		touch = store.TouchBusySendWake
	}
	return touch(wakePath)
}

// busySendTurnEnder is the store's turn-end take evidence: its entry read
// (store.Store ReadBusySendTurnEndPrompts) and its write
// (RecordBusySendTurnEnd). A store without it records none.
type busySendTurnEnder interface {
	ReadBusySendTurnEndPrompts(context.Context, store.BusySendTurnEnd) ([]store.BusySendTurnEndPrompt, error)
	RecordBusySendTurnEnd(context.Context, store.BusySendTurnEnd) (store.BusySendTurnEndResult, error)
}

// readClaudeTurnEnd reads an owned parent Claude Stop or StopFailure's take
// evidence at entry (SR-3.3; E4 Main Agent decisions 1 and 2), before its own
// gated write and any wait on another writer. Only these events with no
// agent_id and a consistent payload session read it, for the hook's gate in
// the current covered Launch (claudeRouteFacts). A subagent's or background
// callback, a SubagentStop, a Notification or any other event never does.
// observed is the hook's start (Handle's start), captured before any store
// call. The read returns ordinary tool-boundary prompts whose completion was
// committed before its SQLite snapshot, with an output observation strictly
// before observed (store.ReadBusySendTurnEndPrompts): a completion that
// commits after the snapshot never counts at this turn end, while the time
// comparison relies on the wall clock, which a step can misorder. It returns
// nil when there is nothing to record; a failed read is logged and supplies
// no evidence.
func readClaudeTurnEnd(ctx context.Context, st HookStore, instanceID string, gate store.HookGate, res ClassifyResult,
	observed time.Time, logger *log.Logger) *store.BusySendTurnEnd {
	if res.Agent != store.AgentClaude || (res.EventName != EventNameStop && res.EventName != EventNameStopFailure) || res.AgentID != "" || res.UnknownEvent {
		return nil
	}
	s, ok := st.(busySendTurnEnder)
	if !ok {
		return nil
	}
	f, ok := claudeRouteFacts(ctx, st, instanceID, gate, res, logger)
	if !ok {
		return nil
	}
	te := store.BusySendTurnEnd{InstanceID: instanceID, Gate: gate, Destination: f.Destination, At: observed}
	prompts, err := s.ReadBusySendTurnEndPrompts(ctx, te)
	if err != nil {
		logf(logger, "hook: busy-send turn end read (instance=%s): %v", instanceID, err)
		return nil
	}
	if len(prompts) == 0 {
		return nil
	}
	te.Prompts = prompts
	return &te
}

// recordClaudeTurnEnd records te, a parent Claude Stop or StopFailure's entry read
// (readClaudeTurnEnd), as take evidence after that event's own gated write
// applied and before resignalClaudeWake reads the awaiting count. The store
// revalidates the gate and destination in its own transaction and admits
// only te's tool-boundary prompts still at their entry revision. A turn end
// never admits or orders a wake. A nil te records nothing.
// It is fail-open: it writes nothing to stdout, carries no continuation,
// permission decision or force authority, and a failure is logged and
// supplies no evidence.
func recordClaudeTurnEnd(ctx context.Context, st HookStore, te *store.BusySendTurnEnd, logger *log.Logger) {
	s, ok := st.(busySendTurnEnder)
	if te == nil || !ok {
		return
	}
	if _, err := s.RecordBusySendTurnEnd(ctx, *te); err != nil {
		logf(logger, "hook: busy-send turn end (instance=%s): %v", te.InstanceID, err)
	}
}

// resignalClaudeWake is the main agent's eligible wake hint (decision 10).
// After its own applied write and force recovery, a static-route SessionStart
// hints exactly once iff fresh facts show Held > 0, regardless of Awaiting.
// After a Stop's, StopFailure's or idle Notification's own applied write, a
// covered Claude Launch with Messages Held and no earlier input still awaiting
// evidence it was taken gets its wake endpoint touched. So does one
// whose force was abandoned by its call (claudeForceAbandoned), even with no
// Message Held because the force still claims them all: this turn end is the
// agent's eligible event, and the wake's ordinary invocation finishes that
// force first (busysend.Coordinator.Deliver; E5 decision 7). It claims
// nothing, emits nothing and carries no force authority: the owned FileChanged
// hook decides again from SQLite, and issues a forced prompt only while a
// force's call runs. A lost touch leaves the Messages Held, and the abandoned
// force open, for the next eligible event.
func resignalClaudeWake(ctx context.Context, st HookStore, hc HandleConfig, instanceID string, gate store.HookGate, res ClassifyResult, logger *log.Logger) {
	startup := res.EventName == "SessionStart"
	if !startup && res.EventName != EventNameStop && res.EventName != EventNameStopFailure && !res.WaitingIfWorking {
		return
	}
	f, ok := claudeRouteFacts(ctx, st, instanceID, gate, res, logger)
	if !ok || f.Compacting {
		return
	}
	// SessionStart hints iff fresh Held > 0, even when input is Awaiting;
	// an abandoned force alone with no Held Messages supplies no hint.
	if startup {
		if f.Held <= 0 {
			return
		}
		if err := notifyClaudeOrdinaryWake(ctx, st, instanceID, f.WakePath, hc.TouchBusySendWake); err != nil {
			logf(logger, "hook: busy-send SessionStart wake (instance=%s): %v", instanceID, err)
		}
		return
	}
	if !claudeForceAbandoned(f, hc.clock()()) && (f.Held == 0 || f.Awaiting > 0) {
		return
	}
	if gate.ClaudeEnd != nil {
		if guarded, ok := st.(interface {
			ResignalClaudeEndWake(context.Context, string, store.HookGate, time.Time) error
		}); ok {
			if err := guarded.ResignalClaudeEndWake(ctx, instanceID, gate, hc.clock()()); err != nil {
				logf(logger, "hook: Claude turn-end wake (instance=%s): %v", instanceID, err)
			}
		}
		return
	}
	_ = notifyClaudeOrdinaryWake(ctx, st, instanceID, f.WakePath, nil)
}

// abandonedForceReleaser is the store's abandoned-force release
// (store.ReleaseAbandonedBusySendForce). A store without it releases nothing.
type abandonedForceReleaser interface {
	ReleaseAbandonedBusySendForce(ctx context.Context, instanceID string, at time.Time) (store.BusySendForceRelease, error)
}

// recoverClaudeAbandonedForce is an eligible event of a covered Claude Launch
// whose force was abandoned by its call (claudeForceAbandoned on f, the
// event's own authenticated route facts) finishing that force (SR-3.1,
// SR-3.2, SR-4.3; E5 decision 7) through the shared release, as its own
// transaction: it fences the force by owner revision, returns its
// never-issued Messages to Held in accepted order and finishes it by the
// call-end rules; a call end recorded meanwhile wins and the release changes
// nothing. When touchReturned is true it hints for returned Messages.
// Static-route SessionStart leaves it false, then hints exactly once iff fresh
// facts show Held > 0, regardless of Awaiting. No Held means no hint, even for
// an abandoned force. It issues nothing and grants no force authority. A
// failure is logged and leaves the force for the next eligible event.
func recoverClaudeAbandonedForce(ctx context.Context, st HookStore, hc HandleConfig, instanceID string, f store.BusySendRouteFacts, touchReturned bool, logger *log.Logger) {
	r, ok := st.(abandonedForceReleaser)
	now := hc.clock()()
	if !ok || !claudeForceAbandoned(f, now) {
		return
	}
	rel, err := r.ReleaseAbandonedBusySendForce(ctx, instanceID, now)
	if err != nil {
		logf(logger, "hook: busy-send abandoned force (instance=%s): %v", instanceID, err)
		return
	}
	if touchReturned && rel.Returned > 0 && rel.WakePath != "" {
		_ = notifyClaudeOrdinaryWake(ctx, st, instanceID, rel.WakePath, nil)
	}
}

// recoverClaudeInputForce is an owned main-agent Claude UserPromptSubmit's
// provider-input completion (SR-3.1), after its own gated write applied and
// its sighting, if any, was offered (recordClaudeSighting): for the hook's
// gate and session in the current covered Launch (claudeRouteFacts), it
// finishes a force abandoned by its call (recoverClaudeAbandonedForce), so a
// sighting that arrives after the force's recorded deadline both admits its
// prompt and ends the force. A sighting may secure the issued wake's order
// once its output is written; only this separate release returns the force's
// never-issued tail and fences its job.
func recoverClaudeInputForce(ctx context.Context, st HookStore, hc HandleConfig, instanceID string, gate store.HookGate, res ClassifyResult, logger *log.Logger) {
	if !gate.ClaudeTurnStart {
		return
	}
	if f, ok := claudeRouteFacts(ctx, st, instanceID, gate, res, logger); ok {
		recoverClaudeAbandonedForce(ctx, st, hc, instanceID, f, true, logger)
	}
}

// claudeForceCallRunning reports whether f names a force whose call still
// runs at now: running, with no call end recorded and its recorded deadline
// not passed. That call owns its claims and every forced wake (SR-3.4).
func claudeForceCallRunning(f store.BusySendRouteFacts, now time.Time) bool {
	return f.ForceCallDeadlineMillis != 0 && now.UnixMilli() <= f.ForceCallDeadlineMillis
}

// claudeForceBudgets is a forced wake's budgets at now: what remains of the
// running force's original issue phase and of its call, from f's recorded
// deadlines (SR-3.2). They bound the whole invocation, its first prompt read
// included, so no wake starts a budget of its own; false once the issue phase
// has ended, when nothing may issue.
func claudeForceBudgets(f store.BusySendRouteFacts, now time.Time) (busysend.Budgets, bool) {
	issue := time.UnixMilli(f.ForceIssueDeadlineMillis).Sub(now)
	call := time.UnixMilli(f.ForceCallDeadlineMillis).Sub(now)
	if issue <= 0 || call < issue {
		return busysend.Budgets{}, false
	}
	return busysend.Budgets{Issue: issue, Job: call}, true
}

// claudeForceAbandoned reports whether f names a force whose call never
// reached its end: running, with no call end recorded, past its recorded
// deadline at now, compared in milliseconds as
// store.ReleaseAbandonedBusySendForce compares it.
func claudeForceAbandoned(f store.BusySendRouteFacts, now time.Time) bool {
	return f.ForceCallDeadlineMillis != 0 && now.UnixMilli() > f.ForceCallDeadlineMillis
}

// handleClaudeWake is the owned FileChanged hook (SR-3.4; decision 10): a
// file change reported by the agent process the gate names makes one finite
// coordinator invocation through claudeRoute, which
// re-reads SQLite and emits at most one whole prompt on stderr. While a force's
// call runs (claudeForceCallRunning) the wake is that force's forced wake
// (busysend.Coordinator.DeliverForcePrompt): it issues only the force's frozen
// prompt that may issue now, whatever the turn, Dialog or compaction state,
// and never falls through to ordinary work, whose claim the force's hand-over
// bars. The force's original deadlines bound that whole invocation, its first
// prompt read included (claudeForceBudgets); past its issue phase it reads
// and writes nothing. Otherwise it is the ordinary invocation at the turn-end
// boundary, which first finishes an abandoned force and emits only when
// eligible Held work and the agent's state authorize it. It reports whether
// that prompt was written whole (the hook then exits 2). The changed path
// supplies no authority: a subagent's callback, a stale gate or an uncovered
// Launch delivers nothing. FileChanged writes no lifecycle state.
func handleClaudeWake(ctx context.Context, stderr io.Writer, st HookStore, hc HandleConfig, instanceID string, gate store.HookGate, res ClassifyResult, logger *log.Logger) bool {
	return handleClaudeRewake(ctx, stderr, st, hc, instanceID, gate, res, "", "", logger)
}

// handleClaudeRewake shares FileChanged's claim, bounded output and take
// evidence. A SessionStart source is ordinary only: a live force owns its
// frozen FileChanged prompts and blocks the ordinary claim. Neither startup
// callback touches a file or borrows that force's authority or deadlines.
func handleClaudeRewake(ctx context.Context, stderr io.Writer, st HookStore, hc HandleConfig, instanceID string, gate store.HookGate, res ClassifyResult,
	source store.BusySendClaimSource, startupToken string, logger *log.Logger) bool {
	rs, ok := st.(claudeRouteStore)
	if !ok || stderr == nil {
		return false
	}
	f, ok := claudeRouteFacts(ctx, st, instanceID, gate, res, logger)
	if !ok {
		return false
	}
	// Pin startup to the Launch examined before its own identity write, too:
	// a replacement can precede even the first authenticated route read.
	if source != "" && (startupToken == "" || f.Destination.LaunchToken != startupToken) {
		return false
	}
	limits, offered := f.Capabilities.Mode(store.BusySendWaitTurn)
	if !offered {
		return false
	}
	limits, offered = store.ClaudeRewakeMode(limits, source)
	if !offered {
		return false
	}
	route := newClaudeRoute(rs, hc, instanceID, gate, f, limits, stderr, logger)
	c := busysend.Coordinator{Store: rs, Route: route, Budgets: claudeWakeBudgets, Now: hc.clock()}
	deliver, ev := c.Deliver, busysend.Event{InstanceID: instanceID, Boundary: store.BusySendBoundaryTurnEnd, Source: source}
	if now := c.Now(); source == "" && claudeForceCallRunning(f, now) {
		b, ok := claudeForceBudgets(f, now)
		if !ok {
			// The force's issue phase has ended: its call alone settles it.
			return false
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, b.Job)
		defer cancel()
		route.force, c.Budgets = true, b
		deliver, ev.Boundary = c.DeliverForcePrompt, store.BusySendBoundaryForce
	}
	out, err := deliver(ctx, ev)
	if err != nil {
		logf(logger, "hook: busy-send wake (instance=%s): %v", instanceID, err)
	}
	for _, d := range out.Issued {
		if d.Output == store.BusySendOutputComplete {
			return true
		}
	}
	return false
}

// handleClaudeSteer is the owned PostToolBatch hook (SR-3.4, SR-3.1, SR-2.5,
// SR-3.9): a parent tool boundary of the Launch's running turn, from the agent
// process the gate names, makes one finite coordinator invocation at the
// tool_boundary boundary through claudeRoute in its steer mode. As the
// agent's eligible event, that invocation first finishes a force abandoned by
// its call (busysend.Coordinator.Deliver; E5 decision 7), whatever it then
// decides. It then claims the Steer Turn Messages ahead of the first Wait
// Turn Message, partitioned under the Steer Turn row's limits and measure,
// and writes at most the first prompt, whole, as stdout's one PostToolBatch
// additionalContext; its never-issued rest returns to Held, ahead of every
// later Message, for the next parent boundary or, once the turn ends, the
// wake. It waits on neither the running turn nor earlier steered input still
// awaiting take evidence, but on an unresolved wake, the Launch's own waits
// and a Dialog. The store's guards still judge order, transport, the turn, the helper and the
// pause fence. It never carries a force's authority: a live force's
// hand-over bars its claim. A subagent's or background child's callback
// (agent_id), another or a changed session, a stale gate, an uncovered
// Launch, a snapshot offering no Steer Turn, or a failed read delivers and
// consumes nothing. It writes no state, answers no permission and returns no
// decision or stop control: PostToolBatch is not a state report, and the hook
// exits 0 whatever it wrote.
func handleClaudeSteer(ctx context.Context, stdout io.Writer, st HookStore, hc HandleConfig, instanceID string, gate store.HookGate, res ClassifyResult, logger *log.Logger) {
	rs, ok := st.(claudeRouteStore)
	if !ok || stdout == nil {
		return
	}
	f, ok := claudeRouteFacts(ctx, st, instanceID, gate, res, logger)
	if !ok {
		return
	}
	limits, offered := f.Capabilities.Mode(store.BusySendSteerTurn)
	if !offered {
		return
	}
	route := newClaudeRoute(rs, hc, instanceID, gate, f, limits, stdout, logger)
	route.steer = true
	c := busysend.Coordinator{Store: rs, Route: route, Budgets: claudeWakeBudgets, Now: hc.clock()}
	if _, err := c.Deliver(ctx, busysend.Event{InstanceID: instanceID, Boundary: store.BusySendBoundaryToolBoundary}); err != nil {
		logf(logger, "hook: busy-send steer (instance=%s): %v", instanceID, err)
	}
}

// newClaudeRoute is the route of one owned callback that claudeRouteFacts
// authenticated with f: it pins f's destination, the callback's own session
// included, with that Launch's stored numerical limits. Wrapping is stored
// for ordinary/force wakes and steer; startup/resume use the captured hook
// executable's compiled wrapping for this invocation. It records this hook
// process's identity, when readable, as its helper issuer.
func newClaudeRoute(st claudeRouteStore, hc HandleConfig, instanceID string, gate store.HookGate, f store.BusySendRouteFacts,
	limits store.BusySendModeLimits, out io.Writer, logger *log.Logger) *claudeRoute {
	r := &claudeRoute{st: st, instanceID: instanceID, dest: f.Destination, gate: gate, limits: limits,
		startupPrompt: hc.ClaudeStartupPrompt, out: out, logger: logger}
	if self := hc.self(); self.PID > 0 && self.Starttime != "" {
		r.issuer = &store.BusySendIssuer{Role: store.BusySendProcessHelper, PID: self.PID, StartTime: self.Starttime,
			PIDNamespace: self.PIDNamespace}
		if leases, ok := st.(interface {
			TakeBusySendHelperLease(string, store.BusySendIssuer) error
		}); ok && self.PIDNamespace != "" {
			if err := leases.TakeBusySendHelperLease(f.Destination.LaunchID, *r.issuer); err != nil {
				logf(logger, "hook: busy-send helper lease unavailable (instance=%s): %v", instanceID, err)
			}
		}
	}
	return r
}

// claudeRoute is Claude's route A on the provider-neutral coordinator
// (busysend.Route): an owned FileChanged or startup/resume SessionStart hook's
// one invocation, issuing at most one prompt (More false) on its own error
// stream, or in its steer mode a parent PostToolBatch hook's, issuing at most
// one on its stdout.
type claudeRoute struct {
	// force is whether the invocation is a running force's forced wake
	// (handleClaudeWake): its waits keep only the Launch's own (launchWait),
	// skipping the turn-end, Dialog and compaction readiness waits (SR-4.2).
	force bool
	// steer is whether the invocation is a parent PostToolBatch's Steer Turn
	// at a tool boundary (handleClaudeSteer): its waits keep the Launch's own
	// and a Dialog's but not the running turn's or earlier steered input's awaiting
	// evidence, it is not race-exposed (SR-3.3a), and its output is one
	// additionalContext envelope (claudeSteerEnvelope).
	steer      bool
	st         claudeRouteStore
	instanceID string
	// dest is the destination the callback was authenticated for
	// (claudeRouteFacts): its Launch and token, provider, session, route and
	// connection, the one it may claim and issue for. A replacement, even one
	// that reuses the provider session, is never adopted.
	dest store.BusySendDestination
	gate store.HookGate
	// limits retain the captured Launch's numerical limits and its stored
	// Wait Turn wrapping (Steer Turn for a steer). Startup/resume substitute
	// only this captured hook executable's compiled wrapping, without changing
	// the persisted snapshot.
	limits store.BusySendModeLimits
	// startupPrompt is HandleConfig.ClaudeStartupPrompt: whether agent
	// arguments carry a startup prompt, which goes first in the Launch's
	// order, asked only on a fresh or reused Launch's first turn; nil issues
	// nothing on any Launch.
	startupPrompt func(args []string) bool
	// issuer is this hook process's own identity, nil when unreadable.
	issuer *store.BusySendIssuer
	// envelope is a steer's whole output for the prompt Authorize last
	// authorized (envelopeHandover, envelopeIndex), serialized there before
	// that prompt's issue commit; Issue writes it as is.
	envelope         []byte
	envelopeHandover string
	envelopeIndex    int
	out              io.Writer
	logger           *log.Logger
}

// event names the route's callback in its diagnostics.
func (r *claudeRoute) event() string {
	if r.steer {
		return "steer"
	}
	return "wake"
}

// facts re-reads the route facts; a failed read is logged, and the caller
// keeps custody with readiness_unknown.
func (r *claudeRoute) facts(ctx context.Context) (store.BusySendRouteFacts, bool) {
	f, err := r.st.ReadBusySendRouteFacts(ctx, r.instanceID, r.gate)
	if err != nil {
		logf(r.logger, "hook: busy-send route facts (instance=%s): %v", r.instanceID, err)
		return f, false
	}
	return f, true
}

// Eligibility reads the route's own boundary (SR-3.3) at the callback's
// pinned destination: once that is no longer the current one (another Launch
// or token, session, route or connection), the callback is stale, and claims
// and records nothing. Only the main agent at its prompt, with no earlier
// issued input lacking take evidence, may be woken; Claude cannot exclude a
// person's typing or a sibling Stop hook's continuation, so every wake
// attempt is race-exposed (SR-3.3a). A steer goes into the running turn at its
// parent tool boundary and is no Wait Turn attempt, so it is not
// race-exposed. A failed read of the facts claims nothing and waits
// readiness_unknown.
func (r *claudeRoute) Eligibility(ctx context.Context, _ busysend.Event) (busysend.Eligibility, error) {
	if r.startupPrompt == nil {
		logf(r.logger, "hook: busy-send %s (instance=%s): no startup seam (HandleConfig.ClaudeStartupPrompt); nothing issued", r.event(), r.instanceID)
	}
	f, ok := r.facts(ctx)
	switch {
	case !ok:
		return busysend.Eligibility{Wait: store.BusySendWaitReadinessUnknown,
			Destination: store.BusySendDestination{LaunchID: r.dest.LaunchID}}, nil
	case f.Destination != r.dest:
		// With no Launch named, the coordinator records no wait either.
		return busysend.Eligibility{Wait: store.BusySendWaitReadinessUnknown}, nil
	}
	return busysend.Eligibility{Wait: r.wait(f), Destination: r.dest, RaceExposed: !r.steer}, nil
}

// wait is the cause that forbids a wake or steer now, "" for none. A forced
// wake's is launchWait's alone: the store's issue guard judges the force's
// order, ownership, destination and pause fence. A steer's is launchWait's or
// a Dialog's: its tool boundary is inside the running turn, so neither that
// turn nor earlier steered input still awaiting take evidence holds it (E4
// Main Agent decision 2). An earlier wake keeps the store's order barrier
// until its sighting and written output are both recorded (O4 P-b); its
// guards also judge transport, turn, helper and pause fence.
func (r *claudeRoute) wait(f store.BusySendRouteFacts) store.BusySendWaitReason {
	if w := r.launchWait(f); w != "" || r.force {
		return w
	}
	switch {
	case f.PermissionHold || f.State == store.StateCheckPermission || f.State == store.StateAskUser:
		return store.BusySendWaitDialog
	case f.Compacting:
		return store.BusySendWaitCompaction
	case r.steer:
		return ""
	case f.State == store.StateWorking:
		return store.BusySendWaitTurnRunning
	case f.Awaiting > 0 || f.State != store.StateWaiting:
		return store.BusySendWaitReadinessUnknown
	}
	return ""
}

// launchWait is the cause that forbids any wake, forced or not, now: the
// route's authority, the Launch's lifecycle and startup-input precedence. ""
// for none.
func (r *claudeRoute) launchWait(f store.BusySendRouteFacts) store.BusySendWaitReason {
	firstTurn := f.TurnStarts == 0 && f.Kind != store.BusySendLaunchResume && f.Kind != store.BusySendLaunchMigrated
	switch {
	case !f.GateHolds || !f.Covered || f.Destination.RouteKind != store.BusySendRouteClaudeHooks:
		return store.BusySendWaitRouteUnavailable
	case f.Ended || f.State == store.StateEnded || f.State == store.StateMissing:
		return store.BusySendWaitLaunchEnded
	case f.State == store.StatePending:
		return store.BusySendWaitAgentStarting
	case r.startupPrompt == nil:
		// With no startup seam the route delivers nothing at all, whatever
		// the Launch's kind or Turn Start counter.
		return store.BusySendWaitReadinessUnknown
	case firstTurn && r.startupPrompt(f.AgentArgs):
		// The startup prompt goes first in the Launch's order; its own
		// UserPromptSubmit is the only evidence it was taken.
		return store.BusySendWaitAgentStarting
	}
	return ""
}

// Measure is the complete prompt as the agent receives it, with the selected
// wrapping and escaping: the stored Wait Turn measure for an ordinary/force
// wake, stored Steer Turn for a steer, or the captured hook executable's
// compiled startup/resume wrapping for that invocation.
func (r *claudeRoute) Measure(body []byte) int64 { return r.limits.Measure(body) }

// Authorize looks once more just before the issue commit, which records this
// hook as the Launch's helper in the same transaction: a hook whose own
// identity cannot be read issues nothing, because nothing could later prove
// it gone (M1 G4); neither does one whose output stream cannot take a write
// deadline, because its write could outlive the Job (SR-3.2), nor one whose
// facts cannot be read or whose current destination, or p's, is no longer
// the pinned one, nor, for a steer, one whose prompt has no envelope
// (claudeSteerEnvelope), which it serializes here, before any commit. Each
// keeps custody with readiness_unknown.
func (r *claudeRoute) Authorize(ctx context.Context, p busysend.Prepared) (busysend.Authority, error) {
	if !r.boundedOutput() {
		logf(r.logger, "hook: busy-send %s (instance=%s): the output stream takes no write deadline; nothing issued", r.event(), r.instanceID)
		return busysend.Authority{Wait: store.BusySendWaitReadinessUnknown}, nil
	}
	f, ok := r.facts(ctx)
	switch {
	case !ok || r.issuer == nil || f.Destination != r.dest || p.Destination != r.dest:
		return busysend.Authority{Wait: store.BusySendWaitReadinessUnknown}, nil
	}
	if wait := r.wait(f); wait != "" {
		return busysend.Authority{Wait: wait}, nil
	}
	// The store partition and this route use the same immutable Launch facts.
	// Check the whole output before the issue commit, including a frozen
	// force prompt prepared by another compatible runtime. Never resize it.
	measured := r.Measure(p.Body)
	if measured < int64(len(p.Body)) || measured > r.limits.PromptBytes || measured != p.RenderedBytes {
		logf(r.logger, "hook: busy-send %s (instance=%s): prompt disagrees with Launch measure; nothing issued", r.event(), r.instanceID)
		return busysend.Authority{Wait: store.BusySendWaitReadinessUnknown}, nil
	}
	if r.steer {
		env, err := claudeSteerEnvelope(p.Body)
		if err != nil {
			logf(r.logger, "hook: busy-send steer (instance=%s): prompt %d: %v; nothing issued", r.instanceID, p.PromptIndex, err)
			return busysend.Authority{Wait: store.BusySendWaitReadinessUnknown}, nil
		}
		r.envelope, r.envelopeHandover, r.envelopeIndex = env, p.HandoverID, p.PromptIndex
	}
	return busysend.Authority{Issuer: r.issuer}, nil
}

// Issue writes p's whole output to the route's stream, the one irreversible
// call, under the coordinator's Job deadline as the stream's write deadline
// (writeBounded), so the write ends by then and no writer outlives it. A
// wake's output is its body, on the hook's error stream, which Claude takes on
// the hook's exit 2; a steer's is the envelope Authorize serialized for p, on
// stdout, which Claude takes on the hook's exit 0. It is complete only when
// every byte was written (the handed_over_not_proven boundary, SR-3.5).
// Only a steer supplies emission_complete order evidence (O4 P-c). Wake
// output supplies no order by itself: the store combines written output with
// its uniquely bound sighting, in either order (O4 P-b). Some bytes is partial
// and none uncertain, both unproven and never retried. More is false: one wake
// or steer carries one prompt, and nothing is written after it.
func (r *claudeRoute) Issue(ctx context.Context, p busysend.Prepared) busysend.Disposition {
	out := p.Body
	if r.steer {
		if r.envelope == nil || r.envelopeHandover != p.HandoverID || r.envelopeIndex != p.PromptIndex {
			logf(r.logger, "hook: busy-send steer output (instance=%s): prompt %d was not serialized; nothing written", r.instanceID, p.PromptIndex)
			return busysend.Disposition{Output: store.BusySendOutputUncertain}
		}
		out = r.envelope
	}
	n, err := writeBounded(ctx, r.out, out)
	switch {
	case err == nil && n == len(out):
		d := busysend.Disposition{Output: store.BusySendOutputComplete, UnprovenBoundary: true}
		if r.steer {
			d.Order = store.BusySendOrderEmissionComplete
		}
		return d
	case n > 0:
		return busysend.Disposition{Output: store.BusySendOutputPartial}
	}
	if err != nil {
		logf(r.logger, "hook: busy-send %s output (instance=%s): %v", r.event(), r.instanceID, err)
	}
	return busysend.Disposition{Output: store.BusySendOutputUncertain}
}

// claudeSteerEnvelope is a steer prompt's whole PostToolBatch output: one
// JSON object ended by a newline, whose hookSpecificOutput names the event and
// carries body, unchanged with its separators, as additionalContext, and
// nothing else: no decision, permission decision, continue or stop control,
// wrapper, caller identity or other input. JSON's escaping is only its wire
// form; decoding gives body back byte for byte, so the agent receives the
// prompt the Steer Turn measure counted. A body that is not valid UTF-8,
// which JSON would change, has none.
func claudeSteerEnvelope(body []byte) ([]byte, error) {
	if !utf8.Valid(body) {
		return nil, errors.New("the prompt is not valid UTF-8")
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": EventNamePostToolBatch, "additionalContext": string(body)}}); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// deadlineWriter is a stream whose writes a deadline can cut short, such as an
// *os.File on a descriptor the runtime polls (cmd/agent-director's hook
// stderr for FileChanged and stdout for PostToolBatch).
type deadlineWriter interface {
	io.Writer
	SetWriteDeadline(time.Time) error
}

// boundedOutput reports whether the route's output stream takes a write
// deadline, checked before any issue commit so a stream that cannot is never
// written to.
func (r *claudeRoute) boundedOutput() bool {
	dw, ok := r.out.(deadlineWriter)
	return ok && dw.SetWriteDeadline(time.Time{}) == nil
}

// writeBounded writes b to w with ctx's deadline as w's write deadline
// (SR-3.2), in the calling goroutine: a write that runs out returns with the
// bytes it wrote, and none is left running. A stream that takes no deadline,
// or a ctx with none, is not written to at all.
func writeBounded(ctx context.Context, w io.Writer, b []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	deadline, bounded := ctx.Deadline()
	dw, ok := w.(deadlineWriter)
	if !ok || !bounded {
		return 0, errors.New("the output stream or the Job phase has no deadline")
	}
	if err := dw.SetWriteDeadline(deadline); err != nil {
		return 0, err
	}
	return dw.Write(b)
}

// busySendSighter is the store's take-evidence write (store.Store
// RecordBusySendSighting). A store without it records no sighting.
type busySendSighter interface {
	RecordBusySendSighting(context.Context, store.BusySendSighting) (store.BusySendSightingResult, error)
}

// claudeTurnGate marks an owned main-agent Claude UserPromptSubmit (no
// agent_id, with the session id of its transcript path) as a Turn Start, which
// its gated write counts (store.HookGate.ClaudeTurnStart; b.7si t1.7si.nc
// SR-1.4). A subagent's, a Codex or Cursor hook, or one with no session id is
// not one.
// Main turn ends also carry their optional prompt identity for the store's
// predecessor comparison; they never count a start.
func claudeTurnGate(gate *store.HookGate, res ClassifyResult) {
	gate.ClaudeTurnStart = res.Agent == store.AgentClaude && res.EventName == "UserPromptSubmit" && res.AgentID == "" &&
		res.SessionID != "" && !res.UnknownEvent
	if gate.ClaudeTurnStart {
		gate.ClaudePromptID = res.PromptID
	}
	if res.Agent == store.AgentClaude && res.TurnEnded() {
		gate.ClaudePromptID = res.PromptID
	}
}

// recordClaudeSighting is an owned main-agent Claude UserPromptSubmit's take
// evidence (SR-3.3, SR-3.5), after its own gated write applied (a held write
// counts): a prompt in the exact measured wake envelope, with unrecoverable
// escapes rejected, is offered unchanged to the store. The store compares
// each awaiting prompt's raw and measured escaped body and binds exactly one
// candidate, with the hook's gate, Launch, session and connection generation,
// or none. Exact text never takes precedence over another candidate's escaped
// match.
// A callback whose payload session disagrees with its transcript's offers
// nothing (claudeCallbackSession; the store compares the session with the
// current one). It changes no hook outcome: it is fail-open, logs a failure
// and writes nothing to stdout.
func recordClaudeSighting(ctx context.Context, st HookStore, instanceID string, gate store.HookGate, res ClassifyResult, logger *log.Logger) {
	if !gate.ClaudeTurnStart || !claudeCallbackSession(res, res.SessionID) {
		return
	}
	f, ok := claudeRouteFacts(ctx, st, instanceID, gate, res, logger)
	if !ok {
		return
	}
	limits, offered := f.Capabilities.Mode(store.BusySendWaitTurn)
	if !offered || limits.MeasureKind != store.BusySendMeasureLiteralEscapes {
		return
	}
	// b.ar9: the captured hook image is the measured startup/resume wrapping
	// snapshot. Different wrappers must not offer competing decoded bodies;
	// duplicate matches yielding the same body are one unambiguous sighting.
	var body []byte
	matched := false
	for _, source := range []store.BusySendClaimSource{"", store.BusySendClaimClaudeStartup, store.BusySendClaimClaudeResume} {
		mode, offered := store.ClaudeRewakeMode(limits, source)
		if !offered {
			continue
		}
		b, ok := unwrapClaudeWake(res.Prompt, mode.Wrapping)
		if !ok {
			continue
		}
		if matched && !bytes.Equal(body, b) {
			return
		}
		body, matched = b, true
	}
	if !matched {
		return
	}
	s, ok := st.(busySendSighter)
	if !ok {
		return
	}
	if _, err := s.RecordBusySendSighting(ctx, store.BusySendSighting{InstanceID: instanceID, Gate: gate,
		SessionID: res.SessionID, Body: body}); err != nil {
		logf(logger, "hook: busy-send sighting (instance=%s): %v", instanceID, err)
	}
}
