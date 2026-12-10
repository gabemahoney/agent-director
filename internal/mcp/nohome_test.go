package mcp_test

import (
	"fmt"
	"os"
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/internal/clisetup"
	api "github.com/gabemahoney/agent-director/pkg/api"
)

// b.n81: preserve the real setup cause through dispatcher wrapping and MCP's
// error data. Startup itself is covered by the CLI stderr tests.
func TestN81MCPNoHomeDetails(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	t.Setenv("HOME", "")
	client, cause := api.New(clisetup.APIOptions(clisetup.Overrides{}))
	if client != nil {
		client.Close()
	}
	if cause == nil {
		t.Fatal("missing HOME did not refuse setup")
	}
	err := fmt.Errorf("dispatcher: %w", clisetup.NewOpenError(cause))
	resp := callTool(t, &fakeDispatcher{err: err}, "list", `{}`)
	data := toolErrorData(t, resp)
	if resp.Error.Code != -32000 || data.ErrName != "ErrStoreOpen" || !reflect.DeepEqual(data.ErrDetails, map[string]any{"reason": "no_home"}) {
		t.Errorf("code=%d data=%+v; want ErrStoreOpen with reason=no_home", resp.Error.Code, data)
	}
	if entries, err := os.ReadDir(cwd); err != nil || len(entries) != 0 {
		t.Errorf("cwd changed: %v (%v)", entries, err)
	}
}
