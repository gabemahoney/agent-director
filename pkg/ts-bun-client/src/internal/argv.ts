/**
 * argv.ts — verb-driven argv builder for the subprocess Client.
 *
 * Exports a single pure function `buildArgv(cliPath, verb, params, globalOpts?)`
 * that converts typed verb parameters into a complete CLI argv array:
 *
 *   [cliPath, ...globalFlags, verbName, ...verbFlags]
 *
 * Rules:
 *   - Long-flag form (e.g. --cwd, --instance-id); get-many takes ids as words.
 *   - No shell interpolation, no sh -c.
 *   - Mapping between camelCase method name and kebab CLI verb follows the
 *     same mapping in src/internal/verbs.ts.
 *   - Optional fields are omitted when undefined / falsy. Notes is included
 *     whenever present, as one --notes=<text> token, even for empty text.
 *   - Boolean flags (--no-pre-trust, --reuse-finished, --ansi, --overwrite,
 *     --only-if-waiting) are only appended when the field is explicitly true.
 *   - Delivery and busy send's options (send_mode, confirmed_delivery, caller_uuid, force,
 *     confirm_from_transcripts) are appended whenever the field is present
 *     (!== undefined), a boolean as --flag=true or --flag=false, so an explicit
 *     false or wait_turn reaches the verb's coverage check.
 *   - Global flags (b.32k: --store-path, --home, --tmux-command; b.78b:
 *     --create-if-missing) appear BEFORE the verb token so the CLI's
 *     global-flag parser in internal/clisetup/globalflags.go strips them
 *     prior to verb dispatch.
 *   - A params object carrying an old key (OLD_PARAM_KEYS) is refused with
 *     ErrInvalidFlags naming the new key, thrown from buildArgv before any
 *     argv is built, so no subprocess runs (SR-4.3).
 *   - spawn's and make-template's extra_env keys that are not valid env-var
 *     names are refused with ErrReservedEnvKey, the name the CLI gives every
 *     refused extra_env key, thrown from buildArgv, so no subprocess runs
 *     (b.vpb, b.66q; see extraEnvFlags).
 *   - get-many refuses global-flag names and equals spellings as ids for
 *     compatibility with older binaries. It also refuses NUL bytes, which
 *     CLI arguments cannot carry. Both checks run before any subprocess.
 *
 * Implements SRD SR-1.2 (argv construction is verb-driven and shell-free).
 *
 * Internal — NOT re-exported from src/index.ts.
 */

import { ErrInvalidFlags, ErrInvalidNotes, ErrReservedEnvKey } from "../errors.js";
import type { VerbName } from "./verbs.js";
import type {
  SpawnParams,
  StatusParams,
  GetParams,
  GetManyParams,
  SendKeysParams,
  ReadPaneParams,
  KillParams,
  DecideParams,
  GetPermissionParams,
  RecordPaneAnswerParams,
  SetNotesParams,
  ResumeParams,
  ExpireParams,
  MakeTemplateParams,
  ListParams,
  ListSubagentsParams,
  PauseParams,
  ForceDeliveryParams,
  GetForceParams,
  GetDeliveryParams,
  AgentDefaultParams,
} from "../types.js";

// ---------------------------------------------------------------------------
// Public API
// ---------------------------------------------------------------------------

/** The four CLI global-flag names. Internal only. */
export const GLOBAL_FLAGS = [
  "--store-path", "--home", "--tmux-command", "--create-if-missing",
] as const;

/**
 * GlobalArgvOptions — values for the global CLI flags (b.32k, b.78b). Each
 * field is optional; when undefined the corresponding flag is omitted from
 * argv and the CLI's own default-resolution kicks in.
 *
 * Path values are forwarded verbatim; the CLI expands `~` in them (b.38a).
 */
export interface GlobalArgvOptions {
  /** Path forwarded to the CLI as `--store-path`. */
  storePath?: string;
  /** Path forwarded to the CLI as `--home`. */
  home?: string;
  /** Path forwarded to the CLI as `--tmux-command`. */
  tmuxCommand?: string;
  /**
   * `false` is forwarded to the CLI as `--create-if-missing false`. `true`
   * adds no flag: creating a missing store is already the CLI's default, and
   * a binary older than the flag would reject every call that carries it.
   */
  createIfMissing?: boolean;
}

/**
 * buildArgv converts a CLI binary path, verb name, and typed parameters into
 * a complete CLI argv array:
 *
 *   [cliPath, ...globalFlags, verbName, ...verbFlags]
 *
 * Global flags are inserted BEFORE the verb token because the CLI's
 * `ParseGlobalFlags` pre-scan operates on os.Args[1:] before verb dispatch
 * (see internal/clisetup/globalflags.go). b.32k.
 *
 * @param cliPath    The absolute path to the CLI binary (argv[0]).
 * @param verb       The kebab-case verb name (must be a VerbName).
 * @param params     The typed params object for the verb.
 * @param globalOpts Optional global-flag values (--store-path / --home /
 *                   --tmux-command / --create-if-missing). When undefined or
 *                   all-fields-omitted, no global flags appear in argv and
 *                   the CLI applies its own default-resolution.
 * @returns          The full argv array starting with cliPath.
 */
export function buildArgv(
  cliPath: string,
  verb: VerbName,
  params: unknown,
  globalOpts?: GlobalArgvOptions
): string[] {
  refuseOldKeys(verb, params);
  const globalFlags = buildGlobalFlags(globalOpts);
  const verbFlags = buildVerbFlags(verb, params);
  return [cliPath, ...globalFlags, ...verbFlags];
}

/**
 * OLD_PARAM_KEYS is the one table of parameter names this client refuses, each
 * with the name that replaced it (SR-4.3). It is the only place in the client's
 * sources where an old name may be spelled.
 */
const OLD_PARAM_KEYS: ReadonlyArray<{ readonly old: string; readonly renamed: string }> = [
  { old: "claude_instance_id", renamed: "instance_id" },
  { old: "claude_args", renamed: "agent_args" },
];

/**
 * refuseOldKeys throws ErrInvalidFlags, naming the new key of each old key
 * that params carries, so no subprocess runs. An old key is refused whatever
 * the verb and is never dropped or mapped to its replacement.
 */
function refuseOldKeys(verb: VerbName, params: unknown): void {
  if (typeof params !== "object" || params === null) return;
  const found = OLD_PARAM_KEYS.filter(({ old }) =>
    Object.prototype.hasOwnProperty.call(params, old),
  );
  if (found.length === 0) return;
  const parts = found.map(
    ({ old, renamed }) => `${JSON.stringify(old)} is no longer accepted; use ${JSON.stringify(renamed)}`,
  );
  throw new ErrInvalidFlags(verb, "ErrInvalidFlags", parts.join("; "));
}

/**
 * buildGlobalFlags returns the global-flag tokens that go BEFORE the verb
 * name. Each flag is emitted in two-token `--flag value` form only when the
 * corresponding field on globalOpts is set; `--create-if-missing` only when
 * createIfMissing is `false` (see GlobalArgvOptions.createIfMissing).
 */
function buildGlobalFlags(opts: GlobalArgvOptions | undefined): string[] {
  if (!opts) return [];
  const f: string[] = [];
  if (opts.storePath !== undefined) f.push("--store-path", opts.storePath);
  if (opts.home !== undefined) f.push("--home", opts.home);
  if (opts.tmuxCommand !== undefined) f.push("--tmux-command", opts.tmuxCommand);
  if (opts.createIfMissing === false) f.push("--create-if-missing", "false");
  return f;
}

/**
 * buildVerbFlags returns [verbName, ...flags] without the cliPath prefix.
 * Used internally and exposed for testing.
 */
function buildVerbFlags(verb: VerbName, params: unknown): string[] {
  switch (verb) {
    case "version":
      return buildVersion();
    case "spawn":
      return buildSpawn(params as SpawnParams);
    case "status":
      return buildStatus(params as StatusParams);
    case "get":
      return buildGet(params as GetParams);
    case "get-many":
      return buildGetMany(params as GetManyParams);
    case "send-keys":
      return buildSendKeys(params as SendKeysParams);
    case "force-delivery":
      return ["force-delivery", "--instance-id", (params as ForceDeliveryParams).instance_id];
    case "get-force":
      return ["get-force", "--force-id", (params as GetForceParams).force_id];
    case "get-delivery": {
      const p = params as GetDeliveryParams;
      refuseMalformedUnicode("get-delivery", "delivery_request_id", p.delivery_request_id);
      return ["get-delivery", "--caller-uuid", p.caller_uuid, "--delivery-request-id", p.delivery_request_id];
    }
    case "read-pane":
      return buildReadPane(params as ReadPaneParams);
    case "kill":
      return buildKill(params as KillParams);
    case "decide":
      return buildDecide(params as DecideParams);
    case "get-permission":
      return buildGetPermission(params as GetPermissionParams);
    case "record-pane-answer":
      return buildRecordPaneAnswer(params as RecordPaneAnswerParams);
    case "set-notes":
      return buildSetNotes(params as SetNotesParams);
    case "resume":
      return buildResume(params as ResumeParams);
    case "sweep":
    case "find-missing":
      // Both spellings take no flags; timeout_ms remains accepted but ignored.
      return [verb];
    case "expire":
      return buildExpire(params as ExpireParams);
    case "make-template":
      return buildMakeTemplate(params as MakeTemplateParams);
    case "list":
      return buildList(params as ListParams);
    case "list-subagents":
      return buildListSubagents(params as ListSubagentsParams);
    case "pause":
      return buildPause(params as PauseParams);
    default: {
      // Exhaustive check — TypeScript will error here if a VerbName case is
      // missing. At runtime this branch is unreachable.
      const _exhaustive: never = verb;
      throw new Error(`buildVerbFlags: unhandled verb "${String(_exhaustive)}"`);
    }
  }
}

// ---------------------------------------------------------------------------
// Per-verb builders
// ---------------------------------------------------------------------------

function buildGetMany(p: GetManyParams): string[] {
  for (const [i, id] of p.instance_ids.entries()) {
    if (GLOBAL_FLAGS.some((flag) => id === flag || id.startsWith(`${flag}=`))) {
      throw new ErrInvalidFlags("get-many", "ErrInvalidFlags",
        `get-many: id at position ${i + 1} would be consumed as a CLI global flag`);
    }
    if (id.includes("\u0000")) {
      throw new ErrInvalidFlags("get-many", "ErrInvalidFlags",
        `get-many: id at position ${i + 1} contains a NUL byte, which a CLI argument cannot carry`);
    }
  }
  return ["get-many", ...p.instance_ids];
}

/**
 * notesFlag preserves Notes as one argv token, including an empty value.
 * Every Notes entry point, including set-notes, must reuse this refusal and
 * encoding rule. The binary owns the UTF-8 byte-size check.
 */
function notesFlag(verb: VerbName, value: string): string {
  let rule: "invalid_utf8" | "nul_byte" | undefined;
  // Iteration combines valid surrogate pairs; remaining surrogates would
  // otherwise be replaced while encoding the subprocess argument.
  for (const char of value) {
    const point = char.codePointAt(0)!;
    if (point >= 0xd800 && point <= 0xdfff) {
      rule = "invalid_utf8";
      break;
    }
  }
  if (rule === undefined && value.includes("\u0000")) rule = "nul_byte";
  if (rule !== undefined) {
    throw new ErrInvalidNotes(verb, "ErrInvalidNotes",
      `rule ${rule} (limit 1024 bytes)`, { rule, limit_bytes: 1024 });
  }
  return `--notes=${value}`;
}

function buildVersion(): string[] {
  return ["version"];
}

function buildSpawn(p: SpawnParams): string[] {
  const f: string[] = ["spawn"];
  if (p.notes !== undefined) f.push(notesFlag("spawn", p.notes));

  f.push("--cwd", p.cwd);

  if (p.template !== undefined) f.push("--template", p.template);
  if (p.agent !== undefined && p.agent !== "") f.push("--agent", p.agent);
  if (p.instance_id !== undefined) f.push("--instance-id", p.instance_id);
  if (p.tmux_session_name !== undefined)
    f.push("--tmux-session-name", p.tmux_session_name);
  if (p.relay_mode !== undefined && p.relay_mode !== "")
    f.push("--relay-mode", p.relay_mode);
  if (p.no_pre_trust === true) f.push("--no-pre-trust");
  if (p.reuse_finished === true) f.push("--reuse-finished");
  // null and 0 are no override, as omitted; the CLI refuses any other
  // non-integer or out-of-range value.
  const timeout = p.idle_screen_timeout_seconds;
  if (timeout !== undefined && timeout !== null && timeout !== 0)
    f.push("--idle-screen-timeout-seconds", String(timeout));

  // Repeatable --label k=v
  if (p.label) {
    for (const lv of p.label) f.push("--label", lv);
  }

  // Repeatable --extra-env K=V; a key that is not a valid env-var name is
  // refused first (b.vpb).
  if (p.extra_env) f.push(...extraEnvFlags("spawn", p.extra_env));

  // Repeatable permission flags
  if (p.allow) {
    for (const a of p.allow) f.push("--allow", a);
  }
  if (p.deny) {
    for (const d of p.deny) f.push("--deny", d);
  }
  if (p.ask) {
    for (const a of p.ask) f.push("--ask", a);
  }

  if (p.delivery !== undefined) f.push("--delivery", p.delivery);
  f.push(...agentDefaultFlags(p));

  // agent_args go after '--' as positional args
  if (p.agent_args && p.agent_args.length > 0) {
    f.push("--", ...p.agent_args);
  }

  return f;
}

/**
 * extraEnvFlags returns env as repeatable `--extra-env K=V` arguments, in
 * insertion order, for spawn's and make-template's argv. It first refuses a key
 * that is not a valid env-var name (invalidExtraEnvKey) by throwing
 * ErrReservedEnvKey for verb, with the Go side's description, so no subprocess
 * runs (b.vpb for spawn, b.66q for make-template): the CLI splits each K=V at
 * its first "=", so it could not carry such a key unchanged.
 */
function extraEnvFlags(verb: VerbName, env: Record<string, string>): string[] {
  const bad = invalidExtraEnvKey(env);
  if (bad !== undefined) {
    const key = JSON.stringify(bad.key);
    throw new ErrReservedEnvKey(
      verb,
      "ErrReservedEnvKey",
      `extra_env key ${key} is not a valid env-var name: ${bad.problem}; remove ${key} from extra_env, and ${INVALID_ENV_KEY_ALTERNATIVE}`,
    );
  }
  const f: string[] = [];
  for (const [k, v] of Object.entries(env)) f.push("--extra-env", `${k}=${v}`);
  return f;
}

/**
 * What a caller whose extra_env key is not a valid env-var name does instead;
 * the same text as spawn.InvalidEnvKeyAlternative in the Go source.
 */
const INVALID_ENV_KEY_ALTERNATIVE =
  "give each variable its own name as the key (not empty, with no '=' and no NUL byte) and its value as the value";

/**
 * invalidExtraEnvKey returns the first key of env, in sorted order, that is
 * not a valid env-var name, with what is wrong with it; undefined when every
 * key is valid (b.vpb). A key is invalid when it is empty, contains "=" or
 * contains a NUL character, the rule and texts of the Go side's
 * spawn.InvalidEnvKey and spawn.EnvKeyProblem, which spawn and make-template
 * apply for MCP and Go callers (and spawn for a template's keys).
 *
 * This client must check it itself: it passes each entry as one
 * `--extra-env K=V` argument, and the CLI splits that at its first "=". A key
 * holding "=" would reach spawn as a different key and value (silently
 * rewritten), an empty key would be refused as a malformed flag
 * (ErrInvalidFlags), and a NUL cannot be carried in an argument.
 */
function invalidExtraEnvKey(
  env: Record<string, string>,
): { key: string; problem: string } | undefined {
  for (const key of Object.keys(env).sort()) {
    if (key === "") {
      return { key, problem: "it is empty, so tmux would be given \"=<value>\", which names no variable" };
    }
    if (key.includes("=")) {
      return {
        key,
        problem: "it contains '=', and tmux splits each KEY=VALUE entry at its first '=', so it would set a different variable",
      };
    }
    if (key.includes("\0")) {
      return { key, problem: "it contains a NUL byte, which no env-var name can hold and no tmux argument can carry" };
    }
  }
  return undefined;
}

function buildStatus(p: StatusParams): string[] {
  return ["status", "--instance-id", p.instance_id];
}

function buildGet(p: GetParams): string[] {
  return ["get", "--instance-id", p.instance_id];
}

function rowVersionFlags(verb: string, value: number | undefined): string[] {
  if (value === undefined) return [];
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0)
    throw new ErrInvalidFlags(verb, "ErrInvalidFlags", `${verb}: if_row_version must be a non-negative safe integer`);
  return ["--if-row-version", String(value)];
}

function buildSendKeys(p: SendKeysParams): string[] {
  const f: string[] = ["send-keys", "--instance-id", p.instance_id, ...rowVersionFlags("send-keys", p.if_row_version)];
  refuseMalformedUnicode("send-keys", "text", p.text);
  refuseMalformedUnicode("send-keys", "delivery_request_id", p.delivery_request_id);
  if (p.text !== undefined) f.push("--text", p.text);
  if (p.allow_pending === true) f.push("--allow-pending");
  // The raw-key fields are forwarded whenever present, false and 0 included,
  // because a Covered Agent's send refuses their presence; other agents read
  // the same values as omitted.
  if (p.no_enter === true) f.push("--no-enter");
  else if (p.no_enter === false) f.push("--no-enter=false");
  if (p.key !== undefined) f.push("--key", p.key);
  if (p.expect_pane_sha256 !== undefined) f.push("--expect-pane-sha256", p.expect_pane_sha256);
  if (p.n_lines !== undefined) f.push("--n-lines", String(p.n_lines));
  if (p.request_token !== undefined) f.push("--request-token", p.request_token);
  if (p.as !== undefined) f.push("--as", p.as);
  if (p.delivery_request_id !== undefined) f.push("--delivery-request-id", p.delivery_request_id);
  if (p.send_mode !== undefined) f.push("--send-mode", p.send_mode);
  if (p.confirmed_delivery !== undefined) f.push(`--confirmed-delivery=${p.confirmed_delivery}`);
  if (p.caller_uuid !== undefined) f.push("--caller-uuid", p.caller_uuid);
  if (p.force !== undefined) f.push(`--force=${p.force}`);
  return f;
}

/** Refuse lone UTF-16 surrogates before CLI argument encoding replaces them. */
function refuseMalformedUnicode(verb: "send-keys" | "get-delivery", name: string, value: string | undefined): void {
  if (value === undefined) return;
  // Iteration combines valid surrogate pairs into a single code point.
  for (const char of value) {
    const point = char.codePointAt(0)!;
    if (point >= 0xd800 && point <= 0xdfff) {
      const problem = verb === "get-delivery"
        ? "delivery_request_id must be nonempty UTF-8; nothing was read"
        : `${name} must be valid UTF-8; nothing was stored, sent or typed`;
      throw new ErrInvalidFlags(verb, "ErrInvalidFlags", `${verb}: ${problem}`);
    }
  }
}

/**
 * agentDefaultFlags returns spawn's, resume's and make-template's busy-send
 * Agent Default flags for each field present, false and wait_turn included.
 */
function agentDefaultFlags(p: AgentDefaultParams): string[] {
  const f: string[] = [];
  if (p.send_mode !== undefined) f.push("--send-mode", p.send_mode);
  if (p.confirmed_delivery !== undefined) f.push(`--confirmed-delivery=${p.confirmed_delivery}`);
  if (p.confirm_from_transcripts !== undefined)
    f.push(`--confirm-from-transcripts=${p.confirm_from_transcripts}`);
  return f;
}

function buildReadPane(p: ReadPaneParams): string[] {
  const f: string[] = ["read-pane", "--instance-id", p.instance_id];
  // 0 means the default, which the CLI applies when the flag is absent; any
  // other value goes through, so the CLI refuses a negative one (b.c4n)
  // rather than this builder dropping it.
  if (p.n_lines !== undefined && p.n_lines !== 0)
    f.push("--n-lines", String(p.n_lines));
  if (p.ansi === true) f.push("--ansi");
  if (p.allow_pending === true) f.push("--allow-pending");
  return f;
}

function buildKill(p: KillParams): string[] {
  return ["kill", "--instance-id", p.instance_id, ...rowVersionFlags("kill", p.if_row_version)];
}

function buildDecide(p: DecideParams): string[] {
  const f: string[] = [
    "decide",
    "--instance-id",
    p.instance_id,
    "--decision",
    p.decision,
  ];
  if (p.request_token !== undefined) f.push("--request-token", p.request_token);
  if (p.reason !== undefined) f.push("--reason", p.reason);
  if (p.max_wait_ms !== undefined) f.push("--max-wait-ms", String(p.max_wait_ms));
  return f;
}

function buildGetPermission(p: GetPermissionParams): string[] {
  return ["get-permission", "--request-token", p.request_token];
}

function buildRecordPaneAnswer(p: RecordPaneAnswerParams): string[] {
  const f: string[] = [
    "record-pane-answer",
    "--request-token",
    p.request_token,
    "--as",
    p.as,
    "--expect-pane-sha256",
    p.expect_pane_sha256,
  ];
  if (p.n_lines !== undefined && p.n_lines !== 0) f.push("--n-lines", String(p.n_lines));
  return f;
}

function buildSetNotes(p: SetNotesParams): string[] {
  if (typeof p?.notes !== "string") {
    throw new ErrInvalidFlags("set-notes", "ErrInvalidFlags", "set-notes: notes must be a string");
  }
  return ["set-notes", "--instance-id", p.instance_id, notesFlag("set-notes", p.notes)];
}

function buildResume(p: ResumeParams): string[] {
  const f: string[] = ["resume", "--instance-id", p.instance_id];
  if (p.resume_from !== undefined) f.push("--resume-from", p.resume_from);
  if (p.allow) {
    for (const a of p.allow) f.push("--allow", a);
  }
  if (p.delivery !== undefined) f.push("--delivery", p.delivery);
  f.push(...agentDefaultFlags(p));
  return f;
}

function buildExpire(p: ExpireParams): string[] {
  const f: string[] = ["expire"];
  if (p.older_than !== undefined) f.push("--older-than", p.older_than);
  return f;
}

function buildMakeTemplate(p: MakeTemplateParams): string[] {
  const f: string[] = ["make-template", "--name", p.name];

  if (p.cwd !== undefined) f.push("--cwd", p.cwd);
  if (p.agent !== undefined && p.agent !== "") f.push("--agent", p.agent);
  if (p.relay_mode !== undefined && p.relay_mode !== "")
    f.push("--relay-mode", p.relay_mode);
  if (p.overwrite === true) f.push("--overwrite");
  if (p.delivery !== undefined) f.push("--delivery", p.delivery);
  f.push(...agentDefaultFlags(p));

  // Repeatable --label k=v
  if (p.label) {
    for (const lv of p.label) f.push("--label", lv);
  }

  // Repeatable --extra-env K=V; a key that is not a valid env-var name is
  // refused first, as for spawn (b.66q).
  if (p.extra_env) f.push(...extraEnvFlags("make-template", p.extra_env));

  // Repeatable permission flags
  if (p.allow) {
    for (const a of p.allow) f.push("--allow", a);
  }
  if (p.deny) {
    for (const d of p.deny) f.push("--deny", d);
  }
  if (p.ask) {
    for (const a of p.ask) f.push("--ask", a);
  }

  // Repeatable --agent-args (each element is a separate flag invocation)
  if (p.agent_args) {
    for (const a of p.agent_args) f.push("--agent-args", a);
  }

  return f;
}

function buildListSubagents(p: ListSubagentsParams): string[] {
  return ["list-subagents", "--instance-id", p.instance_id];
}

function buildList(p: ListParams): string[] {
  const f: string[] = ["list"];

  // --state takes a comma-separated list as a single flag value
  if (p.state && p.state.length > 0) f.push("--state", p.state.join(","));

  // Repeatable --label k=v
  if (p.label) {
    for (const lv of p.label) f.push("--label", lv);
  }

  if (p.parent !== undefined) f.push("--parent", p.parent);
  if (p.cwd !== undefined) f.push("--cwd", p.cwd);
  if (p.tmux_session_name !== undefined)
    f.push("--tmux-session-name", p.tmux_session_name);
  // 0 is the CLI's default; any other value goes through, so the CLI refuses
  // a negative one (b.c4n) rather than this builder dropping it.
  if (p.limit !== undefined && p.limit !== 0)
    f.push("--limit", String(p.limit));

  return f;
}

function buildPause(p: PauseParams): string[] {
  const f: string[] = ["pause", "--instance-id", p.instance_id];
  if (p.only_if_waiting === true) f.push("--only-if-waiting");
  return f;
}
