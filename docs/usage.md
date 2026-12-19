# Usage

Every verb prints JSON on stdout and a typed error on stderr. The full verb and
flag list is in `cli-reference.md`.

Pass inputs to flag-only verbs through named flags; see
[CLI arguments](caller-contract.md#cli-arguments) for the refusal rule and call forms.

[`get-many`](caller-contract.md#reading-many-agents) returns `get`'s full
result for each ID, with the same fields and guarantees described here.

## Naming the agent

A `spawn` names its agent, `claude`, `codex` or `cursor` (case-sensitive), with `--agent` on the call or
through its [template](#templates); with neither it is refused. The rules
for combining the two are in [Settings](settings.md#templates-and-per-call-merge).

Cursor supports fresh launches, finished-id reuse, agent switches and
latest-session resume; see
[Fresh Cursor use](#fresh-cursor-use) and [Pause and resume](#pause-and-resume).

For any agent, a `spawn --reuse-finished` on a finished id starts a fresh
conversation with the resolved agent; Cursor reuse never loads an earlier
conversation. Keeping the same agent keeps its current life, including
its session history and subagent records. Every agent switch starts a fresh
life and permanently surrenders agent-director resume access to the prior
life, including when switching back. Earlier lives' history and records stay
stored but are hidden from current-life reads. The append-only trail retains
events from all lives. A switch neither hides nor stops child spawns: `list --parent <id>` still lists them.
The record rules are in [Read an agent's subagent records](#read-an-agents-subagent-records).

For example, Claude runs and ends on an id, then Codex runs and ends on
that id, then `spawn --reuse-finished --agent claude --delivery busy_send`
on the same id carries `--resume` in its agent arguments. Claude starts fresh: the selector is
removed, resumes nothing, and never reopens the old Claude session. Switching
back always starts another new life. In the reverse direction, a Codex
`resume` or `fork` request on a finished Claude id starts Codex fresh while
keeping its prompt. Removed arguments appear in `dropped_args`; the policy
and reporting rules are in
[Caller contract](caller-contract.md#spawn-and-template-input-refusals).

Failed-reuse recovery is in
[Caller contract](caller-contract.md#transcript-recovery).

A Codex spawn passes Codex's own arguments after `--`. This one starts the
agent on a first prompt, one argument:

```sh
agent-director spawn --cwd "$PWD" --agent codex -- "Fix the failing test in pkg/widget"
```

A few arguments are refused, for Claude and Codex, because the supervisor must own
them. For Codex they include a subcommand as the first word that is neither
an option nor an option's value, `--remote`, and `-c` keys that touch its
hooks or typing setting; an option is refused even after the `--`. The full list is in
[Caller contract](caller-contract.md#spawn-and-template-input-refusals).

## Spawn states

A row starts `pending` while its launch is in progress. It becomes `waiting`
on report-in or, for a qualified Codex 0.166.0 launch, startup readiness.
A fresh Codex spawn or finished-ID reuse, including Claude-to-Codex reuse,
with no Startup Prompt, or a Codex resume that passes the
[goal check](caller-contract.md#pending-rows-and-startup-screens), can reach
`waiting` on the first eligible `status`, `get`, `get-many`, `list` or `sweep`
after its current launch's readiness evidence appears, without input or a new turn.

Once `waiting`, ordinary first input needs neither `allow_pending` nor pane
inspection, subject to the
[startup contract and Named Limits](caller-contract.md#pending-rows-and-startup-screens).
A Startup Prompt supplied in launch arguments keeps hook-driven report-in
at the first prompt. Ordinary Codex resume drops the saved Startup Prompt;
its plain first input continues the current conversation. Session identity and
transcript availability are separate from readiness; see
[The session](hooks.md#the-session). For a row that stays `pending`, follow
the linked startup contract.

After the first prompt the row moves with Codex's own events: a turn's
prompt and tools read `working`, its end (`Stop`, or Esc) reads `waiting`,
and a permission request reads `check_permission`. A turn that ends in an
error sends no event; an eligible read or sweep can move it to `waiting` (see
[The Codex turn](hooks.md#the-codex-turn)). No Codex tool reads `ask_user`.
A session change in the agent (`/clear`, `/new`, `/fork`, `/resume`) shows
from the next prompt, and a `SessionEnd` received after `/exit` leaves the
row's state as it is, until a recovery check or `pause` sees the agent gone (see
[How a Codex row ends](hooks.md#how-a-codex-row-ends)). After Codex's `/review` the row can
read `working` until the next prompt. The events and the limits are in
[Hooks](hooks.md#hooks-from-a-codex-agent).

`spawn` marks the folder as trusted so the agent does not stop at its
folder-trust prompt, Claude Code's or Codex's. `--no-pre-trust` keeps the
prompt, and holds until the next spawn or reuse of the id. Each `resume`
follows the latest spawn's choice: with pre-trust off, none marks the folder, so the
agent may wait at the prompt. What the mark is for each agent, and what the
reported `pre_trust` outcome means, is in
[Settings](settings.md#pre-trust-for-codex).

`state` follows the agent's reports and the
[bounded recovery checks](caller-contract.md#bounded-recovery-on-state-reads),
including Codex startup readiness above. Beside it, `displayed_state` reads
`idle_screen` while a `working` Claude or Codex agent's pane looks the same
on successive checks for the
[configured time](configuration.md#idle-screen-timeout-state); `state` stays
`working`. Selected `status`, `get`, `get-many`, `list` and `sweep` checks can
observe it; nothing samples between calls. On `status`, `get` and `get-many`,
its separate [confirmation record](caller-contract.md#confirmations) reports evidence for
the display actually returned, including no display. The fields, filtering
and what to do are in the
[caller contract](caller-contract.md#needs-intelligence-and-idle-screen-rows).

## Send Modes

Claude Code with `delivery: busy_send` is covered by busy send; `typed` is
uncovered. See [Delivery Setting](caller-contract.md#delivery-setting) and
[Busy-send coverage](caller-contract.md#busy-send-coverage).
For covered Claude, every `send-keys` stores a nonempty
ordinary Message, including while the agent works or starts; it types no keys.
Codex, Cursor and the experimental agents keep their existing input paths.
Read `get.busy_send` for the current launch's coverage.

Covered Claude offers two Send Modes, which decide when a Message reaches a working
agent:

- `wait_turn` waits for the agent's turn to end.
- `steer_turn` goes into the running turn at the main agent's next tool
  boundary, once its current batch of tool calls finishes. Use it to redirect
  an agent while it works.

While the agent is idle, either goes in on its wake, subject to the
[wake timing limits](caller-contract.md#wake-delivery-gaps). Neither
interrupts or cancels the turn or answers a Dialog. Covered Messages arrive
as Claude Code hook feedback, with an agent-director separator before each
body; your system prompt needs to account for that channel. Framing,
batching, order, timing, risks and limits are in
[Wait Turn delivery and waits](caller-contract.md#wait-turn-delivery-and-waits)
and [Steer Turn delivery](caller-contract.md#steer-turn-delivery).

Delivered means the message was passed to the harness, but not necessarily confirmed received by the LLM.
`queued` is not Delivered.

For a worker, send a confirmed Message with your own Caller UUID and Message ID,
then read its actual Result:

```sh
id=$(agent-director spawn --agent claude --delivery busy_send --cwd "$PWD" | jq -r '.instance_id')
caller=7af00f9e-f42d-4a24-9cc1-c9697d17c261
message=review-1
agent-director send-keys --instance-id "$id" --text 'Review the project entry points' \
    --send-mode wait_turn --confirmed-delivery --caller-uuid "$caller" \
    --delivery-request-id "$message"
agent-director get-delivery --caller-uuid "$caller" --delivery-request-id "$message"
```

A bot that steers its agent can make Steer Turn and Confirmed Delivery the
agent's [Agent Defaults](#agent-defaults), so each send names only its pair:

```sh
id=$(agent-director spawn --agent claude --delivery busy_send --cwd "$PWD" --send-mode steer_turn \
    --confirmed-delivery | jq -r '.instance_id')
agent-director send-keys --instance-id "$id" --text 'Finish this step, then report' \
    --caller-uuid "$caller" --delivery-request-id status-1
agent-director get-delivery --caller-uuid "$caller" --delivery-request-id status-1
```

Keep the pair for that Message; use a fresh Message ID for each new one.
Repeating the same pair and text reads its Result without sending twice.
An unconfirmed send has no lookup: never automatically resend after a lost
reply. Result handling belongs in the
[caller contract](caller-contract.md#message-results).

### Force delivery

To hand an agent's Held Messages over without waiting for its turn to end, a
Dialog or compaction, force them. The call blocks for up to about 15 seconds.
Keep the `force_id` to read the attempt again:

```sh
force=$(agent-director force-delivery --instance-id "$id" | jq -r '.force_result.force_id')
agent-director get-force --force-id "$force"
```

`send-keys --force` sends a Message and forces in one call; its result adds a
`force_result` beside the Message's Result. Outcomes, reasons and recovery
are in [Stored force attempts](caller-contract.md#stored-force-attempts);
what a force returns in each agent state, and its limits, are in
[Claude Code force capability](caller-contract.md#claude-code-force-capability).

## Agent Defaults

Covered Messages default to `send_mode: wait_turn` and
`confirmed_delivery: false`. `spawn` and `make-template` accept
`--send-mode` and `--confirmed-delivery`; each send can override them.
A resume without a delivery switch keeps the conversation's defaults unless
it supplies replacements. See [Agent Defaults](caller-contract.md#agent-defaults)
for precedence and [delivery switches](caller-contract.md#launch-end-resume-and-reuse)
for switching resumes.

For reconnection, see [Pause and resume](#pause-and-resume). For the experimental
`confirm_from_transcripts` setting, see
[Confirm From Transcripts](caller-contract.md#confirm-from-transcripts).

## Family state

`status`, `get` and each row returned by `list`, on CLI and MCP, include
`family_state`: `working` or `waiting`, separately from the agent's own
`state`.

A family includes the agent and every stored descendant linked through
`parent_id`, at any depth. Only live members contribute: a member recorded
as `ended` or `missing` is excluded, but its retained links still connect
live descendants. A live member contributes `working` while its raw state
is not `waiting` or it shows `idle_screen` (`displayed_state`). A retained
display keeps that contribution after the raw
state becomes `waiting`, until its displayed exit commits. With no working
contributors, including no live members, the aggregate is `waiting`.
The family then [settles independently](configuration.md#settle-time-state).

Each returned agent's family covers the full stored tree, including members
hidden by list filters or limits, using their stored contributions without
checking those hidden members. Resume, reuse and deletion follow the
stored relationships; deleted connecting rows are not reconstructed. Native
helpers and subagent records are separate from AD child spawns and do not
participate. Each agent's `state` remains local to that agent, as do its
own-request fields (`permission_requests`, `unproven_requests` and
`outstanding_prompts`) on `get` and `get-many`.
`family_state` reports activity. Neither its `waiting` nor the agent's own
`waiting` proves no prompt remains. For own and descendant prompt detail, use the
[Family Summary](permissions.md#outstanding-prompts).
See [reporting limits](caller-contract.md#family-reporting-limits)
before acting on a family value.

## Fresh Cursor use

Cursor runs through an interactive gateway in its own tmux pane. Fresh
launches currently require Linux; macOS support and a supported Cursor
version range are not established. agent-director does not set up Cursor
login or group accounts. Use an already configured Cursor runtime. The
optional program path is in [Configuration](configuration.md#keys).

```sh
id=$(agent-director spawn --cwd "$PWD" --agent cursor | jq -r .instance_id)
agent-director status --instance-id "$id"
agent-director read-pane --instance-id "$id"
agent-director send-keys --instance-id "$id" --text "Describe this project's entry points"
```

Wait for `waiting` before sending. Fresh startup reports when Cursor confirms
its new conversation, without a first prompt. Login or a runtime that has not
reported remains `pending`, and can be noted `unreported`. A submitted prompt
reads `working`; a correlated turn completion returns it to `waiting`
subject to [request holds](permissions.md#the-dialog-hold), after proving the
turn's requests gone as described in
[Cursor permissions](permissions.md#cursor-spawns).

The existing `inject_help_hook` setting also enables Cursor guidance; its default
is off. When enabled, session setup supplies the current AD guidance before
publication and input admission, including latest-session load and every confirmed
`/clear` or `/new`. It adds no user prompt and does not replay the initial prompt.
See [Settings](settings.md#defaultsinject_help_hook-config) and the
[delivery and compaction limits](hooks.md#what-agent-director-help-actually-outputs).
Caller setup is in [Drive a Spawn from another agent](#drive-a-spawn-from-another-agent);
shell access and restart limits are in the
[caller contract](caller-contract.md#cursor-operation-boundaries).

To take over, [attach to its pane](#attach-to-a-spawns-pane). The pane
accepts editable Unicode text and bracketed multiline paste. Enter submits
one complete prompt, preserving its Unicode text and newlines.
After confirmed startup, follow-ups wait in the order their submissions are
observed at the terminal. The queue holds at most 32 waiting submissions and
8 MiB of waiting text, in addition to one active prompt; each prompt is at
most 1 MiB. A saved initial prompt goes first. Accepted submissions stay bound
to that launch and confirmed conversation. One prompt runs at a time, after
the previous turn and all outstanding decision holds have resolved. See
[The dialog hold](permissions.md#the-dialog-hold).

Ctrl-C requests interruption and cancels affected queued submissions
individually. Controls take priority over queued input. `/clear` and `/new`
are aliases: cancel the current turn and accepted waiting work, then create a
fresh conversation within the same life. Cancelled accepted input never moves
to the new conversation. Repeated aliases while rotation is pending are
reported and ignored; they do not start another rotation or extend its deadline.

Complete input consumed during rotation is held provisionally, without admission
to either conversation. This separate holding capacity is 32 submissions and
8 MiB, with the same 1 MiB individual limit. A confirmed fresh identity alone
does not admit held input: publication must also record the current conversation
and outgoing history, and all remaining decision holds must resolve. Eligible
held input then joins the fresh conversation's queue in its original observed
order. See [The dialog hold](permissions.md#the-dialog-hold).

`/exit` is a local exit command. `pause` on an
eligible waiting row clears the draft and requests exit. Session termination
is reported only after the owned runtime is gone. Refusal, interruption and
shutdown recovery follow the
[Cursor caller contract](caller-contract.md#cursor-operation-boundaries).

Cursor arguments support model selection (`--model VALUE`, `-m VALUE`, or
either spelling with `=VALUE`), an explicit mode (`--mode agent`,
`--mode plan`, `--mode ask`, or the corresponding `=` form), and `--plan`
for plan mode. Model identifiers pass through unchanged; availability depends
on the configured Cursor account. Each new, loaded or rotated conversation
must confirm the requested mode before publication or prompt submission.
The requested mode is initial configuration; later plan approval may change it.

One initial prompt may be the final argument:

```sh
agent-director spawn --cwd "$PWD" --agent cursor -- "Describe this project's entry points"
```

For a prompt beginning with a flag or equal to `acp`, `chat` or `resume`,
put another `--` before the single prompt argument:

```sh
agent-director spawn --cwd "$PWD" --agent cursor -- -- "--explain this project's entry points"
```

The initial prompt preserves Unicode and newlines. It is submitted once, at
spawn, after session configuration and decision holds permit it; `resume`,
`/clear` and `/new` do not submit it again.

Other arguments and lifecycle limitations are in the
[caller contract](caller-contract.md#cursor-operation-boundaries). Permission
and question behavior is in [Permissions](permissions.md#cursor-spawns).

### Cursor transcripts

`get` exposes the confirmed conversation's gateway transcript in `jsonl_path`.
It is one ordered JSONL file, continued across resumes, beneath
`~/.config/agent-director/cursor-transcripts/`, with private access. It records
launch/conversation identity and submission identities linking accepted input,
dispatch starts, updates, cancellation and confirmed outcomes; refusals and
uncertain delivery or completion are recorded separately. A dispatch-start
record precedes prompt delivery and does not prove Cursor received it.
Recorded admission does not establish execution or replay authority. The store
also retains input dispositions and exact proof evidence; neither those records
nor the transcript reconstruct queued work after gateway loss.
The transcript is separate from Cursor's native session storage.
After rotation, `get`'s current session and `prior_sessions` can reference this
same file within the current life. Same-agent reuse keeps prior references
inspectable; `prior_sessions` excludes the new current session. Individual records retain their known
conversation identity; provisionally held or refused input has no admitted
conversation. Rotation requested, fresh identity confirmed and publication are separate
records. Known retired traffic retains its outgoing attribution; unknown origin
stays unknown. Resume continues the current session's protected file; older
references remain available for inspection only. Load replay adds no duplicate
messages, decisions or history entries to that file.
A path appears only after it is recorded by an accepted startup report;
`transcript_status` describes the recorded reference, not a fresh file check.
Availability and persistence failures are covered by the
[caller contract](caller-contract.md#cursor-operation-boundaries).

## Naming the tmux session

`spawn --tmux-session-name <name>` replaces the default session name
`<basename(cwd)>-<id[:8]>`:

```sh
agent-director spawn --cwd "$PWD" --agent claude --delivery busy_send --tmux-session-name status-agent
```

The name must be non-empty, at most 64 bytes, valid UTF-8, with none of `#`,
`:`, `.`, `$`, `\` or ASCII control bytes (`\x00`-`\x1f`, `\x7f`). Ended
spawns can reuse a name.

## Finding a Spawn by its tmux session name

```sh
agent-director list --tmux-session-name status-agent
```

The filter is exact-match, combines with `--state`, `--label`, `--parent`,
`--cwd` and `--limit`, and returns live and ended rows, so one name can match
several rows.

## Attach to a Spawn's pane

Read the row's `tmux_socket` and `tmux_session_name` with `get`, then attach
on that socket:

```sh
agent-director get --instance-id "$id"
tmux -u -S '<tmux_socket>' attach-session -t '<tmux_session_name>'
```

## Drive a Spawn from another agent

An agent that supervises other agents calls agent-director over MCP:

- **A Claude Code caller:** install with `--register-mcp`. The verbs then appear
  as `mcp__agent-director__spawn`, `mcp__agent-director__send_keys`, etc.; `hook`,
  `serve`, `trail-emit` and the internal `cursor-host` gateway are CLI-only. Tool arguments use underscores
  (`--instance-id` is `instance_id`); the list is in
  `mcp-reference.md`.
- **A Codex caller:** follow [Set up agent-director in a Codex
  folder](settings.md#set-up-agent-director-in-a-codex-folder) in each Codex
  folder the caller runs in. Codex names the tools `mcp__<server>__<tool>`, with
  `<server>` the name its `config.toml` gives the server, and by default asks
  before each call (see [What is relayed](permissions.md#what-is-relayed)).
- **A managed Cursor caller:** enable `defaults.inject_help_hook` for the
  session-scoped ACP stdio MCP setup described in
  [Cursor launch settings](settings.md#cursor-launch-settings). It supplies the
  AD tools with explicit home, store, parent id and tmux routing.

A fresh child records `AGENT_DIRECTOR_INSTANCE_ID` from its caller as
`parent_id` and selects the caller's intended tmux server from `TMUX`, then
`TMUX_TMPDIR` or the normal per-user default when no `TMUX` socket is present.
Resume and finished-id reuse prefer the row's recorded socket. Inspect a child
with `get --instance-id <child-id>` and find associated children with
`list --parent <parent-id>`. Parent association does not authenticate a caller
or grant report or approval authority over its parent. Each independent AD
child reports its own session, history and lifecycle; its reports do not replace
the parent's. These children are separate from
[native subagent records](#read-an-agents-subagent-records).

For shell CLI calls, preserve the caller id and intended tmux selection.
When using an override store, pass `--store-path` explicitly on every call;
`--home` selects HOME for configuration and default paths, and does not identify
an arbitrary override store. For example, from a caller shell with those
variables available:

```sh
agent-director --home "$HOME" --store-path /srv/ad/state.db spawn --cwd "$PWD" --agent cursor
agent-director --home "$HOME" --store-path /srv/ad/state.db list --parent "$AGENT_DIRECTOR_INSTANCE_ID"
```

Use the actual store path in place of `/srv/ad/state.db`. The private
`AGENT_DIRECTOR_CURSOR_STORE_PATH` bootstrap variable is not a public CLI store
override. Cursor shell access depends on its sandbox; see the
[caller contract](caller-contract.md#cursor-operation-boundaries).

MCP is the recommended path for a Codex caller. A Codex
agent's own shell reaches agent-director's CLI, and the Go and TypeScript
clients, only where Codex's sandbox lets it: in Codex's `workspace-write`
sandbox, with both of these in the folder's `config.toml`, or with full access:

```toml
[sandbox_workspace_write]
writable_roots = ["/home/you/.config/agent-director"]
network_access = true
```

`writable_roots` names agent-director's directory, plus any directory that
holds a `[store] db_path` or `[log] error_log_path` outside it (replace
`/home/you` with your home directory); `network_access` is needed for the tmux
socket. The shell must also pass the caller's variables: Codex's default
`shell_environment_policy` does, `inherit = "core"` and `"none"` can drop them,
and an `include_only` list must name `AGENT_DIRECTOR_*` and `TMUX*`.

## Watch a Spawn's state

With a [settle time](configuration.md#settle-time-state) set, `state` ignores
flips shorter than it, so a script that polls `status` can act on the first
change it sees, with no count of identical polls:

```sh
last=""
while sleep 1; do
  row=$(agent-director status --instance-id "$id")
  state=$(printf '%s\n' "$row" | jq -r '.displayed_state // .state')
  if [ "$state" != "$last" ]; then
    last=$state
    case "$state" in
      waiting|ask_user|check_permission|ended|missing) echo "$id: $state" ;;
      needs_intelligence|idle_screen) echo "$id: $state, session $(printf '%s\n' "$row" | jq -r .tmux_session_name)" ;;
    esac
  fi
done
```

It reports a row's `displayed_state` when it has one, else its `state`, and
never sees a turn shorter than the settle time. What to do for a row that
shows `idle_screen` is in the
[caller contract](caller-contract.md#needs-intelligence-and-idle-screen-rows).
To learn whether the state changed since a time of your own, compare that
time with `state_changed_at` from `get` or `list` (see
[State change time](caller-contract.md#state-change-time)).

This state-only loop does not discover later Cursor permission requests
while the row stays `check_permission`. Follow the
[permission polling rules](caller-contract.md#permission-relay) as well.

## Read an agent's subagent records

`list-subagents` returns the subagents of an agent's current life, one record
each, and whether the agent is tracked. It is `mcp__agent-director__list_subagents`
over MCP, `Client.ListSubagents` in Go and `listSubagents` in TypeScript (see
[pkg/api/README.md](../pkg/api/README.md#listsubagents) and
[pkg/ts-bun-client/README.md](../pkg/ts-bun-client/README.md#listsubagents)).
Reading changes nothing.

```sh
agent-director list-subagents --instance-id "$id"
```

The command prints one line; this is one running foreground record, laid out
for reading:

```json
{
  "tracked": true,
  "subagents": [
    {
      "subagent_id": "ad5f0c1b7e2a94316",
      "instance_id": "claude_2026-10-11T15-16-58",
      "session_id": "0b3c2f1e-6d4a-4c1b-9a57-2f8e1d7c5a90",
      "subagent_type": "Explore",
      "description": null,
      "model": null,
      "parent_type": null,
      "parent_id": null,
      "tool_use_id": null,
      "run_mode": null,
      "first_started_at": "2026-10-11T15:17:03.12Z",
      "started_at": "2026-10-11T15:17:03.12Z",
      "stopped_at": null,
      "lost_at": null,
      "state": "running",
      "close_reason": null
    }
  ]
}
```

`subagent_id` is unique among the records shown for an agent. Within the
same life, a caller can match records by `(instance_id, subagent_id)` across
reads and launches. A new life can record the same subagent id separately.

### When an agent is tracked

`tracked` is `true` when the agent's current launch registered its subagent
start and stop events, so its subagents are recorded. It is `false`, with
`subagents` `[]`, for an agent that predates subagent tracking; it becomes
`true` when that agent is next resumed or its id is reused. The hooks that
write the records are in [Hooks](hooks.md#what-the-hooks-write-for-subagent-records).
A Cursor row always reads `tracked: false` with `subagents: []`, including
after reuse, `/clear`, `/new` and switches. Retained records from earlier
launches are not exposed or fabricated by Cursor; these records are separate
from the independent AD child spawns returned by `list --parent`.
A Codex agent's hooks write no records, so its row reads `tracked: false` and
its `subagents` stays `[]`, from its spawn and after every resume or reuse of
its id.

`subagents` is never null. It holds the records across launches of the agent's
current life. Earlier lives' records remain stored but are hidden. The list is
ordered by `first_started_at` ascending (records with a null
`first_started_at` last), then by `subagent_id`.

### The record's fields

Every record carries all of these keys, in this order. A field that nothing
supplied is `null`, never a guess.

| Field | Type | Meaning |
|---|---|---|
| `subagent_id` | string | The subagent's id, unique among the agent's visible records. |
| `instance_id` | string | The id of the agent the subagent belongs to. |
| `session_id` | string or null | The session of the first event that recorded the subagent: its start, its launch result or an agent stop that listed it (see [Which subagents show as records](#which-subagents-show-as-records)). It never changes, so after a conversation clear it depends on which event came first. |
| `subagent_type` | string or null | The subagent's type. |
| `description` | string or null | The short description the launching call gave it, taken only from that call's own result. Never the prompt text. |
| `model` | string or null | The model it runs. |
| `parent_type` | string or null | What launched it: `agent` or `subagent`. |
| `parent_id` | string or null | The launcher's id: the agent's `instance_id` for `agent`, the launching subagent's `subagent_id` for `subagent`. A null parent belongs to the record's `instance_id`. |
| `tool_use_id` | string or null | The id of the tool call that launched it. |
| `run_mode` | string or null | `background` or `foreground`. A subagent that is listed as running in the background gets `background` when it has none. |
| `first_started_at` | time or null | When it first started. |
| `started_at` | time or null | When its latest run started. |
| `stopped_at` | time or null | When it last stopped; null while it never has. A record that runs again keeps this time until its next stop. |
| `lost_at` | time or null | When it was judged lost; null unless it was. |
| `state` | string | `running`, `stopped` or `lost`. |
| `close_reason` | string or null | Why it is no longer running; null exactly while `state` is `running`. |

The values of the enumerated fields are fixed:

- `state`: `running` (started, neither stopped nor judged lost), `stopped`
  (its agent reported it finished) or `lost` (judged gone without a stop
  report; see [When a record turns lost](#when-a-record-turns-lost) and
  [When an agent ends, goes missing or relaunches](#when-an-agent-ends-goes-missing-or-relaunches)).
- `close_reason`: `stop_event` (its agent reported it finished),
  `absent_from_snapshot` (the agent's list of running background tasks at a
  stop did not name it) or `agent_gone` (its agent ended, was marked missing or
  began a new launch; see
  [When an agent ends, goes missing or relaunches](#when-an-agent-ends-goes-missing-or-relaunches)).
  It is not the `agent_gone` of a permission request's `proven_gone_how` (see
  [Intercept permission prompts](#intercept-permission-prompts)).
- `parent_type`: `agent` (the agent itself launched it) or `subagent` (another
  subagent launched it, or an in-process teammate, which has no record; see
  [Subagents and in-process teammates](hooks.md#subagents-and-in-process-teammates)).
- `run_mode`: `background` (it runs beside the agent's own turn) or
  `foreground` (the agent waits for it).

Until a foreground subagent finishes, its record holds only what its start
carried: `session_id`, `subagent_type` and the start times. `description`,
`model`, `parent_type`, `parent_id`, `tool_use_id` and `run_mode` stay null
until its launch result arrives, and no other launch's value fills them. A
background subagent whose launch result was lost keeps a null `run_mode` until
a stop of the agent lists it as running in the background, so until then it
reads like a running foreground one. A foreground subagent known only from its
finished launch result has no start times.

### Times

A time is the moment agent-director received the event, never a time from the
event's payload. It is RFC 3339 in UTC, ending in `Z`, with millisecond
precision: trailing zeros are dropped and a whole second has no fraction (for
example `2026-10-11T15:17:03.12Z` and `2026-10-11T15:17:03Z`). A pending row's
`launch_started_at` has the same form. Hooks that race can put a time off by a
few milliseconds. A stop event's time replaces the time of a finished launch
result.

### Which subagents show as records

A subagent shows as a record once a launch result, a launch it matches or an
agent stop that lists it confirms it. A start that never showed (one that
matched no launch) is not a record until then; any stop that lists it turns it
into one, whether the agent's own main-turn stop or any subagent's stop.
These cases show a record late or oddly:

- A foreground subagent shows only when it finishes if its launching call named
  it, if it was launched with no type, or if its start finds no open launch of
  its type.
- A start confirms through any open launch of its type, not necessarily its own
  call; the record's fields still come from the subagent's own launch result.
- A teammate whose type equals that of a running launch can show as one
  record.
- A subagent launched by an in-process teammate has `parent_type` `subagent`
  and the teammate's id as `parent_id`, with no record of that teammate.
- A background subagent whose start and launch result were both missed shows at
  the agent's next main-turn stop that lists it as running (a subagent's stop
  never creates a record). The record is `running`, its
  `run_mode` is `background`, its `subagent_type` is the type the list gave and
  its `session_id` is that stop's session. Its `description`, `first_started_at`
  and `started_at` are null until its launch result or a start supplies them.
  Nothing from the list's own description is kept.
- A stop that lists a subagent already known, whether the agent's main-turn
  stop or any subagent's stop, confirms it (a start that never showed
  becomes a record) and gives it a `background` `run_mode` if it has none. It
  changes no state, no time and no type.

### How long a record reads running

A record stays `running` until a stop signal arrives: a stop event, or for a
foreground subagent its finished launch result. It also stays `running` when
its subagent ends with no stop event (for example when the user interrupts it),
and when its stop event and its launch result are both over the 32 MiB payload
limit (see [Fail-open invariant](hooks.md#fail-open-invariant)). A later stop
turns a record `lost` only in one case, described next: a `running` background
record of the agent's current launch whose stop event was dropped or never
sent. A foreground record, or one whose run mode is unknown, is never turned
`lost` by a stop, so a foreground or unknown-mode record that gets no stop
signal (for example a foreground subagent whose stop event and launch result
were both over the limit) keeps reading `running` until its agent's row ends,
goes missing or the agent begins a new launch (see
[When an agent ends, goes missing or relaunches](#when-an-agent-ends-goes-missing-or-relaunches)).

A start for a `stopped` subagent runs its record again. While another stop
hook blocks a stop, the record reads `stopped` although the subagent keeps
running; the real stop then updates `stopped_at`.

### When a record turns lost

When the agent's main turn ends and its stop carries the list of its running
background tasks, every `running` background record of the agent's current
launch that the list does not name turns `lost`: `close_reason` is
`absent_from_snapshot` and `lost_at` is the time of that stop. This is how a
background subagent that ended without its stop event reaching agent-director
stops reading `running`. The rules:

- A record that began running no more than 2 s before the stop is left alone,
  so a subagent that has only just started is not lost for missing the list.
- It applies to every session of the agent. After a conversation clear, the new
  session's stop closes an old session's background record only when the list
  no longer names it.
- A stop that carries no list closes nothing. A list that names no subagent is
  a list, and closes every record it can.
- A listing never reopens a `stopped` or `lost` record; only a new start does.
  A later stop event for a `lost` record turns it `stopped`: `close_reason`
  becomes `stop_event`, `stopped_at` is that stop's time and `lost_at` is null.
- Records of an earlier launch are left as they are.

What the hooks read and write for the list is in
[Hooks](hooks.md#what-the-hooks-write-for-subagent-records).

### When an agent ends, goes missing or relaunches

Every `running` record of the agent turns `lost` with `close_reason`
`agent_gone`, whatever its run mode and launch, when one of these happens.
`lost_at` is the time of that change:

- The agent exits and its row becomes `ended`. A session end that only clears
  or compacts the conversation closes nothing (see
  [Hooks](hooks.md#the-twelve-state-tracking-hooks)). A Codex row becomes
  `ended` once a recovery check or `pause` sees its agent gone (see
  [How a Codex row ends](hooks.md#how-a-codex-row-ends)).
- A [recovery check](caller-contract.md#bounded-recovery-on-state-reads)
  by a state read or `sweep` marks the row `missing` (see
  [Maintenance](maintenance.md) for scheduling the sweep). A row left live,
  with an unverified result or the `unreported` note, closes nothing.
- The agent begins a new launch, by `resume` or by reuse of its id. `lost_at`
  is the new launch's start, the `launch_started_at` of its `pending` row.

`kill` alone changes no record: a killed agent's `running` records turn `lost`
once its row is marked `missing` or ends, as the row itself changes.

A row that comes back to a live state through its own agent's hooks after it
ended or was marked `missing` keeps its closed records closed.

### Limits and retention

Each string field holds at most 1 KiB, cut at a whole character. Only the
agent's own hooks write records, and no prompt, message or tool output is
stored.

An agent keeps at most 300 entries across all lives: its records plus starts
that nothing has confirmed, which are never shown. Hidden earlier-life entries
count toward this limit. When a new entry arrives at the limit, one is
evicted first: a closed unconfirmed start, else a closed record, else a
`running` entry only when nothing closed remains; within each, the one changed
longest ago goes first. A `resume` or reuse keeps every record, the `running`
ones closed as above, so none of an earlier launch reads `running`. Visibility
still depends on the row's current life. They are
deleted with the row (see [Maintenance](maintenance.md) for `expire` and
[Operator actions](operator-actions.md) for `agent-director-admin delete`).

## Intercept permission prompts

With `--relay-mode=on`, an agent permission prompt moves the row to
`check_permission` and waits for your `decide`:

```sh
id=$(agent-director spawn --cwd "$PWD" --agent claude --delivery busy_send --relay-mode=on \
       | jq -r '.instance_id')

token=$(agent-director get --instance-id "$id" \
          | jq -r '.permission_requests[0].request_token')
# A caller that must answer within 3 s passes at most 2000 (its deadline minus 1 s).
agent-director decide --instance-id "$id" \
    --request-token "$token" \
    --decision allow --max-wait-ms 2000
```

The same inspection and decision commands serve validated Cursor permissions
and blocking plans; select the intended token by its actual request content,
rather than assuming the oldest request is the visible menu. Cursor's input
and lifetime rules are in [Permissions](permissions.md#cursor-spawns).

`decide` records the verdict, then waits at most 1 s for the relay
acknowledgement, and returns the request's `delivery`:

- `delivered`: the relay durably acknowledged the verdict before output;
  this does not establish runtime receipt, execution or dialog closure.
- `not_confirmed`: no confirmation yet. Poll `get-permission` until
  `delivery` reads `delivered` or `fallen_back`; it does by `confirm_by`.

`decision` is the verdict recorded, not the outcome: read `delivery`. A
request can read `decision` `allow` with `delivery` `fallen_back`. When
`decide` refuses, it records no verdict; what each refusal means is in the
[caller contract](caller-contract.md#permission-relay).

`--max-wait-ms` bounds the whole call, its reads and its write, and has no
default. Without it, `decide` can wait up to `[store] busy_timeout_ms` for a
busy store. Once the verdict is recorded, `decide` never returns
`ErrStoreBusy`: a bound reached while it waits for the confirmation returns
`not_confirmed`.

Follow a request by `request_token`:

```sh
agent-director get-permission --request-token "$token"
```

The response is a single permission row:

```json
{
  "request_token": "9b1d8a8e-3a3d-4f4f-8a8e-3a3d4f4f8a8e",
  "request_id": 42,
  "tool_name": "Bash",
  "tool_input": "{\"command\":\"npm test\"}",
  "requested_at": "2026-05-31T12:00:00Z",
  "decision": "allow",
  "decision_reason": null,
  "decided_at": "2026-05-31T12:00:01Z",
  "delivery": "delivered",
  "confirm_by": "2026-06-01T12:00:02.120Z",
  "hook_alive": false,
  "hook_gone_at": null,
  "attempted_decision": null,
  "attempted_at": null,
  "tool_use_id": null,
  "pane_answer": "none",
  "pane_as": null,
  "proven_gone_at": "2026-05-31T12:00:04.310Z",
  "proven_gone_how": "turn_end",
  "unproven_since": null
}
```

`decision_reason` annotates the recorded verdict: `operator` (API deny),
`timeout` (relay timeout deny), `find_missing`/`ended` (owning-spawn closure),
`pane` (`send-keys` or a native Cursor choice), `pane_outside` (outside claim),
or `tool_ran` (Cursor tool execution). API allow initially has no reason; later
validated successful Cursor execution can fill that missing
reason with `tool_ran`, preserving an existing verdict and non-null reason. Failed MCP invocation proof
leaves these fields unchanged. Read `decision` for the
verdict and the [delivery and proof fields](permissions.md#delivery) for its
outcome; a reason is not an immutable writer identity.

`get` and `get-many` carry the same delivery fields on each request in a row's
`permission_requests`; they list only requests that still await an answer,
never a closed one. `hook_alive` is `null` when agent-director cannot check
the relay hook's process (for example from another pid namespace, for a
Cursor gateway request, or for a
request with no recorded hook identity); such a request falls back by
time, at `confirm_by`. A closed request's `delivery` follows the same
[delivery rules](permissions.md#delivery) as an open one's: a request with
a recorded settle instant requires an acknowledgement from before closure for
`delivered`, while a request with no recorded settle instant keeps its
[time-derived delivery](permissions.md#requests-with-no-recorded-settle-instant).
A row
can read `waiting`, `working` or `ask_user` while a request it recorded
still awaits an answer, so follow each request you track with
`get-permission`, not only rows in `check_permission`.

`proven_gone_at` and `proven_gone_how` say when and how the agent itself
showed the request's dialog gone: `tool_ran` (see
[Cursor permissions](permissions.md#cursor-spawns)),
`tool_batch_end` (a qualified main Claude batch; see
[The dialog hold](permissions.md#the-dialog-hold)),
`turn_end` (an eligible main request
was written before the main turn ended, or a Claude subagent's request
before that subagent's turn ended, see [The dialog hold](permissions.md#the-dialog-hold);
or a Cursor request proven gone when its turn ended, see
[Cursor permissions](permissions.md#cursor-spawns)) or
`agent_gone` (a non-Cursor agent ended). A Claude or Codex agent's request
carries no `tool_use_id` (it reads `null`) and is never proven by
`tool_ran`. `delivered` and a pane answer are
agent-director's own records, not proof. `get` lists every request still
holding the dialog in `unproven_requests`, with `unproven_since`. A request that
reads `delivered` or closed at the pane but stays unproven for a while is a
reason to look at the pane: its dialog may still be there.

## Answer a request at the pane

For covered Claude, use [direct tmux and `record-pane-answer`](permissions.md#answering-at-the-pane).
The `send-keys` key and hash examples below apply to uncovered agents.

For a connected Cursor request, use its displayed key, without Enter. Each
menu names its `request_token` and supplies distinct keys; match that token
and option to the request you inspected. At the attached pane a deliberate
key competes with an active relay decision. A successful attached Cursor
choice automatically records `pane_answer=sent` and `decision_reason=pane`;
no `record-pane-answer` call is needed. See [Delivery](permissions.md#delivery)
for what those records establish. Through `send-keys`, use the
existing guarded pane-answer command below once delivery has fallen back,
substituting the displayed key for `Escape` and the chosen verdict for `deny`.
Relay-off requests expose this path immediately, while `decide` remains
refused. API allow is once-only; a persistent native option requires an
explicit choice of that offered option. See [Cursor permissions](permissions.md#cursor-spawns)
for the fixed relay/native lifetimes and retirement rules.

A request with `delivery=fallen_back` has no confirmed relay answer.
A pane answer can close it; validated execution proof or owning-spawn closure
can also resolve it. To answer an open connected request, inspect its pane
and send the one key for that request:

```sh
pane=$(agent-director read-pane --instance-id "$id")
echo "$pane" | jq -r '.pane'
hash=$(echo "$pane" | jq -r '.pane_sha256')

agent-director send-keys --instance-id "$id" \
    --request-token "$token" --as deny --key Escape \
    --expect-pane-sha256 "$hash"
```

With `--request-token`, `send-keys` sends exactly that one key (a named
key `Escape`, `Enter`, `Up`, `Down`, `Tab`, or one character) and never
Enter, then records the request answered: `pane_answer` `sent`, `decision`
your `--as`, `decision_reason` `pane`. `--as`, `--key` and
`--expect-pane-sha256` are required; pass the same `--n-lines` you read
with. agent-director never reads the pane: it compares the hash byte for
byte, and `--as` is stored as your claim. What each refusal means is in the
[caller contract](caller-contract.md#permission-relay).

If an outside answer has genuinely not been recorded, use
`record-pane-answer` (it types nothing). An attached Cursor menu choice is
already recorded automatically:

```sh
agent-director record-pane-answer --request-token "$token" \
    --as unknown --expect-pane-sha256 "$hash"
```

Pass `--as unknown` unless you saw how it was answered. A Claude or Codex
request is closed only by one of the two calls above, or with its spawn.
For Cursor approval and proof limits, see
[Cursor permissions](permissions.md#cursor-spawns). `record-pane-answer`
types nothing and neither authorizes Cursor approval nor proves a dialog gone.
A Codex pane's keys and an example are in
[Answering a Codex approval at the pane](permissions.md#answering-a-codex-approval-at-the-pane). A
closed request keeps `delivery` `fallen_back`; its `pane_answer` (`sent`,
`outside` or `tool_ran`) says how it was closed.

For plain typing on uncovered agents, `send-keys` also accepts `--no-enter`, `--key` and
`--expect-pane-sha256`. Permission holds and stopping a held agent are in
the [caller contract](caller-contract.md#permission-relay). Never pass a
pane hash from an automatic flow: it means a person or an LLM judged that
exact screen.

## Templates

```sh
agent-director make-template --name dev --cwd /repos/widget --agent claude \
    --delivery busy_send \
    --agent-args --model --agent-args opus \
    --label project=widget --allow 'Bash(npm test)'

agent-director spawn --template dev --label run=$(date +%s)
```

The template supplies the agent and delivery, so `spawn` needs neither flag.
`--overwrite` replaces an existing template atomically.
Template values receive the same [launch-size checks](caller-contract.md#launch-size-and-representation)
as per-call arguments and environment when the agent launches.

## Pause and resume

Cursor supports the eligible pause described in [Fresh Cursor use](#fresh-cursor-use)
and latest-session resume. Fresh reuse and switches follow the
[life rules](#naming-the-agent); recovery rules are in the
[caller contract](caller-contract.md#cursor-operation-boundaries).

For covered Claude, `pause` is keyless in any live state; see
[keyless pause](caller-contract.md#keyless-pause-of-a-covered-agent).
On uncovered Codex in `working`, `check_permission` or `ask_user`, plain
`pause` sends an identity-checked SIGTERM and keeps the session for `resume`; see
[busy Codex pause](caller-contract.md#keyless-pause-of-busy-uncovered-codex).
On uncovered `waiting` agents, `pause` asks the agent to exit. All keep the row.
A Codex row that reads `waiting` from readiness can be paused before its First
Input; see [Codex exit handling](caller-contract.md#when-a-codex-agent-exits)
for session availability and recovery.
Ordinary `resume` relaunches the row under the same id and agent with its
current session, so the conversation carries on if the agent can reopen it.
For a finished Claude Target, Resume From selects another tracked agent's
current session:

```sh
agent-director resume --instance-id <target> --resume-from <source> --delivery busy_send
```

`--resume-from` requires agent-director **0.22.0** and names a Source agent ID
in the same store, never a session ID. Omitted, empty or equal to the Target
means ordinary resume. The Target keeps its identity and launch settings,
adopts the Source's current conversation and continues it on later ordinary
resumes. Supply the Target's delivery on the call or through its recorded
Template. See the [caller contract](caller-contract.md#launch-end-resume-and-reuse)
for effects and Source sharing, and [Transcript recovery](caller-contract.md#transcript-recovery)
for checks, refusals and recovery.

Older sessions of the current life remain inspectable in `get`'s
`prior_sessions`; there is no archived-session picker or agent-kind choice.
Same-agent reuse starts a fresh conversation, which its next ordinary resume
continues. Agent-director does not control the agent's own in-session picker;
its resume guarantee applies to launches it manages.

For Cursor, resume keeps the saved arguments, environment, cwd, group labels,
session and protected transcript, using the current configured `cursor_path`.
Retaining those values does not establish account or group isolation. Loading
the latest conversation can leave the row `pending` until its first real
prompt. After inspecting the pane, submit that prompt with the existing
`--allow-pending`; confirmation of the current conversation and
[permission holds](permissions.md#cursor-spawns) still apply. Loading does
not manufacture `waiting`. Transient queued, provisionally held and
editable draft text are not restored. Session-selector filtering is defined in
the [Cursor caller contract](caller-contract.md#cursor-operation-boundaries).

For covered Claude resumed without a delivery switch, `send-keys` continues
through busy send, carrying Held Messages in accepted order. An async
SessionStart entry hands eligible Held Messages to the idle agent without
another send or a file wake. See
[startup delivery, timing limits and switching](caller-contract.md#launch-end-resume-and-reuse).
A migrated Claude launch without a route holds
`route_unavailable` until reconnected. For Codex, `send-keys` uses its input fallback. Native confirmed
[ordinary text submission](caller-contract.md#ordinary-text-submission)
requires a fresh supported launch with an empty composer; `allow_pending`
does not extend native confirmation to resumed conversations.

`resume` replays the Target's stored `agent_args` except recognized session
selectors and their values, Claude's `-p` / `--print`, and the saved initial
prompt, so the resumed agent opens the selected current session, stays
interactive and waits for your next input instead of repeating its original
task. The prompt is every
argument that is neither an option nor an option's value, plus a `--` and
everything after it. An option's value is kept, even one that spells a
selector, reads like a prompt or is `--`. An option agent-director does not
recognize is read as taking no value, so a word after it is dropped too.
When the original Claude arguments include every
recognized required value, surviving options keep their meaning and owned
values. Arguments keep their order and spelling unless removal would change
their meaning. Only then is an altered short-option cluster split or
re-encoded to preserve its options and values.
If any recognized required Claude scalar or list option originally lacks its value,
filtering only deletes the selected options, owned values, cluster bytes and
prompt; it preserves the surviving order and spelling, without re-encoding
clusters. The agent's own parser handles rejection.
Claude's `--forward-home-settings`, `--ref` and `--on-branch`, with their
values, are also removed when removing an actual `--cloud` / `--remote`
leaves no parsed `--environment` / `--pool` option with its required value.
They remain when that context survives, or when no cloud selector was removed.
The stored list is unchanged. Today's Codex per-launch settings take
precedence over replayed settings. `resume` does not apply spawn's argument refusals; see the
[argument recognition limits](caller-contract.md#spawn-and-template-input-refusals).
A resumed Claude row stays `pending` until Claude reports SessionStart,
then becomes `waiting`; startup or trust waits and missed hooks can prolong
`pending`. A qualified ordinary Codex resume that passes the goal check can reach
`waiting` before its first input, retaining its session and history; see
[Spawn states](#spawn-states). For pending or unavailable readiness, follow
the [startup contract](caller-contract.md#pending-rows-and-startup-screens).

To reconnect covered Claude without ending a turn it started after you looked,
pause it only if it is waiting, and resume only once that pause succeeds:

```sh
agent-director pause --instance-id "$id" --only-if-waiting &&
    agent-director resume --instance-id "$id" --delivery busy_send
```

An error is never permission to resume: act on its
[cause](caller-contract.md#keyless-pause-of-a-covered-agent). For other
agents, use `pause` without `--only-if-waiting` and run `resume` after it
succeeds; on a timeout, follow the
[pause timeout procedure](caller-contract.md#when-pause-cannot-confirm-exit).

For a Claude row, add permission rules to that resume call by repeating `--allow`:

```sh
agent-director resume --instance-id "$id" --delivery busy_send \
    --allow 'Read(./notes/**)' --allow 'Read(./docs/**)'
```

See [permission meaning and lifetime](permissions.md#the-three-arrays) and
[input refusals](caller-contract.md#spawn-and-template-input-refusals).

On a waiting Claude row using typed delivery, `pause` cancels the whole draft
with one `C-c` before typing `/exit`, including wrapped and multi-line text.

On a waiting Codex row `pause` clears a draft of up to 64 lines before it types
`/exit`, and ends the row itself once the agent exits (see the
[caller contract](caller-contract.md#when-a-codex-agent-exits), which also
covers drafts exceeding that limit).
