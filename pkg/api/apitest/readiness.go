package apitest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
)

// ReadinessSurfaceCase is one row in the shared CLI/MCP/Go/TS field fixture.
type ReadinessSurfaceCase struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Reason string `json:"reason"`
}

// SeedReadinessSurface prepares released unavailability reasons and
// representative omissions, keeping the caller's process alive across reads.
// Reuse it on all caller surfaces; it encodes no Readiness Record itself.
func SeedReadinessSurface(dbPath string, writerPID int) ([]ReadinessSurfaceCase, error) {
	live, err := ReadSurfaceProcessOptions(writerPID)
	if err != nil {
		return nil, err
	}
	var cases []ReadinessSurfaceCase
	for i, mode := range []string{"mismatch", "failed", "resume-goal", "watched", "resume-watched", "prompt", "absent", "legacy-resume", "waiting"} {
		state, reason := "pending", ""
		if mode == "waiting" {
			state = "waiting"
		}
		if mode == "mismatch" || mode == "failed" {
			reason = "version_unqualified"
		} else if mode == "resume-goal" {
			reason = "resume_goal"
		}
		id := "readiness-" + mode
		opts := append(append([]SpawnOption{}, live...), WithAgent("codex"), WithNoPane())
		session := ""
		if mode == "resume-goal" || mode == "resume-watched" || mode == "legacy-resume" || mode == "waiting" {
			session = "resumed-session"
			opts = append(opts, WithSessionHistory(SessionHistorySeed{SessionID: "prior"}))
		}
		if _, err = SeedSpawn(dbPath, id, state, filepath.Dir(dbPath), "off", session, i == 0, opts...); err != nil {
			return nil, err
		}
		if mode != "absent" && mode != "legacy-resume" {
			preparation := mode
			if mode == "waiting" {
				preparation = "resume-goal"
			}
			if _, err = PrepareCodexReadiness(dbPath, id, preparation); err != nil {
				return nil, err
			}
		}
		cases = append(cases, ReadinessSurfaceCase{ID: id, State: state, Reason: reason})
	}
	return cases, nil
}

// PrepareCodexReadiness reuses the shared stand-in's real version probe and
// production launch preparation. All readiness surface tests must use this
// fixture rather than encoding a Readiness Record. HOME must be test-owned.
// mode is mismatch, failed, watched, prompt, resume-goal or resume-watched;
// resume modes replace only the goal result. The row itself is unchanged.
func PrepareCodexReadiness(dbPath, id, mode string) (string, error) {
	s, err := store.Open(dbPath)
	if err != nil {
		return "", err
	}
	row, err := s.GetSpawn(id)
	storeID := s.StoreID()
	s.Close()
	if err != nil {
		return "", err
	}
	_, file, _, _ := runtime.Caller(0)
	program := filepath.Join(filepath.Dir(file), "../../../test/driver/stand-in-codex/codex")
	cfg := config.Default()
	cfg.Launch.CodexPath = program
	p := spawn.SpawnParams{Agent: store.AgentCodex, InstanceID: id, CWD: row.CWD, RelayMode: "off", NoPreTrust: true,
		ExtraEnv: map[string]string{"AD_CODEX_VERSION": "codex-cli 0.166.0", "AD_CODEX_VERSION_EXIT": "0"}}
	switch mode {
	case "mismatch":
		p.ExtraEnv["AD_CODEX_VERSION"] = "codex-cli 0.166.1"
	case "failed":
		p.ExtraEnv["AD_CODEX_VERSION_EXIT"] = "1"
	case "watched", "resume-goal", "resume-watched":
	case "prompt":
		p.AgentArgs = []string{"startup prompt"}
	default:
		return "", fmt.Errorf("unknown readiness fixture %q", mode)
	}
	var c spawn.ComposedLaunch
	if mode == "resume-goal" || mode == "resume-watched" {
		row.ExtraEnv = p.ExtraEnv
		in := spawn.ResolveCodexResumeReadiness(spawn.RelaunchInput{
			Row: row, SessionID: row.SessionID, StoreID: storeID, Token: row.Identity.Token,
		}, cfg, nil, func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult {
			if mode == "resume-goal" {
				return spawn.CodexGoalResult{Reason: "resume_goal"}
			}
			return spawn.CodexGoalResult{}
		})
		relaunch, err := spawn.ComposeRelaunch(in, cfg)
		if err != nil {
			return "", err
		}
		c = spawn.ComposedLaunch{Files: relaunch.Files, Directories: relaunch.Directories}
	} else {
		r := spawn.ResolveCodexReadiness(spawn.Resolved{SpawnParams: p, LaunchStoreID: storeID, LaunchToken: row.Identity.Token}, cfg)
		c, err = spawn.ComposeLaunch(r, cfg)
		if err != nil {
			return "", err
		}
	}
	if err = spawn.PrepareLaunchFiles(c, storeID, row.Identity.Token, nil); err != nil {
		return "", err
	}
	return spawn.LaunchDirectory(storeID, row.Identity.Token)
}

// RemoveReadinessSurfaceFiles cleans only this fixture's unique launch paths.
func RemoveReadinessSurfaceFiles(dbPath string, cases []ReadinessSurfaceCase) error {
	s, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer s.Close()
	for _, c := range cases {
		row, err := s.GetSpawn(c.ID)
		if err != nil {
			return err
		}
		dir, err := spawn.LaunchDirectory(s.StoreID(), row.Identity.Token)
		if err != nil {
			return err
		}
		if err = os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}
