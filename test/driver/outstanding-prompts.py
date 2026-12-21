#!/usr/bin/env python3
"""Reusable outstanding-prompts lifecycle driver; use this for Docker cases.

Container-only: the shell harness resets the DB before each invocation. Inputs
select --agent claude|codex, --relay-mode on|off, --scenario own|family,
--session-id uuid|rollout-stem and --end-reason for provider-specific payloads.
Reuse this setup for prompt cases: it owns isolated launches/transcripts,
bounded observations, pane-hook.sh transport, FIFO draining and failure cleanup.
The existing stand-ins, real tmux, SQLite and relay IPC remain in the path.
"""

import argparse
from datetime import datetime
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import uuid


READ_VERBS = frozenset(('get', 'status', 'get-many', 'list', 'get-delivery', 'get-force'))


def run(*args, **kw):
    result = subprocess.run([str(a) for a in args], capture_output=True,
                            text=True, timeout=30, **kw)
    assert result.returncode == 0, (args, result.returncode, result.stdout, result.stderr)
    return result.stdout.strip()


def until(label, observe, ready):
    end = time.monotonic() + 10
    while True:
        value = observe()
        if ready(value):
            return value
        assert time.monotonic() < end, (label, value)
        time.sleep(.05)  # Bounded observation of current hook/process/proof eligibility.


class Lifecycle:
    """Shared setup for all prompt cases; reuse rather than copying launch code."""

    def __init__(self, args):
        self.args = args
        self.started = time.monotonic()
        roles = ('owner',) if args.scenario == 'own' else (
            ('parent', 'child', 'grandchild') if args.relay_mode == 'on' else ('parent', 'child'))
        self.ids = ['op-' + args.agent + '-' + role + '-' + str(uuid.uuid4()) for role in roles]
        self.owner = self.ids[-1]
        self.parents = dict(zip(self.ids, ['', *self.ids[:-1]]))
        self.subagent = str(uuid.uuid4())
        self.work = Path(tempfile.mkdtemp(prefix='outstanding-prompts-'))
        self.config = Path.home() / '.config/agent-director/config.toml'
        self.old_config = self.config.read_bytes() if self.config.exists() else None
        self.jobs, self.sessions, self.events = [], {}, []
        self.sids, self.transcripts = {}, {}
        self.label = 'prompt-family-root=' + str(uuid.uuid4())
        self.raw_input = '{"command":"echo outstanding prompt","description":"one-time permission"}'
        self.fifo = self.work / 'decision.fifo'
        self.reader, self.stream = None, None

    def api(self, verb, *args, **kw):
        # b.ssm: share the shell driver's bounded ErrStoreBusy handling.
        program = Path(__file__).resolve().with_name('ad-read.sh') if verb in READ_VERBS else 'agent-director'
        result = json.loads(run(program, verb, *args, **kw))
        self.events.append(dict(verb=verb, args=[str(a) for a in args], result=result))
        return result

    def get(self, instance):
        return self.api('get', '--instance-id', instance)

    def launch(self):
        self.config.parent.mkdir(parents=True, exist_ok=True)
        self.config.write_text('[launch]\ncodex_path = "/opt/driver/stand-in-codex/codex"\n')
        rollouts = self.work / 'codex/sessions/2026/11/23'
        rollouts.mkdir(parents=True)
        for instance in self.ids:
            home = self.work / (self.args.agent if self.args.scenario == 'own' else instance)
            home.mkdir(exist_ok=True)
            self.sids[instance] = str(uuid.uuid4())
            transcript = rollouts / ('rollout-' + self.sids[instance] + '.jsonl')
            self.transcripts[instance] = transcript
            transcript.write_text('{"type":"session_meta"}\n')
            launch_env = os.environ.copy()
            launch_env.pop('AGENT_DIRECTOR_INSTANCE_ID', None)
            if self.parents[instance]:
                launch_env['AGENT_DIRECTOR_INSTANCE_ID'] = self.parents[instance]
            launch_env['PATH'] = '/opt/driver/stand-in-claude:' + launch_env['PATH']
            name = 'cd-' + instance
            # Register before spawning so an assertion failure still cleans up.
            self.sessions[instance] = ([], name)
            extra = ['--label', self.label] if instance == self.ids[0] else []
            home_key = 'CODEX_HOME' if self.args.agent == 'codex' else 'CLAUDE_CONFIG_DIR'
            result = self.api('spawn', '--agent', self.args.agent, '--cwd', self.work,
                              '--instance-id', instance, '--tmux-session-name', name,
                              '--relay-mode', self.args.relay_mode,
                              *(['--delivery', 'typed'] if self.args.agent == 'claude' else []),
                              '--extra-env', home_key + '=' + str(home), *extra, env=launch_env)
            assert result['instance_id'] == instance, result
            row = self.get(instance)
            self.sessions[instance] = (['-S', row['tmux_socket']] if row.get('tmux_socket') else [], name)
            assert row['parent_id'] == self.parents[instance], row
            if self.args.agent == 'codex':
                until('Codex stand-in ready', lambda: (Path('/tmp/stand-in-codex') / instance / 'pid').exists(), bool)
            self.fire(instance, 'SessionStart', source='startup')
            # Claude uses the external stem; Codex records the payload verbatim.
            session_id = transcript.stem if self.args.agent == 'claude' else self.session_id(instance)
            until('SessionStart owns ' + instance, lambda: self.get(instance),
                  lambda r: r['state'] == 'waiting' and r['session_id'] == session_id)

    def session_id(self, instance):
        return self.transcripts[instance].stem if self.args.session_id == 'rollout-stem' else self.sids[instance]

    def start(self, instance, event, background=False, **extra):
        body = json.dumps(dict(hook_event_name=event, session_id=self.session_id(instance),
                               transcript_path=str(self.transcripts[instance]), cwd=str(self.work),
                               turn_id='op-turn-1', **extra), separators=(',', ':'))
        opts = ['--stdout-pipe', '--stream-fifo', str(self.fifo), '--background'] if background else []
        job = Path(run('/opt/driver/pane-hook.sh', '--agent', self.args.agent,
                       *opts, '--no-wait', instance, body))
        self.jobs.append(job)
        return job

    def join(self, job):
        return run('/opt/driver/pane-hook.sh', '--timeout', '10', '--wait', job)

    def fire(self, instance, event, **extra):
        job = self.start(instance, event, **extra)
        out = self.join(job)
        assert out == '' and (job / 'out').read_bytes() == b'', (instance, event, 'hook stdout must be empty', out)

    def open_fifo(self):
        os.mkfifo(self.fifo)
        self.stream = (self.work / 'decision.out').open('w')
        self.reader = subprocess.Popen(['cat', str(self.fifo)], stdout=self.stream)

    def allow(self, instance, token, job):
        decision = self.api('decide', '--instance-id', instance, '--request-token', token, '--decision', 'allow')
        assert decision['delivery'] == 'delivered', decision
        assert self.join(job) == '', 'FIFO owns stdout; helper stdout stays empty'
        assert self.reader.wait(timeout=10) == 0
        self.stream.close()
        assert json.loads((self.work / 'decision.out').read_text()) == {
            'hookSpecificOutput': {'hookEventName': 'PermissionRequest', 'decision': {'behavior': 'allow'}}}
        permission = self.api('get-permission', '--request-token', token)
        assert permission['decision'] == 'allow' and permission['delivery'] == 'delivered', permission

    def boundary(self, recorded_through):
        # Strict whole-second eligibility, never a sleep used as stimulus.
        second = until('record older than proof hook second', lambda: int(time.time()),
                       lambda now: now > recorded_through)
        self.events.append(dict(proof_boundary=second, recorded_through=recorded_through))
        return second

    def __enter__(self):
        return self

    def __exit__(self, exc_type, exc, traceback):
        try:
            for socket_args, name in reversed(list(self.sessions.values())):
                subprocess.run(['tmux', *socket_args, 'kill-session', '-t', name], capture_output=True, timeout=10)
        finally:
            try:
                if self.reader is not None:
                    if self.reader.poll() is None:
                        self.reader.terminate()
                    self.reader.wait(timeout=10)
            finally:
                if self.stream is not None:
                    self.stream.close()
                for job in self.jobs:
                    shutil.rmtree(job, ignore_errors=True)
                for instance in self.ids:
                    shutil.rmtree(Path('/tmp/stand-in-codex') / instance, ignore_errors=True)
                shutil.rmtree(self.work)
                if self.old_config is None:
                    self.config.unlink(missing_ok=True)
                else:
                    self.config.write_bytes(self.old_config)
                evidence = Path('/tmp/outstanding-prompts-artifacts')
                evidence.mkdir(exist_ok=True)
                name = '-'.join((self.args.agent, self.args.relay_mode, self.args.scenario))
                details = '\n'.join(json.dumps(event) for event in self.events) + '\n'
                (evidence / (name + '.jsonl')).write_text(details)
                # Successful shell-driver output is truncated: timing goes first.
                print('outstanding-prompts ' + name + (' passed ' if exc is None else ' FAILED ') +
                      json.dumps(dict(elapsed_seconds=round(time.monotonic() - self.started, 3))), flush=True)
                if exc is not None:
                    print(details, flush=True)


# b.92q: a Native Subagent's permission prompt outlives the main turn.
def own_lifecycle(h):
    agent, instance, subagent = h.args.agent, h.owner, h.subagent
    raw_input = h.raw_input
    api = h.api
    get = lambda: h.get(instance)
    start = lambda event, **kw: h.start(instance, event, **kw)
    fire = lambda event, **kw: h.fire(instance, event, **kw)
    socket_args, session = h.sessions[instance]

    def snapshot(stage, kind, prompt_id=None):
        row = get()
        many = api('get-many', instance)
        assert many['not_found'] == [] and len(many['spawns']) == 1, many
        other = many['spawns'][0]
        for value in (row, other):
            assert value['state'] == 'waiting', (stage, value)
            assert value['agent'] == agent and value['relay_mode'] == 'on', value
            prompts = value.get('outstanding_prompts')
            assert isinstance(prompts, list) and len(prompts) == 1, (stage, 'expected one outstanding prompt', value)
            p = prompts[0]
            assert set(p) == {'prompt_id', 'kind', 'subagent_id', 'tool_name', 'tool_input', 'requested_at', 'request'}, p
            assert isinstance(p['prompt_id'], str) and p['prompt_id'], p
            if prompt_id is not None:
                assert p['prompt_id'] == prompt_id, (stage, p)
            assert (p['kind'], p['subagent_id'], p['tool_name'], p['tool_input']) == (kind, subagent, 'Bash', raw_input), p
            assert p['request'] is not None and [p['request']] == value['unproven_requests'], value
            req = p['request']
            assert (req['tool_name'], req['tool_input'], req['requested_at']) == ('Bash', raw_input, p['requested_at']), p
            assert isinstance(req['request_token'], str) and req['request_token'], req
            assert req['proven_gone_at'] is None and req['proven_gone_how'] is None, req
            if kind == 'open':
                assert req['decision'] is None, req
                assert value['permission_requests'] == [], value
            else:
                assert req['decision'] == 'allow' and req['delivery'] == 'delivered', req
                assert value['permission_requests'] == [], value
        # Only compare the contract under test: independent row confirmation/probe
        # timestamps can advance. No request field is dropped or normalized.
        assert row['outstanding_prompts'] == other['outstanding_prompts'], (stage, row, other)
        p = row['outstanding_prompts'][0]
        h.events.append(dict(stage=stage, state=row['state'], prompts=row['outstanding_prompts']))
        return p

    def empty(stage, state):
        row = get()
        many = api('get-many', instance)
        assert many['not_found'] == [] and len(many['spawns']) == 1, many
        for value in (row, many['spawns'][0]):
            assert value['state'] == state, (stage, value)
            assert value.get('outstanding_prompts') == [], (stage, value)
            assert value['unproven_requests'] == [], (stage, value)
        h.events.append(dict(stage=stage, state=state, prompts=[]))

    h.open_fifo()
    job = start('PermissionRequest', background=True, agent_id=subagent,
                tool_name='Bash', tool_input=json.loads(raw_input))
    # Admission is observed through the old public field, so the pre-change
    # revision reaches the new-field assertion rather than a setup timeout.
    admitted = until('relay request admitted', get, lambda r: len(r['permission_requests']) == 1)
    assert admitted['permission_requests'][0]['decision'] is None, admitted
    assert not (job / 'rc').exists(), 'relay hook must still await decide'
    # Turn-end proof deliberately excludes requests from the hook's own
    # whole second (b.omt). Observe this request's eligibility boundary,
    # rather than using a fixed sleep or weakening the removal assertion.
    requested_at = admitted['permission_requests'][0]['requested_at']
    created_second = int(datetime.fromisoformat(requested_at.replace('Z', '+00:00')).timestamp())
    hook_second = h.boundary(created_second)
    h.events.append(dict(requested_at=requested_at, minimum_hook_start_second=hook_second, agent_id=subagent))
    fire('Stop' if agent == 'claude' else 'Interrupt')
    until('main turn ended', get, lambda r: r['state'] == 'waiting')
    opened = snapshot('main-turn-ended-open', 'open')
    token = opened['request']['request_token']
    h.allow(instance, token, job)
    answered = snapshot('relay-acknowledged', 'answered_may_still_show', opened['prompt_id'])
    for key in ('subagent_id', 'tool_name', 'tool_input', 'requested_at'):
        assert answered[key] == opened[key], (key, opened, answered)
    fire('SubagentStop', agent_id=subagent, agent_type='Explore', stop_hook_active=False)
    if agent == 'claude':
        empty('Claude-subagent-stopped', 'waiting')
    else:
        snapshot('Codex-subagent-stop-not-proof', 'answered_may_still_show', opened['prompt_id'])
        fire('Interrupt')
        snapshot('Codex-main-turn-end-not-proof', 'answered_may_still_show', opened['prompt_id'])
        fire('SessionEnd', reason=h.args.end_reason)
        run('tmux', *socket_args, 'send-keys', '-t', session, 'exit', 'Enter')
        until('Codex agent exited', get, lambda r: r['process_liveness'] == 'exited')
        empty('Codex-agent-ended', 'ended')


def family_lifecycle(h):
    ids, parents, subagent = h.ids, h.parents, h.subagent
    parent, child, owner = ids
    label, raw_input, events = h.label, h.raw_input, h.events
    api, get, start, fire = h.api, h.get, h.start, h.fire

    def markers(stage, count):
        expected = {'count': count, 'owner_ids': [owner] if count else []}
        for args, selected in (([], ids), (['--label', label], [parent])):
            def observe():
                rows = api('list', *args)['spawns']
                assert {r['instance_id'] for r in rows} == set(selected), (stage, args, rows)
                known = True
                for row in rows:
                    assert row['state'] == row['family_state'] == 'waiting', (stage, row)
                    # b.vid: retry only documented nulls; check every definite row now.
                    if row['prompt_marker'] is None:
                        known = False
                    else:
                        assert row.get('prompt_marker') == expected, (stage, 'expected family prompt marker', expected, row)
                    assert 'outstanding_prompts' not in row and 'family_outstanding_prompts' not in row, row
                return known
            until(stage + ' list ' + repr(args) + ': prompt_marker still null', observe, bool)
        events.append('FAMILY_MARKERS ' + json.dumps(dict(stage=stage, marker=expected, filtered_parent=parent)))

    def snapshot(stage, kind, previous=None):
        def observe():
            # As in E1, read the owner before comparing later reads. Any own-row
            # fallback observation is then stored before ancestor Family snapshots.
            owner_row = get(owner)
            rows = [get(parent), get(child), owner_row]
            many = api('get-many', *ids)
            assert many['not_found'] == [] and [r['instance_id'] for r in many['spawns']] == ids, many
            own = rows[-1]['outstanding_prompts']
            assert len(own) == 1 and [own[0]['request']] == rows[-1]['unproven_requests'], rows[-1]
            expected = dict(instance_id=owner, **own[0])
            assert set(expected) == {'instance_id', 'prompt_id', 'kind', 'subagent_id', 'tool_name', 'tool_input', 'requested_at', 'request'}, expected
            assert isinstance(expected['prompt_id'], str) and expected['prompt_id'], expected
            assert (expected['kind'], expected['subagent_id'], expected['tool_name'], expected['tool_input'], expected['requested_at']) == (
                kind, subagent, 'Bash', raw_input, requested_at), expected
            req = expected['request']
            assert (req['tool_name'], req['tool_input'], req['requested_at']) == ('Bash', raw_input, requested_at), req
            assert isinstance(req['request_token'], str) and req['request_token'], req
            assert req['proven_gone_at'] is None and req['proven_gone_how'] is None, req
            assert req['decision'] == (None if kind == 'open' else 'allow'), req
            if kind != 'open':
                assert req['delivery'] == 'delivered', req
            if previous is not None:
                for key in ('instance_id', 'prompt_id', 'subagent_id', 'tool_name', 'tool_input', 'requested_at'):
                    assert expected[key] == previous[key], (stage, key, previous, expected)
                assert req['request_token'] == previous['request']['request_token'], (previous, expected)
            known = True
            for batch in (rows, many['spawns']):
                for row in batch:
                    assert row['state'] == row['family_state'] == 'waiting', (stage, row)
                    assert row['parent_id'] == parents[row['instance_id']], row
                    assert 'prompt_marker' not in row, row
                    assert row['permission_requests'] == [], (stage, row)
                    if row['family_outstanding_prompts'] is None:
                        known = False
                    else:
                        assert row.get('family_outstanding_prompts') == [expected], (stage, row, expected)
                    assert row['outstanding_prompts'] == (own if row['instance_id'] == owner else []), (stage, row)
                    assert row['unproven_requests'] == ([req] if row['instance_id'] == owner else []), (stage, row)
            return expected if known else None
        expected = until(stage + ' get/get-many: family_outstanding_prompts still null',
                         observe, lambda value: value is not None)
        events.append('FAMILY_STAGE ' + json.dumps(dict(stage=stage, prompt=expected)))
        return expected

    for instance, children in ((parent, [child]), (child, [owner]), (owner, [])):
        rows = api('list', '--parent', instance)['spawns']
        assert [r['instance_id'] for r in rows] == children, (instance, rows)

    h.open_fifo()
    job = start(owner, 'PermissionRequest', background=True, agent_id=subagent,
                tool_name='Bash', tool_input=json.loads(raw_input))
    # Old fields establish admission so the pre-vw base reaches an assertion
    # about the new surface, rather than failing setup or compiling.
    admitted = until('grandchild request admitted', lambda: get(owner),
                     lambda r: len(r['permission_requests']) == 1)
    assert admitted['permission_requests'][0]['decision'] is None, admitted
    assert not (job / 'rc').exists(), 'relay hook must await decide'
    requested_at = admitted['permission_requests'][0]['requested_at']
    created_second = int(datetime.fromisoformat(requested_at.replace('Z', '+00:00')).timestamp())
    hook_second = h.boundary(created_second)
    events.append('FAMILY_PROOF_BOUNDARY ' + json.dumps(dict(requested_at=requested_at,
                  minimum_hook_start_second=hook_second, agent_id=subagent)))
    fire(owner, 'Stop')
    until('grandchild main turn ended', lambda: get(owner), lambda r: r['state'] == 'waiting')
    until('Family waiting after main turn', lambda: api('list')['spawns'],
          lambda rows: len(rows) == 3 and all(r['state'] == r['family_state'] == 'waiting' for r in rows))
    markers('main-turn-ended-open', 1)
    opened = snapshot('main-turn-ended-open', 'open')
    h.allow(opened['instance_id'], opened['request']['request_token'], job)
    markers('relay-acknowledged', 1)
    snapshot('relay-acknowledged', 'answered_may_still_show', opened)
    fire(owner, 'SubagentStop', agent_id=subagent, agent_type='Explore', stop_hook_active=False)
    markers('subagent-proven-gone', 0)
    def cleared():
        many = api('get-many', *ids)
        assert many['not_found'] == [] and [r['instance_id'] for r in many['spawns']] == ids, many
        known = True
        for row in [get(instance) for instance in ids] + many['spawns']:
            assert row['state'] == row['family_state'] == 'waiting', row
            if row['family_outstanding_prompts'] is None:
                known = False
            else:
                assert row.get('family_outstanding_prompts') == [], row
            assert row['outstanding_prompts'] == row['permission_requests'] == row['unproven_requests'] == [], row
        return known
    until('subagent-proven-gone get/get-many: family_outstanding_prompts still null', cleared, bool)
    events.append('FAMILY_STAGE ' + json.dumps(dict(stage='subagent-proven-gone', prompts=[])))


def relay_off_lifecycle(h):
    agent, ids, parents, subagent = h.args.agent, h.ids, h.parents, h.subagent
    parent, owner = ids
    label, raw_input, events = h.label, h.raw_input, h.events
    main_input = '{"command":"echo main prompt","description":"main permission"}'
    api, get, fire, boundary = h.api, h.get, h.fire, h.boundary

    def markers(stage, count, owner_state='waiting'):
        expected = {'count': count, 'owner_ids': [owner] if count else []}
        for args, selected in (([], ids), (['--label', label], [parent])):
            def observe():
                result = api('list', *args)
                events.append(dict(stage=stage, verb='list', args=args, result=result))
                rows = result['spawns']
                assert {r['instance_id'] for r in rows} == set(selected), (stage, args, rows)
                known = True
                for row in rows:
                    assert row['state'] == (owner_state if row['instance_id'] == owner else 'waiting'), (stage, row)
                    if owner_state == 'waiting':
                        assert row['family_state'] == 'waiting', (stage, row)
                    if row['prompt_marker'] is None:
                        known = False
                    else:
                        assert row.get('prompt_marker') == expected, (stage, 'expected relay-off Family marker', expected, row)
                    assert 'outstanding_prompts' not in row and 'family_outstanding_prompts' not in row, row
                return known
            until(stage + ' list ' + repr(args) + ': prompt_marker still null', observe, bool)

    def snapshot(stage, expected, owner_state='waiting'):
        family = [dict(instance_id=owner, **p) for p in expected]
        def observe():
            owner_row = get(owner)
            rows = [get(parent), owner_row]
            many = api('get-many', *ids)
            events.append(dict(stage=stage, verb='get', result=rows))
            events.append(dict(stage=stage, verb='get-many', result=many))
            assert many['not_found'] == [] and [r['instance_id'] for r in many['spawns']] == ids, many
            known = True
            for batch in (rows, many['spawns']):
                for row in batch:
                    own = expected if row['instance_id'] == owner else []
                    assert row['parent_id'] == parents[row['instance_id']], row
                    assert row['relay_mode'] == 'off', row
                    assert row['state'] == (owner_state if row['instance_id'] == owner else 'waiting'), (stage, row)
                    if owner_state == 'waiting':
                        assert row['family_state'] == 'waiting', (stage, row)
                    if row['outstanding_prompts'] is None:
                        known = False
                    else:
                        assert row['outstanding_prompts'] == own, (stage, 'expected relay-off own prompts', own, row)
                    if row['family_outstanding_prompts'] is None:
                        known = False
                    else:
                        assert row.get('family_outstanding_prompts') == family, (stage, 'expected relay-off Family prompts', family, row)
                    assert row['permission_requests'] == row['unproven_requests'] == [], (stage, row)
                    assert 'prompt_marker' not in row, row
            return known
        until(stage + ' get/get-many: relay-off outstanding_prompts or family_outstanding_prompts still null',
              observe, bool)

    def read_new(stage, attribution, raw, before, through, previous):
        def observe():
            row = get(owner)
            events.append(dict(stage=stage, verb='get-new-prompt', result=row))
            own = row.get('outstanding_prompts')
            if 'outstanding_prompts' in row and own is None:
                return None
            assert isinstance(own, list) and len(own) == len(previous) + 1, (stage, 'expected new relay-off prompt', row)
            assert own[:len(previous)] == previous, (stage, previous, own)
            prompt = own[-1]
            assert set(prompt) == {'prompt_id', 'kind', 'subagent_id', 'tool_name', 'tool_input', 'requested_at', 'request'}, prompt
            assert isinstance(prompt['prompt_id'], str) and prompt['prompt_id'], prompt
            assert prompt['prompt_id'] not in [p['prompt_id'] for p in previous], prompt
            assert (prompt['kind'], prompt['subagent_id'], prompt['tool_name'], prompt['tool_input'], prompt['request']) == (
                'open', attribution, 'Bash', raw, None), prompt
            recorded = datetime.fromisoformat(prompt['requested_at'].replace('Z', '+00:00'))
            assert recorded.utcoffset().total_seconds() == 0 and before <= recorded.timestamp() <= through, prompt
            return prompt
        return until(stage + ' get-new-prompt: relay-off outstanding_prompts still null',
                     observe, lambda value: value is not None)

    children = api('list', '--parent', parent)['spawns']
    assert [r['instance_id'] for r in children] == [owner], children
    markers('empty-baseline', 0)
    snapshot('empty-baseline', [])
    events.append(dict(setup_seconds=round(time.monotonic() - h.started, 3)))

    before = int(time.time())
    fire(owner, 'PermissionRequest', agent_id=subagent, tool_name='Bash', tool_input=json.loads(raw_input))
    through = int(time.time())
    admitted = until('off hook completed and state admitted', lambda: get(owner), lambda r: r['state'] == 'check_permission')
    events.append(dict(stage='subagent-admitted', result=admitted))
    boundary(through)
    fire(owner, 'Stop' if agent == 'claude' else 'Interrupt')
    until('main turn ended', lambda: get(owner), lambda r: r['state'] == 'waiting')
    # Pre-B reaches this assertion: its off record is admitted, but its
    # counting source still reports {count: 0, owner_ids: []}.
    markers('main-turn-ended-open', 1)
    opened = read_new('main-turn-ended-open', subagent, raw_input, before, through, [])
    snapshot('main-turn-ended-open', [opened])
    fire(owner, 'SubagentStop', agent_id=subagent, agent_type='Explore', stop_hook_active=False)
    retained = [] if agent == 'claude' else [opened]
    markers('subagent-stop', len(retained))
    snapshot('subagent-stop', retained)
    if agent == 'codex':
        fire(owner, 'Interrupt')
        markers('Codex-main-turn-not-subagent-proof', 1)
        snapshot('Codex-main-turn-not-subagent-proof', retained)

    before_main = int(time.time())
    fire(owner, 'PermissionRequest', tool_name='Bash', tool_input=json.loads(main_input))
    through_main = int(time.time())
    until('main permission admitted', lambda: get(owner), lambda r: r['state'] == 'check_permission')
    main = read_new('main-permission-open', None, main_input, before_main, through_main, retained)
    markers('main-permission-open', len(retained) + 1, 'check_permission')
    snapshot('main-permission-open', retained + [main], 'check_permission')
    boundary(through_main)
    fire(owner, 'Stop' if agent == 'claude' else 'Interrupt')
    until('main permission proven gone', lambda: get(owner), lambda r: r['state'] == 'waiting')
    markers('main-permission-proven-gone', len(retained))
    snapshot('main-permission-proven-gone', retained)

    fire(owner, 'SessionEnd', reason=h.args.end_reason)
    if agent == 'codex':
        row = get(owner)
        assert row['process_liveness'] == 'alive' and row['state'] == 'waiting', row
        markers('Codex-end-report-still-alive', 1)
        snapshot('Codex-end-report-still-alive', retained)
        socket_args, name = h.sessions[owner]
        run('tmux', *socket_args, 'send-keys', '-t', name, 'exit', 'Enter')
        until('Codex actual agent exited', lambda: get(owner), lambda r: r['process_liveness'] == 'exited' and r['state'] == 'ended')
    else:
        until('Claude terminal hook', lambda: get(owner), lambda r: r['state'] == 'ended')
    markers('child-launch-ended', 0, 'ended')
    snapshot('child-launch-ended', [], 'ended')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--agent', choices=('claude', 'codex'), required=True)
    parser.add_argument('--relay-mode', choices=('on', 'off'), required=True)
    parser.add_argument('--scenario', choices=('own', 'family'), required=True)
    parser.add_argument('--session-id', choices=('uuid', 'rollout-stem'), required=True)
    parser.add_argument('--end-reason', choices=('other', 'prompt_input_exit'), required=True)
    args = parser.parse_args()
    if os.environ.get('AGENT_DIRECTOR_TEST_HARNESS') != '1':
        parser.error('run only inside the Docker test harness')
    if (args.relay_mode, args.scenario, args.agent) not in (
            ('on', 'own', 'claude'), ('on', 'own', 'codex'),
            ('on', 'family', 'claude'), ('off', 'family', 'claude'), ('off', 'family', 'codex')):
        parser.error('unsupported prompt lifecycle scenario')
    with Lifecycle(args) as h:
        h.launch()
        if args.relay_mode == 'off':
            relay_off_lifecycle(h)
        elif args.scenario == 'own':
            own_lifecycle(h)
        else:
            family_lifecycle(h)


if __name__ == '__main__':
    main()
