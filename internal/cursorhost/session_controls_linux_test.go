//go:build linux

package cursorhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/cursortranscript"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/cursorfix"
	"github.com/gabemahoney/agent-director/pkg/api"
)

// b.x9o: Run must return the borrowed PTY only after its actual input decoder
// retires. Runtime/process exit alone is not evidence of reader retirement.
func TestCursorRunReturnsTerminalToOwner(t *testing.T) {
	// Serial: the shared Run fixture owns HOME, reports and signal handlers.
	ready := make(chan *os.File, 1)
	var admissions, choices, events atomic.Int32
	readerPane := &observedWire{}
	starter := func(in *os.File, out io.Writer, emit func(terminalInput), admit func() bool, choose ...func(rune) (string, string, bool)) func() {
		readerPane.observe = func(raw []byte) { out.Write(raw) }
		wrapped := make([]func(rune) (string, string, bool), len(choose))
		for n, f := range choose {
			wrapped[n] = func(r rune) (string, string, bool) { choices.Add(1); return f(r) }
		}
		restore := terminalLoop(in, readerPane, func(v terminalInput) { events.Add(1); emit(v) }, func() bool { admissions.Add(1); return admit() }, wrapped...)
		ready <- in
		return restore
	}
	c := beginCursorSessionWithInput(t, "", openTranscript, starter)
	var slave *os.File
	select {
	case slave = <-ready:
	case <-time.After(testWaitBudget(3 * time.Second)):
		t.Fatal("real terminal reader did not start")
	}
	c.wait(t, "confirmed ready", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Cursor ready")) })
	c.stop(t)
	before, paneBefore := readerPane.bytes(), c.pane.bytes()
	counts := [3]int32{admissions.Load(), choices.Load(), events.Load()}
	rawBefore, err := os.ReadFile(c.e.runtime.Raw)
	if err != nil {
		t.Fatal(err)
	}
	terminalReadByNextOwner(t, c.master, slave)
	rawAfter, err := os.ReadFile(c.e.runtime.Raw)
	if err != nil || !bytes.Equal(rawBefore, rawAfter) || len(c.prompts(t)) != 0 {
		t.Fatalf("post-Run input reached runtime: before=%q after=%q err=%v", rawBefore, rawAfter, err)
	}
	if !bytes.Equal(before, readerPane.bytes()) || !bytes.Equal(paneBefore, c.pane.bytes()) || counts != [3]int32{admissions.Load(), choices.Load(), events.Load()} {
		t.Fatal("post-Run input caused retired-reader admission, choice, event or output")
	}
	if bytes.Count(before, []byte("\x1b[?2004l")) != 1 {
		t.Fatalf("Run lost terminal restoration: %q", before)
	}
}

func TestCursorFIFOExactTextAndLifecycle(t *testing.T) {
	// Serial: verified runtime fixture sets HOME/PATH and Run owns signal handlers.
	slow := newSlowAdmission()
	c := postBootstrapCursorSessionWithOptions(t, Options{configureAdmission: slow.install}, "off", "HOLD", openTranscript, terminalLoop)
	defer slow.unblock()
	for _, frame := range c.e.runtime.Frames(t) {
		if string(frame["method"]) == `"session/new"` {
			var params struct {
				MCP []any `json:"mcpServers"`
			}
			if err := json.Unmarshal(frame["params"], &params); err != nil || params.MCP == nil || len(params.MCP) != 0 {
				t.Fatalf("help-off registration=%s %v", frame["params"], err)
			}
		}
	}
	if rotationRecordCount(c, t, "guidance_configured") != 0 || rotationRecordCount(c, t, "guidance_initialized") != 0 {
		t.Fatal("help-off session recorded guidance")
	}
	c.wait(t, "initial receipt", func() bool { return len(c.prompts(t)) == 1 })
	texts := []string{"HOLD", "第一\t🦋\nsecond café", "paste\tone\nline two", "final 🐝"}
	// b.gfx: subsequent input owns its own result while the first check is pending.
	slow.armed.Store(true)
	c.keys(t, texts[1]+"\r")
	first := slow.expire(t, c, true)
	c.keys(t, "\x1b[200~paste\tone\rline two\x1b[201~\r"+texts[3]+"\r")
	second := slow.expire(t, c, true)
	third := slow.expire(t, c, true)
	second.unblock()
	third.unblock()
	c.wait(t, "later checks finish before first", func() bool {
		slow.admission.mu.Lock()
		defer slow.admission.mu.Unlock()
		return len(slow.admission.inflight) == 1
	})
	if n := rotationRecordCount(c, t, "submission_accepted"); n != 1 {
		t.Fatalf("later results bypassed first pending input: accepted=%d", n)
	}
	if n := rotationRecordCount(c, t, "submission_refused"); n != 0 {
		t.Fatalf("second input refused merely because another check runs: %d", n)
	}
	first.unblock()
	slow.unblock()
	c.wait(t, "three queued acceptances", func() bool {
		n := 0
		for _, r := range c.records(t) {
			if r.Kind == "submission_accepted" {
				n++
			}
		}
		return n == 4
	})
	if got := c.prompts(t); !reflect.DeepEqual(got, texts[:1]) {
		t.Fatalf("overlap before initial outcome: %q", got)
	}
	var admitted []submissionRecord
	for _, r := range c.records(t) {
		if r.Kind == "submission_accepted" {
			admitted = append(admitted, r)
		}
	}
	defer func() {
		if t.Failed() {
			t.Logf("FIFO accepted before release=%+v records=%+v peer=%+v", admitted, c.records(t), c.e.runtime.Frames(t))
		}
	}()
	if err := os.WriteFile(c.e.runtime.Release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, accepted := range admitted {
		c.wait(t, "FIFO outcome for "+accepted.Data.ID+" text="+fmt.Sprintf("%q", accepted.Data.Text), func() bool {
			request := ""
			for _, r := range c.records(t) {
				if r.Data.ID != accepted.Data.ID {
					continue
				}
				if r.Kind == "submission_started" {
					request = r.Data.Request
				}
				if r.Kind == "turn_outcome" && request != "" && r.Data.Request == request {
					return true
				}
			}
			return false
		})
	}
	c.stop(t)
	if got := c.prompts(t); !reflect.DeepEqual(got, texts) {
		t.Fatalf("FIFO exact text: %q want %q", got, texts)
	}
	accepted := map[string]string{}
	started := map[string]string{}
	outcomes := map[string]bool{}
	var order []string
	row, err := c.e.s.GetSpawn(c.e.binding.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range c.records(t) {
		if r.Sequence != uint64(i+1) {
			t.Fatalf("sequence %d at %d", r.Sequence, i)
		}
		if strings.HasPrefix(r.Kind, "submission_") || r.Kind == "turn_outcome" || r.Kind == "update" {
			if r.Session != "synthetic-session-1" || r.Connection == "" || r.Instance != row.InstanceID || r.Token != row.Identity.Token || r.Life != row.LifeNumber {
				t.Fatalf("lost accepted binding: %+v", r)
			}
		}
		switch r.Kind {
		case "submission_accepted":
			if _, ok := accepted[r.Data.ID]; ok {
				t.Fatal("duplicate acceptance")
			}
			accepted[r.Data.ID] = r.Data.Text
			order = append(order, r.Data.Text)
		case "submission_started":
			if _, ok := accepted[r.Data.ID]; !ok || r.Data.Request == "" || started[r.Data.ID] != "" {
				t.Fatalf("uncorrelated start %+v", r)
			}
			started[r.Data.ID] = r.Data.Request
		case "update", "turn_outcome":
			if started[r.Data.ID] != r.Data.Request || r.Data.Request == "" {
				t.Fatalf("uncorrelated output %+v", r)
			}
			if r.Kind == "turn_outcome" {
				if outcomes[r.Data.ID] {
					t.Fatalf("duplicate outcome %+v", r)
				}
				outcomes[r.Data.ID] = true
			}
		}
	}
	if !reflect.DeepEqual(order, texts) || len(started) != 4 || len(outcomes) != 4 {
		t.Fatalf("incomplete lifecycle order=%q starts=%v outcomes=%v", order, started, outcomes)
	}
}

func TestCursorControlsRetireQueuedSubmissions(t *testing.T) {
	// Serial: verified runtime fixture sets HOME/PATH and Run owns signal handlers.
	for _, control := range []string{"interrupt", "exit"} {
		t.Run(control, func(t *testing.T) {
			slow := newSlowAdmission()
			var mailbox *inputMailbox
			c := postBootstrapCursorSessionWithOptions(t, Options{configureAdmission: slow.install, configureInputMailbox: func(m *inputMailbox) { mailbox = m }}, "off", "HOLD", openTranscript, terminalLoop)
			defer slow.unblock()
			c.wait(t, "initial receipt", func() bool { return len(c.prompts(t)) == 1 })
			c.keys(t, "one\rtwo\rthree\r")
			c.wait(t, "queued acceptance", func() bool {
				n := 0
				for _, r := range c.records(t) {
					if r.Kind == "submission_accepted" {
						n++
					}
				}
				return n == 4
			})
			// b.gfx: decoder and Run must act on controls with a positive receipt
			// still parked; exit also proves cleanup never joins that worker.
			const pending = "pending-positive-before-control"
			slow.armed.Store(true)
			c.keys(t, pending+"\r")
			slow.expire(t, c, true)
			receipt := slow.currentReceipt(t)
			c.wait(t, "pending input reserves exactly one capacity entry", func() bool {
				mailbox.mu.Lock()
				defer mailbox.mu.Unlock()
				return len(mailbox.items) == 0 && mailbox.count == 4 && mailbox.bytes == len("one")+len("two")+len("three")+len(pending) && mailbox.heldCount == 0 && mailbox.heldBytes == 0
			})
			if control == "exit" {
				c.stop(t)
			} else {
				c.keys(t, "\x03")
				c.wait(t, "all queued cancellations", func() bool {
					n := 0
					for _, r := range c.records(t) {
						if r.Kind == "submission_cancelled" {
							n++
						}
					}
					return n == 4
				})
			}
			c.wait(t, "pending control releases reservations before check returns", func() bool { return mailboxCounts(mailbox) == [4]int{} })
			select {
			case <-receipt.done:
				t.Fatal("test released parked worker before control/shutdown proof")
			default:
			}
			if control == "interrupt" {
				c.wait(t, "control recorded while check remains parked", func() bool {
					controls := 0
					for _, r := range c.records(t) {
						if r.Kind == "input_control" && r.Data.Control == control {
							controls++
						}
					}
					if controls > 1 {
						t.Fatalf("duplicate %s control records=%d", control, controls)
					}
					return controls == 1
				})
			}
			slow.unblock()
			select {
			case <-receipt.done:
			case <-time.After(testWaitBudget(time.Second)):
				t.Fatal("late cancelled checker did not return")
			}
			if counts := mailboxCounts(mailbox); counts != [4]int{} {
				t.Fatalf("late result released capacity twice: %v", counts)
			}
			accepted := map[string]string{}
			cancelled := map[string]int{}
			for _, r := range c.records(t) {
				if r.Kind == "submission_accepted" {
					accepted[r.Data.ID] = r.Data.Text
				}
				if r.Kind == "submission_cancelled" {
					if r.Data.Started {
						t.Fatal("queued cancellation fabricated execution")
					}
					cancelled[r.Data.ID]++
				}
			}
			for id, text := range accepted {
				if text == "one" || text == "two" || text == "three" {
					if cancelled[id] != 1 {
						t.Fatalf("submission %s cancellation count %d", id, cancelled[id])
					}
					c.wait(t, "visible cancellation for "+id, func() bool {
						return bytes.Contains(c.pane.bytes(), []byte(fmt.Sprintf("submission %s cancelled before dispatch", id)))
					})
				}
			}
			want := []string{"HOLD"}
			if control == "interrupt" {
				if err := os.WriteFile(c.e.runtime.Release, nil, 0600); err != nil {
					t.Fatal(err)
				}
				c.wait(t, "active completes after cancellation", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Cursor turn complete")) })
				c.keys(t, "later explicit\r")
				c.wait(t, "explicit later receipt", func() bool { return len(c.prompts(t)) == 2 })
				c.stop(t)
				want = append(want, "later explicit")
			}
			// Durable cancellation follows Run's deferred disposition flush.
			assertRetiredInput(t, c, pending)
			controls := 0
			for _, r := range c.records(t) {
				if r.Kind == "input_control" && r.Data.Control == control {
					controls++
				}
			}
			if controls != 1 {
				t.Fatalf("pending-check %s lost protected input_control record after bounded shutdown: got %d, want 1", control, controls)
			}
			if got := c.prompts(t); !reflect.DeepEqual(got, want) {
				t.Fatalf("cancelled queue replayed: %q", got)
			}
		})
	}
}

// controlProgressFile observes successful real Syncs, so failure diagnostics
// distinguish displayed cancellations from protected evidence.
type controlProgressFile struct {
	transcriptFile
	pending submissionRecord
	synced  func(submissionRecord)
}

func (f *controlProgressFile) Write(raw []byte) (int, error) {
	f.pending = submissionRecord{}
	if err := json.Unmarshal(raw, &f.pending); err != nil {
		return 0, err
	}
	return f.transcriptFile.Write(raw)
}

func (f *controlProgressFile) Sync() error {
	if err := f.transcriptFile.Sync(); err != nil {
		return err
	}
	f.synced(f.pending)
	return nil
}

func TestCursorControlBypassesSaturatedInputAndPendingReport(t *testing.T) {
	// Serial: report subprocess barriers and Run use process-wide environment.
	dir := t.TempDir()
	t.Setenv("AD_TEST_CURSOR_BARRIER_EVENT", "UserPromptSubmit")
	t.Setenv("AD_TEST_CURSOR_BARRIER_PHASE", "before")
	t.Setenv("AD_TEST_CURSOR_BARRIER_DIR", dir)
	t.Cleanup(func() { os.WriteFile(filepath.Join(dir, "release"), nil, 0600) })
	var mu sync.Mutex
	var observed, retiredAt, releasedAt, recoveredAt, cancellationAt, consumedAt time.Time
	var releaseErr error
	var lastCancellation submissionRecord
	protectedCancellations := 0
	queuedAtControl := 0
	queueDecoded := make(chan struct{})
	preparation, openProtected := newRecordBarrier(t, "user_input")
	opener := func(home string, binding store.CursorRuntime) (*transcript, error) {
		tr, err := openProtected(home, binding)
		if err == nil {
			tr.file = &controlProgressFile{transcriptFile: tr.file, synced: func(r submissionRecord) {
				mu.Lock()
				defer mu.Unlock()
				if r.Kind == "input_control" && r.Data.Control == "interrupt" {
					consumedAt = r.Data.ConsumedAt
				}
				if r.Kind == "submission_cancelled" {
					lastCancellation, cancellationAt = r, time.Now()
					protectedCancellations++
				}
			}}
		}
		return tr, err
	}
	starter := func(in *os.File, out io.Writer, emit func(terminalInput), admit func() bool, choices ...func(rune) (string, string, bool)) func() {
		queued := 0
		return terminalLoop(in, out, func(v terminalInput) {
			if strings.HasPrefix(v.text, "queued-") || strings.HasPrefix(v.text, "overflow-") {
				queued++
			}
			at := time.Now()
			emit(v)
			if queued == 72 && !v.interrupt && strings.HasPrefix(v.text, "overflow-") {
				close(queueDecoded)
			}
			if v.interrupt {
				// b.gfx: put has synchronously consumed the control, disabled
				// admission and retired the old epoch. Release before any redraw.
				retired := time.Now()
				err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600)
				mu.Lock()
				observed, retiredAt, releasedAt, releaseErr = at, retired, time.Now(), err
				queuedAtControl = queued
				mu.Unlock()
			}
		}, admit, choices...)
	}
	c := beginCursorSessionWithInput(t, "", opener, starter, func() {
		mu.Lock()
		recoveredAt = time.Now()
		mu.Unlock()
	})
	defer preparation.unblock()
	defer func() {
		mu.Lock()
		t.Logf("control progress: consumedAt=%s observedBeforeEmit=%s retiredAt=%s reportReleasedAt=%s releaseErr=%v queuedInputsBeforeControl=%d protectedCancellations=%d lastProtectedCancellation=%+v lastCancellationSyncAt=%s recoveryReportCompletedAt=%s", consumedAt, observed, retiredAt, releasedAt, releaseErr, queuedAtControl, protectedCancellations, lastCancellation, cancellationAt, recoveredAt)
		mu.Unlock()
		if !t.Failed() {
			return
		}
		// Read actual persisted dispositions once on failure; protected record
		// counts alone cannot establish completion of the SQLite flush.
		states, seen := map[string]int{}, map[string]bool{}
		for _, r := range c.records(t) {
			key := r.Connection + "/" + r.Data.ID
			if r.Data.ID == "" || seen[key] {
				continue
			}
			seen[key] = true
			v, err := c.e.s.ReadCursorInput(r.Connection, r.Data.ID)
			if err != nil {
				t.Logf("disposition read %s: %v", key, err)
				continue
			}
			states[string(v.State)]++
		}
		t.Logf("disposition-flush progress: persisted states=%v; recovery pane=%q controllerError=%v", states, c.pane.bytes(), c.endErr)
	}()
	c.wait(t, "confirmed ready", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Cursor ready")) })
	c.keys(t, "before-wire\r")
	c.wait(t, "first input prepared before report", func() bool {
		select {
		case <-preparation.entered:
			return true
		default:
			return false
		}
	})
	var keys strings.Builder
	digests := map[string]bool{}
	for i := 0; i < 32; i++ {
		fmt.Fprintf(&keys, "queued-%02d\r", i)
		digests[cursortranscript.TextSHA256(fmt.Sprintf("queued-%02d", i))] = true
	}
	// Past the mailbox's bounded entries, refusals coalesce into one count.
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&keys, "overflow-%02d\r", i)
		digests[cursortranscript.TextSHA256(fmt.Sprintf("overflow-%02d", i))] = true
	}
	// Fill the real mailbox before starting the report's separate four-second
	// barrier. Decoder emissions, rather than lossy redraws, prove saturation.
	keys.WriteString("~")
	c.keys(t, keys.String())
	c.wait(t, "all saturated input decoded", func() bool {
		select {
		case <-queueDecoded:
			return true
		default:
			return false
		}
	})
	preparation.unblock()
	c.wait(t, "pending actual submission report", func() bool { _, err := os.Stat(filepath.Join(dir, "entered")); return err == nil })
	c.keys(t, "\x03^")
	c.wait(t, "control retired and report released", func() bool {
		mu.Lock()
		defer mu.Unlock()
		if releaseErr != nil {
			t.Fatalf("report release: %v", releaseErr)
		}
		return !releasedAt.IsZero()
	})
	mu.Lock()
	queued := queuedAtControl
	mu.Unlock()
	if queued != 72 {
		t.Fatalf("control consumed before all saturated input: got %d queued inputs, want 72", queued)
	}
	c.wait(t, "capacity refusal and all cancellations", func() bool {
		n := 0
		refused := false
		for _, r := range c.records(t) {
			if r.Kind == "submission_cancelled" {
				n++
			}
			if r.Kind == "submission_refused" {
				refused = true
			}
		}
		return n == 32 && refused && bytes.Contains(c.pane.bytes(), []byte("submit a new prompt"))
	})
	raw, err := os.ReadFile(c.e.runtime.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("before-wire")) || bytes.Contains(raw, []byte("queued-")) {
		t.Fatalf("retired prompt bytes reached peer: %s", raw)
	}
	if len(c.prompts(t)) != 0 {
		t.Fatal("control allowed an unwritten prompt")
	}
	c.keys(t, "\x15later-explicit\r")
	c.wait(t, "later explicit turn outcome", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Synthetic reply: later-explicit")) })
	c.stop(t)
	if got := c.prompts(t); !reflect.DeepEqual(got, []string{"later-explicit"}) {
		t.Fatalf("retired work replayed: %q", got)
	}
	// b.bqd: each refused text names its digest and consumption time; the
	// combined overflow has neither. b.x9o: input the control retired keeps its
	// observed/accepted history without durable admission, is cancelled, never refused,
	// and every capture is finished.
	records := c.records(t)
	cancellations := map[string]int{}
	for _, r := range records {
		if r.Kind == "submission_cancelled" {
			cancellations[r.Data.ID]++
		}
	}
	retired := map[string]bool{}
	refusedIDs := map[string]bool{}
	refused, overflow := 0, uint64(0)
	for _, r := range records {
		switch {
		case r.Kind == "submission_refused" && r.Data.ID == "":
			if r.Data.TextSHA256 != "" || !r.Data.ConsumedAt.IsZero() || r.Data.Count == 0 {
				t.Fatalf("overflow refusal = %+v; want a count, no digest and no consumption time", r)
			}
			overflow += r.Data.Count
		case r.Kind == "submission_refused":
			if !digests[r.Data.TextSHA256] || r.Data.ConsumedAt.IsZero() || retired[r.Data.ID] || refusedIDs[r.Data.ID] {
				t.Fatalf("text refusal = %+v; want a typed text's digest, once, and its consumption time", r)
			}
			delete(digests, r.Data.TextSHA256)
			refusedIDs[r.Data.ID] = true
			if v := c.capturedInput(t, r); v.State != store.CursorInputRefused || !v.CapturedAt.Equal(r.Data.ConsumedAt) {
				t.Fatalf("refusal capture = %+v; want refused, captured at %s", v, r.Data.ConsumedAt)
			}
			refused++
		case (r.Kind == "submission_accepted" || r.Kind == cursortranscript.KindInputObserved) && r.Data.Text != "before-wire" && r.Data.Text != "later-explicit":
			if r.Data.Durable == nil || *r.Data.Durable {
				t.Fatalf("retired input claimed durable admission: %+v", r)
			}
			digest := cursortranscript.TextSHA256(r.Data.Text)
			if r.Data.ID == "" || !digests[digest] || retired[r.Data.ID] || refusedIDs[r.Data.ID] || cancellations[r.Data.ID] != 1 {
				t.Fatalf("retired input = %+v; want one typed text, counted once, never refused, with one cancellation (got %d)", r, cancellations[r.Data.ID])
			}
			if v := c.capturedInput(t, r); v.State != store.CursorInputCancelled {
				t.Fatalf("retired input capture = %+v; want cancelled", v)
			}
			delete(digests, digest)
			retired[r.Data.ID] = true
		}
	}
	if overflow == 0 || len(retired)+refused+int(overflow) != 72 {
		t.Fatalf("typed inputs unaccounted: retired=%d refused=%d overflow=%d", len(retired), refused, overflow)
	}
}

func TestCursorQueuedPromptWaitsForEveryDurableHold(t *testing.T) {
	// Serial: verified runtime and reporter set HOME/PATH and signal handlers.
	slow := newSlowAdmission()
	var mailbox *inputMailbox
	c := beginCursorSessionWithOptions(t, Options{InitialPrompt: "HOLD", configureAdmission: slow.install, configureInputMailbox: func(m *inputMailbox) { mailbox = m }}, cursorfix.Scenario{SessionID: "synthetic-session-1", Requests: []json.RawMessage{}}, openTranscript, terminalLoop)
	defer slow.unblock()
	c.wait(t, "confirmed ready", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Cursor ready")) })
	c.wait(t, "active receipt", func() bool { return len(c.prompts(t)) == 1 })
	c.keys(t, "queued-after-holds\r")
	c.wait(t, "queued acceptance", func() bool {
		n := 0
		for _, r := range c.records(t) {
			if r.Kind == "submission_accepted" {
				n++
			}
		}
		return n == 2
	})
	complete := admitProviderPrerequisite(t, c, "queue-prerequisite")
	b, err := c.e.s.ReadCursorRuntime(c.e.binding.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	gate := store.HookGate{Event: "PermissionRequest", ParentPID: b.GatewayPID, ParentStart: b.GatewayStart, SessionID: b.SessionID, Cursor: &b}
	for i, tool := range []string{"Bash", "Plan"} {
		token := fmt.Sprintf("aaaaaaaa-aaaa-4aaa-aaaa-%012d", i)
		if _, a, err := c.e.s.InsertRelayRequest(b.InstanceID, gate, store.RelayRequest{RequestToken: token, ToolName: tool, ToolInput: "{}", SettledAt: time.Now().Add(time.Minute)}, 0, store.DefaultLockWait); err != nil || !a.Applied {
			t.Fatalf("hold: %+v %v", a, err)
		}
	}
	// b.gfx negative control: even a slow result must retain actual durable holds.
	prior := mailboxCounts(mailbox)
	slow.armed.Store(true)
	c.keys(t, "refused-with-independent-holds\r")
	slow.expire(t, c, false)
	slow.unblock()
	c.wait(t, "durable hold refuses input", func() bool { return rotationRecordCount(c, t, "submission_refused") == 1 })
	if got := mailboxCounts(mailbox); got != prior {
		t.Fatalf("slow negative changed prior reservations: got %v want %v", got, prior)
	}
	if err := os.WriteFile(c.e.runtime.Release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	c.wait(t, "normal outcome", func() bool {
		for _, r := range c.records(t) {
			if r.Kind == "turn_outcome" {
				return true
			}
		}
		return false
	})
	// These are independent durable holds with no in-memory request entries.
	// A normal outcome and closing an unknown-origin request prove neither gone.
	c.wait(t, "held Stop report verified", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Cursor turn complete")) })
	c.e.exec(t, `UPDATE permission_requests SET closed_at=? WHERE tool_name='Bash'`, time.Now().UnixMilli())
	c.idleObservationBarrier(t, "closed-independent-hold")
	if got := c.prompts(t); len(got) != 1 {
		t.Fatalf("completion/closed request released another hold: %q", got)
	}
	c.e.exec(t, `UPDATE permission_requests SET proven_gone_at=? WHERE tool_name='Bash'`, time.Now().UnixMilli())
	c.idleObservationBarrier(t, "one-independent-proof")
	if got := c.prompts(t); len(got) != 1 {
		t.Fatalf("one proof released independent hold: %q", got)
	}
	c.e.exec(t, `UPDATE permission_requests SET proven_gone_at=? WHERE tool_name='Plan'`, time.Now().UnixMilli())
	c.idleObservationBarrier(t, "all-independent-proofs")
	if got := c.prompts(t); len(got) != 1 {
		t.Fatalf("idle SQL observation discovered queued work: %q", got)
	}
	complete()
	c.wait(t, "all independent holds released", func() bool { return len(c.prompts(t)) == 2 })
	c.stop(t)
	if got := mailboxCounts(mailbox); got != [4]int{} {
		t.Fatalf("slow-negative shutdown capacity=%v", got)
	}
	if got := c.prompts(t); !reflect.DeepEqual(got, []string{"HOLD", "queued-after-holds"}) {
		t.Fatalf("held queue %q", got)
	}
}

func TestCursorQueuedPromptNeverMigratesAfterAuthorityLoss(t *testing.T) {
	// Serial: verified runtime fixture sets HOME/PATH and signal handlers.
	for _, loss := range []string{"launch", "conversation", "connection", "runtime crash"} {
		t.Run(loss, func(t *testing.T) {
			barrier, opener := newMatchingRecordBarrier(t, "submission_accepted", func(raw []byte) bool {
				return bytes.Contains(raw, []byte("must-never-migrate"))
			})
			options := Options{InitialPrompt: "HOLD", beforeControllerCleanup: func(error) { barrier.unblock() }}
			c := beginConfiguredCursorSession(t, options, cursorfix.Scenario{SessionID: "synthetic-session-1", Requests: []json.RawMessage{}}, opener, terminalLoop, nil)
			c.wait(t, "confirmed ready", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Cursor ready")) })
			c.wait(t, "active receipt", func() bool { return len(c.prompts(t)) == 1 })
			c.keys(t, "must-never-migrate\r")
			id := ""
			c.wait(t, "accepted queue", func() bool {
				for _, r := range c.records(t) {
					if r.Kind == "submission_accepted" && r.Data.Text == "must-never-migrate" {
						id = r.Data.ID
						return true
					}
				}
				return false
			})
			select {
			case <-barrier.entered:
			case <-time.After(testWaitBudget(5 * time.Second)):
				t.Fatalf("acceptance record %s did not reach Sync", id)
			}
			// b.mns: Record visibility precedes await completion; wait for the controller's own line.
			barrier.unblock()
			line := []byte("Cursor submission " + id + " accepted\r\n")
			c.wait(t, "controller accepted", func() bool { return bytes.Contains(c.pane.bytes(), line) })
			switch loss {
			case "launch":
				c.e.exec(t, `UPDATE spawns SET launch_token='2222222222222222'`)
			case "conversation":
				c.e.exec(t, `UPDATE spawns SET session_id='replacement'`)
			case "connection":
				c.e.exec(t, `UPDATE cursor_runtimes SET bound_connection_id='replacement'`)
			case "runtime crash":
				var pid int
				raw, err := os.ReadFile(c.e.runtime.PID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := fmt.Sscan(string(raw), &pid); err != nil {
					t.Fatal(err)
				}
				if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(c.e.runtime.Release, nil, 0600); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-c.done:
				c.ended = true
				if err == nil {
					t.Fatal("lost authority reported success")
				}
				t.Logf("honest failure: %v", err)
			case <-time.After(testWaitBudget(5 * time.Second)):
				t.Fatal("authority loss did not stop session")
			}
			raw, err := os.ReadFile(c.e.runtime.Raw)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(raw, []byte("must-never-migrate")) {
				t.Fatalf("accepted work migrated: %s", raw)
			}
			cancelled := 0
			for _, r := range c.records(t) {
				if r.Kind == "submission_cancelled" {
					cancelled++
				}
				if r.Kind == "session_end" {
					t.Fatal("authority loss fabricated intentional ending")
				}
			}
			if cancelled != 1 {
				t.Fatalf("queued disposition count %d", cancelled)
			}
		})
	}
}

func TestCursorProtocolQueuedUnwrittenPromptRetiresBeforeBytes(t *testing.T) {
	wire := &observedWire{}
	p := newProtocol(wire, strings.NewReader(""))
	defer p.close()
	unblock := blockProtocol(t, p)
	var retired atomic.Bool
	done := make(chan error, 1)
	if _, err := p.requestGuarded("session/prompt", map[string]string{"text": "must-never-reach-wire"}, func() error {
		if retired.Load() {
			return errPromptRetired
		}
		return nil
	}, func(err error) { done <- err }); err != nil {
		t.Fatal(err)
	}
	retired.Store(true)
	if err := p.notify("session/cancel", map[string]string{"sessionId": "synthetic"}); err != nil {
		t.Fatal(err)
	}
	unblock()
	select {
	case err := <-done:
		if err != errPromptRetired {
			t.Fatalf("prewrite retirement became uncertain delivery: %v", err)
		}
	case <-time.After(testWaitBudget(time.Second)):
		t.Fatal("queued prompt not retired")
	}
	if err := completedWrite(t, p); err != nil {
		t.Fatal(err)
	}
	raw := wire.bytes()
	if bytes.Contains(raw, []byte("session/prompt")) || bytes.Contains(raw, []byte("must-never-reach-wire")) || !bytes.Contains(raw, []byte("session/cancel")) {
		t.Fatalf("raw protocol bytes: %s", raw)
	}
	if bytes.Count(raw, []byte{'\n'}) != 1 {
		t.Fatalf("unexpected frames: %s", raw)
	}
}

func TestCursorPartialPromptWriteIsUncertainAndNeverReplayed(t *testing.T) {
	wire := &observedWire{partial: true}
	p := newProtocol(wire, strings.NewReader(""))
	defer p.close()
	if _, err := p.request("session/prompt", map[string]string{"text": "uncertain"}); err != nil {
		t.Fatal(err)
	}
	if err := completedWrite(t, p); err == nil || !strings.Contains(err.Error(), "uncertain") {
		t.Fatalf("partial write not uncertain: %v", err)
	}
	before := wire.bytes()
	if len(before) != 1 {
		t.Fatalf("partial writer evidence %q", before)
	}
	if err := p.notify("session/prompt", map[string]string{"text": "uncertain"}); err == nil {
		t.Fatal("failed transport accepted replay")
	}
	if !bytes.Equal(before, wire.bytes()) {
		t.Fatal("uncertain frame replayed")
	}
}

func TestCursorPromptRetiredAtFinalWriteGuardRemainsKnownUnwritten(t *testing.T) {
	wire := &observedWire{}
	p := newProtocol(wire, strings.NewReader(""))
	defer p.close()
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	var retired atomic.Bool
	done := make(chan error, 1)
	guard := func() error {
		if calls.Add(1) == 2 {
			close(entered)
			<-release
		}
		if retired.Load() {
			return errPromptRetired
		}
		return nil
	}
	if _, err := p.requestGuarded("session/prompt", map[string]string{"text": "known-unwritten"}, guard, func(err error) { done <- err }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(testWaitBudget(time.Second)):
		t.Fatal("final write guard not reached")
	}
	retired.Store(true)
	close(release)
	select {
	case err := <-done:
		t.Logf("final guard retired before Write: calls=%d raw_peer_bytes=%q", calls.Load(), wire.bytes())
		if raw := wire.bytes(); len(raw) != 0 {
			t.Fatalf("retired prompt emitted raw bytes: %s", raw)
		}
		if err != errPromptRetired {
			t.Errorf("zero-byte prewrite retirement must remain known unwritten, got %v", err)
		}
	case <-time.After(testWaitBudget(time.Second)):
		t.Fatal("final guard did not retire prompt")
	}
	if err := p.notify("session/cancel", map[string]string{"sessionId": "synthetic"}); err != nil {
		t.Errorf("known unwritten retirement poisoned transport: %v", err)
	}
	if err := completedWrite(t, p); err != nil {
		t.Fatalf("healthy cancel transport: %v", err)
	}
	if raw := wire.bytes(); !bytes.Contains(raw, []byte("session/cancel")) || bytes.Contains(raw, []byte("known-unwritten")) {
		t.Fatalf("post-retirement raw bytes: %s", raw)
	}
}

func TestCursorPromptRetiredDuringDurableIssueRemainsKnownUnwritten(t *testing.T) {
	// Serial: actual store authority/CAS and serialized writer, verified live peer.
	for _, at := range []string{"before issue", "authority callback", "unknown result"} {
		t.Run(at, func(t *testing.T) {
			e := newRequestEnv(t, "off", "synthetic-session")
			wire := &observedWire{}
			p := newProtocol(wire, strings.NewReader(""))
			defer p.close()
			now := time.Now()
			admitted := store.CursorInput{Owner: store.CursorOwner{StoreID: e.s.StoreID(), Runtime: e.binding}, Generation: 1, SubmissionID: "test-input", Order: 1, Epoch: 0, Text: "issue-retirement", CapturedAt: now, State: store.CursorInputAdmitted, TargetSession: e.binding.SessionID}
			check := func(store.Spawn) error { return nil }
			if err := e.s.CaptureCursorInput(context.Background(), admitted, now.Add(time.Second), check); err != nil {
				t.Fatal(err)
			}
			started := admitted
			started.State, started.RequestID, started.Deadline = store.CursorInputStarted, "1", now.Add(2*time.Second)
			if err := e.s.AdvanceCursorInput(context.Background(), admitted, started, started.Deadline, check); err != nil {
				t.Fatal(err)
			}
			obligation := &inputObligation{record: started}
			if at == "before issue" {
				obligation.retired.Store(true)
			}
			calls := 0
			current := func() bool { calls++; return at != "authority callback" || calls < 2 }
			issue := func() error {
				if at == "unknown result" {
					return errors.New("synthetic unknown issue commit result")
				}
				return obligation.issue(*e.rep, started, current)
			}
			done := make(chan error, 1)
			if _, err := p.requestGuardedIssue("session/prompt", map[string]string{"text": admitted.Text}, nil, func(err error) { done <- err }, issue); err != nil {
				t.Fatal(err)
			}
			var result error
			select {
			case result = <-done:
			case <-time.After(testWaitBudget(3 * time.Second)):
				t.Fatal("issue did not return")
			}
			if len(wire.bytes()) != 0 {
				t.Fatal("retired or unknown issue wrote prompt bytes")
			}
			saved, err := e.s.ReadCursorInput(e.binding.Connection, admitted.SubmissionID)
			if err != nil || saved.State != store.CursorInputStarted {
				t.Fatalf("issue changed record: %+v %v", saved, err)
			}
			if at == "unknown result" {
				if result == nil || !strings.Contains(result.Error(), "uncertain") {
					t.Fatalf("unknown issue became known unwritten: %v", result)
				}
				if err := p.notify("session/cancel", map[string]string{"sessionId": e.binding.SessionID}); err == nil {
					t.Fatal("uncertain transport accepted new output")
				}
				return
			}
			if !errors.Is(result, errPromptRetired) {
				t.Fatalf("known unwritten retirement became uncertain: %v", result)
			}
			if at == "authority callback" && calls < 2 {
				t.Fatal("did not reach guarded store issue")
			}
			if err := p.notify("session/cancel", map[string]string{"sessionId": e.binding.SessionID}); err != nil {
				t.Fatalf("retirement poisoned transport: %v", err)
			}
			if err := completedWrite(t, p); err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(wire.bytes(), []byte("session/cancel")) || bytes.Contains(wire.bytes(), []byte(admitted.Text)) {
				t.Fatalf("cancel/replay bytes: %s", wire.bytes())
			}
		})
	}
}

func TestCursorBlockedPaneRenderingCannotDelayCancellation(t *testing.T) {
	// Serial: verified runtime and reporter use process-wide environment.
	c := startCursorSession(t, "HOLD")
	c.wait(t, "active receipt", func() bool { return len(c.prompts(t)) == 1 })
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	c.pane.mu.Lock()
	c.pane.observe = func(raw []byte) {
		if bytes.Contains(raw, []byte("blocked-pane")) {
			once.Do(func() { close(entered); <-release })
		}
	}
	c.pane.mu.Unlock()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	c.keys(t, "blocked-pane")
	select {
	case <-entered:
	case <-time.After(testWaitBudget(time.Second)):
		t.Fatal("pane boundary did not block")
	}
	// More than the finite rendering buffer's entries; input remains consumable.
	c.keys(t, strings.Repeat("x", 100)+"\rqueued-after-render-pressure\r\x03")
	until := time.Now().Add(testWaitBudget(time.Second))
	for {
		cancelled := 0
		for _, r := range c.records(t) {
			if r.Kind == "submission_cancelled" {
				cancelled++
			}
		}
		if cancelled == 2 {
			break
		}
		if time.Now().After(until) {
			close(release)
			t.Fatal("blocked pane delayed control past queued work")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	c.keys(t, "^")
	c.wait(t, "visible rendering loss advice", func() bool {
		return bytes.Contains(c.pane.bytes(), []byte("Cursor pane output omitted under pressure; inspect the protected transcript"))
	})
	view, err := api.Get(c.e.s, api.RelayView{}, c.e.binding.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(view.JSONLPath)
	if err != nil {
		t.Fatal(err)
	}
	accepted, cancelled := map[string]bool{}, map[string]int{}
	lines := bytes.Split(raw, []byte("\n"))
	for n, line := range lines[:len(lines)-1] {
		var r submissionRecord
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		if r.Sequence != uint64(n+1) {
			t.Fatal("protected inspection found a missing record")
		}
		if r.Kind == "submission_accepted" && r.Data.Text != "HOLD" {
			accepted[r.Data.ID] = true
		}
		if r.Kind == "submission_cancelled" && !r.Data.Started {
			cancelled[r.Data.ID]++
		}
		if accepted[r.Data.ID] && (r.Kind == "submission_started" || r.Kind == "turn_outcome") {
			t.Fatal("omitted pane output fabricated queued execution")
		}
	}
	if len(accepted) != 2 || len(cancelled) != 2 {
		t.Fatalf("protected inspection lost affected outcomes: accepted=%v cancelled=%v", accepted, cancelled)
	}
	for id := range accepted {
		if cancelled[id] != 1 {
			t.Fatalf("protected inspection lacks cancellation for %s", id)
		}
	}
	if got := c.prompts(t); !reflect.DeepEqual(got, []string{"HOLD"}) {
		t.Fatalf("pane pressure dispatched cancelled queue: %q", got)
	}
	c.stop(t)
}

func TestCursorRepeatedExitPathKeepsOneTermination(t *testing.T) {
	// Serial: exit consumes its helper, so two genuine exits need two live helpers.
	// Same-helper repeated/obsolete flush completions are covered separately.
	for n := 1; n <= 2; n++ {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			c := startCursorSession(t, "HOLD")
			c.wait(t, "active prompt", func() bool { return len(c.prompts(t)) == 1 })
			c.keys(t, "/exit\r")
			select {
			case err := <-c.done:
				c.ended, c.endErr = true, err
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(testWaitBudget(5 * time.Second)):
				t.Fatal("exit did not terminate")
			}
			controls := 0
			for _, r := range c.records(t) {
				if r.Kind == "submission_terminated" {
					input, err := c.e.s.ReadCursorInput(r.Connection, r.Data.ID)
					if err != nil || input.State != store.CursorInputUnresolved || input.RequestID != r.Data.Request || r.Data.Completion != "unconfirmed" || !r.Data.RuntimeGone {
						t.Fatalf("termination lost uncertainty: input=%+v record=%+v error=%v", input, r, err)
					}
				}
				if r.Kind == "input_control" {
					controls++
					if r.Data.Control != "exit" || r.Data.InputID == "" || r.Data.InputEpoch == nil || r.Data.ConsumedAt.IsZero() {
						t.Fatalf("exit capture lost: %+v", r)
					}
				}
			}
			row, err := c.e.s.GetSpawn(c.e.binding.InstanceID)
			if err != nil || row.State != store.StateEnded || controls != 1 || rotationRecordCount(c, t, "session_end") != 1 || rotationRecordCount(c, t, "submission_terminated") != 1 || rotationRecordCount(c, t, "turn_outcome") != 0 || !reflect.DeepEqual(c.prompts(t), []string{"HOLD"}) {
				t.Fatalf("exit invented completion or replay: row=%+v error=%v records=%+v", row, err, c.records(t))
			}
		})
	}
}

func TestCursorRepeatedIdleReportsRequireNewControl(t *testing.T) {
	// Serial: actual idle-control recovery and its guarded waiting report.
	c := postBootstrapCursorSession(t, "off", "")
	for n := 1; n <= 2; n++ {
		c.keys(t, "\x03")
		c.wait(t, "new idle recovery", func() bool { return bytes.Count(c.pane.bytes(), []byte("submit a new prompt to continue")) == n })
		c.e.wantState(t, "recovery report", store.StateWaiting)
		if rotationRecordCount(c, t, "input_control") != n || sessionCancelCount(t, c) != 0 || len(c.prompts(t)) != 0 {
			t.Fatal("idle report discovered work or reused a control")
		}
	}
	c.keys(t, "explicit-after-reports\r")
	c.wait(t, "current report permits fresh input", func() bool { return rotationRecordCount(c, t, "turn_outcome") == 1 })
	c.stop(t)
	if !reflect.DeepEqual(c.prompts(t), []string{"explicit-after-reports"}) {
		t.Fatal("recovery replayed input")
	}
}
