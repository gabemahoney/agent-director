#!/usr/bin/env bash
# b.x5p: captured terminal transcript -> public recovery -> owned wake handover.
set -euo pipefail
. "$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/busy-send-claude.sh" hookless

covered_spawn --cwd "$work" --instance-id "$id" \
    --tmux-session-name "cd-hookless-$tag" >/dev/null
launched spawn startup
prompt_id=22222222-2222-4222-8222-222222222222
quiet UserPromptSubmit "$(jq -cn --arg p "$prompt_id" '{prompt_id:$p,prompt:"b.x5p turn A"}')"
[ "$(state)" = working ] || fail 'turn A did not start'
send held "b.x5p held-$tag" turn_running

# The captured-shape fixture is appended only after the real owned start hook.
# No Stop, StopFailure or idle Notification supplies this turn end.
jq -c --arg sid "$sid" --arg cwd "$work" 'walk(if type == "object" then
    (if has("sessionId") then .sessionId=$sid else . end) |
    (if has("session_id") then .session_id=$sid else . end) |
    (if has("cwd") then .cwd=$cwd else . end) else . end)' \
    /opt/driver/claude-hookless-turn/prompt-too-long.jsonl >"$transcript"
rewind
row="$("$ad_read" get --instance-id "$id")"
echo "b.x5p recovery read: $(jq -c '{state, confirmations, delivery}' <<<"$row")"
[ "$(jq -r '.state' <<<"$row")" = waiting ] \
    || fail "b.x5p: first read stayed $(jq -r '.state' <<<"$row"); want waiting"
jq -e '.confirmations.state.source == "transcript" and .last_turn_errored == null' <<<"$row" >/dev/null \
    || fail 'b.x5p: waiting lacks transcript confirmation or changed last_turn_errored'
touched || fail 'b.x5p: recovery did not signal Held work'
[ "$(result held)" = '["held",false,"turn_running"]' ] || fail 'read itself issued input'

# Repeated reads neither notify again nor take custody from the owned callback.
rewind
"$ad_read" status --instance-id "$id" >/dev/null
"$ad_read" get --instance-id "$id" >/dev/null
! touched || fail 'b.x5p: repeated read signalled twice'
wakes "$(printf '[agent-director: message 1 of 1]\nb.x5p held-%s' "$tag")"
[ "$(result held)" = "$raced" ] || fail "held Result is $(result held); want $raced"
quiet FileChanged "$changed"
"$ad_read" get --instance-id "$id" >/dev/null
quiet FileChanged "$changed"
[ "$(result held)" = "$raced" ] || fail 'b.x5p: repeated callback changed Result'
no_product_input "b.x5p held-$tag"
echo 'b.x5p ok: transcript-confirmed waiting; one wake hint and one owned handover'
