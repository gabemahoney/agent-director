package api_test

import (
	"context"
	"io"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.sk9: separate tmux text/Enter writes can reach a busy Claude in one read.
// Submission hooks follow the input-box model, never just transport success.
func TestSendKeysClaudeSingleRead(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"fresh", "established"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			e.env.Input = &capabilityDeliveryBackend{deliveryBackend: e.b, supported: false}
			opts := []apitest.SpawnOption{apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil)}
			if name == "established" {
				opts = append(opts, apitest.WithTurnStarts(1))
			}
			r := e.seedRow(t, killRowSpec{State: store.StateWaiting, SessionID: "single-read-session", Opts: opts})
			in := watchPaneInput(e.killEnv, r.Spawn.Identity.PaneID, false)
			in.singleRead = true
			in.onSubmit = func(text string) {
				if err := fireClaudeHook(t, e.killEnv, r.ID, r.Spawn.SessionID, "UserPromptSubmit", map[string]any{"prompt": text}, io.Discard); err != nil {
					t.Fatal(err)
				}
			}
			text := "Read the worker brief and report the result."
			res, err := api.SendKeys(e.s, &typedPasteTmux{Recorder: e.rec}, e.env, api.SendKeysParams{InstanceID: r.ID, Text: text})
			if err != nil || jsonOf(t, res) != "{}" {
				t.Errorf("send result=%+v err=%v; want success", res, err)
			}
			in.assertSubmittedOnce(t, text)
			writes := e.rec.SocketCallsOf(tmux.CallSendText)
			if len(writes) != 1 || writes[0].Text != text || writes[0].Paste {
				t.Errorf("text calls=%+v; want one literal write of %q", writes, text)
			}
			enters := ordinaryEnters(e.killEnv)
			if in.reads != 1 || len(in.pending) != 0 || len(enters) != 1 || enters[0].KeyBytes != tmux.CSIuEnter {
				t.Errorf("reads=%d pending=%d Enter writes=%+v; want one complete read and one CSI-u Enter", in.reads, len(in.pending), enters)
			}
			row, err := e.st.GetSpawn(r.ID)
			if err != nil || row.TurnStarts != r.Spawn.TurnStarts+1 {
				t.Errorf("owned turn starts=%d err=%v; want %d", row.TurnStarts, err, r.Spawn.TurnStarts+1)
			}
		})
	}
}

// b.sk9: pause shares typed delivery; its single /exit must submit too.
func TestPauseClaudeSingleRead(t *testing.T) {
	t.Parallel()
	e := newNativeSubmissionEnv(t)
	r := e.seedRow(t, killRowSpec{State: store.StateWaiting, SessionID: "single-read-pause", Opts: []apitest.SpawnOption{
		apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1),
	}})
	in := paneAgentExiting(t, e.killEnv, r, false, 1)
	in.singleRead = true
	// No wait budget: the model's SessionEnd is synchronous with submission.
	_, err := api.Pause(context.Background(), e.store, &typedPasteTmux{Recorder: e.rec}, api.PauseEnv{Input: e.b, Relay: e.env.Relay}, 0, pauseParams(r))
	if err != nil {
		t.Errorf("pause err=%v; want submitted /exit and SessionEnd", err)
	}
	in.assertSubmittedOnce(t, "/exit")
	writes := e.rec.SocketCallsOf(tmux.CallSendText)
	if len(writes) != 1 || writes[0].Text != "/exit" || writes[0].Paste {
		t.Errorf("text calls=%+v; want one literal /exit write", writes)
	}
	enters := ordinaryEnters(e.killEnv)
	if in.reads != 1 || len(in.pending) != 0 || len(enters) != 1 || enters[0].KeyBytes != tmux.CSIuEnter {
		t.Errorf("reads=%d pending=%d Enter writes=%+v; want one complete read and one CSI-u Enter", in.reads, len(in.pending), enters)
	}
	pauAssertState(t, e.killEnv, r.ID, store.StateEnded)
}

// b.sk9: changing Claude text+Enter must leave the literal short-text lanes alone.
func TestSendKeysSingleReadLiteralScope(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{store.AgentClaude, store.AgentDroid} {
		t.Run(agent, func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			e.env.Input = &capabilityDeliveryBackend{deliveryBackend: e.b, supported: false}
			r := e.seedRow(t, killRowSpec{State: store.StateWaiting, Opts: []apitest.SpawnOption{
				apitest.WithAgent(agent), apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1),
			}})
			in := watchPaneInput(e.killEnv, r.Spawn.Identity.PaneID, false)
			noEnter := agent == store.AgentClaude
			in.singleRead = noEnter
			text := "short literal text"
			res, err := api.SendKeys(e.s, &typedPasteTmux{Recorder: e.rec}, e.env, api.SendKeysParams{InstanceID: r.ID, Text: text, NoEnter: noEnter})
			if err != nil || jsonOf(t, res) != "{}" {
				t.Fatalf("send result=%+v err=%v; want success", res, err)
			}
			in.readPending(e.rec)
			calls := e.rec.SocketCallsOf(tmux.CallSendText)
			if len(calls) != 1 || calls[0].Text != text || calls[0].Paste {
				t.Errorf("text calls=%+v; want one literal write of %q", calls, text)
			}
			if noEnter {
				if in.box != text || len(in.submitted) != 0 || len(ordinaryEnters(e.killEnv)) != 0 {
					t.Errorf("box=%q submitted=%q Enter writes=%d; want only unsubmitted literal text", in.box, in.submitted, len(ordinaryEnters(e.killEnv)))
				}
			} else {
				in.assertSubmittedOnce(t, text)
				if len(ordinaryEnters(e.killEnv)) != 1 {
					t.Errorf("Enter writes=%d; want one", len(ordinaryEnters(e.killEnv)))
				}
			}
		})
	}
}
