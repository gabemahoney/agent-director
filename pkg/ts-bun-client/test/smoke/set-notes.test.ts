/** b.oxn: real setNotes transport, caller identity, required Notes and binary size ownership. */
import { test, expect } from "bun:test";
import * as fs from "fs";
import * as path from "path";
import { ErrInvalidFlags, ErrInvalidNotes, ErrStoreOpen } from "../../src/index.js";
import { GLOBAL_FLAGS } from "../../src/internal/argv.js";
import { withTempHome } from "../internal/tempHome.js";
import { runHelper, homeStore, openClient, withProcessEnv, rejection } from "../internal/helper.js";

test.each(["other", "self", "absent"])("set-notes: replacement and clear from %s caller", async (caller) => {
  await withTempHome(async (home) => {
    const store = homeStore(home), id = "notes-target";
    runHelper("seed-spawn", { store, id, state: "ended", notes: "prior", "create-store": true });
    using client = await openClient(store);
    const prefix = "PRIVATE-NOTES-change\n雪�😀=";
    const remaining = 1024 - Buffer.byteLength(prefix);
    const boundary = prefix + "é".repeat(Math.floor(remaining / 2)) + " ".repeat(remaining % 2);
    expect(Buffer.byteLength(boundary)).toBe(1024);
    await withProcessEnv({ AGENT_DIRECTOR_INSTANCE_ID: caller === "absent" ? undefined : caller === "self" ? id : "other-caller" }, async () => {
      for (const notes of [boundary, ""]) {
        expect(await client.setNotes({ instance_id: id, notes })).toEqual({ instance_id: id });
        const get = await client.get({ instance_id: id });
        expect(get.notes).toBe(notes);
        const many = await client.getMany({ instance_ids: [id] });
        expect(many.not_found).toEqual([]);
        expect(many.spawns).toEqual([get]);
      }
    });
  });
}, 10_000);

test("set-notes: global-looking Notes keep intended home, store and creation policy", async () => {
  await withTempHome(async (inherited) => {
    const home = path.join(inherited, "intended-home"), decoy = path.join(inherited, "decoy");
    fs.mkdirSync(home); fs.mkdirSync(decoy);
    const store = path.join(inherited, "intended.db"), id = "notes-global";
    runHelper("seed-spawn", { store, id, state: "ended", notes: "prior", "create-store": true });
    runHelper("seed-spawn", { store: homeStore(home), id, state: "ended", notes: "home-prior", "create-store": true });
    using client = await openClient(store, { home, createIfMissing: false });
    const values = GLOBAL_FLAGS.flatMap(flag => [flag,
      `${flag}=${flag === "--create-if-missing" ? "true" : path.join(decoy, "unused")}`]);
    for (const notes of values) {
      expect(await client.setNotes({ instance_id: id, notes })).toEqual({ instance_id: id });
      expect((await client.get({ instance_id: id })).notes).toBe(notes);
    }
    using missing = await openClient(path.join(decoy, "missing.db"), { home, createIfMissing: false });
    expect(await rejection(missing.setNotes({ instance_id: id, notes: "--create-if-missing=true" }))).toBeInstanceOf(ErrStoreOpen);
    expect(fs.readdirSync(decoy)).toEqual([]);
    expect(fs.existsSync(homeStore(inherited))).toBe(false);
    // With no explicit store, the genuine home selects its seeded default;
    // the explicit-store calls above must have left this decoy row alone.
    using homeClient = await openClient(homeStore(home), { storePath: undefined, home, createIfMissing: false });
    expect((await homeClient.get({ instance_id: id })).notes).toBe("home-prior");
    expect(await homeClient.setNotes({ instance_id: id, notes: "home-selected" })).toEqual({ instance_id: id });
    expect((await homeClient.get({ instance_id: id })).notes).toBe("home-selected");
    expect((await client.get({ instance_id: id })).notes).toBe(values.at(-1)!);
  });
}, 10_000);

test("set-notes: missing Notes preserves prior text; oversized Notes reach binary and stay typed", async () => {
  await withTempHome(async (home) => {
    const store = homeStore(home), id = "notes-errors";
    runHelper("seed-spawn", { store, id, state: "ended", notes: "prior", "create-store": true });
    const argvFile = path.join(home, "notes-argv");
    const recorder = path.resolve(import.meta.dir, "../fixtures/epic-a/argv-recorder.sh");
    await withProcessEnv({ ARGV_NUL_FILE: argvFile, ARGV_FORWARD_CLI: process.env.CLI_PATH }, async () => {
      using client = await openClient(store, { _cliPath: recorder });
      const missing = await client.setNotes({ instance_id: id } as any).catch(e => e);
      expect(missing).toBeInstanceOf(ErrInvalidFlags);
      expect((await client.get({ instance_id: id })).notes).toBe("prior");
      const marker = "PRIVATE-NOTES-oversize";
      const notes = marker + "x".repeat(1025 - marker.length);
      const err = await client.setNotes({ instance_id: id, notes }).catch(e => e);
      expect(err).toBeInstanceOf(ErrInvalidNotes);
      expect([err.verb, err.errName, err.errDetails, err.errDescription, err.message]).toEqual([
        "set-notes", "ErrInvalidNotes", { rule: "too_long", limit_bytes: 1024 },
        "rule too_long (limit 1024 bytes)", "ErrInvalidNotes: rule too_long (limit 1024 bytes)",
      ]);
      expect(err.message).not.toContain(marker);
      const argv = fs.readFileSync(argvFile, "utf8").split("\0").slice(0, -1);
      expect(argv.slice(argv.indexOf("set-notes"))).toEqual(["set-notes", "--instance-id", id, `--notes=${notes}`]);
      expect((await client.get({ instance_id: id })).notes).toBe("prior");
    });
  });
}, 10_000);
