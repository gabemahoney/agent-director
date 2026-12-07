//go:build linux

package qualification

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/realtmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/google/uuid"
)

// t2.xci.bi.4d: real tmux must resolve the row's session, then read its actual
// terminal and composer. Only the AD transport is synthetic; no provider runs.
func TestDeliverySwitchRealTmux(t *testing.T) {
	// TRV9-1: exercise the shared short-socket fallback with a long TMPDIR.
	longTemp := filepath.Join(t.TempDir(), strings.Repeat("long-tmp-", 16))
	if err := os.Mkdir(longTemp, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", longTemp)
	for _, rawMode := range []bool{true, false} {
		t.Run(fmt.Sprintf("raw-%t", rawMode), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			rt := realtmuxfix.New(t, "tmux")
			dir, socket := rt.Dir, rt.Socket
			id, token := "typed-"+uuid.NewString(), uuid.NewString()
			name := "session-" + id // Deliberately not the instance ID.
			call := func(args ...string) string {
				t.Helper()
				return rt.Must(t, ctx, args...)
			}
			text := "fixture input"
			// Barriers acknowledge terminal setup and each rendered composer;
			// no settling sleep stands in for an observed terminal condition.
			script := `import os,subprocess,sys,termios,tty
socket,mode,text=sys.argv[1:]
if mode == 'true': tty.setraw(0)
else:
    m=termios.tcgetattr(0)
    m[0] |= termios.ICRNL
    m[3] |= termios.ICANON | termios.ECHO
    termios.tcsetattr(0,termios.TCSANOW,m)
def signal(name): subprocess.run(['tmux','-S',socket,'wait-for','-S',name],check=True)
def composer(value):
    sys.stdout.write('\x1b[2J\x1b[H────────────\r\n❯ '+value+'\r\n────────────\r\n')
    sys.stdout.flush()
composer('')
signal('ready')
received=b''
while len(received)<len(text): received+=os.read(0,len(text)-len(received))
assert received.decode()==text
composer(text)
signal('pending')
subprocess.run(['tmux','-S',socket,'wait-for','clear'],check=True)
composer('')
signal('cleared')
subprocess.run(['tmux','-S',socket,'wait-for','done'],check=True)
`
			client := tmux.New("tmux", tmux.Timeouts{Query: time.Second, Action: time.Second, Create: 3 * time.Second, WaitDelay: time.Second})
			rt.TrackSocket(socket)
			created, err := client.NewSession(socket, name, dir, nil, []string{"python3", "-c", script, socket, fmt.Sprint(rawMode), text}, token, id, uuid.NewString())
			rt.TrackProcess(created.ServerPID)
			rt.TrackProcess(created.PanePID)
			if err != nil {
				t.Fatal(err)
			}
			call("wait-for", "ready")
			home := filepath.Join(dir, "home")
			db := filepath.Join(home, ".config/agent-director/state.db")
			if err := os.MkdirAll(filepath.Dir(db), 0700); err != nil {
				t.Fatal(err)
			}
			_, err = apitest.SeedSpawn(db, id, "waiting", dir, "on", "session", true,
				apitest.WithTmuxSessionName(name), apitest.WithPID(os.Getpid()), apitest.WithProcStarttime("123"),
				apitest.WithLaunchIdentity(store.LaunchIdentity{Token: token, Socket: socket, PaneID: created.PaneID, PanePID: created.PanePID, PaneStarttime: "456"}))
			if err != nil {
				t.Fatal(err)
			}
			evidence, err := runner.NewEvidence(filepath.Join(dir, "evidence"))
			if err != nil {
				t.Fatal(err)
			}
			owner := runner.Owned{InstanceID: id, SessionID: "session", CWD: dir, Socket: socket, LaunchToken: token, PID: os.Getpid(), ProcessStart: "123", Started: time.Now()}
			r := &runner.Run{Home: home, Socket: socket, Evidence: evidence, Now: time.Now, Manifest: runner.Manifest{Owned: []runner.Owned{owner}, TurnBudget: 6}}
			r.Commands = &runner.Commands{Evidence: evidence, Now: time.Now, Execute: func(ctx context.Context, argv, env []string, out, errout io.Writer) (int, error) {
				if argv[0] == "tmux" {
					return runner.Exec(ctx, argv, env, out, errout)
				}
				if len(argv) > 1 && argv[1] == "get" {
					return 0, json.NewEncoder(out).Encode(runner.Row{"instance_id": id, "session_id": "session", "cwd": dir, "agent": "claude", "state": "waiting", "tmux_session_name": name, "tmux_socket": socket})
				}
				if len(argv) > 1 && argv[1] == "read-pane" {
					res, err := rt.Command(ctx, "capture-pane", "-p", "-t", "="+name+":")
					if err != nil {
						return 1, err
					}
					if res.Exit != 0 || res.Stderr != "" {
						return 1, fmt.Errorf("capture-pane: exit %d, stderr %q", res.Exit, res.Stderr)
					}
					return 0, json.NewEncoder(out).Encode(runner.Row{"pane": res.Stdout})
				}
				return 1, fmt.Errorf("unexpected command %v", argv)
			}}
			e := &Exercise{Run: r}
			raw, err := e.deliveryRawMode(ctx, id, "DS1")
			var p DeliverySwitchRawMode
			if decodeErr := json.Unmarshal([]byte(e.Observations[len(e.Observations)-1].Data), &p); decodeErr != nil {
				t.Fatal(decodeErr)
			}
			if err != nil || raw != rawMode {
				t.Fatalf("raw=%v, want %v; owner stdout=%q; err=%v", raw, rawMode, p.LookupOutput, err)
			}
			if p.Canonical != !rawMode || p.Echo != !rawMode || p.CRToNL != !rawMode {
				t.Fatalf("terminal flags canonical=%v echo=%v crnl=%v, want %v", p.Canonical, p.Echo, p.CRToNL, !rawMode)
			}
			if !rawMode {
				return
			}
			call("send-keys", "-t", "="+name+":", "-l", text)
			call("wait-for", "pending")
			err = e.deliverySubmissionPane(ctx, id, "DS1", text)
			if err == nil || err.Error() != "typed-input-pending: sent text remains in the input box; no retry or extra Enter" {
				t.Fatalf("pending input: %v", err)
			}
			call("wait-for", "-S", "clear")
			call("wait-for", "cleared")
			if err := e.deliverySubmissionPane(ctx, id, "DS1", text); err != nil {
				t.Fatalf("cleared input: %v", err)
			}
		})
	}
}
