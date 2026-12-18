package api

import (
	"errors"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// The two Displayed States, reported in displayed_state beside the row's
// lifecycle state, never in place of it: needs_intelligence, an unknown
// prompt inferred on the agent's screen, and a working Claude or Codex row
// whose sampled pane fingerprints stayed identical for its idle_screen
// timeout. Both are report-only; command guards act on the raw state.
const (
	// StateNeedsIntelligence is needs_intelligence. Nothing infers it yet, so
	// no read reports it; a known permission request never yields it.
	StateNeedsIntelligence = store.StateNeedsIntelligence
	// StateIdleScreen is idle_screen: a working row's pane stopped changing
	// for its idle_screen timeout.
	StateIdleScreen = store.StateIdleScreen
)

// The idle_screen_availability values report agent capability, with available
// retained for compatibility when a custom store supplies no agent.
// Unavailable is a capability outcome, never a state.
const (
	// IdleScreenAvailable: idle_screen can apply to the row's agent (Claude,
	// Codex), or the store supplies no agent. Only known supported agents
	// may be sampled.
	IdleScreenAvailable = "available"
	// IdleScreenUnavailable: idle_screen never applies to the row's agent
	// (Cursor or pane-only agents), which are never sampled.
	IdleScreenUnavailable = "unavailable"
)

// idleScreenAvailability preserves empty-agent compatibility independently of
// pane eligibility: store.IdleScreenApplies still admits only Claude and Codex.
func idleScreenAvailability(agent string) string {
	if agent == "" || store.IdleScreenApplies(agent) {
		return IdleScreenAvailable
	}
	return IdleScreenUnavailable
}

// integrationMode is omitted for agents with their existing native contract.
func integrationMode(agent string) string {
	if spawn.IsPaneOnly(agent) {
		return "pane_only"
	}
	return ""
}

// StateDetail is shared by get and status: the Displayed State shown and its
// detail, every field omitted while the committed display is ordinary. Since
// uses exactly UTC ms.
type StateDetail struct {
	// DisplayedState is the Displayed State the row shows beside its
	// lifecycle state: idle_screen, or needs_intelligence, which nothing
	// triggers yet. Present only while one shows.
	DisplayedState string `json:"displayed_state,omitempty"`
	// Since is actual committed display entry in RFC3339 UTC milliseconds.
	Since string `json:"since,omitempty"`
	// RequestToken and ToolName belong to needs_intelligence, which nothing
	// shows yet; a permission request never sets them.
	RequestToken string `json:"request_token,omitempty"`
	// ToolName is reserved for needs_intelligence; no current reader sets it.
	ToolName string `json:"tool_name,omitempty"`
	// UnchangedMinutes is the completed minutes, rounded down, of the
	// committed unchanged observation period; only while idle_screen.
	UnchangedMinutes *int64 `json:"unchanged_minutes,omitempty"`
}

// The observers also return the families their commit refreshed, by instance
// id under the reader's SettleRead, so a committed exit reports its display,
// detail and families from that one commit, with no later read to fail.
type needsIntelligenceStore interface {
	PermissionRequestsForSpawn(string) ([]PermissionRow, error)
	PermissionRequestsForSpawnWithin(string, time.Duration) ([]PermissionRow, error)
	ObserveNeedsIntelligence(Spawn, []store.PermissionSample, time.Time, store.SettleRead) (store.DisplayDetail, map[string]string, error)
}

type idleScreenStore interface {
	ObserveIdleScreen(Spawn, store.PaneSample, time.Time, time.Duration, store.SettleRead) (store.DisplayDetail, map[string]string, error)
}

var (
	_ needsIntelligenceStore = (*store.Store)(nil)
	_ needsIntelligenceStore = (*store.CursorMissingReads)(nil)
	_ idleScreenStore        = (*store.Store)(nil)
	_ idleScreenStore        = (*store.CursorMissingReads)(nil)
)

// displayed is status's evaluation through the one all-agent dispatch status,
// get, get-many and list share (observeDisplay), with the row's family. Sampling and
// persistence are best effort; an uncommitted observation returns the
// display and family of the original row snapshot, detail included.
func displayed(s any, v RelayView, settle store.SettleRead, row Spawn) (store.DisplayDetail, string) {
	display, families, _, _ := observeDisplay(s, v, settle, row, permissionRead{})
	return display, familyOf(row, families)
}

// familyOf is row's family as an observation's commit refreshed it, else as
// row's own snapshot read it.
func familyOf(row Spawn, families map[string]string) string {
	if family, ok := families[row.InstanceID]; ok {
		return family
	}
	return row.FamilyState
}

// observeDisplay returns the display, the families its commit refreshed (nil
// when none), the permission requests it observed (nil when none) and
// whether its write found the store busy. A read
// whose earlier write found the store busy (read.storeBusy) samples, reads and
// writes nothing more and answers the committed display, pane rows included.
// Otherwise a working Claude or Codex row is observed by its pane. A reader
// that samples none (the exported verb functions) keeps such a row's current
// idle_screen finding (IdleScreenCurrent) as committed, so it never settles
// out an episode, entry or move a sampling reader still sees. Every other row,
// such a row with no current finding included, is observed by its permission
// requests (those in read when the reader gives them), which also settles out
// a display of either state left by an earlier interval. A needs_intelligence
// display an earlier release committed is never returned: the row's reported
// state is, and a committing observation clears it. read.record, when set,
// receives the returned display's record (displayRecord). The shared checker
// applies projectReaderDisplay after its final stored refresh, so a reader
// below its own timeout can hide a peer's display without changing it.
func observeDisplay(s any, v RelayView, settle store.SettleRead, row Spawn, read permissionRead) (store.DisplayDetail, map[string]string, *judgedRequestSet, bool) {
	if checked := v.checked[row.InstanceID]; checked != nil {
		d := checked.display
		if d.State == StateNeedsIntelligence {
			d = store.DisplayDetail{State: row.ReportedState}
		}
		return d, nil, checked.judged, false
	}
	if read.outcome != nil {
		*read.outcome = activeCheckOutcome{Adapter: "display", Result: "inapplicable"}
	}
	display, families, judged, busy := observeRow(s, v, settle, row, read)
	if display.State == StateNeedsIntelligence {
		display = store.DisplayDetail{State: row.ReportedState}
	}
	return display, families, judged, busy
}

// observeRow is observeDisplay's dispatch, before it drops needs_intelligence.
// Until an observation commits, the display it returns is the row's committed
// one with the row's own record (read.record). A pane-observed row whose
// sample a busy store prevented has that as its latest attempt.
func observeRow(s any, v RelayView, settle store.SettleRead, row Spawn, read permissionRead) (store.DisplayDetail, map[string]string, *judgedRequestSet, bool) {
	read.noteRecord(row.DisplayEvidence, nil, &row)
	if read.storeBusy {
		if row.PaneObservable() {
			read.noteRecord(row.DisplayEvidence, displayAttempt(row, relayJudge{view: v}.now(), store.ReasonBusy), &row)
		}
		return row.CommittedDisplay(), nil, read.requests, true
	}
	if row.PaneObservable() {
		if r, ok := s.(idleScreenStore); ok && v.samplePane != nil {
			display, families, busy := paneObservation(r, v, settle, row, read)
			return display, families, nil, busy
		}
		if row.IdleScreenCurrent() {
			return row.CommittedDisplay(), nil, nil, false
		}
	}
	return permissionObservation(s, v, settle, row, read)
}

// judgedRequestSet is one check-before-read read of every request of a row,
// with its hook verdicts, reused for permission observations and fallback writes;
// get and get-many also project the row's request lists from it.
type judgedRequestSet struct {
	rows     []PermissionRow
	verdicts map[int64]hookVerdict
}

// permissionRead is what a reader gives a row's observation, so the
// observation repeats no store work the read has done. requests are the
// row's requests as the reader's own check-before-read read took them, still
// as stored; nil makes the observation read them itself, without waiting.
// storeBusy is set when a nonwaiting write of the same read has just found
// the store busy (ErrStoreBusy): the observation's write most likely could not
// commit either (a busy refusal, such as at the connection admission, can be
// momentary), so it answers the committed display without attempting one and
// the next read writes. Under a held write lock a get makes one write attempt
// in all; a list makes one per observed row and no hook_gone_at write after a
// busy one. record, when set, receives the returned display's record.
type permissionRead struct {
	outcome   *activeCheckOutcome
	record    *displayRecord
	requests  *judgedRequestSet
	storeBusy bool
}

// displayRecord is what an observation returns beside its display for the
// displayed_state record: evidence, the display_evidence of the snapshot the
// display comes from (an exact store's committed DisplayOutcome, else the
// examined row's own), attempt, this observation's unsuccessful attempt,
// reader, this invocation's successful pane capture, and observed, the facts
// bound to the shared pair (nil when the observer supplies none).
type displayRecord struct {
	evidence string
	attempt  *fieldAttempt
	reader   *readerDisplayRecord
	observed *Spawn
}

// readerDisplayRecord binds this invocation's successful matching capture
// time, and any response-only no-display evidence, to the exact row whose
// unchanged period it sampled. Neither the response clock nor an earlier
// peer confirmation can substitute for that capture's observed span.
type readerDisplayRecord struct {
	row       Spawn
	evidence  string
	sha256    string
	sampledAt int64
}

func (record *readerDisplayRecord) applies(row Spawn) bool {
	return record != nil && record.row.Snapshot == row.Snapshot && record.row.Identity == row.Identity &&
		record.row.Agent == row.Agent && record.row.LifeNumber == row.LifeNumber && record.row.State == row.State &&
		record.row.PermissionEpoch == row.PermissionEpoch && record.row.ObservationVersion == row.ObservationVersion &&
		record.row.DisplayObservation == row.DisplayObservation && record.row.DisplayEvidence == row.DisplayEvidence &&
		record.row.PaneSHA256 == row.PaneSHA256 && record.row.PaneSinceMillis == row.PaneSinceMillis && record.row.PaneEpoch == row.PaneEpoch
}

// projectReaderDisplay filters only an ongoing idle finding on the committed
// unchanged period. A shared exit still settles and retains its display as
// before. Suppression alone establishes no evidence: only this invocation's
// matching successful pane sample can confirm its no-display result.
func projectReaderDisplay(checked *activeCheckedRow, view RelayView) {
	// A narrow observer may return no bound projection facts. Keeping its
	// pair is safer than interpreting an old candidate as its committed one.
	if checked.displayRow == nil {
		return
	}
	row := *checked.displayRow
	if checked.display != row.CommittedDisplay() || checked.displayEvidence != row.DisplayEvidence {
		return
	}
	var sampledAt int64
	matching := checked.readerDisplay.applies(row) && checked.readerDisplay.sha256 == row.PaneSHA256
	if matching {
		sampledAt = checked.readerDisplay.sampledAt
	}
	if checked.display.State != StateIdleScreen || !row.IdleScreenObservedBeforeTimeout(sampledAt, idleScreenTimeout(view, row)) {
		return
	}
	checked.display, checked.displayEvidence = store.DisplayDetail{State: row.ReportedState}, ""
	if matching {
		checked.displayEvidence = checked.readerDisplay.evidence
	}
}

// noteRecord gives read's caller the pair's evidence, attempt and bound
// observation facts; a read without a receiver notes nothing.
func (read permissionRead) noteRecord(evidence string, attempt *fieldAttempt, observed *Spawn) {
	if read.record != nil {
		*read.record = displayRecord{evidence: evidence, attempt: attempt, observed: observed}
	}
}

// displayAttempt is an unsuccessful displayed_state attempt on examined at
// at, describing the display and record examined shows (fieldAttempt.describes);
// an empty reason is no attempt.
func displayAttempt(examined Spawn, at time.Time, reason string) *fieldAttempt {
	if reason == "" {
		return nil
	}
	shown := examined.CommittedDisplay()
	return &fieldAttempt{atMillis: at.UnixMilli(), reason: reason, life: examined.LifeNumber, token: examined.Identity.Token,
		display: true, state: displayedState(shown), since: shown.SinceMillis, record: examined.DisplayEvidence}
}

// permissionObservation observes row by its permission requests, also
// returning the families its commit refreshed, the requests it observed (nil
// when none) and whether its write found the store busy. It samples no pane,
// so it makes no display confirmation attempt. A failed settle-out keeps the
// shown display's record unchanged; a committed exit clears it.
func permissionObservation(s any, v RelayView, settle store.SettleRead, row Spawn, read permissionRead) (store.DisplayDetail, map[string]string, *judgedRequestSet, bool) {
	previous := row.CommittedDisplay()
	r, ok := s.(needsIntelligenceStore)
	if !ok || finishedState(row.State) || row.State == store.StatePending ||
		(row.State != store.StateCheckPermission && row.DisplayObservation == "") {
		return previous, nil, read.requests, false
	}
	j := newRelayJudge(v)
	failed := func(outcome activeCheckOutcome) {
		if read.outcome != nil {
			*read.outcome = outcome
		}
	}
	judged := read.requests
	if judged == nil {
		var err error
		judged, err = readJudgedRequests(func(id string) ([]PermissionRow, error) {
			return r.PermissionRequestsForSpawnWithin(id, readerLockWait)
		}, j, row.InstanceID)
		if err != nil {
			failed(activeOutcome("display", false, err))
			return previous, nil, nil, false
		}
	}
	now := j.now()
	samples := make([]store.PermissionSample, 0, len(judged.rows))
	for _, pr := range judged.rows {
		verdict := judged.verdicts[pr.RequestID]
		d := j.delivery(pr, verdict, now)
		sample := store.PermissionSample{Request: pr}
		if d.Delivery == DeliveryFallenBack {
			sample.FallbackAt, sample.Basis = store.FallbackClock(row.Agent, row.RelayMode, pr, d.fallbackObservation, now)
		}
		samples = append(samples, sample)
	}
	var out store.DisplayOutcome
	var err error
	actual, exact := r.(*store.Store)
	if exact {
		out, err = actual.ObserveNeedsIntelligenceOutcome(row, samples, now, settle)
	} else {
		out.Display, out.Families, err = r.ObserveNeedsIntelligence(row, samples, now, settle)
		out.Evidence = row.DisplayEvidence
	}
	outcome := activeOutcome("display", out.Committed, err)
	if !exact && err == nil {
		outcome.Result = "observed"
	}
	if err != nil {
		failed(outcome)
		return previous, nil, judged, errors.Is(err, store.ErrStoreBusy)
	}
	if read.outcome != nil {
		*read.outcome = outcome
	}
	// This observer returns no pane baseline/candidate snapshot. A final
	// stored refresh can supply it; otherwise preserve its returned pair.
	read.noteRecord(observedEvidence(row, out, exact), nil, nil)
	return out.Display, out.Families, judged, false
}

// observedEvidence is the record of an observation's returned display: an
// exact store's committed record, else (a narrow store, which reports none)
// the examined row's own while the display is still the one it committed,
// and none for any other.
func observedEvidence(row Spawn, out store.DisplayOutcome, exact bool) string {
	if exact || out.Display == row.CommittedDisplay() {
		return out.Evidence
	}
	return ""
}

// paneObservation observes a working Claude or Codex row by one sample of its
// own pane, against the row's own timeout override or else the reader's
// configured timeout. A failed capture is a sample that resets the baseline
// and is recorded, with its reason, as the display's latest attempt; an
// uncommitted sample returns the committed display with this response's
// attempt. It also returns the families its commit refreshed and whether its
// write found the store busy.
func paneObservation(r idleScreenStore, v RelayView, settle store.SettleRead, row Spawn, read permissionRead) (store.DisplayDetail, map[string]string, bool) {
	sample := v.samplePane(row)
	timeout := idleScreenTimeout(v, row)
	var out store.DisplayOutcome
	var err error
	actual, exact := r.(*store.Store)
	now := relayJudge{view: v}.now()
	if exact {
		out, err = actual.ObserveIdleScreenOutcome(row, sample, now, timeout, settle)
	} else {
		out.Display, out.Families, err = r.ObserveIdleScreen(row, sample, now, timeout, settle)
		out.Evidence = row.DisplayEvidence
	}
	outcome := activeOutcome("display", out.Committed, err)
	if !exact && err == nil {
		outcome.Result = "observed"
	}
	if read.outcome != nil {
		*read.outcome = outcome
	}
	if err != nil {
		read.noteRecord(row.DisplayEvidence, displayAttempt(row, now, outcomeReason(outcome.Result)), &row)
		read.notePaneSample(row, sample, now, "")
		return row.CommittedDisplay(), nil, errors.Is(err, store.ErrStoreBusy)
	}
	observed := out.Observed
	if exact && observed == nil {
		observed = &row // A no-op returns the examined snapshot unchanged.
	}
	read.noteRecord(observedEvidence(row, out, exact), nil, observed)
	if out.Observed != nil {
		row = *out.Observed
	}
	read.notePaneSample(row, sample, now, out.ReaderEvidence)
	return out.Display, out.Families, false
}

// notePaneSample keeps actual successful capture evidence for final reader
// projection. applies binds it to the returned row even if a later refresh
// fails or a successful refresh observes a concurrent writer's changes.
func (read permissionRead) notePaneSample(row Spawn, sample store.PaneSample, at time.Time, evidence string) {
	if read.record != nil && sample.SHA256 != "" {
		read.record.reader = &readerDisplayRecord{row: row, evidence: evidence, sha256: sample.SHA256, sampledAt: at.UnixMilli()}
	}
}

// idleScreenTimeout is shared by pane judgment and final reader projection.
func idleScreenTimeout(view RelayView, row Spawn) time.Duration {
	if row.IdleScreenTimeoutSeconds > 0 {
		return config.BoundedSeconds(int64(row.IdleScreenTimeoutSeconds), config.MaxIdleScreenTimeoutSeconds)
	}
	if view.idleScreenTimeout > 0 {
		return view.idleScreenTimeout
	}
	return config.DefaultIdleScreenTimeoutSeconds * time.Second
}

// stateDetail is d's Displayed State and detail as status, get and get-many report
// them: only the fields of the Displayed State shown, none for an ordinary
// state.
func stateDetail(d store.DisplayDetail) StateDetail {
	var detail StateDetail
	switch d.State {
	case StateNeedsIntelligence:
		// Kept in the vocabulary; nothing triggers it.
		detail = StateDetail{RequestToken: d.RequestToken, ToolName: d.ToolName}
	case StateIdleScreen:
		minutes := d.UnchangedMinutes
		detail = StateDetail{UnchangedMinutes: &minutes}
	default:
		return StateDetail{}
	}
	detail.DisplayedState = d.State
	detail.Since = time.UnixMilli(d.SinceMillis).UTC().Format("2006-01-02T15:04:05.000Z")
	return detail
}

// displayedState is the Displayed State d shows, "" for an ordinary state.
// needs_intelligence is kept in the vocabulary; nothing triggers it.
func displayedState(d store.DisplayDetail) string {
	if d.State == StateNeedsIntelligence || d.State == StateIdleScreen {
		return d.State
	}
	return ""
}

// sampleActivePane reuses paneRun's exact ownership selection while sharing
// the liveness pass's lookup, listing and capture budget for this invocation.
// A sample it cannot take keeps its reason (failedPaneSample) rather than
// reading as an anonymous empty capture. skipped distinguishes work suppressed
// by the shared sweep from an attempted lookup, listing or capture failure.
func sampleActivePane(live *findMissingRun, capture interface {
	CapturePaneID(string, string, int, bool) (string, error)
}, row Spawn) (sample store.PaneSample, skipped bool) {
	if unusableNameError(row.TmuxSessionName) != nil {
		return failedPaneSample(live), false
	}
	socket, err := rowSocket(row.Identity.Socket)
	if err != nil {
		return failedPaneSample(live), false
	}
	r := &paneRun{t: live.t, pc: live.pc, row: row, storeID: live.s.StoreID(), socket: socket,
		gone: tmux.ErrTmuxCaptureFailed, nothing: nothingRead, sweep: live.sw}
	launch := r.launchFor(row.Identity)
	res := live.sw.Lookup(launch, "")
	if res.Verdict != tmux.Ours {
		return failedPaneSample(live), res.Skipped
	}
	paneID, _, err := r.ours(res, launch)
	if err != nil {
		return failedPaneSample(live), r.listing.Skipped
	}
	pane, ok := live.sw.CapturePane(launch, func() (string, error) { return capture.CapturePaneID(socket, paneID, DefaultReadPaneLines, false) })
	if !ok {
		return failedPaneSample(live), live.sw.Spent()
	}
	return store.PaneSample{SHA256: paneSHA256(tmux.StripANSI(pane))}, false
}

// failedPaneSample is a sample this invocation could not take: deadline once
// its shared tmux budget is spent (the sweep made no call, or discarded the
// one that spent it), else unreadable (an unusable name or socket, a pane
// that is not the launch's own, a failed lookup or capture). Either resets the
// baseline like any failed capture.
func failedPaneSample(live *findMissingRun) store.PaneSample {
	if live.sw.Spent() {
		return store.PaneSample{Reason: store.ReasonDeadline}
	}
	return store.PaneSample{Reason: store.ReasonUnreadable}
}

// mainFields projects row's process_liveness and its three confirmation
// records from the evidence the store returned with row and, for a row the
// shared checker examined in this invocation, that checker's own attempts and
// the display it returns with that display's record. It starts no check,
// reads nothing and never stamps the response clock. A narrow store that
// returns no evidence yields honest unknown records.
func mainFields(s any, row Spawn, settle store.SettleRead) (string, Confirmations) {
	process, processRecord := row.ProcessConfirmation()
	stateRecord := row.StateConfirmation(settle)
	display, evidence := row.CommittedDisplay(), row.DisplayEvidence
	var attempt *fieldAttempt
	if checked := checkedRowOf(s, row.InstanceID); checked != nil {
		stateRecord = withAttempt(stateRecord, checked.state, row)
		processRecord = withAttempt(processRecord, checked.process, row)
		display, evidence, attempt = checked.display, checked.displayEvidence, checked.displayAttempt
	}
	displayRecord := withAttempt(row.DisplayConfirmation(display, evidence), attempt, row)
	if row.Agent == store.AgentCursor {
		// Only the Cursor Helper's gateway is probed, which is no evidence
		// about the agent's runtime process: whatever the row records,
		// process_liveness is unknown and unsupported.
		process, processRecord = store.ProcessUnknown, store.UnknownConfirmation(store.ReasonUnsupported)
	}
	if idleScreenAvailability(row.Agent) == IdleScreenUnavailable {
		// No pane of an agent idle_screen never applies to is sampled.
		displayRecord = store.UnknownConfirmation(store.ReasonUnsupported)
	}
	return process, Confirmations{State: publicConfirmation(stateRecord),
		ProcessLiveness: publicConfirmation(processRecord), DisplayedState: publicConfirmation(displayRecord)}
}
