package api

import "errors"

// ErrClientClosed is returned by verb methods when they are called on a
// Client whose Close method has already been invoked. Callers should use
// errors.Is to detect it.
var ErrClientClosed = errors.New("api: client is closed")

// Verb-surface error sentinels per SRD §13.1. These sentinels MUST have a
// matching entry in pkg/api/errnames.Catalog. Coherence is enforced by the
// catalog test in pkg/api/errnames/catalog_test.go (Task 6, subtask ib).
// Adding a sentinel here without a Catalog entry will cause the doc-drift
// CI gate to diverge and the full test suite to fail.
//
// Note: pkg/api cannot import pkg/api/errnames (that would create a cycle
// since errnames imports pkg/api). The dependency direction is
// pkg/api/errnames → pkg/api. Coherence is runtime-tested, not static.

// ErrSpawnNotInteractive is returned by interactive verbs (send-keys, and
// any future verb that drives the agent's input) when the row cannot take
// keys. send-keys types into waiting, working, ask_user and check_permission
// rows. pending is a launch (spawn, reuse or resume) in progress whose agent
// has not reported in yet (a resumed row included); it may be loading or at
// a startup prompt. State guards also apply to ordinary request reconciliation.
// send-keys returns this error for:
//   - a finished row (ended or missing), with or without allow_pending;
//   - a pending row without allow_pending;
//   - a pending row with allow_pending whose launch start or launch token is
//     absent or unreadable, before any tmux call;
//   - a pending row with allow_pending whose lookup found only a session not
//     started by the row's current launch ("not this launch's session").
//
// With allow_pending, keys reach a pending row only in a session started by
// its current launch (SR-7.1, SR-18.14, SR-22.8).
var ErrSpawnNotInteractive = errors.New("ErrSpawnNotInteractive")

// ErrRowChanged means if_row_version differs from the current row version.
// Nothing was sent or killed. Its err_details (RowChangedDetails) carries
// the current row_version and raw state, including for a finished row.
var ErrRowChanged = errors.New("ErrRowChanged")

// ErrSubmissionUnconfirmed means ordinary delivery was refused or remains
// unconfirmed, or manual, permission-pane or pause dispatch or input cleanup
// could not confirm its outcome. SubmissionUnconfirmedDetails distinguishes
// not_started, partial_input_unconfirmed and submission_unconfirmed for native
// delivery, Codex fallback paste and that dispatch; not_started for pending
// ordinary or fresh waiting Claude fallback text refused before input by
// readiness or preparation checks (cancellation or missing PaneTerminalTmux
// included); and gateway_refused for a Cursor row's gateway refusing input.
// Fresh Claude readiness includes no_enter; only text plus Enter observes an
// owned turn start on the same launch and session. See [SendKeys] and its
// caller-contract link for freshness, timing and recovery. Native delivery
// requires durable exact transcript proof. Bounded hook observation covers
// pending Codex/Claude fallback with Enter and ordinary fallback text plus
// Enter to a Codex row first read waiting. Waiting Codex no_enter, key,
// pane-hash, Enter-only and answer operations retain their transport-only
// result. Fresh waiting Claude turn-start observation is also bounded. Failed
// hook or turn-start observation carries only KeysSent, SubmissionConfirmed
// and RowState.
// Other validation, guard, transport and cleanup errors keep their existing
// classifications. Attempted input is never relabeled not_started; partial or
// uncertain input may still submit later. Never replay text or Enter
// automatically.
// Only native attempts support passive reconciliation by repeating the original
// delivery_request_id after the state, relay, dialog and ordinary-Codex error
// guards pass. An errored Codex row returns ErrCodexTurnErrored instead of
// reconciling. For fallback, inspect hook-derived get or status and escalate
// if submission remains unknown.
//
// gateway_refused means a Cursor row's gateway recorded that it refused the
// submission the call's Enter made (b.bqd): nothing reached Cursor and the
// gateway discarded the text, so the text is not pending. Read the pane and
// get, answer or clear what holds the input before sending again, or kill and
// resume the row.
var ErrSubmissionUnconfirmed = errors.New("ErrSubmissionUnconfirmed")

// ErrDeliveryUnsupported means a non-Claude launch or Template states delivery.
// Only Claude accepts busy_send or typed. Remove delivery from every stated
// source: the call and/or Template. It carries no err_details.
var ErrDeliveryUnsupported = errors.New("ErrDeliveryUnsupported")

// ErrDeliveryMissing means a Claude launch or named-Claude Template has no
// delivery setting. State delivery as busy_send or typed in the Template or
// on the call; a resume with no Template on record needs it on the call.
// Nothing was written or launched. It carries no err_details.
var ErrDeliveryMissing = errors.New("ErrDeliveryMissing")

// ErrCantSend is a busy-send refusal (SR-9.4): nothing was stored, sent or
// typed. Its err_details (CantSendDetails) carry class cant_send, the
// machine-readable reason, resend_safe and retry_with. Reason
// agent_not_covered (SR-9.2) answers send-keys naming send_mode,
// confirmed_delivery, caller_uuid or force, and spawn, reuse, resume or
// make-template setting an Agent Default or confirm_from_transcripts, when
// busy send does not cover the Launch the option applies to: send-keys' row's
// published current Launch (its recorded coverage); a resumed Launch (the
// conversation's recorded coverage, raised by the agent kind); and a spawn's,
// reuse's or named-agent template's new Launch (the resolved agent's).
// resend_safe is true and retry_with new_send (the same call without those
// options can succeed). It follows malformed-parameter validation and
// precedes every other cant_send reason.
var ErrCantSend = errors.New("ErrCantSend")

// ErrSendAcceptedForceFailed means a covered send's Message was accepted or
// its pair repeated, but its separate force step failed. Its err_details
// (SendAcceptedForceFailedDetails) carry the accepted Result. Do not send the
// Message as new. This error says nothing about whether a force was stored;
// a real force stored before the failure keeps its deadline and recovery.
var ErrSendAcceptedForceFailed = errors.New("ErrSendAcceptedForceFailed")

// ErrSpawnNotPausable is returned by the pause verb when the target
// Spawn's state is not pausable (SRD §9). With only_if_waiting false (the
// default), uncovered waiting rows use exit keys; busy uncovered Codex
// (working, ask_user, check_permission) uses identity-checked SIGTERM. Other
// uncovered live states reject. ended/missing give no-op success. Busy
// Codex gets NotPausableDetails when its signal shutdown cannot be verified.
// A row whose current Launch is recorded covered is paused keylessly in any
// live state (SR-6.4), and gets this error, with NotPausableDetails' cause,
// when its resumable keyless shutdown cannot be established.
// With only_if_waiting true, the coverage the row's published current Launch
// recorded decides first, in any state: not_covered returns this error with
// err_details (NotPausableDetails) cause agent_not_covered (SR-9.2), nothing
// ended; a Covered Agent not waiting gets cause not_waiting (with
// observed_state) and one with a turn pending turn_pending, nothing changed
// (SR-6.5). A pause of a Launch whose pause claim stands gets the claim's
// answer, nothing signalled: pause_in_progress, pause_uncertain, or the
// earlier pause's recorded exit_uncertain or failure replayed (Pause has the
// exceptions).
var ErrSpawnNotPausable = errors.New("ErrSpawnNotPausable")

// ErrSpawnNotDeletable is agent-director-admin delete's per-id refusal of a
// row whose published busy-send conversation is covered when positive exit
// evidence cannot be established for it (SR-6.3; sf-answer-2): an owned
// process of one of its Launches (the agent, or a hook or delivery job that
// may still emit) still runs or cannot be checked, or a hand-over is open on a
// route whose destination cannot be fenced. Nothing changed for that id: no
// row, custody, Result or Launch was written, and nothing was signalled. Its
// recovery on a live row is to end the agent (kill, then sweep) and retry the
// deletion; on a finished row, where kill is a no-op, to retry once its
// processes have exited (decision 16). An uncovered row is deleted
// unconditionally, as before.
var ErrSpawnNotDeletable = errors.New("ErrSpawnNotDeletable")

// ErrPauseTimeout is returned by the pause verb when the target Spawn
// did not transition to `ended` within `pause.timeout_seconds` after
// `/exit` and Enter keys were sent. Its PauseTimeoutDetails require session
// inspection and a caller's decision before more input, not an automatic
// retry. An exit prompt may be open, but no prompt or cause is proven.
var ErrPauseTimeout = errors.New("ErrPauseTimeout")

// ErrSpawnNotResumable is returned by the resume verb when the target
// Spawn's state is not `ended` or `missing`: resume applies only to a
// finished row. A live row is refused because its agent is running. A
// `pending` row is refused too: it is a launch (spawn, reuse or resume) in
// progress whose agent has not reported in, a resumed row included, and the
// description says when the launch began and that, if the launch was
// abandoned or failed, find-missing marks the row missing once the pending
// grace period has passed since its launch start. For a row with no session
// id (typically a spawn's or reuse's launch), whose resume once missing
// returns ErrNoSessionId, the description names the step after that: if get
// still shows no session id, spawn the id again, opting in to reuse
// (SpawnParams.ReuseFinished, --reuse-finished) and passing the row's agent
// (SpawnParams.Agent, --agent; the description names the row's recorded one),
// since there is no conversation to resume. For Claude, state delivery as
// busy_send or typed in the Template or on the call. Cursor instead preserves the
// original row and artifacts and starts a fresh unique instance with --agent
// cursor. It is also returned when resume
// loses a race: the row changed between resume's read and its move to
// `pending`, and nothing was written.
// For Resume From, NotResumableDetails identifies a Source whose launch
// cannot be shown gone, whose snapshot or exit evidence changed, or whose
// session the covering runtime cannot adopt.
// Before those local guards, a covered provider this runtime lacks delegates
// to a retained covering version. With none, NotResumableDetails carries cause
// covering_version_unavailable and provider; install a covering version and
// retry. That refusal changes nothing and launches nothing.
var ErrSpawnNotResumable = errors.New("ErrSpawnNotResumable")

// ErrResumeFromMismatch means the Source and Target have different launch
// contexts. ResumeFromMismatchDetails lists the differing parts.
var ErrResumeFromMismatch = errors.New("ErrResumeFromMismatch")

// ErrSessionInUse is returned by resume when another row in the same store
// currently records the session in pending, waiting, working, ask_user or
// check_permission. SessionInUseDetails identifies one observed holder.
// No row changed and no agent launched. Keep both rows; retry resume after
// the other row no longer records this session as live.
var ErrSessionInUse = errors.New("ErrSessionInUse")

// ErrNoSessionId is returned by resume when the selected row's current session_id
// is empty, typically when a launch never reported SessionStart. It takes
// precedence over transcript lookup even if older sessions are listed.
// Resume From identifies the Source in ResumeFromDetails.
// The following recovery applies to ordinary resume only.
// To recover, spawn again with the same id, opting in to reuse
// (SpawnParams.ReuseFinished) and passing the row's agent (SpawnParams.Agent,
// which get shows) to start a fresh conversation in the retained life.
// For Claude, state delivery as busy_send or typed in the Template or on the call.
// Cursor instead preserves the original row/session/transcript/artifacts and
// starts a fresh unique instance: from the intended project directory run
// agent-director spawn --agent cursor --cwd "$PWD", omitting instance_id.
// Older sessions remain listed for
// inspection only; resume never chooses them. An agent switch or
// switch back starts a new life with no memory of the earlier one.
var ErrNoSessionId = errors.New("ErrNoSessionId")

// ErrJsonlMissing is returned by resume when Claude's current-session paths
// fail, unless ErrJsonlNeverWritten applies, or a Codex row has no recorded
// path and has visible current-life history. Claude tries the recorded
// jsonl_path and a path recomputed from cwd, session_id and a usable absolute
// CLAUDE_CONFIG_DIR (otherwise ~/.claude). Codex with a nonempty recorded path
// delegates lookup to codex resume <session id> without statting the path;
// failure to load that session happens after launch, not as this error.
// Cursor instead validates its one saved protected
// gateway transcript and returns this error for a missing or unsafe reference;
// it never synthesizes a path or reads native storage. Cursor recovery can
// preserve the artifacts and spawn a new instance_id for a fresh conversation;
// Resume From identifies the Source in ResumeFromDetails and also returns
// this error for an empty Source transcript, with Cause transcript_empty;
// see docs/caller-contract.md#transcript-recovery for the check and its boundary.
// Other ordinary resume messages list only current-session attempts,
// with sources persisted and fallback; a Codex row with an empty recorded
// path and visible history has zero attempts and says that the current
// session has no recorded path. Older sessions are never tried, even when
// their transcripts exist. For ordinary resume only, the recovery is as follows.
// To recover, spawn again with the same id,
// opting in to reuse
// (SpawnParams.ReuseFinished) and passing the row's agent (SpawnParams.Agent,
// which get shows) for a fresh conversation in the retained life; older
// sessions remain listed for inspection only. For Claude, state delivery as
// busy_send or typed in the Template or on the call. An agent switch or switch back starts
// a new life with no memory of the earlier one.
var ErrJsonlMissing = errors.New("ErrJsonlMissing")

// ErrJsonlNeverWritten is returned by resume when a Claude or Codex row has a
// current session_id, an empty recorded jsonl_path and empty visible history;
// Claude's recomputed current-session path must also fail its stat check.
// Visible history is the current life's entries minus the entry for the
// row's current session id. Cursor uses ErrJsonlMissing for an
// unavailable protected reference. Listed older history makes a missing current
// transcript ErrJsonlMissing even if no older transcript exists on disk.
// Resume From identifies the Source in ResumeFromDetails.
// The following recovery applies to ordinary resume only.
// To recover, spawn again with the same id, opting in to reuse
// (SpawnParams.ReuseFinished) and passing the row's agent (SpawnParams.Agent,
// which get shows) for a fresh conversation in the retained life. An agent
// switch or switch back starts a new life with no memory of the earlier one.
// For Claude, state delivery as busy_send or typed in the Template or on the call.
var ErrJsonlNeverWritten = errors.New("ErrJsonlNeverWritten")

// ErrSendKeysWhileRelayed is returned by send-keys, plain or a pane answer
// (with a request token), and by waiting uncovered pause, held as a plain send-keys
// (b.zdz), while a relay hook of the Spawn may still answer its request
// (b.146 rule 7): the relay owns that answer, and keys typed now would race
// it. A relay hook may still answer while its process runs (judged by
// pid, start time and pid namespace, b.146 rule 14), or, when its process
// cannot be checked, until its request's confirm_by (its kill instant plus a
// 2 s reserve); a request recorded before schema v7 holds by its relay window,
// as before. A request whose relay hook acked its verdict holds only while the
// hook process is seen running (it is writing the verdict to Claude Code). A
// request that is closed (acked and its hook gone, answered at the pane, or
// closed with its Spawn) never holds.
// A Cursor request proven gone at its turn's end is excluded from the
// row-wide relay and fallback holds of send-keys without a request token and
// waiting uncovered pause. A pane answer naming that request still receives this error while
// its delivery is not_confirmed; do not answer or decide a proven-gone request.
//
// For a row-wide refusal, its message names the request holding the guard —
// one still awaiting an answer in preference to an acked one, then the oldest.
// It states no release time (b.ah6). For an undecided request it advises
// answering it with decide. For one whose verdict is recorded it says the
// relay hook may still be delivering it and advises retrying later ("retry
// send-keys later" from send-keys, "retry later" from pause): decide on it
// would return ErrAlreadyDecided.
//
// The guard holds for no time window beyond the relay hook's own, and has no
// zero-rows rule: the relay hook records its request and the Spawn's move to
// check_permission in one transaction (b.146 rule 1). It reads requests of a
// Spawn with relay_mode on in every live state, not only check_permission: a
// Spawn can read waiting, working or ask_user while a request is still open.
var ErrSendKeysWhileRelayed = errors.New("ErrSendKeysWhileRelayed")

// ErrPaneChanged is returned by send-keys and record-pane-answer given
// expect_pane_sha256 when the agent's pane, captured with the same n_lines
// and with ANSI stripped as read-pane gives it by default, no longer has that
// SHA-256 (b.146 rules 7, 8 and 13): its bytes changed since the caller read
// it. The comparison is byte equality; agent-director does not look at what
// the bytes say. Nothing was sent or recorded. The error does not carry the
// new hash: read the pane again (read-pane) and decide on what it shows
// before any retry. Its err_details (PaneChangedDetails) give n_lines.
var ErrPaneChanged = errors.New("ErrPaneChanged")

// ErrDialogMaybeOpen is returned by a plain send-keys (no request token)
// without expect_pane_sha256, and by waiting uncovered pause, which types `/exit` and Enter as
// such a send-keys would (b.zdz), while a permission request of the Spawn
// holds the dialog (PermissionRow.HoldsDialog): it is not proven gone (b.146
// step 2c), so no hook of the agent has shown its dialog gone, the dialog may
// still be on the pane, and typed keys, an Enter above all, would land on it;
// and it is not a Cursor request of an earlier launch. A request is proven
// gone, on a Cursor row, by the gateway's validated completed or failed
// update of its exact tool_use_id under the launch that admitted it (no
// Claude or Codex request carries a tool_use_id, so no tool-ran proof
// applies to one; b.wbs), by a turn end under the turn_end rule (the main
// agent's for a request with no agent_id; on a Claude row, a subagent's
// SubagentStop for that subagent's requests; store.ProvenGoneTurnEnd; the
// proven_gone_how field of get-permission gives which hooks prove it and
// which requests they cover), or, on a non-Cursor row, by its Spawn's end
// (marked missing, ended, or resumed). agent-director's own records prove nothing: a
// request whose relay hook acked its verdict (delivery delivered), one
// answered at the pane through send-keys, and one closed with
// record-pane-answer all keep holding until then. A Cursor request stops
// holding, without being proven gone, once a resume replaces the launch that
// admitted it. The refusals for a relay hook that may still answer
// (ErrSendKeysWhileRelayed) and a fallen-back request (ErrRelayFallenBack)
// come first. A plain send-keys whose expect_pane_sha256 matches the pane as
// captured now is not refused with it (a mismatch is ErrPaneChanged). Waiting
// uncovered Pause takes no pane hash: a caller that has read the pane and answered any dialog
// on it types `/exit` with such a send-keys, or kills the Spawn. Nothing was
// sent. Its err_details (DialogMaybeOpenDetails) give the oldest such request
// with its delivery facts, pane_answer and unproven_since, the Spawn's state
// and the Spawn's other requests that hold the dialog.
var ErrDialogMaybeOpen = errors.New("ErrDialogMaybeOpen")

// ErrCodexTurnErrored refuses ordinary nonempty Codex text plus Enter while
// the latest observed rollout task boundary is a task_complete with
// payload.error present.
// Nothing was sent. Inspect read-pane; answer menus with Key, or pass that
// read's ExpectPaneSHA256 for intentional text. All other guards still apply.
var ErrCodexTurnErrored = errors.New("ErrCodexTurnErrored")

// ErrPaneAnswerInProgress is returned by send-keys with a request token, and
// by record-pane-answer, while another pane answer through send-keys on that
// request is still being sent (b.146 problem 2): its intent is recorded
// (pane_answer intent) and its sender process runs (pid, start time and pid
// namespace, b.146 rule 14), or, when the sender cannot be checked, the
// intent is younger than the tmux action timeout plus the pipe-close wait
// plus 2 s. It keeps a double click from typing two answers, the second
// landing on the next dialog or in the chat. Nothing was sent or recorded.
// Once that sender has ended (its call recorded sent, or ended without it and
// released the intent, or the process died), a retry with a fresh pane hash
// is accepted. Its err_details (PaneAnswerInProgressDetails) give the
// request, the claimed verdict, when the intent was written, whether the
// sender runs and, when it cannot be checked, not_before.
var ErrPaneAnswerInProgress = errors.New("ErrPaneAnswerInProgress")

// ErrClaimTooSoon is returned by record-pane-answer when the request's relay
// hook has not been gone for at least 2 s (b.146 rule 13, decision 5). Codex
// draws its dialog after the hook ends, so an immediate pane read may miss it.
// Claude Code shows its dialog while the hook runs; this wait only delays a
// valid claim there. Cursor has no per-request hook and waits from confirm_by
// plus 2 s, though its choice can already be on the pane during the relay
// window. For hook-based requests, the wait is measured from
// the request's hook_gone_at, when a reader first found the hook gone (a
// request with none yet gets it written now), or, when the hook cannot be
// checked (or the request was recorded before schema v7) and its confirm_by
// is earlier, from confirm_by: such a hook is gone by then at the latest. It
// is also returned while the relay hook may still answer the request (its
// process runs, or cannot be checked and its confirm_by has not passed).
// Nothing was recorded. Its err_details (ClaimTooSoonDetails) give
// not_before, the earliest time a record can be accepted (null only while the
// hook is seen running).
var ErrClaimTooSoon = errors.New("ErrClaimTooSoon")

// ErrInvalidFlags is returned when CLI arguments or parameters fail basic
// validation. It has four sources:
//   - CLI argument checking: an unknown flag, a missing required flag, an
//     invalid flag value (empty string, unrecognised enum member, etc.), or
//     words left after parsing a flag-only verb's flags, or spawn agent
//     arguments not preceded by --. The handlers in cmd/agent-director/*.go
//     write its name as a string literal in the JSON error envelope via
//     writeApiErrorAndDispatch("ErrInvalidFlags", …).
//   - MCP argument checking, for every tool, before anything runs
//     (internal/mcp): an `arguments` key that is not one of the verb's
//     manifest param names (an old dashed name such as reuse-finished
//     included), refused before anything is decoded, with a description
//     naming the unknown key(s) and listing the valid param names (b.c4u);
//     an `arguments` value that is not a JSON object, or a param value of
//     the wrong JSON type, with a description naming the param and its
//     expected type, such as "an integer" or "an array of strings" (b.ewa);
//     and a `label` entry that is not key=value (spawn, make_template) or
//     an `older_than` that is in neither duration form, has a leading + or
//     -, or whose day count is above 106751 (expire), with a description
//     naming the param and the expected form (b.anw, b.hxn, b.sgw, b.c4n).
//   - The shared verb layer, for verb-specific input checks (see each
//     Client method's Errors list): the Client methods Decide, Status, Get,
//     SendKeys (including SendKeysContext), ReadPane, Kill, Pause, Resume
//     and ListSubagents refuse an empty instance_id before any store read
//     or side effect. The CLI refuses it at flag parsing first. Other causes
//     include spawn, resume and send-keys for a send_mode other than wait_turn
//     or steer_turn, and
//     send-keys for a caller_uuid that is not a hyphenated hexadecimal UUID;
//     force-delivery for an empty instance id;
//     get-force for a force_id and get-delivery for a caller_uuid that is not
//     one, or an empty or non-UTF-8 delivery_request_id (SR-1.3);
//     runSpawn returns it (wrapped) when an
//     explicit instance id contains an ASCII control character (0x00-0x1f or
//     0x7f) (SR-9.1), or a composed fresh/reused launch fails its size,
//     NUL or runtime-budget preflight, before launch files, pre-trust or row
//     writes (saved resume uses ErrTmuxSessionCreate instead);
//     ReadPane for a negative NLines and List for a negative
//     Limit, before anything is read (b.c4n); decide for a negative
//     max_wait_ms (DecideParams.MaxWaitMs, b.146 decision 9 B), which the CLI
//     refuses first; send-keys for a pane answer without as, key or
//     expect_pane_sha256 or with text, and for any other combination its
//     params do not allow (planSendKeys, b.146 rule 8); record-pane-answer
//     for a missing token, an as other than allow, deny or unknown, or a
//     missing or malformed hash (b.146 rule 13); get-many for no ids, an
//     empty id or a repeated id, before any agent is read.
//   - The exported Go function Expire, for a negative retentionDays or a
//     negative olderThan, before anything runs (b.f4v). Client.Expire passes
//     the configured retention, from 1 to config.MaxExpireRetentionDays, so
//     only a negative olderThan reaches the refusal through it; the CLI, MCP
//     and the TypeScript client never pass one, because they parse
//     older_than with ParseOlderThan, which refuses a negative value first
//     (the CLI flag-parse and MCP argument sources above).
//
// Manifest ErrorNames list verb-specific shared-layer refusals and selected
// CLI/MCP boundary errors, including this error for sweep, find-missing,
// expire, serve and trail-emit. Generic CLI flag parsing and MCP argument
// checking do not require every verb to list it.
// It stays in five-way coherence check 3's exceptions per SR-1.7; while a
// callable verb lists it, that listing already satisfies check 3, so the
// exception changes nothing.
var ErrInvalidFlags = errors.New("ErrInvalidFlags")

// ErrInvalidNotes is returned when Notes is invalid UTF-8, contains NUL or
// exceeds 1024 bytes. InvalidNotesDetails identifies the failed rule.
var ErrInvalidNotes = errors.New("ErrInvalidNotes")

// ErrTooManyIds is returned by get-many when the number of ids exceeds the
// configured Id Cap. TooManyIdsDetails carries that cap in err_details.
var ErrTooManyIds = errors.New("ErrTooManyIds")
