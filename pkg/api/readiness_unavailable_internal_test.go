package api

import (
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
)

type readinessGateStore struct{}

func (readinessGateStore) StoreID() string { panic("ineligible row requested launch-file identity") }

func TestReadinessUnavailableCheapGate(t *testing.T) {
	t.Parallel()
	for _, row := range []Spawn{
		{Agent: "claude", State: "pending", Identity: store.LaunchIdentity{Token: "token"}},
		{Agent: "codex", State: "waiting", ReportedState: "pending", Identity: store.LaunchIdentity{Token: "token"}},
		{Agent: "codex", State: "pending"},
	} {
		if got := readinessUnavailable(readinessGateStore{}, row); got != "" {
			t.Fatalf("ineligible reason = %q", got)
		}
	}
	if got := readinessUnavailable(struct{}{}, Spawn{Agent: "codex", State: "pending", Identity: store.LaunchIdentity{Token: "token"}}); got != "" {
		t.Fatalf("identity-less store reason = %q", got)
	}
}
