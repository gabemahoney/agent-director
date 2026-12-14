package mcp_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/internal/clisetup"
	"github.com/gabemahoney/agent-director/internal/mcp"
	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
	api "github.com/gabemahoney/agent-director/pkg/api"
)

// b.maz: embedded MCP can reach a real verb-time HOME refusal after New.
func TestBmazMCPLiveMakeTemplateNoHome(t *testing.T) {
	// Serial: newEnv and this table change process HOME and cwd.
	for _, home := range []string{"unset", "", "home-rel"} {
		t.Run(home, func(t *testing.T) {
			e := newEnv(t) // absolute config/store paths and NewLiveDispatcher
			cwd := cwdfix.Temp(t)
			bait := filepath.Join(cwd, "home-rel")
			if err := os.Mkdir(bait, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			if home == "unset" {
				if err := os.Unsetenv("HOME"); err != nil {
					t.Fatal(err)
				}
			}
			resp := callTool(t, e.d, mcp.ToolName("make-template"), `{"name":"bmaz","agent":"claude","delivery":"busy_send"}`)
			data := toolErrorData(t, resp)
			if resp.Error.Code != -32000 || data.ErrName != "ErrStoreOpen" || !reflect.DeepEqual(data.ErrDetails, map[string]any{"reason": "no_home"}) {
				t.Errorf("code=%d data=%+v; want -32000 ErrStoreOpen with exactly reason=no_home", resp.Error.Code, data)
			}
			assertNothingCreated(t, e.d, e.rec)
			if entries, err := os.ReadDir(cwd); err != nil || len(entries) != 1 || entries[0].Name() != "home-rel" {
				t.Errorf("verb changed cwd: %v, %v", entries, err)
			}
			if entries, err := os.ReadDir(bait); err != nil || len(entries) != 0 {
				t.Errorf("verb changed bait tree: %v, %v", entries, err)
			}
		})
	}
}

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
