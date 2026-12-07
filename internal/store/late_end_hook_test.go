package store_test

// b.iyw: exercise durable predecessor ordering through the real hook consumer,
// without depending on the representation the store chooses for its fence.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

const lateHistorySession = "44444444-4444-4444-8444-444444444444"

func lateHistoryPrompt(n int) string {
	return fmt.Sprintf("%08x-aaaa-4aaa-8aaa-aaaaaaaaaaaa", n)
}

// Reuse the store's pane/process/clock fixtures; only payload construction is
// local because these tests vary the number of starts and session boundaries.
func lateHistoryHook(t *testing.T, f *v5Store, id, session, event, prompt string, fields map[string]any, configure ...func(*hook.HandleConfig)) {
	t.Helper()
	p := hgAgentParent(t, f, id)
	parent := commitHookParent{procfix.New()}
	parent.Set(p.pid, procfix.Alive(p.start))
	clock := &commitHookClock{Clock: tmuxfix.NewClock(time.Now())}
	payload := map[string]any{
		"hook_event_name": event, "session_id": session,
		"transcript_path": filepath.Join(t.TempDir(), session+".jsonl"),
		"prompt_id":       prompt, "notification_type": "idle_prompt", "error": "invalid_request",
	}
	for key, value := range fields {
		if value == nil {
			delete(payload, key)
		} else {
			payload[key] = value
		}
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	hc := hook.HandleConfig{
		Env: func(key string) string {
			if key == "AGENT_DIRECTOR_INSTANCE_ID" {
				return id
			}
			return ""
		},
		ParentPID: func() int { return p.pid }, ParentProc: parent,
		Clock: clock, Now: clock.Now,
	}
	for _, apply := range configure {
		apply(&hc)
	}
	if err := hook.Handle(context.Background(), bytes.NewReader(b), &out, f.s, hc, log.New(io.Discard, "", 0)); err != nil || out.Len() != 0 {
		t.Fatalf("%s = stdout %q, %v; want empty, nil", event, out.String(), err)
	}
}

func TestClaudeLateEndHistoryBound(t *testing.T) {
	for _, event := range []string{"Stop", "StopFailure", "Notification"} {
		for _, tc := range []struct {
			name    string
			starts  int
			upper   bool
			applies bool
		}{
			{"oldest_of_eight_predecessors", 9, false, false},
			{"evicted_ninth_predecessor", 10, false, true},
			{"UUID_case_is_not_a_new_identity", 2, true, false},
		} {
			t.Run(event+"/"+tc.name, func(t *testing.T) {
				f := newV5Store(t)
				id := hgSeed(t, f, hgRow{state: store.StateWaiting, session: lateHistorySession})
				for n := 1; n <= tc.starts; n++ {
					lateHistoryHook(t, f, id, lateHistorySession, "UserPromptSubmit", lateHistoryPrompt(n), nil)
				}
				before := hgRawRow(t, f, id)
				if before["state"] != store.StateWorking || before["turn_starts"] != int64(tc.starts) {
					t.Fatalf("start sequence not established: %v", before)
				}
				prompt := lateHistoryPrompt(1)
				if tc.upper {
					prompt = strings.ToUpper(prompt)
				}
				lateHistoryHook(t, f, id, lateHistorySession, event, prompt, nil)
				after := hgRawRow(t, f, id)
				if tc.applies {
					if after["state"] != store.StateWaiting || after["row_version"].(int64) <= before["row_version"].(int64) {
						t.Errorf("untracked predecessor should retain fallback behavior: state %v, version %v", after["state"], after["row_version"])
					}
				} else if !reflect.DeepEqual(before, after) {
					t.Errorf("known predecessor changed stored row: state %v -> %v, version %v -> %v", before["state"], after["state"], before["row_version"], after["row_version"])
				}
			})
		}
	}
}

func TestClaudeLateEndResetControls(t *testing.T) {
	for _, event := range []string{"Stop", "StopFailure", "Notification"} {
		for _, boundary := range []string{"session_round_trip", "erased_history", "new_launch"} {
			t.Run(event+"/"+boundary, func(t *testing.T) {
				f := newV5Store(t)
				id := hgSeed(t, f, hgRow{state: store.StateWaiting, session: lateHistorySession})
				for n := 1; n <= 2; n++ {
					lateHistoryHook(t, f, id, lateHistorySession, "UserPromptSubmit", lateHistoryPrompt(n), nil)
				}
				session := lateHistorySession
				switch boundary {
				case "session_round_trip":
					// No new turn may rebuild history between S -> T -> S:
					// the outgoing session's history must actually be cleared.
					for _, rotated := range []string{"55555555-5555-4555-8555-555555555555", lateHistorySession} {
						lateHistoryHook(t, f, id, rotated, "SessionStart", "", map[string]any{"source": "compact"})
					}
				case "erased_history":
					// An older writer can replace evidence after the starts.
					// Preserve all other evidence while removing the optional fence.
					if _, err := openBusySendRaw(t, f.path).Exec(`UPDATE spawns SET state_evidence=json_remove(state_evidence, '$.claude_end') WHERE instance_id=?`, id); err != nil {
						t.Fatal(err)
					}
				case "new_launch":
					lateHistoryHook(t, f, id, session, "SessionEnd", "", map[string]any{"reason": "prompt_input_exit"})
					hgMove(t, f, id, hgExamine(t, f, id))
					pane := store.LaunchIdentity{Token: moveToken, Socket: moveSocket, PaneID: apitest.TestPaneID,
						PanePID: apitest.TestPanePID, PaneStarttime: apitest.LinuxProcStarttime}
					if res, err := f.s.RecordLaunchIdentity(id, hgExamine(t, f, id).RowVersion, moveToken, pane); err != nil || res != store.CondApplied {
						t.Fatalf("new launch identity = %v, %v", res, err)
					}
					lateHistoryHook(t, f, id, session, "SessionStart", "", map[string]any{"source": "resume"})
					lateHistoryHook(t, f, id, session, "UserPromptSubmit", lateHistoryPrompt(3), nil)
				}
				before := hgColumns(t, f, id)
				if boundary != "new_launch" && (before.TurnStarts != int64(2) || before.SessionID != lateHistorySession) {
					t.Fatalf("reset control rebuilt the turn or failed to return to S: starts %v, session %v", before.TurnStarts, before.SessionID)
				}
				lateHistoryHook(t, f, id, session, event, lateHistoryPrompt(1), nil)
				if row := hgColumns(t, f, id); row.State != store.StateWaiting || row.RowVersion != before.RowVersion.(int64)+1 {
					t.Errorf("%s after %s: state %v, version %v; want waiting and one applied write after version %v", event, boundary, row.State, row.RowVersion, before.RowVersion)
				}
			})
		}
	}
}
