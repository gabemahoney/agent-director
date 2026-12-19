package spawn

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
)

// b.xdb/R2-2: preserve provider configuration, force Goals only in the helper,
// and leave the caller argv unchanged. Profile equivalence remains unproved.
func TestCodexGoalArguments(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()
	for _, tc := range []struct {
		name            string
		args, projected []string
	}{
		{"ordinary", []string{"--model=gpt-6", "--sandbox", "workspace-write", "--no-alt-screen"}, nil},
		{"goals disabled split", []string{"--disable", "goals"}, nil},
		{"goals enabled equals", []string{"--enable=goals"}, nil},
		{"repeated mixed toggles", []string{"--enable", "goals", "--disable=goals", "--enable=other", "--disable", "unrelated", "--enable=goals", "--disable", "goals", "--disable=goals_extra", "--enable=goals2"}, []string{"--enable", "other", "--disable", "unrelated", "--disable", "goals_extra", "--enable", "goals2"}},
		{"raw dotted and table overrides", []string{"-c", "features.goals=false", `--config=features={goals=false,other=true}`, "--disable=goals", "-c", `sqlite_home="/selected"`}, []string{"--config", "features.goals=false", "--config", "features={goals=false,other=true}", "--config", `sqlite_home="/selected"`}},
		{"configuration", []string{"-c", `sqlite_home="/selected"`, `--config=model_reasoning_effort="high"`, "--enable=feature", "--disable=other"}, []string{"--config", `sqlite_home="/selected"`, "--config", `model_reasoning_effort="high"`, "--enable", "feature", "--disable", "other"}},
		{"CSCB persona", []string{`--config=mcp_servers.persona.url="http://fixture.invalid"`, `--config=mcp_servers.persona.http_headers={"x-persona"="synthetic"}`, `--config=mcp_servers.persona.tools.reply.approval_mode="approve"`, "--disable=default_mode_request_user_input", "--config=tools.experimental_request_user_input.enabled=false", "--disable=send_message_to_user_async", "--config=check_for_update_on_startup=false", "--config=notice.hide_rate_limit_model_nudge=true", `--config=developer_instructions="fixture"`, "--disable=goals", "--model=gpt-6", `--config=model_reasoning_effort="high"`}, []string{"--config", `mcp_servers.persona.url="http://fixture.invalid"`, "--config", `mcp_servers.persona.http_headers={"x-persona"="synthetic"}`, "--config", `mcp_servers.persona.tools.reply.approval_mode="approve"`, "--disable", "default_mode_request_user_input", "--config", "tools.experimental_request_user_input.enabled=false", "--disable", "send_message_to_user_async", "--config", "check_for_update_on_startup=false", "--config", "notice.hide_rate_limit_model_nudge=true", "--config", `developer_instructions="fixture"`, "--config", `model_reasoning_effort="high"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := slices.Clone(tc.args)
			got, dir, ok := codexGoalArguments(tc.args, cwd)
			want := append(append([]string{"--strict-config"}, tc.projected...), "--enable", "goals", "app-server")
			if !ok || dir != cwd || !slices.Equal(got, want) || !slices.Equal(before, tc.args) {
				t.Fatal("helper projection, cwd or original argv changed (values withheld)")
			}
		})
	}
	for _, args := range [][]string{{"--cd", "elsewhere"}, {"-p", "profile"}, {"--profile=profile"}, {"--profile", "profile", "--enable=goals"}, {"--remote", "remote"}, {"--worktree"}, {"--oss"}, {"--local-provider", "ollama"}, {"--unknown-context"}, {"-c"}, {"--", "--enable=feature"}} {
		t.Run("exclude "+args[0], func(t *testing.T) {
			if got, dir, ok := codexGoalArguments(args, cwd); ok || got != nil || dir != "" {
				t.Fatal("unsupported provider context accepted (values withheld)")
			}
		})
	}
	if _, _, ok := codexGoalArguments(nil, "relative"); ok {
		t.Fatal("relative cwd accepted")
	}
}

type goalCheckEnvironment struct {
	env   map[string]string
	calls int
}

func (e *goalCheckEnvironment) LaunchEnvironment(_ string, _ []string, extra map[string]string, names []string) (map[string]string, error) {
	e.calls++
	if names != nil {
		panic("goal selection needs a complete environment")
	}
	out := maps.Clone(e.env)
	maps.Copy(out, extra)
	return out, nil
}

// b.xdb: select privately, strip stale identities/host credentials and resolve
// the executable from the selected PATH, without any provider database.
func TestCodexGoalSelectedContext(t *testing.T) {
	t.Parallel()
	p := codexfix.NewGoalProgram(t, "result", "none")
	root := t.TempDir()
	selected := map[string]string{"PATH": filepath.Dir(p.Path) + ":/usr/bin:/bin", "HOME": root, "CODEX_HOME": root, "CODEX_SQLITE_HOME": filepath.Join(root, "custom"), "SELECTED_ACCOUNT": "synthetic-account", "EMPTY_SELECTOR": "", "AGENT_DIRECTOR_INSTANCE_ID": "stale", "TMUX": "old", "TMUX_PANE": "%old", "OPENROUTER_API_KEY": "synthetic-host-only"}
	before := maps.Clone(selected)
	client := &goalCheckEnvironment{env: selected}
	in := CodexGoalInput{CWD: root, Socket: filepath.Join(root, "sock"), SessionID: codexTestSession}
	got := CheckCodexResumeGoal(client, in)
	if got.Reason != "" || got.Fatal != nil || got.Cause != "no_goal" || client.calls != 1 {
		t.Fatalf("selected no-goal=%+v calls=%d", got, client.calls)
	}
	start := p.Observations(t)[0]
	want := map[string]string{"HOME": root, "CODEX_HOME": root, "CODEX_SQLITE_HOME": filepath.Join(root, "custom"), "SELECTED_ACCOUNT": "synthetic-account", "EMPTY_SELECTOR": "", "BASH_ENV": ""}
	if !maps.Equal(start.Environment, want) || len(start.Identities) != 0 || !maps.Equal(selected, before) {
		t.Fatal("helper context differs, leaked identity, or source environment mutated")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("query wrote provider files: %v, %v", entries, err)
	}
}

// b.erq/b.xdb: preserve the non-absolute composed-home refusal before any
// provider lookup, even when that lookup would return a passing null goal.
func TestCodexGoalSelectedHome(t *testing.T) {
	t.Parallel()
	for _, home := range []string{"absolute", "relative", "~/.codex", " \t ", "", "unset"} {
		t.Run(home, func(t *testing.T) {
			p := codexfix.NewGoalProgram(t, "result", "none")
			root := t.TempDir()
			env := map[string]string{"HOME": root, "PATH": "/usr/bin:/bin"}
			if home != "unset" {
				env["CODEX_HOME"] = home
			}
			if home == "absolute" {
				env["CODEX_HOME"] = root
			}
			before := maps.Clone(env)
			client := &goalCheckEnvironment{env: env}
			got := CheckCodexResumeGoal(client, CodexGoalInput{
				Program: p.Path, CWD: root, SessionID: codexTestSession,
				Socket: filepath.Join(root, "launch.sock"),
			})
			want := CodexGoalResult{Cause: "no_goal"}
			if home != "absolute" && home != "" && home != "unset" {
				want = codexGoalExcluded("home_unknown")
				if _, err := os.Stat(p.Record); !os.IsNotExist(err) {
					t.Fatalf("relative home reached provider lookup: %v", err)
				}
			} else if calls := p.Observations(t); len(calls) == 0 {
				t.Fatal("usable home did not reach provider lookup")
			}
			if got != want || client.calls != 1 || !maps.Equal(env, before) {
				t.Fatalf("home selection = %+v, calls %d; want %+v without environment mutation", got, client.calls, want)
			}
		})
	}
}
