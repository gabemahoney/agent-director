/**
 * errors.test.ts — src/errors.ts and src/internal/errorMap.ts: the base class,
 * both err_name factories over the whole catalog (SR-4.1–4.4) and busy-send
 * refusal details (SR-9.4), and the TS-only
 * classes' fields and messages (SR-3, SR-5.4, SR-6.5, b.cot, b.xht).
 */

import { test, expect, spyOn } from "bun:test";
import {
  AgentDirectorError,
  ErrBunVersionTooOld,
  ErrCallTimeout,
  ErrCallerCwdUnreachable,
  ErrClientClosed,
  ErrConsumerSignal,
  ErrSystemInstallDisappeared,
  ErrSystemInstallNotFound,
  ErrSystemInstallTooOld,
  ErrSystemInstallUnreachable,
  ErrUnknownErrorName,
  TS_ONLY_ERROR_NAMES,
  errorFromEnvelope,
  type CheckedLocation,
} from "../src/errors.js";
import {
  ErrAgentArgsMismatch,
  ErrAgentInvalid,
  ErrAgentMissing,
  ErrAgentSettingRefused,
  ErrCantSend,
  ErrRowChanged,
  ErrSessionInUse,
  ErrResumeFromMismatch,
  ErrJsonlMissing,
  ErrSpawnNotResumable,
  ErrSpawnNotFound,
  type SessionInUseDetails,
  type RowChangedDetails,
  ErrDeliveryMissing,
  ErrDeliveryUnsupported,
  ErrSendAcceptedForceFailed,
  ErrOldLayout,
  ErrPermissionsUnsupported,
  ErrSpawnNotPausable,
  ErrPermissionRulesRefused,
  ErrLaunchGuardRefused,
  ErrInvalidNotes,
  ErrSubmissionUnconfirmed,
  ErrTemplateAgentMissing,
  type CantSendDetails,
  type SendAcceptedForceFailedDetails,
  type NotPausableDetails,
  type SubmissionUnconfirmedDetails,
  type InvalidNotesDetails,
} from "../src/index.js";
import { errorMap, throwFromEnvelope } from "../src/internal/errorMap.js";
import { thrownBy } from "./internal/helper.js";
import { loadErrNameCatalog } from "./internal/loadCatalog.js";

test("base class: verb, errName, errDescription, name and `${err_name}: ${err_description}` message", () => {
  const err = new AgentDirectorError("spawn", "ErrCwdMissing", "cwd was not provided");
  expect(err).toBeInstanceOf(Error);
  expect([err.verb, err.errName, err.errDescription, err.name, err.message]).toEqual([
    "spawn", "ErrCwdMissing", "cwd was not provided", "AgentDirectorError", "ErrCwdMissing: cwd was not provided",
  ]);
});

// SR-4.1/4.2: both factories (the public errorFromEnvelope, the Client's throwFromEnvelope)
// build each catalog name's own subclass, never the base or the unknown-name fallback.
test("every catalog err_name maps to its own subclass in errorFromEnvelope and throwFromEnvelope", () => {
  const catalog = loadErrNameCatalog();
  expect(errorMap.size).toBe(catalog.length);
  for (const name of catalog) {
    const thrown = thrownBy(() => throwFromEnvelope("list", { err_name: name, err_description: "d" }));
    for (const err of [errorFromEnvelope("list", name, "d"), thrown as AgentDirectorError]) {
      expect(err).toBeInstanceOf(AgentDirectorError);
      expect([err.name, err.errName, err.verb, err.message]).toEqual([name, name, "list", `${name}: d`]);
    }
  }
});

// SR-1.6: each agent error, and ErrOldLayout, is a public class, built by both factories from its err_name.
test.each([
  ["ErrAgentMissing", ErrAgentMissing, "spawn"],
  ["ErrAgentInvalid", ErrAgentInvalid, "spawn"],
  ["ErrAgentArgsMismatch", ErrAgentArgsMismatch, "spawn"],
  ["ErrPermissionsUnsupported", ErrPermissionsUnsupported, "spawn"],
  ["ErrPermissionRulesRefused", ErrPermissionRulesRefused, "spawn"],
  ["ErrLaunchGuardRefused", ErrLaunchGuardRefused, "spawn"],
  ["ErrTemplateAgentMissing", ErrTemplateAgentMissing, "make-template"],
  ["ErrOldLayout", ErrOldLayout, "list"],
  ["ErrSubmissionUnconfirmed", ErrSubmissionUnconfirmed, "send-keys"],
  ["ErrCantSend", ErrCantSend, "send-keys"],
  ["ErrDeliveryUnsupported", ErrDeliveryUnsupported, "spawn"],
  ["ErrDeliveryMissing", ErrDeliveryMissing, "spawn"],
  ["ErrSendAcceptedForceFailed", ErrSendAcceptedForceFailed, "send-keys"],
] as const)("%s: the exported class is what both factories build from its err_name", (name, Class, verb) => {
  const description = name === "ErrDeliveryMissing"
    ? "spawn of agent claude: state delivery as busy_send or typed on the call; nothing was written or launched"
    : "d";
  const envelope = JSON.parse(JSON.stringify({ err_name: name, err_description: description }));
  const thrown = thrownBy(() => throwFromEnvelope(verb, envelope));
  for (const err of [errorFromEnvelope(verb, envelope.err_name, envelope.err_description), thrown]) {
    expect(err).toBeInstanceOf(Class);
    expect((err as AgentDirectorError).verb).toBe(verb);
    expect((err as AgentDirectorError).errDescription).toBe(description);
    expect((err as AgentDirectorError).errDetails).toBeNull();
    expect(err).not.toBeInstanceOf(ErrUnknownErrorName);
  }
});

test("ErrSubmissionUnconfirmed preserves accepted-keys and unknown-submission details through both factories", () => {
  const details = {
    keys_sent: true,
    submission_confirmed: false,
    row_state: "pending",
  } satisfies SubmissionUnconfirmedDetails;
  const envelope = {
    err_name: "ErrSubmissionUnconfirmed",
    err_description: "inspect before sending again",
    err_details: details,
  };
  const thrown = thrownBy(() => throwFromEnvelope("send-keys", envelope));
  const built = errorFromEnvelope("send-keys", envelope.err_name, envelope.err_description, details);
  for (const err of [thrown, built]) {
    expect(err).toBeInstanceOf(ErrSubmissionUnconfirmed);
    expect((err as AgentDirectorError).errDetails).toEqual(details);
  }
});

// Refusal details reach the root-exported class unchanged through both factories.
test.each([
  ["ErrAgentSettingRefused", "Template setting", ErrAgentSettingRefused, "make-template",
    { setting: "autonomy_level", reason: "unknown_value" }],
  ["ErrInvalidNotes", "Notes rule", ErrInvalidNotes, "spawn", { rule: "too_long", limit_bytes: 1024 } satisfies InvalidNotesDetails],
  ["ErrCantSend", "agent_not_covered", ErrCantSend, "send-keys",
    { class: "cant_send", reason: "agent_not_covered", resend_safe: true, retry_with: "new_send" } satisfies CantSendDetails],
  ["ErrCantSend", "with a limit", ErrCantSend, "send-keys",
    { class: "cant_send", reason: "fixture_limit", resend_safe: false, retry_with: "none", limit: { actual: 70001, allowed: 70000 } } satisfies CantSendDetails],
  ["ErrCantSend", "with the owner's Result", ErrCantSend, "send-keys", {
    class: "cant_send", reason: "fixture_conflict", resend_safe: false, retry_with: "none",
    result: { caller_uuid: "0f8e2a34-5b6c-4d7e-8f90-a1b2c3d4e5f6", request_id: "m1", class: "not_started", final: true, reason: "admission_unknown",
      resend_safe: true, retry_with: "new_id", wait: null, forced: false, instance_id: "id-1", launch_token: null, evidence_kind: null, outcome: "not_started" },
  } satisfies CantSendDetails],
  ...[true, false].map((confirmed) => ["ErrSendAcceptedForceFailed", confirmed ? "confirmed Result" : "unconfirmed Result",
    ErrSendAcceptedForceFailed, "send-keys", {
      result: { ...(confirmed ? { caller_uuid: "0f8e2a34-5b6c-4d7e-8f90-a1b2c3d4e5f6", request_id: "m1" } : {}),
        class: "held", final: false, reason: "route_unavailable", resend_safe: false, retry_with: "none",
        wait: { reason: "route_unavailable", since: "2026-11-20T01:02:03Z" }, forced: false,
        instance_id: "id-1", launch_token: null, evidence_kind: null, outcome: "not_started" },
    } satisfies SendAcceptedForceFailedDetails] as const),
  ["ErrSpawnNotPausable", "cause agent_not_covered", ErrSpawnNotPausable, "pause", { cause: "agent_not_covered" } satisfies NotPausableDetails],
] as const)("%s %s: errDetails through both factories", (name, _label, Class, verb, details) => {
  const envelope = { err_name: name, err_description: "d", err_details: details };
  const thrown = thrownBy(() => throwFromEnvelope(verb, envelope));
  for (const err of [thrown, errorFromEnvelope(verb, name, "d", details)]) {
    expect(err).toBeInstanceOf(Class);
    expect((err as AgentDirectorError).errDetails).toEqual(details);
  }
});

// SR-4.3: a name outside the catalog (a TS-only name included) is not mapped.
test("unknown err_name: errorFromEnvelope warns once and returns the base; throwFromEnvelope throws ErrUnknownErrorName", () => {
  const spy = spyOn(console, "warn").mockImplementation(() => {});
  try {
    const err = errorFromEnvelope("kill", "ErrClientClosed", "desc");
    expect(err.constructor).toBe(AgentDirectorError);
    expect(err.errName).toBe("ErrClientClosed");
    expect(spy).toHaveBeenCalledTimes(1);
  } finally {
    spy.mockRestore();
  }
  const envelope = { err_name: "ErrTotallyBogus", err_description: "x", extra: "kept" };
  const thrown = thrownBy(() => throwFromEnvelope("get", envelope)) as ErrUnknownErrorName;
  expect(thrown).toBeInstanceOf(ErrUnknownErrorName);
  expect(thrown.unknownName).toBe("ErrTotallyBogus");
  expect(thrown.envelope).toEqual(envelope);
  expect(thrown.message).toContain("ErrTotallyBogus");
});

// b.146 rule 15: an envelope's err_details object reaches errDetails through both factories, as
// sent; an envelope without one, or with a non-object value, gives null.
test.each([
  ["an object", { request_token: "t", not_before: null, nested: { n_lines: 25 } }, { request_token: "t", not_before: null, nested: { n_lines: 25 } }],
  ["absent", undefined, null],
  ["null", null, null],
  ["a list", [1, 2], null],
  ["a string", "details", null],
] as const)("err_details %s: errDetails through errorFromEnvelope and throwFromEnvelope", (_case, details, want) => {
  const env: Record<string, unknown> = { err_name: "ErrClaimTooSoon", err_description: "d" };
  if (details !== undefined) env["err_details"] = details;
  const thrown = thrownBy(() => throwFromEnvelope("record-pane-answer", env)) as AgentDirectorError;
  const built = errorFromEnvelope("record-pane-answer", "ErrClaimTooSoon", "d",
    want as Readonly<Record<string, unknown>> | null);
  for (const err of [thrown, built]) {
    expect(err.errName).toBe("ErrClaimTooSoon");
    expect(err.errDetails).toEqual(want);
  }
  expect(new AgentDirectorError("v", "ErrX", "d").errDetails).toBeNull();
});

const locs: CheckedLocation[] = [
  { kind: "standard-install-path", detail: "/h/.config/agent-director/bin/agent-director" },
  { kind: "path-lookup", detail: "/usr/bin" },
];
const cause = new Error("ENOENT: no such file or directory");
const envelope = { err_name: "ErrTotallyBogus", err_description: "d" };

// [class name, instance, own fields, message fragments]. b.ggk: ErrClientClosed names
// Client.create(), never the private `new Client()` (no message may name it).
const TS_ONLY: Array<[string, AgentDirectorError, Record<string, unknown>, string[]]> = [
  ["ErrClientClosed", new ErrClientClosed(),
    { verb: "", errDescription: "client is closed: call Client.create() to obtain a fresh handle" },
    ["ErrClientClosed: client is closed: call Client.create() to obtain a fresh handle"]],
  ["ErrBunVersionTooOld", new ErrBunVersionTooOld("1.0.0", "1.0.21"), {}, ["Bun 1.0.0", "1.0.21"]],
  ["ErrConsumerSignal", new ErrConsumerSignal("kill", "SIGINT"), { verb: "kill", signal: "SIGINT" }, ["SIGINT"]],
  ["ErrCallTimeout", new ErrCallTimeout("resume", 35000, 30000),
    { verb: "resume", elapsedMs: 35000, timeoutMs: 30000 }, ["35000", "30000"]],
  ["ErrUnknownErrorName", new ErrUnknownErrorName("ErrTotallyBogus", envelope),
    { verb: "", unknownName: "ErrTotallyBogus", envelope }, ["ErrTotallyBogus"]],
  ["ErrSystemInstallNotFound", new ErrSystemInstallNotFound(locs), { verb: "", checkedLocations: locs },
    ["standard install path (/h/.config/agent-director/bin/agent-director)", "PATH lookup (PATH=/usr/bin)"]],
  ["ErrSystemInstallTooOld", new ErrSystemInstallTooOld("0.6.3", "0.7.0", "/usr/bin/agent-director"),
    { actualVersion: "0.6.3", requiredVersion: "0.7.0", binaryPath: "/usr/bin/agent-director" },
    ["0.6.3", "0.7.0", "/usr/bin/agent-director"]],
  ["ErrSystemInstallUnreachable", new ErrSystemInstallUnreachable("/p", "other"),
    { binaryPath: "/p", reason: "other", diagnostic: null, exitCode: null, signal: null }, ["/p is unreachable (other)"]],
  ["ErrCallerCwdUnreachable", new ErrCallerCwdUnreachable("/gone", cause), { verb: "", cwd: "/gone", cause },
    ["/gone is unreachable: ENOENT"]],
  ["ErrSystemInstallDisappeared", new ErrSystemInstallDisappeared("list", "/bin/ad", cause),
    { verb: "list", binaryPath: "/bin/ad", cause }, ["/bin/ad has disappeared"]],
];

test("TS_ONLY_ERROR_NAMES lists exactly the TS-only classes", () => {
  expect([...TS_ONLY_ERROR_NAMES].sort() as string[]).toEqual(TS_ONLY.map(([name]) => name).sort());
});

// SR-3.4: each extends AgentDirectorError directly (no shared parent).
test.each(TS_ONLY)("%s: direct subclass, name == errName, fields and message", (name, err, fields, fragments) => {
  expect(Object.getPrototypeOf(err.constructor.prototype)).toBe(AgentDirectorError.prototype);
  expect([err.name, err.errName, err.constructor.name]).toEqual([name, name, name]);
  expect(err).toMatchObject(fields);
  expect(err.message.startsWith(`${name}: `)).toBe(true);
  for (const f of fragments) expect(err.message).toContain(f);
  expect(err.message).not.toContain("new Client()");
});

test("ErrCallerCwdUnreachable: cause defaults to null", () => {
  expect(new ErrCallerCwdUnreachable("/some/dir").cause).toBeNull();
});

test.each([
  ["probe-nonzero-exit", { exitCode: 7, diagnostic: "stderr text" }, "(probe-nonzero-exit) (exit 7)"],
  ["probe-killed-by-signal", { signal: "SIGSEGV" }, "(probe-killed-by-signal) (signal SIGSEGV)"],
  ["spawn-failed", { diagnostic: "a\n  b" }, "(spawn-failed): a b"],
] as const)("ErrSystemInstallUnreachable %s: opts kept and summarized in the message", (reason, opts, tail) => {
  const err = new ErrSystemInstallUnreachable("/bin", reason, opts);
  expect(err).toMatchObject({ exitCode: null, signal: null, diagnostic: null, ...opts });
  expect(err.message.endsWith(tail)).toBe(true);
});

// b.rho: preserve the typed error and its exact two-field details through
// JSON and both factories; the state stays the raw lifecycle value.
test.each(["kill", "send-keys"])("%s: ErrRowChanged details round-trip (b.rho)", (verb) => {
  const details = { row_version: 37, state: "working" } satisfies RowChangedDetails;
  const envelope = JSON.parse(JSON.stringify({ err_name: "ErrRowChanged", err_description: "read and decide again", err_details: details }));
  for (const err of [thrownBy(() => throwFromEnvelope(verb, envelope)),
    errorFromEnvelope(verb, envelope.err_name, envelope.err_description, envelope.err_details)]) {
    expect(err).toBeInstanceOf(ErrRowChanged);
    expect((err as ErrRowChanged).errDetails).toEqual(details);
    expect((err as ErrRowChanged).verb).toBe(verb);
  }
});

// b.rdy: the public and subprocess factories preserve the refusal's native
// class and holder facts; future resume names still use the base fallback.
test("session-in-use resume refusal keeps its class and details", () => {
  const details: SessionInUseDetails = {
    session_id: "shared-session", holder_instance_id: "holder", holder_state: "pending",
  };
  const envelope = { err_name: "ErrSessionInUse", err_description: "no launch", err_details: details };
  const errors = [
    errorFromEnvelope("resume", envelope.err_name, envelope.err_description, { ...details }),
    thrownBy(() => throwFromEnvelope("resume", envelope)),
  ];
  for (const error of errors) {
    expect(error).toBeInstanceOf(ErrSessionInUse);
    expect((error as AgentDirectorError).verb).toBe("resume");
    expect((error as AgentDirectorError).errDetails).toEqual({ ...details });
  }
  const future = thrownBy(() => throwFromEnvelope("resume", { ...envelope, err_name: "ErrFutureResumeRefusal" }));
  expect(Object.getPrototypeOf(future)).toBe(AgentDirectorError.prototype);
  expect((future as AgentDirectorError).errDetails).toEqual({ ...details });
});

// b.nnp SR-1.8: concrete errors and exact optional-key presence survive both
// factories. Behavioral refusal/race coverage belongs to the API tests.
const resumeRefusals: [string, typeof AgentDirectorError, Record<string, unknown> | undefined][] = [
  ["ErrResumeFromMismatch", ErrResumeFromMismatch, { resume_from: "source", differs: ["agent", "cwd", "account_folder"] }],
  ["ErrSpawnNotFound", ErrSpawnNotFound, { resume_from: "source" }],
  ["ErrJsonlMissing", ErrJsonlMissing, { resume_from: "source", cause: "transcript_empty" }],
  ["ErrSpawnNotFound", ErrSpawnNotFound, undefined],
  ["ErrSessionInUse", ErrSessionInUse, { session_id: "adopted", holder_instance_id: "holder", holder_state: "check_permission", resume_from: "source" }],
  ["ErrSpawnNotResumable", ErrSpawnNotResumable, { cause: "covering_version_unavailable", provider: "claude" }],
  ["ErrSpawnNotResumable", ErrSpawnNotResumable, { cause: "covering_version_lacks_resume_from", provider: "claude", resume_from: "source" }],
  ["ErrSpawnNotResumable", ErrSpawnNotResumable, { cause: "resume_from_changed", resume_from: "source" }],
  ["ErrSpawnNotResumable", ErrSpawnNotResumable, { cause: "resume_from_launch_not_gone", resume_from: "source" }],
];
test.each(resumeRefusals)("resume: %s retains exact attribution %p", (name, Class, details) => {
  const envelope = JSON.parse(JSON.stringify({ err_name: name, err_description: "refused", err_details: details }));
  for (const err of [thrownBy(() => throwFromEnvelope("resume", envelope)),
    errorFromEnvelope("resume", envelope.err_name, envelope.err_description, envelope.err_details)]) {
    expect(err).toBeInstanceOf(Class);
    const error = err as AgentDirectorError;
    expect([error.verb, error.errName, error.errDescription]).toEqual(["resume", name, "refused"]);
    expect(error.errDetails).toEqual(details ?? null);
    if (details) expect(Object.keys(error.errDetails!).sort()).toEqual(Object.keys(details).sort());
  }
});
