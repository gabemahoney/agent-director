package main_test

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// n81Snapshot includes file bytes, so an appended errors.log fails as well as a new DB.
func n81Snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			out[rel+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(p)
		out[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func n81Unchanged(t *testing.T, root string, before map[string]string) {
	t.Helper()
	if after := n81Snapshot(t, root); !maps.Equal(after, before) {
		t.Errorf("b.n81: tree changed under %s", root)
	}
}

// b.n81: inherited unusable HOME is a store-setup refusal, including serve's
// startup stderr (never JSON-RPC). An absolute store cannot repair default config.
func TestN81CLIHomeRefusal(t *testing.T) {
	for _, home := range []string{"<unset>", "", "rel"} {
		for _, verb := range []string{"list", "serve"} {
			t.Run(home+"/"+verb, func(t *testing.T) {
				cwd, bait := t.TempDir(), t.TempDir()
				before := n81Snapshot(t, cwd)
				args := []string{verb, "--store-path", filepath.Join(bait, "state.db")}
				if verb == "serve" {
					args = append(args, "--stdio")
				}
				environ := []string{"PATH=" + os.Getenv("PATH")}
				if home != "<unset>" {
					environ = append(environ, "HOME="+home)
				}
				stdout, stderr, code := mustRun(t, cliOpts{dir: cwd, env: environ, deadline: surfaceDeadline}, args...)
				// Check effects before the envelope helper's fatal exit assertion.
				n81Unchanged(t, cwd, before)
				assertHomeTree(t, bait)
				assertOnlyEnvelope(t, stdout, stderr, code, "ErrStoreOpen")
				var env struct {
					Details map[string]string `json:"err_details"`
				}
				if err := json.Unmarshal([]byte(stderr), &env); err != nil || !maps.Equal(env.Details, map[string]string{"reason": "no_home"}) {
					t.Errorf("b.n81: err_details=%v decode=%v; want reason=no_home", env.Details, err)
				}
			})
		}
	}
}

// b.n81 D2: explicit invalid --home is rejected even by DB-free verbs;
// representative prefix, suffix and equals forms all validate it.
func TestN81CLIRelativeHomeFlag(t *testing.T) {
	for _, value := range []string{"rel", ".", "~user", "~user/x"} {
		t.Run(value, func(t *testing.T) {
			for _, args := range [][]string{{"--home", value, "version"}, {"list", "--home=" + value}} {
				t.Run(args[0], func(t *testing.T) {
					home, cwd := t.TempDir(), t.TempDir()
					stdout, stderr, code := runInDir(t, cwd, home, args...)
					assertHomeTree(t, cwd)
					assertHomeTree(t, home)
					assertOnlyEnvelope(t, stdout, stderr, code, "ErrInvalidFlags")
				})
			}
		})
	}
}

// b.n81 controls: help/version need no HOME, and an absolute --home repairs
// inherited unset, empty or relative HOME without writing to the cwd.
func TestN81CLIHomeControls(t *testing.T) {
	for _, home := range []string{"<unset>", "", "rel"} {
		t.Run(home, func(t *testing.T) {
			cwd, repaired := t.TempDir(), t.TempDir()
			environ := []string{"PATH=" + os.Getenv("PATH")}
			if home != "<unset>" {
				environ = append(environ, "HOME="+home)
			}
			for _, args := range [][]string{{"help"}, {"version"}, {"list", "--home=" + repaired}} {
				stdout, stderr, code := mustRun(t, cliOpts{dir: cwd, env: environ}, args...)
				if code != 0 || stderr != "" || strings.TrimSpace(stdout) == "" {
					t.Errorf("%v: exit=%d stderr=%q stdout=%.80q", args, code, stderr, stdout)
				}
			}
			if _, err := os.Stat(stateDB(repaired)); err != nil {
				t.Errorf("absolute --home store: %v", err)
			}
			assertHomeTree(t, cwd)
		})
	}
}
