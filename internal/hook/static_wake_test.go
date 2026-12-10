package hook_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// The C hook needs an injectable one-shot touch, analogous to its existing
// preparer. Reflection keeps the absent old field an assertion rather than a
// compiler error; the real touch is always forwarded after observing custody.
func countStaticTouches(t *testing.T, hc *hook.HandleConfig, e *wakeEnv) *int {
	t.Helper()
	calls := new(int)
	field := reflect.ValueOf(hc).Elem().FieldByName("TouchBusySendWake")
	if !field.IsValid() {
		t.Error("option C requires HandleConfig.TouchBusySendWake for exact one-touch observation")
		return calls
	}
	field.Set(reflect.ValueOf(func(path string) error {
		*calls++
		if path != e.endpoint {
			t.Errorf("touch path = %q; want %q", path, e.endpoint)
		}
		row := mustGetSpawn(t, e.st, e.id)
		if row.State == store.StatePending || row.SessionID != wakeSession {
			t.Errorf("touch preceded SessionStart's own durable write: %+v", row)
		}
		return store.TouchBusySendWake(path)
	}))
	return calls
}

// b.uc7/C: SessionStart itself emits only a single hint for existing Held work,
// after its own write. No watchPaths-driven watcher restart is requested.
func TestClaudeStaticSessionStart(t *testing.T) {
	for _, tc := range []struct {
		name          string
		held, resumed bool
	}{
		{"empty", false, false}, {"held", true, false},
		{"resumed-empty", false, true}, {"resumed-held", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls *int
			var before store.BusySendResult
			request := "startup"
			if tc.resumed {
				request = "0"
			}
			old := time.Unix(1700000000, 0)
			configure := func(e *wakeEnv, hc *hook.HandleConfig) {
				if tc.held {
					before = e.result(t, request)
				}
				// Resume preparation creates the new Launch's endpoint before
				// SessionStart; carried custody predates MoveToPending.
				path, err := spawn.PrepareBusySendWake(e.st.StoreID(), e.token)
				if err != nil || path != e.endpoint {
					t.Fatalf("prepare endpoint = %q, %v", path, err)
				}
				calls = countStaticTouches(t, hc, e)
				if err := os.Chtimes(e.endpoint, old, old); err != nil {
					t.Fatal(err)
				}
			}
			var e *wakeEnv
			var got string
			if tc.resumed {
				var texts []string
				if tc.held {
					texts = []string{"already Held"}
				}
				e = newResumedWakeEnvWithHeld(t, texts, configure)
				got = e.sessionStartOutput
			} else {
				e = newWakeEnv(t, store.StatePending, apitest.WithTurnStarts(0), apitest.WithRawAgentArgs(`["--model","opus"]`))
				if tc.held {
					e.admit(t, "startup", "already Held")
				}
				hc := hookConfig(envHook(e.id, ""), e.parent)
				configure(e, &hc)
				payload := e.payload(t, "session-start-startup.json", map[string]any{"transcript_path": writeTranscript(t, wakeSession)})
				got = ssgHandleWith(t, e.st, hc, string(payload), newSilentLogger())
			}
			if got != "" {
				t.Errorf("C SessionStart output = %q; want no watchPaths or other output", got)
			}
			want := 0
			if tc.held {
				want = 1
			}
			if *calls != want {
				t.Errorf("SessionStart touches = %d; want %d", *calls, want)
			}
			info, err := os.Stat(e.endpoint)
			if err != nil {
				t.Fatal(err)
			}
			if info.ModTime().Equal(old) == tc.held {
				t.Errorf("Held=%v mtime=%v; want a hint iff Held", tc.held, info.ModTime())
			}
			if got := e.observe(t).HeldCount; got != int64(want) {
				t.Errorf("SessionStart changed custody: Held=%d want %d", got, want)
			}
			if tc.held {
				if after := e.result(t, request); !reflect.DeepEqual(after, before) {
					t.Errorf("SessionStart changed Held result: %+v; want %+v", after, before)
				}
			}
			facts, err := e.st.ReadBusySendRouteFacts(context.Background(), e.id, store.HookGate{})
			if err != nil || facts.TurnStarts != 0 {
				t.Fatalf("unexpected turn after SessionStart: %+v, %v", facts, err)
			}
		})
	}
}

// b.uc7/G5: a nonrepresentable settings matcher keeps the legacy watchPaths
// output; the fallback must not restore a detached helper.
func TestClaudeStaticSessionStartFallback(t *testing.T) {
	for _, bad := range []string{"pipe|part", "new\nline", "cr\rpart"} {
		t.Run(bad, func(t *testing.T) {
			e := newWakeEnv(t, store.StatePending, apitest.WithTurnStarts(0))
			path := filepath.Join(t.TempDir(), bad, "busy-send-wake")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := apitest.SeedBusySendRoute(e.db, e.id, string(store.BusySendRouteClaudeHooks), path); err != nil {
				t.Fatal(err)
			}
			e.endpoint = path
			hc := hookConfig(envHook(e.id, ""), e.parent)
			hc.PrepareBusySendWake = func(string, string) (string, error) { return path, nil }
			payload := e.payload(t, "session-start-startup.json", map[string]any{"transcript_path": writeTranscript(t, wakeSession)})
			out := ssgHandleWith(t, e.st, hc, string(payload), newSilentLogger())
			var got struct {
				HookSpecificOutput struct {
					HookEventName string
					WatchPaths    []string
				}
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("fallback output %q: %v", out, err)
			}
			if got.HookSpecificOutput.HookEventName != "SessionStart" || !reflect.DeepEqual(got.HookSpecificOutput.WatchPaths, []string{path}) {
				t.Errorf("fallback = %q; want recorded watchPaths", out)
			}
		})
	}
}

// b.uc7/H1: any owned parent FileChanged can drain Held custody; the callback's
// file_path is a hint and is not delivery authority. Ownership gates still apply.
func TestClaudeStaticWakeOtherPath(t *testing.T) {
	for _, path := range []string{"/some/other/file", ""} {
		t.Run(strings.ReplaceAll(path, "/", "_"), func(t *testing.T) {
			e := newWakeEnv(t, store.StateWaiting)
			e.admit(t, "other-path", "wake on another watched file")
			stdout, stderr := &wakeStderr{keep: -1}, &wakeStderr{keep: -1}
			hc := hookConfig(envHook(e.id, ""), e.parent)
			hc.Self, hc.Stderr = wakeHelper, stderr
			err := hook.Handle(context.Background(), strings.NewReader(string(e.fileChanged(t, map[string]any{"file_path": path}))), stdout, e.st, hc, newSilentLogger())
			want := "[agent-director: message 1 of 1]\nwake on another watched file"
			if err != hook.ErrRewake || stderr.String() != want || stdout.String() != "" || e.observe(t).HeldCount != 0 {
				t.Errorf("other-path callback = %v stdout=%q stderr=%q Held=%d; want one owned claim", err, stdout.String(), stderr.String(), e.observe(t).HeldCount)
			}
		})
	}
}
