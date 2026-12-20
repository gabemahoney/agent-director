package api_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.cqr: a rollout append changes no SQLite revision. Check it again before
// paste and Enter, including adapters that supply no native input journal.
func TestSendKeysCodexTurnErrorDuringPastePreparation(t *testing.T) {
	t.Parallel()
	for _, noJournal := range []bool{false, true} {
		for _, afterText := range []bool{false, true} {
			t.Run(fmt.Sprintf("no_journal=%v/after_text=%v", noJournal, afterText), func(t *testing.T) {
				e := newSubmissionEnv(t)
				turn := codexfix.ErroredTurn
				path := codexfix.TempRolloutPath(t, turn.SessionID, true, turn.Started())
				spec := codexSpec(store.StateWaiting, agentAlive, false)
				spec.SessionID = turn.SessionID
				spec.Opts = append(spec.Opts, apitest.WithJsonlPath(path))
				if noJournal {
					e.env.Input = noJournalDeliveryBackend{}
				}
				r := e.seedRow(t, spec)
				at := tmux.CallListPanes
				if afterText {
					at = tmux.CallSendText
				}
				e.rec.AfterCall(at, func(tmuxfix.SocketCall, error) {
					if err := os.WriteFile(path, turn.Ended(), 0600); err != nil {
						t.Fatal(err)
					}
				})
				err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: "2"})
				if afterText {
					assertDeliveryError(t, err, "partial_input_unconfirmed", 1, false)
					if strings.Contains(err.Error(), "nothing was sent") {
						t.Fatalf("refusal denied the preceding paste: %v", err)
					}
					if calls := e.rec.SocketCallsOf(tmux.CallSendText); len(calls) != 1 || !calls[0].Paste {
						t.Fatalf("paste calls=%+v; want one", calls)
					}
				} else {
					assertOneName(t, err, "ErrCodexTurnErrored")
					e.assertNothingSent(t)
				}
				e.assertNoCalls(t, tmux.CallSendEnter, tmux.CallSendKey)
			})
		}
	}
}

// An injected adapter may supply no journal; keep the normal owned tmux target.
type noJournalDeliveryBackend struct{}

func (noJournalDeliveryBackend) Open(api.InputDeliveryIdentity) (api.InputDeliverySession, error) {
	return nil, nil
}

// b.ts6: a legacy keys surface must refuse long typed input before any
// dispatch, rather than silently typing pieces or an oversized command.
func TestSendKeysLongTypedPasteRequiresGuardedCapability(t *testing.T) {
	// Serial: it sets the process-wide paced-typing selection with api.SetClaudePacedTypingForTest.
	t.Cleanup(api.SetClaudePacedTypingForTest(false))
	for _, agent := range []string{store.AgentClaude, store.AgentCursor, store.AgentDroid} {
		text := strings.Repeat("s", 16001)
		if agent == store.AgentClaude {
			// b.n9u: keep testing guarded paste beyond Claude's paced range.
			text = strings.Repeat("s", 32769)
		}
		for _, noEnter := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/no_enter_%t", agent, noEnter), func(t *testing.T) {
				e := newNativeSubmissionEnv(t)
				r := e.seedRow(t, killRowSpec{State: store.StateWaiting, Opts: agentRowOpts(agent,
					apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1))})
				e.env.Input = noJournalDeliveryBackend{}
				legacy := struct{ api.SendKeysTmux }{e.rec}
				_, err := api.SendKeys(e.s, legacy, e.env, api.SendKeysParams{
					InstanceID: r.ID, Text: text, NoEnter: noEnter,
				})
				d := assertDeliveryError(t, err, "not_started", 0, false)
				if d.Phase != "pre_input" || d.KeysSent {
					t.Fatalf("missing guarded capability dispatched input: %+v", d)
				}
				e.assertNoCalls(t, tmux.CallSendText, tmux.CallSendEnter, tmux.CallSendKey)
			})
		}
	}
}

type rowGuardPasteTmux struct {
	*tmuxfix.Recorder
	beforePaste func()
	onRefusal   func(error)
	cleanupErr  error
}

func (t rowGuardPasteTmux) PasteKeysPaneGuarded(socket, pane, text string, check func(bool) error) error {
	return t.preparedPaste(t.Recorder.PasteKeysPaneGuarded, socket, pane, text, check)
}

func (t rowGuardPasteTmux) PasteKeysPaneGuardedNoEnter(socket, pane, text string, check func(bool) error) error {
	return t.preparedPaste(t.Recorder.PasteKeysPaneGuardedNoEnter, socket, pane, text, check)
}

// Extend the same preparation hook for both dispatch modes. A cleanup failure
// can accompany a refusal before paste, when the private buffer still exists.
func (t rowGuardPasteTmux) preparedPaste(send func(string, string, string, func(bool) error) error, socket, pane, text string, check func(bool) error) error {
	if t.beforePaste != nil {
		t.beforePaste()
	}
	refusedBeforePaste := false
	err := send(socket, pane, text, func(enter bool) error {
		if check == nil {
			return nil
		}
		err := check(enter)
		if err != nil {
			refusedBeforePaste = !enter
			if t.onRefusal != nil {
				t.onRefusal(err)
			}
		}
		return err
	})
	if refusedBeforePaste && t.cleanupErr != nil {
		return errors.Join(err, t.cleanupErr)
	}
	return err
}

// b.ts6 R3: the final one-shot row guard belongs after paste preparation,
// while an update after the admitted paste must not block its Enter.
func TestSendKeysLongTypedPasteRowVersion(t *testing.T) {
	// Serial: it sets the process-wide paced-typing selection with api.SetClaudePacedTypingForTest.
	t.Cleanup(api.SetClaudePacedTypingForTest(false))
	for _, agent := range []string{store.AgentClaude, store.AgentCursor, store.AgentDroid} {
		text := strings.Repeat("s", 17000)
		if agent == store.AgentClaude {
			// b.n9u: retain the paste-preparation guard, outside paced typing.
			text = strings.Repeat("s", 32769)
		}
		for _, noEnter := range []bool{false, true} {
			for _, mode := range []string{"match", "during preparation", "after paste"} {
				t.Run(fmt.Sprintf("%s/no_enter_%t/%s", agent, noEnter, mode), func(t *testing.T) {
					e := newNativeSubmissionEnv(t)
					r := e.seedRow(t, killRowSpec{State: store.StateWaiting, Opts: agentRowOpts(agent,
						apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1))})
					e.env.Input = noJournalDeliveryBackend{}
					params := api.SendKeysParams{InstanceID: r.ID, Text: text, NoEnter: noEnter, IfRowVersion: ptr(r.Spawn.RowVersion)}
					prepared, injected := false, false
					current := r.Spawn
					columns := e.columns(t, r.ID)
					inject := func() {
						if !injected {
							injected = true
							before, err := e.st.GetSpawn(r.ID)
							if err != nil {
								t.Fatal(err)
							}
							// Cursor ignores lifecycle hooks. Use the same agent-neutral
							// versioned store write for every agent in this matrix.
							res, err := readStoreForTest(e.st).SetLivenessNoteIfSameLife(r.ID, before.Snapshot, "changed during guarded paste")
							if err != nil || res != store.CondApplied {
								t.Fatalf("versioned row write: result=%v err=%v", res, err)
							}
							current, err = e.st.GetSpawn(r.ID)
							if err != nil || current.State != before.State || current.RowVersion != before.RowVersion+1 {
								t.Fatalf("versioned row write: version=%d state=%s err=%v; want version=%d state=%s",
									current.RowVersion, current.State, err, before.RowVersion+1, before.State)
							}
							columns = e.columns(t, r.ID)
						}
					}
					transport := rowGuardPasteTmux{Recorder: e.rec, beforePaste: func() {
						prepared = true
						if mode == "during preparation" {
							inject()
						}
					}}
					if mode == "after paste" {
						e.rec.AfterCall(tmux.CallSendText, func(_ tmuxfix.SocketCall, err error) {
							if err == nil {
								inject()
							}
						})
					}
					_, err := api.SendKeys(e.s, transport, e.env, params)
					if !prepared || mode != "match" && !injected {
						t.Fatal("selected preparation/paste boundary was not reached")
					}
					e.assertRowUnchanged(t, r.ID, columns)
					if mode == "during preparation" {
						assertRowChanged(t, err, current)
						e.assertNoCalls(t, tmux.CallSendText, tmux.CallSendEnter, tmux.CallSendKey)
						return
					}
					if err != nil {
						t.Fatalf("admitted paste was interrupted: %v", err)
					}
					calls := e.rec.SocketCallsOf(tmux.CallSendText)
					if len(calls) != 1 || !calls[0].Paste || calls[0].Text != text || calls[0].PressEnter ||
						calls[0].Socket != r.Socket || calls[0].Target != r.Spawn.Identity.PaneID {
						t.Fatal("expected one whole admitted paste to the owned pane")
					}
					wantEnters := 1
					if noEnter {
						wantEnters = 0
					}
					if len(ordinaryEnters(e.killEnv)) != wantEnters {
						t.Fatalf("Enter attempts=%d; want %d", len(ordinaryEnters(e.killEnv)), wantEnters)
					}
				})
			}
		}
	}
}

// b.ts6 R4: post-preparation hash/admission refusals keep their exact error
// and no-input details, including a joined private-buffer cleanup diagnostic.
func TestSendKeysLongTypedPastePreparationRefusals(t *testing.T) {
	// Serial: it sets the process-wide paced-typing selection with api.SetClaudePacedTypingForTest.
	t.Cleanup(api.SetClaudePacedTypingForTest(false))
	for _, agent := range []string{store.AgentClaude, store.AgentCursor, store.AgentDroid} {
		text := strings.Repeat("s", 17000)
		if agent == store.AgentClaude {
			// b.n9u: retain paste refusal and private-buffer cleanup coverage.
			text = strings.Repeat("s", 32769)
		}
		for _, noEnter := range []bool{false, true} {
			for _, mode := range []string{"pane changed", "admission expired"} {
				for _, cleanup := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/no_enter_%t/%s/cleanup_%t", agent, noEnter, mode, cleanup), func(t *testing.T) {
						e := newNativeSubmissionEnv(t)
						r := e.seedRow(t, killRowSpec{State: store.StateWaiting, Opts: agentRowOpts(agent,
							apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1))})
						e.env.Input = noJournalDeliveryBackend{}
						ctx, cancel := context.WithCancel(context.Background())
						defer cancel()
						e.env.Context = ctx
						const pane = "captured input before preparation"
						e.rec.SetCapture(r.Socket, r.Spawn.Identity.PaneID, pane)
						params := api.SendKeysParams{InstanceID: r.ID, Text: text, NoEnter: noEnter, ExpectPaneSHA256: api.PaneSHA256(pane)}
						prepared := false
						var original error
						transport := rowGuardPasteTmux{Recorder: e.rec, beforePaste: func() {
							prepared = true
							if mode == "pane changed" {
								e.rec.SetCapture(r.Socket, r.Spawn.Identity.PaneID, "pane changed during preparation")
							} else {
								cancel()
							}
						}, onRefusal: func(err error) { original = err }}
						cleanupErr := errors.New("private buffer cleanup failed")
						if cleanup {
							transport.cleanupErr = cleanupErr
						}
						_, err := api.SendKeys(e.s, transport, e.env, params)
						if !prepared || original == nil {
							t.Fatal("post-preparation guard did not refuse")
						}
						if !errors.Is(err, original) {
							t.Errorf("original guard error was replaced: got %v; original %v", err, original)
						}
						if !reflect.DeepEqual(api.ErrDetails(err), api.ErrDetails(original)) {
							t.Errorf("guard details changed: got %+v; original %+v", api.ErrDetails(err), api.ErrDetails(original))
						}
						if mode == "pane changed" {
							assertOneName(t, err, "ErrPaneChanged")
							if got, want := api.ErrDetails(err), (api.PaneChangedDetails{NLines: api.DefaultReadPaneLines}); got != want {
								t.Errorf("pane refusal details=%+v; want %+v", got, want)
							}
						} else {
							d := assertDeliveryError(t, err, "not_started", 0, false)
							want := api.SubmissionUnconfirmedDetails{Outcome: "not_started", Phase: "pre_input", RowState: store.StateWaiting,
								Reason: "input admission expired during pane capture"}
							if d != want {
								t.Errorf("admission refusal details=%+v; want %+v", d, want)
							}
						}
						if cleanup && (!errors.Is(err, cleanupErr) || !strings.Contains(err.Error(), cleanupErr.Error())) {
							t.Errorf("lost joined cleanup diagnostic: %v", err)
						}
						e.assertNoCalls(t, tmux.CallSendText, tmux.CallSendEnter, tmux.CallSendKey)
					})
				}
			}
		}
	}
}

// b.rho TR1: paste preparation must preserve ErrRowChanged before the first
// write; a hook after paste must retain the existing partial-input facts.
func TestSendKeysCodexPasteRowVersion(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"omitted", "match", "before input", "after paste"} {
		t.Run(mode, func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
			// Keep native authority for the post-paste loss case. The other
			// cases reach paste's own boundary without earlier admission.
			e.env.Input = noJournalDeliveryBackend{}
			if mode == "after paste" {
				e.env.Input = &sqliteDeliveryBackend{e: e, ctx: context.Background()}
			}
			const text = "first\n\t界"
			params := api.SendKeysParams{InstanceID: r.ID, Text: text}
			if mode != "omitted" {
				params.IfRowVersion = ptr(r.Spawn.RowVersion)
			}
			injected, prepared := false, false
			current := r.Spawn
			columns := e.columns(t, r.ID)
			inject := func() {
				if !injected {
					injected = true
					current = e.softRowHook(t, r.ID)
					columns = e.columns(t, r.ID)
				}
			}
			transport := rowGuardPasteTmux{Recorder: e.rec, beforePaste: func() {
				prepared = true
				if mode == "before input" {
					inject()
				}
			}}
			if mode == "after paste" {
				e.rec.AfterCall(tmux.CallSendText, func(tmuxfix.SocketCall, error) { inject() })
			}
			if mode == "omitted" || mode == "match" {
				// b.jf1: success needs owned submission after transport. Keep
				// the unchanged-row assertion about the preparation boundary.
				e.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
					e.assertRowUnchanged(t, r.ID, columns)
					a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
					columns = e.columns(t, r.ID)
					return a.Applied, a.Reason
				})
			}
			_, err := api.SendKeys(e.s, transport, e.env, params)
			if !prepared || (mode == "before input" || mode == "after paste") && !injected {
				t.Fatal("selected paste boundary was not reached")
			}
			e.assertRowUnchanged(t, r.ID, columns)
			if mode == "before input" {
				e.assertNothingSent(t)
				assertRowChanged(t, err, current)
				return
			}
			calls := e.rec.SocketCallsOf(tmux.CallSendText)
			if len(calls) != 1 || !calls[0].Paste || calls[0].Text != text {
				t.Fatal("expected one literal bracketed paste")
			}
			if mode == "after paste" {
				d := assertDeliveryError(t, err, "partial_input_unconfirmed", len(text), false)
				if d.Phase != "text_attempted" || !d.KeysSent || errors.Is(err, api.ErrRowChanged) {
					t.Fatal("post-paste refusal lost attempted-input facts")
				}
				e.assertNoCalls(t, tmux.CallSendEnter, tmux.CallSendKey)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertInputWrites(t, e.killEnv, r, text)
		})
	}
}

// b.cqr: tokenless rows cannot own a target session, but an observed error
// still refuses ordinary text before lookup or any input-adapter call.
func TestSendKeysCodexTurnErroredTokenlessRow(t *testing.T) {
	t.Parallel()
	e := newSubmissionEnv(t)
	turn := codexfix.ErroredTurn
	path := codexfix.TempRolloutPath(t, turn.SessionID, true, turn.Ended())
	spec := codexSpec(store.StateWaiting, agentAlive, false)
	spec.SessionID, spec.NoSession = turn.SessionID, true
	spec.Opts = append(spec.Opts, apitest.WithJsonlPath(path), apitest.WithNoLaunchToken())
	r := e.seedRow(t, spec)
	assertOneName(t, e.send(api.SendKeysParams{InstanceID: r.ID, Text: "2"}), "ErrCodexTurnErrored")
	e.assertNothingSent(t)
	e.assertNoCalls(t, tmux.CallLookup)
}

// The merged fallback must retain the SQLite admission across the paste call.
func TestSendKeysCodexPasteFencesEnterAfterAdmissionLoss(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"cancelled caller", "changed row revision"} {
		t.Run(mode, func(t *testing.T) {
			e := newSubmissionEnv(t)
			r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.env.Context = ctx
			if mode == "cancelled caller" {
				e.rec.AfterCall(tmux.CallSendText, func(tmuxfix.SocketCall, error) { cancel() })
			} else {
				e.rowWriteAfter(t, tmux.CallSendText, r)
			}
			const text = "first\n\t界"
			err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: text})
			d := assertDeliveryError(t, err, "partial_input_unconfirmed", len(text), false)
			if d.Phase != "text_attempted" || !d.KeysSent {
				t.Fatalf("lost paste progress: %+v", d)
			}
			if strings.Contains(err.Error(), "no input was attempted") {
				t.Fatalf("admission refusal denied the preceding paste: %v", err)
			}
			calls := e.rec.SocketCallsOf(tmux.CallSendText)
			if len(calls) != 1 || !calls[0].Paste || calls[0].Text != text {
				t.Fatalf("paste calls=%+v", calls)
			}
			e.assertNoCalls(t, tmux.CallSendEnter, tmux.CallSendKey)
			if e.waits != 0 {
				t.Fatal("polled after admission loss")
			}
		})
	}
}

// Model a cancellation during buffer preparation followed by failed cleanup.
type refusedPasteCleanupTmux struct {
	*tmuxfix.Recorder
	cancel context.CancelFunc
}

func (t refusedPasteCleanupTmux) PasteKeysPaneGuarded(socket, pane, text string, beforeWrite func(bool) error) error {
	t.cancel()
	return errors.Join(t.Recorder.PasteKeysPaneGuarded(socket, pane, text, beforeWrite), errors.New("private buffer cleanup failed"))
}

func TestSendKeysCodexPasteAdmissionRefusalRetainsCleanupError(t *testing.T) {
	t.Parallel()
	e := newSubmissionEnv(t)
	r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.env.Context = ctx
	_, err := api.SendKeys(e.s, refusedPasteCleanupTmux{e.rec, cancel}, e.env, api.SendKeysParams{InstanceID: r.ID, Text: "hello"})
	assertDeliveryError(t, err, "not_started", 0, false)
	if !strings.Contains(err.Error(), "private buffer cleanup failed") {
		t.Fatalf("lost cleanup diagnostic: %v", err)
	}
	e.assertNoCalls(t, tmux.CallSendText, tmux.CallSendEnter, tmux.CallSendKey)
}

// Fallback preserves the existing manual-interference record, including a
// refusal when that intent's commit is not confirmed. It never replaces an
// unresolved native attempt; the capability-loss regressions cover that guard.
func TestSendKeysCodexPasteRecordsManualIntentBeforeInput(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "recorded", true: "unconfirmed commit"}[fail], func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
			e.env.Input = &capabilityDeliveryBackend{deliveryBackend: e.b, supported: false}
			old, err := inputdelivery.NewAttempt(sqliteInputIdentity(r.Spawn, e.storeID), "old", nil)
			if err != nil {
				t.Fatal(err)
			}
			old.Phase = "not_started"
			e.b.current = old
			e.b.save = func(a *api.InputDeliveryAttempt) error {
				if a.Phase != "manual_input" || !a.ManualInterference {
					t.Fatalf("fallback intent=%+v", a)
				}
				if fail {
					return inputdelivery.ErrUnconfirmed
				}
				return nil
			}
			e.rec.AfterCall(tmux.CallSendText, func(tmuxfix.SocketCall, error) {
				if e.b.current.Phase != "manual_input" || !e.b.current.ManualInterference {
					t.Fatal("paste preceded durable manual intent")
				}
			})
			if !fail {
				e.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
					a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
					return a.Applied, a.Reason
				})
			}
			_, err = e.send(api.SendKeysParams{InstanceID: r.ID, Text: "first\tsecond"})
			if fail {
				assertDeliveryError(t, err, "not_started", 0, false)
				e.assertNoCalls(t, tmux.CallSendText, tmux.CallSendEnter, tmux.CallSendKey)
			} else {
				if err != nil {
					t.Fatal(err)
				}
				assertInputWrites(t, e.killEnv, r, "first\tsecond")
			}
		})
	}
}

func TestSendKeysCodexPasteRequiresJournalAdmissionCapability(t *testing.T) {
	t.Parallel()
	e := newSubmissionEnv(t)
	r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
	legacy := struct {
		api.SendKeysTmux
		api.PasteKeysTmux
	}{e.rec, e.rec}
	_, err := api.SendKeys(e.s, legacy, e.env, api.SendKeysParams{InstanceID: r.ID, Text: "hello"})
	if !errors.Is(err, api.ErrSubmissionUnconfirmed) {
		t.Fatalf("missing guarded capability: %v", err)
	}
	assertDeliveryError(t, err, "not_started", 0, false)
	e.assertNoTmuxCall(t)
}
