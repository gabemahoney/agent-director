package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// assertFamilyPromptReads checks the complete relation, including duplicates,
// against explicit membership; detail is independently read by request token.
func assertFamilyPromptReads(t *testing.T, f *v5Store, want map[string][]store.PermissionRow, off ...map[string][]store.FamilyRelayOffRecord) {
	t.Helper()
	wantOff := map[string][]store.FamilyRelayOffRecord{}
	if len(off) != 0 {
		wantOff = off[0]
	}
	wantCounts := map[store.FamilyPromptReach]int{}
	for target, requests := range want {
		for _, pr := range requests {
			wantCounts[store.FamilyPromptReach{Source: "on", RecordID: pr.RequestID, InstanceID: pr.InstanceID,
				RequestedAt: pr.CreatedAt, ReachedInstanceID: target}]++
		}
	}
	for target, records := range wantOff {
		for _, r := range records {
			wantCounts[store.FamilyPromptReach{Source: "off", RecordID: r.RecordID, InstanceID: r.InstanceID,
				RequestedAt: r.CreatedAt, ReachedInstanceID: target}]++
		}
	}
	// The deadline is a hang guard for recursive cycles, not a speed assertion.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	counts, err := f.s.WithContext(ctx).ReadFamilyPromptCounts(store.DefaultLockWait)
	cancel()
	if err != nil || counts == nil {
		t.Errorf("counts = %v, %v; want a non-nil successful read", counts, err)
	}
	gotCounts := map[store.FamilyPromptReach]int{}
	for _, reach := range counts {
		gotCounts[reach]++
	}
	if !reflect.DeepEqual(gotCounts, wantCounts) {
		t.Errorf("prompt/reached pairs = %+v; want %+v", gotCounts, wantCounts)
	}
	fullCounts := map[store.FamilyPromptReach]int{}
	for target, requests := range want {
		ordered := append([]store.PermissionRow{}, requests...)
		sort.Slice(ordered, func(i, j int) bool {
			a, b := ordered[i], ordered[j]
			if !a.CreatedAt.Equal(b.CreatedAt) {
				return a.CreatedAt.Before(b.CreatedAt)
			}
			if a.InstanceID != b.InstanceID {
				return a.InstanceID < b.InstanceID
			}
			return a.RequestID < b.RequestID
		})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		full, err := f.s.WithContext(ctx).ReadFamilyPrompts(target, store.DefaultLockWait)
		if err != nil || !reflect.DeepEqual(full.Requests, ordered) {
			t.Errorf("full = %+v, %v; want complete ordered requests %+v", full.Requests, err, ordered)
		}
		orderedOff := append([]store.FamilyRelayOffRecord{}, wantOff[target]...)
		sort.Slice(orderedOff, func(i, j int) bool {
			a, b := orderedOff[i], orderedOff[j]
			if !a.CreatedAt.Equal(b.CreatedAt) {
				return a.CreatedAt.Before(b.CreatedAt)
			}
			if a.InstanceID != b.InstanceID {
				return a.InstanceID < b.InstanceID
			}
			return a.RecordID < b.RecordID
		})
		if !reflect.DeepEqual(full.RelayOffRecords, orderedOff) {
			t.Errorf("full relay-off records = %+v; want %+v", full.RelayOffRecords, orderedOff)
		}
		for _, r := range full.RelayOffRecords {
			fullCounts[store.FamilyPromptReach{Source: "off", RecordID: r.RecordID, InstanceID: r.InstanceID,
				RequestedAt: r.CreatedAt, ReachedInstanceID: target}]++
		}
		for _, pr := range full.Requests {
			fullCounts[store.FamilyPromptReach{Source: "on", RecordID: pr.RequestID, InstanceID: pr.InstanceID,
				RequestedAt: pr.CreatedAt, ReachedInstanceID: target}]++
		}
	}
	if !reflect.DeepEqual(fullCounts, gotCounts) {
		t.Errorf("full/count relation differs: full %+v; counts %+v", fullCounts, gotCounts)
	}
}

// recordFamilyOff follows Task A's real gated record pattern. Only generated
// identity/time are read independently; payload expectations come from the input.
func recordFamilyOff(t *testing.T, f *v5Store, owner, child string) store.FamilyRelayOffRecord {
	t.Helper()
	p := store.RelayOffPrompt{ToolName: "Read", ToolInput: " {\"path\": \"a b\", \"n\":9007199254740993}\n", AgentID: child}
	err := storefix.WithSeedPane(f.path, owner, func(g store.HookGate) error {
		g.Event = "PermissionRequest"
		_, applied, err := f.s.ApplyRelayOffPermission(owner, g, p, "", false)
		if err == nil && !applied.Applied {
			return fmt.Errorf("relay-off record not applied: %+v", applied)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	r := store.FamilyRelayOffRecord{InstanceID: owner, ToolName: p.ToolName, ToolInput: p.ToolInput,
		AgentID: sql.NullString{String: child, Valid: child != ""}}
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT record_id, created_at FROM relay_off_prompts WHERE instance_id = ? ORDER BY record_id DESC LIMIT 1`, owner).
		Scan(&r.RecordID, &r.CreatedAt); err != nil {
		t.Fatal(err)
	}
	return r
}

// b.5to: family membership is raw-live ownership plus current ancestry,
// independent of display/settling, with complete payload and total order.
func TestFamilyPromptMembershipAndPayload(t *testing.T) {
	f := newV5Store(t)
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct{ id, state string }{
		{"root", store.StateWaiting}, {"a-child", store.StateWorking}, {"z-leaf", store.StateAskUser},
		{"ended", store.StateEnded}, {"missing", store.StateMissing}, {"deep", store.StateWaiting},
		{"other", store.StateWaiting}, {"empty", store.StateWaiting},
	} {
		if _, err := apitest.SeedSpawn(f.path, row.id, row.state, "/tmp", "on", "session-"+row.id, false,
			withToken(goodToken), apitest.WithSettle(store.StateEnded, at.UnixMilli()),
			apitest.WithDisplayObservation(storedNeedsIntelligence)); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range [][2]string{{"root", "a-child"}, {"a-child", "z-leaf"},
		{"root", "ended"}, {"ended", "missing"}, {"missing", "deep"}} {
		if err := apitest.SeedParentChild(f.path, link[0], link[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := apitest.SetFamilyHistory(f.path, "root", store.StateWaiting, store.StateWorking, at.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	// IDs 9 and 10 share an owner and time: lexical record ordering is wrong.
	rich := func(m map[string]any) {
		m["tool_input"] = " {\"path\": \"a b\", \"nested\": [1, true]}\n"
		m["tool_use_id"], m["agent_id"] = "tool-family", "unrecorded-native-child"
		m["main_turn_end_eligible"] = 0
		m["hook_pid"], m["hook_starttime"], m["hook_pidns"] = 4321, "777", "pid:[4026531836]"
		m["decided_at"] = at.Add(time.Second).Format("2006-01-02 15:04:05")
		m["attempted_decision"], m["attempted_at"] = "deny", at.Add(2*time.Second).UnixMilli()
		m["pane_as"], m["pane_sender_pid"], m["pane_sender_starttime"] = "allow", 5678, "888"
		m["pane_sender_pidns"], m["pane_intent_at"] = "pid:[4026531836]", at.Add(3*time.Second).UnixMilli()
		m["decision_origin"], m["response_state"] = store.DecisionOriginCaller, store.ResponseRelayIssued
		m["owner_life_number"], m["owner_session_id"], m["owner_cursor_connection"] = 7, "previous-session", "recorded-connection"
	}
	rows := map[string]store.PermissionRow{}
	for _, req := range []struct {
		name, owner string
		created     time.Time
		opts        []apitest.PermissionOption
	}{
		{"root", "root", at.Add(-time.Second), nil},
		{"leaf9", "z-leaf", at, []apitest.PermissionOption{rich, apitest.PermissionToken(storefix.TestRequestTokenA),
			apitest.PermissionOwner(goodToken, 12), apitest.PermissionDecision("allow", store.DecisionReasonOperator),
			apitest.PermissionDelivered(at.Add(4 * time.Second)), apitest.PermissionAnswer(store.PaneAnswerIntent),
			apitest.PermissionClosed(at.Add(5 * time.Second))}},
		{"leaf10", "z-leaf", at, nil},
		{"child", "a-child", at, nil},
		{"later", "z-leaf", at.Add(time.Second), nil},
		{"deep", "deep", at, nil},
		{"ended", "ended", at, nil},
		{"missing", "missing", at, nil},
		{"other", "other", at, nil},
	} {
		opts := append([]apitest.PermissionOption{apitest.PermissionTimes(req.created, at, at.Add(time.Minute),
			at.Add(6*time.Second), at.Add(6*time.Second), store.FallbackProcess)}, req.opts...)
		seed, err := apitest.SeedPermissionRequest(f.path, req.owner, "Read", opts...)
		if err != nil {
			t.Fatal(err)
		}
		if req.name == "leaf9" {
			// Change the key separately: all other option updates address
			// the original key, and their map iteration order is unspecified.
			if err := apitest.SetPermissionFacts(f.path, seed.RequestID, func(m map[string]any) { m["request_id"] = int64(9) }); err != nil {
				t.Fatal(err)
			}
		}
		pr, err := f.s.GetPermissionRequest(req.owner, seed.RequestToken)
		if err != nil {
			t.Fatal(err)
		}
		rows[req.name] = pr
	}
	offRoot := recordFamilyOff(t, f, "root", "")
	offLeaf := recordFamilyOff(t, f, "z-leaf", "native-child")
	offLeaf2 := recordFamilyOff(t, f, "z-leaf", "")
	offDeep := recordFamilyOff(t, f, "deep", "unlisted-child")
	offOther := recordFamilyOff(t, f, "other", "")
	if offRoot.RecordID != rows["root"].RequestID {
		t.Fatal("fixture needs independently colliding on/off numeric IDs")
	}
	assertFamilyPromptReads(t, f, map[string][]store.PermissionRow{
		"root":    {rows["root"], rows["child"], rows["leaf9"], rows["leaf10"], rows["later"], rows["deep"]},
		"a-child": {rows["child"], rows["leaf9"], rows["leaf10"], rows["later"]},
		"z-leaf":  {rows["leaf9"], rows["leaf10"], rows["later"]},
		"ended":   {rows["deep"]}, "missing": {rows["deep"]}, "deep": {rows["deep"]},
		"other": {rows["other"]}, "empty": {}, "absent": {},
	}, map[string][]store.FamilyRelayOffRecord{
		"root": {offRoot, offLeaf, offLeaf2, offDeep}, "a-child": {offLeaf, offLeaf2},
		"z-leaf": {offLeaf, offLeaf2}, "ended": {offDeep}, "missing": {offDeep}, "deep": {offDeep},
		"other": {offOther},
	})
}

// b.5to: answer/delivery facts do not prove a dialog gone, and Cursor's
// earlier-launch exclusion uses each actual owner's token and agent.
func TestFamilyPromptSelection(t *testing.T) {
	f := newV5Store(t)
	root := f.seed(store.StateWaiting, "selection-root")
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	const earlier = "fedcba9876543210"
	want := map[string][]store.PermissionRow{root: {}}
	for _, tc := range []struct {
		name, agent, current, owner, relay string
		facts                              []apitest.PermissionOption
		selected                           bool
	}{
		{"proven", store.AgentClaude, goodToken, goodToken, "on", []apitest.PermissionOption{apitest.PermissionProof(at)}, false},
		{"acknowledged", store.AgentClaude, goodToken, goodToken, "on", []apitest.PermissionOption{
			apitest.PermissionDecision("allow", store.DecisionReasonOperator), apitest.PermissionDelivered(at)}, true},
		{"pane sent", store.AgentClaude, goodToken, goodToken, "on", []apitest.PermissionOption{apitest.PermissionAnswer(store.PaneAnswerSent)}, true},
		{"pane outside", store.AgentClaude, goodToken, goodToken, "on", []apitest.PermissionOption{apitest.PermissionAnswer(store.PaneAnswerOutside)}, true},
		{"pane tool ran unproven", store.AgentClaude, goodToken, goodToken, "on", []apitest.PermissionOption{apitest.PermissionAnswer(store.PaneAnswerToolRan)}, true},
		{"closed unproven", store.AgentClaude, goodToken, goodToken, "on", []apitest.PermissionOption{apitest.PermissionClosed(at)}, true},
		{"cursor earlier", store.AgentCursor, goodToken, earlier, "on", nil, false},
		{"cursor current", store.AgentCursor, goodToken, goodToken, "on", nil, true},
		{"cursor owner NULL", store.AgentCursor, goodToken, "", "on", nil, true},
		{"cursor owner empty", store.AgentCursor, goodToken, "", "on", []apitest.PermissionOption{
			func(m map[string]any) { m["owner_launch_token"] = "" }}, true},
		{"cursor current NULL", store.AgentCursor, "", earlier, "on", nil, true},
		{"codex mismatch relay off", store.AgentCodex, goodToken, earlier, "off", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := f.seed(store.StateWaiting, "selection-session", apitest.WithAgent(tc.agent),
				withToken(tc.current), apitest.WithRelayMode(tc.relay))
			if err := apitest.SeedParentChild(f.path, root, id); err != nil {
				t.Fatal(err)
			}
			opts := append([]apitest.PermissionOption{apitest.PermissionOwner(tc.owner, 4),
				apitest.PermissionTimes(at, at, at.Add(time.Minute), time.Time{}, time.Time{}, "")}, tc.facts...)
			seedOwner := id
			if tc.current == "" {
				// A historical request survives missing launch metadata. The
				// current Cursor hook gate cannot admit a request without it.
				seedOwner = root
			}
			seed, err := apitest.SeedPermissionRequest(f.path, seedOwner, "Bash", opts...)
			if err != nil {
				t.Fatal(err)
			}
			if seedOwner != id {
				if err := apitest.SetPermissionFacts(f.path, seed.RequestID, func(m map[string]any) { m["instance_id"] = id }); err != nil {
					t.Fatal(err)
				}
			}
			pr, err := f.s.GetPermissionRequest(id, seed.RequestToken)
			if err != nil {
				t.Fatal(err)
			}
			owner, err := f.s.GetSpawn(id)
			if err != nil {
				t.Fatal(err)
			}
			if pr.HoldsDialog(owner.Agent, owner.Identity.Token) != tc.selected {
				t.Fatalf("HoldsDialog(%+v, %+v) disagrees with independent expectation %v", pr, owner, tc.selected)
			}
			want[id] = []store.PermissionRow{}
			if tc.selected {
				want[id] = append(want[id], pr)
				want[root] = append(want[root], pr)
			}
		})
	}
	assertFamilyPromptReads(t, f, want)
}

// b.5to: each owner has its own visited set; cycles neither hang nor leak
// prompts to another family, and multiple requests remain distinct.
func TestFamilyPromptCycles(t *testing.T) {
	for _, size := range []int{1, 3} {
		name := "self"
		if size > 1 {
			name = "three rows"
		}
		t.Run(name, func(t *testing.T) {
			f := newV5Store(t)
			outside := f.seed(store.StateWaiting, "outside")
			ids := make([]string, size)
			for i := range ids {
				ids[i] = f.seed(store.StateWaiting, "cycle")
			}
			for i, id := range ids {
				// SeedParentChild's extra settled-tree initialization uses
				// UNION ALL and cannot seed cycles. The store writer itself
				// refreshes the family with a cycle-safe UNION walk.
				if err := f.s.SetParentID(id, ids[(i+1)%size]); err != nil {
					t.Fatal(err)
				}
			}
			want := map[string][]store.PermissionRow{outside: {}}
			wantOff := map[string][]store.FamilyRelayOffRecord{}
			for _, owner := range append(append([]string{}, ids...), ids[0], outside) {
				seed, err := apitest.SeedPermissionRequest(f.path, owner, "Read")
				if err != nil {
					t.Fatal(err)
				}
				pr, err := f.s.GetPermissionRequest(owner, seed.RequestToken)
				if err != nil {
					t.Fatal(err)
				}
				targets := ids
				if owner == outside {
					targets = []string{outside}
				}
				r := recordFamilyOff(t, f, owner, "cycle-child")
				for _, target := range targets {
					wantOff[target] = append(wantOff[target], r)
					want[target] = append(want[target], pr)
				}
			}
			assertFamilyPromptReads(t, f, want, wantOff)
		})
	}
}

func TestFamilyPromptEmptyStore(t *testing.T) {
	assertFamilyPromptReads(t, newV5Store(t), map[string][]store.PermissionRow{"absent": {}})
}

func familyAt(t *testing.T, f *v5Store, id string, ms, now int64, want string) {
	t.Helper()
	r := store.SettleRead{SettleMs: ms, NowMs: now}
	_, _, family, _, err := f.s.SpawnStatusWithFamily(id, r)
	if err != nil {
		t.Fatal(err)
	}
	if family != want {
		t.Errorf("status family = %q; want %q", family, want)
	}
	row, err := f.s.GetSpawnSettled(id, r)
	if err != nil {
		t.Fatal(err)
	}
	if row.FamilyState != want {
		t.Errorf("family %s at %d/%d = %q; want %q", id, now, ms, row.FamilyState, want)
	}
	rows, err := f.s.ListSpawns(store.ListFilters{Settle: r})
	if err != nil {
		t.Fatal(err)
	}
	for _, listed := range rows {
		if listed.InstanceID == id && listed.FamilyState != want {
			t.Errorf("listed family = %q; want %q", listed.FamilyState, want)
		}
	}
}

func familyHistory(t *testing.T, f *v5Store, id string) (string, string, int64) {
	t.Helper()
	raw, base, stamp, err := apitest.ReadFamilyHistory(f.path, id)
	if err != nil {
		t.Fatal(err)
	}
	return raw, base, stamp
}

func TestFamilySettling(t *testing.T) {
	for _, tc := range []struct {
		name, initial, next string
		terminal            bool
	}{
		{"work begins", store.StateWaiting, store.StateWorking, false},
		{"work finishes", store.StateWorking, store.StateWaiting, false},
		{"last live member ends", store.StateWorking, store.StateEnded, true},
		{"last live member missing", store.StateWorking, store.StateMissing, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newV5Store(t)
			parent := f.seed(store.StateWaiting, "")
			child := f.seed(store.StateWaiting, "")
			leaf := f.seed(tc.initial, "", rowVersionSeed()...)
			for _, link := range [][2]string{{parent, child}, {child, leaf}} {
				if err := apitest.SeedParentChild(f.path, link[0], link[1]); err != nil {
					t.Fatal(err)
				}
			}
			f.s.SetSettleMs(settleT)
			hookTo(tc.next)(t, f, leaf)
			_, _, stamp := familyHistory(t, f, parent)
			before, after := tc.initial, store.StateWorking
			if tc.next == store.StateWaiting || tc.terminal {
				after = store.StateWaiting
			}
			for _, id := range []string{parent, child, leaf} {
				for _, offset := range []int64{-1, 0, settleT - 1} {
					familyAt(t, f, id, settleT, stamp+offset, before)
				}
				familyAt(t, f, id, settleT, stamp+settleT, after)
				familyAt(t, f, id, 0, stamp, after)
				familyAt(t, f, id, -1, stamp, after)
			}
			// The ancestor's own state never changed; terminal own-state reads stay immediate.
			assertReportedAt(t, f, parent, settleT, stamp, store.StateWaiting)
			if tc.terminal {
				assertReportedAt(t, f, leaf, settleT, stamp, tc.next)
			}
			// No polls are needed for durable history, and reopening does not reset it.
			if err := f.owner.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := store.Open(f.path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			// b.svg: reopened fixture work has the same incidental budget.
			f.owner = reopened
			f.s = reopened.WithImmediateWorkBudgetForTest(30 * time.Second)
			familyAt(t, f, parent, settleT, stamp+settleT, after)
			familyAt(t, f, parent, 2*settleT, stamp+settleT, before)
		})
	}
}

func TestFamilyShortReversalsAndUnchangedAggregate(t *testing.T) {
	for _, initial := range []string{store.StateWaiting, store.StateWorking} {
		t.Run(initial, func(t *testing.T) {
			t.Parallel()
			f := newV5Store(t)
			id := f.seed(initial, "", rowVersionSeed()...)
			f.s.SetSettleMs(settleT)
			next := store.StateWorking
			if initial == store.StateWorking {
				next = store.StateWaiting
			}
			hookTo(next)(t, f, id)
			_, _, first := familyHistory(t, f, id)
			hookTo(initial)(t, f, id)
			_, _, last := familyHistory(t, f, id)
			if last-first >= settleT {
				t.Fatal("fixture reversal exceeded interval")
			}
			familyAt(t, f, id, settleT, last, initial)
			familyAt(t, f, id, settleT, last+settleT, initial)
		})
	}
	t.Run("permission and own state changes do not restart family clock", func(t *testing.T) {
		f := newV5Store(t)
		id := f.seed(store.StateWaiting, "", rowVersionSeed()...)
		f.s.SetSettleMs(settleT)
		hookTo(store.StateWorking)(t, f, id)
		_, _, stamp := familyHistory(t, f, id)
		hookTo(store.StateAskUser)(t, f, id)
		_, base, after := familyHistory(t, f, id)
		if after != stamp || base != store.StateWaiting {
			t.Fatalf("unchanged aggregate restarted history: %q %d -> %d", base, stamp, after)
		}
		familyAt(t, f, id, settleT, stamp+settleT, store.StateWorking)
		// Deliberately give own state a newer, independent clock.
		if err := apitest.SetSettle(f.path, id, store.StateWaiting, stamp+settleT); err != nil {
			t.Fatal(err)
		}
		assertReportedAt(t, f, id, settleT, stamp+settleT, store.StateWaiting)
		familyAt(t, f, id, settleT, stamp+settleT, store.StateWorking)
	})
}

func TestFamilyLifecycleMembership(t *testing.T) {
	for _, mode := range []string{"resume", "reuse"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newV5Store(t)
			oldParent := f.seed(store.StateWaiting, "")
			newParent := f.seed(store.StateWaiting, "")
			id := f.seed(store.StateEnded, "", rowVersionSeed()...)
			leaf := f.seed(store.StateWorking, "")
			for _, link := range [][2]string{{oldParent, id}, {id, leaf}} {
				if err := apitest.SeedParentChild(f.path, link[0], link[1]); err != nil {
					t.Fatal(err)
				}
			}
			familyAt(t, f, oldParent, 0, 0, store.StateWorking)
			if mode == "resume" {
				prior := rvExamine(t, f, id)
				res, version, err := f.s.MoveToPendingWithExit(id, prior.Snapshot, rvMoveStart, rvMoveToken, rvMoveSocket, newParent, store.LaunchOwner{}, store.BusySendDefaultsChoice{}, storefix.ExitEvidence(t, f.s, id))
				if err != nil || res != store.CondApplied {
					t.Fatalf("resume: %v %v", res, err)
				}
				familyAt(t, f, oldParent, 0, 0, store.StateWaiting)
				familyAt(t, f, newParent, 0, 0, store.StateWorking)
				if err := storefix.DeleteWithExit(t, f.s, leaf); err != nil {
					t.Fatal(err)
				}
				res, err = f.s.RestoreAfterFailedResume(id, version, store.ResumePrior{State: prior.State, EndedAtText: prior.EndedAtText, Identity: prior.Identity})
				if err != nil || res != store.CondApplied {
					t.Fatalf("restore resume: %v %v", res, err)
				}
				familyAt(t, f, newParent, 0, 0, store.StateWaiting)
			} else {
				prior := rvReuseRead(t, f, id)
				res, _, version, err := f.s.ResetForReuse(id, prior.Snapshot, prior.Agent, storefix.WithExit(t, f.s, id, rvReuseFresh(newParent)))
				if err != nil || res != store.CondApplied {
					t.Fatalf("reuse: %v %v", res, err)
				}
				familyAt(t, f, oldParent, 0, 0, store.StateWaiting)
				familyAt(t, f, newParent, 0, 0, store.StateWorking)
				res, err = f.s.RestoreAfterFailedReuse(id, version, prior.Life, time.Now())
				if err != nil || res != store.CondApplied {
					t.Fatalf("restore reuse: %v %v", res, err)
				}
				familyAt(t, f, oldParent, 0, 0, store.StateWorking)
				familyAt(t, f, newParent, 0, 0, store.StateWaiting)
				if err := storefix.DeleteWithExit(t, f.s, id); err != nil {
					t.Fatal(err)
				}
				familyAt(t, f, oldParent, 0, 0, store.StateWaiting)
				familyAt(t, f, leaf, 0, 0, store.StateWorking)
			}
		})
	}
	t.Run("insert initializes pending and changes parent once", func(t *testing.T) {
		f := newV5Store(t)
		parent := f.seed(store.StateWaiting, "")
		f.s.SetSettleMs(settleT)
		if err := f.s.InsertPending(store.Spawn{InstanceID: "family-new", ParentID: parent, CWD: "/tmp", TmuxSessionName: "family-new", Agent: store.AgentClaude}); err != nil {
			t.Fatal(err)
		}
		_, _, stamp := familyHistory(t, f, parent)
		familyAt(t, f, "family-new", settleT, stamp, store.StateWorking)
		familyAt(t, f, parent, settleT, stamp, store.StateWaiting)
		familyAt(t, f, parent, settleT, stamp+settleT, store.StateWorking)
	})
}
