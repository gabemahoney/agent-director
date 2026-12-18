package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.syg S2: the independent stale-permission repair evidence builder must
// retain an active hold while replacing the lifecycle confirmation and epoch.
func TestBusySendCompactionPermissionRepair(t *testing.T) {
	s, path, id, requests, now := permissionObservation(t)
	const session = "compaction-permission-repair"
	if applied := storefix.ApplyAgentHook(t, s, id, "SubagentStop", session); !applied.Applied {
		t.Fatalf("bind existing fixture session = %+v; want applied soft refresh", applied)
	}
	if err := apitest.SeedBusySendCoverage(path, id, store.BusySendCovered, store.BusySendCovered); err != nil {
		t.Fatal(err)
	}
	if err := apitest.SeedBusySendRoute(path, id, string(store.BusySendRouteClaudeHooks), filepath.Join(t.TempDir(), "wake")); err != nil {
		t.Fatal(err)
	}
	pid, start, err := storefix.AgentHookParent(s, id)
	if err != nil {
		t.Fatal(err)
	}
	g := store.HookGate{Event: "PreCompact", ParentPID: pid, ParentStart: start, SessionID: session}
	bound, err := s.GetSpawn(id)
	if err != nil || pid <= 0 || start == "" || bound.Identity.PanePID != pid || bound.Identity.PaneStarttime != start || bound.SessionID != session {
		t.Fatalf("permission fixture did not bind owned parent %d/%q and session %q: row=%+v err=%v", pid, start, session, bound, err)
	}
	if ok, err := s.SetClaudeCompactionHold(context.Background(), id, g, now); err != nil || !ok {
		t.Fatalf("set owned hold = %v, %v; want true", ok, err)
	}
	hold, err := s.ReadClaudeCompactionHold(id)
	if err != nil || hold == nil || !hold.Active {
		t.Fatalf("hold before repair = %+v, %v; want active", hold, err)
	}
	before, err := s.GetSpawn(id)
	if err != nil || before.State != store.StateCheckPermission {
		t.Fatalf("stale-permission fixture = %+v, %v; want check_permission", before, err)
	}
	if next, res, err := s.RepairCheckPermissionIfSameLife(id, before.Snapshot); err != nil || res != store.CondChanged || next != "" {
		t.Fatalf("repair with open dialog = %q, %v, %v; want refused", next, res, err)
	}
	if err := apitest.SetPermissionFacts(path, requests[0].Request.RequestID, apitest.PermissionProof(now)); err != nil {
		t.Fatal(err)
	}
	if next, res, err := s.RepairCheckPermissionIfSameLife(id, before.Snapshot); err != nil || res != store.CondApplied || next != store.StateWorking {
		t.Fatalf("repair after dialog proof = %q, %v, %v; want working, applied", next, res, err)
	}
	after, err := s.GetSpawn(id)
	if err != nil || after.State != store.StateWorking || after.RowVersion != before.RowVersion+1 ||
		after.PermissionEpoch != before.PermissionEpoch+1 || after.StateConfirmation(store.SettleRead{}).Source != store.EvidenceStore {
		t.Fatalf("repair did not rebuild lifecycle evidence: before=%+v after=%+v err=%v", before, after, err)
	}
	got, err := s.ReadClaudeCompactionHold(id)
	if err != nil || !reflect.DeepEqual(got, hold) {
		t.Fatalf("permission repair changed active compaction hold: before=%+v after=%+v err=%v", hold, got, err)
	}
}

// b.syg B1: a completion hook's own transaction restores the known running-
// turn wait immediately; a later coordinator wake must not be needed to fix it.
func TestBusySendCompactionHookClearRunningWait(t *testing.T) {
	in := newCompactionInbox(t, "Held Wait Turn input")
	in.clock = tmuxfix.NewClock(time.Unix(1900000000, 0))
	start := compactionGate(t, in, "UserPromptSubmit")
	start.ClaudeTurnStart = true
	if _, applied, err := in.s.ApplyHookTransitionResult(in.id, start, store.StateWorking, false, start.Event, "", false); err != nil || !applied.Applied {
		t.Fatalf("main turn start = %+v, %v; want applied", applied, err)
	}
	setCompaction(t, in)
	wantBusySendCustody(t, in.path, in.id, "held held compaction reserved")
	entry := sampleCompaction(t, in)
	g := compactionGate(t, in, "PostCompact")
	g.ClaudeCompaction = entry
	g.ClaudeCompactionAt = in.clock.Now().Add(time.Second).UnixMilli()
	cleared := false
	g.ClaudeCompactionCleared = &cleared
	if _, applied, err := in.s.ApplyHookTransitionResult(in.id, g, "", true, g.Event, "", false); err != nil || !applied.Applied || !cleared {
		t.Fatalf("completion hook effect = %+v, cleared=%t, %v; want applied and cleared", applied, cleared, err)
	}
	row, err := in.s.GetSpawn(in.id)
	if err != nil || row.State != store.StateWorking || row.TurnStarts != 1 {
		t.Fatalf("completion changed actual turn: row=%+v err=%v", row, err)
	}
	if hold, err := in.s.ReadClaudeCompactionHold(in.id); err != nil || hold != nil {
		t.Fatalf("completion left active hold = %+v, %v", hold, err)
	}
	result, err := in.s.ReadBusySendResult(in.pair.CallerUUID, in.pair.DeliveryRequestID)
	if err != nil || result.Lookup != store.BusySendLookupFound || result.Result == nil || result.Result.SendMode != store.BusySendWaitTurn ||
		result.Result.Class != store.BusySendClassHeld || result.Result.Final || result.Result.Wait == nil {
		t.Fatalf("stored Held Wait Turn Result = %+v, %v", result, err)
	}
	if got := result.Result.Wait.Reason; got != store.BusySendWaitTurnRunning {
		t.Errorf("completion Result wait = %q; want turn_running", got)
	}
	obs, err := in.s.ReadBusySendObservation(in.id, store.DefaultLockWait)
	if err != nil || obs == nil || obs.FirstWait == nil {
		t.Fatalf("completion observation = %+v, %v; want first_wait", obs, err)
	}
	if got := obs.FirstWait.Reason; got != store.BusySendWaitTurnRunning {
		t.Errorf("completion first_wait = %q; want turn_running", got)
	}
}

// b.syg R2-S1: an advisory wake can outlive its row or published binding;
// disappearance is a no-op, but a failing published-row query is still an error.
func TestBusySendOrdinaryNotifyMissingBinding(t *testing.T) {
	for _, change := range []string{"live", "endpoint changed", "deleted row", "missing binding", "database read error"} {
		t.Run(change, func(t *testing.T) {
			in := newCompactionInbox(t)
			facts, err := in.s.ReadBusySendRouteFacts(context.Background(), in.id, compactionGate(t, in, "FileChanged"))
			if err != nil || facts.WakePath == "" {
				t.Fatalf("recorded wake before change = %+v, %v", facts, err)
			}
			injected := errors.New("injected published-row query failure")
			readFailed := false
			switch change {
			case "endpoint changed":
				nextPath := filepath.Join(t.TempDir(), "next-wake")
				if err := apitest.SeedBusySendRoute(in.path, in.id, string(store.BusySendRouteClaudeHooks), nextPath); err != nil {
					t.Fatal(err)
				}
				current, err := in.s.ReadBusySendRouteFacts(context.Background(), in.id, compactionGate(t, in, "FileChanged"))
				if err != nil || current.WakePath != nextPath || current.WakePath == facts.WakePath || current.Compacting ||
					current.Ended || !current.Covered || current.Destination.LaunchID != facts.Destination.LaunchID {
					t.Fatalf("endpoint replacement = %+v, %v; want distinct endpoint %q on same live non-compacting launch", current, err, nextPath)
				}
			case "deleted row":
				deleteCoveredForTest(t, in.s, in.id)
			case "missing binding":
				storefix.UnbindBusySend(t, in.path, in.id)
			case "database read error":
				store.ObserveDecisionBoundaryForTest(t, in.s, in.path, func(_ context.Context, query string) error {
					if strings.Contains(query, "FROM spawns s JOIN busy_conversations c") {
						readFailed = true
						return injected
					}
					return nil
				}, nil)
			}
			touches := 0
			err = in.s.NotifyBusySendOrdinary(context.Background(), in.id, facts.WakePath, func(path string) error {
				touches++
				if path != facts.WakePath {
					t.Errorf("touch path = %q; want recorded endpoint %q", path, facts.WakePath)
				}
				return nil
			})
			if change == "database read error" {
				if !readFailed || !errors.Is(err, injected) {
					t.Errorf("notification query failure = %v, injected=%t; want original database-read error", err, readFailed)
				}
			} else if err != nil {
				t.Errorf("ordinary notification after %s = %v; want nil", change, err)
			}
			wantTouches := 0
			if change == "live" || change == "endpoint changed" {
				wantTouches = 1
			}
			if touches != wantTouches {
				t.Errorf("ordinary notification touches = %d; want %d", touches, wantTouches)
			}
		})
	}
}
