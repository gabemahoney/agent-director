#!/usr/bin/env bash
# Route 1: a person types turn B at the pane before turn A's StopFailure lands.
set -euo pipefail
. /opt/driver/busy-send-claude.sh lehpane
. /opt/driver/late-end-hook/lateend.sh

agent-director spawn --agent claude --cwd "$work" --instance-id "$id" \
    --tmux-session-name "cd-lehp-$tag" >/dev/null
launched spawn startup
turn "$pid_a" "turn A"
[ "$(state)" = working ] || fail 'turn A did not start'
send held "late-end held-$tag" turn_running

turn "$pid_b" "turn B typed at the pane"
obs "turn B running, before A's late StopFailure: $(snap)"
[ "$(state)" = working ] || fail 'turn B did not read working'

rewind
late_stop_failure "$pid_a"
after_late_end StopFailure
probe_wake held
finish pane
