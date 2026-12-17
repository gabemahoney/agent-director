//go:build linux

package realtmux_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

// b.7gi regression. The real-tmux suite delegates isolation and
// cleanup to realtmuxfix. The test clock, shared with the TUI, defines its
// startup window; the FIFO and post-Enter receipt are causal barriers.
const freshClaudeTUI = `import json, os, pathlib, subprocess, sys, traceback, tty
if '--version' in sys.argv:
    print('2.1.311 (synthetic fresh-input fixture)')
    sys.exit(0)
binary, directory, iid, db, sid, window = json.loads(os.environ['FRESH_CLAUDE_CONFIG']) if 'FRESH_CLAUDE_CONFIG' in os.environ else sys.argv[1:]
root = pathlib.Path(directory)
def failed(kind, value, tb):
    (root / 'failure').write_text(''.join(traceback.format_exception(kind, value, tb)))
sys.excepthook = failed
# hook deliberately bypasses ordinary CLI flags. Route through the fixture's
# isolated default store, as the production hook and existing hook tests do.
os.environ['HOME'] = str(pathlib.Path(db).parents[2])
os.environ['AGENT_DIRECTOR_INSTANCE_ID'] = iid
transcript = root / (sid + '.jsonl')
transcript.touch()
def hook(event, text=''):
    payload = {'hook_event_name': event, 'session_id': sid, 'cwd': os.getcwd(),
               'transcript_path': str(transcript),
               'source': 'resume' if '--resume' in sys.argv else 'startup', 'prompt_id': 'fresh-prompt', 'prompt': text,
               'stop_hook_active': False}
    p = subprocess.run([binary, 'hook'],
                       input=json.dumps(payload), text=True, capture_output=True, timeout=5)
    (root / (event + '.output')).write_text(p.stdout + p.stderr)
    if p.returncode:
        raise RuntimeError(event + ': ' + p.stderr)
tty.setraw(0)
with open(root / 'go', 'rb') as start:
    start.read()
hook('SessionStart')
(root / 'ready').write_text('ready')
pending = b''
csiu = b'\x1b[13u'
# b.n9u: opt in to real pty read boundaries; older startup tests retain
# their byte-at-a-time reader. Do not acknowledge individual text writes.
record_reads = (root / 'record-reads').exists()
reads, submissions = [], 0
bracketed, control = False, b''
def record_read(data):
    global bracketed, control
    literal = 0
    for byte in data:
        b = bytes([byte])
        if control or b == b'\x1b':
            control += b
            if control == b'\x1b[200~':
                bracketed, control = True, b''
            elif control == b'\x1b[201~':
                bracketed, control = False, b''
            elif control == csiu:
                control = b''
            elif not any(seq.startswith(control) for seq in (b'\x1b[200~', b'\x1b[201~', csiu)):
                raise RuntimeError('unexpected terminal control: ' + repr(control))
        elif not bracketed and b != b'\r':
            literal += 1
    reads.append({'bytes': len(data), 'hex': data.hex(), 'literal': literal,
                  'paste': literal > 800})
    tmp = root / 'reads.tmp'
    tmp.write_text(json.dumps(reads))
    tmp.replace(root / 'reads')
while True:
    data = os.read(0, 4096 if record_reads else 1)
    if not data:
        break
    if record_reads:
        record_read(data)
    for byte in data:
        b = bytes([byte])
        if b != b'\r':
            pending += b
            os.write(1, b)
            # b.sk9: Claude submits CSI-u Enter (ESC [ 1 3 u) as Enter.
            if pending.endswith(csiu):
                pending = pending[:-len(csiu)]
            else:
                if not record_reads:
                    typed = root / 'typed.tmp'
                    typed.write_bytes(pending)
                    typed.replace(root / 'typed')
                continue
        age = int((root / 'clock').read_text())
        submitted = age >= int(window)
        text = pending.decode()
        if submitted:
            hook('UserPromptSubmit', text)
            hook('Stop')
            submissions += 1
            pending = b''
        else:
            pending += b'\n'
        os.write(1, b'\r\n')
        tmp = root / 'receipt.tmp'
        tmp.write_text(json.dumps({'submitted': submitted, 'text': text, 'pending': pending.decode(), 'age_ms': age,
                                   'submissions': submissions}))
        tmp.replace(root / 'receipt')
`

type freshClaudeTmux struct {
	*tmux.Client
	t             *testing.T
	ctl           string
	texts, enters int
	enterKeys     []string // b.sk9: each Enter's encoding, named or CSI-u
}

// b.7gi: Resume retains an old transcript and session, but resets this launch's
// turn counter. After its first owned turn, later sends retain their old route.
func TestFreshClaudeResumeRealTmux(t *testing.T) {
	bin := buildHookCLI(t, t.TempDir())
	ctl := t.TempDir()
	stub := program(t, "fresh-claude", "#!/usr/bin/env python3\n"+freshClaudeTUI)
	f := newSpawnFix(t, "[launch]\nclaude_path = "+strconv.Quote(stub))
	iid, sid := uuid.NewString(), uuid.NewString()
	transcript := filepath.Join(ctl, sid+".jsonl")
	old := `{"type":"user","sessionId":"` + sid + `","message":{"role":"user","content":"old turn"}}` + "\n"
	for name, value := range map[string]string{"clock": "0", sid + ".jsonl": old} {
		if err := os.WriteFile(filepath.Join(ctl, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(ctl, "go"), 0600); err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal([]string{bin, ctl, iid, f.DBPath, sid, "1500"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = apitest.SeedSpawn(f.DBPath, iid, store.StateEnded, f.CWD, "off", sid, false,
		apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil), apitest.WithTurnStarts(3),
		apitest.WithRawAgentArgs(`["--allowedTools","Read"]`), apitest.WithTmuxSocket(f.Socket),
		apitest.WithNoPreTrust(), apitest.WithJsonlPath(transcript),
		apitest.WithExtraEnv(map[string]string{"FRESH_CLAUDE_CONFIG": string(settings)}))
	if err != nil {
		t.Fatal(err)
	}
	delivery := "typed"
	if _, err = f.API.Resume(api.ResumeParams{InstanceID: iid, Delivery: &delivery}); err != nil {
		t.Fatal(err)
	}
	f.launched(t, iid)
	if err = os.WriteFile(filepath.Join(ctl, "go"), []byte("start"), 0600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "resumed SessionStart", func() bool {
		if data, err := os.ReadFile(filepath.Join(ctl, "failure")); err == nil {
			t.Fatalf("TUI: %s", data)
		}
		_, err := os.Stat(filepath.Join(ctl, "ready"))
		return err == nil
	}, func() string { return "resumed TUI did not report in" })
	s, err := store.Open(f.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	row, err := s.GetSpawn(iid)
	if err != nil || row.State != store.StateWaiting || row.TurnStarts != 0 || row.SessionID != sid || row.JSONLPath != transcript {
		t.Fatalf("resumed row: state=%s turns=%d session=%q transcript=%q err=%v", row.State, row.TurnStarts, row.SessionID, row.JSONLPath, err)
	}
	if data, err := os.ReadFile(transcript); err != nil || string(data) != old {
		t.Fatalf("retained history: %q %v", data, err)
	}
	cl := &freshClaudeTmux{Client: newClient(), t: t, ctl: ctl}
	now := time.Now()
	start := now
	env := api.SendKeysEnv{Relay: api.RelayView{Procs: probe.NewProcChecker(), Now: func() time.Time { return now }},
		Sleep: func(d time.Duration) {
			now = now.Add(d)
			if err := os.WriteFile(filepath.Join(ctl, "clock"), []byte(fmt.Sprint(now.Sub(start).Milliseconds())), 0600); err != nil {
				t.Fatal(err)
			}
		}}
	for i, text := range []string{"first resumed prompt", "established prompt"} {
		before := now
		res, sendErr := api.SendKeys(s, cl, env, api.SendKeysParams{InstanceID: iid, Text: text})
		var receipt struct {
			Submitted     bool
			Text, Pending string
		}
		data, err := os.ReadFile(filepath.Join(ctl, "receipt"))
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(data, &receipt); err != nil {
			t.Fatal(err)
		}
		row, err = s.GetSpawn(iid)
		if sendErr != nil || err != nil || !receipt.Submitted || receipt.Text != text || receipt.Pending != "" || row.TurnStarts != int64(i+1) || row.State != store.StateWaiting {
			t.Fatalf("send %d: result=%+v error=%v receipt=%s turns=%d state=%s read=%v", i, res, sendErr, data, row.TurnStarts, row.State, err)
		}
		if i == 0 && now.Sub(before) < 1500*time.Millisecond || i == 1 && now != before {
			t.Fatalf("fresh/established wait changed: send=%d elapsed=%v", i, now.Sub(before))
		}
		if err = os.Remove(filepath.Join(ctl, "receipt")); err != nil {
			t.Fatal(err)
		}
	}
	if cl.texts != 2 || cl.enters != 2 {
		t.Fatalf("transport: texts=%d enters=%d", cl.texts, cl.enters)
	}
	// b.sk9: each typed text+Enter submits with CSI-u Enter.
	if want := []string{tmux.CSIuEnter, tmux.CSIuEnter}; !slices.Equal(cl.enterKeys, want) {
		t.Fatalf("Enter encodings=%q; want %q", cl.enterKeys, want)
	}
}

func (c *freshClaudeTmux) received() {
	waitFor(c.t, "fake TUI processes the single Enter", func() bool {
		_, err := os.Stat(filepath.Join(c.ctl, "receipt"))
		return err == nil
	}, func() string { return "no TUI receipt" })
}

func (c *freshClaudeTmux) SendKeysPane(socket, pane, text string, enter bool) error {
	c.texts++
	err := c.Client.SendKeysPane(socket, pane, text, enter)
	if err == nil && enter {
		c.enters++
		c.enterKeys = append(c.enterKeys, "combined")
		c.received()
	}
	return err
}

func (c *freshClaudeTmux) SendKeyPane(socket, pane, key string) error {
	err := c.Client.SendKeyPane(socket, pane, key)
	if err == nil && (key == "Enter" || key == tmux.CSIuEnter) {
		c.enters++
		c.enterKeys = append(c.enterKeys, key)
		c.received()
	}
	return err
}

func TestFreshClaudeRealTmux(t *testing.T) {
	bin := buildHookCLI(t, t.TempDir())
	for _, tc := range []struct {
		name    string
		window  int
		success bool
		twoCall bool
	}{
		{"settled_success_fast_stop", 1500, true, false},
		{"startup_outlasts_budget", 15000, false, false},
		{"cscb_two_call", 1500, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newKillFix(t)
			ctl := t.TempDir()
			write := func(name, value string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(ctl, name), []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("tui.py", freshClaudeTUI)
			write("clock", "0")
			if err := syscall.Mkfifo(filepath.Join(ctl, "go"), 0600); err != nil {
				t.Fatal(err)
			}
			iid, sid := uuid.NewString(), uuid.NewString()
			r := f.liveRow(t, killRowSpec{State: store.StatePending, InstanceID: iid,
				Command: []string{"python3", filepath.Join(ctl, "tui.py"), bin, ctl, iid, f.DBPath, sid, fmt.Sprint(tc.window)},
				Opts:    []apitest.SpawnOption{apitest.WithAgent(store.AgentClaude), apitest.WithBusySendCapabilities(nil)},
			})
			write("go", "start")
			waitFor(t, "owned SessionStart completes", func() bool {
				if data, err := os.ReadFile(filepath.Join(ctl, "failure")); err == nil {
					t.Fatalf("fake TUI failed: %s", data)
				}
				_, err := os.Stat(filepath.Join(ctl, "ready"))
				return err == nil
			}, func() string {
				data, _ := os.ReadFile(filepath.Join(ctl, "SessionStart.output"))
				return "no SessionStart completion: " + string(data)
			})
			s, err := store.Open(f.DBPath)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			before, err := s.GetSpawn(iid)
			if err != nil || before.State != store.StateWaiting || before.TurnStarts != 0 || before.SessionID != sid || before.PID != r.Reply.PanePID {
				t.Fatalf("owned fresh waiting row not established: state=%s count=%d session=%q want_session=%q pid=%d want_pid=%d err=%v", before.State, before.TurnStarts, before.SessionID, sid, before.PID, r.Reply.PanePID, err)
			}
			cl := &freshClaudeTmux{Client: newClient(), t: t, ctl: ctl}
			now := time.Now()
			start := now
			env := api.SendKeysEnv{Relay: api.RelayView{Procs: probe.NewProcChecker(), Now: func() time.Time { return now }},
				Sleep: func(d time.Duration) { now = now.Add(d); write("clock", fmt.Sprint(now.Sub(start).Milliseconds())) }}
			text := "Fresh Claude inert input: reply only OK."
			if tc.name == "settled_success_fast_stop" {
				// b.4im: the synthetic TUI records these inert bytes; it does not run a shell command.
				text = "!printf AD_BANG_OK"
			}
			res, sendErr := api.SendKeys(s, cl, env, api.SendKeysParams{InstanceID: iid, Text: text, NoEnter: tc.twoCall})
			if tc.twoCall {
				// b.7gi A1: CSCB types without Enter, then sends key Enter
				// exactly 500 ms after that call returns. Receipt barriers
				// order the real TUI; only the shared clock decides readiness.
				textReturned := now
				body, _ := json.Marshal(res)
				if sendErr != nil || string(body) != "{}" {
					t.Fatalf("no_enter result=%s error=%v", body, sendErr)
				}
				waitFor(t, "TUI receives complete no_enter text", func() bool {
					data, _ := os.ReadFile(filepath.Join(ctl, "typed"))
					return string(data) == text
				}, func() string { data, _ := os.ReadFile(filepath.Join(ctl, "typed")); return string(data) })
				mid, err := s.GetSpawn(iid)
				if err != nil || mid.TurnStarts != 0 || mid.State != store.StateWaiting || cl.enters != 0 {
					t.Fatalf("no_enter submitted: turns=%d state=%s enters=%d err=%v", mid.TurnStarts, mid.State, cl.enters, err)
				}
				env.Sleep(textReturned.Add(500 * time.Millisecond).Sub(now))
				enterStarted := now
				keyResult, keyErr := api.SendKeys(s, cl, env, api.SendKeysParams{InstanceID: iid, Key: "Enter"})
				keyBody, _ := json.Marshal(keyResult)
				t.Logf("text_result=%s key_result=%s key_error=%v text_return_ms=%d gap_ms=%d key_wait_ms=%d", body, keyBody, keyErr,
					textReturned.Sub(start).Milliseconds(), enterStarted.Sub(textReturned).Milliseconds(), now.Sub(enterStarted).Milliseconds())
				if keyErr != nil || string(keyBody) != "{}" || now != enterStarted || enterStarted.Sub(textReturned) != 500*time.Millisecond {
					t.Fatal("two-call timing or unchanged key contract violated")
				}
			}
			var receipt struct {
				Submitted     bool
				Text, Pending string
				Age           int `json:"age_ms"`
			}
			data, readErr := os.ReadFile(filepath.Join(ctl, "receipt"))
			if readErr != nil || json.Unmarshal(data, &receipt) != nil {
				t.Fatalf("receipt: %s %v", data, readErr)
			}
			after, err := s.GetSpawn(iid)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(res)
			t.Logf("result=%s error=%v details=%+v TUI=%s turns=%d state=%s text_calls=%d enter_calls=%d", body, sendErr, api.ErrDetails(sendErr), data, after.TurnStarts, after.State, cl.texts, cl.enters)
			if cl.texts != 1 || cl.enters != 1 {
				t.Errorf("transport replay: %d text calls and %d Enters", cl.texts, cl.enters)
			}
			// b.sk9: typed text+Enter submits with CSI-u Enter; an explicit key Enter stays named.
			wantEnter := tmux.CSIuEnter
			if tc.twoCall {
				wantEnter = "Enter"
			}
			if !slices.Equal(cl.enterKeys, []string{wantEnter}) {
				t.Errorf("Enter encodings=%q; want [%q]", cl.enterKeys, wantEnter)
			}
			if tc.success {
				if sendErr != nil || string(body) != "{}" || !receipt.Submitted || receipt.Text != text || receipt.Pending != "" || after.TurnStarts != 1 || after.State != store.StateWaiting {
					t.Errorf("expected one exact submitted prompt and success after fast Stop")
				}
			} else {
				want := api.SubmissionUnconfirmedDetails{KeysSent: true, RowState: store.StateWaiting}
				if !errors.Is(sendErr, api.ErrSubmissionUnconfirmed) || api.ErrDetails(sendErr) != want || receipt.Submitted || receipt.Pending != text+"\n" || after.TurnStarts != 0 {
					t.Errorf("expected legacy unconfirmed with text still pending, never false success")
				}
				if sendErr != nil && !strings.Contains(sendErr.Error(), "do not repeat the text or send another Enter automatically") {
					t.Error("missing no-replay guidance")
				}
			}
		})
	}
}
