package api_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.4im: typed Claude preserves command-shaped input; these fixtures do not
// interpret Claude Code's shell/slash commands or execute the supplied text.
func TestSendKeysTypedClaudeCommandText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		working    bool
	}{
		{name: "idle", text: "!printf AD_BANG_OK"},
		{name: "spaces", text: "  !printf AD_BANG_OK"},
		{name: "tab", text: "\t!printf AD_BANG_OK"},
		{name: "bare", text: "!"},
		{name: "multiline", text: "!printf AD_BANG_OK\nprintf AD_SECOND_LINE"},
		{name: "ordinary", text: "Reply with the literal token AD!OK"},
		{name: "mid_turn", text: "!printf AD_MID_TURN", working: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			e.env.Input = nil
			state := store.StateWaiting
			if tc.working {
				state = store.StateWorking
			}
			r := e.seedRow(t, killRowSpec{State: state, SessionID: "typed-session", Opts: []apitest.SpawnOption{
				apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1),
			}})
			res, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: tc.text})
			t.Logf("send-keys result=%s error=%v", jsonOf(t, res), err)
			if err != nil || jsonOf(t, res) != "{}" {
				t.Fatalf("typed command result=%+v error=%v", res, err)
			}
			assertInputWrites(t, e.killEnv, r, tc.text)
			assertTypedClaudeCommandReads(t, e, r.ID, state)
			row, err := e.st.GetSpawn(r.ID)
			if err != nil || row.TurnStarts != 1 {
				t.Fatalf("send fabricated a turn start: turns=%d error=%v", row.TurnStarts, err)
			}
		})
	}
}

// b.4im: fresh command-shaped input has the same owned-start evidence rule
// as other text. A synthetic start/Stop is not proof of provider execution.
func TestSendKeysFreshClaudeCommands(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"!printf AD_BANG_OK", "/help"} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			for _, proof := range []string{"no_start", "fast_stop"} {
				t.Run(proof, func(t *testing.T) {
					t.Parallel()
					e := newNativeSubmissionEnv(t)
					e.env.Input = nil
					r := e.seedRow(t, killRowSpec{State: store.StateWaiting, SessionID: "command-session", Opts: []apitest.SpawnOption{
						apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil),
					}})
					if proof == "fast_stop" {
						e.rec.AfterCall(tmux.CallSendKey, func(c tmuxfix.SocketCall, err error) {
							if err != nil || c.Key != "Enter" {
								return
							}
							for _, event := range []string{"UserPromptSubmit", "Stop"} {
								if err := fireClaudeHook(t, e.killEnv, r.ID, r.Spawn.SessionID, event, nil, io.Discard); err != nil {
									t.Fatal(err)
								}
							}
						})
					}
					res, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: text})
					t.Logf("send-keys result=%s error=%v details=%+v", jsonOf(t, res), err, api.ErrDetails(err))
					if jsonOf(t, res) != "{}" {
						t.Fatalf("fallback result=%+v; want empty result", res)
					}
					var starts int64
					if proof == "fast_stop" {
						starts = 1
						if err != nil {
							t.Fatal(err)
						}
					} else {
						assertSubmissionUnconfirmed(t, err, store.StateWaiting)
					}
					assertInputWrites(t, e.killEnv, r, text)
					assertTypedClaudeCommandReads(t, e, r.ID, store.StateWaiting)
					row, err := e.st.GetSpawn(r.ID)
					if err != nil || row.TurnStarts != starts {
						t.Fatalf("owned starts=%d; want %d; error=%v", row.TurnStarts, starts, err)
					}
				})
			}
		})
	}
}

// b.4im: AD follows lifecycle hooks during a long command-shaped exercise,
// never inferring command execution or completion from time or typed text.
func TestSendKeysTypedClaudeCommandLifecycle(t *testing.T) {
	t.Parallel()
	for _, activity := range []string{"no_hooks", "reported_activity"} {
		t.Run(activity, func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			e.env.Input = nil
			r := e.seedRow(t, killRowSpec{State: store.StateWaiting, SessionID: "long-command-session", Opts: []apitest.SpawnOption{
				apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1),
			}})
			const text = "!printf AD_BANG_START; read -r release; printf AD_BANG_END"
			res, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: text})
			t.Logf("send-keys result=%s error=%v", jsonOf(t, res), err)
			if err != nil || jsonOf(t, res) != "{}" {
				t.Fatalf("long command-shaped input result=%+v error=%v", res, err)
			}
			assertInputWrites(t, e.killEnv, r, text)
			assertTypedClaudeCommandReads(t, e, r.ID, store.StateWaiting)
			state := store.StateWaiting
			if activity == "reported_activity" {
				if err := fireClaudeHook(t, e.killEnv, r.ID, r.Spawn.SessionID, "UserPromptSubmit", nil, io.Discard); err != nil {
					t.Fatal(err)
				}
				state = store.StateWorking
			}
			e.clock.Advance(time.Minute)
			assertTypedClaudeCommandReads(t, e, r.ID, state)
			if activity == "reported_activity" {
				if err := fireClaudeHook(t, e.killEnv, r.ID, r.Spawn.SessionID, "Stop", nil, io.Discard); err != nil {
					t.Fatal(err)
				}
			}
			assertTypedClaudeCommandReads(t, e, r.ID, store.StateWaiting)
		})
	}
}

// These public reads must not submit more input while inspecting uncertainty.
func assertTypedClaudeCommandReads(t *testing.T, e *nativeSubmissionEnv, id, state string) {
	t.Helper()
	client, _ := e.client(t)
	before := len(e.rec.SocketCalls())
	get, err := client.Get(id)
	if err != nil || get.State != state {
		t.Fatalf("get state=%s error=%v; want %s", get.State, err, state)
	}
	assertBusyPublic(t, get, store.BusySendNotCovered)
	status, err := client.Status(id)
	if err != nil || status.State != state {
		t.Fatalf("status state=%s error=%v; want %s", status.State, err, state)
	}
	t.Logf("get state=%s busy_send=%s; status state=%s", get.State, get.BusySend, status.State)
	for _, call := range e.rec.SocketCalls()[before:] {
		switch call.Call {
		case tmux.CallSendText, tmux.CallSendKey, tmux.CallSendEnter:
			t.Fatalf("inspection sent input: %+v", call)
		}
	}
}

// b.7gi: fresh fallback sends need owned submission evidence.
func TestSendKeysFreshClaudeProof(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"fast_stop", "no_start", "working_without_start", "session_changed", "launch_changed", "life_changed", "cancelled", "deadline", "established", "manual"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			e.env.Input = nil
			opts := []apitest.SpawnOption{apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil)}
			if name == "established" {
				opts = append(opts, apitest.WithTurnStarts(1))
			}
			r := e.seedRow(t, killRowSpec{State: store.StateWaiting, SessionID: "fresh-session", Opts: opts})
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			e.env.Context = ctx
			deadline, _ := ctx.Deadline()
			if name == "fast_stop" {
				e.rec.AfterCall(tmux.CallSendKey, func(c tmuxfix.SocketCall, err error) {
					if err != nil || c.Key != "Enter" {
						return
					}
					for _, event := range []string{"UserPromptSubmit", "Stop"} {
						if err := fireClaudeHook(t, e.killEnv, r.ID, r.Spawn.SessionID, event, nil, io.Discard); err != nil {
							t.Fatal(err)
						}
					}
				})
			}
			e.s.read = func(row api.Spawn) (api.Spawn, error) {
				switch name {
				case "working_without_start":
					row.State = store.StateWorking
				case "session_changed":
					row.TurnStarts++
					row.SessionID = "other"
				case "launch_changed":
					row.TurnStarts++
					row.Identity.Token = "other"
				case "life_changed":
					row.TurnStarts++
					row.LifeNumber++
				case "cancelled":
					row.TurnStarts++
					cancel()
				case "deadline":
					row.TurnStarts++
					e.clock.Advance(deadline.Sub(e.clock.Now()))
				}
				return row, nil
			}
			p := api.SendKeysParams{InstanceID: r.ID, Text: skpText, NoEnter: name == "manual"}
			res, err := api.SendKeys(e.s, e.rec, e.env, p)
			success := name == "fast_stop" || name == "established" || name == "manual"
			if success {
				if err != nil || jsonOf(t, res) != "{}" {
					t.Fatalf("result=%+v err=%v", res, err)
				}
				if name == "fast_stop" {
					row, err := e.st.GetSpawn(r.ID)
					if err != nil || row.TurnStarts != 1 || row.State != store.StateWaiting {
						t.Fatalf("owned turn: turns=%d state=%s err=%v", row.TurnStarts, row.State, err)
					}
				}
			} else {
				state := store.StateWaiting
				if name == "working_without_start" {
					state = store.StateWorking
				}
				assertSubmissionUnconfirmed(t, err, state)
			}
			if len(e.rec.SocketCallsOf(tmux.CallSendText)) != 1 {
				t.Fatal("text replay or no text")
			}
			want := 1
			if name == "manual" {
				want = 0
			}
			if len(ordinaryEnters(e.killEnv)) != want {
				t.Fatal("unexpected Enter count")
			}
			if name == "established" && len(e.rec.SocketCallsOf(tmux.CallPaneTerminal)) != 0 {
				t.Fatal("parity path gained readiness")
			}
			if name == "manual" && len(e.rec.SocketCallsOf(tmux.CallPaneTerminal)) != 2 {
				t.Fatal("fresh no_enter needs initial and final readiness reads")
			}
		})
	}
}

// b.ek4: fresh waiting sends need time for the first owned turn start too.
func TestSendKeysFreshClaudeLateHookActivity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		delay   time.Duration
		confirm bool
	}{
		{500 * time.Millisecond, true},
		{1900 * time.Millisecond, true},
		{2500 * time.Millisecond, true},
		{3500 * time.Millisecond, true},
		{5 * time.Second, true},
		{7850 * time.Millisecond, true},
		{9900 * time.Millisecond, true},
		{10100 * time.Millisecond, false},
	}
	for _, tc := range cases {
		t.Run(tc.delay.String(), func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			e.env.Input = nil
			r := e.seedRow(t, killRowSpec{State: store.StateWaiting, SessionID: "fresh-session", Opts: []apitest.SpawnOption{
				apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil),
			}})
			e.env.Sleep = e.clock.Advance
			var sentAt time.Time
			e.s.read = func(row api.Spawn) (api.Spawn, error) {
				if sentAt.IsZero() {
					sentAt = e.clock.Now()
				}
				if e.clock.Now().Sub(sentAt) >= tc.delay {
					row.TurnStarts++
				}
				return row, nil
			}
			result, err := api.SendKeys(e.s, e.rec, e.env, api.SendKeysParams{InstanceID: r.ID, Text: skpText})
			if tc.confirm {
				if err != nil {
					t.Errorf("owned turn start %v after Enter: %v; want success", tc.delay, err)
				}
				if got := jsonOf(t, result); got != "{}" {
					t.Errorf("result = %s; want {}", got)
				}
			} else {
				assertSubmissionUnconfirmed(t, err, store.StateWaiting)
			}
			assertInputWrites(t, e.killEnv, r, skpText)
			if writes := e.rec.SocketCallsOf(tmux.CallSendText); len(writes) != 1 {
				t.Errorf("text writes = %+v; want exactly one", writes)
			}
		})
	}
}

func TestSendKeysFreshClaudeRefusalAndRetry(t *testing.T) {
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
			r := e.seedRow(t, killRowSpec{State: store.StateWaiting, SessionID: "retry-session", Opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil)}})
			e.rec.SetTerminalRaw(r.Socket, r.Spawn.Identity.PaneID, false)
			start := e.clock.Now()
			p := api.SendKeysParams{InstanceID: r.ID, Text: skpText, NoEnter: noEnter}
			_, err := api.SendKeys(e.s, e.rec, e.env, p)
			d, ok := api.ErrDetails(err).(api.SubmissionUnconfirmedDetails)
			want := api.SubmissionUnconfirmedDetails{Outcome: "not_started", Phase: "pre_input", RowState: store.StateWaiting, Reason: "the agent's terminal did not take raw input within 12 seconds; nothing was typed, so the same send-keys can be retried later"}
			if !errors.Is(err, api.ErrSubmissionUnconfirmed) || !ok || d != want {
				t.Fatalf("pre-input refusal: %v %+v; want %+v", err, d, want)
			}
			if len(e.rec.SocketCallsOf(tmux.CallSendText)) != 0 || len(ordinaryEnters(e.killEnv)) != 0 {
				t.Fatal("input before readiness")
			}
			if elapsed := e.clock.Now().Sub(start); elapsed < 12*time.Second || elapsed > 12*time.Second+time.Millisecond {
				t.Fatalf("readiness allowance with nanosecond tmux costs: %v", elapsed)
			}
			// Follow the pre-input advice literally: clear the condition and send once.
			e.rec.SetTerminalRaw(r.Socket, r.Spawn.Identity.PaneID, true)
			e.rec.AfterCall(tmux.CallSendKey, func(c tmuxfix.SocketCall, err error) {
				if err == nil && c.Key == "Enter" {
					if err := fireClaudeHook(t, e.killEnv, r.ID, r.Spawn.SessionID, "UserPromptSubmit", nil, io.Discard); err != nil {
						t.Fatal(err)
					}
				}
			})
			start = e.clock.Now()
			res, err := api.SendKeys(e.s, e.rec, e.env, p)
			if err != nil || jsonOf(t, res) != "{}" {
				t.Fatalf("retry result=%+v error=%v", res, err)
			}
			wantEnters := 1
			if noEnter {
				wantEnters = 0
			}
			calls := e.rec.SocketCallsOf(tmux.CallSendText)
			if len(calls) != 1 || calls[0].Text != p.Text || len(ordinaryEnters(e.killEnv)) != wantEnters {
				t.Fatal("retry did not type exactly once")
			}
			if elapsed := e.clock.Now().Sub(start); elapsed < 1500*time.Millisecond || elapsed > 1501*time.Millisecond {
				t.Fatalf("retry settle (no proof wait for no_enter): %v", elapsed)
			}
			row, err := e.st.GetSpawn(r.ID)
			if err != nil || row.TurnStarts != int64(wantEnters) {
				t.Fatalf("owned turn starts=%d want=%d err=%v", row.TurnStarts, wantEnters, err)
			}
		})
	}
}

func TestSendKeysFreshClaudePreparationChanged(t *testing.T) {
	t.Parallel()
	for _, noEnter := range []bool{false, true} {
		shape := "text_enter"
		if noEnter {
			shape = "no_enter"
		}
		t.Run(shape, func(t *testing.T) {
			t.Parallel()
			for _, name := range []string{"session", "turn", "state", "launch", "cancel", "deadline"} {
				t.Run(name, func(t *testing.T) {
					e := newNativeSubmissionEnv(t)
					e.env.Input = nil
					r := e.seedRow(t, killRowSpec{State: store.StateWaiting, SessionID: "fresh-session", Opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil)}})
					ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
					defer cancel()
					e.env.Context = ctx
					deadline, _ := ctx.Deadline()
					done := false
					e.rec.AfterCall(tmux.CallPaneTerminal, func(_ tmuxfix.SocketCall, _ error) {
						if done {
							return
						}
						done = true
						switch name {
						case "cancel":
							cancel()
						case "deadline":
							e.clock.Advance(deadline.Sub(e.clock.Now()))
						case "session":
							apitest.ApplyAgentHook(t, e.dbPath, r.ID, "SessionStart", "other")
						case "state":
							e.s.reread = func(row api.Spawn) (api.Spawn, error) { row.State = store.StateWorking; return row, nil }
						case "launch":
							e.s.reread = func(row api.Spawn) (api.Spawn, error) { row.Identity.Token = "other"; return row, nil }
						case "turn":
							if err := fireClaudeHook(t, e.killEnv, r.ID, r.Spawn.SessionID, "UserPromptSubmit", nil, io.Discard); err != nil {
								t.Fatal(err)
							}
							if err := fireClaudeHook(t, e.killEnv, r.ID, r.Spawn.SessionID, "Stop", nil, io.Discard); err != nil {
								t.Fatal(err)
							}
							row, err := e.st.GetSpawn(r.ID)
							if err != nil || row.TurnStarts != 1 || row.State != store.StateWaiting {
								t.Fatalf("owned turn completed: turns=%d state=%s err=%v", row.TurnStarts, row.State, err)
							}
						}
					})
					_, err := api.SendKeys(e.s, e.rec, e.env, api.SendKeysParams{InstanceID: r.ID, Text: skpText, NoEnter: noEnter})
					d, ok := api.ErrDetails(err).(api.SubmissionUnconfirmedDetails)
					if !errors.Is(err, api.ErrSubmissionUnconfirmed) || !ok || d.Outcome != "not_started" || d.Phase != "pre_input" || d.KeysSent || d.BytesAttempted != 0 || d.EnterMayHaveBeenSent || d.SubmissionConfirmed {
						t.Fatalf("changed preparation: %v %+v", err, d)
					}
					if len(e.rec.SocketCallsOf(tmux.CallSendText)) != 0 || len(ordinaryEnters(e.killEnv)) != 0 {
						t.Fatal("input after changed preparation")
					}
				})
			}
		})
	}
}

// b.7gi A1: no_enter does not consume freshness or promise a submission.
func TestSendKeysFreshClaudeRepeatedNoEnter(t *testing.T) {
	t.Parallel()
	e := newNativeSubmissionEnv(t)
	e.env.Input = nil
	r := e.seedRow(t, killRowSpec{State: store.StateWaiting, SessionID: "repeat-session", Opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil)}})
	for i, text := range []string{"first ", "second"} {
		start := e.clock.Now()
		reads := len(e.rec.SocketCallsOf(tmux.CallPaneTerminal))
		res, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: text, NoEnter: true})
		if err != nil || jsonOf(t, res) != "{}" {
			t.Fatalf("no_enter result=%+v err=%v", res, err)
		}
		if elapsed := e.clock.Now().Sub(start); elapsed < 1500*time.Millisecond || elapsed > 1501*time.Millisecond {
			t.Fatalf("call %d settle=%v", i, elapsed)
		}
		if len(e.rec.SocketCallsOf(tmux.CallPaneTerminal))-reads != 2 {
			t.Fatal("each fresh no_enter needs initial and final raw reads")
		}
		calls := e.rec.SocketCallsOf(tmux.CallSendText)
		if len(calls) != i+1 || calls[i].Text != text || calls[i].Socket != r.Socket || calls[i].Target != r.Spawn.Identity.PaneID || calls[i].PressEnter || len(ordinaryEnters(e.killEnv)) != 0 {
			t.Fatalf("no_enter transport=%+v", calls)
		}
		row, err := e.st.GetSpawn(r.ID)
		if err != nil || row.TurnStarts != 0 || row.State != store.StateWaiting {
			t.Fatalf("no_enter changed freshness: turns=%d state=%s err=%v", row.TurnStarts, row.State, err)
		}
	}
	// An explicit key Enter keeps its existing transport-only contract, even
	// on a cooked terminal with no owned turn start or submission evidence.
	e.rec.SetTerminalRaw(r.Socket, r.Spawn.Identity.PaneID, false)
	reads, slept := len(e.rec.SocketCallsOf(tmux.CallPaneTerminal)), e.slept
	res, err := e.send(api.SendKeysParams{InstanceID: r.ID, Key: "Enter"})
	if err != nil || jsonOf(t, res) != "{}" || len(ordinaryEnters(e.killEnv)) != 1 || len(e.rec.SocketCallsOf(tmux.CallSendText)) != 2 || reads != len(e.rec.SocketCallsOf(tmux.CallPaneTerminal)) || e.slept != slept {
		t.Fatalf("key path changed: result=%+v err=%v", res, err)
	}
	row, err := e.st.GetSpawn(r.ID)
	if err != nil || row.TurnStarts != 0 || row.State != store.StateWaiting {
		t.Fatalf("key fixture supplied unexpected proof: turns=%d state=%s err=%v", row.TurnStarts, row.State, err)
	}
}

func TestSendKeysFreshClaudeNoEnterParity(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"empty", "normalized_empty", "pending", "established", "hash", "codex", "cursor"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newNativeSubmissionEnv(t)
			e.env.Input = nil
			agent, state := store.AgentClaude, store.StateWaiting
			switch name {
			case "pending":
				state = store.StatePending
			case "codex":
				agent = store.AgentCodex
			case "cursor":
				agent = store.AgentCursor
			}
			opts := []apitest.SpawnOption{apitest.WithAgent(agent), apitest.WithBusySendCapabilities(nil)}
			if name == "established" {
				opts = append(opts, apitest.WithTurnStarts(1))
			}
			r := e.seedRow(t, killRowSpec{State: state, Opts: opts})
			p := api.SendKeysParams{InstanceID: r.ID, Text: "manual text", NoEnter: true, AllowPending: name == "pending"}
			switch name {
			case "empty":
				p.Text = ""
			case "normalized_empty":
				p.Text = "\r"
			case "hash":
				p.ExpectPaneSHA256 = api.PaneSHA256("")
			}
			e.rec.SetTerminalRaw(r.Socket, r.Spawn.Identity.PaneID, false)
			res, err := e.send(p)
			if name == "empty" || name == "normalized_empty" {
				if !errors.Is(err, api.ErrInvalidFlags) || api.ErrDetails(err) != nil || len(e.rec.SocketCalls()) != 0 {
					t.Fatalf("empty no_enter: err=%v calls=%+v", err, e.rec.SocketCalls())
				}
			} else {
				if err != nil || jsonOf(t, res) != "{}" {
					t.Fatalf("parity result=%+v err=%v", res, err)
				}
				calls := e.rec.SocketCallsOf(tmux.CallSendText)
				if len(calls) != 1 || calls[0].Text != p.Text || calls[0].Socket != r.Socket || calls[0].Target != r.Spawn.Identity.PaneID || calls[0].PressEnter {
					t.Fatalf("no_enter transport=%+v", calls)
				}
			}
			if len(e.rec.SocketCallsOf(tmux.CallPaneTerminal)) != 0 || len(ordinaryEnters(e.killEnv)) != 0 || e.slept != 0 {
				t.Fatal("no_enter parity gained readiness, Enter or proof")
			}
		})
	}
}
