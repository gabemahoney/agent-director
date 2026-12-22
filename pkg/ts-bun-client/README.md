# agent-director

TypeScript/Bun client for agent-director. `Client.create()` discovers the
installed binary and each verb call runs it as a subprocess. Native request
and proof fields have the declaration limits described under [sendKeys](#sendkeys).

## Install

```sh
bun add agent-director
```

Requires Bun >=1.0.21. The package contains JavaScript with no lifecycle
scripts, optional platform dependencies or bundled binary. Installing with
`bun add --ignore-scripts agent-director` gives identical functionality.

Install the binary separately using the [install guide](../../docs/install.md).
`Client.create()` finds it at the standard install path or on `$PATH`;
its version must meet the [client floor](#minimum-required-cli-binary-version).

## Supported platforms

See [Requirements](../../docs/install.md#requirements) for supported binary
platforms. Package installation alone does not establish platform support.

## Quick start

`using` block (preferred):

```ts
using client = await Client.create({});
const v = await client.version({});
console.log(v.version);
```

The `version` result is `{ version, commit, config_dir }`; `config_dir` is the
directory the CLI keeps its files in, `~/.config/agent-director` (unexpanded).

Explicit `try/finally` (portable fallback):

```ts
const client = await Client.create({});
try {
  const v = await client.version({});
  console.log(v.version);
} finally {
  client.close();
}
```

All `ClientOptions` fields are optional. Omitted store, home and tmux options
use the binary's configuration and defaults. The `using` form calls
`client.close()` at block exit; TypeScript projects need
`"lib": ["ESNext.Disposable"]`.

- `storePath`: store path.
- `home`: home used for configuration and path expansion; must resolve to a
  nonempty absolute path under the [HOME rules](../../docs/caller-contract.md#cli-arguments).
- `tmuxCommand`: tmux executable.
- `createIfMissing`: defaults to true; create the store on its first use.
  False leaves an absent store uncreated and returns `ErrStoreOpen`.
  Calls such as `version` that do not open the store are unaffected.
- `callTimeoutMs`: defaults to 60,000 ms per subprocess call. Allow enough
  time for configured pause waits, input delivery and reply overhead.

Paths are forwarded verbatim. In `storePath`, the binary expands bare `~`
and leading `~/` against `home` when set, otherwise `HOME`, never the passwd
home. See the [store-path rules](../../docs/caller-contract.md#cli-arguments)
for directory opens and unsupported `~user` forms. It applies `home` before
expanding `storePath` or `tmuxCommand`. Environment refusals and timeout handling are in the
[caller contract](../../docs/caller-contract.md#caller-contract); a timeout
does not prove the operation stopped.

For spawning under another home or store, use
[Permissions](../../docs/permissions.md#one-spawn-under-another-home-or-store).

## Verb examples

A call that carries an old name of a renamed key (on any verb) throws
`ErrInvalidFlags` before the client starts any process; its description names
the new key.

### spawn

Launch a tracked agent in a new tmux session. A spawn names its agent, `"claude"`, `"codex"` or `"cursor"` (case-sensitive), in `agent` or through its template; with neither it throws `ErrAgentMissing`. An empty `agent` counts as not given.

An explicit `instance_id` cannot contain ASCII control bytes (`0x00`–`0x1f`
or `0x7f`). Each `extra_env` key must be nonempty with no `=` or NUL;
reserved keys and account selection are covered by
[Settings](../../docs/settings.md#templates-and-per-call-merge).

`SpawnParams`, `ResumeParams` and `MakeTemplateParams` each accept
`delivery?: DeliverySetting`. The exported `DeliverySetting` union is
`"busy_send" | "typed"`; omitted or `undefined` is not sent. The existing
`Delivery` type remains a permission request's delivery state.
Values, precedence, switches and refusals are in
[Delivery Setting](../../docs/caller-contract.md#delivery-setting).
`ErrDeliveryMissing` and `ErrDeliveryUnsupported` are exported error classes.

```ts
const result = await client.spawn({ cwd: "~/my-project", agent: "claude", delivery: "busy_send" });
console.log(result.instance_id);
```

The `SpawnResult` has `instance_id`, `pre_trust` and optional
`dropped_args?: string[]`. On a switching reuse, `dropped_args` contains
removed original argument tokens in argv order; it is omitted when empty.
The switch starts fresh and resumes nothing. Selector lists and reporting
rules are in the
[caller contract](../../docs/caller-contract.md#spawn-and-template-input-refusals).

`pre_trust` uses the existing `"ok"`, `"skipped"` and `"failed"` values.
Cursor reports `"failed"` for unsupported pre-trust or `"skipped"` for its saved
opt-out, never a validated `"ok"`; see
[Cursor launch settings](../../docs/settings.md#cursor-launch-settings).

`idle_screen_timeout_seconds` gives the row its own `idle_screen` timeout in
whole seconds (`0`, `null` or omitted for none); its range and lifecycle are
in [Configuration](../../docs/configuration.md#idle-screen-timeout-state).

`send_mode` and `confirmed_delivery` (Agent Defaults) and the experimental
[`confirm_from_transcripts`](../../docs/caller-contract.md#confirm-from-transcripts)
come from `AgentDefaultParams`, which `SpawnParams`,
`ResumeParams` and `MakeTemplateParams` extend. Confirm From Transcripts relies
on agent internals with no published contract and may change without notice;
changes to this setting or its reports are not breaking changes.
An omitted or `undefined`
field is not sent; any value, `false` included, is. They apply only to Covered
Agents; a new launch busy send does not cover rejects with `ErrCantSend`. See
[Busy-send options](../../docs/caller-contract.md#busy-send-options).

`SpawnParams.notes?: string` supplies optional caller text.
Plain text any caller and the agent can read: never store secrets.
See [Notes](../../docs/caller-contract.md#notes).

`reuse_finished: true` starts a fresh conversation on a finished id.
Life rules are in [Usage](../../docs/usage.md#naming-the-agent).
Cursor startup, argument refusals and asynchronous failures are covered by
[Cursor operation boundaries](../../docs/caller-contract.md#cursor-operation-boundaries).

### resume

Ordinary `resume({ instance_id: id, delivery: "busy_send" })` continues a
finished Claude row's current session. Other agents omit `delivery`.
For Claude Resume From:

```ts
const result = await client.resume({
  instance_id: "agent-target",
  resume_from: "agent-source",
  delivery: "busy_send",
});
console.log(result.instance_id);
```

`ResumeParams.resume_from?: string` names a Source agent ID in the same
store, never a session ID. Omitted, empty or equal to `instance_id` means
ordinary resume. The Target keeps its ID, saved launch settings and resume
options, adopts the Source's current session and transcript, and continues
that session on later ordinary resumes. Delivery comes from this call or the
Target's recorded Template. See [Pause and resume](../../docs/usage.md#pause-and-resume)
for replay and session-history rules and the
[caller contract](../../docs/caller-contract.md#launch-end-resume-and-reuse)
for effects and Source sharing.

`resume_from` requires binary **0.22.0**; the general client compatibility
floor remains **0.12.0** and does not negotiate this feature. See
[Transcript recovery](../../docs/caller-contract.md#transcript-recovery)
for comparisons, Adoption Refusals and recovery.

`ResumeParams.allow?: string[]` is an optional Claude permission list,
independent of `AgentDefaultParams`. See
[permission meaning and lifetime](../../docs/permissions.md#the-three-arrays)
and [input refusals](../../docs/caller-contract.md#spawn-and-template-input-refusals).

### setNotes

`setNotes(SetNotesParams)` takes required `instance_id: string` and
`notes: string`, with empty text clearing Notes. It returns
`Promise<SetNotesResult>` with `instance_id: string`.
Plain text any caller and the agent can read: never store secrets.
See [Notes](../../docs/caller-contract.md#notes) for shared rules and recovery.

### status

Get the current lifecycle state of a Spawn.

`status`, `get`, `getMany`, `list` and `sweep` (also `findMissing`) share
[bounded recovery](../../docs/caller-contract.md#bounded-recovery-on-state-reads).
Single-row reads check only that row; read success does not confirm every write.

```ts
const result = await client.status({ instance_id: "<id>" });
console.log(result.state);
```

`get`, each `getMany` row and `status` expose `failure_reason: string | null`;
`list` omits it. Claude Code and Codex always return `null`. See
[Failure reasons](../../docs/caller-contract.md#failure-reasons) for recording
support and behaviour.

`StatusResult`, `GetResult` and each `ListRow` carry:

- `family_state: "working" | "waiting"`; see
  [Family state](../../docs/usage.md#family-state) and
  [Family reporting limits](../../docs/caller-contract.md#family-reporting-limits).
- Optional `displayed_state`: `"idle_screen"` or the defined-but-unused
  `"needs_intelligence"`. Test this field, not `state`, for a display.

`StatusResult` and `GetResult` also carry:

- Optional `readiness_unavailable?: string`, a reason for the current
  raw-pending Codex Start: `executable_unavailable` or `resume_goal`, with other
  values allowed, including `version_unqualified` on retained Start records.
  Omitted without a record reason. See the
  [startup contract](../../docs/caller-contract.md#pending-rows-and-startup-screens)
  for its meaning and handoff action.
- `process_liveness: ProcessLiveness` (`"alive" | "exited" | "unknown"`).
- `confirmations: Confirmations`: exactly `state`, `process_liveness` and
  `displayed_state`. Each `Confirmation` has non-null `status`
  (`ConfirmationStatus`) and nullable `confirmed_at`, `source`
  (`ConfirmationSource`), `checked_at` and `reason` (`ConfirmationReason`).
  All five keys are present; see [Confirmations](../../docs/caller-contract.md#confirmations).
- `idle_screen_availability: IdleScreenAvailability`: `"available"` for
  Claude/Codex, `"unavailable"` for Cursor and pane-only agents.

`StatusResult` and `GetResult` also carry display detail, `since` and
`unchanged_minutes`; `StatusResult` adds `tmux_session_name`. Non-applicable
display keys are absent, never null (`result.displayed_state !== undefined`).
See [Displayed states](../../docs/caller-contract.md#needs-intelligence-and-idle-screen-rows).
`GetResult` and `ListRow`, but not `StatusResult`, carry
`state_changed_at: string`; see [State change time](../../docs/caller-contract.md#state-change-time).

`GetResult` (including each found `getMany` row) carries required
`notes: string | null`. Empty text means no Notes; null means unread this
time (store busy or no Notes reader): read again. Any other Notes read
failure fails the call. `StatusResult` and `ListRow` omit it.
Plain text any caller and the agent can read: never store secrets.
See [Notes](../../docs/caller-contract.md#notes).

`GetResult` (including each found `getMany` row) also carries
`last_turn_errored: boolean | null`, always present; `StatusResult` and
`ListRow` omit it.
See [Codex turn errors](../../docs/caller-contract.md#a-codex-turn-that-ends-in-an-error)
for observation semantics and the ordinary-send hold.

State and family settling use the binary's
[`[state] settle_ms`](../../docs/configuration.md#settle-time-state).
Commands judge live state, which may differ from the reported state.

`GetResult` also carries `transcript_status` (`"present"`, `"never_written"`,
`"rotated"` or `"no_session"`) and `prior_sessions: PriorSession[]` (never null).
Each archived session has string `session_id`, `jsonl_path` (possibly empty)
and `recorded_at` (RFC3339) fields. These are the current life's history,
newest first, excluding the current session, for inspection only.

### getMany

Only `get`'s `GetResult` and each found `getMany` row carry the required
`outstanding_prompts: OutstandingPrompt[] | null`.
`OutstandingPrompt` is exported from the package root and types module:

| Field | Type and meaning |
|---|---|
| `prompt_id` | `string`; opaque identity, stable across reads, for equality comparisons only. |
| `kind` | `"open" \| "answered_may_still_show"`. |
| `subagent_id` | `string \| null`; reported Native Subagent ID. |
| `tool_name` | `string`; supplied tool name. |
| `tool_input` | `string`; raw JSON text, not a nested object. |
| `requested_at` | `string`; RFC3339 time when recorded. |
| `request` | `PermissionRequestInfo \| null`; the full recorded request with its token, null for tokenless Claude/Codex relay-off prompts. |

Entries are oldest first by `requested_at`, then entries with a `request`
before tokenless entries, then record order within each group, for determinism
rather than chronology. Each own nested `request` equals the matching
element of the same row's `unproven_requests`, including delivery facts
and `hook_gone_at`.
Those rows also carry required
`family_outstanding_prompts: FamilyPrompt[] | null`. `FamilyPrompt`, exported
from the root and types module, extends the shape above with owning
`instance_id: string`. Entries are ordered by `requested_at`, owner ID,
then the same record-order tie-break as own prompts. The summary is a later
reading than own prompts with recorded requests and can differ; its nested requests report
stored `hook_gone_at` without recording fallback for descendants. Own
tokenless entries come from this full Family reading and stay `open` with
no request token.

An empty array means no known counted prompt; null means unknown. See
[Outstanding Prompts](../../docs/permissions.md#outstanding-prompts) for
meanings and coverage, and the
[caller contract](../../docs/caller-contract.md#permission-relay) for
answering, minimum serving-binary version, busy-read behavior and failed reads.
Prompt reports follow raw eligibility without a settle delay; a settled
`state` or `family_state` of `waiting` does not empty them.

`get` and each found `getMany` row expose `busy_send`; covered rows also
include `agent_defaults`, `delivery` and `delivery_capabilities`. `status`
has defaults and delivery facts. For these details on IDs selected by `list`,
use `getMany`. Reads can
[notify a covered-Claude wake after confirmed turn recovery](../../docs/caller-contract.md#lost-end-of-turn-reports);
only the owned callback delivers.
See [Busy-send coverage](../../docs/caller-contract.md#busy-send-coverage).
`delivery_capabilities.force` is a `ForceCapability | null` whose `states`
are `ForceStateCapability` rows
([Claude Code force capability](../../docs/caller-contract.md#claude-code-force-capability)).
`confirm_from_transcripts_capability` is a `ConfirmFromTranscriptsCapability`,
with `confirm_from_transcripts_reason`
([Confirm From Transcripts](../../docs/caller-contract.md#confirm-from-transcripts)).

```ts
const result = await client.getMany({ instance_ids: ["agent-a", "agent-b"] });
for (const row of result.spawns) {
  console.log(row.instance_id, row.state);
}
console.log(result.not_found);
```

Returns `GetManyResult`; each `spawns` element is `get`'s `GetResult`, with
the fields and guarantees described here. Ordering, the Id Cap and read
failures are defined in the
[caller contract](../../docs/caller-contract.md#reading-many-agents).

Before running anything, the client refuses with `ErrInvalidFlags` an ID
equal to `--store-path`, `--home`, `--tmux-command` or `--create-if-missing`,
starting with one of them followed by `=`, or containing a NUL byte. The
error names its 1-based position.

### list

Query Spawns with optional filters. `limit` is nonnegative; 0 or omitted means
no cap.

`ListResult.spawns` contains Light Rows with only the fields and presence rules
in [Reading many agents](../../docs/caller-contract.md#reading-many-agents).
Read any other field with `client.getMany` (`get-many`) on only the IDs needed,
in calls of at most `[get_many] id_cap` IDs, or `client.get` for one ID.

```ts
const result = await client.list({ state: ["waiting"] });
for (const spawn of result.spawns) {
  console.log(spawn.instance_id, spawn.state, spawn.agent);
}
```

Each row's `agent` names the agent it runs.
A `state` filter keeps a row whose `state` or `displayed_state` is one of its
values, before any `limit`, so `["working"]` keeps a working row that shows
`"idle_screen"`. Filters and limit select stored IDs before recovery checks.
The result keeps those IDs even if refreshed values no longer match; it does
not refill slots or add newly matching rows. Recovery and family freshness
follow the [caller contract](../../docs/caller-contract.md#bounded-recovery-on-state-reads).

Each row carries required `prompt_marker: PromptMarker | null`.
`PromptMarker` is exported from the root and types module, with
`count: number` and `owner_ids: string[]`. It counts distinct Family prompts,
listing each owner once by its oldest counted `requested_at`, then owner ID.
The empty marker has count 0 and `[]` owners; null means the Family Read was
busy, so read again. Filters and limit do not shrink returned rows' Families.
The marker carries no prompt detail; list adds no full prompt arrays. Use the
[two-call procedure](../../docs/caller-contract.md#permission-relay) for
summaries. Neither `get` nor `getMany` carries the marker; `status` carries
no prompt fields.

### listSubagents

Read the subagent records across launches of one agent's current life, and
whether the agent is tracked. `subagent_id` is unique among the returned
records; earlier-life records remain stored but are hidden. See
[visibility and retention](../../docs/usage.md#read-an-agents-subagent-records).

```ts
const result = await client.listSubagents({ instance_id: "<id>" });
console.log(result.tracked);
for (const sub of result.subagents) {
  console.log(sub.subagent_id, sub.state, sub.subagent_type ?? "unknown type");
}
```

`subagents` is never null; an unknown field is `null`, and times are RFC 3339
UTC strings. Agent support, `tracked`, field values and retention are defined
in [Read an agent's subagent records](../../docs/usage.md#read-an-agents-subagent-records).

### sendKeys

Covered Claude defaults to Wait Turn and unconfirmed delivery. A resume without
a delivery switch carries the Target's Held Messages into the selected
conversation without replaying startup input. See
[Agent Defaults](../../docs/caller-contract.md#agent-defaults) and
[resume and switching](../../docs/caller-contract.md#launch-end-resume-and-reuse).

Behavior follows `get`/`getMany`'s `busy_send`. Covered Claude stores an
ordinary Message byte for byte. CR is refused; empty text and raw-key
parameters are malformed. `allow_pending` changes nothing. Permission and
dialog boundaries hold accepted Messages; they never become pane answers.
An accepted send resolves with its Result, never `ErrSubmissionUnconfirmed`,
except that a force-step error rejects with `ErrSendAcceptedForceFailed`;
the accepted Result is in `errDetails` (see [Errors](#errors)).

`SendKeysParams.delivery_request_id` supplies the Message ID, and
`SendKeysResult` extends `Partial<DeliveryResult>`. For a confirmed Wait Turn
Message, keep a caller-supplied pair:

```ts
const caller_uuid = "7af00f9e-f42d-4a24-9cc1-c9697d17c261";
const delivery_request_id = "review-1";
const sent = await client.sendKeys({
  instance_id: "<id>",
  text: "review the project entry points",
  send_mode: "wait_turn",
  confirmed_delivery: true,
  caller_uuid,
  delivery_request_id,
});
console.log(sent.class, sent.final);
const lookup = await client.getDelivery({ caller_uuid, delivery_request_id });
if (lookup.result) console.log(lookup.lookup, lookup.result.class, lookup.result.final);
```

Default unconfirmed sends have no identity or lookup. See
[Covered sends](../../docs/caller-contract.md#covered-sends) and
[Message Results](../../docs/caller-contract.md#message-results) for safe repeats
and Result handling.

Typed Claude and uncovered Codex, Cursor and pane-only agents use native and
manual input. CR is stripped and one Enter appended unless `no_enter`; empty
text sends Enter only and `key` sends one key alone. Use `expect_pane_sha256` only after
judging that exact `readPane` screen, with matching `n_lines`. Supported native
Codex input returns receipt fields; fallback/manual success returns `{}`.
Ordinary Codex fallback first read as `waiting` observes turn-start evidence
for up to 20 s, for first and later sends; missing proof returns
`ErrSubmissionUnconfirmed`. Waiting manual sends keep their transport-only result.
Their `ErrSubmissionUnconfirmed` details require runtime value checks. See
[Ordinary text submission](../../docs/caller-contract.md#ordinary-text-submission),
[Manual input ownership](../../docs/caller-contract.md#manual-input-ownership)
and [Cursor input outcomes](../../docs/caller-contract.md#cursor-input-outcomes).
For uncovered startup input, `allow_pending: true` preserves all other guards.

`send_mode` (`SendMode`), `confirmed_delivery`, `caller_uuid` and `force`
follow the same rule as spawn's Agent Defaults: omitted or `undefined` is not
sent, and any value, `false` included, is. They apply only to Covered Agents;
when the target's current launch is not covered, a call naming one rejects
with `ErrCantSend` and sends nothing. See [Busy-send options](../../docs/caller-contract.md#busy-send-options).

With `force: true`, an accepted send also forces the agent's Held Messages,
as [forceDelivery](#forcedelivery-getforce-and-getdelivery) does, taking up to
about 15 seconds; its result adds that attempt as `force_result`, which is
absent for any other send. On `ErrSendAcceptedForceFailed`, follow
[Stored force attempts](../../docs/caller-contract.md#stored-force-attempts)
without resending the Message as new.

### readPane

Read the last N lines of the agent's own pane. `n_lines` is nonnegative;
0 or omitted selects 25 lines.

```ts
const result = await client.readPane({ instance_id: "<id>", n_lines: 50 });
console.log(result.pane, result.pane_sha256);
```

`pane_sha256` is the SHA-256 of exactly the bytes of `pane`; pass it back as
`sendKeys`' or `recordPaneAnswer`'s `expect_pane_sha256`, with the same
`n_lines`, when you act on what this pane shows. Use the default ANSI-stripped
read for this guard; the hash of an `ansi: true` read never matches.

`readPane` has no state guard — it works on `pending`, `ended`, and `missing`
rows as well as live ones. The `allow_pending` flag is accepted for symmetry
with `sendKeys` but has no behavioral effect.

---

### kill

End the agent of a live Spawn's current launch (`pending` included). `kill`
resolves only once the agent process is gone, and returns `{ kill_sent }`:
`true` when a kill was sent to the agent's pane or its session, `false` when
none was. On a finished Spawn (`ended` or `missing`) `kill` is a no-op that
resolves with `kill_sent: false`; that is not verification that the agent
exited. `kill` never changes the row's state: a state read or `sweep` marks it
once its agent process is gone.

```ts
const { kill_sent } = await client.kill({ instance_id: "<id>" });
console.log(kill_sent);
```

Errors include `ErrTmuxKillFailed`, `ErrTmuxUnresponsive`,
`ErrTmuxSessionConflict`, `ErrTmuxNotAvailable` and `ErrSpawnNotFound`.
Handling and the live-row sequence are in the
[caller contract](../../docs/caller-contract.md#caller-contract).

### sweep

`client.sweep()` returns `Promise<SweepResult>` for one bounded all-agent pass.
`checks: SweepCheck[]` carries values, three confirmation records and independent
`completion`/`reason` for each identity live at selection. Legacy counters and
`unowned_sessions: UnownedSession[]` share the result. See
[Sweep results](../../docs/caller-contract.md#sweep-results) for membership,
scan scope, ordering, coverage and failure handling.

`findMissing()` remains supported and invokes the CLI's `find-missing` alias;
`sweep()` invokes `sweep`. `SweepParams`, `SweepResult`, `SweepCheck` and
`UnownedSession` are exported alongside the retained `FindMissingParams` and `FindMissingResult`
types. Both parameter types accept `timeout_ms` but ignore it: neither command
receives that flag. `callTimeoutMs` bounds the transport call; timeout proves
neither rollback nor completion and need not return partial checks.

### pause

For covered Claude, `pause` is keyless in any live state, preserves Held
Messages for resume, and refuses with structured `NotPausableDetails`. See
[keyless pause](../../docs/caller-contract.md#keyless-pause-of-a-covered-agent).
For busy uncovered Codex, it uses [keyless signal pause](../../docs/caller-contract.md#keyless-pause-of-busy-uncovered-codex)
and the same `NotPausableDetails` on shutdown refusal.
For waiting uncovered agents, typed Claude included, it types `/exit` and waits
within `pause.timeout_seconds`; see
[pause outcomes](../../docs/caller-contract.md#when-pause-cannot-confirm-exit).
A finished Spawn is a no-op, unless a
[pause claim](../../docs/caller-contract.md#standing-pause-claims) still stands
or `only_if_waiting` is refused below. Codex exit handling is defined in the
[caller contract](../../docs/caller-contract.md#when-a-codex-agent-exits).

```ts
await client.pause({ instance_id: "<id>" });
```

`pause` takes no pane hash. On waiting uncovered agents it shares plain `sendKeys` permission and input
guards; see [Permission relay](../../docs/caller-contract.md#permission-relay)
and [Manual input ownership](../../docs/caller-contract.md#manual-input-ownership).

For `ErrPauseTimeout`, `errDetails` has the exported `PauseTimeoutDetails`
shape. Its fields and handling are defined in
[When pause cannot confirm exit](../../docs/caller-contract.md#when-pause-cannot-confirm-exit).

`only_if_waiting: true` ends a Covered Agent only if it is waiting with no
turn pending, else rejects with `ErrSpawnNotPausable` whose
`errDetails` is a `NotPausableDetails` with `cause` `"not_waiting"`, the raw
state in `observed_state`, or `"turn_pending"`; nothing is changed. When the
row's current launch is not covered, `true` rejects with `ErrSpawnNotPausable`
in any row state, finished included, `cause` `"agent_not_covered"`; nothing
is ended. `signal_sent` is optional, absent when not known or not applicable.
`false` or omitted is the pause above. Causes, retries, standing claims and
limits are in
[Pause only if waiting](../../docs/caller-contract.md#pause-only-if-waiting).

### makeTemplate

Save a reusable spawn preset. Pass `agent` to bake in the template's agent; a template with `agent_args` needs one. Pass `overwrite: true` to atomically replace an existing template; omit the field to keep the default rejection on collision.

Cursor templates use the same argument validation as `spawn` and can throw
`ErrSpawnDeniedFlag` before writing. Supported arguments and asynchronous mode
configuration failures are in
[Cursor operation boundaries](../../docs/caller-contract.md#cursor-operation-boundaries).
Argument replacement, including TypeScript's empty-list omission, is defined in
[Settings](../../docs/settings.md#the-agent-and-its-arguments).
[Agent Defaults](#spawn) follow the
[coverage and template rules](../../docs/caller-contract.md#busy-send-options).

```ts
await client.makeTemplate({ name: "dev", cwd: "/repos/widget", agent: "claude", delivery: "busy_send", overwrite: true });
```

### forceDelivery, getForce and getDelivery

`forceDelivery` forces a Covered Agent's Held Messages and takes up to about
15 seconds to resolve, so keep `callTimeoutMs` above that. Keep the
`force_id` to read the attempt again:

```ts
const { force_result } = await client.forceDelivery({ instance_id: "<id>" });
console.log(force_result.outcome, force_result.reason, force_result.carried_results.length);
const read = await client.getForce({ force_id: force_result.force_id });
console.log(read.lookup, read.force_result?.outcome);
```

`forceDelivery` resolves with `force_result` (`ForceResult`): `outcome`
(`ForceOutcome`), `reason` (`ForceReason`), `started_at`, `ended_at` (null
while pending), `carried_pairs` and `carried_results` (`DeliveryResult[]`).
Outcomes, reasons and errors are in
[Stored force attempts](../../docs/caller-contract.md#stored-force-attempts).

`getForce({ force_id })` and
`getDelivery({ caller_uuid, delivery_request_id })` resolve with `lookup`
(`Lookup`: `"found"`, `"unknown"` or `"retention_expired"`) and
`force_result: ForceResult | null` or `result: DeliveryResult | null`, null
unless `"found"`. A read's `outcome`, there or in `delivery.force` on `get`,
`getMany` and `status`, may also be `"running"`, with `reason` `""`, while the
attempt's call has not returned. A store failure rejects; it never resolves `"unknown"`. See
[Durable lookups](../../docs/caller-contract.md#durable-lookups).

### decide

Answer a relayed permission request of a Spawn launched with
`relay_mode: "on"`. `decide` records the verdict, waits at most 1 s for
relay acknowledgement, and resolves with the request's
`delivery`.

```ts
const result = await client.decide({
  instance_id: "<id>",
  request_token: "<token>",
  decision: "allow",
  max_wait_ms: 2000, // at most your deadline minus 1 s
});
if (result.delivery === "not_confirmed") {
  const later = await client.getPermission({ request_token: "<token>" });
  console.log(later.delivery, later.confirm_by);
}
```

Read `delivery` (`"delivered"` or `"not_confirmed"`), not the recorded
`decision`. `getPermission` exposes subsequent delivery (also `"fallen_back"`)
and `confirm_by`. `max_wait_ms` bounds the whole call
and has no default; it must be nonnegative and at most your deadline minus 1 s.
The [caller contract](../../docs/caller-contract.md#permission-relay) owns
confirmation, timing, refusal and closed-request handling.

Discover prompts through `list` markers and `getMany` summaries, or own
`outstanding_prompts`. For entries with a non-null `request`, use `request.request_token`
and the summary entry's owning `instance_id` (the containing row's ID for
own prompts) wherever required. Tokenless Claude/Codex relay-off entries have `request: null` and
need the owner's pane inspected; follow the
[caller procedure](../../docs/caller-contract.md#permission-relay).
`permission_requests` on `get` and `getMany` remains limited to unanswered requests while
the raw state is `check_permission`. Use `getPermission` to follow known
tokens after they leave those lists. Prompt presence grants no response authority.
Cursor uses the same fields for permissions and blocking plans, with
`hook_alive: null`; see [Cursor permissions](../../docs/permissions.md#cursor-spawns).

`decision_reason` is `"operator"`, `"timeout"`, `"find_missing"`, `"ended"`,
`"pane"`, `"pane_outside"` or `"tool_ran"`. Read the verdict from `decision`,
not its reason. `proven_gone_at` and `proven_gone_how` (`ProvenGoneHow`:
`"tool_ran"`, `"tool_batch_end"`, `"turn_end"` or `"agent_gone"`) describe dialog
proof;
`get.unproven_requests` lists remaining holds with `unproven_since`.
Delivery and pane-answer records are not dialog proof. The field meanings
are in [Permissions](../../docs/permissions.md#delivery).

### Answering a request at the pane

For covered Claude use [direct tmux and outside-answer recording](../../docs/permissions.md#answering-at-the-pane).
On uncovered agents, `sendKeys` with a `request_token` answers a request at the pane.
The [caller contract](../../docs/caller-contract.md#permission-relay) owns
when to use a pane answer and how to judge the screen. Example:

```ts
const seen = await client.readPane({ instance_id: "<id>" });
// having looked at seen.pane, the caller picks the key and the verdict it gives
await client.sendKeys({
  instance_id: "<id>",
  request_token: "<token>",
  as: "deny",
  key: "<key>",
  expect_pane_sha256: seen.pane_sha256,
});
```

It sends exactly that key and no Enter, then records the request
`pane_answer` `"sent"` with `decision` your `as` and `decision_reason`
`"pane"`. `as`, `key` and `expect_pane_sha256` are required.
Pane-answer calls cannot include `text`.
An `ErrInternal` whose `errDetails` is a `PaneKeySentDetails`
(`key_sent` `true`) means the key was sent but not recorded; hash use and
recovery are in the [caller contract](../../docs/caller-contract.md#permission-relay).
`recordPaneAnswer` records an answer made outside agent-director and types
nothing:

```ts
try {
  await client.recordPaneAnswer({
    request_token: "<token>",
    as: "unknown",
    expect_pane_sha256: "<pane_sha256>",
  });
} catch (e) {
  if (e instanceof ErrClaimTooSoon) {
    // errDetails is a ClaimTooSoonDetails here.
    console.log("retry at", e.errDetails?.["not_before"]);
  } else {
    throw e;
  }
}
```

`as` is `"allow"`, `"deny"` or `"unknown"`; use `"unknown"` when the answer
was not seen. `recordPaneAnswer` requires a valid `expect_pane_sha256`.
`ErrPaneChanged`, `ErrPaneAnswerInProgress`, `ErrClaimTooSoon` and
`ErrDialogMaybeOpen` carry structured facts in `errDetails`.
`recordPaneAnswer` types nothing; `sendKeys` with a request token sends one
key and records it. Delivery does not prove the dialog gone. See
[Permissions](../../docs/permissions.md) and the
[caller contract](../../docs/caller-contract.md#permission-relay) for the
complete pane-answer and held-agent procedures.

## Consumption

The supported consumption mode is Bun-runtime ESM:

```ts
import { Client } from "agent-director";
```

Bundling without support for module-relative resource resolution is unsupported.
Use the package as Bun-runtime ESM.

## Versioning

The package version equals its release tag. Use the matching binary release
for the full API; the [minimum version check](#minimum-required-cli-binary-version)
does not negotiate features.

## Minimum required CLI binary version

The library declares the minimum CLI-binary version it requires on two
surfaces, available from the published package at `dist/version-floor.json`.

**TS export (preferred for JS/TS consumers):**

```ts
import { MIN_BINARY_VERSION, DEV_SENTINEL_VERSION } from "agent-director";

console.log(`requires agent-director >= ${MIN_BINARY_VERSION}`);

if (binaryVersion === DEV_SENTINEL_VERSION) {
  // dev-built binary stamps the sentinel; accept it as satisfying the floor.
}
```

`MIN_BINARY_VERSION` is a strict-SemVer-2.0 string (e.g. `0.7.0` or
`0.7.0-rc1`). `DEV_SENTINEL_VERSION` is the literal `"0.0.0-dev"`
— a dev-built CLI binary stamps this value and satisfies any floor by
short-circuit. The library returns the binary's reported version
verbatim — no leading-`v` stripping, no normalization. Consumers
comparing two real versions should use a standard semver library;
agent-director does not export a comparator.

The floor is a construction check, not feature negotiation: an older CLI
that meets it can lack `sweep` or `getMany` (`ErrUnknownVerb`), return
`status`/`get` results without `process_liveness` or `confirmations`, or omit
`checks` from `sweep`/`findMissing` results. The client does not synthesize
these fields. Use the CLI release matching this package for the full API
([install guide](../../docs/install.md)); the Light Row's minimum serving
version is in [Reading many agents](../../docs/caller-contract.md#reading-many-agents).
`client.binaryVersion` is the installed CLI's version; `client.version()`
reports this package's version.

**Bash read pattern (for install scripts and non-JS consumers):**

```sh
jq -r .min_binary_version < node_modules/agent-director/dist/version-floor.json
```

This pattern is part of the public contract. It does not require the
agent-director CLI to be installed, does not spawn a JS runtime, and
does not require any agent-director-specific environment setup — read
the field from the file at the stable documented path.

## Supported Bun versions

Minimum: `>=1.0.21` (set in `engines.bun`). The `using` block syntax (Explicit Resource Management) requires Bun 1.0.21+.

## Errors

Named client and CLI errors extend `AgentDirectorError`, so you can catch
by subclass with `instanceof`. Subprocess spawn failures can also surface
as their original errors: an unclassified `ENOENT` (neither the binary nor
the caller's cwd is verifiably gone) and every other spawn failure are
re-thrown unchanged. Keep a general fallback catch for these paths:

```ts
import { Client, ErrSpawnNotFound } from "agent-director";
try {
  await client.status({ instance_id: "bogus" });
} catch (e) {
  if (e instanceof ErrSpawnNotFound) {
    // recover
  } else {
    throw e;
  }
}
```

For an unmapped `resume` outcome, catch the base `AgentDirectorError` and
preserve its `errName`, `errDescription` and `errDetails`; it is not
`ErrUnknownErrorName`. `Error.name` names the local class; `errName` keeps the
binary's error name. See [Covering-version resume](../../docs/architecture.md#covering-version-resume).

Every `AgentDirectorError` has `errName`, `errDescription` and `errDetails`:
the error envelope's optional `err_details` object, unchanged, or `null`.
Local structured types include: `ErrRelayFallenBack`
(`RelayFallenBackDetails`, with `OpenRequestFacts`), `ErrPaneAnswerInProgress`
(`PaneAnswerInProgressDetails`), `ErrClaimTooSoon` (`ClaimTooSoonDetails`),
`ErrPaneChanged` (`PaneChangedDetails`), `ErrDialogMaybeOpen`
(`DialogMaybeOpenDetails`), `ErrPauseTimeout` (`PauseTimeoutDetails`),
`ErrSessionInUse` (`SessionInUseDetails`),
`ErrTooManyIds` (`TooManyIdsDetails`), `ErrCantSend` (`CantSendDetails`:
`class`, `reason`, `resend_safe`, `retry_with`, and optional `limit` and
`result`, absent for `agent_not_covered`), `ErrSpawnNotPausable`
(`NotPausableDetails`, for keyless pause and `only_if_waiting`) and
`ErrSubmissionUnconfirmed`
(`SubmissionUnconfirmedDetails`, for failed fallback hook observation).
Resume also exports these detail shapes through the root and types module:

| Type | Fields |
|---|---|
| `ResumeFromDetails` | `resume_from: string`, optional `cause?: "transcript_empty"` for an empty Source transcript; present on Source-attributed `ErrSpawnNotFound`, `ErrNoSessionId`, `ErrJsonlMissing`, `ErrJsonlNeverWritten` and `ErrAgentCapabilityUnsupported`. |
| `ResumeFromMismatchDetails` | `resume_from: string` and `differs: ("agent" \| "cwd" \| "account_folder")[]`, in that order, containing only differing parts and no paths. |
| `SessionInUseDetails` | `session_id` is the session attempted; `holder_instance_id`, raw live `holder_state`, and optional `resume_from` when adopting. |
| `NotResumableDetails` | Union discriminated by `cause`, with the fields below. Other `ErrSpawnNotResumable` refusals may have no details. |

| `NotResumableDetails.cause` | Other required fields |
|---|---|
| `covering_version_unavailable` | `provider` |
| `covering_version_lacks_resume_from` | `provider`, `resume_from` |
| `resume_from_changed` | `resume_from` |
| `resume_from_launch_not_gone` | `resume_from` |

These facts remain in the base error's generic `errDetails` record; the
classes add no typed property. Target errors omit `resume_from`. A
Source-attributed refusal says nothing against ordinary Target resume; see
[Transcript recovery](../../docs/caller-contract.md#transcript-recovery).
Delegated details retain unknown fields unchanged; inspect runtime values
before treating them as a local detail shape.

For `ErrSendAcceptedForceFailed`, the exported `SendAcceptedForceFailedDetails`
interface describes required `result: DeliveryResult`, the accepted Result.
It is carried in the base error's generic `errDetails` record; the subclass
adds no typed property. Recovery is in
[Stored force attempts](../../docs/caller-contract.md#stored-force-attempts).
Native Codex, Codex paste and Cursor gateway facts remain available through the generic `errDetails` record. So does the
`ErrInternal` of a pane answer whose key was sent but not recorded
(`PaneKeySentDetails`: `key_sent` `true` and `request_token`). Read facts from
`errDetails`, never from `errDescription`.

Codex resume preparation refusals carry `LaunchPreparationDetails` in the
generic `errDetails` record: `cause` is `"launch_adapter_unavailable"` or
`"goal_helper_cleanup_unverified"`, both with `errName` `"ErrInternal"`. See
the [resume contract](../../docs/caller-contract.md#launch-end-resume-and-reuse)
for effects and retry rules.

All classes below are exported from the package entry point. The tables name
what to catch and any client-specific fields. Shared retry, escalation and
refusal handling belong to the [caller contract](../../docs/caller-contract.md);
human repairs belong to [Operator actions](../../docs/operator-actions.md).

### 1. Library lifecycle

Raised by the client wrapper itself, independent of any agent-director binary.

| Error | When it fires |
|---|---|
| `ErrClientClosed` | A verb was called after `close()` or disposal. |
| `ErrBunVersionTooOld` | The Bun runtime is below the package minimum; thrown at construction. |

### 2. System install (agent-director binary)

**Construction-time** errors are thrown by `Client.create()` / `resolveSystemBinary()` before any verb runs; **runtime** errors are thrown at verb-dispatch time on a client that constructed successfully.

| Error | Phase | When it fires |
|---|---|---|
| `ErrSystemInstallNotFound` | Construction | No agent-director binary was found in any checked location. Carries `checkedLocations`. |
| `ErrSystemInstallTooOld` | Construction | A binary was found but its version is below the required floor. Carries `actualVersion`, `requiredVersion`, `binaryPath`. |
| `ErrSystemInstallUnreachable` | Construction | A binary was found but failed the version probe (not executable, wrong arch, non-zero exit, killed). Carries `binaryPath`, `reason`, `diagnostic`, `exitCode`, `signal`. |
| `ErrCallerCwdUnreachable` | Construction **and** runtime | `process.cwd()` does not resolve to a real directory. Thrown at construction if the cwd is already gone, or at the first verb call after the cwd disappears mid-flight. Carries `cwd`, `cause`. See [Installation](../../docs/install.md) for environment requirements. |
| `ErrSystemInstallDisappeared` | Runtime | The binary path resolved at construction no longer exists at verb-dispatch (uninstalled or replaced mid-flight). Carries `verb`, `binaryPath`, `cause`. Installation repair is owned by [Installation](../../docs/install.md). |

### 3. Per-call infrastructure

Thrown per verb call by the subprocess transport, not by the CLI's own validation.

| Error | Meaning |
|---|---|
| `ErrCallTimeout` | The subprocess exceeded `callTimeoutMs`; carries `verb`, `elapsedMs`, `timeoutMs`. |
| `ErrConsumerSignal` | The subprocess ended by signal; carries `verb`, `signal`. |
| `ErrUnknownErrorName` | An unmapped `err_name` outside `resume`; carries `unknownName` and the original `envelope`. |

### 4. Catalog-derived (CLI-side validation)

These classes map the binary's `err_name` contract; each row gives a short
meaning. Input rules are in
[Spawn and template input refusals](../../docs/caller-contract.md#spawn-and-template-input-refusals),
[Cursor operation boundaries](../../docs/caller-contract.md#cursor-operation-boundaries)
and [Settings](../../docs/settings.md). Request handling is in
[Permission relay](../../docs/caller-contract.md#permission-relay).

**cwd validation**:

| Error | When it fires |
|---|---|
| `ErrCwdMissing` | No `cwd` was supplied to `spawn`. |
| `ErrCwdNotAPath` | `cwd` is neither absolute nor a `~/` path. |
| `ErrCwdNotFound` | The supplied or saved `cwd` does not exist or cannot be entered. |
| `ErrCwdNotADirectory` | The supplied or saved `cwd` is not a directory. |

**spawn and template config validation**:

| Error | When it fires |
|---|---|
| `ErrRelayModeInvalid` | `relay_mode` is not `on`, `off` or empty. |
| `ErrSpawnDeniedFlag` | `agent_args` contains a supervisor-owned or unsupported argument. |
| `ErrAgentMissing` | Neither the call nor its template names an agent. |
| `ErrAgentInvalid` | `agent` is not exactly `claude`, `codex` or `cursor`. |
| `ErrAgentArgsMismatch` | The template's `agent_args` belong to another agent. |
| `ErrTemplateAgentMissing` | A template has `agent_args` without an `agent`. |
| `ErrPermissionsUnsupported` | Unsupported permission entries; see the [spawn, template and resume contract](../../docs/caller-contract.md#spawn-and-template-input-refusals). |
| `ErrDeliveryMissing` | A Claude launch or named-Claude template creation omits the required [Delivery Setting](../../docs/caller-contract.md#delivery-setting). |
| `ErrDeliveryUnsupported` | A non-Claude launch or template creation carries the [Delivery Setting](../../docs/caller-contract.md#delivery-setting). |
| `ErrReservedEnvKey` | An `extra_env` key is reserved or invalid. |
| `ErrInstanceIdCollision` | Without `reuse_finished`, a row already exists for the supplied `instance_id`, in any state. With `reuse_finished: true`, the row is live (`pending` included), or it changed or was removed after this spawn examined it (a lost race); nothing was changed. |

**tmux session naming**:

| Error | When it fires |
|---|---|
| `ErrTmuxSessionNameEmpty` | An explicitly supplied `tmux_session_name` is empty. |
| `ErrTmuxSessionNameInvalid` | The name contains `#`, `:`, `.`, `$`, `\`, an ASCII control character or invalid UTF-8. |
| `ErrTmuxSessionNameTooLong` | The session name exceeds the byte cap. |

**spawn state / lookup**:

| Error | When it fires |
|---|---|
| `ErrSpawnNotFound` | No row for `instance_id`, or no Source row when `ResumeFromDetails` is present. |
| `ErrSpawnNotInteractive` | The row cannot accept input under the current launch guards. |
| `ErrCodexTurnErrored` | Ordinary Codex text refused before input; see [Codex turn errors](../../docs/caller-contract.md#a-codex-turn-that-ends-in-an-error). |
| `ErrSubmissionUnconfirmed` | Submission is unconfirmed; inspect `errDetails` as described under [sendKeys](#sendkeys). |
| `ErrCantSend` | Busy-send admission or options refused (`agent_not_covered`, identity conflict, unsupported mode, text or capacity limits); nothing stored, sent or typed. Carries `CantSendDetails`; see [Busy-send refusals](../../docs/caller-contract.md#busy-send-refusals). |
| `ErrSendAcceptedForceFailed` | The Message was accepted or its pair repeated, but its force step failed. Carries the accepted Result in `errDetails`; see [Stored force attempts](../../docs/caller-contract.md#stored-force-attempts). |
| `ErrSpawnNotPausable` | Pause refused; keyless causes and `only_if_waiting` refusals carry `NotPausableDetails`. See [keyless pause](../../docs/caller-contract.md#keyless-pause-of-a-covered-agent). |
| `ErrPauseTimeout` | Exit input was sent but `ended` was not observed; carries `PauseTimeoutDetails`. |
| `ErrSpawnNotResumable` | Target state/race refusal or a structured `NotResumableDetails` cause above. Source-specific causes carry `resume_from`. |
| `ErrResumeFromMismatch` | Launch Contexts differ; carries `ResumeFromMismatchDetails`. |
| `ErrSessionInUse` | Another live row records the session attempted (Target's current or Source's adopted session); carries `SessionInUseDetails`. See [Transcript recovery](../../docs/caller-contract.md#transcript-recovery) for the guard's limits. |
| `ErrNoSessionId` | The selected row has no current session; `ResumeFromDetails` identifies a Source refusal. See [ordinary Target recovery](../../docs/caller-contract.md#transcript-recovery). |
| `ErrJsonlMissing` | The selected current transcript is unavailable, or the Source transcript is empty (`cause: "transcript_empty"`); `ResumeFromDetails` identifies a Source refusal. Older history is never tried. See [ordinary Target recovery](../../docs/caller-contract.md#transcript-recovery) or [Cursor recovery](../../docs/caller-contract.md#cursor-operation-boundaries). |
| `ErrJsonlNeverWritten` | No current transcript or visible history was recorded; Source refusals carry `ResumeFromDetails`. See [Transcript recovery](../../docs/caller-contract.md#transcript-recovery). |
| `ErrAgentCapabilityUnsupported` | The operation is unsupported for the agent; a Resume From gap carries `ResumeFromDetails`. See [Transcript recovery](../../docs/caller-contract.md#transcript-recovery). |
| `ErrListInvalidLabel` | A label filter is not in `key=value` form. |
| `ErrProbeUnsupported` | Retained error class; no current verb returns it. |

**tmux transport**:

| Error | Meaning |
|---|---|
| `ErrTmuxNotAvailable` | tmux or its socket is unavailable |
| `ErrTmuxSessionCreate` | Resume preflight refused, or the session could not be created or labelled; see [Launch size and representation](../../docs/caller-contract.md#launch-size-and-representation). |
| `ErrTmuxUnresponsive` | tmux did not answer usably or a launch is still starting/stopping |
| `ErrTmuxSessionConflict` | Session or pane ownership conflicts |
| `ErrTmuxKillFailed` | Exit could not be confirmed |
| `ErrTmuxSendKeys` | The target session or pane is absent |
| `ErrTmuxCaptureFailed` | The target session or pane is absent |

Each error's class is in the
[caller contract](../../docs/caller-contract.md#caller-contract).

**relay / permissions**:

| Error | When it fires |
|---|---|
| `ErrSendKeysWhileRelayed` | A permission relay may still answer. |
| `ErrRelayFallenBack` | The relay settled without acknowledgement or a recorded pane answer; carries `RelayFallenBackDetails`. |
| `ErrDialogMaybeOpen` | A permission dialog is not proven gone; carries `DialogMaybeOpenDetails`. |
| `ErrPaneChanged` | The pane no longer matches `expect_pane_sha256`; carries `PaneChangedDetails` without a new hash. |
| `ErrPaneAnswerInProgress` | Another sender owns the request; carries `PaneAnswerInProgressDetails`. |
| `ErrClaimTooSoon` | An outside-answer claim is not yet allowed; carries `ClaimTooSoonDetails` with `not_before`. |
| `ErrRelayModeOff` | `decide` requires `relay_mode: "on"`. |
| `ErrInvalidDecision` | `decision` is neither `allow` nor `deny`. |
| `ErrMissingRequestToken` | `decide` received an empty `request_token`. |
| `ErrNoOpenPermissionRequest` | No eligible request matches the instance and token. |
| `ErrAlreadyDecided` | The request has a verdict, relay acknowledgement or completed pane answer. |
| `ErrStoreBusy` | A bounded store operation did not finish in time. |
| `ErrPermissionRequestNotFound` | No permission-request row matches `request_token`. |
| `ErrAmbiguousRequest` | No token was supplied and multiple open requests exist. |

**config templates**:

| Error | When it fires |
|---|---|
| `ErrTemplateNameUnsafe` | The template name fails path/name safety checks. |
| `ErrTemplateNotFound` | The named template does not exist. |
| `ErrTemplateUnreadable` | The template exists but cannot be read; nothing was written or launched. See [recovery and retry](../../docs/caller-contract.md#validation-and-recovery). |
| `ErrTemplateMalformed` | The template has invalid, unknown, duplicate case-insensitive or wrong-typed keys/values. |
| `ErrTemplateExists` | The template exists and `overwrite` is not true. |

**misc**:

| Error | When it fires |
|---|---|
| `ErrInvalidNotes` | Notes fail validation; see [Notes](../../docs/caller-contract.md#notes). |
| `ErrInvalidFlags` | A parameter, key or parameter combination is invalid; no change or input occurred. |
| `ErrTooManyIds` | `getMany` exceeds the configured Id Cap; carries `TooManyIdsDetails.id_cap`. |

**Configuration and store setup**:

| Error | When it fires |
|---|---|
| `ErrConfigMalformed` | The binary cannot read or validate its configuration. |
| `ErrStoreOpen` | The store cannot be opened, including an absent store with `createIfMissing: false`, or a required HOME-relative path cannot resolve; see the [caller contract](../../docs/caller-contract.md#caller-contract). |
| `ErrSchemaMismatch` | The store schema, store id or input authority is incompatible. |
| `ErrSchemaMigrationRequired` | The store needs an administrator-run migration. |
| `ErrOldLayout` | The default store still uses the old directory layout. |

**Other binary errors**:

| Error | When it fires |
|---|---|
| `ErrInternal` | An otherwise unclassified failure, a resume preparation refusal with `LaunchPreparationDetails`, or pane input with `PaneKeySentDetails`. |
| `ErrJSONMarshal` | The verb succeeded but its result could not be serialized. |
| `ErrUnknownVerb` | The installed binary does not know the requested verb. |
| `ErrTrailWrite` | Internal trail-writing failure; no client method returns it. |

Requests with no recorded settle instant follow
[time-derived delivery](../../docs/permissions.md#requests-with-no-recorded-settle-instant).

## See also

[Caller contract](../../docs/caller-contract.md), [Permissions](../../docs/permissions.md)
and [Installation](../../docs/install.md) own shared procedures.
