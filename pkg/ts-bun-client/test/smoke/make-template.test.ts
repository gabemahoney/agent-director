/**
 * Smoke test — make-template verb
 *
 * Happy path: a safe name writes <name>.toml under the CLI's HOME (the temp
 * HOME); the name is run-unique so ErrTemplateExists never fires.
 * The agent is written to the file (SR-1.1); agent_args without an agent → ErrTemplateAgentMissing.
 * Agent Defaults: an agent-less template stores them as given; with agent
 * codex → ErrCantSend agent_not_covered (SR-1.4, SR-9.2).
 * Error path: a name with "/" → ErrTemplateNameUnsafe.
 */

import { test, expect } from "bun:test";
import * as fs from "fs";
import * as path from "path";
import { withTempHome } from "../internal/tempHome.js";
import {
  badSettingTemplates, configureDroidRules, expectPaneOnlyRefusal, fakeTmuxCalls, homeStore, openClient,
  makeTemplateClaude, privateTmuxSocket, rejection, expectAgentNotCovered, runHelper, seedOuterParent, withProcessEnv,
} from "../internal/helper.js";
import { ErrExperimentalAgentDisabled, ErrTemplateNameUnsafe, ErrTemplateAgentMissing } from "../../src/index.js";

test.each([
  ...badSettingTemplates,
  { name: "disabled before form", disabled: true, agent: "droid", args: ["--reasoning-effort"], error: ErrExperimentalAgentDisabled },
  { name: "disabled before value", disabled: true, agent: "droid", args: ["--autonomy-level", "PRIVATE_LEVEL"], error: ErrExperimentalAgentDisabled },
])("make-template: $name neither creates nor overwrites a Template", async (row) => {
  await withTempHome(async (home) => {
    if (!("disabled" in row)) configureDroidRules(home);
    using client = await openClient(homeStore(home));
    const name = "refused";
    const file = path.join(path.dirname(homeStore(home)), "templates", name + ".toml");
    const params = { name, agent: row.agent, agent_args: [...row.args] };
    expectPaneOnlyRefusal(await rejection(client.makeTemplate(params)), "make-template", row);
    expect(fs.existsSync(file)).toBe(false);

    await client.makeTemplate({ name, cwd: home });
    const before = fs.readFileSync(file, "utf8");
    expectPaneOnlyRefusal(await rejection(client.makeTemplate({ ...params, overwrite: true })), "make-template", row);
    expect(fs.readFileSync(file, "utf8")).toBe(before);
    expect(fs.readdirSync(path.dirname(file))).toEqual([name + ".toml"]);
  });
}, 10_000);

// Representative Client → CLI → overlay cases. The Go API suite owns the full value matrix.
const launches: {
  name: string; args: string[]; call?: string[]; reuse?: boolean; templateAgent?: string; model: string;
  settings: { reasoningEffort?: string; sessionDefaultSettings?: { autonomyLevel: string } };
}[] = [
  { name: "no settings", args: ["--model", "opaque"], model: "opaque", settings: {} },
  { name: "Codex effort discarded on agent and argument override", templateAgent: "codex",
    args: ["--reasoning-effort", "high"], call: ["--model", "opaque"], model: "opaque", settings: {} },
  { name: "autonomy alone with an opaque model", args: ["--autonomy-level", "off", "--model", "opaque"],
    model: "opaque", settings: { sessionDefaultSettings: { autonomyLevel: "off" } } },
  { name: "effort inherited with empty call args", args: ["--model", "claude-opus-5-5", "--reasoning-effort", "max"],
    call: [], model: "claude-opus-5-5", settings: { reasoningEffort: "max" } },
  { name: "effort with a call-supplied model", args: ["--reasoning-effort", "low"],
    call: ["--model", "claude-opus-5-5"], model: "claude-opus-5-5", settings: { reasoningEffort: "low" } },
  { name: "both settings retained on reuse with a model override",
    args: ["--autonomy-level", "high", "--model", "glm-5.3", "--reasoning-effort", "medium"],
    call: ["--model", "claude-opus-5-5"], reuse: true, model: "claude-opus-5-5",
    settings: { reasoningEffort: "medium", sessionDefaultSettings: { autonomyLevel: "high" } } },
];

test.each(launches)("make-template → spawn: $name", async ({ args, call, reuse, templateAgent, model, settings }) => {
  await withTempHome(async (home) => {
    configureDroidRules(home);
    const store = homeStore(home);
    seedOuterParent(store);
    const id = `droid-settings-${crypto.randomUUID().slice(0, 8)}`;
    if (reuse) runHelper("seed-spawn", { store, id, agent: "droid", state: "ended", "create-store": true, socket: privateTmuxSocket(home) });
    using client = await openClient(store);
    const template = "worker";
    const agent = templateAgent ?? "droid";
    const saved = await client.makeTemplate({ name: template, agent, agent_args: args });
    const body = fs.readFileSync(saved.path, "utf8");
    expect(Bun.TOML.parse(body)).toMatchObject({ agent, agent_args: args });
    const log = path.join(home, "fake-tmux.log");
    await withProcessEnv({ FAKE_TMUX_LOG: log, TMUX_TMPDIR: home, TMUX: undefined }, async () => {
      const result = await client.spawn({ template, cwd: home, instance_id: id, reuse_finished: reuse, agent_args: call,
        ...(templateAgent ? { agent: "droid" } : {}) });
      expect(result.instance_id).toBe(id);
      expect((await client.get({ instance_id: id })).agent_args).toEqual(["--model", model]);
    });
    const creates = fakeTmuxCalls(log).filter((argv) => argv.includes("new-session"));
    expect(creates).toHaveLength(1);
    const argv = creates[0];
    const start = argv.indexOf("droid");
    expect(start).toBeGreaterThan(-1);
    const overlay = argv[start + 2];
    expect(argv.slice(start, argv.includes(";") ? argv.indexOf(";") : undefined)).toEqual(["droid", "--settings", overlay]);
    expect(overlay.startsWith(path.join(path.dirname(store), "launch") + path.sep)).toBe(true);
    expect(path.basename(overlay)).toBe("droid-settings.json");
    expect(JSON.parse(fs.readFileSync(overlay, "utf8"))).toEqual({
      model, ...settings, hooks: { hooksDisabled: false, PreToolUse: [{ matcher: "*", hooks: [
        { type: "command", command: expect.stringContaining("'tool-guard' '--' '/invented/private-vault'"), timeout: 60 },
      ] }] },
    });
    expect(fs.readFileSync(saved.path, "utf8")).toBe(body);
    expect(fs.existsSync(path.join(home, ".factory"))).toBe(false);
  });
}, 20_000);

test("make-template: happy path — writes template file under HOME", async () => {
  await withTempHome(async (homeDir) => {
    const name = `smoke-template-${Date.now()}`;
    using client = await openClient(homeStore(homeDir));
    const result = await makeTemplateClaude(client, { name, cwd: "/tmp", agent_args: ["--model", "opus"] });
    expect(result.path.endsWith(`${name}.toml`)).toBe(true);
    expect(result.path.startsWith(homeDir)).toBe(true);
    expect(fs.readFileSync(result.path, "utf8")).toContain('agent = "claude"');
  });
}, 10_000);

// SR-1.4, SR-4.5: a template naming no agent stores each Agent Default with the value given,
// for the spawn that uses it to decide.
test("make-template: happy path — an agent-less template stores the Agent Defaults as given", async () => {
  await withTempHome(async (homeDir) => {
    using client = await openClient(homeStore(homeDir));
    const result = await client.makeTemplate({ name: `smoke-template-defaults-${Date.now()}`, send_mode: "steer_turn",
      confirmed_delivery: false, confirm_from_transcripts: true });
    const toml = fs.readFileSync(result.path, "utf8");
    for (const line of ['send_mode = "steer_turn"', "confirmed_delivery = false", "confirm_from_transcripts = true"]) expect(toml).toContain(line);
  });
}, 10_000);

// SR-9.2: a template naming codex, which busy send doesn't cover, refuses them.
test("make-template: error — Agent Defaults with agent codex → ErrCantSend agent_not_covered", async () => {
  await withTempHome(async (homeDir) => {
    using client = await openClient(homeStore(homeDir));
    const err = await rejection(client.makeTemplate({ agent: "codex", name: `smoke-template-codex-defaults-${Date.now()}`, send_mode: "wait_turn",
      confirmed_delivery: false, confirm_from_transcripts: false }));
    expectAgentNotCovered(err, "send_mode, confirmed_delivery, confirm_from_transcripts");
  });
}, 10_000);

test("make-template: error — agent_args with no agent → ErrTemplateAgentMissing, nothing written", async () => {
  await withTempHome(async (homeDir) => {
    const name = `smoke-template-noagent-${Date.now()}`;
    using client = await openClient(homeStore(homeDir));
    await expect(client.makeTemplate({ name, agent_args: ["--model", "opus"] })).rejects.toBeInstanceOf(ErrTemplateAgentMissing);
    expect(fs.existsSync(path.join(homeDir, ".config", "agent-director", "templates", `${name}.toml`))).toBe(false);
  });
}, 10_000);

test("make-template: error — unsafe name with path separator → ErrTemplateNameUnsafe", async () => {
  await withTempHome(async (homeDir) => {
    using client = await openClient(homeStore(homeDir));
    await expect(makeTemplateClaude(client, { name: "a/b" })).rejects.toBeInstanceOf(ErrTemplateNameUnsafe);
  });
}, 10_000);
