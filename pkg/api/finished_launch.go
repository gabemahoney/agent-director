package api

import (
	"context"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/internal/trail"
)

// This file holds what the two launches onto a row examined as finished share
// once the write that begins the launch has applied (resume's move to
// pending, SR-8.5; reuse's reset, SR-10.4): the create outcome's mapping, the
// restore after a failed launch with its row sentences, and the path after
// "duplicate session". The verb's own values (finishedLaunchVerb) are the
// only difference; each verb builds a finishedLaunch per call
// (resumeDeps.launchOnto, reuseDeps.launchOnto).

// finishedLaunchVerb is what differs between resume's and reuse's launch in
// the code they share. pkg/api declares the two values only here.
type finishedLaunchVerb struct {
	// Verb is the verb word: the launch-timeout description's verb, the
	// restore WARN line's prefix and the ad.provenance.disagree verb.
	Verb string
	// Source is the trail source of every record the launch writes.
	Source string
	// RestoredEvent is the trail event of each restore attempt.
	RestoredEvent string
	// NameHeldLaunch is ad.launch.name_held's launch value.
	NameHeldLaunch string
	// LaunchWrite names the write that began the launch in the restore's
	// changed and absent sentences (restoreResultOf).
	LaunchWrite string
	// TimeoutConsequence is the launch-timeout description's row sentence
	// (spawn.LaunchTimeoutError): what the write left, since the row stays
	// pending.
	TimeoutConsequence string
	// RemovedRetry is the retry sentence of an ErrTmuxUnresponsive after
	// "duplicate session" when the restore found the row removed
	// (restoreResultOf; b.gu6): what a retry of the verb meets with no row.
	RemovedRetry string
}

// resumeLaunchVerb is resume's (SR-8.5, SR-14): verb resume, source
// ad_resume, ad.resume.restored, launch resume, "resume moved it to
// pending", "the row stays pending" on a timeout, and resumeRemovedRetry
// after "duplicate session" once the row was removed.
var resumeLaunchVerb = finishedLaunchVerb{
	Verb:               "resume",
	Source:             nameHeldSourceResume,
	RestoredEvent:      resumeRestoredEvent,
	NameHeldLaunch:     nameHeldLaunchResume,
	LaunchWrite:        "resume moved it to pending",
	TimeoutConsequence: spawn.RowStaysPending,
	RemovedRetry:       resumeRemovedRetry,
}

// reuseLaunchVerb is reuse's (SR-10.4, SR-10.6, SR-14): verb spawn, source
// ad_spawn, ad.spawn.reuse_restored, launch reuse, "this spawn reset it",
// reuseRowResetStaysPending on a timeout, and "retry later" after
// "duplicate session" once the row was removed, since the opted-in retry
// then inserts the id afresh.
var reuseLaunchVerb = finishedLaunchVerb{
	Verb:               "spawn",
	Source:             nameHeldSourceSpawn,
	RestoredEvent:      reuseRestoredEvent,
	NameHeldLaunch:     nameHeldLaunchReuse,
	LaunchWrite:        "this spawn reset it",
	TimeoutConsequence: reuseRowResetStaysPending,
	RemovedRetry:       retryLater,
}

// launchOwnerReleaser is the optional write that ends a launch's hold on its
// pending row when the launch ends without its identity write (b.kdf;
// spawn.ReleaseLaunchOwner). It is not part of ResumeStore or reuseStore:
// resume and reuse find it by a type assertion on the store they are given
// (ownerReleaser), as resume finds resumeIdentityWriter. *store.Store
// satisfies it; a store without it ends no hold, and a wrapper must forward
// ReleaseLaunchOwner for the release to happen.
type launchOwnerReleaser = spawn.LaunchOwnerReleaser

// busySendLaunchWriter is the permanent core's creation-outcome writer.
// Labelled creation publishes inside the identity write; the successful
// lost-reply path needs explicit publication. Test/wrapper stores that stage
// candidates must forward these methods as well as RecordLaunchIdentity.
type busySendLaunchWriter interface {
	PublishBusySendLaunch(instanceID string, version int64, token string) (CondResult, error)
	MarkBusySendLaunchUncertain(instanceID, token string) error
}

var _ busySendLaunchWriter = (*store.Store)(nil)

func busySendWriter(s any) busySendLaunchWriter {
	w, _ := s.(busySendLaunchWriter)
	return w
}

// Compile-time assertion that *store.Store provides the optional release, so
// the production wiring ends every launch's hold.
var _ launchOwnerReleaser = (*store.Store)(nil)

// ownerReleaser returns s as the launch's releaser when the launch recorded
// an owner and s provides the release (launchOwnerReleaser), and nil
// otherwise: a launch that recorded no owner holds nothing to release.
func ownerReleaser(s any, owner LaunchOwner) launchOwnerReleaser {
	if owner.PID <= 0 {
		return nil
	}
	r, _ := s.(launchOwnerReleaser)
	return r
}

// resumeRemovedRetry is resume's RemovedRetry (b.gu6): a retried resume finds
// no row (ErrSpawnNotFound), so in place of "retry later" it says what is
// left: no row to resume, and later a spawn of the id starts afresh. "later"
// because the condition behind the ErrTmuxUnresponsive (a session still
// stopping, an unanswered re-lookup) may persist, and an immediate spawn
// could meet it as a name conflict.
const resumeRemovedRetry = "there is no row left to resume; later, a spawn of the id starts afresh; for Claude, state delivery as busy_send or typed in the Template or on the call"

// finishedLaunch is one launch onto a row examined as finished, after the
// write that began it applied and the create returned: the verb's values;
// the tmux client (its lookup, for the re-lookup after "duplicate session"),
// start-time reader, configuration, this store's id, clock, logger (never
// nil) and caller identity; the identity write (nil makes none); the release
// of the launch's hold (nil when the launch recorded no owner or the store
// provides no release, b.kdf); the restore write, which writes the prior life
// back on the row at version (nil error and CondApplied when it applied);
// row, the row as examined
// before the write and never re-read (its instance id, recorded name, state,
// ended_at, pid and session-id presence, launch token and recorded server
// identity); the ad.provenance.disagree reasons the pre-launch lookup already
// wrote; and version, the row_version the write produced, on which the
// identity write is conditional.
type finishedLaunch struct {
	v               finishedLaunchVerb
	t               tmux.LookupClient
	pc              ProcChecker
	cfg             config.Config
	storeID         string
	now             func() time.Time
	lg              *log.Logger
	who             caller
	identity        spawn.IdentityWriter
	busySend        busySendLaunchWriter
	release         launchOwnerReleaser
	restoreWrite    func() (CondResult, error)
	row             Spawn
	disagreeWritten []string
	version         int64
}

// outcome maps the launch's create-and-label outcome out, for the create
// request req, to the verb's error, nil on success (SR-8.5, SR-10.4), the one
// place this mapping lives (SR-1.8), using internal/spawn's shared
// description builders:
//
//   - a labelled session: the identity write (spawn.RecordLaunchIdentity, when
//     l.identity is set) with l.version and req's token, publishing atomically
//     when applied; otherwise try explicit publication by token. Success even
//     if identity/publication cannot be recorded; write errors only log;
//   - a lost reply: no identity write; try explicit publication when available.
//     Success for every agent regardless of publication's result or coverage;
//     publication failure/non-application retains uncertainty without restoration
//     or retrying creation, and write errors only log;
//   - a timeout, or a non-zero-exit unparseable reply: ErrTmuxUnresponsive
//     with the launch-timeout description and the verb's TimeoutConsequence,
//     the row staying pending;
//   - "duplicate session": heldName (one re-lookup, the restore, the
//     classified error, one ad.launch.name_held);
//   - every other outcome: the restore (l.restore), then the launch error
//     carrying the restore's row sentence: ErrTmuxNotAvailable for tmux
//     unavailable, ErrTmuxSessionCreate for a session that could not be
//     labelled (after its kill by id, or saying it may still run) and for any
//     other launch failure.
//
// Timeouts, labelled creation without an applied identity write and lost-reply
// publication failures/non-applications attempt guarded candidate uncertainty
// recording; recording errors only log. A launch that ends with no identity
// write applied and no restore applied
// (a lost reply, a timeout, an identity write that did not apply or failed,
// or a restore that did not apply) ends its hold on the row with a release
// (releaseOwner, b.kdf), which retries a failure a bounded number of times
// and then only logs.
//
// The create/restore error mappings match exactly one catalogued sentinel
// (SR-1.5), with local HOME causes named at the public API boundary.
// Post-create publication errors do not change caller success.
func (l finishedLaunch) outcome(out spawn.CreateOutcome, req spawn.CreateRequest) error {
	switch out.Kind {
	case spawn.CreateLabelled:
		if l.identity == nil || !spawn.RecordLaunchIdentity(l.identity, l.pc, l.lg, req.InstanceID, l.version, req.Token, out.Reply) {
			// The successful labelled create is independent of the identity
			// guard: another write may have advanced only the row version.
			// Resolve that success by token without replacing newer identity.
			if l.busySend != nil {
				if _, err := l.busySend.PublishBusySendLaunch(req.InstanceID, l.version, req.Token); err != nil {
					l.lg.Printf("WARN: %s: publishing created Launch for instance %s failed: %v", l.v.Verb, req.InstanceID, err)
				}
			}
			l.markUncertain(req.Token)
			l.releaseOwner(req.Token)
		}
		return nil
	case spawn.CreateLostReply:
		if l.busySend != nil {
			res, err := l.busySend.PublishBusySendLaunch(req.InstanceID, l.version, req.Token)
			if err != nil || res != CondApplied {
				l.markUncertain(req.Token)
				if err != nil {
					l.lg.Printf("WARN: %s: publishing created Launch for instance %s failed: %v", l.v.Verb, req.InstanceID, err)
				}
			}
		}
		l.releaseOwner(req.Token)
		return nil
	case spawn.CreateUnresponsive:
		l.markUncertain(req.Token)
		l.releaseOwner(req.Token)
		return spawn.LaunchTimeoutError(out.Cause, l.v.Verb, req.InstanceID, l.v.TimeoutConsequence)
	case spawn.CreateDuplicate:
		return l.heldName(req)
	}

	_, err := l.restore(req.Token, func(restored restoreResult) error {
		switch out.Kind {
		case spawn.CreateUnavailable:
			return spawn.TmuxUnavailableError(out.Cause, req.Socket, restored.Sentence)
		case spawn.CreateUnlabelledEnded, spawn.CreateUnlabelledRunning:
			return spawn.UnlabelledSessionError(out, req.Name, restored.Sentence)
		}
		// CreateFailed.
		if out.PreparationErr != nil {
			return fmt.Errorf("%s: %w; %s", l.v.Verb, out.PreparationErr, restored.Sentence)
		}
		return spawn.CreateFailedError(out.Cause, req.Name, restored.Sentence)
	})
	return err
}

func (l finishedLaunch) markUncertain(token string) {
	if l.busySend != nil {
		if err := l.busySend.MarkBusySendLaunchUncertain(l.row.InstanceID, token); err != nil {
			l.lg.Printf("WARN: %s: recording uncertain creation for instance %s failed: %v", l.v.Verb, l.row.InstanceID, err)
		}
	}
}

// The restore's row sentences (SR-1.4, SR-8.5, SR-10.4): every launch error
// resume or reuse returns after its restore attempt carries exactly one of
// them, and restoreResultOf is the one place that picks it and the one place
// pkg/api declares the wording. The changed and absent sentences name the
// write that began the launch (finishedLaunchVerb.LaunchWrite).
const (
	// restoreSentenceApplied: the restore applied; the prior state follows.
	restoreSentenceApplied = "the row was restored to its prior state, "
	// restoreSentenceStaysPending: the restore failed with a store error.
	restoreSentenceStaysPending = "the row could not be restored and stays pending"
)

// restoreResult is one restore attempt's result as the verb reports it:
// Sentence, the row sentence of the launch error; Retry, the retry sentence
// that follows it in an ErrTmuxUnresponsive after "duplicate session"
// (heldName; b.gu6); RowResult, the ad.launch.name_held row_result and the
// re-lookup's ad.provenance.disagree action (SR-14: nameHeldRowRestored,
// nameHeldRowLeftChanged or nameHeldRowStillPending); and StoreErr, the
// restore's store error (nil unless the write failed).
type restoreResult struct {
	Sentence  string
	Retry     string
	RowResult string
	StoreErr  error
}

// restoreResultOf maps the restore's outcome (res and its store error rerr,
// as the restore write returned them) to its restoreResult for verb v, the
// one mapping of the restore's result (SR-1.4, SR-8.5, SR-10.4, SR-14):
// applied gives restoreSentenceApplied with priorState, "retry later" and
// restored; changed gives "the row changed after <launchWrite> and was left
// as it is" and absent "the row was removed after <launchWrite>, so nothing
// was restored", both left_changed; a store error gives
// restoreSentenceStaysPending, still_pending and the error. launchWrite is
// v.LaunchWrite, the write that began the launch ("resume moved it to
// pending", "this spawn reset it"). The retry sentence follows the result
// (b.gu6): a row that stays pending, or changed after the write, may still be
// pending, and a retry is refused (resume's launch in progress, reuse's
// collision) until get shows it ended or missing, so both give the
// launch-timeout rule (spawn.LaunchRetryRule); a removed row gives
// v.RemovedRetry. It makes no call, writes nothing and logs nothing.
func restoreResultOf(res CondResult, rerr error, priorState string, v finishedLaunchVerb) restoreResult {
	switch {
	case rerr != nil:
		return restoreResult{Sentence: restoreSentenceStaysPending, Retry: spawn.LaunchRetryRule, RowResult: nameHeldRowStillPending, StoreErr: rerr}
	case res == CondApplied:
		return restoreResult{Sentence: restoreSentenceApplied + priorState, Retry: retryLater, RowResult: nameHeldRowRestored}
	case res == CondAbsent:
		return restoreResult{Sentence: "the row was removed after " + v.LaunchWrite + ", so nothing was restored", Retry: v.RemovedRetry, RowResult: nameHeldRowLeftChanged}
	}
	return restoreResult{Sentence: "the row changed after " + v.LaunchWrite + " and was left as it is", Retry: spawn.LaunchRetryRule, RowResult: nameHeldRowLeftChanged}
}

// restore makes the one restore attempt after a failed launch (SR-8.5,
// SR-10.4): l.restoreWrite, conditional on the row being pending at the
// version the write produced. It returns the launch error launchErr builds
// from the restore's result (restoreResultOf), whose row sentence says the
// row was restored to the prior state; left as it is because the row changed
// or was removed (nothing written); or, on a store error, that the row could
// not be restored and stays pending, with one WARN line on the client logger
// naming the verb and the instance id (no token, label or environment
// value). A restore that did not apply then ends the launch's hold on the
// row, the launch with token (releaseOwner, b.kdf). It then emits the verb's
// restore event (ad.resume.restored or ad.spawn.reuse_restored:
// instance_id, applied, launch_error named through errorName,
// restore_error, source), fail-open, and returns the restore's result too,
// for a trail record that follows it (ad.launch.name_held after "duplicate
// session").
func (l finishedLaunch) restore(token string, launchErr func(restored restoreResult) error) (restoreResult, error) {
	id := l.row.InstanceID
	res, rerr := l.restoreWrite()
	if rerr != nil {
		l.lg.Printf("WARN: %s: restoring instance %s to its prior state after a failed launch failed: %v", l.v.Verb, id, rerr)
	}
	if rerr != nil || res != CondApplied {
		l.markUncertain(token)
		l.releaseOwner(token)
	}
	restored := restoreResultOf(res, rerr, l.row.State, l.v)
	err := launchErr(restored)

	var restoreError any
	if rerr != nil {
		restoreError = rerr.Error()
	}
	_ = trail.Emit(context.Background(), l.v.RestoredEvent, map[string]any{
		"instance_id":   id,
		"applied":       rerr == nil && res == CondApplied,
		"launch_error":  errorName(normalizeHomeError(err)),
		"restore_error": restoreError,
		"source":        l.v.Source,
	})
	return restored, err
}

// heldName is the path after "duplicate session" (SR-8.5, SR-10.4, SR-1.4,
// SR-3.10, SR-4.2, SR-13.2 path (ii), SR-14, SR-3.16). req is the create's
// request: its name is the name the create asked for (resume's recorded
// name, reuse's requested name) and its socket the launch socket. In this
// order it:
//
//  1. makes exactly one tmux.Lookup on the launch socket for the row as
//     examined (rowLaunch over its instance id, its earlier launch token and
//     recorded server identity, this store's id, never the new launch's
//     token), with req's name as the holder name, then reads the clock once.
//     The write that began the launch cleared the row's identity columns, so
//     nothing is re-read. Any adoption the result offers is ignored, and no
//     agent process is read;
//  2. restores the row (restore, with its WARN line on a store error and its
//     restore event, whose launch_error names the error below);
//  3. builds the error with heldNameOutcome, judged against the examined row
//     (heldExaminedRow: req's name to quote, the examined ended_at, pid and
//     session-id presence, whether its latest launch recorded a session, the
//     configured bound and window, the clock reading of step 1), with the
//     restore's sentence as the row sentence and the restore's retry
//     sentence (restoreResult.Retry) as the retry sentence of every
//     ErrTmuxUnresponsive (an unanswered re-lookup, an ambiguous holder, the
//     row's own session still stopping or starting, this id's own abandoned
//     launch still starting; none for a vanished holder, heldRetrySentences).
//     It ends with "retry
//     later", as the pre-launch refusals do (SR-18.1), only when the
//     restore applied; when the row stays pending or changed, with the
//     launch-timeout rule, since a retry is refused until get shows the row
//     ended or missing; when the row was removed, with the verb's
//     RemovedRetry (b.gu6);
//  4. writes the re-lookup's ad.provenance.disagree records (emitDisagree,
//     action the restore's row result), name_changed compared against the
//     recorded name, skipping every reason the pre-launch lookup already
//     wrote (l.disagreeWritten), so each is written at most once per call,
//     each naming the session it is about (name_changed the row's own Ours
//     session, every other reason the name's holder, else the Ours session);
//     then exactly one ad.launch.name_held (the verb's source and launch,
//     req's name, the launch socket, this store's id, the holder facts, the
//     re-lookup's token, the error, the restore's row result and store error,
//     and the caller identity). Both are fail-open.
//
// The path adds only the one lookup to the create (lookup, create,
// re-lookup); it never labels, kills, captures or sends to the holding
// session. It always returns an error; only a holder that vanished before
// the re-lookup gives tmux.ErrTmuxSessionCreate.
func (l finishedLaunch) heldName(req spawn.CreateRequest) error {
	res := tmux.Lookup(l.t, l.pc, rowLaunch(req.InstanceID, l.row.Identity, l.storeID, req.Socket), req.Name)
	examined := heldExaminedRow{
		startingSessionRow: preLaunchRowOf(l.row, req.Name, req.Socket).startingSessionRow,
		Limits:             startingSessionLimitsOf(l.cfg.Tmux),
		Now:                l.now(),
	}

	var holder heldNameHolder
	restored, err := l.restore(req.Token, func(r restoreResult) error {
		var herr error
		holder, herr = heldNameOutcome(res, req.InstanceID, req.Name, req.Socket, r.Sentence, heldRetrySentences{Unanswered: r.Retry}, &examined)
		return herr
	})

	// Each record names the session it is about (SR-14): name_changed, which
	// only an Ours verdict yields, the row's own session; every other reason
	// the name's holder, else the Ours session. name_changed is the last of
	// the emitter's order, so writing it second keeps that order.
	facts := lookupTrailFacts(res, l.row.TmuxSessionName)
	facts.Reasons = slices.DeleteFunc(facts.Reasons, func(reason string) bool {
		return slices.Contains(l.disagreeWritten, reason)
	})
	renamed := slices.Contains(facts.Reasons, tmux.ReasonNameChanged)
	facts.Reasons = slices.DeleteFunc(facts.Reasons, func(reason string) bool {
		return reason == tmux.ReasonNameChanged
	})
	switch {
	case res.Holder != nil:
		facts.SessionID = res.Holder.ID
	case res.Verdict == tmux.Ours:
		facts.SessionID = res.Session.ID
	}
	l.emitDisagree(req.Socket, restored.RowResult, facts)
	if renamed {
		facts.SessionID = res.Session.ID
		facts.Reasons = []string{tmux.ReasonNameChanged}
		l.emitDisagree(req.Socket, restored.RowResult, facts)
	}
	emitNameHeld(nameHeld{
		Source:        l.v.Source,
		Launch:        l.v.NameHeldLaunch,
		InstanceID:    req.InstanceID,
		Name:          req.Name,
		Socket:        req.Socket,
		StoreID:       l.storeID,
		Holder:        holder,
		LookupOutcome: res.Token(),
		Err:           err,
		RowResult:     restored.RowResult,
		StoreError:    restored.StoreErr,
		Caller:        l.who,
	})
	return err
}

// releaseOwner ends the hold of the launch with token on the row
// (spawn.ReleaseLaunchOwner through l.release, b.kdf), when the launch
// recorded an owner and the store provides the release; otherwise it does
// nothing. A store error is retried a bounded number of times
// (spawn.ReleaseLaunchOwner), then logs one WARN line on l.lg.
func (l finishedLaunch) releaseOwner(token string) {
	if l.release != nil {
		spawn.ReleaseLaunchOwner(l.release, l.lg, l.row.InstanceID, token)
	}
}

// emitDisagree writes one of the launch's lookups' ad.provenance.disagree
// records (emitFinishedRowDisagree) for l's verb and examined row.
func (l finishedLaunch) emitDisagree(socket, action string, pre preLaunchDecision) {
	emitFinishedRowDisagree(l.v, l.row, socket, l.who, action, pre)
}

// emitFinishedRowDisagree writes one lookup's ad.provenance.disagree records
// for a launch onto row, examined as finished, through the shared emitter
// (emitLookupDisagree; SR-14, SR-3.16), one per distinct reason in
// pre.Reasons and none in the normal case: the verb and source of v, the
// row's instance id and recorded name (never a requested one), the lookup's
// socket, the session concerned, the server value, the verdict token, action
// and the caller identity who. The pre-launch lookup's records (action
// refused, or proceeded to the launch) are written right after its decision,
// before any write, so no trail write falls between the write that begins
// the launch and the create (SR-8.3, SR-13.4); the re-lookup's after
// "duplicate session" follow the restore, with its row result as action
// (heldName). Fail-open.
func emitFinishedRowDisagree(v finishedLaunchVerb, row Spawn, socket string, who caller, action string, pre preLaunchDecision) {
	emitLookupDisagree(provenanceDisagree{
		Verb:        v.Verb,
		Source:      v.Source,
		InstanceID:  row.InstanceID,
		Socket:      socket,
		SessionName: row.TmuxSessionName,
		Caller:      who,
	}, action, pre)
}
