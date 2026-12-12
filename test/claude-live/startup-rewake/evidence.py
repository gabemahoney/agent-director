"""b.ar9 passive completion evidence shared by the runner and sibling hook.

The image installs an unstamped AD at this exact command path. Claude's pinned
debug completion includes args, distinguishing sync from --claude-startup-rewake.
Missing/changed debug syntax never falls back to the ambiguous AD trail event.
"""
import datetime
import re

SYNC_COMMAND = '/usr/local/bin/agent-director hook'
FINISHED = re.compile(
    r'^(\S+) \[DEBUG\] Hooks: SessionStart:(startup|resume) \[(.+)\] '
    r'finished with status (-?\d+) \((\d+)ms\)$')


def stamp(value):
    return datetime.datetime.fromisoformat(value.replace('Z', '+00:00')).timestamp()


def completions(home, source, not_before, command):
    found = []
    for path in sorted((home / '.claude/debug').glob('*.txt')):
        for line in path.read_text(errors='replace').splitlines():
            match = FINISHED.fullmatch(line)
            if not match:
                continue
            at, actual_source, actual_command, status, duration = match.groups()
            if actual_source == source and actual_command == command and stamp(at) >= not_before:
                found.append(dict(at=stamp(at), source=source, command=command, status=int(status),
                                  duration_ms=int(duration), debug_file=path.name, raw=line))
    return found


def sync_completion(home, source, not_before):
    found = completions(home, source, not_before, SYNC_COMMAND)
    if len(found) > 1:
        raise RuntimeError('ambiguous synchronous SessionStart completion: ' + str(found))
    if found and found[0]['status'] != 0:
        raise RuntimeError('synchronous SessionStart failed: ' + str(found[0]))
    return found[0] if found else None
