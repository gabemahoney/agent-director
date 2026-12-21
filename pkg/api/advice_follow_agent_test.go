package api_test

// advice_follow_agent_test.go follows, literally, the advice the agent
// refusals give (SR-4.4, SR-14.4): trigger the refusal, pin its description,
// do what it says as an automated caller would, and check the promised
// outcome. A supported agent that pass every check both launch
// (SR-5.1, SR-5.5). The refusals
// and their order are covered in spawn_agent_test.go and
// make_template_agent_test.go.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/droidfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// A27: "enable that flag before creating its launch or template".
func TestAdviceFollow_A27_EnablePaneOnlyAgent(t *testing.T) {
	// Serial: it sets HOME for configuration and launch files.
	for _, agent := range []string{"droid", "opencode"} {
		for _, template := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/template=%t", agent, template), func(t *testing.T) {
				e := newSpawnEnv(t)
				t.Setenv("OPENROUTER_API_KEY", "synthetic-advice-key")
				p := api.SpawnParams{Agent: agent, CWD: t.TempDir(), AgentArgs: paneOnlyArgs(agent, "model")}
				call := func(c *api.Client) error {
					if template {
						_, err := c.MakeTemplate(api.MakeTemplateParams{Name: "lane", Agent: agent})
						return err
					}
					_, err := c.Spawn(p)
					return err
				}
				adviceAssertAdvice(t, call(e.c), api.ErrExperimentalAgentDisabled, "enable that flag before creating its launch or template")
				c := agentClientWithConfig(t, e, droidRulesConfig(t, "", "", agent))
				if err := call(c); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// A38: "Fix the setting in the Template." or "Choose a model known to accept the setting or change the Template."
func TestAdviceFollow_A38_DroidSettingRefused(t *testing.T) {
	// Serial: it sets HOME, replaces Guard selection and snapshots the shared trail.
	adviceAssertGoDoc(t, "spawn.go", "Spawn", "For unknown_value, fix the setting in the Template. For not_accepted_by_model or acceptance_unknown, choose a model known to accept the setting or change the Template. An unchanged retry is refused again.")
	adviceAssertGoDoc(t, "make_template.go", "MakeTemplate", "Fix the Template before retrying. An unchanged retry is refused again.")
	for _, fix := range []string{"make-template value", "template value", "call model", "template effort"} {
		t.Run(fix, func(t *testing.T) {
			e := newSpawnEnv(t)
			c := agentClientWithConfig(t, e, droidRulesConfig(t, "", "", "droid"))
			args := []string{"--model", "glm-5.3", "--reasoning-effort", "medium"}
			p := api.SpawnParams{Template: "t", CWD: t.TempDir()}
			reason := "not_accepted_by_model"
			advice := "Choose a model known to accept the setting or change the Template."
			switch fix {
			case "make-template value", "template value":
				args[3] = "High"
				reason = "unknown_value"
				advice = "Fix the setting in the Template."
			case "call model":
				p.AgentArgs = []string{"--model", "PRIVATE_MODEL"}
				reason = "acceptance_unknown"
			}
			save := func() error {
				_, err := c.MakeTemplate(api.MakeTemplateParams{Name: p.Template, Agent: "droid", AgentArgs: args})
				return err
			}
			call := save
			if fix != "make-template value" {
				seedAgentTemplate(t, e, apitest.TemplateFields{Agent: "droid", AgentArgs: args})
				call = func() error { _, err := c.Spawn(p); return err }
			}
			want := droidfix.SettingRefusal{
				Template: args, Call: p.AgentArgs,
				Error: "ErrAgentSettingRefused", Setting: "effort", Reason: reason,
				Description: "effort refused (" + reason + "). " + advice + " Retrying without a change gives the same result.",
			}
			for range 2 {
				err := e.checkCreationWrites(t, call)
				assertSettingRefusal(t, want, err, e.logs.String())
			}
			switch fix {
			case "call model":
				p.AgentArgs[1] = "claude-opus-5-5"
			case "make-template value":
				args[3] = "high"
				if err := save(); err != nil {
					t.Fatalf("corrected make-template: %v", err)
				}
			default:
				args[3] = "high"
				seedAgentTemplate(t, e, apitest.TemplateFields{Agent: "droid", AgentArgs: args})
			}
			res, err := c.Spawn(p)
			if err != nil {
				t.Fatalf("corrected launch: %v", err)
			}
			advRulesLaunched(t, e, res, "droid")
		})
	}
}

// A39: "supply each setting only once" and "use only split --model ID and the Template settings in docs/experimental.md".
func TestAdviceFollow_A39_DroidTemplateForm(t *testing.T) {
	// Serial: it sets HOME, replaces Guard selection and snapshots the shared trail.
	for _, tc := range []struct {
		name, advice string
		args         []string
	}{
		{"duplicate", "supply each setting only once", []string{"--reasoning-effort", "high", "--reasoning-effort", "high"}},
		{"joined", "use only split --model ID and the Template settings in docs/experimental.md", []string{"--reasoning-effort=high"}},
		{"missing", "requires a separate nonempty value that is not an option", []string{"--reasoning-effort"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSpawnEnv(t)
			c := agentClientWithConfig(t, e, droidRulesConfig(t, "", "", "droid"))
			p := api.MakeTemplateParams{Name: "lane", Agent: "droid", AgentArgs: tc.args}
			save := func() error { _, err := c.MakeTemplate(p); return err }
			adviceAssertAdvice(t, e.checkCreationWrites(t, save), spawn.ErrSpawnDeniedFlag, tc.advice)
			p.AgentArgs = []string{"--reasoning-effort", "high"}
			if err := save(); err != nil {
				t.Fatalf("corrected Template: %v", err)
			}
		})
	}
}

// A28: follow each model refusal's instruction to supply one split subscription model.
func TestAdviceFollow_A28_PaneOnlyModelAdvice(t *testing.T) {
	// Serial: it sets HOME for launch files.
	for _, agent := range []string{"droid", "opencode"} {
		type refusal struct {
			name   string
			args   []string
			want   error
			advice string
		}
		cases := []refusal{
			{"missing", nil, api.ErrModelMissing, "supply exactly one explicit subscription model"},
			{"joined", []string{"--model=model"}, spawn.ErrSpawnDeniedFlag, "supply --model and its ID as separate arguments"},
			{"positional", []string{"--model", "model", "task"}, spawn.ErrSpawnDeniedFlag, "remove this argument and any following value; supply only --model ID"},
			{"settings", []string{"--model", "model", "--settings", "/tmp/caller-overlay.json"}, spawn.ErrSpawnDeniedFlag, "remove this argument and any following value; supply only --model ID"},
			{"duplicate", []string{"--model", "model", "--model", "second"}, spawn.ErrSpawnDeniedFlag, "supply exactly one --model ID"},
			{"option value", []string{"--model", "--verbose"}, spawn.ErrSpawnDeniedFlag, "--model requires a nonempty ID that is not an option; supply --model ID"},
			{"custom", []string{"--model", "custom:private"}, spawn.ErrSpawnDeniedFlag, "supply a subscription model ID"},
		}
		if agent == "opencode" {
			cases = []refusal{
				{"missing", nil, api.ErrModelMissing, "supply one explicit model"},
				{"joined", []string{"--model=openrouter/model"}, spawn.ErrSpawnDeniedFlag, "supply only one split --model openrouter/ID"},
				{"missing value", []string{"--model"}, spawn.ErrSpawnDeniedFlag, "requires a following openrouter/ID model value"},
				{"provider", []string{"--model", "other/model"}, spawn.ErrSpawnDeniedFlag, "supply a nonempty openrouter/ID model value"},
			}
		}
		for _, tc := range cases {
			t.Run(agent+"/"+tc.name, func(t *testing.T) {
				e := newSpawnEnv(t)
				t.Setenv("OPENROUTER_API_KEY", "synthetic-advice-key")
				c := agentClientWithConfig(t, e, droidRulesConfig(t, "", "", agent))
				p := api.SpawnParams{Agent: agent, CWD: t.TempDir(), AgentArgs: tc.args}
				err := e.checkCreationWrites(t, func() error {
					_, err := c.Spawn(p)
					return err
				})
				adviceAssertAdvice(t, err, tc.want, tc.advice)
				p.AgentArgs = paneOnlyArgs(agent, "subscription-model")
				if _, err = c.Spawn(p); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// A29: remove an unsupported capability, permission entry or environment key.
func TestAdviceFollow_A29_PaneOnlySettings(t *testing.T) {
	// Serial: it sets HOME for launch files.
	for _, agent := range []string{"droid", "opencode"} {
		key := "FACTORY_RUNTIME_SETTINGS_PATH"
		if agent == "opencode" {
			key = "OPENCODE_PERMISSION"
		}
		type settingsCase struct {
			name, advice string
			want         error
			set, follow  func(*api.SpawnParams)
		}
		cases := []settingsCase{
			{"relay", "omit this capability and supervise the owned pane", api.ErrAgentCapabilityUnsupported, func(p *api.SpawnParams) { p.RelayMode = "on" }, func(p *api.SpawnParams) { p.RelayMode = "" }},
			{"permissions", "remove those entries and handle native permission prompts through the pane", api.ErrPermissionsUnsupported, func(p *api.SpawnParams) { p.Permissions = &api.Permissions{Allow: []string{"Bash"}} }, func(p *api.SpawnParams) { p.Permissions = nil }},
			{"environment", "remove that key from extra_env", spawn.ErrReservedEnvKey, func(p *api.SpawnParams) { p.ExtraEnv = map[string]string{key: "sentinel"} }, func(p *api.SpawnParams) { delete(p.ExtraEnv, key) }},
			{"HOME", "remove that entry and keep the invoking HOME", spawn.ErrReservedEnvKey, func(p *api.SpawnParams) {
				p.ExtraEnv = map[string]string{"HOME": filepath.Join(p.CWD, "wrong-home"), "CALLER_TAG": "kept"}
			}, func(p *api.SpawnParams) { delete(p.ExtraEnv, "HOME") }},
		}
		if agent == "droid" {
			cases = append(cases,
				settingsCase{"PATH", "remove that key from extra_env", spawn.ErrReservedEnvKey, func(p *api.SpawnParams) { p.ExtraEnv = map[string]string{"PATH": ""} }, func(p *api.SpawnParams) { delete(p.ExtraEnv, "PATH") }},
				settingsCase{"loader", "remove that entry from extra_env", spawn.ErrReservedEnvKey, func(p *api.SpawnParams) { p.ExtraEnv = map[string]string{"LD_GUARD_TEST": ""} }, func(p *api.SpawnParams) { delete(p.ExtraEnv, "LD_GUARD_TEST") }})
		}
		for _, tc := range cases {
			t.Run(agent+"/"+tc.name, func(t *testing.T) {
				e := newSpawnEnv(t)
				t.Setenv("OPENROUTER_API_KEY", "synthetic-advice-key")
				c := agentClientWithConfig(t, e, droidRulesConfig(t, "", "", agent))
				p := api.SpawnParams{Agent: agent, CWD: t.TempDir(), AgentArgs: paneOnlyArgs(agent, "model")}
				tc.set(&p)
				err := e.checkCreationWrites(t, func() error {
					_, err := c.Spawn(p)
					return err
				})
				adviceAssertAdvice(t, err, tc.want, tc.advice)
				tc.follow(&p)
				if _, err = c.Spawn(p); err != nil {
					t.Fatal(err)
				}
				if tc.name == "HOME" {
					calls := e.rec.SocketCallsOf(tmux.CallCreate)
					if len(calls) != 1 {
						t.Fatalf("creates = %d; want one accepted launch", len(calls))
					}
					if calls[0].Envs["CALLER_TAG"] != "kept" {
						t.Fatal("correction dropped the caller's ordinary environment entry")
					}
					if os.Getenv("HOME") != e.home || slices.Contains(calls[0].ExcludeEnv, "HOME") || slices.Contains(calls[0].UnsetEnv, "HOME") {
						t.Fatal("correction changed or excluded the invoking HOME")
					}
					if home, present := calls[0].Envs["HOME"]; present && home != e.home {
						t.Fatalf("launch changed HOME to %q", home)
					}
				}
			})
		}
	}
}

// E21: "omit this capability and supervise the owned pane"; manifest says allow_pending.
func TestAdviceFollow_E21_PaneOnlySupervision(t *testing.T) {
	t.Parallel()
	adviceAssertManifest(t, "get", "integration_mode", "Plain send-keys requires allow_pending and returns an empty manual result")
	for _, agent := range []string{"droid", "opencode"} {
		t.Run(agent, func(t *testing.T) {
			e := newKillEnv(t)
			e.rowAgent = agent
			r := e.seedPending(t, pendingFresh, pendingOurs)
			c, _ := e.client(t)
			_, err := c.Pause(context.Background(), api.PauseParams{InstanceID: r.ID})
			adviceAssertAdvice(t, err, api.ErrAgentCapabilityUnsupported, "omit this capability and supervise the owned pane")
			e.rec.SetCapture(r.Socket, r.Spawn.Identity.PaneID, "native prompt")
			pane, err := c.ReadPane(api.ReadPaneParams{InstanceID: r.ID})
			if err != nil {
				t.Fatal(err)
			}
			res, err := c.SendKeys(api.SendKeysParams{InstanceID: r.ID, Text: "answer", AllowPending: true, ExpectPaneSHA256: pane.PaneSHA256})
			if err != nil || jsonOf(t, res) != "{}" {
				t.Fatalf("manual supervision=%+v, %v", res, err)
			}
		})
	}
}

// advAgentFollow is one followed spawn: the agent the advice leads to.
type advAgentFollow struct {
	name  string
	agent string // the agent the followed spawn launches
}

// advAgentFollows are the agents a caller can follow the advice with; Droid
// cases enable its flag before requesting advice.
var advAgentFollows = []advAgentFollow{{"claude", "claude"}, {"codex", "codex"}, {"cursor", "cursor"}, {"droid", "droid"}, {"opencode", "opencode"}}

// advAgentSpawn runs p on env, expecting the followed spawn's outcome for agent: one create launching it and a
// pending row recording it.
func advAgentSpawn(t *testing.T, env spawnEnv, p api.SpawnParams, agent string) {
	t.Helper()
	res, err := env.c.Spawn(p)
	if err != nil {
		t.Fatalf("followed spawn: %v; want it launched", err)
	}
	if agent == "codex" {
		assertCodexLaunch(t, env.rec.SocketCallsOf(tmux.CallCreate), env.dbPath, res.InstanceID, codexProgram)
		return
	}
	if agent == "droid" {
		creates := env.rec.SocketCallsOf(tmux.CallCreate)
		if len(creates) != 1 || len(creates[0].Command) != 3 || creates[0].Command[0] != "droid" || creates[0].Command[1] != "--settings" {
			t.Fatalf("followed Droid advice did not launch its settings overlay: %+v", creates)
		}
	} else if agent == "opencode" {
		creates := env.rec.SocketCallsOf(tmux.CallCreate)
		if len(creates) != 1 || len(creates[0].Command) != 3 || creates[0].Command[0] != "opencode" || creates[0].Command[1] != "--model" {
			t.Fatalf("followed model advice did not launch OpenCode: %+v", creates)
		}
	} else if agent == "cursor" {
		creates := env.rec.SocketCallsOf(tmux.CallCreate)
		if len(creates) != 1 || len(creates[0].Command) < 2 || creates[0].Command[1] != "cursor-host" {
			t.Fatalf("followed Cursor advice did not launch gateway: %+v", creates)
		}
	} else {
		if creates := env.rec.SocketCallsOf(tmux.CallCreate); len(creates) != 1 || creates[0].Command[0] != "claude" {
			t.Errorf("creates = %+v; want one, launching claude", creates)
		}
	}
	if cols, err := apitest.ReadSpawnColumns(env.dbPath, res.InstanceID); err != nil || cols.Agent != agent || cols.State != store.StatePending {
		t.Errorf("row {agent %v, state %v}, %v; want pending, agent %s", cols.Agent, cols.State, err, agent)
	}
}

// TestAdviceFollow_A16_AgentMissingPassAgent: a spawn naming no agent whose template names none is refused;
// passing a listed agent, as the advice says, launches; so does putting the
// agent in the template. Droid is listed only in the enabled cases.
// A16 (SR-4.4): "pass agent claude, codex or cursor (--agent on the CLI), or put agent in the template"
func TestAdviceFollow_A16_AgentMissingPassAgent(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	adviceAssertGoDoc(t, "spawn.go", "Spawn", "ErrAgentMissing: the call gives no Agent and its template names none")
	adviceAssertManifest(t, "spawn", "agent", "claude", "codex")
	adviceAssertGoDoc(t, "../../internal/spawn/errors.go", "ErrAgentMissing", "For a Claude launch, also state delivery as busy_send or typed in the template or on the call.")
	adviceAssertGoDoc(t, "aliases.go", "ErrAgentMissing", "For a Claude launch, also state delivery as busy_send or typed in the template or on the call.")
	for _, f := range advAgentFollows {
		for _, viaTemplate := range []bool{false, true} {
			name := f.name + " passed by the call"
			if viaTemplate {
				name = f.name + " put in the template"
			}
			t.Run(name, func(t *testing.T) {
				env := newSpawnEnv(t)
				p := api.SpawnParams{CWD: t.TempDir(), NoPreTrust: true}
				want := agentMissingText
				if config.IsPaneOnly(f.agent) {
					t.Setenv("OPENROUTER_API_KEY", "synthetic-advice-key")
					env.c = agentClientWithConfig(t, env, droidRulesConfig(t, "", "", f.agent))
					p.AgentArgs, p.RelayMode = paneOnlyArgs(f.agent, "model"), "off"
					want = strings.Replace(want, "claude, codex or cursor", "claude, codex, cursor or "+f.agent, 1)
				}
				if viaTemplate {
					seedAgentTemplate(t, env, apitest.TemplateFields{RelayMode: "on"})
					p.Template = "t"
				}

				_, refused := env.c.Spawn(p)

				adviceAssertAdvice(t, refused, api.ErrAgentMissing, want)
				assertNoTmuxCalls(t, env.rec)
				if viaTemplate {
					seedAgentTemplate(t, env, apitest.TemplateFields{RelayMode: "on", Agent: f.agent, Delivery: ordinaryDelivery(f.agent)})
				} else {
					p.Agent, p.Delivery = f.agent, ordinaryDelivery(f.agent)
				}
				advAgentSpawn(t, env, p, f.agent)
			})
		}
	}
}

// TestAdviceFollow_A17_AgentInvalidNameClaudeOrCodex: an unrecognized agent is
// refused with its value quoted; retrying with a listed agent launches.
// The enabled cases list Droid; the default cases omit it.
// A17 (SR-4.4): "agent \"gemini\" (want claude, codex or cursor)"; Claude correction adds delivery only on the follow.
func TestAdviceFollow_A17_AgentInvalidNameClaudeOrCodex(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	adviceAssertGoDoc(t, "../../internal/spawn/errors.go", "ErrAgentInvalid",
		"When correcting the launch to Claude, also state delivery as busy_send or typed in the template or on the call.")
	adviceAssertGoDoc(t, "aliases.go", "ErrAgentInvalid",
		"When correcting the launch to Claude, also state delivery as busy_send or typed in the template or on the call.")
	for _, bad := range []string{"gemini", "Claude", "CODEX"} {
		for _, f := range advAgentFollows {
			t.Run(bad+" then "+f.name, func(t *testing.T) {
				env := newSpawnEnv(t)
				p := api.SpawnParams{Agent: bad, CWD: t.TempDir(), NoPreTrust: true}
				want := fmt.Sprintf(agentInvalidTextFmt, bad)
				if config.IsPaneOnly(f.agent) {
					t.Setenv("OPENROUTER_API_KEY", "synthetic-advice-key")
					env.c = agentClientWithConfig(t, env, droidRulesConfig(t, "", "", f.agent))
					p.AgentArgs = paneOnlyArgs(f.agent, "model")
					want = strings.Replace(want, "claude, codex or cursor", "claude, codex, cursor or "+f.agent, 1)
				}

				_, refused := env.c.Spawn(p)

				adviceAssertAdvice(t, refused, api.ErrAgentInvalid, want)
				assertNoTmuxCalls(t, env.rec)
				p.Agent, p.Delivery = f.agent, ordinaryDelivery(f.agent)
				advAgentSpawn(t, env, p, f.agent)
			})
		}
	}
}

// TestAdviceFollow_A18_AgentArgsMismatchOwnArgsOrTemplateAgent: a template's agent_args for one agent are not
// inherited by a spawn of the other; each remedy the advice gives works: spawn the template's agent, or pass the
// call's own non-empty agent_args.
// A18 (SR-4.4): "spawn agent claude, or pass this call's own non-empty agent_args, which replace the template's"
func TestAdviceFollow_A18_AgentArgsMismatchOwnArgsOrTemplateAgent(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	adviceAssertGoDoc(t, "spawn.go", "Spawn", "ErrAgentArgsMismatch: the template's agent_args are for another agent")
	adviceAssertGoDoc(t, "../../internal/spawn/errors.go", "ErrAgentArgsMismatch", "For a Claude launch by either recovery route, also state delivery as busy_send or typed in the template or on the call.")
	adviceAssertGoDoc(t, "aliases.go", "ErrAgentArgsMismatch", "For a Claude launch by either recovery route, also state delivery as busy_send or typed in the template or on the call.")
	remedies := []struct {
		name    string
		agent   string // the agent the remedy spawns
		args    []string
		reverse bool
	}{
		{"spawn the template's agent", "claude", nil, false},
		{"the call's own arguments", "codex", []string{"--model", "gpt"}, false},
		{"spawn the Codex Template's agent", "codex", nil, true},
		{"the Claude call's own arguments", "claude", []string{"--model", "opus"}, true},
	}
	for _, r := range remedies {
		t.Run(r.name, func(t *testing.T) {
			env := newSpawnEnv(t)
			templateAgent, callAgent := "claude", "codex"
			if r.reverse {
				templateAgent, callAgent = callAgent, templateAgent
			}
			fields := apitest.TemplateFields{Agent: templateAgent, AgentArgs: []string{"--model", "model"}}
			seedAgentTemplate(t, env, fields)
			p := api.SpawnParams{Agent: callAgent, CWD: t.TempDir(), Template: "t", NoPreTrust: true}

			_, refused := env.c.Spawn(p)

			adviceAssertAdvice(t, refused, api.ErrAgentArgsMismatch, fmt.Sprintf(agentArgsMismatchStart, templateAgent, callAgent, templateAgent))
			assertNoTmuxCalls(t, env.rec)
			p.Agent, p.AgentArgs, p.Delivery = r.agent, r.args, ordinaryDelivery(r.agent)
			advAgentSpawn(t, env, p, r.agent)
		})
	}
}

// TestAdviceFollow_A19_TemplateAgentMissingAddAgentOrDropArgs: a template with agent_args and no agent is
// refused at spawn, whatever agent the call names; adding agent to the template, or removing agent_args, as the
// advice says, lets the spawn through. The enabled Droid case additionally
// preserves raw support even though template-load advice has no loaded config.
// A19 (SR-4.4): "add agent = \"claude\", \"codex\" or \"cursor\", or remove agent_args".
// Claude follows also state delivery in the Template or on the call, as advised.
func TestAdviceFollow_A19_TemplateAgentMissingAddAgentOrDropArgs(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	adviceAssertGoDoc(t, "../../internal/config/templates.go", "ErrTemplateAgentMissing", "For a Claude spawn, state it in the template or on the call.")
	adviceAssertGoDoc(t, "aliases.go", "ErrTemplateAgentMissing", "For a Claude spawn, state it in the template or on the call.")
	broken := apitest.TemplateFields{AgentArgs: []string{"--model", "opus"}}
	fixes := []struct {
		name  string
		agent string
		fixed apitest.TemplateFields
	}{
		{"add claude", "claude", apitest.TemplateFields{Agent: "claude", AgentArgs: broken.AgentArgs}},
		{"add codex", "codex", apitest.TemplateFields{Agent: "codex", AgentArgs: broken.AgentArgs}},
		{"add cursor", "cursor", apitest.TemplateFields{Agent: "cursor", AgentArgs: broken.AgentArgs}},
		{"add droid", "droid", apitest.TemplateFields{Agent: "droid", AgentArgs: broken.AgentArgs}},
		{"add opencode", "opencode", apitest.TemplateFields{Agent: "opencode", AgentArgs: paneOnlyArgs("opencode", "opus")}},
		{"remove agent_args, the call names claude", "claude", apitest.TemplateFields{}},
		{"remove agent_args, the call names codex", "codex", apitest.TemplateFields{}},
		{"remove agent_args, the call names cursor", "cursor", apitest.TemplateFields{}},
	}
	for _, fix := range fixes {
		t.Run(fix.name, func(t *testing.T) {
			env := newSpawnEnv(t)
			brokenForAgent := broken
			if fix.agent == "opencode" {
				brokenForAgent.AgentArgs = paneOnlyArgs(fix.agent, "opus")
			}
			seedAgentTemplate(t, env, brokenForAgent)
			p := api.SpawnParams{Agent: fix.agent, CWD: t.TempDir(), Template: "t", NoPreTrust: true}
			if config.IsPaneOnly(fix.agent) {
				t.Setenv("OPENROUTER_API_KEY", "synthetic-template-advice-key")
				env.c = agentClientWithConfig(t, env, droidRulesConfig(t, "", "", fix.agent))
			}

			_, refused := env.c.Spawn(p)

			adviceAssertAdvice(t, refused, api.ErrTemplateAgentMissing, templateNoAgentText)
			assertNoTmuxCalls(t, env.rec)
			fixed := fix.fixed
			if fix.agent == "claude" {
				if fixed.Agent == "claude" {
					p.Delivery = ptr("busy_send")
				} else {
					fixed.Delivery = ptr("typed")
				}
			}
			seedAgentTemplate(t, env, fixed)
			advAgentSpawn(t, env, p, fix.agent)
		})
	}
}

// TestAdviceFollow_A20_MakeTemplateAgentMissingAddAgentOrDropArgs: make-template with agent_args and no agent is
// refused and writes no templates dir; passing agent claude, codex or cursor, or removing agent_args, as the advice
// says, saves the template. The enabled Droid case preserves raw support;
// package-level missing-agent validation does not load the experimental flag.
// A20 (SR-4.4): "pass agent claude, codex or cursor, or remove agent_args".
// Only a follow that names Claude also states delivery on the call.
func TestAdviceFollow_A20_MakeTemplateAgentMissingAddAgentOrDropArgs(t *testing.T) {
	// Serial: it sets HOME with t.Setenv.
	adviceAssertGoDoc(t, "make_template.go", "MakeTemplate", "ErrTemplateAgentMissing")
	adviceAssertGoDoc(t, "make_template.go", "MakeTemplate", "For a template naming claude, also state delivery as busy_send or typed on the call.")
	adviceAssertGoDoc(t, "../../internal/config/templates.go", "ErrTemplateAgentMissing",
		"For a template naming claude, make-template also needs delivery as busy_send or typed on the call.")
	adviceAssertGoDoc(t, "aliases.go", "ErrTemplateAgentMissing",
		"For a template naming claude, make-template also needs delivery as busy_send or typed on the call.")
	fixes := []struct {
		name string
		fix  func(p *api.MakeTemplateParams)
		want config.TemplateFile
	}{
		{"pass claude", func(p *api.MakeTemplateParams) { p.Agent = "claude" }, config.TemplateFile{Agent: "claude", AgentArgs: []string{"--model", "x"}}},
		{"pass codex", func(p *api.MakeTemplateParams) { p.Agent = "codex" }, config.TemplateFile{Agent: "codex", AgentArgs: []string{"--model", "x"}}},
		{"pass cursor", func(p *api.MakeTemplateParams) { p.Agent = "cursor" }, config.TemplateFile{Agent: "cursor", AgentArgs: []string{"--model", "x"}}},
		{"pass droid", func(p *api.MakeTemplateParams) { p.Agent = "droid" }, config.TemplateFile{Agent: "droid", AgentArgs: []string{"--model", "x"}}},
		{"pass opencode", func(p *api.MakeTemplateParams) { p.Agent = "opencode" }, config.TemplateFile{Agent: "opencode", AgentArgs: paneOnlyArgs("opencode", "x")}},
		{"remove agent_args", func(p *api.MakeTemplateParams) { p.AgentArgs = nil }, config.TemplateFile{}},
	}
	for _, fix := range fixes {
		t.Run(fix.name, func(t *testing.T) {
			home := withTempHome(t)
			p := api.MakeTemplateParams{Name: "adv-agent", AgentArgs: []string{"--model", "x"}}
			if fix.want.Agent == "opencode" {
				p.AgentArgs = paneOnlyArgs(fix.want.Agent, "x")
			}
			if config.IsPaneOnly(fix.want.Agent) {
				writeConfig(t, filepath.Join(adConfigDir(home), "config.toml"), "[experimental]\n"+fix.want.Agent+" = true\n")
			}

			_, refused := api.MakeTemplate(p)

			adviceAssertAdvice(t, refused, api.ErrTemplateAgentMissing, mtAgentMissingTxt)
			if entries := readDirFiles(t, filepath.Join(adConfigDir(home), "templates")); entries != nil {
				t.Errorf("templates dir holds %v after the refusal; want none created", entries)
			}
			fix.fix(&p)
			if p.Agent == "claude" {
				p.Delivery = ptr("busy_send")
			}
			if _, err := api.MakeTemplate(p); err != nil {
				t.Fatalf("followed make-template: %v; want it saved", err)
			}
			got, err := config.LoadTemplate("adv-agent")
			if err != nil || got.Agent != fix.want.Agent || strings.Join(got.AgentArgs, " ") != strings.Join(fix.want.AgentArgs, " ") {
				t.Errorf("LoadTemplate = %+v, %v; want agent %q, args %q", got, err, fix.want.Agent, fix.want.AgentArgs)
			}
		})
	}
}

// TestAdviceFollow_A21_PermissionsUnsupportedDropTheLists: a codex spawn carrying allow, deny or ask entries is
// refused; the same spawn without the lists, as the advice says (the rules and Codex's own controls are the
// operator's, outside any call), launches codex.
// A21 (SR-5.5): "a codex agent takes no allow, deny or ask entries; set permission rules in the rules/ folder of the group's Codex folder and use Codex's own permission controls"
func TestAdviceFollow_A21_PermissionsUnsupportedDropTheLists(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	adviceAssertGoDoc(t, "spawn.go", "Spawn", "ErrPermissionsUnsupported: a codex, cursor or pane-only spawn carries Permissions")
	entry := []string{"Bash(ls)"}
	cases := []struct {
		name string
		p    api.SpawnParams
		tmpl *apitest.TemplateFields
		undo func(t *testing.T, p *api.SpawnParams, env spawnEnv)
	}{
		{"allow on the call", api.SpawnParams{Agent: "codex", Permissions: &api.Permissions{Allow: entry}}, nil,
			func(_ *testing.T, p *api.SpawnParams, _ spawnEnv) { p.Permissions = nil }},
		{"deny on the call", api.SpawnParams{Agent: "codex", Permissions: &api.Permissions{Deny: entry}}, nil,
			func(_ *testing.T, p *api.SpawnParams, _ spawnEnv) { p.Permissions = nil }},
		{"ask on the call", api.SpawnParams{Agent: "codex", Permissions: &api.Permissions{Ask: entry}}, nil,
			func(_ *testing.T, p *api.SpawnParams, _ spawnEnv) { p.Permissions = nil }},
		{"entries in the codex template", api.SpawnParams{}, &apitest.TemplateFields{Agent: "codex", Permissions: &config.TemplatePermissions{Allow: entry}},
			func(t *testing.T, _ *api.SpawnParams, env spawnEnv) {
				seedAgentTemplate(t, env, apitest.TemplateFields{Agent: "codex"})
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newSpawnEnv(t)
			p := tc.p
			p.CWD, p.NoPreTrust = t.TempDir(), true
			if tc.tmpl != nil {
				seedAgentTemplate(t, env, *tc.tmpl)
				p.Template = "t"
			}

			_, refused := env.c.Spawn(p)

			adviceAssertAdvice(t, refused, api.ErrPermissionsUnsupported, permissionsText)
			assertNoTmuxCalls(t, env.rec)
			tc.undo(t, &p, env)
			advAgentSpawn(t, env, p, "codex")
		})
	}
}

// TestAdviceFollow_A22_MakeTemplatePermissionsUnsupportedDropTheLists: make-template of a codex template with
// allow, deny or ask entries is refused and writes no templates dir; without the lists the template saves.
// A22 (SR-5.5): "a codex agent takes no allow, deny or ask entries; ..."
func TestAdviceFollow_A22_MakeTemplatePermissionsUnsupportedDropTheLists(t *testing.T) {
	// Serial: it sets HOME with t.Setenv.
	entry := []string{"Bash(jq)"}
	for name, perms := range map[string]*api.MakeTemplatePermissions{
		"allow": {Allow: entry}, "deny": {Deny: entry}, "ask": {Ask: entry},
	} {
		t.Run(name, func(t *testing.T) {
			home := withTempHome(t)
			p := api.MakeTemplateParams{Name: "adv-perms", Agent: "codex", Permissions: perms}

			_, refused := api.MakeTemplate(p)

			adviceAssertAdvice(t, refused, api.ErrPermissionsUnsupported, permissionsText)
			if entries := readDirFiles(t, filepath.Join(adConfigDir(home), "templates")); entries != nil {
				t.Errorf("templates dir holds %v after the refusal; want none created", entries)
			}
			p.Permissions = nil
			if _, err := api.MakeTemplate(p); err != nil {
				t.Fatalf("followed make-template: %v; want it saved", err)
			}
			if got, err := config.LoadTemplate("adv-perms"); err != nil || got.Agent != "codex" {
				t.Errorf("LoadTemplate = %+v, %v; want a codex template", got, err)
			}
		})
	}
}

// TestAdviceFollow_B13_CodexPendingRowSpawnWithReuse: resume of a pending codex row with no session id is refused
// naming agent codex in its spawn-again step; find-missing past the grace period marks it missing; the spawn
// the advice describes, with the reuse opt-in and agent codex, launches the row's next life as codex.
// B13 (SR-4.4): "... spawn the id again with the reuse opt-in reuse_finished (--reuse-finished on the CLI) and agent codex (--agent codex on the CLI); nothing was written"
func TestAdviceFollow_B13_CodexPendingRowSpawnWithReuse(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	c, _ := e.client(t)
	r := reuseRow{resumeRow: e.seedOnServer(t, killRowSpec{State: store.StatePending, Agent: agentGone, NoSession: true,
		Opts: codexRowOpts(apitest.WithLaunchStartedAt(e.clock.Now().UnixMilli()))}, e.seedRow)}
	id := r.ID
	before := e.columns(t, id)

	_, refused := e.resume(id)

	adviceAssertAdvice(t, refused, api.ErrSpawnNotResumable, advResumeNoSessionAdvice("codex"))
	e.assertRowUnchanged(t, id, before)
	if st := adviceAwaitFinished(t, c, e.clock, id, nil); st != store.StateMissing {
		t.Fatalf("get %s past the pending grace period: state %q; want missing", id, st)
	}
	if row, err := c.Get(id); err != nil || row.SessionID != "" || row.Agent != "codex" {
		t.Fatalf("get %s once missing = session id %q, agent %q, %v; want none, codex", id, row.SessionID, row.Agent, err)
	}
	missing := e.columns(t, id)
	creates := len(e.rec.SocketCallsOf(tmux.CallCreate))

	p := reuseParams(t, r, reuseRequest{})
	p.Agent = "codex"
	p.Delivery = nil
	_, _, err := e.reuse(t, p)

	if err != nil {
		t.Fatalf("the followed spawn: %v; want it launched", err)
	}
	assertCodexLaunch(t, e.rec.SocketCallsOf(tmux.CallCreate)[creates:], e.dbPath, id, codexProgram)
	if cols := e.columns(t, id); cols.LifeNumber != advSpawnNextLife(missing) {
		t.Errorf("life = %v after the followed spawn; want the next life %v", cols.LifeNumber, advSpawnNextLife(missing))
	}
}

// A30: set the key in this process, then reopen the client as a server restart would.
func TestAdviceFollow_A30_HostCredential(t *testing.T) {
	// Serial: it sets HOME and the host credential and observes the shared trail.
	e := newSpawnEnv(t)
	t.Setenv("OPENROUTER_API_KEY", "")
	c := agentClientWithConfig(t, e, "[experimental]\nopencode = true\n")
	p := api.SpawnParams{Agent: "opencode", CWD: t.TempDir(), AgentArgs: paneOnlyArgs("opencode", "model")}
	_, err := c.Spawn(p)
	adviceAssertAdvice(t, err, api.ErrHostCredentialMissing, "set it there, never in extra_env, and restart the MCP server after changing it")
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "synthetic-restarted-key")
	restarted := agentClientWithConfig(t, e, "[experimental]\nopencode = true\n")
	if _, err := restarted.Spawn(p); err != nil {
		t.Fatal(err)
	}
}

// advRulesLaunched fails unless res is a pending Droid row whose one create
// ran program, the program that checked its Rule Set.
func advRulesLaunched(t *testing.T, env spawnEnv, res api.SpawnResult, program string) {
	t.Helper()
	creates := env.rec.SocketCallsOf(tmux.CallCreate)
	if len(creates) != 1 || len(creates[0].Command) != 3 || creates[0].Command[0] != program {
		t.Fatalf("creates = %+v; want one, launching %s with its overlay", creates, program)
	}
	if cols, err := apitest.ReadSpawnColumns(env.dbPath, res.InstanceID); err != nil || cols.Agent != "droid" || cols.State != store.StatePending {
		t.Fatalf("row {agent %v, state %v}, %v; want a pending droid row", cols.Agent, cols.State, err)
	}
}

// A32: "an operator must fix the Rule Set File [launch] droid_rules_path
// names, or the droid program"; without that change the same call gets the
// same refusal and writes no row, session, trust entry or launch file;
// after either fix it launches.
func TestAdviceFollow_A32_DroidRulesOperatorFix(t *testing.T) {
	// Serial: it sets HOME for configuration and launch files.
	for _, fix := range []string{"the Rule Set File", "the droid program"} {
		t.Run(fix, func(t *testing.T) {
			e := newSpawnEnv(t)
			// The launch resolves tmux's per-user socket directory before the Rule Set step.
			if err := os.MkdirAll(filepath.Dir(e.socket), 0700); err != nil {
				t.Fatal(err)
			}
			fake := droidfix.New(t, droidfix.Pass)
			rules, content := filepath.Join(t.TempDir(), "rules.json"), launcherRuleSet("operator-rule")
			if fix == "the droid program" {
				content = droidfix.RuleSet("tail")
				fake.SetMode(t, droidfix.Fail)
			}
			if err := os.WriteFile(rules, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			c := agentClientWithConfig(t, e, droidRulesConfig(t, rules, fake.Path, "droid"))
			p := api.SpawnParams{Agent: "droid", CWD: t.TempDir(), AgentArgs: paneOnlyArgs("droid", "model")}
			var first string
			for try := range 2 {
				err := e.checkCreationWrites(t, func() error {
					_, err := c.Spawn(p)
					return err
				})
				adviceAssertAdvice(t, err, api.ErrPermissionRulesRefused, "an operator must fix the Rule Set File [launch] droid_rules_path names, or the droid program")
				if try == 1 && errText(err) != first {
					t.Fatalf("unchanged retry = %q; want the same refusal %q", errText(err), first)
				}
				first = errText(err)
			}
			if fix == "the Rule Set File" {
				if err := os.WriteFile(rules, []byte(droidfix.RuleSet("tail")), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				fake.SetMode(t, droidfix.Pass)
			}
			res, err := c.Spawn(p)
			if err != nil {
				t.Fatalf("followed spawn: %v; want it launched", err)
			}
			advRulesLaunched(t, e, res, fake.Path)
		})
	}
}

// A33: "delete the agent-director-droid-rules-* directory left in the
// temporary directory"; that directory is there to delete, and once the
// cause is gone the same call launches and leaves nothing behind.
func TestAdviceFollow_A33_DroidRulesLeftCopy(t *testing.T) {
	// Serial: it sets HOME and TMPDIR.
	if os.Geteuid() == 0 {
		t.Skip("root removes a 0500 directory's entries")
	}
	e := newSpawnEnv(t)
	if err := os.MkdirAll(filepath.Dir(e.socket), 0700); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	fake := droidfix.New(t, droidfix.Pass)
	fake.LockCopyDir(t, true)
	rules := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rules, []byte(droidfix.RuleSet("tail")), 0600); err != nil {
		t.Fatal(err)
	}
	c := agentClientWithConfig(t, e, droidRulesConfig(t, rules, fake.Path, "droid"))
	p := api.SpawnParams{Agent: "droid", CWD: t.TempDir(), AgentArgs: paneOnlyArgs("droid", "model")}
	err := e.checkCreationWrites(t, func() error {
		_, err := c.Spawn(p)
		return err
	})
	adviceAssertAdvice(t, err, api.ErrPermissionRulesRefused, "delete the agent-director-droid-rules-* directory left in the temporary directory")
	left, err := filepath.Glob(filepath.Join(tmp, "agent-director-droid-rules-*"))
	if err != nil || len(left) != 1 {
		t.Fatalf("left directories = %q, %v; want the one the refusal names", left, err)
	}
	// The operator deletes it (its owner can restore write permission first).
	if err := os.Chmod(left[0], 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(left[0]); err != nil {
		t.Fatal(err)
	}
	fake.LockCopyDir(t, false)
	res, err := c.Spawn(p)
	if err != nil {
		t.Fatalf("spawn once the copy can be removed: %v; want it launched", err)
	}
	advRulesLaunched(t, e, res, fake.Path)
	if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
		t.Fatalf("temporary directory holds %v, %v; want nothing", entries, err)
	}
}

// A34: "an operator must fix the Path List File named by [launch]
// droid_secret_paths_file or the Guard installation and environment".
func TestAdviceFollow_A34_DroidGuardOperatorFix(t *testing.T) {
	// Serial: it owns HOME and replaces the Guard program selector.
	for _, fix := range []string{"Path List File", "Guard program", "PATH"} {
		t.Run(fix, func(t *testing.T) {
			e := newSpawnEnv(t)
			if err := os.MkdirAll(filepath.Dir(e.socket), 0700); err != nil {
				t.Fatal(err)
			}
			g := passingDroidGuard(t)
			validPath := os.Getenv("PATH")
			if fix == "Path List File" {
				if err := os.WriteFile(g.List, []byte("PRIVATE_ENTRY\n"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if fix == "Guard program" {
				if err := g.Set(droidfix.Pass); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv("PATH", ".:"+validPath)
			}
			c := agentClientWithConfig(t, e, "[experimental]\ndroid = true\n[launch]\n"+g.ConfigLine())
			p := api.SpawnParams{Agent: "droid", CWD: t.TempDir(), AgentArgs: paneOnlyArgs("droid", "model")}
			var previous string
			for i := 0; i < 2; i++ {
				err := e.checkCreationWrites(t, func() error { _, err := c.Spawn(p); return err })
				adviceAssertAdvice(t, err, api.ErrLaunchGuardRefused, "an operator must fix the Path List File named by [launch] droid_secret_paths_file or the Guard installation and environment (see docs/experimental.md#droid-secret-paths)")
				if i > 0 && errText(err) != previous {
					t.Fatal("unchanged condition changed refusal")
				}
				previous = errText(err)
			}
			if fix == "Path List File" {
				if err := os.WriteFile(g.List, []byte("/invented/fixed-vault\n"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if fix == "Guard program" {
				if err := g.Set(droidfix.GuardPass); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv("PATH", validPath)
			}
			res, err := c.Spawn(p)
			if err != nil {
				t.Fatal(err)
			}
			advRulesLaunched(t, e, res, "droid")
		})
	}
}
