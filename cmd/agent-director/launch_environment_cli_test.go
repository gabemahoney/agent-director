package main_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/gabemahoney/agent-director/internal/launchenv"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// b.xdb/2b: the actual built CLI dispatches the private marker before config,
// store, trail and version work, including when provider exec itself fails.
func TestPrivateLaunchEnvironmentCLI(t *testing.T) {
	t.Parallel()
	if _, found := manifest.Lookup(launchenv.Marker); found || slices.Contains(scanCLISources(t).dispatched, launchenv.Marker) {
		t.Fatal("private raw-argument protocol became a public CLI/manifest verb")
	}
	for _, mode := range []string{"exec", "equals executable", "equals first argument", "exec failure", "missing alias"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			home, config, store := filepath.Join(root, "blocked-home"), filepath.Join(root, "bad-config"), filepath.Join(root, "blocked-store")
			for _, path := range []string{home, config, store} {
				if err := os.WriteFile(path, []byte("invalid AD configuration/store\n"), 0600); err != nil {
					t.Fatal("prepare blocked startup fixture")
				}
			}
			const secret = "b-xdb-synthetic-secret-41"
			selected := map[string]string{"HOME": home, "OPENAI_API_KEY": secret, "GOMEMLIMIT": "b-xdb-synthetic-secret-42", "LC_ALL": "C.UTF-8", "PATH": "/selected/bin", "SHELL": "/selected/shell", "PWD": "/selected/cwd"}
			// A returned JSON observation proves actual provider exec; diagnostics
			// below never print that payload or any selected value.
			const script = "#!/usr/bin/python3\nimport json,os,sys\nprint(json.dumps({'environment':dict(os.environ),'argv':sys.argv}))\n"
			programDir := t.TempDir()
			if mode == "equals executable" {
				programDir = filepath.Join(programDir, "warm=false")
				if err := os.Mkdir(programDir, 0700); err != nil {
					t.Fatal("prepare equals executable directory")
				}
			}
			program := filepath.Join(programDir, "observe")
			// b.xdb: exclude fork until the executable writer has closed.
			syscall.ForkLock.RLock()
			writeErr := os.WriteFile(program, []byte(script), 0700)
			syscall.ForkLock.RUnlock()
			if writeErr != nil {
				t.Fatal("prepare provider observation program")
			}
			first := "resume"
			if mode == "equals first argument" {
				first = "FIRST=value"
			}
			provider := []string{program, first, "", "--home", home, "--config", config, "--store-path", store, "$literal; value"}
			if mode == "exec failure" {
				provider = []string{filepath.Join(root, "missing-provider")}
			}
			argv, wire, err := launchenv.Build(binaryPath, provider, selected)
			if err != nil {
				t.Fatalf("prepare private invocation failed (%T)", err)
			}
			if mode == "missing alias" {
				for name := range wire {
					if len(name) >= len(launchenv.AliasPrefix) && name[:len(launchenv.AliasPrefix)] == launchenv.AliasPrefix {
						delete(wire, name)
						break
					}
				}
			}
			environ := []string{"HOME=" + home, "LC_ALL=C.UTF-8", "LATE_UNLISTED=b-xdb-synthetic-secret-43"}
			for name, value := range wire {
				environ = append(environ, name+"="+value)
			}
			marker := slices.Index(argv, launchenv.Marker)
			if marker < 1 || argv[marker-1] != binaryPath {
				t.Fatal("private marker is not adjacent to its adapter")
			}
			// Exercise raw CLI dispatch; the platform startup prefix has its own
			// construction table and real-tmux/native-platform coverage.
			stdout, stderr, code, timedOut := execCLI(t, cliOpts{env: environ, deadline: surfaceDeadline}, argv[marker:]...)
			if mode == "exec" || mode == "equals executable" || mode == "equals first argument" {
				var got struct {
					Environment map[string]string
					Argv        []string
				}
				if timedOut || code != 0 || stderr != "" || json.Unmarshal([]byte(stdout), &got) != nil {
					t.Fatalf("private provider exec failed (exit=%d stdout bytes=%d stderr bytes=%d)", code, len(stdout), len(stderr))
				}
				if !maps.Equal(got.Environment, selected) || !slices.Equal(got.Argv, provider) {
					t.Fatal("provider argv/environment changed or inherited a bootstrap/global entry")
				}
			} else if timedOut || code != 126 || stdout != "" || stderr != "agent-director: private launch environment refused\n" {
				t.Fatalf("private failure fell through or disclosed diagnostics (exit=%d stdout bytes=%d stderr bytes=%d)", code, len(stdout), len(stderr))
			}
			assertHomeTree(t, root, "bad-config", "blocked-home", "blocked-store")
			for _, path := range []string{home, config, store} {
				if data, err := os.ReadFile(path); err != nil || string(data) != "invalid AD configuration/store\n" {
					t.Fatal("private dispatch touched config, home or store")
				}
			}
		})
	}
}
