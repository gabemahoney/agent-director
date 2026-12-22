#!/usr/bin/env bash
# resume-from.sh — the shared launch, hook, lifecycle and snapshot helpers of
# the Resume From Docker cases (tickets/testplans/b.75s/t1.75s.ue). A case's
# bash block sets its own private case_dir, target and source, sources this
# file with the name its failures carry, then installs the trap itself:
#
#   . /opt/driver/resume-from.sh resume-from-1
#   trap cleanup EXIT
#
# It unsets the agent credential and account variables, sets db, trail,
# standin (the stand-in Claude first on PATH) and ad_read (the sibling
# ad-read.sh), and sources the sibling kill-retry.sh, so it also sources
# from a checkout. Each case keeps its own IDs, setup and assertions, and
# calls only the helpers it needs. A reusable test fixture
# (docs/architecture-test-harness.md): new Resume From cases source and
# extend it rather than copy its helpers.

unset ANTHROPIC_API_KEY CLAUDE_CODE_OAUTH_TOKEN OPENAI_API_KEY CODEX_API_KEY
unset AGENT_DIRECTOR_INSTANCE_ID CLAUDE_CONFIG_DIR CODEX_HOME

rf_case="$1"
db="$HOME/.config/agent-director/state.db"
trail="$HOME/.config/agent-director/ad-trail.jsonl"
standin="/opt/driver/stand-in-claude:$PATH"
ad_read="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ad-read.sh"
. "$(dirname "$ad_read")/kill-retry.sh"

fail() { printf 'FAIL: %s: %s\n' "$rf_case" "$*" >&2; exit 1; }

# ad VERB ARGS...: agent-director with the stand-in Claude first on PATH. The
# six reads go through ad-read.sh (docs/architecture-test-harness.md "CLI
# reads in Docker cases"), so a documented ErrStoreBusy is retried.
ad() {
    local program=agent-director
    case "${1:-}" in get|status|get-many|list|get-delivery|get-force) program="$ad_read" ;; esac
    PATH="$standin" "$program" "$@"
}

# field ID COLUMN: one spawns column of row ID, empty for NULL.
field() { /opt/driver/sql.sh -readonly "$db" "SELECT IFNULL($2,'') FROM spawns WHERE instance_id='$1';"; }

# wait_gone PID...: every nonempty PID exits within 10 s.
wait_gone() {
    local end=$((SECONDS + 10)) p left
    while :; do
        left=""
        for p in "$@"; do [[ -z "$p" || ! -e "/proc/$p" ]] || left+=" $p"; done
        [[ -n "$left" ]] || return 0
        [[ "$SECONDS" -lt "$end" ]] || fail "requested exit incomplete:$left"
        sleep 0.1
    done
}

# cleanup: the case's EXIT trap. It stops target's and source's launches,
# waits for their panes (and a tmux server only they used) to exit, then
# removes case_dir.
cleanup() {
    local id sock pane server count processes=()
    for id in "$target" "$source"; do
        pane="$(field "$id" pane_pid 2>/dev/null)"; server="$(field "$id" tmux_server_pid 2>/dev/null)"
        sock="$(field "$id" tmux_socket 2>/dev/null)"
        [[ -n "$pane" ]] && processes+=("$pane")
        if [[ -n "$sock" ]]; then
            count="$(/usr/bin/tmux -S "$sock" list-sessions 2>/dev/null | wc -l)" || count=0
            [[ "$count" -gt 1 || -z "$server" ]] || processes+=("$server")
            # kill handles live rows; direct session cleanup also handles ended rows.
            kill_with_retry --instance-id "$id" >/dev/null 2>&1 || true
            /usr/bin/tmux -S "$sock" kill-session -t "=cd-$id" 2>/dev/null || true
        fi
    done
    wait_gone "${processes[@]}"
    rm -rf "$case_dir"
}

# transcript SESSION: the case-owned transcript path of SESSION.
transcript() { printf '%s/%s.jsonl' "$case_dir" "$1"; }

# hook ID EVENT SESSION: type a Claude hook of SESSION into row ID's pane
# (pane-hook.sh). Before SessionStart, the row's prepared wake must match its
# newest Launch (assert-claude-wake.py), unless spawn_typed_row launched the
# row: a typed Launch prepares no wake.
hook() {
    local payload
    payload="$(jq -cn --arg event "$2" --arg sid "$3" --arg path "$(transcript "$3")" \
        --arg cwd "$case_dir/work" '{hook_event_name:$event,session_id:$sid,source:"resume",reason:"prompt_input_exit",transcript_path:$path,cwd:$cwd}')"
    if [[ "$2" == SessionStart && " ${typed_rows:-} " != *" $1 "* ]]; then
        python3 /opt/driver/assert-claude-wake.py "$1" >/dev/null
    fi
    /opt/driver/pane-hook.sh "$1" "$payload" >/dev/null
}

# spawn_row ID [CWD] [ACCOUNT]: a covered stand-in Claude launch of row ID in
# CWD (default case_dir/work) with CLAUDE_CONFIG_DIR=ACCOUNT (default
# case_dir/account).
spawn_row() {
    ad spawn --agent claude --delivery busy_send --instance-id "$1" --tmux-session-name "cd-$1" \
        --cwd "${2:-$case_dir/work}" --no-pre-trust --label "fixture=$1" \
        --extra-env "CLAUDE_CONFIG_DIR=${3:-$case_dir/account}" \
        | jq -e --arg id "$1" '.instance_id == $id' >/dev/null
}

# spawn_typed_row ID: an uncovered stand-in Claude launch of row ID in
# case_dir/work with typed delivery and no account selector, so agent-director
# records no launch home for it; hook then skips the wake check for ID.
spawn_typed_row() {
    ad spawn --agent claude --delivery typed --instance-id "$1" --tmux-session-name "cd-$1" \
        --cwd "$case_dir/work" --no-pre-trust --label "fixture=$1" \
        | jq -e --arg id "$1" '.instance_id == $id' >/dev/null
    typed_rows="${typed_rows:-} $1"
}

# spawn_home_row ID [HOME]: a covered stand-in Claude launch of row ID in
# case_dir/work with no account selector, so its default Account Folder is
# under the home agent-director records for the Launch (its wake endpoint):
# HOME, through the global --home with --store-path "$db" (another home, the
# same store), else this shell's HOME. hook and assert-claude-wake.py read
# the store and wake under this shell's HOME, so don't hook a row spawned
# under another HOME.
spawn_home_row() {
    local globals=()
    [[ -z "${2:-}" ]] || globals=(--home "$2" --store-path "$db")
    ad "${globals[@]}" spawn --agent claude --delivery busy_send --instance-id "$1" --tmux-session-name "cd-$1" \
        --cwd "$case_dir/work" --no-pre-trust --label "fixture=$1" \
        | jq -e --arg id "$1" '.instance_id == $id' >/dev/null
}

# end_row ID SESSION: SessionEnd of SESSION, then the row's tmux session ends;
# its processes exit and the row reads ended.
end_row() {
    local id="$1" session="$2" pid pane sock server count
    pid="$(field "$id" pid)"; pane="$(field "$id" pane_pid)"
    sock="$(field "$id" tmux_socket)"; server="$(field "$id" tmux_server_pid)"
    count="$(/usr/bin/tmux -S "$sock" list-sessions -F '#{session_id}' | wc -l)"
    hook "$id" SessionEnd "$session"
    /usr/bin/tmux -S "$sock" kill-session -t "=cd-$id"
    if [[ "$count" -gt 1 ]]; then wait_gone "$pid" "$pane"; else wait_gone "$pid" "$pane" "$server"; fi
    [[ "$(field "$id" state)" == ended ]] || fail "$id did not end"
}

# live_sets: the sorted real tmux sessions, panes and pane shells.
live_sets() {
    { /usr/bin/tmux list-sessions -F 'session|#{session_id}|#{session_name}' 2>/dev/null || [[ $? == 1 ]];
      /usr/bin/tmux list-panes -a -F 'pane|#{session_id}|#{pane_id}|#{pane_pid}' 2>/dev/null || [[ $? == 1 ]];
      ps -C bash -o pid=,args= | awk '$2 == "bash" && $3 == "--noprofile" {print "process|" $0}';
    } | LC_ALL=C sort
}

# logical_store: the sorted logical SQL dump of the whole store.
logical_store() { /opt/driver/sql.sh -readonly "$db" .dump | LC_ALL=C sort; }

# no_move: the trail records no moved_to_pending for target.
no_move() {
    [[ ! -f "$trail" ]] || jq -se --arg id "$target" \
        'all(.[]; .instance_id != $id or .event != "ad.resume.moved_to_pending")' "$trail" >/dev/null
}

# .dump is a logical SQL projection, not database/WAL bytes. These unique
# keys include the Source row, its conversation, and every launch/message:
# dependent busy-send records retain one of those keys even without an id column.
source_keys() {
    printf '%s\n' "$source"
    /opt/driver/sql.sh -readonly "$db" "SELECT conversation_id FROM busy_conversations WHERE instance_id='$source';
        SELECT launch_id FROM busy_send_launches WHERE instance_id='$source';
        SELECT message_id FROM busy_send_messages WHERE instance_id='$source';"
}

# source_snapshot: the sorted dump lines holding a key in case_dir/source.keys
# (source_keys' output, which the case saves first).
source_snapshot() { /opt/driver/sql.sh -readonly "$db" .dump | grep -Ff "$case_dir/source.keys" | LC_ALL=C sort; }
