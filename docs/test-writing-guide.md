# Test Writing Guide

agent-director's test rules, then its test conventions. Where a convention
differs from the rules, the rules win.

## Rules

### agent-director rules

- **Run tests only as docs/engineering-guide.md §10 "Build and test commands" says**, never on the host, because they can rewrite the real agent-director store.
- **Integration tests** are the Docker testplans "Writing Testplans" below describes.
- **Fixtures.** Reuse the fixtures whose `docs/architecture.md` headings are marked "(reusable …)". Register a new reusable one the same way and in its doc comment.
- **Event-driven work and recovery.** Test that time alone creates neither a job nor an idle Helper probe, that no process outlives the call, hook or command that started it, while finite waits for current work retain their behavior. Choose distinct regressions for shared read/sweep recovery, fixed selection and independently guarded lifecycle/process/display evidence. Reuse existing store, tmux, native-input and Cursor fixtures, injected clocks and causal barriers; retain real process, SQLite and IPC coverage where the claim depends on them. Keep existing native-input, permission and pause authorization, ownership, dialog and ambiguity guards covered.
- **Advice text.** Adding or changing error advice that tells a caller what to do next needs a literal-follow test that does exactly what it says.
- **Size guards.** Don't raise a recorded baseline (such as `helpStdoutBytes`) to make a test pass. A few bytes under the hard cap is fine, with the reason in the commit; otherwise stop and ask.
- **Regression tests** name the Bug's ID in a comment.

### Keep the suite lean

Aim for about 80% coverage with as few lines of test code as possible, because every extra test costs maintenance without adding confidence. Don't gold-plate: you don't need a test for every scenario.

- **Choose cases by distinct regressions.** Acceptance criteria are obligations, not a test inventory. Combine related requirements in representative cases; add a case only when it catches a plausible failure the existing cases would miss.
- **Parameterize.** When three or more tests differ only in their inputs, make them one parameterized test.
- **Delete as readily as you add.** Deleting tests matters as much as adding them: remove duplicated tests, tests a change made obsolete, and tests that no longer earn their maintenance, whenever you touch the suite.

### Reuse the existing test setup

Before writing a test, find the fixtures, factories, helpers and constants the repo already has, and reuse them. If one doesn't do exactly what you need, change it, then update every test that uses it, rather than adding a near-copy. Do that work, because one unified set of fixtures is what keeps the suite consistent and small. Add new setup only where nothing fits, in the place the repo keeps shared setup, and extend existing test files before adding new ones.

When splitting test work between writers, name the setup each one reuses, changes or adds, and the test files it extends or creates, so parallel writers don't duplicate or clash over it.

### Test behaviour, not implementation

Assert on what the code produces, not how it works inside, so tests survive refactoring.

- **Mock sparingly.** Mock external services, expensive operations and injected errors. Use real files in a temporary directory, and real functions, rather than mocks. A test with more than about three mocks is usually testing implementation; test it at a higher level instead.
- **Assert exactly.** Check the exact value or output the contract promises, not a loose substring.
- **Cover changed edges.** Add edge and error cases where the change introduces or alters a failure path; rely on existing tests for unchanged shared paths.
- **Never weaken a test to make it pass.** If the code is wrong, report the bug; don't encode it into the suite.

### Keep tests self-contained

Write files only under a temporary directory, never in the repo or a real shared location. Undo any global change a test makes. Don't depend on system tools behaving the same everywhere, and don't sleep: inject the time instead.

### Avoid test bloat

- **No meta-tests.** Don't test the test setup itself; if a fixture breaks, the real tests fail anyway.
- **Inline simple values.** Use `"open"` rather than a constant like `STATUS_OPEN`; keep constants for complex formats or values used in many places.
- **Import only what you use.**
- **Keep test docs short.** One or two lines per fixture, with longer explanations in this guide.

### Cover regressions where they occur

Exercise the boundary where the defect occurs. Use unit coverage for an isolated rule and integration coverage for interacting components, because a component test can pass while the reported interaction still fails.

## Test isolation: tmux session names

Any test that exercises a verb which creates a tmux session (e.g. `resume`) must
use a UUID-suffixed instance id — e.g. `` `id-resume-${crypto.randomUUID().slice(0, 8)}` `` — rather than a fixed string like `id-resume-1`.
Fixed names collide across runs when the fake-tmux stub is bypassed (e.g. mode-644 binary) and a real tmux session leaks: a leaked session labelled for that fixed id then makes later runs refuse. If the leak is in the same store, a plain spawn's label scan refuses with `ErrTmuxSessionConflict` "left over from an earlier life", and `resume` of a finished row seeded by `apitest.SeedSpawn` (a launch token, no tmux server or pane) refuses with "this id's own abandoned launch": `ErrTmuxUnresponsive` while the leak is younger than `starting_session_seconds` (default 300 s), otherwise `ErrTmuxSessionConflict`. If the run uses a fresh test HOME (so another store's id), the session reads as `ErrTmuxSessionConflict` "another agent-director store": `resume` refuses at its pre-launch lookup, and a plain spawn hits it only after "duplicate session".

## Parallel mode is pinned off (bun)

This is about the bun suite. Go tests in `pkg/api` run in parallel; see
"pkg/api tests: parallel or serial" below.

The `/release` skill invokes `bun test --parallel=1` as the coverage gate because the suite deadlocks when bun runs files concurrently (tracked in b.w7e — parallel `make build` invocations from `test/setup.ts` preload race into `ETXTBSY` on the shared `bin/agent-director`). Until that root cause is fixed, **assume your tests run sequentially across files**. If you write a test that *requires* parallelism for correctness — don't. Order across files is deterministic but unspecified; couple state to per-test fixtures, not run order. The bunfig key `parallel = 1` is forward-looking and ignored by bun 1.3.13; when bun honors it, both invocations (release-time and ad-hoc `bun test`) will pick it up.

## Bun tests that read `dist/`

`make test-sandbox` builds `pkg/ts-bun-client/dist/` before either suite
(b.2b3), so no test may rely on another test file having built it. A bun test
that reads or packs the live `pkg/ts-bun-client/dist/` without building it
itself calls `requireBuiltDist()` from
`pkg/ts-bun-client/test/internal/builtDist.ts` first: a missing build then fails
with a message naming the missing files, not an ENOENT or a short tarball list.
Use it rather than writing your own check. A test that builds the output it
reads does not need it: `public-surface.test.ts` emits its own `.d.ts` files
and `release-version-coherence.test.ts` builds in a staged copy. To run a test
that calls `requireBuiltDist()` alone, run `bun install --frozen-lockfile` and
`bun run build` in `pkg/ts-bun-client` first, in the same throwaway sandbox
script (docs/engineering-guide.md §10 "Build and test commands").

## pkg/api/apitest Seed* factory contract

Seed helpers for pkg/api tests live in `pkg/api/apitest/`
under the standard build tag — no `//go:build helper` gate. New tests that
need to populate a SQLite store with realistic spawn/permission/template
state MUST use these factories rather than re-implementing seeding inline.

Exported factories (in pkg/api/apitest/seeds.go):
- `SeedSpawn(dbPath, id, state, cwd, relayMode, sessionID string, createStore bool, opts ...SpawnOption) (string, error)`
  — the `With…` options in pkg/api/apitest/options.go (e.g. `WithLaunchIdentity`,
  `WithLaunchStartedAt`, `WithNoLaunchToken`, `WithAgent`) set further spawn columns;
  a seeded row is a Claude row unless `WithAgent` says otherwise.
- `SeedParentChild(dbPath, parentID, childID string) error`
- `SeedPermissionRequest(dbPath, spawnID, toolName string, opts ...PermissionOption) (PermissionRequestSeed, error)`
  — the `Permission…` options (registered in
  [Displayed State reporting](architecture.md#displayed-state-reporting)) set exact request facts.
- `AgePermissionRequest(dbPath string, requestID int64, createdAgo, hookGoneAgo time.Duration) error`
  — backdates a seeded request's `created_at` (past the relay window it has
  fallen back) and records its `hook_gone_at` in the past (old enough for
  `record-pane-answer`); each only when positive.
- `SeedTemplate(templatesDir, name, body string) (string, error)`
- `TemplateBody(TemplateFields{Agent, AgentArgs, CWD, RelayMode, ExtraEnv, Labels, Permissions, SendMode, ConfirmedDelivery, ConfirmFromTranscripts, RawKeys}) string`
  (pkg/api/apitest/template_body.go) — builds the `body` for `SeedTemplate`,
  encoded as `make-template` encodes it. A new template body MUST be built
  with it, not held as template TOML text of the test's own; `RawKeys` carries
  a hand-edited line the encoder cannot produce (a refused or mis-cased key).
  A shape the factory cannot express, such as a table for a case-variant test,
  may stay raw TOML.
- `InitStore(dbPath string) (string, error)`

Default behavior on empty arguments (e.g. empty id → generated UUID, empty
state → "waiting", empty cwd → "/tmp") is documented in seeds.go and
pinned by `TestSeedSpawn_Defaults` (pkg/api/apitest/seeds_test.go).

Why this matters (SR-19.2): re-implementing seeding inline tends to drift
from the store schema and fixture conventions, masking regressions. The
shared factories are exercised by every consumer, so any schema break is
caught early.

## Displayed State fixtures

Tests of the `needs_intelligence` and `idle_screen` display, the request
ownership and fallback clocks, the pane baseline and timeout override, and
the schema v14 migration seed and assert only through the shared fixtures
registered in
[Displayed State reporting](architecture.md#displayed-state-reporting). Do
not seed those columns with raw SQL or keep a second copy of the expected
wire detail.

- `SeedNeedsIntelligenceSurface` rows are `check_permission` rows holding a
  stored `needs_intelligence` display, which no read reports;
  `SeedIdleScreenSurface` rows are `working` rows showing `idle_screen`.
  The `idle_screen` rows have no pane, so read them under
  `apitest.SettleOnConfig`, within its settle time, to keep the committed
  detail.
- A read that must commit is nonwaiting and best effort. Confirm it with
  `ObserveDisplayRead`, `commitUnlessBusy` in `internal/store`, or
  `apitest.RepeatUntilCommitted` directly when the commit is checked on
  request columns (`TestReadersSkipFallbackWritesThatStoreNothing`), never with a
  sleep or a retry loop of your own. The first two repeat at the same injected
  instant under one bound, `apitest.RepeatUntilCommitted`, giving up only
  after at least 3 attempts and 10 s: `ObserveDisplayRead` until its
  `CommitCheck` (usually `VersionAdvanced` on `observation_version`) confirms the
  commit (failing with "observation never committed" once the bound runs
  out) and checks the display against the committed row; `commitUnlessBusy` while the store
  answers `ErrStoreBusy`, failing at once on any other error.
- Pane tests use `paneEnv`. Interleave a write between a sample and its
  commit with `Recorder.AfterCall` on the capture, and skip a write with
  `apitest.HoldWriteLock` or `storefix.WriteFailDisplayObservation`, never with
  a sleep. Fail a sample with `failOnce`, and pass the `CommitCheck` it
  returns to the committing read, not `apitest.VersionAdvanced`.
- The `needs-intelligence` and `idle-screen` Docker Epics run, like every
  Epic, only through the scheduler workflow. **Reviewed exceptions to the
  raw-SQL rule,** each through `/opt/driver/sql.sh` and each because the
  columns have no public writer; the shipped binary still creates the schema
  and makes every observation:
  - `needs-intelligence` seeds the v14 ownership and clock columns
    (`owner_launch_token`, `owner_permission_epoch`, `admitted_at`,
    `fallback_at`, `fallback_basis`) and `spawns.permission_epoch`.
  - `idle-screen` moves a committed baseline's start (`spawns.pane_since_ms`)
    back instead of waiting out a timeout (state reads and `sweep` are the
    baseline's only writers), and its Cursor case seeds its rows (an
    `idle_screen_timeout_seconds` override and an old baseline included) and
    a request, as `needs-intelligence` does.

  The exceptions cover those two plans only.
- `idle-screen` obtains positive
  pane evidence through real launches/hooks/reads, then removes only the
  session's `@ad_owner` label while the agent stays alive to test a failed
  latest attempt retaining its first confirmation. Integration must export
  `/tmp/idle-screen-artifacts/public.jsonl` before container cleanup. A baseline
  without `display_evidence` exits unavailable (77), not passed.
- Lifecycle and read-write coverage lives in
  `internal/store/display_lifecycle_test.go` (find-missing's repair, unreadable
  display metadata, a stored `needs_intelligence` ended at the first read, an
  unconfirmed commit, the fallback
  clock rule) and `pkg/api/permission_state_contract_test.go` (a known
  permission request never shows `needs_intelligence`; seeded rows retain
  `check_permission` across reads without intervening lifecycle hooks);
  pane sampling and settling in
  `pkg/api/idle_screen_test.go` and `idle_screen_settle_test.go`.

## Context fullness captures and fixtures

Reuse `internal/testsupport/contextfix` across reader, API, CLI and MCP tests.
`Must(t, name)` or `Load(name)` supplies the agent, session, transcript bytes
and independent expected JSON; `UnknownJSON` retains all five null fields.
Do not embed session JSON or copy expected token counts into test bodies.
Captures and their provenance live under `contextfix/testdata/<agent>/<version>`.

`Variant(t, name)` derives explicitly synthetic reliability cases from the
writer capture: for example `untested-version`, `wrong-session`,
`wrong-capacity`, `compaction-gap`, `response-gap`, `regressing-time`,
`post-compaction` and `zero-usage`. Reuse named variants for missing,
stale-history or unsupported cases. Synthetic variants and
placeholder transcripts never qualify a new version or configuration.
Use `ClaudeVariant(t, name)` for synthetic Claude cases, including branches,
partial/malformed tails, regressing measurements, compaction gaps/recovery,
last ordinary iteration and invalid selected iteration. Use
`ClaudeModelVariant(t, name, model, window)` for alternate resolved-model and
capacity cases. It changes the real Haiku pair synthetically; it does not
qualify another native model capture.

Use `Padded(t, name, "line" | "file", offset)` for transcript size boundaries.
It adds synthetic JSON whitespace to a captured record around the 4 MiB line
limit, or across bounded records around the 64 MiB file limit; offsets `-1`
and `1` exercise either side. Record order and metadata remain intact, and
the capture files remain unchanged. These derived samples test size handling;
they do not qualify an agent version or add native evidence.

For positive Go/API/CLI/MCP surface tests, use `apitest.SeedContextSpawn`.
For Codex it seeds an unbound pending row, uses `ContextWriter` to bind the
live test process and calls `AdmitContextStartup` through the store's gated
SessionStart write. Keep that process alive throughout reads. For deliberate
producer-attribution cases, reuse `ContextWriter`/`AdmitContextStartup`
with `SeedSpawn`, `WithAgent`, `WithJsonlPath` and `WithLaunchIdentity`.
Creation metadata, a transcript path or an ended seeded row alone never
qualifies a positive reading.

For Claude, `SeedContextSpawn` binds the live test process and calls
`SeedClaudeCapacity` / `AdmitClaudeCapacity` with captured metadata; usage
still comes from the transcript on every read. For already-visible children,
use `SeedContextChild` / `AdmitClaudeChild`: they place the child's capture at
its native path, seed visibility with `SeedSubagent` and admit its own window.
Fixture metadata admission does not prove native callback transport; hook
tests own direct-parent and current-launch admission separately.

`SeedContextTranscript` uses `SeedJsonlUnder` for Claude and
`codexfix.TempRolloutPath` for other sample paths. Both Codex path helpers
accept optional captured bytes; omitting them preserves the placeholder
default. Use `SeedSubagent`/`WithSubagentSessionID` for visible children and
existing life/session options for attribution cases. Reuse `TestSocket`,
`TestPaneID`, `TestPanePID` and `SeededSubagentMs` when needed; keep every
store and transcript under test-owned temporary directories.

TypeScript smoke tests retain `withTempHome`, `runHelper`, `homeStore` and
`openClient`. Select `seed-spawn --context-fixture <name>` to seed the sample's
agent/session/transcript. Positive Codex and Claude cases also pass
`--context-writer-pid` with the calling Bun process's PID; the short-lived
seed helper cannot stand in for the live writer. Reuse
`ContextWriter` and the agent's admission helper through that helper; use
`seed-subagent --context-fixture claude-child` for an already-visible Claude
child. Use `expectedContext("writer" | "reviewer" | "claude-parent" |
"claude-child" | "unknown")` from `test/internal/contextFixture.ts` for shared expected JSON.
Omitting the flag preserves existing helper behavior. The registered
`context-fullness` shell plan exercises public results through
`test/driver/context-fullness.cjs`.

## pkg/api tests: parallel or serial

Every top-level test in `pkg/api` starts with `t.Parallel()` or, as the first
line of its body, a `// Serial: <reason>.` comment that says why it cannot run
in parallel. `TestEveryTestDeclaresParallelOrSerial`
(`pkg/api/parallel_declared_test.go`) fails any test that has neither (b.yo5).

**Default to parallel.** A parallel test owns everything it touches: its own
store in `t.TempDir()`, its own tmux fake (a `tmuxfix.Recorder`, as
`newKillEnv` and `newResumeEnv` build), its own clock and random row ids
(`uuid.NewString()`). It reads the trail only for its own ids. It uses the
environment `TestMain` sets and changes none of it.

**Stay serial when the test:**

- sets the environment: `t.Setenv` of `HOME`, `TMUX`, `TMUX_TMPDIR`,
  `AGENT_DIRECTOR_INSTANCE_ID`, `CLAUDE_CONFIG_DIR`, the locale variables and
  so on, or `os.Setenv`. The environment is process-wide. `t.Setenv` panics in
  a parallel test; `os.Setenv` does not, so nothing catches that mistake.
- checks every trail record (or every record of one event) written since a
  mark, such as `assertWroteNothing` and its wrappers, `assertExpired`, or a
  scan for a forbidden value. Records that a parallel test writes in the
  meantime would show up in the check.
- checks the trail by fixed row ids that other tests also use, such as the
  find-missing tests' literal row ids.
- changes other process-wide state: `api.SetPauseTestKnobs` (through
  `fastPausePolls` or `endAtFirstWait`), `api.SetClaudePacedTypingForTest`,
  `log.SetOutput`, or the working directory (`cwdfix.Temp`).
- removes the default socket's directory, changes its mode, or uses
  `test/fake-tmux`, which keeps its table beside the socket. Such a test takes
  its own `TMUX_TMPDIR` before seeding, with `e.ownSocketDir(t)` on the kill
  fixture or `useOwnTmuxTmpdir(t)`. Both call `t.Setenv`, so the test is
  serial. Never change `TestMain`'s shared directory.

The reason names which of these applies, e.g. `// Serial: it sets HOME with
t.Setenv.` or `// Serial: it checks every record written to the shared trail
since its mark.` Go starts the parallel top-level tests only after every
serial one has finished, so a serial test never overlaps a parallel one.

**Tables with a few serial cells.** Keep the top-level test serial and call
`t.Parallel()` inside each cell that qualifies. The serial cells run in the
parent's body. The parallel cells start together after it returns. The
comment ends by saying which cells run in parallel. Examples:
`TestCallTable` (a verb's `callTableVerb.serial` or a column's
`callTableColumn.ownTmuxTmpdir` keeps its cells serial) and
`TestSecuritySecretAndOtherRowID` (`securityVerb.serial`).

**Parallel subtests share what they capture.** A parallel subtest must not
write to its table entry or to any variable it shares with sibling subtests,
such as an outer loop's `tc`. Copy it into a local first (`spec := tc.spec`)
and change the copy; otherwise `-race` reports a data race.

**What `TestMain` sets.** `HOME` (fixing the trail file), `TMUX` unset,
`AGENT_DIRECTOR_INSTANCE_ID` unset, and one `TMUX_TMPDIR` for the whole test
binary (`apiTmuxTmpdir`, with its per-user socket directory at mode 0700). It
also calls `SetClaudePacedTypingForTest(false)` to clear the macOS policy
override; Linux's bounded Claude pacing stays on. `newKillEnv` and `newResumeEnv`
use these values and set nothing, so their tests can run in parallel. A fixture that needs one of these values in place
uses `setenvIfChanged` or `unsetenvIfSet`. They call `t.Setenv` only when the
current value differs, which happens only in a test that is already serial.

**The trail reader.** `readAPITrailLines` keeps the lines it has parsed and
reads only the lines appended since its last call, under a lock that parallel
tests share. The returned lines are shared, so do not modify them. No test
may truncate, replace or remove the trail file. If one does, the reader fails
the test.

## Literal-follow tests for error advice

An error description, manifest text or `install.sh` message that tells the
caller what to do next ("retry later", "do not retry until get shows the row
ended or missing", "retry kill later", "spawn again with the reuse opt-in and the row's agent")
needs a test that follows that advice (b.fji). Checking that the description
contains the advice is not enough: Epic 13 found a "retry later" whose plain
retry was certain to collide. When you add or change such a text, add or update
its test. The test:

1. triggers the error;
2. checks the advice phrase word for word (`strings.Contains` on the exact
   phrase, or `apitest.AssertDescription` where a `Desc*` case already pins
   it), so a change to the advice turns the test red and someone re-checks the
   follow;
3. does what the advice says, literally, as an automated caller would: the
   same verb and parameters, after the stated wait or check (advance the
   injected clock, run `find-missing` or `get` when told);
4. checks that the step succeeds, or that the promised outcome happens: the
   row reads `ended` or `missing` after the stated `find-missing`, or the same
   refusal comes back unchanged while the condition holds and the operation
   succeeds once it clears.

A human-only pointer (to docs/operator-actions.md) is not itself followed,
but an `ErrTmuxSessionConflict` refusal that carries one gets a
condition-clears test (`TestAdviceFollow_HO<n>_…` in
`pkg/api/advice_follow_conflict_test.go`): re-issued while the condition
holds, the call returns the same refusal unchanged and writes or sends nothing;
re-issued once the condition is gone (a human cleared it, or the holder
exited), it does its work. A caller that re-checks later relies on both.
Where "Operator actions" gives the human an operator-tool command, the test
clears the condition by running that command as the human would:
`adviceOperatorEnds` runs `agent-director-admin kill-finished` (through
`adminapi.KillFinished`) and checks that it succeeds with `kill_sent` true,
that the named sessions are gone and that the row is unchanged.

**Where they live.** `advice_follow_<area>_test.go` files in the package whose
surface gives the advice: `pkg/api` (fake tmux and the injected clock; prefer
this tier), `cmd/agent-director` (CLI-only texts and flag spellings, against the
built binary), `internal/mcp` (MCP-only texts and parameter spellings),
`internal/config`, and `test/realtmux` where only real tmux shows the outcome.
The TS client's own advice is in `pkg/ts-bun-client/test/adviceFollow.test.ts`,
and `install.sh`'s in `test/install-sh/advice_follow.sh`, which
`test/install-sh/advice_follow_test.go` runs under `go test` (one subtest per
`test_*`). In `pkg/api`, reuse the shared helpers in
`advice_follow_helpers_test.go` rather than writing new ones:
`adviceAssertAdvice`, `adviceAssertPhrase`, `adviceAssertGoDoc` and
`adviceAssertManifest` for the word-for-word checks, `adviceAwaitFinished` for
the pending-row wait, `adviceOnceAfter` for a one-shot hook on a tmux call,
`adviceOperatorEnds` for a human's `kill-finished`, and the small seeds beside
them.

**Naming.** `TestAdviceFollow_<ID>_<Short>`, e.g.
`TestAdviceFollow_A2_ScanUnreadableRetryLater`, with a one-line comment giving
the ID and the quoted advice (`test_<ID>_<Short>` in `advice_follow.sh`; the TS
test titles start with the ID). The ID is an area prefix and a number. The
prefixes: A spawn and reuse, B resume, C kill (and `agent-director-admin
kill-finished`), D find-missing, E pane verbs, F list, get, expire and decide
(and `agent-director-admin delete`), G config, store and migration,
H CLI-only, I MCP-only, J `install.sh`, K TS client, HO human-only pointers.
Tests that follow the same advice share its ID. IDs are numbered within the
repo: new advice takes the number after the highest one in use for its prefix
(do not fill gaps), found by grepping the existing names, e.g. for kill
`grep -rhoE 'TestAdviceFollow_C[0-9]+|test_C[0-9]+' . | sort -uV`. (The
numbering started from b.fji's advice inventory, kept with that bug's ticket.)

**Advice that does not work as written** is a product bug in the text or the
behaviour; fix whichever is wrong. Only `advice_follow.sh` has a gate for such
a test; the Go and TS literal-follow tests have none. In `advice_follow.sh`,
until the fix lands, keep the test asserting that the advice works and put
`known_broken <id> "<why>" || return` just before the step that fails. It skips
the rest of the test with "b.fji `<id>`: advice does not work as written …"
unless `AGENT_DIRECTOR_RUN_KNOWN_BROKEN_ADVICE=1` is set, which runs it so you
can see it fail. Delete the call when the bug is fixed.

**Running them.** `make test-sandbox` runs them all, the `install.sh` script
included, with any `known_broken` test in it skipped.
`make test-install-sh-advice` runs the `install.sh` script alone (it refuses to
run outside the sandbox). To run the `known_broken` tests and see them fail:

```sh
make sandbox CMD="env AGENT_DIRECTOR_RUN_KNOWN_BROKEN_ADVICE=1 bash test/install-sh/advice_follow.sh"
```

To run only some of the cases, set `ADVICE_FOLLOW_ONLY` to an extended regular
expression on the case names (`make sandbox CMD="env ADVICE_FOLLOW_ONLY=J23 bash
test/install-sh/advice_follow.sh"`); the Go test that runs the script clears it.
J23's link case, both J24 live-row cases and G8 build the previous release's
binary and store from the `v0.11.1` git tag and skip when the checkout lacks
that tag; `git fetch --tags` brings it in. No workflow runs `test/install-sh`,
so a checkout without the tag only skips those cases.

Historical builds share `test/install-sh/release-revisions.txt`: the Go
fixture accepts only its revisions, and the shell reads its `advice` row.
When adding a revision, update the sandbox image's module preload list to
cover its `go.sum`. See engineering-guide.md §10 "Unit tests" for offline
image preparation.

The tests of the install's move of AD's directory (`test/install-sh/move_*_test.go`)
build each case's old-layout install with the fixture in
`test/install-sh/move_fixture_test.go`, not by hand, and put stand-ins for
`cp`, `sqlite3`, `ps`, `lsof` and `claude` first on `PATH` instead of editing
`install.sh`. The stand-in `claude` replays the captures in
`test/install-sh/testdata/claude-mcp/`; `INDEX.tsv` marks each `synthetic` or
`captured`, and a real capture replaces a synthetic one with no test change.

## Ordinary input delivery tests

Run suites on the scheduler; use the build guide fast checks and targeted
race runs for changed packages. Test each behavior at its owning Go API/store
layer first, without repeating it at the same level. Docker covers actual
tmux/hook paths. Reuse injected clocks; do not add wall-clock sleeps.

**Covered Claude.** Test durable Message admission and Results, confirmed pair
repeats/conflicts, byte-preserved text, limits, waits and accepted order through
`pkg/api/busy_send_admission_test.go` and the `internal/store/busy_send_*`
fixtures. Reuse `apitest` busy-send seed/read helpers and `storefix` exit evidence,
not direct record edits. Exercise the shipped covered set for activation;
seed different coverage only to test deliberately different persisted facts.
State, readiness, permission and dialog boundaries hold accepted Messages;
empty text and raw-key parameter presence are malformed. Never expect a
covered send to type, parse native transcript proof or make a fallback resend.

For the owned Claude route, reuse `newWakeEnv`/`newResumedWakeEnv` in
`internal/hook/busy_send_claude_test.go`, their captured parent identities and
injected I/O. Follow the [admission and order distinction](architecture.md#busy-send-admission-and-results).
Assert one
whole prompt per wake, subsequent prompts at subsequent turn ends, stale-owner
exclusion, lost-wake delay, no delivery from reads and conservative Results.
`TestClaudeWakeDrainsBacklog` owns the 1,000-Message regression; do not duplicate
it. Lifecycle tests reuse `newKeylessEnv`, `killEnv` and the shared exit-evidence
helpers for Held carry, no startup replay and retirement after exit evidence.
Docker cases extend `busy-send-claude-wait-turn` through
`test/driver/busy-send-claude.sh` and `pane-hook.sh --stderr-pipe`; their tmux
call recorder proves no product typing, including permission recovery.

**Uncovered agents.** Native/manual tests choose an uncovered provider explicitly.
In `pkg/api`, reuse `newNativeSubmissionEnv` and `deliveryBackend` from
`sendkeys_submission_fixture_test.go`, advancing the injected clock. Keep
state, permission, dialog, readiness and unresolved-ownership refusals, manual
transport and bounded pending Codex observation. Unsupported launches retain
fallback transport without exact proof; supported but unready launches send
nothing. Do not enable native input in shared pane or relay fixtures.

Native parser tests in `internal/inputdelivery` reuse `evidenceSession`,
`evidencePersistence`, `writeEvidence` and provider records. SQLite journal
authority stays covered in `internal/inputdelivery`, store and admin migration
tests; do not recreate the retired Claude API journal fixture. Check exact new
content, session/process provenance, watermarks and late evidence, including an
older identical record in a newly discovered Codex path. Unresolved outcomes
never replay text or Enter; an empty queue is not proof. Keep
`launch_identity_regression_test.go` environment checks: no
`AGENT_DIRECTOR_*`, `TMUX` or `TMUX_PANE` reaches a version probe, while the real
launch retains its environment.

## Synthetic-regression test convention

Synthetic-regression tests re-anchor known failure-classes so they can
never silently regress. Each test class lives in its own directory under
`skills/release-agent-director/tests/synthetic-regressions/`:

```
skills/release-agent-director/tests/synthetic-regressions/
  <class-name>/
    <class>_test.go
```

Each directory is its own Go package. A separate `go.mod` is **not**
required — sibling `_test.go` files under one directory share the
same package declaration. Do not add one: `./...` skips a directory that
holds its own `go.mod`, so the test would drop out of `go test ./...`.

**Never write the shared worktree.** `go test ./...` runs every package in
parallel against one worktree, and other packages parse, compile and pack it
while a test runs. A test must never rewrite a tracked file, not even briefly
with a `t.Cleanup()` restore: another package can read it half-written (b.jct).
Copy what the test needs into `t.TempDir()` and change the copy, as
`helper-tag-replay` (a copy of the Go module) and `coverage-bun-test-fires` (a
fixture package) do. The same applies to build and install output that other
packages read: a build, install or pack the test runs writes under
`t.TempDir()` (e.g. `make release-host-binary` or `make release-binaries` with
`RELEASE_DIST_DIR`,
`pack-first.sh` with `PACK_OUTPUT_DIR`), never into the real tree's `bin/`,
`pkg/ts-bun-client/dist/` or `node_modules/`.

**Mandatory cleanup.** A test that must add untracked paths to the real tree
(a fixture a gate scans for) gives them unique names and registers a
`t.Cleanup()` that removes them before it asserts anything, so a failing test
leaves nothing behind. It holds the tree-write lock
(`.tree-write.lock` at the repo root, `syscall.Flock` with `LOCK_EX`) from
before it creates the paths until they are removed, so docker build-context
collectors such as the `coverage.docker-epic-*` gates never see the paths
appear or vanish. A test that also needs the dist-pack lock below takes that
lock first: nothing may take the dist-pack lock while holding the tree-write
lock.
`worktree-pollution` adds a path without the tree-write lock and is a known
gap. A test that reads `pkg/ts-bun-client/dist/` holds the dist-pack lock
(`agent-director-ts-bun-dist-pack.lock` under `os.TempDir()`, `LOCK_EX`), which
the `coverage.bun-test` gate holds for its whole run because it rebuilds
`dist/`. See `skills/release-agent-director/gates/README.md` "Coverage phase
(parallel)" for which processes read and which mutate under each lock.

**Skip slow tests.** Guard any test that takes more than a second with
`testing.Short()`:

```go
if testing.Short() {
    t.Skip("skipping slow regression test in short mode")
}
```

**Anchored to a known failure-class.** The test body comment and name
must reference the bee ticket (e.g. `b.n4v`, `b.b3h`, `b.6oj`,
`b.uys`) that the regression re-anchors, so a reader can trace back
to the original bug report.

## Writing Testplans

*Testplans* are the integration tests: plain-English specs that the Docker
harness (`make test-docker EPIC=<slug>`) runs. For the harness itself, see
`docs/architecture.md` "Test Harness".

### Structure

Testplans live in `tickets/testplans/`. The files are shaped like bees
tickets, but the folder is not a working bees hive: it is not registered,
so `bees` commands cannot read or write it. Write and edit the files by
hand. Each testplan is a t1 collector with a clear `harness-smoke`-style
title slug; under it are t2 cases. The on-disk layout is:

```
tickets/testplans/<bee>/<t1>/<t2>/<t2>.md
```

The driver does *not* read tier labels or statuses (the folder's `.hive` names
`Collector` / `Test case`). It finds the t1 by title
match (`title:.*<EPIC>`), then iterates t2 cases in the order from the
t1's frontmatter `children:` list.

A testplan runs automatically only once its slug is a line in
`test/docker-epics.txt`. That line is all the wiring it needs: CI's Docker
harness matrix (one job per slug on every push to `main`) and the `/release`
coverage gate both read the list through `make list-test-docker-epics`. A
pull request runs `harness-smoke` alone. Both run the shell driver, so every
listed testplan's cases must pass under `DRIVER_MODE=shell`.

### t2 case body — required sections

Each `t2.*.md` is plain English. The driver supports two modes:

- `DRIVER_MODE=shell` (default) — the driver extracts the case's fenced
  ` ```bash ` block and runs it. Pass iff exit 0.
- `DRIVER_MODE=claude` — the driver hands the case body to a Claude Code
  instance, which executes the steps and emits a `{"verdict","details"}`
  JSON object as its stop output.

Both modes consume the same body. Write the prose so a human or
driver-Claude can read it as a spec, and include a self-contained
` ```bash ` block so the shell driver can execute it without a Claude.

Suggested skeleton:

```markdown
# Test case: <one-line description>

Maps to <Epic AC #N or "Subtask <id>">.

## Setup
What state must already exist before this case runs. The DB-reset fixture
already gives you a fresh `~/.config/agent-director/state.db` and clean
`tmux` namespace — don't re-do that work.

## Steps
1. Step 1, observable.
2. Step 2, observable.
3. ...

## Pass criteria
The exact, machine-checkable signal that this case passed: exit code,
file mode, JSON shape, byte-level diff. Avoid prose hedges like
"approximately" or "should be roughly". A driver-Claude reading the
spec needs an unambiguous predicate to evaluate.

```bash
set -euo pipefail
# The shell driver runs exactly this block.
# Exit 0 → pass; any non-zero → fail.
...
```
```

### Per-case isolation

Before each t2 case, the driver runs `test/driver/db-reset.sh` which
clears `~/.config/agent-director/state.db`, kills tmux sessions matching the
`cd-` prefix, and re-creates the DB by calling `agent-director list` —
which stamps the DB at the shipped binary's **current** schema version
(a fresh DB is created directly at that version, not migrated up from
v1). Cases should rely on that clean state; never reach into a sibling
case's leftovers.

**Never hard-code the schema version a case expects.** The reset produces
whatever `internal/store/store.go`'s `schemaVersion` is today, and it
bumps on intentional schema additions. A case that asserts a literal
`user_version = 3` re-breaks on the next bump — that is exactly what turned
the harness-smoke lane red in b.m9q. Instead, derive the expected version
from the binary itself: create a throwaway reference DB
(`ref_db=$(mktemp -u)` then `agent-director list --store-path
"$ref_db"`), read its version (`/opt/driver/sql.sh "$ref_db" 'PRAGMA
user_version'`), and compare the case's DB against that. If you
*want* to test isolation (as the harness-smoke `smoke-2` + `smoke-3` pair
does), structure it as two paired cases under the same t1: A creates
state, B asserts the state is gone.

### Reading and writing a store: `/opt/driver/sql.sh`

Every `sqlite3` command in a case runs as `/opt/driver/sql.sh`, never a
bare `sqlite3`. This covers reads and writes, and `state.db` or any other
database (such as the reference DB above). `sql.sh` is the `sqlite3` shell
with a busy timeout. It takes the same arguments and stdin, and its output
and exit status are sqlite3's own:

```bash
token="$(/opt/driver/sql.sh -readonly "$HOME/.config/agent-director/state.db" \
    "SELECT request_token FROM permission_requests
     WHERE instance_id = '$id' AND decision IS NULL;")"
```

Why: a bare `sqlite3` waits 0 ms for a lock. In WAL mode a reader is
normally not blocked by a writer, but it gets SQLITE_BUSY while another
connection briefly holds the database's exclusive locks: when an exiting
agent-director process's last connection checkpoints and removes the
`-wal`/`-shm` files, and when the next opener rebuilds the WAL index. A
bare `sqlite3` that opens the store then fails at once with `Error: in
prepare, database is locked (5)` and exit 5, and under `set -e` the case
ends. A case that reads the store just after one agent-director process
exits and as another starts (a verb, then a hook typed into the pane) can
open in exactly that window (b.ai5: relay-3 failed 1 run in 6).
agent-director's own connections wait up to `[store] busy_timeout_ms`,
10 s by default (`openDB` in `internal/store/store.go`); `sql.sh` waits up
to 5000 ms. To change its
wait, set `SQL_BUSY_TIMEOUT_MS` (whole milliseconds) on the
`make test-docker` command line:
`make test-docker EPIC=<slug> SQL_BUSY_TIMEOUT_MS=10000`.

`TestNoBareSqlite3InCasesOrDriver` (`test/driver-scripts/`, run by
`make test-sandbox`) fails on any line of a `bash`, `sh` or `shell` block
under `tickets/testplans/` that names `sqlite3` anywhere but a full-line
comment. That includes a path such as `/usr/bin/sqlite3`, a `sqlite3`
inside a quoted string and a trailing comment. Prose outside the block may
still say "read it with `sqlite3`": the driver-Claude's prompt tells it to
run `sql.sh`.

### Adding a testplan

1. Create the t1 collector by hand at
   `tickets/testplans/b.75s/<t1-id>/<t1-id>.md`. Pick an unused id of the
   form `t1.75s.<2 chars>`. Copy the frontmatter of an existing t1 there:
   `id`, `type: t1`, a `title` that includes the slug
   (`Epic N — <slug> testplan`), `parent: b.75s`, and a `children:` list.
2. Add each t2 case at `<t1-id>/<t2-id>/<t2-id>.md`, with id
   `t2.75s.<t1 chars>.<2 chars>`, `type: t2` and `parent: <t1-id>`, and
   list its id under the t1's `children:`. Order matters: the `children:`
   list controls execution order.
3. Add the slug as a line of `test/docker-epics.txt`, and commit
   `tickets/testplans/...` with the change it tests.
4. Run it as docs/engineering-guide.md "Integration tests" says:
   `make test-docker EPIC=<slug>` exits 0 with one `{"status":"pass"}`
   line per case.
