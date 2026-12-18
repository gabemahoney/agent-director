/**
 * subprocessClient.ts — subprocess-based Client implementation.
 *
 * Construction is async (see Client.create() in client.ts).  The runtime
 * constructor is private — production code instantiates via the factory,
 * which runs the SR-1 discovery + SR-1.3 probe pipeline first and passes
 * the resolved binaryPath + binaryVersion in via an internal-only options
 * object (private symbol).
 *
 * Per-Client serialization: each instance owns a private `#tail: Promise<unknown>`
 * queue. Every call chains its spawn body onto the tail so that at most one
 * subprocess per Client is running at any time (SR-3.1/3.2/3.4). Rejection
 * does not wedge the queue (SR-3.3).
 *
 * Timeout handling (SR-6.2):
 *   1. setTimeout fires after callTimeoutMs.
 *   2. SIGTERM is sent to the subprocess.
 *   3. A 2-second graceful window waits for the subprocess to exit.
 *   4. SIGKILL is sent if still running after the window.
 *   5. After subprocess.exited resolves, ErrCallTimeout is thrown.
 *
 * Signal handling (SR-5.2):
 *   After subprocess.exited resolves, signalCode is inspected. If non-null
 *   and the timeout was not the cause, ErrConsumerSignal is thrown.
 */

import { readFile } from "node:fs/promises";
import { statSync } from "node:fs";
import { buildArgv, type GlobalArgvOptions } from "./argv.js";
import { ErrSubprocessCrash } from "./spawner.js";
import { isErrorEnvelope, throwFromEnvelope } from "./errorMap.js";
import {
  ErrClientClosed,
  ErrConsumerSignal,
  ErrCallTimeout,
  ErrCallerCwdUnreachable,
  ErrSystemInstallDisappeared,
} from "../errors.js";
import type { ClientOptions } from "../types.js";
import type { VerbName } from "./verbs.js";
import type {
  SpawnParams, SpawnResult,
  StatusParams, StatusResult,
  GetParams, GetResult,
  GetManyParams, GetManyResult,
  SendKeysParams, SendKeysResult,
  ReadPaneParams, ReadPaneResult,
  KillParams, KillResult,
  DecideParams, DecideResult,
  GetPermissionParams, GetPermissionResult,
  RecordPaneAnswerParams, RecordPaneAnswerResult,
  SetNotesParams, SetNotesResult,
  ResumeParams, ResumeResult,
  FindMissingParams, FindMissingResult,
  SweepParams, SweepResult,
  ExpireParams, ExpireResult,
  MakeTemplateParams, MakeTemplateResult,
  ListParams, ListResult,
  ListSubagentsParams, ListSubagentsResult,
  PauseParams, PauseResult,
  ForceDeliveryParams, ForceDeliveryResult,
  GetForceParams, GetForceResult,
  GetDeliveryParams, GetDeliveryResult,
  VersionParams, VersionResult,
} from "../types.js";

// Default per-call timeout (60 seconds). SR-6.1.
const DEFAULT_CALL_TIMEOUT_MS = 60_000;
// Graceful window between SIGTERM and SIGKILL. SR-6.2.
const SIGKILL_GRACE_MS = 2_000;

// b.6o1: runtime npm package version loader — reads package.json at call time
// so client.version() returns the published semver (stamped by the /release skill)
// rather than the CLI binary's stamped version.  Kept separate from
// binaryVersion (SR-4.1): the latter is the CLI's stamped value; this is the
// library's npm-package version.
async function loadNpmPackageVersion(): Promise<string> {
  // b.vod: only swallow the "not resolvable as installed npm package" case.
  // Anything else (readFile errors, JSON.parse errors) must propagate so real
  // failures surface instead of silently falling back.
  let url: URL;
  try {
    url = new URL(import.meta.resolve("agent-director/package.json"));
  } catch {
    url = new URL("../../package.json", import.meta.url);
  }
  const json = await readFile(url, "utf8");
  return (JSON.parse(json) as { version: string }).version;
}

/**
 * Internal construction parameters.  Carries pre-resolved binaryPath +
 * binaryVersion so the runtime constructor doesn't run discovery itself.
 * The factory (Client.create) supplies these by running discoverSystemBinary
 * and runProbe upstream.
 *
 * @internal
 */
export interface InternalClientInit {
  /** Canonicalized absolute path produced by SR-1.1 discovery or SR-4.1 _cliPath canonicalization. */
  binaryPath: string;
  /** Byte-exact version string captured from the probe envelope (SR-2.5). */
  binaryVersion: string;
}

/**
 * SubprocessClient drives the agent-director CLI binary as one subprocess
 * per verb call against a binary located by the SR-1 discovery pipeline.
 *
 * Constructed via Client.create() — the public surface.  The runtime
 * constructor is private; tests reach instances only through the factory.
 *
 * Spawn-time failure buckets (b.xht):
 *   1. Binary gone     — Bun.spawn throws ENOENT and statSync(binaryPath) fails
 *                        → ErrSystemInstallDisappeared
 *   2. CWD gone        — Bun.spawn throws ENOENT and statSync(process.cwd()) fails
 *                        (or process.cwd() itself throws) → ErrCallerCwdUnreachable
 *   3. Neither / other — re-thrown as-is so it surfaces via the ErrSubprocessCrash
 *                        path or as the original error.
 */
export class SubprocessClient {
  /** Canonicalized absolute path to the CLI binary (SR-1.5). */
  readonly #binaryPath: string;
  /** Byte-exact version string captured at construction (SR-2.5). */
  readonly #binaryVersion: string;
  /** Per-call timeout in milliseconds. */
  readonly #callTimeoutMs: number;
  /** Optional logger for non-fatal warnings. */
  readonly #logger: ClientOptions["logger"];
  /** Whether this client is still open. */
  #open: boolean;
  /** Global flags forwarded to every spawn (--store-path / --home / --tmux-command / --create-if-missing). */
  readonly #globalOpts: GlobalArgvOptions;
  /**
   * FFI-shape parity stub.  Always null in the subprocess model.
   * @internal
   */
  readonly _handle: null = null;
  /** Serialization queue (SR-3.4). */
  #tail: Promise<unknown>;
  /** Per-instance npm package version cache (b.6o1). */
  #npmPkgVersion: string | undefined;

  /**
   * Protected constructor — production code uses Client.create() instead.
   * Protected so that the public Client class (which extends this) can call
   * super() via SubprocessClient._construct().  External code cannot reach
   * the constructor: `new SubprocessClient(...)` and `new Client(...)` are
   * both compile-time TS errors.
   *
   * @internal
   */
  protected constructor(opts: ClientOptions, init: InternalClientInit) {
    const rawTimeout = opts.callTimeoutMs ?? DEFAULT_CALL_TIMEOUT_MS;
    if (rawTimeout <= 0) {
      throw new Error(
        `ClientOptions.callTimeoutMs must be positive (got ${rawTimeout}); ` +
          `omit the field to use the default (${DEFAULT_CALL_TIMEOUT_MS} ms)`,
      );
    }
    this.#callTimeoutMs = rawTimeout;
    this.#logger = opts.logger;
    this.#binaryPath = init.binaryPath;
    this.#binaryVersion = init.binaryVersion;

    // Forwarded verbatim: the CLI expands `~` (b.38a).
    const g: GlobalArgvOptions = {};
    if (opts.storePath !== undefined) g.storePath = opts.storePath;
    if (opts.tmuxCommand !== undefined) g.tmuxCommand = opts.tmuxCommand;
    if (opts.home !== undefined) g.home = opts.home;
    // buildArgv turns false into --create-if-missing false (b.78b).
    if (opts.createIfMissing !== undefined) g.createIfMissing = opts.createIfMissing;
    this.#globalOpts = g;

    this.#open = true;
    this.#tail = Promise.resolve();
  }

  /**
   * Internal-only factory entry point.  Callers in the same module use
   * `(SubprocessClient as any)._construct(...)`; we publish this as a
   * non-typed method so the TS `private constructor` fence holds for
   * external consumers while client.ts can still build an instance.
   *
   * @internal
   */
  static _construct(opts: ClientOptions, init: InternalClientInit): SubprocessClient {
    return new SubprocessClient(opts, init);
  }

  // -------------------------------------------------------------------------
  // Public getters (SR-4.1)
  // -------------------------------------------------------------------------

  /** Canonicalized absolute path to the CLI binary (SR-1.5 / SR-4.1). */
  get binaryPath(): string {
    return this.#binaryPath;
  }

  /** Byte-exact version string the CLI binary reported (SR-2.5 / SR-4.1). */
  get binaryVersion(): string {
    return this.#binaryVersion;
  }

  // -------------------------------------------------------------------------
  // Lifecycle
  // -------------------------------------------------------------------------

  /**
   * close marks this client as closed.  Idempotent.  Subsequent verb calls
   * throw ErrClientClosed.
   */
  close(): void {
    this.#open = false;
  }

  /** [Symbol.dispose] delegates to close() for `using` blocks. */
  [Symbol.dispose](): void {
    this.close();
  }

  /** Throw ErrClientClosed if the client has been closed. */
  #assertOpen(): void {
    if (!this.#open) throw new ErrClientClosed();
  }

  /**
   * @internal Tests only.
   */
  _assertOpenForTests(): void {
    this.#assertOpen();
  }

  // -------------------------------------------------------------------------
  // Core dispatch
  // -------------------------------------------------------------------------

  #enqueue<R>(verb: VerbName, params: unknown): Promise<R> {
    let callResolve!: (value: R) => void;
    let callReject!: (reason: unknown) => void;
    const callPromise = new Promise<R>((res, rej) => {
      callResolve = res;
      callReject = rej;
    });

    this.#tail = this.#tail.then(async () => {
      try {
        const result = await this.#doCall<R>(verb, params);
        callResolve(result);
      } catch (err) {
        callReject(err);
      }
    });

    return callPromise;
  }

  /**
   * #doCall — dispatch a single verb to the CLI subprocess.
   *
   * Spawn-time ENOENT failure buckets (b.xht):
   *   1. Binary gone  → ErrSystemInstallDisappeared
   *   2. CWD gone     → ErrCallerCwdUnreachable
   *   3. Neither/other → original error re-thrown
   */
  async #doCall<R>(verb: VerbName, params: unknown): Promise<R> {
    const cliPath = this.#binaryPath;
    const argv = buildArgv(cliPath, verb, params, this.#globalOpts);
    const startMs = Date.now();

    const spawnEnv: Record<string, string> = { ...process.env } as Record<string, string>;

    let proc!: Bun.Subprocess<"pipe", "pipe", "pipe">;
    try {
      proc = Bun.spawn({
        cmd: argv,
        stdin: "pipe",
        stdout: "pipe",
        stderr: "pipe",
        detached: false,
        env: spawnEnv,
      });
    } catch (err) {
      // b.xht: diagnose ENOENT from posix_spawn — binary-gone vs. cwd-gone vs. other.
      if (err instanceof Error && (err as NodeJS.ErrnoException).code === "ENOENT") {
        // Bucket 1: check whether the binary has disappeared.
        // Only treat as "binary gone" when stat fails with ENOENT, or when stat
        // succeeds but the path is not a regular file.  Other stat errors
        // (EACCES, EIO, etc.) mean the binary likely exists but is transiently
        // unreachable — fall through to the cwd check.
        let bucket1Fired = false;
        try {
          const st = statSync(this.#binaryPath);
          if (!st.isFile()) {
            bucket1Fired = true;
          }
        } catch (statErr) {
          if (
            statErr instanceof Error &&
            (statErr as NodeJS.ErrnoException).code === "ENOENT"
          ) {
            bucket1Fired = true;
          }
          // Other stat errors: fall through to bucket 2.
        }
        if (bucket1Fired) {
          throw new ErrSystemInstallDisappeared(verb, this.#binaryPath, err);
        }
        // Bucket 2: check whether the caller's cwd has disappeared.
        let cwd: string | undefined;
        try {
          cwd = process.cwd();
          const st = statSync(cwd);
          if (!st.isDirectory()) throw new Error("not a directory");
        } catch (cwdErr) {
          throw new ErrCallerCwdUnreachable(cwd ?? "<process.cwd() unavailable>", cwdErr);
        }
        // Bucket 3: neither binary nor cwd is verifiably gone — re-throw original.
        throw err;
      }
      // Non-ENOENT spawn failure — re-throw unchanged.
      throw err;
    }

    proc.stdin.end();

    let timedOut = false;
    const timeoutHandle = setTimeout(() => {
      timedOut = true;
      proc.kill("SIGTERM");
      const gracefulHandle = setTimeout(() => {
        proc.kill("SIGKILL");
      }, SIGKILL_GRACE_MS);
      proc.exited.then(
        () => clearTimeout(gracefulHandle),
        () => clearTimeout(gracefulHandle),
      );
    }, this.#callTimeoutMs);

    let stdoutText: string;
    let stderrText: string;
    try {
      [stdoutText, stderrText] = await Promise.all([
        new Response(proc.stdout).text(),
        new Response(proc.stderr).text(),
        proc.exited,
      ]).then(([out, err]) => [out, err]);
    } finally {
      clearTimeout(timeoutHandle);
    }

    const signalCode = proc.signalCode;
    const exitCode = proc.exitCode;
    const elapsedMs = Date.now() - startMs;

    if (timedOut) {
      await proc.exited.catch(() => {/* already exited */});
      throw new ErrCallTimeout(verb, elapsedMs, this.#callTimeoutMs);
    }

    if (signalCode !== null) {
      throw new ErrConsumerSignal(verb, signalCode);
    }

    if (exitCode !== 0) {
      const stderrLines = stderrText.trimEnd().split("\n");
      for (let i = stderrLines.length - 1; i >= 0; i--) {
        const line = stderrLines[i].trim();
        if (!line.startsWith("{")) continue;
        let parsed: unknown;
        try {
          parsed = JSON.parse(line);
        } catch {
          continue;
        }
        if (isErrorEnvelope(parsed)) {
          throwFromEnvelope(verb, parsed);
        }
      }
      throw new ErrSubprocessCrash(exitCode, null, stderrText);
    }

    let envelope: unknown;
    try {
      envelope = JSON.parse(stdoutText);
    } catch {
      throw new ErrSubprocessCrash(0, null, stderrText);
    }

    if (isErrorEnvelope(envelope)) {
      throwFromEnvelope(verb, envelope);
    }

    if (this.#logger?.debug) {
      this.#logger.debug(`SubprocessClient: ${verb} ok`, { elapsedMs });
    }

    return envelope as R;
  }

  // -------------------------------------------------------------------------
  // Verb methods — one per callable verb in src/internal/verbs.ts.
  // -------------------------------------------------------------------------

  /** spawn — launch a tracked agent in tmux; dropped_args reports removed resume tokens on a switch that starts fresh. */
  async spawn(params: SpawnParams): Promise<SpawnResult> {
    this.#assertOpen();
    return this.#enqueue<SpawnResult>("spawn", params);
  }

  /** status — get the current state of a Spawn. */
  async status(params: StatusParams): Promise<StatusResult> {
    this.#assertOpen();
    return this.#enqueue<StatusResult>("status", params);
  }

  /** get — fetch the full Spawn record. */
  async get(params: GetParams): Promise<GetResult> {
    this.#assertOpen();
    return this.#enqueue<GetResult>("get", params);
  }

  /** getMany — fetch get's full rows in order, listing ids without a record separately. */
  async getMany(params: GetManyParams): Promise<GetManyResult> {
    this.#assertOpen();
    return this.#enqueue<GetManyResult>("get-many", params);
  }

  /**
   * sendKeys — send keystrokes to a Spawn's tmux pane: text (Enter appended unless no_enter) or
   * one key; with request_token, a pane answer to a fallen-back permission request (one key, no
   * Enter).
   */
  async sendKeys(params: SendKeysParams): Promise<SendKeysResult> {
    this.#assertOpen();
    return this.#enqueue<SendKeysResult>("send-keys", params);
  }

  /**
   * forceDelivery — force an agent's Held Messages now, past the waits for turn end, a Dialog or
   * compaction. It resolves within about 15 seconds with this attempt's force_result, stored under
   * its force_id: handed_over, pending, refused or failed, each with its reason. When the row's
   * published current Launch is recorded not_covered it is refused, reason agent_not_covered.
   */
  async forceDelivery(params: ForceDeliveryParams): Promise<ForceDeliveryResult> {
    this.#assertOpen();
    return this.#enqueue<ForceDeliveryResult>("force-delivery", params);
  }

  /** getForce — read a stored force attempt by force_id (durable facts only; starts no work). */
  async getForce(params: GetForceParams): Promise<GetForceResult> {
    this.#assertOpen();
    return this.#enqueue<GetForceResult>("get-force", params);
  }

  /**
   * getDelivery — read a confirmed Message's Result by caller_uuid and delivery_request_id
   * (durable facts only; starts no work). unknown and retention_expired are not permission to
   * resend; a store failure rejects, never resolves unknown.
   */
  async getDelivery(params: GetDeliveryParams): Promise<GetDeliveryResult> {
    this.#assertOpen();
    return this.#enqueue<GetDeliveryResult>("get-delivery", params);
  }

  /** readPane — read the current contents of a Spawn's tmux pane. */
  async readPane(params: ReadPaneParams): Promise<ReadPaneResult> {
    this.#assertOpen();
    return this.#enqueue<ReadPaneResult>("read-pane", params);
  }

  /** kill — terminate a Spawn's tmux session. */
  async kill(params: KillParams): Promise<KillResult> {
    this.#assertOpen();
    return this.#enqueue<KillResult>("kill", params);
  }

  /** decide — resolve a pending permission request. */
  async decide(params: DecideParams): Promise<DecideResult> {
    this.#assertOpen();
    return this.#enqueue<DecideResult>("decide", params);
  }

  /** getPermission — fetch a permission_requests row by request_token. */
  async getPermission(params: GetPermissionParams): Promise<GetPermissionResult> {
    this.#assertOpen();
    return this.#enqueue<GetPermissionResult>("get-permission", params);
  }

  /**
   * recordPaneAnswer — record that a fallen-back permission request was answered outside
   * agent-director (types nothing). Rejects with ErrClaimTooSoon (retry at errDetails.not_before)
   * until its relay hook has been gone 2 s, and with ErrPaneChanged when the pane no longer has
   * expect_pane_sha256.
   */
  async recordPaneAnswer(params: RecordPaneAnswerParams): Promise<RecordPaneAnswerResult> {
    this.#assertOpen();
    return this.#enqueue<RecordPaneAnswerResult>("record-pane-answer", params);
  }

  /**
   * setNotes — replace a row's Notes; empty text clears.
   * Plain text any caller and the agent can read: never store secrets.
   * See https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes.
   */
  async setNotes(params: SetNotesParams): Promise<SetNotesResult> {
    this.#assertOpen();
    return this.#enqueue<SetNotesResult>("set-notes", params);
  }

  /** resume — relaunch a finished row interactively with its own current
   * session or the current session of the row named by resume_from,
   * filtering stored session selectors, Claude print mode and orphaned cloud
   * controls while preserving other arguments and option-owned values. Claude
   * inputs missing a recognized required value get literal filtering only;
   * parsed-role preservation applies when all required values are present. The
   * saved prompt is never replayed, and altered Claude short clusters are
   * re-encoded only when needed to preserve their original parsed meaning. */
  async resume(params: ResumeParams): Promise<ResumeResult> {
    this.#assertOpen();
    return this.#enqueue<ResumeResult>("resume", params);
  }

  /** One bounded all-agent check. A transport timeout proves neither rollback nor completion. */
  async sweep(params: SweepParams = {}): Promise<SweepResult> {
    this.#assertOpen();
    return this.#enqueue<SweepResult>("sweep", params);
  }

  /** Compatibility entry for sweep; uses the retained CLI spelling for older binaries. */
  async findMissing(params: FindMissingParams): Promise<FindMissingResult> {
    this.#assertOpen();
    return this.#enqueue<FindMissingResult>("find-missing", params);
  }

  /**
   * expire — remove finished rows older than the retention window whose
   * agent is gone, and report the rows it keeps.
   */
  async expire(params: ExpireParams): Promise<ExpireResult> {
    this.#assertOpen();
    return this.#enqueue<ExpireResult>("expire", params);
  }

  /** makeTemplate — save a reusable spawn preset. */
  async makeTemplate(params: MakeTemplateParams): Promise<MakeTemplateResult> {
    this.#assertOpen();
    return this.#enqueue<MakeTemplateResult>("make-template", params);
  }

  /**
   * list — query Light Rows with optional filter params.
   * Read other fields with get-many (`Client.getMany`).
   */
  async list(params: ListParams): Promise<ListResult> {
    this.#assertOpen();
    return this.#enqueue<ListResult>("list", params);
  }

  /**
   * listSubagents — whether an agent tracks subagents, and every subagent record of the row's
   * current life, across every launch of it. Rejects with ErrSpawnNotFound when no row has the id.
   */
  async listSubagents(params: ListSubagentsParams): Promise<ListSubagentsResult> {
    this.#assertOpen();
    return this.#enqueue<ListSubagentsResult>("list-subagents", params);
  }

  /**
   * pause — politely shut down a waiting Spawn. With only_if_waiting: true, the row's current
   * Launch's recorded coverage decides first, in any state: not_covered rejects with
   * ErrSpawnNotPausable (cause agent_not_covered), ending nothing; covered claims the Launch or
   * rejects not_waiting or turn_pending (PauseParams.only_if_waiting); the rest of this applies
   * only without it. Held like a plain sendKeys without
   * expect_pane_sha256: rejects, typing nothing, with ErrSendKeysWhileRelayed, ErrRelayFallenBack
   * or ErrDialogMaybeOpen whenever that sendKeys would. It takes no pane hash, and the hold
   * (ErrDialogMaybeOpen) lasts until the agent's hooks prove each request gone, whatever is
   * done at the pane. Past it: readPane, answer any dialog, then sendKeys `/exit` with the judged
   * pane's expect_pane_sha256; or kill. On a Codex row whose agent process is gone and which
   * holds an end report, pause moves the row to `ended` (before typing anything, or while it
   * waits) and succeeds. ErrPauseTimeout carries PauseTimeoutDetails with
   * inspection_required: true: pass it to a caller that can inspect get/readPane and decide
   * before more input. A prompt may be open, but is not proven; never retry pause automatically.
   */
  async pause(params: PauseParams): Promise<PauseResult> {
    this.#assertOpen();
    return this.#enqueue<PauseResult>("pause", params);
  }

  /** version — return the npm package version (b.6o1) plus the CLI's commit SHA. */
  async version(params: VersionParams): Promise<VersionResult> {
    this.#assertOpen();
    if (this.#npmPkgVersion === undefined) {
      this.#npmPkgVersion = await loadNpmPackageVersion();
    }
    const cliResp = await this.#enqueue<VersionResult>("version", params);
    return { ...cliResp, version: this.#npmPkgVersion };
  }
}
