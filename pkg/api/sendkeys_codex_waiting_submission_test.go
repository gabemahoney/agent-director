package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// Exercise Handle's main-thread start classification through the shared
// readiness hook fixture, never a synthesized counter increase (b.jf1, A1).
func codexSubmissionStart(t *testing.T, e *killEnv, r killRow, session string) {
	t.Helper()
	readinessHook(t, e, r, "UserPromptSubmit", session, filepath.Join(t.TempDir(), "rollout-"+session+".jsonl"))
}

// b.jf1: readiness-waiting is not submission proof, for first or later input.
func TestSendKeysCodexWaitingSubmission(t *testing.T) {
	t.Parallel()
	for _, later := range []bool{false, true} {
		for _, proof := range []string{"none", "start", "start then stop"} {
			t.Run(fmt.Sprintf("later=%v/%s", later, proof), func(t *testing.T) {
				t.Parallel()
				e := newSubmissionEnv(t)
				spec := readinessSpec(e.killEnv)
				if later {
					// A nonzero earlier count must never confirm this send by itself.
					spec.Opts = append(spec.Opts, apitest.WithTurnStarts(3))
				}
				r := e.seedRow(t, spec)
				writeReadinessMarker(t, prepareReadiness(t, r))
				if row, err := api.Get(e.reads(), e.env.Relay, r.ID); err != nil || row.State != store.StateWaiting {
					t.Fatalf("readiness=%+v %v", row, err)
				}
				const session = "jf1-main-session"
				stop := func() {
					if a := storefix.ApplyAgentHook(t, e.st, r.ID, "Stop", session, storefix.HookAgent("codex")); !a.Applied {
						t.Fatalf("Stop=%+v", a)
					}
				}
				if later {
					codexSubmissionStart(t, e.killEnv, r, session)
					stop()
				}
				baseline := readinessRow(t, e.killEnv, r.ID)
				if baseline.State != store.StateWaiting || !later && baseline.SessionID != "" {
					t.Fatalf("pre-input row=%+v", baseline)
				}
				if proof != "none" {
					e.onceAfter(t, tmux.CallSendEnter, "owned Codex start", func() (bool, string) {
						codexSubmissionStart(t, e.killEnv, r, session)
						if proof == "start then stop" {
							stop() // Both hooks complete before the first observation.
						}
						return true, ""
					})
				}
				result, err := api.SendKeys(e.s, e.rec, e.env, api.SendKeysParams{InstanceID: r.ID, Text: skpText})
				if proof == "none" {
					assertSubmissionUnconfirmed(t, err, store.StateWaiting)
					if e.slept != 20*time.Second || e.s.reads != 200 {
						t.Errorf("submission reads/wait=%d/%v; want 200/20s", e.s.reads, e.slept)
					}
				} else {
					if err != nil || jsonOf(t, result) != "{}" {
						t.Errorf("owned turn result=%+v err=%v; want {}", result, err)
					}
					if e.s.reads != 1 || e.waits != 0 {
						t.Errorf("submission reads/waits=%d/%d; want immediate proof, 1/0", e.s.reads, e.waits)
					}
					row := readinessRow(t, e.killEnv, r.ID)
					if row.SessionID != session || row.TurnStarts != baseline.TurnStarts+1 {
						t.Errorf("owned start session/count=%q/%d; want %q/%d", row.SessionID, row.TurnStarts, session, baseline.TurnStarts+1)
					}
					if proof == "start then stop" && row.State != store.StateWaiting {
						t.Errorf("fast turn state=%s; want waiting at every poll", row.State)
					}
				}
				assertInputWrites(t, e.killEnv, r, skpText)
				if calls := e.rec.SocketCallsOf(tmux.CallSendText); len(calls) != 1 || !calls[0].Paste {
					t.Fatalf("whole-prompt paste=%+v", calls)
				}
			})
		}
	}
}

// b.jf1 / CR-1: a relay request can arrive after Enter and hold the submitted
// start. A new turn ID retains proof after Stop. The absent-ID case pins the
// explicitly accepted residual, not desired behavior: with nothing to clear,
// the held no-op loses that proof and submission remains unconfirmed.
func TestSendKeysCodexWaitingSubmissionPermissionRace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, turn string
		count      int64
	}{
		{"new turn counted", nextTurn, 1},
		{"absent turn accepted residual", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSubmissionEnv(t)
			spec := codexSpec(store.StateWaiting, agentAlive, false, apitest.WithTurnStarts(3))
			spec.RelayOn, spec.SessionID = true, "permission-race-main"
			r := e.seedRow(t, spec)
			baseline := readinessRow(t, e.killEnv, r.ID)
			var request store.PermissionRow
			var stopped apitest.SpawnColumns
			e.onceAfter(t, tmux.CallSendEnter, "post-Enter relay and fast held turn", func() (bool, string) {
				if e.s.reads != 0 || len(ordinaryEnters(e.killEnv)) != 1 {
					t.Fatal("race must follow Enter and precede the first submission read")
				}
				// Reuse the real gated InsertRelayRequest fixture. A background
				// child's request remains open through the main thread's Stop.
				storefix.SeedRelayRequest(t, e.st, r.ID, store.RelayRequest{
					RequestToken: storefix.TestRequestTokenA, ToolName: "Bash", ToolInput: "{}",
					AgentID: "background-child", SettledAt: e.clock.Now().Add(time.Hour),
				})
				var err error
				request, err = e.st.GetPermissionRequest(r.ID, storefix.TestRequestTokenA)
				if err != nil || !request.AwaitsAnswer() || request.MainTurnEndEligible || request.ProvenGone() {
					t.Fatalf("relay request=%+v %v; want open child request", request, err)
				}
				before := readinessRow(t, e.killEnv, r.ID)
				if before.State != store.StateCheckPermission || before.IdleSince != "" || before.PaneSHA256 != "" || before.PaneSinceMillis != 0 || before.PaneEpoch != -1 || before.IdleScreenCurrent() {
					t.Fatalf("held-start precondition: state=%s idle=%q pane=%q/%d/%d", before.State, before.IdleSince, before.PaneSHA256, before.PaneSinceMillis, before.PaneEpoch)
				}
				payload := map[string]string{"hook_event_name": "UserPromptSubmit", "session_id": spec.SessionID,
					"transcript_path": filepath.Join(t.TempDir(), "rollout-"+spec.SessionID+".jsonl")}
				if tc.turn != "" {
					payload["turn_id"] = tc.turn
				}
				raw, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				classified, err := hook.ClassifyEvent(store.AgentCodex, raw)
				if err != nil || !classified.MainThread || classified.EventName != "UserPromptSubmit" || classified.TurnID != tc.turn {
					t.Fatalf("main-thread classification=%+v %v", classified, err)
				}
				// WithSeedPane supplies ownership; retain the classified session
				// too, since a bound row counts only its current session's start.
				if err := storefix.WithSeedPane(e.dbPath, r.ID, func(gate store.HookGate) error {
					gate.Event, gate.SessionID = classified.EventName, classified.SessionID
					gate.CodexTurnStart, gate.CodexTurn = true, classified.TurnID
					applied, err := e.st.ApplyHookTransition(r.ID, gate, classified.NewState, classified.SoftRefresh, classified.EventName, "", false)
					if err == nil && !applied.Applied {
						return fmt.Errorf("classified start not applied: %s", applied.Reason)
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
				held := readinessRow(t, e.killEnv, r.ID)
				if held.State != store.StateCheckPermission || held.TurnStarts != baseline.TurnStarts+tc.count || held.RowVersion != before.RowVersion+tc.count || held.ObservationVersion != before.ObservationVersion+tc.count || held.PermissionEpoch != before.PermissionEpoch {
					t.Fatalf("held start: state=%s starts=%d version=%d observation=%d epoch=%d; want held state, count/version delta %d and unchanged epoch", held.State, held.TurnStarts, held.RowVersion, held.ObservationVersion, held.PermissionEpoch, tc.count)
				}
				codexHook(t, e.st, e.dbPath, r.ID, "Stop", tc.turn, store.StateWaiting)
				if row := readinessRow(t, e.killEnv, r.ID); row.State != store.StateWaiting || row.TurnStarts != baseline.TurnStarts+tc.count {
					t.Fatalf("after Stop: state=%s starts=%d; want waiting/%d", row.State, row.TurnStarts, baseline.TurnStarts+tc.count)
				}
				stopped = e.columns(t, r.ID)
				return true, ""
			})
			result, err := api.SendKeys(e.s, e.rec, e.env, api.SendKeysParams{InstanceID: r.ID, Text: skpText})
			if tc.count == 1 {
				if err != nil || jsonOf(t, result) != "{}" || e.s.reads != 1 || e.waits != 0 {
					t.Errorf("counted held turn=%+v %v reads/waits=%d/%d; want immediate {}", result, err, e.s.reads, e.waits)
				}
			} else {
				assertSubmissionUnconfirmed(t, err, store.StateWaiting)
				if e.s.reads != 200 || e.slept != 20*time.Second {
					t.Errorf("accepted residual reads/wait=%d/%v; want 200/20s", e.s.reads, e.slept)
				}
			}
			after, readErr := e.st.GetPermissionRequest(r.ID, request.RequestToken)
			if readErr != nil || !reflect.DeepEqual(after, request) {
				t.Errorf("held permission request changed: %+v %v; want %+v", after, readErr, request)
			}
			e.assertRowUnchanged(t, r.ID, stopped)
			assertInputWrites(t, e.killEnv, r, skpText)
		})
	}
}

// b.jf1: pending-origin observation also needs durable fast-turn evidence.
func TestSendKeysCodexPendingFastSubmission(t *testing.T) {
	t.Parallel()
	e := newSubmissionEnv(t)
	r := e.seedRow(t, readinessSpec(e.killEnv))
	e.onceAfter(t, tmux.CallSendEnter, "fast pending turn", func() (bool, string) {
		codexSubmissionStart(t, e.killEnv, r, "pending-main")
		a := storefix.ApplyAgentHook(t, e.st, r.ID, "Stop", "pending-main", storefix.HookAgent("codex"))
		return a.Applied, a.Reason
	})
	result, err := api.SendKeys(e.s, e.rec, e.env, api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: true})
	if err != nil || jsonOf(t, result) != "{}" || e.waits != 0 {
		t.Errorf("pending fast turn=%+v %v waits=%d; want immediate {}", result, err, e.waits)
	}
	if row := readinessRow(t, e.killEnv, r.ID); row.State != store.StateWaiting || row.TurnStarts != 1 {
		t.Errorf("fast turn row: state=%s starts=%d; want waiting/1", row.State, row.TurnStarts)
	}
	assertInputWrites(t, e.killEnv, r, skpText)
}

// b.jf1: changed authority and expired callers beat otherwise positive proof.
func TestSendKeysCodexWaitingSubmissionEvidence(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"life", "token", "session", "cancelled", "deadline", "old hook working"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			e := newSubmissionEnv(t)
			spec := codexSpec(store.StateWaiting, agentAlive, false, apitest.WithTurnStarts(4))
			spec.SessionID = "known-session"
			r := e.seedRow(t, spec)
			e.clock.Advance(time.Now().Sub(e.clock.Now()))
			// Default virtual transport costs 7s (two queries, paste and
			// Enter). Leave room for observation; the caller's deadline still
			// falls inside its 20s window and is reached by the read below.
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			e.env.Context = ctx
			deadline, _ := ctx.Deadline()
			// Model a retained old hook through the existing read override:
			// working is observable, but its turn_starts never advances.
			e.s.read = func(_ int, row api.Spawn) (api.Spawn, error) {
				if len(ordinaryEnters(e.killEnv)) != 1 || !e.clock.Now().Before(deadline) {
					t.Fatal("evidence read must follow Enter with caller budget remaining")
				}
				if mode == "old hook working" {
					row.State = store.StateWorking
					return row, nil
				}
				row.TurnStarts++
				switch mode {
				case "life":
					row.LifeNumber++
				case "token":
					row.Identity.Token = newToken()
				case "session":
					row.SessionID = "different-session"
				case "cancelled":
					cancel()
				case "deadline":
					e.clock.Advance(deadline.Sub(e.clock.Now()))
				}
				return row, nil
			}
			result, err := api.SendKeys(e.s, e.rec, e.env, api.SendKeysParams{InstanceID: r.ID, Text: skpText})
			if mode == "old hook working" {
				if err != nil || jsonOf(t, result) != "{}" {
					t.Errorf("retained-hook activity=%+v %v; want {}", result, err)
				}
			} else {
				assertSubmissionUnconfirmed(t, err, store.StateWaiting)
				if (mode == "cancelled" || mode == "deadline") && err != nil && !strings.Contains(err.Error(), "the call was cancelled or reached its deadline before submission was observed") {
					t.Errorf("cancellation reason=%v", err)
				}
			}
			if e.s.reads != 1 || e.waits != 0 {
				t.Errorf("submission reads/waits=%d/%d; want 1/0", e.s.reads, e.waits)
			}
			assertInputWrites(t, e.killEnv, r, skpText)
		})
	}
}

// b.jf1: neither a successful paste nor an uncertain Enter may be replayed.
func TestSendKeysCodexWaitingSubmissionTransportFailure(t *testing.T) {
	t.Parallel()
	for _, call := range []tmux.Call{tmux.CallSendText, tmux.CallSendEnter} {
		t.Run(string(call), func(t *testing.T) {
			t.Parallel()
			e := newSubmissionEnv(t)
			r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
			e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailTimeout, Times: 1}, call)
			err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: skpText})
			assertDeliveryError(t, err, map[tmux.Call]string{tmux.CallSendText: "partial_input_unconfirmed", tmux.CallSendEnter: "submission_unconfirmed"}[call], len(skpText), call == tmux.CallSendEnter)
			if err != nil && !strings.Contains(err.Error(), "Codex fallback paste transport failed:") {
				t.Errorf("transport reason=%v", err)
			}
			if e.s.reads != 0 || e.waits != 0 {
				t.Errorf("submission reads/waits=%d/%d after transport failure; want 0/0", e.s.reads, e.waits)
			}
			if got := len(e.rec.SocketCallsOf(tmux.CallSendText)); got != 1 {
				t.Errorf("paste calls=%d; want one attempt", got)
			}
		})
	}
}
