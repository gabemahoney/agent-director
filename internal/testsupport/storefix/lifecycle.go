package storefix

import (
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
)

// SeedRawLifecycleState changes only a seeded row's raw lifecycle state
// (reusable fixture). Use it for deliberately inconsistent lifecycle snapshots,
// such as a competing state observation with existing delivery metadata. It
// performs no hook, evidence rebuild, launch-end cleanup or wait refresh; tests
// of those effects must use the actual guarded lifecycle writers instead.
func SeedRawLifecycleState(t *testing.T, dbPath, instanceID, state string) {
	t.Helper()
	if !store.IsLiveState(state) && state != store.StateEnded && state != store.StateMissing {
		t.Fatalf("storefix.SeedRawLifecycleState: invalid state %q", state)
	}
	raw := openRawStore(t, dbPath, "SeedRawLifecycleState")
	defer func() { _ = raw.Close() }()
	r, err := raw.Exec(`UPDATE spawns SET state=? WHERE instance_id=?`, state, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("storefix.SeedRawLifecycleState(%s): changed %d rows, %v; want one", instanceID, n, err)
	}
}
