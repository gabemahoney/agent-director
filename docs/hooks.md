# Hooks

agent-director adds state-tracking hooks to supervised Claude Code and Codex
launches without replacing your own hooks. Cursor reports through its managed
gateway. These reports supply the states returned by `status`, `get`,
`get-many` and `list`.

[Settings](settings.md) describes the launch settings. [Permissions](permissions.md)
owns the permission relay. For Claude Code's own hook configuration, see its
[hooks reference](https://docs.claude.com/en/docs/claude-code/hooks).

## The twelve state-tracking hooks

Every Claude launch registers `SessionStart`, `UserPromptSubmit`, `PreToolUse`,
`PostToolUse`, `PostToolUseFailure`, `Stop`, `StopFailure`, `Notification`, `SessionEnd`,
`PermissionRequest`, `SubagentStart` and `SubagentStop` through `--settings`.
The entries run the absolute path of `agent-director` in exec form.
Use the Claude Code version in [Requirements](install.md#requirements).

| Event | Reported state |
| --- | --- |
| `SessionStart` | `waiting`, except the [active-state preservation rule](#sessionstart-active-states); records the current `session_id` |
| `UserPromptSubmit` | `working` |
| `PreToolUse` | `working`, or `ask_user` for `AskUserQuestion` |
| `PostToolUse`, `PostToolUseFailure` | `working` |
| `Stop` | `waiting` |
| Main-agent `StopFailure` (no `agent_id`) | `waiting` after an API-error turn end |
| Child or helper-fork `StopFailure` (with `agent_id`) | State unchanged; soft refresh only |
| Main-agent `Notification` with `notification_type: idle_prompt` | Returns `working` to `waiting`; can also release stale relay state as described below |
| Other `Notification` | State unchanged |
| `PermissionRequest` | `check_permission` |
| `SessionEnd` with cause `logout`, `prompt_input_exit` or `exit` | `ended` |
| Other `SessionEnd`, including `clear` and `compact` | State unchanged |
| `SubagentStart`, `SubagentStop`, unknown events | State unchanged |

An unchanged-state report refreshes `last_seen_at`. Permission requests can hold
moves to `working` under the [row-hold rule](caller-contract.md#permission-row-holds);
see [PermissionRequest relay path](#permissionrequest-relay-path).
Subagent session events do not change the main session.

For Claude, a non-string value of `session_id`, `source`, `origin`,
`turn_id`, `prompt` or `prompt_id` counts as missing; state and subagent
tracking continue. This includes `null`.

State reads apply the configured [settle time](configuration.md#settle-time-state).
`ended` is visible immediately.

### SessionStart active states

For Claude and Codex, a `SessionStart` from the current launch keeps `working`,
`check_permission` or `ask_user` when its non-empty session id matches the
row's recorded id, whatever its source. `source: "compact"` also keeps these
states across a session-id change. A preserved state starts no new settle
time and keeps the idle evidence used by permission recovery. Session identity
and transcript updates, and Claude's busy-send startup handling, still apply.

Other cases report `waiting`, including a new launch or a different session
such as a real `/clear`. Activity under a new session id while the row still
records the old one does not establish a match for a later `SessionStart`.

### Startup ordering limit

Only `SessionStart` waits for the launch's pane identity to be recorded.
An ordinary hook such as `UserPromptSubmit` arriving before that write is
dropped as `no_pane_recorded` and never replayed. `SessionStart` can then
report `waiting` while the agent processes that prompt.

Correctness in this window relies on assumption D1: ordinary hooks follow
`SessionStart`'s write. Neither agent's hook documentation guarantees this
ordering for `UserPromptSubmit`. For caller handling, see
[Pending rows and startup screens](caller-contract.md#pending-rows-and-startup-screens).

### Store waits can lose hook reports

`SessionStart`, `UserPromptSubmit`, `PostToolUse`, `Stop` and the idle-prompt
`Notification` can still be killed by a long store wait before they record
their result. Their deadlines are not guaranteed. For recovery and the
lost-turn-end exception, see the
[caller contract](caller-contract.md#lost-end-of-turn-reports).
[Maintenance](maintenance.md#scheduling-the-sweeps) covers scheduling recovery.

### The idle-prompt Notification

Claude Code arms `idle_prompt` only after a composer submit and normally sends
it about 60 s after the main turn ends. A wake-only covered agent therefore
depends on `Stop`, `StopFailure` or
[qualified transcript recovery](caller-contract.md#lost-end-of-turn-reports).
Before Claude Code 2.1.288 it can fire while a background subagent is still running
(see Limits below). A main-agent idle notification returns `working` to
`waiting`; other states remain unchanged except for
[stale relay state](#a-relay-row-left-in-check_permission).

Limits:

- On Claude Code 2.1.280 through 2.1.287, the idle-prompt Notification
  can fire while a background subagent is still running; 2.1.288 and later
  wait until background subagents finish. If that subagent's hook had
  moved the row to `working`, the row reads `waiting`, possibly while
  the subagent's tool still runs, until the subagent's next tool hook.
- State can lag until this notification arrives. A tool hook arriving after
  it can report `working` again. A notification overlapping a new turn can
  temporarily report `waiting` when the
  [current-turn checks](caller-contract.md#lost-end-of-turn-reports) cannot
  establish that it is superseded.

To disable Claude Code's prompt-suggestion background work, set
`CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false` through the spawn's `extra_env`.

### API-error turn ends

A current main-agent `StopFailure` reports `waiting`, proves eligible permission
requests gone with `turn_end`, supplies eligible steer take evidence, closes
stale subagent launch claims and re-signals Held Messages. An absent
`background_tasks` field does not close running children. A child's or helper
fork's `StopFailure` carries `agent_id` and only soft-refreshes the row; it
supplies none of those turn-end effects.

`StopFailure` runs with Claude Code's native `async: true`, keeping it out of
Claude's shutdown sweep of running hook commands
([upstream issue](https://github.com/anthropics/claude-code/issues/101420)).
There is no fixed-time guarantee for its write. For the current-turn checks
on each effect, hookless turn ends and remaining delayed-event limits, see
[Lost end-of-turn reports](caller-contract.md#lost-end-of-turn-reports).

### Claude tool-batch proof

Covered Claude launches and typed relay-on Claude launches register one
synchronous exec-form `PostToolBatch` entry. It reports no state and returns
no permission decision. With relay on, it first attempts
[`tool_batch_end` dialog proof](permissions.md#the-dialog-hold), then offers
busy-send steer delivery when covered. Typed relay-off launches do not
register this hook. Launch settings take effect at spawn, relaunch or resume;
an already running launch needs relaunch or resume to acquire the hook.

### Busy-send delivery to a covered Claude launch

A covered Claude launch also registers synchronous exec-form `PreCompact`
and `PostCompact` entries. They leave lifecycle state unchanged;
`PreCompact` holds ordinary delivery and wake hints, and `PostCompact` or
compact `SessionStart` completes that hold. Typed Claude, Codex and Cursor
do not register these entries. Existing launches acquire them only on
relaunch or resume. See [Covered Claude compaction](caller-contract.md#covered-claude-compaction)
for all clears, force bypass and the attribution and missing-completion limits.

The measured manual `/compact` order on Claude Code 2.1.346 is
`PreCompact` → compaction `SubagentStop` → `SessionStart` with source
`compact` → `PostCompact`, with no `UserPromptSubmit` or `Stop`.
`SubagentStop` does not complete the hold. Both completion orders are
accepted; the second completion is a no-op for that hold.

A Claude launch that busy send covers registers a delivering `FileChanged`
entry with no matcher and `asyncRewake`, followed by a watch-only entry whose
matcher is the absolute wake path and whose `hooks` list is empty. These and
the [shared `PostToolBatch` entry](#claude-tool-batch-proof) report no state.

A second `SessionStart` entry matches `startup|resume` and uses `asyncRewake`
with no explicit timeout. It repeats the session/state write, preserving
[active states](#sessionstart-active-states), then attempts one ordinary
hand-over of eligible Held Messages without a file notification. It returns
no `watchPaths` and touches no file. Compact and clear use the synchronous
entry and FileChanged route. Complete startup/resume output uses the same
stderr/exit-2 policy below.

The private wake file exists before Claude starts; Claude watches it during
process setup, before SessionStart. The synchronous `SessionStart` normally
returns no `watchPaths` and touches once for eligible Held Messages after its
own update is recorded. Paths the matcher cannot name use SessionStart's
`watchPaths` instead; see the [wake-delivery gaps](caller-contract.md#wake-delivery-gaps).

The wake file carries no content. Outside the compaction hold, agent-director
touches it when it accepts a Message, and again at a current main-agent
`Stop`, `StopFailure` or idle-prompt
`Notification` while Messages are Held, or claimed by a
[force call that never ended](caller-contract.md#stored-force-attempts).
A confirmed [transcript turn recovery](caller-contract.md#lost-end-of-turn-reports)
can also touch it once under the conditions in that contract. This is a
best-effort wake hint for the owned `FileChanged` callback.
On any FileChanged callback of its launch, whatever `file_path` names, the
delivering hook checks the agent again. It either writes
one whole prompt to stderr and exits 2, so Claude Code hands that prompt to
the agent as [Stop-hook feedback](caller-contract.md#wait-turn-delivery-and-waits),
or writes nothing and exits 0:

- Ordinary delivery writes a prompt of Held Messages only when the main agent
  is idle at its prompt, no request [holds the row](caller-contract.md#permission-row-holds),
  and agent-director has
  [evidence the agent took](caller-contract.md#busy-send-coverage) every
  earlier delivered prompt.
- While a [force](caller-contract.md#stored-force-attempts) call runs, the
  hook writes only that force's next prompt, one per touch, whether the agent
  is working, in a dialog or compacting. Only the force call touches the file
  for its next prompt.

The main agent's `UserPromptSubmit` records agent-director's sighting of its
own prompt: evidence the agent took it, and a force prompt's admission. It
and the synchronous `SessionStart` also finish a force call that never
ended, once its deadline has passed: its never-issued Messages return to Held,
and the wake file is touched when any did. Neither issues a prompt.

A main `UserPromptSubmit` can also carry an optional valid UUID `prompt_id`
for [transcript recovery and end-report correlation](caller-contract.md#lost-end-of-turn-reports).
Main end reports can carry it too. It is separate from prompt-sighting evidence
and grants no input or permission authority. A missing or invalid start ID
disables transcript recovery for that turn. A missing or invalid end ID cannot
identify a predecessor.

When a batch of the main agent's tool calls finishes, the `PostToolBatch`
hook can hand [Steer Turn](caller-contract.md#steer-turn-delivery) Messages
into the running turn after attempting permission proof. It writes at most
one prompt to stdout, as
`{"hookSpecificOutput":{"additionalContext":"<prompt>","hookEventName":"PostToolBatch"}}`
and a newline, or nothing, and always exits 0. It returns no permission
decision. It too first finishes a force call that never ended.

- A spawn's own startup prompt always goes first, forced or not.
- Repeated touches never deliver a Message twice.
- A lost touch leaves Messages Held until the next eligible event.
- Subagent and teammate hooks never deliver or record a sighting.
- A sighting shows that the agent took the prompt, not that it acted on it.

Results, waits and recovery are in [Covered sends](caller-contract.md#covered-sends);
force outcomes by agent state, and the sighting limits, in
[Claude Code force capability](caller-contract.md#claude-code-force-capability).

## Cursor reporting

Cursor reports startup, conversation changes, submitted prompts, completed
turns and intentional termination through the managed gateway, not optional
user tool hooks or pane-text matching.

Confirmed startup reports `waiting`, accepted input reports `working`, and
completed turns report `waiting`. Intentional termination reports `ended`
only after the runtime exits. Launch return and pre-trust results do not
confirm readiness. Reporting remains enabled with `inject_help_hook` off or
`no_pre_trust` on.

See [Fresh Cursor use](usage.md#fresh-cursor-use) for conversation handling,
[Cursor permissions](permissions.md#cursor-spawns) for authorization, and
[Cursor operation boundaries](caller-contract.md#cursor-operation-boundaries)
for failed or uncertain operations.

## Hooks from a Codex agent

Codex launches use `agent-director hook --agent codex`. The default without
`--agent` is `claude`; `cursor` is reserved for the managed Cursor reports.

### The Codex entry set

Every Codex spawn, reuse and resume adds eight entries on the command line.
It writes no hook configuration to your Codex folder.

| Event | Time limit |
| --- | --- |
| `SessionStart` | 600 s |
| `PreToolUse`, `PermissionRequest` | `[relay] timeout_seconds` |
| `SessionEnd`, `Interrupt` | 3 s |
| `UserPromptSubmit`, `PostToolUse`, `Stop` | Codex's default |

With `inject_help_hook` on, a `SessionStart` help entry is added with
`additionalContextLimit = 4000`. With `disable_ask_user` on, an additional
`PreToolUse` entry blocks the asynchronous question tool; see
[Permissions](permissions.md#disable_ask_user-config).

agent-director's entries are trusted even with `no_pre_trust` or failed
pre-trust. They do not replace or disable user, group or project hooks, or
change those hooks' recorded trust. Codex configuration must permit these
hooks to run; see [Codex hook configuration](operator-actions.md#a-codex-row-stays-pending-or-goes-missing-for-another-reason).

### The Codex states

| Event | Reported state |
| --- | --- |
| `SessionStart` | `waiting`, except the [active-state preservation rule](#sessionstart-active-states); records `session_id` |
| `UserPromptSubmit` | `working` |
| `PreToolUse`, `PostToolUse` | `working`, subject to permission holds; a late hook from an ended main turn leaves state unchanged |
| `Stop`, main-agent `Interrupt` | `waiting` |
| `PermissionRequest` | `check_permission` |
| `SessionEnd` | End report only; see [How a Codex row ends](#how-a-codex-row-ends) |

Codex question tools report `working`, never `ask_user`. Codex sends no
idle-prompt Notification and registers no `PostToolUseFailure`, `Notification`,
`SubagentStart` or `SubagentStop` entry. Such events, if manually registered,
leave state unchanged. Subagent session events are ignored, but subagent and
internal-thread tool and permission events, such as `/review`'s, still move
the row even though Codex subagent records are not tracked.

### The Codex turn

`Interrupt` is Codex's Esc and ends the current main turn. `Stop` and
`Interrupt` report `waiting`; late tool hooks from an ended main turn do not
return it to `working`.

`get` and `get-many` independently return `last_turn_errored` observed from
the current rollout; the next observed turn start clears it, not a hook or
menu answer. For that signal, the ordinary-text hold and recovery of a turn
that sends no end hook, follow
[A Codex turn that ends in an error](caller-contract.md#a-codex-turn-that-ends-in-an-error).
Recovery of `waiting` is not proof that a permission dialog is gone; see
[the Codex dialog hold](permissions.md#how-the-hold-differs-on-codex-rows).

### The session

Codex normally sends its first `SessionStart` at the first prompt, not when
the screen opens. A fresh, reused or resumed row can already be `waiting` from
[startup readiness](caller-contract.md#pending-rows-and-startup-screens),
which creates no session ID, transcript or startup provenance. A fresh or
reused row has none yet; an ordinary agent-director `resume` retains the
row's current session ID and history. An admitted resume records whichever
current session it selected; readiness adds no session facts. Claude
[Resume From](usage.md#pause-and-resume) can select another row's session.
The first real `SessionStart` records actual session, transcript
and process facts under the normal hook rules, without archiving an unchanged
resumed session or inventing fresh-startup provenance. A transcript path is
recorded only when its file exists. Readiness fires no hook and does not
update `last_seen_at`. For first input, see [Spawn states](usage.md#spawn-states).

Codex can start an active goal turn itself, sending `SessionStart` without
`UserPromptSubmit`. A `source: "compact"` SessionStart can also arrive
mid-turn. Later reports follow the
[active-state preservation rule](#sessionstart-active-states).

`/clear`, `/new`, `/fork` and `/resume` start another session in the same
process. Its identity is recorded at the next prompt. Until then, including
for Codex's in-session `/resume`, agent-director still refers to the previous
session. This is separate from agent-director's `resume` command above.

### How a Codex row ends

For recovery, a Codex spawn reaches `ended` after an end report and confirmation
that its agent process exited. `status`, `get`, `get-many`, `list`, `sweep` or
`pause` can confirm it. After delivering `/exit`, waiting Codex `pause` also
records a verified same-launch process exit without an end report, as does
[busy Codex pause](caller-contract.md#keyless-pause-of-busy-uncovered-codex).
`/exit` alone does not immediately change the reported state.
See [When a Codex agent exits](caller-contract.md#when-a-codex-agent-exits)
for caller handling.

### The shell between Codex and the hook

Keep shell startup files silent on stdout: `.zshenv` for zsh, and the file
named by `BASH_ENV` for bash (see
[what a Codex launch carries](settings.md#what-a-codex-launch-carries)).
Send startup messages to stderr instead.

For diagnosis and repair, see
[A Codex agent shows its own approval dialog after a relayed verdict](operator-actions.md#a-codex-agent-shows-its-own-approval-dialog-after-a-relayed-verdict).

### Limits

Codex's `/review` and other internal threads can leave the reported state
`working` after their work ends. For stale state, follow the
[caller contract](caller-contract.md#caller-contract).

## Only the row's own agent moves the row

Only the agent launched for a spawn can report its state or use its relay.
A nested agent, another tmux pane or a process left from another launch
cannot report on its behalf, even with the same `AGENT_DIRECTOR_INSTANCE_ID`.

A Claude or Codex launch wrapper must `exec` the agent rather than run it as
a child. See [Requirements](install.md#requirements) and
[wrapper diagnosis](operator-actions.md#a-row-stays-pending-and-the-trail-shows-pid_mismatch).

### Subagents and in-process teammates

Claude subagents and in-process teammates can report tool and permission
events through the main process. Those events affect the spawn's state.
Their `SessionStart` and `SessionEnd` do not replace the main session or end
the spawn.

A subagent's idle notification does not report `waiting`. Its permission
requests use the same relay but retain their own
[dialog hold](permissions.md#the-dialog-hold).

## What the hooks write for subagent records

Claude launches track subagents through `SubagentStart`, `SubagentStop`, the
`Agent` tool's launch events and main-agent `Stop` snapshots. Codex launches
do not track subagent records.

Read them with `list-subagents`. The fields, confirmation rules and limits
are in [Read an agent's subagent records](usage.md#read-an-agents-subagent-records).
Subagent prompts, messages, result text, errors and output files are not stored.

## Fail-open invariant

State-tracking failures leave the agent running; they do not confirm its
state. Synchronous state hooks add no context or permission decision, and
`SubagentStop` does not block a stop. Relay permission decisions have a separate
[fail-closed boundary](#fail-closed-boundary).

[Busy-send delivery](#busy-send-delivery-to-a-covered-claude-launch) is the
only other hook output: the synchronous `SessionStart` watch path, the async
`SessionStart` and `FileChanged` prompts on stderr, and the `PostToolBatch`
prompt on stdout. It carries no permission decision and changes no dialog,
settings or hooks of yours. A failed delivery exits 0. A failed wake gives
the agent nothing; a prompt cut
short is never written again.

For a spawn that never reports, see
[Pending rows and startup screens](caller-contract.md#pending-rows-and-startup-screens).
Hook errors go to the configured
[error log](configuration.md#keys), or stderr if it cannot be opened. The
`FileChanged` and async `SessionStart` delivery hooks never write diagnostics
to stderr. [Slow store-write diagnostics](configuration.md#store-write-diagnostics)
also never fall back to stderr. For HOME failures and the no-cwd-write
guarantee, see the
[caller contract](caller-contract.md#caller-contract).

## Fire order

Claude Code combines hooks from these settings tiers, in order:

```text
user → project → local → agent-director (--settings) → managed policy
```

agent-director runs last among user-installed tiers. Your hooks remain active;
their delays can delay state reporting. See the
[Claude Code hooks reference](https://docs.claude.com/en/docs/claude-code/hooks)
for native hook behavior.

## Your own hooks

Your hooks run before agent-director's. A slow one holds back the state update
until it returns. agent-director's relay hook runs after yours, so its
permission decision wins. Hooks receive `AGENT_DIRECTOR_INSTANCE_ID` in Claude
and Codex agents. To skip one of your hooks inside supervised agents, see
[Operator actions](operator-actions.md#a-user-hook-interferes-with-supervised-agents).

## Persistent hooks (the `help`-on-SessionStart pair)

The installer adds `agent-director help` to Claude Code's `SessionStart` and
`SessionEnd` with matcher `compact` in `~/.claude/settings.json`. These run
for every Claude session, not only supervised spawns.

The command uses the absolute installed binary path followed by ` help`.
Paths containing only `[A-Za-z0-9_@%+=:,./-]` stay bare; otherwise the path
is POSIX single-quoted, with each `'` escaped as `'\''`.

Reinstalling preserves user hooks. For paths needing quoting, it upgrades
raw help commands and keeps one quoted match per event. Uninstall removes
both raw and quoted forms. Installation choices are in
[Installation](install.md#claude-code-and-codex); per-launch guidance is in
[Settings](settings.md#defaultsinject_help_hook-config).

### What `agent-director help` actually outputs

`help` supplies the complete JSON verb list. Claude Code receives it as hook
context. Codex receives a structured `SessionStart` response at the first
prompt and the next prompt after `/clear`, `/new`, `/resume` or `/fork`.
Outside a Codex `SessionStart` hook, `help` prints the plain list.

With `inject_help_hook` enabled, Cursor receives the complete plain JSON list
as MCP initialization instructions at fresh startup, latest-session load and
confirmed `/clear` or `/new`. No extra user turn or replayed prompt is needed.
This uses a session-scoped registration, not dashboard MCP configuration.

Completed initialization confirms transport, not that the model consumed the
guidance. Native consumption for fresh, loaded and replacement conversations
remains unverified. Cursor has no supported ACP compaction callback on this
route; agent-director cannot re-inject guidance after compaction, and native
retention is unverified. See
[Cursor operation boundaries](caller-contract.md#cursor-operation-boundaries)
for deadlines and failure handling.

A Claude or Codex help command that cannot run injects no verb list; the
conversation goes on.

## PermissionRequest relay path

With `relay_mode=on`, permission requests go to the orchestrator.
[Permissions](permissions.md#relay-mode) owns decisions, timeouts, delivery
fields, concurrent requests and retention. Requests with no recorded settle
instant follow [time-derived delivery](permissions.md#requests-with-no-recorded-settle-instant).

With relay off, Claude Code and Codex `PermissionRequest` reports are
recorded with the ordinary `check_permission` report. Relayed requests
create no relay-off record; neither do Cursor, Droid or OpenCode reports.
See [Outstanding Prompts](permissions.md#outstanding-prompts) for coverage
and recording limits.

### Fail-closed boundary

For relay guarantees and caller handling of uncertain delivery, see
[Permission relay](caller-contract.md#permission-relay).

### A relay row left in `check_permission`

See [Permission relay](caller-contract.md#permission-relay) and
[Permissions: Delivery](permissions.md#delivery) for state holds and missed-hook
recovery. Do not infer permission readiness from `waiting` alone.

### The agent's end closes its requests

Unanswered or unconfirmed requests, including those with no recorded settle
instant, close when their spawn ends or is marked `missing`; `resume` does not
reopen them.
See [A request of a finished spawn is closed](permissions.md#a-request-of-a-finished-spawn-is-closed).

### Hooks that prove a request's dialog gone

For tokenless Claude/Codex relay-off prompts, main `Stop`, Claude main
`StopFailure`, main idle-prompt `Notification`, and Codex main `Interrupt`
prove only eligible main-agent prompts recorded strictly before the hook's
start, subject to the [precision and clock limits](caller-contract.md#lost-end-of-turn-reports).
Claude main ends must also pass
the [current-turn checks](caller-contract.md#lost-end-of-turn-reports).
Startup readiness and transcript recovery supply no prompt proof.
These reports do not prove Native Subagent prompts gone. Claude
`SubagentStop` proves only that subagent's older prompts gone; Codex
`SubagentStop` proves none. Tool-run reports prove no relay-off prompt gone.

The launch's actual end removes its prompts. Codex `SessionEnd` alone is
an end report, not proof that the row ended. State reporting is separate
from prompt proof: `waiting` alone proves nothing about remaining prompts.
The [dialog hold](permissions.md#the-dialog-hold) defines proofs for recorded requests.
A recorded decision or delivery acknowledgement alone proves no dialog gone.
