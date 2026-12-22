#!/usr/bin/env bash
# ad-read.sh — bounded retries for documented read refusals (b.ssm, GH#156).
# Every Docker case and driver helper must use this for the six reads below.
# Usage: /opt/driver/ad-read.sh VERB ARGS...
# Only ErrStoreBusy authorizes another attempt. Retry at once, without a
# sleep, until at least three attempts and AD_READ_BUSY_SECONDS (default 10)
# have elapsed. After any retries, one stderr summary gives their count and
# the first refusal's envelope. Stdout, final stderr and exit status belong
# to the last call, byte for byte.

set -euo pipefail

# Dispatch copies: cursor-owned-launch.sh ad(), resume-from.sh ad(),
# outstanding-prompts.py READ_VERBS.
# Keep the usage line and prompt.md in sync with docs/architecture-test-harness.md
# (the contract) and docs/architecture.md's driver-script test list. Matching tests
# are test/driver-scripts/{ad_read,busy_send_claude,sqlite_guard}_test.go.
case "${1:-}" in
    get|status|get-many|list|get-delivery|get-force) ;;
    *) printf 'usage: ad-read.sh {get|status|get-many|list|get-delivery|get-force} ARGS...\n' >&2; exit 2 ;;
esac

busy_seconds="${AD_READ_BUSY_SECONDS:-10}"
if [[ ! "$busy_seconds" =~ ^[0-9]+$ ]]; then
    printf 'ad-read: AD_READ_BUSY_SECONDS=%s: want whole seconds\n' "$busy_seconds" >&2
    exit 2
fi
# Force decimal interpretation, including values with leading zeroes.
busy_seconds=$((10#$busy_seconds))
# SECONDS has whole-second resolution: a positive bound needs one extra tick
# so crossing a second boundary cannot spend the budget early.
budget=$busy_seconds
if [[ "$budget" -gt 0 ]]; then budget=$((budget + 1)); fi
work="$(mktemp -d "${TMPDIR:-/tmp}/ad-read.XXXXXXXX")"
trap 'rm -rf "$work"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

attempt=1
first_envelope=""
started=$SECONDS
while :; do
    if agent-director "$@" >"$work/out" 2>"$work/err"; then
        rc=0
    else
        rc=$?
    fi
    envelope="$(awk '/^\{/{line=$0} END{print line}' "$work/err")"
    error_name="$(printf '%s\n' "$envelope" | jq -r '.err_name // empty' 2>/dev/null)" || error_name=""
    if [[ "$rc" -eq 0 || "$error_name" != ErrStoreBusy ]] ||
        [[ "$attempt" -ge 3 && "$((SECONDS - started))" -ge "$budget" ]]; then
        if [[ "$attempt" -gt 1 ]]; then
            printf 'ad-read: retried %s ErrStoreBusy refusals; first: %s\n' "$((attempt - 1))" "$first_envelope" >&2
        fi
        cat "$work/out"
        cat "$work/err" >&2
        exit "$rc"
    fi
    if [[ "$attempt" -eq 1 ]]; then first_envelope=$envelope; fi
    attempt=$((attempt + 1))
done
