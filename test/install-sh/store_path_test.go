package installsh_test

import (
	"os"
	"path/filepath"
	"testing"
)

// b.w84: install.sh's post-install store open must work with a question mark
// in HOME, and the installed binary must reopen that same database.
func TestInstallHomeQuestionMark(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping installer regression in short mode")
	}
	h := newAgentHome(t)
	home := filepath.Join(h.Root, "h?q")
	if err := os.Rename(h.Home, home); err != nil {
		t.Fatal(err)
	}
	h.Home, h.Cwd = home, home
	h.Old = filepath.Join(home, ".agent-director")
	h.New = filepath.Join(home, ".config", "agent-director")
	h.Flags = []string{"--no-symlink"}
	agentClaude(t, h, filepath.Join(h.Tools, "claude"), "claude.log")

	res := h.Install()
	if res.Code != 0 {
		t.Errorf("install: exit=%d stderr=%q stdout=%q", res.Code, res.Stderr, res.Stdout)
	}
	path := filepath.Join(h.New, "state.db")
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("database at exact path %q: %v (%v)", path, fi, err)
	}
	if _, err := os.Lstat(filepath.Join(h.Root, "h")); !os.IsNotExist(err) {
		t.Errorf("truncated HOME filename exists or cannot be checked: %v", err)
	}
	res = h.Run(filepath.Join(h.New, "bin", "agent-director"), "--create-if-missing", "false", "list")
	if res.Code != 0 || res.Stderr != "" {
		t.Errorf("installed list: exit=%d stderr=%q stdout=%q", res.Code, res.Stderr, res.Stdout)
	}
}
