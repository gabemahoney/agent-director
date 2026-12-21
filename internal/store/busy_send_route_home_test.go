package store

import (
	"errors"
	"path/filepath"
	"testing"
)

// CR-01's fail-closed rule rests on these edges: a wake endpoint yields its
// home only when it is exactly the endpoint of that store and token under an
// absolute home, the root included.
func TestBusySendWakeHomeEdges(t *testing.T) {
	t.Parallel()
	const storeID, token = "0123456789abcdef", "fedcba9876543210"
	home := t.TempDir()
	tail := filepath.Join("launch", storeID, token, BusySendWakeFile)
	under := func(h string) string {
		t.Helper()
		w, err := BusySendWakePathIn(h, storeID, token)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	for _, tc := range []struct {
		name, storeID, token, wake, want string
	}{
		{"home", storeID, token, under(home), home},
		{"root_home", storeID, token, under("/"), "/"},
		{"other_store", "aaaaaaaaaaaaaaaa", token, under(home), ""},
		{"other_token", storeID, "bbbbbbbbbbbbbbbb", under(home), ""},
		{"relative", storeID, token, tail, ""},
		{"relative_home", storeID, token, filepath.Join("home-rel", tail), ""},
		{"dot_dot", storeID, token, home + "/../" + filepath.Base(home) + "/" + tail, ""},
		{"double_slash", storeID, token, home + "//" + tail, ""},
		{"trailing_slash", storeID, token, under(home) + "/", ""},
		{"other_file", storeID, token, filepath.Join(home, "launch", storeID, token, "other"), ""},
		{"empty", storeID, token, "", ""},
		{"invalid_token", storeID, "..", filepath.Join(home, "launch", storeID, "..", BusySendWakeFile), ""},
		{"empty_store", "", token, filepath.Join(home, "launch", token, BusySendWakeFile), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := BusySendWakeHome(tc.storeID, tc.token, tc.wake); got != tc.want {
				t.Errorf("BusySendWakeHome = %q; want %q", got, tc.want)
			}
		})
	}
}

// LaunchHome reads a home only from the current covered Claude Launch's own
// endpoint in this store for its token; every other row has none, and a
// missing row is ErrSpawnNotFound.
func TestLaunchHomeEdges(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	for _, tc := range []struct {
		name, agent string
		coverage    BusySendCoverage
		wake        func(t *testing.T, s *Store, token string) any // nil keeps the Launch's own wake
		want        string
	}{
		{"covered_home", AgentClaude, "", func(t *testing.T, s *Store, token string) any { return wakeIn(t, home, s.StoreID(), token) }, home},
		{"covered_root", AgentClaude, "", func(t *testing.T, s *Store, token string) any { return wakeIn(t, "/", s.StoreID(), token) }, "/"},
		{"covered_null_wake", AgentClaude, "", func(*testing.T, *Store, string) any { return nil }, ""},
		{"other_store", AgentClaude, "", func(t *testing.T, _ *Store, token string) any { return wakeIn(t, home, "aaaaaaaaaaaaaaaa", token) }, ""},
		{"other_token", AgentClaude, "", func(t *testing.T, s *Store, _ string) any { return wakeIn(t, home, s.StoreID(), "bbbbbbbbbbbbbbbb") }, ""},
		{"relative_wake", AgentClaude, "", func(_ *testing.T, s *Store, token string) any {
			return filepath.Join("home-rel", "launch", s.StoreID(), token, BusySendWakeFile)
		}, ""},
		{"tampered_wake", AgentClaude, "", func(_ *testing.T, s *Store, token string) any {
			return home + "/../" + filepath.Base(home) + "/" + filepath.Join("launch", s.StoreID(), token, BusySendWakeFile)
		}, ""},
		{"typed_claude", AgentClaude, BusySendNotCovered, nil, ""},
		{"codex", AgentCodex, "", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, _ := openTempStore(t)
			id := busyLaunchInsertWith(t, s, tc.agent, func(sp *Spawn) { sp.LaunchCoverage = tc.coverage })
			if tc.wake != nil {
				mustExec(t, s.db, `UPDATE busy_send_launches SET wake_path = ? WHERE instance_id = ? AND phase = 'current'`,
					tc.wake(t, s, busyLaunchRow(t, s, id).Identity.Token), id)
			}
			got, err := s.LaunchHome(id)
			if err != nil || got != tc.want {
				t.Errorf("LaunchHome = %q, %v; want %q, nil", got, err, tc.want)
			}
		})
	}
	t.Run("missing_row", func(t *testing.T) {
		t.Parallel()
		s, _ := openTempStore(t)
		if got, err := s.LaunchHome("absent-row"); got != "" || !errors.Is(err, ErrSpawnNotFound) {
			t.Errorf("LaunchHome(absent) = %q, %v; want \"\", ErrSpawnNotFound", got, err)
		}
	})
}

// wakeIn is BusySendWakePathIn for a fixture's valid identity.
func wakeIn(t *testing.T, home, storeID, token string) string {
	t.Helper()
	w, err := BusySendWakePathIn(home, storeID, token)
	if err != nil {
		t.Fatal(err)
	}
	return w
}
