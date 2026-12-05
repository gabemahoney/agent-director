package mcp_test

// agent_param_test.go pins the MCP side of the agent param (SR-2.1): spawn's
// reaches the row and the get and list results, a make_template writes it, and
// agent_args are inherited from a template of the same agent. The refusals,
// the check order and the codex stop are pkg/api's and internal/spawn's; the
// wrong-shape refusal is TestMCPParamParity's and the advice the refusals give
// is TestAdviceFollow_I9 and I10's.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/mcp"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// agentSpawnArgs marshals spawn's arguments as spawnArgs does, but with no
// agent unless extra gives one.
func agentSpawnArgs(t *testing.T, cwd string, c ptConfig, extra map[string]any) string {
	t.Helper()
	args := map[string]any{"cwd": cwd, "extra_env": c.env()}
	for k, v := range extra {
		args[k] = v
	}
	return paramJSON(t, args)
}

// TestMCPSpawnAgentReachesRow: an MCP spawn's agent is recorded on its row, and
// the get and list tools show it; an unrecognized agent is
// ErrAgentInvalid naming it, with nothing created.
func TestMCPSpawnAgentReachesRow(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "cursor"} {
		t.Run(agent, func(t *testing.T) {
			e, c := newReuseParamEnv(t)
			configDir := filepath.Join(os.Getenv("HOME"), ".config", "agent-director")
			apitest.SeedErrPermissionRulesRefused(t, configDir)
			client, err := api.New(api.Options{StorePath: e.storePath, ConfigPath: filepath.Join(configDir, "config.toml"), TmuxClient: e.rec})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			e.d = mcp.NewLiveDispatcher(client)
			id := "agent-" + uuid.NewString()[:8]

			callToolText(t, e.d, "spawn", spawnArgs(t, t.TempDir(), c, map[string]any{"instance_id": id, "agent": agent, "no_pre_trust": true}))

			if got := readColumns(t, e.storePath, id).Agent; got != agent {
				t.Errorf("row agent = %v; want %s", got, agent)
			}
			if got := string(callToolText(t, e.d, "get", paramJSON(t, map[string]any{"instance_id": id}))["agent"]); got != `"`+agent+`"` {
				t.Errorf("get agent = %s; want %q", got, agent)
			}
			// Only a Claude spawn is covered (SR-9.1).
			wantCoverage := "not_covered"
			if agent == "claude" {
				wantCoverage = "covered"
			}
			get := callToolText(t, e.d, "get", paramJSON(t, map[string]any{"instance_id": id}))
			if string(get["busy_send"]) != `"`+wantCoverage+`"` {
				t.Errorf("get busy_send=%s; want %s", get["busy_send"], wantCoverage)
			}
			many := callToolText(t, e.d, "get_many", paramJSON(t, map[string]any{"instance_ids": []string{id}}))
			var coverageRows []struct {
				BusySend string `json:"busy_send"`
			}
			if err := json.Unmarshal(many["spawns"], &coverageRows); err != nil || len(coverageRows) != 1 || coverageRows[0].BusySend != wantCoverage {
				t.Fatalf("get-many coverage=%+v,%v; want %s", coverageRows, err, wantCoverage)
			}
			var rows []struct {
				Agent string `json:"agent"`
			}
			if err := json.Unmarshal(callToolText(t, e.d, "list", `{}`)["spawns"], &rows); err != nil || len(rows) != 1 || rows[0].Agent != agent {
				t.Errorf("list spawns = %+v (%v); want one row of agent %s", rows, err, agent)
			}
		})
	}
	t.Run("invalid", func(t *testing.T) {
		e, c := newReuseParamEnv(t)

		data := toolErrorData(t, callTool(t, e.d, "spawn", spawnArgs(t, t.TempDir(), c, map[string]any{"agent": "Claude"})))

		if want := `agent "Claude" (want claude, codex or cursor); for a Claude launch, also state delivery as busy_send or typed in the template or on the call`; data.ErrName != "ErrAgentInvalid" || !strings.Contains(data.ErrDescription, want) {
			t.Errorf("refusal = %s: %q; want ErrAgentInvalid carrying %q", data.ErrName, data.ErrDescription, want)
		}
		assertNothingCreated(t, e.d, e.rec)
	})
}

func TestMCPPaneOnlyContract(t *testing.T) {
	for _, agent := range []string{"droid", "opencode"} {
		t.Run(agent, func(t *testing.T) {
			e := newEnv(t)
			data := toolErrorData(t, callTool(t, e.d, "spawn", paramJSON(t, map[string]any{
				"agent": agent, "cwd": t.TempDir(), "agent_args": []string{"--model", "model"}})))
			if data.ErrName != "ErrExperimentalAgentDisabled" {
				t.Fatalf("spawn refusal=%+v", data)
			}
			assertNothingCreated(t, e.d, e.rec)
			id := "lane-" + uuid.NewString()[:8]
			e.seed(t, id, "pending", apitest.WithAgent(agent), apitest.WithNoSubagentTracking())
			for _, verb := range []string{"get", "status"} {
				got := callToolText(t, e.d, verb, paramJSON(t, map[string]any{"instance_id": id}))
				if string(got["integration_mode"]) != `"pane_only"` || string(got["state"]) != `"pending"` {
					t.Fatalf("%s=%v", verb, got)
				}
			}
			data = toolErrorData(t, callTool(t, e.d, "pause", paramJSON(t, map[string]any{"instance_id": id})))
			if data.ErrName != "ErrAgentCapabilityUnsupported" {
				t.Fatalf("pause refusal=%+v", data)
			}
		})
	}
}

// TestMCPMakeTemplateWritesAgent: a make_template's agent is written to the
// template file, and a spawn naming the template and giving no agent of its own
// takes the template's agent and inherits its agent_args.
func TestMCPMakeTemplateWritesAgent(t *testing.T) {
	e, c := newReuseParamEnv(t)
	var made struct {
		Path string `json:"path"`
	}
	text := toolText(t, callTool(t, e.d, "make_template", paramJSON(t, map[string]any{
		"name": "agent-tpl", "agent": "claude", "delivery": "busy_send", "agent_args": []string{"--model", "opus"}})))
	if err := json.Unmarshal([]byte(text), &made); err != nil {
		t.Fatalf("parse make_template result %q: %v", text, err)
	}
	if body, err := os.ReadFile(made.Path); err != nil || !strings.Contains(string(body), `agent = "claude"`) {
		t.Fatalf("template %s = %q (%v); want it to hold agent = \"claude\"", made.Path, body, err)
	}
	id := "agent-" + uuid.NewString()[:8]

	callToolText(t, e.d, "spawn", agentSpawnArgs(t, t.TempDir(), c, map[string]any{"template": "agent-tpl", "instance_id": id}))

	cols := readColumns(t, e.storePath, id)
	if cols.Agent != "claude" || cols.AgentArgs != `["--model","opus"]` {
		t.Errorf("row agent, agent_args = %v, %v; want claude, [\"--model\",\"opus\"]", cols.Agent, cols.AgentArgs)
	}
}

// TestMCPSpawnAgentArgsInheritance (SR-2.1): with a template of the agent it
// launches, an absent agent_args inherits the template's list and an explicitly
// empty one replaces it with none; with a template of another agent, an
// explicitly empty one is accepted and inherits nothing. (The refusal without
// the list is TestAdviceFollow_I10's.)
func TestMCPSpawnAgentArgsInheritance(t *testing.T) {
	cases := []struct {
		name          string
		templateAgent string
		agent         string
		agentArgs     any // the call's agent_args; nil for absent
		want          string
	}{
		{"absent inherits", config.AgentClaude, "claude", nil, `["--model","opus"]`},
		{"empty replaces", config.AgentClaude, "claude", []string{}, `[]`},
		{"empty against another agent's template inherits nothing", config.AgentCodex, "claude", []string{}, `[]`},
		{"Cursor absent inherits", "cursor", "cursor", nil, `["--model","opus"]`},
		{"Cursor empty replaces", "cursor", "cursor", []string{}, `[]`},
		{"Cursor foreign empty replaces", "claude", "cursor", []string{}, `[]`},
		{"Cursor nonempty exact replacement", "claude", "cursor", []string{"--mode=ask", "--", "--resume\n多行 🦋"}, `["--mode=ask","--","--resume\n多行 🦋"]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, c := newReuseParamEnv(t)
			seedTemplate(t, "tpl", apitest.TemplateFields{Agent: tc.templateAgent, AgentArgs: []string{"--model", "opus"}})
			id := "agent-" + uuid.NewString()[:8]
			extra := map[string]any{"template": "tpl", "agent": tc.agent, "instance_id": id}
			if tc.agent == "claude" {
				extra["delivery"] = "busy_send"
			}
			if tc.agentArgs != nil {
				extra["agent_args"] = tc.agentArgs
			}

			callToolText(t, e.d, "spawn", agentSpawnArgs(t, t.TempDir(), c, extra))

			if got := readColumns(t, e.storePath, id).AgentArgs; got != tc.want {
				t.Errorf("row agent_args = %v; want %s", got, tc.want)
			}
		})
	}
}

func TestMCPMissingHostCredential(t *testing.T) {
	e := newEnv(t)
	t.Setenv("OPENROUTER_API_KEY", "")
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[experimental]\nopencode = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := api.New(api.Options{StorePath: e.storePath, ConfigPath: path, TmuxClient: e.rec})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	data := toolErrorData(t, callTool(t, mcp.NewLiveDispatcher(client), "spawn", paramJSON(t, map[string]any{"agent": "opencode", "cwd": t.TempDir(), "agent_args": []string{"--model", "openrouter/model"}})))
	if data.ErrName != "ErrHostCredentialMissing" {
		t.Fatalf("credential refusal=%+v", data)
	}
}
