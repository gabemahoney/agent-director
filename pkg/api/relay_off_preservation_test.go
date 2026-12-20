package api_test

// b.5to, SR-9.1: observational records must not acquire permission_requests'
// authority or change existing verbs and state reads.

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// Both variants make the ordinary state write; only recorded adds the real
// production record, attributed to a subagent so it outlives the main Stop.
func offPermission(t *testing.T, s *store.Store, path, id string, recorded bool) {
	t.Helper()
	err := storefix.WithSeedPane(path, id, func(gate store.HookGate) error {
		gate.Event = "PermissionRequest"
		var applied store.HookApplied
		var err error
		if recorded {
			_, applied, err = s.ApplyRelayOffPermission(id, gate, store.RelayOffPrompt{
				ToolName: "Bash", ToolInput: `{"command":"ls"}`, AgentID: paSubagentID,
			}, "", false)
		} else {
			_, applied, err = s.ApplyHookTransitionResult(id, gate, store.StateCheckPermission, false, gate.Event, "", false)
		}
		if err == nil && !applied.Applied {
			return fmt.Errorf("permission write not applied: %+v", applied)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := 0
	if recorded {
		want = 1
	}
	assertOffRecords(t, path, id, want)
}

// Observe absence explicitly: dropping the insert must fail the behavioral
// count assertion, not a query against a table that was never created.
func assertOffRecords(t *testing.T, path, id string, want int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var exists, got int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='relay_off_prompts'`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists != 0 {
		if err := db.QueryRow(`SELECT count(*) FROM relay_off_prompts WHERE instance_id=?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
	}
	if got != want {
		t.Fatalf("relay-off records = %d; want %d", got, want)
	}
}

// Task B may change prompt projections; compare only the existing fields.
func offLegacyRead(t *testing.T, row api.SpawnRow) string {
	t.Helper()
	return jsonOf(t, map[string]any{"state": row.State, "displayed_state": row.DisplayedState,
		"family_state": row.FamilyState, "permission_requests": row.PermissionRequests, "unproven_requests": row.UnprovenRequests})
}

func TestRelayOffPreservesReads(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{store.AgentClaude, store.AgentCodex} {
		t.Run(agent, func(t *testing.T) {
			observe := func(recorded bool) []string {
				e := newPaneEnv(t, paneSpec{agent: agent, state: store.StateWaiting})
				child := e.addRow(t, agent, apitest.TestSocket, "%1001", apitest.TestPanePID+10)
				storefix.ApplyAgentHook(t, e.s, child, "SessionStart", "off-child", storefix.HookAgent(agent))
				if err := apitest.SeedParentChild(e.dbPath, e.id, child); err != nil {
					t.Fatal(err)
				}
				c := e.client(t, apitest.ConfigKeys{StateSettleMs: 5000})
				e.s.SetSettleMs(5000)
				offPermission(t, e.s, e.dbPath, child, recorded)
				var observations []string
				for _, stopped := range []bool{false, true} {
					if stopped {
						if a := storefix.ApplyAgentHook(t, e.s, child, "Stop", "", storefix.HookAgent(agent)); !a.Applied {
							t.Fatalf("Stop not applied: %+v", a)
						}
					}
					row, err := e.s.GetSpawn(child)
					if err != nil {
						t.Fatal(err)
					}
					for _, elapsed := range []time.Duration{time.Millisecond, 6 * time.Second} {
						e.now = time.UnixMilli(row.StateChangedMillis).Add(elapsed)
						many, err := c.GetMany([]string{e.id, child})
						if err != nil || len(many.Spawns) != 2 || len(many.NotFound) != 0 {
							t.Fatalf("get-many: %+v, %v", many, err)
						}
						for i, id := range []string{e.id, child} {
							got, err := c.Get(id)
							if err != nil {
								t.Fatal(err)
							}
							legacy := offLegacyRead(t, got)
							if offLegacyRead(t, many.Spawns[i]) != legacy {
								t.Fatal("get-many changed legacy get fields")
							}
							status, err := c.Status(id)
							if err != nil || status.State != got.State || status.DisplayedState != got.DisplayedState || status.FamilyState != got.FamilyState {
								t.Fatalf("status changed legacy fields: %+v, %v; get %s", status, err, legacy)
							}
							if got.PermissionRequests == nil || len(got.PermissionRequests) != 0 || got.UnprovenRequests == nil || len(got.UnprovenRequests) != 0 {
								t.Fatalf("off record became a permission request: %s", legacy)
							}
							observations = append(observations, legacy)
						}
						for _, state := range []string{store.StateWaiting, store.StateCheckPermission} {
							listed, err := c.List(api.ListParams{State: []string{state}})
							if err != nil {
								t.Fatal(err)
							}
							members := map[string]string{}
							for _, r := range listed.Spawns {
								name := "child"
								if r.InstanceID == e.id {
									name = "parent"
								}
								// Same-phase get/get-many offLegacyRead and the explicit
								// non-nil empty-array check above cover PermissionRequests.
								members[name] = jsonOf(t, []any{r.State, r.DisplayedState, r.FamilyState})
							}
							observations = append(observations, jsonOf(t, members))
						}
					}
				}
				want := 0
				if recorded {
					want = 1
				}
				assertOffRecords(t, e.dbPath, child, want)
				return observations
			}
			baseline := observe(false)
			observations := observe(true)
			t.Run("records=true", func(t *testing.T) {
				if !reflect.DeepEqual(observations, baseline) {
					t.Fatalf("record changed legacy reads/settling/filters:\n%v\nwant no-record baseline:\n%v", observations, baseline)
				}
			})
		})
	}
}

func TestRelayOffPreservesNativeInput(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"allowed", "unready", "owned"} {
		for _, recorded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/records=%t", mode, recorded), func(t *testing.T) {
				e := newNativeSubmissionEnv(t)
				r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
				offPermission(t, e.st, e.dbPath, r.ID, recorded)
				apitest.ApplyAgentHook(t, e.dbPath, r.ID, "Stop", "", apitest.HookAgent(store.AgentCodex))
				if mode == "unready" {
					e.b.ready = func() (bool, error) { return false, nil }
				}
				if mode == "owned" {
					e.b.locked = true
				}
				res, err := e.send(api.SendKeysParams{InstanceID: r.ID, Text: "next", DeliveryRequestID: "off-next"})
				if mode == "allowed" {
					if err != nil || res.Outcome != "submitted" || res.RequestID != "off-next" || res.RecordID != "new-user-record" || res.RecordSHA256 != "record-hash" {
						t.Fatalf("off record changed allowed native send: %+v, %v", res, err)
					}
					assertOrdinaryWrites(t, e.killEnv, r, "next")
				} else {
					assertDeliveryError(t, err, "not_started", 0, false)
					e.assertNothingSent(t)
					if e.b.current != nil {
						t.Fatal("refused input acquired an attempt")
					}
				}
			})
		}
	}
}

func TestRelayOffPreservesPause(t *testing.T) {
	t.Parallel()
	for _, onlyIfWaiting := range []bool{false, true} {
		for _, recorded := range []bool{false, true} {
			t.Run(fmt.Sprintf("conditional=%t/records=%t", onlyIfWaiting, recorded), func(t *testing.T) {
				e := newNativeSubmissionEnv(t)
				e.rowAgent = store.AgentCodex
				r := e.seedRow(t, codexSpec(store.StateWaiting, agentAlive, false))
				offPermission(t, e.st, e.dbPath, r.ID, recorded)
				apitest.ApplyAgentHook(t, e.dbPath, r.ID, "Stop", "", apitest.HookAgent(store.AgentCodex))
				if !onlyIfWaiting {
					e.endAfterEnter(t, r)
				}
				res, err := api.Pause(context.Background(), e.store, e.rec, api.PauseEnv{Input: e.b, Relay: e.env.Relay},
					pauseTimeoutSeconds, api.PauseParams{InstanceID: r.ID, OnlyIfWaiting: onlyIfWaiting})
				if onlyIfWaiting {
					assertOneName(t, err, "ErrSpawnNotPausable")
					assertNoInputPath(t, e)
				} else {
					if err != nil || res != (api.PauseResult{}) {
						t.Fatalf("off record changed allowed pause: %+v, %v", res, err)
					}
					e.assertExitDelivered(t, r.Socket, r.Spawn.Identity.PaneID)
					pauAssertState(t, e.killEnv, r.ID, store.StateEnded)
				}
			})
		}
	}
}

func TestRelayOffPreservesCoveredSend(t *testing.T) {
	t.Parallel()
	for _, stopped := range []bool{false, true} {
		for _, recorded := range []bool{false, true} {
			t.Run(fmt.Sprintf("stopped=%t/records=%t", stopped, recorded), func(t *testing.T) {
				e := newNativeSubmissionEnv(t)
				r := e.seedRow(t, killRowSpec{})
				seedBusyCovered(t, e.killEnv, r.ID)
				busyWake(t, e.killEnv, r.ID)
				offPermission(t, e.st, e.dbPath, r.ID, recorded)
				if stopped {
					apitest.ApplyAgentHook(t, e.dbPath, r.ID, "Stop", "")
				}
				before := e.columns(t, r.ID)
				res := coveredSend(t, e, api.SendKeysParams{InstanceID: r.ID, Text: "next"})
				reason := "dialog"
				if stopped {
					reason = "readiness_unknown"
				}
				if res.Wait == nil || !reflect.DeepEqual(res, busyHeld(r.ID, "", "", reason, res.Wait.Since)) {
					t.Fatalf("off record changed covered Result: %+v; want Held %s", res, reason)
				}
				facts := busyFacts(t, e.dbPath, r.ID)
				if len(facts.Messages) != 1 || facts.Messages[0].Place != "held" || string(facts.Messages[0].Text) != "next" {
					t.Fatalf("covered admission = %+v; want exactly one Held Message", facts.Messages)
				}
				e.assertRowUnchanged(t, r.ID, before)
				assertNoInputPath(t, e)
			})
		}
	}
}

func TestRelayOffPreservesPermissionAuthority(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{store.AgentClaude, store.AgentCodex} {
		for _, genuine := range []bool{false, true} {
			for _, recorded := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/genuine=%t/records=%t", agent, genuine, recorded), func(t *testing.T) {
					e := newKillEnv(t)
					r := e.seedRow(t, killRowSpec{SessionID: "session", Opts: agentRowOpts(agent)})
					p := &paEnv{killEnv: e, r: r, now: e.clock.Now(), self: paSender, sks: e.store, agent: agent, agentID: paSubagentID}
					p.setPane("request pane\n")
					tok := storefix.TestRequestTokenA
					if genuine {
						p.seedRequest(t, tok, paToolUseID, relayEnvHook)
						p.paGoneLongAgo(t, tok)
					}
					before, err := e.st.PermissionRequestsForSpawn(r.ID)
					if err != nil {
						t.Fatal(err)
					}
					offPermission(t, e.st, e.dbPath, r.ID, recorded)
					// Main proof cannot retire a subagent's off record or genuine request.
					if err := storefix.WithSeedPane(e.dbPath, r.ID, func(gate store.HookGate) error {
						_, err := e.st.ProveRelayOffPromptsGone(r.ID, gate, store.RequestProof{How: store.ProvenGoneTurnEnd, RecordedBefore: p.now.AddDate(10, 0, 0)})
						return err
					}); err != nil {
						t.Fatal(err)
					}
					if after, err := e.st.PermissionRequestsForSpawn(r.ID); err != nil || !reflect.DeepEqual(after, before) {
						t.Fatalf("off record/proof changed genuine requests: %+v, %v; want %+v", after, err, before)
					}
					decided, err := api.Decide(e.st, p.view(), api.DecideParams{InstanceID: r.ID, RequestToken: tok, Decision: "allow"})
					assertOneName(t, err, "ErrRelayModeOff")
					if !reflect.DeepEqual(decided, api.DecideResult{}) {
						t.Fatalf("off record granted decision authority: %+v", decided)
					}
					got, err := api.GetPermission(e.reads(), p.view(), api.GetPermissionParams{RequestToken: tok})
					if !genuine {
						assertOneName(t, err, "ErrPermissionRequestNotFound")
						if !reflect.DeepEqual(got, api.GetPermissionResult{}) {
							t.Fatalf("off record supplied a token: %+v", got)
						}
					} else if err != nil || got.RequestToken != tok || got.RequestID != before[0].RequestID || got.ToolName != before[0].ToolName || got.ToolInput != before[0].ToolInput || got.Delivery != api.DeliveryFallenBack || got.Decision != nil {
						t.Fatalf("genuine request changed: %+v, %v", got, err)
					}
					if genuine {
						// GetPermission records the same existing process fallback in
						// both variants; record/proof alone changed nothing above.
						before[0].FallbackAt = before[0].HookGoneAt
						before[0].FallbackBasis = "process"
					}
					if after, err := e.st.PermissionRequestsForSpawn(r.ID); err != nil || !reflect.DeepEqual(after, before) {
						t.Fatalf("request read changed more than fallback evidence: %+v, %v; want %+v", after, err, before)
					}
					answer, err := p.recordPaneAnswer(p.outside(tok, "unknown"))
					if !genuine {
						assertOneName(t, err, "ErrPermissionRequestNotFound")
						if !reflect.DeepEqual(answer, api.RecordPaneAnswerResult{}) {
							t.Fatalf("off record granted pane-answer authority: %+v", answer)
						}
					} else {
						want := api.RecordPaneAnswerResult{RequestToken: tok, PaneAnswer: "outside", PaneAs: "unknown", DecisionReason: "pane_outside"}
						if err != nil || !reflect.DeepEqual(answer, want) {
							t.Fatalf("genuine pane answer = %+v, %v; want %+v", answer, err, want)
						}
					}
					e.assertNothingSent(t)
				})
			}
		}
	}
}

func TestRelayOffPreservesRelayGuards(t *testing.T) {
	t.Parallel()
	// Off-mode hooks can leave records on a stored relay-on row too. The
	// real relay request, not that observational record, owns each guard.
	for _, mode := range []string{"relay", "fallback", "dialog"} {
		for _, recorded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/records=%t", mode, recorded), func(t *testing.T) {
				p := newCodexSubagentPAEnv(t)
				offPermission(t, p.st, p.dbPath, p.r.ID, recorded)
				want := "ErrRelayFallenBack"
				if mode == "relay" {
					r7HookAlive(t, p)
					want = "ErrSendKeysWhileRelayed"
				} else if mode == "dialog" {
					r7Acked(t, p)
					want = "ErrDialogMaybeOpen"
				}
				p.mainAgentStop(t)
				send := p.sendKeysRun(p.plain("next"))
				pause := p.pauseRun(t, false)
				assertOneName(t, send.err, want)
				assertOneName(t, pause.err, want)
				if !reflect.DeepEqual(api.ErrDetails(send.err), api.ErrDetails(pause.err)) {
					t.Fatalf("pause changed relay guard details: %+v; send %+v", api.ErrDetails(pause.err), api.ErrDetails(send.err))
				}
				p.assertNothingSent(t)
			})
		}
	}
}

func TestRelayOffDeleteAndExpireCascade(t *testing.T) {
	// Serial: assertExpired reads every expire trail event since its mark.
	for _, operation := range []string{"delete", "expire", "changed"} {
		t.Run(operation, func(t *testing.T) {
			e := newKillEnv(t)
			r := e.seedFinished(t, time.Hour, agentGone)
			other := e.seedFinished(t, time.Minute, agentGone)
			for _, row := range []killRow{r, other} {
				before := e.columns(t, row.ID)
				offPermission(t, e.st, e.dbPath, row.ID, true)
				// Represent a pre-feature terminal writer retaining the record.
				// Today's terminal write would make this cascade check vacuous.
				db, err := sql.Open("sqlite", e.dbPath)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.Exec(`UPDATE spawns SET state=?, ended_at=?, settled_state=?, state_changed_ms=0 WHERE instance_id=?`,
					before.State, before.EndedAt, before.State, row.ID)
				db.Close()
				if err != nil {
					t.Fatal(err)
				}
				assertOffRecords(t, e.dbPath, row.ID, 1)
			}
			if operation == "delete" {
				got, err := api.DeleteRowsWith(e.st, e.pc, []string{r.ID})
				if err != nil || !reflect.DeepEqual(got.Results, map[string]string{r.ID: "ok"}) {
					t.Fatalf("delete = %+v, %v", got, err)
				}
			} else {
				w := e.expireStore()
				want := ""
				if operation == "changed" {
					want = "changed_since_examined"
					w.beforeDelete(r.ID, func() { expireAgentHook("Notification")(t, e, r) })
				}
				mark := trailMark(t)
				got, logs, err := e.expireWith(w, olderThan(30*time.Minute))
				if err != nil || len(logs.lines) != 0 {
					t.Fatalf("expire = %+v, %v, %v", got, err, logs.lines)
				}
				assertExpired(t, got, mark, map[string]string{r.ID: want})
			}
			if operation == "changed" {
				if _, err := e.st.GetSpawn(r.ID); err != nil {
					t.Fatalf("guarded expiry lost its row: %v", err)
				}
				assertOffRecords(t, e.dbPath, r.ID, 1)
			} else {
				assertRowGone(t, e, r.ID)
				assertOffRecords(t, e.dbPath, r.ID, 0)
			}
			assertOffRecords(t, e.dbPath, other.ID, 1)
		})
	}
}
