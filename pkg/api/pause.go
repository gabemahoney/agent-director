package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// PauseTmux is the narrow tmux surface Pause needs (SRD Appendix F.3): the
// lookup, the pane listing, the line-clearing key and the keys sent to one
// pane by its pane id. TmuxClient, *tmux.Client and tmuxfix.Recorder satisfy
// it. Every method takes the row's socket (SR-3.3) and reports a failure as
// *TmuxCallError.
type PauseTmux interface {
	TmuxLookup
	// ListPanes lists every pane of the server at socket.
	ListPanes(socket string) ([]TmuxPane, error)
	// SendKeyPane sends one key to the pane paneID on socket (key send), by
	// its tmux key name, except CSIuEnter, which is typed literally. Pause
	// sends a Claude row's C-c composer clear and CSI-u /exit submit this way.
	SendKeyPane(socket, paneID, key string) error
	// SendKeyPaneRepeat sends the key count times in one call (send-keys -N
	// count; a count of 1 or less is SendKeyPane's call), by its tmux key name
	// and never typed literally: a Codex row's line clear (codexLineClearPresses
	// presses of C-u).
	SendKeyPaneRepeat(socket, paneID, key string, count int) error
	// SendKeysPane types text literally into the pane paneID on socket and
	// then, only if that succeeded and pressEnter is set, sends Enter; the
	// failed call is named on the *TmuxCallError (text send or Enter send).
	SendKeysPane(socket, paneID, text string, pressEnter bool) error
}

// PauseStore is the narrow store surface Pause needs (Appendix F.3): the
// row read, the state-only read the wait polls, the relay guard's read of
// every permission request of the row and its hook_gone_at write on a request
// it finds fallen back (send-keys' own, b.146 rules 7 and 8; b.zdz), the
// adoption write of SR-3.6 (a lost create reply's server and pane identity,
// applied only if the row still has the snapshot Pause examined), the guarded
// move of a Codex row whose agent is gone and which holds an end report to
// ended (EndedMover; SR-6.5, SR-7.3) and this store's id, which every label
// the lookup accepts ends with (SR-3.4). Pause also uses its input session to
// record manual interference under captured admission; it never writes a
// Claude row's state. *store.Store satisfies it; tests use the shared killStore fixture, a wrapper over a real
// store that can fail the state read, the requests read or the adoption
// write.
type PauseStore interface {
	// GetSpawn reads the row; an unknown id is ErrSpawnNotFound. A Codex row's
	// wait reads it again in each poll that does not find ended (the row's
	// launch, state, end report and snapshot the Codex end is judged on).
	GetSpawn(instanceID string) (Spawn, error)
	// GetSpawnState reads only the row's state, for the wait.
	GetSpawnState(instanceID string) (string, error)
	// EndedMover: MarkEndedIfSameLife makes pause's Codex end, the guarded
	// move of a live Codex row holding an end report to ended once its agent
	// process is proven gone, with the request close and the records of
	// find-missing's (the shared writer, markEndedSameLife).
	EndedMover
	// PermissionRequestsForSpawn reads every permission request of the row.
	PermissionRequestsForSpawn(instanceID string) ([]PermissionRow, error)
	// RecordHookGone records hook_gone_at on the requests with requestIDs
	// that have none yet and returns each one's stored value.
	RecordHookGone(at time.Time, maxWait time.Duration, requestIDs ...int64) (map[int64]time.Time, error)
	// AdoptIdentityIfUnchanged records a found launch identity when the
	// row is still as examined (SR-3.6).
	AdoptIdentityIfUnchanged(instanceID string, examined RowSnapshot, id LaunchIdentity) (CondResult, error)
	// StoreID returns this store's store_meta.store_id.
	StoreID() string
}

// pauseExitStore is the optional report-free terminal writer after pause
// delivered /exit and verified same-launch process exit. It also corrects
// recovery's process-based missing mark for that launch. Without it, only
// report-gated completion of a live row remains available before the timeout.
type pauseExitStore interface {
	MarkPauseEndedIfSameLifeFrom(instanceID string, examined RowSnapshot, exit store.ProcessExit) (string, CondResult, bool, error)
}

// PauseEnv is what Pause judges the relay with besides its store and tmux
// surface (b.zdz): the relay view and intent hold a plain send-keys gets
// (SendKeysEnv), so pause's relay guard is evaluated exactly as send-keys'
// is. The Client builds it from its own readers, clock and configuration.
type PauseEnv struct {
	// Input overrides input-writer ownership; nil uses the store-backed native adapter.
	Input InputDeliveryBackend
	// Relay judges the Spawn's relay hooks: its start-time reader (which also
	// judges the lookup's server and an adopted pane, SR-3.3, SR-3.6), its own
	// pid namespace, its clock and the relay window.
	Relay RelayView
	// IntentHold is how long a pane answer's intent whose sender cannot be
	// checked counts as in progress (paneIntentHold), given to the relay
	// guard as send-keys gives it.
	IntentHold time.Duration
}

// The production types satisfy Pause's interfaces.
var (
	_ PauseStore     = (*store.Store)(nil)
	_ pauseExitStore = (*store.Store)(nil)
	_ PauseTmux      = TmuxClient(nil)
)

// PauseParams is the typed parameter shape for the pause verb.
type PauseParams struct {
	// InstanceID identifies the Spawn to pause gracefully.
	InstanceID string `json:"instance_id"`
	// OnlyIfWaiting pauses only an agent proven waiting with no turn pending
	// (SR-6.5). It applies only to a Covered Agent. With true, the coverage
	// the row's current Launch recorded decides first, in any state:
	// not_covered is ErrSpawnNotPausable, cause agent_not_covered (SR-9.2),
	// nothing ended. On a covered live row one store transaction checks the
	// row's raw lifecycle state and its delivery records: not waiting is cause
	// not_waiting, with NotPausableDetails.ObservedState, and a turn pending
	// (issued input with no evidence the agent took it, a prompt whose output
	// is not complete, or a pending force) is cause turn_pending, each changing
	// nothing and retryable; otherwise the call claims the Launch, which
	// fences every later hand-over, wake, steer and force to it, and the
	// keyless pause proceeds as with false. false is today's pause. Either
	// way a claim standing on the Launch decides first, as Pause says.
	OnlyIfWaiting bool `json:"only_if_waiting"`
}

// PauseResult is the typed return shape — empty today. Reserved so
// future fields (e.g. exit_method, elapsed_ms) can be added without
// breaking the wire shape.
type PauseResult struct{}

// pausePollInterval is the cadence of the polling loop. Held as a
// package var so tests can shorten it. Production keeps the SRD-§9
// "small interval, bounded total wait" guidance — 200ms is small
// enough that a 30s timeout still has ~150 polls, big enough that
// SQLite isn't whipped pointlessly during normal shutdown.
var pausePollInterval = 200 * time.Millisecond

// pauseSleep is the sleep callable used inside the polling loop.
// Held as a package var so tests can swap in a fast or instant variant
// without spinning real wall-clock time. Production uses time.Sleep.
var pauseSleep = time.Sleep

// Pause politely shuts down a live Spawn. Covered rows and busy uncovered
// Codex rows use an identity-checked SIGTERM. Waiting uncovered rows clear the
// composer of the agent's own pane of the row's current launch (one C-c on a
// Claude row to cancel the whole draft; codexLineClearPresses C-u in one call
// on Codex and Cursor rows, clearing up to 64 lines on Codex), by pane id,
// then type `/exit` and Enter and wait up to timeoutSeconds for
// the row to reach `ended` (SRD SR-7.2, SR-7.3, SR-3.6, SR-3.7, SR-13.2; b.9o4).
// timeoutSeconds is capped at 9223372036 seconds for every path, with no
// default applied. Nonpositive values exhaust the budget immediately; signal
// paths may refuse with ErrSpawnNotPausable before signalling. The post-key
// wait checks state before reporting ErrPauseTimeout.
// Behavior:
//
//   - Unknown id: ErrSpawnNotFound from the store.
//   - OnlyIfWaiting true, in any state: the coverage the row's current
//     Launch recorded (Spawn.BusySend) decides. not_covered is
//     ErrSpawnNotPausable with err_details NotPausableDetails, cause
//     agent_not_covered (SR-9.2), and nothing is ended or sent; covered is
//     the conditional keyless pause below. The rules after it apply only with
//     OnlyIfWaiting false, the default.
//   - Pane-only row in any state: ErrAgentCapabilityUnsupported, before any
//     state change or tmux call. The remaining rules apply to other agents.
//   - A row whose current Launch is recorded covered (Spawn.BusySend): keyless
//     pause (pauseRun.keyless, SR-6.4, SR-6.5) instead of every rule below.
//     First the Launch's pause claim decides, for either OnlyIfWaiting value
//     (the full table is docs/caller-contract.md#standing-pause-claims). A
//     claim standing on it answers, signalling nothing: pause_in_progress
//     while the claiming pause is within its deadline; pause_uncertain past
//     it with a signal intent and no outcome; else its recorded
//     exit_uncertain (signal_sent true) or failure (its cause, or
//     pause_uncertain with none, signal_sent omitted). A claim abandoned past
//     its deadline with no intent and no outcome is released, and the pause
//     goes on as if none stood. Once the agent's exit is known (the claim
//     ended on exit evidence, or stands with paused recorded) or, with
//     OnlyIfWaiting, the Launch's End is recorded with no claim, a finished
//     row is the no-op success, and a live one is paused as below with no
//     claim and no signal. The claim and its fence stay until Launch End on
//     exit evidence (kill establishes it) or a new Launch's publication, and
//     a new Launch is judged on its own facts. With no claim standing, a
//     finished row is a no-op success; a live one with OnlyIfWaiting is
//     claimed or refused (not_waiting with ObservedState, or turn_pending,
//     changing nothing); then an identity-checked SIGTERM to its recorded
//     agent process, which a plain pause sends only under the store's write
//     lock while no claim stands, and its exit and its Launch's exclusion
//     verified within timeoutSeconds, else ErrSpawnNotPausable with
//     NotPausableDetails. With no signal sent, an agent still running at the
//     deadline is owned_process_running, and one that can no longer be judged
//     agent_process_unverifiable. Verified shutdown records ended with
//     session_id retained. Nothing is typed and Held Messages stay Held.
//   - Uncovered Codex in working, ask_user or check_permission: an identity-
//     checked SIGTERM to its recorded agent process, before the end-report
//     check and relay guard, with no keys, input session, claims or tmux call.
//     Its verified exit records ended with session_id kept, without needing a
//     SessionEnd report. A same-launch process-based missing mark after the
//     signal is corrected to ended; a row already ended/missing is a no-op.
//     Every phase shares timeoutSeconds from the first read. Refusals use
//     ErrSpawnNotPausable and NotPausableDetails (cause, signal_sent):
//     agent_process_unverifiable, signal_unsupported, signal_uncertain,
//     exit_uncertain, launch_changed or budget_exhausted; never ErrPauseTimeout.
//   - A remaining Codex row in a live state (pending included) whose agent process is
//     already gone and which holds an end report (the SessionEnd of its
//     agent) is moved to ended before any of the rules below, with no tmux
//     call, no relay guard, no unusable-name check and nothing sent: the same
//     guarded move, request close and records as find-missing's
//     (markEndedSameLife, reason proc_absent), and pause returns success. The
//     process is judged as find-missing judges it (the row's recorded agent
//     process by its start time; no tmux). A move that does not apply, because
//     the row changed, leaves the row as it reads then: the rules below run on
//     a fresh read of it. An agent process that is alive, cannot be judged or
//     is not recorded, a gone one with no end report, and every Claude row
//     (which makes no process read) go on to the rules below as before.
//   - State ended or missing: no-op success, with no tmux call; the desired
//     post-condition is already met.
//   - State pending, or working, ask_user or check_permission on other
//     uncovered agents: ErrSpawnNotPausable, with no tmux call. `/exit` is
//     never typed in these states, where the slash would be read as input text.
//   - State waiting: the relay guard (below); then a recorded name that is
//     unusable (SR-3.2) is ErrInternal, with no tmux call and no wait;
//     otherwise the row's socket (SR-3.3; a resolution refusal is
//     ErrTmuxNotAvailable) and one lookup by the row's current label, then as
//     below.
//
// Relay guard (b.zdz): waiting pause is held as a plain send-keys without
// expect_pane_sha256 on a row with relay_mode on. Send-keys' own relay guard (relayGuard
// with no request token and no pane hash; b.146 rule 7 and step 2c) reads
// the row's permission requests by the check-before-read rule and refuses,
// with no tmux call and no wait, in send-keys' order, with its descriptions
// and its err_details:
//
//  1. A relay hook of the row may still answer its request:
//     ErrSendKeysWhileRelayed, naming that request. On a request whose
//     verdict is recorded it advises "retry later" where send-keys says
//     "retry send-keys later"; its other descriptions are send-keys' own.
//  2. An open request has fallen back with no pane answer recorded:
//     ErrRelayFallenBack (RelayFallenBackDetails), naming the oldest. It
//     first records hook_gone_at on every such request with none (waiting
//     the store's busy timeout, fail-open), so its err_details carry it.
//     Rules 1 and 2 skip Cursor requests proven gone at their turn's end.
//  3. A request of the row is not proven gone by the agent's hooks:
//     ErrDialogMaybeOpen (DialogMaybeOpenDetails), naming the oldest. A
//     Cursor request of an earlier launch of the row does not hold
//     (store.PermissionRow.HoldsDialog).
//
// A failed read of the requests is the store's error, nothing sent. A
// relay-off row, a row with no permission request and a row whose every
// request is proven gone, or of an earlier Cursor launch, are not held.
// Pause takes no pane hash, so it has no way past the hold, which lasts
// until the agent's own hooks prove each request gone, whatever is done at
// the pane: a background subagent's request, allowed or denied, for one, is
// not proven by the main agent's Stop, so it holds pause until that
// subagent's SubagentStop on a Claude row (b.wbs), or else until the agent
// ends. A caller that has read the pane and answered any dialog on it types
// `/exit` itself, with a send-keys whose expect_pane_sha256 is the pane it
// judged (which the hold lets through), or kills the Spawn.
//
// The lookup's outcomes on a waiting row:
//
//   - Ours: one pane listing, then the composer clear, `/exit` and Enter to
//     the agent's pane (the entry with the row's recorded pane id and pid,
//     wherever it now is), then the wait. Claude gets one C-c to cancel the
//     whole draft, including wrapped and multi-line input or an unsubmitted
//     `/exit` from a failed pause, so the agent gets `/exit` alone. The key is
//     selected from row.Agent without reading screen text. On a Codex row
//     the clear is codexLineClearPresses C-u presses in one call (a Codex
//     composer needs 2N-1 presses to empty an N-line draft, and extra presses
//     on an empty one are harmless), never C-c, which quits an empty Codex.
//     Pause reads no screen text, so it cannot count draft lines: a draft
//     longer than 64 lines is not cleared whole, the rest and `/exit` are
//     submitted to the agent as a prompt, Codex does not exit and pause times
//     out. For a row that records no server
//     identity or no pane (a lost create reply), what the lookup and the pane
//     whose @ad_pane names the row's launch token show is used for this call
//     and written once, guarded on the row as read; the write's outcome never
//     changes the result (SR-3.6). No agent's pane: ErrTmuxSessionConflict
//     ("the agent's pane was not found"), nothing sent.
//   - Leftover: ErrTmuxSessionConflict ("not this launch's session"),
//     nothing sent.
//   - Gone (another agent-director store's sessions included):
//     ErrTmuxSendKeys ("the row's session is not there"), `/exit` not sent.
//   - Can't tell, tmux unavailable, and a pane listing that fails other than
//     by showing no server: the single-row verbs' shared mapping
//     (ErrTmuxNotAvailable, ErrTmuxSessionConflict "conflicting labels",
//     ErrTmuxUnresponsive), nothing sent. A listing that shows no server is
//     Gone.
//   - A failed clear, text or Enter call: a timeout is ErrTmuxUnresponsive
//     saying the keys may have been delivered, with no further call; any
//     other failure makes one follow-up lookup, whose Gone or Leftover gives
//     ErrTmuxSendKeys and whose other outcomes give ErrTmuxUnresponsive, or
//     ErrTmuxNotAvailable for a different server or tmux unavailable
//     (SR-7.3). Once the text call went through, every description says the
//     text may be typed but not submitted, never that nothing was sent. A
//     failed clear types nothing and ends the call before `/exit`: it is
//     described as a failed text call is, naming the key send. Every
//     ErrTmuxUnresponsive ends "retry later": a retried pause clears the line
//     before typing, so it submits a clean `/exit` whatever its own failed
//     attempt left typed.
//
// Every tmux call uses the row's socket and every action targets a pane id.
// With an input session, admission rechecks repeat the lookup and pane listing
// before clear, text and Enter. Each tmux call retains its configured limit;
// these checks do not establish a single lookup/listing ceiling for Pause.
// On any error the wait does not start.
//
// The wait, once the clear, `/exit` and Enter went through: the row's state is
// polled at pausePollInterval until it is `ended` (nil) or timeoutSeconds
// elapse on the real clock (ErrPauseTimeout with PauseTimeoutDetails requiring
// session inspection before further input); ctx.Done() during the wait
// returns ctx.Err() so the caller's cancel-on-signal handler can cut a long
// wait short. A nonpositive timeout reaches ErrPauseTimeout at the first
// post-key state check that does not find `ended`. On a Codex row a
// SessionEnd only records an end report and leaves
// the state, so each poll that does not find `ended` also reads the row again
// and checks
// its process exit (MC-4): the move applies only to the launch
// pause sent its keys to (the row's launch identity read before the keys),
// with a gone agent process and either a live state or recovery's missing
// mark from that launch's process exit. After delivered exit keys, the
// deliberate-end writer permits completion without an end report and checks
// the missing mark's evidence. An applied move returns success. Otherwise
// (the agent is alive or cannot
// be judged, complete exit evidence is unavailable without an end report,
// the row changed or its launch is another) the wait goes on. A store error
// from the move is returned as pause's error. A nil start-time reader makes no move.
// Client.Pause passes pause.timeout_seconds through
// config.Pause.EffectiveTimeoutSeconds. Uncovered Claude pause never writes
// the row's state; covered keyless pause records its verified end itself.
// Pause can write adoption, the relay guard's hook_gone_at and the input
// session's manual-interference record; a Codex row can also move to ended.
//
// Pause is one-shot: it returns when the row reaches `ended`, when the
// timeout expires, or when ctx is cancelled. There is no incremental
// progress callback; callers wanting that poll `status` themselves.
//
// Trail (SR-3.16, SR-14): Pause writes at most one ad.provenance.disagree
// record per distinct reason per call (verb pause, source ad_send_keys),
// fail-open under the caller context and the finite per-record reporting bound,
// none in the normal case and none on a path that makes no
// lookup (a relay guard refusal included); Client.Pause writes the same
// records through the same path. Emission is attempted once the tmux phase
// has decided, before the wait; accepted records remain with the trail worker
// even if the bounded wait for durability ends first. The wait's outcome
// neither adds nor removes a provenance record. Each record's action is
// what the call typed, as for send-keys: keys_sent (`/exit` and Enter both
// went through), text_sent (the `/exit` call timed out, or it went through
// and the Enter call failed or timed out) or nothing_sent (a failed clear
// included: it types no text). Codex and keyless end handling also emit ad.find_missing.tick
// with source ad_recovery (proc_absent and permission_orphan_closeout),
// ad.row_mutation.committed for denied requests, and any retained
// ad.spawn.displayed_state_transition, all after the terminal commit.
//
// env carries the relay judge (its start-time reader judges the lookup's
// server, SR-3.3, and an adopted pane, SR-3.6, too) and the intent hold.
func Pause(ctx context.Context, s PauseStore, t PauseTmux, env PauseEnv, timeoutSeconds int, params PauseParams) (PauseResult, error) {
	r := &pauseRun{s: s, ctx: ctx, caller: callerIdentity(), procs: env.Relay.Procs, now: newRelayJudge(env.Relay).now,
		timeoutSeconds: timeoutSeconds}
	delivered, err := r.exit(t, env, params)
	if errors.Is(err, ErrAgentCapabilityUnsupported) {
		return PauseResult{}, err
	}
	// The tmux phase has decided: attempt its ad.provenance.disagree emissions
	// before the wait, retaining accepted records with the trail worker when
	// the bounded durability wait ends first. Source ad_send_keys: pause
	// writes the adoption like send-keys (SR-3.6) and runs the lookup, so
	// SR-3.16's logging rule applies; SR-3.16's verdict table and SR-7.2 give
	// pause send-keys' cells (SR-7 covers both verbs), and SR-14's closed
	// source list has no pause source, so pause writes the keys-sending
	// source with verb pause and no call event of its own. Exported Pause is
	// the path Client.Pause shares, so each reason is emitted once per call.
	r.emitDisagree(recoveryTrail(ctx), "pause", params.InstanceID, r.caller)
	if err != nil || !delivered {
		return PauseResult{}, err
	}
	var gone func() (bool, error)
	if r.codex {
		gone = r.endIfGoneInWait(params.InstanceID)
	}
	return PauseResult{}, waitEnded(ctx, s, timeoutSeconds, params.InstanceID, gone)
}

// codexLineClearPresses is how many C-u presses a Codex row's line clear
// sends, in one key-send call (RN-19, SR-7.3). A Codex composer's C-u clears
// one line, and a second press removes the newline before it, so an N-line
// draft needs 2N-1 presses: 127 clears a draft of up to 64 lines, and extra
// presses on an empty composer are harmless. Pause never reads screen text
// (SR-6.7), so it cannot count lines: a longer draft keeps its remainder, the
// `/exit` that follows is submitted as a prompt and the wait times out. Never
// C-c: it clears a whole draft but quits Codex when the composer is empty.
const codexLineClearPresses = 127

// launchKey identifies a row's launch for the wait's end check: the launch
// token and the life number: every launch replaces the token, and a switch
// advances the life (SR-7.3's "same launch"). It leaves out the server and pane identity: the adoption write
// (SR-3.6), by pause's own tmux phase or a find-missing during the wait, fills
// those in on the SAME launch, so keying on them would read the row as another
// launch and the wait would never move it. A row moved onto a new launch while
// pause waited reads as another launch.
type launchKey struct {
	token string
	life  int64
}

// launchOf returns row's launchKey.
func launchOf(row Spawn) launchKey { return launchKey{token: row.Identity.Token, life: row.LifeNumber} }

// pauseRun is one Pause call's tmux phase: the keys verbs' shared phase
// (keysRun), with the pane verbs' Leftover refusal, whose found facts (the
// socket, the first lookup's Result, a failed listing's Result, whether the
// adoption write applied, the session concerned, the send and the follow-up
// lookup) the call keeps for its trail.
type pauseRun struct {
	ctx context.Context
	keysRun
	s PauseStore
	// caller is the invoking process's identity, collected once per call
	// (callerIdentity) for the call's ad.provenance.disagree records.
	caller caller
	// procs is the start-time reader the Codex end check judges the agent
	// process with (the relay view's); nil makes no move.
	procs ProcChecker
	// now is the relay view's clock, the time of the exited process record
	// the Codex end's move commits with it (provenExit).
	now func() time.Time
	// codex identifies a Codex keys path; launch is captured before delivery.
	// Pause starts its end-checking wait only after the keys succeeded.
	codex  bool
	launch launchKey
	// timeoutSeconds is the pause budget, as Pause was given it: keyless
	// pause's whole budget for its signal, exit and exclusion checks.
	timeoutSeconds int
}

// endIfGone checks a Codex row's recorded agent process for exit. A live row
// needs an end report or this pause's delivered exit keys. After delivered
// keys, a row recovery marked missing from that launch's process exit is also
// eligible. The start-time reader must judge the recorded agent process gone
// (selected from the row's SessionStart and pane identities; no tmux).
// The shared outcome writer (markEndedSameLife, reason proc_absent) makes the
// move to ended, guarded on the snapshot row holds.
// exitDelivered is true only in the wait, after delivery succeeded and the
// fresh row's launch matched r.launch. Without an end report or when correcting
// missing, it uses pause's optional deliberate-end writer, which checks the
// missing mark's same-launch process evidence. Recovery still needs its report.
// attempted is false when no write was attempted (not Codex, an ineligible
// state, neither a report nor delivered keys, no reader or required writer,
// or an agent alive, unknown or not recorded); otherwise res is the guarded
// write's result. A store error is err. The move records the gone process's
// exited record in its own statement (provenExit), replacing any alive record.
func (r *pauseRun) endIfGone(row Spawn, exitDelivered bool) (res CondResult, attempted bool, err error) {
	if row.Agent != store.AgentCodex || (row.EndReportedAtMillis <= 0 && !exitDelivered) ||
		(!store.IsLiveState(row.State) && !(exitDelivered && row.State == store.StateMissing)) || r.procs == nil {
		return 0, false, nil
	}
	identity := agentProcess(row, row.Identity).Identity
	if tmux.JudgeProcess(r.procs, identity) != tmux.ProcGone {
		return 0, false, nil
	}
	s := r.s
	if concrete, ok := s.(*store.Store); ok {
		s = concrete.WithRecoveryTickSource("ad_recovery").WithTerminalReportingContext(r.ctx)
	}
	var end EndedMover = s
	if row.EndReportedAtMillis <= 0 || row.State == store.StateMissing {
		st, ok := s.(pauseExitStore)
		if !ok {
			return 0, false, nil
		}
		end = pauseExitEnd{EndedMover: s, pauseExitStore: st}
	}
	w := markEndedSameLife(recoveryTickTrail(recoveryTrail(r.ctx), "ad_recovery"), end, row.InstanceID, row.Snapshot, provenExit(identity, clockNow(r.now)), reasonProcAbsent, nil, nil)
	return w.Res, true, w.Err
}

// pauseExitEnd reuses the shared outcome writer with pause's report-free
// terminal transaction, only after delivered keys and a same-launch exit.
type pauseExitEnd struct {
	EndedMover
	pauseExitStore
}

// MarkEndedIfSameLifeFrom delegates to the pause-specific same-life terminal
// write.
func (s pauseExitEnd) MarkEndedIfSameLifeFrom(id string, examined RowSnapshot, exit store.ProcessExit) (string, CondResult, bool, error) {
	return s.MarkPauseEndedIfSameLifeFrom(id, examined, exit)
}

// endIfGoneInWait returns the wait's check for a Codex row (waitEnded): it
// reads the row again, leaves a row on another launch than the one pause sent
// its keys to (r.launch) alone, and otherwise makes endIfGone's judgement and
// move. It reports true only when the move applied.
func (r *pauseRun) endIfGoneInWait(instanceID string) func() (bool, error) {
	return func() (bool, error) {
		row, err := r.s.GetSpawn(instanceID)
		if err != nil {
			return false, err
		}
		if launchOf(row) != r.launch {
			return false, nil
		}
		res, attempted, err := r.endIfGone(row, true)
		return err == nil && attempted && res == CondApplied, err
	}
}

// exit is pause's row read, state rules, relay guard and tmux phase, which
// clears the agent's input line before typing (keysRun.clear). It reports
// whether the clear, `/exit` and Enter went through, so the wait is due. With
// OnlyIfWaiting, an uncovered row is refused by onlyIfWaitingGate whatever its
// agent or state, and a covered one is paused keylessly under its claim
// (keyless, conditional). Without it, pane-only rows are refused in every
// state, and for other agents a finished row, and a Codex row the end check
// moved to ended, are (false, nil). Every refusal before the lookup makes no
// tmux call.
func (r *pauseRun) exit(t PauseTmux, env PauseEnv, params PauseParams) (sent bool, resultErr error) {
	if r.ctx != nil {
		if err := r.ctx.Err(); err != nil {
			return false, err
		}
	}
	// The call's one budget starts before its first read (readRow): covered
	// keyless and busy Codex signal pause carry the rest of it. A keys pause
	// ignores it: the budget bounds only the first read's wait for the connection, and
	// a wait it cuts short falls back to GetSpawn; its wait after its keys
	// keeps its own full timeout.
	b, cancel := r.newKeylessBudget()
	defer cancel()
	row, err := r.readRow(b, params.InstanceID)
	if err != nil {
		return false, err
	}
	// only_if_waiting is decided from the current Launch's recorded coverage
	// before every rule below: the Codex end check, the pane-only refusal, a
	// finished row's no-op and the exit keys (SR-9.2). A covered row is
	// paused keylessly only under its pause claim (SR-6.5).
	if params.OnlyIfWaiting {
		if err := onlyIfWaitingGate(row); err != nil {
			return false, err
		}
		return false, r.keyless(b, row, true)
	}
	if spawn.IsPaneOnly(row.Agent) {
		return false, spawn.PaneOnlyCapabilityError(row.Agent, "pause")
	}
	// A row whose current Launch is recorded covered is paused keylessly
	// (SR-6.4), before the end check, the state rules, the relay guard and
	// any tmux call: nothing is typed and no input session is opened.
	if row.BusySend == store.BusySendCovered {
		return false, r.keyless(b, row, false)
	}

	if row.Agent == store.AgentCodex && row.BusySend == store.BusySendNotCovered {
		switch row.State {
		case store.StateWorking, store.StateCheckPermission, store.StateAskUser:
			return false, r.signalPause(b, row)
		}
	}

	// The Codex end check comes first (SR-7.3, MC-4): before the state rules,
	// the relay guard, the name check and any tmux call. A move that did not
	// apply leaves the row as it now reads, which the rules below judge.
	switch res, attempted, err := r.endIfGone(row, false); {
	case err != nil:
		return false, err
	case attempted && res == CondApplied:
		return false, nil
	case attempted:
		if row, err = r.s.GetSpawn(params.InstanceID); err != nil {
			return false, err
		}
	}

	switch row.State {
	case store.StateEnded, store.StateMissing:
		return false, nil
	case store.StateWaiting:
		// on to the relay guard
	default:
		return false, fmt.Errorf("%w: spawn %s state=%s",
			ErrSpawnNotPausable, params.InstanceID, row.State)
	}

	// The composer clear, `/exit` and Enter are held as a plain send-keys
	// without a pane hash (b.zdz): send-keys' relay guard, with no
	// request token and no expect_pane_sha256, whose refusal on a recorded
	// verdict advises retryLater, as the refused call is pause.
	guard, err := relayGuard(r.s, newRelayJudge(env.Relay), env.IntentHold, row, SendKeysParams{}, retryLater)
	if err != nil {
		return false, err
	}
	if guard.refusal != nil {
		return false, guard.refusal
	}

	if err := unusableNameError(row.TmuxSessionName); err != nil {
		return false, fmt.Errorf("instance %s: %w", row.InstanceID, err)
	}

	socket, err := rowSocket(row.Identity.Socket)
	if err != nil {
		return false, fmt.Errorf("instance %s: %w", row.InstanceID, err)
	}
	var session InputDeliverySession
	if row.Identity.Token != "" {
		session, err = openInputDelivery(r.ctx, env.Input, r.s, row, r.s.StoreID(), true)
		if err != nil {
			return false, inputOpenError("pause", row, err)
		}
		if session != nil {
			defer func() {
				if err := session.Close(); err != nil {
					resultErr = inputCleanupError("pause", row, r.found, SendKeysResult{}, resultErr, err)
				}
			}()
		}
	}
	r.keysRun = newKeysRun("pause", t, env.Relay.Procs, row, r.s.StoreID(), socket, r.s)
	r.clear = t
	if row.Agent == store.AgentClaude {
		r.clearKey = "C-c"
	}
	if row.Agent == store.AgentCursor {
		r.clearPresses = codexLineClearPresses
	}
	if row.Agent == store.AgentCodex {
		// Experimental (b.erq P36): Codex documents `/exit` and Enter, but no
		// key or command that clears a composer draft. The C-u clear before
		// `/exit` relies on undocumented composer behavior: the native lane pins
		// C-u to kill_line_start, and other launches use their effective keymap
		// (C-u is Codex's default). The User approved keeping it, marked
		// experimental, on 2026-12-18, because losing it breaks pause quietly.
		// If C-u fails to clear the draft, the remaining text and /exit can be
		// submitted together as a prompt, causing ErrPauseTimeout instead of exit.
		r.clearPresses = codexLineClearPresses
		r.codex, r.launch = true, launchOf(row)
	}
	paneID, launch, err := r.targetPane()
	if err != nil {
		return false, err
	}
	if session != nil {
		if err = r.admitInput(r.ctx, session, r.s, func(current Spawn) error {
			if current.State != store.StateWaiting {
				return fmt.Errorf("%w: %s is %s", ErrSpawnNotPausable, current.InstanceID, current.State)
			}
			guard, err := relayGuard(r.s, newRelayJudge(env.Relay), env.IntentHold, current, SendKeysParams{}, retryLater)
			if err != nil {
				return err
			}
			return guard.refusal
		}); err != nil {
			return false, err
		}
		r.beforeWrite = func() error {
			if r.ctx != nil {
				if err := r.ctx.Err(); err != nil {
					return err
				}
			}
			return r.checkInputTarget(session, checkInput)
		}
		owned := r.row
		owned.Identity = r.adoption.Identity
		if err = recordManualDelivery(session, deliveryIdentity(owned, r.s.StoreID()), nil); err != nil {
			return false, err
		}
	}
	if err := r.typeText(paneID, launch, "/exit", true); err != nil {
		return false, err
	}
	return true, nil
}

// onlyIfWaitingGate is pause's only_if_waiting decision from the coverage the
// row's current Launch recorded: nil for covered, whose pause claims;
// not_covered is ErrSpawnNotPausable with cause agent_not_covered; any other
// value is busySendGate's invalid coverage error. A refusal ends nothing.
func onlyIfWaitingGate(row Spawn) error {
	switch row.BusySend {
	case store.BusySendCovered:
		return nil
	case store.BusySendNotCovered:
		return &DetailedError{
			Err: fmt.Errorf("%w: pause %s: only_if_waiting needs a Covered Agent and busy send does not cover this agent; nothing was ended",
				ErrSpawnNotPausable, row.InstanceID),
			Details: NotPausableDetails{Cause: reasonAgentNotCovered},
		}
	}
	return busySendGate("pause "+row.InstanceID, "only_if_waiting", row.BusySend)
}

// waitEnded is pause's wait after a delivered `/exit` (SR-7.2, SR-17): it
// polls the row's state at pausePollInterval, sleeping through pauseSleep,
// until the row is `ended` (nil), the real-clock deadline timeoutSeconds
// away passes (ErrPauseTimeout) or ctx is done (ctx.Err()). gone, set for a
// Codex row only, is the end check: each poll that does not read `ended` calls
// it, and true (the move applied) ends the wait as success; false keeps
// waiting; an error is returned. nil (a Claude row) makes no check and no
// write.
func waitEnded(ctx context.Context, s PauseStore, timeoutSeconds int, instanceID string, gone func() (bool, error)) error {
	timeout := config.BoundedSeconds(int64(timeoutSeconds), config.MaxPauseTimeoutSeconds)
	deadline := time.Now().Add(timeout)

	for {
		// Check ctx first so a caller who cancelled right after
		// sending /exit exits promptly without one extra sleep.
		if err := ctx.Err(); err != nil {
			return err
		}

		state, err := s.GetSpawnState(instanceID)
		if err != nil {
			return err
		}
		if state == store.StateEnded {
			return nil
		}
		if gone != nil {
			moved, err := gone()
			if err != nil {
				return err
			}
			if moved {
				return nil
			}
		}

		if !time.Now().Before(deadline) {
			return &DetailedError{
				Err: fmt.Errorf("%w: spawn %s did not reach ended within %s after exit keys were sent; exit is unconfirmed and may be waiting for input; inspect with get and read-pane, and pass this outcome to a caller that can inspect the session and decide before sending more keys; do not retry pause automatically",
					ErrPauseTimeout, instanceID, timeout),
				Details: PauseTimeoutDetails{
					InspectionRequired: true,
					ExitKeysSent:       true,
					ExitConfirmed:      false,
					RowState:           state,
				},
			}
		}

		// Sleep at the polling cadence, but never past the deadline —
		// the loop should evaluate the final state check at the
		// deadline boundary, not deadline + pollInterval.
		sleep := pausePollInterval
		if remaining := time.Until(deadline); remaining < sleep {
			sleep = remaining
		}
		pauseSleep(sleep)
	}
}

// Pause politely shuts down a Spawn. Busy uncovered Codex uses an identity-
// checked SIGTERM and verifies exit within the timeout, recording ended with
// session_id kept without a SessionEnd report. It bypasses the relay guard,
// input sessions and tmux. Refusals are ErrSpawnNotPausable with
// NotPausableDetails (cause, signal_sent), as for covered keyless pause.
// Waiting uncovered pause clears the composer (one C-c on Claude to cancel
// the whole draft, codexLineClearPresses C-u on Codex and Cursor), then sends
// `/exit` and Enter to the agent's own pane of the row's current launch, by
// pane id, and polls until the row reaches ended or the configured timeout
// (pause.timeout_seconds in config.toml; a missing key or 0 gives the default,
// 30 s) elapses. With OnlyIfWaiting true, the coverage the row's current
// Launch recorded (Spawn.BusySend) decides first, in any state: not_covered is
// ErrSpawnNotPausable, cause agent_not_covered, nothing ended. Only with
// OnlyIfWaiting false, the default, do pane-only rows return
// ErrAgentCapabilityUnsupported in every state and do other agents' terminal
// states (ended/missing) give no-op success. A Covered Agent (its current
// Launch recorded covered) is paused keylessly in any live state: an
// identity-checked SIGTERM to its recorded agent process, never keys, with
// its exit and its Launch's exclusion verified within the timeout, else
// ErrSpawnNotPausable with NotPausableDetails' cause and signal_sent; its
// Held Messages stay Held for a resume. With OnlyIfWaiting it first claims
// the Launch in one store transaction, refusing an agent whose raw state is
// not waiting (cause not_waiting, with ObservedState) or that has a turn
// pending (turn_pending), with nothing changed; the claim fences every later
// hand-over, wake, steer and force to the Launch. A claim standing on the
// Launch answers a Pause of it, with either OnlyIfWaiting value, with nothing
// signalled: pause_in_progress, pause_uncertain, or the earlier pause's
// recorded exit_uncertain (signal_sent true) or failure (its cause, or
// pause_uncertain, signal_sent omitted). A claim abandoned before its signal
// intent is released and the Pause goes on as if none stood. Once the
// agent's exit is known (the claim ended on that evidence, or stands with
// paused recorded) or, with OnlyIfWaiting, the Launch ended with no claim, a
// finished row is the no-op success and a live one is paused with no claim
// and no signal, finishing its exit and exclusion checks and its row end; a
// plain Pause of a Launch ended with no claim signals as usual. A claim and
// its fence stay until the Launch ends on evidence of its agent's exit (Kill
// establishes it), or a new Launch is published, which Pause judges on its
// own. The full table is docs/caller-contract.md#standing-pause-claims. A
// plain Pause signals only while no claim stands. Pause is one-shot — no
// incremental progress callback; ctx cancellation short-circuits the poll.
//
// Waiting uncovered Pause is held as a plain send-keys without ExpectPaneSHA256
// on a relayed Spawn: it is refused with no composer clear, typing or wait
// whenever such a send-keys would be
// (ErrSendKeysWhileRelayed, ErrRelayFallenBack or ErrDialogMaybeOpen, in that
// order and with the same err_details). It takes no pane hash, so it has no
// way past the hold (ErrDialogMaybeOpen), which lasts until the agent's own
// hooks prove each request gone, whatever is done at the pane: the main
// agent's Stop does not prove a subagent's request, allowed or denied, so it
// holds Pause until that subagent's SubagentStop on a Claude row (b.wbs), or
// else until the agent ends. Having read the pane and answered any dialog on
// it, type `/exit` with SendKeys and ExpectPaneSHA256 of the pane judged (the
// hold lets it through), or Kill. A Spawn with no permission request, or
// whose every request is proven gone or is a Cursor request of an earlier
// launch of the row (store.PermissionRow.HoldsDialog), pauses as before.
//
// A waiting row whose recorded tmux session name cannot be used (it is empty,
// contains a control character, or contains a character tmux stores
// differently) gets ErrInternal (an error matching no catalogued sentinel)
// with no tmux call and no wait; removing the row is a human's decision (see
// "Operator actions" in agent-director's docs/operator-actions.md).
//
// CLI: agent-director pause
//
// Failure to acquire the input writer or open its delivery journal returns
// ErrInternal before this call attempts input. If admission changes after
// typing /exit but before Enter, ErrSubmissionUnconfirmed reports outcome
// partial_input_unconfirmed, phase text_attempted, bytes_attempted 5,
// keys_sent true and enter_may_have_been_sent false. The pane may hold an
// unsubmitted /exit. Inspect get/read-pane before more input; never blindly
// replay text or Enter. An admitted retry clears the composer before /exit.
// Cleanup failure also returns ErrSubmissionUnconfirmed with attempted-input
// facts unless it preserves an existing primary error. Follow "Manual input
// ownership" in docs/caller-contract.md.
//
// Errors:
//   - [ErrInvalidFlags]: instance_id is empty; no row is read or input sent.
//   - [ErrSpawnNotFound]: no row exists for the instance id.
//   - [ErrAgentCapabilityUnsupported]: the row's agent is pane-only and
//     cannot be paused; nothing is changed or sent.
//   - [ErrSpawnNotPausable]: with OnlyIfWaiting false, the row's state is
//     not waiting and has no signal-pause path, or its signal shutdown
//     cannot be verified (NotPausableDetails); with OnlyIfWaiting true, the
//     row's current Launch is recorded not_covered, in any state, with err_details
//     ([NotPausableDetails]) cause agent_not_covered, and nothing ended. A
//     Covered Agent's err_details carry its cause: keyless pause's, the
//     refusals not_waiting (with observed_state) and turn_pending, a standing
//     claim's pause_in_progress and pause_uncertain, and a recorded outcome's
//     replay (above).
//   - [ErrSubmissionUnconfirmed]: an admission or cleanup failure reports
//     attempted-input facts without proving submission. Inspect those details
//     and the session before more input; never blindly replay text or Enter.
//   - [ErrSendKeysWhileRelayed]: relay_mode is on and a relay hook of the
//     Spawn may still answer its request (its process runs, or cannot be
//     checked and its request is open before its confirm_by), except a
//     Cursor request proven gone at its turn's end; nothing was
//     sent. The message names that request, and advises answering it with
//     decide, or, when its verdict is recorded, retrying later.
//   - [ErrRelayFallenBack]: a request of the Spawn has fallen back with no
//     pane answer recorded through agent-director (pane_answer none or
//     intent), except a Cursor request proven gone at its turn's end;
//     nothing was sent. Its err_details
//     ([RelayFallenBackDetails]) name the request and the Spawn's other open
//     requests. Answer it with a pane answer (SendKeys with its
//     RequestToken), or close it with RecordPaneAnswer; Pause then stays
//     held (ErrDialogMaybeOpen) until the agent proves it gone.
//   - [ErrDialogMaybeOpen]: a request of the Spawn is not proven gone (on a
//     Cursor row, the gateway's validated proof that its tool ran; the end of
//     the asking agent's turn: the main agent's for a request with no
//     agent_id, and on a Claude row the subagent's SubagentStop for one with
//     an agent_id; or, on a non-Cursor Spawn, the agent's end), whatever
//     agent-director's records say of it; nothing was sent. Its err_details
//     ([DialogMaybeOpenDetails]) name the request, how agent-director's
//     records say it closed, since when, and the Spawn's other such
//     requests. A Cursor request of an earlier launch of the row does not
//     hold (store.PermissionRow.HoldsDialog). The way past it is above:
//     SendKeys `/exit` with the judged pane's ExpectPaneSHA256, or Kill.
//   - [ErrPauseTimeout]: the exit keys were sent but the Spawn did not reach
//     ended within the timeout. Its err_details ([PauseTimeoutDetails]) require
//     session inspection and a caller's decision before more input; they do
//     not prove a prompt is open. Pass the outcome to a caller that can inspect
//     get and read-pane, then decide whether to send guarded keys or Kill.
//     Never retry Pause automatically on this outcome.
//   - [ErrTmuxSendKeys]: the row's tmux session is not there; `/exit` was
//     not sent or, when the Enter call failed after it, may be typed but not
//     submitted.
//   - [ErrTmuxSessionConflict]: the agent's pane was not found, a session an
//     earlier launch left behind is there, or tmux holds conflicting labels;
//     nothing was sent.
//   - [ErrTmuxUnresponsive]: tmux did not answer, or gave a reply that could
//     not be recognised; when the clear, `/exit` or Enter call timed out, the
//     keys may have been delivered, and when the Enter call failed after
//     `/exit`, `/exit` may be typed but not submitted. Retry later: a retried
//     pause clears the one-line `/exit` its failed attempt left before typing
//     `/exit`.
//   - [ErrTmuxNotAvailable]: the tmux binary could not be run, the socket is
//     not accessible to this user, or this is not the tmux server the agent
//     was launched on.
//
// Nondeterminism: the relay guard depends on the clock and on whether each
// relay hook runs.
func (c *Client) Pause(ctx context.Context, params PauseParams) (PauseResult, error) {
	if err := c.checkClosed(); err != nil {
		return PauseResult{}, err
	}
	if params.InstanceID == "" {
		return PauseResult{}, fmt.Errorf("%w: pause: instance_id is required", ErrInvalidFlags)
	}
	// The effective pause wait (b.8q2): the configured value when positive,
	// otherwise the default; Load has refused a negative value and one too
	// large for a time.Duration. The exported Pause takes the timeout as
	// given, 0 included. The relay view and intent hold are send-keys' own
	// (sendKeysEnv), so pause's relay guard is judged as send-keys' is.
	env := PauseEnv{Relay: c.relayView(), IntentHold: paneIntentHold(c.cfg.Tmux)}
	return Pause(ctx, c.st.WithContext(ctx), c.tmuxClient, env, c.cfg.Pause.EffectiveTimeoutSeconds(), params)
}
