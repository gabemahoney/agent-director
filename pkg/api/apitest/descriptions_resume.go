package apitest

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// descriptions_resume.go holds the shared description helper's SR-1.4 cases
// for `resume`, including delegation, the launch-in-progress and lost-race
// refusals, the move's store error, the control-character id, and the
// restore's result that ends every resume launch error after a failed launch
// (SR-8.5), which reuse shares through ResumeRestore.Launch (SR-10.4). Resume
// reuses DescLaunchTimeout, DescSocketDir,
// DescSocketPermission, DescTmuxNotRun and DescSessionCreateFailed as they
// are, and DescUnlabelledSession with its Restore field. The pre-launch
// check's refusals (Epic 16) are in descriptions_resume_lookup.go, the
// overlay of its errors after "duplicate session" in
// descriptions_resume_held.go, and reuse's own cases in descriptions_reuse.go.

// DescResumeCannotServeProvider is the recipient's refusal to delegate again.
func DescResumeCannotServeProvider() DescCase {
	return DescCase{Name: "resume recipient cannot cover binding",
		exact: "resume: this runtime cannot serve the covered provider; nothing was written or launched"}
}

// DescResumeFromCodexGap states the current scope of Codex session adoption.
func DescResumeFromCodexGap() DescCase {
	return DescCase{Name: "Codex Resume From gap",
		exact: "ErrAgentCapabilityUnsupported: Resume From is not available for Codex Targets yet"}
}

// DescResumeFromCursorGap states why Cursor session adoption is unavailable.
func DescResumeFromCursorGap() DescCase {
	return DescCase{Name: "Cursor Resume From gap",
		exact: "ErrAgentCapabilityUnsupported: Resume From cannot adopt another row's protected Cursor transcript, which is bound to its instance and life"}
}

// DescResumeFromMismatch names only the differing launch context fields, in order.
func DescResumeFromMismatch(fields ...string) DescCase {
	return DescCase{Name: "ErrResumeFromMismatch",
		exact: "ErrResumeFromMismatch: source and target differ in " + strings.Join(fields, ", ")}
}

// DescResumeFromTranscriptEmpty pins the empty Source refusal and its recovery.
// Tests of this description must use this case with AssertDescription.
func DescResumeFromTranscriptEmpty() DescCase {
	return DescCase{Name: "empty Source transcript",
		exact: "ErrJsonlMissing: the Source's current transcript is empty; nothing was written. Resume the Target without resume_from to continue its own session, or name another Source."}
}

// DescResumeInvalidFrom is the private recipient's malformed selector refusal.
func DescResumeInvalidFrom() DescCase {
	return DescCase{Name: "invalid delegated resume_from", exact: "resume delegation: invalid resume_from parameter"}
}

// DescResumeStoreMismatch is the guard against opening a different store.
func DescResumeStoreMismatch() DescCase {
	return DescCase{Name: "resume recipient store mismatch",
		exact: "resume delegation: store identity mismatch; nothing was written or launched"}
}

// DescResumeFromUnsupported is the selected covering runtime's capability refusal.
func DescResumeFromUnsupported(provider string) DescCase {
	return DescCase{Name: "covering_version_lacks_resume_from",
		exact: "ErrSpawnNotResumable: the covering runtime for " + provider + " cannot accept resume_from. Retry the same Resume From call when the covering runtime supports it."}
}

const noResumeDelegate = "resume delegation: no delegate started: "

// DescResumeNoDelegateStarted covers failures before an actual resume dispatch.
func DescResumeNoDelegateStarted() DescCase {
	return DescCase{Name: "resume delegate did not start", prefix: noResumeDelegate, MustNot: []string{"unknown"}}
}

// DescResumeDelegationHome allows the public store-open error to wrap the cause.
func DescResumeDelegationHome() DescCase {
	return DescCase{Name: "resume delegation without HOME", Require: []string{noResumeDelegate + "resolve home:"}}
}

// DescResumeDelegationDiscovery distinguishes an unreadable inventory from no coverage.
func DescResumeDelegationDiscovery() DescCase {
	return DescCase{Name: "resume discovery failed", prefix: noResumeDelegate + "read installed versions: "}
}

// DescResumeState checks the local refusal for a row still in the given state.
func DescResumeState(state string) DescCase {
	return DescCase{Name: "resume state refusal", Require: []string{"state=" + state}}
}

// DescResumeDeliveryUnsupported checks the recovery for a non-Claude call.
func DescResumeDeliveryUnsupported() DescCase {
	return DescCase{Name: "resume delivery unsupported",
		Require: []string{"delivery (busy_send or typed) from the call requires Claude; leave delivery off the call"}}
}

// DescResumeOutcomeUnknown is the caller's only safe recovery after a lost reply.
func DescResumeOutcomeUnknown() DescCase {
	return DescCase{Name: "unknown delegated resume outcome",
		exact: "delegated resume outcome is unknown; a Launch may have been created; check the agent with get before taking further action"}
}

// RestoreOutcome is what a resume's or reuse's one restore attempt after a
// failed launch did (SR-8.5, SR-10.4). RestoreNone (the zero value) means the
// launch was neither.
type RestoreOutcome int

// The restore outcomes a resume or reuse launch error states.
const (
	RestoreNone       RestoreOutcome = iota
	RestoreApplied                   // the row is back in its prior state
	RestoreRowChanged                // another write changed the row; nothing written
	RestoreRowRemoved                // the row was removed; nothing written
	RestoreStoreError                // the restore write failed; the row stays pending
)

// ResumeRestore is the restore's result as a resume or reuse launch error
// states it: the outcome; for RestoreApplied, the prior state the row went
// back to ("ended" or "missing"); and Launch, the write that began the launch,
// which the changed and removed sentences name (LaunchResume, the zero value,
// or LaunchReuse; descriptions_reuse.go).
type ResumeRestore struct {
	Outcome    RestoreOutcome
	PriorState string
	Launch     LaunchKind
}

// restoredToPrior is the applied restore's row sentence before its prior
// state.
const restoredToPrior = "the row was restored to its prior state"

// restorePhrase is the row sentence each restore outcome gives; the changed
// and removed sentences name r.Launch's write.
func (r ResumeRestore) restorePhrase() string {
	switch r.Outcome {
	case RestoreApplied:
		return restoredToPrior + ", " + r.PriorState
	case RestoreRowChanged:
		return "the row changed after " + r.Launch.write() + " and was left as it is"
	case RestoreRowRemoved:
		return "the row was removed after " + r.Launch.write() + ", so nothing was restored"
	case RestoreStoreError:
		return "the row could not be restored and stays pending"
	}
	panic("apitest: ResumeRestore with no outcome")
}

// otherRestorePhrases are the row sentences of the restore results other
// than r: the other outcomes' and, for RestoreApplied, the other prior
// state's; for a launch other than resume's, also resume's write
// (LaunchKind.otherWrites).
func (r ResumeRestore) otherRestorePhrases() []string {
	out := r.Launch.otherWrites()
	for _, o := range []RestoreOutcome{RestoreApplied, RestoreRowChanged, RestoreRowRemoved, RestoreStoreError} {
		if o != r.Outcome && o != RestoreApplied {
			out = append(out, ResumeRestore{Outcome: o, Launch: r.Launch}.restorePhrase())
		}
	}
	if r.Outcome != RestoreApplied {
		return append(out, restoredToPrior)
	}
	for _, s := range []string{"ended", "missing"} {
		if s != r.PriorState {
			out = append(out, restoredToPrior+", "+s)
		}
	}
	return out
}

// AfterResumeRestore returns c also requiring the restore's result r as the
// description's row sentence (SR-1.4, SR-8.5, SR-10.4), in place of a plain
// spawn's "the row stays pending", which it must not say. Use it on the case
// of a resume or reuse (r.Launch) launch error that follows a restore
// (DescSocketPermission,
// DescTmuxNotRun, DescSessionCreateFailed; DescUnlabelledSession applies it
// through its Restore field).
func (c DescCase) AfterResumeRestore(r ResumeRestore) DescCase {
	c.Require = append(append([]string(nil), c.Require...), r.restorePhrase())
	c.MustNot = append(append(append([]string(nil), c.MustNot...), rowStaysPending), r.Launch.otherWrites()...)
	return c
}

// LaunchInProgress parameterises DescResumeLaunchInProgress: the pending
// row's instance id, its launch start (the zero time: no launch start is
// recorded) and NoSessionID, set when the row has no session id (typically a
// spawn's or reuse's launch, b.uey).
type LaunchInProgress struct {
	InstanceID  string
	LaunchStart time.Time
	NoSessionID bool
	Agent       string // the row's agent, named by the step with NoSessionID (claude when empty)
}

// launchBegan and noLaunchStart are the launch-in-progress refusal's two
// forms of the launch start (SR-1.4). afterGrace ends the find-missing
// sentence; noSessionStep follows it for a row with no session id (typically
// a spawn's or reuse's launch), whose resume once missing is ErrNoSessionId:
// once find-missing marks the row missing, if get still shows no session id, a
// spawn of the id with the reuse opt-in in its one spelling (b.uey, b.c4u);
// "nothing was written" closes either. The spawn names the row's recorded
// agent (SR-4.4, P-66): reuseSpawn.
const (
	launchBegan   = "a launch of this row began at "
	noLaunchStart = "no launch start is recorded"
	afterGrace    = "since its launch start; "
)

func noSessionStep(agent string) string {
	return "the row has no session id, so there is no conversation to resume: once a shared check marks it missing, if get still shows no session id, spawn the id again with " + reuseSpawn(agent)
}

// DescResumeLaunchInProgress is ErrSpawnNotResumable for a resume of a
// pending row (SR-8.4): the instance id; when the launch began, as RFC3339
// UTC exactly as get shows launch_started_at, or that no launch start is
// recorded; that its agent has not reported in; that resume applies only to
// an ended or missing row; that the row becomes live if the agent reports in;
// that find-missing marks it missing after the pending grace period; with
// NoSessionID, that the step after that, if get still shows no session id, is
// a spawn of the id with the reuse opt-in and the row's agent (b.uey, SR-4.4;
// p.Agent, claude when empty); that nothing was written.
// Without NoSessionID it must not name a session id, the reuse opt-in or a
// spawn. It must not say the refusal ends when the agent reports in, nor
// "dead" or "gone" (naming find-missing is allowed).
func DescResumeLaunchInProgress(p LaunchInProgress) DescCase {
	req := []string{p.InstanceID}
	mustNot := []string{
		"dead", "gone", "retry", "try again", "then resume", "resume succeeds",
		"resume will succeed", "resume can", "until the agent reports in",
		"until its agent reports in",
	}
	if p.LaunchStart.IsZero() {
		req = append(req, noLaunchStart)
		mustNot = append(mustNot, strings.TrimSpace(launchBegan))
	} else {
		req = append(req, launchBegan+p.LaunchStart.UTC().Format(time.RFC3339Nano))
		mustNot = append(mustNot, noLaunchStart)
	}
	req = append(req,
		"its agent has not reported in",
		"resume applies only to an ended or missing row",
		"if the agent reports in, the row becomes live",
		"if the launch was abandoned or failed",
		"find-missing marks the row missing once the pending grace period has passed since its launch start",
		"nothing was written",
	)
	if p.NoSessionID {
		req = append(req, afterGrace+noSessionStep(p.Agent)+"; nothing was written")
	} else {
		req = append(req, afterGrace+"nothing was written")
		mustNot = append(mustNot, "session id", "reuse opt-in", reuseOptInName, "spawn the id")
	}
	return DescCase{Name: "ErrSpawnNotResumable, launch in progress", Require: req, MustNot: mustNot}
}

// DescResumeLostRace is ErrSpawnNotResumable for a resume whose move to
// pending found the row changed since resume examined it (SR-8.3).
func DescResumeLostRace() DescCase {
	return DescCase{
		Name:    "ErrSpawnNotResumable, lost race",
		Require: []string{"the row changed after resume examined it and nothing was written"},
	}
}

// DescResumeMoveStoreError is ErrInternal for a store error on resume's move
// to pending (SR-8.3, SR-5.8).
func DescResumeMoveStoreError() DescCase {
	return DescCase{
		Name:    "ErrInternal, resume move store error",
		Require: []string{"recording the launch failed and nothing was launched"},
	}
}

// DescResumeInstanceIDControlChar is ErrInternal for a resume of a row whose
// instance id contains a control character (SR-3.13): its session cannot be
// labelled, removing the row is a human's decision (with the "Operator
// actions" pointer), and no tmux call was made and nothing was written. The
// description never carries the id, raw or escaped.
func DescResumeInstanceIDControlChar(id string) DescCase {
	return DescCase{
		Name: "ErrInternal, resume of a control-character instance id",
		Require: []string{
			"the instance id contains a control character, so its session cannot be labelled",
			"removing the row is a human's decision",
			"no tmux call was made and nothing was written",
		},
		Forbid: []string{id, strings.Trim(strconv.Quote(id), `"`)},
	}.PointsToOperatorActions()
}

// TranscriptAttempt is one expected resume pre-flight candidate and its stat error.
type TranscriptAttempt struct {
	Source string
	Path   string
	Err    error
}

func transcriptAttempts(attempts []TranscriptAttempt) string {
	if len(attempts) == 0 {
		return "no transcript path is recorded for the current session"
	}
	parts := make([]string, 0, len(attempts))
	for _, attempt := range attempts {
		parts = append(parts, fmt.Sprintf("%s %s (%v)", attempt.Source, attempt.Path, attempt.Err))
	}
	return strings.Join(parts, "; ")
}

// DescResumeTranscriptMissing pins b.erq's retained Claude/Codex refusal in full.
// Tests of this refusal's description must use this case with AssertDescription instead of local string checks.
func DescResumeTranscriptMissing(attempts ...TranscriptAttempt) DescCase {
	return DescCase{
		Name:  "ErrJsonlMissing, current-session transcript unavailable",
		exact: "ErrJsonlMissing: " + transcriptAttempts(attempts),
	}
}

// DescResumeTranscriptNeverWritten pins b.erq's empty-path/no-history refusal in full.
// Tests of this refusal's description must use this case with AssertDescription instead of local string checks.
func DescResumeTranscriptNeverWritten(instanceID, sessionID string, attempts ...TranscriptAttempt) DescCase {
	return DescCase{
		Name:  "ErrJsonlNeverWritten, no visible transcript history",
		exact: fmt.Sprintf("ErrJsonlNeverWritten: spawn %s session %s has produced no transcript on disk (tried %s)", instanceID, sessionID, transcriptAttempts(attempts)),
	}
}

// DescResumeCursorTranscriptMissing pins b.erq's protected-transcript refusal,
// including its recovery advice, independently of production error constants.
// Tests of this refusal's description must use this case with AssertDescription instead of local string checks.
func DescResumeCursorTranscriptMissing() DescCase {
	return DescCase{
		Name:         "ErrJsonlMissing, protected Cursor transcript unavailable",
		exact:        `ErrJsonlMissing: latest protected Cursor transcript unavailable; preserve the original row, session, transcript and saved artifacts; reconcile any surviving launch before starting another: use agent-director get --instance-id <id> and, while the row is live, follow agent-director kill --instance-id <id> and its live-row advice; missing state or a finished-row kill no-op is not proof of exit; if public operations cannot resolve survivors, STOP and ask a human to follow ` + OperatorActionsDoc + `#inspect-and-end-a-session-by-hand before any fresh launch; only if the intended account and configuration can be preserved, from the intended project directory run agent-director spawn --agent cursor --cwd "$PWD" for a fresh conversation with an automatically generated unique instance_id; before running, add caller-known supported extra_env (CLI: repeat --extra-env KEY=VALUE) or --template NAME carrying that intent, keeping HOME unchanged; no selection is valid only for intended personal login without custom configuration/data; directories do not isolate account credentials; if intent is unavailable or reconstructing it requires protected data, STOP and ask a human; do not read or edit the protected saved environment or drop credential intent to retry personally`,
		exactCommand: "agent-director kill --instance-id <id>",
	}.PointsToOperatorActions()
}
