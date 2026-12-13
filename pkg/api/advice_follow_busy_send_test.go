package api_test

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/resumedelegate"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// B26 (b.7ff): "state delivery as busy_send or typed ...; nothing was written
// or launched". Each omitted source shares its refusal and literal recovery.
func TestAdviceFollow_B26_DeliveryMissingResumeSources(t *testing.T) {
	// Serial: scratch HOME and whole-trail snapshots.
	adviceAssertManifest(t, "resume", "", "Claude needs delivery busy_send/typed via call/recorded Template.")
	adviceAssertManifest(t, "resume", "delivery", "None on record, missing or without delivery: ErrDeliveryMissing before writes/launch; state it on the call, or in that Template when applicable.")
	adviceAssertGoDoc(t, "resume.go", "Resume", "With no setting (no Template on record, one deleted or renamed, or one without delivery), ErrDeliveryMissing refuses before writes or launch: state delivery as busy_send or typed in the recorded Template or on the call (on the call with no Template on record).")
	for _, tc := range []struct {
		name, source, agent, delivery string
		typed, templateFix            bool
	}{
		{name: "pre-release NULL Template", agent: "claude", delivery: "busy_send"},
		{name: "legacy empty agent typed", agent: "", typed: true, delivery: "typed"},
		{name: "deleted", source: "deleted", agent: "claude", delivery: "busy_send"},
		{name: "renamed typed", source: "renamed", agent: "", typed: true, delivery: "typed"},
		{name: "stripped/call", source: "stripped", agent: "claude", delivery: "busy_send"},
		{name: "stripped/Template", source: "stripped", agent: "", typed: true, delivery: "typed", templateFix: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			name := ""
			fields := apitest.TemplateFields{Delivery: ptr("busy_send")}
			if tc.source != "" {
				name = seedRecordTemplate(t, fields)
				path := filepath.Join(mustTemplatesDir(t), name+".toml")
				switch tc.source {
				case "deleted":
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				case "renamed":
					if err := os.Rename(path, path+".renamed"); err != nil {
						t.Fatal(err)
					}
				case "stripped":
					fields.Delivery = nil
					writeRecordTemplate(t, name, fields)
				}
			}
			opts := []apitest.SpawnOption{apitest.WithTemplateName(name), apitest.WithAgent(tc.agent)}
			if tc.typed {
				opts = append(opts, apitest.WithBusySendCapabilities(nil))
			}
			var e *killEnv
			var r resumeRow
			var lifecycle *lcEnv
			var issued, held api.DeliveryResult
			if tc.name == "pre-release NULL Template" {
				lifecycle = newLifecycleEnv(t, killRowSpec{State: store.StateWaiting, NoSession: true, Opts: opts}, procfix.Gone())
				e, r = lifecycle.killEnv, lifecycle.r
				if err := apitest.SeedBusySendDefaults(e.dbPath, r.ID, store.BusySendAgentDefaults{SendMode: store.BusySendSteerTurn,
					Confirmed: true, ConfirmFromTranscripts: true}); err != nil {
					t.Fatal(err)
				}
				e.endBySessionEnd(t, r.killRow)
				issued, held = lcLookup(t, lifecycle.c, "lc-0"), lcLookup(t, lifecycle.c, "lc-2")
				if !issued.Final || held.Class != "held" || held.Final || held.Wait == nil || len(lifecycle.held(t)) != 2 {
					t.Fatalf("arrangement: terminal %+v, confirmed Held %+v, Messages %+v; want Final and two Held", issued, held, lifecycle.held(t))
				}
			} else {
				e = newKillEnv(t)
				r = e.seedResumable(t, time.Hour, agentGone, opts...)
			}
			assertResultsUnchanged := func() {
				if lifecycle == nil {
					return
				}
				for _, want := range []api.DeliveryResult{issued, held} {
					if got := lcLookup(t, lifecycle.c, want.RequestID); !reflect.DeepEqual(got, want) {
						t.Errorf("refusal changed Result %s: %+v; want %+v", want.RequestID, got, want)
					}
				}
			}
			w := &hookedResumeStore{st: e.st}
			reads := 0
			w.afterExamination(func() { reads++ })
			w.failMove(nil)
			w.failPublication(nil)
			p := api.ResumeParams{InstanceID: r.ID}
			// Missing wins over defaults, even explicit false on a typed row.
			ordered := p
			ordered.ConfirmedDelivery = ptr(false)
			before := e.snapshotBusy(t, "resume", r)
			files := delegateFiles(t, os.Getenv("HOME"))
			templates := snapshotTrees(t, []string{mustTemplatesDir(t)})
			_, err := e.resumeWith(w, r.ID, ordered)
			assertDeliveryMissing(t, err, name != "")
			assertResultsUnchanged()
			e.assertBusyRefusedAs(t, before, "", "ErrDeliveryMissing")
			if reads != 1 || w.moveToken != "" || w.publications != 0 {
				t.Fatalf("binding reads %d, move token %q, publications %d; want 1, empty, 0", reads, w.moveToken, w.publications)
			}
			// The recoverable flow has otherwise-valid inputs, unchanged on retry.
			_, err = e.resumeWith(e.st, r.ID, p)
			assertDeliveryMissing(t, err, name != "")
			assertResultsUnchanged()
			e.assertBusyRefusedAs(t, before, "", "ErrDeliveryMissing")
			if got := delegateFiles(t, os.Getenv("HOME")); !reflect.DeepEqual(got, files) {
				t.Error("missing delivery changed launch or Template files")
			}
			if tc.agent == "" {
				// v9BackfillSQL migrates empty agents to claude; recover that reachable spelling.
				r = e.seedResumable(t, time.Hour, agentGone, append(opts, apitest.WithAgent("claude"))...)
				p.InstanceID = r.ID
				before = e.snapshotBusy(t, "resume", r)
				_, err = e.resumeWith(e.st, r.ID, p)
				assertDeliveryMissing(t, err, name != "")
				assertResultsUnchanged()
				e.assertBusyRefusedAs(t, before, "", "ErrDeliveryMissing")
			}
			if tc.templateFix {
				fields.Delivery = ptr(tc.delivery)
				writeRecordTemplate(t, name, fields)
			} else {
				p.Delivery = ptr(tc.delivery)
			}
			if _, err := e.resumeWith(e.st, r.ID, p); err != nil {
				t.Fatalf("literal recovery: %v", err)
			}
			want := store.BusySendNotCovered
			if tc.delivery == "busy_send" {
				want = store.BusySendCovered
			}
			if facts := busyFacts(t, e.dbPath, r.ID); facts.Coverage != want {
				t.Errorf("recovered coverage = %s; want %s", facts.Coverage, want)
			}
			if row := e.columns(t, r.ID); row.TemplateName != before.cols.TemplateName {
				t.Errorf("call recovery saved a Template link: %v; want %v", row.TemplateName, before.cols.TemplateName)
			}
			if !tc.templateFix {
				if got := snapshotTrees(t, []string{mustTemplatesDir(t)}); !reflect.DeepEqual(got, templates) {
					// Launch files may change, but no recovery rewrites a Template.
					t.Error("call recovery changed Template files")
				}
			}
			if lifecycle != nil {
				if got := lcLookup(t, lifecycle.c, "lc-0"); !reflect.DeepEqual(got, issued) {
					t.Errorf("recovery changed Final Result: %+v; want %+v", got, issued)
				}
				if got := recordedDefaults(t, e.dbPath, r.ID); got != (store.BusySendAgentDefaults{SendMode: store.BusySendSteerTurn,
					Confirmed: true, ConfirmFromTranscripts: true}) {
					t.Errorf("recovery changed saved defaults: %+v", got)
				}
				lifecycle.endResumed(t)
				// Arrange an untrusted file for the later omission; the successful
				// resume legitimately trusted it, and this fixture pins seed bytes.
				r.Trust.reset(t)
				issued, held = lcLookup(t, lifecycle.c, "lc-0"), lcLookup(t, lifecycle.c, "lc-2")
				beforeAgain := e.snapshotBusy(t, "resume", r)
				_, err := lifecycle.c.Resume(api.ResumeParams{InstanceID: r.ID})
				assertDeliveryMissing(t, err, false)
				assertResultsUnchanged()
				e.assertBusyRefusedAs(t, beforeAgain, "", "ErrDeliveryMissing")
			}
		})
	}
}

// A35: "leave delivery off the call" and "name a Template without delivery,
// remove delivery from that Template, or launch without the Template".
// Share unsupported-agent coverage with the literal recoveries; no launch matrix
// is repeated elsewhere. Codex/Cursor without delivery are the successful controls.
func TestAdviceFollow_A35_DeliveryUnsupportedSources(t *testing.T) {
	// Serial: scratch HOME, OPENROUTER_API_KEY and whole-trail snapshots.
	for _, agent := range busyAgents {
		for _, reuse := range []bool{false, true} {
			for _, source := range []string{"call", "template", "both"} {
				t.Run(fmt.Sprintf("%s/reuse-%t/%s", agent, reuse, source), func(t *testing.T) {
					t.Setenv("HOME", t.TempDir())
					if agent == "cursor" {
						installCursorFixtureGateway(t)
					}
					if agent == "opencode" {
						t.Setenv("OPENROUTER_API_KEY", "synthetic-api-key")
					}
					e := newReuseEnv(t)
					e.rowAgent = agent
					c := e.busyClient(t)
					r := e.seedReusable(t, agentGone, reuseRowSpec{Bare: true})
					p := reuseParams(t, r, reuseRequest{NoPreTrust: true})
					p.Agent, p.AgentArgs = agent, busyAgentArgs(agent)
					p.Delivery = nil // This matrix distinguishes call-only and Template-only settings.
					p.ExtraEnv = nil
					if !reuse {
						p.InstanceID, p.TmuxSessionName, p.ReuseFinished = "delivery-"+uuid.NewString()[:8], "", false
					}
					if source != "template" {
						p.Delivery = ptr("typed")
					}
					if source != "call" {
						p.Template = "source"
						if _, err := apitest.SeedTemplate(mustTemplatesDir(t), "source", apitest.TemplateBody(apitest.TemplateFields{Delivery: ptr("busy_send")})); err != nil {
							t.Fatal(err)
						}
					}
					callAdvice := "leave delivery off the call"
					templateAdvice := "name a Template without delivery, remove delivery from that Template, or launch without the Template"
					sources, recovery := "the call", callAdvice
					if source == "template" {
						sources, recovery = `Template "source"`, templateAdvice
					}
					if source == "both" {
						sources, recovery = `the call and Template "source"`, callAdvice+" and "+templateAdvice
					}
					refuse := func(p api.SpawnParams, sources, recovery string) {
						t.Helper()
						before := e.snapshotBusy(t, "spawn", r.resumeRow)
						files := delegateFiles(t, os.Getenv("HOME"))
						_, err := c.Spawn(p)
						adviceAssertAdvice(t, err, api.ErrDeliveryUnsupported, recovery)
						assertDeliveryUnsupported(t, err)
						want := "ErrDeliveryUnsupported: spawn of agent " + agent + ": delivery (busy_send or typed) from " + sources + " requires Claude; " + recovery + "; nothing was written or launched"
						if err != nil && err.Error() != want {
							t.Errorf("error = %q; want %q", err, want)
						}
						e.assertBusyRefusedAs(t, before, "", "ErrDeliveryUnsupported")
						if got := delegateFiles(t, os.Getenv("HOME")); !reflect.DeepEqual(got, files) {
							t.Error("refusal changed launch/Template files")
						}
					}
					refuse(p, sources, recovery)
					if source == "both" {
						// Removing either source alone still refuses with no effects.
						withoutCall := p
						withoutCall.Delivery = nil
						refuse(withoutCall, `Template "source"`, templateAdvice)
						withoutTemplate := p
						withoutTemplate.Template = ""
						refuse(withoutTemplate, "the call", callAdvice)
					}
					// All four agents reached the refusal through valid lane inputs.
					// Successful controls need no pane-only guard/credential fixture.
					if agent != "codex" && agent != "cursor" {
						return
					}
					p.Delivery = nil
					if source == "template" {
						if _, err := apitest.SeedTemplate(mustTemplatesDir(t), "source", apitest.TemplateBody(apitest.TemplateFields{})); err != nil {
							t.Fatal(err)
						}
					} else if source == "both" {
						p.Template = ""
					}
					res, err := c.Spawn(p)
					if err != nil {
						t.Fatalf("literal recovery: %v", err)
					}
					row, err := e.st.GetSpawn(res.InstanceID)
					if err != nil || row.Agent != agent || row.State != store.StatePending {
						t.Errorf("recovered spawn = %+v, %v", row, err)
					}
					if reuse && res.InstanceID != r.ID {
						t.Errorf("recovery did not reuse %s", r.ID)
					}
					if creates := e.rec.SocketCallsOf(tmux.CallCreate); len(creates) != 1 {
						t.Errorf("creates = %d; want one", len(creates))
					}
				})
			}
		}
	}
}

// A35: "leave delivery off the call", followed through make-template itself.
func TestAdviceFollow_A35_DeliveryUnsupportedMakeTemplate(t *testing.T) {
	// Serial: scratch HOME.
	t.Setenv("HOME", t.TempDir())
	e := newKillEnv(t)
	c, _ := e.client(t)
	p := api.MakeTemplateParams{Name: "follow-delivery", Agent: "codex", Delivery: ptr("typed")}
	_, err := c.MakeTemplate(p)
	adviceAssertAdvice(t, err, api.ErrDeliveryUnsupported, "leave delivery off the call")
	assertDeliveryUnsupported(t, err)
	p.Delivery = nil
	if _, err := c.MakeTemplate(p); err != nil {
		t.Fatal(err)
	}
	if tf, err := config.LoadTemplate(p.Name); err != nil || tf.Agent != "codex" || tf.Delivery != nil {
		t.Errorf("recovered Template = %+v, %v", tf, err)
	}
}

// B23: "leave delivery off the call", followed through a delegated resume.
func TestAdviceFollow_B23_DeliveryUnsupportedResume(t *testing.T) {
	// Serial: delegateEnv captures scratch HOME and the shared trail.
	e := newDelegateEnv(t)
	e.covering(t)
	e.run(t, func(req resumedelegate.Request) ([]byte, bool, error) {
		var wire map[string]json.RawMessage
		if err := json.Unmarshal(req.Params, &wire); err != nil {
			t.Fatal(err)
		}
		if _, present := wire["delivery"]; present {
			t.Fatalf("delivery reached delegate: %s", req.Params)
		}
		return delegateResult(e.row.ID), true, nil
	})
	check := e.untouched(t)
	p := api.ResumeParams{InstanceID: e.row.ID, Delivery: ptr("busy_send")}
	_, err := e.c.Resume(p)
	adviceAssertAdvice(t, err, api.ErrDeliveryUnsupported, "leave delivery off the call")
	assertDeliveryUnsupported(t, err)
	if len(e.calls) != 0 {
		t.Fatal("unsupported delivery delegated")
	}
	check()
	p.Delivery = nil
	if res, err := e.c.Resume(p); err != nil || res.InstanceID != e.row.ID {
		t.Fatalf("literal resume recovery: %+v, %v", res, err)
	}
	if len(e.calls) != 1 {
		t.Errorf("recovery delegate calls = %d; want one", len(e.calls))
	}
	check()
}

// recordedDefaults is the Agent Defaults of id's published record.
func recordedDefaults(t *testing.T, path, id string) store.BusySendAgentDefaults {
	t.Helper()
	facts := busyFacts(t, path, id)
	for _, cv := range facts.Conversations {
		if cv.ID == facts.Binding {
			return cv.Defaults
		}
	}
	t.Fatalf("%s has no published record: %+v", id, facts)
	return store.BusySendAgentDefaults{}
}

// B24: "make the same call without them, or with delivery busy_send".
//
// TestAdviceFollow_B24_TypedResumeDefaults (b.7ff SR-3.4, SR-5.3, SR-9.2): a
// covered Claude row's resume whose Delivery Setting is typed, from the call or
// the Template on record, refuses each Agent Default on the call, explicit
// false included, agent_not_covered with nothing written or launched; the
// record's saved Agent Defaults never refuse it. Each recovery, done
// literally, launches: without the default it switches to typed, and with
// delivery busy_send it keeps the covered record, the default over the saved one.
func TestAdviceFollow_B24_TypedResumeDefaults(t *testing.T) {
	// Serial: it checks every record written to the shared trail since its mark.
	const advice = "make the same call without them, or with delivery busy_send"
	saved := store.BusySendAgentDefaults{SendMode: store.BusySendSteerTurn, Confirmed: true, ConfirmFromTranscripts: true}
	typed := seedRecordTemplate(t, apitest.TemplateFields{Delivery: ptr("typed")})
	for _, source := range []string{"call", "Template"} {
		for _, tc := range []struct {
			option string
			set    func(*api.ResumeParams)
			want   store.BusySendAgentDefaults // after the recovery with delivery busy_send
		}{
			{"send_mode", func(p *api.ResumeParams) { p.SendMode = ptr("wait_turn") },
				store.BusySendAgentDefaults{SendMode: store.BusySendWaitTurn, Confirmed: true, ConfirmFromTranscripts: true}},
			{"confirmed_delivery", func(p *api.ResumeParams) { p.ConfirmedDelivery = ptr(false) },
				store.BusySendAgentDefaults{SendMode: store.BusySendSteerTurn, Confirmed: false, ConfirmFromTranscripts: true}},
			{"confirm_from_transcripts", func(p *api.ResumeParams) { p.ConfirmFromTranscripts = ptr(false) },
				store.BusySendAgentDefaults{SendMode: store.BusySendSteerTurn, Confirmed: true, ConfirmFromTranscripts: false}},
		} {
			for _, follow := range []string{"without them", "with delivery busy_send"} {
				t.Run(source+"/"+tc.option+"/"+follow, func(t *testing.T) {
					e := newKillEnv(t)
					var opts []apitest.SpawnOption
					p := api.ResumeParams{}
					if source == "call" {
						p.Delivery = ptr("typed")
					} else {
						opts = append(opts, apitest.WithTemplateName(typed))
					}
					r := e.seedResumable(t, time.Hour, agentGone, opts...)
					seedBusyCovered(t, e, r.ID)
					if err := apitest.SeedBusySendDefaults(e.dbPath, r.ID, saved); err != nil {
						t.Fatal(err)
					}
					tc.set(&p)
					before := e.snapshotBusy(t, "resume", r)

					_, err := e.resumeWith(e.st, r.ID, p)

					assertCantSend(t, err, tc.option)
					adviceAssertAdvice(t, err, api.ErrCantSend, advice)
					if want := "ErrCantSend: resume " + r.ID + " with delivery typed: busy send does not cover this launch, so " + tc.option +
						" cannot apply; nothing was stored, sent, typed or launched; " + advice; errText(err) != want {
						t.Errorf("error = %q\nwant %q", errText(err), want)
					}
					e.assertBusyRefused(t, before, "")

					p = api.ResumeParams{Delivery: p.Delivery}
					want, defaults := store.BusySendNotCovered, store.BusySendOutOfBoxDefaults
					if follow == "with delivery busy_send" {
						tc.set(&p)
						p.Delivery, want, defaults = ptr("busy_send"), store.BusySendCovered, tc.want
					}
					if _, err := e.resumeWith(e.st, r.ID, p); err != nil {
						t.Fatalf("literal recovery: %v", err)
					}
					facts := busyFacts(t, e.dbPath, r.ID)
					if facts.Coverage != want || (facts.Binding == before.facts.Binding) != (want == store.BusySendCovered) {
						t.Errorf("recovered resume: record %s, coverage %s; want %s, the record replaced only for typed", facts.Binding, facts.Coverage, want)
					}
					if want == store.BusySendCovered {
						if got := recordedDefaults(t, e.dbPath, r.ID); got != defaults {
							t.Errorf("Agent Defaults after the recovery = %+v; want %+v", got, defaults)
						}
					}
				})
			}
		}
	}
}

// B25: "Fix the Template, or state delivery on the call; a switch to
// busy_send still reads the Template for its Agent Defaults."
//
// TestAdviceFollow_B25_ResumeTemplateUnreadable (b.7ff SR-3.4, SR-3.5,
// SR-5.3): a Claude resume (a legacy empty agent included) that reads a
// Template on record that cannot be loaded returns that load error, exactly as
// the loader gives it (a spawn naming the Template gets the same), before
// every later check, the state check included, with nothing written or
// launched: a resume stating no delivery, and a typed row's resume with
// delivery busy_send, which reads it for its Agent Defaults. A
// resume stating delivery typed, or busy_send on a covered row, reads none and
// launches. Once the Template is fixed, the refused switch to busy_send
// launches with its Agent Defaults.
// b.tnw: directory-at-path read errors have the ErrTemplateUnreadable identity.
func TestAdviceFollow_B25_ResumeTemplateUnreadable(t *testing.T) {
	// Serial: it checks every record written to the shared trail since its mark.
	adviceAssertGoDoc(t, "resume.go", "Resume",
		"Fix the Template, or state delivery on the call; a switch to busy_send still reads the Template for its Agent Defaults.")
	adviceAssertGoDoc(t, "resume.go", "Resume",
		"Fix the file and retry, or state delivery on the call; a switch to busy_send still reads the Template for its Agent Defaults.")
	if err := os.MkdirAll(mustTemplatesDir(t), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, k := range []struct {
		name, err string
		more      bool                            // also refused for a legacy row (empty agent) and, before the state check, a live row
		seed      func(t *testing.T, name string) // nil: the recorded name is unsafe, no file
	}{
		{"malformed", "ErrTemplateMalformed", true, func(t *testing.T, name string) {
			writeRecordTemplate(t, name, apitest.TemplateFields{Delivery: ptr("")})
		}},
		{"unreadable", "ErrTemplateUnreadable", false, func(t *testing.T, name string) {
			if err := os.Mkdir(filepath.Join(mustTemplatesDir(t), name+".toml"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"agent missing", "ErrTemplateAgentMissing", false, func(t *testing.T, name string) {
			writeRecordTemplate(t, name, apitest.TemplateFields{AgentArgs: []string{"--model", "x"}, Delivery: ptr("busy_send")})
		}},
		{"unsafe name", "ErrTemplateNameUnsafe", false, nil},
	} {
		t.Run(k.name, func(t *testing.T) {
			name := "resume-" + uuid.NewString()[:8]
			if k.seed == nil {
				name = "unsafe/" + name
			} else {
				t.Cleanup(func() { _ = os.RemoveAll(filepath.Join(mustTemplatesDir(t), name+".toml")) })
				k.seed(t, name)
			}
			_, loadErr := config.LoadTemplate(name)
			if loadErr == nil || errors.Is(loadErr, config.ErrTemplateNotFound) {
				t.Fatalf("arrangement: LoadTemplate(%s) = %v; want a load error", name, loadErr)
			}
			e := newKillEnv(t)
			row := func(typed bool, agent string) resumeRow {
				opts := []apitest.SpawnOption{apitest.WithAgent(agent), apitest.WithTemplateName(name)}
				if typed {
					opts = append(opts, apitest.WithBusySendCapabilities(nil))
				}
				r := e.seedResumable(t, time.Hour, agentGone, opts...)
				if !typed {
					seedBusyCovered(t, e, r.ID)
				}
				return r
			}
			refused := func(r resumeRow, p api.ResumeParams) {
				t.Helper()
				before := e.snapshotBusy(t, "resume", r)
				_, err := e.resumeWith(e.st, r.ID, p)
				assertOneName(t, err, k.err)
				if errText(err) != loadErr.Error() {
					t.Errorf("error = %q; want the loader's %q", errText(err), loadErr)
				}
				e.assertBusyRefused(t, before, "")
			}
			resumed := func(r resumeRow, p api.ResumeParams, want store.BusySendCoverage) {
				t.Helper()
				prior := busyFacts(t, e.dbPath, r.ID)
				if _, err := e.resumeWith(e.st, r.ID, p); err != nil {
					t.Fatalf("resume with delivery %s: %v", *p.Delivery, err)
				}
				if facts := busyFacts(t, e.dbPath, r.ID); facts.Coverage != want || (facts.Binding != prior.Binding) != (prior.Coverage != want) {
					t.Errorf("record %s, coverage %s after resume with delivery %s; want %s, replaced only by a switch", facts.Binding, facts.Coverage, *p.Delivery, want)
				}
			}

			covered := row(false, "claude")
			refused(covered, api.ResumeParams{})
			if k.more {
				refused(row(false, ""), api.ResumeParams{})
				refused(e.seedResumableRow(t, killRowSpec{State: store.StateWaiting, Opts: []apitest.SpawnOption{apitest.WithTemplateName(name)}}), api.ResumeParams{})
			}
			// "state delivery on the call": no Template read.
			resumed(covered, api.ResumeParams{Delivery: ptr("typed")}, store.BusySendNotCovered)
			resumed(row(false, "claude"), api.ResumeParams{Delivery: ptr("busy_send")}, store.BusySendCovered)
			// "a switch to busy_send still reads the Template".
			typed := row(true, "claude")
			refused(typed, api.ResumeParams{Delivery: ptr("busy_send")})
			if k.seed == nil {
				return
			}
			// "Fix the Template".
			writeRecordTemplate(t, name, apitest.TemplateFields{Delivery: ptr("busy_send"), SendMode: ptr("steer_turn")})
			resumed(typed, api.ResumeParams{Delivery: ptr("busy_send")}, store.BusySendCovered)
			if got, want := recordedDefaults(t, e.dbPath, typed.ID), (store.BusySendAgentDefaults{SendMode: store.BusySendSteerTurn}); got != want {
				t.Errorf("Agent Defaults after the fixed Template's switch = %+v; want %+v", got, want)
			}
		})
	}
}

// busyCantSendAdvice is ErrCantSend's agent_not_covered advice (SR-9.2).
const busyCantSendAdvice = "make the same call without them"

// TestAdviceFollow_E22_CantSendSameCallWithout: E22 "make the same call
// without them". A send-keys naming force for an uncovered agent (Codex) is
// refused; the same send-keys without it sends its key.
func TestAdviceFollow_E22_CantSendSameCallWithout(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	e.rowAgent = "codex"
	r := e.seedRow(t, killRowSpec{})
	p := api.SendKeysParams{InstanceID: r.ID, Key: "Escape", Force: ptr(false)}
	_, err := e.sendKeys(p)
	adviceAssertAdvice(t, err, api.ErrCantSend, busyCantSendAdvice)
	p.Force = nil
	if _, err := e.sendKeys(p); err != nil {
		t.Fatalf("the same send-keys without force: %v", err)
	}
	var keys []string
	for _, c := range e.rec.SocketCalls() {
		if c.Call == tmux.CallSendKey {
			keys = append(keys, c.Key)
		}
	}
	if len(keys) != 1 || keys[0] != "Escape" {
		t.Errorf("keys sent = %q; want the one Escape", keys)
	}
}

// TestAdviceFollow_B17_CantSendSameResumeWithout: B17 "make the same call
// without them". A resume setting an Agent Default for an uncovered agent
// (Codex) is refused; the same resume without it moves the row to pending.
func TestAdviceFollow_B17_CantSendSameResumeWithout(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	e.rowAgent = "codex"
	r := e.seedResumableRow(t, e.resumableSpec(rlkSettled(e), agentNotRecorded))
	cfg := config.Default()
	cfg.Tmux = e.cfg
	_, err := api.Resume(e.st, e.rec, e.pc, cfg, e.storeID, e.clock.Now, nil,
		api.ResumeParams{InstanceID: r.ID, ConfirmedDelivery: ptr(false)})
	adviceAssertAdvice(t, err, api.ErrCantSend, busyCantSendAdvice)
	if _, err := e.resumeWith(e.st, r.ID); err != nil {
		t.Fatalf("the same resume without confirmed_delivery: %v", err)
	}
	if row, err := e.st.GetSpawn(r.ID); err != nil || row.State != store.StatePending {
		t.Errorf("row after the resume = %q, %v; want pending", row.State, err)
	}
}

// TestAdviceFollow_A32_CantSendSameLaunchWithout: A32 "make the same call
// without them". A spawn, and a make-template naming its agent, that set an
// Agent Default for an uncovered agent are refused; the same calls without it
// launch the agent and save the template.
func TestAdviceFollow_A32_CantSendSameLaunchWithout(t *testing.T) {
	// Serial: newSpawnEnv sets HOME, TMUX and TMUX_TMPDIR with t.Setenv.
	e := newSpawnEnv(t)
	p := api.SpawnParams{Agent: "codex", CWD: t.TempDir(), NoPreTrust: true, SendMode: ptr("wait_turn")}
	_, err := e.c.Spawn(p)
	adviceAssertAdvice(t, err, api.ErrCantSend, busyCantSendAdvice)
	p.SendMode = nil
	res, err := e.c.Spawn(p)
	if err != nil {
		t.Fatalf("the same spawn without send_mode: %v", err)
	}
	if row, err := e.c.Get(res.InstanceID); err != nil || row.Agent != "codex" {
		t.Errorf("Get(%s) = %+v, %v; want the codex row", res.InstanceID, row, err)
	}
	m := api.MakeTemplateParams{Name: "follow", Agent: "codex", ConfirmFromTranscripts: ptr(false)}
	_, err = e.c.MakeTemplate(m)
	adviceAssertAdvice(t, err, api.ErrCantSend, busyCantSendAdvice)
	m.ConfirmFromTranscripts = nil
	if _, err := e.c.MakeTemplate(m); err != nil {
		t.Fatalf("the same make-template without confirm_from_transcripts: %v", err)
	}
	if tf, err := config.LoadTemplate("follow"); err != nil || tf.Agent != "codex" {
		t.Errorf("saved template = %+v, %v; want codex's", tf, err)
	}
}

// busySteerUnsupported is steer_turn's refusal when the stored Launch offers
// only Wait Turn (or a creating version's own table cannot offer Steer).
var busySteerUnsupported = api.CantSendDetails{Class: "cant_send", Reason: "steer_unsupported", ResendSafe: true, RetryWith: "new_send"}

// busyAdviceRow is a Client and a covered live row of agent ("" is Claude)
// for a covered send's literal-follow test.
func busyAdviceRow(t *testing.T, agent string) (*killEnv, *api.Client, string) {
	t.Helper()
	e := newKillEnv(t)
	e.rowAgent = agent
	c, _ := e.client(t)
	r := e.seedRow(t, killRowSpec{})
	seedBusyCovered(t, e, r.ID)
	return e, c, r.ID
}

// busyFollowAccepted fails unless the follow-up p is accepted Held and the
// store then holds want Messages.
func busyFollowAccepted(t *testing.T, e *killEnv, c *api.Client, p api.SendKeysParams, want int) api.DeliveryResult {
	t.Helper()
	res := busyAdmit(t, c, p)
	if res.Class != "held" {
		t.Errorf("follow-up Result = %+v; want Held", res)
	}
	if got := storefix.ReadBusySendCounts(t, e.dbPath).Messages; got != want {
		t.Errorf("%d Messages after the follow-up; want %d", got, want)
	}
	return res
}

// TestAdviceFollow_E25_SteerUnsupportedSendWaitTurn: a genuinely Wait-only
// stored Launch refuses Steer, then accepts the literal Wait Turn follow-up.
// E25: "send it with send_mode wait_turn"
func TestAdviceFollow_E25_SteerUnsupportedSendWaitTurn(t *testing.T) {
	t.Parallel()
	e, c, id := busyAdviceRow(t, "codex")
	if err := apitest.SeedBusySendCoverage(e.dbPath, id, store.BusySendCovered, store.BusySendCovered, storefix.BusySendWaitOnlyCapabilities()); err != nil {
		t.Fatal(err)
	}
	p := api.SendKeysParams{InstanceID: id, Text: "steer", SendMode: ptr("steer_turn")}
	_, err := c.SendKeys(p)
	adviceAssertAdvice(t, err, api.ErrCantSend, "send it with send_mode wait_turn")
	assertCantSendDetails(t, err, busySteerUnsupported)
	p.SendMode = ptr("wait_turn")
	busyFollowAccepted(t, e, c, p, 1)
}

// TestAdviceFollow_B18_SteerUnsupportedResumeWaitTurn: a covered resume with Steer Turn of a provider with no capability row (a covered Codex row, as for E25), then the same resume with Wait Turn.
// B18: "use wait_turn"
func TestAdviceFollow_B18_SteerUnsupportedResumeWaitTurn(t *testing.T) {
	// Serial: scratch HOME and trail. The covering runtime supplies B18;
	// this older runtime cannot perform a local covered-Codex resume (SR-9.1).
	e := newDelegateEnv(t)
	e.covering(t)
	e.run(t, func(req resumedelegate.Request) ([]byte, bool, error) {
		var p api.ResumeParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			t.Fatal(err)
		}
		if p.SendMode != nil && *p.SendMode == "steer_turn" {
			details, _ := json.Marshal(busySteerUnsupported)
			b, _ := json.Marshal(resumedelegate.Response{ResponseFormat: 1, Error: &resumedelegate.Error{
				Name: "ErrCantSend", Description: "steer_turn is unsupported; use wait_turn", Details: details}})
			return b, true, nil
		}
		if p.SendMode == nil || *p.SendMode != "wait_turn" {
			t.Fatalf("advice not followed: %+v", p)
		}
		return delegateResult(e.row.ID), true, nil
	})
	check := e.untouched(t)
	p := api.ResumeParams{InstanceID: e.row.ID, SendMode: ptr("steer_turn")}
	_, err := e.c.Resume(p)
	adviceAssertAdvice(t, err, api.ErrCantSend, "use wait_turn")
	b, _ := json.Marshal(api.ErrDetails(err))
	want, _ := json.Marshal(busySteerUnsupported)
	if string(b) != string(want) {
		t.Fatalf("details %s; want %s", b, want)
	}
	p.SendMode = ptr("wait_turn")
	if res, err := e.c.Resume(p); err != nil || res.InstanceID != e.row.ID {
		t.Fatalf("the same resume with send_mode wait_turn: %v", err)
	}
	if len(e.calls) != 2 {
		t.Fatalf("delegation calls = %d; want the original and literal retry", len(e.calls))
	}
	check()
}

// TestAdviceFollow_E26_IDConflictNewMessageID: a covered send reusing an owned pair for other text, then under a new delivery_request_id.
// E26: "send this Message only as a new send under a new delivery_request_id"
func TestAdviceFollow_E26_IDConflictNewMessageID(t *testing.T) {
	t.Parallel()
	e, c, id := busyAdviceRow(t, "")
	p := api.SendKeysParams{InstanceID: id, Text: "first", ConfirmedDelivery: ptr(true), CallerUUID: ptr(busyCaller), DeliveryRequestID: "c-1"}
	owner := busyAdmit(t, c, p)
	p.Text = "second"
	_, err := c.SendKeys(p)
	adviceAssertAdvice(t, err, api.ErrCantSend, "send this Message only as a new send under a new delivery_request_id")
	p.DeliveryRequestID = "c-2"
	if res := busyFollowAccepted(t, e, c, p, 2); res.RequestID != "c-2" {
		t.Errorf("follow-up pair = %q; want c-2", res.RequestID)
	}
	got, err := c.GetDelivery(api.GetDeliveryParams{CallerUUID: busyCaller, DeliveryRequestID: "c-1"})
	if err != nil || got.Result == nil || !reflect.DeepEqual(*got.Result, owner) {
		t.Errorf("owner after the follow-up = %+v, %v; want unchanged %+v", got, err, owner)
	}
}

// TestAdviceFollow_E27_EmptyMessageIDOmitIt: a covered send with an empty delivery_request_id, then the same send without it.
// E27: "omit it to have one made"
func TestAdviceFollow_E27_EmptyMessageIDOmitIt(t *testing.T) {
	t.Parallel()
	e, c, id := busyAdviceRow(t, "")
	p := api.SendKeysParams{InstanceID: id, Text: "made", ConfirmedDelivery: ptr(true), CallerUUID: ptr(busyCaller), DeliveryRequestIDSupplied: true}
	_, err := c.SendKeys(p)
	adviceAssertAdvice(t, err, api.ErrInvalidFlags, "omit it to have one made")
	p.DeliveryRequestIDSupplied = false
	res := busyFollowAccepted(t, e, c, p, 1)
	if made, err := uuid.Parse(res.RequestID); err != nil || made.String() != res.RequestID {
		t.Errorf("made delivery_request_id = %q; want a canonical UUID", res.RequestID)
	}
}

// TestAdviceFollow_E28_HeldCountRetryAfterDrain: a covered send refused for a full reservation, then the same send once Held Messages drain.
// E28: "send it again once Held Messages drain"
func TestAdviceFollow_E28_HeldCountRetryAfterDrain(t *testing.T) {
	t.Parallel()
	e, c, id := busyAdviceRow(t, "")
	if err := apitest.SeedBusySendReservation(e.dbPath, id, 1000, 1000*int64(len("earlier"))); err != nil {
		t.Fatal(err)
	}
	p := api.SendKeysParams{InstanceID: id, Text: "later"}
	_, err := c.SendKeys(p)
	adviceAssertAdvice(t, err, api.ErrCantSend, "send it again once Held Messages drain")
	// The drain: custody leaves the reservation, as delivered Messages do.
	if err := apitest.SeedBusySendReservation(e.dbPath, id, 0, 0); err != nil {
		t.Fatal(err)
	}
	busyFollowAccepted(t, e, c, p, 1)
}

// busyLoseCommit makes c's next busy-send admission COMMIT land and lose its
// acknowledgement. Its stop fails the test unless that happened.
func busyLoseCommit(t *testing.T, c *api.Client) (stop func()) {
	t.Helper()
	var admitting, lost atomic.Bool
	end, err := api.ObserveClientSQLiteForTest(c, func(d driver.Driver) driver.Driver {
		return sqliteobserve.Wrap(d, sqliteobserve.Hooks{
			Before: func(_ context.Context, q string) error {
				if strings.Contains(q, "INSERT INTO busy_send_messages") {
					admitting.Store(true)
				}
				return nil
			},
			AfterCommit: func(context.Context) error {
				if admitting.Swap(false) && !lost.Swap(true) {
					return errors.New("lost COMMIT acknowledgement")
				}
				return nil
			},
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := end(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !lost.Load() {
			t.Fatal("no admission COMMIT lost its acknowledgement")
		}
	}
}

// busyUncertain sends p through c with its admission's COMMIT acknowledgement
// lost, and checks the answer: an unnamed error, never
// ErrSubmissionUnconfirmed, with no details or Result, and no wake.
func busyUncertain(t *testing.T, c *api.Client, p api.SendKeysParams, touched func() bool) error {
	t.Helper()
	stop := busyLoseCommit(t, c)
	res, err := c.SendKeys(p)
	stop()
	assertOneName(t, err, "")
	if api.ErrDetails(err) != nil || !reflect.DeepEqual(res, api.SendKeysResult{}) {
		t.Errorf("uncertain admission = %+v, details %+v; want a bare error", res, api.ErrDetails(err))
	}
	if touched() {
		t.Error("an uncertain admission touched the wake file")
	}
	return err
}

// TestAdviceFollow_E23_AdmissionUncertainRepeatPair: a covered send whose admission COMMIT outcome is unknown; get-delivery, then the same send.
// E23: "send it again with caller_uuid <uuid> and delivery_request_id "<id>", or call get-delivery with them, to read its Result; a repeat never accepts it twice"
func TestAdviceFollow_E23_AdmissionUncertainRepeatPair(t *testing.T) {
	t.Parallel()
	for _, made := range []bool{false, true} {
		t.Run(fmt.Sprintf("AD-made Message ID %t", made), func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			c, _ := e.client(t)
			r := e.seedRow(t, killRowSpec{})
			seedBusyCovered(t, e, r.ID)
			_, touched := busyWake(t, e, r.ID)
			p := api.SendKeysParams{InstanceID: r.ID, Text: "uncertain", ConfirmedDelivery: ptr(true), CallerUUID: ptr(busyCaller)}
			if !made {
				p.DeliveryRequestID = "u-1"
			}

			err := busyUncertain(t, c, p, touched)

			id := p.DeliveryRequestID
			if made {
				m := regexp.MustCompile(`delivery_request_id ("[^"]+")`).FindStringSubmatch(err.Error())
				if m == nil {
					t.Fatalf("description %q names no delivery_request_id", err)
				}
				id, _ = strconv.Unquote(m[1])
			}
			adviceAssertPhrase(t, err, "send it again with caller_uuid "+busyCaller+" and delivery_request_id "+strconv.Quote(id)+
				", or call get-delivery with them, to read its Result; a repeat never accepts it twice")
			got, err := c.GetDelivery(api.GetDeliveryParams{CallerUUID: busyCaller, DeliveryRequestID: id})
			if err != nil || got.Lookup != "found" || got.Result == nil {
				t.Fatalf("get-delivery as advised = %+v, %v; want found", got, err)
			}
			p.DeliveryRequestID = id
			if again := busyAdmit(t, c, p); !reflect.DeepEqual(again, *got.Result) || again.RequestID != id {
				t.Errorf("the same send as advised = %+v; want the found %+v", again, *got.Result)
			}
			if touched() {
				t.Error("the repeat touched the wake file")
			}
			if counts := storefix.ReadBusySendCounts(t, e.dbPath); counts.Messages != 1 || counts.Pairs != 1 {
				t.Errorf("records = %+v; want the one accepted Message", counts)
			}
		})
	}
}

// TestAdviceFollow_E24_UnconfirmedUncertainUseConfirmed: an unconfirmed covered send whose admission COMMIT outcome is unknown is not resent; the next send, confirmed under the caller's own pair, is recoverable after the same loss.
// E24: "it must not be resent automatically; use confirmed delivery with your own caller_uuid and delivery_request_id where a send must be recoverable"
func TestAdviceFollow_E24_UnconfirmedUncertainUseConfirmed(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	c, _ := e.client(t)
	r := e.seedRow(t, killRowSpec{})
	seedBusyCovered(t, e, r.ID)
	_, touched := busyWake(t, e, r.ID)

	err := busyUncertain(t, c, api.SendKeysParams{InstanceID: r.ID, Text: "uncertain"}, touched)

	adviceAssertPhrase(t, err, "an unconfirmed send has no identity, so nothing can resolve this one (get's delivery counts are aggregates) and it "+
		"must not be resent automatically; use confirmed delivery with your own caller_uuid and delivery_request_id where a send must be recoverable")
	// Not resent: the landed Message is the one copy.
	if got := storefix.ReadBusySendCounts(t, e.dbPath); got.Messages != 1 || got.Pairs != 0 {
		t.Errorf("records after no resend = %+v; want the one unconfirmed Message", got)
	}
	p := api.SendKeysParams{InstanceID: r.ID, Text: "recoverable", ConfirmedDelivery: ptr(true), CallerUUID: ptr(busyCaller), DeliveryRequestID: "own-1"}
	busyUncertain(t, c, p, touched)
	got, err := c.GetDelivery(api.GetDeliveryParams{CallerUUID: busyCaller, DeliveryRequestID: "own-1"})
	if err != nil || got.Lookup != "found" || got.Result == nil {
		t.Fatalf("the confirmed send's pair after the same loss = %+v, %v; want found", got, err)
	}
	if again := busyAdmit(t, c, p); !reflect.DeepEqual(again, *got.Result) {
		t.Errorf("its repeat = %+v; want the found %+v", again, *got.Result)
	}
	if got := storefix.ReadBusySendCounts(t, e.dbPath); got.Messages != 2 || got.Pairs != 1 {
		t.Errorf("records = %+v; want two Messages, one pair", got)
	}
}

// busyFailForce makes the next force attempt's insert on c's store fail, after
// the send's admission committed. Its stop fails the test unless it did.
func busyFailForce(t *testing.T, c *api.Client, cause error) (stop func()) {
	t.Helper()
	var failed atomic.Bool
	end, err := api.ObserveClientSQLiteForTest(c, func(d driver.Driver) driver.Driver {
		return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
			if strings.Contains(q, "INSERT INTO busy_send_forces") && !failed.Swap(true) {
				return cause
			}
			return nil
		}})
	})
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := end(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !failed.Load() {
			t.Fatal("no force attempt was inserted")
		}
	}
}

// busyAcceptedForceError checks the Go value, exact public details and trail
// after known acceptance, independently of the force's current stored state.
func busyAcceptedForceError(t *testing.T, f *forceAgent, res api.SendKeysResult, err error, want api.DeliveryResult) {
	t.Helper()
	assertOneName(t, err, "ErrSendAcceptedForceFailed")
	if !errors.Is(err, api.ErrSendAcceptedForceFailed) || errors.Is(err, api.ErrStoreBusy) || errors.Is(err, api.ErrSubmissionUnconfirmed) {
		t.Errorf("accepted force failure classification = %v", err)
	}
	wantGo := api.SendKeysResult{Delivery: &want, CallerUUID: want.CallerUUID, Class: want.Class, RequestID: want.RequestID,
		Outcome: want.Outcome, SessionID: want.SessionID, RecordID: want.RecordID, RecordSHA256: want.RecordSHA256}
	if !reflect.DeepEqual(res, wantGo) {
		t.Errorf("Go result = %+v (delivery %+v); want %+v", res, res.Delivery, wantGo)
	}
	if got := api.ErrDetails(err); !reflect.DeepEqual(got, api.SendAcceptedForceFailedDetails{Result: want}) {
		t.Errorf("err_details = %#v; want exactly the accepted Result %+v", got, want)
	}
	// An explicit wire oracle pins nulls, omissions and the absence of force,
	// text, raw evidence, paths or a duplicate pair outside result.
	wire := map[string]any{"class": want.Class, "final": want.Final, "reason": want.Reason, "resend_safe": want.ResendSafe,
		"retry_with": want.RetryWith, "wait": want.Wait, "forced": want.Forced, "instance_id": want.InstanceID,
		"launch_token": want.LaunchToken, "evidence_kind": want.EvidenceKind, "outcome": want.Outcome}
	if want.CallerUUID != "" {
		wire["caller_uuid"], wire["request_id"] = want.CallerUUID, want.RequestID
	}
	for key, value := range map[string]string{"session_id": want.SessionID, "record_id": want.RecordID, "record_sha256": want.RecordSHA256} {
		if value != "" {
			wire[key] = value
		}
	}
	var gotJSON, wantJSON any
	if err := json.Unmarshal([]byte(jsonOf(t, api.ErrDetails(err))), &gotJSON); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(jsonOf(t, map[string]any{"result": wire})), &wantJSON); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotJSON, wantJSON) {
		t.Errorf("details JSON = %s; want %s", jsonOf(t, gotJSON), jsonOf(t, wantJSON))
	}
	called := sktCalled(t, f.id)
	if len(called) == 0 || called[len(called)-1]["outcome"] != "ErrSendAcceptedForceFailed" {
		t.Errorf("send trail = %+v; want ErrSendAcceptedForceFailed", called)
	}
}

// busyForceFailed fails the insert after real admission/replay. A new send
// wakes ordinary delivery; a repeat does not create another admission wake.
func busyForceFailed(t *testing.T, f *forceAgent, p api.SendKeysParams, owner *api.DeliveryResult, cause error) (api.DeliveryResult, error) {
	t.Helper()
	stop := busyFailForce(t, f.c, cause)
	res, err := f.c.SendKeys(p)
	stop()
	if res.Delivery == nil || res.Delivery.Wait == nil {
		t.Fatalf("accepted Go result = %+v, %v; want Held", res, err)
	}
	caller, request := "", ""
	if p.CallerUUID != nil {
		caller, request = busyCaller, p.DeliveryRequestID
		if request == "" {
			request = res.Delivery.RequestID
			if id, parseErr := uuid.Parse(request); parseErr != nil || id.String() != request {
				t.Errorf("AD-generated request_id = %q; want canonical UUID", request)
			}
		}
	}
	want := busyHeld(f.id, caller, request, "readiness_unknown", res.Delivery.Wait.Since)
	if owner != nil {
		want = *owner
	}
	busyAcceptedForceError(t, f, res, err, want)
	pairs := 0
	if caller != "" {
		pairs = 1
	}
	if got := storefix.ReadBusySendCounts(t, f.e.dbPath); got.Messages != 1 || got.Pairs != pairs || got.Forces != 0 {
		t.Errorf("records = %+v; want the one accepted Message and no force", got)
	}
	if touched := f.touched(); touched != (owner == nil) {
		t.Errorf("admission wake = %t; want %t", touched, owner == nil)
	}
	return want, err
}

// TestAdviceFollow_E33_ForceFailedRepeatPair: a confirmed covered send with force whose force fails after its Message was accepted; get-delivery, then the same send.
// E33: "do not send it as new: repeat it with the same pair to force again, or read its Result with get-delivery"
func TestAdviceFollow_E33_ForceFailedRepeatPair(t *testing.T) {
	t.Parallel()
	for _, request := range []string{"f-1", ""} {
		t.Run("request="+request, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			f := newForceAgent(t, e)
			p := api.SendKeysParams{InstanceID: f.id, Text: "forced", ConfirmedDelivery: ptr(true), CallerUUID: ptr(busyCaller),
				DeliveryRequestID: request, Force: ptr(true)}
			accepted, err := busyForceFailed(t, f, p, nil, errors.New("injected force insert failure"))
			adviceAssertPhrase(t, err, "the Message was accepted (caller_uuid "+busyCaller+", delivery_request_id "+strconv.Quote(accepted.RequestID)+"), but its force failed")
			adviceAssertPhrase(t, err, "do not send it as new: repeat it with the same pair to force again, or read its Result with get-delivery")
			// Recover the generated identity from the structured Result alone.
			got, err := f.c.GetDelivery(api.GetDeliveryParams{CallerUUID: accepted.CallerUUID, DeliveryRequestID: accepted.RequestID})
			if err != nil || got.Lookup != "found" || got.Result == nil || !reflect.DeepEqual(*got.Result, accepted) {
				t.Fatalf("get-delivery as advised = %+v, %v; want %+v", got, err, accepted)
			}
			p.DeliveryRequestID = accepted.RequestID
			// The force-phase busy error is diagnostic only, after the pair's
			// owner was found. The prior admission wake was drained above.
			e.clock.Advance(time.Second)
			_, err = busyForceFailed(t, f, p, got.Result, store.ErrStoreBusy)
			adviceAssertPhrase(t, err, store.ErrStoreBusy.Error())
			again, err := f.c.SendKeys(p)
			if err != nil || again.Delivery == nil || !reflect.DeepEqual(*again.Delivery, *got.Result) || again.Force == nil ||
				!reflect.DeepEqual(again.Force.CarriedPairs, []api.DeliveryPair{{CallerUUID: busyCaller, RequestID: accepted.RequestID}}) {
				t.Errorf("the same send as advised = %+v, %v; want the found Result and a force carrying it", again, err)
			}
			if got := storefix.ReadBusySendCounts(t, e.dbPath); got.Messages != 1 || got.Pairs != 1 || got.Forces != 1 {
				t.Errorf("records = %+v; want the one Message, accepted once, and its force", got)
			}
		})
	}
}

// TestAdviceFollow_E34_ForceFailedForceDelivery: an unconfirmed covered send with force whose force fails after its Message was accepted; force-delivery, never the send again.
// E34: "do not send it again: call force-delivery to force the agent's Held Messages"
func TestAdviceFollow_E34_ForceFailedForceDelivery(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	f := newForceAgent(t, e)

	_, err := busyForceFailed(t, f, api.SendKeysParams{InstanceID: f.id, Text: "forced", ConfirmedDelivery: ptr(false), Force: ptr(true)}, nil,
		errors.New("injected force insert failure"))

	adviceAssertPhrase(t, err, "the Message was accepted, but its force failed")
	adviceAssertPhrase(t, err, "do not send it again: call force-delivery to force the agent's Held Messages")
	// The Held Message is claimed, then (no forced wake yet) returned unissued.
	if got, _ := f.force(t); got.Outcome != "refused" || got.Reason != "not_issued" {
		t.Errorf("force-delivery as advised = %+v; want the Held Message claimed, then refused not_issued", got)
	}
	if got := storefix.ReadBusySendCounts(t, e.dbPath); got.Messages != 1 || got.Forces != 1 {
		t.Errorf("records = %+v; want the one Message and the advised force", got)
	}
}

// TestAdviceFollow_E35_ForceEndFailedFinishByCommand: a force call whose caller cancels it mid-wait, so its end is never recorded; get-force, then an explicit send-keys or force-delivery once its recorded deadline has passed.
// E35: "get-force reads it, and the agent's next eligible event or an explicit send-keys or force-delivery finishes it once its recorded deadline has passed; do not treat it as refused"
//
// SR-3.2, SR-4.3; M1 G3 NoOrphanForceClaim; MI decision 10. The error is
// unnamed, never a refusal or ErrStoreBusy (which promises nothing was
// stored), and names the stored force: get-force and get read it running
// (reason "", no end), holding a and u. Past the deadline a refused send with
// force forces and releases nothing; an accepted send, a repeat of a's pair
// or force-delivery finishes it through the store's one release path, and
// force-delivery then makes its own new force.
func TestAdviceFollow_E35_ForceEndFailedFinishByCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		explicit func(t *testing.T, f *forceAgent)
		forces   int // force attempts stored after the command
	}{
		{"an accepted send", func(t *testing.T, f *forceAgent) {
			busyAdmit(t, f.c, api.SendKeysParams{InstanceID: f.id, Text: "next"})
		}, 1},
		{"a repeat of a's pair", func(t *testing.T, f *forceAgent) {
			busyAdmit(t, f.c, api.SendKeysParams{InstanceID: f.id, Text: "hello", ConfirmedDelivery: ptr(true), CallerUUID: ptr(busyCaller),
				DeliveryRequestID: "a"})
		}, 1},
		{"force-delivery", func(t *testing.T, f *forceAgent) {
			if got, _ := f.force(t); got.Outcome != "refused" || got.Reason != "not_issued" ||
				!reflect.DeepEqual(got.CarriedPairs, []api.DeliveryPair{{CallerUUID: busyCaller, RequestID: "a"}}) {
				t.Errorf("force-delivery after the release = %+v; want its own force of a and u, refused not_issued", got)
			}
		}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			f := newForceAgent(t, e)
			f.send(t, "a", "hello")
			f.send(t, "", "unconfirmed")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			entry := e.clock.Now()

			_, err := api.ForceDeliveryForTest(e.st, ctx, e.clock.Now, func(d time.Duration) {
				if e.clock.Now().Sub(entry) >= 400*time.Millisecond {
					cancel()
				}
				e.clock.Advance(d)
			}, nil, api.ForceDeliveryParams{InstanceID: f.id})

			assertOneName(t, err, "")
			if api.ErrDetails(err) != nil {
				t.Errorf("err_details = %+v; want none", api.ErrDetails(err))
			}
			adviceAssertPhrase(t, err, "get-force reads it, and the agent's next eligible event or an explicit send-keys or force-delivery "+
				"finishes it once its recorded deadline has passed; do not treat it as refused")
			named := regexp.MustCompile(`force ([0-9a-f-]{36}) is stored and ran`).FindStringSubmatch(err.Error())
			if named == nil {
				t.Fatalf("description %q names no stored force", err)
			}
			if !f.touched() {
				t.Error("the cancelled call never notified the route after its claim")
			}
			read := func() api.ForceResult {
				t.Helper()
				found, err := f.c.GetForce(api.GetForceParams{ForceID: named[1]})
				if err != nil || found.ForceResult == nil {
					t.Fatalf("get-force as advised = %+v, %v; want found", found, err)
				}
				return *found.ForceResult
			}
			running := read()
			want := api.ForceResult{ForceID: named[1], Outcome: "running", StartedAt: time.UnixMilli(entry.UnixMilli()).UTC(),
				CarriedPairs: []api.DeliveryPair{{CallerUUID: busyCaller, RequestID: "a"}}, CarriedResults: running.CarriedResults}
			if !reflect.DeepEqual(running, want) || len(running.CarriedResults) != 1 {
				t.Errorf("get-force = %+v; want %+v with a's Result", running, want)
			}
			if row, err := f.c.Get(f.id); err != nil || row.Delivery == nil || !reflect.DeepEqual(row.Delivery.Force, &running) {
				t.Errorf("get delivery = %+v, %v; want force %+v", row.Delivery, err, running)
			}

			e.clock.Advance(entry.Add(15*time.Second + time.Millisecond).Sub(e.clock.Now()))
			counts := storefix.ReadBusySendCounts(t, e.dbPath)
			_, err = f.c.SendKeys(api.SendKeysParams{InstanceID: f.id, Text: "bad\rtext", Force: ptr(true)})
			assertOneName(t, err, "ErrCantSend")
			if got := storefix.ReadBusySendCounts(t, e.dbPath); got != counts || !reflect.DeepEqual(read(), running) || f.touched() {
				t.Errorf("after a refused send with force: records %+v, force %+v; want %+v and the force still running, no wake", got, read(), counts)
			}

			f.assertReleased(t, named[1], tc.explicit)

			if got := storefix.ReadBusySendCounts(t, e.dbPath).Forces; got != tc.forces {
				t.Errorf("%d force attempts; want %d", got, tc.forces)
			}
		})
	}
}

// PM2(b), option A (t2.xis.ec.9e): send acceptance survives a failed call-end
// write. Unlike an insert failure, this leaves a real owned force to recover.
// Follow E35's explicit-send advice once, without duplicating its command matrix.
func TestAdviceFollow_E35_SendForceEndFailedFinishByCommand(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	f := newForceAgent(t, e)
	f.send(t, "a", "hello")
	entry := e.clock.Now()
	var claimed store.BusySendForce
	f.drive = func(pause int, woke bool) {
		if pause != 0 {
			return
		}
		if !woke {
			t.Error("committed force claim did not notify its route")
		}
		row, err := f.c.Get(f.id)
		if err != nil || row.Delivery == nil || row.Delivery.Force == nil {
			t.Fatalf("get after claim = %+v, %v; want stored force", row.Delivery, err)
		}
		got, err := e.st.ReadBusySendForce(row.Delivery.Force.ForceID)
		if err != nil || got.ForceResult == nil {
			t.Fatalf("read committed claim = %+v, %v", got, err)
		}
		claimed = *got.ForceResult
	}
	var failed atomic.Bool
	stop, err := api.ObserveClientSQLiteForTest(f.c, func(d driver.Driver) driver.Driver {
		return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
			if strings.Contains(q, "UPDATE busy_send_forces SET outcome") && strings.Contains(q, "call_ended_at_ms") && !failed.Swap(true) {
				return errors.New("injected force call-end write failure")
			}
			return nil
		}})
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.c.SendKeys(api.SendKeysParams{InstanceID: f.id, Text: "unconfirmed", ConfirmedDelivery: ptr(false), Force: ptr(true)})
	if endErr := stop(context.Background()); endErr != nil {
		t.Fatal(endErr)
	}
	if !failed.Load() || claimed.ForceID == "" {
		t.Fatal("fault did not reach call-end after a committed claim")
	}
	if res.Delivery == nil || res.Delivery.Wait == nil {
		t.Fatalf("accepted send = %+v, %v; want its pre-force Held Result", res, err)
	}
	want := busyHeld(f.id, "", "", "earlier_message", res.Delivery.Wait.Since)
	want.Wait.Earlier = &api.DeliveryPair{CallerUUID: busyCaller, RequestID: "a"}
	busyAcceptedForceError(t, f, res, err, want)
	adviceAssertPhrase(t, err, "do not send it again: call force-delivery to force the agent's Held Messages")
	adviceAssertPhrase(t, err, "get-force reads it, and the agent's next eligible event or an explicit send-keys or force-delivery "+
		"finishes it once its recorded deadline has passed; do not treat it as refused")
	if claimed.OwnerCallID == "" || claimed.Revision != 1 || claimed.LaunchID != f.route.dest.LaunchID ||
		claimed.LaunchToken != f.route.dest.LaunchToken || claimed.CallDeadlineMillis != entry.Add(15*time.Second).UnixMilli() ||
		claimed.CallEndedAtMillis != 0 || claimed.EndedAtMillis != 0 || claimed.Outcome != store.BusySendForceRunning {
		t.Errorf("committed claim = %+v; want owned running force with a finite 15s deadline and no end", claimed)
	}
	if stored, err := e.st.ReadBusySendForce(claimed.ForceID); err != nil || stored.ForceResult == nil ||
		!reflect.DeepEqual(*stored.ForceResult, claimed) {
		t.Errorf("force after failed cleanup = %+v, %v; want unchanged claim %+v", stored, err, claimed)
	}
	found, err := f.c.GetForce(api.GetForceParams{ForceID: claimed.ForceID})
	if err != nil || found.ForceResult == nil {
		t.Fatalf("get-force as advised = %+v, %v", found, err)
	}
	running := *found.ForceResult
	wantForce := api.ForceResult{ForceID: claimed.ForceID, Outcome: "running", StartedAt: time.UnixMilli(entry.UnixMilli()).UTC(),
		CarriedPairs: []api.DeliveryPair{{CallerUUID: busyCaller, RequestID: "a"}}, CarriedResults: running.CarriedResults}
	if !reflect.DeepEqual(running, wantForce) || len(running.CarriedResults) != 1 {
		t.Errorf("stored force = %+v; want %+v with a's current Result", running, wantForce)
	}
	f.assertRecorded(t, running)
	before := busyFacts(t, e.dbPath, f.id)
	// Crossing the deadline alone and reading never release or replay anything.
	e.clock.Advance(entry.Add(15*time.Second + time.Millisecond).Sub(e.clock.Now()))
	f.assertRecorded(t, running)
	if !reflect.DeepEqual(busyFacts(t, e.dbPath, f.id), before) {
		t.Error("time or a read changed Message custody")
	}
	f.assertReleased(t, claimed.ForceID, func(t *testing.T, f *forceAgent) {
		// The advised explicit send may repeat a's pair: it accepts nothing new.
		busyAdmit(t, f.c, api.SendKeysParams{InstanceID: f.id, Text: "hello", ConfirmedDelivery: ptr(true), CallerUUID: ptr(busyCaller),
			DeliveryRequestID: "a"})
	})
	if got := storefix.ReadBusySendCounts(t, e.dbPath); got.Messages != 2 || got.Pairs != 1 || got.Forces != 1 ||
		len(f.route.issued) != 0 || paneInputs(e) != 0 {
		t.Errorf("after recovery records = %+v, issued = %d, pane input = %d; want two Messages, one pair, one force, no replay",
			got, len(f.route.issued), paneInputs(e))
	}
}
