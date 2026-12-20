package codexreadiness

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

type Coverage struct {
	Ordinary      bool   `json:"ordinary"`
	SeparateEnter bool   `json:"separate_enter"`
	NoInput       bool   `json:"no_input"`
	Immediate     bool   `json:"immediate"`
	Path          string `json:"first_read_path"`
	Case          string `json:"case"`
	Attempt       string `json:"attempt"`
	StartCommand  string `json:"start_command"`
	SendCommand   string `json:"send_command"`
	Lifecycle     bool   `json:"lifecycle"`
}

type AttemptResult struct {
	Attempt      string        `json:"attempt"`
	Phase        string        `json:"phase"`
	Result       runner.Result `json:"result"`
	SupersededBy string        `json:"superseded_by,omitempty"`
}

type Report struct {
	Schema             int                     `json:"schema"`
	Scope              string                  `json:"scope"`
	Verdict            runner.Verdict          `json:"verdict"`
	Campaign           Campaign                `json:"campaign"`
	Sources            []Provenance            `json:"attempt_sources"`
	Attempts           []AttemptResult         `json:"attempts"`
	Coverage           map[string]Coverage     `json:"immediate_coverage_by_kind"`
	PendingObserved    bool                    `json:"immediate_pending_observed"`
	WaitingObserved    bool                    `json:"waiting_observed"`
	PlannedWaiting     bool                    `json:"planned_waiting_observed"`
	ConcurrentObserved bool                    `json:"concurrent_observed"`
	ConcurrentAttempts int                     `json:"concurrent_attempts"`
	Counts             Counts                  `json:"counts"`
	Delays             []Delay                 `json:"delays"`
	DelaySummary       map[string]DelaySummary `json:"delay_summary"`
	Sizes              []Inventory             `json:"sizes"`
	ValidSizeCaptures  []string                `json:"valid_size_captures"`
	PollMilliseconds   int                     `json:"poll_milliseconds"`
	TimeConvention     string                  `json:"time_convention"`
}

func verdictResult(id string, expected, observed any, err error, refs ...string) runner.Result {
	r := runner.Result{SignalID: id, Status: "pass", Expected: expected, Observed: observed, Evidence: refs}
	if err != nil {
		r.Reason = err.Error()
		r.Status = "fail"
		if isMissing(err) {
			r.Status = "not_completed"
		}
	}
	return r
}

// Analyze reads captured, indexed files only. complete requests the combined
// items-1–5 matrix; even a pass never claims full SR-7.2 qualification.
func Analyze(roots []string, complete bool) Report {
	return analyzeForHome(roots, complete, runner.TestHome)
}

func analyzeForHome(roots []string, complete bool, home string) Report {
	report := Report{Schema: Schema, Scope: "selected-phases", Verdict: runner.Verdict{Schema: runner.Schema, Phase: "codex-readiness"}, Coverage: map[string]Coverage{}, PollMilliseconds: 250, TimeConvention: "VM UTC; first waiting status return minus first marker timestamp; actual sampling gaps retained"}
	if complete {
		report.Scope = "SR-7.2-items-1-5-only"
	}
	for _, k := range startKinds {
		report.Coverage[k] = Coverage{}
	}
	derived := map[string]runner.Result{}
	resultPhases := map[string]string{}
	resultAttempts := map[string]string{}
	completeAttempts := map[string]string{}
	cleanupObligations := map[string]bool{}
	var pendingCleanup, cleanupRuns []Loaded
	add := func(attempt, phase string, result runner.Result) {
		// A shared seed/case name in another phase is not a repair of this
		// phase. Cleanup obligations stay unique to their original attempt.
		if phase != "load" && phase != "items-1-5" && result.SignalID != phase && !strings.HasPrefix(result.SignalID, phase+"/") && !strings.HasPrefix(result.SignalID, "cleanup/") {
			result.SignalID = phase + "/" + result.SignalID
		}
		report.Attempts = append(report.Attempts, AttemptResult{Attempt: attempt, Phase: phase, Result: result})
		old, exists := derived[result.SignalID]
		// Compatible completed repairs can replace missing exercise; observed
		// contradictions are never erased by another attempt's success.
		if !exists || result.Status == "fail" || (old.Status != "fail" && result.Status == "pass") {
			derived[result.SignalID] = result
			resultPhases[result.SignalID] = phase
			resultAttempts[result.SignalID] = attempt
		}
	}
	seenLaunches := map[string]bool{}
	seenAttempts := map[string]string{}
	var waitingSkips, concurrentPhases []string
	// Choose the reference campaign and process its history independently of
	// import order. Load once, then use recorded start time with a path tie-break;
	// captures without a start time follow those with one. Unattributable or
	// contradictory loads retain their diagnostics and cannot select a campaign.
	type captureImport struct {
		loaded Loaded
		err    error
	}
	imports := make([]captureImport, 0, len(roots))
	for _, root := range roots {
		l, loadErr := loadForHome(root, home)
		imports = append(imports, captureImport{l, loadErr})
	}
	sort.Slice(imports, func(i, j int) bool {
		a, b := imports[i].loaded, imports[j].loaded
		if a.Manifest.Started.IsZero() != b.Manifest.Started.IsZero() {
			return !a.Manifest.Started.IsZero()
		}
		if !a.Manifest.Started.Equal(b.Manifest.Started) {
			return a.Manifest.Started.Before(b.Manifest.Started)
		}
		return a.Root < b.Root
	})
	for _, capture := range imports {
		l, loadErr := capture.loaded, capture.err
		root := l.Root
		if loadErr != nil && (!l.Attributable || !isMissing(loadErr)) {
			add(root, "load", verdictResult("load/"+root, "complete compatible indexed evidence", nil, loadErr))
			for _, problem := range l.Manifest.Problems {
				problem.SignalID = "load/" + root + "/runtime/" + problem.SignalID
				add(root, "load", problem)
			}
			continue
		}
		b := l.Bundle
		fingerprint := b.RunID + "/" + l.Manifest.Artifacts["raw/readiness.json"].SHA256
		if previous, ok := seenAttempts[b.Attempt]; ok {
			if previous != fingerprint {
				add(b.Attempt, b.Phase, verdictResult("attempt/"+b.Attempt, "immutable unique attempt", nil, errors.New("attempt identity reused for different evidence")))
			}
			continue
		}
		seenAttempts[b.Attempt] = fingerprint
		report.Sources = append(report.Sources, Provenance{b.Attempt, root, b.Kit, b.Product})
		if report.Campaign.ID == "" {
			report.Campaign = b.Campaign
			report.Verdict = runner.Verdict{Schema: runner.Schema, RunID: b.Campaign.ID, Phase: "codex-readiness", Candidate: l.Manifest.Candidate, ProviderVersion: b.Campaign.CodexVersion}
		} else if !reflect.DeepEqual(report.Campaign, b.Campaign) {
			add(b.Attempt, b.Phase, verdictResult("provenance/"+b.Attempt, "one compatible campaign", b.Campaign.ID, errors.New("incompatible run/product/provider evidence")))
			continue
		}
		// Missing-only load diagnostics belong to the compatible phase, not
		// to an evidence-directory obligation that no repair could satisfy.
		add(b.Attempt, b.Phase, verdictResult("evidence", "complete compatible indexed phase evidence", root, loadErr))
		if loadErr == nil && b.Cleanup {
			completeAttempts[b.Attempt] = b.Phase
		}
		if b.Counts.Validate() == nil {
			if report.Counts.Campaign == "" {
				report.Counts = b.Counts
			} else if err := mergeCounts(&report.Counts, b.Counts); err != nil {
				add(b.Attempt, b.Phase, verdictResult("budget", "monotonic cumulative counts", b.Counts, err))
			}
		}
		for _, problem := range l.Manifest.Problems {
			problem.SignalID = b.Phase + "/runtime/" + problem.SignalID
			add(b.Attempt, b.Phase, problem)
		}
		if len(l.Manifest.Problems) == 0 {
			add(b.Attempt, b.Phase, verdictResult(b.Phase+"/runtime/phase", "phase completed", nil, nil))
		}
		if !b.Cleanup {
			cleanupObligations["cleanup/"+b.Attempt] = true
			pendingCleanup = append(pendingCleanup, l)
			add(b.Attempt, b.Phase, verdictResult("cleanup/"+b.Attempt, "owned processes exited or proven never launched at campaign close", false, ErrMissing))
		}
		if b.Phase == "cleanup" {
			cleanupRuns = append(cleanupRuns, l)
		}
		if b.Phase == "setup" || b.Phase == "cleanup" {
			add(b.Attempt, b.Phase, verdictResult(b.Phase, "phase completed with retained evidence", b.Campaign.ID, nil))
			continue
		}
		if b.Phase == "waiting-path" && b.Skipped != "" {
			waitingSkips = append(waitingSkips, b.Attempt)
		}
		caseIDs := map[string]bool{}
		for _, c := range b.Cases {
			caseIDs[c.ID] = true
			if goalPhase(b.Phase) {
				continue
			}
			if c.Role == "startup" {
				add(b.Attempt, b.Phase, verdictResult(c.ID+"/startup", "owned startup fixture, required observed states, no unauthorized input and verified cleanup", c.Problem, checkStartup(l, c), c.Start.Stdout, c.After.IdentityRef))
				if c.Startup != nil && c.Startup.PersonOutcome != "" {
					add(b.Attempt, b.Phase, verdictResult(c.ID+"/trust-screen", "drawn trust screen before a person answer", c.Startup.PersonOutcome, checkPersonOutcome(l, c), c.Startup.PersonOutcomeRef))
				}
				continue
			}
			cov := report.Coverage[c.Kind]
			add(b.Attempt, b.Phase, verdictResult(c.ID+"/states", "no contradictory observed states", c.Problem, checkObservedStates(l, c)))
			if c.Before != nil && c.Before.Identity.Agent == "codex" {
				add(b.Attempt, b.Phase, verdictResult(c.ID+"/no-input-prefix", "no submission before First Input or pause", c.Before.RolloutRef, noSubmittedInput(l, c, *c.Before), c.Before.TrailRef, c.Before.RolloutRef))
			}
			if c.Form == "separate-enter" {
				add(b.Attempt, b.Phase, verdictResult(c.ID+"/no-enter-boundary", "no submission between text and Enter", c.AfterText, checkAfterText(l, c)))
			}
			if c.Form == "none" && c.Role != "seed-claude" {
				noInputErr := errors.Join(noSubmittedInput(l, c, c.After), noSubmittedInput(l, c, c.Ended))
				add(b.Attempt, b.Phase, verdictResult(c.ID+"/zero-input", "seed/lifecycle Start submitted no user input", c.Role, noInputErr, c.After.RolloutRef, c.Ended.RolloutRef))
			}
			if c.Role == "zero-turn" {
				add(b.Attempt, b.Phase, verdictResult(c.ID+"/zero-turn", "no-enter form/result, no submitted input, verified pause", c.Form, checkZeroTurn(l, c), c.After.TrailRef, c.After.RolloutRef, c.Ended.RolloutRef))
			}
			identityErr := checkCaseIdentity(l, c)
			add(b.Attempt, b.Phase, verdictResult(c.ID+"/identity", "same owned Start and indexed commands", c.After.Identity, identityErr, c.Start.Stdout))
			if identityErr != nil && !isMissing(identityErr) {
				continue
			}
			if c.After.Identity.Agent != "codex" {
				continue
			}
			add(b.Attempt, b.Phase, verdictResult(c.ID+"/exit", "pause and verified process exit", c.ExitedAt, checkExit(l, c), c.Pause.Stdout, c.Ended.IdentityRef))
			if c.Role == "matrix" && c.Form != "immediate" || c.Role == "lifecycle-start" {
				err := errors.Join(identityErr, checkNoInput(l, c))
				add(b.Attempt, b.Phase, verdictResult(c.ID+"/item1", "pending to readiness waiting without input", c.Before, err, c.After.TrailRef))
				cov.NoInput = cov.NoInput || err == nil
			}
			if c.Role == "matrix" || c.Role == "planned-waiting" {
				err := errors.Join(identityErr, checkInput(l, c))
				item := "item2"
				if c.Form == "immediate" || c.Role == "planned-waiting" {
					item = "item3"
				}
				add(b.Attempt, b.Phase, verdictResult(c.ID+"/"+item, "whole First Input, correct route result, working then waiting", c.Form, err, c.After.RolloutRef, c.After.TrailRef))
				if err == nil {
					switch c.Form {
					case "ordinary":
						if c.Role == "matrix" {
							cov.Ordinary = true
						}
					case "separate-enter":
						cov.SeparateEnter = true
					}
				}
				if c.Form == "immediate" && c.Role == "matrix" {
					path, pathErr := SendPath(l, c, 0)
					pathErr = errors.Join(pathErr, checkAdjacency(l, c))
					if err != nil {
						pathErr = errors.Join(pathErr, err)
					}
					add(b.Attempt, b.Phase, verdictResult(c.ID+"/immediate", "Start return followed by this Start's allow_pending First Input", path, pathErr, c.Start.Stdout))
					if pathErr == nil {
						cov.Immediate, cov.Path, cov.Case, cov.Attempt = true, path, c.ID, b.Attempt
						cov.StartCommand, cov.SendCommand = c.Start.Stdout, c.Sends[0].Stdout
						report.PendingObserved = report.PendingObserved || path == "pending"
						report.WaitingObserved = report.WaitingObserved || path == "waiting"
					}
				}
				if c.Role == "planned-waiting" {
					path, pathErr := SendPath(l, c, 0)
					if pathErr == nil && path != "waiting" {
						pathErr = ErrMissing
					}
					if c.Kind != "fresh" || c.Form != "ordinary" {
						pathErr = errors.New("planned waiting-path prompt has wrong Start/form")
					}
					pathErr = errors.Join(pathErr, err)
					add(b.Attempt, b.Phase, verdictResult("planned-waiting-path", "once-per-run fresh waiting-origin allow_pending prompt", path, pathErr, c.After.TrailRef))
					report.PlannedWaiting = report.PlannedWaiting || pathErr == nil
				}
			}
			if c.Role == "zero-turn" || c.Role == "matrix" && c.Form == "immediate" {
				report.ConcurrentAttempts++
				result, observed, err := Concurrent(l, c)
				if err != nil {
					result = verdictResult(c.ID+"/concurrent", "unambiguous VM send/move window", observed, err, c.After.TrailRef)
				}
				if observed || err != nil {
					add(b.Attempt, b.Phase, result)
				}
				report.ConcurrentObserved = report.ConcurrentObserved || observed && err == nil && result.Status == "pass"
			}
			launchKey := c.After.Identity.Store + "/" + c.After.Identity.Instance + "/" + c.After.Identity.Launch
			if !seenLaunches[launchKey] {
				d, err := MeasureDelay(l, c)
				add(b.Attempt, b.Phase, verdictResult(c.ID+"/item5", "marker to first waiting status return", d, err, c.After.LogRef))
				if err == nil {
					report.Delays = append(report.Delays, d)
					seenLaunches[launchKey] = true
				}
			}
			if c.Size != nil {
				err := ValidateInventory(l, c)
				add(b.Attempt, b.Phase, verdictResult(c.ID+"/sizes", "complete post-counted-turn metadata inventory", c.Size, err, c.Size.Ref))
				report.Sizes = append(report.Sizes, *c.Size)
				if err == nil {
					report.ValidSizeCaptures = append(report.ValidSizeCaptures, b.Attempt+"/"+c.Size.Ref)
				}
			}
			report.Coverage[c.Kind] = cov
		}
		if goalPhase(b.Phase) {
			for _, result := range checkGoals(l) {
				add(b.Attempt, b.Phase, result)
			}
		}
		for _, life := range b.Lifecycles {
			err := checkLifecycle(l, life)
			add(b.Attempt, b.Phase, verdictResult("lifecycle-"+life.Kind+"/item4", "pause/verified exit of first Start (resume's seed if it has no session); same-thread resume or explicit null session/transcript, no rollout and ErrNoSessionId; same-ID no-input reuse waiting", life, err))
			cov := report.Coverage[life.Kind]
			cov.Lifecycle = cov.Lifecycle || err == nil
			report.Coverage[life.Kind] = cov
		}
		if strings.HasPrefix(b.Phase, "lifecycle-") && len(b.Lifecycles) == 0 {
			add(b.Attempt, b.Phase, verdictResult(b.Phase+"/item4", "complete selected lifecycle chain", nil, ErrMissing))
		}
		if p, err := FindPhase(b.Phase); err == nil && b.Phase != "concurrent" && b.Phase != "cleanup" && !strings.HasPrefix(b.Phase, "lifecycle-") {
			for _, expected := range p.Cases {
				var err error
				if !caseIDs[expected] {
					err = ErrMissing
				}
				if b.Phase == "waiting-path" && b.Skipped != "" {
					continue
				}
				add(b.Attempt, b.Phase, verdictResult(expected+"/exercise", "selected case exercised", caseIDs[expected], err))
			}
		}
		if b.Phase == "concurrent" {
			concurrentPhases = append(concurrentPhases, b.Attempt)
		}
	}
	report.DelaySummary = SummarizeDelays(report.Delays)
	for _, attempt := range waitingSkips {
		var err error
		if !report.WaitingObserved {
			err = ErrMissing
		}
		add(attempt, "waiting-path", verdictResult("planned-waiting-skip", "captured immediate waiting-origin input makes the extra prompt unnecessary", report.WaitingObserved, err))
	}
	// Any compatible immediate or zero-turn case may supply this run-wide
	// witness. Resolve it after every import so input order does not change
	// whether a retained unobserved attempt still needs coverage.
	for _, attempt := range concurrentPhases {
		var err error
		if !report.ConcurrentObserved {
			err = ErrMissing
		}
		add(attempt, "concurrent", verdictResult("concurrent", "selected compatible captures supply a pending send/move overlap", report.ConcurrentAttempts, err))
	}
	if complete {
		if report.Campaign.ID == "" {
			add("aggregate", "items-1-5", verdictResult("campaign", "qualified setup evidence", nil, ErrMissing))
		}
		for _, kind := range startKinds {
			c := report.Coverage[kind]
			for _, item := range []struct {
				name string
				ok   bool
			}{{"item1", c.NoInput}, {"item2", c.Ordinary && c.SeparateEnter}, {"item3-immediate", c.Immediate}, {"item4", c.Lifecycle}, {"item5", report.DelaySummary[kind].Count > 0}} {
				var err error
				if !item.ok {
					err = ErrMissing
				}
				add("aggregate", "items-1-5", verdictResult(kind+"/"+item.name, "required kind coverage", item.ok, err))
			}
		}
		for _, item := range []struct {
			name string
			ok   bool
		}{{"item3-pending", report.PendingObserved}, {"item3-waiting", report.WaitingObserved || report.PlannedWaiting}, {"concurrent", report.ConcurrentObserved}, {"log-folder-size", len(report.ValidSizeCaptures) > 0}} {
			var err error
			if !item.ok {
				err = ErrMissing
			}
			add("aggregate", "items-1-5", verdictResult(item.name, "required run-wide observation", item.ok, err))
		}
	}
	// A complete same-phase attempt can supply the qualification coverage
	// missing from an earlier attempt, including optional zero-turn cases
	// that a shorter successful repair did not need. Keep the original
	// diagnostics in history and never supersede a failure or an old
	// attempt's unresolved process-cleanup obligation.
	for _, row := range report.Attempts {
		if row.Result.Status != "pass" {
			delete(completeAttempts, row.Attempt)
		}
	}
	// Resolving a never-launched or pane-only owner requires a later successful
	// campaign close, whose canonical path rechecked every owned process. A
	// passing lifecycle repair alone never removes this attempt's obligation.
	for _, prior := range pendingCleanup {
		if checkCleanupOwnership(prior) != nil {
			continue
		}
		var closed *Loaded
		for i := range cleanupRuns {
			candidate := &cleanupRuns[i]
			if completeAttempts[candidate.Bundle.Attempt] != "cleanup" || !candidate.Manifest.Started.After(prior.Manifest.Finished) || checkCleanupOwnership(*candidate) != nil {
				continue
			}
			if closed == nil || candidate.Bundle.Attempt < closed.Bundle.Attempt {
				closed = candidate
			}
		}
		if closed != nil {
			add(closed.Bundle.Attempt, "cleanup", verdictResult("cleanup/"+prior.Bundle.Attempt, "owned processes exited or proven never launched at campaign close", closed.Bundle.Attempt, nil, filepath.Join(prior.Root, "manifest.json"), filepath.Join(prior.Root, "commands.jsonl"), filepath.Join(closed.Root, "manifest.json")))
		}
	}
	completePhases := map[string]string{}
	for attempt, phase := range completeAttempts {
		if old := completePhases[phase]; old == "" || attempt < old {
			completePhases[phase] = attempt
		}
	}
	// A load-complete but unexercised capture is not a phase repair. In
	// particular, it cannot lend its prerequisite receipts to an otherwise
	// complete older attempt whose own prerequisites were missing.
	for _, row := range report.Attempts {
		id := row.Result.SignalID
		if id == row.Phase+"/evidence" && row.Result.Status == "not_completed" && completePhases[row.Phase] == "" && derived[id].Status != "fail" {
			derived[id] = row.Result
			resultPhases[id], resultAttempts[id] = row.Phase, row.Attempt
		}
	}
	for id, result := range derived {
		if result.Status == "not_completed" && !cleanupObligations[id] && completePhases[resultPhases[id]] != "" {
			delete(derived, id)
		}
	}
	for i := range report.Attempts {
		row := &report.Attempts[i]
		if row.Result.Status != "not_completed" || cleanupObligations[row.Result.SignalID] {
			continue
		}
		if result, ok := derived[row.Result.SignalID]; ok && result.Status == "pass" {
			row.SupersededBy = resultAttempts[row.Result.SignalID]
		} else if _, ok := derived[row.Result.SignalID]; !ok {
			row.SupersededBy = completePhases[row.Phase]
		}
	}
	keys := make([]string, 0, len(derived))
	for k := range derived {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		report.Verdict.Results = append(report.Verdict.Results, derived[k])
	}
	report.Verdict.NamedPremises = []runner.NamedPremise{{ID: "admission-order", Reference: "pkg/api/sendkeys_codex_readiness_test.go:TestSendKeysCodexReadinessAdmission", Reason: "deterministic before-admission race; live evidence observes only the call window"}, {ID: "scope", Reference: "t2.hm7.k7.o6", Reason: "items 1–5 only; Task 2 remains required for full SR-7.2"}}
	report.Verdict.Aggregate()
	return report
}

func AnalyzePhase(root string) runner.Verdict { return Analyze([]string{root}, false).Verdict }

func mergeCounts(current *Counts, next Counts) error {
	if err := next.Validate(); err != nil {
		return err
	}
	a, b := *current, next
	if a.Codex > b.Codex {
		a, b = b, a
	}
	if a.Campaign != b.Campaign || len(a.Charges) > len(b.Charges) || !reflect.DeepEqual(a.Charges, b.Charges[:len(a.Charges)]) && len(a.Charges) > 0 {
		return errors.New("counter histories diverge or were reset")
	}
	*current = b
	return nil
}

func readinessMove(e TrailEvent, instance string) bool {
	return e.Event == "ad.spawn.state_transition" && e.Instance == instance && e.Prior == "pending" && e.New == "waiting" && e.Trigger == "codex_ready" && e.Cause == "codex_tui_readiness_marker"
}

func checkCaseIdentity(l Loaded, c Case) error {
	if c.Start.Stdout == "" || c.After.Identity.Launch == "" {
		return ErrMissing
	}
	if !commandOK(c.Start) {
		return ErrMissing
	}
	if c.After.Identity.Instance == "" || c.After.Identity.Store != l.Bundle.Campaign.Store {
		return errors.New("wrong Start identity")
	}
	if c.After.IdentityRef == "" {
		return ErrMissing
	}
	if argValue(c.Start.Argv, "--instance-id") != c.After.Identity.Instance {
		return errors.New("Start command instance mismatch")
	}
	var beforeErr error
	if c.Before != nil {
		beforeErr = errors.Join(checkCaptureBinding(l, *c.Before), checkCaptureBinding(l, c.After))
		if beforeErr == nil && !c.Before.Identity.SameStart(c.After.Identity) {
			return errors.New("no-input boundary belongs to another Start")
		}
	}
	var endedErr error
	if c.Ended.Identity.Launch != "" {
		endedErr = errors.Join(checkCaptureBinding(l, c.After), checkCaptureBinding(l, c.Ended))
		if endedErr == nil && !c.Ended.Identity.SameStart(c.After.Identity) {
			return errors.New("pause boundary belongs to another Start")
		}
	}
	if len(c.After.Errors) != 0 {
		return errors.Join(ErrMissing, beforeErr, endedErr, checkStart(l, c))
	}
	return errors.Join(beforeErr, endedErr, checkStart(l, c), checkCaptureBinding(l, c.After))
}

func checkNoInput(l Loaded, c Case) error {
	var prefixErr error
	if c.Before == nil {
		prefixErr = ErrMissing
	} else {
		prefixErr = errors.Join(noSubmittedInput(l, c, *c.Before), checkReadinessEvidence(l, *c.Before))
		if c.Before.Record == nil || !c.Before.Record.Watched {
			prefixErr = errors.Join(prefixErr, ErrMissing)
		}
	}
	return errors.Join(prefixErr, checkNoInputStates(l, c), checkNoInputTrail(l, c))
}

func inputBoundary(c Case) time.Time {
	if len(c.Sends) > 0 {
		return c.Sends[0].Started
	}
	return c.Pause.Started
}

func checkNoInputStates(l Loaded, c Case) error {
	boundary := inputBoundary(c)
	if boundary.IsZero() {
		return ErrMissing
	}
	pending, waiting, source := false, false, false
	for _, s := range c.Samples {
		if s.Error != "" || checkSampleEvidence(l, s) != nil || !s.Identity.SameStart(c.After.Identity) || s.Command.Ended.After(boundary) {
			continue
		}
		if s.Unavailable != "" {
			return errors.New("unexpected readiness exclusion")
		}
		if s.State == "pending" && waiting {
			return errors.New("readiness regressed to pending before input")
		}
		if s.State == "pending" && !waiting {
			pending = true
		}
		if s.State == "waiting" {
			waiting = true
			source = source || s.EvidenceSource == "agent_log"
		}
		if s.State != "pending" && s.State != "waiting" {
			return errors.New("wrong state before First Input")
		}
	}
	if !pending || !waiting || !source {
		return ErrMissing
	}
	return nil
}

func checkNoInputTrail(l Loaded, c Case) error {
	if err := checkCaptureBinding(l, c.After); err != nil {
		return err
	}
	boundary := inputBoundary(c)
	if boundary.IsZero() {
		return ErrMissing
	}
	events, err := trailEvents(l, c.After.TrailRef)
	if err != nil {
		return err
	}
	move := false
	for _, e := range events {
		if e.Time.After(boundary) {
			continue
		}
		if readinessMove(e, c.After.Identity.Instance) {
			move = true
		}
		if e.Event == "ad.send_keys.called" || e.Trigger == "UserPromptSubmit" {
			return errors.New("input appeared inside no-input prefix")
		}
	}
	if !move {
		return ErrMissing
	}
	return nil
}

func noSubmittedInput(l Loaded, c Case, cap Capture) error {
	if err := checkCaptureBinding(l, cap); err != nil {
		return err
	}
	problems := []error{checkRolloutObservation(l, c, cap, false)}
	if len(cap.Errors) > 0 {
		problems = append(problems, ErrMissing)
	}
	events, err := trailEvents(l, cap.TrailRef)
	problems = append(problems, err)
	for _, event := range events {
		if event.Trigger == "UserPromptSubmit" {
			problems = append(problems, errors.New("unexpected UserPromptSubmit in zero-turn boundary"))
		}
	}
	if cap.RolloutRef == "" {
		if cap.Identity.Session != "" || cap.Identity.Transcript != "" || cap.RolloutBytes != 0 || c.Baseline != nil || c.Kind == "resume" {
			problems = append(problems, ErrMissing)
		}
	} else {
		t, err := checkedRollout(l, c, cap)
		problems = append(problems, err)
		if (err == nil || isMissing(err)) && (len(t.Users) != 0 || t.TurnStarts != 0 || t.Completed || len(t.Assistant) != 0) {
			problems = append(problems, errors.New("unexpected user message in zero-input boundary"))
		}
	}
	return errors.Join(problems...)
}

// checkedRollout needs the transcript's own binding and bytes, not unrelated
// counts, samples, readiness logs or login receipts.
func checkedRollout(l Loaded, c Case, cap Capture) (Transcript, error) {
	if err := checkCaptureBinding(l, cap); err != nil {
		return Transcript{}, err
	}
	raw, err := l.read(cap.RolloutRef)
	if err != nil {
		return Transcript{}, err
	}
	if cap.RolloutAbsent || cap.RolloutBytes != int64(len(raw)) {
		return Transcript{}, errors.New("rollout byte boundary or absence contradicts capture")
	}
	if c.Kind == "resume" && c.Baseline == nil {
		return Transcript{}, ErrMissing
	}
	if c.Baseline != nil {
		if err := checkCaptureBinding(l, *c.Baseline); err != nil {
			return Transcript{}, err
		}
		if _, err := l.read(c.Baseline.RolloutRef); err != nil {
			return Transcript{}, err
		}
	}
	return rolloutDelta(l.Root, l.Bundle.Campaign, cap, c.Baseline)
}

func checkWholeInput(l Loaded, c Case) error {
	t, err := checkedRollout(l, c, c.After)
	if err != nil && !isMissing(err) {
		return err
	}
	return errors.Join(err, verifyTranscriptInput(t, c))
}

func checkInput(l Loaded, c Case) error {
	return errors.Join(checkInputCharge(l, c), checkInputCommands(l, c), checkInputStates(l, c), checkWholeInputThroughExit(l, c), checkAfterText(l, c))
}

func checkAfterText(l Loaded, c Case) error {
	if c.Form != "separate-enter" {
		return nil
	}
	if c.AfterText == nil {
		return ErrMissing
	}
	cap := *c.AfterText
	var problems []error
	problems = append(problems, noSubmittedInput(l, c, cap))
	if c.After.Identity.Launch != "" && !cap.Identity.SameStart(c.After.Identity) {
		problems = append(problems, errors.New("no-enter boundary belongs to another Start"))
	}
	if len(c.Sends) == 0 || cap.Started.IsZero() || cap.Ended.IsZero() {
		problems = append(problems, ErrMissing)
	} else if cap.Ended.Before(cap.Started) || cap.Started.Before(c.Sends[0].Ended) || len(c.Sends) > 1 && cap.Ended.After(c.Sends[1].Started) {
		problems = append(problems, errors.New("no-enter capture is outside the text/Enter boundary"))
	}
	return errors.Join(problems...)
}

func checkInputCharge(l Loaded, c Case) error {
	if c.Count == nil || l.Bundle.Counts.Schema == 0 {
		return ErrMissing
	}
	chargeFound := false
	for _, charge := range l.Bundle.Counts.Charges {
		if charge.ID == c.Count.ID {
			chargeFound = reflect.DeepEqual(charge, *c.Count) && charge.Case == c.ID && charge.Attempt == l.Bundle.Attempt
		}
	}
	if !chargeFound {
		return errors.New("input has no matching persisted send count")
	}
	if len(c.Sends) > 0 && c.Count.At.After(c.Sends[len(c.Sends)-1].Started) {
		return errors.New("prompt count was recorded after input")
	}
	return nil
}

func checkInputCommands(l Loaded, c Case) error {
	want := 1
	if c.Form == "separate-enter" {
		want = 2
	}
	var problems []error
	if len(c.Sends) < want {
		problems = append(problems, ErrMissing)
	} else if len(c.Sends) > want {
		problems = append(problems, errors.New("extra sends in First Input case"))
	}
	for i, command := range c.Sends {
		problems = append(problems, checkInputCommand(l, c, i, command))
	}
	return errors.Join(problems...)
}

func checkInputCommand(l Loaded, c Case, index int, command runner.Command) error {
	if err := checkCommandRecord(l, command); err != nil {
		return err
	}
	if argValue(command.Argv, "--instance-id") != c.After.Identity.Instance {
		return errors.New("send targeted another instance")
	}
	text := c.Prompt
	if c.Form == "separate-enter" && index == 1 {
		text = ""
	}
	if argValue(command.Argv, "--text") != text {
		return errors.New("send text differs from expected whole input")
	}
	allow := c.Form == "immediate" || c.Role == "planned-waiting"
	if hasArg(command.Argv, "--allow-pending") != allow || hasArg(command.Argv, "--no-enter") != (c.Form == "separate-enter" && index == 0) {
		return errors.New("send form/allow_pending differs from assigned case")
	}
	var problems []error
	problems = append(problems, checkCommandEvidence(l, command))
	event, eventErr := sendEvent(l, c, index)
	problems = append(problems, eventErr)
	if eventErr == nil && event.AllowPending != allow {
		problems = append(problems, errors.New("trail allow_pending contradicts command"))
	}
	if eventErr == nil && c.Form != "immediate" && event.RowState != "waiting" {
		if c.Role == "planned-waiting" {
			problems = append(problems, ErrMissing)
		} else {
			problems = append(problems, errors.New("waiting input took another first-read path"))
		}
	}
	data, err := l.commandReply(command)
	problems = append(problems, err)
	form := "ordinary"
	if c.Form == "separate-enter" {
		form = "manual"
	}
	if err == nil {
		matches := l.Bundle.Campaign.Contract.ResultMatches(event.RowState, form, command, data)
		if eventErr != nil {
			// Without route proof, a result rejected on both routes is still
			// a contradiction. An otherwise legal result remains incomplete.
			matches = l.Bundle.Campaign.Contract.ResultMatches("pending", form, command, data) || l.Bundle.Campaign.Contract.ResultMatches("waiting", form, command, data)
		}
		if !matches {
			problems = append(problems, errors.New("send result violates tested-release path profile"))
		}
	}
	if eventErr == nil && (command.ExitCode == 0 && event.Outcome != "ok" || command.ExitCode != 0 && event.Outcome != "ErrSubmissionUnconfirmed") {
		problems = append(problems, errors.New("trail outcome contradicts send result"))
	}
	return errors.Join(problems...)
}

func checkInputStates(l Loaded, c Case) error {
	if len(c.Sends) == 0 {
		return ErrMissing
	}
	var problems []error
	if c.Form != "immediate" {
		ready := false
		for _, sample := range c.Samples {
			if sample.Error == "" && checkSampleEvidence(l, sample) == nil && sample.Identity.SameStart(c.After.Identity) && sample.State == "waiting" && !sample.Command.Ended.After(c.Sends[0].Started) {
				ready = true
			}
		}
		if c.Before == nil || !ready {
			problems = append(problems, ErrMissing)
		}
	}
	working, waiting := false, false
	for _, s := range c.Samples {
		if s.Error != "" || checkSampleEvidence(l, s) != nil || !s.Identity.SameStart(c.After.Identity) || s.Command.Started.Before(c.Sends[len(c.Sends)-1].Started) {
			continue
		}
		if s.State == "working" {
			working = true
		}
		if s.State == "waiting" && working {
			waiting = true
		}
		if s.Unavailable != "" || s.State == "ask_user" || s.State == "check_permission" || s.State == "ended" || s.State == "missing" {
			problems = append(problems, errors.New("wrong state during First Input"))
		}
	}
	if !working || !waiting {
		problems = append(problems, ErrMissing)
	}
	return errors.Join(problems...)
}

func checkLifecycle(l Loaded, life Lifecycle) error {
	var problems []error
	if l.Bundle.Phase != "lifecycle-"+life.Kind {
		problems = append(problems, errors.New("lifecycle kind differs from selected phase"))
	}
	cases := map[string]Case{}
	for _, c := range l.Bundle.Cases {
		cases[c.ID] = c
	}
	first, haveFirst := cases[life.Start]
	if !haveFirst {
		problems = append(problems, ErrMissing)
	} else {
		// Only resume's no-session branch can use this phase's Codex seed
		// instead of a lifecycle Start; all of its evidence checks still apply.
		noSessionSeed := life.Kind == "resume" && life.NoSession != nil && first.Role == "seed-codex" && first.Kind == "fresh"
		if !noSessionSeed && (first.Role != "lifecycle-start" || first.Kind != life.Kind) {
			problems = append(problems, errors.New("wrong lifecycle first Start"))
		}
		problems = append(problems, checkCaseIdentity(l, first), checkNoInput(l, first), checkExit(l, first))
		if life.NoSession != nil {
			problems = append(problems, checkNoSessionEvidence(l, first))
		} else if first.Ended.Identity.Session == "" || first.Ended.Identity.Transcript == "" || first.Ended.RolloutRef == "" {
			problems = append(problems, ErrMissing)
		}
	}
	if life.NoSession != nil {
		problems = append(problems, checkCommandEvidence(l, *life.NoSession))
		if life.NoSession.Timeout || life.NoSession.SpawnError != "" || life.NoSession.ExitCode < 0 {
			problems = append(problems, ErrMissing)
		}
		if checkCommandRecord(l, *life.NoSession) == nil && life.NoSession.ExitCode == 0 {
			problems = append(problems, errors.New("no-session branch contradicts saved conversation or public result"))
		}
		if checkCommandRecord(l, *life.NoSession) == nil && haveFirst {
			args := []string{filepath.Join(l.Bundle.Campaign.Home, ".config/agent-director/bin/agent-director"), "resume", "--instance-id", first.Ended.Identity.Instance}
			if !reflect.DeepEqual(life.NoSession.Argv, args) {
				problems = append(problems, errors.New("no-session command did not resume the ended instance"))
			}
		}
		data, err := l.read(life.NoSession.Stderr)
		problems = append(problems, err)
		if err == nil {
			var reply struct {
				Name string `json:"err_name"`
			}
			if json.Unmarshal(data, &reply) != nil || reply.Name != "ErrNoSessionId" {
				problems = append(problems, errors.New("no-session branch contradicts saved conversation or public result"))
			}
		}
		// Explicit absence plus ErrNoSessionId covers a Start (or resume's seed)
		// with no saved conversation; a saved seed still requires a resume Start.
	} else if resumed, ok := cases[life.Resume]; !ok {
		problems = append(problems, ErrMissing)
	} else {
		if resumed.Role != "lifecycle-resumed" || haveFirst && first.Ended.Identity.Session != "" && resumed.Ended.Identity.Session != "" && resumed.Ended.Identity.Session != first.Ended.Identity.Session {
			problems = append(problems, errors.New("lifecycle resume lost conversation"))
		}
		problems = append(problems, checkCaseIdentity(l, resumed), checkNoInput(l, resumed), checkExit(l, resumed), noSubmittedInput(l, resumed, resumed.Ended))
	}
	if reused, ok := cases[life.Reuse]; !ok {
		problems = append(problems, ErrMissing)
	} else {
		if reused.Role != "lifecycle-reused" || haveFirst && first.After.Identity.Instance != "" && reused.After.Identity.Instance != "" && reused.After.Identity.Instance != first.After.Identity.Instance {
			problems = append(problems, errors.New("lifecycle reuse targets another instance"))
		}
		problems = append(problems, checkCaseIdentity(l, reused), checkNoInput(l, reused), checkExit(l, reused))
		if life.NoSession != nil {
			problems = append(problems, checkNoSessionEvidence(l, reused))
		}
	}
	return errors.Join(problems...)
}

func checkNoSessionEvidence(l Loaded, c Case) error {
	var problems []error
	// Normalized identities turn both missing fields and nulls into empty
	// strings. Only explicit nulls in the bound raw row prove absence.
	data, err := l.read(c.Ended.IdentityRef)
	problems = append(problems, err)
	if err == nil {
		var snapshot runner.Snapshot
		if json.Unmarshal(data, &snapshot) != nil || len(snapshot.Tables["spawns"]) != 1 {
			problems = append(problems, errors.New("invalid identity snapshot"))
		} else {
			for _, field := range []string{"session_id", "jsonl_path"} {
				if value, present := snapshot.Tables["spawns"][0][field]; !present || value != nil {
					problems = append(problems, ErrMissing)
				}
			}
		}
	}
	for _, cap := range []*Capture{c.Before, &c.After, &c.Ended} {
		if cap == nil {
			problems = append(problems, ErrMissing)
			continue
		}
		problems = append(problems, checkCaptureEvidence(l, *cap), checkRolloutObservation(l, c, *cap, true))
		if cap.Identity.Session != "" || cap.Identity.Transcript != "" {
			problems = append(problems, errors.New("no-session branch contradicts saved conversation or public result"))
		}
		if cap.RolloutRef != "" || cap.RolloutBytes != 0 {
			problems = append(problems, errors.New("no-session Start recorded a rollout"))
		}
		if cap.Started.IsZero() || cap.Ended.IsZero() || c.Start.Started.IsZero() || c.ExitedAt.IsZero() {
			problems = append(problems, ErrMissing)
		} else if cap.Started.Before(c.Start.Started) || cap.Ended.Before(cap.Started) || cap.Ended.After(c.ExitedAt) {
			problems = append(problems, errors.New("no-session rollout boundary is outside the Start window"))
		}
	}
	return errors.Join(problems...)
}

func argValue(args []string, key string) string {
	for i, arg := range args {
		if arg == key && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}
func hasArg(args []string, key string) bool {
	for _, arg := range args {
		if arg == key {
			return true
		}
	}
	return false
}
