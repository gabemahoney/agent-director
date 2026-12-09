#!/usr/bin/env bash
# pane-hook.sh — synthesise an agent-director hook from inside a row's pane
# (SRD SR-20.9, SR-22.9). Run it from the driver's shell.
#
# A hook moves a row only when the `agent-director hook` process is a direct
# child of the row's recorded pane process. So a case never pipes a hook
# from its own shell: it spawns with the stand-in claude
# (`PATH=/opt/driver/stand-in-claude:$PATH agent-director spawn --delivery busy_send ...`, which
# makes an interactive bash the pane process; see
# stand-in-claude/claude for why the PATH prefix and not --extra-env) and
# calls this helper, which types
#
#   [KEY=VALUE ...] agent-director hook < <dir>/payload.json > <dir>/out 2> <dir>/err; echo $? > <dir>/rc
#
# (`agent-director hook --agent codex < ...` with --agent codex) into the pane
# with `tmux send-keys -l --` and then Enter. That line is two simple
# commands, so the pane's bash forks `agent-director hook` directly (no sh -c,
# no subshell, no script) and the hook's parent is the pane process.
#
# Usage:
#   pane-hook.sh [options] <instance-id> <payload-json | ->
#       Type the hook, wait (bounded) for its exit status, print its stdout,
#       copy its stderr to stderr, exit with its exit status.
#   pane-hook.sh [options] --no-wait <instance-id> <payload-json | ->
#       Type the hook and return at once, printing the job directory (for a
#       hook that blocks, e.g. a relayed PermissionRequest waiting on decide).
#   pane-hook.sh [--timeout <secs>] --wait <job-dir>
#       Wait for a --no-wait job; print, copy and exit as the first form.
#
# Options:
#   --agent <name>     the agent the hook is for: claude (the default; the
#                      typed line has no --agent) or codex (the line types
#                      `agent-director hook --agent codex`, for a row whose
#                      pane process is the Codex stand-in, stand-in-codex/
#                      codex, and a Codex payload).
#   --pane <target>    type into this pane (e.g. a pane id %7 from
#                      split-window -P -F '#{pane_id}') instead of the row's
#                      recorded pane_id; the tmux socket is still the row's.
#   --env KEY=VALUE    prefix the typed command with KEY=VALUE (repeatable),
#                      e.g. --env AGENT_DIRECTOR_RELAY_MODE=on. VALUE is
#                      limited to [A-Za-z0-9_./:@%+,=-] because it is typed
#                      into a shell.
#   --timeout <secs>   bound on the wait (default 20).
#   --executable PATH use this captured runtime executable for the hook.
#   --observe-commit DIR  supply DIR/plan.json, release and events on fd
#                      198/199/200 to a build-only mixed-hook adapter.
#   --stream-fifo PATH give the selected --stderr-pipe/--stdout-pipe stream
#                      directly to a test-owned FIFO. Its reader controls when
#                      actual buffered hook bytes are consumed, even after exit.
#   --background       with --no-wait and --stream-fifo, start the hook as a
#                      direct background child so the pane can run another
#                      hook. --wait later asks that same pane to reap its PID.
#   --stderr-pipe      give the hook a pipe for stderr, as Claude Code does,
#                      instead of the err file: the typed line is
#                      `agent-director hook < <dir>/payload.json 2>&1 > <dir>/out | cat > <dir>/err;
#                      echo ${PIPESTATUS[0]} > <dir>/rc`. The hook is still the
#                      pane shell's direct child (a pipeline's simple command is
#                      exec'd from the shell's fork), rc is written once cat has
#                      written all of err, and the pane's shell must be bash.
#                      Busy send's owned wake needs it: a regular file takes no
#                      write deadline, so the hook writes nothing there.
#   --stdout-pipe      the same for stdout, which busy send's owned
#                      PostToolBatch steer writes to: the typed line is
#                      `agent-director hook < <dir>/payload.json 2> <dir>/err | cat > <dir>/out;
#                      echo ${PIPESTATUS[0]} > <dir>/rc`, and rc is written once
#                      cat has written all of out. Only one stream can be a
#                      pipe while the hook stays the shell's direct child, so
#                      it excludes --stderr-pipe.
#
# The pane and socket come from one read-only SELECT of the row's pane_id
# and tmux_socket in $PANE_HOOK_DB (default $HOME/.config/agent-director/state.db),
# run through sql.sh beside this file (sqlite3 with a busy timeout, b.ai5).
# A payload of "-" is read from stdin.
#
# Exit status: the hook's own, or 2 for bad usage, 3 when the row records no
# pane, 124 when no exit status arrives in time (the pane's last lines are
# printed on stderr).

set -euo pipefail

driver_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

die() {
    local rc="$1"
    shift
    printf 'pane-hook: %s\n' "$*" >&2
    exit "$rc"
}

timeout_s=20
mode=wait
pane=""
job=""
envs=()
agent=claude
stderr_pipe=""
stdout_pipe=""
executable=agent-director
observe_commit=""
stream_fifo=""
background=""

while [[ $# -gt 0 ]]; do
    case "$1" in
        --pane) [[ $# -ge 2 ]] || die 2 "--pane needs a target"; pane="$2"; shift 2 ;;
        --executable) [[ $# -ge 2 ]] || die 2 "--executable needs a path"; executable="$2"; shift 2 ;;
        --observe-commit) [[ $# -ge 2 ]] || die 2 "--observe-commit needs a directory"; observe_commit="$2"; shift 2 ;;
        --stream-fifo) [[ $# -ge 2 ]] || die 2 "--stream-fifo needs a path"; stream_fifo="$2"; shift 2 ;;
        --background) background=1; shift ;;
        --agent)
            [[ $# -ge 2 && ( "$2" == claude || "$2" == codex ) ]] || die 2 "--agent needs claude or codex"
            agent="$2"; shift 2 ;;
        --env)
            [[ $# -ge 2 ]] || die 2 "--env needs KEY=VALUE"
            [[ "$2" =~ ^[A-Za-z_][A-Za-z0-9_]*=[A-Za-z0-9_./:@%+,=-]*$ ]] \
                || die 2 "--env $2: want KEY=VALUE with VALUE in [A-Za-z0-9_./:@%+,=-]"
            envs+=("$2"); shift 2 ;;
        --timeout)
            [[ $# -ge 2 && "$2" =~ ^[0-9]+$ ]] || die 2 "--timeout needs whole seconds"
            timeout_s="$2"; shift 2 ;;
        --no-wait) mode=nowait; shift ;;
        --stderr-pipe) stderr_pipe=1; shift ;;
        --stdout-pipe) stdout_pipe=1; shift ;;
        --wait) [[ $# -ge 2 ]] || die 2 "--wait needs a job directory"; mode=join; job="$2"; shift 2 ;;
        --) shift; break ;;
        -*) die 2 "unknown option $1" ;;
        *) break ;;
    esac
done

# finish waits for job's rc file, then prints the hook's stdout, copies its
# stderr and exits with its status.
finish() {
    local dir="$1" rc="" i wait_sent="" pid sock tgt
    for ((i = 0; i < timeout_s * 10; i++)); do
        if [[ -s "$dir/rc" ]]; then
            rc="$(<"$dir/rc")"
            [[ "$rc" =~ ^[0-9]+$ ]] && break
            rc=""
        fi
        if [[ -z "$wait_sent" && -f "$dir/background" && -s "$dir/pid" ]]; then
            pid="$(<"$dir/pid")"
            [[ "$pid" =~ ^[1-9][0-9]*$ ]] || die 3 "invalid background hook PID"
            { read -r sock; read -r tgt; } <"$dir/target"
            tmux ${sock:+-S "$sock"} send-keys -t "$tgt" -l -- "wait $pid; echo \$? > $dir/rc"
            tmux ${sock:+-S "$sock"} send-keys -t "$tgt" Enter
            wait_sent=1
        fi
        sleep 0.1
    done
    if [[ -z "$rc" ]]; then
        local shown=""
        if [[ -r "$dir/target" ]]; then
            local sock tgt
            { read -r sock; read -r tgt; } <"$dir/target"
            shown="$(tmux ${sock:+-S "$sock"} capture-pane -p -t "$tgt" 2>&1 | grep -v '^$' | tail -n 5 | tr '\n' '|' || true)"
        fi
        die 124 "no exit status from the hook in ${dir} after ${timeout_s}s; pane shows: ${shown}"
    fi
    cat "$dir/out"
    if [[ -s "$dir/err" ]]; then
        cat "$dir/err" >&2
    fi
    exit "$rc"
}

if [[ "$mode" == join ]]; then
    [[ $# -eq 0 ]] || die 2 "--wait takes only the job directory"
    [[ -d "$job" ]] || die 2 "--wait $job: no such job directory"
    finish "$job"
fi

[[ $# -eq 2 ]] || die 2 "usage: pane-hook.sh [--agent claude|codex] [--pane <target>] [--env K=V]... [--timeout <secs>] [--stderr-pipe | --stdout-pipe] [--no-wait] <instance-id> <payload-json | ->"
[[ -z "$stderr_pipe" || -z "$stdout_pipe" ]] || die 2 "--stderr-pipe and --stdout-pipe exclude each other"
[[ -z "$background" || ( "$mode" == nowait && -n "$stream_fifo" ) ]] || die 2 "--background requires --no-wait and --stream-fifo"
if [[ -n "$stream_fifo" ]]; then
    [[ -p "$stream_fifo" && ( -n "$stderr_pipe" || -n "$stdout_pipe" ) ]] || die 2 "--stream-fifo requires a FIFO and one pipe stream"
fi
if [[ -n "$observe_commit" ]]; then
    [[ -f "$observe_commit/plan.json" && -p "$observe_commit/release" && -p "$observe_commit/events" ]] || die 2 "--observe-commit requires plan.json and release/events FIFOs"
fi
id="$1"
payload="$2"

db="${PANE_HOOK_DB:-$HOME/.config/agent-director/state.db}"
[[ -r "$db" ]] || die 3 "no store at $db"

# Read-only lookup of the row's pane and socket; the id's quotes are doubled
# for the SQL literal.
esc="${id//\'/\'\'}"
row="$("$driver_dir/sql.sh" -readonly -separator '|' "$db" \
    "SELECT COALESCE(pane_id, ''), COALESCE(tmux_socket, '') FROM spawns WHERE instance_id = '${esc}';")"
row_pane="${row%%|*}"
socket="${row#*|}"
[[ -n "$row" ]] || socket=""
if [[ -z "$pane" ]]; then
    [[ -n "$row_pane" ]] || die 3 "row ${id} records no pane (pane_id is empty or there is no row)"
    pane="$row_pane"
fi

job="$(mktemp -d /tmp/pane-hook.XXXXXX)"
if [[ "$payload" == "-" ]]; then
    cat >"$job/payload.json"
else
    printf '%s' "$payload" >"$job/payload.json"
fi
printf '%s\n%s\n' "$socket" "$pane" >"$job/target"

line=""
for kv in "${envs[@]}"; do
    line+="$kv "
done
printf -v hook_cmd '%q hook' "$executable"
[[ "$agent" == claude ]] || hook_cmd+=" --agent $agent"
if [[ -n "$observe_commit" ]]; then
    printf -v descriptors ' 198< %q 199< %q 200> %q' "$observe_commit/plan.json" "$observe_commit/release" "$observe_commit/events"
    hook_cmd+="$descriptors"
fi
if [[ -n "$stream_fifo" ]]; then
    # The controlled stream has no spool writer. Keep collection's empty
    # spool separate from the FIFO, which only its test-owned reader drains.
    : > "$job/out"
    : > "$job/err"
    printf -v quoted_fifo '%q' "$stream_fifo"
    if [[ -n "$stderr_pipe" ]]; then
        line+="$hook_cmd < $job/payload.json > $job/out 2> $quoted_fifo"
    else
        line+="$hook_cmd < $job/payload.json > $quoted_fifo 2> $job/err"
    fi
    if [[ -n "$background" ]]; then
        : > "$job/background"
        line+=" & printf '%s\\n' \$! > $job/pid"
    else
        line+="; echo \$? > $job/rc"
    fi
elif [[ -n "$stderr_pipe" ]]; then
    line+="$hook_cmd < $job/payload.json 2>&1 > $job/out | cat > $job/err; echo \${PIPESTATUS[0]} > $job/rc"
elif [[ -n "$stdout_pipe" ]]; then
    line+="$hook_cmd < $job/payload.json 2> $job/err | cat > $job/out; echo \${PIPESTATUS[0]} > $job/rc"
else
    line+="$hook_cmd < $job/payload.json > $job/out 2> $job/err; echo \$? > $job/rc"
fi

tmux ${socket:+-S "$socket"} send-keys -t "$pane" -l -- "$line"
tmux ${socket:+-S "$socket"} send-keys -t "$pane" Enter

if [[ "$mode" == nowait ]]; then
    printf '%s\n' "$job"
    exit 0
fi
finish "$job"
