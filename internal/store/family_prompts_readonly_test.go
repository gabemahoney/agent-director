package store

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"
)

// b.5to: both forms are read-only under a real WAL writer, including best-
// effort writes that would succeed without contention. Pool starvation must
// report busy, never an empty successful family, and release restores reads.
func TestFamilyPromptReadOnlyAndBusy(t *testing.T) {
	s, path := newRelayRow(t, "on", StateWorking)
	if err := agentSessionStart(s, relayID, "family-read-session", "", false); err != nil {
		t.Fatal(err)
	}
	insertRelay(t, s, relayReq(tokenA))
	insertRelay(t, s, relayReq(tokenB))
	addOtherRelayRow(t, s)
	insertOther(t, s, relayReq(tokenC), 0)
	proof := subagentTurnEndProof(relayReq(tokenC).AgentID)()
	if n, err := s.ProveRequestsGone(otherRelayID, agentGate("SubagentStop", ""), proof); err != nil || n != 1 {
		t.Fatalf("seed proof = %d, %v; want one proven request", n, err)
	}
	a, b := mustRequest(t, s, tokenA), mustRequest(t, s, tokenB)
	owner, err := s.GetSpawn(relayID)
	if err != nil {
		t.Fatal(err)
	}
	// Commit one observation/fallback, leaving B's hook and fallback NULL.
	// Request A, the row's display metadata and both version counters must
	// remain untouched by later family reads, as must the other row's proof.
	at := a.SettledAt.Add(time.Second)
	out, err := s.ObserveNeedsIntelligenceOutcome(owner, []PermissionSample{
		{Request: a, FallbackAt: a.SettledAt, Basis: FallbackDeadline}, {Request: b},
	}, at, SettleRead{})
	if err != nil || !out.Committed {
		t.Fatalf("seed display observation = %+v, %v; want committed", out, err)
	}
	a, b = mustRequest(t, s, tokenA), mustRequest(t, s, tokenB)
	if a.HookGoneAt.IsZero() || a.FallbackAt.IsZero() || !b.HookGoneAt.IsZero() || !b.FallbackAt.IsZero() {
		t.Fatalf("need stored and NULL clocks: A %+v; B %+v", a, b)
	}
	if err := agentHook(s, otherRelayID, StateWorking, false, "test_seed"); err != nil {
		t.Fatal(err)
	}
	for _, offset := range []time.Duration{0, time.Minute} {
		row, err := s.GetSpawn(otherRelayID)
		if err != nil {
			t.Fatal(err)
		}
		out, err = s.ObserveIdleScreenOutcome(row, PaneSample{SHA256: "unchanged-family-pane"}, at.Add(offset), time.Minute, SettleRead{})
		if err != nil || !out.Committed {
			t.Fatalf("seed pane observation = %+v, %v; want committed", out, err)
		}
	}
	if out.Display.State != StateIdleScreen {
		t.Fatalf("need a stored display to preserve; got %+v", out.Display)
	}
	type result struct {
		counts   []FamilyPromptReach
		requests []PermissionRow
	}
	forms := []struct {
		name string
		read func(*Store) (result, error)
		want result
	}{
		{"counts", func(s *Store) (result, error) {
			rows, err := s.ReadFamilyPromptCounts(0)
			return result{counts: rows}, err
		}, result{counts: []FamilyPromptReach{
			{Source: "on", RecordID: a.RequestID, InstanceID: relayID, RequestedAt: a.CreatedAt, ReachedInstanceID: relayID},
			{Source: "on", RecordID: b.RequestID, InstanceID: relayID, RequestedAt: b.CreatedAt, ReachedInstanceID: relayID},
		}}},
		{"full", func(s *Store) (result, error) {
			rows, err := s.ReadFamilyPrompts(relayID, 0)
			return result{requests: rows.Requests}, err
		}, result{requests: []PermissionRow{a, b}}},
	}
	for _, mode := range []string{"uncontended", "WAL writer held", "pool connection held"} {
		for _, form := range forms {
			t.Run(mode+"/"+form.name, func(t *testing.T) {
				before, ddl, version := dbDump(t, path), schemaDeclarations(t, path), readUserVersion(t, path)
				if mode == "WAL writer held" {
					// No timer releases this lock. The read and its assertions
					// finish before release, or its context reports the failure.
					release := holdStoreLock(t, path)
					defer release()
				}
				read := func() (result, error) {
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					return form.read(s.WithContext(ctx))
				}
				if mode == "pool connection held" {
					release := holdConnection(t, s)
					defer release()
					got, err := read()
					if !errors.Is(err, ErrStoreBusy) || len(got.counts) != 0 || len(got.requests) != 0 {
						t.Errorf("held connection: result %+v, error %v; want ErrStoreBusy and no partial result", got, err)
					}
					release()
				}
				got, err := read()
				// The counting relation promises no row order.
				sort.Slice(got.counts, func(i, j int) bool { return got.counts[i].RecordID < got.counts[j].RecordID })
				if err != nil || !reflect.DeepEqual(got, form.want) {
					t.Errorf("read = %+v, %v; want %+v", got, err, form.want)
				}
				if after := dbDump(t, path); !reflect.DeepEqual(after, before) {
					for key, prior := range before {
						if !reflect.DeepEqual(after[key], prior) {
							t.Errorf("family read changed %s: before %+v; after %+v", key, prior, after[key])
						}
					}
					t.Error("family read changed the logical database")
				}
				if !reflect.DeepEqual(schemaDeclarations(t, path), ddl) || readUserVersion(t, path) != version {
					t.Error("family read changed schema declarations or user_version")
				}
			})
		}
	}
}
