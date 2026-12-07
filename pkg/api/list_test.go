package api_test

import (
	"encoding/json"
	"errors"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// TestListFilters pins list's filters over apitest.SeedListFixture (SRD §12):
// state is OR within its list, every filter ANDs with the others,
// tmux_session_name is byte-exact and "" no filter, limit caps the rows; a
// query matching nothing gives a non-nil [] .
func TestListFilters(t *testing.T) {
	t.Parallel()
	all := []string{"row-a-wait-foo", "row-b-wait-foo-other", "row-c-work-bar", "row-d-ended-foo", "row-e-ask", "row-f-wait-no-label"}
	cases := []struct {
		name string
		p    api.ListParams
		want []string // sorted ids; nil with n > 0 checks only the count
		n    int
	}{
		{name: "no filters", want: all},
		{name: "one state", p: api.ListParams{State: []string{"waiting"}},
			want: []string{"row-a-wait-foo", "row-b-wait-foo-other", "row-f-wait-no-label"}},
		{name: "states OR together", p: api.ListParams{State: []string{"working", "ended"}},
			want: []string{"row-c-work-bar", "row-d-ended-foo"}},
		{name: "one label", p: api.ListParams{Labels: []string{"project=foo"}},
			want: []string{"row-a-wait-foo", "row-b-wait-foo-other", "row-d-ended-foo"}},
		{name: "labels AND together", p: api.ListParams{Labels: []string{"project=foo", "env=dev"}}, want: []string{"row-a-wait-foo"}},
		{name: "parent", p: api.ListParams{Parent: "row-a-wait-foo"}, want: []string{"row-b-wait-foo-other"}},
		{name: "cwd", p: api.ListParams{Cwd: "/opt"}, want: []string{"row-d-ended-foo", "row-f-wait-no-label"}},
		{name: "limit", p: api.ListParams{Limit: 2}, n: 2},
		{name: "state, label and cwd AND together", p: api.ListParams{State: []string{"waiting"}, Labels: []string{"project=foo"}, Cwd: "/tmp"},
			want: []string{"row-a-wait-foo", "row-b-wait-foo-other"}},
		{name: "no label matches", p: api.ListParams{Labels: []string{"nothing-matches=here"}}, want: []string{}},
		{name: "tmux_session_name narrows", p: api.ListParams{TmuxSessionName: "cd-row-c-work-bar"}, want: []string{"row-c-work-bar"}},
		{name: "tmux_session_name no match", p: api.ListParams{TmuxSessionName: "nonexistent"}, want: []string{}},
		{name: "tmux_session_name AND another state", p: api.ListParams{TmuxSessionName: "cd-row-c-work-bar", State: []string{"waiting"}},
			want: []string{}},
		{name: "tmux_session_name AND its state", p: api.ListParams{TmuxSessionName: "cd-row-c-work-bar", State: []string{"working"}},
			want: []string{"row-c-work-bar"}},
		{name: "empty tmux_session_name is no filter", p: api.ListParams{TmuxSessionName: ""}, want: all},
	}
	s, _ := apitest.SeedListFixture(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := api.List(s, api.RelayView{}, tc.p)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if res.Spawns == nil {
				t.Fatal("Spawns is nil; want a non-nil slice")
			}
			var got []string
			for _, r := range res.Spawns {
				got = append(got, r.InstanceID)
			}
			sort.Strings(got)
			if (tc.want != nil && !equalStrings(got, tc.want)) || (tc.want == nil && len(got) != tc.n) {
				t.Errorf("ids = %v; want %v (count %d)", got, tc.want, tc.n)
			}
		})
	}
}

// failingListStore fails with errSentinel unless supplied a successful row set.
// It deliberately has no observation methods.
type failingListStore struct{ rows []api.Spawn }

func (s failingListStore) ListSpawns(api.ListFilters) ([]api.Spawn, error) {
	if s.rows != nil {
		return s.rows, nil
	}
	return nil, errSentinel
}

func (s failingListStore) OpenPermissionRequestsForSpawn(string) ([]api.PermissionRow, error) {
	if s.rows != nil {
		return nil, nil
	}
	return nil, errSentinel
}

// b.ob8 F2: successful custom rows with no agent retain availability and state.
func TestListEmptyAgentAvailability(t *testing.T) {
	t.Parallel()
	s := failingListStore{rows: []api.Spawn{{InstanceID: "empty-agent", State: store.StateWorking, FamilyState: store.StateWorking}}}
	got, err := api.List(s, api.RelayView{}, api.ListParams{})
	if err != nil || len(got.Spawns) != 1 {
		t.Fatalf("List=%+v %v", got, err)
	}
	row := got.Spawns[0]
	if row.State != store.StateWorking || row.FamilyState != store.StateWorking || len(row.PermissionRequests) != 0 {
		t.Fatalf("custom list changed row: %+v", row)
	}
	assertIdleAvailability(t, row, row.IdleScreenAvailability, api.IdleScreenAvailable)
	apitest.CheckOrdinaryWire(t, []byte(jsonOf(t, row)), "")
}

// TestListFailures: a negative limit (b.c4n) and a label not in key=value form
// with a non-empty key are refused before the store read, and every failure
// encodes spawns as [] (b.hbt).
func TestListFailures(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		p    api.ListParams
		want error
	}{
		"label with no separator": {api.ListParams{Labels: []string{"foo"}}, api.ErrListInvalidLabel},
		"label with an empty key": {api.ListParams{Labels: []string{"=value"}}, api.ErrListInvalidLabel},
		"negative limit":          {api.ListParams{Limit: -1}, api.ErrInvalidFlags},
		"store read fails":        {api.ListParams{Labels: []string{"k=v"}}, errSentinel},
	} {
		res, err := api.List(failingListStore{}, api.RelayView{}, tc.p)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v; want %v", name, err, tc.want)
		}
		if got := jsonOf(t, res); got != `{"spawns":[]}` {
			t.Errorf("%s: List = %s; want {\"spawns\":[]}", name, got)
		}
	}
}

// TestListShowsRowAgent (SR-1.5, SR-7.5): each list row carries the agent its
// row runs; these Claude/Codex examples show the label filter returns a Codex row as it
// does a Claude one.
func TestListShowsRowAgent(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	seedWaiting(t, dbPath, "row-claude", apitest.WithAgent("claude"), apitest.WithRawLabels(`{"team":"core","only":"claude"}`))
	seedWaiting(t, dbPath, "row-codex", codexRowOpts(apitest.WithRawLabels(`{"team":"core","only":"codex"}`))...)
	s := openDB(t, dbPath)
	for _, tc := range []struct {
		labels []string
		want   []string
	}{
		{[]string{"team=core"}, []string{"row-claude", "row-codex"}},
		{[]string{"only=codex"}, []string{"row-codex"}},
		{[]string{"team=core", "only=claude"}, []string{"row-claude"}},
	} {
		res, err := api.List(s, api.RelayView{}, api.ListParams{Labels: tc.labels})
		if err != nil {
			t.Fatalf("List(labels %v): %v", tc.labels, err)
		}
		ids := []string{}
		for _, r := range res.Spawns {
			ids = append(ids, r.InstanceID)
			if want := map[string]string{"row-claude": "claude", "row-codex": "codex"}[r.InstanceID]; r.Agent != want || r.Labels["team"] != "core" {
				t.Errorf("labels %v: row %s agent %q, labels %v; want %q and team=core", tc.labels, r.InstanceID, r.Agent, r.Labels, want)
			}
		}
		sort.Strings(ids)
		if !equalStrings(ids, tc.want) {
			t.Errorf("List(labels %v) = %v; want %v", tc.labels, ids, tc.want)
		}
	}
	res, err := api.List(s, api.RelayView{}, api.ListParams{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	got := map[string]string{}
	for _, r := range res.Spawns {
		got[r.InstanceID] = r.Agent
		if raw, ok := jsonField(t, r, "agent"); !ok || string(raw) != `"`+r.Agent+`"` {
			t.Errorf("%s JSON agent = %s (present %t); want %q", r.InstanceID, raw, ok, r.Agent)
		}
	}
	if want := map[string]string{"row-claude": "claude", "row-codex": "codex"}; !reflect.DeepEqual(got, want) {
		t.Errorf("list agents = %v; want %v", got, want)
	}
}

// TestListRowKeySet pins the list row's exact JSON key set with every
// optional field present: jsonl_path and extra_env, seeded on the row, are
// dropped; permission_requests (b.146 rule 15) is always there.
func TestListRowKeySet(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	seedWaiting(t, dbPath, "row-parent")
	if _, err := apitest.SeedSpawn(dbPath, "row-max", store.StateEnded, "/tmp", "on", "", false,
		apitest.WithJsonlPath("/home/user/.claude/projects/-tmp/s.jsonl"),
		apitest.WithExtraEnv(map[string]string{"SECRET": "x"}),
		apitest.WithLivenessUnverifiedSince("2026-09-19T12:34:56Z"),
		apitest.WithLivenessNote("probe wall"),
	); err != nil {
		t.Fatalf("SeedSpawn(row-max): %v", err)
	}
	if err := apitest.SeedParentChild(dbPath, "row-parent", "row-max"); err != nil {
		t.Fatalf("SeedParentChild: %v", err)
	}
	res, err := api.List(openDB(t, dbPath), api.RelayView{}, api.ListParams{TmuxSessionName: "ts-row-max"})
	if err != nil || len(res.Spawns) != 1 {
		t.Fatalf("List = %+v, %v; want row-max alone", res.Spawns, err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(jsonOf(t, res.Spawns[0])), &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	got := make([]string, 0, len(m))
	for k := range m {
		got = append(got, k)
	}
	sort.Strings(got)
	// The row is Claude's, which busy send covers: it carries agent_defaults.
	want := []string{"agent", "agent_defaults", "confirmations", "cwd", "ended_at", "family_state", "idle_screen_availability", "instance_id", "labels", "last_seen_at", "last_turn_errored", "liveness_note",
		"liveness_unverified_since", "parent_id", "permission_requests", "process_liveness", "prompt_marker", "relay_mode", "started_at", "state", "state_changed_at", "tmux_session_name"}
	if !equalStrings(got, want) {
		t.Errorf("ListRow keys = %v; want exactly %v", got, want)
	}
	if m["idle_screen_availability"] != "available" {
		t.Errorf("idle_screen_availability = %v; want available on a Claude row", m["idle_screen_availability"])
	}
	if reqs, ok := m["permission_requests"].([]any); !ok || len(reqs) != 0 {
		t.Errorf("permission_requests = %v; want [] on a row not in check_permission", m["permission_requests"])
	}
}

// equalStrings is a small helper so the test diffs are direct instead
// of reflect.DeepEqual's multi-line dump.
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type finalRefreshBusyStore struct {
	*store.Store
	refreshes int
}

func (s *finalRefreshBusyStore) ListSpawns(f api.ListFilters) ([]store.Spawn, error) {
	if f.IDs != nil {
		s.refreshes++
		return nil, store.ErrStoreBusy
	}
	return s.Store.ListSpawns(f)
}

// b.x9o: lightweight liveness revalidation must not replace a complete row
// with invented empty fields when the final projection cannot acquire a read.
func TestListFinalRefreshBusyKeepsCompleteRow(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	live, err := apitest.ReadSurfaceProcessOptions()
	if err != nil {
		t.Fatal(err)
	}
	id, err := apitest.SeedSpawn(path, "", store.StateWaiting, "/work/project", "off", "session", true,
		apitest.WithNoPane(), live[0], live[1], apitest.WithRawLabels(`{"team":"recovery"}`))
	if err != nil {
		t.Fatal(err)
	}
	base := openDB(t, path)
	expected, err := api.List(base, api.RelayView{}, api.ListParams{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base.GetSpawn(id)
	if err != nil {
		t.Fatal(err)
	}
	pc := procfix.New()
	pc.Set(raw.PID, procfix.Alive(raw.ProcStarttime))
	s := &finalRefreshBusyStore{Store: base}
	got, err := api.List(s, api.RelayView{Procs: pc}, api.ListParams{})
	if err != nil || s.refreshes != 1 || len(got.Spawns) != 1 {
		t.Fatalf("List = %+v, %v, refreshes %d; want the one row after one refresh", got, err, s.refreshes)
	}
	// The checked read's live probe committed its process record before the
	// busy refresh; the retained row carries it and nothing else changed.
	process := got.Spawns[0].Confirmations.ProcessLiveness
	if got.Spawns[0].ProcessLiveness != "alive" || process.Status != "confirmed" || process.Source == nil || *process.Source != "process" ||
		process.ConfirmedAt == nil || process.CheckedAt == nil || *process.ConfirmedAt != *process.CheckedAt || process.Reason != nil {
		t.Fatalf("process_liveness %q %s; want alive, confirmed by process at its check", got.Spawns[0].ProcessLiveness, jsonOf(t, process))
	}
	expected.Spawns[0].ProcessLiveness, expected.Spawns[0].Confirmations.ProcessLiveness = got.Spawns[0].ProcessLiveness, process
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("partial successful response: got=%+v want=%+v", got, expected)
	}
}
