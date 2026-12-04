#!/usr/bin/env bash
# Turn B (typed at the pane, relay on) opens a permission Dialog that falls
# back; then turn A's StopFailure lands. Does it prove B's request gone?
set -euo pipefail
. /opt/driver/busy-send-claude.sh lehrelay
. /opt/driver/late-end-hook/lateend.sh

agent-director spawn --agent claude --cwd "$work" --instance-id "$id" \
    --tmux-session-name "cd-lehq-$tag" --relay-mode on >/dev/null
launched spawn startup
turn "$pid_a" "turn A"
turn "$pid_b" "turn B typed at the pane"
write_config $'[relay]\ntimeout_seconds = 2'
hook PermissionRequest '{"permission_mode":"default","tool_name":"Bash","tool_input":{"command":"touch x","description":"write a file"}}'
[ "$rc" -eq 0 ] && [ ! -s "$work/out" ] || fail "the relay hook exited $rc, stdout [$(cat "$work/out")]"
token="$(/opt/driver/sql.sh -readonly "$db" "SELECT request_token FROM permission_requests WHERE instance_id = '$id' AND decision IS NULL;")"
[[ "$token" =~ ^[0-9a-f-]{36}$ ]] || fail "the relay hook recorded no open request: [$token]"
perm() { agent-director get-permission --request-token "$token" | jq -c '{delivery, decision, pane_answer, proven_gone_at, proven_gone_how}'; }
# b.iyw: make the real request older than the whole-second proof cutoff
# deterministically; keep its eligibility, ownership and relay facts intact.
/opt/driver/sql.sh "$db" "UPDATE permission_requests SET created_at = '2000-01-01 00:00:00' WHERE request_token = '$token' AND instance_id = '$id';"
before="$(perm)"
obs "turn B's Dialog open, before A's late StopFailure: row $(snap), request $before"
[ "$(state)" = check_permission ] || fail "row is [$(state)] with B's request open; want check_permission"
[ "$(/opt/driver/sql.sh -readonly "$db" "SELECT main_turn_end_eligible = 1 AND created_at < CURRENT_TIMESTAMP FROM permission_requests WHERE request_token = '$token';")" = 1 ] \
    || fail 'request is not eligible and older than the end-proof cutoff'

late_stop_failure "$pid_a"
obs "after A's late StopFailure: row $(snap), request $(perm)"
expect "turn B's open request is not proven gone by A's late StopFailure" \
    test "$(agent-director get-permission --request-token "$token" | jq -r '.proven_gone_at')" = null
expect "row stays check_permission while B's Dialog is open" test "$(state)" = check_permission
expect "delivery, decision, pane answer and proof remain unchanged" test "$(perm)" = "$before"
finish relay
