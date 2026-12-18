package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// b.6pa CR2: exercise the real gated writer, its native busy-handler override,
// restoration and disposal. Existing real SQLite boundary fixtures own setup.
func TestHookStopScopedWriterBoundaries(t *testing.T) {
	for _, phase := range []string{"deadline_busy", "restored", "cancel_after_update", "restore_failure"} {
		t.Run(phase, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWorking)
			s.busyTimeoutMs = 2000
			b, _ := installNativeBoundary(t, s, path)
			assertDeadlineConnectionReusable(t, s) // initialize before installing faults
			other, err := openContextSQLite(path, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var setup, restore, busy, closed atomic.Int32
			var injected atomic.Bool
			b.closeFirst = func() { closed.Add(1) }
			failure := errors.New("injected restore failure")
			b.before = func(_ context.Context, q string) error {
				if q == "PRAGMA busy_timeout = 0" {
					setup.Add(1)
				}
				if q == fmt.Sprintf("PRAGMA busy_timeout = %d", s.busyTimeoutMs) {
					restore.Add(1)
					if phase == "restore_failure" && injected.CompareAndSwap(false, true) {
						return failure
					}
				}
				return nil
			}
			b.afterExec = func(_ context.Context, q string, err error) {
				if q == "BEGIN IMMEDIATE" && isBusy(err) {
					busy.Add(1)
				}
				if phase == "cancel_after_update" && err == nil && strings.HasPrefix(strings.TrimSpace(q), "UPDATE spawns") && injected.CompareAndSwap(false, true) {
					cancel()
				}
			}
			if phase == "deadline_busy" {
				if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
					t.Fatal(err)
				}
				defer other.Exec("ROLLBACK")
				var deadlineCancel context.CancelFunc
				ctx, deadlineCancel = context.WithTimeout(ctx, 75*time.Millisecond)
				defer deadlineCancel()
			}
			start := time.Now()
			_, applied, err := s.ApplyHookTransitionResult(relayID, agentGate("Stop", "").WithWriteContext(ctx), StateWaiting, false, "Stop", "", false)
			if setup.Load() != 1 {
				t.Fatalf("production scoped setup=%d", setup.Load())
			}
			switch phase {
			case "deadline_busy":
				if !errors.Is(err, context.DeadlineExceeded) || applied.Applied || busy.Load() == 0 || time.Since(start) > time.Second {
					t.Fatalf("deadline write: applied=%v err=%v busy=%d elapsed=%v", applied, err, busy.Load(), time.Since(start))
				}
				if _, err := other.Exec("ROLLBACK"); err != nil {
					t.Fatal(err)
				}
			case "cancel_after_update":
				if !errors.Is(err, context.Canceled) || applied.Applied || !injected.Load() {
					t.Fatalf("cancellation: %v %v", applied, err)
				}
			default:
				if err != nil || !applied.Applied || restore.Load() != 1 {
					t.Fatalf("committed write: %v %v restore=%d", applied, err, restore.Load())
				}
			}
			b.stopObservingAfterCleanup(t, s)
			assertDeadlineConnectionReusable(t, s)
			wantOpens := int32(2)
			if phase == "restored" {
				wantOpens = 1
			}
			if b.opens.Load() != wantOpens || closed.Load() != wantOpens-1 {
				t.Fatalf("opens=%d closes=%d; want %d/%d", b.opens.Load(), closed.Load(), wantOpens, wantOpens-1)
			}
			if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
				t.Fatalf("writer lock leaked: %v", err)
			}
			if _, err := other.Exec("ROLLBACK"); err != nil {
				t.Fatal(err)
			}
			row, err := s.GetSpawn(relayID)
			wantState := StateWaiting
			if phase == "deadline_busy" || phase == "cancel_after_update" {
				wantState = StateWorking
			}
			if err != nil || row.State != wantState {
				t.Fatalf("row=%s err=%v; want %s", row.State, err, wantState)
			}
		})
	}
}
