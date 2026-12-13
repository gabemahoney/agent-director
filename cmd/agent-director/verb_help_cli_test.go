package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// b.bza: every flag verb answers help before config/store setup. Discover
// handlers through the existing parity scan so new verbs join this table.
func TestBzaVerbHelpCLI(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, verb := range scanCLISources(t).dispatched {
		if slices.Contains([]string{"get-many", "help", "version", "trail-emit", "cursor-host", "tool-guard", "hook"}, verb) {
			continue
		}
		for _, flag := range []string{"--help", "-h", "-help"} {
			t.Run(verb+"/"+flag, func(t *testing.T) {
				home := t.TempDir()
				stdout, stderr, code := runSpawnCLI(t, home, fakeDir, verb, flag)
				assertHomeTree(t, home, "tmux-tmpdir")
				assertVerbHelp(t, verb, stdout, stderr, code)
			})
		}
	}
}

// b.bza: help bypasses both config loading and opening an existing store;
// every preexisting file must survive byte-for-byte, with no added files.
func TestBzaVerbHelpBeforeSetup(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, tc := range []struct {
		name  string
		args  []string
		file  string
		body  string
		store bool
	}{
		{name: "after-valid-flags", args: []string{"read-pane", "--instance-id", "x", "--help"}},
		{name: "no-create", args: []string{"--create-if-missing", "false", "read-pane", "--help"}},
		{name: "malformed-config", file: "config.toml", body: "this is [not toml\n"},
		{name: "unusable-store", file: "state.db", body: "not a SQLite database\n"},
		{name: "existing-store", file: "config.toml", body: "# keep this config unchanged\n", store: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			spawnTmuxTmpdir(t, home)
			if tc.store {
				if _, err := apitest.InitStore(stateDB(home)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.file != "" {
				if err := os.MkdirAll(directorDir(home), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(directorDir(home), tc.file), []byte(tc.body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			tree := homeTree(t, home)
			before := map[string]string{}
			for _, rel := range tree {
				path := filepath.Join(home, rel)
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if !info.IsDir() {
					body, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					before[rel] = string(body)
				}
			}
			args := tc.args
			if args == nil {
				args = []string{"read-pane", "--help"}
			}
			stdout, stderr, code := runSpawnCLI(t, home, fakeDir, args...)
			assertHomeTree(t, home, tree...)
			for rel, want := range before {
				if got, err := os.ReadFile(filepath.Join(home, rel)); err != nil || string(got) != want {
					t.Errorf("help changed %s (read error %v)", rel, err)
				}
			}
			assertVerbHelp(t, "read-pane", stdout, stderr, code)
		})
	}
}

// b.bza: a help-looking value or post-separator operand is ordinary input.
// Missing required flags keep these cases independent of a live tmux server.
func TestBzaVerbHelpBoundaries(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, tc := range []struct {
		args        []string
		errName     string
		description string
	}{
		{[]string{"send-keys", "--text", "--help"}, "ErrInvalidFlags", "--instance-id is required"},
		{[]string{"spawn", "--", "--help"}, "ErrCwdMissing", "cwd is required"},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			home := t.TempDir()
			stdout, stderr, code := runSpawnCLI(t, home, fakeDir, tc.args...)
			if got := assertOnlyEnvelope(t, stdout, stderr, code, tc.errName).ErrDescription; got != tc.description {
				t.Errorf("description = %q; want %q", got, tc.description)
			}
			assertInvocationKinds(t, home)
		})
	}
}

// assertVerbHelp checks the wire contract directly against manifest data,
// without relying on the production help projection or renderer (b.bza).
func assertVerbHelp(t *testing.T, verb, stdout, stderr string, code int) {
	t.Helper()
	if code != 0 || stderr != "" {
		t.Errorf("help: exit=%d stdout=%q stderr=%q; want exit 0 and empty stderr", code, stdout, stderr)
		return
	}
	if !strings.HasSuffix(stdout, "\n") || strings.Count(stdout, "\n") != 1 {
		t.Errorf("help stdout must be exactly one JSON line: %q", stdout)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("decode verb help: %v; stdout=%q", err, stdout)
	}
	if verb == "get" {
		const notesSuffix = ` Notes: Plain text any caller and the agent can read: never store secrets. See docs/caller-contract.md "Notes".`
		if description, _ := got["description"].(string); !strings.HasSuffix(description, notesSuffix) {
			t.Errorf("get help description = %q; want exact Notes suffix %q", description, notesSuffix)
		}
	}
	v, ok := manifest.Lookup(verb)
	if !ok {
		t.Fatalf("handler %q has no manifest entry", verb)
	}
	params := make([]map[string]any, 0, len(v.Params))
	for _, p := range v.Params {
		param := map[string]any{
			"name": p.Name, "flag": "--" + strings.ReplaceAll(p.Name, "_", "-"),
			"type": p.Type, "required": p.Required, "description": p.Description,
		}
		if verb == "spawn" && p.Name == "agent_args" {
			param["flag"], param["syntax"] = nil, "-- <agent_args...>"
		}
		params = append(params, param)
	}
	want := map[string]any{"name": v.Name, "description": v.Description, "params": params}
	if jsonOf(t, got) != jsonOf(t, want) {
		t.Errorf("verb help = %s; want %s", jsonOf(t, got), jsonOf(t, want))
	}
}
