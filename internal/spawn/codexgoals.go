package spawn

import (
	"errors"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/hostenv"
	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/google/uuid"
)

// CodexGoalInput is the prospective resume. Program is the already-resolved
// executable. Environment, if supplied, is shared with the actual create.
// Never persist or log either environment map.
type CodexGoalInput struct {
	ExtraEnv                               map[string]string
	Args                                   []string
	CWD, SessionID, TranscriptPath, Socket string
	ClientEnv                              []string
	Program                                string
	Environment                            map[string]string
}

// CodexGoalResult excludes uncertainty with resume_goal. Fatal means helper
// cleanup is unproved: fail before files, pending or create. No raw provider
// payload, path, goal text or credential is retained in diagnostics.
type CodexGoalResult struct {
	Reason, Cause string
	Fatal         error
}

// CodexGoalEnvironment owns prospective environment selection. A nil names
// slice requests a complete snapshot, including the typed cold-server path.
type CodexGoalEnvironment interface {
	LaunchEnvironment(string, []string, map[string]string, []string) (map[string]string, error)
}

var _ CodexGoalEnvironment = (*tmux.Client)(nil)

const (
	CodexGoalExchangeTimeout = 10 * time.Second
	CodexGoalExitTimeout     = 6 * time.Second
	// Outer calls must reserve the forced group-exit and pipe-close allowances.
	CodexGoalTimeout = CodexGoalExchangeTimeout + CodexGoalExitTimeout + inputdelivery.ProbeCleanupTimeout + 200*time.Millisecond
)

func codexGoalEnvironment(client CodexGoalEnvironment, in CodexGoalInput) (map[string]string, error) {
	if client == nil || in.Socket == "" {
		return nil, errors.New("provider environment unavailable")
	}
	env, err := client.LaunchEnvironment(in.Socket, in.ClientEnv, in.ExtraEnv, nil)
	if err != nil || env == nil {
		return nil, errors.New("provider environment unavailable")
	}
	env = maps.Clone(env)
	for key := range env {
		if strings.HasPrefix(key, "AGENT_DIRECTOR_") || key == "TMUX" || key == "TMUX_PANE" || hostenv.IsCredential(key) {
			delete(env, key)
		}
	}
	if value, explicit := in.ExtraEnv["BASH_ENV"]; explicit {
		env["BASH_ENV"] = value
	} else {
		env["BASH_ENV"] = ""
	}
	return env, nil
}

// CheckCodexResumeGoal is the single documented thread/goal/get adapter.
// It never loads/resumes a thread, starts a turn or opens a Codex database.
// The Experimental app-server launcher belongs to b.xdb's selected option A;
// its removal excludes resume readiness rather than guessing a safe goal.
func CheckCodexResumeGoal(client CodexGoalEnvironment, in CodexGoalInput) CodexGoalResult {
	thread, err := uuid.Parse(in.SessionID)
	if err != nil || thread.String() != in.SessionID {
		return codexGoalExcluded("thread_invalid")
	}
	if in.Environment == nil {
		in.Environment, err = codexGoalEnvironment(client, in)
		if err != nil {
			return codexGoalExcluded("environment_unavailable")
		}
	}
	// A relative provider home has no established equivalent between the
	// app-server helper and resumed TUI. Never guess it from either cwd.
	if home := in.Environment["CODEX_HOME"]; home != "" && !filepath.IsAbs(home) {
		return codexGoalExcluded("home_unknown")
	}
	if in.Program == "" {
		in.Program, err = inputdelivery.ResolveProgram("codex", in.Environment)
		if err != nil {
			return codexGoalExcluded("program_unavailable")
		}
	}
	args, cwd, ok := codexGoalArguments(in.Args, in.CWD)
	if !ok {
		return codexGoalExcluded("context_unsupported")
	}
	return runCodexGoal(in.Program, args, cwd, in.Environment, in.SessionID)
}

func codexGoalExcluded(cause string) CodexGoalResult {
	return CodexGoalResult{Reason: "resume_goal", Cause: cause}
}

// Project provider configuration only; do not accidentally start a TUI mode
// or supply saved initial input. Unestablished profile/remote equivalence fails
// safe. Configuration loading and storage resolution remain provider-owned.
func codexGoalArguments(args []string, cwd string) ([]string, string, bool) {
	if !filepath.IsAbs(cwd) {
		return nil, "", false
	}
	out := []string{"--strict-config"}
	for _, option := range ReadCodexArgs(args).Options {
		if option.After || !option.Known {
			return nil, "", false
		}
		switch option.Canonical {
		case codexOptConfig, codexOptEnable, codexOptDisable:
			if len(option.Values) != 1 {
				return nil, "", false
			}
			// Codex expands toggles after -c overrides, with all disables last.
			// Only this helper forces Goals on; the pane keeps its own settings.
			if option.Canonical != codexOptConfig && option.Values[0] == codexFeatureGoals {
				continue
			}
			out = append(out, option.Canonical, option.Values[0])
		case "--cd":
			// app-server does not share the TUI's --cd startup ordering. Until
			// equivalent config-layer loading is established, do not query another
			// working directory and mistake a default goal store for the intended one.
			return nil, "", false
		case "--profile", "--remote", "--remote-auth-token-env", "--worktree", "--oss", "--local-provider":
			return nil, "", false
		case "--model", "--sandbox", "--ask-for-approval", "--add-dir", "--image",
			"--no-alt-screen", "--no-daemon", "--dangerously-bypass-hook-trust",
			"--dangerously-bypass-approvals-and-sandbox", "--yolo", "--search",
			"--approve-for-me", "--not-so-yolo", "--strict-config":
			// These options cannot choose another persisted goal location.
		default:
			return nil, "", false
		}
	}
	return append(out, codexOptEnable, codexFeatureGoals, "app-server"), cwd, true
}
