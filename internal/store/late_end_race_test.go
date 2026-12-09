package store_test

// b.iyw: causally interleave a committed start with every independent end
// effect. The observer is on the end's store; starts use another connection.

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

type lateRaceAdmission struct {
	kind         string
	at, revision int64
}

type lateRaceSnapshot struct {
	row       map[string]any
	request   store.PermissionRow
	subagents apitest.SubagentRows
	admission lateRaceAdmission
	wake      time.Time
}

type lateRaceEnv struct {
	in                      *busySendInbox
	f, rival                *v5Store
	steer                   *store.BusySendHandover
	event, wake, transcript string
	at                      time.Time
	before                  lateRaceSnapshot
}

func newLateRaceEnv(t *testing.T, event, boundary string) *lateRaceEnv {
	t.Helper()
	var in *busySendInbox
	var steer *store.BusySendHandover
	if event == "Notification" {
		in = newBusySendInbox(t)
	} else {
		var revision int64
		in, steer, revision = newBusySendIssuedAt(t, store.BusySendBoundaryToolBoundary)
		in.clock.Advance(time.Millisecond)
		in.output(t, steer, revision, store.BusySendOutputComplete)
	}
	r := &lateRaceEnv{in: in, f: &v5Store{t: t, s: in.s, path: in.path}, steer: steer, event: event,
		at: time.Now().Add(5 * time.Second), transcript: filepath.Join(t.TempDir(), in.dest.SessionID+".jsonl")}
	setBusySendFact(t, in.path, `UPDATE spawns SET relay_mode='on' WHERE instance_id=?`, in.id)
	r.fire(t, r.f, "UserPromptSubmit", lateHistoryPrompt(1), nil)
	if boundary == "notification_check_permission" {
		storefix.ApplyAgentHook(t, in.s, in.id, "PermissionRequest", in.dest.SessionID)
	} else if boundary == "notification_refresh" {
		storefix.ApplyAgentHook(t, in.s, in.id, "Stop", in.dest.SessionID)
	}
	// Factory insertion preserves the chosen lifecycle state. The request's
	// creation second precedes the injected end entry without a wall-clock wait.
	// SeedPermissionRequest defaults to a pre-v7 request with no settle
	// deadline. Give this current relay request a finite deadline, otherwise
	// FallbackClock correctly has no deadline clock to persist for that shape.
	if _, err := apitest.SeedPermissionRequest(in.path, in.id, "Bash", apitest.PermissionTimes(
		time.Time{}, time.Now(), r.at.Add(-2*time.Second), time.Time{}, time.Time{}, "")); err != nil {
		t.Fatal(err)
	}
	requests, err := in.s.PermissionRequestsForSpawn(in.id)
	if err != nil || len(requests) != 1 {
		t.Fatalf("requests = %+v, %v", requests, err)
	}
	if _, err := in.s.RecordPermissionFallbacks(r.at.Add(-time.Second), store.DefaultLockWait,
		[]store.FallbackObservation{{RequestID: requests[0].RequestID, ProcessGone: true}}); err != nil {
		t.Fatal(err)
	}
	old := r.at.Add(-3 * time.Second).UnixMilli()
	if err := apitest.SeedSubagentLaunch(in.path, in.id, "toolu-race", apitest.WithClaimableOpenedAt(old)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"arace-listed", "arace-absent"} {
		if err := apitest.SeedSubagent(in.path, in.id, id, apitest.WithSubagentConfirmed(false),
			apitest.WithSubagentRunMode("background"), apitest.WithSubagentOpenedAt(old)); err != nil {
			t.Fatal(err)
		}
	}
	in.admit(t, store.BusySendWaitTurn, "Held until the current turn ends")
	r.wake = in.routeFacts(t).WakePath
	if err := os.WriteFile(r.wake, nil, 0600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(1_000_000_000, 0)
	if err := os.Chtimes(r.wake, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.transcript, nil, 0600); err != nil {
		t.Fatal(err)
	}
	other, err := store.Open(in.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	r.rival = &v5Store{t: t, s: other, path: in.path}
	r.before = r.snapshot(t)
	if r.before.row["turn_starts"] != int64(1) || r.before.row["jsonl_path"] != nil || r.before.request.ProvenGone() || r.before.request.FallbackAt.IsZero() || r.before.request.PreV7() {
		t.Fatalf("unqualified race setup: starts=%v, path=%v, proven=%v, fallback=%v, settled=%v",
			r.before.row["turn_starts"], r.before.row["jsonl_path"], r.before.request.ProvenGone(), r.before.request.FallbackAt, r.before.request.SettledAt)
	}
	return r
}

func (r *lateRaceEnv) fire(t *testing.T, f *v5Store, event, prompt string, fields map[string]any) {
	t.Helper()
	lateHistoryHook(t, f, r.in.id, r.in.dest.SessionID, event, prompt, fields, func(hc *hook.HandleConfig) {
		env := hc.Env
		hc.Env = func(key string) string {
			if key == hook.EnvRelayMode {
				return "on"
			}
			return env(key)
		}
		hc.Now = func() time.Time { return r.at }
		hc.Start = r.at
		hc.RelayHookGone = func(store.PermissionRow) bool { return false }
	})
}

func (r *lateRaceEnv) end(t *testing.T, missingID bool) {
	t.Helper()
	fields := map[string]any{"transcript_path": r.transcript, "background_tasks": []any{
		map[string]any{"id": "arace-listed", "type": "subagent", "status": "running"},
		map[string]any{"id": "arace-created", "type": "subagent", "status": "running"},
	}}
	if missingID {
		fields["prompt_id"] = nil
	}
	r.fire(t, r.f, r.event, lateHistoryPrompt(1), fields)
}

func (r *lateRaceEnv) snapshot(t *testing.T) lateRaceSnapshot {
	t.Helper()
	// The end may already hold its store's sole connection at the locked
	// wake seam. Observe committed permission facts through the rival pool.
	requests, err := r.rival.s.PermissionRequestsForSpawn(r.in.id)
	if err != nil || len(requests) != 1 {
		t.Fatalf("requests = %+v, %v", requests, err)
	}
	sub, err := apitest.ReadSubagentRows(r.in.path, r.in.id)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(r.wake)
	if err != nil {
		t.Fatal(err)
	}
	s := lateRaceSnapshot{row: hgRawRow(t, r.f, r.in.id), request: requests[0], subagents: sub, wake: info.ModTime()}
	if r.steer != nil {
		s.admission.kind, s.admission.at, s.admission.revision = r.in.admission(t, r.steer, 0)
	}
	return s
}

// rank counts already-completed effects: proof, state, subagent, steer,
// wake, heal. Notification has neither subagent closure nor steer admission.
func (r *lateRaceEnv) progress(t *testing.T, s lateRaceSnapshot, rank int) {
	t.Helper()
	if s.request.ProvenGone() != (rank >= 1) || rank >= 1 && s.request.ProvenGoneHow != store.ProvenGoneTurnEnd {
		t.Errorf("proof before seam = %v/%s; rank %d", s.request.ProvenGone(), s.request.ProvenGoneHow, rank)
	}
	wantState, writes := r.before.row["state"], int64(0)
	if rank >= 2 {
		wantState, writes = store.StateWaiting, 1
	}
	if rank >= 6 {
		writes++
	}
	if s.row["state"] != wantState || s.row["row_version"] != r.before.row["row_version"].(int64)+writes {
		t.Errorf("state/version before seam = %v/%v; want %v/%d", s.row["state"], s.row["row_version"], wantState, r.before.row["row_version"].(int64)+writes)
	}
	if rank < 3 || r.event == "Notification" {
		if !reflect.DeepEqual(s.subagents, r.before.subagents) {
			t.Error("subagent effects occurred before their boundary")
		}
	} else {
		if len(s.subagents.Launches) != 0 || len(s.subagents.Entries) != 3 {
			t.Errorf("earlier subagent effects missing: %+v", s.subagents)
		}
		for _, e := range s.subagents.Entries {
			if e.SubagentID == "arace-absent" {
				if e.State != "lost" || e.CloseReason != "absent_from_snapshot" {
					t.Errorf("earlier close missing: %+v", e)
				}
			} else if e.Confirmed != int64(1) || e.State != "running" {
				t.Errorf("earlier create/confirm missing: %+v", e)
			}
		}
	}
	wantAdmission := r.before.admission
	if rank >= 4 && r.steer != nil {
		wantAdmission = lateRaceAdmission{string(store.BusySendAdmissionNativeSignal), r.at.UnixMilli(), wantAdmission.revision + 1}
	}
	if s.admission != wantAdmission {
		t.Errorf("admission before seam = %+v; want %+v", s.admission, wantAdmission)
	}
	if touched := !s.wake.Equal(r.before.wake); touched != (rank >= 5) {
		t.Errorf("wake touched before seam = %v; rank %d", touched, rank)
	}
	wantPath := r.before.row["jsonl_path"]
	if rank >= 6 {
		wantPath = r.transcript
	}
	if s.row["jsonl_path"] != wantPath {
		t.Errorf("path before seam = %v; want %v", s.row["jsonl_path"], wantPath)
	}
}

func TestClaudeLateEndGenerationRaces(t *testing.T) {
	for _, event := range []string{"Stop", "StopFailure", "Notification"} {
		boundaries := []struct {
			name string
			rank int
		}{{"proof", 0}, {"wake", 4}, {"heal", 5}}
		if event == "Notification" {
			boundaries = append(boundaries, struct {
				name string
				rank int
			}{"notification_working", 1}, struct {
				name string
				rank int
			}{"notification_check_permission", 1}, struct {
				name string
				rank int
			}{"notification_refresh", 1})
		} else {
			boundaries = append(boundaries, struct {
				name string
				rank int
			}{"steer_read", 0}, struct {
				name string
				rank int
			}{"state", 1}, struct {
				name string
				rank int
			}{"subagent", 2}, struct {
				name string
				rank int
			}{"steer", 3})
		}
		for _, boundary := range boundaries {
			t.Run(event+"/"+boundary.name, func(t *testing.T) {
				r := newLateRaceEnv(t, event, boundary.name)
				var afterStart lateRaceSnapshot
				calls := 0
				store.ObserveClaudeEndEffectForTest(r.in.s, func(effect string) {
					if effect != boundary.name {
						return
					}
					calls++
					r.progress(t, r.snapshot(t), boundary.rank)
					// At proof this is specifically after MAX(request_id)'s
					// pre-read. At subagent it is after the advisory work read.
					r.fire(t, r.rival, "UserPromptSubmit", lateHistoryPrompt(2), nil)
					afterStart = r.snapshot(t)
					if afterStart.row["turn_starts"] != int64(2) {
						t.Fatal("the competing start did not commit")
					}
				})
				t.Cleanup(func() { store.ObserveClaudeEndEffectForTest(r.in.s, nil) })
				r.end(t, false)
				if calls != 1 {
					t.Fatalf("boundary %s ran %d times; want 1", boundary.name, calls)
				}
				if after := r.snapshot(t); !reflect.DeepEqual(after, afterStart) {
					t.Errorf("old end wrote after the new start at %s:\n got %+v\nwant %+v", boundary.name, after, afterStart)
				}
			})
		}
	}
}

func TestClaudeLateEndGenerationIdentityControls(t *testing.T) {
	for _, tc := range []struct {
		boundary  string
		rank      int
		missingID bool
	}{
		{"state", 1, false}, {"wake", 4, false}, {"wake", 4, true},
	} {
		name := tc.boundary + "/same_prompt_ID"
		if tc.missingID {
			name = tc.boundary + "/missing_end_ID"
		}
		t.Run(name, func(t *testing.T) {
			r := newLateRaceEnv(t, "StopFailure", tc.boundary)
			calls := 0
			var afterStart lateRaceSnapshot
			store.ObserveClaudeEndEffectForTest(r.in.s, func(effect string) {
				if effect != tc.boundary {
					return
				}
				calls++
				r.progress(t, r.snapshot(t), tc.rank)
				r.fire(t, r.rival, "UserPromptSubmit", lateHistoryPrompt(1), nil)
				afterStart = r.snapshot(t)
				if afterStart.row["turn_starts"] != int64(2) {
					t.Fatal("same-ID start did not advance generation")
				}
			})
			t.Cleanup(func() { store.ObserveClaudeEndEffectForTest(r.in.s, nil) })
			r.end(t, tc.missingID)
			if calls != 1 {
				t.Fatalf("boundary calls = %d; want 1", calls)
			}
			if after := r.snapshot(t); !reflect.DeepEqual(after, afterStart) {
				t.Errorf("old end wrote across a generation with no UUID mismatch:\n got %+v\nwant %+v", after, afterStart)
			}
		})
	}
}

func TestClaudeLateEndGenerationUncontendedControls(t *testing.T) {
	for _, event := range []string{"Stop", "StopFailure", "Notification"} {
		t.Run(event, func(t *testing.T) {
			r := newLateRaceEnv(t, event, "")
			r.end(t, false)
			r.progress(t, r.snapshot(t), 6)
		})
	}
}

func TestClaudeLateEndWakeTouchHoldsStartLock(t *testing.T) {
	r := newLateRaceEnv(t, "StopFailure", "")
	begun, done := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var acquired, touchedBeforeStart atomic.Bool
	store.ObserveDecisionExecForTest(t, r.rival.s, r.in.path, func(_ context.Context, q string) error {
		if q == "BEGIN IMMEDIATE" {
			once.Do(func() { close(begun) })
		}
		return nil
	}, func(_ context.Context, q string, err error) {
		if q == "BEGIN IMMEDIATE" && err == nil {
			acquired.Store(true)
			info, statErr := os.Stat(r.wake)
			touchedBeforeStart.Store(statErr == nil && !info.ModTime().Equal(r.before.wake))
		}
	})
	calls := 0
	store.ObserveClaudeEndEffectForTest(r.in.s, func(effect string) {
		if effect != "wake_touch_locked" {
			return
		}
		calls++
		r.progress(t, r.snapshot(t), 4)
		probe, err := openBusySendRaw(t, r.in.path).Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer probe.Close()
		if _, err = probe.ExecContext(context.Background(), "PRAGMA busy_timeout = 0"); err != nil {
			t.Fatal(err)
		}
		if _, err = probe.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err == nil || !strings.Contains(err.Error(), "database is locked") {
			if err == nil {
				_, _ = probe.ExecContext(context.Background(), "ROLLBACK")
			}
			t.Fatalf("touch callback's write lock not held: %v", err)
		}
		go func() { defer close(done); r.fire(t, r.rival, "UserPromptSubmit", lateHistoryPrompt(2), nil) }()
		awaitSignal(t, begun, "the competing start's BEGIN IMMEDIATE")
		select {
		case <-done:
			t.Error("competing start returned before touch lock released")
		default:
		}
		// Return without waiting for the start to commit. The writer's
		// after-BEGIN observer verifies it only acquired after the touch.
	})
	t.Cleanup(func() { store.ObserveClaudeEndEffectForTest(r.in.s, nil) })
	r.end(t, false)
	awaitSignal(t, done, "competing start after touch")
	if calls != 1 || !acquired.Load() || !touchedBeforeStart.Load() {
		t.Errorf("locked touch calls %d, start acquired %v, touched before start %v", calls, acquired.Load(), touchedBeforeStart.Load())
	}
	if row := hgRawRow(t, r.f, r.in.id); row["state"] != store.StateWorking || row["turn_starts"] != int64(2) {
		t.Errorf("competing start did not complete: %v", row)
	}
}
