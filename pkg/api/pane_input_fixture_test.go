package api_test

// pane_input_fixture_test.go models the agent's input box as send-keys' and
// pause's keys calls leave it, as Claude Code's prompt input behaves (b.fji,
// b.9o4). The pane's capture shows the box, so read-pane shows what is typed.
// It holds no tests.

import (
	"errors"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// paneInput is the agent pane's input box as send-keys' and pause's keys
// calls leave it, as Claude Code's prompt input behaves (b.fji, b.9o4): a
// text call types its text, C-u deletes to the start of the line, C-c cancels
// the whole draft (b.edd), and Enter submits it (an empty box submits nothing):
// the transport Enter or named
// Enter key used by send-keys, pause and paced Claude typing (b.vr5). box is what is
// typed and not submitted, submitted the submissions in order. A failed call
// reached the pane only when it timed out and timeoutsReach is set; onSubmit,
// when set, runs on each submission.
type paneInput struct {
	timeoutsReach bool
	box           string
	submitted     []string
	onSubmit      func(line string)
	// b.sk9: singleRead holds writes until Enter (or readPending for no_enter),
	// modelling a busy Claude reader receiving the whole call in one read.
	singleRead bool
	pending    []tmuxfix.SocketCall
	reads      int
}

// typedPasteTmux extends the existing Recorder with the load/paste boundary
// needed by b.ts6 tests. The no-Enter method is a test-local seam until the
// production transport and shared Recorder gain that capability in phase 2.
type typedPasteTmux struct {
	*tmuxfix.Recorder
	beforePasteErr error
	enters         []bool
	gates          []bool
	missingCheck   bool
}

func (p *typedPasteTmux) PasteKeysPaneGuarded(socket, pane, text string, check func(bool) error) error {
	return p.guardedPaste(socket, pane, text, true, check)
}

func (p *typedPasteTmux) PasteKeysPaneGuardedNoEnter(socket, pane, text string, check func(bool) error) error {
	return p.guardedPaste(socket, pane, text, false, check)
}

func (p *typedPasteTmux) guardedPaste(socket, pane, text string, enter bool, check func(bool) error) error {
	p.enters = append(p.enters, enter)
	if p.beforePasteErr != nil {
		return p.beforePasteErr
	}
	p.missingCheck = p.missingCheck || check == nil
	skipEnter := errors.New("test transport: no Enter requested")
	err := p.Recorder.PasteKeysPaneGuarded(socket, pane, text, func(enterGate bool) error {
		if enterGate && !enter {
			return skipEnter
		}
		p.gates = append(p.gates, enterGate)
		if check != nil {
			return check(enterGate)
		}
		return nil
	})
	if errors.Is(err, skipEnter) {
		return nil
	}
	return err
}

// watchPaneInput models the input box of pane on e's Recorder from every
// keys call to it, in call order, and shows the box as the pane's capture.
func watchPaneInput(e *killEnv, pane string, timeoutsReach bool) *paneInput {
	in := &paneInput{timeoutsReach: timeoutsReach}
	e.rec.AfterCall(tmuxfix.AnyCall, func(c tmuxfix.SocketCall, err error) {
		if c.Target != pane || !in.reached(err) {
			return
		}
		if c.Key != paneClearKey && c.Key != "C-c" && c.Call != tmux.CallSendText && c.Call != tmux.CallSendEnter && recordedCall(c) != callEnterKey {
			return
		}
		in.pending = append(in.pending, c)
		if !in.singleRead || c.Call == tmux.CallSendEnter || recordedCall(c) == callEnterKey {
			in.readPending(e.rec)
		}
	})
	return in
}

// readPending releases the queued writes as one reader invocation. In b.sk9's
// Claude parser, CR after plain text in that read is composer content. CSI-u
// and modifyOtherKeys Enter are distinct key tokens even after plain text.
// A paste terminator also separates text from CR, as for the long-text path.
// The default mode releases each call immediately, preserving the old model.
func (in *paneInput) readPending(rec *tmuxfix.Recorder) {
	if len(in.pending) == 0 {
		return
	}
	calls := in.pending
	in.pending = nil
	in.reads++
	literal := false
	for _, c := range calls {
		switch {
		case c.Key == "C-c":
			in.box = ""
			literal = false
		case c.Key == paneClearKey:
			in.box = in.box[:strings.LastIndex(in.box, "\n")+1]
			literal = false
		case c.Call == tmux.CallSendText:
			in.box += c.Text
			if c.Text != "" {
				literal = !c.Paste
			}
		case c.Call == tmux.CallSendEnter || recordedCall(c) == callEnterKey:
			encodedEnter := c.KeyBytes == tmux.CSIuEnter || c.KeyBytes == "\x1b[27;1;13~"
			if in.singleRead && literal && !encodedEnter {
				in.box += "\r"
			} else {
				in.submit()
			}
			literal = false
		}
	}
	last := calls[len(calls)-1]
	rec.SetCapture(last.Socket, last.Target, in.box)
}

// reached reports whether a keys call that returned err reached the pane.
func (in *paneInput) reached(err error) bool {
	var ce *tmux.CallError
	return err == nil || (in.timeoutsReach && errors.As(err, &ce) && ce.Failure == tmux.FailTimeout)
}

// submit submits the box; Enter on an empty box submits nothing.
func (in *paneInput) submit() {
	line := in.box
	if line == "" {
		return
	}
	in.submitted, in.box = append(in.submitted, line), ""
	if in.onSubmit != nil {
		in.onSubmit(line)
	}
}

// assertSubmittedOnce fails unless the agent got exactly text, submitted once, and nothing is left typed.
func (in *paneInput) assertSubmittedOnce(t *testing.T, text string) {
	t.Helper()
	if !slices.Equal(in.submitted, []string{text}) || in.box != "" {
		t.Errorf("agent got submissions %q with %q left typed; want %q submitted once", in.submitted, in.box, text)
	}
}

// paneAgentExiting is watchPaneInput on r's agent pane for an agent that
// ends its row (SessionEnd) on its exitOn-th "/exit" submission (0: never).
// A Codex agent's SessionEnd only reports the end, so its process also exits
// then, for pause's wait to end the row.
func paneAgentExiting(t *testing.T, e *killEnv, r killRow, timeoutsReach bool, exitOn int) *paneInput {
	t.Helper()
	in := watchPaneInput(e, r.Spawn.Identity.PaneID, timeoutsReach)
	exits := 0
	in.onSubmit = func(line string) {
		if line != exitText {
			return
		}
		if exits++; exits == exitOn {
			if a := apitest.ApplyAgentHook(t, e.dbPath, r.ID, "SessionEnd", r.Spawn.SessionID); !a.Applied {
				t.Errorf("SessionEnd after /exit not applied: %s", a.Reason)
			}
			if r.Spawn.Agent == store.AgentCodex {
				e.pc.Set(r.AgentPID, procfix.Gone())
			}
		}
	}
	return in
}
