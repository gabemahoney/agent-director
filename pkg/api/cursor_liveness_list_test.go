package api_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

func TestCursorListFixedSelectionBeforeGatewayRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		gateway    procfix.Process
		permission bool
		state      []string
		limit      int
		missing    bool
		deferSave  bool
	}{
		{name: "gone working", gateway: procfix.Gone(), missing: true},
		{name: "recycled permission", gateway: procfix.Alive(apitest.DarwinProcStarttime), permission: true, missing: true},
		{name: "missing filter excludes newly missing", gateway: procfix.Gone(), state: []string{store.StateMissing}, missing: true},
		{name: "working limit retains selected newly missing", gateway: procfix.Gone(), state: []string{store.StateWorking}, limit: 1, missing: true},
		// b.6uf: the reported subtest, with the save forced to defer on both List calls.
		{name: "working limit retains selected newly missing save deferred", gateway: procfix.Gone(), state: []string{store.StateWorking}, limit: 1, missing: true, deferSave: true},
		{name: "alive unchanged", gateway: procfix.Alive(apitest.LinuxProcStarttime)},
		{name: "unknown unchanged", gateway: procfix.Unreadable()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, c, b, token := cursorReadLaunch(t)
			if tc.deferSave {
				// b.p85: this cell deliberately exhausts its own production second.
				api.SetImmediateWorkBudgetForTest(c, 0)
			}
			e.pc.Set(b.GatewayPID, tc.gateway)
			e.pc.Set(b.RuntimePID, procfix.Alive(b.RuntimeStart))
			if tc.permission {
				if err := apitest.SetSettle(e.dbPath, b.InstanceID, store.StateCheckPermission, e.clock.Now().UnixMilli()); err != nil {
					t.Fatal(err)
				}
			}
			cursorReadSQL(t, e.dbPath, "UPDATE spawns SET labels=? WHERE instance_id=?", `{"list-liveness":"target"}`, b.InstanceID)
			// The survivor stays live; stored filters and limit choose membership.
			survivor, err := apitest.SeedSpawn(e.dbPath, "", store.StateWorking, "", "", "", false, apitest.WithNoPane(), apitest.WithPID(b.RuntimePID), apitest.WithProcStarttime(b.RuntimeStart))
			if err != nil {
				t.Fatal(err)
			}
			cursorReadSQL(t, e.dbPath, "UPDATE spawns SET labels=? WHERE instance_id=?", `{"list-liveness":"target"}`, survivor)
			sibling, err := apitest.SeedSpawn(e.dbPath, "", store.StateWorking, "", "", "", false, apitest.WithAgent(store.AgentCursor), apitest.WithLaunchIdentity(store.LaunchIdentity{Token: "list-alive", PanePID: b.GatewayPID + 20, PaneStarttime: b.GatewayStart}))
			if err != nil {
				t.Fatal(err)
			}
			e.pc.Set(b.GatewayPID+20, procfix.Alive(b.GatewayStart))
			before, siblingBefore, survivorBefore := e.columns(t, b.InstanceID), e.columns(t, sibling), e.columns(t, survivor)
			prBefore, err := e.st.GetPermissionRequest(b.InstanceID, token)
			if err != nil {
				t.Fatal(err)
			}
			// SR-8.4: this Get has neither a process provider nor optional store
			// writers. Even a known-dead gateway must stay live until List acts.
			readOnly := struct{ api.GetStore }{e.st}
			view := api.RelayView{Now: e.clock.Now}
			baseline, err := api.Get(readOnly, view, b.InstanceID)
			if err != nil {
				t.Fatal(err)
			}
			if baseline.State != before.State || len(baseline.UnprovenRequests) != 1 || baseline.UnprovenRequests[0].RequestToken != token || len(e.pc.StartTimeCalls()) != 0 || !reflect.DeepEqual(before, e.columns(t, b.InstanceID)) {
				t.Fatalf("get without recovery changed the pre-list launch or lost its unproven request: %+v", baseline)
			}
			if tc.deferSave {
				storefix.InjectWriteFailure(t, e.dbPath, storefix.WriteFailMissingDeadlineOverrun, b.InstanceID)
			}
			// Each List call's deferred missing-row saves, as "id: error", and how
			// many were the target's on a deadline (context.DeadlineExceeded: its
			// own 1 s ran out): the only deferral a fixture with no competing
			// writer allows (b.6uf).
			var deferred [2][]string
			var ownDeadline [2]int
			params := api.ListParams{Labels: []string{"list-liveness=target"}, State: tc.state, Limit: tc.limit}
			if tc.limit > 0 {
				params.TmuxSessionName = before.TmuxSessionName.(string)
			}
			selectedTarget := false
			for i := 0; i < 2; i++ {
				if i > 0 {
					// A save the previous List abandoned at its deadline may still
					// hold c's own store (e.st is a separate pool), and this List's
					// reads do not wait (docs/architecture.md).
					if err := api.WaitClientStoreForTest(c, b.InstanceID, 10*time.Second); err != nil {
						t.Fatalf("list %d: wait for the client's store: %v", i+1, err)
					}
				}
				api.SetCursorMissingDeferredForTest(c, func(id string, err error) {
					deferred[i] = append(deferred[i], id+": "+err.Error())
					if id == b.InstanceID && errors.Is(err, context.DeadlineExceeded) {
						ownDeadline[i]++
					}
				})
				selected, err := e.st.ListSpawns(store.ListFilters{State: tc.state, Labels: map[string]string{"list-liveness": "target"}, Limit: tc.limit, TmuxSessionName: params.TmuxSessionName,
					StoredDisplay: true, Settle: store.SettleRead{SettleMs: settleMax, NowMs: e.clock.Now().UnixMilli()}})
				if err != nil {
					t.Fatalf("list %d: stored selection: %v", i+1, err)
				}
				got, err := c.List(params)
				if err != nil {
					t.Fatalf("list %d: %v", i+1, err)
				}
				apitest.CheckLightList(t, []byte(jsonOf(t, got)))
				want := map[string]string{}
				wantRows := map[string]api.ListRow{}
				for _, row := range selected {
					state := row.ReportedState
					marker := &api.PromptMarker{Count: 0, OwnerIDs: []string{}}
					if row.InstanceID == b.InstanceID {
						selectedTarget = true
						if row.State != store.StateMissing {
							marker = &api.PromptMarker{Count: 1, OwnerIDs: []string{b.InstanceID}}
						}
						if tc.missing {
							state = store.StateMissing
						}
					}
					want[row.InstanceID] = state
					wantRows[row.InstanceID] = api.ListRow{InstanceID: row.InstanceID, ParentID: row.ParentID,
						State: state, Agent: row.Agent, FamilyState: row.FamilyState, Labels: row.Labels,
						StateChangedAt: time.UnixMilli(row.StateChangedMillis).UTC(), PromptMarker: marker}
				}
				states := make(map[string]string)
				for _, row := range got.Spawns {
					states[row.InstanceID] = row.State
					if expected := wantRows[row.InstanceID]; !reflect.DeepEqual(row, expected) {
						t.Errorf("list %d: Light Row = %+v; want %+v", i+1, row, expected)
					}
				}
				if !reflect.DeepEqual(states, want) || len(got.Spawns) != len(want) {
					t.Errorf("list %d: List states = %v (%d rows), want %v", i+1, states, len(got.Spawns), want)
				}
				// Drain only the abandoned operation; keep the injected failure and
				// all launch/process/request facts unchanged before the readback.
				if err := api.WaitClientStoreForTest(c, b.InstanceID, 10*time.Second); err != nil {
					t.Fatalf("list %d: wait before get: %v", i+1, err)
				}
				stored, err := e.st.GetSpawn(b.InstanceID)
				if err != nil {
					t.Fatal(err)
				}
				storedRequest, err := e.st.GetPermissionRequest(b.InstanceID, token)
				if err != nil {
					t.Fatal(err)
				}
				calls := len(e.pc.StartTimeCalls())
				full, err := api.Get(readOnly, view, b.InstanceID)
				if err != nil {
					t.Fatalf("list %d: get stored Cursor facts: %v", i+1, err)
				}
				if tc.missing && selectedTarget && (ownDeadline[i] == 0 || stored.State == store.StateMissing) {
					at := confAt(time.UnixMilli(stored.StateChangedMillis))
					record := "confirmed|" + at + "|process|" + at + "|-"
					if full.State != store.StateMissing || full.EndedAt == nil || conf(full.Confirmations.State) != record || full.SessionID != baseline.SessionID || full.TmuxSessionName != baseline.TmuxSessionName || len(full.PermissionRequests) != 0 || len(full.UnprovenRequests) != 0 {
						t.Errorf("list %d: get did not read List's saved Cursor loss: %+v; want missing with %s", i+1, full, record)
					}
					if !storedRequest.Closed() || storedRequest.Decision != "deny" || storedRequest.DecisionReason != store.DecisionReasonFindMissing || storedRequest.ProvenGone() || storedRequest.ProvenGoneHow != "" || !storedRequest.DeliveredAt.IsZero() {
						t.Errorf("list %d: Cursor administrative close became delivery/proof or lost closeout: %+v", i+1, storedRequest)
					}
				} else {
					expected := baseline
					if tc.name == "unknown unchanged" {
						note := "probe_eacces"
						expected.LivenessNote = &note
						// List's saved liveness note advances the row version (b.rho).
						expected.RowVersion = stored.RowVersion
						// The note uses the store's clock; read its saved instant before Get.
						stamp, err := time.Parse(time.DateTime, stored.LivenessUnverifiedSince)
						if err != nil {
							t.Errorf("list %d: List did not store the unknown gateway note timestamp: %q", i+1, stored.LivenessUnverifiedSince)
						} else {
							since := stamp.UTC().Format(time.RFC3339)
							expected.LivenessUnverifiedSince = &since
						}
					}
					if !reflect.DeepEqual(full, expected) {
						t.Errorf("list %d: get did not retain Cursor facts after deferred/unselected/alive/unknown List: state=%q (want %q), row_version=%d (want %d), liveness_note matches=%t, liveness_unverified_since matches=%t",
							i+1, full.State, expected.State, full.RowVersion, expected.RowVersion,
							reflect.DeepEqual(full.LivenessNote, expected.LivenessNote), reflect.DeepEqual(full.LivenessUnverifiedSince, expected.LivenessUnverifiedSince))
					}
				}
				if full.ProcessLiveness != store.ProcessUnknown || conf(full.Confirmations.ProcessLiveness) != unknownRecord(store.ReasonUnsupported) || conf(full.Confirmations.DisplayedState) != unknownRecord(store.ReasonUnsupported) {
					t.Errorf("list %d: get gave Cursor unsupported process/display evidence: %+v", i+1, full.Confirmations)
				}
				afterGet, err := e.st.GetSpawn(b.InstanceID)
				if err != nil {
					t.Fatal(err)
				}
				requestAfterGet, err := e.st.GetPermissionRequest(b.InstanceID, token)
				if err != nil {
					t.Fatal(err)
				}
				if len(e.pc.StartTimeCalls()) != calls || !reflect.DeepEqual(stored, afterGet) || !reflect.DeepEqual(storedRequest, requestAfterGet) {
					t.Errorf("list %d: get supplied its own Cursor check or write", i+1)
				}
			}
			after := e.columns(t, b.InstanceID)
			pr, err := e.st.GetPermissionRequest(b.InstanceID, token)
			if err != nil {
				t.Fatal(err)
			}
			if n := len(deferred[0]) + len(deferred[1]); !tc.missing && n != 0 {
				t.Errorf("alive/unknown List deferred a save; any deferral is wrong here: call 1 %q, call 2 %q", deferred[0], deferred[1])
			} else if n != ownDeadline[0]+ownDeadline[1] {
				t.Errorf("List deferred saves other than the missing target's on a deadline: call 1 %q, call 2 %q", deferred[0], deferred[1])
			}
			if tc.missing && selectedTarget {
				// The save is best effort: saved exactly once, or wholly unsaved
				// with both calls having deferred it on a deadline.
				rowSame, prSame := reflect.DeepEqual(before, after), reflect.DeepEqual(prBefore, pr)
				saved := after.State == store.StateMissing && after.RowVersion == before.RowVersion.(int64)+1 && !pr.AwaitsAnswer()
				deferredUnsaved := ownDeadline == [2]int{1, 1} && rowSame && prSame && pr.AwaitsAnswer()
				observed := fmt.Sprintf("state=%v version=%v (before %v) open=%v, unchanged row=%v request=%v, deferred call 1 %q, call 2 %q", after.State, after.RowVersion, before.RowVersion, pr.AwaitsAnswer(), rowSame, prSame, deferred[0], deferred[1])
				if tc.deferSave && !deferredUnsaved {
					t.Errorf("forced deferral: want the save deferred on a deadline on both List calls and row and request unchanged, got %s", observed)
				} else if !saved && !deferredUnsaved {
					t.Errorf("List did not atomically mark missing once and close request: %s", observed)
				}
			} else if tc.name == "unknown unchanged" {
				assertCursorRecoveryNote(t, before, after, "probe_eacces")
				if !pr.AwaitsAnswer() {
					t.Fatal("unknown List closed request")
				}
			} else if !reflect.DeepEqual(before, after) || !pr.AwaitsAnswer() {
				t.Error("unselected/alive List mutated launch or request")
			}
			if !reflect.DeepEqual(siblingBefore, e.columns(t, sibling)) || !reflect.DeepEqual(survivorBefore, e.columns(t, survivor)) {
				t.Error("List changed a live Cursor bystander or non-Cursor survivor")
			}
		})
	}
}

func TestCursorListLostGatewayErrorsAndValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                        string
		params                      api.ListParams
		wantErr                     error
		absentBinding, closeFailure bool
	}{
		{name: "absent binding", absentBinding: true},
		{name: "request close fails", closeFailure: true},
		{name: "negative limit before mutation", params: api.ListParams{Limit: -1}, wantErr: api.ErrInvalidFlags},
		{name: "invalid label before mutation", params: api.ListParams{Labels: []string{"invalid"}}, wantErr: api.ErrListInvalidLabel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, c, b, token := cursorReadLaunch(t)
			e.pc.Set(b.GatewayPID, procfix.Gone())
			if tc.absentBinding {
				cursorReadSQL(t, e.dbPath, "DELETE FROM cursor_runtimes WHERE bound_instance_id=?", b.InstanceID)
			}
			if tc.closeFailure {
				storefix.InjectWriteFailure(t, e.dbPath, storefix.WriteFailPermissionDecision, b.InstanceID)
			}
			before := e.columns(t, b.InstanceID)
			prBefore, err := e.st.GetPermissionRequest(b.InstanceID, token)
			if err != nil {
				t.Fatal(err)
			}
			params := tc.params
			params.TmuxSessionName = before.TmuxSessionName.(string)
			if tc.absentBinding {
				// Exact gateway loss is sufficient without a runtime registration.
				for i := 0; i < 2; i++ {
					got, err := c.List(params)
					if err != nil || len(got.Spawns) != 1 || got.Spawns[0].InstanceID != b.InstanceID || got.Spawns[0].State != store.StateMissing {
						t.Errorf("absent binding after exact gateway loss: rows=%+v err=%v; want missing", got.Spawns, err)
					}
				}
				after := e.columns(t, b.InstanceID)
				pr, err := e.st.GetPermissionRequest(b.InstanceID, token)
				if err != nil || after.State != store.StateMissing || after.RowVersion != before.RowVersion.(int64)+1 || !pr.Closed() || pr.ProvenGone() || pr.ProvenGoneHow != "" || pr.Decision != "deny" || !pr.DeliveredAt.IsZero() {
					t.Errorf("absent binding missing close not atomic/idempotent: before=%+v after=%+v request=%+v err=%v", before, after, pr, err)
				}
				return
			}
			got, err := c.List(params)
			if err == nil {
				t.Error("List reported success for known-dead unsafe launch")
			} else if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("List error = %v, want %v", err, tc.wantErr)
			}
			if got.Spawns == nil || len(got.Spawns) != 0 {
				t.Errorf("failed List rows = %+v, want non-nil empty slice", got.Spawns)
			}
			prAfter, err := e.st.GetPermissionRequest(b.InstanceID, token)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, e.columns(t, b.InstanceID)) || !reflect.DeepEqual(prBefore, prAfter) {
				t.Error("failed List partially mutated launch or request")
			}
			if tc.wantErr != nil && len(e.pc.StartTimeCalls()) != 0 {
				t.Error("invalid List params reached process reconciliation")
			}
		})
	}
}
