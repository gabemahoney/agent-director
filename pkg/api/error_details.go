package api

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/gabemahoney/agent-director/internal/launchenv"
	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/spawn"
)

// DetailedError is a verb error that carries err_details: an object of the
// facts a caller needs to act on the refusal, as fields (b.146 rule 15,
// decision 8 A), so no caller has to parse the English description. Err is
// the error itself: its chain holds the catalogued sentinel (errors.Is
// matches through DetailedError), or none for an unnamed error (ErrInternal),
// and its text is the description. Details is the err_details object, one of
// RelayFallenBackDetails, PaneAnswerInProgressDetails, ClaimTooSoonDetails,
// PaneChangedDetails, PaneKeySentDetails, DialogMaybeOpenDetails,
// PauseTimeoutDetails, TooManyIdsDetails, InvalidNotesDetails, RowChangedDetails,
// CantSendDetails,
// SendAcceptedForceFailedDetails, NotPausableDetails, NotResumableDetails,
// ResumeFromDetails, ResumeFromMismatchDetails, SessionInUseDetails,
// AgentSettingRefusedDetails or LaunchPreparationDetails.
// A delegated resume retains the recipient's raw details, including unknown
// fields and explicit null.
//
// The CLI writes Details as the error envelope's err_details key, the MCP
// server as its error data's err_details, and the TypeScript client exposes
// it as the error's errDetails. The key is optional: an error without details
// has none, and a caller that does not know the key ignores it.
type DetailedError struct {
	// Err is the error: its chain holds the catalogued sentinel.
	Err error
	// Details is the err_details object.
	Details any
}

// Error returns Err's text: the error's description.
func (e *DetailedError) Error() string { return e.Err.Error() }

// Unwrap returns Err, so errors.Is and errors.As see the sentinel.
func (e *DetailedError) Unwrap() error { return e.Err }

// ErrDetails returns err's err_details object. Raw delegated details take
// precedence, then the first DetailedError in the chain. Otherwise a shared
// HOME refusal returns {reason: no_home}; unrelated errors return nil.
func ErrDetails(err error) any {
	var remote *delegatedResumeError
	if errors.As(err, &remote) && len(remote.remote.Details) != 0 {
		return remote.remote.Details
	}
	var de *DetailedError
	if errors.As(err, &de) {
		return de.Details
	}
	if errors.Is(err, layout.ErrNoHome) {
		return struct {
			Reason string `json:"reason"`
		}{Reason: "no_home"}
	}
	return nil
}

// ResumeFromDetails identifies the Source of a Resume From refusal for
// ErrSpawnNotFound, ErrNoSessionId, ErrJsonlMissing, ErrJsonlNeverWritten or
// ErrAgentCapabilityUnsupported. Ordinary refusals carry no such details.
type ResumeFromDetails struct {
	ResumeFrom string `json:"resume_from"`
	// Cause is transcript_empty for an empty Source transcript; absent on every other Adoption Refusal.
	Cause string `json:"cause,omitempty"`
}

// ResumeFromMismatchDetails names only the differing launch context parts
// in agent, cwd, account_folder order. No paths or environment values appear.
type ResumeFromMismatchDetails struct {
	ResumeFrom string   `json:"resume_from"`
	Differs    []string `json:"differs"`
}

// AgentSettingRefusedDetails identifies a refused Template setting without
// exposing its value or the model.
type AgentSettingRefusedDetails struct {
	// Setting is the name of the refused setting.
	Setting string `json:"setting"`
	// Reason is unknown_value, not_accepted_by_model or acceptance_unknown.
	Reason string `json:"reason"`
}

func withAgentSettingDetails(err error) error {
	var refusal *spawn.AgentSettingError
	if !errors.As(err, &refusal) {
		return err
	}
	return &DetailedError{Err: err, Details: AgentSettingRefusedDetails{
		Setting: refusal.Setting, Reason: refusal.Reason,
	}}
}

// withLaunchPreparationDetails maps internal typed refusals at the API boundary
// to the shared DetailedError envelope, preserving any details already present.
func withLaunchPreparationDetails(err error) error {
	var detailed *DetailedError
	if err == nil || errors.As(err, &detailed) {
		return err
	}
	var adapter *launchenv.UnavailableError
	var cleanup *spawn.CodexGoalCleanupError
	var cause string
	switch {
	case errors.As(err, &adapter):
		cause = "launch_adapter_unavailable"
	case errors.As(err, &cleanup):
		cause = "goal_helper_cleanup_unverified"
	default:
		return err
	}
	return &DetailedError{Err: err, Details: LaunchPreparationDetails{Cause: cause}}
}

// LaunchPreparationDetails distinguishes ErrInternal's known launch refusals
// from an unknown delegated outcome. Neither refusal starts an agent.
type LaunchPreparationDetails struct {
	// Cause is launch_adapter_unavailable or goal_helper_cleanup_unverified.
	// Adapter availability requires an adapter-capable CLI image; unverified
	// cleanup requires checking for a remaining helper group before retrying.
	Cause string `json:"cause"`
}

// NotResumableDetails describes a covering runtime or Resume From refusal.
type NotResumableDetails struct {
	// Cause is covering_version_unavailable, covering_version_lacks_resume_from,
	// resume_from_changed or resume_from_launch_not_gone.
	Cause string `json:"cause"`
	// Provider identifies the recorded provider for the two covering causes.
	Provider string `json:"provider,omitempty"`
	// ResumeFrom identifies the Source for all but covering_version_unavailable.
	ResumeFrom string `json:"resume_from,omitempty"`
}

// SessionInUseDetails is ErrSessionInUse's err_details from resume.
type SessionInUseDetails struct {
	// SessionID is the session the call would resume.
	SessionID string `json:"session_id"`
	// HolderInstanceID is the first other live holder by instance id.
	HolderInstanceID string `json:"holder_instance_id"`
	// HolderState is the holder's raw live state at the check, pending included.
	HolderState string `json:"holder_state"`
	// ResumeFrom identifies the Source only when claiming its session.
	ResumeFrom string `json:"resume_from,omitempty"`
}

// TooManyIdsDetails is ErrTooManyIds's err_details from get-many.
type TooManyIdsDetails struct {
	// IdCap is the maximum number of ids the Client accepts in one call.
	IdCap int `json:"id_cap"`
}

// InvalidNotesDetails is ErrInvalidNotes's err_details.
type InvalidNotesDetails struct {
	// Rule is invalid_utf8, nul_byte or too_long, checked in that order.
	Rule string `json:"rule"`
	// LimitBytes is always 1024, including for encoding and NUL refusals.
	LimitBytes int `json:"limit_bytes"`
}

// RowChangedDetails is ErrRowChanged's err_details: the row's current version
// and raw lifecycle state. A stale guard sent no input and killed nothing.
type RowChangedDetails struct {
	// RowVersion is the row's current opaque version.
	RowVersion int64 `json:"row_version"`
	// State is the row's current raw lifecycle state.
	State string `json:"state"`
}

// CantSendDetails is ErrCantSend's err_details (SR-9.4): the refusal's class
// (always cant_send), its reason, whether the same Message may be sent again
// as a new send, and with what. Limit is the exceeded limit (SR-1.6) and
// Result an id_conflict's owner Result (SR-1.2); both are omitted when the
// reason has none.
type CantSendDetails struct {
	// Class is cant_send.
	Class string `json:"class"`
	// Reason is the machine-readable refusal reason, such as
	// agent_not_covered.
	Reason string `json:"reason"`
	// ResendSafe is true when the Message was not sent and a new send may
	// carry it.
	ResendSafe bool `json:"resend_safe"`
	// RetryWith is the call that can succeed instead: new_send for a
	// retryable refusal (agent_not_covered: the same call without busy-send
	// options; steer_unsupported, held_count, held_bytes and id_conflict: a
	// new send, changed or later), none otherwise.
	RetryWith string `json:"retry_with"`
	// Limit is the exceeded limit's actual and allowed values.
	Limit *CantSendLimit `json:"limit,omitempty"`
	// Result is the owner's Result of a conflicting pair.
	Result *DeliveryResult `json:"result,omitempty"`
}

// SendAcceptedForceFailedDetails is ErrSendAcceptedForceFailed's err_details:
// the exact accepted Message Result, without a force outcome. Any force
// stored before the failure retains its own authority and recovery.
type SendAcceptedForceFailedDetails struct {
	// Result is the exact accepted Message Result, without a force outcome.
	Result DeliveryResult `json:"result"`
}

// CantSendLimit is a refused send's exceeded limit (SR-1.6).
type CantSendLimit struct {
	// Actual is the refused value.
	Actual int64 `json:"actual"`
	// Allowed is the published limit.
	Allowed int64 `json:"allowed"`
}

// NotPausableDetails is ErrSpawnNotPausable's err_details when pause refuses
// only_if_waiting (SR-6.5, SR-9.2), with cause agent_not_covered for a row
// whose published current Launch is recorded not_covered (nothing was ended),
// not_waiting for a covered row whose raw lifecycle state is not waiting
// (ObservedState holds it) and turn_pending for one with a turn pending (each
// changing nothing); when a pause claim standing on the covered Launch
// answers a pause with either option value, nothing signalled:
// pause_in_progress (its pause is within its deadline), pause_uncertain (past
// that deadline, its signal intent has no recorded outcome; or its recorded
// failure has no cause) or
// the cause its pause recorded (exit_uncertain with signal_sent true, or a
// failure's cause, signal_sent omitted); or when keyless pause of a covered
// row could not establish resumable keyless shutdown (SR-6.4):
// agent_process_unverifiable, launch_changed, signal_unsupported,
// signal_uncertain, exit_uncertain (the signal was sent and exit was not
// verified within the pause budget: uncertain, never success),
// budget_exhausted (the pause budget ran out at a store read or write, or
// just before the signal; signal_sent says whether it was sent, and is
// omitted when the budget ran out while the signal's result was not known),
// or, after the agent's verified exit, owned_process_running,
// owned_process_unverifiable or destination_unfenced (an owned issuer of its
// Launch may still emit, so exclusion is not established). A pause that
// sends no signal because its agent's exit is already known (its claim ended,
// or stands with paused recorded) or, with only_if_waiting, its Launch ended
// with no claim also gives owned_process_running, signal_sent false, when the
// recorded agent itself still runs at the deadline.
// Busy uncovered Codex signal pause uses the same agent_process_unverifiable,
// launch_changed, signal_unsupported, signal_uncertain, exit_uncertain and
// budget_exhausted causes and signal facts, without covered Launch exclusion.
type NotPausableDetails struct {
	// Cause is the machine-readable cause.
	Cause string `json:"cause"`
	// SignalSent is keyless pause's own fact: whether its SIGTERM was sent.
	// It is absent when that is not known (signal_uncertain, budget_exhausted
	// while the signal's result was not returned, and a recorded failure
	// replayed: a signal intent proves no signal), and for an
	// only_if_waiting refusal and a standing claim's in-progress or uncertain
	// answer, which send nothing. A replayed exit_uncertain has it true.
	SignalSent *bool `json:"signal_sent,omitempty"`
	// ObservedState is the row's raw lifecycle state the claim transaction
	// observed, for cause not_waiting only.
	ObservedState string `json:"observed_state,omitempty"`
}

// PauseTimeoutDetails is ErrPauseTimeout's err_details after pause sent the
// exit keys but did not observe ended before its deadline. It requires a
// caller that can inspect the session to decide what to do before more input
// is sent. It does not establish that a prompt is open or why exit is delayed.
type PauseTimeoutDetails struct {
	// InspectionRequired is true: pass this outcome up to a caller that can
	// inspect the session and decide how to continue; do not retry blindly.
	InspectionRequired bool `json:"inspection_required"`
	// ExitKeysSent is true: tmux accepted /exit and Enter, not proof that the
	// agent consumed the command or exited.
	ExitKeysSent bool `json:"exit_keys_sent"`
	// ExitConfirmed is false: pause did not observe the row reach ended.
	ExitConfirmed bool `json:"exit_confirmed"`
	// RowState is the last raw state read, not a judgement about the pane.
	RowState string `json:"row_state"`
}

// RelayFallenBackDetails is ErrRelayFallenBack's err_details (b.146 rule 15),
// from decide, send-keys and pause: the request that fell back, with the same
// fields get-permission and get's permission_requests give it (its delivery
// facts at the refusal, pane_answer none or intent), the Spawn's state, and
// every other request of the Spawn that still awaits an answer.
type RelayFallenBackDetails struct {
	PermissionRequestInfo
	// State is the Spawn's state when the refusal was made.
	State string `json:"state"`
	// OpenRequests is every other request of the Spawn that still awaits an
	// answer (not acked, not answered at the pane, not closed), oldest first;
	// [] when none, and null when they could not be read.
	OpenRequests []OpenRequestFacts `json:"open_requests"`
}

// OpenRequestFacts is one entry of RelayFallenBackDetails.OpenRequests: an
// open request of the Spawn other than the one refused, with its delivery
// state, whether its relay hook runs (true, false, or null when it cannot be
// checked) and its pane_answer.
type OpenRequestFacts struct {
	// RequestToken is the request's token.
	RequestToken string `json:"request_token"`
	// ToolName is the tool the request asks for.
	ToolName string `json:"tool_name"`
	// RequestedAt is when the request was recorded.
	RequestedAt time.Time `json:"requested_at"`
	// Delivery is its delivery state (delivered, not_confirmed or
	// fallen_back).
	Delivery string `json:"delivery"`
	// HookAlive is whether its relay hook runs; null when it cannot be
	// checked.
	HookAlive *bool `json:"hook_alive"`
	// PaneAnswer is its pane_answer (none or intent on an open request).
	PaneAnswer string `json:"pane_answer"`
}

// DialogMaybeOpenDetails is ErrDialogMaybeOpen's err_details (b.146 step 2c,
// in decision 8's shape), from send-keys and pause: the oldest request of the
// Spawn that holds the dialog (no hook of the agent has proven it gone, less a
// Cursor request of an earlier launch; PermissionRow.HoldsDialog), with the
// same fields get's unproven_requests give it (its delivery facts at the
// refusal: how agent-director's records say it closed, delivery and
// pane_answer, and since when, unproven_since), the Spawn's state, and every
// other request of the Spawn that holds the dialog.
type DialogMaybeOpenDetails struct {
	PermissionRequestInfo
	// State is the Spawn's state when the refusal was made.
	State string `json:"state"`
	// UnprovenRequests is every other request of the Spawn that holds the
	// dialog (not proven gone, less a Cursor request of an earlier launch),
	// oldest first, with the same fields; [] when none.
	UnprovenRequests []PermissionRequestInfo `json:"unproven_requests"`
}

// PaneAnswerInProgressDetails is ErrPaneAnswerInProgress's err_details
// (b.146 problem 2): the request whose pane answer through send-keys is still
// being sent, the verdict that answer claims, when its intent was written,
// and whether its sender process runs (true; null when it cannot be checked,
// in which case the intent counts as in progress until not_before).
type PaneAnswerInProgressDetails struct {
	// RequestToken is the request's token.
	RequestToken string `json:"request_token"`
	// PaneAs is the verdict the pane answer in progress claims.
	PaneAs string `json:"pane_as"`
	// PaneIntentAt is when that pane answer's intent was written.
	PaneIntentAt time.Time `json:"pane_intent_at"`
	// SenderAlive is true when its sender process runs; null when it cannot
	// be checked.
	SenderAlive *bool `json:"sender_alive"`
	// NotBefore is, when the sender cannot be checked, the time the intent
	// stops counting as in progress; null otherwise.
	NotBefore *time.Time `json:"not_before"`
}

// ClaimTooSoonDetails is ErrClaimTooSoon's err_details (b.146 rule 13): the
// request, whether its relay hook runs (true, false, or null when it cannot
// be checked), when a reader first found it gone (null when not yet), and the
// earliest time record-pane-answer can accept a record for it: hook_gone_at
// plus 2 s once the hook is gone; for a hook that cannot be checked (or a
// request recorded before schema v7), its confirm_by plus 2 s while it may
// still answer, and afterwards whenever that is earlier than hook_gone_at plus
// 2 s; null only while the hook is seen running.
type ClaimTooSoonDetails struct {
	// RequestToken is the request's token.
	RequestToken string `json:"request_token"`
	// HookAlive is whether its relay hook runs; null when it cannot be
	// checked.
	HookAlive *bool `json:"hook_alive"`
	// HookGoneAt is when a reader first found its relay hook gone; null when
	// none has.
	HookGoneAt *time.Time `json:"hook_gone_at"`
	// NotBefore is the earliest time a record can be accepted; null while the
	// relay hook is seen running.
	NotBefore *time.Time `json:"not_before"`
}

// PaneKeySentDetails is the err_details of a pane answer through send-keys
// whose one key was sent but whose last write, pane_answer sent, failed
// (b.146 rule 8): an unnamed error (ErrInternal), told by these details from
// one that sent nothing. The request still reads pane_answer intent; the
// caller reads the pane before anything else is sent to it, and closes the
// request with record-pane-answer if the pane shows it answered.
type PaneKeySentDetails struct {
	// KeySent is true: the pane answer's key was sent to the agent's pane.
	KeySent bool `json:"key_sent"`
	// RequestToken is the request the pane answer named.
	RequestToken string `json:"request_token"`
}

// SubmissionUnconfirmedDetails reports delivery or dispatch facts for native,
// manual, permission-pane and pause input and its cleanup, refused or failed
// Codex fallback paste, pending ordinary or fresh waiting Claude fallback text
// refused before input (not_started, including no_enter and cancellation),
// failed bounded hook observation for pending Codex/Claude fallback with Enter
// or ordinary fallback text plus Enter to a Codex row first read waiting,
// fresh Claude text plus Enter without an owned turn start, or a Cursor
// submission its gateway refused. Waiting Codex no_enter, key, pane-hash,
// Enter-only and answer operations do not gain this hook-observation envelope.
// See [SendKeys] and its caller-contract link for scope.
// Outcome is not_started, partial_input_unconfirmed, submission_unconfirmed
// or gateway_refused (KeysSent and EnterMayHaveBeenSent true, Phase
// enter_attempted, Reason the gateway's recorded reason; nothing
// reached Cursor), or empty for a failed hook observation.
// Attempted input is never relabeled not_started. Other call errors retain
// their existing classifications. RowState is the last raw state read, not a
// synthetic state or proof that the prompt remains unsubmitted.
type SubmissionUnconfirmedDetails struct {
	// RequestID identifies the native attempt when one was recorded.
	RequestID string `json:"request_id,omitempty"`
	// Outcome classifies delivery or dispatch; empty selects legacy fallback details.
	Outcome string `json:"outcome"`
	// Phase is the attempt or dispatch phase reported by this call, not proof of persistence.
	Phase string `json:"phase"`
	// BytesAttempted counts text bytes that may have been sent, not received bytes.
	BytesAttempted int `json:"bytes_attempted"`
	// EnterMayHaveBeenSent records possible Enter dispatch, not submission proof.
	EnterMayHaveBeenSent bool `json:"enter_may_have_been_sent"`
	// LastQueue is the last observed terminal input-queue length, if available.
	LastQueue *int `json:"last_queue,omitempty"`
	// Reason explains why the call could not confirm submission.
	Reason string `json:"reason"`
	// KeysSent means input was attempted and may have reached the pane.
	KeysSent bool `json:"keys_sent"`

	// SubmissionConfirmed is false: the applicable submission evidence is
	// unavailable or, for gateway_refused, shows the gateway refused it.
	SubmissionConfirmed bool `json:"submission_confirmed"`

	// RowState is the last raw state read, not proof of submission or its absence.
	RowState string `json:"row_state"`
}

// MarshalJSON preserves the three-field payload for failed legacy fallback
// observation, including a fresh Claude turn start, when Outcome is empty.
// Nonempty native, fallback or Cursor gateway outcomes retain every required
// field, including zero bytes and false Enter.
func (d SubmissionUnconfirmedDetails) MarshalJSON() ([]byte, error) {
	if d.Outcome == "" {
		return json.Marshal(struct {
			KeysSent            bool   `json:"keys_sent"`
			SubmissionConfirmed bool   `json:"submission_confirmed"`
			RowState            string `json:"row_state"`
		}{d.KeysSent, d.SubmissionConfirmed, d.RowState})
	}
	type nativeDetails SubmissionUnconfirmedDetails
	return json.Marshal(nativeDetails(d))
}

// PaneChangedDetails is ErrPaneChanged's err_details (b.146 rule 7): the
// number of trailing pane lines captured and compared (n_lines), and the
// request named, if any. It never carries the pane's new hash: a caller reads
// the pane again (read-pane) before it retries.
type PaneChangedDetails struct {
	// NLines is the number of trailing pane lines captured and compared.
	NLines int `json:"n_lines"`
	// RequestToken is the request the call named; omitted for a plain
	// send-keys.
	RequestToken string `json:"request_token,omitempty"`
}
