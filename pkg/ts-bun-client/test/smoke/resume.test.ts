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
import { Database } from "bun:sqlite";
import * as path from "path";
import * as fs from "fs";
import { withTempHome } from "../internal/tempHome.js";
import {
  fakeTmuxCalls, withProcessEnv, runHelper, privateTmuxSocket, CLAUDE_JSON, trustEntry, seedOuterParent, homeStore, openClient, rejection, expectAgentNotCovered,
} from "../internal/helper.js";
import { ErrSpawnNotFound, ErrNoSessionId, ErrJsonlMissing, ErrSessionInUse, ErrResumeFromMismatch, ErrSpawnNotResumable, type AgentDirectorError } from "../../src/index.js";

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

// b.nnp: observe the real client subprocess, persisted selection and launch.
test.each(["adopt", "absent", "empty", "self"] as const)("resume from: %s through the real client", async (selection) => {
  await withTempHome(async (homeDir) => {
    const store = homeStore(homeDir);
    const id = `target-${crypto.randomUUID()}`, source = `source 雪-${crypto.randomUUID()}`;
    const cwd = path.join(homeDir, "workspace");
    fs.mkdirSync(cwd);
    const socket = privateTmuxSocket(homeDir);
    const paths = new Map<string, string>();
    for (const row of [id, source]) {
      runHelper("seed-spawn", { store, id: row, cwd, state: "ended", "session-id": `session-${row}`,
        "create-store": true, socket, "no-pre-trust": true, labels: JSON.stringify({ role: row }), "launch-home": homeDir });
      const transcript = path.join(homeDir, ".claude", "projects", cwd.replace(/[^A-Za-z0-9-]/g, "-"), `session-${row}.jsonl`);
      fs.mkdirSync(path.dirname(transcript), { recursive: true });
      fs.writeFileSync(transcript, "{}\n");
      paths.set(row, transcript);
    }
    const before = resumeFacts(store, source);
    using client = await openClient(store);
    const selected = selection === "adopt" ? source : id;
    // Adoption records the resolved Source path. Ordinary resume preserves
    // this fixture's unset path; a later get can recover the conventional path.
    const recordedPath = selection === "adopt" ? paths.get(source)! : null;
    const resume_from = selection === "adopt" ? source : selection === "self" ? id : selection === "empty" ? "" : undefined;
    const log = path.join(homeDir, "fake-tmux.log");
    const allow = ["Read(./雪 space/**)"];
    const result = await withProcessEnv({ FAKE_TMUX_LOG: log }, () => client.resume({ instance_id: id, resume_from,
      delivery: "busy_send", allow, send_mode: "steer_turn", confirmed_delivery: false, confirm_from_transcripts: true }));
    expect(result).toEqual({ instance_id: id, pre_trust: "skipped" });
    // Read durable facts before get can make its own lifecycle observations.
    expect(resumeFacts(store, source)).toEqual(before);
    const db = new Database(store, { readonly: true });
    try {
      expect(db.query("SELECT state, session_id, jsonl_path, labels FROM spawns WHERE instance_id = ?").get(id)).toEqual({
        state: "pending", session_id: `session-${selected}`, jsonl_path: recordedPath, labels: JSON.stringify({ role: id }),
      });
    } finally { db.close(); }
    const creates = fakeTmuxCalls(log).filter(argv => argv.includes("new-session"));
    expect(creates).toHaveLength(1);
    const argv = creates[0]!;
    expect(resumeSelectors(argv)).toEqual([`session-${selected}`]);
    const settingsAt = argv.indexOf("--settings");
    expect(settingsAt).toBeGreaterThan(-1);
    expect(JSON.parse(argv[settingsAt + 1]!).permissions.allow).toEqual(allow);
    const got = await client.get({ instance_id: id });
    expect(got.session_id).toBe(`session-${selected}`);
    expect(got.jsonl_path).toBe(paths.get(selected)!);
    expect(got.labels).toEqual({ role: id });
    expect(got.busy_send).toBe("covered");
    expect(got.agent_defaults).toEqual({ send_mode: "steer_turn", confirmed_delivery: false, confirm_from_transcripts: true });
  });
}, 10_000);

// E8/E9: exact native subclass/details and unchanged durable facts at the
// subprocess boundary, complementing the lower-layer race tests.
test.each(["holder", "mismatch", "session is not a row", "no source session", "empty source transcript", "source launch not gone", "target failure"] as const)(
  "resume from refusal: %s", async (kind) => {
    await withTempHome(async (homeDir) => {
      const store = homeStore(homeDir), cwd = path.join(homeDir, "workspace");
      fs.mkdirSync(cwd);
      const id = `target-${crypto.randomUUID()}`, source = `source-${crypto.randomUUID()}`, session = crypto.randomUUID();
      const socket = privateTmuxSocket(homeDir);
      runHelper("seed-spawn", { store, id, cwd, state: "ended", socket, "create-store": true, "no-pre-trust": true, "launch-home": homeDir });
      runHelper("seed-spawn", { store, id: source, cwd: kind === "mismatch" ? path.join(cwd, "private-workspace") : cwd,
        state: "ended", socket, "session-id": kind === "no source session" ? "" : session,
        // A Codex Launch records no home, so only Claude Sources take --launch-home.
        ...(kind === "mismatch" ? { agent: "codex" } : { "launch-home": homeDir }),
        ...(kind === "source launch not gone" ? { "writer-pid": String(process.pid) } : {}) });
      let Class = ErrSpawnNotFound;
      let details: Record<string, unknown> | null = { resume_from: source };
      switch (kind) {
        case "holder":
          for (const holder of ["z-holder", "a-holder"]) runHelper("seed-spawn", { store, id: holder, cwd, state: "check_permission", "session-id": session });
          Class = ErrSessionInUse;
          details = { resume_from: source, session_id: session, holder_instance_id: "a-holder", holder_state: "check_permission" };
          break;
        case "mismatch": Class = ErrResumeFromMismatch; details.differs = ["agent", "cwd", "account_folder"]; break;
        case "session is not a row": details.resume_from = session; break;
        case "no source session": Class = ErrNoSessionId; break;
        case "empty source transcript": {
          Class = ErrJsonlMissing; details.cause = "transcript_empty";
          const transcript = path.join(homeDir, ".claude", "projects", cwd.replace(/[^A-Za-z0-9-]/g, "-"), `${session}.jsonl`);
          fs.mkdirSync(path.dirname(transcript), { recursive: true }); fs.writeFileSync(transcript, "");
          break;
        }
        case "source launch not gone": {
          Class = ErrSpawnNotResumable; details.cause = "resume_from_launch_not_gone";
          const transcript = path.join(homeDir, ".claude", "projects", cwd.replace(/[^A-Za-z0-9-]/g, "-"), `${session}.jsonl`);
          fs.mkdirSync(path.dirname(transcript), { recursive: true }); fs.writeFileSync(transcript, "{}\n");
          break;
        }
        case "target failure": details = null; break;
      }
      const before = [resumeFacts(store, id), resumeFacts(store, source)];
      using client = await openClient(store);
      const log = path.join(homeDir, "fake-tmux.log");
      const err = await withProcessEnv({ FAKE_TMUX_LOG: log }, () => rejection(client.resume({
        instance_id: kind === "target failure" ? "absent-target" : id,
        resume_from: kind === "session is not a row" ? session : source, delivery: "typed",
      })));
      expect(err).toBeInstanceOf(Class);
      const error = err as AgentDirectorError;
      expect(error.verb).toBe("resume");
      expect(error.errDetails).toEqual(details);
      if (details) expect(Object.keys(error.errDetails!).sort()).toEqual(Object.keys(details).sort());
      if (kind === "mismatch") expect(JSON.stringify(error)).not.toContain(homeDir);
      expect([resumeFacts(store, id), resumeFacts(store, source)]).toEqual(before);
      expect(fakeTmuxCalls(log).filter(argv => argv.includes("new-session"))).toEqual([]);
    });
  }, 10_000);

// Every session a launch argv asks Claude to resume, in order, in each form
// AD's Claude grammar reads (--resume X, --resume=X, -r X, -rX, -r=X; a
// detached selector before an option is the picker, "", and -r=X keeps its
// "="), so a suffixed id or a second selector fails where finding the first
// --resume would pass (Go: apitest.ResumeSelectors).
function resumeSelectors(argv: string[]): string[] {
  const out: string[] = [];
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i]!;
    if (a.startsWith("--resume=")) out.push(a.slice("--resume=".length));
    else if (a === "--resume" || a === "-r") {
      const next = argv[i + 1];
      if (next !== undefined && !(next.length > 1 && next.startsWith("-"))) { out.push(next); i++; }
      else out.push("");
    } else if (a.startsWith("-r")) out.push(a.slice(2));
  }
  return out;
}

test("resumeSelectors counts every Claude selector form, an attached -rOTHER included", () => {
  expect(resumeSelectors(["claude", "-rOTHER", "--resume", "A", "--settings", "{}", "-r", "B", "--resume=C", "-r=D", "-rOTHER"]))
    .toEqual(["OTHER", "A", "B", "C", "=D", "OTHER"]);
});

// Read only: the shared seed helper remains the sole fixture writer.
function resumeFacts(store: string, id: string): unknown[] {
  const db = new Database(store, { readonly: true });
  try {
    return ["spawns", "session_history", "busy_conversations", "busy_send_launches", "busy_send_messages"].map(table =>
      db.query(`SELECT * FROM ${table} WHERE instance_id = ? ORDER BY rowid`).all(id));
  } finally { db.close(); }
}
