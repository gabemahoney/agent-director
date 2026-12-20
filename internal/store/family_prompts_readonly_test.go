package store

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// b.5to: both forms are read-only under a real WAL writer, including best-
// effort writes that would succeed without contention. Pool starvation must
// report busy, never an empty successful family, and release restores reads.
func TestFamilyPromptReadOnlyAndBusy(t *testing.T) {
	for _, present := range []bool{false, true} {
		name := "absent"
		if present {
			name = "present"
		}
		t.Run(name, func(t *testing.T) {
			s, path := newRelayRow(t, "on", StateWorking)
			if err := agentSessionStart(s, relayID, "family-read-session", "", false); err != nil {
				t.Fatal(err)
			}
			var records []FamilyRelayOffRecord
			if present {
				for _, child := range []string{"", "native-child"} {
					records = append(records, familyOffDetail(recordOff(t, s, relayID, child)))
				}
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
			// b.svg: execution time is incidental; keep zero-wait admission.
			out, err := s.WithImmediateWorkBudgetForTest(30*time.Second).ObserveNeedsIntelligenceOutcome(owner, []PermissionSample{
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
				// b.svg: execution time is incidental; keep zero-wait admission.
				out, err = s.WithImmediateWorkBudgetForTest(30*time.Second).ObserveIdleScreenOutcome(row, PaneSample{SHA256: "unchanged-family-pane"}, at.Add(offset), time.Minute, SettleRead{})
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
				records  []FamilyRelayOffRecord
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
					return result{requests: rows.Requests, records: rows.RelayOffRecords}, err
				}, result{requests: []PermissionRow{a, b}, records: append([]FamilyRelayOffRecord{}, records...)}},
			}
			for _, r := range records {
				forms[0].want.counts = append(forms[0].want.counts, FamilyPromptReach{Source: "off", RecordID: r.RecordID,
					InstanceID: r.InstanceID, RequestedAt: r.CreatedAt, ReachedInstanceID: relayID})
			}
			less := func(a, b FamilyPromptReach) bool {
				if a.Source != b.Source {
					return a.Source < b.Source
				}
				return a.RecordID < b.RecordID
			}
			sort.Slice(forms[0].want.counts, func(i, j int) bool { return less(forms[0].want.counts[i], forms[0].want.counts[j]) })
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
							if !errors.Is(err, ErrStoreBusy) || len(got.counts) != 0 || len(got.requests) != 0 || len(got.records) != 0 {
								t.Errorf("held connection: result %+v, error %v; want ErrStoreBusy and no partial result", got, err)
							}
							release()
						}
						got, err := read()
						// The counting relation promises no row order.
						sort.Slice(got.counts, func(i, j int) bool { return less(got.counts[i], got.counts[j]) })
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
		})
	}
}

// familyOffDetail converts Task A's independently observed record without
// involving either Family reader in the expected value.
func familyOffDetail(r offRecord) FamilyRelayOffRecord {
	return FamilyRelayOffRecord{RecordID: r.id, InstanceID: r.instance, ToolName: r.tool,
		ToolInput: r.input, AgentID: r.agent, CreatedAt: r.created}
}

// b.5to: legacy terminal/relaunch writes may leave physical records behind.
// The Family reading must apply raw-live and NULL-safe launch selection itself.
func TestFamilyPromptRelayOffSelection(t *testing.T) {
	const nextToken = "fedcba9876543210"
	for _, tc := range []struct {
		name, state       string
		recorded, current any
		selected          bool
	}{
		{"current waiting", StateWaiting, testLaunchToken, testLaunchToken, true},
		{"current ask user", StateAskUser, testLaunchToken, testLaunchToken, true},
		{"NULL equals NULL", StateWorking, nil, nil, true},
		{"earlier token", StateWaiting, testLaunchToken, nextToken, false},
		{"earlier NULL", StateWaiting, nil, nextToken, false},
		{"current NULL", StateWaiting, testLaunchToken, nil, false},
		{"ended owner", StateEnded, testLaunchToken, testLaunchToken, false},
		{"missing owner", StateMissing, testLaunchToken, testLaunchToken, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newRelayRow(t, "off", StateWorking)
			seedSpawnForPerm(t, s, otherRelayID, "off")
			if err := agentSessionStart(s, relayID, "off-selection", "", false); err != nil {
				t.Fatal(err)
			}
			if err := s.SetParentID(relayID, otherRelayID); err != nil {
				t.Fatal(err)
			}
			mustExec(t, s.db, `UPDATE spawns SET launch_token = ? WHERE instance_id = ?`, tc.recorded, relayID)
			r := recordOff(t, s, relayID, "child")
			// Historical facts, using A's legacy-owner fixture pattern; no
			// feature-table insert or production terminal cleanup is bypassed.
			mustExec(t, s.db, `UPDATE spawns SET state = ?, launch_token = ? WHERE instance_id = ?`, tc.state, tc.current, relayID)
			wantCounts := map[FamilyPromptReach]int{}
			if tc.selected {
				for _, target := range []string{relayID, otherRelayID} {
					wantCounts[FamilyPromptReach{Source: "off", RecordID: r.id, InstanceID: relayID,
						RequestedAt: r.created, ReachedInstanceID: target}] = 1
				}
			}
			counts, err := s.ReadFamilyPromptCounts(DefaultLockWait)
			if err != nil || counts == nil {
				t.Fatalf("counts = %+v, %v; want allocated success", counts, err)
			}
			got := map[FamilyPromptReach]int{}
			for _, reach := range counts {
				got[reach]++
			}
			if !reflect.DeepEqual(got, wantCounts) {
				t.Errorf("relay-off selected relation = %+v; want %+v", got, wantCounts)
			}
			for _, target := range []string{relayID, otherRelayID, "absent"} {
				want := FamilyPromptRows{Requests: []PermissionRow{}, RelayOffRecords: []FamilyRelayOffRecord{}}
				if tc.selected && target != "absent" {
					want.RelayOffRecords = append(want.RelayOffRecords, familyOffDetail(r))
				}
				full, err := s.ReadFamilyPrompts(target, DefaultLockWait)
				if err != nil || !reflect.DeepEqual(full, want) {
					t.Errorf("relay-off full %s = %+v, %v; want %+v", target, full, err, want)
				}
			}
		})
	}
}

// b.5to: first-use and later record commits between the presence observation
// and detail reads cannot combine facts from different SQLite snapshots.
func TestFamilyPromptRecordSnapshot(t *testing.T) {
	for _, present := range []bool{false, true} {
		name := "first record"
		if present {
			name = "existing records"
		}
		t.Run(name, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWorking)
			seedSpawnForPerm(t, s, otherRelayID, "off")
			if err := agentSessionStart(s, relayID, "snapshot", "", false); err != nil {
				t.Fatal(err)
			}
			if err := s.SetParentID(relayID, otherRelayID); err != nil {
				t.Fatal(err)
			}
			insertRelay(t, s, relayReq(tokenA))
			on := mustRequest(t, s, tokenA)
			want := FamilyPromptRows{Requests: []PermissionRow{on}, RelayOffRecords: []FamilyRelayOffRecord{}}
			if present {
				want.RelayOffRecords = append(want.RelayOffRecords, familyOffDetail(recordOff(t, s, relayID, "old-child")))
			}
			writer, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			var changed atomic.Bool
			stop := ObservePromptRowsForTest(t, s, path, nil, func(_ context.Context, q string, _ error) {
				// This is only a causal injection boundary, not a SQL pin.
				if !strings.Contains(q, "sqlite_master") || changed.Swap(true) {
					return
				}
				recordOff(t, writer, relayID, "new-child")
				if err := writer.SetParentID(relayID, ""); err != nil {
					t.Error(err)
				}
				mustExec(t, writer.db, `UPDATE spawns SET launch_token = ? WHERE instance_id = ?`, "fedcba9876543210", relayID)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			full, err := s.WithContext(ctx).ReadFamilyPrompts(otherRelayID, DefaultLockWait)
			stop()
			if !changed.Load() {
				t.Fatal("concurrent record boundary not reached")
			}
			if err != nil || !reflect.DeepEqual(full, want) {
				t.Errorf("coherent family snapshot = %+v, %v; want %+v", full, err, want)
			}
			later, err := s.ReadFamilyPrompts(otherRelayID, DefaultLockWait)
			if err != nil || later.Requests == nil || later.RelayOffRecords == nil || len(later.Requests)+len(later.RelayOffRecords) != 0 {
				t.Errorf("later family snapshot = %+v, %v; want allocated empty family", later, err)
			}
		})
	}
}
