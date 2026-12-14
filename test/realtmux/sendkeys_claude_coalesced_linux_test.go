//go:build linux

package realtmux_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.sk9: hold the real pty reader until AD's own text and Enter writes have
// returned. One read must keep Enter distinguishable from the literal text.
func TestSendKeysClaudeCoalescedReadRealTmux(t *testing.T) {
	f := newKillFix(t)
	ctl := t.TempDir()
	gate := filepath.Join(ctl, "read-gate")
	received := filepath.Join(ctl, "received")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatal(err)
	}
	// Opening both ends keeps the test's release nonblocking even if the
	// helper fails. No terminal read happens before this FIFO is released.
	release, err := os.OpenFile(gate, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release.Close()
	reader := program(t, "delayed-claude-reader", `#!/usr/bin/env python3
import os, pathlib, sys, tty
gate, received = sys.argv[1:]
tty.setraw(0)
with open(gate, 'rb', buffering=0) as start:
    os.write(1, b'reader-ready')
    start.read(1)
    data = os.read(0, 4096)  # Exactly ONE read from the terminal, never accumulate.
    tmp = pathlib.Path(received + '.tmp')
    tmp.write_bytes(data)
    tmp.replace(received)
    start.read(1)  # Keep the pane alive until fixture cleanup.
`)
	// An established typed Claude launch honestly skips fresh-start proof,
	// which would otherwise wait for the deliberately blocked reader. No
	// native capability is seeded, so api.New uses production fallback input.
	r := f.liveRow(t, killRowSpec{
		State:   store.StateWaiting,
		Command: []string{reader, gate, received},
		Opts: []apitest.SpawnOption{
			apitest.WithAgent(store.AgentClaude),
			apitest.WithBusySendCapabilities(nil),
			apitest.WithTurnStarts(1),
		},
	})
	var shown string
	var captureErr error
	// CSI-u Enter needs no bracketed-paste mode; observe raw-reader readiness.
	waitFor(t, "raw reader waits on the FIFO", func() bool {
		shown, captureErr = f.Client.CapturePaneID(r.Socket, r.Reply.PaneID, sendKeysCapLines, false)
		return captureErr == nil && strings.TrimRight(shown, "\n") == "reader-ready"
	}, func() string { return fmt.Sprintf("pane=%q capture error=%v", shown, captureErr) })
	_, log := newRecordingClient(t)
	c := f.open(t, 0, filepath.Join(log.dir, "tmux-recorder"))
	t.Cleanup(func() { _ = c.Close() })

	const text = "Read the task brief and reply with the result."
	result, err := c.SendKeys(api.SendKeysParams{InstanceID: r.InstanceID, Text: text})
	if err != nil || result != (api.SendKeysResult{}) {
		t.Fatalf("established Claude fallback send: result=%+v error=%v", result, err)
	}
	if _, err := os.Stat(received); !os.IsNotExist(err) {
		t.Fatalf("invalid coalescing setup: terminal read completed before release: %v", err)
	}
	if _, err := release.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	var got []byte
	var readErr error
	waitFor(t, "reader records its single terminal read", func() bool {
		got, readErr = os.ReadFile(received)
		return readErr == nil
	}, func() string { return fmt.Sprintf("recorded read=%q error=%v", got, readErr) })
	// Accept either the old CR or encoded Enter here: coalescing is a setup
	// fact, separate from the transport expectation asserted below.
	hasEnter := bytes.HasSuffix(got, []byte{'\r'}) || bytes.HasSuffix(got, []byte("\x1b[13u"))
	if !bytes.Contains(got, []byte(text)) || !hasEnter {
		t.Fatalf("invalid coalescing setup: ONE read must contain the complete text and one final Enter: got %q", got)
	}
	t.Logf("coalescing precondition met: one real pty read contains text and Enter (%d bytes)", len(got))
	want := text + "\x1b[13u"
	if string(got) != want {
		t.Errorf("coalesced Claude terminal read: got %q; want %q (literal text followed by one CSI-u Enter)", got, want)
	}
}
