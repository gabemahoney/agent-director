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

// SeedReadinessSurface prepares both unsuccessful qualification paths and
// representative omissions, keeping the caller's process alive across reads.
// Reuse it on all caller surfaces; it encodes no Readiness Record itself.
func SeedReadinessSurface(dbPath string, writerPID int) ([]ReadinessSurfaceCase, error) {
	live, err := ReadSurfaceProcessOptions(writerPID)
	if err != nil {
		return nil, err
	}
	var cases []ReadinessSurfaceCase
	for i, mode := range []string{"mismatch", "failed", "watched", "prompt", "absent", "waiting"} {
		state, reason := "pending", ""
		if mode == "waiting" {
			state = "waiting"
		}
		if mode == "mismatch" || mode == "failed" {
			reason = "version_unqualified"
		}
		id := "readiness-" + mode
		opts := append(append([]SpawnOption{}, live...), WithAgent("codex"), WithNoPane())
		if _, err = SeedSpawn(dbPath, id, state, filepath.Dir(dbPath), "off", "", i == 0, opts...); err != nil {
			return nil, err
		}
		if mode != "absent" {
			preparation := mode
			if mode == "waiting" {
				preparation = "mismatch"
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
// mode is mismatch, failed, watched or prompt; the row itself is unchanged.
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
	case "watched":
	case "prompt":
		p.AgentArgs = []string{"startup prompt"}
	default:
		return "", fmt.Errorf("unknown readiness fixture %q", mode)
	}
	r := spawn.ResolveCodexReadiness(spawn.Resolved{SpawnParams: p, LaunchStoreID: storeID, LaunchToken: row.Identity.Token}, cfg)
	c, err := spawn.ComposeLaunch(r, cfg)
	if err != nil {
		return "", err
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
