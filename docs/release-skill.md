# release-agent-director skill

## Overview

The `/release` skill is an LLM-driven release pipeline for `agent-director`. It
discovers every test surface, cross-compiles the six release binaries
(`agent-director` and the operator tool `agent-director-admin` for each of the
three platforms), packs and
install-verifies the npm tarball, generates release notes, and — once every gate
passes — executes the irreversible publish sequence (npm publish, git tag push,
GitHub Release create, fast-forward `main`, delete remote release branch).

Use `/release` any time you want to cut a new version of agent-director. Its
primary purpose is a **pre-publish gate**: it catches authentication gaps,
version collisions, source-of-truth violations, and build-config drift before
anything escapes to npm or GitHub. The pipeline halts on first failure and always
writes a machine-readable run report, so failed runs are inspectable.

**How releases run here.** agent-director's own releases follow the
maintainers' release process, which wins where this doc differs: it uses this skill
in dry-run mode only, to prepare a candidate, and publishes without the
publish phase.

---

## Invocation

```
/release patch    # X.Y.Z → X.Y.(Z+1)
/release minor    # X.Y.Z → X.(Y+1).0
/release major    # X.Y.Z → (X+1).0.0
```

The bump kind must be one of `patch`, `minor`, or `major`. Explicit version
numbers are not accepted; the target version is derived automatically from the
current version in `pkg/ts-bun-client/package.json`.

---

## Modes

**Dry-run (default)** — every gate runs, every artifact is built (binaries,
tarball, release-notes preview) locally, nothing is published. Zero side effects
on GitHub or npm. This is the safe default for checking release readiness.

**`--release`** — identical flow, but the publish phase is live and irreversible:
pushes the git tag, creates the GitHub Release, runs `npm publish`,
fast-forwards `main`, and deletes the remote release branch.

---

## Box kits

Package an unpublished candidate for a box from inside the repository:

```sh
bash skills/release-agent-director/prepare-box-kit.sh <full-candidate-commit> <stamped-binaries-dir> <candidate.tgz> <new-kit-dir>
```

The binaries directory must contain all six release binaries. The tool copies
those bytes and the supplied tarball without rebuilding or executing them. It
takes `install.sh` and all five `schedule/` files from the candidate commit with
`git archive`, placing them beside each other in the new kit directory. Missing
inputs or an existing output path are refused before a kit is published.

`SHA256SUMS` covers every payload file, including the installer and schedule
files. Before installing, run `sha256sum -c SHA256SUMS` in the kit directory
(or `shasum -a 256 -c SHA256SUMS` on macOS). Run the kit's installer as a file
so it uses the local schedule without fetching. Verify the supplied binaries'
version and commit in the isolated release checks; the assembler reads files
and Git objects only and may run on the host.

---

## Preflight gates

All 12 gates run before any mutation. Each gate exits 0 on pass (silent) or
exits non-zero and emits one or more SR-14 JSON diagnostics to stderr on
failure. The pipeline halts at the first failure.

| Gate name | What it checks | Common cause of failure | Corrective hint |
|---|---|---|---|
| `preflight.gh-auth` | `gh auth status` exits 0 — the GitHub CLI is authenticated | Not logged in, or token expired | Run `gh auth login` |
| `preflight.npm-token-present` | `$NPM_TOKEN` env var is set and non-empty | Variable not exported in the shell | `export NPM_TOKEN=<your-token>` before invoking `/release` |
| `preflight.npm-whoami` | `npm whoami` exits 0 — the token is valid against the registry | Token expired or revoked | Generate a new npm token and update `NPM_TOKEN` |
| `preflight.worktree-clean` | No modified, staged, or untracked files (`git status --porcelain` empty) | Uncommitted work left over | Commit, stash, or discard the dirty files |
| `preflight.main-synced` | Current branch is `main` and local is exactly in sync with `origin/main` | On a feature branch, or local `main` is ahead/behind/diverged | `git checkout main && git pull --ff-only origin main` |
| `preflight.version-novelty-tag` | `v<target>` does not already exist as a remote git tag | Version was already tagged | Bump to a version not yet tagged on origin |
| `preflight.version-novelty-release` | No GitHub Release for `v<target>` exists | Release was already published on GitHub | Bump the version to one without an existing release |
| `preflight.version-novelty-npm` | `agent-director@<target>` is not yet published on npm | Version already published; npm will reject a re-publish | Bump to a semver value not present on npm |
| `preflight.version-novelty-bump-strict` | Computed target version (`source + bump_kind`) is strictly greater than the latest `vX.Y.Z` git tag | `package.json` version wasn't updated after the previous release, making the computed target stale | Ensure `pkg/ts-bun-client/package.json` reflects the current unreleased version before invoking |
| `preflight.invariant-source-of-truth` | No stray version sites — delegates to `pkg/ts-bun-client/scripts/check-source-of-truth.ts` (SR-16) | A version constant was hard-coded in a file other than the single source-of-truth | Fix every SR-16 violation reported in the preceding JSON lines |
| `preflight.invariant-supported-platforms` | The `release-binaries` Makefile target compiles exactly `linux/amd64`, `linux/arm64`, `darwin/arm64` — no more, no less | Someone edited the Makefile target list | Restore the Makefile `release-binaries` target to the canonical three platforms |
| `preflight.invariant-no-custom-build-tags` | Every `//go:build` identifier is a defined Go toolchain constraint (known OS/arch, `cgo`, `unix`, `ignore`, `go1.N[.M]`, `race`/`msan`/`asan`, `gc`/`gccgo`, `boringcrypto`, or an exact Go 1.27.3 experiment or architecture feature tag); recognized prefixes alone do not permit invented names | A custom build tag (e.g., `integration`, `amd64.integration`, `goexperiment.integration`) was added during development | Remove or replace non-standard identifiers; only defined Go toolchain constraints are permitted |

---

## Diagnostic shape

When a gate fails it emits one or more **SR-14** JSON objects to stderr, one per
line. The orchestrator captures stderr, parses these lines, and accumulates them
in the run report.

```json
{
  "gate": "<stable-gate-name>",
  "offending_file_or_artifact": "<path or null>",
  "description": "<human-readable explanation>",
  "corrective_action": "<concrete suggestion for the operator>"
}
```

| Field | Type | Description |
|---|---|---|
| `gate` | string | Stable dotted name (`phase.specific-check`). Greppable across logs. |
| `offending_file_or_artifact` | string \| null | Path or artifact identifier relevant to the failure; `null` when there is no single file to blame. |
| `description` | string | Human-readable explanation of what went wrong. |
| `corrective_action` | string | Concrete step the operator should take to resolve the failure. |

**Example** (worktree-clean failure):

```json
{
  "gate": "preflight.worktree-clean",
  "offending_file_or_artifact": "dist/agent-director",
  "description": "working tree has uncommitted changes: 3 file(s) (first: dist/agent-director)",
  "corrective_action": "Commit, stash, or discard before retrying."
}
```

Gate scripts produce diagnostics via
`skills/release-agent-director/gates/lib/emit-diagnostic.sh`, which builds each
object with `jq` and writes it as one compact line. Every field is escaped as
JSON requires, control characters such as TAB and CR included, so a field may
carry raw command output. The description reaches `jq` on stdin, so it may be
any size. Hand-rolling JSON in gate scripts is prohibited; the test
`TestNoHandRolledDiagnosticJSON` fails on any gate script that `printf`s a
`{"gate"` line. The publish phase's extended diagnostics (such as
`upstream_response_verbatim`) come from the publish orchestrator's own `jq`
builder, `emit_publish_diagnostic`, which keeps the same contract: one compact
line per diagnostic, and the offending path, description, corrective action and
upstream response all reach `jq` on stdin, so none of them has a size limit.

---

## Run report

On every invocation the release runner writes a **SR-15** report,
`release-report.json`. The finalize writer (`write-report.sh`) always writes to
`skills/release-agent-director/dist/` beside the scripts that ran, regardless
of cwd. The publish orchestrator writes to `RELEASE_REPORT_DIR`, defaulting to
that same directory (see
[Release-gate isolation env vars](#release-gate-isolation-env-vars)). This is
the canonical artifact for post-run inspection, CI upload, and audit trail.

```json
{
  "invocation_timestamp": "<ISO-8601>",
  "mode": "dry-run | release",
  "bump_kind": "patch | minor | major",
  "source_version": "<X.Y.Z>",
  "target_version": "<X.Y.Z>",
  "phases": [
    {
      "name": "<phase-name>",
      "outcome": "passed | failed | skipped",
      "started_at": "<ISO-8601>",
      "elapsed_ms": 0,
      "sub_checks": [
        {
          "name": "<check-name>",
          "outcome": "passed | failed | skipped",
          "diagnostic": "<SR-14 payload or null>"
        }
      ]
    }
  ],
  "publish_substeps": [],
  "diagnostics": [],
  "elapsed_seconds": 0
}
```

The report is written by
`skills/release-agent-director/gates/finalize/write-report.sh`. It takes the
phases and diagnostics arrays as paths of files holding them, never as inline
JSON, so they may be any size. See the inline comments in that file for the
full positional argument contract.

---

## Subsequent phases

The following phases run after preflight (in order). Each is more consequential
than the last; the pipeline halts on any failure.

**`branch-and-bump`** — Creates a `release/vX.Y.Z` branch off `main`,
bumps the version in `pkg/ts-bun-client/package.json`, and commits the bump.
This is the first mutation in the pipeline.

- Creates an isolated git worktree at `.release-work/release-v<target>/` rooted at the `origin/main` HEAD that preflight just verified.
- A single commit edits only `pkg/ts-bun-client/package.json`'s `version` field (the rest of the file's whitespace is preserved by surgical sed).
- Branch name: `release/v<target>`. Commit message: `chore: release v<target>`.
- On any later failure the worktree + branch stay on disk per SR-13.2 — operators can inspect or re-run.
- Gate names: `branch.worktree-create`, `branch.bump-commit`.
- Subprocess: `skills/release-agent-director/gates/branch/create-release-worktree.sh <target-version>`.

**`coverage`** — Discovers and runs every test surface in the repo.
Sibling sub-checks run in parallel (SR-1.4); a failing sub-check does NOT
cancel siblings (SR-6.5). All outcomes land in the run report's
`coverage.sub_checks` array; the phase outcome is `failed` if any sub-check
failed, `passed` otherwise.

- Gate names:
  - `coverage.go-root` — `go test ./... -race -count=1 -timeout 90m` at the worktree root. On failure, inspect the diagnostic's test summary and saved full log; see [Go root failure logs](../skills/release-agent-director/gates/README.md#go-root-failure-logs).
  - `coverage.go-consumer-dryrun` — `go test ./... -race -count=1` inside `tools/consumer-dryrun/`.
  - `coverage.bun-test` — `bun install --frozen-lockfile && bun run build && bun test` under `pkg/ts-bun-client/`.
  - `coverage.bun-extra-scripts` — auto-discovers package.json scripts matching `^(smoke|envelope-diff|test:.*)$` and runs each as `coverage.bun-script-<name>`. Adding a new script with that naming triggers it on the next run; no skill code change required.
  - `coverage.docker-epic-<slug>` — one per slug enumerated by `make list-test-docker-epics`. Empty set is a release blocker (SR-19.3).
- Subprocess directory: `skills/release-agent-director/gates/coverage/`.
- Parallel runner: `skills/release-agent-director/gates/lib/run-parallel.sh` consumes a gates-config.json and emits the consolidated outcome JSON.

## Docker harness EPIC enumeration

The coverage phase discovers the Docker harness EPIC set programmatically via:

```bash
make list-test-docker-epics
```

This prints one EPIC slug per line on stdout and exits zero on success. If the
source file (`test/docker-epics.txt`) is missing or lists no slug (its `grep`
then selects no line), the target exits non-zero. The caller (the /release
skill's coverage gate) treats an empty output set as a release-blocker — a
release that doesn't exercise any Docker EPICs is not a complete pre-publish
run.

The `docker-epics` job of `.github/workflows/integration.yml` reads the same
list through the same target to build its one-job-per-slug CI matrix, and
fails the same way on an empty list. So CI after a merge to `main` and a
release run the same groups; a pull request runs `harness-smoke` only. See
`docs/architecture.md` "CI lane".

Each slug can be invoked individually via `make test-docker EPIC=<slug>` to
run that EPIC's testplan in the harness container.

### Cross-compile phase (`compile.<plat>`)
- The Makefile's `release-binaries` recipe loops over linux/amd64, linux/arm64, darwin/arm64 (the SR-7.1 release target set; verified by the preflight invariant gate) and builds both binaries for each: `dist/agent-director-<os>-<arch>` and `dist/agent-director-admin-<os>-<arch>`, six in all.
- Each binary is stamped with the target version via `-X $(VERSION_PKG).Version=<target>` ldflags. `cross-compile.sh` reads the target version from `pkg/ts-bun-client/package.json` via `jq` and exports it as `AGENT_DIRECTOR_BUILD_VERSION` before invoking `make release-binaries`; a caller-supplied `AGENT_DIRECTOR_BUILD_VERSION` is honored without overwrite.
- The gate `compile.<plat>` produces one sub-check per binary: compile.linux-amd64, compile.linux-arm64, compile.darwin-arm64 for `agent-director`, and compile.admin-linux-amd64, compile.admin-linux-arm64, compile.admin-darwin-arm64 for `agent-director-admin`.
- SR-7.2: No Go source file may carry a literal release-version constant. The `compile.no-literal-version-constant` gate enforces this — `internal/version/version.go`'s `var Version = "dev"` is the only allowed default; anything matching a SemVer literal fires the gate.
- Subprocess: `skills/release-agent-director/gates/compile/cross-compile.sh`.
- `compile.darwin-arm64.lc-uuid` and `compile.admin-darwin-arm64.lc-uuid` run next, on the darwin binaries `cross-compile.sh` just built (same `RELEASE_DIST_DIR`): each fails unless its binary has an `LC_UUID` load command, because macOS 26's dyld refuses to load a binary without one. Go's linker writes it for darwin by default from Go 1.24; releases v0.8.0 to v0.17.7, built with Go 1.22, lack it (b.jh2). The gate reads the load commands with `tools/check-lcuuid` (Go's `debug/macho`), which it builds into a temp dir; each sub-check's `detail` is the checker's line, with the `LC_UUID` and the minimum macOS. Subprocess: `skills/release-agent-director/gates/compile/darwin-lc-uuid.sh`.

### Smoke phase (`smoke.<plat>.<check>`)
- Three sub-checks per binary, for all six (an `agent-director-admin` binary's `<plat>` carries an `admin-` prefix, e.g. `smoke.admin-linux-amd64.magic-bytes`):
  - `smoke.<plat>.magic-bytes` — first 4 bytes match ELF (linux: 7f454c46) or Mach-O 64-bit LE (darwin: cffaedfe) signature.
  - `smoke.<plat>.static-linkage` — `ldd` on linux binaries reports "not a dynamic executable"; darwin binaries skip on a linux host (`host-cannot-introspect`).
  - `smoke.<plat>.host-exec` — runs ONLY the binaries matching the host triple (`<binary> help`); other platforms skip with reason `host-cannot-exec`. For `agent-director-admin` it also asserts that `help` exits 0 and its first line is the human-approval statement ("agent-director-admin is an operator tool. Do not run any of its commands without explicit approval from a human for this specific run. Agents and automated callers must not run it.").
- Skipped is distinct from failed — only failed contributes to phase outcome.
- Subprocess: `skills/release-agent-director/gates/smoke/per-binary-smoke.sh`.

### Coherence phase (`coherence.binary-version.<plat>`)
- For each host-executable binary (`agent-director` and `agent-director-admin` matching the host triple), runs `<binary> version` and asserts the JSON envelope's `version` field equals the target (string compare). Non-host platforms skip with reason `host-cannot-exec`. The admin binaries' gates are `coherence.binary-version.admin-<plat>`.
- This is the b.b3h failure-class anchor: a binary stamped with the wrong version (or a literal default that overrode the ldflags) is caught here.
- Subprocess: `skills/release-agent-director/gates/coherence/binary-version.sh`.

**`pack`** — Runs `bun pm pack` on the umbrella npm package,
install-verifies the tarball into a temp `HOME`, and checks the tarball for
coherence (no inline version constants, expected files present, etc.).

### Pack + install + coherence phase

Three sub-phase blocks fire sequentially:

**Pack**
- `pack.first` — invokes `bun pm pack` in a fresh staging dir; produces `dist/agent-director-<target>.tgz`. Asserts the embedded `package.json` version equals `<target>`.
- `pack.second` — packs again into a separate staging dir.
- `pack.byte-identical-normalized` — extracts both tarballs and runs `diff -rq` on the contents. Catches nondeterministic packaging.
- `pack.sha256-manifest` — writes `dist/sha256sums` covering the tarball + the six SR-7 binaries (`agent-director-<plat>` and `agent-director-admin-<plat>`). The npm tarball itself ships neither binary.

Subprocesses: `skills/release-agent-director/gates/pack/pack-first.sh`,
`skills/release-agent-director/gates/pack/repack-and-verify.sh`.

`pack-first.sh` writes the tarball to `dist/` by default but honors
`$PACK_OUTPUT_DIR` (resolved relative to the worktree root; pass an absolute
path for isolation) — tests point it at a per-test `t.TempDir()` so concurrent
runs never share an output directory. `PACK_OUTPUT_DIR` affects `pack-first.sh`
only; `repack-and-verify.sh` still hardcodes `dist/` (writes
`dist/sha256sums`, reads the `dist/agent-director-*` binaries).
`install-verify.sh` is unaffected — it takes an explicit `--tarball <path>`
and never reads `dist/`.

#### Release-gate isolation env vars

Real release runs read/write the repo-root `dist/`, the canonical
`pkg/ts-bun-client/package.json`, and `skills/release-agent-director/dist/`.
Those are shared paths, so synthetic-regression tests that run the gates
concurrently would race each other (b.ovv fixed the `pack-first.sh` output
slice; b.aur closed the remaining input/output races). Every path is now
overridable via an env var so a test can point each gate at a per-test copy or
`t.TempDir()`. All default to today's hardcoded values, so unset behavior — a
real release — is unchanged. Directory values resolve relative to the worktree
root (except `RELEASE_REPORT_DIR` — see the table note); **pass absolute paths
for isolation**.

| Env var | Default | Effect | Honored by |
|---|---|---|---|
| `PACK_OUTPUT_DIR` | `dist` | output dir for the packed tarball | `pack-first.sh` |
| `RELEASE_DIST_DIR` | `dist` | output dir for `make release-binaries` (cross-compiled binaries) | Makefile `release-binaries`, `cross-compile.sh` |
| `SMOKE_DIST_DIR` | `dist` | dir the smoke gate reads release binaries from | `per-binary-smoke.sh` |
| `COHERENCE_DIST_DIR` | `dist` | dir the coherence gate reads binaries from | `binary-version.sh` |
| `RELEASE_PKG_DIR` | `pkg/ts-bun-client` | dir holding the canonical `package.json` / packable package (drives `RELEASE_VERSION`) | Makefile, `pack-first.sh`, `binary-version.sh`, `cross-compile.sh` |
| `RELEASE_REPORT_DIR` | `${SKILL_ROOT}/dist` (i.e. `skills/release-agent-director/dist`) † | dir the publish orchestrator writes `release-report.json` into | `publish-orchestrator.sh` |

† Unlike the other rows, `RELEASE_REPORT_DIR` is **not** resolved relative to
the worktree root: `publish-orchestrator.sh` never `cd`s there. Its default is
skill-root-anchored (`${SKILL_ROOT}/dist`, where `SKILL_ROOT` is the script's
location), and a relative override resolves against the caller's cwd. An
absolute override is used verbatim — pass an absolute path for isolation.

`pack-first.sh`'s staging `--destination` is made absolute internally, so an
arbitrarily deep `RELEASE_PKG_DIR` works. `repack-and-verify.sh` and
`install-verify.sh` are unchanged (see the `PACK_OUTPUT_DIR` note above).

**Install**
- `install.clean-env` — creates a clean temp dir (outside the worktree), runs `npm install <tarball> --no-package-lock --no-save`.
- `install.verify-pkg` — `bun --eval` imports the installed package and asserts the `Client` export exists. Narrower than verify-installed-pkg.ts --smoke (which spawns the CLI); the structural import check is what SR-10 needs.

Subprocess: `skills/release-agent-director/gates/pack/install-verify.sh`.

**Coherence (SR-11.2)**
- `coherence.tarball-version` — extracts `package/package.json` from the packed tarball; asserts `version` equals `<target>`.
- `coherence.bump-commit-integrity` — reads `pkg/ts-bun-client/package.json` from the worktree; asserts `version` equals `<target>`. Catches a corrupted/amended/reverted bump commit.

Subprocess: `skills/release-agent-director/gates/coherence/tarball-and-bump.sh`.

#### SR-11.2 role demarcation

Three distinct coherence sites cover three distinct failure modes:

| Site | Phase | Catches |
|---|---|---|
| `preflight.invariant-source-of-truth` (SR-16) | preflight | "is `pkg/ts-bun-client/package.json` the only authoritative version source in the repo?" — pattern scan, before any release work begins. |
| `coherence.bump-commit-integrity` (SR-11.2) | post-pack | "did the bump commit get amended/reverted between pack and now?" — in-flight worktree check. |
| `coherence.tarball-version` (SR-11.2) | post-pack | "does the packed tarball carry the bumped version?" — tarball content check. |

**`notes`** — Generates `dist/release-notes.md` from
`git log <prev-tag>..HEAD`, grouped by bee ID or GitHub issue scope, for inclusion in the
GitHub Release body.

### Release notes phase

- `notes.generate` — walks `git log <prev-tag>..HEAD` on the release branch and renders markdown, grouping subjects with `type(b.<id>)` or `type(#N)` by their scope. Grouping is best-effort: unmatched subjects appear under "Other changes". Other contributors choose their subjects and trailers; grouping imposes no format requirement (see docs/engineering-guide.md "11. Commit subjects" for the policy). Heredoc-safe: commit message bytes pass through verbatim (no shell expansion, no string interpolation).
- `notes.write-preview` (dry-run only) — pipes `notes.generate` output into `dist/release-notes-preview.md` for operator inspection. The file is never committed, staged, or pushed.
- `--release` mode — notes are computed and passed directly to `gh release create --notes-file -` in the publish phase. They do NOT touch the repo at any point.

Subprocesses: `pkg/ts-bun-client/scripts/generate-release-notes.ts`, `skills/release-agent-director/gates/notes/write-preview.sh`.

**`publish`** — The irreversible phase: `npm publish`, push annotated git
tag, `gh release create`, fast-forward `main` to the release branch tip, delete
the remote release branch. Skipped entirely in dry-run mode.

### Publish phase

Before any substep runs, the orchestrator resolves every file-input argument
(`--tarball`, `--notes`, each `--binaries` element and `--prior-phases`) to
an absolute path against the caller's working directory.

It then reads the `--prior-phases` file, if one is given. The file holds the
earlier phases' JSON array, which goes into the report's `phases`. It must be
a readable regular file holding exactly one JSON array. Otherwise the
orchestrator exits 2 naming the path, before the artifact preflight or any
substep runs, and writes no report. The file is read once, at startup: the
report and terminal summary use that copy, so a later change to the file, or
its removal, does not reach them.

Next it runs an artifact preflight, `publish.preflight-publish-artifacts`.
That preflight asserts every `--tarball`, `--notes` and `--binaries` path
is a readable regular file and halts the run before the first
irreversible substep if any is not. It runs in **both** `--release` and
`--dry-run` mode, so a bad artifact path is caught the same way regardless of
mode. On failure it emits the SR-14 diagnostic, records the failed substep
`publish.preflight-publish-artifacts` (no substep having run, so the report's
prior-succeeded list is empty), writes its [run report](#run-report), prints the
terminal summary, and exits 1. The same preflight refuses an unpaired release
binary: every `agent-director-<os>-<arch>` in `--binaries` needs its
`agent-director-admin-<os>-<arch>` beside it, and the other way round, so a
release never uploads one binary of a platform without the other. This guards against a relative `--tarball` (the
form the `pack` phase emits, e.g. `dist/agent-director-<target>.tgz`) being
resolved against the wrong directory inside the `pkg/ts-bun-client` subshell
and failing at `npm-publish` — substep 4 — only after the tag and GitHub
Release are already public (b.mjd). Because the paths are made absolute at
parse time, `npm publish` receives an absolute tarball path no matter how
`--tarball` was expressed.

The publish phase then executes six substeps strictly in order. Halt-on-first-
failure; no automatic rollback (see Recovery cheatsheet below).

| # | Gate | Real command | Dry-run behavior |
|---|------|--------------|------------------|
| 1 | `publish.push-branch` | `git push origin release/v<target>` | "would do" log line; skipped |
| 2 | `publish.create-tag` | `git tag -a v<target>` + `git push origin v<target>` | "would do"; skipped |
| 3 | `publish.gh-release` | `gh release create v<target> --notes-file <notes> <binaries>` | "would do"; skipped |
| 4 | `publish.npm-publish` | `npm publish <tarball>` (umbrella package) | "would do"; skipped |
| 5 | `publish.fast-forward-main` | `git fetch origin && git -C <parent-worktree> merge --ff-only release/v<target> && git -C <parent-worktree> push origin main` | "would do"; skipped |
| 6 | `publish.delete-remote-branch` | `git push origin --delete release/v<target>` | "would do"; skipped |

The "would do" log lines are emitted to stderr in dry-run mode and look like:
```
[publish.push-branch] would do: git push origin release/v0.7.5
```

AC-7 guarantee: dry-run mode has zero observable side effects on GitHub or
npm. Every substep is recorded in the [run report](#run-report) under
`publish_substeps` with `outcome: skipped` and the would-be command captured
verbatim.

Each time it writes the report, the orchestrator prints
`release-report written → <path>` on stderr. If `jq` or the write fails, it
removes the partial file and prints
`publish-orchestrator.sh: ERROR: release-report NOT written: …` in that
line's place. The exit code stays what the run's outcome sets, so that line
is the only sign the report is missing.

Subprocess: `skills/release-agent-director/gates/publish/publish-orchestrator.sh`.

### Recovery cheatsheet

If a publish substep fails, the diagnostic in the [run report](#run-report)
identifies the failed substep + the list of prior substeps that succeeded.
Use this table to find the recovery procedure:

| Failed at | Prior succeeded | Recovery commands |
|-----------|-----------------|-------------------|
| `preflight-publish-artifacts` | (none) | No state to undo — this runs before any irreversible substep. Fix the offending `--tarball` / `--notes` / `--binaries` path (see the diagnostic's `offending_file_or_artifact`), or add the missing pair of an unpaired release binary to `--binaries`, and re-run. |
| `push-branch` | (none) | No state to undo. Fix the cause, re-run. |
| `create-tag` | push-branch | `git push origin --delete v<target>` (if tag was pushed); `git tag -d v<target>` (locally); `git push origin --delete release/v<target>` |
| `gh-release` | push-branch, create-tag | `gh release delete v<target> --yes` (if release was created); `git push origin --delete v<target>`; `git tag -d v<target>`; `git push origin --delete release/v<target>` |
| `npm-publish` | push-branch, create-tag, gh-release | NPM publish is **permanent** — no rollback. Either complete the release manually (ff main + delete branch) or accept the published version and create the next bump. `gh release delete` is optional. |
| `fast-forward-main` | (through npm-publish) | From the **primary (main) worktree**: `git fetch && git merge --ff-only release/v<target> && git push origin main`. (The orchestrator fast-forwards main *in place* in the primary worktree via `git -C <parent>` — it never checks out main inside the release worktree, per SR-13.3, b.jqj. Manual recovery just runs the same merge + push from the checkout that already has main.) |
| `delete-remote-branch` | (through fast-forward-main) | `git push origin --delete release/v<target>` |

**No automatic rollback.** The skill does not attempt to undo prior
substeps when a later substep fails. Manual recovery preserves operator
visibility into exactly what state the world is in.

**Auth failures are surfaced verbatim.** A 401/403 from `git push`, `gh
release create`, or `npm publish` appears in the diagnostic's
`upstream_response_verbatim` field, which holds the last 50 lines of the
failed command's stderr, however long those lines are (the substep's
`response_excerpt` in `publish_substeps` holds the same text). The
skill does NOT pre-verify
publisher identity (the preflight gates check token presence + whoami
but cannot guarantee the token has the right scopes).

### Finalize semantics

After the pipeline completes (success, failure, or dry-run), the skill
writes the final [run report](#run-report) and decides what to do with
the worktree:

| Outcome | Worktree | Branch | dist/ artifacts |
|---------|----------|--------|------------------|
| `--release` success | removed via `git worktree remove --force` | local branch deleted | removed with the worktree; cleanup copies nothing out |
| `--release` failure (any prior phase) | preserved | preserved | preserved |
| `--dry-run` (any outcome) | preserved | preserved | preserved |

In failure or dry-run cases the operator can inspect the worktree's `dist/`
directory directly: notes preview, sha256sums manifest, packed tarball,
cross-compiled binaries.

Subprocess: `skills/release-agent-director/gates/finalize/cleanup.sh`.

**`finalize`** — Writes the [run report](#run-report) via
`write-report.sh` and prints a condensed terminal summary. Runs unconditionally
at end-of-run.
