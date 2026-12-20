package store

import (
	"context"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/oplog"
)

// slowWriteThreshold detects the unusual holders and acquisition waits without
// turning every transaction into an operational log stream. It is not config.
const slowWriteThreshold = 250 * time.Millisecond

type writeOperationKey struct{}

// Private clock seam for phase tests; production contexts never set it.
type writeTimingClockKey struct{}

// WithWriteTimingClockForTest reuses the phase clock seam across package
// boundaries. It changes diagnostics only, never SQL deadlines or policy time.
func WithWriteTimingClockForTest(ctx context.Context, now func() time.Time) context.Context {
	return context.WithValue(ctx, writeTimingClockKey{}, now)
}

// WithDiagnosticInvocation is an immutable pool view. Only operational labels
// change; callers choose their existing SQL cancellation policy separately.
func (s *Store) WithDiagnosticInvocation(ctx context.Context, role, verb string) *Store {
	scoped := *s
	scoped.callContext = oplog.WithInvocation(ctx, oplog.From(s.callContext).Logger, role, verb)
	return &scoped
}

// Called at the shared writer's entry, before any operation worker is started.
// Function symbols are fixed code labels, never SQL, bindings, ids or paths.
func writeOperation(ctx context.Context) context.Context {
	if ctx.Value(writeOperationKey{}) != nil || oplog.From(ctx).Logger == nil {
		return ctx
	}
	operation := "store_write"
	if pc, _, _, ok := runtime.Caller(2); ok {
		if f := runtime.FuncForPC(pc); f != nil {
			operation = strings.TrimPrefix(f.Name(), "github.com/gabemahoney/agent-director/internal/store.")
		}
	}
	return context.WithValue(ctx, writeOperationKey{}, operation)
}

type writeTiming struct {
	invocation                           oplog.Invocation
	operation                            string
	durable                              bool
	now                                  func() time.Time
	beginAt, acquired, bodyEnd, released time.Time
	wait, commit, rollback, close        time.Duration
	outcome                              string
}

func newWriteTiming(ctx context.Context, operation string, durable bool) *writeTiming {
	v := oplog.From(ctx)
	if v.Logger == nil {
		return nil
	}
	if op, ok := ctx.Value(writeOperationKey{}).(string); ok {
		operation = op
	}
	now := time.Now
	if clock, ok := ctx.Value(writeTimingClockKey{}).(func() time.Time); ok {
		now = clock
	}
	return &writeTiming{invocation: v, operation: operation, durable: durable, now: now, outcome: "begin_error"}
}

func (t *writeTiming) begin(fn func() error) error {
	if t == nil {
		return fn()
	}
	t.beginAt = t.now()
	err := fn()
	end := t.now()
	t.wait = end.Sub(t.beginAt)
	if err == nil {
		t.acquired, t.outcome = end, "rollback"
	}
	return err
}

func (t *writeTiming) commitTx(fn func() error) error {
	if t == nil {
		return fn()
	}
	t.bodyEnd = t.now()
	err := fn()
	end := t.now()
	t.commit = end.Sub(t.bodyEnd)
	if err == nil {
		t.released, t.outcome = end, "committed"
	} else {
		t.outcome = "unconfirmed"
	}
	return err
}

func (t *writeTiming) rollbackTx(fn func() error) error {
	if t == nil {
		return fn()
	}
	start := t.now()
	if t.bodyEnd.IsZero() {
		t.bodyEnd = start
	}
	err := fn()
	end := t.now()
	t.rollback += end.Sub(start)
	if err == nil && t.released.IsZero() && !t.acquired.IsZero() {
		t.released = end
	}
	return err
}

// dispose includes native close on a quarantined connection. Emit only after
// it returns: a failed rollback may retain the lock until physical disposal.
func (t *writeTiming) dispose(fn func()) {
	if t == nil {
		fn()
		return
	}
	start := t.now()
	if t.bodyEnd.IsZero() && !t.acquired.IsZero() {
		t.bodyEnd = start
	}
	fn()
	end := t.now()
	t.close += end.Sub(start)
	if t.released.IsZero() && !t.acquired.IsZero() {
		t.released = end
		if t.outcome == "rollback" {
			t.outcome = "disposed"
		}
	}
	t.emit()
}

func (t *writeTiming) emit() {
	if t.beginAt.IsZero() {
		return // setup failed before BEGIN; no transaction was attempted
	}
	var held, body time.Duration
	if !t.acquired.IsZero() {
		held = t.released.Sub(t.acquired)
		end := t.bodyEnd
		if end.IsZero() {
			end = t.released
		}
		body = end.Sub(t.acquired)
	}
	if t.wait < slowWriteThreshold && held < slowWriteThreshold && t.close < slowWriteThreshold {
		return
	}
	t.invocation.Logger.Printf("store: slow write transaction pid=%d role=%s verb=%s operation=%s wait_ms=%d body_ms=%d commit_ms=%d rollback_ms=%d close_ms=%d held_ms=%d durable=%t outcome=%s",
		os.Getpid(), t.invocation.Role, t.invocation.Verb, t.operation, t.wait.Milliseconds(), body.Milliseconds(), t.commit.Milliseconds(), t.rollback.Milliseconds(), t.close.Milliseconds(), held.Milliseconds(), t.durable, t.outcome)
}
