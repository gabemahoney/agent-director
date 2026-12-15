package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// SendKeysStore is the narrow store surface SendKeys needs (SRD Appendix
// F.3): the row read; the relay guard's read of every permission request of
// the row (b.146 rule 7); the adoption write of SR-3.6 (a lost create reply's
// server and pane identity, applied only if the row still has the snapshot
// SendKeys examined); hook_gone_at, which a writing verb records on a request
// it finds fallen back (b.146 rule 8); a pane answer's three writes (its
// intent, sent, and the release of its intent; b.146 rule 8); and this
// store's id, which every label the lookup accepts ends with (SR-3.4; WD
// 2026-09-29 STORE). *store.Store satisfies it.
type SendKeysStore interface {
	// GetSpawn reads the row; an unknown id is ErrSpawnNotFound.
	GetSpawn(instanceID string) (Spawn, error)
	// GetSpawnWithin bounds the submission check's connection and lock waits.
	GetSpawnWithin(instanceID string, maxWait time.Duration) (Spawn, error)
	// PermissionRequestsForSpawn reads every permission request of the row.
	PermissionRequestsForSpawn(instanceID string) ([]PermissionRow, error)
	// AdoptIdentityIfUnchanged records a found launch identity when the
	// row is still as examined (SR-3.6).
	AdoptIdentityIfUnchanged(instanceID string, examined RowSnapshot, id LaunchIdentity) (CondResult, error)
	// RecordHookGone records hook_gone_at on the requests with requestIDs
	// that have none yet and returns each one's stored value.
	RecordHookGone(at time.Time, maxWait time.Duration, requestIDs ...int64) (map[int64]time.Time, error)
	// RecordPaneIntent runs check inside one write transaction, then records
	// a pane answer's intent on the request, stamped with now read inside
	// that transaction, and returns the intent as recorded
	// (store.RecordPaneIntent).
	RecordPaneIntent(instanceID, requestToken, as string, sender ProcessIdentity, now func() time.Time, maxWait time.Duration, check PaneCheck) (PaneIntent, bool, error)
	// RecordPaneSent records sent on the request still carrying intent
	// (store.RecordPaneSent).
	RecordPaneSent(instanceID, requestToken string, intent PaneIntent, maxWait time.Duration) (bool, error)
	// ReleasePaneIntent ends intent's claim on the request
	// (store.ReleasePaneIntent).
	ReleasePaneIntent(instanceID, requestToken string, intent PaneIntent, maxWait time.Duration) (bool, error)
	// StoreID returns this store's store_meta.store_id.
	StoreID() string
}

// SendKeysTmux is the narrow tmux surface SendKeys needs (Appendix F.3): the
// lookup, the pane listing, the keys sent to one pane by its pane id (a
// text, or one named key) and the capture of that pane, which
// expect_pane_sha256 is compared with. TmuxClient, *tmux.Client and
// tmuxfix.Recorder satisfy it. Every method takes the row's socket (SR-3.3)
// and reports a failure as *TmuxCallError.
type SendKeysTmux interface {
	TmuxLookup
	// ListPanes lists every pane of the server at socket.
	ListPanes(socket string) ([]TmuxPane, error)
	// SendKeysPane types text literally into the pane paneID on socket and
	// then, only if that succeeded and pressEnter is set, sends Enter; the
	// failed call is named on the *TmuxCallError (text send or Enter send).
	SendKeysPane(socket, paneID, text string, pressEnter bool) error
	// SendKeyPane sends one key by its tmux key name to the pane paneID on
	// socket. The CSI-u Enter encoding ("\x1b[13u") is sent literally instead.
	SendKeyPane(socket, paneID, key string) error
	// CapturePaneID returns the last nLines rows of the pane paneID on
	// socket, counted up from the last row with content as
	// [TmuxClient].CapturePaneID says; ansi keeps the escape sequences
	// (tmux's -e flag).
	CapturePaneID(socket, paneID string, nLines int, ansi bool) (string, error)
}

// The production types satisfy SendKeys' interfaces.
var (
	_ SendKeysStore = (*store.Store)(nil)
	_ SendKeysTmux  = TmuxClient(nil)
)

// SendKeysParams is the typed parameter shape for the send-keys verb.
// JSON tags use snake_case so MCP clients can decode into the struct
// directly via the dispatcher's decodeParams helper.
//
// A call is plain (no RequestToken) or a pane answer (RequestToken set; b.146
// rule 8, decision 7 A). A pane answer needs As, Key and ExpectPaneSHA256,
// takes no Text, and sends exactly one key with no Enter after it.
type SendKeysParams struct {
	// DeliveryRequestID, for an agent busy send does not cover, owns one
	// native ordinary text attempt for this launch. Retry the same ID and
	// normalized text to observe it without replay. Use a new ID for an
	// intentional identical turn. Omitted IDs conservatively reuse the most
	// recent confirmed attempt with identical normalized text. Fallback pane
	// input has no native request deduplication guarantee. For a Covered
	// Agent it is a confirmed send's Message ID, any nonempty UTF-8 string,
	// needing CallerUUID; omitted, AD makes one (SR-1.3).
	DeliveryRequestID string `json:"delivery_request_id"`
	// InstanceID identifies the Spawn whose pane will receive the keys.
	InstanceID string `json:"instance_id"`
	// IfRowVersion refuses the call unless the row still has this version.
	// Nil leaves the call unguarded; zero is a supplied version.
	IfRowVersion *int64 `json:"if_row_version,omitempty"`
	// Text is the string to deliver to the agent's own pane on a plain call.
	// CR bytes (0x0D) are stripped before delivery; LF bytes (0x0A) are
	// preserved as input newlines. A single Enter is appended to submit the
	// composed buffer unless NoEnter. Empty text types nothing, so the call
	// sends Enter only: it submits what is already typed, such as a text a
	// failed send-keys left unsubmitted. Exclusive with Key; must be empty on
	// a pane answer.
	Text string `json:"text"`
	// AllowPending also allows a pending row: a launch (spawn, reuse or
	// resume) whose agent has not reported in yet. Keys are delivered only to
	// a session started by the row's current launch. ended and missing rows
	// are still rejected (SR-18.14).
	AllowPending bool `json:"allow_pending"`
	// NoEnter types Text with no Enter after it (plain calls; a pane answer
	// never presses Enter).
	NoEnter bool `json:"no_enter"`
	// Key is one key to send instead of a text, never followed by Enter: a
	// named key (Escape, Enter, Up, Down, Tab), sent by name, or a single
	// character, typed literally. Required on a pane answer.
	Key string `json:"key"`
	// ExpectPaneSHA256 is the pane_sha256 read-pane returned for the pane the
	// caller looked at: before typing, send-keys captures the pane with the
	// same NLines (ANSI stripped, as read-pane by default), and refuses with
	// ErrPaneChanged, sending nothing, when its SHA-256 differs. Required on a
	// pane answer, optional on a plain call.
	ExpectPaneSHA256 string `json:"expect_pane_sha256"`
	// NLines is the number of trailing pane lines ExpectPaneSHA256 is over:
	// read-pane's n_lines. 0 falls back to DefaultReadPaneLines (25).
	NLines int `json:"n_lines"`
	// RequestToken makes the call a pane answer to that permission request of
	// the Spawn (b.146 rule 8): accepted only once the request has fallen
	// back, while no relay hook of the Spawn may still answer and no other
	// pane answer on it is still being sent.
	RequestToken string `json:"request_token"`
	// As is a pane answer's claimed verdict, allow or deny, recorded as the
	// request's decision once its key is sent. Public send-keys stores the
	// claim without screen verification or proof. Before answering ACP, Cursor
	// additionally requires it to match the selected offered option verdict.
	As string `json:"as"`
	// SendMode (wait_turn or steer_turn), ConfirmedDelivery, CallerUUID (a
	// hyphenated hexadecimal UUID) and Force are busy send's options
	// (SR-1.3, SR-1.4, SR-4.1). nil is omitted; any supplied value, false and
	// wait_turn included, names the option. They apply only to a Covered
	// Agent: when the row's current Launch is recorded not_covered, a call
	// naming any of them is refused with ErrCantSend, reason
	// agent_not_covered (SR-9.2).
	SendMode *string `json:"send_mode,omitempty"`
	// ConfirmedDelivery overrides confirmation for a covered send; nil uses the
	// Agent Default.
	ConfirmedDelivery *bool `json:"confirmed_delivery,omitempty"`
	// CallerUUID is a confirmed covered send's hyphenated hexadecimal Caller
	// UUID.
	CallerUUID *string `json:"caller_uuid,omitempty"`
	// Force requests a force attempt beside the accepted covered Message when
	// true.
	Force *bool `json:"force,omitempty"`
	// RawKeysSupplied names the raw-key parameters (no_enter, key,
	// expect_pane_sha256, n_lines, request_token, as) a surface saw supplied,
	// zero values included, since a Covered Agent's send refuses each one's
	// presence (SR-1.5). The CLI and MCP fill it; a Go caller may leave it nil,
	// and a field set to its zero value then counts as not supplied.
	RawKeysSupplied []string `json:"-"`
	// DeliveryRequestIDSupplied is whether a surface saw delivery_request_id
	// supplied, empty or (over MCP) null included: a Covered Agent's send
	// refuses a supplied empty Message ID and makes one only when it is
	// omitted (SR-1.3). The CLI and MCP fill it; for a Go caller an empty
	// DeliveryRequestID is omitted.
	DeliveryRequestIDSupplied bool `json:"-"`
	// MalformedUTF8 names the string parameters (text, delivery_request_id)
	// whose supplied value was not valid UTF-8, or held an unpaired UTF-16
	// surrogate escape, before a surface's decoding replaced it with U+FFFD.
	// A Covered Agent's send refuses them, never storing the replaced text
	// (SR-1.2, SR-1.5); other agents keep the decoded value, as today. MCP
	// fills it; CLI arguments reach Text unchanged.
	MalformedUTF8 []string `json:"-"`
}

// busySendOptions lists the busy-send options p names, for busySendGate's
// refusal; "" when it names none.
func (p SendKeysParams) busySendOptions() string {
	var named []string
	if p.SendMode != nil {
		named = append(named, "send_mode")
	}
	if p.ConfirmedDelivery != nil {
		named = append(named, "confirmed_delivery")
	}
	if p.CallerUUID != nil {
		named = append(named, "caller_uuid")
	}
	if p.Force != nil {
		named = append(named, "force")
	}
	return strings.Join(named, ", ")
}

// SendKeysResult carries, for an agent busy send does not cover, native proof
// for a supported ordinary request; other pane operations return an empty
// object and make no exact-proof claim. A Covered Agent's accepted send
// returns its Message's current Result (Delivery, SR-5.1) instead.
type SendKeysResult struct {
	// CallerUUID and Class repeat a Covered Agent's Result (Delivery) for Go
	// callers: its Caller UUID ("" when unconfirmed) and class. Both are ""
	// for every other send, so its JSON is unchanged.
	CallerUUID string `json:"caller_uuid,omitempty"`
	// Class repeats a covered Message's Result class; empty for every other
	// send.
	Class string `json:"class,omitempty"`
	// RequestID identifies the confirmed native request, or a covered
	// Message's confirmed Message ID.
	RequestID string `json:"request_id,omitempty"`
	// Outcome is submitted when exact native proof confirms the request; a
	// covered Message's compatibility outcome (SR-5.3).
	Outcome string `json:"outcome,omitempty"`
	// SessionID is the native session named by the confirming record.
	SessionID string `json:"session_id,omitempty"`
	// RecordID is the provider's confirming record ID, when available.
	RecordID string `json:"record_id,omitempty"`
	// RecordSHA256 hashes the exact retained bytes of the confirming record.
	RecordSHA256 string `json:"record_sha256,omitempty"`
	// Delivery is a Covered Agent's accepted send's current Result, the same
	// Result get-delivery reads for its pair; nil for every other send. When
	// set, the JSON result is Delivery's fields, and the fields above repeat
	// its caller_uuid, class, request_id, outcome, session_id, record_id and
	// record_sha256 for Go callers.
	Delivery *DeliveryResult `json:"-"`
	// Force is the force_result of an accepted send with force true, its own
	// attempt beside the Message's Result (SR-4.1); nil otherwise. When set,
	// the JSON result adds it to Delivery's fields as force_result.
	Force *ForceResult `json:"-"`
}

// coveredSendJSON is a Covered Agent's send result as JSON: the Message's
// Result's fields, with force_result beside them for a send with force.
type coveredSendJSON struct {
	DeliveryResult
	ForceResult *ForceResult `json:"force_result,omitempty"`
}

// MarshalJSON writes Delivery, with Force as force_result, when it is set,
// and the fields above otherwise, so an uncovered send's result is unchanged.
func (r SendKeysResult) MarshalJSON() ([]byte, error) {
	if r.Delivery != nil {
		return json.Marshal(coveredSendJSON{DeliveryResult: *r.Delivery, ForceResult: r.Force})
	}
	type plain SendKeysResult
	return json.Marshal(plain(r))
}

// UnmarshalJSON reads either form MarshalJSON writes: an object with a class
// is a Covered Agent's Result, with its force_result when it has one.
func (r *SendKeysResult) UnmarshalJSON(data []byte) error {
	type plain SendKeysResult
	var out plain
	if err := json.Unmarshal(data, &out); err != nil {
		return err
	}
	var probe struct {
		Class *string `json:"class"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	if probe.Class != nil {
		var covered coveredSendJSON
		if err := json.Unmarshal(data, &covered); err != nil {
			return err
		}
		out.Delivery, out.Force = &covered.DeliveryResult, covered.ForceResult
	}
	*r = SendKeysResult(out)
	return nil
}

// SendKeysEnv is what SendKeys judges and records the relay with besides its
// store and tmux surface (b.146 rules 7, 8 and 14). The Client builds it from
// its own readers, clock and configuration.
type SendKeysEnv struct {
	// Context bounds native admission, persistence and dispatch. Nil has no caller deadline.
	Context context.Context
	// Input supplies native readiness, terminal facts, and the durable launch
	// journal. Nil uses the platform implementation.
	Input InputDeliveryBackend
	// Relay judges the Spawn's relay hooks and a pane answer's sender: its
	// start-time reader (which also judges the lookup's server and an adopted
	// pane, SR-3.3, SR-3.6), its own pid namespace, its clock and the relay
	// window.
	Relay RelayView
	// Self reads this process's identity, which a pane answer records as its
	// sender; nil records none.
	Self func() ProcessIdentity
	// IntentHold is how long a pane answer's intent whose sender cannot be
	// checked counts as in progress (paneIntentHold).
	IntentHold time.Duration
	// Sleep pauses between native readiness, drain and submission checks,
	// pending or fresh waiting Claude fallback's readiness and settle,
	// pending fallback and waiting ordinary Codex hook checks, fresh Claude turn-start
	// checks, Cursor gateway verdict reads, and paced Claude typing's pieces
	// and Enter. An injected Sleep ignores Context, so Claude readiness and
	// fallback submission observation check Context after each pause, and
	// paced typing before each later piece and the Enter. Nil waits on a timer
	// that Context's end cuts short, or uses time.Sleep without Context.
	Sleep func(time.Duration)
}

// self is e.Self's identity, or the zero identity when it is nil.
func (e SendKeysEnv) self() ProcessIdentity {
	if e.Self == nil {
		return ProcessIdentity{}
	}
	return e.Self()
}

// send-keys guard-evaluation outcomes, carried on the ad.send_keys.called
// trail event so a send on a relayed Spawn is distinguishable from ordinary
// sends and from guard refusals (SR-5.2). The values are:
//
//   - guardNotApplicable — the relay guard did not apply (relay_mode != on);
//     this is the ordinary send path.
//   - guardHeld — relay_mode=on and b.146 rule 7 refused the send
//     (ErrSendKeysWhileRelayed, ErrRelayFallenBack, ErrDialogMaybeOpen,
//     ErrPaneAnswerInProgress, or a pane answer's request not open:
//     ErrAlreadyDecided, ErrNoOpenPermissionRequest).
//   - guardReleased — relay_mode=on and rule 7 let the send through: no
//     relay hook of the Spawn may still answer, and no open request has
//     fallen back and every request is proven gone or the call carries
//     expect_pane_sha256 (plain), or the named request has fallen back (pane
//     answer).
//   - guardError — relay_mode=on but the read the guard needs failed, so it
//     could not be evaluated. The send fails with the underlying store error.
const (
	guardNotApplicable = "not-applicable"
	guardHeld          = "held"
	guardReleased      = "released"
	guardError         = "error"
)

// sendKeysGuard is the internal result of evaluating the relay guard: the
// guard-evaluation outcome string (guardNotApplicable, guardHeld,
// guardReleased or guardError) and, when held, the refusal.
type sendKeysGuard struct {
	eval    string
	refusal error
}

// SendKeys is the verb-handler entry point for `agent-director send-keys`
// (SRD SR-7.1, SR-7.2, SR-7.3, SR-3.6, SR-3.7, SR-13.2, SR-22.7, SR-22.8;
// b.146 rules 7 and 8). It types into the agent's own pane of the row's
// current launch, by pane id.
//
// The busy-send options' shapes (send_mode, caller_uuid) are checked first: a
// refusal is ErrInvalidFlags with nothing read, sent or written. The row is
// then read, and its current Launch's recorded coverage (Spawn.BusySend)
// decides the call before any other guard. A Covered Agent's call goes only
// through busy-send admission (sendCovered): no state, relay, native or pane
// path below runs for it. For a Launch recorded not_covered, today's shape
// (planSendKeys) is checked next, then a call naming SendMode,
// ConfirmedDelivery, CallerUUID or Force is ErrCantSend, reason
// agent_not_covered (CantSendDetails), with nothing stored, sent or typed
// (SR-9.2); a call naming none of them goes on as below. What a call sends:
//
//   - Plain, text: `\r` (CR, 0x0D) bytes are STRIPPED (CR would submit the
//     buffer mid-message); `\n` (LF, 0x0A) bytes are PRESERVED (Claude's
//     input treats LF as a newline in the input box). Unpaced text is typed
//     literally in one call up to typedTextSingleCallBytes (16000 bytes),
//     or as one guarded bracketed paste above that bound. Claude text over
//     512 bytes uses paced typing on Linux up to 32 KiB and on macOS as below.
//     Linux Claude text over 32 KiB keeps the guarded paste, which Claude
//     2.1.332+ wraps as pasted content. A single Enter follows only successful
//     text transport, unless no_enter.
//     Claude's Enter after nonempty literal text is CSI-u (ESC[13u), so a
//     coalesced terminal read still separates the key from the text. Empty
//     input, paste and native delivery retain their existing Enter encoding.
//     Bracketed framing applies only if the application enabled it. Empty text
//     types nothing, so the call is an Enter-only send, on a pending row too
//     with AllowPending: it submits a line already typed, such as a text a
//     failed send-keys left unsubmitted, and on an empty Claude Code input it
//     submits nothing.
//   - Plain, key: that one key alone (a named key by name, or one character
//     typed literally), no Enter.
//   - A pane answer (request_token; b.146 rule 8): exactly one key, never
//     followed by Enter. See below.
//
// Where the launch supports it, ordinary nonempty text with Enter and no
// pane hash uses native delivery:
// a fresh version-supported readiness gate, UTF-8 writes of at most 512 bytes,
// two empty terminal-queue samples 40 ms apart between writes, exactly one
// Enter, and an exact launch-bound post-watermark transcript user record.
// Hooks and empty queues never prove submission. Durable per-launch ownership
// blocks automatic replay after partial delivery, missing proof or a crash.
// delivery_request_id makes retries observation-only and allows deliberate
// identical native turns with fresh ids. Supported native composers reject unsafe
// framing before input. Ordinary unsupported Codex input uses a literal paste
// then one Enter, refusing unsafe controls and a final dollar token before any
// input. Every ordinary Codex fallback adapter must implement
// GuardedPasteKeysTmux, with or without an input journal. Other fallback input
// uses pane transport, with the Claude startup checks below. Fallback claims
// neither exact transcript proof nor native request deduplication.
//
// Claude fallback readiness applies to ordinary text on a pending row and
// plain nonempty text, with or without Enter, on a fresh waiting row: a row
// with a current launch token and zero recorded TurnStarts. A key, pane answer
// or pane hash is outside this fresh-input scope. Readiness requires a raw
// terminal, the same launch waiting after SessionStart, and the settle counted
// from when this call first observes waiting. Each still-fresh text call
// settles again, including no_enter. It requires a [PaneTerminalTmux] adapter;
// a missing capability or failed readiness returns [ErrSubmissionUnconfirmed]
// with outcome not_started before typing. The wait revalidates the launch,
// waiting state, pane ownership and relay/dialog guards; fresh rows also
// retain the original session and turn count. Input admission follows.
// Claude pending admission still accepts only the launch's initial SessionStart
// report-in as a row change, a resumed launch's keeping or rotating its
// session id. Validation, state, relay, tmux, admission and cleanup errors
// retain their existing classifications; attempted input is
// never relabeled not_started. See [fresh Claude input] for timing and recovery.
//
// A Claude row's plain text that does not take native delivery and is longer
// than inputdelivery.ChunkBytes is typed in paced pieces on Linux up to
// pacedTextMaxBytes and on macOS (where longer text is refused). This follows
// input admission and recordManualInput: with an input session, the full input
// admission check runs before the first piece; before each later piece and the
// Enter the row and relay guard (pacedRefusal) and, with an input session,
// input authority (the launch, session, and pane and process identity, not the
// row version or state) are rechecked; and the call's context and deadline are
// checked before each later piece and the Enter (typePaced, pacedRefusal;
// b.vr5). On macOS, text longer than pacedTextMaxBytes is refused not_started
// before any input or durable input record; Linux keeps guarded paste above it.
// Pending Codex and Claude fallback input with Enter, and ordinary fallback
// text plus Enter to a Codex row first read waiting, get bounded hook
// observation. Codex accepts an owned turn-start counter increase or observed
// working, ask_user or check_permission on the same launch, with a known
// session unchanged; first session binding is allowed. The counter baseline
// is the admitted row before input. Waiting Codex no_enter, key, pane-hash,
// Enter-only and answer operations retain their transport-only result.
// Fresh waiting Claude text plus Enter requires an owned turn-start counter
// increase on the same launch and session, even if Stop has returned the row
// to waiting; missing proof returns legacy [ErrSubmissionUnconfirmed] details.
// Fresh no_enter text has readiness but no submission observation. A separate
// key Enter has neither this readiness nor proof: its result is transport-only.
// An unresolved native attempt blocks fallback resends. Manual operations
// serialize with ordinary delivery. State, relay, dialog and ordinary-Codex
// error guards precede the unusable-name check, native setup and reconciliation.
//
// On a Cursor row a plain text with Enter, an Enter-only send included, then
// reads its gateway's verdict on that Enter from the row's protected gateway
// transcript (jsonl_path), from its end just before typing, for up to 2 s
// (b.bqd): the row's launch refusing the call's text is ErrSubmissionUnconfirmed
// with outcome gateway_refused. That is a submission_refused or
// held_input_refused with a text_sha256, the text's unless the send is
// Enter-only, and no consumed_at earlier than the call's clock read just before
// typing; a refusal without text_sha256 is never claimed. The text accepted or
// held, an Enter taken as a gateway control, no verdict on the text within
// 2 s, a transcript that cannot be read and a launch change keep success,
// which means keys sent, not a prompt admitted.
//
// State precondition: the row requires a live interactive state (waiting,
// working, ask_user or check_permission). A finished row (ended or missing)
// is refused with ErrSpawnNotInteractive, with or without AllowPending, and
// with no tmux call; so is a pending row (a launch whose agent has not
// reported in yet) without AllowPending. With AllowPending, a pending row
// whose launch start or launch token is absent or unreadable is refused with
// ErrSpawnNotInteractive before any tmux call: without them no session can be
// shown to belong to the current launch (SR-7.1, SR-22.8). Otherwise the keys
// are sent only when the lookup finds the current launch's session by its
// label and launch token and the agent's pane is found; a leftover found for
// a pending row is refused with ErrSpawnNotInteractive (Leftover, below). A
// row that turns live between the read and the send still gets the keys in
// the same pane, subject to the pending-Claude ordinary-input gate above;
// without expect_pane_sha256 agent-director does not guarantee that the prompt
// the caller saw is still showing (SR-22.7).
//
// Relay guard (b.146 rule 7; evaluateRelayGuard): on a row with relay_mode
// on, in any live state, the row's permission requests are read by the
// check-before-read rule (each relay hook judged by pid, start time and pid
// namespace, rule 14), and the call is refused, with no tmux call, in this
// order:
//
//  1. Any relay hook of the row may still answer its request (its process
//     runs; or, when it cannot be checked, its request is open and before
//     its confirm_by): ErrSendKeysWhileRelayed, plain or pane answer, naming
//     that request.
//  2. Plain, any open request has fallen back (pane_answer none or intent):
//     ErrRelayFallenBack with err_details (RelayFallenBackDetails), naming
//     the oldest. Only a call that names the request it answers can type on
//     such a row.
//     Rules 1 and 2 skip Cursor requests proven gone at their turn's end.
//     Token-specific answer eligibility (rule 4) still applies.
//  3. Plain without expect_pane_sha256, any request of the row is not proven
//     gone (b.146 step 2c: no main-agent Stop, idle-prompt Notification or
//     (Codex) Interrupt after it for a request with no agent_id, no
//     SubagentStop of its subagent after it for a request with one (Claude;
//     b.wbs), and no end of the row's agent recorded), however
//     agent-director's own records say it closed: ErrDialogMaybeOpen with
//     err_details (DialogMaybeOpenDetails), naming the oldest. A Cursor
//     request of an earlier launch of the row does not hold
//     (store.PermissionRow.HoldsDialog). A plain call with
//     expect_pane_sha256 is not held by this rule: its hash check below
//     decides it (it means a person or LLM judged that exact screen). A row
//     with no permission request is never held.
//  4. A pane answer whose request is no request of the row:
//     ErrNoOpenPermissionRequest; one not fallen back (acked, closed with its
//     row or by find-missing, already answered at the pane):
//     ErrAlreadyDecided or ErrNoOpenPermissionRequest; one whose earlier pane
//     answer is still being sent (its intent's sender runs, or cannot be
//     checked and the intent is younger than SendKeysEnv.IntentHold):
//     ErrPaneAnswerInProgress with err_details.
//
// A refusal that finds a request fallen back records its hook_gone_at when it
// has none (a writing verb always does, b.146 rule 8), waiting for the
// store's write lock as any write does; that write is fail-open.
//
// After the state, relay, dialog and ordinary-Codex error guards, a row
// whose recorded name is unusable (SR-3.2) is ErrInternal with no tmux call; a pending row with no launch
// start or token has already been refused by the state guard.
//
// Then the row's socket (SR-3.3; a resolution refusal is
// ErrTmuxNotAvailable) and one lookup by the row's current label:
//
//   - Ours: one pane listing; the agent's pane is the entry with the row's
//     recorded pane id and pid, wherever it now is. For a row that records
//     no server identity or no pane (a lost create reply), what the lookup
//     and the pane whose @ad_pane names the row's launch token show is used
//     for this call and written once, guarded on the row as read; the write's
//     outcome never changes an unguarded result (SR-3.6). A guarded
//     adoption propagates its refusal before input. No agent's pane:
//     ErrTmuxSessionConflict ("the agent's pane was not found"), nothing sent.
//   - Leftover: on a pending row ErrSpawnNotInteractive ("not this launch's
//     session"), otherwise ErrTmuxSessionConflict; nothing sent.
//   - Gone (another agent-director store's sessions included):
//     ErrTmuxSendKeys ("the row's session is not there"), nothing sent.
//   - Can't tell, tmux unavailable, and a pane listing that fails other than
//     by showing no server: the single-row verbs' shared mapping
//     (ErrTmuxNotAvailable, ErrTmuxSessionConflict "conflicting labels",
//     ErrTmuxUnresponsive), nothing sent. A listing that shows no server is
//     Gone.
//
// With expect_pane_sha256 the agent's pane is then captured as read-pane
// gives it by default (the last n_lines lines, ANSI stripped) and its SHA-256
// compared byte for byte with the caller's; a difference is ErrPaneChanged
// (with err_details, never the new hash), nothing sent. A failed capture maps
// as read-pane's does, with the gone error ErrTmuxSendKeys, nothing sent.
//
// A pane answer (b.146 rule 8) then, under the store's write lock, in one
// transaction: re-reads the row and its requests and applies the state and
// relay guards again, captures and compares the pane, and records the intent
// (pane_answer intent, pane_as, its sender's pid, start time and pid
// namespace from SendKeysEnv.Self, pane_intent_at read on the call's clock
// after the capture, and hook_gone_at when none); it commits before the key is
// sent. It sends exactly one key, then records pane_answer sent, decision its
// claimed verdict and decision_reason pane, unless the request was closed
// meanwhile (the close wins; the call still succeeds, the key was sent). When
// the key send fails, or that last write does, it releases its intent, a
// failed release tried again a bounded number of times (releaseIntent; the
// request stays pane_answer intent, the key may have been typed, and a retry
// with a fresh hash is accepted at once). A lock not taken within the store's
// busy timeout is ErrStoreBusy, nothing sent or recorded; a failed last write
// after a sent key is ErrInternal, saying the key was sent, with err_details
// PaneKeySentDetails (key_sent true).
//
// Unpaced manual text up to typedTextSingleCallBytes uses the literal
// text-call mapping below. The agent's typed-input capability chooses the
// following Enter encoding (CSI-u for Claude), without changing the failure
// mapping or admission boundaries. Longer text requires TypedPasteKeysTmux;
// a missing capability returns ErrSubmissionUnconfirmed/not_started before input.
// Mode/query/load errors map as text-call failures, with nothing typed.
// After preparation, any unconsumed caller row guard is checked before paste.
// A pre-paste guard refusal retains its original error and details, including
// any joined buffer-cleanup diagnostic, with no input or follow-up lookup.
// A failed or timed-out paste returns
// ErrSubmissionUnconfirmed, partial_input_unconfirmed, text_attempted and
// bytes_attempted equal to the whole text length, with Enter unattempted.
// There is no follow-up lookup or replay: read-pane before sending again,
// and do not resend the text blindly. This applies with Enter and no_enter.
// Admission refused after paste returns partial_input_unconfirmed saying
// "input admission changed after text; Enter was not sent".
//
// A literal text, Enter or key timeout is ErrTmuxUnresponsive saying the
// keys may have been delivered, with no further call; any other such failure
// makes one follow-up lookup, whose Gone or Leftover gives ErrTmuxSendKeys
// and whose other outcomes give ErrTmuxUnresponsive, or ErrTmuxNotAvailable
// for a different server or tmux unavailable (SR-7.3). After successful text,
// descriptions retain that it may be typed but not submitted. For literal
// text with Enter, the timeout advice is "read-pane; if the text is typed,
// send-keys with empty text, otherwise the same send-keys". After a failed
// or timed-out Enter (including after paste), "send-keys with empty text
// submits it". Non-timeout literal-text failures type nothing; their
// refusals and key/no_enter literal-text refusals retain "retry later".
//
// Every tmux call uses the row's socket and every action targets a pane id.
// Manual admission rechecks may repeat the lookup and pane listing before
// text, a key or Enter, including after long text's buffer load before paste
// and before its Enter (paced Claude text: the first
// preceded by the admission recheck, each later one and the Enter by an
// input-authority recheck, each with one lookup and one pane listing). When a
// hash is supplied, the pane is recaptured after waited admission checks
// before the first dispatch; the following Enter does not compare that hash
// against this call's own text. A failed paste adds no follow-up lookup;
// tmux preparation, literal-text, Enter and key failures retain their mapping
// above (SR-13.2). SendKeys never writes the row's state.
// Ordinary delivery revalidates ownership and guards before every write and
// queue sample, within bounded readiness, drain and confirmation loops.
//
// Trail (SR-7.4, SR-14): SendKeys writes at most one ad.provenance.disagree
// record per distinct reason per call (source ad_send_keys), fail-open, and
// none in the normal case. Client.SendKeys and Client.SendKeysContext,
// after their closed and empty-ID checks, write the same records through
// this path plus one ad.send_keys.called. Each record's action
// summarizes recorded send facts, not submission proof: keys_sent (input was
// attempted with no recorded send error), text_sent (structured
// SubmissionUnconfirmedDetails with KeysSent true, including non-timeout
// fallback paste failures; otherwise a text/key timeout or failed Enter
// after text) or nothing_sent (no input attempt, or any remaining send
// error). The legacy non-timeout text/key failure mapping to nothing_sent
// does not override structured possible-input details. A pane answer's sent
// write emits ad.row_mutation.committed (writer send_keys).
//
// env carries the relay judge (its start-time reader judges the lookup's
// server, SR-3.3, and an adopted pane, SR-3.6, too), the sender reader and
// the intent hold.
//
// [fresh Claude input]: https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#fresh-claude-input
func SendKeys(s SendKeysStore, t SendKeysTmux, env SendKeysEnv, params SendKeysParams) (SendKeysResult, error) {
	_, res, err := sendKeys(s, t, env, params)
	return res, err
}

// sendKeysFacts is what one send-keys call read, found and did, kept by
// sendKeys so Client.SendKeys and the trail (ad.send_keys.called,
// ad.provenance.disagree) read them without re-deriving them (SR-7.4, SR-14).
type sendKeysFacts struct {
	// RowState is the stored state of the row read; "" when no row was read.
	RowState string
	// Guard is the relay guard's evaluation (guardNotApplicable when the
	// guard did not run or did not apply).
	Guard string
	// keysFacts is what the tmux phase found and did: the socket, the first
	// lookup, a failed listing, the adoption, the session concerned, the
	// send and the follow-up (zero when the phase did not run).
	keysFacts
	// Caller is the invoking process's identity, collected once per call on
	// the path Client.SendKeys and SendKeys share (callerIdentity).
	Caller caller
}

// sendKeysRun is one SendKeys call: the keys verbs' tmux phase (keysRun)
// with send-keys' pending-row Leftover refusal, its own tmux surface (the
// named key and the capture), its environment and the facts the call keeps.
type sendKeysRun struct {
	freshClaude bool
	ordinary    bool
	keysRun
	s              SendKeysStore
	t              SendKeysTmux
	env            SendKeysEnv
	j              relayJudge
	facts          sendKeysFacts
	input          InputDeliverySession
	automatic      bool
	paste          GuardedPasteKeysTmux
	terminal       PaneTerminalTmux
	deliveryResult SendKeysResult
	// terminalState carries the last row state read during Claude startup
	// readiness into later refusals and hook observation. It never changes
	// the row or launch identity used to authorize input.
	terminalState string
	// coverageChanged is set when admission found the current Launch no
	// longer covered after the row read; the call is then decided once more.
	coverageChanged bool
}

// sendKeys is the inner implementation shared by the pure SendKeys entry point
// and Client.SendKeys. It collects the caller identity once, runs the call,
// writes the call's ad.provenance.disagree records (keysRun.emitDisagree)
// and returns the call's facts alongside the result/error so the Client
// wrapper can record them on the ad.send_keys.called trail event without
// re-deriving them.
func sendKeys(s SendKeysStore, t SendKeysTmux, env SendKeysEnv, params SendKeysParams) (sendKeysFacts, SendKeysResult, error) {
	r := &sendKeysRun{s: s, t: t, env: env, j: newRelayJudge(env.Relay),
		facts: sendKeysFacts{Guard: guardNotApplicable, Caller: callerIdentity()}}
	err := r.run(params)
	r.emitDisagree(legacyTrail, "send-keys", params.InstanceID, r.facts.Caller)
	return r.facts, r.deliveryResult, err
}

// run is the send-keys flow; the returned error is SendKeys'.
func (r *sendKeysRun) run(params SendKeysParams) (resultErr error) {
	if err := validateRowVersion(params.IfRowVersion); err != nil {
		return err
	}
	guardRow := newRowGuard(params.IfRowVersion)
	if err := checkSendMode("send-keys", params.SendMode); err != nil {
		return err
	}
	callerUUID, err := checkCallerUUID("send-keys", params.CallerUUID)
	if err != nil {
		return err
	}
	// planSendKeys judges today's shape and normalizes the text for today's
	// input. A Covered Agent's send never uses it: its shape is its own and
	// its text stays byte for byte (sendCovered), so the plan's refusal is
	// returned only once the row is known not to be covered.
	plan, planErr := planSendKeys(params)
	row, err := r.s.GetSpawn(params.InstanceID)
	if errors.Is(err, store.ErrSpawnNotFound) && params.IfRowVersion == nil && callerUUID != nil && (params.DeliveryRequestID != "" || params.DeliveryRequestIDSupplied) {
		// An owned pair's repeat returns its Result after the record's
		// deletion too (SR-1.2); a pair no Message owns is ErrSpawnNotFound.
		return r.sendCovered(nil, params, callerUUID)
	}
	if err != nil {
		if params.IfRowVersion != nil {
			return err
		}
		if planErr != nil {
			return planErr
		}
		return err
	}
	r.facts.RowState = row.State
	// Reserved for b.66h's launch comparison, before the row comparison.
	if err := guardRow.compare(row); err != nil {
		return err
	}
	// Coverage is the current Launch's recorded fact, decided before every
	// capability check, journal, relay write and input below, after the caller's
	// row comparison: a
	// Covered Agent's send goes only through admission (SR-3.9), and a
	// busy-send option to an agent busy send does not cover is refused
	// (SR-9.2).
	if row.BusySend == store.BusySendCovered {
		return r.sendCovered(&row, params, callerUUID)
	}
	if planErr != nil {
		return planErr
	}
	if options := params.busySendOptions(); options != "" {
		return busySendGate("send-keys "+row.InstanceID, options, row.BusySend)
	}
	// Fresh Claude readiness also covers plain text without Enter. Native
	// delivery still requires ordinary text with Enter and no pane hash.
	textInput := !plan.answer && plan.key == nil && plan.hash == "" && plan.text != ""
	ordinary := textInput && plan.enter
	r.ordinary = ordinary
	paneOnly := spawn.IsPaneOnly(row.Agent)
	if paneOnly && params.DeliveryRequestID != "" {
		return spawn.PaneOnlyCapabilityError(row.Agent, "send-keys delivery_request_id")
	}
	if paneOnly && plan.answer {
		return fmt.Errorf("%w: %s has no permission request %s; nothing was sent",
			store.ErrNoOpenPermissionRequest, row.InstanceID, params.RequestToken)
	}

	if err := sendKeysStateGuard(row, params); err != nil {
		return err
	}

	guard, err := evaluateRelayGuard(r.s, r.j, r.env.IntentHold, row, params)
	r.facts.Guard = guard.eval
	if err != nil {
		return err
	}
	if guard.refusal != nil {
		return guard.refusal
	}
	if err := codexTurnErrorGuard(row, ordinary); err != nil {
		return err
	}

	if err := unusableNameError(row.TmuxSessionName); err != nil {
		return fmt.Errorf("instance %s: %w", row.InstanceID, err)
	}

	socket, err := rowSocket(row.Identity.Socket)
	if err != nil {
		return fmt.Errorf("instance %s: %w", row.InstanceID, err)
	}
	if paneOnly {
		// No native journal, readiness, deduplication or proof applies to this
		// lane. Retain the ordinary owned-pane, hash and literal input guards.
		r.keysRun = newKeysRun("send-keys", r.t, r.env.Relay.Procs, row, r.s.StoreID(), socket, r.s)
		r.rowGuard = guardRow
		return r.sendPrepared(plan, params)
	}
	if row.Identity.Token != "" {
		r.input, err = openInputDelivery(r.env.Context, r.env.Input, r.s, row, r.s.StoreID(), plan.answer || plan.key != nil || plan.hash != "" || !plan.enter || plan.text == "")
		if err != nil {
			return inputOpenError("send-keys", row, err)
		}
	}
	if r.input != nil {
		defer func() {
			if err := r.input.Close(); err != nil {
				resultErr = inputCleanupError("send-keys", row, r.found, r.deliveryResult, resultErr, err)
			}
		}()
		id := deliveryIdentity(row, r.s.StoreID())
		r.automatic = supportsInput(r.input, id) && ordinary
		if ordinary {
			// Even an unsupported launch must not replay an unresolved native
			// attempt. Compatibility delivery is chosen only after ownership.
			handled, err := r.reconcileOrdinary(row, id, plan.text, params.DeliveryRequestID)
			if err != nil || handled {
				return err
			}
		}
		if r.automatic {
			if _, err := inputdelivery.Chunks(plan.text); err != nil {
				return deliveryNotStarted(row, err.Error())
			}
		}
	}
	r.keysRun = newKeysRun("send-keys", r.t, r.env.Relay.Procs, row, r.s.StoreID(), socket, r.s)
	r.rowGuard = guardRow
	if !r.automatic && row.Agent == store.AgentCodex && ordinary {
		if reason := codexPasteRefusal(plan.text); reason != "" {
			return deliveryNotStarted(row, reason)
		}
		paste, ok := r.t.(PasteKeysTmux)
		if !ok {
			return deliveryNotStarted(row, "the tmux adapter does not support Codex fallback paste; use a paste-capable adapter implementing the guarded method")
		}
		// Every ordinary Codex fallback adapter must guard paste and Enter,
		// even when this call has no SQLite input journal.
		guarded, ok := paste.(GuardedPasteKeysTmux)
		if !ok {
			return deliveryNotStarted(row, "the tmux adapter does not support guarded Codex fallback paste; use an adapter that rechecks admission before paste and Enter")
		}
		r.paste = guarded
	}
	if reason := pacedTextTooLong(row.Agent, plan.text); !r.automatic && reason != "" {
		return deliveryNotStarted(row, reason)
	}
	// Only a full launch-bound row can establish freshness; a retained
	// session or transcript from a prior resume is not a start in this launch.
	r.freshClaude = !r.automatic && textInput && row.Agent == store.AgentClaude &&
		row.State == store.StateWaiting && row.Identity.Token != "" && row.TurnStarts == 0
	if !r.automatic && row.Agent == store.AgentClaude && (ordinary && row.State == store.StatePending || r.freshClaude) {
		terminal, ok := r.t.(PaneTerminalTmux)
		if !ok {
			if r.freshClaude {
				return deliveryNotStarted(row, "the tmux adapter cannot read the agent's terminal mode, which fresh Claude fallback input waits on; nothing was typed, so the same send-keys can be retried with an adapter that supports that capability")
			}
			return deliveryNotStarted(row, "the tmux adapter cannot read the agent's terminal mode, which pending Claude fallback input waits on; nothing was typed, so the same send-keys can be retried later; use an adapter with that capability, or send once the row is no longer pending")
		}
		r.terminal = terminal
	}
	return r.sendPrepared(plan, params)
}

// sendPrepared shares manual transport and ownership checks with native agents.
func (r *sendKeysRun) sendPrepared(plan sendKeysPlan, params SendKeysParams) error {
	// Retain the Codex path first sampled, including when admission accepts a
	// concurrent Readiness Move. Pending-origin sends keep their hook check;
	// waiting-origin ordinary fallback also checks, while manual input keeps
	// its transport result. The admitted row retains the pre-input baseline.
	row := r.row
	if plan.enter {
		// A literal retry after a text call with Enter would type the text
		// again after its unsubmitted copy (b.9o4); without Enter, or for a
		// key, "retry later" stands.
		r.next = sendKeysNext
	}
	if row.State == store.StatePending {
		r.leftover = func(leftovers []tmux.Session) error {
			return pendingLeftoverError(row.InstanceID, leftovers)
		}
	}
	err := r.send(plan, params)
	r.facts.keysFacts = r.found
	if err == nil && !r.automatic && plan.enter {
		if row.Agent == store.AgentCodex && (row.State == store.StatePending || row.State == store.StateWaiting && r.ordinary) {
			return r.confirmLegacySubmission(r.row)
		}
		if row.State == store.StatePending && r.terminal != nil {
			return r.confirmLegacySubmission(row)
		}
	}
	if err == nil && r.freshClaude && plan.enter {
		return r.confirmLegacySubmission(r.row)
	}
	return err
}

// send is the tmux phase: the agent's pane, the hash check when asked
// (paneMatches), pending or fresh waiting Claude fallback text's raw-terminal wait,
// SessionStart and its settle with its launch and guards revalidated within
// the readiness budget (waitTerminalRaw), then input admission (admitInput).
// Native ordinary delivery, a pane answer (paneAnswer), a key, fallback paste
// or literal text follow; a Claude row's text longer than inputdelivery.ChunkBytes
// is paced (typePaced) on Linux up to pacedTextMaxBytes and on macOS, which
// refuses longer text before this phase. Linux uses guarded paste above that
// limit. A hash is compared again after admission and before the first write,
// never after this
// call's own text. A Cursor row's text with Enter also reads its gateway's
// verdict (typeCursorText).
func (r *sendKeysRun) send(plan sendKeysPlan, params SendKeysParams) error {
	paneID, launch, err := r.targetPane()
	if err != nil {
		return err
	}
	if !plan.answer && plan.hash != "" {
		if err := r.paneMatches(paneID, launch, plan, ""); err != nil {
			return err
		}
	}
	// Claude startup readiness precedes admission: Admit freezes the row
	// guard. Admission accepts initial same-process report-in or the exact
	// Codex Readiness Move (sameInputPreparation).
	if r.terminal != nil {
		if err := r.waitTerminalRaw(paneID, params); err != nil {
			return err
		}
	}
	if r.input != nil {
		var rows interface {
			GetSpawn(string) (Spawn, error)
		} = r.s
		if r.terminal != nil {
			rows = terminalStateReader{SendKeysStore: r.s, state: &r.terminalState}
		}
		if err := r.admitInput(r.env.Context, r.input, rows, func(current Spawn) error {
			if err := sendKeysStateGuard(current, params); err != nil {
				return err
			}
			guard, err := evaluateRelayGuard(r.s, r.j, r.env.IntentHold, current, params)
			if err != nil {
				return err
			}
			if guard.refusal != nil {
				return guard.refusal
			}
			return codexTurnErrorGuard(current, r.ordinary)
		}); err != nil {
			return r.terminalRefusal(err)
		}
		r.beforeWrite = func() error {
			if err := r.checkInputTarget(r.input, checkInput); err != nil {
				return deliveryNotStarted(r.row, "input admission changed after intent")
			}
			return nil
		}
	}
	r.guardCodexTurnBeforeWrite(params)
	if r.automatic {
		return r.deliverOrdinary(paneID, launch, plan, params)
	}
	if plan.answer {
		return r.paneAnswer(paneID, launch, plan, params)
	}
	if plan.key != nil {
		if plan.hash != "" {
			prior := r.beforeWrite
			r.beforeWrite = func() error {
				if prior != nil {
					if err := prior(); err != nil {
						return err
					}
				}
				if r.input != nil {
					if err := checkInput(r.input); err != nil {
						return err
					}
				}
				if err := r.paneMatches(paneID, launch, plan, ""); err != nil {
					return err
				}
				if r.env.Context != nil && r.env.Context.Err() != nil {
					return deliveryNotStarted(r.row, "input admission expired during pane capture")
				}
				return nil
			}
		}
		return r.sendKey(paneID, launch, *plan.key)
	}
	if r.input != nil {
		if err := r.recordManualInput(); err != nil {
			return err
		}
	}
	if plan.hash != "" {
		prior := r.beforeWrite
		r.beforeWrite = func() error {
			if prior != nil {
				if err := prior(); err != nil {
					return err
				}
			}
			// Admission may have waited while the pane changed. Check after
			// that wait, but never compare the caller's hash after our text.
			if !r.found.Sent {
				if err := r.paneMatches(paneID, launch, plan, ""); err != nil {
					return err
				}
				if r.env.Context != nil && r.env.Context.Err() != nil {
					return deliveryNotStarted(r.row, "input admission expired during pane capture")
				}
			}
			return nil
		}
	}
	if r.paste != nil {
		return r.pasteText(paneID, plan.text)
	}
	if r.row.Agent == store.AgentCursor && plan.enter {
		return r.typeCursorText(paneID, launch, plan.text)
	}
	if pacedText(r.row.Agent, plan.text) {
		return r.typePaced(paneID, launch, plan.text, plan.enter, params)
	}
	return r.typeText(paneID, launch, plan.text, plan.enter)
}

// paneMatches captures the agent's pane paneID as read-pane gives it by
// default (plan.nLines lines, ANSI stripped) and compares its SHA-256 with
// plan.hash, byte equality only (b.146 rules 7 and 8): ErrPaneChanged when
// they differ, naming token when one is given. A failed capture is mapped as
// read-pane's is (paneActionFailureError, not in Keys mode), with send-keys'
// gone error and "nothing was sent"; its follow-up is kept for the trail.
func (r *sendKeysRun) paneMatches(paneID string, launch tmux.Launch, plan sendKeysPlan, token string) error {
	got, err := capturePaneHash(r.t, r.socket, paneID, plan.nLines)
	if err != nil {
		fu, verr := paneActionFailureError(err, paneActionFailure{
			Call:    tmux.CallCapture,
			Gone:    r.gone,
			Pane:    r.refusal(r.row.TmuxSessionName),
			Refusal: r.cantTellRefusal(tmux.CallCapture),
		}, r.t, r.pc, launch)
		r.found.FollowUp = fu
		return verr
	}
	if got != plan.hash {
		return paneChangedError(r.row.InstanceID, token, plan.nLines, string(nothingSent))
	}
	return nil
}

// sendKey sends the one key k to the agent's pane paneID: a named key by its
// tmux key name (SendKeyPane), a character typed literally with no Enter
// (SendKeysPane). A failed call is mapped in the "keys may have reached the
// pane" mode (sendFailed), its retry sentence "retry later".
func (r *sendKeysRun) sendKey(paneID string, launch tmux.Launch, k paneKey) error {
	if r.input != nil {
		if err := r.recordManualInput(); err != nil {
			return err
		}
	}
	if err := r.checkRowGuard(); err != nil {
		return err
	}
	if r.beforeWrite != nil {
		if err := r.beforeWrite(); err != nil {
			return err
		}
	}
	r.found.Sent = true
	call, err := tmux.CallSendKey, error(nil)
	if k.name != "" {
		r.found.EnterAttempted = k.name == "Enter"
		err = r.t.SendKeyPane(r.socket, paneID, k.name)
	} else {
		call = tmux.CallSendText
		r.found.BytesAttempted = len(k.char)
		err = r.t.SendKeysPane(r.socket, paneID, k.char, false)
	}
	if err != nil {
		r.found.SendErr = err
		return r.sendFailed(err, call, launch)
	}
	r.found.TextSent = k.char != ""
	return nil
}

// paneAnswer is a pane answer on the agent's pane paneID (b.146 rule 8):
//
//  1. Under the store's write lock (RecordPaneIntent, waiting the store's busy
//     timeout): the row and its requests are read again, the state guard and
//     rule 7 applied again (lockedRequests), the pane captured and compared
//     with the caller's hash (paneMatches), and the intent recorded: as, the
//     sender's identity (SendKeysEnv.Self) and the time, read on the call's
//     clock only then, so an intent whose sender cannot be checked counts as
//     in progress from its commit, not from before the wait for the lock
//     (b.146 problem 2). It commits before any key is sent.
//  2. The one key (sendKey), never followed by Enter.
//  3. sent, decision as and decision_reason pane (RecordPaneSent), matched by
//     the intent as recorded.
//
// When step 2 fails, or step 3 does, the intent is released (releaseIntent,
// fail-open, a failed release tried again a bounded number of times). A
// step-3 failure is an unnamed error (ErrInternal) saying the key was sent,
// with err_details (paneKeySentError), so it never reads as a call that sent
// nothing and invites a blind retry. A step 3 that matches nothing (the
// request was closed meanwhile, as by a close of its Spawn's requests)
// changes nothing and the call succeeds: the key was sent.
func (r *sendKeysRun) paneAnswer(paneID string, launch tmux.Launch, plan sendKeysPlan, params SendKeysParams) error {
	id, token := r.row.InstanceID, params.RequestToken
	intent, written, err := r.s.RecordPaneIntent(id, token, params.As, r.env.self(), r.j.now, store.DefaultLockWait,
		func(sp Spawn, rows []PermissionRow) error {
			if err := r.rowGuard.compare(sp); err != nil {
				return err
			}
			if err := sendKeysStateGuard(sp, params); err != nil {
				return err
			}
			if err := lockedRequests(r.j, sp, rows).sendKeysRefusal(params, r.env.IntentHold, retrySendKeysLater); err != nil {
				return err
			}
			return r.paneMatches(paneID, launch, plan, token)
		})
	if err != nil {
		return err
	}
	if !written {
		return fmt.Errorf("%w: %s request %s no longer awaits an answer; nothing was sent",
			store.ErrNoOpenPermissionRequest, id, token)
	}
	r.rowGuard.consume()
	priorCheck := r.beforeWrite
	r.beforeWrite = func() error {
		if priorCheck != nil {
			if err := priorCheck(); err != nil {
				return err
			}
		}
		if checker, ok := r.s.(interface {
			CheckPaneIntent(context.Context, string, string, PaneIntent) error
		}); ok {
			ctx := r.env.Context
			if ctx == nil {
				ctx = context.Background()
			}
			if err := checker.CheckPaneIntent(ctx, id, token, intent); err != nil {
				return err
			}
		}
		if r.input != nil {
			if err := checkInput(r.input); err != nil {
				return err
			}
		}
		if err := r.paneMatches(paneID, launch, plan, token); err != nil {
			return err
		}
		if r.env.Context != nil && r.env.Context.Err() != nil {
			return deliveryNotStarted(r.row, "input admission expired during pane capture")
		}
		return nil
	}
	if err := r.sendKey(paneID, launch, *plan.key); err != nil {
		r.releaseIntent(id, token, intent)
		return err
	}
	if _, err := r.s.RecordPaneSent(id, token, intent, store.DefaultLockWait); err != nil {
		return paneKeySentError(id, token, err, r.releaseIntent(id, token, intent))
	}
	return nil
}

// paneReleaseAttempts is the most times releaseIntent tries to release a pane
// answer's intent, and paneReleaseBudget the most all its attempts wait for
// the store (its connection and write lock), in all: the store's default busy
// timeout, so a release never holds its call much past one ordinary wait.
const (
	paneReleaseAttempts = 3
	paneReleaseBudget   = 10 * time.Second
)

// releaseIntent ends intent's claim on the request (store ReleasePaneIntent)
// when a pane answer's call ends without recording sent (b.146 rule 8;
// problem 2), and reports whether it did (or the request no longer carries
// the intent). A sender that outlives its call (an MCP server, a Go caller)
// would otherwise keep the request's pane answer in progress
// (ErrPaneAnswerInProgress) until it exits, so a failed release is tried
// again: at most paneReleaseAttempts times in all, each waiting for the store
// at most what is left of paneReleaseBudget on the call's clock (with nothing
// left, a last attempt goes ahead only if the lock is free at once). It never
// lets the intent lapse by its age: while its sender runs the intent holds,
// since its key may be on its way (control c_livesender). Fail-open: a
// release that never succeeds leaves the request as it is.
func (r *sendKeysRun) releaseIntent(id, token string, intent PaneIntent) bool {
	end := r.j.now().Add(paneReleaseBudget)
	for attempt := 1; ; attempt++ {
		if _, err := r.s.ReleasePaneIntent(id, token, intent, max(end.Sub(r.j.now()), 0)); err == nil {
			return true
		}
		if attempt == paneReleaseAttempts || !r.j.now().Before(end) {
			return false
		}
	}
}

// paneKeySentError is a pane answer's error once its key was sent but its
// sent write failed with err (b.146 rule 8, step 3): an unnamed error
// (ErrInternal; err is formatted, never wrapped, so no catalogued name such
// as ErrStoreBusy reads it as nothing recorded and safe to retry) whose
// err_details (PaneKeySentDetails, key_sent true) tell it from a call that
// sent nothing. released is whether the call's intent was released: when it
// was not, a pane answer or a record on the request reads in progress until
// this process exits.
func paneKeySentError(id, token string, err error, released bool) error {
	intent := "its intent is released"
	if !released {
		intent = "its intent could not be released, so it reads in progress (ErrPaneAnswerInProgress) until this process exits"
	}
	return &DetailedError{
		Err: fmt.Errorf("send-keys: %s request %s: the key was sent (err_details.key_sent), but recording it failed (%v); the request still reads pane_answer intent and %s: do not send the key again unread; read-pane, then close it with record-pane-answer if the pane shows it answered",
			id, token, err, intent),
		Details: PaneKeySentDetails{KeySent: true, RequestToken: token},
	}
}

// sendKeysStateGuard is send-keys' state guard (SR-7.1, SR-22.8): a live
// interactive row passes; a pending row passes only with AllowPending and
// only when its launch start and launch token are recorded (the store's
// decoded values: 0 launch start, or no well-formed token, is absent),
// otherwise pendingNoLaunchError; every other state, finished rows included,
// is ErrSpawnNotInteractive naming the state. It makes no tmux call.
func sendKeysStateGuard(row Spawn, params SendKeysParams) error {
	if params.AllowPending && row.State == store.StatePending {
		if row.LaunchStartedAtMillis == 0 || row.Identity.Token == "" {
			return pendingNoLaunchError(row.InstanceID)
		}
		return nil
	}
	if !isInteractiveState(row.State) {
		return fmt.Errorf("%w: spawn %s state=%s",
			ErrSpawnNotInteractive, params.InstanceID, row.State)
	}
	return nil
}

// relayGuardStore is the store surface the relay guard needs
// (relayGuard): the read of every permission request of the row and
// the hook_gone_at write on a request it finds fallen back. SendKeysStore and
// PauseStore satisfy it.
type relayGuardStore interface {
	PermissionRequestsForSpawn(instanceID string) ([]PermissionRow, error)
	hookGoneRecorder
}

// evaluateRelayGuard is send-keys' relay guard (b.146 rule 7): relayGuard with
// send-keys' own next step on a recorded verdict (retrySendKeysLater).
func evaluateRelayGuard(s relayGuardStore, j relayJudge, hold time.Duration, row Spawn, params SendKeysParams) (sendKeysGuard, error) {
	return relayGuard(s, j, hold, row, params, retrySendKeysLater)
}

// relayGuard is the relay guard of a call that types into the agent's pane:
// send-keys' (evaluateRelayGuard), and pause's as a plain call without a pane
// hash (SendKeysParams{}; b.zdz). retry is the refused call's next step on a
// request whose verdict is recorded (sendKeysRefusal); nothing else in the
// refusals or their err_details depends on the verb. It returns
// guardNotApplicable when relay_mode is not on (no relay hook records a
// request on such a row). Otherwise it reads every permission request of the
// row by the check-before-read rule (judgedRequests: each relay hook judged by
// pid, start time and pid namespace through j, rule 14), in whatever live
// state the row is, and applies rule 7 (spawnRequests.sendKeysRefusal):
// guardHeld with the refusal, or guardReleased; rule 7 includes b.146 step
// 2c's hold of a plain call without a pane hash while a request is not proven
// gone (ErrDialogMaybeOpen). Cursor requests proven gone at their turn's end
// are excluded from the row-wide holds under rules 1 and 2; token-specific
// answer eligibility (rule 4) still applies. A refusal that finds a request
// fallen back first records hook_gone_at on every such request with none
// (recordFallenBackGone, waiting the store's busy timeout, fail-open), so its
// err_details carry it. A failed read is guardError with the store's error.
//
// A request of an ended or missing row is closed (b.146 rule 12): the guard
// runs only on a row the state guard let through, which is live.
func relayGuard(s relayGuardStore, j relayJudge, hold time.Duration, row Spawn, params SendKeysParams, retry string) (sendKeysGuard, error) {
	if row.RelayMode != "on" {
		return sendKeysGuard{eval: guardNotApplicable}, nil
	}
	reqs, err := judgedRequests(func() ([]PermissionRow, error) {
		return s.PermissionRequestsForSpawn(row.InstanceID)
	}, j, row)
	if err != nil {
		return sendKeysGuard{eval: guardError}, err
	}
	refusal := reqs.sendKeysRefusal(params, hold, retry)
	if errors.Is(refusal, ErrRelayFallenBack) {
		reqs.recordFallenBackGone(s, store.DefaultLockWait)
		refusal = reqs.sendKeysRefusal(params, hold, retry)
	}
	if refusal != nil {
		return sendKeysGuard{eval: guardHeld, refusal: refusal}, nil
	}
	return sendKeysGuard{eval: guardReleased}, nil
}

// isInteractiveState returns true iff the supplied state value belongs to
// the set of live conversational states send-keys drives without
// AllowPending. pending is excluded: it means a launch (spawn, reuse or
// resume) has neither reported in nor made an eligible Codex Readiness Move.
// Send-keys reaches such a launch only with AllowPending (sendKeysStateGuard).
func isInteractiveState(state string) bool {
	switch state {
	case store.StateWaiting, store.StateWorking, store.StateAskUser, store.StateCheckPermission:
		return true
	}
	return false
}

// SendKeys sends keys into the agent's own pane: the row's pane, found by the
// row's label on its recorded socket and targeted by pane id.
//
// A plain call types Text (CR bytes (0x0D) stripped to prevent premature
// submission; LF bytes (0x0A) preserved as composed newlines in Claude's
// input box) and then one Enter, unless NoEnter (empty text with Enter sends
// that Enter only); or, with Key, that one key alone. A Claude row's text longer
// than 512 bytes that does not take native delivery is paced on Linux up to
// 32 KiB and on macOS: pieces of at most 512 bytes, 100 ms apart, with Enter
// 500 ms after the last pause; a reread of the row before each later piece
// and before the Enter can
// stop it there, as can a change of input authority (launch, session, pane or
// process), cancellation or the call's deadline. Cancellation or the deadline
// before the first piece types nothing. macOS refuses text over 32 KiB before
// any input (b.vr5); Linux keeps guarded paste, which Claude 2.1.332+ wraps as
// pasted content. Send paced text to one row one call at a time: while
// one call holds the row's input writer another is refused (not_started), and
// on a row with no launch token the pieces of concurrent calls can interleave.
// With ExpectPaneSHA256 it first checks that the pane still has the hash the
// caller read. Without it, a plain call on a relayed Spawn is refused while any
// of its permission requests is not proven gone by Claude Code's own hooks
// (ErrDialogMaybeOpen; b.146 step 2c), less a Cursor request of an earlier
// launch of the row (store.PermissionRow.HoldsDialog); ExpectPaneSHA256 means a
// person or LLM judged that exact screen, so never pass it from an automatic
// flow.
//
// A pane answer (RequestToken, As, Key and ExpectPaneSHA256; b.146 rule 8)
// answers that permission request at the pane once it has fallen back: under
// the store's write lock it checks the guards and the pane's hash and records
// its intent, then sends exactly one key, never Enter, then records
// pane_answer sent with decision As (the caller's claim) and decision_reason
// pane. This records a key send, not ACP delivery, receipt or proof. Cursor
// additionally requires the sent claim to match the selected offered option
// verdict before answering ACP. When that last write fails after the key was
// sent the error is ErrInternal (an error matching no catalogued sentinel) with
// err_details [PaneKeySentDetails] (key_sent true): the key reached the pane,
// so read it before anything else is sent.
//
// After the state, relay, dialog and ordinary-Codex error refusals, a row
// whose recorded tmux session name cannot be used (it is empty, contains a
// control character, or contains a
// character tmux stores differently) gets ErrInternal (an error matching no
// catalogued sentinel) with no tmux call; removing the row is a human's
// decision (see "Operator actions" in agent-director's docs/operator-actions.md).
//
// CLI: agent-director send-keys
//
// Errors:
//   - [ErrAgentCapabilityUnsupported]: DeliveryRequestID requests native
//     delivery for a pane-only row; nothing is sent. Omit it for manual input.
//   - [ErrInvalidFlags]: instance_id is empty, IfRowVersion is negative,
//     SendMode is not wait_turn or steer_turn, or CallerUUID is not a
//     hyphenated hexadecimal UUID; these validations precede any row read.
//     Send-form refusals are deferred until after the row read and optional
//     row comparison, once the row is known not covered: a pane answer
//     without As allow or deny, Key or ExpectPaneSHA256, or with Text; As
//     without RequestToken; Key with Text; NoEnter with neither; a Key that
//     is not a named key or one character; a malformed hash; or negative
//     NLines. With a well-formed guard, ErrSpawnNotFound or ErrRowChanged
//     therefore wins over these send-form errors. A matching guard can
//     return ErrInvalidFlags after reading the row. Nothing is sent.
//   - [ErrSpawnNotFound]: no row exists for the instance id.
//   - [ErrRowChanged]: IfRowVersion differs from the current row version;
//     nothing was sent or killed. err_details ([RowChangedDetails]) carries
//     the current row_version and raw state.
//   - [ErrCantSend]: the call names SendMode, ConfirmedDelivery, CallerUUID
//     or Force and busy send does not cover the row's current Launch: reason
//     agent_not_covered, resend_safe true, retry_with new_send
//     ([CantSendDetails]); nothing was stored, sent or typed.
//   - [ErrSendAcceptedForceFailed]: a covered Message was accepted or its pair
//     repeated, but its separate force step failed. Its err_details
//     ([SendAcceptedForceFailedDetails]) carry the accepted Result; do not
//     send it as new. Any force already stored keeps its deadline and recovery.
//   - [ErrSpawnNotInteractive]: new input's row is finished or otherwise not in a
//     live interactive state, or pending without AllowPending, or pending
//     with no launch start or launch token recorded, or pending and the
//     lookup found only a session an earlier launch left behind; nothing was
//     sent.
//   - [ErrSendKeysWhileRelayed]: relay_mode is on and a relay hook of the
//     Spawn may still answer its request (its process runs, or cannot be
//     checked and its request is open before its confirm_by); nothing was
//     sent. Cursor requests proven gone at their turn's end are excluded
//     from the row-wide hold, but a pane answer naming such a request still
//     receives this error while its delivery is not_confirmed.
//     The message names that request and advises Decide (undecided)
//     or a later retry (verdict recorded).
//   - [ErrRelayFallenBack]: a plain call while a request of the Spawn has
//     fallen back with no pane answer recorded through agent-director
//     (pane_answer none or intent), except a Cursor request proven gone at
//     its turn's end; nothing was sent. Its err_details
//     ([RelayFallenBackDetails]) name the request and the Spawn's other open
//     requests. Answer it with a pane answer, or close it with
//     RecordPaneAnswer.
//   - [ErrDialogMaybeOpen]: a plain call without ExpectPaneSHA256 while a
//     request of the Spawn is not proven gone (on a Cursor row, the gateway's
//     validated proof that its tool ran; the end of the asking agent's turn:
//     the main agent's for a request with no agent_id, and on a Claude row
//     the subagent's SubagentStop for one with an agent_id; or, on a
//     non-Cursor Spawn, the agent's end), whatever agent-director's records
//     say of it; nothing was sent. Its err_details ([DialogMaybeOpenDetails])
//     name the request, how agent-director's records say it closed, since
//     when, and the Spawn's other such requests. A Cursor request of an
//     earlier launch of the row does not hold
//     (store.PermissionRow.HoldsDialog). A plain call whose ExpectPaneSHA256
//     matches the pane is not refused with it.
//   - [ErrCodexTurnErrored]: ordinary nonempty Codex text plus Enter while
//     the latest observed rollout task boundary is a task_complete with
//     payload.error present. Nothing was sent. Inspect ReadPane; answer menus
//     with Key, or pass its hash as ExpectPaneSHA256 for intentional text.
//     AllowPending is no bypass.
//   - [ErrNoOpenPermissionRequest]: a pane answer whose request is not one
//     of the Spawn's, or is closed with its row or by find-missing; nothing
//     was sent.
//   - [ErrAlreadyDecided]: a pane answer whose request was acked, or already
//     answered at the pane; nothing was sent.
//   - [ErrPaneAnswerInProgress]: a pane answer while another pane answer on
//     that request is still being sent; nothing was sent. err_details:
//     [PaneAnswerInProgressDetails].
//   - [ErrPaneChanged]: ExpectPaneSHA256 is not the hash of the pane as
//     captured now; nothing was sent. err_details: [PaneChangedDetails],
//     never the new hash.
//   - [ErrStoreBusy]: a pane answer's intent could not take the store's
//     write lock within its busy timeout; nothing was sent or recorded.
//   - [ErrTmuxSendKeys]: the row's tmux session is not there.
//   - [ErrTmuxSessionConflict]: the agent's pane was not found, a session an
//     earlier launch left behind is there on a live row, or tmux holds
//     conflicting labels; nothing was sent.
//   - [ErrTmuxUnresponsive]: tmux did not answer, or gave a reply that could
//     not be recognised; after a text, Enter or key call the keys may have
//     been delivered. Where the text may be typed, the description names the
//     next step (read-pane, and send-keys with empty text, which sends Enter
//     only) in place of a retry that would type the text twice.
//   - [ErrTmuxNotAvailable]: the tmux binary could not be run, the socket is
//     not accessible to this user, or this is not the tmux server the agent
//     was launched on.
//   - [ErrSubmissionUnconfirmed]: ordinary native delivery lacks exact proof;
//     Codex fallback was refused before input or had a paste transport
//     failure; a macOS Claude row's text to type in paced pieces is over
//     32 KiB (outcome not_started, before any input or durable input record);
//     manual or permission-pane dispatch, or input cleanup, could not confirm
//     its outcome; pending ordinary or fresh waiting Claude fallback text
//     failed readiness or its preparation rechecks, was cancelled, reached
//     its deadline or lacks [PaneTerminalTmux] (outcome not_started, before
//     typing). Fresh readiness includes no_enter; see [SendKeys] and the
//     caller contract linked there. A Claude row's paced text was
//     cancelled or reached the call's deadline before its first piece (outcome
//     not_started: nothing was typed, though a manual-input record may already
//     be written); a Claude row's paced text timed out on its first
//     piece, failed after it, or was stopped before a later piece or its
//     Enter by the row and
//     relay-guard reread, a change of input authority (launch, session, pane
//     or process), cancellation or the call's deadline (outcome
//     partial_input_unconfirmed: part or all of the text may be typed,
//     unsubmitted); pending Codex or Claude fallback with Enter, or ordinary
//     fallback text plus Enter to a Codex row first read waiting, lacks bounded
//     hook-derived submission observation; or fresh waiting Claude text plus Enter lacks
//     an owned turn start on the same launch and session; or a Cursor row's
//     gateway refused the submission (outcome gateway_refused). Structured
//     outcomes distinguish no input, partial text, possible Enter delivery
//     and a gateway refusal. Details retain attempted input facts; failed
//     hook observation carries only
//     keys_sent, submission_confirmed and row_state. Never replay uncertain
//     text, Enter or permission keys. Only native attempts support passive
//     reconciliation with the original delivery_request_id after the guards
//     above pass, including the ordinary-Codex error hold. For fallback,
//     inspect hook-derived get or status and escalate if submission remains
//     unknown. On gateway_refused nothing reached Cursor and the gateway
//     discarded the text: read the pane and get, answer or clear what holds the
//     input before sending again, or kill and resume.
//
// A Covered Agent's send (its current Launch recorded covered) types nothing:
// it is admitted through busy send's one transactional path whatever the
// agent's state, and its Result (SendKeysResult.Delivery) returns once the
// Message is durably Held. Its errors are its own, in this order:
//   - [ErrInvalidFlags]: a raw-key parameter, even at its zero value; empty
//     or invalid UTF-8 text, or a supplied delivery_request_id that is empty
//     or invalid UTF-8 (SendKeysParams.MalformedUTF8 and
//     DeliveryRequestIDSupplied carry what a surface's decoding lost);
//     delivery_request_id without CallerUUID; CallerUUID or delivery_request_id with Confirmed
//     Delivery false, or Confirmed Delivery true without CallerUUID, whether
//     from the call or the Agent Defaults. Nothing was stored.
//   - [ErrCantSend] with [CantSendDetails]: id_conflict (the pair names
//     another target or text; details carry the owner's Result), then
//     agent_command, steer_unsupported, text_kind, text_bytes, prompt_size,
//     held_count and held_bytes (with limit). A repeat of an owned pair with
//     the same target and text returns the owner's current Result instead,
//     even after the target's deletion; an unknown target with no owned pair
//     is [ErrSpawnNotFound].
//   - [ErrStoreBusy]: the store's lock or connection was not taken in time;
//     nothing was stored. A COMMIT whose outcome is unknown is an unnamed
//     error: repeat the same pair, or get-delivery, to learn the Result.
//
// With Force true, an accepted send, or a repeat of an owned pair, then makes
// its own force attempt, as ForceDelivery does, and its result adds that
// attempt's force_result (SendKeysResult.Force) beside the Message's Result;
// a refused send forces nothing, each repeat forces again, and a repeat whose
// target's record was deleted gets a stored refused force, reason
// record_deleted. The newly accepted Message's ordinary wake waits until the
// force has had its turn. A force that fails after the Message was accepted
// or its pair repeated returns [ErrSendAcceptedForceFailed], never a refusal
// or ErrStoreBusy. The populated SendKeysResult is returned beside the error;
// [ErrDetails] returns [SendAcceptedForceFailedDetails] with that accepted
// Result. Never send the Message as new to recover this error. A force already
// stored keeps its ownership, deadline and recovery. Any other accepted send
// or repeat to a Covered Agent also finishes the agent's force whose call
// never reached its end.
//
// Nondeterminism: the relay guard depends on the clock and on whether each
// relay hook, and a pane answer's sender, runs; pending or fresh waiting Claude
// readiness on the terminal's raw mode and the launch's SessionStart; fallback
// submission observation on the owned hooks arriving within the call's budget.
func (c *Client) SendKeys(params SendKeysParams) (SendKeysResult, error) {
	return c.SendKeysContext(context.Background(), params)
}

// SendKeysContext carries cancellation and the context's deadline through
// pending or fresh waiting Claude fallback's readiness wait (not_started with
// nothing typed), input admission, intent commits and paced Claude
// typing's pauses and between-piece checks (not_started before the first piece,
// partial_input_unconfirmed after one), pending fallback and waiting ordinary
// Codex hook observation, and fresh Claude text-plus-Enter turn-start
// observation (submission remains
// unknown after input). Fresh no_enter has readiness but no submission
// observation; a key Enter retains its transport-only result. Other errors
// keep their existing classifications. A begun transport can still be
// ambiguous; it is never retried here. See [SendKeys] and its caller-contract
// link.
func (c *Client) SendKeysContext(ctx context.Context, params SendKeysParams) (SendKeysResult, error) {
	if err := c.checkClosed(); err != nil {
		return SendKeysResult{}, err
	}
	if params.InstanceID == "" {
		return SendKeysResult{}, fmt.Errorf("%w: send-keys: instance_id is required", ErrInvalidFlags)
	}

	// The relay view is the Client's own: its clock (c.now), start-time
	// reader, pid namespace and the configured effective relay window. A pane
	// answer's sender is this process (c.paneSelf), and an intent whose
	// sender cannot be checked counts as in progress for the configured tmux
	// action timeout plus the pipe-close wait plus 2 s. The caller identity
	// is collected inside agent-director, never from caller-asserted params
	// (SR-5.2), once per call by sendKeys.
	env := c.sendKeysEnv()
	env.Context = ctx
	facts, result, err := sendKeys(c.st.WithContext(ctx), c.tmuxClient, env, params)
	// Exactly one ad.send_keys.called per call past the closed and ID checks, on
	// every outcome (SR-7.4, SR-5.2), fail-open.
	emitSendKeysCalled(params, facts, err)
	return result, err
}

// sendKeysEnv is the SendKeysEnv of the Client's send-keys and
// record-pane-answer calls.
func (c *Client) sendKeysEnv() SendKeysEnv {
	return SendKeysEnv{
		Relay:      c.relayView(),
		Self:       c.paneSelf,
		IntentHold: paneIntentHold(c.cfg.Tmux),
		Sleep:      c.sleep,
	}
}
