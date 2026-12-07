package hook_test

// b.iyw: each end effect must reject a positively superseded Claude prompt.
// Keep the effects independent so an early state assertion cannot hide a
// permission proof, steer admission, subagent write or filesystem wake.

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

const (
	latePromptA = "11111111-1111-4111-8111-111111111111"
	latePromptB = "22222222-2222-4222-8222-222222222222"
	latePromptC = "33333333-3333-4333-8333-333333333333"
)

var lateEndFixtures = []struct{ event, fixture string }{
	{"Stop", "stop.json"},
	{"StopFailure", "stop-failure-prompt-id.json"},
	{"Notification", "notification-idle-prompt-id.json"},
}

// Keep ownership of this round's fixture additions in this new file. The
// existing fixture inventory also validates these variants in the full suite.
func init() {
	payloadFixtures = append(payloadFixtures, []struct {
		agent, file, event, field, value, agentID string
	}{
		{"claude", "stop-failure-prompt-id.json", "StopFailure", "prompt_id", latePromptA, ""},
		{"claude", "notification-idle-prompt-id.json", "Notification", "prompt_id", latePromptA, ""},
	}...)
}

type lateEndCase struct {
	name    string
	starts  []string
	prompt  any // nil removes the optional field, as the existing fixtures do
	applies bool
}

var lateEndCases = []lateEndCase{
	{"late_A_during_B", []string{latePromptA, latePromptB}, latePromptA, false},
	{"late_A_during_C", []string{latePromptA, latePromptB, latePromptC}, latePromptA, false},
	{"current_B", []string{latePromptA, latePromptB}, latePromptB, true},
	{"missing_ID", []string{latePromptA, latePromptB}, nil, true},
	{"invalid_ID", []string{latePromptA, latePromptB}, "not-a-uuid", true},
	{"non_string_ID", []string{latePromptA, latePromptB}, 42, true},
	// A's end and B's start were lost. Inequality alone is not ordering.
	{"lost_B_start", []string{latePromptA}, latePromptB, true},
}

func lateStart(t *testing.T, e *wakeEnv, prompt string) {
	t.Helper()
	e.fire(t, e.payload(t, "user-prompt-submit.json", map[string]any{"prompt_id": prompt}))
}

func lateEnv(t *testing.T, tc lateEndCase, opts ...apitest.SpawnOption) *wakeEnv {
	t.Helper()
	e := newWakeEnv(t, store.StateWaiting, opts...)
	for _, prompt := range tc.starts {
		lateStart(t, e, prompt)
	}
	e.tick(0)
	if row := mustGetSpawn(t, e.st, e.id); row.State != store.StateWorking || row.TurnStarts != int64(len(tc.starts)) {
		t.Fatalf("starts did not establish the running turn: state %s, starts %d", row.State, row.TurnStarts)
	}
	return e
}

func TestClaudeLateEndState(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, tc := range lateEndCases {
			t.Run(end.event+"/"+tc.name, func(t *testing.T) {
				e := lateEnv(t, tc)
				before := mustGetSpawn(t, e.st, e.id)
				e.fire(t, e.payload(t, end.fixture, map[string]any{"prompt_id": tc.prompt}))
				after := mustGetSpawn(t, e.st, e.id)
				if tc.applies {
					if after.State != store.StateWaiting || after.RowVersion <= before.RowVersion {
						t.Errorf("eligible end: state %s, version %d; want waiting and version > %d", after.State, after.RowVersion, before.RowVersion)
					}
					return
				}
				assertLateStateUnchanged(t, before, after)
			})
		}
	}
}

func assertLateStateUnchanged(t *testing.T, before, after store.Spawn) {
	t.Helper()
	if after.State != before.State {
		t.Errorf("stale end changed state %s -> %s", before.State, after.State)
	}
	if after.RowVersion != before.RowVersion {
		t.Errorf("stale end changed row version %d -> %d", before.RowVersion, after.RowVersion)
	}
	if after.IdleSince != before.IdleSince {
		t.Errorf("stale end changed idle_since %q -> %q", before.IdleSince, after.IdleSince)
	}
	if got, want := after.StateConfirmation(store.SettleRead{}), before.StateConfirmation(store.SettleRead{}); !reflect.DeepEqual(got, want) {
		t.Errorf("stale end changed confirmation: got %+v; want %+v", got, want)
	}
}

// TestClaudeLateEndState covers Notification's working -> waiting attempt;
// these cover unheld check_permission -> waiting and the idle soft refresh.
func TestClaudeLateEndNotificationBranches(t *testing.T) {
	for _, branch := range []string{"unheld_permission", "idle_soft_refresh"} {
		t.Run(branch, func(t *testing.T) {
			e := lateEnv(t, lateEndCases[0], apitest.WithRelayMode("on"))
			switch branch {
			case "unheld_permission":
				storefix.ApplyAgentHook(t, e.st, e.id, "PermissionRequest", wakeSession)
			case "idle_soft_refresh":
				storefix.ApplyAgentHook(t, e.st, e.id, "Stop", wakeSession)
			}
			before := mustGetSpawn(t, e.st, e.id)
			e.fire(t, e.payload(t, "notification-idle-prompt-id.json", map[string]any{"prompt_id": latePromptA}))
			assertLateStateUnchanged(t, before, mustGetSpawn(t, e.st, e.id))
		})
	}
}

func TestClaudeLateEndPermissionProof(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, tc := range lateEndCases {
			t.Run(end.event+"/"+tc.name, func(t *testing.T) {
				e := lateEnv(t, tc, apitest.WithRelayMode("on"))
				storefix.SeedRelayRequest(t, e.st, e.id, store.RelayRequest{
					RequestToken: storefix.TestRequestTokenA, ToolName: "Bash", ToolInput: `{}`,
					Hook: relayHookSelf, SettledAt: e.now().Add(-time.Second),
				})
				request := onlyRequest(t, e.st, e.id)
				if _, err := e.st.RecordPermissionFallbacks(e.now().Add(time.Second), store.DefaultLockWait,
					[]store.FallbackObservation{{RequestID: request.RequestID, ProcessGone: true}}); err != nil {
					t.Fatal(err)
				}
				request = onlyRequest(t, e.st, e.id)
				if request.ProvenGone() || request.Decision != "" || request.FallbackAt.IsZero() || request.HookGoneAt.IsZero() {
					t.Fatalf("want an open, undecided, fallen-back request: %+v", request)
				}
				// Store creation uses SQLite's wall clock. Move the injected hook
				// entry beyond its second instead of sleeping past the proof cut.
				entry := request.CreatedAt.Add(2 * time.Second)
				e.now = func() time.Time { return entry }
				before := mustGetSpawn(t, e.st, e.id)
				lateRelayEnd(t, e, end.fixture, map[string]any{"prompt_id": tc.prompt})
				after := onlyRequest(t, e.st, e.id)
				if after.ProvenGone() != tc.applies {
					t.Errorf("turn_end proof = %v (%s); want %v", after.ProvenGone(), after.ProvenGoneHow, tc.applies)
				}
				if tc.applies && after.ProvenGoneHow != store.ProvenGoneTurnEnd {
					t.Errorf("proof source = %q; want turn_end", after.ProvenGoneHow)
				}
				if !tc.applies {
					assertLateStateUnchanged(t, before, mustGetSpawn(t, e.st, e.id))
				}
			})
		}
	}
}

// b.5to/b.iyw merge: relay-off proof must use the same current-turn fence as
// relay-on proof. Store tests separately interleave sampling and deletion.
func TestClaudeLateEndRelayOffProof(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, mode := range []string{"stale", "current"} {
			t.Run(end.event+"/"+mode, func(t *testing.T) {
				e := lateEnv(t, lateEndCases[0], apitest.WithRelayMode("off"))
				e.fire(t, e.payload(t, "permission-request.json", nil))
				records := readOffPrompts(t, e.db, e.id)
				if len(records) != 1 {
					t.Fatalf("relay-off records = %+v; want one", records)
				}
				entry := records[0].Created.Add(2 * time.Second)
				e.now = func() time.Time { return entry }
				prompt := latePromptB
				if mode == "stale" {
					prompt = latePromptA
				}
				e.fire(t, e.payload(t, end.fixture, map[string]any{"prompt_id": prompt}))
				if mode == "current" {
					assertOffPrompts(t, e.db, e.id, nil)
				} else {
					assertOffPrompts(t, e.db, e.id, records)
				}
			})
		}
	}
}

func lateRelayEnd(t *testing.T, e *wakeEnv, fixture string, fields map[string]any) {
	t.Helper()
	hc := hookConfig(envHook(e.id, "on"), e.parent)
	hc.Now, hc.Start = e.now, e.now()
	hc.RelayHookGone = func(store.PermissionRow) bool { return false }
	ssgHandleWith(t, e.st, hc, string(e.payload(t, fixture, fields)), newSilentLogger())
}

func TestClaudeLateEndWake(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, tc := range lateEndCases {
			t.Run(end.event+"/"+tc.name, func(t *testing.T) {
				e := lateEnv(t, tc)
				e.admit(t, "held", "must wait for the current turn")
				before := e.observe(t)
				if before.HeldCount != 1 || before.AwaitingTurnStart != 0 {
					t.Fatalf("wake setup = %+v; want Held 1, Awaiting 0", before)
				}
				touched := e.wakeMtime(t)
				e.fire(t, e.payload(t, end.fixture, map[string]any{"prompt_id": tc.prompt}))
				if got := touched(); got != tc.applies {
					t.Errorf("wake touched = %v; want %v", got, tc.applies)
				}
				if after := e.observe(t); after.HeldCount != 1 || after.AwaitingTurnStart != 0 {
					t.Errorf("end changed message custody: %+v", after)
				}
			})
		}
	}
}

func TestClaudeLateEndSteerEvidence(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, tc := range lateEndCases {
			t.Run(end.event+"/"+tc.name, func(t *testing.T) {
				e := lateEnv(t, tc)
				e.admitAs(t, "steer", strings.Repeat("a", 5000), store.BusySendSteerTurn, true)
				if e.steer(t) == "" {
					t.Fatal("setup wrote no steer")
				}
				e.tick(time.Second)
				if got := e.observe(t).AwaitingTurnStart; got != 1 {
					t.Fatalf("before end: awaiting %d; want 1", got)
				}
				e.fire(t, e.payload(t, end.fixture, map[string]any{"prompt_id": tc.prompt}))
				want := int64(1)
				if tc.applies && end.event != "Notification" {
					want = 0
				}
				if got := e.observe(t).AwaitingTurnStart; got != want {
					t.Errorf("steer awaiting = %d; want %d (Notification never admits steers)", got, want)
				}
			})
		}
	}
}

func TestClaudeLateEndSubagents(t *testing.T) {
	for _, end := range lateEndFixtures {
		for _, tc := range lateEndCases {
			t.Run(end.event+"/"+tc.name, func(t *testing.T) {
				e := lateEnv(t, tc)
				old := e.now().Add(-3 * time.Second).UnixMilli()
				if err := apitest.SeedSubagentLaunch(e.db, e.id, "toolu-current", apitest.WithClaimableOpenedAt(old)); err != nil {
					t.Fatal(err)
				}
				for _, id := range []string{"aconfirm-current", "aabsent-current"} {
					if err := apitest.SeedSubagent(e.db, e.id, id, apitest.WithSubagentConfirmed(false),
						apitest.WithSubagentRunMode("background"), apitest.WithSubagentOpenedAt(old)); err != nil {
						t.Fatal(err)
					}
				}
				before := readGateSubagents(t, e.db, e.id)
				e.fire(t, e.payload(t, end.fixture, map[string]any{
					"prompt_id":        tc.prompt,
					"background_tasks": []any{taskEntry("aconfirm-current", "Explore", nil), taskEntry("astale-only", "Explore", nil)},
				}))
				if !tc.applies || end.event == "Notification" {
					assertGateSubagentsUnchanged(t, e.db, e.id, before)
					return
				}
				after := readGateSubagents(t, e.db, e.id)
				if len(after.Launches) != 0 || len(after.Entries) != 3 {
					t.Errorf("eligible end: launches %d, entries %d; want 0, 3", len(after.Launches), len(after.Entries))
				}
				for _, entry := range after.Entries {
					if entry.SubagentID == "aabsent-current" {
						if entry.State != "lost" || entry.CloseReason != "absent_from_snapshot" {
							t.Errorf("unlisted entry not closed: %+v", entry)
						}
					} else if entry.Confirmed != int64(1) || entry.State != "running" {
						t.Errorf("listed entry not confirmed/running: %+v", entry)
					}
				}
			})
		}
	}
}

// Child events keep today's state behavior and never gain main-turn effects
// merely because their prompt_id happens to name an older prompt. Child Stop
// currently writes waiting; StopFailure and Notification only soft-refresh.
func TestClaudeLateEndChildControls(t *testing.T) {
	for _, end := range lateEndFixtures {
		t.Run(end.event, func(t *testing.T) {
			e := lateEnv(t, lateEndCases[0], apitest.WithRelayMode("on"))
			e.admitAs(t, "steer", "child must not admit this", store.BusySendSteerTurn, true)
			if e.steer(t) == "" {
				t.Fatal("setup wrote no steer")
			}
			e.admit(t, "held", "child must not wake this")
			storefix.SeedRelayRequest(t, e.st, e.id, store.RelayRequest{
				RequestToken: storefix.TestRequestTokenA, ToolName: "Bash", ToolInput: `{}`,
				Hook: relayHookSelf, SettledAt: e.now().Add(-time.Second),
			})
			request := onlyRequest(t, e.st, e.id)
			entry := request.CreatedAt.Add(2 * time.Second)
			e.now = func() time.Time { return entry }
			before := mustGetSpawn(t, e.st, e.id)
			touched := e.wakeMtime(t)
			lateRelayEnd(t, e, end.fixture, map[string]any{"prompt_id": latePromptA, "agent_id": "ahelper-fork"})
			wantState := before.State
			if end.event == "Stop" {
				wantState = store.StateWaiting
			}
			if after := mustGetSpawn(t, e.st, e.id); after.State != wantState {
				t.Errorf("child state = %s; want existing behavior %s", after.State, wantState)
			}
			if onlyRequest(t, e.st, e.id).ProvenGone() || touched() || e.observe(t).AwaitingTurnStart != 1 {
				t.Error("child supplied parent proof, wake, or steer admission")
			}
		})
	}
}
