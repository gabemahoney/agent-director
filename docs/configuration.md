# Configuration

`~/.config/agent-director/config.toml` (`install.sh` creates it, or adds to it,
unless `--no-hooks`; all fields optional). `HOME` decides the directory;
`XDG_CONFIG_HOME` is not read. The templates directory
(`~/.config/agent-director/templates/`) lives in the same directory, and a
relative `db_path` or `error_log_path` is joined onto it. Resolving these paths,
the default config path or a `~/` value requires nonempty absolute HOME;
absolute paths do not. No path falls back to the working directory or the
passwd home. See [HOME refusals](caller-contract.md#caller-contract).

```toml
[defaults]
relay_mode = "off"
expire_retention_days = 31
disable_ask_user = false
disable_context_fullness = false

[relay]
poll_base_ms = 100
poll_jitter_ms = 100
timeout_seconds = 86400
permission_request_cap = 1000   # 0 = unbounded; negative = use default

[pause]
timeout_seconds = 30

[get_many]
id_cap = 20

[pre_trust]
lock_wait_seconds = 12
lock_retry_first_delay_ms = 25
lock_retry_max_delay_ms = 500

[store]
db_path = "~/.config/agent-director/state.db"
busy_timeout_ms = 10000

[state]
settle_ms = 0   # 0 = off
needs_intelligence_timeout_seconds = 30   # accepted; no effect
idle_screen_timeout_seconds = 1200

[launch]   # optional; absolute or "~/" paths; empty or omitted = unset
# claude_path = "/opt/claude/bin/claude"
# codex_path = "/opt/codex/bin/codex"
# cursor_path = "/opt/cursor/bin/agent"

[log]
error_log_path = "~/.config/agent-director/errors.log"

[tmux]   # omit a key (or set 0) for its default
# starting_session_seconds = 300
# stopping_window_seconds = 90
# pending_grace_seconds = 60
# query_timeout_ms = 1500
# action_timeout_ms = 2000
# create_timeout_ms = 5000
# pipe_close_wait_ms = 100
# sweep_budget_seconds = 15
# kill_exit_wait_ms = 5000
```

For explicit `--store-path` overrides, see the [store-path rules](caller-contract.md#cli-arguments).

## Keys

Whole numbers unless stated; 0 gives the default (not for `[relay] poll_*`).

| Key | Range | Default | What it bounds |
|---|---|---|---|
| `[defaults] relay_mode` | `on`, `off` | `off` | Whether a spawn relays the agent's permission prompts to `decide`; `--relay-mode` overrides it per call. |
| `[defaults] expire_retention_days` | 1 to 106751 | 31 | Days before `expire` may delete a finished row (from its end), remove Final Message text/Results (from the Final transition), or expire ended force lookups (from the force's end). `--older-than` overrides it. See [Durable lookups](caller-contract.md#durable-lookups) and [cleanup](maintenance.md#scheduling-the-sweeps). |
| `[defaults] disable_ask_user` | `true`, `false` | `false` | Whether every spawn denies the agent its question-asking tool: Claude Code's `AskUserQuestion`, and for Codex its question tool, turned off for the launch. Cursor denies questions with either value. See [permissions](permissions.md#disable_ask_user-config). |
| `[defaults] inject_help_hook` | `true`, `false` | `false` | Whether managed launches receive AD guidance: a SessionStart help entry for Claude and Codex, or session-scoped MCP instructions for Cursor. `install.sh` sets `true` unless `--no-hooks`; `uninstall.sh` removes the key. See [settings](settings.md#defaultsinject_help_hook-config). |
| `[defaults] disable_context_fullness` | `true`, `false` | `false` | Claude launches only; Codex and Cursor ignore it. `true` turns off [experimental context fullness](caller-contract.md#experimental-context-fullness) for the launch, leaving Claude Code's status lines alone; `false` wraps them (see [settings](settings.md#what---settings-carries)). A change takes effect at the next launch (spawn, reuse or resume). |
| `[relay] poll_base_ms` | ms | 100 | Wait between a relay hook's polls for a decision (never under 50 ms; 0 or negative gives that floor plus jitter). |
| `[relay] poll_jitter_ms` | ms | 100 | Random time added to each poll wait; 0 or negative adds none. |
| `[relay] timeout_seconds` | 1 to 2147483 | 86400 | The relay hook's time limit; its decision window is 3 s shorter (see [The relay hook's time limit](#the-relay-hooks-time-limit)). For Cursor, the full value is the decision window from admission, followed by a separate four-second settlement reserve; see [Cursor spawns](permissions.md#cursor-spawns). |
| `[relay] permission_request_cap` | 0 or more | 1000 | Permission requests kept before the oldest closed ones go; 0 is unbounded, negative gives the default. Closed requests still holding a live spawn's dialog, and a spawn's newest request while it has one awaiting an answer, are kept above the cap. |
| `[pause] timeout_seconds` | 1 to 9223372036 | 30 | How long `pause` waits for the agent to exit. |
| `[get_many] id_cap` | 1 or more | 20 | Maximum IDs in one `get-many` call; a larger value allows longer calls and larger results. |
| `[pre_trust] lock_wait_seconds` | 1 to 9223372036 | 12 | How long `spawn` and `resume` of a Claude agent wait for Claude Code's lock on `.claude.json`. On timeout the launch goes ahead with `pre_trust` `failed`. Codex pre-trust takes no lock, so a Codex launch never waits and ignores this key. |
| `[pre_trust] lock_retry_first_delay_ms` | 1 to 9223372036854 | 25 | Initial retry base in milliseconds while a Claude launch waits for the config lock. Doubles on each retry, capped by `lock_retry_max_delay_ms` even on the first retry, then multiplied by a random factor in [1, 2). Each sleep is limited to the remaining `lock_wait_seconds` budget. |
| `[pre_trust] lock_retry_max_delay_ms` | 1 to 9223372036854 | 500 | Maximum retry base in milliseconds, before jitter. These retry settings apply to Claude spawn, reuse and resume; other agents ignore them. |
| `[store] db_path` | path | `~/.config/agent-director/state.db` | Where the store lives (owner-only `0600`; holds the `--extra-env` values `resume` restores); a relative path is joined onto `~/.config/agent-director`. Keep it and `busy_timeout_ms` on one line each: `install.sh` refuses anything else. |
| `[store] busy_timeout_ms` | 1 to 2147483647 | 10000 | Per-attempt locked-store wait; a main Stop can retry beyond one failed attempt within its [hook-owned cap](#waits-that-keep-their-time-limits). Also each Cursor tool proof's fixed window from its first persistence attempt; retries do not renew that window. [Cursor operation boundaries](caller-contract.md#cursor-operation-boundaries) define control and exit precedence. Above about 15 s a busy store can get a launch's SessionStart hook killed, leaving the row `pending` (noted `unreported`). |
| `[state] settle_ms` | 0 to 60000 | 0 | 0 is off. Hold time for a new `state`, raw family aggregate or observed display candidate; it creates no confirmation evidence (see [Settle time](#settle-time-state)). |
| `[state] needs_intelligence_timeout_seconds` | 1 to 9223372036 | 30 | Nothing: accepted and range-checked, so existing files keep loading (see [Needs-intelligence timeout](#needs-intelligence-timeout-state)). |
| `[state] idle_screen_timeout_seconds` | 1 to 9223372036 | 1200 | Minimum span between matching owned-pane captures for a `working` Claude or Codex row to qualify for `idle_screen`; not a sampling schedule (see [Idle-screen timeout](#idle-screen-timeout-state)). |
| `[launch] claude_path` | absolute path or `~/` path | unset | The program a `claude` spawn, reuse or resume runs; a `~/` path is joined onto `HOME` at load. Empty or unset runs `claude` from the `PATH` of the agents' tmux server; set it when that `PATH` differs from the caller's. A set path runs as written: no `PATH` lookup and no shell parsing, and agent-director does not check the program. A change takes effect at the next launch (spawn, reuse or resume). Keep it on one line (`claude_path = "<path>"`, or single quotes, no backslash): `install.sh` refuses anything else (see [`install.sh` refuses config.toml or a template](operator-actions.md#installsh-refuses-configtoml-or-a-template)). When it names an executable file, `install.sh` runs it for every Claude Code command it issues. |
| `[launch] codex_path` | absolute path or `~/` path | unset | The program a `codex` spawn, reuse or resume runs, with the same form and refusals as `claude_path`. Empty or unset selects `codex`. For spawn or finished-ID reuse [without a startup prompt](settings.md#readiness-launch-settings) and every resume, it resolves once using explicit call/template `extra_env.PATH` (the saved value on resume), otherwise agent-director's process `PATH`, searching only absolute directories. Successful resolution launches the absolute program regardless of version qualification. Failed resolution keeps the configured path, or bare `codex` when unset, for launch; bare `codex` is looked up in the pane's `PATH` (explicit `extra_env.PATH` takes precedence over the tmux server's). Startup Prompt launches skip resolution and use the same launch-time lookup. A set path runs as written with no `PATH` lookup or shell parsing. Changes take effect at the next launch. One line, as for `claude_path`. When it names an executable file, `install.sh` counts Codex as installed; it never runs it. Codex installed with npm needs the native program here: see [Requirements](install.md#requirements). For diagnosis, see [Codex stays pending](operator-actions.md#a-codex-row-stays-pending-or-goes-missing-for-another-reason). |
| `[launch] cursor_path` | absolute path or `~/` path | unset | The Cursor runtime program for a `cursor` spawn, reuse or resume. Empty or unset runs `agent` from the agents' tmux server `PATH`. A `~/` path expands against `HOME` at config load. A set value is one whole executable path, with no shell parsing, `PATH` lookup or fallback, not a command plus arguments. It has the same config-value refusals as the other launch paths; agent-director does not check the executable in advance. The current loaded setting takes effect at the next launch (spawn, reuse or resume); changing it does not overwrite saved cwd, arguments, environment or group configuration. Installer presence discovery does not change this setting. Cursor lifecycle limits are in [Usage](usage.md#fresh-cursor-use). |
| `[log] error_log_path` | path | `~/.config/agent-director/errors.log` | Where hooks and the CLI append errors (stderr if it cannot be opened), and the destination for [store-write diagnostics](#store-write-diagnostics), which have no stderr fallback. A relative path is joined onto `~/.config/agent-director`. |

Both binaries preserve owner access when creating files and directories, even under restrictive umasks; group and other permission restrictions stay unchanged. A tmux server agent-director starts, and the agents it runs, inherit the adjusted umask unless they reset it; an already running server keeps its own.

`[experimental]` holds internal, unsupported opt-ins; see [experimental.md](experimental.md).

## Refused values

A negative, out-of-range, below-minimum or non-integer value is refused, never
defaulted (the `[relay] poll_*` keys and `permission_request_cap` aside); a
misspelt key is ignored. The old name of `[defaults] disable_ask_user` is
refused with `ErrConfigMalformed`, which names `disable_ask_user`, not ignored.
A `[launch]` value that is not an absolute path or a `~/` path (a blank, a
relative path, `~` alone or `~user/...`), or a `~/` path while `HOME` is unset,
empty or not absolute, is refused with `ErrConfigMalformed`, which names the
key; an empty value is unset. After editing, check the file with `agent-director list`.
What a refusal stops: [`ErrConfigMalformed`](caller-contract.md).

## When a change takes effect

The CLI and the TypeScript client: on their next call. Each hook: on its next
fire. The MCP server: after a restart. A Go `Client`: when it is built.

## Store-write diagnostics

Slow store writes append best-effort lines to `error_log_path` from CLI,
MCP, Go API, hooks and the Cursor gateway, independently of verb logging.
The threshold is an internal 250 ms, not a config key. Immediate transactions
qualify when BEGIN wait, held time or close reaches it; lines include phase
times and outcome. Deferred transactions and autocommit statements report
`measurement=scope_upper_bound` and `scope_ms`, without a wait/held split.
Lines identify the process, role, verb and fixed operation, without payloads.

Emission waits for release or disposal and may be omitted if release cannot
be observed. These diagnostics never fall back to stderr. A missing or
unwritable destination does not change the write result or hook output.

## The relay hook's time limit

The relay hook keeps the last 3 s of its time limit for itself: it waits
for `decide` until 3 s before the agent would end it, then records and
returns a deny. So a request has `timeout_seconds` less 3 s to be decided,
and a value of 3 or less leaves no time at all: at 3 the request is denied
at once, and at 2 or less the hook gives no answer, so the agent asks in
its own permission prompt. An agent keeps the value in force when it was
launched (`spawn` or `resume`).

Cursor keeps launch-time settings for its separate
[request bounds](permissions.md#cursor-spawns). Admitted requests may poll their
own decisions and retry their own proofs within those bounds; the hook's
`poll_*` settings do not control these waits.

## Waits that keep their time limits

These waits have limits independent of `busy_timeout_ms`:

| Who | Time limit | How it keeps it |
|---|---|---|
| `decide --max-wait-ms N` | the caller's deadline | waits for the store at most until N ms after it started (`ErrStoreBusy`, nothing recorded) |
| the relay hook | the agent ending it | each write waits for the store at most until 2 s before that end; if the store stays busy, its first write gives way to a deny, and any later one to no answer, so the agent asks in its own permission prompt |
| main Stop's state write | retry budget from hook entry: 540 s for Claude/Codex, 4 s for Cursor | each attempt uses the remaining budget and the configured busy allowance; a refused busy attempt can retry within the same hook |
| `status`, `get`, `get-many`, `list`, `get-permission` | the caller's | never wait for the store's write lock |

`decide` without `--max-wait-ms` waits up to `busy_timeout_ms` per write,
and other hook writes can still be killed by a long store wait. Stop's budget
does not bound native stalls or prevent the agent from ending the hook.

## Settle time (`[state]`)

While an agent uses tools, its state can flip between `working` and
`waiting` several times a second. `[state] settle_ms` makes `status`,
`get`, `get-many` and `list` show a new `state` or `family_state` only once it has held,
on CLI, MCP and the Go and TypeScript clients:

- **Range.** Whole milliseconds from 0 to 60000. A missing key, or 0, turns
  it off: every read shows the latest state. A negative value or one above
  60000 is refused, never capped (see [Refused values](#refused-values)).
- **What `state` shows.** With a settle time T, `state` moves to a new
  value only once that value has held for T; until then it shows the last
  settled value. Every change of value restarts the wait; a repeat of the
  same state does not. Nothing marks a state as late. `list --state` filters
  on stored settled state or display before checking the selected rows;
  [retained membership](caller-contract.md#bounded-recovery-on-state-reads)
  can therefore return a refreshed value that no longer matches.
- **What `family_state` shows.** Apply T once to the
  [raw family aggregate](usage.md#family-state), independently of ordinary
  own-state settling. A retained `idle_screen` display contributes
  `working` until its exit commits; any resulting aggregate change starts
  the family interval then. Both `working` and `waiting` must hold for T;
  until then the previous settled family value remains. A shorter reversal
  never appears. A member's change that leaves the raw aggregate unchanged
  does not restart its clock, and descendant depth adds no delay. Changes
  caused by commands or members becoming `ended` or `missing` follow this
  same family rule.
- **Family initialization and restarts.** New or upgraded families start
  at their current raw aggregate. Later transitions are timed from the
  actual raw aggregate change, with history kept across client and process
  restarts. Once T has elapsed the next read shows the new value, even
  without intervening polls. With settling off, the raw aggregate shows
  immediately.
- **Flaps never show.** A change that comes back within T is never seen: a
  working agent that reads `waiting` for a moment reads `working` throughout.
- **Own state at once.** `ended` and `missing`, and a state a command or
  recovery check sets (`spawn`, `resume`, a state read or `sweep`),
  show at once, except Cursor request admission and
  [Codex startup readiness](caller-contract.md#pending-rows-and-startup-screens),
  which settle like hooks. A raw readiness move to `waiting` can therefore
  still report `pending` for T. A row that its own agent moves
  out of `missing` or `ended` waits like any other change: it reads
  `missing` or `ended` for T, then the new state.
- **Short turns are invisible.** A settled `waiting` agent that gets a
  message and replies in less than T reads `waiting` throughout. Keep T at
  1 to 2 s (1000 to 2000), shorter than a real turn; most flips come back
  within 1 s.
- **Every caller on the host.** The setting covers every caller on the
  host, programs that never asked for it included. Ordinary raw-state
  changes can appear up to T late: for example, a new agent reads `pending`,
  without `launch_started_at`, for up to T after it reports in.
  [`displayed_state`](caller-contract.md#needs-intelligence-and-idle-screen-rows)
  instead settles through successful observations; T does not bound its
  delay from a raw-state change.
- **Verbs act on the live state.** `send-keys`, `decide`, `pause`,
  `resume`, `kill`, `sweep`, `expire` and `spawn` judge a row's
  latest state, which can be newer than what `status` shows, so a verb can
  refuse on a state `status` does not show yet; the refusal is a named
  error. Permission requests are never delayed. Ordinary raw-state reporting
  can show `ended` or `missing` while `get` or a `get-many` row lists an open request, or
  `check_permission` with none, for up to T. A retained
  [`displayed_state`](caller-contract.md#needs-intelligence-and-idle-screen-rows)
  follows its observation rule.
- **Reads never wait** for a state to settle. A change of the key takes
  effect as [any other](#when-a-change-takes-effect). For both fields, an
  earlier raw value is judged with the setting loaded by the writer that
  replaced it; the current value uses the reader's setting. After a setting
  change, a reported value can have held for less than the new interval.
  A wall-clock step back delays settling; a jump forward can settle early.

Display entry candidates use the qualifying reader's settle interval. A
reader below its own idle-screen timeout cannot cancel a peer's candidate.
A factual exit retains the display for every reader until an eligible check
commits it after the candidate has held for T; T is no wall-clock upper bound.

Settling preserves the shown value's [confirmation](caller-contract.md#confirmations).
It creates neither evidence nor attempt times. A retained display keeps its
own record until its exit commits; `since` still dates committed display entry.

## Needs-intelligence timeout (`[state]`)

`[state] needs_intelligence_timeout_seconds` is accepted with whole seconds
from 1 to 9223372036, or 0, and has no effect (see
[permissions](permissions.md#unanswered-permission-requests)). A negative
value or one above the maximum is refused (see
[Refused values](#refused-values)).

## Idle-screen timeout (`[state]`)

`[state] idle_screen_timeout_seconds` is the minimum span of successful matching
owned-pane captures that qualifies a `working` Claude or Codex row for
`idle_screen`. Eligible `status`, `get`, `get-many`, `list` and `sweep` checks
sample it; the timeout schedules no check and confirms nothing by itself.
Sampling and baseline resets are defined in the
[caller contract](caller-contract.md#unchanged-panes).

- **Range.** Whole seconds from 1 to 9223372036. A missing key, or 0, reads
  1200 (20 minutes). A negative value or one above the maximum is refused,
  never capped (see [Refused values](#refused-values)).
- **Per spawn.** `spawn --idle-screen-timeout-seconds N`
  (`idle_screen_timeout_seconds` over MCP and in the TypeScript client,
  `IdleScreenTimeoutSeconds` in Go) gives the agent its own timeout, used
  in place of every reader's key, in the same range. 0, omitted or JSON
  `null` (MCP, TypeScript) gives none; any other value outside the range, or
  not a whole number, is refused (`ErrInvalidFlags`) before anything is
  written or launched. `resume` keeps it; the next spawn or reuse of the id
  replaces it, clearing it when that call gives none; a reuse whose launch
  fails restores the earlier one. Cursor rows keep it, but it has no effect
  on them.
- **Settling.** `displayed_state` is shown and cleared under
  [`settle_ms`](#settle-time-state), as the
  [caller contract](caller-contract.md#needs-intelligence-and-idle-screen-rows)
  says.
- **When a change takes effect.** As [any other](#when-a-change-takes-effect):
  a reader judges a row with no timeout of its own with the value it has
  loaded. A longer timeout can hide a peer's shared episode; see
  [Unchanged panes](caller-contract.md#unchanged-panes) for eligibility.

## Timing settings (`[tmux]`)

Whole integers, never below the safe minimum.

| Key | Unit | Default | Min | What it bounds |
|---|---|---|---|---|
| `starting_session_seconds` | s | 300 | **60** | Until a session is this old, it counts as "still starting, retry later", not a conflict. |
| `stopping_window_seconds` | s | 90 | **30** | How long after an agent ends it counts as "still stopping, retry later". |
| `pending_grace_seconds` | s | 60 or more | **30** or more | How long shared recovery skips a new launch's ordinary liveness checks (exact Cursor gateway loss and qualified [Codex startup readiness](caller-contract.md#pending-rows-and-startup-screens) remain eligible), and how long its SessionStart hook waits for the launch to be recorded (at most 540 s). No maximum. |
| `query_timeout_ms` | ms | 1500 | none | Each tmux lookup and pane listing. |
| `action_timeout_ms` | ms | 2000 | none | Each tmux kill, key send, pane capture and pane terminal read. |
| `create_timeout_ms` | ms | 5000 | none | The tmux call that creates a session. |
| `pipe_close_wait_ms` | ms | 100 | none | How long a tmux call waits for its output pipes after its process exits. |
| `sweep_budget_seconds` | s | 15 | none | Total tmux time per `sweep`, `expire` or shared state-read check invocation; see [bounded recovery](caller-contract.md#bounded-recovery-on-state-reads). |
| `kill_exit_wait_ms` | ms | 5000 | none | How long `kill` waits for the agent process to exit. |

- **Grace period minimum.** 30 s, or `create_timeout_ms` + `pipe_close_wait_ms`
  + 20 s (rounded up) when larger; a lower value is refused. Unset gives 60 s or
  the minimum, if larger.
- **Timeouts.** Too low fails healthy calls as uncertain or
  `ErrTmuxUnresponsive`; too high can exceed the TS client's `callTimeoutMs`.
- **Raised SessionEnd hook budget** (`CLAUDE_CODE_SESSIONEND_HOOKS_TIMEOUT_MS`,
  or a SessionEnd hook's own `timeout`): set `kill_exit_wait_ms` and
  `stopping_window_seconds` to at least twice the budget.
- **Callers** that wait on these values need to be told when you change one.
