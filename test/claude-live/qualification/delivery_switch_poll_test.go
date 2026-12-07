package qualification

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
)

// b.7ff / t2.xci.bi.qy: mode evidence belongs to the latest parent turn,
// even when that turn omits mode. Later tool results do not replace it.
func TestDeliverySessionPermission(t *testing.T) {
	at := time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC)
	for _, kind := range []string{"default", "auto", "latest-missing", "sidechain", "future", "tool-result"} {
		t.Run(kind, func(t *testing.T) {
			turn := func(id, mode string, offset time.Duration) runner.Row {
				return runner.Row{"type": "user", "sessionId": "unit-session", "uuid": id, "permissionMode": mode, "timestamp": at.Add(offset), "message": runner.Row{"role": "user", "content": "synthetic parent input"}}
			}
			first := turn("first", "default", 0)
			latest := turn("latest", "default", time.Second)
			want := DeliverySessionPermission{Mode: "default", Turn: "latest", At: at.Add(time.Second)}
			switch kind {
			case "auto":
				latest["permissionMode"], want.Mode = "auto", "auto"
			case "latest-missing":
				delete(latest, "permissionMode")
				want.Mode = ""
			case "sidechain", "future", "tool-result":
				first["permissionMode"] = "auto"
				want = DeliverySessionPermission{Mode: "auto", Turn: "first", At: at}
				if kind == "sidechain" {
					latest["isSidechain"] = true
				} else if kind == "future" {
					latest["timestamp"] = at.Add(3 * time.Second)
				} else {
					latest["message"] = runner.Row{"role": "user", "content": []runner.Row{{"type": "tool_result", "tool_use_id": "unit-tool", "content": "synthetic result"}}}
				}
			}
			var data []byte
			for _, row := range []runner.Row{first, latest} {
				b, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				data = append(data, append(b, '\n')...)
			}
			tr, err := signals.ParseSessionTranscript(data, "unit-session")
			if err != nil {
				t.Fatal(err)
			}
			got, err := deliverySessionPermission(tr, "unit-session", at.Add(2*time.Second))
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("mode=%+v error=%v, want %+v", got, err, want)
			}
		})
	}
}

// The shared between-tools selector must leave an absent transcript pending;
// final refusal capture must still reject it. Neither may hide other errors.
func TestDeliveryTranscriptReadBoundaries(t *testing.T) {
	home := t.TempDir()
	path := apitest.SeedJsonlUnder(t, filepath.Join(home, ".claude"), home, "unit-session")
	at := time.Now().UTC()
	o := runner.Owned{InstanceID: "unit-parent", SessionID: "unit-session", CWD: home, Transcript: path, Started: at}
	e := NewExercise(&runner.Run{Home: home, Manifest: runner.Manifest{Owned: []runner.Owned{o}}}, "")
	facts := []HookFact{
		{Reference: "unit/pre", Receipt: runner.Receipt{Event: "PreToolUse", Received: at}, Payload: runner.Row{"session_id": o.SessionID, "tool_name": "Bash", "tool_use_id": "unit-tool", "tool_input": runner.Row{"command": "for i in 1 2 3; do sleep 1; done"}}},
		{Reference: "unit/post", Receipt: runner.Receipt{Event: "PostToolBatch", Received: at.Add(time.Second)}, Payload: runner.Row{"session_id": o.SessionID, "tool_calls": []runner.Row{{"tool_use_id": "unit-tool"}}}},
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if ref, err := e.selectToolWindow(o, facts, 1, true); ref != "" || err != nil {
		t.Fatalf("missing first transcript ended the poll: ref=%q err=%v", ref, err)
	}
	if _, err := e.deliveryRefusalCapture(o.InstanceID, runner.Snapshot{}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("final refusal capture accepted absent evidence: %v", err)
	}
	if err := os.WriteFile(path, nil, 0000); err != nil {
		t.Fatal(err)
	}
	if _, err := e.selectToolWindow(o, facts, 1, true); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("non-not-exist error was swallowed: %v", err)
	}
}

func TestDeliverySwitchRelaunchArguments(t *testing.T) {
	for _, phase := range []string{DeliverySwitchPhase, "typed-controls"} {
		for _, reuse := range []bool{false, true} {
			name := "resume"
			if reuse {
				name = "reuse"
			}
			t.Run(phase+"/"+name, func(t *testing.T) {
				evidence, err := runner.NewEvidence(filepath.Join(t.TempDir(), "evidence"))
				if err != nil {
					t.Fatal(err)
				}
				o := runner.Owned{InstanceID: "unit-parent", CWD: t.TempDir(), Exited: true}
				r := &runner.Run{Home: t.TempDir(), Evidence: evidence, Now: time.Now, Manifest: runner.Manifest{Phase: phase, Owned: []runner.Owned{o}}}
				var got []string
				r.Commands = &runner.Commands{Evidence: evidence, Now: r.Now, Execute: func(_ context.Context, argv, _ []string, out, _ io.Writer) (int, error) {
					got = append([]string(nil), argv[1:]...)
					_, err := io.WriteString(out, "{}")
					return 0, err
				}}
				if err := NewExercise(r, "").resume(context.Background(), o.InstanceID, "unit-relaunch", reuse); err != nil {
					t.Fatal(err)
				}
				want := []string{"resume", "--instance-id", o.InstanceID}
				if phase != DeliverySwitchPhase {
					want = append(want, "--delivery", "busy_send")
				}
				if reuse {
					want = []string{"spawn", "--reuse-finished", "--agent", "claude", "--delivery", "busy_send", "--cwd", o.CWD, "--instance-id", o.InstanceID, "--tmux-session-name", o.InstanceID, "--", "--model", "claude-sonnet-5-5", "--effort", "medium"}
					if phase == DeliverySwitchPhase {
						want = append(want, "--permission-mode", "default")
					}
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("relaunch argv=%v, want %v", got, want)
				}
			})
		}
	}
}
