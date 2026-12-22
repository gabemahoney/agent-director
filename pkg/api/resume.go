package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/cursortranscript"
	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/launchenv"
	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/internal/trail"
)

// resumeRestoredEvent is the trail event of each restore attempt after a
// failed resume launch (SR-8.5, SR-14; finishedLaunch.restore).
const resumeRestoredEvent = "ad.resume.restored"

// ResumeStore is the narrow store surface Resume needs (Appendix F.4). The
// parent id is written only by the move to pending: resume makes no other
// parent-id write.
type ResumeStore interface {
	// GetSpawn returns the row, with its snapshot, raw ended_at text and
	// launch identity exactly as stored; ErrSpawnNotFound when no row has
	// the id. Resume reads the Target at entry, a distinct Source after
	// the Target checks, and the Target again only when its
	// pre-launch check refuses a Leftover, to compare snapshots
	// (resumeLostRace).
	GetSpawn(instanceID string) (Spawn, error)
	// ListSessionHistory returns the instance's archived sessions of one
	// life only — life is the LifeNumber of the row Resume read — newest
	// first. Session history belongs to a life: each entry is a session that
	// ran while that life's id was current. The read does not apply the
	// current-session rule; Resume does, keeping the visible history (that
	// life's entries minus the entry for the row's current session id).
	// Resume uses visible history only to distinguish ErrJsonlNeverWritten
	// from ErrJsonlMissing. Same-agent reuse retains it; a switch starts a
	// new life, and an applied failed-reuse restore puts the prior life back.
	ListSessionHistory(instanceID string, life int64) ([]SessionHistoryEntry, error)
	// MoveToPending applies only if the row is ended or missing and its
	// snapshot equals examined (SR-8.3). In one statement it sets state
	// pending; clears pid, proc_starttime, ended_at and both liveness
	// columns; writes launch_started_at (milliseconds), the new launch token,
	// the launch's socket, the parent id ("" = NULL) and the launch owner
	// (the zero LaunchOwner = NULL; b.kdf); sets the server and pane
	// identity NULL; and advances row_version. It returns CondApplied with
	// the version it produced, CondChanged when the row no longer meets the
	// condition, CondAbsent when no row has the id (both writing nothing), or
	// a store error (a parent id naming no row included).
	MoveToPending(instanceID string, examined RowSnapshot, launchStartedAtMillis int64, token, socket, parentID string, owner LaunchOwner) (res CondResult, movedVersion int64, err error)
	// Resume From requires the additional resumeFromMover contract.
	// RestoreAfterFailedResume applies only if the row is pending with
	// row_version equal to movedVersion (SR-8.5). It writes prior back, the
	// launch identity and any displaced session pair included, sets
	// launch_started_at NULL and advances row_version. The parent id the
	// move wrote stays. It returns
	// CondApplied, CondChanged or CondAbsent (the last two writing nothing),
	// or a store error.
	RestoreAfterFailedResume(instanceID string, movedVersion int64, prior ResumePrior) (CondResult, error)
}

// resumeIdentityWriter is the optional identity write resume makes after a
// labelled create (SR-3.6): the conditional write on the move's version and
// token. It is not part of ResumeStore (Appendix F.4); resume finds it by a
// type assertion on the store it is given, the optional-read pattern Status
// uses (SR-16.1). *store.Store satisfies it; an injected ResumeStore without
// it makes no identity write, and a ResumeStore wrapper must forward
// RecordLaunchIdentity for the identity write to happen.
type resumeIdentityWriter interface {
	RecordLaunchIdentity(instanceID string, launchVersion int64, token string, id LaunchIdentity) (CondResult, error)
}

// Compile-time assertion that *store.Store provides the optional identity
// write, so the production wiring records the launch identity.
var _ resumeIdentityWriter = (*store.Store)(nil)

// The optional preflight saves launch preparation; the real store's pending
// move always checks again under its write lock, including through wrappers.
type resumeSessionHolderReader interface {
	FindLiveSessionHolder(instanceID, sessionID string) (*store.LiveSessionHolder, error)
}

var _ resumeSessionHolderReader = (*store.Store)(nil)

// SessionHistoryEntry is re-exported from internal/store so external consumers
// can name the type in the ResumeStore interface without importing
// internal/store directly (b.v2c).
type SessionHistoryEntry = store.SessionHistoryEntry

// ResumeTmux is the narrow tmux surface Resume needs (Appendix F.3): the
// lookup of its pre-launch check (SR-8.2) and of its re-lookup after
// "duplicate session" (SR-8.5), the session-creating call with its
// chained labels, the one label by id and the kill by id of a session that
// could not be labelled (SR-3.5), exactly as TmuxClient declares them. It has
// no pane listing, because resume writes no adoption (SR-3.6), and no
// name-based method. Every method takes a socket and reports a failure as
// *TmuxCallError; an error of any other type counts as TmuxFailUnrecognized
// for that call. TmuxClient, *tmux.Client and tmuxfix.Recorder satisfy it.
type ResumeTmux interface {
	TmuxLookup
	// NewSession creates the session name on socket with its chained labels,
	// the session label "ad1 <token> <session id> <instance id> <store id>"
	// and the pane label "<token> <pane id>", and returns the create reply.
	NewSession(socket, name, cwd string, envs map[string]string, command []string, token, instanceID, storeID string) (TmuxCreateReply, error)
	// SetLabel labels, in one call, the session sessionID on socket by its id
	// with "ad1 <token> <session id> <instance id> <store id>" and its pane
	// paneID by its id with "<token> <pane id>".
	SetLabel(socket, sessionID, paneID, token, instanceID, storeID string) error
	// KillSessionID kills the session sessionID on socket: a new session that
	// could not be labelled.
	KillSessionID(socket, sessionID string) error
}

// The production tmux client satisfies ResumeTmux.
var _ ResumeTmux = TmuxClient(nil)

// ResumeParams is the typed parameter shape for the resume verb.
type ResumeParams struct {
	// InstanceID identifies the finished (ended or missing) row to resume.
	InstanceID string `json:"instance_id"`
	// ResumeFrom names another row in this store whose current session to
	// resume. Empty or equal to InstanceID resumes the Target's own session.
	ResumeFrom string `json:"resume_from,omitempty"`
	// Allow adds permissions.allow entries to this Claude launch only, in
	// caller order. Omitted or empty adds none; entries are never persisted.
	// Codex and Cursor refuse non-empty lists with ErrPermissionsUnsupported
	// after the resumable-state and any applicable Target session-ID check.
	Allow []string `json:"allow,omitempty"`
	// Delivery selects busy_send or typed for this Claude launch only.
	// Nil reads the recorded Template; Claude refuses if neither states it.
	// Non-Claude rows refuse a supplied setting.
	Delivery *string `json:"delivery,omitempty"`

	// SendMode (wait_turn or steer_turn), ConfirmedDelivery and
	// ConfirmFromTranscripts override the conversation's Agent Defaults and
	// SR-4.5's experimental setting for the resumed Launch; nil keeps them.
	// Any supplied value, false and wait_turn included, sets one. They become
	// the conversation's values when the resumed Launch is published, never
	// before, and a failed or uncertain launch leaves the published values.
	// They apply only to a Covered Agent: when busy send would not cover the
	// resumed Launch, a resume to typed included, a resume that sets one is
	// refused with ErrCantSend, reason agent_not_covered, before anything is
	// written (SR-9.2). A resume that switches to busy_send resolves them over
	// its Template's and the out-of-the-box values (b.7ff SR-5.3).
	// ConfirmFromTranscripts relies on agent internals with no published
	// contract and may change without notice. Changes to this setting or
	// its reports are not breaking changes.
	SendMode *string `json:"send_mode,omitempty"`
	// ConfirmedDelivery overrides the resumed Launch's confirmation default.
	// Nil preserves the conversation's value only without a delivery switch.
	ConfirmedDelivery *bool `json:"confirmed_delivery,omitempty"`
	// ConfirmFromTranscripts overrides the resumed Launch's experimental setting.
	// Nil preserves the conversation's value only without a delivery switch.
	ConfirmFromTranscripts *bool `json:"confirm_from_transcripts,omitempty"`
}

// busySendResumeMover is resume's move to pending that also stages its Agent
// Default overrides on the candidate Launch (store.MoveToPendingWithDefaults),
// so the Launch's publication, whoever makes it, applies them. It is not part
// of ResumeStore; resume finds it by a type assertion, as it finds
// resumeIdentityWriter, and a store without it can take no override.
type busySendResumeMover interface {
	MoveToPendingWithDefaults(instanceID string, examined RowSnapshot, launchStartedAtMillis int64, token, socket, parentID string, owner LaunchOwner, defaults store.BusySendDefaultsChoice) (CondResult, int64, error)
}

var _ busySendResumeMover = (*store.Store)(nil)

// busySendExitResumeMover is resume's move to pending with the positive exit
// evidence a covered conversation's resume needs (SR-6.1, SR-6.2;
// store.MoveToPendingWithExit). Like busySendResumeMover it is found by a type
// assertion; a store without it gives the move no evidence, which a covered
// conversation's move refuses.
type busySendExitResumeMover interface {
	MoveToPendingWithExit(instanceID string, examined RowSnapshot, launchStartedAtMillis int64, token, socket, parentID string, owner LaunchOwner, defaults store.BusySendDefaultsChoice, exit *store.BusySendExitEvidence) (CondResult, int64, error)
}

var _ busySendExitResumeMover = (*store.Store)(nil)

// busySendLaunchResumeMover is resume's move to pending with the busy-send
// Launch it stages (store.MoveToPendingWithLaunch): the coverage a Claude
// resume's Delivery Setting decided, on the published record or, for a
// Switching Resume, on a fresh candidate record (b.7ff SR-4.2, SR-5.2). Like
// busySendExitResumeMover it is found by a type assertion; a Claude resume
// with a Delivery Setting refuses on a store without it (planResumeBusySend),
// so the setting is never dropped for the agent-derived coverage.
type busySendLaunchResumeMover interface {
	MoveToPendingWithLaunch(instanceID string, examined RowSnapshot, launchStartedAtMillis int64, token, socket, parentID string, owner LaunchOwner, launch store.BusySendResumeLaunch, exit *store.BusySendExitEvidence) (CondResult, int64, error)
}

var _ busySendLaunchResumeMover = (*store.Store)(nil)

// resumeFromMover adds the atomic Source check and session claim. A store
// without it must never fall back to an ordinary move for Resume From.
type resumeFromMover interface {
	MoveToPendingFrom(instanceID string, examined RowSnapshot, launchStartedAtMillis int64, token, socket, parentID string, owner LaunchOwner, launch store.BusySendResumeLaunch, exit *store.BusySendExitEvidence, source *store.ResumeSource) (CondResult, int64, error)
}

var _ resumeFromMover = (*store.Store)(nil)

// resumeStagesDefaults reports whether s's move to pending can stage a call's
// Agent Default overrides with the resumed Launch.
func resumeStagesDefaults(s ResumeStore) bool {
	switch s.(type) {
	case busySendLaunchResumeMover, busySendExitResumeMover, busySendResumeMover:
		return true
	}
	return false
}

// resumeDefaultsGate decides a resume that sets an Agent Default or
// confirm_from_transcripts from the coverage its new Launch would record
// (plan.coverage: from a Claude resume's Delivery Setting, b.7ff SR-4.1, else
// the published conversation's raised by the row's agent kind, SR-9.1) and
// from the Send Modes that agent is offered (SR-1.4). It judges only the
// call's values, never those saved on the published conversation, which a
// Switching Resume to typed drops (SR-5.3): a resume to typed that sets one,
// explicit false included, is refused agent_not_covered. It reads no store,
// so it writes nothing. Accepted, the overrides are staged with the candidate
// Launch and published with it; a store that cannot read the coverage or
// stage them refuses.
func resumeDefaultsGate(s ResumeStore, row Spawn, params ResumeParams, plan resumeBusySend) error {
	named := agentDefaultsNamed(params.SendMode, params.ConfirmedDelivery, params.ConfirmFromTranscripts)
	if named == "" {
		return nil
	}
	if plan.coverage == "" {
		return fmt.Errorf("resume %s: the store cannot read busy-send coverage, so %s cannot be decided; nothing was written or launched", row.InstanceID, named)
	}
	target := "resume " + row.InstanceID
	if plan.delivery == config.DeliveryTyped {
		return launchNotCoveredError(target+" with delivery typed", named, nil, nil, "", true)
	}
	if err := busySendDefaultsGate(target, row.Agent, plan.coverage, named, params.SendMode); err != nil {
		return err
	}
	if !resumeStagesDefaults(s) {
		return fmt.Errorf("%s: the store cannot stage %s with the resumed Launch; nothing was written or launched", target, named)
	}
	return nil
}

// ResumeResult is the typed return shape: the id and what the launch's
// pre-trust did (pre_trust). The id field is the same id the caller passed
// in; resume preserves the instance id (SRD §8.1).
// Replay filters parsed session selectors and Claude print mode, including
// orphaned cloud controls under the shared extraction rule, while preserving
// unrelated arguments and option-owned values without changing stored AgentArgs.
// Claude inputs missing a recognized required value get literal filtering only;
// parsed-role preservation applies when all required values are present.
// The saved prompt is never replayed, and changed Claude clusters are
// re-encoded only when needed to preserve the original parsed meaning.
type ResumeResult struct {
	// The full delegated result survives an older library's JSON encoding,
	// including fields this version does not yet know and explicit nulls.
	delegatedJSON string
	// InstanceID is the id of the resumed row — identical to the
	// value passed in ResumeParams.InstanceID.
	InstanceID string `json:"instance_id"`
	// PreTrust is what the launch's folder-trust pre-trust did, always one
	// of three values (SR-22.6):
	// Cursor grants no trust: failed by default, skipped with no_pre_trust.
	//   - "ok": the folder trust took effect (a claude agent: the entry was
	//     written to .claude.json; a codex agent: the launch carries the
	//     folder trust and the hook-trust bypass).
	//   - "skipped": pre-trust was off for this launch because the row
	//     records that the row's latest spawn turned it off
	//     (SpawnParams.NoPreTrust); nothing was attempted.
	//   - "failed": pre-trust was attempted and the entry was not written
	//     (a claude agent: the .claude.json file is missing, or could not be
	//     read, parsed or written, or the row's extra env sets
	//     CLAUDE_CONFIG_DIR to a path that is not absolute; a codex agent: the
	//     row's extra env sets CODEX_HOME to a path that is not absolute, and
	//     the launch carries neither the folder trust nor the hook-trust
	//     bypass); the agent may stop at its folder-trust prompt.
	//
	// A pre-trust failure never fails the resume.
	PreTrust string `json:"pre_trust"`
}

// MarshalJSON preserves a delegated result's JSON when present; otherwise it
// encodes the fields.
func (r ResumeResult) MarshalJSON() ([]byte, error) {
	if r.delegatedJSON != "" {
		return []byte(r.delegatedJSON), nil
	}
	type plain ResumeResult
	return json.Marshal(plain(r))
}

// resumeDeps is what resume's launch uses besides the row: the handler's
// store, tmux client, start-time reader, configuration, this store's id, clock
// and logger, and the caller identity collected at entry, carried from
// resumeImpl to resumeLaunch.
type resumeDeps struct {
	s       ResumeStore
	t       ResumeTmux
	pc      ProcChecker
	cfg     config.Config
	storeID string
	now     func() time.Time
	lg      *log.Logger
	who     caller
	parent  string
	// allow is transient launch input, never a stored Agent Default.
	allow []string
	// Resume From defers delegation of the whole call until the Target's
	// local checks pass. The covering runtime rechecks both rows itself.
	delegateFrom func() (ResumeResult, error)
	// busySend is the resume's busy-send decision (planResumeBusySend): the
	// coverage the composition gives the Launch's hooks, and what the move
	// stages with the candidate Launch.
	busySend  resumeBusySend
	source    *store.ResumeSource
	codexGoal func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult
}

// launchOnto returns resume's launch after its move applied (finishedLaunch,
// shared with reuse): row is the row exactly as read, never re-read (its
// ended_at, pid and session-id presence, launch token and server identity,
// and the prior values the restore writes back); disagreeWritten the
// ad.provenance.disagree reasons the pre-launch check already wrote, so the
// re-lookup after "duplicate session" writes no reason twice; movedVersion
// the version the move produced; owner the launch owner the move recorded.
// The identity write is the store's when it provides one
// (resumeIdentityWriter), and so is the release of the launch's hold when
// the move recorded an owner (ownerReleaser); the restore is
// RestoreAfterFailedResume with movedVersion and the row's prior values
// (resumePriorOf).
func (d resumeDeps) launchOnto(row Spawn, disagreeWritten []string, movedVersion int64, owner LaunchOwner) finishedLaunch {
	var identity spawn.IdentityWriter
	if w, ok := d.s.(resumeIdentityWriter); ok {
		identity = w
	}
	return finishedLaunch{
		v:        resumeLaunchVerb,
		t:        d.t,
		pc:       d.pc,
		cfg:      d.cfg,
		storeID:  d.storeID,
		now:      d.now,
		lg:       d.lg,
		who:      d.who,
		identity: identity,
		busySend: busySendWriter(d.s),
		release:  ownerReleaser(d.s, owner),
		restoreWrite: func() (CondResult, error) {
			return d.s.RestoreAfterFailedResume(row.InstanceID, movedVersion, resumePriorOf(row, d.source != nil))
		},
		row:             row,
		disagreeWritten: disagreeWritten,
		version:         movedVersion,
	}
}

// resumeImpl is the unexported verb handler called by (c *Client).Resume.
// It takes internal types directly and is not part of the public API surface;
// external consumers use the Client method instead. pc is the start-time
// reader the identity write uses, storeID this store's id, which every label
// the launch writes ends with (SR-3.5; never in a description or trail
// field, SR-15), now the clock the launch start and the pre-launch check's
// starting-session rule read, and lg the client logger (nil logs nothing).
// The caller identity of the trail records is collected once, here.
//
// Guards (SR-8.1 step 1, in order; local refusals write nothing and make no
// tmux call; a delegated call follows the recipient's guards):
//
//  1. GetSpawn → ErrSpawnNotFound when the id is unknown, after a send_mode
//     that is neither wait_turn nor steer_turn, or delivery neither
//     busy_send nor typed → ErrInvalidFlags. Immediately after reading the
//     row, delivery on a non-Claude row gives ErrDeliveryUnsupported;
//     leave delivery off the call. Empty legacy agents are Claude.
//  2. Read the busy-send conversation binding; a covered provider absent
//     from this runtime delegates an ordinary resume without Delivery.
//     Resume From delegates with all parameters after the Target's
//     pre-launch lookup and exit checks, subject to the runtime's probe.
//     Then a Claude row's Delivery Setting is resolved and compared with the
//     published record's coverage (planResumeBusySend, b.7ff SR-3.4, SR-5.1):
//     the call's, else that of the Template on record. Its load error other
//     than not found refuses, as a spawn naming the Template gets it; a
//     missing setting gives ErrDeliveryMissing. A store that cannot read the
//     published record or stage the setting also refuses.
//  3. A resume setting an Agent Default or confirm_from_transcripts is
//     decided (resumeDefaultsGate): busy send not covering the new Launch,
//     a resume to typed included → ErrCantSend, reason agent_not_covered
//     (SR-9.2).
//  4. A pane-only agent → ErrAgentCapabilityUnsupported, before state checks.
//  5. State must be `ended` or `missing` → otherwise
//     ErrSpawnNotResumable. The verb does NOT touch a live Spawn. A
//     `pending` row is a launch in progress whose agent has not reported in
//     (SR-8.4) and gets the launch-in-progress description: when the launch
//     began (or that no launch start is recorded), that resume applies only
//     to an ended or missing row, and what happens next; for a row with no
//     session id (typically a spawn's or reuse's launch), whose resume once
//     missing guard 6 refuses, that once a shared check marks it missing, if
//     get still shows no session id, the step is a spawn of the id with the
//     reuse opt-in and the row's agent.
//  6. For ordinary resume, `session_id` must be populated → otherwise
//     ErrNoSessionId. A Spawn killed before its first SessionStart
//     hook fired has no rotated session id to point --resume at, nor does
//     a spawn's or reuse's launch that never reported in and that
//     find-missing marked missing (guard 5's refusal of its pending row
//     named the recourse: a spawn of the id with the reuse opt-in and the
//     row's agent).
//  7. Codex or Cursor with any per-call allow entry → ErrPermissionsUnsupported.
//     Omitted or empty lists add no entries and preserve existing behavior.
//  8. The row's stored extra env must not have a key that sets HOME (any
//     value): the exact key HOME, or a key such as "HOME=/x" whose name
//     before the first '=' is HOME (spawn.ReservedHomeKey, the rule spawn
//     validation shares) → otherwise ErrReservedEnvKey (homeInExtraEnvError,
//     bug b.nas), naming the first such key in sorted order. Spawn
//     validation refuses such a key in extra_env, so only a row spawned
//     before that refusal can carry one; relaunching it would send the
//     agent's hook events to another agent-director store. No transcript is
//     looked up. Then the stored extra env must not have a key that is not a
//     valid env-var name: empty, or holding '=' or a NUL byte
//     (spawn.InvalidEnvKey, the rule spawn validation shares) → otherwise
//     ErrReservedEnvKey too (invalidEnvKeyError, bug b.vpb), naming the
//     first such key in sorted order and saying what is wrong with it. Only
//     a row spawned before spawn refused such keys can carry one;
//     relaunched, tmux would set a different variable than the one
//     pre-trust and the transcript lookup below read (a key
//     "CLAUDE_CONFIG_DIR=/x" sets CLAUDE_CONFIG_DIR). No transcript is
//     looked up.
//     A Cursor row's saved selection is then checked
//     (spawn.ValidateCursorEnv → ErrReservedEnvKey).
//  9. The saved cwd must be a directory this process can enter, for every
//     agent → otherwise ErrCwdNotFound (it does not exist, its stat fails,
//     or it cannot be entered: bug b.qwo) or ErrCwdNotADirectory, spawn's
//     names (savedCwdError, bug b.vit). tmux starts a session whose -c
//     directory cannot be entered somewhere else and reports success, so
//     without this check the agent would run in another directory. No
//     transcript is looked up.
//  10. For ordinary resume, another live row currently recording this
//     session gives ErrSessionInUse.
//     The early read avoids transcript/tmux work; the pending claim checks
//     again under the store's write lock. History never blocks a resume.
//  11. For ordinary resume, Cursor validates only its saved protected gateway transcript, with no
//     synthesized or older fallback. Codex with a nonempty recorded jsonl_path
//     delegates current-session lookup to codex resume <session id>, without
//     statting that path: Codex may have compressed the rollout. A session
//     Codex cannot find fails after launch, not as a transcript refusal here.
//     Claude: JSONL must exist → otherwise ErrJsonlMissing, unless the
//     never-written classification below applies. Pure os.Stat pre-flight;
//     no read. Candidate resolution follows a strict precedence (decision
//     of record, bug b.1ba):
//     a. The persisted jsonl_path is tried first, if non-empty. If its
//     os.Stat succeeds it wins outright — no fallback is computed.
//     b. If jsonl_path is NULL/empty OR its os.Stat fails for ANY
//     reason (not just ENOENT — a permission-broken persisted path
//     must not block an otherwise-resumable row), a fallback path is
//     recomputed from the row's ExtraEnv["CLAUDE_CONFIG_DIR"] (or
//     ~/.claude when that key is absent/empty) + slug(cwd) + session
//     id, and that is os.Stat'd. The CLAUDE_CONFIG_DIR value is used
//     ONLY when it is usable (spawn.ConfigDirUsable: non-empty AND
//     absolute), the one rule pre-trust's file resolution shares: an
//     empty string is treated as absent, and a non-absolute value
//     (relative, `~`-prefixed, or whitespace-only) is ALSO treated as
//     absent — in every such case the fallback resolves to ~/.claude,
//     since a relative dir would stat against the nondeterministic
//     process cwd. This heals legacy rows written before the
//     SessionStart hook persisted jsonl_path, and rows whose recorded
//     path has rotted. A successful fallback resume re-fires
//     SessionStart, which re-persists the correct path. This layout is
//     undocumented by Anthropic and experimental; see resumeTranscript
//     for the quiet-miss failure modes and the decision to keep it.
//     Only the current session is tried. Older sessions are listed by get,
//     but never statted, recomputed or selected. When its paths fail,
//     ErrJsonlNeverWritten means the recorded path is empty and the visible
//     history (current life's entries minus the current session) is empty;
//     ErrJsonlMissing covers every other case. Both messages report only
//     current-session attempts, with sources persisted and fallback.
//     A Codex row with no recorded path makes no stat attempt and builds no
//     Claude path. Visible history gives ErrJsonlMissing, explaining that the
//     current session has no recorded transcript path; otherwise it gets
//     ErrJsonlNeverWritten.
//
// Resume From defers session selection until the Target's lookup and exit
// checks pass. It checks the Source's current session instead (resumeSource).
// After these guards come resumeLaunch's steps (SR-8.1 steps 2 to 7):
// the unusable recorded-name refusal (SR-3.2), then the control-character id
// refusal, the launch socket, the one pre-launch
// lookup on it (SR-8.2), old-issuer exclusion, the token,
// composition and exec-size preflight, pre-trust, the move to pending, the launch and,
// after a failed launch, the restore (after "duplicate session", preceded by
// one re-lookup that classifies the name's holder against the row as
// examined, and followed by one ad.launch.name_held). A refused move can
// leave a pre-trust entry, but no row change or ad.resume.* event.
func resumeImpl(s ResumeStore, t ResumeTmux, pc ProcChecker, cfg config.Config, storeID string, now func() time.Time, lg *log.Logger, params ResumeParams, calls ...resumeCall) (_ ResumeResult, err error) {
	defer func() { err = withLaunchPreparationDetails(err) }()
	if lg == nil {
		lg = log.New(io.Discard, "", 0)
	}
	var call resumeCall
	if len(calls) != 0 {
		call = calls[0]
	} else {
		call = resumeCall{who: callerIdentity(), parent: spawn.ParentIDFromEnv()}
	}
	d := resumeDeps{s: s, t: t, pc: pc, cfg: cfg, storeID: storeID, now: now, lg: lg, who: call.who, parent: call.parent, allow: params.Allow, codexGoal: call.codexGoal}

	if params.ResumeFrom == params.InstanceID {
		params.ResumeFrom = ""
	}
	if err := checkSendMode("resume", params.SendMode); err != nil {
		return ResumeResult{}, err
	}
	if err := checkDelivery("resume", params.Delivery); err != nil {
		return ResumeResult{}, err
	}
	row, err := s.GetSpawn(params.InstanceID)
	if err != nil {
		return ResumeResult{}, err
	}
	if params.Delivery != nil && row.Agent != "" && row.Agent != config.AgentClaude {
		return ResumeResult{}, deliveryUnsupportedError("resume of agent "+row.Agent, true, "")
	}
	var published *store.BusySendConversationBinding
	if reader, ok := s.(busySendConversationBindingReader); ok {
		binding, err := reader.GetBusySendConversationBinding(params.InstanceID)
		if err != nil {
			return ResumeResult{}, err
		}
		if binding.Coverage == store.BusySendCovered && store.BusySendCoverageForAgent(binding.Provider) != store.BusySendCovered {
			delegate := func() (ResumeResult, error) {
				if call.delegate == nil {
					return ResumeResult{}, fmt.Errorf("resume: this runtime cannot serve the covered provider; nothing was written or launched")
				}
				return call.delegate(params, binding.Provider)
			}
			if params.ResumeFrom == "" {
				params.Delivery = nil
				return delegate()
			}
			d.delegateFrom = delegate
		}
		published = &binding
	}
	if d.busySend, err = planResumeBusySend(s, row, params, published); err != nil {
		return ResumeResult{}, err
	}
	if err := resumeDefaultsGate(s, row, params, d.busySend); err != nil {
		return ResumeResult{}, err
	}
	if spawn.IsPaneOnly(row.Agent) {
		return ResumeResult{}, spawn.PaneOnlyCapabilityError(row.Agent, "resume")
	}

	if row.State == store.StatePending {
		return ResumeResult{}, launchInProgressError(row)
	}
	if row.State != store.StateEnded && row.State != store.StateMissing {
		return ResumeResult{}, fmt.Errorf("%w: spawn %s state=%s",
			ErrSpawnNotResumable, params.InstanceID, row.State)
	}

	if params.ResumeFrom == "" && row.SessionID == "" {
		if row.Agent == config.AgentCursor {
			return ResumeResult{}, fmt.Errorf("%w: spawn %s has no session_id; %s", ErrNoSessionId, params.InstanceID, cursorFreshRecovery)
		}
		return ResumeResult{}, fmt.Errorf("%w: spawn %s has no session_id",
			ErrNoSessionId, params.InstanceID)
	}

	if row.Agent == config.AgentCodex {
		if err := spawn.RefuseCodexPermissions(params.Allow, nil, nil); err != nil {
			return ResumeResult{}, err
		}
	}
	if row.Agent == config.AgentCursor {
		if err := spawn.RefuseCursorPermissions(params.Allow, nil, nil); err != nil {
			return ResumeResult{}, err
		}
	}

	if key, ok := spawn.ReservedHomeKey(row.ExtraEnv); ok {
		return ResumeResult{}, homeInExtraEnvError(row.InstanceID, key, row.Agent)
	}
	if key, ok := spawn.InvalidEnvKey(row.ExtraEnv); ok {
		return ResumeResult{}, invalidEnvKeyError(row.InstanceID, key, row.Agent)
	}
	if row.Agent == store.AgentCursor {
		if err := spawn.ValidateCursorEnv(row.ExtraEnv); err != nil {
			return ResumeResult{}, fmt.Errorf("%w; nothing was written and nothing was launched; resume cannot change the saved environment; start a new instance with a supported explicit selection only if it matches the intended account and configuration; %s", err, cursorFreshRecovery)
		}
	}
	if err := savedCwdError(row); err != nil {
		return ResumeResult{}, err
	}
	if params.ResumeFrom == "" {
		if err := checkResumeHolder(s, row.InstanceID, row.SessionID, ""); err != nil {
			return ResumeResult{}, err
		}
		if row.Agent == store.AgentCursor {
			if err := cursortranscript.VerifyAppend(row.JSONLPath); err != nil {
				return ResumeResult{}, fmt.Errorf("%w: latest protected Cursor transcript unavailable; %s", ErrJsonlMissing, cursorFreshRecovery)
			}
		} else if _, err := resumeTranscript(s, row, ""); err != nil {
			return ResumeResult{}, err
		}
	}
	return resumeLaunch(d, row, params.ResumeFrom)
}

func checkResumeHolder(s ResumeStore, targetID, sessionID, from string) error {
	reader, ok := s.(resumeSessionHolderReader)
	if !ok {
		if from != "" {
			return errors.New("resume: the store cannot check the adopted session holder")
		}
		return nil
	}
	holder, err := reader.FindLiveSessionHolder(targetID, sessionID)
	if err != nil {
		return fmt.Errorf("resume: checking session holder failed; nothing was launched: %v", err)
	}
	if holder != nil {
		return sessionInUseError(sessionID, *holder, from)
	}
	return nil
}

// resumeTranscript returns the actual winning path. Resume From supplies
// the Source's resolved account folder. Ordinary resume keeps its lazy
// HOME lookup and its existing diagnostics.
//
// This layout is undocumented by Anthropic and experimental. If Claude changes
// it, the fallback can quietly miss: Resume From refuses Sources whose recorded
// path is unavailable with ErrJsonlMissing, or ErrJsonlNeverWritten when no path
// or visible history was recorded. Kept by horde_dev_pgm's 2026-12-20 decision
// under the User's "Stable provider interfaces" rule.
func resumeTranscript(s ResumeStore, row Spawn, accountFolder string) (string, error) {
	// Codex locates the current session by ID, even if it compressed away
	// the recorded rollout. Empty paths keep their classification below.
	codex := row.Agent == store.AgentCodex
	if codex && row.JSONLPath != "" {
		return row.JSONLPath, nil
	}

	// Resolve Claude's transcript path against a strict precedence (bug b.1ba):
	// the persisted jsonl_path wins if it stats successfully; otherwise a
	// CLAUDE_CONFIG_DIR-aware fallback is recomputed from the row's
	// ExtraEnv and stat'd. The fallback fires on ANY stat failure of the
	// persisted path (not just ENOENT) and on a NULL/empty jsonl_path.
	// See the guard-order comment above for the decision of record.
	var attempts []jsonlAttempt

	if persisted := row.JSONLPath; persisted != "" {
		if _, err := os.Stat(persisted); err == nil {
			// Persisted path exists — it wins outright.
			return persisted, nil
		} else {
			attempts = append(attempts, jsonlAttempt{
				source: "persisted", path: persisted, statErr: err,
			})
		}
	}

	// Fallback: recompute from the persisted CLAUDE_CONFIG_DIR (bug b.1ba)
	// — fall back to ~/.claude via spawn.JsonlPath when the value is not
	// usable.
	//
	// CLAUDE_CONFIG_DIR value semantics (decision of record, bugs b.1ba and
	// b.nje): the ExtraEnv value is used ONLY if spawn.ConfigDirUsable
	// holds (non-empty AND absolute), the one rule internal/spawn's
	// pre-trust file resolution (claudeJSONFor) also follows. Empty string
	// is treated as absent. A non-empty but non-ABSOLUTE value — relative,
	// `~`-prefixed, or whitespace-only — is ALSO treated as absent, because
	// a relative dir would stat against the process cwd, which is
	// nondeterministic across callers. In every absent case the fallback
	// resolves to ~/.claude via spawn.JsonlPath. Only what each does with
	// an unusable value differs: this read path falls back, while
	// pre-trust, which writes, refuses it and writes nothing.
	if !codex {
		var fallback string
		var ferr error
		if accountFolder != "" {
			fallback, ferr = spawn.JsonlPathIn(accountFolder, row.CWD, row.SessionID)
		} else if dir := row.ExtraEnv["CLAUDE_CONFIG_DIR"]; spawn.ConfigDirUsable(dir) {
			fallback, ferr = spawn.JsonlPathIn(dir, row.CWD, row.SessionID)
		} else {
			fallback, ferr = spawn.JsonlPath(row.CWD, row.SessionID)
		}
		if ferr != nil {
			return "", fmt.Errorf("resume: resolve jsonl: %w", ferr)
		}
		if _, err := os.Stat(fallback); err == nil {
			return fallback, nil
		} else {
			attempts = append(attempts, jsonlAttempt{
				source: "fallback", path: fallback, statErr: err,
			})
		}
	}

	// History is read only to preserve the never-written classification.
	// Older sessions are listed by get, but never tried or relaunched here.
	lifeHistory, herr := s.ListSessionHistory(row.InstanceID, row.LifeNumber)
	if herr != nil {
		if accountFolder != "" {
			return "", fmt.Errorf("resume: list source session history: %v", herr)
		}
		return "", fmt.Errorf("resume: list session history: %w", herr)
	}
	history := visibleHistory(row, lifeHistory)

	// AC2: distinguish "no transcript has EVER been written for this session"
	// from "candidates were tried and none matched". The never-written case is
	// narrow and specific: the persisted jsonl_path was NULL/empty (the
	// SessionStart hook found no file), AND the visible history — the current
	// life's entries minus the entry for the row's current session id — is
	// empty, so there is nothing to have lost. A Claude persisted-but-rotted
	// path, or a row reaching this check with visible history, is ErrJsonlMissing.
	if row.JSONLPath == "" && len(history) == 0 {
		return "", fmt.Errorf(
			"%w: spawn %s session %s has produced no transcript on disk (tried %s)",
			ErrJsonlNeverWritten, row.InstanceID, row.SessionID,
			formatJsonlAttempts(attempts))
	}

	return "", fmt.Errorf("%w: %s", ErrJsonlMissing, formatJsonlAttempts(attempts))
}

// homeInExtraEnvError is resume's refusal of a row whose stored extra env has
// key, a key that sets HOME (spawn.ReservedHomeKey: "HOME" itself or, say,
// "HOME=/x"; bug b.nas): spawn.ErrReservedEnvKey, wrapped, naming the
// instance, quoting the key as given (%q, so a key with '=' or a control
// character stays on one line) and saying it sets HOME and why
// (spawn.ReservedHomeReason), that nothing was written or launched, and the
// way on: the row cannot be resumed with its extra env, so the agent runs
// again only through a spawn of the id with the reuse opt-in, the row's agent
// (agent, the row's recorded one; SR-4.4) and an extra env without HOME, which
// starts a fresh conversation in the retained life; older sessions remain
// listed for inspection only. The alternative names that agent's folder variable.
func homeInExtraEnvError(id, key, agent string) error {
	if agent == config.AgentCursor {
		return fmt.Errorf("%w: resume of instance %s: the row's extra_env key %q sets %s, which is reserved: %s; nothing was written and nothing was launched; %s; omit HOME from the new launch's extra_env; %s", spawn.ErrReservedEnvKey, id, key, spawn.ReservedHomeEnvKey, spawn.ReservedHomeReason, cursorFreshRecovery, spawn.ReservedHomeAlternative(agent))
	}
	return fmt.Errorf("%w: resume of instance %s: the row's extra_env key %q sets %s, which is reserved: %s; nothing was written and nothing was launched; to run the agent again, spawn the id with %s and an extra_env without %s (same-agent reuse starts a fresh conversation in the retained life; older sessions remain listed for inspection only), and %s",
		spawn.ErrReservedEnvKey, id, key, spawn.ReservedHomeEnvKey, spawn.ReservedHomeReason, spawn.ReuseSpawn(agent), spawn.ReservedHomeEnvKey, spawn.ReservedHomeAlternative(agent))
}

// invalidEnvKeyError is resume's refusal of a row whose stored extra env has
// key, a key that is not a valid env-var name (spawn.InvalidEnvKey: empty, or
// holding '=' or a NUL byte; bug b.vpb): spawn.ErrReservedEnvKey, wrapped, the
// one name for every refused extra_env key, naming the instance, quoting the
// key as given (%q, so a key with '=' or a NUL byte stays on one line) and
// saying it is not a valid env-var name and what is wrong with it
// (spawn.EnvKeyProblem), that nothing was written or launched, and the way
// on: the row cannot be resumed with its extra env, so the agent runs again
// only through a spawn of the id with the reuse opt-in, the row's agent (agent,
// the row's recorded one; SR-4.4) and an extra env without that key, which
// starts a fresh conversation in the retained life.
func invalidEnvKeyError(id, key, agent string) error {
	if agent == config.AgentCursor {
		return fmt.Errorf("%w: resume of instance %s: the row's extra_env key %q is not a valid env-var name: %s; nothing was written and nothing was launched; %s; omit the invalid key from the new launch's extra_env, and %s", spawn.ErrReservedEnvKey, id, key, spawn.EnvKeyProblem(key), cursorFreshRecovery, spawn.InvalidEnvKeyAlternative)
	}
	return fmt.Errorf("%w: resume of instance %s: the row's extra_env key %q is not a valid env-var name: %s; nothing was written and nothing was launched; to run the agent again, spawn the id with %s and an extra_env without %q (same-agent reuse starts a fresh conversation in the retained life; older sessions remain listed for inspection only), and %s",
		spawn.ErrReservedEnvKey, id, key, spawn.EnvKeyProblem(key), spawn.ReuseSpawn(agent), key, spawn.InvalidEnvKeyAlternative)
}

// savedCwdError is resume's refusal of a row whose saved cwd cannot be the
// relaunch's working directory (bug b.vit), nil when it is a directory this
// process can enter. tmux starts a session whose -c directory cannot be
// entered somewhere else and still succeeds, so these checks are the only
// ones. The names and their mapping are spawn's (spawn.Validate): a path that
// does not exist, whose stat fails for any other reason, or that is a
// directory this process cannot enter (spawn.CwdEnterError, bug b.qwo) is
// spawn.ErrCwdNotFound, one that is not a directory
// spawn.ErrCwdNotADirectory. The description names the instance, quotes the
// cwd, says nothing was written or launched, and names the way on: recreate
// the directory at that path and resume (when the cause is permission, make
// it enterable by the user agent-director runs as and resume), or (Cursor:
// cursorFreshRecovery) spawn the id with the reuse opt-in, the row's agent and
// an existing cwd, which starts a fresh conversation in the retained life.
func savedCwdError(row Spawn) error {
	sentinel, problem, fix := spawn.ErrCwdNotFound, "does not exist", "recreate that directory"
	info, err := os.Stat(row.CWD)
	switch {
	case err == nil && info.IsDir():
		err = spawn.CwdEnterError(row.CWD)
		if err == nil {
			return nil
		}
		problem = "cannot be entered (no search permission: " + err.Error() + ")"
	case err == nil:
		sentinel, problem = spawn.ErrCwdNotADirectory, "is not a directory"
	case !errors.Is(err, fs.ErrNotExist):
		problem = "cannot be checked (" + err.Error() + ")"
	}
	if errors.Is(err, fs.ErrPermission) {
		fix = "make that directory enterable by the user agent-director runs as"
	}
	if row.Agent == config.AgentCursor {
		return fmt.Errorf("%w: resume of instance %s: the row's cwd %q %s; nothing was written and nothing was launched; %s and resume again, or %s",
			sentinel, row.InstanceID, row.CWD, problem, fix, cursorFreshRecovery)
	}
	return fmt.Errorf("%w: resume of instance %s: the row's cwd %q %s; nothing was written and nothing was launched; %s and resume again (for Claude, state delivery as busy_send or typed on the call or in the recorded Template), or spawn the id with %s and an existing cwd (same-agent reuse starts a fresh conversation in the retained life; older sessions remain listed for inspection only)",
		sentinel, row.InstanceID, row.CWD, problem, fix, spawn.ReuseSpawn(row.Agent))
}

// jsonlAttempt records one candidate transcript path resume tried to
// stat, its provenance (persisted jsonl_path vs CLAUDE_CONFIG_DIR-aware
// fallback), and the stat error that ruled it out. Collected so the
// ErrJsonlMissing message can name every path tried (bug b.1ba scope 2).
type jsonlAttempt struct {
	source  string // "persisted" | "fallback"
	path    string
	statErr error
}

// formatJsonlAttempts renders every failed candidate for the
// ErrJsonlMissing message, each as `<source> <path> (<stat error>)`,
// joined by "; ". Callers map ErrJsonlMissing by name (unchanged); this
// is the human/log detail that tells them which paths were tried.
func formatJsonlAttempts(attempts []jsonlAttempt) string {
	if len(attempts) == 0 {
		return "no transcript path is recorded for the current session"
	}
	parts := make([]string, 0, len(attempts))
	for _, a := range attempts {
		parts = append(parts, fmt.Sprintf("%s %s (%v)", a.source, a.path, a.statErr))
	}
	return strings.Join(parts, "; ")
}

// resumeSource runs only after the Target's own launch checks pass. It
// returns just the facts the move needs. No Source settings enter the launch.
func (d resumeDeps) resumeSource(target Spawn, from string) (*store.ResumeSource, error) {
	details := ResumeFromDetails{ResumeFrom: from}
	if target.Agent == config.AgentCursor {
		return nil, &DetailedError{
			Err:     fmt.Errorf("%w: Resume From cannot adopt another row's protected Cursor transcript, which is bound to its instance and life", ErrAgentCapabilityUnsupported),
			Details: details,
		}
	}
	if target.Agent == config.AgentCodex {
		return nil, &DetailedError{
			Err:     fmt.Errorf("%w: Resume From is not available for Codex Targets yet", ErrAgentCapabilityUnsupported),
			Details: details,
		}
	}
	source, err := d.s.GetSpawn(from)
	if errors.Is(err, ErrSpawnNotFound) {
		return nil, &DetailedError{Err: fmt.Errorf("%w: resume_from row %q does not exist", ErrSpawnNotFound, from), Details: details}
	}
	if err != nil {
		return nil, fmt.Errorf("resume: reading the source row failed: %v", err)
	}
	folder, err := d.resumeSourceFolder(target, source)
	if err != nil {
		return nil, err
	}
	if source.SessionID == "" {
		return nil, &DetailedError{Err: fmt.Errorf("%w: resume_from row %q has no current session", ErrNoSessionId, from), Details: details}
	}
	if err := checkResumeHolder(d.s, target.InstanceID, source.SessionID, from); err != nil {
		return nil, err
	}
	// The Source uses the experimental, undocumented Anthropic layout fallback
	// described on resumeTranscript, retained by horde_dev_pgm on 2026-12-20
	// under the User's "Stable provider interfaces" rule. A layout change can
	// quietly miss an unavailable recorded path and refuse Resume From with
	// ErrJsonlMissing or, without a recorded path/history, ErrJsonlNeverWritten.
	// Only Resume From rejects empty files: adopting one would leave the Target
	// with no Conversation. Keep the check out of shared resumeTranscript so
	// ordinary resume of a row's own transcript keeps its behaviour.
	path, err := resumeTranscript(d.s, source, folder)
	if errors.Is(err, ErrJsonlMissing) {
		return nil, &DetailedError{Err: fmt.Errorf("%w: current transcript unavailable for resume_from row %q", ErrJsonlMissing, from), Details: details}
	}
	if errors.Is(err, ErrJsonlNeverWritten) {
		return nil, &DetailedError{Err: fmt.Errorf("%w: resume_from row %q has produced no transcript", ErrJsonlNeverWritten, from), Details: details}
	}
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, &DetailedError{Err: fmt.Errorf("%w: current transcript unavailable for resume_from row %q", ErrJsonlMissing, from), Details: details}
	}
	if info.Size() == 0 {
		return nil, &DetailedError{
			Err:     fmt.Errorf("%w: the Source's current transcript is empty; nothing was written. Resume the Target without resume_from to continue its own session, or name another Source.", ErrJsonlMissing),
			Details: ResumeFromDetails{ResumeFrom: from, Cause: "transcript_empty"},
		}
	}
	socket, err := resumeSocket(source)
	if err != nil {
		return nil, resumeSourceLaunchError(from, err.Error())
	}
	if _, pre := d.resumeLookup(source, socket); pre.Err != nil {
		return nil, resumeSourceLaunchError(from, pre.Err.Error())
	}
	exit, err := resumeBusySendExit(d, from, true)
	if err != nil {
		return nil, err
	}
	return &store.ResumeSource{InstanceID: from, Snapshot: source.Snapshot, JSONLPath: path, Exit: exit}, nil
}

// resumeSourceFolder compares the entire recorded context before reporting
// a mismatch, so callers get every differing part without account details.
// Each row's Account Folder is its own (spawn.ResumeAccountFolder): its
// account selector, else the default folder under the home its current
// Launch was recorded under (store.LaunchHome), because rows launched under
// different homes can share one store. A row with no recorded home (a typed
// or otherwise uncovered Launch, one from before busy send, or a store
// without the reader) resolves under this process's HOME (resumeHomeOf),
// which also relaunches the Target and composes ordinary resume's transcript
// path. account_folder differs only when both folders are established and
// differ, or when either cannot be established (an unusable selector, no
// selector and a saved environment that sets HOME, or an agent with no
// Account Folder). The
// message says which row's folder cannot be established unless agent also
// differs, which is then the cause. A row that needs this process's HOME when
// it is unusable gets the public HOME refusal (normalizeHomeError), not a
// mismatch.
func (d resumeDeps) resumeSourceFolder(target, source Spawn) (string, error) {
	targetHome, err := resumeLaunchHome(d.s, target.InstanceID)
	if errors.Is(err, ErrSpawnNotFound) {
		return "", fmt.Errorf("%w: spawn %s was removed after resume examined it; nothing was written and nothing was launched",
			ErrSpawnNotFound, target.InstanceID)
	}
	if err != nil {
		return "", err
	}
	sourceHome, err := resumeLaunchHome(d.s, source.InstanceID)
	if errors.Is(err, ErrSpawnNotFound) {
		return "", &DetailedError{Err: fmt.Errorf("%w: resume_from row %q does not exist", ErrSpawnNotFound, source.InstanceID),
			Details: ResumeFromDetails{ResumeFrom: source.InstanceID}}
	}
	if err != nil {
		return "", err
	}
	targetDir, err := spawn.ResumeAccountFolder(target.Agent, target.ExtraEnv, resumeHomeOf(targetHome))
	if err != nil {
		return "", err
	}
	sourceDir, err := spawn.ResumeAccountFolder(source.Agent, source.ExtraEnv, resumeHomeOf(sourceHome))
	if err != nil {
		return "", err
	}
	var differs []string
	if cmp.Or(target.Agent, config.AgentClaude) != cmp.Or(source.Agent, config.AgentClaude) {
		differs = append(differs, "agent")
	}
	if !filepath.IsAbs(target.CWD) || !filepath.IsAbs(source.CWD) || filepath.Clean(target.CWD) != filepath.Clean(source.CWD) {
		differs = append(differs, "cwd")
	}
	if sourceDir == "" || targetDir != sourceDir {
		differs = append(differs, "account_folder")
	}
	if len(differs) > 0 {
		// differs lists agent first. A different agent is the cause: its
		// remedy is another Source, and an agent with no Account Folder has no
		// selector to fix.
		unknown := ""
		if differs[0] != "agent" {
			unknown = resumeFolderUnknown(sourceDir, targetDir)
		}
		return "", &DetailedError{
			Err: fmt.Errorf("%w: source and target differ in %s%s", ErrResumeFromMismatch, strings.Join(differs, ", "),
				unknown),
			Details: ResumeFromMismatchDetails{ResumeFrom: source.InstanceID, Differs: differs},
		}
	}
	return sourceDir, nil
}

// resumeFolderUnknown tells an Account Folder that cannot be established
// apart from one that differs, because their remedies differ: give that row a
// usable saved account selection (a usable absolute selector or, for a row
// with no selector, no HOME in its saved environment), or pick another Source
// or a matching Target. It names
// the row and the reasons only, never a path or selector value.
func resumeFolderUnknown(sourceDir, targetDir string) string {
	const why = " cannot be established (its saved environment sets HOME, or its selector is unusable)"
	switch {
	case sourceDir == "":
		return "; the Source's Account Folder" + why
	case targetDir == "":
		return "; the Target's Account Folder" + why
	}
	return ""
}

// resumeLaunchHomeReader reads the home a row's current Launch was recorded
// under (store.LaunchHome), from which Resume From resolves the Account
// Folder of a row with no account selector. It is not part of ResumeStore;
// resume finds it by a type assertion, as it finds resumeIdentityWriter. A
// store without it records no row's home, so Resume From resolves every
// such row under this process's HOME (resumeHomeOf); a ResumeStore wrapper
// must forward it, or rows launched under another home compare as this one's.
type resumeLaunchHomeReader interface {
	LaunchHome(instanceID string) (string, error)
}

var _ resumeLaunchHomeReader = (*store.Store)(nil)

// resumeLaunchHome is id's recorded launch home, "" when none is recorded. A
// read failure names the row and no path; ErrSpawnNotFound stays matchable.
func resumeLaunchHome(s ResumeStore, id string) (string, error) {
	reader, ok := s.(resumeLaunchHomeReader)
	if !ok {
		return "", nil
	}
	home, err := reader.LaunchHome(id)
	if errors.Is(err, ErrSpawnNotFound) {
		return "", err
	}
	if err != nil {
		return "", fmt.Errorf("resume: reading the launch home of row %q failed; nothing was written and nothing was launched: %v", id, err)
	}
	return home, nil
}

// resumeHomeOf is the home a row with no account selector resolves its
// default Account Folder under: its recorded launch home, else this process's
// HOME (layout.HomeDir), which its relaunch also uses and under which ordinary
// resume and find-missing compose a transcript path (spawn.JsonlPath), so
// Resume From's computed fallback names the same file they do. An unusable
// HOME wraps layout.ErrNoHome, which Resume's boundary (normalizeHomeError)
// returns as ErrStoreOpen with reason no_home.
func resumeHomeOf(recorded string) func() (string, error) {
	return func() (string, error) {
		if recorded != "" {
			return recorded, nil
		}
		home, err := layout.HomeDir()
		if err != nil {
			return "", fmt.Errorf("resume: Resume From resolves a row's default Account Folder under this process's HOME; nothing was written and nothing was launched: %w", err)
		}
		return home, nil
	}
}

// Keep the reason as text. A Source refusal must never look like a tmux
// error on the Target's own pane, even through errors.Is.
func resumeSourceLaunchError(from, reason string) error {
	return &DetailedError{
		Err:     fmt.Errorf("%w: the earlier launch of resume_from row %q is not known to be gone: %s. End the Source's earlier launch or wait for it to end, then retry the same Resume From call.", ErrSpawnNotResumable, from, reason),
		Details: NotResumableDetails{Cause: "resume_from_launch_not_gone", ResumeFrom: from},
	}
}

func resumeSocket(row Spawn) (string, error) {
	if err := unusableNameError(row.TmuxSessionName); err != nil {
		return "", fmt.Errorf("resume: %w", err)
	}
	if hasControlChar(row.InstanceID) {
		return "", errors.New(`resume: the instance id contains a control character, so its session cannot be labelled; removing the row is a human's decision, see "Operator actions" in agent-director's docs/operator-actions.md; no tmux call was made and nothing was written`)
	}
	return spawn.ResolveRowLaunchSocket(row.Identity.Socket)
}

func (d resumeDeps) resumeLookup(row Spawn, socket string) (tmux.Result, preLaunchDecision) {
	lookup := tmux.Lookup(d.t, d.pc, rowLaunch(row.InstanceID, row.Identity, d.storeID, socket), row.TmuxSessionName)
	pre := decidePreLaunch(lookup, preLaunchRowOf(row, row.TmuxSessionName, socket), d.pc,
		startingSessionLimitsOf(d.cfg.Tmux), d.now)
	emitFinishedRowDisagree(resumeLaunchVerb, row, socket, d.who, preLaunchActionOf(pre.Err), pre)
	return lookup, pre
}

// resumeLaunch keeps the Target as examined throughout the launch, including
// re-lookup and restore. Only composition sees a substituted session pair.
//
//  1. SR-8.1 step 2, the recorded name first, then the id: a recorded name
//     that is unusable (SR-3.2) → unusableNameError's ErrInternal, wrapped
//     with "resume: " so an id is never printed; then an instance id
//     containing a control character → ErrInternal (SR-3.13): its session
//     could never be labelled. No tmux call, nothing written.
//  2. The launch's socket (spawn.ResolveRowLaunchSocket): the row's recorded
//     socket, its vanished per-user directory re-created, or, when the row
//     records none, the one a plain spawn would resolve. A refusal →
//     ErrTmuxNotAvailable, no tmux call, nothing written.
//  3. The pre-launch check (SR-8.2): exactly one tmux.Lookup on that socket
//     for the row's launch identity as read (instance id, launch token,
//     recorded server identity, this store's id) with the recorded name as
//     the holder name, decided by decidePreLaunch: proceed, or a refusal
//     (Can't tell by its kind; Ours, or Gone while the agent process runs, by
//     the starting-session rule with the configured bound and window;
//     Leftover, or, when the row's latest launch records no session of its
//     own, this id's own abandoned launch by the rule's age step; a name held
//     on Gone, by the holder's class). Its
//     ad.provenance.disagree records, one per distinct reason, are written
//     right after the decision, before any write, fail-open. A refusal makes
//     no further tmux call and writes nothing else; no blocking session is
//     touched, and nothing is adopted. A refusal of a Leftover lookup alone
//     (an abandoned launch's included) re-reads the row once
//     (resumeLostRace): if its snapshot changed since it was read
//     (a competing resume moved it), the move's lost-race
//     ErrSpawnNotResumable is returned instead, and if the row was removed,
//     the move's ErrSpawnNotFound (SR-8.6).
//     Then, for a covered published conversation, old-issuer exclusion
//     (resumeBusySendExit): every owned process of its Launches checked gone
//     by identity, else ErrSpawnNotResumable with nothing written.
//  4. A new launch token (a failure → ErrInternal, nothing written), then
//     Codex executable/version and goal observation (ResolveCodexResumeReadiness),
//     then the environment, settings and argv (spawn.ComposeRelaunch, for the row's
//     agent, with the coverage planResumeBusySend decided, so only a covered
//     Claude Launch gets busy send's owned hooks), filtering stored session selectors and Claude print mode plus
//     orphaned cloud controls and dropping the saved prompt, all before the
//     move, so a failure writes nothing. Checks the composed exec size and NUL
//     representation, including Cursor's store path, then prepares the new
//     readiness files before pre-trust or the move. A preparation failure is
//     ErrTmuxSessionCreate with the saved row unchanged and no launch.
//  5. Pre-trust (spawn.RunPreTrust, SR-8.1 step 4, SR-22.6): after every check
//     above that can refuse without a write and immediately before the move,
//     for the row's cwd and extra env, off when the row records the opt-out of
//     the row's latest spawn (row.NoPreTrust, which the move and the
//     restore keep, so a retry after a restored failure follows it too). For a
//     claude row it is spawn.PreTrust: the row's extra env's CLAUDE_CONFIG_DIR
//     (a spawn records the one it inherited; the resuming process's is never
//     read) resolves the file a spawn of the row used, waiting for a held
//     lock on .claude.json for at most the config's effective
//     pre_trust.lock_wait_seconds (b.kr4). For a
//     codex row it touches no file: it reports the outcome the composition
//     carried (the argv was built for it), and prints the one warning only for
//     failed (CODEX_HOME not absolute), after the composition succeeded. Best
//     effort: the outcome never changes resume's control flow or error, and a
//     failure prints the "pre-trust failed" line and the launch proceeds.
//     The outcome is reported as ResumeResult.PreTrust on success.
//     Cursor reports failed (ACP pre-trust unsupported, no grant), or skipped
//     for the stored opt-out; its permission policy is unchanged.
//  6. The move to pending (MoveToPending): one conditional write with the
//     snapshot of the row as read, the launch start from one read of now in
//     milliseconds, the token, the socket, the parent id captured from
//     the original caller's AGENT_DIRECTOR_INSTANCE_ID at call entry ("" =
//     NULL; the only parent-id write) and the launch owner, this process
//     (spawn.CurrentLaunchOwner through the start-time reader; b.kdf), with
//     the exit evidence, which the move validates and applies in its own
//     transaction, and the busy-send Launch it stages: on the published
//     record, or a Switching Resume's fresh candidate record
//     (store.MoveToPendingWithLaunch). Row or owned processes
//     changed → ErrSpawnNotResumable; Target removed →
//     ErrSpawnNotFound; store error → ErrInternal. Each writes nothing and
//     launches nothing.
//  7. The create (spawn.Relaunch), the first step after the move, with no
//     store, file or network I/O between them: the recorded name on the
//     launch's socket, labelled "ad1 <token> <session id> <instance id>
//     <store id>". Once it returns, ad.resume.moved_to_pending is emitted.
//  8. Its outcome (SR-8.5), through resumeDeps.launchOnto with resumeLaunchVerb.
//     finishedLaunch.outcome owns the shared resume/reuse mapping, including
//     identity and publication writes, preserved success despite publication
//     uncertainty, guarded restoration on creation failure and owner release.
//     finishedLaunch.heldName owns the duplicate-session re-lookup and outcome.
//
// A watched Codex Start can reach waiting through the shared Readiness Move
// before its first SessionStart. That real hook records the retained session's
// facts without archiving an unchanged session or inventing startup provenance.
func resumeLaunch(d resumeDeps, row Spawn, from string) (ResumeResult, error) {
	id := row.InstanceID
	socket, err := resumeSocket(row)
	if err != nil {
		return ResumeResult{}, err
	}
	lookup, pre := d.resumeLookup(row, socket)
	if pre.Err != nil {
		if lookup.Verdict == tmux.Leftover {
			if lost := resumeLostRace(d.s, row); lost != nil {
				return ResumeResult{}, lost
			}
		}
		return ResumeResult{}, pre.Err
	}

	exit, err := resumeBusySendExit(d, id, false)
	if err != nil {
		return ResumeResult{}, err
	}

	launchRow := row
	if from != "" {
		if d.delegateFrom != nil {
			return d.delegateFrom()
		}
		d.source, err = d.resumeSource(row, from)
		if err != nil {
			return ResumeResult{}, err
		}
		launchRow.SessionID, launchRow.JSONLPath = d.source.Snapshot.SessionID, d.source.JSONLPath
		// An absent selection means the default account. Use the existing
		// empty marker to fence off caller and tmux server selectors.
		if _, selected := row.ExtraEnv["CLAUDE_CONFIG_DIR"]; !selected {
			launchRow.ExtraEnv = map[string]string{"CLAUDE_CONFIG_DIR": ""}
			maps.Copy(launchRow.ExtraEnv, row.ExtraEnv)
		}
	}

	token, err := spawn.NewLaunchToken()
	if err != nil {
		return ResumeResult{}, fmt.Errorf("resume of instance %s: the launch could not be recorded (%v), so nothing was written and nothing was launched", id, err)
	}
	coverage := d.busySend.coverage
	if coverage == "" {
		// A store that cannot read the published record: the agent's own
		// coverage, as before (planResumeBusySend).
		coverage = store.BusySendCoverageForAgent(row.Agent)
	}
	in := spawn.RelaunchInput{
		Row:              launchRow,
		SessionID:        launchRow.SessionID,
		Socket:           socket,
		Token:            token,
		StoreID:          d.storeID,
		Allow:            d.allow,
		BusySendCoverage: coverage,
	}
	goalEnv, _ := d.t.(spawn.CodexGoalEnvironment)
	in = spawn.ResolveCodexResumeReadiness(in, d.cfg, goalEnv, d.codexGoal)
	composed, err := spawn.ComposeRelaunch(in, d.cfg)
	if err != nil {
		return ResumeResult{}, err
	}
	req := composed.Create
	if row.Agent == config.AgentCursor {
		// Match fresh launches: the gateway and its direct hook children must
		// open the caller's actual store, including a per-call store override.
		path, pathErr := d.cfg.Store.EffectiveDbPath()
		if located, ok := d.s.(interface{ Path() string }); ok {
			path, pathErr = located.Path(), nil
		}
		if pathErr != nil || path == "" {
			return ResumeResult{}, fmt.Errorf("resume: Cursor store path unavailable")
		}
		req.Env["AGENT_DIRECTOR_CURSOR_STORE_PATH"] = path
	}
	if err := spawn.CheckCreateSize(req, d.t); err != nil {
		var adapter *launchenv.UnavailableError
		if errors.As(err, &adapter) {
			return ResumeResult{}, err
		}
		return ResumeResult{}, fmt.Errorf("%w: %w", tmux.ErrTmuxSessionCreate, err)
	}
	if err := spawn.PrepareLaunchFiles(spawn.ComposedLaunch{
		Files: composed.Files, Directories: composed.Directories,
	}, d.storeID, token, d.lg); err != nil {
		return ResumeResult{}, err
	}

	// A failure never fails the launch; the outcome goes into the result.
	preTrust := spawn.RunPreTrust(row.Agent, composed.PreTrust, row.CWD, row.ExtraEnv, row.NoPreTrust, d.cfg.PreTrust)

	parent := d.parent
	owner := spawn.CurrentLaunchOwner(d.pc)
	res, movedVersion, err := d.moveResume(row, d.now().UnixMilli(), token, socket, parent, owner, exit)
	if err := resumeMoveError(id, from, res, err); err != nil {
		if len(composed.Files) > 0 {
			spawn.ReclaimLaunchFiles(d.storeID, token, d.lg)
		}
		return ResumeResult{}, err
	}

	req.Input, _ = d.s.(inputdelivery.Persistence)
	out := spawn.Relaunch(d.t, req)
	_ = trail.Emit(context.Background(), "ad.resume.moved_to_pending", map[string]any{
		"instance_id": id,
		"prior_state": row.State,
		"session_id":  launchRow.SessionID,
		"source":      nameHeldSourceResume,
	})
	launch := d.launchOnto(row, pre.Reasons, movedVersion, owner)
	restore := launch.restoreWrite
	retainedState := ""
	launch.restoreWrite = func() (CondResult, error) {
		res, err := restore()
		if err == nil {
			switch res {
			case CondApplied:
				retainedState = row.State
			case CondAbsent:
				retainedState = "absent"
			case CondChanged:
				retainedState = "changed"
			}
		}
		return res, err
	}
	err = launch.outcome(out, req)
	if row.Agent == store.AgentCodex && lookup.Verdict == tmux.Gone {
		state := tmux.JudgeProcess(d.pc, agentProcess(row, row.Identity).Identity)
		if state == tmux.ProcGone || state == tmux.ProcNone {
			spawn.ReclaimCodexReadinessFiles(d.storeID, row.Identity.Token, d.lg)
		}
	}
	if err != nil {
		if len(composed.Files) > 0 {
			if out.DefinitelyNotStarted() {
				spawn.ReclaimLaunchFiles(d.storeID, token, d.lg)
			} else if retainedState != "" {
				spawn.ReportRetainedLaunchFiles(d.storeID, token, retainedState, d.lg)
			}
		}
		return ResumeResult{}, err
	}
	return ResumeResult{InstanceID: id, PreTrust: string(preTrust)}, nil
}

// moveResume picks the strongest available move for an ordinary resume.
// Adoption always requires both independent exit judgements and snapshots.
func (d resumeDeps) moveResume(row Spawn, at int64, token, socket, parent string, owner LaunchOwner, exit *store.BusySendExitEvidence) (CondResult, int64, error) {
	id, examined, launch := row.InstanceID, row.Snapshot, d.busySend.launch
	if d.source != nil {
		mover, ok := d.s.(resumeFromMover)
		if !ok {
			return 0, 0, errors.New("the store cannot claim a Resume From session")
		}
		return mover.MoveToPendingFrom(id, examined, at, token, socket, parent, owner, launch, exit, d.source)
	}
	switch mover := d.s.(type) {
	case busySendLaunchResumeMover:
		return mover.MoveToPendingWithLaunch(id, examined, at, token, socket, parent, owner, launch, exit)
	case busySendExitResumeMover:
		return mover.MoveToPendingWithExit(id, examined, at, token, socket, parent, owner, launch.Defaults, exit)
	case busySendResumeMover:
		return mover.MoveToPendingWithDefaults(id, examined, at, token, socket, parent, owner, launch.Defaults)
	default:
		return d.s.MoveToPending(id, examined, at, token, socket, parent, owner)
	}
}

// resumeBusySendExit is resume's old-issuer exclusion (SR-6.1, SR-6.2; M1's
// Resume), after the pre-launch decision and before anything is written: for
// a covered published conversation, the shared exit judgement of every owned
// process of its Launches (judgeBusySendExit), whose evidence the move then
// applies only for the Target. An uncovered row needs none. An owned
// process still running or that
// cannot be checked refuses with ErrSpawnNotResumable, nothing written or
// launched: the earlier Launch cannot be shown unable to emit, so its Held
// Messages may not carry yet. The row is finished, where kill is a no-op, so
// the advice names the condition that clears the refusal (decision 16:
// retry resume once that process has exited). A row removed since the examination gives no
// evidence, so the move reports it as it reports any removed row (SR-8.6);
// any other failed scope read is the store's error.
func resumeBusySendExit(d resumeDeps, id string, source bool) (*store.BusySendExitEvidence, error) {
	exit, refusal, err := busySendExitFor(context.Background(), d.s, d.pc, id)
	if errors.Is(err, store.ErrSpawnNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resume of instance %s: reading its busy-send exit scope failed, so nothing was written and nothing was launched: %v", id, err)
	}
	if refusal != nil {
		emitBusySendExitRefusal(context.Background(), id, "resume", refusal)
		if source {
			return nil, resumeSourceLaunchError(id, refusal.describe())
		}
		return nil, fmt.Errorf("%w: spawn %s: %s, so the earlier Launch cannot be shown unable to deliver; nothing was written and nothing was launched; retry resume %s; for Claude, state delivery as busy_send or typed on the call or in the recorded Template",
			ErrSpawnNotResumable, id, refusal.describe(), refusal.clears())
	}
	return exit, nil
}

// resumePriorOf saves the original Target, never the launch projection.
func resumePriorOf(row Spawn, adopting bool) ResumePrior {
	prior := ResumePrior{
		State:                   row.State,
		EndedAtText:             row.EndedAtText,
		PID:                     row.PID,
		ProcStarttime:           row.ProcStarttime,
		LivenessUnverifiedSince: row.LivenessUnverifiedSince,
		LivenessNote:            row.LivenessNote,
		EndReportedAtMillis:     row.EndReportedAtMillis,
		SubagentTracking:        row.SubagentTracking,
		Identity:                row.Identity,
		StateEvidence:           row.PriorStateEvidence(),
		ProcessEvidence:         row.PriorProcessEvidence(),
		TurnStarts:              row.TurnStarts,
	}
	if adopting {
		prior.Session = &ResumeSession{SessionID: row.SessionID, JSONLPath: row.JSONLPath}
	}
	return prior
}

// resumeMoveError maps the move to pending's outcome to resume's error
// (SR-8.3, SR-5.8), nil when it applied. Not applied, and a store error,
// wrote nothing and launched nothing. The store error's text is kept but not
// wrapped, so the ErrInternal matches no catalogued sentinel (SR-1.5).
func resumeMoveError(id, from string, res CondResult, err error) error {
	var occupied *store.SessionInUseError
	if errors.As(err, &occupied) {
		return sessionInUseError(occupied.SessionID, occupied.Holder, from)
	}
	switch {
	case from != "" && errors.Is(err, store.ErrResumeFromChanged):
		return &DetailedError{
			Err:     fmt.Errorf("%w: the Source row or its exit evidence changed. Retry the same Resume From call.", ErrSpawnNotResumable),
			Details: NotResumableDetails{Cause: "resume_from_changed", ResumeFrom: from},
		}
	case errors.Is(err, store.ErrBusySendExitNotEstablished):
		return fmt.Errorf("%w: spawn %s: the processes its earlier Launch owns changed after resume checked them; nothing was written and nothing was launched; retry resume; for Claude, state delivery as busy_send or typed on the call or in the recorded Template",
			ErrSpawnNotResumable, id)
	case err != nil:
		return fmt.Errorf("resume of instance %s: recording the launch failed and nothing was launched: %v", id, err)
	case res == CondApplied:
		return nil
	case res == CondAbsent:
		return fmt.Errorf("%w: spawn %s was removed after resume examined it; nothing was written and nothing was launched",
			ErrSpawnNotFound, id)
	}
	return fmt.Errorf("%w: spawn %s: the row changed after resume examined it and nothing was written; nothing was launched",
		ErrSpawnNotResumable, id)
}

func sessionInUseError(sessionID string, holder store.LiveSessionHolder, from string) error {
	return &DetailedError{
		Err:     fmt.Errorf("%w: another live row records this session; no row changed and no agent was launched. Keep both rows. Retry resume after the other row no longer records this session as live.", ErrSessionInUse),
		Details: SessionInUseDetails{SessionID: sessionID, HolderInstanceID: holder.InstanceID, HolderState: holder.State, ResumeFrom: from},
	}
}

// resumeLostRace is the one re-read after the pre-launch check refused a
// Leftover (SR-8.6, AC-RES-09): a competing resume whose move followed this
// call's read leaves a session whose label carries a token this call did not
// examine, which the lookup sees as left over. One GetSpawn and no write,
// decided by leftoverLostRace (which reuse shares) and mapped as the move
// would map its outcome (resumeMoveError): the row removed (ErrSpawnNotFound)
// gives the move's ErrSpawnNotFound; a snapshot that is no longer the one row
// holds gives the move's lost-race ErrSpawnNotResumable; an unchanged
// snapshot, or a re-read that fails otherwise, gives nil, and the Leftover
// refusal stands. Nothing was written either way.
func resumeLostRace(s ResumeStore, row Spawn) error {
	again, err := s.GetSpawn(row.InstanceID)
	found := true
	if errors.Is(err, ErrSpawnNotFound) {
		found, err = false, nil
	}
	if res := leftoverLostRace(row.Snapshot, again.Snapshot, found, err); res != 0 {
		return resumeMoveError(row.InstanceID, "", res, nil)
	}
	return nil
}

// launchInProgressNoSessionStep is the launch-in-progress refusal's next step
// for a pending row with no session id (b.uey): typically a spawn's or
// reuse's launch whose agent has not reported in. Once find-missing marks
// that row missing, resume of it returns ErrNoSessionId, so the step is a
// spawn of the id with the reuse opt-in in its one spelling
// (spawn.ReuseOptIn; b.c4u) with the row's recorded agent (spawn.ReuseSpawn,
// SR-4.4). The step is conditional on get still showing no
// session id: an agent that reports in late records one, and once that row is
// missing it is resumable, so a reuse would discard its conversation.
const cursorFreshRecovery = `preserve the original row, session, transcript and saved artifacts; reconcile any surviving launch before starting another: use agent-director get --instance-id <id> and, while the row is live, follow agent-director kill --instance-id <id> and its live-row advice; missing state or a finished-row kill no-op is not proof of exit; if public operations cannot resolve survivors, STOP and ask a human to follow docs/operator-actions.md#inspect-and-end-a-session-by-hand before any fresh launch; only if the intended account and configuration can be preserved, from the intended project directory run agent-director spawn --agent cursor --cwd "$PWD" for a fresh conversation with an automatically generated unique instance_id; before running, add caller-known supported extra_env (CLI: repeat --extra-env KEY=VALUE) or --template NAME carrying that intent, keeping HOME unchanged; no selection is valid only for intended personal login without custom configuration/data; directories do not isolate account credentials; if intent is unavailable or reconstructing it requires protected data, STOP and ask a human; do not read or edit the protected saved environment or drop credential intent to retry personally`

func launchInProgressNoSessionStep(agent string) string {
	if agent == config.AgentCursor {
		return "the row has no session id: once a shared check marks it missing, if get still shows no session id, " + cursorFreshRecovery
	}
	return "the row has no session id, so there is no conversation to resume: once a shared check marks it missing, if get still shows no session id, spawn the id again with " + spawn.ReuseSpawn(agent)
}

// launchInProgressError is resume's refusal of a pending row (SR-8.4,
// SR-1.4): a launch in progress whose agent has not reported in. The launch
// start is the row's decoded LaunchStartedAtMillis (0 = none recorded),
// formatted as RFC3339 UTC exactly as get, get-many and status show
// launch_started_at. A row with a session id (typically a resume's launch)
// ends with find-missing marking it missing, after which resume applies; a
// row with none (typically a spawn's or reuse's launch) also gets
// launchInProgressNoSessionStep, since resume of it once missing returns
// ErrNoSessionId unless its agent reported in first. It names no
// session-ending command.
func launchInProgressError(row Spawn) error {
	began := "no launch start is recorded"
	if at := launchStartedAt(row.State, row.LaunchStartedAtMillis); at != nil {
		began = "a launch of this row began at " + at.Format(time.RFC3339Nano)
	}
	next := ""
	if row.SessionID == "" {
		next = "; " + launchInProgressNoSessionStep(row.Agent)
	}
	return fmt.Errorf("%w: spawn %s is pending: %s and its agent has not reported in; resume applies only to an ended or missing row; if the agent reports in, the row becomes live, and if the launch was abandoned or failed, find-missing marks the row missing once the pending grace period has passed since its launch start%s; nothing was written",
		ErrSpawnNotResumable, row.InstanceID, began, next)
}

// Resume relaunches a finished (ended/missing) Target in a fresh tmux
// session using its saved agent, arguments, environment and working directory.
// It resumes the Target's current conversation unless ResumeFrom names
// another row in this store. A Claude Target can adopt that Source's current
// session and resolved transcript when agent, working directory and account
// folder match and both earlier launches pass the launch and exit checks.
// Only the Target launches. Its previous distinct session enters its history.
// The Source keeps its session and its own busy-send conversation. Only
// adoption refusals carry resume_from in their details. Recovery instructions
// for the Target's missing session or transcript apply to ordinary resume.
// Codex with a nonempty recorded transcript path delegates lookup to
// codex resume <session id> without statting the path, so a compressed-away
// rollout can still resume. Success confirms launch, not session loading;
// if Codex cannot find the session and exits, recovery later marks the row
// missing, or ended when its end report was recorded.
// Cursor loads the saved latest session asynchronously, with no fresh fallback;
// returning does not confirm runtime, load or requested mode success.
// The instance_id is preserved; the result returns it and
// pre_trust (what the launch's pre-trust did: ok, skipped or failed). A
// finished row is not proof that its agent is dead: missing is a check's
// judgement on available evidence, not proof that the agent has exited.
//
// A Claude resume uses the Delivery Setting its call states, else the current
// delivery of the Template its row's latest spawn or reuse named, read before
// anything is written; that Template's load error, unless it no longer
// exists, is returned as a spawn naming it gets it (ErrTemplateMalformed,
// say). The call's setting is never saved. With no setting (no Template on
// record, one deleted or renamed, or one without delivery), ErrDeliveryMissing
// refuses before writes or launch: state delivery as busy_send or typed in
// the recorded Template or on the call (on the call with no Template on record).
// A setting matching the conversation's coverage keeps its Held Messages, in order,
// and its saved Agent Defaults. One that differs switches the conversation's
// delivery: the resumed Launch gets a fresh busy-send record, which replaces
// the earlier one only when the Launch is published, ending the earlier
// one's Held Messages not_started with reason delivery_switched (resend_safe,
// retry_with new_id). Until then the earlier record stays in force, and a
// refused or failed resume leaves it, its Messages and its Agent Defaults as
// they were. A switch to typed drops the saved Agent Defaults; one to
// busy_send takes the call's over the Template's over the out-of-the-box
// values. These delivery choices always apply to the Target.
//
// Before anything is written, Resume looks the row up once on its recorded
// tmux socket (SR-8.2) and refuses when a session is in the way, touching no
// session: the row's own session, or its agent process still running with
// no session of its launch, gives ErrTmuxUnresponsive (UNAVAILABLE,
// transient) while it appears to still be stopping (the row ended less than
// the stopping window ago) or starting (younger than the starting-session
// bound), and past both ErrTmuxSessionConflict ("this row's own id"); a
// session left over from an earlier life, a session holding the recorded
// name (another row's, another agent-director store's, which must not be
// ended, or one with no valid label) and conflicting labels give
// ErrTmuxSessionConflict. When the row's latest launch records no session of
// its own (as after a launch whose create met "duplicate session" and whose
// restore did not apply, so the row carries that launch's token), a session
// of an earlier launch of this id is this id's own abandoned launch, not a
// leftover: ErrTmuxUnresponsive while it appears to still be starting
// (younger than the starting-session bound), and past the bound
// ErrTmuxSessionConflict naming it as this id's own abandoned launch, which
// agent-director ends only through its operator tool, so ending it is a
// human's decision. ErrTmuxSessionConflict is CONFLICT and lasts
// until a human looks (see "Operator actions" in agent-director's docs/operator-actions.md). A
// tmux server other than the one the agent was launched on, or tmux that
// cannot be run, gives ErrTmuxNotAvailable (ENVIRONMENT), and an answer that
// cannot be read ErrTmuxUnresponsive. A refusal before the move to pending
// writes nothing, so re-issuing resume later is safe. If a resume that read
// the row before a competing resume's move finds that resume's session left
// over, and the row has changed since it was read, it returns
// ErrSpawnNotResumable instead (ErrSpawnNotFound if the row was removed), as
// its move would have. None of these errors
// means that the agent is dead.
//
// If the session-creating call answers "duplicate session" (a session took
// the recorded name after the lookup), Resume looks the name up once more on
// the launch socket, judges its holder against the row as it was read before
// the move, exactly as the pre-launch check does (the row's own session by
// the starting-session rule with the ended_at it read), restores the row, and
// returns the holder's classified error, whose description says what the
// restore did instead of "nothing was done". The holding session is never
// touched. Only a holder that vanished before that lookup gives
// ErrTmuxSessionCreate.
//
// Before its launch, Resume runs the same agent-specific best-effort pre-trust
// step as spawn. Claude writes folder trust; Codex carries it in argv. Cursor
// ACP pre-trust is unsupported and reports failed without a grant. If the row's
// latest spawn turned pre-trust off (SpawnParams.NoPreTrust), every resume
// skips pre-trust until the next spawn or reuse. A pre-trust failure never
// fails the launch. A refused move can leave an earlier trust entry in place.
//
// A row whose stored extra env sets HOME, by the key HOME or by a key such as
// "HOME=/x" whose name before the first '=' (the name tmux sets) is HOME
// (only a row spawned before spawn refused such keys in extra_env can), is
// refused with ErrReservedEnvKey before any transcript lookup, tmux call or
// write: relaunched, its agent's hook would report to another agent-director
// store (bug b.nas). Likewise a row whose stored extra env has a key that is
// not a valid env-var name (empty, or holding '=' or a NUL byte; only a row
// spawned before spawn refused such keys can) is refused, also with
// ErrReservedEnvKey, before any transcript lookup, tmux call or write:
// relaunched, tmux would set a different variable than the one pre-trust and
// the transcript lookup read (bug b.vpb). A row whose saved cwd no longer
// exists, cannot be entered (bug b.qwo) or is not a directory is refused
// next, with spawn's ErrCwdNotFound or ErrCwdNotADirectory, before any
// transcript lookup, tmux call or write: tmux would start the agent in
// another directory (bug b.vit).
//
// Before pre-trust or a row change, an exec-size or NUL preflight refusal
// returns ErrTmuxSessionCreate without changing the row. Otherwise, before
// creating the session, Resume atomically claims the selected session,
// moves the Target to pending, keeps its history and writes the
// parent id (the caller's AGENT_DIRECTOR_INSTANCE_ID). A watched Codex Start
// can reach waiting on its own log evidence before First Input and SessionStart,
// without new session/transcript/provenance facts or typing. Otherwise the
// agent reports in to become waiting (Cursor: its first verified prompt).
// A plain First Input continues the retained conversation; see
// docs/caller-contract.md#pending-rows-and-startup-screens.
// If the launch fails other than by timing out, Resume restores the
// row to its prior ended or missing state and original session and transcript.
// If the restore cannot be applied,
// the error says so. The session-creating call is bounded by the create
// timeout. If it times out, Resume returns ErrTmuxUnresponsive (UNAVAILABLE,
// transient): the session may have been created and the row stays pending;
// do not retry until get shows the row ended or missing, since a retried
// resume of the pending row is refused and changes nothing.
//
// A finished row whose recorded tmux session name cannot be used (it is
// empty, contains a control character, or contains a character tmux stores
// differently) gets ErrInternal (an error matching no catalogued sentinel)
// with no tmux call, and nothing is written; removing the row is a human's
// decision (see "Operator actions" in agent-director's docs/operator-actions.md).
//
// CLI: agent-director resume
//
// Errors:
//   - ErrStoreOpen: a required HOME-relative path cannot resolve because HOME
//     is unset, empty or relative; ErrDetails carries reason no_home. Nothing
//     was launched or written. Cursor protected-transcript refusal retains
//     ErrJsonlMissing instead.
//   - [ErrInvalidFlags]: instance_id is empty, or SendMode is neither
//     wait_turn nor steer_turn, or Delivery is neither busy_send nor typed;
//     nothing was read, written or launched.
//   - [ErrDeliveryMissing]: Claude has no delivery on the call or in its
//     recorded Template (none on record, absent or without delivery). State
//     busy_send or typed in that Template or on the call; with none on record,
//     on the call. Nothing is written or launched.
//   - [ErrDeliveryUnsupported]: Delivery (busy_send or typed) is supplied
//     for a non-Claude row; leave delivery off the call. Refused immediately
//     after reading the row, before delegation or any write or launch.
//   - ErrTemplateMalformed: a Claude resume read the Template on record (its
//     call states no Delivery Setting, or it switches to busy_send) and that
//     Template could not be parsed or fails a check, as for a spawn naming
//     it; nothing was written or launched. Fix the Template, or state
//     delivery on the call; a switch to busy_send still reads the Template
//     for its Agent Defaults.
//   - ErrTemplateUnreadable: likewise, the Template on record exists but
//     cannot be read (for example, because of its permissions); nothing was
//     written or launched. Fix the file and retry, or state delivery on the
//     call; a switch to busy_send still reads the Template for its Agent Defaults.
//   - ErrTemplateAgentMissing: likewise, the Template on record sets
//     agent_args but names no agent.
//   - ErrTemplateNameUnsafe: likewise, the recorded Template name contains
//     path-unsafe characters (only a hand-edited row can hold one).
//   - [ErrCantSend]: SendMode, ConfirmedDelivery or ConfirmFromTranscripts is
//     set and busy send would not cover the resumed Launch (a Claude
//     resume's Delivery Setting's coverage, so typed is never covered; with
//     no setting, the published conversation's recorded coverage, raised by
//     the row's agent kind): reason agent_not_covered, judged on the call's
//     values only; or SendMode is one the covered agent is not
//     offered: reason steer_unsupported ([CantSendDetails]); before every
//     other refusal below and before anything is written or launched.
//   - [ErrAgentCapabilityUnsupported]: the row's agent is pane-only and
//     cannot be resumed, or the Target does not support Resume From. Cursor
//     binds its protected transcript to one instance and life; Resume From
//     is not available for Codex Targets yet.
//   - [ErrResumeFromMismatch]: the rows' launch contexts differ.
//     [ResumeFromMismatchDetails] identifies the Source and differing parts.
//   - [ErrSpawnNotFound]: no row exists for the Target or named Source, or the Target was
//     removed during the resume (found by the move, or by the one re-read
//     after the pre-launch check found a left-over session; nothing
//     launched).
//   - [ErrSpawnNotResumable]: state is not ended or missing (a live Spawn
//     must be paused, or killed and then marked by find-missing, before it
//     can be resumed: follow the live-row sequence in kill's description); a
//     pending row is a launch in progress whose agent has not reported in.
//     If its launch was abandoned or failed, find-missing marks it missing
//     once the pending grace period has passed since its launch start; then
//     a row with a session id (typically a resume's launch) can be resumed,
//     and a row with none (typically a spawn's or reuse's launch), whose
//     resume would return ErrNoSessionId, is spawned again with the same id,
//     opting in to reuse (SpawnParams.ReuseFinished) and passing the row's
//     agent (SpawnParams.Agent, the row's recorded one), if get still shows
//     no session id, as its description says. For Claude, state delivery as
//     busy_send or typed in the Template or on the call. Cursor instead preserves the original
//     row and artifacts; fresh recovery follows cursorFreshRecovery, preserving
//     caller-known supported account/configuration intent or stopping for a human.
//     Nothing was written. Also a lost race: the row changed after resume examined it
//     (found by the move, or by the one re-read after the pre-launch check
//     found a left-over session), and nothing was written. For Resume From,
//     [NotResumableDetails] identifies a changed Source, an earlier Source
//     launch whose exit is unproven, or a covering runtime lacking support.
//   - [ErrSessionInUse]: another row in this store currently records the
//     session in a live raw state, pending included. SessionInUseDetails
//     identifies one holder. No row changed and no agent launched; keep both
//     rows and retry after the other row no longer records the session as live.
//   - [ErrNoSessionId]: the current session_id is empty, as when a launch
//     never reported its first SessionStart. To recover, spawn again with the
//     same id, opting in to reuse
//     (SpawnParams.ReuseFinished) and passing the row's agent (SpawnParams.Agent,
//     which get shows): a fresh conversation starts in the retained life.
//     Cursor instead preserves the original row/session/transcript/artifacts
//     and follows cursorFreshRecovery for a fresh unique instance with the
//     caller-known intended account/configuration, or stops for a human.
//     Older sessions remain listed
//     for inspection only; resume never chooses them. For Claude, state delivery
//     as busy_send or typed in the Template or on the call. An agent switch or
//     switch back starts a new life with no memory of the earlier one.
//   - [ErrPermissionsUnsupported]: a Codex or Cursor row has any per-call
//     Allow entry, after state and any Target session check but before saved
//     environment validation, transcript processing, tmux or pre-trust.
//     Nothing is written or launched; omitted or empty lists add no entries.
//   - ErrReservedEnvKey: the row's stored extra env sets HOME, or has an
//     invalid env-var key. Nothing is written or launched. Spawn the same id
//     with the reuse opt-in, the row's agent and extra env without that key.
//     For Claude, state delivery as busy_send or typed in the Template or on the call.
//     That starts a fresh conversation in the retained life. An absolute
//     CLAUDE_CONFIG_DIR gives Claude its own config; CODEX_HOME gives Codex
//     its own config (the error names the row's agent's variable). Cursor keeps
//     HOME unchanged, omits the refused key on a fresh unique instance, and
//     preserves the original row/session/transcript/artifacts. Explicit absolute
//     CURSOR_CONFIG_DIR/CURSOR_DATA_DIR select configuration/data with the
//     existing personal login; they do not isolate account credentials. Cursor
//     also refuses saved credential-profile selectors and invalid directory
//     selections before mutation; resume cannot change that saved environment.
//     Fresh recovery follows cursorFreshRecovery; credential intent must never
//     be discarded to retry personally, and unavailable intent requires a human.
//   - ErrCwdNotFound: the row's saved cwd does not exist, cannot be
//     checked, or is a directory agent-director's user cannot enter (no
//     search permission). Nothing is written or launched. Recreate the
//     directory at that path and resume again, or spawn the same id with the
//     reuse opt-in, the row's agent and an existing cwd, which starts a fresh
//     conversation in the retained life. For Claude, state delivery as busy_send
//     or typed on the call or in the applicable Template for either launch.
//     For a permission failure, make the
//     directory enterable by that user instead of recreating it. Cursor
//     instead follows cursorFreshRecovery.
//   - ErrCwdNotADirectory: the row's saved cwd is not a directory. Nothing is
//     written or launched; the way on is ErrCwdNotFound's.
//   - [ErrJsonlMissing]: the latest protected Cursor transcript is unavailable,
//     Claude's current-session paths fail unless ErrJsonlNeverWritten applies,
//     or a Codex row has no recorded path and has visible current-life history.
//     Claude tries the recorded path and its config-dir-aware recomputation;
//     Codex makes no stat attempt. Ordinary resume names each current-session
//     attempt and its source. Older sessions remain listed for inspection
//     only, even if their transcripts exist. Resume From also refuses an empty
//     Source transcript with ResumeFromDetails.Cause transcript_empty; see
//     docs/caller-contract.md#transcript-recovery for the check and its boundary.
//     For ordinary resume only,
//     to recover, spawn again with the
//     same id, opting in to reuse
//     (SpawnParams.ReuseFinished) and passing the row's agent (SpawnParams.Agent,
//     which get shows) to start a fresh conversation in the retained life;
//     For Claude, state delivery as busy_send or typed in the Template or on
//     the call. Resume never chooses an older session. An agent switch or switch back
//     starts a new life with no memory of the earlier one.
//   - [ErrJsonlNeverWritten]: the recorded path and visible history are empty,
//     and, for Claude, its recomputed current-session path fails its stat check.
//     To recover, spawn again with
//     the same id, opting in to reuse
//     (SpawnParams.ReuseFinished) and passing the row's agent (SpawnParams.Agent,
//     which get shows) for a fresh conversation in the retained life.
//     For Claude, state delivery as busy_send or typed in the Template or on the call.
//     Switching agents instead starts a new life with no memory of the
//     earlier one; switching back also starts a new life.
//   - ErrTmuxNotAvailable: ENVIRONMENT. At the pre-launch lookup, before
//     anything is written, this is not the tmux server the agent was launched
//     on, or the tmux binary cannot be run or the socket is not accessible to
//     this user; the socket's directory is unusable, also before anything is
//     written; or, at session creation or at the re-lookup after "duplicate
//     session", the binary cannot be run or the socket is not accessible (or,
//     at the re-lookup, this is not the agent's tmux server), followed by the
//     restore.
//   - [ErrTmuxSessionConflict]: CONFLICT, until a human looks (see
//     "Operator actions" in agent-director's docs/operator-actions.md). At the pre-launch
//     lookup, before anything is written and with no session touched, a
//     session holds the recorded name (another row's agent, another
//     agent-director store's agent, which must not be ended, or a session with
//     no valid instance id); a session is left over from an earlier life of
//     this row; the row's own session, or its agent process still running
//     with no session, is past the stopping window and the starting-session
//     bound ("this row's own id"); this id's own abandoned launch (a session
//     of an earlier launch of this id while the row's latest launch records
//     no session of its own) is past the starting-session bound; or tmux
//     holds conflicting labels. After
//     "duplicate session" at the create, the same cases for the session
//     holding the name (its own session judged with the ended_at read before
//     the move), followed by the restore.
//   - [ErrTmuxSessionCreate]: LAUNCH FAILURE. Session creation failed, a
//     created session could not be labelled, or the create answered
//     "duplicate session" and no session held the name when it was looked up
//     again, each followed by the restore. A name found held is never this
//     error.
//   - ErrTmuxUnresponsive: UNAVAILABLE, transient. At the pre-launch lookup,
//     before anything is written, the row's own session or agent appears to
//     still be stopping (the row ended less than the stopping window ago) or
//     still starting (younger than the starting-session bound), this id's
//     own abandoned launch appears to still be starting, tmux's answer
//     could not be read, or more than one session's name matches the recorded
//     name; retry later. After "duplicate session" at the create, the same
//     cases for the re-lookup and the session holding the name, followed by
//     the restore: retry later if the row was restored; if it could not be
//     restored, or changed after the move, do not retry until get shows the
//     row ended or missing; if it was removed, there is no row to resume,
//     and later a spawn of the id starts afresh; for Claude, state delivery
//     as busy_send or typed in the Template or on the call. Or the
//     session-creating call timed out or gave a reply that does not parse with a non-zero exit:
//     the session may have been created and the row stays pending; do not
//     retry until get shows the row ended or missing.
//
// Nondeterminism: none.
func (c *Client) Resume(params ResumeParams) (_ ResumeResult, err error) {
	defer func() { err = normalizeHomeError(err) }()
	if err := c.checkClosed(); err != nil {
		return ResumeResult{}, err
	}
	if params.InstanceID == "" {
		return ResumeResult{}, fmt.Errorf("%w: resume: instance_id is required", ErrInvalidFlags)
	}
	call := c.newResumeCall()
	return resumeImpl(c.st, c.tmuxClient, c.procChecker, c.cfg, c.st.StoreID(), c.now, c.logger, params, call)
}
