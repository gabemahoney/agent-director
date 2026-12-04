#!/usr/bin/env bash
# Route 3 (b.x5p): a read recovers turn A's hookless terminal error, its one
# wake delivers the Held Message as turn B, then A's StopFailure lands.
# The captured 2.1.335 prompt_too_long shape stands in for
# autocompact_thrashing: both take the same qualified recovery and wake path.
set -euo pipefail
. /opt/driver/busy-send-claude.sh lehrec
. /opt/driver/late-end-hook/lateend.sh

agent-director spawn --agent claude --cwd "$work" --instance-id "$id" \
    --tmux-session-name "cd-lehr-$tag" >/dev/null
launched spawn startup
fixture_a=22222222-2222-4222-8222-222222222222   # the fixture's own prompt id
turn "$fixture_a" "turn A"
[ "$(state)" = working ] || fail 'turn A did not start'
send held "late-end held-$tag" turn_running

jq -c --arg sid "$sid" --arg cwd "$work" 'walk(if type == "object" then
    (if has("sessionId") then .sessionId=$sid else . end) |
    (if has("session_id") then .session_id=$sid else . end) |
    (if has("cwd") then .cwd=$cwd else . end) else . end)' \
    /opt/driver/claude-hookless-turn/prompt-too-long.jsonl >"$transcript"
rewind
obs "recovery read: $(snap)"
[ "$(state)" = waiting ] || fail 'recovery did not move turn A to waiting'
touched || fail 'recovery did not signal Held work'
wakes "$(printf '[agent-director: message 1 of 1]\nlate-end held-%s' "$tag")"
sighting_id "$pid_b"
[ "$(state)" = working ] || fail "row is [$(state)] after the woken prompt's sighting; want working"
obs "read during turn B (control: A's transcript leaf does not re-recover): $(snap)"
[ "$(state)" = working ] || fail 'a read during turn B recovered A again'

send g1 "late-end second-$tag" turn_running
obs "turn B running, before A's late StopFailure: $(snap)"

rewind
late_stop_failure "$fixture_a"
after_late_end StopFailure
probe_wake g1
finish recovery
