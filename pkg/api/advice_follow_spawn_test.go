package api_test

// advice_follow_spawn_test.go follows, literally, the next step plain spawn's
// error descriptions and spawn's manifest texts prescribe (b.fji, inventory
// A1-A8, and b.ob8's A26): each test triggers the error, checks the advice phrase, does what it
// says and checks the promised outcome. Reuse's (A9-A13) are in
// advice_follow_spawn_reuse_test.go. It uses the held-name fixture
// (spawn_held_test.go) and the shared helpers (advice_follow_helpers_test.go).

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// advSpawnHeldName is the requested name the held-name tests find held.
const advSpawnHeldName = "adv-held"

// advSpawnParams is a plain spawn of id (minted when "") in a fresh cwd,
// requesting name unless it is "".
func advSpawnParams(t *testing.T, id, name string) api.SpawnParams {
	t.Helper()
	p := api.SpawnParams{Delivery: ptr("busy_send"), Agent: "claude", CWD: t.TempDir(), InstanceID: id}
	if name != "" {
		p.TmuxSessionName, p.TmuxSessionNameSupplied = name, true
	}
	return p
}

// advSpawnAdviceAgent is the agent the held-name and launch-timeout advice names: the new row's, which is
// the call's.
const advSpawnAdviceAgent = "claude"

// advSpawnReuse is p with the reuse opt-in and the agent the advice names, the retry it tells the caller to make.
func advSpawnReuse(p api.SpawnParams) api.SpawnParams {
	p.ReuseFinished, p.Agent = true, advSpawnAdviceAgent
	return p
}

// advSpawnRelookupTimesOut makes the re-lookup after "duplicate session"
// (the lookup after the scan) time out once.
func advSpawnRelookupTimesOut(e heldEnv) {
	adviceOnceAfter(e.rec, tmux.CallLookup, func() {
		e.rec.Script(e.socket, tmuxfix.Script{Failure: tmux.FailTimeout, Times: 1}, tmux.CallLookup)
	})
}

// advSpawnLaunched fails unless the spawn returned id with no error and its
// row is pending, in life wantLife when that is not nil.
func advSpawnLaunched(t *testing.T, dbPath, id string, wantLife any, res api.SpawnResult, err error) {
	t.Helper()
	if err != nil || res.InstanceID != id {
		t.Fatalf("spawn = %+v, %v; want %s launched", res, err, id)
	}
	cols, err := apitest.ReadSpawnColumns(dbPath, id)
	if err != nil {
		t.Fatalf("ReadSpawnColumns(%s): %v", id, err)
	}
	if cols.State != store.StatePending || (wantLife != nil && cols.LifeNumber != wantLife) || cols.Agent != advSpawnAdviceAgent {
		t.Errorf("row %s: state %v, life %v, agent %v; want pending, life %v, agent %s", id, cols.State, cols.LifeNumber, cols.Agent, wantLife, advSpawnAdviceAgent)
	}
}

// advSpawnNextLife is the life a same-agent reuse of cols' row retains.
func advSpawnNextLife(cols apitest.SpawnColumns) any {
	life, _ := cols.LifeNumber.(int64)
	return life
}

// Plain spawn's opted-in retry for an explicit id whose row is, or will be,
// finished (b.1qq), the opt-in in its one spelling (b.c4u); after "duplicate
// session" it waits for the name too, and an unended row waits first.
const (
	advSpawnReuseRetry    = "a retry with this id uses the reuse opt-in reuse_finished (--reuse-finished on the CLI) and agent claude (--agent claude on the CLI) and delivery busy_send or typed in the Template or on the call"
	advSpawnReuseOnceFree = advSpawnReuseRetry + " once the name is free, since a plain spawn of the id now collides"
	advSpawnWaitThenReuse = "do not retry until get shows the row ended or missing; then " + advSpawnReuseOnceFree
)

// advSpawnReuseAfterFinished follows the opted-in retry once id's row is
// finished: the plain retry collides and changes nothing; with whileHeld set
// the opted-in retry gets it, changing nothing, until the name is freed; then
// the opted-in retry launches the row's next life.
func advSpawnReuseAfterFinished(t *testing.T, e heldEnv, id string, p api.SpawnParams, whileHeld error) {
	t.Helper()
	finished := e.readRow(t, id)
	_, err := e.c.Spawn(p)
	assertOneSentinel(t, err, spawn.ErrInstanceIdCollision)
	e.assertRowIs(t, id, "after the plain retry", finished)
	if whileHeld != nil {
		_, err = e.c.Spawn(advSpawnReuse(p))
		assertOneSentinel(t, err, whileHeld)
		e.assertRowIs(t, id, "after the opted-in retry while the name is held", finished)
		advSpawnFreeName(t, e)
	}

	res, err := e.c.Spawn(advSpawnReuse(p))

	advSpawnLaunched(t, e.dbPath, id, advSpawnNextLife(finished), res, err)
}

// TestAdviceFollow_A1_LaunchTimeoutRetryAfterFinished: A1 "the session may have been created; the row stays pending; do not retry until get shows
// the row ended or missing", for an explicit id then "a retry with this id uses the reuse opt-in (...), since a plain spawn of the id now collides".
func TestAdviceFollow_A1_LaunchTimeoutRetryAfterFinished(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	const rule = "the session may have been created; the row stays pending; do not retry until get shows the row ended or missing"
	cases := []struct {
		name, id string
		advice   string // the description's end
	}{
		{name: "minted id", advice: rule},
		{name: "explicit id", id: heldID(), advice: rule + "; then " + advSpawnReuseRetry + ", since a plain spawn of the id now collides"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newHeldEnv(t)
			e.rec.Script(e.socket, tmuxfix.Script{Failure: tmux.FailTimeout, Times: 1}, tmux.CallCreate)
			p := advSpawnParams(t, tc.id, "")

			_, err := e.c.Spawn(p)

			adviceAssertAdvice(t, err, api.ErrTmuxUnresponsive, tc.advice)
			if err != nil && !strings.HasSuffix(err.Error(), tc.advice) {
				t.Errorf("description %q\nwant it to end with %q", err.Error(), tc.advice)
			}
			adviceAssertManifest(t, "spawn", "", "do not retry until get shows the row ended or missing, since a retry without an explicit id "+
				"would start a second agent; then retry an explicit id with the reuse opt-in and the row's agent, which get shows")
			adviceAssertGoDoc(t, "spawn.go", "Spawn", "do not retry until get shows the row ended or missing, since a retried spawn without an "+
				"explicit id would start a second agent. Then retry an explicit InstanceID with ReuseFinished and the row's agent (SpawnParams.Agent; the error's description names it, and get shows it)")
			adviceAssertGoDoc(t, "spawn.go", "Spawn", "For Claude, state delivery as busy_send or typed in the Template or on each call.")
			id := e.rec.SocketCallsOf(tmux.CallCreate)[0].InstanceID
			adviceAwaitFinished(t, e.c, e.clock, id, nil)
			if tc.id != "" {
				advSpawnReuseAfterFinished(t, e, id, p, nil)
				return
			}

			res, err := e.c.Spawn(p)

			if err == nil && res.InstanceID == id {
				t.Errorf("retry's id = %s; want a newly minted one", id)
			}
			advSpawnLaunched(t, e.dbPath, res.InstanceID, nil, res, err)
		})
	}
}

// advSpawnScanRetry runs a plain spawn of a new id refused by its label scan
// after setup, checks want and phrase and that no row was written, then
// re-issues the identical spawn while the condition holds (the same refusal)
// and once clear has cleared it, which must launch it.
func advSpawnScanRetry(t *testing.T, want error, phrase string, setup func(e heldEnv, id string), clear func(e heldEnv)) {
	t.Helper()
	e := newHeldEnv(t)
	id := heldID()
	setup(e, id)
	p := advSpawnParams(t, id, "")

	_, err := e.c.Spawn(p)

	adviceAssertAdvice(t, err, want, phrase)
	if _, rerr := apitest.ReadSpawnColumns(e.dbPath, id); !errors.Is(rerr, store.ErrSpawnNotFound) {
		t.Fatalf("ReadSpawnColumns(%s) = %v; want no row written", id, rerr)
	}
	e.clock.Advance(time.Second)
	if _, again := e.c.Spawn(p); again == nil || again.Error() != err.Error() {
		t.Fatalf("retry while the condition holds = %v; want the same refusal %q", again, err)
	}
	clear(e)

	res, err := e.c.Spawn(p)

	advSpawnLaunched(t, e.dbPath, id, nil, res, err)
}

// TestAdviceFollow_A2_ScanUnreadableRetryLater: A2 "nothing was done: nothing was written and no row was created; retry later".
func TestAdviceFollow_A2_ScanUnreadableRetryLater(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	for _, tc := range []struct {
		name   string
		script tmuxfix.Script
	}{
		{"timeout", tmuxfix.Script{Failure: tmux.FailTimeout}},
		{"unrecognised reply", tmuxfix.Script{Failure: tmux.FailUnrecognized, FirstLine: "scan: odd reply", ExitStatus: 1, HadStdout: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.script
			s.Times = 2 // the first spawn and its retry while tmux still cannot answer
			advSpawnScanRetry(t, api.ErrTmuxUnresponsive, "nothing was done: nothing was written and no row was created; retry later",
				func(e heldEnv, _ string) { e.rec.Script(e.socket, s, tmux.CallLookup) },
				func(e heldEnv) { e.clock.Advance(time.Second) })
		})
	}
}

// TestAdviceFollow_A3_ScanLeftoverHumanEnds: A3 "ending such a session is a human's decision, see "Operator actions" in agent-director's docs/operator-actions.md".
func TestAdviceFollow_A3_ScanLeftoverHumanEnds(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	const leftover = "$3"
	advSpawnScanRetry(t, api.ErrTmuxSessionConflict,
		`nothing was written and no row was created; ending such a session is a human's decision, see "Operator actions" in agent-director's docs/operator-actions.md`,
		func(e heldEnv, id string) { e.rec.SeedSessions(e.socket, e.leftover("adv-old-life", leftover, id, 0)) },
		func(e heldEnv) { adviceEndSession(t, e.rec, e.socket, leftover) })
}

// advSpawnFreeName ends every session on e's socket, as a human or the
// holder's own exit frees the requested name.
func advSpawnFreeName(t *testing.T, e heldEnv) {
	t.Helper()
	for _, s := range e.rec.Sessions(e.socket) {
		adviceEndSession(t, e.rec, e.socket, s.ID)
	}
}

// TestAdviceFollow_A4_HeldUnreadableReuseOnceFree: A4 "the new row was ended; a retry with this id uses the reuse opt-in reuse_finished
// (--reuse-finished on the CLI) once the name is free, since a plain spawn of the id now collides".
func TestAdviceFollow_A4_HeldUnreadableReuseOnceFree(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	const phrase = "the new row was ended; " + advSpawnReuseOnceFree
	holder := func(id string) tmuxfix.SeedSession { return heldSession(advSpawnHeldName, id, tmux.Label{}, false) }
	cases := []struct {
		name      string
		holders   []tmuxfix.SeedSession
		timeout   bool  // the re-lookup times out
		whileHeld error // the opted-in retry's refusal while the name is still held
	}{
		{"re-lookup timeout", []tmuxfix.SeedSession{holder("$4")}, true, api.ErrTmuxSessionConflict},
		{"more than one session matches the name", []tmuxfix.SeedSession{holder("$4"), holder("$5")}, false, api.ErrTmuxUnresponsive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newHeldEnv(t)
			id := heldID()
			e.rec.SeedSessions(e.socket, tc.holders...)
			if tc.timeout {
				advSpawnRelookupTimesOut(e)
			}
			p := advSpawnParams(t, id, advSpawnHeldName)

			_, err := e.c.Spawn(p)

			adviceAssertAdvice(t, err, api.ErrTmuxUnresponsive, phrase)
			if st := e.readRow(t, id).State; st != store.StateEnded {
				t.Fatalf("row state = %v; want ended", st)
			}
			advSpawnReuseAfterFinished(t, e, id, p, tc.whileHeld)
		})
	}
}

// advSpawnRow is an end-write result after "duplicate session": its row
// sentence, and arrange, run before the spawn in the trigger's subtest (nil:
// the end write applies).
type advSpawnRow struct {
	name, row string
	arrange   func(t *testing.T, e heldEnv, id string)
}

// advSpawnEndWriteFails makes the end write of id's new row fail, until the
// subtest it runs in ends.
func advSpawnEndWriteFails(t *testing.T, e heldEnv, id string) {
	storefix.InjectWriteFailure(t, e.dbPath, storefix.WriteFailReuseRestore, id)
}

// advSpawnUnendedRows are the end-write results that leave the new row unended.
var advSpawnUnendedRows = []advSpawnRow{
	{"end write not applied", "the new row changed after this spawn inserted it and was left as it is",
		func(t *testing.T, e heldEnv, id string) {
			adviceOnceAfter(e.rec, tmux.CallCreate, func() { apitest.SeedSessionID(t, e.dbPath, id, uuid.NewString()) })
		}},
	{"end write failed", "the new row could not be ended and stays pending", advSpawnEndWriteFails},
}

// advSpawnHeldTrigger runs plain spawn p in a "trigger" subtest (an injected
// write failure is removed when it ends), after arrange(id) when arrange is
// not nil, checks its error is want carrying advice and returns that error;
// the test stops if it is not.
func advSpawnHeldTrigger(t *testing.T, e heldEnv, id string, p api.SpawnParams, arrange func(*testing.T, heldEnv, string), want error, advice string) error {
	t.Helper()
	var err error
	if !t.Run("trigger", func(t *testing.T) {
		if arrange != nil {
			arrange(t, e, id)
		}
		_, err = e.c.Spawn(p)
		adviceAssertAdvice(t, err, want, advice)
	}) {
		t.FailNow()
	}
	return err
}

// advSpawnGoDocRetry is Spawn's Go doc row sentence and retry sentence after
// "duplicate session" whose re-lookup could not answer (A5) or whose holder
// vanished (A6), following the clause that names the case.
const advSpawnGoDocRetry = "; the new row is ended (the description says if it could not be), and a retry of the id (the description names it) " +
	"uses ReuseFinished and the row's agent once get shows the row ended or missing and the name is free."

// TestAdviceFollow_A5_HeldUnendedRowRetryAfterFinished: A5 "the new row changed after this spawn inserted it and was left as it is" / "the new row
// could not be ended and stays pending"; "do not retry until get shows the row ended or missing; then a retry with this id uses the reuse opt-in
// (...) once the name is free, since a plain spawn of the id now collides".
func TestAdviceFollow_A5_HeldUnendedRowRetryAfterFinished(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	adviceAssertGoDoc(t, "spawn.go", "Spawn", `Also, after "duplicate session", the re-lookup of the requested name could not be read`+advSpawnGoDocRetry)
	for _, tc := range advSpawnUnendedRows {
		t.Run(tc.name, func(t *testing.T) {
			e := newHeldEnv(t)
			id := heldID()
			e.rec.SeedSessions(e.socket, heldSession(advSpawnHeldName, "$4", tmux.Label{}, false))
			advSpawnRelookupTimesOut(e)
			p := advSpawnParams(t, id, advSpawnHeldName)
			err := advSpawnHeldTrigger(t, e, id, p, tc.arrange, api.ErrTmuxUnresponsive, tc.row+"; "+advSpawnWaitThenReuse)
			adviceAssertPhrase(t, err, "instance "+id+": ") // the id "this id" means

			adviceAwaitFinished(t, e.c, e.clock, id, nil)
			advSpawnReuseAfterFinished(t, e, id, p, api.ErrTmuxSessionConflict)
		})
	}
}

// TestAdviceFollow_A6_HolderVanishedReuseRetry: A6 "instance <id>: tmux session "adv-held": ...: duplicate session; no session held the name
// when it was looked up again; the new row was ended; a retry with this id uses the reuse opt-in (...) once the name is free, since a plain spawn
// of the id now collides", an unended row's sentence and A5's wait instead; a minted id's description names the minted id.
func TestAdviceFollow_A6_HolderVanishedReuseRetry(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	adviceAssertGoDoc(t, "spawn.go", "Spawn", `Also, after "duplicate session", the session holding the requested name was gone by the re-lookup`+
		advSpawnGoDocRetry)
	rowEnded := advSpawnRow{"row ended", "the new row was ended", nil}
	cases := []struct {
		advSpawnRow
		minted bool // the spawn names no id: its description names the minted one
	}{
		{rowEnded, false},
		{advSpawnUnendedRows[0], false},
		{advSpawnUnendedRows[1], false},
		{rowEnded, true},
	}
	for _, tc := range cases {
		name := tc.name
		if tc.minted {
			name = "minted id, " + name
		}
		t.Run(name, func(t *testing.T) {
			e := newHeldEnv(t)
			id := ""
			if !tc.minted {
				id = heldID()
			}
			e.rec.SeedSessions(e.socket, heldSession(advSpawnHeldName, "$4", tmux.Label{}, false))
			e.rec.RemoveSessionAfter(tmux.CallCreate, e.socket, "$4")
			p := advSpawnParams(t, id, advSpawnHeldName)
			retry := advSpawnWaitThenReuse
			if tc.arrange == nil {
				retry = advSpawnReuseOnceFree
			}
			advice := "no session held the name when it was looked up again; " + tc.row + "; " + retry

			err := advSpawnHeldTrigger(t, e, id, p, tc.arrange, api.ErrTmuxSessionCreate, advice)

			if id == "" {
				id = e.rec.SocketCallsOf(tmux.CallCreate)[0].InstanceID
				p.InstanceID = id // "a retry with this id": the minted id the description names
			}
			want := `tmux: new-session failed: instance ` + id + `: tmux session "` + advSpawnHeldName +
				`": tmux session creation failed: duplicate session; ` + advice
			if err.Error() != want {
				t.Errorf("description %q\nwant exactly %q", err.Error(), want)
			}
			if tc.arrange == nil {
				adviceAssertManifest(t, "spawn", "reuse_finished", "after a held-name refusal (duplicate session) the row is already ended "+
					"unless the error says otherwise, so the retry's lookup decides it at once")
				if row, gerr := e.c.Get(id); gerr != nil || row.State != store.StateEnded {
					t.Fatalf("Get(%s) = state %q, %v; want ended", id, row.State, gerr)
				}
			} else {
				adviceAwaitFinished(t, e.c, e.clock, id, nil)
			}
			advSpawnReuseAfterFinished(t, e, id, p, nil)
		})
	}
}

// TestAdviceFollow_A7_HeldConflictHumanEndsThenReuse: A7 "ending the session is a human's decision, ..." / "a human must look, ..." and spawn's
// "then, if refused for a held name, spawn the id again with reuse_finished (--reuse-finished on the CLI)".
func TestAdviceFollow_A7_HeldConflictHumanEndsThenReuse(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	const (
		decision = `ending the session is a human's decision, see "Operator actions" in agent-director's docs/operator-actions.md`
		look     = `a human must look, see "Operator actions" in agent-director's docs/operator-actions.md`
	)
	cases := []struct {
		name, phrase string
		leftover     bool // the holder is a leftover of this id, placed as the scan returns
		failEnd      bool // the end write fails: the row stays pending
	}{
		{"leftover, row ended", "the new row was ended; " + decision, true, false},
		{"no valid instance id, row ended", "the new row was ended; " + look, false, false},
		{"no valid instance id, row stays pending", "the new row could not be ended and stays pending; " + look, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newHeldEnv(t)
			id := heldID()
			if tc.leftover {
				adviceOnceAfter(e.rec, tmux.CallLookup, func() { e.rec.SeedSessions(e.socket, e.leftover(advSpawnHeldName, "$4", id, 0)) })
			} else {
				e.rec.SeedSessions(e.socket, heldSession(advSpawnHeldName, "$4", tmux.Label{}, false))
			}
			p := advSpawnParams(t, id, advSpawnHeldName)
			var arrange func(*testing.T, heldEnv, string)
			if tc.failEnd {
				arrange = advSpawnEndWriteFails
			}
			advSpawnHeldTrigger(t, e, id, p, arrange, api.ErrTmuxSessionConflict, tc.phrase)
			adviceAssertManifest(t, "spawn", "", "a leftover of an earlier life or a session with no valid instance id is a human's to end "+
				`(see docs/operator-actions.md); then, if refused for a held name, spawn the id again with reuse_finished (--reuse-finished on the CLI) and the row's agent`)
			advSpawnFreeName(t, e)
			before := e.readRow(t, id)
			if tc.failEnd {
				// reuse_finished: a pending row collides until a recovery check (a state read or sweep) marks it missing past the pending grace period.
				_, err := e.c.Spawn(advSpawnReuse(p))
				assertOneSentinel(t, err, spawn.ErrInstanceIdCollision)
				e.assertRowIs(t, id, "after the opted-in retry of the pending row", before)
				adviceAwaitFinished(t, e.c, e.clock, id, nil)
			}

			res, err := e.c.Spawn(advSpawnReuse(p))

			advSpawnLaunched(t, e.dbPath, id, advSpawnNextLife(before), res, err)
		})
	}
}

// TestAdviceFollow_A8_PendingRowReuseAfterGrace: A8 "after any other failed launch the row stays pending and an opted-in retry collides
// until a recovery check (a state read or sweep) marks it missing, past the pending grace period (60 s by default)".
func TestAdviceFollow_A8_PendingRowReuseAfterGrace(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	cases := []struct {
		name    string
		scripts map[tmux.Call]tmuxfix.Script // each answers once
		want    error
		read    bool // the recovery check is status (a state read), not sweep
	}{
		{"launch timeout", map[tmux.Call]tmuxfix.Script{tmux.CallCreate: {Failure: tmux.FailTimeout}}, api.ErrTmuxUnresponsive, false},
		{"launch timeout, checked by status", map[tmux.Call]tmuxfix.Script{tmux.CallCreate: {Failure: tmux.FailTimeout}}, api.ErrTmuxUnresponsive, true},
		{"create failed", map[tmux.Call]tmuxfix.Script{tmux.CallCreate: {Failure: tmux.FailNoServer}}, api.ErrTmuxSessionCreate, false},
		{"tmux unavailable", map[tmux.Call]tmuxfix.Script{tmux.CallCreate: {Failure: tmux.FailUnavailable}}, api.ErrTmuxNotAvailable, false},
		{"session could not be labelled", map[tmux.Call]tmuxfix.Script{tmux.CallCreate: {Failure: tmux.FailLabel},
			tmux.CallSetLabel: {Failure: tmux.FailTimeout}}, api.ErrTmuxSessionCreate, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newHeldEnv(t)
			id := heldID()
			for call, s := range tc.scripts {
				s.Times = 1
				e.rec.Script(e.socket, s, call)
			}
			p := advSpawnParams(t, id, "")

			_, err := e.c.Spawn(p)

			adviceAssertAdvice(t, err, tc.want, "the row stays pending")
			adviceAssertManifest(t, "spawn", "reuse_finished", "after any other failed launch the row stays pending and an opted-in retry collides "+
				"until a recovery check (a state read or sweep) marks it missing, past the pending grace period (60 s by default)")
			pending := e.readRow(t, id)
			launch, _ := pending.LaunchStartedAt.(int64)
			// check runs the recovery check the case follows and fails unless it marks the row missing exactly when marked.
			check := func(when string, marked bool) {
				t.Helper()
				if tc.read {
					want := store.StatePending
					if marked {
						want = store.StateMissing
					}
					if st, err := e.c.Status(id); err != nil || st.State != want {
						t.Fatalf("Status %s = %q, %v; want %s", when, st.State, err, want)
					}
					return
				}
				res, err := e.c.Sweep(context.Background())
				if marked && (err != nil || res.Count != 1 || res.IDs[0] != id) {
					t.Fatalf("Sweep %s = %+v, %v; want %s marked missing", when, res, err, id)
				}
				if !marked && (err != nil || res.Count != 0) {
					t.Fatalf("Sweep %s = %+v, %v; want nothing marked", when, res, err)
				}
			}
			insideGrace := func(when string) {
				check(when, false)
				_, err := e.c.Spawn(advSpawnReuse(p))
				assertOneSentinel(t, err, spawn.ErrInstanceIdCollision)
				e.assertRowIs(t, id, "after the opted-in retry "+when, pending)
			}
			insideGrace("right after the failure")
			e.clock.Advance(time.UnixMilli(launch).Add(fmGrace - time.Second).Sub(e.clock.Now()))
			insideGrace("at launch start + grace - 1 s")
			e.clock.Advance(2 * time.Second)
			check("past grace", true)

			res, err := e.c.Spawn(advSpawnReuse(p))

			advSpawnLaunched(t, e.dbPath, id, advSpawnNextLife(pending), res, err)
		})
	}
}

// TestAdviceFollow_A26_IdleScreenTimeoutPassZero: a spawn whose idle_screen
// override is negative or above its range is refused before anything is
// written or launched; the same call with 0, as the advice says, launches with
// no override, and the range's ends are stored exactly.
// A26 (b.ob8): "pass 0 (or omit it) to use [state] idle_screen_timeout_seconds"
func TestAdviceFollow_A26_IdleScreenTimeoutPassZero(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID, HOME, TMUX, TMUX_TMPDIR with t.Setenv.
	adviceAssertManifest(t, "spawn", "idle_screen_timeout_seconds", "0, null or omitted gives no override",
		"refused with ErrInvalidFlags before anything is written or launched")
	maxSeconds := int(config.MaxIdleScreenTimeoutSeconds)
	for _, refused := range []int{-1, maxSeconds + 1} {
		t.Run(fmt.Sprint(refused), func(t *testing.T) {
			e := newScanEnv(t)
			id := scanID()
			p := advSpawnParams(t, id, "")
			p.IdleScreenTimeoutSeconds = refused

			_, err := e.c.Spawn(p)

			adviceAssertAdvice(t, err, api.ErrInvalidFlags, "pass 0 (or omit it) to use [state] idle_screen_timeout_seconds")
			adviceAssertPhrase(t, err, fmt.Sprintf("idle_screen_timeout_seconds = %d is outside its range 1 to 9223372036 seconds", refused))
			assertNoTmuxCalls(t, e.rec)
			if ids := listIDs(t, e.c); len(ids) != 0 {
				t.Fatalf("rows after the refusal = %v; want none", ids)
			}
			p.IdleScreenTimeoutSeconds = 0
			res, err := e.c.Spawn(p)
			advSpawnLaunched(t, e.dbPath, id, nil, res, err)
			if cols, err := apitest.ReadSpawnColumns(e.dbPath, id); err != nil || cols.IdleScreenTimeoutSeconds != nil {
				t.Errorf("override = %v (%v); want none", cols.IdleScreenTimeoutSeconds, err)
			}
		})
	}
	t.Run("range ends", func(t *testing.T) {
		e := newScanEnv(t)
		for _, seconds := range []int{1, maxSeconds} {
			id := scanID()
			p := advSpawnParams(t, id, "")
			p.IdleScreenTimeoutSeconds = seconds
			res, err := e.c.Spawn(p)
			advSpawnLaunched(t, e.dbPath, id, nil, res, err)
			if cols, err := apitest.ReadSpawnColumns(e.dbPath, id); err != nil || cols.IdleScreenTimeoutSeconds != int64(seconds) {
				t.Errorf("override = %v (%v); want %d exactly", cols.IdleScreenTimeoutSeconds, err, seconds)
			}
		}
	})
}
