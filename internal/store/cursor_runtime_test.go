package store_test

import (
	"context"
	"database/sql"
	"errors"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"reflect"
	"testing"
	"time"
)

// b.o7x: Cursor never gains the marked Claude/Codex child's epoch exception.
// Only an existing, unconsumed claim survives another request's proof.
func TestCursorEpochResponseAuthority(t *testing.T) {
	for _, operation := range []string{"decide", "ack", "timeout", "native", "claimed relay", "claimed native"} {
		losses := []string{"unknown origin", "marked child"}
		committed := operation == "claimed relay" || operation == "claimed native"
		if committed {
			losses = []string{"none", "launch", "life", "session", "connection", "terminated", "closed", "tool proof", "turn ended", "expired"}
		}
		for _, loss := range losses {
			t.Run(operation+"/"+loss, func(t *testing.T) {
				f, row, b := cursorRowBinding(t)
				if ok, err := f.s.SetCursorRuntimeSession(b, "epoch-session"); err != nil || !ok {
					t.Fatalf("bind: %v %v", ok, err)
				}
				b.SessionID = "epoch-session"
				gate := store.HookGate{Event: "SessionStart", ParentPID: b.GatewayPID, ParentStart: b.GatewayStart, SessionID: b.SessionID, Cursor: &b}
				if a, err := f.s.ApplyHookTransition(row.InstanceID, gate, store.StateWaiting, false, gate.Event, "", false); err != nil || !a.Applied {
					t.Fatalf("start: %+v %v", a, err)
				}
				until := time.UnixMilli(time.Now().Add(time.Hour).UnixMilli())
				check := func(store.Spawn) error { return nil } // persisted-store boundary; kernel evidence is cursorhost's
				req := store.RelayRequest{RequestToken: "epoch-request", ToolName: "Bash", ToolInput: "{}", ToolUseID: "target-tool", SettledAt: until}
				if err := f.s.InsertCursorRequest(b, req, 0, until, store.DefaultLockWait, check); err != nil {
					t.Fatal(err)
				}
				read := func(s *store.Store) store.PermissionRow {
					t.Helper()
					pr, err := s.GetPermissionRequest(row.InstanceID, req.RequestToken)
					if err != nil {
						t.Fatal(err)
					}
					return pr
				}
				exec := func(q string) {
					t.Helper()
					db, err := sql.Open("sqlite", f.path)
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					if _, err := db.Exec(q); err != nil {
						t.Fatal(err)
					}
				}
				if loss == "marked child" {
					// ACP admission deliberately has unknown origin; fabricate the
					// strongest child marker to check that agent type remains decisive.
					exec("UPDATE permission_requests SET agent_id='cursor-child'")
				}
				if operation == "ack" || operation == "claimed relay" {
					if ok, err := f.s.DecideRelayRequest(row.InstanceID, req.RequestToken, "allow", "", store.WriterProcessDecide, time.Time{}, store.DefaultLockWait); err != nil || !ok {
						t.Fatalf("verdict setup: %v %v", ok, err)
					}
				}
				if committed {
					var ok bool
					var err error
					if operation == "claimed relay" {
						_, ok, err = f.s.AckCursorDecision(b, req.RequestToken, false, until, until, store.DefaultLockWait, check)
					} else {
						ok, err = f.s.ClaimCursorPaneAnswer(b, req.RequestToken, "allow", until, store.DefaultLockWait, check)
					}
					if err != nil || !ok {
						t.Fatalf("claim setup: %v %v", ok, err)
					}
					other := req
					other.RequestToken, other.ToolUseID = "independent-request", "independent-tool"
					if err := f.s.InsertCursorRequest(b, other, 0, until, store.DefaultLockWait, check); err != nil {
						t.Fatal(err)
					}
					if err := f.s.ProveCursorToolRan(b, other.RequestToken, other.ToolUseID, true, check); err != nil {
						t.Fatal(err)
					}
				} else {
					// An unanswered Cursor request holds Stop; ask_user is a
					// permitted raw-state change while this request stays open.
					gate.Event = "PreToolUse"
					if a, err := f.s.ApplyHookTransition(row.InstanceID, gate, store.StateAskUser, false, gate.Event, "", false); err != nil || !a.Applied {
						t.Fatalf("bump: %+v %v", a, err)
					}
				}
				before := read(f.s)
				current, err := f.s.GetSpawn(row.InstanceID)
				if err != nil || current.PermissionEpoch <= before.OwnerPermissionEpoch || before.ProvenGone() || before.Closed() {
					t.Fatalf("epoch fixture: row=%+v request=%+v err=%v", current, before, err)
				}
				if !committed {
					var ok bool
					var err error
					switch operation {
					case "decide":
						ok, err = f.s.DecideRelayRequest(row.InstanceID, req.RequestToken, "allow", "", store.WriterProcessDecide, time.Time{}, store.DefaultLockWait)
					case "ack", "timeout":
						var d string
						d, ok, err = f.s.AckCursorDecision(b, req.RequestToken, operation == "timeout", until, until, store.DefaultLockWait, check)
						if d != "" {
							t.Fatalf("refused acquisition returned %q", d)
						}
					case "native":
						ok, err = f.s.ClaimCursorPaneAnswer(b, req.RequestToken, "allow", until, store.DefaultLockWait, check)
					}
					if err != nil || ok || !reflect.DeepEqual(before, read(f.s)) {
						t.Fatalf("fresh Cursor acquisition crossed epoch: %v %v", ok, err)
					}
					return
				}
				// Explicit persisted replacement adversaries, after the proof bump.
				switch loss {
				case "launch":
					exec("UPDATE spawns SET launch_token='2222222222222222'")
				case "life":
					exec("UPDATE spawns SET life_number=life_number+1")
				case "session":
					exec("UPDATE spawns SET session_id='replacement'")
				case "connection":
					exec("UPDATE cursor_runtimes SET bound_connection_id='replacement'")
				case "terminated":
					if ok, err := f.s.MarkCursorRuntimeGone(b); err != nil || !ok {
						t.Fatalf("termination: %v %v", ok, err)
					}
				case "closed":
					exec("UPDATE permission_requests SET closed_at=1 WHERE request_token='epoch-request'")
				case "tool proof":
					if err := f.s.ProveCursorToolRan(b, req.RequestToken, req.ToolUseID, true, check); err != nil {
						t.Fatal(err)
					}
				case "turn ended":
					if err := f.s.ProveCursorTurnEnded(b, []string{req.RequestToken}, until, check); err != nil {
						t.Fatal(err)
					}
				case "expired":
					until = time.Now().Add(-time.Second)
				}
				other, err := store.Open(f.path)
				if err != nil {
					t.Fatal(err)
				}
				defer other.Close()
				before = read(other)
				for _, issue := range []bool{false, true} {
					err := other.CheckCursorAnswer(b, req.RequestToken, operation == "claimed relay", until, check)
					if issue {
						err = other.IssueCursorAnswer(b, req.RequestToken, operation == "claimed relay", until, check)
					}
					if (err == nil) != (loss == "none") || errors.Is(err, store.ErrCursorAnswerTurnEnded) != (loss == "turn ended") {
						t.Fatalf("claimed response authority issue=%v: %v", issue, err)
					}
				}
				if loss != "none" {
					if !reflect.DeepEqual(before, read(other)) {
						t.Fatal("refused issue changed claim")
					}
					return
				}
				want := store.ResponseNativeIssued
				if operation == "claimed relay" {
					want = store.ResponseRelayIssued
				}
				if pr := read(other); pr.ResponseState != want || pr.OwnerPermissionEpoch != before.OwnerPermissionEpoch || pr.ProvenGone() {
					t.Fatalf("issue changed owner/proof or lost consumption: %+v", pr)
				}
				if err := f.s.IssueCursorAnswer(b, req.RequestToken, operation == "claimed relay", until, check); err == nil {
					t.Fatal("issued claim replayed across connections")
				}
			})
		}
	}
}

func TestCursorClaimAndIssueSQLiteBoundary(t *testing.T) {
	for _, mode := range []string{"relay", "native"} {
		for _, phase := range []string{"claim", "issue"} {
			for _, cut := range []string{"before commit", "lost result"} {
				t.Run(mode+"/"+phase+"/"+cut, func(t *testing.T) {
					f, row, b := cursorRowBinding(t)
					if ok, err := f.s.SetCursorRuntimeSession(b, "claim-session"); err != nil || !ok {
						t.Fatalf("session: %v %v", ok, err)
					}
					b.SessionID = "claim-session"
					gate := store.HookGate{Event: "SessionStart", ParentPID: b.GatewayPID, ParentStart: b.GatewayStart, SessionID: b.SessionID, Cursor: &b}
					if a, err := f.s.ApplyHookTransition(row.InstanceID, gate, store.StateWaiting, false, "SessionStart", "claim-transcript", true); err != nil || !a.Applied {
						t.Fatalf("start: %+v %v", a, err)
					}
					until := time.UnixMilli(time.Now().Add(time.Hour).UnixMilli())
					check := func(store.Spawn) error { return nil } // store-only independent-evidence stub
					req := store.RelayRequest{RequestToken: "authority-token", ToolName: "Bash", ToolInput: "{}", ToolUseID: "tool", SettledAt: until}
					if err := f.s.InsertCursorRequest(b, req, 0, until, store.DefaultLockWait, check); err != nil {
						t.Fatal(err)
					}
					if mode == "relay" {
						if ok, err := f.s.DecideRelayRequest(row.InstanceID, req.RequestToken, "allow", "", store.WriterProcessDecide, time.Time{}, store.DefaultLockWait); err != nil || !ok {
							t.Fatalf("decide: %v %v", ok, err)
						}
					}
					claim := func(s *store.Store) (bool, error) {
						if mode == "native" {
							return s.ClaimCursorPaneAnswer(b, req.RequestToken, "allow", until, store.DefaultLockWait, check)
						}
						_, ok, err := s.AckCursorDecision(b, req.RequestToken, false, until, until, store.DefaultLockWait, check)
						return ok, err
					}
					if phase == "issue" {
						if ok, err := claim(f.s); err != nil || !ok {
							t.Fatalf("claim: %v %v", ok, err)
						}
					}
					failure := errors.New("injected permission commit result")
					store.ObserveDecisionBoundaryForTest(t, f.s, f.path, func(_ context.Context, q string) error {
						if q == "COMMIT" && cut == "before commit" {
							return failure
						}
						return nil
					}, func(context.Context) error { return failure })
					if phase == "claim" {
						if ok, err := claim(f.s); err == nil || ok {
							t.Fatalf("unconfirmed claim authorized: %v %v", ok, err)
						}
					} else if err := f.s.IssueCursorAnswer(b, req.RequestToken, mode == "relay", until, check); err == nil {
						t.Fatal("unconfirmed issue authorized output")
					}
					other, err := store.Open(f.path)
					if err != nil {
						t.Fatal(err)
					}
					defer other.Close()
					pr, err := other.GetPermissionRequest(row.InstanceID, req.RequestToken)
					if err != nil {
						t.Fatal(err)
					}
					want := ""
					if phase == "issue" || cut == "lost result" {
						want = mode + "_claimed"
					}
					if phase == "issue" && cut == "lost result" {
						want = mode + "_issued"
					}
					if pr.ResponseState != want || pr.ProvenGone() {
						t.Fatalf("independent SQLite state=%+v want=%s", pr, want)
					}
					if phase == "claim" {
						ok, err := claim(other)
						if err != nil || ok != (cut == "before commit") {
							t.Fatalf("claim retry: %v %v", ok, err)
						}
					} else {
						err := other.IssueCursorAnswer(b, req.RequestToken, mode == "relay", until, check)
						if (err == nil) != (cut == "before commit") {
							t.Fatalf("issue retry: %v", err)
						}
					}
				})
			}
		}
	}
}

func cursorRowBinding(t *testing.T) (*v5Store, store.Spawn, store.CursorRuntime) {
	t.Helper()
	f := newV5Store(t)
	id := hgSeed(t, f, hgRow{state: store.StatePending, opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentCursor), apitest.WithLifeNumber(2)}})
	row, err := f.s.GetSpawn(id)
	if err != nil {
		t.Fatal(err)
	}
	b := store.CursorRuntime{InstanceID: id, Token: row.Identity.Token, Life: row.LifeNumber, GatewayPID: row.Identity.PanePID, GatewayStart: row.Identity.PaneStarttime, RuntimePID: 12345, RuntimeStart: "synthetic-runtime-start", Connection: "synthetic-connection", InputPipe: "pipe:[1001]", OutputPipe: "pipe:[1002]", InputFD: 11, OutputFD: 12}
	ok, err := f.s.RegisterCursorRuntime(row, b)
	if err != nil || !ok {
		t.Fatalf("binding register = %v %v", ok, err)
	}
	return f, row, b
}
func TestCursorHookRequiresCurrentRuntimeConnectionAndImmediateParent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*store.HookGate)
	}{
		{"current", func(*store.HookGate) {}},
		{"no independent binding", func(g *store.HookGate) { g.Cursor = nil }},
		{"controller", func(g *store.HookGate) { g.ParentPID++ }},
		{"unreadable parent", func(g *store.HookGate) { g.ParentStart = "" }},
		{"wrong instance", func(g *store.HookGate) { g.Cursor.InstanceID += "other" }},
		{"wrong gateway", func(g *store.HookGate) { g.Cursor.GatewayPID++ }},
		{"gateway reused", func(g *store.HookGate) { g.Cursor.GatewayStart += "old" }},
		{"wrong output pipe", func(g *store.HookGate) { g.Cursor.OutputPipe = "pipe:[9999]" }},
		{"wrong input FD", func(g *store.HookGate) { g.Cursor.InputFD++ }},
		{"stale token", func(g *store.HookGate) { g.Cursor.Token += "old" }},
		{"old life", func(g *store.HookGate) { g.Cursor.Life-- }},
		{"runtime", func(g *store.HookGate) { g.Cursor.RuntimePID++ }},
		{"runtime start", func(g *store.HookGate) { g.Cursor.RuntimeStart += "old" }},
		{"wrong connection", func(g *store.HookGate) { g.Cursor.Connection += "other" }},
		{"wrong pipe", func(g *store.HookGate) { g.Cursor.InputPipe = "pipe:[9999]" }},
		{"wrong FD", func(g *store.HookGate) { g.Cursor.OutputFD++ }},
		{"wrong session", func(g *store.HookGate) { g.SessionID = "other" }},
		{"false termination", func(g *store.HookGate) { g.Cursor.Terminated = !g.Cursor.Terminated }},
	} {
		for _, event := range []string{"SessionStart", "UserPromptSubmit", "SessionEnd"} {
			t.Run(tc.name+"/"+event, func(t *testing.T) {
				f, row, b := cursorRowBinding(t)
				if ok, err := f.s.SetCursorRuntimeSession(b, "synthetic-session"); err != nil || !ok {
					t.Fatalf("session bind %v %v", ok, err)
				}
				b.SessionID = "synthetic-session"
				if event == "SessionEnd" {
					if ok, err := f.s.MarkCursorRuntimeGone(b); err != nil || !ok {
						t.Fatalf("retire %v %v", ok, err)
					}
					b.Terminated = true
				}
				g := store.HookGate{Event: event, ParentPID: row.Identity.PanePID, ParentStart: row.Identity.PaneStarttime, SessionID: b.SessionID, Cursor: &b, SessionStart: event == "SessionStart", Examined: row.Snapshot}
				tc.change(&g)
				before := hgColumns(t, f, row.InstanceID)
				target := store.StateWorking
				if event == "SessionStart" {
					target = store.StateWaiting
				}
				if event == "SessionEnd" {
					target = store.StateEnded
				}
				var applied store.HookApplied
				var err error
				if event == "SessionStart" {
					applied, _, err = f.s.RecordSessionStartIdentity(row.InstanceID, g, "synthetic-transcript", true)
				} else {
					_, applied, err = f.s.ApplyHookTransitionResult(row.InstanceID, g, target, false, event, "", false)
				}
				if err != nil {
					t.Fatal(err)
				}
				if tc.name == "current" {
					if !applied.Applied {
						t.Fatalf("current binding refused %+v", applied)
					}
					return
				}
				if applied.Applied {
					t.Fatal("foreign/stale hook applied")
				}
				if after := hgColumns(t, f, row.InstanceID); !reflect.DeepEqual(before, after) {
					t.Fatal("refused hook changed row")
				}
			})
		}
	}
}
func TestCursorRuntimeStaleSessionAndReplacementRefused(t *testing.T) {
	f, row, b := cursorRowBinding(t)
	if ok, err := f.s.RegisterCursorRuntime(row, b); err != nil || ok {
		t.Fatalf("same launch registration replaced %v %v", ok, err)
	}
	if ok, err := f.s.SetCursorRuntimeSession(b, "s1"); err != nil || !ok {
		t.Fatalf("fresh session %v %v", ok, err)
	}
	if ok, err := f.s.SetCursorRuntimeSession(b, "s2"); err != nil || ok {
		t.Fatalf("fresh session rotated %v %v", ok, err)
	}
	stale := b
	stale.Token += "stale"
	if ok, err := f.s.MarkCursorRuntimeGone(stale); err != nil || ok {
		t.Fatalf("stale retirement %v %v", ok, err)
	}
	got, err := f.s.ReadCursorRuntime(row.InstanceID)
	if err != nil || got.SessionID != "s1" || got.Terminated {
		t.Fatalf("binding changed %+v %v", got, err)
	}
}

func TestCursorStaleReportCannotMutateReplacementLaunch(t *testing.T) {
	f, row, b := cursorRowBinding(t)
	if ok, err := f.s.SetCursorRuntimeSession(b, "old-session"); err != nil || !ok {
		t.Fatalf("session bind %v %v", ok, err)
	}
	b.SessionID = "old-session"
	if ok, err := f.s.MarkCursorRuntimeGone(b); err != nil || !ok {
		t.Fatalf("termination bind %v %v", ok, err)
	}
	b.Terminated = true
	gate := store.HookGate{Event: "SessionEnd", ParentPID: b.GatewayPID, ParentStart: b.GatewayStart, SessionID: b.SessionID, Cursor: &b}
	if _, applied, err := f.s.ApplyHookTransitionResult(row.InstanceID, gate, store.StateEnded, false, "SessionEnd", "", false); err != nil || !applied.Applied {
		t.Fatalf("close old life %+v %v", applied, err)
	}
	old, _, err := f.s.ReadForReuse(row.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	fresh := reuseFresh("", true)
	fresh.Agent = store.AgentCursor
	if applied, _, _, err := f.s.ResetForReuse(row.InstanceID, old.Snapshot, store.AgentCursor, storefix.WithExit(t, f.s, row.InstanceID, fresh)); err != nil || applied != store.CondApplied {
		t.Fatalf("replacement write %v %v", applied, err)
	}
	before := hgColumns(t, f, row.InstanceID)
	gate.Event = "UserPromptSubmit"
	if _, applied, err := f.s.ApplyHookTransitionResult(row.InstanceID, gate, store.StateWorking, false, "UserPromptSubmit", "", false); err != nil || applied.Applied {
		t.Fatalf("stale report after replacement %+v %v", applied, err)
	}
	if after := hgColumns(t, f, row.InstanceID); !reflect.DeepEqual(before, after) {
		t.Fatal("stale report mutated replacement")
	}
	if ok, err := f.s.MarkCursorRuntimeGone(b); err != nil || ok {
		t.Fatalf("old retirement crossed replacement %v %v", ok, err)
	}
}

// Seeded adversaries exercise fresh registration/session/retirement guards, not resume or rotation.
func TestCursorRuntimeConditionalBindingWrites(t *testing.T) {
	for _, field := range []string{"InstanceID", "Token", "Life", "GatewayPID", "GatewayStart", "RuntimePID", "RuntimeStart", "Connection", "InputPipe", "OutputPipe", "InputFD", "OutputFD"} {
		for _, operation := range []string{"session", "retirement"} {
			t.Run(field+"/"+operation, func(t *testing.T) {
				f, row, b := cursorRowBinding(t)
				stale := b
				v := reflect.ValueOf(&stale).Elem().FieldByName(field)
				if v.Kind() == reflect.String {
					v.SetString(v.String() + "other")
				} else {
					v.SetInt(v.Int() + 1)
				}
				var applied bool
				var err error
				if operation == "session" {
					applied, err = f.s.SetCursorRuntimeSession(stale, "foreign-session")
				} else {
					applied, err = f.s.MarkCursorRuntimeGone(stale)
				}
				if err != nil || applied {
					t.Fatalf("stale %s accepted %v %v", operation, applied, err)
				}
				got, err := f.s.ReadCursorRuntime(row.InstanceID)
				if err != nil || !reflect.DeepEqual(got, b) {
					t.Fatalf("refused operation mutated current binding %+v %v", got, err)
				}
			})
		}
	}
}

func TestCursorBindingDatabaseFailureIsObservable(t *testing.T) {
	for _, operation := range []string{"registration", "session", "retirement"} {
		t.Run(operation, func(t *testing.T) {
			f, row, b := cursorRowBinding(t)
			if err := f.owner.Close(); err != nil {
				t.Fatal(err)
			}
			var applied bool
			var err error
			switch operation {
			case "registration":
				applied, err = f.s.RegisterCursorRuntime(row, b)
			case "session":
				applied, err = f.s.SetCursorRuntimeSession(b, "session")
			case "retirement":
				applied, err = f.s.MarkCursorRuntimeGone(b)
			}
			if err == nil || applied {
				t.Fatalf("database failure reported success: %v %v", applied, err)
			}
		})
	}
}

// Source-derived synthetic runtime bindings exercise the persisted hold, not ACP admission.
func TestCursorLifecycleHoldsConcurrentRequests(t *testing.T) {
	for _, event := range []string{"Stop", "Interrupt", "UserPromptSubmit"} {
		for _, timing := range []string{"before read", "between read and update"} {
			t.Run(event+"/"+timing, func(t *testing.T) {
				f, row, b := cursorRowBinding(t)
				if ok, err := f.s.SetCursorRuntimeSession(b, "held-session"); err != nil || !ok {
					t.Fatalf("session %v %v", ok, err)
				}
				b.SessionID = "held-session"
				gate := store.HookGate{Event: event, ParentPID: b.GatewayPID, ParentStart: b.GatewayStart, SessionID: b.SessionID, Cursor: &b}
				seed := func() {
					req := store.RelayRequest{RequestToken: "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", ToolName: "Bash", ToolInput: "{}", SettledAt: time.Now().Add(time.Hour)}
					if _, a, err := f.s.InsertRelayRequest(row.InstanceID, gate, req, 0, store.DefaultLockWait); err != nil || !a.Applied {
						t.Fatalf("insert %+v %v", a, err)
					}
				}
				if timing == "before read" {
					seed()
				} else {
					store.SetHookBeforeUpdateForTest(f.s, func() { store.SetHookBeforeUpdateForTest(f.s, nil); seed() })
					t.Cleanup(func() { store.SetHookBeforeUpdateForTest(f.s, nil) })
				}
				before, err := f.s.GetSpawn(row.InstanceID)
				if err != nil {
					t.Fatal(err)
				}
				target := store.StateWaiting
				if event == "UserPromptSubmit" {
					target = store.StateWorking
				}
				_, a, err := f.s.ApplyHookTransitionResult(row.InstanceID, gate, target, false, event, "synthetic-path", true)
				if err != nil || !a.Applied {
					t.Fatalf("held refresh %+v %v", a, err)
				}
				after, err := f.s.GetSpawn(row.InstanceID)
				if err != nil || after.State != store.StateCheckPermission || after.RowVersion <= before.RowVersion || after.SessionID != b.SessionID {
					t.Fatalf("held row %+v %v", after, err)
				}
				pr, err := f.s.GetPermissionRequest(row.InstanceID, "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa")
				if err != nil || pr.MainTurnEndEligible || pr.ProvenGone() || !pr.AwaitsAnswer() {
					t.Fatalf("unknown request %+v %v", pr, err)
				}

			})
		}
	}
}
