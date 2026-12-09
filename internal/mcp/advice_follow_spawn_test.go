package mcp_test

// advice_follow_spawn_test.go copies, over MCP and literally, the reuse
// opt-in name that advice an MCP caller sees gives (b.fji I4, b.c4u): the
// tools/list descriptions of spawn and kill (live-row step 6, inventory C11)
// and the held-name ErrTmuxUnresponsive (A4) each say
// "reuse_finished (--reuse-finished on the CLI)", and the name before the
// parenthesis is the spawn tool's parameter. It copies the list hint's
// session-name parameter the same way (I5, b.ro3).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/mcp"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// advSpawnDir is the base name of the spawn's cwd, so the default session
// name its create asks for is known: <advSpawnDir>-<id[:8]>.
const advSpawnDir = "advwork"

// advAgentArg is the agent the advice that follows advReuseCLIParen asks for,
// as the MCP spawn param it names: a description says "and the row's agent",
// so the caller reads the row's agent from get; a runtime error for a known
// spawn says "and agent <name> (--agent <name> on the CLI)", the name given.
func advAgentArg(t *testing.T, e *mcpEnv, advice, id string) string {
	t.Helper()
	if _, rest, ok := strings.Cut(advice, advReuseCLIParen+" and agent "); ok {
		name := strings.Fields(rest)[0]
		if !strings.HasPrefix(rest, name+" (--agent "+name+" on the CLI)") {
			t.Fatalf("advice %q: agent %s is not followed by its CLI spelling", advice, name)
		}
		return name
	}
	if !strings.Contains(advice, advReuseCLIParen+" and the row's agent") {
		t.Fatalf("advice %q names no agent after %q", advice, advReuseCLIParen)
	}
	var agent string
	if err := json.Unmarshal(callToolText(t, e.d, "get", paramJSON(t, map[string]any{"instance_id": id}))["agent"], &agent); err != nil || agent == "" {
		t.Fatalf("get %s agent = %q (%v); want the row's agent", id, agent, err)
	}
	return agent
}

// advToolDescription is tool's description as tools/list shows it.
func advToolDescription(t *testing.T, d mcp.Dispatcher, tool string) string {
	t.Helper()
	resp := runOne(t, d, mcp.Request{JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: "tools/list"})
	if resp == nil || resp.Error != nil {
		t.Fatalf("tools/list failed: %+v", resp)
	}
	var got struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tools"`
	}
	body, _ := json.Marshal(resp.Result)
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("parse tools/list: %v", err)
	}
	for _, tt := range got.Tools {
		if tt.Name == tool {
			return tt.Description
		}
	}
	t.Fatalf("tools/list has no %s tool: %s", tool, body)
	return ""
}

// advReuseCLIParen is what follows the reuse opt-in's MCP name in shared advice.
const advReuseCLIParen = " (--reuse-finished on the CLI)"

// advOptInName is the name the advice gives the reuse opt-in: the word just
// before advReuseCLIParen.
func advOptInName(t *testing.T, advice string) string {
	t.Helper()
	i := strings.Index(advice, advReuseCLIParen)
	if i < 0 {
		t.Fatalf("advice %q names no opt-in before %q", advice, advReuseCLIParen)
	}
	words := strings.Fields(advice[:i])
	return words[len(words)-1]
}

// TestAdviceFollow_I4_MCPLiteralReuseSpelling: I4 spawn's "spawn the id again with reuse_finished (--reuse-finished on the CLI)
// and the row's agent", kill's (C11 step 6) "otherwise spawn with reuse_finished (--reuse-finished on the CLI) and the row's
// agent, which get shows" and A4's "the reuse opt-in reuse_finished (--reuse-finished on the CLI) and agent claude (--agent claude on the CLI)",
// the names before the parentheses copied literally into an MCP spawn's arguments (the row's agent read with get where the
// text says so) once the held name is free and the row ended (no session id). delete's F1 text left with delete (b.vqr).
func TestAdviceFollow_I4_MCPLiteralReuseSpelling(t *testing.T) {
	cases := []struct {
		name, phrase    string
		relookupTimeout bool   // the re-lookup times out (A4's ErrTmuxUnresponsive); else the no-valid-id conflict
		wantErr         string // the held-name refusal
		tool            string // the tool whose tools/list description carries phrase; "" for the error's description
	}{
		{"spawn description",
			"then, if refused for a held name, spawn the id again with reuse_finished (--reuse-finished on the CLI) and the row's agent",
			false, "ErrTmuxSessionConflict", "spawn"},
		{"kill description's live-row step 6",
			"6. Then resume the row if it has a session id and the caller wants the conversation back; otherwise spawn with " +
				"reuse_finished (--reuse-finished on the CLI) and the row's agent, which get shows; callers whose ids agent-director mints spawn fresh. For Claude, state delivery busy_send or typed in the Template or on the call.",
			false, "ErrTmuxSessionConflict", "kill"},
		{"held-name error",
			"a retry with this id uses the reuse opt-in reuse_finished (--reuse-finished on the CLI) and agent claude (--agent claude on the CLI) and delivery busy_send or typed in the Template or on the call once the name is free",
			true, "ErrTmuxUnresponsive", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, c := newReuseParamEnv(t)
			id := "i4-" + uuid.NewString()[:8]
			cwd := filepath.Join(t.TempDir(), advSpawnDir)
			if err := os.Mkdir(cwd, 0o700); err != nil {
				t.Fatalf("mkdir %s: %v", cwd, err)
			}
			const holder = "$4"
			e.rec.SeedSessions(e.socket, tmuxfix.SeedSession{ID: holder, Name: advSpawnDir + "-" + id[:8]})
			if tc.relookupTimeout {
				lookups := 0
				e.rec.AfterCall(tmux.CallLookup, func(tmuxfix.SocketCall, error) {
					if lookups++; lookups == 1 { // the label scan's; the next is the re-lookup
						e.rec.Script(e.socket, tmuxfix.Script{Failure: tmux.FailTimeout, Times: 1}, tmux.CallLookup)
					}
				})
			}

			data := toolErrorData(t, callTool(t, e.d, "spawn", spawnArgs(t, cwd, c, map[string]any{"instance_id": id})))

			if data.ErrName != tc.wantErr {
				t.Fatalf("err_name = %q (%s); want %s", data.ErrName, data.ErrDescription, tc.wantErr)
			}
			advice := data.ErrDescription
			if tc.tool != "" {
				advice = advToolDescription(t, e.d, tc.tool)
			}
			if !strings.Contains(advice, tc.phrase) {
				t.Fatalf("advice %q\nwant it to carry %q", advice, tc.phrase)
			}
			key := advOptInName(t, advice)
			agent := advAgentArg(t, e, advice, id)
			if cols := readColumns(t, e.storePath, id); cols.State != store.StateEnded {
				t.Fatalf("row state = %v; want ended", cols.State)
			}
			if err := e.rec.KillSessionID(e.socket, holder); err != nil { // a human ends it, or it exits: the name is free
				t.Fatalf("KillSessionID(%s): %v", holder, err)
			}

			resp := callTool(t, e.d, "spawn", spawnArgs(t, cwd, c, map[string]any{"instance_id": id, key: true, "agent": agent}))

			if resp == nil || resp.Error != nil {
				got := "no response"
				if resp != nil {
					got = resp.Error.Message
				}
				t.Fatalf("spawn with %q: true = %s; want the reuse to launch", key, got)
			}
			if cols := readColumns(t, e.storePath, id); cols.State != store.StatePending || cols.Agent != agent {
				t.Errorf("row state, agent = %v, %v; want pending, %s", cols.State, cols.Agent, agent)
			}
		})
	}
}

// advListHintTail ends the list hint "list <param> ... shows whether a row
// uses a session name" that every "a human must look" refusal closes with.
const advListHintTail = " shows whether a row uses a session name"

// advListParamName is the parameter the list hint in desc names: the word
// just after its "list ".
func advListParamName(t *testing.T, desc string) string {
	t.Helper()
	i := strings.Index(desc, advListHintTail)
	j := strings.LastIndex(desc[:max(i, 0)], "list ")
	if i < 0 || j < 0 {
		t.Fatalf("description %q carries no list hint ending %q", desc, advListHintTail)
	}
	return strings.Fields(desc[j+len("list ") : i])[0]
}

// TestAdviceFollow_I5_MCPLiteralListSessionName: I5 "list tmux_session_name (--tmux-session-name on the CLI)
// shows whether a row uses a session name", closing an MCP spawn's held-name ErrTmuxSessionConflict: the word
// after "list", copied literally into an MCP list's arguments with the refused name, lists that spawn's row only.
func TestAdviceFollow_I5_MCPLiteralListSessionName(t *testing.T) {
	const phrase = "list tmux_session_name (--tmux-session-name on the CLI) shows whether a row uses a session name"
	e, c := newReuseParamEnv(t)
	id := "i5-" + uuid.NewString()[:8]
	cwd := filepath.Join(t.TempDir(), advSpawnDir)
	if err := os.Mkdir(cwd, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", cwd, err)
	}
	name := advSpawnDir + "-" + id[:8]
	e.rec.SeedSessions(e.socket, tmuxfix.SeedSession{ID: "$4", Name: name})
	seedFinished(t, e, "i5-other", store.StateEnded, apitest.WithTmuxSessionName(name+"-other"))

	data := toolErrorData(t, callTool(t, e.d, "spawn", spawnArgs(t, cwd, c, map[string]any{"instance_id": id})))

	if data.ErrName != "ErrTmuxSessionConflict" {
		t.Fatalf("err_name = %q (%s); want ErrTmuxSessionConflict", data.ErrName, data.ErrDescription)
	}
	if !strings.Contains(data.ErrDescription, phrase) {
		t.Errorf("advice %q\nwant it to carry %q", data.ErrDescription, phrase)
	}
	key := advListParamName(t, data.ErrDescription)

	args := paramJSON(t, map[string]any{key: name})
	if resp := callTool(t, e.d, "list", args); resp != nil && resp.Error != nil {
		t.Fatalf("list %s = %s; want the rows using that session name", args, resp.Error.Message)
	}
	var rows []struct {
		ID string `json:"instance_id"`
	}
	if err := json.Unmarshal(callToolText(t, e.d, "list", args)["spawns"], &rows); err != nil {
		t.Fatalf("parse list spawns: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != id {
		t.Errorf("list %s=%q = %+v; want only %s", key, name, rows, id)
	}
}
