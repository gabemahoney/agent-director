package codexreadiness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/google/uuid"
)

const goalObserve = 3 * time.Second

// GoalEvidence must be consumed with its Case captures and command receipts.
// A confirmed local goal alone never qualifies a resume or its item-4 chain.
type GoalEvidence struct {
	Status    string        `json:"status"`
	Fixture   string        `json:"fixture"`
	Resumed   string        `json:"resumed"`
	Later     string        `json:"later,omitempty"`
	Reused    string        `json:"reused,omitempty"`
	Thread    string        `json:"thread"`
	Home      string        `json:"home"`
	CWD       string        `json:"cwd"`
	Until     time.Time     `json:"until,omitempty"`
	RPC       GoalRPC       `json:"rpc"`
	Location  GoalPreflight `json:"location"`
	Preflight GoalPreflight `json:"preflight"`
}

type GoalPreflight struct {
	Identity Identity              `json:"identity"`
	Started  time.Time             `json:"started"`
	Ended    time.Time             `json:"ended"`
	Result   spawn.CodexGoalResult `json:"result"`
	Ref      string                `json:"ref"`
}

type GoalRPC struct {
	Version   string         `json:"version"`
	Thread    string         `json:"thread"`
	Home      string         `json:"home"`
	CWD       string         `json:"cwd"`
	Status    string         `json:"status"`
	Objective string         `json:"objective"`
	Before    Capture        `json:"before"`
	After     Capture        `json:"after"`
	Command   runner.Command `json:"command"`
	Exchanges []GoalExchange `json:"exchanges"`
	Exited    bool           `json:"exited"`
	ExitedAt  time.Time      `json:"exited_at"`
	Ref       string         `json:"ref"`
	Problem   string         `json:"problem,omitempty"`
}

type GoalExchange struct {
	Request  json.RawMessage `json:"request"`
	Response json.RawMessage `json:"response,omitempty"`
}

// These are the nonsecret response fields this local, version-pinned adapter
// retains. Unrelated notifications/stderr are hashed by Commands.RunDialogue.
type goalResponse struct {
	ID     int `json:"id"`
	Result struct {
		UserAgent string `json:"userAgent,omitempty"`
		Goal      *struct {
			Thread    string `json:"threadId"`
			Status    string `json:"status"`
			Objective string `json:"objective"`
		} `json:"goal,omitempty"`
	} `json:"result"`
	Error *struct {
		Code int `json:"code"`
	} `json:"error,omitempty"`
}

func goalPhase(phase string) bool { return phase == "paused-goal" || phase == "completed-goal" }

func canonicalThread(thread string) bool {
	id, err := uuid.Parse(thread)
	return err == nil && id.String() == thread
}

func (e *exercise) goals(ctx context.Context) error {
	r := e.r
	r.NoPaneStops = true
	if err := checkTaskTwoAllowance(e.c, e.taskTwoShare(e.o.Phase)); err != nil {
		return err
	}
	status := "paused"
	if e.o.Phase == "completed-goal" {
		status = "complete"
	}
	g := &GoalEvidence{Status: status, Home: e.c.CodexHome, CWD: e.c.CWD}
	e.b.Goal = g
	id := "live-" + r.Manifest.RunID + "-" + e.o.Phase
	fixture, err := e.start(ctx, id, "fresh", "ordinary", "goal-fixture", nil, "")
	g.Fixture = fixture.ID
	if err != nil {
		return err
	}
	l := Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}
	if err = checkGoalFixture(l, fixture, e.o.Phase); err != nil {
		return err
	}
	g.Thread = fixture.Ended.Identity.Session
	g.Location, err = e.goalLocation(fixture.Ended, "raw/goal-location.json")
	if err != nil {
		return err
	}
	if g.Location.Result.Reason != "" || g.Location.Result.Cause != "no_goal" && g.Location.Result.Cause != "goal_complete" {
		return errors.New("goal fixture has an unsupported location or unexpected goal before local mutation")
	}
	g.RPC = e.setGoal(ctx, fixture.Ended, status)
	if g.RPC.Problem != "" {
		return errors.New("local goal RPC incomplete; no resume authorized")
	}
	if err = checkGoalRPC(Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}, g.RPC); err != nil {
		return err
	}
	g.Preflight, err = e.goalLocation(fixture.Ended, "raw/goal-preflight.json")
	if err != nil {
		return err
	}
	if g.Preflight.Result.Cause != "goal_"+status || (status == "paused") != (g.Preflight.Result.Reason == "resume_goal") {
		return errors.New("goal fixture has an unrelated preflight/location failure; no resume authorized")
	}
	if err = checkWholeInputThroughExit(Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}, fixture); err != nil {
		return err
	}
	if status == "paused" {
		// Arm before public resume, including its uncertain/error return.
		// The generic runner's failure cleanup is kill-only as well.
		if r.KeylessInstances == nil {
			r.KeylessInstances = map[string]bool{}
		}
		r.KeylessInstances[id] = true
		return e.pausedGoalResume(ctx, id, fixture.Ended, g)
	}
	resumed, err := e.start(ctx, id, "resume", "none", "goal-resumed", &fixture.Ended, "")
	g.Resumed = resumed.ID
	if err != nil {
		return err
	}
	if err = retainedConversation(fixture.Ended.Identity, resumed); err != nil {
		return err
	}
	later, err := e.start(ctx, id, "resume", "none", "goal-later", &resumed.Ended, "")
	g.Later = later.ID
	if err != nil {
		return err
	}
	if err = retainedConversation(resumed.Ended.Identity, later); err != nil {
		return err
	}
	reused, err := e.start(ctx, id, "reuse-codex", "none", "goal-reused", nil, "")
	g.Reused = reused.ID
	return err
}

func (e *exercise) pausedGoalResume(ctx context.Context, id string, baseline Capture, g *GoalEvidence) (err error) {
	ctx, cancel := context.WithTimeout(ctx, CaseLimit)
	defer cancel()
	c := Case{ID: "goal-resumed-resume-none", Kind: "resume", Form: "none", Role: "goal-resumed", Baseline: &baseline}
	g.Resumed = c.ID
	defer func() {
		if err != nil {
			if c.After.Identity.Launch == "" && c.Start.Stdout != "" {
				inspection, done := e.r.InspectionContext(ctx)
				if identity, snapshot, readErr := ReadIdentity(inspection, e.c, id); readErr == nil {
					err = errors.Join(err, e.r.BindOwned(snapshot))
					c.After = e.collect(inspection, e.c, identity, "paused-goal-partial", c.Start.Started)
				}
				done()
			}
			c.Problem = err.Error()
		}
		e.b.Cases = append(e.b.Cases, c)
	}()
	r := e.r
	r.Manifest.Owned = append(r.Manifest.Owned, runner.Owned{Agent: "codex", InstanceID: id, Socket: r.Socket, CWD: e.c.CWD, Started: r.Now().UTC(), AllowPaneExit: true})
	index := len(r.Manifest.Owned) - 1
	p := startPoller(ctx, r, e.c, id, "paused-goal")
	defer func() { c.Samples = p.stop() }()
	observer, err := e.observeStart(ctx, e.c, id, "paused-goal", nil, &baseline)
	if err != nil {
		return err
	}
	c.Start, _, err = r.AD(ctx, "paused-goal-resume", "resume", "--instance-id", id)
	observer.start = c.Start
	c.Operations = append(c.Operations, Operation{Kind: "start", Command: c.Start.Stdout})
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
	g.Until = c.Start.Ended.Add(goalObserve)
	if err = r.AwaitEvidence(ctx, goalObserve+10*time.Second, func(context.Context) (bool, error) {
		for _, sample := range p.snapshot() {
			if sample.Error != "" || !sample.Identity.SameStart(i) {
				continue
			}
			if sample.State != "pending" || sample.Unavailable != "resume_goal" {
				return false, errors.New("paused-goal resume contradicted pending/resume_goal")
			}
			if !sample.Command.Started.Before(g.Until) {
				return true, nil
			}
		}
		return false, nil
	}); err != nil {
		return err
	}
	c.Samples = p.stop()
	c.After = e.collect(ctx, e.c, i, "paused-goal-after", c.Start.Started)
	if err = e.captureResumeArgv(ctx, &c, "paused-goal"); err != nil {
		return err
	}
	l := Loaded{Root: r.Evidence.Root, Bundle: *e.b, Manifest: r.Manifest}
	if err = noSubmittedInput(l, c, c.After); err != nil {
		return err
	}
	return e.killCase(ctx, &c, e.c, index, "paused-goal")
}

// setGoal is the sole local mutation adapter, bound to the recorded provider. No request
// loads a thread or creates/continues a turn. Origin is deliberately omitted.
// Future goal cases and tests must reuse this rather than adding another RPC adapter.
func (e *exercise) setGoal(ctx context.Context, before Capture, status string) (rpc GoalRPC) {
	rpc = GoalRPC{Version: e.c.CodexVersion, Thread: before.Identity.Session, Home: e.c.CodexHome, CWD: e.c.CWD, Status: status, Before: before, Ref: "raw/goal-rpc.json", Objective: "Readiness fixture " + e.r.Manifest.RunID}
	defer func() {
		if err := e.r.Evidence.JSON(rpc.Ref, rpc); err != nil {
			rpc.Problem = errors.Join(errors.New(rpc.Problem), err).Error()
		}
	}()
	if !canonicalThread(rpc.Thread) || status != "paused" && status != "complete" || before.Identity.State != "ended" || before.Identity.Transcript == "" {
		rpc.Problem = "goal mutation requires this run's saved unloaded canonical thread"
		return rpc
	}
	gone, err := runner.ProcessGone(before.Identity.PID, before.Identity.ProcessStart)
	if err != nil || !gone {
		rpc.Problem = "goal fixture writer has not verifiably exited"
		return rpc
	}
	dialogue := func(input io.Reader, output io.Writer) error {
		scanner := bufio.NewScanner(io.LimitReader(input, runner.MaxArtifactBytes+1))
		scanner.Buffer(make([]byte, 4096), 1<<20)
		exchange := func(id int, method string, params any) error {
			request := map[string]any{"method": method, "params": params}
			if id != 0 {
				request["id"] = id
			}
			raw, err := json.Marshal(request)
			if err != nil {
				return err
			}
			rpc.Exchanges = append(rpc.Exchanges, GoalExchange{Request: raw})
			index := len(rpc.Exchanges) - 1
			if _, err = output.Write(append(raw, '\n')); err != nil || id == 0 {
				return err
			}
			for skipped := 0; skipped < 64 && scanner.Scan(); skipped++ {
				var envelope struct {
					ID     *int   `json:"id"`
					Method string `json:"method"`
				}
				if json.Unmarshal(scanner.Bytes(), &envelope) != nil {
					return errors.New("malformed local goal response")
				}
				if envelope.ID == nil {
					if envelope.Method == "" {
						return errors.New("local goal response lacks a request ID")
					}
					continue
				}
				if *envelope.ID != id {
					return errors.New("local goal response request ID mismatch")
				}
				var response goalResponse
				if json.Unmarshal(scanner.Bytes(), &response) != nil {
					return errors.New("invalid local goal response shape")
				}
				valid := response.Error == nil
				if method == "initialize" {
					valid = valid && strings.Contains(response.Result.UserAgent, strings.TrimPrefix(rpc.Version, "codex-cli "))
				} else {
					goal := response.Result.Goal
					valid = valid && goal != nil && goal.Thread == rpc.Thread && goal.Status == status && goal.Objective == rpc.Objective
					if !valid && goal != nil {
						// Never retain another thread's objective.
						goal.Objective = ""
					}
				}
				raw, err = json.Marshal(response)
				if err != nil {
					return err
				}
				rpc.Exchanges[index].Response = raw
				if !valid {
					return errors.New("local goal response error, version, thread, objective or status mismatch")
				}
				return nil
			}
			return errors.Join(scanner.Err(), errors.New("local goal response unavailable within bounded exchange"))
		}
		if err := exchange(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "readiness_qualification", "version": "1"}, "capabilities": map[string]bool{"experimentalApi": false}}); err != nil {
			return err
		}
		if err := exchange(0, "initialized", map[string]any{}); err != nil {
			return err
		}
		if err := exchange(2, "thread/goal/set", map[string]string{"threadId": rpc.Thread, "objective": rpc.Objective, "status": status}); err != nil {
			return err
		}
		return exchange(3, "thread/goal/get", map[string]string{"threadId": rpc.Thread})
	}
	environment := fixtureEnvironment(e.r.Commands.Environment, rpc.Home, rpc.CWD)
	rpc.Command, err = e.r.Commands.RunDialogue(ctx, "codex-local-goal-set-get", 30*time.Second, environment, rpc.CWD, dialogue, e.c.CodexPath, "app-server")
	if err != nil {
		rpc.Problem = "local goal helper failed or timed out"
		return rpc
	}
	gone, err = runner.ProcessGone(rpc.Command.PID, rpc.Command.ProcessStart)
	if err != nil || !gone {
		rpc.Problem = "local goal helper exit unverified"
		return rpc
	}
	rpc.Exited, rpc.ExitedAt = true, e.r.Now().UTC()
	rpc.After = e.collect(ctx, e.c, before.Identity, "goal-rpc-after", before.Started)
	return rpc
}

func checkGoalFixture(l Loaded, c Case, phase string) error {
	if c.Start.Stdout == "" || c.ID == "" {
		return ErrMissing
	}
	if c.ID != taskTwoCase(phase) || c.Role != "goal-fixture" || c.Kind != "fresh" || c.Form != "ordinary" {
		return errors.New("goal fixture is not its independent counted Watched Start")
	}
	var problems []error
	problems = append(problems, checkCaseIdentity(l, c), checkNoInput(l, c), checkInput(l, c), checkWholeInputThroughExit(l, c), checkExit(l, c))
	if c.Count == nil || c.Before == nil || c.Before.Record == nil {
		problems = append(problems, ErrMissing)
	} else if c.Count.Share != phase && !(phase == "paused-goal" && c.Count.Share == "paused-goal-contingency") || !c.Before.Record.Watched {
		problems = append(problems, errors.New("goal fixture charged another share or is unwatched"))
	}
	if !canonicalThread(c.Ended.Identity.Session) || c.Ended.Identity.Transcript == "" || c.Ended.RolloutRef == "" {
		problems = append(problems, ErrMissing)
	}
	if err := errors.Join(checkCaptureBinding(l, c.After), checkCaptureBinding(l, c.Ended)); err != nil {
		problems = append(problems, err)
	} else if c.Ended.Identity.Session != c.After.Identity.Session || c.Ended.Identity.Transcript != c.After.Identity.Transcript {
		// A bound row with empty saved fields is observed conversation loss;
		// an unavailable ended identity above is only missing evidence.
		problems = append(problems, errors.New("goal fixture lost its completed conversation"))
	}
	return errors.Join(problems...)
}

func checkGoalRPC(l Loaded, rpc GoalRPC) error {
	if rpc.Command.Stdout == "" {
		return ErrMissing
	}
	var problems []error
	problems = append(problems, checkCommandEvidence(l, rpc.Command), checkCaptureEvidence(l, rpc.Before))
	afterObserved := rpc.After.IdentityRef != ""
	if afterObserved {
		problems = append(problems, checkCaptureEvidence(l, rpc.After))
	} else {
		problems = append(problems, fmt.Errorf("%w: goal helper after boundary not performed", ErrMissing))
	}
	if rpc.Version != l.Bundle.Campaign.CodexVersion || rpc.Home != l.Bundle.Campaign.CodexHome || rpc.CWD != l.Bundle.Campaign.CWD || !canonicalThread(rpc.Thread) || rpc.Before.IdentityRef != "" && rpc.Thread != rpc.Before.Identity.Session || rpc.Status != "paused" && rpc.Status != "complete" || rpc.Objective != "Readiness fixture "+l.Bundle.RunID {
		problems = append(problems, errors.New("local goal RPC version/home/thread/status binding mismatch"))
	}
	if !reflect.DeepEqual(rpc.Command.Argv, []string{l.Bundle.Campaign.CodexPath, "app-server"}) || !commandOK(rpc.Command) || !rpc.Exited || rpc.Command.PID <= 0 || rpc.Command.ProcessStart == "" || rpc.ExitedAt.Before(rpc.Command.Ended) || rpc.Command.Started.Before(rpc.Before.Ended) || afterObserved && rpc.After.Started.Before(rpc.ExitedAt) {
		problems = append(problems, ErrMissing)
	}
	if rpc.Problem != "" {
		problems = append(problems, fmt.Errorf("%w: goal helper incomplete: %s", ErrMissing, rpc.Problem))
	}
	if len(rpc.Exchanges) != 4 {
		problems = append(problems, ErrMissing)
	}
	projection, projectionErr := l.read(rpc.Command.Stdout)
	problems = append(problems, projectionErr)
	if projectionErr == nil {
		var status struct {
			Redacted    bool   `json:"redacted"`
			Home        string `json:"codex_home"`
			CWD         string `json:"cwd"`
			SQLiteEmpty bool   `json:"codex_sqlite_home_empty"`
			OutHash     string `json:"stdout_sha256"`
			ErrHash     string `json:"stderr_sha256"`
		}
		if json.Unmarshal(projection, &status) != nil || !status.Redacted || status.Home != rpc.Home || status.CWD != rpc.CWD || !status.SQLiteEmpty || len(status.OutHash) != 64 || len(status.ErrHash) != 64 {
			problems = append(problems, errors.New("local goal process output was not sanitized"))
		}
	}
	methods := []string{"initialize", "initialized", "thread/goal/set", "thread/goal/get"}
	for i, row := range rpc.Exchanges {
		if i >= len(methods) {
			problems = append(problems, errors.New("extra local goal method"))
			break
		}
		var request struct {
			ID     int                        `json:"id"`
			Method string                     `json:"method"`
			Params map[string]json.RawMessage `json:"params"`
		}
		if json.Unmarshal(row.Request, &request) != nil || request.Method != methods[i] {
			problems = append(problems, errors.New("local goal method/order mismatch"))
			continue
		}
		wantID := i
		if i == 0 {
			wantID = 1
		} else if i == 1 {
			wantID = 0
		}
		if request.ID != wantID {
			problems = append(problems, errors.New("local goal request ID mismatch"))
		}
		if i == 0 {
			var client struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			}
			var capabilities struct {
				Experimental *bool `json:"experimentalApi"`
			}
			if json.Unmarshal(request.Params["clientInfo"], &client) != nil || json.Unmarshal(request.Params["capabilities"], &capabilities) != nil || client.Name != "readiness_qualification" || client.Version != "1" || capabilities.Experimental == nil || *capabilities.Experimental || len(request.Params) != 2 {
				problems = append(problems, errors.New("local goal initialize differs from the pinned nonexperimental handshake"))
			}
		}
		if i >= 2 {
			var thread, status, objective string
			_ = json.Unmarshal(request.Params["threadId"], &thread)
			_ = json.Unmarshal(request.Params["status"], &status)
			_ = json.Unmarshal(request.Params["objective"], &objective)
			if thread != rpc.Thread || i == 2 && (status != rpc.Status || objective != rpc.Objective) || i == 3 && (status != "" || objective != "") || request.Params["origin"] != nil || len(request.Params) != map[bool]int{true: 3, false: 1}[i == 2] {
				problems = append(problems, errors.New("local goal request could load, activate or mutate another thread"))
			}
		}
		if i == 1 {
			if len(row.Response) != 0 || len(request.Params) != 0 {
				problems = append(problems, errors.New("initialized notification unexpectedly has parameters or a response"))
			}
			continue
		}
		var response goalResponse
		if len(row.Response) == 0 {
			problems = append(problems, ErrMissing)
		} else if json.Unmarshal(row.Response, &response) != nil || response.ID != wantID {
			problems = append(problems, errors.New("local goal response mismatch"))
		} else if response.Error != nil {
			problems = append(problems, fmt.Errorf("%w: local goal protocol error code %d", ErrMissing, response.Error.Code))
		} else if i == 0 {
			if !strings.Contains(response.Result.UserAgent, strings.TrimPrefix(rpc.Version, "codex-cli ")) {
				problems = append(problems, errors.New("local goal initialize version mismatch"))
			}
		} else if goal := response.Result.Goal; goal == nil || goal.Thread != rpc.Thread || goal.Status != rpc.Status || goal.Objective != rpc.Objective {
			problems = append(problems, errors.New("local goal set/get did not confirm this stored goal"))
		}
	}
	if afterObserved {
		c := Case{Kind: "resume", Baseline: &rpc.Before}
		problems = append(problems, noSubmittedInput(l, c, rpc.After))
		if checkCaptureBinding(l, rpc.Before) == nil && checkCaptureBinding(l, rpc.After) == nil && (!rpc.Before.Identity.SameStart(rpc.After.Identity) || rpc.After.Identity.Session != rpc.Thread || rpc.After.Identity.Transcript != rpc.Before.Identity.Transcript) {
			problems = append(problems, errors.New("goal RPC changed fixture identity"))
		}
	}
	return errors.Join(problems...)
}

func checkResumeArgv(l Loaded, c Case, thread string) error {
	raw, err := l.read(c.LaunchArgvRef)
	if err != nil {
		return err
	}
	args := bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0})
	if len(args) < 3 || string(args[0]) != l.Bundle.Campaign.CodexPath || string(args[1]) != "resume" || string(args[2]) != thread {
		return errors.New("resumed launch does not name its saved conversation")
	}
	return nil
}

func retainedConversation(prior Identity, c Case) error {
	if !canonicalThread(prior.Session) || prior.Transcript == "" || c.After.Identity.Session != prior.Session || c.Ended.Identity.Session != prior.Session || c.After.Identity.Transcript != prior.Transcript || c.Ended.Identity.Transcript != prior.Transcript {
		return errors.New("item 4: paused resumed row lost its saved session ID or transcript")
	}
	return nil
}

func checkGoals(l Loaded) []runner.Result {
	b := l.Bundle
	g := b.Goal
	if g == nil {
		return []runner.Result{verdictResult(b.Phase+"/fixture", "independent counted thread, local set/get and completed helper", nil, ErrMissing)}
	}
	cases := map[string]Case{}
	for _, c := range b.Cases {
		cases[c.ID] = c
	}
	fixture, haveFixture := cases[g.Fixture]
	var fixtureErr error
	if !haveFixture {
		fixtureErr = ErrMissing
	} else {
		fixtureErr = checkGoalFixture(l, fixture, b.Phase)
	}
	rpcErr := checkGoalRPC(l, g.RPC)
	out := []runner.Result{verdictResult(b.Phase+"/fixture", "own fresh completed counted prompt, saved ended thread and local set/get after writer exit", g.Thread, errors.Join(fixtureErr, rpcErr), g.RPC.Ref)}
	bindingErr := errors.Join(fixtureErr, rpcErr)
	if haveFixture && g.RPC.Before.IdentityRef != "" {
		if err := errors.Join(checkCaptureBinding(l, fixture.Ended), checkCaptureBinding(l, g.RPC.Before)); err != nil {
			bindingErr = errors.Join(bindingErr, err)
		} else if !reflect.DeepEqual(g.RPC.Before, fixture.Ended) || g.Thread != fixture.Ended.Identity.Session || g.Home != b.Campaign.CodexHome || g.CWD != b.Campaign.CWD || g.Status != g.RPC.Status || b.Phase == "paused-goal" && g.Status != "paused" || b.Phase == "completed-goal" && g.Status != "complete" {
			bindingErr = errors.Join(bindingErr, errors.New("goal case is not bound to its own saved fixture and status"))
		}
	} else {
		bindingErr = errors.Join(bindingErr, ErrMissing)
	}
	resumed, haveResumed := cases[g.Resumed]
	reason := ""
	if b.Phase == "paused-goal" {
		reason = "resume_goal"
	}
	bindingErr = errors.Join(bindingErr,
		checkGoalPreflight(l, g.Location, fixture.Ended.Identity, fixture.ExitedAt, g.RPC.Command.Started, "", "no_goal", "goal_complete"),
		checkGoalPreflight(l, g.Preflight, fixture.Ended.Identity, g.RPC.ExitedAt, resumed.Start.Started, reason, "goal_"+g.Status))
	name, expected := "item4", "no-input resume/pause retains session; later same-session resume/pause and same-ID no-input reuse/pause"
	if b.Phase == "paused-goal" {
		name, expected = "resume", "pending/resume_goal without input; kill-only verified exit"
	}
	if !haveResumed || resumed.Start.Stdout == "" {
		// The live guard prevents every later operation after an unfinished
		// helper. Missing steps are not observations of a wrong identity or
		// failed cleanup. Actual RPC contradictions above still take precedence.
		bindingErr = errors.Join(bindingErr, fmt.Errorf("%w: goal resume and dependent lifecycle not performed", ErrMissing))
		out = append(out, verdictResult(b.Phase+"/"+name, expected, g.RPC.Problem, bindingErr))
		return out
	}
	bindingErr = errors.Join(bindingErr, checkCaseIdentity(l, resumed), checkResumeArgv(l, resumed, g.Thread), checkCaptureEvidence(l, resumed.After), noSubmittedInput(l, resumed, resumed.After))
	if resumed.Ended.IdentityRef != "" {
		bindingErr = errors.Join(bindingErr, checkCaptureEvidence(l, resumed.Ended), noSubmittedInput(l, resumed, resumed.Ended))
	} else {
		bindingErr = errors.Join(bindingErr, ErrMissing)
	}
	if !resumed.Start.Started.IsZero() && (!g.RPC.ExitedAt.IsZero() && resumed.Start.Started.Before(g.RPC.ExitedAt) || !g.Preflight.Ended.IsZero() && resumed.Start.Started.Before(g.Preflight.Ended)) {
		bindingErr = errors.Join(bindingErr, errors.New("goal resume preceded its observed helper exit or preflight"))
	}
	if checkCaptureBinding(l, resumed.After) == nil && g.Thread != "" && resumed.After.Identity.Session != g.Thread {
		bindingErr = errors.Join(bindingErr, errors.New("goal resume changed its saved thread"))
	}
	if b.Phase == "paused-goal" {
		bindingErr = errors.Join(bindingErr, checkGoalStop(l, resumed, true))
		if resumed.After.IdentityRef != "" {
			bindingErr = errors.Join(bindingErr, checkReadinessEvidence(l, resumed.After))
			if resumed.After.Record == nil {
				bindingErr = errors.Join(bindingErr, ErrMissing)
			} else if resumed.After.Record.Watched || resumed.After.Record.Reason != "resume_goal" {
				bindingErr = errors.Join(bindingErr, errors.New("paused goal lacks the current resume_goal record"))
			}
		} else {
			bindingErr = errors.Join(bindingErr, ErrMissing)
		}
		observed := false
		for _, sample := range resumed.Samples {
			if sample.Error != "" || !sample.Identity.SameStart(resumed.After.Identity) {
				continue
			}
			bindingErr = errors.Join(bindingErr, checkSampleEvidence(l, sample))
			if sample.State != "pending" || sample.Unavailable != "resume_goal" {
				bindingErr = errors.Join(bindingErr, errors.New("paused goal contradicted pending/resume_goal"))
			}
			observed = observed || !sample.Command.Started.Before(g.Until)
		}
		if g.Until.IsZero() || g.Until.Before(resumed.Start.Ended.Add(goalObserve)) || !observed {
			bindingErr = errors.Join(bindingErr, ErrMissing)
		}
		for _, command := range l.Commands {
			if resumed.Start.Started.IsZero() || command.Started.Before(resumed.Start.Started) || len(command.Argv) < 2 {
				continue
			}
			if command.Argv[1] == "read-pane" || (command.Argv[1] == "pause" || command.Argv[1] == "send-keys") && argValue(command.Argv, "--instance-id") == resumed.After.Identity.Instance {
				bindingErr = errors.Join(bindingErr, errors.New("paused goal received forbidden pane/input/pause activity"))
			}
		}
	} else {
		bindingErr = errors.Join(bindingErr, checkCompletedGoalChain(l, fixture, resumed, cases, g))
	}
	out = append(out, verdictResult(b.Phase+"/"+name, expected, resumed.Problem, bindingErr))
	return out
}

// checkGoalPreflight checks an actual retained observation only. Absent steps,
// unreadable receipts and conservative location failures remain incomplete.
func checkGoalPreflight(l Loaded, proof GoalPreflight, expected Identity, after, before time.Time, reason string, causes ...string) error {
	if proof.Ref == "" {
		return ErrMissing
	}
	raw, err := l.read(proof.Ref)
	if err != nil {
		return err
	}
	var actual GoalPreflight
	if json.Unmarshal(raw, &actual) != nil || !reflect.DeepEqual(actual, proof) {
		return errors.New("goal preflight differs from retained diagnostic")
	}
	var problems []error
	if proof.Identity.Launch == "" || expected.Launch == "" {
		problems = append(problems, ErrMissing)
	} else if !reflect.DeepEqual(proof.Identity, expected) {
		problems = append(problems, errors.New("goal preflight observed another fixture identity"))
	}
	accepted := false
	for _, cause := range causes {
		accepted = accepted || proof.Result.Cause == cause
	}
	if !accepted {
		if strings.HasPrefix(proof.Result.Cause, "goal_") {
			problems = append(problems, errors.New("goal preflight observed an unexpected stored status"))
		} else {
			problems = append(problems, fmt.Errorf("%w: goal preflight location/status unavailable", ErrMissing))
		}
	} else if proof.Result.Reason != reason {
		problems = append(problems, errors.New("goal preflight reason contradicts its observed status"))
	}
	if proof.Started.IsZero() || proof.Ended.IsZero() {
		problems = append(problems, ErrMissing)
	} else if proof.Ended.Before(proof.Started) || !after.IsZero() && proof.Started.Before(after) || !before.IsZero() && proof.Ended.After(before) {
		problems = append(problems, errors.New("goal preflight lies outside its observed prerequisite window"))
	}
	return errors.Join(problems...)
}

func checkGoalStop(l Loaded, c Case, keyless bool) error {
	if c.Pause.Stdout == "" || c.After.IdentityRef == "" || c.Ended.IdentityRef == "" {
		return ErrMissing
	}
	return checkStopped(l, c, keyless)
}

func checkGoalRetention(l Loaded, prior Identity, c Case) error {
	if prior.Session == "" || prior.Transcript == "" {
		return ErrMissing
	}
	if err := errors.Join(checkCaptureBinding(l, c.After), checkCaptureBinding(l, c.Ended)); err != nil {
		return err
	}
	return retainedConversation(prior, c)
}

func checkCompletedGoalChain(l Loaded, fixture, resumed Case, cases map[string]Case, g *GoalEvidence) error {
	var problems []error
	problems = append(problems, checkGoalRetention(l, fixture.Ended.Identity, resumed), checkNoInput(l, resumed), checkGoalStop(l, resumed, false))
	prior := resumed
	for _, id := range []string{g.Later, g.Reused} {
		c, ok := cases[id]
		if !ok || c.Start.Stdout == "" {
			problems = append(problems, ErrMissing)
			continue
		}
		problems = append(problems, checkCaseIdentity(l, c), checkNoInput(l, c), checkGoalStop(l, c, false))
		for _, capture := range []Capture{c.After, c.Ended} {
			if capture.IdentityRef == "" {
				problems = append(problems, ErrMissing)
			} else {
				problems = append(problems, checkCaptureEvidence(l, capture), noSubmittedInput(l, c, capture))
			}
		}
		if checkCaptureBinding(l, c.After) == nil && fixture.After.Identity.Instance != "" && c.After.Identity.Instance != fixture.After.Identity.Instance || !c.Start.Started.IsZero() && !prior.ExitedAt.IsZero() && c.Start.Started.Before(prior.ExitedAt) || len(c.Sends) != 0 || c.Count != nil {
			problems = append(problems, errors.New("item 4: no-input chain changed instance, overlapped exit or spent input"))
		}
		if id == g.Later {
			problems = append(problems, checkGoalRetention(l, prior.Ended.Identity, c), checkResumeArgv(l, c, g.Thread))
			if c.Role != "goal-later" || c.Kind != "resume" {
				problems = append(problems, errors.New("item 4: later Start is not a same-session resume"))
			}
		} else if c.Role != "goal-reused" || c.Kind != "reuse-codex" {
			problems = append(problems, errors.New("item 4: last Start is not a same-ID reuse"))
		}
		prior = c
	}
	for _, command := range l.Commands {
		if resumed.Start.Started.IsZero() || command.Started.Before(resumed.Start.Started) || len(command.Argv) < 2 {
			continue
		}
		if command.Argv[1] == "read-pane" || command.Argv[1] == "send-keys" && argValue(command.Argv, "--instance-id") == resumed.After.Identity.Instance {
			problems = append(problems, errors.New("completed-goal item 4 chain received forbidden input or pane activity"))
		}
	}
	return errors.Join(problems...)
}

func (e *exercise) goalLocation(before Capture, ref string) (GoalPreflight, error) {
	proof := GoalPreflight{Identity: before.Identity, Started: e.r.Now().UTC(), Ref: ref}
	client := e.goalEnvironment
	if client == nil {
		cfg, err := config.Load(filepath.Join(e.c.Home, ".config/agent-director/config.toml"))
		if err != nil {
			return proof, err
		}
		client = tmux.New("", tmux.Timeouts{Query: cfg.Tmux.EffectiveQueryTimeout(), WaitDelay: cfg.Tmux.EffectivePipeCloseWait()})
	}
	// b.xdb: reuse the product RPC adapter with the selected program, no SQL.
	proof.Result = spawn.CheckCodexResumeGoal(client, spawn.CodexGoalInput{Program: e.c.CodexPath, Args: codexFixtureArgs(), CWD: e.c.CWD, SessionID: before.Identity.Session, TranscriptPath: before.Identity.Transcript, Socket: e.r.Socket, ClientEnv: e.r.Commands.Environment})
	proof.Ended = e.r.Now().UTC()
	return proof, e.r.Evidence.JSON(ref, proof)
}
