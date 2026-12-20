package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// familySeedOffPrompt uses Task A's gated writer and observes its identity;
// both creation clocks are aged together. Session owners must
// already be installed before a reported subagent is recorded.
func familySeedOffPrompt(t *testing.T, s *store.Store, path, owner, tool, input, subagent string, at time.Time) api.OutstandingPrompt {
	t.Helper()
	err := storefix.WithSeedPane(path, owner, func(gate store.HookGate) error {
		_, applied, err := s.ApplyRelayOffPermission(owner, gate, store.RelayOffPrompt{ToolName: tool, ToolInput: input, AgentID: subagent}, "", false)
		if err == nil && !applied.Applied {
			return fmt.Errorf("relay-off record refused: %+v", applied)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var id int64
	if err := raw.QueryRow(`SELECT max(record_id) FROM relay_off_prompts WHERE instance_id = ?`, owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE relay_off_prompts SET created_at = ? WHERE record_id = ?`, at.UTC().Format("2006-01-02 15:04:05"), id); err != nil {
		t.Fatal(err)
	}
	// b.n2z: turn-end proof uses the precise insert time, so it must agree
	// with the fake creation time used by this fixture's proving hooks.
	result, err := raw.Exec(`UPDATE relay_off_prompt_times SET created_ms = ? WHERE record_id = ?`, at.UnixMilli(), id)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("age relay-off prompt %d: updated %d precise timestamps, %v; want 1", id, n, err)
	}
	var child *string
	if subagent != "" {
		child = &subagent
	}
	return api.OutstandingPrompt{PromptID: fmt.Sprintf("off:%d", id), Kind: "open", SubagentID: child,
		ToolName: tool, ToolInput: input, RequestedAt: at.UTC().Truncate(time.Second)}
}

// retainedDisplayFamily links a waiting grandparent and parent above an
// owned-pane member before it enters idle_screen, the only Displayed State a
// read shows (b.zpv), and returns that entry's status.
func retainedDisplayFamily(t *testing.T) (*paneEnv, []string, api.StatusResult) {
	t.Helper()
	e := newPaneEnv(t, paneSpec{agent: store.AgentClaude})
	// Entry precedes the real writer clock on any execution date; subsequent
	// observations use the hook's persisted timestamp, never a sleep.
	e.now = time.Now().Add(-2 * time.Minute).UTC().Truncate(time.Millisecond)
	ids := []string{"grandparent", "parent", e.id}
	for _, id := range ids[:2] {
		if _, err := apitest.SeedSpawn(e.dbPath, id, store.StateWaiting, "", "off", "", false, apitest.WithPID(apitest.TestPanePID), apitest.WithProcStarttime(apitest.LinuxProcStarttime)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i < len(ids); i++ {
		if err := apitest.SeedParentChild(e.dbPath, ids[i-1], ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	return e, ids, enterFamilyDisplay(t, e)
}

// enterFamilyDisplay commits an idle_screen episode through the owned-pane
// client, so a subsequent Stop retains it on raw waiting.
func enterFamilyDisplay(t *testing.T, e *paneEnv) api.StatusResult {
	t.Helper()
	return enterIdleScreen(t, e, e.client(t, apitest.ConfigKeys{IdleScreenTimeoutSeconds: 60}), 0)
}

// addDisplayedMember adds a working Claude row on its own pane of e's socket
// and enters idle_screen on it with e's clock, returning its id.
func addDisplayedMember(t *testing.T, e *paneEnv, paneID string, panePID int) string {
	t.Helper()
	id := e.addRow(t, store.AgentClaude, apitest.TestSocket, paneID, panePID)
	other := *e
	other.id = id
	enterFamilyDisplay(t, &other)
	return id
}

type familyHistoryValue struct {
	state, settled string
	changed        int64
}

func readFamilyHistories(t *testing.T, path string, ids []string) map[string]familyHistoryValue {
	t.Helper()
	out := make(map[string]familyHistoryValue, len(ids))
	for _, id := range ids {
		state, settled, changed, err := apitest.ReadFamilyHistory(path, id)
		if err != nil {
			t.Fatal(err)
		}
		out[id] = familyHistoryValue{state, settled, changed}
	}
	return out
}

// orderedFamilyStore changes only the unspecified list order, leaving real
// filtering, observations and transactions intact.
type orderedFamilyStore struct {
	*store.Store
	ids []string
}

func (s orderedFamilyStore) ListSpawns(f api.ListFilters) ([]api.Spawn, error) {
	limit := f.Limit
	f.Limit = 0
	rows, err := s.Store.ListSpawns(f)
	rank := map[string]int{}
	for i, id := range s.ids {
		rank[id] = i
	}
	sort.Slice(rows, func(i, j int) bool { return rank[rows[i].InstanceID] < rank[rows[j].InstanceID] })
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, err
}

// b.ob8 F1: raw waiting cannot remove a retained display's family contribution.
// Each surface must return its own first committing response coherently; a
// subsequent status read must not repair a stale get/list assertion. The
// retained display reads displayed_state idle_screen beside the member's
// settled state: waiting, except under the original reader clock, the Stop's
// own instant, where settle_ms has not passed and it is still working (b.zpv).
func TestFamilyRetainedDisplayExitFirstRead(t *testing.T) {
	t.Parallel()
	display := api.StateIdleScreen
	for _, ms := range []int64{0, 5000} {
		for _, first := range []string{"status", "get", "list", "list ancestors first", "list descendant first", "list filtered limit", "status original reader clock"} {
			originalClock := first == "status original reader clock"
			if ms == 0 && originalClock {
				continue
			}
			if ms > 0 && first != "status" && first != "get" && first != "list" && !originalClock {
				continue // the ordered public List variants intentionally use zero settling
			}
			t.Run(fmt.Sprintf("settle=%d/%s", ms, first), func(t *testing.T) {
				e, ids, entered := retainedDisplayFamily(t)
				before := readFamilyHistories(t, e.dbPath, ids)
				for _, h := range before {
					if h != (familyHistoryValue{store.StateWorking, store.StateWorking, 0}) {
						t.Fatalf("initial family history=%+v", before)
					}
				}
				e.s.SetSettleMs(ms)
				if hook := storefix.ApplyAgentHook(t, e.s, e.id, "Stop", ""); !hook.Applied {
					t.Fatalf("Stop held: %+v", hook)
				}
				if row := e.row(t); row.State != store.StateWaiting || row.CommittedDisplay().State != display {
					t.Fatalf("Stop did not retain the display on raw waiting: %+v", row)
				}
				if after := readFamilyHistories(t, e.dbPath, ids); !reflect.DeepEqual(after, before) {
					t.Errorf("raw hook removed retained contribution: before=%+v after=%+v", before, after)
				}
				_, rawStamp, err := apitest.ReadSettle(e.dbPath, e.id)
				if err != nil {
					t.Fatal(err)
				}
				e.now = time.UnixMilli(rawStamp).Add(10 * time.Second)
				c := e.client(t, apitest.ConfigKeys{StateSettleMs: ms, IdleScreenTimeoutSeconds: 60})
				// The settled Status seam separates the original reader clock
				// from later observation time, without changing stored history.
				settle := store.SettleRead{SettleMs: ms, NowMs: rawStamp}
				s := &readLeaseStore{observationReader: e.reads()}
				mark := trailMark(t)
				// The original reader clock is the Stop's own instant, before
				// settle_ms has passed: its settled state is still working.
				wantState := store.StateWaiting
				if originalClock {
					wantState = store.StateWorking
				}
				// read wants the member in wantState, showing displayed ("" for none).
				read := func(displayed string, mustCommit bool) map[string]familyProjection {
					t.Helper()
					var got map[string]familyProjection
					_, _, committed := apitest.RepeatUntilCommitted(func() bool {
						prior := e.row(t)
						s.settles = nil
						got = map[string]familyProjection{}
						switch first {
						case "status", "status original reader clock":
							var r api.StatusResult
							var err error
							if originalClock {
								r, err = api.StatusSettledForTest(s, api.RelayView{Now: func() time.Time { return e.now }}, settle, e.id)
							} else {
								r, err = c.Status(e.id)
							}
							if err != nil {
								t.Fatal(err)
							}
							got[e.id] = familyProjection{r.State, r.FamilyState, r.DisplayedState, r.StateDetail}
						case "get":
							r, err := c.Get(e.id)
							if err != nil {
								t.Fatal(err)
							}
							got[e.id] = familyProjection{r.State, r.FamilyState, r.DisplayedState, r.StateDetail}
						default:
							var listed api.ListResult
							var err error
							if first == "list" {
								listed, err = c.List(api.ListParams{})
							} else {
								order := ids
								params := api.ListParams{}
								if first == "list descendant first" || first == "list filtered limit" {
									order = []string{e.id, ids[1], ids[0]}
								}
								if first == "list filtered limit" {
									// Naming idle_screen applies order's member-first
									// order before the limit; a lifecycle filter
									// alone keeps the store's LIMIT, which picks any
									// waiting row.
									params = api.ListParams{State: []string{store.StateWaiting, api.StateIdleScreen}, Limit: 1}
								}
								listed, err = api.List(orderedFamilyStore{e.reads(), order}, api.RelayView{Now: func() time.Time { return e.now }}, params)
							}
							if err != nil {
								t.Fatal(err)
							}
							wantCount := len(ids)
							if first == "list filtered limit" {
								wantCount = 1
							}
							if len(listed.Spawns) != wantCount {
								t.Fatalf("list=%+v", listed)
							}
							for _, r := range listed.Spawns {
								got[r.InstanceID] = familyProjection{state: r.State, family: r.FamilyState, displayed: r.DisplayedState}
							}
						}
						return !mustCommit || apitest.VersionAdvanced(prior, e.row(t))
					})
					if !committed || got[e.id].state != wantState || got[e.id].displayed != displayed {
						t.Fatalf("first committing %s=%+v committed=%v; want %s showing %q", first, got, committed, wantState, displayed)
					}
					if first == "status" || first == "get" || originalClock {
						wantDetail := api.StateDetail{}
						if displayed != "" {
							wantDetail = entered.StateDetail
						}
						if !reflect.DeepEqual(got[e.id].detail, wantDetail) {
							t.Errorf("retained detail=%+v; want %+v", got[e.id].detail, wantDetail)
						}
					}
					for id, r := range got {
						if id != e.id && (r.state != store.StateWaiting || r.displayed != "") {
							t.Errorf("ancestor changed own state: %+v", r)
						}
					}
					return got
				}
				if ms > 0 {
					for _, p := range read(display, true) {
						if p.family != store.StateWorking {
							t.Errorf("pending exit lost family: %+v", p)
						}
					}
					if after := readFamilyHistories(t, e.dbPath, ids); !reflect.DeepEqual(after, before) {
						t.Errorf("first pending exit changed history: %+v", after)
					}
					e.now = e.now.Add(time.Duration(ms-1) * time.Millisecond)
					read(display, false)
					if events := recoveryDisplayEvents(t, mark, e.id); len(events) != 0 {
						t.Fatalf("early exit records=%v", events)
					}
					e.now = e.now.Add(time.Millisecond)
				}
				from := time.Now().UnixMilli()
				got := read("", true)
				to := time.Now().UnixMilli()
				after := readFamilyHistories(t, e.dbPath, ids)
				stamp := after[e.id].changed
				for _, id := range ids {
					if h := after[id]; h != (familyHistoryValue{store.StateWaiting, store.StateWorking, stamp}) || stamp < from || stamp > to {
						t.Errorf("committed exit history %s=%+v; want waiting/working/%d in [%d,%d]", id, h, stamp, from, to)
					}
				}
				wantFamily := store.StateWaiting
				if ms > 0 && e.now.UnixMilli() < stamp+ms {
					wantFamily = store.StateWorking
				}
				if originalClock {
					// The committing observation itself reads its families under
					// the reader's original SettleRead; no later read supplies them.
					if !reflect.DeepEqual(s.settles, []store.SettleRead{settle}) || settle.NowMs >= stamp+ms {
						t.Fatalf("observation settles=%+v reader=%d family deadline=%d; want one observation under %+v before the independent deadline", s.settles, settle.NowMs, stamp+ms, settle)
					}
					// This first committing response must retain working even if
					// the later observation clock has passed the family deadline.
					wantFamily = store.StateWorking
				}
				for id, r := range got {
					if r.family != wantFamily {
						t.Errorf("first committed %s row %s family=%s; want %s", first, id, r.family, wantFamily)
					}
				}
				events := recoveryDisplayEvents(t, mark, e.id)
				if len(events) != 1 {
					t.Fatalf("exit events=%v", events)
				}
				assertDisplayEvent(t, events[0], display, store.StateWaiting, e.now)
				// Independent readers may lag the observation clock. Read the durable
				// writer timestamp's boundary, never seed or backdate that transition.
				for _, offset := range []int64{ms - 1, ms, ms + 1} {
					if ms == 0 && offset < 0 {
						continue
					}
					e.now = time.UnixMilli(stamp + offset)
					wantFamily := store.StateWaiting
					if ms > 0 && offset < ms {
						wantFamily = store.StateWorking
					}
					for _, id := range ids {
						s, g, l := clientReported(t, c, id)
						if s.FamilyState != wantFamily || g.FamilyState != wantFamily || l.FamilyState != wantFamily {
							t.Errorf("family boundary %s/+%d: %s/%s/%s; want %s", id, offset, s.FamilyState, g.FamilyState, l.FamilyState, wantFamily)
						}
					}
				}
				if stable := readFamilyHistories(t, e.dbPath, ids); !reflect.DeepEqual(stable, after) {
					t.Errorf("repeated reads restarted history: before=%+v after=%+v", after, stable)
				}
			})
		}
	}
}

type familyProjection struct {
	state, family, displayed string
	detail                   api.StateDetail
}

// readFamilyProjection saves the response under test before any verifying read.
func readFamilyProjection(s observationReader, view api.RelayView, verb, id string) (map[string]familyProjection, error) {
	out := map[string]familyProjection{}
	switch verb {
	case "status":
		r, err := api.Status(s, view, id)
		out[id] = familyProjection{r.State, r.FamilyState, r.DisplayedState, r.StateDetail}
		return out, err
	case "get":
		r, err := api.Get(s, view, id)
		out[id] = familyProjection{r.State, r.FamilyState, r.DisplayedState, r.StateDetail}
		return out, err
	default:
		r, err := api.List(s, view, api.ListParams{})
		for _, row := range r.Spawns {
			if _, duplicate := out[row.InstanceID]; duplicate {
				return nil, fmt.Errorf("list repeated row %s", row.InstanceID)
			}
			out[row.InstanceID] = familyProjection{state: row.State, family: row.FamilyState, displayed: row.DisplayedState}
		}
		return out, err
	}
}

// retainedFamilyProjection is the original committed view: waiting ancestors
// and a waiting member showing idle_screen, all contributing working. List
// carries no detail.
func retainedFamilyProjection(ids []string, entered api.StatusResult, verb string) map[string]familyProjection {
	id := ids[len(ids)-1]
	want := map[string]familyProjection{id: {store.StateWaiting, store.StateWorking, api.StateIdleScreen, entered.StateDetail}}
	if verb == "list" {
		want[id] = familyProjection{state: store.StateWaiting, family: store.StateWorking, displayed: api.StateIdleScreen}
		for _, ancestor := range ids[:len(ids)-1] {
			want[ancestor] = familyProjection{state: store.StateWaiting, family: store.StateWorking}
		}
	}
	return want
}

// committedFamilyProjection is a committed zero-settle exit's view: the member
// waiting without detail, its ancestors' families waiting from the same commit.
func committedFamilyProjection(ids []string, verb string) map[string]familyProjection {
	want := map[string]familyProjection{ids[len(ids)-1]: {state: store.StateWaiting, family: store.StateWaiting}}
	if verb == "list" {
		for _, ancestor := range ids[:len(ids)-1] {
			want[ancestor] = familyProjection{state: store.StateWaiting, family: store.StateWaiting}
		}
	}
	return want
}

// b.ob8 B1: a genuine hook that changes ownership after the read's row snapshot
// but before its exit observation commits refuses that observation. The read
// returns a coherent stored display/detail/family snapshot, including a new
// terminal hook seen by the final stored refresh. The refused observation
// writes and records nothing.
func TestFamilyExitOwnershipRaceKeepsEarlierSnapshot(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"status", "get", "list"} {
		for _, event := range []string{"Stop", "SessionEnd"} {
			t.Run(verb+"/"+event, func(t *testing.T) {
				e, ids, entered := retainedDisplayFamily(t)
				if a := storefix.ApplyAgentHook(t, e.s, e.id, "Stop", ""); !a.Applied {
					t.Fatalf("Stop=%+v", a)
				}
				e.now = time.Now().Add(time.Minute)
				// Ancestors precede the member: a refused exit must leave
				// already-listed ancestors with their original families.
				s := &readLeaseStore{observationReader: orderedFamilyStore{e.reads(), ids}}
				raced := false
				var hooked store.Spawn
				var hookedHistory map[string]familyHistoryValue
				var mark int
				// The first request read follows every reader's row snapshot
				// and precedes the observation's write.
				s.afterFirst = func() error {
					if raced {
						return nil
					}
					raced = true
					before := e.row(t)
					if a := storefix.ApplyAgentHook(t, e.s, e.id, event, ""); !a.Applied {
						t.Fatalf("concurrent %s=%+v", event, a)
					}
					hooked = e.row(t)
					if hooked.RowVersion <= before.RowVersion {
						t.Fatalf("%s did not change ownership: before=%+v after=%+v", event, before, hooked)
					}
					hookedHistory, mark = readFamilyHistories(t, e.dbPath, ids), trailMark(t)
					return nil
				}
				var got map[string]familyProjection
				var err error
				apitest.RepeatUntilCommitted(func() bool {
					s.reads, s.writes = 0, nil
					got, err = readFamilyProjection(s, api.RelayView{Now: func() time.Time { return e.now }}, verb, e.id)
					return raced || err != nil
				})
				want := retainedFamilyProjection(ids, entered, verb)
				if event == "SessionEnd" {
					want = committedFamilyProjection(ids, verb)
					want[e.id] = familyProjection{state: store.StateEnded, family: store.StateWaiting}
				}
				if !raced || err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("raced read=%+v err=%v raced=%v; want the coherent stored %+v", got, err, raced, want)
				}
				if !reflect.DeepEqual(s.writes, []string{"ObserveNeedsIntelligence"}) {
					t.Errorf("observations=%v; want one refused exit", s.writes)
				}
				if after := e.row(t); !reflect.DeepEqual(after, hooked) {
					t.Errorf("refused exit changed row: hooked=%+v after=%+v", hooked, after)
				}
				if after := readFamilyHistories(t, e.dbPath, ids); !reflect.DeepEqual(after, hookedHistory) {
					t.Errorf("refused exit changed histories: hooked=%+v after=%+v", hookedHistory, after)
				}
				if events := recoveryDisplayEvents(t, mark, e.id); len(events) != 0 {
					t.Errorf("refused exit emitted %v", events)
				}
			})
		}
	}
}

// b.ob8 B1: take the real pool connection only after the exit commits. The
// response must precede its release and still report that committed exit,
// with its ancestors' families, including a list whose later member's
// observation encounters that lease. No subsequent read may repair the response.
// b.p85: keep production reads for the response-before-lease-release control.
func TestFamilyExitSkipsLeasedConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verb, backend string
		laterMember   bool
	}{
		{"status", "cursor missing view", false},
		{"list", "store", true},
	} {
		t.Run(fmt.Sprintf("%s/%s/later=%v", tc.verb, tc.backend, tc.laterMember), func(t *testing.T) {
			e, ids, _ := retainedDisplayFamily(t)
			want := committedFamilyProjection(ids, tc.verb)
			order := []string{e.id, ids[1], ids[0]}
			var later string
			var laterBefore store.Spawn
			if tc.laterMember {
				later = addDisplayedMember(t, e, "%7", 4343)
				if a := storefix.ApplyAgentHook(t, e.s, later, "Stop", ""); !a.Applied {
					t.Fatalf("later Stop=%+v", a)
				}
				var err error
				if laterBefore, err = e.s.GetSpawn(later); err != nil {
					t.Fatal(err)
				}
				order = append(order, later)
				want[later] = familyProjection{state: store.StateWaiting, family: store.StateWorking, displayed: api.StateIdleScreen}
			}
			if a := storefix.ApplyAgentHook(t, e.s, e.id, "Stop", ""); !a.Applied {
				t.Fatalf("Stop=%+v", a)
			}
			e.now = time.Now().Add(time.Minute)
			var reader observationReader = orderedFamilyStore{e.s, order}
			if tc.backend == "cursor missing view" {
				reader = e.s.WithCursorMissingReads(nil)
			}
			take, leased, release := holdReadConnection(t, e.s, e.id)
			committed := false
			var leaseErr error
			s := &readLeaseStore{observationReader: reader, afterObservation: func(row store.Spawn, shown store.DisplayDetail) {
				if row.InstanceID == e.id && shown.State == store.StateWaiting && !committed {
					committed = true
					leaseErr = take()
				}
			}}
			mark := trailMark(t)
			var got map[string]familyProjection
			var err error
			readUnderLease(t, leased, release, func() {
				apitest.RepeatUntilCommitted(func() bool {
					s.writes = nil
					got, err = readFamilyProjection(s, api.RelayView{Now: func() time.Time { return e.now }}, tc.verb, e.id)
					return committed || err != nil
				})
			})
			if !committed || leaseErr != nil || err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("leased read=%+v err=%v committed=%v lease=%v; want its committed exit %+v", got, err, committed, leaseErr, want)
			}
			if !reflect.DeepEqual(s.writes, []string{"ObserveNeedsIntelligence"}) {
				t.Errorf("observations under lease=%v; want only the first committed exit", s.writes)
			}
			// Verifying reads happen only after the response and lease release.
			release()
			if row := e.row(t); row.State != store.StateWaiting || row.DisplayObservation != "" {
				t.Errorf("exit not durable: %+v", row)
			}
			for id, h := range readFamilyHistories(t, e.dbPath, ids) {
				if h.state != store.StateWaiting || h.changed == 0 {
					t.Errorf("committed family %s=%+v", id, h)
				}
			}
			if events := recoveryDisplayEvents(t, mark, e.id); len(events) != 1 {
				t.Errorf("exit events=%v; want one", events)
			} else {
				assertDisplayEvent(t, events[0], api.StateIdleScreen, store.StateWaiting, e.now)
			}
			if later != "" {
				after, err := e.s.GetSpawn(later)
				if err != nil || !reflect.DeepEqual(after, laterBefore) {
					t.Errorf("later skipped observation changed row: before=%+v after=%+v err=%v", laterBefore, after, err)
				}
				if events := recoveryDisplayEvents(t, mark, later); len(events) != 0 {
					t.Errorf("later skipped observation emitted %v", events)
				}
			}
		})
	}
}

// b.ob8 B1: a committing list reports its own committed exits. A filter and
// limit on the retained display drop its only candidate (the waiting ancestors
// never display it), leaving an empty list. Two members exiting under one
// parent, listed after their ancestors, both report waiting and so do the
// ancestors: the later commit's families supersede the earlier commit's
// without reverting the earlier member. Either way the list reads its rows
// once and observes each exiting member once.
func TestFamilyExitListReportsCommittedState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		siblings bool
	}{
		{"idle_screen filter", false},
		{"siblings ancestors first", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := api.ListParams{State: []string{api.StateIdleScreen}, Limit: 1}
			if tc.siblings {
				params = api.ListParams{}
			}
			var (
				e              *paneEnv
				members, order []string
				s              *readLeaseStore
				reads, mark    int
			)
			// exited builds a family whose members have each had an accepted
			// Stop, with the trail mark taken after their entry records.
			exited := func() {
				var ids []string
				e, ids, _ = retainedDisplayFamily(t)
				members = []string{e.id}
				order = []string{e.id, ids[1], ids[0]}
				if tc.siblings {
					sibling := e.addRow(t, store.AgentClaude, apitest.TestSocket, "%7", 4343)
					if err := apitest.SeedParentChild(e.dbPath, ids[1], sibling); err != nil {
						t.Fatal(err)
					}
					other := *e
					other.id = sibling
					enterFamilyDisplay(t, &other)
					members = append(members, sibling)
					order = []string{ids[0], ids[1], e.id, sibling}
				}
				for _, id := range members {
					if a := storefix.ApplyAgentHook(t, e.s, id, "Stop", ""); !a.Applied {
						t.Fatalf("Stop %s=%+v", id, a)
					}
				}
				e.now = time.Now().Add(time.Minute)
				s = &readLeaseStore{observationReader: orderedFamilyStore{e.reads(), order}, afterRow: func() error { reads++; return nil }}
				mark = trailMark(t)
			}
			rows := func() []store.Spawn {
				out := make([]store.Spawn, len(members))
				for i, id := range members {
					row, err := e.s.GetSpawn(id)
					if err != nil {
						t.Fatal(err)
					}
					out[i] = row
				}
				return out
			}
			exited()
			var got api.ListResult
			var err error
			_, _, committed := apitest.RepeatUntilCommitted(func() bool {
				before := rows()
				reads, s.writes = 0, nil
				got, err = api.List(s, api.RelayView{Now: func() time.Time { return e.now }}, params)
				advanced := 0
				for i, after := range rows() {
					if apitest.VersionAdvanced(before[i], after) {
						advanced++
					}
				}
				if err != nil || advanced == len(members) {
					return true
				}
				// An exited member's observation writes nothing, so a list
				// that committed only some exits cannot be repeated on them.
				if advanced > 0 {
					exited()
				}
				return false
			})
			want := map[string]familyProjection{}
			if tc.siblings {
				for _, id := range order {
					want[id] = familyProjection{state: store.StateWaiting, family: store.StateWaiting}
				}
			} else {
				// The stored idle_screen filter selected this member before
				// recovery; its exit must not remove it from the result.
				want[e.id] = familyProjection{state: store.StateWaiting, family: store.StateWaiting}
			}
			listed := map[string]familyProjection{}
			for _, r := range got.Spawns {
				listed[r.InstanceID] = familyProjection{state: r.State, family: r.FamilyState}
			}
			if !committed || err != nil || got.Spawns == nil || len(got.Spawns) != len(want) || !reflect.DeepEqual(listed, want) {
				t.Fatalf("committing list=%+v %v committed=%v; want %+v", got, err, committed, want)
			}
			wantWrites := make([]string, len(members))
			for i := range wantWrites {
				wantWrites[i] = "ObserveNeedsIntelligence"
			}
			if reads != 1 || !reflect.DeepEqual(s.writes, wantWrites) {
				t.Errorf("list repeated work: lists=%d observations=%v; want one list and %v", reads, s.writes, wantWrites)
			}
			for id, h := range readFamilyHistories(t, e.dbPath, order) {
				if h.state != store.StateWaiting || h.changed == 0 {
					t.Errorf("committed family %s=%+v", id, h)
				}
			}
			for _, id := range members {
				if events := recoveryDisplayEvents(t, mark, id); len(events) != 1 {
					t.Errorf("exit events %s=%v; want one", id, events)
				} else {
					assertDisplayEvent(t, events[0], api.StateIdleScreen, store.StateWaiting, e.now)
				}
			}
		})
	}
}

// b.ob8 F1 repair: reporting a committed exit's families cannot make an
// excluded malformed row a new dependency of an otherwise successful
// filtered/limited list.
func TestFamilyExitListIgnoresExcludedMalformedRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		bad  apitest.SpawnOption
	}{
		{"agent_args", apitest.WithRawAgentArgs("{bad")},
		{"labels", apitest.WithRawLabels("{bad")},
		{"extra_env", apitest.WithRawExtraEnv("{bad")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ids, _ := retainedDisplayFamily(t)
			if a := storefix.ApplyAgentHook(t, e.s, e.id, "Stop", ""); !a.Applied {
				t.Fatalf("Stop=%+v", a)
			}
			if _, err := apitest.SeedSpawn(e.dbPath, "excluded-ended", store.StateEnded, "", "off", "", false, tc.bad); err != nil {
				t.Fatal(err)
			}
			e.now = time.Now().Add(time.Minute)
			reads := 0
			s := &readLeaseStore{observationReader: orderedFamilyStore{e.reads(), []string{e.id, ids[1], ids[0]}}, afterRow: func() error { reads++; return nil }}
			var got api.ListResult
			var err error
			_, _, committed := apitest.RepeatUntilCommitted(func() bool {
				before := e.row(t)
				reads = 0
				got, err = api.List(s, api.RelayView{Now: func() time.Time { return e.now }}, api.ListParams{State: []string{store.StateWaiting}, Limit: 1})
				return apitest.VersionAdvanced(before, e.row(t)) || err != nil
			})
			if !committed || err != nil || len(got.Spawns) != 1 || got.Spawns[0].InstanceID != e.id || got.Spawns[0].State != store.StateWaiting || got.Spawns[0].FamilyState != store.StateWaiting {
				t.Fatalf("first committed filtered list=%+v %v committed=%v; want the exited member waiting/waiting", got, err, committed)
			}
			if reads != 1 {
				t.Errorf("list enumerated %d times; want one initial filtered read", reads)
			}
		})
	}
}

// b.ob8 F1: immediate command/terminal writes discard a retained display on
// raw waiting and update its ancestors before any public read can repair them.
func TestFamilyRetainedDisplayImmediateExit(t *testing.T) {
	t.Parallel()
	for _, terminal := range []string{store.StateEnded, store.StateMissing} {
		t.Run(terminal, func(t *testing.T) {
			e, ids, _ := retainedDisplayFamily(t)
			if a := storefix.ApplyAgentHook(t, e.s, e.id, "Stop", ""); !a.Applied {
				t.Fatalf("Stop=%+v", a)
			}
			before := e.row(t)
			mark := trailMark(t)
			if terminal == store.StateEnded {
				if a := storefix.ApplyAgentHook(t, e.s, e.id, "SessionEnd", ""); !a.Applied {
					t.Fatalf("SessionEnd=%+v", a)
				}
			} else if _, res, err := readStoreForTest(e.s).MarkMissingIfSameLife(e.id, before.Snapshot); err != nil || res != store.CondApplied {
				t.Fatalf("missing=%v %v", res, err)
			}
			if row := e.row(t); row.State != terminal || row.DisplayObservation != "" {
				t.Fatalf("terminal row=%+v", row)
			}
			histories := readFamilyHistories(t, e.dbPath, ids)
			stamp := histories[e.id].changed
			for id, h := range histories {
				if h != (familyHistoryValue{store.StateWaiting, store.StateWorking, stamp}) || stamp == 0 {
					t.Errorf("immediate family %s=%+v", id, h)
				}
			}
			_, at, err := apitest.ReadSettle(e.dbPath, e.id)
			if err != nil {
				t.Fatal(err)
			}
			events := displayEvents(t, mark, e.id)
			if len(events) != 1 {
				t.Fatalf("terminal events=%v", events)
			}
			assertDisplayEvent(t, events[0], api.StateIdleScreen, terminal, time.UnixMilli(at))
		})
	}
}

func TestFamilyMembershipAndReadScope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, parent, child, leaf, relay, want string }{
		{"lone waiting", "waiting", "", "", "", "waiting"},
		{"lone working", "working", "", "", "", "working"},
		{"grandchild working", "waiting", "waiting", "working", "", "working"},
		{"all waiting", "waiting", "waiting", "waiting", "", "waiting"},
		{"pending descendant", "waiting", "pending", "", "", "working"},
		{"ask user descendant", "waiting", "ask_user", "", "", "working"},
		{"legacy permission descendant", "waiting", "check_permission", "", "off", "working"},
		{"relay permission descendant", "waiting", "check_permission", "", "on", "working"},
		{"ended intermediate", "waiting", "ended", "working", "", "working"},
		{"missing intermediate", "waiting", "missing", "working", "", "working"},
		{"ended member excluded", "waiting", "ended", "", "", "waiting"},
		{"missing member excluded", "waiting", "missing", "", "", "waiting"},
		{"no live members", "ended", "missing", "ended", "", "waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "state.db")
			live, err := apitest.ReadSurfaceProcessOptions()
			if err != nil {
				t.Fatal(err)
			}
			seed := func(id, state, relay string) {
				if _, err := apitest.SeedSpawn(dbPath, id, state, "/family/"+id, relay, "", true, apitest.WithNoPane(), live[0], live[1]); err != nil {
					t.Fatal(err)
				}
			}
			seed("parent", tc.parent, "")
			if tc.child != "" {
				seed("child", tc.child, tc.relay)
				if tc.child == store.StateCheckPermission {
					if _, err := apitest.SeedPermissionRequest(dbPath, "child", "Bash"); err != nil {
						t.Fatal(err)
					}
				}
				if err := apitest.SeedParentChild(dbPath, "parent", "child"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.leaf != "" {
				seed("leaf", tc.leaf, "")
				if err := apitest.SeedParentChild(dbPath, "child", "leaf"); err != nil {
					t.Fatal(err)
				}
			}
			c := settleClientFor(t, dbPath, 0, tmuxfix.NewRecorder(), time.Now)
			status, row, listed := clientReported(t, c, "parent")
			if status.FamilyState != tc.want || row.FamilyState != tc.want || listed.FamilyState != tc.want {
				t.Fatalf("family status/get/list=%q/%q/%q; want %q", status.FamilyState, row.FamilyState, listed.FamilyState, tc.want)
			}
			if status.State != tc.parent || len(row.PermissionRequests) != 0 || len(row.UnprovenRequests) != 0 {
				t.Fatalf("descendant changed ancestor's own result: %+v %+v", status, row)
			}
			for _, filter := range []api.ListParams{{Cwd: "/family/parent"}, {State: []string{tc.parent}, Limit: 1}, {TmuxSessionName: "ts-parent", Limit: 1}} {
				res, err := c.List(filter)
				if err != nil || len(res.Spawns) != 1 || res.Spawns[0].InstanceID != "parent" || res.Spawns[0].FamilyState != tc.want {
					t.Fatalf("filtered family: %+v %v", res, err)
				}
			}
		})
	}
}

// b.5to: one stored Family supplies exact projections, agreement and filtered
// reads; Native Subagent attribution does not require a tracked subagent row.
func TestFamilyPromptProjectionsAndFilters(t *testing.T) {
	t.Parallel()
	e := newRelayEnvAgent(t, relayEnvHook, store.AgentClaude)
	e.now = e.now.Truncate(time.Second)
	live, err := apitest.ReadSurfaceProcessOptions()
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{e.id: store.StateCheckPermission}
	for _, spec := range []struct{ id, state, agent string }{
		{"missing-root", store.StateMissing, store.AgentClaude},
		{"ended-middle", store.StateEnded, store.AgentClaude},
		{"waiting-parent", store.StateWaiting, store.AgentClaude},
		{"a-leaf", store.StateWaiting, store.AgentClaude},
		{"z-peer", store.StateWaiting, store.AgentCodex},
		{"prompt-free", store.StateWaiting, store.AgentClaude},
		{"other-family", store.StateWaiting, store.AgentClaude},
		{"droid", store.StateWaiting, store.AgentDroid},
		{"opencode", store.StateWaiting, store.AgentOpenCode},
	} {
		if _, err := apitest.SeedSpawn(e.dbPath, spec.id, spec.state, "/family/"+spec.id, "on", "family-session", false,
			apitest.WithAgent(spec.agent), apitest.WithRawLabels(fmt.Sprintf(`{"family":%q}`, spec.id)), apitest.WithNoPane(), live[0], live[1]); err != nil {
			t.Fatal(err)
		}
		states[spec.id] = spec.state
	}
	// The fake also recognizes the real test process used by SeedSpawn; Active
	// Checks must not turn these synthetic live members into missing rows.
	leaf, err := e.s.GetSpawn("a-leaf")
	if err != nil {
		t.Fatal(err)
	}
	e.pc.Set(leaf.PID, procfix.Alive(leaf.ProcStarttime))
	created := e.now.Add(-time.Minute)
	type promptFact struct {
		owner, token, tool, input, subagent, kind string
		id                                        int64
		at                                        time.Time
		off                                       *api.OutstandingPrompt
	}
	ancestor := e.request(t)
	if err := apitest.SetPermissionFacts(e.dbPath, ancestor.RequestID,
		apitest.PermissionTimes(created.Add(time.Second), created, e.settled, time.Time{}, time.Time{}, "")); err != nil {
		t.Fatal(err)
	}
	facts := []promptFact{{e.id, ancestor.RequestToken, "Bash", `{"cmd":"ls"}`, "", "open", ancestor.RequestID, created.Add(time.Second), nil}}
	// Session ownership is already installed on a-leaf before this child request.
	const nativeInput = "{\n  \"path\": \"a\\tb\", \"text\": \"λ\"\n}"
	storefix.SeedRelayRequest(t, e.s, "a-leaf", store.RelayRequest{RequestToken: storefix.TestRequestTokenB,
		ToolName: "Read", ToolInput: nativeInput, AgentID: "untracked-native-child", Hook: relayEnvHook, SettledAt: e.settled})
	native, err := e.s.GetPermissionRequest("a-leaf", storefix.TestRequestTokenB)
	if err != nil {
		t.Fatal(err)
	}
	if err := apitest.SetPermissionFacts(e.dbPath, native.RequestID,
		apitest.PermissionTimes(created, created, e.settled, time.Time{}, time.Time{}, "")); err != nil {
		t.Fatal(err)
	}
	// A later main turn end does not prove a Native Subagent's dialog gone.
	if err := storefix.WithSeedPane(e.dbPath, "a-leaf", func(store.HookGate) error {
		if applied := storefix.ApplyAgentHook(t, e.s, "a-leaf", "Stop", "family-session"); !applied.Applied {
			return fmt.Errorf("leaf Stop=%+v", applied)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	facts = append(facts, promptFact{"a-leaf", native.RequestToken, "Read", nativeInput, "untracked-native-child", "open", native.RequestID, created, nil})
	for i := 0; i < 8; i++ {
		// Two selected requests straddle record 9: lexical ID ordering is wrong.
		opts := []apitest.PermissionOption{apitest.PermissionTimes(created, created, e.settled, time.Time{}, time.Time{}, "")}
		if i > 0 && i < 7 {
			opts = append(opts, apitest.PermissionProof(e.now))
		}
		if i == 7 {
			opts = append(opts, apitest.PermissionDecision("deny", "reviewed"), apitest.PermissionDelivered(e.now))
		}
		seed, err := apitest.SeedPermissionRequest(e.dbPath, "z-peer", fmt.Sprintf("Tool-%d", i), opts...)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 || i == 7 {
			kind := "open"
			if i == 7 {
				kind = "answered_may_still_show"
			}
			facts = append(facts, promptFact{"z-peer", seed.RequestToken, fmt.Sprintf("Tool-%d", i), "{}", "", kind, seed.RequestID, created, nil})
		}
	}
	for _, edge := range [][2]string{{"missing-root", e.id}, {e.id, "ended-middle"}, {"ended-middle", "waiting-parent"},
		{"waiting-parent", "a-leaf"}, {e.id, "z-peer"}, {e.id, "prompt-free"}} {
		if err := apitest.SeedParentChild(e.dbPath, edge[0], edge[1]); err != nil {
			t.Fatal(err)
		}
	}
	// Independent counters collide; tied owners must sort before source, and
	// each source's insertion order must stay numeric beyond record 9.
	offFacts := []promptFact{}
	addOff := func(owner, child string, at time.Time) {
		p := familySeedOffPrompt(t, e.s, e.dbPath, owner, "OffRead", nativeInput, child, at)
		offFacts = append(offFacts, promptFact{owner: owner, tool: p.ToolName, input: p.ToolInput,
			subagent: child, kind: "open", at: p.RequestedAt, off: &p})
	}
	addOff("a-leaf", "off-child", created)
	addOff("a-leaf", "", created) // nearby unproven record must survive the proof
	for i := 0; i < 10; i++ {
		addOff("z-peer", "codex-native", created)
	}
	addOff(e.id, "", created.Add(time.Second))
	addOff("other-family", "", created) // no relay-on requests: full read has nothing to judge
	for _, id := range []string{"a-leaf", "z-peer", "other-family"} {
		if err := seedAgentState(e.s, e.dbPath, id, store.StateWaiting); err != nil {
			t.Fatal(err)
		}
	}
	// Expected order is explicit, independent of the projection's comparator.
	ordered := []promptFact{facts[1], offFacts[0], offFacts[1], facts[2], facts[3]}
	ordered = append(ordered, offFacts[2:12]...)
	ordered = append(ordered, facts[0], offFacts[12], offFacts[13])
	all := make([]int, len(ordered)-1)
	for i := range all {
		all[i] = i
	}
	wantIndexes := map[string][]int{
		"missing-root": all, e.id: all, "ended-middle": {0, 1, 2},
		"waiting-parent": {0, 1, 2}, "a-leaf": {0, 1, 2}, "z-peer": {3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14},
		"prompt-free": {}, "other-family": {17}, "droid": {}, "opencode": {},
	}
	wantMarkers := map[string]*api.PromptMarker{
		"missing-root":   {Count: 17, OwnerIDs: []string{"a-leaf", "z-peer", e.id}},
		e.id:             {Count: 17, OwnerIDs: []string{"a-leaf", "z-peer", e.id}},
		"ended-middle":   {Count: 3, OwnerIDs: []string{"a-leaf"}},
		"waiting-parent": {Count: 3, OwnerIDs: []string{"a-leaf"}},
		"a-leaf":         {Count: 3, OwnerIDs: []string{"a-leaf"}},
		"z-peer":         {Count: 12, OwnerIDs: []string{"z-peer"}},
		"other-family":   {Count: 1, OwnerIDs: []string{"other-family"}},
	}
	for _, id := range []string{"prompt-free", "droid", "opencode"} {
		wantMarkers[id] = &api.PromptMarker{OwnerIDs: []string{}}
	}
	listed, err := api.List(e.reads(), e.view(), api.ListParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Spawns) != len(wantIndexes) {
		t.Fatalf("unfiltered row count=%d; want %d", len(listed.Spawns), len(wantIndexes))
	}
	baseline := map[string]api.ListRow{}
	owners := map[string]api.SpawnRow{}
	for _, id := range []string{e.id, "a-leaf", "z-peer", "other-family"} {
		row, err := api.Get(e.reads(), e.view(), id)
		if err != nil {
			t.Fatal(err)
		}
		owners[id] = row
		// Filter only off prompts before applying the existing on-only oracle.
		on := row
		on.OutstandingPrompts = []api.OutstandingPrompt{}
		for _, prompt := range row.OutstandingPrompts {
			if prompt.Request != nil {
				j := len(on.OutstandingPrompts)
				if j >= len(row.UnprovenRequests) || prompt.Request != &row.UnprovenRequests[j] {
					t.Fatalf("%s merged prompt lost its stable own request pointer", id)
				}
				on.OutstandingPrompts = append(on.OutstandingPrompts, prompt)
			}
		}
		assertOutstandingRequestCopies(t, on)
	}
	for _, row := range listed.Spawns {
		baseline[row.InstanceID] = row
		if !reflect.DeepEqual(row.PromptMarker, wantMarkers[row.InstanceID]) {
			t.Fatalf("%s marker=%+v; want %+v", row.InstanceID, row.PromptMarker, wantMarkers[row.InstanceID])
		}
		got, err := api.Get(e.reads(), e.view(), row.InstanceID)
		if err != nil {
			t.Fatal(err)
		}
		want := wantIndexes[row.InstanceID]
		if got.FamilyOutstandingPrompts == nil || len(got.FamilyOutstandingPrompts) != len(want) {
			t.Fatalf("%s summary=%+v; want %d allocated entries", row.InstanceID, got.FamilyOutstandingPrompts, len(want))
		}
		seenOwners := []string{}
		for i, index := range want {
			fact, prompt := ordered[index], got.FamilyOutstandingPrompts[i]
			var subagent any
			if fact.subagent != "" {
				subagent = fact.subagent
			}
			owner := owners[fact.owner]
			var own *api.OutstandingPrompt
			for j := range owner.OutstandingPrompts {
				p := &owner.OutstandingPrompts[j]
				if fact.off != nil && p.PromptID == fact.off.PromptID || fact.off == nil && p.Request != nil && p.Request.RequestID == fact.id {
					own = &owner.OutstandingPrompts[j]
				}
			}
			if own == nil {
				t.Fatalf("owner %s missing request %d", fact.owner, fact.id)
			}
			if !slices.Contains(seenOwners, prompt.InstanceID) {
				seenOwners = append(seenOwners, prompt.InstanceID)
			}
			if fact.off != nil {
				want := map[string]any{"instance_id": fact.owner, "prompt_id": fact.off.PromptID,
					"kind": "open", "subagent_id": subagent, "tool_name": fact.tool, "tool_input": fact.input,
					"requested_at": fact.at.Format(time.RFC3339Nano), "request": nil}
				if !reflect.DeepEqual(paJSON(t, prompt), want) || !reflect.DeepEqual(*own, *fact.off) {
					t.Fatalf("%s off projection[%d]=%s own=%s; want %v", row.InstanceID, i, jsonOf(t, prompt), jsonOf(t, own), want)
				}
				continue
			}
			request := paJSON(t, *own.Request)
			wantPrompt := map[string]any{"instance_id": fact.owner, "prompt_id": fmt.Sprintf("on:%d", fact.id),
				"kind": fact.kind, "subagent_id": subagent, "tool_name": fact.tool, "tool_input": fact.input,
				"requested_at": fact.at.Format(time.RFC3339Nano), "request": request}
			if !reflect.DeepEqual(paJSON(t, prompt), wantPrompt) {
				t.Fatalf("%s summary[%d]=%s; want %v", row.InstanceID, i, jsonOf(t, prompt), wantPrompt)
			}
			if prompt.Request.RequestToken != fact.token || !reflect.DeepEqual(paJSON(t, prompt.OutstandingPrompt), paJSON(t, *own)) {
				t.Fatalf("%s request %d changed owner prompt/token", row.InstanceID, fact.id)
			}
			var unproven *api.PermissionRequestInfo
			for j := range owner.UnprovenRequests {
				if owner.UnprovenRequests[j].RequestID == fact.id {
					unproven = &owner.UnprovenRequests[j]
				}
			}
			if unproven == nil || !reflect.DeepEqual(paJSON(t, *prompt.Request), paJSON(t, *unproven)) {
				t.Fatalf("%s request %d differs from owner's complete unproven entry", row.InstanceID, fact.id)
			}
			if !slices.Contains(seenOwners, prompt.InstanceID) {
				seenOwners = append(seenOwners, prompt.InstanceID)
			}
		}
		if row.PromptMarker.Count != len(got.FamilyOutstandingPrompts) || !slices.Equal(row.PromptMarker.OwnerIDs, seenOwners) {
			t.Fatalf("%s marker/summary disagree: %+v / %+v", row.InstanceID, row.PromptMarker, got.FamilyOutstandingPrompts)
		}
		wantFamily := store.StateWaiting
		if row.InstanceID == e.id || row.InstanceID == "missing-root" {
			wantFamily = store.StateWorking
		}
		if got.State != states[row.InstanceID] || row.State != got.State || got.DisplayedState != "" || row.DisplayedState != "" ||
			got.FamilyState != wantFamily || row.FamilyState != wantFamily {
			t.Fatalf("%s old state/display/family changed: get=%+v list=%+v", row.InstanceID, got, row)
		}
		ownCount, permissionCount := 0, 0
		if row.InstanceID == e.id {
			ownCount, permissionCount = 1, 1
		} else if row.InstanceID == "a-leaf" {
			ownCount = 1
		} else if row.InstanceID == "z-peer" {
			ownCount = 2
		}
		offCount := 0
		wantOwn := []api.OutstandingPrompt{}
		for _, prompt := range got.FamilyOutstandingPrompts {
			if prompt.InstanceID == got.InstanceID {
				wantOwn = append(wantOwn, prompt.OutstandingPrompt)
				if prompt.Request == nil {
					offCount++
				}
			}
		}
		if !reflect.DeepEqual(got.OutstandingPrompts, wantOwn) {
			t.Fatalf("%s own mixed order=%s; want %s", row.InstanceID, jsonOf(t, got.OutstandingPrompts), jsonOf(t, wantOwn))
		}
		// The Full Row's exact own-array count covers PermissionRequests;
		// list's marker, state and filter checks above do not need that array.
		if got.OutstandingPrompts == nil || len(got.OutstandingPrompts) != ownCount+offCount || len(got.UnprovenRequests) != ownCount ||
			len(got.PermissionRequests) != permissionCount {
			t.Fatalf("%s own prompt/request arrays changed: get=%+v list=%+v", row.InstanceID, got, row)
		}
	}
	for _, tc := range []struct {
		name   string
		params api.ListParams
		ids    []string
	}{
		{"state", api.ListParams{State: []string{store.StateMissing}}, []string{"missing-root"}},
		{"label", api.ListParams{Labels: []string{"family=ended-middle"}}, []string{"ended-middle"}},
		{"parent", api.ListParams{Parent: e.id}, []string{"ended-middle", "prompt-free", "z-peer"}},
		{"cwd", api.ListParams{Cwd: "/family/waiting-parent"}, []string{"waiting-parent"}},
		{"tmux session", api.ListParams{TmuxSessionName: "ts-ended-middle"}, []string{"ended-middle"}},
		{"limit", api.ListParams{Limit: 1}, []string{"waiting-parent"}},
		{"check permission", api.ListParams{State: []string{store.StateCheckPermission}}, []string{e.id}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source api.ListStore = e.reads()
			if tc.name == "limit" {
				order := []string{"waiting-parent"}
				for id := range states {
					if id != "waiting-parent" {
						order = append(order, id)
					}
				}
				source = orderedFamilyStore{e.reads(), order}
			}
			got, err := api.List(source, e.view(), tc.params)
			if err != nil {
				t.Fatal(err)
			}
			ids := []string{}
			for _, row := range got.Spawns {
				ids = append(ids, row.InstanceID)
				if !reflect.DeepEqual(row, baseline[row.InstanceID]) {
					t.Fatalf("filter changed %s marker or existing fields: %+v / %+v", row.InstanceID, row, baseline[row.InstanceID])
				}
			}
			slices.Sort(ids)
			if !slices.Equal(ids, tc.ids) {
				t.Fatalf("filtered IDs=%v; want %v", ids, tc.ids)
			}
		})
	}
	// Independent family history can still report working on a raw waiting
	// ancestor; neither the pending interval nor its expiry changes prompts.
	clock := tmuxfix.NewClock(e.now)
	if err := apitest.SetFamilyHistory(e.dbPath, "waiting-parent", store.StateWaiting, store.StateWorking, clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	before := readFamilyHistories(t, e.dbPath, []string{"waiting-parent", "a-leaf"})
	c := settleClientFor(t, e.dbPath, settleMax, tmuxfix.NewRecorder(), clock.Now)
	api.SetProcCheckerForTest(c, e.pc)
	api.SetSelfPIDNSForTest(c, func() (string, bool) { return e.ns, true })
	for _, family := range []string{store.StateWorking, store.StateWaiting} {
		status, got, row := clientReported(t, c, "waiting-parent")
		if status.State != store.StateWaiting || status.DisplayedState != "" || status.FamilyState != family || got.FamilyState != family || row.FamilyState != family ||
			!reflect.DeepEqual(row.PromptMarker, wantMarkers["waiting-parent"]) || len(got.FamilyOutstandingPrompts) != 3 || got.FamilyOutstandingPrompts[0].Request.RequestToken != native.RequestToken ||
			!reflect.DeepEqual(got.FamilyOutstandingPrompts[1].OutstandingPrompt, *offFacts[0].off) || !reflect.DeepEqual(got.FamilyOutstandingPrompts[2].OutstandingPrompt, *offFacts[1].off) {
			t.Fatalf("settled %s changed prompt/state facts: %+v %+v %+v", family, status, got, row)
		}
		clock.Advance(time.Duration(settleMax) * time.Millisecond)
	}
	if after := readFamilyHistories(t, e.dbPath, []string{"waiting-parent", "a-leaf"}); !reflect.DeepEqual(after, before) {
		t.Fatalf("prompt reads changed independent family histories: before=%+v after=%+v", before, after)
	}
	proofBefore := map[string]api.SpawnRow{}
	for id := range wantIndexes {
		row, err := api.Get(e.reads(), e.view(), id)
		if err != nil {
			t.Fatal(err)
		}
		proofBefore[id] = row
	}
	// One real proving hook removes just this Native Subagent's record from
	// every projection. The adjacent main record and all on requests survive.
	if err := storefix.WithSeedPane(e.dbPath, "a-leaf", func(gate store.HookGate) error {
		payload := []byte(`{"hook_event_name":"SubagentStop","session_id":"family-session","agent_id":"off-child"}`)
		var stdout, stderr bytes.Buffer
		p := paneParent{pid: gate.ParentPID, start: gate.ParentStart}
		err := hook.Handle(context.Background(), bytes.NewReader(payload), &stdout, e.s, hook.HandleConfig{
			Env: func(key string) string {
				if key == "AGENT_DIRECTOR_INSTANCE_ID" {
					return "a-leaf"
				}
				return ""
			},
			ParentPID: func() int { return p.pid }, ParentProc: p,
			Start: e.now.Add(time.Second), Now: func() time.Time { return e.now.Add(time.Second) }, Stderr: &stderr,
		}, nil)
		if stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("proving hook stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	removed := offFacts[0].off.PromptID
	afterProof, err := api.List(e.reads(), e.view(), api.ListParams{})
	if err != nil {
		t.Fatal(err)
	}
	proofMarkers := map[string]*api.PromptMarker{}
	for _, row := range afterProof.Spawns {
		proofMarkers[row.InstanceID] = row.PromptMarker
	}
	for id, before := range proofBefore {
		got, err := api.Get(e.reads(), e.view(), id)
		if err != nil {
			t.Fatal(err)
		}
		wantFamily := slices.DeleteFunc(slices.Clone(before.FamilyOutstandingPrompts), func(p api.FamilyPrompt) bool { return p.PromptID == removed })
		wantOwn := slices.DeleteFunc(slices.Clone(before.OutstandingPrompts), func(p api.OutstandingPrompt) bool { return p.PromptID == removed })
		if !reflect.DeepEqual(got.FamilyOutstandingPrompts, wantFamily) || !reflect.DeepEqual(got.OutstandingPrompts, wantOwn) {
			t.Fatalf("proof left wrong projections for %s: family=%s want=%s own=%s wantOwn=%s", id, jsonOf(t, got.FamilyOutstandingPrompts), jsonOf(t, wantFamily), jsonOf(t, got.OutstandingPrompts), jsonOf(t, wantOwn))
		}
		wantOwners := []string{}
		for _, prompt := range wantFamily {
			if !slices.Contains(wantOwners, prompt.InstanceID) {
				wantOwners = append(wantOwners, prompt.InstanceID)
			}
		}
		if !reflect.DeepEqual(proofMarkers[id], &api.PromptMarker{Count: len(wantFamily), OwnerIDs: wantOwners}) {
			t.Fatalf("proof left wrong marker for %s: %+v", id, proofMarkers[id])
		}
	}
}

func TestFamilyClientReopenUsesDurableIndependentHistory(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	clock := tmuxfix.NewClock(time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC))
	live, err := apitest.ReadSurfaceProcessOptions()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := apitest.SeedSpawn(dbPath, "family-reopen", "working", "", "", "", true, apitest.WithSettle("waiting", clock.Now().UnixMilli()+settleMax), apitest.WithNoPane(), live[0], live[1]); err != nil {
		t.Fatal(err)
	}
	if err := apitest.SetFamilyHistory(dbPath, "family-reopen", "working", "waiting", clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	c := settleClientFor(t, dbPath, settleMax, tmuxfix.NewRecorder(), clock.Now)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Duration(settleMax) * time.Millisecond)
	reopened := settleClientFor(t, dbPath, settleMax, tmuxfix.NewRecorder(), clock.Now)
	status, row, listed := clientReported(t, reopened, "family-reopen")
	if status.State != "waiting" || status.FamilyState != "working" || row.FamilyState != "working" || listed.FamilyState != "working" {
		t.Fatalf("independent reopened reports: %+v %+v %+v", status, row, listed)
	}
}

func TestFamilyCursorStoredMembershipWhileWriterHeld(t *testing.T) {
	// Serial: deadline-sensitive held writer fixture runs outside the parallel wave.
	e, c, b, _ := cursorReadLaunch(t)
	// b.p85: the combined family reads must keep their production return bound.
	api.SetImmediateWorkBudgetForTest(c, 0)
	if _, err := apitest.SeedSpawn(e.dbPath, "family-parent", "waiting", "/family-parent", "", "", false, apitest.WithPID(b.RuntimePID), apitest.WithProcStarttime(b.RuntimeStart), apitest.WithNoPane()); err != nil {
		t.Fatal(err)
	}
	if err := apitest.SeedParentChild(e.dbPath, "family-parent", b.InstanceID); err != nil {
		t.Fatal(err)
	}
	e.pc.Set(b.GatewayPID, procfix.Gone())
	e.pc.Set(b.RuntimePID, procfix.Alive(b.RuntimeStart))
	release := apitest.HoldWriteLock(t, e.dbPath, time.Minute)
	defer release()
	start := time.Now()
	status, err := c.Status(b.InstanceID)
	if err != nil || status.State != "missing" || status.FamilyState != "working" {
		t.Fatalf("projected missing discarded stored live member: %+v %v", status, err)
	}
	parent, row, listed := clientReported(t, c, "family-parent")
	if parent.State != "waiting" || parent.FamilyState != "working" || row.FamilyState != "working" || listed.FamilyState != "working" {
		t.Fatalf("stored descendant excluded: %+v %+v %+v", parent, row, listed)
	}
	res, err := c.List(api.ListParams{Cwd: "/family-parent", Limit: 1})
	if err != nil || len(res.Spawns) != 1 || res.Spawns[0].FamilyState != "working" {
		t.Fatalf("filtered stored family=%+v %v", res, err)
	}
	if time.Since(start) > time.Second {
		t.Error("family reads waited for writer lock")
	}
	if got := e.columns(t, b.InstanceID); got.State == "missing" {
		t.Fatal("contended projection persisted terminal state")
	}
}
