package api_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.xdb/R3-1: acquire the actual competing pool lease precisely at readiness's
// launch read. The response must return while that connection remains held.
// b.p85: the held-pool admission and caller-deadline controls read through the owner.
func TestCodexReadinessPoolAdmissionBounded(t *testing.T) {
	// Serial: real deadline/lease bounds run outside the parallel fixture wave.
	for _, verb := range []string{"status", "get", "list", "sweep", "sweep tighter deadline"} {
		t.Run(verb, func(t *testing.T) {
			e := newKillEnv(t)
			r := e.seedRow(t, readinessSpec(e))
			writeReadinessMarker(t, prepareReadiness(t, r))
			before, err := apitest.ReadSpawnColumns(e.dbPath, r.ID)
			if err != nil {
				t.Fatal("read initial row")
			}
			take, leased, release := holdReadConnection(t, e.st, r.ID)
			s := &readinessContextStore{Store: e.st, beforeRead: take}
			view := api.RelayView{Procs: e.pc, Now: e.clock.Now}
			var state string
			ctx := context.Background()
			if verb == "sweep tighter deadline" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 750*time.Millisecond)
				defer cancel()
				s.deadlineLimit, _ = ctx.Deadline()
			}
			readUnderLease(t, leased, release, func() {
				switch verb {
				case "status":
					var out api.StatusResult
					out, err = api.Status(s, view, r.ID)
					state = out.State
				case "get":
					var out api.SpawnRow
					out, err = api.Get(s, view, r.ID)
					state = out.State
				case "list":
					var out api.ListResult
					out, err = api.List(s, view, api.ListParams{})
					if len(out.Spawns) == 1 {
						state = out.Spawns[0].State
					}
				default:
					var out api.SweepResult
					out, err = runFindMissing(t, s, e.pc, fmSweep{canonical: true, ctx: ctx, clock: e.clock, tmux: e.rec})
					if len(out.Checks) == 1 {
						state = out.Checks[0].State
					}
				}
			})
			boundedResult := err == nil || errors.Is(err, store.ErrStoreBusy) || (ctx.Err() != nil && errors.Is(err, ctx.Err()))
			if !boundedResult || (err == nil && state != store.StatePending) || s.reads == 0 || s.expired != nil || s.unbounded {
				t.Errorf("held-pool readiness did not return a bounded pending row (reads=%d expired=%t unbounded=%t error type %T)", s.reads, s.expired != nil, s.unbounded, err)
			}
			// A separate raw reader can verify bytes while the original pool is
			// still leased; only then release the causal holder.
			after, readErr := apitest.ReadSpawnColumns(e.dbPath, r.ID)
			if readErr != nil || !reflect.DeepEqual(after, before) {
				t.Error("held-pool readiness changed persisted row facts")
			}
			release()
			s.deadlineLimit = time.Time{}
			// b.amn: only the completed contention check needs production timing.
			s.Store = e.reads()
			if healthy, err := api.Get(s, view, r.ID); err != nil || healthy.State != store.StateWaiting {
				t.Errorf("healthy read did not promote the retained marker (%T: %v)", err, err)
			}
			assertReadinessNoInput(t, e)
		})
	}
}

// b.xdb/R3-1: exercise actual Client surfaces, including GetMany's concrete
// store. Park real native SQL with its owning pool connection still leased;
// the operation's deadline must bound return even when native cleanup lags.
func TestCodexReadinessClientOperationBounded(t *testing.T) {
	// Serial: real deadline/lease bounds run outside the parallel fixture wave.
	for _, verb := range []string{"status", "get", "get-many", "list", "sweep", "sweep tighter deadline"} {
		t.Run(verb, func(t *testing.T) {
			e := newKillEnv(t)
			r := e.seedRow(t, readinessSpec(e))
			writeReadinessMarker(t, prepareReadiness(t, r))
			c, _ := e.client(t)
			// b.p85: pin the production SQL deadline, including caller clipping.
			restoreBudget := api.SetImmediateWorkBudgetForTest(c, 0)
			before, err := apitest.ReadSpawnColumns(e.dbPath, r.ID)
			if err != nil {
				t.Fatal("read initial row")
			}
			leased, free := make(chan struct{}), make(chan struct{})
			var releaseOnce, blockOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(free) }) }
			deadlineOK := false
			var limit time.Time
			stop, err := api.ObserveClientSQLiteForTest(c, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(ctx context.Context, query string) error {
					if strings.Contains(query, "FROM input_launches") {
						blockOnce.Do(func() {
							deadline, bounded := ctx.Deadline()
							deadlineOK = bounded && ctx.Err() == nil && time.Until(deadline) <= time.Second && (limit.IsZero() || !deadline.After(limit))
							close(leased)
							<-free
						})
					}
					return ctx.Err()
				}})
			})
			if err != nil {
				t.Fatalf("install real SQLite barrier (%T)", err)
			}
			finish := func() {
				release()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := stop(ctx); err != nil {
					t.Fatalf("join real SQLite barrier (%T: %v)", err, err)
				}
			}
			t.Cleanup(finish)
			ctx := context.Background()
			if verb == "sweep tighter deadline" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 750*time.Millisecond)
				defer cancel()
				limit, _ = ctx.Deadline()
			}
			var state string
			readUnderLease(t, leased, release, func() {
				switch verb {
				case "status":
					var out api.StatusResult
					out, err = c.Status(r.ID)
					state = out.State
				case "get":
					var out api.SpawnRow
					out, err = c.Get(r.ID)
					state = out.State
				case "get-many":
					var out api.GetManyResult
					out, err = c.GetMany([]string{r.ID})
					if len(out.Spawns) == 1 {
						state = out.Spawns[0].State
					} else if err == nil {
						err = errors.New("unexpected selected row count")
					}
				case "list":
					var out api.ListResult
					out, err = c.List(api.ListParams{})
					if len(out.Spawns) == 1 {
						state = out.Spawns[0].State
					}
				default:
					var out api.SweepResult
					out, err = c.Sweep(ctx)
					if len(out.Checks) == 1 {
						state = out.Checks[0].State
					}
				}
			})
			boundedResult := err == nil || errors.Is(err, store.ErrStoreBusy) || (ctx.Err() != nil && errors.Is(err, ctx.Err()))
			if !boundedResult || (err == nil && state != store.StatePending) || !deadlineOK {
				t.Errorf("held native readiness did not return a bounded pending row (deadline valid=%t error type %T)", deadlineOK, err)
			}
			after, readErr := apitest.ReadSpawnColumns(e.dbPath, r.ID)
			if readErr != nil || !reflect.DeepEqual(after, before) {
				t.Error("held native readiness changed persisted row facts")
			}
			finish()
			// b.amn: joined work leaves only an incidental healthy read.
			restoreBudget()
			if healthy, err := c.Get(r.ID); err != nil || healthy.State != store.StateWaiting {
				t.Errorf("healthy client read did not promote the marker (%T: %v)", err, err)
			}
			assertReadinessNoInput(t, e)
		})
	}
}
