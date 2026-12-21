# Settings

agent-director adds launch settings without rewriting your agent's configuration
files. This page covers that layer and agent-director templates. For native
settings, see the [Claude Code settings reference](https://docs.claude.com/en/docs/claude-code/settings)
and [Codex configuration reference](https://developers.openai.com/codex/config-reference).

## What `--settings` carries

Claude launches receive inline JSON through `--settings` containing:

- State-tracking `hooks`, described in [Hooks](hooks.md#the-twelve-state-tracking-hooks).
- Optional `permissions.allow`, `deny` and `ask` from spawn parameters, or
  `permissions.allow` from resume, plus the configured `disable_ask_user` deny.
  See [permission meaning and lifetime](permissions.md#the-three-arrays).
- `statusLine` and `subagentStatusLine` callbacks for
  [experimental context fullness](caller-contract.md#experimental-context-fullness).
  They forward the input, output and exit status of status-line commands in
  user, project and local settings. A status line added only by a
  `[launch] claude_path` wrapper's own `--settings` is not forwarded.
  Set `[defaults] disable_context_fullness = true` to omit both callbacks
  and leave Claude Code's status lines alone.

This JSON lasts for the launch and needs no cleanup. Claude Code merges it
with its own settings; see [Fire order](hooks.md#fire-order) for hook layering
and [Permissions](permissions.md#per-tier-concatenation) for permission lists.

## Cursor launch settings

Cursor uses managed session setup rather than Claude's `--settings`.
With `inject_help_hook` enabled, fresh, latest-loaded and confirmed replacement
conversations receive guidance through a session-scoped stdio MCP registration.
No dashboard registration or native-home edit is required. Delivery and
compaction limits are in [Hooks](hooks.md#what-agent-director-help-actually-outputs).

`disable_ask_user` accepts either value but neither enables questions.
[Cursor permissions](permissions.md#cursor-spawns) owns enforced behavior and
permission-list handling.

Cursor pre-trust grants no trust: `no_pre_trust` reports `skipped`; otherwise
the unsupported attempt reports `failed` with a warning and launch continues.
Neither establishes readiness or changes permission policy. It edits no Cursor
authentication or configuration files and approves no dialog. Spawn or reuse
saves its own `no_pre_trust`; resume retains it. See
[Fresh Cursor use](usage.md#fresh-cursor-use) for supported launch and account limits.

## What a Codex launch carries

Every Codex spawn, reuse and resume adds a command-line settings block.
It writes nothing in the Codex folder, project `.codex/` or spawn's cwd.

- Runs without a shared background service; existing services are unused.
- Runs inline with `--no-alt-screen`, preserving scrollback for
  [`read-pane`](cli-reference.md#read-pane).
- Adds the [Codex hook entries](hooks.md#the-codex-entry-set), trusted even
  with `no_pre_trust` or failed pre-trust. Your own hooks remain separate.
- Disables the paste-burst delay. See
  [Ordinary text submission](caller-contract.md#ordinary-text-submission).
- Disables the question tool while `disable_ask_user` is on; see
  [Permissions](permissions.md#disable_ask_user-config).
- Enables `write_stdin_approval`; see [Codex spawns](permissions.md#codex-spawns)
  for what it relays and how to turn it off.
- Sets `BASH_ENV` empty unless the call or template's `extra_env` overrides it.
  Keep [shell startup output](hooks.md#the-shell-between-codex-and-the-hook) silent.
- Adds folder trust and a hook-review bypass only when
  [pre-trust](#pre-trust-for-codex) is `ok`. Folder trust replaces any
  `projects` table in the caller's launch arguments.

### Readiness launch settings

Codex spawns and finished-ID reuses, including Claude-to-Codex reuse, receive
readiness logging settings when a Codex executable resolves and the
launch has no startup prompt. Any operand in `agent_args`, including a word
after `--`, counts as a startup prompt. A resume drops that saved prompt and
receives these settings when an executable resolves and the
[goal check](caller-contract.md#pending-rows-and-startup-screens) passes.
Other agents do not receive them.

`-c log_dir` normally points to
`~/.config/agent-director/launch/<store_id>/<launch_token>/codex-log/`, under
agent-director's `HOME`, even with a custom database or `CODEX_HOME`.
When native input is prepared, readiness shares that launch's native-input
log folder, `~/.config/agent-director/input/<store_id>/<launch_token>/`,
instead. There is one provider log folder per launch.
It relocates both Codex's plaintext `codex-tui.log` and its logs database.
The setting follows [Codex's layers](#codexs-layers); no Codex configuration
file is rewritten.

Readiness preparation appends `codex_tui::app::startup=info` to `RUST_LOG`
when the resolved call/template `extra_env` (the saved map on resume)
explicitly supplies that key. Other directives are preserved; an explicit
empty value becomes just that directive. Without that key, this step adds no
`RUST_LOG`; a pinned resume retains any value in its selected provider
environment.

For a watched launch with native input, native preparation preserves the
incoming `RUST_LOG` when present. When absent, it supplies
`off,codex_tui=info,codex_tui::app::startup=info`.
Generated settings never enter the saved map, so directives do not accumulate
across resumes.

The readiness record, `codex-readiness.json`, stays in the launch folder.
A no-prompt spawn or reuse with `executable_unavailable`, and a resume with
`executable_unavailable` or `resume_goal`, gets the record only, with no readiness
log folder. Each watched Start has a new log folder.
Before launch, agent-director prepares the record at 0600 and the launch and
log folders at 0700.

Eligible expiry and reuse reclaim these resources, as do held-name and
definite no-start failures under the launch cleanup guards. A resume also
reclaims only the previous Start's readiness resources after its move and
launch outcome handling, once no old session remains and the old process is
gone or unrecorded. Wake, settings and native-input files are retained. See
[launch-file lifecycle](architecture.md#per-agent-launch-composition).
Cleanup removes the record and current-user regular files immediately inside `codex-log/`,
then empty folders. Links, nested content, foreign-owned or special entries
and unrelated files survive. Uncertain launches can retain resources; use
[operator session inspection](operator-actions.md#inspect-and-end-a-session-by-hand)
to establish which launch still runs. Native-input evidence below has its
own retention policy.

### Ordinary delivery launch settings

A fresh launch using the arguments supported by
[Ordinary text submission](caller-contract.md#ordinary-text-submission), with
exactly Codex 0.159.2 or Claude Code 2.1.280, receives these additions.
Resumed conversations, unsupported versions and other agent arguments do not.
For agents busy send does not cover, native confirmed delivery requires Linux;
literal input remains available without that capability. Covered Claude sends
use [busy send](caller-contract.md#covered-sends), regardless of these launch
additions, Claude's version, config directory or keybindings.

- **Claude Code:** a generated `--session-id`,
  `--debug-file <evidence-dir>/claude-debug.log` and `-d hooks`.
  The launch pins agent-director's `HOME` and the selected
  [`CLAUDE_CONFIG_DIR`](multi-account.md), or unsets the selector for the
  default configuration. These additions also apply with a relative config
  directory or an existing or unreadable `keybindings.json`.
- **Codex:** `-c log_dir="<evidence-dir>"`, `RUST_LOG=off,codex_tui=info`,
  a pinned Codex 0.159.2 keymap through `-c tui.keymap=…`, and
  `-c tui.vim_mode_default=false`. These override user, project and cloud
  keybindings and keep Vim disabled. The Insert binding is omitted because
  Codex 0.159.2 does not accept it in keymap config. The logging setting overrides
  `extra_env.RUST_LOG`. `CODEX_HOME` follows
  [Codex group folders](multi-account.md#codex-group-folders).
  A higher-priority `/etc/codex/managed_config.toml` containing keymap or Vim
  settings, or one that cannot be read or parsed, disables native confirmed delivery.

Diagnostics persist without automatic cleanup in
`~/.config/agent-director/input/<store_id>/<launch_token>/`, under
agent-director's nonempty absolute `HOME`, even with a custom database or
agent config path.
The directory is private (0700). Evidence files and the adjacent
`<launch_token>.lock` and `<launch_token>.intent.lock` files are 0600.
Provider transcripts stay at provider paths. Prompts and retained input proof
are private database records. For inspection and recovery, see
[Unresolved ordinary input](operator-actions.md#unresolved-ordinary-input).

### Codex's layers

agent-director's command-line block overrides Codex's native settings and the
caller arguments supplied at spawn or replayed at resume. It appears before
any `--` separating the prompt.

agent-director does not duplicate a caller's `--no-daemon`, `--no-alt-screen`,
`--dangerously-bypass-hook-trust` (with pre-trust `ok`) or
`--enable write_stdin_approval` given before any `--`. Codex rejects
repetitions within the caller's own arguments. Conflicting arguments and their
refusals are in the [caller contract](caller-contract.md#spawn-and-template-input-refusals).

### Pre-trust for Codex

Pre-trust applies only to the spawn's cwd for that launch. It writes no Codex
file. The result's `pre_trust` is:

| Result | Launch behavior |
| --- | --- |
| `ok` | Adds folder trust and bypasses hook review |
| `skipped` | `no_pre_trust` is set; Codex uses its recorded trust for your folders and hooks |
| `failed` | Launch continues without folder trust or hook-review bypass; see [input handling](caller-contract.md#spawn-and-template-input-refusals) |

agent-director's own hooks stay trusted in every case. Use an absolute
`CODEX_HOME` when selecting a [group folder](multi-account.md#codex-group-folders).
`-C`, `--cd` or `--worktree` can move Codex away from the trusted cwd.
Folder trust does not persist to later manual runs; Claude Code's pre-trust does.

## `defaults.inject_help_hook` config

```toml
[defaults]
inject_help_hook = true
```

Its default and how the installer sets it are in
[Configuration](configuration.md#keys).

When enabled, managed Claude and Codex launches add a `SessionStart` help
entry using the absolute installed binary path
`~/.config/agent-director/bin/agent-director`. This works with a separate
`CLAUDE_CONFIG_DIR` that has no persistent help hook. Cursor receives
session-scoped MCP guidance instead. Turning this off does not disable
state reporting.

The installer also adds [persistent Claude help hooks](hooks.md#persistent-hooks-the-help-on-sessionstart-pair).
Manual Codex sessions need the entry below.
[Hooks](hooks.md#what-agent-director-help-actually-outputs) describes delivery.

## Set up agent-director in a Codex folder

Add these two entries by hand to `config.toml` in the default Codex folder
(`~/.codex`) or each [group folder](multi-account.md#codex-group-folders).
Replace `/home/you` with your home directory.

The MCP entry forwards the caller id and tmux environment so child spawns
have the correct parent and tmux server:

```toml
[mcp_servers.agent-director]
command = "/home/you/.config/agent-director/bin/agent-director"
args = ["serve", "--stdio"]
env_vars = ["AGENT_DIRECTOR_INSTANCE_ID", "TMUX", "TMUX_TMPDIR"]
```

The help entry supplies the verb list at session start.
`AGENT_DIRECTOR_AGENT=codex` selects Codex's structured response;
`additionalContextLimit = 4000` allows the whole list:

```toml
[[hooks.SessionStart]]

[[hooks.SessionStart.hooks]]
type = "command"
command = 'AGENT_DIRECTOR_AGENT=codex "$HOME/.config/agent-director/bin/agent-director" help'
additionalContextLimit = 4000
```

Codex asks to trust this help entry when it is added or changed.
With this entry and `inject_help_hook` on, a managed launch receives the list
twice. MCP approvals are covered by
[Codex permissions](permissions.md#codex-spawns), and calling options by
[Drive a spawn from another agent](usage.md#drive-a-spawn-from-another-agent).

To remove the setup, delete the `[mcp_servers.agent-director]` table and the
help entry's `[[hooks.SessionStart]]` pair. `uninstall.sh` leaves both in place,
along with Codex's own trust record. Entries must name the current installed
binary path; see [Upgrade](install.md#upgrade).

## Clean-slate Spawns

Pass Claude Code's `--setting-sources` through `agent_args` to exclude selected
user, project or local settings:

```sh
agent-director spawn --cwd /tmp --agent claude --delivery busy_send -- --setting-sources project,local
```

This excludes user settings but keeps project and local settings.
agent-director's `--settings` and managed policy still apply. Native flag
details are in the [Claude Code CLI reference](https://docs.claude.com/en/docs/claude-code/cli-reference).

## Templates and per-call merge

A template at `~/.config/agent-director/templates/<name>.toml` supplies spawn
defaults. `--template <name>` selects it. This merge is separate from the
agent's native settings merge.

### Merge rules

| Field | Rule |
| --- | --- |
| Scalars (`cwd`, `relay_mode`, `agent`) | Non-empty per-call value replaces the template; empty falls back |
| `delivery` | Stated per-call value replaces the Template for that launch; omitted inherits; empty is invalid |
| Maps (`extra_env`, `labels`) | Merge keys; per-call keys win |
| `permissions.allow`, `deny`, `ask` | Concatenate template entries then per-call entries |
| `agent_args` | For Claude Code, Codex and Cursor, a supplied list replaces the template's entire list. Omit it to inherit arguments for the same agent. See [pane-only template rules](experimental.md#template-settings). |

Omitted permission lists inherit unchanged. `extra_env` keys must be valid
environment names; `HOME` and `AGENT_DIRECTOR_*` are reserved.
For account selection, use [Multi-Account](multi-account.md).
Input refusals belong to the [caller contract](caller-contract.md#spawn-and-template-input-refusals).
Delivery validation and resume's current-Template rule are in
[Delivery Setting](caller-contract.md#delivery-setting).

### The agent and its arguments

Choose the case-sensitive `claude`, `codex` or `cursor` through the call's
`agent`, otherwise the template's. A template with `agent_args` must name
its `agent`; those arguments are inherited only for that agent.

For another agent, supply replacement arguments or use its own template. See
[input refusals](caller-contract.md#spawn-and-template-input-refusals).

MCP and Go treat an explicit empty `agent_args` list as a replacement.
The CLI and TypeScript treat it as omitted.

For pane-only agents, an empty replacement leaves no model, so the launch
is [refused](experimental.md#refusals). Overriding the model keeps the
[matching template's settings](experimental.md#template-settings).

### Reserved per-invocation params

Templates cannot set `template`, `instance_id`, `tmux_session_name` or
`reuse_finished`. `agent` is allowed.

### One spelling per key

Table and key names are case-insensitive. Keep one spelling per key, including
across tables such as `[permissions]` and `[Permissions]`.
Keys within `[extra_env]` and `[labels]` remain case-sensitive:
`FOO` and `foo` are distinct.

### Example

```toml
# ~/.config/agent-director/templates/dev.toml
cwd        = "/home/me/repos/widget"
relay_mode = "off"
agent      = "claude"
delivery   = "busy_send"
agent_args = ["--model", "opus"]

[labels]
project = "widget"

[permissions]
allow = ["Bash(npm test)"]
deny  = ["Bash(rm)"]
```

```sh
agent-director spawn --template dev --label env=dev --allow 'Bash(jq)'
```

The spawn inherits the cwd, agent, delivery, arguments and deny list. Its
labels are `project=widget` and `env=dev`; its allow list contains
`Bash(npm test)` and `Bash(jq)`.
