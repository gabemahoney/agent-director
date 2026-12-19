/**
 * subprocess-client.test.ts — the subprocess Client against fixture binaries:
 * a rejected call does not wedge the queue (SR-3.3), timeout → ErrCallTimeout
 * (SR-6.2/6.5), a signal → ErrConsumerSignal (SR-5.2), version() reports the
 * package version (b.6o1), storePath, home and tmuxCommand reach the CLI
 * verbatim (b.38a), and the busy-send verbs' methods run their verbs and return
 * the lookup payloads, and sendKeys a Covered Agent's Result, as printed
 * (SR-4.1, SR-5.1, SR-5.4). callTimeoutMs validation
 * (SR-6.1) is adviceFollow.test.ts K1.
 *
 * The Client passes process.env to each call (SR-1.4), which the fixtures read.
 */

import { test, expect, afterAll, spyOn } from "bun:test";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";

import type { Client } from "../src/client.js";
import { ErrInvalidNotes } from "../src/index.js";
import type { SweepCheck, SweepResult, Confirmation, DeliveryPair, DeliveryResult, ForceResult } from "../src/types.js";
import { AgentDirectorError, ErrCallTimeout, ErrConsumerSignal, ErrInternal, ErrInvalidFlags, ErrSpawnNotResumable, ErrStoreBusy, ErrTooManyIds, ErrUnknownVerb } from "../src/errors.js";
import { PKG_VERSION, openClient, rejection, withProcessEnv } from "./internal/helper.js";

const FIXTURES = path.resolve(import.meta.dir, "fixtures/epic-a");
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "ad-sct-"));
afterAll(() => fs.rmSync(tmp, { recursive: true, force: true }));

// b.kii / SR-9.1: resume uses the ordinary subprocess adapter and preserves
// delegated outcomes, including future fields, without a second transport.
test.each([
  ["success", { instance_id: "delegated", pre_trust: "skipped", future: false, nullable: null }, null],
  ["cover unavailable", { err_name: "ErrSpawnNotResumable", err_description: "no covering runtime", err_details: { cause: "covering_version_unavailable", provider: "codex" } }, ErrSpawnNotResumable],
  // b.xdb/B4: the ordinary client preserves both preparation-refusal causes.
  ["adapter unavailable", { err_name: "ErrInternal", err_description: "private launch environment adapter unavailable", err_details: { cause: "launch_adapter_unavailable" } }, ErrInternal],
  ["goal cleanup unverified", { err_name: "ErrInternal", err_description: "Codex goal helper cleanup could not be verified; nothing was launched", err_details: { cause: "goal_helper_cleanup_unverified" } }, ErrInternal],
  ["unknown name", { err_name: "ErrFutureResume", err_description: "future refusal", err_details: { future: false, nullable: null } }, AgentDirectorError],
  ["unknown outcome", { err_name: "ErrInternal", err_description: "outcome unknown; check get" }, ErrInternal],
] as const)("delegated resume %s forwards its outcome and explicit false options", async (_label, payload, ctor) => {
  const dir = fs.mkdtempSync(path.join(tmp, "resume-"));
  const cli = path.join(dir, "cli"), argvFile = path.join(dir, "argv");
  fs.writeFileSync(cli, `#!/bin/sh
case " $* " in
  *" version "*) printf '{"version":"0.0.0-dev","commit":"resume-fixture"}\\n'; exit 0;;
  *" resume "*) printf '%s\\n' "$@" > '${argvFile}'; printf '%s\\n' '${JSON.stringify(payload)}' ${ctor ? ">&2; exit 1" : "; exit 0"};;
  *) exit 71;;
esac
`, { mode: 0o700 });
  using client = await openClient(path.join(dir, "state.db"), { _cliPath: cli });
  const call = client.resume({ instance_id: "delegated", confirmed_delivery: false, confirm_from_transcripts: false });
  if ("err_name" in payload) {
    const err = await rejection(call);
    expect(err).toBeInstanceOf(ctor);
    expect(err).toMatchObject({ verb: "resume", errName: payload.err_name, errDescription: payload.err_description,
      errDetails: "err_details" in payload ? payload.err_details : null });
    expect((err as AgentDirectorError).errDetails).toEqual("err_details" in payload ? payload.err_details : null);
  } else {
    expect(await call).toEqual(payload);
  }
  const argv = fs.readFileSync(argvFile, "utf8").trim().split("\n");
  expect(argv.slice(argv.indexOf("resume"))).toEqual(["resume", "--instance-id", "delegated", "--confirmed-delivery=false", "--confirm-from-transcripts=false"]);
  expect(await client.version({})).toMatchObject({ commit: "resume-fixture" });
});

/** A Client on a fresh temp store whose CLI is the named fixture. */
function makeClient(fixture: string, extra: Record<string, unknown> = {}) {
  return openClient(path.join(tmp, `${crypto.randomUUID()}.db`), { _cliPath: path.join(FIXTURES, fixture), callTimeoutMs: 5000, ...extra });
}

test("Notes invalid Unicode and NUL refuse before subprocess; queue stays usable", async () => {
  const argvFile = path.join(tmp, `${crypto.randomUUID()}-notes-argv`);
  const marker = "PRIVATE-NOTES-ts-oxn-31b";
  await withProcessEnv({ ARGV_NUL_FILE: argvFile }, async () => {
    using client = await makeClient("argv-recorder.sh");
    await client.version({});
    const before = fs.readFileSync(argvFile);
    for (const [suffix, rule] of [
      ["\ud800", "invalid_utf8"], ["\udfff", "invalid_utf8"], ["\0", "nul_byte"],
      ["\ud800\0" + "x".repeat(1024), "invalid_utf8"], ["\0" + "x".repeat(1024), "nul_byte"],
    ]) {
      const error = await rejection(client.spawn({ cwd: "/ws", notes: marker + suffix }));
      expect(error).toBeInstanceOf(ErrInvalidNotes);
      const err = error as ErrInvalidNotes;
      expect([err.verb, err.errName, err.errDetails]).toEqual(["spawn", "ErrInvalidNotes", { rule, limit_bytes: 1024 }]);
      expect(err.errDescription).toBe(`rule ${rule} (limit 1024 bytes)`);
      expect(err.message).toBe(`ErrInvalidNotes: rule ${rule} (limit 1024 bytes)`);
      expect(err.message).not.toContain(marker);
      expect(fs.readFileSync(argvFile)).toEqual(before);
    }
    const notes = marker + "\n雪�😀=unchanged";
    await client.spawn({ cwd: "/ws", notes });
    const argv = fs.readFileSync(argvFile, "utf8").split("\0").slice(0, -1);
    expect(argv.slice(argv.indexOf("spawn"))).toEqual(["spawn", `--notes=${notes}`, "--cwd", "/ws"]);
  });
});

// b.oxn: observe the actual method's subprocess boundary after version discovery.
test("set-notes local refusals start no subprocess and leave the queue usable", async () => {
  const argvFile = path.join(tmp, `${crypto.randomUUID()}-set-notes-argv`);
  const marker = "PRIVATE-NOTES-set-oxn";
  await withProcessEnv({ ARGV_NUL_FILE: argvFile }, async () => {
    using client = await makeClient("argv-recorder.sh");
    await client.version({});
    const before = fs.readFileSync(argvFile);
    for (const [suffix, rule] of [["\ud800", "invalid_utf8"], ["\udfff", "invalid_utf8"], ["\0", "nul_byte"]]) {
      const error = await client.setNotes({ instance_id: "id-1", notes: marker + suffix }).catch(e => e);
      expect(error).toBeInstanceOf(ErrInvalidNotes);
      expect([error.verb, error.errName, error.errDetails]).toEqual(["set-notes", "ErrInvalidNotes", { rule, limit_bytes: 1024 }]);
      expect(error.errDescription).toBe(`rule ${rule} (limit 1024 bytes)`);
      expect(error.message).toBe(`ErrInvalidNotes: rule ${rule} (limit 1024 bytes)`);
      expect(error.message).not.toContain(marker);
      expect(fs.readFileSync(argvFile)).toEqual(before);
    }
    for (const params of [{}, { notes: undefined }, { notes: null }, { notes: 0 }, { notes: false }, { notes: { marker } }]) {
      const error = await client.setNotes({ instance_id: "id-1", ...params } as any).catch(e => e);
      expect(error).toBeInstanceOf(ErrInvalidFlags);
      expect([error.verb, error.errName, error.errDescription, error.message]).toEqual([
        "set-notes", "ErrInvalidFlags", "set-notes: notes must be a string", "ErrInvalidFlags: set-notes: notes must be a string",
      ]);
      expect(fs.readFileSync(argvFile)).toEqual(before);
    }
    const notes = marker + "\n雪�😀=unchanged";
    await client.setNotes({ instance_id: "id-1", notes });
    const argv = fs.readFileSync(argvFile, "utf8").split("\0").slice(0, -1);
    expect(argv.slice(argv.indexOf("set-notes"))).toEqual(["set-notes", "--instance-id", "id-1", `--notes=${notes}`]);
  });
});

test("getMany refuses unsafe ids before starting a subprocess", async () => {
  const argvFile = path.join(tmp, `${crypto.randomUUID()}-get-many-argv`);
  await withProcessEnv({ ARGV_FILE: argvFile }, async () => {
    using client = await makeClient("argv-recorder.sh");
    const before = fs.existsSync(argvFile) ? fs.readFileSync(argvFile, "utf8") : null;
    for (const id of ["--home", "--store-path=private", "private\0id"]) {
      expect(await rejection(client.getMany({ instance_ids: ["safe", id] }))).toBeInstanceOf(ErrInvalidFlags);
      expect(fs.existsSync(argvFile) ? fs.readFileSync(argvFile, "utf8") : null).toBe(before);
    }
    // A rejected call leaves the queue usable; the recorder proves the positive path runs.
    await client.version({});
    expect(fs.readFileSync(argvFile, "utf8")).not.toBe(before);
  });
});

test.each([
  ["ErrTooManyIds", ErrTooManyIds, { id_cap: 3 }],
  ["ErrUnknownVerb", ErrUnknownVerb, undefined],
] as const)("getMany maps %s from a binary that passes the version probe", async (name, ctor, details) => {
  const cli = path.join(tmp, `${crypto.randomUUID()}-get-many.sh`);
  const envelope = { err_name: name, err_description: "fixture refusal", ...(details ? { err_details: details } : {}) };
  fs.writeFileSync(cli, `#!/bin/sh
case " $* " in
  *" version "*) printf '{"version":"0.0.0-dev","commit":"fixture"}\\n'; exit 0;;
  *" get-many "*) printf '%s\\n' '${JSON.stringify(envelope)}' >&2; exit 1;;
  *) exit 71;;
esac
`, { mode: 0o700 });
  using client = await openClient(path.join(tmp, `${crypto.randomUUID()}.db`), { _cliPath: cli });
  const err = await rejection(client.getMany({ instance_ids: ["one", "two", "three", "four"] }));
  expect(err).toBeInstanceOf(ctor);
  expect(err).toMatchObject({ verb: "get-many", errName: name, errDescription: "fixture refusal" });
  expect((err as ErrTooManyIds).errDetails).toEqual(details ?? null);
});

test("Task3: structured error survives stderr notices before and after audit shutdown", async () => {
  const cli = path.join(tmp, `${crypto.randomUUID()}-audit-notices.sh`);
  fs.writeFileSync(cli, `#!/bin/sh
if [ "$1" = version ]; then
  printf '{"version":"0.0.0-dev","commit":"probe"}\\n'
  exit 0
fi
printf 'agent-director: audit notice before result\\n' >&2
printf '{"err_name":"ErrStoreBusy","err_description":"original deadline exhausted"}\\n' >&2
printf 'agent-director: audit shutdown: pending: context deadline exceeded\\n' >&2
exit 1
`, { mode: 0o700 });
  using client = await openClient(path.join(tmp, `${crypto.randomUUID()}.db`), { _cliPath: cli });
  const err = await rejection(client.list({}));
  expect(err).toBeInstanceOf(ErrStoreBusy);
  expect(err).toMatchObject({ verb: "list", errDescription: "original deadline exhausted" });
});

test("call N rejects (subprocess crash) → call N+1 still succeeds", async () => {
  await withProcessEnv({ CALL_MARKER_FILE: path.join(tmp, `${crypto.randomUUID()}-marker`) }, async () => {
    const client = await makeClient("first-call-fails.js");
    expect(await rejection(client.version({}))).toBeInstanceOf(Error);
    expect(await client.version({})).toMatchObject({ version: PKG_VERSION, commit: "abc123" });
  });
}, 15_000);

test("a fixture sleeping past callTimeoutMs → ErrCallTimeout (not ErrConsumerSignal) within the grace period", async () => {
  const start = Date.now();
  const err = await withProcessEnv({ SLEEP_MS: "10000" }, async () =>
    rejection((await makeClient("sleep-and-respond.js", { callTimeoutMs: 300 })).version({}))
  );
  expect(err).toBeInstanceOf(ErrCallTimeout);
  expect(err).not.toBeInstanceOf(ErrConsumerSignal);
  // callTimeoutMs + 2 s SIGTERM grace + 2 s margin.
  expect(Date.now() - start).toBeLessThan(300 + 2000 + 2000);
}, 10_000);

// b.yxj: exercise the public send deadline without waiting a minute in real time.
test.each([
  ["omitted option", {}, 60_000],
  ["explicit override", { callTimeoutMs: 45_000 }, 45_000],
] as const)("sendKeys timeout uses %s", async (_label, options, expectedMs) => {
  using client = await openClient(path.join(tmp, `${crypto.randomUUID()}.db`), {
    _cliPath: path.join(FIXTURES, "sleep-and-respond.js"), ...options,
  });
  let now = Date.now();
  const clock = spyOn(Date, "now").mockImplementation(() => now);
  const realSetTimeout = globalThis.setTimeout;
  let expire!: () => void;
  let resolveScheduled!: (delay: number | undefined) => void;
  const scheduled = new Promise<number | undefined>(resolve => { resolveScheduled = resolve; });
  let handle: ReturnType<typeof setTimeout> | undefined;
  const timer = spyOn(globalThis, "setTimeout").mockImplementation((
    (callback: (...args: unknown[]) => void, delay?: number, ...args: unknown[]) => {
      // Intercept only the call deadline; SIGTERM/SIGKILL cleanup stays real.
      timer.mockRestore();
      handle = realSetTimeout(() => {}, 120_000);
      expire = () => { now += expectedMs; callback(...args); };
      resolveScheduled(delay);
      return handle;
    }
  ) as typeof setTimeout);
  try {
    const result = rejection(client.sendKeys({ instance_id: "paced-fixture", text: "x".repeat(32_768) }));
    const delay = await scheduled;
    expire();
    const err = await result;
    expect(delay).toBe(expectedMs);
    expect(err).toBeInstanceOf(ErrCallTimeout);
    expect(err).not.toBeInstanceOf(ErrConsumerSignal);
    expect(err).toMatchObject({ verb: "send-keys", timeoutMs: expectedMs, elapsedMs: expectedMs });
  } finally {
    timer.mockRestore();
    clock.mockRestore();
    if (handle !== undefined) clearTimeout(handle);
  }
});

test("a fixture that SIGINTs itself → ErrConsumerSignal carrying the signal", async () => {
  const err = await rejection((await makeClient("self-sigint.sh")).version({}));
  expect(err).toBeInstanceOf(ErrConsumerSignal);
  expect((err as ErrConsumerSignal).signal).toBe("SIGINT");
}, 15_000);

test("b.6o1: version() reports the package version over the CLI's stamp; commit and config_dir pass through", async () => {
  await withProcessEnv({ SLEEP_MS: "0" }, async () => {
    // The fixture answers {"version":"fixture-1.0.0","commit":"aabbccddeeff","config_dir":"~/.config/agent-director"}.
    expect(await (await makeClient("sleep-and-respond.js")).version({})).toEqual({ version: PKG_VERSION, commit: "aabbccddeeff", config_dir: "~/.config/agent-director" });
  });
}, 10_000);

// b.38a: the CLI expands `~`; the client must not, whatever HOME holds (undefined unsets it).
test.each([
  ["HOME set", "/b-38a/home"],
  ["HOME empty", ""],
  ["HOME unset", undefined],
])("%s: `~` values reach the CLI as given, with no os.homedir() path", async (_label, home) => {
  const argvFile = path.join(tmp, `${crypto.randomUUID()}-argv`);
  await withProcessEnv({ HOME: home, ARGV_FILE: argvFile }, async () => {
    const client = await makeClient("argv-recorder.sh", { storePath: "~/x.db", home: "~", tmuxCommand: "~/bin/tmux" });
    await client.version({});
    const argv = fs.readFileSync(argvFile, "utf-8").split("\n").slice(0, -1);
    expect(argv).toEqual(["--store-path", "~/x.db", "--home", "~", "--tmux-command", "~/bin/tmux", "version"]);
    expect(argv.join("\n")).not.toContain(os.homedir());
  });
});

// The CLI stand-in holds a configured pause past 30 s with an explicit budget.
test("an explicitly configured long pause keeps its chosen client budget", async () => {
  const cli = path.join(tmp, `${crypto.randomUUID()}-long-pause.sh`);
  fs.writeFileSync(cli, `#!/bin/sh
case " $* " in
  *" version "*) printf '{"version":"0.0.0-dev","commit":"pause-fixture"}\\n';;
  *" pause "*) sleep 31; printf '{}\\n';;
  *) exit 71;;
esac
`, { mode: 0o700 });
  using client = await openClient(path.join(tmp, `${crypto.randomUUID()}.db`), { _cliPath: cli, callTimeoutMs: 45_000 });
  const started = performance.now();
  expect(await client.pause({ instance_id: "synthetic-long-pause" })).toEqual({});
  expect(performance.now() - started).toBeGreaterThanOrEqual(30_000);
  expect(performance.now() - started).toBeLessThan(45_000);
}, 50_000);

// SR-4.1, SR-5.4: each busy-send verb's method runs its own CLI verb with its identifiers as given.
test.each([
  ["forceDelivery", (c: Client) => c.forceDelivery({ instance_id: "id 多 🦋" }), ["force-delivery", "--instance-id", "id 多 🦋"]],
  ["getForce", (c: Client) => c.getForce({ force_id: "ABCDEF01-2345-6789-ABCD-EF0123456789" }),
    ["get-force", "--force-id", "ABCDEF01-2345-6789-ABCD-EF0123456789"]],
  ["getDelivery", (c: Client) => c.getDelivery({ caller_uuid: "abcdef01-2345-6789-abcd-ef0123456789", delivery_request_id: "-h 多 🦋" }),
    ["get-delivery", "--caller-uuid", "abcdef01-2345-6789-abcd-ef0123456789", "--delivery-request-id", "-h 多 🦋"]],
] as const)("%s runs its verb with its identifiers unchanged", async (_method, call, want) => {
  const argvFile = path.join(tmp, `${crypto.randomUUID()}-argv`);
  await withProcessEnv({ ARGV_FILE: argvFile }, async () => {
    using client = await makeClient("argv-recorder.sh");
    await call(client);
  });
  const argv = fs.readFileSync(argvFile, "utf-8").split("\n").slice(0, -1);
  expect(argv.slice(argv.indexOf(want[0]))).toEqual([...want]);
});

// SR-4.1, SR-5.1, SR-5.4: a lookup's payload, null outside found, and a covered send's Result, with a forced
// send's force_result, reach the caller as the CLI printed them.
const PAIR: DeliveryPair = { caller_uuid: "0f8e2a34-5b6c-4d7e-8f90-a1b2c3d4e5f6", request_id: "msg 2 多" };
const EARLIER: DeliveryPair = { caller_uuid: "0f8e2a34-5b6c-4d7e-8f90-a1b2c3d4e5f6", request_id: "msg 1" };
const HELD: DeliveryResult = {
  ...PAIR, class: "held", final: false, reason: "earlier_message", resend_safe: false, retry_with: "none",
  wait: { reason: "earlier_message", since: "2026-11-13T10:00:00.123Z", earlier: EARLIER }, forced: false,
  instance_id: "id-1", launch_token: null, evidence_kind: null, outcome: "not_started",
};
const DELIVERED: DeliveryResult = {
  ...PAIR, class: "delivered_confirmed", final: true, reason: "exact_receipt", resend_safe: false, retry_with: "none", wait: null,
  forced: true, instance_id: "id-1", launch_token: "tok-1", session_id: "sess-1", evidence_kind: "codex_item_started",
  record_id: "rec-1", record_sha256: "ab".repeat(32), outcome: "submitted",
};
const PENDING: ForceResult = {
  force_id: "6f1c0d2e-3a4b-4c5d-8e6f-7a8b9c0d1e2f", outcome: "pending", reason: "awaiting_admission",
  started_at: "2026-11-13T10:00:00Z", ended_at: null, carried_pairs: [EARLIER, PAIR], carried_results: [],
};
// A read while the call runs (MI decision 10); EARLIER's Result has expired, so carried_results is shorter.
const RUNNING: ForceResult = { ...PENDING, outcome: "running", reason: "", carried_results: [HELD] };
const NOT_ISSUED: ForceResult = {
  ...PENDING, outcome: "refused", reason: "not_issued", ended_at: "2026-11-13T10:00:12Z", carried_pairs: [PAIR], carried_results: [HELD],
};
test.each([
  ["getForce found", (c: Client) => c.getForce({ force_id: PENDING.force_id }), { lookup: "found", force_result: PENDING }],
  ["getForce found, running", (c: Client) => c.getForce({ force_id: RUNNING.force_id }), { lookup: "found", force_result: RUNNING }],
  ["getForce retention_expired", (c: Client) => c.getForce({ force_id: PENDING.force_id }), { lookup: "retention_expired", force_result: null }],
  ["getDelivery found, waiting", (c: Client) => c.getDelivery({ caller_uuid: PAIR.caller_uuid, delivery_request_id: PAIR.request_id }),
    { lookup: "found", result: HELD }],
  ["getDelivery found, Final with its receipt", (c: Client) => c.getDelivery({ caller_uuid: PAIR.caller_uuid, delivery_request_id: PAIR.request_id }),
    { lookup: "found", result: DELIVERED }],
  ["getDelivery retention_expired", (c: Client) => c.getDelivery({ caller_uuid: PAIR.caller_uuid, delivery_request_id: PAIR.request_id }),
    { lookup: "retention_expired", result: null }],
  ["sendKeys accepted by a Covered Agent", (c: Client) => c.sendKeys({ instance_id: "id-1", text: "hi", confirmed_delivery: true,
    caller_uuid: PAIR.caller_uuid, delivery_request_id: PAIR.request_id }), HELD],
  ["sendKeys with force: its Result and its force_result", (c: Client) => c.sendKeys({ instance_id: "id-1", text: "hi",
    confirmed_delivery: true, caller_uuid: PAIR.caller_uuid, delivery_request_id: PAIR.request_id, force: true }),
    { ...HELD, force_result: NOT_ISSUED }],
] as const)("%s: the payload reaches the caller intact", async (_label, call, payload) => {
  const cli = path.join(tmp, `${crypto.randomUUID()}-lookup.sh`);
  fs.writeFileSync(cli, `#!/bin/sh
case " $* " in
  *" version "*) printf '{"version":"0.0.0-dev","commit":"lookup-fixture"}\\n';;
  *" get-force "*|*" get-delivery "*|*" send-keys "*) printf '%s\\n' '${JSON.stringify(payload)}';;
  *) exit 71;;
esac
`, { mode: 0o700 });
  using client = await openClient(path.join(tmp, `${crypto.randomUUID()}.db`), { _cliPath: cli });
  expect(await call(client)).toEqual(payload);
});

// b.x9o cb: both queued methods preserve partial results and the three records;
// timeout_ms remains an ignored legacy parameter, never an argv/timeout override.
test("sweep and findMissing preserve incomplete checks and queue order", async () => {
  const unknown: Confirmation = {status: "unknown", confirmed_at: null, source: null, checked_at: null, reason: "no_evidence"};
  const check = (completion: "complete" | "incomplete", reason: SweepCheck["reason"]): SweepCheck => ({
    instance_id: completion, state: "working", family_state: "working", idle_screen_availability: "available",
    process_liveness: "unknown", completion, reason,
    confirmations: {state: unknown, process_liveness: unknown, displayed_state: unknown},
  });
  const result: SweepResult = {checks: [check("complete", null), check("incomplete", "deadline")], count: 0, ids: [], unverified: 0, unverified_ids: [],
    unowned_sessions: [{instance_id: "unowned", tmux_socket: "/fixture/tmux/default", tmux_session_id: "$7",
      tmux_session_name: "kept-session", created_at: "2026-09-30T11:00:00Z"}]};
  const cli = path.join(tmp, `${crypto.randomUUID()}-sweep.sh`);
  const argvFile = path.join(tmp, `${crypto.randomUUID()}-sweep-argv`);
  fs.writeFileSync(cli, `#!/bin/sh
case " $* " in
  *" version "*) printf '{"version":"0.0.0-dev","commit":"sweep-fixture"}\\n'; exit 0;;
esac
printf '%s\\n' "$*" >> '${argvFile}'
printf '%s\\n' '${JSON.stringify(result)}'
`, {mode: 0o700});
  const storePath = path.join(tmp, `${crypto.randomUUID()}.db`);
  using client = await openClient(storePath, {_cliPath: cli, callTimeoutMs: 5000, tmuxCommand: "/sweep-fixture/tmux"});
  const results = await Promise.all([client.sweep({timeout_ms: 1}), client.findMissing({timeout_ms: -1}), client.sweep()]);
  expect(results).toEqual([result, result, result]);
  expect(fs.readFileSync(argvFile, "utf8").trim().split("\n")).toEqual(
    ["sweep", "find-missing", "sweep"].map((verb) => `--store-path ${storePath} --tmux-command /sweep-fixture/tmux ${verb}`));
});
