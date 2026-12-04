#!/usr/bin/env bash
# Route 2: an explicitly forced delivery starts turn B before turn A's
# StopFailure lands.
set -euo pipefail
. /opt/driver/busy-send-claude.sh lehforce
. /opt/driver/late-end-hook/lateend.sh

agent-director spawn --agent claude --cwd "$work" --instance-id "$id" \
    --tmux-session-name "cd-lehf-$tag" >/dev/null
launched spawn startup
turn "$pid_a" "turn A"
[ "$(state)" = working ] || fail 'turn A did not start'
send f1 "late-end forced-$tag" turn_running

# The force skips the turn_running hold while A's end is still unreported.
rewind
start_call agent-director force-delivery --instance-id "$id"
await_touch "force-delivery"
wakes "$(printf '[agent-director: message 1 of 1]\nlate-end forced-%s' "$tag")"
sighting_id "$pid_b"
[ "$(state)" = working ] || fail "row is [$(state)] after the forced prompt's sighting; want working"
join_call
obs "force result: $(jq -c '.force_result | {outcome, reason}' "$work/call.out")"
[ "$(jq -c '.force_result | [.outcome, .reason]' "$work/call.out")" = '["handed_over","admitted"]' ] \
    || fail 'force did not hand over and admit turn B'

send g1 "late-end held-$tag" turn_running
obs "turn B running, before A's late StopFailure: $(snap)"

rewind
late_stop_failure "$pid_a"
after_late_end StopFailure
probe_wake g1
finish force
