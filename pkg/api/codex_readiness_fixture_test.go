package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// readinessSpec extends the shared row factory with a fresh, pre-hook Codex
// launch. Readiness API, admission and pause tests must reuse it and
// prepareReadiness: real private files, the production file preparer/reader,
// and killEnv's existing process, tmux, clock and SQLite fixtures.
func readinessSpec(e *killEnv, opts ...apitest.SpawnOption) killRowSpec {
	return codexSpec(store.StatePending, agentAlive, false, append([]apitest.SpawnOption{
		apitest.WithNoPID(), apitest.WithLaunchStartedAt(e.clock.Now().UnixMilli()),
	}, opts...)...)
}

// readinessHook uses the existing pane-parent fixture and the real hook
// handler, including SessionStart source classification and provenance.
func readinessHook(t *testing.T, e *killEnv, r killRow, event, session, path string) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"hook_event_name": event, "source": "startup", "session_id": session, "transcript_path": path, "reason": "other"})
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	err = hook.Handle(context.Background(), bytes.NewReader(raw), &stdout, e.st, hook.HandleConfig{
		Agent: "codex", Env: func(k string) string {
			if k == "AGENT_DIRECTOR_INSTANCE_ID" {
				return r.ID
			}
			return ""
		},
		ParentPID: func() int { return r.AgentPID }, ParentProc: paneParent{pid: r.AgentPID, start: r.AgentStart}, Now: e.clock.Now,
	}, nil)
	if err != nil || stdout.Len() != 0 {
		t.Fatalf("%s hook: stdout=%q err=%v", event, stdout.String(), err)
	}
}

// prepareReadiness prepares the current Start's watched record, without a
// marker. Call writeReadinessMarker at the causal point the agent becomes ready.
// It uses TestMain's temporary HOME and unique store/token paths, not t.Setenv.
func prepareReadiness(t *testing.T, r killRow) string {
	t.Helper()
	dir, err := spawn.LaunchDirectory(r.StoreID, r.Token)
	if err != nil {
		t.Fatal(err)
	}
	c := spawn.ComposedLaunch{
		Files:       []spawn.LaunchFile{{Path: filepath.Join(dir, "codex-readiness.json"), Content: []byte(`{"watched":true,"reason":""}`)}},
		Directories: []string{filepath.Join(dir, "codex-log")},
	}
	if err := spawn.PrepareLaunchFiles(c, r.StoreID, r.Token, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	assertReadiness(t, r.StoreID, r.Token, "watched")
	return filepath.Join(dir, "codex-log", "codex-tui.log")
}

func writeReadinessMarker(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("INFO codex_tui::app::startup: tui startup initial frame scheduled\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func readinessRow(t *testing.T, e *killEnv, id string) api.Spawn {
	t.Helper()
	r, err := e.st.GetSpawn(id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func assertReadinessNoInput(t *testing.T, e *killEnv) {
	t.Helper()
	e.assertNoCalls(t, tmux.CallSendText, tmux.CallSendEnter, tmux.CallSendKey, tmux.CallKillPane, tmux.CallKillSession, tmux.CallCreate)
	if n := e.pc.EnvReads(); n != 0 {
		t.Fatalf("process environment reads = %d; want zero", n)
	}
}

// readinessWriteStore injects a failure/race at the existing store boundary;
// successful writes always delegate to the production guarded transaction.
type readinessWriteStore struct {
	*store.Store
	before func(store.CodexReadinessSample)
	after  func()
	fail   error
	calls  int
}

func (s *readinessWriteStore) MarkCodexReadySample(sample store.CodexReadinessSample, wait time.Duration) (bool, error) {
	s.calls++
	if wait != 0 {
		panic("readiness waited for the writer")
	}
	if s.before != nil {
		s.before(sample)
	}
	if s.fail != nil {
		return false, s.fail
	}
	applied, err := s.Store.MarkCodexReadySample(sample, wait)
	if s.after != nil {
		s.after()
	}
	return applied, err
}
