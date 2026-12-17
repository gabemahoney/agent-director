---
name: install-agent-director
description: Install agent-director on a machine that does not have it yet. Runs the bundled install.sh against the user's ~/ — creates ~/.config/agent-director/ with permanent runtime/admin entries and retained versions after exempt store setup, and, with Claude Code present, injects two persistent `agent-director help` hooks into ~/.claude/settings.json (SessionStart + SessionEnd reason=compact), and, with `--schedule`, sets up recovery (sweep when supported, otherwise find-missing) and separate expire cleanup (cron, else systemd user timers; otherwise it warns that it could not find active --schedule entries for both jobs). Needs Claude Code, Codex or the standalone Cursor agent on the machine. Use this skill when the user says "install agent-director" or "set up agent-director" on a new machine. To upgrade an existing install, use upgrade-agent-director instead.
---

## First-time install on a brand-new machine

First perform the [layout check](#before-the-questions-an-existing-install-and-which-agents),
even when an install appears absent. Partial versioned layouts use file-only
recovery, not this fresh-install flow.

If this skill isn't yet on the machine (no checked-out repo, no
cached `install.sh`), choose a release tag once. To find the latest, run this
read-only command:

```sh
curl -fsSLI -o /dev/null -w '%{url_effective}\n' https://github.com/gabemahoney/agent-director/releases/latest
```

If curl fails or its URL does not end in `/releases/tag/<tag>`, stop and
hand the operator the output unless they provide a release tag. Replace both
`<tag>`s below with that tag so the installer and binaries match:

```sh
curl -fsSL https://raw.githubusercontent.com/gabemahoney/agent-director/<tag>/skills/install-agent-director/install.sh | bash -s -- --from-release <tag>
```

The rest of this skill assumes `install.sh` is already on disk (in a
checkout or alongside SKILL.md). Use the one-liner above to bridge the
gap on a fresh host, or run the interactive flow below for a new install.
An upgrade, or a re-install of an existing install, follows the upgrade
skill instead.

## When to invoke

Trigger phrases: "install agent-director", "set up agent-director".

An upgrade, re-install or partial versioned-layout recovery follows the [upgrade skill](https://github.com/gabemahoney/agent-director/blob/main/skills/upgrade-agent-director/SKILL.md) step by step.

## Operator dialog (do BEFORE running install.sh)

`install.sh` has flags that materially change the install. Do NOT pick
them silently. Walk the operator through each choice with
`AskUserQuestion`, echo the resolved flag set back for confirmation,
then execute. Keep it tight — five questions, then a confirm.

### Before the questions: an existing install, and which agents

**Classify layout files first.** Before the installed/new/kept-directory
choice below, config-based store resolution or any maintenance-window advice,
run the file-only classifier in the upgrade skill's
[Choose the upgrade path first](https://github.com/gabemahoney/agent-director/blob/main/skills/upgrade-agent-director/SKILL.md#choose-the-upgrade-path-first).
It checks all layout evidence and canonical entry links, dangling forms included,
without reading a store. If it prints `file-only`, follow that skill's file-only
procedure and finish there. A missing entry, DB or current selection never makes
an evidence-bearing root fresh; preserve a `layout_invalid` refusal.

**Only with no layout evidence:** decide whether this is an exempt upgrade
or a new install. An existing exempt/legacy install is one whose
binary and that install's store both exist:
`~/.config/agent-director/bin/agent-director` and its store (`state.db`
beside `bin/`, or the `[store] db_path` its `config.toml` names), or the old
directory's binary and store ("Upgrading an install from the old directory").
Check with `ls -l ~/.config/agent-director/bin/agent-director ~/.config/agent-director/state.db`.
Then stop and follow the
[upgrade skill](https://github.com/gabemahoney/agent-director/blob/main/skills/upgrade-agent-director/SKILL.md)
instead. It also re-installs a working install: a later change to an answer
below is a flag added at its step 3, such as `--register-mcp`. Anything else
is a new install, including a stray `agent-director` on PATH and a directory
an uninstall kept.

**A directory an uninstall kept.** When `~/.config/agent-director` or the old
directory is there without its binary, the install keeps its store. Establish
the operator-maintained maintenance window in
[Upgrading the native-input journal](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#upgrading-the-native-input-journal)
first. Confirm the actual DB, complete invoking-home/additional input roots
and stopped-writer recovery set. Add `--journal-maintenance-window
--journal-roots-complete --journal-backup <new-absolute-directory>` to the
resolved flags, and repeat `--journal-legacy-root <absolute-input-root>` for
every additional root. These assertions do not stop writers: the operator
must exclude all old callers, hooks, helpers and launches through committed
verification. Run one install at a time. When the old directory is there, do
the "Before you run" steps of "Upgrading an install from the old directory"
with the operator before the first question.

On macOS, confirm the install runs as the agents' user, not as root, and tell
the operator macOS may ask them to grant the terminal access to a folder.

One more check comes first. It is not a question, but it changes what
you ask and what you tell the operator.

**Which agents are on the machine.** agent-director launches Claude Code,
Codex and Cursor agents, and `install.sh` needs at least one of them. Each
counts as present when its launch path names an existing executable
file (`[launch] claude_path`, `codex_path` or `cursor_path` in `config.toml`, all
optional) or its program (`claude`, `codex`, `agent`) is on PATH. Check with
`command -v claude`, `command -v codex` and `command -v agent`, and read
the `[launch]` table if the operator has one. Cursor needs its standalone
`agent` program (https://cursor.com/install); the editor's `cursor` command
does not count. With none present `install.sh` stops
(exit 2) naming all three and how to install one: stop and tell the
operator to install one first. If the operator uses npm's Codex
launcher, tell them to set `codex_path` to the native Codex program (a
file `install.sh` can see as executable), as `docs/install.md`
describes. Then:

- **Claude Code present:** ask every question below.
- **Claude Code absent (Codex and/or Cursor only):** do not ask question 3 (the MCP
  server is Claude Code's), and in question 4 say the
  `~/.claude/settings.json` hooks do not apply; the install skips the
  `settings.json` step and `--register-mcp` and says so. The
  `inject_help_hook` setting in `config.toml` is still merged unless
  `--no-hooks`.
- `install.sh` runs nothing in Codex, registers nothing with Codex and
  writes nothing in any Codex folder. It never runs Cursor or probes its
  version, compatibility or authentication, and never writes a `[launch]` key.
  A configured missing path can still allow PATH discovery for installation;
  launches keep using the configured whole path, without a PATH fallback.

### How to phrase each question

**Assume the operator has never seen this project before.** Don't lead
with the flag name. Each `AskUserQuestion` must include four parts,
in this order:

1. **What this choice means** — one sentence of plain-English context.
   What is `--symlink-dir`? What is MCP? Don't assume.
2. **The options, with the trade-off** — not just "a, b, or c" but
   *why you'd pick each one*. Mark the recommended option.
3. **The default**, clearly labeled, and *why* it's the default given
   what was detected about this machine.
4. **What happens if they get it wrong** — one phrase. Is it
   reversible? Does it break things, or just produce a suboptimal
   setup the next uninstall can fix?

If a question reads like "Binary source (`--binary <path>`): use this,
or point elsewhere?" you have failed. That is a question for someone
who already knows what the script does. Rewrite it.

### How the install writes the binaries

The runtime and operator tool must come from the same build, with matching
version and real commit stamps (exit 3 otherwise). Use `make build` in a git
checkout or stamped release assets, not plain `go build` with commit `unknown`.

A capable exempt install first completes store setup and verification, then
establishes the [versioned layout](https://github.com/gabemahoney/agent-director/blob/main/docs/architecture.md#on-disk-shape).
The permanent runtime entry is `~/.config/agent-director/bin/agent-director`;
the permanent admin entry is
`~/.config/agent-director/admin/agent-director-admin`, through private `admin/`
(mode 0700), never on PATH. Installed immutable versions are retained
indefinitely. The optional PATH link names the permanent runtime entry.

Direct administrator commands require a human's explicit approval for that
individual run. Do not run one independently during installation; the
installer's stamp checks and publication calls belong to the authorized install.

No layout evidence plus an older candidate with `snapshot-store` but without
version commands uses the legacy install and creates no layout; the next
current-release install remains exempt. Over layout evidence that candidate
is exit 3. Claimed but unusable
version-command support is exit 3 on either path. Candidates without
`snapshot-store` are refused before installation (exit 3,
`ErrSnapshotStoreUnsupported`): use a v0.18.0-or-later pair, or that release's
own install.sh, which must support this host. See
[Upgrade policy and flags](https://github.com/gabemahoney/agent-director/blob/main/docs/install.md#upgrade).

The regular-file swap and optional `--keep-prior` `.prior` pair below apply
only to exempt/legacy work before layout establishment. Later publication
retains versions without new `.prior` copies; use
[compatible rollback](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#rolling-back-a-versioned-install).
Going back across an exempt schema conversion instead requires the
[stopped-writer teardown and restore](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#returning-across-the-exempt-conversion).

### The five questions

1. **Where should the binaries come from? (`--from-release` / `--binary <path>` with `--admin-binary <path>`)**

   - *What this is:* agent-director is a Go binary that comes with a
     second one from the same build, the operator tool
     `agent-director-admin`. The install script stages both, then establishes their permanent
     runtime/admin entries (with an optional runtime PATH link); the operator
     tool is never on PATH. We need to know where to
     copy both *from*; they must come from the same build.
   - *Three options:*
     - **(a) Download a pre-built release from GitHub** *(recommended
       for new users)*. The script `curl -L`s both assets for your
       OS/arch (`agent-director-<os>-<arch>` and
       `agent-director-admin-<os>-<arch>`) from
       `https://github.com/gabemahoney/agent-director/releases/latest`.
       No Go toolchain needed. Flag: `--from-release [tag]`. To verify
       the two downloads, pass both `--sha256 <hex>` (the
       `agent-director` asset) and `--admin-sha256 <hex>` (the
       `agent-director-admin` asset), or neither: exactly one is refused
       before anything is downloaded (exit 2, "--sha256 without
       --admin-sha256 would install agent-director-admin unverified;
       refusing to install.", or the mirror), so ask for both hashes or
       none. Only releases 0.11.0 and later ship
       `agent-director-admin`: a tag before 0.11.0 is refused at once
       (exit 3, "release <tag> has no agent-director-admin binary"),
       with no retry. For an exempt install, choose a matching pair with
       `snapshot-store` (v0.18.0 or later); over an established layout,
       use a matching layout-aware pair.
     - **(b) Use binaries already built or downloaded locally.** If
       you've run `make build` in a checkout, point at
       `./bin/agent-director` and `./bin/agent-director-admin` (`make
       build` builds both; install.sh also finds the admin binary
       there on its own). If you downloaded the two release assets
       yourself, point at both. Flags: `--binary <path>
       --admin-binary <path>`. With no flags, the script also finds binaries
       on PATH or at the installed paths; see the lookup table below.
     - **(c) Build from source now, then install.** Run `make build` in
       this checkout to produce fresh `./bin/agent-director` and
       `./bin/agent-director-admin`, then point install.sh at them. No
       install.sh change needed: the orchestrator runs `make build`
       first, then
       `install.sh --binary ./bin/agent-director --admin-binary ./bin/agent-director-admin`.
       Prereq: Go 1.27.3+ on PATH.
   - *Default:* depends on what the orchestrator detects about the
     launch environment. As of b.q3b, install.sh refuses option (b)
     when `./bin/agent-director`'s embedded commit doesn't match
     `git rev-parse HEAD` — so "use the local binary" is only proposed
     when it's provably fresh.
     - **In a checked-out tree, Go available, `./bin/agent-director`
       and `./bin/agent-director-admin` both exist AND
       `./bin/agent-director version` reports a `commit` that
       matches `git rev-parse HEAD`** → propose **(b)** *use the
       local binaries*. They're the artifacts of this exact source
       tree; no rebuild needed. (Read the stamp with
       `./bin/agent-director version` only; install.sh compares the
       admin binary's stamp itself.)
     - **In a checked-out tree with Go available but no fresh local
       binary** (missing, or `commit` doesn't match HEAD) → propose
       **(c)** *build from source*. The orchestrator runs `make build`
       to produce a binary that matches the current tree, then points
       install.sh at it.
     - **In a checked-out tree but no Go (or `make build` would fail)**
       → propose **(a)** *download from release* and SAY SO. Don't try
       to use a possibly-stale `./bin/agent-director`.
     - **Not in a checked-out tree** (install.sh was curled to a tmp
       path, or invoked from an arbitrary directory) → propose **(a)**
       *download from release*.

   **Why the version-check matters:** absent a check, a binary at
   `./bin/agent-director` may have been built off a stale branch or a
   previous session's incomplete edit. Installing it silently
   substitutes "trust what was compiled before" for the operator's
   likely intent of "install the current source". install.sh now reads
   the binary's `version` verb and refuses option (b) unless the
   embedded commit matches HEAD — so the orchestrator can safely
   default to (b) when fresh, and falls through to (c)/(a) when not.
   Separately, for every option, install.sh refuses (exit 3) unless
   `agent-director` and `agent-director-admin` report the same
   `version` stamp (version and commit), with a real commit: mixing
   binaries from two builds, which both open the same store, is never
   installed ("version stamps differ"), and neither is a pair whose
   commit is `unknown` or empty, as a plain `go build` reports ("carry
   no commit stamp, so they cannot be shown to come from the same
   build"). Follow the printed build-and-install command to install both
   stamped binaries from a git checkout, or use `--from-release`.

   - *Reversibility:* picking wrong is cheap. The upgrade skill later
     installs the latest release over it, and `uninstall.sh --purge`
     resets to a clean slate.

   If `--from-release` is selected but the repo has no releases yet,
   the script exits with a clear error. Don't paper over that —
   surface it to the operator and loop back to (b) or (c).

2. **Should the binary go on `PATH` via a symlink? (`--symlink-dir <dir>` or `--no-symlink`)**

   - *What this is:* the binary lives at
     `~/.config/agent-director/bin/agent-director`. For you to type
     `agent-director` from any shell, that directory needs to be on
     `PATH`, **or** we need to drop a symlink somewhere that already
     is. A symlink is a file that points at another file — running it
     runs the target. This question is about `agent-director` only:
     `agent-director-admin` never gets a symlink and is never put on
     PATH, whatever you pick; don't add `~/.config/agent-director/admin/` to
     PATH either. On an upgrade from the old layout, a link the install
     manages is re-pointed to the new binary, and every other link or
     `$PATH` entry that leads into the old `bin` directory is printed
     with its fix.
   - *Options:*
     - **(a) Drop a symlink in `~/.local/bin`** *(recommended if it
       exists and is on PATH)*. This is the standard place for
       per-user binaries on Linux/macOS.
     - **(b) Drop a symlink in some other PATH directory** (e.g.
       `~/bin`, `/usr/local/bin`). Pass the directory.
     - **(c) Skip the symlink entirely (`--no-symlink`)**. You invoke
       agent-director via the full path
       `~/.config/agent-director/bin/agent-director`, or add that bin/
       directory to `PATH` yourself.
   - *Default:* (a) if `~/.local/bin` exists and is already on
     `PATH`. Otherwise ask explicitly — don't silently fall back to
     (c), because the operator probably wants a working command.
   - *Reversibility:* fully reversible. The uninstall script removes
     any symlink it created. If you skip and want one later, follow the
     [upgrade skill](https://github.com/gabemahoney/agent-director/blob/main/skills/upgrade-agent-director/SKILL.md#3-install)
     with the original flags plus `--symlink-dir <dir>`.

3. **Register the MCP server with Claude Code? (`--register-mcp`)**
   *(Claude Code only: skip this question when Claude Code is not
   installed. Codex and Cursor get no registration from the install.)*

   - *What this is:* MCP (Model Context Protocol) is how Claude Code
     learns about external tool servers and exposes their operations
     as first-class typed tools. Registering agent-director as an
     MCP server makes its verbs (`spawn`, `send-keys`, `read-pane`,
     etc.) appear in any Claude session's tool list as
     `mcp__agent-director__spawn` and friends — typed inputs,
     structured outputs, schema-validated, no shell-escaping
     headaches. *This does NOT affect whether Claudes can drive
     agent-director* — they can call the CLI via their `Bash` tool
     either way. It only changes whether agent-director's API is
     exposed as a typed tool surface or has to be shelled out to.
   - *Options:*
     - **(a) Register now (`--register-mcp`).** The script runs
       `claude mcp add agent-director -- <path> serve --stdio`
       (the `--` is required), through the one Claude Code program
       every Claude Code command in the install uses: `[launch]
       claude_path` in `config.toml` when it names an executable file,
       else `claude` from PATH. If a registration for this install's
       binary is already there it says so and adds nothing. On an
       upgrade from the old layout, a registration the install finds
       (it runs `claude mcp get agent-director` from the directory it
       runs in) that names the old directory's binary is removed and
       added again for the new binary, in the same scope; without
       `--register-mcp` the install prints the commands instead. If the
       add fails (for example, the name is already registered for
       another command, which Claude Code refuses), every other
       install step is still done and install.sh exits 6, showing the
       command, its exit status, its stderr and the command to run by
       hand. agent-director's verbs become typed MCP tools in every
       Claude session. Pick this for orchestrator setups, or any
       workflow where you want Claudes to discover agent-director's
       API automatically.
     - **(b) Skip.** agent-director stays a CLI: a Claude can still
       call it via `Bash` (e.g. `agent-director spawn ...`), and
       humans use it from the shell. Claude launches must state `delivery`
       as `busy_send` or `typed` on the call or in their Template; other
       agents leave it out. Pick this if you don't want it
       cluttering every session's MCP tool list, or you'll only call
       it from scripts/cron.
   - *Default:* (b) — OFF. MCP registration is the right call for
     orchestrator setups, but off-by-default keeps the tool list
     lean for operators who don't need it. Easy to flip on later.
   - *Reversibility:* fully reversible. To add it later, follow the
     [upgrade skill](https://github.com/gabemahoney/agent-director/blob/main/skills/upgrade-agent-director/SKILL.md#3-install)
     with the original flags plus `--register-mcp`, or by hand:
     `claude mcp add agent-director -- ~/.config/agent-director/bin/agent-director serve --stdio`.
     To remove: `claude mcp remove agent-director -s <scope>` or
     `uninstall.sh --mcp-also`.

4. **Inject persistent help hooks into `~/.claude/settings.json`? (`--no-hooks`)**
   *(`--no-hooks` skips both the help hooks in `settings.json` and the
   `inject_help_hook = true` merge into `config.toml`. Without Claude
   Code on the machine the `settings.json` hooks do not apply; the
   install skips them with a message, and only the `config.toml`
   setting is still merged unless `--no-hooks`.)*

   - *What this is:* agent-director ships a `help` verb that prints
     its entire manifest (every verb, every error code) as JSON. The
     install adds two hook entries to `~/.claude/settings.json` that
     fire `agent-director help` at two moments:
       - **SessionStart** — when any Claude Code session starts under
         your user, the manifest is piped into the new session's
         context, so the model knows the verb surface from turn 1.
       - **SessionEnd with matcher=compact** — fires just before
         `/compact` truncates context, so the post-compact Claude
         still knows what verbs exist.
     Without these hooks, every Claude that wants to drive
     agent-director has to be hand-told what verbs exist — either by
     pasting `agent-director help` into a prompt, or by relying on
     the operator-Claude to introduce the API surface.
   - *Options:*
     - **(a) Inject the hooks** *(recommended for almost all
       installs)*. The merge is additive — existing user hooks at
       those events are preserved, and re-running the install is
       idempotent. The install keeps no copy of `~/.claude/settings.json`,
       whose `env` can hold tokens. On an upgrade from the old layout it
       also removes the entries whose hook names the old directory's
       binary, which that upgrade replaced, before it adds the new ones.
     - **(b) Skip the hook injection (`--no-hooks`)**. Pick this if
       you want to manage how Claudes learn about agent-director
       yourself (e.g. via per-project CLAUDE.md, hand-paste, or some
       other mechanism). With this flag, settings.json is left
       byte-identical to its pre-install state. On
       an upgrade from the old layout, the entries that still name the
       old directory's binary are printed with the fix and left in
       place: they point at a binary that is kept only until the
       operator deletes the old directory. `--no-hooks` does not skip
       the migration of `config.toml` and the templates to the agent
       names (see "What this skill does"); that runs on an upgrade
       either way.
   - *Default:* (a) — inject. This is the single biggest reason
     install.sh exists over a bare binary copy. Defaulting to skip
     would make the install almost useless for the orchestrator use
     case.
   - *Reversibility:* fully reversible. `uninstall.sh` removes the
     two entries (preserving any other user hooks at those events;
     the entries of an install from before the move too).
     To inject them later, follow the
     [upgrade skill](https://github.com/gabemahoney/agent-director/blob/main/skills/upgrade-agent-director/SKILL.md#3-install)
     with the original flags less `--no-hooks`.

5. **Schedule recovery every 2 minutes and expire daily at 03:17? (`--schedule`)**

   - *What this is:* `agent-director sweep` checks all agents once,
     recovering missed state changes and refreshing observations without
     a read. On supporting versions, `status`, `get`, `get-many` and
     `list` run the same checks for returned agents. Absent or failed
     checks can leave facts old until later evidence arrives.
     `agent-director expire` separately deletes eligible finished rows
     past their retention. The skill ships ready-made schedule files in
     `schedule/` beside this SKILL.md (a cron file, and a systemd user
     `.service` and `.timer` for each sweep); `--schedule` installs them
     for the user running the script. The operator chooses the cadence:
     accept the defaults in this question or choose no and arrange a
     custom schedule using
     [Maintenance](https://github.com/gabemahoney/agent-director/blob/main/docs/maintenance.md#scheduling-the-sweeps).
   - *Who must run it:* the sweeps must run as the agents' user, in the
     agents' tmux environment, against the agents' `~/.config/agent-director`.
     Run as another user, as root or against another tmux server, a
     sweep can wrongly mark live rows missing or delete rows whose agent
     still runs (`docs/architecture.md` "Same environment" and "Cron user
     invariant"). `install.sh --schedule` schedules for the user running
     it and refuses a `HOME` that user does not own, so run the install
     as the agents' user. Ask whether the agents run as the user doing
     the install, and when they do not, answer no and tell the operator
     to schedule as the agents' user (`bash install.sh --schedule`
     run as that user, or by hand from `schedule/`).
   - *Options:*
     - **(a) Yes: install the schedule (`--schedule`).** Uses cron when
       `crontab` works on the machine and a cron daemon is running (three
       crontab lines: a header comment and one job per sweep, each tagged
       `# agent-director-schedule`), else a systemd user timer and
       service per sweep, enabled, when the user's systemd manager
       works, else installs nothing and says why. With `crontab` working
       but no cron daemon and no systemd, the lines go in anyway (they
       run once a cron daemon starts), with a note on stderr and the
       warning below. Re-running installs or repairs missing or changed
       managed entries without duplicating them; already-correct entries stay
       unchanged. The flag selects the template cadence, replacing any
       customized cadence in those entries.
     - **(b) No: leave it (no flag).** Existing commands, cadence and
       timer enablement stay unchanged. If it does not recognize a schedule,
       the install warns on stderr and names the exact crontab lines
       for this install's binary, the shipped files and the full command (this
       install's own arguments plus `--schedule`) to schedule later. Pick this
       when the schedule is managed another way (launchd, your own cron line or unit, a config-management
       tool): the install's check sees only the entries `--schedule`
       adds, so it warns anyway; ignore it.
   - *Default:* (a) when the agents run as the user doing the install
     and the operator wants the default cadence with no existing schedule.
     (b) when a schedule already exists, the agents run as another user,
     or the operator wants a custom cadence or schedules another way.
     The flag is OFF in `install.sh` itself; pass it only when the operator
     opts in.
   - *Reversibility:* fully reversible. `uninstall.sh` removes exactly
     the entries `--schedule` added (the tagged crontab lines, or the
     systemd units and their enable links) and does nothing when none are
     there. To add the schedule later, follow the
     [upgrade skill](https://github.com/gabemahoney/agent-director/blob/main/skills/upgrade-agent-director/SKILL.md#3-install)
     with the original flags plus `--schedule`.
   - *Curl-pipe first install:* a run piped from `curl` has no
     `schedule/` files beside it, so it fetches the same five files from
     the repository (`raw.githubusercontent.com`, at the release tag with
     `--from-release`, else at the binaries' full commit stamp) and keeps
     them in `~/.config/agent-director/schedule/`; `--schedule` and the
     warning use that copy. A release tag older than the `schedule/`
     directory (a 404; for example `--from-release` on an older tag, or
     the latest release before it shipped) is retried once at `main`, and
     the `schedule:` fetch line says so. When the fetch fails (no network, no
     reliable ref, or `main` answers no better), `--schedule`
     installs nothing and says why, the warning points at the files on
     `main`, and the rest of the install and its exit status are
     unaffected.

6. **Confirm and execute**
   - Display the assembled `bash install.sh <resolved flags>` command
     line back to the operator (with `--schedule` when they said yes to
     question 5).
   - Ask "ready to run?" with `AskUserQuestion`. Only on an explicit
     "yes" execute the script. A "no" or any modification answer means
     loop back to the relevant question, not silently re-pick.
   - After the run, tell the operator where `agent-director-admin` was
     installed (install.sh's `admin   :` line, just before
     `install.sh: done`) and that it is not on PATH. Do not run it.
     After a move, also tell them the kept directory's name (the
     `kept    :` line) and to delete it once the upgrade is confirmed.
   - If the output has the `  settings: copies of settings.json that
     earlier releases kept ...` line (see step 6 of "What this skill
     does"), tell the operator the files it names may hold their tokens
     and to check and delete them. Neither open nor delete them yourself.
   - Read the `schedule:` lines (before `admin   :`; none when the step
     only warns, except the line saying a piped run fetched the schedule
     files) to the operator, and show them any
     `install.sh: WARNING: could not find active --schedule entries for both ...` block on stderr, which
     comes after `install.sh: done` (on exit 6, just before the final
     `installed, but the MCP registration failed` line) and is not an
     error: the exit status is unchanged. When it appears, either the
     operator said no to question 5 or `--schedule` installed nothing
     (the warning's `--schedule was asked for and installed nothing:`
     line names why). Do not run the crontab lines yourself as a
     different user than the agents'.
   - If install.sh exits non-zero, see "When install.sh fails" below.
     On exit 5, act on its last stderr line,
     `install.sh: err_name=<Name>`, never on the text above it.

Do NOT skip this dialog because flags "look obvious from context".
The operator may want a non-default path or MCP off. Inferring intent is the
failure mode this section exists to prevent.

## What this skill does

This skill runs `install.sh` from the same directory. The detailed store,
regular-file swap, sentinel, `.prior` and legacy restore steps below apply only
to the **exempt/legacy path**. Evidence-bearing roots instead follow the
[upgrade skill's file-only procedure](https://github.com/gabemahoney/agent-director/blob/main/skills/upgrade-agent-director/SKILL.md#file-only-upgrade):
no store probes, migration or stop/restart. Later flags and unchanged-reference
summaries are owned by [install policy](https://github.com/gabemahoney/agent-director/blob/main/docs/install.md#install-from-a-release).

The exempt script:

1. **Pre-flights.** First of all, before it reads or writes anything,
   it refuses (exit `2`) a `HOME` that is unset, empty or not an
   absolute path (`install.sh: HOME is unset, empty or not an absolute
   path`): every path the install uses is built from `HOME`, and an
   empty one would put the install root at `/.config/agent-director`.
   Run it with `HOME` set to the user's home directory. `uninstall.sh`
   refuses the same way. Next, while parsing flags, it refuses (exit `2`)
   an unknown flag; `--from-release` with `--binary` or
   `--admin-binary`; `--sha256` or `--admin-sha256` without
   `--from-release` ("only applies with --from-release") or not 64
   lowercase hex characters; and exactly one of `--sha256` and
   `--admin-sha256` ("would install <the other binary> unverified;
   refusing to install"). Then it runs the
   checks grouped below. With an existing DB, source-binary checks 5–10
   complete before the first preflight database query; without one, they run
   after the other preflight checks. A failure aborts with a clear message
   and exit code `2`, or `3`, `4` or `5` where noted:

   1. **Whitespace-in-install-path** — `$HOME` must not contain
      whitespace (SRD §4.3; tmux's direct-argv invocation requires
      shell-safe paths).
   2. **Required tools on PATH.** Check the complete selected-mode inventory
      in [install requirements](https://github.com/gabemahoney/agent-director/blob/main/docs/install.md#requirements).
      Before any external command, download or installation change, the script
      checks them all with `command -v`. Missing commands produce one report
      with package hints and exit 2. Optional probes and fallbacks stay optional.
      (Claude Code, Codex and Cursor are not on this list: at least one must be present,
      checked with item 4 below.) The `file(1)`
      tool is mandatory because step 7 below relies on it to probe
      `--binary` artifacts (never silent-skip per SR-2.2);
      install via `apt install file` / `brew install file-formula`
      / `dnf install file`. `sqlite3` reads the actual `user_version`,
      including committed WAL state, from the private preflight snapshot and
      during later authorized store operations and post-open verification; see
      [the six-step flow](#the-six-steps-installsh-performs). It honors the
      configured busy timeout and ignores `~/.sqliterc`. Install it via
      `apt install sqlite3` / `brew install sqlite` / `dnf install sqlite`.
   3. **OS/CPU gate (SR-2.1).** `uname -s` / `uname -m` must report
      `Linux/x86_64`, `Linux/aarch64` or `Darwin/arm64`; every other
      combination is refused. macOS 13 or later is required on arm64.
   4. **Store database (`[store] db_path` and `busy_timeout_ms`), the
      launch paths, and the agents** —
      reads `[store] db_path` from AD's `config.toml`
      (`~/.config/agent-director/config.toml`; while the move of the old
      directory is due, the old directory's copy, which is the one to
      fix) to find the database agent-director opens, the one the
      schema-migration flow (below) reads, authorizes and verifies. When
      `db_path` moves the store, the `pre-flight OK` block gains a line
      `store   : <path> ([store] db_path in <config>)`; with the default
      store the output is unchanged. A config file whose `db_path` the
      script cannot read stops the install here (exit `5`,
      `ErrConfigMalformed`), before anything is installed or changed.
      See "Which database install.sh checks" below for the accepted form
      and the refusal. In the same read it takes `[launch] claude_path`,
      `codex_path` and `cursor_path`, each optional, each an absolute path or one
      starting with `~/`; a `[launch]` line it cannot read stops the
      install here too (exit `5`, `ErrConfigMalformed`; see "A refused
      config file" below). It then looks for the three agents: each is
      present when its launch path names an existing executable file or
      its program is on PATH, and the `pre-flight OK` block prints a
      `claude  :`, `codex   :` and `cursor  :` line for them. The `claude  :` line
      gives the `--version` line and the program's path
      (`(program: <path>)`). The `codex   :` line gives the program's
      path and says the version was not checked: Codex is never run,
      because its `--version` writes files in the Codex folder. An agent
      that is not found prints `not installed (<reason>)`, the reason
      being that its program is not on PATH and its `[launch]` path is
      not set, or that the `[launch]` path names no executable file. A
      `[launch]` path that names no executable file while the program is
      on PATH prints a line saying so, then the line for the program
      found on PATH.
      Cursor's line gives the standalone `agent` path and explicitly reports
      presence only: it runs no Cursor command and checks no version or
      compatibility. PATH discovery never changes configured launch paths.
      With none present the install stops (exit `2`) naming all three and
      how to install one, after every other pre-flight check below,
      so a config file refused for its form (exit `5`) is reported first.
      It then reads `[store] busy_timeout_ms`, how long
      agent-director waits for a locked store, so that its own reads of
      that database wait as long. A `busy_timeout_ms` line the script
      cannot read stops the install here too (exit `5`,
      `ErrConfigMalformed`), before anything is installed or changed;
      see "How long install.sh waits for a locked state.db" below. With
      hooks on (no `--no-hooks`), a config that sets `defaults` as a key
      before any header (`defaults = { ... }`) stops the install here
      too (exit `5`, `ErrConfigMalformed`), before anything is installed
      or changed, because step 6's config merge cannot extend it; see
      step 6 below. Also with hooks on, a symlinked
      `~/.claude/settings.json` or `config.toml` that step 6's merges
      cannot write through stops the install here, before anything is
      installed or changed: `settings.json` with exit `4`, `config.toml`
      with exit `5` (`ErrConfigMalformed`); see step 6 below. With Claude
      Code absent, `settings.json` is not read, checked or written.
   5. **`--from-release` resolution** (if applicable) — downloads
      both matching assets for `$(uname -s)`/`$(uname -m)` from GitHub
      Releases (`agent-director-<os>-<arch>` and
      `agent-director-admin-<os>-<arch>`); `--sha256` verifies the first
      and `--admin-sha256` the second (both or neither, as above), and a
      mismatch aborts with exit 3, installing nothing. A release before
      0.11.0 has no `agent-director-admin` asset and is refused at once
      (exit 3), with no CDN retry. For an exempt install, choose a matching
      pair with `snapshot-store` (v0.18.0 or later); over an established
      layout, use a matching layout-aware pair.
   6. **`--binary` / `--admin-binary` path/executability resolution** —
      settles `BINARY_SRC` and `ADMIN_SRC`, one source per binary, as
      "Where install.sh looks for each binary" below describes, and
      verifies each is an executable regular file. Pre-flight prints
      the two it settled as `  source  : <path>` and
      `  admin source: <path>`. These lines and every pre-flight
      message name the in-repo build as `<checkout>/bin/<binary>`,
      where `<checkout>` is the checkout's real path (symlinks
      resolved), with no `../..`. A source not found is
      refused with exit 3, naming every path tried and the flags to
      pass:
      - agent-director not found: "install.sh: no source binary
        found.", `Tried:` the checkout's `bin/agent-director`,
        `command -v agent-director` and the installed
        `~/.config/agent-director/bin/agent-director`, and "Pass --binary
        <path> to override."
      - agent-director-admin not found, with agent-director given as
        `--binary`, found in the checkout or at its installed path:
        "install.sh: no agent-director-admin source binary found.", `Tried:` the
        checkout's `bin/agent-director-admin` and
        `~/.config/agent-director/admin/agent-director-admin`, and "Pass
        --admin-binary <path> to override."
      - neither found: one combined refusal, "install.sh: no source
        binaries found: ...", that names every place it looked and
        ends "Pass --binary <path> --admin-binary <path> (both from the
        same build) to override." An `agent-director` found only on
        PATH counts as not found here, since nothing is there to pair
        with it; the refusal says "Found on PATH, not used: <path> (no
        agent-director-admin to pair with it)".

      **Where install.sh looks for each binary.** With
      `--from-release`, both come from the downloaded release assets.
      Otherwise each comes from the first of these it finds:

      | Binary | 1st | 2nd | 3rd | 4th |
      |---|---|---|---|---|
      | `agent-director` | `--binary <path>` | `bin/agent-director` of the checkout the script sits in | `command -v agent-director` | the installed `~/.config/agent-director/bin/agent-director` |
      | `agent-director-admin` | `--admin-binary <path>` | `bin/agent-director-admin` of that checkout | the installed `~/.config/agent-director/admin/agent-director-admin` | — |

      `agent-director-admin` is never looked up on PATH, where it is
      never installed. So a re-run of the installed skill, outside any
      checkout, with no flags, reinstalls the `agent-director` on PATH
      or at its installed path with the installed `agent-director-admin`.
      `--binary <path>` alone pairs that binary with the installed admin.
      Step 9 refuses any pair (exit 3) when their stamps differ.
   7. **Architecture probe (SR-2.2)**, for `--binary` and
      `--admin-binary` alike. Runs `file(1)` against `BINARY_SRC` and
      `ADMIN_SRC` and pattern-matches against the host pair captured by
      the OS/CPU gate above:
      - `Linux/x86_64`: file output must contain `ELF 64-bit LSB`
        AND (`x86-64` OR `x86_64`).
      - `Linux/aarch64`: file output must contain `ELF 64-bit LSB`
        AND `aarch64`.
      - `Darwin/arm64`: file output must contain `Mach-O` AND
        (`arm64` OR `arm64e`).

      Mismatch (e.g. operator passes a darwin-arm64 artifact on
      Linux/x86_64) aborts with exit `2` and a message naming the
      flag, the binary, the detected architecture excerpt, and the
      host pair.
      The probe is independent of the OS/CPU gate above: even on a
      supported host, a wrong-arch binary is refused here.
   8. **Source-tree version check** — when the binary came from a
      local source (`--binary` or the in-repo build) AND the tree
      install.sh takes `bin/` from (two levels above the script,
      symlinks resolved) is a git checkout of agent-director's
      source, the binary's embedded commit must match that
      checkout's `HEAD`. Otherwise install.sh exits 3 ("install.sh:
      source-tree version check failed."), naming `HEAD` and the
      checkout's real path, and advises `make -C <checkout> build`
      (the checkout named, so it works from any directory) or
      `--from-release`. That tree counts only with a `.git` of its
      own that git can open (a directory in a clone, a file in a
      linked worktree) and a `cmd/agent-director`; an empty or
      half-copied `.git` skips the check. So a worktree nested
      inside another checkout is held to its own `HEAD`, and a
      symlinked skill directory to the `HEAD` of the checkout it
      points into. A repo that only encloses the script is never
      used: the installed skill inside a dotfiles `~` or
      `~/.claude`, or a copy outside any checkout, is not checked.
      Catches the "operator forgot to `make build` after pulling new
      code" footgun.
   9. **Version-stamp pairing** — `agent-director version` and
      `agent-director-admin version` must report the same version and
      commit; otherwise (or when one stamp cannot be read) the install
      is refused with exit 3 ("version stamps differ"). Equal stamps
      whose commit is `unknown` or empty (a plain `go build`), or two
      unreadable stamps, are refused with exit 3 too ("carry no commit
      stamp, so they cannot be shown to come from the same build").
      Both refusals advise `make -C <checkout> build` (in a git
      checkout it stamps both binaries with the checkout's commit) or
      `--from-release`. The advice names the tree install.sh sits in
      when that is a git checkout of agent-director's source with a
      Makefile; otherwise it names no tree, only the placeholder
      `<path-to-agent-director-checkout>` and appends that checkout's
      install.sh to install the rebuilt pair from its `bin/`, without the
      refused `--binary` or `--admin-binary` arguments. Both binaries open
      the same store, so they must come from one build.
   10. **Directory capability check (SR-11.7)** — each binary's `version`
      result must report `config_dir` `~/.config/agent-director`, the
      directory this release keeps AD's files in. A binary whose
      `version` lacks it, or names another directory, is from an earlier
      release and is refused with exit 3 ("a binary to install is from
      an earlier release"), naming both binaries and their `config_dir`.
      The check runs `version`, which opens no store. The fix is to
      install this release's binaries: follow the printed build-and-install
      command (including the checkout's install.sh when no checkout is known),
      or use `--from-release`. This directory check is distinct from version-command
      capability: an older candidate with `snapshot-store` may still install
      without layout evidence, as described above. The DB-free capability check
      refuses candidates without `snapshot-store` before any install or store
      read (exit 3, `ErrSnapshotStoreUnsupported`). Never overwrite a versioned
      layout with an older installer.

   **Also in pre-flight: the directory layout, the migration's checks and
   the live-agent check.** Establish the layout and paths first. Before any
   database query below, complete source-binary checks 5–10 and use the
   candidate administrator's private snapshot, as described in
   [the six-step flow](#the-six-steps-installsh-performs). These checks all
   precede installation or moves:

   - *The layout.* The old directory is present when anything is at
     that path (a dangling link included), except a link that points to
     `~/.config/agent-director`, which counts as no old directory. The
     move is due when the old directory is present and the new one is
     absent, or holds the marker `.move-incomplete` that a failed move
     left. While the move is due the reads above and below resolve in
     the old directory. A layout the install will not move stops it
     (exit `5`, `ErrMoveConflict`): the message names the one cause and
     its remedy; see the exit 5 table and "Upgrading an install from the
     old directory" below.
   - *The agent-rename gate.* The migration of `config.toml` and the
     templates (see step 5, "Before the six steps") is due only when a
     store exists at the path pre-flight resolved and its
     `user_version` is below the version of the rename's store hop (9).
     A store whose version cannot be read stops the install here (exit
     `5`, `ErrVersionUnreadable`), with nothing changed; while the move is
     due that read is left to the live-agent check below, which reads the
     same store first.
   - *The migration's checks.* When the migration is due, `config.toml`
     and every template are checked (with or without `--no-hooks`); a
     file it refuses stops the install (exit `5`, `ErrConfigMalformed`
     for `config.toml`, `ErrTemplateMalformed` for a template), and so
     does one it will change that is a symlink it cannot write through.
     See "A refused config file" below.
   - *The live-agent check.* While the move is due, a row in a live
     state in the old store, a process running the old binary, or live
     rows that cannot be read stop the install (exit `5`,
     `ErrAgentsLive`). It also finds the links and `$PATH` entries that
     lead into the old `bin` directory, for the move's report.
     With no move due, a crossing upgrade refuses live or unreadable rows
     with `ErrJournalMigrationRefused`; an exempt schema v16–v20 upgrade
     uses `ErrUpgradeRefused`. Both give `details.refusal.reason`
     `agents_live` or `agent_rows_unreadable` before any store open,
     changing nothing. File-only upgrades do not inspect rows.

2. **Moves the old directory when one is due, then creates
   `~/.config/agent-director/`** (mode 0700) if missing, plus
   `~/.config/agent-director/bin/` for the binary and
   `~/.config/agent-director/admin/` (mode 0700) for the operator tool.
   Only an upgrade from a release that kept its files in the old
   directory has a move; every other install goes straight to the
   directory. When it is due, this happens after every pre-flight check,
   both binary sources and all the checks on them (item 10 included),
   and before the binary swap, the config and template migration and the
   store steps:
   - The two binary sources are copied to temp files outside both
     directories (a source may sit in the old one, where `command -v
     agent-director` can lead), and the copies are installed. The
     live-agent check runs again. `move    : <old> -> <new>` is printed.
   - Everything in the old directory except `bin/`, `admin/` and the
     store is copied into the new one, each file written with the
     original's mode and checked byte for byte. A store inside the old
     directory is copied with SQLite's backup, from the original opened
     read-only; the copy must report the same `user_version` and
     schema hash. A fifo, a socket or a device fails the move, named.
     A marker file `.move-incomplete` sits in the new directory until
     the rename.
   - In the new `config.toml`, a `[store] db_path` or `[log]
     error_log_path` that names a place inside the old directory is
     rewritten to the same place in the new one. A value that is inside
     the old directory as written but reaches outside it through a link
     inside it is rewritten to the absolute path it reaches today,
     whether it was relative, absolute or `~/`; a relative value that
     points outside is rewritten absolute. No line reports a rewritten
     key: only the `move    :`, `moved   :` and `kept    :` lines are
     printed. A store that is itself a link is refused, not moved
     (`ErrMoveConflict`).
   - The old directory is renamed to
     `~/.agent-director.pre-move-<YYYYmmdd-HHMMSS>` (the original,
     old binaries included), the marker is removed, and
     `moved   :` and `kept    :` lines are printed. The kept
     directory is for the operator to delete once the upgrade is
     confirmed; nothing in it is touched.
   - A failure before the rename, an interrupt included, removes the
     partial new directory and ends the install with exit 5
     (`ErrMoveFailed`); the old directory is untouched. A signal that
     arrives after the rename removes nothing, says the move
     finished and also ends with exit 5; the re-run continues from the
     new directory with no move due.
   - `--keep-prior` makes no snapshot on this install, and a `prior   :`
     line says so.
   - After the move, the lines of `config.toml` and the templates
     that still name the old directory (a `[launch]` value, an
     `extra_env` value, `cwd`) are printed as `references:` with their
     fix, left as written (after the migration below, so their line
     numbers are those of the files as the install leaves them).
   - The remaining steps work in the new directory.

3. **Copies the binary** to `~/.config/agent-director/bin/agent-director`
   (mode 0755). The source is determined by:
   - `--from-release [tag]` if supplied — the script downloads the
     asset for this host's OS/arch from GitHub Releases (resolving
     the latest tag via `gh` or `curl + jq` if none was given), OR
   - `--binary <path>` if supplied, OR
   - `$(dirname $0)/../../bin/agent-director` (the in-repo build) if
     this skill was invoked from a checked-out tree, OR
   - `agent-director` resolved via `command -v`, OR
   - the installed `~/.config/agent-director/bin/agent-director`.

   With `--from-release`, `--sha256 <hex>` and `--admin-sha256 <hex>`
   (both or neither) verify the two downloaded assets against their
   expected hashes before install.

   It then copies `agent-director-admin` to
   `~/.config/agent-director/admin/agent-director-admin` (mode 0755) the same
   way, from the source step 6 of the pre-flights settled. It is never
   put on PATH.

   Both new binaries are staged first: each is written to a sibling
   temp file (`agent-director.tmp.$$`, `agent-director-admin.tmp.$$`)
   with its mode, and only once both are staged is each `mv`'d over
   its canonical path, back to back. A failure while staging leaves
   both old binaries in place. `mv` within one filesystem is atomic at
   the inode level — concurrent readers see either the old binary or
   the new, never half; a running process holds the old inode, so an
   in-flight exec is unaffected by the swap. With `--keep-prior` both
   prior binaries are snapshotted (`agent-director.prior`,
   `agent-director-admin.prior`) before either new binary is staged,
   for binary-only rollback of the pair only when the schema is unchanged.
   A schema-changing rollback must first follow "Going back to the previous
   release", restoring the backed-up DB and companions before a binary swap.
   The decision covers the pair:
   a re-install of the same pair (agent-director byte-identical to its
   new binary, and agent-director-admin byte-identical too or not
   installed) snapshots neither and keeps the `.prior` files, and any
   other install snapshots both. On an upgrade from a release before
   0.11.0, which installed no admin binary, a stale admin `.prior` is
   removed instead.

4. **Rejects whitespace in the install path.** Per SRD §4.3 tmux's
   direct-argv invocation does not tolerate spaces in the binary
   path; the script aborts up front rather than failing mysteriously
   later.

5. **Migrates and opens the database — the six-step schema flow
   (SR-1.7).** An older-than-binary `state.db` opens ONLY when an
   administrator has authorized exactly that schema transition; the
   install runs on the end-user's machine as an admin action, so it
   is the legitimate authorizer. See the **"Schema migration: the
   six-step sentinel flow"** section below for the full detail.
   `state.db` here is the database agent-director opens:
   `~/.config/agent-director/state.db`, or wherever `[store] db_path` puts it
   (item 4 of the pre-flights); the install's messages call it
   `state.db` for the default store and name it by its path otherwise.

   **Before the six steps: the migration of `config.toml` and the
   templates to the agent names (SR-11.2).** This release renames the
   `[defaults]` key for the question tool in `config.toml`, renames the
   arguments key of a template, and gives each template an agent. The
   migration is due only on an install that crosses the rename: a store
   exists at the path pre-flight resolved and its `user_version` is below
   the version of the rename's store hop (9). With no store, or a store
   at or above that version, neither file kind is read or changed, so a
   template made after the upgrade survives every later install byte
   for byte. It runs with or without `--no-hooks`. Pre-flight has
   already checked every file (see "Also in pre-flight" above), and the
   apply runs here: after the move and the binary swap, and before step
   2's read and every other step that opens the store. For each file the
   migration changes (`config.toml` in AD's directory, each
   `templates/*.toml`):
   - the old key name is renamed in place, and a template with no
     `agent` gets the line `agent = "claude"` before its first table
     header (or at the end of the file when it has none); only the lines
     before a template's first table header are read;
   - the file is first copied beside itself, with its mode, as
     `<file>.pre-agent-rename.<YYYYmmdd-HHMMSS>`, and then replaced
     whole, keeping its mode; a symlink is written through and kept;
   - `  migrate : <file> migrated for the agent rename (copy: <backup>); this copy may hold tokens and can be deleted once the upgrade is confirmed.`
     is printed, or `  migrate : config.toml and the templates need no
     agent-rename change` when none changed. A file that needs no change
     gets no write and no copy, so a re-run changes nothing already
     migrated. Paths in migration output are shell-quoted.

   After this block, every install that gets here names all existing
   `config.toml.pre-agent-rename.<YYYYmmdd-HHMMSS>` and
   `templates/*.pre-agent-rename.<YYYYmmdd-HHMMSS>` copies, including earlier
   runs', on one stdout line starting
   `  copies  : agent-rename copies may hold tokens and can be deleted once the upgrade is confirmed:`.
   Each path is shell-quoted, ready to paste after `rm --`; no contents are
   read and no copy is deleted. Tell the operator to keep them for recovery
   until the upgrade is confirmed. With no copies, the line is absent.

   A write that fails (a full disk, a permission changed since
   pre-flight, a failed copy) stops the install with **exit 1** and no
   `err_name` line. It happens after the new binaries are installed and
   before the store is opened: the file is as it was, every copy the
   install made is kept, and when the install moved the directory first
   the message also prints the `references:` lines a re-run would not.
   The message gives two ways on: fix the cause (free space, restore
   the permission, fix the link) and run this release's install.sh
   again from a shell agent-director did not start (it completes the
   migration, changes nothing already migrated, then migrates the
   store), or take the way back ("Going back to the previous release"
   below). A file the migration refuses at this point although
   pre-flight accepted it (it changed in between) stops the install
   with **exit 5** and the same two ways on, named
   `ErrConfigMalformed` or `ErrTemplateMalformed` as in pre-flight.

   The store upgrade follows [the six-step flow](#the-six-steps-installsh-performs)
   below. Keep the maintenance boundary through committed verification;
   concurrent hooks cannot cross the native-input cutover.

   After store setup and verification settle, a capable candidate admin
   establishes or recovers the permanent entries and retained-version layout.
   An `ErrVersionInstallRefused` here leaves the schema result settled; it is
   not a failed store open. Keep the original exempt context and follow
   [publication-failure continuation](https://github.com/gabemahoney/agent-director/blob/main/skills/upgrade-agent-director/SKILL.md#publication-failure-after-an-exempt-install).

6. **Injects persistent hooks** into `~/.claude/settings.json`
   (unless `--no-hooks` was passed):
   - `SessionStart` → `agent-director help`
   - `SessionEnd` with matcher `reason=compact` → `agent-director help`

   These re-inject the verb list into a new conversation so the
   model knows the supervision API surface after a `/compact` or
   fresh session. Mirrors how `bees sting` keeps its skill list
   alive across compacts.

   The command uses the absolute installed binary path, followed by
   ` help`. Paths containing only `[A-Za-z0-9_@%+=:,./-]` stay bare;
   otherwise the path is POSIX single-quoted, with each `'` escaped as
   `'\''`. Plain-path command text stays unchanged.

   On an upgrade that moved the old directory, this step also removes
   the help-hook entries that name the old directory's binary in raw or
   quoted form, so the file ends with the new entries only. With
   `--no-hooks` the file is left as it is, and the install prints the
   old entries and the fix.

   The merge preserves existing user hooks and is idempotent. For paths
   needing quoting, it upgrades raw commands and coalesces raw and quoted
   matches into one help hook per event (`SessionEnd` matcher `compact`
   only), retaining its options. An entry counts as already there only
   where Claude Code runs it: in the event's list, with the hook in the
   entry's own `hooks` list. An entry whose `hooks` is an object does
   not count, so the install adds a proper entry beside it (b.zbg). No copy of
   `settings.json` is kept, as its `env` can hold tokens (b.f3n): a file
   the merge cannot use is refused before any write (below), and the
   write is atomic, so a failed one leaves the file as it was. The
   replacement temp is removed on failure or INT/TERM/HUP (b.o4v).

   An empty `settings.json`, or one holding only whitespace (a file
   made with `touch`, say), is merged as `{}` and gets both hooks
   (b.zbg).

   A `settings.json` the merge cannot use stops the install with
   **exit 4** and is left as it was:
   - not valid JSON: `install.sh: ~/.claude/settings.json is not valid JSON`;
   - more than one JSON document (`{} {}`, say), each valid JSON on
     its own (b.zbg). `N` is how many:

         install.sh: cannot merge the hooks into ~/.claude/settings.json: it holds N JSON documents
           Each is valid JSON, but the file must hold one JSON object, the shape
           Claude Code reads. Fix it, then re-run this install.

     To fix it, rewrite the file as one JSON object holding the keys
     to keep from each document (ask the operator which);
   - valid JSON of another shape: not an object (an array, say), a
     `hooks` that is not an object, or a `SessionStart` or `SessionEnd`
     under it that is not a list. jq's error comes first, then:

         install.sh: cannot merge the hooks into ~/.claude/settings.json (jq's error is above)
           It is valid JSON, but not an object whose hooks hold event lists, the
           shape Claude Code reads. Fix it, then re-run this install.

     A file also wrong in the next way gets this message;
   - an entry in an event list, or a hook in an entry's `hooks` list,
     that is neither an object nor `null`
     (`{"hooks":{"SessionStart":["x"]}}`, say; b.dzu). Only a value the
     merge reads stops it, so such a file can still install. jq's error
     comes first, then the path of every such value in either list, one
     per line:

         install.sh: cannot merge the hooks into ~/.claude/settings.json (jq's error is above)
           It is valid JSON, and its hooks hold event lists, but an entry in an
           event list, or a hook in an entry's hooks list, is not an object, the
           shape Claude Code reads. Not an object:
             .hooks.SessionStart[0]
           Fix it, then re-run this install.

     To fix it, take the listed values out, or make them objects; `null`
     ones can stay.

   By then the binaries (and the PATH symlink, if any) are in place
   and state.db is at the binary's version; config.toml was not merged
   and MCP was not registered. Fix the file, then re-run the install
   with the same flags.

   The same step sets `inject_help_hook = true` in the `[defaults]`
   table of `~/.config/agent-director/config.toml`, so every Spawn also gets
   the help hook whatever its `CLAUDE_CONFIG_DIR`. An existing
   `inject_help_hook` line there is rewritten, a missing one is added
   to the table, and a `[defaults]` header holding the key is added at
   the end of the file when it has no `[defaults]` header. A rewritten key
   keeps its leading blanks and the spacing and comment after a recognised
   scalar or quoted value; an uncertain value is replaced as a whole line.
   Rewritten and added lines use CRLF when the first line does, otherwise LF.
   Unrelated lines keep their existing line endings; a missing final newline
   uses the first-line convention. Every other
   line is left as written, and the file is snapshotted to a timestamped
   `.bak` first. The
   `[defaults]` header is found however it is spaced: `[ defaults ]`,
   `[defaults] # comment`, an indented header, CRLF line ends and a
   UTF-8 byte-order mark are all fine (b.onv). The header and the key
   are also found in any letter case, as agent-director reads them, so
   the file never ends with the key set under two spellings, which
   agent-director refuses (b.hhk): the line that sets the key
   (`INJECT_HELP_HOOK`, say, under `[Defaults]`) becomes
   `inject_help_hook = true`; when no such line exists, the key is added
   at the end of the first such table, and a `[defaults]` header is
   added only when the file has none in any letter case. The summary
   line is
   `config  : merged inject_help_hook=true into <path> (backup <path>)`,
   or `config  : created <path> with inject_help_hook=true` when there
   was no config.toml (created at mode 0600).

   The merge edits no table set as a key. A config that sets `defaults`
   as a key before any header (an inline table such as
   `defaults = { relay_mode = "off" }`, in any letter case) already
   defines that table, and the header the merge would add would leave a
   file agent-director refuses. With hooks on, the install refuses such
   a file in pre-flight (exit 5, `ErrConfigMalformed`), before anything
   is installed or changed (b.whe):

       install.sh: cannot merge inject_help_hook = true into config.toml's [defaults] table; refusing to install.
         config  : /home/<you>/.config/agent-director/config.toml
         line 1  : defaults = { relay_mode = "off" }
         This sets defaults as a key (an inline table, say) rather than under a
         [defaults] header. With hooks on, install.sh sets inject_help_hook = true
         under a [defaults] header and edits no table set as a key: the header it
         would add can leave a file agent-director refuses. Remove this line, and
         set each key it sets under the file's [defaults] header instead, adding
         that header at the end of the file if the file has none.
         Add no header in this line's place: the lines below it, up to the next
         header, would fall under that header too.
         Nothing was installed or changed. Re-run this install after the change.
       install.sh: err_name=ErrConfigMalformed

   Make that change, then re-run the install with the same flags. With
   `--no-hooks` the file is not merged, so it is not refused.

   A merged `settings.json` or `config.toml` keeps the mode it had (a
   0600 file stays 0600 whatever your umask), and `config.toml`'s `.bak`
   has the same mode as the file it copies (b.ojn).

   When either file is a symlink (into a dotfiles repo, say), the merge
   writes through it, following a chain of links too: the link is kept
   and the file at its end gets the edit (b.nw5). `config.toml`'s `.bak`
   is a regular copy of that file, beside the link. A link to a file that
   does not exist yet, in a directory that does, creates that file.

   With hooks on, pre-flight refuses a link the merge cannot write
   through, before anything is installed or changed: its links loop
   (more than 40), the directory of the file it points to is missing (a
   dotfiles repository not cloned yet, say), or that directory cannot be
   written in (home-manager's links into the read-only `/nix/store`,
   say). A `settings.json` link exits **4**; a `config.toml` link exits
   **5** with `install.sh: err_name=ErrConfigMalformed` last. For
   example:

       install.sh: cannot merge into /home/<you>/.claude/settings.json through its symlink; refusing to install.
         link    : /home/<you>/.claude/settings.json
         target  : /nix/store/<hash>-settings.json
         The target's directory, /nix/store, cannot be written in (a read-only file system, say, such as home-manager's /nix/store).
         With hooks on, install.sh writes its merges into the file a symlinked
         settings.json or config.toml resolves to, keeping the link. Fix the link
         so it reaches a file in a directory you can write in. Or re-run this
         install with --no-hooks, which edits neither file, and add what the
         merges add where the files come from (your dotfiles or home-manager
         configuration, say): in settings.json, a SessionStart hook and a
         SessionEnd hook with matcher "compact", each a command hook running
         "/home/<you>/.config/agent-director/bin/agent-director help"; in config.toml,
         inject_help_hook = true under [defaults].
         Nothing was installed or changed. Re-run this install after the change.

   A loop has no `target` line. Show the message to the operator and ask
   which way out they want:
   - **Fix the link** so it reaches a file in a directory they can write
     in, then re-run the install with the same flags.
   - **Re-run with `--no-hooks` added**, then add the entries in the
     dotfiles or home-manager source. In `settings.json`, add to each
     event's list (beside any entries already there), using step 6's
     help-command quoting rule:

         {"hooks": {
           "SessionStart": [{"hooks": [{"type": "command", "command": "/home/<you>/.config/agent-director/bin/agent-director help"}]}],
           "SessionEnd": [{"matcher": "compact", "hooks": [{"type": "command", "command": "/home/<you>/.config/agent-director/bin/agent-director help"}]}]
         }}

     In `config.toml`, set `inject_help_hook = true` under `[defaults]`.
     Keep passing `--no-hooks` on later installs while the link points
     into a directory install.sh cannot write in: the check does not read
     the file, so a hooks-on install refuses the link even when it
     already holds these entries.

   With `--no-hooks`, this step is skipped entirely: settings.json is
   not written — left byte-identical to its pre-install state — and
   config.toml is not touched; neither file's symlink is checked in
   pre-flight. The post-install
   summary reports `hooks   : skipped (--no-hooks)`.

   After this step, with hooks on or off and with Claude Code absent too,
   the install names every `settings.json.bak.<YYYYmmdd-HHMMSS>` file it
   finds beside `settings.json` on one stdout line, each path
   shell-quoted (`printf %q`), so the list can be pasted after a command
   as it is:

         settings: copies of settings.json that earlier releases kept may hold its secrets (tokens, say) and can be deleted: <path> <path>...

   Releases before 0.17.6 left one such copy on each install with hooks
   on and each uninstall, and never removed them. With none, it prints
   nothing. Only that timestamped name matches, and
   it deletes none of them, as a file of that name may be the operator's
   own.

7. **Optional MCP registration.** With `--register-mcp`, runs
   `claude mcp add agent-director -- ~/.config/agent-director/bin/agent-director serve --stdio`
   (through the Claude Code program the install found, `[launch]
   claude_path` or `claude`; with Claude Code absent the step is skipped
   with a line saying so). Skipped by default — operators who don't want the MCP server
   never see it advertised inside Claude. On an upgrade that moved the
   old directory, a registration that names the old binary is re-pointed
   at the new one when `--register-mcp` is passed (the registration is
   removed and added again in its scope); without it, the install
   prints the commands that do it. A registration already
   there for this binary (`serve --stdio`) is left alone ("already
   registered"). A failed `mcp add` (or the `mcp remove` before a
   re-add) is reported with the command run, its exit status and its
   stderr, plus the command to run by hand; every other step still
   runs and install.sh then exits 6.

8. **Optional PATH symlink.** With `--symlink-dir <dir>`, drops a
   symlink at `<dir>/agent-director` pointing at the canonical
   binary. Default: `~/.local/bin` if it exists and is on PATH;
   otherwise no symlink (the operator can invoke the full path or
   add `~/.config/agent-director/bin` to PATH manually). `agent-director-admin`
   never gets a symlink, under any option. On an upgrade that moved the
   old directory, the link the install manages is re-pointed to the new
   binary, and every other link and `$PATH` entry that leads into the old
   `bin` directory is printed with its fix.

9. **Schedules the sweeps, or warns that nothing does (b.wur).** The
   skill ships its schedule files in `schedule/`, next to SKILL.md and
   `install.sh`: `agent-director.cron`, and `agent-director-find-missing`
   and `agent-director-expire` each as a systemd user `.service` and
   `.timer`. They carry two placeholders that `install.sh` fills:
   `@@AGENT_DIRECTOR@@` (the installed binary's absolute path) and an
   environment placeholder, `@@ENV_PREFIX@@` in the cron file and
   `@@ENV_LINES@@` in the services (the environment the sweep needs: a
   `PATH` holding tmux's directory, `TMUX_TMPDIR` only when set, and
   `HOME` only when it is not the passwd entry's home, which is what
   cron and systemd set; so the sweep reaches the agents' tmux server
   and `~/.config/agent-director`). A file that still holds another
   `@@` placeholder after those are filled (one from another version)
   is refused, with the reason, rather than installed. Lines starting `##` in those files are notes and are
   never installed. Copy the files by hand if you prefer; the notes in
   each say how.
   When `install.sh` is piped to bash (no `schedule/` beside it) it
   fetches the same files from the repository at the release tag
   (`--from-release`) or the binaries' full commit stamp, and keeps them
   in `~/.config/agent-director/schedule/` so the warning can name a real
   directory. When that ref has no `schedule/` (a release before it
   shipped: HTTP 404), it tries once more at `main` and the fetch line
   says the files came from `main`. A failed fetch changes no exit
   status.

   Raw templates retain `find-missing`; the current installer renders
   `sweep` only when the target binary advertises it in `help`, otherwise
   `find-missing`. Existing `find-missing` schedules remain supported.
   For manual units, follow
   [Schedule them by hand](https://github.com/gabemahoney/agent-director/blob/main/docs/maintenance.md#schedule-them-by-hand).

   Without `--schedule`, existing commands, cadence and timer enablement
   stay unchanged. With it, the script installs from those files and nothing
   else, for the user running it, who must own `HOME` and be the agents'
   user:
   - **cron**, when `crontab` works and a cron daemon is running (on
     Linux, a process named `cron` or `crond`; the check is skipped
     elsewhere): replaces its own tagged lines
     (`# agent-director-schedule`) in the user's crontab, leaves every
     other line alone, skips the write when nothing changed, and
     re-reads the crontab to check the result.
   - else **systemd**, when the user's systemd manager answers
     (`systemctl --user show-environment`): writes the four units to
     the user manager's unit directory (its own absolute
     `XDG_CONFIG_HOME`'s `systemd/user/`, else its `HOME`'s
     `.config/systemd/user/`, as `systemctl --user show-environment`
     reports them, since a `HOME` carried into the install can differ from
     the manager's; when that output has neither, this shell's
     `~/.config/systemd/user/` or an absolute `$XDG_CONFIG_HOME`'s
     `systemd/user/`), runs `daemon-reload`, and enables and (re)starts
     both timers; when that fails, the units a previous run installed are
     put back, never deleted. A user timer runs only while that manager
     does (while the user is logged in, or always after `loginctl
     enable-linger <user>`).
   - else, when `crontab` works but no cron daemon runs, systemd is
     not usable and none of this install's units is in place, the cron
     lines are installed anyway (they run once a cron daemon starts) and the step prints on stderr
     `  schedule: cron: ... but NO CRON DAEMON (a process named cron or
     crond) is running on this machine, so they do not run; start the
     cron service`, then the warning below.
   - else **nothing**, with the reason, and the warning below. Reasons
     include: the schedule files are not beside the script and could not
     be fetched; `HOME` belongs to another user; a value to put in the
     files holds a control character or (the binary's path) a quote or
     backslash; a file holds an unfilled `@@` placeholder; cron and
     systemd each unusable (`cron: ...; systemd: ...`).

   Installing through cron removes this install's systemd units, and
   installing through systemd removes this install's cron lines (systemd
   is used only where cron is not), so a host is never scheduled twice.
   With `--schedule`, a re-run installs or repairs missing or changed managed
   entries using the permanent binary path and template cadence; it leaves
   already-correct entries unchanged. A later file-only upgrade needs no
   schedule rewrite. A successful step
   prints its `  schedule: ...` lines on stdout, before the `admin   :`
   line (a systemd install adds a second one about `loginctl
   enable-linger`); a step that only warns prints none, except the line
   saying a piped run fetched the schedule files. Crontab lines
   whose cron daemon is not running do not count as a schedule.

   When, after all that, the install's entries for both jobs are not found
   (both tagged cron lines with a running daemon, or all four units), it ends
   with a warning on stderr, after `install.sh: done` (on exit 6, just before
   the final MCP-failed line). It is not an error and changes no exit
   status. It explains shared read recovery, stale observations after absent
   or failed checks, and separate retention cleanup. Schedule presence is
   not proof that checks ran or confirmed anything. It names the two rendered
   crontab lines with this install's binary and environment (copy those), says to run
   them as the agents' user, names the shipped files, and gives the
   command to schedule: this run's own command line, each argument
   shell-quoted, with `--schedule` added, after a `cd` to the directory the
   install ran in (a relative path and `--register-mcp`, which is local to
   the working directory, depend on it): `cd <dir> && bash <script> <args>
   --schedule`; for a piped run, "run the same install command again with
   --schedule added".
   When `--schedule` was asked for, it says why it installed nothing
   (`--schedule was asked for and installed nothing: <reason>`, or `...
   could not schedule the sweeps: <reason>` when the lines went in with
   no cron daemon); when only the daemon is missing it says the
   crontab holds the lines but no cron daemon runs. A host
   scheduled some other way (launchd, an operator's own cron line or
   unit) is not detected and gets the warning too, which says to ignore
   it. A failed `--schedule` on a host that already has the entries
   prints a note instead.

10. **Prints the operator tool's path** once, at the end, just before
    `install.sh: done`
    (`admin   : ~/.config/agent-director/admin/agent-director-admin (operator
    tool, not on PATH; ...)`), for the human.

**Your umask (b.7j2).** install.sh runs `umask u=rwx` before anything
else, so your umask never takes away the owner's own permission bits
on what the install creates. That covers files the install's own
`agent-director` runs create in `~/.config/agent-director/`, since they
inherit the umask. The group and other bits stay as your umask sets
them, so an ordinary umask (022, 077, 027, 002) is unchanged. The
modes above are set with explicit `chmod`s and do not depend on the
umask.

## What this skill does NOT do

- It does NOT modify any per-Spawn hooks. Those are injected inline
  via `--settings` at spawn time and are NOT persistent in the
  user's `settings.json`.
- It does NOT touch existing user hooks in any event.
- It does NOT install Claude Code, Codex, Cursor or `tmux` themselves. At
  least one of the three agents, and `tmux`, are pre-flight requirements.
- It does NOT run Codex, register anything with Codex or write in any
  Codex folder. It does NOT run Cursor or set up its authentication, group
  or MCP configuration, and never writes a `[launch]` key.
- It does NOT delete the old directory the move keeps
  (`~/.agent-director.pre-move-*`): that is for the operator to delete
  once the upgrade is confirmed.
- It does NOT schedule the sweeps unless `--schedule` is passed, and
  only for the user running it, root included; never for a user other
  than `HOME`'s owner.
  It does not touch a launchd job, a Windows task or a cron line or
  unit it did not add (they lack the `agent-director-schedule` tag).
  It never changes what `sweep`, `find-missing` or `expire` do.

## When install.sh fails

install.sh exits 0 on success. Its own failures exit 1 to 6:

| Exit | Cause |
|---|---|
| 1 | The agent-rename migration could not write a file (a full disk, a permission changed since pre-flight, a failed copy), after the new binaries were installed and before the store was opened; see "Before the six steps" in step 5 of "What this skill does". The message starts `the agent-rename migration could not write <file>; stopping before the store is opened`, its `file` and `error` lines name the file and the cause, and there is no `err_name` line. The file is as it was, every copy the install made is kept, and the store is not opened. Fix the cause the `error` line names, then run this release's install.sh again with the same flags, from a shell agent-director did not start: it completes the migration, changes nothing already migrated, then migrates the store. Or take the way back ("Going back to the previous release" below, with the operator's go-ahead). A step that exits 1 for another reason is the last row of this table. |
| 2 | Pre-flight: `HOME` unset, empty or not an absolute path (checked first, before anything is read or written: run it with `HOME` set to the user's home directory); a bad flag or flag pair; whitespace in the install path; an unsupported OS/CPU; missing required commands for the selected mode (reported together with package hints; see [requirements](https://github.com/gabemahoney/agent-director/blob/main/docs/install.md#requirements)); a binary built for another architecture; or no supported agent found (the message names Claude Code, Codex and Cursor, their `[launch]` keys and how to install one). `uninstall.sh` exits 2 for an unset, empty or relative `HOME` too. |
| 3 | The binaries: one not found or not executable, a `--from-release` that found no release or could not download one, a hash mismatch, a release before 0.11.0, a local binary not built from `HEAD`, two version stamps that differ or carry no commit, or a binary whose `version` result lacks `config_dir` `~/.config/agent-director` or names another directory; missing `snapshot-store` (`ErrSnapshotStoreUnsupported`); missing version-command support over layout evidence; or claimed but unusable support on either path. Without evidence, an older candidate with `snapshot-store` but without the version commands installs by the legacy path, with no layout; the next current-release install is exempt again. For missing `snapshot-store`, use a v0.18.0-or-later pair, or that release's own install.sh, which must support this host. Never use an older installer over layout evidence. |
| 4 | The `~/.claude/settings.json` hook merge (step 6 of "What this skill does"): the file is not valid JSON, holds more than one JSON document, or is valid JSON of another shape. Or, with hooks on and Claude Code present, a symlinked `settings.json` the merge cannot write through (refused in pre-flight, before anything was installed or changed; see step 6). With Claude Code absent `settings.json` is not touched or checked. |
| 5 | A config/template refusal, exempt directory move/store migration, or version publication refusal/uncertainty. The cause line below distinguishes them; publication does not imply a store-open failure. |
| 6 | The MCP registration failed (`--register-mcp`): `claude mcp add`, or the `claude mcp remove` before the re-add of a registration that names the old directory's binary, exited non-zero. Every other step is done and kept (binaries, store, hooks, links). stderr shows the command run, its exit status, its stderr and the command to run by hand; the last line says the registration failed. There is no `err_name` line. Fix what the stderr names and run the command by hand; if the name is registered for another command and that registration should go, `claude mcp remove agent-director -s <scope>` first. Do not re-run the install for this. |
| any other non-zero | A command install.sh does not check failed (for example `mkdir` could not create `~/.config/agent-director`), and the script stopped there with that command's status, usually 1. The command's own error is on stderr above. |

Each message on stderr says what went wrong and what to do; show it to
the operator. When this skill ran the install, re-run it only on the
operator's explicit "yes", as for the first run.

### Exit 5's cause line

Exit 5 has causes needing different remedies, so every exit 5 ends with
one line on stderr, its last, naming the cause:

    install.sh: err_name=<Name>

Branch on `<Name>`, never on the text above it: that text is advice for
a human and its wording can change. Take the last line of stderr; no
other line has that form. The exit status stays 5 for every cause in this table.
Exit 3 also prints a cause line for `ErrSnapshotStoreUnsupported`.

| `<Name>` | Cause | Remedy |
|---|---|---|
| `ErrVersionInstallRefused` | Version publication refused or has an uncertain outcome, including establishment after settled exempt store work. `details.reason`, publication state/durability and recovered facts are distinct from journal refusal/cutover fields. | Follow [versioned recovery](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#recovering-a-versioned-install). For an exempt attempt, keep its stopped writers, original schema result, flags and recorded parents; use [Publication failure after an exempt install](https://github.com/gabemahoney/agent-director/blob/main/skills/upgrade-agent-director/SKILL.md#publication-failure-after-an-exempt-install), reclassifying before retry and finishing the original exempt obligations afterwards. Do not diagnose an unconsumed migration or send a file-only retry through store verification. |
| `ErrVersionUnreadable` | A read of state.db's `user_version` gave no version: the gate of the config and template migration in pre-flight (before anything was installed or changed), step 2's read, step 3's read after the probe, or step 5's read when a migration was expected. | If the read reports `ErrUnknownVerb`, use a v0.18.0-or-later pair, or that release's own install.sh, which must support this host. Other failed reads (a lock held past `[store] busy_timeout_ms`, say) can succeed on a re-run with the same flags. A read that printed something other than a whole number prints it again until the sqlite3 on PATH or state.db changes, so cap the re-runs, then show the operator the report. See "An unreadable schema version". |
| `ErrConfigMalformed` | AD's `config.toml` was refused: by install.sh's pre-flight readers of `[store] db_path`, `[store] busy_timeout_ms` and the `[launch]` table (`claude_path`, `codex_path`, `cursor_path`); by its migration checks (the question-tool key set more than once under `[defaults]`, or `defaults` set as a key on a line that names the key's old name, a file it cannot read, or a symlinked config.toml the migration cannot write through); with hooks on, by its checks that the `[defaults]` merge can extend the file and can write through a symlinked config.toml (all before anything was installed or changed); after the move, by the re-read of the moved config.toml's store and timeout keys; at apply time, by the migration refusing a config.toml that changed since pre-flight (nothing more is written; the two ways on are the exit 1 row's); or by agent-director at step 3's probe or step 4's store open. While the move is due, pre-flight reads the old directory's copy and the message names it. | Fix the file the message names, then re-run the install with the same flags. A symlink the hooks merge cannot write through also has a `--no-hooks` way out; a symlink the migration cannot write through does not (the migration runs with `--no-hooks` too): fix the link, or make the rename in the file's source. See "Which database install.sh checks", "How long install.sh waits for a locked state.db", step 5 and step 6 of "What this skill does", "A refused config file" and "`install.sh` refuses config.toml or a template" in docs/operator-actions.md. |
| `ErrTemplateMalformed` | A stored template was refused by install.sh's pre-flight check for the migration of config.toml and the templates (a line before its first table header that the check cannot read, the old name of the arguments key set twice or together with `agent_args`, a file it cannot read, or a symlinked template the migration cannot write through; all before anything was installed or changed), or, at apply time, a template that changed since pre-flight (the same two ways on as the exit 1 row). | Fix the template the message names, then re-run the install with the same flags. See "`install.sh` refuses config.toml or a template" in docs/operator-actions.md. |
| `ErrUpgradeRefused` | An exempt schema v16–v20 upgrade with no directory move due found live agent rows (`agents_live`) or could not read them (`agent_rows_unreadable`). Pre-flight changed nothing; `details.cutover` is `not_committed`. | Follow `details.refusal.action` and [the refusal procedure](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#installsh-refuses-with-errupgraderefused). Ask the operator before stopping agents; clear only rows whose agents are established gone. Re-run the same install command after the cause is fixed. File-only upgrades do not inspect rows. |
| `ErrJournalMigrationRefused` | A crossing upgrade of the native-input journal was refused: by pre-flight, before anything was installed or changed, or by the cutover before it changed the previous install's store, after which the installer put the previous install back. The install is as it was before the run; the envelope's `details.refusal` gives the reason and action. | Keep the maintenance boundary, fix the reported cause, then re-run this release's installer with a new `--journal-backup` directory. A store at schema v16 or later that pre-flight cannot read needs a human: see [A store at schema v16 or later that the upgrade cannot read](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#a-store-at-schema-v16-or-later-that-the-upgrade-cannot-read). For `legacy_root_symlink` at the old directory's compatibility link, ask the operator to check and redirect old-path references, then remove only the link as [the refusal procedure](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#installsh-refuses-with-errjournalmigrationrefused) describes before you re-run. Each reason's next step is in [Upgrade refusal reasons](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#upgrade-refusal-reasons). For `agents_live` (live agent rows, no move due), ask the operator to stop the agents (do not end agents yourself) as [its passage](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#installsh-refuses-with-errjournalmigrationrefused) says; `agent_rows_unreadable` is in the same table. |
| `ErrJournalMigrationIncomplete` | A crossing upgrade's install did not finish successfully (the cutover may still have committed), and the installer did not put the previous install back: this release stays installed. `details.cutover` says whether the cutover committed (`not_committed`, `committed` or `unknown`). | Keep the maintenance boundary, fix the reported cause, then re-run this release's installer with a new `--journal-backup` directory; the message prints the command. For `committed` or `unknown`, then run the administrator's direct verification retry it prints until it exits 0 with `authority: "sqlite"`. Never reset the version or reconstruct replayable journals. See [`install.sh` stops with `ErrJournalMigrationIncomplete`](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#installsh-stops-with-errjournalmigrationincomplete). |
| `ErrSchemaMismatch` | Step 4's store open: newer store, invalid store id, incompatible or uncommitted current-schema input authority, or authorized migration refusing eligibility column shape/values (including eligible known-child requests). | Identify the cause from the actual error envelope. Use a matching binary for a newer store; invalid metadata requires stopped-writer backup/restore or human recovery, never DB edits to bypass eligibility validation. See "ErrSchemaMismatch recovery". |
| `ErrSchemaVerifyFailed` | One of install.sh's own checks failed: after a migration, step 5 read a whole-number `user_version` that is not the target; or state.db is missing after a store open that succeeded (`state.db was not created by the store open`: `[store] db_path` changed after pre-flight, or something removed or moved the store after the open); or step 3's `mktemp` could not create the sentinel's temp file; or, on a crossing upgrade, the put-back of the previous install could not finish, leaving it partly restored. That last one is told apart by the line `the restore could not finish` and kept copies in `details.copies`, not by its reason: a relayed `migrate-journal` refusal keeps its own reason, and `restore_incomplete` is the reason only when nothing was relayed. | Needs a human. Stop, show the operator the report, and follow its advice with them. See "A version mismatch after the store open", "No store after the store open" and "No temp file for the sentinel"; for a restore that could not finish, [Putting back a kept install](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#putting-back-a-kept-install). |
| `ErrMoveConflict` | Pre-flight, before anything was installed or changed: AD's old and new directories cannot be moved as they are. The first line names the one cause: the new directory is a dangling link or not a directory; the old directory is a dangling link; both directories exist (the message gives each one's store time); the old directory is a link or not a directory, or its `config.toml`, `templates`, one template or its store is a link while the move is due; a `[store] db_path` or `[log] error_log_path` whose place cannot be resolved against the old directory; or a store that is itself a link. On a host that has only the old directory, the Go client's `MakeTemplate` and the CLI's `make-template` run with `--store-path` create `~/.config/agent-director/templates/` themselves, so running either before the install makes both directories exist (the CLI's `make-template` without `--store-path` refuses with `ErrOldLayout` and creates nothing). | Change nothing else: the message names the cause and its remedy (docs/operator-actions.md, "`install.sh` refuses with `ErrMoveConflict`"). Apply that remedy, then re-run with the same flags. Where both directories exist, ask the operator which one holds the install in use before setting the other aside by renaming it (never delete either); a new directory holding only `templates` that `make-template` made is the one to set aside, then copy any template wanted from it into the moved directory's `templates`. |
| `ErrAgentsLive` | Pre-flight (and again at the move's first step), before anything was installed or changed, while the move is due: a row in a live state (`pending`, `waiting`, `working`, `check_permission`, `ask_user`) in the old store, a process running the old binary (a Claude Code session's own `agent-director serve --stdio` counts), live rows that could not be read (the store stayed busy past its timeout, or is unreadable), or a process check that did not run (no `/proc`, no usable `ps` or `lsof`: check by hand). | Ask the operator to establish that launchers, agents, every `serve` and callers have stopped; do not end agents yourself. Follow the schema-specific recovery printed by the message: schema 1/2 requires a backup and v0.11.1's own installer before reconciliation. That bridge runs only on Linux/x86_64 and Darwin/arm64 and requires `claude` on PATH even with `--no-hooks`; on any other host, leave the install refused and the old store unchanged. Keep everything stopped, inspect the rows left live, then re-run from a shell agent-director did not start. A re-run reads the rows again. See "`install.sh` refuses with `ErrAgentsLive`" in docs/operator-actions.md. |
| `ErrMoveFailed` | The move failed before its rename (a full disk is the usual cause; a fifo, socket or device in the old directory; a temp directory inside either AD directory), or the install was interrupted before the rename. The partial new directory was removed and the old directory is untouched. A signal after the rename also exits here, saying the move finished: the old directory is then the kept `~/.agent-director.pre-move-*`, and the new directory holds the complete copy. | Fix the cause the message names (free space on the disk that holds `~/` and on the one that holds the temp directory, move a fifo or socket out of the old directory, set `TMPDIR` outside both AD directories), then re-run with the same flags. A leftover `.move-incomplete` is handled by the re-run. After the move had finished, the re-run just continues from the new directory. See "`install.sh` stops with `ErrMoveFailed`" in docs/operator-actions.md. |
| any other name | Step 4's store open failed with that agent-director `err_name` (`ErrSchemaMigrationRequired`, say). It is `ErrStoreOpen` when the open's output held no error envelope, or an envelope whose `err_name` is not a plain `Err…` name. | The message advises a re-run: a migration this install authorized was not consumed, and a re-run retries it. If the re-run fails with the same name, it needs a human: show the operator the error above the cause line. |

Publication outcomes follow the versioned-recovery row above, not the
store-open catch-all. Keep unknown output as uncertainty; never invent rollback
or durability facts. An exempt attempt retains its original restart/verification
obligations even when retry classification becomes file-only.

Remedy classes: re-run as is (`ErrVersionUnreadable` unless the read reports
`ErrUnknownVerb`; `ErrMoveFailed`
once its cause is fixed; `ErrAgentsLive`, and either `ErrUpgradeRefused` or
`ErrJournalMigrationRefused` with `agents_live` once the agents are stopped,
or `agent_rows_unreadable`
once the store is free);
fix the file or directory the message names, then re-run
(`ErrConfigMalformed`, `ErrTemplateMalformed`, `ErrMoveConflict`);
fix the reported cause, then re-run with a new `--journal-backup`
directory (`ErrJournalMigrationRefused`; `ErrJournalMigrationIncomplete`,
then the verification retry after a `committed` or `unknown` cutover);
read the envelope for `ErrSchemaMismatch` (a matching binary for a newer
store; stopped-writer restore or human recovery for invalid metadata);
stop for a human (`ErrSchemaVerifyFailed`, a repeated unknown name).

`ErrVersionUnreadable`, `ErrSchemaVerifyFailed`, `ErrMoveConflict`,
`ErrAgentsLive`, `ErrUpgradeRefused`, `ErrMoveFailed` and `ErrJournalMigrationIncomplete` are
install.sh's own names: no agent-director verb returns them.
`ErrConfigMalformed` and `ErrTemplateMalformed` are agent-director's own
catalogued names, which install.sh also gives for its pre-flight and
migration checks of the two file kinds. `ErrJournalMigrationRefused` is
`agent-director-admin migrate-journal`'s name, which install.sh also gives
for its own pre-flight checks of a crossing upgrade. Whatever the name, do NOT delete state.db, and never
delete the old directory or its kept copy to get past a refusal.

## Uninstall

### Operator dialog (do BEFORE running uninstall.sh)

Uninstall has destructive flags that erase state and external
registrations. Drive an `AskUserQuestion` dialog for each before
invoking the script. Three questions, then a confirm.

Same content-shape rule as the install dialog: each question must
include (1) what the choice means in plain English, (2) the
trade-off between the options, (3) the default and why, (4) what's
at stake if you pick wrong — and here especially, **what is
irreversible**. Uninstall deletes things; the operator needs to know
which deletes are recoverable from the filesystem and which are not.

Which directory it works on: `~/.config/agent-director`. When only the
old directory is present (an install never moved to the new one, because
it was never upgraded), it works on that directory instead, the same
way, and every path below is then that directory's. A link at the old
path that points to `~/.config/agent-director` is no old directory.
Tell the operator which one it will work on (`ls -ld ~/.config/agent-director`
and the old directory), and about every other directory an upgrade or a
way back left, which the script names: the kept
`~/.agent-director.pre-move-*`, `~/.config/agent-director.after-upgrade-*`,
`~/.agent-director.recreated-*`, an old directory present beside the new
one, and any `*.aside-*` directory.

What the script removes *unconditionally* (the operator does not need
to opt into these): the two help-hooks injected into
`~/.claude/settings.json` (the entries an install from before the move
wrote too, whose hook names the old directory's binary), the binary
under `~/.config/agent-director/bin/` (the old directory's `bin/` on an
old-only host), the operator tool
`~/.config/agent-director/admin/agent-director-admin` with its `admin/`
directory, all versioned program/layout evidence and retained versions, and
the PATH symlink if one exists. Non-purge keeps config, configured `db_path`
and runtime/user data; it is explicit teardown, not publication rollback. State
the baseline up front so the questions are only about the
destructive *additions*.

1. **Also delete the store and templates? (`--purge`)**

   Obtain the install's `--symlink-dir` (default `~/.local/bin`) and pass the
   same value to uninstall, so its link and restore copies are found.

   - *What this is:* by default uninstall removes program/layout resources and
     hooks but leaves `~/.config/agent-director/` itself in place — so
     `state.db` (the SQLite database with every Spawn's id,
     transcript pointer, and history) and any templates you've
     created with `make-template` survive. `--purge` adds
     `rm -rf ~/.config/agent-director/` on top, and removes every other
     directory an upgrade or a way back left: each
     `~/.agent-director.pre-move-*` (the old directory the upgrade
     kept), `~/.config/agent-director.after-upgrade-*`,
     `~/.agent-director.recreated-*`, an old directory present beside
     the new one, and a link at the old path that points to the new
     directory (removed as a link, never what it points to). A
     directory named `*.aside-*` is always left and named: an operator
     set it aside and it may hold data.
     If `[store] db_path` puts the store outside the AD directory,
     **purge also deletes that configured store**. See the
     [file inventory and retention rules](https://github.com/gabemahoney/agent-director/blob/main/docs/install.md#uninstall).
     Confirmed purge also deletes matching restore copies an interrupted
     upgrade kept in `--symlink-dir` or beside the configured store. Tell the
     operator this removes those copies as a recovery option.
   - *Options:*
     - **(a) Keep state (default).** Re-installing later picks up
       your existing Spawn history and templates.
     - **(b) Purge everything (`--purge`).** Clean-slate
       uninstall. Good if you're done with agent-director for
       good, or troubleshooting a corrupt state.db.
   - *Default:* (a). Don't delete user data without an explicit
     ask.
   - *Reversibility:* **(b) is destructive and irreversible.**
     `state.db` is not backed up. Templates are not backed up. The
     JSONL transcripts of each Spawn live under
     `~/.claude/projects/` and survive — but their mapping to
     instance ids is in `state.db`, so a purge means you'd
     have to grep transcripts by hand to find a specific session.
     Purging the kept old directory also removes the only way back to
     the previous release ("Going back to the previous release" below
     needs it): say so when one is present.
     Without `--purge`, the script names each kept directory, with the
     advice to delete it once the upgrade is confirmed.

2. **Skip the script's `[y/N]` safety prompt? (`--force`)** *(only ask if (b) above was chosen)*

   - *What this is:* with `--purge`, `uninstall.sh` prints
     `uninstall.sh: --purge will rm -rf <root>[<store clause>][<restore-copy clause>][, and
     also remove these other AD directories ...: <path> (<what it is>),
     ...] — proceed? [y/N]` before it removes or changes anything,
     and reads the reply from stdin. The store clause lists the exact
     physical file paths to remove and any directories it leaves, from
     the inventory taken before the prompt, or says the store's location
     could not be read. The restore-copy clause follows it, before other AD
     directories:
     - With copies to remove:
       `, and remove these restore copies an interrupted upgrade kept: <p1>, <p2>`.
     - If entries are also left, append:
       `; leave <q1>, <q2> (named like restore copies, but not as install.sh makes them)`.
     - With only entries to leave:
       `, and leave <q1>, <q2> (named like restore copies, but not as install.sh makes them)`.

     Paths are physical and comma-separated, link-directory entries sorted
     by name first, then sentinel-copy entries sorted by name. No clause is
     added when neither list has entries. For retained store files, follow
     [purge recovery](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#uninstallsh-leaves-outside-store-files);
     for restore-copy entries, follow
     [retained-copy cleanup](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#uninstallsh-leaves-restore-copies).
     `--force` suppresses that prompt. Your tool call gives
     the script no stdin, so the prompt gets no reply: the script then
     exits 1, with nothing removed or changed.
   - *Options:*
     - **(a) Keep the prompt (default).** One more chance to back
       out, at the script's own prompt. The reply has to reach the
       script's stdin: show the operator the prompt line above, ask
       them `y` or `n`, and run the command with their reply on stdin,
       `bash uninstall.sh --purge <other flags> <<< y` (or `<<< n`;
       the reply needs its newline, which `<<<` adds).
       Or the operator runs the command in their own terminal and
       answers the prompt there.
     - **(b) Skip it (`--force`).** The `AskUserQuestion` you just
       answered counts as confirmation; the extra prompt is
       redundant. You run the command as assembled.
   - *Default:* (a). Belt-and-suspenders by default; the operator
     can opt into (b) explicitly.
   - *Reversibility:* once `--force` plus `--purge` runs, the
     directory is gone with no further chance to abort. A reply
     other than `y`, `Y`, `yes` or `YES` (`n`, say) cancels only the
     purge: the plain uninstall still runs, and the script ends
     `uninstall.sh: --purge aborted` with exit 0. The `--force` flag
     itself does nothing without `--purge`.

3. **Also deregister the MCP server? (`--mcp-also`)**

   - *What this is:* if you installed with `--register-mcp`,
     Claude Code remembers agent-director in its MCP server
     list. Without `--mcp-also`, that registration outlives the
     uninstall — Claude Code will still list agent-director but
     fail to connect to it.
   - *Options:*
     - **(a) Leave the MCP registration alone (default).** Pick
       this if you never registered MCP, or you want to keep the
       registration for a later re-install.
     - **(b) Also run `claude mcp remove agent-director`.** Pick
       this if you registered MCP and want a clean
       no-agent-director-at-all state.
   - *Default:* (a). The `claude mcp remove` command is harmless
     if there's no registration (the script says it found none and
     goes on; that is not a failure), but defaulting it on would
     imply the operator registered MCP — which they may not have.
   - *Which program:* the Claude Code program install.sh runs:
     `[launch] claude_path` in the `config.toml` of the directory the
     script works on, when it names an executable file, else `claude`
     from PATH. A `[launch]` line it cannot read, or a `claude_path`
     that names no executable file, gets a note and the step uses
     `claude` from PATH; it never stops or fails the script. With no
     program at all the step is skipped with a line saying so
     (agent-director was not deregistered from Claude Code) and the exit
     status is unchanged.
   - *Where it looks:* the command runs from the directory
     uninstall.sh runs in. A `local` registration made inside a git
     repository is found from any directory of that repository; made
     outside one, only from the exact directory. A `project`
     registration is found from the directory holding its `.mcp.json`
     and below; a `user` one from anywhere.
   - *If it fails:* any other failure (a name registered in several
     scopes included, which `claude mcp remove` without `-s`
     refuses) is shown with the command, its exit status and its
     stderr. Every later step, `--purge` included, still runs, and
     the script ends with exit 6. Run
     `claude mcp remove agent-director -s <scope>` once per scope.
   - *Reversibility:* completely reversible. Re-register at any
     time with
     `claude mcp add agent-director -- ~/.config/agent-director/bin/agent-director serve --stdio`.

4. **Confirm and execute**
   - Display the assembled `bash uninstall.sh <resolved flags>`.
   - Ask "ready to run?". Only on explicit "yes" execute.
   - With `--purge` but no `--force`, run it as question 2's (a)
     says (the operator's reply on stdin, or the operator runs it),
     never as a bare tool call: that stops at the prompt with exit 1,
     having done nothing. If that happens, ask the operator for the
     reply, or whether to add `--force`, and run it again.

### What uninstall.sh does

- Removes all versioned program/layout evidence, including retained and
  incomplete versions, history, current, anchor, initialization evidence and
  persistent install lock; partial/dangling forms included. This is explicit
  teardown, separate from seamless rollback. Non-purge retains DB/sidecars,
  transcripts, templates, config and configured `db_path` under the existing
  semantics. See [Uninstall](https://github.com/gabemahoney/agent-director/blob/main/docs/install.md#uninstall).
- Removes the two help hook entries (only the entries this skill
  added; other user hooks are preserved), keeping no copy of
  `settings.json`. A `settings.json` with none of them to remove (an
  empty one, say) is left byte for byte, with no note. One the
  uninstall cannot edit is left alone, with a note on stderr,
  and the uninstall goes on (the binaries are still removed; exit 0):
  - not valid JSON (b.zbg):
    `uninstall.sh: ~/.claude/settings.json is not valid JSON; leaving it alone`;
  - more than one JSON document (b.zbg):
    `uninstall.sh: ~/.claude/settings.json holds N JSON documents, not one; leaving it alone`;
  - valid JSON of another outer shape (b.ak5), a shape install also
    refuses (exit 4): not an object (an array, say), a `hooks` that is
    not an object, or a `SessionStart` or `SessionEnd` under it that is
    not a list (an object, say). A `hooks`, `SessionStart` or `SessionEnd`
    that is missing or `null` is fine:
    `uninstall.sh: ~/.claude/settings.json is valid JSON, but not an object whose hooks hold event lists; leaving it alone`;
  - one jq fails on anyway (a backstop): jq's error, then
    `uninstall.sh: cannot remove agent-director's hook entries from ~/.claude/settings.json (jq's error is above); leaving it alone`.

  Tell the operator: the file may still hold agent-director's hook
  entries, to remove by hand.

  An entry is agent-director's only when it is an object whose `hooks`
  is a list holding a hook whose `command` starts with the raw or
  shell-quoted absolute path to either directory's `bin/agent-director`:
  `~/.config/agent-director` (with `~` expanded) or the old directory. Any
  other value in the `SessionStart` and `SessionEnd` lists (a string,
  a number, an entry whose `hooks` is an object or whose `command` is
  not a string, say) is kept as it is, while agent-director's entries
  beside it are removed (b.ak5).
- Removes `inject_help_hook` from `config.toml`'s `[defaults]` table
  (the header and the key found however they are spaced and in any
  letter case, as install finds them), and the `[defaults]` header too
  only when this pass removed the key, only blank lines remain and the
  header has no comment. Body and header comments, and tables from which no
  key was removed, stay as written. Removing an EOF table also removes its
  preceding blank separator, including a CRLF separator. When that changes
  the file, it is snapshotted to a timestamped `.bak` first.
- Both rewrites keep the file's mode, and `config.toml`'s `.bak` has
  the same mode as the file it copies (b.ojn). A symlinked file is written
  through: the link is kept and the file it points to gets the edit
  (b.nw5). A link that points nowhere, or whose links loop, is left
  alone. A failed write leaves the original file as it was; failure or
  INT/TERM/HUP removes the replacement temp for either file (b.o4v).
- It works out both edits before it changes anything. A symlinked file
  it must edit but cannot write through, because the directory of the
  file it points to cannot be written in (home-manager's read-only
  `/nix/store`, say), stops the uninstall with **exit 2** before
  anything is removed or changed (except a `config.toml` under a
  confirmed `--purge`; see `--purge` below). With `--purge` and no
  `--force`, a `settings.json` refusal comes before the purge prompt,
  and a `config.toml` refusal after a reply that declines it. Stderr
  names the link, its target and
  why, then gives two ways out: fix the link so it reaches a file in a
  directory you can write in, or remove agent-director's entries where
  the file comes from (your dotfiles or home-manager configuration):
  - `settings.json`: each `SessionStart` and `SessionEnd` entry holding
    a hook whose command starts with
    `~/.config/agent-director/bin/agent-director` or the old directory's
    `bin/agent-director` (the paths spelled out);
  - `config.toml`: `inject_help_hook` from `[defaults]`, and the
    `[defaults]` header too only if it has no comment and only blank lines
    remain after removing the key.

  It ends
  `Nothing was removed or changed. Re-run this uninstall after the change.`
  Show it to the operator, and re-run the uninstall with the same flags
  after the change.
- A file that needs no edit (a `settings.json` holding none of
  agent-director's hook entries, a `config.toml` without
  `inject_help_hook`) gets no link check, so it never stops the
  uninstall.
- Names the `settings.json.bak.<YYYYmmdd-HHMMSS>` copies earlier
  releases kept, as install does (step 6 of "What this skill does"),
  on one stdout line starting
  `uninstall.sh: copies of settings.json that earlier releases kept may hold its secrets (tokens, say) and can be deleted:`.
  Tell the operator as for install.
- Names the agent-rename copies described under "Before the six steps" in
  step 5 of "What this skill does", without reading their contents, on one
  stdout line starting
  `uninstall.sh: agent-rename copies may hold tokens and can be deleted once the upgrade is confirmed:`.
  Each path is shell-quoted. Tell the operator to delete them only once the
  upgrade is confirmed. Plain uninstall keeps them; `--purge` names them
  before removal but leaves copies in symlink targets. Follow the
  [upgrade cleanup advice](https://github.com/gabemahoney/agent-director/blob/main/docs/install.md#upgrade)
  for retained targets: printed paths may stop resolving after a parent link
  is removed. With no copies, the line is absent.
- Removes the binary at `~/.config/agent-director/bin/agent-director`
  and the `.prior` snapshot if one is present (the same files in the old
  directory on an old-only host).
- Removes `~/.config/agent-director/admin/agent-director-admin`, its
  `.prior` snapshot if one is present, and the
  `~/.config/agent-director/admin/` directory (left in place, with a
  note, if it holds other files).
- Unlinks the PATH symlink if one was created.
- Removes the schedule `--schedule` added (b.wur), and only that: the
  crontab lines tagged `# agent-director-schedule`, the header comment
  included (the whole crontab is
  removed with `crontab -r` when nothing else is left in it, else the
  rest is written back unchanged), printing `uninstall.sh: removed N
  schedule line(s) tagged # agent-director-schedule from the crontab`
  (N counts the job lines, so 2 for a normal install);
  and the systemd units of `schedule/` in the user manager's unit
  directory (as install.sh finds it: `~/.config/systemd/user/`, or an
  absolute `$XDG_CONFIG_HOME`'s, as the manager sees them) that carry the same tag, with
  their `timers.target.wants` links, disabling the timers first when the
  user's manager answers, printing one status line. A unit file without
  the tag is not removed. With no schedule present it does nothing and
  prints nothing. It also removes the copy of the schedule files a
  piped install kept in `~/.config/agent-director/schedule/` (the
  directory stays, with a note, if it holds other files). A crontab it
  cannot read (`crontab -l` failing for any reason other than "no
  crontab for" or busybox's "No such file or directory") or write is reported on
  stderr with the lines to remove by hand, and the exit status is not
  changed. A schedule a human wrote is never touched.
- Without `--purge`, names and leaves every other AD directory it
  finds (`uninstall.sh: kept <dir> (<what it is>); delete it once the
  upgrade is confirmed, or run --purge`): the kept `.pre-move-*`, the
  `after-upgrade-*` and `recreated-*` directories, and an old directory
  present beside the new one. Every `*.aside-*` directory is left, under
  `--purge` too, and named (`uninstall.sh: left <dir> (set aside to
  settle a conflict ...)`); tell the operator to delete it themselves
  once sure it holds nothing they need.
- With `--purge`: also removes `~/.config/agent-director/` entirely
  (including state.db + templates) and every other AD directory listed
  under question 1 (`uninstall.sh: purged <dir> (<what it is>)` for each;
  a link is removed as a link), plus the configured outside store
  described under question 1. One summary lists the removed store paths;
  use the linked purge recovery for retained store files.
  For restore copies, follow the
  [copy inventory](https://github.com/gabemahoney/agent-director/blob/main/docs/install.md#uninstall)
  and [retained-copy cleanup](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#uninstallsh-leaves-restore-copies).
  Stdout reports each result exactly:
  - `uninstall.sh: purged restore copy <path> (kept by an interrupted upgrade)`
  - `uninstall.sh: left <path> (named like a restore copy, but not as install.sh makes it); delete it yourself if it is not needed`

  Failed removal reports on stderr
  `uninstall.sh: could not remove restore copy <path>; delete it yourself if it is not needed`;
  it does not change the exit status. A plain uninstall does not inventory
  or report these external copies; an aborted purge removes none and prints
  no restore-copy result lines.
  Unless `--force` is supplied, it first prints the prompt of question 2,
  which names each directory, any outside store and restore-copy entries,
  and reads one reply line from stdin, before anything is removed or changed
  (but after the `settings.json` symlink check above). Then:
  - `y`, `Y`, `yes` or `YES` (or `--force`): the purge runs. A
    symlinked `config.toml` it cannot write through is not refused:
    the purge removes the link, never the file it points to, so that
    file is left alone, still holding `inject_help_hook`, and the
    script prints
    `uninstall.sh: left <path> alone: its symlink cannot be written through, and --purge removes the link; its target, <target>, keeps inject_help_hook`.
    Tell the operator, so they can remove the key where the file
    comes from if they want it gone. A symlinked `config.toml` it can
    write through is edited through first (the file it points to, in
    a dotfiles repo say, loses `inject_help_hook`), then the link is
    removed; that edit's `.bak`, beside the link, goes with the purge.
  - Any other reply: no purge. The rest runs as a plain uninstall
    (so a symlinked `config.toml` it cannot write through is refused
    with exit 2, as above) and ends `uninstall.sh: --purge aborted`,
    exit 0.
  - No reply (stdin at its end, as for a bare tool call): exit 1 after
    the prompt, with nothing removed or changed. See question 2 of
    the operator dialog for how to pass the reply, or use `--force`.
- With `--mcp-also`: runs `claude mcp remove agent-director`. "No MCP
  server named ..." is reported as nothing to deregister, not a failure;
  any other failure is reported, the later steps still run, and the
  script exits 6 at the end (also after `--purge aborted`, which
  otherwise exits 0).
- Removes nothing Codex-related: the install added nothing in any
  Codex folder. A Codex MCP or help entry an operator added by hand
  stays, and removing it is the operator's to do by hand. This skill
  gives no removal steps for it.

## Schema migration: the six-step sentinel flow

This is the exempt/legacy flow only. With versioned-layout evidence, use
[file-only installation/recovery](https://github.com/gabemahoney/agent-director/blob/main/skills/upgrade-agent-director/SKILL.md#file-only-upgrade)
without a store probe, snapshot, sentinel or schema conversion.

This is the ONE admin-facing place the migration sentinel is
documented. It appears nowhere in any agent-facing surface (help
text, MCP tool descriptions, npm README, or the migration error
message) — those route the operator here, to the install process,
and nowhere else.

### Why a sentinel exists

`state.db` carries a schema `user_version`. When the installed binary
is NEWER than the DB (an upgrade), the store refuses to touch the DB
on its own — it will not silently migrate under an agent. Instead it
requires an administrator to authorize exactly that one transition by
placing a sentinel file next to state.db. `install.sh` writes it for you.
The native-input cutover also requires the maintained maintenance window,
complete roots, backup and administrator verification above. Ordinary opens
refuse the entire older-schema chain before any hop, even with an exact
preexisting sentinel. A sentinel alone cannot authorize this cutover.

### The sentinel

- **Path:** always a *sibling of state.db*, the database
  agent-director opens: `~/.config/agent-director/migrate-authorized` for the
  default store, or `migrate-authorized` in the directory of the file
  `[store] db_path` names (see "Which database install.sh checks"
  below), so the install authorizes the right DB.
- **Shape:** a single JSON object, exactly
  `{"from": <current user_version>, "to": <target schema version>}`.
  It authorizes precisely that one `from → to` transition and nothing
  wider. Unknown fields or trailing data are rejected.
- **One-shot consumption:** the store honors the sentinel only when
  **both** ends match (the DB is really at `from` and the binary
  really wants `to`), runs the migration, and then **deletes the
  sentinel** once the migration commits. A refused open (missing,
  malformed, or mismatched sentinel) executes zero DDL and leaves both
  state.db and the sentinel byte-identical, as admin evidence. An admitted
  chain commits each hop separately: a failed hop rolls back, earlier
  committed hops remain, and the sentinel is retained. If 9→10 committed
  before 10→11 failed, the retained `{from:9,to:11}` is stale for v10;
  rerun the supported installer to read v10 and refresh authorization to
  `{from:10,to:11}` after resolving the failure.

### Which database install.sh checks

This resolution is for the exempt/legacy path. The file-only branch never
resolves or inspects a configured DB and reports the schema uninspected.

install.sh reads, authorizes and verifies the database agent-director
itself opens. That is `~/.config/agent-director/state.db` unless `[store]
db_path` in `~/.config/agent-director/config.toml` moves it. install.sh reads
`db_path` itself, in pre-flight, and resolves it as agent-director
does:

| `db_path` | Store database |
|---|---|
| unset, or `""` | `~/.config/agent-director/state.db` |
| `"~/x"` | `x` under `$HOME` |
| `"/abs/x"` | `/abs/x`, as written |
| anything else (`"x"`, `"./x"`, `"../x"`, `"~"`, `"~user/x"`) | relative to `~/.config/agent-director/` |

`$VAR` is not expanded: `"$HOME/x"` is a relative path. Step 2 below
reads that database's `user_version`, step 3 writes the sentinel beside
it, and step 5 verifies it. When it is not the default, the pre-flight
block names it:

    install.sh: pre-flight OK
      claude  : ...
      tmux    : ...
      store   : /home/<you>/custom/state.db ([store] db_path in /home/<you>/.config/agent-director/config.toml)

and later messages name it by that path where they would say
`state.db`. With the default store there is no `store` line and the
output is unchanged. A `~/.config/agent-director/state.db` left behind after
`db_path` moved the store is neither read nor changed. No
agent-director command prints the store path; the `store` line is where
the install shows it.

While the move of the old directory is due, pre-flight reads the old
directory's `config.toml` and the store in the old directory, and
resolves a relative `db_path` against the old directory; the message
that names the file names that copy. After the move, the same value
resolves in `~/.config/agent-director/`: the move rewrites a value that
names a place inside the old directory to the same place in the new one,
and a value that reaches outside it to the absolute path it reaches; see
step 2 of "What this skill does". A store kept outside the directory is
neither copied nor moved.

**The form install.sh reads.** The reader is narrow and fails closed.
It accepts only blank lines, `#` comment lines, `[name]` table headers
and `name = value` lines, a name being letters, digits, `_` and `-`,
written bare. It reads no value but `db_path`'s and `busy_timeout_ms`'s
(see "How long install.sh waits for a locked state.db" below). `db_path`
must be under `[store]`, on one line, as a `"..."` holding no backslash or
a `'...'`, optionally followed by a `#` comment:

```toml
[store]
db_path = "~/custom/state.db"   # optional comment
```

Anything else stops the install with **exit 5** (`ErrConfigMalformed`)
before anything is installed or changed, even a line that would not
move the store: the
reader never guesses. For example: a dotted key
(`store.db_path = "..."`), a quoted key or table name
(`"db_path" = ...`, `["store"]`), `[[name]]`, a table within a table (`[store.x]`),
an inline table (`store = { db_path = "..." }`), a value spanning lines
(a `"""` or `'''` string, a multi-line array), `[Store]` or `DB_PATH`
(agent-director matches names regardless of letter case), a second
`[store]` or `db_path`, a `db_path` value holding an escape, a control
character (a tab, say) or a `?`, a UTF-16 byte-order mark, or a
`config.toml` that is not a readable file. The report names the file,
the line (none for a file it cannot read) and what to change:

    install.sh: cannot tell which store database agent-director opens; refusing to install.
      config  : /home/<you>/.config/agent-director/config.toml
      line 1  : store.db_path = "~/custom/state.db"
      This sets a store key as a dotted key (store.db_path = ..., say)
      rather than under a [store] header. Move this line, without the
      store. prefix, to under the file's [store] header, adding that header
      at the end of the file if the file has none.
      Add no header in this line's place: the lines below it, up to the next
      header, would fall under that header too.
      install.sh reads [store] db_path itself, to check, migrate and verify
      the database agent-director opens, and reads only this form of the
      file: ...
      Nothing was installed or changed. Re-run this install after the change.
    install.sh: err_name=ErrConfigMalformed

Make the change it names, then re-run the install with the same flags.
Followed as written, the change keeps the store where agent-director
puts it for the refused file. A setting written outside its table's
header (a dotted `store.db_path`, say) moves to under the file's header
for that table, which you add at the end of the file if it has none,
never in the line's place, where the header would take in the lines
below it too. A header agent-director ignores is removed with the lines under
it, never alone, so they cannot fall under another header (`[store]`,
say). The one change that moves the store, removing a control character
from `db_path`, says so. A file the reader accepts but agent-director
refuses (a bad value elsewhere in it, or a key of another table set under
two letter cases) passes pre-flight and stops at step 3 or 4 instead; see
"A refused config file" below. The reader accepts a `defaults` key set
before any header (`defaults = { ... }`); with hooks on, the check that
follows it refuses that line in pre-flight (exit 5); see step 6 of "What
this skill does" above.

**The `[launch]` table.** install.sh also reads `[launch] claude_path`,
`codex_path` and `cursor_path` in pre-flight, from the same file, to choose the Claude Code
program it runs and to see which agents are installed (it never runs
Codex or Cursor). It reads the same narrow form: a value is a one-line `"..."`
holding no backslash, or a `'...'`, and an optional `#` comment, and is an
absolute path or starts with `~/`; an empty `""` counts as unset. Anything
else stops the install with **exit 5** (`ErrConfigMalformed`) before
anything is installed or changed, with the headline `install.sh: cannot
tell which programs agent-director launches (the [launch] table); refusing
to install.` and the same `config  :`, `line N  :` and change lines as
above. install.sh never writes a `[launch]` key.

**The migration's refusals.** Two more refusals come from the migration
of `config.toml` and the templates to the agent names (step 5, "Before the
six steps"), in pre-flight, with the same "nothing was installed or
changed" ending: `ErrConfigMalformed` for a `config.toml` that sets the
question-tool key more than once under `[defaults]`, sets `defaults` as a
key on a line that names the key's old name, or cannot be read; and
`ErrTemplateMalformed` for a template with a line before its first table
header that the migration cannot read, with the old name of the arguments
key set twice or together with `agent_args`, or that cannot be read. Both
also refuse a file the migration cannot write through (a symlink it cannot
follow), and the apply, which runs after the binaries are installed,
refuses a file that changed since pre-flight. Fix the file the message
names; see "`install.sh` refuses config.toml or a template" in
docs/operator-actions.md.

### How long install.sh waits for a locked state.db

agent-director waits up to `[store] busy_timeout_ms` for a store database
another process holds locked, then fails the call. install.sh reads that
key itself, in pre-flight, from the same `~/.config/agent-director/config.toml`,
right after `db_path`. Each sqlite3 read of state.db's `user_version`
(`.timeout <busy_timeout_ms>`) waits up to that long for a lock, and the
`sqlite3` check commands the install prints carry the same value.

| `busy_timeout_ms` under `[store]` | install.sh waits |
|---|---|
| unset, or `0` | 10000 ms, agent-director's default |
| `1` to `2147483647` | that many milliseconds |
| negative, or above `2147483647` | the default; agent-director refuses the file at step 3 or 4 (see "A refused config file" below) |

install.sh reads the value only as a whole number in decimal digits
(optionally signed, with `_` only between two digits), optionally followed
by a `#` comment:

```toml
[store]
busy_timeout_ms = 30000   # optional comment
```

Anything else on that line stops the install with **exit 5**
(`ErrConfigMalformed`) before anything is installed or changed: a quoted value (`"30000"`), a leading
zero (`030`), a `0x`, `0o` or `0b` prefix, a decimal point (`1.5`), the key
in another letter case (`BUSY_TIMEOUT_MS`; agent-director matches names
regardless of letter case), or a second `busy_timeout_ms`. The report
names the file, the line and what to change:

    install.sh: cannot tell how long agent-director waits for a locked store database; refusing to install.
      config  : /home/<you>/.config/agent-director/config.toml
      line 2  : BUSY_TIMEOUT_MS = 30000
      agent-director reads this key as busy_timeout_ms: its TOML decoder
      matches names regardless of letter case. Write it as busy_timeout_ms.
      install.sh reads [store] busy_timeout_ms itself, to wait as long as
      ...
      Nothing was installed or changed. Re-run this install after the change.
    install.sh: err_name=ErrConfigMalformed

Make the change it names, then re-run the install with the same flags.

### The six steps `install.sh` performs

`state.db` means the actual configured database, including a custom path.
Before these steps, the installer resolves and validates both candidates
(platform, architecture, version pair and capabilities) before its first SQL
query. Preflight version, table and live-row reads use the candidate admin's
`snapshot-store`: it copies a consistent DB and committed WAL under OS locks
into a private directory, without SQLite opening the original. Busy,
unreadable or hot-journal evidence refuses; a live-row refusal leaves the
original DB, sidecars and directory unchanged. Download and snapshot temporary
files use `/tmp`; move staging honors the chosen `TMPDIR` only after checking
that neither its lexical path nor its physical target is inside the old or
new installation. See the operator runbook for the maintenance boundary.

1. **Install both new binaries** atomically. An old-directory move runs first;
   config/template migration follows the swap, before the store upgrade.
2. **Read the actual `user_version`**, through SQLite and its WAL with
   `[store] busy_timeout_ms`, ignoring `~/.sqliterc`. A missing DB is a fresh
   install. An existing DB whose read fails or is not a whole number stops
   with exit 5 before authorization; it is never treated as a fresh install.
3. **Probe and authorize the exact transition.** `agent-director list`
   supplies the target through `ErrSchemaMigrationRequired`. Write
   `{"from":<actual>,"to":<target>}` beside the resolved DB, using a temporary
   file and atomic move. A preexisting sentinel does not let this probe run
   the native-input cutover. The retained probe-version recheck handles any
   successful older migration path; current/no-DB cases need no sentinel.
   `ErrConfigMalformed` stops before authorization. Other errors authorize
   nothing and are reported by the following open. A sentinel-temp failure
   stops with exit 5; retain the report and correct its cause.
4. **Run the authorized open.** A pending migration without committed input
   authority requires the journal flags above. The installer invokes the
   installed `agent-director-admin --store-path <actual-db> migrate-journal`
   with maintenance/root assertions, the new backup directory and additional
   roots. It backs up before any schema hop, imports under the maintenance
   boundary, commits and verifies SQLite authority, then attempts retirement.
   The installer settles a failed attempt itself: it puts the previous install
   back when the previous install's store is unchanged and the previous release predates the
   cutover
   (`ErrJournalMigrationRefused`, the install as before the run), or else
   leaves this release installed to complete forward
   (`ErrJournalMigrationIncomplete`); a put-back that cannot finish ends
   `ErrSchemaVerifyFailed`. Each ends with exit 5; keep the boundary and follow
   [Exit 5's cause line](#exit-5s-cause-line). Run one upgrade at a time. Ordinary
   `agent-director list` handles a fresh or already-current store. `help` and
   `version` do not open it.
5. **Verify the result.** A missing DB after successful open fails. When a
   migration was expected, its post-open `user_version` must equal the target;
   a mismatch or unreadable version fails with exit 5. With none expected,
   an unreadable post-open version is a warning. The administrator's
   `authority: "sqlite"` means committed authority was verified;
   `retirement_pending: true` does not return authority to files.
6. **Release the maintenance boundary only after verification.** Restart
   compatible callers; do not permit old hooks, helpers or launchers during
   the swap or cutover. A failed verification keeps the boundary in place.

### Recovering an older-than-binary DB (the migration path)

For `ErrSchemaMigrationRequired`, rerun this install from an independent
shell with the original flags and the journal maintenance/root/backup flags
above. Keep failed backups and choose a new absolute directory for each
attempt. The installer reads the actual version, authorizes it and verifies
the result; neither a hand-authored sentinel nor an ordinary opener suffices.
Never delete the DB or reset its version. For an
`ErrJournalMigrationIncomplete` whose cutover is `committed` or `unknown`,
follow the direct administrator-verification retry in
[Operator actions](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#upgrading-the-native-input-journal).
For a step-5 unreadable version, readable mismatch or missing DB, use the
corresponding sections below while preserving the maintenance boundary.

### An unreadable schema version

The install reads state.db's `user_version` at step 2, before the
store open, and at step 5, after it. When a `migrate-authorized` was
already beside a state.db above v0 before step 3's probe and the probe
opened, it also reads it at step 3, after the probe. If any read fails,
or prints anything but a whole number (0 or more), the install reports
`actual user_version: <unreadable>` and exits 5, its last line
`install.sh: err_name=ErrVersionUnreadable`, except at step 5
with no migration expected, where it warns and carries on (see "Which
read it was" below). Do NOT delete state.db. The rest of an exit 5's
report depends on which happened. Everything the read printed is indented
under that line. Pre-flight reads through the candidate admin's `snapshot-store`;
after installation, sqlite3 reads the installed store directly.

- **The read failed** (the snapshot or sqlite3 read exited nonzero, or printed nothing):
  the output shows why (for example a lock held longer than
  `[store] busy_timeout_ms`). A version printed before the failure is
  not used. For `ErrUnknownVerb`, use a v0.18.0-or-later pair, or that release's
  own install.sh, which must support this host. Otherwise, re-running the install
  retries the read.
- **The read printed something else** (sqlite3 exited 0; "printed the
  output above, not a whole number (0 or more)"): the report names the
  `sqlite3 on PATH: <path>`. Anything sqlite3 printed counts, including
  a message on stderr beside the version. The read ignores
  `~/.sqliterc`, so the sqlite3 at that path printed it for this
  state.db: for example a wrapper that changes sqlite3's output, or a
  `user_version` below 0. A re-run gets the same output unless that
  sqlite3 or state.db changes, so a caller that re-runs on
  `ErrVersionUnreadable` caps its re-runs.

Which read it was:

- **Step 2** (`reading state.db's schema version FAILED`, naming
  `state.db`): the install could not tell whether state.db needs a
  migration, so it authorized none and did not open the store;
  state.db is as it was. The new binaries are already in place, so an
  older state.db is refused with `ErrSchemaMigrationRequired` until a
  re-run succeeds.
- **Step 3, after the probe** (the same headline, but the install
  could not "tell whether the probe (agent-director list) ran a
  migration", and "A sentinel written before this install was beside
  state.db, and it may have authorized one."): the probe's store open
  succeeded and may have migrated state.db, so step 3 printed no
  `schema  :` line and the install stopped before step 4. A re-run
  reads the version again; its successful store open leaves state.db at
  the version this agent-director expects, so a re-run that finishes
  leaves it at that version. If the probe migrated state.db, it consumed
  the sentinel. The re-run cannot identify that earlier migration: it
  reports `no migration authorization needed` and prints no `migration
  verified`. Its step-5 read only reports the version: one that still
  gives no version is then the warning below, not a failure. The exit-5
  advice states these limits for both failed and non-numeric reads.
- **Step 5, a migration expected** (`schema migration verification
  FAILED`): the store open succeeded, and the install's `state.db:`
  status line shows `(schema <unreadable>)`.
- **Step 5, no migration expected** (a fresh install or an
  already-current store; `warning: state.db's schema version is
  unreadable after the store open`): not a failure. The store open
  succeeded, so the read only reports the version. The warning shows
  what sqlite3 printed for the read under the `<unreadable>`
  line, then `Check the version later with:` and the `sqlite3 ...
  "PRAGMA user_version;"` command for this state.db. The install
  carries on (hooks, the config.toml merge, MCP registration) and
  exits 0 unless a later step fails; its `state.db:` status line shows
  `(schema <unreadable>)`.

### No temp file for the sentinel

At step 3 the install has `mktemp` create the sentinel's temp file
beside state.db. If it cannot (a directory you cannot write, say, or a
full disk), mktemp's own error comes first, then the install exits 5
with:

    install.sh: writing the migration sentinel FAILED
      sentinel: /home/<you>/.config/agent-director/migrate-authorized
      mktemp could not create a temp file beside it (its error is above), so
      no migration was authorized: state.db is still at v<N>.
      The new agent-director does not open it until it is at v<T>.
      Fix what mktemp's error names (a directory you cannot write, say, or a
      full disk), then re-run this install: it authorizes the migration again.
    install.sh: err_name=ErrSchemaVerifyFailed

The cause line names `ErrSchemaVerifyFailed`, which needs a human: a
re-run alone fails the same way until someone fixes what mktemp's
error names. Nothing was done to state.db, and no sentinel or temp file is left
beside it. The new binaries are already in place (and the PATH symlink,
if any), but the hooks were not merged and MCP was not registered.

1. Fix what mktemp's error names.
2. Re-run the install with the same flags. It authorizes the migration
   again, migrates state.db and verifies it.

Until the re-run, an older state.db is refused with
`ErrSchemaMigrationRequired`.

### A version mismatch after the store open

When a migration was expected and step 5's read gives a whole number
that is not the target, the install exits 5 with `schema migration
verification FAILED`, the `expected user_version: <T>` and `actual
user_version: <A>` lines, advice, and last the cause line
`install.sh: err_name=ErrSchemaVerifyFailed`: a human decides what
follows. The selected store open succeeded (ordinary `list` or the
administrator cutover in [the six-step flow](#the-six-steps-installsh-performs)),
and a successful open leaves state.db at `v<T>`: any
authorized migration has run, and its sentinel is consumed. Yet the
read after the open gives `v<A>`, so state.db changed after the open,
or the read is wrong. Do NOT delete state.db.

1. Check its version now, with the command the report prints. It names
   your store's path and its `[store] busy_timeout_ms`; for the default
   store it is:

       sqlite3 -batch -init /dev/null -cmd ".timeout <busy_timeout_ms>" ~/.config/agent-director/state.db "PRAGMA user_version;"

2. Re-run the install with the same flags. It reads the version again:
   below `v<T>` it brings state.db to `v<T>` again, above `v<T>` it
   stops at the store open (`ErrSchemaMismatch`, exit 5; see
   "ErrSchemaMismatch recovery" below), and at `v<T>` it finishes the
   install.
3. If a re-run fails this same way, capture the error and contact the
   maintainers.

### No store after the store open

When step 4's selected store open succeeds but step 5
finds no file at state.db's path, the install exits 5 with:

    install.sh: state.db was not created by the store open
      state.db: /home/<you>/.config/agent-director/state.db
      config  : /home/<you>/.config/agent-director/config.toml
      The store open (agent-director list) succeeded, yet there is no store
      at the state.db path above, where install.sh expected it. agent-director
      opens its store at [store] db_path in the config file above
      (~/.config/agent-director/state.db when unset), and install.sh read that file
      before the open. So either db_path changed since and agent-director
      opened a store somewhere else, or something removed or moved the store
      after the open.
      Check db_path in the config file, and whether anything (a cleanup, say)
      removed or moved the store. To keep a moved store's sessions, put it
      back at the state.db path above first: with no store there, a re-run
      creates a new, empty one. Then re-run this install: it reads db_path
      again and opens the store there. If a re-run fails this same way, the
      installed agent-director does not open its store where this install.sh
      expects it: contact the maintainers.
    install.sh: err_name=ErrSchemaVerifyFailed

With `[store] db_path` set, the headline and the `state.db:` line name
that store's path (see "Which database install.sh checks" above).
The quoted diagnostic's `list` and config-resolution explanation applies to
the ordinary branch: it receives no store-path flag and resolves `[store] db_path`
again when opening. The administrator cutover receives the captured path
explicitly, so a later config change cannot redirect that open. Removal or
movement after either selected open can leave the expected path missing.
The cause line names
`ErrSchemaVerifyFailed`, which needs a human: only the operator knows
whether the config was edited or a cleanup ran. The new binaries are
already in place (and the PATH symlink, if any), but the hooks were not
merged and MCP was not registered.

The config-path steps below describe the ordinary branch. For the administrator
cutover, [the canonical operator procedure](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#upgrading-the-native-input-journal)
owns verification and recovery.

1. Check `db_path` in the config file the report names. If it changed
   after the install started, agent-director opened its store at the new
   path (creating one if none was there), and the re-run checks that
   store.
2. Check whether anything (a cleanup, say) removed or moved the store.
   On an upgrade, step 2 read the store at the `state.db:` path before
   the open, and a changed `db_path` alone would have left it there, so
   look for a removal or move. To keep a moved store's sessions,
   put it back at the `state.db:` path before re-running: with no store
   there, the re-run creates a new, empty one and leaves the moved store
   as it is.
3. Re-run the install with the same flags. It reads `db_path` again,
   opens the store there and finishes the install.
4. If a re-run fails this same way, the installed agent-director does
   not open its store where install.sh expects it: capture the error and
   contact the maintainers.

### A refused config file

agent-director loads `~/.config/agent-director/config.toml` before it opens
state.db, so a config it refuses (`ErrConfigMalformed`: for example a
refused `[tmux]` timing, `[defaults] expire_retention_days` or `[store]
busy_timeout_ms` value, a TOML syntax error in a value, such as
`relay_mode = off` unquoted, or a key set under names that differ only
in letter case, such as `relay_mode` under both `[Defaults]` and
`[defaults]`) fails every store-opening verb, the install's own
included. The install stops (exit 5) at its first store-opening verb:
step 3's probe when state.db exists, step 4's open on a fresh install.
(A line install.sh's own `db_path` reader cannot read, an unclosed
`[header]` say, stops the install earlier, in pre-flight; see "Which
database install.sh checks" above. So does a `busy_timeout_ms` line its
own reader cannot read; see "How long install.sh waits for a locked
state.db" above. So do a `[launch]` line its own reader cannot read and
the migration's refusals, which name the old directory's copy while the move
is due; see "Which database install.sh checks" above.) It reports:

    install.sh: agent-director refused its config file (ErrConfigMalformed)
      config  : /home/<you>/.config/agent-director/config.toml
      {"err_name":"ErrConfigMalformed","err_description":"config <path>: refused [defaults] values: ..."}
      Fix what the error above names in the config file, then re-run this
      install.
    install.sh: err_name=ErrConfigMalformed

Nothing was done to state.db: no sentinel was written, no migration
ran, and a fresh install created no state.db. The new binaries are
already in place (and the PATH symlink, if any), but the hooks were
not merged and MCP was not registered. Do NOT delete state.db: the
refusal says nothing about it.

1. Fix the value(s) the envelope names in the `config  :` file: set
   each to a value in its range, or remove it or set it to 0 to get its
   default. A removed or 0 key always loads; for `[tmux]
   pending_grace_seconds` it gives the default or the key's safe
   minimum, whichever is larger (the envelope's `below its safe minimum
   <m> s (computed from the effective create_timeout_ms ... and
   pipe_close_wait_ms ...)` names that minimum). Or fix the syntax
   error. For a key set under names that differ only in letter case,
   keep one of the names the envelope lists for it and remove the
   others.
2. Re-run the install with the same flags. It probes the store again
   and authorizes any pending migration.

Until the config is fixed, every store-backed verb fails with
`ErrConfigMalformed`; after the fix and before the re-run, an older
state.db is refused with `ErrSchemaMigrationRequired`.

## Upgrade rollback

For a versioned layout, use
[compatible publication rollback](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#rolling-back-a-versioned-install).
To go back past the exempt conversion, first use the explicitly authorized
[non-purge teardown and restore](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#returning-across-the-exempt-conversion).
The `.prior` advice below applies only to exempt/legacy installs with no layout
evidence; never hand-replace permanent entries.

Binary-only rollback is supported only when the directory and schema are
unchanged. If an upgrade migrated the schema, follow
[Going back to the previous release](#going-back-to-the-previous-release)
before swapping any binaries: stop all writers, restore the backup at the
actual configured DB path with its matched WAL/SHM companions, and restore
the matching prior release. The same procedure covers old-directory rollback.

For an unchanged schema and directory, `install.sh --keep-prior` saves the
matching binaries at `~/.config/agent-director/bin/agent-director.prior`
and `~/.config/agent-director/admin/agent-director-admin.prior`. Restore both:

    mv ~/.config/agent-director/bin/agent-director.prior \
       ~/.config/agent-director/bin/agent-director
    mv ~/.config/agent-director/admin/agent-director-admin.prior \
       ~/.config/agent-director/admin/agent-director-admin

A reinstall of the same binary pair does not snapshot again, so `.prior`
files still belong to the earlier upgrade. If no prior copy exists, use
the prior release's own installer, fetched from its tag, with the original
flags, provided it [supports this host](https://github.com/gabemahoney/agent-director/blob/main/docs/install.md#requirements);
do not use the current installer to reconstruct the previous release.
A previous release without an admin binary requires removing the new admin
binary, subject to the same unchanged-schema condition. Across a directory
move no `.prior` pair exists; use the complete wayback procedure.

## ErrSchemaMismatch recovery

The store-opening recipes below are exempt/legacy procedures. A versioned
install never inspects the store: use
[file-only recovery](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#recovering-a-versioned-install),
or the explicitly authorized teardown/restore exception for crossing back over
the exempt conversion. Never apply the recipes directly over layout evidence.

`ErrSchemaMismatch` can mean a newer store, an invalid store id, or
an authorized migration refusing incompatible metadata. The actual error
envelope identifies the cause; the sentinel alone cannot fix it.
Never delete state.db to clear it: that loses every Spawn row and the
store id. An install that meets it stops at step 4's store open
(exit 5) with the cause line `install.sh: err_name=ErrSchemaMismatch`
for any of these causes; the error envelope printed above that line says
which.

**state.db is NEWER than the binary** (the error says "found
user_version=N, want M" with N greater than M). Migrations only run
forward, and the install will not downgrade a DB.

1. Inspect: `sqlite3 -cmd ".timeout <busy_timeout_ms>" ~/.config/agent-director/state.db "PRAGMA user_version"`
   (with `[store] db_path` set, use the path install.sh's `store` line
   shows; for `<busy_timeout_ms>`, use your `[store] busy_timeout_ms`,
   or the default if unset, as "How long install.sh waits for a locked
   state.db" above gives it) and compare against the version the binary
   expects (shown in the error).
2. **Install the agent-director release that matches this schema.**
   This loses nothing; you likely rolled the binary back below the DB.
   Re-run this install skill with `--from-release` (latest) or point
   it at a newer binary.

**state.db has no valid store id** (the error says "store has no
valid store id"): the DB is at the binary's version but its
`store_meta` table or `store_id` row is missing or malformed. Only a
hand edit of state.db leaves it that way. Follow
[Going back to the previous release](#going-back-to-the-previous-release)
with the matching stopped-writer recovery set; a later backup cannot repair
the missing identity. Do not manufacture a store id.

**Native-input authority is missing or mismatched:** preserve the DB and
input evidence and keep all writers stopped. Do not add or edit the authority
marker, reset the version, or fall back to legacy files. Follow the
[operator runbook](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#upgrading-the-native-input-journal)
for administrator verification or matching pre-upgrade restoration.

**Authorized migration refuses eligibility metadata** (the error names
"v10→v11 incompatible main-turn eligibility column" or "invalid main-turn
eligibility value"): the existing column shape, value type/range, or an
eligible known-child request violates the migration contract. The failed
hop rolls back; earlier committed hops remain. A newer binary is not an
established remedy, and editing DB values to bypass validation is unsupported.
Stop all writers and use the supported backup/restore or human-recovery
procedure in "Going back to the previous release", with the actual DB path
and matched WAL/SHM companions. After the incompatible state is resolved,
rerun the supported installer: it reads the resulting version and refreshes
authorization when an earlier hop has committed.

**Authorized migration refuses context provenance** (the error names
"v12→v13 incompatible Codex startup column", "invalid Codex startup
value", "v12→v13 incompatible Claude capacity column" or "invalid Claude
capacity value"): the existing column or stored provenance fails validation. The
failed hop rolls back; earlier committed hops remain. Stop all writers and
follow "Going back to the previous release" with the actual DB path and
matching pre-upgrade WAL/SHM set, or obtain human help. A backup cannot be
created retroactively from the migrated store. Do not edit the column or
values or reset the version to bypass validation. After the incompatible
state is resolved, rerun the supported installer to refresh authorization
for the resulting version.

**Authorized migration refuses permission observation or ownership facts**
(the error names "v13→v14 incompatible <table>.<column>", "v13→v14 invalid
<table>.<column>", "v13→v14 invalid display_observation" or "invalid
display_exit", "v13→v14 invalid fallback basis" or "v13→v14 incomplete
fallback clock"): a `spawns` or `permission_requests` column the v14 hop adds
(display observation, pane baseline, timeout override or request ownership)
already exists with a different shape (name case, type, primary key,
nullability or default), or its stored values fail validation (a value of the
wrong type, a negative or non-integer number, an undecodable observation or
exit record, a fallback basis other than `process`, `deadline` or
`admission`, or a fallback time and basis that are not both set or both
empty). The failed hop
rolls back; earlier committed hops remain. Stop all writers and follow "Going
back to the previous release" with the actual DB path and matching pre-upgrade
WAL/SHM set, or obtain human help. A backup cannot be created retroactively
from the migrated store. Do not edit the column or values or reset the
version to bypass validation. After the incompatible state is resolved, rerun
the supported installer to refresh authorization for the resulting version.

**Authorized migration refuses Codex turn columns** (the error names
"v14→v15 incompatible spawns.<column>" or "v14→v15 invalid
spawns.<column>"): a `spawns.codex_turn` or `spawns.codex_turn_ended` column
the v15 hop adds already exists with a different shape (name case, type,
primary key, nullability or default), or holds a value that is not text of
1 to 256 bytes. The failed hop rolls back; earlier committed hops remain.
Stop all writers and follow "Going back to the previous release" with the
actual DB path and matching pre-upgrade WAL/SHM set, or obtain human help. A
backup cannot be created retroactively from the migrated store. Do not edit
the column or values or reset the version to bypass validation. After the
incompatible state is resolved, rerun the supported installer to refresh
authorization for the resulting version.

The JSONL transcripts under `~/.claude/projects/` persist
independently of state.db in every case.

## Upgrading an install from the old directory

This is an exempt/legacy procedure with no versioned-layout evidence. Apply
the file classifier above before its store, move or stop instructions.

An earlier release kept its files in `~/.agent-director`. This release keeps
them in `~/.config/agent-director`, and `install.sh` moves the old directory,
once, on the first upgrade. Its binary is `~/.agent-director/bin/agent-director`
and its store `~/.agent-director/state.db`, or the `[store] db_path` its
`config.toml` names. Check for it before the first question:

```sh
ls -ld ~/.agent-director ~/.config/agent-director
```

The old directory is present when anything is at that path (a dangling link
included), except a link that points to `~/.config/agent-director`. The move is
due when the old directory is present and the new one is absent, or holds the
marker `.move-incomplete` that a failed move left. When both directories exist
without that marker, the install refuses (`ErrMoveConflict`): ask the operator
which one holds the install in use, and set the other aside by renaming it,
never by deleting it.

Before you run, with the operator (ask; do not end agents yourself):

1. Stop whatever starts agents (a scheduler, a loop, a caller), then every
   agent, every `agent-director serve` and every caller. A Claude Code
   session's own `agent-director serve --stdio` is one: end that session too.
   The install refuses (`ErrAgentsLive`) while any of them runs.
2. Run the install from a shell agent-director did not start (not one inside
   an agent's session), from the directory the original install ran in, or
   one inside the same git repository, so it finds a `local` MCP registration
   made there.
3. Copy a store kept outside agent-director's directory (`[store] db_path`,
   including one whose `db_path` reaches it through a link inside the
   directory) first: the upgrade migrates it in place, and the way back needs
   the copy.
4. Tell the operator that the way back loses everything written since the
   upgrade, and that `--keep-prior` is no way back across the move.

What the move leaves: the old directory, renamed
`~/.agent-director.pre-move-<YYYYmmdd-HHMMSS>` and kept (the `kept    :`
line names it), and the new directory holding a verified copy of everything
but `bin/`, `admin/` and the store, which is copied with SQLite's backup and
checked. Delete the kept directory once the upgrade is confirmed.
`uninstall.sh --purge` removes it.

## Going back to the previous release

Follow [Going back to the previous release](https://github.com/gabemahoney/agent-director/blob/main/docs/operator-actions.md#going-back-to-the-previous-release)
in the operator runbook, with the operator's explicit authorization. It owns
the current-layout restore procedure and all nine old-layout steps, including
the complete recovery set, later-write loss and uncertain-input reconciliation
before any older runtime restarts. Keep the maintenance boundary throughout.
