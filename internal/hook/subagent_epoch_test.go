package hook_test

// b.o7x: exercise the real relay consumer after unrelated main-agent hooks,
// including a verdict committed before the bump and the hook's timeout deny.

import (
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

const epochChildPermission = `{"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"ls"},"agent_id":"epoch-child"}`
const epochIdle = `{"hook_event_name":"Notification","notification_type":"idle_prompt"}`
const epochAsk = `{"hook_event_name":"PreToolUse","tool_name":"AskUserQuestion"}`

// epochMainHook shares the relay's injected clock and parent evidence, with
// a start beyond the request's real whole-second proof cutoff.
func epochMainHook(t *testing.T, st *store.Store, hc hook.HandleConfig, payload string) {
	t.Helper()
	hc.Start = onlyRequest(t, st, hc.Env("AGENT_DIRECTOR_INSTANCE_ID")).CreatedAt.Add(time.Second)
	hc.RelayHookGone = func(store.PermissionRow) bool { return false }
	if out, _ := fireRelay(t, st, hc, payload); out != "" {
		t.Fatalf("main hook output = %q; want empty", out)
	}
}

func epochView(hc hook.HandleConfig) api.RelayView {
	pc := procfix.New()
	pc.Set(relayHookSelf.PID, procfix.Alive(relayHookSelf.Starttime))
	return api.RelayView{Procs: pc, PIDNamespace: func() (string, bool) { return relayHookSelf.PIDNamespace, true }, Now: hc.Now, Window: time.Hour}
}

func epochDecide(t *testing.T, st *store.Store, hc hook.HandleConfig, id, token, verdict string) {
	t.Helper()
	// The caller returns before this same-thread relay resumes polling.
	// A zero wait bound avoids a real sleep while preserving the public API.
	var noWait int64
	res, err := api.Decide(st, epochView(hc),
		api.DecideParams{InstanceID: id, RequestToken: token, Decision: verdict, MaxWaitMs: &noWait})
	if err != nil || res.Delivery != api.DeliveryNotConfirmed {
		t.Fatalf("caller verdict before hook ack = %+v, %v; want not_confirmed", res, err)
	}
}

func TestSubagentEpochRelayAcrossMainHooks(t *testing.T) {
	for _, tc := range []struct {
		name, agent, event, state string
		bumps                     int64
		later                     bool
	}{
		{name: "Claude Stop", agent: "claude", event: `{"hook_event_name":"Stop"}`, state: store.StateWaiting, bumps: 1},
		{name: "Claude AskUserQuestion", agent: "claude", event: epochAsk, state: store.StateAskUser, bumps: 1},
		{name: "Claude idle held", agent: "claude", event: epochIdle, state: store.StateCheckPermission},
		{name: "Claude later main request", agent: "claude", event: `{"hook_event_name":"Stop"}`, state: store.StateCheckPermission, bumps: 2, later: true},
		{name: "Codex Stop", agent: "codex", event: `{"hook_event_name":"Stop"}`, state: store.StateWaiting, bumps: 1},
		{name: "Codex Interrupt", agent: "codex", event: `{"hook_event_name":"Interrupt"}`, state: store.StateWaiting, bumps: 1},
	} {
		for _, mode := range []string{"deny after bump", "allow before bump", "timeout"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				run := func(t *testing.T) {
					const id = "epoch-relay"
					st, _ := cxRelayRow(t, id, tc.agent, store.StateWorking)
					hc := relayHC(id, cxRelayParent(t, st, id, tc.agent), 15*time.Second)
					hc.Agent = tc.agent
					clock := hookClock(t, hc)
					var admitted store.PermissionRow
					atSleep(t, hc, 1, func() {
						admitted = onlyRequest(t, st, id)
						clock.Advance(time.Second) // turn-end must cover the request
						if mode == "allow before bump" {
							epochDecide(t, st, hc, id, admitted.RequestToken, "allow")
						}
						epochMainHook(t, st, hc, tc.event)
						if tc.later {
							epochMainHook(t, st, hc, `{"hook_event_name":"UserPromptSubmit"}`)
							if got := mustGetSpawn(t, st, id).State; got != store.StateWaiting {
								t.Fatalf("unacked child no longer holds working: %s", got)
							}
							storefix.SeedRelayRequest(t, st, id, store.RelayRequest{RequestToken: storefix.TestRequestTokenB,
								ToolName: "Bash", ToolInput: `{}`, Hook: relayHookSelf, SettledAt: hc.Now().Add(time.Hour)})
						}
						row := mustGetSpawn(t, st, id)
						if row.State != tc.state || row.PermissionEpoch != admitted.OwnerPermissionEpoch+tc.bumps {
							t.Fatalf("main hooks left state=%s epoch=%d; want %s, admission %d + %d", row.State, row.PermissionEpoch, tc.state, admitted.OwnerPermissionEpoch, tc.bumps)
						}
						pr, err := st.GetPermissionRequest(id, admitted.RequestToken)
						if err != nil || pr.ProvenGone() || !pr.ClosedAt.IsZero() {
							t.Fatalf("main hooks retired child: %+v, %v", pr, err)
						}
						if mode == "deny after bump" {
							epochDecide(t, st, hc, id, admitted.RequestToken, "deny")
						}
					})
					before := len(readTrailLines(t, trailFile()))
					out, _ := fireRelay(t, st, hc, epochChildPermission)
					verdict, reason, origin := "deny", store.DecisionReasonOperator, store.DecisionOriginCaller
					if mode == "allow before bump" {
						verdict, reason = "allow", ""
					} else if mode == "timeout" {
						reason, origin = "", store.DecisionOriginTimeout
					}
					if want := hook.EncodeDecision(hook.EventNamePermissionRequest, verdict, reason) + "\n"; out != want {
						t.Errorf("exact relay output = %q; want one envelope %q", out, want)
					}
					pr, err := st.GetPermissionRequest(id, admitted.RequestToken)
					wantReason := reason
					if mode == "timeout" {
						wantReason = store.DecisionReasonTimeout
					}
					if err != nil || pr.Decision != verdict || pr.DecisionReason != wantReason || pr.DecisionOrigin != origin || pr.ResponseState != store.ResponseRelayClaimed || pr.DeliveredAt.IsZero() || pr.ProvenGone() || !pr.ClosedAt.IsZero() || pr.OwnerPermissionEpoch != admitted.OwnerPermissionEpoch {
						t.Errorf("durable response = %+v, %v; want %s/%s/%s, acked, original owner and no proof", pr, err, verdict, wantReason, origin)
					}
					gp, err := api.GetPermission(st, epochView(hc), api.GetPermissionParams{RequestToken: admitted.RequestToken})
					if err != nil || gp.Delivery != api.DeliveryDelivered || gp.ProvenGoneAt != nil {
						t.Errorf("GetPermission after emission = %+v, %v", gp, err)
					}
					if n := len(linesAfter(t, before, "ad.resume.observed", id)); n != 1 {
						t.Errorf("resume emissions = %d; want exactly one", n)
					}
					if tc.later {
						other, err := st.GetPermissionRequest(id, storefix.TestRequestTokenB)
						if err != nil || other.Decision != "" || !other.DeliveredAt.IsZero() {
							t.Errorf("earlier child affected next main request: %+v, %v", other, err)
						}
					}
					if _, _, ok, err := st.AckRelayDecision(id, pr.RequestToken, hc.Now(), store.DefaultLockWait, nil); err != nil || ok {
						t.Errorf("repeated ack = %v, %v; want false", ok, err)
					}
				}
				if mode == "timeout" {
					// b.zgv: the real timeout COMMIT must not spend its budget on scheduler stalls.
					synctest.Test(t, run)
				} else {
					run(t)
				}
			})
		}
	}
}

// b.m3k: a slow real insert must not invalidate the main Stop proof fixture.
func TestSubagentEpochMainStopProofAfterLateInsert(t *testing.T) {
	const id = "epoch-late-insert"
	st, _ := cxRelayRow(t, id, store.AgentClaude, store.StateWorking)
	parent := agentParent(t, st, id)

	// SQLite uses the real clock. Put the relay clock behind it so the real
	// insert lands beyond the old virtual Stop cutoff without waiting.
	hc := relayHC(id, parent, 10*time.Second)
	clock := hookClock(t, hc)
	clock.Advance(-2 * time.Second)
	base := hc.Now()

	atSleep(t, hc, 1, func() {
		admitted := onlyRequest(t, st, id)
		clock.Advance(time.Second)
		oldCutoff := hc.Now().Truncate(time.Second)
		if !admitted.CreatedAt.After(base.Truncate(time.Second)) || admitted.CreatedAt.Before(oldCutoff) {
			t.Fatalf("late insert did not reproduce clock mismatch: base=%s created_at=%s old_cutoff=%s", base, admitted.CreatedAt, oldCutoff)
		}
		epochMainHook(t, st, hc, `{"hook_event_name":"Stop"}`)
		pr := onlyRequest(t, st, id)
		if !pr.ProvenGone() || pr.ProvenGoneHow != store.ProvenGoneTurnEnd {
			t.Fatalf("Stop did not prove late-inserted main request gone: %+v", pr)
		}
	})
	if out, _ := fireRelay(t, st, hc, relayPayload); out != "" {
		t.Errorf("retired request emitted %q; want no bytes", out)
	}
	if pr := onlyRequest(t, st, id); pr.ProvenGoneHow != store.ProvenGoneTurnEnd {
		t.Fatalf("relay did not retain turn_end proof: %+v", pr)
	}
}

func TestSubagentEpochRelayRetirementStillSilent(t *testing.T) {
	for _, retirement := range []string{"main Stop proof", "child session replacement", "child closure"} {
		for _, decided := range []bool{false, true} {
			name := retirement + "/timeout"
			if decided {
				name = retirement + "/verdict before retirement"
			}
			t.Run(name, func(t *testing.T) {
				const id = "epoch-retired"
				st, path := cxRelayRow(t, id, store.AgentClaude, store.StateWorking)
				hc := relayHC(id, agentParent(t, st, id), 10*time.Second)
				payload := epochChildPermission
				if retirement == "main Stop proof" {
					payload = relayPayload
				}
				var token string
				atSleep(t, hc, 1, func() {
					token = onlyRequest(t, st, id).RequestToken
					hookClock(t, hc).Advance(time.Second)
					if decided {
						epochDecide(t, st, hc, id, token, "allow")
					}
					epochMainHook(t, st, hc, `{"hook_event_name":"Stop"}`)
					switch retirement {
					case "child session replacement":
						if got := apitest.ApplyAgentHook(t, path, id, "SessionStart", "replacement"); !got.Applied {
							t.Fatalf("replace session: %+v", got)
						}
					case "child closure":
						row := mustGetSpawn(t, st, id)
						if _, result, err := st.MarkMissingIfSameLife(id, row.Snapshot); err != nil || result != store.CondApplied {
							t.Fatalf("close: %v, %v", result, err)
						}
					}
					pr, err := st.GetPermissionRequest(id, token)
					if err != nil {
						t.Fatal(err)
					}
					row := mustGetSpawn(t, st, id)
					if row.PermissionEpoch <= pr.OwnerPermissionEpoch {
						t.Fatalf("retirement did not advance epoch: row=%+v request=%+v", row, pr)
					}
					switch retirement {
					case "main Stop proof":
						if pr.ProvenGoneHow != store.ProvenGoneTurnEnd {
							t.Fatalf("Stop did not prove main request gone: %+v", pr)
						}
					case "child session replacement":
						if row.SessionID != "replacement" || row.SessionID == pr.OwnerSessionID {
							t.Fatalf("session did not replace request owner: row=%+v request=%+v", row, pr)
						}
					case "child closure":
						if pr.ClosedAt.IsZero() {
							t.Fatalf("request was not closed: %+v", pr)
						}
					}
				})
				before := len(readTrailLines(t, trailFile()))
				if out, _ := fireRelay(t, st, hc, payload); out != "" {
					t.Errorf("retired request emitted %q; want no bytes", out)
				}
				pr, err := st.GetPermissionRequest(id, token)
				if err != nil || !pr.DeliveredAt.IsZero() || pr.ResponseState != "" {
					t.Errorf("retirement granted an ack: %+v, %v", pr, err)
				}
				if n := len(linesAfter(t, before, "ad.resume.observed", id)); n != 0 {
					t.Errorf("retired request emitted %d resume events", n)
				}
			})
		}
	}
}

func TestSubagentEpochIdleNotificationAfterDelivery(t *testing.T) {
	const id = "epoch-idle"
	st, _ := cxRelayRow(t, id, store.AgentClaude, store.StateWorking)
	hc := relayHC(id, agentParent(t, st, id), 10*time.Second)
	atSleep(t, hc, 1, func() { decideOnly(t, st, id, "allow") })
	if out, _ := fireRelay(t, st, hc, epochChildPermission); out != hook.EncodeDecision(hook.EventNamePermissionRequest, "allow", "")+"\n" {
		t.Fatalf("initial delivery = %q", out)
	}
	admitted := onlyRequest(t, st, id)
	hookClock(t, hc).Advance(time.Second)
	epochMainHook(t, st, hc, `{"hook_event_name":"PreToolUse","tool_name":"Bash"}`)
	if got := mustGetSpawn(t, st, id).State; got != store.StateWorking {
		t.Fatalf("delivered child still holds working: %s", got)
	}
	epochMainHook(t, st, hc, epochIdle)
	row := mustGetSpawn(t, st, id)
	pr := onlyRequest(t, st, id)
	if row.State != store.StateWaiting || row.PermissionEpoch != admitted.OwnerPermissionEpoch+2 || pr.ProvenGone() || pr.OwnerPermissionEpoch != admitted.OwnerPermissionEpoch {
		t.Fatalf("idle Notification changed child proof/owner or did not bump state: row=%+v request=%+v", row, pr)
	}
}

// b.5td: an obsolete S1 request cannot answer or hold S2's working hooks;
// a child still owned by S1 remains answerable after its parent's Stop.
func TestPermissionRowHoldAcrossSessionChange(t *testing.T) {
	for _, agent := range []string{store.AgentClaude, store.AgentCodex} {
		for _, tc := range []struct {
			name, payload string
			child, change bool
		}{
			{"child session replaced", epochChildPermission, true, true},
			{"main session replaced", relayPayload, false, true},
			{"child same session control", epochChildPermission, true, false},
		} {
			t.Run(agent+"/"+tc.name, func(t *testing.T) {
				const id, s1, s2 = "session-hold", "s1-before-clear", "s2-after-clear"
				st, path := ssgSeed(t, id, store.StateWorking, s1, apitest.WithAgent(agent), apitest.WithRelayMode("on"))
				hc := relayHC(id, cxRelayParent(t, st, id, agent), 10*time.Second)
				clock := hookClock(t, hc)
				start := hc.Now()
				// epochView knows only the relay's PID. Using it for Get would
				// mark the seeded agent missing and vacuously release the hold.
				view := api.RelayView{Now: hc.Now, Window: time.Hour}
				var admitted store.PermissionRow
				checkState := func(step, state, session string) {
					t.Helper()
					row := mustGetSpawn(t, st, id)
					got, err := api.Get(st, view, id)
					if err != nil {
						t.Fatalf("%s: Get: %v", step, err)
					}
					pr := onlyRequest(t, st, id)
					if row.State == store.StateMissing || got.State == store.StateMissing || mustGetSpawn(t, st, id).State == store.StateMissing ||
						pr.DecisionReason == "find_missing" || !pr.ClosedAt.IsZero() {
						t.Fatalf("%s: fixture lost its live row: state=%s/%s request=%+v", step, row.State, got.State, pr)
					}
					if row.SessionID != session || row.State != state || got.State != state {
						t.Errorf("%s: session=%s store/Get=%s/%s; want %s %s/%s", step, row.SessionID, row.State, got.State, session, state, state)
					}
					if tc.child && (len(got.UnprovenRequests) != 1 || got.UnprovenRequests[0].RequestToken != admitted.RequestToken) {
						t.Errorf("%s: lost unproven child history: %+v", step, got.UnprovenRequests)
					}
				}
				checkRequest := func(delivered bool, proof string) {
					t.Helper()
					pr := onlyRequest(t, st, id)
					if pr.OwnerSessionID != s1 || pr.OwnerLaunchToken != admitted.OwnerLaunchToken ||
						pr.OwnerLifeNumber != admitted.OwnerLifeNumber || pr.OwnerPermissionEpoch != admitted.OwnerPermissionEpoch {
						t.Errorf("request owner rebased: before=%+v after=%+v", admitted, pr)
					}
					if !pr.ClosedAt.IsZero() || pr.ProvenGone() != (proof != "") || pr.ProvenGoneHow != proof || pr.PaneAnswer != store.PaneAnswerNone {
						t.Errorf("request proof/close changed: %+v; want only proof %q", pr, proof)
					}
					if delivered {
						if pr.Decision != "allow" || pr.DecisionOrigin != store.DecisionOriginCaller || pr.DecisionReason != "" ||
							pr.DecidedAt.IsZero() || pr.DeliveredAt.IsZero() || pr.ResponseState != store.ResponseRelayClaimed {
							t.Errorf("control lacks allow delivery: %+v", pr)
						}
					} else if pr.Decision != "" || pr.DecisionReason != "" || pr.DecisionOrigin != "" ||
						!pr.DecidedAt.IsZero() || !pr.DeliveredAt.IsZero() || pr.ResponseState != "" {
						t.Errorf("obsolete request acquired a verdict/ack: %+v", pr)
					}
				}
				mainHook := func(event, session string) {
					t.Helper()
					epochMainHook(t, st, hc, fmt.Sprintf(`{"hook_event_name":%q,"session_id":%q,"transcript_path":%q,"tool_name":"Bash"}`,
						event, session, "/x/"+session+".jsonl"))
				}
				refuse := func() {
					t.Helper()
					var noWait int64
					_, err := api.Decide(st, epochView(hc), api.DecideParams{InstanceID: id, RequestToken: admitted.RequestToken,
						Decision: "allow", MaxWaitMs: &noWait})
					if !errors.Is(err, store.ErrNoOpenPermissionRequest) {
						t.Errorf("obsolete decide = %v; want ErrNoOpenPermissionRequest", err)
					}
				}
				atSleep(t, hc, 1, func() {
					admitted = onlyRequest(t, st, id)
					if admitted.OwnerSessionID != s1 || (admitted.AgentID != "") != tc.child || !admitted.AwaitsAnswer() {
						t.Fatalf("request did not enter under S1: %+v", admitted)
					}
					checkState("S1 request admitted", store.StateCheckPermission, s1)
					clock.Advance(time.Second)
					if tc.child {
						mainHook("Stop", s1)
						checkState("S1 Stop", store.StateWaiting, s1)
						checkRequest(false, "")
					}
					if tc.change {
						if got := apitest.ApplyAgentHook(t, path, id, "SessionStart", s2, apitest.HookAgent(agent)); !got.Applied {
							t.Fatalf("SessionStart S2: %+v", got)
						}
						checkState("S2 recorded", store.StateWaiting, s2)
						refuse()
					} else {
						mainHook("UserPromptSubmit", s1)
						checkState("current child still holds", store.StateWaiting, s1)
						epochDecide(t, st, hc, id, admitted.RequestToken, "allow")
					}
				})
				out, _ := fireRelay(t, st, hc, tc.payload)
				wantOutput := ""
				if !tc.change {
					wantOutput = hook.EncodeDecision(hook.EventNamePermissionRequest, "allow", "") + "\n"
				}
				if out != wantOutput {
					t.Errorf("relay output = %q; want exactly %q", out, wantOutput)
				}
				if tc.change && hc.Now().Sub(start) < hc.RelayTimeout-3*time.Second {
					t.Errorf("obsolete relay returned before its timeout: elapsed=%s", hc.Now().Sub(start))
				}
				checkRequest(!tc.change, "")
				session := s1
				if tc.change {
					session = s2
				}
				for _, event := range []string{"UserPromptSubmit", "PreToolUse"} {
					mainHook(event, session)
					checkState(event, store.StateWorking, session)
					checkRequest(!tc.change, "")
				}
				mainHook("Stop", session)
				checkState("later Stop", store.StateWaiting, session)
				proof := ""
				if !tc.child {
					proof = store.ProvenGoneTurnEnd // existing main-request proof remains unchanged
				}
				checkRequest(!tc.change, proof)
				mainHook("UserPromptSubmit", session)
				checkState("next prompt", store.StateWorking, session)
				if tc.change {
					refuse()
				}
				checkRequest(!tc.change, proof)
			})
		}
	}
}
