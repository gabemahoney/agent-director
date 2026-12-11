package api_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.rho RHO-CR-1: launch-less native authority reads must retain the pending
// caller guard's named refusal, both at Admit and at the later manual Load.
func TestSendKeysFallbackRowVersionPendingAuthority(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{store.AgentClaude, store.AgentCodex} {
		for _, interval := range []string{"admission", "manual load"} {
			modes := []string{"key", "text"}
			if interval == "admission" {
				modes = append(modes, "pane answer")
			}
			for _, mode := range modes {
				t.Run(agent+"/"+interval+"/"+mode, func(t *testing.T) {
					var e *nativeSubmissionEnv
					var r killRow
					var params api.SendKeysParams
					if mode == "pane answer" {
						p := newPAEnvAgentOptions(t, agent, "", []apitest.SpawnOption{apitest.WithBusySendCapabilities(nil)})
						e, r = newNativeSubmissionEnvOn(t, p.killEnv), p.r
						e.env.Relay, e.env.Self, e.env.IntentHold = p.view(), func() api.ProcessIdentity { return p.self }, p.hold
						params = p.answer(storefix.TestRequestTokenA, "allow", "Escape")
					} else {
						e = newNativeSubmissionEnv(t)
						e.rowAgent = agent
						r = e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false,
							apitest.WithAgent(agent), apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1)))
						params = api.SendKeysParams{InstanceID: r.ID, Key: "Escape"}
						if mode == "text" {
							params.Key, params.Text = "", "go"
						}
					}
					var readErr error
					r.Spawn, readErr = e.st.GetSpawn(r.ID)
					if readErr != nil {
						t.Fatal(readErr)
					}
					params.IfRowVersion = ptr(r.Spawn.RowVersion)
					admitting, armed, injected := false, false, false
					e.env.Input = &sqliteDeliveryBackend{e: e, ctx: context.Background(),
						beforeAdmit: func() {
							admitting = true
							armed = interval == "admission"
						},
						beforeLoad: func() {
							if admitting && interval == "manual load" {
								armed = true
							}
						}}
					current := r.Spawn
					before := e.columns(t, r.ID)
					e.s.beforeInputGuard = func() {
						if armed && !injected {
							injected = true
							current = e.softRowHook(t, r.ID)
							before = e.columns(t, r.ID)
						}
					}
					_, err := e.send(params)
					if !injected {
						t.Fatal("hook did not reach the selected native authority read")
					}
					e.assertNothingSent(t)
					e.assertRowUnchanged(t, r.ID, before)
					assertRowChanged(t, err, current)
					launch, readErr := e.st.ReadInputLaunch(context.Background(), r.Token)
					if readErr != nil || launch != nil {
						t.Fatalf("fallback unexpectedly acquired an input launch: present=%t err=%v", launch != nil, readErr)
					}
				})
			}
		}
	}
}

// b.rho: a hook after lookup or the initial hash capture must still refuse
// before native/manual admission allocates or advances any input attempt.
func TestSendKeysNativeRowVersionAdmission(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"native", "hashed key"} {
		t.Run(mode, func(t *testing.T) {
			e, r, _ := sqliteSubmission(t, sqliteCodexSpec(store.StateWaiting, false))
			p := api.SendKeysParams{InstanceID: r.ID, Text: "go", IfRowVersion: ptr(r.Spawn.RowVersion)}
			at := tmux.CallLookup
			if mode == "hashed key" {
				p.Text, p.Key, p.ExpectPaneSHA256 = "", "Escape", api.PaneSHA256("same pane\n")
				e.rec.SetCapture(r.Socket, r.Spawn.Identity.PaneID, "same pane\n")
				at = tmux.CallCapture
			}
			injected := false
			current := r.Spawn
			before := e.columns(t, r.ID)
			counts := storefix.ReadBusySendCounts(t, e.dbPath)
			e.rec.AfterCall(at, func(tmuxfix.SocketCall, error) {
				if injected {
					return
				}
				injected = true
				current = e.softRowHook(t, r.ID)
				before = e.columns(t, r.ID)
			})
			_, err := e.send(p)
			if !injected {
				t.Fatal("late hook never ran")
			}
			e.assertNothingSent(t)
			e.assertRowUnchanged(t, r.ID, before)
			if after := storefix.ReadBusySendCounts(t, e.dbPath); after != counts {
				t.Error("stale guard persisted input/message/force records")
			}
			assertRowChanged(t, err, current)
		})
	}
}

// b.rho: the row guard is one-shot. A soft hook after the first byte cannot
// turn a partly sent request into ErrRowChanged or prevent remaining chunks.
func TestSendKeysNativeRowVersionOneShot(t *testing.T) {
	t.Parallel()
	e := newNativeSubmissionEnv(t)
	r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
	text := strings.Repeat("x", 1300)
	injected := false
	e.rec.AfterCall(tmux.CallSendText, func(tmuxfix.SocketCall, error) {
		if !injected {
			injected = true
			e.softRowHook(t, r.ID)
		}
	})
	res, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: text, IfRowVersion: ptr(r.Spawn.RowVersion)})
	if !injected {
		t.Fatal("post-write hook never ran")
	}
	if err != nil || res.Outcome != "submitted" {
		t.Fatalf("one-shot result: outcome=%s err=%v", res.Outcome, err)
	}
	assertOrdinaryWrites(t, e.killEnv, r, text)
}

// b.cqr: native readiness and committed input intents must not hide a rollout
// error, and a refusal after text must retain conservative delivery facts.
func TestSendKeysCodexTurnErrorDuringNativePreparation(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"readiness", "text intent", "after text"} {
		t.Run(at, func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			turn := codexfix.ErroredTurn
			path := codexfix.TempRolloutPath(t, turn.SessionID, true, turn.Started())
			spec := codexSpec(store.StateWaiting, agentAlive, false)
			spec.SessionID = turn.SessionID
			spec.Opts = append(spec.Opts, apitest.WithJsonlPath(path))
			r := e.seedRow(t, spec)
			complete := func() {
				if err := os.WriteFile(path, turn.Ended(), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch at {
			case "readiness":
				e.b.ready = func() (bool, error) { complete(); return true, nil }
			case "text intent":
				e.b.save = func(a *api.InputDeliveryAttempt) error {
					if a.Phase == "text_attempted" {
						complete()
					}
					return nil
				}
			case "after text":
				e.rec.AfterCall(tmux.CallSendText, func(tmuxfix.SocketCall, error) { complete() })
			}
			_, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: "2"})
			if at == "after text" {
				assertDeliveryError(t, err, "partial_input_unconfirmed", 1, false)
				if strings.Contains(err.Error(), "nothing was sent") {
					t.Fatalf("false pre-input claim: %v", err)
				}
			} else {
				assertOneName(t, err, "ErrCodexTurnErrored")
				e.assertNothingSent(t)
			}
			if at == "text intent" && (e.b.current.Phase != "text_attempted" || e.b.current.BytesAttempted != 1) {
				t.Fatalf("committed intent was rolled back: %+v", e.b.current)
			}
			e.assertNoCalls(t, tmux.CallSendKey, tmux.CallSendEnter)
		})
	}
}

func TestSendKeysChunkDrainExactSubmission(t *testing.T) {
	t.Parallel()
	// Native input on either uncovered provider retains submitted proof.
	for _, agent := range []string{"codex", "claude"} {
		t.Run(agent, func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			spec := codexSpec(store.StatePending, agentAlive, false)
			spec.SessionID = "native-" + newToken()
			spec.Opts = append(spec.Opts, apitest.WithAgent(agent), apitest.WithBusySendCapabilities(nil))
			r := e.seedRow(t, spec)
			payload := strings.Repeat("a", 511) + "🌍\r\n" + strings.Repeat("界", 6000)
			normalized := strings.ReplaceAll(payload, "\r", "")
			var readyAt time.Time
			readyPolls, zeroSamples := 0, 0
			e.b.ready = func() (bool, error) { readyPolls++; readyAt = e.clock.Now(); return readyPolls >= 3, nil }
			e.b.queue = func() (int, error) { zeroSamples++; return 0, nil }
			var lastWrite time.Time
			e.rec.AfterCall(tmux.CallSendText, func(c tmuxfix.SocketCall, _ error) {
				if e.b.current == nil || e.b.current.BytesAttempted < len(c.Text) || e.b.current.Phase != "text_attempted" {
					t.Fatal("text reached transport before durable intent")
				}
				if zeroSamples < 2 && !lastWrite.IsZero() || !lastWrite.IsZero() && e.clock.Now().Sub(lastWrite) < 40*time.Millisecond {
					t.Fatal("next chunk sent before two spaced empty queue samples")
				}
				if !utf8.ValidString(c.Text) || e.clock.Now().Before(readyAt) || readyPolls < 3 {
					t.Fatal("input before readiness or split UTF-8")
				}
				zeroSamples, lastWrite = 0, e.clock.Now()
			})
			e.rec.AfterCall(tmux.CallSendKey, func(tmuxfix.SocketCall, error) {
				if !e.b.current.EnterAttempted || e.b.current.Phase != "enter_attempted" || e.b.current.BytesAttempted != len(normalized) || zeroSamples < 2 {
					t.Fatal("Enter preceded durable intent or final drain")
				}
			})
			result, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: payload, AllowPending: true, DeliveryRequestID: "request-1"})
			want := api.SendKeysResult{RequestID: "request-1", Outcome: "submitted", SessionID: r.Spawn.SessionID, RecordID: "new-user-record", RecordSHA256: "record-hash"}
			wantJSON := fmt.Sprintf(`{"request_id":"request-1","outcome":"submitted","session_id":%q,"record_id":"new-user-record","record_sha256":"record-hash"}`, r.Spawn.SessionID)
			if err != nil || result != want || jsonOf(t, result) != wantJSON {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			assertOrdinaryWrites(t, e.killEnv, r, normalized)
		})
	}
}
func TestSendKeysReadinessRefusesBeforeInput(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"missing marker", "readiness query fails", "initial backlog", "terminal query fails", "typed Claude cooked terminal", "typed Claude missing SessionStart"} {
		t.Run(mode, func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			spec := codexSpec(store.StatePending, agentAlive, false)
			if strings.HasPrefix(mode, "typed Claude") {
				spec.Opts = agentRowOpts("claude", apitest.WithBusySendCapabilities(nil))
			}
			r := e.seedRow(t, spec)
			switch mode {
			case "typed Claude cooked terminal":
				e.env.Input = &capabilityDeliveryBackend{deliveryBackend: e.b, supported: false}
				e.rec.SetTerminalRaw(r.Socket, r.Spawn.Identity.PaneID, false)
				e.sessionStartsWhenPolled(t, r, nil)
			case "typed Claude missing SessionStart":
				e.env.Input = &capabilityDeliveryBackend{deliveryBackend: e.b, supported: false}
				e.rec.SetTerminalRaw(r.Socket, r.Spawn.Identity.PaneID, true)
			case "missing marker":
				e.b.ready = func() (bool, error) { return false, nil }
			case "readiness query fails":
				e.b.ready = func() (bool, error) { return false, fmt.Errorf("native readiness query failed") }
			case "initial backlog":
				e.b.queue = func() (int, error) { return 1, nil }
			case "terminal query fails":
				e.b.queue = func() (int, error) { return 0, fmt.Errorf("ioctl failed") }
			}
			_, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: true})
			assertDeliveryError(t, err, "not_started", 0, false)
			e.assertNothingSent(t)
			if e.b.current != nil {
				t.Fatal("attempt allocated before readiness")
			}
			if mode == "missing marker" && e.slept != 12*time.Second {
				t.Fatalf("readiness bound=%v", e.slept)
			}
			if strings.HasPrefix(mode, "typed Claude") && (e.slept <= 0 || e.slept > 12*time.Second) {
				t.Fatalf("fallback readiness wait=%v; want bounded by 12s", e.slept)
			}
		})
	}
}
func TestSendKeysUncertainTransportNeverReplays(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"text timeout", "drain timeout", "queue failure", "Enter timeout", "no evidence", "ambiguous evidence", "Enter intent save fails"} {
		t.Run(mode, func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			r := e.seedRow(t, codexSpec(store.StatePending, agentAlive, false))
			e.b.confirm = func(*api.InputDeliveryAttempt) (*api.InputDeliveryProof, error) { return nil, nil }
			switch mode {
			case "text timeout":
				e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailTimeout}, tmux.CallSendText)
			case "drain timeout", "queue failure":
				e.b.queue = func() (int, error) {
					if len(e.rec.SocketCallsOf(tmux.CallSendText)) == 0 {
						return 0, nil
					}
					if mode == "queue failure" {
						return 0, fmt.Errorf("ioctl")
					}
					return 128, nil
				}
			case "Enter timeout":
				e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailTimeout}, tmux.CallSendKey)
			case "ambiguous evidence":
				e.b.confirm = func(*api.InputDeliveryAttempt) (*api.InputDeliveryProof, error) {
					return nil, fmt.Errorf("two matching records")
				}
			case "Enter intent save fails":
				e.b.save = func(a *api.InputDeliveryAttempt) error {
					if a.EnterAttempted {
						return fmt.Errorf("fsync")
					}
					return nil
				}
			}
			p := api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: true, DeliveryRequestID: "same-request"}
			_, err := e.send(p)
			enter := mode == "Enter timeout" || mode == "no evidence" || mode == "ambiguous evidence" || mode == "Enter intent save fails"
			outcome := "partial_input_unconfirmed"
			if enter {
				outcome = "submission_unconfirmed"
			}
			d := assertDeliveryError(t, err, outcome, len(skpText), enter)
			if d.RequestID != p.DeliveryRequestID || !strings.Contains(err.Error(), "do not automatically replay text or Enter") {
				t.Fatalf("missing retry contract: %+v %v", d, err)
			}
			texts, enters := len(e.rec.SocketCallsOf(tmux.CallSendText)), len(ordinaryEnters(e.killEnv))
			wantEnters := 0
			if enter && mode != "Enter intent save fails" {
				wantEnters = 1
			}
			if texts != 1 || enters != wantEnters {
				t.Fatalf("initial attempt sent text=%d Enter=%d; want text=1 Enter=%d", texts, enters, wantEnters)
			}
			_, retryErr := e.send(p)
			if retryErr == nil || len(e.rec.SocketCallsOf(tmux.CallSendText)) != texts || len(ordinaryEnters(e.killEnv)) != enters {
				t.Fatalf("retry replayed uncertain input: %v", retryErr)
			}
			if mode == "Enter intent save fails" && enters != 0 {
				t.Fatal("Enter sent without durable intent")
			}
		})
	}
}
func TestSendKeysHookActivityCannotProveSubmission(t *testing.T) {
	t.Parallel()
	for _, state := range []string{store.StateWorking, store.StateAskUser, store.StateCheckPermission, store.StateEnded} {
		t.Run(state, func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			r := e.seedRow(t, codexSpec(store.StatePending, agentAlive, false))
			e.s.read = func(row api.Spawn) (api.Spawn, error) { row.State = state; return row, nil }
			e.b.confirm = func(*api.InputDeliveryAttempt) (*api.InputDeliveryProof, error) { return nil, nil }
			_, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: true})
			assertDeliveryError(t, err, "submission_unconfirmed", len(skpText), true)
			assertOrdinaryWrites(t, e.killEnv, r, skpText)
		})
	}
}
func TestSendKeysRequestReconciliation(t *testing.T) {
	t.Parallel()
	e := newNativeSubmissionEnv(t)
	r := e.seedRow(t, codexSpec(store.StatePending, agentAlive, false))
	p := api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: true, DeliveryRequestID: "original"}
	e.b.confirm = func(*api.InputDeliveryAttempt) (*api.InputDeliveryProof, error) { return nil, nil }
	_, err := e.send(p)
	assertDeliveryError(t, err, "submission_unconfirmed", len(skpText), true)
	e.b.confirm = nil
	result, err := e.send(p)
	if err != nil || result.RequestID != "original" || result.Outcome != "submitted" {
		t.Fatalf("late proof=%+v %v", result, err)
	}
	_, err = e.send(p)
	if err != nil {
		t.Fatal(err)
	}
	assertOrdinaryWrites(t, e.killEnv, r, skpText)
	p.DeliveryRequestID = "intentional-repeat"
	if _, err = e.send(p); err != nil {
		t.Fatal(err)
	}
	if len(e.rec.SocketCallsOf(tmux.CallSendText)) != 2 || len(ordinaryEnters(e.killEnv)) != 2 {
		t.Fatal("new ID did not submit the intentional repeat")
	}
	p.DeliveryRequestID = "original"
	if result, err = e.send(p); err != nil || result.RequestID != "original" {
		t.Fatalf("historical retry=%+v %v", result, err)
	}
	p.Text = "different text"
	_, err = e.send(p)
	assertDeliveryError(t, err, "not_started", 0, false)
	if len(ordinaryEnters(e.killEnv)) != 2 {
		t.Fatal("request collision submitted new input")
	}
}
func TestSendKeysConcurrentWriterRefuses(t *testing.T) {
	t.Parallel()
	e := newNativeSubmissionEnv(t)
	r := e.seedRow(t, codexSpec(store.StatePending, agentAlive, false))
	held, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	e.b.ready = func() (bool, error) { close(held); <-release; return true, nil }
	p := api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: true}
	go func() { _, err := e.send(p); done <- err }()
	<-held
	_, err := e.send(p)
	close(release)
	firstErr := <-done
	assertDeliveryError(t, err, "not_started", 0, false)
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	assertOrdinaryWrites(t, e.killEnv, r, skpText)
}

func TestSendKeysManualInterferenceBlocksAutomaticInput(t *testing.T) {
	t.Parallel()
	for _, unresolved := range []bool{false, true} {
		t.Run(fmt.Sprint(unresolved), func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			r := e.seedRow(t, codexSpec(store.StatePending, agentAlive, false))
			p := api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: true}
			if unresolved {
				e.b.confirm = func(*api.InputDeliveryAttempt) (*api.InputDeliveryProof, error) { return nil, nil }
				_, err := e.send(p)
				assertDeliveryError(t, err, "submission_unconfirmed", len(skpText), true)
			}
			request := ""
			if e.b.current != nil {
				request = e.b.current.RequestID
			}
			if _, err := e.send(api.SendKeysParams{InstanceID: r.ID, Key: "Escape", AllowPending: true}); err != nil {
				t.Fatal(err)
			}
			if !e.b.current.ManualInterference || request != "" && e.b.current.RequestID != request {
				t.Fatal("manual input erased the unresolved owner")
			}
			texts, enters := len(e.rec.SocketCallsOf(tmux.CallSendText)), len(ordinaryEnters(e.killEnv))
			if _, err := e.send(p); err == nil {
				t.Fatal("automatic input resumed after manual interference")
			}
			if texts != len(e.rec.SocketCallsOf(tmux.CallSendText)) || enters != len(ordinaryEnters(e.killEnv)) {
				t.Fatal("manual composer was replayed")
			}
		})
	}
}

func TestSendKeysLostLaunchStopsBeforeEnter(t *testing.T) {
	t.Parallel()
	e := newNativeSubmissionEnv(t)
	r := e.seedRow(t, codexSpec(store.StatePending, agentAlive, false))
	e.rec.RemoveSessionAfter(tmux.CallSendText, r.Socket, r.Session.ID)
	_, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: strings.Repeat("x", 1024), AllowPending: true})
	assertDeliveryError(t, err, "partial_input_unconfirmed", 512, false)
	if len(e.rec.SocketCallsOf(tmux.CallSendText)) != 1 || len(ordinaryEnters(e.killEnv)) != 0 {
		t.Fatal("input continued after launch ownership was lost")
	}
}

func TestSendKeysDrainResetsOnBacklog(t *testing.T) {
	t.Parallel()
	for _, queueDuration := range []time.Duration{0, 75 * time.Millisecond} {
		t.Run(queueDuration.String(), func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			r := e.seedRow(t, codexSpec(store.StatePending, agentAlive, false))
			// Initial-empty check, then a drain reset before each subsequent chunk/Enter.
			samples := []int{0, 0, 7, 0, 0, 0, 7, 0, 0}
			type sample struct {
				start, end time.Time
				queue      int
			}
			var calls []sample
			index := 0
			e.b.queue = func() (int, error) {
				if index >= len(samples) {
					t.Fatal("unexpected extra queue sample")
				}
				q := samples[index]
				index++
				start := e.clock.Now()
				e.clock.Advance(queueDuration)
				calls = append(calls, sample{start, e.clock.Now(), q})
				return q, nil
			}
			assertDrain := func(first, second int) {
				t.Helper()
				if len(calls) <= second || calls[first].queue != 0 || calls[second].queue != 0 || calls[second].start.Sub(calls[first].end) < 40*time.Millisecond {
					t.Fatalf("qualifying zeros were not separated after completed sample: %+v", calls)
				}
			}
			e.rec.AfterCall(tmux.CallSendText, func(_ tmuxfix.SocketCall, _ error) {
				if len(e.rec.SocketCallsOf(tmux.CallSendText)) == 2 {
					if index != 5 {
						t.Fatalf("second chunk before backlog reset/drain: %d samples", index)
					}
					assertDrain(3, 4)
				}
			})
			e.rec.AfterCall(tmux.CallSendKey, func(c tmuxfix.SocketCall, _ error) {
				if c.Key == "Enter" && index != len(samples) {
					t.Fatal("nonempty queue did not reset the drain samples")
				}
				if c.Key == "Enter" {
					assertDrain(7, 8)
				}
			})
			payload := strings.Repeat("x", 513)
			if _, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: payload, AllowPending: true}); err != nil {
				t.Fatal(err)
			}
			assertOrdinaryWrites(t, e.killEnv, r, payload)
		})
	}
}

func TestSendKeysReadinessWithFixedClockIsBounded(t *testing.T) {
	t.Parallel()
	e := newNativeSubmissionEnv(t)
	r := e.seedRow(t, codexSpec(store.StatePending, agentAlive, false))
	now := e.clock.Now()
	e.env.Relay.Now = func() time.Time { return now }
	polls := 0
	e.b.ready = func() (bool, error) { polls++; return false, nil }
	_, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: true})
	assertDeliveryError(t, err, "not_started", 0, false)
	if polls > 121 || e.slept > 12100*time.Millisecond {
		t.Fatalf("unbounded readiness: polls=%d sleep=%v", polls, e.slept)
	}
	e.assertNothingSent(t)
}

func TestSendKeysSlowQueueCannotSupplyDrainSpacing(t *testing.T) {
	t.Parallel()
	e := newNativeSubmissionEnv(t)
	r := e.seedRow(t, codexSpec(store.StatePending, agentAlive, false))
	// The injected clock advances inside Queue, but not between its calls.
	// Slow samples therefore cannot qualify as the required spaced zeros.
	e.env.Sleep = func(time.Duration) {}
	var lastEnd time.Time
	samples := 0
	e.b.queue = func() (int, error) {
		start := e.clock.Now()
		if samples > 1 && start.Sub(lastEnd) >= 40*time.Millisecond {
			t.Fatal("fixture unexpectedly supplied the required spacing")
		}
		e.clock.Advance(75 * time.Millisecond)
		lastEnd = e.clock.Now()
		samples++
		return 0, nil
	}
	_, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: skpText, AllowPending: true})
	assertDeliveryError(t, err, "partial_input_unconfirmed", len(skpText), false)
	if len(e.rec.SocketCallsOf(tmux.CallSendText)) != 1 || len(ordinaryEnters(e.killEnv)) != 0 {
		t.Fatal("slow queue calls satisfied spacing or caused replay")
	}
}
