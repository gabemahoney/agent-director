package codexreadiness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/google/uuid"
)

type exercise struct {
	r        *runner.Run
	c        Campaign
	o        Options
	b        *Bundle
	rollouts map[string]*rolloutObserver

	// goalEnvironment supplies launch-environment observation to the goal and
	// rollout checks. Nil uses tmux; caller tests supply their temporary launch
	// environment rather than replacing either resolver.
	goalEnvironment spawn.CodexGoalEnvironment

	// resumeArgv reads only the live owned process's argv bytes. Nil uses the
	// bounded no-follow procfs reader. Caller tests reuse this seam while
	// retaining process-liveness, saved-session and evidence checks.
	resumeArgv func(Identity) ([]byte, error)

	// personBeforePublish checkpoints the real initial-request publication.
	// Nil preserves production behavior; tests inspect the staged file here.
	personBeforePublish func(string) error
}

type Receipt struct {
	Schema   int    `json:"schema"`
	Campaign string `json:"campaign"`
	Attempt  string `json:"attempt"`
	Evidence string `json:"evidence"`
	Finished bool   `json:"finished"`
	Exited   bool   `json:"exited"`
}

func RunSetup(ctx context.Context, r *runner.Run, o Options) (runner.Verdict, error) {
	b := Bundle{Schema: Schema, RunID: r.Manifest.RunID, Attempt: o.Attempt, Phase: "setup", PollMilliseconds: 250}
	r.Finalize = func(context.Context) error { return r.Evidence.JSON("raw/readiness.json", b) }
	return r.ExecutePhase(ctx, func(ctx context.Context, r *runner.Run) error {
		c, err := Setup(ctx, r, o)
		b.Campaign = c
		b.Kit, b.Product = c.Kit, c.Product
		if err == nil {
			b.Counts, err = LoadCounts(c)
			b.Cleanup = true
		}
		return err
	}, func(root string) runner.Verdict {
		return analyzeForHome([]string{root}, false, o.expectedHome()).Verdict
	})
}

// RunPhase is the only live entry, with one campaign lock and the shared
// deadline/cleanup/finalization path on every return, error or panic.
func RunPhase(ctx context.Context, r *runner.Run, o Options) (runner.Verdict, error) {
	c, err := loadCampaignAt(o.scopeRoot(), o.Root)
	if err != nil {
		return runner.Verdict{}, err
	}
	lock, err := lockCampaignAt(o.scopeRoot(), o.Root)
	if err != nil {
		return runner.Verdict{}, err
	}
	defer lock.Close()
	if o.Attempt == "" || filepath.Base(o.Attempt) != o.Attempt || strings.ContainsAny(o.Attempt, ".\\\r\n\t") {
		return runner.Verdict{}, errors.New("attempt must be a fresh simple identifier")
	}
	if _, err = FindPhase(o.Phase); err != nil {
		return runner.Verdict{}, err
	}
	if err = os.MkdirAll(filepath.Join(c.Root, "attempts"), 0700); err != nil {
		return runner.Verdict{}, err
	}
	receipt := Receipt{Schema: Schema, Campaign: c.ID, Attempt: o.Attempt, Evidence: r.Evidence.Root}
	if err = writeJSON(filepath.Join(c.Root, "attempts", o.Attempt+"-started.json"), receipt); err != nil {
		return runner.Verdict{}, err
	}
	b := Bundle{Schema: Schema, RunID: r.Manifest.RunID, Attempt: o.Attempt, Phase: o.Phase, Campaign: c, Kit: c.Kit, Product: c.Product, PollMilliseconds: 250}
	e := &exercise{r: r, c: c, o: o, b: &b}
	r.LaunchArtifacts = true
	// The legacy runner's observed counter is Claude-only. Our independent
	// persistent counter owns Codex sends; no Claude turn is authorized.
	r.Manifest.TurnBudget = 0
	r.Manifest.Candidate = c.Kit.BaseCommit + "/" + c.Kit.SnapshotTree
	r.Manifest.ProviderVersion = c.ClaudeVersion
	r.Finalize = func(ctx context.Context) error {
		b.Cleanup = true
		for _, owned := range r.Manifest.Owned {
			if !owned.Exited {
				b.Cleanup = false
			}
		}
		n, loadErr := LoadCounts(c)
		b.Counts = n
		receipt.Finished, receipt.Exited = true, b.Cleanup
		return errors.Join(loadErr, r.Evidence.JSON("raw/readiness.json", b), writeJSON(filepath.Join(c.Root, "attempts", o.Attempt+"-finished.json"), receipt))
	}
	return r.ExecutePhase(ctx, func(ctx context.Context, r *runner.Run) error {
		if o.Phase == "cleanup" {
			return e.closeCampaign(ctx)
		}
		if err := verifyCampaign(ctx, r, c, o); err != nil {
			return err
		}
		var err error
		b.Kit, err = runner.VerifyKit(r.Kit)
		if err != nil {
			return err
		}
		if err = readJSON(r.Kit, "qualification/source.json", &b.Product); err != nil {
			return err
		}
		if err := r.KeepServer(ctx, c.CWD); err != nil {
			return err
		}
		return e.dispatch(ctx)
	}, func(root string) runner.Verdict {
		return analyzeForHome(append(append([]string{}, o.Imports...), root), false, o.expectedHome()).Verdict
	})
}

func (e *exercise) dispatch(ctx context.Context) error {
	if goalPhase(e.o.Phase) {
		return e.goals(ctx)
	}
	if startupCase(e.o.Phase) {
		return e.startup(ctx)
	}
	if strings.HasPrefix(e.o.Phase, "lifecycle-") {
		return e.lifecycle(ctx, strings.TrimPrefix(e.o.Phase, "lifecycle-"))
	}
	if e.o.Phase == "concurrent" {
		return e.concurrent(ctx)
	}
	if e.o.Phase == "waiting-path" {
		return e.waitingPath(ctx)
	}
	kind, form := caseKind(e.o.Phase)
	id := "live-" + e.r.Manifest.RunID + "-" + uuid.NewString()
	if kind == "fresh" {
		seed, err := e.start(ctx, id, "fresh", form, "matrix", nil, "")
		if err != nil {
			return err
		}
		_, err = e.start(ctx, id, "resume", form, "matrix", &seed.Ended, seed.Nonce)
		return err
	}
	if err := e.seed(ctx, id, kind); err != nil {
		return err
	}
	_, err := e.start(ctx, id, kind, form, "matrix", nil, "")
	return err
}

func (e *exercise) seed(ctx context.Context, id, kind string) error {
	agent := "codex"
	if kind == "reuse-claude" {
		agent = "claude"
	}
	_, err := e.start(ctx, id, "fresh", "none", "seed-"+agent, nil, "")
	return err
}

func (e *exercise) start(ctx context.Context, id, kind, form, role string, baseline *Capture, nonce string) (result Case, err error) {
	ctx, cancel := context.WithTimeout(ctx, CaseLimit)
	defer cancel()
	r := e.r
	caseID := kind + "-" + form
	if role != "matrix" {
		caseID = role + "-" + kind + "-" + form
	}
	if role == "goal-fixture" {
		caseID = e.o.Phase + "-fixture"
	}
	if role == "planned-waiting" {
		caseID = "fresh-waiting-path"
	}
	if nonce == "" {
		nonce = "word" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	}
	item := Case{ID: caseID, Kind: kind, Form: form, Role: role, Baseline: baseline, Nonce: nonce}
	if form != "none" {
		item.Prompt = "Remember the word " + nonce + ". Reply with only " + nonce + ". Do not use tools."
		if kind == "resume" {
			item.Prompt = "Reply with only the word I asked you to remember earlier. Do not use tools."
		}
	}
	label := fmt.Sprintf("case-%02d", len(e.b.Cases)+1)
	defer func() {
		if err != nil && item.After.Identity.Launch == "" {
			inspection, done := r.InspectionContext(ctx)
			if current, _, captureErr := ReadIdentity(inspection, e.c, id); captureErr == nil {
				item.After = e.collect(inspection, e.c, current, label+"-partial", item.Start.Started)
			}
			done()
		}
		if err != nil {
			item.Problem = err.Error()
		}
		e.b.Cases = append(e.b.Cases, item)
		result = item
	}()
	agent, template := "codex", e.c.CodexTemplate
	if role == "seed-claude" {
		agent, template = "claude", e.c.ClaudeTemplate
	}
	r.Manifest.Owned = append(r.Manifest.Owned, runner.Owned{Agent: agent, InstanceID: id, Socket: r.Socket, CWD: e.c.CWD, Started: r.Now().UTC(), AllowPaneExit: goalNoInputCase(e.o.Phase, item)})
	ownedIndex := len(r.Manifest.Owned) - 1
	p := startPoller(ctx, r, e.c, id, label)
	defer func() { item.Samples = p.stop() }()
	args := []string{"spawn", "--instance-id", id, "--agent", agent, "--template", template}
	if kind == "resume" {
		args = []string{"resume", "--instance-id", id}
	} else if kind != "fresh" {
		args = append(args, "--reuse-finished")
	}
	var observer *rolloutObserver
	if agent == "codex" {
		observer, err = e.observeStart(ctx, e.c, id, label, nil, baseline)
		if err != nil {
			return item, err
		}
	}
	item.Start, _, err = r.AD(ctx, label+"-start", args...)
	if observer != nil {
		observer.start = item.Start
	}
	item.Operations = append(item.Operations, Operation{Kind: "start", Command: item.Start.Stdout})
	if err != nil {
		return item, err
	}
	// The immediate send is the next foreground product operation. The status
	// poller is already running and supplies no gate or identity read to it.
	if form == "immediate" {
		if err = e.send(ctx, &item, label, id, item.Prompt, true, false, true); err != nil {
			return item, err
		}
	}
	identity, snapshot, err := ReadIdentity(ctx, e.c, id)
	if err != nil {
		return item, err
	}
	if err = r.BindOwned(snapshot); err != nil {
		return item, err
	}
	if err = r.CheckTurnBudget(); err != nil {
		return item, err
	}
	if form != "immediate" {
		item.Operations = append(item.Operations, Operation{Kind: "wait-ready"})
		if err = awaitSamples(ctx, r, p, identity, item.Start.Started, false); err != nil {
			return item, err
		}
		before := e.collect(ctx, e.c, identity, label+"-before", item.Start.Started)
		item.Before = &before
		if len(before.Errors) != 0 {
			return item, errors.New("pre-input capture incomplete")
		}
		if agent == "codex" {
			loaded := Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}
			if err = noSubmittedInput(loaded, item, before); err != nil {
				return item, err
			}
		}
		if form == "ordinary" || form == "separate-enter" {
			allow := role == "planned-waiting"
			if err = e.send(ctx, &item, label, id, item.Prompt, allow, form == "separate-enter", form != "separate-enter"); err != nil {
				return item, err
			}
			if form == "separate-enter" {
				textCommand := item.Sends[len(item.Sends)-1]
				data, readErr := runner.Read(r.Evidence.Root, textCommand.Stdout)
				if readErr != nil {
					return item, readErr
				}
				if !e.c.Contract.ResultMatches("waiting", "manual", textCommand, data) {
					return item, errors.New("no-enter send did not return documented success")
				}
				afterText := e.collect(ctx, e.c, identity, label+"-after-text", item.Start.Started)
				item.AfterText = &afterText
				loaded := Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}
				if err = noSubmittedInput(loaded, item, afterText); err != nil {
					return item, err
				}
				if err = e.send(ctx, &item, label, id, "", false, false, true); err != nil {
					return item, err
				}
			}
		}
	}
	if form != "none" {
		first := item.Sends[len(item.Sends)-1].Started
		if err = awaitSamples(ctx, r, p, identity, first, true); err != nil {
			return item, err
		}
	}
	item.After = e.collect(ctx, e.c, identity, label+"-after", item.Start.Started)
	if len(item.After.Errors) != 0 {
		return item, errors.New("post-input capture incomplete")
	}
	if goalNoInputCase(e.o.Phase, item) {
		if err = e.captureResumeArgv(ctx, &item, label); err != nil {
			return item, err
		}
	}
	if form == "none" && agent == "codex" {
		loaded := Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}
		if err = noSubmittedInput(loaded, item, item.After); err != nil {
			return item, err
		}
	}
	if form != "none" {
		if err = VerifyWholeInput(r.Evidence.Root, e.c, item); err != nil {
			return item, err
		}
		if kind == "fresh" && form == "ordinary" && role == "matrix" && item.Count != nil {
			v := InventoryLogFolder(ctx, e.c, item.After.Identity, item.ID, item.Count.ID, r.Now)
			v.Ref = "raw/" + label + "-sizes.json"
			item.Size = &v
			if err = r.Evidence.JSON(v.Ref, v); err != nil {
				return item, err
			}
		}
	}
	// Stop the poller before the pause control so no control-induced samples
	// can be mistaken for the measured no-input/turn boundaries.
	item.Samples = p.stop()
	if _, err = e.rebindOwner(ctx, e.c, item.After.Identity); err != nil {
		return item, err
	}
	item.Operations = append(item.Operations, Operation{Kind: "pause"})
	item.Pause, _, err = r.AD(ctx, label+"-pause", "pause", "--instance-id", id)
	if err != nil {
		inspection, cancel := r.InspectionContext(ctx)
		item.Ended = e.collect(inspection, e.c, identity, label+"-pause-error", item.Start.Started)
		cancel()
		return item, errors.Join(err, e.pauseOutcome(item))
	}
	item.Ended = e.collect(ctx, e.c, identity, label+"-ended", item.Start.Started)
	if err = e.pauseOutcome(item); err != nil {
		return item, err
	}
	if len(item.Ended.Errors) != 0 {
		return item, errors.New("pause capture incomplete")
	}
	if form == "none" && agent == "codex" {
		loaded := Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}
		if err = noSubmittedInput(loaded, item, item.Ended); err != nil {
			return item, err
		}
	}
	if form != "none" {
		loaded := Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}
		if err = checkWholeInputThroughExit(loaded, item); err != nil {
			if !isMissing(err) {
				r.Problem(item.ID+"/input", "fail", err)
			}
			return item, err
		}
	}
	if item.Ended.Identity.State != "ended" {
		return item, errors.New("pause did not end owned launch")
	}
	if err = e.markExited(ctx, &item, ownedIndex); err != nil {
		return item, err
	}
	if err = r.CheckTurnBudget(); err != nil {
		return item, err
	}
	return item, nil
}

func (e *exercise) send(ctx context.Context, item *Case, label, id, text string, allow, noEnter, counted bool) error {
	if counted {
		share := "planned"
		if e.o.Repair {
			previous, err := LoadCounts(e.c)
			if err != nil {
				return err
			}
			for _, charge := range previous.Charges {
				if charge.Case == item.ID && charge.Share == "planned" {
					share = "repair"
				}
			}
		}
		if item.Role == "planned-waiting" {
			share = "waiting"
		}
		if item.Role == "goal-fixture" {
			share = e.taskTwoShare(e.o.Phase)
		}
		n, charge, err := ChargeSend(e.c, item.ID, e.o.Attempt, share, "codex", e.r.Now())
		if err != nil {
			return err
		}
		e.b.Counts, item.Count = n, &charge
	}
	args := []string{"send-keys", "--instance-id", id, "--text", text}
	if allow {
		args = append(args, "--allow-pending")
	}
	if noEnter {
		args = append(args, "--no-enter")
	}
	command, _, err := e.r.AD(ctx, label+"-send", args...)
	item.Sends = append(item.Sends, command)
	item.Operations = append(item.Operations, Operation{Kind: "send", Command: command.Stdout})
	if noEnter && err != nil {
		return err
	}
	if err != nil {
		// An uncertain fallback may still finish its counted turn. Observe it
		// once; never replay or convert a later reply into transport success.
		data, readErr := runner.Read(e.r.Evidence.Root, command.Stderr)
		if readErr != nil {
			return errors.Join(err, readErr)
		}
		var outcome struct {
			Name    string `json:"err_name"`
			Details struct {
				Keys      bool   `json:"keys_sent"`
				Confirmed bool   `json:"submission_confirmed"`
				Outcome   string `json:"outcome"`
			} `json:"err_details"`
		}
		if json.Unmarshal(data, &outcome) == nil && outcome.Name == "ErrSubmissionUnconfirmed" && outcome.Details.Keys && !outcome.Details.Confirmed && outcome.Details.Outcome == "" {
			return nil
		}
	}
	return err
}

func (e *exercise) lifecycle(ctx context.Context, kind string) error {
	id := "live-" + e.r.Manifest.RunID + "-lifecycle"
	var first Case
	var baseline *Capture
	if kind != "fresh" {
		seedKind := kind
		if kind == "resume" {
			seedKind = "reuse-codex"
		}
		if err := e.seed(ctx, id, seedKind); err != nil {
			return err
		}
		if kind == "resume" {
			first = e.b.Cases[len(e.b.Cases)-1]
			b := first.Ended
			baseline = &b
		}
	}
	// A zero-input seed may save no conversation. Keep that seed as the first
	// Start and record the resume refusal below without owning a phantom launch.
	if kind != "resume" || first.Ended.Identity.Session != "" {
		var err error
		first, err = e.start(ctx, id, kind, "none", "lifecycle-start", baseline, "")
		if err != nil {
			return err
		}
	}
	l := Lifecycle{Kind: kind, Start: first.ID}
	defer func() { e.b.Lifecycles = append(e.b.Lifecycles, l) }()
	if first.Ended.Identity.Session == "" {
		// Even an errored resume may have launched. Canonical cleanup must
		// bind and stop it, or retain this unresolved obligation and runtime.
		ownedIndex := len(e.r.Manifest.Owned)
		e.r.Manifest.Owned = append(e.r.Manifest.Owned, runner.Owned{Agent: "codex", InstanceID: id, Socket: e.r.Socket, CWD: e.c.CWD, Started: e.r.Now().UTC()})
		command, _, callErr := e.r.AD(ctx, "lifecycle-no-session", "resume", "--instance-id", id)
		l.NoSession = &command
		if callErr == nil {
			return errors.New("resume unexpectedly succeeded without a session; inspect before continuation")
		}
		proven, readErr := provenNoSessionRefusal(command, func(ref string) ([]byte, error) {
			return runner.Read(e.r.Evidence.Root, ref)
		})
		if !proven {
			return errors.Join(callErr, readErr, errors.New("resume refusal unproven; inspect before continuation"))
		}
		// ErrNoSessionId is returned before a launch is created. Only that
		// proven refusal removes the provisional owner; no phantom is saved.
		e.r.Manifest.Owned = e.r.Manifest.Owned[:ownedIndex]
	} else {
		resumed, err := e.start(ctx, id, "resume", "none", "lifecycle-resumed", &first.Ended, "")
		l.Resume = resumed.ID
		if err != nil {
			return err
		}
	}
	reused, err := e.start(ctx, id, "reuse-codex", "none", "lifecycle-reused", nil, "")
	l.Reuse = reused.ID
	return err
}

func (e *exercise) waitingPath(ctx context.Context) error {
	// The decision needs complete immediate coverage, but retained missing-only
	// attempts may accompany their compatible repairs. Use the same reconciliation
	// as the offline report; a partial or contradictory prerequisite still stops.
	report := analyzeForHome(e.o.Imports, false, e.o.expectedHome())
	if !reflect.DeepEqual(report.Campaign, e.c) {
		return errors.New("waiting-path prerequisites belong to another campaign")
	}
	if report.Verdict.Status != "pass" {
		return errors.New("waiting-path prerequisites are incomplete or contradictory")
	}
	for _, kind := range startKinds {
		if !report.Coverage[kind].Immediate {
			return errors.New("waiting-path phase needs all four immediate case captures")
		}
	}
	if report.WaitingObserved {
		e.b.Skipped = "immediate waiting-origin send already observed"
		return nil
	}
	_, err := e.start(ctx, "live-"+e.r.Manifest.RunID+"-waiting", "fresh", "ordinary", "planned-waiting", nil, "")
	return err
}

func (e *exercise) concurrent(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		attempt, err := reserveZeroAttempt(e.c)
		if err != nil {
			return err
		}
		if err := e.zeroAttempt(ctx, attempt); err != nil {
			return err
		}
		last := e.b.Cases[len(e.b.Cases)-1]
		// The same pure correlation is used after finalization; no extra turn
		// is spent to improve an unobserved overlap.
		loaded := Loaded{Root: e.r.Evidence.Root, Bundle: *e.b, Manifest: e.r.Manifest}
		_, observed, err := Concurrent(loaded, last)
		if err != nil {
			return err
		}
		// Do not reserve again after the last allowed attempt. Missing overlap
		// belongs to the analyzer, which can use compatible immediate captures.
		if observed || attempt == zeroAttemptLimit-1 {
			return nil
		}
	}
}

func (e *exercise) zeroAttempt(ctx context.Context, attempt int) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 70*time.Second)
	defer cancel()
	r := e.r
	id := fmt.Sprintf("live-%s-zero-%d", r.Manifest.RunID, attempt)
	label := fmt.Sprintf("zero-%d", attempt)
	item := Case{ID: label, Kind: "fresh", Form: "no-enter", Role: "zero-turn", Prompt: "unsubmitted readiness text"}
	defer func() {
		if err != nil {
			item.Problem = err.Error()
		}
		e.b.Cases = append(e.b.Cases, item)
	}()
	r.Manifest.Owned = append(r.Manifest.Owned, runner.Owned{Agent: "codex", InstanceID: id, Socket: r.Socket, CWD: e.c.CWD, Started: r.Now().UTC()})
	index := len(r.Manifest.Owned) - 1
	p := startPoller(ctx, r, e.c, id, label)
	defer func() { item.Samples = p.stop() }()
	observer, err := e.observeStart(ctx, e.c, id, label, nil, nil)
	if err != nil {
		return err
	}
	item.Start, _, err = r.AD(ctx, label+"-start", "spawn", "--instance-id", id, "--agent", "codex", "--template", e.c.CodexTemplate)
	observer.start = item.Start
	if err != nil {
		return err
	}
	i, snapshot, err := ReadIdentity(ctx, e.c, id)
	if err != nil {
		return err
	}
	if err = r.BindOwned(snapshot); err != nil {
		return err
	}
	dir, err := spawn.LaunchDirectory(e.c.Store, i.Launch)
	if err != nil {
		return err
	}
	item.Operations = append(item.Operations, Operation{Kind: "start", Command: item.Start.Stdout}, Operation{Kind: "marker-wait"})
	if err = r.AwaitEvidence(ctx, 20*time.Second, func(context.Context) (bool, error) {
		return inputdelivery.CodexReady(filepath.Join(dir, "codex-log/codex-tui.log"))
	}); err != nil {
		return err
	}
	if err = e.send(ctx, &item, label, id, item.Prompt, true, true, false); err != nil {
		return err
	}
	if err = awaitSamples(ctx, r, p, i, item.Start.Started, false); err != nil {
		return err
	}
	item.After = e.collect(ctx, e.c, i, label+"-after", item.Start.Started)
	item.Samples = p.stop()
	loaded := Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}
	if err = errors.Join(checkZeroTurnSend(loaded, item), checkObservedStates(loaded, item), noSubmittedInput(loaded, item, item.After)); err != nil {
		return err
	}
	if _, err = e.rebindOwner(ctx, e.c, item.After.Identity); err != nil {
		return err
	}
	item.Pause, _, err = r.AD(ctx, label+"-pause", "pause", "--instance-id", id)
	if err != nil {
		inspection, cancel := r.InspectionContext(ctx)
		item.Ended = e.collect(inspection, e.c, i, label+"-pause-error", item.Start.Started)
		cancel()
		return errors.Join(err, e.pauseOutcome(item))
	}
	item.Ended = e.collect(ctx, e.c, i, label+"-ended", item.Start.Started)
	if err = e.pauseOutcome(item); err != nil {
		return err
	}
	if err = noSubmittedInput(loaded, item, item.Ended); err != nil {
		return err
	}
	if item.Ended.Identity.State != "ended" {
		return errors.New("zero-turn pause did not end")
	}
	return e.markExited(ctx, &item, index)
}

func (e *exercise) closeCampaign(ctx context.Context) error {
	entries, err := os.ReadDir(filepath.Join(e.c.Root, "attempts"))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), "-started.json") || entry.Name() == e.o.Attempt+"-started.json" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		attempt := strings.TrimSuffix(entry.Name(), "-started.json")
		var started, receipt Receipt
		if err = readJSON(filepath.Join(e.c.Root, "attempts"), entry.Name(), &started); err != nil || started.Schema != Schema || started.Attempt != attempt || started.Campaign != e.c.ID || started.Evidence == "" || started.Finished || started.Exited {
			return errors.New("prior phase start receipt is invalid; configuration retained")
		}
		if err = readJSON(filepath.Join(e.c.Root, "attempts"), attempt+"-finished.json", &receipt); err != nil || receipt.Schema != Schema || receipt.Attempt != attempt || receipt.Evidence != started.Evidence || !receipt.Finished || receipt.Campaign != e.c.ID {
			return errors.New("prior phase has unresolved owned processes; configuration retained")
		}
		loaded, err := loadCleanupForHome(receipt.Evidence, e.c, attempt, e.o.expectedHome())
		if err != nil {
			return errors.Join(errors.New("prior phase has unresolved owned processes; configuration retained"), err)
		}
		receiptResolved := receipt.Exited
		for i, owned := range loaded.Manifest.Owned {
			if ownedNeverLaunched(loaded, i) {
				receiptResolved = true
				continue
			}
			if !owned.Native && owned.PID == 0 && owned.ProcessStart == "" {
				paneOwner, paneErr := retainedPaneOwner(loaded, owned)
				if paneErr != nil {
					return paneErr
				}
				gone, paneErr := runner.OwnedProcessGone(paneOwner)
				if paneErr != nil || !gone {
					return errors.Join(errors.New("retained startup pane exit cannot be verified"), paneErr)
				}
				receiptResolved = true
				continue
			}
			gone, err := runner.ProcessGone(owned.PID, owned.ProcessStart)
			if err != nil || !gone || !owned.Exited {
				return errors.New("prior owned process exit cannot be verified")
			}
		}
		if !receiptResolved {
			return errors.New("prior phase has unresolved owned processes; configuration retained")
		}
		if loaded.Bundle.Phase == "pre-trust-off" {
			cwd := filepath.Join(e.c.Root, "untrusted-"+attempt)
			for _, c := range loaded.Bundle.Cases {
				if c.ID == "pre-trust-off" && c.Startup != nil && c.Startup.Untrusted && c.Startup.TrustMarkerRef != "" && c.Startup.CWD == cwd {
					if err = removeOwnedTrust(e.c, cwd); err != nil {
						return err
					}
				}
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return CleanupCampaign(e.c)
}
