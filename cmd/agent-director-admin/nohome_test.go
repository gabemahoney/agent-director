package main_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.n81 D3: setup errors retain the admin envelope's existing details key.
func TestN81AdminNoHomeSetup(t *testing.T) {
	for _, home := range []string{"<unset>", "", "rel"} {
		for _, verb := range []string{"delete", "kill-finished"} {
			t.Run(home+"/"+verb, func(t *testing.T) {
				cwd, bait := t.TempDir(), t.TempDir()
				before := homeSnapshot(t, cwd)
				environ := []string{"PATH=" + os.Getenv("PATH")}
				if home != "<unset>" {
					environ = append(environ, "HOME="+home)
				}
				stdout, stderr, code := runBinIn(t, adminPath, cwd, environ, verb, "--instance-id", "absent", "--store-path", filepath.Join(bait, "state.db"))
				n81AdminUnchanged(t, cwd, before)
				n81AdminUnchanged(t, bait, map[string]string{})
				assertOnlyEnvelope(t, stdout, stderr, code, "ErrStoreOpen")
				var env map[string]json.RawMessage
				if err := json.Unmarshal([]byte(stderr), &env); err != nil {
					t.Fatal(err)
				}
				var details map[string]string
				if err := json.Unmarshal(env["details"], &details); err != nil || !maps.Equal(details, map[string]string{"reason": "no_home"}) {
					t.Errorf("details=%s (%v); want reason=no_home", env["details"], err)
				}
				if _, ok := env["err_details"]; ok {
					t.Error("admin gained err_details; D3 requires details")
				}
			})
		}
	}
}

// b.n81 D2: both binaries validate explicit --home before every dispatch path.
func TestN81AdminRelativeHomeFlag(t *testing.T) {
	for _, value := range []string{"rel", ".", "~user", "~user/x"} {
		t.Run(value, func(t *testing.T) {
			for _, args := range [][]string{{"--home", value, "version"}, {"delete", "--instance-id", "absent", "--home=" + value}} {
				t.Run(args[0], func(t *testing.T) {
					home, cwd := t.TempDir(), t.TempDir()
					stdout, stderr, code := runBinIn(t, adminPath, cwd, plainEnv(home), args...)
					n81AdminUnchanged(t, cwd, map[string]string{})
					n81AdminUnchanged(t, home, map[string]string{})
					assertOnlyEnvelope(t, stdout, stderr, code, "ErrInvalidFlags")
				})
			}
		})
	}
}

// b.n81: version install roots bypass client setup, and must refuse a cwd root.
func TestN81AdminVersionRootRelativeHome(t *testing.T) {
	cwd := t.TempDir()
	before := homeSnapshot(t, cwd)
	stdout, stderr, code := runBinIn(t, adminPath, cwd, plainEnv("rel"), "list-versions")
	n81AdminUnchanged(t, cwd, before)
	assertOnlyEnvelope(t, stdout, stderr, code, "ErrVersionInstallRefused")
}

// b.n81: snapshot-store bypasses config but its ~/ source still needs HOME.
// The explicit absolute source remains HOME-independent (baseline green).
func TestN81AdminSnapshotHome(t *testing.T) {
	for _, absolute := range []bool{false, true} {
		t.Run(map[bool]string{false: "tilde refused", true: "absolute control"}[absolute], func(t *testing.T) {
			cwd, sourceDir, dest := t.TempDir(), t.TempDir(), t.TempDir()
			if err := os.Chmod(dest, 0o700); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(cwd, "rel", "source.db")
			if absolute {
				source = filepath.Join(sourceDir, "source.db")
			}
			apitest.SeedStore(t, source)
			before := homeSnapshot(t, cwd)
			sourceBefore := homeSnapshot(t, sourceDir)
			arg := "~/source.db"
			if absolute {
				arg = source
			}
			stdout, stderr, code := runBinIn(t, adminPath, cwd, plainEnv("rel"), "snapshot-store", "--directory", dest, "--store-path", arg)
			n81AdminUnchanged(t, cwd, before)
			n81AdminUnchanged(t, sourceDir, sourceBefore)
			if !absolute {
				assertOnlyEnvelope(t, stdout, stderr, code, "ErrStoreOpen")
				var env struct {
					Details map[string]string `json:"details"`
				}
				if err := json.Unmarshal([]byte(stderr), &env); err != nil || !maps.Equal(env.Details, map[string]string{"reason": "no_home"}) {
					t.Errorf("details=%v (%v); want no_home for tilde source", env.Details, err)
				}
				n81AdminUnchanged(t, dest, map[string]string{})
			} else {
				if code != 0 || stderr != "" {
					t.Fatalf("absolute snapshot: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
				}
				if _, err := os.Stat(filepath.Join(dest, "state.db")); err != nil {
					t.Errorf("snapshot output: %v", err)
				}
			}
		})
	}
}

// b.n81 controls: DB-free calls and --home /absolute repair remain usable.
func TestN81AdminHomeControls(t *testing.T) {
	for _, home := range []string{"<unset>", "", "rel"} {
		t.Run(home, func(t *testing.T) {
			cwd, repaired := t.TempDir(), t.TempDir()
			environ := []string{"PATH=" + os.Getenv("PATH")}
			if home != "<unset>" {
				environ = append(environ, "HOME="+home)
			}
			for _, args := range [][]string{{"help"}, {"version"}, {"list-versions", "--home=" + repaired}} {
				stdout, stderr, code := runBinIn(t, adminPath, cwd, environ, args...)
				if code != 0 || stderr != "" || stdout == "" {
					t.Errorf("%v: exit=%d stdout=%.80q stderr=%q", args, code, stdout, stderr)
				}
			}
			n81AdminUnchanged(t, cwd, map[string]string{})
		})
	}
}

// b.n81 baseline: journal's check-only validation already has its own reason
// and commit-state envelope, which must survive the common HOME resolver.
func TestN81AdminJournalHomeControl(t *testing.T) {
	for _, home := range []string{"<unset>", "", "rel"} {
		t.Run(home, func(t *testing.T) {
			cwd := t.TempDir()
			environ := []string{"PATH=" + os.Getenv("PATH")}
			if home != "<unset>" {
				environ = append(environ, "HOME="+home)
			}
			stdout, stderr, code := runBinIn(t, adminPath, cwd, environ, checkOnlyArgs(filepath.Join(cwd, "legacy"), filepath.Join(cwd, "backup"))...)
			if reason, _ := journalRefusal(t, stdout, stderr, code); reason != "invoking_home_unavailable" {
				t.Errorf("reason=%q", reason)
			}
			n81AdminUnchanged(t, cwd, map[string]string{})
		})
	}
}

// b.n81: real runs retain the journal-specific HOME refusal. Unusable HOME
// cannot justify probing a cwd-derived store lock to claim not_committed.
func TestN81AdminJournalHomeSetup(t *testing.T) {
	for _, home := range []string{"<unset>", "", "rel"} {
		t.Run(home, func(t *testing.T) {
			cwd := t.TempDir()
			environ := []string{"PATH=" + os.Getenv("PATH")}
			if home != "<unset>" {
				environ = append(environ, "HOME="+home)
			}
			args := dropArg(checkOnlyArgs(filepath.Join(cwd, "legacy"), filepath.Join(cwd, "backup")), "--check-only")
			stdout, stderr, code := runBinIn(t, adminPath, cwd, environ, args...)
			n81AdminUnchanged(t, cwd, map[string]string{})
			assertOnlyEnvelope(t, stdout, stderr, code, "ErrJournalMigrationRefused")
			assertCommitDetails(t, stderr, "invoking_home_unavailable", "unknown", "", true, "")
			var env map[string]json.RawMessage
			if err := json.Unmarshal([]byte(stderr), &env); err != nil {
				t.Fatal(err)
			}
			if _, ok := env["err_details"]; ok {
				t.Error("admin gained err_details")
			}
		})
	}
}

// Compare bytes without printing SQLite or log contents on a regression.
func n81AdminUnchanged(t *testing.T, root string, before map[string]string) {
	t.Helper()
	if !maps.Equal(homeSnapshot(t, root), before) {
		t.Errorf("b.n81: tree changed under %s", root)
	}
}
