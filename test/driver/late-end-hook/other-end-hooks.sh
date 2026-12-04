#!/usr/bin/env bash
# The other Claude end reports, applied late: turn A's Stop after turn B
# starts, then turn B's idle-prompt Notification after turn C starts. This
# shows only agent-director's handling; whether Claude Code can deliver each
# one late is a separate question (Stop is a synchronous hook).
set -euo pipefail
. /opt/driver/busy-send-claude.sh lehother
. /opt/driver/late-end-hook/lateend.sh

agent-director spawn --agent claude --cwd "$work" --instance-id "$id" \
    --tmux-session-name "cd-leho-$tag" >/dev/null
launched spawn startup
turn "$pid_a" "turn A"
turn "$pid_b" "turn B typed at the pane"
rewind
quiet Stop "$(jq -cn --arg p "$pid_a" '{prompt_id: $p, stop_hook_active: false, last_assistant_message: "A done", background_tasks: []}')"
after_late_end Stop

turn "$pid_c" "turn C typed at the pane"
[ "$(state)" = working ] || fail 'turn C did not read working'
rewind
quiet Notification "$(jq -cn --arg p "$pid_b" '{prompt_id: $p, notification_type: "idle_prompt", message: "Claude is waiting for your input"}')"
after_late_end idle-prompt-Notification
finish other-end-hooks
