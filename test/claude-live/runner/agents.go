package runner

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
)

// CodexSubscription checks the selected executable without reading credentials,
// copying a provider home or spending a turn. Future First Prompt setup reuses it.
func (r *Run) CodexSubscription(ctx context.Context, program string) error {
	_, err := r.Commands.CheckStatus(ctx, "codex-login-status-redacted", 15*time.Second, func(out, errout []byte) bool {
		return strings.TrimSpace(string(out)+string(errout)) == "Logged in using ChatGPT"
	}, program, "login", "status")
	return err
}

// MakeAgentTemplate is the minimal public-CLI adapter shared by live families.
// Executable selection belongs to installation configuration, not Templates.
func (r *Run) MakeAgentTemplate(ctx context.Context, name, agent, cwd string, args []string, extra ...map[string]string) error {
	if !strings.HasPrefix(name, "live-") || (agent != "codex" && agent != "claude") {
		return errors.New("template is not run-owned")
	}
	argv := []string{"make-template", "--name", name, "--agent", agent, "--cwd", cwd}
	if agent == "claude" {
		argv = append(argv, "--delivery", "busy_send")
	}
	for _, arg := range args {
		argv = append(argv, "--agent-args="+arg)
	}
	for _, environment := range extra {
		keys := make([]string, 0, len(environment))
		for key := range environment {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			argv = append(argv, "--extra-env", key+"="+environment[key])
		}
	}
	_, _, err := r.AD(ctx, "make-"+agent+"-template", argv...)
	return err
}
