package mcp_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/google/uuid"
)

// b.rdy: MCP uses the same ErrSessionInUse details as the CLI at -32000.
func TestResumeSessionInUseMCP(t *testing.T) {
	e := newEnv(t)
	id, holder, session := "resume-"+uuid.NewString(), "holder-"+uuid.NewString(), "session-"+uuid.NewString()
	for _, row := range []struct{ id, state string }{{id, store.StateEnded}, {holder, store.StateWorking}} {
		if _, err := apitest.SeedSpawn(e.storePath, row.id, row.state, t.TempDir(), "off", session, false); err != nil {
			t.Fatal(err)
		}
	}
	before := readColumns(t, e.storePath, id)
	resp := callTool(t, e.d, "resume", paramJSON(t, map[string]any{"instance_id": id, "delivery": "typed"}))
	data := toolErrorData(t, resp)
	if resp.Error.Code != -32000 || data.ErrName != "ErrSessionInUse" {
		t.Errorf("error=%+v; want -32000 ErrSessionInUse", resp.Error)
	}
	raw, err := json.Marshal(data.ErrDetails)
	if err != nil {
		t.Fatal(err)
	}
	var details map[string]string
	if err := json.Unmarshal(raw, &details); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"session_id": session, "holder_instance_id": holder, "holder_state": store.StateWorking}
	if !reflect.DeepEqual(details, want) {
		t.Errorf("err_details=%s; want %v", raw, want)
	}
	if after := readColumns(t, e.storePath, id); !reflect.DeepEqual(after, before) {
		t.Errorf("refusal changed target: %+v", after)
	}
	if len(e.rec.Calls())+len(e.rec.SocketCalls()) != 0 {
		t.Error("early refusal reached tmux")
	}
}
