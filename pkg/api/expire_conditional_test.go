package api_test

// expire_conditional_test.go covers expire's conditional delete (SR-12.3,
// SR-5.3, SR-10.4, AC-EXP-03, AC-EXP-04): another caller's write between the
// row's examination and its delete, injected with the fixture's beforeDelete,
// or a real reuse's reset run when expire's lookup returns.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

func TestPaneOnlyExpireReclaimGuards(t *testing.T) {
	// Serial: each case owns HOME for its per-launch files.
	for _, agent := range []string{"droid", "codex"} {
		for _, mode := range []string{"applied", "changed", "absent", "store error", "alive", "ours", "leftover", "cant tell", "reclaim failure"} {
			t.Run(agent+"/"+mode, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				e := newKillEnv(t)
				e.rowAgent = agent
				a := agentGone
				if mode == "alive" {
					a = agentAlive
				}
				r := e.seedFinished(t, time.Hour, a)
				path := seedLaneResources(t, agent, e.storeID, r.Token)
				w := e.expireStore()
				switch mode {
				case "changed":
					w.refuseDelete(r.ID, api.CondChanged)
				case "absent":
					w.refuseDelete(r.ID, api.CondAbsent)
				case "store error":
					w.failDelete(r.ID, nil)
				case "ours":
					e.seedSession(t, &r)
				case "leftover":
					e.seedSession(t, &r, tmuxfix.WithRowSessionLabel(r.old(), true))
				case "cant tell":
					e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailTimeout}, tmux.CallLookup)
				case "reclaim failure":
					if err := os.Chmod(filepath.Dir(path), 0500); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0700) })
				}
				res, logs, err := e.expireWith(w, olderThan(0))
				if err != nil {
					t.Fatal(err)
				}
				deleted := mode == "applied" || mode == "reclaim failure"
				if (res.Count == 1) != deleted {
					t.Fatalf("Expire=%+v", res)
				}
				assertLaneResources(t, agent, path, mode != "applied")
				if deleted {
					assertRowGone(t, e, r.ID)
				}
				if mode == "reclaim failure" && !strings.Contains(strings.Join(logs.lines, "\n"), "WARN") {
					t.Fatalf("no reclaim warning: %+v", logs.lines)
				}
			})
		}
	}
}

// expireMove is resume's move of r's row to pending; it returns the row as
// examined before the move and the version the move produced.
func expireMove(t *testing.T, e *killEnv, r killRow) (store.Spawn, int64) {
	t.Helper()
	row, err := e.st.GetSpawn(r.ID)
	if err != nil {
		t.Fatalf("GetSpawn(%s): %v", r.ID, err)
	}
	res, moved, err := e.st.MoveToPendingWithExit(r.ID, row.Snapshot, e.clock.Now().UnixMilli(), newToken(), r.Socket, "", store.LaunchOwner{}, store.BusySendDefaultsChoice{}, storefix.ExitEvidence(t, e.st, r.ID))
	if err != nil || res != store.CondApplied {
		t.Fatalf("MoveToPending(%s) = %v, %v; want applied", r.ID, res, err)
	}
	return row, moved
}

// expireRestore is resume's move of r's row, then its restore after a failed launch.
func expireRestore(t *testing.T, e *killEnv, r killRow) {
	t.Helper()
	row, moved := expireMove(t, e, r)
	prior := store.ResumePrior{State: row.State, EndedAtText: row.EndedAtText, PID: row.PID,
		ProcStarttime: row.ProcStarttime, LivenessUnverifiedSince: row.LivenessUnverifiedSince,
		LivenessNote: row.LivenessNote, Identity: row.Identity}
	if res, err := e.st.RestoreAfterFailedResume(r.ID, moved, prior); err != nil || res != store.CondApplied {
		t.Fatalf("RestoreAfterFailedResume(%s) = %v, %v; want applied", r.ID, res, err)
	}
}

// expireAgentHook is event from r's own agent (its recorded pane process), applied.
func expireAgentHook(event string) func(*testing.T, *killEnv, killRow) {
	return func(t *testing.T, e *killEnv, r killRow) {
		t.Helper()
		if a := apitest.ApplyAgentHook(t, e.dbPath, r.ID, event, "sess-"+uuid.NewString()[:8]); !a.Applied {
			t.Fatalf("%s on %s not applied: %s", event, r.ID, a.Reason)
		}
	}
}

// assertRowGone fails unless id has no row.
func assertRowGone(t *testing.T, e *killEnv, id string) {
	t.Helper()
	if _, err := apitest.ReadSpawnColumns(e.dbPath, id); !errors.Is(err, store.ErrSpawnNotFound) {
		t.Errorf("row %s read: %v; want ErrSpawnNotFound", id, err)
	}
}

// TestExpireConditionalDelete: a write after examination keeps the row
// changed_since_examined (or, if it removed it, puts it in neither list); an unchanged row still goes.
func TestExpireConditionalDelete(t *testing.T) {
	// Serial: it checks every record written to the shared trail since its mark.
	cases := []struct {
		name         string
		state        string // the row's finished state when examined
		write        func(*testing.T, *killEnv, killRow)
		after        string // the state the write leaves; "" = removed
		rerunDeletes bool   // a later run selects the row and deletes it
	}{
		{name: "resume's move to pending", state: store.StateEnded,
			write: func(t *testing.T, e *killEnv, r killRow) { expireMove(t, e, r) }, after: store.StatePending},
		{name: "resume's restore after a failed launch", state: store.StateEnded, write: expireRestore,
			after: store.StateEnded, rerunDeletes: true},
		{name: "relaunch: its own agent's SessionStart on a missing row", state: store.StateMissing,
			write: expireAgentHook("SessionStart"), after: store.StateWaiting},
		{name: "its own agent's hook, row still ended", state: store.StateEnded,
			write: expireAgentHook("Notification"), after: store.StateEnded, rerunDeletes: true},
		{name: "deleted by another caller", state: store.StateEnded,
			write: func(t *testing.T, e *killEnv, r killRow) {
				if err := storefix.DeleteWithExit(t, e.st, r.ID); err != nil {
					t.Fatalf("DeleteSpawn(%s): %v", r.ID, err)
				}
			}},
	}
	for _, rowAgent := range []string{"claude", "cursor"} {
		for _, tc := range cases {
			if rowAgent == "cursor" && (tc.name == "relaunch: its own agent's SessionStart on a missing row" || tc.name == "its own agent's hook, row still ended") {
				continue
			}
			t.Run(rowAgent+"/"+tc.name, func(t *testing.T) {
				e := newKillEnv(t)
				e.rowAgent = rowAgent
				spec := e.finishedSpec(time.Hour, agentGone)
				spec.State = tc.state
				r := e.seedRow(t, spec)
				unchanged := e.seedFinished(t, time.Hour, agentGone)
				w := e.expireStore()
				var written apitest.SpawnColumns
				ran := false
				w.beforeDelete(r.ID, func() {
					ran = true
					tc.write(t, e, r)
					if tc.after != "" {
						written = e.columns(t, r.ID)
					}
				})
				mark := trailMark(t)
				res, lg, err := e.expireWith(w, olderThan(0))
				if err != nil {
					t.Fatalf("Expire: %v", err)
				}
				if !ran {
					t.Fatalf("row %s: no delete was attempted, so the write never ran", r.ID)
				}
				if len(lg.lines) != 0 {
					t.Errorf("logged %q; want nothing", lg.lines)
				}
				want := map[string]string{unchanged.ID: ""}
				if tc.after != "" {
					want[r.ID] = "changed_since_examined"
				}
				assertExpired(t, res, mark, want)
				assertRowGone(t, e, unchanged.ID)
				if tc.after == "" {
					assertRowGone(t, e, r.ID)
					assertNoTrailSince(t, mark, r.ID)
					return
				}
				e.assertRowUnchanged(t, r.ID, written)
				if written.State != tc.after {
					t.Errorf("row %s state after the write = %v; want %s", r.ID, written.State, tc.after)
				}
				if tc.after == store.StatePending && written.LaunchStartedAt == nil {
					t.Errorf("row %s: pending with no launch start", r.ID)
				}

				mark = trailMark(t)
				again, _, err := e.expire(olderThan(0))
				if err != nil {
					t.Fatalf("second Expire: %v", err)
				}
				want = map[string]string{}
				if tc.rerunDeletes {
					want[r.ID] = ""
				}
				assertExpired(t, again, mark, want)
				if !tc.rerunDeletes {
					e.assertRowUnchanged(t, r.ID, written)
				}
			})
		}
	}
}

// TestExpireKeepsHeldMessages (SR-5.5): an otherwise eligible finished row
// whose covered conversation holds a Held Message is kept held_messages, in
// kept_ids and the kept count; so is one whose Message is admitted between
// expire's examination and its delete, which leaves the row's snapshot
// unchanged. Each row and its Message survive; a covered row holding nothing
// still goes.
func TestExpireKeepsHeldMessages(t *testing.T) {
	// Serial: it checks every record written to the shared trail since its mark.
	e := newKillEnv(t)
	c, _ := e.client(t)
	held, racing, empty := e.seedFinished(t, time.Hour, agentGone), e.seedFinished(t, time.Hour, agentGone), e.seedFinished(t, time.Hour, agentGone)
	seedBusyCovered(t, e, held.ID, racing.ID, empty.ID)
	busyAdmit(t, c, api.SendKeysParams{InstanceID: held.ID, Text: "kept"})
	w := e.expireStore()
	var examined apitest.SpawnColumns
	w.beforeDelete(racing.ID, func() {
		examined = e.columns(t, racing.ID)
		busyAdmit(t, c, api.SendKeysParams{InstanceID: racing.ID, Text: "racing"})
	})
	before := e.columns(t, held.ID)
	mark := trailMark(t)

	res, lg, err := e.expireWith(w, olderThan(0))

	if err != nil || len(lg.lines) != 0 {
		t.Fatalf("Expire = %v (logged %q); want success with nothing logged", err, lg.lines)
	}
	assertExpired(t, res, mark, map[string]string{held.ID: "held_messages", racing.ID: "held_messages", empty.ID: ""})
	e.assertRowUnchanged(t, held.ID, before)
	e.assertRowUnchanged(t, racing.ID, examined)
	for _, id := range []string{held.ID, racing.ID} {
		if m := busyFacts(t, e.dbPath, id).Messages; len(m) != 1 || m[0].Place != "held" {
			t.Errorf("%s Messages after expire = %+v; want one Held", id, m)
		}
	}
}

// TestExpireConditionalDeleteReuseReset (AC-EXP-04): a finished row that a real reuse resets as expire's lookup of it
// returns is kept changed_since_examined, not deleted; it stays pending in its new launch, and a later run skips it.
func TestExpireConditionalDeleteReuseReset(t *testing.T) {
	// Serial: it checks every record written to the shared trail since its mark.
	for _, prior := range []string{store.StateEnded, store.StateMissing} {
		t.Run("Reuse/"+prior, func(t *testing.T) {
			e := newKillEnv(t)
			r := e.seedReusable(t, agentGone, reuseRowSpec{State: prior, Age: time.Hour, Bare: true})
			// On r's socket: the one lookup there decides both rows, and the fixture server runs there.
			unchanged := e.seedFinished(t, time.Hour, agentGone, apitest.WithTmuxSocket(r.Socket))
			p := reuseParams(t, r, reuseRequest{})
			reused := false
			e.rec.AfterCall(tmux.CallLookup, func(c tmuxfix.SocketCall, _ error) {
				if reused || c.Socket != r.Socket {
					return
				}
				reused = true
				if _, logs, err := e.reuse(t, p); err != nil {
					t.Errorf("reuse of %s after expire's lookup: %v (log %q)", r.ID, err, logs)
				}
			})
			mark := trailMark(t)

			res, lg, err := e.expire(olderThan(0))

			if err != nil || !reused {
				t.Fatalf("Expire = %v (reuse ran: %v); want success with the reuse after its lookup", err, reused)
			}
			if len(lg.lines) != 0 {
				t.Errorf("logged %q; want nothing", lg.lines)
			}
			assertExpired(t, res, mark, map[string]string{unchanged.ID: "", r.ID: "changed_since_examined"})
			assertRowGone(t, e, unchanged.ID)
			written := e.columns(t, r.ID)
			if written.State != store.StatePending || written.LifeNumber != reuseLife {
				t.Errorf("row %s {state %v, life %#v}; want pending in life %d", r.ID, written.State, written.LifeNumber, reuseLife)
			}

			mark = trailMark(t)
			again, _, err := e.expire(olderThan(0))
			if err != nil {
				t.Fatalf("second Expire: %v", err)
			}
			assertExpired(t, again, mark, map[string]string{})
			e.assertRowUnchanged(t, r.ID, written)
		})
	}
}
