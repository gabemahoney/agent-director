package main_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/clisetup"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/faketmuxfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.oxn: Notes owns global-looking values in both string-flag spellings.
func TestSpawnCLINotesGlobalValues(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, name := range clisetup.GlobalFlagNames() {
		for _, equals := range []bool{false, true} {
			for _, inline := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/equals=%t/inline=%t", name, equals, inline), func(t *testing.T) {
					inherited, home, dir, decoy, cwd := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
					path := filepath.Join(dir, "intended.db")
					apitest.SeedStore(t, path)
					if err := os.MkdirAll(directorDir(home), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(directorDir(home), "config.toml"), []byte("[defaults]\ninject_help_hook = true\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					trustPath := filepath.Join(home, ".claude.json")
					if err := os.WriteFile(trustPath, []byte(`{"projects":{}}`), 0o600); err != nil {
						t.Fatal(err)
					}
					tmuxCmd := filepath.Join(t.TempDir(), "selected-tmux")
					if err := os.Symlink(faketmuxfix.Binary(t), tmuxCmd); err != nil {
						t.Fatal(err)
					}
					notes := name
					if equals {
						value := filepath.Join(decoy, "unused")
						if name == "--create-if-missing" {
							value = "true"
						}
						notes += "=" + value
					}
					globals := []string{"--home", home, "--store-path", path, "--tmux-command", tmuxCmd, "--create-if-missing=false"}
					args := append([]string{"--home", home}, withAgent("claude", "spawn", "--cwd", cwd)...)
					if inline {
						args = append(args, "--notes="+notes)
					} else {
						args = append(args, "--notes", notes)
					}
					args = append(args, globals[2:]...)
					out, stderr, code := runSpawnCLI(t, inherited, fakeDir, args...)
					var result spawnResult
					if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil || result.InstanceID == "" {
						t.Fatalf("routed spawn: exit=%d stdout=%q stderr=%q", code, out, stderr)
					}
					checkCLISpawnNotes(t, inherited, fakeDir, result.InstanceID, notes, globals...)
					calls := faketmuxfix.ReadLog(t, filepath.Join(inherited, "fake-tmux.log"))
					if len(calls) == 0 {
						t.Fatal("selected tmux was never called")
					}
					for _, call := range calls {
						if call[0] != tmuxCmd {
							t.Errorf("tmux executable = %q", call[0])
						}
					}
					var trust struct {
						Projects map[string]struct {
							Accepted bool `json:"hasTrustDialogAccepted"`
						} `json:"projects"`
					}
					raw, err := os.ReadFile(trustPath)
					if err != nil || json.Unmarshal(raw, &trust) != nil || !trust.Projects[cwd].Accepted {
						t.Fatalf("wrong trust home: %s, %v", raw, err)
					}
					// Claude's settings are inline. Its optional help hook makes
					// the effective home observable in the actual launch command.
					argv := assertInvocationKinds(t, inherited, "new-session")[0]
					index := slices.Index(argv, "--settings")
					if index < 0 || index+1 >= len(argv) {
						t.Fatalf("missing launch settings: %q", argv)
					}
					var settings struct {
						Hooks map[string][]struct {
							Hooks []struct{ Command string }
						}
					}
					if err := json.Unmarshal([]byte(argv[index+1]), &settings); err != nil {
						t.Fatal(err)
					}
					var commands []string
					for _, entry := range settings.Hooks["SessionStart"] {
						for _, hook := range entry.Hooks {
							commands = append(commands, hook.Command)
						}
					}
					wantHelp := filepath.Join(directorDir(home), "bin", "agent-director") + " help"
					if !slices.Contains(commands, wantHelp) {
						t.Fatalf("launch help commands = %q; want %q", commands, wantHelp)
					}
					assertHomeTree(t, decoy)
					for _, absent := range []string{directorDir(inherited), stateDB(home)} {
						if _, err := os.Stat(absent); !errors.Is(err, fs.ErrNotExist) {
							t.Errorf("unexpected routing artifact %s: %v", absent, err)
						}
					}
				})
			}
		}
	}
	// The genuine false policy wins over a conflicting Notes value on a missing store.
	for _, inline := range []bool{false, true} {
		home, dir := t.TempDir(), t.TempDir()
		args := withAgent("claude", "spawn", "--cwd", t.TempDir(), "--store-path", filepath.Join(dir, "missing.db"), "--create-if-missing=false")
		if inline {
			args = append(args, "--notes=--create-if-missing=true")
		} else {
			args = append(args, "--notes", "--create-if-missing=true")
		}
		out, stderr, code := runSpawnCLI(t, home, fakeDir, args...)
		assertOnlyEnvelope(t, out, stderr, code, "ErrStoreOpen")
		assertInvocationKinds(t, home)
		assertHomeTree(t, dir)
	}
}

// b.oxn: Notes are opaque to global routing, even after value-taking options.
func TestSetNotesCLIGlobalValues(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, name := range clisetup.GlobalFlagNames() {
		for _, equals := range []bool{false, true} {
			for _, inline := range []bool{false, true} {
				for _, suffix := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/equals=%t/inline=%t/suffix=%t", name, equals, inline, suffix), func(t *testing.T) {
						inherited, home, decoy := t.TempDir(), t.TempDir(), t.TempDir()
						path := filepath.Join(home, "routed.db")
						id, err := apitest.SeedSpawn(path, "", "ended", "", "", "", true, apitest.WithNotes("previous"))
						if err != nil {
							t.Fatal(err)
						}
						notes := name
						if equals {
							value := filepath.Join(decoy, "unused")
							if name == "--create-if-missing" {
								value = "true"
							}
							notes += "=" + value
						}
						// The tilde store makes --home observable even with an
						// explicit store override; inherited HOME has no such DB.
						globals := []string{"--home", home, "--store-path", "~/routed.db", "--create-if-missing=false", "--tmux-command", filepath.Join(decoy, "no-tmux")}
						args := []string{"set-notes", "--instance-id", id}
						if inline {
							args = append(args, "--notes="+notes)
						} else {
							args = append(args, "--notes", notes)
						}
						if suffix {
							args = append(args, globals...)
						} else {
							args = append(slices.Clone(globals), args...)
						}
						out, stderr, code := runSpawnCLI(t, inherited, fakeDir, args...)
						if want := fmt.Sprintf("{\"instance_id\":%q}\n", id); code != 0 || out != want || stderr != "" {
							t.Fatalf("routed set-notes: exit=%d stdout=%q stderr=%q; want %q", code, out, stderr, want)
						}
						checkCLISpawnNotes(t, inherited, fakeDir, id, notes, globals...)
						assertHomeTree(t, decoy)
						for _, absent := range []string{directorDir(inherited), filepath.Join(inherited, "routed.db"), stateDB(home)} {
							if _, err := os.Stat(absent); !errors.Is(err, fs.ErrNotExist) {
								t.Errorf("unexpected routing artifact %s: %v", absent, err)
							}
						}
						assertInvocationKinds(t, inherited)
					})
				}
			}
		}
	}
	// A false suffix policy must refuse an absent store, despite Notes
	// spelling a conflicting true policy, without creating even its parent.
	for _, inline := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing store/inline=%t", inline), func(t *testing.T) {
			home, dir := t.TempDir(), t.TempDir()
			args := []string{"set-notes", "--instance-id", "unknown"}
			if inline {
				args = append(args, "--notes=--create-if-missing=true")
			} else {
				args = append(args, "--notes", "--create-if-missing=true")
			}
			args = append(args, "--store-path", filepath.Join(dir, "absent", "state.db"), "--create-if-missing=false")
			out, stderr, code := runSpawnCLI(t, home, fakeDir, args...)
			assertOnlyEnvelope(t, out, stderr, code, "ErrStoreOpen")
			assertHomeTree(t, dir)
			assertInvocationKinds(t, home)
		})
	}
}

// TestGlobalFlagsOpenTheirStore: --store-path and --home (b.32k), in either
// form, reach the store a store-opening verb opens, and "~" values expand
// against HOME, never a literal "~" under the cwd (b.38a); nothing lands in
// the cwd or, for --home, under the inherited HOME.
func TestGlobalFlagsOpenTheirStore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags func(dir string) []string
		store func(home, dir string) string // where the store must be
	}{
		{"--store-path", func(dir string) []string { return []string{"--store-path", filepath.Join(dir, "s.db")} },
			func(_, dir string) string { return filepath.Join(dir, "s.db") }},
		{"--store-path=", func(dir string) []string { return []string{"--store-path=" + filepath.Join(dir, "s.db")} },
			func(_, dir string) string { return filepath.Join(dir, "s.db") }},
		{"--home", func(dir string) []string { return []string{"--home", dir} },
			func(_, dir string) string { return stateDB(dir) }},
		{"--home ~", func(string) []string { return []string{"--home", "~"} },
			func(home, _ string) string { return stateDB(home) }},
		{"--home ~/sub", func(string) []string { return []string{"--home", "~/sub"} },
			func(home, _ string) string { return stateDB(filepath.Join(home, "sub")) }},
		{"--store-path ~/s.db", func(string) []string { return []string{"--store-path", "~/s.db"} },
			func(home, _ string) string { return filepath.Join(home, "s.db") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, dir, cwd := t.TempDir(), t.TempDir(), t.TempDir()
			if _, stderr, code := runInDir(t, cwd, home, append(tc.flags(dir), "list")...); code != 0 {
				t.Fatalf("list: exit=%d want 0; stderr=%q", code, stderr)
			}
			if _, err := os.Stat(tc.store(home, dir)); err != nil {
				t.Errorf("no store at %s: %v", tc.store(home, dir), err)
			}
			assertHomeTree(t, cwd)
			if tc.name == "--home" {
				assertHomeTree(t, home)
			}
		})
	}
	// b.3in: bare tilde opens HOME itself; user lookup syntax is never a cwd path.
	for _, tc := range []struct{ name, path, wantErr string }{
		{"bare", "~", "ErrStoreOpen"},
		{"user path", "~user/x.db", "ErrInvalidFlags"},
		{"user", "~user", "ErrInvalidFlags"},
	} {
		for _, after := range []bool{false, true} {
			for _, inline := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/after=%t/inline=%t", tc.name, after, inline), func(t *testing.T) {
					home, effective, cwd := t.TempDir(), t.TempDir(), t.TempDir()
					flags := []string{"--home", effective, "--store-path", tc.path}
					if inline {
						flags = []string{"--home=" + effective, "--store-path=" + tc.path}
					}
					args := append(slices.Clone(flags), "list")
					if after {
						args = append([]string{"list"}, flags...)
					}
					stdout, stderr, code := runInDir(t, cwd, home, args...)
					env := assertOnlyEnvelope(t, stdout, stderr, code, tc.wantErr)
					if tc.path == "~" && env.ErrDescription != "api: open store: store: store path names a directory; expected a database file" {
						t.Errorf("directory error = %q", env.ErrDescription)
					}
					assertHomeTree(t, cwd)
					assertHomeTree(t, home)
				})
			}
		}
	}

}

// TestGlobalFlagStorePathReachesServeMCPTools: with --store-path, serve's MCP
// list reads that store and its expire deletes that store's row; serve creates
// no store under HOME (b.wb7). b.t1b: a global after --stdio must also work.
func TestGlobalFlagStorePathReachesServeMCPTools(t *testing.T) {
	for _, position := range []string{"prefix", "after stdio"} {
		t.Run(position, func(t *testing.T) {
			storeHome, _ := seedExpireRows(t, []string{expireGoneID})
			home := t.TempDir()
			args := []string{"--store-path", stateDB(storeHome), "serve", "--stdio"}
			if position == "after stdio" {
				args = []string{"serve", "--stdio", "--store-path", stateDB(storeHome)}
			}
			srv := startServeArgs(t, binaryPath, home, args,
				fakeTmuxEnv(t, storeHome, buildFakeTmux(t))...)
			t.Cleanup(srv.kill)
			srv.initialize(t)

			srv.listIncludes(t, expireGoneID)
			text := srv.callToolOK(t, "expire", `{"older_than":"1h"}`)
			srv.stop(t)

			var res struct {
				IDs []string `json:"ids"`
			}
			if err := json.Unmarshal([]byte(text), &res); err != nil || !slices.Equal(res.IDs, []string{expireGoneID}) {
				t.Errorf("expire tool text = %q; want ids [%s]", text, expireGoneID)
			}
			if _, err := apitest.ReadSpawnColumns(stateDB(storeHome), expireGoneID); !errors.Is(err, store.ErrSpawnNotFound) {
				t.Errorf("--store-path store's row after MCP expire: err = %v; want ErrSpawnNotFound", err)
			}
			if _, err := os.Stat(stateDB(home)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("serve created a store under HOME (stat: %v); want only the --store-path store", err)
			}
		})
	}
}

// TestGlobalFlagTmuxCommandReachesServeMCPTools: with --tmux-command, serve's
// MCP read-pane runs that tmux for every tmux call, not the tmux on PATH (b.wb7).
func TestGlobalFlagTmuxCommandReachesServeMCPTools(t *testing.T) {
	ansi := tmuxfix.Find(tmuxfix.Captures(), "capture/ansi").Stdout
	home, id, socket := seedRowOnSocket(t, store.StateWaiting)
	faketmuxfix.Tables{}.Write(t, socket, fakeTable(ownSession(t, home, id, ansi)))
	tmuxCmd := filepath.Join(t.TempDir(), "other-tmux")
	if err := os.Symlink(faketmuxfix.Binary(t), tmuxCmd); err != nil {
		t.Fatalf("symlink the fake tmux: %v", err)
	}
	srv := startServeFlags(t, binaryPath, home, []string{"--tmux-command", tmuxCmd},
		fakeTmuxEnv(t, home, buildFakeTmux(t))...)
	t.Cleanup(srv.kill)
	srv.initialize(t)

	text := srv.callToolOK(t, "read-pane", fmt.Sprintf(`{"instance_id":%q}`, id))
	srv.stop(t)

	var res map[string]string
	if err := json.Unmarshal([]byte(text), &res); err != nil || res["pane"] != tmux.StripANSI(ansi) {
		t.Errorf("read-pane tool text = %q; want {\"pane\":%q}", text, tmux.StripANSI(ansi))
	}
	recs := faketmuxfix.ReadLog(t, filepath.Join(home, "fake-tmux.log"))
	if len(recs) == 0 {
		t.Fatal("no tmux call logged")
	}
	for i, argv := range recs {
		if argv[0] != tmuxCmd {
			t.Errorf("tmux call %d ran %q; want --tmux-command's %q", i, argv[0], tmuxCmd)
		}
	}
}

// TestGlobalFlag_BadValue_Refused: `--flag ""` exits 1 with the `--flag=`
// form's envelope and creates nothing under HOME (no store, config or trail),
// on every dispatch path (b.pu2); so do a flag with no value at all and a
// --create-if-missing value other than true or false (b.78b). The parse itself
// is internal/clisetup's TestParseGlobalFlagsMissingValue and
// TestParseGlobalFlagsCreateIfMissingInvalid.
func TestGlobalFlag_BadValue_Refused(t *testing.T) {
	relayAttempt := []string{"trail-emit", "relay-attempt", "--token", "5b3c8f0e-2d4a-4c6b-9e1f-7a8b9c0d1e2f",
		"--endpoint", "http://127.0.0.1:9/r", "--outcome", "200", "--instance-id", "pu2-x"}
	notBool := `--create-if-missing must be true or false, got "no"`
	for _, tc := range []struct {
		name, want string
		argv       []string
	}{
		// The hook payload runInDir pipes would make a no-verb run write a trail record.
		{"no verb", "--store-path requires a value", []string{"--store-path", ""}},
		{"help", "--home requires a value", []string{"--home", "", "help"}},
		{"version", "--tmux-command requires a value", []string{"--tmux-command", "", "version"}},
		{"list", "--home requires a value", []string{"--home", "", "list"}},
		{"trail-emit", "--store-path requires a value", append([]string{"--store-path", ""}, relayAttempt...)},
		{"no value at the tail", "--store-path requires a value", []string{"list", "--store-path"}},
		{"list, --create-if-missing not a bool (b.78b)", notBool, []string{"--create-if-missing", "no", "list"}},
		{"version, --create-if-missing not a bool (b.78b)", notBool, []string{"version", "--create-if-missing=no"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			stdout, stderr, code := runInDir(t, home, home, tc.argv...)
			env := assertOnlyEnvelope(t, stdout, stderr, code, "ErrInvalidFlags")
			if env.ErrDescription != tc.want {
				t.Errorf("err_description = %q; want %q", env.ErrDescription, tc.want)
			}
			assertHomeTree(t, home)
		})
	}
}

// TestGlobalFlagCreateIfMissingFalse_MissingStoreRefused: with
// --create-if-missing false, a store-opening verb and serve refuse a missing
// store with ErrStoreOpen and create none of it, its parent dir included (b.78b).
func TestGlobalFlagCreateIfMissingFalse_MissingStoreRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv func(dir string) []string
	}{
		{"list, default store", func(string) []string { return []string{"--create-if-missing", "false", "list"} }},
		{"list, --store-path in a missing dir", func(dir string) []string {
			return []string{"--store-path", filepath.Join(dir, "sub", "s.db"), "list", "--create-if-missing=false"}
		}},
		{"serve", func(string) []string { return []string{"--create-if-missing", "false", "serve", "--stdio"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, dir := t.TempDir(), t.TempDir()
			stdout, stderr, code := runInDir(t, home, home, tc.argv(dir)...)
			env := assertOnlyEnvelope(t, stdout, stderr, code, "ErrStoreOpen")
			if !strings.Contains(env.ErrDescription, "database not initialized") {
				t.Errorf("err_description = %q; want the store's not-initialized cause", env.ErrDescription)
			}
			assertHomeTree(t, home)
			assertHomeTree(t, dir)
		})
	}
}

// TestGlobalFlagCreateIfMissing_StoreOpened: --create-if-missing true creates
// a missing store, as omitting the flag does, and false opens an existing one (b.78b).
func TestGlobalFlagCreateIfMissing_StoreOpened(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		existing    bool
	}{
		{"true, missing store", "true", false},
		{"false, existing store", "false", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.existing {
				bootstrapDB(t, home)
			}
			if _, stderr, code := runCLIWithHome(t, home, "--create-if-missing", tc.value, "list"); code != 0 {
				t.Fatalf("list: exit=%d want 0; stderr=%q", code, stderr)
			}
			if _, err := os.Stat(stateDB(home)); err != nil {
				t.Errorf("no store at %s: %v", stateDB(home), err)
			}
		})
	}
}

// TestGlobalFlag_HomeTildeWithoutHOME_Refused: with HOME empty or unset,
// `--home ~` and `--home ~/x` are ErrInvalidFlags with exit 1 and open
// nothing, under the passwd home or the cwd (b.38a). With no HOME and no
// --home, every store-opening call is ErrStoreOpen, `--store-path ~/…`
// included, because the config path cannot be expanded; the store's own
// refusal of a "~/" path is internal/store's TestRefusedStorePathCreatesNothing (b.4uz).
func TestGlobalFlag_HomeTildeWithoutHOME_Refused(t *testing.T) {
	const noHome = `: no home directory: HOME is unset or empty`
	for _, tc := range []struct {
		name, wantErr, wantDesc string
		argv                    []string
	}{
		{"--home ~ list", "ErrInvalidFlags", `--home "~"` + noHome, []string{"--home", "~", "list"}},
		{"--home=~/x list", "ErrInvalidFlags", `--home "~/x"` + noHome, []string{"--home=~/x", "list"}},
		{"--home ~ version", "ErrInvalidFlags", `--home "~"` + noHome, []string{"--home", "~", "version"}},
		{"--store-path ~/s.db list", "ErrStoreOpen", "config path: no home directory: HOME is unset or empty",
			[]string{"--store-path", "~/s.db", "list"}},
	} {
		for _, unset := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/HOME unset=%t", tc.name, unset), func(t *testing.T) {
				passwdDir := passwdAgentDir(t)
				cwd := t.TempDir()
				environ := []string{"PATH=" + os.Getenv("PATH")}
				if !unset {
					environ = append(environ, "HOME=")
				}
				stdout, stderr, code := mustRun(t, cliOpts{dir: cwd, env: environ, deadline: surfaceDeadline}, tc.argv...)
				env := assertOnlyEnvelope(t, stdout, stderr, code, tc.wantErr)
				if env.ErrDescription != tc.wantDesc {
					t.Errorf("err_description = %q; want %q", env.ErrDescription, tc.wantDesc)
				}
				if _, err := os.Lstat(passwdDir); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%q created %s under the passwd home (Lstat: %v)", tc.argv, passwdDir, err)
				}
				assertHomeTree(t, cwd)
			})
		}
	}
}

// b.3in: serve must reject the same store paths before starting its MCP loop.
func TestServeStorePathTilde(t *testing.T) {
	for _, tc := range []struct{ path, wantErr string }{{"~", "ErrStoreOpen"}, {"~user/x.db", "ErrInvalidFlags"}} {
		t.Run(tc.path, func(t *testing.T) {
			home, cwd := t.TempDir(), t.TempDir()
			stdout, stderr, code := runInDir(t, cwd, home, "serve", "--stdio", "--store-path", tc.path)
			env := assertOnlyEnvelope(t, stdout, stderr, code, tc.wantErr)
			if tc.path == "~" && env.ErrDescription != "api: open store: store: store path names a directory; expected a database file" {
				t.Errorf("directory error = %q", env.ErrDescription)
			}
			assertHomeTree(t, cwd)
		})
	}
}

// b.3in Round 2: early expansion must retain API cleaning for strict opens.
func TestStorePathTildeCleanStrict(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	apitest.SeedStore(t, filepath.Join(home, "state.db"))
	stdout, stderr, code := runInDir(t, cwd, home, "--store-path", "~/absent/../state.db", "--create-if-missing", "false", "list")
	if code != 0 || stderr != "" || stdout != "{\"spawns\":[]}\n" {
		t.Fatalf("strict list: exit=%d stdout=%q stderr=%q; want existing store", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(home, "absent")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("absent component stat=%v; want missing", err)
	}
	assertHomeTree(t, cwd)
}
