package api_test

// busy_send_lifecycle_test.go: a covered row's custody through the lifecycle
// verbs (SR-6.1 to SR-6.3; M1 G4, M2 NothingTakenAfterExit; Task
// t2.xis.oo.sf): kill's and sweep's Launch End carried through a resume on a
// restarted Client, or ended by a Switching Resume (b.7ff SR-5), and the
// lifecycle fixture (lcEnv) and checks the
// owned-issuer exclusion tests share: those run as the literal-follow tests
// of the refusals' advice (advice_follow_busy_send_lifecycle_test.go), and
// administrator deletion's batch, decision 15 included, is delete_test.go's.
// The store owns the state and transaction guards (internal/store
// busy_send_lifecycle_test.go); keyless pause is pause_keyless_test.go's.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/adminapi"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// lcHelper is the issuing hook job of the old Launch, recorded by its issue.
var lcHelper = store.BusySendIssuer{Role: store.BusySendProcessHelper, PID: 7101, StartTime: "7101"}

// lcEnv is a covered resumable row r (a route and wake file) on a killEnv,
// with c a Client on it, holding three Messages in accepted order: lc-0
// (confirmed), claimed at turn end and issued by lcHelper (ref is its prompt
// as the job holds it), then an unconfirmed one and lc-2 (confirmed),
// admitted after the issue and Held.
type lcEnv struct {
	*killEnv
	r     resumeRow
	c     *api.Client
	woken func() bool
	ref   store.BusySendPromptRef
}

// newLifecycleEnv seeds spec's row (seedResumableRow) as lcEnv describes,
// with lcHelper in the process fake as helper. An optional issuer overrides
// lcHelper, for a helper recorded in a previous pid namespace (b.fcp).
func newLifecycleEnv(t *testing.T, spec killRowSpec, helper procfix.Process, issuers ...store.BusySendIssuer) *lcEnv {
	t.Helper()
	issuer := lcHelper
	if len(issuers) != 0 {
		issuer = issuers[0]
	}
	l := &lcEnv{killEnv: newKillEnv(t)}
	l.r = l.seedResumableRow(t, spec)
	seedBusyCovered(t, l.killEnv, l.r.ID)
	_, l.woken = busyWake(t, l.killEnv, l.r.ID)
	l.c, _ = l.client(t)
	busyAdmit(t, l.c, api.SendKeysParams{InstanceID: l.r.ID, Text: "msg-body-issued ✓\n", ConfirmedDelivery: ptr(true),
		CallerUUID: ptr(busyCaller), DeliveryRequestID: "lc-0"})
	l.ref = l.busyIssue(t, l.r.killRow, &issuer)
	l.pc.Set(issuer.PID, helper)
	busyAdmit(t, l.c, api.SendKeysParams{InstanceID: l.r.ID, Text: "  msg-body-held\té"})
	busyAdmit(t, l.c, api.SendKeysParams{InstanceID: l.r.ID, Text: "msg-body-pair <tag/>\n", ConfirmedDelivery: ptr(true),
		CallerUUID: ptr(busyCaller), DeliveryRequestID: "lc-2"})
	l.woken()
	return l
}

// busyIssue claims r's Held Messages at turn end and issues the first prompt,
// recording issuer as the Launch's process (nil: none), through the
// coordinator's store writes (r needs a route, busyWake). It reads the full
// current destination, including a resumed Launch's route identity (b.tdz).
// It returns the prompt as the issuing job holds it; the caller puts issuer
// in the fake.
func (e *killEnv) busyIssue(t *testing.T, r killRow, issuer *store.BusySendIssuer) store.BusySendPromptRef {
	t.Helper()
	ctx := context.Background()
	facts, err := e.st.ReadBusySendRouteFacts(ctx, r.ID, store.HookGate{})
	if err != nil {
		t.Fatal(err)
	}
	if facts.Destination.SessionID != r.Spawn.SessionID || facts.Destination.RouteKind != store.BusySendRouteClaudeHooks {
		t.Fatal("issue fixture requires the row's current session on its Claude hook route")
	}
	claim, err := e.st.ClaimBusySendHandover(ctx, store.BusySendClaimRequest{InstanceID: r.ID, Destination: facts.Destination,
		Boundary: store.BusySendBoundaryTurnEnd, IssueBudget: time.Hour, JobBudget: 2 * time.Hour})
	if err != nil || claim.Outcome != store.BusySendClaimMade {
		t.Fatalf("claim = %+v, %v; want a hand-over", claim, err)
	}
	issue, err := e.st.CommitBusySendIssue(ctx, store.BusySendIssueRequest{Issuer: issuer,
		Ref: store.BusySendPromptRef{HandoverID: claim.Handover.HandoverID, Revision: claim.Handover.Revision}})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	return store.BusySendPromptRef{HandoverID: claim.Handover.HandoverID, Revision: issue.Revision}
}

// endBySessionEnd ends r's agent: its process exits and its own SessionEnd
// finishes the row and records its Launch End.
func (e *killEnv) endBySessionEnd(t *testing.T, r killRow) {
	t.Helper()
	e.pc.Set(r.AgentPID, procfix.Gone())
	if a := apitest.ApplyAgentHook(t, e.dbPath, r.ID, "SessionEnd", r.Spawn.SessionID); !a.Applied {
		t.Fatalf("SessionEnd not applied: %s", a.Reason)
	}
}

// sweep runs c's sweep and fails unless get then reads the row ended or missing.
func (l *lcEnv) sweep(t *testing.T, c *api.Client) {
	t.Helper()
	if _, err := c.Sweep(context.Background()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if row, err := c.Get(l.r.ID); err != nil || (row.State != store.StateEnded && row.State != store.StateMissing) {
		t.Fatalf("get after sweep = %+v, %v; want ended or missing", row, err)
	}
}

// held is r's Held Messages as stored, in accepted order.
func (l *lcEnv) held(t *testing.T) []apitest.BusyMessageFact {
	t.Helper()
	var out []apitest.BusyMessageFact
	for _, m := range busyFacts(t, l.dbPath, l.r.ID).Messages {
		if m.Place == "held" {
			out = append(out, m)
		}
	}
	return out
}

// lcLookup is c's Result for busyCaller's request id, which must be found.
func lcLookup(t *testing.T, c *api.Client, request string) api.DeliveryResult {
	t.Helper()
	got, err := c.GetDelivery(api.GetDeliveryParams{CallerUUID: busyCaller, DeliveryRequestID: request})
	if err != nil || got.Result == nil {
		t.Fatalf("GetDelivery(%s) = %+v, %v; want a Result", request, got, err)
	}
	return *got.Result
}

// lcNotStarted is the Result of id's Held Message with busyCaller's request
// once retirement finalized it with reason.
func lcNotStarted(id, request, reason string) api.DeliveryResult {
	return api.DeliveryResult{CallerUUID: busyCaller, RequestID: request, Class: "not_started", Final: true, Reason: reason,
		ResendSafe: true, RetryWith: "new_id", InstanceID: id, Outcome: "not_started"}
}

// assertNoInput fails unless no Message reached the agent: no pane input, no
// input journal attempt and no wake.
func (l *lcEnv) assertNoInput(t *testing.T) {
	t.Helper()
	if n := len(l.rec.SocketCallsOf(tmux.CallSendText)) + len(l.rec.SocketCallsOf(tmux.CallSendEnter)) + len(l.rec.SocketCallsOf(tmux.CallSendKey)); n != 0 {
		t.Errorf("%d pane inputs; want none", n)
	}
	if n := storefix.ReadBusySendCounts(t, l.dbPath).InputAttempts; n != 0 {
		t.Errorf("%d input journal attempts; want none", n)
	}
	if l.woken() {
		t.Error("the route's wake file was touched")
	}
}

// TestBusySendLifecycleResumeCarriesCustody (SR-6.1, SR-6.2; M1
// NoOldIssuerAfterResume, OldCallbacksInert): a Launch End learned from
// kill's verified exit or sweep (including tmux-only absence) finalizes the
// issued Message sent_unconfirmed and keeps the later ones Held. After AD restarts, resume on
// a new Client carries them to the new Launch in accepted order with the same
// bytes, pair and options, its route recorded, waiting agent_starting and
// earlier_message, and replays nothing at startup. The old job's late
// completion changes neither the new Launch, its delivery facts nor the old
// Final Result, and no lifecycle step emits a Message or wakes the route.
func TestBusySendLifecycleResumeCarriesCustody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, cause string
		end         func(t *testing.T, l *lcEnv)
	}{
		{"kill's verified exit, then sweep", "process_exited", func(t *testing.T, l *lcEnv) {
			l.setAfterCall(tmux.CallKillPane, procfix.Gone(), l.r.AgentPID)
			if res, err := l.c.Kill(api.KillParams{InstanceID: l.r.ID}); err != nil || !res.KillSent {
				t.Fatalf("kill = %+v, %v; want the agent's pane killed", res, err)
			}
			if got := currentLaunch(t, l.dbPath, l.r.ID).EndCause.String; got != "process_exited" {
				t.Errorf("Launch End after kill = %q; want process_exited", got)
			}
			l.sweep(t, l.c)
		}},
		{"sweep finds the agent gone", "process_exited", func(t *testing.T, l *lcEnv) {
			l.pc.Set(l.r.AgentPID, procfix.Gone())
			adviceEndSession(t, l.rec, l.r.Socket, l.r.Session.ID)
			l.sweep(t, l.c)
		}},
		{"tmux-only missing, then an owned hook revives the row", "agent_missing", func(t *testing.T, l *lcEnv) {
			l.pc.Set(l.r.AgentPID, procfix.Unreadable())
			adviceEndSession(t, l.rec, l.r.Socket, l.r.Session.ID)
			l.sweep(t, l.c)
			row, err := l.c.Get(l.r.ID)
			if err != nil || row.State != store.StateMissing || row.Delivery == nil || row.Delivery.AwaitingTurnStart != 0 ||
				row.Delivery.HeldCount != 2 || row.Delivery.FirstWait == nil || row.Delivery.FirstWait.Reason != "launch_ended" {
				t.Fatalf("tmux-only missing = %+v, %v; want missing, 2 Held waiting launch_ended, none awaiting", row, err)
			}
			issued := lcLookup(t, l.c, "lc-0")
			if issued.Class != "sent_unconfirmed" || !issued.Final || issued.Reason != "launch_ended" {
				t.Fatalf("tmux-only missing Result = %+v; want Final sent_unconfirmed launch_ended", issued)
			}
			// Logical End supplies no physical exclusion, so no retirement or
			// not_started is allowed while the agent cannot be checked.
			for _, verb := range []lcVerb{lcResume, lcReuse, lcDelete} {
				before := l.snapshot(t)
				err := verb.run(t, l, l.c)
				if verb.name == "delete" {
					if err == nil || err.Error() != verb.refusal {
						t.Fatalf("delete = %v; want %s", err, verb.refusal)
					}
				} else {
					assertOneName(t, err, verb.refusal)
				}
				if after := l.snapshot(t); !reflect.DeepEqual(after, before) {
					t.Fatalf("%s without exit evidence changed custody or launched: %+v; want %+v", verb.name, after, before)
				}
			}
			if got := lcLookup(t, l.c, "lc-2"); got.Class != "held" || got.Final || got.Wait == nil || got.Wait.Reason != "launch_ended" {
				t.Fatalf("Held Result = %+v; want non-Final Held launch_ended", got)
			}
			l.assertNoInput(t)

			// The original agent reports in again. Row revival must not
			// restore its old Launch or its delivery authority (F1).
			old := currentLaunch(t, l.dbPath, l.r.ID)
			l.pc.Set(l.r.AgentPID, procfix.Alive(l.r.Spawn.Identity.PaneStarttime))
			if a := apitest.ApplyAgentHook(t, l.dbPath, l.r.ID, "UserPromptSubmit", l.r.Spawn.SessionID); !a.Applied {
				t.Fatalf("reviving hook = %+v; want applied", a)
			}
			row, err = l.c.Get(l.r.ID)
			if err != nil || row.State != store.StateWorking || row.Delivery == nil || row.Delivery.HeldCount != 2 ||
				row.Delivery.AwaitingTurnStart != 0 || row.Delivery.FirstWait == nil || row.Delivery.FirstWait.Reason != "launch_ended" {
				t.Fatalf("revived row = %+v, %v; want working with 2 Held waiting launch_ended, none awaiting", row, err)
			}
			if got := currentLaunch(t, l.dbPath, l.r.ID); !reflect.DeepEqual(got, old) || !got.EndedAt.Valid {
				t.Fatalf("revival changed old Launch: %+v; want ended %+v", got, old)
			}
			before := l.snapshot(t)
			dest := store.BusySendDestination{LaunchID: old.ID, LaunchToken: old.Token.String, Provider: store.AgentClaude,
				SessionID: l.r.Spawn.SessionID, RouteKind: store.BusySendRouteClaudeHooks}
			claim, err := l.st.ClaimBusySendHandover(context.Background(), store.BusySendClaimRequest{InstanceID: l.r.ID,
				Destination: dest, Boundary: store.BusySendBoundaryTurnEnd, IssueBudget: time.Hour, JobBudget: 2 * time.Hour})
			if err != nil || claim.Outcome != store.BusySendClaimIneligible {
				t.Fatalf("revived Launch claim = %+v, %v; want ineligible", claim, err)
			}
			if _, err := l.st.CommitBusySendIssue(context.Background(), store.BusySendIssueRequest{Ref: l.ref, Issuer: &lcHelper}); err == nil {
				t.Fatal("the revived Launch allowed an old job to issue")
			}
			if after := l.snapshot(t); !reflect.DeepEqual(after, before) {
				t.Fatalf("revived Launch issue attempts changed custody: %+v; want %+v", after, before)
			}
			if got := lcLookup(t, l.c, "lc-0"); !reflect.DeepEqual(got, issued) {
				t.Fatalf("revival changed the Final Result: %+v; want %+v", got, issued)
			}
			l.assertNoInput(t)
			// Only positive exit evidence lets the shared trace resume.
			l.pc.Set(l.r.AgentPID, procfix.Gone())
			l.sweep(t, l.c)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newLifecycleEnv(t, killRowSpec{State: store.StateWaiting}, procfix.Gone())
			held, binding := l.held(t), busyFacts(t, l.dbPath, l.r.ID).Binding

			tc.end(t, l)

			if got := currentLaunch(t, l.dbPath, l.r.ID).EndCause.String; got != tc.cause {
				t.Fatalf("Launch End = %q; want %s", got, tc.cause)
			}
			issued := lcLookup(t, l.c, "lc-0")
			if issued.Class != "sent_unconfirmed" || !issued.Final || issued.Reason != "launch_ended" {
				t.Errorf("issued Message after Launch End = %+v; want Final sent_unconfirmed launch_ended", issued)
			}
			// AD restarts: the resume runs on a new Client, from the store alone.
			if err := l.c.Close(); err != nil {
				t.Fatal(err)
			}
			c, _ := l.client(t)
			if _, err := c.Resume(api.ResumeParams{InstanceID: l.r.ID, Delivery: ptr("busy_send")}); err != nil {
				t.Fatalf("resume: %v", err)
			}

			creates := l.rec.SocketCallsOf(tmux.CallCreate)
			if len(creates) != 1 || strings.Contains(strings.Join(creates[0].Command, "\x00"), "msg-body-") {
				t.Fatalf("creates = %+v; want one, replaying no Message", creates)
			}
			facts := busyFacts(t, l.dbPath, l.r.ID)
			now := currentLaunch(t, l.dbPath, l.r.ID)
			if facts.Binding != binding || now.Kind != "resume" || now.Token.String != creates[0].Token ||
				now.Coverage != string(store.BusySendCovered) || now.RouteKind.String != string(store.BusySendRouteClaudeHooks) {
				t.Errorf("binding %s, current Launch %+v; want the resume's covered Launch with its route in conversation %s", facts.Binding, now, binding)
			}
			if after := l.held(t); !reflect.DeepEqual(after, held) {
				t.Errorf("Held Messages after resume = %+v; want carried unchanged %+v", after, held)
			}
			row, err := c.Get(l.r.ID)
			if err != nil || row.Delivery == nil || row.Delivery.HeldCount != 2 || row.Delivery.AwaitingTurnStart != 0 ||
				row.Delivery.FirstWait == nil || row.Delivery.FirstWait.Reason != "agent_starting" {
				t.Fatalf("get delivery = %+v, %v; want 2 Held, the first waiting agent_starting, none awaiting", row.Delivery, err)
			}
			pair := lcLookup(t, c, "lc-2")
			if pair.Class != "held" || pair.Final || pair.Wait == nil || pair.Wait.Reason != "earlier_message" {
				t.Errorf("lc-2 after resume = %+v; want Held behind the earlier Message", pair)
			}
			if got := lcLookup(t, c, "lc-0"); !reflect.DeepEqual(got, issued) {
				t.Errorf("issued Message after resume = %+v; want unchanged %+v", got, issued)
			}

			// The old job's late completion of its issued prompt.
			_, _ = l.st.RecordBusySendCompletion(context.Background(), store.BusySendCompletion{Ref: l.ref,
				Output: store.BusySendOutputComplete, Order: store.BusySendOrderEmissionComplete})
			if got := currentLaunch(t, l.dbPath, l.r.ID); !reflect.DeepEqual(got, now) {
				t.Errorf("new Launch after the old completion = %+v; want unchanged %+v", got, now)
			}
			if again, err := c.Get(l.r.ID); err != nil || !reflect.DeepEqual(again.Delivery, row.Delivery) {
				t.Errorf("get delivery after the old completion = %+v, %v; want unchanged %+v", again.Delivery, err, row.Delivery)
			}
			if got := lcLookup(t, c, "lc-0"); !reflect.DeepEqual(got, issued) {
				t.Errorf("issued Message after the old completion = %+v; want unchanged %+v", got, issued)
			}
			if after := l.held(t); !reflect.DeepEqual(after, held) {
				t.Errorf("Held Messages after the old completion = %+v; want unchanged %+v", after, held)
			}
			l.assertNoInput(t)
		})
	}
}

// lcVerb is a lifecycle verb on l's row through c: its refusal's err_name,
// and lc-2's Final reason once it retires the row's custody ("" when it
// carries it).
type lcVerb struct {
	name, refusal, retired string
	run                    func(t *testing.T, l *lcEnv, c *api.Client) error
}

// The lifecycle verbs that need the old Launch's exit; delete's per-id result
// other than "ok" is returned as an error carrying it.
var (
	lcResume = lcVerb{name: "resume", refusal: "ErrSpawnNotResumable", run: func(_ *testing.T, l *lcEnv, c *api.Client) error {
		_, err := c.Resume(api.ResumeParams{InstanceID: l.r.ID, Delivery: ptr("busy_send")})
		return err
	}}
	lcReuse = lcVerb{name: "reuse", refusal: "ErrInstanceIdCollision", retired: "conversation_replaced", run: func(t *testing.T, l *lcEnv, c *api.Client) error {
		_, err := c.Spawn(reuseParams(t, reuseRow{resumeRow: l.r}, reuseRequest{}))
		return err
	}}
	lcDelete = lcVerb{name: "delete", refusal: "ErrSpawnNotDeletable", retired: "record_deleted", run: func(t *testing.T, l *lcEnv, c *api.Client) error {
		res, err := adminapi.Delete(c, []string{l.r.ID})
		if err != nil {
			t.Fatalf("delete: %v", err)
		}
		if got := res.Results[l.r.ID]; got != "ok" {
			return errors.New(got)
		}
		return nil
	}}
)

// lcResumeTyped is a resume stating delivery typed: of l's covered row, a
// Switching Resume, which retires its record delivery_switched (b.7ff SR-5.2).
var lcResumeTyped = lcVerb{name: "resume with delivery typed", refusal: "ErrSpawnNotResumable", retired: "delivery_switched",
	run: func(_ *testing.T, l *lcEnv, c *api.Client) error {
		_, err := c.Resume(api.ResumeParams{InstanceID: l.r.ID, Delivery: ptr("typed")})
		return err
	}}

// assertOwnedHooks fails unless create's Claude settings (the argument after
// --settings) carry a covered-or-relay-on batch callback and a covered-only wake;
// the exact hooks are TestHookExecFormLaunchArgv's.
func assertOwnedHooks(t *testing.T, create tmuxfix.SocketCall, covered bool) {
	t.Helper()
	var settings struct {
		Hooks map[string]json.RawMessage `json:"hooks"`
	}
	if i := slices.Index(create.Command, "--settings"); i < 0 || i+1 >= len(create.Command) {
		t.Fatalf("create argv %q has no --settings", create.Command)
	} else if err := json.Unmarshal([]byte(create.Command[i+1]), &settings); err != nil {
		t.Fatal(err)
	}
	for evt, present := range map[string]bool{"FileChanged": covered, "PostToolBatch": covered || create.Envs["AGENT_DIRECTOR_RELAY_MODE"] == "on", "SessionStart": true} {
		if _, ok := settings.Hooks[evt]; ok != present {
			t.Errorf("settings hook %s present %t; want %t", evt, ok, present)
		}
	}
}

// lcInputs is the launch inputs of cols that every resume keeps: the agent's
// conversation (cwd, session, transcript), its saved launch settings and the
// Template on record.
func lcInputs(cols apitest.SpawnColumns) []any {
	return []any{cols.Agent, cols.CWD, cols.TmuxSessionName, cols.SessionID, cols.JSONLPath, cols.AgentArgs, cols.ExtraEnv,
		cols.Labels, cols.RelayMode, cols.NoPreTrust, cols.TemplateName}
}

// endResumed finishes l's row after its resume created a session: the
// session goes and a check marks the row missing, so it can be resumed again.
func (l *lcEnv) endResumed(t *testing.T) {
	t.Helper()
	adviceEndSession(t, l.rec, l.r.Socket, rplSessionNamed(t, l.rec, l.r.Socket, storedFormOf(l.r.Name)).ID)
	row, err := l.st.GetSpawn(l.r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, res, err := readStoreForTest(l.st).MarkMissingIfSameLife(l.r.ID, row.Snapshot); err != nil || res != store.CondApplied {
		t.Fatalf("mark the resumed row missing = %v, %v; want applied", res, err)
	}
}

// assertResumed fails unless l's row's latest resume continued the agent's
// conversation (b.7ff SR-5.2): its one new create runs claude --resume on the
// row's session with its saved arguments, the saved prompt and every Message
// left out, in its cwd, with none of a Template's other settings, and the
// row keeps inputs. The create's owned hooks and the get and get-many
// projections agree with coverage, the row's, its current resume Launch's (on
// the published record, with a route only when covered) and that record's;
// defaults is get's agent_defaults ("" for none).
func (l *lcEnv) assertResumed(t *testing.T, creates int, inputs []any, coverage store.BusySendCoverage, defaults string) {
	t.Helper()
	all := l.rec.SocketCallsOf(tmux.CallCreate)
	if len(all) != creates {
		t.Fatalf("%d creates; want %d", len(all), creates)
	}
	create := all[creates-1]
	cmd := create.Command
	if len(cmd) < 5 || !slices.Equal(cmd[:4], []string{"claude", "--resume", l.r.Spawn.SessionID, "--settings"}) ||
		!slices.Equal(cmd[5:], []string{"--model", "opus"}) || create.Cwd != l.r.CWD || create.Envs["CONFLICT_ENV"] != "" ||
		strings.Contains(strings.Join(cmd, "\x00"), "msg-body-") {
		t.Errorf("create %+v; want claude --resume %s --settings <json> --model opus in %s, no prompt, Message or Template setting",
			create, l.r.Spawn.SessionID, l.r.CWD)
	}
	assertOwnedHooks(t, create, coverage == store.BusySendCovered)
	if got := lcInputs(l.columns(t, l.r.ID)); !reflect.DeepEqual(got, inputs) {
		t.Errorf("row launch inputs = %v; want kept %v", got, inputs)
	}
	assertBusyLaunchPhase(t, l.dbPath, l.r.ID, "resume", "current", coverage)
	facts := busyFacts(t, l.dbPath, l.r.ID)
	for _, cv := range facts.Conversations {
		if cv.ID == facts.Binding && (cv.Publication != "published" || cv.Provider != "claude" || cv.Coverage != string(coverage)) {
			t.Errorf("published record %+v; want claude's, %s", cv, coverage)
		}
	}
	for _, lf := range facts.Launches {
		if lf.Phase == "current" && lf.RouteKind.Valid != (coverage == store.BusySendCovered) {
			t.Errorf("current Launch route %+v with coverage %s", lf.RouteKind, coverage)
		}
	}
	many, err := l.c.GetMany([]string{l.r.ID})
	if err != nil || len(many.Spawns) != 1 {
		t.Fatalf("get-many = %+v, %v", many, err)
	}
	out, err := l.c.Get(l.r.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []api.SpawnRow{out, many.Spawns[0]} {
		raw, _ := jsonField(t, row, "agent_defaults")
		_, delivery := jsonField(t, row, "delivery")
		if facts.Coverage != coverage || row.BusySend != coverage || string(raw) != defaults || delivery != (coverage == store.BusySendCovered) {
			t.Errorf("row coverage %s, get busy_send %s, agent_defaults %s, delivery shown %t; want %s, %s", facts.Coverage, row.BusySend, raw, delivery, coverage, defaults)
		}
	}
}

// TestBusySendLifecycleSwitchToTyped (b.7ff SR-1.3, SR-1.5, SR-1.6, SR-5;
// formal model M3's reuse): resume switches a covered row whose Launch ended
// with an issued Message and Held ones to typed, by the call (over the
// Template on record's busy_send) or by that Template, changed to typed, with
// none on the call. While the creation runs, get and get-many show the
// covered record and its saved Agent Defaults, and a Message is admitted to
// it under them. The publication replaces the record (assertRetired): each
// Held Message, the one admitted meanwhile included, ends Final not_started
// delivery_switched, and the issued one keeps its Result. The row, its
// Launch and its new record are typed, with no owned hooks, route or Agent
// Defaults; nothing is typed or woken, and the conversation goes on
// (assertResumed). A later resume reads
// the Template again: with none on the call, its busy_send switches back with
// its Agent Defaults over the out-of-the-box values; typed on the call keeps
// the typed record.
func TestBusySendLifecycleSwitchToTyped(t *testing.T) {
	t.Parallel()
	const saved = `{"send_mode":"steer_turn","confirmed_delivery":true,"confirm_from_transcripts":true}`
	for _, source := range []string{"call", "Template"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			tmpl := apitest.TemplateFields{Agent: "claude", AgentArgs: []string{"--model", "conflict-model"}, CWD: t.TempDir(),
				ExtraEnv: map[string]string{"CONFLICT_ENV": "on"}, Labels: map[string]string{"conflict": "on"},
				Delivery: ptr("busy_send"), SendMode: ptr("steer_turn"), ConfirmFromTranscripts: ptr(true)}
			name := seedRecordTemplate(t, tmpl)
			l := newLifecycleEnv(t, killRowSpec{State: store.StateWaiting, Opts: []apitest.SpawnOption{apitest.WithTemplateName(name),
				apitest.WithRawAgentArgs(`["--model","opus","startup prompt: say hi"]`)}}, procfix.Gone())
			if err := apitest.SeedBusySendDefaults(l.dbPath, l.r.ID, store.BusySendAgentDefaults{SendMode: store.BusySendSteerTurn,
				Confirmed: true, ConfirmFromTranscripts: true}); err != nil {
				t.Fatal(err)
			}
			l.pc.Set(l.r.AgentPID, procfix.Gone())
			adviceEndSession(t, l.rec, l.r.Socket, l.r.Session.ID)
			l.sweep(t, l.c)
			issued, held, prior, inputs := lcLookup(t, l.c, "lc-0"), l.held(t), busyFacts(t, l.dbPath, l.r.ID), lcInputs(l.columns(t, l.r.ID))
			p := api.ResumeParams{InstanceID: l.r.ID}
			if source == "call" {
				p.Delivery = ptr("typed")
			} else {
				changed := tmpl
				changed.Delivery, changed.SendMode, changed.ConfirmFromTranscripts = ptr("typed"), nil, nil
				writeRecordTemplate(t, name, changed)
			}
			adviceOnceAfter(l.rec, tmux.CallCreate, func() {
				many, err := l.c.GetMany([]string{l.r.ID})
				if err != nil || len(many.Spawns) != 1 {
					t.Fatalf("get-many while pending = %+v, %v", many, err)
				}
				out, err := l.c.Get(l.r.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range []api.SpawnRow{out, many.Spawns[0]} {
					if raw, _ := jsonField(t, row, "agent_defaults"); row.BusySend != store.BusySendCovered || string(raw) != saved ||
						row.Delivery == nil || row.Delivery.HeldCount != int64(len(held)) {
						t.Errorf("read while the switch is pending: busy_send %s, agent_defaults %s, delivery %+v; want the covered record's, %s, %d Held",
							row.BusySend, raw, row.Delivery, saved, len(held))
					}
				}
				// The switch's staging and creation typed and woke nothing.
				l.assertNoInput(t)
				busyAdmit(t, l.c, api.SendKeysParams{InstanceID: l.r.ID, Text: "msg-body-pending", CallerUUID: ptr(busyCaller), DeliveryRequestID: "lc-3"})
				// An accepted send wakes the published current Launch's route; only
				// the switch's own wakes count after it (assertNoInput).
				l.woken()
				for _, m := range busyFacts(t, l.dbPath, l.r.ID).Messages {
					if m.RequestID.String == "lc-3" && (m.Conversation != prior.Binding || !m.Confirmed || m.SendMode != "steer_turn") {
						t.Errorf("Message admitted while pending = %+v; want it in %s, confirmed steer_turn by the saved defaults", m, prior.Binding)
					}
				}
			})

			if _, err := l.c.Resume(p); err != nil {
				t.Fatalf("switching resume: %v", err)
			}

			l.assertRetired(t, lcResumeTyped, l.c, issued, held, prior.Binding)
			if got, want := lcLookup(t, l.c, "lc-3"), lcNotStarted(l.r.ID, "lc-3", "delivery_switched"); !reflect.DeepEqual(got, want) {
				t.Errorf("lc-3 = %+v; want %+v", got, want)
			}
			switched := busyFacts(t, l.dbPath, l.r.ID)
			for _, cv := range switched.Conversations {
				if cv.ID == prior.Binding && (cv.Publication != "retired" || cv.RetiredReason.String != "conversation_replaced" || cv.ReplacedBy.String != switched.Binding) {
					t.Errorf("earlier record %+v; want it retired conversation_replaced by %s", cv, switched.Binding)
				}
			}
			if switched.Binding == prior.Binding {
				t.Fatal("the switch kept the earlier record")
			}
			l.assertResumed(t, 1, inputs, store.BusySendNotCovered, "")
			l.assertNoInput(t)

			l.endResumed(t)
			again := api.ResumeParams{InstanceID: l.r.ID}
			if source == "Template" {
				again.Delivery = ptr("typed")
			}
			if _, err := l.c.Resume(again); err != nil {
				t.Fatalf("second resume: %v", err)
			}
			facts := busyFacts(t, l.dbPath, l.r.ID)
			if source == "Template" {
				// Typed again keeps the typed record.
				if facts.Binding != switched.Binding || len(facts.Conversations) != len(switched.Conversations) {
					t.Errorf("record %s of %d; want the typed record %s kept", facts.Binding, len(facts.Conversations), switched.Binding)
				}
				l.assertResumed(t, 2, inputs, store.BusySendNotCovered, "")
				return
			}
			// The call's typed was not saved: the Template's busy_send switches back.
			if facts.Binding == switched.Binding {
				t.Error("the switch back kept the typed record")
			}
			l.assertResumed(t, 2, inputs, store.BusySendCovered, `{"send_mode":"steer_turn","confirmed_delivery":false,"confirm_from_transcripts":true}`)
		})
	}
}

// lcSnapshot is what a refused lifecycle verb must leave unchanged: l's row,
// its busy-send facts and the tmux creates.
type lcSnapshot struct {
	facts   apitest.BusySendFacts
	cols    apitest.SpawnColumns
	creates int
}

func (l *lcEnv) snapshot(t *testing.T) lcSnapshot {
	t.Helper()
	return lcSnapshot{busyFacts(t, l.dbPath, l.r.ID), l.columns(t, l.r.ID), len(l.rec.SocketCallsOf(tmux.CallCreate))}
}

// assertRefused fails unless err is verb's refusal (for resume and reuse,
// naming lcHelper as state) and nothing changed since before.
func (l *lcEnv) assertRefused(t *testing.T, verb lcVerb, err error, state string, before lcSnapshot) {
	t.Helper()
	if verb.name == "delete" {
		if err == nil || err.Error() != verb.refusal {
			t.Fatalf("delete result = %v; want %s", err, verb.refusal)
		}
	} else {
		assertOneName(t, err, verb.refusal)
		adviceAssertPhrase(t, err, fmt.Sprintf("an owned helper process (pid %d) of the agent's Launch %s", lcHelper.PID, state))
	}
	if after := l.snapshot(t); !reflect.DeepEqual(after, before) {
		t.Errorf("after the refusal: %+v; want unchanged %+v", after, before)
	}
}

// assertRetired fails unless verb, gone on through c, left what its success
// promises (SR-6.1, SR-6.3; M1 NotStartedAfterExit): resume carries held
// unchanged; reuse and deletion finalize lc-2 not_started with verb.retired,
// reuse closing the unconfirmed Message's custody in the old conversation
// binding with no pair and deletion removing the row; the issued Message keeps
// its Final Result issued, found after the row's deletion too.
func (l *lcEnv) assertRetired(t *testing.T, verb lcVerb, c *api.Client, issued api.DeliveryResult, held []apitest.BusyMessageFact, binding string) {
	t.Helper()
	if got := lcLookup(t, c, "lc-0"); !reflect.DeepEqual(got, issued) {
		t.Errorf("issued Message after %s = %+v; want unchanged %+v", verb.name, got, issued)
	}
	if verb.retired == "" {
		if after := l.held(t); !reflect.DeepEqual(after, held) {
			t.Errorf("Held Messages after resume = %+v; want carried unchanged %+v", after, held)
		}
		return
	}
	if got, want := lcLookup(t, c, "lc-2"), lcNotStarted(l.r.ID, "lc-2", verb.retired); !reflect.DeepEqual(got, want) {
		t.Errorf("lc-2 after %s = %+v; want %+v", verb.name, got, want)
	}
	if verb.name == "delete" {
		assertRowGone(t, l.killEnv, l.r.ID)
		return
	}
	unconfirmed := 0
	for _, m := range busyFacts(t, l.dbPath, l.r.ID).Messages {
		if m.Conversation != binding || m.Confirmed {
			continue
		}
		if unconfirmed++; m.Place != "closed" || m.CallerUUID.Valid || m.RequestID.Valid {
			t.Errorf("unconfirmed Message after reuse = %+v; want its custody closed with no pair", m)
		}
	}
	if unconfirmed != 1 {
		t.Errorf("%d unconfirmed Messages in the old conversation; want 1", unconfirmed)
	}
}
