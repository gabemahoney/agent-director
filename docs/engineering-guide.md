# Engineering Guide

agent-director's engineering rules, then the background for them. Focus on what breaks, leaks or rots, not on style. Where the background differs from the rules, the rules win.

## Rules

### agent-director rules

- **Stay generic.** Build a client's request as a capability any caller could use. No client names, behaviour or wording in code, errors or the API.
- **Serve human, bot and code callers.** Every outcome a caller must act on is machine-readable: an `err_name` or a structured field. English advice is an optional extra. Prefer behaviour that's safe to repeat.
- **Subscription logins.** Where an agent offers a subscription login (a Claude plan, a ChatGPT plan for Codex, a Cursor plan), everything must work with it as well as with an API key: never depend on a feature that only works with an API key. An agent that supports only API keys is fine.
- **Stable provider interfaces.** Build only on interfaces the agent provider documents as stable, because providers drop the rest (Claude Channels did). Any choice to use an experimental, beta, preview or undocumented feature of an agent harness needs the User's own approval before it is built: record his words on the ticket, with what breaks if the provider removes it.
- **Every supported agent at once.** A feature covers Claude Code, Codex and Cursor in the same change. Where one can't be supported yet, measure first, make the gap a documented machine-readable outcome (such as `unknown`) and record it on the ticket for the maintainers.
- **Never hardcode an agent's strings.** No product code branches on any agent's (Claude Code, Codex, Cursor) screen text, patterns, glyphs or layout, because they change without notice. Learn its state from hooks, settings, exit codes, transcripts, and content-agnostic OS facts about its own process (such as terminal raw mode, the foreground process group, or input-queue length). When only the screen can tell, return an `err_name` and leave reading the pane to the caller. Comparing agent-director's own earlier pane captures is fine.
- **Never press keys for an agent.** agent-director never types raw keys, an answer or a command for an agent to act on, because it can't tell safely what the screen means. Anything that needs keys pressed, such as answering a permission or question prompt agent-director didn't catch, is for an intelligence (a person or agent) reading the screen, using tmux itself. agent-director's part is to report `needs_intelligence` and record the answer with `record-pane-answer`.
- **Pass agent state through.** agent-director reports an agent's `state` as the agent reports it, never holding, hiding or changing it to look different, such as keeping it `working` while agent-director has more to do, because callers act on what the agent is doing. The one exception is the settle time (`[state] settle_ms`), which only delays showing a change until it holds; today's code also keeps a row `check_permission` through the agent's `working` reports while a permission request awaits an answer. Anything agent-director knows beyond what the agent reports, such as `displayed_state` or `family_state`, goes in its own field, and callers combine the fields themselves.
- **Event driven only.** No daemon, always-on service, idle polling, or detached or background process of any lifetime: no process may outlive the call, hook or command that started it, even capped or self-ending. Work runs inside a call, hook or command an event starts, and ends with it. An Agent Helper, the agent's own pane process, may hold its agent connection and block for events; durable state stays in SQLite. Finite waits inside the call may finish work in flight (native pacing/drain, busy/config/store retries, a hook's timeout for its own request, process-exit waits, call-owned cleanup); they are not separate processes. Recover on eligible events, commands and invocation-only Active Checks; the user chooses any external sweep schedule. Track lifecycle state, recorded-process liveness and display freshness independently, report uncertainty, and never refresh stale lifecycle state merely because a process is alive.
- **Keep list rows light.** `list` finds agents and their state cheaply; its output consumes agents' context. Add future detail fields to `get` and `get-many`, not to `list`.
- **CLI/MCP parity.** Every verb and flag lands on both surfaces through `pkg/api`, except the CLI-only verbs §2 lists.
- **Never execute on the host.** Run tests and binaries only as §10 "Build and test commands" says, because they can rewrite the real agent-director store.
- **Schema changes** follow `docs/migration-guide.md`.
- **Reuse first.** Check the reusable components in `docs/architecture.md` before adding a helper or fixture.
- **Commit subjects.** Our own commits tied to a ticket or issue use `type(b.<id>): imperative description` or `type(#N): imperative description`, scoped to a bee ID or GitHub issue number, because the release notes group by scope (§11). Commits with neither use a plain scope or none (§11). Types: `feat`, `fix`, `docs`, `chore`, `test`, `refactor`, `build`. Name the Task, if any, in the body. Other contributors may format their subjects and trailers as they like; nothing in this project may require another domain to use or parse a commit format.

### Fit the codebase

- **Match existing patterns.** Follow the codebase's conventions, and don't add a second way of doing something it already does.
- **Separate concerns.** Keep business logic, interfaces and data access apart.
- **Build only what's needed.** Don't add abstractions for imagined future needs; three similar lines beat the wrong helper.
- **The deletion test.** Before adding an abstraction, imagine deleting it. If deleting it removes complexity, don't add it; if the complexity would spread into its callers, it earns its place. (Adapted from Matt Pocock's `codebase-design` skill, MIT licence: github.com/mattpocock/skills.)

### Leave no dead code

Remove commented-out code, unused functions and imports, old implementations left after a refactor, and debugging output. Version control keeps the history.

### Security and correctness

- Validate input at system boundaries.
- Use parameterized queries, never string-built ones.
- Check file paths against the expected workspace before using them.
- Load secrets from the environment or config, never from source.
- Check authorization on every protected path.
- Keep stack traces, internal paths and secrets out of user-facing errors.

### Readable code

- Name things for what they do or hold, and use named constants instead of magic values.
- Split functions that grow long or deeply nested.
- Comment the why, not the what, and fix any comment your change made false.

### Errors

- Catch specific errors; never swallow them silently.
- Clean up resources with the language's own mechanism.
- Handle failure on every I/O, network and external call.
- Write error messages that say what went wrong and what to do.

### Performance

Avoid the obvious traps: queries in loops, loading whole files you could stream, blocking calls in async code, and caches with no rule for when they expire.

### Beyond the diff

- **Callers.** For anything whose behaviour, signature or ordering you change, check that its callers' assumptions still hold.
- **Second-order effects.** Ask what the change newly exposes or can now fail: a new call on a path that couldn't fail before, a renamed field that dashboards or logs still read, code moved across a guard.
- **Symmetry.** When you add a new kind of resource, update every path that cleans up its siblings too.

## Core Principle: Stay Generic

**Agent Director must not build bespoke functionality for CSCB or any of its clients.** It supports many potential users and clients and must remain generic.

- **Design a client's request as a general capability.** Build what any caller could use, not what one client asked for.
- **No client specifics in the product.** Client names, client-specific behaviour and client-specific wording never go into code, errors or the API.

## Core Principle: Serve Human, Bot and Code Callers

**Agent Director must support human callers, bot callers and code callers.** It cannot assume intelligence behind the caller, but it can optionally include information if such an intelligence happens to be present.

- **Every outcome a caller must act on is machine-readable** — an error name or a structured field.
- **English advice is an optional extra.** Advice in a description helps humans and agents, but it is never the only way to learn the next step.
- **Prefer behaviour that's safe to repeat over advice to follow.**

See also "Core Principle: Never Hardcode Claude Code's Terminal Text" below, which applies this to outcomes only Claude Code's screen can show.

## Core Principle: Ship Features to Every Supported Agent at Once

**A new feature lands for every supported agent (Claude Code, Codex and Cursor) in the same release, or as close to it as the agents allow.** Callers should not have to learn which agent got a capability first.

- **Plan for all supported agents from the PRD onward.** Requirements, design and tests cover each one; a feature is not complete while one is missing without a stated reason.
- **When an agent genuinely can't support it yet, say so explicitly.** Record the evidence (what was measured and why it falls short), make the gap a documented, machine-readable outcome for that agent (for example an `unknown` value), and keep a follow-up ticket to close it. Never leave it silently unsupported.
- **Measure before deciding an agent can't.** Lack of a ready signal is a reason to investigate, not a reason to skip.

## Core Principle: Never Hardcode Claude Code's Terminal Text

**Agent Director's product code never hardcodes Claude Code's strings, patterns or layout** — no string, regex, layout rule, line position or glyph that encodes what Claude Code's prompts, menus, dialogs or key layouts mean. That text and layout change between Claude Code releases without notice. Reading the pane is not the problem; giving it a meaning written into the code is.

- **Forbidden: knowledge of Claude Code's UI written into product code.** For example: matching "Do you want to proceed?", "Yes" or `❯`; treating the last two lines as the status bar; treating option 1 as "allow".
- **Allowed: content-agnostic use of what Agent Director itself captured from the pane.** For example: checking whether the pane changed between capture A and capture B, byte for byte, by hash or by diff (such as refusing to send keys when the pane's hash no longer matches the one the caller read); picking strings or substrings out of an earlier capture (a whole region or just a few words) and searching the current pane for them, to see whether each is still present, has moved or has changed. That search does match text, but the text comes from Agent Director's own earlier capture, not from a Claude Code literal written into the code (as long as the piece was not chosen by a Claude Code string or layout rule). None of these encodes meaning, so none breaks when Claude Code changes its wording.
- **Learn Claude Code's state only from its documented interfaces:** hooks and their JSON, settings, exit codes and transcript files, plus content-agnostic OS facts about its own process (terminal raw mode, foreground process group, input-queue length), which encode none of its text or layout. The same rule covers every supported agent's screen text.
- **When only the screen can tell what is happening, report a machine-readable outcome.** Return an error name that means "something that can look at this session must decide and send keys", and leave the looking and the typing to the caller. `read-pane` and `send-keys` carry text between the pane and the caller and never interpret it. (Formatting is not interpretation: `read-pane` removes ANSI escape codes by default, and `send-keys` removes CR bytes and adds Enter.)
- **The caller may not be an intelligence either.** It may be code, such as a relay library or a bot server, that can no more read a screen than Agent Director can. The outcome must be something such a caller can pass unchanged up its own chain until it reaches an intelligence (an agent or a human) that can look, decide and type. Never assume the first caller is that intelligence, and never rely on English advice to carry this outcome.
- **Tests may use fake screens; product code may not hardcode Claude Code's.** No product code path branches on a Claude Code string literal, pattern or layout rule.

## 2. CLI/MCP parity

Every CLI verb must have an MCP-tool equivalent, and both must go through the shared `pkg/api` client — no capability may exist on one surface only, and no surface may bypass `pkg/api` to reach the store directly. New flags/parameters count: adding a flag to a verb means adding the matching parameter to the MCP tool *in the same change*. Agents driving agent-director over MCP must never be less capable than a human on the CLI. This parity is only partly structural: the MCP tool list (`internal/mcp/server.go` iterates `pkg/api/manifest.Verbs`) and both reference docs (`docs/cli-reference.md` and `docs/mcp-reference.md`, generated by `tools/gen-docs` from `pkg/api/manifest.Verbs`) come from that single verb list, but the CLI does not — its verbs are hand-wired in the `handlers()` map in `cmd/agent-director/main.go` with hand-written per-verb flag parsers (`spawn_cmd.go`, `flags.go`), and no non-test source under `cmd/agent-director` imports `pkg/api/manifest`. CLI-side parity is instead structurally checked by `cmd/agent-director/cli_manifest_parity_test.go`, which fails when the CLI's verbs and the manifest's verbs differ, a main-CLI flag is not its verb's manifest param, a manifest param has no flag, a flag has no usage text, or a flag set cannot be tied to a verb. It does not see arguments a verb parses by hand without the flag package. When you add or change a verb or flag, you must still hand-update the CLI handler to match the manifest. **Deliberate exceptions** (the only verbs that are CLI-only, filtered out of the MCP tool list by `internal/mcp.ExposedVerb`): `hook` (internal — invoked only by Claude Code's lifecycle-hook machinery, reads a payload from stdin), `serve` (starts the MCP server itself — exposing it as a tool would be self-referential), `trail-emit` (a CLI-only write path that runs without opening `state.db` for corrupted-state recovery, with no MCP dispatch handler), `cursor-host` (internal launch plumbing: the Cursor row's direct pane gateway owns one ACP runtime and its private pipes; it is not a public control operation and cannot be started through MCP), and `tool-guard` (internal per-call stdin policy hook, dispatched without public client/config/store setup and unavailable as an MCP operation). There are no other exceptions: every other verb maps 1:1 to an MCP tool with identical parameters. `agent-director-admin` is a separate operator tool outside this CLI/MCP parity rule. When you add a new verb or flag, either it lands on both surfaces or you add it to the `ExposedVerb` exception list *and* document why here.

## 10. Sandboxed execution (`make test-sandbox`)

This section explains the sandbox and lists the build and test commands
("Build and test commands" below).

### Why this exists

The b.8dr incident: running `bun test` on the b.aaj branch (schema v3
migration code) auto-migrated the production `~/.agent-director/state.db`
(agent-director's directory then; it is `~/.config/agent-director` now, and a
host that has not yet moved still has the old one, so every guard below covers
both)
from v2 to v3, breaking all consumers of the installed v0.7.8 binary.
Host-side `$HOME` redirection is not a reliable boundary: a test that does
not redirect it, an absolute path to the real store, a child binary started
with the host's environment, or a home lookup that reads `/etc/passwd`
instead of `$HOME` (a spawn cwd's `~` resolves that way, SRD §7.2) all still
reach real host state. The store also chmods the DB 0600 on every open,
preventing file-permission workarounds. A container whose HOME has neither
`.config/agent-director` nor the old `.agent-director` is the only isolation
boundary that holds.

**The isolation invariant.** All agent-director state — both the store
(`state.db`) and the trail (`ad-trail.jsonl`) — lives at
`~/.config/agent-director`, resolved from the invocation's effective home
(`$HOME` only; `XDG_CONFIG_HOME` is never read). The persistent
environment-variable relocation switch is gone: no env var and no config key
relocates that path; state always resolves from the effective home (via
`$HOME` / `os.UserHomeDir`) or an explicit `--store-path`. The per-invocation
global flags `--home` and `--store-path` are request-scoped targeting — they
point one invocation at a different home or store, not a persistent
relocation mechanism, and the trail follows the effective home. Isolation is
therefore not something you configure via redirection; it is achieved solely
by the sandbox, a container whose HOME has neither directory. Inside that boundary tests
isolate individual cases by redirecting `$HOME` to a temp directory; that
`$HOME` redirection is never the outer boundary (it does not stop the paths
above), only per-test hygiene within the container.

### The rule: edit on the host, execute in the sandbox

Editing source on the host is always fine — nothing runs. The danger is
*execution*. Never run a built artifact on the host: not `go test`, not a
one-off `./bin/agent-director …`, not `go generate`, not a bun script.
Every executed artifact can open the store. Run all of it through
`make test-sandbox` / `make sandbox-shell` / `make sandbox CMD="…"`, which
put the process inside a container whose HOME has neither `.config/agent-director`
nor `.agent-director`. This holds on every branch; a schema change also
follows docs/migration-guide.md.

### Build and test commands

Run each from the checkout root; worktrees use the same commands. Light
commands run in the sandbox: `make sandbox CMD="<command>"`. `CMD` holds one
plain command with no `$`, backticks, pipes, `&&` or `;`, because the host
shell can expand them before the sandbox starts. Put anything longer in a
throwaway `scripts/tmp-<name>.sh` in the worktree, run it with
`make sandbox CMD="bash scripts/tmp-<name>.sh"`, and delete it uncommitted.

Test suites are memory-heavy, so they run in an isolated environment, never on
the host.

#### Compile

`make sandbox CMD="make build"`. When a change touches verb descriptions, the
manifest or `err_name`s, also run `make sandbox CMD="make generate"` and commit
what it regenerates (CI `doc-drift` fails otherwise).

#### Lint

`make sandbox CMD="make lint"` (`go vet ./...`). Until b.hhi is fixed it
reports known `unreachable code` findings under
`skills/release-agent-director/tests/synthetic-regressions/`; it passes when it
reports nothing else. Formatting: `make sandbox CMD="make fmt-check"`, which
fails and lists each tracked Go file that is not gofmt-clean (b.7ep); fix one
with `make sandbox CMD="gofmt -w <file>"`, so gofmt is go.mod's version.

#### Unit tests

Run one isolated job from the source under test and a Dockerfile based on
`test/sandbox/Dockerfile`. The build sets `AGENT_DIRECTOR_TEST_SANDBOX=1` and
runs `bun install --frozen-lockfile` and `bun run build` in
`pkg/ts-bun-client`. The command runs `go test -timeout 30m ./...` and
`bun test` (in `pkg/ts-bun-client`), then prints one last line:
`VERDICT: PASS` or `VERDICT: FAIL`.

The base image preloads `/go/pkg/mod` with the historical modules declared
by `test/install-sh/release-revisions.txt`; its coverage test checks each
revision's `go.sum`. Download the candidate's modules during the image build
too, before disabling runtime network. Jobs that build historical releases
need 20 GiB disk: three such tests have peaked at 10.5 GB. The `make sandbox*`
targets instead mount the host module cache over the image cache and keep
runtime network access to fill cache misses.

That base image has no init; without the setup below, the suites fail on
unchanged code. Make the source a git clone of the tree under test with its
uncommitted changes copied in, because some tests run `git rev-parse HEAD`.
Install `tini` (as root) and make it PID 1 so it reaps orphaned processes:
`CMD ["/usr/bin/tini", "--", …]`. Set `GOMAXPROCS=2 GOFLAGS=-p=1`.

#### Integration tests

Each slug `make list-test-docker-epics` prints is one isolated job running that
slug's testplan (`make test-docker EPIC=<slug>`). The image's own `CMD` (bash
running `run-testplan.sh`) is the PID 1 that reaps orphaned processes, so a
harness keeps that `CMD` or runs it under `tini -s`; otherwise process-reaping
cases fail on every branch. When a change edits `spec/tla/`, also run the fast
model check.

#### Model check

TLA+ with TLC; the default suite is in `spec/tla/`. `make tla` submits isolated
jobs through `TLA_JOBSCHED` and `TLA_CHANNEL`, which your host supplies; the
checker never runs on the host. `TLA_TIER=fast` is the default, `full` is for
releases. `make tla-print` shows the plan without contacting the scheduler.

Any model can supply a `suite.tsv` and adjacent `cfg/` folder through
`TLA_SUITE`, with its modules and local helpers in `TLA_SPEC_DIR`. Every
`.tla` directly in that directory is packaged. The manifest columns are in
[Model check](architecture.md#model-check-make-tla). `make tla-parse` submits
one SANY-only job to parse and import-check every manifest module, regardless
of tier or group. `make tla` also starts with SANY, then depth-1 evaluation
of one cfg per module in the selected tier, before exhaustive groups.

Every job requests 28 GiB memory, 20 GiB disk and its budget plus 300 seconds
timeout. A 15000 MB guard covers TLC's metadir, including queue and fingerprint
storage. The runner uses `jobsched wait`. A time or disk cap inside the job
reports `INCOMPLETE(...)`. When the scheduler ends a job `timed-out`,
`disk-exceeded` or `out-of-memory`, its printed rows without a verdict show
`INCOMPLETE(<state>)`. Either kind of cap fails the suite and stops further
submissions. `cancelled` is a named failure, not a cap. See
[Model check](architecture.md#model-check-make-tla) for row accounting, cleanup
and log reporting.

### Fail-fast sandbox guard

The `make sandbox*` targets export `AGENT_DIRECTOR_TEST_SANDBOX=1` into the
container. `TestMain` in the state/exec-touching Go packages and the bun
preload (`pkg/ts-bun-client/test/setup.ts`) check that marker and **refuse to
run without it** — a stray host-side `go test`/`bun test` fails immediately
with a message pointing here, before it can touch the real
`~/.config/agent-director` (or the old `~/.agent-director`; the refusal names
both). The Go check is `sandboxguard.Require()` from
`internal/testsupport/sandboxguard`, called at the top of `TestMain`.

This is an accident-prevention gate for humans and agents alike, **not a
security boundary** (the marker is a plain env var). It complements — does not
replace — the `test/smoke/go` snapshot canary, which stays as-is.

**The CI bypass (`BYPASS_CONTAINER_FOR_AGENT_DIRECTOR_TESTS`).** The Go guard
has a second, explicit way through: `sandboxguard.Require()` also proceeds when
`BYPASS_CONTAINER_FOR_AGENT_DIRECTOR_TESTS` is set (`sandboxguard.BypassEnvVar`).
Absence of *both* variables still refuses — the gate is fail-closed, and the
refusal message names both escape hatches. The bypass exists for one situation
only: a runner that has **no real `~/.config/agent-director` or old
`~/.agent-director` to damage**, where
containerizing the run protects nothing. An ephemeral GitHub-hosted runner is
that situation; a development host never is. On a host with a store, use
`make test-sandbox` — setting the bypass there reintroduces b.8dr. The bypass is
Go-only; the bun preload still checks the sandbox marker alone.

Prefer the bypass over exporting `AGENT_DIRECTOR_TEST_SANDBOX=1` in a workflow.
Setting the marker outside the container makes the process *lie about where it
is* and defeats the guard for anything that later reads the marker; the bypass
states the actual intent ("there is nothing here to protect").

**Guard criterion — which packages carry the guard:** every package whose
tests write agent-director state (open the store, emit trail events) or exec a
built binary. Currently: `internal/trail`, `internal/store`, `internal/hook`,
`internal/spawn`, `pkg/api`, `internal/mcp`, `cmd/agent-director`,
`internal/testsupport/storefix`, `internal/testsupport/tmuxfix`,
`test/smoke/go`, `test/smoke/ts-helper`, `test/envelope-diff`,
`test/grounding-replay`, `test/realtmux`, `test/reboot-recovery`,
`test/tla` and `test/driver-scripts`. Pure-logic packages with no
state or exec surface (e.g. `pkg/api/manifest`, `pkg/api/errnames`) may skip
it, as do the `test/sandbox/` Makefile tests (`gitmount`, `cmdinject`,
`prebuild`, `cigates`, `helperdeps`), which run only `make`, shell fakes,
`go build` and `go list` (helperdeps builds the test helpers but never runs
them). When you add a package that
opens the store or execs a binary, add `sandboxguard.Require()` to its
`TestMain`.

**CI:** run the suite via `make test-sandbox` (which sets the marker), or — on a
GitHub-**hosted**, ephemeral runner only — set
`BYPASS_CONTAINER_FOR_AGENT_DIRECTOR_TESTS: "1"` in the workflow step that runs
`go test` directly. Never export `AGENT_DIRECTOR_TEST_SANDBOX` in a workflow.

The bypass carries a hard placement rule (b.175). It may be set **only at the
`job:`/`step:` level of the GitHub-hosted workflows** — today `go-smoke.yml` and
`integration.yml`, each with a comment at the set-site explaining why it is safe
there. It must **never** be set:

- as a repository- or organization-level Actions variable or secret — those
  apply to every workflow, including the self-hosted one; or
- anywhere in `.github/workflows/pre-release-verify-mac.yml`, which runs on
  `[self-hosted, macOS, ARM64]` — a persistent machine that plausibly holds a
  real `~/.config/agent-director` or old `~/.agent-director`.

Because there is no store-presence probe, workflow-authoring discipline is the
only thing protecting that self-hosted runner, so it is enforced mechanically:
`make check-sandbox-bypass` greps `pre-release-verify-mac.yml` for the bypass
string and fails if it appears (or if the file is missing). The doc-drift
workflow runs it on every PR and push to `main`.

### Targets

```
make test-sandbox        # full suite: build pkg/ts-bun-client, then go test ./... AND bun test
make sandbox-shell       # interactive bash inside the container + mounts
make sandbox CMD="…"     # run an arbitrary command in the container + mounts
make test-install-sh-advice  # install.sh's literal-follow tests alone (test-sandbox runs them too)
```

Before either suite, `make test-sandbox` runs `bun install --frozen-lockfile`
and `bun run build` in `pkg/ts-bun-client` (b.2b3). Its `node_modules/` and
`dist/` are gitignored, so a fresh worktree or clone has neither, and tests in
both suites read `dist/`. If either step fails, the target fails (non-zero
exit) with `ERROR: test-sandbox: …; no tests ran.` and runs no tests. A
`make sandbox CMD="…"` run does not install or build; do both first when
running a test that reads `dist/` on its own.

Every `go test` the Makefile runs (`test`, `test-sandbox`, `err-coherence`,
`release-smoke`) passes `-timeout $(GO_TEST_TIMEOUT)`, 30m by default, instead
of Go's 10-minute default. That limit is a budget for a whole package. On the
loaded shared dev host the largest packages came near or past 10 minutes with
no test hung, so a run failed for no reason (b.yo5). 30m is about three times
the slowest package seen, so only a real hang trips it. On a slower machine,
raise it: `make test-sandbox GO_TEST_TIMEOUT=60m`. A one-off `make sandbox
CMD="go test …"` does not get it; pass `-timeout` yourself.

`install.sh`'s literal-follow tests (`test/install-sh/advice_follow.sh`) skip
the ones whose advice is known not to work as written;
`AGENT_DIRECTOR_RUN_KNOWN_BROKEN_ADVICE=1` runs them
(docs/test-writing-guide.md "Literal-follow tests for error advice"). A few
of them build historical binaries and stores from git tags. The guarded J24
regression requires both `v0.7.8` and `v0.11.1` and fails if either is missing;
the other historical cases use `v0.11.1` and skip without it. No workflow runs
`test/install-sh`.

The suite exit code propagates to the caller; output streams live. The
image is built on first use and cached by the engine's layer cache
thereafter — subsequent invocations with an unchanged Dockerfile are fast
no-ops.

### Engine and host detection (Makefile-owned)

The `make sandbox*` targets are engine- and host-generic: the image
(`test/sandbox/Dockerfile`), the run-tests skill, and the CLAUDE.md note
mention no engine or flags. **All environment detection lives in the
Makefile.** Every run prints a `[sandbox] engine=… net=… pid=… uidmap=…`
line so it is self-documenting. What the Makefile decides:

- **Container engine** — prefers `podman`, else `docker`. Override with
  `make test-sandbox CONTAINER_ENGINE=docker`.
- **Uid mapping** — podman uses `--userns=keep-id` (maps the container's
  non-root `sandbox` user to the invoking host user); docker uses
  `--user $(id -u):$(id -g) --group-add 0`. Running non-root is deliberate:
  some tests assert a filesystem permission is *denied* (e.g.
  `internal/trail`'s read-only-dir case), and a root container would bypass
  DAC checks and break them. `keep-id` is podman-only (it errors on docker),
  hence the split. The docker `--user` uid is an arbitrary host uid that does
  not own the image's uid-1000 HOME, so `--group-add 0` joins group 0 and the
  image makes HOME gid-0-writable — that is what lets the docker process
  populate GOPATH/GOCACHE/bun cache. (The podman leg maps to uid 1000 and owns
  HOME outright, so it needs neither `--user` nor `--group-add`.)
- **Network namespace** — always `--network=host`, for both the image build
  and every run target. Host networking sidesteps the bridge-vs-uplink MTU
  blackhole seen 2026-09-19 on the DGXC/k8s pod: docker's default bridge
  (`docker0` MTU 1500) sits above the pod uplink (`eth0` MTU 1460), so large
  inbound TLS segments from Fastly (`release-assets.githubusercontent.com`,
  serving the bun release asset) exceed the uplink MTU, the PMTUD ICMP is
  dropped, and the handshake stalls forever — hanging the bun download during
  the image build. Host netns has no such MTU step, and also covers the
  original no-`/dev/net/tun` case (rootless network backend fails), so the old
  tun detection is superseded (b.rx8). Safe: the sandbox boundary is the
  filesystem/HOME, not networking, and no sandbox target publishes ports.
- **PID namespace** — default (isolated) on a normal host; falls back to
  `--pid=host` only when a fresh `/proc` mount at container start is blocked
  (the k8s pod masks `/proc`, so the new-PID-namespace proc mount gets
  `EPERM`). This is the one signal that needs a real container probe, so it
  is probed once right after the image builds and **cached** in a per-engine
  tmp marker; repeat runs read the marker and add no latency (delete it to
  re-probe).
- **`SANDBOX_FLAGS`** — appended to `run` last, so it overrides detection for
  any host the heuristics miss, e.g.
  `make test-sandbox SANDBOX_FLAGS="--pid=host"`.
- **`DOCKER_CONFIG`** — neutralized (`DOCKER_CONFIG=`) only for podman,
  because a stale host value pointing at a nonexistent `~/.docker` aborts the
  run; docker keeps it (it needs it for auth).
- **`BUILDAH_ISOLATION=chroot`** is set on the *build* so podman's RUN steps
  work where `/proc` remounting is blocked; it is a podman/buildah variable
  that docker ignores.

On the DGXC/k8s pod this repo is developed on (docker engine), detection lands
on `net='--network=host' pid='' uidmap='--user 1000:1000 --group-add 0'` (the
`[sandbox]` line prints `engine=docker`; the docker probe yields an empty pid
flag — an isolated PID namespace — on this pod). On a laptop with docker it
lands on `net='--network=host'`, an isolated PID namespace, and
`--user $(id -u):$(id -g)` (only the network flag is now unconditional; PID and
uid mapping still vary by host).

### Known caveats

The sandbox removes the ambient system install (a clean HOME with neither
`~/.config/agent-director` nor the old `~/.agent-director`) and shares one
`/work` mount across the parallel test run. A caveat to be aware of:

- **One bun serialization test is timing-sensitive** (asserts a >5 ms gap
  between serialized spawns); on this fast host it occasionally measures
  ~4 ms and flakes.

The `test/smoke/go` canary — which snapshots the real container HOME's
`~/.config/agent-director` and old `~/.agent-director` before and after the
smoke package's `m.Run()` and fails if any file appears or changes in either
— is a true regression guard and must stay quiet on a
clean tree. It previously fired *intermittently* under `go test ./...`, and
that was a real defect, not expected behaviour: `trail.Default()` is a
process-wide `sync.Once` singleton that pins its file path from `$HOME` on the
first `Emit` and never re-resolves. Two test packages
(`pkg/api/apitest` and `test/envelope-diff`) drove in-process store/verb calls
that emit trail events without redirecting `$HOME` in a package `TestMain`, so
their singleton pinned the real container HOME and appended
`ad-trail.jsonl` there. Because `go test ./...` runs packages in parallel,
that write sometimes landed inside the smoke canary's before/after window and
tripped it (and was quiet when the timing missed). Both packages now redirect
`$HOME` to a temp dir in their `TestMain` before `m.Run()` (matching
`internal/store`, `pkg/api`, and `internal/hook`), so the singleton can only
ever resolve under a throwaway dir. If the canary fires now, it is reporting a
genuine leak — do not dismiss it.

### CI parity and docker-leg verification

The sandbox image (`test/sandbox/Dockerfile`) uses `debian:bookworm-slim`
with no host paths baked in. It can be used in GitHub Actions without
modification: mount the checkout at `/work` and the Go module cache at
`/go/pkg/mod`. The hosted-runner test workflows (`go-smoke.yml`,
`integration.yml`) do not do this today — they run `go test` directly on the
ephemeral runner and set `BYPASS_CONTAINER_FOR_AGENT_DIRECTOR_TESTS` instead,
because a runner with neither `~/.config/agent-director` nor `~/.agent-director` has nothing for the container to
protect (see §10).

The **docker leg** of the harness is exercised on the DGXC/k8s pod this repo
is developed on (docker 29.7.2, no podman on PATH, so `CONTAINER_ENGINE`
resolves to docker). There `make test-sandbox` detects host-network +
`--user $(id -u):$(id -g) --group-add 0` + an isolated PID namespace and runs
the full suite. The **podman leg** cannot be exercised on that pod (no podman
installed), so it is implemented to podman's documented semantics
(`--userns=keep-id`, `DOCKER_CONFIG=` neutralized, `BUILDAH_ISOLATION=chroot`
on the build, `--network=host`). **GitHub Actions is the free verification
path for the docker leg** — its runners have docker natively, so a CI job that
runs `make test-sandbox` (engine auto-detected as docker) validates it; the
podman leg still relies on its documented semantics until exercised on a
podman host.

## 11. Commit subjects

The policy for our commits and other contributors is under "Rules" above.
Our commits with no ticket or issue (release chores, standalone doc fixes)
use a plain scope or none: `chore: release v0.7.8`.

The release-notes generator (`notes.generate` in docs/release-skill.md) uses
`SCOPE_RE = /^\w+\((b\.\w+|#\d+)\)/` in
`pkg/ts-bun-client/scripts/generate-release-notes.ts` to group subjects by
bee ID or GitHub issue number: `fix(b.zr5): …` appears under `b.zr5`, and
`fix(#94): …` under `#94`. Grouping is best-effort: unmatched subjects appear
under "Other changes", never rejected for their format. Bodies and trailers
do not determine grouping. If `SCOPE_RE` changes, update this section.
