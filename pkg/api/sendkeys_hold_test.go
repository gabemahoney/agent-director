package api_test

// sendkeys_hold_test.go — b.146 step 2c at send-keys: a plain send-keys is
// held (ErrDialogMaybeOpen) while any permission request of the Spawn is not
// proven gone by Claude Code's hooks, whatever agent-director's own records
// say of it; a matching pane hash passes the hold and no other refusal; a
// Spawn with no request is never held. Proofs are recorded through the store
// as the agent's hooks record them (proveGone). Fixture:
// pane_answer_fixture_test.go.

import (
	"slices"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// holdClosure is one way agent-director's records close request A: what its
// delivery facts then read and since when they read closed.
type holdClosure struct {
	name     string
	close    func(t *testing.T, p *paEnv)
	delivery string
	pane     string
	since    func(p *paEnv, pr store.PermissionRow) time.Time
}

// holdClosures are the three records that are no proof (b.146 step 2c rule 1):
// the relay hook's ack, a pane answer sent through send-keys, and
// record-pane-answer.
var holdClosures = []holdClosure{
	{"acked by its relay hook (delivered)", r7Acked, api.DeliveryDelivered, "none",
		func(p *paEnv, _ store.PermissionRow) time.Time { return p.now }},
	{"answered at the pane (pane_answer sent)", func(t *testing.T, p *paEnv) {
		if err := p.sendKeys(p.answer(storefix.TestRequestTokenA, "allow", "1")); err != nil {
			t.Fatalf("pane answer: %v", err)
		}
	}, api.DeliveryFallenBack, "sent", func(_ *paEnv, pr store.PermissionRow) time.Time { return pr.DecidedAt }},
	{"recorded with record-pane-answer (pane_answer outside)", func(t *testing.T, p *paEnv) {
		p.paGoneLongAgo(t, storefix.TestRequestTokenA)
		if _, err := p.recordPaneAnswer(p.outside(storefix.TestRequestTokenA, "allow")); err != nil {
			t.Fatalf("record-pane-answer: %v", err)
		}
	}, api.DeliveryFallenBack, "outside", func(_ *paEnv, pr store.PermissionRow) time.Time { return pr.DecidedAt }},
}

// TestPlainSendKeysHeldUntilProven (b.146 step 2c rules 1, 2): once request A
// reads closed in agent-director's records (acked, answered at the pane, or
// recorded with record-pane-answer) it is still not proven gone, so a plain
// send-keys is ErrDialogMaybeOpen naming it with its delivery facts and since
// when it reads closed, nothing sent; a PostToolUse with another tool_use_id
// proves nothing; its own tool's PostToolUse, or the main agent's Stop, proves
// it gone and the same send-keys then types.
func TestPlainSendKeysHeldUntilProven(t *testing.T) {
	t.Parallel()
	tok := storefix.TestRequestTokenA
	// A Claude request is proven by its tool's PostToolUse or the main agent's
	// Stop. A Codex request has no tool_use_id and no tool_ran proof: only the
	// main agent's Interrupt (turn_end) proves it.
	type proofCase struct {
		name  string
		proof func() store.RequestProof
	}
	proofsOf := map[string][]proofCase{
		"claude": {{"its tool's PostToolUse", func() store.RequestProof { return toolRan(paToolUseID) }}, {"the main agent's Stop", turnEnd}},
		"codex":  {{"the main agent's Interrupt", turnEnd}},
	}
	for _, ag := range paInputAgents {
		for _, c := range holdClosures {
			for _, pf := range proofsOf[ag.name] {
				t.Run(ag.label(c.name+"/"+pf.name), func(t *testing.T) {
					t.Parallel()
					p := ag.env(t)
					c.close(t, p)
					since := c.since(p, p.request(t, tok))
					p.now = p.now.Add(time.Minute)
					if n := p.prove(t, toolRan("toolu_01OTHER")); n != 0 {
						t.Fatalf("another tool's PostToolUse proved %d; want none", n)
					}
					if p.isCodex() {
						// A Codex request records no tool_use_id, so no PostToolUse matches it.
						if n := p.prove(t, toolRan(paToolUseID)); n != 0 {
							t.Fatalf("a PostToolUse proved %d requests of a Codex row; want none (no tool_ran proof applies)", n)
						}
					}
					row, err := p.st.GetSpawn(p.r.ID)
					if err != nil {
						t.Fatalf("GetSpawn: %v", err)
					}

					held := p.sendKeysRun(p.plain("hi"))

					d := assertDialogMaybeOpen(t, held.err, tok, row.State)
					if len(held.calls) != 0 {
						t.Errorf("calls = %v; want none, nothing sent", paKinds(held.calls))
					}
					if d.Delivery != c.delivery || d.PaneAnswer != c.pane || d.UnprovenSince == nil || !d.UnprovenSince.Equal(since) {
						t.Errorf("err_details = %s; want delivery %s, pane_answer %s, unproven_since %v", jsonOf(t, d), c.delivery, c.pane, since)
					}
					if p.isCodex() {
						if d.ToolUseID != nil || d.ToolName != "Bash" {
							t.Errorf("err_details tool_use_id = %v, tool_name = %q; want null and Codex's Bash", d.ToolUseID, d.ToolName)
						}
						adviceAssertPhrase(t, held.err, "no Stop or Interrupt of the main agent after it for a request with no agent_id")
					}
					if pr := p.request(t, tok); pr.AwaitsAnswer() || pr.ProvenGone() {
						t.Fatalf("request A = %+v; want closed in agent-director's records, not proven gone", pr)
					}

					proof := pf.proof()
					if n := p.prove(t, proof); n != 1 {
						t.Fatalf("%s proved %d; want request A", pf.name, n)
					}
					p.assertTyped(t)
					if pr := p.request(t, tok); pr.ProvenGoneHow != proof.How {
						t.Errorf("request A proven_gone_how = %q; want %q", pr.ProvenGoneHow, proof.How)
					}
				})
			}
		}
	}
}

// TestDialogMaybeOpenNamesTheOldest (b.146 step 2c rule 2): with A and B
// acked and C acked and proven, ErrDialogMaybeOpen names A, the oldest, with
// B, and not C, in unproven_requests; once A is proven it names B. On a
// Cursor row, whose requests carry a tool_use_id: busy send covers Claude,
// whose plain send-keys admits a Message and is never held.
func TestDialogMaybeOpenNamesTheOldest(t *testing.T) {
	t.Parallel()
	tokA, tokB, tokC := storefix.TestRequestTokenA, storefix.TestRequestTokenB, storefix.TestRequestTokenC
	p := newPAEnvAgent(t, store.AgentCursor, "")
	p.seedRequest(t, tokB, "toolu_01B", relayEnvHook)
	p.seedRequest(t, tokC, "toolu_01C", relayEnvHook)
	for _, tok := range []string{tokA, tokB, tokC} {
		p.withPermissionWriter(t, func() {
			if ok, err := p.st.DecideRelayRequest(p.r.ID, tok, "allow", "", store.WriterProcessDecide, time.Time{}, store.DefaultLockWait); err != nil || !ok {
				t.Fatalf("decide %s = %v, %v", tok, ok, err)
			}
			if _, _, ok, err := p.st.AckRelayDecision(p.r.ID, tok, p.now, store.DefaultLockWait, nil); err != nil || !ok {
				t.Fatalf("ack %s = %v, %v", tok, ok, err)
			}
		})
	}
	p.proveCursorTool(t, tokC, "toolu_01C")
	state := p.columns(t, p.r.ID).State.(string) // the acked verdicts moved the Cursor row on

	assertDialogMaybeOpen(t, p.sendKeys(p.plain("hi")), tokA, state, tokB)
	adviceAssertPhrase(t, p.sendKeys(p.plain("hi")), "1 other request(s) of the spawn still hold the dialog")

	p.proveCursorTool(t, tokA, paToolUseID)
	assertDialogMaybeOpen(t, p.sendKeys(p.plain("hi")), tokB, state)
}

// TestPlainSendKeysHashPassesTheHold (b.146 step 2c rule 3): a plain send-keys
// whose expect_pane_sha256 matches the pane captured now is not held by an
// unproven request (it types; the request stays unproven); a stale hash is
// ErrPaneChanged with nothing sent; the hash passes no other refusal: a relay
// hook that may still answer is ErrSendKeysWhileRelayed and a fallen-back
// request ErrRelayFallenBack, before any tmux call. With no hash, a non-Cursor
// request owned by another launch token still holds (b.m8h): only a Cursor
// request of an earlier launch stops holding.
func TestPlainSendKeysHashPassesTheHold(t *testing.T) {
	t.Parallel()
	var earlierLaunch r7Step = func(t *testing.T, p *paEnv) {
		if err := apitest.SetPermissionFacts(p.dbPath, p.request(t, storefix.TestRequestTokenA).RequestID, apitest.PermissionOwner("0000000000000000", 0)); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name  string
		steps []r7Step
		hash  string // "pane": the pane's hash; "stale": an earlier pane's; "": none
		want  error
		calls []tmux.Call
	}{
		{"A acked, unproven, no hash", []r7Step{r7Acked}, "", api.ErrDialogMaybeOpen, nil},
		{"A acked, unproven, of an earlier launch, no hash", []r7Step{r7Acked, earlierLaunch}, "", api.ErrDialogMaybeOpen, nil},
		{"A acked, unproven, the pane's hash", []r7Step{r7Acked}, "pane", nil,
			paneHashSendCalls},
		{"A acked, unproven, a stale hash", []r7Step{r7Acked}, "stale", api.ErrPaneChanged, paneReadCalls},
		{"A's relay hook alive, the pane's hash", []r7Step{r7HookAlive}, "pane", api.ErrSendKeysWhileRelayed, nil},
		{"A fallen back, the pane's hash", nil, "pane", api.ErrRelayFallenBack, nil},
	}
	for _, ag := range paInputAgents {
		for _, tc := range cases {
			t.Run(ag.label(tc.name), func(t *testing.T) {
				t.Parallel()
				p := ag.env(t)
				for _, step := range tc.steps {
					step(t, p)
				}
				params := p.plain("hi")
				switch tc.hash {
				case "pane":
					params.ExpectPaneSHA256 = p.hash()
				case "stale":
					params.ExpectPaneSHA256 = p.hash()
					p.setPane("the pane changed\n")
				}

				run := p.sendKeysRun(params)

				if tc.want == nil {
					if run.err != nil {
						t.Fatalf("send-keys = %v; want it typed", run.err)
					}
				} else {
					assertOneSentinel(t, run.err, tc.want)
				}
				if !slices.Equal(paKinds(run.calls), tc.calls) {
					t.Errorf("calls = %v; want %v", paKinds(run.calls), tc.calls)
				}
				if pr := p.request(t, storefix.TestRequestTokenA); pr.ProvenGone() {
					t.Errorf("request A proven gone at %v; want the hash to prove nothing", pr.ProvenGoneAt)
				}
			})
		}
	}
}

// TestNoPermissionRequestNeverHeld (b.146 step 2c rule 5, NeverHeldNoRequest):
// a relay-on row with no permission request is never held, in any live state;
// nor is one whose every request is proven gone. On Codex rows, whose plain
// text goes by guarded paste: a covered Claude row's admits a Message.
func TestNoPermissionRequestNeverHeld(t *testing.T) {
	t.Parallel()
	for _, state := range []string{store.StateWaiting, store.StateWorking, store.StateAskUser, store.StateCheckPermission} {
		t.Run("no request, "+state, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			e.rowAgent = store.AgentCodex
			r := e.seedRow(t, killRowSpec{State: state, RelayOn: true})
			if state == store.StateWaiting {
				e.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
					a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
					return a.Applied, a.Reason
				})
			}

			run := runVerb(e, func() (api.SendKeysResult, error) {
				return e.sendKeys(api.SendKeysParams{InstanceID: r.ID, Text: "go"})
			})

			if run.err != nil || !slices.Equal(paKinds(run.calls), codexPasteCalls) {
				t.Errorf("send-keys = %v, calls %v; want it typed", run.err, paKinds(run.calls))
			}
		})
	}
	t.Run("every request proven gone", func(t *testing.T) {
		t.Parallel()
		p := newCodexPAEnv(t)
		r7Acked(t, p)
		p.prove(t, turnEnd())
		p.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
			a := storefix.ApplyAgentHook(t, p.st, p.r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
			return a.Applied, a.Reason
		})
		if run := p.sendKeysRun(p.plain("go")); run.err != nil || !slices.Equal(paKinds(run.calls), codexPasteCalls) {
			t.Errorf("send-keys = %v, calls %v; want it typed", run.err, paKinds(run.calls))
		}
	})
}

// Unknown origin uses a NULL child ID and explicit false; closed records never upgrade it.
func TestUnknownOriginHoldAfterReopen(t *testing.T) {
	// Serial: deadline-sensitive real authenticated synthetic proof is not a concurrency requirement.
	// Cursor rows: busy send covers Claude, whose send-keys and pause type
	// nothing, and a Codex request has no tool_use_id for the proofs below.
	for _, agent := range []string{"cursor"} {
		for _, closure := range holdClosures {
			t.Run(agent+"/"+closure.name, func(t *testing.T) {
				no := false
				p := newPAEnvAgent(t, agent, "", &no)

				if closure.pane == "outside" {
					p.paGoneLongAgo(t, storefix.TestRequestTokenA)
					stale := p.outside(storefix.TestRequestTokenA, "allow")
					p.setPane("changed before claim\n")
					_, err := p.recordPaneAnswer(stale)
					assertOneSentinel(t, err, api.ErrPaneChanged)
					if request := p.request(t, storefix.TestRequestTokenA); request.Decision != "" || request.MainTurnEndEligible || request.ProvenGone() {
						t.Fatal("stale pane claim changed request")
					}
				}
				closure.close(t, p)
				// Close the seed connection so every API/proof/reader uses restart facts.
				if err := p.st.Close(); err != nil {
					t.Fatal(err)
				}
				reopened, err := store.Open(p.dbPath)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				storefix.RegisterStorePath(t, reopened, p.dbPath)
				p.st, p.store.st, p.sks = reopened, reopened, reopened
				tok := storefix.TestRequestTokenA
				before := p.request(t, tok)
				if before.AgentID != "" || before.MainTurnEndEligible || before.ProvenGone() {
					t.Fatalf("unknown request %+v", before)
				}
				if n := p.prove(t, turnEnd()); n != 0 {
					t.Fatalf("main turn proved unknown: %d", n)
				}
				run := p.sendKeysRun(p.plain("hi"))
				assertDialogMaybeOpen(t, run.err, tok, store.StateCheckPermission)
				if len(run.calls) != 0 {
					t.Fatal("held plain send typed")
				}
				pause := p.pauseRun(t, false)
				if pause.err == nil || len(pause.calls) != 0 {
					t.Fatalf("held pause %v %v", pause.err, pause.calls)
				}

				hashed := p.plain("hi")
				hashed.ExpectPaneSHA256 = p.hash()
				p.setPane("changed after capture\n")
				hashedRun := p.sendKeysRun(hashed)
				assertOneSentinel(t, hashedRun.err, api.ErrPaneChanged)
				if !slices.Equal(paKinds(hashedRun.calls), paneReadCalls) {
					t.Fatal("stale hash sent keys")
				}
				hashed.ExpectPaneSHA256 = p.hash()
				hashedRun = p.sendKeysRun(hashed)
				if hashedRun.err != nil {
					t.Fatalf("matching hash %v", hashedRun.err)
				}
				if after := p.request(t, tok); after.MainTurnEndEligible || after.ProvenGone() {
					t.Fatal("pane/decision inferred proof")
				}
				other := storefix.TestRequestTokenB
				p.seedRequest(t, other, "independent-tool", relayEnvHook)
				p.withPermissionWriter(t, func() {
					if ok, err := p.st.DecideRelayRequest(p.r.ID, other, "deny", "", "", time.Time{}, store.DefaultLockWait); err != nil || !ok {
						t.Fatalf("independent decision %v %v", ok, err)
					}
					if _, _, ok, err := p.st.AckRelayDecision(p.r.ID, other, p.now, store.DefaultLockWait, nil); err != nil || !ok {
						t.Fatalf("independent ack %v %v", ok, err)
					}
				})
				if agent == store.AgentCursor {
					if n := p.prove(t, toolRan(paToolUseID)); n != 0 {
						t.Fatalf("generic Cursor proof released %d", n)
					}
					p.proveCursorTool(t, tok, "other-tool")
					if p.request(t, tok).ProvenGone() {
						t.Fatal("unmatched Cursor tool released hold")
					}
					p.proveCursorTool(t, other, paToolUseID)
					if p.request(t, tok).ProvenGone() || p.request(t, other).ProvenGone() {
						t.Fatal("mismatched Cursor token/tool pair released hold")
					}
					p.proveCursorTool(t, tok, paToolUseID)
				} else if n := p.prove(t, toolRan(paToolUseID)); n != 1 {
					t.Fatalf("matching execution %d", n)
				}
				if pr := p.request(t, tok); pr.ProvenGoneHow != store.ProvenGoneToolRan || pr.MainTurnEndEligible {
					t.Fatalf("matching proof changed origin: %+v", pr)
				}
				// No request holds the row now (other is a delivered deny), so the
				// Cursor proof moved it to working, as Claude PostToolUse would; the
				// Claude branch applies no hook.
				wantState := store.StateCheckPermission
				if agent == store.AgentCursor {
					wantState = store.StateWorking
				}
				assertDialogMaybeOpen(t, p.sendKeys(p.plain("hi")), other, wantState)
				if agent == store.AgentCursor {
					p.proveCursorTool(t, other, "independent-tool")
				} else if n := p.prove(t, toolRan("independent-tool")); n != 1 {
					t.Fatalf("independent execution %d", n)
				}
				run = p.sendKeysRun(p.plain("hi"))
				if run.err != nil || !slices.Equal(paKinds(run.calls), paneSendCalls) {
					t.Fatalf("valid proof did not release %v %v", run.err, run.calls)
				}
			})
		}
	}
}

// b.n2z: a same-second turn end releases a denied main request's dialog hold
// for both plain send-keys and pause. Equality, later admission, live relay
// and unanswered fallback retain their distinct refusals (no pane hash used).
func TestSameSecondTurnEndReleasesSendKeysAndPause(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"send-keys", "pause"} {
		for _, tc := range []struct {
			name           string
			admittedMS     int
			answered, live bool
			wantProof      int64
			wantErr        error
		}{
			{"denied before start", 100, true, false, 1, nil},
			{"denied at start", 200, true, false, 0, api.ErrDialogMaybeOpen},
			{"denied after start", 300, true, false, 0, api.ErrDialogMaybeOpen},
			{"unanswered fallback before start", 100, false, false, 1, api.ErrRelayFallenBack},
			{"live relay before start", 100, true, true, 1, api.ErrSendKeysWhileRelayed},
		} {
			t.Run(operation+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				p := newCodexPAEnv(t)
				tok := storefix.TestRequestTokenA
				pr := p.request(t, tok)
				base := p.now.Truncate(time.Second)
				if err := apitest.SetPermissionFacts(p.dbPath, pr.RequestID,
					apitest.PermissionTimes(base, base.Add(time.Duration(tc.admittedMS)*time.Millisecond), base.Add(time.Hour),
						pr.HookGoneAt, pr.FallbackAt, pr.FallbackBasis)); err != nil {
					t.Fatal(err)
				}
				p.now = base.Add(time.Second)
				if tc.answered {
					p.withPermissionWriter(t, func() {
						if ok, err := p.st.DecideRelayRequest(p.r.ID, tok, "deny", store.DecisionReasonOperator,
							store.WriterProcessDecide, time.Time{}, store.DefaultLockWait); err != nil || !ok {
							t.Fatalf("deny = %v, %v", ok, err)
						}
						if _, _, ok, err := p.st.AckRelayDecision(p.r.ID, tok, p.now, store.DefaultLockWait, nil); err != nil || !ok {
							t.Fatalf("ack deny = %v, %v", ok, err)
						}
					})
				}
				if tc.live {
					r7HookAlive(t, p)
				}
				proof := store.RequestProof{How: store.ProvenGoneTurnEnd, RecordedBefore: base.Add(200 * time.Millisecond), At: p.now}
				if n := p.prove(t, proof); n != tc.wantProof {
					t.Errorf("turn-end proof count = %d; want %d", n, tc.wantProof)
				}
				if a := apitest.ApplyAgentHook(t, p.dbPath, p.r.ID, "Interrupt", "", apitest.HookAgent(store.AgentCodex)); !a.Applied {
					t.Fatalf("Interrupt not applied: %s", a.Reason)
				}
				pr = p.request(t, tok)
				wantHow := ""
				if tc.wantProof == 1 {
					wantHow = store.ProvenGoneTurnEnd
				}
				if pr.ProvenGoneHow != wantHow || pr.ProvenGone() != (tc.wantProof == 1) || pr.AwaitsAnswer() == tc.answered {
					t.Errorf("request proof/answer = %v/%q/%v; want %v/%q/%v", pr.ProvenGone(), pr.ProvenGoneHow,
						pr.AwaitsAnswer(), tc.wantProof == 1, wantHow, !tc.answered)
				}
				if tc.answered && (pr.Decision != "deny" || pr.DeliveredAt.IsZero() || pr.ToolUseID != "") {
					t.Fatalf("request = %+v; want a delivered deny with no tool_use_id", pr)
				}
				if tc.wantErr != nil {
					var err error
					if operation == "pause" {
						run := p.pauseRun(t, false)
						err = run.err
						if len(run.calls) != 0 {
							t.Errorf("held pause made %d tmux calls; want 0", len(run.calls))
						}
					} else {
						run := p.sendKeysRun(p.plain("hi"))
						err = run.err
						if len(run.calls) != 0 {
							t.Errorf("held send-keys made %d tmux calls; want 0", len(run.calls))
						}
					}
					assertOneSentinel(t, err, tc.wantErr)
					if tc.wantErr == api.ErrDialogMaybeOpen {
						assertDialogMaybeOpen(t, err, tok, store.StateWaiting)
					}
					return
				}
				if operation == "pause" {
					p.endAfterEnter(t, p.r)
					if run := p.pauseRun(t, false); run.err != nil {
						t.Fatalf("pause after same-second turn end: %v", run.err)
					}
					p.assertExitDelivered(t, p.r.Socket, p.r.Spawn.Identity.PaneID)
					pauAssertState(t, p.killEnv, p.r.ID, store.StateEnded)
				} else {
					p.assertTyped(t)
				}
			})
		}
	}
}
