"""Wait for this case's detached startup-wake jobs to close their stores."""
import json
import math
import os
from pathlib import Path
import select
import sys
import time

store, instance = sys.argv[1:]
deadline = time.monotonic() + 10
for proc in Path('/proc').glob('[0-9]*'):
    try:
        before = (proc / 'cmdline').read_bytes()
        args = before.split(b'\0')
        flag = args.index(b'--claude-startup-wake-job')
        job = json.loads(args[flag + 1])
        if job.get('StorePath') != store or job.get('Wake', {}).get('InstanceID') != instance:
            continue
    except (FileNotFoundError, ProcessLookupError, ValueError, IndexError):
        continue
    try:
        fd = os.pidfd_open(int(proc.name))
    except ProcessLookupError:
        continue
    try:
        # Pin the process before rechecking its identity; PID reuse must not
        # turn a case-local wait into a wait for an unrelated process.
        try:
            if (proc / 'cmdline').read_bytes() != before:
                continue
        except (FileNotFoundError, ProcessLookupError):
            continue
        poller = select.poll()
        poller.register(fd, select.POLLIN)
        if not poller.poll(max(0, math.ceil((deadline - time.monotonic()) * 1000))):
            raise SystemExit(f'startup wake did not exit within 10 s: {instance}')
    finally:
        os.close(fd)
