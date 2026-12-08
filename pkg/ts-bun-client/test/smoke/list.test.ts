/**
 * Smoke test — list verb
 *
 * The built CLI returns exact Light Rows, with optional child/pane fields and
 * prompt counts. Full Row details remain covered by smoke/get and smoke/get-many.
 * Error path: a label without "=" → ErrListInvalidLabel.
 */

import { test, expect } from "bun:test";
import { withTempHome } from "../internal/tempHome.js";
import { runHelper, homeStore, openClient } from "../internal/helper.js";
import { ErrListInvalidLabel } from "../../src/index.js";
import { LIST_KEYS } from "../internal/readSurface.js";

test("list: happy path — returns seeded spawns array", async () => {
  await withTempHome(async (homeDir) => {
    const store = homeStore(homeDir);
    runHelper("seed-spawn", { store, state: "working", "writer-pid": String(process.pid), id: "smoke-list-id", "create-store": true });
    runHelper("seed-spawn", { store, state: "pending", agent: "droid", id: "smoke-list-child" });
    runHelper("seed-parent-child", { store, "parent-id": "smoke-list-id", "child-id": "smoke-list-child" });
    using client = await openClient(store);
    const result = await client.list({});
    expect(Object.keys(result)).toEqual(["spawns"]);
    expect(result.spawns.map((r) => r.instance_id).sort()).toEqual(["smoke-list-child", "smoke-list-id"]);
    for (const id of ["smoke-list-id", "smoke-list-child"]) {
      const row = result.spawns.find((r) => r.instance_id === id)!;
      const child = id === "smoke-list-child";
      expect(Object.keys(row).sort()).toEqual([...LIST_KEYS, ...(child ? ["parent_id", "integration_mode"] : [])].sort());
      expect<unknown>(row).toEqual({ instance_id: id, state: child ? "pending" : "working", agent: child ? "droid" : "claude",
        family_state: "working", labels: {}, state_changed_at: "1970-01-01T00:00:00Z", prompt_marker: { count: 0, owner_ids: [] },
        ...(child ? { parent_id: "smoke-list-id", integration_mode: "pane_only" } : {}) });
    }
  });
}, 10_000);

// b.cqr: get's errored-turn case and get-many's true/null case retain the Full Row flag.
test("list: an errored Codex row omits last_turn_errored", async () => {
  await withTempHome(async (homeDir) => {
    runHelper("seed-spawn", { store: homeStore(homeDir), state: "waiting", id: "smoke-list-codex-id",
      "codex-errored-turn": true, "writer-pid": String(process.pid), "create-store": true });
    using client = await openClient(homeStore(homeDir));
    const row = (await client.list({})).spawns.find((r) => r.instance_id === "smoke-list-codex-id")!;
    expect(Object.keys(row).sort()).toEqual([...LIST_KEYS].sort());
    expect<unknown>(row).toEqual({ instance_id: "smoke-list-codex-id", agent: "codex", state: "waiting", family_state: "waiting",
      labels: {}, state_changed_at: "1970-01-01T00:00:00Z", prompt_marker: { count: 0, owner_ids: [] } });
  });
}, 10_000);

// Full request/delivery assertions stay in get's check_permission case (b.146 rule 15).
test("list: a check_permission row counts prompts without leaking request details", async () => {
  await withTempHome(async (homeDir) => {
    const store = homeStore(homeDir);
    runHelper("seed-spawn", { store, state: "check_permission", "writer-pid": String(process.pid), id: "smoke-list-cp-id", "relay-mode": "on", "create-store": true });
    const token = runHelper("seed-permission-request", { store, "spawn-id": "smoke-list-cp-id", tool: "Bash" })["request_token"];
    using client = await openClient(store);
    const row = (await client.list({})).spawns.find((r) => r.instance_id === "smoke-list-cp-id");
    expect(row).toBeDefined();
    expect(Object.keys(row!).sort()).toEqual([...LIST_KEYS].sort());
    expect<unknown>(row).toEqual({ instance_id: "smoke-list-cp-id", state: "check_permission", agent: "claude", family_state: "working",
      labels: {}, state_changed_at: "1970-01-01T00:00:00Z", prompt_marker: { count: 1, owner_ids: ["smoke-list-cp-id"] } });
    expect(JSON.stringify(row)).not.toContain(String(token));
  });
}, 10_000);

test("list: error — invalid label format → ErrListInvalidLabel", async () => {
  await withTempHome(async (homeDir) => {
    using client = await openClient(homeStore(homeDir));
    await expect(client.list({ label: ["no-equals-sign"] })).rejects.toBeInstanceOf(ErrListInvalidLabel);
  });
}, 10_000);
