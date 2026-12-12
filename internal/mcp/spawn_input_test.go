package mcp_test

import (
	"os"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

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
