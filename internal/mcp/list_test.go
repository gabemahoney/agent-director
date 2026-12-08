package mcp_test

import (
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"path/filepath"
	"testing"
)

// SR-8.1/8.2/8.5: exercise actual tools/call text, not a synthetic Full Row.
func TestLightListMCPContract(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	fixture := apitest.SeedLightListFixture(t, path)
	d := settleDispatcher(t, path, &apitest.SettleOnConfig)
	fixture.Check(t, path, func() []byte { return []byte(toolText(t, callTool(t, d, "list", `{}`))) }, func(ids []string) []byte {
		return []byte(toolText(t, callTool(t, d, "get_many", paramJSON(t, map[string]any{"instance_ids": ids}))))
	})
}

// TR-T3-1 / SR-8.1: retained fallback must survive actual tools/call text.
func TestLightListMCPRetainedCursor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	apitest.CheckRetainedCursorLightList(t, path, func() []byte {
		d := settleDispatcher(t, path, &apitest.SettleOnConfig)
		return []byte(toolText(t, callTool(t, d, "list", `{}`)))
	})
}
