package api_test

// spawn_reuse_restore_test.go covers reuse's restore after a failed launch
// (SR-10.4, SR-8.7, SR-5.8, SR-22.9; AC-REUSE-07, 17, 23, AC-HOOK-02): the
// pre-reuse row restored byte for byte after every non-timeout failure, a
// competing write or a delete standing, hooks on the reset row ignored, a
// failing restore leaving it pending, and one ad.spawn.reuse_restored each.
// A parent deleted meanwhile is the store's (TestReuseRestoreApplied).

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/adminapi"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

func TestPaneOnlyLaunchFailureFiles(t *testing.T) {
	// Serial: each case owns HOME for its per-launch files.
	for _, agent := range []string{"droid", "codex"} {
		for _, reuse := range []bool{false, true} {
			for _, tc := range []struct {
				name   string
				script tmuxfix.Script
				want   error
				retain bool
			}{
				{"unavailable", tmuxfix.Script{Failure: tmux.FailUnavailable}, api.ErrTmuxNotAvailable, false},
				{"no server", tmuxfix.Script{Failure: tmux.FailNoServer}, api.ErrTmuxSessionCreate, false},
				{"duplicate without holder", tmuxfix.Script{Failure: tmux.FailDuplicate}, api.ErrTmuxSessionCreate, false},
				{"held name", tmuxfix.Script{Failure: tmux.FailDuplicate}, api.ErrTmuxSessionConflict, false},
				{"lost reply", tmuxfix.Script{Failure: tmux.FailUnrecognized, Applied: true}, nil, true},
				{"timeout", tmuxfix.Script{Failure: tmux.FailTimeout, Applied: true}, api.ErrTmuxUnresponsive, true},
				{"unparseable reply", tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1, HadStdout: true, Applied: true}, api.ErrTmuxUnresponsive, true},
				{"unlabelled ended", tmuxfix.Script{Failure: tmux.FailLabel}, api.ErrTmuxSessionCreate, true},
				{"unlabelled kill failed", tmuxfix.Script{Failure: tmux.FailLabel}, api.ErrTmuxSessionCreate, true},
			} {
				name := agent + "/spawn/" + tc.name
				if reuse {
					name = agent + "/reuse/" + tc.name
				}
				t.Run(name, func(t *testing.T) {
					t.Setenv("HOME", t.TempDir())
					e := newReuseEnv(t)
					c, logs := e.paneOnlyClient(t, agent)
					p := api.SpawnParams{Agent: agent, InstanceID: "files-" + uuid.NewString()[:8], CWD: t.TempDir(), AgentArgs: []string{"--model", "model"}}
					oldPath := ""
					if reuse {
						r := e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour, Bare: true, Opts: agentRowOpts(agent)})
						p = reuseParams(t, r, reuseRequest{Args: p.AgentArgs})
						p.Agent = agent
						p.Delivery = ordinaryDelivery(p.Agent)
						oldPath = seedLaneResources(t, agent, e.storeID, r.Token)
					}
					e.rec.Script(tmuxfix.AnySocket, tc.script, tmux.CallCreate)
					e.rec.AfterCall(tmux.CallCreate, func(call tmuxfix.SocketCall, _ error) {
						path := filepath.Join(os.Getenv("HOME"), ".config", "agent-director", "launch", e.storeID, call.Token, laneResourceName(agent))
						if agent == "codex" {
							assertReadiness(t, e.storeID, call.Token, "watched")
						}
						seedLaneContents(t, agent, path)
						if tc.name == "held name" {
							e.seedHolder(t, killRow{ID: p.InstanceID, Name: call.Target, Socket: call.Socket, StoreID: e.storeID}, holderForeign)
						}
					})
					if tc.script.Failure == tmux.FailLabel {
						e.rec.Script(tmuxfix.AnySocket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, tmux.CallSetLabel)
					}
					if tc.name == "unlabelled kill failed" {
						e.rec.Script(tmuxfix.AnySocket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, tmux.CallKillSession)
					}
					_, err := c.Spawn(p)
					if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
						t.Fatalf("Spawn=%v; want %v", err, tc.want)
					}
					calls := e.rec.SocketCallsOf(tmux.CallCreate)
					if len(calls) != 1 {
						t.Fatalf("creates=%+v", calls)
					}
					path := filepath.Join(os.Getenv("HOME"), ".config", "agent-director", "launch", e.storeID, calls[0].Token, laneResourceName(agent))
					assertLaneResources(t, agent, path, tc.retain)
					if oldPath != "" {
						assertLaneResources(t, agent, oldPath, false)
					}
					if reuse && tc.want != nil && tc.want != api.ErrTmuxUnresponsive {
						if row := e.columns(t, p.InstanceID); row.State != store.StateEnded || row.LaunchToken == calls[0].Token {
							t.Fatalf("failed reuse not restored: %+v", row)
						}
						if tc.retain && (!strings.Contains(logs.String(), "launch_token=\""+calls[0].Token+"\"") || !strings.Contains(logs.String(), "store_id=\""+e.storeID+"\"") || !strings.Contains(logs.String(), "row_state=\"ended\"")) {
							t.Fatalf("unreachable retained-token diagnostic=%q", logs.String())
						}
					}
					if strings.Contains(logs.String(), "private retained content") {
						t.Fatal("cleanup diagnostic leaked log content")
					}
				})
			}
		}
	}
}

// F1: fresh reuse remains successful after a lost-reply publication error,
// retaining its new candidate, covered by its own provider (Claude, Task
// 2o.iz), until a guarded adoption.
func TestSpawnReuseLostReplyPublicationPreservesSuccess(t *testing.T) {
	t.Parallel()
	e := newReuseEnv(t)
	r := e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour})
	prior := seedBusyCoveredConversation(t, e.dbPath, r.ID)
	rs := &hookedReuseStore{st: e.st}
	rs.failPublication(nil)
	e.rec.Script(tmuxfix.AnySocket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 0, Applied: true}, tmux.CallCreate)

	result, logs, err := e.reuseWith(t, rs, reuseParams(t, r, reuseRequest{NoPreTrust: true}))

	if err != nil || result.InstanceID != r.ID || result.PreTrust != "skipped" {
		t.Fatalf("lost-reply reuse=%+v,%v; want baseline instance_id/pre_trust success", result, err)
	}
	if !strings.Contains(logs, "WARN") || !strings.Contains(logs, r.ID) || !strings.Contains(logs, errInjectedStore.Error()) {
		t.Fatalf("publication store error was not warned: %q", logs)
	}
	assertBusyProjection(t, e.dbPath, r.ID, prior)
	assertBusyLaunchPhase(t, e.dbPath, r.ID, "reuse", "uncertain", store.BusySendCovered)
	facts := busyFacts(t, e.dbPath, r.ID)
	if len(facts.Conversations) != 2 || len(facts.Launches) != 2 {
		t.Fatalf("fresh-reuse core=%+v", facts)
	}
	for _, c := range facts.Conversations {
		if c.ID != prior.Binding && (c.Publication != "candidate" || c.Coverage != string(store.BusySendCovered)) {
			t.Fatalf("fresh reuse candidate = %+v; want a candidate covered by its provider", c)
		}
	}
	cols := e.columns(t, r.ID)
	if cols.State != store.StatePending || cols.LaunchOwnerPID != nil || cols.LaunchOwnerStarttime != nil || cols.LaunchOwnerPIDNS != nil || cols.TurnStarts != int64(0) {
		t.Fatalf("reuse restored prior state or retained owner/counter: %+v", cols)
	}
	if rs.restores != 0 || rs.publications != 1 || !reflect.DeepEqual(callKinds(e.rec), []tmux.Call{tmux.CallLookup, tmux.CallCreate}) {
		t.Fatalf("restores=%d, publications=%d, calls=%v; want no restore/recreate", rs.restores, rs.publications, callKinds(e.rec))
	}
	create := e.rec.SocketCallsOf(tmux.CallCreate)[0]
	created := rplSessionNamed(t, e.rec, r.Socket, r.Name)
	if created.Label != tmuxfix.Valid(create.Token, r.ID, e.storeID) || created.Panes[0].AdPane != create.Token {
		t.Fatal("lost-reply success lost the created session")
	}
	row, err := e.st.GetSpawn(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := e.rec.Server(r.Socket)
	identity := store.LaunchIdentity{Token: create.Token, Socket: r.Socket,
		ServerPID: srv.PID, ServerStart: srv.Start, ServerStarttime: apitest.LinuxProcStarttime,
		PaneID: created.Panes[0].ID, PanePID: created.Panes[0].PID, PaneStarttime: apitest.LinuxProcStarttime}
	if res, _, err := readStoreForTest(e.st).AdoptIdentityIfSameLife(r.ID, row.Snapshot, identity); err != nil || res != store.CondApplied {
		t.Fatalf("later guarded adoption=%v,%v", res, err)
	}
	assertBusyLaunchPhase(t, e.dbPath, r.ID, "reuse", "current", store.BusySendCovered)
	if published := busyFacts(t, e.dbPath, r.ID); published.Binding == prior.Binding || published.Coverage != store.BusySendCovered {
		t.Fatalf("reuse adoption did not publish its fresh covered conversation: %+v", published)
	}
	if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 1 || rs.restores != 0 {
		t.Fatal("adoption restored or duplicated the running launch")
	}
}

// TestSpawnReusePendingAdmissionBinding (SR-6.3; M1 NoStalePublication): a
// Message admitted while a covered row's reuse is creating its launch binds
// to the published conversation and its Agent Defaults (its caller UUID alone
// confirms it by the published default, which the fresh conversation lacks).
// A failed or uncertain creation keeps it Held there beside the candidate's
// record, its Launch covered as Claude's; a published reuse retires the old
// conversation, finalizing it not_started conversation_replaced, and
// publishes the fresh conversation's own provider and defaults. A covered
// deletion that overtakes the reuse
// finalizes it record_deleted, and the failed creation's restore brings
// neither the row nor its custody back.
func TestSpawnReusePendingAdmissionBinding(t *testing.T) {
	t.Parallel()
	failed := &tmuxfix.Script{Failure: tmux.FailNoServer, ExitStatus: 1, Times: 1}
	for _, tc := range []struct {
		name     string
		create   *tmuxfix.Script // the create's failure; nil succeeds
		overtake bool            // a covered deletion runs as the create returns
		want     error           // the reuse's error
		phase    string          // the reuse Launch's phase after ("" with the row gone)
		result   string          // the Message after: its Held wait, or its not_started reason
	}{
		{name: "failed creation", create: failed, want: tmux.ErrTmuxSessionCreate, phase: "failed", result: "launch_ended"},
		{name: "uncertain creation", create: &tmuxfix.Script{Failure: tmux.FailTimeout, Applied: true, Times: 1},
			want: api.ErrTmuxUnresponsive, phase: "uncertain", result: "agent_starting"},
		{name: "published", phase: "current", result: "conversation_replaced"},
		{name: "overtaken by a covered deletion", create: failed, overtake: true, want: tmux.ErrTmuxSessionCreate, result: "record_deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			c, _ := e.client(t)
			r := e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour, Bare: true})
			seedBusyCovered(t, e, r.ID)
			if err := apitest.SeedBusySendDefaults(e.dbPath, r.ID, store.BusySendAgentDefaults{SendMode: store.BusySendWaitTurn, Confirmed: true}); err != nil {
				t.Fatal(err)
			}
			prior := busyFacts(t, e.dbPath, r.ID)
			if tc.create != nil {
				e.rec.Script(r.Socket, *tc.create, tmux.CallCreate)
			}
			adviceOnceAfter(e.rec, tmux.CallCreate, func() {
				busyAdmit(t, c, api.SendKeysParams{InstanceID: r.ID, Text: "while reusing", CallerUUID: ptr(busyCaller), DeliveryRequestID: "ru-1"})
				if m := busyFacts(t, e.dbPath, r.ID).Messages; len(m) != 1 || m[0].Conversation != prior.Binding || !m[0].Confirmed {
					t.Errorf("Messages admitted while pending = %+v; want one, confirmed, in conversation %s", m, prior.Binding)
				}
				if tc.overtake {
					if res, err := adminapi.Delete(c, []string{r.ID}); err != nil || res.Results[r.ID] != "ok" {
						t.Errorf("overtaking delete = %v, %v; want ok", res.Results, err)
					}
				}
			})

			_, _, err := e.reuse(t, reuseParams(t, r, reuseRequest{}))

			if !errors.Is(err, tc.want) {
				t.Fatalf("reuse = %v; want %v", err, tc.want)
			}
			got := lcLookup(t, c, "ru-1")
			switch tc.phase {
			case "":
				assertRowGone(t, e, r.ID)
			case "current":
				facts := busyFacts(t, e.dbPath, r.ID)
				for _, conv := range facts.Conversations {
					if conv.ID == prior.Binding && (conv.Publication != "retired" || conv.RetiredReason.String != "conversation_replaced") ||
						conv.ID == facts.Binding && (conv.Provider != "claude" || conv.Defaults != store.BusySendOutOfBoxDefaults) {
						t.Errorf("conversation %+v after the published reuse; want the old one retired, the fresh one with its own defaults", conv)
					}
				}
				assertBusyLaunchPhase(t, e.dbPath, r.ID, "reuse", tc.phase, store.BusySendCovered)
			default:
				assertBusyProjection(t, e.dbPath, r.ID, prior)
				assertBusyLaunchPhase(t, e.dbPath, r.ID, "reuse", tc.phase, store.BusySendCovered)
				if got.Class != "held" || got.Final || got.Wait == nil || got.Wait.Reason != tc.result {
					t.Errorf("ru-1 = %+v; want Held waiting %s", got, tc.result)
				}
				return
			}
			if want := lcNotStarted(r.ID, "ru-1", tc.result); !reflect.DeepEqual(got, want) {
				t.Errorf("ru-1 = %+v; want %+v", got, want)
			}
		})
	}
}

// rrHistory reads id's history over every life.
func rrHistory(t *testing.T, e *killEnv, id string) []apitest.HistoryEntry {
	t.Helper()
	h, err := apitest.ReadSessionHistoryAllLives(e.dbPath, id)
	if err != nil {
		t.Fatalf("ReadSessionHistoryAllLives(%s): %v", id, err)
	}
	return h
}

// rrAssertRestored fails unless r's row is want, its history before plus the
// reset's archive, no permission request, and one applied reuse_restored
// after reused names launchErr.
func rrAssertRestored(t *testing.T, e *killEnv, r reuseRow, want apitest.SpawnColumns, before []apitest.HistoryEntry, launchErr string) {
	t.Helper()
	if got := e.columns(t, r.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("row %s =\n  %+v\nwant the pre-reuse row restored\n  %+v", r.ID, got, want)
	}
	path, _ := want.JSONLPath.(string)
	var archived []apitest.HistoryEntry
	rest := slices.DeleteFunc(rrHistory(t, e, r.ID), func(h apitest.HistoryEntry) bool {
		if h.SessionID == r.Spawn.SessionID {
			archived = append(archived, h)
			return true
		}
		return false
	})
	if len(archived) != 1 || archived[0].LifeNumber != reuseLife || archived[0].JSONLPath.String != path ||
		!reflect.DeepEqual(rest, before) {
		t.Errorf("history: archived %+v, others %+v; want one entry of %s at life %d (%q), others unchanged %+v",
			archived, rest, r.Spawn.SessionID, reuseLife, path, before)
	}
	if perms, err := e.st.PermissionRequestsForSpawn(r.ID); err != nil || len(perms) != 0 {
		t.Errorf("permission requests = %+v (%v); want the reset's deletion kept", perms, err)
	}
	got := rlfGet(t, e, r.ID)
	var prior []getWantPrior
	for _, h := range r.History {
		if h.Life == reuseLife {
			prior = append(prior, getWantPrior{id: h.SessionID, path: h.JSONLPath})
		}
	}
	rlfAssertListed(t, got, got.TranscriptStatus, prior...)
	assertReuseRequestsDeleted(t, e, r)
	rutAssertRestored(t, 0, r.ID, true, launchErr, "")
	rutAssertOrder(t, 0, r.ID, rutReused, rutRestored)
}

// A failed reuse makes the previously published Notes visible again.
func TestSpawnReuseNotesRestore(t *testing.T) {
	// Serial: it owns HOME and checks every newly appended trail record.
	home := withTempHome(t)
	e := newReuseEnv(t)
	r := e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour, Opts: []apitest.SpawnOption{apitest.WithNotes(notesPrivacyMarker + " prior")}})
	c, _ := e.client(t)
	assertSpawnNotes(t, c, r.ID, notesPrivacyMarker+" prior")
	w := &hookedReuseStore{st: e.st}
	var resetNotes *string
	w.afterReset(func() {
		row, err := c.Get(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		resetNotes = row.Notes
	})
	e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailNoServer, ExitStatus: 1, Times: 1}, tmux.CallCreate)
	mark := trailMark(t)
	_, logs, err := e.reuseWith(t, w, reuseParams(t, r, reuseRequest{Notes: notesPrivacyMarker + " replacement"}))
	assertLaunchSentinel(t, err, tmux.ErrTmuxSessionCreate)
	if resetNotes == nil || *resetNotes != notesPrivacyMarker+" replacement" {
		t.Errorf("reset never exposed replacement Notes: %v", resetNotes)
	}
	row := assertSpawnNotes(t, c, r.ID, notesPrivacyMarker+" prior")
	if row.State != store.StateEnded || len(ptRecords(t, mark, rutRestored, r.ID)) != 1 {
		t.Fatal("failed reuse did not restore the previous row with an event")
	}
	assertNotesPrivate(t, e.rec, []string{adConfigDir(home), r.Trust.dir}, mark, logs, err.Error())
}

// TestSpawnReuseRestoreAfterEachLaunchFailure (AC-REUSE-07, AC-REUSE-23): each non-timeout launch failure,
// on an ended and a missing row, returns its error with the restore's sentence and restores the row byte for
// byte, so get and resume see the pre-reuse life as before; a second reuse launches.
func TestSpawnReuseRestoreAfterEachLaunchFailure(t *testing.T) {
	t.Parallel()
	lookup, create, label, kill := tmux.CallLookup, tmux.CallCreate, tmux.CallSetLabel, tmux.CallKillSession
	createFailed := func(*killEnv, reuseRow) apitest.DescCase {
		return apitest.DescSessionCreateFailed(apitest.SessionCreateFailed{})
	}
	failWith := func(f tmux.Failure) func(*killEnv, reuseRow) {
		return func(e *killEnv, r reuseRow) {
			e.rec.Script(r.Socket, tmuxfix.Script{Failure: f, ExitStatus: 1, Times: 1}, tmux.CallCreate)
		}
	}
	triggers := []struct {
		name     string
		arrange  func(e *killEnv, r reuseRow)
		want     error
		wantName string
		calls    []tmux.Call
		desc     func(e *killEnv, r reuseRow) apitest.DescCase
	}{
		{"recognised create failure", failWith(tmux.FailNoServer), tmux.ErrTmuxSessionCreate, "ErrTmuxSessionCreate",
			[]tmux.Call{lookup, create}, createFailed},
		// SR-10.4: a bad cwd or a missing shell is an unrecognised, non-duplicate reply with no output.
		{"bad cwd or missing shell", failWith(tmux.FailUnrecognized), tmux.ErrTmuxSessionCreate, "ErrTmuxSessionCreate",
			[]tmux.Call{lookup, create}, createFailed},
		{"tmux binary missing", failWith(tmux.FailUnavailable), tmux.ErrTmuxNotAvailable, "ErrTmuxNotAvailable",
			[]tmux.Call{lookup, create}, func(*killEnv, reuseRow) apitest.DescCase { return apitest.DescTmuxNotRun() }},
		{"socket permission denied", failWith(tmux.FailSocketDenied), tmux.ErrTmuxNotAvailable, "ErrTmuxNotAvailable",
			[]tmux.Call{lookup, create}, func(_ *killEnv, r reuseRow) apitest.DescCase { return apitest.DescSocketPermission(r.Socket) }},
		{"unlabelled session killed after both label attempts", func(e *killEnv, r reuseRow) {
			e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailLabel, Times: 1}, create).
				Script(r.Socket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1, Times: 1}, label)
		}, tmux.ErrTmuxSessionCreate, "ErrTmuxSessionCreate", []tmux.Call{lookup, create, label, kill},
			func(e *killEnv, r reuseRow) apitest.DescCase {
				return apitest.DescUnlabelledSession(apitest.UnlabelledSession{Name: r.Name,
					SessionID: e.rec.SocketCallsOf(label)[0].Target, Ended: true})
			}},
	}
	for _, tr := range triggers {
		for _, prior := range []string{store.StateEnded, store.StateMissing} {
			for _, rowAgent := range []string{"claude", "codex", "cursor"} {
				t.Run(tr.name+"/"+prior+"/"+rowAgent+" row", func(t *testing.T) {
					t.Parallel()
					e := newKillEnv(t)
					// The old life opted out of pre-trust and the call does not: the restore brings 1 back. A missing
					// row's NULL ended_at is restored as the failure time, read from the Client clock. The call launches
					// Claude, so a codex row's agent column and its subagent_tracking 0 are the ones the reset moved and the restore brings back.
					// The old life's idle_screen override (90) comes back over the call's (30), on every agent's row.
					spec := reuseRowSpec{State: prior, Age: time.Hour, NoPreTrust: true,
						Opts: append(agentRowOpts(rowAgent), apitest.WithIdleScreenTimeout(int64(90)), apitest.WithTurnStarts(8))}
					if prior == store.StateMissing {
						spec.EndedAt = endedNull
					}
					r := e.seedReusable(t, agentGone, spec)
					priorBusy := seedBusyCoveredConversation(t, e.dbPath, r.ID)
					tr.arrange(e, r)
					before, hist := e.columns(t, r.ID), rrHistory(t, e, r.ID)
					var launching any // the override while the reuse launched
					e.rec.AfterCall(tmux.CallCreate, func(tmuxfix.SocketCall, error) {
						if launching == nil {
							launching = e.columns(t, r.ID).IdleScreenTimeoutSeconds
						}
					})

					_, _, err := e.reuse(t, reuseParams(t, r, reuseRequest{Timeout: 30}))
					if launching != int64(30) {
						t.Errorf("override while launching = %v; want the call's 30", launching)
					}
					assertBusyProjection(t, e.dbPath, r.ID, priorBusy)
					// The reuse launches Claude, a covered agent (Task 2o.iz).
					assertBusyLaunchPhase(t, e.dbPath, r.ID, "reuse", "failed", store.BusySendCovered)
					assertLaunchSentinel(t, err, tr.want)
					c := rlOneCreate(t, e, r.Socket, tr.calls...)
					restore := apitest.ResumeRestore{Outcome: apitest.RestoreApplied, PriorState: prior, Launch: apitest.LaunchReuse}
					apitest.AssertDescription(t, err.Error(), tr.desc(e, r).AfterResumeRestore(restore), c.Token, e.storeID, r.Token)
					want := before // every column restored but the launch start, cleared, two versions on (reset, restore)
					want.LaunchStartedAt, want.RowVersion = nil, before.RowVersion.(int64)+2
					if spec.EndedAt == endedNull {
						want.EndedAt = e.clock.Now().UTC().Format(time.DateTime) // the clock when the restore ran
					}
					rrAssertRestored(t, e, r, want, hist, tr.wantName)
					for _, s := range e.rec.Sessions(r.Socket) {
						if s.Name == storedFormOf(c.Target) {
							t.Errorf("session %+v left under the requested name; want none", s)
						}
					}

					// AC-REUSE-07: with the cause gone, an immediate second reuse launches.
					if _, _, err := e.reuse(t, reuseParams(t, r, reuseRequest{})); err != nil {
						t.Fatalf("second reuse: %v", err)
					}
					assertBusyLaunchPhase(t, e.dbPath, r.ID, "reuse", "current", store.BusySendCovered)
					if facts := busyFacts(t, e.dbPath, r.ID); facts.Binding == priorBusy.Binding || facts.Coverage != store.BusySendCovered {
						t.Fatal("successful retry inherited old conversation")
					}
					if cols := e.columns(t, r.ID); cols.TurnStarts != int64(0) {
						t.Errorf("retry counter=%v", cols.TurnStarts)
					}
					wantLife := reuseLife
					if r.Spawn.Agent != "claude" {
						wantLife++
					}
					if cols := e.columns(t, r.ID); cols.State != store.StatePending || cols.LifeNumber != wantLife || cols.IdleScreenTimeoutSeconds != nil {
						t.Errorf("after the second reuse: state %v, life %v, override %v; want pending, %d and the omitted override cleared",
							cols.State, cols.LifeNumber, cols.IdleScreenTimeoutSeconds, wantLife)
					}
				})
			}
		}
	}
}

// TestSpawnReuseAsCodexRestoreAfterLaunchFailure (SR-10.4, SR-5.8): a reuse as
// codex whose create fails, onto a claude and a codex row each seeded with an
// end report, restores the agent, the arguments, the extra_env, the end report
// and the subagent_tracking flag it had, byte for byte, with the reuse's
// create having run codex.
func TestSpawnReuseAsCodexRestoreAfterLaunchFailure(t *testing.T) {
	// Serial: installs the shared HOME's gateway before entering the parallel phase.
	installCursorFixtureGateway(t) // Before parallel execution: shared inert gateway, never executed.
	t.Parallel()
	for _, pair := range []struct{ rowAgent, target string }{{"claude", "codex"}, {"codex", "codex"}, {"cursor", "codex"}, {"claude", "cursor"}, {"cursor", "cursor"}} {
		rowAgent := pair.rowAgent
		t.Run("a "+rowAgent+" row as "+pair.target, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			r := e.seedReusable(t, agentGone, reuseRowSpec{Age: time.Hour,
				Opts: agentRowOpts(rowAgent, apitest.WithEndReportedAt(e.clock.Now().Add(-time.Hour).UnixMilli()), apitest.WithExtraEnv(map[string]string{"OLD": "life"}))})
			before, hist := e.columns(t, r.ID), rrHistory(t, e, r.ID)
			if before.EndReportedAt == nil || before.Agent != rowAgent {
				t.Fatalf("seeded row: agent %v, end report %v; want %s, one set", before.Agent, before.EndReportedAt, rowAgent)
			}
			e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1, Times: 1}, tmux.CallCreate)
			p := reuseParams(t, r, reuseRequest{Args: []string{"--model", "gpt"}, Env: map[string]string{"TEAM": "new"}})
			p.Agent = pair.target
			p.Delivery = ordinaryDelivery(p.Agent)

			_, _, err := e.reuse(t, p)

			assertLaunchSentinel(t, err, tmux.ErrTmuxSessionCreate)
			c := rlOneCreate(t, e, r.Socket, tmux.CallLookup, tmux.CallCreate)
			if pair.target == "codex" {
				if l := codexfix.Split(t, c.Command); l.Program != codexProgram || !slices.Equal(l.PassThrough(), []string{"--model", "gpt"}) {
					t.Errorf("the failed create ran %q; want codex --model gpt", c.Command)
				}
			} else if !slices.Contains(c.Command, "cursor-host") {
				t.Errorf("the failed create did not run Cursor gateway: %q", c.Command)
			}
			want := before // every column restored but the launch start, cleared, two versions on (reset, restore)
			want.LaunchStartedAt, want.RowVersion = nil, before.RowVersion.(int64)+2
			rrAssertRestored(t, e, r, want, hist, "ErrTmuxSessionCreate")
		})
	}
}

// rrcRun is one reuse whose create failed: the row, its snapshot taken just
// before the call, the create's new token, the error and the Client's log.
type rrcRun struct {
	r      reuseRow
	before writesSnapshot
	token  string
	err    error
	logs   string
}

// rrcReuse reuses r through the reuse-store seam with its create failing
// (ErrTmuxSessionCreate) and act run once as that create returns, between
// the reset and the restore.
func (e *killEnv) rrcReuse(t *testing.T, r reuseRow, act func()) rrcRun {
	t.Helper()
	e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1, Times: 1}, tmux.CallCreate)
	rs := &hookedReuseStore{st: e.st}
	var done bool
	e.rec.AfterCall(tmux.CallCreate, func(c tmuxfix.SocketCall, _ error) {
		if !done && c.InstanceID == r.ID {
			done = true
			act()
		}
	})
	p := reuseParams(t, r, reuseRequest{})
	p.Agent = r.Spawn.Agent
	p.Delivery = ordinaryDelivery(p.Agent)
	run := rrcRun{r: r, before: e.snapshotReuse(t, r)}
	_, run.logs, run.err = e.reuseWith(t, rs, p)
	if creates := e.rec.SocketCallsOf(tmux.CallCreate); len(creates) == 1 {
		run.token = creates[0].Token
	}
	return run
}

// rrcAssertLaunchError fails unless run's error is the create failure alone,
// ending with restore's sentence and naming no launch token or store id.
func (e *killEnv) rrcAssertLaunchError(t *testing.T, run rrcRun, restore apitest.ResumeRestore) {
	t.Helper()
	assertOneSentinel(t, run.err, tmux.ErrTmuxSessionCreate)
	if run.err == nil {
		t.Fatal("reuse err = nil; want the create failure")
	}
	restore.Launch = apitest.LaunchReuse
	apitest.AssertDescription(t, run.err.Error(), apitest.DescSessionCreateFailed(apitest.SessionCreateFailed{}).
		AfterResumeRestore(restore), run.token, run.r.Token, e.storeID)
}

// rrcAssertOneAttempt fails unless the call made only the lookup and one
// create on the row's socket and wrote one ad.spawn.reuse_restored with
// applied and, when failed, the restore WARN line's text as restore_error.
func (e *killEnv) rrcAssertOneAttempt(t *testing.T, run rrcRun, applied, failed bool) {
	t.Helper()
	var calls []tmux.Call
	for _, c := range e.rec.SocketCalls()[run.before.calls:] {
		if c.Socket != run.r.Socket {
			t.Errorf("tmux call %v on %s; want every call on %s", c.Call, c.Socket, run.r.Socket)
		}
		calls = append(calls, c.Call)
	}
	if want := []tmux.Call{tmux.CallLookup, tmux.CallCreate}; !reflect.DeepEqual(calls, want) {
		t.Errorf("tmux calls = %q; want %q (one create, no retry)", calls, want)
	}
	if failed != (rutRestoreError(run.logs, run.r.ID) != "") {
		t.Errorf("restore WARN line in %q; want one only for a failed restore", run.logs)
	}
	rutAssertRestored(t, run.before.mark, run.r.ID, applied, "ErrTmuxSessionCreate", run.logs)
}

// rrcColumns reads id's row raw; present is false once no row has the id.
func (e *killEnv) rrcColumns(t *testing.T, id string) (cols apitest.SpawnColumns, present bool) {
	t.Helper()
	cols, err := apitest.ReadSpawnColumns(e.dbPath, id)
	if errors.Is(err, store.ErrSpawnNotFound) {
		return apitest.SpawnColumns{}, false
	}
	if err != nil {
		t.Fatalf("ReadSpawnColumns(%s): %v", id, err)
	}
	return cols, true
}

// TestSpawnReuseRestoreNotAppliedAfterAnotherWrite (SR-10.4, SR-5.8): a
// parent-id write or a delete between the reset and the restore stands and
// the restore writes nothing; a failing restore leaves the reset row pending
// with one WARN line; each returns the launch error (not ErrInternal) after
// one create, with the restore's sentence.
func TestSpawnReuseRestoreNotAppliedAfterAnotherWrite(t *testing.T) {
	// Serial: installs the shared HOME's gateway before entering the parallel phase.
	installCursorFixtureGateway(t) // Before parallel cases; inert composition only.
	t.Parallel()
	writes := []struct {
		name    string
		write   func(e *killEnv, id, other string) error // nil: the restore write fails instead
		outcome apitest.RestoreOutcome
	}{
		{"parent id written", func(e *killEnv, id, other string) error { return e.st.SetParentID(id, other) },
			apitest.RestoreRowChanged},
		// Administrator deletion: a covered conversation (a Claude row, Task
		// 2o.iz) is deleted with its old Launch's exit evidence.
		{"row deleted", func(e *killEnv, id, _ string) error {
			res, err := api.DeleteRowsWith(e.st, e.pc, []string{id})
			if err == nil && res.Results[id] != "ok" {
				err = errors.New(res.Results[id])
			}
			return err
		}, apitest.RestoreRowRemoved},
		{"restore store error", nil, apitest.RestoreStoreError},
	}
	for _, agent := range []string{"claude", "cursor"} {
		for _, wr := range writes {
			t.Run(agent+"/"+wr.name, func(t *testing.T) {
				t.Parallel()
				e := newKillEnv(t)
				r := e.seedReusable(t, agentGone, reuseRowSpec{Age: rlkSettled(e), Opts: agentRowOpts(agent)})
				other := e.seedRow(t, killRowSpec{State: store.StateEnded, Agent: agentGone, NoSession: true}).ID
				if wr.write == nil {
					storefix.InjectWriteFailure(t, e.dbPath, storefix.WriteFailReuseRestore, r.ID)
				}
				var written apitest.SpawnColumns
				var present bool
				run := e.rrcReuse(t, r, func() {
					if wr.write != nil {
						if err := wr.write(e, r.ID, other); err != nil {
							t.Errorf("write: %v", err)
						}
					}
					written, present = e.rrcColumns(t, r.ID)
				})

				e.rrcAssertLaunchError(t, run, apitest.ResumeRestore{Outcome: wr.outcome})
				final, still := e.rrcColumns(t, r.ID)
				if still != present || !reflect.DeepEqual(final, written) {
					t.Errorf("row after the reuse (present %v) =\n  %+v\nwant as left before the restore (present %v)\n  %+v",
						still, final, present, written)
				}
				switch wr.outcome {
				case apitest.RestoreRowRemoved:
					if still {
						t.Error("row present after the reuse; want it to stay deleted")
					}
				case apitest.RestoreRowChanged:
					if final.State != store.StatePending || final.ParentID != other || final.LifeNumber != reuseLife {
						t.Errorf("row {state %v, parent %v, life %v}; want pending, %s, %d (the reset's life)",
							final.State, final.ParentID, final.LifeNumber, other, reuseLife)
					}
				case apitest.RestoreStoreError:
					if written.State != store.StatePending {
						t.Errorf("row = %v; want the reset's, pending", written.State)
					}
				}
				lines := strings.Split(strings.TrimSpace(run.logs), "\n")
				switch {
				case wr.write != nil && agent == "claude":
					state := "changed"
					if wr.outcome == apitest.RestoreRowRemoved {
						state = "absent"
					}
					assertRetainedLaunchWarning(t, run.logs, e.storeID, run.token, state)
				case wr.write != nil && run.logs != "":
					t.Errorf("client log = %q; want nothing", run.logs)
				case wr.write == nil && (len(lines) != 1 || !strings.HasPrefix(lines[0], "WARN: spawn: ") ||
					!strings.Contains(lines[0], r.ID) || strings.Contains(lines[0], run.token) || strings.Contains(lines[0], r.Token)):
					t.Errorf("client log lines = %q; want one spawn WARN line naming %s and no token", lines, r.ID)
				}
				e.rrcAssertOneAttempt(t, run, false, wr.write == nil)
			})
		}
	}
}

// TestSpawnReuseHooksBeforeRestoreIgnored (SR-22.9): the reset row records no
// pane, so hooks naming the archived or another session id are ignored and the restore applies.
func TestSpawnReuseHooksBeforeRestoreIgnored(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedReusable(t, agentGone, reuseRowSpec{Age: rlkSettled(e)})
	ignored := store.HookApplied{Reason: store.HookReasonNoPaneRecorded}
	run := e.rrcReuse(t, r, func() {
		reset := e.columns(t, r.ID)
		for _, sid := range []string{r.Spawn.SessionID, "sess-other-" + uuid.NewString()[:8]} {
			for _, ev := range []string{"Stop", "SessionEnd", "PermissionRequest", "SessionStart"} {
				if got := apitest.ApplyAgentHook(t, e.dbPath, r.ID, ev, sid,
					apitest.HookTranscript(r.JSONLPath, true)); got != ignored {
					t.Errorf("%s with session %s = %+v; want %+v", ev, sid, got, ignored)
				}
			}
		}
		if got := e.columns(t, r.ID); !reflect.DeepEqual(got, reset) {
			t.Errorf("row after the hooks =\n  %+v\nwant as the reset left it\n  %+v", got, reset)
		}
	})

	e.rrcAssertLaunchError(t, run, apitest.ResumeRestore{Outcome: apitest.RestoreApplied, PriorState: store.StateEnded})
	e.assertRowUnchanged(t, r.ID, rstRestored(resumableRow{Before: run.before.cols}, run.before.cols.ParentID))
	e.rrcAssertOneAttempt(t, run, true, false)
}
