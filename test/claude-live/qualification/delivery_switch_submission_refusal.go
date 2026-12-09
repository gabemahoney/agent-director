package qualification

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// This selects a failed command for downstream judgment, not a valid refusal.
// LoadCapture has already required an owned absence observation, SessionStart
// and no prompt start. Malformed responses must still reach the classifier.
func (c Capture) deliveryMissingTranscriptAttempt(o runner.Owned) bool {
	if c.Manifest.Phase != DeliverySwitchPhase || o.Native || o.StoppedAt.IsZero() {
		return false
	}
	for _, cmd := range c.Commands {
		if (cmd.Name != "DS1" && cmd.Name != "DS3") || cmd.ExitCode <= 0 || cmd.Timeout || cmd.SpawnError != "" {
			continue
		}
		if len(cmd.Argv) >= 2 && cmd.Argv[1] == "send-keys" && deliveryArg(cmd.Argv, "--instance-id") == o.InstanceID &&
			!cmd.Started.IsZero() && !cmd.Started.Before(o.Started) && !cmd.Ended.Before(cmd.Started) && !cmd.Ended.After(o.StoppedAt) {
			return true
		}
	}
	return false
}

// The file-reading adapter retains stderr envelopes too. Ordinary command
// observations already retain stdout; the pure judgments below read neither.
func deliveryRefusalEvidence(c *Capture) []runner.Result {
	var checks []runner.Result
	for _, cmd := range c.Commands {
		if (cmd.Name != "DS1" && cmd.Name != "DS3") || cmd.ExitCode == 0 || cmd.Stderr == "" {
			continue
		}
		b, err := c.read(cmd.Stderr)
		if err != nil {
			checks = append(checks, errorResult("public-error/"+cmd.Name, err))
			continue
		}
		if len(bytes.TrimSpace(b)) == 0 {
			continue
		}
		present := false
		for _, ob := range c.Observations {
			if ob.Kind == "delivery-switch-public" && ob.Case == cmd.Name && ob.Command == cmd.Stderr {
				present = true
			}
		}
		if !present {
			c.Observations = append(c.Observations, Observation{Kind: "delivery-switch-public", Case: cmd.Name, Instance: deliveryArg(cmd.Argv, "--instance-id"), Command: cmd.Stderr, Started: cmd.Started, Ended: cmd.Ended, Data: string(b)})
		}
	}
	return checks
}

// Only the two ordinary typed sends may report an existing refusal as
// incomplete delivery. Preserve command identity and the exact product facts;
// this grants neither a retry nor a waiver of independent intake/accounting.
func deliveryTypedRefusal(c Capture, cmd runner.Command) (json.RawMessage, error) {
	x, ok := c.caseByID(cmd.Name)
	if !ok {
		return nil, absent("send case absent")
	}
	if x.Mode != "typed" || x.Command != cmd.Stdout || !x.Started.Equal(cmd.Started) || !x.Ended.Equal(cmd.Ended) ||
		len(cmd.Argv) != 6 || !slices.Equal(cmd.Argv[2:], []string{"--instance-id", x.InstanceID, "--text", x.Text}) {
		return nil, corrupt("typed refusal command differs from frozen case")
	}
	commands := 0
	for _, other := range c.Commands {
		if other.Name == cmd.Name {
			commands++
		}
	}
	if commands != 1 {
		return nil, corrupt("typed refusal has ambiguous command identity")
	}
	if _, ok := c.ownerDuring(x.InstanceID, cmd.Started, cmd.Ended); !ok {
		return nil, absent("typed refusal lacks a unique owned Launch")
	}
	var raw json.RawMessage
	for _, ob := range c.Observations {
		if ob.Kind != "delivery-switch-public" || ob.Case != cmd.Name || len(bytes.TrimSpace([]byte(ob.Data))) == 0 {
			continue
		}
		if (ob.Command != cmd.Stdout && ob.Command != cmd.Stderr) || ob.Instance != x.InstanceID ||
			!ob.Started.Equal(cmd.Started) || !ob.Ended.Equal(cmd.Ended) || raw != nil {
			return nil, corrupt("typed refusal has contradictory response identity or streams")
		}
		raw = json.RawMessage(ob.Data)
	}
	var envelope struct {
		Name    string         `json:"err_name"`
		Details map[string]any `json:"err_details"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Name != "ErrSubmissionUnconfirmed" || !deliveryRefusalDetails(envelope.Details) {
		return nil, corrupt("typed send did not return a valid existing submission refusal; no retry is authorized")
	}
	return raw, absent("typed send returned ErrSubmissionUnconfirmed; delivery is not confirmed and no retry is authorized")
}

func deliveryRefusalDetails(d map[string]any) bool {
	state, ok := d["row_state"].(string)
	if !ok || !slices.Contains([]string{"pending", "waiting", "working", "ask_user", "check_permission", "ended", "missing"}, state) || d["submission_confirmed"] != false {
		return false
	}
	if len(d) == 3 && d["keys_sent"] == true {
		return true // Existing legacy attempted-input shape, with no outcome.
	}
	reason, ok := d["reason"].(string)
	return len(d) == 8 && ok && reason != "" && d["outcome"] == "not_started" && d["phase"] == "pre_input" &&
		d["bytes_attempted"] == float64(0) && d["enter_may_have_been_sent"] == false && d["keys_sent"] == false
}
