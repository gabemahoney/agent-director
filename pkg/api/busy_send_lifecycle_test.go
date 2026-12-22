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
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/adminapi"
	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/inputdelivery"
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

// E12/E13/E14: Source exit is judged independently of the Target, on the
// actual issued-helper scope. No fake boolean stands in for physical exit.
func TestResumeFromSourceExit(t *testing.T) {
	t.Parallel()
	for _, scene := range []string{"gone", "earlier", "alive", "unknown", "uncovered", "scope_read"} {
		t.Run(scene, func(t *testing.T) {
			l := newLifecycleEnv(t, killRowSpec{State: store.StateWaiting, NoSession: true}, procfix.Gone())
			l.endBySessionEnd(t, l.r.killRow)
			if scene == "earlier" {
				if _, err := l.c.Resume(api.ResumeParams{InstanceID: l.r.ID, Delivery: ptr("busy_send")}); err != nil {
					t.Fatal(err)
				}
				for _, event := range []string{"SessionStart", "SessionEnd"} {
					if got := apitest.ApplyAgentHook(t, l.dbPath, l.r.ID, event, l.r.Spawn.SessionID); !got.Applied {
						t.Fatalf("%s: %+v", event, got)
					}
				}
				for _, session := range l.rec.Sessions(l.r.Socket) {
					for _, pane := range session.Panes {
						l.pc.Set(pane.PID, procfix.Gone())
					}
					adviceEndSession(t, l.rec, l.r.Socket, session.ID)
				}
			}
			a := l.seedResumeSource(t, l.r)
			switch scene {
			case "alive":
				l.pc.Set(lcHelper.PID, procfix.Alive(lcHelper.StartTime))
			case "unknown", "uncovered":
				l.pc.Set(lcHelper.PID, procfix.Unreadable())
			}
			if scene == "uncovered" {
				if err := apitest.SeedBusySendCoverage(l.dbPath, l.r.ID, store.BusySendNotCovered, store.BusySendNotCovered); err != nil {
					t.Fatal(err)
				}
			}
			w := &hookedResumeStore{st: l.st}
			if scene == "scope_read" {
				w.scopeErrID = l.r.ID
			}
			sourceScope := exitEvidenceFor(t, l.st, l.r.ID).Scope
			if scene == "earlier" {
				issuedEarlier := false
				for _, launch := range sourceScope.Launches {
					issuedEarlier = issuedEarlier || !launch.Current && launch.Issued && len(launch.Processes) > 0
				}
				if len(sourceScope.Launches) < 2 || !issuedEarlier {
					t.Fatalf("missing earlier Issued scope: %+v", sourceScope)
				}
			}
			reached := false
			w.beforeClaim = func(_ api.RowSnapshot, _ *store.BusySendExitEvidence, source *store.ResumeSource) {
				reached = true
				if source == nil || source.InstanceID != l.r.ID {
					t.Fatal("missing Source claim input")
				}
				if scene == "uncovered" {
					if source.Exit != nil {
						t.Error("uncovered Source acquired evidence")
					}
				} else if source.Exit == nil || !reflect.DeepEqual(source.Exit.Scope, sourceScope) {
					t.Errorf("Source evidence=%+v; want %+v", source.Exit, sourceScope)
				}
			}
			// Seed notes before installing the guard so the lazy table exists.
			if err := l.st.SetNotes(l.r.ID, "source notes"); err != nil {
				t.Fatal(err)
			}
			protectResumeSourceWrites(t, l.dbPath, l.r.ID)
			before := resumeImage(t, l.dbPath)
			sourceBefore := busyFacts(t, l.dbPath, l.r.ID)
			_, err := l.resumeWith(w, a.ID, api.ResumeParams{ResumeFrom: l.r.ID, Delivery: ptr("busy_send")})
			if scene == "gone" || scene == "earlier" || scene == "uncovered" {
				if err != nil || !reached {
					t.Fatalf("positive Source evidence: %v reached=%t", err, reached)
				}
			} else {
				if scene == "scope_read" {
					assertResumeFromError(t, err, "ErrInternal", nil)
				} else {
					assertResumeFromError(t, err, "ErrSpawnNotResumable", api.NotResumableDetails{Cause: "resume_from_launch_not_gone", ResumeFrom: l.r.ID})
					reason := "still runs"
					if scene == "unknown" {
						reason = "cannot be checked"
					}
					adviceAssertPhrase(t, err, fmt.Sprintf("an owned helper process (pid %d) of the agent's Launch %s", lcHelper.PID, reason))
					if errors.Is(err, api.ErrTmuxUnresponsive) || errors.Is(err, store.ErrBusySendExitNotEstablished) {
						t.Error("Source evidence refusal wrapped unrelated sentinel")
					}
				}
				assertResumeImage(t, l.dbPath, before)
				if reached || len(l.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
					t.Error("failed Source exit reached claim/create")
				}
			}
			if got := busyFacts(t, l.dbPath, l.r.ID); !reflect.DeepEqual(got, sourceBefore) {
				t.Error("adoption changed Source custody")
			}
		})
	}
}

// ET2: compare the two captured proofs at the real transaction boundary, then
// vary locked scope independently of RowSnapshot and of the holder/archive.
func TestResumeFromEvidenceTransfer(t *testing.T) {
	t.Parallel()
	for _, scene := range []string{"same", "scope_only", "launch_end", "newly_covered", "uncovered", "target_changed", "source_changed", "holder", "archive_fault", "no_old_session", "equal_session"} {
		t.Run(scene, func(t *testing.T) {
			e := newResumeEnv(t)
			// The coverage seeds below leave both Launches uncovered.
			folder := withNamedFolder(t.TempDir())
			a := e.seedRow(t, resumableSpec{NoSession: scene == "no_old_session", Opts: []apitest.SpawnOption{apitest.WithNoPreTrust(), folder}})
			b := e.seedSource(t, a, apitest.WithPID(resumableClaudePID+10))
			if scene == "launch_end" {
				b = e.seedRow(t, resumableSpec{State: store.StateWaiting, CWD: a.CWD, Opts: []apitest.SpawnOption{apitest.WithNoPreTrust(), apitest.WithPID(resumableClaudePID + 10), folder}})
				storefix.SeedRawLifecycleState(t, e.dbPath, b.ID, store.StateMissing)
			}
			if scene == "equal_session" {
				a = e.seedRow(t, resumableSpec{CWD: b.CWD, SessionID: b.SessionID, Opts: []apitest.SpawnOption{apitest.WithNoPreTrust(), folder}})
			}
			seedBusyCoveredConversation(t, e.dbPath, a.ID)
			if scene != "newly_covered" && scene != "uncovered" {
				seedBusyCoveredConversation(t, e.dbPath, b.ID)
			} else if err := apitest.SeedBusySendCoverage(e.dbPath, b.ID, store.BusySendNotCovered, store.BusySendNotCovered); err != nil {
				t.Fatal(err)
			}
			target, _ := e.st.GetSpawn(a.ID)
			source, _ := e.st.GetSpawn(b.ID)
			wantTarget := exitEvidenceFor(t, e.st, a.ID)
			wantSource := exitEvidenceFor(t, e.st, b.ID)
			before := resumeImage(t, e.dbPath)
			observed := false
			w := e.store
			w.beforeClaim = func(examined api.RowSnapshot, exit *store.BusySendExitEvidence, from *store.ResumeSource) {
				observed = true
				if examined != target.Snapshot || !reflect.DeepEqual(exit, wantTarget) {
					t.Errorf("Target snapshot/proof not transferred: %+v %+v", examined, exit)
				}
				if from == nil || from.InstanceID != b.ID || from.Snapshot != source.Snapshot || from.JSONLPath != b.JSONLPath {
					t.Fatalf("Source snapshot/pair not transferred: %+v", from)
				}
				if scene == "newly_covered" || scene == "uncovered" {
					if from.Exit != nil {
						t.Error("uncovered Source proof must be nil")
					}
				} else if !reflect.DeepEqual(from.Exit, wantSource) {
					t.Errorf("Source proof not transferred: %+v; want %+v", from.Exit, wantSource)
				}
				switch scene {
				case "scope_only":
					if ok, err := e.st.EstablishBusySendExit(*wantSource); err != nil || !ok {
						t.Fatalf("scope change=%v %v", ok, err)
					}
					now := exitEvidenceFor(t, e.st, b.ID).Scope
					if reflect.DeepEqual(now, wantSource.Scope) || len(now.Launches[0].Processes) <= len(wantSource.Scope.Launches[0].Processes) {
						t.Fatal("interleaving added no process")
					}
					// Locked Source evidence wins even over a newly competing holder.
					e.seedRow(t, resumableSpec{State: store.StatePending, SessionID: b.SessionID})
				case "launch_end":
					if ok, err := e.st.EndBusySendLaunch(b.ID, b.Identity.Token); err != nil || !ok || wantSource.Scope.Launches[0].Ended {
						t.Fatalf("Launch End did not change: %v %v", ok, err)
					}
				case "newly_covered":
					seedBusyCoveredConversation(t, e.dbPath, b.ID)
				case "target_changed":
					if err := e.st.SetParentID(a.ID, pendParent(t, e)); err != nil {
						t.Fatal(err)
					}
				case "source_changed":
					if err := e.st.SetParentID(b.ID, pendParent(t, e)); err != nil {
						t.Fatal(err)
					}
				case "holder":
					e.seedRow(t, resumableSpec{State: store.StatePending, SessionID: b.SessionID})
				case "archive_fault":
					storefix.InjectWriteFailure(t, e.dbPath, storefix.WriteFailReuseArchive, a.ID)
				}
				afterSource, _ := e.st.GetSpawn(b.ID)
				if scene != "source_changed" && afterSource.Snapshot != source.Snapshot {
					t.Error("scope-only interleaving changed Source RowSnapshot")
				}
				before = resumeImage(t, e.dbPath)
			}
			_, err := e.resume(a.ID, api.ResumeParams{ResumeFrom: b.ID, Delivery: ptr("busy_send")})
			if !observed {
				t.Fatal("did not reach evidence transfer")
			}
			want := ""
			var detail any
			switch scene {
			case "scope_only", "newly_covered", "source_changed":
				want = "ErrSpawnNotResumable"
				detail = api.NotResumableDetails{Cause: "resume_from_changed", ResumeFrom: b.ID}
			case "target_changed":
				want = "ErrSpawnNotResumable"
			case "archive_fault":
				want = "ErrInternal"
			case "holder":
				want = "ErrSessionInUse"
				h, _ := e.st.FindLiveSessionHolder(a.ID, b.SessionID)
				detail = api.SessionInUseDetails{SessionID: b.SessionID, HolderInstanceID: h.InstanceID, HolderState: h.State, ResumeFrom: b.ID}
			}
			if want != "" {
				assertResumeFromError(t, err, want, detail)
				assertResumeImage(t, e.dbPath, before)
				if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 || w.restores != 0 {
					t.Error("failed claim launched/restored")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				rstOneCreate(t, e)
			}
		})
	}
}

// SR-2.2/2.5/2.6 and confirmation fencing: matching old Source turns are
// real transcript bytes; acceptance and delivery reads use the real store.
func TestResumeFromCustodyAndTranscriptFence(t *testing.T) {
	t.Parallel()
	l := newLifecycleEnv(t, killRowSpec{State: store.StateWaiting, NoSession: true, Opts: []apitest.SpawnOption{apitest.WithNotes("source notes"), apitest.WithRawLabels(`{"team":"source"}`)}}, procfix.Gone())
	l.endBySessionEnd(t, l.r.killRow)
	name := seedRecordTemplate(t, apitest.TemplateFields{Agent: "claude", Delivery: ptr("busy_send")})
	a := l.seedResumeSource(t, l.r, apitest.WithRawNoPreTrust(0), apitest.WithNotes("target notes"), apitest.WithRawLabels(`{"team":"target"}`), apitest.WithRawAgentArgs(`["--resume","obsolete","--model","sonnet","obsolete prompt"]`), apitest.WithTemplateName(name), apitest.WithExtraEnv(map[string]string{"CLAUDE_CONFIG_DIR": l.r.Trust.dir, "TARGET_SETTING": "retained"}))
	seedBusyCovered(t, l.killEnv, a.ID)
	if err := apitest.SeedBusySendDefaults(l.dbPath, a.ID, store.BusySendAgentDefaults{SendMode: store.BusySendWaitTurn, Confirmed: true, ConfirmFromTranscripts: true}); err != nil {
		t.Fatal(err)
	}
	text := "identical old Source turn ✓"
	sample := inputdelivery.Launch{Capability: inputdelivery.Capability{SessionID: l.r.Spawn.SessionID}, Identity: inputdelivery.Identity{CWD: a.CWD}}
	body := string(store.RenderBusySendPromptBody([][]byte{[]byte(text)}))
	transcript := append(sqliteProofRecord(t, sample, body), '\n')
	if err := os.WriteFile(l.r.JSONLPath, transcript, 0600); err != nil {
		t.Fatal(err)
	}
	admitted := busyAdmit(t, l.c, api.SendKeysParams{InstanceID: a.ID, Text: text, CallerUUID: ptr(busyCaller), DeliveryRequestID: "adopted-held"})
	beforeTarget := busyFacts(t, l.dbPath, a.ID)
	beforeSource := busyFacts(t, l.dbPath, l.r.ID)
	protectResumeSourceWrites(t, l.dbPath, l.r.ID)
	l.rec.AfterCall(tmux.CallCreate, func(c tmuxfix.SocketCall, _ error) {
		created := rplSessionNamed(t, l.rec, c.Socket, a.Name)
		l.pc.Set(created.Panes[0].PID, procfix.Alive(apitest.LinuxProcStarttime))
	})
	res, err := l.c.Resume(api.ResumeParams{InstanceID: a.ID, ResumeFrom: l.r.ID, Delivery: ptr("busy_send"), ConfirmedDelivery: ptr(false), ConfirmFromTranscripts: ptr(true), Allow: []string{"Read(/test-notes/**)"}})
	if err != nil || res.InstanceID != a.ID || res.PreTrust != "ok" {
		t.Fatalf("adoption=%+v %v", res, err)
	}
	calls := l.rec.SocketCallsOf(tmux.CallCreate)
	if len(calls) != 1 {
		t.Fatalf("creates=%+v", calls)
	}
	c := calls[0]
	if c.InstanceID != a.ID || c.Cwd != a.CWD || !slices.Equal(apitest.ResumeSelectors(c.Command), []string{l.r.Spawn.SessionID}) || c.Envs["TARGET_SETTING"] != "retained" || c.Envs["AGENT_DIRECTOR_LABEL_TEAM"] != "target" {
		t.Errorf("Target launch composition=%+v", c)
	}
	if strings.Contains(strings.Join(c.Command, " "), "obsolete") || !slices.Contains(c.Command, "sonnet") {
		t.Errorf("Target replay arguments=%q", c.Command)
	}
	assertOwnedHooks(t, c, true)
	l.r.Trust.check(t, a.CWD, true, "Target pre-trust")
	row, err := l.c.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Notes == nil || *row.Notes != "target notes" || l.columns(t, a.ID).TemplateName != name {
		t.Errorf("Target metadata=%+v", row)
	}
	target := busyFacts(t, l.dbPath, a.ID)
	if target.Binding != beforeTarget.Binding || !reflect.DeepEqual(target.Messages, beforeTarget.Messages) {
		t.Error("adoption moved/replaced Target Held custody")
	}
	for _, conversation := range target.Conversations {
		if conversation.ID == target.Binding && (conversation.Defaults.Confirmed || !conversation.Defaults.ConfirmFromTranscripts || conversation.Defaults.SendMode != store.BusySendWaitTurn) {
			t.Errorf("Target defaults=%+v", conversation.Defaults)
		}
	}
	for range 2 {
		got := lcLookup(t, l.c, "adopted-held")
		if got.Class != "held" || got.Final || got.InstanceID != a.ID || got.RequestID != admitted.RequestID || got.Wait == nil || got.Wait.Reason != "agent_starting" {
			t.Errorf("old Source transcript confirmed Target Message: %+v", got)
		}
		busyAdmit(t, l.c, api.SendKeysParams{InstanceID: a.ID, Text: text, CallerUUID: ptr(busyCaller), DeliveryRequestID: "adopted-held", ConfirmedDelivery: ptr(true)})
	}
	// Leave the startup hold and issue through the actual covered Claude route.
	// The adopted file already contains the exact body the new wake will write.
	if started := apitest.ApplyAgentHook(t, l.dbPath, a.ID, "SessionStart", l.r.Spawn.SessionID, apitest.HookTranscript(l.r.JSONLPath, true)); !started.Applied {
		t.Fatalf("adopted SessionStart = %+v", started)
	}
	wake, _ := busyWake(t, l.killEnv, a.ID)
	row, err = l.c.Get(a.ID)
	if err != nil || row.State != store.StateWaiting || row.Delivery == nil || row.Delivery.HeldCount != 1 {
		t.Fatalf("ready Target = %+v, %v", row, err)
	}
	if row.DeliveryCapabilities == nil || row.DeliveryCapabilities.ConfirmFromTranscriptsCapability != api.ConfirmFromTranscriptsNotNeeded || row.DeliveryCapabilities.ConfirmFromTranscriptsReason != "hook_sighting_first" {
		t.Fatalf("covered Claude confirmation capability = %+v", row.DeliveryCapabilities)
	}
	// get-delivery reads the last stored wait; the eligible wake below proves
	// startup no longer blocks this Message and advances its Result.
	if got := lcLookup(t, l.c, "adopted-held"); got.Class != "held" || got.Final {
		t.Fatalf("old Source transcript confirmed before handover: %+v", got)
	}
	var output wakeBuffer
	if err := fireClaudeHook(t, l.killEnv, a.ID, l.r.Spawn.SessionID, "FileChanged", map[string]any{"file_path": wake, "event": "change"}, &output); !errors.Is(err, hook.ErrRewake) || output.String() != body {
		t.Fatalf("adopted wake = %v, body %q; want ErrRewake and %q", err, output.String(), body)
	}
	issued := busyFacts(t, l.dbPath, a.ID)
	if len(issued.Messages) != 1 || issued.Messages[0].ID != beforeTarget.Messages[0].ID || issued.Messages[0].Place != "issued" {
		t.Fatalf("adopted Message was not issued: %+v", issued.Messages)
	}
	result := lcLookup(t, l.c, "adopted-held")
	// An ordinary wake carries boundary-race exposure, which outranks the
	// no-receipt reason even for a confirmed Message.
	if result.Class != "sent_unconfirmed" || !result.Final || result.Reason != "wait_turn_raced" || result.EvidenceKind != nil || result.LaunchToken == nil || *result.LaunchToken != c.Token || result.SessionID != l.r.Spawn.SessionID {
		t.Fatalf("old Source transcript confirmed an eligible Target Message: %+v", result)
	}
	for range 2 {
		row, err = l.c.Get(a.ID)
		if err != nil || row.Delivery == nil || row.Delivery.AwaitingTurnStart != 1 || !reflect.DeepEqual(lcLookup(t, l.c, "adopted-held"), result) {
			t.Fatalf("old Source bytes supplied admission after issue: %+v, %v", row.Delivery, err)
		}
	}
	// The same session and exact body do not authorize an earlier Source
	// process to sight the Target's prompt. Only its current pane may do so.
	sourcePID, sourceStart, err := storefix.AgentHookParent(l.st, l.r.ID)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := l.st.RecordBusySendSighting(context.Background(), store.BusySendSighting{InstanceID: a.ID,
		Gate:      store.HookGate{Event: "UserPromptSubmit", ParentPID: sourcePID, ParentStart: sourceStart, SessionID: l.r.Spawn.SessionID},
		SessionID: l.r.Spawn.SessionID, Body: []byte(body), At: l.clock.Now()})
	if err != nil || stale.Outcome != store.BusySendSightingStale {
		t.Fatalf("old Source evidence admitted Target prompt: %+v, %v", stale, err)
	}
	if got := busyFacts(t, l.dbPath, a.ID); !reflect.DeepEqual(got, issued) {
		t.Fatal("old Source sighting changed Target custody")
	}
	if err := fireClaudeHook(t, l.killEnv, a.ID, l.r.Spawn.SessionID, "UserPromptSubmit", map[string]any{"prompt": claudeWakePrompt(body), "transcript_path": l.r.JSONLPath}, nil); err != nil {
		t.Fatal(err)
	}
	row, err = l.c.Get(a.ID)
	if err != nil || row.Delivery == nil || row.Delivery.AwaitingTurnStart != 0 {
		t.Fatalf("current Target sighting did not admit its prompt: %+v, %v", row.Delivery, err)
	}
	closed := busyFacts(t, l.dbPath, a.ID).Messages
	if len(closed) != 1 || closed[0].ID != beforeTarget.Messages[0].ID || closed[0].Place != "closed" || !reflect.DeepEqual(lcLookup(t, l.c, "adopted-held"), result) {
		t.Fatalf("current Target sighting did not close the same Message without inventing a receipt: %+v", closed)
	}
	if got := busyFacts(t, l.dbPath, l.r.ID); !reflect.DeepEqual(got, beforeSource) {
		t.Error("adoption/read changed Source custody")
	}
	source, err := api.Get(l.st, api.RelayView{}, l.r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if source.Delivery == nil || source.Delivery.HeldCount != 2 || source.Delivery.FirstWait == nil || source.Delivery.FirstWait.Reason != "launch_ended" {
		t.Errorf("Source Held wait=%+v", source.Delivery)
	}
	if got, err := os.ReadFile(l.r.JSONLPath); err != nil || !reflect.DeepEqual(got, transcript) {
		t.Error("adoption changed transcript")
	}
	l.assertNoInput(t)
}
