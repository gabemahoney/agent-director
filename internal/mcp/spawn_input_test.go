package mcp_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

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
			get := toolText(t, callTool(t, e.d, "get", paramJSON(t, map[string]any{"instance_id": id})))
			apitest.CheckNotesRead(t, []byte(get), id, tc.want)
			var many struct {
				Spawns   []json.RawMessage `json:"spawns"`
				NotFound []string          `json:"not_found"`
			}
			text := toolText(t, callTool(t, e.d, "get_many", paramJSON(t, map[string]any{"instance_ids": []string{id}})))
			if err := json.Unmarshal([]byte(text), &many); err != nil || len(many.Spawns) != 1 || len(many.NotFound) != 0 {
				t.Fatalf("get_many = %s, %v", text, err)
			}
			apitest.CheckNotesRead(t, many.Spawns[0], id, tc.want)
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
