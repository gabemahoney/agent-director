package api_test

import (
	"context"
	"database/sql/driver"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.e37 / CR2-1: the real read commits readiness, then clears a prior
// non-unreported liveness note. Both changes belong to preparation, while
// pending-origin confirmation and its result stay exactly as before.
func TestSendKeysCodexReadinessAdmission(t *testing.T) {
	t.Parallel()
	for _, note := range []string{"", "probe_eacces", "unreported"} {
		for _, confirmed := range []bool{false, true} {
			name := note + "/unconfirmed"
			if confirmed {
				name = note + "/confirmed"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				e := newSubmissionEnv(t)
				r := e.seedRow(t, readinessSpec(e.killEnv, apitest.WithLivenessNote(note)))
				p := prepareReadiness(t, r)
				e.onceAfter(t, tmux.CallLookup, "readiness before admission", func() (bool, string) {
					before := readinessRow(t, e.killEnv, r.ID)
					if before.State != "pending" {
						t.Fatalf("send did not sample pending: %+v", before)
					}
					writeReadinessMarker(t, p)
					got, err := api.Get(e.reads(), api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
					if err != nil {
						t.Fatal(err)
					}
					after := readinessRow(t, e.killEnv, r.ID)
					advance := int64(1)
					if note == "probe_eacces" {
						advance = 2
					}
					if got.State != "waiting" || after.LivenessNote != "" || after.RowVersion != before.RowVersion+advance {
						t.Fatalf("readiness + liveness sequence: N=%d after=%+v", before.RowVersion, after)
					}
					return true, ""
				})
				if confirmed {
					e.onceAfter(t, tmux.CallSendEnter, "first UserPromptSubmit", func() (bool, string) {
						a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
						return a.Applied, a.Reason
					})
				}
				const text = "first\n\t界"
				got, err := api.SendKeys(e.s, e.rec, e.env, api.SendKeysParams{InstanceID: r.ID, Text: text, AllowPending: true})
				if got != (api.SendKeysResult{}) {
					t.Fatalf("pending result=%+v; want existing empty result", got)
				}
				if confirmed {
					if err != nil || e.waits != 0 {
						t.Fatalf("pending confirmed send=%v waits=%d", err, e.waits)
					}
					if row := readinessRow(t, e.killEnv, r.ID); row.State != "working" {
						t.Fatalf("hook lost: %+v", row)
					}
				} else {
					assertSubmissionUnconfirmed(t, err, "waiting")
					if e.slept != 20*time.Second {
						t.Fatalf("pending observation wait=%v", e.slept)
					}
				}
				assertPendingInput(t, e, r, text)
				calls := e.rec.SocketCallsOf(tmux.CallSendText)
				if len(calls) != 1 || !calls[0].Paste {
					t.Fatalf("whole-paste contract=%+v", calls)
				}
			})
		}
	}
}

func TestSendKeysCodexReadinessRejectsAuthorityChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, sql string }{
		// CR2-1 negative: consuming readiness's own increment/clear must not
		// absorb an additional unexplained revision, including unreported.
		{"extra revision", "row_version=row_version+1"},
		{"life", "life_number=life_number+1"},
		{"token", "launch_token='2222222222222222'"},
		{"pane", "pane_id='%9999'"},
		{"process", "pid=pid+1"},
		{"permission", "permission_epoch=permission_epoch+1"},
		{"observation", "observation_version=observation_version+1"},
		{"session", "session_id='unexpected-session'"},
		{"turn", "turn_starts=turn_starts+1"},
		{"end report", "end_reported_at=1"},
		{"raw field", "cwd='/unexpected-cwd'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			e.env.Input = nil // The production SQLite backend owns manual admission.
			spec := readinessSpec(e.killEnv, apitest.WithLivenessNote("unreported"))
			// A first same-process SessionStart is permitted separately. This
			// case replaces an already-bound session, which is never preparation.
			if tc.name == "session" {
				spec.SessionID = "existing-session"
			}
			r := e.seedRow(t, spec)
			writeReadinessMarker(t, prepareReadiness(t, r))
			did := false
			e.s.reread = func(row api.Spawn) (api.Spawn, error) {
				if did {
					return row, nil
				}
				did = true
				got, err := api.Get(e.reads(), api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
				if err != nil || got.State != "waiting" {
					t.Fatalf("real readiness=%+v %v", got, err)
				}
				cursorReadSQL(t, e.dbPath, "UPDATE spawns SET "+tc.sql+" WHERE instance_id=?", r.ID)
				return e.st.GetSpawn(r.ID)
			}
			_, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: "must not type", AllowPending: true})
			if !did {
				t.Fatal("admission race was not exercised")
			}
			assertDeliveryError(t, err, "not_started", 0, false)
			e.assertNoCalls(t, tmux.CallSendText, tmux.CallSendEnter, tmux.CallSendKey)
		})
	}
}

func TestSendKeysCodexReadinessWaitingInput(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"whole prompt", "no_enter then empty", "no_enter then key Enter"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			e := newSubmissionEnv(t)
			r := e.seedRow(t, readinessSpec(e.killEnv))
			writeReadinessMarker(t, prepareReadiness(t, r))
			got, err := api.Get(e.reads(), api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
			if err != nil || got.State != "waiting" {
				t.Fatalf("readiness=%+v %v", got, err)
			}
			text := "first\n\t" + strings.Repeat("界", 300)
			params := api.SendKeysParams{InstanceID: r.ID, Text: text, NoEnter: mode != "whole prompt"}
			result, err := api.SendKeys(e.s, e.rec, e.env, params)
			if mode == "whole prompt" {
				// b.jf1: readiness alone cannot confirm a whole prompt.
				assertSubmissionUnconfirmed(t, err, "waiting")
			} else if err != nil {
				t.Fatalf("waiting manual send: %v", err)
			}
			if result != (api.SendKeysResult{}) {
				t.Fatalf("waiting send=%+v %v", result, err)
			}
			if params.NoEnter {
				e.assertNoCalls(t, tmux.CallSendEnter, tmux.CallSendKey)
				params = api.SendKeysParams{InstanceID: r.ID}
				if mode == "no_enter then key Enter" {
					params.Key = "Enter"
				}
				result, err = api.SendKeys(e.s, e.rec, e.env, params)
				if err != nil || result != (api.SendKeysResult{}) {
					t.Fatalf("Enter send=%+v %v", result, err)
				}
			}
			wantWait := time.Duration(0)
			if mode == "whole prompt" {
				wantWait = 20 * time.Second
			}
			if e.slept != wantWait || e.waits != int(wantWait/(100*time.Millisecond)) {
				t.Fatalf("waiting send: waits=%d slept=%v; want %v", e.waits, e.slept, wantWait)
			}
			assertInputWrites(t, e.killEnv, r, text)
			if calls := e.rec.SocketCallsOf(tmux.CallSendText); len(calls) != 1 || (mode == "whole prompt" && !calls[0].Paste) {
				t.Fatalf("whole text=%+v", calls)
			}
			if row := readinessRow(t, e.killEnv, r.ID); row.SessionID != "" || row.JSONLPath != "" {
				t.Fatalf("input invented hooks: %+v", row)
			}
		})
	}
}

func TestSendKeysCodexReadinessAfterEarlyInput(t *testing.T) {
	t.Parallel()
	e := newSubmissionEnv(t)
	r := e.seedRow(t, readinessSpec(e.killEnv))
	p := prepareReadiness(t, r)
	// SR-2.5: an early allow_pending send completes before the marker, but
	// UserPromptSubmit has not arrived yet. There is no invented confirmation.
	err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: "early prompt", AllowPending: true})
	assertSubmissionUnconfirmed(t, err, "pending")
	assertPendingInput(t, e, r, "early prompt")
	e.rec.Reset()
	writeReadinessMarker(t, p)
	view := api.RelayView{Procs: e.pc, Now: e.clock.Now}
	// b.p85: witness the first direct Get's real history operation, whose
	// execution budget is incidental even after early input and readiness.
	var firstRead, historySeen atomic.Bool
	var historyBudget atomic.Int64
	stop, err := store.ObserveSQLiteForTest(e.st, func(d driver.Driver) driver.Driver {
		return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(ctx context.Context, query string) error {
			if firstRead.Load() && strings.HasPrefix(query, "SELECT session_id,") && strings.Contains(query, "FROM session_history") {
				entered := time.Now()
				if deadline, ok := ctx.Deadline(); ok && ctx.Err() == nil {
					historyBudget.Store(int64(deadline.Sub(entered)))
				}
				historySeen.Store(true)
			}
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
			t.Errorf("join history observer: %v", err)
		}
	})
	firstRead.Store(true)
	out, err := api.Get(e.reads(), view, r.ID)
	firstRead.Store(false)
	if !historySeen.Load() {
		t.Error("first direct Get never reached the history SELECT")
	} else if budget := time.Duration(historyBudget.Load()); budget <= 1100*time.Millisecond {
		t.Errorf("first direct Get history SQL deadline leaves %v; want more than 1.1s", budget)
	}
	if err != nil || out.State != "waiting" {
		t.Fatalf("marker after early input=%+v %v", out, err)
	}
	for _, ev := range []struct{ event, state string }{{"UserPromptSubmit", "working"}, {"Stop", "waiting"}} {
		a := storefix.ApplyAgentHook(t, e.st, r.ID, ev.event, "", storefix.HookAgent("codex"))
		if !a.Applied {
			t.Fatalf("%s not applied: %+v", ev.event, a)
		}
		out, err := api.Get(e.reads(), view, r.ID)
		if err != nil || out.State != ev.state {
			t.Fatalf("%s=%+v %v", ev.event, out, err)
		}
	}
	assertReadinessNoInput(t, e.killEnv)
}
