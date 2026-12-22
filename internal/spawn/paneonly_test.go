package spawn

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/testsupport/droidfix"
)

func TestPaneOnlyCompositionAndPreTrust(t *testing.T) {
	for _, agent := range []string{"droid", "opencode"} {
		t.Run(agent, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", "supervisor")
			cfg := config.Default()
			cfg.Defaults.RelayMode = "on"
			cfg.Defaults.InjectHelpHook = true
			cfg.Experimental.Droid = true
			cfg.Experimental.OpenCode = true
			t.Setenv("OPENROUTER_API_KEY", "synthetic-composition-key")
			cfg.Launch.DroidPath = "/opt/my tools/droid"
			cfg.Launch.OpenCodePath = "/opt/my tools/opencode"
			args := []string{"--model", "ordinary-custom-model"}
			if agent == "opencode" {
				args[1] = "openrouter/provider/model"
			}
			for _, off := range []bool{false, true} {
				cfg.Defaults.DisableAskUser = off
				caller := map[string]string{"OPENCODE_DISABLE_AUTOUPDATE": "0", "CALLER_TAG": "kept"}
				if agent == "opencode" && off {
					caller["PATH"], caller["LD_GUARD_TEST"] = "/invented/caller/bin", "ordinary-loader-value"
				}
				r, err := Resolve(SpawnParams{Agent: agent, CWD: home, AgentArgs: args, NoPreTrust: off, ExtraEnv: caller}, cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := Validate(&r); err != nil {
					t.Fatal(err)
				}
				if _, err := ApplyDefaults(&r, cfg, nil); err != nil {
					t.Fatal(err)
				}
				r.LaunchStoreID, r.LaunchToken = "store", "token"
				guard := droidfix.NewGuard(t)
				cfg.Launch.DroidSecretPathsFile = guard.List
				t.Cleanup(SetDroidGuardProgramForTest(func() (string, error) { return guard.Path, nil }))
				if agent == "droid" {
					for _, settings := range []droidSettings{r.droidSettings, {model: "claude-opus-5-5", effort: "max", autonomyLevel: "high"}} {
						unchecked := r
						unchecked.droidSettings = settings
						if _, err := ComposeLaunch(unchecked, cfg); !errors.Is(err, ErrLaunchGuardRefused) {
							t.Fatalf("unchecked compose with %+v: %v", settings, err)
						}
					}
				}
				r, err = ResolveDroidGuard(r, cfg)
				if err != nil {
					t.Fatal(err)
				}
				// With no Rule Set configured the Rule Set step reads and runs
				// nothing (droid_path names no program) and changes nothing.
				if checked, err := ResolveDroidRules(r, cfg); err != nil || !reflect.DeepEqual(checked, r) {
					t.Fatalf("Rule Set step with none configured: %+v, %v", checked, err)
				}
				if agent == "droid" {
					// A checked Guard and raw --model must not replace validated settings.
					unvalidated := r
					unvalidated.droidSettings = droidSettings{}
					got, err := ComposeLaunch(unvalidated, cfg)
					if !errors.Is(err, ErrModelMissing) || len(got.Create.Command) != 0 || len(got.Files) != 0 {
						t.Fatalf("compose without validated settings: %v, command=%q files=%v", err, got.Create.Command, got.Files)
					}
				}
				c, err := ComposeLaunch(r, cfg)
				if err != nil {
					t.Fatal(err)
				}
				if agent == "droid" {
					path := filepath.Join(home, ".config", "agent-director", "launch", "store", "token", "droid-settings.json")
					if !reflect.DeepEqual(c.Create.Command, []string{cfg.Launch.DroidPath, "--settings", path}) || !reflect.DeepEqual(c.Files, []LaunchFile{{Path: path, Content: []byte(`{"model":"ordinary-custom-model",` + guardHooksJSON(r.droidGuard.command) + `}`)}}) {
						t.Fatalf("composition: command=%q files=%+v", c.Create.Command, c.Files)
					}
					keys := []string{"FACTORY_API_KEY", "AWS_BEARER_TOKEN_BEDROCK", "FACTORY_HOME_OVERRIDE",
						"FACTORY_RUNTIME_SETTINGS_PATH", "FACTORY_RUNTIME_SETTINGS_SOURCE", "FACTORY_RUNTIME_SETTINGS_SHA256", "FACTORY_RUNTIME_SETTINGS_ORIGIN",
						"FACTORY_ORG_MANAGED_SETTINGS_LOCAL_PATH", "FACTORY_ORG_MANAGED_SETTINGS_URL"}
					// A nil unset list retains the documented legacy exclusion-to-unset alias.
					unsets := c.Create.UnsetEnv
					if unsets == nil {
						unsets = c.Create.ExcludeEnv
					}
					if !slices.Equal(c.Create.ExcludeEnv, keys) || !slices.Equal(unsets, keys) || len(c.Create.ForwardEnv) != 0 {
						t.Fatalf("Droid environment policy: %+v", c.Create)
					}
					if c.Create.Env["PATH"] != os.Getenv("PATH") || c.Create.Env["PATH"] == "" {
						t.Fatal("Droid session did not receive ambient PATH")
					}
					// With a Rule Set, the overlay is {model, permissionRules, hooks}.
					// permissionRules holds the bytes Droid's check received, IDs under this
					// launch's token; the launch runs the program that checked them,
					// and nothing else in the create changes.
					fake := droidfix.New(t, droidfix.Pass)
					ruled := cfg
					ruled.Launch.DroidPath, ruled.Launch.DroidRulesPath = fake.Path, writeRuleSet(t, droidfix.RuleSet("tail"))
					checked, err := ResolveDroidRules(r, ruled)
					if err != nil {
						t.Fatal(err)
					}
					rc, err := ComposeLaunch(checked, ruled)
					if err != nil {
						t.Fatal(err)
					}
					calls := fake.Calls(t)
					input := string(calls[len(calls)-1].Input)
					if input != `{"version":1,"rules":[{"id":"agent-director/token/tail","decision":"allow","match":{"prefix":["tail"]},"tests":{"match":["tail -n 1 x"],"noMatch":["head x"]}}]}` {
						t.Fatalf("checked rules %s", input)
					}
					want := c.Create
					want.Command = []string{fake.Path, "--settings", path}
					if !reflect.DeepEqual(rc.Create, want) || !reflect.DeepEqual(rc.Files, []LaunchFile{{Path: path, Content: []byte(`{"model":"ordinary-custom-model","permissionRules":` + input + `,` + guardHooksJSON(r.droidGuard.command) + `}`)}}) {
						t.Fatalf("composition with a Rule Set: create=%+v files=%+v", rc.Create, rc.Files)
					}
				} else {
					if path, present := c.Create.Env["PATH"]; path != caller["PATH"] || present != off || c.Create.Env["LD_GUARD_TEST"] != caller["LD_GUARD_TEST"] {
						t.Fatal("OpenCode changed caller PATH/loader behavior or adopted ambient PATH")
					}
					if !slices.Equal(c.Create.Command, []string{cfg.Launch.OpenCodePath, "--model", args[1]}) || len(c.Files) != 0 {
						t.Fatalf("composition: command=%q files=%+v", c.Create.Command, c.Files)
					}
					var got, want any
					if err := json.Unmarshal([]byte(c.Create.Env["OPENCODE_CONFIG_CONTENT"]), &got); err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal([]byte(`{"enabled_providers":["openrouter"],"permission":{"edit":"ask","bash":"ask"},"autoupdate":false,"provider":{"openrouter":{"options":{"apiKey":"{env:OPENROUTER_API_KEY}"}}}}`), &want); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(got, want) || c.Create.Env["OPENCODE_DISABLE_AUTOUPDATE"] != "1" {
						t.Fatalf("native configuration: %+v", c.Create.Env)
					}
					if !slices.Equal(c.Create.ExcludeEnv, []string{"OPENROUTER_API_KEY", "OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR", "OPENCODE_CONFIG_CONTENT", "OPENCODE_AUTH_CONTENT", "OPENCODE_PERMISSION"}) || !slices.Equal(c.Create.UnsetEnv, []string{"OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR", "OPENCODE_AUTH_CONTENT", "OPENCODE_PERMISSION"}) || !slices.Equal(c.Create.ForwardEnv, []string{"OPENROUTER_API_KEY"}) {
						t.Fatalf("OpenCode environment policy: %+v", c.Create)
					}
					cfg.Launch.OpenCodePath = ""
					bare, err := ComposeLaunch(r, cfg)
					if err != nil || !slices.Equal(bare.Create.Command, []string{"opencode", "--model", args[1]}) {
						t.Fatalf("default program: %+v, %v", bare, err)
					}
					cfg.Launch.OpenCodePath = "/opt/my tools/opencode"
				}
				if c.Row.Agent != agent || c.Row.ParentID != "supervisor" || c.Row.RelayMode != "off" || !reflect.DeepEqual(c.Row.AgentArgs, args) || c.Create.Env["AGENT_DIRECTOR_AGENT"] != agent || c.Create.OrdinaryInputSafe {
					t.Fatalf("lane identity/settings: %+v", c)
				}
				if !reflect.DeepEqual(c.Row.ExtraEnv, caller) || !reflect.DeepEqual(r.ExtraEnv, caller) || caller["OPENCODE_DISABLE_AUTOUPDATE"] != "0" || c.Create.Env["CALLER_TAG"] != "kept" {
					t.Fatal("composition changed saved/caller environment or lost ordinary input")
				}
				if c.PreTrust != PreTrustSkipped || RunPreTrust(agent, c.PreTrust, home, nil, off, cfg.PreTrust) != PreTrustSkipped {
					t.Fatal("lane pre-trust was not skipped")
				}
				entries, err := os.ReadDir(home)
				if err != nil || len(entries) != 0 {
					t.Fatalf("composition/pre-trust wrote files: %v, %v", entries, err)
				}
			}
		})
	}
}

// b.bhh SR-2.3. Group the 60 published IDs by the accepted subset in
// t1.bhh.pg, artifacts/droid-1.5.0-effort-table.md. Even an empty subset is listed.
func TestDroidEffortTable(t *testing.T) {
	groups := []struct{ efforts, models string }{
		{"", "auto"},
		{"low medium high xhigh max", `claude-fable-5.1 claude-fable-5 claude-opus-5-5 claude-opus-5-5-fast
			claude-opus-5 claude-opus-5-fast claude-opus-4-8 claude-opus-4-8-fast claude-opus-4-7 claude-sonnet-5
			gpt-6-astra gpt-6.1-sol gpt-6.1-sol-ultrafast gpt-6-sol gpt-6-sol-fast gpt-5.6-sol gpt-5.6-sol-fast
			gpt-6-luna gpt-6-luna-fast gpt-5.6-luna gpt-5.6-terra inkling`},
		{"low medium high max", "claude-opus-4-6 claude-sonnet-4-6"},
		{"low medium high", `claude-opus-4-5-20251101 claude-sonnet-4-5-20250929 claude-haiku-4-5-20251001
			gemini-3.1-pro-preview gemini-3.8-flash gemini-3.7-flash gemini-3.6-flash gemini-3.5-flash gemini-3-flash-preview grok-4.5`},
		{"low medium high xhigh", `gpt-5.5 gpt-5.5-fast gpt-5.4 gpt-5.4-fast gpt-5.4-mini gpt-5.4-mini-fast
			gpt-5.3-codex gpt-5.3-codex-fast gpt-5.2 muse-spark-1.2 grok-4.7 grok-4.6`},
		{"medium high xhigh", "gpt-5.5-pro"},
		{"high", "mistral-medium-3.5 nemotron-3-ultra minimax-m3 minimax-m2.7"},
		{"low high max", "glm-5.3-flash glm-5.3 kimi-k3 deepseek-v4.1-flash deepseek-v4-flash-0731 deepseek-v4-pro"},
		{"high max", "glm-5.2"},
		{"low medium xhigh", "qwen3.8-max"},
		{"unlisted", "anthropic-latest-premium claude-opus-* claude-opus-4-20250514 Claude-opus-5-5"},
	}
	if len(droidEfforts) != 60 {
		t.Errorf("Droid 1.5.0 lists 60 models, got %d", len(droidEfforts))
	}
	for _, group := range groups {
		for _, model := range strings.Fields(group.models) {
			t.Run(model, func(t *testing.T) {
				for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
					err := (droidSettings{model: model, effort: effort}).validate(true)
					if slices.Contains(strings.Fields(group.efforts), effort) {
						if err != nil {
							t.Errorf("%s: %v", effort, err)
						}
						continue
					}
					reason := "not_accepted_by_model"
					if group.efforts == "unlisted" {
						reason = "acceptance_unknown"
					}
					var refusal *AgentSettingError
					if !errors.As(err, &refusal) || refusal.Setting != "effort" || refusal.Reason != reason {
						t.Errorf("%s: %v, want effort/%s", effort, err, reason)
					}
				}
			})
		}
	}
}

// guardHooksJSON is the independently specified overlay contract, not its encoder.
func guardHooksJSON(command string) string {
	quoted, _ := json.Marshal(command)
	return `"hooks":{"hooksDisabled":false,"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":` + string(quoted) + `,"timeout":60}]}]}`
}
