/**
 * Structural logger interface — mirrors the four conventional log levels.
 * All methods are optional; callers may pass any object that implements the
 * subset they care about (e.g., `console`).
 */
export interface Logger {
  debug?: (message: string, ...args: unknown[]) => void;
  info?: (message: string, ...args: unknown[]) => void;
  warn?: (message: string, ...args: unknown[]) => void;
  error?: (message: string, ...args: unknown[]) => void;
}

/**
 * Options accepted by the `Client` constructor.
 *
 * All fields are optional. When omitted, the installed CLI binary's own
 * three-tier default resolution applies (config.toml value, then the CLI's
 * hardcoded fallback such as `~/.config/agent-director/state.db`). The TS Client
 * does NOT provide a fallback; it forwards user input verbatim to keep the
 * CLI as the single source of truth for default resolution.
 *
 * `storePath`, `home` and `tmuxCommand` are forwarded verbatim; the TS Client
 * does no tilde expansion of its own. The CLI subprocess, which inherits this
 * process's environment, expands `~`: a bare `~` or a leading `~/` in `home`
 * against the inherited `HOME`, then bare `~` or leading `~/` in `storePath`
 * and `tmuxCommand` against the resulting `HOME`, which is `home` when set.
 * The CLI never resolves `~` against the passwd home. Inherited `HOME` must
 * be nonempty and absolute when no `home` option is set: unset, empty or
 * relative `HOME` refuses store-opening calls with `ErrStoreOpen` and
 * `errDetails.reason` equal to `"no_home"`. The `home` option must be nonempty
 * and absolute after tilde expansion; a relative option refuses every call
 * with `ErrInvalidFlags` before HOME changes. A `~` or `~/` `home` also needs
 * nonempty absolute inherited `HOME` to expand against, or rejects with
 * `ErrInvalidFlags`. An absolute `home` repairs unusable inherited `HOME`.
 * Other `storePath` and `tmuxCommand` values retain the CLI's path rules.
 * In `storePath`, `~user` and `~user/…` reject with `ErrInvalidFlags` before
 * the verb runs.
 *
 * An empty `storePath`, `home` or `tmuxCommand` is forwarded as given (e.g.
 * `--store-path ""`); the CLI rejects it on every verb call, which then
 * rejects with `ErrInvalidFlags`. It never falls back to the default.
 */
export interface ClientOptions {
  /**
   * Path to the SQLite store file. Forwarded verbatim as `--store-path` to the
   * CLI subprocess, which expands bare `~` or leading `~/` against the effective
   * HOME. Bare `~` names a directory and fails with `ErrStoreOpen`; `~user`
   * and `~user/…` fail with `ErrInvalidFlags`.
   *
   * When omitted, the CLI's three-tier default resolution applies:
   *   1. CLI flag (this field, when set) → 2. [store] db_path in
   *   ~/.config/agent-director/config.toml → 3. hardcoded fallback
   *   ~/.config/agent-director/state.db.
   *
   * The TS Client forwards the option unchanged.
   */
  storePath?: string;
  /**
   * Override the tmux binary. Forwarded verbatim as `--tmux-command` to the
   * CLI subprocess, which expands a bare `~` or a leading `~/`. When omitted,
   * the CLI looks up `tmux` on PATH.
   */
  tmuxCommand?: string;
  /**
   * Override HOME for the duration of every subprocess call this Client
   * issues. Forwarded verbatim as `--home` to the CLI subprocess, which
   * expands a bare `~` or a leading `~/` against nonempty absolute inherited
   * `HOME`. This option must be nonempty and absolute after expansion;
   * a relative option rejects every call with `ErrInvalidFlags` before HOME
   * changes. An absolute option repairs unusable inherited `HOME`.
   *
   * When omitted, inherited `HOME` must be nonempty and absolute for calls
   * that open the store. Unset, empty or relative `HOME` rejects those calls
   * with `ErrStoreOpen` and `errDetails.reason` equal to `"no_home"`. Set this
   * option to resolve `~/...` paths against a different home directory.
   */
  home?: string;
  /**
   * Whether a call that opens the store creates it when it does not exist.
   *
   * - Omitted: the CLI's default, which creates a missing store.
   * - `true`: a missing store is created (parent directories, file and
   *   schema) by the first call that opens it. No flag is forwarded, since
   *   this is the CLI's default.
   * - `false`: forwarded as `--create-if-missing false`. A call that opens a
   *   missing store rejects with `ErrStoreOpen` (its cause: the store is not
   *   initialized) and creates none of it. Calls that open no store, such as
   *   `version`, are unaffected.
   *
   * `true` and `false` mirror `pkg/api.Options.CreateIfMissing`; unlike that
   * field, omitting this one keeps the CLI's default, which creates the store.
   * `false` needs a CLI binary that knows `--create-if-missing`: an older
   * binary rejects every call made with it.
   */
  createIfMissing?: boolean;
  /** Optional logger for client-side warnings (e.g., non-fatal close errors). */
  logger?: Logger;
  /**
   * Per-call timeout for the subprocess Client, in milliseconds. Default: 60000 (60 s).
   * Cursor launch returns before ACP readiness; initialize and session creation/load
   * have separate 45 s bounds. Generation or an unanswered dialog is not the launch call.
   *
   * When a subprocess call exceeds this threshold the Client sends SIGTERM,
   * waits up to 2 seconds for a graceful exit, then sends SIGKILL. The
   * in-flight call's promise rejects with ErrCallTimeout.
   *
   * Zero or negative values are rejected at Client construction time.
   *
   * Each store statement a call runs can wait up to the store's busy
   * timeout (`[store] busy_timeout_ms`, 10 s by default) while another
   * process holds the store locked. A call whose waits add up to this
   * timeout, one wait at this length or more or several shorter ones, is
   * cut off with ErrCallTimeout before SQLite gives up. Nothing adjusts this
   * timeout to that key: raise it to match when raising the key.
   */
  callTimeoutMs?: number;
}

// ---------------------------------------------------------------------------
// Shared sub-shapes
// ---------------------------------------------------------------------------

/** One entry in the `help` verb result. */
export interface VerbSummary {
  /** Canonical CLI/MCP verb name (e.g. "spawn", "send-keys"). */
  name: string;
  /** One-line verb description from the manifest. */
  description: string;
}

/**
 * A permission request's delivery state:
 * - `"delivered"`: the relay durably acknowledged a verdict before enqueue/write;
 *   this is not transport completion, agent receipt, tool execution or dialog closure.
 * - `"not_confirmed"`: no ack yet and the relay hook may still run; it ends by `confirm_by`.
 *   This grants no response authority to a closed or proven-gone request.
 * - `"fallen_back"`: no ack, and the relay hook is gone (or cannot be checked and `confirm_by`
 *   has passed): no answer from the relay reached the agent. While `pane_answer` is `"none"` or
 *   `"intent"` the request awaits an answer unless acknowledged or closed with its Spawn. A pane
 *   answer, `recordPaneAnswer` or validated execution proof can close it; with `"sent"`,
 *   `"outside"` or `"tool_ran"` it is closed.
 */
export type Delivery = "delivered" | "not_confirmed" | "fallen_back";

/**
 * How a permission request was answered at the pane:
 * - `"none"`: no pane answer recorded through agent-director (something outside it, such as a
 *   person at tmux, may still have answered it).
 * - `"intent"`: a pane answer through `sendKeys` was started; whether its key was typed is unknown.
 * - `"sent"`: a pane answer's key was sent or Cursor recorded its native choice
 *   (`decision_reason` `"pane"`); this does not establish ACP delivery, receipt or proof.
 * - `"outside"`: a caller recorded it answered outside agent-director (`recordPaneAnswer`,
 *   `decision_reason` `"pane_outside"`).
 * - `"tool_ran"`: validated correlated Cursor execution output established its tool ran (in
 *   practice never on a Claude or Codex row, whose requests carry no `tool_use_id`). That
 *   close preserves any earlier verdict and non-null reason, inferring allow only when
 *   undecided and filling a missing reason with `"tool_ran"`. This history supplies no
 *   response authority.
 * `"sent"`, `"outside"` and `"tool_ran"` close the request; its `delivery` stays `"fallen_back"`.
 */
export type PaneAnswer = "none" | "intent" | "sent" | "outside" | "tool_ran";

/**
 * A permission request's delivery facts, with whether agent evidence proved its dialog gone, on every
 * `get` / `get-many` permission request and `get`'s `unproven_requests`, on `getPermission` and on
 * `decide`'s result. Derived on every read. A recorded `decision` is not the outcome:
 * `delivery` is.
 */
export interface RequestDelivery {
  /** Delivery state; see {@link Delivery}. */
  delivery: Delivery;
  /**
   * RFC3339 time by which `not_confirmed` ends: the relay hook's kill instant plus 2 s. For a
   * request with no recorded settle instant: `requested_at` plus the relay window plus 2 s.
   * Cursor uses its finite persisted per-request settlement, independent of gateway lifetime;
   * relay-off requests settle immediately.
   */
  confirm_by: string;
  /**
   * Whether the relay hook process runs: true, false, or null when it cannot be checked
   * (another or unreadable pid namespace, unreadable /proc, or no recorded hook identity).
   * Cursor gateway-local controllers have no hook identity: null, never the gateway PID.
   */
  hook_alive: boolean | null;
  /** When a reader first found the request fallen back; null until then. */
  hook_gone_at: string | null;
  /** The verdict a decide refused as fallen back tried to record; null when none. Never acted on. */
  attempted_decision: "allow" | "deny" | null;
  /** When that refused decide ran; null when none. */
  attempted_at: string | null;
  /** Hook tool_use_id or Cursor's supplied toolCallId; null when none was given. */
  tool_use_id: string | null;
  /** How the request was answered at the pane; see {@link PaneAnswer}. */
  pane_answer: PaneAnswer;
  /**
   * The verdict a pane answer claims: allow, deny, or unknown (an outside record that did not see
   * the answer); null when none was recorded. Public send-keys and outside records store a claim
   * without screen verification or proof. Before answering ACP, Cursor additionally requires a sent
   * claim to match the actual selected option verdict. An outside record never authorizes an ACP answer.
   */
  pane_as: "allow" | "deny" | "unknown" | null;
  /**
   * When agent evidence proved the request's permission dialog gone; null until
   * then. agent-director's own records (`delivered`, a pane answer, `recordPaneAnswer`) are not
   * proof. While it is null, a plain `sendKeys` to the live Spawn without `expect_pane_sha256`,
   * and a `pause`, reject with `ErrDialogMaybeOpen`, unless it is a Cursor request of an earlier
   * launch of the row.
   */
  proven_gone_at: string | null;
  /** How it was proven gone; see {@link ProvenGoneHow}. Null until proven. */
  proven_gone_how: ProvenGoneHow | null;
  /**
   * For a request not proven gone that no longer awaits an answer in agent-director's records:
   * when its record stopped awaiting one (its relay hook's ack, its pane answer's or
   * `recordPaneAnswer`'s write, or the close of its Spawn's requests; a request with no recorded settle instant: its recorded verdict). Null while it still awaits an answer, and once proven
   * gone. A request that stays unproven a while after it is a reason to read the pane.
   */
  unproven_since: string | null;
}

/**
 * How agent evidence proved a permission request's dialog gone:
 * - `"tool_ran"`: validated correlated Cursor execution output established that exact tool ran
 *   (in practice never on a Claude or Codex row, whose requests carry no `tool_use_id`).
 * - `"tool_batch_end"`: a qualified main Claude batch resolved matching main requests,
 *   including denied calls. Requires exact parsed input, a gone relay hook, the entry
 *   request-id ceiling, admission before the hook start (ms), and the same launch/life.
 * - `"turn_end"`: the turn of the agent that asked ended after it was written; the main agent's
 *   Stop, StopFailure or idle-prompt Notification, a Codex main agent's Interrupt (Esc), or a verified
 *   Cursor main Stop/Interrupt proves only a durably main-turn-eligible request recorded
 *   before the hook began; a Claude subagent's SubagentStop proves only that subagent's
 *   requests recorded before that hook began. Legacy non-Cursor main requests retain eligibility; Cursor
 *   unknown-origin and child requests remain ineligible even without a child id. Decisions,
 *   delivery acknowledgements and pane-answer claims do not grant eligibility.
 * - `"agent_gone"`: its non-Cursor Spawn was marked missing, ended or resumed.
 */
export type ProvenGoneHow = "tool_ran" | "tool_batch_end" | "turn_end" | "agent_gone";

/**
 * One permission request with its delivery facts:
 * an open one (still awaiting an answer) in the `permission_requests` of a `get` or `get-many` row in
 * state check_permission; one that holds the dialog (not proven gone, less a Cursor request of an
 * earlier launch), open or read closed, in `get`'s `unproven_requests`; and the request an
 * `errDetails` names (the base of `RelayFallenBackDetails` and `DialogMaybeOpenDetails`).
 */
export interface PermissionRequestInfo extends RequestDelivery {
  /** Autoincrement primary key of the permission_requests row. */
  request_id: number;
  /** UUIDv4 token minted by the relay controller for this request. Pass to the decide verb to target a specific row. */
  request_token: string;
  /** Supplied tool name (e.g. "Bash") or Cursor action title/plan name. */
  tool_name: string;
  /** Raw JSON string, not a nested object. Cursor preserves the entire received permission/plan
   * params envelope byte for byte, including options and absent/null fields, without internal context. */
  tool_input: string;
  /** RFC3339 timestamp when the permission request row was created. */
  requested_at: string;
  /** The recorded verdict, not the outcome (read `delivery`); null while none is recorded. */
  decision: "allow" | "deny" | null;
  /** The recorded verdict's decision_reason; null when none is recorded. */
  decision_reason: string | null;
}

/** A relay-on request or relay-off record of a permission prompt that may still show. */
export interface OutstandingPrompt {
  /** Opaque prompt identity, stable across reads. */
  prompt_id: string;
  /** Relay-on: open while awaiting an answer, otherwise answered_may_still_show until proven gone.
   * Relay-off: open until proven gone, even if already answered at the pane. */
  kind: "open" | "answered_may_still_show";
  /** Reported Native Subagent ID, or null when none was reported; null does not imply main-agent origin. */
  subagent_id: string | null;
  /** Supplied tool name. */
  tool_name: string;
  /** Raw JSON text of the tool input, not a nested object. */
  tool_input: string;
  /** RFC3339 timestamp when the prompt was recorded. */
  requested_at: string;
  /** Full recorded relay-on request. For an own outstanding prompt, identical to its same-row
   * unproven_requests entry; a Family entry uses a separate later reading and keeps hook_gone_at
   * as stored then. Relay-off entries have null with no request_token: read the owner's pane to answer them. */
  request: PermissionRequestInfo | null;
}

/** Distinct outstanding relay-on and relay-off prompts in the whole stored Family, including own prompts
 * and live descendants through terminal intermediates. Raw ended/missing owners contribute none. */
export interface PromptMarker {
  /** Number of distinct prompts, not owners. Zero means no counted prompt. */
  count: number;
  /** Each owner once, ordered by its oldest counted prompt then instance_id; [] when count is zero. */
  owner_ids: string[];
}

/** An outstanding prompt of either source attributed to its owning row, with the same opaque identity,
 * kinds and nullable attribution/request meanings as OutstandingPrompt. */
export interface FamilyPrompt extends OutstandingPrompt {
  /** The prompt's owner, which may differ from the row whose Family is being read. */
  instance_id: string;
}

/**
 * Whether `idle_screen` can apply to a row's agent: `"available"` for Claude and Codex,
 * `"unavailable"` for Cursor and pane-only agents. A capability outcome, never a state.
 */
export type IdleScreenAvailability = "available" | "unavailable";

/** The recorded agent process at its recorded start identity; never a Helper, tmux or a descendant. */
export type ProcessLiveness = "alive" | "exited" | "unknown";

/** A main-field confirmation's status. `confirmed` never means continuously true since `confirmed_at`. */
export type ConfirmationStatus = "confirmed" | "not_confirmed" | "unknown" | "pending";

/** The kind of evidence behind `confirmed_at`; `agent_log` is the agent's own log, and `store` is a durable agent-director record, never provider receipt. */
export type ConfirmationSource = "agent_event" | "agent_log" | "caller_command" | "process" | "tmux" | "pane" | "transcript" | "store";

/** Why the latest attempt did not confirm the field. */
export type ConfirmationReason =
  | "no_evidence"
  | "unreadable"
  | "busy"
  | "stale_observation"
  | "deadline"
  | "operation_pending"
  | "pending_grace"
  | "unsupported"
  | "commit_unconfirmed";

/**
 * One main field's last-confirmed evidence. Every key is always present; unknown values are null.
 * `confirmed` means the value has supporting evidence with no later unresolved failed attempt.
 * A failed latest attempt is `not_confirmed` (or `pending` for a still-owned operation or a
 * pending-launch protection) and keeps only an older applicable `confirmed_at`.
 */
export interface Confirmation {
  status: ConfirmationStatus;
  /** First confirmation of this exact returned value and owner in its current stay, RFC3339 UTC milliseconds; null when none is known. Later same-value evidence advances only `checked_at`. */
  confirmed_at: string | null;
  /** That evidence's kind; null exactly when `confirmed_at` is. */
  source: ConfirmationSource | null;
  /** Latest attempt, an unsuccessful one included; null when none is known. Reading stored facts never advances it. */
  checked_at: string | null;
  /** Null when confirmed; otherwise why not. */
  reason: ConfirmationReason | null;
}

/**
 * Exactly the three main-field records. `displayed_state` covers the display returned, a
 * Displayed State or none (`displayed_state` omitted): only a successful sample of the row's own
 * pane confirms it (source `pane`), and the display shown while an entry or exit settles keeps its
 * own record. `confirmed_at` is the first confirmation in its current stay; later same-value
 * samples advance only `checked_at`. No applicable evidence or attempt is `unknown`/`no_evidence`.
 * A failed latest attempt is `not_confirmed` with its reason, even without an earlier confirmation
 * (`confirmed_at` and `source` then stay null). Cursor's is always unknown (reason `unsupported`).
 * `family_state` has no record: its freshness is unconfirmed. Freshness never authorizes a command.
 */
export interface Confirmations {
  state: Confirmation;
  process_liveness: Confirmation;
  displayed_state: Confirmation;
}

/**
 * One Light Row returned by list, with exactly the fields below.
 * Read other fields with get-many (`Client.getMany`) or get (`Client.get`).
 */
export interface ListRow {
  /** Fixed supervised-pane contract on Droid and OpenCode rows; omitted for other agents. Live pane-only rows stay pending. */
  integration_mode?: "pane_only";
  /** Stable Spawn id. */
  instance_id: string;
  /** Parent Spawn id (omitted when launched from a plain shell). */
  parent_id?: string;
  /**
   * Current lifecycle state (pending/waiting/working/ask_user/check_permission/ended/missing),
   * never a Displayed State: `displayed_state` carries that beside it. A permission request
   * never shows needs_intelligence. Find open prompts through Outstanding Prompts
   * in docs/permissions.md.
   * pending means a launch (spawn, reuse or resume) is in progress and the agent has not
   * reported in yet (its SessionStart hook); it may be loading or waiting at a startup
   * prompt. A pending resume keeps history and records the selected session id
   * (the Source's for Resume From).
   * Watched Codex Starts (spawn/reuse without a Startup Prompt, or resume) can reach
   * waiting before First Input and SessionStart on current-Start log evidence,
   * with no new session/transcript/provenance supplied.
   * See docs/caller-contract.md#pending-rows-and-startup-screens.
   *
   * With `[state] settle_ms` set in the CLI's config.toml (whole milliseconds; 0 or unset is
   * off), this is the settled state: a hook-written state or readiness move shows only once it has held for
   * settle_ms, and the last settled state shows meanwhile, so a change that reverts sooner never
   * shows; ended, missing and other command-written states (spawn, resume, sweep/find-missing) show at once.
   * Nothing marks a state as late. `family_state` settles independently. `state_changed_at`
   * and the verbs that act on the row follow its live state, which can be newer: a refusal
   * can name a state this field does not show yet.
   */
  state: string;
  /**
   * The report-only Displayed State the row shows beside `state`, present only while one
   * shows: `idle_screen` (a working Claude or Codex row's pane unchanged across checks), or
   * `needs_intelligence` (an unknown prompt inferred on the agent's screen), which nothing
   * shows yet. Entering or leaving it times `[state] settle_ms` from the check that commits its
   * candidate; a later check commits the change. Live command guards follow the raw state.
   */
  displayed_state?: "needs_intelligence" | "idle_screen";
  /**
   * Complete stored family: self and live descendants, including through retained terminal
   * intermediates. A live member counts as working while its raw state is not waiting or it
   * shows `idle_screen`, until that display's exit commits. Waiting means no member
   * counts as working, or no live members remain. Settles once in either direction with
   * `[state] settle_ms`, independently of `state`. This report does not establish readiness or
   * task success.
   */
  family_state: "working" | "waiting";
  /** The agent the row runs. Set at spawn; resume follows it. */
  agent: string;
  /** Caller-supplied key-value tags. */
  labels: Record<string, string>;
  /**
   * When the raw state last changed (RFC3339 UTC, millisecond precision), on every row.
   * Soft refreshes and same-state writes leave it; `state` may still show the earlier
   * settled value. `1970-01-01T00:00:00Z` when the raw state has not changed since
   * agent-director began recording it. Not a Displayed State's `since`. A Cursor row that get
   * or list finds lost reads `missing` at once; this moves when that mark is stored, which
   * can be after the read that first shows `missing`.
   */
  state_changed_at: string;
  /** Whole-Family marker, independent of filters and limit, read after all rows' own requests.
   * Always present; {count: 0, owner_ids: []} means empty. Busy means null (unknown, never an
   * all-clear); read again. See docs/caller-contract.md "Permission relay" for recovery. */
  prompt_marker: PromptMarker | null;
}

/**
 * A Covered Agent's published Agent Defaults: the Send Mode and Confirmed Delivery its
 * Messages take when the send names none, and the experimental `confirm_from_transcripts`.
 */
export interface AgentDefaults {
  send_mode: SendMode;
  confirmed_delivery: boolean;
  confirm_from_transcripts: boolean;
}

/**
 * A Covered Agent's delivery block on get, getMany and status, read from durable records only:
 * reading it delivers, wakes and changes nothing.
 */
export interface DeliveryFacts {
  /** Messages Held now and their text bytes. The held limits also count custody that can return to Held. */
  held_count: number;
  held_bytes: number;
  /** What the first Held Message waits on; null with none Held. */
  first_wait: DeliveryWait | null;
  /** Non-Final hand-overs: each hand-over of one or more Messages with a member whose Result is not yet Final counts once. */
  handover_count: number;
  /** Waiting startup work; null for Claude Code, whose startup prompt is part of its Launch. */
  startup_wait: DeliveryWait | null;
  /**
   * The running or pending force, else the latest force that began a hand-over; null with
   * neither. Its outcome is `running` while that force's call has not returned.
   */
  force: ForceResult | null;
  /** This Launch's completed hand-overs with no evidence yet that the agent took their input. */
  awaiting_turn_start: number;
}

/** One offered Send Mode's limits, in UTF-8 bytes. */
export interface DeliveryModeLimits {
  send_mode: SendMode;
  /** The most bytes of one Message's own text. */
  message_bytes: number;
  /** The most bytes of a complete prompt with AD's separators and the route's wrapper; a Message at message_bytes always fits alone. */
  prompt_bytes: number;
  /** `utf8_tab_lf`: valid UTF-8 with no C0 control characters other than TAB and LF. */
  text_kind: string;
}

/** What busy send offers a Covered Agent, on get and getMany. */
export interface DeliveryCapabilities {
  modes: DeliveryModeLimits[];
  /** The most Held Messages and bytes, counting custody that can return to Held. */
  held_count: number;
  held_bytes: number;
  /** The agent's force capability; null when this version publishes none for its agent. */
  force: ForceCapability | null;
  /**
   * What the experimental Confirm From Transcripts setting can add to a force's evidence, whatever
   * the setting: `not_needed` on Claude Code.
   */
  confirm_from_transcripts_capability: ConfirmFromTranscriptsCapability;
  /**
   * Why, a stable code (`""` for none recorded): `hook_sighting_first` on Claude Code, since AD's
   * own UserPromptSubmit sighting preceded the native input record in every measured state.
   */
  confirm_from_transcripts_reason: string;
}

/** What Confirm From Transcripts can do for an agent's force evidence. */
export type ConfirmFromTranscriptsCapability = "can_confirm" | "not_needed" | "cannot_confirm";

/**
 * A Covered Agent's force capability: `admission`, the route's qualified admission event
 * (`prompt_sighting` on Claude Code); `limits`, that evidence's named limits in order
 * (`duplicate_text`, `unrecoverable_escaping`, `user_hook_after_sighting`); and `states`, the
 * force-state table in order. It describes measured behaviour only and promises no time: a force
 * whose sighting arrives after its call returns reports `pending`, even in a state listed
 * `handed_over`, and a force's own outcome and reason are its `force_result`'s.
 */
export interface ForceCapability {
  admission: string;
  limits: string[];
  states: ForceStateCapability[];
}

/**
 * One row of a force-state table: the agent's `state` when a force is made (`idle`,
 * `tool_running`, `between_tools`, `permission_dialog`, `plan_dialog`, `compacting`,
 * `not_started` or `ended`), the measured `outcome` (`handed_over` at once; `pending` first, then
 * `handed_over` on the later sighting; or `refused`, its Messages Held) and `reason`, an existing
 * force reason: the outcome's own, or for `pending` its wait cause (`turn_running`, `dialog` or
 * `compaction`).
 */
export interface ForceStateCapability {
  state: string;
  outcome: "handed_over" | "pending" | "refused";
  reason: ForceReason;
}

// ---------------------------------------------------------------------------
// Verb Params / Result interfaces
//
// One pair per callable verb in src/internal/verbs.ts.
// Each Params field is named by its parameter's one snake_case name, the
// same name MCP takes (a CLI flag, where there is one, is its dashed form),
// except FindMissingParams.timeout_ms, which is TS-only and ignored.
// For verbs where pkg/api exposes a Params struct, the json tags on that
// struct are authoritative.
// Result wire names follow the json:"..." tags on pkg/api result structs.
// ---------------------------------------------------------------------------

/** Claude launch delivery setting. */
export type DeliverySetting = "busy_send" | "typed";

/** A busy-send Send Mode. */
export type SendMode = "wait_turn" | "steer_turn";

/**
 * Busy send's Agent Defaults and the experimental `confirm_from_transcripts`, taken by spawn
 * (reuse included), resume and makeTemplate. Covered Agents only: setting one, `false` and
 * `"wait_turn"` included, is refused with `ErrCantSend`, reason `agent_not_covered`, before
 * anything is written, when busy send would not cover the new Launch: for resume, the resumed
 * conversation's recorded coverage (raised by the agent kind); for spawn, reuse and a template
 * naming its agent, the resolved agent's. Omit a field to leave it unset; an agent-less template
 * stores it for the spawn that uses it to decide.
 */
export interface AgentDefaultParams {
  /** Agent Default Send Mode. */
  send_mode?: SendMode;
  /** Agent Default Confirmed Delivery. */
  confirmed_delivery?: boolean;
  /**
   * Experimental: whether a force may be confirmed from transcripts. Relies on agent internals
   * with no published contract; may change without notice. Changes to this setting or its
   * reports are not breaking changes.
   */
  confirm_from_transcripts?: boolean;
}

/** Parameters for launching a tracked agent. */
export interface SpawnParams extends AgentDefaultParams {
  /** Claude requires busy_send or typed on the call or in the Template, else ErrDeliveryMissing. Other agents leave delivery out. */
  delivery?: DeliverySetting;
  /** Absolute (or ~/-prefixed) path the Spawn's agent starts in. Required. */
  cwd: string;
  /** Named template under ~/.config/agent-director/templates/. */
  template?: string;
  /**
   * The agent to launch, such as `"claude"` (Claude Code), `"codex"` (Codex) or `"cursor"` (Cursor); case-sensitive,
   * empty or absent means not given. Spawn resolves it per call, else from `template`'s
   * `agent`; with neither, the spawn is refused with `ErrAgentMissing`. An unrecognized value is
   * refused with `ErrAgentInvalid`. A template's `agent_args` belong to the template's agent
   * and are refused with `ErrAgentArgsMismatch` when the spawn's agent differs, unless this call
   * passes its own non-empty `agent_args`. An empty array counts as omitted.
   * The row records the agent for life. `get` and `list` show it.
   */
  agent?: string;
  /** Explicit instance id (UUID4 minted when absent). */
  instance_id?: string;
  /** KEY=VALUE label pairs. */
  label?: string[];
  /**
   * Optional caller-supplied text for the row.
   * Plain text any caller and the agent can read: never store secrets.
   * See [Notes](https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes).
   */
  notes?: string;
  /** permissions.allow entries. */
  allow?: string[];
  /** permissions.deny entries. */
  deny?: string[];
  /** permissions.ask entries. */
  ask?: string[];
  /** "on" | "off" | "" (use config default). */
  relay_mode?: string;
  /**
   * KEY→VALUE env-var overrides injected on the tmux session. `AGENT_DIRECTOR_*`
   * keys and `HOME` (any value) are refused with `ErrReservedEnvKey`, a template's
   * included: an extra_env `HOME` would move the agent's hook to another
   * agent-director store. Set an absolute `CLAUDE_CONFIG_DIR` (Claude Code) or
   * `CODEX_HOME` (Codex) to give the agent its own config folder. A key that is not a valid env-var name (empty, or
   * containing `=` or a NUL character, which tmux would read as a different
   * variable) is refused with `ErrReservedEnvKey` too, a template's included,
   * and never rewritten; the description says what is wrong with it, and
   * nothing is launched.
   */
  extra_env?: Record<string, string>;
  /**
   * An omitted or empty list inherits the Template's arguments. A non-empty list
   * replaces them but keeps a matching pane-only Template's settings listed in
   * docs/experimental.md. A pane-only call can supply only a split `--model ID`.
   * Claude always refuses `--settings`,
   * `--output-format` and print (`-p`/`--print`, parsed clusters included). Session
   * selectors and owned values are refused except on a finished-agent switch:
   * removed tokens appear in `dropped_args`; the agent starts fresh and resumes nothing.
   * Exact denied long tokens owned as option values always refuse. For codex, a Codex subcommand in
   * command position, `--remote`, `--remote-auth-token-env`, `-c`/`--config` keys at, above or
   * under `hooks`, `tui.disable_paste_burst`, `features.hooks` or its alias
   * `features.codex_hooks`, and `--disable hooks` or `codex_hooks` are refused
   * (`ErrSpawnDeniedFlag`); with `disable_ask_user` on, `--enable
   * default_mode_request_user_input` and the question-tool keys are refused too. agent-director
   * adds `--no-alt-screen` to run Codex inline. It adds no second `--no-daemon`,
   * `--no-alt-screen`, `--dangerously-bypass-hook-trust` (pre-trust ok) or
   * `--enable write_stdin_approval` when the arguments already carry one before any `--`;
   * Codex rejects a flag the arguments themselves repeat.
   * Cursor accepts `--model`/`-m` (split or equals), `--mode` (agent/plan/ask),
   * `--plan`, and one final initial prompt (use `--` before a flag-like prompt).
   * Explicit mode is configured through ACP before prompt admission; launch
   * success alone does not confirm it. Other or malformed arguments are refused
   * with `ErrSpawnDeniedFlag`; remove the named argument and any owned value, then retry.
   */
  agent_args?: string[];
  /**
   * Skip the folder pre-trust for `cwd`. For a claude agent, that is pre-writing the
   * folder-trust entry (into `<CLAUDE_CONFIG_DIR>/.claude.json` when `extra_env` sets
   * `CLAUDE_CONFIG_DIR`, otherwise `~/.claude.json`). For a codex agent, it is putting the
   * folder trust and the hook-trust bypass on the launch's command line (no file is
   * written). Cursor grants no trust: default false reports `failed` (ACP
   * pre-trust unsupported); true reports `skipped`. Permission policy is independent.
   * Pane-only agents always report `"skipped"`, regardless of `no_pre_trust`;
   * no trust grant or trust-file write. Pane-only rows cannot resume.
   * The row records the choice until the next spawn or reuse. Setting this
   * option gives `pre_trust: "skipped"` on spawn and on every supported
   * `resume`. Default false.
   */
  no_pre_trust?: boolean;
  /** Explicit tmux session name. Auto-derived when absent. */
  tmux_session_name?: string;
  /**
   * Reuse an explicit `instance_id` whose row is `ended` or `missing`;
   * a live row, `pending` included, still collides. No effect without an
   * explicit `instance_id`; applies to this call only. The spawn names its
   * agent (`agent`, or the template's) and the reused row takes it; to reuse
   * a row for the agent it ran, pass the row's agent, which `get` shows.
   * Same-agent reuse starts a fresh conversation and retains history and subagent records.
   * An agent switch or switch back starts a new life, hiding earlier lives.
   * Resume selects the Target's or Source's current session. Archived entries are for inspection only.
   * Default false: any existing row with the id collides with
   * `ErrInstanceIdCollision`.
   */
  reuse_finished?: boolean;
  /**
   * This row's `idle_screen` timeout in whole seconds, 1 to 9223372036, used by every
   * `status`, `get` and `list` in place of `[state] idle_screen_timeout_seconds`.
   * `0`, `null` or omitted gives no override. A negative, fractional, non-numeric or larger
   * value is refused with `ErrInvalidFlags` before anything is written or launched. Recorded
   * on the row: `resume` keeps it; the next spawn or reuse replaces it, clearing it when that
   * call gives none. Cursor rows keep it, but `idle_screen` is unavailable for them.
   */
  idle_screen_timeout_seconds?: number | null;
}

/**
 * The launch result. The row starts `pending`, then `waiting` on report-in
 * (Cursor: verified first prompt), or readiness for a watched Codex spawn/reuse
 * without a Startup Prompt, including Claude-to-Codex reuse. Eligible status/get/
 * get-many/list/sweep checks can move it before First Input and SessionStart.
 * Readiness supplies no session ID, transcript or startup provenance; hooks do.
 * See docs/caller-contract.md#pending-rows-and-startup-screens.
 * Cursor initialization, session creation and requested mode validation happen
 * asynchronously. This result does not confirm them. Recorded Cursor failures
 * appear as failure_reason on get, get-many and status, and in the gateway pane.
 * Trail events are audit-only. Missing still requires process evidence.
 */
export interface SpawnResult {
  /** The id the new Spawn is tracked under. */
  instance_id: string;
  /**
   * Pane-only agents always report `"skipped"`, regardless of `no_pre_trust`;
   * no trust grant or trust-file write.
   * Cursor grants no trust: `"failed"` by default (ACP pre-trust unsupported),
   * `"skipped"` with `no_pre_trust`; never `"ok"`. Permission policy is independent.
   * For Claude/Codex, what the launch's folder-trust pre-trust did. `"ok"`: the folder trust took effect
   * (claude: the entry was written to `.claude.json`; codex: the launch carries the folder
   * trust and the hook-trust bypass). `"skipped"`: pre-trust was off for this launch because the caller passed
   * `no_pre_trust`; nothing was attempted. `"failed"`: pre-trust was attempted and the
   * entry was not written (a claude agent: the `.claude.json` file is missing, or could not
   * be read, parsed or written, or `extra_env` sets `CLAUDE_CONFIG_DIR` to a path that is
   * not absolute; a codex agent: `extra_env` sets `CODEX_HOME` to a path that is not
   * absolute, and the launch carries neither the folder trust nor the hook-trust bypass);
   * the agent may stop at its folder-trust prompt. A pre-trust failure never fails the
   * spawn.
   */
  pre_trust: "ok" | "skipped" | "failed";
  /** Original resume tokens removed on a finished-agent switch, in argv order; omitted when empty. */
  dropped_args?: string[];
}

/** The id whose state is requested. */
export interface StatusParams {
  /** Id of the Spawn to inspect. */
  instance_id: string;
}

/** The row's reported lifecycle state. */
export interface StatusResult {
  /** Fixed supervised-pane contract; omitted for native integrations. Live rows stay pending, context is null, idle screen unavailable and subagents untracked. */
  integration_mode?: "pane_only";
  /**
   * The report-only Displayed State the row shows beside `state`, present only while one
   * shows: `idle_screen` (a working Claude or Codex row's pane unchanged across checks), or
   * `needs_intelligence` (an unknown prompt inferred on the agent's screen), which nothing
   * shows yet. Entering or leaving it times `[state] settle_ms` from the check that commits its
   * candidate; a later check commits the change. Live command guards follow the raw state.
   */
  displayed_state?: "needs_intelligence" | "idle_screen";
  /**
   * When the row entered the Displayed State it shows (RFC3339 UTC, millisecond precision);
   * only while `displayed_state` is present.
   */
  since?: string;
  /** Only while `displayed_state` is `needs_intelligence`; a permission request never sets it. */
  request_token?: string;
  /** Only while `displayed_state` is `needs_intelligence`; a permission request never sets it. */
  tool_name?: string;
  /** Completed minutes of the committed unchanged pane period; only while `idle_screen`. */
  unchanged_minutes?: number;
  /** Attach target, present only while `displayed_state` is. */
  tmux_session_name?: string;
  /** Whether `idle_screen` can apply to the row's agent: `"unavailable"` for Cursor and pane-only agents. */
  idle_screen_availability: IdleScreenAvailability;

  /** Experimental context estimate for the current session. */
  context: ContextReading;
  /**
   * Current lifecycle state (pending/waiting/working/ask_user/check_permission/ended/missing),
   * never a Displayed State: `displayed_state` carries that beside it. A permission request
   * never shows needs_intelligence. Find open prompts through Outstanding Prompts
   * in docs/permissions.md.
   * pending means a launch (spawn, reuse or resume) is in progress and the agent has not
   * reported in yet (its SessionStart hook); it may be loading or waiting at a startup
   * prompt. A pending resume keeps history and records the selected session id
   * (the Source's for Resume From). The non-empty `session_id` in `get`
   * distinguishes it from a fresh launch.
   * Watched Codex Starts (spawn/reuse without a Startup Prompt, or resume) can reach
   * waiting before First Input and SessionStart on current-Start log evidence,
   * with no new session/transcript/provenance supplied.
   * See docs/caller-contract.md#pending-rows-and-startup-screens.
   *
   * With `[state] settle_ms` set in the CLI's config.toml (whole milliseconds; 0 or unset is
   * off), this is the settled state: a hook-written state or readiness move shows only once it has held for
   * settle_ms, and the last settled state shows meanwhile, so a change that reverts sooner never
   * shows; ended, missing and other command-written states (spawn, resume, sweep/find-missing) show at once.
   * Nothing marks a state as late. The verbs that act on the Spawn follow its live state, which
   * can be newer: a refusal can name a state status does not show yet.
   */
  state: string;
  /** As GetResult's: the sanitized Cursor failure for the reported state, or null. Other agents do not record reasons. */
  failure_reason: string | null;
  /**
   * Complete stored family: self and live descendants, including through retained terminal
   * intermediates. A live member counts as working while its raw state is not waiting or it
   * shows `idle_screen`, until that display's exit commits. Waiting means no member
   * counts as working, or no live members remain. Settles once in either direction with
   * `[state] settle_ms`, independently of `state`. This report does not establish readiness or
   * task success.
   */
  family_state: "working" | "waiting";
  /** The recorded agent process at its recorded start identity; Cursor is `"unknown"` (unsupported). Never refreshes `state`. */
  process_liveness: ProcessLiveness;
  /** Exactly the `state`, `process_liveness` and `displayed_state` records. */
  confirmations: Confirmations;
  /**
   * Start of the launch in progress (RFC3339 UTC, millisecond precision); present only on a
   * pending row, omitted otherwise. It follows the row's live state: with `[state] settle_ms`
   * set, a row that left raw pending can still read pending without it for up to settle_ms.
   */
  launch_started_at?: string | null;
  /** Current raw-pending Codex Start cannot be watched. executable_unavailable means
   * no Codex program resolved. resume_goal means a paused/blocked/usage-limited goal,
   * or uncertainty about the intended provider context or app-server goal query.
   * Cold launch sockets alone do not exclude readiness. New Starts have no version
   * pin; legacy version_unqualified records remain readable. Open string; omitted
   * without a current record reason or after raw pending, even during settling.
   * Grants no authority; see docs/caller-contract.md#pending-rows-and-startup-screens. */
  readiness_unavailable?: string;
  /** A covered row's published Agent Defaults; omitted for an uncovered row. */
  agent_defaults?: AgentDefaults;
  /** A covered row's delivery block; omitted for an uncovered row. */
  delivery?: DeliveryFacts;
}

/**
 * Experimental: agent internals and this output shape have no stable-format guarantee.
 * Unavailable readings retain all five null fields. The Codex 0.159.2 OpenAI rollout
 * source estimates last-response occupancy from its own usage and reported usable window;
 * it does not represent cumulative billing. Claude 2.1.280 first-party pairs native capacity
 * callbacks with transcript usage for the same resolved model and response, without provider,
 * endpoint or window overrides. Cursor remains unknown: managed ACP lacks the ordinary
 * usage-bearing afterAgentResponse/stop path and manual /summarize; its prompt result has only
 * stopReason. Both captured Cursor versions have a shared-resource native preCompact executor
 * path, but automatic managed delivery remains unqualified and managed support incomplete.
 */
export interface ContextReading {
  used_tokens: number | null;
  window_tokens: number | null;
  fraction: number | null;
  source: string | null;
  /** Measurement time in RFC3339 UTC, never the time of the read. */
  as_of: string | null;
}

/** The id whose row is requested. */
export interface GetParams {
  /** Id of the Spawn to fetch. */
  instance_id: string;
}

/** One archived session of the current life, listed for inspection only. */
export interface PriorSession {
  session_id: string;
  /** Recorded transcript path; may be empty. */
  jsonl_path: string;
  /** Archive time (RFC3339). */
  recorded_at: string;
}

/** One tracked agent row, with its current session and request facts. */
export interface GetResult {
  /** Opaque row version; every row write advances it. Pass it back as if_row_version. */
  row_version: number;
  /** Recorded transcript summary; not a fresh file check. */
  transcript_status: "present" | "never_written" | "rotated" | "no_session";
  /** Current life's archived sessions, newest first, excluding the current session.
   * Includes sessions displaced by Resume From. Never null. */
  prior_sessions: PriorSession[];
  /** Codex latest task boundary: error-key presence, cleared by task_started; null for other agents or unavailable evidence. Live, independent of state settling; input alone does not clear it or prove readiness. */
  last_turn_errored: boolean | null;
  /** Published current Launch coverage; pending resume/reuse retains it until successful creation publishes its candidate. */
  busy_send: "covered" | "not_covered";
  /** A covered row's published Agent Defaults; omitted for an uncovered row. */
  agent_defaults?: AgentDefaults;
  /** A covered row's delivery block; omitted for an uncovered row. */
  delivery?: DeliveryFacts;
  /** What busy send offers a covered row; omitted for an uncovered row. */
  delivery_capabilities?: DeliveryCapabilities;
  /** Fixed supervised-pane contract; omitted for native integrations. Live rows stay pending, context is null, idle screen unavailable and subagents untracked. */
  integration_mode?: "pane_only";
  /**
   * The report-only Displayed State the row shows beside `state`, present only while one
   * shows: `idle_screen` (a working Claude or Codex row's pane unchanged across checks), or
   * `needs_intelligence` (an unknown prompt inferred on the agent's screen), which nothing
   * shows yet. Entering or leaving it times `[state] settle_ms` from the check that commits its
   * candidate; a later check commits the change. Live command guards follow the raw state.
   */
  displayed_state?: "needs_intelligence" | "idle_screen";
  /**
   * When the row entered the Displayed State it shows (RFC3339 UTC, millisecond precision);
   * only while `displayed_state` is present.
   */
  since?: string;
  /** Only while `displayed_state` is `needs_intelligence`; a permission request never sets it. */
  request_token?: string;
  /** Only while `displayed_state` is `needs_intelligence`; a permission request never sets it. */
  tool_name?: string;
  /** Completed minutes of the committed unchanged pane period; only while `idle_screen`. */
  unchanged_minutes?: number;
  /** Whether `idle_screen` can apply to the row's agent: `"unavailable"` for Cursor and pane-only agents. */
  idle_screen_availability: IdleScreenAvailability;

  /** Experimental context estimate for the current session. */
  context: ContextReading;
  instance_id: string;
  parent_id: string;
  /**
   * Current lifecycle state (pending/waiting/working/ask_user/check_permission/ended/missing),
   * never a Displayed State: `displayed_state` carries that beside it. A permission request
   * never shows needs_intelligence. Find open prompts through Outstanding Prompts
   * in docs/permissions.md.
   * pending means a launch (spawn, reuse or resume) is in progress and the agent has not
   * reported in yet (its SessionStart hook); it may be loading or waiting at a startup
   * prompt. A pending resume keeps history and records the selected session id
   * (the Source's for Resume From). A non-empty `session_id` tells it from a fresh launch.
   * Watched Codex Starts (spawn/reuse without a Startup Prompt, or resume) can reach
   * waiting before First Input and SessionStart on current-Start log evidence,
   * with no new session/transcript/provenance supplied.
   * See docs/caller-contract.md#pending-rows-and-startup-screens.
   *
   * With `[state] settle_ms` set in the CLI's config.toml (whole milliseconds; 0 or unset is
   * off), this is the settled state: a hook-written state or readiness move shows only once it has held for
   * settle_ms, and the last settled state shows meanwhile, so a change that reverts sooner never
   * shows; ended, missing and other command-written states (spawn, resume, sweep/find-missing) show at once.
   * Nothing marks a state as late. While a `displayed_state` exit settles, it, `since` and its
   * detail keep the previous display's committed values, and `family_state` settles
   * independently. Fields such as `state_changed_at` and `permission_requests`, and the verbs
   * that act on the row, follow its live state, which can be newer: a refusal can name a state
   * this field does not show yet.
   */
  state: string;
  /**
   * Sanitized Cursor failure for this reported state's current interval; null when none
   * is recorded. Waiting means a failed turn; missing means a failed session. Only
   * agent "cursor" records reasons; other agents return null regardless of outcome.
   * Follows state settling and clears with the next prompt or lifecycle transition,
   * including rotation or a new launch. Never authorizes replay.
   */
  failure_reason: string | null;
  /**
   * Complete stored family: self and live descendants, including through retained terminal
   * intermediates. A live member counts as working while its raw state is not waiting or it
   * shows `idle_screen`, until that display's exit commits. Waiting means no member
   * counts as working, or no live members remain. Settles once in either direction with
   * `[state] settle_ms`, independently of `state`. This report does not establish readiness or
   * task success.
   */
  family_state: "working" | "waiting";
  /** The recorded agent process at its recorded start identity; Cursor is `"unknown"` (unsupported). Never refreshes `state`. */
  process_liveness: ProcessLiveness;
  /** Exactly the `state`, `process_liveness` and `displayed_state` records. */
  confirmations: Confirmations;
  cwd: string;
  /** The agent the row runs. Set at spawn; resume follows it. */
  agent: string;
  tmux_session_name: string;
  /** The tmux socket the row's launch uses; omitted when the row has no recorded socket. */
  tmux_socket?: string | null;
  /**
   * Recorded launch arguments. Pane-only Template settings may be delivered
   * separately and omitted from this list.
   */
  agent_args: string[];
  relay_mode: string;
  /**
   * Current session's recorded transcript path; empty until a present path is recorded.
   * Resume From records the Source's resolved path when the Target moves to pending.
   * For resume eligibility, current-session lookup and recovery, see
   * [Transcript recovery](https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#transcript-recovery).
   */
  jsonl_path: string;
  session_id: string;
  labels: Record<string, string>;
  /**
   * Current Notes text, empty when none is stored.
   * Null means unread this time (store busy or no Notes reader); read again.
   * Any other Notes read failure fails the call.
   * Plain text any caller and the agent can read: never store secrets.
   * See [Notes](https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes).
   */
  notes: string | null;
  /** Row insert time (RFC3339). */
  started_at: string;
  /** Last hook UPSERT time (RFC3339). */
  last_seen_at: string;
  /**
   * When the raw state last changed (RFC3339 UTC, millisecond precision), on every row.
   * Soft refreshes and same-state writes leave it; `state` may still show the earlier
   * settled value. `1970-01-01T00:00:00Z` when the raw state has not changed since
   * agent-director began recording it. Not a Displayed State's `since`. A Cursor row that get
   * or list finds lost reads `missing` at once; this moves when that mark is stored, which
   * can be after the read that first shows `missing`.
   */
  state_changed_at: string;
  /** Set when state moves to ended; omitted while live. */
  ended_at?: string | null;
  /**
   * Start of the launch in progress (RFC3339 UTC, millisecond precision); present only on a
   * pending row, omitted otherwise. It follows the row's live state: with `[state] settle_ms`
   * set, a row that left raw pending can still read pending without it for up to settle_ms.
   */
  launch_started_at?: string | null;
  /** Current raw-pending Codex Start cannot be watched. executable_unavailable means
   * no Codex program resolved. resume_goal means a paused/blocked/usage-limited goal,
   * or uncertainty about the intended provider context or app-server goal query.
   * Cold launch sockets alone do not exclude readiness. New Starts have no version
   * pin; legacy version_unqualified records remain readable. Open string; omitted
   * without a current record reason or after raw pending, even during settling.
   * Grants no authority; see docs/caller-contract.md#pending-rows-and-startup-screens. */
  readiness_unavailable?: string;
  /**
   * RFC3339 timestamp of the first check that noted this live row (left it
   * unverified, or noted it `unreported`); kept while later checks change
   * `liveness_note`, `unreported` included. Cleared together with
   * `liveness_note` when a check finds the agent process alive, except on a
   * pending row it notes `unreported` and a pending row noted
   * `provenance_conflict`, which keeps it; omitted/null while the row has no
   * note.
   */
  liveness_unverified_since?: string | null;
  /**
   * Reason token of the latest check that left this live row unverified (its
   * agent process could not be checked and tmux did not settle it), for
   * example `process_not_seen_session_present`,
   * `process_not_seen_tmux_unchecked`, `probe_eacces`, `tmux_server_changed`
   * or `provenance_conflict`; overwritten when the reason changes. Cleared
   * together with `liveness_unverified_since` when a check finds the agent
   * process alive, except on a pending row it notes `unreported` and a
   * pending row noted `provenance_conflict`, which keeps it; omitted/null
   * while the row has no note. Or `unreported`, on a pending row past the
   * pending grace period: its agent is alive, but no hook has reported since
   * its launch, so it may sit at an agent startup screen or idle at its
   * prompt. The row stays pending. To act on it: `readPane`, then `sendKeys`
   * with `allow_pending`; only a caller that looked should type. A later
   * check that finds the agent alive keeps the note; the agent's next hook
   * clears it, as does a Codex readiness move. `unreported` never replaces `provenance_conflict`.
   */
  liveness_note?: string | null;
  /**
   * The row's open permission requests (those still awaiting an answer: not acked by their relay
   * hook and not answered at the pane, decided or not), each with its delivery facts; populated
   * only when the row's live state is check_permission, `[]` otherwise. A row can read waiting,
   * working or ask_user while a request is still open: follow a tracked request with
   * `getPermission`.
   * Requests are never delayed by `[state] settle_ms`, so with it set ordinary raw-state
   * settling can also show any state (even ended or missing) with open requests listed, or
   * check_permission with `[]`, for up to settle_ms; entering or leaving a `displayed_state`
   * has no such bound (see `displayed_state`).
   */
  permission_requests: PermissionRequestInfo[];
  /**
   * Every permission request of the row that the agent's hooks have not proven gone
   * (`proven_gone_at` null), less Cursor requests of an earlier launch of the row, oldest first,
   * in any live state but ended and missing (`[]` on those). Unlike `permission_requests` it
   * also lists requests agent-director's records read closed (delivered, answered at the pane,
   * or recorded answered outside it), each with `unproven_since`. While it is not empty, a plain
   * `sendKeys` without `expect_pane_sha256`, and a `pause`, reject (`ErrDialogMaybeOpen`, or an
   * earlier relay refusal). It follows the row's live state and is never delayed by
   * `[state] settle_ms`, so with it set it can disagree with `state` for up to settle_ms.
   */
  unproven_requests: PermissionRequestInfo[];
  /**
   * The row's own relay-on and relay-off prompts, ordered by requested_at, relay-on before
   * relay-off, then numeric record order within each source (a deterministic tie-break,
   * not inter-source chronology). Own relay-on entries nest the identical unproven_requests
   * facts; relay-off entries stay open with request null and no request_token.
   * Raw ended/missing owners contribute none, without settling. Null only on a busy Family
   * read for a Claude Code or Codex row with stored relay_mode off (unknown, never an all-clear);
   * read again. Other rows keep their own arrays. Otherwise an array, [] when no known prompt.
   * The family summary is read after the row's own requests and may differ if facts change.
   * See docs/caller-contract.md "Permission relay" for recovery and tokenless answers.
   */
  outstanding_prompts: OutstandingPrompt[] | null;
  /**
   * Own and descendant prompts of both sources once each, ordered by requested_at, owner
   * instance_id, relay-on before relay-off, then numeric source record order. Raw-live owners
   * contribute through ended/missing intermediates; a
   * terminal row can still have live descendants. [] means no known prompt.
   * Busy means null (unknown, never an all-clear); read again.
   * Earlier row/request fields stay as read; own outstanding_prompts is also null exactly for
   * a stored relay-off Claude Code/Codex row. Other rows keep their earlier own arrays.
   * The family summary is read after the row's own requests and may differ if facts change.
   * Relay-off entries are open with request null and no request_token.
   * See docs/caller-contract.md "Permission relay" for recovery and tokenless answers.
   */
  family_outstanding_prompts: FamilyPrompt[] | null;
}

/** The ids whose full rows are requested, in order. */
export interface GetManyParams {
  /** One up to the configured Id Cap (20 by default), none empty or repeated. */
  instance_ids: string[];
}

/** Full get rows and ids without a record, each in input order. */
export interface GetManyResult {
  /** Exactly get's result for each found id. Always an array, never null. */
  spawns: GetResult[];
  /** Ids without a record. Always an array, never null. */
  not_found: string[];
}

/**
 * Parameters for sending keys. A call is plain, or a pane answer when
 * `request_token` is set: a pane answer needs `as`, `key` and
 * `expect_pane_sha256`, takes no `text`, and sends exactly one key with no Enter.
 */
export interface SendKeysParams {
  /** Id of the Spawn whose pane will receive the keys. */
  instance_id: string;
  /** Refuse unless the row still has this version from get or getMany; omitted is unguarded. */
  if_row_version?: number;
  /**
   * Text to deliver to the pane on a plain call. CR bytes stripped; LF preserved; Enter
   * appended unless `no_enter`. Empty or omitted text sends Enter only: it submits what is
   * already typed, such as a text a failed sendKeys left unsubmitted. Exclusive with `key`;
   * must be empty on a pane answer.
   */
  text?: string;
  /**
   * When true, also allows a pending row: a launch (spawn, reuse or resume)
   * whose agent has not reported in yet. Keys are delivered only to a
   * session started by the row's current launch. ended and missing rows are
   * still rejected. Does not bypass ErrCodexTurnErrored.
   */
  allow_pending?: boolean;
  /** Type `text` with no Enter after it (plain calls; a pane answer never presses Enter). */
  no_enter?: boolean;
  /**
   * One key to send instead of text, never followed by Enter: a named key (`"Escape"`,
   * `"Enter"`, `"Up"`, `"Down"`, `"Tab"`) or one character. Required on a pane answer.
   * Answer menus with key, not pasted text. Passes ErrCodexTurnErrored only; other guards remain.
   */
  key?: string;
  /**
   * The `pane_sha256` of the readPane the keys were chosen from: the pane is captured again
   * with the same `n_lines` (ANSI stripped) and compared byte for byte, `ErrPaneChanged` when it
   * differs (the error does not carry the new hash). Required on a pane answer. On a plain call
   * a matching hash also passes the hold of a request not proven gone (`ErrDialogMaybeOpen`)
   * and the ordinary Codex turn-error hold (`ErrCodexTurnErrored`);
   * every other refusal still applies. Never pass it from an automatic flow: it means a person
   * or LLM judged this exact screen.
   */
  expect_pane_sha256?: string;
  /** The `n_lines` of the readPane `expect_pane_sha256` came from. Defaults to 25. */
  n_lines?: number;
  /**
   * Makes the call a pane answer to this fallen-back permission request of the Spawn: one key
   * (`key`), no Enter, recorded as `pane_answer` `"sent"` with `decision` = `as`.
   * This records the key send, not ACP delivery, receipt or proof.
   */
  request_token?: string;
  /**
   * A pane answer's claimed verdict, recorded as its decision without screen verification or proof.
   * Before answering ACP, Cursor additionally requires the sent claim to match the selected
   * offered option's verdict.
   */
  as?: "allow" | "deny";
  /**
   * Busy send's options: this Message's Send Mode, Confirmed Delivery, Caller UUID (hyphenated
   * hexadecimal) and whether to also force Held Messages. Covered Agents only: naming any of them,
   * `false` and `"wait_turn"` included, when the row's current Launch is recorded `not_covered`
   * rejects with `ErrCantSend`, reason `agent_not_covered` (`errDetails` CantSendDetails), and
   * nothing is sent. Omit them for today's behaviour. Omitted on a Covered Agent, the Message takes
   * its Agent Defaults; a confirmed send needs `caller_uuid`, an unconfirmed one takes neither
   * `caller_uuid` nor `delivery_request_id` (`ErrInvalidFlags`).
   */
  send_mode?: SendMode;
  confirmed_delivery?: boolean;
  caller_uuid?: string;
  force?: boolean;
  /**
   * For an agent busy send does not cover: owns one native ordinary text attempt (1-128 letters,
   * digits, `_` or `-`); retry the same id and text to observe it without replay. For a Covered
   * Agent: a confirmed send's Message ID, any nonempty UTF-8, only with `caller_uuid`; omitted, AD
   * makes one, and given empty it is `ErrInvalidFlags`. Repeating the pair with the same text and
   * target returns the stored Result.
   */
  delivery_request_id?: string;
}

/**
 * A Covered Agent's accepted send returns its Message's current Result, stored Held before the
 * call returns (an unconfirmed send has no `caller_uuid` or `request_id`), and, with `force:
 * true`, its own force attempt as `force_result`. Other successful sendKeys calls return an empty
 * object, or native proof fields.
 */
export interface SendKeysResult extends Partial<DeliveryResult> {
  /** A send with `force: true` only: its force attempt, as forceDelivery returns it. */
  force_result?: ForceResult;
}

/** Parameters for capturing the agent's pane. */
export interface ReadPaneParams {
  /** Id of the Spawn whose pane will be captured. */
  instance_id: string;
  /** Trailing lines to return. Defaults to 25 when 0/omitted. A negative value is refused (ErrInvalidFlags). */
  n_lines?: number;
  /** When true return raw bytes (ANSI preserved); when false strip ANSI (default). */
  ansi?: boolean;
  /**
   * Accepted for surface symmetry with send-keys. ReadPane has no state
   * guard (any state including pending/ended/missing is always readable),
   * so this flag has no behavioral effect.
   */
  allow_pending?: boolean;
}

/** Captured pane text and its checksum. */
export interface ReadPaneResult {
  /** Captured pane text. */
  pane: string;
  /**
   * SHA-256, lowercase hex, of exactly the bytes of `pane`. Pass it as sendKeys' or
   * recordPaneAnswer's `expect_pane_sha256`, with the same `n_lines`, when acting on what this
   * pane shows; those compare it with the pane as readPane gives it by default (ANSI stripped).
   */
  pane_sha256: string;
}

/** Parameters for stopping the tracked agent. */
export interface KillParams {
  /** Id of the Spawn to kill. */
  instance_id: string;
  /** Refuse unless the row still has this version from get or getMany; omitted is unguarded. */
  if_row_version?: number;
}

/** Whether the call sent a kill. */
export interface KillResult {
  /** True exactly when a pane kill or a session kill was sent. */
  kill_sent: boolean;
}

/** Parameters for deciding one permission request. */
export interface DecideParams {
  /** Id of the Spawn whose open permission request is being decided. */
  instance_id: string;
  /** UUIDv4 token identifying the specific permission request to decide. Required (`ErrMissingRequestToken` when absent); optional here for backward-compatible call shape. */
  request_token?: string;
  /** Orchestrator verdict. */
  decision: "allow" | "deny";
  /** Accepted but ignored; a deny records decision_reason operator regardless of this value. */
  reason?: string;
  /**
   * Optional bound on the whole call, in milliseconds from its start (no default). Required
   * waits before recording, for the store or a request with no recorded settle instant, must
   * fit within it; otherwise `ErrStoreBusy`, nothing recorded, so a retry is safe. An expired
   * positive bound starts no new SQL, even if the store is free; already-entered SQL may continue.
   * Zero permits immediately available work within a fixed one-second allowance, with the store
   * free at once and no lock retries. Once
   * the verdict is recorded the call never rejects with `ErrStoreBusy`: the wait for the relay
   * hook's ack ends at the bound with `not_confirmed`. Pass at most your deadline minus 1 s.
   * Negative: `ErrInvalidFlags`.
   */
  max_wait_ms?: number;
}

/**
 * The request's delivery facts once the verdict is
 * recorded, read after decide's wait of at most 1 s for the relay hook's ack. `delivery` is
 * `"delivered"` or `"not_confirmed"` (poll `getPermission`, at the latest at `confirm_by`); a
 * request whose relay hook fell back rejects with `ErrRelayFallenBack` instead.
 */
export interface DecideResult extends RequestDelivery {
  delivery: "delivered" | "not_confirmed";
}

/** Parameters for reading one permission request. */
export interface GetPermissionParams {
  /** UUIDv4 token identifying the permission_requests row to fetch. Required; empty string rejected by the backend. */
  request_token: string;
}

/**
 * One permission request with its delivery facts.
 * A decided request can remain open until acknowledged. A recorded `decision` is not
 * the outcome: `delivery` is.
 */
export interface GetPermissionResult extends RequestDelivery {
  /** UUIDv4 token the row is keyed under (echoed back). */
  request_token: string;
  /** Autoincrement primary key of the permission_requests row. */
  request_id: number;
  /** Agent tool that triggered the permission request (e.g. "Bash", "Write"). */
  tool_name: string;
  /** Raw JSON string of the tool's input as stored in the DB. NOT a nested object — callers parse it themselves. */
  tool_input: string;
  /** RFC3339 timestamp when the permission request row was created. */
  requested_at: string;
  /**
   * "allow" or "deny" once decided; null while undecided, and
   * for a recordPaneAnswer claiming unknown.
   */
  decision?: "allow" | "deny" | null;
  /**
   * Canonical decision-reason string: "operator" | "timeout" | "find_missing" | "ended" for deny
   * rows ("find_missing" / "ended": still undecided when a shared check marked its spawn missing, or
   * when its spawn ended or was resumed, and closed); "pane" | "pane_outside" | "tool_ran" for a
   * request answered through sendKeys or a Cursor native choice ("pane"), recorded outside
   * ("pane_outside"), or carrying tool execution evidence ("tool_ran"). Pane claims do not establish
   * ACP delivery, receipt or proof. Initially null while undecided without an outside claim, and
   * for an allow from decide. Validated Cursor execution proof fills a missing reason with
   * "tool_ran" while preserving any earlier verdict and non-null reason.
   */
  decision_reason?: "operator" | "timeout" | "find_missing" | "ended" | "pane" | "pane_outside" | "tool_ran" | null;
  /** RFC3339 timestamp when the verdict was written; null while undecided. */
  decided_at?: string | null;
}

/**
 * Record that a fallen-back permission
 * request was answered outside agent-director. It types nothing.
 */
export interface RecordPaneAnswerParams {
  /** Token of the permission request answered outside agent-director. */
  request_token: string;
  /**
   * How it was answered, as the caller claims: "allow", "deny", or "unknown" when the answer was
   * not seen (pass "unknown" unless it was). Stored, never checked; it never authorizes a Cursor
   * ACP answer or supplies execution proof.
   */
  as: "allow" | "deny" | "unknown";
  /** The `pane_sha256` of the readPane that showed it answered; compared byte for byte. */
  expect_pane_sha256: string;
  /** The `n_lines` of that readPane. Defaults to 25. */
  n_lines?: number;
}

/** The request as recordPaneAnswer recorded it. */
export interface RecordPaneAnswerResult {
  /** The request's token (echoed back). */
  request_token: string;
  /** Always "outside". */
  pane_answer: "outside";
  /** The claim recorded. */
  pane_as: "allow" | "deny" | "unknown";
  /** The claim when "allow" or "deny"; null for "unknown". */
  decision: "allow" | "deny" | null;
  /** Always "pane_outside". */
  decision_reason: "pane_outside";
}

/** Replace or clear an existing row's Notes. */
export interface SetNotesParams {
  /** Id of the row whose Notes will change. */
  instance_id: string;
  /**
   * Replacement text; empty clears.
   * Plain text any caller and the agent can read: never store secrets.
   * See https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes.
   */
  notes: string;
}

/** The row whose Notes write committed. */
export interface SetNotesResult {
  instance_id: string;
}

// ---------------------------------------------------------------------------
// err_details shapes
//
// AgentDirectorError.errDetails carries one of these for the errors that give
// facts as fields (ErrInternal includes PaneKeySentDetails and LaunchPreparationDetails); it is null for
// every other error.
// ---------------------------------------------------------------------------

/** ErrTooManyIds's errDetails: the Id Cap in force for the refusing call. */
export interface TooManyIdsDetails {
  /** Maximum number of ids accepted in one call. */
  id_cap: number;
}

/** ErrInvalidNotes's errDetails: the failed rule and byte limit. */
export interface InvalidNotesDetails {
  /** Rules are checked in this order. */
  rule: "invalid_utf8" | "nul_byte" | "too_long";
  limit_bytes: 1024;
}

/** ErrRowChanged's errDetails: the current row version and raw lifecycle state; nothing was sent or killed. */
export interface RowChangedDetails {
  row_version: number;
  state: string;
}

/**
 * `ErrCantSend`'s `errDetails`: class `cant_send`, the reason (such as `agent_not_covered`),
 * whether a new send may carry the Message and with what (`new_send` for `agent_not_covered`:
 * the same call without busy-send options; also for `steer_unsupported`, `held_count`,
 * `held_bytes` and `id_conflict`, whose Message may go as a new send under a new
 * `delivery_request_id`). `limit` holds a refused limit's actual and allowed values
 * (`text_bytes`, `prompt_size`, `held_count`, `held_bytes`); `result` is an `id_conflict`'s
 * owner Result.
 */
export interface CantSendDetails {
  class: "cant_send";
  reason: string;
  resend_safe: boolean;
  retry_with: string;
  limit?: { actual: number; allowed: number };
  result?: DeliveryResult;
}

/**
 * `ErrSendAcceptedForceFailed`'s `errDetails`: the exact accepted Message Result,
 * with its confirmed pair when present. No force outcome is reported; a force
 * stored before the failure retains its authority and recovery.
 */
export interface SendAcceptedForceFailedDetails {
  result: DeliveryResult;
}

/**
 * `ErrSpawnNotPausable`'s `errDetails`: its cause. `agent_not_covered` when pause refuses
 * `only_if_waiting` for an agent busy send does not cover; on a Covered Agent `only_if_waiting`
 * refuses `not_waiting` (with `observed_state`, the raw state) or `turn_pending`, changing
 * nothing. A pause claim standing on the Launch answers a pause, with or without the option,
 * signalling nothing (see `PauseParams.only_if_waiting` for the exceptions): `pause_in_progress`,
 * `pause_uncertain` (past the claiming pause's deadline, its signal intent has no outcome), or
 * the earlier pause's recorded outcome replayed (`exit_uncertain` with `signal_sent` true; a
 * failure's cause, or `pause_uncertain` with none, `signal_sent` omitted). A covered agent's
 * keyless pause adds
 * `signal_sent` (whether its SIGTERM was sent, absent when not known) and one of
 * `agent_process_unverifiable`, `launch_changed`, `signal_unsupported`, `signal_uncertain`,
 * `exit_uncertain` (signalled, exit not verified within the budget), `budget_exhausted` (the
 * budget ran out at a store read or write, or before the signal), `owned_process_running`,
 * `owned_process_unverifiable` or `destination_unfenced`.
 */
export interface NotPausableDetails {
  cause: string;
  signal_sent?: boolean;
  /** The raw lifecycle state pause observed, for cause `not_waiting` only. */
  observed_state?: string;
}

/**
 * ErrPauseTimeout's errDetails after exit keys were sent but ended was not
 * observed. Pass the outcome to a caller that can inspect the session and
 * decide before more input; it does not prove a prompt is open or why exit is delayed.
 */
export interface PauseTimeoutDetails {
  /** Session inspection and a caller's decision are required before further input. */
  inspection_required: true;
  /** tmux accepted /exit and Enter; the agent's consumption is unknown. */
  exit_keys_sent: true;
  /** The row was not observed to reach ended before the deadline. */
  exit_confirmed: false;
  /** Last raw state read, not a judgement about the pane. */
  row_state: string;
}

/**
 * One other open request of the Spawn in
 * {@link RelayFallenBackDetails}.
 */
export interface OpenRequestFacts {
  request_token: string;
  tool_name: string;
  requested_at: string;
  delivery: Delivery;
  hook_alive: boolean | null;
  pane_answer: PaneAnswer;
}

/**
 * ErrRelayFallenBack's errDetails (from decide, a plain
 * sendKeys and pause): the request that fell back (its fields and delivery facts), the Spawn's
 * state and its other open requests (null when they could not be read).
 */
export interface RelayFallenBackDetails extends PermissionRequestInfo {
  state: string;
  open_requests: OpenRequestFacts[] | null;
}

/**
 * ErrDialogMaybeOpen's errDetails (from a plain sendKeys without `expect_pane_sha256`, and
 * from pause): the oldest request of the Spawn that holds the dialog (not proven gone, less a
 * Cursor request of an earlier launch), with its fields and delivery facts (how
 * agent-director's records say it closed, `delivery` and `pane_answer`, and since when,
 * `unproven_since`), the Spawn's state, and the Spawn's other such requests (as
 * `unproven_requests` lists them), oldest first.
 */
export interface DialogMaybeOpenDetails extends PermissionRequestInfo {
  state: string;
  unproven_requests: PermissionRequestInfo[];
}

/**
 * ErrPaneAnswerInProgress's errDetails: another
 * pane answer on the request is still being sent.
 */
export interface PaneAnswerInProgressDetails {
  request_token: string;
  pane_as: string;
  pane_intent_at: string;
  /** true when its sender process runs; null when it cannot be checked. */
  sender_alive: boolean | null;
  /** When the sender cannot be checked, the time the intent stops counting; else null. */
  not_before: string | null;
}

/**
 * ErrClaimTooSoon's errDetails: retry recordPaneAnswer
 * at `not_before` (null only while the request's relay hook is seen running).
 */
export interface ClaimTooSoonDetails {
  request_token: string;
  hook_alive: boolean | null;
  hook_gone_at: string | null;
  not_before: string | null;
}

/**
 * The errDetails of an ErrInternal from a pane answer
 * (`sendKeys` with `request_token`) whose key was sent but whose record of it failed: the key
 * reached the pane, so read it before anything else is sent.
 */
export interface PaneKeySentDetails {
  key_sent: true;
  request_token: string;
}

/**
 * ErrSubmissionUnconfirmed's three-field errDetails for failed fallback hook
 * observation: pending Codex/Claude, ordinary waiting Codex (first and later sends),
 * or fresh waiting Claude. Submission remains unknown despite keys_sent.
 * Native and paste outcomes use the generic errDetails record.
 */
export interface SubmissionUnconfirmedDetails {
  keys_sent: true;
  submission_confirmed: false;
  row_state: string;
}

/**
 * ErrPaneChanged's errDetails. It never carries the pane's
 * new hash: read the pane again before any retry.
 */
export interface PaneChangedDetails {
  n_lines: number;
  request_token?: string;
}

/** ErrInternal's known launch refusal; neither cause starts an agent. */
export interface LaunchPreparationDetails {
  /** Adapter availability needs an adapter-capable CLI image; check for a remaining helper group before retrying cleanup. */
  cause: "launch_adapter_unavailable" | "goal_helper_cleanup_unverified";
}

/** A refusal specific to the requested Source. Ordinary errors omit these details. */
export interface ResumeFromDetails {
  resume_from: string;
  /** Present only when the Source transcript is empty. */
  cause?: "transcript_empty";
}

/** ErrResumeFromMismatch reports only the differing parts, in the order shown. */
export interface ResumeFromMismatchDetails extends Pick<ResumeFromDetails, "resume_from"> {
  differs: ("agent" | "cwd" | "account_folder")[];
}

/** Structured ErrSpawnNotResumable refusals. Other refusals can have no details. */
export type NotResumableDetails =
  | { cause: "covering_version_unavailable"; provider: string }
  | { cause: "covering_version_lacks_resume_from"; provider: string; resume_from: string }
  | { cause: "resume_from_changed"; resume_from: string }
  | { cause: "resume_from_launch_not_gone"; resume_from: string };

/** ErrSessionInUse's errDetails: one observed holder in this store, not a lease. */
export interface SessionInUseDetails {
  /** The session the call would resume. */
  session_id: string;
  /** Present only when the session was selected from another row. */
  resume_from?: string;
  holder_instance_id: string;
  holder_state: "pending" | "waiting" | "working" | "ask_user" | "check_permission";
}

/** Parameters for relaunching a finished Target. */
export interface ResumeParams extends AgentDefaultParams {
  /** Delivery for this Claude launch only; omission reads its recorded Template. Neither states busy_send or typed: ErrDeliveryMissing. Other agents leave delivery out. */
  delivery?: DeliverySetting;
  /** Id of the finished (ended or missing) Target to relaunch. */
  instance_id: string;
  /**
   * Source row id in this store. Omitted, empty or equal to instance_id
   * resumes the Target's own current session. A Claude Target can adopt a
   * Source's current session and transcript when agent, cwd and account folder
   * match. The Target keeps its settings and busy-send conversation.
   * The Source stays unchanged.
   */
  resume_from?: string;
  /**
   * permissions.allow entries for this Claude launch only, in caller order;
   * never saved. Omitted or empty adds none. Codex/Cursor refuse non-empty
   * lists with ErrPermissionsUnsupported after state and any Target session-ID check.
   */
  allow?: string[];
}

/**
 * Resume selects the Target's or Source's current session.
 * Archived sessions remain listed for inspection only.
 * Stored session selectors and Claude print mode are removed from replay;
 * cloud controls also lose their values when selector removal leaves no parsed
 * environment/pool context. Other arguments and option-owned values survive.
 * Claude inputs missing a recognized required value get literal filtering only;
 * parsed-role preservation applies when all required values are present.
 * The saved prompt (operands, an unowned -- and what follows; an unknown
 * option's next word counts) is never replayed. Altered Claude short clusters
 * are re-encoded only when needed to preserve their original parsed meaning;
 * otherwise their order and spelling survive. Stored agent_args are unchanged.
 * Resume moved the Target to `pending` with the selected session and archived
 * any displaced session in the Target's current life. A watched
 * Codex Start can reach `waiting` on its log evidence before First Input/SessionStart;
 * otherwise waiting follows report-in (Cursor: verified first prompt). Readiness adds
 * no session/transcript/provenance facts or typing; real hooks record session facts.
 * A plain First Input continues the selected conversation. See
 * docs/caller-contract.md#pending-rows-and-startup-screens.
 * Cursor loads the latest saved session asynchronously with no fresh fallback;
 * returning does not confirm runtime, load or requested mode success.
 */
export interface ResumeResult {
  /** Same id that was passed in (resume preserves it). */
  instance_id: string;
  /**
   * Cursor grants no trust: `"failed"` by default (ACP pre-trust unsupported),
   * `"skipped"` with the stored opt-out; never `"ok"`. Resume preserves that choice
   * until the next spawn or reuse. Permission policy is independent.
   * For Claude/Codex, what the launch's folder-trust pre-trust did. `"ok"`: the folder trust took effect
   * (claude: the entry was written to `.claude.json`; codex: the launch carries the folder
   * trust and the hook-trust bypass). `"skipped"`: pre-trust was off for this launch because the row records that
   * the row's latest spawn turned it off (`no_pre_trust`); nothing was attempted.
   * `"failed"`: pre-trust was attempted and the entry was not written (a claude agent: the
   * `.claude.json` file is missing, or could not be read, parsed or written, or the row's
   * `extra_env` sets `CLAUDE_CONFIG_DIR` to a path that is not absolute; a codex agent: the
   * row's `extra_env` sets `CODEX_HOME` to a path that is not absolute, and the launch
   * carries neither the folder trust nor the hook-trust bypass); the agent may stop at its
   * folder-trust prompt. A pre-trust failure never fails the resume.
   */
  pre_trust: "ok" | "skipped" | "failed";
}

/** Params for sweep and its find-missing alias; neither takes CLI flags. */
export interface SweepParams {
  /**
   * Accepted but not sent: neither CLI spelling takes flags, so
   * this value has no effect. The call is bounded by the Client's
   * `callTimeoutMs` like every other verb.
   */
  timeout_ms?: number;
}

/** Retained compatibility name for sweep parameters. */
export interface FindMissingParams extends SweepParams {}

/**
 * An agent whose raw state was live at selection, even if it later finished,
 * changed, disappeared or could not be checked.
 */
export interface SweepCheck {
  instance_id: string;
  state: StatusResult["state"];
  displayed_state?: StatusResult["displayed_state"];
  /** Stored family projection; its freshness is unconfirmed. */
  family_state: "working" | "waiting";
  idle_screen_availability: IdleScreenAvailability;
  process_liveness: ProcessLiveness;
  /** Exactly the three independent main-field records, including unknowns. */
  confirmations: Confirmations;
  /** Coverage: eligible adapters attempted or inapplicable, not fields confirmed. */
  completion: "complete" | "incomplete";
  /** Null when complete. Unattempted work adds no evidence timestamps. */
  reason: "deadline" | "busy" | "unreadable" | "stale_observation" | "no_evidence" |
    "commit_unconfirmed" | "unsupported" | "unattempted" | null;
}

/** A reported tmux session labelled by this store whose instance id has no row. */
export interface UnownedSession {
  instance_id: string;
  tmux_socket: string;
  tmux_session_id: string;
  tmux_session_name: string;
  /** tmux session creation time, RFC 3339 in UTC. */
  created_at: string;
}

/** One bounded shared check pass; no input, answer, restart or signal authority. */
export interface SweepResult {
  /**
   * Sorted agents whose raw state was live in the initial snapshot; never null.
   * Rows already ended or missing are omitted; selected agents remain even if
   * they later finish, change, disappear or cannot be checked.
   */
  checks: SweepCheck[];
  /**
   * Number of rows this sweep marked `missing` (the length of `ids`); a Codex
   * row it moved to `ended` is not counted. Zero is a normal result when
   * nothing needed marking.
   */
  count: number;
  /**
   * Sorted ids of rows this sweep marked `missing`, on process or tmux
   * evidence: rows whose agent process (the SessionStart one or the recorded
   * pane's) is dead, and rows whose process could not be checked and tmux
   * found no session or pane of their current launch; a pending row only past
   * the pending grace period, and never while the spawn, reuse or resume that
   * began its launch still runs, except a Cursor row whose exact recorded
   * gateway is gone, which neither protects. A row whose guarded write found
   * it changed or gone, or failed, is in neither list, and so is a Codex row
   * the sweep moved to `ended` (its agent process gone and an end report held)
   * and a pending row the sweep notes `unreported` (its agent alive) or finds
   * already noted so. `missing` is a check's judgement on available evidence,
   * not proof that the agent has exited. Never null; [] when none.
   */
  ids: string[];
  /** Number of live rows this sweep left unverified (the length of `unverified_ids`). */
  unverified: number;
  /**
   * Sorted ids of live rows this sweep left unverified with a liveness note,
   * whether it wrote the note or found it already current: rows whose agent
   * process could not be checked and which tmux did not mark, for example
   * because their own session is present, tmux could not tell or was
   * unavailable, or tmux was not called. Never a pending row inside the
   * pending grace period or while its launch runs. A row whose guarded write
   * found it changed or gone, or failed, a row whose note was cleared, and a
   * pending row noted `unreported` (its agent alive, no hook reported since
   * its launch; find it by `liveness_note` in `get` or `getMany`) are in neither
   * list. Never null; [] when none.
   */
  unverified_ids: string[];
  /**
   * Read-only report from all recorded sockets (finished rows included) and
   * the caller's default server, within the pass's shared tmux budget.
   * Sorted by socket then session id. Always an array; [] does not prove
   * absence when a socket stopped, failed or exhausted the budget.
   */
  unowned_sessions: UnownedSession[];
}

/** Retained compatibility name for the common sweep result. */
export interface FindMissingResult extends SweepResult {}

/** The minimum finished-row age for cleanup. */
export interface ExpireParams {
  /**
   * Duration override (e.g. "7d", "2h", "0d"). When omitted, the config
   * default (defaults.expire_retention_days) applies.
   */
  older_than?: string;
}

/** Rows deleted or kept by the cleanup. */
export interface ExpireResult {
  /**
   * Number of rows deleted (the length of `ids`): rows deleted after tmux
   * showed no session of the agent (Gone) and its recorded process was not
   * seen running. Zero is a legitimate result when no row was deleted.
   */
  count: number;
  /**
   * Sorted ids of the rows deleted after tmux showed no session of the agent
   * (Gone) and its recorded process was not seen running, each only while
   * the row was unchanged since expire examined it. Never null; `[]` when
   * none.
   */
  ids: string[];
  /**
   * Number of selected rows kept rather than deleted (the length of
   * `kept_ids`), for example because the agent's process or a session of the
   * agent (its own, or a leftover of an earlier launch) may still run, tmux
   * could not be checked or answered from a different server, the run's tmux
   * time budget (`sweep_budget_seconds`) was spent, or the row changed after
   * it was examined.
   */
  kept: number;
  /**
   * Sorted ids of the selected rows kept rather than deleted, each reported
   * with its reason in the trail (`ad.expire.kept`). tmux problems and a
   * failed delete of one row never fail the run: the row is kept. A failed
   * read of the selected rows fails the run. A row another caller removed
   * first is in neither list. Never null; `[]` when none.
   */
  kept_ids: string[];
}

/** Parameters for writing a named template. */
export interface MakeTemplateParams extends AgentDefaultParams {
  /** Store busy_send or typed; required when agent is claude, else ErrDeliveryMissing. Agent-less Templates may omit it; other named agents leave delivery out. */
  delivery?: DeliverySetting;
  /** Template filename (without extension). Must be filename-safe. Required. */
  name: string;
  /** Default working directory to bake in. */
  cwd?: string;
  /**
   * The agent the template belongs to, such as `"claude"` (Claude Code), `"codex"` (Codex) or `"cursor"` (Cursor);
   * case-sensitive, empty or absent means not given. Required when the template bakes in
   * `agent_args` (otherwise `ErrTemplateAgentMissing`); a Codex or Cursor template cannot bake in
   * `allow`, `deny` or `ask` (`ErrPermissionsUnsupported`). An unrecognized value is refused
   * with `ErrTemplateMalformed` (`ErrAgentInvalid` is spawn's per-call refusal). A spawn
   * that names no agent takes it from the template.
   */
  agent?: string;
  /** Default relay mode: "on" | "off" | "" (inherit). */
  relay_mode?: string;
  /**
   * Default arguments. Non-empty per-call `agent_args` replaces the list but
   * keeps a matching pane-only Template's settings listed in docs/experimental.md.
   * A pane-only Template may leave its model for spawn to supply. Cursor uses
   * the same supported argument subset as spawn. Unsupported forms return
   * `ErrSpawnDeniedFlag` before writing.
   */
  agent_args?: string[];
  /**
   * Env-var overrides to bake in. A key spawn would refuse is refused here with
   * `ErrReservedEnvKey` and nothing is written: `AGENT_DIRECTOR_*` keys, `HOME`
   * (any value), and a key that is not a valid env-var name (empty, or
   * containing `=` or a NUL character); the description says which. Set an absolute
   * `CLAUDE_CONFIG_DIR` (Claude Code) or `CODEX_HOME` (Codex) to give the agent its
   * own config folder.
   */
  extra_env?: Record<string, string>;
  /** Label k=v entries to bake in. */
  label?: string[];
  /** permissions.allow entries. */
  allow?: string[];
  /** permissions.deny entries. */
  deny?: string[];
  /** permissions.ask entries. */
  ask?: string[];
  /**
   * When true, an existing template at this name is replaced atomically
   * via a sibling-tempfile + rename. When omitted or false, the
   * existing-template rejection runs (v0.4.2 behaviour).
   */
  overwrite?: boolean;
}

/** The template's saved path. */
export interface MakeTemplateResult {
  /** Absolute path of the written template TOML file. */
  path: string;
}

/** Filters for listing tracked agent rows. */
export interface ListParams {
  /**
   * Filter by state (multiple values OR together). A row matches when its `state` or its
   * `displayed_state` is one of the values, so `"working"` keeps a working row that shows
   * `idle_screen`, and `"idle_screen"` keeps it too; `"needs_intelligence"` is accepted and
   * matches only a row showing it. Applied before `limit`.
   */
  state?: string[];
  /** Filter by label k=v pairs (multiple entries AND together). */
  label?: string[];
  /** Filter by parent_id exact match. */
  parent?: string;
  /** Filter by canonicalized cwd exact match. */
  cwd?: string;
  /** Filter by tmux session name exact match. */
  tmux_session_name?: string;
  /** Cap result count. 0/omitted means no cap. A negative value is refused (ErrInvalidFlags). */
  limit?: number;
}

/** Matching tracked agent rows. */
export interface ListResult {
  /** Matching Light Rows. Empty array when none match (never null). */
  spawns: ListRow[];
}

/** The id whose subagent records are requested. */
export interface ListSubagentsParams {
  /** Id of the Spawn whose subagents to list. */
  instance_id: string;
}

/**
 * One subagent record. Every key is always present; a field with
 * no known value is `null`. Each time is an RFC3339 UTC string with millisecond precision
 * (trailing zeros dropped, no fraction on a whole second), exactly as the CLI prints it.
 */
export interface SubagentRecord {
  /** Experimental reading; unknown without evidence belonging to this child. */
  context: ContextReading;
  /** The subagent's id, unique among the records shown for its row. */
  subagent_id: string;
  /** The id of the row (agent) the subagent belongs to. */
  instance_id: string;
  /** The session of the event that created the record; never changed after. */
  session_id: string | null;
  /** The subagent's type. */
  subagent_type: string | null;
  /** The short description the launching call gave the subagent; never the prompt text. */
  description: string | null;
  /** The model the subagent runs. */
  model: string | null;
  /**
   * What launched the subagent: `"agent"` (the row's own agent, so `parent_id` is the row's
   * instance_id) or `"subagent"` (another subagent, so `parent_id` is that subagent's id).
   */
  parent_type: "agent" | "subagent" | null;
  /** The instance_id or the parent subagent's id, as `parent_type` says. */
  parent_id: string | null;
  /** The id of the tool call that launched the subagent. */
  tool_use_id: string | null;
  /** `"background"` or `"foreground"`. */
  run_mode: "background" | "foreground" | null;
  /** When the subagent first started. */
  first_started_at: string | null;
  /** When the subagent's latest run started. */
  started_at: string | null;
  /** When the subagent last stopped; null if it never has (kept when it runs again). */
  stopped_at: string | null;
  /** When the subagent was judged lost; null unless it was. */
  lost_at: string | null;
  /**
   * `"running"` (started, neither stopped nor judged lost), `"stopped"` (its agent reported it
   * finished) or `"lost"` (judged gone without a stop report).
   */
  state: string;
  /**
   * Why the subagent is no longer running; null exactly while `state` is `"running"`:
   * `"stop_event"` (its agent reported it finished), `"absent_from_snapshot"` (a snapshot of the
   * agent's running background tasks did not list it) or `"agent_gone"` (its agent ended, went
   * missing or began a new launch).
   */
  close_reason: "stop_event" | "absent_from_snapshot" | "agent_gone" | null;
}

/** The current life's subagent records and tracking status. */
export interface ListSubagentsResult {
  /**
   * Whether the row's launch registered subagent tracking: false for a row launched before
   * subagent tracking existed, which has no records, and false for a row whose launch
   * registers no subagent events; true for any other row.
   */
  tracked: boolean;
  /**
   * Every subagent record of the row's current life, across every launch of it, ordered by
   * `first_started_at` ascending (a null one last), then `subagent_id`. Empty array when it has none.
   */
  subagents: SubagentRecord[];
}

/** Parameters for asking a waiting agent to exit. */
export interface PauseParams {
  /** Id of the Spawn to pause gracefully. */
  instance_id: string;
  /**
   * Pause only an agent proven waiting with no turn pending. Covered Agents only. With `true`, the
   * coverage the row's current Launch recorded decides first, in any state: `not_covered` rejects
   * with `ErrSpawnNotPausable`, `errDetails` NotPausableDetails cause `agent_not_covered`, nothing
   * ended. On a covered Launch one store transaction checks the raw state and delivery records:
   * not waiting rejects with cause `not_waiting` (`observed_state` holds the state), and a turn
   * pending (input not started, a prompt with incomplete output, or a pending force) with
   * `turn_pending`, each changing nothing and retryable; otherwise pause claims the Launch, so no
   * input is issued to it after the claim, and ends the agent keylessly, Held Messages kept. With
   * or without this option, a pause of a Launch whose claim stands signals nothing and gets the
   * claim's answer: `pause_in_progress`, `pause_uncertain`, or the claiming pause's recorded
   * `exit_uncertain` (`signal_sent` true) or failure (its cause, or `pause_uncertain`); a claim
   * abandoned before its signal intent is instead released and the pause goes on as if none
   * stood. Once the agent's exit is known (the claim ended, or recorded `paused`) or, with this
   * option, the Launch ended with no claim, pause of a finished row resolves as a no-op and of a
   * live row finishes the shutdown with no signal. The claim and its fence end only at Launch End
   * with exit evidence (kill establishes it) or a new Launch, judged on its own. Table:
   * docs/caller-contract.md#standing-pause-claims. `false` or omitted is today's pause, which
   * signals only while no claim stands.
   */
  only_if_waiting?: boolean;
}

/** Successful pause calls return an empty object. */
// eslint-disable-next-line @typescript-eslint/no-empty-object-type
export interface PauseResult {}

/** Parameters for forcing an agent's Held Messages. */
export interface ForceDeliveryParams {
  /** Id of the agent whose Held Messages to force. */
  instance_id: string;
}

/** A confirmed Message's pair: its Caller UUID and Message ID. */
export interface DeliveryPair {
  caller_uuid: string;
  request_id: string;
}

/**
 * One force attempt's outcome. `force_id` is AD-made; `ended_at` is null while `pending` or
 * `running`; `carried_pairs` lists the carried Messages' confirmed pairs in carried order, and
 * `carried_results` the Results of those still retained, in the same order (shorter once one has
 * expired). A force call (forceDelivery, sendKeys with `force: true`) resolves with one of the four
 * call outcomes; only a read of a stored attempt (getForce, `delivery.force`) may show `running`,
 * with `reason` `""`, while that attempt's call has not returned.
 */
export interface ForceResult {
  force_id: string;
  outcome: ForceOutcome;
  reason: ForceReason;
  started_at: string;
  ended_at: string | null;
  carried_pairs: DeliveryPair[];
  carried_results: DeliveryResult[];
}

/**
 * A force_result's outcome. A force call resolves with `handed_over`, `pending`, `refused` or
 * `failed`; `running` appears only on reads, while the attempt's call has not returned. `pending`
 * means an issued prompt's admission can still arrive; `running` says nothing about admission.
 */
export type ForceOutcome = "handed_over" | "pending" | "refused" | "failed" | "running";

/**
 * A force_result's reason: why it was refused or failed, that it is `awaiting_admission` while
 * `pending`, `admitted` once `handed_over`, or `""` while `running`. Other strings may be added
 * later.
 */
export type ForceReason =
  | "admitted"
  | "awaiting_admission"
  | "no_held_messages"
  | "handover_in_progress"
  | "earlier_message"
  | "input_unresolved"
  | "agent_starting"
  | "launch_ended"
  | "route_unavailable"
  | "not_submitted"
  | "not_issued"
  | "admission_unknown"
  | "agent_not_covered"
  | "record_deleted"
  | ""
  // eslint-disable-next-line @typescript-eslint/ban-types -- Preserve literal completions while accepting other strings.
  | (string & {});

/**
 * forceDelivery's result: this attempt, stored before the call returns (each call its own, within
 * about 15 seconds), which getForce reads again by `force_id`. Every outcome is a success. When
 * the row's published current Launch is recorded `not_covered` it is `refused`, reason
 * `agent_not_covered`.
 */
export interface ForceDeliveryResult {
  force_result: ForceResult;
}

/** A durable lookup's answer. `unknown` and `retention_expired` are not permission to resend. */
export type Lookup = "found" | "unknown" | "retention_expired";

/** Parameters for reading a force attempt. */
export interface GetForceParams {
  /** A force_result's `force_id`: a hyphenated hexadecimal UUID. */
  force_id: string;
}

/**
 * getForce's answer: `force_result` is null unless `lookup` is `found`; its outcome may be
 * `running` while the attempt's call has not returned. Reads durable facts only.
 */
export interface GetForceResult {
  lookup: Lookup;
  force_result: ForceResult | null;
}

/** Parameters for reading a confirmed Message's Result by its pair. */
export interface GetDeliveryParams {
  /** The send's Caller UUID: a hyphenated hexadecimal UUID, either case. */
  caller_uuid: string;
  /** The send's Message ID: nonempty UTF-8. */
  delivery_request_id: string;
}

/** What a non-Final Result waits on. */
export interface DeliveryWait {
  reason: string;
  since: string;
  earlier?: DeliveryPair;
}

/**
 * A confirmed Message's Result. Never holds Message text or raw evidence. `resend_safe` and
 * `retry_with` are `true`/`"new_id"` only for `not_started`; `wait` is null when `final`.
 */
export interface DeliveryResult {
  caller_uuid?: string;
  request_id?: string;
  class: "held" | "queued" | "delivered_confirmed" | "sent_unconfirmed" | "not_started";
  final: boolean;
  reason: string;
  resend_safe: boolean;
  retry_with: "new_id" | "none";
  wait: DeliveryWait | null;
  forced: boolean;
  instance_id: string;
  launch_token: string | null;
  session_id?: string;
  evidence_kind: string | null;
  record_id?: string;
  record_sha256?: string;
  outcome: "submitted" | "not_started" | "submission_unconfirmed" | "partial_input_unconfirmed";
}

/** getDelivery's answer: `result` is null unless `lookup` is `found`. Reads durable facts only. */
export interface GetDeliveryResult {
  lookup: Lookup;
  result: DeliveryResult | null;
}

/** The version call takes no parameters. */
// eslint-disable-next-line @typescript-eslint/no-empty-object-type
export interface VersionParams {}

/** The installed npm package's version. */
export interface VersionResult {
  /** npm package version (e.g. "0.5.0"). Sourced from the installed agent-director package's package.json — not the CLI binary. */
  version: string;
  /** CLI binary's full git SHA. "unknown" for unstamped builds. */
  commit: string;
  /** Directory the CLI binary keeps agent-director's files in: "~/.config/agent-director", unexpanded, for every HOME. */
  config_dir: string;
}
