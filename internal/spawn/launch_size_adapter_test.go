package spawn

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// b.otu: early sizing and final creation must account for the same unset
// wrapper, including the nil-versus-empty fallback, without consuming inputs.
func TestLaunchSizeAdapterClaudeConfigDir(t *testing.T) {
	for _, tc := range []struct {
		name  string
		unset []string
		want  []string
	}{
		{"nil fallback", nil, []string{"PRIVATE", "CLAUDE_CONFIG_DIR"}},
		{"empty suppresses fallback", []string{}, []string{"CLAUDE_CONFIG_DIR"}},
		{"explicit unsets retained", []string{"OTHER"}, []string{"OTHER", "CLAUDE_CONFIG_DIR"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &configDirSizeChecker{Recorder: tmuxfix.NewRecorder()}
			req := CreateRequest{Agent: store.AgentClaude, OrdinaryInputSafe: true,
				Socket: "/own/socket", Name: "config-size", CWD: t.TempDir(),
				Env:     map[string]string{"CLAUDE_CONFIG_DIR": "", "KEEP": "value", "OTHER_EMPTY": ""},
				Command: []string{unsupportedLaunchProgram(t)}, Token: relaunchToken,
				InstanceID: "config-size", StoreID: relaunchStoreID,
				ExcludeEnv: []string{"PRIVATE"}, UnsetEnv: tc.unset, ForwardEnv: []string{"FORWARD"}}
			before := req
			before.Env, before.UnsetEnv = maps.Clone(req.Env), slices.Clone(req.UnsetEnv)
			if err := CheckCreateSize(req, client); err != nil {
				t.Fatal(err)
			}
			if out := CreateAndLabel(client, req); out.Kind != CreateLabelled {
				t.Fatalf("create kind = %v (cause %v)", out.Kind, out.Cause)
			}
			calls := client.SocketCallsOf(tmux.CallCreate)
			if len(calls) != 1 {
				t.Fatalf("creates = %v; want one", calls)
			}
			final := calls[0]
			wantEnv := map[string]string{"KEEP": "value", "OTHER_EMPTY": ""}
			if !maps.Equal(client.checked.Envs, wantEnv) || !slices.Equal(client.checked.UnsetEnv, tc.want) {
				t.Errorf("early size env=%v unset=%v; want env=%v unset=%v", client.checked.Envs, client.checked.UnsetEnv, wantEnv, tc.want)
			}
			if !reflect.DeepEqual(client.checked, final) {
				t.Errorf("size request=%+v; final create=%+v", client.checked, final)
			}
			if !reflect.DeepEqual(req, before) {
				t.Errorf("original request changed: got %+v; want %+v", req, before)
			}
		})
	}
}

type configDirSizeChecker struct {
	*tmuxfix.Recorder
	checked tmuxfix.SocketCall
}

func (c *configDirSizeChecker) CheckNewSessionSize(socket, name, cwd string, env map[string]string, command []string, token, instanceID, storeID string, excluded, unset, forward []string, _ uint64) error {
	c.checked = tmuxfix.SocketCall{Call: tmux.CallCreate, Socket: socket, Target: name, Cwd: cwd,
		Envs: maps.Clone(env), Command: slices.Clone(command), Token: token, InstanceID: instanceID, StoreID: storeID,
		ExcludeEnv: slices.Clone(excluded), UnsetEnv: append([]string(nil), unset...), ForwardEnv: slices.Clone(forward)}
	return nil
}

// b.xhh: nil UnsetEnv inherits ExcludeEnv; a deliberately empty list suppresses
// that fallback. An oversized excluded key reveals whether the wrapper ran.
func TestLaunchSizeAdapterUnsetFallback(t *testing.T) {
	const marker = "PRIVATE-ADAPTER-SIZE-MARKER"
	key := marker + strings.Repeat("x", 131072-len(marker))
	for _, tc := range []struct {
		name    string
		unset   []string
		refused bool
	}{
		{"nil falls back", nil, true},
		{"empty stays empty", []string{}, false},
		{"explicit list wins", []string{"OTHER"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckCreateSize(CreateRequest{Command: []string{"agent"}, InstanceID: "id", ExcludeEnv: []string{key}, UnsetEnv: tc.unset})
			if !tc.refused {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wrapped := fmt.Errorf("outer: %w", err)
			var early *LaunchPreflightError
			var size *tmux.LaunchSizeError
			if !errors.As(wrapped, &early) || !errors.As(wrapped, &size) {
				t.Fatalf("lost preflight/size type through wrapping: %v", wrapped)
			}
			if size.Component != "argument" || size.Index != 5 || size.Size != 131073 || size.Limit != 131072 || size.NUL {
				t.Errorf("unexpected wrapper refusal: %+v", size)
			}
			if !errors.Is(wrapped, size) || !errors.Is(wrapped, early) {
				t.Error("wrapped marker lost its cause identity")
			}
			want := "launch command too large: argument 5 is 131073 bytes including NUL; limit is 131072 bytes; nothing was launched and no row was inserted or changed"
			if err.Error() != want {
				t.Errorf("description = %q, want %q", err.Error(), want)
			}
			if strings.Contains(wrapped.Error(), marker) {
				t.Error("description leaked excluded key")
			}
		})
	}
}

// b.xhh: the early marker unwraps arbitrary causes as well as typed size
// refusals, so callers can classify an error after adding their own context.
func TestLaunchSizeAdapterMarkerUnwrap(t *testing.T) {
	cause := errors.New("budget unavailable")
	early := &LaunchPreflightError{cause: cause}
	wrapped := fmt.Errorf("launch: %w", early)
	var got *LaunchPreflightError
	if !errors.Is(wrapped, cause) || !errors.As(wrapped, &got) || got != early {
		t.Fatal("wrapped early refusal lost its marker or cause")
	}
}
