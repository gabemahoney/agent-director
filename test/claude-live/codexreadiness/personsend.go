package codexreadiness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// Only the person's guarded startup answer may use the documented accepted
// keys/unconfirmed result. Later machine readiness and no-input checks remain
// necessary; this result supplies neither proof and authorizes no retry.
// Future person cases/tests must reuse this outcome check without replay.
func checkPersonSend(l Loaded, command runner.Command) error {
	if command.Timeout {
		return errors.New("person answer send timed out")
	}
	if commandOK(command) {
		return nil
	}
	if command.ExitCode != 1 || command.SpawnError != "" {
		return errors.New("person answer send returned an unsupported error")
	}
	path, err := runner.Confined(l.Root, command.Stderr)
	if err != nil {
		return err
	}
	raw, err := readNoFollow(path, 16384)
	if err != nil {
		if info, statErr := os.Lstat(path); statErr == nil && info.Mode().IsRegular() && info.Size() > 16384 {
			return errors.New("person answer send stderr exceeds 16384 bytes")
		}
		return err
	}
	if l.Manifest.Artifacts != nil {
		want, ok := l.Manifest.Artifacts[command.Stderr]
		if !ok || want.SHA256 != runner.Digest(raw) || want.Bytes != int64(len(raw)) {
			return fmt.Errorf("artifact integrity: %s", command.Stderr)
		}
	}
	var envelope struct {
		Name    string                     `json:"err_name"`
		Details map[string]json.RawMessage `json:"err_details"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return errors.New("person answer send stderr is not a JSON error")
	}
	if envelope.Name != "ErrSubmissionUnconfirmed" {
		return errors.New("person answer send returned an unsupported error")
	}
	if _, present := envelope.Details["outcome"]; present {
		return errors.New("person answer send has a native outcome")
	}
	var keys, confirmed *bool
	if json.Unmarshal(envelope.Details["keys_sent"], &keys) != nil || keys == nil || !*keys {
		return errors.New("person answer send lacks accepted-key evidence")
	}
	if json.Unmarshal(envelope.Details["submission_confirmed"], &confirmed) != nil || confirmed == nil {
		return errors.New("person answer send lacks an explicit unconfirmed result")
	}
	if *confirmed {
		return errors.New("person answer send contradicts an unconfirmed outcome")
	}
	return nil
}

func checkPersonTurnStarts(l Loaded, c Case) error {
	var problems []error
	for _, o := range l.Manifest.Owned {
		if o.InstanceID == c.After.Identity.Instance && o.LaunchToken == c.After.Identity.Launch && o.ObservedTurns != 0 {
			problems = append(problems, errors.New("person startup observed a turn start"))
		}
	}
	refs := []string{c.After.IdentityRef, c.Ended.IdentityRef}
	for _, sample := range c.Samples {
		if sample.Identity.SameStart(c.After.Identity) {
			refs = append(refs, sample.BeforeIdentityRef, sample.AfterIdentityRef)
		}
	}
	for _, ref := range refs {
		raw, err := l.read(ref)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		var snapshot runner.Snapshot
		if err = json.Unmarshal(raw, &snapshot); err != nil {
			problems = append(problems, err)
			continue
		}
		for _, row := range snapshot.Tables["spawns"] {
			if runner.Text(row, "instance_id") == c.After.Identity.Instance && runner.Text(row, "launch_token") == c.After.Identity.Launch && runner.Number(row, "turn_starts") != 0 {
				problems = append(problems, errors.New("person startup observed a turn start"))
			}
		}
	}
	return errors.Join(problems...)
}
