package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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

const fd9HistoricalCount = 24000

var fd9Historical struct {
	once  sync.Once
	image []byte
	err   error
}

type fd9Store struct {
	s        *store.Store
	path     string
	ids      []string
	owner    *testing.T
	deadline time.Time
}

func newFD9Store(t *testing.T) fd9Store {
	t.Helper()
	if testing.Short() {
		t.Skip("b.fd9 production-budget large-store campaign")
	}
	// Seed once for the entire campaign. Share an immutable, checkpointed DB
	// image; individual tests can change parents without coupling their results.
	fd9Historical.once.Do(func() {
		start := time.Now()
		path := filepath.Join(t.TempDir(), "historical.db")
		if _, fd9Historical.err = apitest.InitStore(path); fd9Historical.err != nil {
			return
		}
		for i, id := range []string{"fd9-live-a", "fd9-live-b"} {
			_, fd9Historical.err = apitest.SeedSpawn(path, id, store.StateWaiting, "/tmp", "off", "", false,
				apitest.WithNoPane(), apitest.WithPID(19001+i), apitest.WithProcStarttime(apitest.LinuxProcStarttime))
			if fd9Historical.err != nil {
				return
			}
		}
		args, _ := json.Marshal([]string{"--model", strings.Repeat("x", 400)})
		_, fd9Historical.err = apitest.SeedHistoricalSpawns(path, "fd9-hist", fd9HistoricalCount,
			apitest.WithRawLabels(`{"campaign":"fd9","kind":"historical"}`), apitest.WithRawAgentArgs(string(args)))
		if fd9Historical.err != nil {
			return
		}
		// All seed handles are closed: SQLite has checkpointed the WAL.
		fd9Historical.image, fd9Historical.err = os.ReadFile(path)
		t.Logf("seeded %d historical rows once in %v", fd9HistoricalCount, time.Since(start))
	})
	if fd9Historical.err != nil {
		t.Fatal(fd9Historical.err)
	}
	f := fd9Store{path: filepath.Join(t.TempDir(), "state.db"), owner: t}
	if err := os.WriteFile(f.path, fd9Historical.image, 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	f.s, err = store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	f.deadline, _ = ctx.Deadline()
	f.s = f.s.WithContext(ctx)
	t.Cleanup(cancel)
	t.Cleanup(func() { _ = f.s.Close() })
	for i := 0; i < fd9HistoricalCount; i++ {
		f.ids = append(f.ids, fmt.Sprintf("fd9-hist-%05d", i))
	}
	f.ids = append(f.ids, "fd9-live-a", "fd9-live-b")
	return f
}

// fd9ParkedRead parks exactly one successful real Rows.Next, after admission.
// The timer starts inside the seam. Even on old code's early return, join the
// full delay and native cleanup before reading results or removing callbacks.
func fd9ParkedRead[T any](t *testing.T, f fd9Store, match func(string) bool, before func(context.Context, string) error, read func() (T, error)) (T, error) {
	t.Helper()
	const delay = 1250 * time.Millisecond
	entered, exited, release := make(chan struct{}), make(chan time.Duration, 1), make(chan struct{})
	var once, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	// The shared handle outlives subcases. Attach replacement-DB cleanup to
	// its owning test, while stopping callbacks after each individual read.
	stop := store.ObservePromptRowsForTest(f.owner, f.s, f.path, before, func(ctx context.Context, q string, err error) {
		if err == nil && match(q) {
			once.Do(func() {
				// b.p85: incidental-work views must not hide a fixed collection deadline.
				if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(f.deadline) {
					t.Errorf("collection SQL deadline = %v (bounded=%v); want caller deadline %v", deadline, ok, f.deadline)
				}
				close(entered)
				start := time.Now()
				timer := time.AfterFunc(delay, unblock)
				defer timer.Stop()
				<-release
				exited <- time.Since(start)
			})
		}
	})
	defer func() { unblock(); stop() }()
	got, err := read()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("targeted SQLite Rows.Next never reached")
	}
	select {
	case elapsed := <-exited:
		t.Logf("targeted SQLite Rows.Next reached; parked %v at production budget", elapsed)
		if elapsed < delay {
			t.Errorf("parked %v; want at least %v", elapsed, delay)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("parked SQLite worker did not exit")
	}
	return got, err
}

func fd9SpawnSelect(q string) bool {
	return strings.HasPrefix(q, "SELECT ") && strings.Contains(q, " FROM spawns")
}

func fd9IDs(t *testing.T, got, want []string) {
	t.Helper()
	got, want = slices.Clone(got), slices.Clone(want)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("ID set/count mismatch: got %d want %d; first mismatch %d", len(got), len(want), fd9FirstMismatch(got, want))
	}
}

func fd9FirstMismatch(a, b []string) int {
	for i := 0; i < min(len(a), len(b)); i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

func fd9ExpectedState(id string) string {
	if !strings.HasPrefix(id, "fd9-hist-") {
		return store.StateWaiting
	}
	if strings.HasSuffix(id, "9") {
		return store.StateMissing
	}
	return store.StateEnded
}

func fd9CheckRows(t *testing.T, rows []store.Spawn, f fd9Store, full bool) {
	t.Helper()
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.InstanceID)
		if row.State != fd9ExpectedState(row.InstanceID) || row.Agent != store.AgentClaude || row.CWD != "/tmp" || row.FamilyState != store.StateWaiting {
			t.Fatalf("wrong retained row values for %s: state=%s agent=%s cwd=%q family=%s", row.InstanceID, row.State, row.Agent, row.CWD, row.FamilyState)
		}
		if full && strings.HasPrefix(row.InstanceID, "fd9-hist-") {
			var index int
			if _, err := fmt.Sscanf(row.InstanceID, "fd9-hist-%05d", &index); err != nil {
				t.Fatal(err)
			}
			parent := ""
			if index%100 != 0 {
				parent = fmt.Sprintf("fd9-hist-%05d", index-index%100)
			}
			if row.ParentID != parent || !reflect.DeepEqual(row.Labels, map[string]string{"campaign": "fd9", "kind": "historical"}) || !slices.Equal(row.AgentArgs, []string{"--model", strings.Repeat("x", 400)}) {
				t.Fatalf("historical metadata changed for %s", row.InstanceID)
			}
		}
	}
	fd9IDs(t, ids, f.ids)
}

// b.fd9: useful whole-store execution must outlive the production second;
// selection, ID refresh and nested delivery retain their full results.
func TestLargeStoreReadsFD9(t *testing.T) {
	f := newFD9Store(t)
	for _, name := range []string{"list selection", "list selected IDs", "recovery selection", "recovery selected IDs", "recovery delivery selection", "recovery delivery selected IDs"} {
		t.Run(name, func(t *testing.T) {
			delivery := store.NewBusySendDeliveries()
			var ids []string
			if strings.Contains(name, "selected IDs") {
				ids = f.ids
			}
			rows, err := fd9ParkedRead(t, f, fd9SpawnSelect, nil, func() ([]store.Spawn, error) {
				if strings.HasPrefix(name, "list") {
					return f.s.ListSpawns(store.ListFilters{IDs: ids})
				}
				if strings.Contains(name, "delivery") {
					return f.s.RecoveryRowsWithDelivery(ids, store.SettleRead{}, delivery)
				}
				return f.s.RecoveryRows(ids, store.SettleRead{})
			})
			if err != nil {
				t.Fatalf("uncontended collection: %v", err)
			}
			fd9CheckRows(t, rows, f, strings.HasPrefix(name, "list"))
			if strings.Contains(name, "delivery") {
				for _, row := range rows {
					observation, found, err := delivery.Lookup(row)
					covered := row.InstanceID == "fd9-live-a" || row.InstanceID == "fd9-live-b"
					if found != covered || err != nil || (observation != nil) != covered {
						t.Fatalf("delivery for %s: found=%v value=%+v err=%v", row.InstanceID, found, observation, err)
					}
					if covered && (observation.Provider != store.AgentClaude || observation.HeldCount != 0 || observation.HandoverCount != 0) {
						t.Fatalf("wrong delivery: %+v", observation)
					}
				}
			}
		})
	}
}

func fd9Processes() *procfix.Checker {
	pc := procfix.New()
	for _, pid := range []int{19001, 19002} {
		pc.Set(pid, procfix.Alive(apitest.LinuxProcStarttime))
	}
	return pc
}

type fd9RefreshProcesses struct {
	*procfix.Checker
	once   sync.Once
	change func() error
	err    error
}

func (pc *fd9RefreshProcesses) StartTime(pid int) (string, bool, bool) {
	pc.once.Do(func() { pc.err = pc.change() })
	return pc.Checker.StartTime(pid)
}

// b.fd9: use real public verbs and a live tail, not only terminal selections.
func TestLargeStoreVerbsFD9(t *testing.T) {
	f := newFD9Store(t)
	now := func() time.Time { return time.Unix(1800000000, 0).UTC() }
	t.Run("list", func(t *testing.T) {
		pc := fd9Processes()
		got, err := fd9ParkedRead(t, f, fd9SpawnSelect, nil, func() (api.ListResult, error) {
			// b.svg: live-tail permission reads have incidental zero-wait work.
			return api.List(f.s.WithImmediateWorkBudgetForTest(30*time.Second), api.RelayView{Procs: pc, Now: now}, api.ListParams{})
		})
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(got.Spawns))
		for _, row := range got.Spawns {
			ids = append(ids, row.InstanceID)
			if row.State != fd9ExpectedState(row.InstanceID) || row.FamilyState != store.StateWaiting || row.Agent != store.AgentClaude {
				t.Fatalf("wrong list values for %s: %+v", row.InstanceID, row)
			}
			if row.PromptMarker == nil || row.PromptMarker.Count != 0 || len(row.PromptMarker.OwnerIDs) != 0 {
				t.Fatalf("unknown/nonempty marker for %s", row.InstanceID)
			}
		}
		fd9IDs(t, ids, f.ids)
		if len(pc.StartTimeCalls()) < 2 || pc.EnvReads() != 0 {
			t.Fatalf("list process checks=%v env reads=%d", pc.StartTimeCalls(), pc.EnvReads())
		}
	})
	for _, name := range []string{"find-missing", "sweep"} {
		t.Run(name, func(t *testing.T) {
			pc, tm := fd9Processes(), tmuxfix.NewRecorder()
			got, err := fd9ParkedRead(t, f, fd9SpawnSelect, nil, func() (api.SweepResult, error) {
				// b.svg: borrow only after the observer owns the fixture pool.
				s := f.s.WithImmediateWorkBudgetForTest(30 * time.Second)
				if name == "sweep" {
					return api.Sweep(context.Background(), s, tm, pc, time.Minute, time.Minute, now, nil)
				}
				return api.FindMissing(context.Background(), s, tm, pc, time.Minute, time.Minute, now, nil)
			})
			if err != nil {
				t.Fatal(err)
			}
			if got.Count != 0 || len(got.IDs) != 0 || got.Unverified != 0 || len(got.UnverifiedIDs) != 0 || len(got.UnownedSessions) != 0 {
				t.Fatalf("unexpected sweep counters: %+v", got)
			}
			ids := make([]string, 0, len(got.Checks))
			for _, check := range got.Checks {
				ids = append(ids, check.InstanceID)
				if check.State != store.StateWaiting || check.FamilyState != store.StateWaiting || check.ProcessLiveness != store.ProcessAlive {
					t.Fatalf("live tail was not checked: %+v", check)
				}
			}
			fd9IDs(t, ids, []string{"fd9-live-a", "fd9-live-b"})
			if len(pc.StartTimeCalls()) < 2 || pc.EnvReads() != 0 {
				t.Fatalf("process checks=%v env reads=%d", pc.StartTimeCalls(), pc.EnvReads())
			}
		})
	}
}

// b.fd9: nil List error alone misses the silently abandoned final refresh.
func TestLargeListRefreshFD9(t *testing.T) {
	f := newFD9Store(t)
	other, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	const sentinel, parent = "fd9-hist-00001", "fd9-hist-00100"
	// Process sampling occurs after selection and before final refresh. Make
	// the real public write here, outside either SELECT's execution context.
	pc := &fd9RefreshProcesses{Checker: fd9Processes(), change: func() error { return other.SetParentID(sentinel, parent) }}
	var refresh atomic.Bool
	var refreshedRows atomic.Int64
	isRefresh := func(q string) bool {
		// Liveness also revalidates individual status rows with an IN list.
		// parent_id distinguishes the final complete ListSpawns projection.
		return fd9SpawnSelect(q) && strings.Contains(q, "parent_id,") && strings.Contains(q, "instance_id IN (")
	}
	before := func(_ context.Context, q string) error {
		if !isRefresh(q) {
			return nil
		}
		if !refresh.Swap(true) {
			// The real SELECT's placeholders establish that every selected ID
			// reached refresh. Exact returned IDs below prove its membership.
			if n := strings.Count(q[strings.Index(q, "instance_id IN ("):], "?"); n != len(f.ids) {
				return fmt.Errorf("refresh got %d IDs, want %d", n, len(f.ids))
			}
			return pc.err
		}
		return nil
	}
	got, err := fd9ParkedRead(t, f, func(q string) bool {
		if !isRefresh(q) {
			return false
		}
		refreshedRows.Add(1)
		return true
	}, before, func() (api.ListResult, error) {
		// b.svg: only the API call borrows an incidental-work budget.
		return api.List(f.s.WithImmediateWorkBudgetForTest(30*time.Second), api.RelayView{Procs: pc, Now: func() time.Time { return time.Unix(1800000000, 0) }}, api.ListParams{})
	})
	if err != nil {
		t.Fatal(err)
	}
	if pc.err != nil {
		t.Fatalf("change sentinel parent between snapshots: %v", pc.err)
	}
	ids := make([]string, 0, len(got.Spawns))
	for _, row := range got.Spawns {
		ids = append(ids, row.InstanceID)
		if row.InstanceID == sentinel && row.ParentID != parent {
			t.Errorf("slow refresh retained stale parent %q; want %q", row.ParentID, parent)
		}
	}
	fd9IDs(t, ids, f.ids)
	if !refresh.Load() {
		t.Fatal("final ID refresh never started")
	}
	// This real, primary-key SELECT returned every row in the store, so its
	// bound ID set covered the exact selection, rather than a same-sized list
	// of duplicates. The assertion also detects a silently incomplete refresh.
	if n := refreshedRows.Load(); n != int64(len(f.ids)) {
		t.Errorf("final refresh iterated %d rows, want all %d selected IDs", n, len(f.ids))
	}
}

func fd9SeedTurn(t *testing.T, s *store.Store, dbPath, id, agent string) {
	t.Helper()
	const promptID = "11111111-1111-4111-8111-111111111111"
	session, path := id+"-session", "/tmp/"+id+".jsonl"
	if _, err := apitest.SeedSpawn(dbPath, id, store.StateWorking, "/tmp", "off", session, false,
		apitest.WithAgent(agent), apitest.WithJsonlPath(path)); err != nil {
		t.Fatal(err)
	}
	if err := storefix.WithSeedPane(dbPath, id, func(g store.HookGate) error {
		g.Event, g.SessionID = "UserPromptSubmit", session
		g.ClaudeTurnStart, g.ClaudePromptID = agent == store.AgentClaude, promptID
		g.CodexTurnStart, g.CodexTurn = agent == store.AgentCodex, "fd9-codex-turn"
		_, applied, err := s.ApplyHookTransitionResult(id, g, store.StateWorking, false, g.Event, "", false)
		if err == nil && !applied.Applied {
			return fmt.Errorf("turn seed refused: %+v", applied)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// b.fd9: the unscoped samplers and Family reads are scalable collections too.
func TestLargeStoreInventoryFD9(t *testing.T) {
	f := newFD9Store(t)
	var claudeIDs, codexIDs, provisionalIDs []string
	const promptID = "11111111-1111-4111-8111-111111111111"
	for _, agent := range []string{store.AgentClaude, store.AgentCodex} {
		for i := 0; i < 2; i++ {
			id := fmt.Sprintf("fd9-sample-%s-%d", agent, i)
			fd9SeedTurn(t, f.s, f.path, id, agent)
			if agent == store.AgentClaude {
				claudeIDs = append(claudeIDs, id)
			} else {
				codexIDs = append(codexIDs, id)
			}
		}
	}
	for i := 0; i < 2; i++ {
		id := fmt.Sprintf("fd9-provisional-%d", i)
		if _, err := apitest.SeedSpawn(f.path, id, store.StateWaiting, "/tmp", "off", id+"-session", false); err != nil {
			t.Fatal(err)
		}
		provisionalIDs = append(provisionalIDs, id)
	}
	t.Run("codex unscoped", func(t *testing.T) {
		rows, err := fd9ParkedRead(t, f, func(q string) bool { return fd9SpawnSelect(q) && strings.Contains(q, "codex_turn") }, nil,
			func() ([]store.CodexTurnSample, error) { return f.s.CodexTurnSamples("") })
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, row := range rows {
			ids = append(ids, row.InstanceID)
			if row.SessionID != row.InstanceID+"-session" || row.JSONLPath != "/tmp/"+row.InstanceID+".jsonl" || row.Turn != "fd9-codex-turn" || row.Identity.Token == "" {
				t.Fatalf("wrong Codex sample: %+v", row)
			}
		}
		fd9IDs(t, ids, codexIDs)
	})
	t.Run("claude unscoped", func(t *testing.T) {
		rows, err := fd9ParkedRead(t, f, func(q string) bool { return fd9SpawnSelect(q) && strings.Contains(q, "turn_starts, state_evidence") }, nil,
			func() ([]store.ClaudeTurnSample, error) { return f.s.ClaudeTurnSamples("") })
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, row := range rows {
			ids = append(ids, row.InstanceID)
			if row.SessionID != row.InstanceID+"-session" || row.JSONLPath != "/tmp/"+row.InstanceID+".jsonl" || row.PromptID != promptID || row.TurnStarts != 1 || row.Identity.Token == "" {
				t.Fatalf("wrong Claude sample: %+v", row)
			}
		}
		fd9IDs(t, ids, claudeIDs)
	})
	t.Run("provisional unscoped", func(t *testing.T) {
		rows, err := fd9ParkedRead(t, f, func(q string) bool { return strings.Contains(q, "WHERE jsonl_path IS NULL") }, nil,
			func() ([]store.ProvisionalTranscript, error) { return f.s.ProvisionalTranscriptsFor("") })
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, row := range rows {
			ids = append(ids, row.InstanceID)
			if row.SessionID != row.InstanceID+"-session" || row.CWD != "/tmp" || row.ConfigDir != "" || row.Identity.Token == "" {
				t.Fatalf("wrong provisional sample: %+v", row)
			}
		}
		fd9IDs(t, ids, provisionalIDs)
	})

	const root, intermediate, owner = "fd9-hist-00000", "fd9-hist-00001", "fd9-prompt-owner"
	if _, err := apitest.SeedSpawn(f.path, owner, store.StateWaiting, "/tmp", "on", "", false); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetParentID(owner, intermediate); err != nil {
		t.Fatal(err)
	}
	var requests []store.PermissionRow
	for i := 0; i < 2; i++ {
		at := time.Unix(1800000000+int64(i), 0).UTC()
		seed, err := apitest.SeedPermissionRequest(f.path, owner, "Bash", apitest.PermissionTimes(at, time.Time{}, time.Time{}, time.Time{}, time.Time{}, ""))
		if err != nil {
			t.Fatal(err)
		}
		row, err := f.s.GetPermissionRequest(owner, seed.RequestToken)
		if err != nil {
			t.Fatal(err)
		}
		requests = append(requests, row)
	}
	familySQL := func(q string) bool { return strings.HasPrefix(q, "WITH RECURSIVE family_prompt_source") }
	t.Run("Family counts", func(t *testing.T) {
		rows, err := fd9ParkedRead(t, f, familySQL, nil, func() ([]store.FamilyPromptReach, error) { return f.s.ReadFamilyPromptCounts(0) })
		if err != nil {
			t.Fatal(err)
		}
		got, want := []string{}, []string{}
		for _, row := range rows {
			got = append(got, fmt.Sprintf("%s/%d/%s/%s/%s", row.Source, row.RecordID, row.InstanceID, row.ReachedInstanceID, row.RequestedAt.Format(time.RFC3339Nano)))
		}
		for _, req := range requests {
			for _, reached := range []string{owner, intermediate, root} {
				want = append(want, fmt.Sprintf("on/%d/%s/%s/%s", req.RequestID, owner, reached, req.CreatedAt.Format(time.RFC3339Nano)))
			}
		}
		fd9IDs(t, got, want)
	})
	t.Run("Family detail through terminal intermediary", func(t *testing.T) {
		rows, err := fd9ParkedRead(t, f, familySQL, nil, func() (store.FamilyPromptRows, error) { return f.s.ReadFamilyPrompts(root, 0) })
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(rows.Requests, requests) || rows.RelayOffRecords == nil || len(rows.RelayOffRecords) != 0 {
			t.Fatalf("Family prompts: got %+v want requests %+v", rows, requests)
		}
	})
	t.Run("list Family marker", func(t *testing.T) {
		got, err := fd9ParkedRead(t, f, familySQL, nil, func() (api.ListResult, error) {
			// b.svg: only the API call borrows an incidental-work budget.
			return api.List(f.s.WithImmediateWorkBudgetForTest(30*time.Second), api.RelayView{Now: func() time.Time { return time.Unix(1800000000, 0) }}, api.ListParams{TmuxSessionName: "ts-" + root})
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Spawns) != 1 || got.Spawns[0].InstanceID != root || !reflect.DeepEqual(got.Spawns[0].PromptMarker, &api.PromptMarker{Count: 2, OwnerIDs: []string{owner}}) {
			t.Fatalf("slow Family count lost marker: %+v", got.Spawns)
		}
	})
}

// b.fd9 TR-2: an abandoned Claude sampler must not publish its worker's
// partial slice. Do not receive entered or join before asserting nil.
func TestClaudeTurnSamplesAbandonFD9(t *testing.T) {
	f := newV5Store(t)
	ids := []string{"fd9-abandon-claude-a", "fd9-abandon-claude-b"}
	for _, id := range ids {
		fd9SeedTurn(t, f.s, f.path, id, store.AgentClaude)
	}
	want, err := f.s.ClaudeTurnSamples("")
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := make([]string, 0, len(want))
	for _, row := range want {
		wantIDs = append(wantIDs, row.InstanceID)
	}
	fd9IDs(t, wantIDs, ids)

	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var watchdogReleased atomic.Bool
	watchdog := time.AfterFunc(30*time.Second, func() { watchdogReleased.Store(true); unblock() })
	next := 0 // only the native worker touches this counter
	stop := store.ObserveReturningRowsForTest(t, f.s, f.path, func(_ context.Context, q string, err error) {
		if err == nil && strings.Contains(q, "turn_starts, state_evidence") {
			next++
			if next == 2 {
				close(entered)
				<-release
			}
		}
	})
	var finishOnce sync.Once
	finish := func() {
		finishOnce.Do(func() {
			unblock()
			watchdog.Stop()
			stop()
			if watchdogReleased.Load() {
				t.Error("watchdog released abandoned Claude worker")
			}
		})
	}
	defer finish()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	rows, err := f.s.WithContext(ctx).ClaudeTurnSamples("")
	// Receiving entered would synchronize with the first append, hiding the
	// unsafe publication's race. Assert the result before that synchronization.
	if rows != nil {
		t.Error("abandoned Claude sampler exposed a partial slice")
	}
	if !errors.Is(err, store.ErrStoreBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("abandoned Claude sampler: %v; want ErrStoreBusy wrapping caller deadline", err)
	}
	select {
	case <-entered:
		t.Log("Claude sampler parked in second successful Rows.Next after first append")
	default:
		t.Error("Claude sampler did not reach second successful Rows.Next")
	}
	finish()
	fresh, err := f.s.ClaudeTurnSamples("")
	sortSamples := func(rows []store.ClaudeTurnSample) {
		slices.SortFunc(rows, func(a, b store.ClaudeTurnSample) int { return strings.Compare(a.InstanceID, b.InstanceID) })
	}
	sortSamples(fresh)
	sortSamples(want)
	if err != nil || !reflect.DeepEqual(fresh, want) {
		t.Errorf("reused Claude sampler = %+v, %v; want complete samples %+v", fresh, err, want)
	}
	if rows != nil {
		t.Error("abandoned Claude slice remained non-nil after cleanup")
	}
}

// b.fd9: removing an execution deadline must preserve immediate contention
// refusal, no partial results and reuse after the blocking owner/lock leaves.
func TestCollectionReadContentionFD9(t *testing.T) {
	f := newFD9Store(t)
	t.Run("held operation slot", func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		exited := make(chan time.Duration, 1)
		var once, releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		var watchdogReleased atomic.Bool
		watchdog := time.AfterFunc(30*time.Second, func() { watchdogReleased.Store(true); unblock() })
		stop := store.ObserveReturningRowsForTest(f.owner, f.s, f.path, func(_ context.Context, q string, err error) {
			if err == nil && fd9SpawnSelect(q) {
				once.Do(func() {
					start := time.Now()
					timer := time.NewTimer(1250 * time.Millisecond)
					defer timer.Stop()
					close(entered)
					<-release
					<-timer.C
					exited <- time.Since(start)
				})
			}
		})
		defer func() {
			unblock()
			watchdog.Stop()
			stop()
			if watchdogReleased.Load() {
				t.Error("watchdog released admission holder before contention checks finished")
			}
		}()
		type result struct {
			rows []store.Spawn
			err  error
		}
		done := make(chan result, 1)
		go func() { rows, err := f.s.ListSpawns(store.ListFilters{}); done <- result{rows, err} }()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("owner did not reach real Rows.Next")
		}
		for i := 0; i < 3; i++ {
			rows, err := f.s.ListSpawns(store.ListFilters{})
			if !errors.Is(err, store.ErrStoreBusy) || rows != nil {
				t.Fatalf("held slot exposed %d rows, error %v", len(rows), err)
			}
		}
		unblock() // all competing calls and their assertions finished
		watchdog.Stop()
		select {
		case got := <-done:
			select {
			case elapsed := <-exited:
				t.Logf("held owner reached real Rows.Next for %v", elapsed)
				if elapsed < 1250*time.Millisecond {
					t.Error("owner did not cross production second")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("owner did not leave Rows.Next")
			}
			if got.err != nil {
				t.Fatalf("uncontended admitted owner abandoned: %v", got.err)
			}
			fd9CheckRows(t, got.rows, f, true)
		case <-time.After(30 * time.Second):
			t.Fatal("admitted owner never completed")
		}
		rows, err := f.s.ListSpawns(store.ListFilters{})
		if err != nil {
			t.Fatalf("read after slot release: %v", err)
		}
		fd9CheckRows(t, rows, f, true)
	})
	t.Run("SQLite read blocking lock", func(t *testing.T) {
		release := store.HoldReadBlockingLockFD9ForTest(t, f.s, f.path)
		defer release()
		rows, err := f.s.RecoveryRows(nil, store.SettleRead{})
		if !errors.Is(err, store.ErrStoreBusy) || rows != nil {
			t.Fatalf("SQLite lock exposed %d rows, error %v", len(rows), err)
		}
		release()
		rows, err = f.s.RecoveryRows(nil, store.SettleRead{})
		if err != nil {
			t.Fatal(err)
		}
		fd9CheckRows(t, rows, f, false)
	})
}
