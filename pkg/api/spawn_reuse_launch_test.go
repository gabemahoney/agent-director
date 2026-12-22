package api_test

// spawn_reuse_launch_test.go covers reuse's launch after its reset (SR-3.5,
// SR-3.8, SR-10.4, SR-13.2; AC-LKP-17, AC-REUSE-08, AC-REUSE-16): the identity
// write and its guard, the label step, the create argv through test/fake-tmux
// (labels chained, by id for a $ name, a # doubled, equal to a plain spawn's),
// and the longest paths' virtual time; the Droid lane's refusals and
// checked Rule Set on its fresh spawns and reuses; and a Claude fresh spawn's
// and reuse's Delivery Setting: its Launch, Template on record and Agent
// Default gate (b.7ff).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/testsupport/execfix"
	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/launchenv"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/droidfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/faketmuxfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.maz: Template resolution refuses before a finished life is reset or archived.
func TestBmazReuseTemplateRequiredHome(t *testing.T) {
	// Serial: newSpawnEnv and unusableHomeBait change process HOME and cwd.
	for _, home := range []string{"unset", "", "relative-home"} {
		t.Run(home, func(t *testing.T) {
			e := newSpawnEnv(t)
			id, before := seedFinishedRow(t, e.dbPath, store.StateEnded)
			checkFiles := unusableHomeBait(t, home)
			_, err := e.c.Spawn(api.SpawnParams{InstanceID: id, ReuseFinished: true, Template: "home-check",
				Agent: "claude", Delivery: ptr("busy_send"), CWD: t.TempDir(), NoPreTrust: true})
			assertRequiredHomeRefusal(t, err)
			assertRowStateUnchanged(t, e.dbPath, id, before)
			assertNoTmuxCalls(t, e.rec)
			checkFiles()
		})
	}
}

// bmazClaudeVersionProgram reaches native preparation without a provider install.
func bmazClaudeVersionProgram(t *testing.T) string {
	t.Helper()
	program := filepath.Join(t.TempDir(), "claude")
	writeErr := execfix.WriteFile(program, []byte("#!/bin/sh\n[ \"$1\" = --version ] || exit 91\nprintf '%s\\n' '2.1.280 (Claude Code)'\n"), 0700)
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	return program
}

// b.maz: typed Claude reaches native preparation after insert/reset when help
// injection is off; its local HOME refusal must not turn into a tmux failure.
func TestBmazNativePreparationRequiredHome(t *testing.T) {
	// Serial: the fixture and unusableHomeBait change process HOME and cwd.
	for _, home := range []string{"unset", "", "relative-home"} {
		for _, operation := range []string{"fresh", "reuse"} {
			t.Run(home+"/"+operation, func(t *testing.T) {
				withTempHome(t)
				e := newReuseEnv(t)
				program := bmazClaudeVersionProgram(t)
				c, logs := e.configClient(t, "[defaults]\ninject_help_hook = false\n[launch]\nclaude_path = "+strconv.Quote(program)+"\n")
				p := api.SpawnParams{Agent: "claude", InstanceID: "home-" + uuid.NewString()[:8], CWD: t.TempDir(), NoPreTrust: true}
				var before apitest.SpawnColumns
				var history []apitest.HistoryEntry
				if operation == "reuse" {
					r := e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour})
					p = reuseParams(t, r, reuseRequest{NoPreTrust: true})
					before, history = e.columns(t, r.ID), rrHistory(t, e, r.ID)
				}
				p.Delivery = ptr("typed")
				checkFiles := unusableHomeBait(t, home)
				_, err := c.Spawn(p)
				assertRequiredHomeRefusal(t, err)
				if err != nil && strings.Contains(err.Error()+logs.String(), "relative-home") {
					t.Errorf("native refusal exposed private HOME: %v / %s", err, logs)
				}
				if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
					t.Error("native HOME refusal attempted tmux create")
				}
				if operation == "fresh" {
					if got := e.columns(t, p.InstanceID); got.State != store.StatePending || got.LaunchOwnerPID != nil || got.LaunchOwnerStarttime != nil || got.LaunchOwnerPIDNS != nil {
						t.Errorf("late refusal must leave pending row and release owner: %+v", got)
					}
				} else {
					want := before
					want.LaunchStartedAt, want.RowVersion = nil, before.RowVersion.(int64)+2
					e.assertRowUnchanged(t, p.InstanceID, want)
					if got := rrHistory(t, e, p.InstanceID); len(got) != len(history)+1 {
						t.Errorf("reuse history = %+v; want prior history plus reset archive", got)
					}
					restored := pendTrail(t, "ad.spawn.reuse_restored", p.InstanceID)
					if len(restored) != 1 || restored[0]["applied"] != true || restored[0]["launch_error"] != "ErrStoreOpen" || restored[0]["restore_error"] != nil || restored[0]["source"] != "ad_spawn" {
						t.Errorf("reuse HOME restore audit = %v; want one applied ErrStoreOpen restore without restore error", restored)
					}
				}
				checkFiles()
			})
		}
	}
}

// b.e37: exercise the three real launch paths with resolved/template-folded
// arguments. A failed observation is still final, including for native input.
// b.xdb: version mismatch/failure must still prepare and project readiness.
func TestCodexReadinessLaunchClassification(t *testing.T) {
	// Serial: each launch owns HOME and conflicting process/launch PATH values.
	for _, origin := range []string{"fresh", "codex", "claude"} {
		for _, tc := range []struct {
			name, output, status, want string
			args                       []string
			template, path, timeout    bool
		}{
			{name: "configured", output: "codex-cli 0.166.0", want: "watched"},
			{name: "launch PATH", output: "codex-cli 0.166.0", want: "watched", path: true},
			{name: "template option value", output: "codex-cli 0.166.0", want: "watched", args: []string{"--profile", "offline"}, template: true},
			{name: "template prompt", output: "codex-cli 0.166.0", want: "absent", args: []string{"explain this"}, template: true},
			{name: "option shaped prompt", output: "codex-cli 0.166.0", want: "absent", args: []string{"--", "--model", "prompt"}},
			{name: "current version", output: "codex-cli 0.179.0", want: "watched"},
			{name: "future version", output: "codex-cli 9.999.0", want: "watched"},
			{name: "failed", output: "codex-cli 0.166.0", status: "1", want: "watched"},
			{name: "timeout", want: "watched", timeout: true},
			{name: "native", output: "codex-cli 0.159.2", want: "watched"},
		} {
			t.Run(origin+"/"+tc.name, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				e := newReuseEnv(t)
				program, count := codexReadinessCountingWrapper(t)
				env := map[string]string{"PROBE_COUNT": count, "AD_CODEX_VERSION": tc.output, "AD_CODEX_VERSION_EXIT": "0", "RUST_LOG": "caller=warn"}
				if tc.status != "" {
					env["AD_CODEX_VERSION_EXIT"] = tc.status
				}
				var fault *droidfix.Program
				if tc.timeout {
					fault = droidfix.New(t, droidfix.Hang)
					program = fault.Path
				}
				// A different executable wins the caller's PATH; per-launch PATH
				// or configured codex_path must select the one actually observed.
				decoy := filepath.Dir(codexReadinessStandIn(t)) + ":/usr/bin:/bin"
				t.Setenv("PATH", decoy)
				env["PATH"] = decoy
				body := "[launch]\ncodex_path = " + strconv.Quote(program) + "\n"
				if tc.path {
					body = ""
					env["PATH"] = filepath.Dir(program) + ":/usr/bin:/bin"
				}
				c, _ := e.configClient(t, body)
				p := api.SpawnParams{Agent: "codex", InstanceID: "readiness-" + uuid.NewString()[:8], CWD: t.TempDir(), AgentArgs: tc.args, ExtraEnv: env}
				if origin != "fresh" {
					r := e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour, Opts: agentRowOpts(origin)})
					p = reuseParams(t, r, reuseRequest{Args: tc.args, Env: env})
					p.Agent = "codex"
					p.Delivery = nil
				}
				if tc.template {
					if _, err := apitest.SeedTemplate(mustTemplatesDir(t), "readiness", apitest.TemplateBody(apitest.TemplateFields{Agent: "codex", AgentArgs: tc.args})); err != nil {
						t.Fatal(err)
					}
					p.Template, p.AgentArgs = "readiness", nil
				}
				if tc.name == "template option value" && (inputdelivery.SafeArgs(tc.args) || len(spawn.ReadCodexArgs(tc.args).Positionals) != 0) {
					t.Fatal("case must distinguish readiness arguments from native SafeArgs")
				}
				started := time.Now()
				if _, err := c.Spawn(p); err != nil {
					t.Fatal(err)
				}
				if tc.timeout && time.Since(started) > 4*time.Second {
					t.Fatal("version observation exceeded its bounded deadline")
				}
				creates := e.rec.SocketCallsOf(tmux.CallCreate)
				launch := assertCodexLaunch(t, creates, e.dbPath, p.InstanceID, program)
				dir := assertReadiness(t, e.storeID, creates[0].Token, tc.want)
				if fault != nil {
					calls := fault.Calls(t)
					if len(calls) != 1 || !slices.Equal(calls[0].Args, []string{"--version"}) {
						t.Fatalf("failed observation reprobed: %+v", calls)
					}
				} else {
					data, err := os.ReadFile(count)
					if tc.want == "absent" {
						if !os.IsNotExist(err) {
							t.Fatalf("startup prompt probed version: %q, %v", data, err)
						}
					} else if err != nil || string(data) != "probe\n" {
						t.Fatalf("version observation count: %q, %v; want one probe", data, err)
					}
				}
				logDir, keymap, vim := "", false, true
				for _, item := range launch.Items {
					if o := item.Override; o != nil && !item.AfterDashDash {
						switch o.Key {
						case "log_dir":
							logDir, _ = o.Value.(string)
						case "tui.keymap":
							keymap = o.Value != nil && o.ParseErr == nil
						case "tui.vim_mode_default":
							vim, _ = o.Value.(bool)
						}
					}
				}
				wantLog, wantRust := "", "caller=warn"
				if tc.want == "watched" {
					wantLog, wantRust = filepath.Join(dir, "codex-log"), "caller=warn,codex_tui::app::startup=info"
				}
				native, err := e.st.ReadInputLaunch(context.Background(), creates[0].Token)
				if err != nil {
					t.Fatal(err)
				}
				if tc.name == "native" {
					// b.xdb/R2-1: readiness follows the existing native evidence path.
					wantLog = filepath.Join(os.Getenv("HOME"), ".config", "agent-director", "input", e.storeID, creates[0].Token)
					if native == nil || native.Capability.Version != "0.159.2" || native.EvidenceDir != wantLog || !native.Capability.KeymapPinned || !native.Capability.Safe || !keymap || vim {
						t.Fatalf("native configuration lost: %+v, keymap=%v vim=%v", native, keymap, vim)
					}
				} else if native != nil {
					t.Fatalf("readiness gained native authority: %+v", native)
				}
				if logDir != wantLog || creates[0].Envs["RUST_LOG"] != wantRust {
					t.Fatalf("launch log_dir=%q RUST_LOG=%q; want %q, %q", logDir, creates[0].Envs["RUST_LOG"], wantLog, wantRust)
				}
				if tc.want == "watched" {
					assertCodexReadinessTransition(t, e.st, e.pc, e.clock.Now, p.InstanceID, dir)
				}
				if tc.name == "native" {
					assertNativeBaseReaderAndInput(t, e, p.InstanceID, creates[0].Token)
				}
			})
		}
	}
}

func TestCodexReadinessEnvironmentAcrossReuse(t *testing.T) {
	// Serial: it owns HOME, inherited RUST_LOG, templates and the fixture lifecycle.
	for _, kind := range []string{"absent", "empty", "template"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("RUST_LOG", "ambient=trace")
			e := newReuseEnv(t)
			c, _ := e.paneOnlyClient(t, "codex")
			caller := map[string]string{"KEEP": "caller"}
			if kind == "empty" {
				caller["RUST_LOG"] = ""
			}
			before := maps.Clone(caller)
			p := api.SpawnParams{Agent: "codex", InstanceID: "env-" + uuid.NewString()[:8], CWD: t.TempDir(), ExtraEnv: caller}
			want := maps.Clone(caller)
			templatePath, templateBody := "", ""
			if kind == "template" {
				templateBody = apitest.TemplateBody(apitest.TemplateFields{Agent: "codex", ExtraEnv: map[string]string{"RUST_LOG": "warn,other=debug", "KEEP": "template"}})
				var err error
				templatePath, err = apitest.SeedTemplate(mustTemplatesDir(t), "environment", templateBody)
				if err != nil {
					t.Fatal(err)
				}
				p.Template, want["RUST_LOG"] = "environment", "warn,other=debug"
			}
			var prior string
			for i := 0; i < 3; i++ {
				if _, err := c.Spawn(p); err != nil {
					t.Fatal(err)
				}
				row, err := e.st.GetSpawn(p.InstanceID)
				if err != nil {
					t.Fatal(err)
				}
				if !maps.Equal(row.ExtraEnv, want) || !maps.Equal(caller, before) {
					t.Fatalf("saved/caller intent mutated: row=%v caller=%v want=%v", row.ExtraEnv, caller, want)
				}
				creates := e.rec.SocketCallsOf(tmux.CallCreate)
				if len(creates) != i+1 {
					t.Fatalf("creates=%d", len(creates))
				}
				got, exists := creates[i].Envs["RUST_LOG"]
				base, explicit := want["RUST_LOG"]
				if explicit {
					if base != "" {
						base += ","
					}
					base += "codex_tui::app::startup=info"
				}
				if exists != explicit || got != base {
					t.Fatalf("RUST_LOG=%q,%v; want %q,%v", got, exists, base, explicit)
				}
				dir := assertReadiness(t, e.storeID, row.Identity.Token, "watched")
				for _, item := range codexfix.Split(t, creates[i].Command).Items {
					if o := item.Override; o != nil && o.PathIs("log_dir") && o.Value != filepath.Join(dir, "codex-log") {
						t.Fatalf("reuse kept a previous log_dir: %+v", o)
					}
				}
				if prior != "" {
					if prior == row.Identity.Token {
						t.Fatal("reuse kept its token")
					}
					assertReadiness(t, e.storeID, prior, "absent")
				}
				prior = row.Identity.Token
				if templatePath != "" {
					data, err := os.ReadFile(templatePath)
					if err != nil || string(data) != templateBody {
						t.Fatalf("template mutated: %q, %v", data, err)
					}
				}
				if i < 2 {
					rlfNeverReported(t, e, row.InstanceID)
					p.ReuseFinished, p.ExtraEnv = true, maps.Clone(row.ExtraEnv)
				}
			}
		})
	}
}

// TestPaneOnlyReuseValidationWritesNothing: each request refusal of a lane
// reuse, from the call or an inherited template (SR-1.4's --settings and
// permission entries included), comes before the Rule Set step, so a missing
// Rule Set File never answers instead, and writes nothing.
func TestPaneOnlyReuseValidationWritesNothing(t *testing.T) {
	// Serial: refusal snapshots check the shared trail and temporary HOME.
	for _, agent := range []string{"droid", "opencode"} {
		type refusal struct{ name, want, key string }
		cases := []refusal{
			{"custom model", "ErrSpawnDeniedFlag", ""},
			{"settings", "ErrSpawnDeniedFlag", ""},
			{"inherited settings", "ErrSpawnDeniedFlag", ""},
			{"inherited permissions", "ErrPermissionsUnsupported", ""},
			{"relay", "ErrAgentCapabilityUnsupported", ""},
		}
		keys := []string{"AWS_BEARER_TOKEN_BEDROCK", "HOME",
			"FACTORY_RUNTIME_SETTINGS_PATH", "FACTORY_RUNTIME_SETTINGS_SOURCE", "FACTORY_RUNTIME_SETTINGS_SHA256", "FACTORY_RUNTIME_SETTINGS_ORIGIN",
			"FACTORY_ORG_MANAGED_SETTINGS_LOCAL_PATH", "FACTORY_ORG_MANAGED_SETTINGS_URL", "PATH", "LD_GUARD_TEST"}
		if agent == "opencode" {
			keys = []string{"OPENROUTER_API_KEY", "OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR", "OPENCODE_CONFIG_CONTENT", "OPENCODE_AUTH_CONTENT", "OPENCODE_PERMISSION"}
		}
		for _, key := range keys {
			cases = append(cases, refusal{"inherited environment", "ErrReservedEnvKey", key})
		}
		if agent == "droid" {
			cases = append(cases,
				refusal{"direct environment", "ErrReservedEnvKey", "FACTORY_RUNTIME_SETTINGS_PATH"},
				refusal{"direct environment", "ErrReservedEnvKey", "FACTORY_RUNTIME_SETTINGS_SOURCE"},
				refusal{"direct environment", "ErrReservedEnvKey", "FACTORY_RUNTIME_SETTINGS_SHA256"},
				refusal{"direct environment", "ErrReservedEnvKey", "FACTORY_RUNTIME_SETTINGS_ORIGIN"},
				refusal{"direct environment", "ErrReservedEnvKey", "PATH"},
				refusal{"direct environment", "ErrReservedEnvKey", "LD_GUARD_TEST"},
				refusal{"generic environment", "ErrReservedEnvKey", "PATH"})
		}
		for _, tc := range cases {
			t.Run(agent+"/"+tc.name+"/"+tc.key, func(t *testing.T) {
				home := withTempHome(t)
				e := newKillEnv(t)
				r := e.seedReusable(t, agentGone, reuseRowSpec{Opts: []apitest.SpawnOption{apitest.WithAgent(agent)}})
				seedLaneOverlay(t, e.storeID, r.Token)
				c, logs := e.configClient(t, droidRulesConfig(t, filepath.Join(t.TempDir(), "missing-rules.json"), "", agent))
				t.Cleanup(spawn.SetDroidGuardProgramForTest(func() (string, error) { return "", errors.New("validation must precede Guard selection") }))
				p := api.SpawnParams{Agent: agent, CWD: r.CWD, InstanceID: r.ID, ReuseFinished: true, AgentArgs: paneOnlyArgs(agent, "model")}
				settings := append(paneOnlyArgs(agent, "model"), "--settings", "private-lane-sentinel")
				var tmpl *apitest.TemplateFields
				switch tc.name {
				case "custom model":
					p.AgentArgs = []string{"--model", "custom:private-lane-sentinel"}
				case "settings":
					p.AgentArgs = settings
				case "relay":
					p.RelayMode = "on"
				case "inherited environment":
					tmpl = &apitest.TemplateFields{Agent: agent, ExtraEnv: map[string]string{tc.key: "private-lane-sentinel"}}
					p.Agent = "" // The effective agent must come from the template.
				case "direct environment":
					p.ExtraEnv = map[string]string{tc.key: ""}
				case "generic environment":
					tmpl = &apitest.TemplateFields{ExtraEnv: map[string]string{tc.key: ""}}
				case "inherited settings":
					p.AgentArgs, tmpl = nil, &apitest.TemplateFields{Agent: agent, AgentArgs: settings}
				case "inherited permissions":
					tmpl = &apitest.TemplateFields{Agent: agent, Permissions: &config.TemplatePermissions{Ask: []string{"Bash(private-lane-sentinel)"}}}
				}
				if tmpl != nil {
					p.Template = "lane"
					if _, err := apitest.SeedTemplate(filepath.Join(adConfigDir(home), "templates"), p.Template, apitest.TemplateBody(*tmpl)); err != nil {
						t.Fatal(err)
					}
				}
				err := e.checkReuseValidationWrites(t, c, r, p)
				assertOneName(t, err, tc.want)
				if api.ErrDetails(err) != nil || strings.Contains(errText(err)+logs.String(), "private-lane-sentinel") {
					t.Errorf("unexpected details or rejected value: %v, %+v", err, api.ErrDetails(err))
				}
			})
		}
	}
}

func (e *killEnv) checkReuseValidationWrites(t *testing.T, c *api.Client, r reuseRow, p api.SpawnParams) error {
	t.Helper()
	dir := adConfigDir(os.Getenv("HOME"))
	roots := []string{filepath.Join(dir, "launch"), filepath.Join(dir, "templates"), filepath.Join(os.Getenv("HOME"), ".claude.json"), filepath.Join(os.Getenv("HOME"), ".factory")}
	files, before := snapshotTrees(t, roots), e.snapshotReuse(t, r)
	_, err := c.Spawn(p)
	e.assertWroteNothing(t, before)
	assertNoTmuxCalls(t, e.rec)
	if len(readAPITrailLines(t)) != before.mark {
		t.Error("validation refusal wrote trail")
	}
	if diff := files.diff(snapshotTrees(t, roots)); len(diff) != 0 {
		t.Errorf("refusal changed launch/template files: %v", diff)
	}
	return err
}

// b.bhh SR-2.4. Both sources must be checked before selecting the Guard or
// reading the missing Rule Set, including a hand edit hidden by a model override.
func TestDroidSettingRefusalsWriteNothing(t *testing.T) {
	// Serial: it sets HOME, replaces Guard selection and checks the shared trail.
	for _, tc := range droidfix.SettingRefusals() {
		for _, mode := range []string{"spawn", "reuse"} {
			t.Run(mode+"/"+tc.Name, func(t *testing.T) {
				fake := droidfix.New(t, droidfix.Pass)
				cfg := droidRulesConfig(t, filepath.Join(t.TempDir(), "missing.json"), fake.Path, "droid", "opencode")
				selected := false
				t.Cleanup(spawn.SetDroidGuardProgramForTest(func() (string, error) {
					selected = true
					return "", errors.New("PRIVATE_SELECTION")
				}))
				p := api.SpawnParams{Agent: tc.Agent, CWD: t.TempDir(), AgentArgs: tc.Call}
				seed := func() {
					if tc.Template != nil {
						p.Template, p.Agent = "lane", ""
						fields := apitest.TemplateFields{Agent: tc.Agent, AgentArgs: tc.Template, ExtraEnv: map[string]string{"CALLER_TAG": "PRIVATE_TEMPLATE"}}
						if _, err := apitest.SeedTemplate(mustTemplatesDir(t), p.Template, apitest.TemplateBody(fields)); err != nil {
							t.Fatal(err)
						}
					}
				}
				if mode == "spawn" {
					e := newSpawnEnv(t)
					c := agentClientWithConfig(t, e, cfg)
					seed()
					err := e.checkCreationWrites(t, func() error { _, err := c.Spawn(p); return err })
					assertSettingRefusal(t, tc, err, e.logs.String())
				} else {
					withTempHome(t)
					e := newKillEnv(t)
					old := e.seedReusable(t, agentGone, reuseRowSpec{Opts: []apitest.SpawnOption{apitest.WithAgent(tc.Agent)}})
					seedLaneOverlay(t, e.storeID, old.Token)
					c, logs := e.configClient(t, cfg)
					seed()
					p.InstanceID, p.ReuseFinished, p.ExtraEnv = old.ID, true, old.Trust.extraEnv()
					err := e.checkReuseValidationWrites(t, c, old, p)
					assertSettingRefusal(t, tc, err, logs.String())
				}
				if selected || len(fake.Calls(t)) != 0 {
					t.Fatal("validation reached Guard selection or the Rule Set checker")
				}
			})
		}
	}
}

// droidRulesRefusalEnd closes every ErrPermissionRulesRefused description.
const droidRulesRefusalEnd = "; an operator must fix the Rule Set File [launch] droid_rules_path names, or the droid program (see docs/experimental.md#droid-rules); no row, session, trust entry or launch file was written and nothing was launched"

// launcherRuleSet is a Rule Set File agent-director refuses at rules[1], an
// allow rule for a versioned interpreter, holding sentinel as its id, test
// and reason.
func launcherRuleSet(sentinel string) string {
	return `{"version":1,"rules":[{"id":"tail","decision":"allow","match":{"prefix":["tail"]},"tests":{"match":["tail x"],"noMatch":["head x"]}},` +
		`{"id":"` + sentinel + `","decision":"allow","match":{"prefix":["/usr/bin/python3.11"]},"tests":{"match":["` + sentinel + `"],"noMatch":["x"]},"reason":"` + sentinel + `"}]}`
}

// TestDroidRulesRefusalWritesNothing (SR-2.1, SR-2.5): a Rule Set refused by
// agent-director's own check or by Droid's refuses a fresh Droid spawn and a
// finished-ID reuse with ErrPermissionRulesRefused before any launch-resource
// write: no row or reset, launch file, trust entry or session. The shared tmux
// socket directory is outside this guarantee. It also checks no trail record
// (reuse's lookup read aside); the reused row's history, requests and old
// overlay stay; and neither the error nor the log holds the rules or Droid's output.
func TestDroidRulesRefusalWritesNothing(t *testing.T) {
	// Serial: it sets HOME and checks every record written to the shared trail since its mark.
	const sentinel = "private-rules-sentinel"
	for _, operation := range []string{"spawn", "reuse"} {
		for _, failure := range []string{"own check", "Droid's check"} {
			t.Run(operation+"/"+failure, func(t *testing.T) {
				fake := droidfix.New(t, droidfix.Pass)
				rules, kind, calls := launcherRuleSet(sentinel), "rules[1] is an allow rule whose program is not tail, head or an absolute path to a program other than a shell, interpreter or command runner", 0
				if failure == "Droid's check" {
					fake.SetMode(t, droidfix.Fail)
					rules, kind, calls = droidfix.RuleSet(sentinel), "Droid's rules check failed with a nonzero exit status (a rule is invalid or one of its tests fails)", 1
				}
				rulesPath := filepath.Join(t.TempDir(), "rules.json")
				if err := os.WriteFile(rulesPath, []byte(rules), 0600); err != nil {
					t.Fatal(err)
				}
				body := droidRulesConfig(t, rulesPath, fake.Path, "droid")
				var err error
				if operation == "spawn" {
					e := newSpawnEnv(t)
					// The launch resolves tmux's per-user socket directory before the
					// Rule Set step; as after any earlier launch, it already exists.
					if err := os.MkdirAll(filepath.Dir(e.socket), 0700); err != nil {
						t.Fatal(err)
					}
					c := agentClientWithConfig(t, e, body)
					err = e.checkCreationWrites(t, func() error {
						_, err := c.Spawn(api.SpawnParams{Agent: "droid", CWD: t.TempDir(), AgentArgs: paneOnlyArgs("droid", "model")})
						return err
					})
				} else {
					home := withTempHome(t)
					e := newKillEnv(t)
					r := e.seedReusable(t, agentGone, reuseRowSpec{Opts: []apitest.SpawnOption{apitest.WithAgent("droid")}})
					old := seedLaneOverlay(t, e.storeID, r.Token)
					c, logs := e.configClient(t, body)
					p := reuseParams(t, r, reuseRequest{Args: paneOnlyArgs("droid", "model")})
					p.Agent = "droid"
					p.Delivery = ordinaryDelivery(p.Agent)
					roots := []string{filepath.Join(adConfigDir(home), "launch"), filepath.Join(adConfigDir(home), "templates")}
					files, before := snapshotTrees(t, roots), e.snapshotReuse(t, r)
					_, err = c.Spawn(p)
					e.assertWroteNothing(t, before)
					if diff := files.diff(snapshotTrees(t, roots)); len(diff) != 0 {
						t.Errorf("refusal changed launch/template files: %v", diff)
					}
					assertLaneOverlay(t, old, true)
					if strings.Contains(logs.String(), sentinel) || strings.Contains(logs.String(), droidfix.FailOutput) {
						t.Errorf("log holds the rules or Droid's output: %q", logs.String())
					}
				}
				assertOneName(t, err, "ErrPermissionRulesRefused")
				if want := "ErrPermissionRulesRefused: Droid Rule Set refused: " + kind + droidRulesRefusalEnd; errText(err) != want {
					t.Errorf("refusal = %q\nwant %q", errText(err), want)
				}
				if n := len(fake.Calls(t)); n != calls {
					t.Errorf("Droid's check ran %d times; want %d", n, calls)
				}
			})
		}
	}
}

// TestDroidRulesReadAtEachLaunch (SR-1.2 as MI decision PM-1 reads it,
// SR-2.4, SR-3.2): one long-lived Client reads the Rule Set File afresh at
// each Droid launch. A fresh spawn and a finished-ID reuse each run the
// checked program with an overlay holding byte for byte what Droid's check
// received, its IDs under that launch's own token; a change to the file
// after the check has read it does not reach that launch.
func TestDroidRulesReadAtEachLaunch(t *testing.T) {
	// Serial: it sets HOME with t.Setenv.
	withTempHome(t)
	e := newKillEnv(t)
	fake := droidfix.New(t, droidfix.Pass)
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	writeRules := func(content string) {
		t.Helper()
		if err := os.WriteFile(rulesPath, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c, _ := e.configClient(t, droidRulesConfig(t, rulesPath, fake.Path, "droid"))
	tokens := map[string]bool{}
	// launched checks launch n of row id, whose operator rule id is operatorID.
	launched := func(id string, n int, operatorID string) {
		t.Helper()
		token, _ := e.columns(t, id).LaunchToken.(string)
		calls, creates := fake.CallsFrom(t, n), e.rec.SocketCallsOf(tmux.CallCreate)
		if len(calls) != 1 || len(creates) != n+1 {
			t.Fatalf("launch %d: %d new checks, %d total creates", n, len(calls), len(creates))
		}
		command := creates[n].Command
		if len(command) != 3 || command[0] != fake.Path || command[1] != "--settings" {
			t.Fatalf("launch %d command %q; want the checked program with its overlay", n, command)
		}
		overlay, err := os.ReadFile(command[2])
		if err != nil {
			t.Fatal(err)
		}
		wantRules := droidfix.RuleSet("agent-director/" + token + "/" + operatorID)
		if input := string(calls[0].Input); input != wantRules || tokens[token] {
			t.Fatalf("launch %d checked %s; want %s under a fresh token", n, input, wantRules)
		}
		assertDroidOverlay(t, overlay, "model", "", "", wantRules)
		tokens[token] = true
	}

	writeRules(droidfix.RuleSet("first"))
	p := api.SpawnParams{Agent: "droid", CWD: t.TempDir(), AgentArgs: paneOnlyArgs("droid", "model")}
	res, err := c.Spawn(p)
	if err != nil {
		t.Fatal(err)
	}
	launched(res.InstanceID, 0, "first")

	first, err := e.st.GetSpawn(res.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range e.rec.Sessions(first.Identity.Socket) {
		if err := e.rec.KillSessionID(first.Identity.Socket, session.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, applied, err := readStoreForTest(e.st).MarkMissingIfSameLife(first.InstanceID, first.Snapshot); err != nil || applied != store.CondApplied {
		t.Fatalf("finish first launch: %v, %v", applied, err)
	}
	writeRules(droidfix.RuleSet("second"))
	p.InstanceID, p.ReuseFinished = res.InstanceID, true
	if _, err := c.Spawn(p); err != nil {
		t.Fatal(err)
	}
	launched(res.InstanceID, 1, "second")

	// The check holds while the file changes to one agent-director would refuse.
	writeRules(droidfix.RuleSet("third"))
	fake.SetMode(t, droidfix.Hold)
	type outcome struct {
		res api.SpawnResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := c.Spawn(api.SpawnParams{Agent: "droid", CWD: p.CWD, AgentArgs: p.AgentArgs})
		done <- outcome{res, err}
	}()
	select {
	case <-fake.Held():
	case o := <-done:
		t.Fatalf("spawn ended before its check held: %+v, %v", o.res, o.err)
	}
	writeRules("not a rules object")
	fake.Release(t)
	third := <-done
	if third.err != nil {
		t.Fatal(third.err)
	}
	launched(third.res.InstanceID, 2, "third")
}

// b.bhh SR-3. Compare the exact private overlay against the operator's
// checked rules and the same Guard command as the setting-free baseline.
func TestDroidTemplateSettingOverlays(t *testing.T) {
	// Serial: it owns HOME and replaces Guard selection.
	home := withTempHome(t)
	e := newKillEnv(t)
	guard := passingDroidGuard(t)
	fake := droidfix.New(t, droidfix.Pass)
	rules := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rules, []byte(droidfix.RuleSet("tail")), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf("[experimental]\ndroid = true\n[launch]\ndroid_path = %q\ndroid_rules_path = %q\n", fake.Path, rules) + guard.ConfigLine()
	c, _ := e.configClient(t, cfg)
	const model = "claude-opus-5-5"
	var baseline string
	launch := func(t *testing.T, p api.SpawnParams, wantModel, effort, level string) {
		t.Helper()
		n := len(e.rec.SocketCallsOf(tmux.CallCreate))
		res, err := c.Spawn(p)
		if err != nil || res.PreTrust != "skipped" || p.ReuseFinished && res.InstanceID != p.InstanceID {
			t.Fatalf("Spawn = %+v, %v", res, err)
		}
		row, err := e.st.GetSpawn(res.InstanceID)
		if err != nil || !slices.Equal(row.AgentArgs, []string{"--model", wantModel}) {
			t.Fatalf("recorded args = %q, %v", row.AgentArgs, err)
		}
		token := row.Identity.Token
		path := filepath.Join(adConfigDir(home), "launch", e.storeID, token, "droid-settings.json")
		creates, checks := e.rec.SocketCallsOf(tmux.CallCreate), fake.CallsFrom(t, n)
		if len(creates) != n+1 || len(checks) != 1 {
			t.Fatal("want one Rule Set check and one create per launch")
		}
		if !slices.Equal(creates[n].Command, []string{fake.Path, "--settings", path}) {
			t.Fatalf("launch argv = %q, want checked program and --settings %q only", creates[n].Command, path)
		}
		for name, mode := range map[string]os.FileMode{path: 0600, filepath.Dir(path): 0700} {
			if info, err := os.Lstat(name); err != nil || info.Mode().Perm() != mode || info.IsDir() != (mode == 0700) {
				t.Fatalf("private launch path %s: %v, %v; want mode %o", name, info, err, mode)
			}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		wantRules := droidfix.RuleSet("agent-director/" + token + "/tail")
		if checked := string(checks[0].Input); checked != wantRules {
			t.Fatalf("checked rules = %s, want %s", checked, wantRules)
		}
		command := assertDroidOverlay(t, data, wantModel, effort, level, wantRules)
		if baseline == "" {
			baseline = command
		}
		if command != baseline || !strings.Contains(command, "'/invented/private-vault'") {
			t.Fatalf("Guard differs from the checked baseline: %s", command)
		}
	}
	cwd := t.TempDir()
	launch(t, api.SpawnParams{Agent: "droid", CWD: cwd, AgentArgs: paneOnlyArgs("droid", "opaque")}, "opaque", "", "")
	for i, tc := range []struct{ effort, level string }{
		{"", ""}, {"low", ""}, {"medium", ""}, {"high", ""}, {"xhigh", ""}, {"max", ""},
		{"", "off"}, {"", "low"}, {"", "medium"}, {"", "high"},
		{"low", "high"}, {"medium", "off"}, {"high", "low"}, {"xhigh", "medium"}, {"max", "high"},
	} {
		name := fmt.Sprintf("effort=%s,level=%s", tc.effort, tc.level)
		for _, source := range []string{"inherit", "override"} {
			t.Run(name+"/"+source, func(t *testing.T) {
				wantModel := model
				if tc.effort == "" {
					wantModel = "opaque"
				}
				templateModel := wantModel
				p := api.SpawnParams{Template: "lane", CWD: cwd}
				if source == "override" {
					templateModel = "auto" // refuses every Effort if checked instead of the call model
					p.AgentArgs = paneOnlyArgs("droid", wantModel)
				}
				var args []string
				if tc.level != "" {
					args = append(args, "--autonomy-level", tc.level)
				}
				args = append(args, "--model", templateModel)
				if tc.effort != "" {
					args = append(args, "--reasoning-effort", tc.effort)
				}
				if _, err := c.MakeTemplate(api.MakeTemplateParams{Name: p.Template, Agent: "droid", AgentArgs: args, Overwrite: true}); err != nil {
					t.Fatal(err)
				}
				t.Run("spawn", func(t *testing.T) { launch(t, p, wantModel, tc.effort, tc.level) })
				t.Run("reuse", func(t *testing.T) {
					// All sessions share cwd, and the default name uses only the first eight ID characters.
					id := fmt.Sprintf("r%d-%s-%s", i, source, uuid.NewString())
					old := e.seedReusable(t, agentGone, reuseRowSpec{ID: id, Age: time.Hour, Bare: true, Opts: agentRowOpts("droid")})
					retained := seedLaneOverlay(t, e.storeID, old.Token)
					p.InstanceID, p.ReuseFinished = old.ID, true
					launch(t, p, wantModel, tc.effort, tc.level)
					assertLaneOverlay(t, retained, false)
				})
			})
		}
	}
	// A Codex spelling identical to a directive must not reach Droid's overlay.
	if _, err := apitest.SeedTemplate(mustTemplatesDir(t), "native", apitest.TemplateBody(apitest.TemplateFields{
		Agent: "codex", AgentArgs: []string{"--reasoning-effort", "high"},
	})); err != nil {
		t.Fatal(err)
	}
	launch(t, api.SpawnParams{Template: "native", Agent: "droid", AgentArgs: paneOnlyArgs("droid", "opaque"), CWD: cwd}, "opaque", "", "")
	if got, want := len(guard.Calls(t)), 2*len(e.rec.SocketCallsOf(tmux.CallCreate)); got != want {
		t.Fatalf("Guard probes = %d, want %d", got, want)
	}
	if _, err := os.Lstat(filepath.Join(home, ".factory")); !os.IsNotExist(err) {
		t.Fatalf("launch touched the provider home: %v", err)
	}
}

func TestPaneOnlyFilesBeforeStoreWrite(t *testing.T) {
	// Serial: it owns HOME and observes writes on the fixture clock.
	// b.xdb: current Codex versions prepare watched resources before any write.
	for _, tc := range []struct{ name, agent, oldAgent, readiness string }{
		{"droid", "droid", "droid", ""},
		{"codex", "codex", "codex", "watched"},
		{"current codex", "codex", "codex", "watched"},
		{"claude to codex", "codex", "claude", "watched"},
	} {
		agent := tc.agent
		for _, operation := range []string{"insert", "insert collision", "insert preparation error", "reset", "reset changed", "reset absent", "reset error", "reset preparation error"} {
			if tc.oldAgent == "claude" && !strings.HasPrefix(operation, "reset") {
				continue
			}
			t.Run(tc.name+"/"+operation, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				e := newReuseEnv(t)
				c, _ := e.paneOnlyClient(t, agent)
				p := api.SpawnParams{Agent: agent, InstanceID: "lane-" + uuid.NewString()[:8], CWD: t.TempDir(), AgentArgs: []string{"--model", "model"}}
				if tc.name == "current codex" {
					p.ExtraEnv = map[string]string{"AD_CODEX_VERSION": "codex-cli 0.179.0"}
				}
				w := &hookedReuseStore{st: e.st}
				var before apitest.SpawnColumns
				var old reuseRow
				oldPath := ""
				isReset := strings.HasPrefix(operation, "reset")
				if isReset {
					old = e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour, Opts: agentRowOpts(tc.oldAgent)})
					p = reuseParams(t, old, reuseRequest{Args: p.AgentArgs, Env: p.ExtraEnv})
					p.Agent = agent
					p.Delivery = ordinaryDelivery(p.Agent)
					before = e.columns(t, old.ID)
					oldPath = seedLaneResources(t, tc.oldAgent, e.storeID, old.Token)
				}
				if strings.HasSuffix(operation, "preparation error") {
					dir := filepath.Join(os.Getenv("HOME"), ".config", "agent-director", "launch", e.storeID)
					if err := os.MkdirAll(dir, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(dir, 0500); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
					var snapshot writesSnapshot
					if isReset {
						snapshot = e.snapshotReuse(t, old)
					}
					files := snapshotTrees(t, []string{dir})
					_, err := api.SpawnWithReuseStore(c, w, p)
					assertOneName(t, err, "ErrTmuxSessionCreate")
					if isReset {
						e.assertWroteNothing(t, snapshot)
						assertLaneResources(t, tc.oldAgent, oldPath, true)
					} else if _, err := e.st.GetSpawn(p.InstanceID); !errors.Is(err, store.ErrSpawnNotFound) {
						t.Fatalf("preparation failure wrote row: %v", err)
					}
					if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
						t.Fatal("failed preparation created session")
					}
					if diff := files.diff(snapshotTrees(t, []string{dir})); len(diff) != 0 {
						t.Fatalf("preparation refusal changed launch files: %v", diff)
					}
					return
				}
				newPath := ""
				observe := func() {
					files, err := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".config", "agent-director", "launch", e.storeID, "*", laneResourceName(agent)))
					if err != nil {
						t.Fatal(err)
					}
					for _, path := range files {
						if path != oldPath {
							newPath = path
						}
					}
					if newPath == "" {
						t.Fatal("launch resources absent before store write")
					}
					if agent == "codex" {
						assertReadiness(t, e.storeID, filepath.Base(filepath.Dir(newPath)), tc.readiness)
						seedLaneContents(t, agent, newPath)
					} else {
						assertReadiness(t, e.storeID, filepath.Base(filepath.Dir(newPath)), "absent")
					}
					if isReset {
						e.assertRowUnchanged(t, p.InstanceID, before)
					} else if _, err := e.st.GetSpawn(p.InstanceID); !errors.Is(err, store.ErrSpawnNotFound) {
						t.Fatalf("row existed before insert: %v", err)
					}
					if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
						t.Fatal("create preceded preparation/store write")
					}
					switch operation {
					case "insert collision":
						if _, err := apitest.SeedSpawn(e.dbPath, p.InstanceID, store.StateWaiting, p.CWD, "off", "", false); err != nil {
							t.Fatal(err)
						}
					case "reset changed":
						if err := e.st.SetParentID(p.InstanceID, ""); err != nil {
							t.Fatal(err)
						}
					case "reset absent":
						if err := storefix.DeleteWithExit(t, e.st, p.InstanceID); err != nil {
							t.Fatal(err)
						}
					case "reset error":
						storefix.InjectWriteFailure(t, e.dbPath, storefix.WriteFailReuseReset, p.InstanceID)
					}
				}
				if isReset {
					w.beforeReset(observe)
				} else {
					api.SetClockForTest(c, func() time.Time {
						if newPath == "" {
							observe()
						}
						return e.clock.Now()
					})
				}
				_, err := api.SpawnWithReuseStore(c, w, p)
				ok := operation == "insert" || operation == "reset"
				if operation == "reset error" {
					assertOneName(t, err, "ErrInternal")
				} else if ok && err != nil || !ok && !errors.Is(err, spawn.ErrInstanceIdCollision) {
					t.Fatalf("Spawn=%v", err)
				}
				if newPath == "" {
					t.Fatal("store boundary not reached")
				}
				assertLaneResources(t, agent, newPath, ok, tc.readiness == "watched")
				if oldPath != "" {
					assertLaneResources(t, tc.oldAgent, oldPath, !ok || tc.oldAgent == "claude")
				}
				if operation == "reset error" {
					e.assertRowUnchanged(t, p.InstanceID, before)
				} else if operation == "insert collision" && e.columns(t, p.InstanceID).State != store.StateWaiting {
					t.Fatal("insert failure changed the competing row")
				} else if operation == "reset changed" && e.columns(t, p.InstanceID).RowVersion == before.RowVersion {
					t.Fatal("concurrent reset guard change was lost")
				} else if operation == "reset absent" {
					assertRowGone(t, e, p.InstanceID)
				}
				if !ok && len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
					t.Fatal("failed write created session")
				}
			})
		}
	}
}

func TestPaneOnlyReuseReclaimGuards(t *testing.T) {
	// Serial: each case owns HOME for its per-launch files.
	for _, agent := range []string{"droid", "codex"} {
		for _, mode := range []string{"gone", "none", "unknown", "alive", "ours", "leftover", "foreign", "cant tell", "changed to alive", "changed to unknown", "reclaim failure"} {
			t.Run(agent+"/"+mode, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				e := newReuseEnv(t)
				a := agentGone
				if mode == "unknown" {
					a = agentUnreadable
				}
				if mode == "alive" {
					a = agentAlive
				}
				if mode == "none" {
					a = agentNotRecorded
				}
				r := e.seedReusable(t, a, reuseRowSpec{Age: time.Hour, Bare: true, Opts: agentRowOpts(agent)})
				path := seedLaneResources(t, agent, e.storeID, r.Token)
				switch mode {
				case "ours":
					e.seedSession(t, &r.killRow, e.createdBefore(time.Hour))
				case "leftover":
					e.seedSession(t, &r.killRow, tmuxfix.WithRowSessionLabel(r.old(), true))
				case "foreign":
					e.seedHolder(t, r.killRow, holderForeign)
				case "cant tell":
					e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailTimeout}, tmux.CallLookup)
				case "changed to alive", "changed to unknown":
					e.rec.AfterCall(tmux.CallCreate, func(tmuxfix.SocketCall, error) {
						p := procfix.Unreadable()
						if mode == "changed to alive" {
							p = procfix.Alive(r.AgentStart)
						}
						e.pc.Set(r.AgentPID, p)
					})
				case "reclaim failure":
					if err := os.Chmod(filepath.Dir(path), 0500); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0700) })
				}
				c, logs := e.paneOnlyClient(t, agent)
				p := reuseParams(t, r, reuseRequest{Args: []string{"--model", "model"}})
				p.Agent = agent
				p.Delivery = ordinaryDelivery(p.Agent)
				_, err := c.Spawn(p)
				refused := mode == "ours" || mode == "leftover" || mode == "alive" || mode == "foreign"
				if refused {
					assertOneName(t, err, "ErrTmuxSessionConflict")
				} else if mode == "cant tell" {
					assertOneName(t, err, "ErrTmuxUnresponsive")
				} else if err != nil {
					t.Fatal(err)
				}
				assertLaneResources(t, agent, path, mode != "gone" && mode != "none")
				if err == nil && agent == "codex" {
					token := e.columns(t, r.ID).LaunchToken.(string)
					if token == r.Token {
						t.Fatal("reuse retained old token")
					}
					assertReadiness(t, e.storeID, token, "watched")
				}
				if mode == "reclaim failure" && !strings.Contains(logs.String(), "WARN") {
					t.Fatalf("no reclaim warning: %q", logs.String())
				}
			})
		}
	}
}

// rlNewPanesAlive puts the panes of every session a create leaves under its
// name in e's fake, alive with apitest.DarwinProcStarttime.
func rlNewPanesAlive(e *killEnv) {
	e.rec.AfterCall(tmux.CallCreate, func(c tmuxfix.SocketCall, _ error) {
		for _, s := range e.rec.Sessions(c.Socket) {
			if s.Name != storedFormOf(c.Target) {
				continue
			}
			for _, p := range s.Panes {
				e.pc.Set(p.PID, procfix.Alive(apitest.DarwinProcStarttime))
			}
		}
	})
}

// rlOneCreate returns the one recorded create, failing unless the calls were
// exactly want and every one was on socket.
func rlOneCreate(t *testing.T, e *killEnv, socket string, want ...tmux.Call) tmuxfix.SocketCall {
	t.Helper()
	if got := callKinds(e.rec); !reflect.DeepEqual(got, want) || len(e.rec.Calls()) != 0 {
		t.Fatalf("tmux calls = %v (+%d name-based); want %v", got, len(e.rec.Calls()), want)
	}
	for _, c := range e.rec.SocketCalls() {
		if c.Socket != socket {
			t.Errorf("%v on socket %q; want the row's %q", c.Call, c.Socket, socket)
		}
	}
	return e.rec.SocketCallsOf(tmux.CallCreate)[0]
}

// rlAssertNewLife fails unless cols is the reset's new launch in the retained life
// from launchStart with token tok: pending, the retained life, a new token, no session
// id, pid or ended_at.
func rlAssertNewLife(t *testing.T, r reuseRow, cols apitest.SpawnColumns, tok string, launchStart time.Time) {
	t.Helper()
	if !spawnTokenRE.MatchString(tok) || tok == r.Token {
		t.Errorf("create token %q; want a new 16-hex token (old %q)", tok, r.Token)
	}
	if cols.State != store.StatePending || cols.LifeNumber != reuseLife || cols.LaunchToken != tok ||
		cols.LaunchStartedAt != launchStart.UnixMilli() || cols.SessionID != nil || cols.PID != nil || cols.EndedAt != nil {
		t.Errorf("row {state %v, life %v, token %v, launch start %v, session %v, pid %v, ended_at %v}; want pending, %d, %s, %d, all NULL",
			cols.State, cols.LifeNumber, cols.LaunchToken, cols.LaunchStartedAt, cols.SessionID, cols.PID, cols.EndedAt,
			reuseLife, tok, launchStart.UnixMilli())
	}
}

// TestSpawnReuseIdentityWrite: the labelled create (session and pane labels)
// is recorded by the identity write, the reset's version plus one, only while
// the row is still this launch's; another versioned write first leaves it
// writing nothing, and a hook first is ignored (SR-22.9).
func TestSpawnReuseIdentityWrite(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		setup    func(t *testing.T, e *killEnv, r reuseRow) (parent any)
		recorded bool
	}{
		{"labelled create", func(*testing.T, *killEnv, reuseRow) any { return nil }, true},
		{"another write between the create and the identity write", func(t *testing.T, e *killEnv, r reuseRow) any {
			e.rec.AfterCall(tmux.CallCreate, func(tmuxfix.SocketCall, error) {
				if err := e.st.SetParentID(r.ID, r.ParentID); err != nil {
					t.Errorf("SetParentID: %v", err)
				}
			})
			return r.ParentID
		}, false},
		// The reset row records no pane until the identity write, so the
		// store's gated hook writes are ignored and the write applies.
		{"hooks between the create and the identity write ignored", func(t *testing.T, e *killEnv, r reuseRow) any {
			e.rec.AfterCall(tmux.CallCreate, func(tmuxfix.SocketCall, error) {
				for _, ev := range []string{"Stop", "SessionStart"} {
					got := apitest.ApplyAgentHook(t, e.dbPath, r.ID, ev, "sess-new-"+uuid.NewString()[:8])
					if got != (store.HookApplied{Reason: store.HookReasonNoPaneRecorded}) {
						t.Errorf("%s before the identity write = %+v; want ignored, %s", ev, got, store.HookReasonNoPaneRecorded)
					}
				}
			})
			return nil
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			r := e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour, Opts: []apitest.SpawnOption{apitest.WithTurnStarts(5)}})
			priorBusy := seedBusyCoveredConversation(t, e.dbPath, r.ID)
			rlNewPanesAlive(e)
			rs := &hookedReuseStore{st: e.st}
			rs.afterReset(func() {
				assertBusyProjection(t, e.dbPath, r.ID, priorBusy)
				// The reuse launches Claude, which busy send covers.
				assertBusyLaunchPhase(t, e.dbPath, r.ID, "reuse", "candidate", store.BusySendCovered)
			})
			wantParent := tc.setup(t, e, r)
			before, start := e.columns(t, r.ID), e.clock.Now().Add(boundQ)

			if _, logs, err := e.reuseWith(t, rs, reuseParams(t, r, reuseRequest{})); err != nil || strings.Contains(logs, "WARN") ||
				(tc.recorded && logs != "") {
				t.Fatalf("reuse = %v (log %q); want success, no WARN, no log at all once recorded", err, logs)
			}
			c := rlOneCreate(t, e, r.Socket, tmux.CallLookup, tmux.CallCreate)
			s := rplSessionNamed(t, e.rec, r.Socket, r.Name)
			if s.Label != tmuxfix.Valid(c.Token, r.ID, e.storeID) || s.Panes[0].AdPane != c.Token {
				t.Errorf("session label %+v, pane label %q; want ad1 %s <$N> %s <store id>, pane %s", s.Label, s.Panes[0].AdPane,
					c.Token, r.ID, c.Token)
			}
			// Successful creation still publishes when an unrelated write makes
			// the original identity assignment miss (CR1).
			assertBusyLaunchPhase(t, e.dbPath, r.ID, "reuse", "current", store.BusySendCovered)
			facts := busyFacts(t, e.dbPath, r.ID)
			if facts.Binding == priorBusy.Binding || facts.Coverage != store.BusySendCovered {
				t.Fatal("reuse inherited old conversation")
			}

			cols := e.columns(t, r.ID)
			if cols.TurnStarts != int64(0) {
				t.Errorf("reuse counter=%v", cols.TurnStarts)
			}
			rlAssertNewLife(t, r, cols, c.Token, start)
			want := noIdentity
			if tc.recorded {
				srv, _ := e.rec.Server(r.Socket)
				want = []any{int64(srv.PID), srv.Start, srv.ProcStart, s.Panes[0].ID, int64(s.Panes[0].PID), apitest.DarwinProcStarttime}
				if cols.RowVersion != before.RowVersion.(int64)+2 {
					t.Errorf("row_version %v; want the reset's and the identity write's, %d", cols.RowVersion, before.RowVersion.(int64)+2)
				}
			}
			if got := identityCols(cols); !reflect.DeepEqual(got, want) {
				t.Errorf("identity columns = %#v; want %#v", got, want)
			}
			if cols.ParentID != wantParent {
				t.Errorf("parent_id = %v; want %v", cols.ParentID, wantParent)
			}
		})
	}
}

// TestSpawnReuseLabelStep: a failed chained label is relabelled by id and the reuse succeeds; when the
// relabel fails too, the session is killed by id (a failed kill leaves it), ErrTmuxSessionCreate says so,
// and the restore runs (a successful kill's: TestSpawnReuseRestoreAfterEachLaunchFailure).
func TestSpawnReuseLabelStep(t *testing.T) {
	// Serial: installs the shared HOME's gateway before entering the parallel phase.
	installCursorFixtureGateway(t) // Before parallel execution: composition fixture only.
	t.Parallel()
	lookup, create, label, kill := tmux.CallLookup, tmux.CallCreate, tmux.CallSetLabel, tmux.CallKillSession
	cases := []struct {
		name                string
		agent               string
		labelFail, killFail bool
		want                []tmux.Call
	}{
		{"relabel by id succeeds", "claude", false, false, []tmux.Call{lookup, create, label}},
		{"relabel fails, kill by id fails", "claude", true, true, []tmux.Call{lookup, create, label, kill}},
		{"Cursor relabel by id succeeds", "cursor", false, false, []tmux.Call{lookup, create, label}},
		{"Cursor relabel fails, kill by id fails", "cursor", true, true, []tmux.Call{lookup, create, label, kill}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour})
			e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailLabel, Times: 1}, create)
			if tc.labelFail {
				e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, label)
			}
			if tc.killFail {
				e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, kill)
			}
			rlNewPanesAlive(e)
			var created tmuxfix.SeedSession
			e.rec.AfterCall(create, func(c tmuxfix.SocketCall, _ error) { created = rplSessionNamed(t, e.rec, c.Socket, r.Name) })
			before := e.columns(t, r.ID)

			p := reuseParams(t, r, reuseRequest{})
			p.Agent = tc.agent
			p.Delivery = ordinaryDelivery(p.Agent)
			_, _, err := e.reuse(t, p)
			c := rlOneCreate(t, e, r.Socket, tc.want...)
			l := e.rec.SocketCallsOf(label)[0]
			if l.Target != created.ID || l.PaneID != created.Panes[0].ID || l.Token != c.Token || l.InstanceID != r.ID || l.StoreID != e.storeID {
				t.Errorf("label by id = %+v; want session %s pane %s with token %s, id %s, store %s",
					l, created.ID, created.Panes[0].ID, c.Token, r.ID, e.storeID)
			}
			cols := e.columns(t, r.ID)
			restored := pendTrail(t, rutRestored, r.ID)
			if !tc.labelFail {
				if err != nil {
					t.Fatalf("reuse: %v", err)
				}
				s := rplSessionNamed(t, e.rec, r.Socket, r.Name)
				if s.Label != tmuxfix.Valid(c.Token, r.ID, e.storeID) || s.Panes[0].AdPane != c.Token {
					t.Errorf("session %+v; want ad1 %s %s %s <store id> with pane label", s, c.Token, created.ID, r.ID)
				}
				if cols.State != store.StatePending || cols.PaneID != created.Panes[0].ID ||
					cols.RowVersion != before.RowVersion.(int64)+2 || len(restored) != 0 {
					t.Errorf("row {state %v, pane %v, row_version %v}, restores %v; want pending, %s, reset + identity write, none",
						cols.State, cols.PaneID, cols.RowVersion, restored, created.Panes[0].ID)
				}
				return
			}
			assertLaunchSentinel(t, err, tmux.ErrTmuxSessionCreate)
			if k := e.rec.SocketCallsOf(kill)[0]; k.Target != created.ID {
				t.Errorf("kill targets %q; want the session id %q", k.Target, created.ID)
			}
			present := slices.ContainsFunc(e.rec.Sessions(r.Socket), func(s tmuxfix.SeedSession) bool { return s.ID == created.ID })
			if present != tc.killFail {
				t.Errorf("unlabelled session %s present %v; want present only when its kill failed", created.ID, present)
			}
			apitest.AssertDescription(t, err.Error(), apitest.DescUnlabelledSession(apitest.UnlabelledSession{
				Name: r.Name, SessionID: created.ID, Ended: !tc.killFail,
				Restore: apitest.ResumeRestore{Outcome: apitest.RestoreApplied, PriorState: store.StateEnded, Launch: apitest.LaunchReuse},
			}), c.Token, e.storeID, tmuxfix.LabelValue(c.Token, created.ID, r.ID, e.storeID))
			if cols.State != store.StateEnded || len(restored) != 1 {
				t.Errorf("state %v, %s %v; want the restore run once", cols.State, rutRestored, restored)
			}
		})
	}
}

// rlFakeServer gives r's socket in test/fake-tmux the row's recorded server
// holding one unlabelled bystander session, as seedReusable leaves the
// Recorder.
func (e *killEnv) rlFakeServer(t *testing.T, r reuseRow) {
	t.Helper()
	srv, _ := e.rec.Server(r.Socket)
	(faketmuxfix.Tables{}).Write(t, r.Socket, faketmuxfix.Table{Server: &faketmuxfix.Server{PID: srv.PID, Start: srv.Start},
		Sessions: []faketmuxfix.Session{{ID: "$0", Created: srv.Start, Name: "bystander",
			Panes: []faketmuxfix.Pane{{ID: "%0", PID: e.newPID()}}}}})
}

// rlFakeTmuxClient is a Client on e's store driving test/fake-tmux, r's
// socket holding its server (rlFakeServer), with e's clock and process fake;
// it returns the fake's argv log.
func (e *killEnv) rlFakeTmuxClient(t *testing.T, r reuseRow) (*api.Client, string) {
	t.Helper()
	e.rlFakeServer(t, r)
	logPath := filepath.Join(t.TempDir(), "fake-tmux.log")
	t.Setenv(faketmuxfix.EnvLog, logPath)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	apitest.WriteTmuxConfig(t, cfgPath)
	c, err := api.New(api.Options{StorePath: e.dbPath, ConfigPath: cfgPath, TmuxCommand: faketmuxfix.Binary(t),
		Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	api.SetClockForTest(c, e.clock.Now)
	api.SetProcCheckerForTest(c, e.pc)
	return c, logPath
}

// rlSocketArgvs returns the logged invocations that name a socket, in order.
func rlSocketArgvs(t *testing.T, logPath string) [][]string {
	t.Helper()
	var out [][]string
	for _, a := range fakeTmuxArgvs(t, logPath) {
		if len(a) > 2 && a[1] == "-S" {
			out = append(out, a)
		}
	}
	return out
}

// rlEnvEntries counts argv's elements that start with prefix.
func rlEnvEntries(argv []string, prefix string) int {
	n := 0
	for _, a := range argv {
		if strings.HasPrefix(a, prefix) {
			n++
		}
	}
	return n
}

// TestSpawnReuseCreateArgv: after the lookup on -S <socket>, one create there chains both labels
// (a # in the id doubled); a $ name (as a \ one) gets no chain and one label by id; the id's env entry appears once.
func TestSpawnReuseCreateArgv(t *testing.T) {
	// Serial: it sets test/fake-tmux's log variable, TMUX_TMPDIR with t.Setenv.
	cases := []struct{ name, id, session string }{
		{"plain name", "", ""},
		{"dollar name", "", `a$b`},
		{"# in the id", "reuse#x##" + uuid.NewString()[:8], ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			e.ownSocketDir(t) // test/fake-tmux keeps its table beside the socket
			r := e.seedReusable(t, agentGone, reuseRowSpec{ID: tc.id, Age: time.Hour, Bare: true})
			name := tc.session
			if name == "" {
				name = "argv-" + uuid.NewString()[:8]
			}
			c, logPath := e.rlFakeTmuxClient(t, r)
			if _, err := c.Spawn(reuseParams(t, r, reuseRequest{Name: name})); err != nil {
				t.Fatalf("reuse: %v", err)
			}
			tok, _ := e.columns(t, r.ID).LaunchToken.(string)
			if !spawnTokenRE.MatchString(tok) || tok == r.Token {
				t.Fatalf("launch_token = %q; want a new 16-hex token (old %q)", tok, r.Token)
			}

			argvs, byID := rlSocketArgvs(t, logPath), tmux.NeedsLabelByID(name)
			if want := map[bool]int{false: 2, true: 3}[byID]; len(argvs) != want {
				t.Fatalf("socket invocations = %q; want %d", argvs, want)
			}
			if !isLookupOn(argvs[0], r.Socket) {
				t.Errorf("first socket invocation %q; want the lookup on -S %s", argvs[0], r.Socket)
			}
			create, target := argvs[1], "="+name+":"
			if !containsRun(create, []string{"-u", "-S", r.Socket, "new-session"}) || !containsRun(create, []string{"-s", name}) {
				t.Errorf("create argv %q; want new-session -s %q on -u -S %s", create, name, r.Socket)
			}
			if dash := slices.Index(create, "--"); dash < 0 || len(create)-dash-1 < 2 || create[dash+1] != "claude" {
				t.Errorf("create argv %q: want claude and at least one more element after -- (SR-3.8)", create)
			}
			if n := rlEnvEntries(create, "AGENT_DIRECTOR_INSTANCE_ID="+r.ID); n != 1 || rlEnvEntries(create, "AGENT_DIRECTOR_INSTANCE_ID=") != 1 ||
				strings.Contains(strings.Join(create, "\n"), "AGENT_DIRECTOR_LAUNCH_STARTED_AT") {
				t.Errorf("create argv %q: want AGENT_DIRECTOR_INSTANCE_ID=%s exactly once and no launch start", create, r.ID)
			}
			if !byID {
				for _, seq := range [][]string{
					{";", "set-option", "-F", "-t", target, "@ad_owner", tmuxfix.ChainLabelValue(tok, r.ID, e.storeID)},
					{";", "set-option", "-p", "-F", "-t", target, "@ad_pane", tmuxfix.ChainPaneLabelValue(tok)},
				} {
					if !containsRun(create, seq) {
						t.Errorf("create argv %q lacks the chained %q", create, seq)
					}
				}
				return
			}
			if slices.Contains(create, "@ad_owner") || slices.Contains(create, "@ad_pane") {
				t.Errorf("create argv %q chains a label for %q; want none", create, name)
			}
			label, sid := argvs[2], ""
			if i := slices.Index(label, "-t"); i > 0 && i+1 < len(label) {
				sid = label[i+1]
			}
			var paneID string
			for _, s := range (faketmuxfix.Tables{}).Read(t, r.Socket).Sessions {
				if s.ID == sid && len(s.Panes) > 0 {
					paneID = s.Panes[0].ID
				}
			}
			for _, seq := range [][]string{
				{"-S", r.Socket, "set-option", "-t", sid, "@ad_owner", tmuxfix.LabelValue(tok, sid, r.ID, e.storeID)},
				{"set-option", "-p", "-t", paneID, "@ad_pane", tmuxfix.PaneLabelValue(tok, paneID)},
			} {
				if !strings.HasPrefix(sid, "$") || paneID == "" || !containsRun(label, seq) {
					t.Errorf("label-by-id argv %q lacks %q", label, seq)
				}
			}
		})
	}
}

// TestSpawnReuseCreateMatchesPlainSpawn: reuse's create argv (settings, environment and command) equals a
// plain spawn's for the same request, but for the id and token, with AGENT_DIRECTOR_INSTANCE_ID once.
func TestSpawnReuseCreateMatchesPlainSpawn(t *testing.T) {
	// Serial: it sets test/fake-tmux's log variable, TMUX_TMPDIR with t.Setenv.
	e := newKillEnv(t)
	e.ownSocketDir(t) // test/fake-tmux keeps its table beside the socket
	r := e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour})
	c, logPath := e.rlFakeTmuxClient(t, r)
	q := reuseRequest{Name: "parity-" + uuid.NewString()[:8], Args: []string{"--model", "sonnet"},
		Env: map[string]string{"PARITY_VAR": "on"}, Labels: map[string]string{"team": "parity"}}
	plain := reuseParams(t, r, q)
	plain.ReuseFinished, plain.InstanceID = false, "plain-"+uuid.NewString()[:8]
	if _, err := c.Spawn(plain); err != nil {
		t.Fatalf("plain spawn: %v", err)
	}
	e.rlFakeServer(t, r) // the plain spawn's session gone
	if _, err := c.Spawn(reuseParams(t, r, q)); err != nil {
		t.Fatalf("reuse: %v", err)
	}

	var creates [][]string
	for _, a := range rlSocketArgvs(t, logPath) {
		if slices.Contains(a, "new-session") {
			creates = append(creates, a)
		}
	}
	if len(creates) != 2 {
		t.Fatalf("creates = %q; want the plain spawn's, then the reuse's", creates)
	}
	// normalised is argv with id's and its launch token's text replaced.
	normalised := func(argv []string, id string) []string {
		tok, _ := e.columns(t, id).LaunchToken.(string)
		out := make([]string, len(argv))
		for i, a := range argv {
			out[i] = strings.NewReplacer(id, "<id>", tok, "<token>").Replace(a)
		}
		return out
	}
	if got, want := normalised(creates[1], r.ID), normalised(creates[0], plain.InstanceID); !slices.Equal(got, want) {
		t.Errorf("reuse's create argv\n  %q\nwant the plain spawn's\n  %q", got, want)
	}
}

// TestSpawnReuseCeilingPaths (SR-13.2; AC-REUSE-16): in virtual time with no
// pipe-close wait, path (i) (lookup, a create whose chained label fails,
// then the label and the kill by id failing) charges Q + C + 2A, 10.5 s at
// the defaults; path (ii) (lookup, create answering "duplicate session",
// re-lookup) charges 2Q + C, 8 s, the longer once Q is raised above 2A.
func TestSpawnReuseCeilingPaths(t *testing.T) {
	t.Parallel()
	q, a, _ := ceilDefaults()
	c := config.Default().Tmux.EffectiveCreateTimeout()
	if got := q + c + 2*a; got != 10500*time.Millisecond || got > boundCap {
		t.Fatalf("Q + C + 2A at the defaults = %v; the Epic says 10.5 s, within %v", got, boundCap)
	}
	if got := 2*q + c; got != 8*time.Second || got > boundCap {
		t.Fatalf("2Q + C at the defaults = %v; the Epic says 8 s, within %v", got, boundCap)
	}
	raised := config.Tmux{QueryTimeoutMs: 2*config.DefaultActionTimeoutMs + config.DefaultQueryTimeoutMs}
	rq, written := raised.EffectiveQueryTimeout(), []apitest.TmuxSetting{
		apitest.TmuxInt(config.TmuxQueryTimeoutMs, raised.QueryTimeoutMs)}
	if rq <= 2*a || 2*rq+c <= rq+c+2*a {
		t.Fatalf("raised Q = %v; want above 2A = %v, making path (ii) the longer", rq, 2*a)
	}
	cases := []struct {
		name   string
		q      time.Duration
		config []apitest.TmuxSetting // also written for the Client
		held   bool                  // path (ii); false: path (i)
	}{
		{"default Q/path i", q, nil, false},
		{"default Q/path ii", q, nil, true},
		{"Q above 2A/path i", rq, written, false},
		{"Q above 2A/path ii", rq, written, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			e.rec.WithVirtualTime(e.clock, tmux.Timeouts{Query: tc.q})
			r := e.seedReusable(t, agentGone, reuseRowSpec{Age: rlkSettled(e), Held: tc.held})
			want, wantErr := tc.q+c+2*a, api.ErrTmuxSessionCreate
			calls := []tmux.Call{tmux.CallLookup, tmux.CallCreate, tmux.CallSetLabel, tmux.CallKillSession}
			if tc.held {
				want, wantErr, calls = 2*tc.q+c, api.ErrTmuxSessionConflict, []tmux.Call{tmux.CallLookup, tmux.CallCreate, tmux.CallLookup}
				e.arrangeHeld(t, r.resumeRow, heldSpec{Holder: holderForeign})
			} else {
				e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailLabel, Times: 1}, tmux.CallCreate).
					Script(r.Socket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, tmux.CallSetLabel, tmux.CallKillSession)
			}
			start := e.clock.Now()

			_, _, err := e.reuse(t, reuseParams(t, r, reuseRequest{}), tc.config...)

			if elapsed := e.clock.Now().Sub(start); elapsed != want {
				t.Errorf("virtual time = %v; want %v", elapsed, want)
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("err = %v; want %v", err, wantErr)
			}
			e.assertKillCalls(t, calls...)
			if st := e.columns(t, r.ID).State; st != store.StateEnded {
				t.Errorf("state = %v; want ended again (restored)", st)
			}
		})
	}
}

const droidGuardRefusalEnd = "; an operator must fix the Path List File named by [launch] droid_secret_paths_file or the Guard installation and environment (see docs/experimental.md#droid-secret-paths); no row, session, trust entry or launch file was written and nothing was launched"

// SR-2.3: both real launch entry points retain their no-write contract for
// every distinct pre-write refusal; the private short-deadline path is tested
// in spawn.TestDroidGuardSelfCheck and TestDroidGuardCancelledProbeStopsProgram.
func TestDroidGuardRefusalWritesNothing(t *testing.T) {
	// Serial: it sets HOME/PATH, replaces the Guard selector, and snapshots the shared trail.
	cases := []struct {
		name, kind string
		line       int
	}{
		{"unconfigured", "no Path List File is configured", 0},
		{"missing", "the Path List File is not a readable regular file of at most 1 MiB", 0},
		{"unreadable", "the Path List File is not a readable regular file of at most 1 MiB", 0},
		{"directory", "the Path List File is not a readable regular file of at most 1 MiB", 0},
		{"FIFO", "the Path List File is not a readable regular file of at most 1 MiB", 0},
		{"oversize", "the Path List File is not a readable regular file of at most 1 MiB", 0},
		{"encoding", "the Path List File is not valid UTF-8", 0},
		{"empty", "the Path List has no entries", 0},
		{"relative", "the entry is not an absolute or ~/ path", 3},
		{"whitespace", "the entry has leading or trailing whitespace", 3},
		{"control", "the entry has a control character", 3},
		{"HOME", "HOME is not a usable absolute path", 0},
		{"selection", "the Guard program is unavailable", 0},
		{"length", "the Guard command exceeds the single-argument length limit", 0},
		{"missing sh", "sh is unavailable on agent-director's PATH", 0},
		{"missing program", "the Guard self-check failed", 0},
		{"wrong exit", "the Guard self-check failed", 0},
		{"output", "the Guard self-check output failed its bounds", 0},
	}
	invalidPaths := map[string]string{
		"PATH unset": "", "PATH empty": "", "PATH leading empty": ":/usr/bin:/bin",
		"PATH middle empty": "/usr/bin::/bin", "PATH trailing empty": "/usr/bin:/bin:",
		"PATH leading dot": ".:/usr/bin:/bin", "PATH middle relative": "/usr/bin:PRIVATE_PATH_ENTRY:/bin", "PATH trailing dot": "/usr/bin:/bin:.",
	}
	for _, name := range slices.Sorted(maps.Keys(invalidPaths)) {
		cases = append(cases, struct {
			name, kind string
			line       int
		}{name, "agent-director's PATH is unset, empty or contains an empty or relative component", 0})
	}
	for _, operation := range []string{"spawn", "reuse"} {
		for _, tc := range cases {
			t.Run(operation+"/"+tc.name, func(t *testing.T) {
				g := passingDroidGuard(t)
				list := g.List
				contents := "/invented/PRIVATE_GUARD_ENTRY\n"
				switch tc.name {
				case "unconfigured":
					list = ""
				case "encoding":
					contents = "/invented/PRIVATE_GUARD_ENTRY\xff"
				case "empty":
					contents = "# ignored\n \t\n"
				case "relative":
					contents = "# ignored\n\nPRIVATE_GUARD_ENTRY\n"
				case "whitespace":
					contents = "# ignored\n\n /invented/PRIVATE_GUARD_ENTRY\n"
				case "control":
					contents = "# ignored\n\n/invented/PRIVATE\x00GUARD_ENTRY\n"
				case "oversize":
					contents = strings.Repeat("#", (1<<20)+1)
				case "length":
					contents = "/" + strings.Repeat("'", 50000)
				case "selection":
					t.Cleanup(spawn.SetDroidGuardProgramForTest(func() (string, error) { return "", errors.New("PRIVATE_SELECTION_OUTPUT") }))
				case "wrong exit":
					if err := g.Set(droidfix.Pass); err != nil {
						t.Fatal(err)
					}
				case "output":
					if err := g.Set(droidfix.StderrFlood); err != nil {
						t.Fatal(err)
					}
				case "missing program":
					if err := os.Remove(g.Path); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(g.List, []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
				switch tc.name {
				case "missing", "directory", "FIFO":
					if err := os.Remove(g.List); err != nil {
						t.Fatal(err)
					}
					if tc.name == "directory" {
						if err := os.Mkdir(g.List, 0700); err != nil {
							t.Fatal(err)
						}
					}
					if tc.name == "FIFO" {
						if err := syscall.Mkfifo(g.List, 0600); err != nil {
							t.Fatal(err)
						}
					}
				case "unreadable":
					if err := os.Chmod(g.List, 0); err != nil {
						t.Fatal(err)
					}
				}
				body := "[experimental]\ndroid = true\n[launch]\ndroid_secret_paths_file = " + strconv.Quote(list) + "\ndroid_rules_path = " + strconv.Quote(refusedRulesFile(t)) + "\n"
				if _, pathCase := invalidPaths[tc.name]; pathCase {
					body += "droid_path = " + strconv.Quote(g.Path) + "\n"
				}
				invoke := func(c *api.Client, p api.SpawnParams) error {
					if tc.name == "HOME" {
						old := os.Getenv("HOME")
						t.Setenv("HOME", "relative-home")
						defer t.Setenv("HOME", old)
					}
					if tc.name == "missing sh" {
						old := os.Getenv("PATH")
						t.Setenv("PATH", t.TempDir())
						defer t.Setenv("PATH", old)
					}
					if path, pathCase := invalidPaths[tc.name]; pathCase {
						if err := os.Symlink(g.Path, filepath.Join(p.CWD, "sh")); err != nil {
							t.Fatal(err)
						}
						old := os.Getenv("PATH")
						t.Setenv("PATH", path)
						defer t.Setenv("PATH", old)
						if tc.name == "PATH unset" {
							if err := os.Unsetenv("PATH"); err != nil {
								t.Fatal(err)
							}
						}
					}
					_, err := c.Spawn(p)
					return err
				}
				var err error
				var logs string
				if operation == "spawn" {
					e := newSpawnEnv(t)
					if err := os.MkdirAll(filepath.Dir(e.socket), 0700); err != nil {
						t.Fatal(err)
					}
					c := agentClientWithConfig(t, e, body)
					err = e.checkCreationWrites(t, func() error {
						return invoke(c, api.SpawnParams{Agent: "droid", CWD: t.TempDir(), AgentArgs: paneOnlyArgs("droid", "model")})
					})
					logs = e.logs.String()
				} else {
					home := withTempHome(t)
					e := newKillEnv(t)
					r := e.seedReusable(t, agentGone, reuseRowSpec{Opts: []apitest.SpawnOption{apitest.WithAgent("droid")}})
					old := seedLaneOverlay(t, e.storeID, r.Token)
					c, log := e.configClient(t, body)
					p := reuseParams(t, r, reuseRequest{Args: paneOnlyArgs("droid", "model")})
					p.Agent = "droid"
					p.Delivery = ordinaryDelivery(p.Agent)
					roots := []string{filepath.Join(adConfigDir(home), "launch"), filepath.Join(adConfigDir(home), "templates")}
					files, before := snapshotTrees(t, roots), e.snapshotReuse(t, r)
					err = invoke(c, p)
					e.assertWroteNothing(t, before)
					if diff := files.diff(snapshotTrees(t, roots)); len(diff) != 0 {
						t.Errorf("Guard refusal changed files: %v", diff)
					}
					assertLaneOverlay(t, old, true)
					logs = log.String()
				}
				assertOneName(t, err, "ErrLaunchGuardRefused")
				where := ""
				if tc.line > 0 {
					where = fmt.Sprintf("line %d: ", tc.line)
				}
				want := "ErrLaunchGuardRefused: Droid launch Guard refused: " + where + tc.kind + droidGuardRefusalEnd
				if errText(err) != want {
					t.Errorf("error=%q; want %q", errText(err), want)
				}
				if strings.Contains(logs, contents) {
					t.Error("refusal log leaked Path List contents")
				}
				if _, pathCase := invalidPaths[tc.name]; pathCase && len(g.Calls(t)) != 0 {
					t.Fatal("invalid PATH reached the shell or Guard probe")
				}
				for _, private := range []string{"PRIVATE_GUARD_ENTRY", "PRIVATE_SELECTION_OUTPUT", "PRIVATE_PATH_ENTRY", g.List, g.Path, droidfix.FailOutput} {
					if strings.Contains(logs, private) || strings.Contains(errText(err), private) {
						t.Errorf("refusal leaked %q", private)
					}
				}
			})
		}
	}
}

// SR-1.2/SR-2.1: one Client observes edited bytes at both entry points. A
// pre-feature retained model-only overlay is replaced by a checked Guard.
func TestDroidGuardReadAtEachLaunch(t *testing.T) {
	// Serial: it owns HOME and replaces the Guard selector.
	withTempHome(t)
	e := newKillEnv(t)
	g := passingDroidGuard(t)
	fake := droidfix.New(t, droidfix.Pass)
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte(droidfix.RuleSet("tail")), 0600); err != nil {
		t.Fatal(err)
	}
	c, _ := e.configClient(t, "[experimental]\ndroid = true\n[launch]\n"+g.ConfigLine()+"droid_rules_path = "+strconv.Quote(rulesPath)+"\n")
	old := e.seedReusable(t, agentGone, reuseRowSpec{Opts: []apitest.SpawnOption{apitest.WithAgent("droid")}})
	retained := seedLaneOverlay(t, e.storeID, old.Token)
	caller := map[string]string{"CALLER_TAG": "kept"}
	for i, operation := range []string{"spawn", "spawn", "reuse"} {
		path := t.TempDir() + ":" + filepath.Dir(fake.Path) + ":/usr/bin:/bin"
		t.Setenv("PATH", path)
		entry := fmt.Sprintf("/invented/vault-%d", i)
		if err := os.WriteFile(g.List, []byte(entry+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		p := api.SpawnParams{Agent: "droid", CWD: t.TempDir(), AgentArgs: paneOnlyArgs("droid", "model"), ExtraEnv: caller}
		if operation == "reuse" {
			p.InstanceID, p.ReuseFinished = old.ID, true
		}
		res, err := c.Spawn(p)
		if err != nil {
			t.Fatal(err)
		}
		row, err := e.st.GetSpawn(res.InstanceID)
		if err != nil || !maps.Equal(row.ExtraEnv, map[string]string{"CALLER_TAG": "kept"}) || !maps.Equal(row.ExtraEnv, caller) {
			t.Fatalf("saved/caller environment changed: %+v %v", row.ExtraEnv, err)
		}
		creates, calls := e.rec.SocketCallsOf(tmux.CallCreate), g.Calls(t)
		if len(creates) != i+1 || len(calls) != 2*(i+1) {
			t.Fatalf("creates=%d checks=%d", len(creates), len(calls))
		}
		for _, call := range calls[2*i:] {
			if !reflect.DeepEqual(call.Args, []string{"tool-guard", "--", entry}) || call.Env["PATH"] != path {
				t.Fatalf("stale check: %q", call.Args)
			}
		}
		argv := creates[i].Command
		if len(argv) != 3 || argv[0] != fake.Path || argv[1] != "--settings" || creates[i].Envs["PATH"] != path || creates[i].Envs["CALLER_TAG"] != "kept" {
			t.Fatalf("argv=%q", argv)
		}
		data, err := os.ReadFile(argv[2])
		if err != nil {
			t.Fatal(err)
		}
		rulesCalls := fake.CallsFrom(t, i)
		if len(rulesCalls) != 1 || rulesCalls[0].Env["PATH"] != path || rulesCalls[0].Env["CALLER_TAG"] != "kept" {
			t.Fatal("Rule Set lookup/probe did not use the current launch environment")
		}
		wantRules := droidfix.RuleSet("agent-director/" + row.Identity.Token + "/tail")
		if checked := string(rulesCalls[0].Input); checked != wantRules {
			t.Fatalf("checked rules = %s, want %s", checked, wantRules)
		}
		command := assertDroidOverlay(t, data, "model", "", "", wantRules)
		if !strings.Contains(command, "'"+entry+"'") {
			t.Fatalf("stale overlay command: %s", command)
		}
	}
	assertLaneOverlay(t, retained, false)
}

// TestAdviceFollow_A37_DeliveryLaunchCoverage (b.7ff SR-4.1, SR-4.2, SR-6.3, SR-2.1, SR-1.5):
// a Claude fresh spawn's or reuse's Delivery Setting, from the call or its
// Template (the call's over the Template's), decides its Launch throughout:
// busy send's owned wake and steer hooks in its settings, the coverage on the
// row, its current Launch and its published conversation, the claude_hooks
// route, and get's and get-many's busy_send and covered-only blocks. Either
// way the startup prompt is an agent argument and nothing is typed. The row
// records the Template the call named, as spelt, or none, replacing a reused
// row's; no public response shows it.
func TestAdviceFollow_A37_DeliveryLaunchCoverage(t *testing.T) {
	// Serial: it sets HOME with t.Setenv.
	adviceAssertManifest(t, "spawn", "", "Claude needs delivery busy_send/typed via call/Template.")
	adviceAssertManifest(t, "spawn", "delivery", "Claude requires delivery busy_send or typed on the call or in the Template, else ErrDeliveryMissing before writes/launch.")
	adviceAssertGoDoc(t, "spawn.go", "Spawn", "State delivery as busy_send or typed in the Template or on the call; nothing is written or launched.")
	const named, prior = "Delivery.Mixed_Case-1", deliveryPriorTemplate
	args := []string{"--model", "sonnet", "startup prompt: say hi"}
	for _, tc := range []struct {
		name            string
		reuse, wasTyped bool   // a reuse, of a row whose Launch was typed
		call, template  string // the call's and the Template's delivery; template "": no Template
		covered         bool
		missing         bool
		oldAgent        string // an old Template without delivery; "agentless" leaves agent absent
		repairTemplate  bool
	}{
		{name: "spawn/call typed", call: "typed"},
		{name: "spawn/call busy_send", call: "busy_send", covered: true},
		{name: "spawn/Template typed", template: "typed"},
		{name: "spawn/call busy_send over Template typed", call: "busy_send", template: "typed", covered: true},
		{name: "reuse/call typed", reuse: true, call: "typed"},
		{name: "reuse of a typed row/Template busy_send", reuse: true, wasTyped: true, template: "busy_send", covered: true},
		{name: "reuse/call typed over Template busy_send", reuse: true, call: "typed", template: "busy_send"},
		{name: "spawn/missing no Template/call", missing: true, call: "typed"},
		{name: "reuse/missing no Template/call", reuse: true, missing: true, call: "busy_send", covered: true},
		{name: "spawn/missing old Claude Template/call", missing: true, oldAgent: "claude", call: "busy_send", covered: true},
		{name: "reuse/missing old Claude Template/call", reuse: true, missing: true, oldAgent: "claude", call: "typed"},
		{name: "spawn/missing agentless Template/call", missing: true, oldAgent: "agentless", call: "typed"},
		{name: "reuse/missing agentless Template/call", reuse: true, missing: true, oldAgent: "agentless", call: "busy_send", covered: true},
		{name: "spawn/missing old Claude Template/Template", missing: true, oldAgent: "claude", repairTemplate: true, template: "typed"},
		{name: "reuse/missing old Claude Template/Template", reuse: true, missing: true, oldAgent: "claude", repairTemplate: true, template: "busy_send", covered: true},
		{name: "spawn/missing agentless Template/Template", missing: true, oldAgent: "agentless", repairTemplate: true, template: "busy_send", covered: true},
		{name: "reuse/missing agentless Template/Template", reuse: true, missing: true, oldAgent: "agentless", repairTemplate: true, template: "typed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			e := newReuseEnv(t)
			c, _ := e.client(t)
			p, kind := api.SpawnParams{Agent: "claude", CWD: t.TempDir(), NoPreTrust: true, AgentArgs: args}, "spawn"
			var r reuseRow
			if tc.reuse || tc.missing {
				opts := []apitest.SpawnOption{apitest.WithTemplateName(prior)}
				if tc.wasTyped {
					opts = append(opts, apitest.WithBusySendCapabilities(nil))
				}
				r = e.seedReusable(t, agentGone, reuseRowSpec{Opts: opts})
			}
			if tc.reuse {
				p, kind = reuseParams(t, r, reuseRequest{Args: args}), "reuse"
			}
			p.Delivery = nil // Preserve the Template-only cases after ordinary reuse setup.
			if tc.call != "" {
				p.Delivery = ptr(tc.call)
			}
			wantName := ""
			if tc.template != "" {
				wantName, p.Template = named, named
				body := apitest.TemplateBody(apitest.TemplateFields{Delivery: ptr(tc.template)})
				if _, err := apitest.SeedTemplate(mustTemplatesDir(t), named, body); err != nil {
					t.Fatal(err)
				}
			}
			if tc.missing {
				// A37: "state delivery as busy_send or typed in the Template
				// or on the call". The refused request names neither value.
				p.Delivery, p.NoPreTrust = nil, false
				old := apitest.TemplateFields{Delivery: nil}
				if tc.oldAgent != "" {
					if tc.oldAgent != "agentless" {
						old.Agent = tc.oldAgent
					}
					p.Template, wantName = named, named
					if _, err := apitest.SeedTemplate(mustTemplatesDir(t), named, apitest.TemplateBody(old)); err != nil {
						t.Fatal(err)
					}
				}
				before := e.snapshotBusy(t, "spawn", r.resumeRow)
				files := delegateFiles(t, os.Getenv("HOME"))
				_, err := c.Spawn(p)
				assertDeliveryMissing(t, err, p.Template != "")
				e.assertBusyRefusedAs(t, before, "", "ErrDeliveryMissing")
				if got := delegateFiles(t, os.Getenv("HOME")); !reflect.DeepEqual(got, files) {
					t.Error("missing delivery changed files")
				}
				if tc.repairTemplate {
					old.Delivery = ptr(tc.template)
					if _, err := apitest.SeedTemplate(mustTemplatesDir(t), named, apitest.TemplateBody(old)); err != nil {
						t.Fatal(err)
					}
				} else {
					p.Delivery = ptr(tc.call)
				}
			}
			templates := snapshotTrees(t, []string{mustTemplatesDir(t)})
			res, err := c.Spawn(p)
			if err != nil {
				t.Fatal(err)
			}
			if got := snapshotTrees(t, []string{mustTemplatesDir(t)}); !reflect.DeepEqual(got, templates) {
				t.Error("launch rewrote Template files")
			}
			id := res.InstanceID

			want, route := store.BusySendNotCovered, ""
			if tc.covered {
				want, route = store.BusySendCovered, string(store.BusySendRouteClaudeHooks)
			}
			assertBusyLaunchPhase(t, e.dbPath, id, kind, "current", want)
			facts, published := busyFacts(t, e.dbPath, id), 0
			for _, cv := range facts.Conversations {
				if cv.ID == facts.Binding && cv.Publication == "published" && cv.Coverage == string(want) {
					published++
				}
			}
			if facts.Coverage != want || published != 1 {
				t.Errorf("row coverage %s, %d published conversations of coverage %s; want %s, 1 (%+v)", facts.Coverage, published, want, want, facts)
			}
			for _, l := range facts.Launches {
				if l.Phase == "current" && (l.RouteKind.Valid != tc.covered || l.RouteKind.String != route) {
					t.Errorf("current Launch route %+v; want %q", l.RouteKind, route)
				}
			}

			creates := e.rec.SocketCallsOf(tmux.CallCreate)
			if len(creates) != 1 {
				t.Fatalf("%d creates; want 1", len(creates))
			}
			cmd := creates[0].Command
			if len(cmd) < 3 || cmd[1] != "--settings" || !slices.Equal(cmd[3:], args) {
				t.Fatalf("create argv %q; want claude --settings <json> then exactly %q", cmd, args)
			}
			var settings struct {
				Hooks map[string]json.RawMessage `json:"hooks"`
			}
			if err := json.Unmarshal([]byte(cmd[2]), &settings); err != nil {
				t.Fatal(err)
			}
			// The exact hooks are TestHookExecFormLaunchArgv's; here the
			// settings agree with the coverage recorded.
			for evt, present := range map[string]bool{"FileChanged": tc.covered, "PostToolBatch": tc.covered || creates[0].Envs["AGENT_DIRECTOR_RELAY_MODE"] == "on", "SessionStart": true, "PermissionRequest": true} {
				if _, ok := settings.Hooks[evt]; ok != present {
					t.Errorf("settings hook %s present %t; want %t", evt, ok, present)
				}
			}
			if n := len(e.rec.SocketCallsOf(tmux.CallSendText)) + len(e.rec.SocketCallsOf(tmux.CallSendKey)); n != 0 {
				t.Errorf("the launch typed %d times into the pane; want none", n)
			}

			if row, err := e.st.GetSpawn(id); err != nil || row.TemplateName != wantName {
				t.Errorf("Template on record = %q (%v); want %q", row.TemplateName, err, wantName)
			}
			out, err := c.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			assertBusyPublic(t, out, want)
			many, err := c.GetMany([]string{id})
			if err != nil || len(many.Spawns) != 1 {
				t.Fatalf("get-many: %+v / %v", many, err)
			}
			assertBusyPublic(t, many.Spawns[0], want)
			status, err := c.Status(id)
			if err != nil {
				t.Fatal(err)
			}
			listed, err := c.List(api.ListParams{})
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range []any{res, out, many, status, listed} {
				if s := jsonOf(t, v); strings.Contains(s, `"template_name"`) || strings.Contains(s, named) || strings.Contains(s, prior) {
					t.Errorf("a public response shows the Template on record: %s", s)
				}
			}
		})
	}
}

// TestDeliveryTypedAgentDefaultRefused (b.7ff SR-3.3, SR-9.2): an Agent
// Default, explicit false included, from the call or the Template, on a
// Claude fresh spawn or reuse whose Delivery Setting, from either, is typed is
// refused ErrCantSend agent_not_covered before pre-trust, the label scan, the
// insert or reset and the launch: no row, Busy-Send Record, session, trust
// entry, launch or Template file, or trail record, the reused row unchanged.
// The call's busy_send over a typed Template keeps that Template's Agent Default.
func TestDeliveryTypedAgentDefaultRefused(t *testing.T) {
	// Serial: it sets HOME and checks every record written to the shared trail since its mark.
	t.Setenv("HOME", t.TempDir())
	e := newReuseEnv(t)
	c, _ := e.client(t)
	r := e.seedReusable(t, agentGone, reuseRowSpec{Opts: []apitest.SpawnOption{apitest.WithTemplateName(deliveryPriorTemplate)}})
	// Hand-edited: make-template refuses a typed Template with an Agent Default.
	for name, f := range map[string]apitest.TemplateFields{
		"typed":           {Delivery: ptr("typed")},
		"typed-steer":     {Agent: "claude", Delivery: ptr("typed"), SendMode: ptr("steer_turn")},
		"typed-cft-false": {Delivery: ptr("typed"), ConfirmFromTranscripts: ptr(false)},
		"busy-confirmed":  {Delivery: ptr("busy_send"), ConfirmedDelivery: ptr(true)},
	} {
		if _, err := apitest.SeedTemplate(mustTemplatesDir(t), name, apitest.TemplateBody(f)); err != nil {
			t.Fatal(err)
		}
	}
	launch := func(t *testing.T, op, template, delivery string, edit func(*api.SpawnParams)) api.SpawnParams {
		p := deliveryParams(t, r, op)
		p.Template = template
		if delivery != "" {
			p.Delivery = ptr(delivery)
		}
		if edit != nil {
			edit(&p)
		}
		return p
	}
	ops := []string{"spawn", "reuse"}
	for _, op := range ops {
		for _, tc := range []struct {
			name, template, delivery, options string
			edit                              func(*api.SpawnParams)
		}{
			{"call typed, call send_mode", "", "typed", "send_mode", func(p *api.SpawnParams) { p.SendMode = ptr("wait_turn") }},
			{"call typed, call confirmed_delivery false", "", "typed", "confirmed_delivery", func(p *api.SpawnParams) { p.ConfirmedDelivery = ptr(false) }},
			{"Template typed with confirm_from_transcripts false", "typed-cft-false", "", "confirm_from_transcripts", nil},
			{"Template typed, call confirm_from_transcripts false", "typed", "", "confirm_from_transcripts",
				func(p *api.SpawnParams) { p.ConfirmFromTranscripts = ptr(false) }},
			{"call typed over Template busy_send with confirmed_delivery", "busy-confirmed", "typed", "confirmed_delivery", nil},
		} {
			t.Run(op+"/"+tc.name, func(t *testing.T) {
				_ = e.refuseLaunch(t, c, r, launch(t, op, tc.template, tc.delivery, tc.edit), tc.options)
			})
		}
	}
	// After the refusals, since the reuse relaunches r.
	want := store.BusySendOutOfBoxDefaults
	want.SendMode = store.BusySendSteerTurn
	for _, op := range ops {
		t.Run(op+"/call busy_send over Template typed keeps its send_mode", func(t *testing.T) {
			res, err := c.Spawn(launch(t, op, "typed-steer", "busy_send", nil))
			if err != nil {
				t.Fatal(err)
			}
			facts := busyFacts(t, e.dbPath, res.InstanceID)
			var got []store.BusySendAgentDefaults
			for _, cv := range facts.Conversations {
				if cv.ID == facts.Binding {
					got = append(got, cv.Defaults)
				}
			}
			if facts.Coverage != store.BusySendCovered || len(got) != 1 || got[0] != want {
				t.Errorf("coverage %s, published Agent Defaults %+v; want covered, %+v", facts.Coverage, got, want)
			}
		})
	}
}

// A36: "make the same call without them, or with delivery busy_send", "name a Template without <defaults>, remove <defaults> from Template "<name>", or launch without the Template; or make the same call with delivery busy_send" and "leave <defaults> off the call and …".
//
// TestAdviceFollow_A36_TypedLaunchDefaults (b.7ff SR-3.3; cr-2 finding 1): a
// typed Claude spawn's or reuse's agent_not_covered refusal advises by where
// its Agent Defaults come from, and each recovery it names, done literally,
// launches: the call's default left off, or the same call with delivery
// busy_send; send_mode removed from the Template, or the same call with
// delivery busy_send; the call's default left off and the Template too; and
// a default both state, left off the call and removed from the Template.
func TestAdviceFollow_A36_TypedLaunchDefaults(t *testing.T) {
	// Serial: it sets HOME and checks every record written to the shared trail since its mark.
	const (
		head     = "ErrCantSend: spawn of agent claude with delivery typed: busy send does not cover this launch, so "
		done     = " cannot apply; nothing was stored, sent, typed or launched; "
		callOnly = "make the same call without them, or with delivery busy_send"
		fromTmpl = `name a Template without send_mode, remove send_mode from Template "follow", or launch without the Template; or make the same call with delivery busy_send`
	)
	withSendMode := apitest.TemplateFields{Agent: "claude", Delivery: ptr("busy_send"), SendMode: ptr("wait_turn")}
	dropTemplateSendMode := func(t *testing.T) {
		t.Helper()
		if _, err := apitest.SeedTemplate(mustTemplatesDir(t), "follow", apitest.TemplateBody(apitest.TemplateFields{Agent: "claude", Delivery: ptr("busy_send")})); err != nil {
			t.Fatal(err)
		}
	}
	for _, op := range []string{"spawn", "reuse"} {
		for _, tc := range []struct {
			name, follow    string
			template        bool                   // the call names Template "follow" (withSendMode)
			edit            func(*api.SpawnParams) // the refused call beyond delivery typed
			options, advice string
			recover         func(*testing.T, *api.SpawnParams)
			covered         bool
		}{
			{name: "call only", follow: "without them", edit: func(p *api.SpawnParams) { p.SendMode = ptr("wait_turn") },
				options: "send_mode", advice: callOnly, recover: func(_ *testing.T, p *api.SpawnParams) { p.SendMode = nil }},
			{name: "call only", follow: "with delivery busy_send", edit: func(p *api.SpawnParams) { p.SendMode = ptr("wait_turn") },
				options: "send_mode", advice: callOnly, recover: func(_ *testing.T, p *api.SpawnParams) { p.Delivery = ptr("busy_send") }, covered: true},
			{name: "Template only", follow: "send_mode removed from the Template", template: true, options: "send_mode", advice: fromTmpl,
				recover: func(t *testing.T, _ *api.SpawnParams) { dropTemplateSendMode(t) }},
			{name: "Template only", follow: "with delivery busy_send", template: true, options: "send_mode", advice: fromTmpl,
				recover: func(_ *testing.T, p *api.SpawnParams) { p.Delivery = ptr("busy_send") }, covered: true},
			{name: "both sources", follow: "call's default and Template left off", template: true,
				edit: func(p *api.SpawnParams) { p.ConfirmedDelivery = ptr(false) }, options: "send_mode, confirmed_delivery",
				advice:  "leave confirmed_delivery off the call and " + fromTmpl,
				recover: func(_ *testing.T, p *api.SpawnParams) { p.ConfirmedDelivery, p.Template = nil, "" }},
			// The call overrides the default the Template states: advice names
			// both, since the call alone without it would inherit the Template's.
			{name: "both sources, same default", follow: "left off the call and removed from the Template", template: true,
				edit: func(p *api.SpawnParams) { p.SendMode = ptr("steer_turn") }, options: "send_mode",
				advice: "leave send_mode off the call and " + fromTmpl,
				recover: func(t *testing.T, p *api.SpawnParams) {
					p.SendMode = nil
					dropTemplateSendMode(t)
				}},
		} {
			t.Run(op+"/"+tc.name+"/"+tc.follow, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				e := newReuseEnv(t)
				c, _ := e.client(t)
				r := e.seedReusable(t, agentGone, reuseRowSpec{Bare: true, Opts: []apitest.SpawnOption{apitest.WithTemplateName(deliveryPriorTemplate)}})
				p := deliveryParams(t, r, op)
				p.Delivery = ptr("typed")
				if tc.template {
					p.Template = "follow"
					if _, err := apitest.SeedTemplate(mustTemplatesDir(t), "follow", apitest.TemplateBody(withSendMode)); err != nil {
						t.Fatal(err)
					}
				}
				if tc.edit != nil {
					tc.edit(&p)
				}
				err := e.refuseLaunch(t, c, r, p, tc.options)
				adviceAssertAdvice(t, err, api.ErrCantSend, tc.advice)
				if want := head + tc.options + done + tc.advice; errText(err) != want {
					t.Errorf("error = %q\nwant %q", errText(err), want)
				}
				tc.recover(t, &p)
				res, err := c.Spawn(p)
				if err != nil {
					t.Fatalf("literal recovery: %v", err)
				}
				want := store.BusySendNotCovered
				if tc.covered {
					want = store.BusySendCovered
				}
				if got := busyFacts(t, e.dbPath, res.InstanceID).Coverage; got != want {
					t.Errorf("recovered launch coverage = %s; want %s", got, want)
				}
			})
		}
	}
}

// deliveryParams is a Claude launch for r: its reuse, or for op "spawn" a
// fresh spawn of a new id; both pre-trust in r's trust directory, which
// snapshotBusy reads.
func deliveryParams(t *testing.T, r reuseRow, op string) api.SpawnParams {
	t.Helper()
	p := reuseParams(t, r, reuseRequest{})
	p.Delivery = nil // The caller tests delivery resolution, including omission.
	if op == "spawn" {
		p.InstanceID, p.ReuseFinished, p.TmuxSessionName, p.CWD = "typed-"+uuid.NewString()[:8], false, "", t.TempDir()
	}
	return p
}

// deliveryPriorTemplate is the Template on record a delivery test seeds on a
// reusable row (apitest.WithTemplateName), which a reuse replaces or clears.
const deliveryPriorTemplate = "Prior.Template"

// refuseLaunch runs p on c and returns its error, failing unless it is
// refused agent_not_covered naming options with nothing written: r (seeded
// with Template on record deliveryPriorTemplate, so the unchanged-row check
// covers a retained name) and the busy-send records as before, no row, tmux
// call or trail record, and no trust, launch or Template file.
func (e *killEnv) refuseLaunch(t *testing.T, c *api.Client, r reuseRow, p api.SpawnParams, options string) error {
	t.Helper()
	before, files := e.snapshotBusy(t, "spawn", r.resumeRow), delegateFiles(t, os.Getenv("HOME"))
	if before.cols.TemplateName != deliveryPriorTemplate {
		t.Fatalf("arrangement: %s's Template on record = %#v; want %q", r.ID, before.cols.TemplateName, deliveryPriorTemplate)
	}
	_, err := c.Spawn(p)
	assertCantSend(t, err, options)
	e.assertBusyRefused(t, before, "")
	if got := delegateFiles(t, os.Getenv("HOME")); !reflect.DeepEqual(got, files) {
		t.Error("refused launch changed launch or Template files")
	}
	return err
}

// mustTemplatesDir adapts the error-returning path API for valid-HOME fixtures.
func mustTemplatesDir(t *testing.T) string {
	t.Helper()
	dir, err := config.TemplatesDir()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// b.xdb/TR1: the shared fresh/reuse API boundary attaches adapter details even
// when an ordinary create backend returns the defensive typed refusal.
func TestSpawnAdapterUnavailableAtCreate(t *testing.T) {
	// Serial: the fixture owns HOME and the shared trail.
	for _, reuse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reuse=%t", reuse), func(t *testing.T) {
			withTempHome(t)
			e := newReuseEnv(t)
			carrier := &selectedResumeTmux{Recorder: e.rec, createErr: &launchenv.UnavailableError{}}
			cfg := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(cfg, []byte("[defaults]\ninject_help_hook = false\n"), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := api.New(api.Options{StorePath: e.dbPath, ConfigPath: cfg, TmuxClient: carrier})
			if err != nil {
				t.Fatalf("open create-refusal client failed (%T)", err)
			}
			t.Cleanup(func() { _ = c.Close() })
			api.SetClockForTest(c, e.clock.Now)
			api.SetProcCheckerForTest(c, e.pc)
			params := api.SpawnParams{Agent: "claude", Delivery: ptr("busy_send"), InstanceID: "adapter-" + uuid.NewString(), CWD: t.TempDir(), NoPreTrust: true}
			var before apitest.SpawnColumns
			if reuse {
				r := e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour})
				params = reuseParams(t, r, reuseRequest{NoPreTrust: true})
				params.Delivery = ptr("busy_send")
				before = e.columns(t, r.ID)
			}
			_, err = c.Spawn(params)
			var unavailable *launchenv.UnavailableError
			if !errors.As(err, &unavailable) || carrier.createCalls != 1 || len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
				t.Fatalf("create refusal lost its identity or did not reach the backend (%T)", err)
			}
			assertLaunchPreparationRefusal(t, err, "launch_adapter_unavailable")
			if reuse {
				before.LaunchStartedAt = nil
				before.RowVersion = before.RowVersion.(int64) + 2
				e.assertRowUnchanged(t, params.InstanceID, before)
			} else {
				row := e.columns(t, params.InstanceID)
				if row.State != store.StatePending || row.LaunchOwnerPID != nil || row.LaunchOwnerStarttime != nil || row.LaunchOwnerPIDNS != nil {
					t.Fatal("fresh create refusal did not retain pending state and release the owner")
				}
			}
		})
	}
}
