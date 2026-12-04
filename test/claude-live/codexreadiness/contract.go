package codexreadiness

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

const currentProfileID = "codex-0166-fallback-20s-v2"
const retainedProfileID = "codex-0166-fallback-20s-v1"

// Setup uses only this reviewed profile. A changed input stops setup;
// updating a hash requires re-reading its contract.
var contractInputs = map[string]string{
	"docs/caller-contract.md":               "3104062b58050e40340ef010365a115735886c15b9d700c08fa5c6073a2a8bb9",
	"pkg/api/sendkeys.go":                   "9064b090ebd1c0fa96d04a61af2728146ba73fe33b04d4b0f1b614f179c65e0d",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "6799b57419c51b3eb88d4c4b04ce92b4e96ba3e75c2f494686341d7e39283586",
	"pkg/api/input_admission.go":            "c50c7f5affa4582ec35cc6b5eb95e7962263e545319e9ec7c1d86ee241736ff3",
}

// Retained cr-e37d evidence records v1. The v2 pause-only doc correction
// changes none of SR-4.1, SR-4.2 or D7's send results, so v1 remains reviewed
// for loading evidence with its exact original hashes, never for new setup.
var retainedContractInputs = map[string]string{
	"docs/caller-contract.md":               "23efd31146596be50a81ebe38833ef44affe689aeb64fbed1711b5f263e5a2b0",
	"pkg/api/sendkeys.go":                   "9064b090ebd1c0fa96d04a61af2728146ba73fe33b04d4b0f1b614f179c65e0d",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "6799b57419c51b3eb88d4c4b04ce92b4e96ba3e75c2f494686341d7e39283586",
	"pkg/api/input_admission.go":            "c50c7f5affa4582ec35cc6b5eb95e7962263e545319e9ec7c1d86ee241736ff3",
}

type Profile struct {
	ID             string            `json:"id"`
	Inputs         map[string]string `json:"inputs"`
	PendingSeconds int               `json:"pending_seconds"`
}

func LoadProfile(kit string) (Profile, error) {
	p := Profile{ID: currentProfileID, PendingSeconds: 20, Inputs: map[string]string{}}
	for path, expected := range contractInputs {
		b, err := runner.Read(kit, "readiness/"+path)
		if err != nil {
			return p, err
		}
		p.Inputs[path] = runner.Digest(b)
		if p.Inputs[path] != expected {
			return p, fmt.Errorf("unsupported send contract: %s changed", path)
		}
	}
	return p, nil
}

func (p Profile) Validate() error {
	var inputs map[string]string
	switch p.ID {
	case currentProfileID:
		inputs = contractInputs
	case retainedProfileID:
		inputs = retainedContractInputs
	default:
		return errors.New("unknown send-result profile")
	}
	if p.PendingSeconds != 20 || len(p.Inputs) != len(inputs) {
		return errors.New("unknown send-result profile")
	}
	for name, hash := range inputs {
		if p.Inputs[name] != hash {
			return errors.New("unqualified contract provenance")
		}
	}
	return nil
}

// ResultMatches does not infer delivery from a reply. Whole-input and turn
// observations are independent checks. A pre-input refusal never matches.
func (p Profile) ResultMatches(path, form string, c runner.Command, data []byte) bool {
	if p.Validate() != nil || (path != "waiting" && path != "pending") || c.Timeout || c.SpawnError != "" {
		return false
	}
	var result map[string]json.RawMessage
	if json.Unmarshal(data, &result) != nil || result == nil {
		return false
	}
	if c.ExitCode == 0 {
		return len(result) == 0
	}
	if path != "pending" || form != "ordinary" {
		return false
	}
	var name string
	if json.Unmarshal(result["err_name"], &name) != nil || name != "ErrSubmissionUnconfirmed" {
		return false
	}
	var details map[string]any
	if json.Unmarshal(result["err_details"], &details) != nil {
		return false
	}
	_, hasOutcome := details["outcome"]
	state, ok := details["row_state"].(string)
	return !hasOutcome && ok && state != "" && details["keys_sent"] == true && details["submission_confirmed"] == false
}
