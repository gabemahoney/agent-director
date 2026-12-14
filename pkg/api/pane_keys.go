package api

import (
	"errors"
	"fmt"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// checkInputTarget retains captured input authority through check and
// re-observes the physical target after a waited intent commit: check, then
// checkPhysicalTarget, then check again. check is checkInput (full row
// admission) or, for paced typing's later pieces and Enter, checkInputIdentity.
// These separate checks cannot make a future OS target atomic; they never
// infer delivery from their success.
func (r *keysRun) checkInputTarget(session InputDeliverySession, check func(InputDeliverySession) error) error {
	if err := check(session); err != nil {
		return err
	}
	if err := r.checkPhysicalTarget(); err != nil {
		return err
	}
	return check(session)
}

func (r *keysRun) checkPhysicalTarget() error {
	id := r.adoption.Identity
	if id.PaneStarttime != "" && (r.pc == nil || tmux.JudgeProcess(r.pc, tmux.ProcIdentity{PID: id.PanePID, Starttime: id.PaneStarttime}) != tmux.ProcAlive) {
		return fmt.Errorf("captured pane process is no longer verified")
	}
	if tmux.Lookup(r.t, r.pc, r.launchFor(id), r.row.TmuxSessionName).Verdict != tmux.Ours {
		return fmt.Errorf("captured launch is no longer verified")
	}
	panes, err := r.t.ListPanes(r.socket)
	if err != nil {
		return err
	}
	if _, ok := agentPane(panes, id.PaneID, id.PanePID); !ok {
		return fmt.Errorf("captured pane changed")
	}
	if r.adoption.Pane == tmux.PaneOne {
		pane, match := tmux.PaneByToken(panes, id.Token)
		if match != tmux.PaneOne || pane.ID != id.PaneID || pane.PID != id.PanePID {
			return fmt.Errorf("captured pane label changed")
		}
	}
	return nil
}

// This file holds the tmux phase shared by the pane verbs that type keys
// into the agent's pane (SR-3.6, SR-3.7, SR-7.2, SR-7.3, SR-13.2): send-keys'
// text and pause's /exit. Each verb runs its own row read and state rules
// first, then this phase: an initial lookup, on Ours a pane listing and the
// adoption when due (paneRun), then admission rechecks and keys by the pane
// id, with a failed send mapped in the "keys may have reached the pane" mode
// (paneActionFailure.Keys). The verbs differ only in their Leftover refusal
// (keysRun.leftover), their next step after a keys failure (keysRun.next),
// whether the input line is cleared first (keysRun.clear) and the keys typed.

// lineClearKey is the key pause sends to the agent's pane before typing
// /exit (b.9o4): C-u, which Claude Code's prompt input binds to deleting
// from the cursor to the start of the line, and a tty to erasing the line.
// It clears a one-line leftover such as an unsubmitted /exit, not a
// multi-line text, so send-keys does not send it. A Codex row's pause sends
// it codexLineClearPresses times in one call (keysRun.clearPresses), enough
// for a draft of up to 64 lines.
const lineClearKey = "C-u"

// typedTextSingleCallBytes leaves argv and pane-id room below tmux
// 3.2a/3.3a's 16380-byte packed-command limit. Real Claude accepts 16000
// bytes in one literal call; larger text must arrive as one guarded paste.
const typedTextSingleCallBytes = 16000

// TypedPasteKeysTmux is required for typed text above the single-call bound.
// Implementations check pane mode/input-off, prepare a private buffer, then
// call beforeWrite(false) immediately before paste and beforeWrite(true)
// immediately before Enter. The no-Enter variant never calls the latter.
// Paste retains tmux's named Enter, independently of typed submit encoding.
// Preparation failure calls neither gate; a failed paste never reaches Enter.
// The base send/pause interfaces stay compatible; missing capability refuses
// long text before input, never falling back to pieces or an oversized call.
type TypedPasteKeysTmux interface {
	PasteKeysPaneGuarded(socket, paneID, text string, beforeWrite func(enter bool) error) error
	PasteKeysPaneGuardedNoEnter(socket, paneID, text string, beforeWrite func(enter bool) error) error
}

var _ TypedPasteKeysTmux = (*tmux.Client)(nil)

// keysTmux is the tmux surface of the pane verbs that type keys
// (SendKeysTmux, PauseTmux): the lookup, the pane listing and the keys sent
// to one pane by its pane id.
type keysTmux interface {
	paneTmux
	// SendKeysPane types text literally into the pane paneID on socket and
	// then, only if that succeeded and pressEnter is set, sends Enter.
	SendKeysPane(socket, paneID, text string, pressEnter bool) error
	// SendKeyPane sends the separate Enter after any required admission check.
	SendKeyPane(socket, paneID, key string) error
}

// lineClearTmux is the key send of a keys verb that clears the agent's
// input line before typing (PauseTmux).
type lineClearTmux interface {
	// SendKeyPane sends one key, by its tmux key name and never typed
	// literally, to the pane paneID on socket.
	SendKeyPane(socket, paneID, key string) error
	// SendKeyPaneRepeat sends the key count times in one call (a Codex
	// row's clear).
	SendKeyPaneRepeat(socket, paneID, key string, count int) error
}

// keysFacts is what one keys verb's tmux phase found and did, kept so the
// verb's trail reads it without re-deriving it (SR-7.4, SR-14).
type keysFacts struct {
	// Socket is the socket the row's calls used; "" when the phase did not
	// run.
	Socket string
	// LookupRan reports that the first lookup was made; Lookup is its Result
	// (zero when it was not made).
	LookupRan bool
	Lookup    tmux.Result
	// Listing is a failed pane listing's Result (tmux.ListingFailure); zero
	// when the listing answered or none was made.
	Listing tmux.Result
	// Adopted reports that the adoption write applied (SR-3.6).
	Adopted bool
	// Session is the session concerned: the Ours session the lookup found;
	// zero on every other verdict.
	Session tmux.Session
	// Sent reports an attempted text or key dispatch; SendErr also retains
	// admission failures after text. A failed line clear leaves both unset.
	Sent    bool
	SendErr error
	// Delivery progress is independent of the transport's error call label:
	// a separately sent Enter has CallSendKey, just like a line clear.
	BytesAttempted int
	TextSent       bool
	EnterAttempted bool
	// FollowUp is the follow-up lookup after a failed send (Ran false when
	// none was made).
	FollowUp paneFollowUp
}

// keysRun is one keys verb's tmux phase: the pane verbs' shared run (with
// the verb's gone sentinel, what its refusals say was not done and, for the
// adoption write, its store as adopter), the keys surface, the verb's
// Leftover refusal, its next step after a keys failure, its line clear and
// what the phase found.
type keysRun struct {
	verb string
	// beforeWrite retains the same admission across clear, text and Enter.
	beforeWrite func() error
	paneRun
	kt keysTmux
	// leftover, when set, is the verb's refusal on a Leftover lookup
	// (send-keys' pending-row ErrSpawnNotInteractive); nil gives the pane
	// verbs' paneLeftoverError (ErrTmuxSessionConflict, "not this launch's
	// session").
	leftover func(leftovers []tmux.Session) error
	// next is the verb's next step after a keys failure that may have left
	// its text in the pane (send-keys' sendKeysNext); the zero value keeps
	// "retry later" (pause, whose retry first clears the one-line `/exit` its
	// failed attempt left).
	next keysNext
	// clear, when set, sends lineClearKey to the agent's pane before the text
	// (pause), so a one-line leftover is cleared, not joined onto (C-u
	// deletes only back to the start of the cursor's line); nil sends none
	// (send-keys).
	clear lineClearTmux
	// clearPresses, when above 1, is how many presses of lineClearKey the
	// clear sends, in one call (a Codex row: codexLineClearPresses); 0 or 1
	// sends the one key as before.
	clearPresses int
	// found is what the phase found and did.
	found keysFacts
}

// newKeysRun is the keys phase for row on socket: verb names the operation
// in delivery errors, t is its tmux surface, pc the start-time reader,
// storeID this store's id and adopter the verb's store, which makes the
// adoption write (SR-3.6). Its gone sentinel is ErrTmuxSendKeys and its
// refusals say "nothing was sent" (SR-7.2).
func newKeysRun(verb string, t keysTmux, pc ProcChecker, row Spawn, storeID, socket string, adopter identityAdopter) keysRun {
	return keysRun{
		verb: verb,
		paneRun: paneRun{
			t: t, pc: pc, row: row, storeID: storeID, socket: socket,
			gone: tmux.ErrTmuxSendKeys, nothing: nothingSent, adopter: adopter,
		},
		kt: t,
	}
}

// deliver types text into the agent's pane of the row's current launch, by
// pane id, then Enter (SR-7.2), or returns the verb error; with r.clear set
// it first sends lineClearKey to that pane (b.9o4). The initial lookup and
// pane listing may be repeated by admission rechecks before clear, text or
// Enter. A failed literal/key/Enter call other than a timeout, or a failed
// tmux paste preparation, may add a follow-up lookup; a guard refusal or
// failed paste adds none. Every call uses the row's socket. Nothing is sent before the
// lookup returned Ours and the listing showed the agent's pane. A failed
// send is mapped in the "keys may have reached the pane" mode (SR-7.3): once
// the text call went through, no description says nothing was sent. A
// failed line clear types nothing, and nothing follows it.
func (r *keysRun) deliver(text string) error {
	paneID, launch, err := r.targetPane()
	if err != nil {
		return err
	}
	return r.typeText(paneID, launch, text, true)
}

// targetPane is deliver's first phase: the lookup and, on Ours, the pane
// listing and the adoption when due (target), recorded in r.found. It
// returns the agent's pane id with the launch view a failed action's
// follow-up lookup uses, or the verb error, with nothing sent.
func (r *keysRun) targetPane() (string, tmux.Launch, error) {
	r.found.Socket = r.socket
	paneID, launch, err := r.target()
	r.found.Listing, r.found.Adopted = r.listing, r.adoption.Applied
	return paneID, launch, err
}

// typeText is deliver's second phase: optionally clear the line, then type
// up to typedTextSingleCallBytes in one literal call, retaining the separate
// or combined Enter path. The agent capability selects CSI-u Enter after
// nonempty literal text; empty input retains a named Enter. Longer text uses
// one guarded paste with its named Enter, with the same
// admission recheck before paste and Enter. The caller's one-shot row guard
// is checked after paste preparation. Pre-paste guard refusals retain their
// original error and details; tmux preparation failures keep the text-call
// mapping. Paste errors are partial_input_unconfirmed, with no following
// Enter or lookup and no blind resend. Enter failures map as before.
func (r *keysRun) typeText(paneID string, launch tmux.Launch, text string, enter bool) error {
	if len(text) <= typedTextSingleCallBytes {
		if err := r.checkRowGuard(); err != nil {
			return err
		}
	}
	var paste TypedPasteKeysTmux
	if len(text) > typedTextSingleCallBytes {
		var ok bool
		paste, ok = r.kt.(TypedPasteKeysTmux)
		if !ok {
			return deliveryNotStarted(r.row, "long typed text requires guarded paste capability; nothing was typed")
		}
	}
	if r.beforeWrite != nil {
		if err := r.beforeWrite(); err != nil {
			return err
		}
	}
	if r.clear != nil {
		var err error
		if r.clearPresses > 1 {
			err = r.clear.SendKeyPaneRepeat(r.socket, paneID, lineClearKey, r.clearPresses)
		} else {
			err = r.clear.SendKeyPane(r.socket, paneID, lineClearKey)
		}
		if err != nil {
			return r.sendFailed(err, tmux.CallSendKey, launch)
		}
	}
	if r.beforeWrite != nil {
		if err := r.beforeWrite(); err != nil {
			return err
		}
	}
	if paste != nil {
		return r.pasteLongText(paste, paneID, launch, text, enter)
	}
	if r.beforeWrite != nil && enter || text == "" {
		// Keep the caller's captured authority across the waited text call.
		// A stale/cancelled continuation cannot issue its following Enter.
		// Empty input has no literal action, even on a compatibility path.
		if text != "" {
			r.found.Sent, r.found.BytesAttempted = true, len(text)
			if err := r.kt.SendKeysPane(r.socket, paneID, text, false); err != nil {
				r.found.SendErr = err
				return r.sendFailed(err, tmux.CallSendText, launch)
			}
			r.found.TextSent = true
		}
		if !enter {
			return nil
		}
		if r.beforeWrite != nil {
			if err := r.beforeWrite(); err != nil {
				r.found.SendErr = err
				if !r.found.TextSent {
					return err
				}
				a := r.found.deliveryAttempt()
				return deliveryError(r.verb, r.row, a, unresolvedOutcome(a), "input admission changed after text; Enter was not sent")
			}
		}
		r.found.Sent, r.found.EnterAttempted = true, true
		var err error
		if text == "" {
			err = r.kt.SendKeyPane(r.socket, paneID, "Enter")
		} else {
			err = r.sendTypedEnter(paneID)
		}
		if err != nil {
			r.found.SendErr = err
			return r.sendFailed(err, tmux.CallSendKey, launch)
		}
		return nil
	}
	r.found.Sent, r.found.BytesAttempted = true, len(text)
	if err := r.sendTypedText(paneID, text, enter); err != nil {
		r.found.SendErr = err
		var ce *tmux.CallError
		if errors.As(err, &ce) && enterFailedAfterText(ce) {
			r.found.TextSent, r.found.EnterAttempted = true, true
		}
		return r.sendFailed(err, tmux.CallSendText, launch)
	}
	r.found.TextSent, r.found.EnterAttempted = true, enter
	return nil
}

// sendTypedEnter changes only the encoding of the requested submit key. The
// original admission boundary and separate-key failure classification remain.
func (r *keysRun) sendTypedEnter(paneID string) error {
	if config.TypedEnterUsesCSIu(r.row.Agent) {
		return tmux.SendCSIuEnterPane(r.kt, r.socket, paneID)
	}
	return r.kt.SendKeyPane(r.socket, paneID, "Enter")
}

// sendTypedText preserves the compatibility path's two writes and Enter error
// label when the agent requires an encoded submit key after literal text.
// Dispatch facts remain independent of an injected adapter's error type.
func (r *keysRun) sendTypedText(paneID, text string, enter bool) error {
	if !enter || !config.TypedEnterUsesCSIu(r.row.Agent) {
		return r.kt.SendKeysPane(r.socket, paneID, text, enter)
	}
	if err := r.kt.SendKeysPane(r.socket, paneID, text, false); err != nil {
		return err
	}
	r.found.TextSent = true
	r.found.EnterAttempted = true
	err := r.sendTypedEnter(paneID)
	var ce *tmux.CallError
	if errors.As(err, &ce) {
		enterErr := *ce
		enterErr.Call = tmux.CallSendEnter
		return &enterErr
	}
	return err
}

// pasteLongText checks any unconsumed caller row guard after preparation and
// preserves pre-input guard errors, including joined buffer-cleanup errors.
// Preparation, paste and Enter facts remain separate; ordinary Codex fallback
// retains its own transport and refusals.
func (r *keysRun) pasteLongText(paste TypedPasteKeysTmux, paneID string, launch tmux.Launch, text string, enter bool) error {
	refused := false
	check := func(enterGate bool) error {
		if enterGate {
			r.found.TextSent = true
		}
		if err := r.checkRowGuard(); err != nil {
			refused = true
			return err
		}
		if r.beforeWrite != nil {
			if err := r.beforeWrite(); err != nil {
				refused = true
				return err
			}
		}
		r.found.Sent, r.found.BytesAttempted = true, len(text)
		r.found.EnterAttempted = enterGate
		return nil
	}
	var err error
	if enter {
		err = paste.PasteKeysPaneGuarded(r.socket, paneID, text, check)
	} else {
		err = paste.PasteKeysPaneGuardedNoEnter(r.socket, paneID, text, check)
	}
	if err != nil {
		r.found.SendErr = err
		if refused && !r.found.Sent {
			return err
		}
		if r.found.EnterAttempted {
			return r.sendFailed(err, tmux.CallSendText, launch)
		}
		if r.found.Sent {
			a := r.found.deliveryAttempt()
			reason := "typed paste failed, so part or all of the text may be in the input; " + pacedReadPane + ": " + err.Error()
			if refused && r.found.TextSent {
				reason = "input admission changed after text; Enter was not sent"
			}
			r.found.SendErr = deliveryError(r.verb, r.row, a, unresolvedOutcome(a), reason)
			return r.found.SendErr
		}
		return r.sendFailed(err, tmux.CallSendText, launch)
	}
	r.found.TextSent = true
	return nil
}

// deliveryAttempt projects observed dispatch progress for error details only.
// It is never persisted or used as proof of provider receipt.
func (f keysFacts) deliveryAttempt() *inputdelivery.Attempt {
	phase := "pre_input"
	if f.EnterAttempted {
		phase = "enter_attempted"
	} else if f.BytesAttempted > 0 {
		phase = "text_attempted"
	} else if f.Sent {
		phase = "manual_input"
	}
	return &inputdelivery.Attempt{Phase: phase, BytesAttempted: f.BytesAttempted, EnterAttempted: f.EnterAttempted}
}

// sendFailed maps a failed keys call to the verb error through
// paneActionFailureError in Keys mode with the verb's next step, and keeps
// the follow-up lookup it made. call is tmux.CallSendText for literal text
// or compatibility combined text/Enter calls; tmux.CallSendKey for line clear
// or a separate key, including Enter sent for guarded or empty input; paced
// typing's separately sent Enter passes tmux.CallSendText with its error
// relabelled tmux.CallSendEnter, so it maps as a combined call's failed Enter.
// launch is the follow-up's view of the row (target's).
func (r *keysRun) sendFailed(err error, call tmux.Call, launch tmux.Launch) error {
	fu, verr := paneActionFailureError(err, paneActionFailure{
		Call:     call,
		Gone:     r.gone,
		Pane:     r.refusal(r.row.TmuxSessionName),
		Refusal:  r.cantTellRefusal(call),
		Keys:     true,
		TextSent: r.found.TextSent,
		Next:     r.next,
	}, r.kt, r.pc, launch)
	r.found.FollowUp = fu
	if r.found.TextSent {
		a := r.found.deliveryAttempt()
		verr = &DetailedError{Err: verr, Details: submissionDetails(r.row, a, unresolvedOutcome(a), "text was sent; following Enter failed")}
	}
	return verr
}

// target makes the lookup (holder name the row's recorded name, as kill
// passes it) and, on Ours, the pane listing, and returns the agent's pane id
// with the launch view a failed send's follow-up lookup uses, or the verb
// error, with nothing sent: Leftover is the verb's leftover refusal, Gone
// the gone error, and Can't tell or tmux unavailable the single-row verbs'
// shared mapping.
func (r *keysRun) target() (string, tmux.Launch, error) {
	launch := r.launchFor(r.row.Identity)
	res := tmux.Lookup(r.t, r.pc, launch, r.row.TmuxSessionName)
	r.found.LookupRan, r.found.Lookup = true, res
	switch res.Verdict {
	case tmux.Ours:
		r.found.Session = res.Session
		return r.ours(res, launch)
	case tmux.Leftover:
		if r.leftover != nil {
			return "", launch, r.leftover(res.Leftovers)
		}
		return "", launch, paneLeftoverError(r.refusal(""), res.Leftovers, false)
	case tmux.Gone:
		return "", launch, r.goneError()
	}
	return "", launch, cantTellError(res, r.cantTellRefusal(tmux.CallLookup))
}

// emitDisagree writes the keys verb call's ad.provenance.disagree records,
// fail-open (SR-3.16, SR-7.4, SR-14): one per distinct reason collected
// during the call's tmux phase, none in the normal case and none when the
// phase did not run (found is zero). The reasons are collected as kill
// collects them: the first lookup's, a failed pane listing's and the
// follow-up lookup's Disagree reasons, name_changed when the Ours session
// carries another name, and adopted only when the adoption write applied.
// verb is the deciding verb (send-keys or pause); both keys verbs write
// source ad_send_keys, SR-14's keys-sending source. who is the caller
// identity the verb collected once for the call. Each verb calls it once per
// call on the path its Client method and its exported function share, so
// each entry point writes each reason at most once per call. No record
// carries a label's value, a launch token, the typed text, a
// session-environment value or another row's id (SR-15).
func (r *keysRun) emitDisagree(emit trailEmit, verb, instanceID string, who caller) {
	f := r.found
	var reasons []string
	var current string
	verdict := tmux.TokenNotRun
	if f.LookupRan {
		verdict = f.Lookup.Token()
		reasons = append(reasons, f.Lookup.Disagree...)
		if nameChanged(f.Lookup, r.row.TmuxSessionName) {
			reasons = append(reasons, tmux.ReasonNameChanged)
			current = f.Lookup.Session.Name
		}
	}
	reasons = append(reasons, f.Listing.Disagree...)
	if f.Adopted {
		reasons = append(reasons, tmux.ReasonAdopted)
	}
	if f.FollowUp.Ran {
		reasons = append(reasons, f.FollowUp.Result.Disagree...)
	}
	writeProvenanceDisagree(emit, provenanceDisagree{
		Verb:               verb,
		Source:             "ad_send_keys",
		InstanceID:         instanceID,
		Socket:             f.Socket,
		SessionName:        r.row.TmuxSessionName,
		SessionID:          f.Session.ID,
		CurrentSessionName: current,
		Server:             f.Lookup.Server,
		Verdict:            verdict,
		Action:             sendKeysAction(f),
		Caller:             who,
	}, reasons...)
}
