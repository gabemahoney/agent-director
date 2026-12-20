package store

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/oplog"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
)

type timingWriter func([]byte) (int, error)

func (f timingWriter) Write(p []byte) (int, error) { return f(p) }

// b.6pa: measure real transaction boundaries with virtual phase durations;
// acquiring a competing writer from the logger proves logging follows release.
func TestWriteTransactionDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		name           string
		body           time.Duration
		rollback, busy bool
		want           string
	}{
		{"below_threshold", 249 * time.Millisecond, false, false, ""},
		{"threshold", 250 * time.Millisecond, false, false, "wait_ms=0 body_ms=250 commit_ms=0 rollback_ms=0 close_ms=0 held_ms=250 durable=true outcome=committed"},
		{"commit_phases", 260 * time.Millisecond, false, false, "wait_ms=30 body_ms=260 commit_ms=40 rollback_ms=0 close_ms=0 held_ms=300 durable=true outcome=committed"},
		{"rollback", 260 * time.Millisecond, true, false, "wait_ms=0 body_ms=260 commit_ms=0 rollback_ms=50 close_ms=0 held_ms=310 durable=true outcome=rollback"},
		{"failed_begin", 0, false, true, "wait_ms=300 body_ms=0 commit_ms=0 rollback_ms=0 close_ms=0 held_ms=0 durable=true outcome=begin_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, path := newRelayRow(t, "on", StateWorking)
			other, err := openContextSQLite(path, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			// An immediate refusal exercises the no-held-time rule without
			// spending the configured busy allowance in this test.
			s.busyTimeoutMs = 0
			now := time.Unix(100, 0)
			var output bytes.Buffer
			logger := log.New(timingWriter(func(p []byte) (int, error) {
				if tc.busy {
					// This lock belongs to the test's other writer, not s.
					return output.Write(p)
				}
				if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
					t.Errorf("logger ran under writer lock: %v", err)
				}
				if _, err := other.Exec("ROLLBACK"); err != nil {
					t.Error(err)
				}
				return output.Write(p)
			}), "", 0)
			ctx := oplog.WithInvocation(context.Background(), logger, "mcp", "kill")
			ctx = context.WithValue(ctx, writeTimingClockKey{}, func() time.Time { return now })
			ctx = context.WithValue(ctx, writeOperationKey{}, "phase_test")
			stop, err := ObserveSQLiteForTest(s, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{AfterExec: func(_ context.Context, q string, _ error) {
					switch q {
					case "BEGIN IMMEDIATE":
						if tc.busy {
							now = now.Add(300 * time.Millisecond)
						} else if tc.name == "commit_phases" {
							now = now.Add(30 * time.Millisecond)
						}
					case "COMMIT":
						if tc.name == "commit_phases" {
							now = now.Add(40 * time.Millisecond)
						}
					case "ROLLBACK":
						if tc.rollback {
							now = now.Add(50 * time.Millisecond)
						}
					}
				}})
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := stop(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			if tc.busy {
				if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
					t.Fatal(err)
				}
				defer other.Exec("ROLLBACK")
			}
			bodyErr := errors.New("injected body error: secret payload must not be logged")
			err = s.inDurableWriteTxContext(ctx, DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
				now = now.Add(tc.body)
				if tc.rollback {
					return bodyErr
				}
				result, err := conn.ExecContext(ctx, "UPDATE spawns SET liveness_note=? WHERE instance_id=?", "secret binding must not be logged", relayID)
				if err == nil {
					if count, rowsErr := result.RowsAffected(); rowsErr != nil || count != 1 {
						return fmt.Errorf("diagnostic mutation affected %d rows: %v", count, rowsErr)
					}
				}
				return err
			})
			if tc.busy && !errors.Is(err, ErrStoreBusy) || tc.rollback && !errors.Is(err, bodyErr) || !tc.busy && !tc.rollback && err != nil {
				t.Fatalf("write: %v", err)
			}
			want := ""
			if tc.want != "" {
				want = fmt.Sprintf("store: slow write transaction pid=%d role=mcp verb=kill operation=phase_test %s\n", os.Getpid(), tc.want)
			}
			if output.String() != want {
				t.Fatalf("diagnostic=%q; want %q", output.String(), want)
			}
		})
	}
}

// b.6pa: concurrent MCP verbs inherit their own attribution through worker
// contexts; no mutable client/store "current verb" can mislabel another call.
func TestWriteDiagnosticInvocationViews(t *testing.T) {
	s, _ := newRelayRow(t, "on", StateWorking)
	var output bytes.Buffer
	s = s.WithContext(oplog.WithInvocation(context.Background(), log.New(&output, "", 0), "api", "open"))
	var wg sync.WaitGroup
	for _, verb := range []string{"get", "kill"} {
		view := s.WithDiagnosticInvocation(context.Background(), "mcp", verb)
		wg.Add(1)
		go func() {
			defer wg.Done()
			now := time.Unix(100, 0)
			ctx := context.WithValue(context.Background(), writeTimingClockKey{}, func() time.Time { return now })
			if err := view.inWriteTxContext(ctx, DefaultLockWait, func(context.Context, *sql.Conn) error { now = now.Add(250 * time.Millisecond); return nil }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("diagnostics=%q", output.String())
	}
	for _, verb := range []string{"get", "kill"} {
		if strings.Count(output.String(), "role=mcp verb="+verb+" ") != 1 {
			t.Fatalf("wrong invocation labels: %q", output.String())
		}
	}
}

// b.6pa: identical driver causes at BEGIN, callback and COMMIT have different
// retry authority. Text and wrapped driver errors must remain unchanged.
func TestBeginImmediateBusyClassification(t *testing.T) {
	s, path := newRelayRow(t, "on", StateWorking)
	other, err := openContextSQLite(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err = s.db.Exec("PRAGMA busy_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	if _, err = other.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	err = s.inImmediateTx("", func(context.Context, *sql.Conn) error { t.Fatal("callback after refused BEGIN"); return nil })
	if _, releaseErr := other.Exec("ROLLBACK"); releaseErr != nil {
		t.Fatal(releaseErr)
	}
	var busy *beginImmediateBusy
	if !BeginImmediateBusy(err) || !errors.As(err, &busy) || !isBusy(err) || err.Error() != "begin: "+busy.error.Error() {
		t.Fatalf("BEGIN classification: %v", err)
	}
	cause := busy.error
	for _, phase := range []string{"callback", "commit"} {
		t.Run(phase, func(t *testing.T) {
			stop, err := ObserveSQLiteForTest(s, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{AfterCommit: func(context.Context) error {
					if phase == "commit" {
						return cause
					}
					return nil
				}})
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := stop(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			err = s.inImmediateTx("", func(context.Context, *sql.Conn) error {
				if phase == "callback" {
					return cause
				}
				return nil
			})
			if BeginImmediateBusy(err) || !errors.Is(err, cause) {
				t.Fatalf("%s classification: %v", phase, err)
			}
			if phase == "commit" && !strings.HasPrefix(err.Error(), "commit: ") {
				t.Fatalf("changed commit error: %v", err)
			}
		})
	}
}

// b.6pa CR1: deferred/autocommit scope measurements are honest upper bounds,
// use the actual production writers and never log before their lock releases.
func TestDeferredAndAutocommitWriteDiagnostics(t *testing.T) {
	for _, kind := range []string{"deferred", "autocommit"} {
		t.Run(kind, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWorking)
			other, err := openContextSQLite(path, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			now := time.Unix(100, 0)
			var output bytes.Buffer
			ctx := oplog.WithInvocation(context.Background(), log.New(timingWriter(func(p []byte) (int, error) {
				if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
					t.Errorf("scope logged while locked: %v", err)
				}
				if _, err := other.Exec("ROLLBACK"); err != nil {
					t.Error(err)
				}
				return output.Write(p)
			}), "", 0), "hook", "PermissionRequest")
			ctx = WithWriteTimingClockForTest(ctx, func() time.Time { return now })
			s = s.WithContext(ctx)
			defer s.Close()
			stop, err := ObserveSQLiteForTest(s, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{AfterExec: func(_ context.Context, q string, _ error) {
					if kind == "deferred" && strings.Contains(q, "INSERT INTO permission_requests") || kind == "autocommit" && strings.Contains(q, "UPDATE busy_send_launches SET phase") {
						now = now.Add(300 * time.Millisecond)
					}
				}})
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := stop(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			operation, outcome := "UpsertOpenPermissionRequestResult", "committed"
			if kind == "deferred" {
				_, applied, err := s.UpsertOpenPermissionRequestResult(relayID, agentGate("PermissionRequest", ""), tokenA, "Bash", `{"secret":"binding"}`, 0, "hook")
				if err != nil || !applied.Applied {
					t.Fatalf("deferred writer: %v %v", applied, err)
				}
			} else {
				operation, outcome = "MarkBusySendLaunchUncertain", "completed"
				if err := s.MarkBusySendLaunchUncertain(relayID, "no-candidate"); err != nil {
					t.Fatal(err)
				}
			}
			want := fmt.Sprintf("store: slow write scope pid=%d role=hook verb=PermissionRequest operation=%s measurement=scope_upper_bound scope_ms=300 durable=false outcome=%s\n", os.Getpid(), operation, outcome)
			if output.String() != want {
				t.Fatalf("scope diagnostic=%q; want %q", output.String(), want)
			}
		})
	}
}

// b.6pa CR1: an uncertain deferred finish cannot log while its physical
// connection may retain the lock, even when DB.Close returns before its lease.
func TestUncertainWriteScopeWaitsForDisposal(t *testing.T) {
	s, path := newRelayRow(t, "off", StateWorking)
	other, err := openContextSQLite(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	lease, err := s.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if _, err := lease.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	var output bytes.Buffer
	ctx := WithWriteTimingClockForTest(oplog.WithInvocation(context.Background(), log.New(&output, "", 0), "hook", "SessionStart"), func() time.Time { return now })
	timing := newWriteTiming(ctx, "uncertain_scope", false)
	timing.beginAt = now
	now = now.Add(300 * time.Millisecond)
	s.finishWriteScope(timing, "unconfirmed", true)
	if output.Len() != 0 {
		t.Fatal("uncertain scope logged before release")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatal("Close logged while a physical lease retained the lock")
	}
	if _, err := lease.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("store: slow write scope pid=%d role=hook verb=SessionStart operation=uncertain_scope measurement=scope_upper_bound scope_ms=300 durable=false outcome=unconfirmed\n", os.Getpid())
	if output.String() != want {
		t.Fatalf("disposed scope=%q; want %q", output.String(), want)
	}
	if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
}
