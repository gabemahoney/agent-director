//go:build linux

package cursorhost

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/cursorpolicy"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/cursorfix"
)

// cancelAllowanceFile retains real protected writes and Syncs. Only the test's
// armed interval adds latency; controller return releases any remaining delay.
type cancelAllowanceFile struct {
	transcriptFile
	armed    atomic.Bool
	delay    time.Duration
	stop     chan struct{}
	once     sync.Once
	controls chan time.Time
}

type cancellationSnapshot struct {
	retired   int
	at, until time.Time
}

func (s cancellationSnapshot) check(t *testing.T, want int) {
	t.Helper()
	// Pin the approved policy independently of the product constants.
	allowance := 3*time.Second + time.Duration(want)*300*time.Millisecond
	if s.retired != want || s.at.IsZero() || !s.until.Equal(s.at.Add(allowance)) {
		t.Fatalf("cancellation snapshot R=%d at=%s until=%s; want R=%d and exactly %s", s.retired, s.at, s.until, want, allowance)
	}
}

func (s cancellationSnapshot) anchor(t *testing.T, consumed time.Time) {
	t.Helper()
	if consumed.IsZero() || !s.at.Equal(consumed) {
		t.Fatalf("snapshot timestamp %s differs from actual control consumed_at %s", s.at, consumed)
	}
}

func nextCancellationSnapshot(t *testing.T, snapshots <-chan cancellationSnapshot) cancellationSnapshot {
	t.Helper()
	select {
	case s := <-snapshots:
		return s
	case <-time.After(testWaitBudget(cursorProgressWatchdog)):
		t.Fatal("first control never published its deadline snapshot")
		return cancellationSnapshot{}
	}
}

func TestCursorCancellationCountsInitialHandoff(t *testing.T) {
	// b.gfx h8 round 3: the configured initial value owns finalization before
	// either its admission capture or protected acceptance reaches the queue.
	for _, phase := range []string{"capture", "record"} {
		t.Run(phase, func(t *testing.T) {
			snapshots := make(chan cancellationSnapshot, 4)
			options := Options{InitialPrompt: "initial-count", afterCancellationDeadline: func(n int, at, until time.Time) { snapshots <- cancellationSnapshot{n, at, until} }}
			save := newSaveBarrier(t, func(v store.CursorInput) bool {
				return v.State == store.CursorInputAdmitted && v.Text == "initial-count"
			})
			record, open := newRecordBarrier(t, "submission_accepted")
			entered, release := record.entered, record.unblock
			if phase == "capture" {
				options.beforeInputSave = save.before
				open = openTranscript
				entered, release = save.entered, save.open
			}
			defer release()
			i := &completeInput{ready: make(chan struct{})}
			c := beginCursorSessionWithOptions(t, options, cursorfix.Scenario{SessionID: "synthetic-session-1", Requests: []json.RawMessage{}}, open, i.start)
			c.wait(t, "initial input handoff", func() bool {
				select {
				case <-entered:
					return true
				default:
					return false
				}
			})
			i.emit(terminalInput{interrupt: true})
			nextCancellationSnapshot(t, snapshots).check(t, 1)
			release()
			c.wait(t, "initial input cancellation recovery", func() bool { return bytes.Contains(c.pane.bytes(), []byte("submit a new prompt to continue")) })
			c.stop(t)
			if len(c.prompts(t)) != 0 {
				t.Fatal("initial handoff replayed a prompt")
			}
		})
	}
}

func TestCursorCancellationCountsAdmissionBeforeSignal(t *testing.T) {
	// b.gfx h8 round 3: a real signal can arrive after accepted admission and
	// before emit assigns an input ID or inserts its value into the mailbox.
	snapshots := make(chan cancellationSnapshot, 4)
	control, open := newRecordBarrier(t, "input_control")
	defer control.unblock()
	i := &completeInput{ready: make(chan struct{})}
	c := postBootstrapCursorSessionWithOptions(t, Options{afterCancellationDeadline: func(n int, at, until time.Time) { snapshots <- cancellationSnapshot{n, at, until} }}, "off", "", open, i.start)
	c.wait(t, "ready", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Cursor ready")) })
	old := terminalInput{text: "accepted-before-signal", accepted: i.admit()}
	if !old.accepted {
		t.Fatal("ordinary input was not accepted")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	nextCancellationSnapshot(t, snapshots).check(t, 1)
	c.wait(t, "signal control record", func() bool {
		select {
		case <-control.entered:
			return true
		default:
			return false
		}
	})
	i.emit(old)
	control.unblock()
	select {
	case err := <-c.done:
		c.ended, c.endErr = true, err
		if err != nil {
			t.Fatalf("signal exit: %v", err)
		}
	case <-time.After(testWaitBudget(cursorProgressWatchdog)):
		t.Fatal("signal cleanup exceeded progress watchdog")
	}
	if len(c.prompts(t)) != 0 {
		t.Fatal("signal handoff replayed a prompt")
	}
}

func TestCursorCancellationCountsPendingDisposition(t *testing.T) {
	// b.gfx h8 round 3: the completed input is no longer active or queued,
	// but its captured terminal disposition is held in the real flush worker.
	snapshots := make(chan cancellationSnapshot, 8)
	save := newSaveBarrier(t, func(v store.CursorInput) bool { return v.State == store.CursorInputCompleted })
	defer save.open()
	i := &completeInput{ready: make(chan struct{})}
	options := Options{beforeInputDispositionWrite: save.before, afterCancellationDeadline: func(n int, at, until time.Time) { snapshots <- cancellationSnapshot{n, at, until} }}
	c := postBootstrapCursorSessionWithOptions(t, options, "off", "", openTranscript, i.start)
	i.submit(t, c, "pending-final-disposition")
	c.wait(t, "captured terminal disposition in flush worker", func() bool {
		select {
		case <-save.entered:
			return true
		default:
			return false
		}
	})
	var id, connection string
	for _, r := range c.records(t) {
		if r.Kind == "submission_accepted" && r.Data.Text == "pending-final-disposition" {
			id, connection = r.Data.ID, r.Connection
			if v := c.capturedInput(t, r); v.State == store.CursorInputCompleted {
				t.Fatal("terminal disposition was already durable")
			}
		}
	}
	if id == "" || rotationRecordCount(c, t, "turn_outcome") != 1 {
		t.Fatal("completed input never reached its captured terminal write")
	}
	i.emit(terminalInput{interrupt: true})
	nextCancellationSnapshot(t, snapshots).check(t, 1)
	save.open()
	c.wait(t, "recovery after disposition confirmation", func() bool { return bytes.Contains(c.pane.bytes(), []byte("submit a new prompt to continue")) })
	v, err := c.e.s.ReadCursorInput(connection, id)
	if err != nil || v.State != store.CursorInputCompleted {
		t.Fatalf("terminal disposition not confirmed: %+v %v", v, err)
	}
	i.emit(terminalInput{interrupt: true})
	nextCancellationSnapshot(t, snapshots).check(t, 0)
	c.wait(t, "empty recovery after durable finalization", func() bool { return bytes.Count(c.pane.bytes(), []byte("submit a new prompt to continue")) == 2 })
	c.stop(t)
	if got := c.prompts(t); len(got) != 1 || got[0] != "pending-final-disposition" {
		t.Fatalf("pending finalization replayed a prompt: %q", got)
	}
}

func (f *cancelAllowanceFile) Write(raw []byte) (int, error) {
	var r submissionRecord
	if err := json.Unmarshal(raw, &r); err != nil {
		return 0, err
	}
	if r.Kind == "input_control" {
		select {
		case f.controls <- r.Data.ConsumedAt:
		default:
		}
	}
	return f.transcriptFile.Write(raw)
}

func (f *cancelAllowanceFile) Sync() error {
	if f.armed.Load() {
		timer := time.NewTimer(f.delay)
		select {
		case <-timer.C:
		case <-f.stop:
		}
		timer.Stop()
	}
	return f.transcriptFile.Sync()
}

func (f *cancelAllowanceFile) release() { f.once.Do(func() { close(f.stop) }) }

func (f *cancelAllowanceFile) around(open func(string, store.CursorRuntime) (*transcript, error)) func(string, store.CursorRuntime) (*transcript, error) {
	return func(home string, binding store.CursorRuntime) (*transcript, error) {
		tr, err := open(home, binding)
		if err == nil {
			f.transcriptFile = tr.file
			tr.file = f
		}
		return tr, err
	}
}

func TestCursorCancellationInputAllowance(t *testing.T) {
	// b.gfx h8: 24 inputs need more than the old three seconds of serial Syncs,
	// but fit within the single composed cancellation budget. No prompt is sent.
	const n = 24
	snapshots := make(chan cancellationSnapshot, 4)
	barrier, open := newRecordBarrier(t, "user_input")
	f := &cancelAllowanceFile{delay: 100 * time.Millisecond, stop: make(chan struct{}), controls: make(chan time.Time, 4)}
	i := &completeInput{ready: make(chan struct{})}
	options := Options{
		beforeControllerCleanup:   func(error) { f.release() },
		afterCancellationDeadline: func(n int, at, until time.Time) { snapshots <- cancellationSnapshot{n, at, until} },
	}
	c := beginCursorSessionWithOptions(t, options, cursorfix.Scenario{SessionID: "synthetic-session-1", Requests: []json.RawMessage{}}, f.around(open), i.start)
	defer f.release()
	defer barrier.unblock()
	c.wait(t, "ready", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Cursor ready")) })
	i.submit(t, c, "cancel-00")
	c.wait(t, "first input prepared", func() bool {
		select {
		case <-barrier.entered:
			return true
		default:
			return false
		}
	})
	for j := 1; j < n; j++ {
		i.submit(t, c, fmt.Sprintf("cancel-%02d", j))
	}
	f.armed.Store(true)
	i.emit(terminalInput{interrupt: true})
	firstSnapshot := nextCancellationSnapshot(t, snapshots)
	firstSnapshot.check(t, n)
	barrier.unblock()
	c.wait(t, "all delayed cancellations and recovery", func() bool {
		return bytes.Contains(c.pane.bytes(), []byte("submit a new prompt to continue"))
	})
	var first time.Time
	select {
	case first = <-f.controls:
	default:
		t.Fatal("recovery lacks protected control consumption time")
	}
	firstSnapshot.anchor(t, first)
	if elapsed := time.Since(first); elapsed <= cancelWait {
		t.Fatalf("latency injection did not cross the old deadline: %s", elapsed)
	}
	f.armed.Store(false)
	c.stop(t)
	observed, cancelled := map[string]string{}, map[string]int{}
	controls := 0
	for _, r := range c.records(t) {
		switch r.Kind {
		case "input_control":
			if r.Data.Control == "interrupt" {
				controls++
				firstSnapshot.anchor(t, r.Data.ConsumedAt)
			}
		case "submission_accepted", "input_observed":
			if _, duplicate := observed[r.Data.ID]; duplicate {
				t.Fatalf("duplicate input observation: %+v", r)
			}
			observed[r.Data.ID] = r.Data.Text
		case "submission_cancelled":
			if r.Data.Started {
				t.Fatal("queued cancellation fabricated execution")
			}
			cancelled[r.Data.ID]++
			v := c.capturedInput(t, r)
			if v.State != store.CursorInputCancelled {
				t.Fatalf("input %s disposition: %+v", r.Data.ID, v)
			}
		}
	}
	if controls != 1 {
		t.Fatalf("protected interrupt count %d; want one actual control anchor", controls)
	}
	texts := map[string]bool{}
	for id, text := range observed {
		if cancelled[id] != 1 || texts[text] {
			t.Fatalf("input %s/%q cancellation count %d or duplicate text", id, text, cancelled[id])
		}
		texts[text] = true
	}
	if len(observed) != n || len(cancelled) != n {
		t.Fatalf("retired inputs: observed=%v cancelled=%v; want %d exact outcomes", observed, cancelled, n)
	}
	for j := 0; j < n; j++ {
		if !texts[fmt.Sprintf("cancel-%02d", j)] {
			t.Fatalf("missing input %d", j)
		}
	}
	if got := c.prompts(t); len(got) != 0 {
		t.Fatalf("retired prompts reached runtime: %q", got)
	}
}

func TestCursorCancellationEmptyBudgetDoesNotExtend(t *testing.T) {
	// b.gfx h8: an empty retirement keeps the original three-second bound,
	// including when another control arrives while its protected Sync is slow.
	for _, repeated := range []bool{false, true} {
		t.Run(fmt.Sprintf("repeated=%v", repeated), func(t *testing.T) {
			snapshots := make(chan cancellationSnapshot, 4)
			type repeatWitness struct{ consumed, handled, until time.Time }
			repeats := make(chan repeatWitness, 4)
			var repeatQueued sync.Once
			var mailbox *inputMailbox
			f := &cancelAllowanceFile{delay: 5 * time.Second, stop: make(chan struct{}), controls: make(chan time.Time, 4)}
			i := &completeInput{ready: make(chan struct{})}
			type result struct {
				at  time.Time
				err error
			}
			returned := make(chan result, 1)
			options := Options{
				configureInputMailbox: func(m *inputMailbox) { mailbox = m },
				afterCancellationDeadline: func(n int, at, until time.Time) {
					snapshots <- cancellationSnapshot{n, at, until}
					if repeated {
						// Queue the repeat at the actual first selection, rather than
						// asking the test goroutine to wake inside a timing window.
						repeatQueued.Do(func() { mailbox.put(terminalInput{interrupt: true}) })
					}
				},
				afterRepeatedCancellationControl: func(consumed, handled, until time.Time) {
					repeats <- repeatWitness{consumed, handled, until}
				},
				beforeControllerCleanup: func(err error) {
					returned <- result{time.Now(), err}
					f.release()
				},
			}
			c := beginCursorSessionWithOptions(t, options, cursorfix.Scenario{SessionID: "synthetic-session-1", Requests: []json.RawMessage{}}, f.around(openTranscript), i.start)
			defer f.release()
			c.wait(t, "ready", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Cursor ready")) })
			f.armed.Store(true)
			i.emit(terminalInput{interrupt: true})
			firstSnapshot := nextCancellationSnapshot(t, snapshots)
			firstSnapshot.check(t, 0)
			var r result
			select {
			case r = <-returned:
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("blocked recovery exceeded finite progress watchdog")
			}
			if repeated {
				// The same controller publishes the witness before its return.
				// Inspecting it afterwards cannot race a late test-thread wakeup.
				var witness repeatWitness
				select {
				case witness = <-repeats:
				default:
					t.Fatalf("controller ended without handling the live repeat: %v", r.err)
				}
				if !witness.consumed.After(firstSnapshot.at) || witness.handled.Before(witness.consumed) || !witness.handled.Before(firstSnapshot.until) || !witness.until.Equal(firstSnapshot.until) {
					t.Fatalf("repeat was not handled during the original live deadline: first=%+v repeat=%+v", firstSnapshot, witness)
				}
			}
			var first time.Time
			select {
			case first = <-f.controls:
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("control never reached protected Sync")
			}
			firstSnapshot.anchor(t, first)
			elapsed := r.at.Sub(first)
			if r.err == nil || !strings.Contains(r.err.Error(), "timed out") || r.at.Before(firstSnapshot.until) {
				t.Fatalf("original empty cancellation bound lost: elapsed=%s error=%v", elapsed, r.err)
			}
			if err := c.awaitFailure(t, testWaitBudget(cursorProgressWatchdog)); !strings.Contains(err.Error(), "timed out") {
				t.Fatalf("unexpected cleanup result: %v", err)
			}
			if len(c.prompts(t)) != 0 || bytes.Contains(c.pane.bytes(), []byte("submit a new prompt to continue")) {
				t.Fatal("timed-out cancellation recovered or replayed input")
			}
			controls := 0
			for _, record := range c.records(t) {
				if record.Kind == "input_control" && record.Data.Control == "interrupt" {
					if controls == 0 {
						firstSnapshot.anchor(t, record.Data.ConsumedAt)
					}
					controls++
				}
			}
			if controls == 0 {
				t.Fatal("timeout lacks its actual protected control record")
			}
			if len(snapshots) != 0 {
				t.Fatal("a repeated control selected a new cancellation deadline")
			}
			t.Logf("first control retained its three-second deadline: %s; repeated=%v", elapsed, repeated)
		})
	}
}

func TestCursorCancellationRetiredInputCount(t *testing.T) {
	// b.gfx h8 round 3: ownership spans handoffs and captured terminal writes;
	// release of mailbox capacity is separate from confirmed finalization.
	m := newInputMailbox()
	observe := func(epoch uint64) *inputFinalization {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.observeLocked(epoch)
	}
	initial, admission := observe(0), observe(0)
	newer := observe(1)
	if got := m.retiredCount(1); got != 2 {
		t.Fatalf("handoff ownership count %d; want 2", got)
	}
	m.finalized(initial)
	m.finalized(initial) // shared copies cannot release ownership twice
	if got := m.retiredCount(1); got != 1 {
		t.Fatalf("durable completion count %d; want 1", got)
	}
	m.finalized(admission)
	m.finalized(newer)
	m.put(terminalInput{text: "captured", accepted: true})
	v, ok := m.take()
	if !ok {
		t.Fatal("accepted observation missing")
	}
	m.release(v)
	v.obligation = &inputObligation{final: true}
	if got := m.retiredCount(1); got != 1 {
		t.Fatalf("captured is not durable: R=%d", got)
	}
	m.finalized(v.finalization)
	if got := m.retiredCount(1); got != 0 {
		t.Fatalf("confirmed terminal write retained R=%d", got)
	}
	m.put(terminalInput{text: "refused"})
	if got := m.retiredCount(1); got != 0 {
		t.Fatalf("refused input counted: %d", got)
	}
	for j := 0; j < 2*maxQueuedSubmissions; j++ {
		observe(0)
	}
	if got := m.retiredCount(1); got != maxQueuedSubmissions+1 {
		t.Fatalf("hard maximum retired count %d; want %d", got, maxQueuedSubmissions+1)
	}
	if got := cursorpolicy.MaxCancellationWait; got != 12900*time.Millisecond {
		t.Fatalf("hard maximum cancellation allowance %s; want 12.9s", got)
	}
}
