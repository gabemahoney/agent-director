package spawn

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
)

// b.dut: shell-form help hooks preserve literal paths and never execute path
// contents. Serial: the existing stubs and t.Setenv change process-wide state.
func TestSynthesizeSettingsHelpHookShellQuoting(t *testing.T) {
	for _, tc := range []struct{ name, leaf string }{
		{"plain", "plain_@%+=:,-."},
		{"dollar", "h$BDUT_VALUE"},
		{"single-quote", "h'q"},
		{"double-quote", "h\"q"},
		{"backtick", "h`bdut-marker`"},
		{"semicolon", "h;bdut-marker;#"},
		{"ampersand", "h&bdut-marker;#"},
		{"pipe", "h|bdut-marker;#"},
		{"backslash", `h\q`},
		{"star", "h*q"},
		{"hash", "h#q"},
		{"bang", "h!q"},
		{"space", "h q"},
		{"substitution", "h$(bdut-marker)"},
		{"question", "h?q"},
		{"bracket", "h[q]"},
		{"tilde", "~h"},
		{"less-than", "h<q"},
		{"greater-than", "h>q"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bin := filepath.Join(root, tc.leaf, "bin", "agent-director")
			fakes := filepath.Join(root, "fakes")
			for _, dir := range []string{filepath.Dir(bin), fakes} {
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = help ] || exit 64\nprintf 'BDUT-RAN help\\n'\n"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(fakes, "bdut-marker"), []byte("#!/bin/sh\n: > \"$BDUT_MARKER\"\n"), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", fakes+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("BDUT_VALUE", "expanded")
			withStubHelpBin(t, bin)
			withStubExe(t, "/opt/ad/bin/agent-director")
			cfg := config.Default()
			cfg.Defaults.InjectHelpHook = true
			var doc struct {
				Hooks map[string][]struct {
					Hooks []struct {
						Command string          `json:"command"`
						Args    json.RawMessage `json:"args"`
					} `json:"hooks"`
				} `json:"hooks"`
			}
			if err := json.Unmarshal([]byte(synthSettings(t, Resolved{}, cfg)), &doc); err != nil {
				t.Fatal(err)
			}
			var commands []string
			for _, entry := range doc.Hooks["SessionStart"] {
				for _, hook := range entry.Hooks {
					if len(hook.Args) == 0 {
						commands = append(commands, hook.Command)
					}
				}
			}
			if len(commands) != 1 {
				t.Fatalf("SessionStart shell commands = %q; want one help command", commands)
			}
			want := "'" + strings.ReplaceAll(bin, "'", "'\\''") + "' help"
			if tc.name == "plain" {
				want = bin + " help"
			}
			if commands[0] != want {
				t.Errorf("help command = %q; want %q", commands[0], want)
			}
			for _, shell := range []string{"sh", "bash"} {
				t.Run(shell, func(t *testing.T) {
					marker := filepath.Join(root, shell+"-injected")
					t.Setenv("BDUT_MARKER", marker)
					cmd := exec.Command(shell, "-c", commands[0])
					cmd.Dir = root // even a broken redirection stays in the test directory
					out, err := cmd.CombinedOutput()
					if err != nil || string(out) != "BDUT-RAN help\n" {
						t.Errorf("%s -c help command = %q, %v; want stub's help output and success", shell, out, err)
					}
					if _, err := os.Stat(marker); !os.IsNotExist(err) {
						t.Errorf("injected command marker: stat = %v; want not-exist", err)
					}
				})
			}
		})
	}
}
