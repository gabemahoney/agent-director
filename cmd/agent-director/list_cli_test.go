package main_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.jdg: misspelled states and mixed valid/invalid comma lists are CLI errors.
func TestListCLIUnknownState(t *testing.T) {
	for _, state := range []string{"bogusstate", "waiting,bogusstate"} {
		t.Run(state, func(t *testing.T) {
			stdout, stderr, code := runCLIWithHome(t, t.TempDir(), "list", "--state", state)
			data := assertOnlyEnvelope(t, stdout, stderr, code, "ErrInvalidFlags")
			if !strings.Contains(data.ErrDescription, `"bogusstate"`) {
				t.Errorf("description %q does not name quoted unknown state", data.ErrDescription)
			}
		})
	}
}

// TestListCLIFlags: each list flag reaches its ListParams field, --state's
// comma list split and trimmed, and filters AND together; a filter matching
// nothing prints exactly {"spawns":[]} (the filter semantics are pkg/api's
// list_test.go).
func TestListCLIFlags(t *testing.T) {
	home := t.TempDir()
	live, err := apitest.ReadSurfaceProcessOptions()
	if err != nil {
		t.Fatal(err)
	}
	seed := func(id, state, name, cwd string, opts ...apitest.SpawnOption) {
		t.Helper()
		opts = append(opts, apitest.WithTmuxSessionName(name), apitest.WithNoPane())
		opts = append(opts, live...)
		if _, err := apitest.SeedSpawn(stateDB(home), id, state, cwd, "", "", true, opts...); err != nil {
			t.Fatalf("SeedSpawn %s: %v", id, err)
		}
	}
	seed("a", store.StatePending, "alpha", "/tmp/list-x", apitest.WithRawLabels(`{"role":"worker"}`))
	seed("b", store.StateWaiting, "beta", "/tmp/list-y")
	seed("c", store.StateWorking, "gamma", "/tmp/list-x")
	if err := apitest.SeedParentChild(stateDB(home), "a", "b"); err != nil {
		t.Fatalf("SeedParentChild: %v", err)
	}
	fakeDir := buildFakeTmux(t)
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{nil, []string{"a", "b", "c"}},
		{[]string{"--tmux-session-name", "beta"}, []string{"b"}},
		{[]string{"--state", "waiting, working"}, []string{"b", "c"}},
		{[]string{"--tmux-session-name", "beta", "--state", "pending"}, []string{}},
		{[]string{"--label", "role=worker"}, []string{"a"}},
		{[]string{"--parent", "a"}, []string{"b"}},
		{[]string{"--cwd", "/tmp/list-x"}, []string{"a", "c"}},
	} {
		if got := listIDs(t, home, fakeDir, tc.args...); !slices.Equal(got, tc.want) {
			t.Errorf("list %q = %v; want %v", tc.args, got, tc.want)
		}
	}
	if got := listIDs(t, home, fakeDir, "--limit", "1"); len(got) != 1 {
		t.Errorf("list --limit 1 = %v; want one row", got)
	}
	if got := listIDs(t, home, fakeDir, "--limit", "0"); len(got) != 3 {
		t.Errorf("list --limit 0 = %v; want every row (no cap)", got)
	}
	if stdout, stderr, _ := runSpawnCLI(t, home, fakeDir, "list", "--tmux-session-name", "nonexistent"); stdout != "{\"spawns\":[]}\n" {
		t.Errorf("list matching nothing stdout = %q; want {\"spawns\":[]} (stderr=%q)", stdout, stderr)
	}
}

// SR-8.1/8.2/8.5: the built CLI shares the Go/MCP fixture and independent expectations.
func TestLightListCLIContract(t *testing.T) {
	home := t.TempDir()
	fixture := apitest.SeedLightListFixture(t, stateDB(home))
	apitest.SettleVariant{Config: &apitest.SettleOnConfig}.WriteConfig(t, filepath.Join(directorDir(home), "config.toml"))
	fake := buildFakeTmux(t)
	read := func(args ...string) []byte {
		out, stderr, code := runSpawnCLI(t, home, fake, args...)
		if code != 0 || stderr != "" {
			t.Fatalf("%v: code=%d stderr=%s", args, code, stderr)
		}
		return []byte(out)
	}
	fixture.Check(t, stateDB(home), func() []byte { return read("list") }, func(ids []string) []byte { return read(append([]string{"get-many"}, ids...)...) })
}

// TR-T3-1 / SR-8.1: retained fallback must survive the real CLI serialization.
func TestLightListCLIRetainedCursor(t *testing.T) {
	home := t.TempDir()
	apitest.SettleVariant{Config: &apitest.SettleOnConfig}.WriteConfig(t, filepath.Join(directorDir(home), "config.toml"))
	fake := buildFakeTmux(t)
	apitest.CheckRetainedCursorLightList(t, stateDB(home), func() []byte {
		out, stderr, code := runSpawnCLI(t, home, fake, "list")
		if code != 0 || stderr != "" {
			t.Fatalf("list: code=%d stderr=%s", code, stderr)
		}
		return []byte(out)
	})
}
