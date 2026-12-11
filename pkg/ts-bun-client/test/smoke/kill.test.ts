/**
 * Smoke test — kill verb
 *
 * Happy path: a working row on a private socket with no fake-tmux table looks
 * Gone and its recorded pane pid is never live, so kill succeeds with
 * kill_sent false (SR-6.1, SR-6.6). Error path: unknown id → ErrSpawnNotFound.
 */

import { test, expect } from "bun:test";
import { Database } from "bun:sqlite";
import { withTempHome } from "../internal/tempHome.js";
import { runHelper, privateTmuxSocket, homeStore, openClient } from "../internal/helper.js";
import { ErrSpawnNotFound, ErrRowChanged, type RowChangedDetails } from "../../src/index.js";

test("kill: happy path — Gone row, no kill sent", async () => {
  await withTempHome(async (homeDir) => {
    const store = homeStore(homeDir);
    runHelper("seed-spawn", { store, state: "working", id: "smoke-kill-id", "create-store": true, socket: privateTmuxSocket(homeDir) });
    using client = await openClient(store);
    expect(await client.kill({ instance_id: "smoke-kill-id" })).toEqual({ kill_sent: false });
  });
}, 10_000);

test("kill: error — unknown id → ErrSpawnNotFound", async () => {
  await withTempHome(async (homeDir) => {
    using client = await openClient(homeStore(homeDir));
    await expect(client.kill({ instance_id: "smoke-bogus-id" })).rejects.toBeInstanceOf(ErrSpawnNotFound);
  });
}, 10_000);

// b.rho: the actual subprocess envelopes retain the typed refusal for both
// actions, including a finished kill that previously returned no-op success.
test("kill/send-keys: stale version error and public details through CLI (b.rho)", async () => {
  await withTempHome(async (home) => {
    const store = homeStore(home), id = "version-stale";
    runHelper("seed-spawn", { store, id, state: "ended", "create-store": true });
    using client = await openClient(store);
    const db = new Database(store, { readonly: true });
    let version: number;
    try { version = (db.query("SELECT row_version FROM spawns WHERE instance_id = ?").get(id) as { row_version: number }).row_version; }
    finally { db.close(); }
    const details: RowChangedDetails = { row_version: version, state: "ended" };
    for (const action of [() => client.kill({ instance_id: id, if_row_version: 0 }),
      () => client.sendKeys({ instance_id: id, key: "Escape", if_row_version: 0 })]) {
      const err = await action().then(() => null, (error: unknown) => error);
      expect(err).toBeInstanceOf(ErrRowChanged);
      expect((err as ErrRowChanged).errDetails).toEqual({ ...details });
    }
    expect(await client.kill({ instance_id: id })).toEqual({ kill_sent: false });
  });
}, 10_000);
