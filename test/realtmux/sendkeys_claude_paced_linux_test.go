//go:build linux

package realtmux_test

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/probe"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/google/uuid"
)

// b.n9u: Claude 2.1.332+ treats one unbracketed read over 800 bytes as
// pasted content. The red precondition is an idle raw reader accepting up to
// 4096 bytes, with no gate or acknowledgement between the sender's writes:
// the old single 1620-byte burst should produce a read over 800 bytes.
// Kernel fragmentation can split that write; this is interaction evidence,
// not a guarantee under arbitrary reader starvation or kernel scheduling.
func TestSendKeysClaudePacedReadsRealTmux(t *testing.T) {
	bin := buildHookCLI(t, t.TempDir())
	f := newKillFix(t)
	ctl := t.TempDir()
	for name, value := range map[string]string{
		"tui.py": freshClaudeTUI, "clock": "1500", "record-reads": "true",
	} {
		if err := os.WriteFile(filepath.Join(ctl, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(ctl, "go"), 0600); err != nil {
		t.Fatal(err)
	}
	iid, sid := uuid.NewString(), uuid.NewString()
	r := f.liveRow(t, killRowSpec{State: store.StatePending, InstanceID: iid,
		Command: []string{"python3", filepath.Join(ctl, "tui.py"), bin, ctl, iid, f.DBPath, sid, "1500"},
		Opts:    []apitest.SpawnOption{apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil)},
	})
	if err := os.WriteFile(filepath.Join(ctl, "go"), []byte("start"), 0600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "raw TUI completes owned SessionStart", func() bool {
		if data, err := os.ReadFile(filepath.Join(ctl, "failure")); err == nil {
			t.Fatalf("fake TUI: %s", data)
		}
		_, err := os.Stat(filepath.Join(ctl, "ready"))
		return err == nil
	}, func() string {
		data, _ := os.ReadFile(filepath.Join(ctl, "SessionStart.output"))
		return string(data)
	})
	s, err := store.Open(f.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	before, err := s.GetSpawn(iid)
	if err != nil || before.State != store.StateWaiting || before.TurnStarts != 0 || before.SessionID != sid || before.PID != r.Reply.PanePID {
		t.Fatalf("fresh waiting precondition: row=%+v error=%v", before, err)
	}
	cl := &freshClaudeTmux{Client: newClient(), t: t, ctl: ctl}
	// Leave Sleep unset: real pty read separation depends on production's
	// 100 ms pacing, not an injected per-write drain that could hide the bug.
	env := api.SendKeysEnv{Relay: api.RelayView{Procs: probe.NewProcChecker(), Now: time.Now}}
	text := strings.Repeat("a", 539) + "\n" + strings.Repeat("b", 539) + "\n" + strings.Repeat("c", 540)
	res, sendErr := api.SendKeys(s, cl, env, api.SendKeysParams{InstanceID: iid, Text: text})
	if sendErr != nil || res != (api.SendKeysResult{}) {
		t.Fatalf("fresh Claude fallback send: result=%+v error=%v", res, sendErr)
	}
	var reads []struct {
		Bytes, Literal int
		Hex            string
		Paste          bool
	}
	data, err := os.ReadFile(filepath.Join(ctl, "reads"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &reads); err != nil {
		t.Fatal(err)
	}
	var wire []byte
	literal := 0
	for i, read := range reads {
		t.Logf("pty read %d: bytes=%d literal=%d paste=%t", i, read.Bytes, read.Literal, read.Paste)
		if read.Literal > 800 || read.Paste {
			t.Errorf("pty read %d holds %d literal bytes: Claude's paste threshold is 800", i, read.Literal)
		}
		part, err := hex.DecodeString(read.Hex)
		if err != nil || len(part) != read.Bytes {
			t.Fatalf("invalid recorded read %d: bytes=%d decoded=%d error=%v", i, read.Bytes, len(part), err)
		}
		wire = append(wire, part...)
		literal += read.Literal
	}
	if want := text + tmux.CSIuEnter; string(wire) != want || literal != 1620 {
		t.Errorf("reassembled terminal input=%q literal=%d; want exact 1620-byte text followed by CSI-u Enter %q", wire, literal, want)
	}
	var receipt struct {
		Submitted     bool
		Text, Pending string
		Submissions   int
	}
	data, err = os.ReadFile(filepath.Join(ctl, "receipt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &receipt); err != nil {
		t.Fatal(err)
	}
	after, err := s.GetSpawn(iid)
	if err != nil {
		t.Fatal(err)
	}
	if !receipt.Submitted || receipt.Text != text || receipt.Pending != "" || receipt.Submissions != 1 || after.TurnStarts != 1 || after.State != store.StateWaiting {
		t.Errorf("want exactly one exact submitted prompt: receipt=%s turns=%d state=%s", data, after.TurnStarts, after.State)
	}
	if cl.enters != 1 || !slices.Equal(cl.enterKeys, []string{tmux.CSIuEnter}) {
		t.Errorf("want one CSI-u Enter, got %d Enters %q", cl.enters, cl.enterKeys)
	}
}
