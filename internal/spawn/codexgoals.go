package spawn

import (
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// CodexGoalInput describes the prospective resume before its move to pending.
// Args must be the replayed options, from CodexRelaunchArgs, not the saved
// startup prompt. ClientEnv is the creating process's environment; tmux applies
// its shared create filter. Callers must not log either environment map.
type CodexGoalInput struct {
	ExtraEnv       map[string]string
	Args           []string
	CWD            string
	SessionID      string
	TranscriptPath string
	Socket         string
	ClientEnv      []string
}

// CodexGoalResult has exactly two outcomes: Reason is empty for pass or
// "resume_goal" for exclusion. Cause is a fixed internal diagnostic, with no
// paths, environment/configuration contents, goal text or raw errors.
type CodexGoalResult struct {
	Reason string
	Cause  string
}

// CodexGoalEnvironment is the narrow launch-environment capability the check
// needs. Resume can test its existing tmux client's capability without widening
// the unrelated launch/read interfaces; an absent capability is uncertainty.
// Semantic tests use *tmux.Client with its existing Runner seam or real tmux.
type CodexGoalEnvironment interface {
	LaunchEnvironment(socket string, environ []string, extra map[string]string, names []string) (map[string]string, error)
}

var _ CodexGoalEnvironment = (*tmux.Client)(nil)

// CheckCodexResumeGoal is the single reusable goal-store check for readiness-
// qualified Codex 0.166.0 (rust-v0.166.0). Callers must establish that version
// separately, and reuse this check instead of implementing another resolver or
// store reader. The provider store is an undocumented version-pinned fallback.
// It reads launch environment/configuration and the saved thread's typed goal,
// returning resume_goal for paused/blocked/usage_limited or any uncertainty.
// It launches no agent, changes no row and opens no agent-director store. The
// ordinary read-only SQLite connection may coordinate through WAL/SHM; it closes
// before return. A pass describes that snapshot, not a reservation against a
// concurrent goal change or proof that no other startup view can appear.
func CheckCodexResumeGoal(client CodexGoalEnvironment, in CodexGoalInput) CodexGoalResult {
	return checkCodexResumeGoal(client, in, os.ReadFile)
}

// The file reader is a package-private test seam: /etc/codex cases can be
// mapped to test-owned files without writing system configuration.
func checkCodexResumeGoal(client CodexGoalEnvironment, in CodexGoalInput, readFile func(string) ([]byte, error)) CodexGoalResult {
	thread, err := uuid.Parse(in.SessionID)
	if err != nil || thread.String() != in.SessionID {
		return codexGoalExcluded("thread_invalid")
	}
	if client == nil || in.Socket == "" {
		return codexGoalExcluded("environment_unavailable")
	}
	env, err := client.LaunchEnvironment(in.Socket, in.ClientEnv, in.ExtraEnv,
		[]string{"HOME", "CODEX_HOME", "CODEX_SQLITE_HOME"})
	if err != nil {
		return codexGoalExcluded("environment_unavailable")
	}
	if strings.TrimSpace(env["CODEX_SQLITE_HOME"]) != "" {
		return codexGoalExcluded("sqlite_home_environment")
	}
	base, ok := codexGoalDirectory(in.CWD)
	if !ok {
		return codexGoalExcluded("folder_unknown")
	}
	folder := base
	for _, option := range ReadCodexArgs(in.Args).Options {
		if option.After {
			continue
		}
		switch option.Canonical {
		case "--profile":
			return codexGoalExcluded("profile_selected")
		case codexOptConfig:
			for _, value := range option.Values {
				if codexKeyOverlaps(codexKeyPath(value), []string{"sqlite_home"}) {
					return codexGoalExcluded("sqlite_home_argument")
				}
			}
		case "--cd":
			if len(option.Values) != 1 || option.Values[0] == "" {
				return codexGoalExcluded("folder_unknown")
			}
			folder = option.Values[0]
			if !filepath.IsAbs(folder) {
				folder = filepath.Join(base, folder)
			}
		}
	}
	folder, ok = codexGoalDirectory(folder)
	if !ok {
		return codexGoalExcluded("folder_unknown")
	}
	home := env["CODEX_HOME"]
	if home == "" {
		launchHome, err := layout.HomeDirFrom(env, false)
		if err != nil {
			return codexGoalExcluded("home_unknown")
		}
		home = filepath.Join(launchHome, ".codex")
	} else if !filepath.IsAbs(home) {
		// CODEX_HOME is canonicalized against the process's initial cwd, not
		// a config layer or the resolved --cd directory.
		home = filepath.Join(base, home)
	}
	home, ok = codexGoalDirectory(home)
	if !ok {
		return codexGoalExcluded("home_unknown")
	}
	if !codexGoalTranscriptUnder(home, in.TranscriptPath) {
		return codexGoalExcluded("transcript_outside_home")
	}
	files := []string{
		"/etc/codex/config.toml", "/etc/codex/managed_config.toml", "/etc/codex/requirements.toml",
		filepath.Join(home, "config.toml"),
	}
	for dir := folder; ; dir = filepath.Dir(dir) {
		files = append(files, filepath.Join(dir, ".codex", "config.toml"))
		if filepath.Dir(dir) == dir {
			break
		}
	}
	for _, file := range files {
		data, err := readFile(file)
		if err != nil {
			continue // SR-1.3 considers only listed files we can read
		}
		var config map[string]any
		metadata, err := toml.Decode(string(data), &config)
		if err != nil {
			return codexGoalExcluded("configuration_unparseable")
		}
		for _, key := range metadata.Keys() {
			for _, segment := range key {
				if segment == "sqlite_home" {
					return codexGoalExcluded("sqlite_home_configuration")
				}
			}
		}
	}
	return readCodexGoalStore(filepath.Join(home, "goals_1.sqlite"), in.SessionID)
}

func codexGoalExcluded(cause string) CodexGoalResult {
	return CodexGoalResult{Reason: "resume_goal", Cause: cause}
}

func codexGoalDirectory(path string) (string, bool) {
	if !filepath.IsAbs(path) || !utf8.ValidString(path) {
		return "", false
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(real)
	return real, err == nil && info.IsDir()
}

func codexGoalTranscriptUnder(home, transcript string) bool {
	if !filepath.IsAbs(transcript) || !utf8.ValidString(transcript) {
		return false
	}
	real, err := filepath.EvalSymlinks(transcript)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(home, "sessions"), real)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	info, err := os.Stat(real)
	return err == nil && info.Mode().IsRegular()
}
