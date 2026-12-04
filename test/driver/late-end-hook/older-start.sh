#!/usr/bin/env bash
# b.iyw: retaining only the most recent predecessor misses A after A, B, C.
set -euo pipefail
. /opt/driver/busy-send-claude.sh leholder
. /opt/driver/late-end-hook/lateend.sh

agent-director spawn --agent claude --cwd "$work" --instance-id "$id" \
    --tmux-session-name "cd-lehm-$tag" >/dev/null
launched spawn startup
turn "$pid_a" "turn A"
turn "$pid_b" "turn B"
turn "$pid_c" "turn C"
[ "$(state)" = working ] || fail 'turn C did not start'
send held "late-end older-$tag" turn_running

rewind
late_stop_failure "$pid_a"
after_late_end two-starts-old-StopFailure
probe_wake held
finish older-start
