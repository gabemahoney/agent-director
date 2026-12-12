# Startup and resume re-wake regression (b.ar9)

Scheduler-only fixture: real npm Claude Code **2.1.332**, dummy API key,
runtime network off, fresh HOME and tmux server per case, and AD built from
the supplied source. Adapted from b.ar9's define-bug reproduction artifacts.

Package on the host (no repository binaries or tests run there):

```sh
python3 -I /absolute/checkout/test/claude-live/startup-rewake/prepare-context.py --root /absolute/checkout --context /absolute/scratch/rewake-fresh --part fresh
/home/horde/projects/sysadmin-project/box_admin_dev/box_admin_horde/job-scheduler/bin/jobsched submit --context /absolute/scratch/rewake-fresh --name rewake-fresh --channel C0B3X876XSB --network off --memory 8g
/home/horde/projects/sysadmin-project/box_admin_dev/box_admin_horde/job-scheduler/bin/jobsched wait --timeout 3h JOB_ID
```

Read the completed log before submitting another job. Repeat with fresh
context/name pairs and parts **resume**, then **qualification**. Fixed-tree
verification requires passing fresh/resume handover matrices **and** the
qualification verdict below. Matrix success alone does not qualify D3.

Add --revision 1dfe2971 for baseline red; otherwise the packager includes
the worktree's source changes. source-identity.json records regular-file
hashes and symlink targets. Delete source.tar after each job finishes.
The runner has a hard 620-second cap, below the 625-second run limit.
Keep build+run <=900 seconds; split larger matrices rather than retry them.

## Handover matrix: fresh / resume

Each part runs C1 control, C3 sibling watchPaths at +0 s, C4 at +0.4 s,
and G5 HOME containing a real |, twice. Fresh adds one reserved-tag body.
--reps increases matrix repetitions; qualification has three distinct cases.

Resume creates a real seed transcript, verifies keyless pause and process
exit, admits m1 Held on that ended conversation, then resumes with explicit
--delivery busy_send. It verifies preserved session/conversation IDs and a
new launch token. Seed setup is outside the measured target window.

Oracle (a), at +8 s from the synchronous AD SessionStart completion, requires
m1 handed over by that deadline and Held count zero. A read-only SQLite
transaction with busy_timeout=5000 samples custody before public reads can
run recovery. There is no harness input, watched-file touch, get/sweep or
force during the window. The later m2 rescue cannot turn (a) into a pass.

The anchor is Claude's debug completion of the exact synchronous command
/usr/local/bin/agent-director hook, including its source (startup/resume).
The async command has a different argv and cannot match. There is no fallback
to the first ad.hook.fired event. The sibling waits on that same passive
evidence. Its actual provider-recorded completion must fall within C3
[-0.05,+0.15] s or C4 [+0.30,+0.49] s relative to sync. Missing/ambiguous
completion evidence or a missed window fails without retry.

No sync touch is required: startup may drain Held before sync. Results retain
wake mtime relative to sync and whether m1's handover precedes sync completion.
Both completion lines and the sibling's own timing receipt are retained.

Oracle (b) separately saves raw UserPromptSubmit payloads and whether m1
appeared before cutoff/m2, with its SessionStart:startup, SessionStart:resume
or FileChanged label. Missing prompts do not change oracle (a). Each matrix
also emits an explicit incomplete qualification verdict, directing the caller
to the required qualification part.

Rendering and qualification eligibility are separate results. One exact
expected-source prompt observed after m2 has rendering_status pass but source
qualification incomplete (observation only); delayed intake alone does not
fail the handover matrix. Expected-source byte mismatches, unknown wrappers
and duplicate m1 prompts remain failures regardless of intake timing. The
summary's observation_failed list propagates these failures for every case.

## Fixed-tree D3 qualification

--part qualification runs three cases: plain fresh startup, plain resume,
and fresh reserved tags. Each uses a real G5 HOME to avoid the sync initial
file touch racing startup output. It still checks handover at +8 s, then
observes passively through +45 s from sync. There is no m2, get/sweep, force,
touch, replacement send or key input during that observation.

The QUALIFICATION line and qualification.json require all three:

- the entire expected SessionStart:startup prompt with the plain body;
- the entire expected SessionStart:resume prompt with the plain body;
- the reserved body through SessionStart:startup, with closing tags rendered
  as `&lt;/system-reminder>` and `<\/task-notification>`.

The comparison includes AD's standard single-message separator and the
complete provider prefix/suffix. FileChanged never qualifies a requirement.
An observed expected-source mismatch, unknown wrapper or ambiguous duplicate
is fail. Missing expected-source input, including FileChanged-only evidence,
is incomplete. Exact rendering after a rescue is also incomplete; it cannot
satisfy this gate. The qualification job exits 0 only when all three qualify and
handover checks pass; it exits 2 for incomplete qualification or 1 for failure.
Report an offline observation limit as incomplete, never as D3 success.

The matrix reserved case observes for 20 s after m2 (other matrix cases: 3 s).
Its reserved_rendering records exact bytes separately from reserved_tags,
which records source qualification. Exact post-m2 intake leaves reserved_tags
incomplete, never fail; genuine byte errors or duplicates still fail the
matrix. Neither observation replaces the separate no-rescue qualification gate.

Outputs: RESULT per case, QUALIFICATION, SUMMARY, result.json,
m1-prompts.json, atomic raw hook receipts, complete regular Claude debug logs,
transcripts, AD trail, and direct tmux pane captures. No model/API completion
is promised by this offline fixture.
