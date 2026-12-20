package api_test

// advice_follow_pane_test.go (b.fji E1-E9, F6; b.kdf F7): each refusal of send-keys,
// read-pane, pause and decide that says what to do next is followed
// literally, on the kill and pane-verb fixtures (fake tmux, injected clock).
// The agent's input box is modelled from the keys calls (paneInput,
// pane_input_fixture_test.go), so a retry that types or submits twice is seen.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// advPaneNothingRetry is the unreadable refusal's advice before any keys went (E1, E4).
const advPaneNothingRetry = "nothing was done; retry later"

// advPaneRetryLater follows "retry later" on call: refused with advice and
// nothing sent, refused unchanged while the scripted condition holds, then
// (the script used up) it must succeed.
func advPaneRetryLater(t *testing.T, e *killEnv, advice string, call func() error) {
	t.Helper()
	first := call()
	adviceAssertAdvice(t, first, api.ErrTmuxUnresponsive, advice)
	if again := call(); errText(again) != errText(first) {
		t.Errorf("retried while tmux still fails: %v; want the same refusal %v", again, first)
	}
	e.assertNothingSent(t)
	if err := call(); err != nil {
		t.Fatalf("retried once tmux answers: %v; want success", err)
	}
}

// advPaneVerb starts a pane verb on r: it returns the call and the check of
// its effect once the call succeeded.
type advPaneVerb func(t *testing.T, e *killEnv, r killRow) (call func() error, done func(*testing.T))

// advPaneSendKeys is send-keys of skaText; done: the agent got it submitted once.
func advPaneSendKeys(_ *testing.T, e *killEnv, r killRow) (func() error, func(*testing.T)) {
	in := watchPaneInput(e, r.Spawn.Identity.PaneID, false)
	return func() error { _, err := e.sendKeys(skaParams(r)); return err },
		func(t *testing.T) { in.assertSubmittedOnce(t, skaText) }
}

// advPaneReadPane is read-pane; done: the last call read the agent's pane.
func advPaneReadPane(t *testing.T, e *killEnv, r killRow) (func() error, func(*testing.T)) {
	e.setPaneTexts(r.Socket)
	var got api.ReadPaneResult
	return func() (err error) {
			got, err = e.readPaneClient(t, api.ReadPaneParams{InstanceID: r.ID})
			return err
		}, func(t *testing.T) {
			if want := paneText(r.Socket, r.Spawn.Identity.PaneID); got.Pane != want {
				t.Errorf("read-pane = %q; want the agent's pane %q", got.Pane, want)
			}
		}
}

// advPanePause is pause on an agent that exits on its first /exit; done: /exit submitted once, row ended.
func advPanePause(t *testing.T, e *killEnv, r killRow) (func() error, func(*testing.T)) {
	fastPausePolls(t)
	in := paneAgentExiting(t, e, r, false, 1)
	return func() error { _, err := e.pause(pauseParams(r)); return err },
		func(t *testing.T) {
			in.assertSubmittedOnce(t, exitText)
			pauAssertState(t, e, r.ID, store.StateEnded)
		}
}

// TestAdviceFollow_E1_PaneVerbLookupUnreadableRetryLater: E1 "nothing was
// done; retry later" after an unreadable lookup or pane listing; the same
// call re-issued is refused alike while tmux fails, then does its work.
func TestAdviceFollow_E1_PaneVerbLookupUnreadableRetryLater(t *testing.T) {
	// Serial: it changes the pause wait's process-wide poll knobs (api.SetPauseTestKnobs).
	failures := []struct {
		name   string
		call   tmux.Call
		script tmuxfix.Script
	}{
		{"lookup timed out", tmux.CallLookup, tmuxfix.Script{Failure: tmux.FailTimeout, Times: 2}},
		{"pane listing gave an unrecognised reply", tmux.CallListPanes, tmuxfix.Script{Failure: tmux.FailUnrecognized,
			FirstLine: "list-panes: unexpected reply", ExitStatus: 1, HadStdout: true, Times: 2}},
	}
	// send-keys types on a pane-only Droid row and pause exits a Codex row:
	// a covered Claude row's send-keys is admission and its pause keyless.
	verbs := []struct {
		name  string
		start advPaneVerb
		agent string
	}{{"send-keys", advPaneSendKeys, store.AgentDroid}, {"read-pane", advPaneReadPane, store.AgentClaude},
		{"pause", advPanePause, store.AgentCodex}}
	for _, v := range verbs {
		for _, f := range failures {
			t.Run(v.name+"/"+f.name, func(t *testing.T) {
				e := newKillEnv(t)
				e.rowAgent = v.agent
				r := e.seedRow(t, killRowSpec{})
				call, done := v.start(t, e, r)
				e.rec.Script(r.Socket, f.script, f.call)

				advPaneRetryLater(t, e, advPaneNothingRetry, call)

				done(t)
			})
		}
	}
}

// TestAdviceFollow_E4_ReadPaneCaptureFailedRetryLater: E4 "nothing was done;
// retry later" after a failed capture; read-pane re-issued reads the pane once tmux answers.
func TestAdviceFollow_E4_ReadPaneCaptureFailedRetryLater(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		script tmuxfix.Script
	}{
		{"capture timed out", tmuxfix.Script{Failure: tmux.FailTimeout, Times: 2}},
		{"capture failed, the follow-up lookup found the session", tmuxfix.Script{Failure: tmux.FailNoServer, Times: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			r := e.seedRow(t, killRowSpec{})
			call, done := advPaneReadPane(t, e, r)
			e.rec.Script(r.Socket, tc.script, tmux.CallCapture)

			advPaneRetryLater(t, e, advPaneNothingRetry, call)

			done(t)
		})
	}
}

// advPaneKeysFailure is a failed keys call: the call scripted to fail once,
// whether a timed-out call reached the pane, the advice its description
// carries and what the agent's input box holds before the first call.
type advPaneKeysFailure struct {
	name    string
	call    tmux.Call
	script  tmuxfix.Script
	reached bool
	advice  string
	typed   string
}

// The keys-failure advice sentences (SR-1.4, SR-7.3; b.9o4): send-keys names
// its follow-up (read-pane, and send-keys with empty text, which presses
// Enter only); pause keeps "retry later", its retry clearing the line first.
const (
	advSendKeysTextTimeout    = "the keys may have been delivered; read-pane; if the text is typed, send-keys with empty text, otherwise the same send-keys"
	advSendKeysEnterTimeout   = "the keys may have been delivered; the text may be typed but not submitted; send-keys with empty text submits it"
	advSendKeysNotSubmitted   = "the text may be typed but not submitted; send-keys with empty text submits it"
	advPauseKeysMayHaveRetry  = "the keys may have been delivered; retry later"
	advPauseEnterTimeoutRetry = "the keys may have been delivered; the text may be typed but not submitted; retry later"
	advPauseNotSubmittedRetry = "the text may be typed but not submitted; retry later"
)

// advSendKeysEmptyTextManifest is what send-keys' manifest text (help, MCP
// tools/list) says empty text does, which "send-keys with empty text" relies on.
const advSendKeysEmptyTextManifest = "(empty text: Enter only)"

// pause's line clear (C-u) failing before /exit (b.9o4): its descriptions
// name the key send, word for word at the default 2 s action timeout, and
// end "retry later"; a draft the agent's input box holds then is cleared by
// the retry's own line clear.
const (
	advPauseClearTimeout = "tmux key send failed: no answer within 2 s; the keys may have been delivered; retry later"
	advPauseClearReply   = "key send: unexpected reply"
	advPauseClearFailed  = "tmux key send failed: unrecognized reply: " + advPauseClearReply +
		"; tmux gave a reply agent-director does not recognise; the follow-up lookup found this launch's session; " +
		"nothing was done; retry later"
	advPauseDraft = "/mcp reconnect github"
)

// advPaneEnterFailures are a failed Enter after the text went through, its
// description carrying timedOut after a timeout and failed otherwise.
func advPaneEnterFailures(timedOut, failed string) []advPaneKeysFailure {
	once := func(f tmux.Failure) tmuxfix.Script { return tmuxfix.Script{Failure: f, Times: 1} }
	return []advPaneKeysFailure{
		{name: "Enter timed out before reaching the pane", call: callEnterKey, script: once(tmux.FailTimeout),
			advice: timedOut},
		{name: "Enter failed, the follow-up lookup found the session", call: callEnterKey,
			script: once(tmux.FailNoServer), advice: failed},
	}
}

// advPaneEnterSubmitted is a timed-out Enter that submitted what was typed,
// its description carrying advice.
func advPaneEnterSubmitted(what, advice string) advPaneKeysFailure {
	return advPaneKeysFailure{name: "Enter timed out after submitting " + what, call: callEnterKey,
		script: tmuxfix.Script{Failure: tmux.FailTimeout, Times: 1}, reached: true, advice: advice}
}

// advPaneKeysRefused seeds a live pane-only Droid row watching its agent's
// input box (a covered Claude row's send-keys types nothing), fails f's call
// once (an Enter failure on the lane's Enter send) and sends skaText, or the
// optional text, which must be refused with f's advice.
func advPaneKeysRefused(t *testing.T, f advPaneKeysFailure, texts ...string) (*killEnv, killRow, *paneInput) {
	t.Helper()
	text := skaText
	if len(texts) > 0 {
		text = texts[0]
	}
	e := newKillEnv(t)
	e.rowAgent = store.AgentDroid
	r := e.seedRow(t, killRowSpec{})
	in := watchPaneInput(e, r.Spawn.Identity.PaneID, f.reached)
	if f.call == callEnterKey {
		f.call = e.rowEnterCall()
	}
	e.rec.Script(r.Socket, f.script, f.call)
	_, err := e.sendKeys(api.SendKeysParams{InstanceID: r.ID, Text: text})
	adviceAssertAdvice(t, err, api.ErrTmuxUnresponsive, f.advice)
	return e, r, in
}

// TestAdviceFollow_E2_SendKeysTextTimeoutReadPaneThenEmptyText: E2 "the keys
// may have been delivered; read-pane; if the text is typed, send-keys with
// empty text, otherwise the same send-keys" after a single-piece text call
// timed out (b.ts6: short, 8192 and the 16000-byte bound); followed literally, the
// agent has the text submitted once.
func TestAdviceFollow_E2_SendKeysTextTimeoutReadPaneThenEmptyText(t *testing.T) {
	t.Parallel()
	adviceAssertManifest(t, "send-keys", "", advSendKeysEmptyTextManifest)
	timeout := tmuxfix.Script{Failure: tmux.FailTimeout, Times: 1}
	for _, text := range []string{skaText, strings.Repeat("s", 8192), strings.Repeat("s", 16000)} {
		for _, f := range []advPaneKeysFailure{
			{name: "the timed-out text call did not reach the pane", call: tmux.CallSendText, script: timeout,
				advice: advSendKeysTextTimeout},
			{name: "the timed-out text call typed the text", call: tmux.CallSendText, script: timeout, reached: true,
				advice: advSendKeysTextTimeout},
		} {
			t.Run(fmt.Sprintf("%d/%s", len(text), f.name), func(t *testing.T) {
				e, r, in := advPaneKeysRefused(t, f, text)

				read, err := e.readPaneClient(t, api.ReadPaneParams{InstanceID: r.ID})
				if err != nil {
					t.Fatalf("read-pane: %v; want the agent's pane", err)
				}
				p := api.SendKeysParams{InstanceID: r.ID, Text: text}
				if strings.Contains(read.Pane, text) {
					p.Text = ""
				}
				if _, err := e.sendKeys(p); err != nil {
					t.Fatalf("send-keys of %q after read-pane: %v; want delivery", p.Text, err)
				}
				in.assertSubmittedOnce(t, text)
			})
		}
	}
}

// b.ts6 v3: a timed-out long paste may have reached the input. Inspect
// without replaying text or Enter, with Enter and no_enter on each route.
func TestAdviceFollow_SendKeysLongTypedPasteTimeout(t *testing.T) {
	// Serial: it sets the process-wide paced-typing selection with api.SetClaudePacedTypingForTest.
	t.Cleanup(api.SetClaudePacedTypingForTest(false))
	for _, agent := range []string{store.AgentClaude, store.AgentCursor, store.AgentDroid} {
		text := strings.Repeat("s", 17000)
		if agent == store.AgentClaude {
			// b.n9u: inspect uncertain paste above Claude's Linux paced range.
			text = strings.Repeat("s", 32769)
		}
		for _, noEnter := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/no_enter_%t", agent, noEnter), func(t *testing.T) {
				e := newNativeSubmissionEnv(t)
				r := e.seedRow(t, killRowSpec{State: store.StateWaiting, Opts: agentRowOpts(agent,
					apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1))})
				e.env.Input = &capabilityDeliveryBackend{deliveryBackend: e.b, supported: false}
				transport := &typedPasteTmux{Recorder: e.rec}
				in := watchPaneInput(e.killEnv, r.Spawn.Identity.PaneID, true)
				lookupsAtText := 0
				e.rec.AfterCall(tmux.CallSendText, func(tmuxfix.SocketCall, error) {
					lookupsAtText = len(e.rec.SocketCallsOf(tmux.CallLookup))
				})
				e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailTimeout, Times: 1}, tmux.CallSendText)

				_, err := api.SendKeys(e.s, transport, e.env, api.SendKeysParams{InstanceID: r.ID, Text: text, NoEnter: noEnter})

				d := assertDeliveryError(t, err, "partial_input_unconfirmed", len(text), false)
				if d.Phase != "text_attempted" || !d.KeysSent {
					t.Errorf("paste timeout lost attempted facts: %+v", d)
				}
				calls := e.rec.SocketCallsOf(tmux.CallSendText)
				if len(calls) != 1 || calls[0].Text != text || !calls[0].Paste || calls[0].PressEnter ||
					calls[0].Socket != r.Socket || calls[0].Target != r.Spawn.Identity.PaneID {
					t.Fatalf("paste timeout: text attempts=%d; want one whole paste to the owned pane", len(calls))
				}
				if len(transport.enters) != 1 || transport.missingCheck || !slices.Equal(transport.gates, []bool{false}) {
					t.Fatalf("paste timeout bypassed its guarded boundary: calls=%v gates=%v", transport.enters, transport.gates)
				}
				if len(ordinaryEnters(e.killEnv)) != 0 || len(in.submitted) != 0 || in.box != text {
					t.Fatal("timed-out paste must remain unsubmitted with no following Enter")
				}
				if len(e.rec.SocketCallsOf(tmux.CallLookup)) != lookupsAtText {
					t.Fatal("uncertain paste caused a follow-up lookup")
				}
				adviceAssertAdvice(t, err, api.ErrSubmissionUnconfirmed, "read-pane before sending again, and do not resend the text blindly")
				pane, readErr := e.readPaneClient(t, api.ReadPaneParams{InstanceID: r.ID})
				if readErr != nil || pane.Pane != text {
					t.Fatalf("inspection after paste timeout: bytes=%d err=%v; want the delivered text", len(pane.Pane), readErr)
				}
				if len(e.rec.SocketCallsOf(tmux.CallSendText)) != 1 || len(ordinaryEnters(e.killEnv)) != 0 ||
					len(in.submitted) != 0 || in.box != text {
					t.Fatal("read-pane inspection added or submitted input")
				}
			})
		}
	}
}

// TestAdviceFollow_E3_SendKeysEnterFailedEmptyTextSubmits: E3 "the text may
// be typed but not submitted; send-keys with empty text submits it" (after a
// timeout, "the keys may have been delivered; " first) after the Enter call
// failed; send-keys with empty text must leave the text submitted once, also
// when the timed-out Enter had submitted it (Enter on an empty input submits
// nothing).
func TestAdviceFollow_E3_SendKeysEnterFailedEmptyTextSubmits(t *testing.T) {
	t.Parallel()
	adviceAssertManifest(t, "send-keys", "", advSendKeysEmptyTextManifest)
	failures := append(advPaneEnterFailures(advSendKeysEnterTimeout, advSendKeysNotSubmitted),
		advPaneEnterSubmitted("the text", advSendKeysEnterTimeout))
	for _, f := range failures {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			e, r, in := advPaneKeysRefused(t, f)

			if _, err := e.sendKeys(api.SendKeysParams{InstanceID: r.ID}); err != nil {
				t.Fatalf("send-keys with empty text: %v; want Enter delivered", err)
			}
			in.assertSubmittedOnce(t, skaText)
		})
	}
}

// TestAdviceFollow_E5_PauseKeysFailedRetryLater: E5 "the keys may have been
// delivered; retry later" (and pause's Enter failures, "the text may be typed
// but not submitted; retry later", and its line clear's, "tmux key send
// failed: ... retry later"); pause re-issued must end the row and never
// submit /exit/exit or /exit joined to a draft: a no-op on a finished row,
// else /exit submitted once, the input line cleared before it is typed
// (b.9o4).
func TestAdviceFollow_E5_PauseKeysFailedRetryLater(t *testing.T) {
	// Serial: it changes the pause wait's process-wide poll knobs (api.SetPauseTestKnobs).
	timeout := tmuxfix.Script{Failure: tmux.FailTimeout, Times: 1}
	failures := append([]advPaneKeysFailure{
		{name: "the line clear timed out before reaching the pane, a draft typed", call: tmux.CallSendKey,
			script: timeout, advice: advPauseClearTimeout, typed: advPauseDraft},
		{name: "the line clear timed out after clearing a draft", call: tmux.CallSendKey, script: timeout,
			reached: true, advice: advPauseClearTimeout, typed: advPauseDraft},
		{name: "the line clear failed, the follow-up lookup found the session, a draft typed", call: tmux.CallSendKey,
			script: tmuxfix.Script{Failure: tmux.FailUnrecognized, FirstLine: advPauseClearReply, ExitStatus: 1, Times: 1},
			advice: advPauseClearFailed, typed: advPauseDraft},
		{name: "the /exit text call timed out before reaching the pane", call: tmux.CallSendText, script: timeout,
			advice: advPauseKeysMayHaveRetry},
		{name: "the /exit text call timed out after typing /exit", call: tmux.CallSendText, script: timeout,
			reached: true, advice: advPauseKeysMayHaveRetry},
		advPaneEnterSubmitted("/exit", advPauseEnterTimeoutRetry),
	}, advPaneEnterFailures(advPauseEnterTimeoutRetry, advPauseNotSubmittedRetry)...)
	for _, f := range failures {
		t.Run(f.name, func(t *testing.T) {
			fastPausePolls(t)
			e := newKillEnv(t)
			e.rowAgent = store.AgentCodex // a covered Claude row's pause types no keys
			r := e.seedRow(t, killRowSpec{})
			in := paneAgentExiting(t, e, r, f.reached, 1)
			in.box = f.typed
			e.rec.Script(r.Socket, f.script, f.call)

			_, err := e.pause(pauseParams(r))
			adviceAssertAdvice(t, err, api.ErrTmuxUnresponsive, f.advice)

			if _, err := e.pause(pauseParams(r)); err != nil {
				t.Fatalf("re-issued pause: %v; want the row ended (agent got %q, %q left typed)", err, in.submitted, in.box)
			}
			in.assertSubmittedOnce(t, exitText)
			pauAssertState(t, e, r.ID, store.StateEnded)
		})
	}
}

// The relay guard's advice (b.2b8, b.ah6, b.ceq; b.146 rule 7): send-keys'
// refusal says only to answer the open request it names with decide, or to
// retry send-keys later when the request it names is decided (E6);
// ErrRelayFallenBack, from decide and from a plain send-keys, says to answer
// the request at the pane with send-keys and its request_token, or to close it
// with record-pane-answer (E7, b.pzy, b.146 decision 10 A); decide's refusal
// when the Spawn is not shown sitting on that request alone says not to answer
// it at the pane (F6, b.t6e). A request the relay hook denied at its deadline
// is ErrAlreadyDecided naming that deny.
const (
	advRelayFallenBack = "answer it at the pane with send-keys and its request_token, " +
		"or, if it was answered outside agent-director, close it with record-pane-answer"
	advDecideNotShown     = "so its permission dialog cannot be shown to be on screen; do not answer it at the pane"
	advDecideHookTimedOut = `already decided as "deny" (decision_reason "timeout")`
)

// advPaneAnswer follows E7's first branch literally on r's request token at
// now (relayGuardWindow): read-pane of the agent's pane, then send-keys with
// the token, as allow, the key "1" and read-pane's pane_sha256. It returns
// that send-keys' run.
func advPaneAnswer(t *testing.T, e *killEnv, r killRow, token string, now time.Time) verbRun[struct{}] {
	t.Helper()
	e.rec.SetCapture(r.Socket, r.Spawn.Identity.PaneID, "the agent's pane\n")
	res, err := e.readPaneClient(t, api.ReadPaneParams{InstanceID: r.ID})
	if err != nil {
		t.Fatalf("read-pane: %v", err)
	}
	return runVerb(e, func() (struct{}, error) {
		_, err := e.sendKeysAt(relayGuardWindow, now, api.SendKeysParams{InstanceID: r.ID, RequestToken: token,
			As: "allow", Key: "1", ExpectPaneSHA256: res.PaneSHA256})
		return struct{}{}, err
	})
}

// advAssertPaneAnswered fails unless run sent the one key "1" to r's agent
// pane, no Enter, and request token reads pane_answer sent, decision allow.
func advAssertPaneAnswered(t *testing.T, e *killEnv, r killRow, token string, run verbRun[struct{}]) {
	t.Helper()
	if run.err != nil {
		t.Fatalf("pane answer (send-keys with request_token %s): %v; want it accepted", token, run.err)
	}
	assertOneKey(t, run.calls, r.Spawn.Identity.PaneID, "1", paneAnswerBeforeKey...)
	if pr, err := e.st.GetPermissionRequest(r.ID, token); err != nil || pr.PaneAnswer != store.PaneAnswerSent || pr.Decision != "allow" {
		t.Errorf("request %s = %+v, %v; want pane_answer sent, decision allow", token, pr, err)
	}
}

// advSendKeysAnswerWithDecide is E6's advice naming token, the open request holding the relay guard.
func advSendKeysAnswerWithDecide(token string) string {
	return "is awaiting a relayed permission decision on request " + token + "; answer it with decide"
}

// advSendKeysRetryLater is E6's advice naming token, the decided request holding the relay guard (b.ceq).
func advSendKeysRetryLater(token string) string {
	return "the relayed permission verdict on request " + token +
		" is recorded and its relay hook may still be delivering it; retry send-keys later"
}

// advRelayAdvice is adviceAssertAdvice for a relay refusal, which ends with its
// advice and states no release time or margin: agent-director absorbs them (b.ah6).
func advRelayAdvice(t *testing.T, err, want error, advice string) {
	t.Helper()
	adviceAssertAdvice(t, err, want, advice)
	desc := errText(err)
	if !strings.HasSuffix(desc, advice) {
		t.Errorf("description %q\nwant it to end with %q", desc, advice)
	}
	for _, w := range []string{"releases", "1 s", "delivery window", "margin", "already has"} {
		if strings.Contains(desc, w) {
			t.Errorf("description %q states a release time (%q); want only what to call (b.ah6)", desc, w)
		}
	}
}

// advRequestCreatedAt is the stored created_at of r's request A.
func advRequestCreatedAt(t *testing.T, e *killEnv, r killRow) time.Time {
	t.Helper()
	pr, err := e.st.GetPermissionRequest(r.ID, storefix.TestRequestTokenA)
	if err != nil {
		t.Fatalf("GetPermissionRequest: %v", err)
	}
	return pr.CreatedAt
}

// advRelayHookClock is a forward-only clock from createdAt, request A's stored created_at; with deny > 0, A's live
// relay hook records its timeout deny, which closes the dialog, as the clock reaches createdAt + deny.
func advRelayHookClock(t *testing.T, e *killEnv, r killRow, createdAt time.Time, deny time.Duration) (*time.Time, func(time.Time)) {
	now, at := createdAt, createdAt.Add(deny)
	return &now, func(to time.Time) {
		if deny > 0 && now.Before(at) && !to.Before(at) {
			relayHookTimeout(t, e, r.ID, storefix.TestRequestTokenA)
		}
		now = to
	}
}

// TestAdviceFollow_E6_SendKeysWhileRelayedAnswerWithDecide: E6 "on request <token>; answer it with decide"; decide on
// that token records the verdict, is ErrAlreadyDecided by a live relay hook's late timeout deny with nothing typed
// (b.z6g), or is ErrRelayFallenBack, whose advice (E7) followed at once answers the request at the pane with one key
// (b.ah6; b.146 rule 8).
func TestAdviceFollow_E6_SendKeysWhileRelayedAnswerWithDecide(t *testing.T) {
	t.Parallel()
	// The hook's timeout path (deny, then working) ends 1.5 s past its poll deadline, created_at + window.
	lateDeny := relayGuardWindow + 1500*time.Millisecond
	cases := []struct {
		name string
		age  time.Duration // the request's age when send-keys is refused
		deny time.Duration // after created_at, when a live relay hook's timeout deny lands; 0: none does
		want error         // decide's outcome; nil: the verdict recorded
	}{
		{"request in its window", relayGuardWindow / 2, 0, nil},
		{"request just before decide starts refusing it", relayGuardWindow - api.RelayKillSafetyMargin - time.Nanosecond, 0, nil},
		{"request as decide starts refusing it", relayGuardWindow - api.RelayKillSafetyMargin, 0, api.ErrRelayFallenBack},
		{"request just before its relay hook settles", relayGuardSettled - time.Nanosecond, 0, api.ErrRelayFallenBack},
		{"request just before its live relay hook's late timeout deny", lateDeny - time.Nanosecond, lateDeny,
			store.ErrAlreadyDecided},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			e.rowAgent = store.AgentCodex // a covered Claude row's send-keys is admission, not keys
			r := seedRelayRow(t, e, storefix.TestRequestTokenA)
			createdAt := advRequestCreatedAt(t, e, r)
			now, advance := advRelayHookClock(t, e, r, createdAt, tc.deny)
			advance(createdAt.Add(tc.age))
			send := func() error {
				_, err := e.sendKeysAt(relayGuardWindow, *now, api.SendKeysParams{InstanceID: r.ID, Text: "1"})
				return err
			}
			advRelayAdvice(t, send(), api.ErrSendKeysWhileRelayed, advSendKeysAnswerWithDecide(storefix.TestRequestTokenA))
			e.assertNoTmuxCall(t)

			// The advice, literally: decide the request it names; decide's wait moves the clock.
			_, err := api.DecideWithSleep(e.st, api.RelayView{Window: relayGuardWindow, Now: func() time.Time { return *now }}, func(d time.Duration) { advance(now.Add(d)) },
				api.DecideParams{InstanceID: r.ID, RequestToken: storefix.TestRequestTokenA, Decision: "allow"})

			switch tc.want {
			case nil:
				if err != nil {
					t.Fatalf("decide: %v; want the verdict recorded for the relay hook to deliver", err)
				}
				if pr, err := e.st.GetPermissionRequest(r.ID, storefix.TestRequestTokenA); err != nil || pr.Decision != "allow" {
					t.Errorf("request after decide: decision %q, %v; want allow recorded", pr.Decision, err)
				}
			case store.ErrAlreadyDecided:
				// The hook's deny closed the dialog; no keys reached the pane while it was open.
				assertOneSentinel(t, err, store.ErrAlreadyDecided)
				adviceAssertPhrase(t, err, advDecideHookTimedOut)
				e.assertNoTmuxCall(t)
			default:
				advRelayAdvice(t, err, api.ErrRelayFallenBack, advRelayFallenBack)
				advAssertPaneAnswered(t, e, r, storefix.TestRequestTokenA, advPaneAnswer(t, e, r, storefix.TestRequestTokenA, *now))
			}
		})
	}
}

// TestAdviceFollow_E6_SendKeysWhileRelayedDecidedRequestRetryLater: E6 "the relayed permission verdict on request
// <token> is recorded and its relay hook may still be delivering it; retry send-keys later" naming the one request,
// recorded before schema v7 and allowed in its window (b.ceq). send-keys retried is refused alike until that relay
// hook is presumed settled (b.z6g), whether the agent moved on (the hook delivered) or not (it died), since rule 7
// reads the requests in every live state (b.146). Then the recorded verdict is no proof its dialog is gone (b.146
// step 2c): retried, it is ErrDialogMaybeOpen until the agent's next Stop proves the request gone; then it delivers.
func TestAdviceFollow_E6_SendKeysWhileRelayedDecidedRequestRetryLater(t *testing.T) {
	t.Parallel()
	tok := storefix.TestRequestTokenA
	for _, tc := range []struct {
		name      string
		delivered bool // the relay hook delivers the allow; otherwise it died after the allow was recorded
	}{
		{"the relay hook delivers the verdict", true},
		{"the relay hook died before delivering the verdict", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			e.rowAgent = store.AgentCodex // a covered Claude row's send-keys is admission, not keys
			r := seedRelayRow(t, e, tok)
			createdAt := advRequestCreatedAt(t, e, r)
			now := createdAt.Add(relayGuardWindow / 2)
			if _, err := api.Decide(e.st, api.RelayView{Window: relayGuardWindow, Now: func() time.Time { return now }},
				api.DecideParams{InstanceID: r.ID, RequestToken: tok, Decision: "allow"}); err != nil {
				t.Fatalf("decide in the window: %v; want the allow recorded", err)
			}
			send := func() error {
				_, err := e.sendKeysAt(relayGuardWindow, now, api.SendKeysParams{InstanceID: r.ID, Text: "1"})
				return err
			}

			first := send()
			advRelayAdvice(t, first, api.ErrSendKeysWhileRelayed, advSendKeysRetryLater(tok))
			e.assertNoTmuxCall(t)

			if tc.delivered {
				// The agent runs the tool; no other request is open, so its move to
				// working takes the row out of check_permission.
				if err := seedAgentState(e.st, e.dbPath, r.ID, store.StateWorking); err != nil {
					t.Fatalf("agent's move to working: %v", err)
				}
			}
			// The advice, literally: send-keys again later. Up to its relay hook's
			// settling the same refusal comes back, whatever the row's state.
			now = createdAt.Add(relayGuardSettled - time.Nanosecond)
			if again := send(); errText(again) != errText(first) {
				t.Errorf("send-keys retried before the relay hook settles: %v; want the same refusal %v", again, first)
			}
			e.assertNoTmuxCall(t)

			now = now.Add(time.Nanosecond) // the request's relay hook is presumed settled
			row, err := e.st.GetSpawn(r.ID)
			if err != nil {
				t.Fatalf("GetSpawn: %v", err)
			}
			assertDialogMaybeOpen(t, send(), tok, row.State)
			e.assertNoTmuxCall(t)
			proveGone(t, e, r.ID, turnEnd()) // the agent's next Stop
			e.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
				a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
				return a.Applied, a.Reason
			})
			if err := send(); err != nil {
				t.Fatalf("send-keys retried later: %v; want delivery", err)
			}
			assertFallbackPaste(t, e.rec.SocketCalls(), r.Socket, r.Spawn.Identity.PaneID, "1")
		})
	}
}

// TestAdviceFollow_E7_RelayFallenBackAnswerAtPaneOrRecord: E7 "answer it at the pane with send-keys and its
// request_token, or, if it was answered outside agent-director, close it with record-pane-answer" (b.146 rules 8, 13;
// decision 10 A), from decide and from a plain send-keys on a request whose relay hook is gone, followed both ways: a
// pane answer sends one key and closes the request; a record after a person answered at tmux closes it too. Either
// way plain send-keys is no longer ErrRelayFallenBack but ErrDialogMaybeOpen until the main agent's Stop proves the
// request gone (b.146 step 2c), then types again. ErrRelayFallenBack's Go doc says it arrives within seconds, from
// either verb, and no description says the dialog is on screen.
func TestAdviceFollow_E7_RelayFallenBackAnswerAtPaneOrRecord(t *testing.T) {
	t.Parallel()
	adviceAssertGoDoc(t, "decide.go", "ErrRelayFallenBack", "so the refusal arrives within seconds of the hook's end")
	adviceAssertGoDoc(t, "decide.go", "ErrRelayFallenBack", "SendKeys without a request token (b.146 rule 7)")
	adviceAssertGoDoc(t, "decide.go", "ErrRelayFallenBack", "The request is closed by a pane answer through SendKeys with "+
		"its request token, or, when it was answered outside agent-director, by RecordPaneAnswer")
	tok := storefix.TestRequestTokenA
	for _, branch := range []string{"pane answer", "record-pane-answer"} {
		for _, from := range []string{"decide", "send-keys"} {
			t.Run(branch+" after "+from, func(t *testing.T) {
				t.Parallel()
				p := newCodexPAEnv(t) // a covered Claude row's plain send-keys is admission, not keys
				var err error
				if from == "decide" {
					_, err = api.Decide(p.st, p.view(), api.DecideParams{InstanceID: p.r.ID, RequestToken: tok, Decision: "deny"})
				} else {
					err = p.sendKeys(p.plain("hi"))
				}
				advRelayAdvice(t, err, api.ErrRelayFallenBack, advRelayFallenBack)
				if strings.Contains(err.Error(), "on screen") {
					t.Errorf("description %q says the dialog is on screen", err)
				}
				p.assertNoTmuxCall(t)

				if branch == "pane answer" {
					run := p.sendKeysRun(p.answer(tok, "deny", "Escape"))
					if run.err != nil {
						t.Fatalf("pane answer: %v", run.err)
					}
					assertOneKey(t, run.calls, p.r.Spawn.Identity.PaneID, "Escape", paneAnswerBeforeKey...)
				} else {
					p.setPane("answered by a person at tmux\n")
					p.now = p.now.Add(2 * time.Second) // the refusal recorded hook_gone_at
					if _, err := p.recordPaneAnswer(p.outside(tok, "unknown")); err != nil {
						t.Fatalf("record-pane-answer: %v", err)
					}
				}
				if pr := p.request(t, tok); pr.AwaitsAnswer() {
					t.Errorf("request A = %+v; want it closed", pr)
				}
				assertDialogMaybeOpen(t, p.sendKeys(p.plain("next")), tok, store.StateCheckPermission)
				p.prove(t, turnEnd())
				if p.isCodex() {
					p.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
						a := storefix.ApplyAgentHook(t, p.st, p.r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
						return a.Applied, a.Reason
					})
				}
				if err := p.sendKeys(p.plain("next")); err != nil {
					t.Errorf("plain send-keys once the main agent's Stop proved it gone: %v; want it typed", err)
				}
			})
		}
	}
}

// TestAdviceFollow_E7_DecideFallenBackOtherRequestHoldsGuard: E7's pane answer while another request B's relay hook
// may still answer is ErrSendKeysWhileRelayed naming B (b.146 rule 7, row 3), whose advice (E6, "answer it with
// decide") followed lets B's hook ack its verdict and exit; the pane answer on A then lands.
func TestAdviceFollow_E7_DecideFallenBackOtherRequestHoldsGuard(t *testing.T) {
	t.Parallel()
	tokA, tokB := storefix.TestRequestTokenA, storefix.TestRequestTokenB
	p := newCodexPAEnv(t) // a covered Claude row takes no pane answer keys
	hookB := api.ProcessIdentity{PID: 54322, Starttime: relayEnvHook.Starttime, PIDNamespace: relayNS}
	p.pc.Set(hookB.PID, procfix.Alive(hookB.Starttime))
	p.seedRequest(t, tokB, "toolu_01B", hookB) // a subagent's request, its hook polling
	_, err := api.Decide(p.st, p.view(), api.DecideParams{InstanceID: p.r.ID, RequestToken: tokA, Decision: "allow"})
	advRelayAdvice(t, err, api.ErrRelayFallenBack, advRelayFallenBack)

	refused := p.sendKeysRun(p.answer(tokA, "allow", "1"))
	advRelayAdvice(t, refused.err, api.ErrSendKeysWhileRelayed, advSendKeysAnswerWithDecide(tokB))
	if len(refused.calls) != 0 {
		t.Fatalf("calls = %v; want none", paKinds(refused.calls))
	}
	// Establish B's verdict with a finite setup budget; advance the fixture's ack clock.
	if _, err := api.DecideWithSleep(p.st, p.view(), func(d time.Duration) { p.now = p.now.Add(d) }, api.DecideParams{InstanceID: p.r.ID, RequestToken: tokB, Decision: "allow",
		MaxWaitMs: ptr(int64(10000))}); err != nil {
		t.Fatalf("decide %s, which the refusal names: %v; want the verdict recorded", tokB, err)
	}
	if _, _, ok, err := p.st.AckRelayDecision(p.r.ID, tokB, p.now, store.DefaultLockWait, nil); err != nil || !ok {
		t.Fatalf("B's hook acks = %v, %v", ok, err)
	}
	p.pc.Set(hookB.PID, procfix.Gone())

	run := p.sendKeysRun(p.answer(tokA, "allow", "1"))
	if run.err != nil {
		t.Fatalf("pane answer on A once B's hook delivered: %v; want it accepted", run.err)
	}
	assertOneKey(t, run.calls, p.r.Spawn.Identity.PaneID, "1", paneAnswerBeforeKey...)
}

// TestAdviceFollow_E7_DecideFallenBackAnswerAtPane: E7 "answer it at the pane
// with send-keys and its request_token", for a request recorded before schema
// v7 (judged by time). A caller that branches on decide's error name and
// answers at the pane at once (read-pane, then one key with the request's
// token), at the instant decide returned, is not refused by the relay guard
// (b.ah6) and never types into the agent's prompt after a live relay hook denied
// the request at its poll deadline (b.pzy). Decide's earliest refusal, window
// - 1 s (SR-4.2, SR-4.4), is TestDecideDeliverabilityBoundary's.
func TestAdviceFollow_E7_DecideFallenBackAnswerAtPane(t *testing.T) {
	t.Parallel()
	adviceAssertManifest(t, "decide", "", "first wins (else ErrAlreadyDecided)",
		"Hook gone: immediate ErrRelayFallenBack.")
	settled := relayGuardSettled // decide's last read of the request and the guard's release
	ages := []struct {
		name string
		age  time.Duration // the request's age when decide is called
	}{
		{"request an hour past its window", 2 * relayGuardWindow},
		{"request at decide's last read of it", settled},
		{"request just before decide's last read of it", settled - time.Nanosecond},
		{"request a margin past its window", relayGuardWindow + api.RelayKillSafetyMargin},
		{"request at the end of its window", relayGuardWindow},
		{"request as decide starts refusing it", relayGuardWindow - api.RelayKillSafetyMargin},
	}
	hooks := []struct {
		name string
		deny time.Duration // after created_at, when the live relay hook's timeout deny lands; 0: the hook is dead
	}{
		{"relay hook dead", 0},
		{"relay hook alive to its poll deadline", relayGuardWindow},
		// The hook's poll deadline is created_at + window (b.z6g); its timeout
		// path (deny, then working) may land up to just before decide's last read.
		{"relay hook alive, its timeout deny landing just before decide's last read", settled - time.Nanosecond},
	}
	for _, a := range ages {
		for _, h := range hooks {
			hookAlive := h.deny > 0
			if hookAlive && a.age >= h.deny {
				continue // the hook denied before decide was called: TestDecideFirstCallWins's path
			}
			t.Run(a.name+"/"+h.name, func(t *testing.T) {
				e := newKillEnv(t)
				e.rowAgent = store.AgentCodex // a covered Claude row takes no pane answer keys
				r := seedRelayRow(t, e, storefix.TestRequestTokenA)
				createdAt := advRequestCreatedAt(t, e, r)
				now, advance := advRelayHookClock(t, e, r, createdAt, h.deny)
				advance(createdAt.Add(a.age))

				_, err := api.DecideWithSleep(e.st, api.RelayView{Window: relayGuardWindow, Now: func() time.Time { return *now }}, func(d time.Duration) { advance(now.Add(d)) },
					api.DecideParams{InstanceID: r.ID, RequestToken: storefix.TestRequestTokenA, Decision: "allow"})
				answered := false
				var run verbRun[struct{}]
				if errors.Is(err, api.ErrRelayFallenBack) {
					// At once: the clock stays at the instant decide returned.
					run = advPaneAnswer(t, e, r, storefix.TestRequestTokenA, *now)
					answered = true
				}

				if !hookAlive {
					advRelayAdvice(t, err, api.ErrRelayFallenBack, advRelayFallenBack)
					advAssertPaneAnswered(t, e, r, storefix.TestRequestTokenA, run)
					return
				}
				assertOneSentinel(t, err, store.ErrAlreadyDecided)
				adviceAssertPhrase(t, err, advDecideHookTimedOut)
				if answered {
					t.Errorf("the answer was sent at the pane, but the live relay hook's timeout deny (%v after created_at) "+
						"closes the dialog: the answer lands in the agent's prompt", h.deny)
				}
				e.assertNoTmuxCall(t)
			})
		}
	}
}

// TestAdviceFollow_F6_DecideNotShownDoNotAnswerAtPane: F6 "so its permission dialog cannot be shown to be on screen;
// do not answer it at the pane". Request A, recorded before schema v7, had its dialog answered at the pane after its
// relay hook was killed, leaving its record open; a caller that branches on decide's error name types nothing into
// Claude's prompt (b.t6e). The advice is in the error text only: decide's manifest Description no longer carries it.
func TestAdviceFollow_F6_DecideNotShownDoNotAnswerAtPane(t *testing.T) {
	t.Parallel()
	tokA, tokB := storefix.TestRequestTokenA, storefix.TestRequestTokenB
	cases := []struct {
		name  string
		after func(t *testing.T, e *killEnv, r killRow, now time.Time) // what the agent did after A's pane answer
	}{
		{"the agent's Stop", func(t *testing.T, e *killEnv, r killRow, _ time.Time) {
			if err := seedAgentState(e.st, e.dbPath, r.ID, store.StateWaiting); err != nil {
				t.Fatalf("agent's Stop: %v", err)
			}
		}},
		// B's decided verdict no longer holds the send-keys guard once A has fallen back (b.ceq).
		{"the agent's next request decided", func(t *testing.T, e *killEnv, r killRow, now time.Time) {
			storefix.SeedOpenPermissionRequests(t, e.st, r.ID, []string{tokB})
			if _, err := api.Decide(e.st, api.RelayView{Window: relayGuardWindow, Now: func() time.Time { return now }},
				api.DecideParams{InstanceID: r.ID, RequestToken: tokB, Decision: "allow"}); err != nil {
				t.Fatalf("decide %s in its window: %v", tokB, err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			r := seedRelayRow(t, e, tokA)
			storefix.SeedUndeliverablePermissionRequest(t, e.st, e.dbPath, r.ID, tokA, 2*relayGuardWindow)
			now := time.Now() // A is an hour past its window
			// The agent ran A's tool; its move to working is held while A's record is open.
			if err := seedAgentState(e.st, e.dbPath, r.ID, store.StateWorking); err != nil {
				t.Fatalf("agent's move to working: %v", err)
			}
			tc.after(t, e, r, now)

			_, err := api.DecideWithSleep(e.st, api.RelayView{Window: relayGuardWindow, Now: func() time.Time { return now }}, func(d time.Duration) { now = now.Add(d) },
				api.DecideParams{InstanceID: r.ID, RequestToken: tokA, Decision: "allow"})
			if errors.Is(err, api.ErrRelayFallenBack) { // E7's advice, as a caller branching on the name follows it
				_, _ = e.sendKeysAt(relayGuardWindow, now, api.SendKeysParams{InstanceID: r.ID, Text: "1"})
			}

			advRelayAdvice(t, err, store.ErrNoOpenPermissionRequest, advDecideNotShown)
			e.assertNoTmuxCall(t) // the advice followed: nothing typed into Claude's prompt
		})
	}
}

// decideStep is one arrangement of a decide case's store, before decide runs.
type decideStep func(t *testing.T, s *store.Store, dbPath string)

// decideSpawnEnds is a DecideStore that runs end once, right after decide's first read of the Spawn: the Spawn
// finishes between that read and the guarded write.
type decideSpawnEnds struct {
	*store.Store
	end  func()
	done *bool
}

func (d decideSpawnEnds) GetSpawn(id string) (store.Spawn, error) {
	sp, err := d.Store.GetSpawn(id)
	if !*d.done {
		*d.done = true
		d.end()
	}
	return sp, err
}

// TestAdviceFollow_F7_DecideFinishedSpawnNothingRecorded: F7 "nothing was recorded; do not answer it at the pane"
// A finished Spawn refuses decide without changing its verdict, including legacy rows closed before delivery (b.w21).
func TestAdviceFollow_F7_DecideFinishedSpawnNothingRecorded(t *testing.T) {
	t.Parallel()
	var end decideStep = func(t *testing.T, s *store.Store, dbPath string) {
		if err := seedAgentState(s, dbPath, "id-d-1", store.StateEnded); err != nil {
			t.Fatalf("SessionEnd: %v", err)
		}
	}
	var markMissing decideStep = func(t *testing.T, s *store.Store, _ string) {
		sp, err := s.GetSpawn("id-d-1")
		if err != nil {
			t.Fatalf("GetSpawn: %v", err)
		}
		if _, res, err := readStoreForTest(s).MarkMissingIfSameLife("id-d-1", sp.Snapshot); err != nil || res != store.CondApplied {
			t.Fatalf("mark = %v, %v", res, err)
		}
	}
	var allowA decideStep = func(t *testing.T, s *store.Store, _ string) {
		if ok, err := s.DecidePermissionRequest("id-d-1", storefix.TestRequestTokenA, "allow", "", store.WriterProcessDecide); err != nil || !ok {
			t.Fatalf("decide A = %v, %v", ok, err)
		}
	}
	var openA decideStep = func(t *testing.T, s *store.Store, _ string) { apitest.SeedPermissionRow(t, s, "id-d-1") }
	// relayAllowA is request A recorded by a relay hook (schema v7) and decide's allow on it, not acked.
	var relayAllowA decideStep = func(t *testing.T, s *store.Store, _ string) {
		storefix.SeedRelayRequest(t, s, "id-d-1", store.RelayRequest{RequestToken: storefix.TestRequestTokenA, ToolName: "Bash",
			ToolInput: `{}`, Hook: relayEnvHook, SettledAt: time.Now().Add(time.Hour)})
		if ok, err := s.DecideRelayRequest("id-d-1", storefix.TestRequestTokenA, "allow", "", store.WriterProcessDecide,
			time.Time{}, store.DefaultLockWait); err != nil || !ok {
			t.Fatalf("decide A = %v, %v", ok, err)
		}
	}
	const closedBeforeDelivery = "its spawn ended, or a shared check marked it missing, before the request's relay hook delivered a verdict"
	cases := []struct {
		name         string
		steps        []decideStep // in order, before decide
		race         bool         // the Spawn ends after decide's read instead
		want         error
		phrase       string // carried by the refusal with F7 ("": neither checked)
		decision     string // request A's decision afterwards ("": open)
		noRequestRow bool
	}{
		{name: "ended, request denied by the SessionEnd", steps: []decideStep{openA, end}, want: store.ErrNoOpenPermissionRequest,
			phrase: closedBeforeDelivery, decision: "deny"},
		{name: "ended, decided before the SessionEnd, not acked", steps: []decideStep{relayAllowA, end}, want: store.ErrNoOpenPermissionRequest,
			phrase: closedBeforeDelivery, decision: "allow"},
		{name: "ended, request decided before schema v7", steps: []decideStep{openA, allowA, end}, want: store.ErrNoOpenPermissionRequest,
			phrase: closedBeforeDelivery, decision: "allow"},
		{name: "ended, request recorded after the SessionEnd", steps: []decideStep{end, openA}, want: store.ErrNoOpenPermissionRequest,
			phrase: "the spawn is ended"},
		{name: "ended, no such request", steps: []decideStep{end}, want: store.ErrNoOpenPermissionRequest, noRequestRow: true},
		{name: "missing, request denied by the mark", steps: []decideStep{openA, markMissing}, want: store.ErrAlreadyDecided, decision: "deny"},
		{name: "missing, decided before the mark, not acked", steps: []decideStep{relayAllowA, markMissing}, want: store.ErrNoOpenPermissionRequest,
			phrase: closedBeforeDelivery, decision: "allow"},
		{name: "missing, request recorded after the mark", steps: []decideStep{markMissing, openA}, want: store.ErrNoOpenPermissionRequest,
			phrase: "the spawn is missing"},
		{name: "ended after decide read the spawn", steps: []decideStep{openA}, race: true, want: store.ErrNoOpenPermissionRequest,
			phrase: closedBeforeDelivery, decision: "deny"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dbPath := apitest.SeedDecideFixture(t, "on")
			for _, step := range tc.steps {
				step(t, s, dbPath)
			}
			var ds api.DecideStore = s
			if tc.race {
				ds = decideSpawnEnds{Store: s, end: func() { end(t, s, dbPath) }, done: new(bool)}
			}

			_, err := api.Decide(ds, api.RelayView{Window: 24 * time.Hour}, api.DecideParams{InstanceID: "id-d-1",
				RequestToken: storefix.TestRequestTokenA, Decision: "allow"})

			assertOneSentinel(t, err, tc.want)
			if tc.phrase != "" {
				adviceAssertPhrase(t, err, tc.phrase)
				adviceAssertPhrase(t, err, "nothing was recorded; do not answer it at the pane")
			}
			assertNoPaneAdvice(t, err)
			if tc.noRequestRow {
				return
			}
			if got := rowA(t, s).Decision; got != tc.decision {
				t.Errorf("request A decision = %q after decide; want %q (nothing recorded)", got, tc.decision)
			}
		})
	}
}

// E8 follows the inspection advice before a caller chooses guarded input, on
// a Codex row (a covered Claude row's pause types no keys).
func TestAdviceFollow_E8_PauseTimeoutInspectBeforeInput(t *testing.T) {
	t.Parallel()
	adviceAssertGoDoc(t, "errors.go", "ErrPauseTimeout", "require session inspection and a caller's decision before more input")
	e := newKillEnv(t)
	e.rowAgent = store.AgentCodex
	r := e.seedRow(t, killRowSpec{})
	in := watchPaneInput(e, r.Spawn.Identity.PaneID, false)
	const prompt = "Background work is running\n1. Exit and stop tasks / 2. Stay\n"

	_, err := e.pauseWithin(context.Background(), 0, pauseParams(r))

	assertPauseInspectionDetails(t, err, store.StateWaiting)
	in.assertSubmittedOnce(t, exitText)
	e.assertExitDelivered(t, r.Socket, r.Spawn.Identity.PaneID)
	e.rec.SetCapture(r.Socket, r.Spawn.Identity.PaneID, prompt)
	row, err := e.st.GetSpawn(r.ID)
	if err != nil || row.State != store.StateWaiting {
		t.Fatalf("get after timeout = %+v, %v; want waiting", row, err)
	}
	pane, err := e.readPane(api.ReadPaneParams{InstanceID: r.ID})
	if err != nil || pane.Pane != prompt {
		t.Fatalf("read-pane = %+v, %v; want the prompt for caller inspection", pane, err)
	}
	// The test caller chooses the answer; pause never interprets the capture.
	in.onSubmit = func(line string) {
		if line == "1" {
			e.codexExits(t, r, nil)
		}
	}
	if _, err := e.sendKeys(api.SendKeysParams{InstanceID: r.ID, Text: "1", ExpectPaneSHA256: pane.PaneSHA256}); err != nil {
		t.Fatalf("guarded caller answer: %v", err)
	}
	if !slices.Equal(in.submitted, []string{exitText, "1"}) {
		t.Errorf("submitted = %q; want /exit, then caller's answer once", in.submitted)
	}
	// A Codex SessionEnd records the end report and keeps the state.
	if row, err := e.st.GetSpawn(r.ID); err != nil || row.EndReportedAtMillis == 0 {
		t.Errorf("row after the caller's answer = %+v, %v; want the agent's end reported", row, err)
	}
}

// b.88i, CR-1: inspect an unsubmitted /exit before choosing a fresh pause;
// its line clear must prevent the leftover becoming /exit/exit.
func TestAdviceFollow_E8_PausePostTextInspectBeforeRetry(t *testing.T) {
	t.Parallel()
	e, r, _ := sqliteSubmission(t, sqliteCodexSpec(store.StateWaiting, false))
	in := paneAgentExiting(t, e.killEnv, r, false, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	adviceOnceAfter(e.rec, tmux.CallSendText, cancel)
	env := api.PauseEnv{Input: e.env.Input, Relay: e.env.Relay}
	params := pauseParams(r)

	_, err := api.Pause(ctx, e.st, e.rec, env, 0, params)

	adviceAssertAdvice(t, err, api.ErrSubmissionUnconfirmed, "unconfirmed input may still submit later; do not automatically replay text or Enter")
	adviceAssertManifest(t, "pause", "", "ErrPauseTimeout/ErrSubmissionUnconfirmed: check get/read-pane; `/exit` may be unsubmitted, no blind retry")
	if in.box != exitText || len(in.submitted) != 0 {
		t.Fatalf("after failed pause: typed %q, submitted %q; want unsubmitted /exit", in.box, in.submitted)
	}
	row, err := api.Get(e.reads(), e.env.Relay, r.ID)
	if err != nil || row.State != store.StateWaiting {
		t.Fatalf("get after failed pause = %+v, %v; want waiting", row, err)
	}
	pane, err := e.readPaneClient(t, api.ReadPaneParams{InstanceID: r.ID})
	if err != nil || pane.Pane != exitText {
		t.Fatalf("read-pane = %+v, %v; want unsubmitted /exit for inspection", pane, err)
	}
	// The caller chooses a retry only after inspecting the waiting row and
	// its one-line leftover. Keep that composer content across the retry.
	e.rec.Reset()
	retryCtx, retryCancel := context.WithCancel(context.Background())
	defer retryCancel()
	if _, err := api.Pause(retryCtx, e.st, e.rec, env, 0, params); err != nil {
		t.Fatalf("pause after inspection: %v; want the row ended", err)
	}
	e.assertLineClearedTimes(t, r.Socket, r.Spawn.Identity.PaneID, codexClearPresses)
	if texts := e.rec.SocketCallsOf(tmux.CallSendText); len(texts) != 1 {
		t.Errorf("retry text calls=%+v; want /exit typed once", texts)
	}
	assertInputWrites(t, e.killEnv, r, exitText)
	in.assertSubmittedOnce(t, exitText)
	pauAssertState(t, e.killEnv, r.ID, store.StateEnded)
}

// TestAdviceFollow_E9_SendKeysPendingAllowPending: E9 a pending row's
// "state=pending" refusal, followed by the allow_pending text ("When true,
// also allows a pending row"); re-issued with it on a pane-only Droid row
// (which stays pending), the call passes the pending-row eligibility guard
// and types the text with Enter. A covered Claude row's send-keys admits a
// Message instead, and the uncovered pending Claude wait for SessionStart
// (b.qcf) has no row left to run on.
func TestAdviceFollow_E9_SendKeysPendingAllowPending(t *testing.T) {
	t.Parallel()
	adviceAssertManifest(t, "send-keys", "allow_pending", "When true, also allows a pending row")
	e := newKillEnv(t)
	e.rowAgent = store.AgentDroid
	r := e.seedPending(t, pendingFresh, pendingOurs)

	_, err := e.sendKeys(skaParams(r))
	adviceAssertAdvice(t, err, api.ErrSpawnNotInteractive, "state=pending")
	e.assertNoTmuxCall(t)

	p := skaParams(r)
	p.AllowPending = true
	if _, err := e.sendKeys(p); err != nil {
		t.Fatalf("send-keys with allow_pending: %v; want the text typed", err)
	}
	e.assertDelivered(t, r.Socket, r.Spawn.Identity.PaneID, skaText)
}

// E15 (b.qcr): "put the prompt in a file and send a short instruction to read it".
// Safe Unicode/newline boundaries retain literal delivery.
func TestAdviceFollow_E15_CodexFallbackLiteralSafety(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, text, reason string }{
		{"bare dollar", "read $", "skill picker"},
		{"named dollar", "read $skill", "skill picker"},
		{"trailing space", "read $skill   ", "skill picker"},
		{"unicode spaces", "read\u00a0$skill\u2003", "skill picker"},
		{"shell spelling", "$HOME", "skill picker"},
		{"embedded terminator", "hello\x1b[201~tail", "control character"},
		{"NUL", "hello\x00tail", "control character"},
		// b.deq: allowing literal TAB must retain final-dollar-token refusal.
		{"final dollar then tab", "read $\t", "skill picker"},
		{"C1 control", "hello\u0085tail", "control character"},
		{"invalid UTF8", "hello\xff", "valid UTF-8"},
		{"earlier dollar", "read $skill then continue", ""},
		{"embedded dollar", "cost$", ""},
		{"newline ends completion", "read $\n", ""},
		{"newline then spaces", "read $skill\n  ", ""},
		{"unicode line separator", "read $skill\u2028 ", ""},
		{"unicode paragraph separator", "read $skill\u2029 ", ""},
		{"CR LF literals", "-界é\r\n#{pane_id};", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSubmissionEnv(t)
			r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
			before := e.columns(t, r.ID)
			// b.jf1: preserve pre-input immutability checks, then let an
			// owned start change the row only after successful transport.
			e.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
				e.assertRowUnchanged(t, r.ID, before)
				a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
				before = e.columns(t, r.ID)
				return a.Applied, a.Reason
			})
			err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: tc.text})
			text := strings.ReplaceAll(tc.text, "\r", "")
			if tc.reason != "" {
				d := assertDeliveryError(t, err, "not_started", 0, false)
				want := api.SubmissionUnconfirmedDetails{Outcome: "not_started", Phase: "pre_input", RowState: store.StateWaiting, Reason: d.Reason}
				if d != want || !strings.Contains(d.Reason, tc.reason) {
					t.Fatalf("refusal=%+v; want %+v with reason %q", d, want, tc.reason)
				}
				e.assertNoTmuxCall(t)
				e.assertRowUnchanged(t, r.ID, before)
				adviceAssertAdvice(t, err, api.ErrSubmissionUnconfirmed, "put the prompt in a file and send a short instruction to read it")
				// Follow the advice only after proven pre-input refusal.
				file := filepath.Join(t.TempDir(), "prompt.txt")
				if err := os.WriteFile(file, []byte(tc.text), 0o600); err != nil {
					t.Fatal(err)
				}
				text = "Read " + file + " and follow its instructions."
				err = e.send(api.SendKeysParams{InstanceID: r.ID, Text: text})
			}
			if err != nil {
				t.Fatal(err)
			}
			assertInputWrites(t, e.killEnv, r, text)
			if calls := e.rec.SocketCallsOf(tmux.CallSendText); len(calls) != 1 || !calls[0].Paste {
				t.Fatalf("not one paste: %+v", calls)
			}
			e.assertRowUnchanged(t, r.ID, before)
		})
	}
}

// E16 (b.qcr): "use a paste-capable adapter" after a pre-input refusal.
func TestAdviceFollow_E16_CodexFallbackRequiresPasteCapability(t *testing.T) {
	t.Parallel()
	e := newSubmissionEnv(t)
	r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
	before := e.columns(t, r.ID)
	p := api.SendKeysParams{InstanceID: r.ID, Text: skpText}
	// Interface embedding deliberately hides Recorder's optional capability.
	legacy := struct{ api.SendKeysTmux }{e.rec}
	_, err := api.SendKeys(e.s, legacy, e.env, p)
	d := assertDeliveryError(t, err, "not_started", 0, false)
	if d.KeysSent || d.Phase != "pre_input" {
		t.Fatalf("capability refusal=%+v", d)
	}
	adviceAssertAdvice(t, err, api.ErrSubmissionUnconfirmed, "use a paste-capable adapter")
	e.assertNoTmuxCall(t)
	e.assertRowUnchanged(t, r.ID, before)
	e.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
		a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
		return a.Applied, a.Reason
	})
	if err := e.send(p); err != nil {
		t.Fatal(err)
	}
	assertInputWrites(t, e.killEnv, r, skpText)
	if !e.rec.SocketCallsOf(tmux.CallSendText)[0].Paste {
		t.Fatal("replacement adapter did not paste")
	}
}

// E43 (b.7gi): "the same send-keys can be retried with an adapter that supports that capability".
func TestAdviceFollow_E43_FreshClaudeRequiresTerminalCapability(t *testing.T) {
	t.Parallel()
	for _, noEnter := range []bool{false, true} {
		name := "text_enter"
		if noEnter {
			name = "no_enter"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			e.env.Input = nil
			r := e.seedRow(t, killRowSpec{State: store.StateWaiting, SessionID: "adapter-session", Opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil)}})
			before := e.columns(t, r.ID)
			p := api.SendKeysParams{InstanceID: r.ID, Text: skpText, NoEnter: noEnter}
			// Preserve the ordinary interface while hiding optional terminal reads.
			legacy := struct{ api.SendKeysTmux }{e.rec}
			_, err := api.SendKeys(e.s, legacy, e.env, p)
			d := assertDeliveryError(t, err, "not_started", 0, false)
			const reason = "the tmux adapter cannot read the agent's terminal mode, which fresh Claude fallback input waits on; nothing was typed, so the same send-keys can be retried with an adapter that supports that capability"
			want := api.SubmissionUnconfirmedDetails{Outcome: "not_started", Phase: "pre_input", RowState: store.StateWaiting, Reason: reason}
			if d != want {
				t.Fatalf("capability refusal=%+v; want %+v", d, want)
			}
			adviceAssertAdvice(t, err, api.ErrSubmissionUnconfirmed, reason)
			e.assertNoTmuxCall(t)
			e.assertRowUnchanged(t, r.ID, before)
			if e.slept != 0 {
				t.Fatal("missing capability waited")
			}
			e.rec.AfterCall(tmux.CallSendKey, func(c tmuxfix.SocketCall, err error) {
				if err == nil && c.Key == "Enter" {
					if err := fireClaudeHook(t, e.killEnv, r.ID, r.Spawn.SessionID, "UserPromptSubmit", nil, io.Discard); err != nil {
						t.Fatal(err)
					}
				}
			})
			// Follow the advice literally: identical parameters, capable adapter.
			start := e.clock.Now()
			res, err := api.SendKeys(e.s, e.rec, e.env, p)
			if err != nil || jsonOf(t, res) != "{}" {
				t.Fatalf("replacement adapter: result=%+v err=%v", res, err)
			}
			if elapsed := e.clock.Now().Sub(start); elapsed < 1500*time.Millisecond || elapsed > 1501*time.Millisecond {
				t.Fatalf("replacement adapter settle=%v", elapsed)
			}
			wantStarts, wantState := int64(1), store.StateWorking
			if noEnter {
				wantStarts, wantState = 0, store.StateWaiting
			}
			calls := e.rec.SocketCallsOf(tmux.CallSendText)
			if len(calls) != 1 || calls[0].Text != p.Text || calls[0].Socket != r.Socket || calls[0].Target != r.Spawn.Identity.PaneID || calls[0].PressEnter || len(ordinaryEnters(e.killEnv)) != int(wantStarts) {
				t.Fatalf("replacement adapter input=%+v enters=%+v", calls, ordinaryEnters(e.killEnv))
			}
			row, err := e.st.GetSpawn(r.ID)
			if err != nil || row.TurnStarts != wantStarts || row.State != wantState {
				t.Fatalf("owned turn: starts=%d state=%s err=%v; want %d/%s", row.TurnStarts, row.State, err, wantStarts, wantState)
			}
		})
	}
}

// E17 (b.qcr): "inspect get or status and escalate if submission remains unknown".
// Never inherit manual advice to send another Enter.
func TestAdviceFollow_E17_CodexFallbackTransportUncertain(t *testing.T) {
	t.Parallel()
	for _, call := range []tmux.Call{tmux.CallSendText, tmux.CallSendEnter} {
		for _, failure := range []tmux.Failure{tmux.FailTimeout, tmux.FailNoServer} {
			t.Run(fmt.Sprintf("%s/%v", call, failure), func(t *testing.T) {
				t.Parallel()
				e := newSubmissionEnv(t)
				r, other := e.seedKeysDisagreeCase(t, keysDisagreeCase{
					spec:  codexSpec(store.StatePending, agentAlive, false),
					setup: []func(*testing.T, *killEnv, *killRow){ktrRestart},
				})
				before := e.columns(t, r.ID)
				e.rec.Script(r.Socket, tmuxfix.Script{Failure: failure}, call)
				err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: true})
				outcome, phase, enters := "partial_input_unconfirmed", "text_attempted", 0
				if call == tmux.CallSendEnter {
					outcome, phase, enters = "submission_unconfirmed", "enter_attempted", 1
				}
				d := assertDeliveryError(t, err, outcome, len(skpText), enters == 1)
				if !d.KeysSent || d.Phase != phase || d.RequestID != "" {
					t.Fatalf("paste uncertainty=%+v", d)
				}
				adviceAssertAdvice(t, err, api.ErrSubmissionUnconfirmed, "do not automatically replay text or Enter")
				adviceAssertAdvice(t, err, api.ErrSubmissionUnconfirmed, "inspect get or status and escalate if submission remains unknown")
				row, getErr := api.Get(e.reads(), e.env.Relay, r.ID)
				if getErr != nil || row.State != store.StatePending {
					t.Fatalf("inspect Get=%+v, %v", row, getErr)
				}
				if texts := e.rec.SocketCallsOf(tmux.CallSendText); len(texts) != 1 || !texts[0].Paste {
					t.Fatalf("text attempts=%+v", texts)
				}
				if got := len(e.rec.SocketCallsOf(tmux.CallSendEnter)); got != enters {
					t.Fatalf("Enter attempts=%d; want %d", got, enters)
				}
				e.assertNoCalls(t, tmux.CallSendKey, tmux.CallCapture)
				e.assertRowUnchanged(t, r.ID, before)
				assertKeysDisagrees(t, e.killEnv, sktDisagrees(t, r.ID), r, "send-keys", other, []disagreeWant{
					{reason: "server_restarted", server: "restarted", verdict: "ours", action: "text_sent", ours: true},
				})
				if e.waits != 0 || e.s.reads != 0 {
					t.Fatalf("polled submission after failed transport: %d/%d", e.waits, e.s.reads)
				}
			})
		}
	}
}
