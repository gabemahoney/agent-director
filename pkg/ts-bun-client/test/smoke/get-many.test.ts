import { test, expect } from "bun:test";
import { Database } from "bun:sqlite";
import * as fs from "node:fs";
import * as path from "node:path";
import { ErrInvalidFlags, ErrTooManyIds, type GetManyResult } from "../../src/index.js";
import { withTempHome } from "../internal/tempHome.js";
import { homeStore, openClient, rejection, runHelper } from "../internal/helper.js";

// b.cqr: each batch row retains its explicit error observation through the real CLI.
test("get-many: an errored Codex row carries true and a non-Codex row carries null", async () => {
  await withTempHome(async (home) => {
    const store = homeStore(home);
    runHelper("seed-spawn", { store, id: "many-claude", state: "ended", "create-store": true });
    runHelper("seed-spawn", { store, id: "many-codex", state: "waiting", "codex-errored-turn": true,
      "writer-pid": String(process.pid) });
    using client = await openClient(store);
    const result = await client.getMany({ instance_ids: ["many-claude", "many-codex"] });
    expect(result.not_found).toEqual([]);
    expect(result.spawns.map((row) => [row.instance_id, row.last_turn_errored])).toEqual([
      ["many-claude", null], ["many-codex", true],
    ]);
  });
}, 10_000);

test("get-many: typed rows, missing ids, empty arrays and next-call config", async () => {
  await withTempHome(async (home) => {
    const store = homeStore(home);
    const ids = Array.from({ length: 21 }, (_, i) => `many-${i}`);
    runHelper("seed-spawn", { store, id: ids[0]!, state: "ended", "create-store": true });
    using client = await openClient(store);
    const mixed: GetManyResult = await client.getMany({ instance_ids: ids.slice(0, 2) });
    expect(mixed.spawns.map((row) => [row.instance_id, row.state])).toEqual([[ids[0], "ended"]]);
    expect(mixed.spawns[0]!.busy_send).toBe("covered"); // a claude row, covered (SR-9.1)
    expect(mixed.not_found).toEqual([ids[1]!]);
    expect((await client.getMany({ instance_ids: [ids[0]!] })).not_found).toEqual([]);
    expect(await client.getMany({ instance_ids: [ids[1]!] })).toEqual({ spawns: [], not_found: [ids[1]!] });
    const over = await rejection(client.getMany({ instance_ids: ids }));
    expect(over).toBeInstanceOf(ErrTooManyIds);
    expect((over as ErrTooManyIds).errDetails).toEqual({ id_cap: 20 });
    for (const cap of [2, 1]) {
      fs.writeFileSync(path.join(home, ".config", "agent-director", "config.toml"), `[get_many]\nid_cap = ${cap}\n`);
      const err = await rejection(client.getMany({ instance_ids: ids.slice(0, cap + 1) }));
      expect(err).toBeInstanceOf(ErrTooManyIds);
      expect((err as ErrTooManyIds).errDetails).toEqual({ id_cap: cap });
      const result = await client.getMany({ instance_ids: ids.slice(0, cap) });
      expect(result.spawns.map((row) => row.instance_id)).toEqual([ids[0]!]);
      expect(result.not_found).toEqual(ids.slice(1, cap));
    }
  });
}, 15_000);

test("get-many: no, empty and repeated ids, and over the cap with a repeat, are refused by the binary", async () => {
  await withTempHome(async (home) => {
    const store = homeStore(home);
    runHelper("seed-spawn", { store, id: "many-0", state: "ended", "create-store": true });
    using client = await openClient(store);
    const overWithRepeat = [...Array.from({ length: 20 }, (_, i) => `many-${i}`), "many-0"];
    for (const [ids, refusal] of [
      [[], ErrInvalidFlags],
      [["many-0", ""], ErrInvalidFlags],
      [["many-0", "many-0"], ErrInvalidFlags],
      [overWithRepeat, ErrTooManyIds],
    ] as const) {
      const err = await rejection(client.getMany({ instance_ids: [...ids] }));
      expect(err).toBeInstanceOf(refusal);
      if (refusal === ErrTooManyIds) expect((err as ErrTooManyIds).errDetails).toEqual({ id_cap: 20 });
    }
  });
}, 15_000);

// b.rho: read the stored versions independently of the CLI result, so a
// default zero on either full-row transport cannot satisfy this assertion.
test("get/get-many: stored row versions, absent on list/status (b.rho)", async () => {
  await withTempHome(async (home) => {
    const store = homeStore(home);
    const ids = ["version-a", "version-b"];
    for (const id of ids) runHelper("seed-spawn", { store, id, state: "ended", "create-store": true });
    const db = new Database(store, { readonly: true });
    let expected: number[];
    try {
      expected = ids.map((id) => (db.query("SELECT row_version FROM spawns WHERE instance_id = ?").get(id) as { row_version: number }).row_version);
    } finally { db.close(); }
    expect(expected.every((version) => version > 0)).toBe(true);
    using client = await openClient(store);
    const many = await client.getMany({ instance_ids: ids });
    expect(many.spawns.map((row) => row.row_version)).toEqual(expected);
    for (const [i, id] of ids.entries()) {
      expect((await client.get({ instance_id: id })).row_version).toBe(expected[i]!);
      expect(Object.keys(await client.status({ instance_id: id }))).not.toContain("row_version");
    }
    for (const row of (await client.list({})).spawns) expect(Object.keys(row)).not.toContain("row_version");
  });
}, 10_000);
