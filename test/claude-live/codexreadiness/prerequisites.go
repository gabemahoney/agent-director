package codexreadiness

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// Prerequisites are retained status projections and candidate receipts. Offline
// analysis never repeats provider probes or inspects the installation.
func checkPrerequisites(l Loaded) error {
	read := func(ref string, value any) error {
		data, err := l.read(ref)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, value)
	}
	var problems []error
	var auth struct {
		LoggedIn     bool `json:"logged_in"`
		Subscription bool `json:"subscription"`
	}
	err := read("raw/auth-status.json", &auth)
	problems = append(problems, err)
	if err == nil && (!auth.LoggedIn || !auth.Subscription) {
		problems = append(problems, ErrMissing)
	}
	var proof runner.CandidateEvidence
	proofErr := read("raw/candidate-installed.json", &proof)
	problems = append(problems, proofErr)
	if proofErr == nil && (proof.Schema != runner.Schema || proof.RunID != l.Bundle.RunID || !proof.Installed || !reflect.DeepEqual(proof.Kit, l.Bundle.Kit) || proof.KitSHA256 == "" || proof.KitSHA256 != l.Manifest.KitSHA256 || proof.ProviderVersion != l.Bundle.Campaign.ClaudeVersion) {
		problems = append(problems, errors.New("installed runtime/admin receipt differs from candidate"))
	}
	commands := map[string]runner.Command{}
	version, subscription, claudeAuth := false, false, false
	for _, command := range l.Commands {
		commands[command.Stdout] = command
		if !commandOK(command) {
			continue
		}
		switch command.Name {
		case "claude-auth-status-redacted":
			claudeAuth = claudeAuth || command.Stdout == "raw/auth-status.json"
		case "codex-version":
			data, err := l.read(command.Stdout)
			problems = append(problems, err)
			if err == nil {
				version = version || len(command.Argv) == 2 && command.Argv[0] == l.Bundle.Campaign.CodexPath && command.Argv[1] == "--version" && strings.TrimSpace(string(data)) == l.Bundle.Campaign.CodexVersion
			}
		case "codex-login-status-redacted":
			var status struct {
				Redacted bool `json:"redacted"`
				Accepted bool `json:"accepted"`
			}
			err := read(command.Stdout, &status)
			problems = append(problems, err)
			if err == nil {
				subscription = subscription || status.Redacted && status.Accepted && reflect.DeepEqual(command.Argv, []string{l.Bundle.Campaign.CodexPath, "login", "status"})
			}
		}
	}
	if !version || !subscription || !claudeAuth {
		problems = append(problems, ErrMissing)
	}
	// Missing login or provider evidence must not suppress a contradictory
	// runtime/admin receipt. Only references from a readable receipt are used.
	if proofErr == nil {
		for _, ref := range []string{proof.RuntimeCommand, proof.AdminCommand} {
			if !commandOK(commands[ref]) {
				problems = append(problems, ErrMissing)
				continue
			}
			var result struct {
				Version string `json:"version"`
				Commit  string `json:"commit"`
			}
			err := read(ref, &result)
			problems = append(problems, err)
			if err == nil && (result.Version != l.Bundle.Kit.Version || result.Commit != l.Bundle.Kit.CommitStamp) {
				problems = append(problems, errors.New("installed component version differs from kit"))
			}
		}
		if !commandOK(commands[proof.ProviderCommand]) {
			problems = append(problems, ErrMissing)
		} else {
			data, err := l.read(proof.ProviderCommand)
			problems = append(problems, err)
			if err == nil && strings.TrimSpace(string(data)) != l.Bundle.Campaign.ClaudeVersion {
				problems = append(problems, errors.New("Claude version differs from prerequisite"))
			}
		}
	}
	return errors.Join(problems...)
}
