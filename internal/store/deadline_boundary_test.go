package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
)

// deadlineBoundary wraps the existing SQLite observation connector at the driver boundary.
type deadlineBoundary struct {
	execHookConnector
	before       func(context.Context, string) error
	afterNext    func(context.Context, string, error)
	afterCommit  func(context.Context) error
	afterExec    func(context.Context, string, error)
	afterConnect func()
	closeFirst   func()
	opens        atomic.Int32
}

func (b *deadlineBoundary) Connect(ctx context.Context) (driver.Conn, error) {
	c, err := b.execHookConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if b.afterConnect != nil {
		b.afterConnect()
	}
	return b.wrap(c, b.opens.Add(1) == 1), nil
}

// Adapt existing fixture hooks to the shared real-driver observation boundary.
func (b *deadlineBoundary) wrap(c driver.Conn, first bool) *sqliteobserve.Conn {
	return sqliteobserve.WrapConn(c, sqliteobserve.Hooks{
		Before: func(ctx context.Context, q string) error {
			if b.before != nil {
				return b.before(ctx, q)
			}
			return nil
		},
		AfterNext: func(ctx context.Context, q string, err error) {
			if b.afterNext != nil {
				b.afterNext(ctx, q, err)
			}
		},
		AfterExec: func(ctx context.Context, q string, err error) {
			if b.afterExec != nil {
				b.afterExec(ctx, q, err)
			}
		},
		AfterCommit: func(ctx context.Context) error {
			if b.afterCommit != nil {
				return b.afterCommit(ctx)
			}
			return nil
		},
		Close: func() {
			if first && b.closeFirst != nil {
				b.closeFirst()
			}
		},
	})
}

func installDeadlineBoundary(t *testing.T, s *Store, path string) *deadlineBoundary {
	t.Helper()
	b := &deadlineBoundary{execHookConnector: execHookConnector{
		drv: s.db.Driver(), dsn: fmt.Sprintf("%s?_pragma=busy_timeout(%d)&_pragma=foreign_keys(1)", path, s.busyTimeoutMs), hook: func(string) {},
	}}
	db := sql.OpenDB(b)
	db.SetMaxOpenConns(1)
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s.db = db
	t.Cleanup(func() { _ = db.Close() })
	return b
}

// ObserveDecisionBoundaryForTest shares the real SQLite seam with external public recovery tests.
func ObserveDecisionBoundaryForTest(t *testing.T, s *Store, path string, before func(context.Context, string) error, afterCommit func(context.Context) error) {
	t.Helper()
	b := installDeadlineBoundary(t, s, path)
	b.before, b.afterCommit = before, afterCommit
}

// ObserveDecisionExecForTest is ObserveDecisionBoundaryForTest that also sees
// each statement's result once SQLite has run it (a ROLLBACK that has landed).
func ObserveDecisionExecForTest(t *testing.T, s *Store, path string, before func(context.Context, string) error, afterExec func(context.Context, string, error)) {
	t.Helper()
	b := installDeadlineBoundary(t, s, path)
	b.before, b.afterExec = before, afterExec
}

// ErrCommitUnconfirmedForTest is errCommitUnconfirmed for those external recovery tests.
var ErrCommitUnconfirmedForTest = errCommitUnconfirmed

// ObserveReturningRowsForTest shares actual native rows with this package's external tests.
func ObserveReturningRowsForTest(t *testing.T, s *Store, path string, afterNext func(context.Context, string, error)) func() {
	t.Helper()
	b, _ := installNativeBoundary(t, s, path)
	lease, err := s.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = lease.Close()
	b.afterNext = afterNext
	return func() { b.stopObservingAfterCleanup(t, s) }
}

func boundedDecision(s *Store, ctx context.Context, wait time.Duration) (bool, error) {
	return s.WithContext(ctx).DecideRelayRequest(relayID, tokenA, "allow", "", "test", time.Time{}, wait)
}

func (b *deadlineBoundary) stopObservingAfterCleanup(t *testing.T, s *Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b.before, b.afterCommit, b.afterNext = nil, nil, nil
	_ = conn.Close()
}

func assertDeadlineConnectionReusable(t *testing.T, s *Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var busy int
	if err := s.db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil || busy != s.busyTimeoutMs {
		t.Fatalf("reused busy_timeout=%d, %v; want %d", busy, err, s.busyTimeoutMs)
	}
	if _, err := s.db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("reused connection has an open transaction: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
}

func assertDeadlineDatabaseReusable(t *testing.T, s *Store, path, decision string) {
	t.Helper()
	assertDeadlineConnectionReusable(t, s)
	withRaw(t, path, func(db *sql.DB) {
		var got sql.NullString
		if err := db.QueryRow("SELECT decision FROM permission_requests WHERE instance_id=? AND request_token=?", relayID, tokenA).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got.String != decision {
			t.Errorf("independent decision=%q; want %q", got.String, decision)
		}
	})
}

func TestDecisionSetupPragmaFailureBeforeBegin(t *testing.T) {
	ioFailure := errors.New("fixture: setup I/O failure")
	for _, tc := range []struct {
		name    string
		failure error
		busy    bool
	}{
		{"canceled", context.Canceled, true},
		{"deadline", context.DeadlineExceeded, true},
		{"ordinary error with canceled context", ioFailure, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, path := newRelayRow(t, "on", StateWorking)
			insertRelay(t, s, relayReq(tokenA))
			b := installDeadlineBoundary(t, s, path)
			// Establish the physical connection before the original setup budget.
			lease, err := s.db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			_ = lease.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			var setup, begins, commits atomic.Int32
			b.before = func(sqlCtx context.Context, q string) error {
				switch q {
				case "BEGIN IMMEDIATE":
					begins.Add(1)
				case "COMMIT":
					commits.Add(1)
				case "PRAGMA busy_timeout = 0":
					setup.Add(1)
					if tc.failure != context.DeadlineExceeded {
						cancel()
					}
					<-sqlCtx.Done()
					return fmt.Errorf("driver setup: %w", tc.failure)
				}
				return nil
			}
			start := time.Now()
			written, err := boundedDecision(s, ctx, 5*time.Second)
			if written || !errors.Is(err, tc.failure) || errors.Is(err, ErrStoreBusy) != tc.busy {
				t.Errorf("setup failure: written=%v err=%v; want cause=%v busy=%v", written, err, tc.failure, tc.busy)
			}
			if elapsed := time.Since(start); elapsed > 1100*time.Millisecond {
				t.Errorf("setup exceeded original deadline allowance: %v", elapsed)
			}
			b.stopObservingAfterCleanup(t, s)
			if setup.Load() != 1 || begins.Load() != 0 || commits.Load() != 0 {
				t.Errorf("setup=%d BEGIN=%d COMMIT=%d; want 1/0/0", setup.Load(), begins.Load(), commits.Load())
			}
			assertDeadlineDatabaseReusable(t, s, path, "")
			if b.opens.Load() != 2 {
				t.Errorf("failed setup connection reused: opens=%d; want replacement connection", b.opens.Load())
			}
		})
	}
}

func TestDecisionAbsoluteDeadlineAtSQLiteBoundaries(t *testing.T) {
	// b.ozw: real SQL reaches the selected boundary before expiry starts.
	for _, phase := range []string{"precommit SQL", "BEGIN phase parking", "rollback", "restore", "commit response"} {
		t.Run(phase, func(t *testing.T) {
			s, path := newRelayRow(t, "on", StateWorking)
			insertRelay(t, s, relayReq(tokenA))
			b := installDeadlineBoundary(t, s, path)
			ctx := newBoundaryDeadline()
			defer ctx.end(context.Canceled)
			deadline, _ := ctx.Deadline()
			var reached, commits atomic.Int32
			expired := make(chan time.Time, 1)
			park := func(sqlCtx context.Context) error {
				reached.Add(1)
				select {
				case expired <- time.Now():
				default:
				}
				ctx.end(context.DeadlineExceeded)
				<-sqlCtx.Done()
				return sqlCtx.Err()
			}
			forced := errors.New("fixture: fail update before rollback")
			b.before = func(sqlCtx context.Context, q string) error {
				if got, ok := sqlCtx.Deadline(); !ok || got.After(deadline) {
					t.Errorf("%s received renewed SQL deadline %v, want <= %v", q, got, deadline)
				}
				if q == "COMMIT" {
					commits.Add(1)
				}
				update := strings.Contains(q, "UPDATE permission_requests")
				if phase == "rollback" && update {
					return forced
				}
				blocked := phase == "precommit SQL" && update || phase == "BEGIN phase parking" && q == "BEGIN IMMEDIATE" || phase == "rollback" && q == "ROLLBACK" || phase == "restore" && q == fmt.Sprintf("PRAGMA busy_timeout = %d", s.busyTimeoutMs)
				if blocked {
					return park(sqlCtx)
				}
				return nil
			}
			if phase == "commit response" {
				b.afterCommit = park
			}
			// The wait exceeds the nominal deadline so a renewed SQL deadline fails.
			written, err := decisionWithWatchdog(t, s, ctx, 2*time.Hour)
			if reached.Load() != 1 {
				t.Fatalf("actual %s boundary reached %d times", phase, reached.Load())
			}
			if elapsed := time.Since(<-expired); elapsed > time.Second {
				t.Errorf("deadline overrun: %v", elapsed)
			}
			wantDecision := ""
			switch phase {
			case "restore":
				wantDecision = "allow"
				if !written || err != nil {
					t.Errorf("committed before canceled cleanup: %v, %v", written, err)
				}
			case "commit response":
				wantDecision = "allow"
				if written || err == nil || errors.Is(err, ErrStoreBusy) || !strings.Contains(err.Error(), "outcome unconfirmed") {
					t.Errorf("uncertain commit=%v, %v; want internal unconfirmed, never busy", written, err)
				}
			case "rollback":
				if written || !errors.Is(err, forced) {
					t.Errorf("precommit failure=%v, %v", written, err)
				}
			default:
				if written || !errors.Is(err, ErrStoreBusy) {
					t.Errorf("expired precommit=%v, %v", written, err)
				}
				if commits.Load() != 0 {
					t.Error("COMMIT attempted after precommit expiry")
				}
			}
			// Await cleanup through an ordinary pool lease before switching off the boundary.
			b.stopObservingAfterCleanup(t, s)
			assertDeadlineDatabaseReusable(t, s, path, wantDecision)
		})
	}
}

func TestDecisionCleanupQuarantinesNoncancelableClose(t *testing.T) {
	// b.ozw: cancellation, quarantine and replacement while Close is blocked.
	// TestDecisionUncooperativeNativeBoundaries/close owns deadline-based release.
	s, path := newRelayRow(t, "on", StateWorking)
	insertRelay(t, s, relayReq(tokenA))
	b := installDeadlineBoundary(t, s, path)
	closing, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	b.closeFirst = func() { close(closing); <-release }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	expired := make(chan time.Time, 1)
	b.before = func(ctx context.Context, q string) error {
		if strings.Contains(q, "UPDATE permission_requests") {
			expired <- time.Now()
			cancel()
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	written, err := decisionWithWatchdog(t, s, ctx, DefaultLockWait)
	if written || !errors.Is(err, ErrStoreBusy) || !errors.Is(err, context.Canceled) {
		t.Fatalf("decision=%v, %v", written, err)
	}
	if elapsed := time.Since(<-expired); elapsed > time.Second {
		t.Errorf("cancellation overrun with Close blocked: %v", elapsed)
	}
	select {
	case <-closing:
	case <-time.After(2 * time.Second):
		t.Fatal("discard never reached actual driver Close")
	}
	blocked, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	if _, err := s.WithContext(blocked).GetPermissionRequestWithin(relayID, tokenA, time.Second); !errors.Is(err, ErrStoreBusy) {
		t.Errorf("quarantined lease escaped: %v", err)
	}
	if b.opens.Load() != 1 {
		t.Errorf("opened %d connections while disposal was blocked", b.opens.Load())
	}
	unblock()
	assertDeadlineDatabaseReusable(t, s, path, "")
	if b.opens.Load() != 2 {
		t.Errorf("unsafe connection reused after discard: opens=%d", b.opens.Load())
	}
}

// decisionWithWatchdog bounds broken cancellation without budgeting real SQL.
func decisionWithWatchdog(t *testing.T, s *Store, ctx context.Context, wait time.Duration) (bool, error) {
	t.Helper()
	type result struct {
		written bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		written, err := boundedDecision(s, ctx, wait)
		done <- result{written, err}
	}()
	select {
	case r := <-done:
		return r.written, r.err
	case <-time.After(10 * time.Second):
		t.Fatal("decision did not return after boundary cancellation")
		return false, nil
	}
}

func TestDecisionExpiredContextCannotRenewAcquisitionOrZeroWait(t *testing.T) {
	for _, wait := range []time.Duration{0, 5 * time.Second} {
		t.Run(wait.String(), func(t *testing.T) {
			s, path := newRelayRow(t, "on", StateWorking)
			insertRelay(t, s, relayReq(tokenA))
			b := installDeadlineBoundary(t, s, path)
			var statements atomic.Int32
			b.before = func(context.Context, string) error { statements.Add(1); return nil }
			lease, err := s.db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			<-ctx.Done()
			_ = lease.Close()
			written, err := boundedDecision(s, ctx, wait)
			if written || !errors.Is(err, ErrStoreBusy) || statements.Load() != 0 {
				t.Errorf("expired original context ran SQL: written=%v err=%v statements=%d", written, err, statements.Load())
			}
			assertDeadlineDatabaseReusable(t, s, path, "")
		})
	}
}

func TestDecisionLateAcquisitionRetainsOriginalSQLDeadline(t *testing.T) {
	// b.sym: scheduling decides when acquisition is late, not whether SQL is reached.
	s, path := newRelayRow(t, "on", StateWorking)
	insertRelay(t, s, relayReq(tokenA))
	b := installDeadlineBoundary(t, s, path)
	lease, err := s.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	ctx := newBoundaryDeadline()
	defer ctx.end(context.Canceled)
	deadline, _ := ctx.Deadline()
	var reached atomic.Bool
	var commits atomic.Int32
	b.before = func(sqlCtx context.Context, q string) error {
		if got, ok := sqlCtx.Deadline(); !ok || got.After(deadline) {
			t.Errorf("late acquisition renewed SQL deadline: %v", got)
		}
		if q == "COMMIT" {
			commits.Add(1)
		}
		if strings.Contains(q, "UPDATE permission_requests") {
			reached.Store(true)
			ctx.end(context.DeadlineExceeded)
			<-sqlCtx.Done()
			return sqlCtx.Err()
		}
		return nil
	}
	done := make(chan error, 1)
	go func() { _, err := boundedDecision(s, ctx, 2*time.Hour); done <- err }()
	// Pool statistics prove the actual caller is waiting before acquisition is released.
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	watchdog := time.NewTimer(10 * time.Second)
	defer watchdog.Stop()
	for s.db.Stats().WaitCount == 0 {
		select {
		case <-poll.C:
		case <-watchdog.C:
			t.Fatal("caller did not reach pool acquisition")
		}
	}
	_ = lease.Close()
	select {
	case err := <-done:
		if !errors.Is(err, ErrStoreBusy) || !errors.Is(err, context.DeadlineExceeded) || !reached.Load() {
			t.Errorf("late acquired SQL=%v, reached=%v", err, reached.Load())
		}
	case <-watchdog.C:
		t.Fatal("late acquisition did not return after boundary expiry")
	}
	b.stopObservingAfterCleanup(t, s)
	if commits.Load() != 0 {
		t.Error("COMMIT attempted after precommit expiry")
	}
	assertDeadlineDatabaseReusable(t, s, path, "")
}

// boundaryDeadline (b.sym) ends only at the observed SQL boundary. Its nominal
// hour is shorter than the call's two-hour wait, so renewing SQL's deadline
// still fails; short watchdogs catch hangs without making readiness spend it.
type boundaryDeadline struct {
	context.Context
	at   time.Time
	done chan struct{}
	once sync.Once
	mu   sync.Mutex
	err  error
}

func newBoundaryDeadline() *boundaryDeadline {
	return &boundaryDeadline{Context: context.Background(), at: time.Now().Add(time.Hour), done: make(chan struct{})}
}

func (c *boundaryDeadline) Deadline() (time.Time, bool) { return c.at, true }
func (c *boundaryDeadline) Done() <-chan struct{}       { return c.done }
func (c *boundaryDeadline) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *boundaryDeadline) end(err error) {
	c.once.Do(func() {
		c.mu.Lock()
		c.err = err
		c.mu.Unlock()
		close(c.done)
	})
}

func TestImmediateWorkBudgetView(t *testing.T) {
	// b.j4k: inspect deadlines without waiting for real execution budgets to expire.
	s := &Store{}
	const budget = 5 * time.Minute
	view := s.WithImmediateWorkBudgetForTest(budget)
	outerDeadline := time.Now().Add(30 * time.Second)
	outer, cancel := context.WithDeadline(context.Background(), outerDeadline)
	defer cancel()
	cases := []struct {
		name     string
		store    *Store
		wait     time.Duration
		budget   time.Duration
		deadline time.Time
	}{
		{name: "positive override", store: view, budget: budget},
		{name: "zero restores default", store: view.WithImmediateWorkBudgetForTest(0), budget: immediateWorkBudget},
		{name: "negative restores default", store: view.WithImmediateWorkBudgetForTest(-time.Second), budget: immediateWorkBudget},
		{name: "owner unchanged", store: s, budget: immediateWorkBudget},
		{name: "original view unchanged", store: view, budget: budget},
		{name: "context view retains override", store: view.WithContext(context.Background()), budget: budget},
		{name: "earlier enclosing deadline", store: view.WithContext(outer), deadline: outerDeadline},
		{name: "positive wait unchanged", store: view, wait: 2 * time.Minute, budget: 2 * time.Minute},
		{name: "default wait unbounded", store: view, wait: DefaultLockWait},
		{name: "default wait retains enclosing deadline", store: view.WithContext(outer), wait: DefaultLockWait, deadline: outerDeadline},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := time.Now()
			ctx, cancel := tc.store.operationContext(tc.wait)
			defer cancel()
			after := time.Now()
			got, bounded := ctx.Deadline()
			switch {
			case !tc.deadline.IsZero():
				if !bounded || !got.Equal(tc.deadline) {
					t.Errorf("deadline = %v (bounded=%v); want enclosing %v", got, bounded, tc.deadline)
				}
			case tc.budget > 0:
				if !bounded || got.Before(before.Add(tc.budget)) || got.After(after.Add(tc.budget)) {
					t.Errorf("deadline = %v (bounded=%v); want between %v and %v", got, bounded, before.Add(tc.budget), after.Add(tc.budget))
				}
			default:
				if bounded {
					t.Errorf("deadline = %v; want no deadline", got)
				}
			}
		})
	}
}

func TestDecisionZeroWaitAllowsSQLBeyondAcquisitionAllowance(t *testing.T) {
	// b.ozw: zero-wait transaction regression. Check context construction
	// separately, then give real UPDATE/COMMIT a controlled execution context.
	s, path := newRelayRow(t, "on", StateWorking)
	insertRelay(t, s, relayReq(tokenA))
	b := installDeadlineBoundary(t, s, path)
	caller := newBoundaryDeadline()
	defer caller.end(context.Canceled)
	caller.at = time.Now().Add(500 * time.Millisecond)
	budget, cancel := s.WithContext(caller).operationContext(0)
	defer cancel()
	if deadline, ok := budget.Deadline(); !ok || !deadline.Equal(caller.at) {
		t.Fatalf("zero-wait operation inherited acquisition allowance: %v", deadline)
	}
	ctx := newBoundaryDeadline()
	defer ctx.end(context.Canceled)
	deadline, _ := ctx.Deadline()
	var delayed bool
	b.before = func(sqlCtx context.Context, q string) error {
		if strings.Contains(q, "UPDATE permission_requests") {
			delayed = true
			got, ok := sqlCtx.Deadline()
			if !ok || !got.Equal(deadline) {
				t.Errorf("zero-wait SQL inherited acquisition budget: %v", got)
			}
			timer := time.NewTimer(30 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-sqlCtx.Done():
				return sqlCtx.Err()
			}
		}
		return nil
	}
	written := false
	err := s.inWriteTxContext(ctx, 0, func(sqlCtx context.Context, conn *sql.Conn) error {
		_, err := conn.ExecContext(sqlCtx, "UPDATE permission_requests SET decision = ? WHERE instance_id = ? AND request_token = ?", "allow", relayID, tokenA)
		written = err == nil
		return err
	})
	if !written || err != nil || !delayed {
		t.Fatalf("zero-wait uncontended SQL=%v, %v, delayed=%v", written, err, delayed)
	}
	assertDeadlineDatabaseReusable(t, s, path, "allow")
	if b.opens.Load() != 1 {
		t.Errorf("timely cleanup unnecessarily discarded connection: opens=%d", b.opens.Load())
	}
}

// stalledDone delays each Done() past connGrab, as b.q5r's CPU throttling did:
// a deadline derived from it has passed by the time Done returns.
type stalledDone struct{ context.Context }

func (c stalledDone) Done() <-chan struct{} {
	// The defect needs real elapsed time. Sleep lasts at least this long, so
	// the derived deadline has passed however goroutines are scheduled.
	time.Sleep(2 * connGrab)
	return c.Context.Done()
}

// cancelOnErr ends the caller with cause the first time the store asks for its
// error, which a zero-wait call does only once refused a held connection.
type cancelOnErr struct {
	context.Context
	cancel context.CancelCauseFunc
	cause  error
}

func (c cancelOnErr) Err() error {
	c.cancel(c.cause)
	return context.Cause(c.Context)
}

// lateDeadline's deadline has passed, so runConnectionOperation's returnCtx
// ends at once; its own Done and Err (DeadlineExceeded) follow its embedded one.
type lateDeadline struct{ context.Context }

func (lateDeadline) Deadline() (time.Time, bool) { return time.Time{}, true }

func (c lateDeadline) Err() error {
	if c.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

// TestZeroWaitAdmissionAfterStall (b.q5r): a zero-wait call that reaches the
// free connection or operation slot only after its connGrab has elapsed still
// takes it, and a returned operation call has freed its slot, also when its
// operation failed, so a zero-wait call made at once is admitted. A connection
// another lease holds is refused after the call has queued for it exactly once:
// ErrStoreBusy, also when the caller's deadline has passed by then, or the
// caller's own error if it was canceled. That is boundedConnContext's own
// result; withConnOperation names the cancellation busy (b.wxy).
func TestZeroWaitAdmissionAfterStall(t *testing.T) {
	const refused = "ErrStoreBusy: the store's connection was not free within 0 ms: another call of this process held it"
	grabConn := func(s *Store, ctx context.Context) error {
		conn, _, err := s.boundedConnContext(ctx, 0)
		if err == nil {
			_ = conn.Close()
		}
		return err
	}
	callerEnds := func(cause error) func(*Store, context.Context) error {
		return func(s *Store, ctx context.Context) error {
			ctx, cancel := context.WithCancelCause(ctx)
			defer cancel(nil)
			return grabConn(s, cancelOnErr{ctx, cancel, cause})
		}
	}
	runOperation := func(s *Store, ctx context.Context) error {
		// Hold the worker in its last step until the slot is checked: the
		// slot must already be free when the call returns, not soon after.
		hold := make(chan struct{})
		defer close(hold)
		s.cleanup.hookAfterOperationForTest = func() { <-hold }
		if err := s.runConnectionOperation(ctx, 0, func(*connectionOperation) error { return nil }); err != nil {
			return err
		}
		select {
		case s.cleanup.operationGate <- struct{}{}:
			<-s.cleanup.operationGate
			return nil
		default:
			return errors.New("a returned operation call still held the slot")
		}
	}
	failedOperation := func(s *Store, ctx context.Context) error {
		// Hold the failed call's worker in its last step: a zero-wait call made
		// as soon as it returns must be admitted, not refused ErrStoreBusy.
		hold := make(chan struct{})
		defer close(hold)
		s.cleanup.hookAfterOperationForTest = func() { <-hold }
		failure := errors.New("operation failed")
		if err := s.runConnectionOperation(ctx, 0, func(*connectionOperation) error { return failure }); !errors.Is(err, failure) {
			return fmt.Errorf("the failed operation returned %v; want %v", err, failure)
		}
		return s.runConnectionOperation(ctx, 0, func(*connectionOperation) error { return nil })
	}
	for _, tc := range []struct {
		name    string
		held    bool   // another lease holds the store's one connection
		wantErr string // "" for none
		// An admission that arms connGrab before taking a free slot fails
		// only 1 time in 2 (random select), so repeat.
		attempts int
		admit    func(*Store, context.Context) error
	}{
		{"free connection", false, "", 1, grabConn},
		{"connection held by another lease", true, refused, 1, grabConn},
		{"caller canceled once refused a held connection", true, "store: connection: context canceled", 1, callerEnds(context.Canceled)},
		{"caller's deadline passed once refused a held connection", true, refused, 1, callerEnds(context.DeadlineExceeded)},
		{"free operation slot", false, "", 20, runOperation},
		{"free operation slot after a failed operation", false, "", 1, failedOperation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := openTempStore(t)
			if tc.held {
				defer holdConnection(t, s)()
			}
			if st := s.db.Stats(); st.OpenConnections != 1 || (st.InUse == 1) != tc.held {
				t.Fatalf("pool before the call: %+v; want its one connection held=%v", st, tc.held)
			}
			for i := 1; i <= tc.attempts; i++ {
				ctx, cancel := s.operationContext(0)
				waits := s.db.Stats().WaitCount
				err := tc.admit(s, stalledDone{ctx})
				cancel()
				got := ""
				if err != nil {
					got = err.Error()
				}
				if got != tc.wantErr {
					t.Fatalf("attempt %d after a stall = %q; want %q", i, got, tc.wantErr)
				}
				// Refused only after it queued behind the holder, exactly once.
				if queued := s.db.Stats().WaitCount - waits; tc.held && queued != 1 {
					t.Fatalf("refused after queuing %d times; want once", queued)
				}
			}
		})
	}
}

// holdSlot takes s's operation slot, as an admitted operation holds it, until
// release. Taking it first waits out an operation still holding it.
func holdSlot(t *testing.T, s *Store) (release func()) {
	t.Helper()
	lane := s.cleanup
	lane.operationOnce.Do(func() { lane.operationGate = make(chan struct{}, 1) })
	select {
	case lane.operationGate <- struct{}{}:
	case <-time.After(5 * time.Second):
		t.Fatal("the operation slot stayed held for 5s")
	}
	var once sync.Once
	return func() { once.Do(func() { <-lane.operationGate }) }
}

// cancelWhileWaiting cancels call's caller while it waits for s's held operation
// slot (slot) or connection (!slot), and returns whether its callback ran, and
// its error. deadline gives the caller a deadline already passed
// (lateDeadline), so its context ends with DeadlineExceeded, not Canceled.
func cancelWhileWaiting(t *testing.T, s *Store, slot, deadline bool, call func(*Store, func(context.Context, *sql.Conn) error) error) (bool, error) {
	t.Helper()
	var release func()
	if slot {
		release = holdSlot(t, s)
	} else {
		release = holdConnection(t, s)
	}
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	caller := ctx
	if deadline {
		// The call sees this deadline passed at once; its worker's connection
		// wait sees it only at cancel().
		caller = lateDeadline{ctx}
	}
	var ran atomic.Bool
	waits := s.db.Stats().WaitCount
	errc := make(chan error, 1)
	go func() {
		errc <- call(s.WithContext(caller), func(context.Context, *sql.Conn) error {
			ran.Store(true)
			return nil
		})
	}()
	// The slot wait has no counter, but a cancellation before it takes the
	// same admitOperation branch.
	if !slot {
		waitPoolQueue(t, s.db, waits+1)
	}
	cancel()
	var err error
	select {
	case err = <-errc:
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not return within 5s of its caller's cancellation")
	}
	if slot {
		release()
	}
	// A worker the call left behind has finished before the connection is
	// freed: freed first, it could be handed to the worker after its caller
	// ended, failing it past the wait instead.
	holdSlot(t, s)()
	return ran.Load(), err
}

// cancelAtConnect gives s a fresh pool and cancels call's caller once its
// worker has opened the pool's first connection, which database/sql then
// hands over without looking at the caller's context again. It holds the
// worker there until the call has returned, before withConnOperation can
// publish a result for the caller to return, and returns whether call's
// callback ran, and its error.
func cancelAtConnect(t *testing.T, s *Store, call func(*Store, func(context.Context, *sql.Conn) error) error) (bool, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan struct{})
	installDeadlineBoundary(t, s, s.Path()).afterConnect = func() { cancel(); <-returned }
	var ran atomic.Bool
	errc := make(chan error, 1)
	go func() {
		defer close(returned)
		errc <- call(s.WithContext(ctx), func(context.Context, *sql.Conn) error {
			ran.Store(true)
			return nil
		})
	}()
	var err error
	select {
	case err = <-errc:
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not return within 5s of its caller's cancellation")
	}
	holdSlot(t, s)() // its worker has finished
	return ran.Load(), err
}

// TestCallerCancelledWhileWaitingIsBusy (b.wxy): a caller cancelled before
// BEGIN, while its call waits for the operation slot or the store's one
// connection, gets an error wrapping both ErrStoreBusy and context.Canceled,
// with nothing run, whichever wait it was in.
func TestCallerCancelledWhileWaitingIsBusy(t *testing.T) {
	write := func(maxWait time.Duration) func(*Store, func(context.Context, *sql.Conn) error) error {
		return func(s *Store, fn func(context.Context, *sql.Conn) error) error { return s.inWriteTx(maxWait, fn) }
	}
	read := func(s *Store, fn func(context.Context, *sql.Conn) error) error {
		return s.readWithin(5*time.Second, "", fn)
	}
	for _, tc := range []struct {
		name string
		slot bool // cancelled waiting for the operation slot, else for the connection
		call func(*Store, func(context.Context, *sql.Conn) error) error
	}{
		{"bounded write, slot wait", true, write(5 * time.Second)},
		{"bounded write, connection wait", false, write(5 * time.Second)},
		{"bounded read, slot wait", true, read},
		{"bounded read, connection wait", false, read},
		// No deadline: the caller's abandon error or its worker's, whichever
		// returns first. TestDefaultWaitCallerEndGivesOneError checks the
		// worker's every time.
		{"default-wait write, connection wait", false, write(DefaultLockWait)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := openTempStore(t)
			ran, err := cancelWhileWaiting(t, s, tc.slot, false, tc.call)
			if !errors.Is(err, ErrStoreBusy) || !errors.Is(err, context.Canceled) || ran {
				t.Errorf("%v (callback ran=%v); want an error wrapping ErrStoreBusy and context.Canceled, nothing run", err, ran)
			}
		})
	}
}

// TestDefaultWaitCallerEndGivesOneError (b.wxy): with DefaultLockWait, a
// caller whose context ends before its worker's first statement, in the wait
// for the store's one connection (cancelled or at its own deadline) or as the
// worker takes a connection it has just opened, returns its own abandon error
// or its worker's, whichever is ready first. Holding the worker until the
// caller has returned makes the caller's the abandon error every time, so
// both are seen: they must be one error, wrapping ErrStoreBusy and the
// context's error, with nothing run.
func TestDefaultWaitCallerEndGivesOneError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deadline bool // ended at its deadline, else by its cancellation
		connect  bool // ended as its worker takes a connection it opened, else waiting for the connection
		cause    error
	}{
		{"cancelled", false, false, context.Canceled},
		{"deadline", true, false, context.DeadlineExceeded},
		{"cancelled as it takes the connection", false, true, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := openTempStore(t)
			worker := make(chan error, 1)
			call := func(s *Store, fn func(context.Context, *sql.Conn) error) error {
				ctx, cancel := s.operationContext(DefaultLockWait)
				defer cancel()
				returned := make(chan struct{})
				defer close(returned)
				// Wired as withConnContext wires the call (keep the two in
				// step), its worker held until the caller has returned.
				return s.runConnectionOperation(ctx, DefaultLockWait, func(op *connectionOperation) error {
					err := s.withConnOperation(ctx, DefaultLockWait, op, func(ctx context.Context, conn *sql.Conn, _ int, _ *connectionCleanup) error {
						return fn(ctx, conn)
					})
					worker <- err
					<-returned
					return err
				})
			}
			var ran bool
			var err error
			if tc.connect {
				ran, err = cancelAtConnect(t, s, call)
			} else {
				ran, err = cancelWhileWaiting(t, s, false, tc.deadline, call)
			}
			var workerErr error
			select {
			case workerErr = <-worker:
			default:
				t.Fatal("the call returned without running its worker")
			}
			if !errors.Is(workerErr, ErrStoreBusy) || !errors.Is(workerErr, tc.cause) || fmt.Sprint(workerErr) != fmt.Sprint(err) || ran {
				t.Errorf("worker: %v; caller: %v (callback ran=%v); want one error, wrapping ErrStoreBusy and %v, nothing run", workerErr, err, ran, tc.cause)
			}
		})
	}
}

// TestConnGrabStartsAtSecondLook (b.q5r): database/sql looks at
// connGrabContext's Done once to take a free connection and twice to wait for
// a held one; only the second look starts the grab, and a look after release
// arms nothing.
func TestConnGrabStartsAtSecondLook(t *testing.T) {
	s, _ := openTempStore(t)
	free := newConnGrabContext(context.Background(), s.db)
	conn, err := s.db.Conn(free)
	if err != nil {
		t.Fatalf("the free connection was refused: %v", err)
	}
	_ = conn.Close()
	if free.looks != 1 || free.timer != nil {
		t.Fatalf("taking the free connection: %d looks, timer armed=%v; want 1 look, unarmed", free.looks, free.timer != nil)
	}
	free.release()
	free.Done()
	if free.timer != nil {
		t.Error("a look after release armed the grab timer")
	}

	defer holdConnection(t, s)()
	held := newConnGrabContext(context.Background(), s.db)
	defer held.release()
	start := time.Now()
	if conn, err := s.db.Conn(held); err == nil {
		_ = conn.Close()
		t.Fatal("the held connection was taken; want it refused once the grab ran out")
	}
	if cause, elapsed := context.Cause(held), time.Since(start); held.looks != 2 || cause != errConnGrabElapsed || elapsed < connGrab {
		t.Errorf("held connection: %d looks, grab ended with %v after %v; want 2 looks, %v after at least %v", held.looks, cause, elapsed, errConnGrabElapsed, connGrab)
	}
}
