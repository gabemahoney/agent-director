# Claude live qualification

This is the single developer runbook for the Claude signal-change check,
qualification shakedown, final-candidate qualification, isolated delivery-switch
check and [Codex readiness matrix](#codex-readiness-matrix). It adds no live
authorization, daemon or product delivery proof. The [signal dependencies and order witnesses](../../docs/architecture.md#claude-signal-qualification)
explain what a changed signal breaks; [qualification components](../../docs/architecture.md#claude-qualification-reusable-analysis-and-accounting)
describe the shared judgments. Versioned measurements and release decisions
belong to Task b3 and the MI.

For Claude, follow the sections in order: offline setup replay, build, transfer/verify, choose the installation
branch below, prepare evidence and authority, invoke the phases, then
collect/read the summary. Full qualification starts with `setup-launches`;
signal-only, shakedown and delivery-switch work use the standalone candidate install.
For the isolated check, follow [Delivery-switch run once](#delivery-switch-run-once)
instead of E8's authority, phase and continuation procedures.
Codex readiness uses the shared build and transfer/verify steps, then its own
setup and phase sequence below. Signal-only work uses [Run once and collect](#run-once-and-collect) and the
[signal verdict](#analyze-and-read-the-verdict). All families use the same
[stop and cleanup rules](#stop-and-cleanup-rules). This runbook exceeds the usual
length guideline to keep the phase families beside their shared operations.

## Offline phase-setup replay

Before building a kit for a live attempt, run `TestQualificationSetupReplay`
and `TestQualificationWorkloadReplay` in `runner/qualification_replay_test.go`,
and `TestDeliverySwitchReplayLifecycle`, `TestDeliverySwitchReplayMemory` and
`TestDeliverySwitchReplayEvidence` in `runner/delivery_switch_replay_test.go`, on
the intended source in scheduler containers, both normally and under `-race`. Run the independent real-clock
K1/K2, recorded a2 paste/long-tool and a3 refusal/progress regressions alongside
it; setup prefixes do not replace their judgments. The scheduler command is:

```sh
go test -count=1 -timeout=15m -json -run '^Test' ./test/claude-live/...
go test -race -count=1 -timeout=15m -json -run '^Test' ./test/claude-live/...
```

The seven primary prefixes enter real Execute/Dispatch/preparation, checking kit,
installed product, ledger, imports, recorder registration, startup argv and
canonical cleanup/accounting. External commands and provider callbacks are
scripted; harmless child processes supply real PID/start/exit checks.

| Prefix | Bounded setup coverage |
|---|---|
| Typed | Recorded a2/a3/a4 event offsets; both hook/binding orders, receipt/path lag, late a4 submit during cleanup, and cancellation/foreign/corrupt/incomplete/extra-start controls |
| Force | Empty startup, F1 Held/refusal, readiness and force of the same pair |
| Dialogs | D1 gate/first about-to-open probe, D1–D3 startup and relay-off D4–D6 entry; no answer |
| Groups | Wholly passing sealed synthetic force prerequisite, plans/releases and G0 first live gate/member; missing or incomplete prerequisite stops before spawn/reservation/input |
| Text | Wholly passing sealed synthetic typed/force/groups prerequisites and native N1 setup; fresh N7 launch and N8 first-member variants without live ladder measurements |
| Esc | E1 startup/tool/first steer, real-clock smoke and delayed/partial receipts; no Escape or recovery input |
| Delivery-switch | Full isolated sequence through DS6; DS4 actual 0 or 1, seventh-reservation refusal before input, retained/charged unexpected starts stopping later input, real harmless owner/child exit and no non-Claude launch |

`runner/testdata/qualification-replay-schedules.json` retains source hashes and
original a2–a4 times, rebased to the constructor's current clock. Ownership and
prompt context, reversed ordering and a4's missing tool callbacks are explicitly
synthetic. Force, dialogs, groups, text and Esc have synthetic schedules, with
no live provider. Every positive prefix seals `not_completed`; passing replay
assertions establish no live readiness, intake, native size, Dialog safety,
recovery or product qualification. Existing K1/K2 cover a1 clock behavior;
there are no invented a1 hooks.

`runner/testdata/delivery-switch-replay-schedule.json` supplies synthetic
schedules, reusing the setup/workload fixtures. Positive sequences seal all four
delivery checks `not_completed`. Negative schedules cover lost tool/custody,
pause/provider refusal, unbound starts before DS6 and late/over-budget usage
without duplicate charges. The provider-refusal case retains its diagnostic snapshot
and the later canonical transcript/trail.
Typed cases cover raw-mode cutoffs before input, pending input and missing
submission proof without retries, and incomplete live transcript appends while
malformed complete rows and read errors remain terminal.
The sanitized `runner/testdata/delivery-switch-run-d.json` fixture covers empty
owner fields: execution and offline analysis retain `typed-readiness-unavailable`
with no input sent.
Before a kit is built, replay must also cover the local permission guards and
DS5's prompted, denied Read before DS6, including inherited grants, absent
permission requests and unconfirmed denial. Source/replay checks alone close
no live qualification or release gate.

`TestDeliverySwitchRealTmux` in `qualification/delivery_switch_realtmux_test.go`
uses a real tmux session on Linux, created through the product client, with a
session name different from its instance ID. It checks the owned-pane lookup, raw/cooked
terminal flags and the submission pane check with pending/cleared input. The
AD command transport is synthetic; tmux, the pane process and captures are real.
Run it in the scheduler with the package checks above; it launches no provider.

`runner/qualification_prerequisite_test.go` builds complete synthetic force,
typed and groups producers through the existing fixture adapter. Each must pass
sealed loading and fresh whole-phase analysis before replay use. The
`groups-incomplete-prerequisite` negative reseals a passing producer with a
workload gap and requires rejection with zero parents, reservations or inputs.
These synthetic prerequisite passes grant no live qualification authority.

Unit import coverage in `qualification/import_evidence_test.go` is separate:

| Scope | Checks |
|---|---|
| Groups/import gate | `TestQualificationGroupsRetainedForce` rejects missing/substituted force evidence. `TestQualificationProducerImportGate` rejects incomplete force, partial typed-with-cap, independent accounting failure and nested gaps at operational/offline boundaries; its wholly passing signals producer is the acceptance control. |
| Limits producer facts | `TestQualificationLimitsProducerFacts` checks cap/drain facts and each missing F1/F2/typed-cap/O1-start/O2-whole case. Partial units test selected facts without becoming passing imports. |

The existing 32 setup cases are complemented by 53 workload cases: actual a5 skipped-tool
replay, missing/substituted/parallel tools, partial groups/Esc schedules, Dialog
origin/plan/Stop outcomes, F3 early ordinary delivery, N7 batch correlation and
N8 live-driver/hold loss, refusals, cancellation and cleanup controls. Complete
three-gate group partitions and named partials, exact sighted/unsighted force
targets, issued-prompt/driver-exit interruption witnesses and Launch replacement
during narrow refresh are checked independently. Named
fallbacks retain gaps; independent product failures and unrelated-process
survival assertions remain required. These are synthetic offline exercises,
not additional live measurements.

Measured passing setup/workload replay checks on snapshot `9ec440fb5442cc8000338bc048a068497951d061`
(Debian 12.15 linux/amd64, Go 1.27.3, tmux 3.3a, Bun 1.3.13, network off):

| Check / job | Scheduler queue / build / run / total |
|---|---:|
| Non-race, all four packages / `j20261120053113-e5b824` | 2.461 / 40.295 / 127.941 / 185.398 s |
| Race runner / `j20261120053113-8425df` | 2.406 / 42.845 / 474.860 / 535.218 s |

The non-race check passed 813 leaf tests; runner race passed 212. Both passed
all 85 replay cases, with no failures/skips/races, and finished within 15 minutes.
Setup/workload replay roots took 13.22/43.48 s non-race and 68.82/309.17 s race.
N8's slowest race cell retained all 1,000 admissions and both refusals in
142.01 s, within its unchanged 450 s exercise window. Suite walls include
the unit-kit build. These measurements predate the delivery-switch replay and
neither establish live qualification nor guarantee margin for the whole native/text/N8 phase; its
timeout remains a kit fault under the one-a6 rule.

## Build one identified kit

Repository scripts, compilation, tests and offline analysis run in scheduler
containers. The development host only freezes source as data, submits/waits
for jobs, verifies/transfers artifacts and reads results. Live phases run only
on the AD test VM through `ad-shell`; the packaged executable needs neither
Go nor Python there. The supplied Dockerfile builds native `linux/amd64`.
This is not the arm64 Release Check Kit. Live phases use real providers.

The following development-network commands use the original Claude campaign's
snapshot and artifact helpers. Its kit-context helper selects the `b.kii`
checkout and accepts no `--root`; do not use it unchanged for another tree.
The [Codex readiness procedure](#codex-readiness-matrix) supplies a wrapper
that forwards `--root`. Other assignments need a context bound to their
checkout, using the existing snapshot tooling and the kit Dockerfile. Confirm
the source inventory includes that assignment's uncommitted harness and docs.
Choose a fresh label and output directory each time;
replace `JOB_ID` with the scheduler's returned ID. On the development host:

```sh
python3 -I /home/horde/projects/agent-director-project/.scratch/b.kii/e8/prepare-ci-kit-context.py ci-kit-review-1
/home/horde/projects/sysadmin-project/box_admin_dev/box_admin_horde/job-scheduler/bin/jobsched submit --context /home/horde/projects/agent-director-project/.scratch/b.kii/e2/check-contexts/ci-kit-review-1 --name ci-kit-review-1 --channel C0B3X876XSB --memory 8g --network off
/home/horde/projects/sysadmin-project/box_admin_dev/box_admin_horde/job-scheduler/bin/jobsched wait JOB_ID
/home/horde/projects/sysadmin-project/box_admin_dev/box_admin_horde/job-scheduler/bin/jobsched results JOB_ID
python3 -I /home/horde/projects/agent-director-project/.scratch/b.kii/e8r/tools/fetch_kit.py JOB_ID /home/horde/projects/agent-director-project/.scratch/b.kii/e8r/ci-kit-review-1
```

Wait again only if `wait` times out. Keep the context unchanged until completion;
then remove its `source.tar`. Keep the job ID, wall time, Environment Record,
source identity and returned kit files. `fetch_kit.py` verifies the returned
archive's size and SHA-256 before extracting it.

Source modes:

- **Committed:** add `--revision <full-commit>` to the snapshot command. The
  selected commit must contain the harness and the wake sighting-plus-written
  implementation.
- **Precommit:** omit `--revision`. The helper freezes HEAD plus tracked and
  nonignored new working files, stages only the isolated snapshot, and records
  every selected file's digest. It does not stage the working tree. This is
  required while the harness is uncommitted. Ancillary `.scratch`, `tickets`,
  `.ad-test-ssh` and `.release-work` paths are excluded from build input.

In the scheduler, the entry point is
`bash /work/test/claude-live/prepare.sh /work /opt/snapshot/source-identity.json /opt/snapshot/source.tar /out/kit linux/amd64`.
It validates the exact inventory, hashes and Git index before building; the
toolchain must match `go.mod`. `kit.json` records `base_commit`,
`snapshot_tree`, `source_sha256`, `diff_sha256`, `dirty`, `version`,
`commit_stamp`, `platform` and each component's `sha256`/`bytes`. The runtime
and admin share the version/base stamp; the snapshot and hashes distinguish
uncommitted source. Build success proves packaging only.

Before packing, `build-kit.sh` sets every kit directory to `0700`, explicitly
clearing setuid, setgid and sticky bits, and fails if any special bit or
group/other write bit remains. Files keep their build/copy modes.

Returned files are `claude-live-kit.tar.gz`, its `.sha256`, `kit.json` and
`platform-env.json`. The kit archive has no enclosing directory:

```text
bin/claude-live
payload/agent-director-linux-amd64
payload/agent-director-admin-linux-amd64
skills/install-agent-director/install.sh
skills/install-agent-director/schedule/   (cron and four service/timer assets)
docs/caller-contract.md
qualification/source.json
qualification/source-inventory.json
qualification/launch.go
qualification/spawns.go
readiness/docs/caller-contract.md
readiness/internal/store/codex_turn.go
readiness/pkg/api/   (sendkeys.go, sendkeys_trail.go,
                     sendkeys_legacy_submission.go, input_admission.go)
kit.json
```

Claude signal requalification requires a fresh kit built after the wake-order commit
`2d667e3596f98c3d877c7d21bd6ea51f0a19a263`, including the intended current
analyzer. Capture 6's [provenance](signals/testdata/claude/passing/provenance.json)
records its post-commit kit and the authorized analyzer-only repairs after
capture: the original live verdict was incomplete, and the repaired offline
replay passes. Do not restamp that old kit as a new build or a new live pass.

## Transfer, verify and install

Before any live phase on `ad-test`, drain its scheduler host from the development
host, because scheduler jobs on `gmahoney-test3` share the live capture host:

```sh
/home/horde/projects/sysadmin-project/box_admin_dev/box_admin_horde/job-scheduler/bin/jobsched drain gmahoney-test3
/home/horde/projects/sysadmin-project/box_admin_dev/box_admin_horde/job-scheduler/bin/jobsched list
```

Wait until `jobsched list` shows no active job (`building` or `running`) with HOST `gmahoney-test3`
before starting a live phase. Keep it drained through cleanup under the
[stop and cleanup rules](#stop-and-cleanup-rules).

Obtain the MI's go-ahead and an assigned Claude medium VM worker before a live
capture. The precommit shakedown is one run, with affected-phase harness repairs
only when explicitly authorized. Final-candidate qualification after b3 belongs
to the MI; only the MI decides whether unchanged shakedown behavior carries
forward. For Claude qualification, use the current subscription login and latest
Claude version. The kit
selects `claude-sonnet-5-5`, medium effort, as in E4–E6; there is no model override
flag. An MI-selected different model requires an identified kit change.
Preflight requires `claude`, `tmux`, `sqlite3`, `bash`, `cp` and `jq` and checks
the login and provider version without exporting account details.

Run each command separately on the development host. In these templates,
replace `KEY` with a fresh run key, `/absolute/kit-output` with the retrieved
directory, and `TRUSTED_SHA256` with the digest from the successful build.
Use the existing SSH alias; do not put the VM's host address in evidence.
Independently verify archive digest and member safety as data for every build:

```sh
python3 -I -c 'import hashlib,pathlib,sys,tarfile; p=pathlib.Path(sys.argv[1]); assert hashlib.sha256(p.read_bytes()).hexdigest()==sys.argv[2]; seen=set()
with tarfile.open(p,"r:gz") as archive:
 for m in archive:
  n=m.name; parts=pathlib.PurePosixPath(n).parts
  assert n and not n.startswith("/") and ".." not in parts and "\\" not in n and all(ord(c)>=32 and ord(c)!=127 for c in n)
  assert (m.isfile() or m.isdir()) and not m.mode & 0o7000 and n not in seen
  seen.add(n)
print("archive digest and member safety verified")' /absolute/kit-output/claude-live-kit.tar.gz TRUSTED_SHA256
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c 'mkdir -m 700 /home/horde/ad-test/ci-kit-KEY'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c 'uname -sm'"
scp -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no /absolute/kit-output/claude-live-kit.tar.gz /absolute/kit-output/claude-live-kit.tar.gz.sha256 ad-test:/home/horde/ad-test/ci-kit-KEY/
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c 'sha256sum /home/horde/ad-test/ci-kit-KEY/claude-live-kit.tar.gz'"
```

Require `Linux x86_64` and the trusted digest before extraction. Then:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c 'mkdir -m 700 /home/horde/ad-test/ci-kit-KEY/kit'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c 'tar --no-same-owner --no-same-permissions -xzf /home/horde/ad-test/ci-kit-KEY/claude-live-kit.tar.gz -C /home/horde/ad-test/ci-kit-KEY/kit'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live verify-kit --kit /home/horde/ad-test/ci-kit-KEY/kit'"
```

`verify-kit` checks platform, every component/installer asset, executable
identity and runtime/admin stamps before payload execution. Keep the archive
beside `kit/`; live verification records its digest too.

Follow [the install contract](../../docs/install.md#choose-the-upgrade-path)
and [operator recovery](../../docs/operator-actions.md#recovering-a-versioned-install).
Choose the preparation branch **before installing the candidate**:

- **Signal-only or shakedown:** use the standalone candidate installation below.
- **Codex readiness:** skip standalone installation and Claude full setup. Use
  [readiness setup](#codex-readiness-setup), which installs the same verified
  payload after preserving the retained store and creates a fresh store.
- **Delivery-switch A1:** follow [its preparation and HOME restoration](#delivery-switch-run-once).
- **MI full qualification:** skip that installation. Prepare the latest released
  AD and a store compatible with that release in the scoped test HOME, following
  [Install from a release](../../docs/install.md#install-from-a-release) and its
  upgrade-path rules through `ad-shell`. All `~`/HOME paths in that procedure
  must resolve to `/home/horde/ad-test/home`. If a candidate installation is
  already present, use the owning
  [previous-release recovery procedure](../../docs/operator-actions.md#going-back-to-the-previous-release)
  only with its required operator authorization and complete compatible
  recovery set. Never put an old binary over a candidate store. If the released
  installation and compatible store cannot be prepared under those rules,
  stop for the MI. Then prepare full authority and run
  [setup-launches first](#full-run-first-phase); it installs the candidate itself.

Full setup requires `curl` and VM network access to GitHub's latest-release API;
release preparation also needs access to the installer and release assets.
Exclude unrelated agents, callers, `serve` processes and other writers before
asserting the maintenance window. The full setup phase deliberately creates
and tracks its own released-version Launch; its installer allowance applies
only to that owned Launch, not unrelated writers. Refused/uncheckable agents,
relocated stores or unexpected layouts stop for inspection.

### Signal-only and shakedown installation

Delivery-switch A1 uses the separate preparation and required HOME restoration
in [its procedure](#delivery-switch-run-once).

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live install --kit /home/horde/ad-test/ci-kit-KEY/kit --home /home/horde/ad-test/home --evidence /home/horde/ad-test/ci-install-KEY --backup /home/horde/ad-test/ci-backup-KEY --maintenance-window'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c 'ls -la /home/horde/ad-test/ci-backup-KEY'"
```

Require a passing install verdict and the existing install/store backups
(`install/`, `state.db`). Only for an explicitly authorized obsolete v21 test
store, add `--recreate-v21` to that install command: it backs up the install
and SQLite database, retains original database/sidecar files in
`original-store/`, then lets the exempt installation create the current store.
A current v21 store needs no recreation. Earlier backups remain untouched;
this is not a general schema migration or downgrade procedure.

## Codex readiness matrix

This procedure covers Codex 0.166.0 readiness qualification. Historical campaign
`cr-e37i` (`9cf94db0-b060-469b-88f9-2684c10fba3b`) measured candidate
`7948d94e539ad415f53ebc3b6578e0fae74fa37c`, version
`0.0.0-live.f58e28161fe7`, under `codex-0166-fallback-20s-v2`. Its original
whole-family PASS and 286/286 analysis are historical verdicts, retained for
acceptance under E3 `t1.hm7.k7`'s MI decisions. Those receipts did not
live-qualify the merged source.

Corrected offline analysis under each original profile gives `cr-e37i` (28
captures, v2) 209 pass/81 not credited/0 fail and `cr-e37d` (19 captures, v1)
187 pass/76 not credited/0 fail. Both are `not_completed`: rollout-dependent
pre-input, text-before-Enter, no-session/lifecycle and goal claims lack the new
independent observations; missing-only repairs also cease to hide earlier
incomplete cleanup rows. Per-signal results, analyzer identities and withdrawn
lifecycle credit are in `t1.hm7.64: artifacts/rejudge-1-summary.md` and
`t1.hm7.64: artifacts/rejudge-2-summary.md`.

The actual selected campaign, **cr-e37q**, ran on candidate `50f20d6b` (tree
`f5743e56`), kit SHA-256
`94e4abba5d16527c73e64999c5def622ceead673673dfedb7b8d184f4b8b8fec`, version
`0.0.0-live.f5743e567a91`, profile v3. All attempts were `-1`:

| Phase | Recorded result |
|---|---|
| setup; lifecycle-fresh/reuse-codex/reuse-claude/resume | PASS; all 25 withdrawn lifecycle claims re-earned with full-window observations |
| completed-goal | PASS, including item 4 and the resumed/later/reused chain |
| pre-trust-off | PASS; one person step answered `1`, no hooks step |
| version-unqualified | PASS |
| not-signed-in | **Not credited**; refused before launch on an ancestor `.codex/config.toml` |
| cleanup | **Not credited**; cleanup-1 refused on the never-started Case defect; no cleanup-2 ran |

Spend was Codex 1 (completed-goal's First Input), Claude 0, repair 0; total Epic
Codex spend was 2, with no repair sends authorized. Offline `--complete=false`
analysis of all 10 captures, using analyzer `ac6e8880`, gives
**93 pass/4 not_completed/0 fail**.
Per-signal, identity, authority, spend, earlier-attempt and hand-restoration
receipts are in `t1.hm7.64: artifacts/cr-e37q-summary.md` and its referenced
private captures. Hand restoration and harness fixes earn no new live credit.

**cr-e37r** ran on candidate `ef845e7d` (tree `603363f8`), profile
`codex-0166-fallback-20s-v4`: setup-1 (`codex-readiness-setup`),
not-signed-in-1 and cleanup-1 (last) all passed, with Codex 0, Claude 0 and
repair 0 sends. Setup's install-anchor preflight passed (`anchor_match`).
Offline `--complete=false` analysis (job `j20261207232048-04d323`) gives
**10 pass/0 fail/0 not_completed**: `setup`, `setup/evidence`,
`setup/runtime/phase`, `not-signed-in/evidence`, `not-signed-in/exercise`,
`not-signed-in/runtime/phase`, `not-signed-in/startup`, `cleanup`,
`cleanup/evidence` and `cleanup/runtime/phase` all pass. Not-signed-in and
cleanup are now **credited for this Epic on this candidate only**. No phase
was skipped; no stop, retry or repair occurred. Receipts are in
`t1.hm7.xu: artifacts/cr-e37r-summary.md`.

Per MI decision 3, the `fresh-*`/`reuse-*` pre-input and text-before-Enter
claims, `waiting-path` prefix and `paused-goal` fixture prefix remain **not
credited**. The `cr-e37q` and `cr-e37r` subsets neither qualify whole SR-7.2
nor re-qualify unrelated signals; the
[payload coverage limit](#codex-readiness-setup) also applies.

Original attempts, verdicts, counts and closeout remain in the
[cr-e37i campaign record](codexreadiness/testdata/codex/0.166.0/records/cr-e37i.json),
[cr-e37d provenance](codexreadiness/testdata/codex/0.166.0/provenance.json) and
`t1.hm7.k7: artifacts/qualification-cr-e37i/README.md` (including the real
`e37i`–`e37l` source comparison). The [registered specimens](../../docs/architecture.md#codex-readiness-specimens-reusable-test-fixture)
and modeled controls add no missing live observations. Release still requires
the [exact-candidate full-family rerun](#codex-whole-qualification-and-release-handoff).

Use the [shared kit build](#build-one-identified-kit) for the final product
source plus the frozen Task snapshot, or the release assignment's candidate
snapshot. This family installs the bundled candidate only; it has no
published-tag install option. Keep the matching runtime, admin, installer,
assets and checksums together. The installed version/commit and read-only
store schema are distinct from the kit's base commit, snapshot tree, archive
hash, diff hash and dirty flag. `qualification/source.json` identifies product
build inputs separately from harness changes; `readiness/` pins the tested
send contract. Changing those pins requires contract review. New readiness
setup uses profile `codex-0166-fallback-20s-v41`; v40, v39, v38, v37, v36, v35, v34,
v33, v32, v31, v30, v29, v28, v27, v26, v25, v24, v23, v22, v21, v20, v19,
v18, v17, v16, v15, v14, v13, v12, v11, v10, v9, v8, v7, v6 and v5 remain
available for evidence loading.
Retained cr-e37r, cr-e37q,
cr-e37i and cr-e37d evidence validates under its recorded v4, v3, v2 and v1
profiles, respectively, with original hashes and kit identities. Retained campaigns
cannot run new phases. Unknown or mixed profiles are refused.

The Main Agent supplies the assigned checkout and a fresh host evidence
directory outside repositories. On the development host, freeze that checkout
with the wrapper that forwards `--root`; replace the path and choose a fresh
label:

```sh
python3 -I /home/horde/projects/agent-director-project/.scratch/b.e37/e3/tools/prepare-ci-kit-context.py readiness-kit-KEY --root /absolute/assigned/checkout
```

The context is under `.scratch/b.kii/e2/check-contexts/readiness-kit-KEY` in the
Project Folder. For a harness-only repair of an existing campaign, append its
original version after `linux/amd64` in the generated context Dockerfile's
`CMD`, as the sixth `prepare.sh` argument, before submission. `cr-e37d` used
`"0.0.0-live.2c2a09a8265e"`; retain the original product and readiness hashes
while recording the repair kit's new source identity. Then submit the context
and substitute the returned `JOB_ID` and an absolute output path:

```sh
/home/horde/projects/sysadmin-project/box_admin_dev/box_admin_horde/job-scheduler/bin/jobsched submit --context /home/horde/projects/agent-director-project/.scratch/b.kii/e2/check-contexts/readiness-kit-KEY --name readiness-kit-KEY --channel C0B3X876XSB --memory 8g --network off
/home/horde/projects/sysadmin-project/box_admin_dev/box_admin_horde/job-scheduler/bin/jobsched wait JOB_ID
/home/horde/projects/sysadmin-project/box_admin_dev/box_admin_horde/job-scheduler/bin/jobsched results JOB_ID
python3 -I /home/horde/projects/agent-director-project/.scratch/b.kii/e8r/tools/fetch_kit.py JOB_ID /absolute/readiness-kit-output
```

The scheduler entry is the `prepare.sh` command in the shared build section.
No repository script, binary, test or offline analyzer runs
on the development host. Run the readiness/CLI/runner tests and kit guards in
network-off scheduler containers before packaging. Then follow the shared
[transfer and verification](#transfer-verify-and-install) commands through
`verify-kit`, substituting this kit's output and trusted hash.

### Codex readiness contract pins

The current profile reviews the preamble and selected top-level sections of
`docs/caller-contract.md`. The classification and each section's consumer are
in `codexreadiness/contract_sections.go`; a new, missing, renamed or duplicate
section stops the check. All bytes within included sections, including fenced
examples and subordinate headings, matter. Review the classification when a
new readiness case depends on more of the contract or prose moves between sections.
The row-version and Busy-send coverage/options sections are included whole:
they also define unguarded calls and shared resume/reuse conversation rules.

The kit still carries the whole document. Profiles retain its original bytes
and whole-file SHA-256, so offline analysis recomputes the reviewed section
digest and binds it to both kit manifests. Edits confined to excluded sections
need no profile bump for a new campaign; they do not let an existing campaign
switch its document. The five product source inputs remain pinned whole.

A mismatch names the profile and `contract.go` pin declaration, the actual
whole-document SHA-256 and, when selection succeeds, the actual section SHA-256.
Re-read the changed contract and its dependent cases before updating a pin.
For a dependent change, retain the old profile exactly and assign a new ID;
update the **section** pin with the section digest, not the whole-file digest.
Keep the old selector/classification for any retained section-pinned profile
whose rules differ. Retained whole-file profiles require no document payload
and keep their original hashes and result behavior.

### Codex readiness setup

The MI must authorize VM access and the live campaign, supply a native
Linux/amd64 Codex 0.166.0 payload and its trusted SHA-256, and arrange Codex
subscription and Claude subscription logins in `/home/horde/ad-test/home`.
Setup checks login status without retaining account output, reading credentials
or spending authentication turns. It requires the shared preflight tools and
the selected binary's whole version output `codex-cli 0.166.0`; an older
recorded VM check establishes neither the current version nor a current login.

Templates have no executable field. Setup copies the hash-checked native
payload to `<run-root>/bin/codex` and points the test installation's
[`[launch] codex_path`](../../docs/configuration.md#keys) at it. The signed-in
Codex home stays the same. The VM default `/usr/local/bin/codex` (0.170.0)
is not selected; qualifying it is outside this campaign. Base templates contain
no Startup Prompt: Codex uses `gpt-6.1-sol` at low effort, and prompt-free Claude
seeds use `claude-sonnet-5-5` at low effort.

**Payload coverage limit:** setup stages only that executable, with no
`codex-code-mode-host` companion. The retained campaign's only billed turn
said “Do not use tools”; it supplies no tool-execution coverage. Keep this
procedure within its tool-free readiness scope.

**Unsigned-fixture prerequisite:** before setup, ensure the `not-signed-in`
fixture can run with no configuration at `/etc/codex/config.toml`,
`/etc/codex/managed_config.toml`, `/etc/codex/requirements.toml` or
`<run-root>/work/.codex/config.toml`. The fixture checks only presence, never
contents; a present or uncheckable checked layer stops before negative login
or Start. Stop for the MI's environment decision if any checked layer exists
or cannot be checked. Both the negative login check and template-based Start
use the staged, hash-checked Codex 0.166.0 and the exact argument pair `-c`,
`project_root_markers=[]`, bounding project discovery to the fixture CWD
(`<run-root>/work`). An unrelated ancestor configuration, including the VM
user's normal `~/.codex/config.toml`, does not block this invocation. Never
read, move or change another user's or session's configuration.

**Automatic install-anchor preflight:** before accessing the old store or
moving files, setup compares validated DB-free facts from the kit's own
runtime/admin pair with the test HOME's
`.config/agent-director/install-contract.json`. Both `core_version` and
`core_declarations_sha256` must match; a valid match or genuinely absent
anchor proceeds. Mismatched, unreadable, invalid or unsafe existing anchors,
fact failures and required-evidence failures stop there, leaving `state.db`
and its sidecars at their original paths with unchanged bytes. Require
`raw/install-anchor-preflight.json` in setup evidence: `outcome` is `pass`
or `refused`, with a `reason` and available `runtime_command`/`admin_command`
fact receipts referencing their retained outputs. On refusal or failure to
retain that evidence, stop and hand the available evidence to the MI for its
managed fresh-install decision. Do not move the anchor/store, repair metadata
or retry over partial files.

Exclude retained-store writers before asserting `--maintenance-window`.
Setup refuses retained live, unknown or uncheckable agents, backs up the
installation and SQLite store, preserves original database/sidecar files in
`<backup>/original-store/`, and installs the verified candidate with a fresh
store. Every phase shares that store. This uses the shared installer and
[install contract](../../docs/install.md#choose-the-upgrade-path); the installer
still performs its own validation after a successful preflight. Installation
is not transactional: if it fails after the move, originals remain under
`<backup>/original-store/`, with the installation backup and partial
run/candidate files retained for MI inspection. Setup neither migrates nor
repairs the retained store and promises no automatic restore. The candidate
remains installed after success.

Use a fresh `KEY`. Campaign, backup and each evidence path must be distinct,
new direct children of `/home/horde/ad-test`; setup creates them. Copy the
supplied native payload beneath the test root. Run these commands separately
on the development host; all packaged executable calls run remotely under
`ad-shell`, with the fixed test HOME:

```sh
scp -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no /absolute/native-codex-0.166.0 ad-test:/home/horde/ad-test/ci-kit-KEY/codex-0.166.0
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live codex-readiness-registry'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live codex-readiness-setup --kit /home/horde/ad-test/ci-kit-KEY/kit --run-root /home/horde/ad-test/cr-KEY --evidence /home/horde/ad-test/cr-KEY-setup-1 --backup /home/horde/ad-test/cr-KEY-backup --codex-source /home/horde/ad-test/ci-kit-KEY/codex-0.166.0 --codex-sha256 TRUSTED_CODEX_SHA256 --maintenance-window --attempt setup-1'"
```

Require the setup verdict and retained version/login, schema, candidate and
contract receipts before starting cases. An existing configuration is backed
up as `config-before-codex.toml`. Setup also works on a fresh install without
`config.toml`: it records `config_absent_before`, builds the overlay from an
empty table and writes no config backup. Cleanup returns that file to absent
only if it still matches the overlay; conflicting changes refuse restoration.
Keep the overlay through the last resume and campaign cleanup, since every
launch reads current configuration.

### Codex readiness phases and budget

Each invocation is bounded to nine minutes, including a 90-second cleanup
reserve; each Start has a 100-second limit. Run phases serially under the one
campaign lock. Selection is a registry phase, not an arbitrary case list:

| `--phase` values | First Input cases | Planned Codex sends |
|---|---|---:|
| `fresh-ordinary`, `fresh-separate-enter`, `fresh-immediate` | Fresh then matching resume in each phase | 2 each |
| `reuse-codex-ordinary`, `reuse-codex-separate-enter`, `reuse-codex-immediate` | Finished Codex ID reused as Codex | 1 each |
| `reuse-claude-ordinary`, `reuse-claude-separate-enter`, `reuse-claude-immediate` | Finished Claude ID reused as Codex | 1 each |
| `lifecycle-fresh`, `lifecycle-reuse-codex`, `lifecycle-reuse-claude`, `lifecycle-resume` | No-input pause/resume/reuse chains | 0 |
| `waiting-path` | Conditional fresh waiting-origin `allow_pending` input | 0 or 1 |
| `concurrent` | Up to four separately labeled zero-turn attempts | 0 |
| `pre-trust-off` | `pre-trust-off`, with bounded person continuation | 0 |
| `not-signed-in` | `not-signed-in`, private empty-home negative fixture | 0 |
| `startup-prompt` | `startup-prompt`, prompt in template arguments | 1 |
| `version-unqualified` | `version-unqualified`, version-only wrapper | 0 |
| `paused-goal` | `paused-goal-fixture`, `goal-resumed-resume-none` | 1 |
| `completed-goal` | `completed-goal-fixture`, `goal-resumed-resume-none`, `goal-later-resume-none`, `goal-reused-reuse-codex-none` | 1 |
| `cleanup` | Restore configuration after all cleanup obligations are resolved | 0 |

Run the nine prompt phases with a distinct evidence directory and attempt ID
for each. Replace `PHASE` with one exact table entry and `ATTEMPT` with a fresh
simple identifier such as `fresh-ordinary-1` (no dots or path separators):

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live codex-readiness-run --kit /home/horde/ad-test/ci-kit-KEY/kit --run-root /home/horde/ad-test/cr-KEY --evidence /home/horde/ad-test/cr-KEY-ATTEMPT --phase PHASE --attempt ATTEMPT'"
```

Ordinary and separate-Enter cases first observe readiness without input. The
latter retain `after_text` evidence proving no submission before the single
Enter-only send. Both use the [shared absence and through-exit checks](#codex-readiness-evidence-and-verdicts).
Each of the three counted fresh inputs plants the word its
paired resume must remember; there are no extra seed/calibration prompts.
The runner retains a finite owned tmux keeper through dependent resumes within
the phase. Reuse phases create and finish their own zero-input seed. Lifecycle
item4 requires a successful pause with the owned row `ended` and the launch's
exit verified, then either resuming the same saved conversation or proving the
zero-input Start saved none. SessionEnd is optional after that verified pause.

The no-session branch passes only when the bound ended row explicitly records
null session and transcript, complete bounded evidence shows no owned rollout
in the Start's window, `resume` exits nonzero with `ErrNoSessionId` on stderr,
and a no-input reuse of the same instance reaches `waiting` and passes its
role, identity, no-input and exit checks. Missing or failed reads do not prove
absence and leave coverage `not_completed`; contradictory evidence remains
`fail`. A recorded session still requires same-conversation resume;
`ErrNoSessionId` for it is a contradiction. The no-session result supplies item4
coverage without claiming saved-conversation continuity.

For `lifecycle-resume`, create and finish a zero-input Codex seed first.
With a saved session, run the existing lifecycle resume Start and prove
same-conversation continuity. Otherwise, use the seed as the first Start
under the five conditions above, record one refused `resume` as no-session
evidence, and follow it with same-ID no-input reuse. This branch adds no sends
and registers no launch for the proven refusal. The direct resume registers
a provisional cleanup owner, dropped only on proven nonzero `ErrNoSessionId`
on stderr; an unexpected or unproven outcome keeps the cleanup obligation
and stops before reuse. Historical unexited entries follow the
[cleanup proof](#stop-and-cleanup-rules) below.

See the [caller contract](../../docs/caller-contract.md) for product pause,
resume and finished-ID reuse.

An immediate input is the next foreground operation after its own Start
returns: no marker wait, readiness wait or synchronous status/get/pane read
may intervene. The independent poller runs throughout and cannot gate that
send; its command records may interleave. Check all four entries of
`immediate_coverage_by_kind`, including their Start/send references:

| Start kind | Phase containing its immediate witness |
|---|---|
| `fresh` | `fresh-immediate` |
| `resume` | `fresh-immediate`, after its counted seed and pause |
| `reuse-codex` | `reuse-codex-immediate` |
| `reuse-claude` | `reuse-claude-immediate` |

After the immediate phases pass, invoke `waiting-path` with all three captures
(and any retained partial attempts plus their compatible repairs). It requires
passing four-kind immediate coverage. It skips input if an immediate send
already first read waiting; otherwise it spends the one planned waiting share
after status reports waiting:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live codex-readiness-run --kit /home/horde/ad-test/ci-kit-KEY/kit --run-root /home/horde/ad-test/cr-KEY --evidence /home/horde/ad-test/cr-KEY-waiting-1 --phase waiting-path --attempt waiting-1 --imports /home/horde/ad-test/cr-KEY-fresh-immediate-1,/home/horde/ad-test/cr-KEY-reuse-codex-immediate-1,/home/horde/ad-test/cr-KEY-reuse-claude-immediate-1'"
```

Run the four lifecycle phases with the generic phase command. If immediate
evidence has no concurrent-move witness, run `concurrent`: at most four
70-second zero-turn attempts across the campaign may aim at the marker, type
`no_enter` text and pause to clear it. `zero-attempts.json` persists each attempt
before its Start; failed or interrupted attempts remain consumed across repairs.
Missing or invalid counts refuse work. Each attempt must prove no prompt was
submitted before or after pause. It cannot replace any First Input or
waiting-path observation.

| Prompt-capable send share | Maximum Codex sends |
|---|---:|
| Planned First Inputs: three per Start kind | 12 |
| Conditional planned waiting-path input, once per campaign | 1 |
| Affected-case reruns after harness repairs | 5 |
| Campaign cap, including the startup/goal shares below | 18 |

These registry ceilings grant no extra sends: the selected campaign's
[MI-approved scope and budget](#codex-readiness-matrix) govern each invocation.
The generic 18-send ceiling does not enlarge its one-send allowance.
Claude's cap is zero. Every prompt requests one word. The run-root
`counts.json` checks share/total limits and persists each charge before issuing
the send; errors and uncertain results remain charged. Separate-Enter charges
only its submitting Enter; `no_enter` text and non-prompt pause controls add no
charge. Counts never reset or decrease across phases/attempts. This is a
cumulative send count, not provider reconciliation; independent message checks
still reject unexpected input.

Task 2 has five shares, each capped at one: `startup`, `paused-goal`,
`completed-goal`, `startup-contingency` and `paused-goal-contingency`. The
full-family campaign cap is **18 Codex/0 Claude across
matrix, waiting, repair and Task 2 combined**, subject to the MI's approved
scope. Share maxima are not additive
allowances above that cap. The same persisted `counts.json` checks admission
and rechecks at issue, publishing one charge immediately before each
prompt-capable command, including the Startup Prompt spawn, whatever its result.
There is no reservation, refund, reset, provider reconstruction or borrowing.

For `startup-prompt` or `paused-goal`, `--repair` selects that phase's named
contingency. It requires the original fixture's charge, matching immutable
started/finished receipts, sealed evidence and an eligible recorded non-PASS
verdict. An attributable `not_completed` verdict is eligible; a paused-goal
load-FAIL also requires its bound incomplete-phase evidence and independent
verification of the diagnosed RPC indentation-only difference. That exception
revalidates artifact integrity, semantic RPC equality and the complete helper
exchange; a recorded failure reason alone grants nothing. PASS, missing proof
and measured product failures refuse. Each contingency is single-use; it does
not refill the original share. There is no completed-goal contingency.
Goal RPC, person and no-input lifecycle controls add no charge. Further paid
work outside these gates or beyond a used share/cap needs the MI; an items-1–5
rerun also requires fresh MI authorization.

For an MI-authorized matrix harness repair, use the same run-root, a new immutable
evidence path and attempt, and add `--repair` to the affected phase command.
Already charged cases consume repair shares; unissued cases retain planned
shares. A fresh/resume repair repeats the pair and must fit the remaining cap.
Substitute the authorized phase and a fresh repair identifier:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live codex-readiness-run --kit /home/horde/ad-test/ci-kit-KEY/kit --run-root /home/horde/ad-test/cr-KEY --evidence /home/horde/ad-test/cr-KEY-REPAIR_ATTEMPT --phase AFFECTED_PHASE --attempt REPAIR_ATTEMPT --repair'"
```

There is no automatic replay, extra pending-targeting prompt or second waiting
share. The same `--repair` form selects a gated startup/paused-goal contingency;
zero-prompt startup reruns use fresh attempts without changing counts. Keep
failed and incomplete captures. Follow the common
[stop and cleanup rules](#stop-and-cleanup-rules) before any further attempt.

### Codex startup cases and person continuation

Run each added phase with the generic phase command above and a fresh attempt
and evidence path. Startup execution has a four-minute work bound inside the
shared nine-minute phase and cleanup reserve. Only `pre-trust-off` reads panes;
machine records determine readiness and no-input results in every case.

`pre-trust-off` creates an exclusive `untrusted-ATTEMPT` folder with
`.readiness-trust-root`, selects that project marker, and spawns with
`--no-pre-trust`, without a Startup Prompt. It refuses pre-existing trust entries
for that folder and saved ancestor decisions. The pinned 0.166.0 trust path
distinguishes folder consent from hook trust; read-only/never flags remain in
place. A startup composer can precede folder consent and proves no bypass.
Accepting trust may persist the owned project entry in Codex's configuration.
After all owned exits, cleanup removes only its exact new trusted-only entry,
preserving unrelated bytes; unexpected settings, encoding or concurrent change
leave cleanup unresolved.

Before publishing each logical person step, the phase requires a bound pane
process, pending/watched/no-marker evidence and a nonempty actual pane whose
digest stays unchanged for one second. A missing agent PID before report-in is
permitted. Blank or changing draws grant no answer authority. Waiting before
the first trust answer records `trust-screen-not-shown` as `not_completed` and
sends nothing; waiting at the optional hook step needs no further answer.
Keep the phase running while a second remote invocation reads its latest request:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c 'cat /home/horde/ad-test/cr-KEY/person-pre-trust-off-1-0-request.json'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c 'cat /home/horde/ad-test/cr-KEY-pre-trust-off-1/PANE_STDOUT_REF'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live codex-readiness-person --run-root /home/horde/ad-test/cr-KEY --attempt pre-trust-off-1 --person-step 0 --person-republish REPUBLISH --person-action trust-folder --person-text ACTUAL_SELECTION --pane-sha256 OBSERVED_DIGEST'"
```

Here the running phase used attempt `pre-trust-off-1`. Replace `PANE_STDOUT_REF`
with that request's `pane.stdout`, `REPUBLISH` with its `republish` (omitted means
0), and use its `pane_sha256` only after understanding the retained pane. Select
today's folder-trust answer; never guess or send a blind Enter. The selection is
at most eight bytes with no CR, LF or NUL; the phase supplies Enter.
`codex-readiness-person` only publishes a complete exclusive answer. The running
phase rechecks the pending launch and sends it once with
`--allow-pending --expect-pane-sha256`. Each logical step has one 60-second
deadline covering stable draws, publication, answer and requested re-observations.

If the retained view needs another look, publish an `observe-again` selection
against that current revision/digest, with empty text:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live codex-readiness-person --run-root /home/horde/ad-test/cr-KEY --attempt pre-trust-off-1 --person-step 0 --person-republish REPUBLISH --person-action observe-again --pane-sha256 OBSERVED_DIGEST'"
```

This sends no keys and permits at most eight additional reads per logical step.
Reread the latest request and its new `pane.stdout` before answering. Its revision
advances even if the actual digest is unchanged; old revisions cannot answer it.
Neither the step nor its deadline advances. Immutable receipts use
`person-ATTEMPT-STEP-rN-{request,answer}.json` for revisions above zero; initial
receipts omit `-rN`. The latest request retains its unversioned filename.
If hooks review appears, read request `person-pre-trust-off-1-1-request.json`
and its new pane, then repeat the answer command with `--person-step 1` and
its current revision, digest and `--person-action skip-hooks`. Never choose
Review hooks or always allow. There are at most two logical answer steps.

An exit-1 `ErrSubmissionUnconfirmed` person send may continue to observation
only with explicit `keys_sent:true`, `submission_confirmed:false`, no
`err_details.outcome` key (even null), and no timeout or spawn error. The
retained JSON stderr is bounded to 16,384 bytes and integrity-checked. Never
resend that answer. Waiting/current marker/move and zero turn starts must still
follow; accepted keys alone prove neither readiness nor absence of a prompt.
If the screen cannot be safely answered, leave it
unanswered: the running phase times out and owns cleanup. Report incomplete
evidence and any unresolved exit; do not start a replacement watcher or phase.

`not-signed-in` creates a private empty `unsigned-ATTEMPT` home under the run-root,
selects it as `CODEX_HOME` through template `extra_env`, clears supported
auth/provider selectors and refuses unsupported inherited settings. It applies
the [unsigned-fixture prerequisite and bounded invocation](#codex-readiness-setup).
Its sanitized negative login receipt must establish no login in that exact home
and CWD. Never log in, copy credentials or answer onboarding. Submit no input;
observe no waiting through effective pending grace plus eligible 250 ms samples, retaining
pending/`unreported`, or prove an actual earlier exit. Invalid fixtures, short
observations and missing samples stay incomplete. Cleanup uses kill.

`startup-prompt` puts its one unique, one-word-reply prompt in a run-owned
template. The base `050aee2d` “Spawn states” oracle is packaged at
`readiness/base-050aee2d/usage.md`; no paid base run is needed. Require sampled
pending → working → waiting, never waiting before working, and no Readiness
Record, `readiness_unavailable` or generated Codex Log Folder. A missed state
remains incomplete. The [shared through-exit check](#codex-readiness-evidence-and-verdicts)
also applies to this one-prompt fixture.

`version-unqualified` temporarily selects a run-owned wrapper through
`launch.codex_path`. Only the single `--version` call returns `codex-cli 0.165.0`;
all other arguments exec the real pinned 0.166.0 payload. Require
`pending` on status/get/list/get-many and
`readiness_unavailable: version_unqualified` on status/get/get-many only, with
no waiting through the recorded bound. Retain wrapper/real hashes, configuration
delta, kill and actual-exit evidence, and exact configuration restoration before
another phase.
For the three zero-prompt startup cases, an absent agent PID can use only the
explicitly opted-in, same-launch pane PID/start plus `process_exited` and a fresh
process-exit check. A recorded agent identity always takes precedence. Startup
Prompt instead binds its late recorded agent before pause and exit checks; it
has no pane fallback. Missing or replaced identities leave evidence incomplete
or contradictory, never a claimed exit.

### Codex goal cases and kill-only cleanup

Each goal phase makes its own fresh Watched Start, observes waiting, sends its
one counted fixture prompt and waits for completion/waiting. It collects before
pause, requires pause success/ended and actual exit with a canonical saved
session ID/transcript, and applies the [shared through-exit check](#codex-readiness-evidence-and-verdicts).
The two fixtures never share a thread or use the Startup Prompt thread.
The owned tmux keeper remains available across these pauses and resumes.

Only then does the bounded local 0.166.0 `app-server` helper run in that fixture's
same home/CWD. It uses initialize (`experimentalApi=false`), initialized,
`thread/goal/set` with explicit `paused` or `complete` and no `origin`, then
`thread/goal/get`. Matching set/get receipts and helper exit must precede TUI
resume. No database edits, active goal, thread load/fork/start, turn RPC, extra
prompt or accepted goal-resume choice is allowed. A goal rollout event is not
required. Missing helper responses or steps that never ran stay `not_completed`;
captured wrong identities/statuses or unexpected turns fail. Invalid fixtures
or unsafe continuation stop for the Main Agent.

No-input goal resumes, completed-goal's later resume and its reuse opt into pane
process binding before their first ownership bind. If the agent PID/start stays
SQL NULL, `launch_process` separately retains the actual pane root's PID/start
and two indexed, ordered store snapshots around its live argv read. Agent fields
remain NULL; no pane identity is copied into them. Resume argv must name the
native executable, `resume` and the saved canonical thread; reuse argv must name
the native executable. A real agent record takes precedence. If it arrives late,
the original capture stays immutable: `before_agent` retains it while a fresh
complete `after` binds the actual agent, or a later indexed `ended` capture proves
the transition after an earlier pane argv read. Partial or replaced identities
refuse; unavailable proof stays incomplete.

For `paused-goal`, the same-thread preflight must prove `goal_paused`, then the
resumed Start must remain pending/`resume_goal` for three seconds at 250 ms.
An unrelated conservative location/server failure cannot supply this proof.
**Arm kill-only cleanup before resume on every path**, including cancellation,
timeout and uncertain/error returns. Never pause, read its pane, send text,
send-keys or Enter to that resumed launch: Enter can start a billed goal turn.
The runner uses the tested release's same-user/socket
[kill/sweep/status sequence](../../docs/caller-contract.md),
checking the original launch and actual process exit. With no recorded agent,
the opted-in pane process also needs that same launch's `process_exited` cause
and a fresh PID/start exit check. `missing` alone proves no exit. Final snapshots
are immutable `raw/final-<owned prefix>-store.json`, with the prefix containing
the instance and launch token so later Starts cannot collide. Retained old
snapshots can recover cleanup authority only; absent historical argv/binding
proof cannot become a behavioral pass. Unresolved cleanup blocks qualification;
retain resources for inspection.

For `completed-goal`, preflight proves `goal_complete`; resume reaches waiting
without input and is paused successfully to ended, retaining that session ID
and transcript. A later resume must name the same session in its actual launch,
keep its ID, reach waiting without input and be paused again. Finally same-ID
reuse reaches waiting without input and is paused. Collect before every reclaim
and verify each actual exit. This chain supplies item 4 after a resume and spends
no additional turn. The original no-session resume-seed refusal cannot supply it.

### Codex readiness evidence and verdicts

Collection is automatic inside setup/run and before launch files are reclaimed;
there is no separate readiness collection verb. Each capture contains
`manifest.json`, `commands.jsonl`, indexed raw artifacts and schema-1
`raw/readiness.json`: product/kit/profile receipts, both provider versions,
store/instance/life/launch/process/session identity, status samples and command
windows, Readiness Records/Logs, markers/trail events, owned rollout boundaries,
counts and cleanup facts. A fresh waiting row can have no session or rollout
before a real hook. Panes remain diagnostics, never the verdict oracle.

The shared oracles apply to live validation and file-only analysis:

- **Independent absence (CR-1).** Empty product session/transcript fields do not
  prove rollout absence. Before each Start, the collector resolves the effective
  Codex home through the tmux launch environment (`CODEX_HOME` or `HOME/.codex`)
  and retains a baseline, compared at every capture. It scans the window's
  `sessions/` date folders and flat `archived_sessions/`, with no symlinks.
  Date selection covers every UTC offset in [-12h, +14h] (UTC ±1 day), without
  trusting the local zone. Snapshots record `local_offsets` (currently
  `[-43200, 50400]`) and `dates`; analysis requires the full window and every
  mandatory date. An owned saved resume transcript is checked directly even
  outside those date folders.
  Attribution reads only the first `session_meta` record. Bounds are two
  seconds, 4096 entries, 64 KiB per header and 8 MiB total header reads;
  reaching a bound is incomplete. Owner-only directories are accepted;
  world-writable directories are always rejected. Group writes are accepted
  only when the directory's `gid` equals `observer_egid`, the user-private
  group case under Ubuntu's default umask 002. Older observations without
  gid/egid retain the strict no-group-write rule.
- Each capture retains `rollout_observation` and indexed
  `rollout_observation_ref`. The observation holds `identity`, the exact
  `start`, `baseline_ref`, `baseline` and `snapshot`. The baseline binds
  store/instance/socket, home/selector, owner and CWD; saved resumes additionally
  retain `resume` and `resume_prefix_sha256`. Snapshots retain observation
  and Start-window times (`started`/`ended`, `from`/`until`), directory
  `roots`, `entries`/`header_bytes`/`excluded` counts, `candidates`,
  `complete` and `problems`. Roots retain absent status or file metadata;
  candidates retain path, file metadata, session, CWD, version, creation time
  and resume status. Unrelated histories contribute aggregate counts, not
  retained paths or bodies. A same-Start/window attributable unbound rollout
  contradicting no-input/no-session is `fail`; missing, unreadable or ambiguous
  observation is `not_completed`. This governs all no-input/no-session
  consumers, including reused and completed-goal Starts. Retained evidence
  missing the observation receives no such credit.
- **Pause outcome (CR-2).** An attributable completed unsuccessful pause command
  or contradictory non-ended final state is `fail`. Absent/interrupted proof
  is `not_completed`. Evidenced failure survives live finalization and
  compatible later passing attempts, in either import order, across matrix,
  lifecycle, startup and goal cases. The missing-only supersession rule below
  remains narrower; every attempt still owes its own cleanup.
- **Whole input through exit (CR-3).** Matrix and planned-waiting input use the
  same check as one-prompt startup/goal fixtures: exactly one whole input and
  completed turn through `ended`. Ended must preserve After's bytes and
  Start/session/transcript binding, with no additional user input or
  automatic/model turn. Live acceptance and adoption of Ended as a resume
  baseline wait for this check. It changes evidence validation, not send
  charging.

`fresh-ordinary` also inventories the watched Start's Codex Log Folder after
its already-counted turn and before pause: direct regular-file names/bytes,
observed sidecars and total, bound to Start and charge. Traversal follows no
symlinks, is nonrecursive, and is bounded to 256 entries and two seconds.
Partial/unsafe/missing inventories cannot supply size coverage; this adds no
turn. A complete inventory may observe sidecars absent; it must include the
0.166.0 `codex-tui.log` and `logs_2.sqlite`. Export preserves original per-file
bytes/total, Start/session, generated folder, capture window and completeness.
Missing, failed or partial inventory is not zero. This bounded metadata inventory
is neither an atomic disk snapshot nor a growth bound.

Delay means first waiting-status **return** minus first Readiness Marker time
on the VM UTC clock, with a fixed 250 ms status schedule. Retain precision,
command start/return windows, actual sampling gaps and overruns. Exports keep
each Start's kind, role and attempt (including lifecycle/repair Starts), avoid
duplicate Start counting, and give per-kind count/minimum/median/maximum in
milliseconds. Missing, negative or incomparable times are invalid evidence,
never zero-duration samples.

Original exact `cr-e37i` four-kind delays and the complete file/sidecar
breakdown are in `t1.hm7.k7: artifacts/qualification-cr-e37i/release-content.txt`.
Historical `cr-e37d` measurements remain in its
[provenance and captures](codexreadiness/testdata/codex/0.166.0/provenance.json).
Those numbers measure the original live files, not projected fixture files or
the new build. The [current-evidence summary](#codex-readiness-matrix) links the
new subset's receipts; unrun measurements are missing, never zero.

Live commands write a phase verdict and, after finalization, `derived/` reports.
For file-only combined analysis, replace `CAPTURES` with the comma-separated
absolute paths of **every** setup, phase, repair and cleanup capture; use a
fresh output directory. Run this through the same host-to-VM wrapper below,
or the kit's analyzer in a network-off scheduler with copied evidence:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live codex-readiness-analyze --captures CAPTURES --out /home/horde/ad-test/cr-KEY-report-1 --complete=true'"
```

`--complete=false` judges selected phases only. Reports are `report.json`,
`verdict.json`, `report.txt` and `measurements.json`; stdout carries the verdict.
Exit 0 means pass, 1 means fail/incomplete or an execution/report error, and 2
means invalid CLI usage. Missing evidence/exercise is `not_completed`;
contradictions remain `fail`, including when other evidence is missing. A
compatible completed same-phase repair can supersede missing-only results,
retaining original diagnostics and `superseded_by`; it cannot erase a failure
or discharge another attempt's cleanup obligation. For a
[proven never-launched owner](#stop-and-cleanup-rules), analysis resolves that
obligation only after importing a compatible, fully passing campaign cleanup
that started after the original attempt finished. The original incomplete row
remains in history. Captures are processed by recorded start time, independently
of import order; incompatible imports still fail.

Required immediate adjacency is per kind: another kind, a delayed input, the
planned waiting input or a zero-turn attempt cannot fill it. At least one
immediate first read must be pending. With no immediate waiting-origin input,
the separate planned input must first read waiting. Missing required path or
exercise stays `not_completed`; an intervening wait rejects an immediate pass.
`ad.send_keys.called.row_state` selects the source-bound result profile, not a
later error's state or a base-build comparison. Current waiting-origin ordinary
fallback and pending fallback use the pinned 20-second observation contract:
`{}` after turn-start proof or the documented
`ErrSubmissionUnconfirmed`; whole-input/turn evidence is checked independently.
Retained profiles through v21 keep their waiting transport-only `{}` rule.
An uncertain send is observed without resubmission, never upgraded to transport
success because a reply appeared.

Concurrent-move evidence requires a pending-origin send and the same Start's
Readiness Move inside the VM command start–return window. The whole millisecond
trail timestamp bucket must fit; an ambiguous edge is unobserved. This does
not order the move against admission or use send-trail emission time as the
call window. The deterministic admission-race test is separate evidence.
Unobserved concurrency stays `not_completed` with its attempt count.

After the last resume and any authorized repair, run campaign cleanup, then
analyze all captures. Cleanup follows the common rules below and cannot be
replaced by deleting the run-root:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live codex-readiness-run --kit /home/horde/ad-test/ci-kit-KEY/kit --run-root /home/horde/ad-test/cr-KEY --evidence /home/horde/ad-test/cr-KEY-cleanup-1 --phase cleanup --attempt cleanup-1'"
```

Cleanup history remains in the linked
[cr-e37d provenance](codexreadiness/testdata/codex/0.166.0/provenance.json).
Campaign cleanup and `closeCampaign` skip a retained Case whose Start never
ran: its Start is wholly zero, its After identity is empty, and its readable
sealed command log contains no spawn or resume except exact Starts of other
retained Cases. Partial evidence still refuses. This is distinct from the
[never-launched registered owner proof](#stop-and-cleanup-rules).

On the development host, set `READINESS_EVIDENCE` to the assignment's fresh
absolute private destination outside repositories (not this runbook's earlier
Claude campaign path). Collect each exact attempt path separately, including
nonpasses; `ATTEMPT` below is the identifier used above:

```sh
READINESS_EVIDENCE=/absolute/assigned/readiness-evidence
mkdir -m 700 "$READINESS_EVIDENCE"
mkdir -m 700 "$READINESS_EVIDENCE/campaign"
scp -r -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test:/home/horde/ad-test/cr-KEY-ATTEMPT "$READINESS_EVIDENCE/"
scp -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test:/home/horde/ad-test/cr-KEY/campaign.json ad-test:/home/horde/ad-test/cr-KEY/counts.json ad-test:/home/horde/ad-test/cr-KEY/zero-attempts.json ad-test:/home/horde/ad-test/cr-KEY/closed.json "$READINESS_EVIDENCE/campaign/"
scp -r -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test:/home/horde/ad-test/cr-KEY/attempts ad-test:/home/horde/ad-test/cr-KEY-report-1 "$READINESS_EVIDENCE/"
```

If cleanup did not close, collect the existing records and report the absent
`closed.json`; never manufacture one. Keep private originals and backups out
of git. Test owners alone select and scrub controlled specimens, preserving
joins, exact inputs, timestamps and hashes with truthful provenance. Give the
Main Agent durable versions, per-case verdicts, logs, measurements, counts and
cleanup outcomes to attach through bees. Later qualification may carry these
results only with the same product source and retained snapshot/diff identities;
changed product source requires MI budget authorization for a new matrix.

### Codex whole qualification and release handoff

The [current-evidence summary](#codex-readiness-matrix) owns campaign results.
For a new candidate use the [identified-kit procedure](#build-one-identified-kit),
[transfer/verification](#transfer-verify-and-install) and
[readiness setup](#codex-readiness-setup). Run the registry phases serially;
there is no all-phases verb.
For a release candidate, repeat the authorized full family on the release
assignment's exact verified payload and evidence destination: all matrix phases,
conditional waiting/concurrent work, all six added phases and cleanup. A selected
rerun uses the generic phase command with only the affected `--phase`, a fresh
attempt/evidence directory and the same run-root counts. It grants no new share.

If a future qualification carries over another campaign, require demonstrated
equal product build inputs/toolchain/platform and compatible exact product/Codex
versions. Preserve each run's own recorded profile and original hashes/kit
identity. Retained `cr-e37d` v1 captures remain under their own profile; they
did not carry over to `cr-e37i`. Supply source receipts for **every** actual kit
used in the selected campaign or campaigns, including repair kits. Equal stamps
or a same-source assertion cannot
replace comparison of base/snapshot/archive/diff/full inventories and entry
modes/types. Non-test/doc build, installer or runtime differences fail and need
an MI-authorized items-1–5 rerun on the final build. Missing proof is incomplete.

Each `--source-kits` root contains unchanged `kit.json`,
`qualification/source-inventory.json`, exact `qualification/source.diff` matching
the kit's recorded SHA-256, and, for differing trees,
`qualification/source-tree.records`. New kits package these. For an old kit,
make a separate supplemental directory beside it containing unchanged copies
of kit.json/inventory and the retained exact diff; leave the kit and captures
untouched. In a network-off scheduler container holding the original Git snapshot,
write the supplemental tree receipt with:

```sh
git -C /absolute/retained/source-repository ls-tree -rz --full-tree ORIGINAL_SNAPSHOT_TREE > /absolute/supplemental-source/qualification/source-tree.records
```

Use that kit's `snapshot_tree`, never HEAD or a filtered listing. The loader
reconstructs the full Git root before applying the build inventory's exclusions
for `.scratch`, `tickets`, `.ad-test-ssh` and `.release-work`. This binds original
mode/type/object IDs even when the old kit did not index the receipt. It compares
all remaining content and entry differences; `source_proofs` retains
`tree_entries_ref`/`tree_entries_format`, and `source_differences` names
`changed_files`, `mode_changed`, `type_changed` and classification. An unavailable
original snapshot/diff cannot be replaced by fabricated receipts or restamped
metadata. Supply the supplemental directory as a source root.

Import every immutable setup/phase/repair/cleanup capture from the selected
campaign or campaigns. Matrix and other-case selections may name the same
campaign, as in `cr-e37i`.
Use the existing [evidence collection](#codex-readiness-evidence-and-verdicts)
commands separately for each run; keep campaign records in distinct subdirectories
of the assignment's `READINESS_EVIDENCE`. `CAPTURES` is their explicit
comma-separated absolute VM paths, `SOURCE_ROOTS` the source receipt directories,
and campaign IDs come from each `campaign.json`:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live codex-readiness-qualify --captures CAPTURES --source-kits SOURCE_ROOTS --matrix-campaign MATRIX_CAMPAIGN_ID --other-campaign OTHER_CAMPAIGN_ID --out /home/horde/ad-test/cr-KEY-qualification-1'"
scp -r -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test:/home/horde/ad-test/cr-KEY-qualification-1 "$READINESS_EVIDENCE/"
```

The same file-only command may run with copied inputs in a network-off scheduler,
never on the development host. It reruns the shared analyzer per campaign;
duplicate imports add no sends or timing samples. Full PASS requires its complete
passing four-kind immediate adjacency/first-read-path map and item-3 judgment,
required pending/waiting observations and concurrent move, plus all eight added
signals: `pre-trust-off/startup`, `not-signed-in/startup`, `startup-prompt/startup`,
`version-unqualified/startup`, `paused-goal/fixture`, `paused-goal/resume`,
`completed-goal/fixture`, `completed-goal/item4`. The planned waiting-path prompt
and zero-turn attempts retain separate roles and cannot fill an immediate slot.
No second path tally overrides the shared judgment. Observed failures retain
precedence while incomplete reasons, attempt history and cleanup remain visible.

Whole item 4 requires the [captured no-session branch](#codex-readiness-phases-and-budget) for fresh
and both reuse kinds. A captured fresh/reuse saved-session branch fails its named
`item4-observed` result and goes to the MI as an SR-5.1 finding. After-resume
coverage requires the completed-goal chain. SR-5.3's saved-empty branch remains
a modeled harness-mutation control with `live_observed:false`.

The fresh output directory contains `qualification.json`, `verdict.json`,
`release-content.txt`, `derived-index.json`, `runs/<campaign-id>/` with the four
shared reports, and `sources/<snapshot-tree>-<diff-sha256>/` with kit.json,
source-inventory.json, source.diff and any source-tree.records. Retain each run's
original manifests, commands and indexed raw files alongside it: person request/
answer boundaries, startup templates/oracle/wrapper/config delta, goal RPC/location/
preflight, resume/reuse argv, optional `launch_process`/`before_agent`, final
per-launch snapshots, counts and actual-exit cleanup evidence. Also collect
each existing run-root person request/answer publication, including every
revision; immutable versions are indexed in each capture's `raw/`. Replace
`ATTEMPT`/`STEP` with the actual handoff, and use the campaign subdirectory from
the shared collection procedure. Record an absent answer on abandonment:

```sh
scp -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test:/home/horde/ad-test/cr-KEY/person-ATTEMPT-STEP-request.json ad-test:/home/horde/ad-test/cr-KEY/person-ATTEMPT-STEP-answer.json "$READINESS_EVIDENCE/campaign/"
```

For revisions above zero, collect each existing
`person-ATTEMPT-STEP-rN-answer.json` separately. The unversioned request is only
the latest view; retain the indexed raw requests/accepted selections as well.

`release-content.txt` is an unpublished handoff, even when packaging succeeds.
Fail or `not_completed` still exits nonzero. It gives all four Start kinds'
count/minimum/median/maximum in milliseconds, the linked 250 ms/raw-gap convention,
exact versions/source identities, and validated original folder-size breakdown
and capture context. `qualification.json` and per-run reports retain every
case/item, immediate map, profile, separate Task/share counts and raw references.
Subsets, missing evidence, invalid carry-over or unresolved cleanup cannot PASS.
Keep private raw evidence uncommitted. The Main Agent attaches durable evidence
and release content to the Epic through bees; this procedure publishes no notes.

## Prepare qualification authority and evidence

This section initializes E8 authority. Delivery-switch uses only
[its isolated initialization](#delivery-switch-run-once), with no ci or prior imports.

Use one fresh `KEY` for this qualification; examples use first-attempt `a1`.
For the MI-authorized a6, replace `a1` with `a6` throughout evidence/collection
paths and use the prior-ledger initialization below. These are template tokens,
not shell variables.
Phase directories must be immediate children of `/home/horde/ad-test`, outside
the only permitted test HOME, `/home/horde/ad-test/home`. Keep the verified kit
at `/home/horde/ad-test/ci-kit-KEY/kit` and its archive beside it as above.
Use host destination
`/home/horde/projects/agent-director-project/.scratch/b.kii/e8/live/KEY/a1/`.

Before input, transfer the compatible sealed ci capture and scheduler-evidence
bundle from their verified private host directories:

```sh
scp -r -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no /absolute/ci-capture ad-test:/home/horde/ad-test/ci-qualified-KEY
scp -r -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no /absolute/scheduler-bundle ad-test:/home/horde/ad-test/q-KEY-scheduler
```

In commands below, replace `CI_CAPTURE` with
`/home/horde/ad-test/ci-qualified-KEY` and `SCHEDULER_JSON` with
`/home/horde/ad-test/q-KEY-scheduler/scheduler.json`. Ordinary phase
imports require identical qualification run, candidate, product, provider and
kit; prior attempts also require the explicit previous-summary link. Before
consumer dispatch, every ordinary producer must pass fresh whole-phase analysis,
with no failed verdict or incomplete judgment, including nested rows. Passing
selected facts cannot authorize importing a partial or failed producer; retained
evidence still supplies diagnosis and gaps. The ci
exception preserves its original capture/candidate/kit while requiring the
same actual product build inputs, platform/toolchain and exact Claude version.
Captures 1–5 cannot qualify the revised order point. Importing ci proves no
typed-control comparison.

`kit.json` supplies `base_commit/snapshot_tree` as `CANDIDATE`, and the trusted
archive SHA-256 is `KIT_SHA256`. `qualification/source.json` supplies `PRODUCT`:
the digest of the runtime/admin Go build graph, module pins, platform and
toolchain. `PROVIDER` is the complete `provider_version` string, including its
spaces and parenthesized suffix; `CI_RUN` comes from ci's manifest. `CI_ACTUAL` is
its observed parent starts (currently 6, never an assumed reservation of 7).
Check these records as data against the build's full inventory. Harness-only
changes can preserve product identity; matching version stamps alone cannot.

For an original ci kit without `qualification/source.json`, supply its original
inventory/build log using `source_witnesses` in [scheduler evidence](#scheduler-evidence).
Never reconstruct an old source identity from the current checkout or restamp
an old capture. Retain the source archive digest, snapshot, build job and
Environment Record with each kit.

On the development host, initialize the absent ledger only after those values
and the [shares](#phase-selection-and-turn-accounting) have been checked:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-registry'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-init --ledger /home/horde/ad-test/q-KEY-ledger.json --qualification-id KEY --attempt a1 --candidate CANDIDATE --product PRODUCT --provider \"PROVIDER\" --kit-id KIT_SHA256 --kind shakedown --ci-capture CI_RUN --ci-turns CI_ACTUAL --dialog-cases D1,D2,D3,D4,D5,D6'"
```

For the authorized changed-kit a6, use a fresh key, ledger and backup paths.
Through the same VM `ad-shell` invocation, initialize instead with:

```sh
/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-init --ledger /home/horde/ad-test/q-KEY-ledger.json --qualification-id KEY --attempt a6 --candidate CANDIDATE --product PRODUCT --provider "PROVIDER" --kit-id KIT_SHA256 --kind shakedown --ci-capture CI_RUN --ci-turns CI_ACTUAL --dialog-cases D1,D2,D3,D4,D5,D6 --prior-ledger ORIGINAL_A5_LEDGER
```

`ORIGINAL_A5_LEDGER` is the explicit absolute path to the unchanged, settled a5
ledger, including its nested original a4/a3/a2 ledgers. Their 12 actual starts
(`PriorActual: 12`) and
original bytes/digests carry into E8 accounting; closed never-issued reservations
add no fictitious start. Preserve a1–a5 ledgers, raw evidence and kit identities.
Prior usage cannot be removed, replaced or relabelled as the new candidate's
work. This permits one authorized
a6 of at most 32 starts, including N6 if needed. **Run a6 once.** On a kit fault,
go directly to option B: finish z9 with what was measured and record every gap
for b3/release qualification. Do not build or run another retry. A product
finding still stops for the MI.

The registry exports `phases`, `coverage` and all 48 `dialogs` keys. Initialization
selects the six shakedown phases below; `--phase` accepts a comma-separated
subset. `--dialog-cases` narrows reserved starts, not mandatory coverage.
Do not narrow away a required dimension to obtain a pass.

## Phase selection and turn accounting

Every live phase has **nine minutes total, including 90 s of cleanup** and final
collection. A missed window stays `not_completed`; the deadline never renews.
The registry's required check IDs are also used by the offline finalizer.
Refusals before the phase body still write `manifest.json`, `commands.jsonl`
and a nonpass `verdict.json`, and run the shared cleanup finalizer.

| Phase | Shakedown new parent starts | MI full-run planning starts | Required checks / prerequisites |
|---|---:|---:|---|
| `setup-launches` | 0; deferred | 4 | `install-resume`, `launch-setup`, `defaults`; run-owned released Launch, backup and maintenance window |
| `signals` | 0; import ci | 7 | `signal-capture`, `p-b`, `p-c`, `turn-end-premise`, `wake-order-point`; compatible revised ci |
| `typed-controls` | 6 | 6 | `typed-long-tool`, `typed-between-tools`, `typed-idle`, `steer-cap`; all three matched AD/native pairs |
| `force-states` | 5 | 5 | `force-table`, `force-pending`, `force-group`, `wake-caps`; actual readiness/state and candidate capability agreement |
| `dialogs` | 6 | 6 | `dialog-matrix`, `pause-refusal`; D1–D6 and exact fallback for any unproducible dimension |
| `groups` | 3 | 3 | `steer-group`, `ordinary-group`, `group-gaps`, `small-backlog`, `whole-corpus`; import force F3/F4 |
| `text-limits-backlog` | 8 maximum | 8 | `native-wake-ladder`, `native-steer-ladder`, `ad-caps`, `ad-refusals`, `large-backlog`; import typed, force and groups |
| `lifecycle` | 0; deferred | 2 | `lost-reply`, `crash-resume`, `fresh-reuse`, `concurrent-delivery`, `read-only` |
| `user-hooks` | 0; deferred | 2 | `hook-block`, `hook-context`, `post-sighting-hook`, `never-sighted-hold`, `stale-unknown` |
| `esc-gap` | 4 | 4 | `esc-typed-recovery`, `esc-resume-recovery`, `esc-notification`, `esc-input-placement` |
| `uncovered` | 0; deferred | 0 Claude | `uncovered-agents`; installed/authenticated/usable kind or exact applicable scheduler case |
| summary / cleanup | 0 | 0 | all reservations reconciled and owned exits verified |
| contingency | 0 | 1, separately authorized | no implicit repair allowance |
| **Ceiling** | **32 = 6+5+6+3+8+4** | **48 (47 planned + 1 contingency)** | planning grants no run or retry |
| `delivery-switch` (separate authority) | excluded; isolated share **6** | excluded | `typed-claude-delivery`, `switch-to-typed`, `switch-to-busy-send`, `resume-allow-memory-read`; [one invocation](#delivery-switch-run-once) |
| `static-wake` (separate authority) | excluded; isolated share **2** | excluded | `static-session-start`, `static-send-100ms`; [one invocation](#static-wake-run-once) |

E8's cumulative ceiling is 64 under MI decision z9 a5=A. Historical captures
used 14, ci actual 6 is charged once (allowance at most 7), and a5 plus nested
a4/a3/a2 carry 12 actual starts. Remaining authority for a6 is `64 − 14 − 6 − 12 = 32`;
its independent
shakedown ceiling is also 32. The separate full-run ceiling remains 48.
No unused slot enlarges a share, enables a deferred phase or authorizes a retry.

The durable ledger reserves before input and reconciles owned parent
`UserPromptSubmit` occurrences with case, Launch, provider prompt identity and
raw evidence. Startup/resume and failed/unexpected starts count when they
actually start a parent prompt; every forced wake reserves its own slot.
Child/background work inside an existing parent turn, mid-turn inputs,
compactions, model/API requests and other-agent usage remain separate metadata,
with no billing inference. A background notification that starts a new parent
prompt is an unexpected charged start and stops the run. Actual overshoots
remain recorded; neither failed input nor a new phase resets spending.

Claude 2.1.311 can wrap fast typed input as
`<pasted_content id="ID">` + newline + exact inner text + newline +
`</pasted_content id="ID">`, then queue it mid-turn under the running
`prompt_id`. Typed controls accept that exact form or unwrapped text, retaining
the raw wrapper/paste ID and comparing the planned inner text. Queued intake
also requires the exact recorded forward form and independent human attachment
facts; malformed wrappers are not stripped. A reused `prompt_id` does not merge
raw parent submit occurrences: the mid-turn typed submit remains charged.
Wrapped human input never supplies AD custody, admission, delivery or AD-side
whole-input/order proof, and typed timing cannot acquire AD issue/sighting facts.

### Workload and sample data

Typed long-tool input and force F2 share a request for about 180 words of
community-garden recommendations between two separate three-second foreground
tools. The workload creates an opportunity, not proof of the between-tools
window; actual events, requests and injection timing still decide it.
Owned parent PreToolUse IDs must join actual one-call PostToolBatch membership,
the exact foreground commands and request intervals. Instructions alone prove
no tool window. Skipped, substituted, extra, parallel, combined or background
calls close the branch without a replacement prompt or an answer to a question.
Cap padding/native ASCII rungs use varied numbered sample records; the
1,900-byte corpus uses varied multiline Unicode/tag records. Retain their
independent expected bodies and measured counts. Group markup is explicitly
labelled sample data and keeps literal tags. All cap/rung/member sizes and
minimal partitions remain unchanged. Owned-file waits use a compact foreground
loop bounded by 600 one-second iterations, with separate calls/paths preserved.
The corpus acknowledgment preserves scheduled tools. N7's additionalContext
rungs preserve the initial separate-tool sequence and mark padding as inert;
they do not request a five-word finish. Native wake instructions remain separate.
The full-only H2 closing-tag fixture (audit F) and signals `StartupPA` probe
retain their existing wording until full qualification; importing ci does not
rerun them.

### Physical prompt schedule

These are executable case identities, not extra manual calls. Each physical
start has one charging owner; other checks consume the same immutable evidence.
No READY/trigger prompts may be added. State-setting requests must be observed
actually executing. Every phase ends its own sessions; imports share evidence.

| Owner / IDs | Required schedule |
|---|---|
| `force-states`: F1 | Fresh Launch without initial input. Prove starting refusal, Held custody and no prior issue, then idle send-with-force at the candidate cap. Its body requests a foreground short-sleep loop followed by another tool, creating F2's long-tool window. A missed starting/idle window stops explicitly. |
| `force-states`: F2 | During that actual long tool, force cap-sized F2 plus a distinct Wait Turn tail that cannot fit. The tool outlasts the finite call: only F2 issues, the call returns pending, repeat force refuses `handover_in_progress`, and the never-issued tail returns to Held. F2's body requests a first tool, widened prose interval and second tool. Retain F2's later own sighting/intake. |
| `force-states`: F3/F4 | After F2's own sighting/order/admission, before Stop drains the tail, add one Wait Turn member and start one force in the observed between-tools interval. Minimal packing requires two whole prompts. F3 first issues the released tail; F4 issues after F3's own sighting-plus-written order and admission, within the same call. Keep release/reclaim/issue identities and both inputs; groups imports this pair. |
| `force-states`: F5 | After earlier input resolves and idle is observed, explicit `/compact` creates the compaction window for force. An extra parent start is charged and stops rather than hiding a sixth turn. Starting/ended refusal probes add no input; permission/plan forces belong to dialogs. |
| `dialogs`: D1–D3 | D1 runs relay-on main/subagent/background origins within one parent start. D2 forces at permission; D3 at plan. Both modes and confirmation choices queue behind each held Dialog. Only supported `decide` allow-once/deny answers release it. |
| `dialogs`: D4–D6 | Separate relay-off main/subagent/background Launches. Observe about-to-open and open windows, unchanged custody and options; require the deliberate `relay-off-end-D4/D5/D6` keyless ending plus verified exit. Generic cleanup alone is insufficient. |
| `groups`: G0 | One trigger requests three separately gated foreground Bash calls, with `timeout=600000` ms and `run_in_background=false`: `work-G0/release-first`, `release-second`, then `release-ordinary`. Admit the whole steer plan behind gate 1; release the first two calls for S1/S2. After both handovers are written, admit the whole ordinary plan behind gate 3 before releasing it for G0's Stop. No additional parent start. |
| `groups`: S1/S2, zero starts | Consecutive parent PostToolBatch boundaries emit two whole additionalContext groups with separate next requests. S2 precedes O1; neither crosses the first Wait Turn member. |
| `groups`: O1/O2 | G0's parent Stop records steer take evidence and ordinarily issues O1; O1's Stop issues O2. Retain separate sightings, written outputs and whole next inputs. Sighting alone never advances ordinary delivery. Text/limits imports this same small drain. |
| `text-limits-backlog`: N1–N5 | Native idle wakes outside AD: exact 1,900-byte corpus, 9,600 complete transformed bytes, then 9,999/10,000/10,001 complete-input characters. |
| `text-limits-backlog`: N6 | One bounded upward native wake exercise if N5 remains whole. A final whole rung is a lower bound, not a discovered maximum or retry allowance. |
| `text-limits-backlog`: N7 | One native trigger turn requests five separate foreground Bash calls. Distinct one-call parent batches carry the five additionalContext rungs; repeated/parallel/combined IDs cannot supply multiple measurements. `insufficient-batches` retains the measured prefix. N8 may follow only after verified native owner exit. |
| `text-limits-backlog`: N8 | One AD busy trigger with a harness-owned PreToolUse hold: accept 1,000 distinct 1,900-byte Messages, then retain over-text and `held_count` refusals. End the provider before releasing the hold; fresh reuse has no startup input. Retain original Results, identity/body/hash/target/order through custody, verified exit and final confirmed Lookups. No delivery turn. |

F1/F2 provide idle/busy AD cap proof; typed-controls supplies parent-steer cap
proof. Derive exact minimal groups from the candidate renderer/limits, complete
wrapper/escaping and decimal separator widths. Preserve mixed modes/confirmation,
whole Unicode/generic tags and once-only target/accepted order across modes and
handovers. F3/F4 and O1/O2 are four distinct starts; S1/S2 adds none.

Each G0 gate binds the exact passive foreground tool input and a live owned
driver, with its own 600 s hook/driver lifetime. A shell PreToolUse alone is
insufficient. Before/after every admission, validate the selected call, timeout,
same unreleased driver and absence of parent Stop. Every planned member must
be uniquely Held before releasing its shell path and independent gate.
`group-admission` observations retain case `G0`, mode `steer_turn|wait_turn`,
state `partial|complete` and the gate reference. Snapshots
`group-all-accepted-before-boundary` and
`group-ordinary-all-accepted-before-boundary` retain both whole plans before
release. A missing/lost gate or Stop ends a named partial with no further sends;
Stop after S2 before the third gate means zero ordinary inputs. Exact partition,
order and start accounting remain independent checks: a physically different
partition cannot inherit O1/O2 or their steer alternatives. Its start stays
unmatched and charged. Cleanup uses the same exact-driver teardown as N8.

Native sessions use temporary native-output hooks outside AD, without READY
input. Label those observations native Claude bounds, with separate text/body/
complete provider/model input layers and byte, Unicode-scalar and UTF-16 counts,
including transformation overhead. They prove no AD admission or custody.
Separately prove whole input through the unmodified candidate at its published
idle wake, busy forced wake and steer caps, with over-limit refusals. Validate
the packaged caller contract, compiled table and runtime capabilities agree;
do not bake today's numeric caps into expectations.

The backlog has two live parts: N8's admission/disposal without delivery and
groups' O1/O2 small drain over consecutive turns. Cite scheduler
`TestClaudeWakeDrainsBacklog` for the full 1,000×1,900-byte drain. Never run that
expensive drain live or add a ninth text/limits prompt.

### Named workload outcomes and reserved alternatives

The intended schedule above and its alternatives share existing reserved starts.
The ledger retains `alternatives`/`selected_case` and charges each slot once at
`max(reserved, actual)`; branch closure never refunds authority, borrows N6 or
uses the full-run contingency. Missing markers, another session, duplicate
starts or unknown input still fail accounting.

| Slot / branch | Alternative and retained gap |
|---|---|
| Typed AD idle slot | Pre-reserved for idle input **or** the first long-tool/between-tools Stop fallback. A second busy steer requires the previous handover written at a real tool boundary. Exact body/AD marker, owned Launch/session, raw submit occurrence and final stored membership reconcile the chosen start. Early passive Stop/submit evidence can close the branch before store publication, but cannot replace final accounting. `early-Stop-fallback` records **no tool boundary after injection; delivered at Stop**, preserving whole wait-turn intake separately from absent PostToolBatch proof. The idle pair and unfinished measurements stay gaps. |
| Groups O1/O2 | Each slot is its whole planned ordinary wake **or** its whole displaced steer group. Ordinary admission requires both written tool-boundary steer handovers and the third live gate. Early closure retains unmeasured gaps; a different physical partition remains unmatched/charged. |
| Esc E2/E4 | Each is its intended recovery input **or** displaced Esc-steer-1/2. A Stop fallback closes the branch and keeps unmeasured interruption/recovery gaps. |
| Dialog D2 | The selected D2 slot is intended D2 **or** the first Stop-delivered probe. All 24 probes fit one bounded prompt; the first Stop fallback closes the branch. The gate requires the owned native Bash/origin; child/background origins also require a parent Task/Agent invocation. Missing origin/plan never triggers another Dialog or an answer. D1-only selection is incomplete before probes because it lacks a fallback slot; a6 selects D1–D6. |
| Force F3 | Reserve original F3 before its first enqueue and reuse that reservation through tail/reclaim. `ordinary-early-F3` counts its ordinary start once and leaves F3/F4 incomplete. F2 handed over after its selected tool ended is a precondition deviation; valid pending follows its normal branch. |

`workload/<code>` rows are `not_completed`: `missing-next-tool`,
`missed-prose-window`, `precondition-not-established`, `different-origin`,
`plan-not-present`, `early-Stop-fallback`, `response-still-active`,
`nonterminating-model`, `ordinary-early-F3`, `insufficient-batches` and
`backlog-not-exercised`. Their `observed` binds `code`, `case`, `instance`,
`launch`, `session`, `input_sha256`, `at` and available `request`/`tool_use_id`,
plus indexed parent/tool/Stop references. `teardown_uncertain` retains unsupported
background cleanup uncertainty. Named timeouts keep their cause; independent
startup-binding faults keep their setup deadline. None is a measurement,
accepted limit, import permission or substitute for a product failure.

### N8 hold and custody proof

An independent PreToolUse driver holds the exact foreground invocation before
traffic. `raw/gates/*/input.json` binds the passive parent event;
`driver.json` records PID/start, run, instance, session, cwd and input SHA-256.
Every admission/refusal rechecks that same live driver, exact tool input,
unreleased gate and absence of parent Stop/PostToolBatch. Missing, wrong,
background or dead-driver evidence allows zero further sends. A detected
Stop/drain halts traffic and retains its charges and failing evidence.

Per-send checks use a narrow activity projection: owned spawn/Launch identity
and prompt existence, with the normal budget/Dialog/provider guards. They do
not scan retained Messages or replace custody evidence. Full snapshots remain
at every 25th admission, before/after refusals, stop/reuse and final collection.
The analyzer separately requires sealed `N8-hold-first`/`N8-hold-last`
observations of the same live PID/start spanning the first admission through
both refusals, exact driver/input/owner binding and provider exit after that
interval, alongside the ordinary backlog custody/disposal/Lookup proof.
A leftover receipt alone proves no live hold. Cleanup stops all provider owners
before releasing/reaping only exact registered driver identities; uncertain
ownership/exit retains resources for inspection.

## Static-wake run once

b.uc7 option C adds an isolated `static-wake` phase with exactly two reserved
physical starts. It is outside historical E8/full/shakedown authority. Prepare
and verify the candidate kit, VM test HOME, login, maintenance window and fresh
standalone install using the same preflight and restoration procedure as
[Delivery-switch run once](#delivery-switch-run-once). Use a fresh run/attempt,
retain install evidence, and stop on any preflight or authentication refusal.
Never execute the live binary on the development host.

Inside the VM's `ad-shell`, initialize and invoke only this phase (replace the
same KEY/CANDIDATE/PRODUCT/PROVIDER/KIT_SHA256 identity placeholders as above):

```sh
/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-init --ledger /home/horde/ad-test/q-KEY-static-ledger.json --qualification-id KEY --attempt a1 --candidate CANDIDATE --product PRODUCT --provider "PROVIDER" --kit-id KIT_SHA256 --kind static-wake --phase static-wake --ci-turns 0
/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-phase --kit /home/horde/ad-test/ci-kit-KEY/kit --evidence /home/horde/ad-test/q-KEY-a1-static --ledger /home/horde/ad-test/q-KEY-static-ledger.json --phase static-wake
```

Supply no ci capture, prior ledger, import, Dialog selection, scheduler evidence
or extra allowance. The ledger claims one invocation before preflight; there
is no automatic rerun or replacement. Each case reserves its start before
launching Claude without an initial prompt:

| Case | Action and required evidence |
|---|---|
| SW1 | The run-owned SessionStart behavior fixture admits one confirmed Message using the real Go API, then exits without output or watchPaths. Its indexed receipt must show Held admission completed inside the hook. |
| SW2 | A marker-only SessionStart fixture exits. A finite 5 ms gate confirms its exact PID/start identity has exited within 25 ms of its final marker. The runner targets 100 ms after that observation for one ordinary confirmed send; an actual command start outside 100–200 ms fails without retry. |

The passive recorder and AD hook run unchanged. Both cases require the exact
whole covered prompt in the owned model-input transcript, frozen custody,
one charged parent start, and an owned FileChanged between admission and
intake. Stop/PostToolBatch/Notification before intake fails the case; no
force, second send, extra turn or manual event may rescue it. This tests native
watch registration and delivery, beyond the stand-in driver's claims.

Retain indexed `raw/static-wake/SW1.json`, `SW2.json`, `SW2-delay.json`,
the normal raw hooks/observations/transcripts, manifest, before/after ledgers,
cleanup and sealed analysis. Analyze and summarize with the existing
`qualification-analyze` and `qualification-summary` commands, using only
this capture and its ledger. A pass reports selected scope only; full/B3 remain
not_completed. Copy evidence back before restoring the VM HOME using the
linked procedure. A timing miss, delivery failure or uncertain cleanup stops
for the Managing Intelligence; it never grants another attempt.

## Delivery-switch run once

This is separate authority for one Claude-only invocation. The MI's go follows
integration of the delivery-setting changes and passing scheduler checks on that
merged source, including every `./test/claude-live/...` package normally and under
`-race`. No Copy Mode or other-agent case is included. The runner keeps
`claude-sonnet-5-5`, medium effort, no startup prompts and the nine-minute window.
Its existing `pause.timeout_seconds` must be at least 15: DS2 requests one
foreground `sleep 12`, whose actual tool window and owner/descendant exit must be
observed within the pause timeout. A smaller timeout stops before launch without
changing configuration.

Every DS spawn, including the Template start and reuse, passes Claude Code's
`--permission-mode default` after agent-director's `--` separator. Resumes retain
those saved native arguments.

Raw-mode and DS1/DS3 submission waits each have a 75-second cap within the
existing phase deadline. Post-wait pane inspection uses only that deadline's
remaining time. Completion and refusal polls also tolerate a not-yet-written
transcript within their existing 75-second wait; permanent absence times out
without new input, and other read errors stop the wait. Pre-input local guards
and final refusal proof still require readable evidence.

**Decision for this run:** the MI's 2026-12-04 decision requires a permission
request and once-only denial of the same memory Read without the resume-time
rule; finding no local grant alone cannot prove the rule was needed. Develop-epic's
2026-12-05 budget choice uses DS5's existing covered send for that baseline,
so DS5 serves both `switch-to-busy-send` and `resume-allow-memory-read` without
another start. The deny answers an existing request and reserves no prompt:
the ceiling stays six, a seventh is refused, and successful runs use five or six
actual starts depending on DS4.

Use [Build one identified kit](#build-one-identified-kit) and
[Transfer, verify and install](#transfer-verify-and-install). Keep `source.diff`
and `source-tree.records` from the frozen build input inside or beside the
identified kit, with its source inventory, hashes and build job; retain them
separately when absent from the archive.

**A1 preparation:** when the test HOME already holds an anchored install with a
different v21 core, the MI-authorized path keeps HOME at
`/home/horde/ad-test/home` and installs fresh after moving the prior config aside.
This is a temporary install with mandatory [HOME restoration](#a1-home-restoration),
including after a stop; it grants no general migration permission.

1. Before changing HOME, inspect the kit's installer and install path as text to
   enumerate every file, directory and link they touch, including
   `.config/agent-director`, `.local/bin`, native settings/hooks and any other
   affected paths. Include a path if its use is uncertain. Record a whole-HOME
   manifest in `/home/horde/ad-test/ci-backup-KEY-pre/manifest.txt`: path, type,
   mode, size, mtime, file SHA-256 and symlink target. Copy every affected item
   with `cp -a` into that directory's `pre-run/`, including the complete AD config
   tree, and retain the store-file hashes as the baseline. Never open, print or
   copy credential files; record only their metadata and SHA-256.
2. With unrelated writers excluded, rename
   `/home/horde/ad-test/home/.config/agent-director` to the previously absent
   `/home/horde/ad-test/home/.config/agent-director-A1-KEY`. Verify the old path is
   gone and the moved tree is complete.
3. Install fresh with `--maintenance-window`, **without `--recreate-v21`**, using
   the verified kit and existing Claude login. Keep the pre-run copies separate
   from `/home/horde/ad-test/ci-backup-KEY`, which the installer creates itself.

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live install --kit /home/horde/ad-test/ci-kit-KEY/kit --home /home/horde/ad-test/home --evidence /home/horde/ad-test/ci-install-KEY --backup /home/horde/ad-test/ci-backup-KEY --maintenance-window'"
```

Require a passing install verdict before the invocation below. An install or
authentication refusal, or a request for human action, stops the run and still
requires restoration. A1 does not use the obsolete-store `original-store/` path.

Use a fresh `KEY`, attempt `a1`, and the `CANDIDATE`, `PRODUCT`, complete
`PROVIDER` and `KIT_SHA256` identities [defined above](#prepare-qualification-authority-and-evidence),
without executing that section's E8 commands. Initialize only this phase, with
six starts and zero historical/ci/prior use. Supply no ci capture, prior ledger,
Dialog selection, import, scheduler-evidence or rerun allowance. Run these
development-host commands once, separately; the live binary runs through
`ad-shell` on the VM:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-init --ledger /home/horde/ad-test/q-KEY-delivery-ledger.json --qualification-id KEY --attempt a1 --candidate CANDIDATE --product PRODUCT --provider \"PROVIDER\" --kit-id KIT_SHA256 --kind delivery-switch --phase delivery-switch --ci-turns 0'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-phase --kit /home/horde/ad-test/ci-kit-KEY/kit --evidence /home/horde/ad-test/q-KEY-a1-delivery --ledger /home/horde/ad-test/q-KEY-delivery-ledger.json --phase delivery-switch'"
```

The runner performs the following schedule; these are not extra manual calls.
It owns two Claude instances and preserves the switched instance's conversation
across new Launches. There are five planned starts and one contingent reserve:

| Slot | Runner action and required evidence |
|---|---|
| DS1 | Spawn with `--delivery typed`; `get` and `get-many` show `busy_send: not_covered`. One typed send arrives exactly once, plain or in the accepted `<pasted_content>` form. |
| DS2 | Create a run-owned Template with `--delivery busy_send --confirmed-delivery`, then spawn from it: `covered`, `agent_defaults.confirmed_delivery: true`. Send the foreground-tool trigger. |
| DS3 | While DS2's tool runs, enqueue confirmed `DS-held`; `get-delivery` proves it Held and never handed over before and after a keyless pause. `resume --delivery typed` yields `not_covered`; the same pair becomes Final `not_started`, `reason: delivery_switched`, `resend_safe: true`, `retry_with: new_id`. Do not resend it. One new typed send arrives. |
| DS4 | Once waiting, reserve for the typed pause's `/exit` and require the raw-mode precondition below. Proof is verified exit of the exact owned process and its recorded descendants; no model turn is required. Reconcile actual 0 or 1. |
| DS5 | Resume omitting delivery and Agent Default overrides; the recorded Template restores `covered` and `confirmed_delivery: true`. Create `work-memory-<run UUID>/memory.txt` under the evidence root, outside the bot's cwd, with an independent nonce. After the local guard, one covered send requests that exact Read without the rule or supplied nonce. Require the native permission request, one request-scoped deny, and proof of denial with no read before proceeding. |
| DS6 | Pause keylessly while covered and resume the same conversation with `--allow 'Read(//absolute/path/to/memory.txt)'` for that file only. Repeat the local guard before one Read request naming the path but not the nonce. The prompt states that read permission for that exact path has now been granted, replacing the earlier denial, and requests exactly one Read and the nonce from its result, with no other tool. Require the correlated Read call/result with that nonce, no permission request in hook/public evidence, retained before/after panes, and unchanged other permissions and saved native arguments. |

Before DS1, resumed DS3 and DS4's typed pause, the runner waits for the owned row
to be `waiting`. It takes `tmux_session_name` and `tmux_socket` from `get`, checks
them against the owned Launch and scoped store snapshot, and requires the
isolated kit socket. Both owner and tty queries target `=<tmux_session_name>:`.
The complete pane ID, pane PID and `@ad_pane` label must match the recorded pane
and Launch; the tty query repeats that identity check before reading terminal
flags. Empty, partial or mismatched identities stop before input as
`typed-readiness-unavailable`.

Raw mode means `ICANON`, `ECHO` and `ICRNL` are all off. This is the MI-selected
OS precondition, not a guarantee of TUI readiness or submission. Neither a display
capability nor elapsed time proves readiness; the harness adds no fixed settle.
The product's [fresh Claude input checks](../../docs/caller-contract.md#fresh-claude-input)
run inside `send-keys`.

DS1 and DS3 require independent exact submission proof before continuing: an
owned parent `UserPromptSubmit` with prompt identity and matching text, or one
physical main-thread user transcript row matching that text. Proof must belong
to that Launch, after input began and before the bounded wait ends. A successful
`send-keys` response alone is insufficient; model intake and completion remain
separate requirements. Post-input `read-pane` inspection is fail-closed:
matching text left in the final input box stops the
phase, even with submission evidence. An empty or unrecognized box never proves
submission; historical text above it is not pending input. An unavailable pane
also stops the phase.

Live submission observation parses only newline-terminated transcript rows.
An incomplete final append is pending evidence; exact hook proof can still be
used, even with no complete rows. Without exact proof, the same bounded wait
continues. Malformed complete rows and read errors other than a not-yet-written
file remain terminal, as do ownership failures and duplicate starts or user
rows. Sealed transcript parsing stays strict.

These harness outcomes stop the phase as `not_completed`; independent provider,
ownership, permission and accounting failures retain their own causes:

| Outcome | Meaning |
|---|---|
| `typed-readiness-timeout` | The raw-mode precondition was not established before the bounded wait expired; no input was sent. |
| `typed-readiness-unavailable` | The owned pane/tty could not be inspected reliably; no input was sent. |
| `typed-input-pending` | Sent text remains in the final input box. |
| `typed-submission-unconfirmed` | Exact submission proof is missing, the send failed or the post-input pane is unavailable; for an attempted DS4 pause, exit was not proved. |

A readiness stop reconciles its reservation to actual zero when no start
occurred. Retain `delivery-switch-raw-mode` observations for each typed action,
including the Launch/socket, pane/tty, flags, times, indexed `get` output,
scoped store snapshot and indexed tmux outputs. DS1/DS3 also
retain `delivery-switch-submission` proof times/references and indexed post-input
pane output. Offline analysis checks indexed evidence, address/identity bindings,
exact command arguments and pre-input order. A failed owner lookup retains
`typed-readiness-unavailable` even when no input command followed. Analysis also
rejects an otherwise successful send with no turn and text left in the input box.

For failed typed DS1/DS3 sends, analysis classifies the existing legacy or
pre-input `not_started` `ErrSubmissionUnconfirmed` response as `not_completed`,
retaining the command, raw response and indexed stdout/stderr references.
It requires the frozen request, unique owned Launch and one response stream;
malformed or unrelated errors and conflicting streams fail. Even a product
`not_started` refusal authorizes no retry in this one-invocation run.

Sealed analysis can retain an explicitly recorded missing transcript for a
failed DS1/DS3 send within its owned Launch, without timeout or command spawn
error. The indexed `not_exist` record must match the exited owner's
instance/Launch/session and observation interval, with SessionStart and zero
prompt starts. Absence remains an explicit `not_completed` judgment, allowing
the command classifier and independent provenance, intake, submission,
accounting and cleanup checks to run. It never proves intake or permits a
passing qualification; other missing transcripts keep their existing rules.

The local guard runs before DS5 and again before DS6. It requires exactly one
native `--permission-mode default` option and observed `permissionMode: default`
on the latest parent user text turn in the owned session at or before the scan
starts. Empty permission settings alone are insufficient. Missing or non-default
mode evidence stops as `not_completed` before reserving the next start or sending
its input.

It also records permission-only projections from the isolated HOME's
`.claude/settings.json` and `.claude/remote-settings.json`, cwd/ancestor
`.claude/settings.json` and `.claude/settings.local.json`,
`/etc/claude-code/managed-settings.json` and the JSON fragments in
`/etc/claude-code/managed-settings.d`, plus inline `--settings` and
permission-related native options. Any inherited Read-type or wildcard tool
allow, non-default mode, additional directory, unsupported override or incomplete/
unreadable source stops as `not_completed`. After resume, inherited inputs must
be unchanged and only the single exact new rule may be added to inline permissions.
This conservative local scan is not a complete effective-policy export; managed
or transient policy can escape it, so the behavioral refusal is mandatory.

DS5 requires one exact-path Read, matching `PreToolUse` and native
`PermissionRequest`, and one current owned public relay request. The harness sends
one `decide --instance-id ID --request-token TOKEN --decision deny`. It must be
acknowledged as `delivered`, settle for the same request with
`decision_reason: operator` and `pane_answer: none`, and precede the correlated
`is_error` tool result. Require no nonce, successful `PostToolUse`, other tool/path
or retry, then `waiting` with no open request. Relay acknowledgement alone proves
neither denial nor nonexecution. No prompt, unconfirmed denial or any unexpected
baseline outcome stops as `not_completed` before the allow resume/DS6; independent
delivery/accounting failures still take precedence. Never retry the deny, choose
a persistent permission, fall back to a pane answer or repair permission settings.

The sealed `raw/qualification-observations.json` must retain
`DS-memory-local-before`/`DS-memory-local-after` (`delivery-switch-local`), and
DS5/DS6's shared path/nonce/rule (`delivery-switch-memory`). Public command evidence
is named `DS-memory-permission`, `DS-memory-deny`, `DS-memory-denied` and
`DS-memory-refused`; retain its indexed stdout, native callbacks under
`raw/hooks/` and the canonical transcript collected on pause/cleanup. The required
`resume-allow-memory-read` judgment includes `memory-local-guard`, `memory-refusal`
and DS5 intake as well as the DS6 proof.

`DS-held` has no start allowance. Any start from it is unexpected, retained and
charged; it cannot consume DS4. A seventh reservation is refused before input.
Every observed start must bind to a reconciled occurrence before further input;
an unused reserve cannot explain an unbound start. The durable invocation claim
also refuses a repeat after a zero-start preflight stop.

**Stop for the MI on every nonpass:** any pause refusal (including
`owned_process_running`), lost foreground window before Held custody, refused
reservation, unexpected start, mismatched evidence, product finding or kit
fault. No resend, extra Enter, replacement input, pause retry, extra `/exit`,
repair run or additional phase is authorized. E8's continuation/rerun procedures
do not apply. Canonical finalization still owns cleanup and durable
evidence/accounting; preserve its resulting ledger, evidence and backups
unchanged. It does not restore HOME. After collecting evidence, perform
[A1 HOME restoration](#a1-home-restoration) even on nonpass. Do not perform another
closing/sealing step, manual settlement or qualification closure.

Fetch the resulting capture and ledger even on nonpass, following the privacy
rules in [Collect, summarize and rerun](#collect-summarize-and-rerun). Copy only
existing paths if initialization or collection stopped early:

```sh
mkdir -p -m 700 /home/horde/projects/agent-director-project/.scratch/state-audit/delivery-switch/KEY/a1
scp -r -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test:/home/horde/ad-test/q-KEY-a1-delivery ad-test:/home/horde/ad-test/q-KEY-delivery-ledger.json ad-test:/home/horde/ad-test/ci-install-KEY /home/horde/projects/agent-director-project/.scratch/state-audit/delivery-switch/KEY/a1/
```

Analyze the copied capture in a scheduler container with the same kit, using
the [file-only analysis command](#collect-summarize-and-rerun) with the capture
at `/opt/capture` and kit at `/opt/claude-live-kit`. Keep its job ID, output and
exit status. On nonpass, retain that diagnostic report without a new summary
seal, then restore HOME below.
Only after phase and offline analysis pass, export the existing summary on the VM:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-summary --ledger /home/horde/ad-test/q-KEY-delivery-ledger.json --captures /home/horde/ad-test/q-KEY-a1-delivery --out /home/horde/ad-test/q-KEY-a1-delivery-summary'"
scp -r -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test:/home/horde/ad-test/q-KEY-a1-delivery-summary /home/horde/projects/agent-director-project/.scratch/state-audit/delivery-switch/KEY/a1/
```

Reconcile through the finalizer's ledger and the summary's `accounting`
(`AccountTurns`), never by editing charges or adding a separate calculator.
Check every reservation is reconciled, actual usage matches owned raw occurrences
including late/unexpected starts without double charging, and owned exits are
verified. Retain raw VM paths, identities, kit/build/analysis job IDs and verdicts.
The isolated summary requires all four checks and reports only selected scope;
`full_status` and `b3_measurement_status` stay `not_completed` even on pass.

Delivery-switch retains a transcript-less `SubagentStop` as `provider-internal`,
with its hook reference and reason, only on an owned session after that launch's
owned `Stop`, with an empty `agent_type`, no preceding `SubagentStart` for that
agent and no preceding Agent/Task call, and a canonical or absent child transcript
path. Accounting must pass and every recorded model request must be attributed
to an owned parent start; an unknown or non-main request prevents this exception.
The ledger records the transcript's absence and the classification reason.
Offline analysis checks the same conditions from the sealed capture. Older
captures' exact missing-file observations can be rejudged, with the original
capture unchanged and the event retained in the verdict. Any other missing child
transcript or independent collection error remains a failure or `not_completed`.

### A1 HOME restoration

This operator step is required after the run or any stop after A1 preparation
changed HOME. Collect and copy the available evidence and ledger first, as above.
The cleanup finalizer does not perform this restoration.

1. Confirm no run-owned session or process remains. If exit cannot be verified,
   stop for a human decision before changing HOME.
2. Move the E4 `.config/agent-director` tree, if created, to
   `/home/horde/ad-test/ci-backup-KEY/e4-install/` as evidence outside HOME; do not
   delete it. Reverse the preparation rename, moving
   `/home/horde/ad-test/home/.config/agent-director-A1-KEY` back to
   `/home/horde/ad-test/home/.config/agent-director`.
3. Restore every recorded item changed by the install from `pre-run/` with
   `cp -a`. Remove only paths created by this run that were absent from the
   pre-run manifest, recording each removal. Keep the E4 evidence and backups.
4. Verify the restored store against its baseline hashes and check
   `user_version` = 21 and `quick_check` = `ok` with `sqlite3 -readonly`.
   Regenerate the whole-HOME manifest: it must be byte-identical to the pre-run
   manifest, including path, type, mode, size, SHA-256 and link target, with only
   the `state.db-shm` mtime change from the read-only open permitted. Any other
   mismatch stops further changes for a human decision; report
   `MI DECISION NEEDED – restore mismatch` with the affected paths.

Record whether HOME was restored and the VM is free. For A1, retaining the E4
install as evidence outside HOME and restoring the prior HOME replaces the
generic instruction to leave the candidate installed.

## Invoke qualification phases once

These are E8 invocations. The isolated delivery-switch phase uses only
[Delivery-switch run once](#delivery-switch-run-once).

### Full-run first phase

For the MI's separate full run, complete the released-install preparation above,
then initialize a fresh ledger with `--kind full` in place of `--kind shakedown`.
It selects every E8 phase, excluding `delivery-switch` and `static-wake`. Before any measurement
phase, run this development-host command with a fresh backup/evidence destination:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-phase --kit /home/horde/ad-test/ci-kit-KEY/kit --evidence /home/horde/ad-test/q-KEY-a1-setup --ledger /home/horde/ad-test/q-KEY-ledger.json --phase setup-launches --backup /home/horde/ad-test/q-KEY-setup-backup --maintenance-window'"
```

Only the explicitly approved obsolete-v21-store case adds `--recreate-v21` as
described in the installation section. Setup verifies the installed released
version, owns its released Launch, installs the candidate, then checks actual
exit/same-conversation resume and fresh slash/MCP/user-hook/default setup.
Require its passing verdict before continuing. Never adopt an unrelated agent
or edit its DB; an E7 install contradiction stops.

### Selected measurement phases

The shakedown reaches these phases after its standalone candidate install;
the full run reaches them after a passing `setup-launches`.
Run each following development-host command separately, inspecting its verdict
before continuing. Only the [sealed continuation gate](#sealed-continuation-gate)
permits a nonpass phase to be followed by another phase. These six unattended
invocations batch Messages inside the
kit rather than making a host call per Message. Common build/transfer/install,
these calls and bounded collection aim at about 40 host calls in total.

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-phase --kit /home/horde/ad-test/ci-kit-KEY/kit --evidence /home/horde/ad-test/q-KEY-a1-typed --ledger /home/horde/ad-test/q-KEY-ledger.json --phase typed-controls --imports CI_CAPTURE --scheduler-evidence SCHEDULER_JSON'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-phase --kit /home/horde/ad-test/ci-kit-KEY/kit --evidence /home/horde/ad-test/q-KEY-a1-forces --ledger /home/horde/ad-test/q-KEY-ledger.json --phase force-states'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-phase --kit /home/horde/ad-test/ci-kit-KEY/kit --evidence /home/horde/ad-test/q-KEY-a1-dialogs --ledger /home/horde/ad-test/q-KEY-ledger.json --phase dialogs --scheduler-evidence SCHEDULER_JSON'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-phase --kit /home/horde/ad-test/ci-kit-KEY/kit --evidence /home/horde/ad-test/q-KEY-a1-groups --ledger /home/horde/ad-test/q-KEY-ledger.json --phase groups --imports /home/horde/ad-test/q-KEY-a1-forces'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-phase --kit /home/horde/ad-test/ci-kit-KEY/kit --evidence /home/horde/ad-test/q-KEY-a1-text --ledger /home/horde/ad-test/q-KEY-ledger.json --phase text-limits-backlog --imports /home/horde/ad-test/q-KEY-a1-forces,/home/horde/ad-test/q-KEY-a1-typed,/home/horde/ad-test/q-KEY-a1-groups --scheduler-evidence SCHEDULER_JSON'"
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-phase --kit /home/horde/ad-test/ci-kit-KEY/kit --evidence /home/horde/ad-test/q-KEY-a1-esc --ledger /home/horde/ad-test/q-KEY-ledger.json --phase esc-gap'"
```

### Remaining full-run phases

Use the same `qualification-phase` syntax and fresh phase evidence paths for
`signals`, `lifecycle`, `user-hooks` and `uncovered` as well as the six above.
Signals imports compatible ci; it never silently starts another probe.

Lifecycle uses L1/L2 for a real interrupted client reply/repeat of the same
confirmed pair, exit/resume, overlapping callers, read-only no-issue windows
and fresh reuse. User-hooks uses H1 for a genuine block and H2 for separately
named additionalContext plus the terminal ambiguous-wake hold. Neither fixture
can establish `delivered_confirmed`. Claude prompt replacement is explicitly
`claude_inapplicable`: [UserPromptSubmit cannot replace the prompt](https://code.claude.com/docs/en/hooks#decision-control).
No invented `updatedPrompt` or PreToolUse `updatedInput` substitutes for it.
If H1's actual sighting does not precede the block, post-sighting order remains
unproven; do not delay AD's hook to manufacture that ordering.

Uncovered kinds come from the packaged candidate launch source, not a fixed
list. Record installation, authentication and usability separately. Live
available kinds exercise refusal/default/resume/template/force/conditional-pause
and unchanged native send/repeat/raw-key paths. Missing kinds need their own
applicable Docker case; the registered Codex case cannot cover another kind.

## Scheduler evidence

Prepare schema-1 JSON as data beside its raw primary logs. `--scheduler-evidence`
copies it and the logs into hashed phase evidence before live input. Each
`jobs[]` entry needs `id`, exact final `candidate` and `product`, `platform`
(`linux/amd64` or `linux/arm64`), `status: succeeded`, native `environment`
(including matching `dpkg_architecture`) and `tests[]`. A test binds `coverage`,
`package`, `name`, optional `case`, relative `log`, its `sha256`, `format`
(`go-test-json` or `docker-case-json`), `reason`, `kind` and actual `source`.
It must name exactly one successful test/subcase in the hashed log, with no
failure. An unsupported case or suite heading is not a successful case.

Allowed kinds are `deterministic_seam`, `native_unavailable`, `upgrade`,
`interface_parity` and `named_premise`. Budget omissions never justify fallback.
Each Dialog citation also needs `subject` with exact `mode`, `confirmed`,
`relay`, `origin` and `state`, and its own `case`. Preserve all 48 combinations:
2 modes × 2 confirmation choices × 2 relay settings × 3 origins × 2 states.
Missing relay-off proof cannot hide under a passing parent heading.

Required exact citations include:

| Coverage key | Applicable evidence |
|---|---|
| `scheduler/full-backlog-drain` | `TestClaudeWakeDrainsBacklog` |
| `scheduler/wake-order-guards` | `TestBusySendWakeOrderEvidenceGuards`, including both fact orders and capture-5 counter-history |
| `o4/r-a` | `TestBusySendTurnEndWaitsForTakeEvidence`; b3 release disclosure remains required |
| `scheduler/never-sighted-hold` | `TestBusySendWakeOrderAcrossEnd` |
| `stale-unknown` | `TestBusySendSightingRefusals` |
| `prd/Seamless upgrades` | Docker `epic-12-install`, case `t2.75s.f7.la`, source `tickets/testplans/b.75s/t1.75s.f7/t2.75s.f7.la/t2.75s.f7.la.md` |
| `scheduler/interface-parity` | exact final-candidate CLI/MCP/Go/TypeScript cases and reasons |
| `uncovered/codex` | Docker `busy-send-uncovered`, case `t2.75s.bs.un`, source `tickets/testplans/b.75s/t1.75s.bs/t2.75s.bs.un/t2.75s.bs.un.md` |
| `uncovered/KIND/request-token` | `TestBusySendUncoveredRefusalMatrix`, exact `KIND/send-keys_request_token` subcase |

Currently no registered unavailable-kind Docker case for Droid/OpenCode/Cursor
can be borrowed from Codex; that full-qualification coverage stays incomplete
until applicable evidence exists. This does not authorize extra live input.

Optional `source_witnesses[]` binds original ci `capture`, `candidate`, `kit`,
`source_archive`, `snapshot`, `original_job`, `inventory`, `inventory_sha256`,
`build_log`, `build_log_sha256`, `toolchain` and `platform`. The referenced
original inventory must match its snapshot and current product-input digests;
the original log must contain its actual `KIT_BUILT` archive digest/platform.
These witnesses preserve the old kit's identity rather than asserting a new one.

## Required coverage map

`qualification-registry` is the machine-readable source. The rows below map
every SR-8.3 item and live PRD heading to actual phase/check evidence. A missing
required component is `not_completed`; contrary completed observations fail.
Exact scheduler fallback requires the preceding provenance and reason.

| Requirement / coverage key | Phase checks and evidence |
|---|---|
| Fresh/resumed launch setup; `sr8.3/fresh-resumed` | setup `install-resume`, `launch-setup`, `defaults`: startup slash once, MCP, appended system prompt, allowed tools and preserved user hooks |
| Dialog/about-to-open; `sr8.3/dialogs` | dialogs `dialog-matrix`, all 48 `dialog/MODE/confirmed=BOOL/relay=BOOL/ORIGIN/STATE` rows, held custody, relay requests or exact case fallback |
| Busy/idle/compaction/startup; `sr8.3/busy-idle-compaction-startup` | force `force-table`, independent state-setting observations and actual force bindings |
| Parent/subagent/background; `sr8.3/parent-subagent-background` | dialogs `dialog-matrix`, owned hook/event identities; child callbacks never stand in for parent boundaries |
| All forced states; `sr8.3/forced-states`, `sr4.4/dialog-force-states` | force `force-table`/`force-pending` plus dialogs `permission-force` and `plan-force`; measured runtime contract rows |
| Mixed choices; `sr8.3/mixed-options` | groups `whole-corpus`, per-Message Results and original confirmation choice |
| Whole Unicode/tags; `sr8.3/whole-unicode-tags` | groups `whole-corpus`, exact first eligible request/body rather than preview or later echo |
| Boundaries/minimal packing; `sr8.3/packing-boundaries` | text `ad-caps`, renderer/wrapper/decimal widths and over-limit refusals |
| Multi-prompt groups; `sr8.3/multi-prompt-groups` | groups `steer-group`, `ordinary-group`, `group-gaps`; distinct S1/S2, O1/O2 and imported F3/F4 schedules |
| Both backlog parts; `sr8.3/backlog` | text `large-backlog`, original 1,000 pairs/bodies through disposal/Lookup; groups `small-backlog` imports O1/O2; full drain exact scheduler proof |
| Crash/lost reply; `sr8.3/crash-lost-reply` | lifecycle `lost-reply`, `crash-resume`, same immutable confirmed pair and actual exit/same conversation |
| Concurrent callbacks; `sr8.3/concurrent-callbacks` | lifecycle `concurrent-delivery`, send/force/ordinary issue/order and once-only raw evidence |
| Launch replacement; `sr8.3/replacement` | lifecycle `fresh-reuse`, old custody/final Lookups, new owned Launch without replay |
| Typed comparisons/timings; `sr8.3/typed-controls` | typed all three matched pairs and `steer-cap`, observed tool interval and first eligible request independently derived |
| Hook block/context/stale/unknown; `sr8.3/hooks-stale-unknown`, `sr8.3/hook-block`, `sr8.3/hook-context` | user-hooks H1/H2, `post-sighting-hook`, `stale-unknown`, real fixture receipts and exact refusal tests; prompt replacement is `claude/prompt-replacement` inapplicability |
| Native bounds and AD caps | text `native-wake-ladder`, `native-steer-ladder`, `ad-caps`, `ad-refusals`; native lower bounds remain separate from candidate cap proof |
| Uncovered kinds; `sr8.3/uncovered-agents` | uncovered `uncovered-agents`, candidate-derived kinds and exact per-kind/operation evidence |
| Signals relied on | signals `signal-capture`: FileChanged/asyncRewake, PostToolBatch context, UserPromptSubmit/wrapping; compatible ci raw hooks, AD facts and whole requests |
| O4 P-b; `o4/p-b` | ci `p-b` plus `wake-stop-continuation`: no later-issued input overtakes the uniquely sighted wake, including sibling Stop/tool continuation |
| Reachable O4 P-c; `o4/p-c` | ci `p-c`: overlapping Held STEER/Plain lifetimes, steer context before later Plain issue and whole intake |
| Turn-end premise; `o4/turn-end-premise` | ci `turn-end-order`: steer uptake before next parent Stop; no wake release from Stop |
| Wake order point; `o4/wake-order-point` | ci mandatory `hook-completion-order` maps to `wake-order-point`: written plus unique AD sighting in either fact order, while Launch runs; ok guard regressions plus post-ok sibling continuation capture |
| R-a; `o4/r-a` | Named unmeasured premise: later wake cannot pass pending PostToolBatch context. `input_unresolved` force refusal and ordinary awaiting-take guard prevent the live race; exact guard proof plus b3 release disclosure, no live verdict |
| Never-sighted hold; `sr2.5/never-sighted-hold` | user-hooks H2 plus signals terminal Reserved case; Wait/Steer hold followers, parent boundary/Stop, no sighting/order until End, exact until-End scheduler proof |
| PRD Agents busy send does not cover | `prd/Agents busy send does not cover` → uncovered `uncovered-agents` |
| PRD Dialog safety | `prd/Dialog safety` → dialogs `dialog-matrix`, `pause-refusal` and every dimension |
| PRD Send Modes | `prd/Send Modes` → groups `whole-corpus`, plus matched typed comparisons |
| PRD Accepting | `prd/Accepting` → text `ad-refusals`, original Results/pairs and refusal custody |
| PRD Seamless upgrades | `prd/Seamless upgrades` → exact E7 scheduler Docker case, not a new live upgrade |
| PRD Order and integrity | `prd/Order and integrity` → groups `ordinary-group` plus global packing/accepted order |
| PRD Waiting and resume | `prd/Waiting and resume` → setup `install-resume`; lifecycle crash/resume evidence |
| PRD Forced delivery | `prd/Forced delivery` → force `force-table`, dialogs permission/plan rows |
| PRD Confirm From Transcripts | `prd/Confirm From Transcripts` → setup `defaults`; Claude capability `not_needed`, no confirmation from transcript reads |
| PRD Event-only delivery | `prd/Event-only delivery` → lifecycle `read-only`, no new issue from reads/sweep |
| PRD Agent Defaults | `prd/Agent Defaults` → setup `defaults`, spawn/resume/template and stored values |
| PRD Results, IDs, Lookup and recovery | matching `prd/` row → lifecycle `lost-reply` and retained pair/Result evidence |
| PRD No raw keys | `prd/No raw keys` → groups `whole-corpus`, keyless AD delivery/pause command log |
| PRD Limits and traffic | registry's `prd/Limits and CSCB traffic` → text `large-backlog` plus caps/native bounds |
| PRD Release | `prd/Release` → setup `install-resume`; b3 owns publication and final MI qualification |
| Esc gap / both recoveries | `esc-typed-recovery`, `esc-resume-recovery`, `esc-notification`, `esc-input-placement`: actual Esc, whole steer intake before it, payload or bounded Notification absence, fresh typed+Stop and independent keyless pause/resume |
| Isolated typed delivery and switches; `sr10.6/typed-claude-delivery`, `sr10.6/switch-to-typed`, `sr10.6/switch-to-busy-send`, `sr10.6/resume-allow-memory-read` | `delivery-switch` checks with the matching suffixes; [isolated procedure and evidence](#delivery-switch-run-once), outside E8 coverage |

P-a and hook-completion order are not current qualification premises. Historical
recordings/replays retain their identities and narrow verdicts without granting
new qualification authority.

## Stop and cleanup rules

These rules apply to every family. Codex readiness also stops for contract
ambiguity or a Claude seed that cannot finish without a prompt, under its
[shared 18/0 campaign cap and per-share limits](#codex-readiness-phases-and-budget).
The [paused-goal resume exception](#codex-goal-cases-and-kill-only-cleanup) requires
kill-only cleanup on every path. Never guess
dialog answers, replay an uncertain send, set a goal active or accept a
goal-resume choice. Product mismatches go to the MI; only authorized harness
repairs rerun affected phases with their retained cumulative counts.

Readiness campaign cleanup checks every earlier attempt's matching
started/finished receipts and retained ownership. A historical unexited owner
counts as never launched only with PID 0, empty `process_start`, and an
unambiguous start-time binding to its recorded same-instance `resume` command:
exit code above zero, readable stderr JSON with `err_name` equal to
`ErrNoSessionId`, no timeout and no spawn error. PID 0 alone still blocks
restoration. Every other owner needs
verified exit, including a fresh PID/start-time check before removing unchanged
owned templates and restoring the exact backed-up configuration.
Missing behavioral evidence alone need not block restoration when ownership/exit
proof is intact. Missing or conflicting
ownership, unfinished attempts, live/uncheckable processes or changed config
retain resources for inspection. `missing` state alone proves no process exit.
Keep the configuration overlay and owned tmux keeper through all dependent
resumes; campaign cleanup leaves the candidate, fresh store, backups and
evidence in place. It never restores the retained store.

Delivery-switch follows its [stricter nonpass stop](#delivery-switch-run-once);
the sealed continuation gate gives it no authority. The remaining continuation
exceptions in this section are Claude-specific. For E8, except for the explicit
sealed continuation gate below, stop for the Main Agent/MI on expired login,
missing tool, unexpected Dialog,
exhausted share/deadline, product/O4 failure, evidence/identity mismatch or
unresolved cleanup. A completed valid force-eligible exercise with uniquely
sightable text but no required sighting, without a deliberate blocking fixture,
reopens O4/M1 G3. Never convert timeout to success or invent an accepted limit.
A missed state is incomplete without another trigger or automatic retry.
`force-sighting: fail` requires the exact unsighted target to be issued/written
and joined to an accepted forced handover on the current instance/Launch/session.
A retained sighting suppresses that missing-sighting claim even when another
workload/guard ends the wait. The original wait cause and independent force
order/contract judgments remain; unrelated exits do not become force failures.

Put duplicate-unresolved, reserved-closing-tag or deliberately unsightable wakes
last or in a dedicated owned Launch. Only explicitly named hold followers may
follow: observe both Wait Turn and Steer Turn staying Held through available
parent Stops/tool boundaries until actual Launch End. Keep absent unique
sighting/order, End/custody and exact scheduler until-End proof. End removes
the barrier; it does not prove intake. A genuine user block after AD sighting
is distinct: order/admission may hold while model intake remains unproven.

Use only supported relay-on `decide` allow-once/deny; never always-allow.
Relay-off Dialogs are observed, then deliberately ended keylessly on their own
Launch; never automate a pane answer, whether by AD native keys or direct tmux.
Only the explicit typed-control, delivery-switch, Esc and `/compact` exercises use direct test
input. Covered AD delivery and pause remain keyless. Do not read credentials,
dump settings/environment or change unrelated hooks. No watcher, daemon or
product repair is authorized by this procedure.

The shared finalizer first refreshes and stops every recorded AD/native owned
session/process, then collects transcripts in a second pass. Same-Launch
PID/start/session facts are refreshed after pending grace and recovery, and
again before collection; replacement revokes further commands. It verifies
process start identities have exited before reuse/resume and removes
only exact owned recorder/fixture entries and private runtime resources, and
preserves unrelated settings. Unverified exit retains runtime for inspection;
report leftovers instead of removing them by hand. No owned live session may
cross a phase boundary. Leave the candidate installed, with backups/evidence,
except for delivery-switch A1: after evidence collection, perform its separate
[HOME restoration](#a1-home-restoration).

After the last phase and cleanup, including on an early stop, undrain the host
from the development host so scheduler jobs can use it again:

```sh
/home/horde/projects/sysadmin-project/box_admin_dev/box_admin_horde/job-scheduler/bin/jobsched undrain gmahoney-test3
```

### Named provider refusal

`provider_refusal` rows have status `not_completed`. The detector recognizes
assistant `message.stop_reason: refusal` or system
`subtype: model_refusal_no_fallback`, bound to a current owned main request in
the Launch/case interval. It does not infer refusal from response prose,
quoted tokens, generic `invalid_request`, child or stale/unbound history.

Each row's `observed` retains `instance`, `launch`, `session`, active input
`case`, `waiting_case` and `markers` (`code`, `request`, `timestamp`, `line`),
with indexed raw transcript references in `evidence`. The active input may
differ from the not-yet-sent case whose window is awaited; that waiter creates
no fictitious send/start. System-marker parent UUID ancestry supplies request
binding; native `requestId`/`refusedUserMessageUuid` are not journal aliases.
Live waits return the named refusal instead of waiting out a generic deadline;
sealed analysis scans both owners even if the first refusal stopped collection.
These facts are diagnostic only: no intake, AD delivery or confirmation proof,
no charge change and no weakening of independent failure precedence.
Live refusal snapshots use `raw/<OwnedPrefix>-provider-refusal-transcript.jsonl`;
pause/cleanup retains the final canonical transcript separately, including late bytes.

Checks apply to operational ready/idle/tool-window/typed-completion waits,
force sighting, group drain, Dialog gate/readiness, native startup/rungs/N7,
Esc Notification and provider-backed hook progress. Ordinary runner waits,
stop/cleanup/native process-exit verification, lifecycle client/result-file/
process waits, Dialog hook-file release and non-Claude capability waits remain
unchecked, so cleanup can finish after a refusal. There is no global guard.

### Sealed continuation gate

After each phase retain its exit, sealed capture and verdict; reanalyze the same
capture. A pass permits dependent work. For a named workload nonpass, run this
file-only command through the same VM `ad-shell` invocation, replacing `CAPTURE`
with the executed phase's absolute evidence path:

```sh
/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-continuation --evidence CAPTURE --ledger /home/horde/ad-test/q-KEY-ledger.json
```

Only exit 0 **and** `continue_independent: true` permit already selected
independent work. Output `status` remains `not_completed`; `blocked_imports`
names the incomplete phase, `b3_gaps` contains its incomplete check Results and
`outcomes` contains the bound workload records. The command loads indexed sealed
evidence and requires the current ledger to equal its exact reconciled after
ledger, valid accounting and passed `accounting`, `cleanup` and `contract`
checks (`contract` is the analyzer's canonical ID). It validates each named
outcome against frozen input SHA-256, owned Launch/session and indexed parent
events. Failed components
(including nested/independent failures), unknown returned phase problems,
unexpected starts and cleanup uncertainty block continuation. An error name or
`not_completed` status alone never opens the gate.

| Next phase | Required passing imports / dependency |
|---|---|
| `force-states`, `dialogs`, `esc-gap` | Independent of earlier measurement phases; retain installed candidate/ci prerequisites |
| `groups` | Exact passing force capture |
| `text-limits-backlog` | Exact passing typed, force and groups captures |

Skip any phase whose import is incomplete, without input/reservation; retain
every unattempted check as a b3 gap. Within a phase, closure ends that branch;
no replacement input, second Dialog attempt or retry is authorized. N7's
independent N8 continuation still requires verified native owner exit and its
own established hold. This gate grants no pass, partial import, new phase,
extra turn, cap/deadline change or waiver. Provider refusal remains subject to
its separately reviewed attempt-bound policy; it is not a workload deviation
and this gate does not authorize continuing after it.

Collection/summary name only existing capture directories and keep omitted
selected phases incomplete. Preserve diagnostic summary exit 1 and all
`b3_gaps`; later passes cannot erase failures or promote partial evidence.
The [one-a6 rule](#prepare-qualification-authority-and-evidence) still applies:
a kit fault ends with option B and every remaining gap; a product finding stops
for the MI.

## Collect, summarize and rerun

Fetch evidence even on nonpass. Never export backups, settings or process
environments. Raw captures/transcripts remain private until deliberately
scrubbed; do not open `raw/auth-status.json`. Phase `manifest.json` binds
candidate/kit/provider, deadline, cases, owned Launches, hook ownership, observed
starts, problems and artifact hashes. `commands.jsonl` records argv, start/end,
exit, timeout and output references. `raw/qualification-ledger-before.json`,
`raw/qualification-ledger-after.json`, observations/import index, scoped
read-only snapshots, exact requests, trail and cleanup retain judgment inputs.

Before classifying parent hooks, provider-progress checks refresh all active
owned Claude siblings read-only. Checked and sibling tuples use the same scoped
transcript resolver; hooks cannot establish ownership. Pending identities or
an unpublished own receipt stay within the existing bounded wait, without
accepting readiness, renewing the deadline or adding input. Once all parents
are bound, a foreign tuple reports `does not match any bound owned parent`,
including the hook's `session_id`, `event` and `invocation`.

Passive receipts publish atomically from `receipt.tmp` to `receipt.json`.
Live checks tolerate an absent or legacy empty/truncated in-flight receipt;
other integrity errors remain fatal. Sealed inventory still rejects interrupted,
incomplete, corrupt or foreign recordings.

After the selected execution path, run on the development host. For a full run, include
every current-attempt phase root in `--captures`, including
`/home/horde/ad-test/q-KEY-a1-setup`, so the sealed summary retains setup evidence.
Adapt the example to include only existing capture directories, omitting every
unrun dependent phase. Keep nonpass summaries, evidence and all selected gaps
under the [sealed continuation gate](#sealed-continuation-gate); provider refusal
remains subject to its separate attempt-bound policy.

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-summary --ledger /home/horde/ad-test/q-KEY-ledger.json --captures /home/horde/ad-test/q-KEY-a1-typed,/home/horde/ad-test/q-KEY-a1-forces,/home/horde/ad-test/q-KEY-a1-dialogs,/home/horde/ad-test/q-KEY-a1-groups,/home/horde/ad-test/q-KEY-a1-text,/home/horde/ad-test/q-KEY-a1-esc --out /home/horde/ad-test/q-KEY-a1-summary'"
mkdir -p -m 700 /home/horde/projects/agent-director-project/.scratch/b.kii/e8/live/KEY/a1
```

For shakedown collection, retain the standalone-install evidence:

```sh
scp -r -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test:/home/horde/ad-test/q-KEY-a1-summary ad-test:/home/horde/ad-test/q-KEY-ledger.json ad-test:/home/horde/ad-test/ci-install-KEY /home/horde/projects/agent-director-project/.scratch/b.kii/e8/live/KEY/a1/
```

For full-run collection, setup evidence is in the sealed summary; the skipped
standalone install creates no `ci-install-KEY` directory. Copy only:

```sh
scp -r -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test:/home/horde/ad-test/q-KEY-a1-summary ad-test:/home/horde/ad-test/q-KEY-ledger.json /home/horde/projects/agent-director-project/.scratch/b.kii/e8/live/KEY/a1/
```

`--out` names an absent directory, not a JSON file. The export contains
`summary.json`, `report.txt`, `index.json` and sealed evidence under capture IDs,
including imports/prior exports; it does not depend on an old VM path. If a
phase or summary stopped early, fetch each existing phase directory directly
with the same `scp -r` pattern. Preserve failures and unfinished raw evidence.

The report starts `PASS|FAIL|NOT_COMPLETED selected=… full=… b3=…`; JSON retains
`status`, `selected_status`, `full_status`, `b3_measurement_status`, `identity`,
`checks` (expected/observed/evidence), `coverage`, `named_premises`, `force_states`,
`route_bounds`, `timings`, `gaps`, `b3_gaps`, `cleanup`, `ledger`, `accounting` and history.
`b3_gaps` retains incomplete phase/check Results, unrun dependent measurements,
coverage-only obligations under `coverage/<id>` and incomplete children nested
under failed combined checks, sorted by phase/check. Nested entries are deduplicated
with inherited evidence; exported references retain capture prefixes. Coverage
entries retain their kind/source, so a missing R-a guard stays a premise-guard
gap. Gap export never downgrades a failed aggregate; measured timing gaps remain
separate.
The short text report lists reasons; use JSON for per-check facts and paths.
Selected shakedown completion does not mean full qualification. Deferred
setup/lifecycle/user-hooks/uncovered remain visible as incomplete. b3 readiness
requires every selected measurement, all typed pairs, both independent Esc
recoveries, Notification payload or bounded absence, interrupted-input placement
and exact wake-order/R-a guard references.

Check statuses are `pass`, `fail`, `not_completed`; `checks` displays evidenced
accepted-limit outcomes as `accepted_limit`. Workload outcomes stay incomplete.
Only `lost_wake_delay`, `wait_turn_raced`,
`user_hook_after_sighting`, `duplicate_text`, `unrecoverable_escaping`,
`handed_over_not_proven`, `esc_gap` and `never_sighted_hold` are accepted-limit
codes. They introduce no new public Result class. Missing proof blocks full
qualification, while failures remain alongside incomplete checks. Exit 0 from
phase/analyze/summary requires its applicable aggregate pass; the file-only
continuation command has the narrower exit rule above. Exit 1 denotes
nonpass or operational/evidence/output error; invalid invocation exits 2.

Timings retain send, return, physical issue, written completion, sighting,
transactional order, first eligible whole intake and first assistant text with
provider/Launch/request and original precision. First text is not semantic
acknowledgment, obedience or delivery confirmation; Claude has no
`delivered_confirmed` timing. Keep S1→S2 (G0's mid-turn contexts), O1→O2
(consecutive ordinary Stops) and F3→F4 (one force call) separate, including both
whole next inputs and completion/sighting/intake gaps. Never replace one pair
with another or infer order from the maximum of wall timestamps.

Offline scheduler analysis uses the same finalizer:

```sh
/opt/claude-live-kit/bin/claude-live qualification-analyze --evidence /opt/capture
```

Harness defects return to z9; product/expected-behavior/O4 changes go to the MI.
For an explicitly authorized affected-phase retry, first preserve the sealed
summary/raw evidence, then on the VM through the same `ad-shell` invocation:

```sh
/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live qualification-rerun --ledger /home/horde/ad-test/q-KEY-ledger.json --attempt a2 --allowance MI_ALLOWANCE --phase groups --dialog-cases D1,D2,D3,D4,D5,D6 --previous /home/horde/ad-test/q-KEY-a1-summary/summary.json
```

Use new `q-KEY-a2-*` paths. Retain the same compatible kit/candidate/product/
provider; changed identities cannot be silently imported. A groups-only retry
imports F3/F4 from a retained compatible, passing force capture; it never
silently runs force-states. Text/limits
needs the same O1/O2 small-drain and cap facts, without another force/drain.
Missing or nonpassing prerequisites stop before spending turns. Summary takes only
current-attempt roots plus `--previous` pointing to the sealed old summary. A
selected phase missing a current capture is incomplete; old results and charges
remain history. Explicit allowance still cannot exceed cumulative hard ceilings.
This is separate from [signal fixture requalification](#deliberate-requalification).

## Run once and collect

After a passing installation, the VM worker invokes one probe:

```sh
ssh -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test "/home/horde/ad-test/bin/ad-shell -c '/home/horde/ad-test/ci-kit-KEY/kit/bin/claude-live probe --kit /home/horde/ad-test/ci-kit-KEY/kit --home /home/horde/ad-test/home --evidence /home/horde/ad-test/ci-signals-KEY'"
```

Each phase has nine minutes total, including 90 s of cleanup (and final
collection). The probe uses two owned Launches with plan
`wake-sighting-v1` and sibling variant `held-steer-v1`:

| Launch | Scheduled/reserved turns | Exercise |
|---|---:|---|
| Primary | 4 | Startup; forced wake; later Plain Wait Turn wake; Reserved wake last. STEER and Plain are accepted while the earlier written wake is unsighted and STEER remains Held. |
| Continuation | 2 | Startup; forced wake. A one-shot sibling Stop hook continues with a real foreground tool while a later STEER remains Held, then a distinct post-sighting tool permits its one issue. |

Six turns are reserved. The hard cap is seven across the **sum** of both
Launches' monotonic observed turn maxima, never their maximum or the last
sample alone. Continuation model requests and context injections are logged
separately; any actual extra turn counts. The spare slot covers provider
scheduling, not another attempt, force or Launch. A missed unsighted/Held/tool
window is `not_completed` without retry. Never add manual prompts or sends.
Put an unsightable/Reserved wake last or in an isolated Launch: it holds every
later Message, including Steer Turn, until Launch End. This probe sends
nothing after its Reserved case.

The shared [stop and cleanup rules](#stop-and-cleanup-rules) apply to both
Launches and the scratch sibling continuation registration.

Fetch results even on a nonpass. After an install failure fetch only its
evidence directory. On the development host:

```sh
mkdir -m 700 /absolute/new-local-evidence
scp -r -F /home/horde/projects/agent-director-project/.ad-test-ssh/config -o RemoteCommand=none -o RequestTTY=no ad-test:/home/horde/ad-test/ci-install-KEY ad-test:/home/horde/ad-test/ci-signals-KEY /absolute/new-local-evidence/
```

The [shared evidence records](#collect-summarize-and-rerun) also retain
`probe_plan`, both owned Launches and snapshot read-completion times for this
probe.

## Analyze and read the verdict

Both the live probe and offline CLI call `signals.Analyze`; its expectations
come from the contract/corpus and capability table, not from a claimed pass
in the manifest. In an offline scheduler container with the verified kit at
`/opt/claude-live-kit` and prepared evidence at `/opt/capture`, run:

```sh
/opt/claude-live-kit/bin/claude-live analyze --evidence /opt/capture --out /out/verdict.json
```

For an authorized analyzer repair, build the executable from that exact
source in the scheduler and record its identity alongside the original kit;
never relabel the captured candidate. `--out` must name a new file. The CLI
writes schema-1 JSON there and prints `signals.Format` diagnostics. `probe`
prints JSON and retains `verdict.json` in its evidence directory.

Each mandatory `results` entry has `signal_id`, `status`
(`pass`, `fail`, `not_completed`), `reason`, `expected`, `observed` and
`evidence` references. Exit 0 requires all mandatory results to pass; exit 1
covers fail/incomplete or evidence/output errors; invalid invocation exits 2.
Missing prerequisites or an unobserved overlap are incomplete. A missing or
changed signal after an independently completed exercise, or contrary observed
order, fails. An independent failure survives another incomplete result.
For example, a changed completed wake input produces a diagnostic such as:

```text
wake-stop-continuation: fail — whole wake input must precede continuation STEER input
```

`named_premises` is separate metadata (`id`, `reference`, `reason`), not a
result. It names `steer-wake-order` / R-a: a later wake never passes earlier
pending PostToolBatch context. AD's `input_unresolved` force refusal and
ordinary awaiting-take guard prevent that live race. It remains named and
unmeasured in JSON and printed output, even on early evidence errors; it has
no pass/fail status and cannot make an otherwise passing run incomplete.
Reachable P-c does not measure this direction.

Passive payloads corroborate fields. AD's own records prove sighting, order
and issue; exact whole transcript requests prove model uptake. Recorder
timestamps, requested tool behavior, assistant echoes and public
`sent_unconfirmed` Results are insufficient. These transcript reads are test
evidence only.

The continuation result's `observed.wake_input_form` identifies
`user-system-reminder` or `system-stop-continuation`. The latter is accepted
only after a verified Stop continuation, on the first eligible request after
sighting, matching the queued wake attachment's complete rendered text exactly
once with only the outer reminder removed. Generic/user intake is unchanged.
This is [observed Claude Code 2.1.311 behavior relied on by P-b](signals/testdata/claude/passing/PROVIDER-BEHAVIOUR.md).

Current mandatory check IDs include `hook-completion-order`, which checks
written plus uniquely bound sighting and maps to qualification's
`wake-order-point`, and `wake-stop-continuation`, which checks the Held-steer/tool
continuation. The former's name does not make completion order a provider premise.
Separately, `wake-stop-no-tools` / P-a is retired; `steer-wake-order` / R-a is
named, unmeasured metadata rather than a mandatory live result.

## Deliberate requalification

1. Preserve the failed/new-version run, raw originals and all identities.
   Diagnose the named contract against independent exercise completion.
   A changed version label alone is not failure; a changed provider form must
   fail, not silently pass. Send product/contract/O4 changes to the MI before
   accepting a new expectation. Replacing the baseline cannot qualify changed
   behavior, and a failed run grants no automatic rerun.
2. Obtain an authorized, genuinely passing post-wake-order capture with a fresh
   kit. Preserve the four-part [Held witness](../../docs/architecture.md#claude-signal-qualification),
   both Launch/session identities, accepted overlap, issue/written/sighting/order
   facts, exact request chronology, controlled bytes and original timing
   precision. Record provider, candidate, kit, source and any authorized offline
   analyzer drift truthfully.
3. Build an allowlisted scrubbed copy only. Replace private IDs/paths
   consistently without breaking joins; retain full relevant request messages,
   output configuration, rendering and causal hook/tool records. Keep originals
   and the private mapping outside git. Exclude original `raw/auth-status.json`
   before reading, hashing or copying inputs; create `{}` plus newline at that
   path in the copy and recompute its index. Recompute changed artifact/receipt
   digests and canonical journal hashes/references after scrubbing.
4. Keep one immutable positive baseline in `signals/testdata/claude/passing/`,
   including `provenance.json` and `PROVIDER-BEHAVIOUR.md`. Use the
   [shared fixture loader](../../docs/architecture.md#claude-signal-capture-reusable-test-fixture)
   for analyzer and exact CLI tests; mutate only temporary copies. Historical
   captures 1–5 retain their current replay verdicts, not passing-baseline status.
   Constructed or synthetic data never substitutes for a live positive.
5. On the scheduler, run the callable analyzer and exact CLI, plus the positive
   and independent per-signal negative tests. P-b and P-c need separate
   reversals preserving valid identities, hashes, overlap and issue chronology;
   an integrity error or missing exercise is not their intended negative.
   Retain the independent continuation/witness/form controls. From the frozen
   source at `/work`, the targeted test commands are:

   ```sh
   go test -race -count=1 -run '^TestClaudeLive' ./test/claude-live/signals
   go test -race -count=1 -run '^TestClaudeLive' ./test/claude-live/cmd/claude-live
   go test -race -count=1 -run '^TestClaudeLiveProbeScheduling$' ./test/claude-live/runner
   ```

Keep the per-signal verdicts, job IDs and source correspondence with the
qualification report. Baseline replacement, synthetic positives, silent
restamping and softened expectations do not establish qualification.
