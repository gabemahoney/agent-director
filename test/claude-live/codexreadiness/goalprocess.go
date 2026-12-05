package codexreadiness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// Pane authority is limited to the goal chain's no-input Starts. It never
// changes the meaning of an agent PID or grants a default owner pane fallback.
// Future no-input goal cases/tests must reuse this eligibility check.
func goalNoInputCase(phase string, c Case) bool {
	if !goalPhase(phase) || c.Form != "none" || c.Prompt != "" || c.Count != nil || len(c.Sends) != 0 {
		return false
	}
	return c.Kind == "resume" && (c.Role == "goal-resumed" || phase == "completed-goal" && c.Role == "goal-later") || phase == "completed-goal" && c.Kind == "reuse-codex" && c.Role == "goal-reused"
}

func (e *exercise) goalProcessIdentity(ctx context.Context, prior Identity) (Identity, runner.Snapshot, runner.Owned, error) {
	i, snapshot, err := ReadIdentity(ctx, e.c, prior.Instance)
	if err != nil {
		return i, snapshot, runner.Owned{}, err
	}
	if !prior.SameStart(i) || prior.Pane != i.Pane || prior.Agent != i.Agent {
		return i, snapshot, runner.Owned{}, errors.New("owned Start changed before process check")
	}
	row := snapshot.Tables["spawns"][0]
	if (i.PID == 0) != (i.ProcessStart == "") || i.PID < 0 || i.PID == 0 && (row["pid"] != nil || row["proc_starttime"] != nil) {
		return i, snapshot, runner.Owned{}, errors.New("goal resume has a partial agent process identity")
	}
	if prior.PID > 0 && (i.PID != prior.PID || i.ProcessStart != prior.ProcessStart) {
		return i, snapshot, runner.Owned{}, errors.New("owned agent process identity changed")
	}
	for index, o := range e.r.Manifest.Owned {
		if o.InstanceID != i.Instance || o.LaunchToken != i.Launch {
			continue
		}
		if (o.PID == 0) != (o.ProcessStart == "") || o.PID < 0 {
			return i, snapshot, o, errors.New("goal resume has a partial agent process identity")
		}
		if o.PID > 0 && (i.PID != o.PID || o.ProcessStart != "" && i.ProcessStart != o.ProcessStart) {
			return i, snapshot, o, errors.New("owned agent process identity changed")
		}
		if err = e.r.BindOwned(snapshot); err != nil {
			return i, snapshot, o, err
		}
		o = e.r.Manifest.Owned[index]
		if !o.AllowPaneExit && i.PID == 0 {
			return i, snapshot, o, fmt.Errorf("%w: owned Start has not recorded an agent process identity", ErrMissing)
		}
		return i, snapshot, o, nil
	}
	return i, snapshot, runner.Owned{}, errors.New("process check has no bound owner")
}

// captureResumeArgv collects owned argv with pane proof and late-agent captures.
// Future no-input goal cases/tests must reuse this collector and its proofs.
func (e *exercise) captureResumeArgv(ctx context.Context, c *Case, label string) error {
	i, before, owner, err := e.goalProcessIdentity(ctx, c.After.Identity)
	if err != nil {
		return err
	}
	if goalNoInputCase(e.o.Phase, *c) && c.After.Identity.PID == 0 && i.PID > 0 {
		// A hook may bind after the original immutable After observation.
		// Keep it, and collect the actual agent into new complete refs.
		prior := c.After
		fresh := Collect(ctx, e.r, e.c, i, label+"-agent-after", c.Start.Started)
		if len(fresh.Errors) != 0 {
			return fmt.Errorf("%w: late goal agent capture incomplete", ErrMissing)
		}
		l := Loaded{Root: e.r.Evidence.Root, Bundle: *e.b, Manifest: e.r.Manifest}
		if err = checkGoalAgentTransition(l, *c, prior, fresh, owner); err != nil {
			return err
		}
		c.BeforeAgent, c.After = &prior, fresh
	}
	pid, start := i.PID, i.ProcessStart
	pane := pid == 0
	unavailable := "resume process unavailable for launch-session binding"
	if pane {
		if !goalNoInputCase(e.o.Phase, *c) || !owner.AllowPaneExit {
			return fmt.Errorf("%w: owned Start has not recorded an agent process identity", ErrMissing)
		}
		pid, start = owner.PanePID, owner.PaneStart
		unavailable = "goal resume pane process unavailable for launch-session binding"
	}
	if gone, checkErr := runner.ProcessGone(pid, start); checkErr != nil || gone {
		return errors.New(unavailable)
	}
	var raw []byte
	if e.resumeArgv != nil {
		raw, err = e.resumeArgv(i) // The seam receives the unchanged agent identity.
	} else {
		raw, err = readNoFollow("/proc/"+strconv.Itoa(pid)+"/cmdline", 1<<20)
	}
	if err != nil {
		return err
	}
	afterIdentity, after, afterOwner, err := e.goalProcessIdentity(ctx, i)
	if err != nil {
		return err
	}
	if pane && (afterOwner.PanePID != pid || afterOwner.PaneStart != start) {
		return errors.New("owned pane process identity changed")
	}
	if pane && afterIdentity.PID > 0 {
		// The bind is monotonic: the next read must keep this real agent.
		// Re-read its argv rather than attributing the earlier pane bytes to it.
		return e.captureResumeArgv(ctx, c, label)
	}
	if !pane && (afterIdentity.PID != pid || afterIdentity.ProcessStart != start) {
		return errors.New("owned agent process identity changed")
	}
	if gone, checkErr := runner.ProcessGone(pid, start); checkErr != nil || gone {
		return errors.New(unavailable)
	}
	if pane {
		proof := &LaunchProcess{Source: "pane", PID: pid, ProcessStart: start, BeforeIdentityRef: "raw/" + label + "-argv-before-store.json", AfterIdentityRef: "raw/" + label + "-argv-after-store.json"}
		if err = e.r.Evidence.JSON(proof.BeforeIdentityRef, before); err != nil {
			return err
		}
		if err = e.r.Evidence.JSON(proof.AfterIdentityRef, after); err != nil {
			return err
		}
		c.LaunchProcess = proof
	}
	c.LaunchArgvRef = "raw/" + label + "-resume-argv.bin"
	if err = e.r.Evidence.Put(c.LaunchArgvRef, raw); err != nil {
		return err
	}
	l := Loaded{Root: e.r.Evidence.Root, Bundle: *e.b, Manifest: e.r.Manifest}
	if c.Kind == "resume" {
		return checkResumeArgv(l, *c, i.Session)
	}
	return checkGoalReuseArgv(l, *c)
}

// checkGoalStartProcess validates indexed pane argv proof and later agent binds.
// Future no-input goal cases/tests must reuse this Start proof validator.
func checkGoalStartProcess(l Loaded, c Case) error {
	p := c.LaunchProcess
	if p == nil || p.BeforeIdentityRef == "" || p.AfterIdentityRef == "" {
		return fmt.Errorf("%w: goal Start lacks separately bound pane process evidence", ErrMissing)
	}
	conflict := errors.New("goal Start process proof differs from its recorded launch")
	if !goalNoInputCase(l.Bundle.Phase, c) || p.Source != "pane" || p.PID <= 0 || p.ProcessStart == "" || p.BeforeIdentityRef == p.AfterIdentityRef {
		return conflict
	}
	i := c.After.Identity
	bound := false
	var owner runner.Owned
	for _, o := range l.Manifest.Owned {
		if o.InstanceID == i.Instance && o.LaunchToken == i.Launch && o.Agent == i.Agent && o.Socket == i.Socket && o.AllowPaneExit && o.PanePID == p.PID && o.PaneStart == p.ProcessStart {
			owner, bound = o, true
		}
	}
	if !bound {
		return conflict
	}
	var before, after runner.Snapshot
	for n, ref := range []string{p.BeforeIdentityRef, p.AfterIdentityRef} {
		raw, err := l.read(ref)
		if err != nil {
			return errors.Join(conflict, err)
		}
		var s runner.Snapshot
		if err = json.Unmarshal(raw, &s); err != nil {
			return errors.Join(conflict, err)
		}
		if s.StoreID != i.Store || s.InstanceID != i.Instance || len(s.Tables["spawns"]) != 1 {
			return conflict
		}
		r := s.Tables["spawns"][0]
		_, hasPID := r["pid"]
		_, hasStart := r["proc_starttime"]
		actual := identityFrom(l.Bundle.Campaign.Store, s)
		if !i.SameStart(actual) || actual.Agent != i.Agent || actual.Session != i.Session || actual.Transcript != i.Transcript || !hasPID || !hasStart || r["pid"] != nil || r["proc_starttime"] != nil || runner.Number(r, "pane_pid") != int64(p.PID) || runner.Text(r, "pane_starttime") != p.ProcessStart || actual.Pane != i.Pane {
			return conflict
		}
		if s.Observed.IsZero() || s.ReadCompleted.Before(s.Observed) {
			return conflict
		}
		if n == 0 {
			before = s
		} else {
			if s.Observed.Before(before.ReadCompleted) {
				return conflict
			}
			after = s
		}
	}
	if owner.PID != 0 || owner.ProcessStart != "" {
		if err := checkGoalAgentTransition(l, c, c.After, c.Ended, owner); err != nil {
			return err
		}
		ended, err := readGoalSnapshot(l, c.Ended.IdentityRef)
		if err != nil {
			return err
		}
		if ended.Observed.Before(after.ReadCompleted) {
			return conflict
		}
	}
	if c.Kind == "resume" {
		return checkResumeArgv(l, c, i.Session)
	}
	return checkGoalReuseArgv(l, c)
}

func checkGoalReuseArgv(l Loaded, c Case) error {
	raw, err := l.read(c.LaunchArgvRef)
	if err != nil {
		return err
	}
	args := bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0})
	if len(args) == 0 || string(args[0]) != l.Bundle.Campaign.CodexPath {
		return errors.New("goal reuse launch does not name its native executable")
	}
	return nil
}
