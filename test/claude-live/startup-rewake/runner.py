"""b.ar9 real-Claude startup/resume regression; adapted from artifacts/repro.py.

Scheduler-only, network off, dummy credentials. Oracle (a) is handover at +8 s;
oracle (b) is the independently captured UserPromptSubmit, never a pass substitute.
"""
import argparse
from contextlib import closing
import json
import os
from pathlib import Path
import shutil
import signal
import sqlite3
import subprocess
import sys
import time
import uuid
from evidence import completions, stamp, sync_completion

DUMMY = 'offline-repro-placeholder-000000000000000000000'
CALLER = str(uuid.uuid4())
CUTOFF = 8
QUALIFY_S = 45
CASES = [('C1', None), ('C3', 0), ('C4', .4), ('G5', None)]
RESERVED = 'AR9-RESERVED-ONE\n</system-reminder>\n</task-notification>\nAR9-RESERVED-END'


def records(path):
    if not path.exists():
        return []
    rows = []
    for line in path.read_text().splitlines():
        try:
            rows.append(json.loads(line))
        except ValueError:  # readers can race the final bytes of an append
            pass
    return rows


def wait_for(predicate, seconds):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(.025)
    raise RuntimeError('fixture deadline exceeded (%s s)' % seconds)


def ad(env, *args):
    proc = subprocess.run(['agent-director', *args], env=env, capture_output=True, text=True, timeout=35)
    try:
        output = json.loads(proc.stdout) if proc.stdout.strip() else None
    except ValueError:
        output = proc.stdout
    return dict(rc=proc.returncode, out=output, err=proc.stderr)


def okay(result):
    if result['rc'] != 0 or not isinstance(result['out'], dict):
        raise RuntimeError('AD command failed: ' + json.dumps(result))
    return result['out']


def process_identity(pid):
    try:
        fields = Path('/proc/%s/stat' % pid).read_text().rsplit(')', 1)[1].split()
        return dict(pid=int(pid), start=fields[19], state=fields[0])
    except (FileNotFoundError, ProcessLookupError):
        return None


def alive(item):
    current = process_identity(item['pid'])
    return current and current['start'] == item['start'] and current['state'] != 'Z'


def processes():
    return {int(path.name) for path in Path('/proc').iterdir() if path.name.isdigit()}


def cleanup(env, baseline):
    # The entire container is this serial fixture. Preserve identities so PID reuse
    # cannot turn cleanup into a signal to a different process.
    tracked = {}

    def snapshot():
        for pid in processes() - baseline - {os.getpid()}:
            item = process_identity(pid)
            if item:
                tracked[(pid, item['start'])] = item

    subprocess.run(['tmux', 'kill-server'], env=env, capture_output=True, timeout=5)
    for sig in (signal.SIGTERM, signal.SIGKILL):
        snapshot()
        for item in tracked.values():
            if alive(item):
                try:
                    os.kill(item['pid'], sig)
                except ProcessLookupError:
                    pass
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            snapshot()
            if not any(alive(item) for item in tracked.values()):
                return []
            time.sleep(.05)
    return [item for item in tracked.values() if alive(item)]


def read_store(home, iid):
    # A read-only transaction samples row, launch and custody together. No AD read
    # runs recovery before the cutoff. Busy timeout fixes define-bug's locked reads.
    db = home / '.config/agent-director/state.db'
    with closing(sqlite3.connect(db.as_uri() + '?mode=ro', uri=True, timeout=5)) as conn:
        conn.row_factory = sqlite3.Row
        conn.execute('PRAGMA busy_timeout=5000')
        conn.execute('BEGIN')
        row = dict(conn.execute('SELECT instance_id, state, session_id, jsonl_path, pid, proc_starttime, '
                                'tmux_session_name, pane_id, launch_token, busy_conversation_id '
                                'FROM spawns WHERE instance_id=?', (iid,)).fetchone())
        launch = dict(conn.execute('SELECT wake_path, route_kind, busy_send FROM busy_send_launches '
                                   "WHERE instance_id=? AND phase='current'", (iid,)).fetchone())
        messages = [dict(value) for value in conn.execute(
            'SELECT message_id, accepted_seq, result_class, result_final, wait_reason, place, reserved, '
            'handed_over_at_ms, bound_session_id FROM busy_send_messages WHERE conversation_id=? '
            'ORDER BY accepted_seq', (row['busy_conversation_id'],))]
        return dict(row=row, launch=launch, messages=messages,
                    held_count=sum(message['place'] == 'held' for message in messages),
                    reserved_count=sum(message['reserved'] for message in messages), sampled_at=time.time())


def hooks(out):
    return [json.loads(path.read_text()) for path in sorted(out.glob('hook-*.json'))]


def session_starts(home):
    return [row for row in records(home / '.config/agent-director/ad-trail.jsonl')
            if row.get('event') == 'ad.hook.fired' and row.get('event_name') == 'SessionStart']


def send_m1(env, iid, body):
    return ad(env, 'send-keys', '--instance-id', iid, '--text', body, '--confirmed-delivery',
              '--caller-uuid', CALLER, '--delivery-request-id', 'm1')


def capture(env, home, out, iid):
    errors = []
    if iid:
        # Direct tmux, not AD read-pane (the original fixture captured an empty pane).
        panes = subprocess.run(['tmux', 'list-panes', '-a', '-F', '#{pane_id}'], env=env,
                               capture_output=True, text=True, timeout=5)
        (out / 'tmux-panes.txt').write_text(panes.stdout + panes.stderr)
        if panes.returncode or not panes.stdout.strip():
            errors.append('no direct tmux pane capture available: ' + panes.stderr)
        for index, pane in enumerate(panes.stdout.splitlines()):
            proc = subprocess.run(['tmux', 'capture-pane', '-p', '-S', '-500', '-t', pane], env=env,
                                  capture_output=True, text=True, timeout=5)
            (out / ('pane-%s.txt' % index)).write_text(proc.stdout + proc.stderr)
            if proc.returncode:
                errors.append('direct tmux capture failed: ' + proc.stderr)
    if iid and not list((home / '.claude/debug').glob('*.txt')):
        errors.append('Claude debug log missing')
    for source, destination in ((home / '.claude/debug', out / 'debug'),
                                (home / '.claude/projects', out / 'transcripts')):
        if source.exists():
            shutil.copytree(source, destination, symlinks=True, dirs_exist_ok=True)
    config = home / '.config/agent-director'
    for name in ('ad-trail.jsonl', 'errors.log'):
        if (config / name).exists():
            shutil.copy2(config / name, out / name)
    if errors:
        raise RuntimeError('; '.join(errors))


def qualify_prompt(prompts, body, expected_label):
    # TR1: a FileChanged packet cannot measure the SessionStart route. Compare
    # the whole single-message provider prompt, not just a label/escaped substring.
    packed = '[agent-director: message 1 of 1]\n' + body
    escaped = packed.replace('</system-reminder>', '&lt;/system-reminder>').replace(
        '</task-notification>', '<\\/task-notification>')
    expected = ('<task-notification>\n<summary>Stop hook feedback</summary>\n</task-notification>\n'
                '<system-reminder>\nStop hook blocking error from command "%s": ' % expected_label)
    expected += escaped + '\n</system-reminder>'
    selected = [prompt for prompt in prompts if expected_label in prompt['labels']]
    result = dict(status='incomplete', expected_label=expected_label,
                  observed_labels=[prompt['labels'] for prompt in prompts],
                  reason='no observed ' + expected_label + ' prompt', matched_prompt_count=0,
                  rendering_status='incomplete', eligible_without_rescue=False)
    if len(prompts) > 1:
        result.update(status='fail', rendering_status='fail', reason='duplicate m1 prompts observed')
    elif selected:
        # TR5: rendering and no-rescue eligibility are separate facts. Delayed
        # exact intake must not become a byte-mismatch failure in the matrix.
        exact = selected[0]['prompt'] == expected
        if not exact:
            result.update(status='fail', rendering_status='fail',
                          reason='observed source prompt differs from exact wrapper/body')
        else:
            eligible = selected[0]['before_m2']
            result.update(status='pass' if eligible else 'incomplete', rendering_status='pass',
                          matched_prompt_count=1, eligible_without_rescue=eligible,
                          reason='exact source wrapper and body observed without rescue' if eligible
                          else 'exact source wrapper/body observed after m2; observation only')
    elif any(not prompt['labels'] for prompt in prompts):
        result.update(status='fail', rendering_status='fail', reason='m1 observed in an unknown wrapper')
    return result


def analyze(info, out):
    ss = info.get('sessionstart_ts')
    cutoff = ss + CUTOFF if ss else None
    observed = info.get('at_cutoff', {})
    messages = observed.get('messages', [])
    m1 = messages[0] if len(messages) == 1 else {}
    errors = list(info.get('errors', []))
    if not ss:
        errors.append('no target SessionStart')
    if info.get('m1_admitted_class') != 'held' or not info.get('held_before_target_start'):
        errors.append('m1 was not Held before target start')
    if info['mode'] == 'resume' and not info.get('same_conversation'):
        errors.append('resume did not retain session and conversation identity')
    sibling = [row for row in hooks(out) if row['event'] == 'SessionStart' and row['stage'] == 'target']
    timing = None
    sibling_completion = None
    if info['scenario'] in ('C3', 'C4'):
        timed = [row for row in sibling if 'output' in row]
        finished = (completions(Path(info['home']), info['source'], info['target_start_at'],
                                info['sibling_command']) if info.get('target_start_at') else [])
        if len(timed) == 1 and len(finished) == 1 and ss:
            sibling_completion = finished[0]
            timing = sibling_completion['at'] - ss
            if timed[0]['sync_completion'] != info['sync_completion']:
                errors.append('sibling and runner disagree on synchronous SessionStart evidence')
            if sibling_completion['status'] != 0:
                errors.append('sibling hook failed')
        window = (-.05, .15) if info['scenario'] == 'C3' else (.30, .49)
        if timing is None or not window[0] <= timing <= window[1]:
            errors.append('sibling missed %s timing window %s: %s' % (info['scenario'], window, timing))
    # The m2 rescue is strictly after the sampled oracle and never part of its pass.
    handed = (m1.get('result_class') in ('sent_unconfirmed', 'delivered_confirmed')
              and m1.get('handed_over_at_ms') is not None and cutoff is not None
              and m1['handed_over_at_ms'] <= cutoff * 1000 and observed.get('held_count') == 0)
    prompts = []
    for row in hooks(out):
        prompt = row['payload'].get('prompt', '')
        if row['event'] != 'UserPromptSubmit' or info['body'].splitlines()[0] not in prompt:
            continue
        labels = [label for label in ('SessionStart:startup', 'SessionStart:resume', 'FileChanged')
                  if ('Stop hook blocking error from command "%s": ' % label) in prompt]
        prompts.append(dict(at=row['entry'], before_cutoff=cutoff is not None and row['entry'] <= cutoff,
                            before_m2=row['entry'] < info.get('m2_at', float('inf')),
                            labels=labels, prompt=prompt))
    (out / 'm1-prompts.json').write_text(json.dumps(prompts, indent=2))
    qualified = qualify_prompt(prompts, info['body'], 'SessionStart:' + info['source'])
    if errors:
        qualified.update(status='fail', reason='invalid fixture evidence: ' + '; '.join(errors))
    reserved = qualified['status'] if info['scenario'] == 'reserved' else None
    return dict(case=info['case'], scenario=info['scenario'], mode=info['mode'], rep=info['rep'],
                valid=not errors, errors=errors, oracle_a='pass' if handed and not errors else 'fail',
                m1_at_cutoff=m1.get('result_class'), held_count=observed.get('held_count'),
                sibling_exit_s=round(timing, 4) if timing is not None else None,
                sync_completion=info.get('sync_completion'), sibling_completion=sibling_completion,
                wake_mtime_s=info.get('wake_mtime_s'),
                handover_precedes_sync_completion=(m1.get('handed_over_at_ms') is not None and ss is not None
                                                   and m1['handed_over_at_ms'] < ss * 1000),
                source_qualification=qualified,
                user_prompt_submit=[{key: value for key, value in prompt.items() if key != 'prompt'}
                                    for prompt in prompts], reserved_tags=reserved,
                reserved_rendering=qualified['rendering_status'] if info['scenario'] == 'reserved' else None)


def run_case(scenario, delay, mode, rep, qualification=False):
    name = '%s-%s-%s' % (mode, scenario, rep)
    out = Path('/out') / name
    out.mkdir()
    # Qualification uses G5 so the sync path cannot race a startup claim with
    # its initial file touch. Only the real SessionStart output can qualify D3.
    home = Path('/work/homes') / (('G5|' if scenario == 'G5' or qualification else '') + name)
    (home / '.claude').mkdir(parents=True)
    (home / '.claude.json').write_text(json.dumps(dict(
        hasCompletedOnboarding=True, lastOnboardingVersion='2.1.332', theme='dark',
        customApiKeyResponses=dict(approved=[DUMMY[-20:]], rejected=[]),
        projects={'/work/project': dict(hasTrustDialogAccepted=True, hasCompletedProjectOnboarding=True,
                                        projectOnboardingSeenCount=1, allowedTools=[])})))
    (out / 'sibling-watch').touch()
    (out / 'stage').write_text('seed' if mode == 'resume' else 'target')
    command = 'python3 /opt/sibling.py %s %s' % (out, '-' if delay is None else delay)
    # User hooks observe input without supplying input or changing its contents.
    (home / '.claude/settings.json').write_text(json.dumps({'hooks': {
        event: [{'hooks': [{'type': 'command', 'command': command}]}]
        for event in ('SessionStart', 'UserPromptSubmit')}}))
    tmuxdir = Path(os.environ['TMPDIR']) / ('tmux-' + name)
    tmuxdir.mkdir(mode=0o700)
    excluded = {'CLAUDECODE', 'CLAUDE_CONFIG_DIR', 'ANTHROPIC_AUTH_TOKEN', 'ANTHROPIC_BASE_URL',
                'TMUX', 'TMUX_PANE', 'XDG_CONFIG_HOME', 'XDG_DATA_HOME', 'XDG_CACHE_HOME'}
    env = {key: value for key, value in os.environ.items()
           if key not in excluded and not key.startswith('AGENT_DIRECTOR_')}
    env.update(HOME=str(home), ANTHROPIC_API_KEY=DUMMY, DISABLE_AUTOUPDATER='1', TMUX_TMPDIR=str(tmuxdir),
               CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC='1', TERM='xterm-256color')
    body = RESERVED if scenario == 'reserved' else 'AR9-HELD-ONE-' + name
    info = dict(case=name, scenario=scenario, mode=mode, rep=rep, body=body, home=str(home), errors=[],
                source='startup' if mode == 'fresh' else 'resume', sibling_command=command,
                qualification=qualification)
    baseline, iid = processes(), None
    try:
        if mode == 'fresh':
            info['target_start_at'] = time.time()
            (out / 'target.json').write_text(json.dumps(
                dict(source=info['source'], not_before=info['target_start_at'])))
        # --debug has an optional filter argument. A boolean option separates it
        # from the seed prompt so Claude cannot consume that prompt as a filter.
        args = ['--debug', '--verbose'] + (['AR9-SEED-' + name] if mode == 'resume' else [])
        info['spawn'] = ad(env, 'spawn', '--agent', 'claude', '--delivery', 'busy_send', '--cwd',
                           '/work/project', '--extra-env', 'ANTHROPIC_API_KEY=' + DUMMY, '--', *args)
        iid = okay(info['spawn'])['instance_id']
        info['instance_id'] = iid
        if mode == 'resume':
            wait_for(lambda: any(row['event'] == 'UserPromptSubmit' and row['stage'] == 'seed'
                                 for row in hooks(out)), 30)
            info['seed_store'] = read_store(home, iid)
            sid = info['seed_store']['row']['session_id']
            transcript = home / '.claude/projects/-work-project' / (sid + '.jsonl')
            wait_for(lambda: transcript.exists() and transcript.stat().st_size > 0, 20)
            seed_process = process_identity(info['seed_store']['row']['pid'])
            if not seed_process:
                raise RuntimeError('seed process identity missing')
            info['pause'] = ad(env, 'pause', '--instance-id', iid)
            okay(info['pause'])
            if alive(seed_process):
                raise RuntimeError('seed process survived pause')
            if read_store(home, iid)['row']['state'] != 'ended':
                raise RuntimeError('pause did not record ended')
            info['m1_send'] = send_m1(env, iid, body)
            info['before_resume'] = read_store(home, iid)
            if info['before_resume']['held_count'] != 1:
                raise RuntimeError('m1 not retained in old conversation before resume')
            (out / 'stage').write_text('target')
            ss_before = len(session_starts(home))
            info['target_start_at'] = time.time()
            (out / 'target.json').write_text(json.dumps(
                dict(source=info['source'], not_before=info['target_start_at'])))
            info['resume'] = ad(env, 'resume', '--instance-id', iid, '--delivery', 'busy_send')
            okay(info['resume'])
        else:
            ss_before = 0
            info['m1_send'] = send_m1(env, iid, body)
        info['m1_send_done'] = time.time()
        admitted = okay(info['m1_send'])
        info['m1_admitted_class'] = admitted.get('class')
        starts = wait_for(lambda: session_starts(home)[ss_before:], 35)
        info['first_sessionstart_ts'] = stamp(starts[0]['ts'])
        info['sync_completion'] = wait_for(lambda: sync_completion(home, info['source'],
                                                                  info['target_start_at']), 35)
        ss = info['sessionstart_ts'] = info['sync_completion']['at']
        info['held_before_target_start'] = (info['before_resume']['held_count'] == 1 if mode == 'resume'
                                           else info['m1_send_done'] < info['first_sessionstart_ts'])
        # Observations only from here until +8 s. In particular no get/sweep, no
        # m2, no force, no Enter, and no harness write to either watched file.
        time.sleep(max(0, ss + CUTOFF - time.time()))
        info['at_cutoff'] = read_store(home, iid)
        wake = Path(info['at_cutoff']['launch']['wake_path'])
        info['wake_mtime_s'] = wake.stat().st_mtime - ss
        if mode == 'resume':
            old, new = info['before_resume']['row'], info['at_cutoff']['row']
            info['same_conversation'] = (old['session_id'] == new['session_id']
                                         and old['busy_conversation_id'] == new['busy_conversation_id']
                                         and old['launch_token'] != new['launch_token'])
        if qualification:
            # Remain completely passive through the qualification deadline:
            # no m2, get/sweep recovery, force, keys, touch or replacement send.
            time.sleep(max(0, ss + QUALIFY_S - time.time()))
            info['observation_end_at'] = time.time()
            info['after_observation'] = read_store(home, iid)
        else:
            info['m1_lookup_at_cutoff'] = ad(env, 'get-delivery', '--caller-uuid', CALLER,
                                             '--delivery-request-id', 'm1')
            info['get_after_cutoff'] = ad(env, 'get', '--instance-id', iid)
            info['m2_at'] = time.time()
            info['m2'] = ad(env, 'send-keys', '--instance-id', iid, '--text', 'AR9-SECOND-' + name,
                            '--confirmed-delivery', '--caller-uuid', CALLER, '--delivery-request-id', 'm2')
            time.sleep(20 if scenario == 'reserved' else 3)
            info['observation_end_at'] = time.time()
            info['after_m2'] = read_store(home, iid)
    except Exception as error:
        info['errors'].append('%s: %s' % (type(error).__name__, error))
    finally:
        try:
            capture(env, home, out, iid)
        except Exception as error:
            info['errors'].append('capture failed: ' + str(error))
        info['analysis'] = analyze(info, out)
        info['survivors'] = cleanup(env, baseline)
        if info['survivors']:
            info['analysis']['errors'].append('fixture process survived cleanup')
            info['analysis'].update(valid=False, oracle_a='fail')
        (out / 'result.json').write_text(json.dumps(info, indent=2))
        shutil.rmtree(home)
        shutil.rmtree(tmuxdir)
    print('RESULT ' + json.dumps(info['analysis']), flush=True)
    return info['analysis']


def main():
    if (not Path('/.dockerenv').exists() or Path('/proc/1/comm').read_text().strip() != 'tini'
            or os.geteuid() == 0):
        raise RuntimeError('only run as non-root under tini in a container')
    selection = json.loads(Path('/opt/selection.json').read_text())
    parser = argparse.ArgumentParser()
    parser.add_argument('--part', choices=('fresh', 'resume', 'qualification'), default=selection['part'])
    parser.add_argument('--reps', type=int, default=selection['reps'])
    args = parser.parse_args()
    if args.reps < 2:
        raise RuntimeError('at least two repetitions are required; missed windows are failures, never retried')
    # Fail closed before the 625 s run limit, including fixture setup and cleanup.
    def exceeded(*_):
        print('SUMMARY ' + json.dumps(dict(failed=['run exceeded 620 s'], incomplete=True)), flush=True)
        # An expired run is incomplete. Exit directly so per-case finally blocks
        # cannot push it past the cap; container teardown reaps its fixture tree.
        os._exit(1)

    signal.signal(signal.SIGALRM, exceeded)
    signal.alarm(620)
    started = time.monotonic()
    print('VERSION claude ' + subprocess.check_output(['claude', '--version'], text=True).strip(), flush=True)
    print('VERSION agent-director ' + subprocess.check_output(['agent-director', 'version'], text=True).strip(), flush=True)
    print('REVISION ' + Path('/src/REVISION').read_text().strip(), flush=True)
    platform = subprocess.run(['bash', '/src/test/driver/platform-env.sh'], capture_output=True, text=True, timeout=15)
    Path('/out/platform-env.json').write_text(platform.stdout)
    print('PLATFORM_ENV ' + platform.stdout.strip(), flush=True)
    results = []
    if args.part == 'qualification':
        plan = [('qualify-startup', None, 'fresh', 1), ('qualify-resume', None, 'resume', 1),
                ('reserved', None, 'fresh', 1)]
    else:
        plan = [(scenario, delay, args.part, rep) for rep in range(1, args.reps + 1)
                for scenario, delay in CASES]
        if args.part == 'fresh':
            plan.append(('reserved', None, 'fresh', 1))
    for scenario, delay, mode, rep in plan:
        results.append(run_case(scenario, delay, mode, rep, qualification=args.part == 'qualification'))
        Path('/out/all-results.json').write_text(json.dumps(results, indent=2))
    Path('/out/all-results.json').write_text(json.dumps(results, indent=2))
    if args.part == 'qualification':
        requirements = ('startup_wrapper', 'resume_wrapper', 'reserved_startup_escapes')
        checks = {name: row['source_qualification'] for name, row in zip(requirements, results)}
        statuses = [check['status'] for check in checks.values()]
        qualified = dict(status='fail' if 'fail' in statuses else
                         ('pass' if all(status == 'pass' for status in statuses) else 'incomplete'),
                         checks=checks, observation_s=QUALIFY_S, rescue_events=False)
    else:
        qualified = dict(status='incomplete', reason='matrix handover results do not qualify D3; '
                         'the fixed tree also requires --part qualification')
    Path('/out/qualification.json').write_text(json.dumps(qualified, indent=2))
    print('QUALIFICATION ' + json.dumps(qualified), flush=True)
    summary = dict(part=args.part, cases=len(results), failed=[row['case'] for row in results if row['oracle_a'] != 'pass'],
                   reserved_tags={row['case']: row['reserved_tags'] for row in results if row['reserved_tags']},
                   reserved_failed=[row['case'] for row in results if row['reserved_tags'] == 'fail'],
                   observation_failed=[row['case'] for row in results
                                       if row['source_qualification']['rendering_status'] == 'fail'],
                   qualification=qualified,
                   run_s=round(time.monotonic() - started, 3))
    print('SUMMARY ' + json.dumps(summary), flush=True)
    failed = (summary['failed'] or summary['reserved_failed'] or summary['observation_failed']
              or qualified['status'] == 'fail')
    sys.exit(1 if failed else (2 if args.part == 'qualification' and qualified['status'] != 'pass' else 0))


if __name__ == '__main__':
    main()
