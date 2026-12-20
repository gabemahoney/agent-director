package api_test

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// seedRecordTemplate saves f as a Template under a new name in the templates
// directory of TestMain's HOME, for a row to record (apitest.WithTemplateName),
// removes it when t ends, and returns the name.
func seedRecordTemplate(t *testing.T, f apitest.TemplateFields) string {
	t.Helper()
	name := "resume-" + uuid.NewString()[:8]
	writeRecordTemplate(t, name, f)
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Join(mustTemplatesDir(t), name+".toml")) })
	return name
}

// writeRecordTemplate saves f as Template name, replacing what is there, as
// an operator's edit would.
func writeRecordTemplate(t *testing.T, name string, f apitest.TemplateFields) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(mustTemplatesDir(t), name+".toml")); err != nil {
		t.Fatal(err)
	}
	if _, err := apitest.SeedTemplate(mustTemplatesDir(t), name, apitest.TemplateBody(f)); err != nil {
		t.Fatal(err)
	}
}

// TestBusySendResumeDefaults (SR-1.4, SR-6.3; b.7ff SR-4.4, SR-5.2): a covered
// resume's Agent Default overrides, steer_turn included, become the
// conversation's only when its Launch is published, by its creator or by a
// later adoption, over the published values: an explicit false replaces true
// (confirmed_delivery, confirm_from_transcripts) and an omitted value is kept.
// The Template on record, whose busy_send keeps the record whether or not the
// call states it, gives none of its own. Until then get and admission use the
// published values, and a failed creation never applies them. A Message
// admitted while the launch was being created keeps its Result, sequence,
// reservation and Send Mode whether the creation fails or publishes; once a
// steer_turn default publishes, a send takes it unless it names wait_turn. A
// resume switching to typed leaves the same published record, defaults and
// Message after a failed creation, which abandons its candidate record, and
// after an uncertain one, which keeps it until an adoption publishes it and
// ends that Message not_started delivery_switched.
func TestBusySendResumeDefaults(t *testing.T) {
	t.Parallel()
	const published = `{"send_mode":"wait_turn","confirmed_delivery":true,"confirm_from_transcripts":true}`
	setup := func(t *testing.T) (*killEnv, *api.Client, resumeRow) {
		t.Helper()
		e := newKillEnv(t)
		c, _ := e.client(t)
		r := e.seedResumable(t, time.Hour, agentGone, apitest.WithTemplateName(seedRecordTemplate(t, apitest.TemplateFields{
			Delivery: ptr("busy_send"), SendMode: ptr("steer_turn"), ConfirmedDelivery: ptr(false), ConfirmFromTranscripts: ptr(false)})))
		seedBusyCovered(t, e, r.ID)
		if err := apitest.SeedBusySendDefaults(e.dbPath, r.ID, store.BusySendAgentDefaults{SendMode: store.BusySendWaitTurn,
			Confirmed: true, ConfirmFromTranscripts: true}); err != nil {
			t.Fatal(err)
		}
		return e, c, r
	}
	resume := func(e *killEnv, p api.ResumeParams) error {
		cfg := config.Default()
		cfg.Tmux = e.cfg
		_, err := api.Resume(e.st, e.rec, e.pc, cfg, e.storeID, e.clock.Now, nil, p)
		return err
	}
	defaults := func(t *testing.T, e *killEnv, id string) string {
		t.Helper()
		out, err := api.Get(e.reads(), api.RelayView{}, id)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := jsonField(t, out, "agent_defaults")
		return string(raw)
	}
	// admitWhileCreating admits, as the creation returns, a Message naming
	// only its pair, which the published default confirms.
	admitWhileCreating := func(t *testing.T, e *killEnv, c *api.Client, id string) *api.DeliveryResult {
		t.Helper()
		var pending api.DeliveryResult
		adviceOnceAfter(e.rec, tmux.CallCreate, func() {
			if got := defaults(t, e, id); got != published {
				t.Errorf("agent_defaults while the resume is pending = %s; want the published %s", got, published)
			}
			pending = busyAdmit(t, c, api.SendKeysParams{InstanceID: id, Text: "while starting", CallerUUID: ptr(busyCaller), DeliveryRequestID: "p-1"})
		})
		return &pending
	}
	// assertKept fails unless that Message is still Held, owned, reserved and
	// wait_turn in the published conversation, its Result as admitted but waiting wait:
	// agent_starting while a Launch is starting, launch_ended once a failed
	// creation's restoration finished the row again.
	assertKept := func(t *testing.T, e *killEnv, c *api.Client, id string, pending api.DeliveryResult, wait string) {
		t.Helper()
		if pending.RequestID != "p-1" || pending.Wait == nil || pending.Wait.Reason != "agent_starting" {
			t.Errorf("Result admitted while pending = %+v; want p-1 waiting agent_starting", pending)
		}
		got, err := c.GetDelivery(api.GetDeliveryParams{CallerUUID: busyCaller, DeliveryRequestID: "p-1"})
		want := pending
		if want.Wait != nil && want.Wait.Reason != wait && got.Result != nil && got.Result.Wait != nil {
			want.Reason, want.Wait = wait, &api.DeliveryWait{Reason: wait, Since: got.Result.Wait.Since}
		}
		if err != nil || got.Result == nil || !reflect.DeepEqual(*got.Result, want) {
			t.Errorf("GetDelivery(p-1) = %+v, %v; want %+v", got, err, want)
		}
		facts := busyFacts(t, e.dbPath, id)
		for _, conv := range facts.Conversations {
			if conv.ID == facts.Binding && (conv.AcceptedSeq != 1 || conv.ReservedCount != 1 || len(facts.Messages) != 1 ||
				facts.Messages[0].Place != "held" || !facts.Messages[0].Confirmed || facts.Messages[0].SendMode != "wait_turn") {
				t.Errorf("published conversation %+v, Messages %+v; want the confirmed wait_turn Message kept Held and reserved", conv, facts.Messages)
			}
		}
	}

	// assertPrior fails unless prior's record is still the published one and
	// a switch's candidate record, the only other, is in publication state.
	assertPrior := func(t *testing.T, e *killEnv, id string, prior apitest.BusySendFacts, switched bool, state string) {
		t.Helper()
		assertBusyProjection(t, e.dbPath, id, prior)
		facts, others := busyFacts(t, e.dbPath, id), 0
		for _, conv := range facts.Conversations {
			if conv.ID != prior.Binding {
				if others++; conv.Publication != state || conv.Coverage != string(store.BusySendNotCovered) {
					t.Errorf("candidate record %+v; want it %s, not covered", conv, state)
				}
			}
		}
		if want := map[bool]int{false: 0, true: 1}[switched]; others != want {
			t.Errorf("%d records besides the published one; want %d", others, want)
		}
	}
	for _, tc := range []struct {
		name     string
		p        api.ResumeParams
		switched bool
	}{
		{"failed creation", api.ResumeParams{Delivery: ptr("busy_send"), SendMode: ptr("steer_turn"), ConfirmedDelivery: ptr(false), ConfirmFromTranscripts: ptr(false)}, false},
		{"failed switch to typed", api.ResumeParams{Delivery: ptr("typed")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, c, r := setup(t)
			prior := busyFacts(t, e.dbPath, r.ID)
			e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailUnavailable, ExitStatus: 1, Times: 1}, tmux.CallCreate)
			pending := admitWhileCreating(t, e, c, r.ID)
			p := tc.p
			p.InstanceID = r.ID
			err := resume(e, p)
			assertOneSentinel(t, err, api.ErrTmuxNotAvailable)
			coverage := store.BusySendCovered
			if tc.switched {
				coverage = store.BusySendNotCovered
			}
			assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "failed", coverage)
			assertPrior(t, e, r.ID, prior, tc.switched, string(store.BusySendAbandoned))
			if got := defaults(t, e, r.ID); got != published {
				t.Errorf("agent_defaults after a failed resume = %s; want the published %s", got, published)
			}
			assertKept(t, e, c, r.ID, *pending, "launch_ended")
		})
	}
	t.Run("published by its creator", func(t *testing.T) {
		t.Parallel()
		e, c, r := setup(t)
		pending := admitWhileCreating(t, e, c, r.ID)
		if err := resume(e, api.ResumeParams{InstanceID: r.ID, Allow: []string{"Read(/notes/defaults)"}, SendMode: ptr("steer_turn"), ConfirmedDelivery: ptr(false)}); err != nil {
			t.Fatal(err)
		}
		// confirm_from_transcripts stays the saved true, not the Template's false.
		if got, want := defaults(t, e, r.ID), `{"send_mode":"steer_turn","confirmed_delivery":false,"confirm_from_transcripts":true}`; got != want {
			t.Errorf("agent_defaults after publication = %s; want %s", got, want)
		}
		creates := e.rec.SocketCallsOf(tmux.CallCreate)
		var settings struct{ Permissions struct{ Allow []string } }
		if len(creates) != 1 {
			t.Fatalf("creates = %+v", creates)
		}
		if err := json.Unmarshal([]byte(creates[0].Command[4]), &settings); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(settings.Permissions.Allow, []string{"Read(/notes/defaults)"}) {
			t.Fatalf("allow lost alongside Agent Defaults: %+v", settings)
		}
		// Confirm From Transcripts on changes no capability (SR-4.5; E5 decision 4).
		if out, err := api.Get(e.reads(), api.RelayView{}, r.ID); err != nil {
			t.Fatal(err)
		} else if raw, _ := jsonField(t, out, "delivery_capabilities"); string(raw) != busyCapabilitiesJSON {
			t.Errorf("delivery_capabilities with confirm_from_transcripts on = %s; want %s", raw, busyCapabilitiesJSON)
		}
		assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "current", store.BusySendCovered)
		assertKept(t, e, c, r.ID, *pending, "agent_starting")
		// Unconfirmed now by default: a Caller UUID alone is malformed.
		_, err := c.SendKeys(api.SendKeysParams{InstanceID: r.ID, Text: "after", CallerUUID: ptr(busyCaller)})
		assertOneName(t, err, "ErrInvalidFlags")
		if after := busyAdmit(t, c, api.SendKeysParams{InstanceID: r.ID, Text: "after"}); after.CallerUUID != "" || after.RequestID != "" {
			t.Errorf("send after publication = %+v; want an unconfirmed Result", after)
		}
		busyAdmit(t, c, api.SendKeysParams{InstanceID: r.ID, Text: "named", SendMode: ptr("wait_turn")})
		var modes []string
		for _, m := range busyFacts(t, e.dbPath, r.ID).Messages {
			modes = append(modes, m.SendMode)
		}
		if want := []string{"wait_turn", "steer_turn", "wait_turn"}; !reflect.DeepEqual(modes, want) {
			t.Errorf("Send Modes kept = %q; want %q: the earlier Message's, the new default, the named one", modes, want)
		}
	})
	// adopt publishes r's uncertain candidate as a later guarded adoption of
	// the created pane does.
	adopt := func(t *testing.T, e *killEnv, r resumeRow) {
		t.Helper()
		creates := e.rec.SocketCallsOf(tmux.CallCreate)
		created := rplSessionNamed(t, e.rec, r.Socket, storedFormOf(r.Name))
		srv, _ := e.rec.Server(r.Socket)
		row, err := e.st.GetSpawn(r.ID)
		if err != nil || len(creates) != 1 {
			t.Fatalf("row %v, creates %+v", err, creates)
		}
		identity := store.LaunchIdentity{Token: creates[0].Token, Socket: r.Socket, ServerPID: srv.PID, ServerStart: srv.Start,
			ServerStarttime: apitest.LinuxProcStarttime, PaneID: created.Panes[0].ID, PanePID: created.Panes[0].PID,
			PaneStarttime: apitest.DarwinProcStarttime}
		if res, err := e.st.AdoptIdentityIfUnchanged(r.ID, row.Snapshot, identity); err != nil || res != store.CondApplied {
			t.Fatalf("adoption = %v, %v", res, err)
		}
	}
	t.Run("uncertain creation published by adoption", func(t *testing.T) {
		t.Parallel()
		e, _, r := setup(t)
		e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailTimeout, Applied: true, Times: 1}, tmux.CallCreate)
		err := resume(e, api.ResumeParams{InstanceID: r.ID, ConfirmFromTranscripts: ptr(false)})
		assertOneSentinel(t, err, api.ErrTmuxUnresponsive)
		assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "uncertain", store.BusySendCovered)
		if got := defaults(t, e, r.ID); got != published {
			t.Errorf("agent_defaults after an uncertain resume = %s; want the published %s", got, published)
		}
		adopt(t, e, r)
		assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "current", store.BusySendCovered)
		// send_mode and confirmed_delivery stay the saved ones, not the Template's.
		if got, want := defaults(t, e, r.ID), `{"send_mode":"wait_turn","confirmed_delivery":true,"confirm_from_transcripts":false}`; got != want {
			t.Errorf("agent_defaults after adoption = %s; want %s", got, want)
		}
	})
	t.Run("uncertain switch to typed published by adoption", func(t *testing.T) {
		t.Parallel()
		e, c, r := setup(t)
		prior := busyFacts(t, e.dbPath, r.ID)
		e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailTimeout, Applied: true, Times: 1}, tmux.CallCreate)
		pending := admitWhileCreating(t, e, c, r.ID)
		err := resume(e, api.ResumeParams{InstanceID: r.ID, Delivery: ptr("typed")})
		assertOneSentinel(t, err, api.ErrTmuxUnresponsive)
		assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "uncertain", store.BusySendNotCovered)
		assertPrior(t, e, r.ID, prior, true, string(store.BusySendCandidate))
		if got := defaults(t, e, r.ID); got != published {
			t.Errorf("agent_defaults after an uncertain switch = %s; want the published %s", got, published)
		}
		assertKept(t, e, c, r.ID, *pending, "agent_starting")

		adopt(t, e, r)
		assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "current", store.BusySendNotCovered)
		facts := busyFacts(t, e.dbPath, r.ID)
		for _, conv := range facts.Conversations {
			if conv.ID == prior.Binding && (conv.Publication != "retired" || conv.RetiredReason.String != "conversation_replaced" || conv.ReplacedBy.String != facts.Binding) {
				t.Errorf("earlier record %+v; want it retired conversation_replaced by %s", conv, facts.Binding)
			}
		}
		if facts.Binding == prior.Binding || facts.Coverage != store.BusySendNotCovered {
			t.Errorf("row bound to %s, coverage %s; want a new not_covered record", facts.Binding, facts.Coverage)
		}
		if got, want := lcLookup(t, c, "p-1"), lcNotStarted(r.ID, "p-1", "delivery_switched"); !reflect.DeepEqual(got, want) {
			t.Errorf("p-1 after the switch = %+v; want %+v", got, want)
		}
		if got := defaults(t, e, r.ID); got != "" {
			t.Errorf("agent_defaults after the switch = %s; want none", got)
		}
	})
}

// A successful delivery switch keeps the caller's Notes out of its new launch.
func TestBusySendResumeSwitchNotes(t *testing.T) {
	// Serial: it owns HOME and checks every newly appended trail record.
	home := withTempHome(t)
	e := newKillEnv(t)
	r := e.seedResumable(t, time.Hour, agentGone, apitest.WithBusySendCapabilities(nil), apitest.WithNotes(notesPrivacyMarker+"\n雪"))
	c, logs := e.client(t)
	assertSpawnNotes(t, c, r.ID, notesPrivacyMarker+"\n雪")
	prior := busyFacts(t, e.dbPath, r.ID)
	if prior.Coverage != store.BusySendNotCovered {
		t.Fatalf("resume fixture was not typed: %+v", prior)
	}
	mark := trailMark(t)
	// b.oxn SR-11.2: commit after examination, before the guarded switch move.
	changed := notesPrivacyMarker + " changed before move\n雪"
	w := &hookedResumeStore{st: e.st}
	changedBeforeMove, sawCandidate := false, false
	var examinedVersion int64
	w.afterExamination(func() {
		before := e.columns(t, r.ID).RowVersion
		examinedVersion = before.(int64)
		if _, err := setNotesQuiet(t, c, e.rec, logs, api.SetNotesParams{InstanceID: r.ID, Notes: &changed}); err != nil {
			t.Fatal(err)
		}
		if e.columns(t, r.ID).RowVersion != before {
			t.Fatal("Notes advanced the examined row_version before resume move")
		}
		changedBeforeMove = true
	})
	w.afterMove(func() {
		sawCandidate = true
		if !changedBeforeMove || e.columns(t, r.ID).State != store.StatePending {
			t.Fatal("switch did not move after the Notes commit")
		}
		if e.columns(t, r.ID).RowVersion != examinedVersion+1 {
			t.Fatal("switch move did not make its own normal row_version advance")
		}
		assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "candidate", store.BusySendCovered)
		assertChangedNotes(t, c, r.ID, changed)
	})
	cfg := config.Default()
	cfg.Tmux = e.cfg
	if _, err := api.Resume(w, e.rec, e.pc, cfg, e.storeID, e.clock.Now, log.New(logs, "", 0), api.ResumeParams{InstanceID: r.ID, Delivery: ptr("busy_send")}); err != nil {
		t.Fatal(err)
	}
	if !sawCandidate {
		t.Fatal("switch never exposed its pending candidate")
	}
	facts := busyFacts(t, e.dbPath, r.ID)
	if facts.Binding == prior.Binding || facts.Coverage != store.BusySendCovered {
		t.Fatal("resume did not switch delivery and publish a new conversation")
	}
	creates := e.rec.SocketCallsOf(tmux.CallCreate)
	if len(creates) != 1 {
		t.Fatalf("resume made %d create calls", len(creates))
	}
	assertOwnedHooks(t, creates[0], true)
	assertChangedNotes(t, c, r.ID, changed)
	if len(ptRecords(t, mark, "ad.resume.moved_to_pending", r.ID)) != 1 {
		t.Fatal("resume did not emit its move event")
	}
	stderr := &wakeBuffer{}
	if err := fireClaudeHook(t, e, r.ID, r.Spawn.SessionID, "PostToolUse", map[string]any{"tool_name": "Read", "tool_input": map[string]any{}}, stderr); err != nil {
		t.Fatal(err)
	}
	if len(ptRecords(t, mark, "ad.hook.fired", r.ID)) != 1 {
		t.Fatal("resumed launch did not execute the observed hook")
	}
	assertChangedNotes(t, c, r.ID, changed)
	assertNotesPrivate(t, e.rec, []string{adConfigDir(home), r.Trust.dir}, mark, logs.String(), stderr.String())
}

// b.oxn: a pending switch owns separate Notes; failed creation abandons them.
func TestSetNotesPendingSwitch(t *testing.T) {
	// Serial: it owns HOME and checks the entire trail around Notes calls.
	home := withTempHome(t)
	for _, text := range []string{notesPrivacyMarker + " candidate", ""} {
		for _, fail := range []bool{false, true} {
			name := "replace"
			if text == "" {
				name = "clear"
			}
			if fail {
				name += "/restore"
			} else {
				name += "/publish"
			}
			t.Run(name, func(t *testing.T) {
				e := newKillEnv(t)
				r := e.seedResumable(t, time.Hour, agentGone, apitest.WithNotes("old published"))
				seedBusyCovered(t, e, r.ID)
				c, logs := e.client(t)
				prior := busyFacts(t, e.dbPath, r.ID)
				w := &hookedResumeStore{st: e.st}
				candidate := ""
				w.afterMove(func() {
					if e.columns(t, r.ID).State != store.StatePending {
						t.Fatal("switch did not move")
					}
					assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "candidate", store.BusySendNotCovered)
					for _, conv := range busyFacts(t, e.dbPath, r.ID).Conversations {
						if conv.ID != prior.Binding && conv.Publication == string(store.BusySendCandidate) {
							candidate = conv.ID
						}
					}
					if candidate == "" {
						t.Fatal("resume did not stage a separate candidate conversation")
					}
					if _, err := setNotesQuiet(t, c, e.rec, logs, api.SetNotesParams{InstanceID: r.ID, Notes: &text}); err != nil {
						t.Fatal(err)
					}
					assertChangedNotes(t, c, r.ID, text)
				})
				if fail {
					e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailUnavailable, ExitStatus: 1, Times: 1}, tmux.CallCreate)
				}
				mark := trailMark(t)
				cfg := config.Default()
				cfg.Tmux = e.cfg
				_, err := api.Resume(w, e.rec, e.pc, cfg, e.storeID, e.clock.Now, log.New(logs, "", 0), api.ResumeParams{InstanceID: r.ID, Delivery: ptr("typed")})
				if candidate == "" {
					t.Fatal("pending switch was not observed")
				}
				facts := busyFacts(t, e.dbPath, r.ID)
				want := text
				if fail {
					assertOneSentinel(t, err, api.ErrTmuxNotAvailable)
					want = "old published"
					if w.restores != 1 || facts.Binding != prior.Binding || e.columns(t, r.ID).State != store.StateEnded {
						t.Fatal("switch did not execute its guarded restore")
					}
				} else {
					if err != nil || facts.Binding != candidate || facts.Coverage != store.BusySendNotCovered {
						t.Fatalf("switch did not publish candidate: %v", err)
					}
					assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "current", store.BusySendNotCovered)
				}
				assertChangedNotes(t, c, r.ID, want)
				assertNotesPrivate(t, e.rec, []string{adConfigDir(home), r.Trust.dir}, mark, logs.String(), fmt.Sprint(err))
			})
		}
	}
}

// TestBusySendResumeSwitchDefaults (b.7ff SR-5.3, SR-3.5, SR-4.2): a typed
// Claude row's resume with delivery busy_send on the call switches it to a
// covered record, its Launch given busy send's owned hooks, whose Agent
// Defaults are the call's over the Template on record's over the
// out-of-the-box values, an explicit false kept; a Template on record that no
// longer exists, or none on record, gives none. The Template on record stays
// the row's. A Codex row's resume reads no Template on record, even an
// unreadable one, and keeps its record.
func TestBusySendResumeSwitchDefaults(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, template string // the Template on record: "full", "gone", "malformed" or "" for none
		codex          bool
		p              api.ResumeParams
		want           *store.BusySendAgentDefaults // nil: no switch
	}{
		{name: "call over Template over out of box", template: "full", p: api.ResumeParams{Delivery: ptr("busy_send"), ConfirmedDelivery: ptr(false)},
			want: &store.BusySendAgentDefaults{SendMode: store.BusySendSteerTurn, Confirmed: false, ConfirmFromTranscripts: true}},
		{name: "Template gone", template: "gone", p: api.ResumeParams{Delivery: ptr("busy_send"), ConfirmFromTranscripts: ptr(true)},
			want: &store.BusySendAgentDefaults{SendMode: store.BusySendWaitTurn, ConfirmFromTranscripts: true}},
		{name: "no Template on record", p: api.ResumeParams{Delivery: ptr("busy_send")}, want: &store.BusySendOutOfBoxDefaults},
		{name: "Codex reads no Template", template: "malformed", codex: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name := ""
			switch tc.template {
			case "full":
				name = seedRecordTemplate(t, apitest.TemplateFields{Delivery: ptr("busy_send"), SendMode: ptr("steer_turn"),
					ConfirmedDelivery: ptr(true), ConfirmFromTranscripts: ptr(true)})
			case "gone":
				name = "resume-gone-" + uuid.NewString()[:8]
			case "malformed":
				name = seedRecordTemplate(t, apitest.TemplateFields{Delivery: ptr("")})
			}
			e := newKillEnv(t)
			var r resumeRow
			if tc.codex {
				e.rowAgent = "codex"
				r = e.seedResumableRow(t, e.resumableSpec(rlkSettled(e), agentNotRecorded, apitest.WithTemplateName(name)))
			} else {
				r = e.seedResumable(t, time.Hour, agentGone, apitest.WithTemplateName(name), apitest.WithBusySendCapabilities(nil))
			}
			prior, before := busyFacts(t, e.dbPath, r.ID), e.columns(t, r.ID)
			if _, err := e.resumeWith(e.st, r.ID, tc.p); err != nil {
				t.Fatalf("resume: %v", err)
			}
			facts := busyFacts(t, e.dbPath, r.ID)
			if after := e.columns(t, r.ID); after.TemplateName != before.TemplateName || after.State != store.StatePending {
				t.Errorf("row after = %+v; want pending, its Template on record %v kept", after, before.TemplateName)
			}
			if tc.want == nil {
				if facts.Binding != prior.Binding || facts.Coverage != prior.Coverage {
					t.Errorf("Codex resume record %s %s; want its record %s %s kept", facts.Binding, facts.Coverage, prior.Binding, prior.Coverage)
				}
				return
			}
			assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "current", store.BusySendCovered)
			creates := e.rec.SocketCallsOf(tmux.CallCreate)
			if len(creates) != 1 {
				t.Fatalf("creates = %+v; want one", creates)
			}
			assertOwnedHooks(t, creates[0], true)
			for _, conv := range facts.Conversations {
				if conv.ID == facts.Binding && (conv.ID == prior.Binding || conv.Provider != "claude" || conv.Defaults != *tc.want) {
					t.Errorf("published record %+v; want a new claude record with Agent Defaults %+v", conv, *tc.want)
				}
			}
		})
	}
}

// TestBusySendCoveredLaunchDefaults (SR-1.4, SR-9.2; carried from Task
// t2.xis.oo.tc's product review): make-template saves a Claude template's
// steer_turn as the encoder writes it, and a covered (Claude) fresh spawn and
// reuse resolve each Agent Default from the call, then that template, then
// the out-of-the-box value: the template's steer_turn unless the call names
// wait_turn, and an explicit false kept over the template's true.
func TestBusySendCoveredLaunchDefaults(t *testing.T) {
	// Serial: it sets HOME with t.Setenv.
	t.Setenv("HOME", t.TempDir())
	on, steer := true, "steer_turn"
	e := newKillEnv(t)
	c := e.busyClient(t)
	if _, err := c.MakeTemplate(api.MakeTemplateParams{Delivery: ptr("busy_send"), Name: "covered", Agent: "claude", SendMode: &steer, ConfirmedDelivery: &on,
		ConfirmFromTranscripts: &on}); err != nil {
		t.Fatal(err)
	}
	body := apitest.TemplateBody(apitest.TemplateFields{Delivery: ptr("busy_send"), Agent: "claude", SendMode: &steer, ConfirmedDelivery: &on, ConfirmFromTranscripts: &on})
	if raw, err := os.ReadFile(filepath.Join(mustTemplatesDir(t), "covered.toml")); err != nil || string(raw) != body {
		t.Errorf("saved template = %q, %v; want %q", raw, err, body)
	}
	published := func(t *testing.T, id string) store.BusySendAgentDefaults {
		t.Helper()
		facts := busyFacts(t, e.dbPath, id)
		for _, c := range facts.Conversations {
			if c.ID == facts.Binding {
				return c.Defaults
			}
		}
		t.Fatalf("%s has no published conversation: %+v", id, facts)
		return store.BusySendAgentDefaults{}
	}
	for _, tc := range []struct {
		name  string
		reuse bool
		mode  *string // the call's send_mode
		want  store.BusySendMode
	}{
		{"fresh spawn", false, nil, store.BusySendSteerTurn},
		{"reuse", true, nil, store.BusySendSteerTurn},
		{"fresh spawn naming wait_turn", false, ptr("wait_turn"), store.BusySendWaitTurn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := api.SpawnParams{Delivery: ptr("busy_send"), Agent: "claude", CWD: t.TempDir(), NoPreTrust: true}
			if tc.reuse {
				p = reuseParams(t, e.seedReusable(t, agentGone, reuseRowSpec{}), reuseRequest{})
			}
			p.Template, p.SendMode, p.ConfirmedDelivery = "covered", tc.mode, ptr(false)
			res, err := c.Spawn(p)
			if err != nil {
				t.Fatal(err)
			}
			want := store.BusySendAgentDefaults{SendMode: tc.want, Confirmed: false, ConfirmFromTranscripts: true}
			if got := published(t, res.InstanceID); got != want {
				t.Errorf("published Agent Defaults = %+v; want %+v", got, want)
			}
		})
	}
}
