/**
 * Smoke test — resume verb
 *
 * Happy path: an ended row with a session_id, its JSONL placeholder at
 * ${HOME}/.claude/projects/${slug(cwd)}/${sessionId}.jsonl (Go's
 * spawn.JsonlPath; slug maps every non-[A-Za-z0-9-] rune to '-'), and a socket
 * under the temp HOME, where the fake tmux creates the session.
 * pre_trust (SR-22.6): the temp HOME's .claude.json lacks the cwd's entry; an
 * allowed row reports ok and gains it, a row seeded --no-pre-trust reports
 * skipped and leaves the file byte-identical.
 * Error paths: Agent Defaults for codex → ErrCantSend agent_not_covered
 * (SR-9.2); unknown id → ErrSpawnNotFound.
 */

import { test, expect } from "bun:test";
import * as path from "path";
import * as fs from "fs";
import { withTempHome } from "../internal/tempHome.js";
import {
  fakeTmuxCalls, withProcessEnv, runHelper, privateTmuxSocket, CLAUDE_JSON, trustEntry, seedOuterParent, homeStore, openClient, rejection, expectAgentNotCovered,
} from "../internal/helper.js";
import { ErrSpawnNotFound } from "../../src/index.js";

test.each([
  ["ok", "an allowed row", false],
  ["skipped", "an opted-out row", true],
] as const)("resume: happy path — relaunches an ended spawn, pre_trust %s for %s", async (want, _label, noPreTrust) => {
  await withTempHome(async (homeDir) => {
    const store = homeStore(homeDir);
    const id = `smoke-resume-${crypto.randomUUID().slice(0, 8)}`;
    const cwd = "/tmp";
    const claudeJson = path.join(homeDir, ".claude.json");
    fs.writeFileSync(claudeJson, CLAUDE_JSON);
    seedOuterParent(store);
    runHelper("seed-spawn", {
      store, state: "ended", id, cwd, "session-id": `sess-${id}`, "create-store": true,
      socket: privateTmuxSocket(homeDir), ...(noPreTrust ? { "no-pre-trust": true as const } : {}),
    });
    const jsonlDir = path.join(homeDir, ".claude", "projects", cwd.replace(/[^A-Za-z0-9-]/g, "-"));
    fs.mkdirSync(jsonlDir, { recursive: true });
    fs.writeFileSync(path.join(jsonlDir, `sess-${id}.jsonl`), "{}\n");

    using client = await openClient(store);
    const allow = noPreTrust ? undefined : ["Read(/notes/team space/**)", "", " Read(./雪) "];
    const log = path.join(homeDir, "fake-tmux.log");
    const result = await withProcessEnv({ FAKE_TMUX_LOG: log }, () => client.resume({ instance_id: id, delivery: "busy_send", allow }));
    const creates = fakeTmuxCalls(log).filter((argv) => argv.includes("new-session"));
    expect(creates).toHaveLength(1);
    const settingsIndex = creates[0]!.indexOf("--settings");
    expect(settingsIndex).toBeGreaterThan(-1);
    const settings = JSON.parse(creates[0]![settingsIndex + 1]!);
    expect(settings.permissions?.allow).toEqual(allow);
    expect(result.instance_id).toBe(id);
    expect(result.pre_trust).toBe(want);
    if (noPreTrust) expect(fs.readFileSync(claudeJson, "utf8")).toBe(CLAUDE_JSON);
    else expect(trustEntry(claudeJson, cwd)).toBe(true);
  });
}, 10_000);

// SR-1.4, SR-4.5, SR-9.2: each Agent Default reaches resume's coverage check, which refuses it for
// codex (busy send covers only claude).
test("resume: error — Agent Defaults for codex → ErrCantSend agent_not_covered", async () => {
  await withTempHome(async (homeDir) => {
    const store = homeStore(homeDir);
    const id = `smoke-resume-defaults-${crypto.randomUUID().slice(0, 8)}`;
    runHelper("seed-spawn", { store, state: "ended", id, agent: "codex", "session-id": `sess-${id}`, "create-store": true,
      socket: privateTmuxSocket(homeDir) });
    using client = await openClient(store);
    const err = await rejection(client.resume({ instance_id: id, send_mode: "steer_turn", confirmed_delivery: true, confirm_from_transcripts: false }));
    expectAgentNotCovered(err, "send_mode, confirmed_delivery, confirm_from_transcripts");
  });
}, 10_000);

test("resume: error — unknown id → ErrSpawnNotFound", async () => {
  await withTempHome(async (homeDir) => {
    using client = await openClient(homeStore(homeDir));
    await expect(client.resume({ instance_id: "smoke-bogus-id" })).rejects.toBeInstanceOf(ErrSpawnNotFound);
  });
}, 10_000);
