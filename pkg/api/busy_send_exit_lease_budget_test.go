//go:build linux || darwin

package api_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// kpLeaseStore observes the real scope-read and tombstone boundaries without
// replacing either the SQLite scope or the production lease implementation.
// Extension of kpEnv's reusable keyless pause fixture; serial-only.
type kpLeaseStore struct {
	*store.Store
	scopeContext context.Context
	before       func(context.Context)
}

func (s *kpLeaseStore) ReadBusySendExitScopeOfWithin(ctx context.Context, id, token string, wait time.Duration) (store.BusySendExitScope, bool, error) {
	s.scopeContext = ctx
	return s.Store.ReadBusySendExitScopeOfWithin(ctx, id, token, wait)
}

func (s *kpLeaseStore) TombstoneBusySendHelperLease(ctx context.Context, launch string, process store.BusySendLaunchProcess) {
	s.before(ctx)
	s.Store.TombstoneBusySendHelperLease(ctx, launch, process)
}

// keylessLeaseHelpers extends kpEnv and exitLeaseDirectory with two gone
// helpers on retained/current Launches. A real SessionEnd/resume judges the
// first Launch before the second helper issues; no exit verdict is seeded.
func keylessLeaseHelpers(t *testing.T) (*kpEnv, string) {
	t.Helper()
	exitLeaseDirectory(t) // isolate any Background tombstone made by setup's resume
	t.Cleanup(api.SetBusySendExitNamespaceForTest(func() (string, bool) { return exitOldNamespace, true }))
	e := newKeylessEnv(t, killRowSpec{CWD: t.TempDir(), NoSession: true})
	helper := kpHelper
	helper.PIDNamespace = exitOldNamespace
	e.issueHelper(t, helper)
	e.pc.Set(helper.PID, procfix.Gone())
	e.endBySessionEnd(t, e.r)
	if _, err := e.c.Resume(api.ResumeParams{InstanceID: e.r.ID, Delivery: ptr("busy_send")}); err != nil {
		t.Fatalf("setup resume: %v", err)
	}
	if a := apitest.ApplyAgentHook(t, e.dbPath, e.r.ID, "SessionStart", e.r.Spawn.SessionID); !a.Applied {
		t.Fatalf("setup SessionStart: %s", a.Reason)
	}
	row, err := e.st.GetSpawn(e.r.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.r.Spawn, e.r.Token = row, row.Identity.Token
	e.r.AgentPID, e.r.AgentStart = row.PID, row.ProcStarttime
	if e.r.AgentPID <= 0 || e.r.AgentStart == "" {
		t.Fatal("resumed agent has no recorded identity")
	}
	e.pc.Set(e.r.AgentPID, procfix.Alive(e.r.AgentStart))
	_, e.woken = busyWake(t, e.killEnv, e.r.ID)
	helper.PID++
	helper.StartTime += "1"
	e.issueHelper(t, helper)
	e.pc.Set(helper.PID, procfix.Gone())
	e.rec.Reset()

	// The call under test starts with no lease directory or existing proof.
	directory := exitLeaseDirectory(t)
	t.Cleanup(api.SetBusySendExitNamespaceForTest(func() (string, bool) { return exitOldNamespace, true }))
	scope, err := e.st.ReadBusySendExitScope(e.r.ID)
	if err != nil {
		t.Fatal(err)
	}
	helpers := 0
	for _, launch := range scope.Launches {
		for _, process := range launch.Processes {
			if process.Role == store.BusySendProcessHelper {
				if process.PIDNamespace != exitOldNamespace || process.StartTime == "" {
					t.Fatal("helper lacks a complete same-namespace identity")
				}
				helpers++
			}
		}
	}
	if helpers != 2 {
		t.Fatalf("real exit scope has %d helpers; want two across retained/current Launches", helpers)
	}
	return e, directory
}

// TestBusySendExitLeasePauseBudget: b.tdz CR1 keeps the original pause context
// and budget across multiple gone helpers, and even an in-budget pause starts
// no uncancelable lease publication or filesystem evidence.
func TestBusySendExitLeasePauseBudget(t *testing.T) {
	// Serial: replaces pause hooks/clock, exit namespace and lease publication seams.
	for _, outcome := range []string{"cancel", "budget", "success"} {
		t.Run(outcome, func(t *testing.T) {
			e, directory := keylessLeaseHelpers(t)
			held := e.held(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			entries, publications := 0, 0
			t.Cleanup(store.SetBusySendLeaseBeforePublishForTest(func() { publications++ }))
			st := &kpLeaseStore{Store: e.st}
			st.before = func(got context.Context) {
				entries++
				if got != st.scopeContext {
					t.Error("tombstone did not receive the exact pause scope-read context")
				}
				if _, ok := got.Deadline(); !ok {
					t.Error("tombstone lost the pause deadline")
				}
				if entries == 1 {
					if got.Err() != nil {
						t.Fatal("caller ended before the first tombstone boundary")
					}
					switch outcome {
					case "cancel":
						cancel()
					case "budget":
						e.advance(time.Hour)
						if ctx.Err() != nil {
							t.Fatal("real caller timer expired before the injected budget")
						}
					}
				}
			}

			err := e.pause(ctx, st, kpBudget)

			wantEntries := 1
			if outcome == "success" {
				wantEntries = 2
			}
			if entries != wantEntries || publications != 0 {
				t.Errorf("tombstone entries=%d, staged publications=%d; want %d, 0", entries, publications, wantEntries)
			}
			if _, statErr := os.Lstat(directory); !os.IsNotExist(statErr) {
				t.Errorf("lease directory stat=%v; want no directory or lease evidence", statErr)
			}
			if files, readErr := os.ReadDir(filepath.Dir(directory)); readErr != nil || len(files) != 0 {
				t.Errorf("lease parent has %d entries, %v; want no temporary/final evidence", len(files), readErr)
			}
			switch outcome {
			case "cancel":
				if !errors.Is(err, context.Canceled) || api.ErrDetails(err) != nil {
					t.Errorf("Pause=%v, details=%+v; want bare caller cancellation", err, api.ErrDetails(err))
				}
			case "budget":
				assertOneName(t, err, "ErrSpawnNotPausable")
				if got := jsonOf(t, api.ErrDetails(err)); got != `{"cause":"budget_exhausted","signal_sent":true}` {
					t.Errorf("Pause=%v, details=%s; want budget_exhausted with signal sent", err, got)
				}
			case "success":
				if err != nil {
					t.Fatalf("in-budget Pause: %v", err)
				}
				e.assertEnded(t)
			}
			e.assertSignals(t, 1)
			e.assertKept(t, held)
		})
	}
}
