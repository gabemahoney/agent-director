#!/usr/bin/env bash
# b.iyw: shared steps of the late end-hook regression cases. Source it
# after /opt/driver/busy-send-claude.sh. Each case plays Claude Code's part
# through the shipped binary's owned hook path (pane-hook.sh): turn A starts,
# turn B starts by one route, then turn A's end report is applied late.
# A case states the expected behaviour with expect, prints what it observed,
# and fails (bug reproduced) at finish if any expectation was violated.

violations=()
pid_a=11111111-1111-4111-8111-111111111111
pid_b=33333333-3333-4333-8333-333333333333
pid_c=44444444-4444-4444-8444-444444444444

obs() { echo "OBSERVED: $*"; }

# expect DESC CMD...: record a violation (not an exit) when CMD fails.
expect() {
    local desc="$1"
    shift
    if "$@"; then
        echo "OK: $desc"
    else
        echo "VIOLATION: $desc"
        violations+=("$desc")
    fi
}

finish() {
    if [ "${#violations[@]}" -gt 0 ]; then
        local IFS=';'
        echo "BUG REPRODUCED ($1): ${violations[*]}"
        exit 1
    fi
    echo "NOT REPRODUCED ($1): every expectation held"
}

snap() {
    agent-director get --instance-id "$id" | jq -c '{state, state_confirmation: .confirmations.state,
        held: .delivery.held_count, awaiting: .delivery.awaiting_turn_start}'
}

# turn PROMPT_ID TEXT: a main-agent UserPromptSubmit typed at the pane.
turn() { quiet UserPromptSubmit "$(jq -cn --arg p "$1" --arg t "$2" '{prompt_id: $p, prompt: $t}')"; }

# late_stop_failure PROMPT_ID: a main-agent StopFailure of the turn PROMPT_ID,
# shaped as Claude Code 2.1.335's common hook input builds it (prompt_id from
# the shared builder; b.zcv stopfailure-design-audit.md, byte 359284324).
late_stop_failure() {
    quiet StopFailure "$(jq -cn --arg p "$1" '{prompt_id: $p, permission_mode: "default", error: "invalid_request",
        error_details: "late report of an earlier turn", last_assistant_message: "turn A failed"}')"
}

# sighting_id PROMPT_ID: busy-send-claude.sh's sighting, carrying a prompt_id
# as a real 2.1.335 UserPromptSubmit does.
sighting_id() {
    local prefix suffix
    prefix=$'<task-notification>\n<summary>Stop hook feedback</summary>\n</task-notification>\n<system-reminder>\nStop hook blocking error from command "FileChanged": '
    suffix=$'\n</system-reminder>'
    quiet UserPromptSubmit "$(jq -cn --rawfile b "$work/prompt" --arg pre "$prefix" --arg suf "$suffix" --arg p "$1" \
        '{prompt_id: $p, prompt: ($pre + ($b | gsub("</system-reminder>"; "&lt;/system-reminder>") | gsub("</task-notification>"; "<\\/task-notification>")) + $suf)}')"
}

# after_late_end LABEL: the checks every route shares once A's late end
# report has been applied while B runs.
after_late_end() {
    local t=0
    obs "after A's late $1: $(snap)"
    expect "row stays working while the newer turn runs (after late $1)" test "$(state)" = working
    if touched; then t=1; fi
    obs "wake endpoint touched by the late $1: $t"
    expect "late $1 does not signal Held work into turn B" test "$t" = 0
}

# probe_wake NAME: run the owned FileChanged as Claude Code would on a touch;
# it must issue nothing while turn B runs.
probe_wake() {
    hook FileChanged "$changed"
    obs "owned FileChanged during turn B: exit $rc, stderr [$(tr '\n' '|' <"$work/err")]"
    obs "Message $1 result: $(result "$1")"
    expect "owned callback exits 0 while the newer turn runs" test "$rc" -eq 0
    expect "owned callback emits no stdout" test ! -s "$work/out"
    expect "owned callback emits no prompt" test ! -s "$work/err"
    expect "Message remains Held for the running turn" test "$(result "$1")" = '["held",false,"turn_running"]'
    expect "one Held Message and no awaiting turn start" test "$(delivery '.held_count, .awaiting_turn_start')" = '[1,0]'
    no_product_input
}
