package cursorhost

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// promptAdmission reserves one idle turn at Enter consumption. During a waiting
// report, consumption verifies the actual commit rather than waiting for the
// report to finish and turning earlier pending/busy input into a future turn.
const admissionCheckWait = 100 * time.Millisecond

type promptAdmission struct {
	mu         sync.Mutex
	ready      atomic.Bool
	check      waitingProbe
	claimed    bool
	queued     bool
	validate   func(context.Context, time.Time) (bool, error)
	generation uint64
	inflight   map[*admissionReceipt]struct{}

	// Per-session test observers; nil preserves the production check and timer.
	afterCheck       func(bool)
	beforeCheck      func()
	afterQuickExpiry func()
	clock            func() time.Time
	checkTimer       func(time.Duration) (<-chan time.Time, func())
	// authorityContext replaces only the deadline clock in per-session tests.
	// Production uses context.WithDeadline with the original absolute deadline.
	authorityContext func(time.Time) (context.Context, context.CancelFunc)
}

type admissionVerdict struct {
	eligible  bool
	err       error
	quickOnly bool
}

type waitingProbe func(time.Time) admissionVerdict

// A receipt belongs only to the input that observed this check. Its original
// deadline and cancellation survive the terminal-to-controller handoff.
type admissionReceipt struct {
	observed time.Time
	ctx      context.Context
	cancel   context.CancelFunc
	until    time.Time
	done     chan struct{}
	verdict  admissionVerdict
	late     bool // guarded by promptAdmission.mu until the verdict is published
}

func (r *admissionReceipt) wait() (bool, error) {
	select {
	case <-r.done:
		return r.verdict.eligible, r.verdict.err
	default:
	}
	select {
	case <-r.done:
		return r.verdict.eligible, r.verdict.err
	case <-r.ctx.Done():
		// A completed check can cancel its timer concurrently with this select.
		select {
		case <-r.done:
			return r.verdict.eligible, r.verdict.err
		default:
			return false, r.ctx.Err()
		}
	}
}

type admissionObservation struct {
	accepted bool
	receipt  *admissionReceipt
	refusal  string
}

func (a *promptAdmission) take() admissionObservation {
	observed := a.now()
	a.mu.Lock()
	var check func(*admissionReceipt) admissionVerdict
	handoff := false
	if a.queued && a.ready.Load() {
		validate := a.validate
		if validate == nil {
			a.mu.Unlock()
			return admissionObservation{accepted: true}
		}
		check = func(r *admissionReceipt) admissionVerdict {
			ok, err := validate(r.ctx, r.until)
			return admissionVerdict{eligible: ok, err: err}
		}
	} else if a.ready.CompareAndSwap(true, false) {
		a.mu.Unlock()
		return admissionObservation{accepted: true}
	} else {
		if a.check == nil || a.claimed {
			a.mu.Unlock()
			return admissionObservation{}
		}
		probe := a.check
		check = func(r *admissionReceipt) admissionVerdict {
			if err := r.ctx.Err(); err != nil {
				return admissionVerdict{err: err}
			}
			return probe(r.observed)
		}
		handoff = true
	}
	// Even an uncooperative native check cannot grow an unbounded population
	// of goroutines. Mailbox entry/byte limits independently bound queued text.
	if len(a.inflight) >= maxQueuedSubmissions {
		a.mu.Unlock()
		return admissionObservation{refusal: "capacity"}
	}
	if a.inflight == nil {
		a.inflight = make(map[*admissionReceipt]struct{})
	}
	until := time.Now().Add(transportWriteWait)
	newContext := a.authorityContext
	if newContext == nil {
		newContext = func(deadline time.Time) (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), deadline)
		}
	}
	ctx, cancel := newContext(until)
	r := &admissionReceipt{ctx: ctx, cancel: cancel, until: until, observed: observed, done: make(chan struct{})}
	a.inflight[r] = struct{}{}
	generation := a.generation
	if handoff {
		a.claimed = true
	}
	a.mu.Unlock()
	return a.verify(r, check, handoff, generation)
}

// The terminal waits only for a quick result. Expiry transfers the same check
// to its input's receipt; it is uncertainty, never evidence of a dialog hold.
func (a *promptAdmission) verify(r *admissionReceipt, check func(*admissionReceipt) admissionVerdict, handoff bool, generation uint64) admissionObservation {
	go func() {
		defer r.cancel()
		if a.beforeCheck != nil {
			a.beforeCheck()
		}
		verdict := admissionVerdict{err: r.ctx.Err()}
		if verdict.err == nil {
			verdict = check(r)
		}
		if a.afterCheck != nil {
			a.afterCheck(verdict.eligible)
		}
		if e := r.ctx.Err(); e != nil {
			verdict.eligible, verdict.err = false, e
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		// Same-state waiting reports have no per-report write timestamp. Keep
		// their old quick-window rule; only dated state changes can settle late.
		if verdict.quickOnly && r.late {
			verdict.eligible = false
		}
		delete(a.inflight, r)
		if handoff && (!verdict.eligible || verdict.err != nil) && a.generation == generation {
			a.claimed = false
		}
		r.verdict = verdict
		close(r.done)
	}()
	var expiry <-chan time.Time
	var stop func()
	if a.checkTimer != nil {
		expiry, stop = a.checkTimer(admissionCheckWait)
	} else {
		timer := time.NewTimer(admissionCheckWait)
		expiry, stop = timer.C, func() { timer.Stop() }
	}
	defer stop()
	expired := false
	select {
	case <-r.done:
		if r.verdict.err == nil {
			return admissionObservation{accepted: r.verdict.eligible}
		}
	case <-expiry:
		expired = true
		if a.afterQuickExpiry != nil {
			a.afterQuickExpiry()
		}
	case <-r.ctx.Done():
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	select {
	case <-r.done:
		if r.verdict.err == nil {
			// A same-state probe cannot overrule a selected expiry, even
			// if it published while the terminal was waiting for this lock.
			if expired && r.verdict.quickOnly {
				if handoff && a.generation == generation {
					a.claimed = false
				}
				return admissionObservation{}
			}
			return admissionObservation{accepted: r.verdict.eligible}
		}
	default:
		r.late = true
	}
	return admissionObservation{accepted: true, receipt: r}
}

func (a *promptAdmission) now() time.Time {
	if a.clock != nil {
		return a.clock()
	}
	return time.Now()
}

func (a *promptAdmission) waiting(check waitingProbe) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ready.Store(false)
	a.generation++
	a.check = check
	a.claimed = false
}

func (a *promptAdmission) confirm() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.check = nil
	a.generation++
	a.ready.Store(!a.claimed)
}

func (a *promptAdmission) disable() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ready.Store(false)
	a.check = nil
	a.generation++
	for r := range a.inflight {
		r.cancel()
	}
}

// enableQueue retains the consumption-time startup reservation, then allows
// complete follow-ups while a turn is running. Capacity belongs to inputMailbox.
func (a *promptAdmission) enableQueue() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.queued = true
	a.check = nil
	a.generation++
	a.ready.Store(true)
}
