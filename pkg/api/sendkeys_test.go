package api_test

// sendkeys_test.go: send-keys' text handling (empty text too, b.9o4), its
// state and relay guards (SR-7.1, SR-7.2, SR-4.2, SR-4.4) and the b.kk3
// fallen-back relay. Which pane it types into, with read-pane and pause, is
// readpane_pane_test.go's; its failed keys calls and adoption write
// sendkeys_action_test.go's. The typing runs on rows busy send doesn't cover
// (TestSendKeysText's on a pane-only Droid row, the others' on Codex rows): a
// covered Claude row's send-keys admits a Message (busy_send_*_test.go).

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// errSentinel is a stand-in error for injected failures (find_missing_core_test.go uses it).
var errSentinel = errors.New("test sentinel")

// b.rho: stale guards precede state and coverage checks; matching working
// rows remain sendable. A nil guard retains the existing behavior.
func TestSendKeysRowVersion(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"text", "key", "covered", "ended"} {
		for _, guard := range []string{"absent", "match", "match zero", "stale", "zero"} {
			t.Run(mode+"/"+guard, func(t *testing.T) {
				e := newKillEnv(t)
				e.rowAgent = store.AgentDroid
				spec := killRowSpec{State: store.StateWorking, Opts: []apitest.SpawnOption{apitest.WithRowVersion(9)}}
				if guard == "match zero" {
					spec.Opts = []apitest.SpawnOption{apitest.WithRowVersion(0)}
				}
				if mode == "covered" {
					e.rowAgent = store.AgentClaude
				}
				if mode == "ended" {
					spec.State = store.StateEnded
				}
				r := e.seedRow(t, spec)
				if mode == "covered" {
					seedBusyCovered(t, e, r.ID)
				}
				p := api.SendKeysParams{InstanceID: r.ID, Text: "go"}
				if mode == "key" {
					p.Text, p.Key = "", "Escape"
				}
				switch guard {
				case "match", "match zero":
					p.IfRowVersion = ptr(r.Spawn.RowVersion)
				case "stale":
					p.IfRowVersion = ptr(r.Spawn.RowVersion - 1)
				case "zero":
					p.IfRowVersion = ptr(int64(0))
				}
				before := e.columns(t, r.ID)
				var res api.SendKeysResult
				var err error
				if mode == "covered" {
					res, err = api.SendKeys(e.st, e.rec, api.SendKeysEnv{}, p)
				} else {
					res, err = e.sendKeys(p)
				}
				if guard == "stale" || guard == "zero" {
					e.assertNoTmuxCall(t)
					e.assertRowUnchanged(t, r.ID, before)
					assertRowChanged(t, err, r.Spawn)
				} else if mode == "ended" {
					assertOneName(t, err, "ErrSpawnNotInteractive")
				} else if mode == "covered" {
					e.assertNoTmuxCall(t)
					if err != nil || res.Delivery == nil {
						t.Fatalf("matching/unguarded covered send: delivery=%v err=%v", res.Delivery != nil, err)
					}
				} else if err != nil {
					t.Fatalf("matching/unguarded send: %v", err)
				} else if mode == "text" {
					e.assertDelivered(t, r.Socket, r.Spawn.Identity.PaneID, "go")
				} else if len(e.rec.SocketCallsOf(tmux.CallSendKey)) != 1 {
					t.Error("matching key guard did not send exactly one key")
				}
			})
		}
	}
}

// b.rho: invalid guards fail before any row read, even for unknown ids.
func TestSendKeysRowVersionValidation(t *testing.T) {
	t.Parallel()
	for _, v := range []int64{-1, 0} {
		t.Run(fmt.Sprint(v), func(t *testing.T) {
			e := newKillEnv(t)
			_, err := e.sendKeys(api.SendKeysParams{InstanceID: "absent-row-guard", Key: "Escape", IfRowVersion: ptr(v)})
			e.assertNoTmuxCall(t)
			want := "ErrSpawnNotFound"
			if v < 0 {
				want = "ErrInvalidFlags"
				if e.store.rowReads != 0 {
					t.Errorf("row reads=%d; want zero for malformed guard", e.store.rowReads)
				}
			}
			assertOneName(t, err, want)
		})
	}
}

// b.rho/TR2: stale caller observations beat the uncovered busy-send refusal;
// matching and omitted guards retain its exact existing ErrCantSend details.
func TestSendKeysRowVersionBeforeCantSend(t *testing.T) {
	t.Parallel()
	for _, guard := range []string{"stale", "match", "absent"} {
		t.Run(guard, func(t *testing.T) {
			e := newKillEnv(t)
			e.rowAgent = store.AgentDroid
			r := e.seedRow(t, killRowSpec{})
			p := api.SendKeysParams{InstanceID: r.ID, Text: "go", SendMode: ptr("wait_turn")}
			current := r.Spawn
			if guard != "absent" {
				p.IfRowVersion = ptr(current.RowVersion)
			}
			if guard == "stale" {
				current = e.softRowHook(t, r.ID)
			}
			before := e.columns(t, r.ID)
			counts := storefix.ReadBusySendCounts(t, e.dbPath)
			_, err := e.sendKeys(p)
			if guard == "stale" {
				assertRowChanged(t, err, current)
			} else {
				assertCantSendDetails(t, err, api.CantSendDetails{Class: "cant_send", Reason: "agent_not_covered", ResendSafe: true, RetryWith: "new_send"})
			}
			e.assertNoTmuxCall(t)
			e.assertRowUnchanged(t, r.ID, before)
			if got := storefix.ReadBusySendCounts(t, e.dbPath); got != counts {
				t.Error("uncovered refusal changed admission, pair, input or force records")
			}
		})
	}
}

// TestSendKeysText: CR bytes are stripped, LF is kept, and one Enter
// submits. Empty text (Enter only) is TestSendKeysEmptyTextPressesEnterOnly's.
func TestSendKeysText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, text, want string }{
		{"single line", "hello", "hello"},
		{"multi-line keeps LF", "line one\nline two", "line one\nline two"},
		{"CR stripped", "ab\rcd\r\nef", "abcd\nef"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			e.rowAgent = store.AgentDroid
			r := e.seedRow(t, killRowSpec{})
			if _, err := e.sendKeys(api.SendKeysParams{InstanceID: r.ID, Text: tc.text}); err != nil {
				t.Fatalf("SendKeys: %v", err)
			}
			e.assertDelivered(t, r.Socket, r.Spawn.Identity.PaneID, tc.want)
		})
	}
}

// skRelay is a guard case's relay_mode and permission request.
type skRelay int

const (
	skRelayOff        skRelay = iota // relay_mode off
	skRelayNoGuard                   // relay_mode on, no request
	skRelayHeld                      // relay_mode on, one request still in its window
	skRelayFallenBack                // relay_mode on, the one request past its window (b.146 rule 7)
)

// TestSendKeysGuards: the state and relay guards refuse before any tmux call
// though the row's own session is up; a row they pass gets the keys by pane id.
// A relay-on row whose request fell back refuses plain send-keys (b.146 rule 7).
func TestSendKeysGuards(t *testing.T) {
	t.Parallel()
	type guardCase struct {
		name  string
		state string
		allow bool
		relay skRelay
		want  error // nil: delivered
	}
	var cases []guardCase
	for _, state := range []string{store.StateEnded, store.StateMissing} {
		for _, allow := range []bool{false, true} {
			cases = append(cases, guardCase{fmt.Sprintf("%s allow_pending=%v", state, allow), state, allow,
				skRelayOff, api.ErrSpawnNotInteractive})
		}
	}
	cases = append(cases, guardCase{"pending without allow_pending", store.StatePending, false, skRelayOff,
		api.ErrSpawnNotInteractive})
	for _, state := range []string{store.StateWaiting, store.StateWorking, store.StateAskUser, store.StateCheckPermission} {
		for _, allow := range []bool{false, true} {
			cases = append(cases, guardCase{fmt.Sprintf("%s allow_pending=%v", state, allow), state, allow,
				skRelayOff, nil})
		}
	}
	cases = append(cases,
		guardCase{"relay on, waiting", store.StateWaiting, false, skRelayNoGuard, nil},
		guardCase{"relay held on check_permission", store.StateCheckPermission, false, skRelayHeld,
			api.ErrSendKeysWhileRelayed},
		guardCase{"relay held on check_permission, allow_pending", store.StateCheckPermission, true, skRelayHeld,
			api.ErrSendKeysWhileRelayed},
		guardCase{"relay request fallen back on check_permission", store.StateCheckPermission, false, skRelayFallenBack,
			api.ErrRelayFallenBack},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			e.rowAgent = store.AgentCodex
			r := e.seedRow(t, killRowSpec{State: tc.state, RelayOn: tc.relay != skRelayOff})
			if tc.relay == skRelayHeld || tc.relay == skRelayFallenBack {
				storefix.SeedOpenPermissionRequests(t, e.st, r.ID, []string{storefix.TestRequestTokenA})
			}
			if tc.relay == skRelayFallenBack {
				storefix.SeedUndeliverablePermissionRequest(t, e.st, e.dbPath, r.ID, storefix.TestRequestTokenA,
					2*sendKeysWindow())
			}
			// The requests are stored at wall-clock time, so the guard is judged against it.
			if tc.want == nil && tc.state == store.StateWaiting {
				// b.jf1: a passed state guard alone is not submission proof.
				e.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
					a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
					return a.Applied, a.Reason
				})
			}
			_, err := e.sendKeysAt(sendKeysWindow(), time.Now(), api.SendKeysParams{InstanceID: r.ID,
				Text: "1", AllowPending: tc.allow})
			if tc.want == nil {
				if err != nil {
					t.Fatalf("SendKeys: %v", err)
				}
				e.assertDelivered(t, r.Socket, r.Spawn.Identity.PaneID, "1")
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v; want %v", err, tc.want)
			}
			e.assertNoTmuxCall(t)
		})
	}
}

// TestSendKeysGuardStoreReadError: a failed relay-guard read on a relay-on
// check_permission row fails the send with that error and no tmux call.
func TestSendKeysGuardStoreReadError(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	e.rowAgent = store.AgentCodex
	r := e.seedRow(t, killRowSpec{State: store.StateCheckPermission, RelayOn: true})
	storeErr := errors.New("permission_requests read exploded")
	e.store.failPermissionRequests(storeErr)
	_, err := e.sendKeys(api.SendKeysParams{InstanceID: r.ID, Text: "1"})
	if !errors.Is(err, storeErr) {
		t.Fatalf("err = %v; want %v", err, storeErr)
	}
	e.assertNoTmuxCall(t)
	eval, refusal, gerr := api.EvaluateRelayGuardForTest(e.store,
		api.RelayView{Procs: e.pc, Now: e.clock.Now, Window: sendKeysWindow()}, 0, r.Spawn,
		api.SendKeysParams{InstanceID: r.ID})
	if !errors.Is(gerr, storeErr) || eval != api.GuardErrorEval || refusal != nil {
		t.Errorf("guard = %q, refusal %v, err %v; want %q, nil, %v", eval, refusal, gerr, api.GuardErrorEval, storeErr)
	}
}

// TestSendKeysEmptyTextPressesEnterOnly (b.9o4): empty text (the Enter-only
// send the keys-failure advice names, and a dialog's answer on a pending row
// with allow_pending, CSCB's approver) sends one Enter to the agent's pane by
// id, nothing typed: a line left typed is submitted once; a pending row's
// empty input submits nothing.
func TestSendKeysEmptyTextPressesEnterOnly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		seed         func(t *testing.T, e *killEnv) killRow
		allowPending bool
		typed        string   // left in the agent's input box before the call
		want         []string // the agent's submissions
	}{
		{name: "live row, text left typed", typed: skaText, want: []string{skaText},
			seed: func(t *testing.T, e *killEnv) killRow { return e.seedRow(t, killRowSpec{}) }},
		// A pane-only Droid row, which stays pending: a pending Codex row's
		// Enter waits for turn activity (TestSendKeysPendingSubmissionUnconfirmed).
		{name: "pending row with allow_pending", allowPending: true,
			seed: func(t *testing.T, e *killEnv) killRow {
				e.rowAgent = store.AgentDroid
				return e.seedPending(t, pendingFresh, pendingOurs)
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			e.rowAgent = store.AgentCodex
			r := tc.seed(t, e)
			in := watchPaneInput(e, r.Spawn.Identity.PaneID, false)
			in.box = tc.typed

			_, err := e.sendKeys(api.SendKeysParams{InstanceID: r.ID, Text: "", AllowPending: tc.allowPending})

			if err != nil {
				t.Fatalf("send-keys with empty text: %v; want Enter delivered", err)
			}
			e.assertEnterOnly(t, r.Socket, r.Spawn.Identity.PaneID)
			if !slices.Equal(in.submitted, tc.want) || in.box != "" {
				t.Errorf("agent got submissions %q with %q left typed; want %q and nothing typed", in.submitted, in.box, tc.want)
			}
		})
	}
}

// relayGuardWindow is the effective relay window the relay-guard tests pass.
// A short window keeps the backdate ages in SeedUndeliverablePermissionRequest
// small while staying well clear of the safety margin.
const relayGuardWindow = time.Hour

// relayGuardSettled is when, after its created_at, a request's relay hook is presumed settled under
// relayGuardWindow: the guard releases on its account and decide's wait ends (b.z6g).
const relayGuardSettled = relayGuardWindow + api.RelayKillSafetyMargin + api.CreatedAtResolution

// seedRelayRow seeds a relay-on check_permission row with its own labelled
// session and agent pane, and open permission requests for tokens (none when empty).
func seedRelayRow(t *testing.T, e *killEnv, tokens ...string) killRow {
	t.Helper()
	r := e.seedRow(t, killRowSpec{State: store.StateCheckPermission, RelayOn: true})
	if len(tokens) > 0 {
		storefix.SeedOpenPermissionRequests(t, e.st, r.ID, tokens)
	}
	return r
}

// setRequestsCreatedAt sets the created_at of every request of id to at, in
// whole seconds as stored, through a raw connection (the store writes none).
func setRequestsCreatedAt(t *testing.T, e *killEnv, id string, at time.Time) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+e.dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.Exec(`UPDATE permission_requests SET created_at = ? WHERE instance_id = ?`,
		at.UTC().Format("2006-01-02 15:04:05"), id); err != nil {
		t.Fatalf("set created_at of %s's requests: %v", id, err)
	}
}

// TestRelayFallenBackIncidentRegression re-anchors the b.kk3 incident (SR-7.1)
// under b.146 rule 7: a relay-on row whose open request fell out of its window
// refuses Decide, and a plain SendKeys, with ErrRelayFallenBack (nothing
// typed: a stray key could answer its dialog); a pane answer naming the
// request delivers its one key into the agent's pane and closes it. A plain
// SendKeys is then ErrDialogMaybeOpen until the agent's next Stop proves the
// request (recorded before v7) gone (b.146 step 2c), and delivers again.
func TestRelayFallenBackIncidentRegression(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	e.rowAgent = store.AgentCodex
	r := seedRelayRow(t, e, storefix.TestRequestTokenA)
	storefix.SeedUndeliverablePermissionRequest(t, e.st, e.dbPath, r.ID, storefix.TestRequestTokenA, 2*relayGuardWindow)
	now := time.Now()

	_, err := api.Decide(e.st, api.RelayView{Window: relayGuardWindow, Now: func() time.Time { return now }}, api.DecideParams{
		InstanceID: r.ID, RequestToken: storefix.TestRequestTokenA, Decision: "allow"})
	if !errors.Is(err, api.ErrRelayFallenBack) {
		t.Fatalf("Decide err = %v; want ErrRelayFallenBack", err)
	}
	if _, err := e.sendKeysAt(relayGuardWindow, now, api.SendKeysParams{InstanceID: r.ID, Text: "2"}); !errors.Is(err, api.ErrRelayFallenBack) {
		t.Fatalf("plain SendKeys after fallen-back: %v; want ErrRelayFallenBack", err)
	}
	e.assertNoTmuxCall(t)
	advAssertPaneAnswered(t, e, r, storefix.TestRequestTokenA, advPaneAnswer(t, e, r, storefix.TestRequestTokenA, now))
	e.rec.Reset()
	_, err = e.sendKeysAt(relayGuardWindow, now, api.SendKeysParams{InstanceID: r.ID, Text: "2"})
	assertDialogMaybeOpen(t, err, storefix.TestRequestTokenA, store.StateCheckPermission)
	e.assertNoTmuxCall(t)
	proveGone(t, e, r.ID, turnEnd())
	e.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
		a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
		return a.Applied, a.Reason
	})
	if _, err := e.sendKeysAt(relayGuardWindow, now, api.SendKeysParams{InstanceID: r.ID, Text: "2"}); err != nil {
		t.Fatalf("plain SendKeys once the agent's Stop proved the request gone: %v", err)
	}
	e.assertDelivered(t, r.Socket, r.Spawn.Identity.PaneID, "2")
}

// TestSendKeysRelayGuard pins the per-request guard on a relay-on
// check_permission row for requests recorded before schema v7, judged by time
// (SR-4.2, SR-7.3; b.146 rule 7): ErrSendKeysWhileRelayed while any request's
// relay hook may still answer, until it has settled (window, margin and
// created_at's resolution, b.z6g), decided or not; then ErrRelayFallenBack,
// naming the oldest, while an undecided one has fallen back; then, a decided
// one being no proof that its dialog is gone, ErrDialogMaybeOpen (b.146 step
// 2c), unproven since its decided_at. With no request
// at all the guard does not hold (the relay hook records its request and the
// row's move in one transaction, b.146 rule 1). A held guard refuses with no
// tmux call, naming of the requests whose hook may still answer an open one
// before a decided one, then the oldest, then the lower request id (b.ah6); a
// decided one is named with its own advice (b.ceq).
func TestSendKeysRelayGuard(t *testing.T) {
	t.Parallel()
	tokens := []string{storefix.TestRequestTokenA, storefix.TestRequestTokenB, storefix.TestRequestTokenC}
	past := 2 * relayGuardWindow // undeliverable, fallen back when still open
	settled := relayGuardSettled // a request still open then has fallen back
	open, recorded := advSendKeysAnswerWithDecide, advSendKeysRetryLater
	fellBack := func(token string) string { return "request " + token + " fell back" }
	// backdated backdates open request tokens[i] by ages[i] (0: as recorded).
	backdated := func(ages ...time.Duration) func(*testing.T, *killEnv, killRow) time.Time {
		return func(t *testing.T, e *killEnv, r killRow) time.Time {
			for i, age := range ages {
				if age > 0 {
					storefix.SeedUndeliverablePermissionRequest(t, e.st, e.dbPath, r.ID, tokens[i], age)
				}
			}
			return time.Now()
		}
	}
	// decide records an allow on request token; it returns that request's stored created_at.
	decide := func(t *testing.T, e *killEnv, r killRow, token string) time.Time {
		t.Helper()
		if ok, err := e.st.DecidePermissionRequest(r.ID, token, "allow", "", store.WriterProcessDecide); err != nil || !ok {
			t.Fatalf("DecidePermissionRequest(%s): updated=%v err=%v", token, ok, err)
		}
		row, err := e.st.GetPermissionRequest(r.ID, token)
		if err != nil {
			t.Fatalf("GetPermissionRequest(%s): %v", token, err)
		}
		return row.CreatedAt
	}
	// soleAt is now age after the sole request's created_at, decided first when decided.
	soleAt := func(age time.Duration, decided bool) func(*testing.T, *killEnv, killRow) time.Time {
		return func(t *testing.T, e *killEnv, r killRow) time.Time {
			if decided {
				return decide(t, e, r, tokens[0]).Add(age)
			}
			return advRequestCreatedAt(t, e, r).Add(age)
		}
	}
	// besideOlder decides tokens[0] beside tokens[1] backdated by half the window
	// (decided too when olderDecided); the guard's now is age after tokens[1]'s
	// created_at, with tokens[0] (and any tokens[2]) still in its window.
	besideOlder := func(age time.Duration, olderDecided bool) func(*testing.T, *killEnv, killRow) time.Time {
		return func(t *testing.T, e *killEnv, r killRow) time.Time {
			backdated(0, relayGuardWindow/2)(t, e, r)
			decide(t, e, r, tokens[0])
			if olderDecided {
				return decide(t, e, r, tokens[1]).Add(age)
			}
			pr, err := e.st.GetPermissionRequest(r.ID, tokens[1])
			if err != nil {
				t.Fatalf("GetPermissionRequest(%s): %v", tokens[1], err)
			}
			return pr.CreatedAt.Add(age)
		}
	}
	cases := []struct {
		name    string
		tokens  []string
		arrange func(*testing.T, *killEnv, killRow) time.Time // the guard's now; nil: time.Now()
		advice  string                                        // the refusal's advice; "": the guard released
	}{
		{"no request delivers", nil, nil, ""},
		{"all in window refuses", tokens, nil, open(tokens[0])},
		{"one undeliverable, the rest in window refuses", tokens, backdated(past), open(tokens[1])},
		{"all but one undeliverable refuses", tokens, backdated(past, past), open(tokens[2])},
		{"all undeliverable refuses as fallen back, naming the oldest", tokens, backdated(past, past, past), fellBack(tokens[0])},
		{"sole open request, just before its relay hook settles, refuses", tokens[:1],
			soleAt(settled-time.Nanosecond, false), open(tokens[0])},
		{"sole open request, as its relay hook settles, refuses as fallen back", tokens[:1], soleAt(settled, false), fellBack(tokens[0])},
		{"sole request decided, just before its relay hook settles, refuses", tokens[:1],
			soleAt(settled-time.Nanosecond, true), recorded(tokens[0])},
		{"sole request decided, as its relay hook settles, is held unproven", tokens[:1], soleAt(settled, true),
			advNotProvenGone(tokens[0])},
		{"an open request is named before an older decided one", tokens[:2],
			func(t *testing.T, e *killEnv, r killRow) time.Time {
				backdated(10*time.Minute)(t, e, r)
				decide(t, e, r, tokens[0])
				return time.Now()
			}, open(tokens[1])},
		{"the oldest of the open requests is named", tokens, backdated(0, 20*time.Minute, 10*time.Minute), open(tokens[1])},
		// Seeded C first, so C has the lowest request id though its token sorts last.
		{"a created_at tie names the lower request id", []string{tokens[2], tokens[1], tokens[0]},
			func(t *testing.T, e *killEnv, r killRow) time.Time {
				setRequestsCreatedAt(t, e, r.ID, time.Now().Add(-10*time.Minute))
				return time.Now()
			}, open(tokens[2])},
		{"a decided request in its window, another fallen back, refuses", tokens[:2], besideOlder(settled, false), recorded(tokens[0])},
		{"a decided request in its window, another decided past its window, refuses", tokens[:2],
			besideOlder(settled, true), recorded(tokens[0])},
		{"an open request in its window holds beside a fallen-back one", tokens, besideOlder(settled, false), open(tokens[2])},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			e.rowAgent = store.AgentCodex
			r := seedRelayRow(t, e, tc.tokens...)
			now := time.Now()
			if tc.arrange != nil {
				now = tc.arrange(t, e, r)
			}

			_, err := e.sendKeysAt(relayGuardWindow, now, api.SendKeysParams{InstanceID: r.ID, Text: "1"})

			if tc.advice != "" {
				want := api.ErrSendKeysWhileRelayed
				switch {
				case strings.HasSuffix(tc.advice, " fell back"):
					want = api.ErrRelayFallenBack
				case strings.HasSuffix(tc.advice, " is not proven gone"):
					want = api.ErrDialogMaybeOpen
				}
				adviceAssertAdvice(t, err, want, tc.advice)
				e.assertNoTmuxCall(t)
				if want == api.ErrDialogMaybeOpen { // a verdict recorded before v7 reads closed since its decided_at
					d := assertDialogMaybeOpen(t, err, tc.tokens[0], store.StateCheckPermission)
					pr, gerr := e.st.GetPermissionRequest(r.ID, tc.tokens[0])
					if gerr != nil || d.UnprovenSince == nil || !d.UnprovenSince.Equal(pr.DecidedAt) {
						t.Errorf("err_details unproven_since = %v (%v); want the request's decided_at %v", d.UnprovenSince, gerr, pr.DecidedAt)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("SendKeys: %v; want the guard released", err)
			}
			e.assertDelivered(t, r.Socket, r.Spawn.Identity.PaneID, "1")
		})
	}
}
