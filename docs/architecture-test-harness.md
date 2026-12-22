# Architecture test harness

Reusable test fixtures and their required use.

Tests that change process-wide overrides must run serially and restore them
with `t.Cleanup`.
Child helpers set their own lease-directory override when one is needed.

## CLI reads in Docker cases (reusable driver helper)

`test/driver/ad-read.sh` supplies the harness's shared CLI read boundary.

**Must use:** every `get`, `status`, `get-many`, `list`, `get-delivery` and
`get-force` call in a case or driver helper runs through `ad-read.sh VERB ...`,
including polls, diagnostics and reference-store initialization. Testplan commands use
`/opt/driver/ad-read.sh`; driver files, including JavaScript and Python,
resolve it beside themselves. Helpers that source a shared setup
(`busy-send-claude.sh`, `cursor-owned-launch.sh` or `resume-from.sh`) use the
`$ad_read` it sets,
so checkout and installed layouts both work.

The [caller contract](caller-contract.md#bounded-recovery-on-state-reads)
allows store reads to return `ErrStoreBusy` with no result. The helper retries
only a failed call whose last stderr line beginning `{` has
`err_name: ErrStoreBusy`. Retries are immediate, without sleeps.
Success or any other error returns immediately.

It gives up only after both at least 3 attempts and `AD_READ_BUSY_SECONDS`
seconds (default 10) have elapsed. The setting accepts nonnegative whole
seconds; 0 keeps the three-attempt minimum. The bound allows one extra second
for whole-second timing, and never interrupts a call in progress. An invalid
`AD_READ_BUSY_SECONDS` exits 2 before agent-director runs. Other or missing
verbs print usage and exit 2 before agent-director runs.

Arguments pass through unchanged to the `agent-director` on PATH; cases
selecting an installed binary prepend its directory to PATH. Stdout, final
stderr and exit status are the last call's, verbatim. Only if it retried,
one stderr line precedes the last call's output:
`ad-read: retried N ErrStoreBusy refusals; first: <envelope>`.
`N` is attempts minus one; the first refusal's envelope is copied verbatim.
Error assertions parse the last line beginning `{`, not all stderr.

`TestNoBareReadVerbsInCasesOrDriver` in `test/driver-scripts/sqlite_guard_test.go`
enforces this boundary for shell calls in cases and driver scripts and literal
CLI process calls in JS/Python drivers and testplan `python`, `js`, `ts` and
`mjs` fences. Dynamic commands still need review. See the
[driver-script tests](architecture.md#store-access-from-a-case-sqlsh-reusable-driver-helper)
for behavioral coverage. The guard runs in `make test-sandbox`; alone inside
the isolated job described in docs/engineering-guide.md §10 "Build and test commands":
`go test ./test/driver-scripts/ -run '^TestNoBareReadVerbsInCasesOrDriver$' -count=1`.

## Zero-wait execution budget views (reusable test fixtures)

- Public Client tests MUST reuse the 30 s incidental zero-wait default for `Get`, `GetMany`, `List`, `Status` and `GetPermission` in the `pkg/api` test binary; normal builds use production timing.
  Production-timing pins MUST call [`api.SetImmediateWorkBudgetForTest(c, 0)`](../pkg/api/export_test.go) before any work; see its configure/restore rules and [`readStore`](../pkg/api/client.go).
- Direct-Store tests in `pkg/api` whose zero-wait time is incidental MUST read through [`readStoreForTest(owner)`](../pkg/api/get_test.go) or the fixture's [`reads()`](../pkg/api/kill_fixture_test.go); production-timing or contention pins MUST read through the owner.
  Each call returns a fresh borrowed view: never `Close` it or cache it across `store.ObserveSQLiteForTest` installation or stop; owners keep `Close` and observers.
- Direct-Store tests in `internal/store` whose zero-wait execution time is incidental MUST follow [Store test operation budgets](#store-test-operation-budgets-reusable-test-fixture) and the [`Store.WithImmediateWorkBudgetForTest(d)`](../internal/store/lockwait.go) doc comment's ownership rules.

Collection-execution pins MUST still assert that the SQL context keeps only the caller's deadline, if any.

## Cursor controller fixtures (reusable test fixtures)

Configured, post-bootstrap and load fixtures MUST reuse `observeController` in
`internal/cursorhost/session_fixture_linux_test.go` to compose caller hooks and
retain first-deadline snapshots, repeat/alias witnesses and the primary
pre-cleanup controller result and time. Protected phase-entry control tests
retain Sync-entry and Run completion and MUST reuse `checkCancellationDeadline`
for exact policy and the first matching `input_control.consumed_at` anchor;
never renew the deadline at checkpoint or release. Startup-guidance supervision
paths that can expire before writing that record use `checkCancellationSelection`
for the same policy and repeat checks, without claiming protected control evidence.

Future tests MUST reuse `checkControllerTimeout`/`controllerOutcome` for primary
results and `guidanceDeadline` in `session_guidance_linux_test.go` for the MCP
registration deadline. Final `Run` waits use
`testWaitBudget(cursorProgressWatchdog)` only as progress guards; deadline claims
come from retained hook evidence, not wall-clock bounds around cleanup.

## Executable writers (reusable test fixture)

Use `execfix.WriteFile` (`internal/testsupport/execfix/write.go`) to write executable
fixtures: it holds ForkLock through close to prevent ETXTBSY from sibling forks.
The leaf packages `codexfix` and `droidfix` keep equivalent locks locally.
`codexfix` imports no test-support package and retains its existing TOML/UUID
dependencies; `droidfix` is standard-library-only.

## Droid settings and refusals (reusable test fixtures)

Use temporary homes, isolated configuration and synthetic captures. Never
read host settings or dump the process environment. See the
[fake Droid program and Guard](architecture.md#droidfix-the-fake-droid-program-reusable-test-fixture).

**Go** ([`droidfix`](../internal/testsupport/droidfix/droidfix.go))

- API [spawn and reuse](../pkg/api/spawn_reuse_launch_test.go),
  [make-template](../pkg/api/make_template_agent_test.go) and
  [CLI/MCP parity](../cmd/agent-director/envelope_parity_test.go) tests must
  use `droidfix.SettingRefusals`. The table pairs rejected arguments, values
  and models with independently defined errors. Extend it for new cases.
  Only `Save` rows apply to make-template.
- [API refusal tests](../pkg/api/spawn_agent_test.go), including
  [advice checks](../pkg/api/advice_follow_agent_test.go), and
  [CLI/MCP parity tests](../cmd/agent-director/envelope_parity_test.go)
  must use `(*droidfix.SettingRefusal).DisclosesInput` to scan all output
  for `PRIVATE_` markers and model IDs from the Template and call. Join
  separate streams, replies and logs with newlines so adjacent text cannot
  hide a standalone `auto`. A nil row checks only markers.
- [API reuse fixtures](../pkg/api/spawn_reuse_fixture_test.go) and CLI/MCP
  parity tests must use `droidfix.SeedOverlay` to write the prior launch's
  private overlay. It returns the path so tests can check that refused
  reuse leaves the file intact.
- API tests comparing overlays and checker inputs across launches must use
  `(*droidfix.Program).CallsFrom`. It reads recorded calls from a zero-based
  index without rereading earlier inputs.

**TypeScript** ([smoke helpers](../pkg/ts-bun-client/test/internal/helper.ts)
for [spawn and reuse](../pkg/ts-bun-client/test/smoke/spawn.test.ts)
and [make-template](../pkg/ts-bun-client/test/smoke/make-template.test.ts))

- Both suites must use `configureDroidRules` to seed the Guard's Path List
  and configuration in `withTempHome`. Supply a Rule Set only for tests
  that need the native rules check.
- Spawn tests and `badSettingTemplates` must use `settingRefusal`. It
  independently defines the expected `ErrAgentSettingRefused` class,
  description and details for the four setting/reason pairs. Make-template
  tests get these expectations through `badSettingTemplates`.
- Both suites must use `badSettingTemplates` to check that malformed settings
  and unknown values cause the same refusal on save and on spawn or reuse
  with a hand-edited Template.
- Both suites must use `expectPaneOnlyRefusal` to check the class, verb
  (`spawn` for reuse), error name, details, expected description when supplied
  and message format. It also checks that no planted private value appears
  in the message.

## Codex goal-query and mixed-reader fixtures (reusable test fixtures)

### Goal queries

Tests must reuse `codexfix.NewGoalProgram(t, mode, status)` and
`GoalProgram.Observations(t)` for recorded requests, environment and process
identity. `internal/testsupport/codexfix/appserver.go` wraps the shared
stand-in with `goal_proxy.py` for protocol and exit faults; it creates no
provider database.

Cleanup-refusal tests must reuse `runCodexGoalWithRunner` in `internal/spawn`
to inject a cleanup failure per call without leaving helper processes behind
or replacing the production runner globally.

### Mixed readers

Tests must reuse `codexfix.BaseLaunch` / `DecodeBaseLaunch` from
`internal/testsupport/codexfix/base_launch.go` for the frozen strict
native-launch wire contract, including nested unknown-member and trailing-input
rejection. Keep it independent of candidate types.
`apitest.ReadInputLaunchRecord` (`pkg/api/apitest/input_record.go`) supplies
actual persisted bytes without a candidate decode; do not simulate
compatibility by round-tripping current types.

### Adapter-capable test processes

In-process pinned-resume tests must supply a built AD CLI through
`launchenv.SetAdapterExecutableForTest`, using `internal/testsupport/clibuild.Build`.
Restore the override without overlapping other tests. Do not register a test
binary as the AD CLI; it cannot dispatch the private launch protocol.
The shared builder sets `CGO_ENABLED=0` only for the CLI child build, leaving
the parent test's race instrumentation unchanged. Linux adapter tests must
verify that the resulting ELF has no `PT_INTERP`; a build flag alone does not
prove the artifact's linkage.

Capture/refusal tests must reuse `clibuild.StartupImages(t)` from
`internal/testsupport/clibuild/interpreter.go` for the built CLI control and
unreadable, non-ELF, truncated-ELF and Linux `PT_INTERP` variants. Its
`PT_INTERP` copy is metadata-only, not a runnable dynamically linked image,
and must never be executed. Do not execute the other refusal variants either.

### Synthetic Codex goal responses

TypeScript and Docker goal-query fixtures must use `seed-codex-goal` from
`test/smoke/ts-helper`, available at `/work/source/bin/ts-helper` in Docker.
The caller supplies the isolated home, passes the returned response path as
`AD_CODEX_GOAL_FILE` to the shared stand-in, and owns cleanup. No Codex SQL
schema or live database is used.

| Subcommand | Required flags | Result |
| --- | --- | --- |
| `seed-codex-goal` | `--codex-home` (absolute caller-owned temporary home), `--thread-id` (canonical UUID), `--status` (`active`, `paused`, `blocked`, `usageLimited`, `budgetLimited`, `complete`, or `none` for a null goal); no positional arguments | `{"path": ".../ad-stand-in-goal.json"}` |

## Busy-send helper lease fixtures (reusable real-process fixture)

**Must use:** reuse these fixtures and seams rather than duplicating them.

| Fixture or seam | Source | Reuse purpose and safety |
|---|---|---|
| `startLeaseChild` | `internal/store/busy_send_leases_linux_test.go` | Real-process lease, publication and GC tests through `HoldBusySendHelperLeaseForTest`; parent kills/reaps the taker and owns optional exec-child pipes. |
| `holdNamespaceLease` | `internal/adminapi/forget_pid_namespace_leases_test.go` | Real/check-only repair tests with `namespaceRepairRows`, `namespaceProcessRows`, `treeState` and namespace readers; holds a production lease without opening SQLite. |
| `holdExitLease` | `pkg/api/busy_send_exit_lease_test.go` | API lifecycle held/released tests via `holdBusyResource`'s `helper-lease` kind; uses real locks and causal child release/reaping. |
| `unknownExitLease` | `pkg/api/busy_send_exit_lease_test.go` | API lifecycle unknown-evidence guards; creates malformed final evidence for the exact helper identity and verifies unknown through the real probe. |
| `leaseIssueObserver` | `internal/hook/busy_send_claude_lease_linux_test.go` | Hook acquisition-order tests with `newWakeEnv`; probes the exact helper lease before delegating its real issue commit. |
| `kpLeaseStore`, `keylessLeaseHelpers` | `pkg/api/busy_send_exit_lease_budget_test.go` | Extend `kpEnv` for pause lease tests, preserving real scope/tombstone calls and two gone helpers across Launches. |
| `AssertBusySendLeaseMaintenanceForTest` | `internal/store/busy_send_leases_maintenance_linux_test.go` | Linux `TrailMark`/`trailEventsSince` bridge without an `instance_id` filter; asserts silence or one fixed-field maintenance event. |
| `SetBusySendLeaseDirectoryForTest` | `internal/store/busy_send_leases.go` | Isolated lease I/O; path/alias and source-store snapshot tests instead use physical routing under isolated stores so the override cannot mask the path. |
| `SetBusySendLeaseGCBeforeIdentityCheckForTest` | `internal/store/busy_send_leases.go` | Deterministic GC races after exclusive flock and before the inode check. |
| `BusySendHelperLeaseTempPathForTest` | `internal/store/busy_send_leases.go` | Reserved temporary names for GC tests, without creating files. |
| `SetBusySendLeaseBeforePublishForTest` | `internal/store/busy_send_leases.go` | Observe take/tombstone publication before temporary-file creation for cancellation and competing-entry tests. Install it after acquisition to observe only tombstones. Tombstones skipped for an existing final entry or a deadline never reach it. |

Do not add timing races or another subprocess launcher.

## Namespace repair seams (reusable test fixtures)

**Must use:** reuse these seams; production keeps their defaults.

| Seam | Source | Reuse purpose and safety |
|---|---|---|
| `adminapi.SetPIDNamespaceReadersForTest` | `internal/adminapi/pid_namespace_scan.go` | Namespace-repair boundary tests' own-namespace reader and inventory; do not invent another process inventory seam. |
| `SetPIDNamespaceProcRootForTest` | `internal/adminapi/pid_namespace_scan.go` | Scanner tests with a fabricated proc tree. |
| `SetPIDNamespaceSelfUIDForTest` | `internal/adminapi/pid_namespace_scan.go` | Other-user scanner cases without `chown`. |

Check-only snapshot tests hold no source descriptor in the capture process;
use a child administrator when the parent retains a source connection.

## Historical store and relay-off fixtures (reusable test fixtures)

**Must reuse:** `historicalStoreDriver` in `internal/store/notes_test.go`
builds a pinned revision with selected test-only overlays, or uses the named
driver override. `notesHistoricalDriver` retains its Notes revision and
overlay; relay-off tests use the same builder with the common
`busy_send_mixed_version_test.go` protocol and `relay_off_mixed_driver_test.go`
extension. The protocol checks the exact historical commit. Keep feature
operations in their overlay so older baselines need no unsupported API.

Relay-off record checks must reuse `wantOffRecords` in
`internal/store/relay_off_prompts_test.go`: it checks source records and
globally rejects orphan precision companions. `wantOffAbsent` checks both
feature tables are absent. Reuse these oracles for proof, terminal,
earlier-launch and spawn-deletion coverage rather than adding cleanup SQL.

## Store lifecycle fixtures (reusable test fixtures)

**Must use:** reuse these seeders for their stated synthetic cases.

### Store write timing

**Must use:** diagnostic phase tests reuse `store.WithWriteTimingClockForTest`
(`internal/store/write_timing.go`), including cross-package gateway tests.
It changes diagnostic measurements only, never SQL deadlines or hook policy
time. Use the existing SQLite observers and causal barriers for contention,
restoration and disposal checks; do not replace them with timing sleeps.

### Legacy ended evidence

`seedLegacyEndedStateEvidence` (`internal/store/migration_fixtures_test.go`)
models a historical terminal writer retaining optional evidence from real
APIs: it changes only the raw state and confirmation value to `ended`.
It never synthesizes a compaction member; restore tests establish the hold
first and check that the prior lifecycle evidence is applicable.

### Raw lifecycle snapshots

`SeedRawLifecycleState` (`internal/testsupport/storefix/lifecycle.go`) changes
only a fixture row's raw lifecycle state, without a hook, evidence rebuild,
launch-end cleanup or Held-wait refresh. Use it for deliberately inconsistent
lifecycle snapshots retaining independently established delivery metadata;
tests of real lifecycle effects use the guarded writers instead.

### Source write exclusion

**Must use:** `storefix.ProtectResumeSourceWrites(t, dbPath, instanceID)`
(`internal/testsupport/storefix/lifecycle.go`) for store/API adoption tests
that must reject Source-owned writes, including equal-value writes. Install
it once after seeding the Source and lazy Notes table. It owns the table list,
ownership joins and INSERT/UPDATE/DELETE triggers on the temporary database,
across connections, allowing only derived family-column updates. Setup closes
its connection; it is not a second store implementation. Store
`protectResumeSource` and API `protectResumeSourceWrites` wrap it.

### Frozen resume claims and faults

**Must use:** store tests reuse `resumeClaim` / `v5Store.examineResume`
(`internal/store/resume_move_test.go`) to freeze Target and Source snapshots
and separate exit proofs before competing claims. `resumeClaim.prior`
(`resume_restore_test.go`) captures original Target values, adding the nullable
session/path only for adoption. `v5Store.failResumeSQL`
(`store_errors_test.go`) injects a real scoped driver failure after the Target
update, distinguishing Source reads from Target reads. `moveSpec` supports
independently absent session/path; `endedBusySendInbox` accepts extra seed
options. API seeders and delegation seams remain registered in the existing
[resume fixture inventory](architecture.md#pkgapi-resume-fixture-package-internal-test-fixture).

## Failed-create tmux wrapper (reusable test fixture)

**Must use:** future Docker cases needing a restore-eligible create failure
reuse `test/driver/fail-create-tmux/tmux`. Select it only for the invoking AD
command with `PATH=/opt/driver/fail-create-tmux:/opt/driver/stand-in-claude:$PATH`
and required `FAIL_CREATE_RECEIPT` naming a case-owned output file.

A `new-session` argument before `--` appends exactly `new-session\n` to the
receipt, writes harmless unrecognized `fixture injected create fault` to
stderr, leaves stdout empty and exits 71 promptly. Every other call forwards
unchanged through `exec /usr/bin/tmux`. Controls stay outside the stripped
`AGENT_DIRECTOR_` namespace. The receipt proves this create boundary was reached
and failed determinately (`CreateFailed / ErrTmuxSessionCreate`), rather than
timing out or creating an agent that exits before SessionStart. Restore
assertions must still verify the applied outcome. Existing
[delay/early-hook and lifecycle driver fixtures](architecture.md#docker-lifecycle-seed-fixture)
retain their separate purposes.

## Resume From driver fixture (reusable test fixture)

**Must use:** Docker Resume From cases source `test/driver/resume-from.sh` for
their launch, hook, lifecycle and snapshot helpers rather than define their
own; each case keeps its private folder, IDs, trap, setup and assertions. See
[`resume-from.sh`](architecture.md#resume-from-cases-resume-fromsh-reusable-driver-helper).

## Store busy-send inbox fixtures (reusable test fixtures)

**Must use:** reuse this assembly for store-test inboxes.

Store tests assemble inboxes through `newBusySendInbox` /
`newBusySendInboxWithCapabilities` in `internal/store/busy_send_claim_test.go`.
Their shared `newBusySendInboxSeeded` forwards `SpawnOption` values through
`admissionAgentSeeded` in `busy_send_admission_test.go` to `apitest.SeedSpawn`;
nil options retain the ordinary NULL pane-start default. `newCompactionInbox`
in `busy_send_compaction_test.go` supplies `WithLaunchIdentity` for direct
hold APIs, and `compactionGate` asserts the recorded PID/start/token/session
without repairing the row.

## Store test operation budgets (reusable test fixture)

External store tests must reuse `newV5Store` in
`internal/store/spawn_v5_read_test.go`. Its `s` view gives incidental bounded
zero-wait work 30 seconds; only `owner` controls `Close`. Subjects whose result
depends on the operation deadline or commit-outcome classification must restore
the production budget with `WithImmediateWorkBudgetForTest(0)` before installing
observers.

For incidental work on independently opened handles, use
`WithImmediateWorkBudgetForTest(30 * time.Second)` at the operation, after any
observer replaces the pool. See
[budget-view semantics](architecture.md#store-zero-wait-test-budget).
