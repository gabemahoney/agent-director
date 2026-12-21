#!/usr/bin/env bash
# busy-send-claude.sh — the shared steps of the busy-send-claude-wait-turn
# cases (tickets/testplans/b.75s/t1.75s.cw; Idea b.kii, Epics t1.xis.oo,
# t1.xis.p8 and t1.xis.wm). A case's bash block sources it right after
# `set -euo pipefail`:
#
#   . /opt/driver/busy-send-claude.sh <name>
#
# It sets db; tag and id (<name>-<uuid>); sid and transcript, the main
# agent's session id and the transcript its hooks name ($work/$sid.jsonl);
# caller, the case's Caller UUID; work, a private directory; and an EXIT trap
# that ends the row's tmux session and removes work. It puts the stand-in
# Claude (stand-in-claude/claude) and the tmux call recorder
# (delay-create-tmux/tmux, with TMUX_CALL_LOG=$work/tmux-calls and
# DELAY_CREATE_SECONDS=0) first on PATH, so every launch runs the stand-in and
# every tmux call is logged with its caller's command name (no_product_input).
#
# The case plays Claude Code's part. It types each hook into the row's pane
# with pane-hook.sh, so the hook is the pane process's direct child with a
# pipe, as Claude Code gives it, for the stream its owned output goes to:
# stdout for PostToolBatch (--stdout-pipe), whose steer is additionalContext
# there, and stderr for every other event (--stderr-pipe). It runs the owned
# FileChanged hook itself where Claude Code would once the watched wake
# endpoint changed, and PostToolBatch where a parent or child tool batch would
# end. That makes no claim about Claude Code's own intake, watcher, wrapping or
# hook timing, which live qualification on the AD test VM covers.
#
# A force call (force-delivery, or send-keys with --force) is finite but
# returns only once its force is decided or its 12 s active phase is over, so
# a case runs it in the background with start_call while it plays the agent's
# hooks, waits for the call's wake notification with await_touch, and joins it
# with join_call. start_call bounds the call with the fixture's own watchdog
# (coreutils timeout, call_bound seconds, far past the product's 15 s), so a
# stalled call fails the case instead of hanging it, whichever join meets it.
# The EXIT trap joins a call still running before it ends the session, and
# shows the call's output when the case failed.
#
# Existing launched/no_product_input calls keep their covered, whole-case
# contracts. launched_typed checks an uncovered startup. input_baseline,
# product_calls and no_product_input_since scope evidence to a mixed case's
# phase; await_file observes completed agent output, not terminal echo.
# cleanup_ids and cleanup_templates may be extended by a multi-row case.

unset ANTHROPIC_API_KEY CLAUDE_CODE_OAUTH_TOKEN

db="$HOME/.config/agent-director/state.db"
ad_read="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ad-read.sh"
uuid="$(cat /proc/sys/kernel/random/uuid)"
tag="${uuid:0:8}"
id="$1-$uuid"
cleanup_ids=("$id")
cleanup_templates=()
sid="$(cat /proc/sys/kernel/random/uuid)"
caller="$(cat /proc/sys/kernel/random/uuid)"
work="$(mktemp -d /tmp/bsc-XXXXXX)"
work="$(cd -P "$work" && pwd)"
transcript="$work/$sid.jsonl"
printf '{}\n' >"$transcript"
export TMUX_CALL_LOG="$work/tmux-calls" DELAY_CREATE_SECONDS=0
export PATH="/opt/driver/stand-in-claude:/opt/driver/delay-create-tmux:$PATH"
old=1000000000
wake=""
changed=""
rc=0
call_pid=""
# call_bound: start_call's watchdog in seconds, four times the product's own
# 15 s force-call allowance; it never shortens the product's deadlines.
call_bound=60
stop='{"stop_hook_active":false,"last_assistant_message":"done"}'
raced='["sent_unconfirmed",true,"wait_turn_raced"]'
steered='["sent_unconfirmed",true,"handed_over_not_proven"]'

fail() { echo "FAIL: $*"; exit 1; }

# Covered Claude launches only: later arguments retain caller overrides. Keep
# typed, inherited and missing-setting cases on the literal CLI, not these
# helpers. A call's delivery is not saved, so every covered resume states it.
covered_spawn() { agent-director spawn --agent claude --delivery busy_send "$@"; }
covered_resume() { agent-director resume --delivery busy_send "$@"; }

config_toml="$HOME/.config/agent-director/config.toml"
wrote_config=""

# write_config TOML: the case's ~/.config/agent-director/config.toml, which
# the EXIT trap removes.
write_config() {
    mkdir -p "$(dirname "$config_toml")"
    printf '%s\n' "$1" >"$config_toml"
    wrote_config=1
}

bsc_cleanup() {
    local status=$? row sock pane s f joined=0
    # A force call still running ends by its own recorded deadline, or at the
    # latest by start_call's watchdog: join (reap) it before anything is torn
    # down; a watchdog end fails the case. Its output is failure evidence.
    if [ -n "$call_pid" ]; then
        wait "$call_pid" 2>/dev/null || joined=$?
        call_pid=""
        if call_timed_out "$joined"; then
            echo "FAIL: the force call was still running at its ${call_bound} s watchdog"
            [ "$status" -ne 0 ] || status=1
        fi
    fi
    if [ "$status" -ne 0 ] && [ -e "$work/call.out" ]; then
        for f in "$work/call.out" "$work/call.err"; do
            [ ! -s "$f" ] || echo "evidence ${f##*/}: $(cat "$f")"
        done
        echo "evidence delivery: $("$ad_read" get --instance-id "$id" 2>/dev/null | jq -c '.delivery' 2>/dev/null || true)"
    fi
    [ -z "$wrote_config" ] || rm -f "$config_toml"
    for id in "${cleanup_ids[@]}"; do
        row="$(/opt/driver/sql.sh -readonly "$db" \
            "SELECT IFNULL(tmux_socket,'') || '|' || IFNULL(pane_id,'') FROM spawns WHERE instance_id = '$id';" 2>/dev/null || true)"
        sock="${row%%|*}"
        pane="${row#*|}"
        if [ -n "$pane" ]; then
            s="$(tmux ${sock:+-S "$sock"} display-message -p -t "$pane" '#{session_id}' 2>/dev/null || true)"
            [ -z "$s" ] || tmux ${sock:+-S "$sock"} kill-session -t "$s" 2>/dev/null || true
        fi
    done
    for f in "${cleanup_templates[@]}"; do rm -f "$f"; done
    rm -rf "$work"
    exit "$status"
}
trap bsc_cleanup EXIT

# payload EVENT [EXTRA_JSON]: a Claude hook payload of the main agent's session.
payload() {
    local extra='{}'
    [ $# -lt 2 ] || extra="$2"
    jq -cn --arg e "$1" --arg sid "$sid" --arg tp "$transcript" --arg cwd "$work" --argjson x "$extra" \
        '{hook_event_name: $e, session_id: $sid, transcript_path: $tp, cwd: $cwd} + $x'
}

# hook EVENT [EXTRA_JSON]: type the hook into the row's pane (its parent is the
# pane process) with a pipe for its stdout (PostToolBatch) or stderr (any
# other event); its stdout lands in $work/out, its stderr in $work/err and its
# exit status in rc.
hook() {
    local body pane_pid stream=--stderr-pipe
    [ "$1" != PostToolBatch ] || stream=--stdout-pipe
    body="$(payload "$@")"
    set +e
    /opt/driver/pane-hook.sh "$stream" "$id" "$body" >"$work/out" 2>"$work/err"
    rc=$?
    set -e
    if [ "$rc" -eq 124 ]; then
        # No exit status in time: show what still runs under the pane's shell.
        pane_pid="$(/opt/driver/sql.sh -readonly "$db" "SELECT IFNULL(pane_pid, '') FROM spawns WHERE instance_id = '$id';")"
        [ -z "$pane_pid" ] || ps -o pid=,stat=,etime=,args= --ppid "$pane_pid" >>"$work/err" 2>&1 || true
    fi
}

# quiet EVENT [EXTRA_JSON]: the typed hook exits 0 and writes nothing.
quiet() {
    hook "$@"
    [ "$rc" -eq 0 ] && [ ! -s "$work/out" ] && [ ! -s "$work/err" ] \
        || fail "$1 exited $rc, stdout [$(cat "$work/out")], stderr [$(cat "$work/err")]; want 0 and nothing"
}

# wakes WANT: the typed FileChanged for the wake endpoint exits 2 with nothing
# on stdout and exactly WANT on stderr, which it keeps in $work/prompt.
wakes() {
    hook FileChanged "$changed"
    [ "$rc" -eq 2 ] && [ ! -s "$work/out" ] || fail "FileChanged exited $rc, stdout [$(cat "$work/out")]; want 2 and nothing"
    printf '%s' "$1" | cmp -s - "$work/err" || fail "FileChanged wrote [$(cat -A "$work/err")]; want [$1]"
    cp "$work/err" "$work/prompt"
}

# steers WANT: the typed parent PostToolBatch (no agent_id) exits 0 with
# nothing on stderr and one line on stdout, ended by its newline: exactly one
# JSON object, {"hookSpecificOutput": {"hookEventName": "PostToolBatch",
# "additionalContext": WANT}}, with no other key.
steers() {
    hook PostToolBatch
    [ "$rc" -eq 0 ] && [ ! -s "$work/err" ] || fail "PostToolBatch exited $rc, stderr [$(cat "$work/err")]; want 0 and nothing"
    [ "$(wc -l <"$work/out")" -eq 1 ] && [ -z "$(tail -c 1 "$work/out")" ] \
        && jq -e -s --arg c "$1" '. == [{hookSpecificOutput: {hookEventName: "PostToolBatch", additionalContext: $c}}]' "$work/out" >/dev/null \
        || fail "PostToolBatch wrote [$(cat -A "$work/out")]; want one line, one PostToolBatch additionalContext of [$1]"
}

# sighting: type the UserPromptSubmit whose prompt is $work/prompt as Claude
# Code shows a FileChanged hook's exit-2 text: in its measured wrapping, with
# its two reserved closing tags escaped (claudeWakeWrapping in
# internal/store/busy_send_capabilities.go).
sighting() {
    local prefix suffix
    prefix=$'<task-notification>\n<summary>Stop hook feedback</summary>\n</task-notification>\n<system-reminder>\nStop hook blocking error from command "FileChanged": '
    suffix=$'\n</system-reminder>'
    quiet UserPromptSubmit "$(jq -cn --rawfile b "$work/prompt" --arg pre "$prefix" --arg suf "$suffix" \
        '{prompt: ($pre + ($b | gsub("</system-reminder>"; "&lt;/system-reminder>") | gsub("</task-notification>"; "<\\/task-notification>")) + $suf)}')"
}

# send NAME TEXT WAIT [MODE]: a confirmed send of TEXT as Message NAME (the
# case's Caller UUID), in send mode MODE when given (the Agent Default
# otherwise); it returns Held, waiting WAIT, with that pair.
send() {
    local out
    out="$(agent-director send-keys --instance-id "$id" --text "$2" --confirmed-delivery \
        --caller-uuid "$caller" --delivery-request-id "$1" ${4:+--send-mode "$4"})" || fail "send-keys $1 exited non-zero"
    [ "$(jq -c '[.class, .final, .wait.reason, .request_id]' <<<"$out")" = "[\"held\",false,\"$3\",\"$1\"]" ] \
        || fail "send $1 returned [$out]; want Held $3"
}

# result NAME: Message NAME's class, finality and reason (get-delivery).
result() {
    "$ad_read" get-delivery --caller-uuid "$caller" --delivery-request-id "$1" | jq -c '.result | [.class, .final, .reason]'
}

# b.syg: compaction_held NAME checks a single Message through both public
# readers: compaction is a wait, with no issue or invented turn start.
compaction_held() {
    local out
    out="$("$ad_read" get-delivery --caller-uuid "$caller" --delivery-request-id "$1")" \
        || fail "get-delivery $1 exited non-zero"
    jq -e '.lookup == "found" and
        ([.result | .class, .final, .reason, .wait.reason] == ["held", false, "compaction", "compaction"])' \
        <<<"$out" >/dev/null || fail "b.syg: $1 is [$out]; want Held with wait compaction"
    out="$("$ad_read" get --instance-id "$id")" || fail "get exited non-zero"
    jq -e '.state == "waiting" and
        ([.delivery | .held_count, .handover_count, .awaiting_turn_start, .first_wait.reason] == [1, 0, 0, "compaction"])' \
        <<<"$out" >/dev/null || fail "b.syg: row is [$out]; want waiting, one Held compaction, no hand-over or pending turn"
}

# unconfirmed: each unconfirmed Message's Result class, finality and reason,
# in accepted order, one line each (an unconfirmed Message has no Lookup).
unconfirmed() {
    /opt/driver/sql.sh -readonly -separator '|' "$db" "SELECT result_class, result_final, IFNULL(result_reason, '')
        FROM busy_send_messages WHERE instance_id = '$id' AND confirmed = 0 ORDER BY accepted_seq;"
}
state() { "$ad_read" get --instance-id "$id" | jq -r '.state'; }
delivery() { "$ad_read" get --instance-id "$id" | jq -c "[.delivery | $1]"; }
rewind() { touch -m -d "@$old" "$wake"; }
touched() { [ "$(stat -c %Y "$wake")" != "$old" ]; }

# await_touch WHO: wait until something touched the wake endpoint since rewind
# (touched), as Claude Code's watcher would see it: on the endpoint's own
# change events (node's fs.watch, an inotify watch), armed before the first
# look so a touch already made counts, never on a timer or poll; at most 10 s.
# WHO names the expected toucher in the failure.
await_touch() {
    node -e '
        const fs = require("fs");
        const [path, old] = process.argv.slice(1);
        const touched = () => Math.floor(fs.statSync(path).mtimeMs / 1000) !== Number(old);
        fs.watch(path, () => { if (touched()) process.exit(0); });
        if (touched()) process.exit(0);
        setTimeout(() => process.exit(1), 10000);
    ' "$wake" "$old" || fail "$1 did not touch the wake endpoint within 10 s"
}

# start_call CMD...: run one finite force call, force-delivery or send-keys
# with --force, in the background, its stdout in $work/call.out and stderr in
# $work/call.err, under the fixture's watchdog: coreutils timeout sends TERM at
# call_bound seconds and KILL 5 s later, and is the job that a join reaps,
# after it has reaped the call. One runs at a time; join_call joins it, or the
# EXIT trap does.
start_call() {
    [ -z "$call_pid" ] || fail "a force call is already running"
    timeout --kill-after=5s "${call_bound}s" "$@" >"$work/call.out" 2>"$work/call.err" &
    call_pid=$!
}

# call_timed_out STATUS: a joined call's status is the watchdog's end, 124
# after its TERM or 137 after its KILL (or any other SIGKILL).
call_timed_out() { [ "$1" -eq 124 ] || [ "$1" -eq 137 ]; }

# join_call: wait for the running force call, which returns by its recorded
# deadline (about 15 s); it must exit 0 with a force_result in $work/call.out.
# A watchdog end is a failure.
join_call() {
    local status=0
    wait "$call_pid" || status=$?
    call_pid=""
    if call_timed_out "$status"; then
        fail "the force call was still running at its ${call_bound} s watchdog (status $status): [$(cat "$work/call.err")]"
    fi
    [ "$status" -eq 0 ] || fail "the force call exited $status: [$(cat "$work/call.err")]"
    jq -e '.force_result | type == "object"' "$work/call.out" >/dev/null \
        || fail "the force call returned [$(cat "$work/call.out")]; want a force_result"
}

# launched KIND SOURCE: the newest Launch spawn, reuse or resume recorded,
# from this binary's covered set (no coverage is seeded), is a covered Launch
# of KIND with route A and an endpoint prepared before agent creation. Its
# SessionStart (source SOURCE) publishes the Launch without output, and the
# row then waits. It sets wake and changed.
launched() {
    local facts want
    facts="$(/opt/driver/sql.sh -readonly -separator '|' "$db" \
        "SELECT busy_send, kind, IFNULL(route_kind, ''), IFNULL(wake_path, '') FROM busy_send_launches
         WHERE instance_id = '$id' AND phase IN ('current', 'candidate') ORDER BY phase = 'candidate' DESC LIMIT 1;")"
    wake="${facts##*|}"
    [ "${facts%|*}" = "covered|$1|claude_hooks" ] && [ -n "$wake" ] && [ -f "$wake" ] \
        || fail "the newest Launch records [$facts]; want a covered $1 Launch with a prepared wake endpoint"
    # b.uc7: before SessionStart, require the private file and exactly one
    # watch-only settings entry, deriving its path from the Launch identity.
    [ "$(python3 /opt/driver/assert-claude-wake.py "$id")" = "$wake" ] \
        || fail "the prepared wake/settings do not match the newest Launch"
    changed="$(jq -cn --arg p "$wake" '{file_path: $p, event: "change"}')"
    hook SessionStart "$(jq -cn --arg s "$2" '{source: $s, model: "claude-stand-in"}')"
    want=""
    [ "$rc" -eq 0 ] && [ ! -s "$work/out" ] && [ ! -s "$work/err" ] \
        || fail "SessionStart exited $rc, stdout [$(cat "$work/out")], stderr [$(cat "$work/err")]; want 0 and [$want]"
    [ "$(stat -c '%F %a %U' "$wake")" = "regular empty file 600 $(whoami)" ] || fail "wake endpoint is [$(stat -c '%F %a %U' "$wake")]"
    facts="$(/opt/driver/sql.sh -readonly "$db" \
        "SELECT s.busy_send || '|' || l.phase FROM spawns s JOIN busy_send_launches l ON l.instance_id = s.instance_id
         WHERE s.instance_id = '$id' AND l.wake_path = '$wake';")"
    [ "$facts" = "covered|current" ] || fail "after SessionStart the row|Launch read [$facts]; want covered|current"
    [ "$(state)" = waiting ] || fail "row is [$(state)] after SessionStart; want waiting"
}

# no_product_input TEXT...: agent-director typed nothing. No tmux call of its
# own (comm agent-director in the call log, which shows it made some) sent
# keys or pasted a buffer into a pane, its input journal holds no attempt, and
# no TEXT reached the pane it last read. Only pane-hook.sh's hook lines and the
# case's own direct tmux recovery typed anything.
no_product_input() {
    local calls typed pane text
    calls="$(awk -F'\t' '$1 == "agent-director" { print $2 }' "$TMUX_CALL_LOG")"
    grep -q 'new-session' <<<"$calls" || fail "the tmux call log holds no create by agent-director: [$calls]"
    typed="$(grep -E '(^| )(send-keys|send|paste-buffer|pasteb|load-buffer|loadb|set-buffer|setb) ' <<<"$calls" || true)"
    [ -z "$typed" ] || fail "agent-director sent input to a pane: $typed"
    [ "$(/opt/driver/sql.sh -readonly "$db" 'SELECT COUNT(*) FROM input_attempts;')" = 0 ] || fail "the store records an input attempt"
    [ $# -eq 0 ] && return
    pane="$(agent-director read-pane --instance-id "$id" --n-lines 200 | jq -r '.pane')"
    for text in "$@"; do
        [[ "$pane" != *"$text"* ]] || fail "[$text] reached the pane: $pane"
    done
}

# launched_typed KIND SOURCE: same public startup/identity path as launched,
# but no route or wake and no hook output. Coverage is never seeded.
launched_typed() {
    local facts
    facts="$(/opt/driver/sql.sh -readonly -separator '|' "$db" \
        "SELECT busy_send, kind, IFNULL(route_kind, ''), IFNULL(wake_path, '') FROM busy_send_launches
         WHERE instance_id = '$id' AND phase IN ('current', 'candidate') ORDER BY phase = 'candidate' DESC LIMIT 1;")"
    [ "$facts" = "not_covered|$1||" ] || fail "typed Launch reads [$facts]; want not_covered|$1||"
    quiet SessionStart "$(jq -cn --arg s "$2" '{source: $s, model: "claude-stand-in"}')"
    [ "$(state)" = waiting ] || fail "typed row did not report waiting"
}

# input_baseline: start a phase in the append-only recorder/native journal.
input_baseline() {
    input_line=$(wc -l <"$TMUX_CALL_LOG")
    input_journal="$(/opt/driver/sql.sh -readonly "$db" 'SELECT * FROM input_attempts ORDER BY rowid;')"
}
product_calls() {
    awk -F'\t' -v n="$input_line" 'NR > n && $1 == "agent-director" { print $2 }' "$TMUX_CALL_LOG"
}
# no_product_input_since: require real product observations in this phase,
# no product Write, and an unchanged journal (earlier typed phases allowed).
no_product_input_since() {
    local calls
    calls="$(product_calls)"
    [ -n "$calls" ] || fail "no product tmux calls in the phase"
    ! grep -Eq '(^| )(send-keys|send|paste-buffer|pasteb|load-buffer|loadb|set-buffer|setb) ' <<<"$calls" \
        || fail "product typed in a covered/refused phase: $calls"
    [ "$(/opt/driver/sql.sh -readonly "$db" 'SELECT * FROM input_attempts ORDER BY rowid;')" = "$input_journal" ] \
        || fail "the phase changed the input journal"
}

# await_file PATH: causal completion receipt, with a bounded event wait.
await_file() {
    node -e '
        const fs = require("fs"), path = require("path"), p = process.argv[1];
        fs.watch(path.dirname(p), () => { if (fs.existsSync(p)) process.exit(0); });
        if (fs.existsSync(p)) process.exit(0);
        setTimeout(() => process.exit(1), 10000);
    ' "$1" || fail "no completed output receipt at $1 within 10 s"
}
