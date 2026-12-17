package hook_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.ar9: keep the regression executable against the pre-fix revision too.
// The real output assertions below still run when that revision lacks the flag.
func startupRewakeConfig(t *testing.T, e *wakeEnv) hook.HandleConfig {
	t.Helper()
	hc := hookConfig(envHook(e.id, ""), e.parent)
	hc.Self = wakeHelper
	hc.Now = e.now
	f := reflect.ValueOf(&hc).Elem().FieldByName("ClaudeStartupRewake")
	if f.IsValid() {
		f.SetBool(true)
	}
	return hc
}

// b.ar9: neither sibling ordering may claim before its own identity write,
// touch a file from the async entry, or overwrite a turn that has started.
func TestClaudeStartupRewakeIdentityOrder(t *testing.T) {
	for _, source := range []string{"startup", "resume"} {
		for _, syncFirst := range []bool{false, true} {
			t.Run(source+"/sync-first="+strconv.FormatBool(syncFirst), func(t *testing.T) {
				e := newWakeEnv(t, store.StatePending, apitest.WithTurnStarts(0), apitest.WithRawAgentArgs(`["--model","opus"]`))
				e.admit(t, "m1", "already Held")
				payload := e.payload(t, "session-start-startup.json", map[string]any{
					"source": source, "transcript_path": writeTranscript(t, wakeSession),
				})
				if syncFirst {
					e.fire(t, payload)
				}
				hc := startupRewakeConfig(t, e)
				hc.TouchBusySendWake = func(string) error { t.Error("async startup touched the wake"); return nil }
				hc.PrepareBusySendWake = func(string, string) (string, error) { t.Error("async startup prepared a watch"); return "", nil }
				stdout, stderr := &bytes.Buffer{}, &wakeStderr{keep: -1}
				stderr.before = func() {
					row := mustGetSpawn(t, e.st, e.id)
					if row.State != store.StateWaiting || row.SessionID != wakeSession {
						t.Errorf("output before own SessionStart write: %+v", row)
					}
				}
				hc.Stderr = stderr
				err := hook.Handle(context.Background(), bytes.NewReader(payload), stdout, e.st, hc, newSilentLogger())
				body := "[agent-director: message 1 of 1]\nalready Held"
				if err != hook.ErrRewake || stdout.Len() != 0 || stderr.String() != body {
					t.Fatalf("async startup: err=%v stdout=%q stderr=%q; want one complete hand-over", err, stdout.String(), stderr.String())
				}
				if got := e.observe(t); got.HeldCount != 0 || got.AwaitingTurnStart != 1 {
					t.Fatalf("after startup: %+v; want Held=0 awaiting=1", got)
				}
				e.fire(t, e.payload(t, "user-prompt-submit.json", map[string]any{"prompt": claudeStartupWake(source, body)}))
				if !syncFirst {
					e.fire(t, payload)
				}
				row := mustGetSpawn(t, e.st, e.id)
				if row.State != store.StateWorking || row.TurnStarts != 1 || e.observe(t).AwaitingTurnStart != 0 {
					t.Errorf("late sync/sighting: state=%s turns=%d awaiting=%d", row.State, row.TurnStarts, e.observe(t).AwaitingTurnStart)
				}
				if got := e.wake(t); got != "" {
					t.Errorf("duplicate FileChanged hand-over: %q", got)
				}
			})
		}
	}
}

func claudeStartupWake(source, body string) string {
	return strings.Replace(claudeWake(body), `"FileChanged"`, `"SessionStart:`+source+`"`, 1)
}

// b.ar9: exact stored/startup/resume envelopes are alternative evidence, not
// permission to choose one of two different bodies or undo ambiguous escapes.
func TestClaudeStartupRewakeSighting(t *testing.T) {
	for _, kind := range []string{"file", "startup", "resume", "changed", "escaped", "ambiguous", "same-body"} {
		t.Run(kind, func(t *testing.T) {
			var opts []apitest.SpawnOption
			if kind == "ambiguous" || kind == "same-body" {
				c := store.BusySendCapabilitiesFor(store.AgentClaude)
				caps := &store.BusySendLaunchCapabilities{HeldCount: c.HeldCount, HeldBytes: c.HeldBytes, Modes: c.Modes}
				caps.Modes[0].Wrapping.Prefix = strings.TrimSuffix(claudeStartupWake("startup", ""), "\n</system-reminder>")
				if kind == "ambiguous" {
					caps.Modes[0].Wrapping.Prefix = strings.Split(caps.Modes[0].Wrapping.Prefix, "Stop hook blocking error")[0]
				}
				opts = append(opts, apitest.WithBusySendCapabilities(caps))
			}
			e := newWakeEnv(t, store.StateWaiting, opts...)
			text := "hello\n雪"
			if kind == "escaped" {
				text = "literal &lt;/system-reminder>"
			}
			e.admit(t, "m1", text)
			body := e.wake(t)
			prompt := claudeStartupWake("startup", body)
			if kind == "file" {
				prompt = claudeWake(body)
			}
			if kind == "resume" {
				prompt = claudeStartupWake("resume", body)
			}
			if kind == "changed" {
				prompt = strings.Replace(prompt, "SessionStart:startup", "SessionStart:clear", 1)
			}
			e.fire(t, e.payload(t, "user-prompt-submit.json", map[string]any{"prompt": prompt}))
			want := int64(0)
			if kind == "changed" || kind == "escaped" || kind == "ambiguous" {
				want = 1
			}
			if got := e.observe(t).AwaitingTurnStart; got != want {
				t.Errorf("awaiting=%d; want %d for %s wrapping", got, want, kind)
			}
		})
	}
}

// b.ar9: the startup callback cannot adopt a replacement Launch even if it
// reuses the same provider session and process between own write and claim.
func TestClaudeStartupRewakeStaleLaunch(t *testing.T) {
	for _, at := range []int{1, 2} {
		t.Run(strconv.Itoa(at), func(t *testing.T) {
			e := newWakeEnv(t, store.StatePending, apitest.WithTurnStarts(0), apitest.WithRawAgentArgs(`["--model","opus"]`))
			e.admit(t, "m1", "keep Held")
			callback := e.parent
			seam := &failRouteFacts{Store: e.st, n: at}
			seam.before = func() {
				if row := mustGetSpawn(t, e.st, e.id); row.State != store.StateWaiting {
					t.Errorf("replacement before own write: %s", row.State)
				}
				e.fire(t, e.payload(t, "session-end-prompt-input-exit.json", nil))
				e.resume(t, ssgPane("4444444444444444", callback.PID), nil)
			}
			hc := startupRewakeConfig(t, e)
			stdout, stderr := &bytes.Buffer{}, &wakeStderr{keep: -1}
			hc.Stderr = stderr
			payload := e.payload(t, "session-start-startup.json", map[string]any{"transcript_path": writeTranscript(t, wakeSession)})
			err := hook.Handle(context.Background(), bytes.NewReader(payload), stdout, seam, hc, newSilentLogger())
			if err != nil || stdout.Len() != 0 || stderr.Len() != 0 || !seam.fired {
				t.Fatalf("stale startup: %v stdout=%q stderr=%q replacement=%t", err, stdout.String(), stderr.String(), seam.fired)
			}
			if got := e.observe(t); got.HeldCount != 1 || got.AwaitingTurnStart != 0 {
				t.Errorf("replacement custody: %+v", got)
			}
		})
	}
}

// b.ar9/TR2: startup/resume must never borrow a running force's authority.
// The synthetic equal-wrapper snapshot removes the later size mismatch as a
// possible backstop, so selecting force delivery would visibly issue input.
func TestClaudeStartupRewakeRunningForce(t *testing.T) {
	for _, source := range []string{"startup", "resume"} {
		for _, sameWrapper := range []bool{false, true} {
			t.Run(source+"/same-wrapper="+strconv.FormatBool(sameWrapper), func(t *testing.T) {
				var opts []apitest.SpawnOption
				if sameWrapper {
					c := store.BusySendCapabilitiesFor(store.AgentClaude)
					caps := &store.BusySendLaunchCapabilities{HeldCount: c.HeldCount, HeldBytes: c.HeldBytes, Modes: c.Modes}
					caps.Modes[0].Wrapping.Prefix = strings.TrimSuffix(claudeStartupWake(source, ""), "\n</system-reminder>")
					opts = append(opts, apitest.WithBusySendCapabilities(caps))
				}
				e := newWakeEnv(t, store.StateWaiting, opts...)
				e.admit(t, "m1", "force owns this")
				c := e.force(t)
				e.admit(t, "m2", "later Held")
				before := e.forceResult(t, c)
				handover, err := e.st.ReadBusySendHandover(context.Background(), c.Handover.HandoverID)
				if err != nil {
					t.Fatal(err)
				}
				message := e.result(t, "m1")
				seam := &failRouteFacts{Store: e.st}
				seam.read = func(context.Context) { t.Error("startup attempted to read a force prompt") }
				hc := startupRewakeConfig(t, e)
				stdout, stderr := &bytes.Buffer{}, &wakeStderr{keep: -1}
				hc.Stderr = stderr
				payload := e.payload(t, "session-start-startup.json", map[string]any{"source": source})
				err = hook.Handle(context.Background(), bytes.NewReader(payload), stdout, seam, hc, newSilentLogger())
				if err != nil || stdout.Len() != 0 || stderr.Len() != 0 || len(seam.issued) != 0 {
					t.Errorf("startup borrowed force: err=%v stdout=%q stderr=%q issues=%v", err, stdout.String(), stderr.String(), seam.issued)
				}
				after, err := e.st.ReadBusySendHandover(context.Background(), c.Handover.HandoverID)
				if err != nil || !reflect.DeepEqual(after, handover) || after.Prompts[0].Emission != store.BusySendEmissionNone {
					t.Errorf("running force hand-over changed: %+v, %v; before %+v", after, err, handover)
				}
				if got := e.forceResult(t, c); !reflect.DeepEqual(got, before) {
					t.Errorf("running force changed: %+v; before %+v", got, before)
				}
				if got := e.result(t, "m1"); !reflect.DeepEqual(got, message) {
					t.Errorf("force custody changed: %+v; before %+v", got, message)
				}
				e.assertHeld(t, "m2", store.BusySendWaitHandoverInProgress)
				if got := e.observe(t).AwaitingTurnStart; got != 0 {
					t.Errorf("awaiting=%d; want no issuer", got)
				}
			})
		}
	}
}

// b.ar9/TR2: recovery belongs before ordinary eligibility, even when a Dialog
// or the fresh Launch's startup prompt subsequently prevents a hand-over.
func TestClaudeStartupRewakeAbandonedForce(t *testing.T) {
	for _, tc := range []struct{ source, block string }{
		{"startup", ""}, {"resume", ""}, {"resume", "dialog"}, {"startup", "startup-prompt"},
	} {
		t.Run(tc.source+"/"+tc.block, func(t *testing.T) {
			var opts []apitest.SpawnOption
			if tc.block == "startup-prompt" {
				opts = append(opts, apitest.WithRawAgentArgs(`["--model","opus","fix the tests"]`), apitest.WithTurnStarts(0))
			}
			e := newWakeEnv(t, store.StateWaiting, opts...)
			if tc.block == "dialog" {
				if _, err := apitest.SeedPermissionRequest(e.db, e.id, "Bash"); err != nil {
					t.Fatal(err)
				}
			}
			e.admit(t, "m1", "recovered")
			c := e.force(t)
			e.admit(t, "m2", "later")
			e.inCall(c, 15*time.Second+time.Millisecond)
			seam := &failRouteFacts{Store: e.st, n: 2}
			seam.before = func() {
				if f := e.forceResult(t, c); f.Outcome == store.BusySendForceRunning {
					t.Error("ordinary eligibility preceded force recovery")
				}
				h, err := e.st.ReadBusySendHandover(context.Background(), c.Handover.HandoverID)
				if err != nil || h.Open || h.Prompts[0].Emission != store.BusySendEmissionReleased || h.Prompts[0].Transport != "" {
					t.Errorf("abandoned hand-over: %+v, %v", h, err)
				}
				for _, request := range []string{"m1", "m2"} {
					if r := e.result(t, request); r.Class != store.BusySendClassHeld || r.Final || r.Forced {
						t.Errorf("before eligibility %s: %+v; want Held and unforced", request, r)
					}
				}
			}
			hc := startupRewakeConfig(t, e)
			stdout, stderr := &bytes.Buffer{}, &wakeStderr{keep: -1}
			hc.Stderr = stderr
			payload := e.payload(t, "session-start-startup.json", map[string]any{"source": tc.source})
			err := hook.Handle(context.Background(), bytes.NewReader(payload), stdout, seam, hc, newSilentLogger())
			if !seam.fired || stdout.Len() != 0 {
				t.Fatalf("eligibility seam=%t stdout=%q", seam.fired, stdout.String())
			}
			if tc.block == "" {
				want := string(store.RenderBusySendPromptBody([][]byte{[]byte("recovered"), []byte("later")}))
				if err != hook.ErrRewake || stderr.String() != want || len(seam.issued) != 1 {
					t.Fatalf("recovered ordinary output: err=%v stderr=%q issues=%v", err, stderr.String(), seam.issued)
				}
				e.assertRaced(t, "m1", "m2")
			} else {
				if err != nil || stderr.Len() != 0 || len(seam.issued) != 0 {
					t.Errorf("blocked startup: err=%v stderr=%q issues=%v", err, stderr.String(), seam.issued)
				}
				wait := store.BusySendWaitDialog
				if tc.block == "startup-prompt" {
					wait = store.BusySendWaitAgentStarting
				}
				e.assertHeld(t, "m1", wait)
				e.assertHeld(t, "m2", store.BusySendWaitEarlierMessage)
			}
			for _, request := range []string{"m1", "m2"} {
				if r := e.result(t, request); r.Forced {
					t.Errorf("%s retained force authority: %+v", request, r)
				}
			}
		})
	}
}

// b.ar9/TR2: causal facts barriers place FileChanged before the startup claim
// or after that claim but before issue. Only the owner may commit an issuer;
// a send beyond the captured cutoff remains Held behind the issued input.
func TestClaudeStartupRewakeClaimRace(t *testing.T) {
	for _, source := range []string{"startup", "resume"} {
		for _, at := range []int{2, 3} {
			t.Run(source+"/facts="+strconv.Itoa(at), func(t *testing.T) {
				e := newWakeEnv(t, store.StateWaiting)
				e.admit(t, "m1", "first")
				seam := &failRouteFacts{Store: e.st, n: at}
				e.seam = seam
				var competing string
				seam.before = func() {
					competing = e.wake(t)
					e.admit(t, "m2", "after cutoff")
				}
				hc := startupRewakeConfig(t, e)
				stdout, stderr := &bytes.Buffer{}, &wakeStderr{keep: -1}
				hc.Stderr = stderr
				payload := e.payload(t, "session-start-startup.json", map[string]any{"source": source})
				err := hook.Handle(context.Background(), bytes.NewReader(payload), stdout, seam, hc, newSilentLogger())
				body := "[agent-director: message 1 of 1]\nfirst"
				wantErr, wantStartup, wantCompetitor := hook.ErrRewake, body, ""
				if at == 2 {
					wantErr, wantStartup, wantCompetitor = nil, "", body
				}
				if !seam.fired || err != wantErr || stdout.Len() != 0 || stderr.String() != wantStartup || competing != wantCompetitor || len(seam.issued) != 1 {
					t.Fatalf("claim race: seam=%t err=%v stdout=%q startup=%q competitor=%q issues=%v", seam.fired, err, stdout.String(), stderr.String(), competing, seam.issued)
				}
				e.assertRaced(t, "m1")
				if r := e.result(t, "m1"); r.Forced {
					t.Errorf("ordinary issue was forced: %+v", r)
				}
				e.assertHeld(t, "m2", store.BusySendWaitHandoverInProgress)
				later := e.result(t, "m2")
				if o := e.observe(t); o.HeldCount != 1 || o.AwaitingTurnStart != 1 {
					t.Errorf("race custody: %+v", o)
				}
				if got := e.wake(t); got != "" || len(seam.issued) != 1 {
					t.Errorf("duplicate issuer: body=%q issues=%v", got, seam.issued)
				}
				if got := e.result(t, "m2"); !reflect.DeepEqual(got, later) {
					t.Errorf("duplicate callback changed later custody: %+v; before %+v", got, later)
				}
			})
		}
	}
}

// The C hook needs an injectable one-shot touch, analogous to its existing
// preparer. Reflection keeps the absent old field an assertion rather than a
// compiler error; the real touch is always forwarded after observing custody.
func countStaticTouches(t *testing.T, hc *hook.HandleConfig, e *wakeEnv) *int {
	t.Helper()
	calls := new(int)
	field := reflect.ValueOf(hc).Elem().FieldByName("TouchBusySendWake")
	if !field.IsValid() {
		t.Error("option C requires HandleConfig.TouchBusySendWake for exact one-touch observation")
		return calls
	}
	// b.syg: touches run under the notifier's writer lock. A separate WAL
	// reader observes the committed SessionStart without reentering its Store.
	reader, err := store.Open(e.db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	field.Set(reflect.ValueOf(func(path string) error {
		*calls++
		if path != e.endpoint {
			t.Errorf("touch path = %q; want %q", path, e.endpoint)
		}
		row := mustGetSpawn(t, reader, e.id)
		if row.State == store.StatePending || row.SessionID != wakeSession {
			t.Errorf("touch preceded SessionStart's own durable write: %+v", row)
		}
		return store.TouchBusySendWake(path)
	}))
	return calls
}

// b.uc7/C: SessionStart itself emits only a single hint for existing Held work,
// after its own write. No watchPaths-driven watcher restart is requested.
func TestClaudeStaticSessionStart(t *testing.T) {
	for _, tc := range []struct {
		name          string
		held, resumed bool
	}{
		{"empty", false, false}, {"held", true, false},
		{"resumed-empty", false, true}, {"resumed-held", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls *int
			var before store.BusySendResult
			request := "startup"
			if tc.resumed {
				request = "0"
			}
			old := time.Unix(1700000000, 0)
			configure := func(e *wakeEnv, hc *hook.HandleConfig) {
				if tc.held {
					before = e.result(t, request)
				}
				// Resume preparation creates the new Launch's endpoint before
				// SessionStart; carried custody predates MoveToPending.
				path, err := spawn.PrepareBusySendWake(e.st.StoreID(), e.token)
				if err != nil || path != e.endpoint {
					t.Fatalf("prepare endpoint = %q, %v", path, err)
				}
				calls = countStaticTouches(t, hc, e)
				if err := os.Chtimes(e.endpoint, old, old); err != nil {
					t.Fatal(err)
				}
			}
			var e *wakeEnv
			var got string
			if tc.resumed {
				var texts []string
				if tc.held {
					texts = []string{"already Held"}
				}
				e = newResumedWakeEnvWithHeld(t, texts, configure)
				got = e.sessionStartOutput
			} else {
				e = newWakeEnv(t, store.StatePending, apitest.WithTurnStarts(0), apitest.WithRawAgentArgs(`["--model","opus"]`))
				if tc.held {
					e.admit(t, "startup", "already Held")
				}
				hc := hookConfig(envHook(e.id, ""), e.parent)
				configure(e, &hc)
				payload := e.payload(t, "session-start-startup.json", map[string]any{"transcript_path": writeTranscript(t, wakeSession)})
				got = ssgHandleWith(t, e.st, hc, string(payload), newSilentLogger())
			}
			if got != "" {
				t.Errorf("C SessionStart output = %q; want no watchPaths or other output", got)
			}
			want := 0
			if tc.held {
				want = 1
			}
			if *calls != want {
				t.Errorf("SessionStart touches = %d; want %d", *calls, want)
			}
			info, err := os.Stat(e.endpoint)
			if err != nil {
				t.Fatal(err)
			}
			if info.ModTime().Equal(old) == tc.held {
				t.Errorf("Held=%v mtime=%v; want a hint iff Held", tc.held, info.ModTime())
			}
			if got := e.observe(t).HeldCount; got != int64(want) {
				t.Errorf("SessionStart changed custody: Held=%d want %d", got, want)
			}
			if tc.held {
				if after := e.result(t, request); !reflect.DeepEqual(after, before) {
					t.Errorf("SessionStart changed Held result: %+v; want %+v", after, before)
				}
			}
			facts, err := e.st.ReadBusySendRouteFacts(context.Background(), e.id, store.HookGate{})
			if err != nil || facts.TurnStarts != 0 {
				t.Fatalf("unexpected turn after SessionStart: %+v, %v", facts, err)
			}
		})
	}
}

// b.uc7/G5: a nonrepresentable settings matcher keeps the legacy watchPaths
// output; the fallback must not restore a detached helper.
func TestClaudeStaticSessionStartFallback(t *testing.T) {
	for _, bad := range []string{"pipe|part", "new\nline", "cr\rpart"} {
		t.Run(bad, func(t *testing.T) {
			e := newWakeEnv(t, store.StatePending, apitest.WithTurnStarts(0))
			path := filepath.Join(t.TempDir(), bad, "busy-send-wake")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := apitest.SeedBusySendRoute(e.db, e.id, string(store.BusySendRouteClaudeHooks), path); err != nil {
				t.Fatal(err)
			}
			e.endpoint = path
			hc := hookConfig(envHook(e.id, ""), e.parent)
			hc.PrepareBusySendWake = func(string, string) (string, error) { return path, nil }
			payload := e.payload(t, "session-start-startup.json", map[string]any{"transcript_path": writeTranscript(t, wakeSession)})
			out := ssgHandleWith(t, e.st, hc, string(payload), newSilentLogger())
			var got struct {
				HookSpecificOutput struct {
					HookEventName string
					WatchPaths    []string
				}
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("fallback output %q: %v", out, err)
			}
			if got.HookSpecificOutput.HookEventName != "SessionStart" || !reflect.DeepEqual(got.HookSpecificOutput.WatchPaths, []string{path}) {
				t.Errorf("fallback = %q; want recorded watchPaths", out)
			}
		})
	}
}

// b.uc7/H1: any owned parent FileChanged can drain Held custody; the callback's
// file_path is a hint and is not delivery authority. Ownership gates still apply.
func TestClaudeStaticWakeOtherPath(t *testing.T) {
	for _, path := range []string{"/some/other/file", ""} {
		t.Run(strings.ReplaceAll(path, "/", "_"), func(t *testing.T) {
			e := newWakeEnv(t, store.StateWaiting)
			e.admit(t, "other-path", "wake on another watched file")
			stdout, stderr := &wakeStderr{keep: -1}, &wakeStderr{keep: -1}
			hc := hookConfig(envHook(e.id, ""), e.parent)
			hc.Self, hc.Stderr = wakeHelper, stderr
			err := hook.Handle(context.Background(), strings.NewReader(string(e.fileChanged(t, map[string]any{"file_path": path}))), stdout, e.st, hc, newSilentLogger())
			want := "[agent-director: message 1 of 1]\nwake on another watched file"
			if err != hook.ErrRewake || stderr.String() != want || stdout.String() != "" || e.observe(t).HeldCount != 0 {
				t.Errorf("other-path callback = %v stdout=%q stderr=%q Held=%d; want one owned claim", err, stdout.String(), stderr.String(), e.observe(t).HeldCount)
			}
		})
	}
}
