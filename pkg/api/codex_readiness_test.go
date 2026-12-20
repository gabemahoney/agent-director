package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/google/uuid"
)

// readinessVerbs keeps list as the triggering read while obtaining its Dropped
// Fields from get. Check list's own state and shape before that second read.
func readinessVerbs() []launchVerb {
	verbs := append([]launchVerb{}, launchVerbs...)
	verbs = append(verbs, launchVerb{"list", func(t *testing.T, c *api.Client, id string) (*time.Time, any) {
		t.Helper()
		got, err := c.List(api.ListParams{})
		if err != nil {
			t.Fatal(err)
		}
		rows := apitest.CheckLightList(t, []byte(jsonOf(t, got)))
		row, ok := rows[id]
		if !ok {
			t.Fatalf("list omitted %s", id)
		}
		full, err := c.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if row["state"] != full.State || row["family_state"] != full.FamilyState {
			t.Fatalf("list did not perform readiness: list=%v get=%+v", row, full)
		}
		return full.LaunchStartedAt, full
	}})
	verbs = append(verbs, launchVerb{"get-many", func(t *testing.T, c *api.Client, id string) (*time.Time, any) {
		got, err := c.GetMany([]string{id})
		if err != nil || len(got.Spawns) != 1 || len(got.NotFound) != 0 {
			t.Fatalf("get-many = %+v, %v", got, err)
		}
		return got.Spawns[0].LaunchStartedAt, got.Spawns[0]
	}})
	return verbs
}

// b.e37: each surface must be the call that moves its own fresh pending row.
func TestCodexReadinessSelectedSurfaces(t *testing.T) {
	t.Parallel()
	verbs := readinessVerbs()
	for _, alias := range []string{"sweep", "find-missing"} {
		verbs = append(verbs, launchVerb{alias, func(t *testing.T, c *api.Client, id string) (*time.Time, any) {
			var got api.SweepResult
			var err error
			if alias == "sweep" {
				got, err = c.Sweep(context.Background())
			} else {
				got, err = c.FindMissing(context.Background())
			}
			if err != nil || len(got.Checks) != 1 {
				t.Fatalf("%s = %+v, %v", alias, got, err)
			}
			assertLists(t, got, nil, nil)
			if got.Checks[0].Completion != "complete" {
				t.Fatalf("incomplete readiness: %+v", got.Checks[0])
			}
			return nil, got.Checks[0]
		}})
	}
	for _, verb := range verbs {
		t.Run(verb.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedRow(t, readinessSpec(e))
			writeReadinessMarker(t, prepareReadiness(t, r))
			c, _ := e.client(t)
			at, result := verb.read(t, c, r.ID)
			if at != nil {
				t.Fatalf("launch still pending: %v", at)
			}
			var fields map[string]any
			if err := json.Unmarshal([]byte(jsonOf(t, result)), &fields); err != nil {
				t.Fatal(err)
			}
			if fields["state"] != "waiting" || fields["family_state"] != "waiting" {
				t.Fatalf("readiness projection: %s", jsonOf(t, result))
			}
			// R1-1: get/status project the real transition, before any hook.
			if verb.name == "get" || verb.name == "status" {
				state := fields["confirmations"].(map[string]any)["state"].(map[string]any)
				if state["source"] != "agent_log" || state["status"] != "confirmed" {
					t.Fatalf("state confirmation = %+v", state)
				}
			}
			after := readinessRow(t, e, r.ID)
			if after.State != "waiting" || after.FamilyState != "waiting" || after.SessionID != "" || after.JSONLPath != "" || after.CodexStartup != nil || !after.LastSeenAt.Equal(r.Spawn.LastSeenAt) {
				t.Fatalf("readiness invented hook facts: %+v", after)
			}
			if after.LifeNumber != r.Spawn.LifeNumber || after.Identity != r.Spawn.Identity || after.PID != r.AgentPID || after.ProcStarttime != r.AgentStart {
				t.Fatalf("readiness changed launch: %+v", after)
			}
			assertReadinessNoInput(t, e)
		})
	}
}

func TestCodexReadinessBusyAndCancelledRead(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		name := "SQLite writer held"
		if cancelled {
			name = "cancelled sweep"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedRow(t, readinessSpec(e))
			writeReadinessMarker(t, prepareReadiness(t, r))
			c, _ := e.client(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			release := func() {}
			var got api.SweepResult
			var err error
			if cancelled {
				got, err = runFindMissing(t, interleavedStore{Store: fmStore(e.st), between: cancel}, e.pc, fmSweep{canonical: true, ctx: ctx, clock: e.clock, tmux: e.rec})
			} else {
				release = apitest.HoldWriteLock(t, e.dbPath, time.Minute)
				got, err = c.Sweep(ctx)
			}
			release()
			if err != nil || len(got.Checks) != 1 || got.Checks[0].State != "pending" {
				t.Fatalf("failed sweep=%+v %v", got, err)
			}
			if after := readinessRow(t, e, r.ID); after.State != "pending" || after.RowVersion != r.Spawn.RowVersion {
				t.Fatalf("failed read wrote readiness: %+v", after)
			}
			assertReadinessNoInput(t, e)
			out, err := c.Get(r.ID)
			if err != nil || out.State != "waiting" {
				t.Fatalf("next eligible read=%+v %v", out, err)
			}
		})
	}
}

func TestCodexReadinessRefreshStopsAtNewStart(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedRow(t, readinessSpec(e))
	writeReadinessMarker(t, prepareReadiness(t, r))
	newPID := e.newPID()
	s := &readinessWriteStore{Store: e.reads(), after: func() {
		// A reuse publishes another Start before readiness's refresh.
		cursorReadSQL(t, e.dbPath, "UPDATE spawns SET state='pending', launch_token=?, life_number=life_number+1, row_version=row_version+1, pid=NULL, proc_starttime=NULL, pane_pid=?, launch_started_at=0 WHERE instance_id=?", newToken(), newPID, r.ID)
	}}
	got, err := api.Get(s, api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
	if err != nil || got.State != "pending" || s.calls != 1 || slices.Contains(e.pc.StartTimeCalls(), newPID) {
		t.Fatalf("new Start was checked by old pass: %+v %v writes=%d probes=%v", got, err, s.calls, e.pc.StartTimeCalls())
	}
	assertReadinessNoInput(t, e)
}

func TestCodexReadinessFirstSessionStart(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedRow(t, readinessSpec(e))
	writeReadinessMarker(t, prepareReadiness(t, r))
	view := api.RelayView{Procs: e.pc, Now: e.clock.Now}
	if got, err := api.Get(e.reads(), view, r.ID); err != nil || got.State != "waiting" {
		t.Fatalf("readiness=%+v %v", got, err)
	}
	session := uuid.NewString()
	path := codexfix.TempRolloutPath(t, session, true)
	readinessHook(t, e, r, "SessionStart", session, path)
	after := readinessRow(t, e, r.ID)
	want := store.CodexStartup{LaunchToken: r.Token, SessionID: session, JSONLPath: path, PID: r.AgentPID, Starttime: r.AgentStart}
	if after.SessionID != session || after.JSONLPath != path || after.CodexStartup == nil || *after.CodexStartup != want || after.State != "waiting" {
		t.Fatalf("first SessionStart after readiness=%+v", after)
	}
	for _, ev := range []struct{ event, state string }{{"UserPromptSubmit", "working"}, {"Stop", "waiting"}} {
		readinessHook(t, e, r, ev.event, session, path)
		if got, err := api.Get(e.reads(), view, r.ID); err != nil || got.State != ev.state {
			t.Fatalf("%s=%+v %v", ev.event, got, err)
		}
	}
	assertReadinessNoInput(t, e)
}

func TestCodexReadinessEligibility(t *testing.T) {
	t.Parallel()
	type condition struct {
		name, outcome string
		change        func(*testing.T, *killEnv, killRow, string)
	}
	cases := []condition{
		{"absent record", "inapplicable", func(t *testing.T, e *killEnv, r killRow, p string) {
			if err := os.Remove(filepath.Join(filepath.Dir(filepath.Dir(p)), "codex-readiness.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"unwatched", "inapplicable", func(t *testing.T, e *killEnv, r killRow, p string) {
			if err := os.WriteFile(filepath.Join(filepath.Dir(filepath.Dir(p)), "codex-readiness.json"), []byte(`{"watched":false,"reason":"version_unqualified"}`), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"invalid record", "unreadable", func(t *testing.T, e *killEnv, r killRow, p string) {
			if err := os.WriteFile(filepath.Join(filepath.Dir(filepath.Dir(p)), "codex-readiness.json"), []byte(`{"watched":true}`), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"earlier Start", "inapplicable", func(t *testing.T, e *killEnv, r killRow, p string) {
			cursorReadSQL(t, e.dbPath, "UPDATE spawns SET launch_token=? WHERE instance_id=?", newToken(), r.ID)
		}},
		{"other agent", "inapplicable", func(t *testing.T, e *killEnv, r killRow, p string) {
			cursorReadSQL(t, e.dbPath, "UPDATE spawns SET agent='claude' WHERE instance_id=?", r.ID)
		}},
		{"working", "inapplicable", func(t *testing.T, e *killEnv, r killRow, p string) {
			storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
		}},
		{"end report", "inapplicable", func(t *testing.T, e *killEnv, r killRow, p string) {
			storefix.ApplyAgentHook(t, e.st, r.ID, "SessionEnd", "", storefix.HookAgent("codex"))
		}},
		{"conflict", "inapplicable", func(t *testing.T, e *killEnv, r killRow, p string) {
			cursorReadSQL(t, e.dbPath, "UPDATE spawns SET liveness_note='provenance_conflict' WHERE instance_id=?", r.ID)
		}},
		{"no pane", "inapplicable", func(t *testing.T, e *killEnv, r killRow, p string) {
			cursorReadSQL(t, e.dbPath, "UPDATE spawns SET pane_id=NULL WHERE instance_id=?", r.ID)
		}},
		{"no launch token", "inapplicable", func(t *testing.T, e *killEnv, r killRow, p string) {
			cursorReadSQL(t, e.dbPath, "UPDATE spawns SET launch_token=NULL WHERE instance_id=?", r.ID)
		}},
		{"no pane PID", "inapplicable", func(t *testing.T, e *killEnv, r killRow, p string) {
			cursorReadSQL(t, e.dbPath, "UPDATE spawns SET pane_pid=NULL WHERE instance_id=?", r.ID)
		}},
		{"no pane start", "inapplicable", func(t *testing.T, e *killEnv, r killRow, p string) {
			cursorReadSQL(t, e.dbPath, "UPDATE spawns SET pane_starttime=NULL WHERE instance_id=?", r.ID)
		}},
		{"missing marker", "unchanged", func(t *testing.T, e *killEnv, r killRow, p string) {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			e.rec.SetCapture(r.Socket, r.Spawn.Identity.PaneID, "tui startup initial frame scheduled")
		}},
		{"gone pane, live descendant", "unchanged", func(t *testing.T, e *killEnv, r killRow, p string) {
			e.pc.Set(r.AgentPID, procfix.Gone())
			e.pc.Set(e.newPID(), procfix.Alive(r.AgentStart).WithEnv(map[string]string{"AGENT_DIRECTOR_INSTANCE_ID": r.ID}))
		}},
		{"zombie", "unchanged", func(t *testing.T, e *killEnv, r killRow, p string) { e.pc.Set(r.AgentPID, procfix.Zombie()) }},
		{"unknown", "unchanged", func(t *testing.T, e *killEnv, r killRow, p string) { e.pc.Set(r.AgentPID, procfix.Unreadable()) }},
		{"reused PID", "unchanged", func(t *testing.T, e *killEnv, r killRow, p string) {
			e.pc.Set(r.AgentPID, procfix.Alive(apitest.DarwinProcStarttime))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedRow(t, readinessSpec(e))
			p := prepareReadiness(t, r)
			writeReadinessMarker(t, p)
			tc.change(t, e, r, p)
			before := readinessRow(t, e, r.ID)
			s := &readinessWriteStore{Store: e.reads()}
			out := api.ActiveCheckOutcomesForTest(context.Background(), s, api.RelayView{Procs: e.pc, Now: e.clock.Now}, []api.Spawn{before})
			if !slices.Contains(out[r.ID], "codex_readiness="+tc.outcome) || s.calls != 0 {
				t.Fatalf("readiness outcomes=%v writes=%d", out, s.calls)
			}
			after := readinessRow(t, e, r.ID)
			if after.State != before.State || after.StateEvidence != before.StateEvidence {
				t.Fatalf("ineligible move: before=%+v after=%+v", before, after)
			}
			assertReadinessNoInput(t, e)
		})
	}
}

func TestCodexReadinessProtectionAndInvocation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"inside grace", "live launch owner", "after grace", "adopted pane", "early exit"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			spec := readinessSpec(e)
			if mode != "inside grace" && mode != "adopted pane" {
				spec.Opts = append(spec.Opts, apitest.WithLaunchStartedAt(e.clock.Now().Add(-time.Hour).UnixMilli()))
			}
			if mode == "live launch owner" {
				spec.Opts = append(spec.Opts, apitest.WithLaunchOwner(store.LaunchOwner{PID: killServerPID, Starttime: apitest.LinuxProcStarttime, PIDNamespace: selfPIDNamespace(t)}))
			}
			if mode == "adopted pane" {
				spec.NoPane = true
			}
			r := e.seedRow(t, spec)
			if mode == "adopted pane" {
				id := r.Spawn.Identity
				id.PaneID, id.PanePID, id.PaneStarttime = r.Session.Panes[0].ID, r.AgentPID, r.AgentStart
				if res, err := e.st.AdoptIdentityIfUnchanged(r.ID, r.Spawn.Snapshot, id); res != store.CondApplied || err != nil {
					t.Fatalf("adoption = %v, %v", res, err)
				}
				r.Spawn = readinessRow(t, e, r.ID)
			}
			p := prepareReadiness(t, r)
			c, _ := e.client(t)
			if mode == "early exit" {
				e.pc.Set(r.AgentPID, procfix.Gone())
			}
			got, err := c.Get(r.ID)
			want := "pending"
			if mode == "early exit" {
				want = "missing"
			}
			if err != nil || got.State != want {
				t.Fatalf("without marker = %+v, %v; want %s", got, err, want)
			}
			before := readinessRow(t, e, r.ID)
			if (mode == "after grace") != (before.LivenessNote == "unreported") {
				t.Fatalf("unreported/protection: mode=%s note=%s", mode, before.LivenessNote)
			}
			calls := e.pc.StartTimeCalls()
			writeReadinessMarker(t, p)
			e.clock.Advance(24 * time.Hour)
			if !reflect.DeepEqual(before, readinessRow(t, e, r.ID)) || !slices.Equal(calls, e.pc.StartTimeCalls()) {
				t.Fatal("time/marker alone initiated recovery")
			}
			got, err = c.Get(r.ID)
			want = "waiting"
			if mode == "early exit" {
				want = "missing"
			}
			if err != nil || got.State != want {
				t.Fatalf("next invocation = %+v, %v; want %s", got, err, want)
			}
			assertReadinessNoInput(t, e)
		})
	}
}

func TestCodexReadinessFixedSelection(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"limited list", "get-many", "parent get"} {
		t.Run(verb, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			parent := e.seedRow(t, killRowSpec{State: "waiting"})
			var rows []killRow
			for i := 0; i < 3; i++ {
				r := e.seedRow(t, readinessSpec(e))
				writeReadinessMarker(t, prepareReadiness(t, r))
				if err := apitest.SeedParentChild(e.dbPath, parent.ID, r.ID); err != nil {
					t.Fatal(err)
				}
				rows = append(rows, r)
			}
			selected, err := e.st.ListSpawns(store.ListFilters{State: []string{"pending"}, Limit: 1})
			if err != nil || len(selected) != 1 {
				t.Fatalf("selection=%+v %v", selected, err)
			}
			c, _ := e.client(t)
			var wanted []string
			switch verb {
			case "limited list":
				wanted = []string{selected[0].InstanceID}
				out, err := c.List(api.ListParams{State: []string{"pending"}, Limit: 1})
				if err != nil || len(out.Spawns) != 1 || out.Spawns[0].InstanceID != wanted[0] || out.Spawns[0].State != "waiting" {
					t.Fatalf("fixed list=%+v %v", out, err)
				}
			case "get-many":
				wanted = []string{rows[2].ID, rows[0].ID}
				missing := uuid.NewString()
				out, err := c.GetMany([]string{wanted[0], missing, wanted[1]})
				if err != nil || len(out.Spawns) != 2 || out.Spawns[0].InstanceID != wanted[0] || out.Spawns[1].InstanceID != wanted[1] || !slices.Equal(out.NotFound, []string{missing}) {
					t.Fatalf("ordered get-many=%+v %v", out, err)
				}
			case "parent get":
				if out, err := c.Get(parent.ID); err != nil || out.FamilyState != "working" {
					t.Fatalf("unselected children changed family: %+v %v", out, err)
				}
			}
			for _, r := range rows {
				want := "pending"
				if slices.Contains(wanted, r.ID) {
					want = "waiting"
				} else if slices.Contains(e.pc.StartTimeCalls(), r.AgentPID) {
					t.Errorf("unselected process probed: %s", r.ID)
				}
				if got := readinessRow(t, e, r.ID).State; got != want {
					t.Errorf("%s=%s want=%s", r.ID, got, want)
				}
			}
			// Now selecting every child refreshes the parent's family too.
			all, err := c.List(api.ListParams{})
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range all.Spawns {
				if row.FamilyState != "waiting" {
					t.Fatalf("final selected family projection=%+v", row)
				}
			}
			if got := readinessRow(t, e, parent.ID).FamilyState; got != "waiting" {
				t.Fatalf("family=%s", got)
			}
			assertReadinessNoInput(t, e)
		})
	}
}

func TestCodexReadinessFailedWrites(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     error
		outcome string
	}{
		{"failed", errors.New("readiness write failed"), "unreadable"},
		{"cancelled", context.Canceled, "cancelled"},
		{"unconfirmed", inputdelivery.ErrUnconfirmed, "unconfirmed"},
		{"busy", store.ErrStoreBusy, "busy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedRow(t, readinessSpec(e))
			writeReadinessMarker(t, prepareReadiness(t, r))
			s := &readinessWriteStore{Store: e.reads(), fail: tc.err}
			out := api.ActiveCheckOutcomesForTest(context.Background(), s, api.RelayView{Procs: e.pc, Now: e.clock.Now}, []api.Spawn{r.Spawn})
			if s.calls != 1 || !slices.Contains(out[r.ID], "codex_readiness="+tc.outcome) {
				t.Fatalf("attempts=%d outcomes=%v", s.calls, out)
			}
			if after := readinessRow(t, e, r.ID); after.State != "pending" || after.StateEvidence != r.Spawn.StateEvidence {
				t.Fatalf("optimistic readiness: %+v", after)
			}
			got, err := api.Get(s, api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
			if err != nil || got.State != "pending" {
				t.Fatalf("failed read=%+v %v", got, err)
			}
			assertReadinessNoInput(t, e)
		})
	}
}

func TestCodexReadinessUnavailableProvider(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"no process checker", "narrow store"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedRow(t, readinessSpec(e))
			writeReadinessMarker(t, prepareReadiness(t, r))
			var source any = e.reads()
			view := api.RelayView{Now: e.clock.Now}
			if mode == "narrow store" {
				source = struct{ codexTurnStore }{e.reads()}
				view.Procs = e.pc
			}
			out := api.ActiveCheckOutcomesForTest(context.Background(), source, view, []api.Spawn{r.Spawn})
			if !slices.Contains(out[r.ID], "codex_readiness=unavailable") || readinessRow(t, e, r.ID).State != "pending" {
				t.Fatalf("unavailable readiness=%v", out)
			}
			assertReadinessNoInput(t, e)
		})
	}
}

func TestCodexReadinessStaleSample(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"hook", "end report", "new Start", "liveness", "observation", "permission"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedRow(t, readinessSpec(e))
			writeReadinessMarker(t, prepareReadiness(t, r))
			var newer api.Spawn
			s := &readinessWriteStore{Store: e.reads(), before: func(sample store.CodexReadinessSample) {
				if sample.Snapshot != r.Spawn.Snapshot || sample.Identity != r.Spawn.Identity {
					t.Fatal("sample was replaced before write")
				}
				switch change {
				case "hook":
					storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
				case "end report":
					storefix.ApplyAgentHook(t, e.st, r.ID, "SessionEnd", "", storefix.HookAgent("codex"))
				case "new Start":
					cursorReadSQL(t, e.dbPath, "UPDATE spawns SET launch_token=?,life_number=life_number+1,row_version=row_version+1 WHERE instance_id=?", newToken(), r.ID)
				case "liveness":
					if res, err := readStoreForTest(e.st).SetLivenessNoteIfSameLife(r.ID, sample.Snapshot, "probe_eacces"); err != nil || res != store.CondApplied {
						t.Fatalf("liveness=%v %v", res, err)
					}
				case "observation":
					cursorReadSQL(t, e.dbPath, "UPDATE spawns SET observation_version=observation_version+1 WHERE instance_id=?", r.ID)
				case "permission":
					cursorReadSQL(t, e.dbPath, "UPDATE spawns SET permission_epoch=permission_epoch+1 WHERE instance_id=?", r.ID)
				}
				newer = readinessRow(t, e, r.ID)
			}}
			out := api.ActiveCheckOutcomesForTest(context.Background(), s, api.RelayView{Procs: e.pc, Now: e.clock.Now}, []api.Spawn{r.Spawn})
			if s.calls != 1 || !slices.Contains(out[r.ID], "codex_readiness=stale") {
				t.Fatalf("stale sample outcomes=%v calls=%d", out, s.calls)
			}
			after := readinessRow(t, e, r.ID)
			// Shared pending protection may record a process attempt; it is
			// independent freshness metadata, not readiness authority.
			newer.ProcessEvidence = after.ProcessEvidence
			if !reflect.DeepEqual(newer.RawFields(), after.RawFields()) {
				t.Fatalf("readiness overwrote concurrent %s: before=%+v after=%+v", change, newer, after)
			}
			assertReadinessNoInput(t, e)
		})
	}
}
