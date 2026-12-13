package api_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/procstarttimefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// This file owns the shared find-missing unit-test fakes and the one sweep
// helper (runFindMissing); process answers come from procfix, tmux answers
// from a tmuxfix.Recorder.

// isolateFindMissingTrail gives a serial test/subtest its own trail interval.
// b.kf3: disk checkpoints alone miss accepted records still queued by an earlier
// sweep. Drain both boundaries, including tests that assert only store notes.
// Call before holding the writer; parallel tests must use unique row IDs instead.
func isolateFindMissingTrail(t *testing.T) {
	t.Helper()
	drainTrail(t)
	t.Cleanup(func() { drainTrail(t) })
}

// fakeFindMissingStore is api.FindMissingStore over a fixed live-row read. It records every write in order with
// the snapshot it was given and answers each guarded write per row from answers (unset: CondApplied).
type fakeFindMissingStore struct {
	rows    []store.LiveSpawnIdentity
	listErr error
	// answers is keyed by op ("adopt", "mark", "ended", "note", "clear", "unreported") then instance id.
	answers map[string]map[string]fmAnswer
	calls   []storeCall
	// adopted holds, per row, the snapshot an applied adoption returned: the guard of the row's next write.
	adopted map[string]store.RowSnapshot
	// trailAt, when set, is read at every write and kept in storeCall.at.
	trailAt func() int

	provisional []store.ProvisionalTranscript
	healed      []healCall
}

var _ api.FindMissingStore = (*fakeFindMissingStore)(nil)

// fmAnswer is one guarded write's scripted outcome: err when set, else res.
type fmAnswer struct {
	res store.CondResult
	err error
}

// storeCall is one recorded write; op is "adopt", "mark", "ended" (the Codex move), "note" (note: the note it wrote), "clear" or "unreported"
// (the unreported note of a live pending row, b.kdf).
type storeCall struct {
	op       string
	id       string
	snap     store.RowSnapshot
	note     string
	identity store.LaunchIdentity // the identity an adoption was given
	at       int                  // trailAt() when the write was made (0 when unset)
}

// healCall records one HealJsonlPath(instanceID, sessionID, jsonlPath) call.
type healCall struct {
	id, sessionID, jsonlPath string
}

func (f *fakeFindMissingStore) ListLiveSpawnIdentities() ([]store.LiveSpawnIdentity, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return slices.Clone(f.rows), nil
}

// record appends c to the write log, stamped with trailAt when set.
func (f *fakeFindMissingStore) record(c storeCall) {
	if f.trailAt != nil {
		c.at = f.trailAt()
	}
	f.calls = append(f.calls, c)
}

// result is the scripted answer of op on id.
func (f *fakeFindMissingStore) result(op, id string) (store.CondResult, error) {
	a, ok := f.answers[op][id]
	switch {
	case !ok:
		return store.CondApplied, nil
	case a.err != nil:
		return 0, a.err
	}
	return a.res, nil
}

// AdoptIdentityIfSameLife records the adoption; when it applies it returns examined one row version on and
// keeps that snapshot as the row's guard.
func (f *fakeFindMissingStore) AdoptIdentityIfSameLife(id string, examined store.RowSnapshot, li store.LaunchIdentity) (store.CondResult, store.RowSnapshot, error) {
	f.record(storeCall{op: "adopt", id: id, snap: examined, identity: li})
	res, err := f.result("adopt", id)
	if err != nil || res != store.CondApplied {
		return res, store.RowSnapshot{}, err
	}
	now := examined
	now.RowVersion++
	if f.adopted == nil {
		f.adopted = map[string]store.RowSnapshot{}
	}
	f.adopted[id] = now
	return res, now, nil
}

func (f *fakeFindMissingStore) MarkMissingIfSameLife(id string, examined store.RowSnapshot) (string, store.CondResult, error) {
	f.record(storeCall{op: "mark", id: id, snap: examined})
	res, err := f.result("mark", id)
	if err != nil || res != store.CondApplied {
		return "", res, err
	}
	for _, r := range f.rows {
		if r.InstanceID == id && r.State != "" {
			return r.State, res, nil
		}
	}
	return store.StateWorking, res, nil
}

// MarkEndedIfSameLife records the move to ended (op "ended") and answers like MarkMissingIfSameLife.
func (f *fakeFindMissingStore) MarkEndedIfSameLife(id string, examined store.RowSnapshot) (string, store.CondResult, error) {
	f.record(storeCall{op: "ended", id: id, snap: examined})
	res, err := f.result("ended", id)
	if err != nil || res != store.CondApplied {
		return "", res, err
	}
	for _, r := range f.rows {
		if r.InstanceID == id && r.State != "" {
			return r.State, res, nil
		}
	}
	return store.StateWorking, res, nil
}

func (f *fakeFindMissingStore) SetLivenessNoteIfSameLife(id string, examined store.RowSnapshot, note string) (store.CondResult, error) {
	f.record(storeCall{op: "note", id: id, snap: examined, note: note})
	return f.result("note", id)
}

func (f *fakeFindMissingStore) ClearLivenessIfSameLife(id string, examined store.RowSnapshot) (store.CondResult, error) {
	f.record(storeCall{op: "clear", id: id, snap: examined})
	return f.result("clear", id)
}

func (f *fakeFindMissingStore) NoteUnreportedIfSameLife(id string, examined store.RowSnapshot) (store.CondResult, error) {
	f.record(storeCall{op: "unreported", id: id, snap: examined})
	return f.result("unreported", id)
}

func (f *fakeFindMissingStore) ListProvisionalTranscripts() ([]store.ProvisionalTranscript, error) {
	return f.provisional, nil
}

func (f *fakeFindMissingStore) HealJsonlPath(id, sessionID, jsonlPath string) (bool, error) {
	f.healed = append(f.healed, healCall{id, sessionID, jsonlPath})
	return true, nil
}

// StoreID is the store id the fake's rows are labelled with (tmuxfix.StoreID).
func (f *fakeFindMissingStore) StoreID() string { return tmuxfix.StoreID }

// readSnap is the snapshot the live-row read returned for id.
func (f *fakeFindMissingStore) readSnap(id string) store.RowSnapshot {
	for _, r := range f.rows {
		if r.InstanceID == id {
			return r.Snapshot
		}
	}
	return store.RowSnapshot{}
}

// guard is the snapshot id's mark, note or clear must carry: an applied adoption's, else the read one.
func (f *fakeFindMissingStore) guard(id string) store.RowSnapshot {
	if s, ok := f.adopted[id]; ok {
		return s
	}
	return f.readSnap(id)
}

// assertGuards fails unless each adoption carried its row's read snapshot and each other guarded write its guard.
func (f *fakeFindMissingStore) assertGuards(t *testing.T) {
	t.Helper()
	for _, c := range f.calls {
		want := f.guard(c.id)
		if c.op == "adopt" {
			want = f.readSnap(c.id)
		}
		if c.snap != want {
			t.Errorf("%s on %s guarded on %+v; want %+v", c.op, c.id, c.snap, want)
		}
	}
}

// ops returns the ops of every recorded write on id, in order.
func (f *fakeFindMissingStore) ops(id string) []string {
	var out []string
	for _, c := range f.calls {
		if c.id == id {
			out = append(out, c.op)
		}
	}
	return out
}

// ids returns the instance id of every recorded op write, in order.
func (f *fakeFindMissingStore) ids(op string) []string {
	var out []string
	for _, c := range f.calls {
		if c.op == op {
			out = append(out, c.id)
		}
	}
	return out
}

// recordingLogger captures Printf lines so per-row error tests can assert the continue-and-log behaviour.
type recordingLogger struct {
	mu      sync.Mutex
	lines   []string
	forward api.FindMissingLogger
}

func (r *recordingLogger) Printf(format string, v ...any) {
	line := fmt.Sprintf(format, v...)
	r.mu.Lock()
	r.lines = append(r.lines, line)
	r.mu.Unlock()
	if r.forward != nil {
		r.forward.Printf(format, v...)
	}
}

// snapshot copies the log without waiting for the sweep or its forwarded logger.
func (r *recordingLogger) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lines)
}

// fmGrace and fmBudget are the default pending grace period (SR-11.2) and sweep budget (SR-13.5) every sweep
// passes unless a test sets its own.
var (
	fmGrace  = time.Duration(config.DefaultPendingGraceSeconds) * time.Second
	fmBudget = time.Duration(config.DefaultSweepBudgetSeconds) * time.Second
)

// fmStoreWorkBudget gives incidental real-store work headroom under -race.
const fmStoreWorkBudget = 5 * time.Minute

// fmStore returns a borrowed sweep-test view; close only its owning Store.
// Install SQLite observers on the owner before making this or any other view.
func fmStore(s *store.Store) *store.Store {
	return s.WithImmediateWorkBudgetForTest(fmStoreWorkBudget)
}

// fmBudgetSpent is a non-positive sweep budget: no tmux call is made and every row reaching the lookup is
// Skipped (not_run), so it gets the "not called" note.
const fmBudgetSpent time.Duration = -1

// fmNow is the sweep clock's start.
var fmNow = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

// fmStart is a recorded start time; fmOtherStart is another (the pid was reused).
const (
	fmStart      = procstarttimefix.LinuxProcStarttime
	fmOtherStart = procstarttimefix.DarwinProcStarttime
)

// fmSweep overrides runFindMissing's defaults: fmGrace, fmBudget, a fresh Recorder (no server: every lookup is
// Gone), a fresh recordingLogger, a background context, and, when now is nil, clock (default: one at fmNow) as
// both the sweep's clock and the Recorder's virtual time.
type fmSweep struct {
	ctx       context.Context
	canonical bool // exercise Sweep through the same legacy-store fixture
	grace     time.Duration
	budget    time.Duration
	now       func() time.Time
	clock     *tmuxfix.Clock
	tmux      *tmuxfix.Recorder
	lg        api.FindMissingLogger
}

// runFindMissing runs one sweep of s judged by pc: the one place the unit tests call api.FindMissing.
// Must use: every pkg/api sweep test goes through it (or mustSweep / mustFindMissing) with a tmuxfix.Recorder
// and procfix.Checker, never a second store, tmux or process-checker fake and never real waiting; a budget or
// timeout is reached through the Recorder's virtual time on the shared tmuxfix.Clock (or fmBudgetSpent).
// Concrete real stores get fmStore's execution budget; wrappers must embed that view themselves.
// Cleanup snapshots diagnostics on failure without waiting for an unfinished sweep.
func runFindMissing(t *testing.T, s api.FindMissingStore, pc api.ProcChecker, o fmSweep) (res api.FindMissingResult, err error) {
	t.Helper()
	lg, ok := o.lg.(*recordingLogger)
	if !ok {
		lg = &recordingLogger{forward: o.lg}
		o.lg = lg
	}
	var diagnosticMu sync.Mutex
	var completed bool
	var diagnosticResult api.FindMissingResult
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		diagnosticMu.Lock()
		result, done := diagnosticResult, completed
		diagnosticMu.Unlock()
		if !done {
			t.Logf("sweep still running; sweep log = %q", lg.snapshot())
			return
		}
		dumpSweepOnFailure(t, result, lg)
	})
	if real, ok := s.(*store.Store); ok {
		s = fmStore(real)
	}
	if o.grace == 0 {
		o.grace = fmGrace
	}
	if o.budget == 0 {
		o.budget = fmBudget
	}
	if o.tmux == nil {
		o.tmux = tmuxfix.NewRecorder()
	}
	if o.now == nil {
		if o.clock == nil {
			o.clock = tmuxfix.NewClock(fmNow)
		}
		o.tmux.WithVirtualTime(o.clock, tmux.Timeouts{})
		o.now = o.clock.Now
	}
	if o.ctx == nil {
		o.ctx = context.Background()
	}
	if o.canonical {
		res, err = api.Sweep(o.ctx, s, o.tmux, pc, o.grace, o.budget, o.now, o.lg)
	} else {
		res, err = api.FindMissing(o.ctx, s, o.tmux, pc, o.grace, o.budget, o.now, o.lg)
	}
	diagnosticMu.Lock()
	diagnosticResult, completed = res, true
	diagnosticMu.Unlock()
	return res, err
}

// mustSweep is runFindMissing with o, failing the test on a sweep error or, on the fake store, a write not
// guarded on its row's guard.
func mustSweep(t *testing.T, s api.FindMissingStore, pc api.ProcChecker, o fmSweep) api.FindMissingResult {
	t.Helper()
	res, err := runFindMissing(t, s, pc, o)
	if err != nil {
		t.Fatalf("FindMissing: %v", err)
	}
	if f, ok := s.(*fakeFindMissingStore); ok {
		f.assertGuards(t)
	}
	return res
}

// sweepFrom is mustSweep with o (a fresh recordingLogger unless o sets one); it returns the result, the log and
// the trail checkpoint taken before the sweep.
func sweepFrom(t *testing.T, s api.FindMissingStore, pc api.ProcChecker, o fmSweep) (api.FindMissingResult, *recordingLogger, int) {
	t.Helper()
	lg, ok := o.lg.(*recordingLogger)
	if !ok {
		lg = &recordingLogger{forward: o.lg}
		o.lg = lg
	}
	before := trailLen(t)
	return mustSweep(t, s, pc, o), lg, before
}

// dumpSweepOnFailure retains write errors and per-row outcomes after the caller's assertions.
func dumpSweepOnFailure(t *testing.T, res api.FindMissingResult, lg *recordingLogger) {
	t.Helper()
	if t.Failed() {
		t.Logf("sweep log = %q; checks = %s", lg.snapshot(), jsonOf(t, res.Checks))
	}
}

// ticksSince drains accepted bounded records, then returns id's ad.find_missing.tick lines written after the
// first before trail lines. Callers holding the writer must release it before reading ticks.
func ticksSince(t *testing.T, before int, id string) []map[string]any {
	t.Helper()
	drainTrail(t)
	return ptRecords(t, before, "ad.find_missing.tick", id)
}

// mustFindMissing is mustSweep with every default.
func mustFindMissing(t *testing.T, s api.FindMissingStore, pc api.ProcChecker) api.FindMissingResult {
	t.Helper()
	return mustSweep(t, s, pc, fmSweep{})
}

// notePanePID is the pane process seedPaneRowAt records (with start time fmStart).
const notePanePID = 4321

// rowSeed seeds the working row "r" at dbPath (creating the store when create) with sessionID ("" for none).
type rowSeed func(t *testing.T, dbPath string, create bool, sessionID string)

// openSeeded seeds row "r" with seed in a fresh store and returns the store open, with its path.
func openSeeded(t *testing.T, seed rowSeed) (*store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	seed(t, dbPath, true, "")
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dbPath
}

// seedPaneRowAt seeds the working row "r" (a fresh token, pane notePanePID) at dbPath with sessionID, then opts.
func seedPaneRowAt(t *testing.T, dbPath string, create bool, sessionID string, opts ...apitest.SpawnOption) {
	t.Helper()
	tok, err := spawn.NewLaunchToken()
	if err != nil {
		t.Fatalf("NewLaunchToken: %v", err)
	}
	pane := apitest.WithLaunchIdentity(store.LaunchIdentity{
		Token: tok, Socket: apitest.TestSocket, PaneID: "%1", PanePID: notePanePID, PaneStarttime: fmStart,
	})
	if _, err := apitest.SeedSpawn(dbPath, "r", store.StateWorking, "/tmp", "off", sessionID, create, append([]apitest.SpawnOption{pane}, opts...)...); err != nil {
		t.Fatalf("SeedSpawn: %v", err)
	}
}

// seedPaneRow is openSeeded with seedPaneRowAt and opts.
func seedPaneRow(t *testing.T, opts ...apitest.SpawnOption) (*store.Store, string) {
	t.Helper()
	return openSeeded(t, func(t *testing.T, dbPath string, create bool, sessionID string) {
		seedPaneRowAt(t, dbPath, create, sessionID, opts...)
	})
}

// readRow reads row "r"'s columns, failing the test on any error.
func readRow(t *testing.T, dbPath string) apitest.SpawnColumns {
	t.Helper()
	c, err := apitest.ReadSpawnColumns(dbPath, "r")
	if err != nil {
		t.Fatalf("ReadSpawnColumns: %v", err)
	}
	return c
}

// paneChecker answers notePanePID with p.
func paneChecker(p procfix.Process) *procfix.Checker {
	pc := procfix.New()
	pc.Set(notePanePID, p)
	return pc
}

// fmServer is the tmux server fmOurs binds on apitest.TestSocket; withServer records it on a row.
var fmServer = tmuxfix.Server{PID: 7001, Start: fmNow.Add(-time.Hour).Unix(), ProcStart: fmOtherStart}

// fmOurs returns a Recorder whose server (fmServer) holds each row's own session under its recorded name and
// current label, so the row's lookup is Ours; a row recording no pane gets one new pane carrying its token.
func fmOurs(rows ...store.LiveSpawnIdentity) *tmuxfix.Recorder {
	rec := tmuxfix.NewRecorder().StartServer(apitest.TestSocket, fmServer)
	for _, r := range rows {
		s := tmuxfix.SeedSession{Name: r.TmuxSessionName, Label: tmuxfix.Valid(r.Identity.Token, r.InstanceID, tmuxfix.StoreID)}
		if r.Identity.PaneID == "" {
			s.Panes = []tmuxfix.SeedPane{{AdPane: r.Identity.Token}}
		}
		rec.SeedSessions(r.Identity.Socket, s)
	}
	return rec
}

// fmCantTell returns a Recorder whose lookup and pane listing fail unreadable (Can't tell) on every socket.
func fmCantTell() *tmuxfix.Recorder {
	return tmuxfix.NewRecorder().Script(tmuxfix.AnySocket, tmuxfix.Script{Failure: tmux.FailUnrecognized},
		tmux.CallLookup, tmux.CallListPanes)
}

// fmRowOpt sets fields of a liveRow.
type fmRowOpt func(*store.LiveSpawnIdentity)

// liveRow builds a working row with a launch token on apitest.TestSocket and no process or server identity or
// note; its Snapshot is filled from the row after opts.
func liveRow(id string, opts ...fmRowOpt) store.LiveSpawnIdentity {
	r := store.LiveSpawnIdentity{InstanceID: id, State: store.StateWorking, TmuxSessionName: "cd-" + id,
		Identity: store.LaunchIdentity{Token: tmuxfix.Token, Socket: apitest.TestSocket}}
	for _, o := range opts {
		o(&r)
	}
	r.Snapshot = store.RowSnapshot{
		RowVersion: 3, StartedAt: "2026-09-30 11:00:00",
		PID: r.PID, ProcStarttime: r.ProcStarttime, TmuxSessionName: r.TmuxSessionName,
	}
	return r
}

// withSessionStart records the SessionStart identity (pid, start; "" = pid-only).
func withSessionStart(pid int, start string) fmRowOpt {
	return func(r *store.LiveSpawnIdentity) { r.PID, r.ProcStarttime = pid, start }
}

// withPane records the pane identity (pid, start; "" = pid-only).
func withPane(pid int, start string) fmRowOpt {
	return func(r *store.LiveSpawnIdentity) {
		r.Identity.PaneID, r.Identity.PanePID, r.Identity.PaneStarttime = "%1", pid, start
	}
}

// withServer records fmServer as the row's tmux server identity.
func withServer() fmRowOpt {
	return func(r *store.LiveSpawnIdentity) {
		r.Identity.ServerPID, r.Identity.ServerStart, r.Identity.ServerStarttime = fmServer.PID, fmServer.Start, fmServer.ProcStart
	}
}

// withLaunch sets the row's state and launch start (ms since the epoch, 0 = none).
func withLaunch(state string, launchMs int64) fmRowOpt {
	return func(r *store.LiveSpawnIdentity) { r.State, r.LaunchStartedAtMillis = state, launchMs }
}

// withNote sets the liveness note the sweep reads on the row.
func withNote(note string) fmRowOpt {
	return func(r *store.LiveSpawnIdentity) { r.LivenessNote = note }
}

// withAgent sets the row's agent (store.AgentClaude, store.AgentCodex or store.AgentCursor).
func withAgent(agent string) fmRowOpt {
	return func(r *store.LiveSpawnIdentity) { r.Agent = agent }
}

// withEndReport records that the row's agent reported its SessionEnd at ms (Unix milliseconds).
func withEndReport(ms int64) fmRowOpt {
	return func(r *store.LiveSpawnIdentity) { r.EndReportedAtMillis = ms }
}

// assertLists fails unless res lists exactly ids and unverified (sorted) with matching counts.
func assertLists(t *testing.T, res api.FindMissingResult, ids, unverified []string) {
	t.Helper()
	if res.Count != len(ids) || !equalStrings(res.IDs, ids) {
		t.Errorf("count=%d ids=%v; want %d %v", res.Count, res.IDs, len(ids), ids)
	}
	if res.Unverified != len(unverified) || !equalStrings(res.UnverifiedIDs, unverified) {
		t.Errorf("unverified=%d unverified_ids=%v; want %d %v", res.Unverified, res.UnverifiedIDs, len(unverified), unverified)
	}
}

// assertMarkReason fails unless id's first tick after trail line before has reconciliation_reason reason.
func assertMarkReason(t *testing.T, before int, id, reason string) {
	t.Helper()
	ticks := ticksSince(t, before, id)
	if len(ticks) == 0 || ticks[0]["reconciliation_reason"] != reason {
		t.Errorf("ticks on %s = %v; want the first with reason %s", id, ticks, reason)
	}
}

// reportSocket is the default server scanned after the row checks (b.9ps).
// These fixtures use TestMain's TMUX-unset environment or their own TMUX_TMPDIR.
func reportSocket() string {
	return filepath.Join(userSocketDir(os.Getenv("TMUX_TMPDIR")), "default")
}

// assertReportLookupsOnly preserves the no-input/no-mutation guard while allowing
// exactly the independent report's distinct recorded/default socket lookups.
func assertReportLookupsOnly(t *testing.T, rec *tmuxfix.Recorder, rowSockets ...string) {
	t.Helper()
	want := []string{}
	for _, socket := range append(slices.Clone(rowSockets), reportSocket()) {
		if socket != "" && !slices.Contains(want, socket) {
			want = append(want, socket)
		}
	}
	assertUnownedLookups(t, rec, want...)
	if calls := rec.Calls(); len(calls) != 0 {
		t.Errorf("name-based tmux calls = %+v; want none", calls)
	}
}

// assertSweepLookups checks one pass's row lookups followed by the report's
// extra default-server lookup. The row's original lookup count stays explicit.
func assertSweepLookups(t *testing.T, calls []tmuxfix.SocketCall, rowLookups int) {
	t.Helper()
	if len(calls) != rowLookups+1 {
		t.Errorf("tmux calls = %+v; want %d row lookups and the default report lookup", calls, rowLookups)
		return
	}
	for i, c := range calls {
		wantSocket := apitest.TestSocket
		if i == rowLookups {
			wantSocket = reportSocket()
		}
		if c.Call != tmux.CallLookup || c.Socket != wantSocket {
			t.Errorf("unexpected tmux call: %+v; want lookup on %s", c, wantSocket)
		}
	}
	if calls[rowLookups].Socket != reportSocket() {
		t.Errorf("last lookup = %+v; want default report socket %s", calls[rowLookups], reportSocket())
	}
}

// assertLookups fails unless rec saw exactly n socket-taking calls, all lookups.
func assertLookups(t *testing.T, rec *tmuxfix.Recorder, n int) {
	t.Helper()
	if calls := rec.SocketCalls(); len(calls) != n || len(rec.SocketCallsOf(tmux.CallLookup)) != n {
		t.Errorf("tmux calls = %+v; want %d lookup(s) and nothing else", calls, n)
	}
}
