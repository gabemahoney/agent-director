package codexreadiness

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func checkDefinition(b Bundle, c Case) error {
	knownKind := false
	for _, kind := range startKinds {
		knownKind = knownKind || c.Kind == kind
	}
	if !knownKind {
		return errors.New("unknown Start kind")
	}
	want := c.Role + "-" + c.Kind + "-" + c.Form
	switch c.Role {
	case "goal-fixture":
		if !goalPhase(b.Phase) || c.Kind != "fresh" || c.Form != "ordinary" {
			return errors.New("invalid counted goal fixture")
		}
		want = b.Phase + "-fixture"
	case "goal-resumed", "goal-later", "goal-reused":
		if !goalPhase(b.Phase) || c.Form != "none" || c.Role != "goal-reused" && c.Kind != "resume" || c.Role == "goal-reused" && c.Kind != "reuse-codex" {
			return errors.New("invalid goal lifecycle Start")
		}
		if b.Phase == "paused-goal" && c.Role != "goal-resumed" {
			return errors.New("paused goal has an unauthorized later Start")
		}
	case "matrix":
		want = c.Kind + "-" + c.Form
		if !matrixCase(want) {
			return errors.New("unknown First Input form")
		}
		p, err := FindPhase(b.Phase)
		if err != nil {
			return err
		}
		selected := false
		for _, id := range p.Cases {
			selected = selected || id == want
		}
		if !selected {
			return errors.New("matrix case is outside the selected phase")
		}
	case "planned-waiting":
		want = "fresh-waiting-path"
		if b.Phase != "waiting-path" || c.Kind != "fresh" || c.Form != "ordinary" {
			return errors.New("invalid planned waiting-path role")
		}
	case "zero-turn":
		if b.Phase != "concurrent" || c.Kind != "fresh" || c.Form != "no-enter" {
			return errors.New("invalid zero-turn role")
		}
		if c.ID != "zero-0" && c.ID != "zero-1" && c.ID != "zero-2" && c.ID != "zero-3" {
			return errors.New("unbounded zero-turn attempt")
		}
		want = c.ID
	case "seed-codex", "seed-claude":
		if c.Kind != "fresh" || c.Form != "none" {
			return errors.New("invalid zero-prompt seed")
		}
	case "lifecycle-start", "lifecycle-resumed", "lifecycle-reused":
		if !strings.HasPrefix(b.Phase, "lifecycle-") || c.Form != "none" {
			return errors.New("invalid lifecycle role")
		}
		kind := strings.TrimPrefix(b.Phase, "lifecycle-")
		if c.Role == "lifecycle-start" && c.Kind != kind || c.Role == "lifecycle-resumed" && c.Kind != "resume" || c.Role == "lifecycle-reused" && c.Kind != "reuse-codex" {
			return errors.New("lifecycle Start kind differs from its role")
		}
	default:
		return errors.New("unknown input role")
	}
	if c.ID != want {
		return errors.New("case ID differs from its Start kind/input role")
	}
	return nil
}

func checkStart(l Loaded, c Case) error {
	if err := checkDefinition(l.Bundle, c); err != nil {
		return err
	}
	if goalNoInputCase(l.Bundle.Phase, c) {
		if err := checkCaptureBinding(l, c.After); err != nil {
			return err
		}
	}
	if err := checkGoalBeforeAgent(l, c); err != nil {
		return err
	}
	i := c.After.Identity
	goalProcessBound := false
	if i.Pane == "" || i.Socket == "" {
		return ErrMissing
	}
	if i.PID <= 0 || i.ProcessStart == "" {
		if !goalNoInputCase(l.Bundle.Phase, c) {
			return ErrMissing
		}
		if i.PID != 0 || i.ProcessStart != "" {
			return errors.New("goal resume has a partial agent process identity")
		}
		if err := checkGoalStartProcess(l, c); err != nil {
			return err
		}
		goalProcessBound = true
	}
	agent, template := "codex", l.Bundle.Campaign.CodexTemplate
	if c.Role == "seed-claude" {
		agent, template = "claude", l.Bundle.Campaign.ClaudeTemplate
	}
	if i.Agent != agent {
		return errors.New("Start agent differs from its assigned role")
	}
	args := []string{filepath.Join(l.Bundle.Campaign.Home, ".config/agent-director/bin/agent-director"), "spawn", "--instance-id", i.Instance, "--agent", agent, "--template", template}
	if c.Kind == "resume" {
		args = []string{args[0], "resume", "--instance-id", i.Instance}
	} else if c.Kind != "fresh" {
		args = append(args, "--reuse-finished")
	}
	if !reflect.DeepEqual(c.Start.Argv, args) {
		return errors.New("Start command differs from the no-prompt launch contract")
	}
	data, err := l.read(c.Start.Stdout)
	if err != nil {
		return err
	}
	var reply struct {
		Instance string `json:"instance_id"`
	}
	if json.Unmarshal(data, &reply) != nil || reply.Instance != i.Instance {
		return errors.New("Start response belongs to another instance")
	}
	owned := false
	for _, o := range l.Manifest.Owned {
		if o.InstanceID == i.Instance && o.LaunchToken == i.Launch && o.Agent == i.Agent && o.Socket == i.Socket && (o.PID == i.PID && o.ProcessStart == i.ProcessStart || goalProcessBound) {
			owned = true
		}
	}
	if !owned {
		return ErrMissing
	}
	if c.Kind == "fresh" {
		return nil
	}
	var prior *Case
	for n := range l.Bundle.Cases {
		candidate := &l.Bundle.Cases[n]
		if candidate.ID == c.ID || candidate.After.Identity.Instance != i.Instance || !candidate.Start.Started.Before(c.Start.Started) {
			continue
		}
		if prior == nil || candidate.Start.Started.After(prior.Start.Started) {
			prior = candidate
		}
	}
	if prior == nil {
		return ErrMissing
	}
	if err := checkExit(l, *prior); err != nil {
		return err
	}
	if prior.ExitedAt.After(c.Start.Started) || prior.After.Identity.Launch == i.Launch || prior.After.Identity.Socket != i.Socket {
		return errors.New("new Start overlapped or reused its prior launch identity")
	}
	if c.Kind == "resume" {
		if c.Baseline == nil {
			return ErrMissing
		}
		if !reflect.DeepEqual(*c.Baseline, prior.Ended) || prior.Ended.Identity.Session == "" || prior.Ended.Identity.Session != i.Session || prior.Ended.Identity.Transcript != i.Transcript || prior.Ended.Identity.Life != i.Life {
			return errors.New("resume lost its retained owned conversation")
		}
		if c.Role == "matrix" && (prior.Role != "matrix" || prior.Nonce != c.Nonce || prior.Form != c.Form) {
			return errors.New("resume does not reference its counted seed word/form")
		}
	} else {
		priorAgent := "codex"
		if c.Kind == "reuse-claude" {
			priorAgent = "claude"
		}
		life := prior.Ended.Identity.Life
		if priorAgent != i.Agent {
			life++
		}
		if prior.After.Identity.Agent != priorAgent || i.Life != life || c.Baseline != nil {
			return errors.New("finished-ID reuse has wrong prior agent, life or baseline")
		}
	}
	return nil
}

func checkExit(l Loaded, c Case) error {
	var problems []error
	afterErr, endedErr := checkCaptureBinding(l, c.After), checkCaptureBinding(l, c.Ended)
	problems = append(problems, checkCommandEvidence(l, c.Pause), afterErr, endedErr)
	if !commandOK(c.Pause) || !c.Exited || c.ExitedAt.IsZero() || c.Ended.Identity.State != "ended" || len(c.Ended.Errors) != 0 {
		problems = append(problems, ErrMissing)
	}
	if afterErr == nil && endedErr == nil && !c.After.Identity.SameStart(c.Ended.Identity) {
		problems = append(problems, errors.New("exit evidence misidentifies the stopped Start"))
	}
	if !c.ExitedAt.IsZero() && (c.ExitedAt.Before(c.Pause.Ended) || c.ExitedAt.Before(c.Ended.Ended)) {
		problems = append(problems, errors.New("exit evidence predates the stopped Start"))
	}
	if err := checkCommandRecord(l, c.Pause); err == nil {
		if len(c.Pause.Argv) != 4 || c.Pause.Argv[0] != filepath.Join(l.Bundle.Campaign.Home, ".config/agent-director/bin/agent-director") || c.Pause.Argv[1] != "pause" || afterErr == nil && argValue(c.Pause.Argv, "--instance-id") != c.After.Identity.Instance {
			problems = append(problems, errors.New("pause did not target the owned Start"))
		}
		if commandOK(c.Pause) {
			data, err := l.read(c.Pause.Stdout)
			problems = append(problems, err)
			if err == nil {
				var result map[string]json.RawMessage
				if json.Unmarshal(data, &result) != nil || result == nil || len(result) != 0 {
					problems = append(problems, errors.New("pause did not return documented success"))
				}
			}
		}
	}
	owned := false
	for _, o := range l.Manifest.Owned {
		if o.InstanceID == c.Ended.Identity.Instance && o.LaunchToken == c.Ended.Identity.Launch && o.PID == c.Ended.Identity.PID && o.ProcessStart == c.Ended.Identity.ProcessStart && o.Exited && o.StoppedAt.Equal(c.ExitedAt) {
			owned = true
		}
	}
	if !owned {
		problems = append(problems, ErrMissing)
	}
	return errors.Join(problems...)
}

func checkAdjacency(l Loaded, c Case) error {
	if len(c.Operations) < 2 || c.Start.Sequence <= 0 || len(c.Sends) != 1 || c.Sends[0].Sequence <= 0 {
		return ErrMissing
	}
	if !ImmediateAdjacent(c) || c.Before != nil || c.Sends[0].Sequence <= c.Start.Sequence {
		return errors.New("intervening foreground wait/observation or wrong immediate-send identity")
	}
	polls := map[string]bool{}
	for _, s := range c.Samples {
		polls[s.Command.Stdout] = true
	}
	for _, command := range l.Commands {
		if command.Sequence > c.Start.Sequence && command.Sequence < c.Sends[0].Sequence && !polls[command.Stdout] {
			return errors.New("another foreground command separated Start and immediate send")
		}
	}
	return nil
}

// Contradictions remain failures even if a later timeout prevented a capture.
func checkObservedStates(l Loaded, c Case) error {
	for _, s := range c.Samples {
		if s.Error != "" || checkSampleEvidence(l, s) != nil || s.Command.Started.Before(c.Start.Ended) {
			continue
		}
		if c.After.Identity.Launch != "" && !s.Identity.SameStart(c.After.Identity) {
			continue
		}
		if s.Unavailable != "" {
			return errors.New("unexpected readiness exclusion")
		}
		boundary := inputBoundary(c)
		if c.Form == "separate-enter" {
			boundary = c.Pause.Started
			if len(c.Sends) > 1 {
				boundary = c.Sends[1].Started
			}
		}
		noInput := c.Role == "zero-turn" || c.Form == "none" || c.Form != "immediate" && (boundary.IsZero() || s.Command.Ended.Before(boundary))
		if s.State != "pending" && s.State != "waiting" && (s.State != "working" || noInput) {
			return errors.New("observed state contradicts the no-input/turn contract")
		}
	}
	return nil
}

func commandOK(c runner.Command) bool {
	return c.Stdout != "" && c.ExitCode == 0 && !c.Timeout && c.SpawnError == ""
}
