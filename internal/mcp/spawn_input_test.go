package mcp_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

const mcpNotesMarker = "PRIVATE-NOTES-mcp-oxn-93d"

// b.oxn: real tools/call framing must not normalize valid Notes bytes.
func TestToolsCallSpawnNotesRoundTrip(t *testing.T) {
	prefix := mcpNotesMarker + "\n雪�"
	boundary := prefix + strings.Repeat("é", (1024-len(prefix))/2) + strings.Repeat(" ", (1024-len(prefix))%2)
	for _, tc := range []struct{ name, raw, want string }{
		{"supplied", fmt.Sprintf("%q", mcpNotesMarker), mcpNotesMarker},
		{"absent", "", ""},
		{"empty", `""`, ""},
		{"surrogate pair", `"` + mcpNotesMarker + `\ud83d\ude00"`, mcpNotesMarker + "😀"},
		{"literal replacement", `"` + mcpNotesMarker + `�"`, mcpNotesMarker + "�"},
		{"1024 bytes", "", boundary},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, config := newReuseParamEnv(t)
			args := spawnArgs(t, t.TempDir(), config, nil)
			raw := tc.raw
			if tc.name == "1024 bytes" {
				b, err := json.Marshal(tc.want)
				if err != nil {
					t.Fatal(err)
				}
				raw = string(b)
			}
			if raw != "" {
				args = strings.TrimSuffix(args, "}") + `,"notes":` + raw + `}`
			}
			line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"spawn","arguments":` + args + "}}\n"
			resp, diagnostics := runRawRequest(t, e.d, line)
			result := toolResult(t, resp)
			var id string
			if err := json.Unmarshal(result["instance_id"], &id); err != nil || id == "" {
				t.Fatalf("spawn result = %v", result)
			}
			if strings.Contains(diagnostics, mcpNotesMarker) {
				t.Errorf("Notes in server diagnostics: %q", diagnostics)
			}
			assertCreates(t, e.rec)
			checkMCPNotes(t, e, id, tc.want)
		})
	}
}

// b.oxn: raw UTF-8/surrogates are refused before decoder repair; valid JSON
// carrying NUL/oversize reaches the common rules, with safe wire errors/logs.
func TestToolsCallSpawnNotesRefusals(t *testing.T) {
	for _, tc := range []struct{ name, raw, rule string }{
		{"invalid byte", `"` + mcpNotesMarker + "\xff\"", "invalid_utf8"},
		{"high surrogate", `"` + mcpNotesMarker + `\ud800"`, "invalid_utf8"},
		{"low surrogate", `"` + mcpNotesMarker + `\udfff"`, "invalid_utf8"},
		{"escaped NUL", `"` + mcpNotesMarker + `\u0000"`, "nul_byte"},
		{"too long", `"` + mcpNotesMarker + strings.Repeat("x", 1025-len(mcpNotesMarker)) + `"`, "too_long"},
		{"UTF-8 before NUL and length", `"` + mcpNotesMarker + `\ud800\u0000` + strings.Repeat("x", 1024) + `"`, "invalid_utf8"},
		{"NUL before length", `"` + mcpNotesMarker + `\u0000` + strings.Repeat("x", 1024) + `"`, "nul_byte"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, config := newReuseParamEnv(t)
			args := strings.TrimSuffix(spawnArgs(t, t.TempDir(), config, nil), "}") + `,"notes":` + tc.raw + `}`
			line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"spawn","arguments":` + args + "}}\n"
			resp, diagnostics := runRawRequest(t, e.d, line)
			data := toolErrorData(t, resp)
			want := fmt.Sprintf("ErrInvalidNotes: rule %s (limit 1024 bytes)", tc.rule)
			if resp.Error.Code != -32000 || data.ErrName != "ErrInvalidNotes" || data.ErrDescription != want || resp.Error.Message != want {
				t.Errorf("Notes refusal = %+v, data=%+v", resp.Error, data)
			}
			details, err := json.Marshal(data.ErrDetails)
			var object map[string]any
			if err != nil || json.Unmarshal(details, &object) != nil || len(object) != 2 || object["rule"] != tc.rule || object["limit_bytes"] != float64(1024) {
				t.Errorf("Notes details = %s, %v", details, err)
			}
			if strings.Contains(diagnostics+data.ErrDescription+resp.Error.Message, mcpNotesMarker) || diagnostics != "mcp: tools/call spawn → ErrInvalidNotes: "+want+"\n" {
				t.Errorf("unsafe/unobserved diagnostic: %q", diagnostics)
			}
			assertNothingCreated(t, e.d, e.rec)
		})
	}
}

// TestToolsCallSpawnTemplateUnreadable covers b.tnw: the live MCP tool keeps
// the loader's actionable error name in error data and launches nothing.
func TestToolsCallSpawnTemplateUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read mode-000 Templates; run as an unprivileged user")
	}
	e, c := newReuseParamEnv(t)
	dir, err := config.EnsureTemplatesDir()
	if err != nil {
		t.Fatal(err)
	}
	delivery := "typed"
	path, err := apitest.SeedTemplate(dir, "UNREADABLE",
		apitest.TemplateBody(apitest.TemplateFields{Agent: "claude", Delivery: &delivery}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}

	resp := callTool(t, e.d, "spawn", spawnArgs(t, t.TempDir(), c, map[string]any{"template": "UNREADABLE", "delivery": "typed"}))

	data := toolErrorData(t, resp)
	if data.ErrName != "ErrTemplateUnreadable" || !strings.Contains(data.ErrDescription, "UNREADABLE") || data.ErrDetails != nil {
		t.Errorf("error data = %+v; want ErrTemplateUnreadable naming the Template, without err_details", data)
	}
	if resp.Error.Code != -32000 || resp.Error.Message != data.ErrDescription || resp.Result != nil {
		t.Errorf("response = %+v; want a -32000 error with the description and no result", resp)
	}
	assertNothingCreated(t, e.d, e.rec)
}

// TestToolsCallSpawnRejectsControlCharacterID (SR-9.1, AC-SPN-02): a spawn
// whose id holds a control character is ErrInvalidFlags with the Client's
// description, which never echoes the id, and nothing is created. Each control
// character, and the reuse opt-in alongside, is pkg/api's
// TestSpawnRejectsControlCharacterInstanceID.
func TestToolsCallSpawnRejectsControlCharacterID(t *testing.T) {
	const id = "mcp-head\nmcp-tail"
	e, c := newReuseParamEnv(t)

	resp := callTool(t, e.d, "spawn", spawnArgs(t, t.TempDir(), c, map[string]any{"instance_id": id}))

	data := toolErrorData(t, resp)
	if data.ErrName != "ErrInvalidFlags" {
		t.Errorf("err_name = %q; want ErrInvalidFlags", data.ErrName)
	}
	apitest.AssertDescription(t, data.ErrDescription, apitest.DescInstanceIDControlChar(id))
	for _, text := range []string{data.ErrDescription, resp.Error.Message} {
		if strings.Contains(text, "mcp-head") || strings.Contains(text, "mcp-tail") {
			t.Errorf("error text %q contains the instance id", text)
		}
	}
	assertNothingCreated(t, e.d, e.rec)
}

// b.oxn: each caller can replace and clear exact Notes through tools/call.
func TestToolsCallSetNotesRoundTrip(t *testing.T) {
	const id = "mcp-set-notes-target"
	prefix := mcpNotesMarker + "\n雪�"
	boundary := prefix + strings.Repeat("é", (1024-len(prefix))/2) + strings.Repeat(" ", (1024-len(prefix))%2)
	for _, caller := range []string{"another-agent", id, ""} {
		t.Run("caller="+caller, func(t *testing.T) {
			e := newEnv(t)
			e.seed(t, id, "ended", apitest.WithNotes("prior Notes"))
			t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", caller)
			for _, tc := range []struct{ name, raw, want string }{
				{"boundary", "", boundary},
				{"surrogate pair", "\"" + mcpNotesMarker + `\ud83d\ude00"`, mcpNotesMarker + "😀"},
				{"clear", `""`, ""},
			} {
				t.Run(tc.name, func(t *testing.T) {
					raw := tc.raw
					if tc.name == "boundary" {
						b, err := json.Marshal(tc.want)
						if err != nil {
							t.Fatal(err)
						}
						raw = string(b)
					}
					args := `{"instance_id":"` + id + `","notes":` + raw + "}"
					line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_notes","arguments":` + args + "}}\n"
					resp, diagnostics := runRawRequest(t, e.d, line)
					result := toolText(t, resp)
					if want := `{"instance_id":"` + id + `"}`; result != want {
						t.Errorf("set_notes result = %s; want %s", result, want)
					}
					if diagnostics != "" {
						t.Errorf("successful Notes diagnostics = %q; want empty", diagnostics)
					}
					checkMCPNotes(t, e, id, tc.want)
				})
			}
		})
	}
}

// b.oxn: raw Unicode is checked before typed decode; other Notes rules share
// the API validator. Every refusal must preserve previously stored Notes.
func TestToolsCallSetNotesRefusals(t *testing.T) {
	const id = "mcp-set-notes-target"
	for _, tc := range []struct{ name, raw, rule string }{
		{"invalid byte", "\"" + mcpNotesMarker + "\xff\"", "invalid_utf8"},
		{"high surrogate", `"` + mcpNotesMarker + `\ud800"`, "invalid_utf8"},
		{"low surrogate", `"` + mcpNotesMarker + `\udfff"`, "invalid_utf8"},
		{"before typed decode", `"` + mcpNotesMarker + `\ud800"`, "invalid_utf8"},
		{"escaped NUL", `"` + mcpNotesMarker + `\u0000"`, "nul_byte"},
		{"too long", `"` + mcpNotesMarker + strings.Repeat("x", 1025-len(mcpNotesMarker)) + `"`, "too_long"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.seed(t, id, "ended", apitest.WithNotes("retained Notes"))
			args := `{"instance_id":"` + id + `","notes":` + tc.raw + "}"
			if tc.name == "before typed decode" {
				args = `{"instance_id":7,"notes":` + tc.raw + "}"
			}
			line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_notes","arguments":` + args + "}}\n"
			resp, diagnostics := runRawRequest(t, e.d, line)
			data := toolErrorData(t, resp)
			want := fmt.Sprintf("ErrInvalidNotes: rule %s (limit 1024 bytes)", tc.rule)
			if resp.Error.Code != -32000 || data.ErrName != "ErrInvalidNotes" || data.ErrDescription != want || resp.Error.Message != want {
				t.Errorf("Notes refusal = %+v, data=%+v", resp.Error, data)
			}
			details, err := json.Marshal(data.ErrDetails)
			if err != nil || string(details) != fmt.Sprintf(`{"limit_bytes":1024,"rule":%q}`, tc.rule) {
				t.Errorf("Notes details = %s, %v", details, err)
			}
			if diagnostics != "mcp: tools/call set_notes → ErrInvalidNotes: "+want+"\n" || strings.Contains(diagnostics+data.ErrDescription+resp.Error.Message+string(details), mcpNotesMarker) {
				t.Errorf("unsafe/unobserved diagnostic: %q", diagnostics)
			}
			checkMCPNotes(t, e, id, "retained Notes")
		})
	}
}

// b.oxn: omitted/null never become a clear, while ordinary name/type
// admission retains its existing refusal instead of becoming a Notes error.
func TestToolsCallSetNotesPresence(t *testing.T) {
	const id = "mcp-set-notes-target"
	for _, tc := range []struct{ name, args, want string }{
		{"missing notes", `{"instance_id":"` + id + `"}`, "set-notes: notes is required"},
		{"null notes", `{"instance_id":"` + id + `","notes":null}`, "set-notes: notes is required"},
		{"missing target", `{"notes":"` + mcpNotesMarker + `"}`, "set-notes: instance_id is required"},
		{"null target", `{"instance_id":null,"notes":"` + mcpNotesMarker + `"}`, "set-notes: instance_id is required"},
		{"empty target", `{"instance_id":"","notes":"` + mcpNotesMarker + `"}`, "set-notes: instance_id is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.seed(t, id, "ended", apitest.WithNotes("retained Notes"))
			line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_notes","arguments":` + tc.args + "}}\n"
			resp, diagnostics := runRawRequest(t, e.d, line)
			data := toolErrorData(t, resp)
			want := "ErrInvalidFlags: " + tc.want
			if resp.Error.Code != -32000 || data.ErrName != "ErrInvalidFlags" || data.ErrDescription != want || resp.Error.Message != want {
				t.Errorf("presence refusal = %+v, data=%+v; want %q", resp.Error, data, want)
			}
			if diagnostics != "mcp: tools/call set_notes → ErrInvalidFlags: "+want+"\n" || strings.Contains(diagnostics+data.ErrDescription, mcpNotesMarker) {
				t.Errorf("unsafe/unobserved diagnostic: %q", diagnostics)
			}
			checkMCPNotes(t, e, id, "retained Notes")
		})
	}
}

// checkMCPNotes checks exact Notes through both public MCP read surfaces.
// Spawn, set_notes and future Notes boundary tests must reuse this.
func checkMCPNotes(t *testing.T, e *mcpEnv, id, want string) {
	t.Helper()
	get := toolText(t, callTool(t, e.d, "get", paramJSON(t, map[string]any{"instance_id": id})))
	apitest.CheckNotesRead(t, []byte(get), id, want)
	var many struct {
		Spawns   []json.RawMessage `json:"spawns"`
		NotFound []string          `json:"not_found"`
	}
	raw := toolText(t, callTool(t, e.d, "get_many", paramJSON(t, map[string]any{"instance_ids": []string{id}})))
	if err := json.Unmarshal([]byte(raw), &many); err != nil || len(many.Spawns) != 1 || many.NotFound == nil || len(many.NotFound) != 0 {
		t.Fatalf("get_many = %s, %v", raw, err)
	}
	apitest.CheckNotesRead(t, many.Spawns[0], id, want)
}
