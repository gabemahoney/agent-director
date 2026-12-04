#!/usr/bin/env bash
# b.iyw: current, uncorrelated and lost-start real ends must retain liveness.
# The testplan invokes each mode after its own DB reset.
set -euo pipefail
mode="$1"
. /opt/driver/busy-send-claude.sh "lehlive-$mode"
. /opt/driver/late-end-hook/lateend.sh

agent-director spawn --agent claude --cwd "$work" --instance-id "$id" \
    --tmux-session-name "cd-lehl-$tag" >/dev/null
launched spawn startup
turn "$pid_a" "turn A"
case "$mode" in
    current|missing-id) turn "$pid_b" "turn B" ;;
    lost-start) : ;; # A's end and B's start were lost; only A is recorded.
    *) fail "unknown liveness mode: $mode" ;;
esac
[ "$(state)" = working ] || fail 'recorded turn did not start'
send held "late-end live-$mode-$tag" turn_running
rewind

case "$mode" in
    current) late_stop_failure "$pid_b" ;;
    missing-id)
        # Documented residual: without prompt_id, even A's late end applies.
        quiet StopFailure '{"permission_mode":"default","error":"invalid_request","last_assistant_message":"A failed"}'
        ;;
    lost-start)
        # UUID inequality alone cannot establish that B is older than A.
        late_stop_failure "$pid_b"
        ;;
esac
obs "$mode real end: $(snap)"
[ "$(state)" = waiting ] || fail "$mode end did not report waiting"
touched || fail "$mode end did not signal Held work"
[ "$(result held)" = '["held",false,"turn_running"]' ] || fail 'end hook itself issued input'
wakes "$(printf '[agent-director: message 1 of 1]\nlate-end live-%s-%s' "$mode" "$tag")"
[ "$(result held)" = "$raced" ] || fail "Held Result is $(result held); want $raced"
quiet FileChanged "$changed"
[ "$(result held)" = "$raced" ] || fail 'repeated callback changed Result'
no_product_input "late-end live-$mode-$tag"
finish "liveness-$mode"
