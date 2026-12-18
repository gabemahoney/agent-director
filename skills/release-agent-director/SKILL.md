---
name: release-agent-director
description: |-
  LLM-driven /release pipeline for agent-director. Invoke as `/release patch`,
  `/release minor`, or `/release major` to cut a coordinated release: discover
  every test surface, cross-compile six binaries (agent-director and the
  operator tool agent-director-admin per platform), pack and install-verify
  the npm tarball, generate release notes, then publish to npm + GitHub (only
  after every gate passes). Defaults to dry-run; pass `--release` to execute
  irreversible steps (npm publish, git tag, GitHub Release, fast-forward main,
  delete remote branch). Halt-on-first-failure with structured per-gate
  diagnostics and a machine-readable `dist/release-report.json`. Trigger
  phrases: "release agent-director", "cut a release", "publish v<X.Y.Z>".
---

agent-director's own releases use this skill in dry-run mode only and follow
the maintainers' release process; see docs/release-skill.md "How
releases run here".

## When to invoke

- "release agent-director"
- "cut a release"
- "publish v<X.Y.Z>"
- "bump and release"
- "ship a new version"

## Invocation

- `/release patch` — bumps Z (X.Y.Z → X.Y.(Z+1))
- `/release minor` — bumps Y (X.Y.Z → X.(Y+1).0)
- `/release major` — bumps X (X.Y.Z → (X+1).0.0)

No explicit version argument is supported. The bump kind is always one of the
three above; the target version is derived from the current source version.

## Modes

- **Default (no flag) — dry-run.** Every gate runs, every artifact is built
  (binaries, tarball, notes preview), nothing is published. Zero side effects
  on GitHub or npm.
- **`--release`** — same flow but the publish phase is irreversible: pushes
  the tag, creates the GitHub Release, runs `npm publish`, fast-forwards main,
  and deletes the remote release branch.

## Phase model

Phases are ordered most-reversible to least-reversible. The pipeline halts on
the first failure. Each phase prefixes its terminal output with `[<phase>] `
so a failing run is greppable.

1. **`preflight`** — Read-only gates that prevent obviously-broken runs: gh
   auth, npm token, npm whoami, worktree clean, main synced, version novelty,
   source-of-truth invariant, supported platforms, no custom build tags.

2. **`branch-and-bump`** — Create release branch, bump
   `pkg/ts-bun-client/package.json`, commit.

3. **`coverage`** — Discover and run every test surface (Go full tree, bun
   test, docker-harness epic enumeration). Its five gates run through the
   parallel executor, driven by the coverage-phase runner
   `gates/coverage/run-coverage-phase.sh`. The gate-isolation fix (Bugs bee
   b.3jn) has landed, so the parallel path is release-ready: each bun gate
   runs under its own scratch `HOME`, the no-leak process count is scoped to
   the children of the bun test process, `coverage.bun-test` holds an
   exclusive `flock` on the dist-pack lock for its whole run, and the
   tree-write lock (`.tree-write.lock`) keeps writes inside the tree from
   racing docker build-context collection (holders: `gates/README.md`
   "Tree-write lock"). See `gates/README.md` "Coverage phase (parallel)"
   for the isolation model and the executor-to-report field mapping.

4. **`compile`** — Cross-compile six binaries: `agent-director-<os>-<arch>`
   and the operator tool `agent-director-admin-<os>-<arch>` for linux/amd64,
   linux/arm64 and darwin/arm64 (`gates/compile/cross-compile.sh`); then,
   on those binaries, darwin `LC_UUID` (`gates/compile/darwin-lc-uuid.sh`:
   both darwin binaries must carry the load command macOS 26's dyld
   requires); per-binary smoke (the admin binary's `help`
   must open with its human-approval statement); binary-version coherence
   for both. The sha256 manifest covers all six, and the publish preflight
   refuses an `agent-director` or `agent-director-admin` asset without its
   pair.

5. **`pack`** — `bun pm pack` of umbrella; install-verify the tarball into a
   temp HOME; tarball-coherence check (no inline version constants, etc.).

6. **`notes`** — Generate `dist/release-notes.md` as described in
   [Release notes phase](../../docs/release-skill.md#release-notes-phase).

7. **`publish`** — `npm publish` + `git tag -a v<X.Y.Z> && git push origin
   v<X.Y.Z>` + `gh release create` + fast-forward main + delete remote
   branch.

8. **`finalize`** — Write `dist/release-report.json` with
   `gates/finalize/write-report.sh`, passing the phases and diagnostics
   arrays as file paths (see `gates/README.md` "Finalizing"). Print terminal
   summary.

## Diagnostic shape

Every gate failure emits a structured diagnostic with the following schema:

```json
{
  "gate": "<stable-gate-name>",
  "offending_file_or_artifact": "<path or null>",
  "description": "<human-readable explanation>",
  "corrective_action": "<concrete suggestion for the operator>"
}
```

Stable gate names use the form `phase.specific-check`. Examples:

- `preflight.worktree-clean`
- `preflight.invariant-source-of-truth`
- `coverage.go-root`
- `compile.binary-version-coherence`

## Report

At end-of-run (success OR failure), the skill writes `dist/release-report.json`
containing:

```json
{
  "invocation_timestamp": "<ISO-8601>",
  "mode": "dry-run | release",
  "bump_kind": "patch | minor | major",
  "source_version": "<X.Y.Z>",
  "target_version": "<X.Y.Z>",
  "phases": [
    { "name": "preflight", "outcome": "passed | failed | skipped", "sub_checks": [] },
    ...
  ],
  "diagnostics": [],
  "elapsed_seconds": 0
}
```

A condensed terminal summary also prints at end-of-run.

## Test coverage

The synthetic-regression suite (`skills/release-agent-director/tests/synthetic-regressions/`)
covers every gate and phase invariant. Run it in the sandbox, never on the host:

```
make sandbox CMD="make release-smoke"
```

`make release-smoke` runs `go test ./skills/release-agent-director/tests/synthetic-regressions/... -count=1`;
outside the sandbox it refuses and prints the command above.
