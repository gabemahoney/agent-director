package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

const fd9HistoryCount = 24000

var fd9Historical struct {
	sync.Once
	data []byte
	ids  []string
	err  error
}

type fd9Store struct {
	s        *store.Store
	path     string
	ids      []string
	live     []string
	procs    *procfix.Checker
	defaults map[string]store.BusySendAgentDefaults
}

// Cache immutable database bytes, not a path owned by a finished test. Seeding
// happens once per process; each campaign gets an independent temporary copy.
func newFD9Store(t *testing.T) *fd9Store {
	t.Helper()
	if testing.Short() {
		t.Skip("b.fd9 production-budget large-store campaign")
	}
	fd9Historical.Do(func() {
		start := time.Now()
		path := filepath.Join(t.TempDir(), "historical.db")
		if _, fd9Historical.err = apitest.InitStore(path); fd9Historical.err != nil {
			return
		}
		args, _ := json.Marshal([]string{"--model", strings.Repeat("x", 400)})
		fd9Historical.ids, fd9Historical.err = apitest.SeedHistoricalSpawns(path, "fd9-history-", fd9HistoryCount,
			apitest.WithRawLabels(`{"campaign":"fd9","kind":"history"}`), apitest.WithRawAgentArgs(string(args)))
		if fd9Historical.err == nil {
			// All factory connections are closed: the last WAL close checkpoints.
			fd9Historical.data, fd9Historical.err = os.ReadFile(path)
		}
		t.Logf("b.fd9 seeded %d historical rows once in %s", len(fd9Historical.ids), time.Since(start))
	})
	if fd9Historical.err != nil {
		t.Fatal(fd9Historical.err)
	}
	f := &fd9Store{path: filepath.Join(t.TempDir(), "state.db"), ids: append([]string(nil), fd9Historical.ids...),
		live: []string{"fd9-covered-a", "fd9-covered-b", "fd9-uncovered"}, procs: procfix.New(), defaults: map[string]store.BusySendAgentDefaults{}}
	if err := os.WriteFile(f.path, fd9Historical.data, 0600); err != nil {
		t.Fatal(err)
	}
	for i, id := range f.live {
		opts := []apitest.SpawnOption{apitest.WithNoPane(), apitest.WithPID(900 + i), apitest.WithProcStarttime(apitest.LinuxProcStarttime),
			apitest.WithRawLabels(`{"campaign":"fd9","kind":"live"}`)}
		if i == 2 {
			opts = append(opts, apitest.WithAgent(store.AgentCodex))
		}
		if _, err := apitest.SeedSpawn(f.path, id, store.StateWaiting, filepath.Dir(f.path), "off", "", false, opts...); err != nil {
			t.Fatal(err)
		}
		f.procs.Set(900+i, procfix.Alive(apitest.LinuxProcStarttime))
		if i < 2 {
			d := store.BusySendAgentDefaults{SendMode: store.BusySendWaitTurn, Confirmed: i == 0, ConfirmFromTranscripts: i == 1}
			if err := apitest.SeedBusySendDefaults(f.path, id, d); err != nil {
				t.Fatal(err)
			}
			f.defaults[id] = d
		}
		f.ids = append(f.ids, id)
	}
	var err error
	f.s, err = store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.s.Close() })
	return f
}

func fd9SQL(q string) string       { return strings.ToLower(strings.Join(strings.Fields(q), " ")) }
func fd9SpawnSelect(q string) bool { return strings.Contains(fd9SQL(q), " from spawns") }
func fd9RefreshSelect(q string) bool {
	q = fd9SQL(q)
	// RecoveryRows also revalidates IDs, but does not select the parent.
	return strings.HasPrefix(q, "select instance_id, coalesce(parent_id, ''), state, cwd,") &&
		strings.Contains(q, " from spawns where instance_id in (")
}

// slowFD9 parks inside a successful real driver Next, beyond the unchanged
// production second. Old callers can return early, but teardown always waits
// for release and worker disposal before removing observation hooks.
func slowFD9[T any](t *testing.T, f *fd9Store, match func(string) bool, before func(string) error, call func() (T, error)) (T, error) {
	t.Helper()
	const delay = 1250 * time.Millisecond
	release, elapsed := make(chan struct{}), make(chan time.Duration, 1)
	var once sync.Once
	var reached atomic.Bool
	var targeted atomic.Bool
	unblock := func() { once.Do(func() { close(release) }) }
	safety := time.AfterFunc(45*time.Second, unblock)
	defer safety.Stop()
	stop := store.ObservePromptRowsForTest(t, f.s, f.path, func(_ context.Context, q string) error {
		// Decide once per statement, never once per row: refresh SQL contains
		// 24k placeholders and parsing it for every Next adds quadratic work.
		targeted.Store(!reached.Load() && match(q))
		if before != nil {
			return before(q)
		}
		return nil
	}, func(_ context.Context, q string, err error) {
		if err == nil && targeted.Load() && reached.CompareAndSwap(false, true) {
			start := time.Now()
			t.Log("b.fd9 reached targeted real Rows.Next seam")
			timer := time.AfterFunc(delay, unblock)
			<-release
			timer.Stop()
			elapsed <- time.Since(start)
		}
	})
	defer func() { unblock(); stop() }()
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() { v, err := call(); done <- result{v, err} }()
	var r result
	select {
	case r = <-done:
	case <-time.After(45 * time.Second):
		unblock()
		t.Fatal("b.fd9 collection did not finish within safety timeout")
	}
	if !reached.Load() {
		t.Fatalf("b.fd9 targeted Rows.Next was not reached: %v", r.err)
	}
	select {
	case held := <-elapsed:
		if held < delay {
			t.Errorf("Rows.Next held %s; want at least %s", held, delay)
		}
		t.Logf("b.fd9 targeted Rows.Next parked for %s", held)
	case <-time.After(5 * time.Second):
		t.Fatal("b.fd9 Rows.Next did not release")
	}
	return r.value, r.err
}

func fd9IDs(t *testing.T, got, want []string) {
	t.Helper()
	got, want = append([]string(nil), got...), append([]string(nil), want...)
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("b.fd9 ID sets differ: got %d IDs, want %d (duplicates included)", len(got), len(want))
	}
}

func (f *fd9Store) checkRows(t *testing.T, rows []store.Spawn, full bool, d *store.BusySendDeliveries) {
	t.Helper()
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.InstanceID)
		state := store.StateWaiting
		if strings.HasPrefix(row.InstanceID, "fd9-history-") {
			var i int
			if _, err := fmt.Sscanf(row.InstanceID, "fd9-history-%d", &i); err != nil {
				t.Fatal(err)
			}
			state = store.StateEnded
			if i%10 == 0 {
				state = store.StateMissing
			}
			if full {
				parent := fd9Historical.ids[0]
				if i == 0 {
					parent = ""
				}
				if row.ParentID != parent || !reflect.DeepEqual(row.Labels, map[string]string{"campaign": "fd9", "kind": "history"}) ||
					!reflect.DeepEqual(row.AgentArgs, []string{"--model", strings.Repeat("x", 400)}) {
					t.Fatalf("historical metadata changed for %s", row.InstanceID)
				}
			}
		}
		if row.State != state || row.FamilyState != store.StateWaiting {
			t.Fatalf("%s state/family=%s/%s; want %s/waiting", row.InstanceID, row.State, row.FamilyState, state)
		}
		want, covered := f.defaults[row.InstanceID]
		if (row.BusySend == store.BusySendCovered) != covered {
			t.Fatalf("%s coverage=%s; covered=%v", row.InstanceID, row.BusySend, covered)
		}
		if d != nil {
			got, ok, found := d.LookupDefaults(row)
			if covered && (!found || !ok || got != want) || !covered && ok {
				t.Fatalf("%s snapshot defaults=%+v/%v/%v; want %+v covered=%v", row.InstanceID, got, ok, found, want, covered)
			}
		}
	}
	fd9IDs(t, ids, f.ids)
}

// b.fd9: capacity and production-budget regressions for selection and refresh,
// including release's defaults and the recovery delivery transaction.
func TestLargeStoreReadsFD9(t *testing.T) {
	f := newFD9Store(t)
	for _, name := range []string{"list selection", "list selected IDs", "list defaults iteration", "recovery all", "recovery selected IDs", "recovery delivery"} {
		t.Run(name, func(t *testing.T) {
			expected := *f
			var d *store.BusySendDeliveries
			full := strings.HasPrefix(name, "list")
			match := fd9SpawnSelect
			if full {
				d = store.NewBusySendDefaults()
			}
			if name == "recovery delivery" {
				d = store.NewBusySendDeliveries()
			}
			if name == "list defaults iteration" {
				match = func(q string) bool { return strings.Contains(fd9SQL(q), "from spawns s join busy_conversations") }
				expected.ids = f.live
			}
			rows, err := slowFD9(t, f, match, nil, func() ([]store.Spawn, error) {
				if full {
					filters := store.ListFilters{Delivery: d}
					if name == "list selected IDs" {
						filters.IDs = f.ids
					}
					if name == "list defaults iteration" {
						filters.IDs = f.live
					}
					return f.s.ListSpawns(filters)
				}
				if name == "recovery delivery" {
					return f.s.RecoveryRowsWithDelivery(nil, store.SettleRead{}, d)
				}
				var ids []string
				if name == "recovery selected IDs" {
					ids = f.ids
				}
				return f.s.RecoveryRows(ids, store.SettleRead{})
			})
			if err != nil {
				t.Fatal(err)
			}
			expected.checkRows(t, rows, full, d)
		})
	}
}

func (f *fd9Store) checkList(t *testing.T, got api.ListResult) {
	t.Helper()
	ids := make([]string, 0, len(got.Spawns))
	for _, row := range got.Spawns {
		ids = append(ids, row.InstanceID)
		state := store.StateWaiting
		if strings.HasPrefix(row.InstanceID, "fd9-history-") {
			state = store.StateEnded
			if strings.HasSuffix(row.InstanceID, "0") {
				state = store.StateMissing
			}
		}
		if row.State != state {
			t.Fatalf("%s state=%s; want %s", row.InstanceID, row.State, state)
		}
		want, covered := f.defaults[row.InstanceID]
		if covered {
			expected := &api.AgentDefaults{SendMode: string(want.SendMode), ConfirmedDelivery: want.Confirmed, ConfirmFromTranscripts: want.ConfirmFromTranscripts}
			if !reflect.DeepEqual(row.AgentDefaults, expected) {
				t.Fatalf("%s agent_defaults=%+v; want %+v", row.InstanceID, row.AgentDefaults, expected)
			}
		} else if row.AgentDefaults != nil {
			t.Fatalf("uncovered %s has agent_defaults=%+v", row.InstanceID, row.AgentDefaults)
		}
		if row.FamilyState != store.StateWaiting || row.RelayMode != "off" || row.TmuxSessionName != "ts-"+row.InstanceID {
			t.Fatalf("release list metadata changed for %s", row.InstanceID)
		}
		// Assert the wire omission too: a nil Go field alone does not guard its tag.
		if row.InstanceID == f.live[2] {
			b, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(b, &wire); err != nil {
				t.Fatal(err)
			}
			if _, exists := wire["agent_defaults"]; exists {
				t.Fatal("uncovered agent_defaults must be omitted")
			}
		}
	}
	fd9IDs(t, ids, f.ids)
}

// b.fd9: real verbs over historical rows plus a nonvacuous, process-checked
// live tail. No host process or tmux service is consulted.
func TestLargeStoreVerbsFD9(t *testing.T) {
	f := newFD9Store(t)
	now := func() time.Time { return time.Unix(1800000000, 0).UTC() }
	for _, verb := range []string{"list", "find-missing", "sweep"} {
		t.Run(verb, func(t *testing.T) {
			if verb == "list" {
				got, err := slowFD9(t, f, fd9SpawnSelect, nil, func() (api.ListResult, error) {
					return api.List(f.s, api.RelayView{Procs: f.procs, Now: now}, api.ListParams{})
				})
				if err != nil {
					t.Fatal(err)
				}
				f.checkList(t, got)
				return
			}
			got, err := slowFD9(t, f, fd9SpawnSelect, nil, func() (api.SweepResult, error) {
				if verb == "find-missing" {
					return api.FindMissing(context.Background(), f.s, tmuxfix.NewRecorder(), f.procs, time.Minute, time.Minute, now, nil)
				}
				return api.Sweep(context.Background(), f.s, tmuxfix.NewRecorder(), f.procs, time.Minute, time.Minute, now, nil)
			})
			if err != nil {
				t.Fatal(err)
			}
			if got.Count != 0 || got.Unverified != 0 || !reflect.DeepEqual(got.IDs, []string{}) ||
				!reflect.DeepEqual(got.UnverifiedIDs, []string{}) || !reflect.DeepEqual(got.UnownedSessions, []api.UnownedSession{}) {
				t.Fatalf("unexpected sweep counters: %+v", got)
			}
			var checked []string
			for _, row := range got.Checks {
				checked = append(checked, row.InstanceID)
				if row.State != store.StateWaiting || row.FamilyState != store.StateWaiting || row.ProcessLiveness != "alive" || row.Completion != "complete" || row.Reason != nil {
					t.Fatalf("live-tail check=%+v", row)
				}
			}
			fd9IDs(t, checked, f.live)
		})
	}
	if len(f.procs.StartTimeCalls()) == 0 {
		t.Fatal("live tail was never process-checked")
	}
}

// b.fd9: nil error is insufficient; a slow final refresh must return the new
// parent, preserving exactly the selection's complete ID set.
func TestLargeListRefreshFD9(t *testing.T) {
	f := newFD9Store(t)
	writer, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	// Keep this selection small so the unfixed tree reaches final refresh
	// even under -race. The direct store campaign refreshes all 24k IDs.
	// The sentinel stops matching Parent after selection, so refresh must
	// retain fixed membership rather than reapply the original filter.
	sentinel, newParent, oldParent := f.live[0], f.live[1], f.live[2]
	for _, id := range f.live[:2] {
		if err := writer.SetParentID(id, oldParent); err != nil {
			t.Fatal(err)
		}
	}
	selected := *f
	selected.ids = f.live[:2]
	var changed atomic.Bool
	var refreshed atomic.Int64
	before := func(q string) error {
		if !fd9RefreshSelect(q) || !changed.CompareAndSwap(false, true) {
			return nil
		}
		// Observe the actual ID-refresh SELECT, including its complete bound-ID
		// cardinality. The real query's returned exact ID set is checked below.
		start := strings.Index(fd9SQL(q), "where instance_id in (")
		refreshed.Store(int64(strings.Count(fd9SQL(q)[start:], "?")))
		return writer.SetParentID(sentinel, newParent)
	}
	got, err := slowFD9(t, f, fd9RefreshSelect, before, func() (api.ListResult, error) {
		return api.List(f.s, api.RelayView{Procs: f.procs, Now: func() time.Time { return time.Unix(1800000000, 0) }}, api.ListParams{Parent: oldParent})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !changed.Load() || refreshed.Load() != int64(len(selected.ids)) {
		t.Fatalf("refresh observed %d IDs, changed=%v; want %d", refreshed.Load(), changed.Load(), len(selected.ids))
	}
	selected.checkList(t, got)
	for _, row := range got.Spawns {
		if row.InstanceID == sentinel && row.ParentID != newParent {
			t.Fatalf("b.fd9 stale final refresh: parent=%q; want newly stored %q", row.ParentID, newParent)
		}
	}
}

// b.fd9: remaining whole-store readers must not retain the fixed allowance.
func TestCollectionInventoryFD9(t *testing.T) {
	f := newFD9Store(t)
	for _, provider := range []string{store.AgentCodex, store.AgentClaude} {
		id, session := "fd9-turn-"+provider, "fd9-session-"+provider
		if _, err := apitest.SeedSpawn(f.path, id, store.StateWorking, filepath.Dir(f.path), "off", session, false,
			apitest.WithAgent(provider), apitest.WithJsonlPath(filepath.Join(filepath.Dir(f.path), id+".jsonl"))); err != nil {
			t.Fatal(err)
		}
		if err := storefix.WithSeedPane(f.path, id, func(g store.HookGate) error {
			g.Event, g.SessionID = "UserPromptSubmit", session
			g.CodexTurn, g.CodexTurnStart = "fd9-codex-turn", provider == store.AgentCodex
			g.ClaudePromptID, g.ClaudeTurnStart = "11111111-1111-4111-8111-111111111111", provider == store.AgentClaude
			a, err := f.s.ApplyHookTransition(id, g, store.StateWorking, false, g.Event, "", false)
			if err == nil && !a.Applied {
				return fmt.Errorf("turn hook not applied: %+v", a)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	provisional := "fd9-provisional"
	if _, err := apitest.SeedSpawn(f.path, provisional, store.StateWaiting, filepath.Dir(f.path), "off", "fd9-provisional-session", false,
		apitest.WithExtraEnv(map[string]string{"CLAUDE_CONFIG_DIR": filepath.Join(filepath.Dir(f.path), "claude-config")})); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"codex", "claude", "provisional", "defaults"} {
		t.Run(name, func(t *testing.T) {
			switch name {
			case "codex":
				got, err := slowFD9(t, f, func(q string) bool { return fd9SpawnSelect(q) && strings.Contains(q, "codex_turn") }, nil, func() ([]store.CodexTurnSample, error) { return f.s.CodexTurnSamples("") })
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != 1 || got[0].InstanceID != "fd9-turn-codex" || got[0].SessionID != "fd9-session-codex" || got[0].Turn != "fd9-codex-turn" || got[0].JSONLPath != filepath.Join(filepath.Dir(f.path), "fd9-turn-codex.jsonl") {
					t.Fatalf("Codex samples=%+v", got)
				}
			case "claude":
				got, err := slowFD9(t, f, func(q string) bool { return fd9SpawnSelect(q) && strings.Contains(q, "state_evidence") }, nil, func() ([]store.ClaudeTurnSample, error) { return f.s.ClaudeTurnSamples("") })
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != 1 || got[0].InstanceID != "fd9-turn-claude" || got[0].SessionID != "fd9-session-claude" || got[0].TurnStarts != 1 || got[0].PromptID != "11111111-1111-4111-8111-111111111111" {
					t.Fatalf("Claude samples=%+v", got)
				}
			case "provisional":
				got, err := slowFD9(t, f, fd9SpawnSelect, nil, func() ([]store.ProvisionalTranscript, error) { return f.s.ProvisionalTranscriptsFor("") })
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != 1 || got[0].InstanceID != provisional || got[0].SessionID != "fd9-provisional-session" || got[0].CWD != filepath.Dir(f.path) || got[0].ConfigDir != filepath.Join(filepath.Dir(f.path), "claude-config") {
					t.Fatalf("provisional samples=%+v", got)
				}
			case "defaults":
				ids := append(append([]string(nil), f.live...), "absent")
				got, err := slowFD9(t, f, fd9SpawnSelect, nil, func() (map[string]store.BusySendAgentDefaults, error) { return f.s.ReadBusySendDefaults(ids, 0) })
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, f.defaults) {
					t.Fatalf("standalone defaults=%+v; want %+v", got, f.defaults)
				}
			}
		})
	}
}

// b.fd9: a canceled Claude sampler must not publish its worker-owned partial
// slice while native Next remains parked after the first sample was appended.
func TestClaudeTurnSamplesAbandonFD9(t *testing.T) {
	f := newV5Store(t)
	var ids []string
	for i := range 2 {
		session := fmt.Sprintf("fd9-abandon-session-%d", i)
		id := f.seed(store.StateWorking, session, apitest.WithAgent(store.AgentClaude),
			apitest.WithJsonlPath(filepath.Join(filepath.Dir(f.path), session+".jsonl")))
		ids = append(ids, id)
		if err := storefix.WithSeedPane(f.path, id, func(g store.HookGate) error {
			g.Event, g.SessionID = "UserPromptSubmit", session
			g.ClaudeTurnStart, g.ClaudePromptID = true, "11111111-1111-4111-8111-111111111111"
			a, err := f.s.ApplyHookTransition(id, g, store.StateWorking, false, g.Event, "", false)
			if err == nil && !a.Applied {
				return fmt.Errorf("Claude turn hook not applied: %+v", a)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	want, err := f.s.ClaudeTurnSamples("")
	if err != nil || len(want) != 2 {
		t.Fatalf("seeded Claude samples = %+v, %v; want two", want, err)
	}
	var sampled []string
	for _, sample := range want {
		sampled = append(sampled, sample.InstanceID)
		if sample.PromptID != "11111111-1111-4111-8111-111111111111" || sample.TurnStarts != 1 {
			t.Fatalf("seeded Claude turn = %+v", sample)
		}
	}
	fd9IDs(t, sampled, ids)
	observe := func(hold func()) func() {
		next := 0 // only the worker touches this count
		return store.ObserveReturningRowsForTest(t, f.s, f.path, func(_ context.Context, q string, err error) {
			if err == nil && strings.Contains(q, "FROM spawns") {
				next++
				if next == 2 {
					hold()
				}
			}
		})
	}
	call := func(s *store.Store) (any, error) { return s.ClaudeTurnSamples("") }
	// This existing helper uses a 500ms caller deadline and checks nil/error
	// before receiving the park signal or releasing/joining the native worker.
	checkAbandonedResult(t, f, observe, call, []store.ClaudeTurnSample(nil), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		fresh, err := f.s.WithContext(ctx).ClaudeTurnSamples("")
		if err != nil || !reflect.DeepEqual(fresh, want) {
			t.Errorf("reused Claude sampler = %+v, %v; want %+v", fresh, err, want)
		}
	})
}

// b.fd9: removing the execution cap must preserve real contention refusal,
// with no partial rows, and allow a long useful read after the holder releases.
func TestCollectionReadContentionFD9(t *testing.T) {
	for _, lock := range []string{"admission", "SQLite exclusive"} {
		t.Run(lock, func(t *testing.T) {
			// Observer cleanup closes its installed pool at subtest exit.
			// Each holder must start with its own live store handle.
			f := newFD9Store(t)
			var release func()
			if lock == "admission" {
				release = holdFD9Admission(t, f)
			} else {
				release = store.HoldSQLiteReadLockFD9ForTest(t, f.s, f.path)
			}
			defer release()
			for _, read := range []func() ([]store.Spawn, error){
				func() ([]store.Spawn, error) { return f.s.ListSpawns(store.ListFilters{}) },
				func() ([]store.Spawn, error) { return f.s.RecoveryRows(nil, store.SettleRead{}) },
			} {
				got, err := read()
				if !errors.Is(err, store.ErrStoreBusy) || len(got) != 0 {
					t.Fatalf("held %s: %d rows, %v; want ErrStoreBusy and no partial rows", lock, len(got), err)
				}
			}
			release()
			if lock == "SQLite exclusive" {
				// This case guards real contention on both source revisions.
				// The admission case below owns slow useful work after release.
				got, err := f.s.ListSpawns(store.ListFilters{IDs: f.live})
				if err != nil {
					t.Fatal(err)
				}
				expected := *f
				expected.ids = f.live
				expected.checkRows(t, got, true, nil)
				return
			}
			got, err := slowFD9(t, f, fd9SpawnSelect, nil, func() ([]store.Spawn, error) { return f.s.ListSpawns(store.ListFilters{}) })
			if err != nil {
				t.Fatal(err)
			}
			f.checkRows(t, got, true, nil)
		})
	}
}

// A real collection worker parked at Next owns both the operation slot and
// pooled connection. Contending callers cannot create additional workers.
func holdFD9Admission(t *testing.T, f *fd9Store) func() {
	t.Helper()
	entered, free := make(chan struct{}), make(chan struct{})
	var parked atomic.Bool
	var watchdogFired atomic.Bool
	var once sync.Once
	unblock := func() { once.Do(func() { close(free) }) }
	watchdogDone := make(chan struct{})
	safety := time.AfterFunc(30*time.Second, func() {
		watchdogFired.Store(true)
		unblock()
		close(watchdogDone)
	})
	stop := store.ObserveReturningRowsForTest(t, f.s, f.path, func(_ context.Context, q string, err error) {
		if err == nil && !parked.Load() && fd9SpawnSelect(q) && parked.CompareAndSwap(false, true) {
			close(entered)
			<-free
		}
	})
	done := make(chan error, 1)
	go func() { _, err := f.s.RecoveryRows(nil, store.SettleRead{}); done <- err }()
	var cleanup sync.Once
	release := func() {
		cleanup.Do(func() {
			unblock()
			if !safety.Stop() {
				<-watchdogDone
			}
			if watchdogFired.Load() {
				t.Error("admission holder watchdog released before contention assertions finished")
			}
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("held collection worker: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Error("held collection worker did not finish")
			}
			stop()
		})
	}
	t.Cleanup(release)
	select {
	case <-entered:
	case err := <-done:
		// Preserve the result for unconditional teardown.
		done <- err
		release()
		t.Fatalf("holder did not reach Rows.Next: %v", err)
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("collection admission holder never reached Rows.Next")
	}
	return release
}
