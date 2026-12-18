package main_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/google/uuid"
)

// b.rdy: the real CLI must expose the definite refusal as exit 1 and the
// complete error envelope, even when the target transcript is unavailable.
func TestResumeSessionInUseCLI(t *testing.T) {
	home := t.TempDir()
	id, holder, session := "resume-"+uuid.NewString(), "holder-"+uuid.NewString(), "session-"+uuid.NewString()
	for i, row := range []struct{ id, state string }{{id, store.StateEnded}, {holder, store.StateWorking}} {
		if _, err := apitest.SeedSpawn(stateDB(home), row.id, row.state, t.TempDir(), "off", session, i == 0); err != nil {
			t.Fatal(err)
		}
	}
	before := rowColumns(t, home, id)
	got := cliErrorEnvelope(t, home, "resume", "--instance-id", id, "--delivery", "typed")
	if string(got["err_name"]) != `"ErrSessionInUse"` {
		t.Errorf("err_name=%s; want ErrSessionInUse", got["err_name"])
	}
	var details map[string]string
	if err := json.Unmarshal(got["err_details"], &details); err != nil {
		t.Fatalf("err_details=%s: %v", got["err_details"], err)
	}
	want := map[string]string{"session_id": session, "holder_instance_id": holder, "holder_state": store.StateWorking}
	if !reflect.DeepEqual(details, want) {
		t.Errorf("err_details=%v; want %v", details, want)
	}
	if after := rowColumns(t, home, id); !reflect.DeepEqual(after, before) {
		t.Errorf("refusal changed target: %+v", after)
	}
}
