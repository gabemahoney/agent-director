package api_test

// Uncovered Codex and typed Claude rows retain established pane input.

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

func TestSendKeysPlainLaunchRetainsEstablishedInput(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{"codex", "claude"} {
		t.Run(agent, func(t *testing.T) {
			for _, state := range []string{store.StateWaiting, store.StateWorking, store.StateAskUser, store.StateCheckPermission} {
				t.Run(state, func(t *testing.T) {
					e := newNativeSubmissionEnv(t)
					// b.7gi: established means this launch has recorded a prior turn.
					r := e.seedRow(t, killRowSpec{State: state, Opts: agentRowOpts(agent, apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1))})
					e.env.Input = nil // No native launch manifest: the pane is an ordinary stand-in.
					for _, p := range []api.SendKeysParams{
						{InstanceID: r.ID, Text: "manual prefix", NoEnter: true},
						{InstanceID: r.ID, Text: "first\r\n" + strings.Repeat("界", 300)},
						{InstanceID: r.ID, Text: "second prompt"},
					} {
						e.rec.Reset()
						if agent == store.AgentCodex && state == store.StateWaiting && !p.NoEnter {
							// b.jf1: fallback transport success still needs an owned start.
							e.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
								a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
								return a.Applied, a.Reason
							})
						}
						result, err := e.send(p)
						if err != nil || result != (api.SendKeysResult{}) || jsonOf(t, result) != `{}` {
							t.Fatalf("plain input result=%+v err=%v; want established delivery without native proof", result, err)
						}
						if p.NoEnter {
							calls := e.rec.SocketCallsOf(tmux.CallSendText)
							if len(calls) != 1 || calls[0].Text != p.Text || calls[0].PressEnter || calls[0].Socket != r.Socket || calls[0].Target != r.Spawn.Identity.PaneID {
								t.Fatalf("manual text calls=%+v", calls)
							}
							e.assertNoCalls(t, tmux.CallSendEnter, tmux.CallSendKey)
						} else {
							assertInputWrites(t, e.killEnv, r, strings.ReplaceAll(p.Text, "\r", ""))
							// b.sk9: the logical Enter and its failure hooks stay the
							// same; only Claude's typed submit bytes change.
							wantBytes := ""
							if agent == store.AgentClaude {
								wantBytes = tmux.CSIuEnter
							}
							if got := ordinaryEnters(e.killEnv)[0].KeyBytes; got != wantBytes {
								t.Fatalf("Enter encoding=%q; want %q", got, wantBytes)
							}
						}
					}
				})
			}
		})
	}
}

// b.sk9: encoded Enter keeps the guarded key and compatibility combined-call
// error labels, progress details and no-replay behavior.
func TestSendKeysClaudeTypedEnterTimeout(t *testing.T) {
	t.Parallel()
	for _, compatibility := range []bool{false, true} {
		t.Run(map[bool]string{false: "guarded", true: "compatibility"}[compatibility], func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			r := e.seedRow(t, killRowSpec{State: store.StateWaiting, Opts: agentRowOpts(store.AgentClaude,
				apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1))})
			e.env.Input = &capabilityDeliveryBackend{deliveryBackend: e.b, supported: false}
			if compatibility {
				e.env.Input = noJournalDeliveryBackend{}
			}
			e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailTimeout, Times: 1}, tmuxfix.KeyCall("Enter"))
			const text = "submit once"
			_, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: text})
			assertOneName(t, err, "ErrTmuxUnresponsive")
			label := "key send"
			if compatibility {
				label = "Enter send"
			}
			adviceAssertPhrase(t, err, "tmux "+label+" failed: no answer within")
			want := api.SubmissionUnconfirmedDetails{Outcome: "submission_unconfirmed", Phase: "enter_attempted",
				BytesAttempted: len(text), EnterMayHaveBeenSent: true, KeysSent: true, RowState: store.StateWaiting,
				Reason: "text was sent; following Enter failed"}
			if got := api.ErrDetails(err); got != want {
				t.Fatalf("details=%+v; want %+v", got, want)
			}
			assertInputWrites(t, e.killEnv, r, text)
			if got := ordinaryEnters(e.killEnv)[0].KeyBytes; got != tmux.CSIuEnter {
				t.Fatalf("Enter encoding=%q; want CSI-u", got)
			}
		})
	}
}

// b.sk9 round 1: a compatibility adapter's ordinary Enter error cannot erase
// known text/Enter progress, including pause's no-session /exit path.
func TestSendKeysClaudeCompatibilityUntypedEnterFailure(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"send-keys", "pause"} {
		t.Run(verb, func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			r := e.seedRow(t, killRowSpec{State: store.StateWaiting, Opts: agentRowOpts(store.AgentClaude,
				apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1))})
			e.env.Input = noJournalDeliveryBackend{}
			ktrRestart(t, e.killEnv, &r) // Make the action observable in the shared trail.
			e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailUnrecognized, Times: 1}, tmuxfix.KeyCall("Enter"))
			transport := untypedSubmissionTmux{e.rec}
			text := "submit once"
			var err error
			if verb == "pause" {
				text = "/exit"
				_, err = api.Pause(context.Background(), e.store, transport,
					api.PauseEnv{Input: e.env.Input, Relay: e.env.Relay}, 0, pauseParams(r))
			} else {
				_, err = api.SendKeys(e.s, transport, e.env, api.SendKeysParams{InstanceID: r.ID, Text: text})
			}
			assertOneName(t, err, "ErrTmuxUnresponsive")
			want := api.SubmissionUnconfirmedDetails{Outcome: "submission_unconfirmed", Phase: "enter_attempted",
				BytesAttempted: len(text), EnterMayHaveBeenSent: true, KeysSent: true, RowState: store.StateWaiting,
				Reason: "text was sent; following Enter failed"}
			if got := api.ErrDetails(err); got != want {
				t.Errorf("details=%+v; want %+v", got, want)
			}
			if !strings.Contains(err.Error(), "the text may be typed but not submitted") ||
				strings.Contains(err.Error(), "nothing was done") || strings.Contains(err.Error(), "nothing was sent") {
				t.Errorf("successful text lost its consequence: %v", err)
			}
			assertInputWrites(t, e.killEnv, r, text)
			assertKeysDisagrees(t, e.killEnv, pendTrail(t, "ad.provenance.disagree", r.ID), r, verb, apitest.OtherStoreID(e.storeID),
				[]disagreeWant{{reason: "server_restarted", server: "restarted", verdict: "ours", action: "text_sent", ours: true}})
		})
	}
}

type unavailableDeliveryBackend struct{ opened bool }

func (b *unavailableDeliveryBackend) Open(api.InputDeliveryIdentity) (api.InputDeliverySession, error) {
	b.opened = true
	return nil, errors.New("native journal unavailable")
}

func TestSendKeysEstablishedGuardsPrecedeNativeJournal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state string
		relay skRelay
		want  error
	}{
		{"ended", store.StateEnded, skRelayOff, api.ErrSpawnNotInteractive},
		{"pending without opt in", store.StatePending, skRelayOff, api.ErrSpawnNotInteractive},
		{"relay held", store.StateCheckPermission, skRelayHeld, api.ErrSendKeysWhileRelayed},
		{"relay fallen back", store.StateCheckPermission, skRelayFallenBack, api.ErrRelayFallenBack},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			e.rowAgent = store.AgentCodex
			r := e.seedRow(t, killRowSpec{State: tc.state, RelayOn: tc.relay != skRelayOff})
			if tc.relay != skRelayOff {
				storefix.SeedOpenPermissionRequests(t, e.st, r.ID, []string{storefix.TestRequestTokenA})
			}
			if tc.relay == skRelayFallenBack {
				storefix.SeedUndeliverablePermissionRequest(t, e.st, e.dbPath, r.ID, storefix.TestRequestTokenA, 2*sendKeysWindow())
			}
			e.env.Relay.Now = time.Now
			backend := &unavailableDeliveryBackend{}
			e.env.Input = backend
			_, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: "ordinary input"})
			if !errors.Is(err, tc.want) || backend.opened {
				t.Fatalf("guard=%v native opened=%v; want %v before native I/O", err, backend.opened, tc.want)
			}
			e.assertNoTmuxCall(t)
		})
	}
}

func TestSendKeysDialogGuardPrecedesNativeJournal(t *testing.T) {
	t.Parallel()
	p := newCodexPAEnv(t)
	r7Acked(t, p)
	backend := &unavailableDeliveryBackend{}
	_, err := api.SendKeys(p.sks, p.rec, api.SendKeysEnv{Relay: p.view(), Input: backend}, p.plain("continue"))
	if !errors.Is(err, api.ErrDialogMaybeOpen) || backend.opened {
		t.Fatalf("guard=%v native opened=%v; want dialog hold before native I/O", err, backend.opened)
	}
	p.assertNothingSent(t)
}

type capabilityDeliveryBackend struct {
	*deliveryBackend
	supported bool
}

func (b *capabilityDeliveryBackend) Open(id api.InputDeliveryIdentity) (api.InputDeliverySession, error) {
	s, err := b.deliveryBackend.Open(id)
	if err != nil {
		return nil, err
	}
	return &capabilityDeliverySession{InputDeliverySession: s, supported: b.supported}, nil
}

type capabilityDeliverySession struct {
	api.InputDeliverySession
	supported bool
}

func (s *capabilityDeliverySession) Supports(api.InputDeliveryIdentity) bool { return s.supported }

func TestSendKeysUnsupportedNativeCapabilityKeepsEstablishedInput(t *testing.T) {
	t.Parallel()
	e := newNativeSubmissionEnv(t)
	r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
	e.env.Input = &capabilityDeliveryBackend{deliveryBackend: e.b, supported: false}
	e.b.ready = func() (bool, error) { t.Fatal("unsupported launch polled native readiness"); return false, nil }
	e.b.queue = func() (int, error) { t.Fatal("unsupported launch polled native queue"); return 0, nil }
	e.b.confirm = func(*api.InputDeliveryAttempt) (*api.InputDeliveryProof, error) {
		t.Fatal("unsupported launch read native proof")
		return nil, nil
	}
	payload := strings.Repeat("界", 300)
	e.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
		a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
		return a.Applied, a.Reason
	})
	result, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: payload})
	if err != nil || result != (api.SendKeysResult{}) || e.b.current != nil {
		t.Fatalf("unsupported native result=%+v err=%v attempt=%+v", result, err, e.b.current)
	}
	assertInputWrites(t, e.killEnv, r, payload)
}

func TestSendKeysCapabilityLossNeverReplaysNativeAttempt(t *testing.T) {
	t.Parallel()
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "after Enter", true: "partial text"}[partial], func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			r := e.seedRow(t, codexSpec(store.StatePending, agentAlive, false))
			e.b.confirm = func(*api.InputDeliveryAttempt) (*api.InputDeliveryProof, error) { return nil, nil }
			if partial {
				e.b.queue = func() (int, error) {
					if e.b.current != nil && e.b.current.BytesAttempted > 0 {
						return 1, nil
					}
					return 0, nil
				}
			}
			params := api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: true, DeliveryRequestID: "owner"}
			_, err := e.send(params)
			outcome := "submission_unconfirmed"
			if partial {
				outcome = "partial_input_unconfirmed"
			}
			assertDeliveryError(t, err, outcome, len(skpText), !partial)
			owner := cloneAttempt(e.b.current)
			texts, enters := len(e.rec.SocketCallsOf(tmux.CallSendText)), len(ordinaryEnters(e.killEnv))
			e.env.Input = &capabilityDeliveryBackend{deliveryBackend: e.b, supported: false}
			for _, id := range []string{"owner", "fresh"} {
				params.DeliveryRequestID = id
				_, err = e.send(params)
				assertDeliveryError(t, err, outcome, len(skpText), !partial)
				if !reflect.DeepEqual(owner, e.b.current) || len(e.rec.SocketCallsOf(tmux.CallSendText)) != texts || len(ordinaryEnters(e.killEnv)) != enters {
					t.Fatal("capability fallback replaced or replayed the unresolved native owner")
				}
			}
		})
	}
}
