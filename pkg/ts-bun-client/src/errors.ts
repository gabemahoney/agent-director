// TS-only allow-list — imported so the drift test can reference the same
// constant. See src/internal/tsOnlyErrors.ts for the full rationale.
export { TS_ONLY_ERROR_NAMES } from "./internal/tsOnlyErrors.js";

/**
 * AgentDirectorError — base class for all typed errors surfaced by this
 * client library.
 *
 * `verb` names the callable verb that triggered the error (e.g. "spawn").
 * `errName` is the canonical error name from the Go errnames catalog.
 * `errDescription` is the human-readable description from the subprocess error envelope.
 * `errDetails` is the envelope's optional `err_details` object (b.146 rule 15): the facts of a
 * refusal that gives them as fields (ErrRelayFallenBack, ErrPaneAnswerInProgress,
 * ErrClaimTooSoon, ErrPaneChanged, ErrDialogMaybeOpen, and the ErrInternal of a pane answer whose key was sent; see
 * `RelayFallenBackDetails` and its siblings in types.ts), or null when the envelope carries none.
 * `message` is formatted as "${errName}: ${errDescription}".
 */
export class AgentDirectorError extends Error {
  /** Verb that triggered this error (e.g. "spawn", "status"). Empty for lifecycle ops. */
  readonly verb: string;
  /** Canonical error name, matching the Go errnames catalog (e.g. "ErrSpawnNotFound"). */
  readonly errName: string;
  /** Human-readable description forwarded from the subprocess error envelope. */
  readonly errDescription: string;
  /**
   * The envelope's `err_details` object, as sent; null when it carries none (b.146 rule 15).
   * Read fields from it, never from errDescription.
   */
  readonly errDetails: Readonly<Record<string, unknown>> | null;

  constructor(
    verb: string,
    err_name: string,
    err_description: string,
    err_details?: Readonly<Record<string, unknown>> | null
  ) {
    super(`${err_name}: ${err_description}`);
    this.verb = verb;
    this.errName = err_name;
    this.errDescription = err_description;
    this.errDetails = err_details ?? null;
    this.name = this.constructor.name;
    // Restore the prototype chain (required when extending built-ins in ES5 targets).
    Object.setPrototypeOf(this, new.target.prototype);
  }
}

// ---------------------------------------------------------------------------
// TS-only error classes
//
// The following classes have no counterpart in pkg/api/errnames/catalog.json.
// Their names are centralised in src/internal/tsOnlyErrors.ts::TS_ONLY_ERROR_NAMES
// (exported from this file for convenience). The catalog-drift test imports
// that constant and filters these names out before comparing against the Go
// catalog, so CI never flags them as unexpected.
//
//   "ErrClientClosed"              — client lifecycle
//   "ErrBunVersionTooOld"          — runtime version guard
//   "ErrConsumerSignal"            — subprocess killed by OS signal (SR-5.2/SR-5.4)
//   "ErrCallTimeout"               — per-call timeout elapsed (SR-6.2/SR-6.5)
//   "ErrUnknownErrorName"          — err_name not in catalog (SR-4.3)
//   "ErrSystemInstallNotFound"     — discovery found no AD binary (b.ue3 / SR-3.1)
//   "ErrSystemInstallTooOld"       — discovered binary is below floor (b.ue3 / SR-3.2)
//   "ErrSystemInstallUnreachable"  — discovered binary failed probe (b.ue3 / SR-3.3)
//   "ErrCallerCwdUnreachable"      — caller's process.cwd() is gone at construction (b.cot)
//   "ErrSystemInstallDisappeared"  — binary was valid at construction but is gone at verb-dispatch (b.xht)
// ---------------------------------------------------------------------------

/**
 * ErrClientClosed — thrown when a verb method (or _assertOpen) is called on a
 * Client that has already been closed.
 *
 * TS-ONLY ERROR — no counterpart in pkg/api/errnames/catalog.json.
 * Listed in `src/internal/tsOnlyErrors.ts::TS_ONLY_ERROR_NAMES` so the
 * catalog-drift test never flags it as an unexpected class.
 */
export class ErrClientClosed extends AgentDirectorError {
  constructor() {
    super(
      "",
      "ErrClientClosed",
      "client is closed: call Client.create() to obtain a fresh handle"
    );
    this.name = "ErrClientClosed";
    Object.setPrototypeOf(this, new.target.prototype);
  }
}

/**
 * ErrBunVersionTooOld — thrown when Bun.version is below the declared minimum.
 *
 * TS-ONLY ERROR — no counterpart in pkg/api/errnames/catalog.json.
 * Listed in `src/internal/tsOnlyErrors.ts::TS_ONLY_ERROR_NAMES`.
 */
export class ErrBunVersionTooOld extends AgentDirectorError {
  constructor(actual: string, minimum: string) {
    super(
      "",
      "ErrBunVersionTooOld",
      `Bun ${actual} is below the minimum required version ${minimum}; upgrade Bun to continue`
    );
    this.name = "ErrBunVersionTooOld";
    Object.setPrototypeOf(this, new.target.prototype);
  }
}

/**
 * ErrConsumerSignal — thrown when an in-flight subprocess call is killed by an
 * OS signal (e.g. SIGTERM, SIGINT delivered to the consumer process group).
 *
 * TS-ONLY ERROR — no counterpart in pkg/api/errnames/catalog.json.
 * Listed in `src/internal/tsOnlyErrors.ts::TS_ONLY_ERROR_NAMES`.
 * Implements SRD SR-5.2/SR-5.4.
 */
export class ErrConsumerSignal extends AgentDirectorError {
  /** The signal name that killed the subprocess (e.g. "SIGTERM", "SIGINT"). */
  readonly signal: string;

  constructor(verb: string, signal: string) {
    super(
      verb,
      "ErrConsumerSignal",
      `subprocess was killed by signal ${signal}`
    );
    this.signal = signal;
    this.name = "ErrConsumerSignal";
    Object.setPrototypeOf(this, new.target.prototype);
  }
}

/**
 * ErrCallTimeout — thrown when the per-call timeout (ClientOptions.callTimeoutMs,
 * default 60 s) elapses before the subprocess exits. The subprocess is sent SIGTERM
 * then SIGKILL before the error is surfaced.
 *
 * TS-ONLY ERROR — no counterpart in pkg/api/errnames/catalog.json.
 * Listed in `src/internal/tsOnlyErrors.ts::TS_ONLY_ERROR_NAMES`.
 * Implements SRD SR-6.2/SR-6.5.
 */
export class ErrCallTimeout extends AgentDirectorError {
  /** Approximate elapsed time in milliseconds when the timeout fired. */
  readonly elapsedMs: number;
  /** The configured timeout threshold in milliseconds. */
  readonly timeoutMs: number;

  constructor(verb: string, elapsedMs: number, timeoutMs: number) {
    super(
      verb,
      "ErrCallTimeout",
      `call timed out after ${elapsedMs}ms (configured limit: ${timeoutMs}ms)`
    );
    this.elapsedMs = elapsedMs;
    this.timeoutMs = timeoutMs;
    this.name = "ErrCallTimeout";
    Object.setPrototypeOf(this, new.target.prototype);
  }
}

/**
 * ErrUnknownErrorName — thrown when a subprocess JSON envelope contains an
 * `err_name` field that is not present in the static catalog-derived error map.
 * The catalog lists every err_name the binary of this client's version emits
 * (b.cm7), so an unknown name means the binary is a different version that
 * emits a name this client does not know, most often a binary newer than this
 * client. Read `unknownName` for the real err_name.
 *
 * Constructor: `new ErrUnknownErrorName(unknownName, envelope)`
 *   - `unknownName` — the unrecognised err_name string from the envelope.
 *   - `envelope`    — the full envelope payload for diagnostic use.
 *
 * TS-ONLY ERROR — no counterpart in pkg/api/errnames/catalog.json.
 * Listed in `src/internal/tsOnlyErrors.ts::TS_ONLY_ERROR_NAMES`.
 * Implements SRD SR-4.3.
 */
export class ErrUnknownErrorName extends AgentDirectorError {
  /** The unrecognised err_name string from the envelope. Also in `.message`. */
  readonly unknownName: string;
  /** The full envelope payload for diagnostic use. */
  readonly envelope: unknown;

  constructor(unknownName: string, envelope: unknown) {
    super(
      "",
      "ErrUnknownErrorName",
      `unknown err_name "${unknownName}" in subprocess envelope; TS catalog may be out of sync with Go catalog`
    );
    this.unknownName = unknownName;
    this.envelope = envelope;
    this.name = "ErrUnknownErrorName";
    Object.setPrototypeOf(this, new.target.prototype);
  }
}

// ---------------------------------------------------------------------------
// System-install discovery errors (b.ue3 / Stream A — SR-3)
//
// Three new TS-only error classes thrown from the discovery + probe pipeline.
// Fired only from Client.create() and resolveSystemBinary().  Each extends
// AgentDirectorError directly per SR-3.4 — no shared parent class.
// ---------------------------------------------------------------------------

/**
 * CheckedLocation — one entry in ErrSystemInstallNotFound.checkedLocations.
 * Names a discovery step and what it consulted.  Per SR-3.1.
 */
export interface CheckedLocation {
  /** Which discovery step consulted this location. */
  kind: "standard-install-path" | "path-lookup";
  /**
   * For "standard-install-path": absolute resolved candidate path that was
   * stat'd, or null when the path could not be computed (HOME unset/empty/
   * non-absolute per SR-1.1).
   * For "path-lookup": value of PATH at lookup time, or null when PATH was
   * unset or empty.
   */
  detail: string | null;
}

/**
 * UnreachableReason — closed-with-escape-hatch enum of failure modes that
 * surface as ErrSystemInstallUnreachable.  Per SR-3.3.
 */
export type UnreachableReason =
  | "not-executable"
  | "not-a-regular-file"
  | "probe-timeout"
  | "probe-nonzero-exit"
  | "probe-killed-by-signal"
  | "unparseable-version"
  | "spawn-failed"
  | "other";

/**
 * ErrSystemInstallNotFound — thrown by Client.create() / resolveSystemBinary()
 * when the discovery pipeline (SR-1.1) consults every documented location
 * without finding a candidate file that exists on disk.  Per SR-3.1.
 *
 * TS-ONLY ERROR.  Listed in TS_ONLY_ERROR_NAMES.
 */
export class ErrSystemInstallNotFound extends AgentDirectorError {
  readonly checkedLocations: ReadonlyArray<CheckedLocation>;

  constructor(checkedLocations: ReadonlyArray<CheckedLocation>) {
    const parts = checkedLocations.map((loc) => {
      if (loc.kind === "standard-install-path") {
        return `standard install path (${loc.detail ?? "HOME unset/empty/non-absolute"})`;
      }
      return `PATH lookup (PATH=${loc.detail ?? "<unset>"})`;
    });
    super(
      "",
      "ErrSystemInstallNotFound",
      `no agent-director binary found; checked: ${parts.join("; ")}`,
    );
    this.checkedLocations = checkedLocations;
    this.name = "ErrSystemInstallNotFound";
    Object.setPrototypeOf(this, new.target.prototype);
  }
}

/**
 * ErrSystemInstallTooOld — thrown by Client.create() / resolveSystemBinary()
 * when the probed binary's version is below MIN_BINARY_VERSION.  Per SR-3.2.
 * Data-only: no upgrade URL or command; presentation belongs to the consumer.
 *
 * TS-ONLY ERROR.  Listed in TS_ONLY_ERROR_NAMES.
 */
export class ErrSystemInstallTooOld extends AgentDirectorError {
  readonly actualVersion: string;
  readonly requiredVersion: string;
  readonly binaryPath: string;

  constructor(actualVersion: string, requiredVersion: string, binaryPath: string) {
    super(
      "",
      "ErrSystemInstallTooOld",
      `agent-director ${actualVersion} at ${binaryPath} is older than the required minimum ${requiredVersion}`,
    );
    this.actualVersion = actualVersion;
    this.requiredVersion = requiredVersion;
    this.binaryPath = binaryPath;
    this.name = "ErrSystemInstallTooOld";
    Object.setPrototypeOf(this, new.target.prototype);
  }
}

/**
 * ErrSystemInstallUnreachable — thrown by Client.create() /
 * resolveSystemBinary() when discovery produced a candidate but the binary
 * failed validation or the version probe.  Reason carries the specific
 * failure mode.  Per SR-3.3.
 *
 * TS-ONLY ERROR.  Listed in TS_ONLY_ERROR_NAMES.
 */
export class ErrSystemInstallUnreachable extends AgentDirectorError {
  readonly binaryPath: string;
  readonly reason: UnreachableReason;
  readonly diagnostic: string | null;
  readonly exitCode: number | null;
  readonly signal: string | null;

  constructor(
    binaryPath: string,
    reason: UnreachableReason,
    opts?: {
      diagnostic?: string | null;
      exitCode?: number | null;
      signal?: string | null;
    },
  ) {
    let suffix = "";
    if (reason === "probe-nonzero-exit" && opts?.exitCode != null) {
      suffix = ` (exit ${opts.exitCode})`;
    } else if (reason === "probe-killed-by-signal" && opts?.signal) {
      suffix = ` (signal ${opts.signal})`;
    } else if (opts?.diagnostic) {
      const trimmed = opts.diagnostic.length > 200 ? opts.diagnostic.slice(0, 200) + "…" : opts.diagnostic;
      suffix = `: ${trimmed.replace(/\s+/g, " ").trim()}`;
    }
    super(
      "",
      "ErrSystemInstallUnreachable",
      `agent-director at ${binaryPath} is unreachable (${reason})${suffix}`,
    );
    this.binaryPath = binaryPath;
    this.reason = reason;
    this.diagnostic = opts?.diagnostic ?? null;
    this.exitCode = opts?.exitCode ?? null;
    this.signal = opts?.signal ?? null;
    this.name = "ErrSystemInstallUnreachable";
    Object.setPrototypeOf(this, new.target.prototype);
  }
}

/**
 * ErrCallerCwdUnreachable — thrown by Client.create() / resolveSystemBinary()
 * when the caller's process.cwd() does not resolve to a real directory at
 * construction time.  AD subprocess calls inherit cwd from the caller; if the
 * cwd is gone every spawn fails with a misleading ENOENT on the binary path.
 * Fail-fast here so the error is surfaced at the construction boundary.
 *
 * TS-ONLY ERROR — no counterpart in pkg/api/errnames/catalog.json.
 * Listed in `src/internal/tsOnlyErrors.ts::TS_ONLY_ERROR_NAMES` so the
 * catalog-drift test never flags it as an unexpected class.  Cross-ref: b.cot.
 */
export class ErrCallerCwdUnreachable extends AgentDirectorError {
  /** The offending cwd path the constructor was told about. */
  readonly cwd: string;
  /** The underlying error caught when statting (preserved for debugging). */
  readonly cause: unknown;

  constructor(cwd: string, cause?: unknown) {
    const causeMsg =
      cause instanceof Error
        ? cause.message
        : typeof cause === "string"
          ? cause
          : String(cause ?? "unknown");
    super(
      "",
      "ErrCallerCwdUnreachable",
      `process working directory ${cwd} is unreachable: ${causeMsg}. AD subprocess calls inherit cwd from the caller and will fail. Restart your service from a valid directory.`,
    );
    this.cwd = cwd;
    this.cause = cause ?? null;
    this.name = "ErrCallerCwdUnreachable";
    Object.setPrototypeOf(this, new.target.prototype);
  }
}

/**
 * ErrSystemInstallDisappeared — thrown by SubprocessClient#doCall when
 * Bun.spawn fails with ENOENT and a subsequent statSync confirms the
 * resolved AD binary path no longer exists on disk.  Distinct from
 * ErrSystemInstallNotFound (which fires at Client.create() when the binary
 * was never found) by lifecycle: this error fires mid-life, after a
 * previously-valid binary has disappeared.
 *
 * TS-ONLY ERROR — no counterpart in pkg/api/errnames/catalog.json.
 * Listed in `src/internal/tsOnlyErrors.ts::TS_ONLY_ERROR_NAMES` so the
 * catalog-drift test never flags it as an unexpected class.  Cross-ref: b.xht.
 */
export class ErrSystemInstallDisappeared extends AgentDirectorError {
  /** The binary path that was confirmed missing. */
  readonly binaryPath: string;
  /** The underlying error caught when spawning (preserved for debugging). */
  readonly cause: unknown;

  constructor(verb: string, binaryPath: string, cause?: unknown) {
    super(
      verb,
      "ErrSystemInstallDisappeared",
      `agent-director binary at ${binaryPath} has disappeared since Client construction; the file no longer exists`,
    );
    this.binaryPath = binaryPath;
    this.cause = cause ?? null;
    this.name = "ErrSystemInstallDisappeared";
    Object.setPrototypeOf(this, new.target.prototype);
  }
}

// ---------------------------------------------------------------------------
// Catalog-derived error subclasses
//
// One subclass per entry in pkg/api/errnames/catalog.json.
// Bodies are empty: subclass identity is the sole value-add over the base class.
// The factory (errorFromEnvelope) at the bottom of this file maps err_name
// strings to these constructors.
// ---------------------------------------------------------------------------

/** Mirrors ErrCwdMissing (package: spawn) */
export class ErrCwdMissing extends AgentDirectorError {}
/** Mirrors ErrCwdNotAPath (package: spawn) */
export class ErrCwdNotAPath extends AgentDirectorError {}
/** Mirrors ErrCwdNotFound (package: spawn) */
export class ErrCwdNotFound extends AgentDirectorError {}
/** Mirrors ErrCwdNotADirectory (package: spawn) */
export class ErrCwdNotADirectory extends AgentDirectorError {}
/** Mirrors ErrRelayModeInvalid (package: spawn) */
export class ErrRelayModeInvalid extends AgentDirectorError {}
/** Mirrors ErrSpawnDeniedFlag (spawn): forbidden agent arguments. A finished-agent switch drops session selectors; Claude print and exact denied long tokens owned as values always refuse. Cursor spawn/make-template refuse unsupported or malformed arguments; remove the named argument and any owned value, then retry. */
export class ErrSpawnDeniedFlag extends AgentDirectorError {}
/** Mirrors ErrReservedEnvKey (package: spawn) */
export class ErrReservedEnvKey extends AgentDirectorError {}
/** The requested experimental agent is disabled. */
export class ErrExperimentalAgentDisabled extends AgentDirectorError {}
/** The agent lacks the requested capability. Only a Resume From refusal carries `ResumeFromDetails`. */
export class ErrAgentCapabilityUnsupported extends AgentDirectorError {}
/** The pane-only launch has no explicit model. */
export class ErrModelMissing extends AgentDirectorError {}
/** A Template setting was refused. `errDetails` gives the setting and reason. For `unknown_value`, fix the setting in the Template. For `not_accepted_by_model` or `acceptance_unknown`, choose a model known to accept the setting or change the Template. An unchanged retry is refused again. Nothing was written or launched. */
export class ErrAgentSettingRefused extends AgentDirectorError {}
/** A required host credential is unset or empty in agent-director's environment. */
export class ErrHostCredentialMissing extends AgentDirectorError {}
/** The operator's configured permission rules for the launch were refused; retrying without an operator change gives the same result. */
export class ErrPermissionRulesRefused extends AgentDirectorError {}
/** The required launch guard could not be checked; retrying without an operator change gives the same result. No row, session, trust entry or launch file was written and nothing launched. */
export class ErrLaunchGuardRefused extends AgentDirectorError {}
/** Mirrors ErrAgentMissing (package: spawn) */
export class ErrAgentMissing extends AgentDirectorError {}
/** Mirrors ErrAgentInvalid (package: spawn) */
export class ErrAgentInvalid extends AgentDirectorError {}
/** Mirrors ErrAgentArgsMismatch (package: spawn) */
export class ErrAgentArgsMismatch extends AgentDirectorError {}
/** Mirrors ErrPermissionsUnsupported (package: spawn) */
export class ErrPermissionsUnsupported extends AgentDirectorError {}
/** Mirrors ErrInstanceIdCollision (package: spawn) */
export class ErrInstanceIdCollision extends AgentDirectorError {}
/** Mirrors ErrTmuxSessionNameEmpty (package: spawn) */
export class ErrTmuxSessionNameEmpty extends AgentDirectorError {}
/** Mirrors ErrTmuxSessionNameInvalid (package: spawn) */
export class ErrTmuxSessionNameInvalid extends AgentDirectorError {}
/** Mirrors ErrTmuxSessionNameTooLong (package: spawn) */
export class ErrTmuxSessionNameTooLong extends AgentDirectorError {}
/** The row was not found. Only a missing Resume From Source carries `ResumeFromDetails`. */
export class ErrSpawnNotFound extends AgentDirectorError {}
/** Mirrors ErrTmuxNotAvailable (package: tmux) */
export class ErrTmuxNotAvailable extends AgentDirectorError {}
/** Mirrors ErrTmuxSessionCreate (package: tmux) */
export class ErrTmuxSessionCreate extends AgentDirectorError {}
/** Mirrors ErrTmuxSendKeys (package: tmux) */
export class ErrTmuxSendKeys extends AgentDirectorError {}
/** Mirrors ErrTmuxCaptureFailed (package: tmux) */
export class ErrTmuxCaptureFailed extends AgentDirectorError {}
/** Mirrors ErrTmuxUnresponsive (package: tmux) */
export class ErrTmuxUnresponsive extends AgentDirectorError {}
/** Mirrors ErrTmuxSessionConflict (package: tmux) */
export class ErrTmuxSessionConflict extends AgentDirectorError {}
/** Mirrors ErrTmuxKillFailed (package: tmux) */
export class ErrTmuxKillFailed extends AgentDirectorError {}
/** Mirrors ErrSpawnNotInteractive (package: api) */
export class ErrSpawnNotInteractive extends AgentDirectorError {}

/** Mirrors ErrRowChanged (package: api): a stale if_row_version was refused; nothing was sent or killed. errDetails is RowChangedDetails, with the current row_version and raw state. */
export class ErrRowChanged extends AgentDirectorError {}
/**
 * Input readiness, delivery or submission could not be confirmed; inspect errDetails
 * before acting. Pending Codex fallback with Enter and ordinary waiting Codex fallback
 * observe turn-start evidence for up to 20 s, including later sends; missing proof has
 * keys_sent:true and submission_confirmed:false. Never repeat text or Enter automatically.
 * See docs/caller-contract.md, Ordinary text submission, for outcomes and recovery.
 */
export class ErrSubmissionUnconfirmed extends AgentDirectorError {}
/**
 * Mirrors ErrSendKeysWhileRelayed (package: api): from `sendKeys` and `pause` while a relay hook
 * of the Spawn may still answer its request; nothing was sent.
 */
export class ErrSendKeysWhileRelayed extends AgentDirectorError {}
/**
 * Mirrors ErrCantSend (package: api): a busy-send refusal; nothing was stored, sent or typed.
 * `errDetails` is a `CantSendDetails`: reason `agent_not_covered` means busy send does not cover
 * the Launch the option applies to (sendKeys: the row's current Launch, as recorded; resume: the
 * resumed Launch; spawn, reuse and an agent-named template: the resolved agent's new Launch), and
 * the same call without busy-send options can succeed (`retry_with` `new_send`).
 */
export class ErrCantSend extends AgentDirectorError {}
/** Mirrors ErrDeliveryUnsupported: remove delivery (busy_send or typed) from each named source for a non-Claude launch. */
export class ErrDeliveryUnsupported extends AgentDirectorError {}
/** Mirrors ErrDeliveryMissing: state delivery as busy_send or typed in the Template or on the call; a resume with no recorded Template needs it on the call. Nothing was written or launched; no err_details. */
export class ErrDeliveryMissing extends AgentDirectorError {}
/**
 * Mirrors ErrSendAcceptedForceFailed (package: api): the Message was accepted or its pair
 * repeated, but its separate force step failed. `errDetails` is a
 * `SendAcceptedForceFailedDetails` holding the accepted Result. Do not send the Message as new;
 * any force stored before the failure keeps its recovery.
 */
export class ErrSendAcceptedForceFailed extends AgentDirectorError {}
/**
 * Mirrors ErrSpawnNotPausable (package: api). With `only_if_waiting` false (the default), the row
 * is not waiting, or, for a Covered Agent paused keylessly, its resumable shutdown was not
 * established: `errDetails` is a `NotPausableDetails` with its cause and `signal_sent`
 * (`exit_uncertain` is a sent signal whose exit was not verified, never success). With
 * `only_if_waiting: true` on a row whose current Launch is recorded `not_covered`, in any
 * state, `errDetails` is a `NotPausableDetails` with cause `agent_not_covered` and nothing is
 * ended; on a Launch recorded `covered` it refuses `not_waiting` (with `observed_state`) or
 * `turn_pending`, changing nothing. A pause claim standing on the Launch answers a pause,
 * signalling nothing: `pause_in_progress`, `pause_uncertain`, or the earlier pause's recorded
 * outcome replayed (`exit_uncertain` with `signal_sent` true; a failure's cause, or
 * `pause_uncertain`, with `signal_sent` omitted); `PauseParams.only_if_waiting` has the
 * exceptions.
 */
export class ErrSpawnNotPausable extends AgentDirectorError {}
/**
 * Exit keys were sent but ended was not observed before the pause deadline.
 * `errDetails` is a `PauseTimeoutDetails` requiring session inspection and a caller's
 * decision before more input. It does not prove a prompt is open; never retry pause automatically.
 */
export class ErrPauseTimeout extends AgentDirectorError {}
/** Mirrors ErrListInvalidLabel (package: api) */
export class ErrListInvalidLabel extends AgentDirectorError {}
/** Mirrors ErrTemplateNameUnsafe (package: config) */
export class ErrTemplateNameUnsafe extends AgentDirectorError {}
/** Mirrors ErrTemplateNotFound (package: config) */
export class ErrTemplateNotFound extends AgentDirectorError {}
/** Mirrors ErrTemplateUnreadable (package: config) */
export class ErrTemplateUnreadable extends AgentDirectorError {}
/** Mirrors ErrTemplateMalformed (package: config) */
export class ErrTemplateMalformed extends AgentDirectorError {}
/** Mirrors ErrTemplateExists (package: config) */
export class ErrTemplateExists extends AgentDirectorError {}
/** Mirrors ErrTemplateAgentMissing (package: config) */
export class ErrTemplateAgentMissing extends AgentDirectorError {}
/** Mirrors ErrProbeUnsupported (package: probe) */
export class ErrProbeUnsupported extends AgentDirectorError {}
/** Mirrors ErrSpawnNotResumable (package: api). `NotResumableDetails` cause
 * `covering_version_unavailable` names the recorded provider: install a version
 * that covers it and retry resume. Nothing was changed or launched.
 * Resume From can also identify a changed Source, an unproven launch exit
 * or a covering runtime without Resume From support. */
export class ErrSpawnNotResumable extends AgentDirectorError {}

/** The launch contexts differ. `ResumeFromMismatchDetails` gives the Source
 * and differing parts without exposing paths. */
export class ErrResumeFromMismatch extends AgentDirectorError {}

/** Resume refused: another live row records this session. No row changed or
 * agent launched. `SessionInUseDetails` identifies one observed holder
 * and, for an adopted session, the Source. */
export class ErrSessionInUse extends AgentDirectorError {}
/** The selected row has no current session. Only a Source refusal carries `ResumeFromDetails`. */
export class ErrNoSessionId extends AgentDirectorError {}
/** The selected transcript is unavailable, or a Source transcript is empty (`cause: "transcript_empty"`). Only a Source refusal carries `ResumeFromDetails`. */
export class ErrJsonlMissing extends AgentDirectorError {}
/** No current transcript or visible history was recorded. Only a Source refusal carries `ResumeFromDetails`. */
export class ErrJsonlNeverWritten extends AgentDirectorError {}
/** Mirrors ErrRelayModeOff (package: api) */
export class ErrRelayModeOff extends AgentDirectorError {}
/**
 * Mirrors ErrRelayFallenBack (package: api): a permission request's relay hook is gone and acked
 * no verdict, and no pane answer is recorded on it through agent-director. It arrives within
 * seconds of the hook's end, from `decide` (for its request) and from a plain `sendKeys` and
 * `pause` (for the Spawn's oldest such request). `errDetails` is a `RelayFallenBackDetails`:
 * answer the request with `sendKeys` and its `request_token`, or close it with
 * `recordPaneAnswer`.
 */
export class ErrRelayFallenBack extends AgentDirectorError {}
/**
 * Mirrors ErrPaneChanged (package: api): the pane no longer has `expect_pane_sha256`; nothing was
 * sent or recorded. Read the pane again. `errDetails` is a `PaneChangedDetails` (never the new
 * hash).
 */
export class ErrPaneChanged extends AgentDirectorError {}
/**
 * Mirrors ErrPaneAnswerInProgress (package: api): another pane answer on the request is still
 * being sent; nothing was sent or recorded. `errDetails` is a `PaneAnswerInProgressDetails`.
 */
export class ErrPaneAnswerInProgress extends AgentDirectorError {}
/**
 * Mirrors ErrClaimTooSoon (package: api): `recordPaneAnswer` before the request's relay hook has
 * been gone 2 s (or while it may still answer); nothing was recorded. `errDetails` is a
 * `ClaimTooSoonDetails`: retry at its `not_before`.
 */
export class ErrClaimTooSoon extends AgentDirectorError {}
/**
 * Mirrors ErrDialogMaybeOpen (package: api): a plain `sendKeys` without `expect_pane_sha256`, or
 * a `pause`, while a permission request of the Spawn is not proven gone (on a Cursor row, the
 * gateway's validated proof that its tool ran; the end of the asking agent's turn: the main
 * agent's for a request with no agent_id, and on a Claude row the subagent's SubagentStop for one
 * with an agent_id; or, on a non-Cursor Spawn, the agent's end), whatever agent-director's
 * records say of it; its dialog may still be on the pane.
 * A Cursor request of an earlier launch of the Spawn does not count. Nothing was sent.
 * `errDetails` is a `DialogMaybeOpenDetails`. A plain `sendKeys` whose `expect_pane_sha256`
 * matches the pane is not rejected with it; pass that hash only from a pane a person or LLM
 * judged, never from an automatic flow.
 */
export class ErrDialogMaybeOpen extends AgentDirectorError {}
/**
 * Ordinary Codex text plus Enter refused before input: the latest observed turn errored.
 * Inspect readPane; answer menus with key or use the inspected pane hash for intentional text.
 * Other guards still apply. Input alone does not clear the error observation.
 */
export class ErrCodexTurnErrored extends AgentDirectorError {}
/** Mirrors ErrInvalidDecision (package: api) */
export class ErrInvalidDecision extends AgentDirectorError {}
/** Mirrors ErrNoOpenPermissionRequest (package: store) */
export class ErrNoOpenPermissionRequest extends AgentDirectorError {}
/** Mirrors ErrAlreadyDecided (package: store) */
export class ErrAlreadyDecided extends AgentDirectorError {}
/** Mirrors ErrPermissionRequestNotFound (package: store) */
export class ErrPermissionRequestNotFound extends AgentDirectorError {}
/** Mirrors ErrAmbiguousRequest (package: store) */
export class ErrAmbiguousRequest extends AgentDirectorError {}
/**
 * Mirrors ErrStoreBusy (package: store): decide's `max_wait_ms` bound was reached before its
 * verdict was recorded (another process held the store's write lock). Nothing was recorded, so
 * the call can be retried. These statements apply to decide; other verbs that list it say in
 * their own Errors when they return it.
 */
export class ErrStoreBusy extends AgentDirectorError {}
/** Mirrors ErrMissingRequestToken (package: api) */
export class ErrMissingRequestToken extends AgentDirectorError {}
/** Mirrors ErrInvalidFlags (package: api) */
export class ErrInvalidFlags extends AgentDirectorError {}
/** Mirrors ErrInvalidNotes (package: api); errDetails is InvalidNotesDetails. */
export class ErrInvalidNotes extends AgentDirectorError {}
/**
 * Mirrors ErrTooManyIds (package: api). `errDetails` is a `TooManyIdsDetails`
 * whose `id_cap` is the Id Cap in force; split the ids into calls of at most that many.
 */
export class ErrTooManyIds extends AgentDirectorError {}
/** Mirrors ErrConfigMalformed (package: clisetup) */
export class ErrConfigMalformed extends AgentDirectorError {}
/** Mirrors ErrStoreOpen (package: clisetup) */
export class ErrStoreOpen extends AgentDirectorError {}
/** Mirrors ErrSchemaMismatch (package: clisetup) */
export class ErrSchemaMismatch extends AgentDirectorError {}
/** Mirrors ErrSchemaMigrationRequired (package: clisetup) */
export class ErrSchemaMigrationRequired extends AgentDirectorError {}
/**
 * Mirrors ErrOldLayout (package: clisetup): the call would open the default store, no store exists
 * there and the old directory (the one agent-director used before it moved to the standard config
 * location) is present. Nothing was opened or created. Run this release's install.sh, which moves
 * the old directory; see the {@link https://github.com/gabemahoney/agent-director/blob/main/docs/install.md#upgrade | Upgrade section of docs/install.md}.
 */
export class ErrOldLayout extends AgentDirectorError {}
/** Mirrors ErrUnknownVerb (package: clisetup) */
export class ErrUnknownVerb extends AgentDirectorError {}
/** Mirrors ErrJSONMarshal (package: clisetup) */
export class ErrJSONMarshal extends AgentDirectorError {}
/** Mirrors ErrTrailWrite (package: clisetup) */
export class ErrTrailWrite extends AgentDirectorError {}
/** Mirrors ErrInternal (package: errnames) */
export class ErrInternal extends AgentDirectorError {}

// ---------------------------------------------------------------------------
// errorFromEnvelope — catalog-aware factory
// ---------------------------------------------------------------------------

type ErrConstructor = new (
  verb: string,
  err_name: string,
  err_description: string,
  err_details?: Readonly<Record<string, unknown>> | null
) => AgentDirectorError;

/**
 * Lookup table from err_name strings (from the agent-director error envelope)
 * to their typed constructor. Derived from pkg/api/errnames/catalog.json.
 *
 * This is the most-grepped table in the project; keep it readable and in
 * alphabetical order within each package group.
 */
const ERROR_TABLE = {
  // spawn package
  ErrCwdMissing,
  ErrCwdNotAPath,
  ErrCwdNotFound,
  ErrCwdNotADirectory,
  ErrRelayModeInvalid,
  ErrSpawnDeniedFlag,
  ErrReservedEnvKey,
  ErrExperimentalAgentDisabled,
  ErrAgentCapabilityUnsupported,
  ErrModelMissing,
  ErrAgentSettingRefused,
  ErrHostCredentialMissing,
  ErrPermissionRulesRefused,
  ErrLaunchGuardRefused,
  ErrAgentMissing,
  ErrAgentInvalid,
  ErrAgentArgsMismatch,
  ErrPermissionsUnsupported,
  ErrInstanceIdCollision,
  ErrTmuxSessionNameEmpty,
  ErrTmuxSessionNameInvalid,
  ErrTmuxSessionNameTooLong,
  // store package
  ErrSpawnNotFound,
  ErrNoOpenPermissionRequest,
  ErrAlreadyDecided,
  ErrPermissionRequestNotFound,
  ErrAmbiguousRequest,
  ErrStoreBusy,
  // tmux package
  ErrTmuxNotAvailable,
  ErrTmuxSessionCreate,
  ErrTmuxSendKeys,
  ErrTmuxCaptureFailed,
  ErrTmuxUnresponsive,
  ErrTmuxSessionConflict,
  ErrTmuxKillFailed,
  // api package
  ErrSpawnNotInteractive,
  ErrRowChanged,
  ErrSubmissionUnconfirmed,
  ErrDeliveryUnsupported,
  ErrDeliveryMissing,
  ErrCantSend,
  ErrSendAcceptedForceFailed,
  ErrSendKeysWhileRelayed,
  ErrSpawnNotPausable,
  ErrPauseTimeout,
  ErrListInvalidLabel,
  ErrSpawnNotResumable,
  ErrResumeFromMismatch,
  ErrSessionInUse,
  ErrNoSessionId,
  ErrJsonlMissing,
  ErrJsonlNeverWritten,
  ErrRelayModeOff,
  ErrRelayFallenBack,
  ErrPaneChanged,
  ErrPaneAnswerInProgress,
  ErrClaimTooSoon,
  ErrDialogMaybeOpen,
  ErrCodexTurnErrored,
  ErrInvalidDecision,
  ErrMissingRequestToken,
  ErrInvalidFlags,
  ErrInvalidNotes,
  ErrTooManyIds,
  // config package
  ErrTemplateNameUnsafe,
  ErrTemplateNotFound,
  ErrTemplateUnreadable,
  ErrTemplateMalformed,
  ErrTemplateExists,
  ErrTemplateAgentMissing,
  // probe package
  ErrProbeUnsupported,
  // clisetup package
  ErrConfigMalformed,
  ErrStoreOpen,
  ErrSchemaMismatch,
  ErrSchemaMigrationRequired,
  ErrOldLayout,
  ErrUnknownVerb,
  ErrJSONMarshal,
  ErrTrailWrite,
  // errnames package
  ErrInternal,
} as const satisfies Readonly<Record<string, ErrConstructor>>;

/**
 * errorFromEnvelope creates a typed AgentDirectorError subclass from the
 * subprocess error envelope fields.
 *
 * @param verb            The verb name that produced the error (e.g. "spawn").
 * @param err_name        The canonical error name from the envelope.
 * @param err_description The human-readable description from the envelope.
 * @param err_details     The envelope's optional err_details object (b.146 rule 15).
 * @returns A typed subclass when err_name matches the catalog; a plain
 *          AgentDirectorError (with a console.warn) for unknown names.
 */
export function errorFromEnvelope(
  verb: string,
  err_name: string,
  err_description: string,
  err_details?: Readonly<Record<string, unknown>> | null
): AgentDirectorError {
  const Ctor = (ERROR_TABLE as Readonly<Record<string, ErrConstructor>>)[err_name];
  if (Ctor) {
    return new Ctor(verb, err_name, err_description, err_details);
  }
  console.warn(
    `agent-director: unknown err_name "${err_name}" (verb=${verb}); returning base AgentDirectorError`
  );
  return new AgentDirectorError(verb, err_name, err_description, err_details);
}
