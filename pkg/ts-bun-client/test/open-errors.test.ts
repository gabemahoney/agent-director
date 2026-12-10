/**
 * open-errors.test.ts — b.vma, b.cm7: the real CLI's store-open, config and
 * schema refusals, and the old-layout refusal, reach a TS caller as their own classes, not ErrUnknownErrorName.
 */

import { test, expect } from "bun:test";
import { Database } from "bun:sqlite";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";

import { Client } from "../src/client.js";
import {
  type AgentDirectorError,
  ErrConfigMalformed,
  ErrInvalidFlags,
  ErrOldLayout,
  ErrSchemaMigrationRequired,
  ErrSchemaMismatch,
  ErrStoreOpen,
  ErrUnknownErrorName,
} from "../src/errors.js";
import { homeStore, rejection, runHelper, withProcessEnv } from "./internal/helper.js";
import { withTempHome } from "./internal/tempHome.js";

/** What list({}) rejects with on a Client over the real CLI, given storePath (or no options). */
async function listRejection(storePath?: string): Promise<unknown> {
  const opts = { ...(storePath === undefined ? {} : { storePath }), _cliPath: process.env.CLI_PATH };
  using client = await Client.create(opts as unknown as Parameters<typeof Client.create>[0]);
  return await rejection(client.list({}));
}

// The refusal happens whatever storePath is: the CLI cannot expand its config path first.
test.each([
  ["no storePath", false],
  ["an absolute storePath", true],
] as const)("HOME unset, no home, %s → list() rejects with ErrStoreOpen", async (_label, withStorePath) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "agentdirector-open-errors-"));
  try {
    const err = await withProcessEnv({ HOME: undefined }, () => listRejection(withStorePath ? path.join(dir, "state.db") : undefined));
    expect(err).toBeInstanceOf(ErrStoreOpen);
    expect(err).not.toBeInstanceOf(ErrUnknownErrorName);
    // b.n81: callers branch on details, not helper-specific English text.
    expect((err as ErrStoreOpen).errDetails).toEqual({ reason: "no_home" });
    expect(fs.readdirSync(dir)).toEqual([]);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}, 10_000);

// b.n81: the discovery version probe remains usable with inherited bad HOME;
// the real binary refuses only the subsequent store-opening call.
test.each([undefined, "", "rel"])("b.n81 inherited HOME=%s refuses list without cwd writes", async (home) => {
  await withTempHome(async () => {
    const cwd = fs.mkdtempSync(path.join(os.tmpdir(), "n81-cwd-"));
    const previous = process.cwd();
    try {
      process.chdir(cwd);
      await withProcessEnv({ HOME: home }, async () => {
        using client = await Client.create({ _cliPath: process.env.CLI_PATH } as Parameters<typeof Client.create>[0]);
        await client.version({});
        const err = await client.list({}).then(() => undefined, (err: unknown) => err);
        // Evaluate effects first so a successful regression cannot hide its files.
        expect(fs.readdirSync(cwd, { recursive: true })).toEqual([]);
        expect(err).toBeInstanceOf(ErrStoreOpen);
        expect((err as ErrStoreOpen).errDetails).toEqual({ reason: "no_home" });
      });
    } finally {
      process.chdir(previous);
      fs.rmSync(cwd, { recursive: true, force: true });
    }
  });
}, 10_000);

// b.n81 D2: home is forwarded verbatim. Even version() must reject a relative
// explicit option; Client.create's option-free probe must still succeed first.
test.each(["rel", ".", "~user", "~user/x"])("b.n81 home option %s refuses before cwd writes", async (home) => {
  await withTempHome(async (inheritedHome) => {
    const cwd = fs.mkdtempSync(path.join(os.tmpdir(), "n81-option-cwd-"));
    const previous = process.cwd();
    try {
      process.chdir(cwd);
      using client = await Client.create({ home, _cliPath: process.env.CLI_PATH } as Parameters<typeof Client.create>[0]);
      const errors = [];
      for (const call of [() => client.version({}), () => client.list({})]) {
        errors.push(await call().then(() => undefined, (err: unknown) => err));
      }
      for (const err of errors) {
        expect(fs.readdirSync(cwd, { recursive: true })).toEqual([]);
        expect(fs.readdirSync(inheritedHome)).toEqual([]);
        expect(err).toBeInstanceOf(ErrInvalidFlags);
      }
    } finally {
      process.chdir(previous);
      fs.rmSync(cwd, { recursive: true, force: true });
    }
  });
}, 10_000);

// b.n81 baseline green: explicit absolute home repairs inherited relative HOME.
test("b.n81 absolute home option repairs inherited relative HOME", async () => {
  await withTempHome(async (home) => {
    const cwd = fs.mkdtempSync(path.join(os.tmpdir(), "n81-repair-cwd-"));
    const previous = process.cwd();
    try {
      process.chdir(cwd);
      await withProcessEnv({ HOME: "rel" }, async () => {
        using client = await Client.create({ home, createIfMissing: true, _cliPath: process.env.CLI_PATH } as Parameters<typeof Client.create>[0]);
        expect((await client.list({})).spawns).toEqual([]);
        expect(fs.existsSync(homeStore(home))).toBe(true);
        expect(fs.readdirSync(cwd)).toEqual([]);
      });
    } finally {
      process.chdir(previous);
      fs.rmSync(cwd, { recursive: true, force: true });
    }
  });
}, 10_000);

test("refused [pause] timeout_seconds → list() rejects with ErrConfigMalformed", async () => {
  await withTempHome(async (homeDir) => {
    fs.mkdirSync(path.join(homeDir, ".config", "agent-director"), { recursive: true });
    fs.writeFileSync(path.join(homeDir, ".config", "agent-director", "config.toml"), "[pause]\ntimeout_seconds = -1\n");
    const err = await listRejection();
    expect(err).toBeInstanceOf(ErrConfigMalformed);
    expect(err).not.toBeInstanceOf(ErrUnknownErrorName);
    expect((err as ErrConfigMalformed).errDescription).toContain("[pause] timeout_seconds = -1");
  });
}, 10_000);

// SR-11.7: a host that still holds only the old directory is refused, not silently given a new store.
test("the old directory only, no storePath → list() rejects with ErrOldLayout and creates nothing", async () => {
  await withTempHome(async (homeDir) => {
    fs.mkdirSync(path.join(homeDir, ".agent-director"));
    const err = await listRejection();
    expect(err).toBeInstanceOf(ErrOldLayout);
    expect(err).not.toBeInstanceOf(ErrUnknownErrorName);
    expect((err as ErrOldLayout).errDescription).toContain("install.sh");
    expect(fs.readdirSync(homeDir)).toEqual([".agent-director"]);
    expect(fs.readdirSync(path.join(homeDir, ".agent-director"))).toEqual([]);
  });
}, 10_000);

test("the old directory only, with a storePath → list() is not refused", async () => {
  await withTempHome(async (homeDir) => {
    fs.mkdirSync(path.join(homeDir, ".agent-director"));
    const storePath = path.join(homeDir, "elsewhere", "state.db");
    fs.mkdirSync(path.dirname(storePath));
    runHelper("seed-empty-store", { store: storePath });
    using client = await Client.create({ storePath, _cliPath: process.env.CLI_PATH } as unknown as Parameters<typeof Client.create>[0]);
    await client.list({});
    expect(fs.existsSync(path.join(homeDir, ".config"))).toBe(false);
  });
}, 10_000);

// b.cm7's repro: a store stamped with another schema version than the binary's.
test.each([
  ["newer", 99, ErrSchemaMismatch, "found user_version=99"],
  ["older", 1, ErrSchemaMigrationRequired, "state.db is schema v1"],
] as const)("store schema %s than the binary → list() rejects with its class", async (_label, version, cls, desc) => {
  await withTempHome(async (homeDir) => {
    const storePath = homeStore(homeDir);
    runHelper("seed-empty-store", { store: storePath });
    const db = new Database(storePath);
    db.run(`PRAGMA user_version = ${version}`);
    db.close();
    const err = await listRejection(storePath);
    expect(err).toBeInstanceOf(cls);
    expect(err).not.toBeInstanceOf(ErrUnknownErrorName);
    expect((err as AgentDirectorError).errDescription).toContain(desc);
  });
}, 10_000);

// b.3in: storePath tilde syntax is resolved by the real CLI, never under cwd.
test.each(["~", "~user/x.db", "~user"])("storePath %s creates nothing in cwd", async (storePath) => {
  await withTempHome(async (homeDir) => {
    const cwd = fs.mkdtempSync(path.join(os.tmpdir(), "store-tilde-cwd-"));
    const previous = process.cwd();
    try {
      process.chdir(cwd);
      using client = await Client.create({ storePath, home: homeDir, _cliPath: process.env.CLI_PATH } as Parameters<typeof Client.create>[0]);
      const err = await rejection(client.list({}));
      expect(err).toBeInstanceOf(storePath === "~" ? ErrStoreOpen : ErrInvalidFlags);
      if (storePath === "~") expect((err as ErrStoreOpen).errDescription).toBe("api: open store: store: store path names a directory; expected a database file");
      expect(fs.readdirSync(cwd)).toEqual([]);
    } finally {
      process.chdir(previous);
      fs.rmSync(cwd, { recursive: true, force: true });
    }
  });
}, 10_000);
