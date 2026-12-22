/**
 * types-exports.test.ts — the package root's runtime exports (SR-4), the
 * vendored-binary classes' removal (SR-4.6, b.ue3), and type-level pins checked
 * by `bun run typecheck`.
 */

import { test, expect } from "bun:test";
import * as ad from "../src/index.js";
import type { VersionResult, SpawnParams, MakeTemplateParams, StatusResult, GetResult, GetManyResult, ListRow, DecideResult, PermissionRequestInfo, OutstandingPrompt, PromptMarker, FamilyPrompt } from "../src/types.js";
import type { OutstandingPrompt as RootOutstandingPrompt, PromptMarker as RootPromptMarker, FamilyPrompt as RootFamilyPrompt } from "../src/index.js";
import type { Delivery, DeliverySetting } from "../src/index.js";
import type { SweepParams, SweepResult, SweepCheck, FindMissingParams, FindMissingResult, DialogMaybeOpenDetails, ProvenGoneHow, IdleScreenAvailability } from "../src/index.js";
import type { SendKeysResult, ResumeParams, PauseParams, GetForceResult, GetDeliveryResult, ForceResult, ForceOutcome, ForceReason, DeliveryResult, CantSendDetails, SendAcceptedForceFailedDetails } from "../src/index.js";
import type { AgentDefaults, DeliveryFacts, DeliveryCapabilities, DeliveryModeLimits, ForceCapability, ForceStateCapability, ConfirmFromTranscriptsCapability } from "../src/index.js";
import { TS_ONLY_ERROR_NAMES } from "../src/errors.js";
import { loadErrNameCatalog } from "./internal/loadCatalog.js";

const mod = ad as Record<string, unknown>;

// b.oxn: both entry points expose required string Notes and the exact result.
function _assertSetNotesTypes(client: ad.Client, params: import("../src/types.js").SetNotesParams): void {
  const root: ad.SetNotesParams = params;
  const result: Promise<ad.SetNotesResult> = client.setNotes(root);
  const exact: Equal<keyof ad.SetNotesResult, "instance_id"> = true;
  const clear: ad.SetNotesParams = { instance_id: "id", notes: "" };
  // @ts-expect-error — Notes is required, omission never clears
  const missing: ad.SetNotesParams = { instance_id: "id" };
  // @ts-expect-error — null never clears
  const nil: ad.SetNotesParams = { instance_id: "id", notes: null };
  // @ts-expect-error — undefined never clears
  const undef: ad.SetNotesParams = { instance_id: "id", notes: undefined };
  // @ts-expect-error — Notes is never stringified
  const numeric: ad.SetNotesParams = { instance_id: "id", notes: 1 };
  // @ts-expect-error — the target id is required
  const noID: ad.SetNotesParams = { notes: "text" };
  const fromTypes: Promise<import("../src/types.js").SetNotesResult> = result;
  void [exact, clear, missing, nil, undef, numeric, noID, fromTypes];
}
void _assertSetNotesTypes;

test("setNotes is inherited by public Client", () => {
  expect(typeof ad.Client.prototype.setNotes).toBe("function");
});

test("every catalog and TS-only error class, the factory, Client and resolveSystemBinary are exported", () => {
  const names = [
    ...loadErrNameCatalog(), ...TS_ONLY_ERROR_NAMES,
    "AgentDirectorError", "errorFromEnvelope", "Client", "resolveSystemBinary",
  ];
  for (const name of names) expect(typeof mod[name], name).toBe("function");
  expect(typeof ad.MIN_BINARY_VERSION).toBe("string");
});

test("DEV_SENTINEL_VERSION is the literal '0.0.0-dev' (SR-4.5)", () => {
  // Typecheck fails if the constant widens to `string`.
  const x: "0.0.0-dev" = ad.DEV_SENTINEL_VERSION;
  expect(x).toBe("0.0.0-dev");
});

// Typecheck: VersionResult.config_dir is a required string (SR-14.4); tsc reports an unused
// directive if it becomes optional, and an error if it is dropped.
function _assertVersionResultConfigDir(v: VersionResult): void {
  const _dir: string = v.config_dir;
  // @ts-expect-error — config_dir is required
  const _bad: VersionResult = { version: "1.0.0", commit: "abc" };
  void _dir;
  void _bad;
}
void _assertVersionResultConfigDir;

test("vendored-binary error classes are gone (SR-4.6)", () => {
  for (const name of ["ErrUnsupportedPlatform", "ErrPlatformPackageMissing", "ErrCliNotExecutable"]) {
    expect(mod[name], name).toBeUndefined();
  }
  // @ts-expect-error — removed in b.ue3
  void ad.ErrUnsupportedPlatform;
  // @ts-expect-error — removed in b.ue3
  void ad.ErrPlatformPackageMissing;
  // @ts-expect-error — removed in b.ue3
  void ad.ErrCliNotExecutable;
});

// Typecheck: SpawnParams.cwd is required; tsc reports an unused directive if it becomes optional.
function _assertSpawnParamsCwdIsRequired(): void {
  // @ts-expect-error — SpawnParams.cwd is required
  const _bad: SpawnParams = {};
  void _bad;
}
void _assertSpawnParamsCwdIsRequired;

// SR-1.4: rules belong to operator config, never caller parameters (reuse
// uses SpawnParams too). The existing export/golden checks pin the new error.
function _assertNoCallerRules(spawn: SpawnParams, template: MakeTemplateParams): void {
  // @ts-expect-error — no caller Rule Set path
  void spawn.droid_rules_path;
  // @ts-expect-error — no caller rules object
  void spawn.permissionRules;
  // @ts-expect-error — templates gain no Rule Set path
  void template.droid_rules_path;
  // @ts-expect-error — templates gain no rules object
  void template.permissionRules;
}
void _assertNoCallerRules;

// The root error exposes the same nullable, read-only envelope as the other catalog errors.
const settingDetails: Equal<ad.ErrAgentSettingRefused["errDetails"], Readonly<Record<string, unknown>> | null> = true;
void settingDetails;

// Typecheck (b.146 rule 15): decide's delivery is never fallen_back (decide refuses such a request with
// ErrRelayFallenBack), get's rows carry permission_requests arrays, Light Rows omit them, and get's singular
// permission_request is gone; tsc reports an unused directive if any of these loosens.
function _assertRelayDeliveryTypes(get: GetResult, row: ListRow, decided: DecideResult): void {
  // @ts-expect-error — decide never reports fallen_back
  const _bad: DecideResult["delivery"] = "fallen_back";
  const _reqs: PermissionRequestInfo[] = [...get.permission_requests];
  // @ts-expect-error — Light Rows omit permission_requests; use get/get-many
  void row.permission_requests;
  const _delivery: Delivery = decided.delivery;
  // @ts-expect-error — GetResult has permission_requests, not permission_request
  void get.permission_request;
  void _bad;
  void _reqs;
  void _delivery;
}
void _assertRelayDeliveryTypes;

// Typecheck (b.146 step 2c): get's rows carry unproven_requests, list's do not; every request carries its
// proof (proven_gone_at, proven_gone_how one of ProvenGoneHow, unproven_since); ErrDialogMaybeOpen's
// errDetails name the Spawn's state and its other unproven requests; tsc reports an unused directive if
// any of these loosens.
function _assertUnprovenTypes(get: GetResult, row: ListRow, info: PermissionRequestInfo, d: DialogMaybeOpenDetails): void {
  const _reqs: PermissionRequestInfo[] = [...get.unproven_requests, ...d.unproven_requests];
  // @ts-expect-error — list rows carry no unproven_requests (get only)
  void row.unproven_requests;
  const _how: ProvenGoneHow | null = info.proven_gone_how;
  // @ts-expect-error — proven_gone_how is one of tool_ran, tool_batch_end, turn_end, agent_gone
  const _bad: ProvenGoneHow = "delivered";
  const _times: (string | null)[] = [info.proven_gone_at, info.unproven_since, d.unproven_since];
  const _state: string = d.state;
  void _reqs;
  void _how;
  void _bad;
  void _times;
  void _state;
}
void _assertUnprovenTypes;

// Typecheck (b.5to, SR-5.1/2, SR-8.1): both exports carry the seven required fields;
// get and every get-many row require an array or explicit null when unknown.
function _assertOutstandingPromptTypes(prompt: OutstandingPrompt, root: RootOutstandingPrompt, info: PermissionRequestInfo,
  get: GetResult, many: GetManyResult): void {
  const fromRoot: OutstandingPrompt = root;
  const fromTypes: RootOutstandingPrompt = prompt;
  const fields: [string, "open" | "answered_may_still_show", string | null, string, string, string, PermissionRequestInfo | null] =
    [prompt.prompt_id, prompt.kind, prompt.subagent_id, prompt.tool_name, prompt.tool_input, prompt.requested_at, prompt.request];
  const open: OutstandingPrompt = { prompt_id: "prompt", kind: "open", subagent_id: "worker", tool_name: "Bash",
    tool_input: '{"command":"pwd"}', requested_at: "2026-11-23T12:00:00Z", request: info };
  const answered: RootOutstandingPrompt = { ...open, kind: "answered_may_still_show", subagent_id: null, request: null };
  const off: RootOutstandingPrompt = { ...open, request: null };
  const offMain: OutstandingPrompt = { ...off, subagent_id: null };
  const arrays: (OutstandingPrompt[] | null)[] = [get.outstanding_prompts, many.spawns[0]!.outstanding_prompts];
  const empty: GetResult["outstanding_prompts"] = [];
  const populated: GetManyResult["spawns"][number]["outstanding_prompts"] = [open, answered, off, offMain];
  // @ts-expect-error — null describes the whole unknown array, never an element
  const nullGetElement: GetResult["outstanding_prompts"] = [null];
  // @ts-expect-error — get-many inherits the same non-null prompt elements
  const nullManyElement: GetManyResult["spawns"][number]["outstanding_prompts"] = [null];
  // @ts-expect-error — invented kinds are not part of the public union
  const badKind: OutstandingPrompt["kind"] = "answered";
  // @ts-expect-error — subagent_id may be null
  const assumedSubagent: string = prompt.subagent_id;
  // @ts-expect-error — request may be null
  const assumedRequest: PermissionRequestInfo = prompt.request;
  // @ts-expect-error — tool_input is raw JSON text, never a parsed object
  const parsedInput: OutstandingPrompt["tool_input"] = { command: "pwd" };
  // @ts-expect-error — requested_at is a wire timestamp string
  const numericTime: OutstandingPrompt["requested_at"] = 0;
  // @ts-expect-error — get requires outstanding_prompts, even when empty
  const omittedGet: GetResult = {} as Omit<GetResult, "outstanding_prompts">;
  // @ts-expect-error — each get-many row requires outstanding_prompts too
  const omittedMany: GetManyResult["spawns"][number] = {} as Omit<GetManyResult["spawns"][number], "outstanding_prompts">;
  // D6: a busy Family Read on a stored relay-off Claude/Codex row is unknown.
  const nullGet: GetResult["outstanding_prompts"] = null;
  const nullMany: GetManyResult["spawns"][number]["outstanding_prompts"] = null;
  // @ts-expect-error — unknown is explicit null, never an omitted/undefined field
  const undefinedGet: GetResult["outstanding_prompts"] = undefined;
  // @ts-expect-error — each get-many entry also requires the field
  const undefinedMany: GetManyResult["spawns"][number]["outstanding_prompts"] = undefined;
  void [fromRoot, fromTypes, fields, arrays, empty, populated, badKind, assumedSubagent, assumedRequest,
    parsedInput, numericTime, omittedGet, omittedMany, nullGet, nullMany, undefinedGet, undefinedMany,
    nullGetElement, nullManyElement];
}
void _assertOutstandingPromptTypes;

// Typecheck (b.5to, D6): callers must narrow the unknown own array before using it.
function _assertOwnPromptNarrowing(get: GetResult, many: GetManyResult): void {
  // @ts-expect-error — get's own array can be unknown
  get.outstanding_prompts.map(prompt => prompt.tool_name);
  // @ts-expect-error — every get-many row can independently be unknown
  many.spawns[0]!.outstanding_prompts.map(prompt => prompt.tool_name);
  if (get.outstanding_prompts !== null) {
    const prompts: RootOutstandingPrompt[] = get.outstanding_prompts;
    const names: string[] = get.outstanding_prompts.map(prompt => prompt.tool_name);
    void [prompts, names];
  }
  for (const row of many.spawns) {
    if (row.outstanding_prompts === null) continue;
    const prompts: OutstandingPrompt[] = row.outstanding_prompts;
    const tokens: (string | null)[] = row.outstanding_prompts.map(prompt =>
      prompt.request === null ? null : prompt.request.request_token);
    void [prompts, tokens];
  }
}
void _assertOwnPromptNarrowing;

// Typecheck (b.5to, SR-6.2/6.7, SR-8.1): both marker exports require a count and
// owner array; list rows require a marker field, nullable when the Family is busy.
function _assertPromptMarkerTypes(marker: PromptMarker, root: RootPromptMarker, row: ListRow): void {
  const fromRoot: PromptMarker = root;
  const fromTypes: RootPromptMarker = marker;
  const fields: [number, string[]] = [marker.count, marker.owner_ids];
  const listed: PromptMarker | null = row.prompt_marker;
  const exact: Equal<ListRow["prompt_marker"], PromptMarker | null> = true;
  const zero: ListRow["prompt_marker"] = { count: 0, owner_ids: [] };
  // @ts-expect-error — count is required
  const noCount: PromptMarker = { owner_ids: [] };
  // @ts-expect-error — owner_ids is required, even when empty
  const noOwners: PromptMarker = { count: 0 };
  // @ts-expect-error — count is a number
  const badCount: PromptMarker["count"] = "1";
  // @ts-expect-error — owner_ids contains string instance IDs
  const badOwners: PromptMarker["owner_ids"] = [1];
  // @ts-expect-error — owner_ids is never null
  const nullOwners: PromptMarker["owner_ids"] = null;
  // @ts-expect-error — every list row requires its marker
  const omitted: ListRow = {} as Omit<ListRow, "prompt_marker">;
  // A busy Family is unknown; the required marker field accepts null.
  const nullMarker: ListRow["prompt_marker"] = null;
  void [fromRoot, fromTypes, fields, listed, exact, zero, noCount, noOwners, badCount, badOwners, nullOwners, omitted, nullMarker];
}
void _assertPromptMarkerTypes;

// SR-5.1/SR-8.1: both directions reject missing/extra keys and index signatures.
type Equal<A, B> = (<T>() => T extends A ? 1 : 2) extends
  (<T>() => T extends B ? 1 : 2) ? true : false;
type OptionalKeys<T> = { [K in keyof T]-?: {} extends Pick<T, K> ? K : never }[keyof T];
function _assertLightRowTypes(row: ListRow, get: GetResult, many: GetManyResult): void {
  const keys: Equal<keyof ListRow, "instance_id" | "state" | "displayed_state" | "parent_id" |
    "labels" | "agent" | "family_state" | "state_changed_at" | "integration_mode" | "prompt_marker"> = true;
  const optional: Equal<OptionalKeys<ListRow>, "parent_id" | "displayed_state" | "integration_mode"> = true;
  const retained: Equal<[
    ListRow["instance_id"], ListRow["state"], ListRow["displayed_state"], ListRow["parent_id"],
    ListRow["labels"], ListRow["agent"], ListRow["family_state"], ListRow["state_changed_at"], ListRow["integration_mode"],
  ], [string, string, "needs_intelligence" | "idle_screen" | undefined, string | undefined,
    Record<string, string>, string, "working" | "waiting", string, "pane_only" | undefined]> = true;
  // Marker presence, null and zero are pinned by _assertPromptMarkerTypes above.
  // @ts-expect-error — last_turn_errored is Full Row detail, including post-SRD drift b.cqr
  void row.last_turn_errored;
  // @ts-expect-error — readiness_unavailable is Full Row detail (b.qzj/main merge)
  void row.readiness_unavailable;
  const readiness: (string | undefined)[] = [get.readiness_unavailable, many.spawns[0]!.readiness_unavailable];
  void readiness;
  const errors: (boolean | null)[] = [get.last_turn_errored, many.spawns[0]!.last_turn_errored];
  const requests: PermissionRequestInfo[] = many.spawns[0]!.permission_requests;
  void [keys, optional, retained, errors, requests];
}
void _assertLightRowTypes;

// Typecheck (b.5to, SR-6.3/6.7, SR-8.1): Family entries extend the existing prompt
// shape at the same level; get and get-many require nullable Family fields.
function _assertFamilyPromptTypes(family: FamilyPrompt, root: RootFamilyPrompt, prompt: OutstandingPrompt,
  get: GetResult, many: GetManyResult): void {
  const fromRoot: FamilyPrompt = root;
  const fromTypes: RootFamilyPrompt = family;
  const inherited: OutstandingPrompt = family;
  const owner: string = family.instance_id;
  const flat: FamilyPrompt = { ...prompt, instance_id: "owner" };
  const off: RootFamilyPrompt = { ...flat, kind: "open", subagent_id: "worker", request: null };
  const offMain: FamilyPrompt = { ...off, subagent_id: null };
  const arrays: (FamilyPrompt[] | null)[] = [get.family_outstanding_prompts, many.spawns[0]!.family_outstanding_prompts];
  const empty: GetResult["family_outstanding_prompts"] = [];
  const populated: GetManyResult["spawns"][number]["family_outstanding_prompts"] = [flat, off, offMain];
  // @ts-expect-error — the owner's instance_id is required beside the prompt fields
  const noOwner: FamilyPrompt = prompt;
  // @ts-expect-error — owner identity is a string
  const badOwner: FamilyPrompt["instance_id"] = 1;
  // @ts-expect-error — owner identity is never null
  const nullOwner: FamilyPrompt["instance_id"] = null;
  // @ts-expect-error — get requires its Family array, even when empty
  const omittedGet: GetResult = {} as Omit<GetResult, "family_outstanding_prompts">;
  // @ts-expect-error — every get-many row requires its Family array too
  const omittedMany: GetManyResult["spawns"][number] = {} as Omit<GetManyResult["spawns"][number], "family_outstanding_prompts">;
  // A busy Family is unknown on get.
  const nullGet: GetResult["family_outstanding_prompts"] = null;
  // Each get-many entry can independently have an unknown busy Family.
  const nullMany: GetManyResult["spawns"][number]["family_outstanding_prompts"] = null;
  void [fromRoot, fromTypes, inherited, owner, arrays, empty, populated, noOwner, badOwner, nullOwner,
    omittedGet, omittedMany, nullGet, nullMany];
}
void _assertFamilyPromptTypes;

// Typecheck (SR-1.1, SR-2.1): agent is an optional string input on spawn and make-template and a required
// string on get's and list's rows; tsc reports an unused directive if any of these changes.
function _assertAgentTypes(get: GetResult, row: ListRow): void {
  const _spawn: SpawnParams = { cwd: "/ws", agent: "claude" };
  const _template: MakeTemplateParams = { name: "t", agent: "codex" };
  const _rows: string[] = [get.agent, row.agent];
  // @ts-expect-error — agent is a string, not a number
  const _bad: SpawnParams = { cwd: "/ws", agent: 1 };
  void _spawn;
  void _template;
  void _rows;
  void _bad;
}
void _assertAgentTypes;

function _assertFamilyTypes(status: StatusResult, get: GetResult, row: ListRow): void {
  const values: ("working" | "waiting")[] = [status.family_state, get.family_state, row.family_state];
  const waiting: StatusResult["family_state"] = "waiting";
  const working: GetResult["family_state"] = "working";
  const listed: ListRow["family_state"] = waiting;
  // @ts-expect-error — a terminal own state is not a family value
  const badStatus: StatusResult["family_state"] = "ended";
  // @ts-expect-error — family values are binary on get too
  const badGet: GetResult["family_state"] = "ask_user";
  // @ts-expect-error — family values are binary on each list row too
  const badList: ListRow["family_state"] = "pending";
  void [values, waiting, working, listed, badStatus, badGet, badList];
}
void _assertFamilyTypes;

// Typecheck (b.ob8): the availability values are a closed union on status/get,
// unchanged_minutes is a status/get detail only, and spawn's override takes a number or null.
// state stays a plain string (public-surface.test.ts), so its values are no union to pin here;
// b.zpv: displayed_state is an optional closed union of the Displayed States on every read result.
function _assertDisplayTypes(status: StatusResult, get: GetResult, row: ListRow): void {
  const availability: IdleScreenAvailability[] = [status.idle_screen_availability, get.idle_screen_availability];
  // @ts-expect-error — Light Rows omit availability detail
  void row.idle_screen_availability;
  const displayed: ("needs_intelligence" | "idle_screen" | undefined)[] = [status.displayed_state, get.displayed_state, row.displayed_state];
  const minutes: (number | undefined)[] = [status.unchanged_minutes, get.unchanged_minutes];
  const override: SpawnParams = { cwd: "/ws", idle_screen_timeout_seconds: null };
  // @ts-expect-error — availability is a capability outcome, never a state
  const badAvailability: IdleScreenAvailability = "idle_screen";
  // @ts-expect-error — displayed_state is a Displayed State, never a lifecycle state
  const badDisplayed: ListRow["displayed_state"] = "working";
  // @ts-expect-error — list rows carry displayed_state but no detail
  const listMinutes = row.unchanged_minutes;
  void [availability, displayed, minutes, override, badAvailability, badDisplayed, listMinutes];
}
void _assertDisplayTypes;

// Typecheck (SR-1.3, SR-1.4, SR-4.1, SR-5.4, SR-9.4): busy send's options are optional on the methods that
// take them, Send Mode is closed, a lookup's payload may be null and CantSendDetails requires its four fields.
function _assertBusySendTypes(client: ad.Client, force: GetForceResult, delivery: GetDeliveryResult): void {
  const sent: Promise<SendKeysResult> = client.sendKeys({ instance_id: "i", send_mode: "wait_turn", confirmed_delivery: false, caller_uuid: "u", force: false });
  const launches: [SpawnParams, ResumeParams, MakeTemplateParams] = [{ cwd: "/ws", confirm_from_transcripts: false },
    { instance_id: "i", send_mode: "steer_turn" }, { name: "t", confirmed_delivery: true }];
  const pause: PauseParams = { instance_id: "i", only_if_waiting: true };
  // @ts-expect-error — send_mode is wait_turn or steer_turn
  const badMode: SpawnParams = { cwd: "/ws", send_mode: "now" };
  // @ts-expect-error — get-force's payload is null unless found
  const forced: ForceResult = force.force_result;
  // @ts-expect-error — get-delivery's payload is null unless found
  const result: DeliveryResult = delivery.result;
  // @ts-expect-error — resend_safe and retry_with are required
  const details: CantSendDetails = { class: "cant_send", reason: "agent_not_covered" };
  void [sent, launches, pause, badMode, forced, result, details];
}
void _assertBusySendTypes;

// DeliverySetting is a separate, closed launch setting on all three params;
// the existing Delivery result type remains pinned above.
function _assertDeliverySettingTypes(setting: DeliverySetting, spawn: SpawnParams, resume: ResumeParams, template: MakeTemplateParams): void {
  const closed: "busy_send" | "typed" = setting;
  const values: DeliverySetting[] = ["busy_send", "typed"];
  const supplied: [SpawnParams, ResumeParams, MakeTemplateParams] = [
    { cwd: "/ws", delivery: setting }, { instance_id: "i", delivery: setting }, { name: "t", delivery: setting },
  ];
  const optional: (DeliverySetting | undefined)[] = [spawn.delivery, resume.delivery, template.delivery];
  // @ts-expect-error — DeliverySetting has exactly busy_send and typed
  const badSetting: DeliverySetting = "delivered";
  // @ts-expect-error — spawn cannot widen delivery to string
  const badSpawn: SpawnParams = { cwd: "/ws", delivery: "" };
  // @ts-expect-error — resume takes the launch setting, not a Delivery result
  const badResume: ResumeParams = { instance_id: "i", delivery: "delivered" };
  // @ts-expect-error — make-template takes the same two literals
  const badTemplate: MakeTemplateParams = { name: "t", delivery: "other" };
  void [closed, values, supplied, optional, badSetting, badSpawn, badResume, badTemplate];
}
void _assertDeliverySettingTypes;

// Typecheck (SR-4.1, SR-4.3; MI decision 10): a forced send's result carries its force_result, every
// force_result its carried_results, and a read's outcome may be running, with reason "".
function _assertForceTypes(sent: SendKeysResult, force: ForceResult): void {
  const attached: ForceResult | undefined = sent.force_result;
  const carried: DeliveryResult[] = force.carried_results;
  const running: ForceOutcome = "running";
  const unset: ForceReason = "";
  // @ts-expect-error — an outcome is one of the five
  const badOutcome: ForceOutcome = "admitted";
  // @ts-expect-error — carried_results is required
  const noResults: ForceResult = { force_id: "f", outcome: "refused", reason: "not_issued", started_at: "t", ended_at: null, carried_pairs: [] };
  void [attached, carried, running, unset, badOutcome, noResults];
}
void _assertForceTypes;

// Typecheck (SR-1.3, SR-5.1, SR-5.6): a send names its Message ID; an uncovered send's result stays {}, a
// covered one's is the Result with a string request_id; status/get's covered-only blocks are optional,
// Light Rows omit them, and their types are exported from the package root.
function _assertCoveredSendTypes(client: ad.Client, sent: SendKeysResult, got: GetResult, status: StatusResult, row: ListRow): void {
  const confirmed: Promise<SendKeysResult> = client.sendKeys({ instance_id: "i", text: "t", confirmed_delivery: true, caller_uuid: "u", delivery_request_id: "r" });
  const uncovered: SendKeysResult = {};
  const requestID: string | undefined = sent.request_id;
  const outcome: DeliveryResult["outcome"] = "partial_input_unconfirmed";
  const caps: DeliveryCapabilities | undefined = got.delivery_capabilities;
  const covered: [DeliveryModeLimits | undefined, AgentDefaults | undefined, DeliveryFacts | undefined, AgentDefaults | undefined] = [caps?.modes[0],
    got.agent_defaults, status.delivery, status.agent_defaults];
  // @ts-expect-error — Light Rows omit Agent Defaults; status/get retain them
  void row.agent_defaults;
  // @ts-expect-error — request_id is a string Message ID, never a number
  const numericID: SendKeysResult = { request_id: 1 };
  // @ts-expect-error — list rows carry no delivery block
  const listDelivery = row.delivery;
  void [confirmed, uncovered, requestID, outcome, covered, numericID, listDelivery];
}
void _assertCoveredSendTypes;

// Typecheck (SR-4.4, SR-4.5; E5 Main Agent decision 4): delivery_capabilities' force is null unless published,
// a state row's outcome is one a force call returns, and the Confirm From Transcripts capability is closed.
function _assertForceCapabilityTypes(caps: DeliveryCapabilities): void {
  const force: ForceCapability | null = caps.force;
  const states: ForceStateCapability[] | undefined = force?.states;
  const confirm: ConfirmFromTranscriptsCapability[] = [caps.confirm_from_transcripts_capability, "can_confirm", "not_needed", "cannot_confirm"];
  const reason: string = caps.confirm_from_transcripts_reason;
  // @ts-expect-error — force is null, never omitted, when unpublished
  const omitted: ForceCapability = caps.force;
  // @ts-expect-error — a state row never reads running
  const running: ForceStateCapability = { state: "idle", outcome: "running", reason: "" };
  // @ts-expect-error — the capability is one of the three codes
  const badConfirm: ConfirmFromTranscriptsCapability = "transcript_match";
  void [force, states, confirm, reason, omitted, running, badConfirm];
}
void _assertForceCapabilityTypes;

// Both names remain source-compatible and share the exact check records.
function _assertSweepAliases(client: ad.Client, result: SweepResult): void {
 const oldParams: FindMissingParams = { timeout_ms: 1 };
 const params: SweepParams = oldParams;
 const oldResult: FindMissingResult = result;
 const checks: SweepCheck[] = oldResult.checks;
 const canonical: Promise<SweepResult> = client.sweep(params);
 const optional: Promise<SweepResult> = client.sweep();
 const legacy: Promise<FindMissingResult> = client.findMissing(oldParams);
 void [checks, canonical, optional, legacy];
 // @ts-expect-error checks must be present, even when empty
 const missing: SweepResult = {count: 0, ids: [], unverified: 0, unverified_ids: [], unowned_sessions: []};
 void missing;
}
void _assertSweepAliases;

// PM2(b), t3.xis.ec.9e.du: the root-exported details require the full Result.
function _assertAcceptedForceFailedDetails(details: SendAcceptedForceFailedDetails): void {
  const result: DeliveryResult = details.result;
  // @ts-expect-error — accepted Result is required, never optional
  const missing: SendAcceptedForceFailedDetails = {};
  // @ts-expect-error — a partial Result cannot preserve acceptance
  const partial: SendAcceptedForceFailedDetails = { result: { class: "held" } };
  void [result, missing, partial];
}
void _assertAcceptedForceFailedDetails;

// b.rho: these compile-only checks also ensure the root re-exports the details.
function _assertRowVersionTypes(get: GetResult, many: GetManyResult, row: ListRow, status: StatusResult): void {
  const versions: number[] = [get.row_version, many.spawns[0]!.row_version];
  const send: ad.SendKeysParams = { instance_id: "id", key: "Escape", if_row_version: 0 };
  const kill: ad.KillParams = { instance_id: "id", if_row_version: 37 };
  const details: ad.RowChangedDetails = { row_version: 37, state: "working" };
  const exact: Equal<keyof ad.RowChangedDetails, "row_version" | "state"> = true;
  // @ts-expect-error — every full row requires row_version
  const omitted: GetResult = {} as Omit<GetResult, "row_version">;
  // @ts-expect-error — versions are integers on the wire, represented as numbers
  const text: ad.KillParams = { instance_id: "id", if_row_version: "37" };
  // @ts-expect-error — list stays light
  void row.row_version;
  // @ts-expect-error — status gains no row version
  void status.row_version;
  void [versions, send, kill, details, exact, omitted, text];
}
void _assertRowVersionTypes;

// b.nnp SR-1.8: both entry points and cause narrowing stay usable without
// depending on generated declarations as the oracle.
function _assertResumeFromTypes(client: ad.Client, details: ad.NotResumableDetails): void {
  const selected: import("../src/types.js").ResumeParams = { instance_id: "target", resume_from: "source" };
  const result: Promise<ad.ResumeResult> = client.resume(selected);
  const shared: ad.ResumeFromDetails = { resume_from: "source" };
  const mismatch: ad.ResumeFromMismatchDetails = { ...shared, differs: ["agent", "cwd", "account_folder"] };
  const entryPoints: [import("../src/types.js").ResumeFromDetails, import("../src/types.js").ResumeFromMismatchDetails,
    import("../src/types.js").NotResumableDetails] = [shared, mismatch, details];
  const sameExports: [Equal<ad.ResumeFromDetails, import("../src/types.js").ResumeFromDetails>,
    Equal<ad.ResumeFromMismatchDetails, import("../src/types.js").ResumeFromMismatchDetails>] = [true, true];
  const exact: Equal<keyof ad.ResumeFromMismatchDetails, "resume_from" | "differs"> = true;
  const assignable: ad.ResumeFromDetails = mismatch;
  const callerSource = { resume_from: "source" } satisfies ad.ResumeFromDetails;
  const callerMismatch = { resume_from: "source", differs: ["cwd"] } satisfies ad.ResumeFromMismatchDetails;
  const emptySource = { resume_from: "source", cause: "transcript_empty" } satisfies ad.ResumeFromDetails;
  // @ts-expect-error — mismatch refusals never carry a cause
  const mismatchCause = { resume_from: "source", differs: ["cwd"], cause: "transcript_empty" } satisfies ad.ResumeFromMismatchDetails;
  const optionalHolderSource: ad.SessionInUseDetails["resume_from"] = undefined;
  const holderSource: import("../src/types.js").SessionInUseDetails["resume_from"] = "source";
  const ordinary: ad.NotResumableDetails = { cause: "covering_version_unavailable", provider: "claude" };
  switch (details.cause) {
    case "covering_version_unavailable": {
      const provider: string = details.provider;
      // @ts-expect-error — ordinary runtime errors do not identify a Source
      void details.resume_from;
      void provider;
      break;
    }
    case "covering_version_lacks_resume_from": {
      const pair: [string, string] = [details.provider, details.resume_from];
      void pair;
      break;
    }
    case "resume_from_changed":
    case "resume_from_launch_not_gone": {
      const source: string = details.resume_from;
      // @ts-expect-error — these Source causes carry no provider
      void details.provider;
      void source;
      break;
    }
    default: { const exhaustive: never = details; void exhaustive; }
  }
  // @ts-expect-error — Source is a row ID string
  const badSource: ad.ResumeParams = { instance_id: "target", resume_from: 1 };
  // @ts-expect-error — mismatch never carries paths
  const pathLeak: ad.ResumeFromMismatchDetails = { ...mismatch, path: "/private" };
  // @ts-expect-error — differs is a closed set of part names
  const badPart: ad.ResumeFromMismatchDetails = { ...shared, differs: ["home"] };
  // @ts-expect-error — ordinary errors cannot carry Source attribution
  const attributedOrdinary: ad.NotResumableDetails = { ...ordinary, resume_from: "source" };
  // @ts-expect-error — changed Source has no provider
  const wrongProvider: ad.NotResumableDetails = { cause: "resume_from_changed", resume_from: "source", provider: "claude" };
  // @ts-expect-error — the capability refusal requires both provider and Source
  const noSource: ad.NotResumableDetails = { cause: "covering_version_lacks_resume_from", provider: "claude" };
  // @ts-expect-error — a Source launch refusal requires its Source
  const missingSource: ad.NotResumableDetails = { cause: "resume_from_launch_not_gone" };
  void [assignable, callerSource, callerMismatch, emptySource, mismatchCause];
  void [result, entryPoints, sameExports, exact, optionalHolderSource, holderSource, badSource, pathLeak, badPart,
    attributedOrdinary, wrongProvider, noSource, missingSource];
}
void _assertResumeFromTypes;
