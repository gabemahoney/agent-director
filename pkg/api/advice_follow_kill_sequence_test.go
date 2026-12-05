package api_test

// advice_follow_kill_sequence_test.go: b.fji literal-follow tests for the
// live-row sequence in kill's Description (advice inventory C11), run
// through one Client on the kill fixture's virtual clock: rows made by real spawns and resumes where a launch matters,
// each sequence step taken as written.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
)

// advKillPace is the sequence's "about 5 s" between sweep runs and after step 4's kill.
const advKillPace = 5 * time.Second

// advKillSteps are the six steps of the live-row sequence, word for word.
var advKillSteps = []string{
	"1. kill and check the result; on an error follow its class.",
	"2. If pending, wait until its launch start (status) plus the pending grace period (60 s unless configured); inside it, wait and check again, never escalate.",
	"3. Run sweep, then check status; repeat about 5 s apart until ended or missing, at most three runs.",
	"4. Still live: kill once more, wait about 5 s, run sweep once more and check.",
	"5. Still live: escalate to a human.",
	"6. Then resume the row if it has a session id and the caller wants the conversation back; otherwise spawn with reuse_finished (--reuse-finished on the CLI) and the row's agent, which get shows; callers whose ids agent-director mints spawn fresh. For Claude, state delivery busy_send or typed in the Template or on the call.",
}

// advKillScene is a row to end and relaunch: its id and what happens in the
// world right after the sequence's first kill (nil: nothing).
type advKillScene struct {
	id             string
	afterFirstKill func()
}

// advKillAgentExitsAtKill makes the agent pane of id's current launch exit
// when its pane is killed.
func advKillAgentExitsAtKill(t *testing.T, e *killEnv, id string) {
	t.Helper()
	row, err := e.st.GetSpawn(id)
	if err != nil || row.Identity.PanePID <= 0 {
		t.Fatalf("GetSpawn(%s) = pane pid %d, %v; want a recorded pane", id, row.Identity.PanePID, err)
	}
	e.setAfterCall(tmux.CallKillPane, procfix.Gone(), row.Identity.PanePID)
}

// advKillServer binds a server on e's default socket holding a bystander session.
func advKillServer(t *testing.T, e *killEnv) {
	t.Helper()
	srv := killRow{Socket: e.defaultSocket}
	e.ensureServer(&srv)
	e.seedBystander(t, srv.Socket)
	e.syncServers()
}

// advKillTrust is a new CLAUDE_CONFIG_DIR for a spawn's pre-trust.
func advKillTrust(t *testing.T) map[string]string {
	return seedTrustConfig(t, t.TempDir(), trustLacksEntry).extraEnv()
}

// advKillLive is a waiting row with a session id, its agent running in its own session.
func advKillLive(t *testing.T, e *killEnv, _ *api.Client) advKillScene {
	t.Helper()
	r := e.seedResumableRow(t, killRowSpec{State: store.StateWaiting})
	e.setAfterCall(tmux.CallKillPane, procfix.Gone(), r.AgentPID)
	return advKillScene{id: r.ID}
}

// advKillPendingSpawn is a fresh plain spawn's pending row, its agent at a startup prompt.
func advKillPendingSpawn(t *testing.T, e *killEnv, c *api.Client) advKillScene {
	t.Helper()
	advKillServer(t, e)
	id := "advkill-" + uuid.NewString()[:8]
	e.agentOnCreate(id, agentAlive)
	if _, err := c.Spawn(api.SpawnParams{Delivery: ptr("busy_send"), Agent: "claude", InstanceID: id, CWD: t.TempDir(), ExtraEnv: advKillTrust(t)}); err != nil {
		t.Fatalf("Spawn(%s): %v", id, err)
	}
	advKillAgentExitsAtKill(t, e, id)
	return advKillScene{id: id}
}

// advKillPendingResume is a resumed row's pending launch, its agent at a startup prompt.
func advKillPendingResume(t *testing.T, e *killEnv, c *api.Client) advKillScene {
	t.Helper()
	r := e.seedResumable(t, defWindow, agentGone)
	e.agentOnCreate(r.ID, agentAlive)
	if _, err := c.Resume(api.ResumeParams{InstanceID: r.ID, Delivery: ptr("busy_send")}); err != nil {
		t.Fatalf("Resume(%s): %v", r.ID, err)
	}
	advKillAgentExitsAtKill(t, e, r.ID)
	return advKillScene{id: r.ID}
}

// advKillCreateTimedOut is a fresh plain spawn whose create timed out creating
// nothing, so its row stays pending with no session; with late, the launch's
// session appears right after the first kill, its agent at a startup prompt.
func advKillCreateTimedOut(late bool) func(*testing.T, *killEnv, *api.Client) advKillScene {
	return func(t *testing.T, e *killEnv, c *api.Client) advKillScene {
		t.Helper()
		advKillServer(t, e)
		id := "advkill-" + uuid.NewString()[:8]
		e.agentOnCreate(id, agentAlive)
		e.rec.Script(tmuxfix.AnySocket, tmuxfix.Script{Failure: tmux.FailTimeout, Times: 1}, tmux.CallCreate)
		if _, err := c.Spawn(api.SpawnParams{Delivery: ptr("busy_send"), Agent: "claude", InstanceID: id, CWD: t.TempDir(),
			ExtraEnv: advKillTrust(t)}); !errors.Is(err, api.ErrTmuxUnresponsive) {
			t.Fatalf("Spawn(%s) = %v; want the create's ErrTmuxUnresponsive", id, err)
		}
		sc := advKillScene{id: id}
		if late {
			sc.afterFirstKill = func() {
				row, err := e.st.GetSpawn(id)
				if err != nil {
					t.Fatalf("GetSpawn(%s): %v", id, err)
				}
				reply, err := e.rec.NewSession(row.Identity.Socket, row.TmuxSessionName, row.CWD, nil, nil,
					row.Identity.Token, id, e.storeID)
				if err != nil {
					t.Fatalf("the launch's late create: %v", err)
				}
				e.setAfterCall(tmux.CallKillPane, procfix.Gone(), reply.PanePID)
			}
		}
		return sc
	}
}

// advKillSeq is one run of the live-row sequence on id through c: what it
// waited at step 2, the sweep runs, whether step 4 ran and step 6's branch.
type advKillSeq struct {
	e      *killEnv
	c      *api.Client
	id     string
	grace  time.Duration
	waited time.Duration
	sweeps int
	step4  bool
	branch string
}

// state is the row's state as status shows it.
func (s *advKillSeq) state(t *testing.T) api.StatusResult {
	t.Helper()
	st, err := s.c.Status(s.id)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	return st
}

// finished reports that status shows the row ended or missing.
func (s *advKillSeq) finished(t *testing.T) bool {
	t.Helper()
	st := s.state(t).State
	return st == store.StateEnded || st == store.StateMissing
}

// sweep runs sweep once.
func (s *advKillSeq) sweep(t *testing.T) {
	t.Helper()
	if _, err := s.c.Sweep(context.Background()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	s.sweeps++
}

// kill runs kill and fails on an error (the scenes' kills all succeed).
func (s *advKillSeq) kill(t *testing.T, step string) api.KillResult {
	t.Helper()
	res, err := s.c.Kill(api.KillParams{InstanceID: s.id})
	if err != nil {
		t.Fatalf("%s: kill: %v; want success", step, err)
	}
	return res
}

// run takes the six steps as written; afterFirstKill (nil: none) runs after
// step 1. It returns step 1's result.
func (s *advKillSeq) run(t *testing.T, wantConversation bool, afterFirstKill func()) api.KillResult {
	t.Helper()
	// Step 1.
	first := s.kill(t, "step 1")
	if afterFirstKill != nil {
		afterFirstKill()
	}
	// Step 2: wait until launch start plus grace, checking again inside it.
	for st := s.state(t); st.State == store.StatePending; st = s.state(t) {
		if st.LaunchStartedAt == nil {
			t.Fatalf("step 2: status shows a pending row with no launch start")
		}
		left := st.LaunchStartedAt.Add(s.grace).Sub(s.e.clock.Now())
		if left <= 0 {
			break
		}
		d := min(left, advKillPace)
		s.e.clock.Advance(d)
		s.waited += d
	}
	// Step 3: at most three sweep runs about 5 s apart.
	done := false
	for run := 1; run <= 3 && !done; run++ {
		if run > 1 {
			s.e.clock.Advance(advKillPace)
		}
		s.sweep(t)
		done = s.finished(t)
	}
	if !done {
		// Step 4, then step 5.
		s.step4 = true
		s.kill(t, "step 4")
		s.e.clock.Advance(advKillPace)
		s.sweep(t)
		if !s.finished(t) {
			t.Fatalf("step 5: row %s still %s after step 4; the sequence escalates to a human", s.id, s.state(t).State)
		}
	}
	// Step 6.
	row, err := s.c.Get(s.id)
	if err != nil {
		t.Fatalf("step 6: get: %v", err)
	}
	creates := len(s.e.rec.SocketCallsOf(tmux.CallCreate))
	if row.SessionID != "" && wantConversation {
		s.branch = "resume"
		_, err = s.c.Resume(api.ResumeParams{InstanceID: s.id, Delivery: ptr("busy_send")})
	} else {
		s.branch = "reuse"
		_, err = s.c.Spawn(api.SpawnParams{Delivery: ordinaryDelivery(row.Agent), Agent: row.Agent, InstanceID: s.id, ReuseFinished: true, CWD: row.CWD, ExtraEnv: advKillTrust(t)})
	}
	if err != nil {
		t.Fatalf("step 6: %s of the %s row: %v", s.branch, row.State, err)
	}
	if n := len(s.e.rec.SocketCallsOf(tmux.CallCreate)) - creates; n != 1 {
		t.Errorf("step 6: %d creates; want 1", n)
	}
	if st := s.state(t).State; st != store.StatePending {
		t.Errorf("step 6: state %v; want pending (a new launch)", st)
	}
	return first
}

// TestAdviceFollow_C11_LiveRowSequence: the six steps taken literally end
// every live or pending row resumable or reusable, within the stated bounds.
func TestAdviceFollow_C11_LiveRowSequence(t *testing.T) {
	t.Parallel()
	// C11 kill Description's live-row sequence, its six steps quoted in advKillSteps: "1. kill and check the result; ... otherwise spawn with
	// reuse_finished (--reuse-finished on the CLI); ...".
	adviceAssertManifest(t, "kill", "", advKillSteps...)
	cases := []struct {
		name         string
		scene        func(*testing.T, *killEnv, *api.Client) advKillScene
		conversation bool   // the caller wants the conversation back
		branch       string // step 6's
		sent         bool   // step 1's kill_sent
		step4        bool
	}{
		{"live row, conversation wanted", advKillLive, true, "resume", true, false},
		{"live row, a fresh conversation wanted", advKillLive, false, "reuse", true, false},
		{"pending fresh spawn, its session running", advKillPendingSpawn, true, "reuse", true, false},
		{"pending resume, its session running", advKillPendingResume, true, "resume", true, false},
		{"pending fresh spawn, its create made no session", advKillCreateTimedOut(false), true, "reuse", false, false},
		{"pending fresh spawn, its session created after the kill", advKillCreateTimedOut(true), true, "reuse", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			c, _ := e.client(t)
			sc := tc.scene(t, e, c)
			pending := e.columns(t, sc.id).State == store.StatePending
			s := &advKillSeq{e: e, c: c, id: sc.id, grace: e.cfg.EffectivePendingGrace()}
			first := s.run(t, tc.conversation, sc.afterFirstKill)

			if first.KillSent != tc.sent {
				t.Errorf("step 1 kill_sent = %v; want %v", first.KillSent, tc.sent)
			}
			if s.branch != tc.branch || s.step4 != tc.step4 {
				t.Errorf("step 6 %s, step 4 ran %v; want %s, %v", s.branch, s.step4, tc.branch, tc.step4)
			}
			if pending != (s.waited > 0) || s.waited > s.grace {
				t.Errorf("step 2 waited %v (row pending %v); want a wait within the %v grace exactly when pending",
					s.waited, pending, s.grace)
			}
			limit := 3 // step 3's runs
			if tc.step4 {
				limit++
			}
			if s.sweeps > limit {
				t.Errorf("sweep runs = %d; want at most %d", s.sweeps, limit)
			}
		})
	}
}
