/**
 * Smoke test — spawn verb
 *
 * Happy path: cwd = the temp HOME, whose .claude.json lacks its trust entry;
 * pre_trust ok writes the entry, no_pre_trust reports skipped and leaves the
 * file byte-identical (SR-22.6).
 * Errors: empty cwd → ErrCwdMissing; no agent (absent or empty) → ErrAgentMissing and a
 * wrong-case agent → ErrAgentInvalid, each with no row (SR-1.1); an id with a control character →
 * ErrInvalidFlags with no row and no session, with or without reuse_finished;
 * Agent Defaults for codex, fresh or reused → ErrCantSend agent_not_covered (SR-9.2).
 * reuse_finished (SR-10.1, SR-10.2): without an id it mints one; with an id an
 * ended row is reused (pending, one session); without the opt-in an ended row
 * collides (ErrInstanceIdCollision), row unchanged, no session.
 */

import { test, expect } from "bun:test";
import * as path from "path";
import * as fs from "fs";
import { withTempHome } from "../internal/tempHome.js";
import {
  runHelper, privateTmuxSocket, fakeTmuxCalls, withProcessEnv, CLAUDE_JSON, trustEntry, seedOuterParent,
  homeStore, openClient, rejection, spawnClaude, expectAgentNotCovered,
  FAKE_TMUX_BIN, badSettingTemplates, configureDroidRules, expectPaneOnlyRefusal, settingRefusal, type PaneOnlyRefusal,
} from "../internal/helper.js";
import {
  ErrSpawnDeniedFlag, ErrCwdMissing, ErrInvalidFlags, ErrInstanceIdCollision, ErrAgentMissing, ErrAgentInvalid, AgentDirectorError,
  ErrLaunchGuardRefused, ErrPermissionRulesRefused, ErrPermissionsUnsupported, ErrTemplateMalformed, ErrReservedEnvKey,
  ErrInvalidNotes, ErrStoreOpen, ErrModelMissing, ErrAgentArgsMismatch, ErrTemplateAgentMissing,
  type Client, type SpawnParams,
} from "../../src/index.js";
import { GLOBAL_FLAGS } from "../../src/internal/argv.js";

// b.oxn: the real Client/CLI preserves Notes while genuine global options
// determine the store, trust/launch home, selected tmux and creation policy.
test("Notes real spawn round trips and global-looking values keep intended routing", async () => {
  await withTempHome(async (inherited) => {
    const home = path.join(inherited, "intended-home"), decoy = path.join(inherited, "decoy");
    fs.mkdirSync(home); fs.mkdirSync(decoy);
    const configDir = path.dirname(homeStore(home));
    fs.mkdirSync(configDir, { recursive: true });
    fs.writeFileSync(path.join(configDir, "config.toml"), "[defaults]\ninject_help_hook = true\n");
    const store = path.join(inherited, "intended.db");
    runHelper("seed-empty-store", { store });
    seedOuterParent(store);
    const trust = path.join(home, ".claude.json");
    fs.writeFileSync(trust, JSON.stringify({ projects: {} }));
    const tmuxCommand = path.join(inherited, "selected-tmux");
    fs.symlinkSync(FAKE_TMUX_BIN, tmuxCommand);
    const log = path.join(inherited, "fake-tmux.log");
    const prefix = "PRIVATE-NOTES-smoke-oxn\n雪�😀";
    const remaining = 1024 - Buffer.byteLength(prefix);
    const boundary = prefix + "é".repeat(Math.floor(remaining / 2)) + " ".repeat(remaining % 2);
    const values = [undefined, "", prefix, boundary, ...GLOBAL_FLAGS.flatMap((flag) =>
      [flag, `${flag}=${flag === "--create-if-missing" ? "true" : path.join(decoy, "unused")}`])];
    using client = await openClient(store, { home, tmuxCommand, createIfMissing: false });
    await withProcessEnv({ FAKE_TMUX_LOG: log, TMUX_TMPDIR: inherited, TMUX: undefined }, async () => {
      for (const notes of values) {
        const result = await spawnClaude(client, { cwd: home, ...(notes === undefined ? {} : { notes }) });
        const get = await client.get({ instance_id: result.instance_id });
        expect(get.notes).toBe(notes ?? "");
        const many = await client.getMany({ instance_ids: [result.instance_id] });
        expect(many.not_found).toEqual([]);
        expect(many.spawns.map((row) => [row.instance_id, row.notes, row.state]))
          .toEqual([[result.instance_id, notes ?? "", get.state]]);
      }
      const calls = fakeTmuxCalls(log);
      expect(calls.length).toBeGreaterThan(0);
      expect(calls.every((argv) => argv[0] === tmuxCommand)).toBe(true);
      expect(trustEntry(trust, home)).toBe(true);
      // Claude uses inline settings; its help hook carries the selected home's path.
      const creates = calls.filter((argv) => argv.includes("new-session"));
      expect(creates).toHaveLength(values.length);
      for (const argv of creates) {
        const index = argv.indexOf("--settings");
        expect(index).toBeGreaterThan(-1);
        const settings = JSON.parse(argv[index + 1]);
        const commands = settings.hooks.SessionStart.flatMap((entry: { hooks: { command: string }[] }) =>
          entry.hooks.map((hook) => hook.command));
        expect(commands).toContain(path.join(configDir, "bin", "agent-director") + " help");
      }
      expect(fs.readdirSync(decoy)).toEqual([]);
      expect(fs.existsSync(homeStore(inherited))).toBe(false);
      expect(fs.existsSync(homeStore(home))).toBe(false);

      using missing = await openClient(path.join(decoy, "missing.db"), { home, tmuxCommand, createIfMissing: false });
      const before = fakeTmuxCalls(log);
      expect(await rejection(spawnClaude(missing, { cwd: home, notes: "--create-if-missing=true" }))).toBeInstanceOf(ErrStoreOpen);
      expect(fakeTmuxCalls(log)).toEqual(before);
      expect(fs.readdirSync(decoy)).toEqual([]);
    });
  });
}, 30_000);

// The existing argv recorder forwards this one call to the real CLI; its
// lossless observation distinguishes binary size validation from local guards.
test("Notes oversized text reaches the binary and returns the safe typed size error", async () => {
  await withTempHome(async (home) => {
    const cli = process.env.CLI_PATH;
    expect(cli).toBeTruthy();
    const argvFile = path.join(home, "notes-argv");
    const marker = "PRIVATE-NOTES-size-oxn";
    const notes = marker + "x".repeat(1025 - marker.length);
    const recorder = path.resolve(import.meta.dir, "../fixtures/epic-a/argv-recorder.sh");
    await withProcessEnv({ ARGV_NUL_FILE: argvFile, ARGV_FORWARD_CLI: cli }, async () => {
      using client = await openClient(homeStore(home), { _cliPath: recorder });
      const error = await rejection(spawnClaude(client, { cwd: home, notes }));
      expect(error).toBeInstanceOf(ErrInvalidNotes);
      const err = error as ErrInvalidNotes;
      expect([err.verb, err.errName, err.errDetails]).toEqual(["spawn", "ErrInvalidNotes", { rule: "too_long", limit_bytes: 1024 }]);
      expect(err.errDescription).toBe("rule too_long (limit 1024 bytes)");
      expect(err.message).not.toContain(marker);
      const argv = fs.readFileSync(argvFile, "utf8").split("\0").slice(0, -1);
      expect(argv).toContain("spawn");
      expect(argv.filter((arg) => arg.startsWith("--notes="))).toEqual([`--notes=${notes}`]);
    });
  });
}, 10_000);

const operatorRules = {
  version: 1,
  rules: [{ id: "PRIVATE_RULE_ID", decision: "allow", reason: "PRIVATE_REASON",
    match: { prefix: ["tail"] }, tests: { match: ["tail x"], noMatch: ["head x"] } }],
};

test.each([false, true])("spawn: configured Guard give a sanitized typed refusal (reuse=%s)", async (reuse) => {
  await withTempHome(async (home) => {
    configureDroidRules(home, operatorRules);
    fs.writeFileSync(path.join(home, "guard-fixture", "secret-paths.txt"), "# comment\n\nPRIVATE_GUARD_ENTRY\n");
    const store = homeStore(home);
    const id = `droid-rules-${crypto.randomUUID().slice(0, 8)}`;
    runHelper("seed-spawn", { store, id, agent: "droid", state: "ended", "create-store": true, socket: privateTmuxSocket(home) });
    using client = await openClient(store);
    const before = await client.get({ instance_id: id });
    const log = path.join(home, "fake-tmux.log");
    await withProcessEnv({ FAKE_TMUX_LOG: log }, async () => {
      const params = { agent: "droid", cwd: home, agent_args: ["--model", "model"],
        ...(reuse ? { instance_id: id, reuse_finished: true } : {}) };
      const err = await rejection(client.spawn(params)) as AgentDirectorError;
      expect(err).toBeInstanceOf(ErrLaunchGuardRefused);
      expect(err.errName).toBe("ErrLaunchGuardRefused");
      expect(err.errDescription).toBe("Droid launch Guard refused: line 3: the entry is not an absolute or ~/ path; an operator must fix the Path List File named by [launch] droid_secret_paths_file or the Guard installation and environment (see docs/experimental.md#droid-secret-paths); no row, session, trust entry or launch file was written and nothing was launched");
      for (const secret of ["PRIVATE_GUARD_ENTRY"]) expect(err.message).not.toContain(secret);
      expect(await client.get({ instance_id: id })).toEqual(before);
      expect((await client.list({})).spawns.map((row) => row.instance_id)).toEqual([id]);
      expect(newSessionCount(log)).toBe(0);
      expect(fs.existsSync(path.join(path.dirname(store), "launch"))).toBe(false);

    });
  });
}, 20_000);

test.each([false, true])("spawn: configured rules give a sanitized typed refusal (reuse=%s)", async (reuse) => {
  await withTempHome(async (home) => {
    const rules = configureDroidRules(home, { ...operatorRules, rules: [{ ...operatorRules.rules[0], decision: "deny" }] });
    const store = homeStore(home);
    const id = `droid-rules-${crypto.randomUUID().slice(0, 8)}`;
    runHelper("seed-spawn", { store, id, agent: "droid", state: "ended", "create-store": true, socket: privateTmuxSocket(home) });
    using client = await openClient(store);
    const before = await client.get({ instance_id: id });
    const log = path.join(home, "fake-tmux.log");
    await withProcessEnv({ FAKE_TMUX_LOG: log }, async () => {
      const params = { agent: "droid", cwd: home, agent_args: ["--model", "model"],
        ...(reuse ? { instance_id: id, reuse_finished: true } : {}) };
      const err = await rejection(client.spawn(params)) as AgentDirectorError;
      expect(err).toBeInstanceOf(ErrPermissionRulesRefused);
      expect(err.errName).toBe("ErrPermissionRulesRefused");
      expect(err.errDescription).toBe("Droid Rule Set refused: rules[0] has a decision other than allow, ask or block; an operator must fix the Rule Set File [launch] droid_rules_path names, or the droid program (see docs/experimental.md#droid-rules); no row, session, trust entry or launch file was written and nothing was launched");
      for (const secret of ["PRIVATE_RULE_ID", "PRIVATE_REASON", "tail x", "head x"]) expect(err.message).not.toContain(secret);
      expect(await client.get({ instance_id: id })).toEqual(before);
      expect((await client.list({})).spawns.map((row) => row.instance_id)).toEqual([id]);
      expect(newSessionCount(log)).toBe(0);
      expect(fs.existsSync(path.join(path.dirname(store), "launch"))).toBe(false);

      // PM-1: TS uses a new CLI invocation for each call. The current client
      // observes both a file edit and a later configured-path edit.
      if (!reuse) {
        fs.writeFileSync(rules, "{}");
        const changed = await rejection(client.spawn(params)) as AgentDirectorError;
        expect(changed).toBeInstanceOf(ErrPermissionRulesRefused);
        expect(changed.errDescription).toContain("the file is not a rules object:");
        fs.writeFileSync(path.join(path.dirname(store), "config.toml"), `[experimental]\ndroid = true\n[launch]\ndroid_rules_path = ${JSON.stringify(path.join(home, "absent.json"))}\ndroid_secret_paths_file = ${JSON.stringify(path.join(home, "guard-fixture", "secret-paths.txt"))}\n`);
        const moved = await rejection(client.spawn(params)) as AgentDirectorError;
        expect(moved).toBeInstanceOf(ErrPermissionRulesRefused);
        expect(moved.errDescription).toContain("the file is not a readable regular file of at most 1 MiB");
      }
    });
  });
}, 20_000);

type DroidCase = PaneOnlyRefusal & { name: string; params: Partial<SpawnParams>; call?: Partial<SpawnParams> };

const droidCallerCases: DroidCase[] = [
  ...(["allow", "deny", "ask"] as const).map((key) => ({ name: key, params: { [key]: ["Bash"] }, error: ErrPermissionsUnsupported })),
  ...[
    ["settings", ["--settings", "/caller/settings.json"]],
    ["resume shorthand", ["-r", "PRIVATE_SESSION"]],
    ["other flag", ["--auto", "PRIVATE_LEVEL"]],
    ["joined model", ["--model=model"]],
    ["duplicate model", ["--model", "model", "--model", "other"]],
    ["missing model value", ["--model"]],
    ["empty model value", ["--model", ""]],
    ["option-like model", ["--model", "-PRIVATE_MODEL"]],
    ["custom model", ["--model", "custom:PRIVATE_MODEL"]],
    ["positional", ["prompt"]],
  ].map(([name, args]) => ({ name: name as string, params: { agent_args: args as string[] }, error: ErrSpawnDeniedFlag })),
  // Independent SR-4 inventory; LD_PRIVATE_SENTINEL is deliberately not a standard loader key.
  ...[
    "FACTORY_RUNTIME_SETTINGS_PATH", "FACTORY_RUNTIME_SETTINGS_SOURCE",
    "FACTORY_RUNTIME_SETTINGS_SHA256", "FACTORY_RUNTIME_SETTINGS_ORIGIN",
    "FACTORY_ORG_MANAGED_SETTINGS_LOCAL_PATH", "FACTORY_ORG_MANAGED_SETTINGS_URL",
    "PATH", "LD_PRIVATE_SENTINEL",
  ].flatMap((key) => ["", "PRIVATE_ENV_VALUE"].map((value) => ({
    name: `${key}/${value === "" ? "empty" : "sentinel"}`,
    params: { extra_env: { [key]: value } }, error: ErrReservedEnvKey,
    description: key.startsWith("LD_") ?
      "agent droid refuses extra_env keys starting with LD_; remove that entry from extra_env" :
      `agent droid refuses extra_env key ${key}; remove that key from extra_env`,
  }))),
];

/** Each refusal leaves the whole prior row, trust files and Template untouched. */
async function checkRefusals(home: string, client: Client, params: SpawnParams, want: PaneOnlyRefusal, alsoSave = false) {
  const store = homeStore(home);
  const dir = path.dirname(store);
  const id = `droid-refused-${crypto.randomUUID().slice(0, 8)}`;
  runHelper("seed-spawn", { store, id, agent: "droid", state: "ended", notes: "previous launch",
    "create-store": true, socket: privateTmuxSocket(home) });
  const before = await client.get({ instance_id: id });
  const trust = path.join(home, ".claude.json");
  fs.writeFileSync(trust, CLAUDE_JSON);
  const templates = path.join(dir, "templates");
  const snapshot = () => fs.existsSync(templates) ? fs.readdirSync(templates).sort().map((file) =>
    [file, fs.readFileSync(path.join(templates, file), "utf8")]) : [];
  const saved = snapshot();
  const log = path.join(home, "fake-tmux.log");
  await withProcessEnv({ FAKE_TMUX_LOG: log }, async () => {
    for (const mode of ["spawn", "reuse", "make-template"] as const) {
      if (mode === "make-template" && !alsoSave) continue;
      const call = mode === "make-template" ? client.makeTemplate({ ...params, name: "refused" }) :
        client.spawn({ ...params, ...(mode === "reuse" ? { instance_id: id, reuse_finished: true } : {}) });
      expectPaneOnlyRefusal(await rejection(call), mode, want);
      expect(await client.get({ instance_id: id }), mode).toEqual(before);
      expect((await client.list({})).spawns.map((row) => row.instance_id), mode).toEqual([id]);
      expect(newSessionCount(log), mode).toBe(0);
      expect(fs.existsSync(path.join(dir, "launch")), mode).toBe(false);
      expect(fs.readFileSync(trust, "utf8"), mode).toBe(CLAUDE_JSON);
      expect(fs.existsSync(path.join(home, ".factory")), mode).toBe(false);
      expect(snapshot(), mode).toEqual(saved);
    }
  });
}

test.each(droidCallerCases)("spawn, reuse and make-template: operator rules cannot enable caller $name", async (row) => {
  await withTempHome(async (home) => {
    configureDroidRules(home, operatorRules);
    using client = await openClient(homeStore(home));
    await checkRefusals(home, client, { agent: "droid", cwd: home, agent_args: ["--model", "model"], ...row.params }, row, true);
  });
}, 20_000);

for (const source of ["call alone", "call matching Template"] as const) {
  test.each(["--reasoning-effort", "--autonomy-level"])(`spawn and reuse: ${source} cannot set %s`, async (flag) => {
    await withTempHome(async (home) => {
      configureDroidRules(home);
      using client = await openClient(homeStore(home));
      const agent_args = ["--model", "claude-opus-5-5", flag, "high"];
      const template = source === "call alone" ? undefined : "same";
      if (template) await client.makeTemplate({ name: template, agent: "droid", agent_args });
      await checkRefusals(home, client, { cwd: home, agent: "droid", template, agent_args }, { error: ErrSpawnDeniedFlag });
    });
  }, 20_000);
}

const editedTemplates: DroidCase[] = [
  ...droidCallerCases.filter(({ error, name }) => error !== ErrPermissionsUnsupported || name === "ask"),
  { name: "rule field", params: {}, error: ErrTemplateMalformed },
  ...badSettingTemplates.map(({ agent, args, ...want }) => ({
    ...want, params: { agent, agent_args: ["--model", agent === "opencode" ? "openrouter/PRIVATE_MODEL" : "claude-opus-5-5", ...args] },
  })),
  { name: "bad form survives model override", params: { agent_args: ["--reasoning-effort=high"] },
    call: { agent_args: ["--model", "claude-opus-5-5"] }, error: ErrSpawnDeniedFlag },
  { name: "bad value survives model override", params: { agent_args: ["--autonomy-level", "PRIVATE_LEVEL"] },
    call: { agent_args: ["--model", "claude-opus-5-5"] }, ...settingRefusal("autonomy_level", "unknown_value") },
  { name: "listed incompatible model", params: { agent_args: ["--model", "glm-5.3", "--reasoning-effort", "medium"] },
    ...settingRefusal("effort", "not_accepted_by_model") },
  { name: "unlisted model", params: { agent_args: ["--model", "PRIVATE_MODEL", "--reasoning-effort", "high"] },
    ...settingRefusal("effort", "acceptance_unknown") },
  { name: "Codex effort inherited by Droid", params: { agent: "codex", agent_args: ["--reasoning-effort", "high"] },
    call: { agent: "droid" }, error: ErrAgentArgsMismatch },
  { name: "Droid settings inherited by OpenCode", params: { agent_args: ["--autonomy-level", "off"] },
    call: { agent: "opencode" }, error: ErrAgentArgsMismatch },
  { name: "agentless settings", params: { agent: "", agent_args: ["--reasoning-effort", "high"] },
    call: { agent: "droid", agent_args: ["--model", "claude-opus-5-5"] }, error: ErrTemplateAgentMissing },
];

test.each(editedTemplates)("spawn and reuse: hand-edited Template refuses $name", async (row) => {
  await withTempHome(async (home) => {
    configureDroidRules(home, operatorRules);
    using client = await openClient(homeStore(home));
    const { params } = row;
    // Start with the real encoder's output, then introduce only the fault under test.
    const generic = "LD_PRIVATE_SENTINEL" in (params.extra_env ?? {});
    const agent = generic ? "" : params.agent ?? "droid";
    const template = "caller";
    const saved = await client.makeTemplate({ name: template, agent,
      ...(agent && !params.agent_args ? { agent_args: ["--model", "model"] } : {}) });
    let body = fs.readFileSync(saved.path, "utf8") + "\n# PRIVATE_TEMPLATE\n";
    if (params.agent_args) body += `agent_args = ${JSON.stringify(params.agent_args)}\n`;
    else if (params.ask) body += '\n[permissions]\nask = ["Bash"]\n';
    else if (params.extra_env) {
      const [[key, value]] = Object.entries(params.extra_env);
      body += `\n[extra_env]\n${key} = ${JSON.stringify(value)}\n`;
    } else body = 'droid_rules_path = "/caller/rules.json"\n' + body;
    runHelper("seed-template", { "templates-dir": path.dirname(saved.path), name: template, body });
    const call = generic ? { agent: "droid", agent_args: ["--model", "model"] } : row.call;
    await checkRefusals(home, client, { cwd: home, template, ...call }, row);
  });
}, 20_000);

const deferredModels: (PaneOnlyRefusal & { name: string; model: string; override?: string; autonomyLevel?: string })[] = [
  { name: "no model", model: "", error: ErrModelMissing },
  { name: "incompatible model", model: "glm-5.3", ...settingRefusal("effort", "not_accepted_by_model") },
  { name: "unlisted model", model: "PRIVATE_MODEL", ...settingRefusal("effort", "acceptance_unknown") },
  { name: "incompatible call model", model: "claude-opus-5-5", autonomyLevel: "high", override: "glm-5.3",
    ...settingRefusal("effort", "not_accepted_by_model") },
  { name: "unlisted call model", model: "claude-opus-5-5", override: "PRIVATE_MODEL", ...settingRefusal("effort", "acceptance_unknown") },
];

test.each(deferredModels)("make-template saves effort with $name, spawn and reuse decide acceptance", async (row) => {
  await withTempHome(async (home) => {
    configureDroidRules(home);
    using client = await openClient(homeStore(home));
    const template = "deferred";
    const args = ["--reasoning-effort", "medium", ...(row.model ? ["--model", row.model] : [])];
    if (row.autonomyLevel) args.push("--autonomy-level", row.autonomyLevel);
    const saved = await client.makeTemplate({ name: template, agent: "droid", agent_args: args });
    expect(Bun.TOML.parse(fs.readFileSync(saved.path, "utf8"))).toMatchObject({ agent: "droid", agent_args: args });
    await checkRefusals(home, client, { cwd: home, template,
      ...(row.override ? { agent_args: ["--model", row.override] } : {}) }, row);
  });
}, 20_000);

/** fake-tmux invocations in logPath whose argv includes new-session. */
const newSessionCount = (logPath: string) => fakeTmuxCalls(logPath).filter((argv) => argv.includes("new-session")).length;

test.each([
  ["ok", false],
  ["skipped", true],
] as const)("spawn: happy path — creates instance with valid cwd, pre_trust %s", async (want, noPreTrust) => {
  await withTempHome(async (homeDir) => {
    const claudeJson = path.join(homeDir, ".claude.json");
    fs.writeFileSync(claudeJson, CLAUDE_JSON);
    seedOuterParent(homeStore(homeDir));
    using client = await openClient(homeStore(homeDir));
    const result = await spawnClaude(client, { cwd: homeDir, ...(noPreTrust ? { no_pre_trust: true } : {}) });
    expect(result.instance_id.length).toBeGreaterThan(0);
    expect(result.pre_trust).toBe(want);
    expect(result).not.toHaveProperty("dropped_args");
    expect((await client.get({ instance_id: result.instance_id })).agent).toBe("claude");
    if (noPreTrust) expect(fs.readFileSync(claudeJson, "utf8")).toBe(CLAUDE_JSON);
    // The entry is keyed by the canonical cwd (the spawn resolves symlinks).
    else expect(trustEntry(claudeJson, fs.realpathSync(homeDir))).toBe(true);
  });
}, 10_000);

test("spawn: error — empty cwd → ErrCwdMissing", async () => {
  await withTempHome(async (homeDir) => {
    using client = await openClient(homeStore(homeDir));
    await expect(spawnClaude(client, { cwd: "" })).rejects.toBeInstanceOf(ErrCwdMissing);
  });
}, 10_000);

// SR-1.1: a spawn names its agent (case-sensitive); the refusal leaves no row.
test.each([
  ["absent", {}, ErrAgentMissing],
  ["empty, which counts as absent", { agent: "" }, ErrAgentMissing],
  ["Claude, wrong case", { agent: "Claude" }, ErrAgentInvalid],
] as const)("spawn: error — agent %s → %p, no row", async (_label, params, want) => {
  await withTempHome(async (homeDir) => {
    seedOuterParent(homeStore(homeDir));
    using client = await openClient(homeStore(homeDir));
    const before = (await client.list({})).spawns.length;
    await expect(client.spawn({ cwd: homeDir, ...params })).rejects.toBeInstanceOf(want);
    expect((await client.list({})).spawns.length).toBe(before);
  });
}, 10_000);

// SR-9.1 / AC-SPN-02: the UUID-suffixed prefix cannot collide across runs, and the
// message is checked for any echo of it. The reuse_finished row: the opt-in does not bypass the check (SR-10.1).
test.each([
  ["newline", "\n", false],
  ["tab", "\t", false],
  ["DEL (0x7f)", "\x7f", false],
  ["newline with reuse_finished", "\n", true],
] as const)("spawn: error — id containing %s → ErrInvalidFlags, no row, no session", async (_label, ctl, reuse) => {
  await withTempHome(async (homeDir) => {
    const storePath = homeStore(homeDir);
    const logPath = path.join(homeDir, "fake-tmux.log");
    const prefix = `ctl-id-${crypto.randomUUID().slice(0, 8)}`;
    seedOuterParent(storePath);
    using client = await openClient(storePath);
    await withProcessEnv({ FAKE_TMUX_LOG: logPath }, async () => {
      const before = (await client.list({})).spawns.length;
      const err = await rejection(
        spawnClaude(client, { cwd: homeDir, instance_id: `${prefix}${ctl}x`, ...(reuse ? { reuse_finished: true } : {}) })
      );
      expect(err).toBeInstanceOf(ErrInvalidFlags);
      expect((err as AgentDirectorError).message).toContain("the instance id contains a control character");
      expect((err as AgentDirectorError).message).not.toContain(prefix);
      const after = (await client.list({})).spawns;
      expect(after.length).toBe(before);
      expect(after.some((r) => r.instance_id.startsWith(prefix))).toBe(false);
      expect(newSessionCount(logPath)).toBe(0);

      // Control: a clean id in the same wiring records new-session (the log is routed).
      expect((await spawnClaude(client, { cwd: homeDir, instance_id: `${prefix}-ok` })).instance_id).toBe(`${prefix}-ok`);
      expect(newSessionCount(logPath)).toBe(1);
    });
  });
}, 20_000);

// SR-1.4, SR-4.5, SR-9.2: each Agent Default, false and wait_turn included, reaches the coverage
// check, which refuses it for codex (busy send covers only claude), fresh or reused.
test.each([
  ["fresh", false],
  ["reusing an ended row", true],
] as const)("spawn: error — Agent Defaults for codex, %s → ErrCantSend agent_not_covered", async (_label, reuse) => {
  await withTempHome(async (homeDir) => {
    const storePath = homeStore(homeDir);
    const id = `defaults-${crypto.randomUUID().slice(0, 8)}`;
    seedOuterParent(storePath);
    if (reuse) runHelper("seed-spawn", { store: storePath, id, state: "ended", agent: "codex", "create-store": true, socket: privateTmuxSocket(homeDir) });
    using client = await openClient(storePath);
    const err = await rejection(client.spawn({ agent: "codex", cwd: homeDir, instance_id: id, reuse_finished: reuse,
      send_mode: "wait_turn", confirmed_delivery: false, confirm_from_transcripts: false }));
    expectAgentNotCovered(err, "send_mode, confirmed_delivery, confirm_from_transcripts");
  });
}, 10_000);

// SR-10.1: reuse_finished has no effect without an explicit id; the spawn mints one.
test("spawn: reuse_finished without instance_id → fresh spawn with a minted id", async () => {
  await withTempHome(async (homeDir) => {
    seedOuterParent(homeStore(homeDir));
    using client = await openClient(homeStore(homeDir));
    const result = await spawnClaude(client, { cwd: homeDir, reuse_finished: true });
    expect((await client.get({ instance_id: result.instance_id })).state).toBe("pending");
  });
}, 10_000);

// SR-10.2: with the opt-in an ended row whose session is gone is reused: one new session, row pending.
test("spawn: reuse_finished over an ended row → reused, get shows pending", async () => {
  await withTempHome(async (homeDir) => {
    const storePath = homeStore(homeDir);
    const logPath = path.join(homeDir, "fake-tmux.log");
    const id = `reuse-ended-${crypto.randomUUID().slice(0, 8)}`;
    seedOuterParent(storePath);
    runHelper("seed-spawn", { store: storePath, id, state: "ended", "create-store": true, socket: privateTmuxSocket(homeDir) });
    using client = await openClient(storePath);
    await withProcessEnv({ FAKE_TMUX_LOG: logPath }, async () => {
      expect((await spawnClaude(client, { cwd: homeDir, instance_id: id, reuse_finished: true })).instance_id).toBe(id);
      expect((await client.get({ instance_id: id })).state).toBe("pending");
      expect(newSessionCount(logPath)).toBe(1);
    });
  });
}, 10_000);

// The reused row takes the new spawn's agent, not the ended row's (get shows it).
test("spawn: reuse_finished over an ended codex row, spawned as claude → the row now runs claude", async () => {
  await withTempHome(async (homeDir) => {
    const storePath = homeStore(homeDir);
    const id = `reuse-agent-${crypto.randomUUID().slice(0, 8)}`;
    seedOuterParent(storePath);
    runHelper("seed-spawn", { store: storePath, id, state: "ended", agent: "codex", "create-store": true, socket: privateTmuxSocket(homeDir) });
    using client = await openClient(storePath);
    expect((await client.get({ instance_id: id })).agent).toBe("codex");
    const result = await spawnClaude(client, { cwd: homeDir, instance_id: id, reuse_finished: true, agent_args: ["--resume", "S1"] });
    expect(result.dropped_args).toEqual(["--resume", "S1"]);
    expect(await client.get({ instance_id: id })).toMatchObject({ state: "pending", agent: "claude", agent_args: [], session_id: "", prior_sessions: [] });
  });
}, 10_000);

// AC-REUSE-13: without the opt-in an ended row still collides; the row is unchanged and no session is created.
test.each([
  ["absent", {}],
  ["false", { reuse_finished: false }],
] as const)("spawn: error — ended row, reuse_finished %s → ErrInstanceIdCollision", async (_label, extra) => {
  await withTempHome(async (homeDir) => {
    const storePath = homeStore(homeDir);
    const logPath = path.join(homeDir, "fake-tmux.log");
    const id = `reuse-ended-${crypto.randomUUID().slice(0, 8)}`;
    seedOuterParent(storePath);
    runHelper("seed-spawn", { store: storePath, id, state: "ended", "create-store": true });
    using client = await openClient(storePath);
    await withProcessEnv({ FAKE_TMUX_LOG: logPath }, async () => {
      const before = await client.get({ instance_id: id });
      expect(before.state).toBe("ended");
      await expect(spawnClaude(client, { cwd: homeDir, instance_id: id, ...extra })).rejects.toBeInstanceOf(ErrInstanceIdCollision);
      expect(await client.get({ instance_id: id })).toEqual(before);
      expect(newSessionCount(logPath)).toBe(0);

      // Control: a fresh id in the same wiring records new-session.
      await spawnClaude(client, { cwd: homeDir, instance_id: `${id}-ok` });
      expect(newSessionCount(logPath)).toBe(1);
    });
  });
}, 20_000);

test.each([
  ["same agent short", "claude", ["-rS1"], "-r"],
  ["switch print", "codex", ["-pc"], "-p"],
  ["switch value owned long", "codex", ["--append-system-prompt", "--resume", "S1"], "--resume"],
] as const)("spawn: typed argument refusal — %s", async (_label, agent, args, bare) => {
  await withTempHome(async (homeDir) => {
    const storePath = homeStore(homeDir);
    const id = `reuse-policy-${crypto.randomUUID().slice(0, 8)}`;
    const logPath = path.join(homeDir, "fake-tmux.log");
    seedOuterParent(storePath);
    runHelper("seed-spawn", { store: storePath, id, state: "ended", agent, "create-store": true, socket: privateTmuxSocket(homeDir) });
    using client = await openClient(storePath);
    await withProcessEnv({ FAKE_TMUX_LOG: logPath }, async () => {
      const before = await client.get({ instance_id: id });
      const err = await rejection(spawnClaude(client, { cwd: homeDir, instance_id: id, reuse_finished: true, agent_args: [...args] }));
      expect(err).toBeInstanceOf(ErrSpawnDeniedFlag);
      expect((err as AgentDirectorError).message).toBe(`ErrSpawnDeniedFlag: ${bare}`);
      expect((err as AgentDirectorError).message).not.toContain("-rS1");
      expect(await client.get({ instance_id: id })).toEqual(before);
      expect(newSessionCount(logPath)).toBe(0);
    });
  });
}, 10_000);
