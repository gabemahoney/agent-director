package api_test

import (
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/contextfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// seedWaiting seeds a waiting row id into dbPath (creating the store) with opts.
func seedWaiting(t *testing.T, dbPath, id string, opts ...apitest.SpawnOption) {
	t.Helper()
	if _, err := apitest.SeedSpawn(dbPath, id, store.StateWaiting, "/tmp", "off", "", true, opts...); err != nil {
		t.Fatalf("SeedSpawn(%s): %v", id, err)
	}
}

// b.rho: project the stored integer exactly, including zero, without adding
// it to status or the Light Row. Finished rows avoid Active Check writes.
func TestGetRowVersion(t *testing.T) {
	t.Parallel()
	for _, version := range []int64{0, 37, 9223372036854775807} {
		t.Run(strconv.FormatInt(version, 10), func(t *testing.T) {
			e := newKillEnv(t)
			e.seedRow(t, killRowSpec{ID: "versioned", State: store.StateEnded, Opts: []apitest.SpawnOption{apitest.WithRowVersion(version)}})
			c, _ := e.client(t)
			row, err := c.Get("versioned")
			if err != nil {
				t.Fatal(err)
			}
			if raw, ok := jsonField(t, row, "row_version"); !ok || string(raw) != strconv.FormatInt(version, 10) {
				t.Errorf("row_version = %s (present %v); want stored integer %d", raw, ok, version)
			}
			status, err := c.Status("versioned")
			if err != nil {
				t.Fatal(err)
			}
			listed, err := c.List(api.ListParams{})
			if err != nil || len(listed.Spawns) != 1 {
				t.Fatalf("list: %v, rows %d", err, len(listed.Spawns))
			}
			for _, out := range []any{status, listed.Spawns[0]} {
				if _, ok := jsonField(t, out, "row_version"); ok {
					t.Errorf("row_version leaked onto status/list")
				}
			}
		})
	}
}

// readStoreForTest is the required b.p85 view for incidental direct-Store reads
// in pkg/api tests; use it or the owning fixture's reads() method. Timing and
// contention subjects read through the owner. The view is borrowed: never Close
// it or cache it across ObserveSQLiteForTest installation or stop.
func readStoreForTest(owner *store.Store) *store.Store {
	return owner.WithImmediateWorkBudgetForTest(30 * time.Second)
}

// openDB opens the store at dbPath, closing it when the test ends.
func openDB(t *testing.T, dbPath string) *store.Store {
	t.Helper()
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// emptyGetJSON is the row every Get failure encodes: agent_args, labels,
// permission_requests, unproven_requests, outstanding_prompts, family_outstanding_prompts
// and prior_sessions empty, never null,
// every other field zero (b.4nt); confirmations keeps its three records, each
// with all five keys.
const emptyConfirmationJSON = `{"status":"","confirmed_at":null,"source":null,"checked_at":null,"reason":null}`
const emptyGetJSON = `{"row_version":0,"last_turn_errored":null,"context":` + contextfix.UnknownJSON + `,"instance_id":"","parent_id":"","state":"","failure_reason":null,"family_state":"",` +
	`"process_liveness":"","confirmations":{"state":` + emptyConfirmationJSON + `,"process_liveness":` + emptyConfirmationJSON +
	`,"displayed_state":` + emptyConfirmationJSON + `},"cwd":"","agent":"","tmux_session_name":"",` +
	`"agent_args":[],"relay_mode":"","jsonl_path":"","session_id":"","labels":{},"notes":null,` +
	`"started_at":"0001-01-01T00:00:00Z","last_seen_at":"0001-01-01T00:00:00Z","state_changed_at":"0001-01-01T00:00:00Z",` +
	`"permission_requests":[],"unproven_requests":[],"outstanding_prompts":[],"family_outstanding_prompts":[],"transcript_status":"","prior_sessions":[]}`

// jsonOf returns v's JSON encoding.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

// jsonField returns v's JSON object's key value and whether the key is present.
func jsonField(t *testing.T, v any, key string) (json.RawMessage, bool) {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(jsonOf(t, v)), &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	raw, ok := m[key]
	return raw, ok
}

// assertOptionalString checks a nullable string field: got nil and key absent
// from out's JSON when want is "", else got and the JSON value both want.
func assertOptionalString(t *testing.T, out any, key string, got *string, want string) {
	t.Helper()
	raw, ok := jsonField(t, out, key)
	switch {
	case want == "" && (got != nil || ok):
		t.Errorf("%s = %v, JSON %s (present %t); want nil and the key omitted", key, got, raw, ok)
	case want != "" && (got == nil || *got != want || string(raw) != strconv.Quote(want)):
		t.Errorf("%s = %v, JSON %s; want %q", key, got, raw, want)
	}
}

// TestGetShowsRowAgent (SR-1.5, SR-7.5): get's agent is the agent the row runs,
// using Claude and Codex examples and the seed's default; the row's labels
// are shown the same for either example.
func TestGetShowsRowAgent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts []apitest.SpawnOption
		want string
	}{
		{"seeded claude row", []apitest.SpawnOption{apitest.WithAgent("claude")}, "claude"},
		{"seeded codex row", []apitest.SpawnOption{apitest.WithAgent("codex")}, "codex"},
		{"default seed", nil, "claude"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "state.db")
			seedWaiting(t, dbPath, "row-agent", append(tc.opts, apitest.WithRawLabels(`{"team":"core","env":"dev"}`))...)
			got, err := api.Get(readStoreForTest(openDB(t, dbPath)), api.RelayView{}, "row-agent")
			if err != nil || got.Agent != tc.want {
				t.Fatalf("Get agent = %q, %v; want %q", got.Agent, err, tc.want)
			}
			if want := map[string]string{"team": "core", "env": "dev"}; !maps.Equal(got.Labels, want) {
				t.Errorf("Get labels = %v; want %v", got.Labels, want)
			}
			if raw, _ := jsonField(t, got, "agent"); string(raw) != strconv.Quote(tc.want) {
				t.Errorf("JSON agent = %s; want %q", raw, tc.want)
			}
		})
	}
}

// TestGetCheckPermission pins SR-3.1 on a check_permission row: every open
// request is listed, its tool_input byte for byte (req-review m2); a decided
// request never is (req-review M1); none is a non-nil slice encoding as [].
func TestGetCheckPermission(t *testing.T) {
	t.Parallel()
	tokA, tokB := storefix.TestRequestTokenA, storefix.TestRequestTokenB
	type req struct{ tok, tool, input string }
	a := req{tokA, "Read", `{ "file" : "/tmp/x" , "mode":"rw" }`}
	b := req{tokB, "Bash", `{"cmd":"ls"}`}
	cases := []struct {
		name    string
		open    []req
		decided []string
		want    []req
	}{
		{"one open row", []req{a}, nil, []req{a}},
		{"two open rows", []req{a, b}, nil, []req{a, b}},
		{"no rows", nil, nil, nil},
		{"decided row beside an open one", []req{a, b}, []string{tokA}, []req{b}},
		{"only a decided row", []req{a}, []string{tokA}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := apitest.SeedDecideFixture(t, "on")
			for _, r := range tc.open {
				openAgentRequest(t, s, "id-d-1", r.tok, r.tool, r.input, 0)
			}
			for _, tok := range tc.decided {
				if ok, err := s.DecidePermissionRequest("id-d-1", tok, "allow", "", ""); err != nil || !ok {
					t.Fatalf("DecidePermissionRequest(%s) = %v, %v", tok, ok, err)
				}
			}
			got, err := api.Get(readStoreForTest(s), api.RelayView{}, "id-d-1")
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if got.PermissionRequests == nil || len(got.PermissionRequests) != len(tc.want) {
				t.Fatalf("PermissionRequests = %#v; want %d rows, non-nil", got.PermissionRequests, len(tc.want))
			}
			for _, w := range tc.want {
				i := slices.IndexFunc(got.PermissionRequests, func(p api.PermissionRequestInfo) bool { return p.RequestToken == w.tok })
				if i < 0 {
					t.Errorf("no request %s in %+v", w.tok, got.PermissionRequests)
					continue
				}
				p := got.PermissionRequests[i]
				if p.RequestID == 0 || p.ToolName != w.tool || p.ToolInput != w.input || p.RequestedAt.IsZero() {
					t.Errorf("request %s = %+v; want a request id, %s, tool_input %q byte for byte, a requested_at", w.tok, p, w.tool, w.input)
				}
			}
			if len(tc.want) == 0 && !strings.Contains(jsonOf(t, got), `"permission_requests":[]`) {
				t.Errorf("JSON %s; want permission_requests:[]", jsonOf(t, got))
			}
		})
	}
}

// recordingGetStore is a GetStore double that injects read errors and records
// the permission reads and the lives history was read for.
type recordingGetStore struct {
	spawn               store.Spawn
	permErr, historyErr error
	permCalls           int
	historyLives        []int64
	history             []store.SessionHistoryEntry
	afterHistory        func()
}

func (r *recordingGetStore) GetSpawn(id string) (store.Spawn, error) {
	if r.spawn.InstanceID == id {
		return r.spawn, nil
	}
	return store.Spawn{}, store.ErrSpawnNotFound
}

func (r *recordingGetStore) PermissionRequestsForSpawn(string) ([]store.PermissionRow, error) {
	r.permCalls++
	return nil, r.permErr
}

func (r *recordingGetStore) ListSessionHistory(_ string, life int64) ([]store.SessionHistoryEntry, error) {
	r.historyLives = append(r.historyLives, life)
	rows, err := slices.Clone(r.history), r.historyErr
	if r.afterHistory != nil {
		next := r.afterHistory
		r.afterHistory = nil
		next()
	}
	return rows, err
}

// TestGetReadsAndErrors pins SR-3.1 and SR-5.9 with a recording store: the
// permission rows are read once in every state but ended and missing (b.146
// step 2c: one read gives both permission_requests and unproven_requests),
// history once for the row's own life, and either read's error propagates
// (b.v2c AC6/AC8). Every failure, an unknown id's included, encodes
// emptyGetJSON (b.4nt). A success keeps the row's computed state with no state
// detail, though the double observes no permissions and its rows' reported
// state is empty (t2.sp6.2z.ej F5).
func TestGetReadsAndErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	cases := []struct {
		name, id, state     string
		permErr, historyErr error
		want                error
		permCalls           int
		historyLives        []int64
	}{
		{name: "waiting reads the permission requests once", id: "id-g", state: store.StateWaiting,
			permCalls: 1, historyLives: []int64{3}},
		{name: "check_permission read error", id: "id-g", state: store.StateCheckPermission,
			permErr: boom, want: boom, permCalls: 1, historyLives: []int64{3}},
		{name: "missing skips the permission read", id: "id-g", state: store.StateMissing, historyLives: []int64{3}},
		{name: "ended skips it; session history read error", id: "id-g", state: store.StateEnded,
			historyErr: boom, want: boom, historyLives: []int64{3}},
		{name: "unknown id", id: "absent", state: store.StateCheckPermission, want: store.ErrSpawnNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &recordingGetStore{spawn: store.Spawn{InstanceID: "id-g", State: tc.state, LifeNumber: 3},
				permErr: tc.permErr, historyErr: tc.historyErr}
			got, err := api.Get(f, api.RelayView{}, tc.id)
			if !errors.Is(err, tc.want) || (err == nil && (len(got.PermissionRequests) != 0 || got.State != tc.state || got.StateDetail != (api.StateDetail{}))) {
				t.Errorf("Get = state %q, detail %+v, requests %+v, %v; want error %v, on success state %q and no state detail",
					got.State, got.StateDetail, got.PermissionRequests, err, tc.want, tc.state)
			}
			if out := jsonOf(t, got); err != nil && out != emptyGetJSON {
				t.Errorf("Get on failure = %s; want %s", out, emptyGetJSON)
			}
			// b.ob8 F2: an absent agent keeps availability even without an observer.
			if err == nil {
				assertIdleAvailability(t, got, got.IdleScreenAvailability, api.IdleScreenAvailable)
			}
			if f.permCalls != tc.permCalls || !slices.Equal(f.historyLives, tc.historyLives) {
				t.Errorf("permission reads %d, history lives %v; want %d and %v", f.permCalls, f.historyLives, tc.permCalls, tc.historyLives)
			}
		})
	}
}

// TestLivenessFieldsGet pins SR-8.3 on get: the nullable
// liveness fields are omitted while NULL; liveness_unverified_since is
// normalized to RFC3339 UTC from SQLite CURRENT_TIMESTAMP text, kept when
// already RFC3339 and passed through verbatim when neither (never dropped).
func TestLivenessFieldsGet(t *testing.T) {
	t.Parallel()
	rows := []struct{ id, since, note, wantSince string }{
		{"live-null", "", "", ""},
		{"live-sqlite-text", "2026-01-02 15:04:05", "probe_eacces", "2026-01-02T15:04:05Z"},
		{"live-rfc3339", "2026-09-19T12:34:56Z", "probe wall", "2026-09-19T12:34:56Z"},
		{"live-unparseable", "not-a-time", "", "not-a-time"},
	}
	dbPath := filepath.Join(t.TempDir(), "state.db")
	for _, r := range rows {
		var opts []apitest.SpawnOption
		if r.since != "" {
			opts = append(opts, apitest.WithLivenessUnverifiedSince(r.since))
		}
		if r.note != "" {
			opts = append(opts, apitest.WithLivenessNote(r.note))
		}
		seedWaiting(t, dbPath, r.id, opts...)
	}
	s := openDB(t, dbPath)
	for _, r := range rows {
		got, err := api.Get(readStoreForTest(s), api.RelayView{}, r.id)
		if err != nil {
			t.Fatalf("Get(%s): %v", r.id, err)
		}
		t.Run(r.id, func(t *testing.T) {
			assertOptionalString(t, got, "liveness_unverified_since", got.LivenessUnverifiedSince, r.wantSince)
			assertOptionalString(t, got, "liveness_note", got.LivenessNote, r.note)
		})
	}
}

// TestGetJSONLPathAndNoExtraEnv pins SR-9.3/SR-10.3 on get: jsonl_path is the
// persisted path verbatim, or "" with the key present on a legacy row; extra_env,
// a spawn input only, never reaches the output, neither key nor value.
func TestGetJSONLPathAndNoExtraEnv(t *testing.T) {
	t.Parallel()
	const path = "/home/user/.claude-custom/projects/-tmp/sess.jsonl"
	dbPath := filepath.Join(t.TempDir(), "state.db")
	seedWaiting(t, dbPath, "id-jsonl-set", apitest.WithJsonlPath(path),
		apitest.WithExtraEnv(map[string]string{"SECRET_TOKEN": "leak-me-not"}))
	seedWaiting(t, dbPath, "id-jsonl-legacy")
	s := openDB(t, dbPath)
	for id, want := range map[string]string{"id-jsonl-set": path, "id-jsonl-legacy": ""} {
		got, err := api.Get(readStoreForTest(s), api.RelayView{}, id)
		if err != nil {
			t.Fatalf("Get(%s): %v", id, err)
		}
		if raw, ok := jsonField(t, got, "jsonl_path"); got.JSONLPath != want || !ok || string(raw) != strconv.Quote(want) {
			t.Errorf("%s: JSONLPath = %q, JSON %s (present %t); want %q", id, got.JSONLPath, raw, ok, want)
		}
		if out := jsonOf(t, got); strings.Contains(out, "extra_env") || strings.Contains(out, "leak-me-not") {
			t.Errorf("%s: get output carries extra_env: %s", id, out)
		}
	}
}

// TestGetAndListHideCodexConfigFolder (SR-7.1): a Codex row whose extra_env
// names CODEX_HOME shows neither the variable nor the folder it names, nor any
// config folder, in get or in list, and the folder is left as seeded.
func TestGetAndListHideCodexConfigFolder(t *testing.T) {
	// Serial: it uses the shared Codex-folder fixture.
	dbPath := filepath.Join(t.TempDir(), "state.db")
	folder := seedCodexFolder(t, filepath.Join(t.TempDir(), "codex-home-marker"))
	rollout := codexfix.TempRolloutPath(t, "sess-hide-codex", false) // outside the folder: jsonl_path is shown verbatim
	seedWaiting(t, dbPath, "row-codex", codexRowOpts(folder.env(), apitest.WithJsonlPath(rollout),
		apitest.WithExtraEnv(map[string]string{"CODEX_HOME": folder.dir, "OTHER_SECRET": "leak-me-not"}))...)
	s := openDB(t, dbPath)

	got, err := api.Get(readStoreForTest(s), api.RelayView{}, "row-codex")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	listed, err := api.List(readStoreForTest(s), api.RelayView{}, api.ListParams{})
	if err != nil || len(listed.Spawns) != 1 {
		t.Fatalf("List = %+v, %v; want the one row", listed.Spawns, err)
	}

	for verb, out := range map[string]string{"get": jsonOf(t, got), "list": jsonOf(t, listed)} {
		for _, hidden := range []string{"extra_env", "CODEX_HOME", "OTHER_SECRET", "leak-me-not", "codex-home-marker", "config_dir", "config_folder"} {
			if strings.Contains(out, hidden) {
				t.Errorf("%s output carries %q: %s", verb, hidden, out)
			}
		}
	}
	if got.Agent != "codex" || got.JSONLPath != rollout {
		t.Errorf("Get agent %q, jsonl_path %q; want codex and the rollout path %q", got.Agent, got.JSONLPath, rollout)
	}
	folder.assertUnchanged(t, "after get and list")
}

// snapshotGetStore adds only the explicit validated history capability to the
// existing narrow provider. The copy belongs to examined; an interleaving runs
// after acquisition. Legacy GetStore read/error tests keep recordingGetStore.
type snapshotGetStore struct{ *recordingGetStore }

func (s *snapshotGetStore) ListSessionHistorySnapshot(examined store.Spawn, _ time.Duration) ([]store.SessionHistoryEntry, error) {
	if examined.Snapshot != s.spawn.Snapshot || examined.Identity != s.spawn.Identity || examined.LifeNumber != s.spawn.LifeNumber {
		return nil, errSentinel
	}
	return s.ListSessionHistory(examined.InstanceID, examined.LifeNumber)
}

// b.x9o repair05: history sampled before active observations belongs to the
// exact row revision, launch and life. A final refresh must not reuse stale data.
func TestGetHistoryFollowsRefreshedIdentity(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"unchanged", "session", "life", "launch", "revision", "read error"} {
		t.Run(change, func(t *testing.T) {
			f := &snapshotGetStore{&recordingGetStore{spawn: store.Spawn{InstanceID: "history", State: store.StateEnded,
				SessionID: "current", LifeNumber: 3, Snapshot: store.RowSnapshot{RowVersion: 4, SessionID: "current"},
				Identity: store.LaunchIdentity{Token: "1111111111111111"}},
				history: []store.SessionHistoryEntry{{SessionID: "earlier"}}}}
			wantSessions, wantLives := []string{"earlier"}, []int64{3}
			var wantErr error
			if change != "unchanged" {
				wantSessions = []string{"fresh"}
				wantLives = append(wantLives, 3)
				if change == "life" {
					wantLives[1] = 4
				}
				if change == "read error" {
					wantErr = errSentinel
				}
				f.afterHistory = func() {
					f.history = []store.SessionHistoryEntry{{SessionID: "fresh"}}
					switch change {
					case "session":
						f.spawn.SessionID, f.spawn.Snapshot.SessionID = "next", "next"
					case "life":
						f.spawn.LifeNumber++
					case "launch":
						f.spawn.Identity.Token = "2222222222222222"
					default:
						f.spawn.Snapshot.RowVersion++
					}
					f.historyErr = wantErr
				}
			}
			got, err := api.Get(f, api.RelayView{}, "history")
			if !errors.Is(err, wantErr) || !slices.Equal(f.historyLives, wantLives) {
				t.Fatalf("Get history lives=%v err=%v; want %v/%v", f.historyLives, err, wantLives, wantErr)
			}
			if err != nil {
				if jsonOf(t, got) != emptyGetJSON {
					t.Fatalf("history error returned row: %+v", got)
				}
				return
			}
			var sessions []string
			for _, prior := range got.PriorSessions {
				sessions = append(sessions, prior.SessionID)
			}
			if !slices.Equal(sessions, wantSessions) || got.SessionID != f.spawn.SessionID || got.TranscriptStatus != "rotated" {
				t.Fatalf("Get=%+v; want current session %s and history %v", got, f.spawn.SessionID, wantSessions)
			}
		})
	}
}
