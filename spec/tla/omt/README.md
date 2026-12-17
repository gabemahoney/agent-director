# b.n2z: turn-end proof at millisecond precision

This is a focused revision of b.omt's `OmtHold`, for b.n2z's shared main,
Claude-child and relay-off time cut. It checks the proof and working hold
for relay-on; the relay-off projection checks the shared deletion boundary.
Delivery authorization and a full provider lifecycle are outside its scope.

## Provenance and changes

The read-only source was `b.omt: tla/`, found at
`/home/horde/projects/agent-director-project/tickets/Bugs/cemetery/b.omtmq4eupm6sppe5pggecb8ivw36yv6z/tla/`.
The source SHA-256 values are:

```text
28e0f1556eee4fc08bb598e0610fb198dbe36fa8f88db51a557f801bb6e4a1f9  OmtHold.tla
6a02c0aaf018a03dc3308842bb0783cffe6f26c4ff4fb37811a6b3302e6c9ca6  cfg/lim_fix_slowidle.cfg
a18bd0251c30fce5d1748ba881ee59f756fd25f8fa7d7c36aa4439fcf40f0525  cfg/fixcut_slowidle.cfg
```

The old model stored request presence as a Boolean, snapshotted presence at
`IdleEmit`, and made `StopHook` atomic. This revision stores numeric insert
times and increasing insertion IDs. Every end hook captures its start, reads
the maximum matching ID, then performs a separate guarded write which repeats
the time and ownership filters and applies that ID ceiling. Other inserts,
clock advances, working writes and proof workers can interleave at both gaps.
The child's `SubagentStop` now proves its own request; main end hooks never
prove it. Main rows additionally require durable main eligibility.

`Design = "ms"` uses the strict millisecond cut when precision exists and the
strict whole-second cut otherwise. `"seconds"` is the b.n2z before-fix
algorithm. `"fix"` retains b.omt's unsafe read-time proof control, with no
time cut. The slow-idle red configuration permits only idle main end hooks,
so its violation retains the delayed-idle/next-dialog/child-working path.
These are algorithm controls in one model, not production-code mutations.

## Assumptions and bounds

The host wall clock is **nondecreasing**, as the MI directed on 2026-12-17.
`Tick` only advances. Any number of actions can share a millisecond. There is
no backward-step control or new ordering mechanism.

The model also assumes that each end hook's start is sampled before the next
main turn begins: `MainEnd` captures that sample atomically with making the
main agent idle. It explores delays after the sample, at candidate read and
guarded write. It excludes the event-to-hook-start gap, in which a next-turn
request can precede the actual hook start even with a nondecreasing clock;
see the architecture's [hook-start limitation](../../../docs/architecture.md#the-row-after-the-last-answer-rule-9-problem-3).
The child has one lifetime, so resumed-child ordering residuals are also
excluded; see the [turn-end ordering rule](../../../docs/architecture.md#the-dialog-hold-step-2c).
The safety claims below are conditional on this sampling assumption and
these lifetime bounds.

| Bound | Reason |
| --- | --- |
| Two main turns, one request each | The delayed end of turn 1 must overlap turn 2's dialog. One turn cannot expose b.omt's slow-idle failure. |
| One concurrent Claude child, one request | It can write working while the main dialog is up, outlive the main turn, and finish with its own proof. |
| Three independently pending proof workers | Each main end and the child end can overlap the others' read and write. Proof/read races are not serialized away. |
| Four clock representatives, `0..3`; `Second(t) = t div 3` | `0,1,2` distinguish earlier, equal and later milliseconds within one second; `3` supplies a different second, including legacy recovery. They are abstract samples, not epoch zero or a zero `time.Time`. |
| One increasing ID per actual insertion | Three rows suffice to distinguish a row present at read from a new row while a writer waits; the child may insert before either main row. |
| Every subset of main rows eligible | Both eligible, neither eligible, and both ordered mixed assignments are explored in every run. Missing child identity alone grants no main eligibility. |

These are finite-instance checks, not a proof for arbitrary turns, children or
numeric times. The four samples exercise each cut relation; they do not claim
to reproduce every ordering of arbitrarily many distinct real timestamps.
The bounds retain all actors required by this fix, independently of run caps.
With a nondecreasing clock the time cut already excludes new inserts after
the read; the ID ceiling is retained and exercised, but its independent
necessity under clock rollback is deliberately outside this model.

## Partitions and reductions

The eight `ms_p*` groups partition the immutable set `PreciseRows` as
`{}`, `{1}`, `{2}`, `{1,2}`, `{3}`, `{1,3}`, `{2,3}`, `{1,2,3}`. They are
pairwise distinct and equal the power set of the three rows. Thus mixed
precision in either order is covered without changing interacting actors.
`check-partitions.py` mechanically checks the actual manifest and cfg files
for that exact coverage; run it in the scheduler check context.
`ms_prompt` is an additional all-precise comparison where the next main turn
waits for the preceding main end hook to finish. All eight partition runs
allow slow reads and writes. No symmetry, view, state constraint or action
constraint is used.

The following reductions apply only to the safety and completed-write
obligations below:

- The old relay-hook/dialog phases become one `open` stage, followed by
  `answered`. In the relay-on abstraction, both stages remain in `Holding`
  until proof. A human answer with no store close is the hardest case for
  b.n2z. Ack, recorded pane
  answer and tool-run proof can remove holds only after their dialog is gone;
  they cannot change the cut. Their timing/authority is an assumption from
  the existing relay protocol, not rechecked here. `open` also covers a
  relay hook which may still answer.
- One end per main turn nondeterministically represents Stop (also
  StopFailure/eligible Interrupt) or idle Notification. Multiple notifications
  in one idle period only repeat the same monotone proof operation. Each
  completed write is checked on its own current snapshot, and proof never
  reopens a request. This end action captures the hook start before another
  main turn can begin. No eventual delivery or idle settling is claimed.
- A hook can lose write authority through `Invalidate`, including after its
  candidate read. Detailed launch/provider/turn gates are abstracted as
  optional rejection; they may further reject a write but cannot enlarge its
  candidates. This intentionally includes the historical b.omt race even
  where a newer provider gate would also reject it. `Invalidate` does not
  model a delayed start sample or resumed-child ordering.
- In the relay-on abstraction, the end hook's non-working row write is
  combined with its proof write.
  This cannot hide a `WorkingTrue` violation: it never creates `working`,
  never removes another writer's enablement, and a working writer enabled
  between the two remains enabled immediately after them. Request insertion
  still occurs independently and atomically sets `check_permission`.
  `Reconcile` permits a working repair whenever no modeled hold remains,
  conservatively ignoring idle-specific choices of `waiting`.
- Finished hook scratch fields are reset. They affect no future guard or
  property: the request proof remains and the failure observers latch.

### Source and provider composition

For relay-on, a `proven` row represents a request with `proven_gone_at`.
`Holding`, the working-state claims and `WorkingTrue` apply only to this
relay-on abstraction.

For relay-off, project only the common time, ownership and ID cuts: `proven`
represents deletion, with the deleted identity retained as a ghost and
excluded from later candidate reads. This projection establishes the deletion
boundary, with no working or input-hold guarantee. Relay-off records are
observational; production state/working/input/dialog holds and repair read
no off records, as [relay-off prompt storage](../../../docs/architecture.md#relay-off-prompt-storage)
specifies.

Precision is `admitted_at` for relay requests or the companion time for
relay-off; a NULL/missing precise fact maps to absence from `PreciseRows`.
The eight partitions cover all such combinations. No authorization is derived
from a proof in this model.

Each source has its own monotone IDs, whereas the model orders its three
rows together. For a particular source, projecting away the other source's
rows preserves its relative insertion order and the maximum-ID cut. Writes
in another source neither change its predicate nor its ceiling. Source
interleavings add delays after the modeled start sample, at read and write;
they do not give one source permission to prove or delete another's row.
SQL atomicity and missing-table handling remain Go-test duties.

Eligible generic main proof maps to `OwnerMatches` with a main row and its
eligibility bit. Unknown/ineligible main-origin rows have that bit clear.
Only the Claude child's own end selects row 3; Codex/unknown child events
and Cursor gateway token proof are not extra paths through this modeled
child operation. Provider classification and other-child identity matching
remain the existing implementation tests' responsibility.

## Obligations and expected verdicts

Every green run checks `TypeOK`, `WorkingTrue`, `ProofSafe`, `CutRespected`
and `SameSecondReleased` within the bounds and hook-start sampling assumption
above. These checks do not cover the event-to-hook-start or resumed-child
ordering residuals.

- `WorkingTrue` (relay-on only): no working row while a dialog/relay answer
  may still be up.
- `ProofSafe`: every proven request's dialog has been answered.
- `CutRespected`: newly proved rows respect the precise/legacy boundary,
  owner, main eligibility, both ID bounds and write-time authority.
- `SameSecondReleased`: when a valid proof write completes, every eligible
  precise row present at its read and inserted at an earlier millisecond in
  its start second is proven. The observer is independent of the algorithm's
  candidate filter, so an empty old-cut read cannot satisfy it vacuously.
  Equal-ms, legacy and ineligible rows have no immediate-release obligation.

There is no unconditional liveness property: a hook may never write, a
legacy/equal-ms row needs a later eligible proof, and ineligible main rows
need another proof source. The archived unconditional `NoStaleHold` and
`RowSettles` checks do not describe those accepted residuals. The
`prior_second_release` probe confirms a legacy row can recover at a later
second; it is reachability evidence, not a fairness guarantee.

| Groups | Expected result |
| --- | --- |
| `ms_prompt`, `ms_pnone`, `ms_p1`, `ms_p2`, `ms_p12`, `ms_p3`, `ms_p13`, `ms_p23`, `ms_p123` | `pass`, all five invariants, exhaustive finite runs |
| `controls`: `lim_fix_slowidle` | `violation`, exactly `WorkingTrue` |
| `controls`: `lim_seconds_same_second` | `violation`, exactly `SameSecondReleased` |
| `reachability` | Ten `NeverHit` violations: main/child same-second release, equal-ms hold, later-ms same-second hold, legacy same-second hold, legacy prior-second release, ineligible-main hold, delayed idle read, insert between read/write, revoked gate |

All rows are in the fast tier. Each green row has a 1200-second cap, each
negative/probe row 120 seconds. A cap, parse error or different violated
property is a failure, never successful control evidence. If a green run
outgrows its cap, first split the immutable eligibility assignments with a
coverage check; do not remove actors, time boundaries or interleavings.

## Running and integration

From the worktree root, use the ordinary scheduler runner with
`TLA_SPEC_DIR=<absolute path>/spec/tla/omt` and
`TLA_SUITE=<absolute path>/spec/tla/omt/suite.tsv`. Supply the host's
`TLA_JOBSCHED` and `TLA_CHANNEL`. The joint-project wrapper supplies its bot.
Run `make tla-parse` first, then `make tla` with those same variables.
`TLA_GROUPS='controls reachability'` selects controls; omit it to run all
groups, or list all nine green groups to check them separately.

The runner pins the existing jar and job scripts, requests 28 GiB memory and
20 GiB disk, and guards the actual TLC metadir at 15000 MB. It uses the pinned
`jobs/lib/tlcjob.sh` flags, including four workers. Each group has its own job. Keep
the per-row state counts, timings, resource evidence, counterexamples and
job IDs with the Bug's run report. Clean contexts when jobs finish.

This folder is an explicit suite override; the default `ci/suite.tsv` does
not recursively discover it and needs no new row. The repository-wide
`TestProvenancePinsEveryVendoredFile` does recursively scan this directory
and treats `omt/` as an unpinned run set like `launch/` and `subagent/`.
No original vendored pin should be changed. The default fast TLA run and the targeted
`test/tla` provenance/runner checks remain Main Agent checks.

No scheduler result is claimed by these source files. `make tla-print` checks
manifest/packaging inputs only; it does not parse TLA+ or establish a pass.
