# Experimental agents

Internal, unsupported opt-ins. Nothing here is part of the public contract;
it can change or go away in any release.

This page keeps setup, supervision and refusals together for both pane-only
agents. agent-director launches, tracks and ends Droid and OpenCode but
receives no reports from them. A supervisor reads each agent's pane.

## Setup

- `droid` 1.5.0 with auto-update disabled, signed in through a Factory
  subscription (no API key or BYOK). For executable selection, see
  [`droid_path`](#keys). Before setting an Autonomy Level,
  [confirm the organisation's cap](#template-settings).
- The [model check](#template-settings) is pinned to the list from Droid
  1.5.0's `droid exec --help`. On another Droid version, agent-director still
  refuses an Effort for an unlisted model with [`acceptance_unknown`](#refusals)
  until a release of agent-director includes a list rebuilt for that version.
- Before using another Droid version, repeat the live Guard, startup, model,
  prompt, input and quit checks with decoys. Check the footer and setting
  sources for the defaults, each Effort and each level. For a model and Effort
  pair the pinned list rejects, start Droid directly with the Guard, check
  whether the footer shows a different Effort from `/settings` and verify that
  the Guard still blocks a protected read.

  To compare Autonomy Levels, use a level below High, supplied by a default
  or a [Template](#template-settings) with `--autonomy-level low`. Confirm
  the effective level in the footer. Choose a command with no matching rule
  that Droid rates above that level's risk threshold and that is safe to
  run in the working folder. One safe example is creating a new empty
  folder with `mkdir`; on the checked Droid 1.5.0 installation, this
  prompted at Low as medium risk. Decline the prompt. If the command runs
  without a prompt, choose a lower level or another safe command before
  comparing. At High, check that the same command runs without asking under
  otherwise identical conditions. Also verify at High that the Guard blocks
  worker and subagent reads of protected files, `ask` prompts and `block`
  refuses.
- For OpenCode's pin and host-key setup, see [Supervising OpenCode](#supervising-opencode).
- `install.sh` neither discovers nor counts these agents; the install still needs one
  of the agents in [Requirements](install.md#requirements).
- Enable each agent with its own switch in `~/.config/agent-director/config.toml`:

```toml
[experimental]
droid = true
opencode = true
```

## Keys

| Key | Range | Default | Effect |
|---|---|---|---|
| `[launch] droid_path` | executable name, absolute path or `~/` path | unset | The program a Droid spawn or finished-ID reuse runs; empty or unset selects `droid`. The pane and bare-name lookup use agent-director's own `PATH`, even with a warm tmux server whose `PATH` differs. See [Droid secret paths](#droid-secret-paths) for PATH requirements and [Droid rules](#droid-rules) for the native check. Paths follow the other launch keys' expansion and refusals; a set value is one executable, without shell parsing or fallback. Follows the [configuration reload rules](configuration.md#when-a-change-takes-effect). |
| `[launch] droid_rules_path` | absolute path or `~/` path | unset | Operator's Rule Set File; empty or unset means no rules. Loading validates the path without reading the file; malformed values give `ErrConfigMalformed`. See [Droid rules](#droid-rules) for reloads, file reads and caller limits. |
| `[launch] droid_secret_paths_file` | absolute path or `~/` path | unset | Operator's Path List File; empty or unset refuses Droid launches. Loading validates and expands the path without opening the file; malformed values give `ErrConfigMalformed`. See [Droid secret paths](#droid-secret-paths) for content, refusals and reloads. |
| `[experimental] droid` | `true`, `false` | `false` | Enables Droid spawn, finished-ID reuse into Droid and Droid template creation. Reads, `kill`, `sweep`/`find-missing` and `expire` never consult it. |
| `[launch] opencode_path` | executable name, absolute path or `~/` path | unset | The program an OpenCode spawn or finished-ID reuse runs. Empty or unset runs `opencode` from the tmux server's `PATH`; a bare name also uses that `PATH`. Paths follow the other launch keys' expansion and refusals. A set value is one executable, without shell parsing, fallback or an advance check. Applies at the next launch. |
| `[experimental] opencode` | `true`, `false` | `false` | Enables OpenCode spawn, finished-ID reuse into OpenCode and OpenCode template creation, independently of `droid`. Reads, `kill`, `sweep`/`find-missing` and `expire` never consult it. |

A non-boolean `droid` or `opencode` is refused with `ErrConfigMalformed`.
The next call uses the switches
([reload rules](configuration.md#when-a-change-takes-effect)). With an agent's
switch off, its launches and templates are refused with
`ErrExperimentalAgentDisabled`, and refusal advice omits it from agent lists.

## Supervising Droid

First configure [Droid secret paths](#droid-secret-paths) and check the operator
prerequisites. Launch with exactly one model ID and no task. Choose the model
in a [Template](#template-settings) or on the call as below.

Droid's generated settings require user-owned directories from `~/.config`
down, with no group or other write permission; `agent-director/launch` and
its descendants must be 0700.

```sh
model='claude-opus-5-5'
id=$(agent-director spawn --cwd "$PWD" --agent droid -- --model "$model" | jq -r .instance_id)
agent-director read-pane --instance-id "$id"
```

The row stays `pending` through startup, work, prompts and idle. Tell these
apart from the pane, at a cost in supervision tokens.

1. **Running settings.** If a trust prompt blocks the footer, `/settings` or
   `/hooks`, follow step 2 and return here if you accept. Complete every
   check before assigning work.

   Match the footer's model to the display name `droid exec --help` gives for
   the requested ID. Check the Effort beside it (for example `Opus 5.5 (High)`)
   and the Autonomy Level on the left above the input box. Droid shows
   `xhigh` Effort as `Extra high` and `medium` autonomy as `Auto (Med)`.

   In `/settings`, open **Session Defaults**. Both values must match the
   footer. For each setting the [Template](#template-settings) supplies,
   check for its value and `[overridden by runtime --settings flag]`.
   For each omitted setting, that tag must be absent.

   On the checked installation, the defaults were `High` (no tag) for
   Opus 5.5's Effort and `Low [org default]` for autonomy. A user default
   can set autonomy to `High` without a tag. Check both effective values
   against the levels you intend, even if the displays agree.

   Confirm the Guard appears on the **Effective** tab in `/hooks`.
   **On any mismatch, stop and `kill` the worker.**

   A successful spawn doesn't confirm the running settings. Droid can silently
   upgrade a legacy model ID. Judge the running Effort by the footer because
   `/settings` shows the requested value. For example, agent-director refuses
   `glm-5.3` with `medium`. When started directly with that pair, Droid shows
   `Medium` in `/settings` but `GLM-5.3 (Max)` in the footer without warning.
2. **Folder trust.** `pre_trust` is always `skipped`. Droid 1.5.0 shows a
   trust prompt in a fresh folder. Inspect and answer it. If you decline,
   kill and reconcile the worker without assigning work.
3. **Permission prompts.** Inspect and answer each prompt under
   [Droid rules](#droid-rules); agent-director answers nothing.
   When plain text hides the selected choice, read with `read-pane --ansi` or
   [attach to the pane](usage.md#attach-to-a-spawns-pane). Answer with the
   menu's displayed key through `send-keys --allow-pending --key`; for a hash
   guard, take `pane_sha256` from a plain (non-ANSI) read and pass it as
   `--expect-pane-sha256` with the same `--n-lines`.
4. **Input.** Send only when the pane shows idle: Enter during a turn steers
   that turn. A send appends to any draft already in the editor, so before an
   independent task read the pane and clear unwanted text on purpose, then
   read again. Ctrl+U cleared typed text on 1.5.0:

   ```sh
   agent-director send-keys --instance-id "$id" --allow-pending --no-enter --text "$(printf '\025')"
   agent-director read-pane --instance-id "$id"
   agent-director send-keys --instance-id "$id" --allow-pending --text 'Describe the entry points.
   Then summarize the relevant files.'
   agent-director read-pane --instance-id "$id"
   ```

5. **Outcome.** A successful send means typing was attempted. Judge
   completion and failures (API, credit, sign-in) from the pane; an API
   connection failure shows there while the row stays `pending`. An idle
   editor or exit status zero is not task success.
6. **End.** Use Droid's own `/exit` after inspecting it, or `kill`; then
   reconcile and inspect:

   ```sh
   agent-director kill --instance-id "$id"
   agent-director find-missing
   agent-director get --instance-id "$id"
   ```

For a fresh conversation on the same ID, follow the
[live-row safeguards](caller-contract.md#caller-contract), then launch again
and repeat the running settings check. There is no `pause` or `resume`.

To keep a Template's settings, name it again. The row records only
`--model ID` in `agent_args`. Replaying those arguments alone loses the
Template's Effort and Autonomy Level, even an explicit `off`. This example
assumes you saved the [`droid-review` Template below](#template-settings).

```sh
agent-director spawn --instance-id "$id" --reuse-finished --cwd "$PWD" --template droid-review
```

If you overrode the Template's model, append `-- --model "$model"` with the
same model ID. If you launched without a Template, replace
`--template droid-review` with `--agent droid -- --model "$model"`.

Unavailable: lifecycle states, delivery and task-success proof, permission
relay, structured questions, context, subagent and spend readings.
`[defaults] relay_mode`, `inject_help_hook` and `disable_ask_user` have no
effect. The primary model does not pin native side calls, compaction or
subagents, whose model and spend stay outside accounting. The operator remains
responsible for the development network's approved-code, data and spending
rules. The lane blocks Secret Paths and AskUser as [Droid secret paths](#droid-secret-paths)
describes; it otherwise does not isolate Droid.

### Template settings

A Droid launch takes reasoning Effort and Autonomy Level only from a
Droid Template's `agent_args`.

**Confirm `maxAutonomyLevel` with your Droid organisation's administrator.**
Droid 1.5.0 doesn't show the cap in `/settings` or `/status`. Never set a
Template above it. Droid enforces the cap even on runtime overlays.
agent-director doesn't refuse an above-cap launch before startup.

If your organisation allows Medium, save a Template with High Effort and
Medium autonomy using `make-template`.

```sh
agent-director make-template --name droid-review --agent droid \
    --agent-args --model --agent-args claude-opus-5-5 \
    --agent-args --reasoning-effort --agent-args high \
    --agent-args --autonomy-level --agent-args medium
```

This saves the following settings in
`~/.config/agent-director/templates/droid-review.toml`.

```text
agent = "droid"
agent_args = [
  "--model", "claude-opus-5-5",
  "--reasoning-effort", "high",
  "--autonomy-level", "medium"
]
```

Launch with `agent-director spawn --cwd "$PWD" --template droid-review`.

Use either setting or both, in any order alongside the optional `--model ID`.
Give each option at most once, with its value as a separate argument. Values
are case-sensitive.

| Option | Accepted values |
|---|---|
| `--reasoning-effort` | `low`, `medium`, `high`, `xhigh`, `max` |
| `--autonomy-level` | `off`, `low`, `medium`, `high` |

`make-template` checks form and values, leaving model compatibility to
launch. Every spawn and finished-ID reuse rechecks the Template, including
hand edits. A call's `--model ID` replaces the model and keeps both settings.

To prevent silent Effort changes, agent-director checks that the model ID
matches a canonical ID on the [pinned list](#setup) exactly and that the
model accepts the requested Effort. Aliases, wildcards and legacy IDs are
then [refused](#refusals). Without an Effort, agent-director passes the model
ID to Droid without checking the list. Autonomy Level needs no model check.

For an omitted setting or a launch without a Template, Droid uses its own
[session defaults](#supervising-droid). Subagents inherit the level unless
Droid's `subagentAutonomyLevel` overrides it.

See [Factory's auto-run guide](https://docs.factory.com/autonomy-and-safety/auto-run)
for what each level permits without asking and [Rule Set limits](#rule-set-limits)
for how the Guard and the operator's `ask` and `block` rules apply at every level.

## Droid secret paths

Every Droid spawn and finished-ID reuse requires an operator's Path List and
a working Guard. Set `droid_secret_paths_file = "/opt/example/secret-paths.txt"`
under `[launch]` in agent-director's configuration.

The file must be readable, regular, UTF-8 and at most 1 MiB, with at least one
entry. Each entry is an absolute or `~/` path, without surrounding whitespace
or control characters. Blank lines and lines starting with `#` are skipped:

```text
# Example protected paths
/opt/example/private
~/example-private
```

Agent-director requires nonempty absolute HOME, expands `~/` against it and
cleans `.` and `..` lexically. Launch checks read the list, not the paths it
names. Consider including agent-director's install folder: the worker account
can rewrite its executable.

Before use, check both prerequisites: no organisation policy sets
`hooksDisabled` or `allowManagedHooksOnly`, and no other Droid hook rewrites
tool input, whether supplied by the user, project, folder, plugin or organisation.

After setting, changing or clearing the key, **restart a running MCP server**.
A Go Client takes the key at construction; CLI and TypeScript calls take it on
their next call ([configuration reload rules](configuration.md#when-a-change-takes-effect)).
The file's contents are read afresh at every Droid spawn and finished-ID reuse,
including through an existing Client or MCP server. File edits therefore apply
at the next launch. Reads, templates, cleanup and other agents never read it.
Running sessions keep their launch's settings; sessions started before the
Guard was added remain unguarded. Finished-ID reuse always gets the current
Guard and list, including reuse of an older row.

The Guard and expanded list belong to the [private launch overlay](#droid-launch-overlay).
A plain Droid started without that overlay has no Guard.

**Blocked calls.** A protected path is a listed path or anything inside it:

- Read, Create and Edit check the target path. ApplyPatch checks every add,
  update, delete and move header target, not the patch body.
- LS cannot list inside a protected folder, but may show its name when listing
  the parent. Grep and Glob block the whole search if its root reaches or
  contains a protected path; an omitted root uses the working folder. Glob
  also checks each pattern's literal folder before its first wildcard. Relative
  patterns start at the search root, absolute ones keep their own root, and
  patterns whose reach cannot be bounded are blocked. Searches are never narrowed.
- Execute blocks literal mentions of a protected path, even in text a command
  would only print: its full listed or resolved path, or `~/…`, `$HOME/…` and
  `${HOME}/…` for paths under HOME. A name must be delimited, so
  `~/example-private/file` and `~/example-private*` match, but
  `~/example-private-copy` does not. It does not interpret shell code.
- AskUser is always blocked, independently of `disable_ask_user`. Task itself
  receives no Guard decision; its subagent's tool calls get the same Guard.

File paths may be absolute or relative to the call's working folder. `~` and
`~/` are checked both literally relative to that folder and expanded against
nonempty absolute HOME. Unset, empty or relative HOME blocks a tilde-dependent
File Tool call and every Execute call. Absolute File Tool paths remain
independent of HOME. Checks cover both lexical cleaning and link traversal
with `..`, follow the existing prefix of a nonexistent target, and resolve listed links anew on
each call. Comparisons ignore case on macOS. Text merely carried by Create,
Edit or a patch, Grep's search/filter text and Glob's exclusion patterns is
not scanned for paths.

A block displays `agent-director blocked this call: <reason>`, with a fixed
reason and no path or input content. The call fails and the session continues.
The Guard only blocks: it adds no allow, ask or input rewrite. Unblocked calls
retain all other controls; a Guard block wins over a Rule Set allow. Invalid
input, decision errors and the Guard's own deadline failures block the call.

**Launch refusals.** `ErrLaunchGuardRefused` is an operator/configuration
refusal. It covers an unset list, an unreadable, nonregular, oversized or
non-UTF-8 file, no entries, an invalid entry or unusable HOME, an unavailable
Guard program or `sh`, an overlong command, or a failed or timed-out self-check.
At every spawn and finished-ID reuse, agent-director's PATH must be set and
nonempty, with only nonempty absolute components. An empty or relative component
gives `ErrLaunchGuardRefused`. A wholly empty or unset PATH can instead be refused
first by the launch's tmux lookup, with `ErrTmuxNotAvailable`, before the Guard step.
The complete command must be shorter than 128 KiB to leave room for its
terminating NUL. Before launch, agent-director checks that command through
`sh` on its own PATH; wrong statuses, output-bound failures and incomplete
process cleanup refuse it. Repair the list, PATH or installed program/shell
dependency, then retry. If cleanup failed, stop the leftover check processes
before retrying.

The refusal names a problem kind and, for an invalid entry, its source line;
it never echoes entries, file contents, environment values or check output.
It writes no row, session, trust entry or launch file and launches nothing. Refused reuse keeps
the prior records and files. Tmux's shared socket directory may already exist
and is outside this guarantee. Later launch-file I/O failures retain their
existing error and rollback behavior.

Caller or template environment overrides also cannot select other settings,
PATH or loader code: the [reserved environment keys](#refusals) give
`ErrReservedEnvKey`, even with empty values.

**Limits.** This is not an operating-system boundary:

- Execute can still reach protected paths through partial globs such as
  `~/example-pr*/file`, other variables, `cd` followed by relative paths, or
  strings generated or encoded at run time. Scripts and programs can open
  files themselves, including a nested agent started by the worker.
- MCP/plugin tools and unchecked native features are outside the path checks,
  including Script's own code, FetchUrl, missions, automations and custom droids.
- Hard links are not covered. A symbolic link can change between check and use.
- Input-rewriting hooks or organisation policy can defeat the Guard. If the
  hook cannot run for Droid's whole 60-second timeout, Droid can fail open;
  this outer timeout remains a limit despite the Guard's own blocking deadline.
  Rewriting agent-director's executable also weakens the Guard.
- Workers can read and disclose unprotected data. They can also change later
  launches by editing agent-director's configuration or native settings. See the
  [Rule Set limits](#rule-set-limits) for non-shell reads and edits.

## Droid rules

The operator can set `droid_rules_path = "/opt/example/droid-rules.json"`
under `[launch]` in agent-director's configuration. Empty or unset keeps the
existing launch behavior. Callers cannot supply, change or remove rules through
spawn, finished-ID reuse, `make-template` or template files; caller permission
entries and `--settings` remain [refused](#refusals).

After setting, changing or clearing `droid_rules_path`, **restart a running
MCP server**. A Go Client takes the key when constructed; CLI and TypeScript
client calls take it on the next call. These are the existing
[configuration reload rules](configuration.md#when-a-change-takes-effect).
The Rule Set File itself is read afresh at every Droid spawn and finished-ID
reuse on every surface, so file edits apply at the next launch. Templates,
reads, cleanup commands and other agents never read it.

The file is a readable regular file of at most 1 MiB containing Droid's
standalone JSON rules object, for example:

```json
{
  "version": 1,
  "rules": [{
    "id": "scheduler-read",
    "decision": "allow",
    "match": {"prefix": ["/opt/example/bin/jobsched", ["wait", "status", "results", "list"]]},
    "tests": {
      "match": ["/opt/example/bin/jobsched status job-1"],
      "noMatch": ["/opt/example/bin/jobsched submit"]
    }
  }]
}
```

Only `version` and `rules` are allowed at the top level. `version` must be 1
and `rules` nonempty. Each rule requires string `id` and `decision`,
`match.prefix` (a nonempty array of strings or nonempty string-alternative
arrays), and `tests.match` and `tests.noMatch` (string arrays, both nonempty
for Droid 1.5.0). Optional fields are string `reason` and boolean `enabled`,
which must be `true`; remove disabled rules. Unknown fields, wrong JSON types,
empty or repeated IDs and IDs beginning `builtin/` are refused.

`allow` gives a matching command an allow; `ask` requires approval and `block`
refuses it. For `allow`, every alternative at prefix position zero must be
exactly `tail` or `head`, or an absolute program path. Relative paths, `~/`
paths and other bare names are refused. Recognized shells, interpreters and
command runners are refused even by absolute path, including versioned names
such as `python3.11`, `pypy3`, `lua5.4`, `node18` and `ruby-3.1`, and runners
such as `env`, `xargs`, `ssh` and `docker`. Any other absolute program is
trusted as listed by the operator; agent-director cannot judge its safety.
Ask and block rules may use any prefix and only add prompts or refusals.

See [Droid's permission rules](https://docs.factory.com/autonomy-and-safety/permission-rules)
for matching and examples. Check the file with the same Droid program the
launch uses:

```sh
droid rules check --file /opt/example/droid-rules.json
```

Each launch rewrites IDs to `agent-director/<launch token>/<operator id>` so
they cannot shadow inherited rules. It then runs Droid's check on a private
copy of the exact rules it will launch. With rules configured, a bare
`droid_path` or the default `droid` follows the [executable lookup](#keys);
the check and pane use that same absolute program.
An unavailable program, nonzero exit, output over 1 MiB per stream or failure
to finish within 10 seconds refuses the launch. No partial Rule Set launches.

`ErrPermissionRulesRefused` is a configuration refusal: an operator must fix
the file or Droid program before retrying. It names the problem kind and,
when known, the zero-based `rules[N]`, without rule text, file contents or
native output. Refusal precedes any row insert/reset, session, trust entry or
launch file write. This guarantee covers agent-director's own launch resources;
tmux's shared per-user socket directory may already have been prepared.
The private check copy is removed before returning; if
cleanup fails, the error says so. Stop any check processes reported as left
running, and remove only the failed check's `agent-director-droid-rules-*`
temporary directory before retrying.

The rules share the [Guard's private launch overlay](#droid-launch-overlay).
Give workers the exact **Covered Spellings** that match
the operator's allow rules, each alone or piped into `tail` or `head`, without
redirects. Relative or `./` spellings, `bash` prefixes, leading assignments,
and pipelines containing an uncovered command gain no allow. No other chain
is promised. Inspect remaining prompts and choose one-time allow or cancel,
never a persistent "always allow" choice.

### Rule Set limits

- Only Covered Spellings gain an allow, with unrestricted trailing arguments.
  Project or user rules can add allows. Other rules, safeguards or hooks can
  still ask or block.
- Block rules match whole tokens. A rule for `pkill tmux` misses `pkill tmuxd`,
  and one for `git clean` misses `git cleanup`. Block rules cover only the
  listed spellings, so another path, wrapper or alias for the same program
  can bypass them.

In Normal Mode, the effective Autonomy Level governs what Droid can do
without asking.

- Even at Off, Droid can use built-in read tools and run commands allowed by
  policy.
- At Low or higher, Droid can also create, edit and patch unprotected non-system
  files such as configuration and wrappers. A test file can change after a
  wrapper checks it, or repository settings can add a git filter or
  text-conversion program after a check.
- At Low, Droid can run low-risk commands with no matching rule and low-risk
  MCP tools. Medium and High each raise that risk threshold.
- At Medium or High, a worker may run tests on the host using a spelling
  the operator's block rules miss.

At every level, the [Guard](#droid-secret-paths) still blocks protected calls
and AskUser. The operator's `ask` rules still require approval and `block`
rules reject the command. Droid's safety and sandbox checks can prompt
separately. Neither the Guard nor the Rule Set is an operating-system sandbox
or a guarantee against arbitrary commands.

## Supervising OpenCode

Use OpenCode 1.19.4 with auto-update disabled, on the agents' tmux server's
`PATH` or named by `opencode_path`. agent-director supplies
`OPENCODE_DISABLE_AUTOUPDATE=1` and native `autoupdate: false`. Repeat the
startup, model, permission, input and quit checks before using another version.
Enable its switch under [Setup](#setup).

**Live acceptance:** agent-director's acceptance with OpenCode 1.19.4 and
these settings established host-key use over a saved credential, exact model
and tool use, ordinary ask with Allow once and Reject, multiline input,
visible busy, done and tool-error states, and quit with fresh reuse.
Provider/API error display remains untested.

Set `OPENROUTER_API_KEY` in agent-director's own environment, never in
`extra_env`. For MCP this means the long-lived server's environment; restart
it after changing the key. agent-director gives the key only to that session
and points OpenCode's OpenRouter provider at it. Live acceptance confirmed
that native explicit-provider-key precedence uses it ahead of a saved
credential.

Before each spawn, vet the resolved launch environment, including caller and
template config selectors, `HOME`, the working directory's `opencode.json` or
`.opencode/` settings and plugins, and signed-in console or remote organization
settings. They can override ask or change credential routing. Keep them
compatible with the intended host key, OpenRouter endpoint and ask policy;
the pane check cannot prove this, and agent-director adds no scanner or isolation.

Launch with exactly one `--model openrouter/<id>` and no task. There is no
default or fallback in agent-director; a template may defer the model to spawn.

**Credential-selection check** (passed in live acceptance):

1. Create an owned private root with fresh work and native data directories:

   ```sh
   check_root=$(mktemp -d "$HOME/opencode-check.XXXXXX")
   mkdir -m 700 "$check_root/work" "$check_root/data" "$check_root/data/opencode"
   ```

   Write only `$check_root/data/opencode/auth.json`, mode 0600: a JSON object
   whose `openrouter` entry has `type` set to `"api"` and `key` set to a
   visibly fake, nonempty string that cannot authenticate. Use the pinned
   [auth format](https://github.com/anomalyco/opencode/blob/148842ef7cb1bc34192b3fff57d0f9721ab9c801/packages/opencode/src/auth/index.ts)
   and [data path](https://github.com/anomalyco/opencode/blob/148842ef7cb1bc34192b3fff57d0f9721ab9c801/packages/core/src/global.ts);
   never read, copy or change an existing real auth file. Never print the host
   key or inspect process environments.
2. Confirm that native OpenCode recognizes the synthetic saved OpenRouter
   entry, using the same pinned executable as `opencode_path` if set:

   ```sh
   env -u OPENROUTER_API_KEY XDG_DATA_HOME="$check_root/data" opencode auth list
   ```

   Require the OpenRouter entry to be listed. If this pin has no listing,
   verify the file's format against its pinned source instead.
3. With the host key present, launch in the owned root:

   ```sh
   model='openrouter/<id>'
   id=$(agent-director spawn --cwd "$check_root/work" --agent opencode --extra-env "XDG_DATA_HOME=$check_root/data" -- --model "$model" | jq -r .instance_id)
   agent-director read-pane --instance-id "$id"
   ```

   Before any work, check the pane for version 1.19.4, the exact provider and
   model, and normal ask mode. On any difference or doubt, stop and `kill`:
   OpenCode can fall back from an invalid ID. A model-catalog entry, an accepted
   launch and an exit code are not evidence of the running model or task success.
   Submit one small request to read an owned fixture file. Require a successful
   model reply and the correct tool result: the synthetic saved key cannot
   authenticate. On an authentication failure, stop and report it.
4. End and reconcile that session using [Pane-only rows](#pane-only-rows).
   With the synthetic credential still present, check the missing-key refusal:

   ```sh
   env -u OPENROUTER_API_KEY agent-director spawn --cwd "$check_root/work" --agent opencode --extra-env "XDG_DATA_HOME=$check_root/data" -- --model "$model"
   ```

   Require `ErrHostCredentialMissing`. Both `env -u` commands unset the key
   only for that invocation; leave the host and MCP server environment intact.
5. Pass the same `XDG_DATA_HOME` in `extra_env` on every launch and finished-ID
   reuse during this check, keeping native data away from real saved credentials.
   After all owned sessions have stopped and been reconciled, remove the
   synthetic `auth.json`. Keep or remove only the rest of the owned root.

Normal edits and shell commands use native ask. Inspect each prompt and
choose Allow once or Reject, never Always or auto approval. agent-director
answers nothing; use the ANSI inspection and manual-key procedure under
[Supervising Droid](#supervising-droid) when the selection is unclear.
Known native behavior: a shell command that only redirects into a file can
run without asking, `!` commands typed in OpenCode run directly, and OpenCode
may load `AGENTS.md` files it encounters. Native ask is not a shell gate or a
sandbox.

Use Droid's pane inspection, input, outcome and kill/reconciliation procedure,
with the shared [pane-only input and recovery rules](#pane-only-rows). Wait for
idle and clear unwanted drafts before a new task; no busy-input behavior is
promised. Live acceptance confirmed Ctrl+U clearing, multiline input and
`/exit`. Inspect failures promptly; provider/API error display remains
untested. Finished-ID reuse starts a
fresh native conversation, with `--agent opencode` and the explicit model;
native data stays in OpenCode's own storage and is not deleted by agent-director.

The same unavailable capabilities and costs listed under Droid apply:
supervision tokens for pane reading, manual prompts, no delivery/task-success
proof or resumable conversation through agent-director, and no context,
subagent or spend readings. Selecting the primary model does not pin side
calls, compaction or subagents; their models and spend stay outside accounting.
The operator remains responsible for the development network's approved-code,
data and spending rules.

## Pane-only rows

`get`, `get-many`, `list` and `status` carry `integration_mode: "pane_only"`
(omitted for other agents; Go `IntegrationMode`). A live row stays `pending`; it never
reports work, idle, questions or permission waits. On `get` and `get-many`,
context fields are all `null` and `idle_screen_availability` is `unavailable`;
`status` also reports that availability. `list-subagents` returns
`tracked: false` with an empty list. Hook reports change none of these.
Past the pending grace period, a recovery check that finds the agent alive
sets `liveness_note: unreported`, read with `get` or `get-many`. This is
expected; the hook diagnoses in [Operator actions](operator-actions.md) do not apply.

`pause`, `resume`, `decide`, `record-pane-answer` and `send-keys` with
`delivery_request_id` refuse with `ErrAgentCapabilityUnsupported` before any
change or input. The lane creates no permission requests, so `send-keys`
with a `request_token` gives `ErrNoOpenPermissionRequest`, and `get-permission`
or `record-pane-answer` with one gives `ErrPermissionRequestNotFound`.

Plain `send-keys` needs `allow_pending` and the owned pane. An optional
`expect_pane_sha256` keeps its guard (a plain read's hash, same `n_lines`).
It strips CR, keeps LF as newlines and adds one Enter unless `no_enter`; `key`
sends one key without Enter. Success returns `{}`, with no delivery,
deduplication or task-success proof. After a failed or uncertain send, read the
pane; never resend text or Enter blindly.

Recovery is a fresh `spawn --reuse-finished` under the
[live-row, kill and reuse safeguards](caller-contract.md#caller-contract).
`kill` alone does not finish the row: run `find-missing` and inspect `get`
before reuse. `missing` alone is not proof of exit.

## Refusals

These refusals launch nothing and write no row, session, trust entry or
launch file. Refused reuse preserves the earlier records and files. A refused
`make-template` creates or replaces nothing.

- `ErrExperimentalAgentDisabled`: the selected agent's opt-in is off.
- `ErrModelMissing`: a spawn or reuse resolves no model. Supply one split
  `--model ID` for Droid or `--model openrouter/<id>` for OpenCode; a template
  may defer it to the spawn.
- `ErrSpawnDeniedFlag` covers invalid arguments. A launch call or OpenCode
  Template accepts only one split `--model ID`. Only Droid Templates also
  accept the two [Template settings](#template-settings). Repeated options,
  missing, empty or option-like values, `--name=value`, positional tasks,
  caller-supplied `--settings` files and other options are refused.
  Set the Effort with `--reasoning-effort` in a Droid Template. agent-director
  refuses `-r` (Droid's resume option) and `custom:` selectors.
  OpenCode requires `openrouter/` and a nonempty ID, without catalog lookup.
  agent-director passes accepted model IDs unchanged.
- `ErrAgentSettingRefused` gives only `setting` and `reason` in `err_details`
  (TypeScript `errDetails`). It never echoes the value, model ID or Template
  contents. An unchanged retry fails again.
  - For `effort` or `autonomy_level`, `unknown_value` means the value isn't
    one of the [accepted values](#template-settings). Fix the Template.
    This is the only reason for `autonomy_level`.
  - For `effort` at launch, `not_accepted_by_model` means the listed model
    doesn't support that Effort. `acceptance_unknown` means the model ID
    isn't listed. Choose a compatible model or revise the Template's Effort.
- `ErrHostCredentialMissing`: an OpenCode spawn or reuse has no nonempty
  `OPENROUTER_API_KEY` in agent-director's own environment, even if OpenCode
  has saved credentials. Template creation does not require the key.
- `ErrAgentCapabilityUnsupported`: explicit or template-inherited
  `relay_mode: "on"`. Omitted relay is `off` whatever the global default.
- `ErrPermissionsUnsupported`: any `allow`, `deny` or `ask` entry.
- `ErrLaunchGuardRefused`: the [Droid launch Guard](#droid-secret-paths)
  could not be set up or checked.
- `ErrPermissionRulesRefused`: the operator's [Droid Rule Set](#droid-rules)
  or its native check was refused.
- `ErrReservedEnvKey`: Droid `extra_env` holds `FACTORY_API_KEY`,
  `AWS_BEARER_TOKEN_BEDROCK`, `FACTORY_HOME_OVERRIDE`,
  `FACTORY_RUNTIME_SETTINGS_PATH`, `FACTORY_RUNTIME_SETTINGS_SOURCE`,
  `FACTORY_RUNTIME_SETTINGS_SHA256`, `FACTORY_RUNTIME_SETTINGS_ORIGIN`,
  `FACTORY_ORG_MANAGED_SETTINGS_LOCAL_PATH`, `FACTORY_ORG_MANAGED_SETTINGS_URL`,
  `PATH` or any key beginning `LD_`. OpenCode `extra_env`
  holds `OPENROUTER_API_KEY`, `OPENCODE_CONFIG`, `OPENCODE_CONFIG_DIR`,
  `OPENCODE_CONFIG_CONTENT`, `OPENCODE_AUTH_CONTENT` or `OPENCODE_PERMISSION`.
  Presence is refused even with an empty value, for spawn, finished-ID reuse,
  `make-template` and template use. A caller's `OPENCODE_DISABLE_AUTOUPDATE`
  is accepted and overridden. The usual `HOME`, `AGENT_DIRECTOR_*` and malformed-key refusals
  also apply. Diagnostics never echo rejected values.

The Go client exports these sentinels; the TypeScript client throws the
matching error classes.

## Droid launch overlay

agent-director passes Droid only `--settings <overlay>` and writes nothing to
`~/.factory`. The private `droid-settings.json` contains the requested model ID,
the Guard with its expanded Path List and any checked [Rule Set](#droid-rules).
A Template's Effort adds `reasoningEffort`. Its Autonomy Level adds
`sessionDefaultSettings.autonomyLevel`. Unset keys are omitted, so setting
neither leaves the overlay bytes unchanged. The file contains no credentials.

The file is 0600 in the 0700 directory
`~/.config/agent-director/launch/<store_id>/<launch_token>/`. Reuse and
expiry clean up old overlays when safe. An uncertain launch keeps its file.
For a failed reuse or resume warning, see
[Retained launch files after failed launch](operator-actions.md#retained-launch-files-after-failed-launch).
OpenCode launches write no launch files.
