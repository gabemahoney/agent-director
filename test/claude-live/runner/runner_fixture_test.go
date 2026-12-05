package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/test/claude-live/internal/bindingfix"
	"github.com/gabemahoney/agent-director/test/claude-live/internal/kitfix"
)

// runnerFixture supplies only private paths, the shared clock, and the runner's
// command seam. Database setup remains with apitest and storefix.
func runnerFixture(t *testing.T) (*Run, *tmuxfix.Clock) {
	t.Helper()
	base := t.TempDir()
	e, err := NewEvidence(filepath.Join(base, "evidence"))
	if err != nil {
		t.Fatal(err)
	}
	clock := tmuxfix.NewClock(time.Now().UTC())
	r := &Run{Home: filepath.Join(base, "home"), Kit: filepath.Join(base, "kit"), Evidence: e, Now: clock.Now}
	r.runtimeDir = filepath.Join(base, "runtime")
	if err := os.Mkdir(r.runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	r.Socket = filepath.Join(r.runtimeDir, "tmux.sock")
	t.Setenv("HOME", r.Home)
	r.Manifest = Manifest{Schema: Schema, RunID: uuid.NewString(), Phase: "runner-test", Started: clock.Now(), Deadline: clock.Now().Add(PhaseLimit), TurnBudget: 6}
	r.Sleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		clock.Advance(d)
		return nil
	}
	r.Commands = &Commands{Evidence: e, Now: clock.Now, Environment: []string{"TMUX=" + r.Socket + ",0,0"},
		Execute: func(context.Context, []string, []string, io.Writer, io.Writer) (int, error) {
			t.Error("unexpected command")
			return -1, context.Canceled
		}}
	return r, clock
}

// lifecycleKit reuses the shared stamped scheduler kit, without readiness extras.
func lifecycleKit(t *testing.T) string { return kitfix.New(t, nil) }

func scopedRunner(t *testing.T, scope, kit, phase string) *Run {
	t.Helper()
	home := filepath.Join(scope, "home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	r, err := newRunAt(scope, home, kit, filepath.Join(scope, phase+"-evidence"), phase, 1)
	if err != nil {
		t.Fatal(err)
	}
	clock := tmuxfix.NewClock(r.Manifest.Started)
	r.Now, r.Commands.Now = clock.Now, clock.Now
	r.Sleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		clock.Advance(d)
		return nil
	}
	return r
}

func putFixture(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func readFixture(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func readJSON[T any](t *testing.T, path string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(readFixture(t, path), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func seedRunner(t *testing.T, r *Run, state string, recordedPath bool, opts ...apitest.SpawnOption) (string, Owned) {
	t.Helper()
	path := filepath.Join(r.Home, ".config/agent-director/state.db")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if _, err := apitest.InitStore(path); err != nil {
			t.Fatal(err)
		}
	}
	o := Owned{InstanceID: "live-" + r.Manifest.RunID + "-" + uuid.NewString(), SessionID: uuid.NewString(),
		CWD: r.Home, Socket: r.Socket, Started: r.Now(), LaunchToken: tmuxfix.Token}
	o.Transcript = apitest.SeedJsonlUnder(t, filepath.Join(r.Home, ".claude"), o.CWD, o.SessionID)
	options := []apitest.SpawnOption{apitest.WithLaunchIdentity(store.LaunchIdentity{Token: o.LaunchToken, Socket: o.Socket}),
		apitest.WithNoPID(), apitest.WithLaunchStartedAt(o.Started.UnixMilli())}
	if recordedPath {
		options = append(options, apitest.WithJsonlPath(o.Transcript))
	}
	options = append(options, opts...)
	if _, err := apitest.SeedSpawn(path, o.InstanceID, state, r.Home, "off", o.SessionID, false, options...); err != nil {
		t.Fatal(err)
	}
	return path, o
}

// socketFile leaves a real Unix socket entry without a running server.
func socketFile(t *testing.T, path string) {
	t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

// Stop controls reuse real process identities and the existing SQLite factory.
func seedStopOwner(t *testing.T, r *Run, extra ...apitest.SpawnOption) (Owned, func()) {
	t.Helper()
	pid, start, stop := bindingfix.Child(t)
	opts := []apitest.SpawnOption{apitest.WithAgent("codex"), apitest.WithPID(pid), apitest.WithProcStarttime(start),
		apitest.WithLaunchIdentity(store.LaunchIdentity{Token: tmuxfix.Token, Socket: r.Socket, PaneID: "%1", PanePID: pid, PaneStarttime: start})}
	_, o := seedRunner(t, r, "waiting", true, append(opts, extra...)...)
	r.Manifest.Owned = append(r.Manifest.Owned, o)
	s, err := r.Observe(context.Background(), o.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.BindOwned(s); err != nil {
		t.Fatal(err)
	}
	putFixture(t, filepath.Join(r.Home, ".config/agent-director/ad-trail.jsonl"), nil)
	return r.Manifest.Owned[len(r.Manifest.Owned)-1], stop
}

func seedStopKeeper(t *testing.T, r *Run) (Owned, func()) {
	t.Helper()
	pid, start, stop := bindingfix.Child(t)
	o := Owned{Native: true, Agent: "fixture", InstanceID: "live-" + r.Manifest.RunID + "-keeper", LaunchToken: r.Manifest.RunID,
		Socket: r.Socket, TmuxID: "$0", PID: pid, ProcessStart: start, Started: r.Now()}
	r.Manifest.Owned = append(r.Manifest.Owned, o)
	return o, stop
}

func stopCommand(t *testing.T, r *Run, name, id string) Command {
	t.Helper()
	for i := len(r.Commands.rows) - 1; i >= 0; i-- {
		c := r.Commands.rows[i]
		if c.Name == name && len(c.Argv) > 3 && c.Argv[3] == id {
			return c
		}
	}
	t.Fatalf("missing command %s for %s", name, id)
	return Command{}
}

// Called from the kill callback as well as after refusals: the on-disk index
// must already bind both complete commands to all four retained output files.
func checkStopInspection(t *testing.T, r *Run, name, id string, wantErrors int) string {
	t.Helper()
	pane, get := stopCommand(t, r, name+"-pane", id), stopCommand(t, r, name+"-get", id)
	ref := fmt.Sprintf("raw/commands/%04d-inspection.json", pane.Sequence)
	record := readJSON[struct {
		Owned     Owned               `json:"owned"`
		Pane      Command             `json:"pane"`
		Get       Command             `json:"get"`
		Errors    []string            `json:"errors"`
		Artifacts map[string]Artifact `json:"artifacts"`
	}](t, filepath.Join(r.Evidence.Root, ref))
	if record.Owned.InstanceID != id || record.Owned.PID <= 0 || record.Owned.ProcessStart == "" || record.Owned.LaunchToken == "" ||
		!reflect.DeepEqual(record.Pane, pane) || !reflect.DeepEqual(record.Get, get) || get.Sequence != pane.Sequence+1 ||
		get.Started.Before(pane.Ended) || len(record.Errors) != wantErrors || len(record.Artifacts) != 4 {
		t.Fatalf("incomplete stop inspection: %+v", record)
	}
	for _, o := range r.Manifest.Owned {
		if o.InstanceID == id && (record.Owned.PID != o.PID || record.Owned.ProcessStart != o.ProcessStart || record.Owned.LaunchToken != o.LaunchToken || record.Owned.Socket != o.Socket) {
			t.Fatalf("inspection changed its owned identity: %+v", record.Owned)
		}
	}
	for _, command := range []Command{pane, get} {
		for _, output := range []string{command.Stdout, command.Stderr} {
			b := readFixture(t, filepath.Join(r.Evidence.Root, output))
			if record.Artifacts[output] != (Artifact{SHA256: Digest(b), Bytes: int64(len(b))}) {
				t.Fatalf("inspection lost retained output %s", output)
			}
		}
		if command.ExitCode == 0 && string(readFixture(t, filepath.Join(r.Evidence.Root, command.Stdout))) != command.Argv[1]+" "+id+"\n" {
			t.Fatalf("inspection changed %s output", command.Name)
		}
	}
	return ref
}
