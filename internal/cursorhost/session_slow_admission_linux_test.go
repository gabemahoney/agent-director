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
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/cursorfix"
)

// slowAdmission parks one actual authority result and dispatches its check timer
// causally. Real authority reads and cancellation remain; only the deliberately
// parked receipt's deadline clock is driven by the test (b.gfx).
type slowAdmission struct {
	armed     atomic.Bool
	entered   chan *parkedAdmission
	timer     chan chan time.Time
	release   chan struct{}
	once      sync.Once
	admission *promptAdmission
}

// b.gfx: park before the first authority read, so a later report cannot
// retroactively admit startup input. The mirror retains late confirmation.
func TestCursorWaitingProbeObservationOrder(t *testing.T) {
	for _, mode := range []string{"before-commit", "after-commit", "tie", "same-state-quick", "same-state-late", "same-state-expiry-published", "after-commit-expiry-published"} {
		t.Run(mode, func(t *testing.T) {
			same := strings.HasPrefix(mode, "same-state")
			publishedAfterExpiry := strings.HasSuffix(mode, "expiry-published")
			dir := t.TempDir()
			event, phase := "SessionStart", "before"
			if same {
				event = "Stop"
			}
			if strings.HasPrefix(mode, "after-commit") || mode == "tie" || mode == "same-state-quick" || publishedAfterExpiry {
				phase = "after"
			}
			t.Setenv("AD_TEST_CURSOR_BARRIER_DIR", dir)
			t.Setenv("AD_TEST_CURSOR_BARRIER_EVENT", event)
			t.Setenv("AD_TEST_CURSOR_BARRIER_PHASE", phase)
			releaseReport := func() {
				if e := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); e != nil {
					t.Error(e)
				}
			}
			defer releaseReport()
			slow := newSlowAdmission()
			defer slow.unblock()
			var clock atomic.Int64
			clock.Store(1000) // install precedes a real state-changing hook write
			entered, release := make(chan struct{}, 1), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			expired, resumeExpiry := make(chan struct{}), make(chan struct{})
			var expiryOnce sync.Once
			unblockExpiry := func() { expiryOnce.Do(func() { close(resumeExpiry) }) }
			defer unblockExpiry()
			var mailbox *inputMailbox
			options := Options{configureInputMailbox: func(m *inputMailbox) { mailbox = m }, configureAdmission: func(a *promptAdmission) {
				slow.install(a)
				a.clock = func() time.Time { return time.UnixMilli(clock.Load()) }
				if publishedAfterExpiry {
					a.afterQuickExpiry = func() { close(expired); <-resumeExpiry }
				}
				a.beforeCheck = func() {
					if slow.armed.Load() {
						entered <- struct{}{}
						<-release
					}
				}
			}}
			c := beginCursorSessionWithOptions(t, options, cursorfix.Scenario{SessionID: "synthetic-session-1", Requests: []json.RawMessage{}}, openTranscript, terminalLoop)
			if same {
				c.wait(t, "startup enabled", func() bool { return bytes.Contains(c.pane.bytes(), []byte("Cursor ready")) })
				clock.Store(time.Now().Add(time.Hour).UnixMilli()) // old waiting stamp < install
				c.keys(t, "\x03")
			}
			c.wait(t, "report parked", func() bool { _, e := os.Stat(filepath.Join(dir, "entered")); return e == nil })
			row, e := c.e.s.GetSpawn(c.e.binding.InstanceID)
			if e != nil {
				t.Fatal(e)
			}
			beforeVersion := row.Snapshot.RowVersion
			if mode == "before-commit" {
				clock.Store(1001)
			} else if !same {
				clock.Store(row.StateChangedMillis)
				if strings.HasPrefix(mode, "after-commit") {
					clock.Add(1)
				}
			}
			const text = "probe-observation-order"
			slow.armed.Store(true)
			c.keys(t, text+"\r")
			c.wait(t, "probe parked before read", func() bool {
				select {
				case <-entered:
					return true
				default:
					return false
				}
			})
			if mode != "same-state-quick" {
				var timer chan time.Time
				c.wait(t, "quick timer", func() bool {
					select {
					case timer = <-slow.timer:
						return true
					default:
						return false
					}
				})
				c.wait(t, "quick timer consumed", func() bool {
					select {
					case timer <- time.Now():
						return true
					default:
						return false
					}
				})
				if publishedAfterExpiry {
					// b.gfx round 2: the timer arm has won, but the terminal
					// has not taken a.mu or transferred the receipt yet.
					c.wait(t, "terminal parked after selecting expiry", func() bool {
						select {
						case <-expired:
							return true
						default:
							return false
						}
					})
					receipt := slow.currentReceipt(t)
					slow.armed.Store(false)
					unblock()
					c.wait(t, "positive result published before terminal resumes", func() bool {
						select {
						case <-receipt.done:
							return true
						default:
							return false
						}
					})
					if v := receipt.verdict; !v.eligible || v.err != nil || v.quickOnly != same {
						t.Fatalf("published authority=%+v, want positive quickOnly=%v", v, same)
					}
					unblockExpiry()
				}
				c.wait(t, "pending observation inserted before releasing report", func() bool {
					mailbox.mu.Lock()
					defer mailbox.mu.Unlock()
					return len(mailbox.items) == 1
				})
			}
			// The negative explicitly crosses the quick timer before letting the
			// real SessionStart write run; its first probe read is still parked.
			releaseReport()
			c.wait(t, "waiting committed", func() bool {
				r, e := c.e.s.GetSpawn(row.InstanceID)
				return e == nil && r.State == store.StateWaiting && ((mode != "before-commit" && mode != "same-state-late") || r.Snapshot.RowVersion > beforeVersion)
			})
			// Keep the result observer unarmed so only the before-read gate parks.
			slow.armed.Store(false)
			unblock()
			want := strings.HasPrefix(mode, "after-commit") || mode == "same-state-quick"
			c.wait(t, "probe disposition", func() bool {
				return rotationRecordCount(c, t, "submission_refused") > 0 || rotationRecordCount(c, t, "turn_outcome") > 0
			})
			c.stop(t)
			if got := c.prompts(t); (len(got) == 1 && got[0] == text) != want || len(got) > 1 {
				t.Fatalf("probe %s prompts=%q want admitted=%v", mode, got, want)
			}
			if n := rotationRecordCount(c, t, "submission_refused"); (n == 0) != want {
				t.Fatalf("probe %s refusal count=%d", mode, n)
			}
		})
	}
}

// b.gfx: await must propagate input EOF even when retirement also cancels a
// pending receipt. The error-first variant keeps that receipt asleep until EOF
// has necessarily been selected by the real controller.
func TestCursorPendingAdmissionInputClosed(t *testing.T) {
	for _, errorFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(errorFirst), func(t *testing.T) {
			slow := newSlowAdmission()
			defer slow.unblock()
			var mailbox *inputMailbox
			i := &completeInput{ready: make(chan struct{})}
			c := postBootstrapCursorSessionWithOptions(t, Options{configureAdmission: slow.install, configureInputMailbox: func(m *inputMailbox) { mailbox = m }}, "off", "", openTranscript, i.start)
			if errorFirst {
				slow.admission.mu.Lock()
				slow.admission.authorityContext = func(until time.Time) (context.Context, context.CancelFunc) {
					ctx, cancel := (&manualAuthorityClock{}).start(until)
					t.Cleanup(cancel)
					return ctx, func() {} // order cancellation only; expiry stays test-controlled
				}
				slow.admission.mu.Unlock()
			}
			slow.armed.Store(true)
			c.keys(t, "pending-before-eof\r")
			slow.expire(t, c, true)
			receipt := slow.currentReceipt(t)
			c.wait(t, "pending input popped", func() bool {
				mailbox.mu.Lock()
				defer mailbox.mu.Unlock()
				return len(mailbox.items) == 0 && mailbox.count == 1
			})
			i.emit(terminalInput{err: io.EOF})
			// Await the expected failure directly: Run may finish immediately.
			c.awaitFailure(t, testWaitBudget(5*time.Second))
			_, e := c.controllerResult()
			if e == nil || !strings.Contains(e.Error(), "Cursor pane input closed") {
				t.Fatalf("EOF result=%v", e)
			}
			if counts := mailboxCounts(mailbox); counts != [4]int{} {
				t.Fatalf("EOF capacity=%v", counts)
			}
			slow.unblock()
			select {
			case <-receipt.done:
			case <-time.After(testWaitBudget(time.Second)):
				t.Fatal("late EOF worker stuck")
			}
			assertRetiredInput(t, c, "pending-before-eof")
		})
	}
}

// b.gfx: a positive receipt keeps its reservation and durable obligation
// cleanup-visible until the session queue takes ownership.
func TestCursorPendingAdmissionPersistenceFailure(t *testing.T) {
	for _, mode := range []string{"admission", "record"} {
		t.Run(mode, func(t *testing.T) {
			const text = "receipt-persistence-failure"
			slow := newSlowAdmission()
			defer slow.unblock()
			save := newSaveBarrier(t, func(next store.CursorInput) bool { return next.State == store.CursorInputAdmitted && next.Text == text })
			defer save.open()
			captured := make(chan store.CursorInput, 1)
			var mailbox *inputMailbox
			opener := openTranscript
			if mode == "record" {
				opener = func(home string, b store.CursorRuntime) (*transcript, error) {
					tr, e := openTranscript(home, b)
					if e == nil {
						tr.file = &rotationSyncFailure{transcriptFile: tr.file, kind: "submission_accepted", writeFailure: true}
					}
					return tr, e
				}
			}
			c := postBootstrapCursorSessionWithOptions(t, Options{configureAdmission: slow.install, configureInputMailbox: func(m *inputMailbox) { mailbox = m }, beforeInputSave: func(next store.CursorInput) {
				if next.Text == text {
					captured <- next
				}
				save.before(next)
			}}, "off", "", opener, terminalLoop)
			slow.armed.Store(true)
			c.keys(t, text+"\r")
			slow.expire(t, c, true)
			slow.unblock()
			if mode == "admission" {
				save.fatal(t, c, text)
			} else {
				save.wait(t, c)
				save.open()
				e := c.awaitFailure(t, testWaitBudget(5*time.Second))
				if e.Error() != "transcript write failed" {
					t.Fatalf("record error=%v", e)
				}
			}
			if counts := mailboxCounts(mailbox); counts != [4]int{} {
				t.Errorf("%s failure leaked reservation: %v", mode, counts)
			}
			next := <-captured
			row, e := c.e.s.ReadCursorInput(next.Owner.Runtime.Connection, next.SubmissionID)
			want := store.CursorInputRefused
			if mode == "record" {
				want = store.CursorInputCancelled
			}
			if e != nil || row.State != want {
				t.Errorf("%s retained input state=%s err=%v want %s", mode, row.State, e, want)
			}
			rotationNoBytes(t, c, text)
		})
	}
}

// b.gfx: a delayed first read judges durable holds at read time. Clearing one
// before that read permits input; leaving it present still refuses it.
func TestCursorPendingAdmissionReadsCurrentHold(t *testing.T) {
	for _, clear := range []bool{false, true} {
		t.Run(fmt.Sprint(clear), func(t *testing.T) {
			slow := newSlowAdmission()
			defer slow.unblock()
			entered, release := make(chan struct{}, 1), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			c := postBootstrapCursorSessionWithOptions(t, Options{configureAdmission: func(a *promptAdmission) {
				slow.install(a)
				a.beforeCheck = func() {
					if slow.armed.Load() {
						entered <- struct{}{}
						<-release
					}
				}
			}}, "off", "", openTranscript, terminalLoop)
			slow.pauseQueuedStoreClock(t)
			b, e := c.e.s.ReadCursorRuntime(c.e.binding.InstanceID)
			if e != nil {
				t.Fatal(e)
			}
			gate := store.HookGate{Event: "PermissionRequest", ParentPID: b.GatewayPID, ParentStart: b.GatewayStart, SessionID: b.SessionID, Cursor: &b}
			const token = "bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb"
			if _, a, e := c.e.s.InsertRelayRequest(b.InstanceID, gate, store.RelayRequest{RequestToken: token, ToolName: "Bash", ToolInput: "{}", SettledAt: time.Now().Add(time.Minute)}, 0, store.DefaultLockWait); e != nil || !a.Applied {
				t.Fatalf("hold: %+v %v", a, e)
			}
			slow.armed.Store(true)
			c.keys(t, "read-current-hold\r")
			c.wait(t, "held probe before read", func() bool {
				select {
				case <-entered:
					return true
				default:
					return false
				}
			})
			var timer chan time.Time
			c.wait(t, "hold quick timer", func() bool {
				select {
				case timer = <-slow.timer:
					return true
				default:
					return false
				}
			})
			c.wait(t, "hold quick timer consumed", func() bool {
				select {
				case timer <- time.Now():
					return true
				default:
					return false
				}
			})
			receipt := slow.currentReceipt(t)
			// b.gfx review 2: deliberately outlive the receipt's original real
			// deadline while the first read is still parked. This timer proves
			// the fixture repair; it never advances the manual authority clock.
			original, ok := receipt.ctx.Deadline()
			if !ok || !original.Equal(receipt.until) {
				t.Fatal("paused receipt lost its original deadline")
			}
			delay := time.NewTimer(time.Until(original.Add(time.Millisecond)))
			select {
			case <-delay.C:
			case err := <-c.done:
				c.ended, c.endErr = true, err
				t.Fatalf("session ended during deliberate before-read pause: %v", err)
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("before-read delay exceeded fixture progress watchdog")
			}
			delay.Stop()
			if !time.Now().After(original) || receipt.ctx.Err() != nil {
				t.Fatalf("pause did not preserve authority beyond original deadline: original=%v err=%v", original, receipt.ctx.Err())
			}
			t.Log("first read remains parked after original three-second deadline; manual authority is unexpired")
			if clear {
				c.e.exec(t, `UPDATE permission_requests SET proven_gone_at=? WHERE request_token=?`, time.Now().UnixMilli(), token)
			}
			slow.armed.Store(false)
			unblock()
			c.wait(t, "hold disposition", func() bool {
				return rotationRecordCount(c, t, "submission_refused") > 0 || rotationRecordCount(c, t, "turn_outcome") > 0
			})
			c.stop(t)
			if deadline, ok := receipt.ctx.Deadline(); !ok || !deadline.Equal(original) || !receipt.until.Equal(original) {
				t.Fatal("store clock translation changed the captured receipt deadline")
			}
			if got := c.prompts(t); (len(got) == 1 && got[0] == "read-current-hold") != clear || len(got) > 1 {
				t.Fatalf("read-time clear=%v prompts=%q", clear, got)
			}
		})
	}
}

func newSlowAdmission() *slowAdmission {
	return &slowAdmission{entered: make(chan *parkedAdmission, maxQueuedSubmissions), timer: make(chan chan time.Time, maxQueuedSubmissions), release: make(chan struct{})}
}

func (s *slowAdmission) install(a *promptAdmission) {
	s.admission = a
	// Parking a check is not an authority timeout. Only the expiry owner advances
	// its clock; every receipt still retains cancellation and its original deadline.
	a.authorityContext = func(until time.Time) (context.Context, context.CancelFunc) {
		return (&manualAuthorityClock{}).start(until)
	}
	a.afterCheck = func(ok bool) {
		if s.armed.Load() {
			parked := &parkedAdmission{eligible: ok, release: make(chan struct{})}
			s.entered <- parked
			select {
			case <-parked.release:
			case <-s.release:
			}
		}
	}
	a.checkTimer = func(d time.Duration) (<-chan time.Time, func()) {
		if s.armed.Load() {
			ch := make(chan time.Time)
			s.timer <- ch
			return ch, func() {}
		}
		timer := time.NewTimer(d)
		return timer.C, func() { timer.Stop() }
	}
}

// pauseQueuedStoreClock freezes only deliberate before-read fixture parking.
// The receipt keeps its original deadline/context; the real store receives the
// same remaining authority budget on its wall clock, with cancellation linked.
func (s *slowAdmission) pauseQueuedStoreClock(t *testing.T) {
	t.Helper()
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	validate := s.admission.validate
	if validate == nil {
		t.Fatal("queued validator is not installed")
	}
	s.admission.validate = func(ctx context.Context, until time.Time) (bool, error) {
		clock, ok := ctx.(*manualAuthorityClock)
		if !ok || !clock.deadline.Equal(until) {
			return false, fmt.Errorf("paused store validator lost the original authority context")
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		remaining := clock.remaining()
		if remaining <= 0 {
			return false, context.DeadlineExceeded
		}
		storeUntil := time.Now().Add(remaining)
		readCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), storeUntil)
		stop := context.AfterFunc(ctx, cancel)
		defer cancel()
		defer stop()
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return validate(readCtx, storeUntil)
	}
}

func (s *slowAdmission) unblock() {
	s.armed.Store(false)
	s.once.Do(func() { close(s.release) })
}

type parkedAdmission struct {
	eligible bool
	release  chan struct{}
	once     sync.Once
}

func (p *parkedAdmission) unblock() { p.once.Do(func() { close(p.release) }) }

func (s *slowAdmission) expire(t *testing.T, c *cursorSession, want bool) *parkedAdmission {
	t.Helper()
	var parked *parkedAdmission
	c.wait(t, "actual admission check finished and parked", func() bool {
		select {
		case parked = <-s.entered:
			if parked.eligible != want {
				t.Fatalf("admission authority=%v, want %v", parked.eligible, want)
			}
			return true
		default:
			return false
		}
	})
	var expiry chan time.Time
	c.wait(t, "admission timer installed", func() bool {
		select {
		case expiry = <-s.timer:
			return true
		default:
			return false
		}
	})
	// An unbuffered send proves verify consumed the original 100 ms expiry
	// while the real result was still parked; neither CPU load nor sleep orders it.
	c.wait(t, "admission check crosses original expiry", func() bool {
		select {
		case expiry <- time.Now().Add(admissionCheckWait):
			return true
		default:
			return false
		}
	})
	return parked
}

// b.gfx: committed waiting plus turn_end proof must admit one follow-up even
// when its positive authority check outlives the terminal's 100 ms wait.
func TestCursorTurnEndSlowPositiveAdmission(t *testing.T) {
	// Serial: real Run, SQLite, report child, PTY and synthetic ACP peer.
	for _, route := range []string{"waiting-handoff", "queued-validator"} {
		t.Run(route, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("AD_TEST_CURSOR_BARRIER_DIR", dir)
			t.Setenv("AD_TEST_CURSOR_BARRIER_EVENT", "Stop")
			t.Setenv("AD_TEST_CURSOR_BARRIER_PHASE", "after")
			slow := newSlowAdmission()
			var clock atomic.Int64
			clock.Store(1000)
			checkEntered, checkRelease := make(chan struct{}, 1), make(chan struct{})
			var checkOnce sync.Once
			releaseCheck := func() { checkOnce.Do(func() { close(checkRelease) }) }
			defer releaseCheck()
			c := postBootstrapCursorSessionWithOptions(t, Options{configureAdmission: func(a *promptAdmission) {
				slow.install(a)
				a.clock = func() time.Time { return time.UnixMilli(clock.Load()) }
				if route == "waiting-handoff" {
					a.beforeCheck = func() {
						if slow.armed.Load() {
							checkEntered <- struct{}{}
							<-checkRelease
						}
					}
				}
			}}, "on", "", openTranscript, terminalLoop)
			defer slow.unblock()
			releaseReport := func() {
				if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
					t.Error(err)
				}
			}
			defer releaseReport()
			before, err := c.e.s.ReadCursorRuntime(c.e.binding.InstanceID)
			if err != nil {
				t.Fatal(err)
			}
			permission, chunk := cancelTurnFrames(t)
			c.e.runtime.Configure(t, cursorfix.Scenario{SessionID: "synthetic-session-1", Requests: []json.RawMessage{permission}, AfterAnswers: []json.RawMessage{chunk}})
			c.keys(t, "cancel-turn\r")
			c.wait(t, "request admitted", func() bool { return rotationRecordCount(c, t, "authorization_admitted") == 1 })
			token := flushRequestToken(t, c)
			c.decide(t, token, "allow")
			c.wait(t, "Stop committed waiting before returning", func() bool { _, err := os.Stat(filepath.Join(dir, "entered")); return err == nil })
			binding, err := c.e.s.ReadCursorRuntime(c.e.binding.InstanceID)
			if err != nil {
				t.Fatal(err)
			}
			if binding != before {
				t.Fatalf("turn-end changed full runtime binding: before=%+v after=%+v", before, binding)
			}
			row, err := c.e.s.GetSpawn(binding.InstanceID)
			if err != nil {
				t.Fatal(err)
			}
			if row.State != store.StateWaiting {
				t.Fatalf("Stop state=%s, want waiting", row.State)
			}
			if got := c.e.request(t, token); got.DeliveredAt.IsZero() || got.ProvenGoneHow != store.ProvenGoneTurnEnd || got.HoldsDialog(store.AgentCursor, binding.Token) {
				t.Fatalf("answered request still holds admission: %+v", got)
			}
			if route == "queued-validator" {
				releaseReport()
				c.wait(t, "completed turn enables queued validation", func() bool {
					a := slow.admission
					a.mu.Lock()
					defer a.mu.Unlock()
					return a.queued && a.ready.Load() && a.check == nil
				})
			} else {
				a := slow.admission
				a.mu.Lock()
				waiting := !a.ready.Load() && a.check != nil
				a.mu.Unlock()
				if !waiting {
					t.Fatal("follow-up missed committed waiting handoff")
				}
			}
			c.e.runtime.Configure(t, cursorfix.Scenario{SessionID: binding.SessionID, Requests: []json.RawMessage{}})
			clock.Store(row.StateChangedMillis + 1)
			slow.armed.Store(true)
			const follow = "one-follow-up-after-turn-end"
			c.keys(t, follow+"\r")
			if route == "waiting-handoff" {
				// take has captured the waiting probe. Release the real hook
				// before the longer result/timer assertions to minimize its park.
				c.wait(t, "waiting check captured before hook release", func() bool {
					select {
					case <-checkEntered:
						return true
					default:
						return false
					}
				})
				releaseReport()
				releaseCheck()
			}
			slow.expire(t, c, true)
			slow.unblock()
			releaseReport()
			if err := VerifyRuntime(binding, false); err != nil {
				t.Fatal(err)
			}
			if err := VerifyPane(c.e.s, row, config.Default()); err != nil {
				t.Fatal(err)
			}
			c.wait(t, "follow-up disposition", func() bool {
				return rotationRecordCount(c, t, "submission_refused") != 0 || rotationRecordCount(c, t, "turn_outcome") == 2
			})
			if n := rotationRecordCount(c, t, "submission_refused"); n != 0 {
				t.Fatalf("positive check crossing 100 ms falsely refused the only follow-up: refused=%d pane=%s", n, c.pane.bytes())
			}
			c.wait(t, "follow-up Stop complete", func() bool { return bytes.Count(c.pane.bytes(), []byte("Cursor turn complete")) == 2 })
			c.stop(t)
			if got := c.prompts(t); !reflect.DeepEqual(got, []string{"cancel-turn", follow}) {
				t.Fatalf("ACP prompts=%q", got)
			}
			accepted := 0
			for _, r := range c.records(t) {
				if r.Kind == "submission_accepted" && r.Data.Text == follow {
					accepted++
					if got := c.capturedInput(t, r); got.State != store.CursorInputCompleted {
						t.Fatalf("follow-up durable state=%+v", got)
					}
				}
			}
			if accepted != 1 {
				t.Fatalf("follow-up admitted %d times", accepted)
			}
			if bytes.Contains(c.pane.bytes(), []byte("gateway_refused")) {
				t.Fatalf("follow-up gateway refusal: %s", c.pane.bytes())
			}
		})
	}
}

// currentReceipt observes an already parked worker; it creates no work.
func (s *slowAdmission) currentReceipt(t *testing.T) *admissionReceipt {
	t.Helper()
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	if len(s.admission.inflight) != 1 {
		t.Fatalf("outstanding check count=%d, want 1", len(s.admission.inflight))
	}
	for r := range s.admission.inflight {
		return r
	}
	panic("unreachable")
}

// assertRetiredInput checks both history and actual wire bytes after the late
// worker has returned. A cancellation record is observation, not admission.
func assertRetiredInput(t *testing.T, c *cursorSession, text string) {
	t.Helper()
	observed := 0
	for _, r := range c.records(t) {
		if r.Data.Text != text {
			continue
		}
		if r.Kind == "submission_accepted" || r.Kind == "submission_started" || r.Kind == "user_input" {
			t.Fatalf("retired pending input admitted: %+v", r)
		}
		if r.Kind == "input_observed" {
			observed++
			if r.Data.Durable == nil || *r.Data.Durable {
				t.Fatalf("pending observation claims durable admission: %+v", r)
			}
			row, err := c.e.s.ReadCursorInput(r.Connection, r.Data.ID)
			if err != nil || row.State != store.CursorInputCancelled {
				t.Fatalf("pending cancellation row=%+v error=%v", row, err)
			}
		}
	}
	if observed != 1 {
		t.Fatalf("retired input observations=%d, want 1", observed)
	}
	raw, err := os.ReadFile(c.e.runtime.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(text)) {
		t.Fatalf("late positive emitted retired prompt bytes: %s", raw)
	}
}

func mailboxCounts(m *inputMailbox) [4]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return [4]int{m.count, m.bytes, m.heldCount, m.heldBytes}
}

// manualAuthorityClock advances the receipt's original deadline without a
// wall-clock wait, while preserving context cancellation and Deadline().
type manualAuthorityClock struct {
	mu       sync.Mutex
	deadline time.Time
	now      time.Time // fixture authority time; wall time spent parked does not advance it
	done     chan struct{}
	err      error
}

func (c *manualAuthorityClock) Deadline() (time.Time, bool) { return c.deadline, true }
func (c *manualAuthorityClock) Done() <-chan struct{}       { return c.done }
func (c *manualAuthorityClock) Err() error                  { c.mu.Lock(); defer c.mu.Unlock(); return c.err }
func (c *manualAuthorityClock) Value(any) any               { return nil }
func (c *manualAuthorityClock) finish(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
		close(c.done)
	}
}
func (c *manualAuthorityClock) advanceTo(at time.Time) {
	if at.Before(c.deadline) {
		panic("authority timer advanced before its deadline")
	}
	c.mu.Lock()
	c.now = at
	c.mu.Unlock()
	c.finish(context.DeadlineExceeded)
}
func (c *manualAuthorityClock) remaining() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadline.Sub(c.now)
}
func (c *manualAuthorityClock) start(deadline time.Time) (context.Context, context.CancelFunc) {
	c.deadline = deadline
	c.now = deadline.Add(-transportWriteWait)
	c.done = make(chan struct{})
	return c, func() { c.finish(context.Canceled) }
}

// b.gfx: expiration is uncertainty, not evidence of a held gateway. The real
// positive read is parked while the injected original deadline expires.
func TestCursorPendingAdmissionAuthorityExpiry(t *testing.T) {
	slow := newSlowAdmission()
	clock := &manualAuthorityClock{}
	var mailbox *inputMailbox
	c := postBootstrapCursorSessionWithOptions(t, Options{
		configureAdmission:    slow.install,
		configureInputMailbox: func(m *inputMailbox) { mailbox = m },
	}, "off", "", openTranscript, terminalLoop)
	defer slow.unblock()
	slow.admission.mu.Lock()
	slow.admission.authorityContext = clock.start
	slow.admission.mu.Unlock()
	slow.armed.Store(true)
	c.keys(t, "authority-expired-prompt\r")
	slow.expire(t, c, true)
	receipt := slow.currentReceipt(t)
	if deadline, ok := receipt.ctx.Deadline(); !ok || !deadline.Equal(receipt.until) || !deadline.Equal(clock.deadline) {
		t.Fatalf("receipt lost original authority deadline: %v %v", deadline, ok)
	}
	// Dispatch the injected original three-second deadline, not the quick
	// 100 ms timer; no wall-clock wait participates in this ordering.
	clock.advanceTo(receipt.until)
	select {
	case err := <-c.done:
		c.ended, c.endErr = true, err
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "authority check unconfirmed; no replay") {
			t.Fatalf("expired authority result=%v", err)
		}
	case <-time.After(testWaitBudget(5 * time.Second)):
		t.Fatal("expired authority prevented bounded shutdown")
	}
	if counts := mailboxCounts(mailbox); counts != [4]int{} {
		t.Fatalf("expired authority leaked capacity: %v", counts)
	}
	slow.unblock()
	select {
	case <-receipt.done:
	case <-time.After(testWaitBudget(time.Second)):
		t.Fatal("expired worker did not settle")
	}
	for _, r := range c.records(t) {
		if r.Kind == "submission_accepted" || r.Kind == "submission_refused" {
			t.Fatalf("authority expiry fabricated a gateway verdict: %+v", r)
		}
	}
	raw, err := os.ReadFile(c.e.runtime.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("authority-expired-prompt")) || bytes.Contains(c.pane.bytes(), []byte("gateway_refused")) {
		t.Fatal("expired authority fabricated admission or gateway refusal")
	}
}
