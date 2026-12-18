package store_test

// SR-5.2 versioning test: every exported spawns write advances row_version by
// exactly one and leaves the store_id unchanged (SR-5.1); later Epics append
// their new writes to rowVersionWrites.
// SeedSpawn's store calls advance the version but its options and defaults do
// not, so the seeded version depends on the seed path: assert deltas only.

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.rho: a comparison is exact (including zero and int64 values beyond JS's
// safe range), reports raw state, and never changes a row or its requests.
func TestRowGuardStandaloneComparison(t *testing.T) {
	cases := []struct {
		name, state       string
		current, expected int64
		absent            bool
	}{
		{"zero matches", store.StatePending, 0, 0, false},
		{"working matches without a state predicate", store.StateWorking, 17, 17, false},
		{"stale zero", store.StateWaiting, 17, 0, false},
		{"future version", store.StateEnded, 17, 18, false},
		{"negative is not clamped", store.StateWaiting, 0, -1, false},
		{"int64 precision", store.StateWorking, 1<<53 + 1, 1 << 53, false},
		{"int64 upper bound", store.StateMissing, math.MaxInt64, math.MaxInt64 - 1, false},
		{"absent is not a version mismatch", store.StateWaiting, 17, 17, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newV5Store(t)
			id := f.seed(tc.state, "row-guard-session", append(rowVersionSeed(), apitest.WithRowVersion(tc.current))...)
			token := seedRequest(t, f, id)
			before := f.rawColumns(id)
			request, err := f.s.GetPermissionRequest(id, token)
			if err != nil {
				t.Fatal(err)
			}
			target := id
			if tc.absent {
				target = "absent-row-guard"
			}
			err = f.s.CheckRowVersionWithin(target, tc.expected, store.DefaultLockWait)
			switch {
			case tc.absent:
				if !errors.Is(err, store.ErrSpawnNotFound) {
					t.Errorf("absent comparison must wrap ErrSpawnNotFound; got %T", err)
				}
			case tc.current == tc.expected:
				if err != nil {
					t.Errorf("matching comparison must succeed; got %T", err)
				}
			default:
				assertRowGuardMismatch(t, err, tc.current, tc.state)
			}
			if !reflect.DeepEqual(f.rawColumns(id), before) {
				t.Error("comparison changed the spawns row")
			}
			if after, err := f.s.GetPermissionRequest(id, token); err != nil || !reflect.DeepEqual(after, request) {
				t.Error("comparison changed a permission request")
			}
			assertStoreIDKept(t, f)
		})
	}
}

func assertRowGuardMismatch(t *testing.T, err error, version int64, state string) {
	t.Helper()
	var mismatch *store.RowVersionMismatch
	if !errors.As(err, &mismatch) || mismatch == nil {
		t.Errorf("comparison must return *store.RowVersionMismatch; got %T", err)
		return
	}
	if mismatch.RowVersion != version || mismatch.State != state {
		t.Errorf("mismatch version/state = %d/%q; want %d/%q", mismatch.RowVersion, mismatch.State, version, state)
	}
	if err.Error() != "store: row version changed" {
		t.Error("mismatch error must contain only the constant store refusal text")
	}
	got, marshalErr := json.Marshal(mismatch)
	want, _ := json.Marshal(struct {
		RowVersion int64  `json:"row_version"`
		State      string `json:"state"`
	}{version, state})
	if marshalErr != nil || string(got) != string(want) {
		t.Error("mismatch must encode only the current row_version and raw state")
	}
}

// b.rho: a WAL read alone could succeed while a hook owns the write lock.
// The final check must instead respect both its lock budget and cancellation.
func TestRowGuardStandaloneLockBounds(t *testing.T) {
	for _, mode := range []string{"busy", "cancelled caller", "cancel at begin"} {
		t.Run(mode, func(t *testing.T) {
			f := newV5Store(t)
			id := f.seed(store.StateWaiting, "", rowVersionSeed()...)
			before := f.rawColumns(id)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancelled caller" {
				cancel()
			}
			if mode == "cancel at begin" {
				store.ObserveDecisionBoundaryForTest(t, f.s, f.path, func(_ context.Context, q string) error {
					if q == "BEGIN IMMEDIATE" {
						cancel()
					}
					return nil
				}, nil)
			}
			release := apitest.HoldWriteLock(t, f.path, 10*time.Second)
			err := f.s.WithContext(ctx).CheckRowVersionWithin(id, before.RowVersion.(int64), 25*time.Millisecond)
			release()
			if !errors.Is(err, store.ErrStoreBusy) {
				t.Errorf("write-lock bound/cancellation must wrap ErrStoreBusy; got %T", err)
			}
			if !reflect.DeepEqual(f.rawColumns(id), before) {
				t.Error("failed locked comparison changed the row")
			}
		})
	}
}

// b.rho: read the version after BEGIN IMMEDIATE, never before waiting for it.
// A real soft hook before BEGIN changes the version while keeping raw state.
func TestRowGuardStandaloneHookBeforeBegin(t *testing.T) {
	f := newV5Store(t)
	id := f.seed(store.StateWaiting, "", rowVersionSeed()...)
	expected := rvExamine(t, f, id).RowVersion
	writer, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	store.ObserveDecisionBoundaryForTest(t, f.s, f.path, func(_ context.Context, q string) error {
		if q == "BEGIN IMMEDIATE" {
			close(entered)
			<-release
		}
		return nil
	}, nil)
	done := make(chan error, 1)
	go func() { done <- f.s.CheckRowVersionWithin(id, expected, 5*time.Second) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("comparison returned before acquiring the write lock; got %T", err)
	case <-time.After(10 * time.Second):
		t.Fatal("comparison never attempted BEGIN IMMEDIATE")
	}
	rvSoftRefresh(t, &v5Store{t: t, path: f.path, s: writer}, id)
	before := f.rawColumns(id)
	if before.RowVersion != expected+1 || before.State != store.StateWaiting {
		t.Fatal("soft hook did not advance exactly once while preserving raw state")
	}
	unblock()
	select {
	case err := <-done:
		assertRowGuardMismatch(t, err, expected+1, store.StateWaiting)
	case <-time.After(10 * time.Second):
		t.Fatal("comparison did not finish after the earlier writer committed")
	}
	if !reflect.DeepEqual(f.rawColumns(id), before) {
		t.Error("stale comparison changed the hook's row")
	}
}

// b.rho: the caller comparison precedes adoption's own single version advance,
// and a matching caller version does not replace the full snapshot predicate.
func TestRowGuardAdoption(t *testing.T) {
	for _, mode := range []string{"match", "zero matches", "stale guard", "stale snapshot", "absent"} {
		t.Run(mode, func(t *testing.T) {
			f := newV5Store(t)
			opts := rowVersionSeed()
			if mode == "zero matches" {
				opts = append(opts, apitest.WithRowVersion(0))
			}
			id := f.seed(store.StateWaiting, "", opts...)
			token := seedRequest(t, f, id)
			examined := rvExamine(t, f, id).Snapshot
			expected := examined.RowVersion
			if mode == "stale guard" || mode == "stale snapshot" {
				rvSoftRefresh(t, f, id)
				current := rvExamine(t, f, id)
				if mode == "stale guard" {
					examined = current.Snapshot // a reread must not refresh the caller's guard
				} else {
					expected = current.RowVersion // the full older snapshot must still refuse
				}
			}
			before := f.rawColumns(id)
			request, err := f.s.GetPermissionRequest(id, token)
			if err != nil {
				t.Fatal(err)
			}
			target := id
			if mode == "absent" {
				target = "absent-row-guard"
			}
			identity := createdIdentity()
			got, err := f.s.AdoptIdentityIfUnchangedGuarded(target, examined, identity, expected)
			want := before
			switch mode {
			case "stale guard":
				assertRowGuardMismatch(t, err, before.RowVersion.(int64), store.StateWaiting)
			case "stale snapshot":
				if err != nil || got != store.CondChanged {
					t.Errorf("matching guard must retain snapshot refusal; got %v, %T", got, err)
				}
			case "absent":
				if !errors.Is(err, store.ErrSpawnNotFound) {
					t.Errorf("guarded absent adoption must wrap ErrSpawnNotFound; got %T", err)
				}
			default:
				if err != nil || got != store.CondApplied {
					t.Errorf("matching guarded adoption must apply; got %v, %T", got, err)
				}
				want = withIdentity(before, identity)
				want.RowVersion = before.RowVersion.(int64) + 1
			}
			if !reflect.DeepEqual(f.rawColumns(id), want) {
				t.Error("adoption must change only identity and exactly one row version on success, and nothing on refusal")
			}
			if after, err := f.s.GetPermissionRequest(id, token); err != nil || !reflect.DeepEqual(after, request) {
				t.Error("guarded adoption changed a permission request")
			}
		})
	}
}

// b.rho: a real hook before the writer's BEGIN must be seen inside that
// transaction. Also inject at a second BEGIN if one occurs: a separate locked
// precheck must not leave a gap before adoption, replay or input admission.
func TestRowGuardWritesRecheckAtTransaction(t *testing.T) {
	for _, operation := range []string{"adoption", "busy replay", "input bind", "input native", "input manual"} {
		for _, boundary := range []int{1, 2} {
			t.Run(operation+"/"+[]string{"first BEGIN", "second BEGIN if present"}[boundary-1], func(t *testing.T) {
				var s *store.Store
				var path, id string
				var input *inputStoreFixture
				var busy store.BusySendAdmissionRequest
				if strings.HasPrefix(operation, "input ") {
					input = newInputStore(t, operation == "input bind")
					s, path, id = input.s, input.path, input.g.Identity.InstanceID
				} else {
					s, path = storefix.OpenTempStore(t)
					id = admissionAgent(t, path, "")
					if operation == "busy replay" {
						confirmed := true
						busy = store.BusySendAdmissionRequest{InstanceID: id, Text: []byte("owned replay"),
							CallerUUID: "f10df51e-b881-47ef-9cf4-47057a670e44", DeliveryRequestID: "guarded-race", Confirmed: &confirmed}
						if _, err := s.AdmitBusySend(busy); err != nil {
							t.Fatal(err)
						}
					}
				}
				f := &v5Store{t: t, path: path, s: s}
				row := rvExamine(t, f, id)
				expected := row.RowVersion
				counts := storefix.ReadBusySendCounts(t, path)
				gate := rvAgentGate(t, f, id)
				writer, err := store.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Close()
				begins, hooked := 0, false
				var afterHook apitest.SpawnColumns
				store.ObserveDecisionBoundaryForTest(t, s, path, func(_ context.Context, q string) error {
					if q != "BEGIN IMMEDIATE" {
						return nil
					}
					begins++
					if begins != boundary {
						return nil
					}
					applied, err := writer.ApplyHookTransition(id, gate, "", true, "row_guard_test", "", false)
					if err != nil {
						return err
					}
					if !applied.Applied {
						return errors.New("test soft hook was not applied")
					}
					afterHook, err = apitest.ReadSpawnColumns(path, id)
					hooked = err == nil
					return err
				}, nil)
				switch operation {
				case "adoption":
					_, err = s.AdoptIdentityIfUnchangedGuarded(id, row.Snapshot, createdIdentity(), expected)
				case "busy replay":
					busy.IfRowVersion = &expected
					_, err = s.AdmitBusySend(busy)
				default:
					g := input.g
					g.IfRowVersion = &expected
					if operation == "input bind" {
						_, err = s.BindInputLaunch(context.Background(), *input.l, g)
					} else {
						if operation == "input manual" {
							g.Manual = true
							input.a.Phase, input.a.ManualInterference = "manual_input", true
						}
						_, _, err = s.SaveInputAttempt(context.Background(), *input.l, g, input.a)
					}
				}
				if !hooked {
					if boundary == 1 || err != nil {
						t.Errorf("writer must acquire a transaction and honor its precondition; got %T", err)
					}
					return // a single transaction has no second-BEGIN gap to inject into
				}
				assertRowGuardMismatch(t, err, row.RowVersion+1, row.State)
				if !reflect.DeepEqual(f.rawColumns(id), afterHook) || storefix.ReadBusySendCounts(t, path) != counts {
					t.Error("writer changed the hook's row or busy-send records after a stale precondition")
				}
				if input != nil {
					l, readErr := s.ReadInputLaunch(context.Background(), input.l.Identity.Token)
					if readErr != nil || l == nil || !reflect.DeepEqual(l, input.l) {
						t.Fatal("late public mismatch changed input launch ownership")
					}
					a, readErr := s.ReadInputAttempt(context.Background(), *l, input.a.RequestID)
					if readErr != nil || a != nil {
						t.Error("late public mismatch inserted an input intent")
					}
				}
			})
		}
	}
}

// rowVersionCase is one spawns write run against a freshly seeded row.
type rowVersionCase struct {
	name    string
	state   string                                    // seeded state
	session string                                    // seeded session_id; "" for none
	opts    []apitest.SpawnOption                     // seed options beyond rowVersionSeed
	setup   func(t *testing.T, f *v5Store, id string) // optional, runs before the first read
	write   func(t *testing.T, f *v5Store, id string) // the write under test; checks its own return
	clears  bool                                      // the write sets a state other than pending
	// wantState is the state after the write, confirming the branch ran; "" skips it.
	wantState string
	// identity is the server and pane identity the write stores; nil keeps it.
	identity *store.LaunchIdentity
	// writesToken: the write also stores identity's launch token and socket.
	writesToken bool
	// launchStart is the launch_started_at the write sets; 0 = cleared or kept per clears.
	launchStart int64
	// noLaunchStart: the setup's own hook writes cleared the seeded launch
	// start (the relay hook's first write does), so the write must leave it NULL.
	noLaunchStart bool
	// lifeWrite is the life_number and no_pre_trust the write stores (reuse); nil keeps them.
	lifeWrite map[string]any
	// check runs further assertions on the row before and after the write; nil skips.
	check func(t *testing.T, before, after apitest.SpawnColumns)
}

// rvTurnStarts is the Turn Start counter rowVersionSeed stores.
const rvTurnStarts int64 = 5

// rowVersionSeed sets every column no write may touch, the launch start and
// the Turn Start counter to a non-default value so "unchanged" and "cleared"
// are never vacuous. Its identity records the agent's pane, so the agent's
// hooks apply (SR-22.9).
func rowVersionSeed() []apitest.SpawnOption {
	return []apitest.SpawnOption{
		apitest.WithLifeNumber(7),
		apitest.WithNoPreTrust(),
		apitest.WithLaunchIdentity(fullIdentity()),
		apitest.WithLaunchStartedAt(1767225600123),
		apitest.WithTurnStarts(rvTurnStarts),
	}
}

// seedCase seeds c's row, runs its setup, and returns the row id.
func seedCase(t *testing.T, f *v5Store, c rowVersionCase) string {
	t.Helper()
	id := f.seed(c.state, c.session, append(rowVersionSeed(), c.opts...)...)
	if c.setup != nil {
		c.setup(t, f, id)
	}
	return id
}

// stableColumns are the columns a versioned write keeps (SR-5.2), except that
// MoveToPending and RestoreAfterFailedResume write launch_token and
// tmux_socket (c.writesToken). The six identity columns (identityColumns) are
// kept too, except by RecordLaunchIdentity, AdoptIdentityIfUnchanged,
// AdoptIdentityIfSameLife, MoveToPending and RestoreAfterFailedResume, which
// write them (c.identity). Reuse's reset and restore write all of them
// (c.writesToken, c.identity, c.lifeWrite).
func stableColumns(c apitest.SpawnColumns) map[string]any {
	return map[string]any{
		"life_number": c.LifeNumber, "no_pre_trust": c.NoPreTrust,
		"launch_token": c.LaunchToken, "tmux_socket": c.TmuxSocket,
	}
}

// assertColumns fails unless after holds want's values; before must be non-default.
func assertColumns(t *testing.T, before, after, want map[string]any) {
	t.Helper()
	for col, v := range before {
		if v == nil || v == int64(0) {
			t.Fatalf("seed left %s at a default (%#v); the column check would be vacuous", col, v)
		}
		if !reflect.DeepEqual(after[col], want[col]) {
			t.Errorf("%s: %#v -> %#v, want %#v", col, v, after[col], want[col])
		}
	}
}

// rvNilIfZero is v as a NULLable column stores it: the zero value as NULL.
func rvNilIfZero[T comparable](v T) any {
	var zero T
	if v == zero {
		return nil
	}
	return v
}

// assertVersionedWrite checks the SR-5.2 rules between two reads of one row:
// stable columns kept, identity columns kept or as c.identity stores them,
// launch token and socket kept or as c.identity stores them (c.writesToken).
func assertVersionedWrite(t *testing.T, before, after apitest.SpawnColumns, c rowVersionCase) {
	t.Helper()
	wantStable := stableColumns(before)
	if c.writesToken {
		wantStable["launch_token"], wantStable["tmux_socket"] = rvNilIfZero(c.identity.Token), rvNilIfZero(c.identity.Socket)
		if wantStable["launch_token"] == before.LaunchToken || wantStable["tmux_socket"] == before.TmuxSocket {
			t.Fatal("token or socket before the write equals the written one; the write check would be vacuous")
		}
	}
	assertColumns(t, rvLifeWritten(t, before, after, c), stableColumns(after), wantStable)
	if c.identity == nil {
		assertColumns(t, identityColumns(before), identityColumns(after), identityColumns(before))
	} else {
		// A write of the identity may start from a NULL one (the restore), so
		// the vacuity guard is that the written identity differs from before.
		wantID := wantIdentityColumns(*c.identity)
		if reflect.DeepEqual(wantID, identityColumns(before)) {
			t.Fatal("identity before the write equals the written one; the write check would be vacuous")
		}
		if got := identityColumns(after); !reflect.DeepEqual(got, wantID) {
			t.Errorf("identity %#v -> %#v, want %#v", identityColumns(before), got, wantID)
		}
	}
	bv, bok := before.RowVersion.(int64)
	av, aok := after.RowVersion.(int64)
	if !bok || !aok || av != bv+1 {
		t.Errorf("row_version %#v -> %#v, want exactly +1", before.RowVersion, after.RowVersion)
	}
	assertTurnStarts(t, c.name, before.TurnStarts, after.TurnStarts)
	if c.noLaunchStart {
		if before.LaunchStartedAt != nil || after.LaunchStartedAt != nil {
			t.Errorf("launch_started_at %#v -> %#v, want NULL kept", before.LaunchStartedAt, after.LaunchStartedAt)
		}
		return
	}
	if before.LaunchStartedAt == nil {
		t.Fatal("seed left launch_started_at NULL; the launch-start check would be vacuous")
	}
	switch {
	case c.launchStart != 0:
		if before.LaunchStartedAt == c.launchStart {
			t.Fatal("launch_started_at before the write equals the written one; the check would be vacuous")
		}
		if after.LaunchStartedAt != c.launchStart {
			t.Errorf("launch_started_at %#v -> %#v, want %d", before.LaunchStartedAt, after.LaunchStartedAt, c.launchStart)
		}
	case c.clears && after.LaunchStartedAt != nil:
		t.Errorf("launch_started_at = %#v, want NULL after a non-pending state write", after.LaunchStartedAt)
	case !c.clears && !reflect.DeepEqual(after.LaunchStartedAt, before.LaunchStartedAt):
		t.Errorf("launch_started_at %#v -> %#v, want unchanged", before.LaunchStartedAt, after.LaunchStartedAt)
	}
}

// assertTurnStarts checks the Turn Start counter (b.7si SR-1.4) the write the
// case name names stores, in the same statement: 0 for a write that begins a
// Launch (MoveToPending, ResetForReuse); the earlier Launch's rvTurnStarts for
// a failed launch's restore, over the 0 its setup's move or reset left; the
// seeded rvTurnStarts kept by any other write.
func assertTurnStarts(t *testing.T, name string, before, after any) {
	t.Helper()
	from, want := rvTurnStarts, rvTurnStarts
	switch writer, _, _ := strings.Cut(name, "/"); writer {
	case "MoveToPending", "ResetForReuse":
		want = 0
	case "RestoreAfterFailedResume", "RestoreAfterFailedReuse":
		from = 0
	}
	if before != from {
		t.Fatalf("turn_starts before the write = %#v, want %d; the counter check would be vacuous", before, from)
	}
	if after != want {
		t.Errorf("turn_starts %#v -> %#v, want %d", before, after, want)
	}
}

// assertStoreIDKept fails unless the raw store_id still equals the id the store
// read when it opened (SR-5.1: no write changes it).
func assertStoreIDKept(t *testing.T, f *v5Store) {
	t.Helper()
	raw, err := apitest.ReadStoreID(f.path)
	if err != nil {
		t.Fatalf("ReadStoreID: %v", err)
	}
	if want := f.s.StoreID(); raw != want {
		t.Errorf("store_id %q -> %q, want unchanged", want, raw)
	}
}

// rvAgentGate is the gate of a hook from id's own agent: the row's recorded
// pane process (storefix.AgentHookParent, SR-22.9).
func rvAgentGate(t *testing.T, f *v5Store, id string) store.HookGate {
	t.Helper()
	pid, start, err := storefix.AgentHookParent(f.s, id)
	if err != nil {
		t.Fatalf("AgentHookParent: %v", err)
	}
	return store.HookGate{Event: "row_version_test", ParentPID: pid, ParentStart: start}
}

// hookEntries are the two exported hook-transition entry points.
var hookEntries = []struct {
	name  string
	apply func(s *store.Store, id string, gate store.HookGate, to string, soft bool) (store.UpsertOutcome, store.HookApplied, error)
}{
	{"ApplyHookTransition", func(s *store.Store, id string, gate store.HookGate, to string, soft bool) (store.UpsertOutcome, store.HookApplied, error) {
		applied, err := s.ApplyHookTransition(id, gate, to, soft, "row_version_test", "", false)
		return "", applied, err
	}},
	{"ApplyHookTransitionResult", func(s *store.Store, id string, gate store.HookGate, to string, soft bool) (store.UpsertOutcome, store.HookApplied, error) {
		return s.ApplyHookTransitionResult(id, gate, to, soft, "row_version_test", "", false)
	}},
}

// hookCases returns one case per hook entry point for a from -> to transition
// by the row's own agent, which the gate applies (a held working transition
// included). want is the Result entry point's outcome; the plain entry point
// reports none.
func hookCases(name, from, to string, soft, clears bool, want store.UpsertOutcome) []rowVersionCase {
	wantState := to
	if soft || want == store.UpsertNoChange {
		wantState = from
	}
	var cases []rowVersionCase
	for _, e := range hookEntries {
		cases = append(cases, rowVersionCase{
			name: e.name + "/" + name, state: from, clears: clears, wantState: wantState,
			write: func(t *testing.T, f *v5Store, id string) {
				out, applied, err := e.apply(f.s, id, rvAgentGate(t, f, id), to, soft)
				if err != nil || !applied.Applied || (out != "" && out != want) {
					t.Fatalf("%s(%s, soft=%v) = %q, %+v, %v; want %q, applied", e.name, to, soft, out, applied, err, want)
				}
			},
		})
	}
	return cases
}

// sessionStart returns the agent's SessionStart with the given session id and
// transcript path arguments; it must apply.
func sessionStart(session, path string, present bool) func(*testing.T, *v5Store, string) {
	return func(t *testing.T, f *v5Store, id string) {
		if got := storefix.ApplyAgentHook(t, f.s, id, "SessionStart", session, storefix.HookTranscript(path, present)); !got.Applied {
			t.Fatalf("SessionStart(%s) = %+v; want applied", session, got)
		}
	}
}

// foreignHook returns event from another process than id's agent; SR-22.9
// ignores it (pid_mismatch).
func foreignHook(event string) func(*testing.T, *v5Store, string) {
	return func(t *testing.T, f *v5Store, id string) {
		want := store.HookApplied{Reason: store.HookReasonPIDMismatch}
		if got := storefix.ApplyForeignHook(t, f.s, id, event, "sess-foreign"); got != want {
			t.Fatalf("foreign %s = %+v; want %+v", event, got, want)
		}
	}
}

// recordLaunch returns a RecordLaunchIdentity write of createdIdentity with the
// seeded token at the row's version minus stale, expecting want.
func recordLaunch(stale int64, want store.CondResult) func(*testing.T, *v5Store, string) {
	return func(t *testing.T, f *v5Store, id string) {
		v := f.rawColumns(id).RowVersion.(int64) - stale
		if got, err := f.s.RecordLaunchIdentity(id, v, goodToken, createdIdentity()); err != nil || got != want {
			t.Fatalf("RecordLaunchIdentity(version %d) = %v, %v; want %v, nil", v, got, err, want)
		}
	}
}

// rvSoftRefresh is a soft hook refresh by id's own agent: it applies and
// advances the version without changing the state.
func rvSoftRefresh(t *testing.T, f *v5Store, id string) {
	t.Helper()
	if applied, err := f.s.ApplyHookTransition(id, rvAgentGate(t, f, id), "", true, "row_version_test", "", false); err != nil || !applied.Applied {
		t.Fatalf("ApplyHookTransition soft refresh = %+v, %v; want applied", applied, err)
	}
}

// waitingIfWorking is the idle-prompt write by id's own agent (b.svb); it must apply.
func waitingIfWorking(t *testing.T, f *v5Store, id string) {
	t.Helper()
	out, applied, err := f.s.ApplyHookWaitingIfWorking(id, rvAgentGate(t, f, id), "row_version_test", "", false)
	if err != nil || !applied.Applied || out != store.UpsertUpdated {
		t.Fatalf("ApplyHookWaitingIfWorking = %q, %+v, %v; want %q, applied", out, applied, err, store.UpsertUpdated)
	}
}

// adoptWrite returns an AdoptIdentityIfUnchanged write of createdIdentity
// against id's row as examined now, after mutate edits the examined snapshot
// (nil keeps it), expecting want.
func adoptWrite(mutate func(*store.RowSnapshot), want store.CondResult) func(*testing.T, *v5Store, string) {
	return func(t *testing.T, f *v5Store, id string) {
		examined := rvExamine(t, f, id).Snapshot
		if mutate != nil {
			mutate(&examined)
		}
		if got, err := f.s.AdoptIdentityIfUnchanged(id, examined, createdIdentity()); err != nil || got != want {
			t.Fatalf("AdoptIdentityIfUnchanged = %v, %v; want %v, nil", got, err, want)
		}
	}
}

// historyLen counts id's session_history entries across every life.
func historyLen(t *testing.T, f *v5Store, id string) int {
	t.Helper()
	h, err := apitest.ReadSessionHistoryAllLives(f.path, id)
	if err != nil {
		t.Fatalf("ReadSessionHistoryAllLives: %v", err)
	}
	return len(h)
}

// seedParent seeds a second row and makes it id's parent.
func seedParent(t *testing.T, f *v5Store, id string) {
	t.Helper()
	if err := f.s.SetParentID(id, f.seed("waiting", "")); err != nil {
		t.Fatalf("SetParentID: %v", err)
	}
}

// seedRequest seeds an open permission request for id and returns its token.
func seedRequest(t *testing.T, f *v5Store, id string) string {
	t.Helper()
	req, err := apitest.SeedPermissionRequest(f.path, id, "Bash")
	if err != nil {
		t.Fatalf("SeedPermissionRequest: %v", err)
	}
	return req.RequestToken
}

// wantBool fails unless a (bool, error) write returned want with no error.
func wantBool(t *testing.T, name string, got bool, err error, want bool) {
	t.Helper()
	if err != nil || got != want {
		t.Fatalf("%s = %v, %v; want %v, nil", name, got, err, want)
	}
}

// liveness is a note stamp for rows that already carry one.
var liveness = []apitest.SpawnOption{
	apitest.WithLivenessUnverifiedSince("2026-01-01 00:00:00"), apitest.WithLivenessNote("probe_eacces"),
}

// rvMove* are resume's move arguments: a launch start, token and socket unlike the seed's.
const (
	rvMoveStart  int64 = 1767225900456
	rvMoveToken        = "fedcba9876543210"
	rvMoveSocket       = "/tmp/rv/resume-sock"
)

// rvEndedAt is EndHeldLaunch's end time, off UTC and mid-second; the store
// keeps it as rvEndedAtText, the CURRENT_TIMESTAMP layout (UTC, whole seconds).
var rvEndedAt = time.Date(2026, 1, 1, 4, 4, 5, 600_000_000, time.FixedZone("rv", 3600))

const rvEndedAtText = "2026-01-01 03:04:05"

// rvMoveIdentity is what the move stores: its token and socket, no server or pane.
func rvMoveIdentity() store.LaunchIdentity {
	return store.LaunchIdentity{Token: rvMoveToken, Socket: rvMoveSocket}
}

// rvExamine reads id's row as resume does before the move.
func rvExamine(t *testing.T, f *v5Store, id string) store.Spawn {
	t.Helper()
	sp, err := f.s.GetSpawn(id)
	if err != nil {
		t.Fatalf("GetSpawn: %v", err)
	}
	return sp
}

// rvMove runs the move of id from examined with no parent, expecting want and,
// when applied, the examined version plus one; it returns the moved version.
func rvMove(t *testing.T, f *v5Store, id string, examined store.Spawn, want store.CondResult) int64 {
	t.Helper()
	var wantV int64
	if want == store.CondApplied {
		wantV = examined.Snapshot.RowVersion + 1
	}
	got, v, err := f.s.MoveToPendingWithExit(id, examined.Snapshot, rvMoveStart, rvMoveToken, rvMoveSocket, "", store.LaunchOwner{}, store.BusySendDefaultsChoice{}, storefix.ExitEvidence(t, f.s, id))
	if err != nil || got != want || v != wantV {
		t.Fatalf("MoveToPending = %v, %d, %v; want %v, %d, nil", got, v, err, want, wantV)
	}
	return v
}

// rvHealPath is a versioned write that is not a hook: it advances id's version
// between resume's read and its write (the row must be seeded with sess-rv).
func rvHealPath(t *testing.T, f *v5Store, id string) {
	t.Helper()
	got, err := f.s.HealJsonlPath(id, "sess-rv", "/tmp/rv/healed.jsonl")
	wantBool(t, "HealJsonlPath", got, err, true)
}

// rvResume carries one resume's prior row and moved version from a case's
// setup to its write.
type rvResume struct {
	prior store.ResumePrior
	moved int64
}

// move examines id, keeps its prior values and moves it to pending.
func (r *rvResume) move(t *testing.T, f *v5Store, id string) {
	t.Helper()
	sp := rvExamine(t, f, id)
	r.prior = resumePrior(sp)
	r.moved = rvMove(t, f, id, sp, store.CondApplied)
}

func resumePrior(sp store.Spawn) store.ResumePrior {
	return store.ResumePrior{State: sp.State, EndedAtText: sp.EndedAtText, PID: sp.PID,
		ProcStarttime: sp.ProcStarttime, LivenessUnverifiedSince: sp.LivenessUnverifiedSince,
		LivenessNote: sp.LivenessNote, EndReportedAtMillis: sp.EndReportedAtMillis, Identity: sp.Identity,
		SubagentTracking: sp.SubagentTracking,
		StateEvidence:    sp.PriorStateEvidence(), ProcessEvidence: sp.PriorProcessEvidence(), TurnStarts: sp.TurnStarts}
}

// restore returns the restore of r's prior row at r's moved version, expecting want.
func (r *rvResume) restore(want store.CondResult) func(*testing.T, *v5Store, string) {
	return func(t *testing.T, f *v5Store, id string) {
		if got, err := f.s.RestoreAfterFailedResume(id, r.moved, r.prior); err != nil || got != want {
			t.Fatalf("RestoreAfterFailedResume(version %d) = %v, %v; want %v, nil", r.moved, got, err, want)
		}
	}
}

// rvResumeWrites are the applied move and restore for each finished state: the
// move sets the launch start, token and socket and clears the identity; the
// restore clears the launch start and writes the pre-move token, socket and
// identity back (SR-5.2).
func rvResumeWrites() []rowVersionCase {
	var cases []rowVersionCase
	for _, st := range []string{"ended", "missing"} {
		moved, full, r := rvMoveIdentity(), fullIdentity(), &rvResume{}
		cases = append(cases,
			rowVersionCase{name: "MoveToPending/applied, " + st + " row", state: st, wantState: "pending",
				identity: &moved, writesToken: true, launchStart: rvMoveStart,
				write: func(t *testing.T, f *v5Store, id string) { rvMove(t, f, id, rvExamine(t, f, id), store.CondApplied) }},
			rowVersionCase{name: "RestoreAfterFailedResume/applied, " + st + " row", state: st, wantState: st,
				clears: true, identity: &full, writesToken: true, setup: r.move, write: r.restore(store.CondApplied)},
		)
	}
	return cases
}

// rvResumeNoOps are a move and a restore that do not apply: each writes nothing.
func rvResumeNoOps() []rowVersionCase {
	staleMove := func() rowVersionCase {
		var examined store.Spawn
		return rowVersionCase{name: "MoveToPending/stale snapshot, another write first", state: "ended", session: "sess-rv",
			setup: func(t *testing.T, f *v5Store, id string) { examined = rvExamine(t, f, id); rvHealPath(t, f, id) },
			write: func(t *testing.T, f *v5Store, id string) { rvMove(t, f, id, examined, store.CondChanged) }}
	}
	moveNow := func(want store.CondResult) func(*testing.T, *v5Store, string) {
		return func(t *testing.T, f *v5Store, id string) { rvMove(t, f, id, rvExamine(t, f, id), want) }
	}
	afterWrite, neverMoved, badPrior := &rvResume{}, &rvResume{}, &rvResume{}
	return []rowVersionCase{
		staleMove(),
		{name: "MoveToPending/live row", state: "waiting", write: moveNow(store.CondChanged)},
		{name: "MoveToPending/pending row", state: "pending", write: moveNow(store.CondChanged)},
		{name: "MoveToPending/parent id names no row", state: "ended",
			write: func(t *testing.T, f *v5Store, id string) {
				sp := rvExamine(t, f, id)
				got, v, err := f.s.MoveToPendingWithExit(id, sp.Snapshot, rvMoveStart, rvMoveToken, rvMoveSocket, "rv-no-such-parent", store.LaunchOwner{}, store.BusySendDefaultsChoice{}, storefix.ExitEvidence(t, f.s, id))
				if err == nil || got != 0 || v != 0 {
					t.Fatalf("MoveToPending(bad parent) = %v, %d, %v; want 0, 0, an error", got, v, err)
				}
			}},
		{name: "MoveToPending/absent row", state: "ended",
			write: func(t *testing.T, f *v5Store, id string) {
				got, v, err := f.s.MoveToPendingWithExit("rv-absent", rvExamine(t, f, id).Snapshot, rvMoveStart, rvMoveToken, rvMoveSocket, "", store.LaunchOwner{}, store.BusySendDefaultsChoice{}, storefix.ExitEvidence(t, f.s, "rv-absent"))
				if err != nil || got != store.CondAbsent || v != 0 {
					t.Fatalf("MoveToPending(absent) = %v, %d, %v; want CondAbsent, 0, nil", got, v, err)
				}
			}},
		{name: "RestoreAfterFailedResume/another write after the move", state: "ended", session: "sess-rv",
			setup: func(t *testing.T, f *v5Store, id string) { afterWrite.move(t, f, id); rvHealPath(t, f, id) },
			write: afterWrite.restore(store.CondChanged)},
		{name: "RestoreAfterFailedResume/finished row never moved", state: "ended",
			setup: func(t *testing.T, f *v5Store, id string) {
				sp := rvExamine(t, f, id)
				neverMoved.prior, neverMoved.moved = store.ResumePrior{State: sp.State, Identity: sp.Identity}, sp.RowVersion
			},
			write: neverMoved.restore(store.CondChanged)},
		{name: "RestoreAfterFailedResume/prior state not finished", state: "ended", setup: badPrior.move,
			write: func(t *testing.T, f *v5Store, id string) {
				prior := badPrior.prior
				prior.State = "waiting"
				if got, err := f.s.RestoreAfterFailedResume(id, badPrior.moved, prior); err == nil || got != 0 {
					t.Fatalf("RestoreAfterFailedResume(prior waiting) = %v, %v; want 0, an error", got, err)
				}
			}},
		{name: "RestoreAfterFailedResume/absent row", state: "pending",
			write: func(t *testing.T, f *v5Store, id string) {
				got, err := f.s.RestoreAfterFailedResume("rv-absent", 1, store.ResumePrior{State: "ended"})
				if err != nil || got != store.CondAbsent {
					t.Fatalf("RestoreAfterFailedResume(absent) = %v, %v; want CondAbsent, nil", got, err)
				}
			}},
	}
}

// rowVersionWrites is every exported write that updates a spawns row, one case
// per branch. Later Epics append a case for each new spawns write.
func rowVersionWrites() []rowVersionCase {
	var cases []rowVersionCase
	for _, h := range []struct {
		name, from, to string
		soft, clears   bool
	}{
		{"pending to waiting", "pending", "waiting", false, true},
		{"waiting to working, no open request", "waiting", "working", false, true},
		{"working to ask_user", "working", "ask_user", false, true},
		{"working to check_permission", "working", "check_permission", false, true},
		{"ended transition of pending row", "pending", "ended", false, true},
		{"resurrection ended to waiting", "ended", "waiting", false, true},
		{"same state waiting", "waiting", "waiting", false, true},
		{"waiting to pending keeps launch start", "waiting", "pending", false, false},
		{"soft refresh of pending row", "pending", "", true, false},
	} {
		cases = append(cases, hookCases(h.name, h.from, h.to, h.soft, h.clears, store.UpsertUpdated)...)
	}
	created := createdIdentity()
	cases = append(cases, rvResumeWrites()...)
	cases = append(cases, rvFindMissingWrites()...)
	cases = append(cases, rvReuseWrites()...)
	cases = append(cases, rvRelayWrites()...)
	return append(cases,
		rowVersionCase{name: "RecordLaunchIdentity/applied", state: "pending", wantState: "pending",
			identity: &created, write: recordLaunch(0, store.CondApplied)},
		// SR-3.6: the adoption writes the six identity columns only.
		rowVersionCase{name: "AdoptIdentityIfUnchanged/applied, live row", state: "waiting", wantState: "waiting",
			identity: &created, write: adoptWrite(nil, store.CondApplied)},
		rowVersionCase{name: "AdoptIdentityIfUnchanged/applied, pending row", state: "pending", wantState: "pending",
			identity: &created, write: adoptWrite(nil, store.CondApplied)},
		// SR-22.9: SessionStart is one write, from the row's own agent: it sets
		// waiting and clears the launch start in the same statement.
		rowVersionCase{name: "RecordSessionStartIdentity/path present", state: "pending", clears: true, wantState: "waiting",
			write: sessionStart("sess-a", "/tmp/rv/a.jsonl", true)},
		rowVersionCase{name: "RecordSessionStartIdentity/path not on disk", state: "pending", clears: true, wantState: "waiting",
			write: sessionStart("sess-a", "/tmp/rv/a.jsonl", false)},
		rowVersionCase{name: "RecordSessionStartIdentity/no path", state: "pending", clears: true, wantState: "waiting",
			write: sessionStart("sess-a", "", false)},
		rowVersionCase{name: "RecordSessionStartIdentity/rotation archives once, one bump", state: "waiting",
			clears: true, wantState: "waiting",
			session: "sess-old", opts: []apitest.SpawnOption{apitest.WithJsonlPath("/tmp/rv/old.jsonl")},
			write: func(t *testing.T, f *v5Store, id string) {
				n := historyLen(t, f, id)
				sessionStart("sess-new", "", false)(t, f, id)
				if got := historyLen(t, f, id); got != n+1 {
					t.Fatalf("history entries %d -> %d, want one archived entry", n, got)
				}
			}},
		// b.svb: the idle-prompt write returns a working row to waiting and
		// clears the launch start; any other row gets the soft refresh.
		rowVersionCase{name: "ApplyHookWaitingIfWorking/working to waiting", state: "working", clears: true, wantState: "waiting",
			write: waitingIfWorking},
		rowVersionCase{name: "ApplyHookWaitingIfWorking/soft refresh of waiting row", state: "waiting", wantState: "waiting",
			write: waitingIfWorking},
		rowVersionCase{name: "HealJsonlPath/path NULL", state: "waiting", session: "sess-heal",
			write: func(t *testing.T, f *v5Store, id string) {
				got, err := f.s.HealJsonlPath(id, "sess-heal", "/tmp/rv/healed.jsonl")
				wantBool(t, "HealJsonlPath", got, err, true)
			}},
		// SR-9.4, F.4: the held-name end write on the inserted row (pending,
		// version 0) sets ended and ended_at and clears the launch start only.
		rowVersionCase{name: "EndHeldLaunch/applied, pending row at version 0", state: "pending", clears: true, wantState: "ended",
			write: func(t *testing.T, f *v5Store, id string) {
				c := f.rawColumns(id)
				if c.RowVersion != int64(0) || c.EndedAt != nil {
					t.Fatalf("seeded row_version, ended_at = %#v, %#v; want 0, NULL", c.RowVersion, c.EndedAt)
				}
				if got, err := f.s.EndHeldLaunch(id, c.LaunchStartedAt.(int64), rvEndedAt); err != nil || got != store.CondApplied {
					t.Fatalf("EndHeldLaunch = %v, %v; want CondApplied, nil", got, err)
				}
				if got := f.rawColumns(id).EndedAt; got != rvEndedAtText {
					t.Errorf("ended_at = %#v, want %q", got, rvEndedAtText)
				}
			}},
		rowVersionCase{name: "SetParentID/set", state: "waiting", write: seedParent},
		rowVersionCase{name: "SetParentID/clear", state: "waiting", setup: seedParent,
			write: func(t *testing.T, f *v5Store, id string) {
				if err := f.s.SetParentID(id, ""); err != nil {
					t.Fatalf("SetParentID clear: %v", err)
				}
			}},
	)
}

// TestRowVersionEveryWriteAdvancesByOne runs each spawns write once and checks
// the SR-5.2 rules: +1, stable columns unchanged, launch start cleared or kept.
func TestRowVersionEveryWriteAdvancesByOne(t *testing.T) {
	for _, c := range rowVersionWrites() {
		t.Run(c.name, func(t *testing.T) {
			f := newV5Store(t)
			id := seedCase(t, f, c)
			before := f.rawColumns(id)
			c.write(t, f, id)
			after := f.rawColumns(id)
			assertVersionedWrite(t, before, after, c)
			if c.check != nil {
				c.check(t, before, after)
			}
			if c.wantState != "" && after.State != c.wantState {
				t.Errorf("state = %#v, want %q (wrong branch?)", after.State, c.wantState)
			}
			assertStoreIDKept(t, f)
		})
	}
}

// TestRowVersionInsertStartsAtZero checks a new row starts at version 0 with
// the launch start, token and socket given (zero as NULL), never a server or
// pane identity, life 0, the integer Turn Start counter 0 whatever the
// caller's Spawn holds (b.7si SR-1.4), and the caller's pre-trust choice: 1
// for the opt-out, 0 otherwise (SR-5.1). Of the versioned writes, only reuse's
// reset and restore change it.
func TestRowVersionInsertStartsAtZero(t *testing.T) {
	cases := []struct {
		name       string
		noPreTrust bool
		want       int64 // no_pre_trust as stored
		ms         int64
		lid        store.LaunchIdentity
	}{
		{"pre-trust allowed stores 0", false, 0, launchStart, store.LaunchIdentity{Token: goodToken, Socket: "/tmp/rv/sock"}},
		{"pre-trust opt-out stores 1", true, 1, launchStart, store.LaunchIdentity{Token: goodToken, Socket: "/tmp/rv/sock"}},
		{"full identity carried, only token and socket stored", false, 0, launchStart, fullIdentity()},
		{"zero launch values stored as NULL", false, 0, 0, store.LaunchIdentity{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newV5Store(t)
			sp := store.Spawn{InstanceID: "rv-insert", Agent: store.AgentClaude, CWD: "/tmp", TmuxSessionName: "ts-rv-insert",
				RelayMode: "off", LaunchStartedAtMillis: tc.ms, NoPreTrust: tc.noPreTrust, Identity: tc.lid, TurnStarts: rvTurnStarts}
			if err := f.s.InsertPending(sp); err != nil {
				t.Fatalf("InsertPending: %v", err)
			}
			c := f.rawColumns("rv-insert")
			assertInsertedLaunch(t, c, sp)
			if got, want := []any{c.LifeNumber, c.NoPreTrust, c.TurnStarts}, []any{int64(0), tc.want, int64(0)}; !reflect.DeepEqual(got, want) {
				t.Errorf("life_number, no_pre_trust, turn_starts = %#v, want %#v", got, want)
			}
			if got := rvExamine(t, f, "rv-insert"); got.NoPreTrust != tc.noPreTrust || got.TurnStarts != 0 {
				t.Errorf("GetSpawn NoPreTrust, TurnStarts = %v, %d, want %v, 0", got.NoPreTrust, got.TurnStarts, tc.noPreTrust)
			}
			assertStoreIDKept(t, f)
		})
	}
}

// TestRowVersionNoOpWritesChangeNothing checks the hold path, zero-row writes
// and other-table writes leave the whole spawns row, version and Turn Start
// counter included, as it was: a refused or rolled-back move or reset keeps the
// seeded counter, a stale restore the newer Launch's.
func TestRowVersionNoOpWritesChangeNothing(t *testing.T) {
	cases := []rowVersionCase{
		{name: "RecordLaunchIdentity/stale version, hook wrote first", state: "pending",
			setup: rvSoftRefresh,
			write: recordLaunch(1, store.CondChanged)},
		{name: "AdoptIdentityIfUnchanged/stale snapshot, hook wrote first", state: "waiting",
			setup: rvSoftRefresh,
			write: adoptWrite(func(s *store.RowSnapshot) { s.RowVersion-- }, store.CondChanged)},
		{name: "AdoptIdentityIfUnchanged/absent row", state: "waiting",
			write: func(t *testing.T, f *v5Store, id string) {
				examined := rvExamine(t, f, id).Snapshot
				if got, err := f.s.AdoptIdentityIfUnchanged("rv-absent", examined, createdIdentity()); err != nil || got != store.CondAbsent {
					t.Fatalf("AdoptIdentityIfUnchanged(absent) = %v, %v; want CondAbsent, nil", got, err)
				}
			}},
		// SR-22.9: a hook from another parent is ignored and writes nothing.
		{name: "ApplyHookTransition/another parent, ignored", state: "waiting", write: foreignHook("Stop")},
		{name: "RecordSessionStartIdentity/another parent, ignored", state: "pending", write: foreignHook("SessionStart")},
		// SR-9.4, F.4: the end write applies only to the row as inserted.
		{name: "EndHeldLaunch/another versioned write first", state: "pending",
			setup: rvNote.write("", nil, store.CondApplied, ""),
			write: func(t *testing.T, f *v5Store, id string) {
				c := f.rawColumns(id)
				if c.RowVersion == int64(0) {
					t.Fatal("setup left row_version 0; the stale check would be vacuous")
				}
				if got, err := f.s.EndHeldLaunch(id, c.LaunchStartedAt.(int64), rvEndedAt); err != nil || got != store.CondChanged {
					t.Fatalf("EndHeldLaunch = %v, %v; want CondChanged, nil", got, err)
				}
			}},
		{name: "EndHeldLaunch/ended row at version 0", state: "ended", opts: []apitest.SpawnOption{apitest.WithRowVersion(0)},
			write: func(t *testing.T, f *v5Store, id string) {
				if got, err := f.s.EndHeldLaunch(id, f.rawColumns(id).LaunchStartedAt.(int64), rvEndedAt); err != nil || got != store.CondChanged {
					t.Fatalf("EndHeldLaunch(ended row) = %v, %v; want CondChanged, nil", got, err)
				}
			}},
		{name: "EndHeldLaunch/launch start differs, row inserted afresh", state: "pending",
			write: func(t *testing.T, f *v5Store, id string) {
				c := f.rawColumns(id)
				if got, err := f.s.EndHeldLaunch(id, c.LaunchStartedAt.(int64)+1, rvEndedAt); err != nil || got != store.CondChanged {
					t.Fatalf("EndHeldLaunch(other launch start) = %v, %v; want CondChanged, nil", got, err)
				}
			}},
		{name: "EndHeldLaunch/absent row", state: "pending",
			write: func(t *testing.T, f *v5Store, id string) {
				if got, err := f.s.EndHeldLaunch("rv-absent", launchStart, rvEndedAt); err != nil || got != store.CondAbsent {
					t.Fatalf("EndHeldLaunch(absent) = %v, %v; want CondAbsent, nil", got, err)
				}
			}},
		{name: "HealJsonlPath/path already set", state: "waiting", session: "sess-heal",
			opts: []apitest.SpawnOption{apitest.WithJsonlPath("/tmp/rv/have.jsonl")},
			write: func(t *testing.T, f *v5Store, id string) {
				got, err := f.s.HealJsonlPath(id, "sess-heal", "/tmp/rv/healed.jsonl")
				wantBool(t, "HealJsonlPath", got, err, false)
			}},
		{name: "HealJsonlPath/session differs", state: "waiting", session: "sess-heal",
			write: func(t *testing.T, f *v5Store, id string) {
				got, err := f.s.HealJsonlPath(id, "sess-other", "/tmp/rv/healed.jsonl")
				wantBool(t, "HealJsonlPath", got, err, false)
			}},
		{name: "permission request seeded", state: "check_permission",
			write: func(t *testing.T, f *v5Store, id string) { seedRequest(t, f, id) }},
		{name: "permission request seeded and decided", state: "check_permission",
			write: func(t *testing.T, f *v5Store, id string) {
				got, err := f.s.DecidePermissionRequest(id, seedRequest(t, f, id), "allow", "", "row_version_test")
				wantBool(t, "DecidePermissionRequest", got, err, true)
			}},
	}
	for _, hold := range hookCases("working hold path, open request", "check_permission", "working", false, false, store.UpsertNoChange) {
		hold.setup = func(t *testing.T, f *v5Store, id string) { seedRequest(t, f, id) }
		cases = append(cases, hold)
	}
	cases = append(cases, rvResumeNoOps()...)
	cases = append(cases, rvFindMissingNoOps()...)
	cases = append(cases, rvExpireNoOps()...)
	cases = append(cases, rvReuseNoOps()...)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newV5Store(t)
			id := seedCase(t, f, c)
			before := f.rawColumns(id)
			settled, stamp := settleOf(t, f, id) // the settle columns (b.3ie) too
			c.write(t, f, id)
			if after := f.rawColumns(id); !reflect.DeepEqual(after, before) {
				t.Errorf("row changed:\nbefore %+v\nafter  %+v", before, after)
			}
			if s, ms := settleOf(t, f, id); s != settled || ms != stamp {
				t.Errorf("settle columns %q, %d -> %q, %d; want both unchanged", settled, stamp, s, ms)
			}
			assertStoreIDKept(t, f)
		})
	}
}

// Either snapshot can fail by one field with every other value still
// matching. The Target guard wins even when the Source would also refuse.
func TestResumeFromSnapshotGuards(t *testing.T) {
	for _, side := range []string{"Target", "Source"} {
		for _, field := range []string{"row_version", "started_at", "session_id", "pid", "proc_starttime", "tmux_session_name", "deleted"} {
			t.Run(side+"/"+field, func(t *testing.T) {
				f := newV5Store(t)
				opts := append(rowVersionSeed(), apitest.WithStartedAt("2026-03-04T05:06:07.250+02:00"),
					apitest.WithPID(2468), apitest.WithProcStarttime(apitest.LinuxProcStarttime))
				target := f.seed(store.StateEnded, "target", opts...)
				source := f.seed(store.StateMissing, "source", opts...)
				seedRequest(t, f, target)
				c := f.examineResume(target, source)
				snap, id, want := &c.source.Snapshot, source, store.CondResult(0)
				if side == "Target" {
					snap, id, want = &c.target.Snapshot, target, store.CondChanged
					c.source.Snapshot.RowVersion--
				}
				switch field {
				case "row_version":
					snap.RowVersion--
				case "started_at":
					snap.StartedAt = "2026-03-04 03:06:07.25" // same instant, different bytes
				case "session_id":
					snap.SessionID = "other"
				case "pid":
					snap.PID++
				case "proc_starttime":
					snap.ProcStarttime = apitest.DarwinProcStarttime
				case "tmux_session_name":
					snap.TmuxSessionName += "-other"
				case "deleted":
					if err := storefix.DeleteWithExit(t, f.s, id); err != nil {
						t.Fatal(err)
					}
					if side == "Target" {
						want = store.CondAbsent
					}
				}
				before := store.NotesSnapshotForTest(t, f.path)
				res, v, err := c.move(f.s)
				if res != want || v != 0 || (side == "Target" && err != nil) {
					t.Errorf("claim = %v, %d, %v; want %v, 0", res, v, err, want)
				}
				if side == "Source" {
					wantSourceChanged(t, err)
				}
				f.assertResumeUnchanged(before)
			})
		}
	}
}
