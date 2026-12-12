package spawn

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
)

// b.ar9: startup delivery must not depend on whether the wake can be a static
// FileChanged matcher. Spawn and reuse share ComposeLaunch; resume composes anew.
func TestStartupRewakeSettingsComposition(t *testing.T) {
	const exe = "/opt/captured image/it's-agent-director"
	withStubExe(t, exe)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	for _, path := range []struct {
		name, suffix string
		safe         bool
	}{
		{"safe", "home", true},
		{"G5-pipe", "home|pipe", false},
		{"G5-newline", "home\nline", false},
		// HOME's trailing space is internal to the full wake path, not its edge.
		{"HOME-edge-whitespace", " home ", true},
	} {
		for _, kind := range []string{"spawn", "reuse", "resume"} {
			t.Run(path.name+"/"+kind, func(t *testing.T) {
				home := filepath.Join(t.TempDir(), path.suffix)
				t.Setenv("HOME", home)
				if err := os.Mkdir(home, 0700); err != nil {
					t.Fatal(err)
				}
				cfg := config.Default()
				cfg.Defaults.InjectHelpHook, cfg.Defaults.DisableContextFullness = false, true
				delivery := config.DeliveryBusySend
				r := Resolved{SpawnParams: SpawnParams{InstanceID: "startup-settings", Agent: store.AgentClaude,
					CWD: t.TempDir(), Delivery: &delivery}, LaunchStoreID: "store", LaunchToken: kind}
				var argv []string
				if kind == "resume" {
					c, err := ComposeRelaunch(RelaunchInput{Row: store.Spawn{InstanceID: r.InstanceID,
						Agent: r.Agent, CWD: r.CWD}, SessionID: "session", StoreID: r.LaunchStoreID,
						Token: r.LaunchToken, BusySendCoverage: store.BusySendCovered}, cfg)
					if err != nil {
						t.Fatal(err)
					}
					argv = c.Create.Command
				} else {
					c, err := ComposeLaunch(r, cfg)
					if err != nil {
						t.Fatal(err)
					}
					argv = c.Create.Command
				}
				hooks := startupRewakeSettingsHooks(t, argv)
				wantStart := []map[string]any{
					{"hooks": []any{map[string]any{"type": "command", "command": exe, "args": []any{"hook"}, "timeout": float64(600)}}},
					{"matcher": "startup|resume", "hooks": []any{map[string]any{"type": "command", "command": exe,
						"args": []any{"hook", "--claude-startup-rewake"}, "asyncRewake": true}}},
				}
				if !reflect.DeepEqual(hooks["SessionStart"], wantStart) {
					t.Errorf("SessionStart = %#v; want sync entry then startup|resume asyncRewake entry %#v", hooks["SessionStart"], wantStart)
				}
				wake, err := store.BusySendWakePath(r.LaunchStoreID, r.LaunchToken)
				if err != nil {
					t.Fatal(err)
				}
				wantFile := []map[string]any{{"hooks": []any{map[string]any{"type": "command", "command": exe,
					"args": []any{"hook"}, "asyncRewake": true}}}}
				if path.safe {
					wantFile = append(wantFile, map[string]any{"matcher": wake, "hooks": []any{}})
				}
				if !reflect.DeepEqual(hooks["FileChanged"], wantFile) {
					t.Errorf("FileChanged = %#v; want unchanged wake registration %#v", hooks["FileChanged"], wantFile)
				}
			})
		}
	}
}

// b.ar9: the extra Claude hook is scoped to covered Launches; typed/uncovered
// Claude and other providers retain their existing composition.
func TestStartupRewakeSettingsExclusions(t *testing.T) {
	withStubExe(t, "/bin/captured-ad")
	for _, agent := range []string{store.AgentClaude, store.AgentCodex, store.AgentCursor} {
		for _, kind := range []string{"spawn", "reuse", "resume"} {
			t.Run(agent+"/"+kind, func(t *testing.T) {
				if agent == store.AgentCursor {
					installCompositionGateway(t)
				} else {
					t.Setenv("HOME", t.TempDir())
				}
				cfg := config.Default()
				cfg.Defaults.InjectHelpHook, cfg.Defaults.DisableContextFullness = false, true
				typed := config.DeliveryTyped
				r := Resolved{SpawnParams: SpawnParams{InstanceID: "excluded", Agent: agent,
					CWD: t.TempDir(), Delivery: &typed, NoPreTrust: true}}
				if agent != store.AgentClaude {
					r.Delivery = nil
				}
				var argv []string
				if kind == "resume" {
					c, err := ComposeRelaunch(RelaunchInput{Row: store.Spawn{InstanceID: r.InstanceID,
						Agent: agent, CWD: r.CWD, NoPreTrust: true, SessionID: "session", JSONLPath: "/synthetic/transcript"},
						SessionID: "session", BusySendCoverage: store.BusySendNotCovered}, cfg)
					if err != nil {
						t.Fatal(err)
					}
					argv = c.Create.Command
				} else {
					c, err := ComposeLaunch(r, cfg)
					if err != nil {
						t.Fatal(err)
					}
					argv = c.Create.Command
				}
				if agent != store.AgentClaude {
					for _, arg := range argv {
						if strings.Contains(arg, "--claude-startup-rewake") {
							t.Errorf("%s command carries Claude startup hook: %q", agent, argv)
						}
					}
					return
				}
				hooks := startupRewakeSettingsHooks(t, argv)
				want := []map[string]any{{"hooks": []any{map[string]any{"type": "command", "command": "/bin/captured-ad",
					"args": []any{"hook"}, "timeout": float64(600)}}}}
				if !reflect.DeepEqual(hooks["SessionStart"], want) || hooks["FileChanged"] != nil {
					t.Errorf("uncovered Claude hooks = %#v; want sync SessionStart only and no FileChanged", hooks)
				}
			})
		}
	}
}

func startupRewakeSettingsHooks(t *testing.T, argv []string) map[string][]map[string]any {
	t.Helper()
	for i, arg := range argv {
		if arg == "--settings" && i+1 < len(argv) {
			var settings struct {
				Hooks map[string][]map[string]any `json:"hooks"`
			}
			if err := json.Unmarshal([]byte(argv[i+1]), &settings); err != nil {
				t.Fatal(err)
			}
			return settings.Hooks
		}
	}
	t.Fatalf("no settings in composed command %q", argv)
	return nil
}
