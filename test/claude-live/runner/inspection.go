package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// InspectionContext lets failure diagnostics finish after a cancelled command,
// within ten seconds and the phase's existing hard deadline. It adds no retry
// or extra wait to the product's pause contract.
func (r *Run) InspectionContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline := r.Now().Add(10 * time.Second)
	if !r.Manifest.Deadline.IsZero() && r.Manifest.Deadline.Before(deadline) {
		deadline = r.Manifest.Deadline
	}
	return context.WithDeadline(context.WithoutCancel(ctx), deadline)
}

// inspectBeforeStop preserves both product observations, including failures,
// before a destructive command. A gone pane is still useful evidence, never
// process-exit proof. Unavailable inspection or evidence prevents the later
// kill; only read-pane's explicit GONE result permits a missing pane capture.
func (r *Run) inspectBeforeStop(ctx context.Context, name, id string) error {
	index := -1
	for i := len(r.Manifest.Owned) - 1; i >= 0; i-- {
		if o := r.Manifest.Owned[i]; !o.Native && o.InstanceID == id {
			index = i
			break
		}
	}
	if index < 0 {
		return fmt.Errorf("stop inspection requires an owned product instance: %q", id)
	}
	_, owned, err := r.refreshOwned(ctx, index)
	if err != nil {
		return err
	}
	if r.NoPaneStops {
		get, _, getErr := r.AD(ctx, name+"-get", "get", "--instance-id", id)
		if err = r.Evidence.JSON(fmt.Sprintf("raw/commands/%04d-keyless-inspection.json", get.Sequence), struct {
			Owned Owned   `json:"owned"`
			Get   Command `json:"get"`
		}{owned, get}); err != nil {
			return errors.Join(err, getErr)
		}
		_, _, err = r.refreshOwned(ctx, index)
		return errors.Join(getErr, err)
	}
	// Read the pane first: get performs recovery and can change the row state.
	pane, _, paneErr := r.AD(ctx, name+"-pane", "read-pane", "--instance-id", id, "--n-lines", "80")
	get, _, getErr := r.AD(ctx, name+"-get", "get", "--instance-id", id)
	var failures []string
	for _, e := range []error{paneErr, getErr} {
		if e != nil {
			failures = append(failures, e.Error())
			r.Problem("stop-inspection", "not_completed", e)
		}
	}
	// Put indexes only fully written/closed artifacts. Persist this small index
	// and the command records now, before cleanup can remove any session; the
	// final manifest also includes all these immutable files.
	artifacts := map[string]Artifact{}
	r.Evidence.mu.Lock()
	for _, ref := range []string{pane.Stdout, pane.Stderr, get.Stdout, get.Stderr} {
		if a, ok := r.Evidence.artifacts[ref]; ok {
			artifacts[ref] = a
		} else {
			err = errors.Join(err, fmt.Errorf("stop inspection output not retained: %q", ref))
		}
	}
	r.Evidence.mu.Unlock()
	if err != nil {
		return err
	}
	record := struct {
		Owned     Owned               `json:"owned"`
		Pane      Command             `json:"pane"`
		Get       Command             `json:"get"`
		Errors    []string            `json:"errors,omitempty"`
		Artifacts map[string]Artifact `json:"artifacts"`
	}{owned, pane, get, failures, artifacts}
	if err = r.Evidence.JSON(fmt.Sprintf("raw/commands/%04d-inspection.json", pane.Sequence), record); err != nil {
		return err
	}
	if paneErr != nil {
		data, readErr := Read(r.Evidence.Root, pane.Stderr)
		var failure struct {
			Name string `json:"err_name"`
		}
		if readErr != nil || pane.Timeout || pane.SpawnError != "" || json.Unmarshal(data, &failure) != nil || failure.Name != "ErrTmuxCaptureFailed" {
			return errors.Join(errors.New("pane inspection unavailable; no kill sent"), paneErr, getErr, readErr)
		}
	}
	if getErr != nil {
		return fmt.Errorf("get inspection unavailable; no kill sent: %w", getErr)
	}
	// get may have recovered the row. A replacement revokes kill authority.
	_, _, err = r.refreshOwned(ctx, index)
	return err
}

func (r *Run) inspectBeforeNativeStop(ctx context.Context) error {
	var problems []error
	for _, o := range r.Manifest.Owned {
		if !o.Native && !o.Exited {
			if err := r.inspectBeforeStop(ctx, "native-stop-inspection", o.InstanceID); err != nil {
				problems = append(problems, err)
			}
		}
	}
	return errors.Join(problems...)
}
