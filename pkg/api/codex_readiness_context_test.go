package api_test

import (
	"context"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api"
)

// readinessContextStore retains the real persistence/readiness transactions
// and records an expired read context even when the active check hides its error.
type readinessContextStore struct {
	*store.Store
	reads          int
	readinessReads int
	expired        error
	unbounded      bool
	deadlineLimit  time.Time
	beforeRead     func() error
}

func (s *readinessContextStore) ReadInputLaunch(ctx context.Context, token string) (*inputdelivery.Launch, error) {
	s.reads++
	if err := ctx.Err(); err != nil {
		s.expired = err
		return nil, err
	}
	deadline, bounded := ctx.Deadline()
	if bounded && time.Until(deadline) <= 0 {
		s.expired = context.DeadlineExceeded
		return nil, s.expired
	}
	if !bounded || time.Until(deadline) > time.Second || (!s.deadlineLimit.IsZero() && deadline.After(s.deadlineLimit)) {
		s.unbounded = true
	}
	if s.beforeRead != nil {
		before := s.beforeRead
		s.beforeRead = nil
		if err := before(); err != nil {
			return nil, err
		}
	}
	return s.Store.ReadInputLaunch(ctx, token)
}

func (s *readinessContextStore) MarkCodexReadySample(sample store.CodexReadinessSample, wait time.Duration) (bool, error) {
	// Readiness owns this write and precedes passive proof reconciliation.
	// A read recorded here cannot come from that later, separate reader.
	s.readinessReads = s.reads
	return s.Store.MarkCodexReadySample(sample, wait)
}

// b.xdb: the nonwaiting write-lock policy is not a read timeout. An emitted
// startup marker must promote a pending row through context-aware persistence.
func TestCodexReadinessStoreReadKeepsLiveContext(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r := e.seedRow(t, readinessSpec(e))
	writeReadinessMarker(t, prepareReadiness(t, r))
	s := &readinessContextStore{Store: e.reads()}
	got, err := api.Get(s, api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
	if err != nil || s.reads < 1 || s.readinessReads < 1 || s.expired != nil || s.unbounded || got.State != "waiting" || got.FamilyState != "waiting" {
		t.Fatalf("readiness context/transition differs (reads=%d readiness_reads=%d expired=%t unbounded=%t error type %T)", s.reads, s.readinessReads, s.expired != nil, s.unbounded, err)
	}
	after := readinessRow(t, e, r.ID)
	if after.State != store.StateWaiting || after.Identity != r.Spawn.Identity || after.SessionID != r.Spawn.SessionID || after.JSONLPath != r.Spawn.JSONLPath {
		t.Fatal("readiness failed to commit waiting or changed launch/session identity")
	}
	assertReadinessNoInput(t, e)
}
