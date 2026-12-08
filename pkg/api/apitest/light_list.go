package apitest

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
)

// CheckLightListRow checks the independent Light Row wire contract, including
// optional-field presence. Full Row checks must never call this helper.
// Future Light Row tests must reuse it for row shape checks.
func CheckLightListRow(t testing.TB, row map[string]any) {
	t.Helper()
	keys := []string{"agent", "family_state", "instance_id", "labels", "prompt_marker", "state", "state_changed_at"}
	if parent, ok := row["parent_id"].(string); ok && parent != "" {
		keys = append(keys, "parent_id")
	}
	if shown, ok := row["displayed_state"].(string); ok && shown == "idle_screen" {
		keys = append(keys, "displayed_state")
	}
	if row["agent"] == "droid" || row["agent"] == "opencode" {
		keys = append(keys, "integration_mode")
		if row["integration_mode"] != "pane_only" {
			t.Errorf("pane-only mode = %v", row["integration_mode"])
		}
	}
	slices.Sort(keys)
	if got := sortedKeys(row); !slices.Equal(got, keys) {
		t.Errorf("Light Row keys = %v; want %v", got, keys)
	}
	if marker := row["prompt_marker"]; marker != nil {
		m, ok := marker.(map[string]any)
		if !ok || !slices.Equal(sortedKeys(m), []string{"count", "owner_ids"}) {
			t.Fatalf("invalid prompt_marker: %v", marker)
		}
		count, ok := m["count"].(float64)
		owners, array := m["owner_ids"].([]any)
		if !ok || count < 0 || count != float64(int(count)) || !array || len(owners) > int(count) || count > 0 && len(owners) == 0 {
			t.Errorf("invalid marker count/owners: %v", marker)
		}
		seen := map[string]bool{}
		for _, v := range owners {
			id, ok := v.(string)
			if !ok || id == "" || seen[id] {
				t.Errorf("invalid marker owner: %v", v)
			}
			seen[id] = true
		}
	}
}

// CheckLightList checks an exact list envelope and returns its rows by ID.
// Future Light Row tests must reuse it for envelope checks.
func CheckLightList(t testing.TB, raw []byte) map[string]map[string]any {
	t.Helper()
	doc := parseJSONDoc(t, "list", string(raw))
	rows, ok := doc["spawns"].([]any)
	if !ok || !slices.Equal(sortedKeys(doc), []string{"spawns"}) {
		t.Fatalf("invalid list envelope: %s", raw)
	}
	byID := map[string]map[string]any{}
	for _, v := range rows {
		row, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("list row is not an object: %v", v)
		}
		CheckLightListRow(t, row)
		id, ok := row["instance_id"].(string)
		if !ok || id == "" || byID[id] != nil {
			t.Fatalf("invalid or duplicate list identity: %v", row)
		}
		byID[id] = row
	}
	return byID
}

// CheckLightListMatchesMany compares every retained value, normalizing only
// get-many's empty root parent, and derives markers from its full Family Summary.
// The calls must have no intervening fixture changes.
// Future Light Row tests must reuse it for list/get-many comparisons.
func CheckLightListMatchesMany(t testing.TB, listed, many []byte) {
	t.Helper()
	rows := CheckLightList(t, listed)
	AssertConfirmationsShape(t, string(many))
	var full struct {
		Spawns  []map[string]any `json:"spawns"`
		Missing []string         `json:"not_found"`
	}
	if err := json.Unmarshal(many, &full); err != nil || len(full.Missing) != 0 || len(full.Spawns) != len(rows) {
		t.Fatalf("get-many membership differs: %s (%v)", many, err)
	}
	seen := map[string]bool{}
	for _, f := range full.Spawns {
		id, _ := f["instance_id"].(string)
		row, ok := rows[id]
		if !ok || seen[id] {
			t.Fatalf("unexpected get-many identity %q", id)
		}
		seen[id] = true
		for _, key := range []string{"instance_id", "agent", "state", "displayed_state", "family_state", "labels", "state_changed_at", "integration_mode", "parent_id"} {
			got, want := row[key], f[key]
			if key == "parent_id" && want == "" {
				want = nil
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s %s: list=%v get-many=%v", id, key, got, want)
			}
		}
		stamp, _ := row["state_changed_at"].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil || !strings.HasSuffix(stamp, "Z") || at.Nanosecond()%int(time.Millisecond) != 0 {
			t.Errorf("%s state_changed_at is not millisecond-precision UTC: %q", id, stamp)
		}
		summary, exists := f["family_outstanding_prompts"]
		if !exists {
			t.Fatalf("%s Full Row lacks Family Summary", id)
		}
		var want any
		if summary != nil {
			prompts, ok := summary.([]any)
			if !ok {
				t.Fatalf("%s invalid Family Summary: %v", id, summary)
			}
			owners := []any{}
			seenOwners := map[string]bool{}
			for _, value := range prompts {
				prompt := value.(map[string]any)
				owner := prompt["instance_id"].(string)
				if !seenOwners[owner] {
					owners = append(owners, owner)
					seenOwners[owner] = true
				}
			}
			want = map[string]any{"count": float64(len(prompts)), "owner_ids": owners}
		}
		if !reflect.DeepEqual(row["prompt_marker"], want) {
			t.Errorf("%s marker=%v; Family Summary requires %v", id, row["prompt_marker"], want)
		}
	}
}

// LightListFixture extends the registered SeedSpawn/display/family fixtures for
// Go, CLI and MCP. Want is independent of the API type and manifest. Read with
// SettleOnConfig: future-stamped histories keep this matrix stable across processes.
// Future Light Row matrix tests must reuse this fixture.
type LightListFixture struct {
	Want      map[string]map[string]any
	RequestID int64
}

// SeedLightListFixture covers five agents times seven lifecycle states, both
// relay modes, roots/children, covered defaults, and the shared idle display rows.
// Future Light Row matrix tests must reuse this seeder.
func SeedLightListFixture(t testing.TB, path string) LightListFixture {
	t.Helper()
	live, err := ReadSurfaceProcessOptions()
	if err != nil {
		t.Fatal(err)
	}
	f := LightListFixture{Want: map[string]map[string]any{}}
	stamp := time.Date(2099, 1, 1, 0, 0, 0, 123000000, time.UTC)
	states := []string{"pending", "waiting", "working", "ask_user", "check_permission", "ended", "missing"}
	for _, agent := range []string{"claude", "codex", "cursor", "droid", "opencode"} {
		for i, state := range states {
			id := "light-" + agent + "-" + state
			relay := "off"
			if i%2 == 0 {
				relay = "on"
			}
			opts := append([]SpawnOption{WithAgent(agent), WithNoPane(), WithSettle(state, stamp.UnixMilli()),
				WithRawLabels(`{"matrix":"light"}`), WithLivenessNote("LIGHT-PRIVATE-LIVENESS"), WithLivenessUnverifiedSince("2026-01-01T00:00:00Z")}, live...)
			if agent == "droid" || agent == "opencode" {
				opts = append(opts, WithNoSubagentTracking())
			}
			if _, err := SeedSpawn(path, id, state, "/light-private-cwd", relay, "", true, opts...); err != nil {
				t.Fatal(err)
			}
			row := map[string]any{"instance_id": id, "agent": agent, "state": state, "state_changed_at": stamp.Format(time.RFC3339Nano),
				"family_state": familySeedState(state), "labels": map[string]any{"matrix": "light"}, "prompt_marker": map[string]any{"count": float64(0), "owner_ids": []any{}}}
			if i%2 == 1 || state == "check_permission" {
				parent := "light-" + agent + "-pending"
				if agent == "codex" && state == "check_permission" {
					parent = "light-claude-pending"
				}
				if err := SeedParentChild(path, parent, id); err != nil {
					t.Fatal(err)
				}
				row["parent_id"] = parent
			}
			if agent == "droid" || agent == "opencode" {
				row["integration_mode"] = "pane_only"
			}
			f.Want[id] = row
		}
	}
	for i, owner := range []string{"light-codex-check_permission", "light-claude-check_permission", "light-claude-check_permission", "light-cursor-check_permission", "light-droid-check_permission", "light-opencode-check_permission"} {
		at := stamp.Add(time.Duration(i) * time.Second)
		seed, err := SeedPermissionRequest(path, owner, "Bash", PermissionTimes(at, at, stamp.Add(time.Hour), time.Time{}, time.Time{}, ""))
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			f.RequestID = seed.RequestID
		}
	}
	for id, marker := range map[string]map[string]any{
		"light-claude-pending":          {"count": float64(3), "owner_ids": []any{"light-codex-check_permission", "light-claude-check_permission"}},
		"light-claude-check_permission": {"count": float64(2), "owner_ids": []any{"light-claude-check_permission"}},
		"light-codex-check_permission":  {"count": float64(1), "owner_ids": []any{"light-codex-check_permission"}},
	} {
		f.Want[id]["prompt_marker"] = marker
	}
	for _, agent := range []string{"cursor", "droid", "opencode"} {
		owner := "light-" + agent + "-check_permission"
		marker := map[string]any{"count": float64(1), "owner_ids": []any{owner}}
		f.Want[owner]["prompt_marker"] = marker
		f.Want["light-"+agent+"-pending"]["prompt_marker"] = marker
	}
	if err := SeedBusySendDefaults(path, "light-claude-check_permission", store.BusySendAgentDefaults{SendMode: store.BusySendSteerTurn, Confirmed: true, ConfirmFromTranscripts: true}); err != nil {
		t.Fatal(err)
	}
	if err := SeedIdleScreenSurface(path); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"claude", "codex"} {
		id := "idle-screen-" + agent
		f.Want[id] = map[string]any{"instance_id": id, "agent": agent, "state": "working", "displayed_state": "idle_screen", "family_state": "working", "labels": map[string]any{}, "state_changed_at": "1970-01-01T00:00:00Z", "prompt_marker": map[string]any{"count": float64(0), "owner_ids": []any{}}}
	}
	f.Want["ordinary-cursor"] = map[string]any{"instance_id": "ordinary-cursor", "agent": "cursor", "state": "working", "family_state": "working", "labels": map[string]any{}, "state_changed_at": "1970-01-01T00:00:00Z", "prompt_marker": map[string]any{"count": float64(0), "owner_ids": []any{}}}
	id := "light-settling"
	opts := append([]SpawnOption{WithNoPane(), WithSettle("working", stamp.UnixMilli())}, live...)
	if _, err := SeedSpawn(path, id, "waiting", "/tmp", "off", "", true, opts...); err != nil {
		t.Fatal(err)
	}
	f.Want[id] = map[string]any{"instance_id": id, "agent": "claude", "state": "working", "family_state": "working", "labels": map[string]any{}, "state_changed_at": stamp.Format(time.RFC3339Nano), "prompt_marker": map[string]any{"count": float64(0), "owner_ids": []any{}}}
	if err := InitializeFamilyHistory(path); err != nil {
		t.Fatal(err)
	}
	if err := SetFamilyHistory(path, id, "waiting", "working", stamp.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	return f
}

// Check runs the same matrix and list/get-many comparison on each real surface.
// Only the request content changes between payload-size observations.
// Future Light Row matrix and payload-size tests must reuse this method.
func (f LightListFixture) Check(t testing.TB, path string, list func() []byte, many func([]string) []byte) {
	t.Helper()
	var before map[string]map[string]any
	var size int
	for _, n := range []int{1, 16 * 1024} {
		content := fmt.Sprintf(`{"private":"%s"}`, strings.Repeat("LIGHT-PRIVATE-INPUT", n))
		if err := SetPermissionFacts(path, f.RequestID, func(m map[string]any) { m["tool_input"] = content }); err != nil {
			t.Fatal(err)
		}
		raw := list()
		rows := CheckLightList(t, raw)
		if len(rows) != len(f.Want) {
			t.Errorf("matrix membership count=%d; want %d", len(rows), len(f.Want))
		}
		for id, want := range f.Want {
			if !reflect.DeepEqual(rows[id], want) {
				t.Errorf("matrix %s=%v; want %v", id, rows[id], want)
			}
		}
		for _, text := range []string{"LIGHT-PRIVATE-INPUT", "LIGHT-PRIVATE-LIVENESS", "/light-private-cwd", "steer_turn"} {
			if strings.Contains(string(raw), text) {
				t.Errorf("Light Row leaked %q", text)
			}
		}
		ids := make([]string, 0, len(rows))
		for id := range rows {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for start := 0; start < len(ids); start += 20 {
			end := min(start+20, len(ids))
			subset := []any{}
			for _, id := range ids[start:end] {
				subset = append(subset, rows[id])
			}
			selected, err := json.Marshal(map[string]any{"spawns": subset})
			if err != nil {
				t.Fatal(err)
			}
			CheckLightListMatchesMany(t, selected, many(ids[start:end]))
		}
		if before != nil && (len(raw) != size || !reflect.DeepEqual(rows, before)) {
			t.Errorf("request growth changed Light Rows: bytes %d -> %d", size, len(raw))
		}
		before, size = rows, len(raw)
	}
}

// CheckRetainedCursorLightList seeds a real SQLite version conflict for a
// transport's list call and checks its earlier Light Row and final marker.
// The callback must open its client after seeding; path must be a fresh store.
// Future retained Cursor Light Row tests must reuse this fixture.
func CheckRetainedCursorLightList(t testing.TB, path string, list func() []byte) {
	t.Helper()
	live, err := ContextWriter(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	stale := live
	stale.PaneStarttime = "earlier-" + live.PaneStarttime // A provably recycled gateway, across processes.
	s, err := store.OpenOrInit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ids := []string{"light-cursor-conflict-a", "light-cursor-conflict-b"}
	stamp := time.Date(2099, 1, 1, 0, 0, 0, 123000000, time.UTC)
	requests := map[string]store.PermissionRow{}
	before := map[string]SpawnColumns{}
	for _, id := range ids {
		if _, err := SeedSpawn(path, id, store.StatePending, "/tmp", "on", "", false,
			WithAgent(store.AgentCursor), WithLaunchIdentity(stale), WithRawLabels(`{"case":"retained-cursor"}`)); err != nil {
			t.Fatal(err)
		}
		row, err := s.GetSpawn(id)
		if err != nil {
			t.Fatal(err)
		}
		binding := store.CursorRuntime{InstanceID: id, Token: row.Identity.Token, Life: row.LifeNumber,
			GatewayPID: stale.PanePID, GatewayStart: stale.PaneStarttime, RuntimePID: live.PanePID, RuntimeStart: live.PaneStarttime,
			Connection: id, InputPipe: "pipe:[1001]", OutputPipe: "pipe:[1002]", InputFD: 11, OutputFD: 12}
		if ok, err := s.RegisterCursorRuntime(row, binding); err != nil || !ok {
			t.Fatalf("register Cursor: %v %v", ok, err)
		}
		if ok, err := s.SetCursorRuntimeSession(binding, id); err != nil || !ok {
			t.Fatalf("bind Cursor session: %v %v", ok, err)
		}
		if err := storefix.WithSeedPane(path, id, func(gate store.HookGate) error {
			return storefix.SeedAgentWrites(s, gate, id, id, store.StateWorking)
		}); err != nil {
			t.Fatal(err)
		}
		seed, err := SeedPermissionRequest(path, id, "Bash", PermissionTimes(stamp, stamp, stamp.Add(time.Hour), time.Time{}, time.Time{}, ""))
		if err != nil {
			t.Fatal(err)
		}
		if err := SetSettle(path, id, store.StateWorking, stamp.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		requests[id], err = s.GetPermissionRequest(id, seed.RequestToken)
		if err != nil {
			t.Fatal(err)
		}
		before[id], err = ReadSpawnColumns(path, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := InitializeFamilyHistory(path); err != nil {
		t.Fatal(err)
	}
	raw, err := openRawStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	// Both rows are projected before deferred writes. Whichever missing write
	// wins advances the other's sampled version, so the real guarded UPDATE
	// rejects it. No forced SQL error, ignored UPDATE, ordering assumption or
	// test-only client hook: this also reaches the unmodified CLI subprocess.
	if _, err := raw.Exec(`CREATE TRIGGER light_cursor_conflict AFTER UPDATE OF state ON spawns
WHEN OLD.instance_id IN ('light-cursor-conflict-a','light-cursor-conflict-b')
 AND OLD.state <> 'missing' AND NEW.state = 'missing'
BEGIN
 UPDATE spawns SET row_version = row_version + 1
 WHERE instance_id IN ('light-cursor-conflict-a','light-cursor-conflict-b')
 AND instance_id <> OLD.instance_id;
END`); err != nil {
		t.Fatal(err)
	}
	defer raw.Exec("DROP TRIGGER light_cursor_conflict")
	rows := CheckLightList(t, list())
	if len(rows) != len(ids) {
		t.Fatalf("Cursor conflict membership: %v", rows)
	}
	retained, applied := 0, 0
	for _, id := range ids {
		after, err := ReadSpawnColumns(path, id)
		if err != nil {
			t.Fatal(err)
		}
		request, err := s.GetPermissionRequest(id, requests[id].RequestToken)
		if err != nil {
			t.Fatal(err)
		}
		wantColumns := before[id]
		wantColumns.RowVersion = wantColumns.RowVersion.(int64) + 1
		want := map[string]any{"instance_id": id, "agent": "cursor", "state": "working", "family_state": "working",
			"labels": map[string]any{"case": "retained-cursor"}, "state_changed_at": stamp.Format(time.RFC3339Nano),
			"prompt_marker": map[string]any{"count": float64(1), "owner_ids": []any{id}}}
		if after.State == store.StateMissing {
			applied++
			want["state"] = "missing"
			if after.RowVersion != wantColumns.RowVersion || !request.Closed() || !request.DeliveredAt.IsZero() || request.ProvenGone() {
				t.Fatalf("independent Cursor recovery did not apply: %+v %+v", after, request)
			}
		} else {
			retained++
			if !reflect.DeepEqual(after, wantColumns) || request != requests[id] || !request.AwaitsAnswer() {
				t.Fatalf("rejected Cursor changed row/request: %+v %+v", after, request)
			}
		}
		// The final Family Read precedes both writes, so even the recovered
		// row keeps its counted prompt; a post-write reread would lose it.
		if !reflect.DeepEqual(rows[id], want) {
			t.Errorf("retained/independent Cursor Light Row=%v; want %v", rows[id], want)
		}
	}
	if retained != 1 || applied != 1 {
		t.Fatalf("Cursor conflict not reached: retained=%d applied=%d", retained, applied)
	}
}
