package api_test

// sendkeys_paced_typing_test.go (b.vr5): on macOS a Claude pane lost the
// start of typed text longer than about 1 KiB, so send-keys typed a Claude
// typed row's fallback text in paced pieces. b.n9u also paces Linux Claude
// text over 512 bytes through 32 KiB. Other typed text retains b.ts6's
// literal/paste boundary. The macOS policy override is process-wide, so
// these tests are serial.

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// pacedSend is one send-keys call of these tests: the row's agent, pending
// (else fresh/established waiting), macOS override, text, no_enter, pane hash,
// the refusal wanted (nil: success) and the input steps wanted (inputSteps).
type pacedSend struct {
	name          string
	agent         string
	pending       bool
	established   bool
	paced         bool
	text          string
	noEnter       bool
	hash          string
	stopAfterText bool
	refused       error
	want          []string
}

// inputSteps is a send's input up to its first Enter: "capture" for the hash
// check's capture, "type <bytes>" or "paste <bytes>" per text call, "pause
// <d>" for the pauses between them (summed) and "Enter". texts are the
// nonempty text calls.
type inputSteps struct {
	texts []tmuxfix.SocketCall
	steps []string
	pause time.Duration
	enter bool
}

// add appends the pause taken since the last step, if any, then step, if any.
func (s *inputSteps) add(step string) {
	if s.pause > 0 {
		s.steps = append(s.steps, "pause "+s.pause.String())
		s.pause = 0
	}
	if step != "" {
		s.steps = append(s.steps, step)
	}
}

// recordInput records e's input steps through an after-call hook and e.env.Sleep.
func recordInput(t *testing.T, e *nativeSubmissionEnv) *inputSteps {
	t.Helper()
	s := &inputSteps{}
	e.rec.AfterCall(tmuxfix.AnyCall, func(c tmuxfix.SocketCall, err error) {
		if err != nil || s.enter {
			return
		}
		switch {
		case c.Call == tmux.CallCapture:
			s.add("capture")
		case c.Call == tmux.CallSendText:
			if c.Text == "" {
				return
			}
			kind := "type"
			if c.Paste {
				kind = "paste"
			}
			s.texts = append(s.texts, c)
			s.add(fmt.Sprintf("%s %d", kind, len(c.Text)))
		case len(s.texts) > 0 && (c.Call == tmux.CallSendEnter || c.Call == tmux.CallSendKey && c.Key == "Enter"):
			s.add("Enter")
			s.enter = true
		}
	})
	sleep := e.env.Sleep
	e.env.Sleep = func(d time.Duration) {
		if len(s.texts) > 0 && !s.enter {
			s.pause += d
		}
		sleep(d)
	}
	return s
}

// sendPaced uses an unsupported native launch and tc's macOS override. It fails
// unless the call succeeds, or is refused with tc.refused and types nothing,
// with tc.want's steps, every text call to the row's own pane, the text typed
// exactly once, and one Enter unless no_enter. A pending row reports
// SessionStart at its first terminal read and turn activity after Enter.
func sendPaced(t *testing.T, tc pacedSend) {
	t.Helper()
	t.Cleanup(api.SetClaudePacedTypingForTest(tc.paced))
	e := newNativeSubmissionEnv(t)
	state := store.StateWaiting
	if tc.pending {
		state = store.StatePending
	}
	spec := killRowSpec{State: state, Opts: agentRowOpts(tc.agent, apitest.WithBusySendCapabilities(nil))}
	if tc.established {
		spec.Opts = append(spec.Opts, apitest.WithTurnStarts(1))
	}
	freshClaude := tc.agent == store.AgentClaude && !tc.pending && !tc.established && !tc.noEnter && tc.hash == ""
	if freshClaude {
		spec.SessionID = "paced-session"
	}
	r := e.seedRow(t, spec)
	e.env.Input = &capabilityDeliveryBackend{deliveryBackend: e.b, supported: false}
	if tc.agent == store.AgentCodex && !tc.noEnter && tc.hash == "" {
		// b.jf1: preserve transport assertions with owned submission evidence.
		e.onceAfter(t, tmux.CallSendEnter, "owned submit", func() (bool, string) {
			a := storefix.ApplyAgentHook(t, e.st, r.ID, "UserPromptSubmit", "", storefix.HookAgent("codex"))
			return a.Applied, a.Reason
		})
	}
	if freshClaude {
		// b.7gi: these zero-turn waiting rows model the first send. Preserve
		// the exact transport assertions and supply its owned submit hook.
		e.rec.AfterCall(tmuxfix.AnyCall, func(c tmuxfix.SocketCall, err error) {
			if err == nil && (c.Call == tmux.CallSendEnter || c.Call == tmux.CallSendKey && c.Key == "Enter") {
				if err := fireClaudeHook(t, e.killEnv, r.ID, r.Spawn.SessionID, "UserPromptSubmit", map[string]any{"prompt": tc.text}, io.Discard); err != nil {
					t.Fatal(err)
				}
				row, err := e.st.GetSpawn(r.ID)
				if err != nil || row.TurnStarts != r.Spawn.TurnStarts+1 {
					t.Fatalf("owned prompt start after Enter: turns=%d err=%v", row.TurnStarts, err)
				}
			}
		})
	}
	if tc.pending {
		var started time.Time
		e.rec.SetTerminalRaw(r.Socket, r.Spawn.Identity.PaneID, false, true, true)
		e.sessionStartsWhenPolled(t, r, func() { started = e.clock.Now() })
		e.rec.AfterCall(tmux.CallSendText, func(tmuxfix.SocketCall, error) {
			row, err := e.st.GetSpawn(r.ID)
			if err != nil || row.State != store.StateWaiting || started.IsZero() || e.clock.Now().Sub(started) < 1500*time.Millisecond {
				t.Fatalf("input before SessionStart waiting and settle: row=%+v err=%v", row, err)
			}
		})
		e.s.read = func(row api.Spawn) (api.Spawn, error) { row.State = store.StateWorking; return row, nil }
	}
	in := recordInput(t, e)
	if tc.stopAfterText {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		e.env.Context = ctx
		e.rec.AfterCall(tmux.CallSendText, func(tmuxfix.SocketCall, error) { cancel() })
	}

	transport := &typedPasteTmux{Recorder: e.rec}
	result, err := api.SendKeys(e.s, transport, e.env, api.SendKeysParams{InstanceID: r.ID, Text: tc.text, NoEnter: tc.noEnter, AllowPending: tc.pending,
		ExpectPaneSHA256: tc.hash})

	text, enters := tc.text, map[bool]int{false: 1, true: 0}[tc.noEnter]
	if tc.stopAfterText {
		assertDeliveryError(t, err, "partial_input_unconfirmed", 512, false)
		text, enters = tc.text[:512], 0
	} else if tc.refused != nil {
		assertOneSentinel(t, err, tc.refused)
		d := assertDeliveryError(t, err, "not_started", 0, false)
		if d.Phase != "pre_input" || d.KeysSent {
			t.Fatalf("oversize refusal dispatched input: %+v", d)
		}
		text, enters = "", 0
	} else if err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if result != (api.SendKeysResult{}) || jsonOf(t, result) != `{}` {
		t.Errorf("fallback result=%+v; want empty result", result)
	}
	in.add("") // the pause after the last piece, which no_enter ends with
	if !slices.Equal(in.steps, tc.want) {
		t.Errorf("input steps = %q; want %q", in.steps, tc.want)
	}
	var typed string
	if got := len(e.rec.SocketCallsOf(tmux.CallSendText)); got != len(in.texts) {
		t.Errorf("text calls=%d; recorded %d before Enter: input was replayed", got, len(in.texts))
	}
	for _, c := range in.texts {
		if !utf8.ValidString(c.Text) {
			t.Errorf("text call split a UTF-8 rune")
		}
		if c.Socket != r.Socket || c.Target != r.Spawn.Identity.PaneID || tc.agent == store.AgentClaude && c.PressEnter {
			t.Errorf("text call to %s on %s; want the row's pane %s on %s", c.Target, c.Socket, r.Spawn.Identity.PaneID, r.Socket)
		}
		typed += c.Text
	}
	if typed != text {
		t.Errorf("typed %d bytes; want %d: the text sent, or nothing when refused", len(typed), len(text))
	}
	wantPastes := 0
	if len(in.texts) > 0 && in.texts[0].Paste {
		wantPastes = 1
	}
	if len(transport.enters) != wantPastes || transport.missingCheck {
		t.Fatalf("guarded paste calls=%d missing admission callback=%t; want %d guarded calls", len(transport.enters), transport.missingCheck, wantPastes)
	}
	if wantPastes == 1 {
		wantGates := []bool{false}
		if !tc.noEnter {
			wantGates = append(wantGates, true)
		}
		if transport.enters[0] != !tc.noEnter || !slices.Equal(transport.gates, wantGates) {
			t.Errorf("paste Enter=%v gates=%v; want Enter=%t gates=%v", transport.enters, transport.gates, !tc.noEnter, wantGates)
		}
	}
	if got := len(ordinaryEnters(e.killEnv)); got != enters {
		t.Errorf("Enter calls = %d; want %d", got, enters)
	}
	// b.sk9: literal Claude submit uses CSI-u, including paced text; paste,
	// empty input and other agents retain their existing named Enter.
	for _, c := range ordinaryEnters(e.killEnv) {
		wantBytes := ""
		if tc.agent == store.AgentClaude && len(in.texts) > 0 && !in.texts[0].Paste {
			wantBytes = tmux.CSIuEnter
		}
		if c.KeyBytes != wantBytes || c.Socket != r.Socket || c.Target != r.Spawn.Identity.PaneID {
			t.Errorf("Enter=%+v; want encoding=%q at %s on %s", c, wantBytes, r.Spawn.Identity.PaneID, r.Socket)
		}
	}
}

// oneCall is the steps of n bytes in one call of kind (type or paste), with
// Enter after it when enter.
func oneCall(kind string, n int, enter bool) []string {
	steps := []string{fmt.Sprintf("%s %d", kind, n)}
	if enter {
		steps = append(steps, "Enter")
	}
	return steps
}

// pacedSteps describes ASCII input's specified 512-byte pieces and pauses.
func pacedSteps(n int, enter bool) []string {
	var steps []string
	for n > 0 {
		piece := min(n, 512)
		n -= piece
		pause := "pause 100ms"
		if n == 0 && enter {
			pause = "pause 600ms"
		}
		steps = append(steps, fmt.Sprintf("type %d", piece), pause)
	}
	if enter {
		steps = append(steps, "Enter")
	}
	return steps
}

// b.n9u: false leaves Linux's bounded pacing enabled, including at both
// length edges; fresh/pending readiness and established delivery share it.
func TestSendKeysLinuxClaudePacedTyping(t *testing.T) {
	// Serial: it sets the process-wide paced-typing selection with api.SetClaudePacedTypingForTest.
	if runtime.GOOS != "linux" {
		t.Skip("Linux bounded Claude pacing; macOS policy is covered by the forced-policy tests")
	}
	for _, n := range []int{513, 1620, 16001, 32768} {
		text := strings.Repeat("s", n)
		if n == 1620 {
			text = strings.Repeat("a", 539) + "\n" + strings.Repeat("b", 539) + "\n" + strings.Repeat("c", 540)
		}
		for _, mode := range []string{"fresh", "established", "pending", "no_enter"} {
			t.Run(fmt.Sprintf("%d/%s", n, mode), func(t *testing.T) {
				sendPaced(t, pacedSend{agent: store.AgentClaude, text: text,
					pending: mode == "pending", established: mode == "established" || mode == "no_enter",
					noEnter: mode == "no_enter", want: pacedSteps(n, mode != "no_enter")})
			})
		}
	}
	for _, noEnter := range []bool{false, true} {
		for _, n := range []int{512, 32769} {
			t.Run(fmt.Sprintf("boundary_%d/no_enter_%t", n, noEnter), func(t *testing.T) {
				kind := "type"
				if n == 32769 {
					kind = "paste"
				}
				sendPaced(t, pacedSend{agent: store.AgentClaude, text: strings.Repeat("s", n),
					established: true, noEnter: noEnter, want: oneCall(kind, n, !noEnter)})
			})
		}
	}
}

// b.n9u: forcing the macOS policy preserves its oversize refusal on Linux too.
func TestSendKeysPacedTypingMacOSOversize(t *testing.T) {
	// Serial: it sets the process-wide paced-typing selection with api.SetClaudePacedTypingForTest.
	for _, noEnter := range []bool{false, true} {
		t.Run(fmt.Sprintf("no_enter_%t", noEnter), func(t *testing.T) {
			sendPaced(t, pacedSend{agent: store.AgentClaude, paced: true,
				text: strings.Repeat("s", 32769), noEnter: noEnter, refused: api.ErrSubmissionUnconfirmed})
		})
	}
}

// b.n9u: a dialog after one Linux-selected piece stops all later input.
// Following the refusal's read-pane advice inspects without replay or Enter.
func TestSendKeysLinuxClaudePacedTypingLateDialog(t *testing.T) {
	// Serial: it sets the process-wide paced-typing selection with api.SetClaudePacedTypingForTest.
	if runtime.GOOS != "linux" {
		t.Skip("late dialog on Linux's bounded Claude pacing selection")
	}
	t.Cleanup(api.SetClaudePacedTypingForTest(false))
	e := newNativeSubmissionEnv(t)
	r := e.seedRow(t, killRowSpec{State: store.StateWaiting, Opts: agentRowOpts(store.AgentClaude,
		apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1))})
	e.env.Input = noJournalDeliveryBackend{}
	text := strings.Repeat("a", 512) + strings.Repeat("b", 1108)
	in := watchPaneInput(e.killEnv, r.Spawn.Identity.PaneID, false)
	steps := recordInput(t, e)
	dialog := false
	e.rec.AfterCall(tmux.CallSendText, func(tmuxfix.SocketCall, error) { dialog = true })
	e.s.reread = func(row api.Spawn) (api.Spawn, error) {
		if dialog {
			row.State = store.StateAskUser
		}
		return row, nil
	}
	_, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: text})
	d := assertDeliveryError(t, err, "partial_input_unconfirmed", 512, false)
	if d.Phase != "text_attempted" || !d.KeysSent || d.RowState != store.StateAskUser {
		t.Fatalf("late dialog lost partial-input facts: %+v", d)
	}
	steps.add("")
	if !slices.Equal(steps.steps, []string{"type 512", "pause 100ms"}) {
		t.Errorf("input steps=%q; want only the first piece and its pause", steps.steps)
	}
	adviceAssertAdvice(t, err, api.ErrSubmissionUnconfirmed, "read-pane before sending again, and do not resend the text blindly")
	pane, readErr := e.readPaneClient(t, api.ReadPaneParams{InstanceID: r.ID})
	if readErr != nil || pane.Pane != text[:512] {
		t.Fatalf("inspection after partial input: bytes=%d err=%v; want first 512 bytes", len(pane.Pane), readErr)
	}
	calls := e.rec.SocketCallsOf(tmux.CallSendText)
	if len(calls) != 1 || calls[0].Text != text[:512] || calls[0].Paste || calls[0].PressEnter ||
		calls[0].Socket != r.Socket || calls[0].Target != r.Spawn.Identity.PaneID ||
		len(ordinaryEnters(e.killEnv)) != 0 || len(in.submitted) != 0 || in.box != text[:512] {
		t.Fatal("late dialog or its read-pane inspection typed more than the first piece or submitted input")
	}
}

// TestSendKeysPacedTypingLeavesOtherSendsAlone (b.vr5): with the macOS
// selection on, Codex and Cursor rows keep one text call with no pause:
// Codex's paste, otherwise typed text, Enter after it unless no_enter. (Paced
// typing applies only to uncovered Claude rows.)
func TestSendKeysPacedTypingLeavesOtherSendsAlone(t *testing.T) {
	// Serial: it sets the process-wide paced-typing selection with api.SetClaudePacedTypingForTest.
	long := strings.Repeat("s", 1023)
	defaultClaude := oneCall("type", 1023, true)
	if runtime.GOOS == "linux" {
		defaultClaude = pacedSteps(1023, true)
	}
	for _, tc := range []pacedSend{
		{name: "typed Claude paced", agent: store.AgentClaude, paced: true, text: long, want: []string{"type 512", "pause 100ms", "type 511", "pause 600ms", "Enter"}},
		{name: "typed Claude no_enter", agent: store.AgentClaude, paced: true, text: long, noEnter: true, want: []string{"type 512", "pause 100ms", "type 511", "pause 100ms"}},
		{name: "typed Claude default policy", agent: store.AgentClaude, text: long, want: defaultClaude},
		{name: "typed Claude pending", agent: store.AgentClaude, pending: true, paced: true, text: long, want: []string{"type 512", "pause 100ms", "type 511", "pause 600ms", "Enter"}},
		{name: "typed Claude partial", agent: store.AgentClaude, paced: true, text: long, stopAfterText: true, want: []string{"type 512", "pause 100ms"}},
		{name: "codex", agent: store.AgentCodex, paced: true, text: long, want: oneCall("paste", 1023, true)},
		{name: "codex no_enter", agent: store.AgentCodex, paced: true, text: long, noEnter: true, want: oneCall("type", 1023, false)},
		{name: "cursor", agent: store.AgentCursor, paced: true, text: long, want: oneCall("type", 1023, true)},
		{name: "cursor no_enter", agent: store.AgentCursor, paced: true, text: long, noEnter: true, want: oneCall("type", 1023, false)},
	} {
		t.Run(tc.name, func(t *testing.T) { sendPaced(t, tc) })
	}
}

// b.rho TR1: the paced transport checks the caller version before its first
// piece only. A same-state hook after that piece permits the remaining text.
func TestSendKeysPacedTypingRowVersion(t *testing.T) {
	// Serial: the paced-typing selection is process-wide.
	t.Cleanup(api.SetClaudePacedTypingForTest(true))
	text := strings.Repeat("s", 1023)
	for _, mode := range []string{"omitted", "match", "before input", "after first piece"} {
		t.Run(mode, func(t *testing.T) {
			e := newNativeSubmissionEnv(t)
			e.rowAgent = store.AgentClaude
			r := e.seedRow(t, killRowSpec{State: store.StateWaiting, Opts: agentRowOpts(store.AgentClaude,
				apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(1))})
			e.env.Input = noJournalDeliveryBackend{}
			params := api.SendKeysParams{InstanceID: r.ID, Text: text}
			if mode != "omitted" {
				params.IfRowVersion = ptr(r.Spawn.RowVersion)
			}
			in := recordInput(t, e)
			at := tmux.CallListPanes
			if mode == "after first piece" {
				at = tmux.CallSendText
			}
			injected := false
			current := r.Spawn
			columns := e.columns(t, r.ID)
			e.rec.AfterCall(at, func(tmuxfix.SocketCall, error) {
				if !injected && mode != "match" {
					injected = true
					current = e.softRowHook(t, r.ID)
					columns = e.columns(t, r.ID)
				}
			})
			_, err := e.send(params)
			if mode != "match" && !injected {
				t.Fatal("selected hook boundary was not reached")
			}
			e.assertRowUnchanged(t, r.ID, columns)
			if mode == "before input" {
				e.assertNothingSent(t)
				assertRowChanged(t, err, current)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			in.add("")
			want := []string{"type 512", "pause 100ms", "type 511", "pause 600ms", "Enter"}
			if !slices.Equal(in.steps, want) {
				t.Errorf("input steps = %q; want %q", in.steps, want)
			}
			assertInputWrites(t, e.killEnv, r, text)
		})
	}
}

// b.ts6, b.n9u: preserve unpaced literal/paste thresholds and Linux Claude's
// bounded paced range, including no_enter and oversized UTF-8 paste payloads.
func TestSendKeysTypedTextTransport(t *testing.T) {
	// Serial: it sets the process-wide paced-typing selection with api.SetClaudePacedTypingForTest.
	for _, agent := range []string{store.AgentClaude, store.AgentCursor, store.AgentDroid} {
		for _, tc := range []struct {
			name string
			text string
			kind string
		}{
			{"short", "small prompt", "type"},
			{"8192", strings.Repeat("s", 8192), "type"},
			{"16000", strings.Repeat("s", 16000), "type"},
			{"16001", strings.Repeat("s", 16001), "paste"},
			{"17000", strings.Repeat("s", 17000), "paste"},
			{"65553_utf8", strings.Repeat("界", 21851), "paste"},
		} {
			for _, noEnter := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/no_enter_%t", agent, tc.name, noEnter), func(t *testing.T) {
					want := oneCall(tc.kind, len(tc.text), !noEnter)
					// b.n9u: only Linux Claude's bounded range changes transport.
					if runtime.GOOS == "linux" && agent == store.AgentClaude && len(tc.text) > 512 && len(tc.text) <= 32768 {
						want = pacedSteps(len(tc.text), !noEnter)
					}
					sendPaced(t, pacedSend{agent: agent, text: tc.text, noEnter: noEnter, want: want})
				})
			}
		}
	}
}
