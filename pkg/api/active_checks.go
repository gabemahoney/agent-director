package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// activeCheckOutcome records what actually happened, including work that could
// not run. It is internal evidence for later confirmation/completeness work;
// checking a row is never, by itself, a durable confirmation.
type activeCheckOutcome struct {
	Adapter  string
	Result   string
	Evidence string
	Err      error
	Sample   activeCheckSample
}

// Keep the examined identity even when a later stored projection changes.
// This is invocation evidence, not a persisted confirmation record.
type activeCheckSample struct {
	Snapshot           RowSnapshot
	Identity           LaunchIdentity
	LifeNumber         int64
	ObservationVersion int64
	PermissionEpoch    int64
	JSONLPath          string
}

func (checked *activeCheckedRow) record(outcome activeCheckOutcome) {
	row := checked.row
	outcome.Sample = activeCheckSample{row.Snapshot, row.Identity, row.LifeNumber, row.ObservationVersion, row.PermissionEpoch, row.JSONLPath}
	checked.outcomes = append(checked.outcomes, outcome)
}

// inapplicable records eligibility decisions, not successful observations.
func (checked *activeCheckedRow) inapplicable(adapters ...string) {
	for _, adapter := range adapters {
		checked.record(activeCheckOutcome{Adapter: adapter, Result: "inapplicable"})
	}
}

type activeCheckedRow struct {
	row     Spawn
	display store.DisplayDetail
	// displayEvidence is display_evidence of the snapshot display comes from
	// (the row's own, or the observation's commit), so the displayed_state
	// record describes the display returned (mainFields). Reader projection
	// replaces it with matching response-only evidence, or none, when this
	// reader's timeout hides the stored idle_screen episode.
	displayEvidence string
	// displayRow carries the observation's committed pane facts while row is
	// still its pre-observation snapshot. A successful final refresh replaces
	// both the display pair and these facts with the refreshed row. nil means
	// a narrow observer supplied no facts bound to its returned pair.
	displayRow *Spawn
	// readerDisplay is response-only evidence from this invocation's pane
	// capture: its actual sample time and any no-display confirmation.
	readerDisplay *readerDisplayRecord
	// state, process and displayAttempt are this invocation's unsuccessful or
	// uncommitted attempts for those main fields (nil when none):
	// response-only, never a durable record. A committed attempt, a failed
	// pane sample's included, is the stored record the final projection reads
	// instead.
	state, process, displayAttempt *fieldAttempt
	judged                         *judgedRequestSet
	permissionErr                  error
	projectionErr                  error
	cursorRejected                 bool
	outcomes                       []activeCheckOutcome
	proofRow                       *Spawn
	proof                          *InputProofResult
	history                        *activeSessionHistory
}

// Get captures validated history after recovery refreshes and before display
// can lease the store connection. Reuse it only with the same row revision,
// launch and life; a refreshed row must validate its own history instead.
type activeSessionHistory struct {
	snapshot RowSnapshot
	identity LaunchIdentity
	life     int64
	rows     []SessionHistoryEntry
	err      error
}

// An ordinary history reader cannot establish that its entries belong to an
// earlier selected row. Only this explicit capability permits prefetch reuse.
type sessionHistorySnapshotReader interface {
	ListSessionHistorySnapshot(Spawn, time.Duration) ([]SessionHistoryEntry, error)
}

// activeCheckProviders is invocation-owned, except for get-many's stop record.
// Narrow exported helpers have no tmux provider and do not manufacture one
// from the host environment.
type activeCheckProviders struct {
	// tickSource changes reporting only; sweep retains its released source.
	tickSource   string
	tmux         FindMissingTmux
	pendingGrace time.Duration
	budget       time.Duration
	logger       FindMissingLogger
	deferred     func(string, error)
	// stoppedSockets carries only get-many's stopped sockets between ids.
	stoppedSockets *tmux.StoppedSockets
}

// activeReadStore holds the fixed selection and its checked projections.
// It exposes no delivery, restart or enqueue operation. A confirmed Claude
// turn recovery may notify its covered wake; the owned callback alone delivers.
type activeReadStore struct {
	source        any
	rows          []*activeCheckedRow
	byID          map[string]*activeCheckedRow
	view          RelayView
	settle        store.SettleRead
	refresh       func([]string, []store.CursorMissingProof) ([]Spawn, error)
	cursor        []store.CursorMissingProof
	missing       FindMissingResult
	projectionErr error
	ctx           context.Context
	emit          trailEmit
	fallbackBusy  bool
	fallbackTried map[int64]bool
	withHistory   bool
	// live retains this pass's tmux Sweep for the sweep-only session report.
	live *findMissingRun
	// delivery is the covered rows' delivery facts the row reads took in
	// their own read transaction (activeRefresh), which the projection shows
	// with the row read with them (busySendObservationOf).
	delivery *store.BusySendDeliveries
}

// fieldAttempt is one main-field attempt that did not durably confirm its
// field: when it ran, why not (an SR-4.5 reason) and what it examined, so it
// describes only that value and owner (withAttempt): the life and launch;
// for a state attempt, the raw state and raw-state interval
// (permission_epoch) it was about; for a process attempt, the process record
// it found and the agent process identity it judged (pid 0 when it judged
// none); for a display attempt, the Displayed State shown ("" for none), its
// committed entry (since) and the display record it found.
type fieldAttempt struct {
	atMillis int64
	reason   string
	life     int64
	token    string
	process  bool
	display  bool
	state    string
	epoch    int64
	since    int64
	record   string
	pid      int
	start    string
}

// describes reports whether a, an attempt for the field, was made for the
// value and owner row returns: the same life and launch and, for a state
// attempt, the same raw state in the same interval; for a process attempt,
// the same stored process record and a judged identity row still records;
// for a display attempt, the same display episode and record. A concurrent
// commit that changed the value or its record has its own evidence, which an
// older attempt must not overlay.
func (a *fieldAttempt) describes(row Spawn) bool {
	if a.life != row.LifeNumber || a.token != row.Identity.Token {
		return false
	}
	if a.display {
		shown := row.CommittedDisplay()
		return a.state == displayedState(shown) && a.since == shown.SinceMillis && a.record == row.DisplayEvidence
	}
	if !a.process {
		return a.state == row.State && a.epoch == row.PermissionEpoch
	}
	if a.record != row.ProcessEvidence {
		return false
	}
	return a.pid == 0 || (a.pid == row.PID && a.start == row.ProcStarttime) ||
		(a.pid == row.Identity.PanePID && a.start == row.Identity.PaneStarttime)
}

// outcomeReason is the SR-4.5 reason of an unsuccessful outcome result, ""
// for any other result.
func outcomeReason(result string) string {
	switch result {
	case "stale":
		return store.ReasonStaleObservation
	case "unconfirmed":
		return store.ReasonCommitUnconfirmed
	case "cancelled":
		return store.ReasonDeadline
	case "busy":
		return store.ReasonBusy
	case "absent":
		return store.ReasonNoEvidence
	case "unreadable":
		return store.ReasonUnreadable
	}
	return ""
}

// attempt notes that this invocation's attempt for checked's lifecycle state,
// as checked's current row holds it, ended with reason; an empty reason notes
// nothing. A later attempt for the same field replaces it.
func (r *activeReadStore) attempt(checked *activeCheckedRow, reason string) {
	r.stateAttempt(checked, checked.row, checked.row.State, reason)
}

// stateAttempt is attempt for value state on examined, the row the attempt
// examined: an attempt for a projected value (a Cursor row's projected
// missing) names the value it would establish, and a deferred write names the
// stored row it examined.
func (r *activeReadStore) stateAttempt(checked *activeCheckedRow, examined Spawn, state, reason string) {
	if reason == "" {
		return
	}
	checked.state = &fieldAttempt{atMillis: newRelayJudge(r.view).now().UnixMilli(), reason: reason,
		life: examined.LifeNumber, token: examined.Identity.Token, state: state, epoch: examined.PermissionEpoch}
}

// processAttempt notes that this invocation's process_liveness attempt for
// checked's current row, judging probe's identity (none when probe ran no
// judgement), ended with reason; an empty reason notes nothing.
func (r *activeReadStore) processAttempt(checked *activeCheckedRow, probe processProbe, reason string) {
	r.processAttemptOn(checked, checked.row, probe, reason)
}

// processAttemptOn is processAttempt for examined, the row the attempt
// examined when a later read replaced checked's row: the attempt describes
// examined's process record, never one a concurrent writer committed since.
func (r *activeReadStore) processAttemptOn(checked *activeCheckedRow, examined Spawn, probe processProbe, reason string) {
	if reason == "" {
		return
	}
	a := &fieldAttempt{atMillis: r.probeMillis(probe), reason: reason,
		life: examined.LifeNumber, token: examined.Identity.Token, process: true, record: examined.ProcessEvidence}
	if probe.judged && probe.identity.PID > 0 {
		a.pid, a.start = probe.identity.PID, probe.identity.Starttime
	}
	checked.process = a
}

// probeMillis is the time of probe's evidence: its judgement's instant, or
// the relay clock's now for an attempt that judged nothing, or for a
// judgement the clock gave no time (a run with no clock, which only tests use).
func (r *activeReadStore) probeMillis(probe processProbe) int64 {
	if probe.judged && !probe.at.IsZero() {
		return probe.at.UnixMilli()
	}
	return newRelayJudge(r.view).now().UnixMilli()
}

// recordProcess commits this invocation's process_liveness attempt for the
// recorded agent process of checked's current row, under the sampled
// snapshot, life, launch, interval, observations and earlier record
// (store.RecordProcessEvidence). A committed record, successful or not, is
// what the final projection reads. An attempt the store cannot hold (a narrow
// store, a process the row no longer records), a stale sample, a busy store,
// a deadline or an unconfirmed COMMIT stays response-only and never reads as
// a new confirmation. reason, when set, is why the attempt could not run to a
// durable write at all (the liveness write before it failed). A Cursor row
// records nothing: no check observes its runtime process, so its
// process_liveness is always unknown with reason unsupported (mainFields).
func (r *activeReadStore) recordProcess(checked *activeCheckedRow, probe processProbe, reason string) {
	if !probe.judged || checked.row.Agent == store.AgentCursor {
		return
	}
	attempt := probe.attempt()
	if reason != "" {
		r.processAttempt(checked, probe, reason)
		return
	}
	row := checked.row
	// The record is stamped with the judgement's time, the time of its
	// evidence (SR-4.5), not the time it is built.
	record, ok := row.ProcessEvidenceAfter(attempt, r.probeMillis(probe))
	s, writes := r.source.(interface {
		RecordProcessEvidence(Spawn, string) (CondResult, error)
	})
	switch {
	case !ok && attempt.Reason != "":
		r.processAttempt(checked, probe, attempt.Reason)
		return
	case !ok:
		// The judged identity is not a process the current row records, an
		// alive sample meets a finished row, or the clock gave no time (a
		// zero clock, which only tests use).
		r.processAttempt(checked, probe, store.ReasonStaleObservation)
		return
	case !writes:
		checked.record(activeCheckOutcome{Adapter: "process_evidence", Result: "unavailable"})
		r.processAttempt(checked, probe, store.ReasonUnsupported)
		return
	}
	res, err := s.RecordProcessEvidence(row, record)
	outcome := activeOutcome("process_evidence", res == CondApplied, err)
	if err == nil {
		switch res {
		case CondChanged:
			outcome.Result = "stale"
		case CondAbsent:
			outcome.Result = "absent"
		}
	}
	checked.record(outcome)
	if err == nil && res == CondApplied {
		checked.row.ProcessEvidence = record
		return
	}
	r.processAttempt(checked, probe, outcomeReason(outcome.Result))
}

// staleProcess notes, response-only, that probe's process_liveness attempt
// for examined, the row it examined, became a stale sample: the row moved on
// before its record could be committed. Like recordProcess, it notes nothing
// without a judgement or for a Cursor row.
func (r *activeReadStore) staleProcess(checked *activeCheckedRow, examined Spawn, probe processProbe) {
	if !probe.judged || examined.Agent == store.AgentCursor {
		return
	}
	r.processAttemptOn(checked, examined, probe, store.ReasonStaleObservation)
}

// probeStillApplies reports whether current, the row read after this
// invocation's liveness write, is still the row the probe examined as that
// write left it. expected is the examined row as this invocation's own
// writes left it: its observation version advanced once by an applied
// adoption and, when no verdict write followed, the adoption's snapshot.
// After this invocation's own mark, which stored no process record
// (ProcessRecorded false), current must hold none; after any other write (a
// note, a clear, which never touch process_evidence, the permission interval
// or observation_version) or none, current must be live with expected's
// process record, permission interval and exact observation version, and,
// with no verdict write, expected's snapshot. Anything else is a concurrent
// writer's commit, a terminal move with its own record, a SessionEnd or an
// intervening observation among them, which a sample taken before it must
// never overwrite or absorb (SR-4.7).
func probeStillApplies(expected, current Spawn, result findMissingRow) bool {
	if result.marked && result.write.Wrote && result.write.Err == nil && result.write.Res == CondApplied {
		return current.ProcessEvidence == ""
	}
	if !result.write.Wrote && current.Snapshot != expected.Snapshot {
		return false
	}
	return store.IsLiveState(current.State) && current.ProcessEvidence == expected.ProcessEvidence &&
		current.PermissionEpoch == expected.PermissionEpoch && current.ObservationVersion == expected.ObservationVersion
}

func activeOutcome(adapter string, applied bool, err error) activeCheckOutcome {
	result := "unchanged"
	switch {
	case store.RecoverySampleChanged(err), errors.Is(err, inputdelivery.ErrStale):
		result = "stale"
	case store.CommitUnconfirmed(err), errors.Is(err, inputdelivery.ErrUnconfirmed):
		result = "unconfirmed"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		result = "cancelled"
	case errors.Is(err, store.ErrStoreBusy), errors.Is(err, inputdelivery.ErrBusy):
		result = "busy"
	case errors.Is(err, store.ErrSpawnNotFound), errors.Is(err, sql.ErrNoRows):
		result = "absent"
	case err != nil:
		result = "unreadable"
	case applied:
		result = "committed"
	}
	return activeCheckOutcome{Adapter: adapter, Result: result, Err: err}
}

func liveIdentity(row Spawn) LiveSpawnIdentity {
	return LiveSpawnIdentity{InstanceID: row.InstanceID, State: row.State, PID: row.PID,
		ProcStarttime: row.ProcStarttime, TmuxSessionName: row.TmuxSessionName,
		LaunchStartedAtMillis: row.LaunchStartedAtMillis, LivenessNote: row.LivenessNote,
		Snapshot: row.Snapshot, Identity: row.Identity, LaunchOwner: row.LaunchOwner,
		Agent: row.Agent, EndReportedAtMillis: row.EndReportedAtMillis}
}

// checkActiveRows runs each adapter once for the selected IDs. Reads select
// first, and never reapply their filters or fill a vacated limit slot. The
// refresh callback is a stored projection only, never another check pass.
// delivery is the collection rows' read and refresh fill (activeRefresh), or
// nil.
func checkActiveRows(ctx context.Context, source any, view RelayView, settle store.SettleRead, rows []Spawn,
	refresh func([]string, []store.CursorMissingProof) ([]Spawn, error), includeHistory bool, delivery *store.BusySendDeliveries) *activeReadStore {
	tickSource := "ad_recovery"
	if view.active != nil && view.active.tickSource != "" {
		tickSource = view.active.tickSource
	}
	r := &activeReadStore{source: source, view: view, settle: settle, refresh: refresh, ctx: ctx, emit: recoveryTickTrail(recoveryTrail(ctx), tickSource), withHistory: includeHistory,
		byID: map[string]*activeCheckedRow{}, fallbackTried: map[int64]bool{},
		missing: emptySweepResult(), delivery: delivery}
	for _, row := range rows {
		checked := &activeCheckedRow{row: row, display: row.CommittedDisplay(), displayEvidence: row.DisplayEvidence}
		checked.displayRow = &checked.row
		for _, adapter := range []string{"liveness", "cursor_gateway", "codex_readiness", "codex_turn", "claude_turn", "transcript", "permission_read", "permission_repair", "display", "permission_fallback", "native_proof"} {
			checked.record(activeCheckOutcome{Adapter: adapter, Result: "unattempted"})
		}
		r.rows = append(r.rows, checked)
		r.byID[row.InstanceID] = checked
	}
	var live *findMissingRun
	if r.view.active == nil {
		r.view.active = &activeCheckProviders{pendingGrace: (config.Tmux{}).EffectivePendingGrace(), budget: (config.Tmux{}).EffectiveSweepBudget()}
	}
	if p := r.view.active; view.Procs != nil {
		if s, ok := source.(FindMissingStore); ok {
			// Reuse production SQL with nonwaiting admission; wrappers that
			// intentionally supply only the legacy interface keep their seam.
			if bounded, ok := source.(*store.Store); ok {
				s = bounded.RecoveryWrites(rows...)
			}
			now := newRelayJudge(view).now
			live = &findMissingRun{s: s, t: p.tmux, pc: view.Procs, sw: tmux.NewSweepFrom(p.tmux, view.Procs, now, p.budget, p.stoppedSockets), lg: p.logger, emit: r.emit, now: now}
			r.live = live
			if capture, ok := p.tmux.(interface {
				CapturePaneID(string, string, int, bool) (string, error)
			}); ok {
				r.view.samplePane = func(row Spawn) store.PaneSample {
					sample, skipped := sampleActivePane(live, capture, row)
					if sample.Reason == store.ReasonDeadline {
						r.byID[row.InstanceID].record(activeOutcome("pane_budget", false, context.DeadlineExceeded))
					} else if skipped {
						r.byID[row.InstanceID].record(activeCheckOutcome{Adapter: "pane_budget", Result: "unattempted", Err: tmux.ErrTmuxUnresponsive})
					}
					return sample
				}
			}
		}
	}
	for _, checked := range r.rows {
		if err := ctx.Err(); err != nil {
			checked.record(activeOutcome("remaining", false, err))
			continue
		}
		r.checkRow(checked, live)
		// Finished rows and adapters that stopped before display still need a
		// validated pair before the final projection can become unavailable.
		r.captureSessionHistory(checked)
	}
	// One final stored read gives every selected family the same view of all
	// committed member changes. It cannot add an unselected descendant.
	if refresh != nil {
		ids := make([]string, 0, len(r.rows))
		for _, checked := range r.rows {
			ids = append(ids, checked.row.InstanceID)
		}
		current, err := refresh(ids, r.cursor)
		var stale *store.CursorMissingReadError
		rowFailures := errors.As(err, &stale)
		if rowFailures {
			// Keep the failed row's earlier stored projection and its rejected
			// outcome. Neither is new liveness proof, and neither invalidates
			// the other selected rows returned by this same stored read.
			for _, id := range stale.InstanceIDs {
				if checked := r.byID[id]; checked != nil {
					checked.projectionErr = err
					checked.record(activeOutcome("projection", false, err))
					// The retained older facts carry no fresh lifecycle proof.
					r.attempt(checked, store.ReasonStaleObservation)
				}
			}
		}
		if err == nil || rowFailures {
			present := make(map[string]bool, len(current))
			for _, row := range current {
				present[row.InstanceID] = true
				if checked := r.byID[row.InstanceID]; checked != nil {
					if checked.row.Snapshot != row.Snapshot || checked.row.PermissionEpoch != row.PermissionEpoch {
						checked.judged = nil
					}
					checked.row = row
					checked.display, checked.displayEvidence = row.CommittedDisplay(), row.DisplayEvidence
					checked.displayRow = &checked.row
				}
			}
			for _, checked := range r.rows {
				if !present[checked.row.InstanceID] && checked.projectionErr == nil {
					checked.record(activeCheckOutcome{Adapter: "projection", Result: "unattempted", Err: store.ErrSpawnNotFound})
				}
			}
		} else {
			if len(r.cursor) > 0 {
				r.projectionErr = err
			}
			for _, checked := range r.rows {
				checked.projectionErr = err
				checked.record(activeOutcome("projection", false, err))
			}
		}
	}
	for _, checked := range r.rows {
		projectReaderDisplay(checked, r.view)
	}
	r.view.checked = r.byID
	return r
}

func (r *activeReadStore) refreshRow(checked *activeCheckedRow) bool {
	if r.refresh == nil {
		return false
	}
	rows, err := r.refresh([]string{checked.row.InstanceID}, nil)
	outcome := activeOutcome("refresh", false, err)
	if err == nil && len(rows) != 1 {
		outcome.Result = "absent"
	}
	checked.record(outcome)
	if err != nil || len(rows) != 1 {
		return false
	}
	old := checked.row
	checked.row = rows[0]
	checked.display, checked.displayEvidence = rows[0].CommittedDisplay(), rows[0].DisplayEvidence
	checked.displayRow = &checked.row
	// A changed launch ends this row's pass. A later call can check it.
	same := old.Identity.Token == rows[0].Identity.Token && old.LifeNumber == rows[0].LifeNumber
	if !same {
		checked.record(activeCheckOutcome{Adapter: "refresh", Result: "stale"})
	}
	return same
}

func (r *activeReadStore) checkRow(checked *activeCheckedRow, live *findMissingRun) {
	row := checked.row
	if r.view.provisionalOnly[row.InstanceID] {
		checked.inapplicable("liveness", "cursor_gateway", "codex_readiness", "codex_turn", "claude_turn", "permission_read", "permission_repair", "display", "permission_fallback", "native_proof")
		r.checkTranscript(checked)
		return
	}
	if !store.IsLiveState(row.State) {
		// Each adapter a finished row admits none of is recorded on its own.
		for _, adapter := range []string{"liveness", "cursor_gateway", "codex_readiness", "codex_turn", "claude_turn", "transcript", "permission_read", "permission_repair", "display", "permission_fallback"} {
			checked.record(activeCheckOutcome{Adapter: adapter, Result: "inapplicable"})
		}
		checked.proofRow = &row
		return
	}
	if !r.checkReadiness(checked) {
		return
	}
	row = checked.row
	// The exact gateway is sampled once, before the pending-launch protection:
	// only its exact loss outranks that protection (SR-3.3), and the same
	// sample then serves the checks below. Its outcome is recorded only once
	// the protection has declined the row, so a protected row's gateway
	// outcome stays inapplicable.
	var proof *store.CursorMissingProof
	var gateway activeCheckOutcome
	cursor := row.Agent == store.AgentCursor && r.view.Procs != nil
	if cursor {
		proof, gateway = cursorGatewayProof(r.source, r.view.Procs, row)
	}
	if p := r.view.active; p != nil && proof == nil {
		now := newRelayJudge(r.view).now()
		inside := store.InsidePendingGrace(row.State, row.LaunchStartedAtMillis, p.pendingGrace, now)
		if inside || (row.State == store.StatePending && r.view.Procs != nil && spawn.LaunchOwnerAlive(r.view.Procs, row.LaunchOwner)) {
			// An alive, unknown or unreadable gateway is no terminal authority
			// over a protected launch: the protection, not that sample, decides
			// the row, which gains no note, attempt or mark from it.
			checked.record(activeCheckOutcome{Adapter: "pending", Result: "inapplicable"})
			checked.inapplicable("liveness", "cursor_gateway", "codex_turn", "claude_turn", "permission_read", "permission_repair", "display", "permission_fallback", "native_proof")
			// The pending-launch protection, not missing evidence, keeps the
			// process unchecked; its lifecycle admission keeps its own record.
			if r.view.Procs != nil && row.Agent != store.AgentCursor {
				reason := store.ReasonOperationPending
				if inside {
					reason = store.ReasonPendingGrace
				}
				r.processAttempt(checked, processProbe{}, reason)
			}
			r.checkTranscript(checked)
			return
		}
	}
	var cursorProcess string
	if cursor {
		checked.record(gateway)
		if gateway.Err != nil {
			r.attempt(checked, outcomeReason(gateway.Result))
			return
		}
		if proof != nil {
			r.cursor = append(r.cursor, *proof)
			checked.outcomes[len(checked.outcomes)-1].Result = "observed"
			checked.record(activeCheckOutcome{Adapter: "cursor_commit", Result: "unattempted"})
			// The projected missing has no durable record until the deferred
			// terminal write, which this invocation still owns, commits. The
			// attempt is for that projected value in the examined interval.
			r.stateAttempt(checked, row, store.StateMissing, store.ReasonOperationPending)
			checked.inapplicable("liveness", "codex_turn", "claude_turn", "transcript", "permission_read", "permission_repair", "display", "permission_fallback", "native_proof")
			return // project the exact loss before the deferred terminal write
		}
		cursorProcess = gateway.Evidence
	} else {
		checked.inapplicable("cursor_gateway")
	}
	if live != nil {
		// The probe examines this row; a refresh after the liveness write may
		// read a later one. Readiness may already have committed; recovery's
		// guards must retain the projection sampled for this next check.
		examined := checked.row
		if bounded, ok := r.source.(*store.Store); ok {
			live.s = bounded.RecoveryWrites(examined)
		}
		var result findMissingRow
		switch cursorProcess {
		case "alive":
			// Reuse the sampled gateway verdict for ordinary note handling.
			result = live.aliveRow(findMissingRow{}, liveIdentity(row), row.Snapshot, row.Identity)
		case "unknown":
			// An uncertain exact gateway is not terminal authority. Keep its
			// nonterminal bookkeeping without falling through to a tmux mark.
			result = live.noteRow(findMissingRow{}, liveIdentity(row), row.Snapshot, noteProbeEACCES)
		default:
			// Narrow providers without a gateway adapter keep the original
			// process/tmux seam, including its same-life write guards.
			result = live.judgeLiveRow(liveIdentity(row))
		}
		live.emitDisagree(liveIdentity(row), result)
		if result.res.Skipped || result.listing.Skipped {
			if live.sw.Spent() {
				checked.record(activeOutcome("liveness_budget", false, context.DeadlineExceeded))
			} else {
				checked.record(activeCheckOutcome{Adapter: "liveness_budget", Result: "unattempted", Err: tmux.ErrTmuxUnresponsive})
			}
		}
		outcome := activeOutcome("liveness", result.write.Wrote && result.write.Res == CondApplied, result.write.Err)
		outcome.Evidence = result.action
		if result.write.Wrote && result.write.Res != CondApplied && result.write.Err == nil {
			outcome.Result = "stale"
		}
		checked.record(outcome)
		if result.write.Err != nil || (result.write.Wrote && result.write.Res != CondApplied) {
			if result.marked {
				r.attempt(checked, outcomeReason(outcome.Result))
			}
			r.recordProcess(checked, result.probe, outcomeReason(outcome.Result))
			return
		}
		// expected is the examined row as this invocation's own writes left
		// it. An applied adoption invalidated pane evidence, advancing
		// observation_version exactly once, and its snapshot guards the
		// verdict; any other version is a concurrent writer's.
		expected := examined
		adopted := slices.Contains(result.disagree, tmux.ReasonAdopted)
		if adopted {
			expected.ObservationVersion++
			expected.Snapshot = result.guard
		}
		// A no-write note still needs current identity before entering counters.
		if !result.write.Wrote {
			if reader, ok := r.source.(interface {
				RecoveryRows([]string, store.SettleRead) ([]Spawn, error)
			}); ok {
				current, err := reader.RecoveryRows([]string{row.InstanceID}, r.settle)
				if err != nil || len(current) != 1 || current[0].Snapshot != result.guard || current[0].ObservationVersion != expected.ObservationVersion {
					outcome := activeOutcome("liveness_revalidation", false, err)
					if err == nil {
						outcome.Result = "stale"
					}
					checked.record(outcome)
					r.recordProcess(checked, result.probe, outcomeReason(outcome.Result))
					return
				}
				// This projection validates evidence only. Keep the complete
				// response snapshot if the final full refresh is unavailable.
			}
		}
		if result.write.Listed {
			if result.marked {
				r.missing.IDs = append(r.missing.IDs, row.InstanceID)
			} else {
				r.missing.UnverifiedIDs = append(r.missing.UnverifiedIDs, row.InstanceID)
			}
		}
		if (result.write.Wrote || adopted) && !r.refreshRow(checked) {
			r.staleProcess(checked, examined, result.probe)
			return
		}
		// The mark, when one applied, already committed its state record, and
		// a From-form mark on a proven exit its process record too
		// (ProcessRecorded). A store without MarkMissingIfSameLifeFrom or
		// MarkEndedIfSameLifeFrom makes the plain mark, which records no
		// process record, so the switch below follows it up. Any other
		// follow-up record is bound to the row the probe examined: the
		// refreshed row must still be what this invocation's own writes left
		// of it, at their exact observation version, so an observation that
		// lands after the revalidation above leaves the attempt stale rather
		// than lending the commit its version.
		switch {
		case result.write.ProcessRecorded:
		case probeStillApplies(expected, checked.row, result):
			r.recordProcess(checked, result.probe, "")
		default:
			r.staleProcess(checked, examined, result.probe)
		}
		row = checked.row
		if !store.IsLiveState(row.State) {
			checked.inapplicable("cursor_gateway", "codex_turn", "claude_turn", "transcript", "permission_read", "permission_repair", "display", "permission_fallback")
			checked.proofRow = &row
			return
		}
	} else {
		checked.record(activeCheckOutcome{Adapter: "liveness", Result: "unavailable"})
	}
	if !r.checkTurn(checked) || !r.checkTranscript(checked) || !r.checkClaudeTurn(checked) {
		return
	}
	r.checkPermissionDisplay(checked)
	proofRow := checked.row
	checked.proofRow = &proofRow
}

func (r *activeReadStore) checkTurn(checked *activeCheckedRow) bool {
	row := checked.row
	s, ok := r.source.(interface {
		CodexTurnSamples(string) ([]store.CodexTurnSample, error)
		EndCodexTurnSample(store.CodexTurnSample, time.Duration) (bool, error)
	})
	if row.Agent != store.AgentCodex || row.State != store.StateWorking {
		checked.inapplicable("codex_turn")
		return true
	}
	if !ok {
		checked.record(activeCheckOutcome{Adapter: "codex_turn", Result: "unavailable"})
		return true
	}
	samples, err := s.CodexTurnSamples(row.InstanceID)
	if err != nil {
		outcome := activeOutcome("codex_turn", false, err)
		checked.record(outcome)
		r.attempt(checked, outcomeReason(outcome.Result))
		return false
	}
	checked.record(activeOutcome("codex_turn", false, nil))
	for _, sample := range samples {
		if sample.Snapshot != row.Snapshot || sample.ObservationVersion != row.ObservationVersion {
			checked.record(activeCheckOutcome{Adapter: "codex_turn", Result: "stale"})
			r.attempt(checked, store.ReasonStaleObservation)
			return false
		}
		if !codexRolloutEndsTurn(sample.SessionID, sample.JSONLPath, sample.Turn) {
			checked.record(activeCheckOutcome{Adapter: "codex_turn", Result: "unconfirmed"})
			return true
		}
		applied, err := s.EndCodexTurnSample(sample, readerLockWait)
		outcome := activeOutcome("codex_turn", applied, err)
		outcome.Evidence = sample.Turn
		if !applied && err == nil {
			outcome.Result = "stale"
		}
		checked.record(outcome)
		if err != nil || !applied {
			// The rollout established the end, but no durable record did.
			r.attempt(checked, outcomeReason(outcome.Result))
			return false
		}
		return r.refreshRow(checked)
	}
	return true
}

// checkClaudeTurn is the narrow read-side wake exception: no prompt or force
// is issued here. Only a confirmed recovered end may notify the owned callback.
func (r *activeReadStore) checkClaudeTurn(checked *activeCheckedRow) bool {
	row := checked.row
	if (row.Agent != store.AgentClaude && row.Agent != "") || row.State != store.StateWorking {
		checked.inapplicable("claude_turn")
		return true
	}
	s, ok := r.source.(interface {
		ClaudeTurnSamples(string) ([]store.ClaudeTurnSample, error)
		EndClaudeTurnSample(store.ClaudeTurnSample, time.Duration) (bool, string, error)
	})
	if !ok {
		checked.record(activeCheckOutcome{Adapter: "claude_turn", Result: "unavailable"})
		return true
	}
	samples, err := s.ClaudeTurnSamples(row.InstanceID)
	checked.record(activeOutcome("claude_turn", false, err))
	if err != nil {
		r.attempt(checked, outcomeReason(activeOutcome("claude_turn", false, err).Result))
		return false
	}
	for _, sample := range samples {
		if sample.Snapshot != row.Snapshot || sample.ObservationVersion != row.ObservationVersion {
			checked.record(activeCheckOutcome{Adapter: "claude_turn", Result: "stale"})
			r.attempt(checked, store.ReasonStaleObservation)
			return false
		}
		if !claudeTranscriptEndsTurn(sample) {
			checked.record(activeCheckOutcome{Adapter: "claude_turn", Result: "unconfirmed"})
			return true
		}
		applied, wake, err := s.EndClaudeTurnSample(sample, readerLockWait)
		outcome := activeOutcome("claude_turn", applied, err)
		if !applied && err == nil {
			outcome.Result = "stale"
		}
		checked.record(outcome)
		if err != nil || !applied {
			r.attempt(checked, outcomeReason(outcome.Result))
			return false
		}
		if wake != "" {
			// Like a genuine hook's hint, a lost touch leaves Held work for
			// a later eligible event. It is never delivery authority.
			notifyBusySendOrdinary(r.ctx, r.source, row.InstanceID, wake, nil)
		}
		return r.refreshRow(checked)
	}
	return true
}

func (r *activeReadStore) checkTranscript(checked *activeCheckedRow) bool {
	row := checked.row
	s, ok := r.source.(interface {
		ProvisionalTranscriptsFor(string) ([]store.ProvisionalTranscript, error)
		HealProvisionalTranscript(store.ProvisionalTranscript, string) (bool, error)
	})
	if !ok {
		if pt, selected := r.view.provisional[row.InstanceID]; selected {
			path, err := provisionalTranscriptPath(pt)
			if err == nil {
				_, err = os.Stat(path)
			}
			if err != nil {
				checked.record(activeOutcome("transcript", false, err))
				return true
			}
			applied, err := r.source.(FindMissingStore).HealJsonlPath(pt.InstanceID, pt.SessionID, path)
			checked.record(activeOutcome("transcript", applied, err))
			return err == nil
		}
		checked.record(activeCheckOutcome{Adapter: "transcript", Result: "unavailable"})
		return true
	}
	if (row.Agent != "" && row.Agent != store.AgentClaude) || row.JSONLPath != "" || row.SessionID == "" {
		checked.inapplicable("transcript")
		return true
	}
	samples, err := s.ProvisionalTranscriptsFor(row.InstanceID)
	checked.record(activeOutcome("transcript", false, err))
	if err != nil {
		return false
	}
	for _, sample := range samples {
		if sample.Snapshot != row.Snapshot || sample.ObservationVersion != row.ObservationVersion {
			checked.record(activeCheckOutcome{Adapter: "transcript", Result: "stale"})
			return false
		}
		path, err := provisionalTranscriptPath(sample)
		if err == nil {
			_, err = os.Stat(path)
		}
		if err != nil {
			checked.record(activeOutcome("transcript", false, err))
			return true
		}
		applied, err := s.HealProvisionalTranscript(sample, path)
		checked.record(activeOutcome("transcript", applied, err))
		if err != nil || !applied {
			return false
		}
		return r.refreshRow(checked)
	}
	return true
}

func provisionalTranscriptPath(pt ProvisionalTranscript) (string, error) {
	if spawn.ConfigDirUsable(pt.ConfigDir) {
		return spawn.JsonlPathIn(pt.ConfigDir, pt.CWD, pt.SessionID)
	}
	return spawn.JsonlPath(pt.CWD, pt.SessionID)
}

func (r *activeReadStore) checkPermissionDisplay(checked *activeCheckedRow) {
	row := checked.row
	j := newRelayJudge(r.view)
	if reader := activePermissionReader(r.source); reader != nil {
		checked.judged, checked.permissionErr = readJudgedRequests(reader, j, row.InstanceID)
		checked.record(activeOutcome("permission_read", false, checked.permissionErr))
	} else {
		checked.record(activeCheckOutcome{Adapter: "permission_read", Result: "unavailable"})
	}
	if checked.permissionErr != nil {
		return
	}
	if row.State == store.StateCheckPermission && checked.judged != nil {
		_, result, repair := repairCheckPermissionRow(r.emit, r.source, row, checked.judged, j)
		checked.record(repair)
		err := repair.Err
		if err != nil {
			r.attempt(checked, outcomeReason(repair.Result))
			r.fallbackBusy = r.fallbackBusy || errors.Is(err, store.ErrStoreBusy)
			return
		}
		if result == CondApplied {
			if !r.refreshRow(checked) {
				return
			}
			row = checked.row
		}
	} else {
		checked.inapplicable("permission_repair")
	}
	r.captureSessionHistory(checked)
	var displayOutcome activeCheckOutcome
	var record displayRecord
	display, families, judged, busy := observeDisplay(r.source, r.view, r.settle, row, permissionRead{requests: checked.judged, outcome: &displayOutcome, record: &record})
	checked.display, checked.displayEvidence, checked.displayAttempt = display, record.evidence, record.attempt
	checked.readerDisplay = record.reader
	checked.displayRow = record.observed
	if judged != nil {
		checked.judged = judged
	}
	// The observation returns the families from its own commit. Retain those
	// values for every selected ancestor even if the final read is busy. This
	// uses no extra read and grants no checks of unselected family members.
	for id, family := range families {
		if member := r.byID[id]; member != nil {
			member.row.FamilyState = family
		}
	}
	checked.record(displayOutcome)
	_, canObservePane := r.source.(idleScreenStore)
	if row.PaneObservable() && (r.view.samplePane == nil || !canObservePane) {
		checked.record(activeCheckOutcome{Adapter: "display", Result: "unavailable"})
	}
	r.fallbackBusy = r.fallbackBusy || busy
	if checked.judged == nil {
		checked.record(activeCheckOutcome{Adapter: "permission_fallback", Result: "unavailable"})
	}
	if checked.judged != nil {
		open, unproven, _ := judgedSpawnInfos(checked.judged, j, row)
		slots := goneSlotsOf(nil, open, row.Agent, row.RelayMode, j.now())
		slots = goneSlotsOf(slots, unproven, row.Agent, row.RelayMode, j.now())
		if len(slots) == 0 {
			checked.inapplicable("permission_fallback")
		} else if r.fallbackBusy {
			checked.record(activeCheckOutcome{Adapter: "permission_fallback", Result: "unattempted", Err: store.ErrStoreBusy})
		}
		attempted, _, err := r.recordGone(j.now(), readerLockWait, slots)
		if len(slots) > 0 && !attempted && !r.fallbackBusy {
			checked.record(activeCheckOutcome{Adapter: "permission_fallback", Result: "unavailable"})
		}
		if attempted && err == nil {
			gone := map[int64]*time.Time{}
			for _, info := range open {
				gone[info.RequestID] = info.HookGoneAt
			}
			for _, info := range unproven {
				gone[info.RequestID] = info.HookGoneAt
			}
			for i, pr := range checked.judged.rows {
				if at := gone[pr.RequestID]; at != nil {
					checked.judged.rows[i].HookGoneAt = *at
				}
			}
		}
	}
}

// recordGone retains the original provider's optional recorder, including for
// requests first judged after the final refresh. Each request gets at most one
// eligible attempt in this invocation; a busy observation or fallback write
// suppresses subsequent fallback writes. This never repairs or answers a row.
func (r *activeReadStore) recordGone(at time.Time, maxWait time.Duration, slots []goneSlot) (bool, bool, error) {
	if r.fallbackBusy {
		return false, false, nil
	}
	eligible := make([]goneSlot, 0, len(slots))
	rows := map[string]*activeCheckedRow{}
	deliveries := map[int64]*RequestDelivery{}
	for _, slot := range slots {
		id := slot.d.fallbackRequest.InstanceID
		if checked := r.byID[id]; checked != nil && !r.fallbackTried[slot.id] && deliveries[slot.id] == nil {
			eligible = append(eligible, slot)
			rows[id] = checked
			deliveries[slot.id] = slot.d
		}
	}
	attempted, committed, err := recordGoneOutcome(r.source, at, maxWait, eligible)
	if attempted {
		for _, slot := range eligible {
			r.fallbackTried[slot.id] = true
		}
		for _, checked := range rows {
			outcome := activeOutcome("permission_fallback", committed, err)
			if committed && len(rows) > 1 {
				// The legacy recorder reports a batch result. It does not prove
				// that every selected row's observation was persisted.
				outcome.Result = "observed"
			}
			checked.record(outcome)
		}
		// Get can include one request in both open and unproven lists. Write
		// it once, but carry the recorded timestamp into both returned copies.
		for _, slot := range slots {
			if delivery := deliveries[slot.id]; delivery != nil {
				slot.d.HookGoneAt = delivery.HookGoneAt
			}
		}
	}
	r.fallbackBusy = errors.Is(err, store.ErrStoreBusy)
	return attempted, committed, err
}

// finish writes proof/terminal evidence only after all response reads. No read
// then queues behind an abandoned native COMMIT. Each row retains its outcome;
// one failed row never suppresses another selected row's persistence attempt.
func (r *activeReadStore) finish() error {
	first := r.projectionErr
	var staleCursorIDs []string
	for _, proof := range r.cursor {
		checked := r.byID[proof.Row.InstanceID]
		if checked.projectionErr != nil {
			continue
		}
		s, ok := r.source.(interface {
			MarkCursorMissingIfSameLaunch(Spawn, store.CursorRuntime) (string, CondResult, error)
			CanDeferCursorMissingWrite(error) bool
		})
		if !ok {
			checked.record(activeCheckOutcome{Adapter: "cursor_commit", Result: "unavailable"})
			continue
		}
		_, result, err := s.MarkCursorMissingIfSameLaunch(proof.Row, proof.Binding)
		outcome := activeOutcome("cursor_commit", result == CondApplied, err)
		if err == nil && result != CondApplied {
			checked.cursorRejected = true
			outcome.Result = "stale"
			if result == CondAbsent {
				outcome.Result = "absent"
			}
		}
		checked.record(outcome)
		checked.outcomes[len(checked.outcomes)-1].Sample = activeCheckSample{proof.Row.Snapshot, proof.Row.Identity, proof.Row.LifeNumber, proof.Row.ObservationVersion, proof.Row.PermissionEpoch, proof.Row.JSONLPath}
		// A rejected terminal write is the latest attempt for the stored row
		// list reports in place of the projected missing (cursorListFallbacks);
		// an applied one committed its own record. A failed write notes
		// nothing: status, get and get-many already projected; list falls back only
		// after a rejection.
		if err == nil && result != CondApplied {
			r.stateAttempt(checked, proof.Row, proof.Row.State, outcomeReason(outcome.Result))
		}
		if err != nil {
			r.stateAttempt(checked, proof.Row, store.StateMissing, outcomeReason(outcome.Result))
			if s.CanDeferCursorMissingWrite(err) {
				if p := r.view.active; p != nil && p.deferred != nil {
					p.deferred(proof.Row.InstanceID, err)
				}
			} else if first == nil {
				first = err
			}
		} else if result == CondApplied {
			r.missing.IDs = append(r.missing.IDs, proof.Row.InstanceID)
			emitMarkTick(r.emit, proof.Row.InstanceID, proof.Row.State, store.StateMissing, reasonProcAbsent, nil)
		} else if result == CondChanged {
			if reader, ok := r.source.(interface {
				RecoveryRows([]string, store.SettleRead) ([]Spawn, error)
			}); ok {
				rows, readErr := reader.RecoveryRows([]string{proof.Row.InstanceID}, r.settle)
				if readErr != nil && first == nil {
					first = readErr
				}
				if len(rows) == 1 && store.IsLiveState(rows[0].State) && rows[0].Identity.Token == proof.Row.Identity.Token && rows[0].LifeNumber == proof.Row.LifeNumber {
					staleCursorIDs = append(staleCursorIDs, proof.Row.InstanceID)
				}
			}
		}
	}
	if s, ok := r.source.(interface{ CursorMissingReadContextErr() error }); ok && first == nil {
		first = s.CursorMissingReadContextErr()
	}
	if s, ok := r.source.(InputProofStore); ok {
		for _, checked := range r.rows {
			if checked.proofRow == nil {
				continue
			}
			row := *checked.proofRow
			if row.Agent == store.AgentCursor || spawn.IsPaneOnly(row.Agent) || row.Identity.Token == "" {
				checked.inapplicable("native_proof")
				continue
			}
			proof, committed, err := reconcileInputProof(r.ctx, s, row)
			checked.proof = &proof
			checked.record(activeOutcome("native_proof", committed, err))
		}
	} else {
		for _, checked := range r.rows {
			if row := checked.proofRow; row != nil {
				if row.Agent == store.AgentCursor || spawn.IsPaneOnly(row.Agent) || row.Identity.Token == "" {
					checked.inapplicable("native_proof")
				} else {
					checked.record(activeCheckOutcome{Adapter: "native_proof", Result: "unavailable"})
				}
			}
		}
	}
	sort.Strings(r.missing.IDs)
	sort.Strings(r.missing.UnverifiedIDs)
	r.missing.Count, r.missing.Unverified = len(r.missing.IDs), len(r.missing.UnverifiedIDs)
	if first == nil && len(staleCursorIDs) > 0 {
		// Preserve single-row conflict errors without turning a rejected
		// proof into a selection-wide failure. A real read/write or caller
		// context error above still takes precedence over these local races.
		return fmt.Errorf("Cursor lost gateway changed during reconciliation: %w", &store.CursorMissingReadError{InstanceIDs: staleCursorIDs})
	}
	return first
}

// GetSpawn returns the selected row or its projection error; an unknown id is
// ErrSpawnNotFound.
func (r *activeReadStore) GetSpawn(id string) (Spawn, error) {
	if r.projectionErr != nil {
		return Spawn{}, r.projectionErr
	}
	if row := r.byID[id]; row != nil {
		// A single-row read still reports its own rejected Cursor projection.
		// List assembles the fixed selection directly, retaining older facts
		// for this row without suppressing independent selected results.
		var stale *store.CursorMissingReadError
		if errors.As(row.projectionErr, &stale) {
			return Spawn{}, row.projectionErr
		}
		return row.row, nil
	}
	return Spawn{}, fmt.Errorf("%w: %s", store.ErrSpawnNotFound, id)
}

// GetSpawnState returns the selected row's state through GetSpawn.
func (r *activeReadStore) GetSpawnState(id string) (string, error) {
	row, err := r.GetSpawn(id)
	return row.State, err
}

// GetSpawnSettled returns GetSpawn's projection without another settle read.
func (r *activeReadStore) GetSpawnSettled(id string, _ store.SettleRead) (Spawn, error) {
	return r.GetSpawn(id)
}

// SpawnStatusRow returns GetSpawn's projection without another settle read.
func (r *activeReadStore) SpawnStatusRow(id string, _ store.SettleRead) (Spawn, error) {
	return r.GetSpawn(id)
}

// ListSpawns returns the fixed selection, ignoring the supplied filters.
func (r *activeReadStore) ListSpawns(_ ListFilters) ([]Spawn, error) {
	if r.projectionErr != nil {
		return nil, r.projectionErr
	}
	out := make([]Spawn, 0, len(r.rows))
	for _, row := range r.rows {
		out = append(out, row.row)
	}
	return out, nil
}

// PermissionRequestsForSpawn returns checked requests, falling back to the
// source reader.
func (r *activeReadStore) PermissionRequestsForSpawn(id string) ([]PermissionRow, error) {
	checked := r.byID[id]
	if checked == nil {
		return nil, store.ErrSpawnNotFound
	}
	if checked.permissionErr != nil {
		return nil, checked.permissionErr
	}
	if checked.judged != nil {
		return checked.judged.rows, nil
	}
	if reader := activePermissionReader(r.source); reader != nil {
		return reader(id)
	}
	return nil, nil
}

// Preserve only the request readers the original provider offers. All paths
// feed readJudgedRequests, retaining its check-before-read hook sampling.
func activePermissionReader(source any) func(string) ([]PermissionRow, error) {
	if s, ok := source.(interface {
		PermissionRequestsForSpawnWithin(string, time.Duration) ([]PermissionRow, error)
	}); ok {
		return func(id string) ([]PermissionRow, error) { return s.PermissionRequestsForSpawnWithin(id, 0) }
	}
	if s, ok := source.(interface {
		PermissionRequestsForSpawn(string) ([]PermissionRow, error)
	}); ok {
		return s.PermissionRequestsForSpawn
	}
	if s, ok := source.(interface {
		OpenPermissionRequestsForSpawn(string) ([]PermissionRow, error)
	}); ok {
		return s.OpenPermissionRequestsForSpawn
	}
	return nil
}

// PermissionRequestsForSpawnWithin delegates to PermissionRequestsForSpawn,
// ignoring the wait.
func (r *activeReadStore) PermissionRequestsForSpawnWithin(id string, _ time.Duration) ([]PermissionRow, error) {
	return r.PermissionRequestsForSpawn(id)
}

// OpenPermissionRequestsForSpawn returns only requests that still await an
// answer.
func (r *activeReadStore) OpenPermissionRequestsForSpawn(id string) ([]PermissionRow, error) {
	rows, err := r.PermissionRequestsForSpawn(id)
	var out []PermissionRow
	for _, row := range rows {
		if row.AwaitsAnswer() {
			out = append(out, row)
		}
	}
	return out, err
}
func (r *activeReadStore) captureSessionHistory(checked *activeCheckedRow) {
	if !r.withHistory || checked.history != nil {
		return
	}
	if s, ok := r.source.(sessionHistorySnapshotReader); ok {
		row := checked.row
		history, err := s.ListSessionHistorySnapshot(row, 0)
		checked.history = &activeSessionHistory{row.Snapshot, row.Identity, row.LifeNumber, history, err}
		checked.record(activeOutcome("history", false, err))
	}
}

// ListSessionHistory reuses matching captured history or reads it from the
// source.
func (r *activeReadStore) ListSessionHistory(id string, life int64) ([]SessionHistoryEntry, error) {
	if checked := r.byID[id]; checked != nil && checked.row.LifeNumber == life {
		if history := checked.history; history != nil {
			if history.snapshot == checked.row.Snapshot && history.identity == checked.row.Identity && history.life == life {
				return history.rows, history.err
			}
		}
		if s, ok := r.source.(sessionHistorySnapshotReader); ok {
			return s.ListSessionHistorySnapshot(checked.row, 0)
		}
	}
	return readActiveSessionHistory(r.source, id, life)
}

func readActiveSessionHistory(source any, id string, life int64) ([]SessionHistoryEntry, error) {
	if s, ok := source.(interface {
		ListSessionHistoryWithin(string, int64, time.Duration) ([]SessionHistoryEntry, error)
	}); ok {
		return s.ListSessionHistoryWithin(id, life, 0)
	}
	return source.(GetStore).ListSessionHistory(id, life)
}

// ObserveNeedsIntelligence returns the selected row's captured display detail.
func (r *activeReadStore) ObserveNeedsIntelligence(row Spawn, _ []store.PermissionSample, _ time.Time, _ store.SettleRead) (store.DisplayDetail, map[string]string, error) {
	return r.byID[row.InstanceID].display, nil, nil
}

// ObserveIdleScreen returns the selected row's captured display detail.
func (r *activeReadStore) ObserveIdleScreen(row Spawn, _ store.PaneSample, _ time.Time, _ time.Duration, _ store.SettleRead) (store.DisplayDetail, map[string]string, error) {
	return r.byID[row.InstanceID].display, nil, nil
}

// activeRefresh never selects membership: IDs were fixed by the caller.
// delivery, when set, receives the covered rows' delivery facts from each
// row read's own read transaction (store.BusySendDeliveries).
func activeRefresh(source any, settle store.SettleRead, partial bool, delivery *store.BusySendDeliveries) func([]string, []store.CursorMissingProof) ([]Spawn, error) {
	return func(ids []string, proofs []store.CursorMissingProof) ([]Spawn, error) {
		s := source
		if projected, ok := source.(interface {
			WithCursorMissingReads([]store.CursorMissingProof) *store.CursorMissingReads
		}); ok && len(proofs) > 0 {
			s = projected.WithCursorMissingReads(proofs)
		}
		if partial {
			if reader, ok := s.(interface {
				RecoveryRowsWithDelivery([]string, store.SettleRead, *store.BusySendDeliveries) ([]Spawn, error)
			}); ok && delivery != nil {
				return reader.RecoveryRowsWithDelivery(ids, settle, delivery)
			}
			if reader, ok := s.(interface {
				RecoveryRows([]string, store.SettleRead) ([]Spawn, error)
			}); ok {
				return reader.RecoveryRows(ids, settle)
			}
		}
		if reader, ok := s.(ListStore); ok {
			return reader.ListSpawns(ListFilters{IDs: ids, Settle: settle, Delivery: delivery})
		}
		out := []Spawn{}
		for _, id := range ids {
			if reader, ok := s.(GetStore); ok {
				row, _, err := readSpawnSettled(reader, settle, id)
				if err != nil {
					return nil, err
				}
				out = append(out, row)
			} else if reader, ok := s.(permissionStatusReader); ok {
				row, err := reader.SpawnStatusRow(id, settle)
				if err != nil {
					return nil, err
				}
				out = append(out, row)
			}
		}
		return out, nil
	}
}
