//go:build linux

package cursorhost

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/cursorfix"
	"github.com/gabemahoney/agent-director/pkg/api"
)

type submissionRecord struct {
	Sequence   uint64 `json:"sequence"`
	Kind       string `json:"kind"`
	Session    string `json:"session_id"`
	Connection string `json:"connection_id"`
	Instance   string `json:"instance_id"`
	Token      string `json:"launch_token"`
	Life       int64  `json:"life_number"`
	Data       struct {
		ID                    string          `json:"submission_id"`
		Request               string          `json:"request_id"`
		Text                  string          `json:"text"`
		Started               bool            `json:"started"`
		Reason                string          `json:"reason"`
		Outcome               string          `json:"outcome"`
		StopReason            string          `json:"stop_reason"`
		CancellationRequested *bool           `json:"cancellation_requested"`
		Completion            string          `json:"completion"`
		RuntimeGone           bool            `json:"runtime_gone"`
		ConsumedAt            time.Time       `json:"consumed_at"`
		Control               string          `json:"control"`
		InputID               string          `json:"input_id"`
		InputEpoch            *uint64         `json:"input_epoch"`
		Count                 uint64          `json:"count"`
		Update                json.RawMessage `json:"update"`
		TextSHA256            string          `json:"text_sha256"`
		Durable               *bool           `json:"durable_admission"`
		Written               *int            `json:"bytes_written"`
	} `json:"data"`
}

// capturedInput is a recorded submission's durable SQLite capture (b.x9o).
func (c *cursorSession) capturedInput(t *testing.T, r submissionRecord) store.CursorInput {
	t.Helper()
	v, err := c.e.s.ReadCursorInput(r.Connection, r.Data.ID)
	if err != nil {
		t.Fatalf("%s %s has no durable capture: %v", r.Kind, r.Data.ID, err)
	}
	return v
}

// Retired-response records preserve numeric JSON-RPC IDs while submission
// lifecycle records use their printable correlation string.
func (r *submissionRecord) UnmarshalJSON(raw []byte) error {
	type plain submissionRecord
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(envelope["data"], &data); err != nil {
		return err
	}
	if id := bytes.TrimSpace(data["request_id"]); len(id) > 0 && id[0] != '"' && string(id) != "null" {
		data["request_id"], _ = json.Marshal(string(id))
		envelope["data"], _ = json.Marshal(data)
		raw, _ = json.Marshal(envelope)
	}
	return json.Unmarshal(raw, (*plain)(r))
}

type cursorSession struct {
	e                      *requestEnv
	master                 *os.File
	pane                   *observedWire
	done                   chan error
	ended                  bool
	endErr                 error
	waitFailureDiagnostics bool
	diagnosticBarrier      *recordBarrier
	diagnosticMu           sync.Mutex
	diagnosticCaptured     bool
	controllerReturnMu     sync.Mutex
	controllerReturned     bool
	controllerErr          error
	controllerReturnedAt   time.Time
	cancellationSnapshots  []cancellationSnapshot
	repeatedControls       []cancellationRepeat
	recordCache            submissionRecordCache
}

type cancellationRepeat struct {
	consumed, handled, until time.Time
}

// observeController composes caller hooks, retaining real deadline decisions and
// the primary result independently of deferred cleanup (b.owd).
// Future tests MUST reuse it instead of duplicating it; see docs/architecture-test-harness.md.
func (c *cursorSession) observeController(options *Options) {
	first, repeated, returned := options.afterCancellationDeadline, options.afterRepeatedCancellationControl, options.beforeControllerCleanup
	options.afterCancellationDeadline = func(n int, at, until time.Time) {
		c.controllerReturnMu.Lock()
		c.cancellationSnapshots = append(c.cancellationSnapshots, cancellationSnapshot{n, at, until})
		c.controllerReturnMu.Unlock()
		if first != nil {
			first(n, at, until)
		}
	}
	options.afterRepeatedCancellationControl = func(consumed, handled, until time.Time) {
		c.controllerReturnMu.Lock()
		c.repeatedControls = append(c.repeatedControls, cancellationRepeat{consumed, handled, until})
		c.controllerReturnMu.Unlock()
		if repeated != nil {
			repeated(consumed, handled, until)
		}
	}
	options.beforeControllerCleanup = func(err error) {
		c.observeControllerReturn(err)
		if returned != nil {
			returned(err)
		}
	}
}

// observeControllerReturn retains nil as an observed result without blocking cleanup.
func (c *cursorSession) observeControllerReturn(err error) {
	at := time.Now()
	c.controllerReturnMu.Lock()
	c.controllerReturned, c.controllerErr = true, err
	c.controllerReturnedAt = at
	c.controllerReturnMu.Unlock()
}

func (c *cursorSession) controllerResult() (bool, error) {
	c.controllerReturnMu.Lock()
	defer c.controllerReturnMu.Unlock()
	return c.controllerReturned, c.controllerErr
}

func (c *cursorSession) hasCancellationDeadline() bool {
	c.controllerReturnMu.Lock()
	defer c.controllerReturnMu.Unlock()
	return len(c.cancellationSnapshots) != 0
}

// checkCancellationSelection checks one episode and every handled repeat,
// independently of controller scheduling and deferred cleanup.
// Future tests MUST reuse it instead of duplicating it; see docs/architecture-test-harness.md.
func (c *cursorSession) checkCancellationSelection(t *testing.T, repeated bool) cancellationSnapshot {
	t.Helper()
	c.controllerReturnMu.Lock()
	snapshots := append([]cancellationSnapshot(nil), c.cancellationSnapshots...)
	repeats := append([]cancellationRepeat(nil), c.repeatedControls...)
	c.controllerReturnMu.Unlock()
	if len(snapshots) != 1 {
		t.Fatalf("cancellation selected %d deadlines; want exactly one", len(snapshots))
	}
	s := snapshots[0]
	if s.retired < 0 || s.retired > maxQueuedSubmissions+1 {
		t.Fatalf("invalid cancellation retired count: %d", s.retired)
	}
	// Count coverage has its own allowance cases; this checks the exact policy
	// for the count selected by this actual control, independently of constants.
	s.check(t, s.retired)
	if repeated && len(repeats) == 0 {
		t.Fatal("controller did not observe a repeated cancellation control")
	}
	for _, r := range repeats {
		if r.handled.Before(r.consumed) || !r.until.Equal(s.until) {
			t.Fatalf("repeated control changed deadline: first=%+v repeat=%+v", s, r)
		}
	}
	return s
}

// checkCancellationDeadline also anchors the selection to its protected record.
// Startup failure can expire before that record is writable; its supervision
// tests use checkCancellationSelection without claiming durable control proof.
// Future tests MUST reuse it instead of duplicating it; see docs/architecture-test-harness.md.
func (c *cursorSession) checkCancellationDeadline(t *testing.T, repeated bool) cancellationSnapshot {
	t.Helper()
	s := c.checkCancellationSelection(t, repeated)
	var consumed time.Time
	for _, r := range c.records(t) {
		if r.Kind == "input_control" && r.Data.ConsumedAt.Equal(s.at) {
			consumed = r.Data.ConsumedAt
			break
		}
	}
	s.anchor(t, consumed)
	return s
}

// controllerOutcome returns the primary result and its pre-cleanup observation time.
// Future tests MUST reuse it instead of duplicating it; see docs/architecture-test-harness.md.
func (c *cursorSession) controllerOutcome(t *testing.T) (time.Time, error) {
	t.Helper()
	c.controllerReturnMu.Lock()
	defer c.controllerReturnMu.Unlock()
	if !c.controllerReturned {
		t.Fatal("controller return was not observed before cleanup")
	}
	return c.controllerReturnedAt, c.controllerErr
}

// checkControllerTimeout requires a primary timeout and returns its observation time.
// Future tests MUST reuse it instead of duplicating it; see docs/architecture-test-harness.md.
func (c *cursorSession) checkControllerTimeout(t *testing.T) time.Time {
	t.Helper()
	at, err := c.controllerOutcome(t)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("controller lost primary timeout before cleanup: %v", err)
	}
	return at
}

func (c *cursorSession) captureFailure(t *testing.T, label string) {
	t.Helper()
	c.diagnosticMu.Lock()
	if c.diagnosticCaptured {
		c.diagnosticMu.Unlock()
		return
	}
	c.diagnosticCaptured = true
	c.diagnosticMu.Unlock()
	seen, err := c.controllerResult()
	t.Logf("rotation failure label=%q before-cleanup observed=%v original error=%v; final Run ended=%v error=%v", label, seen, err, c.ended, c.endErr)
	rotationFailureDiagnostics(t, c, c.diagnosticBarrier, []string{"spawns", "cursor_runtimes", "permission_requests"})
}

// completeInput feeds completed text through Run's real admission and mailbox.
type completeInput struct {
	admit func() bool
	emit  func(terminalInput)
	ready chan struct{}
}

func (i *completeInput) start(in *os.File, out io.Writer, emit func(terminalInput), admit func() bool, choices ...func(rune) (string, string, bool)) func() {
	// b.gfx: direct test input shares the terminal goroutine's callbacks.
	var callbacks sync.Mutex
	i.admit = func() bool {
		callbacks.Lock()
		defer callbacks.Unlock()
		return admit()
	}
	i.emit = func(v terminalInput) {
		callbacks.Lock()
		defer callbacks.Unlock()
		emit(v)
	}
	close(i.ready)
	return terminalLoop(in, out, i.emit, i.admit, choices...)
}

// submit observes one completed input. A slow check stays with that observation;
// the controller, rather than a fixture retry, settles its eventual disposition.
func (i *completeInput) submit(t *testing.T, c *cursorSession, text string) {
	t.Helper()
	if !i.admit() {
		t.Fatal("completed input was refused at consumption")
	}
	i.emit(terminalInput{text: text, accepted: true})
}

func startCursorSession(t *testing.T, initial string) *cursorSession {
	t.Helper()
	c := beginCursorSession(t, initial, openTranscript)
	c.wait(t, "confirmed ready", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Cursor ready")) })
	return c
}

func beginCursorSession(t *testing.T, initial string, opener func(string, store.CursorRuntime) (*transcript, error)) *cursorSession {
	t.Helper()
	return beginCursorSessionWithInput(t, initial, opener, terminalLoop)
}

func beginCursorSessionWithInput(t *testing.T, initial string, opener func(string, store.CursorRuntime) (*transcript, error), starter inputStarter, afterRecoveryReport ...func()) *cursorSession {
	return beginCursorSessionWithOptions(t, Options{InitialPrompt: initial}, cursorfix.Scenario{SessionID: "synthetic-session-1", Requests: []json.RawMessage{}}, opener, starter, afterRecoveryReport...)
}

func beginCursorSessionWithOptions(t *testing.T, options Options, scenario cursorfix.Scenario, opener func(string, store.CursorRuntime) (*transcript, error), starter inputStarter, afterRecoveryReport ...func()) *cursorSession {
	return beginConfiguredCursorSession(t, options, scenario, opener, starter, nil, afterRecoveryReport...)
}

func beginConfiguredCursorSession(t *testing.T, options Options, scenario cursorfix.Scenario, opener func(string, store.CursorRuntime) (*transcript, error), starter inputStarter, before func(*requestEnv), afterRecoveryReport ...func()) *cursorSession {
	t.Helper()
	e := newRequestEnv(t, "off", "synthetic-session-1")
	e.runtime.Configure(t, scenario)
	master, slave := e.prepareRunPTY(t)
	if before != nil {
		before(e)
	}
	c := &cursorSession{e: e, master: master, pane: &observedWire{}, done: make(chan error, 1)}
	options.Runtime = e.runtime.Program
	c.observeController(&options)
	go func() {
		c.done <- runWithInput(options, slave, c.pane, opener, starter, afterRecoveryReport...)
	}()
	t.Cleanup(func() {
		if !c.ended {
			master.Write([]byte("\x15/exit\r"))
			select {
			case <-c.done:
			case <-time.After(testWaitBudget(5 * time.Second)):
				slave.Close()
				t.Error("session cleanup timed out")
			}
		}
	})
	return c
}

const cursorProgressWatchdog = 30 * time.Second

func (c *cursorSession) wait(t *testing.T, label string, predicate func() bool) {
	t.Helper()
	until := time.Now().Add(testWaitBudget(cursorProgressWatchdog))
	if deadline, ok := t.Deadline(); ok {
		// Leave time for the session's existing five-second teardown.
		if latest := deadline.Add(-testWaitBudget(5 * time.Second)); latest.Before(until) {
			until = latest
		}
	}
	for !predicate() {
		select {
		case err := <-c.done:
			c.ended = true
			c.endErr = err
			if c.waitFailureDiagnostics {
				t.Logf("rotation wait failure label=%q done reason=%v", label, err)
				c.captureFailure(t, label)
			}
			t.Fatalf("%s: session ended %v; pane=%s", label, err, c.pane.bytes())
		default:
		}
		if time.Now().After(until) {
			if predicate() {
				return
			}
			if label == "held FIFO completion" || c.waitFailureDiagnostics {
				t.Logf("rotation wait failure label=%q deadline expired; session ended=%v reason=%v", label, c.ended, c.endErr)
				c.captureFailure(t, label)
			}
			pane := c.pane.bytes()
			if len(pane) > 2000 {
				pane = pane[len(pane)-2000:]
			}
			t.Fatalf("%s: frame count=%d pane tail=%s", label, len(c.e.runtime.Frames(t)), pane)
		}
		time.Sleep(time.Millisecond)
	}
}

func (c *cursorSession) keys(t *testing.T, keys string) {
	t.Helper()
	if _, err := c.master.Write([]byte(keys)); err != nil {
		t.Fatal(err)
	}
}

// idleObservationBarrier orders two non-authoritative provider observations.
// The second record proves the first completed the controller path, including
// its next loop turn. Injected timer/read inactivity is checked separately by
// TestCursorReplacementControllerDoesNotDiscoverDurableWork.
func (c *cursorSession) idleObservationBarrier(t *testing.T, label string) {
	t.Helper()
	binding, err := c.e.s.ReadCursorRuntime(c.e.binding.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	var wire []byte
	var last []byte
	for _, suffix := range []string{"-first", "-processed"} {
		last, err = json.Marshal(map[string]any{"sessionId": binding.SessionID, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": label + suffix}}})
		if err != nil {
			t.Fatal(err)
		}
		line, err := json.Marshal(frame{JSONRPC: "2.0", Method: "session/update", Params: last})
		if err != nil {
			t.Fatal(err)
		}
		wire = append(wire, line...)
		wire = append(wire, '\n')
	}
	c.e.runtime.Emit(t, label, string(wire))
	c.wait(t, label, func() bool {
		for _, record := range c.records(t) {
			if record.Kind == "startup_or_idle_update" && bytes.Equal(record.Data.Update, last) {
				return true
			}
		}
		return false
	})
}

func (c *cursorSession) records(t *testing.T) []submissionRecord {
	t.Helper()
	row, err := c.e.s.GetSpawn(c.e.binding.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	path := row.JSONLPath
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	records, err := c.recordCache.decode(path, raw)
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func (c *cursorSession) prompts(t *testing.T) []string {
	t.Helper()
	var texts []string
	for _, f := range c.e.runtime.Frames(t) {
		if string(f["method"]) != `"session/prompt"` {
			continue
		}
		var p struct {
			Session string `json:"sessionId"`
			Prompt  []struct {
				Text string `json:"text"`
			} `json:"prompt"`
		}
		if err := json.Unmarshal(f["params"], &p); err != nil {
			t.Fatal(err)
		}
		if p.Session != "synthetic-session-1" || len(p.Prompt) != 1 {
			t.Fatalf("wrong prompt binding: %s", f["params"])
		}
		texts = append(texts, p.Prompt[0].Text)
	}
	return texts
}

func (c *cursorSession) stop(t *testing.T) {
	t.Helper()
	c.keys(t, "\x15/exit\r")
	select {
	case err := <-c.done:
		c.ended = true
		c.endErr = err
		if err != nil {
			t.Fatalf("exit: %v", err)
		}
	case <-time.After(testWaitBudget(5 * time.Second)):
		t.Fatal("exit timed out")
	}
}

// recordBarrier retains real protected file I/O and gates one record's Sync.
type recordBarrier struct {
	transcriptFile
	kind    string
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	current string
	match   func([]byte) bool
	matched bool
}

func (f *recordBarrier) Write(raw []byte) (int, error) {
	var record struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		return 0, err
	}
	f.current = record.Kind
	f.matched = f.match == nil || f.match(raw)
	return f.transcriptFile.Write(raw)
}

func (f *recordBarrier) Sync() error {
	if f.current == f.kind && f.matched {
		f.once.Do(func() { close(f.entered); <-f.release })
	}
	return f.transcriptFile.Sync()
}

func newRecordBarrier(t *testing.T, kind string) (*recordBarrier, func(string, store.CursorRuntime) (*transcript, error)) {
	t.Helper()
	return newMatchingRecordBarrier(t, kind, nil)
}

func newMatchingRecordBarrier(t *testing.T, kind string, match func([]byte) bool) (*recordBarrier, func(string, store.CursorRuntime) (*transcript, error)) {
	t.Helper()
	f := &recordBarrier{kind: kind, match: match, entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() {
		select {
		case <-f.release:
		default:
			close(f.release)
		}
	})
	return f, f.around(openTranscript)
}

// around gates the transcript open opens, so one barrier can wrap another's.
func (f *recordBarrier) around(open func(string, store.CursorRuntime) (*transcript, error)) func(string, store.CursorRuntime) (*transcript, error) {
	return func(home string, b store.CursorRuntime) (*transcript, error) {
		tr, err := open(home, b)
		if err == nil {
			f.transcriptFile = tr.file
			tr.file = f
		}
		return tr, err
	}
}

func (f *recordBarrier) unblock() {
	select {
	case <-f.release:
	default:
		close(f.release)
	}
}

func (c *cursorSession) awaitFailure(t *testing.T, limit time.Duration) error {
	t.Helper()
	select {
	case err := <-c.done:
		c.ended = true
		if err == nil {
			t.Fatal("failed operation reported success")
		}
		return err
	case <-time.After(limit):
		t.Fatal("gateway exceeded original finite bound")
		return nil
	}
}

// recordWindow renders each record from the first submission_accepted as kind and
// sorted data; submissions by text, times, epochs and control IDs as "*".
func recordWindow(t *testing.T, c *cursorSession) []string {
	t.Helper()
	row, err := c.e.s.GetSpawn(c.e.binding.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(row.JSONLPath)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	var window []string
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var r struct {
			Kind string         `json:"kind"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		if text, ok := r.Data["text"].(string); ok {
			names[fmt.Sprint(r.Data["submission_id"])] = text
		}
		if len(window) == 0 && r.Kind != "submission_accepted" {
			continue
		}
		keys := make([]string, 0, len(r.Data))
		for k := range r.Data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		rendered := r.Kind
		for _, k := range keys {
			v := r.Data[k]
			switch k {
			case "consumed_at", "input_epoch", "control_epoch", "input_id":
				v = "*"
			case "submission_id":
				v = names[fmt.Sprint(v)]
			}
			rendered += fmt.Sprintf(" %s=%v", k, v)
		}
		window = append(window, rendered)
	}
	return window
}

// paneOrder fails unless the pane shows these lines in this order.
func paneOrder(t *testing.T, c *cursorSession, lines ...string) {
	t.Helper()
	pane := c.pane.bytes()
	for _, line := range lines {
		i := bytes.Index(pane, []byte(line+"\r\n"))
		if i < 0 {
			t.Fatalf("pane lacks %q in order %q: %s", line, lines, c.pane.bytes())
		}
		pane = pane[i+len(line):]
	}
}

// saveBarrier blocks the first matching durable input save via Options.beforeInputSave;
// reuse it to order a control inside one. start signals the first control put (b.x9o).
type saveBarrier struct {
	match            func(store.CursorInput) bool
	entered, release chan struct{}
	controls         chan struct{}
	blocked, opened  sync.Once
}

func newSaveBarrier(t *testing.T, match func(store.CursorInput) bool) *saveBarrier {
	b := &saveBarrier{match: match, entered: make(chan struct{}), release: make(chan struct{}), controls: make(chan struct{}, 1)}
	t.Cleanup(b.open)
	return b
}

func (b *saveBarrier) before(next store.CursorInput) {
	if b.match(next) {
		b.blocked.Do(func() { close(b.entered); <-b.release })
	}
}

func (b *saveBarrier) open() { b.opened.Do(func() { close(b.release) }) }

func (b *saveBarrier) start(in *os.File, out io.Writer, emit func(terminalInput), admit func() bool, choices ...func(rune) (string, string, bool)) func() {
	return terminalLoop(in, out, func(v terminalInput) {
		emit(v)
		if v.interrupt || v.text == "/exit" {
			select {
			case b.controls <- struct{}{}:
			default:
			}
		}
	}, admit, choices...)
}

func (b *saveBarrier) wait(t *testing.T, c *cursorSession) {
	t.Helper()
	select {
	case <-b.entered:
	case c.endErr = <-c.done:
		c.ended = true
		t.Fatalf("gateway ended before the save blocked: %v", c.endErr)
	case <-time.After(testWaitBudget(5 * time.Second)):
		t.Fatal("save did not block")
	}
}

// control puts keys (Ctrl-C or /exit) and releases the save; the control's cancelWait, from
// the put, bounds the release. Returns recordWindow at Ctrl-C's recovery or /exit's end.
func (b *saveBarrier) control(t *testing.T, c *cursorSession, keys, followUp string) []string {
	t.Helper()
	b.wait(t, c)
	c.keys(t, keys)
	c.wait(t, "control put", func() bool { return len(b.controls) == 1 })
	b.open()
	if keys == "\x03" {
		c.wait(t, "idle recovery", func() bool { return bytes.Contains(c.pane.bytes(), []byte("submit a new prompt to continue")) })
		window := recordWindow(t, c)
		c.keys(t, followUp+"\r")
		c.wait(t, "follow-up turn", func() bool { return rotationRecordCount(c, t, "turn_outcome") == 1 })
		c.stop(t)
		return window
	}
	select {
	case c.endErr = <-c.done:
		c.ended = true
	case <-time.After(testWaitBudget(5 * time.Second)):
		t.Fatal("exit did not stop the gateway")
	}
	if c.endErr != nil {
		t.Fatalf("gateway ended with %v; want a clean exit", c.endErr)
	}
	return recordWindow(t, c)
}

// fatal revokes runtime authority while the save blocks: that failure is not a
// retired epoch, so it stays fatal and text is never accepted or sent.
func (b *saveBarrier) fatal(t *testing.T, c *cursorSession, text string) {
	t.Helper()
	b.wait(t, c)
	binding, err := c.e.s.ReadCursorRuntime(c.e.binding.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	null, err := os.OpenFile("/dev/null", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	// As TestCursorInitialAcceptedPromptHasDispositionBeforeActiveTracking does.
	if err := syscall.Dup3(int(null.Fd()), binding.InputFD, syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	b.open()
	c.awaitFailure(t, testWaitBudget(5*time.Second))
	if _, err := c.controllerResult(); err == nil || err.Error() != "Cursor input persistence unconfirmed; no replay: ACP input binding changed" {
		t.Fatalf("controller error = %v; want the save's unconfirmed persistence", err)
	}
	for _, r := range c.records(t) {
		if r.Kind == "submission_accepted" && r.Data.Text == text {
			t.Fatalf("failed save accepted its input: %+v", r)
		}
	}
	rotationNoBytes(t, c, text)
}

// decide accepts a genuine concurrent gateway ack only for this live Run.
// Direct-controller requestEnv.decide retains its strict not_confirmed assertion.
func (c *cursorSession) decide(t *testing.T, token, decision string, stores ...api.DecideStore) api.DecideResult {
	t.Helper()
	var s api.DecideStore = c.e.s
	if len(stores) != 0 {
		s = stores[0]
	}
	zero := int64(0)
	return c.decideWithWait(t, token, decision, s, &zero)
}

// Only the forced-ack fixture omits the API operation deadline; live callers
// retain zero lock-wait parameters through decide above (b.gfx).
func (c *cursorSession) decideWithWait(t *testing.T, token, decision string, s api.DecideStore, maxWait *int64) api.DecideResult {
	t.Helper()
	result, err := api.Decide(s, api.RelayView{}, api.DecideParams{InstanceID: c.e.binding.InstanceID, RequestToken: token, Decision: decision, MaxWaitMs: maxWait})
	if err != nil {
		t.Fatal(err)
	}
	if result.HookAlive != nil {
		t.Fatalf("gateway-local decision invented hook liveness: %+v", result)
	}
	switch result.Delivery {
	case api.DeliveryNotConfirmed:
	case api.DeliveryDelivered:
		got := c.e.request(t, token)
		if got.DeliveredAt.IsZero() || got.Decision != decision {
			t.Fatalf("API decision lacks this request's stored ack/verdict: result=%+v row=%+v", result, got)
		}
	default:
		t.Fatalf("unexpected live-Run decision delivery: %+v", result)
	}
	return result
}
