# pkg/api — Go client library for agent-director

Typed Go client for agent-director. Shared behavior and recovery rules are in
the [caller contract](../../docs/caller-contract.md).

## Contents

- [Install](#install)
- [Quick start](#quick-start)
- [Verb examples](#verb-examples)
  - [Spawn](#spawn)
  - [SetNotes](#setnotes)
  - [Status](#status)
  - [GetMany](#getmany)
  - [List](#list)
  - [ListSubagents](#listsubagents)
  - [SendKeys](#sendkeys)
  - [ReadPane](#readpane)
  - [Kill](#kill)
  - [Sweep](#sweep)
  - [Pause](#pause)
  - [ForceDelivery](#forcedelivery)
  - [GetForce and GetDelivery](#getforce-and-getdelivery)
- [Permission relay](#permission-relay)
- [Version mapping](#version-mapping)
- [Errors](#errors)
- [See also](#see-also)

---

## Install

Requires **Go 1.27.3** or later.

```sh
go get github.com/gabemahoney/agent-director@<tag>
```

Import the package:

```go
import "github.com/gabemahoney/agent-director/pkg/api"
```

`pkg/api` is a sub-package of the `github.com/gabemahoney/agent-director`
module. Do not treat it as a standalone module or add it as a separate
`go.mod` entry.

---

## Quick start

```go
package main

import (
	"fmt"
	"log"

	"github.com/gabemahoney/agent-director/pkg/api"
)

func main() {
	c, err := api.New(api.Options{
		CreateIfMissing: true, // create state.db on first run
	})
	if err != nil {
		log.Fatal(err)
	}
	defer c.Close()

	v, err := c.Version()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("agent-director %s (%s)\n", v.Version, v.Commit)
}
```

`Version` reads build metadata without store or tmux access. Use `List` to
check store access.

`New` config refusals classify as `ErrConfigMalformed` through
`pkg/api/errnames.Classify`, including after wrapping with `%w`. There is no
public sentinel for this outcome.

`New` can use absolute `Options.ConfigPath` and `Options.StorePath` with
HOME unset, empty or relative. Only paths that need HOME require it:
the default config path, `~/` values and relative config `db_path` or
`error_log_path`. An overridden, omitted store default is skipped. An omitted
diagnostic log default resolves when HOME is usable and is disabled otherwise.
Explicit config fields are still checked even when
`StorePath` overrides the store. Later `Spawn` (reuse included), `Resume`
and `MakeTemplate` calls may still need HOME. HOME refusals and structured
error facts are in the [caller contract](../../docs/caller-contract.md#caller-contract).

`New` also enables best-effort [slow store-write diagnostics](../../docs/configuration.md#store-write-diagnostics)
at the configured error log, independently of `Options.Logger`, even when nil.
`NewWithOperationalContext(ctx, opts, role, verb)` attributes initialization
and later writes; `c.WithOperationalContext(ctx, role, verb)` returns an
invocation view. Their context supplies diagnostic attribution only; it
does not set operation deadlines or change cancellation. Views share resources
and Close state: closing the owner or any view closes them all.

`Close` releases the shared store. Audit reporting belongs to the host
process lifetime; closing a client does not drain accepted process audit
events or certify their durability.

---

## Verb examples

### Spawn

Launch a tracked agent inside a new tmux session. `Spawn` returns immediately
with the `instance_id`; use `Status` or `Get` to observe progress.

```go
delivery := "busy_send"
result, err := c.Spawn(api.SpawnParams{
    Delivery:   &delivery,
    Agent:      "claude",
    CWD:        "/tmp",
    RelayMode:  "on",
    InstanceID: "claude_example",
    AgentDirectorLabels: map[string]string{
        "project": "widget",
    },
})
if err != nil {
    log.Fatal(err)
}
fmt.Println(result.InstanceID)
```

Set `SpawnParams.Agent` to `"claude"`, `"codex"` or `"cursor"` (case-sensitive),
or use a template that names its `Agent`. `MakeTemplateParams.Agent` sets the
template's agent. Argument merging is defined in
[Settings](../../docs/settings.md#templates-and-per-call-merge).

`SpawnParams`, `ResumeParams` and `MakeTemplateParams` each have
`Delivery *string` (`json:"delivery,omitempty"`): nil omits it.
Values, precedence, switches and refusals are in
[Delivery Setting](../../docs/caller-contract.md#delivery-setting).
`ErrDeliveryMissing` and `ErrDeliveryUnsupported` are exported sentinels;
use `errors.Is` to match them.

Go applications launching or resuming Cursor require an installed
`$HOME/.config/agent-director/bin/agent-director` whose resolved target is a
regular executable. See [Installation](../../docs/install.md). Cursor uses
`Options.StorePath` too; no separate gateway or store parameter is needed.

`SpawnParams.Notes string` supplies optional caller text.
Plain text any caller and the agent can read: never store secrets.
See [Notes](../../docs/caller-contract.md#notes).

`SpawnParams.ReuseFinished` starts a fresh conversation on a finished id.
For Claude, `Resume(api.ResumeParams{InstanceID: id, Delivery: &delivery})`
continues the row's current session using the value above. Other agents use
`Resume(api.ResumeParams{InstanceID: id})`. See
[life rules](../../docs/usage.md#naming-the-agent) and
[Pause and resume](../../docs/usage.md#pause-and-resume). For failed resume, see
[Transcript recovery](../../docs/caller-contract.md#transcript-recovery).
Cursor startup and asynchronous failures are covered by
[Cursor operation boundaries](../../docs/caller-contract.md#cursor-operation-boundaries).

For Claude Resume From, call
`c.Resume(api.ResumeParams{InstanceID: "agent-target", ResumeFrom: "agent-source", Delivery: &delivery})`.
`ResumeFrom` names a Source agent ID in the same store, never a session ID;
empty or equal to `InstanceID` means ordinary resume. The Target keeps its
identity, saved launch settings and resume options, adopts the Source's
current session and transcript, and continues that session on later ordinary
resumes. Resume From requires release **0.22.0**. Effects and Source sharing
are in [Launch end, resume and reuse](../../docs/caller-contract.md#launch-end-resume-and-reuse);
checks and recovery are in [Transcript recovery](../../docs/caller-contract.md#transcript-recovery).

Codex resumes that need a pinned provider environment currently
[refuse in-process Go embeddings before mutation](../../docs/caller-contract.md#launch-end-resume-and-reuse).
That contract describes the error and supported routes.

`ResumeParams.Allow []string` is an optional Claude permission list, independent
of Agent Defaults. See [permission meaning and lifetime](../../docs/permissions.md#the-three-arrays)
and [input refusals](../../docs/caller-contract.md#spawn-and-template-input-refusals).

`SpawnParams.IdleScreenTimeoutSeconds` gives the row its own `idle_screen`
timeout in whole seconds (0 for none); its range and lifecycle are in
[Configuration](../../docs/configuration.md#idle-screen-timeout-state).

Covered Claude's defaults are Wait Turn and unconfirmed delivery. A resume
without a delivery switch carries the Target's Held Messages into the selected
conversation without replaying startup input. See
[resume and switching](../../docs/caller-contract.md#launch-end-resume-and-reuse).

`SpawnParams`, `ResumeParams` and `MakeTemplateParams` take the Agent Defaults
`SendMode` and `ConfirmedDelivery` and the experimental
`ConfirmFromTranscripts` ([Confirm From Transcripts](../../docs/caller-contract.md#confirm-from-transcripts)).
It relies on agent internals with no published contract and may change without
notice; changes to this setting or its reports are not breaking changes.
Each is a pointer: nil leaves it unset, and a pointer
to any value, `false` or `"wait_turn"` included, sets it. They apply only to
Covered Agents; see
[Busy-send options](../../docs/caller-contract.md#busy-send-options).

Returns `SpawnResult`:

- `InstanceID`: the tracked id.
- `DroppedArgs`: removed original argument tokens in argv order on a switching
  reuse; omitted from JSON when empty. See
  [input refusals and reporting](../../docs/caller-contract.md#spawn-and-template-input-refusals).
- `PreTrust`: `"ok"`, `"skipped"` or `"failed"`. This does not prove readiness.
  See [Codex pre-trust](../../docs/settings.md#pre-trust-for-codex) and
  [Cursor launch settings](../../docs/settings.md#cursor-launch-settings).

Input errors include `ErrAgentMissing`, `ErrAgentInvalid`,
`ErrAgentArgsMismatch`, `ErrTemplateAgentMissing`, `ErrPermissionsUnsupported`,
`ErrSpawnDeniedFlag` and `ErrCantSend`; meanings and handling are in
[Spawn and template input refusals](../../docs/caller-contract.md#spawn-and-template-input-refusals).
Other common errors: `ErrCwdNotFound`, `ErrCwdNotADirectory`,
`ErrRelayModeInvalid`, `ErrTmuxNotAvailable`, `ErrTmuxSessionCreate`,
`ErrTmuxUnresponsive` and `ErrTmuxSessionConflict`.
See `(*Client).Spawn` godoc for the full enumeration.

---

### SetNotes

`Client.SetNotes(SetNotesParams)` takes required `InstanceID string` and
`Notes *string`: nil is missing; a pointer to empty text clears.
It returns `SetNotesResult` with `InstanceID` (JSON `instance_id`).
Plain text any caller and the agent can read: never store secrets.
See [Notes](../../docs/caller-contract.md#notes) for shared rules and recovery.

---

### Status

Return the current lifecycle state of a tracked Spawn. State values:
`pending`, `waiting`, `working`, `ask_user`, `check_permission`, `ended`,
`missing`.
For launch readiness and startup prompts, see the
[caller contract](../../docs/caller-contract.md#pending-rows-and-startup-screens).

Client `Status`, `Get`, `GetMany`, `List` and `Sweep` (also `FindMissing`) share
[bounded recovery](../../docs/caller-contract.md#bounded-recovery-on-state-reads).
Package-level helpers and custom stores run only checks their supplied
capabilities support.

```go
res, err := c.Status("claude_2026-05-22T18-23-15")
if err != nil {
    log.Fatal(err)
}
fmt.Println(res.State) // e.g. "waiting"
```

Returns `StatusResult` (`.State`, `.FamilyState`, and `.LaunchStartedAt`, the start of
the launch in progress, set only while the row is `pending`; JSON key
`launch_started_at`, omitted otherwise). Most-likely sentinel error:
`ErrSpawnNotFound`. See `(*Client).Status` godoc.

`Get`, each `GetMany` row and `Status` expose `FailureReason *string`
(JSON `failure_reason`, nil encodes as `null`); `List` omits it. Claude Code
and Codex always return nil. See [Failure reasons](../../docs/caller-contract.md#failure-reasons)
for recording support and behaviour.

`StatusResult` and `Get`'s `SpawnRow` embed `StateDetail`:
`DisplayedState` (`api.StateIdleScreen` or the defined-but-unused
`api.StateNeedsIntelligence`), `Since string` and `UnchangedMinutes *int64`.
`StatusResult.TmuxSessionName` identifies the session; `ListRow` carries
`DisplayedState` without detail. Non-applicable display fields are empty/nil
and omitted from JSON. Test `DisplayedState`, never `State`, for a display.

`StatusResult`, `SpawnRow` and `ListRow` carry `FamilyState string`
(JSON `family_state`): `"working"` or `"waiting"`.
[Usage](../../docs/usage.md#family-state) defines aggregation;
[Family reporting limits](../../docs/caller-contract.md#family-reporting-limits)
defines freshness.

`StatusResult` and `SpawnRow` also carry:

- Optional `.ReadinessUnavailable` (`readiness_unavailable`), a reason string
  for the current raw-pending Codex Start: `executable_unavailable` or
  `resume_goal`, with other values allowed, including `version_unqualified`
  on retained Start records. Omitted without a record reason.
  See the [startup contract](../../docs/caller-contract.md#pending-rows-and-startup-screens)
  for its meaning and handoff action.
- `IdleScreenAvailability` (JSON `idle_screen_availability`):
  `api.IdleScreenAvailable` for Claude/Codex, `api.IdleScreenUnavailable` for
  Cursor. Agentless custom-store rows report available but cannot be sampled.
- `ProcessLiveness string` (JSON `process_liveness`): `"alive"`, `"exited"`
  or `"unknown"`.
- `Confirmations api.Confirmations` (JSON `confirmations`): exactly `State`,
  `ProcessLiveness` and `DisplayedState`, each an `api.Confirmation` with
  `Status` and nullable `*string` fields `ConfirmedAt`, `Source`, `CheckedAt`
  and `Reason`. Nil fields encode as `null`, never omitted.

Display fields use JSON names `displayed_state`, `since`, `unchanged_minutes`
and `tmux_session_name`. Their meanings are in
[Displayed states](../../docs/caller-contract.md#needs-intelligence-and-idle-screen-rows)
and [Confirmations](../../docs/caller-contract.md#confirmations).
Stores without evidence report unknown records. On error, the zero result's
`ProcessLiveness` and confirmation `Status` fields are empty strings.

`SpawnRow` and `ListRow`, but not `StatusResult`, expose
`StateChangedAt time.Time` (JSON `state_changed_at`); see
[State change time](../../docs/caller-contract.md#state-change-time).

`SpawnRow` (`Get` and each `GetMany` row) carries `Notes *string` (JSON
`notes`, always present). Empty text means no Notes; nil/JSON null means
unread this time (store busy or no Notes reader): read again. Any other
Notes read failure fails the call. `StatusResult` and `ListRow` omit it.
Plain text any caller and the agent can read: never store secrets.
See [Notes](../../docs/caller-contract.md#notes).

`SpawnRow` (`Get` and each `GetMany` row) also exposes
`LastTurnErrored *bool` (JSON `last_turn_errored`, always present; nil encodes
as `null`). It is absent from `StatusResult`. See
[Codex turn errors](../../docs/caller-contract.md#a-codex-turn-that-ends-in-an-error)
for observation semantics and the ordinary-send hold.

`Client.Status`, `Client.Get`, `Client.GetMany` and `Client.List` use the config
loaded at construction for [state and family settling](../../docs/configuration.md#settle-time-state).
The package-level `api.Status`, `api.Get` and `api.List` functions use no
settle time and sample no pane. Package-level `Sweep` (and `FindMissing`) can
sample when its tmux provider supports capture. Gateway liveness checks need
the store capabilities and `RelayView.Procs`; read-versus-write guarantees are
in [Cursor operation boundaries](../../docs/caller-contract.md#cursor-operation-boundaries).

`*store.Store` supports the optional Family Read capability; the public
store interfaces and function signatures do not require it. Successful
package-level reads through a custom store without it return nil/JSON null
for `ListRow.PromptMarker`, `SpawnRow.OutstandingPrompts` and
`SpawnRow.FamilyOutstandingPrompts`, meaning unknown. Normal `Client` reads
return a marker object and prompt arrays, including empty values, subject to
the [busy-read rules](../../docs/caller-contract.md#permission-relay).
Other Family Read errors and all own request read errors fail the call.
Failed `Get` returns both prompt arrays as `[]`; failed `GetMany` has empty
`Spawns` and `NotFound`; failed `List` has no rows.

---

### GetMany

Only `Get`'s `SpawnRow` and each found `GetMany` row carry
`OutstandingPrompts []OutstandingPrompt` (JSON `outstanding_prompts`),
an array except under the unknown-field rules above. Entries are oldest
first by `RequestedAt`, then entries with a `Request` before tokenless entries,
then record order within each group, for determinism rather than chronology.
`OutstandingPrompt` has these exported fields:

| Go field | JSON key | Type and meaning |
|---|---|---|
| `PromptID` | `prompt_id` | `string`; opaque identity, stable across reads, for equality comparisons only. |
| `Kind` | `kind` | `string`: `open` or `answered_may_still_show`. |
| `SubagentID` | `subagent_id` | `*string`; reported Native Subagent ID, nil encodes as null. |
| `ToolName` | `tool_name` | `string`; supplied tool name. |
| `ToolInput` | `tool_input` | `string`; raw JSON text, not a nested object. |
| `RequestedAt` | `requested_at` | `time.Time`; when recorded, encoded as RFC3339. |
| `Request` | `request` | `*PermissionRequestInfo`; the full recorded request with its token, nil/JSON null for tokenless Claude/Codex relay-off prompts. |

Each own nested `Request` equals the matching element of the same row's
`UnprovenRequests` from that same reading, including delivery facts and
`HookGoneAt`.

Those rows also carry `FamilyOutstandingPrompts []FamilyPrompt` (JSON
`family_outstanding_prompts`). `FamilyPrompt` embeds `OutstandingPrompt`
with all fields above and adds `InstanceID string` (JSON `instance_id`), the
prompt's owner. Entries are ordered by `RequestedAt`, owner ID, then the
same record-order tie-break as own prompts. This summary is read after own
prompts with recorded requests and can differ from them; its nested request
reports stored `HookGoneAt` without recording fallback for descendants.
Own tokenless entries come from this full Family reading and stay `open`
with no request token. An empty array means no known counted prompt; nil means
unknown under the capability and busy-read rules above. Neither `Get` nor
`GetMany` carries a marker; `Status` carries no prompt fields.
Prompt reports follow raw eligibility without a settle delay; a settled
`State` or `FamilyState` of `waiting` does not empty them.
See [Outstanding Prompts](../../docs/permissions.md#outstanding-prompts)
for meanings and coverage, and the
[caller contract](../../docs/caller-contract.md#permission-relay) for
answering, minimum serving-binary version and failed reads.

`Get` and each found `GetMany` row expose `BusySend`; covered rows also have
`AgentDefaults`, `Delivery` and `DeliveryCapabilities`. `Status` has defaults
and delivery facts. Reads can
[notify a covered-Claude wake after confirmed turn recovery](../../docs/caller-contract.md#lost-end-of-turn-reports);
only the owned callback delivers. See
[Busy-send coverage](../../docs/caller-contract.md#busy-send-coverage).
`DeliveryCapabilities.Force` is a `*DeliveryForceCapability` (nil when none)
whose `States` are `DeliveryForceState` rows
([Claude Code force capability](../../docs/caller-contract.md#claude-code-force-capability)).
`ConfirmFromTranscriptsCapability` is one of the `api.ConfirmFromTranscripts*`
constants, with `ConfirmFromTranscriptsReason`
([Confirm From Transcripts](../../docs/caller-contract.md#confirm-from-transcripts)).

```go
	result, err := c.GetMany([]string{"agent-b", "unknown", "agent-a"})
	if err != nil {
		log.Fatal(err)
	}
	for _, row := range result.Spawns {
		fmt.Println(row.InstanceID, row.State)
	}
	fmt.Println("Not found:", result.NotFound)
```

Returns `GetManyResult`: each `Spawns` element is exactly `Get`'s `SpawnRow`,
with the fields and guarantees described here. `Spawns` and `NotFound` are
never nil, and both are empty on every failure.

Input refusals are `ErrInvalidFlags` and `ErrTooManyIds`; for the latter,
`api.ErrDetails(err)` returns `TooManyIdsDetails` with the `IdCap` loaded
when the Client was built. Ordering, read failures and polling are defined in
the [caller contract](../../docs/caller-contract.md#reading-many-agents).

---

### List

Enumerate Light Rows matching a filter set. All filters AND together;
state values OR together. Returned order is unspecified. The
[caller contract](../../docs/caller-contract.md#reading-many-agents) defines
the row's fields and bounded `GetMany` reads for any other detail.

```go
res, err := c.List(api.ListParams{
    State:  []string{"waiting", "working"},
    Labels: []string{"project=widget"},
})
if err != nil {
    log.Fatal(err)
}
for _, row := range res.Spawns {
    fmt.Println(row.InstanceID, row.State)
}
```

Returns `ListResult` (`.Spawns []ListRow`; each row's `Agent` is `"claude"`,
`"codex"` or `"cursor"`, as is `Get`'s `SpawnRow.Agent`). `Spawns` is never nil —
encodes as `[]` when empty. The `State` filter keeps a row whose `State` or
`DisplayedState` (see Status) is one of its values, so `"working"` keeps a
working row that shows `"idle_screen"`; it is applied before `Limit`.
Selection and recovery follow the
[caller contract](../../docs/caller-contract.md#bounded-recovery-on-state-reads).
`Limit` caps the rows returned; 0 means no cap. Sentinel errors, each returned before the store is
read: `ErrListInvalidLabel` (label not in `key=value` form) and
`ErrInvalidFlags` (`Limit` is negative). See `(*Client).List` godoc.

Each row has `PromptMarker *PromptMarker` (JSON `prompt_marker`), with
`Count int` (`count`) and `OwnerIDs []string` (`owner_ids`). Count is the
number of distinct Family prompts, not owners; each owner appears once,
ordered by its oldest counted `requested_at`, then owner ID. An empty marker
has count 0 and `[]` owners. Nil means unknown: read again after a busy
Family Read; unsupported custom stores also return nil as described above.
List adds no full prompt arrays. Filters and limit do not narrow returned
rows' Families. Use the
[two-call procedure](../../docs/caller-contract.md#permission-relay) to read
their summaries.

---

### ListSubagents

Return the subagent records across launches of one agent's current life and
whether the agent is tracked. `SubagentID` is unique among the returned
records; earlier-life records remain stored but are hidden. See
[visibility and retention](../../docs/usage.md#read-an-agents-subagent-records).

```go
res, err := c.ListSubagents("claude_2026-05-22T18-23-15")
if err != nil {
    log.Fatal(err)
}
fmt.Println(res.Tracked)
for _, sub := range res.Subagents {
    fmt.Println(sub.SubagentID, sub.State)
}
```

Returns `ListSubagentsResult` with `Tracked` and `Subagents []SubagentRecord`
(never nil). Unknown fields are nil pointers encoded as JSON `null`; times
are UTC `*time.Time`. `ErrSpawnNotFound` and other errors return `Tracked`
false and an empty slice. Agent support, fields and retention are defined in
[Read an agent's subagent records](../../docs/usage.md#read-an-agents-subagent-records).
The package-level `api.ListSubagents(ListSubagentsStore, id)` takes a store,
not a `RelayView`. See `(*Client).ListSubagents` godoc.

---

### SendKeys

Behavior follows `Get`/`GetMany`'s `BusySend`. Covered Claude stores an ordinary
Message byte for byte; CR is refused, empty text and raw-key parameters are
malformed, and `AllowPending` changes nothing. Busy, permission and dialog
boundaries hold accepted Messages instead of refusing or typing them.
A successful send returns `SendKeysResult.Delivery *DeliveryResult`, never
`ErrSubmissionUnconfirmed`; shared fields such as `Class` and `RequestID`
repeat the Result for Go callers. See [Covered sends](../../docs/caller-contract.md#covered-sends).

This send uses the target's defaults:

```go
_, err := c.SendKeys(api.SendKeysParams{
    InstanceID: "claude_2026-05-22T18-23-15",
    Text:       "what is 2+2?",
})
if err != nil {
    log.Fatal(err)
}
```

For a confirmed Wait Turn Message, keep your pair for later reads or a repeat:

```go
mode, confirmed := "wait_turn", true
caller := "7af00f9e-f42d-4a24-9cc1-c9697d17c261"
sent, err := c.SendKeys(api.SendKeysParams{
    InstanceID: id, Text: "Review the project entry points",
    SendMode: &mode, ConfirmedDelivery: &confirmed, CallerUUID: &caller,
    DeliveryRequestID: "review-1",
})
if err != nil {
    log.Fatal(err)
}
fmt.Println(sent.Delivery.Class, sent.Delivery.Final)
lookup, err := c.GetDelivery(api.GetDeliveryParams{
    CallerUUID: caller, DeliveryRequestID: "review-1",
})
if err != nil {
    log.Fatal(err)
}
if lookup.Result != nil {
    fmt.Println(lookup.Lookup, lookup.Result.Class, lookup.Result.Final)
}
```

The default is unconfirmed: no pair and no lookup. Result semantics and safe
repeat rules live in the [caller contract](../../docs/caller-contract.md#message-results).

Typed Claude and uncovered Codex, Cursor and pane-only agents use their
native/manual paths. CR is stripped, LF preserved and one Enter appended unless
`NoEnter`; empty `Text` sends Enter only and `Key` sends one key alone.
`ExpectPaneSHA256`, with the inspected `ReadPane`'s `NLines`, guards that
exact screen. A supported native Codex send returns `Outcome: "submitted"`
and receipt fields; fallback and manual success return an empty result.
Ordinary Codex fallback first read as `waiting` observes turn-start evidence
for up to 20 s, for first and later sends; missing proof returns
`ErrSubmissionUnconfirmed`. Waiting manual sends keep their transport-only result.
Their errors include `ErrSubmissionUnconfirmed`, `ErrCodexTurnErrored`, state,
relay and dialog refusals. See [Ordinary text submission](../../docs/caller-contract.md#ordinary-text-submission),
[Manual input ownership](../../docs/caller-contract.md#manual-input-ownership)
and [Permission relay](../../docs/caller-contract.md#permission-relay).

`SendMode`, `ConfirmedDelivery`, `CallerUUID` and `Force` are pointers with
the same rule as Spawn's Agent Defaults: nil omits one, and any value names
it. They apply only to Covered Agents; when the target's current launch is not
covered, a call naming one
returns `ErrCantSend` (see [Errors](#errors)) and sends nothing. See
[Busy-send options](../../docs/caller-contract.md#busy-send-options).

With `Force: &force` (`force := true`), an accepted send also forces the
agent's Held Messages, as [ForceDelivery](#forcedelivery) does, and blocks for
up to about 15 seconds: `SendKeysResult.Force` is that attempt's
`*ForceResult`, nil for any other send, and its JSON is `force_result`. A
force-step error returns `ErrSendAcceptedForceFailed` with the accepted
result; see [Errors](#errors).

`SendKeysContext(ctx, params)` uses the caller's context; `SendKeys` uses a
background context. A cleanup error can accompany a confirmed result;
`api.ErrDetails(err)` retains that result. See `(*Client).SendKeys` godoc and
the [caller contract](../../docs/caller-contract.md#ordinary-text-submission)
for cancellation and retry rules.

#### `AllowPending` — reaching a `pending` launch

For covered Claude, `AllowPending` is ignored. For uncovered agents, set
`AllowPending: true` to allow input to a pending launch, for example a
startup choice with `Key: "Enter"`. It defaults to false and does not bypass
ownership, readiness, relay or dialog guards. See
[Pending rows and startup screens](../../docs/caller-contract.md#pending-rows-and-startup-screens).
`ErrSubmissionUnconfirmed` carries `SubmissionUnconfirmedDetails` through
`api.ErrDetails(err)`: `RequestID`, `Outcome`, `Phase`, `BytesAttempted`,
`EnterMayHaveBeenSent`, optional `LastQueue`, `Reason`, `KeysSent`,
`SubmissionConfirmed` and `RowState`. A failed fallback hook observation has
an empty `Outcome` and serializes only `keys_sent: true`,
`submission_confirmed: false` and `row_state`. See
[Ordinary text submission](../../docs/caller-contract.md#ordinary-text-submission)
for their meaning and recovery.

#### Pure `SendKeys` function

The package-level function accepts explicit store, tmux and environment
interfaces for callers that supply their own dependencies:

```go
func SendKeys(s SendKeysStore, t SendKeysTmux, env SendKeysEnv, params SendKeysParams) (SendKeysResult, error)
```

`SendKeysEnv` supplies `RelayView`, the sender's `Self` identity, `IntentHold`,
optional `Context`, optional `Input` (`InputDeliveryBackend`, nil uses native
delivery), and optional `Sleep`. Nil `Sleep` uses context-cancellable timers,
or `time.Sleep` without `Context`. The Client method supplies these.
Custom `SendKeysStore` implementations must provide `GetSpawnWithin`,
bounding connection and lock waits by the supplied duration.
Custom tmux adapters supplied to this function, to `ReadPane` or
`RecordPaneAnswer`, or through `Options.TmuxClient` must return from
`CapturePaneID` the last `nLines` rows of the pane, counted up from the last
row with content: blank rows below it are left out, blank rows between content
rows count, and a row is blank when it is whitespace only once ANSI escape
sequences are stripped. `read-pane` returns that text and the
`expect_pane_sha256` checks hash it, so passing tmux's `capture-pane -S -<n>`
output through unchanged (history plus the whole screen) breaks `n_lines`.
They also need these optional capabilities for the corresponding fallback
paths:

- `PasteKeysTmux` defines paste framing:
  `PasteKeysPane(socket, paneID, text string) error`. It preserves text and LF in
  one paste, sends one Enter only after paste succeeds, and never retries input.
  Failures use `*TmuxCallError` with the failed text or Enter call.
- `GuardedPasteKeysTmux` is required for every ordinary Codex fallback send,
  with or without an input journal:
  `PasteKeysPaneGuarded(socket, paneID, text string, beforeWrite func(enter bool) error) error`.
  It invokes the guard immediately before paste and Enter and stops on refusal,
  with the same framing and error rules as `PasteKeysTmux`.
- `PaneTerminalTmux` is required for Claude fallback readiness: pending ordinary
  text with Enter and fresh waiting text with or without Enter. See its godoc
  for the bounded, read-only `PaneTerminalRaw` method contract, and
  [Fresh Claude input](../../docs/caller-contract.md#fresh-claude-input) for timing
  and recovery.

Adapters without a needed capability receive a pre-input `not_started`
refusal before anything is typed on that fallback path. The default client
provides all three capabilities. See each interface's godoc for its contract.

---

### ReadPane

Capture the last N lines of the agent's own pane. Default 25 lines
(`NLines` 0); no upper cap. ANSI escape codes are stripped by default
(pass `ANSI: true` to get raw bytes).

Call `c.ReadPane(api.ReadPaneParams{InstanceID: id, NLines: 50})`.
Returns `ReadPaneResult` (`.Pane` string, and `.PaneSHA256`, the SHA-256 in
lowercase hex of exactly the bytes of `.Pane`, which `SendKeys` and
`RecordPaneAnswer` take back as `ExpectPaneSHA256` with the same `NLines`;
the hash of an `ANSI: true` read never matches).
Common errors: `ErrInvalidFlags` (empty `InstanceID` or negative `NLines`),
`ErrSpawnNotFound`, `ErrTmuxCaptureFailed`, `ErrTmuxSessionConflict`,
`ErrTmuxUnresponsive`, `ErrTmuxNotAvailable` and `ErrInternal`. See
`(*Client).ReadPane` godoc and the [caller contract](../../docs/caller-contract.md).

#### `AllowPending` — surface symmetry with `send-keys`

`ReadPane` has no state guard: it can read `pending`, `ended` or `missing`
rows if their pane is still present. `AllowPending` is accepted but has no
effect.

---

### Kill

End the agent of a live row's current launch (`pending` included).
Finished rows (`ended`, `missing`) are a no-op success, not exit verification.
`Kill` does not change row state. The
[caller contract](../../docs/caller-contract.md#caller-contract) defines exit
checks and the live-row sequence.

```go
res, err := c.Kill(api.KillParams{
    InstanceID: "claude_2026-05-22T18-23-15",
})
if err != nil {
    log.Fatal(err)
}
fmt.Println(res.KillSent) // true: a kill was sent to the agent's session
```

Returns `KillResult`. `KillSent` (`kill_sent`) is true exactly when a pane
kill or a session kill was sent, including one whose call failed; false
when nothing was sent, for example for a finished row.

Errors (check them with `errors.Is` against the exported sentinels):

| Sentinel | Meaning |
|---|---|
| `ErrSpawnNotFound` | No row has this id |
| `ErrTmuxKillFailed` | Exit could not be confirmed |
| `ErrTmuxUnresponsive` | tmux did not answer usably |
| `ErrTmuxSessionConflict` | Session ownership conflicts |
| `ErrTmuxNotAvailable` | The tmux environment is unavailable |
| `ErrInternal` | The recorded session name cannot be used |

Each tmux error's class is in the
[caller contract](../../docs/caller-contract.md#caller-contract).

```go
_, err := c.Kill(api.KillParams{InstanceID: id})
switch {
case err == nil:
    // live-row success verifies exit; finished-row success is a no-op
    // follow the caller contract before relaunching the id
case errors.Is(err, api.ErrTmuxKillFailed), errors.Is(err, api.ErrTmuxUnresponsive):
    // retry later with backoff; never delete the row
case errors.Is(err, api.ErrTmuxSessionConflict):
    // stop and surface it to a human
}
```

---

### Sweep

`Client.Sweep(ctx)` returns `(SweepResult, error)` for one bounded all-agent
pass. `SweepResult.Checks` contains a `SweepCheck` per identity live at selection,
with values, three confirmation records and independent `Completion`/`Reason` fields.
The result also retains `Count`, `IDs`, `Unverified` and `UnverifiedIDs`.
`UnownedSessions` is a non-nil `[]UnownedSession`; its entries carry `InstanceID`,
`TmuxSocket`, `TmuxSessionID`, `TmuxSessionName` and `CreatedAt`. See
[Sweep results](../../docs/caller-contract.md#sweep-results) for membership,
scan scope, ordering, coverage, counters and failure handling.

The exported `Sweep` function accepts the same store, tmux, process checker,
grace, budget, clock and logger arguments as `FindMissing`. `FindMissing` and
`Client.FindMissing` remain supported delegating aliases; `SweepResult` aliases
`FindMissingResult`. Existing `FindMissingStore`, `FindMissingTmux` and
`FindMissingLogger` interfaces remain accepted. A narrow store can supply only
live identities and its available checks, so it cannot promise an all-agent
snapshot and reports unsupported coverage explicitly. Without the all-status
`RecoveryRows` capability, `UnownedSessions` is an empty array and makes no
report lookups; live-only membership cannot establish that a session has no row.

---

### Pause

`c.Pause(ctx, api.PauseParams{InstanceID: id})` is keyless for covered Claude
in any live state. It preserves Held Messages for resume and returns
`ErrSpawnNotPausable` with `NotPausableDetails` on refusal; see
[keyless pause](../../docs/caller-contract.md#keyless-pause-of-a-covered-agent).
For busy uncovered Codex it uses [keyless signal pause](../../docs/caller-contract.md#keyless-pause-of-busy-uncovered-codex),
with the same `NotPausableDetails` on shutdown refusal.
For waiting uncovered agents, typed Claude included, it types `/exit` and
can return `ErrPauseTimeout`; see
[pause outcomes](../../docs/caller-contract.md#when-pause-cannot-confirm-exit).
A finished row is a no-op, unless
a [pause claim](../../docs/caller-contract.md#standing-pause-claims) still
stands or `OnlyIfWaiting` is refused below.

`PauseParams.OnlyIfWaiting: true` ends a Covered Agent only if it is waiting
with no turn pending, else returns `ErrSpawnNotPausable` with
`api.ErrDetails(err)` a `NotPausableDetails` whose `Cause` is `"not_waiting"`,
with the raw state in `ObservedState`, or `"turn_pending"`; nothing is
changed. When the row's current launch is not covered, `true` returns
`ErrSpawnNotPausable` in any row state, `Cause` `"agent_not_covered"`;
nothing is ended. `SignalSent` is a `*bool`, nil when not known or not
applicable. `false` is the default pause. Causes, retries, standing claims and
limits are in
[Pause only if waiting](../../docs/caller-contract.md#pause-only-if-waiting).

---

### ForceDelivery

`res, err := c.ForceDelivery(api.ForceDeliveryParams{InstanceID: id})` forces
a Covered Agent's Held Messages and blocks for up to about 15 seconds. It
returns `ForceDeliveryResult`, whose `ForceResult` has `ForceID`, `Outcome`
(`api.ForceOutcomeHandedOver`, `ForceOutcomePending`, `ForceOutcomeRefused` or
`ForceOutcomeFailed`), `Reason`, `StartedAt`, `EndedAt` (`*time.Time`, nil
while pending), `CarriedPairs` and `CarriedResults` (`[]DeliveryResult`; both
never nil). Keep `res.ForceResult.ForceID` for `GetForce`. Outcomes, reasons
and errors are in
[Stored force attempts](../../docs/caller-contract.md#stored-force-attempts).

---

### GetForce and GetDelivery

`c.GetForce(api.GetForceParams{ForceID: id})` returns `GetForceResult`
(`Lookup`, `ForceResult *ForceResult`). A read's `Outcome` may also be
`api.ForceOutcomeRunning`, with `Reason` `""`, while the attempt's call has
not returned; so may `Delivery.Force` on `Get`, `GetMany` and `Status`.
`c.GetDelivery(api.GetDeliveryParams{CallerUUID: caller, DeliveryRequestID: request})`
returns `GetDeliveryResult` (`Lookup`, `Result *DeliveryResult`). `Lookup` is
`"found"`, `"unknown"` or `"retention_expired"`; the pointer is nil unless
`"found"`. `DeliveryResult` carries the Result's `Class`, `Final`, `Reason`,
`ResendSafe`, `RetryWith`, `Wait` (nil when final), target, hand-over binding,
receipt identity and `Outcome`, never the Message text. See
[Durable lookups](../../docs/caller-contract.md#durable-lookups).

## Permission relay

`(*Client).Decide` returns a `DecideResult` embedding `RequestDelivery`.
Read `Delivery` (`delivered` or `not_confirmed`), not the recorded decision.
`GetPermission` reads subsequent
delivery and `ConfirmBy`; confirmation handling is in the
[caller contract](../../docs/caller-contract.md#permission-relay).

`DecideParams.MaxWaitMs` bounds the whole call and has no default. Pass at
most your deadline minus 1 s. Timing, commit uncertainty and recovery follow
the linked contract.

Cursor uses the same methods and fields for permissions and blocking plans.
Its `HookAlive` is nil. Agent-specific rules are in
[Cursor permissions](../../docs/permissions.md#cursor-spawns).
`ErrNoOpenPermissionRequest` means no eligible request has that token.
Closed requests stay closed after `Resume`; `GetPermission` can still read
their delivery. Requests with no recorded settle instant follow
[time-derived delivery](../../docs/permissions.md#requests-with-no-recorded-settle-instant).
`ErrRelayFallenBack` carries `RelayFallenBackDetails` from `api.ErrDetails`.
For uncovered agents, `SendKeys` answers a pane request using `RequestToken`, `As`, `Key` and
`ExpectPaneSHA256`. Covered Claude uses [direct tmux](../../docs/permissions.md#answering-at-the-pane).
`RecordPaneAnswer` records an outside answer using
`RequestToken`, `As`, `ExpectPaneSHA256` and `NLines`, without typing.
`PaneAnswer` is `sent`, `outside` or `tool_ran`; `PaneAs` is the caller's claim.
`Pause` accepts no pane hash. Handling and dialog proof are defined in
[Permission relay](../../docs/caller-contract.md#permission-relay).
Local errors carry such facts in `api.DetailedError`: its `Err`
holds the catalogued sentinel (`errors.Is` sees through it) and `Details`
the object; `api.ErrDetails(err)` returns the `Details` of the first one in
`err`'s chain. Delegated `resume` uses the [raw details described below](#errors).
Without either, a required HOME-path refusal returns `{reason: "no_home"}`;
unrelated errors return nil.
Local launch-preparation refusals also carry a `DetailedError`, with
[`LaunchPreparationDetails`](#errors).
`ErrPaneChanged` (`PaneChangedDetails`),
`ErrPaneAnswerInProgress` (`PaneAnswerInProgressDetails`),
`ErrClaimTooSoon` (`ClaimTooSoonDetails`), `ErrDialogMaybeOpen`
(`DialogMaybeOpenDetails`) and `ErrTooManyIds` (`TooManyIdsDetails`)
carry it too, and so does a
pane answer's `ErrInternal` after its key was sent (`PaneKeySentDetails`).

The exported functions `api.Decide`, `api.Status`, `api.Get`, `api.List` and
`api.GetPermission` take a `RelayView`, and `api.SendKeys`,
`api.RecordPaneAnswer` and `api.Pause` (`PauseEnv`) an env holding one (the
`Client` methods pass their own); `DecideResult` embeds `RequestDelivery`.
Direct relay windows, including the cutoff helpers, clamp to 0 through
2147483 seconds and preserve valid subsecond values. Direct `api.Pause`
timeouts cap at 9223372036 seconds without applying a default. After exit
keys, a nonpositive timeout times out at the first unsuccessful state check.
Signal paths may instead refuse with `ErrSpawnNotPausable` and
`budget_exhausted` before signalling. Config files still refuse values
outside their documented ranges.

---

## Version mapping

Use the same release tag for `pkg/api` and the installed agent-director
binary: `pkg/api@v0.X.Y` requires binary `v0.X.Y`.

---

## Errors

Named errors can wrap sentinel values and structured details. Use `errors.Is`
to inspect them — never compare error strings.
Local structured errors use `DetailedError`; `api.ErrDetails(err)` returns
their typed details. Resume-related shapes are:

| Sentinel | Local detail type and fields |
|---|---|
| `ErrResumeFromMismatch` | `ResumeFromMismatchDetails`: `ResumeFrom`, and `Differs` containing only `agent`, `cwd`, `account_folder` in that order; no paths. |
| `ErrSpawnNotFound`, `ErrNoSessionId`, `ErrJsonlMissing`, `ErrJsonlNeverWritten`, `ErrAgentCapabilityUnsupported` | `ResumeFromDetails` with `ResumeFrom` only for Adoption Refusals; optional `Cause` is `transcript_empty` for an empty Source transcript. Ordinary refusals have no such details. |
| `ErrSessionInUse` | `SessionInUseDetails`: `SessionID` is the session attempted, `HolderInstanceID`, `HolderState`, and optional `ResumeFrom` when adopting. |
| `ErrSpawnNotResumable` | `NotResumableDetails`: `Cause`; `Provider` for `covering_version_unavailable`; `Provider` and `ResumeFrom` for `covering_version_lacks_resume_from`; `ResumeFrom` for `resume_from_changed` or `resume_from_launch_not_gone`. Other refusals may have no details. |

`ResumeFrom` attributes an Adoption Refusal to the Source; Target errors
omit it. See [Transcript recovery](../../docs/caller-contract.md#transcript-recovery)
for the checks and recovery, including refusals that say nothing against an
ordinary Target resume.

Delegated `resume` preserves known `errors.Is` identity; its details remain raw
`json.RawMessage` even for a known sentinel, including explicit null (nil means
omitted). Decode those details instead of assuming the local concrete type;
see [Covering-version resume](../../docs/architecture.md#covering-version-resume).
An unknown delegated name and description survive `pkg/api/errnames.Classify`;
`api.ErrDetails` retains its raw details. It has no local sentinel identity.

For local Codex resume preparation refusals, `api.ErrDetails(err)` returns
`api.LaunchPreparationDetails`. Its `Cause` is `"launch_adapter_unavailable"`
or `"goal_helper_cleanup_unverified"`; both have wire name `ErrInternal`.
Effects and retry rules are in the
[resume contract](../../docs/caller-contract.md#launch-end-resume-and-reuse).

For waiting uncovered agents, `ErrPauseTimeout` matches with `errors.Is`; `api.ErrDetails(err)`
returns an `api.PauseTimeoutDetails` value after exit keys were sent but
`ended` was not observed. Its fields are `InspectionRequired`, `ExitKeysSent`,
`ExitConfirmed` and `RowState`, with the shared meanings and recovery in
[When pause cannot confirm exit](../../docs/caller-contract.md#when-pause-cannot-confirm-exit).

For `ErrInvalidNotes`, `api.ErrDetails(err)` returns `InvalidNotesDetails`;
see [Notes](../../docs/caller-contract.md#notes).

For local `ErrCantSend`, `errors.Is` matches and `api.ErrDetails(err)` returns an
`api.CantSendDetails` with `Class`, `Reason`, `ResendSafe` and `RetryWith`.
`Limit` describes a capacity refusal; `Result` carries the owner of a
conflicting pair. Both are nil for `"agent_not_covered"`. Meanings are in
[Busy-send refusals](../../docs/caller-contract.md#busy-send-refusals).

For local `ErrSendAcceptedForceFailed`, use `errors.Is(err,
api.ErrSendAcceptedForceFailed)`; `api.ErrDetails(err)` returns
`api.SendAcceptedForceFailedDetails`, whose required `Result` is the accepted
`DeliveryResult`. `SendKeys` also returns its populated `SendKeysResult`
beside the error. Never send the Message as new; recovery and stored-force
deadlines are in [Stored force attempts](../../docs/caller-contract.md#stored-force-attempts).

```go
res, err := c.SendKeys(api.SendKeysParams{
    InstanceID: id,
    Text:       "hello",
})
if errors.Is(err, api.ErrSpawnNotInteractive) {
    // Spawn not yet ready — wait for state == "waiting"
}
```

Each method's doc comment lists its sentinels under "Errors:".
`go doc github.com/gabemahoney/agent-director/pkg/api` lists every exported
sentinel. Shared handling is in the [caller contract](../../docs/caller-contract.md);
human repairs are in [Operator actions](../../docs/operator-actions.md).
Common sentinels across verbs:

| Sentinel | Meaning |
|---|---|
| `ErrSpawnNotFound` | No row for `instance_id`, or no Source row when `ResumeFromDetails` is present |
| `ErrClientClosed` | Called after `Close()` |
| `ErrStoreNotInitialized` | Store file absent and `CreateIfMissing` is false |
| `ErrSchemaMismatch` | Incompatible schema, store id or input authority; see [Operator actions](../../docs/operator-actions.md#upgrading-the-native-input-journal) |
| `ErrOldLayout` | Default store still uses the old layout; see [Operator actions](../../docs/operator-actions.md#a-verb-refuses-with-erroldlayout) |
| `ErrSpawnNotInteractive` | The row cannot accept input under the current launch guards |
| `ErrSendKeysWhileRelayed` | A permission relay may still answer |
| `ErrRelayFallenBack` | The relay settled without acknowledgement or a recorded pane answer |
| `ErrDialogMaybeOpen` | A permission dialog is not proven gone |
| `ErrCodexTurnErrored` | Ordinary Codex text refused before input; see [Codex turn errors](../../docs/caller-contract.md#a-codex-turn-that-ends-in-an-error) |
| `ErrStoreBusy` | A bounded store operation did not finish in time |
| `ErrAlreadyDecided` | The request already has a verdict or completed pane answer |
| `ErrListInvalidLabel` | Label filter not in `key=value` form |

---

## See also

- [Caller contract](../../docs/caller-contract.md)
