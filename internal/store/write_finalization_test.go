package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/oplog"
)

// b.6pa TR2: observe real finalizer errors and physical disposal, including a
// failed rollback that retains the SQLite writer lock until native Close.
func TestImmediateDiagnosticUncertainFinalization(t *testing.T) {
	for _, phase := range []string{"commit", "rollback"} {
		t.Run(phase, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWorking)
			other, err := openContextSQLite(path, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			var original string
			if err := other.QueryRow("SELECT COALESCE(liveness_note,'') FROM spawns WHERE instance_id=?", relayID).Scan(&original); err != nil {
				t.Fatal(err)
			}
			committedValue := original + "-diagnostic-committed"
			var elapsed atomic.Int64
			now := func() time.Time { return time.Unix(100, 0).Add(time.Duration(elapsed.Load())) }
			advance := func(d time.Duration) { elapsed.Add(int64(d)) }
			var output bytes.Buffer
			var writes atomic.Int32
			logger := log.New(timingWriter(func(p []byte) (int, error) {
				writes.Add(1)
				if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
					t.Errorf("diagnostic retained writer lock: %v", err)
				}
				if _, err := other.Exec("ROLLBACK"); err != nil {
					t.Error(err)
				}
				return output.Write(p)
			}), "", 0)
			ctx := WithWriteTimingClockForTest(oplog.WithInvocation(context.Background(), logger, "hook", "Stop"), now)
			ctx = context.WithValue(ctx, writeOperationKey{}, "immediate_finalization")
			s = s.WithContext(ctx)
			b, _ := installNativeBoundary(t, s, path)
			park, release, closing := nativeBarrier(t)
			b.closeFirst = func() { advance(300 * time.Millisecond); park() }
			bodyErr, finalErr := errors.New("injected callback failure"), errors.New("injected finalizer failure")
			b.before = func(_ context.Context, q string) error {
				if phase == "rollback" && q == "ROLLBACK" {
					advance(50 * time.Millisecond)
					return finalErr
				}
				return nil
			}
			b.afterExec = func(_ context.Context, q string, _ error) {
				if q == "BEGIN IMMEDIATE" {
					advance(10 * time.Millisecond)
				}
				if phase == "commit" && q == "ROLLBACK" {
					advance(50 * time.Millisecond)
				}
			}
			if phase == "commit" {
				b.afterCommit = func(context.Context) error { advance(40 * time.Millisecond); return finalErr }
			}
			done := make(chan error, 1)
			go func() {
				done <- s.inWriteTx(DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
					advance(260 * time.Millisecond)
					result, err := conn.ExecContext(ctx, "UPDATE spawns SET liveness_note=? WHERE instance_id=?", committedValue, relayID)
					if err != nil {
						return err
					}
					if count, err := result.RowsAffected(); err != nil || count != 1 {
						return fmt.Errorf("diagnostic mutation affected %d rows: %v", count, err)
					}
					if phase == "rollback" {
						return bodyErr
					}
					return nil
				})
			}()
			awaitNativeEvent(t, closing, "diagnostic disposal")
			if writes.Load() != 0 {
				t.Error("diagnostic emitted before physical disposal returned")
			}
			if phase == "rollback" {
				if _, err := other.Exec("BEGIN IMMEDIATE"); !isBusy(err) {
					t.Errorf("failed rollback did not retain its native lock: %v", err)
				}
			}
			release()
			select {
			case err = <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("writer did not finish after disposal")
			}
			commit, held, outcome := 40, 650, "unconfirmed"
			if phase == "commit" {
				if !errors.Is(err, errCommitUnconfirmed) || !errors.Is(err, finalErr) || errors.Is(err, ErrStoreBusy) {
					t.Fatalf("commit SQL outcome=%v", err)
				}
			} else {
				commit, held, outcome = 0, 610, "disposed"
				if !errors.Is(err, bodyErr) {
					t.Fatalf("rollback replaced callback outcome: %v", err)
				}
			}
			want := fmt.Sprintf("store: slow write transaction pid=%d role=hook verb=Stop operation=immediate_finalization wait_ms=10 body_ms=260 commit_ms=%d rollback_ms=50 close_ms=300 held_ms=%d durable=false outcome=%s\n", os.Getpid(), commit, held, outcome)
			if writes.Load() != 1 || output.String() != want {
				t.Fatalf("diagnostic=%q writes=%d; want %q", output.String(), writes.Load(), want)
			}
			var value string
			if err := other.QueryRow("SELECT COALESCE(liveness_note,'') FROM spawns WHERE instance_id=?", relayID).Scan(&value); err != nil {
				t.Fatal(err)
			}
			wantValue := original
			if phase == "commit" {
				wantValue = committedValue
			}
			if value != wantValue {
				t.Fatalf("native SQL liveness_note=%q; want %q", value, wantValue)
			}
		})
	}
}

// b.6pa TR2: the real scopedWriteTx finalizers, rather than a manually set
// uncertain flag, must defer one honest scope line until pool disposal.
func TestDeferredDiagnosticUncertainFinalization(t *testing.T) {
	for _, phase := range []string{"commit", "rollback"} {
		t.Run(phase, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWorking)
			other, err := openContextSQLite(path, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			var original string
			if err := other.QueryRow("SELECT COALESCE(liveness_note,'') FROM spawns WHERE instance_id=?", relayID).Scan(&original); err != nil {
				t.Fatal(err)
			}
			committedValue := original + "-diagnostic-committed"
			var elapsed atomic.Int64
			now := func() time.Time { return time.Unix(100, 0).Add(time.Duration(elapsed.Load())) }
			advance := func(d time.Duration) { elapsed.Add(int64(d)) }
			var output bytes.Buffer
			var writes atomic.Int32
			ctx := WithWriteTimingClockForTest(oplog.WithInvocation(context.Background(), log.New(timingWriter(func(p []byte) (int, error) {
				writes.Add(1)
				if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
					t.Errorf("deferred log retained native lock: %v", err)
				}
				if _, err := other.Exec("ROLLBACK"); err != nil {
					t.Error(err)
				}
				return output.Write(p)
			}), "", 0), "hook", "SessionStart"), now)
			s = s.WithContext(ctx)
			b, _ := installNativeBoundary(t, s, path)
			park, release, closing := nativeBarrier(t)
			b.closeFirst = func() { advance(300 * time.Millisecond); park() }
			failure := errors.New("injected deferred finalizer failure")
			b.before = func(_ context.Context, q string) error {
				if phase == "rollback" && q == "ROLLBACK" {
					advance(50 * time.Millisecond)
					return failure
				}
				return nil
			}
			b.afterExec = func(_ context.Context, q string, _ error) {
				if q == "BEGIN" {
					advance(10 * time.Millisecond)
				}
			}
			if phase == "commit" {
				b.afterCommit = func(context.Context) error { advance(40 * time.Millisecond); return failure }
			}
			tx, err := s.beginDeferredWrite("deferred_finalization")
			if err != nil {
				t.Fatal(err)
			}
			finalized := false
			defer func() {
				if !finalized {
					// A failed setup assertion must not leave a transaction
					// behind the deliberately failing rollback/close hooks.
					release()
					b.before, b.afterExec, b.afterCommit = nil, nil, nil
					if err := tx.Rollback(); err != nil {
						t.Error(err)
					}
				}
			}()
			advance(260 * time.Millisecond)
			result, err := tx.Exec("UPDATE spawns SET liveness_note=? WHERE instance_id=?", committedValue, relayID)
			if err != nil {
				t.Fatal(err)
			}
			if count, err := result.RowsAffected(); err != nil || count != 1 {
				t.Fatalf("diagnostic mutation affected %d rows: %v", count, err)
			}
			if phase == "commit" {
				err = tx.Commit()
			} else {
				err = tx.Rollback()
			}
			finalized = true
			if !errors.Is(err, failure) {
				t.Fatalf("finalizer outcome=%v; want injected cause", err)
			}
			if writes.Load() != 0 {
				t.Fatal("deferred finalizer logged without disposal proof")
			}
			done := make(chan error, 1)
			go func() { done <- s.Close() }()
			awaitNativeEvent(t, closing, "deferred physical disposal")
			if writes.Load() != 0 {
				t.Error("deferred log ran inside physical close")
			}
			if phase == "rollback" {
				if _, err := other.Exec("BEGIN IMMEDIATE"); !isBusy(err) {
					t.Errorf("failed deferred rollback lost held-lock control: %v", err)
				}
			}
			release()
			select {
			case err = <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("deferred close did not finish")
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			scope, outcome := 610, "unconfirmed"
			if phase == "rollback" {
				scope, outcome = 620, "rollback_unconfirmed"
			}
			want := fmt.Sprintf("store: slow write scope pid=%d role=hook verb=SessionStart operation=deferred_finalization measurement=scope_upper_bound scope_ms=%d durable=false outcome=%s\n", os.Getpid(), scope, outcome)
			if writes.Load() != 1 || output.String() != want {
				t.Fatalf("scope=%q writes=%d; want %q", output.String(), writes.Load(), want)
			}
			var value string
			if err := other.QueryRow("SELECT COALESCE(liveness_note,'') FROM spawns WHERE instance_id=?", relayID).Scan(&value); err != nil {
				t.Fatal(err)
			}
			wantValue := original
			if phase == "commit" {
				wantValue = committedValue
			}
			if value != wantValue {
				t.Fatalf("deferred SQL liveness_note=%q; want %q", value, wantValue)
			}
		})
	}
}
