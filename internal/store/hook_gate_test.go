package store_test

// Store-level proof of the hook gate (SR-22.9, SR-5.2, Appendix F.4): a hook
// write applies only when the hook's parent process, with its start time, is
// the row's recorded pane process, and one not applied changes nothing. Rows
// are seeded through apitest (SR-20.2) and read raw; hook parents come from
// storefix.AgentHookParent and ForeignHookParentPID. SessionStart, the races
// with a new launch and the write-failure triggers are in
// hook_gate_session_start_test.go.

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// hgHookSession and hgHookPath are the session id and transcript path the
// tests' hooks report.
const (
	hgHookSession = "sess-hook"
	hgHookPath    = "/tmp/hg/hook.jsonl"
)

// hgRow describes a row the gate tests seed: its state, its session id, and
// the pane it records (the test pane with its start time unless told otherwise).
type hgRow struct {
	state       string
	session     string
	noPane      bool // no pane recorded (a lost create reply, SR-3.6)
	noPaneStart bool // pane recorded, start time unreadable at the create (NULL)
	opts        []apitest.SpawnOption
}

// hgSeed seeds r with liveness notes (so a clear is observable) and returns its id.
func hgSeed(t *testing.T, f *v5Store, r hgRow) string {
	t.Helper()
	pane := store.LaunchIdentity{Token: goodToken, Socket: apitest.TestSocket,
		PaneID: apitest.TestPaneID, PanePID: apitest.TestPanePID, PaneStarttime: apitest.LinuxProcStarttime}
	if r.noPane {
		pane.PaneID, pane.PanePID, pane.PaneStarttime = "", 0, ""
	}
	if r.noPaneStart {
		pane.PaneStarttime = ""
	}
	opts := append([]apitest.SpawnOption{apitest.WithLaunchIdentity(pane)}, liveness...)
	id, err := apitest.SeedSpawn(f.path, "", r.state, "/tmp", "", r.session, false, append(opts, r.opts...)...)
	if err != nil {
		t.Fatalf("SeedSpawn(%s): %v", r.state, err)
	}
	return id
}

// hgColumns reads id's row raw.
func hgColumns(t *testing.T, f *v5Store, id string) apitest.SpawnColumns {
	t.Helper()
	c, err := apitest.ReadSpawnColumns(f.path, id)
	if err != nil {
		t.Fatalf("ReadSpawnColumns(%s): %v", id, err)
	}
	return c
}

// hgParent is a hook's parent process: its pid and start time ("" when unreadable).
type hgParent struct {
	pid   int
	start string
}

// hgAgentParent is id's own agent: the row's recorded pane process.
func hgAgentParent(t *testing.T, f *v5Store, id string) hgParent {
	t.Helper()
	pid, start, err := storefix.AgentHookParent(f.s, id)
	if err != nil {
		t.Fatalf("AgentHookParent(%s): %v", id, err)
	}
	return hgParent{pid, start}
}

// hgGate is the gate of event from parent p carrying sessionID.
func hgGate(event string, p hgParent, sessionID string) store.HookGate {
	return store.HookGate{Event: event, ParentPID: p.pid, ParentStart: p.start, SessionID: sessionID}
}

// hgParents are the gate cases: which parent a hook has, relative to the
// row's own agent, and the reason when the gate refuses it ("" = applies).
var hgParents = []struct {
	name   string
	noPane bool // the row records no pane
	parent func(agent hgParent) hgParent
	reason string
}{
	{"own pane process", false, func(a hgParent) hgParent { return a }, ""},
	{"other pid", false, func(a hgParent) hgParent { return hgParent{storefix.ForeignHookParentPID(a.pid), a.start} }, store.HookReasonPIDMismatch},
	{"same pid other start", false, func(a hgParent) hgParent { return hgParent{a.pid, apitest.DarwinProcStarttime} }, store.HookReasonPIDMismatch},
	{"parent start unreadable", false, func(a hgParent) hgParent { return hgParent{a.pid, ""} }, store.HookReasonPIDMismatch},
	{"row with no pane", true, func(a hgParent) hgParent { return a }, store.HookReasonNoPaneRecorded},
}

// hgOpenRequests counts id's open permission requests.
func hgOpenRequests(t *testing.T, f *v5Store, id string) int {
	t.Helper()
	rows, err := f.s.OpenPermissionRequestsForSpawn(id)
	if err != nil {
		t.Fatalf("OpenPermissionRequestsForSpawn(%s): %v", id, err)
	}
	return len(rows)
}

// hgAssertIgnored checks a hook write that did not apply: want's reason, the
// row's every column as before, and no ad.spawn.state_transition since mark.
func hgAssertIgnored(t *testing.T, f *v5Store, id string, mark int, got, want store.HookApplied, before apitest.SpawnColumns) {
	t.Helper()
	if got != want {
		t.Errorf("result = %+v; want %+v", got, want)
	}
	if after := hgColumns(t, f, id); !reflect.DeepEqual(after, before) {
		t.Errorf("row changed by a hook not applied:\n before %+v\n after  %+v", before, after)
	}
	if n := len(store.TrailEventsSince(t, mark, "ad.spawn.state_transition", id)); n != 0 {
		t.Errorf("%d ad.spawn.state_transition lines; want none", n)
	}
}

// TestHookGateOrdinaryTable is the gate table (SR-22.9, SR-5.2): every
// ordinary hook branch, from every gate case, on a pending, a live and a
// missing-before-report row. The own pane process applies whatever the state;
// any other parent changes nothing and gets its reason. The ended branch runs
// over the close mix: only the own pane process's write closes it (SR-8.1).
func TestHookGateOrdinaryTable(t *testing.T) {
	branches := []struct {
		name, event, to string
		soft, held      bool // held: an open request holds the working transition (SR-5.1)
	}{
		{"soft refresh", "Notification", "", true, false},
		{"ended", "SessionEnd", store.StateEnded, false, false},
		{"working", "UserPromptSubmit", store.StateWorking, false, false},
		{"working with open request", "UserPromptSubmit", store.StateWorking, false, true},
		{"waiting", "Stop", store.StateWaiting, false, false},
		{"ask_user", "PreToolUse", store.StateAskUser, false, false},
		{"check_permission", "PermissionRequest", store.StateCheckPermission, false, false},
	}
	f := newV5Store(t)
	for _, b := range branches {
		for _, state := range []string{store.StatePending, store.StateWaiting, store.StateMissing} {
			for _, g := range hgParents {
				t.Run(b.name+"/"+state+"/"+g.name, func(t *testing.T) {
					id := hgSeed(t, f, hgRow{state: state, noPane: g.noPane})
					if b.held {
						if _, err := apitest.SeedPermissionRequest(f.path, id, "Bash"); err != nil {
							t.Fatalf("SeedPermissionRequest: %v", err)
						}
					}
					var mix closeMix
					if b.to == store.StateEnded {
						mix = f.seedCloseMix(id)
					}
					before, requests, mark := hgColumns(t, f, id), hgOpenRequests(t, f, id), store.TrailMark(t)
					gate := hgGate(b.event, g.parent(hgAgentParent(t, f, id)), hgHookSession)
					var out store.UpsertOutcome
					var got store.HookApplied
					var err error
					lo, hi := cmWindow(func() {
						out, got, err = f.s.ApplyHookTransitionResult(id, gate, b.to, b.soft, b.event, hgHookPath, true)
					})
					if err != nil {
						t.Fatalf("ApplyHookTransitionResult: %v", err)
					}
					if n := hgOpenRequests(t, f, id); n != requests {
						t.Errorf("open requests %d -> %d; want unchanged", requests, n)
					}
					if g.reason != "" || b.held {
						if out != store.UpsertNoChange {
							t.Errorf("outcome = %q; want %q", out, store.UpsertNoChange)
						}
					}
					if g.reason != "" {
						hgAssertIgnored(t, f, id, mark, got, store.HookApplied{Reason: g.reason}, before)
						if mix.id != "" {
							f.assertMixUnchanged(mix)
						}
						return
					}
					if !got.Applied {
						t.Fatalf("result = %+v; want applied", got)
					}
					if mix.id != "" {
						f.assertMixClosedInWindow(mix, lo, hi)
					}
					lines := store.TrailEventsSince(t, mark, "ad.spawn.state_transition", id)
					if b.held {
						// Held: nothing written, one no-op transition line (SR-A-2.2).
						if after := hgColumns(t, f, id); !reflect.DeepEqual(after, before) {
							t.Errorf("held transition changed the row:\n before %+v\n after  %+v", before, after)
						}
						if len(lines) != 1 || lines[0]["prior_state"] != state || lines[0]["new_state"] != state {
							t.Errorf("transition lines = %v; want one %s -> %s", lines, state, state)
						}
						return
					}
					if out != store.UpsertUpdated {
						t.Errorf("outcome = %q; want %q", out, store.UpsertUpdated)
					}
					hgAssertApplied(t, before, hgColumns(t, f, id), b.to, b.soft)
					want := b.to
					if b.soft {
						want = state
					}
					if len(lines) != 1 || lines[0]["prior_state"] != state || lines[0]["new_state"] != want {
						t.Errorf("transition lines = %v; want one %s -> %s", lines, state, want)
					}
				})
			}
		}
	}
}

// hgAssertApplied checks an applied ordinary hook write on a row with no
// session id: the transition's columns, one version advance, the liveness
// notes cleared and the hook's session id and path recorded.
func hgAssertApplied(t *testing.T, before, after apitest.SpawnColumns, to string, soft bool) {
	t.Helper()
	wantState, wantLaunch, wantEnded := any(to), any(nil), any(nil)
	if soft {
		wantState, wantLaunch, wantEnded = before.State, before.LaunchStartedAt, before.EndedAt
	}
	got := map[string]any{
		"state": after.State, "row_version": after.RowVersion, "launch_started_at": after.LaunchStartedAt,
		"liveness_unverified_since": after.LivenessUnverifiedSince, "liveness_note": after.LivenessNote,
		"session_id": after.SessionID, "jsonl_path": after.JSONLPath,
		"pane_starttime": after.PaneStarttime, "pid": after.PID,
	}
	want := map[string]any{
		"state": wantState, "row_version": before.RowVersion.(int64) + 1, "launch_started_at": wantLaunch,
		"liveness_unverified_since": nil, "liveness_note": nil,
		"session_id": hgHookSession, "jsonl_path": hgHookPath,
		"pane_starttime": before.PaneStarttime, "pid": before.PID,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("applied write columns:\n got  %v\n want %v", got, want)
	}
	if to == store.StateEnded {
		if after.EndedAt == nil {
			t.Error("ended_at is NULL after the ended transition")
		}
	} else if !reflect.DeepEqual(after.EndedAt, wantEnded) {
		t.Errorf("ended_at = %v; want %v", after.EndedAt, wantEnded)
	}
}

// TestHookGateWaitingIfWorking pins b.svb's idle-prompt write: from the own pane
// process a working row returns to waiting and any other row is soft refreshed
// (an open request held or not); on a working row any other parent changes
// nothing and gets its reason.
func TestHookGateWaitingIfWorking(t *testing.T) {
	rows := []struct {
		name, state string
		openRequest bool
	}{
		{"working", store.StateWorking, false},
		{"pending", store.StatePending, false},
		{"waiting", store.StateWaiting, false},
		{"ask_user", store.StateAskUser, false},
		{"check_permission", store.StateCheckPermission, false},
		{"check_permission with open request", store.StateCheckPermission, true},
		{"ended", store.StateEnded, false},
		{"missing", store.StateMissing, false},
	}
	f := newV5Store(t)
	for _, r := range rows {
		// Other states only need the own pane process: the refusals there are
		// TestHookGateOrdinaryTable's soft-refresh cases.
		parents := hgParents[:1]
		if r.state == store.StateWorking {
			parents = hgParents
		}
		for _, g := range parents {
			t.Run(r.name+"/"+g.name, func(t *testing.T) {
				id := hgSeed(t, f, hgRow{state: r.state, noPane: g.noPane})
				if r.openRequest {
					if _, err := apitest.SeedPermissionRequest(f.path, id, "Bash"); err != nil {
						t.Fatalf("SeedPermissionRequest: %v", err)
					}
				}
				before, requests, mark := hgColumns(t, f, id), hgOpenRequests(t, f, id), store.TrailMark(t)
				gate := hgGate("Notification", g.parent(hgAgentParent(t, f, id)), hgHookSession)
				out, got, err := f.s.ApplyHookWaitingIfWorking(id, gate, "Notification", hgHookPath, true)
				if err != nil {
					t.Fatalf("ApplyHookWaitingIfWorking: %v", err)
				}
				if n := hgOpenRequests(t, f, id); n != requests {
					t.Errorf("open requests %d -> %d; want unchanged", requests, n)
				}
				if g.reason != "" {
					if out != store.UpsertNoChange {
						t.Errorf("outcome = %q; want %q", out, store.UpsertNoChange)
					}
					hgAssertIgnored(t, f, id, mark, got, store.HookApplied{Reason: g.reason}, before)
					return
				}
				if out != store.UpsertUpdated || !got.Applied {
					t.Fatalf("result = %q, %+v; want %q, applied", out, got, store.UpsertUpdated)
				}
				moved := r.state == store.StateWorking
				to, want := "", r.state
				if moved {
					to, want = store.StateWaiting, store.StateWaiting
				}
				hgAssertApplied(t, before, hgColumns(t, f, id), to, !moved)
				lines := store.TrailEventsSince(t, mark, "ad.spawn.state_transition", id)
				if len(lines) != 1 || lines[0]["prior_state"] != r.state || lines[0]["new_state"] != want ||
					lines[0]["soft_refresh"] != !moved || lines[0]["triggering_event_name"] != "Notification" {
					t.Errorf("transition lines = %v; want one %s -> %s, soft_refresh %v, trigger Notification", lines, r.state, want, !moved)
				}
			})
		}
	}
}

// TestHookGateNullPaneStarttime pins SR-22.9's NULL pane_starttime: the pid
// alone decides and the first applied hook records its parent's start time;
// from then a parent with another start time is refused.
func TestHookGateNullPaneStarttime(t *testing.T) {
	f := newV5Store(t)
	for _, first := range []string{"Stop", "SessionStart"} {
		t.Run(first, func(t *testing.T) {
			id := hgSeed(t, f, hgRow{state: store.StateWaiting, session: "sess-row", noPaneStart: true})
			recorded := hgParent{apitest.TestPanePID, apitest.LinuxProcStarttime}
			var got store.HookApplied
			var err error
			if first == "SessionStart" {
				got, _, err = hgSessionStart(t, f, id, recorded, "sess-row")
			} else {
				got, err = f.s.ApplyHookTransition(id, hgGate(first, recorded, ""), store.StateWaiting, false, first, "", false)
			}
			if err != nil || !got.Applied {
				t.Fatalf("%s with pane_starttime NULL = %+v, %v; want applied", first, got, err)
			}
			if c := hgColumns(t, f, id); c.PaneStarttime != apitest.LinuxProcStarttime {
				t.Fatalf("pane_starttime = %v; want the parent's %q recorded", c.PaneStarttime, apitest.LinuxProcStarttime)
			}

			other := hgParent{apitest.TestPanePID, apitest.DarwinProcStarttime}
			before, mark := hgColumns(t, f, id), store.TrailMark(t)
			got, err = f.s.ApplyHookTransition(id, hgGate("Stop", other, ""), store.StateWaiting, false, "Stop", "", false)
			if err != nil {
				t.Fatalf("ApplyHookTransition: %v", err)
			}
			hgAssertIgnored(t, f, id, mark, got, store.HookApplied{Reason: store.HookReasonPIDMismatch}, before)
		})
	}
}

// TestHookGateSessionIDNotAGate pins SR-22.9: the session id is recorded, never
// compared. An applied ordinary hook records its session id and path only on a
// row with none (the path by the presence rule); a row with one keeps both.
func TestHookGateSessionIDNotAGate(t *testing.T) {
	const rowPath = "/tmp/hg/row.jsonl"
	cases := []struct {
		name                  string
		rowSession            string
		hookSession           string
		present               bool
		wantSession, wantPath any
	}{
		{"mismatching id applies, row keeps its id", "sess-row", "sess-other", true, "sess-row", rowPath},
		{"row with no id records the hook's", "", hgHookSession, true, hgHookSession, hgHookPath},
		{"row with no id, transcript not on disk", "", hgHookSession, false, hgHookSession, nil},
		{"hook with no id records nothing", "", "", true, nil, rowPath},
	}
	f := newV5Store(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := hgSeed(t, f, hgRow{state: store.StateWorking, session: c.rowSession,
				opts: []apitest.SpawnOption{apitest.WithJsonlPath(rowPath)}})
			gate := hgGate("Stop", hgAgentParent(t, f, id), c.hookSession)
			got, err := f.s.ApplyHookTransition(id, gate, store.StateWaiting, false, "Stop", hgHookPath, c.present)
			if err != nil || !got.Applied {
				t.Fatalf("Stop = %+v, %v; want applied", got, err)
			}
			after := hgColumns(t, f, id)
			if after.State != store.StateWaiting || after.SessionID != c.wantSession || after.JSONLPath != c.wantPath {
				t.Errorf("state, session, path = %v, %v, %v; want waiting, %v, %v",
					after.State, after.SessionID, after.JSONLPath, c.wantSession, c.wantPath)
			}
		})
	}
}

// TestHookGateReasonOrder pins decision A1's one read after the statement: no
// row gives no reason; a row with no pane gives no_pane_recorded even when the
// parent's start time is unreadable; a row with a pane and an unreadable parent
// start time gives pid_mismatch. Ordinary, SessionStart and idle-prompt
// (b.svb) writes alike.
func TestHookGateReasonOrder(t *testing.T) {
	f := newV5Store(t)
	unreadable := hgParent{apitest.TestPanePID, ""}
	cases := []struct {
		name string
		seed func(t *testing.T) string
		want store.HookApplied
	}{
		{"no row", func(*testing.T) string { return "hg-no-such-row" }, store.HookApplied{}},
		{"no pane, parent start unreadable", func(t *testing.T) string {
			return hgSeed(t, f, hgRow{state: store.StatePending, noPane: true})
		}, store.HookApplied{Reason: store.HookReasonNoPaneRecorded}},
		{"pane recorded, parent start unreadable", func(t *testing.T) string {
			return hgSeed(t, f, hgRow{state: store.StatePending})
		}, store.HookApplied{Reason: store.HookReasonPIDMismatch}},
	}
	for _, c := range cases {
		t.Run(c.name+"/ordinary", func(t *testing.T) {
			id := c.seed(t)
			got, err := f.s.ApplyHookTransition(id, hgGate("Stop", unreadable, ""), store.StateWaiting, false, "Stop", "", false)
			if err != nil || got != c.want {
				t.Errorf("ApplyHookTransition = %+v, %v; want %+v, nil", got, err, c.want)
			}
		})
		t.Run(c.name+"/SessionStart", func(t *testing.T) {
			id := c.seed(t)
			got, changed, err := hgSessionStart(t, f, id, unreadable, hgHookSession)
			if err != nil || changed || got != c.want {
				t.Errorf("RecordSessionStartIdentity = %+v, changed %v, %v; want %+v, false, nil", got, changed, err, c.want)
			}
		})
		t.Run(c.name+"/idle prompt", func(t *testing.T) {
			id := c.seed(t)
			out, got, err := f.s.ApplyHookWaitingIfWorking(id, hgGate("Notification", unreadable, ""), "Notification", "", false)
			if err != nil || out != store.UpsertNoChange || got != c.want {
				t.Errorf("ApplyHookWaitingIfWorking = %q, %+v, %v; want %q, %+v, nil", out, got, err, store.UpsertNoChange, c.want)
			}
		})
	}
}

// TestHookGatePermissionRequestInsert pins decision A8: the relay's
// permission-request INSERT carries the gate in its own statement, so a hook
// not from the row's pane process records no request and changes no row.
func TestHookGatePermissionRequestInsert(t *testing.T) {
	f := newV5Store(t)
	for _, g := range hgParents {
		t.Run(g.name, func(t *testing.T) {
			id := hgSeed(t, f, hgRow{state: store.StateCheckPermission, noPane: g.noPane})
			before, mark := hgColumns(t, f, id), store.TrailMark(t)
			gate := hgGate("PermissionRequest", g.parent(hgAgentParent(t, f, id)), "")
			out, got, err := f.s.UpsertOpenPermissionRequestResult(id, gate, "hg-req-1", "Bash", `{"command":"ls"}`, 0, store.WriterProcessHook)
			if err != nil {
				t.Fatalf("UpsertOpenPermissionRequestResult: %v", err)
			}
			wantOut, wantRequests := store.UpsertInserted, 1
			if g.reason != "" {
				wantOut, wantRequests = store.UpsertNoChange, 0
				if n := len(store.TrailEventsSince(t, mark, "ad.row_mutation.committed", id)); n != 0 {
					t.Errorf("%d ad.row_mutation.committed lines; want none", n)
				}
			}
			if want := (store.HookApplied{Applied: g.reason == "", Reason: g.reason}); out != wantOut || got != want {
				t.Errorf("result = %q, %+v; want %q, %+v", out, got, wantOut, want)
			}
			if n := hgOpenRequests(t, f, id); n != wantRequests {
				t.Errorf("open requests = %d; want %d", n, wantRequests)
			}
			if after := hgColumns(t, f, id); !reflect.DeepEqual(after, before) {
				t.Errorf("the request INSERT changed the spawns row:\n before %+v\n after  %+v", before, after)
			}
		})
	}
}

// hgRawRow reads every column of id's spawns row by name, as stored.
func hgRawRow(t *testing.T, f *v5Store, id string) map[string]any {
	t.Helper()
	rows, err := openBusySendRaw(t, f.path).Query(`SELECT * FROM spawns WHERE instance_id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatalf("no spawns row %s: %v", id, rows.Err())
	}
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]any, len(cols))
	for i, c := range cols {
		out[c] = vals[i]
	}
	return out
}

// TestHookGateClaudeTurnStart (b.7si t1.7si.nc SR-1.4; Task t2.xis.oo.u8): an
// owned main-agent Claude UserPromptSubmit (gate.ClaudeTurnStart) advances
// turn_starts by one in the statement of its applied working write, or of its
// held write under an open permission request, which changes nothing else but
// idle_since (cleared), the version and optional predecessor history, even
// when idle_since was already NULL.
// A Codex row, another session's row, a hook the handler did not mark (a
// subagent's) or one whose gate does not hold counts nothing, and a held write
// that counts nothing writes nothing. A transaction failing at COMMIT after
// its counting statement leaves the row as it was. A request recorded between
// the hold's read and the working write (b.36h) holds the row at
// check_permission, and the turn is counted once, by the held write.
func TestHookGateClaudeTurnStart(t *testing.T) {
	f := newV5Store(t)
	injected := errors.New("injected COMMIT failure")
	var fail, counted atomic.Bool
	store.ObserveDecisionBoundaryForTest(t, f.s, f.path, func(_ context.Context, q string) error {
		if fail.Load() && strings.Contains(q, "turn_starts = turn_starts +") {
			counted.Store(true)
		}
		if q == "COMMIT" && counted.CompareAndSwap(true, false) {
			fail.Store(false)
			return injected
		}
		return nil
	}, nil)
	const waiting, working, held = store.StateWaiting, store.StateWorking, store.StateCheckPermission
	applied := store.HookApplied{Applied: true}
	own := hgRow{state: waiting, session: hgHookSession}
	holding := hgRow{state: held, session: hgHookSession}
	for _, tc := range []struct {
		name    string
		row     hgRow
		request bool // an open permission request holds the row before the hook
		race    bool // the request is recorded after the hold's read, before the working write
		foreign bool // the hook's parent is not the row's pane process
		noFlag  bool // a UserPromptSubmit the handler does not mark
		fail    bool // the hook's transaction fails at COMMIT
		state   string
		turns   int64
		want    store.HookApplied
	}{
		{name: "working write", row: own, state: working, turns: 1, want: applied},
		{name: "row with no session yet", row: hgRow{state: waiting}, state: working, turns: 1, want: applied},
		{name: "another session's row", row: hgRow{state: waiting, session: "sess-row"}, state: working, want: applied},
		{name: "Codex row", row: hgRow{state: waiting, session: hgHookSession,
			opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentCodex)}}, state: working, want: applied},
		{name: "not marked", row: own, noFlag: true, state: working, want: applied},
		{name: "other process", row: own, foreign: true, want: store.HookApplied{Reason: store.HookReasonPIDMismatch}},
		{name: "working write fails", row: own, fail: true},
		{name: "held", row: holding, request: true, state: held, turns: 1, want: applied},
		{name: "held, idle_since set", row: hgRow{state: held, session: hgHookSession,
			opts: []apitest.SpawnOption{apitest.WithIdleSince("2026-10-01 00:00:00")}}, request: true, state: held, turns: 1, want: applied},
		{name: "held, another session's row", row: hgRow{state: held, session: "sess-row"}, request: true, want: applied},
		{name: "held write fails", row: holding, request: true, fail: true},
		{name: "request recorded after the hold's read", row: own, race: true, state: held, turns: 1, want: applied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := hgSeed(t, f, tc.row)
			if tc.request {
				if _, err := apitest.SeedPermissionRequest(f.path, id, "Bash"); err != nil {
					t.Fatal(err)
				}
			}
			parent := hgAgentParent(t, f, id)
			gate := hgGate("UserPromptSubmit", parent, hgHookSession)
			if tc.foreign {
				gate = hgGate("UserPromptSubmit", hgParent{storefix.ForeignHookParentPID(parent.pid), parent.start}, hgHookSession)
			}
			gate.ClaudeTurnStart = !tc.noFlag
			before, mark := hgRawRow(t, f, id), store.TrailMark(t)
			raced := false
			if tc.race {
				t.Cleanup(func() { store.SetHookBeforeUpdateForTest(f.s, nil) })
				store.SetHookBeforeUpdateForTest(f.s, func() {
					store.SetHookBeforeUpdateForTest(f.s, nil) // the PermissionRequest below must not re-enter
					raced = true
					if _, err := apitest.SeedPermissionRequest(f.path, id, "Bash"); err != nil {
						t.Fatal(err)
					}
					if got, err := f.s.ApplyHookTransition(id, hgGate("PermissionRequest", parent, hgHookSession), held, false,
						"PermissionRequest", hgHookPath, true); err != nil || !got.Applied {
						t.Fatalf("PermissionRequest = %+v, %v; want applied", got, err)
					}
					before, mark = hgRawRow(t, f, id), store.TrailMark(t)
				})
			}
			fail.Store(tc.fail)
			out, got, err := f.s.ApplyHookTransitionResult(id, gate, working, false, "UserPromptSubmit", hgHookPath, true)
			fail.Store(false)
			after, lines := hgRawRow(t, f, id), store.TrailEventsSince(t, mark, "ad.spawn.state_transition", id)
			if tc.race && !raced {
				t.Fatal("the seam never ran between the hold's read and the working write; the test proves nothing")
			}
			if tc.fail {
				if !errors.Is(err, injected) || out != store.UpsertError || !reflect.DeepEqual(after, before) || len(lines) != 0 {
					t.Fatalf("failed write = %q, %v, %d lines, row changed %t; want the injected error, the row as it was, no line",
						out, err, len(lines), !reflect.DeepEqual(after, before))
				}
				return
			}
			wantOut := store.UpsertNoChange
			if tc.state == working {
				wantOut = store.UpsertUpdated
			}
			if err != nil || out != wantOut || got != tc.want {
				t.Fatalf("UserPromptSubmit = %q, %+v, %v; want %q, %+v", out, got, err, wantOut, tc.want)
			}
			if n := boolCount(tc.want.Applied); len(lines) != n {
				t.Errorf("%d state transition lines; want %d", len(lines), n)
			}
			want := before
			switch tc.state {
			case working:
				if after["state"] != working || after["turn_starts"] != before["turn_starts"].(int64)+tc.turns ||
					after["row_version"] != before["row_version"].(int64)+1 {
					t.Errorf("state, turn_starts, row_version = %v, %v, %v; want working, %d, %d (one statement)", after["state"],
						after["turn_starts"], after["row_version"], before["turn_starts"].(int64)+tc.turns, before["row_version"].(int64)+1)
				}
				return
			case held:
				want = make(map[string]any, len(before))
				for k, v := range before {
					want[k] = v
				}
				want["turn_starts"], want["row_version"], want["idle_since"] = before["turn_starts"].(int64)+tc.turns, before["row_version"].(int64)+1, nil
				if tc.turns > 0 {
					// b.iyw: a held start now also records bounded predecessor
					// history. Its original state evidence must stay intact.
					var oldEvidence, newEvidence map[string]any
					if err := json.Unmarshal([]byte(before["state_evidence"].(string)), &oldEvidence); err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal([]byte(after["state_evidence"].(string)), &newEvidence); err != nil {
						t.Fatal(err)
					}
					wantHistory := map[string]any{"session": before["session_id"], "token": before["launch_token"],
						"life": float64(before["life_number"].(int64)), "starts": float64(before["turn_starts"].(int64) + tc.turns),
						"last": "", "previous": []any{}}
					if !reflect.DeepEqual(newEvidence["claude_end"], wantHistory) {
						t.Fatalf("held start history = %v; want %v", newEvidence["claude_end"], wantHistory)
					}
					delete(newEvidence, "claude_end")
					if !reflect.DeepEqual(newEvidence, oldEvidence) {
						t.Fatalf("held start changed original evidence: got %v; want %v", newEvidence, oldEvidence)
					}
					want["state_evidence"] = after["state_evidence"]
				}
			}
			if !reflect.DeepEqual(after, want) {
				t.Errorf("row after the hook:\n got  %v\n want %v", after, want)
			}
		})
	}
}

// b.jf1: an owned main-thread Codex prompt counts in an applied write, or a
// held write with a changed turn or evidence to clear. Held no-ops count nothing.
func TestHookGateCodexTurnStart(t *testing.T) {
	f := newV5Store(t)
	injected := errors.New("injected Codex COMMIT failure")
	var fail atomic.Bool
	store.ObserveDecisionBoundaryForTest(t, f.s, f.path, func(_ context.Context, q string) error {
		if q == "COMMIT" && fail.CompareAndSwap(true, false) {
			return injected
		}
		return nil
	}, nil)
	for _, tc := range []struct {
		name, event, agent, session                                  string
		working, held, race, noTurn, unmarked, claude, foreign, fail bool
		idle, repeat                                                 bool
		counts                                                       bool
	}{
		{name: "applied with turn", counts: true},
		{name: "applied without turn", noTurn: true, counts: true},
		{name: "already working", working: true, counts: true},
		{name: "first session binding", session: "unbound", counts: true},
		{name: "permission held", held: true, counts: true},
		{name: "held without turn", held: true, noTurn: true, idle: true, counts: true},
		{name: "held repeated turn no-op", held: true, repeat: true, counts: true},
		{name: "held absent turn no-op", held: true, noTurn: true},
		{name: "permission races working write", race: true, counts: true},
		{name: "foreign parent", foreign: true},
		{name: "foreign session", session: "other-session"},
		{name: "foreign provider", agent: store.AgentClaude},
		{name: "Claude marker on Codex", claude: true},
		{name: "held foreign parent", held: true, foreign: true},
		{name: "held foreign session", held: true, session: "other-session"},
		{name: "held foreign provider", held: true, agent: store.AgentClaude},
		{name: "held Claude marker on Codex", held: true, claude: true},
		{name: "non-main-thread prompt", unmarked: true},
		{name: "Stop", event: "Stop"},
		{name: "tool", event: "PreToolUse"},
		{name: "permission", event: "PermissionRequest"},
		{name: "other hook", event: "Notification"},
		{name: "applied commit fails", fail: true},
		{name: "held commit fails", held: true, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent, session, state := tc.agent, hgHookSession, store.StateWaiting
			if agent == "" {
				agent = store.AgentCodex
			}
			if tc.session == "unbound" {
				session = ""
			} else if tc.session != "" {
				session = tc.session
			}
			if tc.working {
				state = store.StateWorking
			}
			if tc.held {
				state = store.StateCheckPermission
			}
			opts := []apitest.SpawnOption{apitest.WithAgent(agent)}
			if tc.idle {
				opts = append(opts, apitest.WithIdleSince("2026-10-01 00:00:00"))
			}
			id := hgSeed(t, f, hgRow{state: state, session: session, opts: opts})
			if tc.held {
				if _, err := apitest.SeedPermissionRequest(f.path, id, "Bash"); err != nil {
					t.Fatal(err)
				}
			}
			parent := hgAgentParent(t, f, id)
			event := tc.event
			if event == "" {
				event = "UserPromptSubmit"
			}
			gate := hgGate(event, parent, hgHookSession)
			gate.CodexTurnStart = event == "UserPromptSubmit" && !tc.unmarked && !tc.claude
			gate.ClaudeTurnStart = tc.claude
			if tc.foreign {
				gate.ParentPID = storefix.ForeignHookParentPID(parent.pid)
			}
			raced := false
			if tc.race {
				t.Cleanup(func() { store.SetHookBeforeUpdateForTest(f.s, nil) })
				store.SetHookBeforeUpdateForTest(f.s, func() {
					store.SetHookBeforeUpdateForTest(f.s, nil)
					raced = true
					if _, err := apitest.SeedPermissionRequest(f.path, id, "Bash"); err != nil {
						t.Fatal(err)
					}
					if a, err := f.s.ApplyHookTransition(id, hgGate("PermissionRequest", parent, hgHookSession), store.StateCheckPermission, false, "PermissionRequest", "", false); err != nil || !a.Applied {
						t.Fatalf("racing PermissionRequest = %+v, %v", a, err)
					}
				})
			}
			for i, turn := range []string{"turn-one", "turn-two", "turn-three"} {
				if tc.repeat || ((tc.held || tc.race) && i == 1) {
					turn = "turn-one"
				}
				if tc.noTurn {
					turn = ""
				}
				gate.CodexTurn = turn
				target := store.StateWorking
				if event == "Stop" {
					target, gate.CodexTurnEnd = store.StateWaiting, true
				}
				if event == "PreToolUse" {
					gate.CodexToolTurn = true
				}
				if event == "PermissionRequest" {
					target = store.StateCheckPermission
				}
				before := hgRawRow(t, f, id)
				fail.Store(tc.fail)
				out, applied, err := f.s.ApplyHookTransitionResult(id, gate, target, false, event, "", false)
				fail.Store(false)
				if tc.fail {
					if !errors.Is(err, injected) || out != store.UpsertError || !reflect.DeepEqual(hgRawRow(t, f, id), before) {
						t.Fatalf("failed commit = %q, %v; want injected error and unchanged row", out, err)
					}
				} else if err != nil || applied.Applied == tc.foreign {
					t.Fatalf("%s = %+v, %v; foreign=%t", event, applied, err, tc.foreign)
				}
				row, err := f.s.GetSpawn(id)
				want := int64(0)
				if tc.counts {
					want = int64(i + 1)
					if tc.held || tc.race {
						if tc.noTurn || tc.repeat {
							want = 1 // only the first prompt changes the turn or clears idle_since
						} else if i > 0 {
							want = int64(i) // the second prompt repeats an already-cleared turn
						}
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				if row.TurnStarts != want {
					t.Errorf("prompt %d: GetSpawn.TurnStarts = %d; want %d", i+1, row.TurnStarts, want)
				}
				if tc.held || tc.race {
					if row.State != store.StateCheckPermission {
						t.Errorf("held state = %q", row.State)
					}
					noOp := (tc.noTurn && (!tc.idle || i > 0)) || i == 1 || (tc.repeat && i > 0)
					if noOp && (row.RowVersion != before["row_version"].(int64) || row.ObservationVersion != before["observation_version"].(int64)) {
						t.Errorf("no-op held prompt %d: row/observation versions = %d/%d; want %d/%d", i+1,
							row.RowVersion, row.ObservationVersion, before["row_version"], before["observation_version"])
					}
				}
				if !tc.counts {
					break
				}
				// The second prompt arrives while already working; the third
				// follows a completed turn. Neither may lose or double count it.
				if i == 1 && !tc.held && !tc.race {
					stop := hgGate("Stop", parent, hgHookSession)
					stop.CodexTurnEnd, stop.CodexTurn = true, turn
					if a, err := f.s.ApplyHookTransition(id, stop, store.StateWaiting, false, "Stop", "", false); err != nil || !a.Applied {
						t.Fatalf("Stop = %+v, %v", a, err)
					}
				}
			}
			if tc.race && !raced {
				t.Fatal("permission race seam did not run")
			}
		})
	}
}

// b.iyw CR1: counted held starts must establish predecessor order even when
// a legacy row has no state confirmation. The optional history is not one.
func TestHookGateClaudeEndHeldLegacyEvidence(t *testing.T) {
	for _, evidence := range []struct {
		name  string
		value any
	}{
		{"SQL_NULL", nil},
		{"JSON_null", "null"},
		{"array", "[]"},
		{"number", "42"},
		{"string", `"legacy"`},
		{"malformed", "not JSON"},
		{"object", `{"retained":"legacy"}`},
	} {
		for _, event := range []string{"Stop", "StopFailure", "Notification"} {
			t.Run(evidence.name+"/"+event, func(t *testing.T) {
				f := newV5Store(t)
				id := hgSeed(t, f, hgRow{state: store.StateCheckPermission, session: lateHistorySession,
					opts: []apitest.SpawnOption{apitest.WithRelayMode("on")}})
				// The schema's NOT NULL life uses zero for legacy rows.
				execRaw(t, f.path, `UPDATE spawns SET state_evidence=?, life_number=0 WHERE instance_id=?`, evidence.value, id)
				if _, err := apitest.SeedPermissionRequest(f.path, id, "Bash"); err != nil {
					t.Fatal(err)
				}
				requests, err := f.s.PermissionRequestsForSpawn(id)
				if err != nil || len(requests) != 1 || requests[0].ProvenGone() || requests[0].Decision != "" {
					t.Fatalf("permission hold setup = %+v, %v", requests, err)
				}
				entry := requests[0].CreatedAt.Add(2 * time.Second)
				configure := func(hc *hook.HandleConfig) {
					env := hc.Env
					hc.Env = func(key string) string {
						if key == hook.EnvRelayMode {
							return "on"
						}
						return env(key)
					}
					hc.Now, hc.Start = func() time.Time { return entry }, entry
					hc.RelayHookGone = func(store.PermissionRow) bool { return false }
				}
				for n := 1; n <= 2; n++ {
					lateHistoryHook(t, f, id, lateHistorySession, "UserPromptSubmit", lateHistoryPrompt(n), nil, configure)
					row, err := f.s.GetSpawn(id)
					if err != nil || row.State != store.StateCheckPermission || row.TurnStarts != int64(n) {
						t.Fatalf("start %d was not genuinely held/counted: %+v, %v", n, row, err)
					}
					if got := row.StateConfirmation(store.SettleRead{}); got.Status != store.ConfirmationUnknown {
						t.Errorf("held start synthesized a state confirmation: %+v", got)
					}
				}
				before := hgRawRow(t, f, id)
				beforeRequests, err := f.s.PermissionRequestsForSpawn(id)
				if err != nil {
					t.Fatal(err)
				}
				lateHistoryHook(t, f, id, lateHistorySession, event, lateHistoryPrompt(1), nil, configure)
				afterRequests, err := f.s.PermissionRequestsForSpawn(id)
				if err != nil || !reflect.DeepEqual(beforeRequests, afterRequests) {
					t.Errorf("A's end changed B's permission proof/request: before %+v, after %+v, err %v", beforeRequests, afterRequests, err)
				}
				if after := hgRawRow(t, f, id); !reflect.DeepEqual(before, after) {
					t.Errorf("A's end changed B's row: state %v -> %v, version %v -> %v", before["state"], after["state"], before["row_version"], after["row_version"])
				}
				if evidence.name == "object" {
					var record map[string]any
					if err := json.Unmarshal([]byte(before["state_evidence"].(string)), &record); err != nil || record["retained"] != "legacy" {
						t.Errorf("existing object member lost: %v, %v", record, err)
					}
				}
				lateHistoryHook(t, f, id, lateHistorySession, event, lateHistoryPrompt(2), nil, configure)
				row, err := f.s.GetSpawn(id)
				if err != nil {
					t.Fatal(err)
				}
				requests, err = f.s.PermissionRequestsForSpawn(id)
				if row.State != store.StateWaiting || row.RowVersion <= before["row_version"].(int64) || err != nil ||
					len(requests) != 1 || !requests[0].ProvenGone() || requests[0].ProvenGoneHow != store.ProvenGoneTurnEnd {
					t.Errorf("B's real end was not accepted: state %s, requests %+v, err %v", row.State, requests, err)
				}
			})
		}
	}
}

// b.iyw CR1 sweep: a same-context writer that deliberately leaves the state
// unconfirmed must still retain known predecessor order, without inventing a
// confirmation. MarkMissingIfSameLife with no evidence source takes that path.
func TestHookGateClaudeEndHistoryWithoutConfirmation(t *testing.T) {
	for _, event := range []string{"Stop", "StopFailure", "Notification"} {
		t.Run(event, func(t *testing.T) {
			f := newV5Store(t)
			id := hgSeed(t, f, hgRow{state: store.StateWaiting, session: lateHistorySession})
			for n := 1; n <= 2; n++ {
				lateHistoryHook(t, f, id, lateHistorySession, "UserPromptSubmit", lateHistoryPrompt(n), nil)
			}
			row, err := f.s.GetSpawn(id)
			if err != nil {
				t.Fatal(err)
			}
			if _, res, err := f.s.MarkMissingIfSameLife(id, row.Snapshot); err != nil || res != store.CondApplied {
				t.Fatalf("unconfirmed writer = %v, %v", res, err)
			}
			row, err = f.s.GetSpawn(id)
			if err != nil || row.State != store.StateMissing || row.StateConfirmation(store.SettleRead{}).Status != store.ConfirmationUnknown {
				t.Fatalf("missing row acquired a confirmation: %+v, %v", row, err)
			}
			before := hgRawRow(t, f, id)
			lateHistoryHook(t, f, id, lateHistorySession, event, lateHistoryPrompt(1), nil)
			if after := hgRawRow(t, f, id); !reflect.DeepEqual(before, after) {
				t.Errorf("unconfirmed writer lost predecessor order: state %v -> %v, version %v -> %v", before["state"], after["state"], before["row_version"], after["row_version"])
			}
		})
	}
}
