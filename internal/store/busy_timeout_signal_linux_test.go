//go:build linux

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// TestStoreBusyTimeoutSurvivesSignals (b.vgh) pins the configured locked-store
// wait even when signals interrupt SQLite's sleeps. No transaction work may run.
func TestStoreBusyTimeoutSurvivesSignals(t *testing.T) {
	// Serial: the signaler targets every thread in this test process.
	const busy = 200 * time.Millisecond
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := OpenOrInitWithBusyTimeout(path, int(busy.Milliseconds()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	holdStoreLock(t, path)
	signalStoreThreads(t)
	for attempt := range 5 {
		t.Run(fmt.Sprintf("attempt-%d", attempt+1), func(t *testing.T) {
			var ran bool
			start := time.Now()
			err := s.inWriteTx(DefaultLockWait, func(context.Context, *sql.Conn) error {
				ran = true
				return nil
			})
			elapsed := time.Since(start)
			if !errors.Is(err, ErrStoreBusy) || !isBusy(err) || ran {
				t.Fatalf("write under lock = %v, callback ran %t; want SQLite BUSY before transaction work", err, ran)
			}
			if elapsed < busy {
				t.Errorf("write failed after %v; want at least the configured %v busy timeout despite signals", elapsed, busy)
			}
		})
	}
}

// signalStoreThreads sends SIGURG to every thread every millisecond, including
// whichever thread SQLite sleeps on. Cleanup stops and joins the signaler.
func signalStoreThreads(t *testing.T) {
	t.Helper()
	pid := os.Getpid()
	stop, done, ready := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		started := false
		for {
			entries, err := os.ReadDir("/proc/self/task")
			if err != nil {
				t.Errorf("list threads to signal: %v", err)
				return
			}
			for _, entry := range entries {
				tid, err := strconv.Atoi(entry.Name())
				if err != nil {
					t.Errorf("parse thread ID %q: %v", entry.Name(), err)
					return
				}
				if err := syscall.Tgkill(pid, tid, syscall.SIGURG); err != nil && err != syscall.ESRCH {
					t.Errorf("signal thread %d: %v", tid, err)
					return
				}
			}
			if !started {
				close(ready)
				started = true
			}
			select {
			case <-stop:
				return
			case <-tick.C:
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	select {
	case <-ready:
	case <-done:
		t.Fatal("thread signaler stopped before the first signal round")
	}
}
