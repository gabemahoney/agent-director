package inputdelivery

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
)

// b.n81: fallback process HOME must be absolute; an explicit launch HOME,
// even empty, always wins over ambient HOME without mutating the caller map.
func TestEffectiveHomePrecedence(t *testing.T) {
	// Serial: this table changes process HOME and cwd.
	for _, tc := range []struct {
		name, process, explicit string
		present, valid          bool
	}{
		{name: "unset fallback", process: "unset"},
		{name: "empty fallback"},
		{name: "relative fallback", process: "rel"},
		{name: "absolute fallback", process: "absolute", valid: true},
		{name: "empty explicit blocks fallback", process: "absolute", present: true},
		{name: "relative explicit blocks fallback", process: "absolute", explicit: "rel", present: true},
		{name: "absolute explicit wins", process: "absolute", explicit: "absolute", present: true, valid: true},
		{name: "absolute explicit repairs unset", process: "unset", explicit: "absolute", present: true, valid: true},
		{name: "absolute explicit repairs relative", process: "rel", explicit: "absolute", present: true, valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := cwdfix.Temp(t)
			ambient, selected := t.TempDir(), t.TempDir()
			process := tc.process
			if process == "absolute" {
				process = ambient
			}
			t.Setenv("HOME", process)
			if process == "unset" {
				if err := os.Unsetenv("HOME"); err != nil {
					t.Fatal(err)
				}
			}
			env := map[string]string{"KEEP": "value"}
			want := ambient
			if tc.present {
				env["HOME"] = tc.explicit
				if tc.explicit == "absolute" {
					env["HOME"] = selected
				}
				want = env["HOME"]
			}
			beforeEnv, before := maps.Clone(env), nativeHomeTree(t, cwd)
			got, err := effectiveHome(env)
			if tc.valid {
				if err != nil || got != want {
					t.Errorf("effectiveHome = %q, %v; want %q", got, err, want)
				}
			} else if err == nil || got != "" {
				t.Errorf("effectiveHome = %q, %v; want empty path and refusal", got, err)
			}
			if !maps.Equal(env, beforeEnv) {
				t.Error("effectiveHome mutated explicit environment")
			}
			if after := nativeHomeTree(t, cwd); !reflect.DeepEqual(after, before) {
				t.Errorf("effectiveHome changed cwd: before=%v after=%v", before, after)
			}
		})
	}
}

// b.e37: readiness's successful, unsupported and failed observations are
// final. A wrapper changing its answer cannot trigger a second probe.
func TestPrepareWithVersionConsumesObservation(t *testing.T) {
	for _, tc := range []struct{ name, output, status string }{
		{"native", "codex-cli 0.159.2", "0"},
		{"readiness only", "codex-cli 0.166.0", "0"},
		{"other", "codex-cli 0.1.0", "0"},
		{"empty", "", "0"},
		{"failed", "codex-cli 0.159.2", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("HOME", root)
			program := filepath.Join(root, "agent")
			count := filepath.Join(root, "probes")
			env := map[string]string{"PROBE_COUNT": count, "RUST_LOG": "caller=warn", "KEEP": "value"}
			write := func(output, status string) {
				t.Helper()
				script := "#!/bin/sh\nprintf 'probe\\n' >> \"$PROBE_COUNT\"\nprintf '%s\\n' '" + output + "'\nexit " + status + "\n"
				if err := os.WriteFile(program, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			write(tc.output, tc.status)
			observed := ObserveProgramVersion(program, env)
			if observed.Program != program || tc.status != "0" && observed.Output != "" {
				t.Fatalf("observation=%+v", observed)
			}
			write("codex-cli 0.159.2", "0")
			id := Identity{StoreID: "0123456789abcdef", Token: "fedcba9876543210", Agent: "codex", CWD: root}
			persist := &evidencePersistence{}
			cmd, gotEnv, err := PrepareWithVersion(id, []string{program}, env, true, &observed, persist)
			if err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(count); err != nil || string(data) != "probe\n" {
				t.Fatalf("observation was probed again: %q, %v", data, err)
			}
			if env["RUST_LOG"] != "caller=warn" || gotEnv["KEEP"] != "value" {
				t.Fatalf("caller environment changed: %v, %v", env, gotEnv)
			}
			if tc.name != "native" {
				if len(cmd) != 1 || cmd[0] != program || !maps.Equal(gotEnv, env) || persist.launch != nil {
					t.Fatalf("unsupported observation gained native support: %q, %v, %+v", cmd, gotEnv, persist.launch)
				}
				if _, err := os.Stat(filepath.Join(root, ".config", "agent-director", "input")); !os.IsNotExist(err) {
					t.Fatalf("unsupported observation allocated native files: %v", err)
				}
				return
			}
			if persist.launch == nil || persist.launch.Capability.Version != "0.159.2" || !persist.launch.Capability.KeymapPinned || !persist.launch.Capability.Safe || gotEnv["RUST_LOG"] != "off,codex_tui=info" {
				t.Fatalf("carried native observation lost its contract: %+v, %v", persist.launch, gotEnv)
			}
			dir, err := launchDir(id.StoreID, id.Token)
			if err != nil {
				t.Fatal(err)
			}
			pinned := map[string]any{}
			logDir := ""
			for _, item := range codexfix.Split(t, cmd).Items {
				if o := item.Override; o != nil {
					switch o.Key {
					case "log_dir":
						logDir, _ = o.Value.(string)
					case "tui.keymap":
						pinned["keymap"] = o.Value
					case "tui.vim_mode_default":
						pinned["vim_mode_default"] = o.Value
					}
				}
			}
			if logDir != dir {
				t.Fatalf("native log directory=%q; want %q", logDir, dir)
			}
			assertPinnedCodexComposer(t, map[string]any{"tui": pinned})
		})
	}
}

func TestPreparePinsDiagnosticsToFreshLaunch(t *testing.T) {
	// Serial: launch provisioning resolves HOME and configuration directories.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	for _, agent := range []string{"codex", "claude"} {
		for _, mode := range []string{"supported", "unsupported version", "oversized version output", "custom bindings", "unsafe args"} {
			t.Run(agent+"/"+mode, func(t *testing.T) {
				root := t.TempDir()
				t.Setenv("HOME", root)
				version := "codex-cli 0.159.2"
				if agent == "claude" {
					version = "2.1.280 (Claude Code)"
				}
				if mode == "unsupported version" {
					version += "-future"
				}
				// Oversized: the pinned version padded with whitespace past the
				// probe's 4096-byte cap, which ProbeOutput must hold even though
				// the trimmed text matches (the cap never held before
				// t3.ba6.3q.u6.1m, as io.Copy used the embedded buffer's ReadFrom).
				padding := ""
				if mode == "oversized version output" {
					padding = "printf '%4096s\\n' ''\n"
				}
				program := filepath.Join(root, "agent")
				if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf '%s\\n' '"+version+"'\n"+padding), 0700); err != nil {
					t.Fatal(err)
				}
				configDir := filepath.Join(root, "config")
				if err := os.Mkdir(configDir, 0700); err != nil {
					t.Fatal(err)
				}
				if mode == "custom bindings" {
					writeEvidence(t, filepath.Join(configDir, "keybindings.json"), []byte("[]"))
				}
				a, err := NewAttempt(Identity{}, "token", nil)
				if err != nil {
					t.Fatal(err)
				}
				id := Identity{StoreID: "0123456789abcdef", Token: a.RequestID[:16], InstanceID: "launch", Agent: agent, Socket: "/own/socket", CWD: "/work/project"}
				env := map[string]string{"CLAUDE_CONFIG_DIR": configDir, "KEEP": "value"}
				if agent == "codex" {
					env["CODEX_HOME"] = configDir
					if mode == "custom bindings" {
						writeEvidence(t, filepath.Join(configDir, "config.toml"), []byte("[tui]\nvim_mode_default=true\n[tui.keymap.composer]\nsubmit=['x']\n[tui.keymap.editor]\ninsert_newline=['enter']\n"))
					}
				}
				originalEnvLen := len(env)
				persist := &evidencePersistence{}
				cmd, gotEnv, err := Prepare(id, []string{program}, env, mode != "unsafe args", persist)
				if err != nil {
					t.Fatal(err)
				}
				if len(env) != originalEnvLen || gotEnv["KEEP"] != "value" {
					t.Fatal("launch environment mutated")
				}
				dir, err := launchDir(id.StoreID, id.Token)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "unsupported version" || mode == "oversized version output" || mode == "unsafe args" {
					if !reflect.DeepEqual(cmd, []string{program}) || !reflect.DeepEqual(gotEnv, env) {
						t.Fatalf("compatibility launch changed command/environment: %q %+v", cmd, gotEnv)
					}
					if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".config", "agent-director", "input")); !os.IsNotExist(err) {
						t.Fatalf("compatibility launch allocated native state: %v", err)
					}
					return
				}
				if persist.launch == nil {
					t.Fatal("capability was not committed")
				}
				m := persist.launch.Capability
				if _, err := os.Stat(filepath.Join(dir, "launch.json")); !os.IsNotExist(err) {
					t.Fatalf("operational JSON created: %v", err)
				}
				if m.Token != id.Token || m.InstanceID != id.InstanceID || m.CWD != id.CWD || m.Socket != id.Socket || m.Created.IsZero() {
					t.Fatalf("missing launch ownership: %+v", m)
				}
				joined := strings.Join(cmd, " ")
				if mode == "supported" || mode == "custom bindings" {
					if agent == "codex" {
						if !strings.Contains(joined, "log_dir=") || !strings.Contains(joined, dir) || gotEnv["RUST_LOG"] != "off,codex_tui=info" {
							t.Fatalf("unbound diagnostics: %q %+v", cmd, gotEnv)
						}
						var pinned map[string]any
						var overrides []string
						for i := 1; i+1 < len(cmd); i++ {
							if cmd[i] == "-c" {
								overrides = append(overrides, cmd[i+1])
							}
						}
						if _, err := toml.Decode(strings.Join(overrides, "\n"), &pinned); err != nil {
							t.Fatal(err)
						}
						assertPinnedCodexComposer(t, pinned)
						if !m.KeymapPinned {
							t.Fatal("launch did not record pinned composer ownership")
						}
					} else {
						if m.SessionID == "" || !strings.Contains(joined, "--session-id "+m.SessionID) || !strings.HasSuffix(m.Transcript, m.SessionID+".jsonl") || !strings.Contains(joined, filepath.Join(dir, "claude-debug.log")) {
							t.Fatalf("unbound Claude evidence: %q %+v", cmd, m)
						}
						if mode == "custom bindings" && m.Safe {
							t.Fatal("custom bindings enabled automatic input")
						}
					}
				}
				if _, _, err := Prepare(id, []string{program}, env, true, persist); err == nil {
					t.Fatal("reused stale launch diagnostic directory")
				}
			})
		}
	}
}

func assertPinnedCodexComposer(t *testing.T, config map[string]any) {
	t.Helper()
	tui, ok := config["tui"].(map[string]any)
	if !ok || tui["vim_mode_default"] != false {
		t.Fatalf("Vim was not disabled: %+v", config)
	}
	keymap, ok := tui["keymap"].(map[string]any)
	if !ok || len(keymap) != 12 {
		t.Fatalf("incomplete keymap contexts: %+v", keymap)
	}
	actions := 0
	for context, value := range keymap {
		bindings, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("missing explicit bindings for %s", context)
		}
		actions += len(bindings)
	}
	if actions != 154 {
		t.Fatalf("pinned %d actions, want all 154 in supported Codex", actions)
	}
	for _, context := range []string{"global", "composer"} {
		bindings := keymap[context].(map[string]any)
		submit, _ := bindings["submit"].([]any)
		if len(submit) != 1 || submit[0] != "enter" {
			t.Fatalf("%s Enter binding=%+v", context, submit)
		}
	}
	newline := keymap["editor"].(map[string]any)["insert_newline"].([]any)
	lfIsNewline := false
	for _, key := range newline {
		lfIsNewline = lfIsNewline || key == "ctrl-j"
	}
	if !lfIsNewline {
		t.Fatalf("LF lost its input-newline binding: %+v", newline)
	}
}

func TestPrepareClaudeForwardsInspectedEnvironment(t *testing.T) {
	// Serial: launch provisioning reads and forwards caller configuration.
	// b.otu: default selection stays empty while inspection uses ~/.claude.
	for _, mode := range []string{"inherited config", "explicit config", "default home", "missing process key", "explicit empty overrides inherited", "explicit home", "relative config", "custom inherited bindings", "custom default bindings"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("HOME", root)
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			program := filepath.Join(root, "claude")
			writeEvidence(t, program, []byte("#!/bin/sh\nprintf '%s\\n' '2.1.280 (Claude Code)'\n"))
			if err := os.Chmod(program, 0700); err != nil {
				t.Fatal(err)
			}
			env := map[string]string{"KEEP": "value", "OTHER_EMPTY": ""}
			home, config := root, filepath.Join(root, ".claude")
			selection := ""
			switch mode {
			case "inherited config", "custom inherited bindings":
				config = filepath.Join(root, "inherited")
				selection = config
				t.Setenv("CLAUDE_CONFIG_DIR", config)
			case "explicit config":
				t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "unselected"))
				config = filepath.Join(root, "selected")
				selection = config
				env["CLAUDE_CONFIG_DIR"] = config
			case "missing process key":
				if err := os.Unsetenv("CLAUDE_CONFIG_DIR"); err != nil {
					t.Fatal(err)
				}
			case "explicit empty overrides inherited":
				t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "unselected"))
				env["CLAUDE_CONFIG_DIR"] = ""
			case "explicit home":
				home = filepath.Join(root, "selected-home")
				config = filepath.Join(home, ".claude")
				env["HOME"] = home
			case "relative config":
				config = "relative-config"
				selection = config
				env["CLAUDE_CONFIG_DIR"] = config
			}
			before := maps.Clone(env)
			if mode == "custom inherited bindings" || mode == "custom default bindings" {
				if err := os.MkdirAll(config, 0700); err != nil {
					t.Fatal(err)
				}
				writeEvidence(t, filepath.Join(config, "keybindings.json"), []byte("[]"))
			}
			id := Identity{StoreID: "0123456789abcdef", Token: "fedcba9876543210", Agent: "claude", CWD: "/work", Socket: "/own/socket", InstanceID: "own"}
			persist := &evidencePersistence{}
			_, got, err := Prepare(id, []string{program}, env, true, persist)
			if err != nil {
				t.Fatal(err)
			}
			if got["HOME"] != home {
				t.Errorf("launch HOME=%q; want %q", got["HOME"], home)
			}
			if value, set := got["CLAUDE_CONFIG_DIR"]; !set || value != selection {
				t.Errorf("launch CLAUDE_CONFIG_DIR=%q (set %v); want selection %q (set true)", value, set, selection)
			}
			if !maps.Equal(env, before) || got["KEEP"] != "value" {
				t.Errorf("input environment changed or unrelated entry lost: input=%v want=%v output=%v", env, before, got)
			}
			if persist.launch == nil {
				t.Fatal("capability was not committed")
			}
			m := persist.launch.Capability
			wantSafe := mode != "relative config" && mode != "custom inherited bindings" && mode != "custom default bindings"
			if m.Safe != wantSafe || !strings.HasPrefix(m.Transcript, filepath.Join(config, "projects")+string(filepath.Separator)) {
				t.Fatalf("inspected configuration not bound to launch: %+v", m)
			}
		})
	}
}

func TestManagedCodexComposerOverridesAreRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		config string
		unsafe bool
	}{
		{"model='ordinary'", false},
		{"[tui]\nnotifications=false", false},
		{"[tui.keymap.composer]\nsubmit=['x']", true},
		{"[tui]\nvim_mode_default=false", true},
		{"[profiles.work.tui.keymap.editor]\ninsert_newline=['enter']", true},
	} {
		t.Run(tc.config, func(t *testing.T) {
			var config map[string]any
			if _, err := toml.Decode(tc.config, &config); err != nil {
				t.Fatal(err)
			}
			if hasComposerSettings(config) != tc.unsafe {
				t.Fatalf("managed composer settings classification=%v", !tc.unsafe)
			}
		})
	}
}
