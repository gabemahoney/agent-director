package spawn

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// adapterPreparation replaces only persistence for the actual native preparer;
// the fixture retains the exact candidate-authored record for disclosure checks.
type adapterPreparation struct {
	inputdelivery.Persistence
	launch *inputdelivery.Launch
}

func (p *adapterPreparation) ReadInputPreparation(ctx context.Context, id inputdelivery.Identity) (inputdelivery.Identity, error) {
	if err := ctx.Err(); err != nil {
		return inputdelivery.Identity{}, err
	}
	id.LifeNumber = 1
	return id, nil
}
func (p *adapterPreparation) CreateInputLaunch(_ context.Context, launch inputdelivery.Launch) error {
	p.launch = &launch
	return nil
}

type adapterSizeRecorder struct {
	*tmuxfix.Recorder
	before, after               []string
	beforeAdapter, afterAdapter string
}

func (c *adapterSizeRecorder) CheckPinnedNewSessionSize(socket, name, cwd string, env map[string]string, command []string, adapter, token, id, storeID string, exclude, unset, forward []string, budget uint64) error {
	c.before, c.beforeAdapter = slices.Clone(command), adapter
	return new(tmux.Client).CheckPinnedNewSessionSize(socket, name, cwd, env, command, adapter, token, id, storeID, exclude, unset, forward, budget)
}
func (c *adapterSizeRecorder) NewSessionWithPinnedEnvironment(socket, name, cwd string, env map[string]string, command []string, adapter, token, id, storeID string, exclude, unset, forward []string) (tmux.CreateReply, error) {
	c.after, c.afterAdapter = slices.Clone(command), adapter
	if err := new(tmux.Client).CheckPinnedNewSessionSize(socket, name, cwd, env, command, adapter, token, id, storeID, exclude, unset, forward, 0); err != nil {
		return tmux.CreateReply{}, err
	}
	return c.NewSessionWithEnvPolicy(socket, name, cwd, env, command, token, id, storeID, exclude, unset, forward)
}

// b.xdb/2b: preflight sizes aliases before resources; final create sizes the
// same adapter after the real native preparer adds its log/keymap settings.
func TestPinnedNativeLaunchSizeBoundaries(t *testing.T) {
	// Serial: the actual native preparer uses a temporary HOME for its evidence.
	for _, oversized := range []bool{false, true} {
		name := "native settings sized at final create"
		if oversized {
			name = "alias overflow precedes preparation"
		}
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			const secret = "b-xdb-synthetic-secret-31"
			selected := secret
			if oversized {
				selected += strings.Repeat("x", 131067-len(secret))
			}
			p := &adapterPreparation{}
			c := &adapterSizeRecorder{Recorder: tmuxfix.NewRecorder()}
			req := CreateRequest{Agent: "codex", OrdinaryInputSafe: true, PinnedEnvironment: true,
				EnvironmentAdapter: "/adapter/agent-director", Socket: "/fixture/socket", Name: "adapter-native", CWD: t.TempDir(),
				Env: map[string]string{"KEY": selected}, Command: []string{"/provider/codex"}, Input: p,
				ProgramVersion: &inputdelivery.ProgramVersion{Program: "/provider/codex", Output: "codex-cli 0.159.2"},
				Token:          "fedcba9876543210", StoreID: "0123456789abcdef", InstanceID: "adapter-native"}
			before := maps.Clone(req.Env)
			err := CheckCreateSize(req, c)
			if oversized {
				var size *tmux.LaunchSizeError
				if !errors.As(err, &size) || p.launch != nil || len(c.SocketCallsOf(tmux.CallCreate)) != 0 {
					t.Fatalf("alias preflight missed early refusal (%T)", err)
				}
				if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
					t.Fatal("preflight created native resources")
				}
				return
			}
			if err != nil || p.launch != nil {
				t.Fatalf("preflight failed or prepared native resources (%T)", err)
			}
			out := CreateAndLabel(c, req)
			if out.Kind != CreateLabelled || p.launch == nil || len(c.after) <= len(c.before) || !slices.Contains(c.after, `log_dir="`+p.launch.EvidenceDir+`"`) {
				t.Fatal("final create did not size the native-prepared command")
			}
			if c.beforeAdapter != req.EnvironmentAdapter || c.afterAdapter != req.EnvironmentAdapter || !maps.Equal(req.Env, before) {
				t.Fatal("adapter or logical selection changed")
			}
			record, err := json.Marshal(p.launch)
			if err != nil || strings.Contains(string(record), secret) {
				t.Fatal("selected value entered a persisted native record")
			}
		})
	}
}
