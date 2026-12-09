/**
 * Smoke test — get verb
 *
 * Happy path: a working row's fields (agent included, SR-2.1), with no launch_started_at; a pending
 * row's launch_started_at, RFC3339 UTC at its started_at instant (SR-22.2).
 * tmux_socket (AC-LKP-22): a row seeded with --socket shows that exact path; a
 * row from before the release (--no-launch-identity) has no key. A
 * check_permission row lists its open requests with their delivery facts.
 * Error path: unknown id → ErrSpawnNotFound.
 */

import { test, expect, expectTypeOf } from "bun:test";
import { expectedContext } from "../internal/contextFixture.js";
import * as path from "path";
import { withTempHome } from "../internal/tempHome.js";
import { runHelper, homeStore, openClient, rejection } from "../internal/helper.js";
import { ErrAgentCapabilityUnsupported, ErrCodexTurnErrored, ErrSpawnNotFound } from "../../src/index.js";
import type { GetResult } from "../../src/index.js";

/** RFC3339 UTC as Go encodes a ms-precision time.Time: `Z`, 0-3 fraction digits. */
const RFC3339_UTC_MS = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,3})?Z$/;

/** Seeds one row (seed-spawn flags) in a temp HOME's store and returns get() on it. */
async function seedAndGet(homeDir: string, id: string, flags: Record<string, string | true>): Promise<GetResult> {
  runHelper("seed-spawn", { store: homeStore(homeDir), id, "create-store": true, ...flags });
  using client = await openClient(homeStore(homeDir));
  return await client.get({ instance_id: id });
}

test("get: happy path — returns full spawn row fields", async () => {
  await withTempHome(async (homeDir) => {
    const result = await seedAndGet(homeDir, "smoke-get-id", { state: "working", "writer-pid": String(process.pid) });
    expect(result).toMatchObject({ instance_id: "smoke-get-id", state: "working" });
    for (const field of ["cwd", "tmux_session_name", "relay_mode", "started_at", "last_seen_at"] as const) {
      expect(typeof result[field]).toBe("string");
    }
    expect(result.launch_started_at).toBeUndefined();
    expect(result.agent).toBe("claude");
    expectTypeOf(result.notes).toEqualTypeOf<string | null>();
    const notes: string | null = result.notes;
    expect(notes).toBe("");
    // b.g82: transcript fields must be readable from the typed get result.
    const transcriptStatus: "present" | "never_written" | "rotated" | "no_session" = result.transcript_status;
    expect(transcriptStatus).toBe("no_session");
    expect(result.prior_sessions).toEqual([]);
    for (const prior of result.prior_sessions) {
      const fields: string[] = [prior.session_id, prior.jsonl_path, prior.recorded_at];
      expect(fields.every((value) => typeof value === "string")).toBe(true);
    }
    // b.cqr: unsupported agents carry explicit null through the CLI envelope.
    expect(result.last_turn_errored).toBeNull();
    // Busy send covers claude (SR-9.1): get shows its out-of-the-box Agent Defaults, an empty inbox and
    // the capability table, never the core's own columns (SR-5.6).
    expect(result.busy_send).toBe("covered");
    expect(result.agent_defaults).toEqual({ send_mode: "wait_turn", confirmed_delivery: false, confirm_from_transcripts: false });
    expect(result.delivery).toEqual({ held_count: 0, held_bytes: 0, first_wait: null, handover_count: 0, startup_wait: null, force: null,
      awaiting_turn_start: 0 });
    expect(result.delivery_capabilities).toEqual({ modes: [
        { send_mode: "wait_turn", message_bytes: 8000, prompt_bytes: 9600, text_kind: "utf8_tab_lf" },
        { send_mode: "steer_turn", message_bytes: 8000, prompt_bytes: 9600, text_kind: "utf8_tab_lf" },
      ], held_count: 1000, held_bytes: 8000000,
      force: { admission: "prompt_sighting", limits: ["duplicate_text", "unrecoverable_escaping", "user_hook_after_sighting"],
        states: [
          { state: "idle", outcome: "handed_over", reason: "admitted" },
          { state: "tool_running", outcome: "pending", reason: "turn_running" },
          { state: "between_tools", outcome: "pending", reason: "turn_running" },
          { state: "permission_dialog", outcome: "pending", reason: "dialog" },
          { state: "plan_dialog", outcome: "pending", reason: "dialog" },
          { state: "compacting", outcome: "pending", reason: "compaction" },
          { state: "not_started", outcome: "refused", reason: "agent_starting" },
          { state: "ended", outcome: "refused", reason: "launch_ended" },
        ] },
      confirm_from_transcripts_capability: "not_needed", confirm_from_transcripts_reason: "hook_sighting_first" });
    for (const key of ["busy_conversation_id", "turn_starts"]) expect(Object.keys(result)).not.toContain(key);
    expect(result.context).toEqual(expectedContext("unknown"));
  });
}, 10_000);

// b.cqr: the real CLI carries the read field and constructs the typed send refusal.
test("get: an errored Codex turn is visible and plain send returns ErrCodexTurnErrored", async () => {
  await withTempHome(async (homeDir) => {
    const store = homeStore(homeDir);
    const id = "smoke-get-codex-id";
    runHelper("seed-spawn", { store, id, state: "waiting", "codex-errored-turn": true,
      "writer-pid": String(process.pid), "create-store": true });
    using client = await openClient(store);
    const result = await client.get({ instance_id: id });
    expect(result).toMatchObject({ agent: "codex", state: "waiting", last_turn_errored: true });
    const err = await rejection(client.sendKeys({ instance_id: id, text: "2" }));
    expect(err).toBeInstanceOf(ErrCodexTurnErrored);
    expect((err as ErrCodexTurnErrored).errName).toBe("ErrCodexTurnErrored");
  });
}, 10_000);

test.each(["droid", "opencode"])("get: %s pane-only contract works with its flag off", async (agent) => {
  await withTempHome(async (homeDir) => {
    const store = homeStore(homeDir);
    const id = `pane-only-${crypto.randomUUID().slice(0, 8)}`;
    runHelper("seed-spawn", { store, id, agent, state: "pending", "create-store": true });
    using client = await openClient(store);
    const result = await client.get({ instance_id: id });
    expect(result).toMatchObject({ agent, state: "pending", integration_mode: "pane_only",
      idle_screen_availability: "unavailable", context: expectedContext("unknown") });
    expect((await client.list({})).spawns[0]).toMatchObject({ agent, integration_mode: "pane_only" });
    const refusal = await client.pause({ instance_id: id }).catch(error => error);
    expect(refusal).toBeInstanceOf(ErrAgentCapabilityUnsupported);
    expect(refusal.errName).toBe("ErrAgentCapabilityUnsupported");
  });
}, 10_000);

test("get: pending row carries launch_started_at at its started_at instant (SR-22.2)", async () => {
  await withTempHome(async (homeDir) => {
    const result = await seedAndGet(homeDir, "smoke-get-pending-id", { state: "pending" });
    expect(result.state).toBe("pending");
    expect(result.launch_started_at).toMatch(RFC3339_UTC_MS);
    expect(Date.parse(result.launch_started_at!)).toBe(Date.parse(result.started_at));
  });
}, 10_000);

test("get: row with a recorded socket shows that exact tmux_socket (AC-LKP-22)", async () => {
  await withTempHome(async (homeDir) => {
    const socket = path.join(homeDir, "tmux-sock", "operator");
    expect((await seedAndGet(homeDir, "smoke-get-socket-id", { state: "ended", socket })).tmux_socket).toBe(socket);
  });
}, 10_000);

test("get: row from before the release has no tmux_socket key (AC-LKP-22)", async () => {
  await withTempHome(async (homeDir) => {
    const result = await seedAndGet(homeDir, "smoke-get-no-socket-id", { state: "ended", "no-launch-identity": true });
    expect(result.instance_id).toBe("smoke-get-no-socket-id");
    expect(Object.keys(result)).not.toContain("tmux_socket");
  });
}, 10_000);

test("get: a check_permission row carries its open requests with their delivery facts (b.146 rule 15)", async () => {
  await withTempHome(async (homeDir) => {
    const store = homeStore(homeDir);
    runHelper("seed-spawn", { store, state: "check_permission", "writer-pid": String(process.pid), id: "smoke-get-cp-id", "relay-mode": "on", "create-store": true });
    const token = runHelper("seed-permission-request", { store, "spawn-id": "smoke-get-cp-id", tool: "Bash" })["request_token"];
    using client = await openClient(store);
    const result = await client.get({ instance_id: "smoke-get-cp-id" });
    expect(result.permission_requests).toHaveLength(1);
    expect(result.permission_requests[0]).toMatchObject({ request_token: token, tool_name: "Bash", decision: null,
      decision_reason: null, delivery: "not_confirmed", hook_alive: null, hook_gone_at: null, attempted_decision: null,
      attempted_at: null, tool_use_id: null });
    expect(Number.isNaN(Date.parse(result.permission_requests[0]!.confirm_by))).toBe(false);
  });
}, 10_000);

test("get: error — unknown id → ErrSpawnNotFound", async () => {
  await withTempHome(async (homeDir) => {
    using client = await openClient(homeStore(homeDir));
    await expect(client.get({ instance_id: "smoke-bogus-id" })).rejects.toBeInstanceOf(ErrSpawnNotFound);
  });
}, 10_000);


test.each(["reviewer", "claude-parent"] as const)("get: captured %s context survives the client transport", async (name) => {
 await withTempHome(async (homeDir) => {
  const store = homeStore(homeDir);
  runHelper("seed-spawn", {store, id:"context-get", state:"ended", "create-store":true, "context-fixture":name, "context-writer-pid":String(process.pid)});
  using client = await openClient(store);
  expect((await client.get({instance_id:"context-get"})).context).toEqual(expectedContext(name));
 });
}, 10_000);
