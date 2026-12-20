package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// paneParent is a hook's parent process: the row's recorded pane process.
type paneParent struct {
	pid   int
	start string
}

func (p paneParent) StartTime(pid int) (string, bool, bool) {
	if pid != p.pid {
		return "", false, true
	}
	return p.start, true, true
}
func (paneParent) CommandName(int) (string, bool) { return "claude", true }
func (paneParent) PPID(int) (int, bool)           { return 0, false }

// wakeBuffer is a hook's error stream in memory that takes a write deadline,
// as the route requires of its output (code repair 2, R2-2).
type wakeBuffer struct{ bytes.Buffer }

func (*wakeBuffer) SetWriteDeadline(time.Time) error { return nil }

// brokenStderr is a hook's error stream that takes a write deadline but no byte.
type brokenStderr struct{}

func (brokenStderr) Write([]byte) (int, error)        { return 0, errors.New("write |1: broken pipe") }
func (brokenStderr) SetWriteDeadline(time.Time) error { return nil }

// fireClaudeHook runs Claude hook event with fields, in session, for id's row
// from its own pane process with a readable helper identity and stderr, as
// the agent's settings run it, on e's clock; it must write nothing on stdout.
func fireClaudeHook(t *testing.T, e *killEnv, id, session, event string, fields map[string]any, stderr io.Writer) error {
	t.Helper()
	row, err := e.st.GetSpawn(id)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"hook_event_name": event, "session_id": session, "transcript_path": "/x/" + session + ".jsonl"}
	maps.Copy(payload, fields)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	p := paneParent{pid: row.Identity.PanePID, start: row.Identity.PaneStarttime}
	hc := hook.HandleConfig{
		Env: func(k string) string {
			if k == "AGENT_DIRECTOR_INSTANCE_ID" {
				return id
			}
			return ""
		},
		ParentPID:           func() int { return p.pid },
		ParentProc:          p,
		Self:                func() store.ProcessIdentity { return store.ProcessIdentity{PID: 4242, Starttime: "4242"} },
		Stderr:              stderr,
		ClaudeStartupPrompt: spawn.HasClaudeStartupPrompt, // as cmd/agent-director wires it
		Now:                 e.clock.Now,
	}
	var stdout bytes.Buffer
	err = hook.Handle(context.Background(), bytes.NewReader(raw), &stdout, e.st, hc, nil)
	if stdout.Len() != 0 {
		t.Errorf("%s hook stdout = %q; want nothing", event, stdout.String())
	}
	return err
}

// coveredSend sends p through api.SendKeys on the real store with the
// native-input fixture's backend installed (newNativeSubmissionEnv), failing
// unless it is accepted; it returns the stored Result.
func coveredSend(t *testing.T, e *nativeSubmissionEnv, p api.SendKeysParams) api.DeliveryResult {
	t.Helper()
	res, err := api.SendKeys(e.st, e.rec, e.env, p)
	if err != nil || res.Delivery == nil {
		t.Fatalf("SendKeys(%q) = %+v, %v; want an accepted Result", p.Text, res, err)
	}
	return *res.Delivery
}

// assertNoInputPath fails unless no call reached either input path (SR-3.9):
// the native-input backend was never opened and the pane got no text, Enter
// or key.
func assertNoInputPath(t *testing.T, e *nativeSubmissionEnv) {
	t.Helper()
	inputs := len(e.rec.SocketCallsOf(tmux.CallSendText)) + len(e.rec.SocketCallsOf(tmux.CallSendEnter)) + len(e.rec.SocketCallsOf(tmux.CallSendKey))
	if e.b.opened != 0 || inputs != 0 {
		t.Errorf("native-input opens %d, pane inputs %d; want neither input path reached", e.b.opened, inputs)
	}
}

// TestBusySendClaudeHookRoute (SR-3.9, SR-5.6; M2 P-C4.2): a covered Claude
// agent's Messages reach it only through its own hooks. Once its wake wrote a
// prompt, get and status show awaiting_turn_start 1, and reading them changes
// nothing; the agent's exact sighting brings it to 0 and closes issued custody.
// After a later Stop makes ordinary delivery eligible, a wake whose output
// failed leaves it 1. No send and no wake
// reaches the native composer or the pane: delivered, with output that failed,
// or with no route recorded.
func TestBusySendClaudeHookRoute(t *testing.T) {
	t.Parallel()
	ne := newNativeSubmissionEnv(t)
	e := ne.killEnv
	c, _ := e.client(t)
	session := uuid.NewString()
	r := e.seedRow(t, killRowSpec{SessionID: session})
	noRoute := e.seedRow(t, killRowSpec{SessionID: session})
	seedBusyCovered(t, e, r.ID, noRoute.ID)
	wake, _ := busyWake(t, e, r.ID)
	changed := map[string]any{"file_path": wake, "event": "change"}
	awaiting := func(want int64) {
		t.Helper()
		row, err := c.Get(r.ID)
		if err != nil || row.Delivery == nil || row.Delivery.AwaitingTurnStart != want {
			t.Errorf("get delivery = %+v, %v; want awaiting_turn_start %d", row.Delivery, err, want)
		}
		status, err := c.Status(r.ID)
		if err != nil || status.Delivery == nil || status.Delivery.AwaitingTurnStart != want {
			t.Errorf("status delivery = %+v, %v; want awaiting_turn_start %d", status.Delivery, err, want)
		}
	}

	coveredSend(t, ne, api.SendKeysParams{InstanceID: r.ID, Text: "hello"})
	awaiting(0)
	var stderr wakeBuffer
	const body = "[agent-director: message 1 of 1]\nhello"
	if err := fireClaudeHook(t, e, r.ID, session, "FileChanged", changed, &stderr); !errors.Is(err, hook.ErrRewake) || stderr.String() != body {
		t.Fatalf("wake = %v, wrote %q; want ErrRewake with %q", err, stderr.String(), body)
	}
	facts := busyFacts(t, e.dbPath, r.ID)
	awaiting(1)
	awaiting(1)
	if got := busyFacts(t, e.dbPath, r.ID); !reflect.DeepEqual(got, facts) {
		t.Errorf("busy-send core after get and status = %+v; want unchanged %+v", got, facts)
	}
	if err := fireClaudeHook(t, e, r.ID, session, "UserPromptSubmit", map[string]any{"prompt": claudeWakePrompt(body)}, nil); err != nil {
		t.Fatal(err)
	}
	awaiting(0)
	if got := busyFacts(t, e.dbPath, r.ID); len(got.Messages) != 1 || got.Messages[0].Place != "closed" {
		t.Fatalf("after sighting, before Stop: %+v; want the written wake's custody closed", got.Messages)
	}

	if err := fireClaudeHook(t, e, r.ID, session, "Stop", nil, nil); err != nil {
		t.Fatal(err)
	}
	coveredSend(t, ne, api.SendKeysParams{InstanceID: r.ID, Text: "again"})
	if err := fireClaudeHook(t, e, r.ID, session, "FileChanged", changed, brokenStderr{}); err != nil {
		t.Errorf("wake whose output failed = %v; want nil (exit 0)", err)
	}
	awaiting(1)

	held := coveredSend(t, ne, api.SendKeysParams{InstanceID: noRoute.ID, Text: "no route"})
	stderr.Reset()
	if err := fireClaudeHook(t, e, noRoute.ID, session, "FileChanged", changed, &stderr); err != nil || stderr.Len() != 0 ||
		held.Wait == nil || held.Wait.Reason != "route_unavailable" {
		t.Errorf("wake with no route = %v, wrote %q, Message %+v; want nothing written, Held route_unavailable", err, stderr.String(), held)
	}
	assertNoInputPath(t, ne)
}

// claudeWakePrompt is body as the agent's UserPromptSubmit hook receives a
// wake: Claude Code's measured asyncRewake wrapping (Research t1.p8z.9e).
func claudeWakePrompt(body string) string {
	return "<task-notification>\n<summary>Stop hook feedback</summary>\n</task-notification>\n<system-reminder>\n" +
		`Stop hook blocking error from command "FileChanged": ` + body + "\n</system-reminder>"
}

// TestBusySendClaudeForceRoute (SR-3.4, SR-3.5, SR-4.3, SR-3.9; M1
// ForceAdmissionSound at the real sighting, ForceFencedAtCallEnd and
// NoOrphanForceClaim after the call; M2 P-C4.4): force-delivery on a live
// covered Claude agent holding a, b and c, one prompt each, through the
// agent's own hooks while the call waits on virtual time. The call's
// notification after its claim makes the FileChanged wake issue prompt a;
// another callback, with a's output complete but unsighted (no order),
// issues nothing. The agent's sighting of a admits and orders it, touching no wake; only
// the call's next notification brings the wake that issues b. With b unsighted
// the call returns pending at its 12 s active phase, c Held again. A callback
// after the call issues nothing; b's later sighting makes the force
// handed_over; and c goes by ordinary delivery at the next turn end, unforced.
// Nothing reaches the native composer or the pane.
func TestBusySendClaudeForceRoute(t *testing.T) {
	t.Parallel()
	ne := newNativeSubmissionEnv(t)
	f := newForceAgent(t, ne.killEnv)
	texts := map[string]string{"a": strings.Repeat("a", 5000), "b": strings.Repeat("b", 5000), "c": strings.Repeat("c", 5000)}
	for _, request := range []string{"a", "b", "c"} {
		f.send(t, request, texts[request])
	}
	prompt := func(request string) string { return "[agent-director: message 1 of 1]\n" + texts[request] }
	changed := map[string]any{"file_path": f.wake, "event": "change"}
	wake := func() string {
		t.Helper()
		var stderr wakeBuffer
		err := fireClaudeHook(t, f.e, f.id, f.session, "FileChanged", changed, &stderr)
		if err != nil && !errors.Is(err, hook.ErrRewake) || errors.Is(err, hook.ErrRewake) != (stderr.Len() > 0) {
			t.Errorf("FileChanged = %v after writing %d bytes; want ErrRewake exactly for a written prompt", err, stderr.Len())
		}
		return stderr.String()
	}
	sight := func(request string) {
		t.Helper()
		if err := fireClaudeHook(t, f.e, f.id, f.session, "UserPromptSubmit", map[string]any{"prompt": claudeWakePrompt(prompt(request))}, nil); err != nil {
			t.Fatal(err)
		}
		if f.touched() {
			t.Errorf("the sighting of %s touched the wake; want only the force's call to", request)
		}
	}
	var issued []string
	f.drive = func(pause int, woke bool) {
		switch {
		case woke:
			issued = append(issued, wake())
		case pause == 1:
			if got := wake(); got != "" {
				t.Errorf("a callback with a unsighted wrote %d bytes; want nothing", len(got))
			}
			sight("a")
		}
	}

	got, _ := f.force(t)

	f.drive = nil
	if !slices.Equal(issued, []string{prompt("a"), prompt("b")}) || !slices.Equal(f.woke, []int{0, 2}) || len(f.paused) != 120 {
		t.Errorf("the call notified the route by pauses %v in %d pauses, issuing %d prompts; want a, b by pauses [0 2] in 120",
			f.woke, len(f.paused), len(issued))
	}
	if got.Outcome != "pending" || got.Reason != "awaiting_admission" {
		t.Errorf("force_result = %+v; want pending awaiting_admission", got)
	}
	var held []string
	for i, m := range busyFacts(t, f.e.dbPath, f.id).Messages {
		if m.Place == "held" {
			held = append(held, []string{"a", "b", "c"}[i])
		}
	}
	if !slices.Equal(held, []string{"c"}) || !f.touched() {
		t.Errorf("Held after the call = %v; want c alone, and the route notified", held)
	}
	if got := wake(); got != "" {
		t.Errorf("a callback after the call wrote %d bytes; want nothing while b awaits its sighting", len(got))
	}
	sight("b")
	if found, err := f.c.GetForce(api.GetForceParams{ForceID: got.ForceID}); err != nil || found.ForceResult == nil ||
		found.ForceResult.Outcome != "handed_over" || found.ForceResult.Reason != "admitted" {
		t.Errorf("get-force after b's sighting = %+v, %v; want handed_over admitted", found.ForceResult, err)
	}
	if err := fireClaudeHook(t, f.e, f.id, f.session, "Stop", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := wake(); got != prompt("c") {
		t.Errorf("the wake after the next turn end wrote %d bytes; want c alone by ordinary delivery", len(got))
	}
	if c, err := f.c.GetDelivery(api.GetDeliveryParams{CallerUUID: busyCaller, DeliveryRequestID: "c"}); err != nil || c.Result == nil || c.Result.Forced {
		t.Errorf("c = %+v, %v; want delivered, not forced", c.Result, err)
	}
	assertNoInputPath(t, ne)
}

// b.x5p: a recovered end supplies one content-free wake. Only the owned
// callback emits a prompt; repeated reads/late Stop cannot reissue custody.
// Two failed turns admit two distinct Messages, with no empty-queue loop.
func TestBusySendClaudeRecoveredTurns(t *testing.T) {
	t.Parallel()
	ne := newNativeSubmissionEnv(t)
	e := ne.killEnv
	data := claudeTurnFixture(t, nil)
	r, path := seedClaudeTurn(t, e, data, claudeTurnPrompt)
	seedBusyCovered(t, e, r.ID)
	wake, touched := busyWake(t, e, r.ID)
	c, _ := e.client(t)
	changed := map[string]any{"file_path": wake, "event": "change"}
	callback := func(want string) {
		t.Helper()
		var stderr wakeBuffer
		err := fireClaudeHook(t, e, r.ID, claudeTurnSession, "FileChanged", changed, &stderr)
		if stderr.String() != want || (want != "" && !errors.Is(err, hook.ErrRewake)) || (want == "" && err != nil) {
			t.Errorf("callback = %q, %v; want %q", stderr.String(), err, want)
		}
	}
	for i, text := range []string{"first distinct Message", "second distinct Message"} {
		delivery := coveredSend(t, ne, api.SendKeysParams{InstanceID: r.ID, Text: text})
		if delivery.Class != "held" || delivery.Wait == nil || delivery.Wait.Reason != "turn_running" {
			t.Fatalf("admission = %+v; want Held turn_running", delivery)
		}
		touched() // Discard admission's notification, already consumed while working.
		callback("")
		if i == 1 {
			// The previous Message's prompt is now the failed, correlated turn.
			writeClaudeTurn(t, path, bytes.ReplaceAll(data, []byte(claudeTurnPrompt), []byte(claudeTurnNext)))
		}
		got, err := c.Get(r.ID)
		if err != nil || got.State != store.StateWaiting || !touched() {
			t.Fatalf("recovery %d = %s, %v; want waiting and one wake touch", i+1, got.State, err)
		}
		// A read may notify but must never emit a prompt itself.
		facts := busyFacts(t, e.dbPath, r.ID)
		if len(facts.Messages) != i+1 || facts.Messages[i].Place != "held" {
			t.Fatalf("before owned callback: %+v; want next Message still Held", facts.Messages)
		}
		if _, err := c.Status(r.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Get(r.ID); err != nil {
			t.Fatal(err)
		}
		if touched() {
			t.Error("repeated reads touched the wake without a new recovery")
		}
		body := "[agent-director: message 1 of 1]\n" + text
		callback(body)
		callback("") // Awaiting take evidence fences duplicate callbacks.
		if err := fireClaudeHook(t, e, r.ID, claudeTurnSession, "Stop", map[string]any{"transcript_path": path}, nil); err != nil {
			t.Fatal(err)
		}
		touched() // A genuine late Stop may send another content-free hint.
		callback("")
		prompt := claudeTurnNext
		if i == 1 {
			prompt = "66666666-6666-4666-8666-666666666666"
		}
		startClaudeTurn(t, e, r.ID, path, prompt, claudeWakePrompt(body))
		facts = busyFacts(t, e.dbPath, r.ID)
		if len(facts.Messages) != i+1 {
			t.Fatalf("Messages after sighting: %+v", facts.Messages)
		}
		for _, message := range facts.Messages {
			if message.Place != "closed" {
				t.Errorf("sighted Message custody = %s; want closed", message.Place)
			}
		}
	}
	// The last admitted turn also fails, now with no Held work.
	writeClaudeTurn(t, path, bytes.ReplaceAll(data, []byte(claudeTurnPrompt), []byte("66666666-6666-4666-8666-666666666666")))
	touched()
	got, err := c.Get(r.ID)
	if err != nil || got.State != store.StateWaiting || touched() {
		t.Errorf("empty-queue recovery = %s, %v; want waiting without wake touch", got.State, err)
	}
	callback("")
	assertNoInputPath(t, ne)
}

// b.x5p: a hint cannot override a new turn, Dialog or earlier Awaiting input.
// Reads with no qualified recovery must never become periodic wake sources.
func TestBusySendClaudeRecoveryDeliveryGuards(t *testing.T) {
	t.Parallel()
	for _, hold := range []string{"new turn", "dialog", "awaiting", "no recovery", "empty queue"} {
		t.Run(hold, func(t *testing.T) {
			t.Parallel()
			ne := newNativeSubmissionEnv(t)
			e := ne.killEnv
			data := claudeTurnFixture(t, nil)
			r, path := seedClaudeTurn(t, e, data, claudeTurnPrompt)
			seedBusyCovered(t, e, r.ID)
			wake, touched := busyWake(t, e, r.ID)
			c, _ := e.client(t)
			changed := map[string]any{"file_path": wake, "event": "change"}
			callback := func(want string) {
				t.Helper()
				var stderr wakeBuffer
				err := fireClaudeHook(t, e, r.ID, claudeTurnSession, "FileChanged", changed, &stderr)
				if stderr.String() != want || (want != "" && !errors.Is(err, hook.ErrRewake)) || (want == "" && err != nil) {
					t.Fatalf("guard callback = %q, %v; want %q", stderr.String(), err, want)
				}
			}
			if hold == "awaiting" {
				// Issue an earlier Message, deliberately withholding its sighting.
				if err := fireClaudeHook(t, e, r.ID, claudeTurnSession, "Stop", map[string]any{"transcript_path": path}, nil); err != nil {
					t.Fatal(err)
				}
				coveredSend(t, ne, api.SendKeysParams{InstanceID: r.ID, Text: "earlier unsighted"})
				callback("[agent-director: message 1 of 1]\nearlier unsighted")
				startClaudeTurn(t, e, r.ID, path, claudeTurnNext, "unrelated pane prompt")
				writeClaudeTurn(t, path, bytes.ReplaceAll(data, []byte(claudeTurnPrompt), []byte(claudeTurnNext)))
			}
			if hold != "empty queue" {
				coveredSend(t, ne, api.SendKeysParams{InstanceID: r.ID, Text: "must remain Held"})
			}
			touched()
			if hold == "no recovery" {
				writeClaudeTurn(t, path, bytes.ReplaceAll(data, []byte(`"prompt_too_long"`), []byte(`"unknown_error"`)))
			}
			if hold == "dialog" {
				if _, err := apitest.SeedPermissionRequest(e.dbPath, r.ID, "Bash"); err != nil {
					t.Fatal(err)
				}
			}
			first, err := c.Get(r.ID)
			if err != nil {
				t.Fatal(err)
			}
			if (hold == "empty queue" || hold == "awaiting") && first.State != store.StateWaiting {
				t.Errorf("%s recovery = %s; want waiting", hold, first.State)
			}
			shouldWake := hold == "new turn"
			if woke := touched(); woke != shouldWake {
				t.Errorf("%s recovery wake = %t; want %t", hold, woke, shouldWake)
			}
			if hold == "new turn" {
				if first.State != store.StateWaiting {
					t.Errorf("recovery before new start = %s; want waiting", first.State)
				}
				// Commit B after the recovery hint, before the callback.
				startClaudeTurn(t, e, r.ID, path, claudeTurnNext, "new live turn")
			}
			for range 2 {
				if _, err := c.Get(r.ID); err != nil {
					t.Fatal(err)
				}
				if touched() {
					t.Error("read touched wake without a newly eligible recovered end")
				}
			}
			callback("")
			got, err := c.Get(r.ID)
			if err != nil || got.Delivery == nil {
				t.Fatalf("guarded delivery = %+v, %v", got.Delivery, err)
			}
			wantHeld, wantAwaiting := int64(1), int64(0)
			if hold == "empty queue" {
				wantHeld = 0
			}
			if hold == "awaiting" {
				wantAwaiting = 1
			}
			if got.Delivery.HeldCount != wantHeld || got.Delivery.AwaitingTurnStart != wantAwaiting {
				t.Errorf("guarded queue = %+v; want held %d awaiting %d", got.Delivery, wantHeld, wantAwaiting)
			}
			assertNoInputPath(t, ne)
		})
	}
}

// recoveryWakeStore observes the real recovery commit's returned hint without
// replacing its transaction, eligibility checks or the API's notification.
type recoveryWakeStore struct {
	*store.Store
	commits int
	wake    string
}

func (s *recoveryWakeStore) EndClaudeTurnSample(sample store.ClaudeTurnSample, wait time.Duration) (bool, string, error) {
	applied, wake, err := s.Store.EndClaudeTurnSample(sample, wait)
	s.commits++
	s.wake = wake
	return applied, wake, err
}

// b.x5p, test-review blocker 1: real force/pause claims suppress recovery's
// hint even with Held > 0 and Awaiting = 0. Recovery itself still commits.
func TestBusySendClaudeRecoveryClaimHolds(t *testing.T) {
	t.Parallel()
	for _, hold := range []string{"none", "running force", "standing pause"} {
		t.Run(hold, func(t *testing.T) {
			t.Parallel()
			ne := newNativeSubmissionEnv(t)
			e := ne.killEnv
			data := claudeTurnFixture(t, nil)
			r, path := seedClaudeTurn(t, e, data, claudeTurnPrompt)
			seedBusyCovered(t, e, r.ID)
			wake, touched := busyWake(t, e, r.ID)
			pub, err := e.st.GetBusySendPublishedLaunch(r.ID)
			if err != nil {
				t.Fatal(err)
			}
			switch hold {
			case "running force":
				coveredSend(t, ne, api.SendKeysParams{InstanceID: r.ID, Text: "force owns this Message"})
				claim, err := e.st.ClaimBusySendForce(context.Background(), store.BusySendForceClaimRequest{
					InstanceID: r.ID, Launch: pub, ForceID: uuid.NewString(), OwnerCallID: uuid.NewString(),
					ActiveBudget: time.Minute, CleanupBudget: time.Second, At: e.clock.Now()})
				if err != nil || claim.Handover == nil || claim.Force.Outcome != store.BusySendForceRunning {
					t.Fatalf("force claim = %+v, %v; want running", claim, err)
				}
			case "standing pause":
				// The conditional claim starts while waiting. A later external
				// prompt may report working without releasing its standing fence.
				if err := fireClaudeHook(t, e, r.ID, claudeTurnSession, "Stop", map[string]any{"transcript_path": path}, nil); err != nil {
					t.Fatal(err)
				}
				claim, err := e.st.ClaimBusySendPauseWithin(context.Background(), store.BusySendPauseRequest{
					InstanceID: r.ID, LaunchID: pub.LaunchID, LaunchToken: pub.LaunchToken,
					OwnerCallID: uuid.NewString(), Deadline: e.clock.Now().Add(time.Minute), Now: e.clock.Now}, time.Second)
				if err != nil || claim.Kind != store.BusySendPauseDecisionClaimed || claim.Claim == nil {
					t.Fatalf("pause claim = %+v, %v; want standing claim", claim, err)
				}
				startClaudeTurn(t, e, r.ID, path, claudeTurnNext, "external prompt while pause stands")
				writeClaudeTurn(t, path, bytes.ReplaceAll(data, []byte(claudeTurnPrompt), []byte(claudeTurnNext)))
			}
			// A running force already owns its frozen membership; this later
			// admission supplies still-Held work outside that hand-over.
			coveredSend(t, ne, api.SendKeysParams{InstanceID: r.ID, Text: "must remain Held"})
			touched() // Discard notifications from admission/setup only.
			gate := store.HookGate{ParentPID: r.Spawn.Identity.PanePID, ParentStart: r.Spawn.Identity.PaneStarttime, SessionID: claudeTurnSession}
			facts, err := e.st.ReadBusySendRouteFacts(context.Background(), r.ID, gate)
			if err != nil || !facts.GateHolds || !facts.Covered || facts.Held != 1 || facts.Awaiting != 0 {
				t.Fatalf("before recovery = %+v, %v; want covered Held 1/Awaiting 0", facts, err)
			}
			before := busyFacts(t, e.dbPath, r.ID)
			observed := &recoveryWakeStore{Store: e.reads()}
			got, err := api.Get(observed, api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
			if err != nil || got.State != store.StateWaiting || got.Confirmations.State.Source == nil || *got.Confirmations.State.Source != "transcript" {
				t.Fatalf("recovery under %s = %s, %+v, %v; want waiting/transcript", hold, got.State, got.Confirmations.State, err)
			}
			wantWake := ""
			if hold == "none" {
				wantWake = wake
			}
			if observed.commits != 1 || observed.wake != wantWake {
				t.Errorf("recovery commits %d, hint %q; want one commit and hint %q", observed.commits, observed.wake, wantWake)
			}
			if woke := touched(); woke != (hold == "none") {
				t.Errorf("recovery wake touch = %t under %s; want %t", woke, hold, hold == "none")
			}
			if after := busyFacts(t, e.dbPath, r.ID); !reflect.DeepEqual(after.Messages, before.Messages) {
				t.Errorf("recovery changed Message custody: before %+v, after %+v", before.Messages, after.Messages)
			}
			if got.Delivery == nil || got.Delivery.HeldCount != 1 || got.Delivery.AwaitingTurnStart != 0 {
				t.Errorf("recovery changed Held/Awaiting: %+v", got.Delivery)
			}
			assertNoInputPath(t, ne)
		})
	}
}
