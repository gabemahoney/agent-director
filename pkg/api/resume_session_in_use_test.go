package api_test

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/errnames"
)

// b.rdy: a SessionStart rotation on B must prevent resuming A's old copy
// of that conversation.
func TestResumeSessionInUseRotation(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{store.AgentClaude, store.AgentCodex, store.AgentCursor} {
		for _, state := range []string{store.StateEnded, store.StateMissing} {
			t.Run(agent+"/"+state, func(t *testing.T) {
				e := newResumeEnv(t)
				a := e.seedResumable(t, state, apitest.WithAgent(agent), apitest.WithNoPreTrust())
				// A different cwd and, for Cursor, a different agent must not hide B.
				holderAgent := agent
				if agent == store.AgentCursor {
					holderAgent = store.AgentClaude
				}
				b := e.seedRow(t, resumableSpec{State: store.StateWaiting, Opts: []apitest.SpawnOption{apitest.WithAgent(holderAgent)}})
				for _, session := range []string{b.SessionID, a.SessionID} {
					got := apitest.ApplyAgentHook(t, e.dbPath, b.ID, "SessionStart", session, apitest.HookAgent(holderAgent))
					if !got.Applied {
						t.Fatalf("B SessionStart %s: %+v", session, got)
					}
				}
				beforeB := e.columns(t, b.ID)
				history, err := apitest.ReadSessionHistoryAllLives(e.dbPath, b.ID)
				if err != nil {
					t.Fatal(err)
				}
				archived := false
				for _, h := range history {
					archived = archived || h.SessionID == b.SessionID
				}
				if !archived || beforeB.SessionID != a.SessionID || beforeB.State != store.StateWaiting {
					t.Fatalf("B did not rotate B0 to S: row=%+v history=%+v", beforeB, history)
				}
				_, err = e.c.Resume(ordinaryResumeParams(e.st, a.ID))
				assertSessionInUse(t, err, a.SessionID, b.ID, store.StateWaiting)
				assertSessionRefusalUnchanged(t, e, a)
				rstAssertRow(t, e, b.ID, beforeB)
				if pendCalls(e.rec) != 0 {
					t.Errorf("early refusal made tmux calls: %+v", e.rec.SocketCalls())
				}
			})
		}
	}
}

// b.rdy: only another row's current session and raw live state count.
func TestResumeSessionInUsePredicate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, state                       string
		unrelated, historyOnly, self, two bool
		blocks                            bool
	}{
		{name: "pending", state: store.StatePending, blocks: true},
		{name: "waiting", state: store.StateWaiting, blocks: true},
		{name: "working", state: store.StateWorking, blocks: true},
		{name: "ask_user", state: store.StateAskUser, blocks: true},
		{name: "check_permission", state: store.StateCheckPermission, blocks: true},
		{name: "ended", state: store.StateEnded},
		{name: "missing", state: store.StateMissing},
		{name: "unrelated", state: store.StateWorking, unrelated: true},
		{name: "history_only", state: store.StateWorking, historyOnly: true},
		{name: "self", self: true},
		{name: "lowest_instance_id", state: store.StateWorking, two: true, blocks: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newResumeEnv(t)
			a := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust())
			id := "holder-z-" + uuid.NewString()
			if !tc.self {
				session := a.SessionID
				opts := []apitest.SpawnOption{apitest.WithAgent(store.AgentCodex)}
				if tc.unrelated || tc.historyOnly {
					session = "other-" + uuid.NewString()
				}
				if tc.historyOnly {
					opts = append(opts, apitest.WithSessionHistory(apitest.SessionHistorySeed{SessionID: a.SessionID, Life: 1}))
				}
				e.seedRow(t, resumableSpec{ID: id, State: tc.state, SessionID: session, Opts: opts})
				if tc.two {
					id = "holder-a-" + uuid.NewString()
					e.seedRow(t, resumableSpec{ID: id, State: tc.state, SessionID: session})
				}
			}
			result, err := e.c.Resume(ordinaryResumeParams(e.st, a.ID))
			if tc.blocks {
				assertSessionInUse(t, err, a.SessionID, id, tc.state)
				assertSessionRefusalUnchanged(t, e, a)
			} else {
				if err != nil || result.InstanceID != a.ID {
					t.Fatalf("unoccupied session: Resume=%+v, %v", result, err)
				}
				rstOneCreate(t, e)
			}
		})
	}
}

// b.rdy: the new refusal follows existing saved-intent guards and precedes
// transcript lookup, trust updates and tmux preparation.
func TestResumeSessionInUseGuardOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, state, want string }{
		{"missing_target", "", "ErrSpawnNotFound"},
		{"live_target", store.StateWaiting, "ErrSpawnNotResumable"},
		{"pending_target", store.StatePending, "ErrSpawnNotResumable"},
		{"empty_session", store.StateEnded, "ErrNoSessionId"},
		{"saved_home", store.StateEnded, "ErrReservedEnvKey"},
		{"invalid_env_key", store.StateEnded, "ErrReservedEnvKey"},
		{"missing_cwd", store.StateEnded, "ErrCwdNotFound"},
		{"missing_transcript", store.StateEnded, "ErrSessionInUse"},
		{"valid_transcript", store.StateEnded, "ErrSessionInUse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResumeEnv(t)
			trust := seedTrustConfig(t, t.TempDir(), trustLacksEntry)
			opts := []apitest.SpawnOption{trust.env()}
			if tc.name == "saved_home" {
				opts = append(opts, apitest.WithExtraEnv(map[string]string{"HOME": "/saved/home"}))
			}
			if tc.name == "invalid_env_key" {
				opts = append(opts, apitest.WithExtraEnv(map[string]string{"INVALID=KEY": "v"}))
			}
			a := e.seedRow(t, resumableSpec{State: tc.state, Opts: opts})
			if tc.name == "empty_session" {
				id, err := apitest.SeedSpawn(e.dbPath, "empty-"+uuid.NewString(), store.StateEnded, t.TempDir(), "off", "", false)
				if err != nil {
					t.Fatal(err)
				}
				a.ID, a.Before = id, e.columns(t, id)
			}
			b := e.seedRow(t, resumableSpec{State: store.StateWaiting, SessionID: a.SessionID})
			if tc.name == "missing_transcript" {
				if err := os.Remove(a.JSONLPath); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "missing_cwd" {
				if err := os.RemoveAll(a.CWD); err != nil {
					t.Fatal(err)
				}
			}
			p := ordinaryResumeParams(e.st, a.ID)
			if tc.name == "missing_target" {
				p.InstanceID = "absent-" + uuid.NewString()
			}
			_, err := e.c.Resume(p)
			if tc.want == "ErrSessionInUse" {
				assertSessionInUse(t, err, a.SessionID, b.ID, store.StateWaiting)
			} else {
				assertOneName(t, err, tc.want)
			}
			rstAssertRow(t, e, a.ID, a.Before)
			trust.check(t, a.CWD, false, "refused resume")
			if pendCalls(e.rec) != 0 || pendMoved(t, a.ID) != 0 {
				t.Errorf("refusal did preparation: calls=%v moved=%d", e.rec.SocketCalls(), pendMoved(t, a.ID))
			}
		})
	}
}

// b.rdy: B adopts S after the early check, before A's transaction. The
// transaction must refuse and preserve its old row and busy-send binding.
func TestResumeSessionInUseAfterEarlyRead(t *testing.T) {
	t.Parallel()
	e := newResumeEnv(t)
	a := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust())
	beforeBusy := seedBusyCoveredConversation(t, e.dbPath, a.ID)
	a.Before = e.columns(t, a.ID)
	b := e.seedRow(t, resumableSpec{State: store.StateWaiting})
	var once sync.Once
	adopted := false
	e.rec.AfterCall(tmux.CallLookup, func(tmuxfix.SocketCall, error) {
		once.Do(func() {
			got := apitest.ApplyAgentHook(t, e.dbPath, b.ID, "SessionStart", a.SessionID)
			if !got.Applied {
				t.Fatalf("B adoption: %+v", got)
			}
			adopted = true
		})
	})
	_, err := e.c.Resume(ordinaryResumeParams(e.st, a.ID))
	if !adopted {
		t.Fatal("pre-move interleaving did not run")
	}
	assertSessionInUse(t, err, a.SessionID, b.ID, store.StateWaiting)
	assertSessionRefusalUnchanged(t, e, a)
	if after := busyFacts(t, e.dbPath, a.ID); !reflect.DeepEqual(after, beforeBusy) {
		t.Errorf("refusal changed busy-send facts: before=%+v after=%+v", beforeBusy, after)
	}
}

// b.rdy: holder-read errors fail closed both before preparation and after the
// target CAS inside the claim transaction (TR-AD-1). Observe real SQLite.
func TestResumeSessionInUseQueryFailure(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"early", "transactional"} {
		for _, failure := range []error{errors.New("injected holder read failure"), store.ErrStoreBusy} {
			t.Run(phase+"/"+failure.Error(), func(t *testing.T) {
				e := newResumeEnv(t)
				a := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust())
				beforeBusy := seedBusyCoveredConversation(t, e.dbPath, a.ID)
				if _, err := apitest.SeedPermissionRequest(e.dbPath, a.ID, "Bash"); err != nil {
					t.Fatal(err)
				}
				if err := apitest.SeedSubagent(e.dbPath, a.ID, "running"); err != nil {
					t.Fatal(err)
				}
				beforePermissions, err := e.st.PermissionRequestsForSpawn(a.ID)
				if err != nil {
					t.Fatal(err)
				}
				beforeSubagents, err := apitest.ReadSubagentRows(e.dbPath, a.ID)
				if err != nil {
					t.Fatal(err)
				}
				a.Before = e.columns(t, a.ID)
				failAt := int64(1)
				if phase == "transactional" {
					failAt = 2 // Let the early read succeed, then fail the claim's read.
				}
				var reads atomic.Int64
				var attempted, inTransaction, failedInTransaction atomic.Bool
				stop, err := api.ObserveClientSQLiteForTest(e.c, func(d driver.Driver) driver.Driver {
					return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
						q = strings.ToLower(strings.Join(strings.Fields(q), " "))
						if strings.HasPrefix(q, "select ") && strings.Contains(q, "from spawns") && strings.Contains(q, "session_id") && strings.Contains(q, "order by instance_id") && strings.Contains(q, "limit 1") {
							if reads.Add(1) != failAt {
								return nil
							}
							attempted.Store(true)
							failedInTransaction.Store(inTransaction.Load())
							return failure
						}
						return nil
					}, AfterExec: func(_ context.Context, q string, err error) {
						if err == nil {
							switch q {
							case "BEGIN IMMEDIATE":
								inTransaction.Store(true)
							case "COMMIT", "ROLLBACK":
								inTransaction.Store(false)
							}
						}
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
				_, err = e.c.Resume(ordinaryResumeParams(e.st, a.ID))
				if !attempted.Load() || reads.Load() != failAt {
					t.Errorf("holder reads=%d, injected=%t; want failure on read %d", reads.Load(), attempted.Load(), failAt)
				}
				if failedInTransaction.Load() != (phase == "transactional") {
					t.Errorf("holder read failed in transaction=%t; phase=%s", failedInTransaction.Load(), phase)
				}
				assertSessionRefusalUnchanged(t, e, a)
				if after := busyFacts(t, e.dbPath, a.ID); !reflect.DeepEqual(after, beforeBusy) {
					t.Errorf("failed holder read changed busy-send facts: before=%+v after=%+v", beforeBusy, after)
				}
				if after, err := e.st.PermissionRequestsForSpawn(a.ID); err != nil || !reflect.DeepEqual(after, beforePermissions) {
					t.Errorf("failed holder read changed permissions: before=%+v after=%+v err=%v", beforePermissions, after, err)
				}
				if after, err := apitest.ReadSubagentRows(e.dbPath, a.ID); err != nil || !reflect.DeepEqual(after, beforeSubagents) {
					t.Errorf("failed holder read changed subagents: before=%+v after=%+v err=%v", beforeSubagents, after, err)
				}
				if phase == "early" && pendCalls(e.rec) != 0 {
					t.Errorf("failed holder read reached tmux: %+v", e.rec.SocketCalls())
				}
				assertOneName(t, err, "ErrInternal")
			})
		}
	}
}

// b.rdy: both calls pass their early check before either is allowed to claim.
// The real SQLite transactions serialize the claims; only one can launch.
func TestResumeSessionInUseConcurrentClaims(t *testing.T) {
	t.Parallel()
	e := newResumeEnv(t)
	a := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust())
	b := e.seedRow(t, resumableSpec{State: store.StateMissing, SessionID: a.SessionID, Opts: []apitest.SpawnOption{apitest.WithNoPreTrust()}})
	// Independent clients/connections model competing command invocations.
	other, err := api.New(api.Options{StorePath: e.dbPath, ConfigPath: filepath.Join(t.TempDir(), "config.toml"), TmuxClient: e.rec})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	api.SetClockForTest(other, e.clock.Now)
	api.SetProcCheckerForTest(other, e.pc)
	ready, release := make(chan struct{}, 2), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	e.rec.AfterCall(tmux.CallLookup, func(tmuxfix.SocketCall, error) { ready <- struct{}{}; <-release })
	type outcome struct {
		row    resumableRow
		result api.ResumeResult
		err    error
	}
	done := make(chan outcome, 2)
	for i, row := range []resumableRow{a, b} {
		p := ordinaryResumeParams(e.st, row.ID)
		client := []*api.Client{e.c, other}[i]
		go func() { result, err := client.Resume(p); done <- outcome{row, result, err} }()
	}
	for range 2 {
		select {
		case <-ready:
		case <-time.After(10 * time.Second):
			t.Fatal("both claims did not reach the pre-move barrier")
		}
	}
	once.Do(func() { close(release) })
	first, second := <-done, <-done
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || second.err == nil {
		t.Fatalf("want one success and one refusal: %v, %v", first.err, second.err)
	}
	assertSessionInUse(t, second.err, a.SessionID, first.row.ID, store.StatePending)
	rstAssertRow(t, e, second.row.ID, second.row.Before)
	if pendMoved(t, second.row.ID) != 0 || pendMoved(t, first.row.ID) != 1 {
		t.Error("only the winning claim may publish pending")
	}
	rstOneCreate(t, e)
}

// b.rdy; B27: "Retry resume after the other row no longer records this session as live."
func TestAdviceFollow_B27_SessionInUse(t *testing.T) {
	t.Parallel()
	e := newResumeEnv(t)
	a := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust())
	b := e.seedRow(t, resumableSpec{State: store.StateWaiting, SessionID: a.SessionID})
	p := ordinaryResumeParams(e.st, a.ID)
	for range 2 {
		_, err := e.c.Resume(p)
		assertSessionInUse(t, err, a.SessionID, b.ID, store.StateWaiting)
		if err == nil {
			t.Fatal("resume must refuse before following its advice")
		}
		adviceAssertPhrase(t, err, "Retry resume after the other row no longer records this session as live.")
		assertSessionRefusalUnchanged(t, e, a)
	}
	if got := apitest.ApplyAgentHook(t, e.dbPath, b.ID, "SessionEnd", b.SessionID); !got.Applied {
		t.Fatalf("holder SessionEnd: %+v", got)
	}
	if got := e.columns(t, b.ID); got.State != store.StateEnded {
		t.Fatalf("holder state=%v", got.State)
	}
	result, err := e.c.Resume(p)
	if err != nil || result.InstanceID != a.ID {
		t.Fatalf("retry after holder ended=%+v, %v", result, err)
	}
	rstOneCreate(t, e)
}

func assertSessionInUse(t *testing.T, err error, session, holder, state string) {
	t.Helper()
	name := ""
	if err != nil {
		name, _ = errnames.Classify(err)
	}
	if name != "ErrSessionInUse" {
		t.Errorf("resume error=%s (%v); want ErrSessionInUse", name, err)
		return
	}
	raw, marshalErr := json.Marshal(api.ErrDetails(err))
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"session_id": session, "holder_instance_id": holder, "holder_state": state}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("err_details=%s; want %v", raw, want)
	}
}

func assertSessionRefusalUnchanged(t *testing.T, e *resumeEnv, a resumableRow) {
	t.Helper()
	rstAssertRow(t, e, a.ID, a.Before)
	history, err := apitest.ReadSessionHistoryAllLives(e.dbPath, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(history, a.HistoryBefore) {
		t.Errorf("refusal changed history: before=%+v after=%+v", a.HistoryBefore, history)
	}
	if creates := e.rec.SocketCallsOf(tmux.CallCreate); len(creates) != 0 || pendMoved(t, a.ID) != 0 {
		t.Errorf("refusal launched or published: creates=%+v moved=%d", creates, pendMoved(t, a.ID))
	}
}

// E3/E6/E7/E8: only the adopted current key can be held. A captured holder
// remains the refusal's evidence even if it changes before the reply.
func TestResumeFromAdoptedHolder(t *testing.T) {
	t.Parallel()
	for _, scene := range []string{"old_target", "pending", "waiting", "working", "ask_user", "check_permission", "ended", "missing", "history_only", "late_holder", "captured_holder", "source_pending"} {
		t.Run(scene, func(t *testing.T) {
			e := newResumeEnv(t)
			a := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust())
			b := e.seedSource(t, a)
			key, state := b.SessionID, scene
			switch scene {
			case "old_target":
				key = a.SessionID
				state = store.StateWaiting
			case "history_only":
				key = "other-session"
				state = store.StateWorking
			case "late_holder", "captured_holder":
				state = store.StateWaiting
			case "source_pending":
				state = store.StatePending
			}
			var holder resumableRow
			if scene == "source_pending" {
				holder = b
				storefix.SeedRawLifecycleState(t, e.dbPath, b.ID, state)
			} else {
				holder = e.seedRow(t, resumableSpec{ID: "a-holder-" + uuid.NewString(), State: state, SessionID: key, Opts: []apitest.SpawnOption{apitest.WithSessionHistory(getHist(b.SessionID, "history-only", 7, 1))}})
				// A later id is also eligible: the deterministic least id must win.
				e.seedRow(t, resumableSpec{ID: "z-holder-" + uuid.NewString(), State: state, SessionID: key})
			}
			if scene == "late_holder" {
				storefix.SeedRawLifecycleState(t, e.dbPath, holder.ID, store.StateEnded)
				// Remove the distractor from this race; the late claimant alone is live.
				rows, err := e.st.FindLiveSessionHolder(a.ID, b.SessionID)
				if err != nil {
					t.Fatal(err)
				}
				if rows != nil {
					storefix.SeedRawLifecycleState(t, e.dbPath, rows.InstanceID, store.StateEnded)
				}
			}
			// An equal session in another database is irrelevant.
			other := newResumeEnv(t)
			other.seedRow(t, resumableSpec{State: store.StateWorking, SessionID: b.SessionID})
			before := resumeImage(t, e.dbPath)
			if scene == "late_holder" {
				e.store.beforeClaim = func(api.RowSnapshot, *store.BusySendExitEvidence, *store.ResumeSource) {
					storefix.SeedRawLifecycleState(t, e.dbPath, holder.ID, state)
					before = resumeImage(t, e.dbPath)
				}
			}
			if scene == "captured_holder" {
				e.store.afterHolder = func(h *store.LiveSessionHolder) {
					if h != nil {
						storefix.SeedRawLifecycleState(t, e.dbPath, h.InstanceID, store.StateEnded)
						before = resumeImage(t, e.dbPath)
					}
				}
			}
			_, err := e.resume(a.ID, api.ResumeParams{ResumeFrom: b.ID, Delivery: ptr("busy_send")})
			blocked := scene != "old_target" && scene != "history_only" && scene != "ended" && scene != "missing"
			if blocked {
				assertResumeFromError(t, err, "ErrSessionInUse", api.SessionInUseDetails{SessionID: b.SessionID, HolderInstanceID: holder.ID, HolderState: state, ResumeFrom: b.ID})
				assertResumeImage(t, e.dbPath, before)
				if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
					t.Error("holder refusal launched")
				}
				if scene != "late_holder" && e.store.moveToken != "" {
					t.Error("early holder reached claim")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if c := rstOneCreate(t, e); !slices.Equal(apitest.ResumeSelectors(c.Command), []string{b.SessionID}) {
					t.Error("checked/launched outgoing Target session")
				}
			}
		})
	}
}
