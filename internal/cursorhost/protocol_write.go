package cursorhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

type framePhase uint8

const (
	frameInitial framePhase = iota
	frameFinal
	frameIssue
	frameWriting
	frameCompleted
)

var errFrameRetired = errors.New("ACP frame authority retired")

// frameRequestState is immutable after enqueue. Its atomic observations are
// the only request-specific work permitted at the locked write transition.
type frameRequestState struct {
	generation         *atomic.Uint64
	expectedGeneration uint64
	terminal           *atomic.Bool
	relayRetired       *atomic.Bool
}

// frameAuthority linearizes retirement against verification phases and write
// start. Its mutex never spans verification, SQL, callbacks or pipe I/O.
// A started write keeps its own bound; request retirement cannot abort it.
type frameAuthority struct {
	mu           sync.Mutex
	phase        framePhase
	retired      bool
	ctx          context.Context
	cancel       context.CancelFunc
	deadline     time.Time
	writeExpired chan struct{}
}

func newFrameAuthority(deadline time.Time) *frameAuthority {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	return &frameAuthority{ctx: ctx, cancel: cancel, deadline: deadline, writeExpired: make(chan struct{})}
}

func (p *protocol) newFrameAuthority(deadline time.Time) *frameAuthority {
	if p.authorityContext == nil {
		return newFrameAuthority(deadline)
	}
	ctx, cancel := p.authorityContext(deadline)
	return &frameAuthority{ctx: ctx, cancel: cancel, deadline: deadline, writeExpired: make(chan struct{})}
}

func (a *frameAuthority) retire() framePhase {
	a.mu.Lock()
	a.retired = true
	phase := a.phase
	a.mu.Unlock()
	// Let the original deadline report DeadlineExceeded to store callers;
	// retirement before it is cancellation, never a renewed timeout.
	if time.Now().Before(a.deadline) {
		a.cancel()
	}
	return phase
}

func (a *frameAuthority) enter(phase framePhase) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.retired || a.ctx.Err() != nil || !time.Now().Before(a.deadline) {
		return false
	}
	a.phase = phase
	return true
}

func (a *frameAuthority) beginWrite(p *protocol, next outgoingFrame) (*time.Timer, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.retired || p.writeFailed.Load() || !time.Now().Before(next.deadline) {
		return nil, errFrameRetired
	}
	select {
	case <-p.closed:
		return nil, errFrameRetired
	default:
	}
	if state := next.requestState; state != nil && (state.terminal.Load() ||
		state.relayRetired != nil && state.relayRetired.Load() ||
		state.generation.Load() != state.expectedGeneration) {
		return nil, errFrameRetired
	}
	// These bounded observations and the phase change share retirement's
	// mutex. No request clock or other callback can park this transition.
	a.phase = frameWriting
	// Verification may use the composed allowance, but pipe I/O keeps T.
	// This phase bound only shortens the original immutable frame deadline.
	writeUntil := time.Now().Add(transportWriteWait)
	if next.deadline.Before(writeUntil) {
		writeUntil = next.deadline
	}
	timer := time.AfterFunc(time.Until(writeUntil), func() { close(a.writeExpired) })
	return timer, nil
}

type frameResult struct {
	err      error
	prewrite bool
}

// writeFrame owns exactly one attempt. A late worker can only return its
// result; the supervisor alone completes the frame and moves to later work.
func (p *protocol) writeFrame(next outgoingFrame, a *frameAuthority) frameResult {
	initial := next.guard != nil
	phase := frameFinal
	if initial {
		phase = frameInitial
	}
	if !a.enter(phase) || p.writeFailed.Load() || !time.Now().Before(next.deadline) {
		return frameResult{err: errFrameRetired, prewrite: initial}
	}
	if initial {
		if err := next.guard(); err != nil {
			return frameResult{err: err, prewrite: true}
		}
	}
	if !a.enter(frameFinal) {
		return frameResult{err: errFrameRetired, prewrite: initial}
	}
	if next.guard != nil {
		if err := next.guard(); err != nil {
			return frameResult{err: err, prewrite: knownUnwritten(err)}
		}
	}
	if next.issue != nil {
		if !a.enter(frameIssue) {
			return frameResult{err: errFrameRetired}
		}
		if err := next.issue(); err != nil {
			return frameResult{err: err, prewrite: knownUnwritten(err)}
		}
	}
	// Confirmed issue is not permission to outlive generation retirement.
	writeTimer, err := a.beginWrite(p, next)
	if err != nil {
		return frameResult{err: err, prewrite: knownUnwritten(err)}
	}
	defer writeTimer.Stop()
	n, err := p.input.Write(next.raw)
	a.mu.Lock()
	a.phase = frameCompleted
	a.mu.Unlock()
	if err == nil && n != len(next.raw) {
		err = io.ErrShortWrite
	}
	return frameResult{err: err}
}

func (p *protocol) abortWrite() {
	p.writeFailed.Store(true)
	if closer, ok := p.input.(io.Closer); ok {
		_ = closer.Close()
	}
}

// One supervisor serializes frames, including the initial evidence check.
// Retirement need not join parked evidence; it fences that worker's write gate.
func (p *protocol) writeLoop() {
	defer p.failQueued()
	for {
		var next outgoingFrame
		select {
		case <-p.closed:
			return
		case next = <-p.outgoing:
		}
		a := next.authority
		if a == nil {
			a = p.newFrameAuthority(next.deadline)
		}
		if next.guard == nil {
			a.enter(frameFinal)
		}
		result := make(chan frameResult, 1)
		go func() { result <- p.writeFrame(next, a) }()
		timer := time.NewTimer(time.Until(next.deadline))
		var written frameResult
		retirement := a.ctx.Done()
		for {
			select {
			case written = <-result:
			case <-timer.C:
				written = frameResult{err: fmt.Errorf("ACP transport write timed out"), prewrite: a.retire() == frameInitial}
			case <-retirement:
				phase := a.retire()
				if phase >= frameWriting {
					// Retirement cannot undo a started write, including the
					// interval between Write returning and phase publication.
					retirement = nil
					continue
				}
				written = frameResult{err: errFrameRetired, prewrite: phase == frameInitial}
			case <-a.writeExpired:
				written = frameResult{err: fmt.Errorf("ACP transport write timed out")}
			case <-p.closed:
				written = frameResult{err: fmt.Errorf("ACP transport closed"), prewrite: a.retire() == frameInitial}
			}
			break
		}
		timer.Stop()
		a.retire()
		if written.prewrite {
			if next.done != nil {
				next.done(written.err)
			}
			continue
		}
		if written.err != nil {
			p.abortWrite()
			written.err = fmt.Errorf("ACP transport write failed; delivery is uncertain")
		}
		if next.done != nil {
			next.done(written.err)
		}
		select {
		case p.writes <- written.err:
		case <-p.closed:
			return
		}
		if written.err != nil {
			return
		}
	}
}
