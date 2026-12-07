package api_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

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
	refreshes  int
	refreshIDs []string
}

func (s *finalRefreshBusyStore) ListSpawns(f api.ListFilters) ([]store.Spawn, error) {
	if f.IDs != nil {
		s.refreshes++
		s.refreshIDs = append([]string{}, f.IDs...)
		return nil, store.ErrStoreBusy
	}
	return s.Store.ListSpawns(f)
}

// b.x9o: lightweight liveness revalidation must not replace a complete row
// with invented empty fields when the final projection cannot acquire a read.
func TestListFinalRefreshBusyKeepsCompleteRow(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	parent := e.seedRow(t, killRowSpec{NoSession: true, CWD: "/work/parent", SessionID: "parent-session",
		Opts: []apitest.SpawnOption{apitest.WithRawLabels(`{"team":"recovery","role":"parent"}`)}})
	child := e.seedRow(t, killRowSpec{NoSession: true, CWD: "/work/child", SessionID: "child-session", RelayOn: true,
		Opts: []apitest.SpawnOption{apitest.WithRawLabels(`{"team":"recovery","role":"child"}`)}})
	if err := apitest.SeedParentChild(e.dbPath, parent.ID, child.ID); err != nil {
		t.Fatal(err)
	}
	listAt := e.clock.Now()
	view := api.RelayView{Procs: e.pc, Now: func() time.Time { return listAt }}
	expected := map[string]api.SpawnRow{}
	wantIDs := []string{parent.ID, child.ID}
	sort.Strings(wantIDs)
	for _, id := range wantIDs {
		// No process checker: this baseline cannot supply list's probe.
		row, err := api.Get(e.st, api.RelayView{Now: view.Now}, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.ProcessLiveness != store.ProcessUnknown || storedProcess(t, e.st, id) != "" {
			t.Fatalf("fixture %s already has process evidence", id)
		}
		expected[id] = row
	}
	s := &finalRefreshBusyStore{Store: e.st}
	_, _, committed := apitest.RepeatUntilCommitted(func() bool {
		before := s.refreshes
		got, err := api.List(s, view, api.ListParams{Labels: []string{"team=recovery"}})
		if err != nil || got.Spawns == nil || s.refreshes != before+1 {
			t.Fatalf("List = %+v, %v, refreshes %d; want success after one busy refresh", got, err, s.refreshes-before)
		}
		var ids []string
		for _, row := range got.Spawns {
			ids = append(ids, row.InstanceID)
			want, ok := expected[row.InstanceID]
			if !ok || row.ParentID != want.ParentID || row.State != want.State || row.DisplayedState != want.DisplayedState ||
				row.FamilyState != want.FamilyState || row.Agent != want.Agent || row.IntegrationMode != want.IntegrationMode ||
				!row.StateChangedAt.Equal(want.StateChangedAt) || !reflect.DeepEqual(row.Labels, want.Labels) {
				t.Fatalf("busy refresh lost retained Light Row fields for %s: %+v; want %+v", row.InstanceID, row, want)
			}
		}
		sort.Strings(ids)
		sort.Strings(s.refreshIDs)
		if !equalStrings(ids, wantIDs) || !equalStrings(s.refreshIDs, wantIDs) {
			t.Fatalf("busy refresh membership: returned %v, refreshed %v; want %v", ids, s.refreshIDs, wantIDs)
		}
		for _, id := range wantIDs {
			if storedProcess(t, e.st, id) == "" {
				return false
			}
		}
		return true
	})
	if !committed {
		t.Fatal("list did not persist both live process probes before get")
	}
	// Only the read clock changes. With no checker or other recovery provider,
	// get cannot supply or redate the process confirmation missing from list.
	getAt := listAt.Add(time.Minute)
	for _, id := range wantIDs {
		got, err := api.Get(e.st, api.RelayView{Now: func() time.Time { return getAt }}, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.ProcessLiveness != store.ProcessAlive || conf(got.Confirmations.ProcessLiveness) != confirmed(listAt, "process") {
			t.Fatalf("get lost list's live probe: %s %s", got.ProcessLiveness, conf(got.Confirmations.ProcessLiveness))
		}
		want := expected[id]
		want.ProcessLiveness, want.Confirmations.ProcessLiveness = got.ProcessLiveness, got.Confirmations.ProcessLiveness
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("get lost seeded Full Row facts after busy list: got=%+v want=%+v", got, want)
		}
	}
}

// SR-8.4: list must recover the first dead-agent read, before a get that has
// no recovery providers. readMain would pre-recover it through status/get.
func TestListRecoversDeadAgentBeforeGet(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedRow(t, killRowSpec{State: store.StateWorking, Agent: agentGone,
		Opts: []apitest.SpawnOption{apitest.WithRawLabels(`{"team":"recovery"}`)}})
	control := e.seedRow(t, killRowSpec{State: store.StateWorking, Agent: agentGone})
	for _, row := range []killRow{r, control} {
		// seedRow reads only the store; no checked API has run on either row.
		if row.Spawn.State != store.StateWorking || row.Spawn.PID != row.AgentPID || row.AgentPID == 0 ||
			row.Spawn.ProcStarttime != row.AgentStart || row.AgentStart == "" || row.Spawn.EndedAt != nil ||
			row.Spawn.ProcessEvidence != "" {
			t.Fatalf("fixture is not an unrecovered recorded agent: %+v", row.Spawn)
		}
	}
	listAt := e.clock.Now()
	var listed api.ListResult
	var saved store.Spawn
	attempts, _, _ := apitest.RepeatUntilCommitted(func() bool {
		var err error
		listed, err = api.List(e.st, api.RelayView{Procs: e.pc, Now: func() time.Time { return listAt }},
			api.ListParams{State: []string{store.StateWorking}, Labels: []string{"team=recovery"}, Limit: 1})
		if err != nil || listed.Spawns == nil || len(listed.Spawns) != 1 || listed.Spawns[0].InstanceID != r.ID {
			t.Fatalf("list lost selected row under original filter/limit: %+v, %v", listed, err)
		}
		saved, err = e.st.GetSpawn(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return saved.State == store.StateMissing
	})
	getAt := listAt.Add(time.Minute)
	readback := api.RelayView{Now: func() time.Time { return getAt }} // no Procs or other recovery provider
	got, err := api.Get(e.st, readback, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != store.StateMissing || got.ProcessLiveness != store.ProcessExited ||
		conf(got.Confirmations.ProcessLiveness) != confirmed(listAt, "process") {
		t.Fatalf("get did not read list's dead-agent recovery after %d list attempts: state=%s process=%s %s",
			attempts, got.State, got.ProcessLiveness, conf(got.Confirmations.ProcessLiveness))
	}
	if saved.State != store.StateMissing || saved.StateEvidence == "" || saved.StateEvidence == r.Spawn.StateEvidence || saved.ProcessEvidence == "" ||
		got.EndedAt == nil || saved.EndedAt == nil || !got.EndedAt.Equal(*saved.EndedAt) ||
		!got.StateChangedAt.Equal(time.UnixMilli(saved.StateChangedMillis).UTC()) ||
		conf(got.Confirmations.State) != confirmed(got.StateChangedAt, "process") ||
		listed.Spawns[0].State != got.State || listed.Spawns[0].FamilyState != got.FamilyState {
		t.Fatalf("list recovery was not durable before get: stored=%+v get=%+v", saved, got)
	}
	// The same get cannot recover an unselected dead agent: neither the list
	// filter nor the later read may silently broaden the recovery scope.
	untouched, err := api.Get(e.st, readback, control.ID)
	if err != nil || untouched.State != store.StateWorking || untouched.EndedAt != nil ||
		untouched.ProcessLiveness != store.ProcessUnknown ||
		conf(untouched.Confirmations.ProcessLiveness) != unknownRecord(store.ReasonNoEvidence) ||
		storedProcess(t, e.st, control.ID) != "" {
		t.Fatalf("get without recovery providers changed the control: %+v, %v", untouched, err)
	}
	e.assertKillCalls(t)
}
