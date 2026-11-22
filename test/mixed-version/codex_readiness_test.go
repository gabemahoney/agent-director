package mixedversion_test

import (
	"os"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/google/uuid"
)

// b.e37: the existing retained-generation fixture reads candidate-written
// agent_log evidence without changing its permanent core. Both generations
// are built from current source: this is NOT older-source decoder qualification.
func TestMixedVersionCodexReadiness(t *testing.T) {
	f := newFixture(t)
	before := value[map[string]string](t, f.drivers[0].call("identity", nil))
	identity, err := apitest.ContextWriter(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	id, err := apitest.SeedSpawn(f.db, "readiness-"+uuid.NewString(), store.StatePending, f.home, "off", "", false,
		apitest.WithLaunchIdentity(identity), apitest.WithAgent(store.AgentCodex), apitest.WithNoPID(), apitest.WithProcStarttime(""))
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(f.db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	row, err := s.GetSpawn(id)
	if err != nil {
		t.Fatal(err)
	}
	sample := store.CodexReadinessSample{InstanceID: id, Snapshot: row.Snapshot, Identity: row.Identity,
		LifeNumber: row.LifeNumber, ObservationVersion: row.ObservationVersion, PermissionEpoch: row.PermissionEpoch}
	if applied, err := s.MarkCodexReadySample(sample, 0); err != nil || !applied {
		t.Fatalf("candidate write=%v %v", applied, err)
	}
	written, err := s.GetSpawn(id)
	if err != nil {
		t.Fatal(err)
	}
	for i, g := range f.b.generations {
		t.Run(g.name, func(t *testing.T) {
			get := f.caller(t, i, "cli")
			got := value[map[string]any](t, get("get", map[string]any{"instance_id": id}))
			exact(t, got["state"], "waiting")
			confirmations, ok := got["confirmations"].(map[string]any)
			if !ok {
				t.Fatalf("missing confirmations: %v", got)
			}
			state, ok := confirmations["state"].(map[string]any)
			if !ok {
				t.Fatalf("missing state confirmation: %v", got)
			}
			exact(t, state["source"], "agent_log")
			exact(t, state["status"], "confirmed")
			exact(t, value[map[string]string](t, f.drivers[i].call("identity", nil)), before)
		})
	}
	after, err := s.GetSpawn(id)
	if err != nil {
		t.Fatal(err)
	}
	exact(t, after.StateEvidence, written.StateEvidence)
	exact(t, after.SessionID, "")
	exact(t, after.JSONLPath, "")
	if after.CodexStartup != nil {
		t.Fatal("readers manufactured startup provenance")
	}
}
