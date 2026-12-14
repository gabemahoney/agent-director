# Read by stand-in-claude/claude's interactive bash in place of ~/.bashrc.
# Claude Code exits on SIGTERM, which keyless pause sends (SR-6.4); an
# interactive bash would ignore it.
trap 'exit 143' TERM

# A caller-requested /exit runs in the pane shell itself. Only this command
# reports SessionEnd; SIGTERM keeps the keyless-pause behavior above. There
# is deliberately no PROMPT_COMMAND (it would erase pane-hook's PIPESTATUS).
function /exit() {
    local payload status
    payload="$(mktemp /tmp/stand-in-claude-exit.XXXXXX)"
    /opt/driver/sql.sh -readonly -json "$HOME/.config/agent-director/state.db" \
        "SELECT cwd, session_id, jsonl_path AS transcript_path FROM spawns
         WHERE instance_id = '${AGENT_DIRECTOR_INSTANCE_ID//\'/\'\'}';" \
        | jq '.[0] + {hook_event_name: "SessionEnd", reason: "prompt_input_exit"}' >"$payload"
    # The hook is a direct child with Claude's stderr pipe, just as hooks
    # typed by pane-hook.sh are; no helper process impersonates the pane.
    agent-director hook <"$payload" 2>&1 >/dev/null | cat >/dev/null
    status=${PIPESTATUS[0]}
    printf '%s|%s\n' "$$" "$status" >>"$PWD/.stand-in-claude-exits"
    rm -f "$payload"
    exit "$status"
}

# b.sk9: agent-director sends Claude's typed Enter as CSI-u (ESC [ 1 3 u),
# which Claude Code submits; readline has no default binding for it.
bind '"\e[13u": accept-line'

# Optional physical receipt for the mixed delivery case's authorized Escape.
# It records the key only, without claiming that a permission Dialog is gone.
if [[ -n "${AD_CLAUDE_KEY_RECEIPT:-}" ]]; then
    __stand_in_claude_escape() {
        printf '\033' >>"$AD_CLAUDE_KEY_RECEIPT"
        : >"$AD_CLAUDE_KEY_RECEIPT.done"
    }
    bind 'set keyseq-timeout 50'
    bind -x '"\e":__stand_in_claude_escape'
fi
