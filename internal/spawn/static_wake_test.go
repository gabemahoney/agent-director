package spawn

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
)

// b.uc7 option C: the delivering entry stays first and unfiltered. The second
// entry seeds a watch during provider setup without adding a second command.
func TestClaudeStaticWakeSettings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withStubExe(t, "/bin/agent-director")
	r := Resolved{SpawnParams: SpawnParams{InstanceID: "static-watch", Agent: config.AgentClaude},
		BusySendCovered: true, LaunchStoreID: "store", LaunchToken: "launch"}
	path, err := store.BusySendWakePath(r.LaunchStoreID, r.LaunchToken)
	if err != nil || !filepath.IsAbs(path) {
		t.Fatalf("wake path = %q, %v; want absolute", path, err)
	}
	settings, err := synthesizeSettings(r, config.Default())
	if err != nil {
		t.Fatal(err)
	}
	var top struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(settings), &top); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{"hooks": []any{map[string]any{"type": "command", "command": "/bin/agent-director", "args": []any{"hook"}, "asyncRewake": true}}},
		{"matcher": path, "hooks": []any{}},
	}
	if !reflect.DeepEqual(top.Hooks["FileChanged"], want) {
		t.Errorf("FileChanged = %#v; want delivering entry then exact watch-only entry %#v", top.Hooks["FileChanged"], want)
	}
	assertExecFormSettings(t, settings, "/bin/agent-director", "", config.Default(), true, r.RelayMode)
}

func TestClaudeStaticWakeSettingsG5(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withStubExe(t, "/bin/agent-director")
	for _, token := range []string{"pipe|part", "new\nline", "cr\rpart", "vertical\vpart", "form\fpart", "line\u2028part", "paragraph\u2029part"} {
		t.Run(token, func(t *testing.T) {
			r := Resolved{SpawnParams: SpawnParams{Agent: config.AgentClaude}, BusySendCovered: true, LaunchStoreID: "store", LaunchToken: token}
			settings, err := synthesizeSettings(r, config.Default())
			if err != nil {
				t.Fatal(err)
			}
			var top struct {
				Hooks map[string][]map[string]any `json:"hooks"`
			}
			if err := json.Unmarshal([]byte(settings), &top); err != nil {
				t.Fatal(err)
			}
			if got := top.Hooks["FileChanged"]; len(got) != 1 || len(got[0]) != 1 || got[0]["matcher"] != nil {
				t.Errorf("G5 path produced a watch-only entry: %#v", got)
			}
			startup := top.Hooks["SessionStart"]
			want := map[string]any{"matcher": "startup|resume", "hooks": []any{
				map[string]any{"type": "command", "command": "/bin/agent-director", "args": []any{"hook", "--claude-startup-rewake"}, "asyncRewake": true},
			}}
			if len(startup) != 2 || !reflect.DeepEqual(startup[1], want) {
				t.Errorf("G5 startup entries = %#v; want the same async re-wake", startup)
			}
		})
	}
}
