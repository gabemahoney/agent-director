"""b.ar9: passive raw hook capture and a timed sibling returning watchPaths.

Only the sibling hook waits. It never sends input or touches AD's wake file.
The anchor is Claude's completion of the exact synchronous AD command. The
async command's trail event cannot serve as this anchor (TR4).
"""
import json
import pathlib
import sys
import time
from evidence import sync_completion


out = pathlib.Path(sys.argv[1])
raw = sys.stdin.read()
payload = json.loads(raw)
event = payload.get('hook_event_name')
entry = time.time()
record = dict(event=event, entry=entry, payload=payload, raw=raw)
stage = (out / 'stage').read_text().strip()
record['stage'] = stage
if event == 'SessionStart' and stage == 'target' and sys.argv[2] != '-':
    delay = float(sys.argv[2])
    target = json.loads((out / 'target.json').read_text())
    anchor = None
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        anchor = sync_completion(pathlib.Path.home(), target['source'], target['not_before'])
        if anchor is not None:
            break
        time.sleep(.005)
    record['sync_completion'] = anchor
    if anchor is not None:
        time.sleep(max(0, anchor['at'] + delay - time.time()))
        watch = str(out / 'sibling-watch')
        output = {'hookSpecificOutput': {'hookEventName': 'SessionStart', 'watchPaths': [watch]}}
        record['output'] = output
        print(json.dumps(output), flush=True)
record['exit'] = time.time()
# One file per invocation avoids interleaved appends from independent hooks.
destination = out / ('hook-%s-%s.json' % (time.time_ns(), event))
temporary = destination.with_suffix('.tmp')
temporary.write_text(json.dumps(record, indent=2))
temporary.rename(destination)
