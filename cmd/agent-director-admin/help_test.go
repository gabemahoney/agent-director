package main_test

// help_test.go covers agent-director-admin's help and version (b.vqr): every
// help path, global flags given or not, opens with the human-approval
// statement and shows or points to the global flags, help and version open no
// store and load no config (a poisoned ~/.config/agent-director stays as it was), and
// version prints the same stamp as agent-director.

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Each verb's usage line, as help prints it.
var usageLines = map[string]string{
	"forget-pid-namespace": "agent-director-admin forget-pid-namespace --pid-namespace 'pid:[N]' [--check-only]",
	"kill-finished":        "agent-director-admin kill-finished --instance-id <id>",
	"delete":               "agent-director-admin delete --instance-id <id> [--instance-id <id>...]",
	"help":                 "agent-director-admin help",
	"version":              "agent-director-admin version",
	"version-facts":        "agent-director-admin [--home <dir>] version-facts",
	"publish-version":      "agent-director-admin [--home <dir>] publish-version --binary <path>",
	"rollback-version":     "agent-director-admin [--home <dir>] rollback-version --version <stamp>",
	"list-versions":        "agent-director-admin [--home <dir>] list-versions",
}

// poisonedHome returns a HOME whose ~/.config/agent-director holds a malformed
// config and a state.db that is not a database, so a run that loads the
// config or opens the store fails; dirEntries reads it back.
func poisonedHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "agent-director")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for name, body := range map[string]string{"config.toml": "this is [not toml\n", "state.db": "not a database\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return home
}

// dirEntries returns the names and contents of the files in home's
// ~/.config/agent-director.
func dirEntries(t *testing.T, home string) map[string]string {
	t.Helper()
	return directoryEntries(t, filepath.Join(home, ".config", "agent-director"))
}

// directoryEntries snapshots a flat fixture directory's names and file bytes.
func directoryEntries(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	out := map[string]string{}
	for _, e := range entries {
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		out[e.Name()] = string(body)
	}
	return out
}

// The global flags as the whole help lists them, and the pointer to them each
// verb's help ends with (whitespace-collapsed).
var (
	globalFlagNames = []string{"--store-path <path>", "--home <dir>", "--tmux-command <path>", "--create-if-missing <true|false>"}
	globalPointer   = "Global flags (--store-path, --home, --tmux-command, --create-if-missing): see 'agent-director-admin help'."
)

// TestHelpOpensWithApprovalStatement: the no-verb run (global flags only
// included), help, --help, -h and each verb's --help and -h (version's aliases
// --version and -v included, b.fv2), with or without
// global flags, exit 0 with the human-approval statement as the first line,
// then the global flags and the usage of every verb (whole help) or the usage
// of that verb only and the pointer to the global flags, opening no store and
// loading no config. "{home}" in args is the run's HOME.
func TestHelpOpensWithApprovalStatement(t *testing.T) {
	all := []string{"forget-pid-namespace", "kill-finished", "delete", "help", "version", "version-facts", "publish-version", "rollback-version", "list-versions"}
	cases := []struct {
		args  []string
		verbs []string // the verbs whose usage the help shows
	}{
		{nil, all},
		{[]string{"help"}, all},
		{[]string{"--help"}, all},
		{[]string{"-h"}, all},
		{[]string{"--home", "{home}"}, all},
		{[]string{"--store-path", "{home}/.config/agent-director/state.db", "help"}, all},
		{[]string{"-h", "--tmux-command={home}/no-tmux"}, all},
		{[]string{"kill-finished", "--help", "--store-path", "{home}/.config/agent-director/state.db"}, []string{"kill-finished"}},
		{[]string{"--home={home}", "delete", "-h"}, []string{"delete"}},
		{[]string{"kill-finished", "-h"}, []string{"kill-finished"}},
		{[]string{"delete", "--help"}, []string{"delete"}},
		{[]string{"version", "--help"}, []string{"version"}},
		{[]string{"version", "-h"}, []string{"version"}},
		{[]string{"--version", "--help"}, []string{"version"}},
		{[]string{"-v", "-h"}, []string{"version"}},
	}
	for _, verb := range []string{"forget-pid-namespace", "version-facts", "publish-version", "rollback-version", "list-versions"} {
		for _, help := range []string{"-h", "--help"} {
			cases = append(cases, struct {
				args  []string
				verbs []string
			}{[]string{"--home={home}", verb, help}, []string{verb}})
		}
	}
	for _, tc := range cases {
		t.Run(strings.Join(append([]string{"agent-director-admin"}, tc.args...), " "), func(t *testing.T) {
			home := poisonedHome(t)
			before := dirEntries(t, home)
			args := make([]string, len(tc.args))
			for i, a := range tc.args {
				args[i] = strings.ReplaceAll(a, "{home}", home)
			}

			stdout, stderr, code := runAdmin(t, home, args...)

			if code != 0 || stderr != "" {
				t.Fatalf("exit = %d, stderr = %q; want 0 and empty (a help that loads the config or opens the store fails here)", code, stderr)
			}
			if first, _, _ := strings.Cut(stdout, "\n"); first != approvalStatement {
				t.Errorf("first line = %q; want the human-approval statement %q", first, approvalStatement)
			}
			for v, usage := range usageLines {
				if got, want := strings.Contains(stdout, "\n"+usage+"\n"), slices.Contains(tc.verbs, v); got != want {
					t.Errorf("help shows %s's usage = %v; want %v:\n%s", v, got, want, stdout)
				}
			}
			flat := strings.Join(strings.Fields(stdout), " ")
			whole := len(tc.verbs) > 1
			for _, f := range globalFlagNames {
				if got := strings.Contains(stdout, "\n    "+f+"\n"); got != whole {
					t.Errorf("help lists the global flag %s = %v; want %v:\n%s", f, got, whole, stdout)
				}
			}
			if got := strings.Contains(flat, globalPointer); got == whole {
				t.Errorf("help points to the global flags = %v; want %v:\n%s", got, !whole, stdout)
			}
			if after := dirEntries(t, home); !maps.Equal(after, before) {
				t.Errorf("~/.config/agent-director changed: %v; want it as it was, %v", after, before)
			}
		})
	}
}

// TestVersionMatchesMainBinary: agent-director-admin version and its aliases
// --version and -v (b.fv2), global flags given or not, print exactly what
// agent-director version prints for the same build, the stamp the build set
// and the config_dir ~/.config/agent-director (SR-11.7), and load no config.
func TestVersionMatchesMainBinary(t *testing.T) {
	home := poisonedHome(t)
	mainOut, mainErr, mainCode := runMain(t, home, "version")
	if mainCode != 0 || mainErr != "" {
		t.Fatalf("agent-director version: exit %d stderr %q; want 0 and empty", mainCode, mainErr)
	}
	var stamp map[string]any
	if err := json.Unmarshal([]byte(mainOut), &stamp); err != nil {
		t.Fatalf("parse %q: %v", mainOut, err)
	}
	if want := map[string]any{"version": testVersion, "commit": testCommit, "config_dir": "~/.config/agent-director"}; !maps.Equal(stamp, want) {
		t.Errorf("version = %v; want %v", stamp, want)
	}
	for _, args := range [][]string{{"version"}, {"--version"}, {"-v"}, {"--home", home, "-v"}} {
		adminOut, adminErr, adminCode := runAdmin(t, home, args...)
		if adminCode != 0 || adminErr != "" || adminOut != mainOut {
			t.Errorf("agent-director-admin %q: exit %d stderr %q stdout %q; want 0, empty stderr and agent-director's %q",
				args, adminCode, adminErr, adminOut, mainOut)
		}
	}
	// b.t1b: suffix globals on an alias must undergo global validation;
	// version output alone cannot show whether a valid HOME was applied.
	stdout, stderr, code := runAdmin(t, home, "-v", "--home", "")
	if desc := assertOnlyEnvelope(t, stdout, stderr, code, "ErrInvalidFlags").ErrDescription; desc != "--home requires a value" {
		t.Errorf("alias suffix global refusal = %q; want --home requires a value", desc)
	}
}
