package api_test

import (
	"io"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.ek4, E45: "one Enter-only send-keys (--text \"\") submits it" after inspection.
func TestAdviceFollow_E45_ClaudeUnsubmittedTextEnterOnly(t *testing.T) {
	t.Parallel()
	for _, state := range []string{store.StatePending, store.StateWaiting} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			e.env.Input = nil
			e.env.Sleep = e.clock.Advance
			const sessionID = "remedy-session"
			spec := killRowSpec{State: state, Opts: []apitest.SpawnOption{
				apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil),
			}}
			if state == store.StateWaiting {
				spec.SessionID = sessionID
			}
			// A fresh pending row binds its first session during SessionStart.
			r := e.seedRow(t, spec)
			if state == store.StatePending {
				e.sessionStartsWhenPolled(t, r, nil, sessionID)
			}
			_, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: state == store.StatePending})
			assertSubmissionUnconfirmed(t, err, store.StateWaiting)
			adviceAssertAdvice(t, err, api.ErrSubmissionUnconfirmed, `if read-pane still shows the whole text unsubmitted in Claude Code's input box and no dialog is open, one Enter-only send-keys (--text "") submits it`)
			assertInputWrites(t, e.killEnv, r, skpText)

			// Seed the advice's premise: the whole text remains in the input box,
			// with no dialog. The test caller, not product code, interprets the pane.
			in := watchPaneInput(e.killEnv, r.Spawn.Identity.PaneID, false)
			in.box = skpText
			e.rec.SetCapture(r.Socket, r.Spawn.Identity.PaneID, in.box)
			pane, err := e.readPane(api.ReadPaneParams{InstanceID: r.ID})
			if err != nil || pane.Pane != skpText {
				t.Fatalf("read-pane = %+v, %v; want the whole unsubmitted text", pane, err)
			}
			in.onSubmit = func(string) {
				if err := fireClaudeHook(t, e.killEnv, r.ID, sessionID, "UserPromptSubmit", nil, io.Discard); err != nil {
					t.Fatal(err)
				}
			}
			result, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: ""})
			if err != nil || jsonOf(t, result) != "{}" {
				t.Fatalf("Enter-only remedy = %+v, %v; want {}", result, err)
			}
			in.assertSubmittedOnce(t, skpText)
			if len(e.rec.SocketCallsOf(tmux.CallSendText)) != 1 || len(ordinaryEnters(e.killEnv)) != 2 {
				t.Fatal("remedy replayed text or did not send exactly one additional Enter")
			}
			row, err := e.st.GetSpawn(r.ID)
			if err != nil || row.TurnStarts != 1 || row.State != store.StateWorking {
				t.Fatalf("remedy turn: starts=%d state=%s err=%v", row.TurnStarts, row.State, err)
			}
		})
	}
}
