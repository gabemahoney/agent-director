package cursorhost

import (
	"fmt"
	"sync"
	"time"

	"github.com/gabemahoney/agent-director/internal/cursorpolicy"
	"github.com/gabemahoney/agent-director/internal/cursortranscript"
)

type terminalInput struct {
	obligation   *inputObligation
	admission    *admissionReceipt
	reservation  *inputReservation
	finalization *inputFinalization
	submission   string
	sessionID    string
	order        uint64
	epoch        uint64
	epochBound   bool
	at           time.Time
	refusal      string
	dropped      uint64
	choiceToken  string
	choiceOption string
	accepted     bool
	held         bool
	repeats      uint64
	repeatOnly   bool
	text         string
	// refusedSHA256 is the digest of a refused text, which put discards.
	refusedSHA256 string
	interrupt     bool
	err           error
}

// Copies of a queued input share one release, including failure cleanup after a
// disposition that already released capacity. Protected by inputMailbox.mu.
type inputReservation struct {
	released bool
	held     bool
	bytes    int
}

// An observation retains this identity across admission, insertion, execution
// and deferred terminal writes. It grants no dispatch or replay authority.
type inputFinalization struct {
	epoch uint64
}

const maxQueuedSubmissions = cursorpolicy.MaxQueuedSubmissions
const maxQueuedBytes = 8 * 1024 * 1024

// The terminal never waits for ordinary work to drain before consuming a
// control. Accepted reservations include work transferred to the session queue.
type inputMailbox struct {
	mu                   sync.Mutex
	wake                 chan struct{}
	controlWake          chan struct{}
	items                []terminalInput
	control              *terminalInput
	next                 uint64
	count, bytes         int
	heldCount, heldBytes int
	rotating             bool
	stopped              bool
	refused              uint64
	epoch                uint64
	onControl            func()
	unfinished           map[*inputFinalization]struct{}
}

func newInputMailbox() *inputMailbox {
	return &inputMailbox{wake: make(chan struct{}, 1), controlWake: make(chan struct{}, 1)}
}

func (m *inputMailbox) put(v terminalInput) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		delete(m.unfinished, v.finalization)
		if v.admission != nil {
			v.admission.cancel()
		}
		return
	}
	m.next++
	v.submission = fmt.Sprint(m.next)
	v.order = m.next
	if !v.epochBound {
		v.epoch = m.epoch
	}
	v.at = time.Now()
	rotation := v.text == "/clear" || v.text == "/new"
	if v.interrupt || v.text == "/exit" || v.err != nil || rotation {
		if rotation && m.rotating {
			// Repeated aliases have a bounded disposition, without advancing
			// held-input authority or replacing the first control's timestamp.
			if m.control != nil {
				m.control.repeats++
			} else {
				v.repeats = 1
				v.repeatOnly = true
				m.control = &v
			}
			select {
			case m.controlWake <- struct{}{}:
			default:
			}
			return
		}
		m.epoch++
		if rotation {
			m.rotating = true
		}
		if m.onControl != nil {
			m.onControl()
		}
		// Repeated interrupts coalesce without moving the first deadline;
		// exit/input loss can only strengthen the pending control.
		if m.control == nil {
			m.control = &v
		} else if v.text == "/exit" || v.err != nil || (rotation && m.control.text != "/exit" && m.control.err == nil) {
			v.at = m.control.at
			m.control = &v
		}
		select {
		case m.controlWake <- struct{}{}:
		default:
		}
		return
	}
	if v.accepted {
		// Captured provisional authority survives publication between admission
		// and insertion. Only unbound producers derive it at insertion.
		if !v.epochBound {
			v.held = m.rotating && v.epoch == m.epoch
		}
		count, size := m.count, m.bytes
		if !m.rotating {
			count += m.heldCount
			size += m.heldBytes
		}
		if v.held {
			count, size = m.heldCount, m.heldBytes
		}
		if count >= maxQueuedSubmissions || len(v.text) > maxFrameBytes/2 || size+len(v.text) > maxQueuedBytes {
			if v.admission != nil {
				v.admission.cancel()
				v.admission = nil
			}
			v.accepted = false
			v.refusal = "capacity"
			delete(m.unfinished, v.finalization)
		} else {
			if v.finalization == nil {
				v.finalization = m.observeLocked(v.epoch)
			}
			v.reservation = &inputReservation{held: v.held, bytes: len(v.text)}
			if v.held {
				m.heldCount++
				m.heldBytes += len(v.text)
			} else {
				m.count++
				m.bytes += len(v.text)
			}
		}
	}
	if !v.accepted && v.choiceToken == "" && v.text != "" && v.text != "/new" && v.text != "/clear" {
		if v.refusal == "" {
			v.refusal = "starting, held, stale or cancellation"
		}
		v.refusedSHA256 = cursortranscript.TextSHA256(v.text)
		v.text = ""
	}
	// Refusals and menu keys are bounded too. Accepted reservations are never
	// replaced. Overflow is an explicit aggregated refusal, never future work.
	if !v.accepted && len(m.items) >= 2*maxQueuedSubmissions {
		m.refused++
	} else {
		m.items = append(m.items, v)
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Provisional input can be promoted after newer ordinary input was admitted.
// Its original observation order still precedes that later input.
func insertSubmission(queue []terminalInput, v terminalInput) []terminalInput {
	i := len(queue)
	for i > 0 && queue[i-1].order > v.order {
		i--
	}
	queue = append(queue, terminalInput{})
	copy(queue[i+1:], queue[i:])
	queue[i] = v
	return queue
}

func (m *inputMailbox) promote(v terminalInput) (terminalInput, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped || m.epoch != v.epoch {
		return v, false
	}
	m.heldCount--
	m.heldBytes -= len(v.text)
	m.count++
	m.bytes += len(v.text)
	if v.reservation != nil {
		v.reservation.held = false
	}
	v.held = false
	return v, true
}

func (m *inputMailbox) takeControl() *terminalInput {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := m.control
	m.control = nil
	return v
}

func (m *inputMailbox) take() (terminalInput, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.items) == 0 {
		if m.refused == 0 {
			return terminalInput{}, false
		}
		v := terminalInput{refusal: "input capacity", dropped: m.refused}
		m.refused = 0
		return v, true
	}
	v := m.items[0]
	m.items[0] = terminalInput{}
	m.items = m.items[1:]
	return v, true
}

func (m *inputMailbox) release(v terminalInput) {
	m.mu.Lock()
	defer m.mu.Unlock()
	held, size := v.held, len(v.text)
	if v.reservation != nil {
		if v.reservation.released {
			return
		}
		v.reservation.released = true
		held, size = v.reservation.held, v.reservation.bytes
	}
	if held {
		m.heldCount--
		m.heldBytes -= size
	} else {
		m.count--
		m.bytes -= size
	}
}

func (m *inputMailbox) stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped, m.rotating = true, false
}

// Publication is the only transition that admits provisional reservations.
func (m *inputMailbox) publish(epoch uint64, action func()) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.epoch != epoch {
		return false
	}
	m.rotating = false
	action()
	return true
}

func (m *inputMailbox) current(epoch uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.epoch == epoch
}

func (m *inputMailbox) epochValue() uint64 { m.mu.Lock(); defer m.mu.Unlock(); return m.epoch }

// observeLocked retains ownership before an admission check can await or an
// accepted observation can leave the input callback. A known refusal removes
// it; unresolved admission is conservatively included in the finite allowance.
func (m *inputMailbox) observeLocked(epoch uint64) *inputFinalization {
	if m.unfinished == nil {
		m.unfinished = make(map[*inputFinalization]struct{})
	}
	v := &inputFinalization{epoch: epoch}
	m.unfinished[v] = struct{}{}
	return v
}

func (m *inputMailbox) finalized(v *inputFinalization) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.unfinished, v)
}

// retiredCount snapshots live observation identities, including handoffs and
// captured or flushing terminal dispositions. Only confirmed terminal writes
// (or known refusals) remove ownership; queue location never decides it.
func (m *inputMailbox) retiredCount(epoch uint64) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for v := range m.unfinished {
		if v.epoch < epoch {
			n++
		}
	}
	// Rotation may temporarily own both old and provisional reservations. The
	// cancellation allowance still has one mailbox-capacity-plus-active cap.
	return min(n, maxQueuedSubmissions+1)
}

func (m *inputMailbox) ifCurrent(epoch uint64, action func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.epoch == epoch {
		action()
	}
}
