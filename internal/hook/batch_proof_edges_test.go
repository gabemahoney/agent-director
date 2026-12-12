package hook_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"reflect"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.hb2: malformed attribution or an incomplete call set grants no proof;
// relay-off callbacks retain even matching historical relay evidence untouched.
func TestBatchProofCallbackExclusions(t *testing.T) {
	for _, variant := range []string{"null agent_id", "empty agent_id", "payload session differs", "missing call input", "empty call tool name", "relay off"} {
		t.Run(variant, func(t *testing.T) {
			var st *store.Store
			var db, id string
			changes := map[string]any{}
			if variant == "relay off" {
				e := newWakeEnv(t, store.StateWorking, apitest.WithRelayMode("off"))
				st, db, id = e.st, e.db, e.id
				changes["session_id"], changes["transcript_path"] = wakeSession, "/x/"+wakeSession+".jsonl"
			} else {
				st, db, id = batchProofRow(t, "allow")
			}
			// Seed a real relayed request, including on the relay-off row, to
			// ensure an off callback cannot prove retained relay evidence.
			r := batchProofRelay(t, st, id, batchProofPayload(t, "allow", "PermissionRequest", 0, changes), "allow", nil)
			switch variant {
			case "null agent_id":
				changes["agent_id"] = nil
			case "empty agent_id":
				changes["agent_id"] = ""
			case "payload session differs":
				changes["session_id"] = "a420f761-a507-42da-bbb4-4dff25fec1c2"
			case "missing call input", "empty call tool name":
				var p map[string]any
				if err := json.Unmarshal(batchProofPayload(t, "allow", "PostToolBatch", 0, nil), &p); err != nil {
					t.Fatal(err)
				}
				// A valid first call must not rescue a malformed sibling.
				bad := map[string]any{"tool_name": "Bash"}
				if variant == "empty call tool name" {
					bad = map[string]any{"tool_name": "", "tool_input": map[string]any{}}
				}
				changes["tool_calls"] = append(p["tool_calls"].([]any), bad)
			}
			before := mustGetSpawn(t, st, id)
			batchProofFire(t, st, id, batchProofPayload(t, "allow", "PostToolBatch", 0, changes), time.Now().Add(time.Second), func(hc *hook.HandleConfig) {
				if variant == "relay off" {
					hc.Env = envHook(id, "off")
				}
			})
			batchProofAssert(t, st, db, id, r, false)
			if after := mustGetSpawn(t, st, id); !reflect.DeepEqual(after, before) {
				t.Error("excluded batch changed the spawn")
			}
		})
	}
}

type batchProofFailureStore struct {
	*store.Store
	stage           string
	samples, proofs int
}

var batchProofInjectedError = errors.New("injected batch proof failure")

func (s *batchProofFailureStore) SampleClaudeBatch(id string) (*store.ClaudeBatchSample, error) {
	s.samples++
	if s.stage == "sample" {
		return nil, batchProofInjectedError
	}
	return s.Store.SampleClaudeBatch(id)
}

func (s *batchProofFailureStore) ProveClaudeBatch(string, store.HookGate, store.ClaudeBatchSample, []store.ClaudeBatchCall, time.Time, time.Time, func(store.PermissionRow) bool) (int64, error) {
	s.proofs++
	return 0, batchProofInjectedError
}

// b.hb2: a read/write failure in proof must not suppress or reorder the
// existing covered steer, emit a decision, or release the failed proof's hold.
func TestBatchProofFailurePreservesCoveredSteer(t *testing.T) {
	for _, stage := range []string{"sample", "write"} {
		t.Run(stage, func(t *testing.T) {
			e, r := batchProofCoveredEnv(t)
			st := &batchProofFailureStore{Store: e.st, stage: stage}
			var logs bytes.Buffer
			out := batchProofCoveredCallback(t, e, st, log.New(&logs, "", 0))
			want := "[agent-director: message 1 of 2]\nfirst note\n\n[agent-director: message 2 of 2]\nsecond note"
			if out != want {
				t.Errorf("steer = %q; want %q", out, want)
			}
			wantProofs := 0
			if stage == "write" {
				wantProofs = 1
			}
			if st.samples != 1 || st.proofs != wantProofs {
				t.Fatalf("error seam not exercised: samples=%d proofs=%d", st.samples, st.proofs)
			}
			if want := "hook: Claude batch proof (instance=" + e.id + "): injected batch proof failure\n"; logs.String() != want {
				t.Errorf("proof diagnostic = %q; want %q", logs.String(), want)
			}
			batchProofAssert(t, e.st, e.db, e.id, r, false)
		})
	}
}
