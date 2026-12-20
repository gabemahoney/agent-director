package apitest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
)

// ExcludeReadinessRow changes an existing, initially pending Codex fixture only
// after its nonempty reason was witnessed. State changes reuse the gated seed
// writer; impossible-in-place agent/token variants keep the permanent core
// aligned as SeedSpawn does, so unrelated core guards cannot hide the omission.
func ExcludeReadinessRow(dbPath, id, exclusion string, nowMillis int64) error {
	switch exclusion {
	case "waiting", "working", "ask_user", "check_permission", "ended", "missing", "settling":
		s, err := store.Open(dbPath)
		if err != nil {
			return err
		}
		defer s.Close()
		state := exclusion
		if exclusion == "settling" {
			state = store.StateWaiting
		}
		if err := storefix.WithSeedPane(dbPath, id, func(gate store.HookGate) error {
			return storefix.SeedAgentWrites(s, gate, id, "", state)
		}); err != nil {
			return err
		}
		if exclusion == "settling" {
			return SetSettle(dbPath, id, store.StatePending, nowMillis)
		}
		return SetSettle(dbPath, id, state, 0)
	case "claude", "cursor", "droid", "no-token":
		raw, err := openRawStore(dbPath)
		if err != nil {
			return err
		}
		defer raw.Close()
		tx, err := raw.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if exclusion == "no-token" {
			_, err = tx.Exec(`UPDATE spawns SET pid=pane_pid,proc_starttime=pane_starttime,launch_token=NULL,tmux_socket=NULL,tmux_server_pid=NULL,tmux_server_started=NULL,tmux_server_starttime=NULL,pane_id=NULL,pane_pid=NULL,pane_starttime=NULL WHERE instance_id=?`, id)
			if err == nil {
				_, err = tx.Exec(`UPDATE busy_send_launches SET launch_token=NULL WHERE instance_id=? AND phase='current'`, id)
			}
		} else {
			_, err = tx.Exec(`UPDATE spawns SET agent=? WHERE instance_id=?`, exclusion, id)
			if err == nil {
				_, err = tx.Exec(`UPDATE busy_conversations SET provider=? WHERE conversation_id=(SELECT busy_conversation_id FROM spawns WHERE instance_id=?)`, exclusion, id)
			}
			if err == nil {
				_, err = tx.Exec(`UPDATE busy_send_launches SET provider=? WHERE instance_id=? AND phase='current'`, exclusion, id)
			}
			if err == nil {
				err = seedAgentCoverage(tx, id, &spawnOpts{})
			}
		}
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	return nil
}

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
	for i, mode := range []string{"mismatch", "failed", "unavailable", "resume-goal", "watched", "resume-watched", "prompt", "absent", "legacy-resume", "waiting"} {
		state, reason := "pending", ""
		if mode == "waiting" {
			state = "waiting"
		}
		// b.xdb: version mismatch/failure no longer makes a Start unavailable.
		if mode == "resume-goal" {
			reason = "resume_goal"
		} else if mode == "unavailable" {
			reason = "executable_unavailable"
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
// mode is mismatch, failed, unavailable, watched, prompt, resume-goal or resume-watched;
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
	case "unavailable":
		// b.xdb: a bare name absent from the selected PATH cannot resolve.
		cfg.Launch.CodexPath = "synthetic-missing-codex-b-xdb"
		p.ExtraEnv["PATH"] = row.CWD
	case "mismatch":
		p.ExtraEnv["AD_CODEX_VERSION"] = "codex-cli 0.179.0"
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
