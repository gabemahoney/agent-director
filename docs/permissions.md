# Permissions

agent-director layers per-launch permissions over the agent's own controls.
Claude Code merges its permission rules; Codex and Cursor use their own
permission policies. For refusal handling and recovery, see the
[caller contract](caller-contract.md#permission-relay).

## The three arrays

A Claude spawn's `permissions` block accepts three string arrays:

- `allow`: patterns the agent may execute.
- `deny`: patterns the agent must not execute. Denies override allows.
- `ask`: patterns that require permission confirmation.

Use [Claude Code's permission-rule grammar](https://docs.claude.com/en/docs/claude-code/iam#permission-rules).
A bare tool name matches every invocation of that tool. `disable_ask_user`
controls the question tool, not permission confirmations from `ask`.

Claude `resume` accepts `allow` as its only permission list, with the same rule
meaning as spawn. agent-director preserves each string and caller order. These entries
apply only to that resumed launch: omission or an empty list adds none and
carries no grant from an earlier launch; a later list supplies only its own
entries. Independently configured restrictions still apply through
[Per-tier concatenation](#per-tier-concatenation).

Codex and Cursor use their native permission controls. Input refusals are in the
[caller contract](caller-contract.md#spawn-and-template-input-refusals).

## Cursor spawns

Cursor denies questions with either value of `disable_ask_user`. This includes
direct questions and questions presented as permission requests. The agent
never waits in `ask_user` for a question answer through agent-director.

Supported permission and blocking plan requests use `check_permission`,
`get-permission`, the permission fields of `get`/`get-many`, and `decide`.
Each request has its own `request_token`. Select it by its content, not
by menu order. An independent child's requests belong to that child's row;
parent association grants no approval authority.

For Cursor, `tool_name` is the supplied action title or plan name,
`tool_use_id` is its `toolCallId`, and `tool_input` is the complete supplied
params JSON, unchanged, including options and absent versus null fields.
A plan retains its supplied name, overview, plan and optional fields;
agent-director adds no option list or session field.

`decide --decision allow` selects allow-once, or accepts the plan once;
`deny` rejects it. Neither creates a persistent rule. A persistent permission
choice requires deliberately selecting that offered option at the pane.
Read the displayed choices and the
[shared-policy limits](multi-account.md#cursor-configuration-and-data-directories).

With relay `on`, the decision window is `relay.timeout_seconds` from
admission. `confirm_by` is fixed at that deadline plus four seconds.
Caller restarts do not extend it. Cursor has no per-request hook process;
`hook_alive` and per-request hook process fields are null.

With relay `off`, requests immediately read `fallen_back`, connected pane
choices are available, and `decide` is unavailable. Native choices last
30 minutes from admission with relay off, or from relay settlement with
relay on. An attached choice uses the displayed request-specific key once,
without Enter. It competes with an API decision for that request.

Requests retain their admitted conversation.
[Conversation rotation](usage.md#fresh-cursor-use) and resume do not transfer
choices or request identities. Replayed requests provide no permission,
execution proof or readiness.

**A turn's end.** When a prompt turn completes, including cancellation,
or `/clear` or `/new` ends it, the gateway proves that turn's requests gone
with `proven_gone_how` `turn_end`, answered or not. Pending tool proofs keep
their persistence path; closed or already proven requests keep their fields.
Turn-end proof preserves decision, delivery and pane-answer records and
releases row-wide input holds and the row hold. Unanswered requests remain
undelivered and may still read as awaiting an answer; their pane keys are removed and
no new verdict can be recorded. For delivery history and input rules, see
the [caller contract](caller-contract.md#permission-relay).

Matching execution evidence can prove one request gone with
`proven_gone_how` `tool_ran`. Shell proof arrives only after the command
finishes: it requires a completed or failed `tool_call_update` for the
exact invocation, an integer exit code, and non-null string
stdout/stderr. MCP proof requires a completed update whose `rawOutput`
contains exactly `{"success":true}` or `{"error":"Tool execution error"}`.
The exact failed MCP invocation proves only dialog closure, not execution
or success; it preserves the decision, reason, delivery and pane-answer fields.
Other validated execution preserves an existing verdict and non-null reason;
it infers allow only when undecided and fills a missing reason with `tool_ran`.
Generic completion and plan acceptance supply no such proof.

Ending a Cursor launch leaves its proof fields unchanged. After resume,
requests of an earlier launch hold neither input nor pause and are omitted
from `unproven_requests`. A request with no recorded settle instant and no
launch on record still holds. For disconnects, uncertain delivery,
cancellation and proof persistence, follow the
[caller contract](caller-contract.md#cursor-operation-boundaries).

## Codex spawns

Set Codex permission rules in the `rules/` folder of the group's Codex folder.
Approval and sandbox options, and the hook-trust bypass, pass through
`agent_args` unchanged.

Each Codex launch enables `write_stdin_approval`: input to a command running
outside its sandbox asks for approval. Input to a command inside the sandbox
is never relayed. Pass `--disable write_stdin_approval` to turn the feature off.

"Always allow" at the pane adds a rule for the whole group's Codex folder.
Group folders are not a security boundary against agents that can call
agent-director. See [pane approval keys](#answering-a-codex-approval-at-the-pane).

## Per-tier concatenation

Claude Code concatenates each tier's `permissions.allow`, `deny` and `ask`
arrays, lower-precedence tier first. Higher tiers add entries, not replace them.

Tiers, lowest precedence first:

1. `~/.claude/settings.json` (user)
2. `.claude/settings.json` (project, in the launch's cwd)
3. `.claude/settings.local.json` (local)
4. agent-director's `--settings` (per-launch)
5. Managed policy (organization)

For example, `--deny "Bash(npm publish)"` adds that entry to the spawn's
effective denies. Existing user and project denies still apply.

## `disable_ask_user` config

To turn off the question tool for Claude and Codex launches:

```toml
[defaults]
disable_ask_user = true
```

The default and configuration reload rules are in
[Configuration](configuration.md#keys). Cursor denies questions with either value.

**Claude.** When true, agent-director adds `AskUserQuestion` to
`permissions.deny`. Claude Code denies every use and removes the question
tool from its deferred-tool registry. This deny is additive: caller, user
and project rules still apply. There is no per-spawn opt-out. Change the
setting for subsequent launches or use a separate home and tmux server below.

**Codex.** The current setting applies at each spawn, reuse and resume:

- When true, the question tool is off regardless of user, group, profile
  or project configuration. Asynchronous questions are denied too; the
  agent must put its question in its reply.
- Spawn arguments cannot re-enable it or override its configuration keys.
  The [caller contract](caller-contract.md#spawn-and-template-input-refusals)
  describes `ErrSpawnDeniedFlag`.
- Resume uses the current setting over stored arguments without refusing
  those arguments.
- When false, agent-director adds no restriction. Codex configuration
  controls the tool. A waiting question leaves the row `working`, not
  `ask_user`.

### One Spawn under another `HOME` or store

An alternate `HOME`, `--home`, `spawn --store-path`, or the TypeScript
client's `home` and `storePath` options alone do not isolate a spawn's
configuration or store. The caller and the pane's hooks must use the same
store. A running tmux server supplies the pane's `HOME`; `HOME` alone does
not select another tmux server.

Use a separate tmux server for another home. Create its `TMUX_TMPDIR`,
unset `TMUX`, and do not pass `--store-path`:

```sh
mkdir -p /path/to/alt-tmux
env -u TMUX HOME=/path/to/alt-home TMUX_TMPDIR=/path/to/alt-tmux agent-director spawn --cwd <dir> --agent claude --delivery busy_send
```

Put that spawn's configuration in
`/path/to/alt-home/.config/agent-director/config.toml`. Run later calls on
that store with the same environment. Claude Code also needs its own login,
user settings and first-run setup under the alternate home, or authentication
through `extra_env` (see [Multi-Account](multi-account.md)). Manage the
sessions only through that store's agent-director; see
[A session of another agent-director store](operator-actions.md#a-session-of-another-agent-director-store).

## `--dangerously-skip-permissions`

agent-director passes this flag through `agent_args` unchanged. It bypasses
Claude Code's permission engine, including the per-spawn `permissions` block.

Do not let untrusted callers spawn agents through agent-director if they
must not be able to use this flag.

## Outstanding Prompts

`outstanding_prompts` on `get` and each found `get-many` row lists that
agent's recorded relay-on and relay-off Claude Code/Codex Permission Prompts,
including its Native Subagents' prompts, until agent evidence proves them gone. It shows them
regardless of the reported state, without a settle delay. Agents that have
actually ended or been marked `missing` have no own prompts; a settled
state alone does not establish that.

| `kind` | Meaning |
|---|---|
| `open` | For entries with a recorded request, still awaiting an answer in agent-director's records. An `intent` pane answer or an unrecorded outside answer leaves it open; for requests with a recorded settle instant, so does a verdict without acknowledgement. Tokenless Claude/Codex relay-off prompts stay open even after a pane answer, because agent-director records no answer for them. |
| `answered_may_still_show` | No longer awaiting an answer in the records. Relay acknowledgement and completed pane answers change the kind without establishing agent receipt, execution or disappearance. |

Requests with no recorded settle instant keep their
[time-derived rules](#requests-with-no-recorded-settle-instant).
Entries backed by a recorded request carry it in `request`; tokenless
Claude/Codex relay-off entries have `request: null` and no `request_token`.
A `prompt_id` is opaque and is only
for equality comparisons.
Either kind leaves the array when the agent proves the prompt gone. The
[hook proof rules](hooks.md#hooks-that-prove-a-requests-dialog-gone) cover
tokenless Claude/Codex relay-off prompts; the [dialog hold](#the-dialog-hold)
covers recorded requests.
A Codex Native Subagent's prompt remains until its Codex agent ends.
Presence and kind grant no
authority to answer; follow the [caller procedure](caller-contract.md#permission-relay).

The array covers only known, counted prompts:

- A hook that never reaches agent-director gives no entry: every Droid
  and OpenCode prompt, a missing or failed hook, and an agent launched
  outside agent-director.
- `subagent_id: null` means no Native Subagent ID was reported; it does
  not establish main-agent origin.
- Cursor coverage is not claimed.
- Relay-off prompts raised before the first version that records them
  never appear; there is no backfill. A newly handled hook from an
  already-running launch can record a prompt.
- A relay-off record whose proving hook or row end was handled by an
  earlier version can keep reading open until a later launch, or show
  again if its agent revives the row.

An empty array means no known counted prompt, not a clear screen.

Each `list` row adds only a `prompt_marker`: `count` counts distinct
Outstanding Prompts in its Family, and `owner_ids` lists each owning agent
once, ordered by its oldest counted prompt's `requested_at`, then owner ID.
It carries no prompt detail. Filters and limit select returned rows without
reducing their Families: `--parent X` selects direct children, each with
its own marker; `--state check_permission` remains a state/display filter.

A Family includes the row and all descendants through stored parent links,
including below retained `ended` or `missing` intermediates. An actually
ended or missing owner contributes no own prompts; its live descendants
can still populate its marker and summary. Reported state alone proves
neither membership nor disappearance of a prompt.

`get` and each found `get-many` row also carry `family_outstanding_prompts`,
the Family Summary. Each prompt appears once, with its owning `instance_id`
beside the existing prompt fields. Entries are ordered by `requested_at`,
owner ID, then entries with a `request` before tokenless entries, then record
order within each group. That tie-break provides determinism, not chronology
across groups. The kinds, attribution, proof and
coverage rules above apply to both own prompts and Family prompts.

A zero marker (`count: 0`, `owner_ids: []`) or empty summary means only no
known counted prompt; null means unknown. For busy-read behavior and recovery,
see the [caller contract](caller-contract.md#permission-relay).
Neither null nor an empty value proves a clear screen.

A marker agrees with a later summary only if no prompt or parent link
changes between readings. Prompts can be recorded or Proven Gone, and
Families can change as agents expire, resume or are reused. For the two-call
discovery procedure and per-field reading rules, see
[Permission relay](caller-contract.md#permission-relay).

## Relay mode

Launch with `relay_mode` `on` (`--relay-mode=on`) to answer permission
requests through agent-director. Relay mode stays fixed for the launch.
The default and override are in [Configuration](configuration.md#keys).

Each request has its own token and moves the row to `check_permission`.
Discover [Outstanding Prompts](#outstanding-prompts) through `list` markers
and `get-many` summaries, or an agent's `get`, even after the main turn ends.
`permission_requests` on `get` and `get-many` shows unanswered requests only
while the raw state is `check_permission`. Read the intended request before deciding:

```sh
agent-director get-permission --request-token <token>
agent-director decide --instance-id <id> --request-token <token> \
    --decision allow --max-wait-ms 2000
```

Use `--decision deny` to reject. Only the first accepted verdict is recorded.
`--max-wait-ms` (`max_wait_ms` over MCP and in the TypeScript client) bounds
the whole call and has no default. A caller with a deadline should pass
at most that deadline minus one second. Without it, store waits use
`[store] busy_timeout_ms`.

`decide` waits at most one second for acknowledgement and returns the
[delivery fields](#delivery). For polling, subagent requests across main-turn
changes and all refusals, follow
[Permission relay](caller-contract.md#permission-relay).

For Claude and Codex, the row's own agent and its Native Subagents are
relayed, not an independent nested agent process or teammate pane. See
[Hooks](hooks.md).

Timeout defaults, ranges, overrides and the Claude/Codex decision window
are in [The relay hook's time limit](configuration.md#the-relay-hooks-time-limit).
Cursor uses the [request bounds above](#cursor-spawns).

### Fail-closed boundary

Relay failures and uncertain acknowledgements are covered in the
[caller contract](caller-contract.md#permission-relay).

### The relay on Codex rows

Codex uses the shared decision and delivery fields, with guarded `send-keys`
pane answers; covered Claude uses direct tmux for keys.
With relay off, a Codex permission prompt moves the row to
`check_permission` and is answered at the pane.

#### What is relayed

Codex's native approval and sandbox settings determine which calls ask.
The relay sees those requests, not calls Codex runs without asking or
refuses outright.

| What Codex asks about | `tool_name` | `tool_input` |
|---|---|---|
| A shell command outside the sandbox, including a retry after sandbox refusal | `Bash` | `command`, and `description`: the model's reason |
| A file edit outside writable roots | `apply_patch` | `command`: the whole patch |
| Input to a command outside the sandbox | `write_stdin` | `chars`, the command's session and other call fields |
| An MCP tool call, including agent-director's own tools | `mcp__<server>__<tool>` | The call's arguments |
| Network access through the managed proxy | `Bash` | The attempted `command`; `description`: `network-access <scheme>://<host>:<port>` |

The MCP server name is the one in Codex configuration. `tool_use_id` is
always null; fields Codex does not supply are null or empty. Dialog order
can differ from request order. Match the displayed command or patch to
the request before answering.

#### Answering a Codex approval at the pane

For a token-bearing relay-on request, read the dialog's displayed keys.
For a shell command, `y` allows once,
`p` allows and adds a rule for commands with that prefix, and `Escape`
denies. A file edit uses `a` for its persistent choice. Both persistent
choices use `--as allow`.

```sh
agent-director read-pane --instance-id <id>
agent-director send-keys --instance-id <id> --request-token <T> \
    --as allow --key y --expect-pane-sha256 <H>
```

Use the [pane-answer rules](#answering-at-the-pane) below.

Codex can abandon a relay-on request by terminating the code cell waiting
on approval, then keep working with no dialog and without running the
command. The agent isn't blocked even if the row stays `check_permission`.
Never send a key to a working Codex pane that shows no dialog: `Escape`
interrupts the turn. Follow
[Abandoned Codex permission requests](caller-contract.md#abandoned-codex-permission-requests)
for `ErrRelayFallenBack` recovery.

#### Startup files that print

Keep shell startup files silent, as
[The shell between Codex and the hook](hooks.md#the-shell-between-codex-and-the-hook)
says. Diagnosis and repair belong in
[A Codex agent shows its own approval dialog after a relayed verdict](operator-actions.md#a-codex-agent-shows-its-own-approval-dialog-after-a-relayed-verdict).

#### How the hold differs on Codex rows

A main-agent `Stop` or Interrupt can prove eligible main requests gone.
A Codex `SubagentStop` cannot prove a subagent's request gone; its native-input
hold lasts until the agent ends. Its row hold follows the
[owner rule](caller-contract.md#permission-row-holds). For interruption, lost hooks and stopping a
held row, follow the [caller contract](caller-contract.md#permission-relay).

### A request of a finished spawn is closed

Requests close when their spawn ends or is marked `missing`, and stay
closed after resume. They disappear from `permission_requests`, but remain
readable with `get-permission` while retained. Closure does not authorize
a response. The [caller contract](caller-contract.md#permission-relay)
defines refusal handling.

### Delivery

`decision` is the recorded verdict, not proof of receipt or execution.
Read it together with `delivery`, `pane_answer` and the proof fields.
A request can have `decision` `allow` with `delivery` `fallen_back`.

| Field | Meaning |
|---|---|
| `request_token`, `request_id` | Request identity; use the token to read or answer that request. |
| `tool_name`, `tool_input` | The requested action and its supplied input. |
| `requested_at` | When the request was recorded. |
| `decision`, `decided_at` | The recorded verdict and its time; null until recorded. An outside `unknown` claim has a null decision. |
| `decision_reason` | Verdict annotation, described below. |
| `delivery` | `delivered`: durable relay acknowledgement before output, not proof of receipt, execution or dialog closure. `not_confirmed`: no acknowledgement yet. `fallen_back`: no acknowledgement and fallback established as below; completed pane answers also read this way. It does not say whether a native prompt waits. |
| `confirm_by` | Fixed fallback cutoff when hook liveness is unknown: Claude/Codex hook start plus its configured relay timeout plus two seconds; Cursor decision deadline plus four seconds. |
| `hook_alive` | Whether the per-request relay hook runs: true, false, or null when unknown. Always null for Cursor. |
| `hook_gone_at` | When a reader first found fallback; null until recorded. |
| `attempted_decision`, `attempted_at` | A verdict refused with `ErrRelayFallenBack` and its time. These are history, not an answer. |
| `tool_use_id` | Cursor's `toolCallId`; null for Claude and Codex. |
| `pane_answer` | `none`: no pane answer recorded through agent-director; `intent`: started, key delivery unknown; `sent`: key sent or native Cursor choice recorded; `outside`: answer recorded with `record-pane-answer`; `tool_ran`: validated Cursor execution. The last three close the request, but only execution proof establishes the matching dialog gone. |
| `pane_as` | The pane answer's claimed verdict, `allow`, `deny` or `unknown`; null if none. |
| `proven_gone_at`, `proven_gone_how` | When and how agent evidence proved the dialog gone: `tool_ran`, `tool_batch_end`, `turn_end` or `agent_gone`; null until proven. See [The dialog hold](#the-dialog-hold). |
| `unproven_since` | When a request stopped awaiting an answer without proof of dialog closure. Null while it awaits an answer or after proof. |

`decision_reason` values are `operator` (API deny), `timeout` (relay timeout),
`find_missing` or `ended` (spawn closure), `pane` (pane choice), `pane_outside`
(outside claim), and `tool_ran` (Cursor execution). API allow initially has
no reason. Cursor execution can fill a missing reason without replacing an
existing verdict or non-null reason; failed MCP proof leaves both unchanged.
Treat unknown reasons as opaque annotations, not writer identities.

These delivery rules apply to requests with a recorded settle instant.
Without an acknowledgement or completed pane answer, Claude/Codex delivery
depends on the relay hook:

- Observed alive (`hook_alive` true): `not_confirmed`, even past `confirm_by`.
- Observed gone (`hook_alive` false): `fallen_back`, even before `confirm_by`.
- Uncheckable (`hook_alive` null): `not_confirmed` before `confirm_by`, then
  `fallen_back`. Cursor has no per-request hook and uses this time cutoff.

[Requests with no recorded settle instant](#requests-with-no-recorded-settle-instant)
use time-derived delivery.

**Which requests readers show.** `get` and `get-many` include
requests still awaiting an answer in `permission_requests` when the raw
state is `check_permission`. They also include
`unproven_requests`: requests holding the dialog on a live row, including
ones whose records already read answered. Discover prompts after a main
turn ends through [Outstanding Prompts](#outstanding-prompts); follow each
known token with `get-permission`.

**The row after the last answer.** An unanswered, unproven request blocks
a move to `working` subject to the [owner rule](caller-contract.md#permission-row-holds).
Once none holds, a later agent report moves the row.
For Cursor with relay on, a delivered verdict alone leaves the row in
`check_permission`, with `permission_requests` empty once no request awaits
an answer. After a delivered deny, no execution proof follows, so the row
waits for the turn's Stop unless a later allowed invocation supplies proof.
For an allowed tool invocation that supplies [execution proof](#cursor-spawns),
a mid-turn move to `working` waits for completion and matching proof, and
requires an open prompt turn, no rotation and no other request holding the
row. Turn completion can instead settle the row as `waiting` without
execution proof, including after plan acceptance. Late proof
resolves only its request's hold; it does not write `waiting` or replay a
turn-end report. For detecting later requests without a state change and
for recovery, see the
[caller contract](caller-contract.md#permission-relay).

Retained requests remain readable after closure. Request retention settings
are in [Configuration](configuration.md#keys).

### Requests with no recorded settle instant

A request with no recorded settle instant, hook identity or confirmation
uses time-derived delivery:

- `confirm_by` is `requested_at` plus the relay window plus two seconds;
  `hook_alive` is null.
- Before `confirm_by`, delivery is `not_confirmed`. At or after it,
  delivery is `delivered` if a verdict other than a closure deny
  (`find_missing` or `ended`) is recorded, otherwise `fallen_back`.
- These rules also apply when closed. Derived delivery grants no authority
  to respond or infer receipt.

For decisions, retained holds and recovery, follow the
[caller contract](caller-contract.md#permission-relay).

### Unanswered permission requests

No timer moves a known waiting permission request to `needs_intelligence`.
Monitor [Outstanding Prompts](#outstanding-prompts), including after the
row leaves `check_permission`; keep following known tokens with
`get-permission`. See
[Needs-intelligence and idle-screen rows](caller-contract.md#needs-intelligence-and-idle-screen-rows).

### Send-keys interaction

Covered Claude ordinary Messages are accepted while delivery is Held by state
or a request that [holds the row](caller-contract.md#permission-row-holds).
They never answer a request or change its permission. Use `decide` for an eligible relay answer, or the
[pane procedure](#answering-at-the-pane) after inspecting the request.
To stop or reconnect covered Claude, use
[keyless pause and resume](caller-contract.md#keyless-pause-of-a-covered-agent).

For uncovered `send-keys`, permission guards apply in every live state, not only `check_permission`.
For `ErrSendKeysWhileRelayed`, `ErrRelayFallenBack`, `ErrDialogMaybeOpen`,
pane-answer refusals and retry rules, follow the
[caller contract](caller-contract.md#permission-relay).

To stop busy uncovered Codex, use
[keyless pause](caller-contract.md#keyless-pause-of-busy-uncovered-codex).
For other uncovered held spawns, use `kill`, or have a person or an LLM inspect
and exit it at the pane:

1. Read the pane. Close any fallen-back request with a token-specific
   pane answer, or `record-pane-answer` if already answered. Answer any
   remaining dialog after inspecting it.
2. For a working Codex row, follow the
   [known Codex limit](caller-contract.md#permission-relay) first.
   Read the pane again and check that the agent's prompt is empty.
   `send-keys` does not clear a draft before appending `/exit`.
3. Send `/exit` with that read's `pane_sha256`:

   ```sh
   agent-director send-keys --instance-id <id> --text /exit \
       --expect-pane-sha256 <H>
   ```

4. Poll `get` or `status` until the row reads `ended`: `send-keys` does
   not wait for exit as `pause` does.

For Cursor turn-end recovery and gateway refusals, follow
[Cursor input outcomes](caller-contract.md#cursor-input-outcomes).

### The dialog hold

A delivery acknowledgement or pane-answer record does not prove the dialog
gone. On covered Claude, ordinary Messages follow the
[row-hold rule](caller-contract.md#permission-row-holds); keyless `pause` remains
available. A [Claude pane denial without a turn end](caller-contract.md#claude-pane-denial-without-a-turn-end)
can leave that hold in place indefinitely, even at an empty input prompt.
On uncovered relay-on rows, it holds plain input without a
pane hash and holds waiting `pause`.
[Busy Codex pause](caller-contract.md#keyless-pause-of-busy-uncovered-codex) bypasses
that hold. Cursor requests from an earlier launch are
excluded; requests with no launch on record still hold.

Proof comes from the agent, not from the caller's answer record:

- `tool_ran`: validated matching Cursor invocation evidence, as
  [defined above](#cursor-spawns). Claude and Codex requests cannot use it.
- `tool_batch_end`: a qualified main-agent Claude `PostToolBatch` proves
  matching main-agent requests gone after an allow or a deny. The relay hook
  must be gone, the request's tool name and parsed input must exactly match a
  call in the completed batch, and the request must belong to the current
  launch, life and session. The turn generation sampled for the callback
  must remain unchanged through the proof write. The request must have been admitted
  strictly before the hook started, in milliseconds, and be within the
  request-ID ceiling sampled at entry. Missing origin evidence does not
  qualify a request. Rewritten input or a lost batch hook leaves it held
  until a later applicable proof, such as turn end. Subagent requests are
  unaffected; `tool_use_id` stays null. For hook registration and when it
  takes effect, see [Hooks](hooks.md#claude-tool-batch-proof).
- `turn_end`: eligible main-agent requests recorded before the main turn's
  end, or a Claude subagent's requests recorded before its `SubagentStop`,
  subject to the [hook-start cutoff](caller-contract.md#lost-end-of-turn-reports).
  A missing child ID alone never establishes main-turn eligibility.
  For Cursor's turn-end proof and tool-proof exceptions, see
  [Cursor spawns](#cursor-spawns).
- `agent_gone`: a non-Cursor spawn ended, was marked `missing`, or resumed.
  Cursor launch closure leaves proof unchanged.

An independent child's or unknown-origin request gains no dialog proof from the
parent's work or life change; its row hold follows the
[owner rule](caller-contract.md#permission-row-holds). Cursor proves every request of the
completing prompt turn gone regardless of origin, answered or not, subject to
the tool-proof exceptions in [Cursor spawns](#cursor-spawns).
Row-wide relay and fallback holds can remain after dialog proof, except Cursor
turn-end proof.
For hold handling, pane hashes and `pause`, use the
[caller contract](caller-contract.md#permission-relay).

### Answering at the pane

Read the owner's pane before choosing a key. For a recorded request with a
token, including Cursor with relay off, match its dialog and confirm it is
still answerable: no closed or proven-gone request and no uncertain response
already in flight.
Follow the relay and timing checks in the
[caller contract](caller-contract.md#permission-relay).
For a tokenless Claude/Codex relay-off prompt, stop if inspection shows no
dialog.

**Covered Claude.** The source advice is: "send the text alone, and use tmux with record-pane-answer for keys on the pane".
Read `get` for `tmux_socket` and `tmux_session_name`. On that socket, find the
named session's `$N` id and verify its five-field `@ad_owner` label names that
session, this row and this store ([ownership procedure](operator-actions.md#inspect-and-end-a-session-by-hand)).
Select only the pane whose `@ad_pane` is the label's launch token followed by
that pane's own `%N` id:

```sh
agent-director get --instance-id <id>
tmux -u -S '<socket>' list-sessions -F '#{session_id} #{session_name}'
tmux -u -S '<socket>' show-options -t '<session id>' -v @ad_owner
tmux -u -S '<socket>' list-panes -s -t '<session id>' -F '#{pane_id} #{@ad_pane}'
agent-director read-pane --instance-id <id> --n-lines 25
tmux -u -S '<socket>' send-keys -t '<verified pane id>' Escape
```

`Escape` is only an example: send the key you just judged appropriate for
that exact request. For Claude's `Escape` or "No" interruption and recovery,
see [Claude pane denial without a turn end](caller-contract.md#claude-pane-denial-without-a-turn-end).
If ownership is uncertain, stop for a human to
[inspect the session](operator-actions.md#inspect-and-end-a-session-by-hand).
Direct tmux has no hash guard; recheck if the pane changes and never replay
an uncertain key. For an eligible recorded request with a token, take a
fresh normal `read-pane` after the outside answer and use its hash with
`record-pane-answer` below. This records no new input. For a tokenless
Claude/Codex relay-off prompt, stop after verifying the pane following any
input; there is no outside-answer record to make.

**Uncovered agents.** For tokenless Claude/Codex relay-off prompts, follow
[inspected input](caller-contract.md#inspected-input-past-a-dialog-hold),
verify the pane afterward, then stop without `record-pane-answer`.
For a token-bearing request, use the guarded agent-director pane answer:

```sh
agent-director read-pane --instance-id <id>
agent-director send-keys --instance-id <id> --request-token <T> \
    --as deny --key Escape --expect-pane-sha256 <H>
```

`--as allow|deny`, `--key` and `--expect-pane-sha256` are required.
Do not supply `--text`. The key is one named key (`Escape`, `Enter`,
`Up`, `Down`, `Tab`) or one character; it is sent once, with no appended
Enter. Use the key shown for that request, especially on Cursor.

`H` is `pane_sha256` from the `read-pane` you judged. Use the same
`--n-lines` for both calls (default 25) and a normal, ANSI-stripped read,
not an `ansi` read. agent-director compares the bytes, not the screen's
meaning. `--as` is your claim. Cursor also checks that a sent claim
matches the selected option before answering the runtime.

For the known limit on inspected sends and `record-pane-answer` while
Codex is working, follow
[Permission relay](caller-contract.md#inspected-input-past-a-dialog-hold).

An attached Cursor menu choice is recorded automatically. For an eligible
recorded request with a token whose outside answer has not been recorded,
record it without typing anything:

```sh
agent-director record-pane-answer --request-token <T> \
    --as unknown --expect-pane-sha256 <H>
```

Use `--as allow` or `--as deny` only if you saw the answer. Pass the same
`--n-lines` as the inspected read. This records `pane_answer` `outside`
and `decision_reason` `pane_outside`; it neither authorizes Cursor approval
nor proves the dialog gone. `--as` is an unchecked caller claim; a later
`PostToolUse` does not correct it. Timing and refusal handling belong in the
[caller contract](caller-contract.md#permission-relay).

For plain input, `send-keys --text` appends Enter; `--no-enter` omits it,
and `--key` sends one key without text or an appended Enter.
Never pass `--expect-pane-sha256` blindly from an automatic flow: it means
a person or an LLM judged that exact screen.
