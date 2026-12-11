package api_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

func assertStaticWakeAtCreate(t *testing.T, call tmuxfix.SocketCall) {
	t.Helper()
	path, err := store.BusySendWakePath(call.StoreID, call.Token)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 0 || info.Mode().Perm() != 0600 {
		t.Errorf("wake at process-create boundary = %v, %v; want pre-existing empty private file %q", info, err, path)
	}
	var settings struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	for i, arg := range call.Command {
		if arg == "--settings" && i+1 < len(call.Command) {
			if err := json.Unmarshal([]byte(call.Command[i+1]), &settings); err != nil {
				t.Fatal(err)
			}
		}
	}
	entries := settings.Hooks["FileChanged"]
	if len(entries) != 2 || entries[1]["matcher"] != path {
		t.Errorf("launch static watch = %#v; want second matcher %q", entries, path)
	}
}

type staticWakeBeforeCreate struct {
	*tmuxfix.Recorder
	t       *testing.T
	created bool
}

func (s *staticWakeBeforeCreate) beforeCreate(token, storeID string, command []string) {
	s.t.Helper()
	s.created = true
	assertStaticWakeAtCreate(s.t, tmuxfix.SocketCall{StoreID: storeID, Token: token, Command: command})
}

func (s *staticWakeBeforeCreate) requireCreated(err error) {
	s.t.Helper()
	if !s.created {
		s.t.Fatalf("HARNESS: no tmux create method intercepted; no boundary assertions ran (API error %v)", err)
	}
}

func (s *staticWakeBeforeCreate) NewSession(socket, name, cwd string, env map[string]string, command []string, token, instance, storeID string) (tmux.CreateReply, error) {
	s.beforeCreate(token, storeID, command)
	return s.Recorder.NewSession(socket, name, cwd, env, command, token, instance, storeID)
}

func (s *staticWakeBeforeCreate) NewSessionWithEnvExclusions(socket, name, cwd string, env map[string]string, command []string, token, instance, storeID string, excluded []string) (tmux.CreateReply, error) {
	s.beforeCreate(token, storeID, command)
	return s.Recorder.NewSessionWithEnvExclusions(socket, name, cwd, env, command, token, instance, storeID, excluded)
}

func (s *staticWakeBeforeCreate) NewSessionWithEnvPolicy(socket, name, cwd string, env map[string]string, command []string, token, instance, storeID string, excluded, unset, forward []string) (tmux.CreateReply, error) {
	s.beforeCreate(token, storeID, command)
	return s.Recorder.NewSessionWithEnvPolicy(socket, name, cwd, env, command, token, instance, storeID, excluded, unset, forward)
}

// b.uc7/C: the same public lifecycle paths must prepare their settings-named
// endpoint before entering the tmux adapter's process-creation operation.
func TestClaudeStaticWakeBeforeLaunch(t *testing.T) {
	// Serial: it changes HOME for per-Launch generated files.
	t.Setenv("HOME", t.TempDir())
	for _, kind := range []string{"spawn", "reuse", "resume"} {
		t.Run(kind, func(t *testing.T) {
			delivery := "busy_send"
			if kind == "resume" {
				e := newResumeEnv(t)
				r := e.seedResumable(t, store.StateEnded)
				if err := apitest.SeedBusySendCoverage(e.dbPath, r.ID, store.BusySendCovered, store.BusySendCovered); err != nil {
					t.Fatal(err)
				}
				adapter := &staticWakeBeforeCreate{Recorder: e.rec, t: t}
				p := ordinaryResumeParams(e.st, r.ID)
				p.InstanceID, p.Delivery = r.ID, &delivery
				_, err := api.Resume(e.store, adapter, e.pc, e.cfg, e.storeID, e.clock.Now, e.lg, p)
				adapter.requireCreated(err)
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			e := newKillEnv(t)
			adapter := &staticWakeBeforeCreate{Recorder: e.rec, t: t}
			cfg := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(cfg, nil, 0600); err != nil {
				t.Fatal(err)
			}
			c, err := api.New(api.Options{StorePath: e.dbPath, ConfigPath: cfg, TmuxClient: adapter})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			api.SetClockForTest(c, e.clock.Now)
			api.SetProcCheckerForTest(c, e.pc)
			p := api.SpawnParams{Agent: "claude", CWD: t.TempDir(), Delivery: &delivery, NoPreTrust: true}
			if kind == "reuse" {
				r := e.seedReusable(t, agentGone, reuseRowSpec{State: store.StateEnded})
				p = rchgParams(t, r, rchgRequest(t))
				p.Delivery = &delivery
			}
			_, err = c.Spawn(p)
			adapter.requireCreated(err)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// b.uc7/C guard: the old API already admitted then hinted once immediately.
// This seam-independent probe preserves that hint before the first turn; the
// serial counter test additionally checks exact count/order on the C seam.
func TestClaudeStaticWakeSendHint(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedRow(t, killRowSpec{SessionID: "9f05bc61-57de-432f-b50b-0b74e05e4f94", Opts: []apitest.SpawnOption{apitest.WithTurnStarts(0)}})
	seedBusyCovered(t, e, r.ID)
	_, touched := busyWake(t, e, r.ID)
	c, _ := e.client(t)
	busyAdmit(t, c, api.SendKeysParams{InstanceID: r.ID, Text: "wake my first turn"})
	if !touched() {
		t.Error("admitted first-turn Message produced no immediate hint")
	}
	if o, err := e.st.ReadBusySendObservation(r.ID, time.Second); err != nil || o == nil || o.HeldCount != 1 {
		t.Fatalf("admission custody = %+v, %v; want one Held", o, err)
	}
	if facts, err := e.st.ReadBusySendRouteFacts(context.Background(), r.ID, store.HookGate{}); err != nil || facts.TurnStarts != 0 {
		t.Fatalf("first-turn setup = %+v, %v", facts, err)
	}
}
