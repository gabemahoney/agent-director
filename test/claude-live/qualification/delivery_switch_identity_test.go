package qualification

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// t2.xci.bi.4d: partial identities and a changed selected pane never authorize
// input, even when tmux exits successfully.
func TestDeliverySwitchPaneIdentity(t *testing.T) {
	o := runner.Owned{InstanceID: "id", SessionID: "sid", LaunchToken: "token", Socket: "/kit/tmux.sock", CWD: "/kit", PID: 99, ProcessStart: "start"}
	row := runner.Row{"instance_id": "id", "session_id": "sid", "launch_token": "token", "tmux_session_name": "actual-session", "tmux_socket": o.Socket, "state": "waiting", "pid": int64(99), "proc_starttime": "start", "pane_id": "%3", "pane_pid": int64(123)}
	public := runner.Row{"instance_id": "id", "session_id": "sid", "tmux_session_name": "actual-session", "tmux_socket": o.Socket, "state": "waiting", "agent": "claude", "cwd": "/kit"}
	s := runner.Snapshot{InstanceID: "id", Tables: map[string][]runner.Row{"spawns": {row}}}
	raw, _ := json.Marshal(public)
	if target, err := deliveryPaneTarget(raw, s, o); err != nil || target != "=actual-session:" {
		t.Fatalf("address %q: %v", target, err)
	}
	if pane, err := deliveryOwnedPane("%3\t123\ttoken %3\n", o, row); err != nil || pane != "%3" {
		t.Fatalf("pane %q: %v", pane, err)
	}
	for _, bad := range []string{"\t\t\n", "\t123\ttoken %3\n", "%3\t\ttoken %3\n", "%3\t123\t\n", "%4\t123\ttoken %4\n", "%3\t124\ttoken %3\n", "%3\t123\tforeign %3\n"} {
		if _, err := deliveryOwnedPane(bad, o, row); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, key := range []string{"instance_id", "session_id", "tmux_session_name", "tmux_socket", "state", "agent", "cwd"} {
		saved := public[key]
		for _, bad := range []string{"", "foreign"} {
			public[key] = bad
			b, _ := json.Marshal(public)
			if _, err := deliveryPaneTarget(b, s, o); err == nil {
				t.Errorf("accepted %s=%q", key, bad)
			}
		}
		public[key] = saved
	}
	for _, bad := range []string{"%4\t123\ttoken %4\t/dev/pts/1\n", "%3\t124\ttoken %3\t/dev/pts/1\n", "%3\t123\tforeign %3\t/dev/pts/1\n", "%3\t123\ttoken %3\t\n"} {
		if _, err := deliveryOwnedTTY(bad, o, row, "%3"); err == nil {
			t.Errorf("accepted changed/incomplete terminal %q", bad)
		}
	}
}

// The run-d recording has no following input; the adapter must retain its
// lookup diagnostic instead of relying on an input judgment to discover it.
func TestDeliverySwitchRunDAdapter(t *testing.T) {
	var fixture struct {
		LookupOutput          string `json:"lookup_output"`
		Error, Status, Reason string
	}
	b, err := os.ReadFile("../runner/testdata/delivery-switch-run-d.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	ref := "owner.stdout"
	if err := os.WriteFile(filepath.Join(root, ref), []byte(fixture.LookupOutput), 0600); err != nil {
		t.Fatal(err)
	}
	p := DeliverySwitchRawMode{Lookup: runner.Command{Stdout: ref}, LookupOutput: fixture.LookupOutput, Error: fixture.Error}
	b, err = json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	c := Capture{Root: root, Manifest: runner.Manifest{Artifacts: map[string]runner.Artifact{ref: {SHA256: runner.Digest([]byte(fixture.LookupOutput)), Bytes: int64(len(fixture.LookupOutput))}}}, Observations: []Observation{{Case: "DS1", Kind: "delivery-switch-raw-mode", Data: string(b)}}}
	got := deliveryTypedEvidence(&c)
	if len(got) != 1 || got[0].SignalID != "typed-raw-evidence/DS1" || got[0].Status != fixture.Status || got[0].Reason != fixture.Reason {
		t.Fatalf("run-d adapter: %+v", got)
	}
}
