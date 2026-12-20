package api_test

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// Keep recordingGetStore a legacy GetStore: only this derivative has Notes.
// Future Notes capability tests must reuse notesGetStore.
type notesGetStore struct {
	*recordingGetStore
	text  string
	err   error
	calls []string
	waits []time.Duration
}

func (s *notesGetStore) GetSpawn(id string) (store.Spawn, error) {
	s.calls = append(s.calls, "row:"+id)
	return s.recordingGetStore.GetSpawn(id)
}
func (s *notesGetStore) ReadNotes(id string, wait time.Duration) (string, error) {
	s.calls = append(s.calls, "notes:"+id)
	s.waits = append(s.waits, wait)
	return s.text, s.err
}

// b.oxn SR-5.4: legacy sources remain source compatible and encode explicit null.
func TestNotesLegacyGetStore(t *testing.T) {
	t.Parallel()
	s := &recordingGetStore{spawn: store.Spawn{InstanceID: "legacy", State: store.StateEnded, Notes: "input only"}}
	got, err := api.Get(s, api.RelayView{}, "legacy")
	raw, present := jsonField(t, got, "notes")
	if err != nil || got.Notes != nil || !present || string(raw) != "null" {
		t.Fatalf("legacy Notes = %s (present %v), %v; want null", raw, present, err)
	}
}

// b.oxn SR-5.1/5.4: Active Checks must preserve the optional source capability.
func TestNotesCapabilityProjection(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"pending", "waiting", "working", "ask_user", "check_permission", "ended", "missing"} {
		for _, text := range []string{"", "private\n雪\tλ"} {
			t.Run(state+fmt.Sprint(len(text)), func(t *testing.T) {
				s := &notesGetStore{recordingGetStore: &recordingGetStore{spawn: store.Spawn{
					InstanceID: "capable", State: state, Agent: store.AgentCodex, Notes: "wrong input-only Notes",
					Labels: map[string]string{"x": "y"},
				}}, text: text}
				got, err := api.Get(s, api.RelayView{}, "capable")
				if err != nil || got.Notes == nil || *got.Notes != text {
					t.Fatalf("Notes = %v, %v; want %q", got.Notes, err, text)
				}
				if !slices.Equal(s.waits, []time.Duration{0}) || len(s.calls) < 2 || s.calls[len(s.calls)-1] != "notes:capable" || !strings.HasPrefix(s.calls[0], "row:") {
					t.Fatalf("Notes read must follow the row exactly once, with zero wait: %v / %v", s.calls, s.waits)
				}
				raw := jsonOf(t, got)
				encoded, _ := json.Marshal(text)
				if !strings.Contains(raw, string([]byte("\"labels\":{\"x\":\"y\"},\"notes\":"))+string(encoded)+",\"started_at\":") {
					t.Fatalf("Notes missing, changed, or misplaced after labels: %s", raw)
				}
			})
		}
	}
}

// b.oxn SR-5.2/C1: busy is unread null; other failures keep the empty row/error.
func TestNotesCapabilityFailure(t *testing.T) {
	t.Parallel()
	for _, failure := range []error{errors.New("injected read failure"), store.ErrStoreBusy, fmt.Errorf("wrapped: %w", store.ErrStoreBusy)} {
		s := &notesGetStore{recordingGetStore: &recordingGetStore{spawn: store.Spawn{InstanceID: "failed", State: store.StateEnded}}, text: "must not escape", err: failure}
		got, err := api.Get(s, api.RelayView{}, "failed")
		if errors.Is(failure, store.ErrStoreBusy) {
			raw, present := jsonField(t, got, "notes")
			if err != nil || got.InstanceID != "failed" || got.State != store.StateEnded || !present || string(raw) != "null" {
				t.Fatalf("busy Notes must retain row with null: %s, %v", jsonOf(t, got), err)
			}
		} else if !errors.Is(err, failure) || jsonOf(t, got) != emptyGetJSON {
			t.Fatalf("failed Notes read = %s, %v; calls=%v", jsonOf(t, got), err, s.waits)
		}
		if !slices.Equal(s.waits, []time.Duration{0}) || strings.Contains(jsonOf(t, got), s.text) {
			t.Fatalf("Notes failure retried, waited, or exposed text: %v", s.waits)
		}
	}
	s := &notesGetStore{recordingGetStore: &recordingGetStore{spawn: store.Spawn{InstanceID: "other"}}}
	if _, err := api.Get(s, api.RelayView{}, "unknown"); !errors.Is(err, store.ErrSpawnNotFound) || len(s.waits) != 0 {
		t.Fatalf("unknown ID read Notes: %v / %v", err, s.waits)
	}
}

// notesClient opens an isolated Notes test client with a recording tmux client
// and an optional logger. Future Notes client tests must reuse this fixture.
func notesClient(t *testing.T, path string, logger ...*log.Logger) *api.Client {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "config.toml")
	apitest.WriteKeysConfig(t, cfg, apitest.ConfigKeys{StoreBusyTimeoutMs: 10000})
	options := api.Options{StorePath: path, ConfigPath: cfg, TmuxClient: tmuxfix.NewRecorder()}
	if len(logger) > 0 {
		options.Logger = logger[0]
	}
	c, err := api.New(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// b.oxn: real stores distinguish valid no-table/no-record emptiness from null,
// including terminal rows and exact 1,024-byte multibyte Notes.
func TestNotesClientReadSurfaces(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	if _, err := apitest.SeedSpawn(path, "absent-table", "ended", "/tmp", "off", "", true); err != nil {
		t.Fatal(err)
	}
	c := notesClient(t, path)
	empty, err := c.Get("absent-table")
	if err != nil || empty.Notes == nil || *empty.Notes != "" {
		t.Fatalf("table absent: %+v / %v", empty.Notes, err)
	}
	rows := apitest.SeedNotesReadSurface(t, path)
	ids := []string{"unknown", "absent-table"}
	want := map[string]string{"absent-table": ""}
	for _, r := range rows {
		ids = append(ids, r.ID)
		want[r.ID] = r.Notes
	}
	slices.Reverse(ids)
	var notesReads atomic.Int32
	var historyPhase atomic.Int32 // batch, then one phase per single Get
	historyRead := make([]atomic.Bool, len(want)+1)
	stop, err := api.ObserveClientSQLiteForTest(c, func(d driver.Driver) driver.Driver {
		return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(ctx context.Context, q string) error {
			// b.p85: incidental history work must not inherit the production second.
			if strings.HasPrefix(q, "SELECT session_id,") && strings.Contains(q, "FROM session_history") {
				historyRead[historyPhase.Load()].Store(true)
				if deadline, ok := ctx.Deadline(); !ok || !deadline.After(time.Now().Add(1100*time.Millisecond)) {
					t.Errorf("Notes phase %d history SQL deadline = %v (bounded=%v); want more than 1.1s", historyPhase.Load(), deadline, ok)
				}
			}
			if strings.HasPrefix(q, "SELECT s.busy_conversation_id, candidate.conversation_id") {
				notesReads.Add(1)
			}
			return nil
		}})
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stop(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	many, err := c.GetMany(ids)
	if err != nil || !slices.Equal(many.NotFound, []string{"unknown"}) || len(many.Spawns) != len(want) {
		t.Fatalf("many=%+v / %v", many, err)
	}
	if notesReads.Load() != int32(len(want)) {
		t.Fatalf("Notes reads=%d; want one per found row (%d)", notesReads.Load(), len(want))
	}
	found := []string{}
	for i, row := range many.Spawns {
		historyPhase.Store(int32(i + 1))
		found = append(found, row.InstanceID)
		one, err := c.Get(row.InstanceID)
		if err != nil || one.Notes == nil || row.Notes == nil || *row.Notes != want[row.InstanceID] || *one.Notes != *row.Notes {
			t.Fatalf("%s get/many Notes=%v / %v / %v", row.InstanceID, one.Notes, row.Notes, err)
		}
	}
	if !slices.Equal(found, ids[:len(ids)-1]) {
		t.Fatalf("order=%v; want %v", found, ids)
	}
	if notesReads.Load() != 2*int32(len(want)) {
		t.Fatalf("Notes reads=%d; want %d", notesReads.Load(), 2*len(want))
	}
	for i := range historyRead {
		if !historyRead[i].Load() {
			t.Errorf("Notes phase %d never reached its session-history SQL", i)
		}
	}
}

// b.oxn: observe the actual Notes SELECT, not an earlier generic row failure.
// A later-entry busy read retains the batch with just that entry unread; other
// failures discard it and stop later reads. Diagnostics never expose Notes.
func TestNotesClientFailureBoundary(t *testing.T) {
	// Serial: scans the shared trail after draining its accepted writes.
	for _, method := range []string{"get", "get-many"} {
		for _, kind := range []string{"generic", "busy", "not-found"} {
			t.Run(method+"/"+kind, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "state.db")
				for _, id := range []string{"first", "second", "third"} {
					if _, err := apitest.SeedSpawn(path, id, "ended", "/tmp", "off", "", true, apitest.WithNotes("PRIVATE-NOTES\n雪")); err != nil {
						t.Fatal(err)
					}
				}
				var logs bytes.Buffer
				c := notesClient(t, path, log.New(&logs, "", 0))
				failure := error(errors.New("driver diagnostic PRIVATE-NOTES\n雪"))
				if kind == "busy" {
					failure = store.ErrStoreBusy
				}
				if kind == "not-found" {
					failure = store.ErrSpawnNotFound
				}
				var calls atomic.Int32
				failAt := int32(1)
				if method == "get-many" {
					failAt = 2
				}
				stop, err := api.ObserveClientSQLiteForTest(c, func(d driver.Driver) driver.Driver {
					return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
						if strings.HasPrefix(q, "SELECT text FROM ") && calls.Add(1) == failAt {
							return failure
						}
						return nil
					}})
				})
				if err != nil {
					t.Fatal(err)
				}
				var readErr error
				if method == "get" {
					row, err := c.Get("first")
					readErr = err
					if kind == "busy" {
						raw, present := jsonField(t, row, "notes")
						if err != nil || row.InstanceID != "first" || !present || string(raw) != "null" {
							t.Errorf("busy get must retain row with null: %s / %v", jsonOf(t, row), err)
						}
					} else if jsonOf(t, row) != emptyGetJSON {
						t.Errorf("failed get returned %s", jsonOf(t, row))
					}
				} else {
					batch, err := c.GetMany([]string{"first", "second", "third"})
					readErr = err
					if kind == "busy" {
						if err != nil || len(batch.Spawns) != 3 || batch.NotFound == nil || len(batch.NotFound) != 0 {
							t.Fatalf("busy get-many must retain batch: %s / %v", jsonOf(t, batch), err)
						}
						for i, id := range []string{"first", "second", "third"} {
							row := batch.Spawns[i]
							if row.InstanceID != id || (i == 1 && row.Notes != nil) || (i != 1 && (row.Notes == nil || *row.Notes != "PRIVATE-NOTES\n雪")) {
								t.Errorf("busy batch entry %d lost identity or per-entry Notes", i)
							}
						}
						if raw, present := jsonField(t, batch.Spawns[1], "notes"); !present || string(raw) != "null" {
							t.Error("busy batch entry must encode notes:null")
						}
					} else if jsonOf(t, batch) != `{"spawns":[],"not_found":[]}` {
						t.Errorf("partial batch: %s", jsonOf(t, batch))
					}
				}
				wantCalls := failAt
				if kind == "busy" && method == "get-many" {
					wantCalls = 3
				}
				if (kind == "busy" && readErr != nil) || (kind != "busy" && !errors.Is(readErr, failure)) || strings.Contains(fmt.Sprint(readErr)+logs.String(), "PRIVATE-NOTES") || calls.Load() != wantCalls {
					t.Fatalf("Notes failure: error=%v calls=%d; want safe error and %d", readErr, calls.Load(), failAt)
				}
				drainTrail(t)
				if strings.Contains(jsonOf(t, readAPITrailLines(t)), "PRIVATE-NOTES") {
					t.Fatal("Notes leaked into audit trail")
				}
				// Validation and unknown IDs must never reach the Notes read.
				before := calls.Load()
				_, _ = c.GetMany([]string{"first", "first"})
				unknown, err := c.GetMany([]string{"unknown"})
				if err != nil || jsonOf(t, unknown.Spawns) != "[]" || calls.Load() != before {
					t.Fatalf("validation/unknown read Notes: %+v %v", unknown, err)
				}
				if err := stop(context.Background()); err != nil {
					t.Fatal(err)
				}

			})
		}
	}
}

// b.oxn: Notes are read in a later snapshot. Stage a real same-agent reuse
// before the Notes binding SELECT; the already-read terminal row stays terminal.
func TestNotesClientSeparateSnapshot(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"get", "get-many"} {
		t.Run(method, func(t *testing.T) {
			e := newReuseEnv(t)
			r := e.seedReusable(t, agentGone, reuseRowSpec{Age: rlkSettled(e), Bare: true})
			c, _ := e.client(t)
			var staged atomic.Bool
			stop, err := api.ObserveClientSQLiteForTest(c, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
					if strings.HasPrefix(q, "SELECT s.busy_conversation_id, candidate.conversation_id") && staged.CompareAndSwap(false, true) {
						before, found, err := e.st.ReadForReuse(r.ID)
						if err != nil || !found {
							return fmt.Errorf("reuse fixture: %v", err)
						}
						fresh := store.Spawn{Agent: before.Agent, CWD: r.CWD, TmuxSessionName: r.Name, RelayMode: "off",
							StartedAt: e.clock.Now(), LaunchStartedAtMillis: e.clock.Now().UnixMilli(),
							Identity: store.LaunchIdentity{Token: "1122334455667788"}, Notes: "later committed Notes\n雪"}
						applied, _, _, err := e.st.ResetForReuse(r.ID, before.Snapshot, before.Agent, storefix.WithExit(t, e.st, r.ID, fresh))
						if err != nil {
							return err
						}
						if applied != store.CondApplied {
							return errors.New("reuse did not apply")
						}
					}
					return nil
				}})
			})
			if err != nil {
				t.Fatal(err)
			}
			var row api.SpawnRow
			if method == "get" {
				row, err = c.Get(r.ID)
			} else {
				var many api.GetManyResult
				many, err = c.GetMany([]string{r.ID})
				if len(many.Spawns) == 1 {
					row = many.Spawns[0]
				}
			}
			if stopErr := stop(context.Background()); stopErr != nil {
				t.Fatal(stopErr)
			}
			if err != nil || !staged.Load() || row.State != "ended" || row.Notes == nil || *row.Notes != "later committed Notes\n雪" {
				t.Fatalf("separate row/Notes snapshots: state=%s notes=%v staged=%v error=%v", row.State, row.Notes, staged.Load(), err)
			}
		})
	}
}

// b.oxn: both verbs finish before the WAL writer is released. The watchdog
// bounds deadlocks; it is not an elapsed-time assertion.
func TestNotesClientHeldWALWriter(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"get", "get-many"} {
		t.Run(method, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			if _, err := apitest.SeedSpawn(path, "wal-notes", "ended", "/tmp", "off", "", true, apitest.WithNotes("committed WAL\n雪")); err != nil {
				t.Fatal(err)
			}
			c := notesClient(t, path)
			release := apitest.HoldWriteLock(t, path, time.Minute)
			defer release()
			done := make(chan error, 1)
			go func() {
				var row api.SpawnRow
				var err error
				if method == "get" {
					row, err = c.Get("wal-notes")
				} else {
					var many api.GetManyResult
					many, err = c.GetMany([]string{"wal-notes"})
					if len(many.Spawns) == 1 {
						row = many.Spawns[0]
					}
				}
				if err == nil && (row.Notes == nil || *row.Notes != "committed WAL\n雪") {
					err = errors.New("committed Notes changed under WAL writer")
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				release()
				<-done
				t.Fatal("Notes read waited for held WAL writer")
			}
		})
	}
}

// b.oxn: the Light Row projection must not call even a failing Notes reader.
type notesListSpy struct {
	failingListStore
	calls int
}

func (s *notesListSpy) ReadNotes(string, time.Duration) (string, error) {
	s.calls++
	return "", errors.New("Notes unavailable")
}
func TestNotesListDoesNotRead(t *testing.T) {
	t.Parallel()
	s := &notesListSpy{failingListStore: failingListStore{rows: []api.Spawn{{InstanceID: "light", State: "ended", Agent: "codex", Notes: "input only"}}}}
	got, err := api.List(s, api.RelayView{}, api.ListParams{})
	if err != nil || s.calls != 0 || len(got.Spawns) != 1 {
		t.Fatalf("list read Notes: calls=%d error=%v", s.calls, err)
	}
	apitest.CheckLightList(t, []byte(jsonOf(t, got)))
	if _, ok := jsonField(t, got.Spawns[0], "notes"); ok {
		t.Fatal("list exposed Notes")
	}
}

// b.oxn: reuse the Light Row key checker; select nonempty pairs across every
// state and every existing filter, preserving the ten declared keys.
func TestNotesListStatusExclusion(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	rows := apitest.SeedNotesReadSurface(t, path)
	c := notesClient(t, path)

	for _, tc := range apitest.NotesListCases(rows) {
		p := api.ListParams{}
		for k, v := range tc.Params {
			switch k {
			case "state":
				p.State = v.([]string)
			case "label":
				p.Labels = v.([]string)
			case "parent":
				p.Parent = v.(string)
			case "cwd":
				p.Cwd = v.(string)
			case "tmux_session_name":
				p.TmuxSessionName = v.(string)
			case "limit":
				p.Limit = v.(int)
			}
		}
		got, err := c.List(p)
		if err != nil {
			t.Fatal(err)
		}
		apitest.CheckNotesLightList(t, []byte(jsonOf(t, got)), tc.IDs)
	}
	for _, r := range rows {
		got, err := c.Status(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, present := jsonField(t, got, "notes"); present {
			t.Fatal("status exposed Notes")
		}
	}
	// The static declaration guard for ListRow remains TestListRowKeySet.
	if _, ok := reflect.TypeOf(api.StatusResult{}).FieldByName("Notes"); ok {
		t.Fatal("StatusResult gained Notes")
	}
}

// b.oxn: block the real Notes binding SELECT until its own bounded read
// cancels. Completion must precede releasing the fixture or the write timeout.
func TestNotesClientUnavailable(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"get", "get-many"} {
		t.Run(method, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			if _, err := apitest.SeedSpawn(path, "unavailable", "ended", "/tmp", "off", "", true, apitest.WithNotes("private unavailable Notes")); err != nil {
				t.Fatal(err)
			}
			c := notesClient(t, path)
			// b.p85: this read deliberately waits for its production deadline.
			api.SetImmediateWorkBudgetForTest(c, 0)
			held := make(chan struct{})
			var entered atomic.Bool
			stop, err := api.ObserveClientSQLiteForTest(c, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(ctx context.Context, q string) error {
					if strings.HasPrefix(q, "SELECT s.busy_conversation_id, candidate.conversation_id") {
						entered.Store(true)
						select {
						case <-ctx.Done():
							return ctx.Err()
						case <-held:
							return nil
						}
					}
					return nil
				}})
			})
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if method == "get" {
					got, err := c.Get("unavailable")
					raw, present := jsonField(t, got, "notes")
					if got.InstanceID != "unavailable" || !present || string(raw) != "null" {
						t.Error("unavailable Notes must retain row with null")
					}
					done <- err
				} else {
					got, err := c.GetMany([]string{"unavailable"})
					if len(got.Spawns) != 1 || got.Spawns[0].InstanceID != "unavailable" || got.NotFound == nil || len(got.NotFound) != 0 {
						t.Error("unavailable Notes must retain batch with null")
					} else if raw, present := jsonField(t, got.Spawns[0], "notes"); !present || string(raw) != "null" {
						t.Error("unavailable batch entry must encode notes:null")
					}
					done <- err
				}
			}()
			var readErr error
			select {
			case readErr = <-done:
			case <-time.After(5 * time.Second):
				close(held)
				<-done
				_ = stop(context.Background())
				t.Fatal("Notes read waited for the held boundary")
			}
			close(held)
			if err := stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !entered.Load() || readErr != nil {
				t.Fatalf("unavailable Notes: entered=%v error=%v", entered.Load(), readErr)
			}
		})
	}
}
