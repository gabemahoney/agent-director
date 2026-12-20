package api_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

func manyIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("many-%02d", i)
	}
	return ids
}

// A caller can discover actionable Family prompts in two reads at its loaded cap.
func TestGetManyFamilyDiscovery(t *testing.T) {
	t.Parallel()
	e := newPaneEnv(t, paneSpec{agent: store.AgentClaude})
	storefix.RegisterStorePath(t, e.s, e.dbPath)
	e.pc.Set(relayEnvHook.PID, procfix.Alive(relayEnvHook.Starttime))
	const cap = 2
	bots := []string{"bot-claude", "bot-codex", "bot-quiet"}
	for i, id := range []string{bots[0], bots[1], bots[2], "child-claude", "child-codex"} {
		agent := store.AgentClaude
		if id == bots[1] || id == "child-codex" {
			agent = store.AgentCodex
		}
		opts := []apitest.SpawnOption{apitest.WithAgent(agent), apitest.WithNoPane(),
			apitest.WithPID(6000 + i), apitest.WithProcStarttime(apitest.LinuxProcStarttime)}
		if slices.Contains(bots, id) {
			opts = append(opts, apitest.WithRawLabels(`{"role":"bot"}`))
		}
		if _, err := apitest.SeedSpawn(e.dbPath, id, store.StateWaiting, "/tmp", "on", "session-"+id, false, opts...); err != nil {
			t.Fatal(err)
		}
		e.pc.Set(6000+i, procfix.Alive(apitest.LinuxProcStarttime))
	}
	for i, child := range []string{"child-claude", "child-codex"} {
		if err := apitest.SeedParentChild(e.dbPath, bots[i], child); err != nil {
			t.Fatal(err)
		}
	}
	settled := e.now.Add(time.Hour)
	want := map[string][]api.FamilyPrompt{}
	// Distinct inputs and reported native IDs must survive the nested projection.
	for i, spec := range []struct {
		owner, bot, token, tool, input, native string

		answered bool
	}{
		{bots[0], bots[0], storefix.TestRequestTokenA, "Bash", ` { "command" : "pwd" } `, "native-claude", false},
		{"child-claude", bots[0], storefix.TestRequestTokenB, "Read", `{"file_path":"/tmp/a","offset":2}`, "reported-child-claude", true},
		{bots[1], bots[1], storefix.TestRequestTokenC, "Write", `{"file_path":"/tmp/b", "content":"line\nnext"}`, "native-codex", true},
		{"child-codex", bots[1], "dddddddd-dddd-4ddd-addd-dddddddddddd", "Bash", `{"command":"printf hello", "description":null}`, "reported-child-codex", false},
	} {
		storefix.SeedRelayRequest(t, e.s, spec.owner, store.RelayRequest{RequestToken: spec.token,
			ToolName: spec.tool, ToolInput: spec.input, AgentID: spec.native, Hook: relayEnvHook, SettledAt: settled})
		pr, err := e.s.GetPermissionRequest(spec.owner, spec.token)
		if err != nil {
			t.Fatal(err)
		}
		created := e.now.Add(time.Duration(i-10) * time.Minute).Truncate(time.Second)
		if err := apitest.SetPermissionFacts(e.dbPath, pr.RequestID, apitest.PermissionTimes(created, e.now, settled, time.Time{}, time.Time{}, "")); err != nil {
			t.Fatal(err)
		}
		alive := true
		request := api.PermissionRequestInfo{RequestID: pr.RequestID, RequestToken: spec.token,
			ToolName: spec.tool, ToolInput: spec.input, RequestedAt: created,
			RequestDelivery: api.RequestDelivery{Delivery: api.DeliveryNotConfirmed, ConfirmBy: settled, HookAlive: &alive, PaneAnswer: "none"}}
		kind := "open"
		if spec.answered {
			if ok, err := e.s.DecidePermissionRequest(spec.owner, spec.token, "allow", "", store.WriterProcessDecide); err != nil || !ok {
				t.Fatalf("decide %s: %v, %v", spec.owner, ok, err)
			}
			if _, _, ok, err := e.s.AckRelayDecision(spec.owner, spec.token, e.now, store.DefaultLockWait, nil); err != nil || !ok {
				t.Fatalf("ack %s: %v, %v", spec.owner, ok, err)
			}
			decision := "allow"
			request.Decision = &decision
			request.Delivery = api.DeliveryDelivered
			at := e.now
			request.UnprovenSince = &at
			kind = "answered_may_still_show"
		}
		native := spec.native
		want[spec.bot] = append(want[spec.bot], api.FamilyPrompt{InstanceID: spec.owner,
			OutstandingPrompt: api.OutstandingPrompt{PromptID: fmt.Sprintf("on:%d", pr.RequestID), Kind: kind,
				SubagentID: &native, ToolName: spec.tool, ToolInput: spec.input, RequestedAt: created, Request: &request}})
	}
	// One off record per Family sits beside retained actionable on requests.
	// The bot-only list still discovers descendants it did not return.
	for i, child := range []string{"child-claude", "child-codex"} {
		p := familySeedOffPrompt(t, e.s, e.dbPath, child, "OffRead", "{\n \"path\": \"λ\\tfile\"\n}", "off-native-"+child, e.now.Add(-time.Minute))
		want[bots[i]] = append(want[bots[i]], api.FamilyPrompt{InstanceID: child, OutstandingPrompt: p})
		if err := seedAgentState(e.s, e.dbPath, child, store.StateWaiting); err != nil {
			t.Fatal(err)
		}
	}
	// paneEnv supplies the fakes and clock; this local client needs a cap that
	// ConfigKeys does not expose. Load it through the same public constructor.
	cfg := filepath.Join(t.TempDir(), "config.toml")
	writeConfig(t, cfg, "[get_many]\nid_cap = 2\n")
	c, err := api.New(api.Options{StorePath: e.dbPath, ConfigPath: cfg, TmuxClient: e.rec})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	api.SetProcCheckerForTest(c, e.pc)
	api.SetClockForTest(c, func() time.Time { return e.now })
	api.SetSelfPIDNSForTest(c, func() (string, bool) { return relayNS, true })
	listed, err := c.List(api.ListParams{Labels: []string{"role=bot"}})
	if err != nil {
		t.Fatal(err)
	}
	selected, all := []string{}, []string{}
	markers := map[string]*api.PromptMarker{}
	for _, row := range listed.Spawns {
		all = append(all, row.InstanceID)
		if row.PromptMarker == nil {
			t.Fatalf("%s has a null marker", row.InstanceID)
		}
		if row.PromptMarker.Count > 0 {
			selected = append(selected, row.InstanceID)
			markers[row.InstanceID] = row.PromptMarker
		} else if row.InstanceID != bots[2] || jsonOf(t, row.PromptMarker) != `{"count":0,"owner_ids":[]}` {
			t.Fatalf("unexpected empty marker: %s", jsonOf(t, row))
		}
	}
	slices.Sort(all)
	if !slices.Equal(all, bots) || len(selected) != cap || selected[0] == selected[1] {
		t.Fatalf("filtered bots=%v, positive IDs=%v; want %v and %d distinct positives", all, selected, bots, cap)
	}
	got, err := c.GetMany(selected)
	if err != nil || len(got.Spawns) != cap || len(got.NotFound) != 0 {
		t.Fatalf("discovery GetMany: %s, %v", jsonOf(t, got), err)
	}
	for i, row := range got.Spawns {
		if row.InstanceID != selected[i] || jsonOf(t, row.FamilyOutstandingPrompts) != jsonOf(t, want[row.InstanceID]) {
			t.Fatalf("%s Family prompts\ngot: %s\nwant: %s", row.InstanceID, jsonOf(t, row.FamilyOutstandingPrompts), jsonOf(t, want[row.InstanceID]))
		}
		owners := []string{}
		for _, prompt := range row.FamilyOutstandingPrompts {
			if prompt.Request != nil {
				request, err := c.GetPermission(api.GetPermissionParams{RequestToken: prompt.Request.RequestToken})
				if err != nil || request.RequestID != prompt.Request.RequestID || request.RequestToken != prompt.Request.RequestToken || request.ToolInput != prompt.ToolInput {
					t.Fatalf("discovered on token no longer addresses its owner: %+v, %v", request, err)
				}
			} else if wire := paJSON(t, prompt); wire["request"] != nil || len(wire) != 8 {
				t.Fatalf("discovered off prompt fabricated request facts: %s", jsonOf(t, prompt))
			}
			if !slices.Contains(owners, prompt.InstanceID) {
				owners = append(owners, prompt.InstanceID)
			}
		}
		marker := markers[row.InstanceID]
		if marker.Count != len(row.FamilyOutstandingPrompts) || !slices.Equal(marker.OwnerIDs, owners) {
			t.Fatalf("%s marker=%s; summary owners=%v", row.InstanceID, jsonOf(t, marker), owners)
		}
	}
	refused, err := c.GetMany(append(slices.Clone(selected), bots[2]))
	if !errors.Is(err, api.ErrTooManyIds) || api.ErrDetails(err) != (api.TooManyIdsDetails{IdCap: cap}) || jsonOf(t, refused) != `{"spawns":[],"not_found":[]}` {
		t.Fatalf("cap-plus-one: %s, %v, details=%+v", jsonOf(t, refused), err, api.ErrDetails(err))
	}
}

func TestGetManyValidatesBeforeReading(t *testing.T) {
	t.Parallel()
	e := newPaneEnv(t, paneSpec{agent: store.AgentClaude})
	c := e.client(t, apitest.ConfigKeys{})
	before := e.row(t)
	tooMany := append([]string{e.id}, manyIDs(20)...)
	cases := []struct {
		name        string
		ids         []string
		want        error
		description string
	}{
		{"nil", nil, api.ErrInvalidFlags, "ErrInvalidFlags: get-many: no ids given"},
		{"empty", []string{}, api.ErrInvalidFlags, "ErrInvalidFlags: get-many: no ids given"},
		{"cap", tooMany, api.ErrTooManyIds, ""},
		{"empty after live row", []string{e.id, ""}, api.ErrInvalidFlags, "ErrInvalidFlags: get-many: id at position 2 is empty"},
		{"repeat", []string{e.id, "distinctive-private-id", "distinctive-private-id"}, api.ErrInvalidFlags, "ErrInvalidFlags: get-many: id at position 3 repeats position 2"},
		{"cap before repeat", append(slices.Clone(tooMany[:20]), e.id), api.ErrTooManyIds, ""},
		{"cap before empty", append(slices.Clone(tooMany[:20]), ""), api.ErrTooManyIds, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := c.GetMany(tc.ids)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error=%v; want %v", err, tc.want)
			}
			if tc.description != "" && err.Error() != tc.description {
				t.Errorf("description=%q; want %q", err, tc.description)
			}
			if errors.Is(err, api.ErrTooManyIds) && api.ErrDetails(err) != (api.TooManyIdsDetails{IdCap: 20}) {
				t.Errorf("details=%+v", api.ErrDetails(err))
			}
			if jsonOf(t, got) != `{"spawns":[],"not_found":[]}` {
				t.Errorf("failure result=%s", jsonOf(t, got))
			}
			if !reflect.DeepEqual(before, e.row(t)) || len(e.rec.SocketCalls()) != 0 || len(e.rec.Calls()) != 0 {
				t.Fatal("refusal read or changed the live row")
			}
		})
	}
	// Exactly the default cap of 20 ids passes.
	ids := manyIDs(20)
	got, err := c.GetMany(ids)
	if err != nil || jsonOf(t, got.Spawns) != "[]" || !slices.Equal(got.NotFound, ids) {
		t.Fatalf("20 ids: %+v %v", got, err)
	}
}

func TestGetManyOrderAndExactIDs(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	for _, id := range []string{"B", "a", "A"} {
		e.seedRow(t, killRowSpec{ID: id, State: store.StateEnded})
	}
	c, _ := e.client(t)
	for _, ids := range [][]string{{"B", "a", "A"}, {" a", "missing", "a ", "b"}, {"B", " a", "A", "missing", "a"}} {
		got, err := c.GetMany(ids)
		if err != nil {
			t.Fatal(err)
		}
		found, absent := []string{}, []string{}
		for _, id := range ids {
			if slices.Contains([]string{"B", "a", "A"}, id) {
				found = append(found, id)
			} else {
				absent = append(absent, id)
			}
		}
		actual := []string{}
		for _, row := range got.Spawns {
			actual = append(actual, row.InstanceID)
		}
		if !slices.Equal(actual, found) || !slices.Equal(got.NotFound, absent) || got.Spawns == nil || got.NotFound == nil {
			t.Fatalf("ids=%v result=%+v", ids, got)
		}
	}
}

func TestGetManyCapLoadedAtConstruction(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	path := filepath.Join(t.TempDir(), "config.toml")
	writeConfig(t, path, "[get_many]\nid_cap = 2\n")
	old, _, err := e.clientFor(t, path)
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, path, "[get_many]\nid_cap = 1\n")
	newer, _, err := e.clientFor(t, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		c   *api.Client
		cap int
	}{{old, 2}, {newer, 1}} {
		if _, err := tc.c.GetMany(manyIDs(tc.cap)); err != nil {
			t.Fatal(err)
		}
		got, err := tc.c.GetMany(manyIDs(tc.cap + 1))
		if !errors.Is(err, api.ErrTooManyIds) || api.ErrDetails(err) != (api.TooManyIdsDetails{IdCap: tc.cap}) || jsonOf(t, got) != `{"spawns":[],"not_found":[]}` {
			t.Fatalf("cap %d: %+v %v", tc.cap, got, err)
		}
	}
}

func TestGetManyFailureKeepsEarlierWritesAndStops(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	first := e.seedRow(t, killRowSpec{State: store.StatePending, Agent: agentGone, Opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentCursor)}})
	second := e.seedRow(t, killRowSpec{State: store.StatePending, Agent: agentGone, Opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentCursor)}})
	third := e.seedRow(t, killRowSpec{State: store.StateWorking})
	c, _ := e.client(t)
	before := e.columns(t, third.ID)
	storefix.InjectWriteFailure(t, e.dbPath, storefix.WriteFailReuseRestore, second.ID)
	got, err := c.GetMany([]string{first.ID, second.ID, third.ID})
	if err == nil || errors.Is(err, api.ErrSpawnNotFound) || !strings.Contains(err.Error(), "injected write failure: reuse restore") {
		t.Fatalf("error=%v; want injected write failure", err)
	}
	if jsonOf(t, got) != `{"spawns":[],"not_found":[]}` {
		t.Fatalf("failure result=%s", jsonOf(t, got))
	}
	if state := mustGetSpawnState(t, e.st, first.ID); state != store.StateMissing {
		t.Fatalf("first write lost: %s", state)
	}
	if state := mustGetSpawnState(t, e.st, second.ID); state != store.StatePending {
		t.Fatalf("failed write committed: %s", state)
	}
	e.assertRowUnchanged(t, third.ID, before)
	e.assertNoTmuxCall(t)
}

func TestGetManyDoesNotWaitForWriter(t *testing.T) {
	t.Parallel()
	e := newPaneEnv(t, paneSpec{agent: store.AgentClaude, opts: []apitest.SpawnOption{apitest.WithNotes("committed active-row Notes\n雪")}})
	c := e.client(t, apitest.ConfigKeys{StoreBusyTimeoutMs: 10000})
	// b.p85: this held-writer return bound must keep production execution time.
	api.SetImmediateWorkBudgetForTest(c, 0)
	before := e.row(t)
	release := apitest.HoldWriteLock(t, e.dbPath, time.Minute)
	start := time.Now()
	got, err := c.GetMany([]string{e.id})
	elapsed := time.Since(start)
	if err != nil || len(got.Spawns) != 1 || elapsed > 2*time.Second {
		t.Fatalf("read under lock: %+v %v after %s", got, err, elapsed)
	}
	// b.oxn: the independent Notes read also succeeds under this WAL writer.
	if got.Spawns[0].Notes == nil || *got.Spawns[0].Notes != "committed active-row Notes\n雪" {
		t.Fatalf("active-row Notes under writer = %v", got.Spawns[0].Notes)
	}
	if !reflect.DeepEqual(before, e.row(t)) {
		t.Fatal("write committed under held lock")
	}
	release()
	// Prove this read would write when no writer holds the lock.
	apitest.ObserveDisplayRead(t, e.s, e.id, store.StateWorking, apitest.VersionAdvanced, func() (apitest.DisplayReading, error) {
		r, err := c.GetMany([]string{e.id})
		if err != nil {
			return apitest.DisplayReading{}, err
		}
		return apitest.DisplayReading{State: r.Spawns[0].State, DisplayedState: r.Spawns[0].DisplayedState}, nil
	})
}

// Only stopped sockets carry between ids; held answers and budgets stay per id.
func TestGetManyStopsAnUnansweringSocket(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		call    tmux.Call
		failure tmux.Failure
		calls   [3]int // shared socket: lookups, listings, captures
	}{
		{"lookup timeout", tmux.CallLookup, tmux.FailTimeout, [3]int{1, 0, 0}},
		{"unreadable pane listing", tmux.CallListPanes, tmux.FailUnrecognized, [3]int{1, 1, 0}},
		{"no server", tmux.CallLookup, tmux.FailNoServer, [3]int{3, 0, 0}},
		{"capture timeout", tmux.CallCapture, tmux.FailTimeout, [3]int{3, 3, 3}},
		{"budget not carried", "", 0, [3]int{3, 3, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newPaneEnv(t, paneSpec{agent: store.AgentClaude})
			shared := []string{e.id, e.addRow(t, store.AgentCodex, apitest.TestSocket, "%7", 4343), e.addRow(t, store.AgentClaude, apitest.TestSocket, "%8", 4344)}
			other := e.addRow(t, store.AgentCodex, fmbSocket(1), "%9", 4345)
			ids := []string{shared[0], other, shared[1], shared[2]}
			c := e.client(t, apitest.ConfigKeys{IdleScreenTimeoutSeconds: 60})
			// b.p85: keep production reads while pinning each id's own budget.
			api.SetImmediateWorkBudgetForTest(c, 0)
			_, _, baselined := apitest.RepeatUntilCommitted(func() bool {
				e.rec.Reset()
				if _, err := c.GetMany(ids); err != nil {
					t.Fatal(err)
				}
				for _, id := range ids {
					row, err := e.s.GetSpawn(id)
					if err != nil {
						t.Fatal(err)
					}
					if row.PaneSHA256 == "" {
						return false
					}
				}
				return true
			})
			if !baselined {
				t.Fatal("baselines never committed")
			}
			first := e.now
			committed := map[string]store.Spawn{}
			for _, id := range ids {
				row, err := e.s.GetSpawn(id)
				if err != nil || row.PaneSHA256 == "" {
					t.Fatalf("setup: row %s has no baseline: %+v %v", id, row, err)
				}
				committed[id] = row
			}
			e.now = e.now.Add(time.Second)
			var charge time.Duration
			var got api.GetManyResult
			attempts, elapsed, observed := apitest.RepeatUntilCommitted(func() bool {
				// Each attempt measures one call at the same injected time.
				e.rec.Reset()
				if tc.failure != 0 {
					e.rec.Script(apitest.TestSocket, tmuxfix.Script{Failure: tc.failure}, tc.call)
				} else {
					// Three calls fit one id's budget; two ids' six calls reach it.
					charge = (config.Tmux{}).EffectiveSweepBudget() / 6
					clock := tmuxfix.NewClock(e.now)
					e.rec.WithVirtualTime(clock, tmux.Timeouts{Query: charge, Action: charge})
					api.SetClockForTest(c, clock.Now)
				}
				var err error
				got, err = c.GetMany(ids)
				if err != nil || len(got.Spawns) != len(ids) || len(got.NotFound) != 0 {
					t.Fatalf("get-many = %+v, %v", got, err)
				}
				for _, id := range ids {
					row, err := e.s.GetSpawn(id)
					if err != nil {
						t.Fatal(err)
					}
					// Same-value samples update evidence without advancing the version.
					if row.DisplayEvidence == committed[id].DisplayEvidence {
						return false
					}
				}
				return true
			})
			if !observed {
				t.Fatalf("pane observations never committed in %d attempts over %v", attempts, elapsed)
			}
			calls := map[string][3]int{}
			for _, call := range e.rec.SocketCalls() {
				counts := calls[call.Socket]
				switch call.Call {
				case tmux.CallLookup:
					counts[0]++
				case tmux.CallListPanes:
					counts[1]++
				case tmux.CallCapture:
					counts[2]++
				default:
					t.Errorf("unexpected tmux call: %+v", call)
				}
				calls[call.Socket] = counts
			}
			wantCalls := map[string][3]int{apitest.TestSocket: tc.calls, fmbSocket(1): {1, 1, 1}}
			if !reflect.DeepEqual(calls, wantCalls) {
				t.Errorf("tmux calls per socket (lookup, listing, capture) = %v; want %v", calls, wantCalls)
			}
			for i, detail := range got.Spawns {
				id := ids[i]
				if detail.InstanceID != id {
					t.Fatalf("row %d = %s; want %s", i, detail.InstanceID, id)
				}
				row, err := e.s.GetSpawn(id)
				if err != nil {
					t.Fatal(err)
				}
				before := committed[id]
				reason := ""
				if tc.failure != 0 && id != other {
					reason = store.ReasonUnreadable
					if row.ObservationVersion != before.ObservationVersion+1 || row.PaneSHA256 != "" || row.PaneSinceMillis != 0 {
						t.Errorf("failed sample kept row %s's baseline: before=%+v after=%+v", id, before, row)
					}
				} else if row.ObservationVersion != before.ObservationVersion || row.PaneSHA256 != before.PaneSHA256 || row.PaneSinceMillis != before.PaneSinceMillis {
					t.Errorf("sampled row %s lost its baseline: before=%+v after=%+v", id, before, row)
				}
				// In particular, later stopped ids report unreadable, not deadline.
				checked := e.now.Add(time.Duration(i+1) * 3 * charge)
				assertPaneRecord(t, detail.Confirmations.DisplayedState, first, checked, reason)
			}
		})
	}
}

// b.rho: every batch entry carries its own stored version, zero included;
// batch ordering and missing-ID handling must not transfer a neighbor's version.
func TestGetManyRowVersions(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	for i, id := range []string{"zero", "positive"} {
		e.seedRow(t, killRowSpec{ID: id, State: store.StateEnded, Opts: []apitest.SpawnOption{apitest.WithRowVersion(int64(i * 37))}})
	}
	c, _ := e.client(t)
	got, err := c.GetMany([]string{"positive", "absent", "zero"})
	if err != nil || len(got.Spawns) != 2 || !slices.Equal(got.NotFound, []string{"absent"}) {
		t.Fatalf("get-many shape: rows %d, not_found %v, err %v", len(got.Spawns), got.NotFound, err)
	}
	for i, want := range []int64{37, 0} {
		if got.Spawns[i].RowVersion != want {
			t.Errorf("entry %d row_version = %d; want %d", i, got.Spawns[i].RowVersion, want)
		}
		one, err := c.Get(got.Spawns[i].InstanceID)
		if err != nil || one.RowVersion != got.Spawns[i].RowVersion {
			t.Errorf("entry %d differs from sequential get: version %d, err %v", i, one.RowVersion, err)
		}
	}
}
