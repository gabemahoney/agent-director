package main_test

// The hook verb with no usable HOME (b.4uz): the store's "~/" path is refused,
// so the hook opens and creates no store under the passwd home or the cwd.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/hook"
)

// TestHookWithoutHOMEOpensNoStore: with HOME empty or unset the hook exits 0, writes nothing under the
// passwd home or the cwd, logs one line, and prints only a relayed PermissionRequest's deny (b.4uz).
// b.n62: Claude/Codex still deny when a different classifier field is ill typed.
func TestHookWithoutHOMEOpensNoStore(t *testing.T) {
	const (
		permission   = `{"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"ls"}}`
		wrongType    = `{"hook_event_name":"PermissionRequest","tool_name":12345}`
		sessionStart = `{"hook_event_name":"SessionStart","source":"startup"}`
	)
	deny := hook.EncodeDecision(hook.EventNamePermissionRequest, "deny", "") + "\n"
	relayOn := []string{hook.EnvRelayMode + "=" + hook.RelayModeOn}
	for _, tc := range []struct {
		name    string
		agent   string
		unset   bool
		env     []string
		payload string
		want    string // the whole stdout
	}{
		{"PermissionRequest relay on HOME empty", "", false, relayOn, permission, deny},
		{"PermissionRequest relay on HOME unset", "", true, relayOn, permission, deny},
		{"PermissionRequest codex relay on", "codex", false, relayOn, permission, deny},
		{"PermissionRequest wrong tool_name claude", "", false, relayOn, wrongType, deny},
		{"PermissionRequest wrong tool_name codex", "codex", true, relayOn, wrongType, deny},
		{"PermissionRequest relay off", "", false, nil, permission, ""},
		{"SessionStart relay on", "", false, relayOn, sessionStart, ""},
		{"SessionStart relay off HOME unset", "", true, nil, sessionStart, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			passwdDir := passwdAgentDir(t)
			cwd := t.TempDir()
			environ := append([]string{"PATH=" + os.Getenv("PATH")}, tc.env...)
			if !tc.unset {
				environ = append(environ, "HOME=")
			}
			args := []string{"hook"}
			if tc.agent != "" {
				args = append(args, "--agent", tc.agent)
			}
			stdout, stderr, code := mustRun(t, cliOpts{dir: cwd, env: environ, stdin: tc.payload, deadline: surfaceDeadline}, args...)
			if code != 0 || stdout != tc.want {
				t.Errorf("hook exit=%d stdout=%q; want 0 and %q (stderr=%q)", code, stdout, tc.want, stderr)
			}
			if lines := strings.Split(strings.TrimRight(stderr, "\n"), "\n"); len(lines) != 1 ||
				!(strings.Contains(lines[0], "hook: open store: ") || strings.Contains(lines[0], "hook: load config: ")) || !strings.Contains(strings.ToLower(lines[0]), "home") {
				t.Errorf("stderr = %q; want exactly one hook setup diagnostic naming HOME", stderr)
			}
			if _, err := os.Lstat(passwdDir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("hook created %s under the passwd home (Lstat: %v)", passwdDir, err)
			}
			assertHomeTree(t, cwd)
		})
	}
}

// b.n81 / b.irf / b.mfa: cwd bait must never become config, store or log.
// Pair each db_path form with a distinct event/HOME case instead of a cross product.
func TestHookWithoutHOMEOpensNoStoreBait(t *testing.T) {
	for _, tc := range []struct {
		name, home, db, event string
		relay                 bool
	}{
		{"unset empty db", "<unset>", "", "SessionStart", true},
		{"empty tilde db", "", "~/nested/state.db", "PermissionRequest", true},
		{"relative relative db", "rel", "nested/state.db", "FileChanged", true},
		{"unset absolute db", "<unset>", "<ABS>", "PermissionRequest", true},
		{"empty absolute db relay off", "", "<ABS>", "PermissionRequest", false},
		{"relative absolute db", "rel", "<ABS>", "SessionStart", true},
		{"relative context output", "rel", "", "PostToolBatch", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			passwdDir := passwdAgentDir(t)
			cwd, absolute := t.TempDir(), t.TempDir()
			db := strings.ReplaceAll(tc.db, "<ABS>", filepath.Join(absolute, "bait.db"))
			// Both the literal tilde and relative-HOME interpretations are writable.
			for _, prefix := range []string{"~", "rel", "."} {
				dir := filepath.Join(cwd, prefix, ".config", "agent-director")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(fmt.Sprintf("[store]\ndb_path = %q\n", db)), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "errors.log"), []byte("bait-log\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := n81Snapshot(t, cwd)
			environ := []string{"PATH=" + os.Getenv("PATH")}
			if tc.home != "<unset>" {
				environ = append(environ, "HOME="+tc.home)
			}
			if tc.relay {
				environ = append(environ, hook.EnvRelayMode+"="+hook.RelayModeOn)
			}
			payload := fmt.Sprintf(`{"hook_event_name":%q,"tool_name":"Bash","tool_input":{"command":"N81_PRIVATE_BAIT"},"source":"startup"}`, tc.event)
			stdout, stderr, code := mustRun(t, cliOpts{dir: cwd, env: environ, stdin: payload, deadline: surfaceDeadline}, "hook")
			want := ""
			if tc.event == "PermissionRequest" && tc.relay {
				want = hook.EncodeDecision(hook.EventNamePermissionRequest, "deny", "") + "\n"
			}
			if code != 0 || stdout != want {
				t.Errorf("exit=%d stdout=%q; want 0 stdout=%q", code, stdout, want)
			}
			if tc.event == "FileChanged" {
				// stderr is this event's prompt channel, so setup stays silent.
				if stderr != "" {
					t.Errorf("FileChanged prompt channel stderr=%q; want empty", stderr)
				}
			} else {
				// Relative HOME also has SessionStart/PostToolBatch diagnostic rows.
				line := strings.TrimSuffix(stderr, "\n")
				if line == "" || strings.Contains(line, "\n") || !strings.Contains(line, "hook: ") || !strings.Contains(strings.ToLower(line), "home") || strings.Contains(line, "N81_PRIVATE_BAIT") {
					t.Errorf("want one safe HOME setup diagnostic, got %q", stderr)
				}
			}
			n81Unchanged(t, cwd, before)
			assertHomeTree(t, absolute)
			if _, err := os.Lstat(passwdDir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("passwd home changed: %v", err)
			}
		})
	}
}
