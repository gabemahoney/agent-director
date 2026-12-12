//go:build linux

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/clibuild"
)

// b.ar9 / TR3: closed readers must not kill startup hooks with SIGPIPE or
// release ambiguous input for replay. FileChanged's cases keep their old inputs.
func TestHookCLIStartupRewakeBrokenPipe(t *testing.T) {
	for _, source := range []string{"startup", "resume"} {
		t.Run(source, func(t *testing.T) { testHookCLIWakeBrokenPipe(t, source) })
	}
}

// b.ar9 / TR3: neither early setup diagnostics nor logger/audit fallbacks may
// become Claude's prompt. The same real stderr pipe is used for empty and exit-2 output.
func TestHookCLIStartupRewakeFailureOutput(t *testing.T) {
	for _, source := range []string{"startup", "resume"} {
		for _, failure := range []string{"old-layout", "invalid-config", "store-open-logger-fallback", "audit-logger-fallback"} {
			t.Run(source+"/"+failure, func(t *testing.T) {
				if failure == "old-layout" {
					o := newOldLayout(t)
					h := gateHome{home: o.home, fakeDir: buildFakeTmux(t)}
					// hookCmd's own tmux directory is fixture setup, not a hook write.
					spawnTmuxTmpdir(t, h.home)
					o.tree = homeTree(t, o.home)
					f := startupRewakeCLI{h: h, id: "old-startup", session: "old-session"}
					f.run(t, f.payload(t, "SessionStart", source), true, 0, "", "")
					o.assertUntouched(t)
					return
				}
				f := newStartupRewakeCLI(t, source, "safe")
				payload := f.payload(t, "SessionStart", source)
				switch failure {
				case "invalid-config":
					if err := os.WriteFile(filepath.Join(directorDir(f.h.home), "config.toml"), []byte("[not valid toml"), 0600); err != nil {
						t.Fatal(err)
					}
				case "store-open-logger-fallback":
					// A directory cannot be opened as either the error log or a DB.
					blocked := t.TempDir()
					body := "[log]\nerror_log_path = " + strconv.Quote(blocked) + "\n[store]\ndb_path = " + strconv.Quote(blocked) + "\n"
					if err := os.WriteFile(filepath.Join(directorDir(f.h.home), "config.toml"), []byte(body), 0600); err != nil {
						t.Fatal(err)
					}
				case "audit-logger-fallback":
					f.admit(t, "only this prompt", "diagnostics")
					for _, name := range []string{"errors.log", "ad-trail.jsonl"} {
						path := filepath.Join(directorDir(f.h.home), name)
						if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
							t.Fatal(err)
						}
						if err := os.Mkdir(path, 0700); err != nil {
							t.Fatal(err)
						}
					}
					f.run(t, payload, true, 2, "", "[agent-director: message 1 of 1]\nonly this prompt")
					f.held(t, 0)
					f.oneHandover(t)
					return
				}
				f.run(t, payload, true, 0, "", "")
			})
		}
	}
}

// b.ar9 / TR3: inject at the existing early old-layout call, after runHook
// installs its output policy. Reuse hookCmd/run; product files remain unchanged.
func TestHookCLIStartupRewakePanic(t *testing.T) {
	bin := startupRewakePanicBinary(t)
	saved := binaryPath
	binaryPath = bin
	t.Cleanup(func() { binaryPath = saved })
	for _, source := range []string{"startup", "resume", "FileChanged-control"} {
		t.Run(source, func(t *testing.T) {
			f := startupRewakeCLI{h: newGateHome(t), id: "panic-startup", session: "panic-session"}
			if source == "FileChanged-control" {
				f.run(t, f.payload(t, "FileChanged", ""), false, 0, "", "")
				return
			}
			f.run(t, f.payload(t, "SessionStart", source), true, 0, "", "")
		})
	}
}

func startupRewakePanicBinary(t *testing.T) string {
	t.Helper()
	mainPath, err := filepath.Abs("main.go")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	const seam = "if err := hookOldLayout(args.agent); err != nil {"
	if strings.Count(string(source), seam) != 1 {
		t.Fatal("cannot inject panic at runHook's existing old-layout boundary")
	}
	// Go's build overlay changes only this throwaway executable, never the
	// shared checkout. There is no production env switch or alternate CLI runner.
	dir := t.TempDir()
	fault := filepath.Join(dir, "main.go")
	if err := os.WriteFile(fault, []byte(strings.Replace(string(source), seam,
		`if err := func() error { panic("b.ar9 injected startup failure") }(); err != nil {`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{mainPath: fault}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(path, overlay, 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "agent-director")
	if !t.Run("fault-build", func(t *testing.T) {
		// Keep the existing CLI build fixture, with a test-scoped Go overlay.
		t.Setenv("GOFLAGS", strings.TrimSpace(os.Getenv("GOFLAGS")+" "+strconv.Quote("-overlay="+path)))
		if err := clibuild.Build(bin); err != nil {
			t.Fatal(err)
		}
	}) {
		t.FailNow()
	}
	return bin
}
