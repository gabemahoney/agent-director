package api_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/adminapi"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

const (
	exitOldNamespace = "pid:[4026535767]"
	exitNewNamespace = "pid:[4026536329]"
	exitRepairVerb   = "agent-director-admin forget-pid-namespace"
	exitRepairTitle  = "After a container or pod restart"
)

// TestAdviceFollow_HO13_ResumeAfterPIDNamespaceRepair: b.fcp, HO13's human
// pointer to forget-pid-namespace. Plain retries keep refusing without a
// write; the operator's documented repair makes the identical resume work.
func TestAdviceFollow_HO13_ResumeAfterPIDNamespaceRepair(t *testing.T) {
	// Serial: it replaces the process-wide API and admin pid namespace readers.
	if runtime.GOOS != "linux" {
		t.Skip("b.fcp: the operator repair requires Linux pid namespaces")
	}
	t.Cleanup(api.SetBusySendExitNamespaceForTest(func() (string, bool) { return exitNewNamespace, true }))
	issuer := lcHelper
	issuer.PIDNamespace = exitOldNamespace
	l := newLifecycleEnv(t, killRowSpec{State: store.StateWaiting, NoSession: true}, procfix.Gone(), issuer)
	l.endBySessionEnd(t, l.r.killRow)
	before := l.snapshot(t)
	issued, held := lcLookup(t, l.c, "lc-0"), l.held(t)
	params := api.ResumeParams{InstanceID: l.r.ID, Delivery: ptr("busy_send")}

	var first string
	for i := 0; i < 2; i++ {
		_, err := l.c.Resume(params)
		l.assertRefused(t, lcResume, err, "cannot be checked", before)
		if details := api.ErrDetails(err); details != nil {
			t.Errorf("resume err_details = %+v; want absent, including no cause", details)
		}
		if i == 0 {
			first = err.Error()
		} else if err.Error() != first {
			t.Errorf("plain retry changed the refusal: %q; want %q", err, first)
		}
	}

	// Keep the repair assertion ahead of the new wording assertions: the
	// phase-one stub must fail on the incident's persisted condition itself.
	scans := 0
	t.Cleanup(adminapi.SetPIDNamespaceReadersForTest(
		func() (string, bool) { return exitNewNamespace, true },
		func(_ context.Context, namespace string) (adminapi.PIDNamespaceScan, error) {
			scans++
			if namespace != exitOldNamespace {
				t.Errorf("scanned namespace = %q; want %q", namespace, exitOldNamespace)
			}
			return adminapi.PIDNamespaceScan{}, nil
		}))
	launch := currentLaunch(t, l.dbPath, l.r.ID)
	fence := storefix.ReadLaunchFence(t, l.st, launch.ID)
	result, err := adminapi.ForgetPIDNamespace(context.Background(), l.dbPath,
		adminapi.ForgetPIDNamespaceOptions{PIDNamespace: exitOldNamespace})
	if err != nil {
		t.Fatalf("operator repair: %v", err)
	}
	if result.MatchedRows != 1 || result.ClearedRows != 1 || scans != 1 {
		t.Errorf("operator repair = %+v, scans %d; want one helper matched, cleared and inventory checked", result, scans)
	}
	wantFence := fence
	wantFence.Processes = append([]store.BusySendLaunchProcess(nil), fence.Processes...)
	for i := range wantFence.Processes {
		if wantFence.Processes[i].PIDNamespace == exitOldNamespace {
			wantFence.Processes[i].PIDNamespace = ""
		}
	}
	if got := storefix.ReadLaunchFence(t, l.st, launch.ID); !reflect.DeepEqual(got, wantFence) {
		t.Errorf("after repair: %+v; want only the old namespace cleared: %+v", got, wantFence)
	}
	res, err := l.c.Resume(params)
	if err != nil || res.InstanceID != l.r.ID {
		t.Fatalf("same resume after the operator repair = %+v, %v; want accepted", res, err)
	}
	if got, err := l.st.GetSpawn(l.r.ID); err != nil || got.State != store.StatePending || got.SessionID != l.r.Spawn.SessionID {
		t.Errorf("repaired resume row = %+v, %v; want pending with the saved conversation", got, err)
	}
	if creates := len(l.rec.SocketCallsOf(tmux.CallCreate)); creates != 1 {
		t.Errorf("tmux creates = %d; want exactly one", creates)
	}
	l.assertRetired(t, lcResume, l.c, issued, held, before.facts.Binding)
	l.assertNoInput(t)

	for _, phrase := range []string{exitRepairVerb, apitest.OperatorActionsDoc, exitRepairTitle} {
		adviceAssertPhrase(t, fmt.Errorf("%s", first), phrase)
	}
	// Follow the pointer to its exact heading. The operator procedure is
	// human-only; the automated condition-clears step above uses its boundary.
	doc, err := os.ReadFile(filepath.Join("..", "..", apitest.OperatorActionsDoc))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(doc), "## "+exitRepairTitle+"\n")
	if !ok {
		t.Fatalf("%s has no heading %q", apitest.OperatorActionsDoc, exitRepairTitle)
	}
	section, _, _ = strings.Cut(section, "\n## ")
	for _, phrase := range []string{"snapshot-store", "forget-pid-namespace", "--pid-namespace", "--check-only", "resume"} {
		if !strings.Contains(section, phrase) {
			t.Errorf("operator procedure %q does not contain %q", exitRepairTitle, phrase)
		}
	}
}

// exitScopeView supplies historical route/identity facts to the existing
// lifecycle store seams. Every other operation uses the isolated real store.
type exitScopeView struct {
	*store.Store
	change func(*store.BusySendExitScope)
}

func (s exitScopeView) ReadBusySendExitScope(id string) (store.BusySendExitScope, error) {
	scope, err := s.Store.ReadBusySendExitScope(id)
	if err == nil && s.change != nil {
		s.change(&scope)
	}
	return scope, err
}

// TestBusySendExitRefusalNamespaceAdviceAndTrail pins b.fcp's sole advice
// exception and unchanged wire errors at all three lifecycle boundaries.
// Route/no-identity records also exercise the trail's null process metadata.
func TestBusySendExitRefusalNamespaceAdviceAndTrail(t *testing.T) {
	// Serial: it replaces the process-wide exit namespace reader.
	for _, tc := range []struct {
		name, recorded, reader string
		known                  bool
		process                procfix.Process
		change                 func(*store.BusySendExitScope)
		cause, description     string
		clears                 string
		noProcess, advice      bool
	}{
		{name: "other namespace", recorded: exitOldNamespace, reader: exitNewNamespace, known: true,
			process: procfix.Gone(), cause: "owned_process_unverifiable", advice: true},
		{name: "unknown reader", recorded: exitOldNamespace, process: procfix.Gone(), cause: "owned_process_unverifiable"},
		{name: "same namespace unreadable", recorded: exitNewNamespace, reader: exitNewNamespace, known: true,
			process: procfix.Unreadable(), cause: "owned_process_unverifiable"},
		{name: "unfenced route", reader: exitNewNamespace, known: true, process: procfix.Gone(),
			cause: "destination_unfenced", noProcess: true,
			description: "a hand-over of the agent's Launch is open on a route whose destination cannot be fenced",
			clears:      "once that hand-over has closed", change: func(scope *store.BusySendExitScope) {
				scope.Launches[0].Routes = []store.BusySendRouteKind{"unknown-route"}
			}},
		{name: "no agent identity", reader: exitNewNamespace, known: true, process: procfix.Gone(),
			cause: "owned_process_unverifiable", noProcess: true,
			description: "the agent's Launch records no agent process identity, so its exit cannot be checked",
			clears:      "once its agent's exit can be checked", change: func(scope *store.BusySendExitScope) {
				for i := range scope.Launches {
					scope.Launches[i].Processes = nil
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, verb := range []lcVerb{lcResume, lcReuse, lcDelete} {
				t.Run(verb.name, func(t *testing.T) {
					reads := 0
					t.Cleanup(api.SetBusySendExitNamespaceForTest(func() (string, bool) {
						reads++
						if reads > 1 {
							// Reporting must retain the judgement's captured
							// namespace, even if a later read differs.
							return "pid:[1]", true
						}
						return tc.reader, tc.known
					}))
					issuer := lcHelper
					issuer.PIDNamespace = tc.recorded
					l := newLifecycleEnv(t, killRowSpec{State: store.StateWaiting, NoSession: true}, tc.process, issuer)
					l.endBySessionEnd(t, l.r.killRow)
					before := l.snapshot(t)
					view := exitScopeView{Store: l.st, change: tc.change}
					var err error
					switch verb.name {
					case "resume":
						_, err = l.resumeWith(view, l.r.ID)
					case "reuse":
						_, err = api.SpawnWithReuseStore(l.c, view, reuseParams(t, reuseRow{resumeRow: l.r}, reuseRequest{}))
					case "delete":
						res, callErr := api.DeleteRowsWith(view, l.pc, []string{l.r.ID})
						if callErr != nil {
							t.Fatal(callErr)
						}
						if want := map[string]string{l.r.ID: "ErrSpawnNotDeletable"}; !reflect.DeepEqual(res.Results, want) {
							t.Errorf("delete = %+v; want %+v", res.Results, want)
						}
					}
					if verb.name != "delete" {
						assertOneName(t, err, verb.refusal)
						if details := api.ErrDetails(err); details != nil {
							t.Errorf("err_details = %+v; want absent", details)
						}
						desc := tc.description
						if desc == "" {
							desc = fmt.Sprintf("an owned helper process (pid %d) of the agent's Launch cannot be checked", lcHelper.PID)
						}
						if tc.advice {
							for _, phrase := range []string{desc, exitRepairVerb, apitest.OperatorActionsDoc, exitRepairTitle} {
								adviceAssertPhrase(t, err, phrase)
							}
						} else {
							clears := tc.clears
							if clears == "" {
								clears = "once that process can be checked gone"
							}
							want := fmt.Sprintf("ErrSpawnNotResumable: spawn %s: %s, so the earlier Launch cannot be shown unable to deliver; nothing was written and nothing was launched; retry resume %s; for Claude, state delivery as busy_send or typed on the call or in the recorded Template", l.r.ID, desc, clears)
							if verb.name == "reuse" {
								want = fmt.Sprintf("ErrInstanceIdCollision: spawn of instance %s: %s, so its earlier Launch cannot be shown unable to deliver and nothing was changed; spawn again %s; for Claude, state delivery as busy_send or typed in the Template or on the call", l.r.ID, desc, clears)
							}
							if err.Error() != want {
								t.Errorf("unchanged refusal = %q; want %q", err, want)
							}
						}
						// Run the shared forbidden-description scan on the real
						// advice too. Its exception must leave the global ban in place.
						apitest.AssertDescription(t, err.Error(), apitest.DescCase{Name: tc.name + " " + verb.name})
						if tc.advice && !apitest.OperatorActionNames.MatchString(err.Error()) {
							t.Error("global operator-action pattern no longer catches the admin binary")
						}
					}
					if after := l.snapshot(t); !reflect.DeepEqual(after, before) {
						t.Error("exit refusal changed the store or created a session")
					}
					trailVerb := verb.name
					if trailVerb == "reuse" {
						trailVerb = "spawn"
					}
					var role, pid, recorded, reader any
					if !tc.noProcess {
						role, pid = "helper", float64(lcHelper.PID)
						recorded = tc.recorded
						if tc.known {
							reader = tc.reader
						}
					}
					assertExitRefusedTrail(t, l.r.ID, trailVerb, tc.cause, role, pid, recorded, reader)
				})
			}
		})
	}
}
