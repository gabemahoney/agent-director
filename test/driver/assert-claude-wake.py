"""b.uc7: assert a covered Launch's private wake and static watch before SessionStart.

Print the wake path derived from store_id/launch_token. Normally read --settings
from the recorded pane's start command; the early-hook stand-in supplies the
same JSON from its argv before the pane identity has been written.
"""
import argparse
import json
import os
from pathlib import Path
import re
import shlex
import stat
import subprocess


def output(argv):
    return subprocess.check_output(argv, text=True, timeout=10)


parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('instance_id')
parser.add_argument('--settings')
args = parser.parse_args()
assert re.fullmatch(r'[A-Za-z0-9._-]+', args.instance_id), 'unsafe instance id'
root = Path(os.environ['HOME']) / '.config/agent-director'
rows = json.loads(output([
    '/opt/driver/sql.sh', '-readonly', '-json',
    # Dot-command double quotes preserve the SQL literal's single quotes,
    # so numeric-looking instance ids also bind as text.
    '-cmd', f".parameter set @id \"'{args.instance_id}'\"",
    str(root / 'state.db'),
    "SELECT l.store_id,l.launch_token,l.wake_path,s.tmux_socket,s.pane_id "
    "FROM busy_send_launches l JOIN spawns s ON s.instance_id=l.instance_id "
    "WHERE l.instance_id=@id AND l.phase IN ('current','candidate') "
    "ORDER BY l.phase='candidate' DESC LIMIT 1;",
]))
assert len(rows) == 1, rows
row = rows[0]
assert re.fullmatch(r'[0-9a-f]{16}', row['store_id']), row
assert re.fullmatch(r'[A-Za-z0-9._-]+', row['launch_token']), row
wake = root / 'launch' / row['store_id'] / row['launch_token'] / 'busy-send-wake'
assert wake.is_absolute() and str(wake) == row['wake_path'], row
info = wake.lstat()
assert stat.S_ISREG(info.st_mode) and stat.S_IMODE(info.st_mode) == 0o600, info
assert info.st_uid == os.getuid() and info.st_size == 0, info

settings = args.settings
if settings is None:
    tmux = ['tmux']
    if row['tmux_socket']:
        tmux += ['-S', row['tmux_socket']]
    command = output(tmux + ['display-message', '-p', '-t', row['pane_id'], '#{pane_start_command}'])
    words = shlex.split(command)
    settings_args = [words[i + 1] for i, word in enumerate(words) if word == '--settings']
    assert len(settings_args) == 1, command
    settings = settings_args[0]
entries = json.loads(settings)['hooks']['FileChanged']
watch_only = [entry for entry in entries if entry.get('hooks') == []]
assert watch_only == [{'matcher': str(wake), 'hooks': []}], entries
print(wake)
