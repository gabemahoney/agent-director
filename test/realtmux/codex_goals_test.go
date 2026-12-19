package realtmux_test

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/google/uuid"
)

// b.e37 / t3.hm7.xv.s2.6p: the goal reader must use the same home as a
// production create on the launch socket, even when an old store would pass.
func TestCodexGoalEnvironmentRealCreate(t *testing.T) {
	root, thread := t.TempDir(), uuid.NewString()
	oldUser := filepath.Join(root, "old-user")
	selectedUser := filepath.Join(root, "selected $home \"quoted\";=value?\nline")
	old, selected := filepath.Join(oldUser, ".codex"), filepath.Join(selectedUser, ".codex")
	other := filepath.Join(root, "other-client")
	stores := map[string][]byte{}
	for home, status := range map[string]string{old: "active", selected: "paused", other: "active"} {
		path, err := codexfix.SeedGoalStore(home, thread, status)
		if err != nil {
			t.Fatal(err)
		}
		stores[path] = goalMainBytes(t, path)
	}
	defaults := map[string]string{"HOME": oldUser, "CODEX_HOME": old, "CODEX_SQLITE_HOME": ""}
	cases := []struct {
		name                  string
		global, client, extra map[string]string // overrides of defaults (extra starts empty)
		selectors, absent     []string
		want                  map[string]string
		home, reason, cause   string
	}{
		{
			name:   "server_home_not_client_default",
			global: map[string]string{"CODEX_HOME": selected},
			want:   map[string]string{"HOME": oldUser, "CODEX_HOME": selected, "CODEX_SQLITE_HOME": ""},
			home:   selected, reason: "resume_goal", cause: "goal_paused",
		},
		{
			name:   "selected_client_home",
			client: map[string]string{"CODEX_HOME": selected}, selectors: []string{"CODEX_HOME", "HOME"},
			want: map[string]string{"HOME": oldUser, "CODEX_HOME": selected, "CODEX_SQLITE_HOME": ""},
			home: selected, reason: "resume_goal", cause: "goal_paused",
		},
		{
			// b.erq P40: the final composed value matters, even without row ExtraEnv.
			// The guessed location holds an active goal that would wrongly pass.
			name:   "selected_client_relative_home",
			client: map[string]string{"CODEX_HOME": "old-user/.codex"}, selectors: []string{"CODEX_HOME"},
			want: map[string]string{"HOME": oldUser, "CODEX_HOME": "old-user/.codex", "CODEX_SQLITE_HOME": ""},
			home: old, reason: "resume_goal", cause: "home_unknown",
		},
		{
			name:  "extra_over_global",
			extra: map[string]string{"CODEX_HOME": selected},
			want:  map[string]string{"HOME": oldUser, "CODEX_HOME": selected, "CODEX_SQLITE_HOME": ""},
			home:  selected, reason: "resume_goal", cause: "goal_paused",
		},
		{
			name:   "extra_over_selected_client",
			client: map[string]string{"CODEX_HOME": other}, selectors: []string{"CODEX_HOME"},
			extra: map[string]string{"CODEX_HOME": selected},
			want:  map[string]string{"HOME": oldUser, "CODEX_HOME": selected, "CODEX_SQLITE_HOME": ""},
			home:  selected, reason: "resume_goal", cause: "goal_paused",
		},
		{
			name:   "selected_passing_store",
			global: map[string]string{"CODEX_HOME": selected}, selectors: []string{"CODEX_HOME"},
			want: defaults,
			home: old, cause: "goal_active",
		},
		{
			name:      "selected_absence_does_not_restore_global",
			global:    map[string]string{"HOME": selectedUser},
			selectors: []string{"CODEX_HOME"}, absent: []string{"CODEX_HOME"},
			want: map[string]string{"HOME": selectedUser, "CODEX_SQLITE_HOME": ""},
			home: selected, reason: "resume_goal", cause: "goal_paused",
		},
		{
			name:   "explicit_empty_uses_server_HOME",
			global: map[string]string{"HOME": selectedUser}, client: map[string]string{"CODEX_HOME": ""},
			selectors: []string{"CODEX_HOME"},
			want:      map[string]string{"HOME": selectedUser, "CODEX_HOME": "", "CODEX_SQLITE_HOME": ""},
			home:      selected, reason: "resume_goal", cause: "goal_paused",
		},
		{
			name:   "fallback_uses_selected_HOME",
			global: map[string]string{"CODEX_HOME": ""}, client: map[string]string{"HOME": selectedUser},
			selectors: []string{"HOME"},
			want:      map[string]string{"HOME": selectedUser, "CODEX_HOME": "", "CODEX_SQLITE_HOME": ""},
			home:      selected, reason: "resume_goal", cause: "goal_paused",
		},
		{
			name:   "selected_custom_sqlite_excludes_passing_store",
			client: map[string]string{"CODEX_SQLITE_HOME": selected}, selectors: []string{"CODEX_SQLITE_HOME"},
			want: map[string]string{"HOME": oldUser, "CODEX_HOME": old, "CODEX_SQLITE_HOME": selected},
			home: old, reason: "resume_goal", cause: "sqlite_home_environment",
		},
		{
			name:      "absent_sqlite_selector_clears_global",
			global:    map[string]string{"CODEX_SQLITE_HOME": selected},
			selectors: []string{"CODEX_SQLITE_HOME"}, absent: []string{"CODEX_SQLITE_HOME"},
			want: map[string]string{"HOME": oldUser, "CODEX_HOME": old},
			home: old, cause: "goal_active",
		},
		{
			name:   "extra_empty_sqlite_overrides_both",
			global: map[string]string{"CODEX_SQLITE_HOME": selected}, client: map[string]string{"CODEX_SQLITE_HOME": other},
			selectors: []string{"CODEX_SQLITE_HOME"}, extra: map[string]string{"CODEX_SQLITE_HOME": ""},
			want: defaults,
			home: old, cause: "goal_active",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Serial: the actual create and checker receive the same process
			// environment, restored by Setenv/unsetEnv after each case.
			ambient := newRealTmux(t)
			for key, value := range defaults {
				t.Setenv(key, value)
			}
			goalStartServer(t, ambient, defaults)
			launch := ambient.fresh(t)
			globals := maps.Clone(defaults)
			maps.Copy(globals, tc.global)
			goalStartServer(t, launch, globals)
			for i, key := range tc.selectors {
				// Sparse indexed writes exercise tmux's real option-array output.
				index := []string{"3", "7"}[i]
				launch.must(t, "set-option", "-g", "update-environment["+index+"]", key)
			}
			for key, value := range tc.client {
				t.Setenv(key, value)
			}
			unsetEnv(t, tc.absent...)
			client := newClient()
			control := launch.mustCreate(t, createSpec{Client: client, Cwd: root, Envs: tc.extra})
			waitExeced(t, control.Reply.PanePID, stubCommand()[0])
			// Observe only these synthetic selectors. A session removal masks a
			// global; a missing session entry inherits it. Empty remains present.
			for key := range defaults {
				got := launch.run(t, "show-environment", "-t", control.Reply.SessionID, key)
				if got.Exit == 1 && got.Stdout == "" {
					got = launch.run(t, "show-environment", "-g", key)
				}
				want := "-" + key + "\n"
				if value, present := tc.want[key]; present {
					want = key + "=" + value + "\n"
				}
				if got.Exit != 0 || got.Stderr != "" || got.Stdout != want {
					t.Fatalf("production create %s: got %+v, want %q", key, got, want)
				}
			}
			in := spawn.CodexGoalInput{ExtraEnv: tc.extra, CWD: root, SessionID: thread,
				TranscriptPath: codexfix.RolloutPath(t, tc.home, thread, true),
				Socket:         launch.Socket, ClientEnv: os.Environ()}
			unchangedLaunch := goalObserveServer(t, launch)
			unchangedAmbient := goalObserveServer(t, ambient)
			gotEnv, err := client.LaunchEnvironment(in.Socket, in.ClientEnv, in.ExtraEnv,
				[]string{"HOME", "CODEX_HOME", "CODEX_SQLITE_HOME"})
			if err != nil || !maps.Equal(gotEnv, tc.want) {
				t.Errorf("launch selectors differ from production create: got %v, err %v; want %v", gotEnv, err, tc.want)
			}
			// Exact cause matters: transcript_outside_home must not conceal a
			// wrong-store choice. Positive controls also reject always-exclude.
			if got, want := spawn.CheckCodexResumeGoal(client, in), (spawn.CodexGoalResult{Reason: tc.reason, Cause: tc.cause}); got != want {
				t.Errorf("goal check = %+v, want %+v", got, want)
			}
			unchangedLaunch()
			unchangedAmbient()
			goalStoresUnchanged(t, stores)
		})
	}
}

func TestCodexGoalEnvironmentNoServer(t *testing.T) {
	ambient := newRealTmux(t)
	root, thread := t.TempDir(), uuid.NewString()
	home := filepath.Join(root, ".codex")
	path, err := codexfix.SeedGoalStore(home, thread, "active")
	if err != nil {
		t.Fatal(err)
	}
	stores := map[string][]byte{path: goalMainBytes(t, path)}
	selectors := map[string]string{"HOME": root, "CODEX_HOME": home, "CODEX_SQLITE_HOME": ""}
	for key, value := range selectors {
		t.Setenv(key, value)
	}
	goalStartServer(t, ambient, selectors)
	unused := ambient.fresh(t)
	if _, err := os.Lstat(unused.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fresh socket already exists: %v", err)
	}
	unchanged := goalObserveServer(t, ambient)
	in := spawn.CodexGoalInput{ExtraEnv: selectors, CWD: root, SessionID: thread,
		TranscriptPath: codexfix.RolloutPath(t, home, thread, true), Socket: unused.Socket, ClientEnv: os.Environ()}
	if got, want := spawn.CheckCodexResumeGoal(newClient(), in), (spawn.CodexGoalResult{Reason: "resume_goal", Cause: "environment_unavailable"}); got != want {
		t.Errorf("unused launch socket = %+v, want %+v", got, want)
	}
	if _, err := os.Lstat(unused.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("check created its launch socket: %v", err)
	}
	if got := unused.run(t, "list-sessions"); got.Exit == 0 || got.Stdout != "" {
		t.Errorf("unused launch socket now has a server/session: %+v", got)
	}
	unchanged()
	goalStoresUnchanged(t, stores)
}

// Case-local setup uses the existing server/create/tracker harness. Hooks
// observe input commands even when they would leave no visible pane text.
func goalStartServer(t *testing.T, rt *realTmux, globals map[string]string) {
	t.Helper()
	c := rt.mustCreate(t, createSpec{Client: newClient()})
	waitExeced(t, c.Reply.PanePID, stubCommand()[0])
	rt.must(t, "set-option", "-g", "update-environment", "")
	for key, value := range globals {
		rt.must(t, "set-environment", "-g", key, value)
	}
	rt.must(t, "set-option", "-g", "@goal-input-seen", "0")
	for _, hook := range []string{"after-send-keys", "after-paste-buffer"} {
		rt.must(t, "set-hook", "-g", hook, "set-option -g @goal-input-seen 1")
	}
}

func goalObserveServer(t *testing.T, rt *realTmux) func() {
	t.Helper()
	panes := idtWorld(t, rt)
	options := rt.must(t, "show-options", "-g")
	globals := map[string]string{}
	for _, key := range []string{"HOME", "CODEX_HOME", "CODEX_SQLITE_HOME"} {
		globals[key] = rt.must(t, "show-environment", "-g", key)
	}
	return func() {
		t.Helper()
		if !maps.Equal(panes, idtWorld(t, rt)) {
			t.Error("goal check changed sessions, pane identities, labels or visible text")
		}
		if rt.must(t, "show-options", "-g") != options {
			t.Error("goal check changed server options or sent input")
		}
		for key, before := range globals {
			if rt.must(t, "show-environment", "-g", key) != before {
				t.Errorf("goal check changed global %s", key)
			}
		}
	}
}

func goalMainBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func goalStoresUnchanged(t *testing.T, stores map[string][]byte) {
	t.Helper()
	for path, before := range stores {
		if !bytes.Equal(before, goalMainBytes(t, path)) {
			t.Error("goal check changed a candidate main database file")
		}
	}
}
