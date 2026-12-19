package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/testsupport/sandboxguard"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// TestMain isolates this package's tests before any test function runs.
//
// TestDispatch calls dispatch(...) in-process, which drives apitest seed
// helpers (SeedSpawn → ApplyHookTransition with triggering_event_name
// "test_seed", SeedParentChild, SeedPermissionRequest). Those open a store
// and emit trail events. trail.Emit resolves <$HOME>/.config/agent-director/
// ad-trail.jsonl through a process-wide sync.Once that pins its path on the
// FIRST Emit and never re-resolves it — and the --store flag only controls
// the SQLite db path, not the env-based trail path. Without a HOME redirect
// here the trail lands in the real ~/.config/agent-director, which the release
// trail-leak canary catches under `go test ./... -race -count=1` (b.93m).
// Setting $HOME via os.Setenv BEFORE m.Run() (a per-test t.Setenv would latch
// too late) is the sole reliable trail-isolation mechanism.
//
// It also enforces the sandbox guard: these tests open the store and can
// rewrite the real ~/.config/agent-director on the host (b.8dr). It clears
// CLAUDE_CONFIG_DIR too: a Claude launch's pre-trust and environment fall back
// to this process's value (b.uzn), which would move them off the fake home.
func TestMain(m *testing.M) {
	sandboxguard.Require()
	tmpHome, err := os.MkdirTemp("", "ts-helper-home-*")
	if err != nil {
		panic("TestMain: MkdirTemp: " + err.Error())
	}
	if err := os.Setenv("HOME", tmpHome); err != nil { //nolint:errcheck — os.Setenv never errors on non-nil key
		panic("TestMain: Setenv HOME: " + err.Error())
	}
	if err := os.Unsetenv("CLAUDE_CONFIG_DIR"); err != nil {
		panic("TestMain: Unsetenv CLAUDE_CONFIG_DIR: " + err.Error())
	}
	code := m.Run()
	_ = os.RemoveAll(tmpHome)
	os.Exit(code)
}

// TestDispatch covers the four required behaviours:
//
//	(a) success path:   single-line JSON on stdout, empty stderr.
//	(b) missing flag:   non-zero exit, message on stderr, empty stdout.
//	(c) unknown subcmd: non-zero exit, available subcommands listed in stderr.
//	(d) json-schema:    well-formed JSON with an entry per subcommand.
func TestDispatch(t *testing.T) {
	const goalThreadID = "0198f9f5-1c00-7000-8000-000000000002"
	for _, status := range []string{"paused", "none", "usageLimited", "budgetLimited"} {
		t.Run("a_success_seed_codex_goal_"+status, func(t *testing.T) {
			codexHome := filepath.Join(t.TempDir(), "codex home with spaces")
			var stdout, stderr bytes.Buffer
			code := dispatch([]string{"seed-codex-goal", "--codex-home", codexHome,
				"--thread-id", goalThreadID, "--status", status}, &stdout, &stderr)
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("exit = %d, stderr = %q; want exit 0 and empty stderr", code, stderr.String())
			}
			line := stdout.String()
			if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
				t.Fatalf("expected one JSON line followed by a newline, got %q", line)
			}
			var result map[string]string
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("stdout not valid JSON: %v; stdout: %q", err, line)
			}
			wantPath := filepath.Join(codexHome, "ad-stand-in-goal.json")
			if len(result) != 1 || result["path"] != wantPath {
				t.Fatalf("result = %v; want only path=%q", result, wantPath)
			}
			// b.xdb: exercise the generated response through the shared provider fixture.
			assertGoalStandInResponse(t, wantPath, goalThreadID, status)
			if _, err := os.Stat(filepath.Join(codexHome, "goals_1.sqlite")); !os.IsNotExist(err) {
				t.Fatalf("SQL goal store was created: %v", err)
			}
		})
	}

	// Omitted destinations must not fall back to either environment home.
	for _, tc := range []struct {
		name           string
		flags          []string
		wantError      string
		unsetCodexHome bool
		homeIsFile     bool
	}{
		{name: "missing_home", flags: []string{"--thread-id", goalThreadID, "--status", "paused"}, wantError: "--codex-home, --thread-id and --status are required"},
		{name: "missing_home_default", flags: []string{"--thread-id", goalThreadID, "--status", "paused"}, wantError: "--codex-home, --thread-id and --status are required", unsetCodexHome: true},
		{name: "missing_thread", flags: []string{"--codex-home", "CODEX_HOME", "--status", "paused"}, wantError: "--codex-home, --thread-id and --status are required"},
		{name: "missing_status", flags: []string{"--codex-home", "CODEX_HOME", "--thread-id", goalThreadID}, wantError: "--codex-home, --thread-id and --status are required"},
		{name: "invalid_thread", flags: []string{"--codex-home", "CODEX_HOME", "--thread-id", "not-a-uuid", "--status", "paused"}, wantError: "thread ID must be a canonical UUID"},
		{name: "invalid_status", flags: []string{"--codex-home", "CODEX_HOME", "--thread-id", goalThreadID, "--status", "invalid"}, wantError: `invalid goal status "invalid"`},
		{name: "positional_argument", flags: []string{"--codex-home", "CODEX_HOME", "--thread-id", goalThreadID, "--status", "paused", "extra"}, wantError: "no positional arguments"},
		{name: "destination_file", flags: []string{"--codex-home", "CODEX_HOME", "--thread-id", goalThreadID, "--status", "paused"}, wantError: "mkdir CODEX_HOME", homeIsFile: true},
	} {
		t.Run("b_seed_codex_goal_"+tc.name, func(t *testing.T) {
			codexHome := filepath.Join(t.TempDir(), "explicit codex home")
			ambientHome, ambientCodex := t.TempDir(), t.TempDir()
			t.Setenv("HOME", ambientHome)
			t.Setenv("CODEX_HOME", ambientCodex)
			if tc.unsetCodexHome {
				t.Setenv("CODEX_HOME", "")
			}
			if tc.homeIsFile {
				if err := os.WriteFile(codexHome, []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"seed-codex-goal"}
			for _, flag := range tc.flags {
				args = append(args, strings.ReplaceAll(flag, "CODEX_HOME", codexHome))
			}
			var stdout, stderr bytes.Buffer
			code := dispatch(args, &stdout, &stderr)
			if code != 1 || stdout.Len() != 0 {
				t.Errorf("exit = %d, stdout = %q; want exit 1 and empty stdout", code, stdout.String())
			}
			wantError := strings.ReplaceAll(tc.wantError, "CODEX_HOME", codexHome)
			if !strings.HasPrefix(stderr.String(), "error: ") || !strings.Contains(stderr.String(), wantError) {
				t.Errorf("stderr = %q; want an error naming %q", stderr.String(), wantError)
			}
			for _, home := range []string{ambientCodex, filepath.Join(ambientHome, ".codex")} {
				path := filepath.Join(home, "ad-stand-in-goal.json")
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("default store %q must stay absent; stat error = %v", path, err)
				}
			}
		})
	}

	t.Run("a_success_seed_empty_store", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "test.db")
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"seed-empty-store", "--store", dbPath}, &stdout, &stderr)

		if code != 0 {
			t.Fatalf("expected exit 0, got %d; stderr: %s", code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got: %s", stderr.String())
		}
		line := stdout.String()
		if strings.Count(line, "\n") != 1 {
			t.Fatalf("expected exactly one newline in stdout (single-line JSON), got: %q", line)
		}
		var result map[string]string
		if err := json.Unmarshal([]byte(strings.TrimRight(line, "\n")), &result); err != nil {
			t.Fatalf("stdout is not valid JSON: %v; stdout: %q", err, line)
		}
		if result["path"] == "" {
			t.Fatalf("expected non-empty 'path' field, got: %v", result)
		}
	})

	t.Run("a_success_seed_spawn", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "spawn.db")
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{
			"seed-spawn",
			"--store", dbPath,
			"--state", "waiting",
			"--create-store",
		}, &stdout, &stderr)

		if code != 0 {
			t.Fatalf("expected exit 0, got %d; stderr: %s", code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got: %s", stderr.String())
		}
		line := stdout.String()
		if strings.Count(line, "\n") != 1 {
			t.Fatalf("expected single-line JSON, got: %q", line)
		}
		var result map[string]string
		if err := json.Unmarshal([]byte(strings.TrimRight(line, "\n")), &result); err != nil {
			t.Fatalf("stdout not valid JSON: %v", err)
		}
		if result["instance_id"] == "" {
			t.Fatalf("expected non-empty instance_id, got %v", result)
		}
	})

	// --socket replaces the recorded socket; without it the row keeps
	// TestSocket and a launch token. --no-launch-identity seeds a row from
	// before the release: token, socket and every identity column NULL. A
	// live state, whose default row also records a pane, shows the flag
	// clears the pane columns too.
	for _, tc := range []struct {
		name       string
		flags      []string
		wantSocket any // nil = NULL
		wantToken  bool
	}{
		{"a_success_seed_spawn_socket", []string{"--socket", "/tmp/ts-helper-sock/default"}, "/tmp/ts-helper-sock/default", true},
		{"a_success_seed_spawn_default_socket", nil, apitest.TestSocket, true},
		{"a_success_seed_spawn_no_launch_identity", []string{"--no-launch-identity"}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "spawn.db")
			args := append([]string{"seed-spawn", "--store", dbPath, "--id", "ts-helper-sock", "--state", "working", "--create-store"}, tc.flags...)
			var stdout, stderr bytes.Buffer
			if code := dispatch(args, &stdout, &stderr); code != 0 {
				t.Fatalf("expected exit 0, got %d; stderr: %s", code, stderr.String())
			}
			cols, err := apitest.ReadSpawnColumns(dbPath, "ts-helper-sock")
			if err != nil {
				t.Fatalf("ReadSpawnColumns: %v", err)
			}
			if cols.TmuxSocket != tc.wantSocket {
				t.Fatalf("tmux_socket = %#v, want %#v", cols.TmuxSocket, tc.wantSocket)
			}
			if token, _ := cols.LaunchToken.(string); (token != "") != tc.wantToken {
				t.Fatalf("launch_token = %#v, want a token: %v", cols.LaunchToken, tc.wantToken)
			}
			if tc.wantToken {
				return
			}
			identity := map[string]any{
				"launch_token":          cols.LaunchToken,
				"tmux_server_pid":       cols.TmuxServerPID,
				"tmux_server_started":   cols.TmuxServerStarted,
				"tmux_server_starttime": cols.TmuxServerStarttime,
				"pane_id":               cols.PaneID,
				"pane_pid":              cols.PanePID,
				"pane_starttime":        cols.PaneStarttime,
			}
			for col, v := range identity {
				if v != nil {
					t.Errorf("%s = %#v, want NULL", col, v)
				}
			}
		})
	}

	// --socket names a socket the row from before the release cannot have.
	t.Run("b_seed_spawn_socket_with_no_launch_identity", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "spawn.db")
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"seed-spawn", "--store", dbPath, "--create-store",
			"--socket", "/tmp/ts-helper-sock/default", "--no-launch-identity"}, &stdout, &stderr)
		if code == 0 {
			t.Fatal("expected non-zero exit for --socket with --no-launch-identity")
		}
		if stdout.Len() != 0 {
			t.Fatalf("expected empty stdout on error, got: %s", stdout.String())
		}
		if !strings.Contains(stderr.String(), "--no-launch-identity") {
			t.Fatalf("stderr = %q, want it to name --no-launch-identity", stderr.String())
		}
		if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
			t.Fatalf("store file exists after a rejected seed (stat err %v); want none", err)
		}
	})

	// --no-pre-trust records the opt-out (no_pre_trust 1); without it the row
	// records pre-trust allowed (0).
	for _, tc := range []struct {
		name       string
		noPreTrust bool
		want       int64
	}{
		{"a_success_seed_spawn_no_pre_trust", true, 1},
		{"a_success_seed_spawn_pre_trust_allowed", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "spawn.db")
			args := []string{"seed-spawn", "--store", dbPath, "--id", "ts-helper-npt", "--state", "ended", "--create-store"}
			if tc.noPreTrust {
				args = append(args, "--no-pre-trust")
			}
			var stdout, stderr bytes.Buffer
			if code := dispatch(args, &stdout, &stderr); code != 0 {
				t.Fatalf("expected exit 0, got %d; stderr: %s", code, stderr.String())
			}
			cols, err := apitest.ReadSpawnColumns(dbPath, "ts-helper-npt")
			if err != nil {
				t.Fatalf("ReadSpawnColumns: %v", err)
			}
			if cols.NoPreTrust != tc.want {
				t.Fatalf("no_pre_trust = %#v, want %d", cols.NoPreTrust, tc.want)
			}
		})
	}

	// --agent and --no-subagent-tracking seed the requested launch columns.
	for _, tc := range []struct {
		name         string
		flags        []string
		want         string
		wantTracking int64
	}{
		{"a_success_seed_spawn_default_agent", nil, "claude", 1},
		{"a_success_seed_spawn_agent_codex", []string{"--agent", "codex"}, "codex", 1},
		{"a_success_seed_spawn_codex_untracked", []string{"--agent", "codex", "--no-subagent-tracking"}, "codex", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "spawn.db")
			args := append([]string{"seed-spawn", "--store", dbPath, "--id", "ts-helper-agent", "--state", "ended", "--create-store"}, tc.flags...)
			var stdout, stderr bytes.Buffer
			if code := dispatch(args, &stdout, &stderr); code != 0 {
				t.Fatalf("expected exit 0, got %d; stderr: %s", code, stderr.String())
			}
			if stderr.Len() != 0 || stdout.String() != `{"instance_id":"ts-helper-agent"}`+"\n" {
				t.Fatalf("stdout = %q, stderr = %q; want single-line instance_id JSON and empty stderr", stdout.String(), stderr.String())
			}
			cols, err := apitest.ReadSpawnColumns(dbPath, "ts-helper-agent")
			if err != nil {
				t.Fatalf("ReadSpawnColumns: %v", err)
			}
			if cols.Agent != tc.want {
				t.Fatalf("agent = %#v, want %q", cols.Agent, tc.want)
			}
			if cols.SubagentTracking != tc.wantTracking {
				t.Fatalf("subagent_tracking = %#v, want %d", cols.SubagentTracking, tc.wantTracking)
			}
		})
	}

	t.Run("a_success_seed_parent_child", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "pc.db")

		// Pre-create parent and child rows.
		var dummy bytes.Buffer
		if code := dispatch([]string{
			"seed-spawn", "--store", dbPath,
			"--state", "waiting", "--id", "parent-aaa", "--create-store",
		}, &dummy, &dummy); code != 0 {
			t.Fatalf("setup seed-spawn (parent) failed")
		}
		if code := dispatch([]string{
			"seed-spawn", "--store", dbPath,
			"--state", "waiting", "--id", "child-bbb",
		}, &dummy, &dummy); code != 0 {
			t.Fatalf("setup seed-spawn (child) failed")
		}

		var stdout, stderr bytes.Buffer
		code := dispatch([]string{
			"seed-parent-child",
			"--store", dbPath,
			"--parent-id", "parent-aaa",
			"--child-id", "child-bbb",
		}, &stdout, &stderr)

		if code != 0 {
			t.Fatalf("expected exit 0, got %d; stderr: %s", code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got: %s", stderr.String())
		}
		var result map[string]string
		if err := json.Unmarshal([]byte(strings.TrimRight(stdout.String(), "\n")), &result); err != nil {
			t.Fatalf("stdout not valid JSON: %v", err)
		}
		if result["parent_id"] != "parent-aaa" || result["child_id"] != "child-bbb" {
			t.Fatalf("unexpected result fields: %v", result)
		}
	})

	t.Run("a_success_seed_permission_request", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "perm.db")

		var dummy bytes.Buffer
		if code := dispatch([]string{
			"seed-spawn", "--store", dbPath,
			"--state", "check_permission", "--id", "perm-spawn-1", "--create-store",
		}, &dummy, &dummy); code != 0 {
			t.Fatalf("setup seed-spawn failed")
		}

		var stdout, stderr bytes.Buffer
		code := dispatch([]string{
			"seed-permission-request",
			"--store", dbPath,
			"--spawn-id", "perm-spawn-1",
			"--tool", "Bash",
		}, &stdout, &stderr)

		if code != 0 {
			t.Fatalf("expected exit 0, got %d; stderr: %s", code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got: %s", stderr.String())
		}
		var result map[string]any
		if err := json.Unmarshal([]byte(strings.TrimRight(stdout.String(), "\n")), &result); err != nil {
			t.Fatalf("stdout not valid JSON: %v", err)
		}
		if _, ok := result["request_id"]; !ok {
			t.Fatalf("expected request_id in result, got %v", result)
		}
		token, ok := result["request_token"]
		if !ok {
			t.Fatalf("expected request_token in result, got %v", result)
		}
		if s, _ := token.(string); s == "" {
			t.Fatalf("expected non-empty request_token, got %v", result)
		}
	})

	// seed-subagent writes one subagents row for an existing spawn: every flag
	// lands in its column, a flag left off keeps SeedSubagent's default (state
	// running, the rest NULL), and --confirmed=false stores an observation.
	for _, tc := range []struct {
		name          string
		flags         []string
		wantID        string // "" = generated
		wantState     string
		wantConfirmed int64
		wantCols      map[string]any // by SubagentEntryColumns field name
	}{
		{
			name: "a_success_seed_subagent_every_flag",
			flags: []string{
				"--subagent-id", "sa-1", "--state", "lost", "--close-reason", "agent_gone",
				"--session-id", "sess-1", "--type", "general-purpose", "--description", "d",
				"--model", "m", "--parent-type", "agent", "--parent-id", "sub-spawn-1",
				"--tool-use-id", "toolu-1", "--run-mode", "background",
				"--first-started-at-ms", "1790000000000", "--started-at-ms", "1790000000120",
				"--stopped-at-ms", "1790000000456", "--lost-at-ms", "1790000001007",
			},
			wantID: "sa-1", wantState: "lost", wantConfirmed: 1,
			wantCols: map[string]any{
				"CloseReason": "agent_gone", "SessionID": "sess-1", "SubagentType": "general-purpose",
				"Description": "d", "Model": "m", "ParentType": "agent", "ParentID": "sub-spawn-1",
				"ToolUseID": "toolu-1", "RunMode": "background",
				"FirstStartedAt": int64(1790000000000), "StartedAt": int64(1790000000120),
				"StoppedAt": int64(1790000000456), "LostAt": int64(1790000001007),
			},
		},
		{
			name:   "a_success_seed_subagent_defaults",
			wantID: "", wantState: "running", wantConfirmed: 1,
			wantCols: map[string]any{
				"CloseReason": nil, "SessionID": nil, "SubagentType": nil, "Description": nil,
				"Model": nil, "ParentType": nil, "ParentID": nil, "ToolUseID": nil, "RunMode": nil,
				"FirstStartedAt": nil, "StartedAt": nil, "StoppedAt": nil, "LostAt": nil,
			},
		},
		{
			name:   "a_success_seed_subagent_unconfirmed",
			flags:  []string{"--confirmed=false"},
			wantID: "", wantState: "running", wantConfirmed: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "sub.db")
			var dummy bytes.Buffer
			if code := dispatch([]string{
				"seed-spawn", "--store", dbPath,
				"--state", "working", "--id", "sub-spawn-1", "--create-store",
			}, &dummy, &dummy); code != 0 {
				t.Fatalf("setup seed-spawn failed: %s", dummy.String())
			}

			var stdout, stderr bytes.Buffer
			args := append([]string{"seed-subagent", "--store", dbPath, "--instance-id", "sub-spawn-1"}, tc.flags...)
			if code := dispatch(args, &stdout, &stderr); code != 0 {
				t.Fatalf("expected exit 0, got %d; stderr: %s", code, stderr.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("expected empty stderr, got: %s", stderr.String())
			}
			var result map[string]string
			if err := json.Unmarshal([]byte(strings.TrimRight(stdout.String(), "\n")), &result); err != nil {
				t.Fatalf("stdout not valid JSON: %v", err)
			}
			if result["instance_id"] != "sub-spawn-1" || result["subagent_id"] == "" ||
				(tc.wantID != "" && result["subagent_id"] != tc.wantID) {
				t.Fatalf("unexpected result fields: %v", result)
			}

			rows, err := apitest.ReadSubagentRows(dbPath, "sub-spawn-1")
			if err != nil {
				t.Fatalf("ReadSubagentRows: %v", err)
			}
			if len(rows.Entries) != 1 {
				t.Fatalf("stored %d subagents rows, want 1", len(rows.Entries))
			}
			e := rows.Entries[0]
			if e.SubagentID != result["subagent_id"] || e.State != tc.wantState || e.Confirmed != tc.wantConfirmed {
				t.Errorf("stored subagent_id %v state %v confirmed %v; want %s %s %d",
					e.SubagentID, e.State, e.Confirmed, result["subagent_id"], tc.wantState, tc.wantConfirmed)
			}
			got := map[string]any{
				"CloseReason": e.CloseReason, "SessionID": e.SessionID, "SubagentType": e.SubagentType,
				"Description": e.Description, "Model": e.Model, "ParentType": e.ParentType,
				"ParentID": e.ParentID, "ToolUseID": e.ToolUseID, "RunMode": e.RunMode,
				"FirstStartedAt": e.FirstStartedAt, "StartedAt": e.StartedAt,
				"StoppedAt": e.StoppedAt, "LostAt": e.LostAt,
			}
			for col, want := range tc.wantCols {
				if got[col] != want {
					t.Errorf("column %s = %v (%T); want %v (%T)", col, got[col], got[col], want, want)
				}
			}
		})
	}

	t.Run("a_success_seed_template", func(t *testing.T) {
		dir := t.TempDir()
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{
			"seed-template",
			"--templates-dir", dir,
			"--name", "my-tmpl",
			"--body", `cwd = "/tmp"`,
		}, &stdout, &stderr)

		if code != 0 {
			t.Fatalf("expected exit 0, got %d; stderr: %s", code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got: %s", stderr.String())
		}
		var result map[string]string
		if err := json.Unmarshal([]byte(strings.TrimRight(stdout.String(), "\n")), &result); err != nil {
			t.Fatalf("stdout not valid JSON: %v", err)
		}
		if result["path"] == "" {
			t.Fatalf("expected non-empty path, got %v", result)
		}
	})

	t.Run("b_missing_flag_seed_spawn", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		// --store omitted intentionally.
		code := dispatch([]string{"seed-spawn", "--state", "waiting"}, &stdout, &stderr)

		if code == 0 {
			t.Fatal("expected non-zero exit for missing --store")
		}
		if stdout.Len() != 0 {
			t.Fatalf("expected empty stdout on error, got: %s", stdout.String())
		}
		if stderr.Len() == 0 {
			t.Fatal("expected error message on stderr")
		}
	})

	t.Run("b_missing_flag_seed_parent_child", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"seed-parent-child", "--store", "/tmp/x.db"}, &stdout, &stderr)

		if code == 0 {
			t.Fatal("expected non-zero exit for missing --parent-id and --child-id")
		}
		if stdout.Len() != 0 {
			t.Fatalf("expected empty stdout on error, got: %s", stdout.String())
		}
		if stderr.Len() == 0 {
			t.Fatal("expected error message on stderr")
		}
	})

	// seed-subagent refuses a missing required flag, one half of the parent
	// pair and an unknown instance: non-zero exit, a message on stderr, empty
	// stdout.
	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"b_missing_flag_seed_subagent", []string{"--store", "STORE"}},
		{"b_seed_subagent_parent_type_alone", []string{"--store", "STORE", "--instance-id", "sub-spawn-1", "--parent-type", "agent"}},
		{"b_seed_subagent_unknown_instance", []string{"--store", "STORE", "--instance-id", "no-such-spawn"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "sub-err.db")
			var dummy bytes.Buffer
			if code := dispatch([]string{
				"seed-spawn", "--store", dbPath,
				"--state", "working", "--id", "sub-spawn-1", "--create-store",
			}, &dummy, &dummy); code != 0 {
				t.Fatalf("setup seed-spawn failed: %s", dummy.String())
			}
			args := []string{"seed-subagent"}
			for _, f := range tc.flags {
				if f == "STORE" {
					f = dbPath
				}
				args = append(args, f)
			}
			var stdout, stderr bytes.Buffer
			if code := dispatch(args, &stdout, &stderr); code == 0 {
				t.Fatal("expected a non-zero exit")
			}
			if stdout.Len() != 0 {
				t.Fatalf("expected empty stdout on error, got: %s", stdout.String())
			}
			if stderr.Len() == 0 {
				t.Fatal("expected error message on stderr")
			}
		})
	}

	t.Run("c_unknown_subcommand", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"no-such-cmd"}, &stdout, &stderr)

		if code == 0 {
			t.Fatal("expected non-zero exit for unknown subcommand")
		}
		if stdout.Len() != 0 {
			t.Fatalf("expected empty stdout for unknown subcommand, got: %s", stdout.String())
		}
		errMsg := stderr.String()
		// All available subcommands should be named in the error output.
		for _, sub := range availableSubcmds {
			if !strings.Contains(errMsg, sub) {
				t.Errorf("expected stderr to mention subcommand %q; stderr: %s", sub, errMsg)
			}
		}
	})

	t.Run("c_no_subcommand", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{}, &stdout, &stderr)

		if code == 0 {
			t.Fatal("expected non-zero exit with no subcommand")
		}
		if stdout.Len() != 0 {
			t.Fatalf("expected empty stdout, got: %s", stdout.String())
		}
	})

	t.Run("d_json_schema", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"json-schema"}, &stdout, &stderr)

		if code != 0 {
			t.Fatalf("expected exit 0, got %d; stderr: %s", code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got: %s", stderr.String())
		}
		line := stdout.String()
		if strings.Count(line, "\n") != 1 {
			t.Fatalf("expected single-line JSON, got: %q", line)
		}

		var schema map[string]map[string]string
		if err := json.Unmarshal([]byte(strings.TrimRight(line, "\n")), &schema); err != nil {
			t.Fatalf("json-schema output is not valid JSON: %v; stdout: %q", err, line)
		}

		// Every subcommand except json-schema itself must appear.
		wantKeys := []string{
			"seed-codex-goal",
			"seed-spawn",
			"seed-parent-child",
			"seed-permission-request",
			"seed-subagent",
			"seed-template",
			"seed-empty-store",
			"seed-row-session",
			"seed-read-surface-store",
			"set-settle",
		}
		for _, k := range wantKeys {
			if _, ok := schema[k]; !ok {
				t.Errorf("json-schema missing entry for %q", k)
			}
			if !slices.Contains(availableSubcmds, k) {
				t.Errorf("available subcommands missing %q", k)
			}
		}
		if fields := schema["seed-codex-goal"]; len(fields) != 1 || fields["path"] != "string" {
			t.Errorf("seed-codex-goal result schema = %v; want only path:string", fields)
		}
	})
}

// b.xdb: the command output controls the actual shared app-server stand-in.
func assertGoalStandInResponse(t *testing.T, path, thread, status string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "../../driver/stand-in-codex/codex", "--strict-config", "app-server")
	cmd.Env = append(os.Environ(), "AD_CODEX_GOAL_FILE="+path)
	cmd.Stdin = strings.NewReader(fmt.Sprintf(`{"id":1,"method":"initialize","params":{}}
{"method":"initialized","params":{}}
{"id":2,"method":"thread/goal/get","params":{"threadId":%q}}
`, thread))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture app-server: %v", err)
	}
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("RPC replies: %s", out)
	}
	var reply struct {
		ID     int
		Result struct {
			Goal *struct {
				ThreadID string `json:"threadId"`
				Status   string
			}
		}
	}
	if err := json.Unmarshal(lines[1], &reply); err != nil || reply.ID != 2 {
		t.Fatalf("goal reply: %s %v", lines[1], err)
	}
	if status == "none" {
		if reply.Result.Goal != nil {
			t.Fatal("expected explicit null goal")
		}
	} else if reply.Result.Goal == nil || reply.Result.Goal.ThreadID != thread || reply.Result.Goal.Status != status {
		t.Fatalf("goal reply: %s", lines[1])
	}
}
