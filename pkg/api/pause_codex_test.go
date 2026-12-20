package api_test

// pause_codex_test.go: pause on Codex rows (SR-6.5, SR-7.2, SR-7.3, MC-4, RN-19). A Codex agent's SessionEnd
// only records an end report. Pause moves the row to ended before its state rules when that report
// accompanies a verified exit, or during its wait after delivered /exit even without a report. The move is find-missing's (the same request close and
// records; assertMoveRecords) and is judged on the agent process alone. Also its line clear (127 C-u in one
// call), its first read waiting for a held store connection or a SQLite lock, and a Claude row, which pause never
// writes. The GONE paths of send-keys and read-pane after a Codex exit are TestKeysVerbsCodexExitedGone's, the E8
// retry advice_follow_pane_test.go's.

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqlitelockfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.e37: a real resume's readiness move must retain pause's conversation authority.
func TestPauseCodexResumedReadinessBeforeFirstInput(t *testing.T) {
	// Serial: it changes the pause wait's process-wide poll knobs.
	for _, reported := range []bool{true, false} {
		t.Run(fmt.Sprintf("end-report=%v", reported), func(t *testing.T) {
			e := newKillEnv(t)
			r := e.seedResumable(t, time.Hour, agentGone, codexRowOpts(apitest.WithNoPreTrust())...)
			cfg := config.Default()
			cfg.Tmux, cfg.Launch.CodexPath = e.cfg, codexReadinessStandIn(t)
			e.rec.AfterCall(tmux.CallCreate, func(c tmuxfix.SocketCall, err error) {
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range e.rec.Sessions(c.Socket) {
					if s.Label.Token == c.Token {
						e.pc.Set(s.Panes[0].PID, procfix.Alive(apitest.LinuxProcStarttime))
					}
				}
			})
			resume := func() killRow {
				t.Helper()
				old := readinessRow(t, e, r.ID)
				_, err := api.ResumeWithCodexGoal(&hookedResumeStore{st: e.st}, e.rec, e.pc, cfg, e.storeID, e.clock.Now, nil,
					api.ResumeParams{InstanceID: r.ID}, func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult {
						return spawn.CodexGoalResult{}
					})
				if err != nil {
					t.Fatal(err)
				}
				row := readinessRow(t, e, r.ID)
				if row.Identity.Token == old.Identity.Token || row.State != "pending" {
					t.Fatalf("resume=%+v", row)
				}
				calls := e.rec.SocketCallsOf(tmux.CallCreate)
				launch := codexfix.Split(t, calls[len(calls)-1].Command)
				selected, ok := launch.Resume()
				if !ok || selected.SessionID != r.Spawn.SessionID || len(launch.PassThrough()) != 2 || !strings.HasPrefix(launch.PassThrough()[1], "log_dir=") || launch.HasDashDash() {
					t.Fatalf("resume argv=%q", calls[len(calls)-1].Command)
				}
				dir, err := spawn.LaunchDirectory(e.storeID, row.Identity.Token)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(dir) })
				assertReadiness(t, e.storeID, row.Identity.Token, "watched")
				writeReadinessMarker(t, filepath.Join(dir, "codex-log", "codex-tui.log"))
				got, err := api.Get(e.reads(), api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
				if err != nil || got.State != "waiting" {
					t.Fatalf("readiness=%+v %v", got, err)
				}
				row = readinessRow(t, e, r.ID)
				if row.SessionID != r.Spawn.SessionID || row.JSONLPath != r.JSONLPath || row.EndReportedAtMillis != 0 || row.CodexStartup != nil {
					t.Fatalf("resumed authority=%+v", row)
				}
				return killRow{ID: r.ID, Name: r.Name, Socket: row.Identity.Socket, Token: row.Identity.Token, StoreID: e.storeID, Spawn: row,
					AgentPID: row.Identity.PanePID, AgentStart: row.Identity.PaneStarttime}
			}
			active := resume()
			e.assertNothingSent(t)
			if reported {
				e.onceAfter(t, callEnterKey, "resumed SessionEnd", func() (bool, string) {
					readinessHook(t, e, active, "SessionEnd", r.Spawn.SessionID, r.JSONLPath)
					row := readinessRow(t, e, r.ID)
					if row.State != "waiting" || row.EndReportedAtMillis == 0 {
						t.Fatalf("before exit=%+v", row)
					}
					return true, ""
				})
			}
			pauSleeps(t, time.Millisecond, false, func(n int) {
				if n == 1 {
					e.pc.Set(active.AgentPID, procfix.Gone())
					for _, s := range e.rec.Sessions(active.Socket) {
						if s.Label.Token == active.Token {
							if err := e.rec.KillSessionID(active.Socket, s.ID); err != nil {
								t.Fatal(err)
							}
						}
					}
				}
			})
			if _, err := e.pause(pauseParams(active)); err != nil {
				t.Fatal(err)
			}
			ended := readinessRow(t, e, r.ID)
			if ended.State != "ended" || (ended.EndReportedAtMillis > 0) != reported || ended.SessionID != r.Spawn.SessionID || ended.JSONLPath != r.JSONLPath {
				t.Fatalf("paused=%+v", ended)
			}
			// This recorder also contains the resume create and the simulated exit.
			// Check every typed value through the shared assertions without treating
			// those lifecycle calls as pause's own calls.
			e.assertLineClearedTimes(t, active.Socket, active.Spawn.Identity.PaneID, codexClearPresses)
			assertTextSent(t, e.rec, active.Socket, active.Spawn.Identity.PaneID, exitText)
			assertEnterSent(t, e.rec, active.Socket, active.Spawn.Identity.PaneID)
			before := len(e.rec.SocketCalls())
			resume()
			for _, c := range e.rec.SocketCalls()[before:] {
				if c.Call == tmux.CallSendText || c.Call == tmux.CallSendEnter || c.Call == tmux.CallSendKey {
					t.Fatalf("resume typed: %+v", c)
				}
			}
		})
	}
}

// b.e37: a marker cannot substitute for a fresh Start's missing end report.
func TestPauseCodexReadinessNoEndReportRecovery(t *testing.T) {
	// Serial: it uses the trail-wide refusal snapshot.
	e := newKillEnv(t)
	r := e.seedOnServer(t, readinessSpec(e), e.seedRow)
	writeReadinessMarker(t, prepareReadiness(t, r.killRow))
	c, _ := e.paneOnlyClient(t, "codex")
	if got, err := c.Get(r.ID); err != nil || got.State != "waiting" {
		t.Fatalf("ready=%+v %v", got, err)
	}
	e.pc.Set(r.AgentPID, procfix.Gone())
	if err := e.rec.KillSessionID(r.Socket, r.Session.ID); err != nil {
		t.Fatal(err)
	}
	got, err := c.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	assertLists(t, got, []string{r.ID}, nil)
	row := readinessRow(t, e, r.ID)
	if row.State != "missing" || row.SessionID != "" || row.JSONLPath != "" || row.EndReportedAtMillis != 0 {
		t.Fatalf("no-report exit=%+v", row)
	}
	before := e.snapshotResume(t, r)
	_, err = c.Resume(api.ResumeParams{InstanceID: r.ID})
	assertOneName(t, err, "ErrNoSessionId")
	e.assertResumeWroteNothing(t, before)
	e.rec.AfterCall(tmux.CallCreate, func(call tmuxfix.SocketCall, err error) {
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range e.rec.Sessions(call.Socket) {
			if s.Label.Token == call.Token {
				e.pc.Set(s.Panes[0].PID, procfix.Alive(apitest.LinuxProcStarttime))
			}
		}
	})
	if _, err := c.Spawn(api.SpawnParams{Agent: row.Agent, InstanceID: r.ID, ReuseFinished: true, CWD: r.CWD, NoPreTrust: true}); err != nil {
		t.Fatal(err)
	}
	fresh := readinessRow(t, e, r.ID)
	if fresh.Identity.Token == r.Token {
		t.Fatal("reuse retained old token")
	}
	dir, err := spawn.LaunchDirectory(e.storeID, fresh.Identity.Token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	assertReadiness(t, e.storeID, fresh.Identity.Token, "watched")
	writeReadinessMarker(t, filepath.Join(dir, "codex-log", "codex-tui.log"))
	if got, err := c.Get(r.ID); err != nil || got.State != "waiting" || got.SessionID != "" || got.JSONLPath != "" {
		t.Fatalf("fresh reuse=%+v %v", got, err)
	}
	e.assertNothingSent(t)
}

// b.e37: before First Input, readiness supplies no session or transcript.
// SessionEnd, when present, supplies both; delivered /exit and verified exit
// end the row even without it (b.ern).
func TestPauseCodexReadinessBeforeFirstInput(t *testing.T) {
	// Serial: it changes the pause wait's process-wide poll knobs.
	for _, reported := range []bool{true, false} {
		t.Run(fmt.Sprintf("end-report=%v", reported), func(t *testing.T) {
			e := newKillEnv(t)
			r := e.seedRow(t, readinessSpec(e))
			writeReadinessMarker(t, prepareReadiness(t, r))
			got, err := api.Get(e.reads(), api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
			if err != nil || got.State != "waiting" {
				t.Fatalf("readiness=%+v %v", got, err)
			}
			session, path := "", ""
			if reported {
				session = uuid.NewString()
				path = codexfix.TempRolloutPath(t, session, true)
				e.onceAfter(t, callEnterKey, "pre-input SessionEnd", func() (bool, string) {
					readinessHook(t, e, r, "SessionEnd", session, path)
					row := readinessRow(t, e, r.ID)
					if row.State != "waiting" || row.SessionID != session || row.JSONLPath != path || row.EndReportedAtMillis == 0 {
						t.Fatalf("SessionEnd before exit=%+v", row)
					}
					return true, ""
				})
			}
			slept := pauSleeps(t, time.Millisecond, false, func(n int) {
				if n == 1 {
					e.pc.Set(r.AgentPID, procfix.Gone())
				}
			})
			if _, err := e.pause(pauseParams(r)); err != nil {
				t.Fatal(err)
			}
			if len(*slept) != 1 {
				t.Fatalf("waits=%v; want one wait for process exit", *slept)
			}
			after := readinessRow(t, e, r.ID)
			if after.State != "ended" || (after.EndReportedAtMillis > 0) != reported || after.SessionID != session || after.JSONLPath != path || after.CodexStartup != nil {
				t.Fatalf("pre-input pause=%+v", after)
			}
			e.assertExitDeliveredTimes(t, r.Socket, r.Spawn.Identity.PaneID, codexClearPresses)
		})
	}
}

// pcxAssertNoCallEvent fails when a trail record after mark for id is a pause or send-keys call event.
func pcxAssertNoCallEvent(t *testing.T, mark int, id string) {
	t.Helper()
	for _, l := range readAPITrailLines(t)[mark:] {
		ev, _ := l["event"].(string)
		if l["instance_id"] == id && (strings.HasPrefix(ev, "ad.pause.") || ev == "ad.send_keys.called") {
			t.Errorf("trail record %s for %s; want no call event", ev, id)
		}
	}
}

// pcxAfterLastDisagree returns the trail position just past id's last ad.provenance.disagree record at or after
// mark (mark itself when there is none).
func pcxAfterLastDisagree(t *testing.T, mark int, id string) int {
	t.Helper()
	// b.ijd: pause bounds records at 50 ms; accepted records can reach disk later.
	drainTrail(t)
	after := mark
	for i, l := range readAPITrailLines(t)[mark:] {
		if l["instance_id"] == id && l["event"] == "ad.provenance.disagree" {
			after = mark + i + 1
		}
	}
	return after
}

// pcxSeedRequests seeds n open permission requests on id and returns their tokens in request-id order.
func pcxSeedRequests(t *testing.T, e *killEnv, id string, n int) []string {
	t.Helper()
	var tokens []string
	for range n {
		perm, err := apitest.SeedPermissionRequest(e.dbPath, id, "Bash")
		if err != nil {
			t.Fatalf("SeedPermissionRequest: %v", err)
		}
		tokens = append(tokens, perm.RequestToken)
	}
	return tokens
}

// TestPauseCodexExitedBeforePause: a Codex row in any live state whose agent has exited (its SessionEnd
// recorded, its process gone) is moved to ended before the state rules, the relay guard and every tmux call:
// success, zero tmux calls, no wait, SR-6.5's records and its requests closed denied ended. With no end
// report, busy Codex still ends after verified process exit (b.y7g); pending is
// ErrSpawnNotPausable, and a waiting row's keys find no session (ErrTmuxSendKeys).
func TestPauseCodexExitedBeforePause(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		state    string
		relay    bool
		requests int
		noReport string // the refusal with no end report
	}{
		{name: "pending", state: store.StatePending, noReport: "ErrSpawnNotPausable"},
		{name: "waiting", state: store.StateWaiting, noReport: "ErrTmuxSendKeys"},
		{name: "working", state: store.StateWorking},
		{name: "check_permission", state: store.StateCheckPermission},
		{name: "check_permission, relay on, an undecided relayed request", state: store.StateCheckPermission, relay: true,
			requests: 1},
	}
	for _, tc := range cases {
		for _, report := range []bool{true, false} {
			name := tc.name + "/no end report"
			if report {
				name = tc.name + "/end report"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				e := newKillEnv(t)
				spec := codexSpec(tc.state, agentGone, report)
				if tc.state == store.StatePending {
					spec = e.pendingSpec(pendingOurs, spec.Opts...)
					spec.Agent = agentGone
				}
				spec.RelayOn, spec.NoSession = tc.relay, tc.state == store.StateWaiting
				r := e.seedRow(t, spec)
				tokens := pcxSeedRequests(t, e, r.ID, tc.requests)
				before, mark := e.columns(t, r.ID), trailMark(t)

				// b.srk: signal pause's store calls must survive machine load.
				_, err := e.pauseWithin(context.Background(), kpBudget, pauseParams(r))

				if e.store.stateReads != 0 {
					t.Errorf("state reads = %d; want no wait", e.store.stateReads)
				}
				if !report && tc.noReport != "" {
					assertOneName(t, err, tc.noReport)
					e.assertNothingSent(t)
					e.assertRowUnchanged(t, r.ID, before)
					if e.store.endedTries != 0 {
						t.Errorf("moves to ended attempted = %d; want none without an end report", e.store.endedTries)
					}
					return
				}
				if err != nil {
					t.Fatalf("Pause: %v; want the row ended", err)
				}
				e.assertNoTmuxCall(t)
				pauAssertState(t, e, r.ID, store.StateEnded)
				assertMoveRecords(t, mark, r.ID, moveWant{source: "ad_recovery", prior: tc.state, now: store.StateEnded,
					denyReason: store.DecisionReasonEnded, reason: "proc_absent", tokens: tokens})
				pcxAssertNoCallEvent(t, mark, r.ID)
				for _, tok := range tokens {
					if pr, err := e.st.GetPermissionRequest(r.ID, tok); err != nil || pr.Decision != "deny" || pr.DecisionReason != store.DecisionReasonEnded {
						t.Errorf("request %s = %+v, %v; want denied ended", tok, pr, err)
					}
				}
			})
		}
	}
}

// TestPauseCodexPreCheckLostRace: a move that loses its race (the row is written between pause's read and
// the move) changes nothing and writes no record; pause goes on with a fresh read of the row, whose state
// rules judge it.
func TestPauseCodexPreCheckLostRace(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	spec := codexSpec(store.StatePending, agentGone, true)
	r := e.seedRow(t, spec)
	var mark int
	e.store.beforeEnded = func() {
		row, err := e.st.GetSpawn(r.ID)
		if err != nil {
			t.Errorf("GetSpawn: %v", err)
			return
		}
		if res, err := readStoreForTest(e.st).SetLivenessNoteIfSameLife(r.ID, row.Snapshot, "written between pause's read and the move"); err != nil || res != store.CondApplied {
			t.Errorf("versioned write = %v, %v; want applied", res, err)
		}
		mark = trailMark(t)
	}

	_, err := e.pause(pauseParams(r))

	assertOneName(t, err, "ErrSpawnNotPausable")
	if e.store.endedTries != 1 {
		t.Errorf("moves to ended attempted = %d; want 1", e.store.endedTries)
	}
	pauAssertState(t, e, r.ID, store.StatePending)
	assertNoTrailSince(t, mark, r.ID)
	e.assertNoTmuxCall(t)
}

// TestPauseCodexWait: after the keys, a Codex row's wait polls the row and moves it to ended once its
// process is proven gone with an end report, returning success with SR-6.5's records alone: at the first
// poll, at a later one after being alive, when the end report came from SessionEnds that name other sessions
// (Codex sends one per session held at /exit); a move that loses its race to a write is made again at the
// next poll, writing nothing the first time; an adoption write that fills in the row's server identity on
// the same launch during the wait does not make it another launch.
func TestPauseCodexWait(t *testing.T) {
	// Serial: it changes the pause wait's process-wide poll knobs (api.SetPauseTestKnobs).
	cases := []struct {
		name     string
		noServer bool // the row records no server identity (a lost create reply), as seeded
		prepare  func(t *testing.T, e *killEnv, r killRow, mark *int)
		atSleep  func(e *killEnv, r killRow, n int) // runs after the nth sleep of the wait (nil: none)
		sleeps   int                                // sleeps the wait made before it ended
		tries    int                                // moves to ended attempted
	}{
		{name: "gone with an end report at the first poll", prepare: func(t *testing.T, e *killEnv, r killRow, mark *int) {
			e.codexExitsAfterEnter(t, r, mark)
		}, tries: 1},
		{name: "alive for two polls, gone at the third", prepare: func(t *testing.T, e *killEnv, r killRow, mark *int) {
			e.onceAfter(t, callEnterKey, "Codex SessionEnd", func() (bool, string) {
				why := e.codexSessionEnds(t, r)
				*mark = trailMark(t)
				return why == "", why
			})
		}, atSleep: func(e *killEnv, r killRow, n int) {
			if n == 2 {
				e.pc.Set(r.AgentPID, procfix.Gone())
			}
		}, sleeps: 2, tries: 1},
		{name: "SessionEnds naming other sessions", prepare: func(t *testing.T, e *killEnv, r killRow, mark *int) {
			e.codexExitsAfterEnter(t, r, mark, "session-held-1", "session-held-2")
		}, tries: 1},
		{name: "the move loses its race at the first poll", prepare: func(t *testing.T, e *killEnv, r killRow, mark *int) {
			e.codexExitsAfterEnter(t, r, mark)
			e.store.beforeEnded = func() {
				row, err := e.st.GetSpawn(r.ID)
				if err != nil {
					t.Errorf("GetSpawn: %v", err)
					return
				}
				if res, err := readStoreForTest(e.st).SetLivenessNoteIfSameLife(r.ID, row.Snapshot, "written between the poll's read and the move"); err != nil || res != store.CondApplied {
					t.Errorf("versioned write = %v, %v; want applied", res, err)
				}
				*mark = trailMark(t)
			}
		}, sleeps: 1, tries: 2},
		// An adoption write (SR-3.6) fills in the identity on the SAME launch, as pause's own tmux phase or a
		// find-missing does: the launch is the token and life, so the row still ends.
		{name: "an adoption write fills in the identity during the wait", noServer: true, prepare: func(t *testing.T, e *killEnv, r killRow, mark *int) {
			e.onceAfter(t, callEnterKey, "adoption write and Codex exit", func() (bool, string) {
				row, err := e.st.GetSpawn(r.ID)
				if err != nil {
					return false, err.Error()
				}
				li := row.Identity
				li.ServerPID, li.ServerStart, li.ServerStarttime = killServerPID, killServerStart, apitest.LinuxProcStarttime
				if res, err := e.st.AdoptIdentityIfUnchanged(r.ID, row.Snapshot, li); err != nil || res != store.CondApplied {
					return false, fmt.Sprintf("adoption write = %v, %v", res, err)
				}
				e.codexExits(t, r, mark)
				return true, ""
			})
		}, tries: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			spec := codexSpec(store.StateWaiting, agentAlive, false)
			spec.NoServerIdentity = tc.noServer
			r := e.seedRow(t, spec)
			var mark int
			slept := pauSleeps(t, time.Millisecond, false, func(n int) {
				if tc.atSleep != nil {
					tc.atSleep(e, r, n)
				}
			})
			tc.prepare(t, e, r, &mark)

			_, err := e.pause(pauseParams(r))

			if err != nil {
				t.Fatalf("Pause: %v; want the row ended", err)
			}
			if len(*slept) != tc.sleeps {
				t.Errorf("sleeps = %d; want %d", len(*slept), tc.sleeps)
			}
			if e.store.endedTries != tc.tries {
				t.Errorf("moves to ended attempted = %d; want %d", e.store.endedTries, tc.tries)
			}
			e.assertExitDeliveredTimes(t, r.Socket, r.Spawn.Identity.PaneID, codexClearPresses)
			pauAssertState(t, e, r.ID, store.StateEnded)
			if tc.noServer {
				// Pause's own tmux phase adopted the missing identity and recorded it (ad.provenance.disagree,
				// written before the wait): not part of the move's records.
				mark = pcxAfterLastDisagree(t, mark, r.ID)
			}
			assertMoveRecords(t, mark, r.ID, moveWant{source: "ad_recovery", prior: store.StateWaiting, now: store.StateEnded,
				denyReason: store.DecisionReasonEnded, reason: "proc_absent"})
			pcxAssertNoCallEvent(t, 0, r.ID)
		})
	}
}

// TestPauseCodexWaitWithoutEndReport (b.ern): Codex can exit after pause's
// delivered /exit without running SessionEnd. Verified exit still ends the row.
func TestPauseCodexWaitWithoutEndReport(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
	tokens := pcxSeedRequests(t, e, r.ID, 1)
	e.setAfterCall(callEnterKey, procfix.Gone(), r.AgentPID)
	mark := trailMark(t)

	_, err := e.pauseWithin(context.Background(), 0, pauseParams(r))

	if err != nil {
		t.Fatalf("Pause: %v; want ended after delivered /exit and verified exit without SessionEnd", err)
	}
	e.assertExitDeliveredTimes(t, r.Socket, r.Spawn.Identity.PaneID, codexClearPresses)
	row, err := e.st.GetSpawn(r.ID)
	if err != nil || row.State != store.StateEnded || row.SessionID != r.Spawn.SessionID || row.EndReportedAtMillis != 0 {
		t.Fatalf("row = %+v, %v; want ended, retained session and no end report", row, err)
	}
	if value, confirmation := row.ProcessConfirmation(); value != store.ProcessExited || confirmation.Status != store.ConfirmationConfirmed {
		t.Errorf("process = %s, %+v; want confirmed exited", value, confirmation)
	}
	assertMoveRecords(t, mark, r.ID, moveWant{source: "ad_recovery", prior: store.StateWaiting, now: store.StateEnded,
		denyReason: store.DecisionReasonEnded, reason: "proc_absent", tokens: tokens})
	pcxAssertNoCallEvent(t, mark, r.ID)
}

// b.88n: recovery may observe the exit after Enter but before pause's next
// poll. Only its same-launch process-based missing mark permits completion.
func TestPauseCodexWaitRecoveryMissing(t *testing.T) {
	t.Parallel()
	for _, processMissing := range []bool{true, false} {
		t.Run(fmt.Sprintf("process_missing=%t", processMissing), func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
			tokens := pcxSeedRequests(t, e, r.ID, 1)
			var recovered store.Spawn
			mark := trailMark(t)
			e.onceAfter(t, callEnterKey, "Codex exit, then recovery before pause's poll", func() (bool, string) {
				// The sweep shares pause's recorder. Check each phase before clearing it.
				e.assertExitDeliveredTimes(t, r.Socket, r.Spawn.Identity.PaneID, codexClearPresses)
				e.rec.Reset()
				e.pc.Set(r.AgentPID, procfix.Gone())
				if processMissing {
					if _, err := runFindMissing(t, e.st, e.pc, fmSweep{tmux: e.rec, now: e.clock.Now}); err != nil {
						return false, "find-missing: " + err.Error()
					}
					assertReportLookupsOnly(t, e.rec, r.Socket)
					e.rec.Reset()
				} else {
					row, err := e.st.GetSpawn(r.ID)
					if err != nil {
						return false, err.Error()
					}
					// Even a recorded process exit cannot turn a tmux-based mark
					// into evidence that recovery ended this launch's process.
					exit := store.ProcessExit{PID: r.AgentPID, Start: row.Identity.PaneStarttime, AtMillis: e.clock.Now().UnixMilli()}
					if _, res, _, err := readStoreForTest(e.st).RecoveryWrites(row).MarkMissingIfSameLifeFrom(r.ID, row.Snapshot, store.EvidenceTmux, exit); err != nil || res != store.CondApplied {
						return false, fmt.Sprintf("tmux missing = %v, %v", res, err)
					}
				}
				var err error
				recovered, err = e.st.GetSpawn(r.ID)
				if err != nil || recovered.State != store.StateMissing {
					return false, fmt.Sprintf("recovery row = %+v, %v; want missing", recovered, err)
				}
				if processMissing {
					assertMoveRecords(t, mark, r.ID, moveWant{prior: store.StateWaiting, now: store.StateMissing,
						denyReason: store.DecisionReasonFindMissing, reason: "proc_absent", tokens: tokens})
				}
				drainTrail(t)
				mark = trailMark(t)
				return true, ""
			})

			_, err := e.pauseWithin(context.Background(), 0, pauseParams(r))

			e.assertNoTmuxCall(t)
			row, readErr := e.st.GetSpawn(r.ID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !processMissing {
				assertOneName(t, err, "ErrPauseTimeout")
				if !reflect.DeepEqual(row, recovered) {
					t.Errorf("non-process missing row changed: before %+v; after %+v", recovered, row)
				}
				drainTrail(t)
				assertNoTrailSince(t, mark, r.ID)
				return
			}
			if err != nil {
				t.Fatalf("Pause: %v; want ended after recovery observed the same launch's exit", err)
			}
			if row.State != store.StateEnded || row.SessionID != r.Spawn.SessionID || row.EndReportedAtMillis != 0 || row.RowVersion != recovered.RowVersion+1 {
				t.Fatalf("row = %+v; want ended, retained session, no end report and one version advance", row)
			}
			if value, confirmation := row.ProcessConfirmation(); value != store.ProcessExited || confirmation.Status != store.ConfirmationConfirmed {
				t.Errorf("process = %s, %+v; want confirmed exited", value, confirmation)
			}
			assertMoveRecords(t, mark, r.ID, moveWant{source: "ad_recovery", prior: store.StateMissing, now: store.StateEnded,
				denyReason: store.DecisionReasonEnded, reason: "proc_absent"})
			request, err := e.st.GetPermissionRequest(r.ID, tokens[0])
			if err != nil || request.Decision != "deny" || request.DecisionReason != store.DecisionReasonFindMissing || request.ClosedAt.IsZero() {
				t.Errorf("request = %+v, %v; want recovery's earlier deny and close retained", request, err)
			}
			pcxAssertNoCallEvent(t, mark, r.ID)
		})
	}
}

// A store without the optional report-free writer keeps the end-report
// requirement after delivered keys (b.ern).
func TestPauseCodexWaitWithoutExitWriter(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
	e.setAfterCall(callEnterKey, procfix.Gone(), r.AgentPID)
	// Keep input persistence while hiding the optional terminal writer.
	st := struct {
		api.PauseStore
		inputdelivery.Persistence
	}{e.store, e.store}

	err := joinWithin(t, e.pcxPause(st, 0, r))

	assertOneName(t, err, "ErrPauseTimeout")
	e.assertExitDeliveredTimes(t, r.Socket, r.Spawn.Identity.PaneID, codexClearPresses)
	pauAssertState(t, e, r.ID, store.StateWaiting)
	if e.store.endedTries != 0 {
		t.Errorf("moves to ended attempted = %d; want none without the optional writer", e.store.endedTries)
	}
}

// TestPauseCodexWaitDoesNotEnd: the wait's move needs a gone agent process and
// the launch pause sent its keys to. An agent alive or unjudgeable and a row on
// another launch are left (ErrPauseTimeout, no move attempted).
func TestPauseCodexWaitDoesNotEnd(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		do   func(t *testing.T, e *killEnv, r killRow)
		// otherLaunch: the row is no longer on the launch pause sent its keys to (its agent gone and holding an
		// end report, as the new launch's own would), so it is left in its new state.
		otherLaunch bool
	}{
		{name: "alive, end report", do: func(t *testing.T, e *killEnv, r killRow) {
			e.onceAfter(t, callEnterKey, "Codex SessionEnd", func() (bool, string) {
				why := e.codexSessionEnds(t, r)
				return why == "", why
			})
		}},
		{name: "unjudgeable, end report", do: func(t *testing.T, e *killEnv, r killRow) {
			e.onceAfter(t, callEnterKey, "Codex SessionEnd", func() (bool, string) {
				why := e.codexSessionEnds(t, r)
				e.pc.Set(r.AgentPID, procfix.Unreadable())
				return why == "", why
			})
		}},
		{name: "gone, end report, but the row is on another launch (a resume's new token)", do: func(t *testing.T, e *killEnv, r killRow) {
			e.onceAfter(t, callEnterKey, "new launch and Codex exit", func() (bool, string) {
				return e.codexOtherLaunch(t, r, false)
			})
		}, otherLaunch: true},
		{name: "gone, end report, but the row is on another launch (a reuse's new launch)", do: func(t *testing.T, e *killEnv, r killRow) {
			e.onceAfter(t, callEnterKey, "new launch and Codex exit", func() (bool, string) {
				return e.codexOtherLaunch(t, r, true)
			})
		}, otherLaunch: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
			tc.do(t, e, r)

			_, err := e.pauseWithin(context.Background(), 0, pauseParams(r))

			assertOneName(t, err, "ErrPauseTimeout")
			if e.store.endedTries != 0 {
				t.Errorf("moves to ended attempted = %d; want none", e.store.endedTries)
			}
			want := store.StateWaiting
			if tc.otherLaunch {
				want = store.StatePending
				if row, err := e.st.GetSpawn(r.ID); err != nil || row.Agent != store.AgentCodex || row.EndReportedAtMillis <= 0 ||
					(row.Identity.Token == r.Token && row.LifeNumber == r.Spawn.LifeNumber) {
					t.Errorf("row = %+v, %v; want a Codex row with an end report on another launch (token or life)", row, err)
				}
			}
			pauAssertState(t, e, r.ID, want)
		})
	}
}

// codexOtherLaunch moves r's row onto another launch while pause waits, as a resume (reuse false: a new token,
// the same life) or a reuse (reuse true: a new token and the next life) does after the row ended, and then makes
// the new launch's agent exit: the end report is recorded on it and its process is gone. Nothing but the launch
// (token, life) tells it from the launch pause sent its keys to. It reports whether every step applied.
func (e *killEnv) codexOtherLaunch(t *testing.T, r killRow, reuse bool) (bool, string) {
	t.Helper()
	if why := e.codexSessionEnds(t, r); why != "" {
		return false, "first SessionEnd: " + why
	}
	row, err := e.st.GetSpawn(r.ID)
	if err != nil {
		return false, err.Error()
	}
	if _, res, err := readStoreForTest(e.st).MarkEndedIfSameLife(r.ID, row.Snapshot); err != nil || res != store.CondApplied {
		return false, fmt.Sprintf("move to ended = %v, %v", res, err)
	}
	if row, err = e.st.GetSpawn(r.ID); err != nil {
		return false, err.Error()
	}
	var (
		res   store.CondResult
		moved int64
		token = newToken()
	)
	if reuse {
		fresh := store.Spawn{Agent: store.AgentCodex, StartedAt: e.clock.Now(), LaunchStartedAtMillis: e.clock.Now().UnixMilli(),
			RelayMode: "off", Identity: store.LaunchIdentity{Token: token, Socket: r.Socket}}
		examined, exists, readErr := e.st.ReadForReuse(r.ID)
		if readErr != nil || !exists {
			return false, fmt.Sprintf("ReadForReuse = %v, %v", exists, readErr)
		}
		res, _, moved, err = e.st.ResetForReuse(r.ID, examined.Snapshot, examined.Agent, fresh)
	} else {
		res, moved, err = e.st.MoveToPending(r.ID, row.Snapshot, e.clock.Now().UnixMilli(), token, r.Socket, "", store.LaunchOwner{})
	}
	if err != nil || res != store.CondApplied {
		return false, fmt.Sprintf("new launch write = %v, %v", res, err)
	}
	// The new launch's identity, as resume and reuse record it after the create: the gate of its agent's hooks.
	if res, err := e.st.RecordLaunchIdentity(r.ID, moved, token, r.Spawn.Identity); err != nil || res != store.CondApplied {
		return false, fmt.Sprintf("new launch's identity write = %v, %v", res, err)
	}
	if why := e.codexSessionEnds(t, r); why != "" {
		return false, "new launch's SessionEnd: " + why
	}
	e.pc.Set(r.AgentPID, procfix.Gone())
	return true, ""
}

// TestPauseCodexWaitStoreError: a store error from the wait's move is pause's error.
func TestPauseCodexWaitStoreError(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
	e.codexExitsAfterEnter(t, r, nil)
	e.store.failEndedMove(nil)

	_, err := e.pause(pauseParams(r))

	if !errors.Is(err, errInjectedStore) {
		t.Fatalf("Pause = %v; want the move's store error", err)
	}
	pauAssertState(t, e, r.ID, store.StateWaiting)
}

// pcxBoundedStore is a killStore with pause's first read
// (GetSpawnConnBounded, *store.Store's); fellBack closes at the first
// GetSpawn, which follows only that read's connection wait cut short.
type pcxBoundedStore struct {
	*killStore
	fellBack chan struct{}
	once     sync.Once
}

func newPcxBoundedStore(ks *killStore) *pcxBoundedStore {
	return &pcxBoundedStore{killStore: ks, fellBack: make(chan struct{})}
}

func (w *pcxBoundedStore) GetSpawnConnBounded(ctx context.Context, id string) (api.Spawn, bool, error) {
	return w.st.GetSpawnConnBounded(ctx, id)
}

func (w *pcxBoundedStore) GetSpawn(id string) (api.Spawn, error) {
	w.once.Do(func() { close(w.fellBack) })
	return w.killStore.GetSpawn(id)
}

// fellBackYet reports whether pause read the row through GetSpawn.
func (w *pcxBoundedStore) fellBackYet() bool {
	select {
	case <-w.fellBack:
		return true
	default:
		return false
	}
}

// pcxPause runs api.Pause on r over st with timeoutSeconds on its own
// goroutine, as e.pauseWithin does, its result on the returned channel.
func (e *killEnv) pcxPause(st api.PauseStore, timeoutSeconds int, r killRow) <-chan error {
	now := e.clock.Now()
	done := make(chan error, 1)
	go func() {
		_, err := api.Pause(context.Background(), st, e.rec, api.PauseEnv{
			Relay: api.RelayView{Procs: e.pc, Now: func() time.Time { return now }, Window: sendKeysWindow()},
		}, timeoutSeconds, pauseParams(r))
		done <- err
	}()
	return done
}

// TestPauseCodexFirstReadWaitsForStore (SR-9.2; repair sf2o-4 R3-1): an
// uncovered pause whose store connection another call holds past
// pause.timeout_seconds waits for it as before keyless pause: once released,
// it sends its exit keys and waits its own full timeout after them, to the
// same ErrPauseTimeout as without the contention. Pause's covered budget does
// not bound it.
func TestPauseCodexFirstReadWaitsForStore(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
	take, _, release := holdReadConnection(t, e.st, r.ID)
	if err := take(); err != nil {
		t.Fatal(err)
	}
	defer release()
	w := newPcxBoundedStore(e.store)

	done := e.pcxPause(w, 1, r)

	select {
	case <-w.fellBack:
	case err := <-done:
		t.Fatalf("Pause = %v with the store's connection held; want it to wait for the connection as before", err)
	case <-time.After(30 * time.Second):
		release()
		joinWithin(t, done)
		t.Fatal("pause's first read's connection wait was not cut short within 30 s")
	}
	e.assertNothingSent(t)
	released := time.Now()
	release()
	err := joinWithin(t, done)

	if waited := time.Since(released); waited < time.Second {
		t.Errorf("pause returned %v after the release; want its own full 1 s wait after the keys", waited)
	}
	assertPauseInspectionDetails(t, err, store.StateWaiting)
	e.assertExitDeliveredTimes(t, r.Socket, r.Spawn.Identity.PaneID, codexClearPresses)
	pauAssertState(t, e, r.ID, store.StateWaiting)
}

// pcxLockedStore reopens e's store with busy timeout busy, alone on its file
// so sqlitelockfix.HoldExclusive can take it: e.st is closed, and the new
// store's own connection is dropped (store.ObserveSQLiteForTest), so its next
// read opens one, whose setup reads the store and so waits for a lock first,
// as a GetSpawn on a new connection does. started closes at the first
// statement any read runs on it.
func pcxLockedStore(t *testing.T, e *killEnv, busy time.Duration) (ps *store.Store, started <-chan struct{}) {
	t.Helper()
	ps, err := store.OpenWithBusyTimeout(e.dbPath, int(busy.Milliseconds()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ps.Close() })
	first := make(chan struct{})
	var once sync.Once
	stop, err := store.ObserveSQLiteForTest(ps, func(d driver.Driver) driver.Driver {
		return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(context.Context, string) error {
			once.Do(func() { close(first) })
			return nil
		}})
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := stop(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := e.st.Close(); err != nil {
		t.Fatal(err)
	}
	return ps, first
}

// TestPauseCodexFirstReadLockWait (SR-9.2; repair sf2o-5 R4-1): an uncovered
// pause's first read waits for a SQLite lock as GetSpawn does, once: pause's
// budget bounds only its wait for the store's connection. With a lock held
// past the store's 2 s busy timeout (past the 1 s pause budget too), pause
// fails after that one timeout, under two, with GetSpawn's own error under
// the same lock, never ErrStoreBusy, with no fallback read, and sends no
// keys. With the lock released while the read runs, pause sends its exit keys
// and waits its own full timeout after them, to the same ErrPauseTimeout as
// without the lock.
func TestPauseCodexFirstReadLockWait(t *testing.T) {
	t.Parallel()
	t.Run("held past the busy timeout", func(t *testing.T) {
		t.Parallel()
		const busy = 2 * time.Second
		e := newKillEnv(t)
		r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
		ps, _ := pcxLockedStore(t, e, busy)
		release := sqlitelockfix.HoldExclusive(t, e.dbPath)
		w := newPcxBoundedStore(&killStore{st: ps})
		start := time.Now()

		done := e.pcxPause(w, 1, r)

		var err error
		select {
		case err = <-done:
		case <-time.After(30 * time.Second):
			release()
			joinWithin(t, done)
			t.Fatal("pause did not return within 30 s under the lock")
		}
		elapsed := time.Since(start)
		fellBack := w.fellBackYet()
		_, legacy := ps.GetSpawn(r.ID)
		if legacy == nil || !strings.Contains(legacy.Error(), "database is locked") {
			t.Fatalf("GetSpawn under the lock = %v; want SQLite's busy error", legacy)
		}
		if err == nil || err.Error() != legacy.Error() || errors.Is(err, store.ErrStoreBusy) {
			t.Errorf("Pause = %v; want GetSpawn's own error under the lock, %v", err, legacy)
		}
		if fellBack {
			t.Error("pause read the row again through GetSpawn; want its one read, one busy timeout")
		}
		if elapsed < busy*3/4 || elapsed >= 2*busy {
			t.Errorf("pause failed after %v; want about one %v busy timeout: not cut by its 1 s budget, not two", elapsed, busy)
		}
		e.assertNothingSent(t)
	})
	t.Run("released within the busy timeout", func(t *testing.T) {
		t.Parallel()
		e := newKillEnv(t)
		r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
		ps, started := pcxLockedStore(t, e, 10*time.Second)
		release := sqlitelockfix.HoldExclusive(t, e.dbPath)
		w := newPcxBoundedStore(&killStore{st: ps})

		done := e.pcxPause(w, 1, r)

		select {
		case <-started:
		case err := <-done:
			t.Fatalf("Pause = %v before its first read ran; want it to read under the lock", err)
		case <-time.After(30 * time.Second):
			release()
			joinWithin(t, done)
			t.Fatal("pause's first read did not start within 30 s")
		}
		e.assertNothingSent(t)
		released := time.Now()
		release()
		err := joinWithin(t, done)

		if waited := time.Since(released); waited < time.Second {
			t.Errorf("pause returned %v after the release; want its own full 1 s wait after the keys", waited)
		}
		assertPauseInspectionDetails(t, err, store.StateWaiting)
		e.assertExitDeliveredTimes(t, r.Socket, r.Spawn.Identity.PaneID, codexClearPresses)
		if state, err := ps.GetSpawnState(r.ID); err != nil || state != store.StateWaiting {
			t.Errorf("row %s state = %q (%v); want %q", r.ID, state, err, store.StateWaiting)
		}
	})
}

// TestPauseClaudeRowNeverMoved: pause writes no state of a non-Codex row, even with its process gone and an end
// report column set: state refusal and dead-pane admission both leave it untouched. On a Cursor row: a covered
// Claude row's pause is keyless (pause_keyless_test.go), before the Codex end check.
func TestPauseClaudeRowNeverMoved(t *testing.T) {
	t.Parallel()
	for _, rowAgent := range []string{"cursor"} {
		t.Run(rowAgent, func(t *testing.T) {
			withReport := apitest.WithEndReportedAt(codexEndReport)
			cases := []struct {
				name  string
				state string
				want  string
			}{
				{name: "working", state: store.StateWorking, want: "ErrSpawnNotPausable"},
				{name: "waiting, dead pane refuses input", state: store.StateWaiting, want: "ErrInternal"},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					e := newKillEnv(t)
					e.rowAgent = rowAgent
					r := e.seedRow(t, killRowSpec{State: tc.state, Agent: agentGone, Opts: []apitest.SpawnOption{withReport}})
					mark := trailMark(t)

					_, err := e.pauseWithin(context.Background(), 0, pauseParams(r))

					assertOneName(t, err, tc.want)
					e.assertNothingSent(t)
					if e.store.endedTries != 0 {
						t.Errorf("moves to ended attempted = %d; want none for a non-Codex row", e.store.endedTries)
					}
					pauAssertState(t, e, r.ID, tc.state)
					ptrAssertOnlyDisagrees(t, mark, r.ID, true)
				})
			}
		})
	}

}

// TestPauseLineClear (RN-19): pause clears the input line with C-u before typing /exit, 127 presses in one
// call on a Codex row (never C-c, which quits an empty Codex), then types /exit and presses Enter; the agent
// gets /exit alone, after a draft was left typed. A covered Claude row's pause is keyless (pause_keyless_test.go).
func TestPauseLineClear(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		spec    killRowSpec
		exits   func(t *testing.T, e *killEnv, r killRow)
		presses int
	}{
		{name: "codex", spec: codexSpec(store.StateWaiting, agentAlive, false), presses: codexClearPresses,
			exits: func(t *testing.T, e *killEnv, r killRow) { e.codexExits(t, r, nil) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedRow(t, tc.spec)
			in := watchPaneInput(e, r.Spawn.Identity.PaneID, false)
			in.box = "a draft left typed"
			in.onSubmit = func(line string) {
				if line == exitText {
					tc.exits(t, e, r)
				}
			}

			if _, err := e.pause(pauseParams(r)); err != nil {
				t.Fatalf("Pause: %v; want the row ended (agent got %q, %q left typed)", err, in.submitted, in.box)
			}

			e.assertExitDeliveredTimes(t, r.Socket, r.Spawn.Identity.PaneID, tc.presses)
			in.assertSubmittedOnce(t, exitText)
			for _, c := range e.rec.SocketCalls() {
				if c.Key != "" && c.Key != paneClearKey && c.Key != "Enter" {
					t.Errorf("key send %q; want only %s and the final Enter", c.Key, paneClearKey)
				}
			}
			pauAssertState(t, e, r.ID, store.StateEnded)
		})
	}
}
