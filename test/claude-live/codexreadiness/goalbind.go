package codexreadiness

import (
	"encoding/json"
	"errors"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func readGoalSnapshot(l Loaded, ref string) (runner.Snapshot, error) {
	var snapshot runner.Snapshot
	raw, err := l.read(ref)
	if err == nil {
		err = json.Unmarshal(raw, &snapshot)
	}
	return snapshot, err
}

// A later actual agent record can follow a NULL observation of this Start.
// Both captures stay immutable and indexed; the real record, not the pane
// process number, supplies agent authority and must match the final owner.
// Future late-agent cases/tests must reuse this indexed transition check.
func checkGoalAgentTransition(l Loaded, c Case, prior, current Capture, owner runner.Owned) error {
	if err := errors.Join(checkCaptureBinding(l, prior), checkCaptureBinding(l, current)); err != nil {
		return err
	}
	conflict := errors.New("goal Start process proof differs from its recorded launch")
	a, b := prior.Identity, current.Identity
	if !goalNoInputCase(l.Bundle.Phase, c) || prior.IdentityRef == current.IdentityRef || !a.SameStart(b) || a.Agent != b.Agent || a.Pane != b.Pane || a.PID != 0 || a.ProcessStart != "" || b.PID <= 0 || b.ProcessStart == "" || owner.InstanceID != b.Instance || owner.LaunchToken != b.Launch || owner.Agent != b.Agent || owner.Socket != b.Socket || !owner.AllowPaneExit || owner.PID != b.PID || owner.ProcessStart != b.ProcessStart {
		return conflict
	}
	if c.Kind == "resume" && (a.Session != b.Session || a.Transcript != b.Transcript) {
		return conflict
	}
	before, beforeErr := readGoalSnapshot(l, prior.IdentityRef)
	after, afterErr := readGoalSnapshot(l, current.IdentityRef)
	if err := errors.Join(beforeErr, afterErr); err != nil {
		return err
	}
	if before.StoreID != a.Store || after.StoreID != b.Store || before.InstanceID != a.Instance || after.InstanceID != b.Instance || len(before.Tables["spawns"]) != 1 || len(after.Tables["spawns"]) != 1 || before.Observed.IsZero() || before.ReadCompleted.Before(before.Observed) || after.Observed.Before(before.ReadCompleted) || after.ReadCompleted.Before(after.Observed) {
		return conflict
	}
	row := before.Tables["spawns"][0]
	_, hasPID := row["pid"]
	_, hasStart := row["proc_starttime"]
	if !hasPID || !hasStart || row["pid"] != nil || row["proc_starttime"] != nil || owner.PanePID <= 0 || owner.PaneStart == "" {
		return conflict
	}
	for _, snapshot := range []runner.Snapshot{before, after} {
		r := snapshot.Tables["spawns"][0]
		if runner.Number(r, "pane_pid") != int64(owner.PanePID) || runner.Text(r, "pane_starttime") != owner.PaneStart {
			return conflict
		}
	}
	return nil
}

// checkGoalBeforeAgent validates an optional immutable NULL-to-agent capture pair.
// Future late-agent cases/tests must reuse this transition validator.
func checkGoalBeforeAgent(l Loaded, c Case) error {
	if c.BeforeAgent == nil {
		return nil
	}
	for _, o := range l.Manifest.Owned {
		if o.InstanceID == c.After.Identity.Instance && o.LaunchToken == c.After.Identity.Launch {
			return checkGoalAgentTransition(l, c, *c.BeforeAgent, c.After, o)
		}
	}
	return ErrMissing
}
