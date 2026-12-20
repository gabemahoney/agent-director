package api_test

import (
	"errors"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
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
			res, err := api.List(readStoreForTest(s), api.RelayView{}, tc.p)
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

// b.ob8 F2: successful custom rows with no agent retain Light Row state and an unknown marker.
func TestListEmptyAgentAvailability(t *testing.T) {
	t.Parallel()
	s := failingListStore{rows: []api.Spawn{{InstanceID: "empty-agent", State: store.StateWorking, FamilyState: store.StateWorking}}}
	got, err := api.List(s, api.RelayView{}, api.ListParams{})
	if err != nil || len(got.Spawns) != 1 {
		t.Fatalf("List=%+v %v", got, err)
	}
	row := got.Spawns[0]
	if row.State != store.StateWorking || row.FamilyState != store.StateWorking || row.DisplayedState != "" {
		t.Fatalf("custom list changed row: %+v", row)
	}
	apitest.CheckLightList(t, []byte(jsonOf(t, got)))
	if row.PromptMarker != nil {
		t.Fatalf("custom provider marker=%+v; want unknown", row.PromptMarker)
	}
}

// TestListFailures: a negative limit (b.c4n), a label not in key=value form
// with a non-empty key and an unknown state (b.jdg) are refused before the
// store read, and every failure encodes spawns as [] (b.hbt).
func TestListFailures(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		p    api.ListParams
		want error
	}{
		"label with no separator": {api.ListParams{Labels: []string{"foo"}}, api.ErrListInvalidLabel},
		"label with an empty key": {api.ListParams{Labels: []string{"=value"}}, api.ErrListInvalidLabel},
		"negative limit":          {api.ListParams{Limit: -1}, api.ErrInvalidFlags},
		"unknown state":           {api.ListParams{State: []string{"bogusstate"}}, api.ErrInvalidFlags},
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

// b.jdg: Client.List refuses unknown states, including a mixed selection,
// without normalizing spelling or case; every store state remains accepted.
func TestListClientStateValidation(t *testing.T) {
	t.Parallel()
	c, err := api.New(api.Options{
		StorePath:       filepath.Join(t.TempDir(), "state.db"),
		ConfigPath:      filepath.Join(t.TempDir(), "config.toml"),
		TmuxClient:      tmuxfix.NewRecorder(),
		CreateIfMissing: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	accepted := []string{
		store.StatePending, store.StateWaiting, store.StateWorking,
		store.StateAskUser, store.StateCheckPermission, store.StateEnded,
		store.StateMissing, store.StateNeedsIntelligence, store.StateIdleScreen,
	}
	for _, tc := range []struct {
		states []string
		bad    string
	}{
		{[]string{"bogusstate"}, "bogusstate"},
		{[]string{"check-permission"}, "check-permission"},
		{[]string{"idle"}, "idle"},
		{[]string{"Waiting"}, "Waiting"},
		{[]string{store.StateWaiting, "bogusstate"}, "bogusstate"},
	} {
		t.Run(strings.Join(tc.states, ","), func(t *testing.T) {
			res, err := c.List(api.ListParams{State: tc.states})
			if !errors.Is(err, api.ErrInvalidFlags) {
				t.Fatalf("List(%q) = %+v, %v; want ErrInvalidFlags", tc.states, res, err)
			}
			if !strings.Contains(err.Error(), strconv.Quote(tc.bad)) {
				t.Errorf("error %q does not name quoted value %q", err, tc.bad)
			}
			for _, state := range accepted {
				if !strings.Contains(err.Error(), state) {
					t.Errorf("error %q does not list accepted state %q", err, state)
				}
			}
			if got := jsonOf(t, res); got != `{"spawns":[]}` {
				t.Errorf("List failure = %s; want empty spawns", got)
			}
		})
	}
	for _, state := range accepted {
		t.Run(state, func(t *testing.T) {
			res, err := c.List(api.ListParams{State: []string{state}})
			if err != nil || jsonOf(t, res) != `{"spawns":[]}` {
				t.Fatalf("List(%q) = %+v, %v; want success on empty store", state, res, err)
			}
		})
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
		res, err := api.List(readStoreForTest(s), api.RelayView{}, api.ListParams{Labels: tc.labels})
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
	res, err := api.List(readStoreForTest(s), api.RelayView{}, api.ListParams{})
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

// TestListRowKeySet pins declared fields and JSON tags: zeroing a
// Dropped Field is not removal (SR-1.5).
func TestListRowKeySet(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(api.ListRow{})
	got := map[string]string{}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		got[f.Name] = string(f.Tag)
	}
	want := map[string]string{
		"InstanceID": `json:"instance_id"`, "Agent": `json:"agent"`, "State": `json:"state"`,
		"FamilyState": `json:"family_state"`, "Labels": `json:"labels"`, "StateChangedAt": `json:"state_changed_at"`,
		"PromptMarker": `json:"prompt_marker"`, "ParentID": `json:"parent_id,omitempty"`,
		"DisplayedState": `json:"displayed_state,omitempty"`, "IntegrationMode": `json:"integration_mode,omitempty"`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListRow declarations=%v; want %v", got, want)
	}
}

func TestLightListGoContract(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	fixture := apitest.SeedLightListFixture(t, path)
	cfg := filepath.Join(t.TempDir(), "config.toml")
	apitest.SettleVariant{Config: &apitest.SettleOnConfig}.WriteConfig(t, cfg)
	c, err := api.New(api.Options{StorePath: path, ConfigPath: cfg, TmuxClient: tmuxfix.NewRecorder()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	fixture.Check(t, path, func() []byte {
		result, err := c.List(api.ListParams{})
		if err != nil {
			t.Fatal(err)
		}
		return []byte(jsonOf(t, result))
	}, func(ids []string) []byte {
		result, err := c.GetMany(ids)
		if err != nil {
			t.Fatal(err)
		}
		return []byte(jsonOf(t, result))
	})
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
		row, err := api.Get(e.reads(), api.RelayView{Now: view.Now}, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.ProcessLiveness != store.ProcessUnknown || storedProcess(t, e.st, id) != "" {
			t.Fatalf("fixture %s already has process evidence", id)
		}
		expected[id] = row
	}
	s := &finalRefreshBusyStore{Store: e.reads()}
	_, _, committed := apitest.RepeatUntilCommitted(func() bool {
		before := s.refreshes
		got, err := api.List(s, view, api.ListParams{Labels: []string{"team=recovery"}})
		if err != nil || got.Spawns == nil || s.refreshes != before+1 {
			t.Fatalf("List = %+v, %v, refreshes %d; want success after one busy refresh", got, err, s.refreshes-before)
		}
		apitest.CheckLightList(t, []byte(jsonOf(t, got)))
		var ids []string
		for _, row := range got.Spawns {
			if row.PromptMarker == nil || row.PromptMarker.Count != 0 || row.PromptMarker.OwnerIDs == nil || len(row.PromptMarker.OwnerIDs) != 0 {
				t.Fatalf("busy refresh lost empty marker: %+v", row.PromptMarker)
			}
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
		got, err := api.Get(e.reads(), api.RelayView{Now: func() time.Time { return getAt }}, id)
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
		listed, err = api.List(e.reads(), api.RelayView{Procs: e.pc, Now: func() time.Time { return listAt }},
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
	got, err := api.Get(e.reads(), readback, r.ID)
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
	untouched, err := api.Get(e.reads(), readback, control.ID)
	if err != nil || untouched.State != store.StateWorking || untouched.EndedAt != nil ||
		untouched.ProcessLiveness != store.ProcessUnknown ||
		conf(untouched.Confirmations.ProcessLiveness) != unknownRecord(store.ReasonNoEvidence) ||
		storedProcess(t, e.st, control.ID) != "" {
		t.Fatalf("get without recovery providers changed the control: %+v, %v", untouched, err)
	}
	e.assertKillCalls(t)
}

type listAssemblyFailureStore struct {
	failingListStore
	requests, family error
}

func (s listAssemblyFailureStore) OpenPermissionRequestsForSpawn(string) ([]api.PermissionRow, error) {
	return nil, s.requests
}
func (s listAssemblyFailureStore) ReadFamilyPromptCounts(time.Duration) ([]store.FamilyPromptReach, error) {
	return nil, s.family
}
func (s listAssemblyFailureStore) ReadFamilyPrompts(string, time.Duration) (store.FamilyPromptRows, error) {
	return store.FamilyPromptRows{}, nil
}

// SR-2.6: errors in retained request assembly and the final Family Read
// preserve the error identity and discard every partially assembled row.
func TestLightListAssemblyFailures(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"requests", "family"} {
		t.Run(stage, func(t *testing.T) {
			s := listAssemblyFailureStore{failingListStore: failingListStore{rows: []api.Spawn{{InstanceID: "earlier", State: store.StateWaiting, FamilyState: store.StateWaiting}, {InstanceID: "selected", State: store.StateCheckPermission, FamilyState: store.StateWorking}}}}
			if stage == "requests" {
				s.requests = errSentinel
			} else {
				s.family = errSentinel
			}
			result, err := api.List(s, api.RelayView{}, api.ListParams{})
			if !errors.Is(err, errSentinel) || result.Spawns == nil || jsonOf(t, result) != `{"spawns":[]}` {
				t.Fatalf("%s: result=%+v err=%v", stage, result, err)
			}
		})
	}
}
