package realtmux_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/probe"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// Send keys (SRD SR-2.1 "Text" row, SR-20.7; WD 2026-09-29b): the production
// SendKeysPane ends tmux's options with "--", so a text that starts with "-"
// is typed literally and never read as a send-keys flag.

// sendKeysCapLines is how many pane lines the capture reads (the whole
// visible pane).
const sendKeysCapLines = 24

// TestSendKeysDashTextsArriveLiterally sends "-x", "--" and "-l", each with
// Enter, through the production SendKeysPane into a pane running cat -, and
// checks both calls succeed silently and the pane then shows exactly the text
// twice (the tty's echo and cat's copy) and nothing else.
func TestSendKeysDashTextsArriveLiterally(t *testing.T) {
	rt := newRealTmux(t)
	for _, text := range []string{"-x", "--", "-l"} {
		t.Run(text, func(t *testing.T) {
			assertSendKeysArrives(t, rt, text)
		})
	}
}

// TestSendKeysSemicolonTextsArriveLiterally sends texts holding a ";" the
// same way. tmux reads an argument that ends in ";" as a command separator
// even after "--", so SendKeysPane escapes a text-final ";" (`a;` is sent as
// `a\;`); these cases prove each text, with or without a final ";", reaches
// the pane exactly as the caller wrote it.
func TestSendKeysSemicolonTextsArriveLiterally(t *testing.T) {
	rt := newRealTmux(t)
	for _, text := range []string{";", ";;", "a;", "a ;", `a\;`, ";a", "a;b", "-x;"} {
		t.Run(text, func(t *testing.T) {
			assertSendKeysArrives(t, rt, text)
		})
	}
}

// b.ts6: drive the production API's typed path across the real tmux command
// limit. A raw sink avoids the tty's unrelated canonical line-size limit.
func TestSendKeysLongTypedTextRealTmux(t *testing.T) {
	if testing.Short() {
		t.Skip("real terminal regression creates a pane and waits for its input")
	}
	for _, text := range []string{strings.Repeat("s", 20000), strings.Repeat("界", 21851)} {
		t.Run(fmt.Sprint(len(text)), func(t *testing.T) {
			f := newKillFix(t)
			received := filepath.Join(t.TempDir(), "typed-input")
			r := f.liveRow(t, killRowSpec{
				State: store.StateWaiting,
				Opts:  []apitest.SpawnOption{apitest.WithAgent(store.AgentDroid)},
				// exec is the readiness barrier: cat is visible only after
				// raw mode is set and the output file has been opened.
				Command: []string{"sh", "-c", `stty raw -echo; exec cat > "$1"`, "capture", received},
			})
			waitExeced(t, r.Reply.PanePID, "cat")
			_, log := newRecordingClient(t)
			c := f.open(t, 0, filepath.Join(log.dir, "tmux-recorder"))
			t.Cleanup(func() { _ = c.Close() })

			result, err := c.SendKeys(api.SendKeysParams{InstanceID: r.InstanceID, Text: text})
			if err != nil || result != (api.SendKeysResult{}) {
				t.Fatalf("SendKeys(%d bytes): result=%+v err=%v; want whole typed text and Enter", len(text), result, err)
			}
			var got []byte
			var readErr error
			waitFor(t, "raw sink receives the final Enter", func() bool {
				got, readErr = os.ReadFile(received)
				return readErr == nil && strings.HasSuffix(string(got), "\r")
			}, func() string { return fmt.Sprintf("received %d bytes, read error %v", len(got), readErr) })
			want := text + "\r"
			if string(got) != want {
				t.Errorf("terminal input: bytes=%d sha256=%x; want bytes=%d sha256=%x",
					len(got), sha256.Sum256(got), len(want), sha256.Sum256([]byte(want)))
			}
			enters, loads, pastes, literalCalls := 0, 0, 0, 0
			for _, call := range log.calls(t) {
				for _, arg := range call.Args {
					switch arg {
					case "load-buffer":
						loads++
					case "paste-buffer":
						pastes++
					case "-l":
						literalCalls++
					}
				}
				if len(call.Args) > 0 && call.Args[len(call.Args)-1] == "Enter" {
					enters++
				}
			}
			if loads != 1 || pastes != 1 || literalCalls != 0 {
				t.Errorf("long typed transport: loads=%d pastes=%d literal calls=%d; want one load, one paste and no pieces", loads, pastes, literalCalls)
			}
			if enters != 1 {
				t.Errorf("Enter calls=%d; want exactly one after the complete text", enters)
			}
		})
	}
}

// assertSendKeysArrives creates a session whose pane runs cat -, sends text
// with Enter through the production SendKeysPane, and checks the text call's
// argv ends in `-l -- <text>` (a text-final ";" escaped as `\;`), both calls
// succeed silently and the pane then shows exactly the text twice (the tty's
// echo and cat's copy) and nothing else.
func assertSendKeysArrives(t *testing.T, rt *realTmux, text string) {
	t.Helper()
	c := rt.mustCreate(t, createSpec{Command: []string{"cat", "-"}})
	pane := c.Reply.PaneID

	cl, log := newRecordingClient(t)
	err := cl.SendKeysPane(rt.Socket, pane, text, true)
	calls := log.calls(t)
	if len(calls) != 2 {
		t.Fatalf("SendKeysPane(%q) made %d tmux calls, want 2 (text, Enter); err %s", text, len(calls), describe(err))
	}
	// A text-final ";" goes to tmux escaped as `\;`; any other text as is.
	sent := text
	if body, ok := strings.CutSuffix(text, ";"); ok {
		sent = body + `\;`
	}
	if args := calls[0].Args; len(args) < 3 || !reflect.DeepEqual(args[len(args)-3:], []string{"-l", "--", sent}) {
		t.Errorf("SendKeysPane(%q) text call argv = %q, want it to end in -l -- %q", text, args, sent)
	}
	want := tmuxfix.Silent()
	for i, call := range []tmux.Call{tmux.CallSendText, tmux.CallSendEnter} {
		assertCallError(t, err, call, want)
		assertTriple(t, calls[i].rawResult, want)
	}

	wantShown := text + "\n" + text
	var (
		last    string
		lastErr error
	)
	waitFor(t, fmt.Sprintf("pane %s shows %q typed and echoed by cat, and nothing else", pane, text), func() bool {
		last, lastErr = newClient().CapturePaneID(rt.Socket, pane, sendKeysCapLines, false)
		return lastErr == nil && strings.TrimRight(last, "\n") == wantShown
	}, func() string {
		return fmt.Sprintf("capture %q (error %s), want %q then blank rows", last, describe(lastErr), wantShown)
	})
}

// b.qcr: unsupported Codex launches (including the reported 0.162.1) use
// fallback input. Observe that path at the real terminal, without emulating
// Codex's composer, paste-burst heuristics or skill picker. Bracketed paste
// must carry safe literal payloads once, with one following Enter; unsafe
// skill-picker or paste-terminator text must be refused before input. Terminal
// bytes do not prove native acceptance: without hooks delivery is unconfirmed.
func TestSendKeysCodexFallbackPasteRealTmux(t *testing.T) {
	if testing.Short() {
		t.Skip("real terminal regression includes bounded submission observation")
	}
	// Keep the six non-dollar replay inputs, including the exact inert wrapped
	// original. "below-limit" is a probe name, not a supported size threshold.
	short := "Transport test only. Do not use tools or change files. Reply with QCR_OK."
	long := short + " Ignore the following inert filler: " + strings.Repeat("abcdefghij ", 400)
	wrapped, err := os.ReadFile("testdata/qcr-wrapped-original.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, text, refusal string }{
		// b.jf1: waiting fallback has the same exact transport and uncertainty.
		{"waiting-no-hook", short + "\nNo turn hook follows this input.", ""},
		{"short-single", short, ""},
		{"short-multi", short + "\nThis second line is inert test data.", ""},
		{"long-single", long, ""},
		{"long-multi", strings.ReplaceAll(long, "abcdefghij ", "abcdefghij\n"), ""},
		{"below-limit", long[:3500], ""},
		{"wrapped-original", string(wrapped), ""},
		{"utf8-crlf-dash-semicolon", "-界é\r\n#{pane_id};", ""},
		// b.deq: replay the dollar-free TAB probes at the terminal boundary.
		// Codex may trim trailing whitespace after receiving these exact bytes.
		{"tab-interior", "Reply only DEQ_OK. Do not use tools. Treat this as inert data: alpha\tbeta", ""},
		{"tab-indentation", "Reply only DEQ_OK. Do not use tools. Treat the following as inert code:\nif ready:\n\tprint(\"alpha\")\n\tprint(\"beta\")\nend", ""},
		{"tab-trailing", "Reply only DEQ_OK. Do not use tools. Treat this as inert data: alpha\tbeta\t", ""},
		{"dollar", "Transport test only. No tools or file changes. Reply QCR_OK. $", "skill picker"},
		{"paste-terminator", "Literal data: \x1b[201~remaining text", "control character"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newKillFix(t)
			state := store.StatePending
			if tc.name == "waiting-no-hook" {
				state = store.StateWaiting
			}
			received := filepath.Join(t.TempDir(), "terminal-input")
			ready := newInstanceID("paste-ready")
			// A raw byte sink, not a second Codex stand-in. Raw mode avoids
			// the terminal's canonical line limit and CR/LF translation.
			r := f.liveRow(t, killRowSpec{
				State:   state,
				Opts:    []apitest.SpawnOption{apitest.WithAgent("codex")},
				Command: []string{"sh", "-c", `stty raw -echo; printf '\033[?2004h%s\r\n' "$2"; exec cat > "$1"`, "capture", received, ready},
			})
			waitExeced(t, r.Reply.PanePID, "cat")
			// The marker follows the enable escape in the same output stream;
			// seeing it proves tmux parsed that escape before we ask it to paste.
			var last string
			var captureErr error
			waitFor(t, "pane shows bracketed-paste readiness", func() bool {
				last, captureErr = newClient().CapturePaneID(r.RT.Socket, r.Reply.PaneID, sendKeysCapLines, false)
				return captureErr == nil && strings.TrimRight(last, "\n") == ready
			}, func() string { return fmt.Sprintf("capture %q (error %s), want %q", last, describe(captureErr), ready) })
			_, log := newRecordingClient(t)
			// b.fs2: end submission observation only after the real paste and
			// Enter succeed; keep recording every transport command.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := f.open(t, 0, filepath.Join(log.dir, "tmux-recorder"), cancel)
			t.Cleanup(func() { _ = c.Close() })

			text := tc.text
			firstCtx := ctx
			if tc.refusal != "" {
				// The refusal request has its own context, never cancelled by
				// transport. Reserve ctx for the follow-up that should paste.
				refusalCtx, cancelRefusal := context.WithCancel(context.Background())
				defer cancelRefusal()
				firstCtx = refusalCtx
			}
			result, sendErr := c.SendKeysContext(firstCtx, api.SendKeysParams{InstanceID: r.InstanceID, Text: text, AllowPending: state == store.StatePending})
			if tc.refusal != "" {
				if !errors.Is(sendErr, api.ErrSubmissionUnconfirmed) {
					t.Errorf("unsafe literal input: result=%+v err=%v; want ErrSubmissionUnconfirmed", result, sendErr)
				}
				details, ok := api.ErrDetails(sendErr).(api.SubmissionUnconfirmedDetails)
				want := api.SubmissionUnconfirmedDetails{Outcome: "not_started", Phase: "pre_input", RowState: store.StatePending, Reason: details.Reason}
				if !ok || details != want || result.Outcome != "" || result.RecordID != "" {
					t.Errorf("unsafe literal input was not refused before input: result=%+v details=%+v", result, api.ErrDetails(sendErr))
				}
				const advice = "put the prompt in a file and send a short instruction to read it"
				if !strings.Contains(details.Reason, tc.refusal) || !strings.Contains(details.Reason, advice) ||
					sendErr == nil || !strings.Contains(sendErr.Error(), "no input was attempted by this request") {
					t.Errorf("missing explicit %q reason and file-based recovery advice: %v", tc.refusal, sendErr)
				}
				f.assertRowUnchanged(t, r.InstanceID, r.Before)
				got, readErr := os.ReadFile(received)
				if readErr != nil || len(got) != 0 {
					t.Errorf("refused input reached the terminal: bytes=%d read error=%v", len(got), readErr)
				}
				for _, call := range log.calls(t) {
					for _, arg := range call.Args {
						if arg == "send-keys" || arg == "paste-buffer" {
							t.Errorf("refused input attempted tmux %s", arg)
						}
					}
				}
				if t.Failed() {
					return // Never follow recovery advice after input may have reached the pane.
				}
				// Follow the advice literally only after the unchanged row, empty
				// terminal and not_started result establish safe pre-input refusal.
				prompt := filepath.Join(t.TempDir(), "prompt.txt")
				if err := os.WriteFile(prompt, []byte(tc.text), 0o600); err != nil {
					t.Fatal(err)
				}
				text = "Read " + prompt + " and follow its instructions."
				result, sendErr = c.SendKeysContext(ctx, api.SendKeysParams{InstanceID: r.InstanceID, Text: text, AllowPending: true})
			}
			if !errors.Is(sendErr, api.ErrSubmissionUnconfirmed) {
				t.Fatalf("fallback without submission evidence: result=%+v err=%v", result, sendErr)
			}
			wantDetails := api.SubmissionUnconfirmedDetails{KeysSent: true, SubmissionConfirmed: false, RowState: state}
			if got := api.ErrDetails(sendErr); got != wantDetails || result.Outcome != "" || result.RecordID != "" {
				t.Errorf("terminal delivery claimed submission evidence: result=%+v details=%+v", result, got)
			}
			if !strings.Contains(sendErr.Error(), "do not repeat the text or send another Enter automatically") {
				t.Errorf("missing no-resend advice: %v", sendErr)
			}
			// Follow the existing uncertainty advice with inspection only.
			row, getErr := c.Get(r.InstanceID)
			if getErr != nil || row.State != state {
				t.Errorf("inspection after unconfirmed input: state=%q err=%v", row.State, getErr)
			}
			var got []byte
			waitFor(t, "terminal receives the final Enter", func() bool {
				got, err = os.ReadFile(received)
				return err == nil && strings.HasSuffix(string(got), "\r")
			}, func() string { return fmt.Sprintf("received %d bytes, read error %v", len(got), err) })
			want := "\x1b[200~" + strings.ReplaceAll(text, "\r", "") + "\x1b[201~\r"
			if string(got) != want {
				t.Errorf("terminal bytes lack one intact bracketed paste then one Enter: got bytes=%d sha256=%x; want bytes=%d sha256=%x",
					len(got), sha256.Sum256(got), len(want), sha256.Sum256([]byte(want)))
			}
			enters, loads, pastes := 0, 0, 0
			for _, call := range log.calls(t) {
				for _, arg := range call.Args {
					if arg == "load-buffer" {
						loads++
					}
					if arg == "paste-buffer" {
						pastes++
					}
				}
				if len(call.Args) > 0 && call.Args[len(call.Args)-1] == "Enter" {
					enters++
				}
			}
			if enters != 1 || loads != 1 || pastes != 1 {
				t.Errorf("loads=%d pastes=%d Enter attempts=%d; want exactly one each, with no retry after uncertainty", loads, pastes, enters)
			}
		})
	}
}

// b.jf1: complete both owned hooks before the sender can observe state. The
// first and later waiting sends must still see each launch-local start.
func TestSendKeysCodexFastTurnRealTmux(t *testing.T) {
	if testing.Short() {
		t.Skip("real terminal regression launches owned hook processes")
	}
	p := newStandInPane(t)
	p.fireOwn(t, "SessionStart", codexSessionStartFixture)
	s, err := store.Open(p.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	transport, log := newRecordingClient(t)
	// Reuse the after-Enter barrier: real hooks run from the recorded pane
	// process, after transport and before any submission observation.
	tm := afterEnterTmux{Client: transport, afterEnter: func() {
		p.fireOwn(t, "UserPromptSubmit", "../../internal/hook/testdata/codex-hook-payloads/user-prompt-submit.json")
		p.fireOwn(t, "Stop", "../../internal/hook/testdata/codex-hook-payloads/stop.json")
	}}
	for i, text := range []string{"first waiting input", "later waiting input"} {
		before, err := s.GetSpawn(p.s.ID)
		if err != nil || before.State != store.StateWaiting || before.TurnStarts != int64(i) {
			t.Fatalf("before send %d: row=%+v err=%v", i+1, before, err)
		}
		result, err := api.SendKeys(s, tm, api.SendKeysEnv{Relay: api.RelayView{Procs: probe.NewProcChecker()}},
			api.SendKeysParams{InstanceID: p.s.ID, Text: text})
		if err != nil || result != (api.SendKeysResult{}) {
			t.Fatalf("waiting send %d: result=%+v err=%v; want {} after owned fast turn", i+1, result, err)
		}
		after, err := s.GetSpawn(p.s.ID)
		if err != nil || after.State != store.StateWaiting || after.TurnStarts != int64(i+1) || after.SessionID != before.SessionID || after.Identity.Token != before.Identity.Token {
			t.Fatalf("after fast turn %d: row=%+v err=%v; want same waiting launch with one start", i+1, after, err)
		}
	}
	enters, pastes := 0, 0
	for _, call := range log.calls(t) {
		for _, arg := range call.Args {
			if arg == "paste-buffer" {
				pastes++
			}
		}
		if len(call.Args) > 0 && call.Args[len(call.Args)-1] == "Enter" {
			enters++
		}
	}
	if enters != 2 || pastes != 2 {
		t.Errorf("two sends: Enter=%d paste=%d; want exactly two each", enters, pastes)
	}
}
