#!/usr/bin/env bash
# retry.sh — b.kym install.sh --from-release retry-on-404 regression, for
# both release assets, agent-director and agent-director-admin (b.vqr), and
# the rest of a --from-release install of the pair (b.vqr): hash
# verification and the PATH symlink.
#
# Exercises install.sh's CDN-propagation retry wrapper by injecting a
# fake `curl` (via the INSTALL_SH_TEST_CURL_OVERRIDE escape hatch) that
# returns HTTP 404 for the first N download invocations of one asset and
# then HTTP 200 with the asset's body: agent-director and
# agent-director-admin built from this tree with the same version and commit
# stamp, so install.sh's version pairing and store open pass. Asserts per
# scenario:
#
#   - install.sh ultimately succeeds and both binaries land (0755)
#   - the download count: N failed attempts plus one per asset
#   - one retry log line per failed attempt on stderr, so a watching
#     operator sees the propagation window in action
#
# And for a release before 0.11.0, which has no agent-director-admin
# asset (b.vqr): the admin asset's 404 is refused at once, exit 3, with
# no retry, nothing installed.
#
# Hash verification (b.vqr): --sha256 and --admin-sha256, both right,
# install both; either wrong refuses the install (exit 3) and installs
# nothing; either without --from-release is refused (exit 2). One without the
# other is advice_follow.sh's J12.
#
# PATH symlink (b.vqr): with --symlink-dir, and with the default
# ~/.local/bin on PATH, the directory gets agent-director and nothing else;
# agent-director-admin is never put on PATH.
#
# Store lock (b.ady): an upgrade whose two user_version reads (before the
# migrating open, and verifying it) each start while another sqlite3 process
# briefly holds state.db's exclusive lock still authorizes, runs and verifies
# the migration: both reads wait the lock out (each takes 0.5 s or more).
#
# ~/.sqliterc (b.hk7): an upgrade under an rc file that changes how sqlite3
# prints (.headers on, .mode json) still authorizes, runs and verifies the
# migration. A step-3 mv that cannot move the migration sentinel into place
# leaves no sentinel temp file behind.
#
# Leftover sentinel (b.dzw): a migrate-authorized from before the install that
# the step-3 probe does not consume (a v0 store, a current one, an older one
# it does not match) changes nothing step 3 or step 5 prints. One the probe
# does consume is advice_follow.sh's J6 re-run.
#
# umask (b.7j2): under a umask that takes away the owner's own bits (0777,
# 0222), a --from-release install and an upgrade that migrates still exit 0,
# read and print state.db's schema version, print no "Permission denied", and
# leave no temp file. A hooks-on install that creates ~/.claude gives it and
# settings.json the owner's access, and group/other bits as the umask allows.
#
# [store] db_path (b.2io): with the store moved out of ~/.config/agent-director
# (written with ~/, as an absolute path that is not clean, or relative), a
# fresh install and an upgrade that migrates read, authorize and verify that
# store, the sentinel written beside it and consumed. A stale default state.db
# beside a moved store is left alone. The default store reads, and is named, as
# before. A db_path install.sh cannot read stops the install (exit 5) before
# anything on disk changes, on a fresh HOME and over an installed store.
#
# [store] busy_timeout_ms (b.c7f): an upgrade's two user_version reads pass
# sqlite3 the configured busy timeout (.timeout), or 10000 with no key or 0;
# with 1 ms the first read gives up on a briefly held store lock that the
# default waits out, and the install stops at step 2 (exit 5). A
# busy_timeout_ms install.sh cannot read is advice_follow.sh's J19.
#
# config.toml merge (b.onv): a hooks-on install, run twice, sets
# inject_help_hook = true inside the [defaults] table however its header is
# spelled (blanks inside or before the brackets, a trailing comment, a CRLF, a
# UTF-8 BOM), before an indented next header, rewriting an existing line and
# appending no second [defaults]; agent-director list then loads the config,
# and uninstall.sh takes the key out again. The header and the key match in any
# letter case (b.hhk): [Defaults] or INJECT_HELP_HOOK ends with one
# inject_help_hook = true, in the table that set the key, else in the first
# defaults table, and never a second spelling; INJECT_HELP_HOOKS is not the key,
# and the key under another table ([defaultsx]) is left as it is.
# Operator text (b.33h): rewriting the key keeps its indentation and trailing
# comment; rewritten and added lines keep CRLF ends. Uninstall keeps defaults
# tables with body or header comments, including a table that held only comments
# before install, and leaves no stray CR line after removing an added table.
#
# Merge pre-check (b.whe): a hooks-on install over a config that sets defaults
# as a key before any header (an inline table, in any letter case, right after
# a UTF-8 BOM or after comments and blank lines, CRLF) stops in pre-flight
# (exit 5) before anything on disk changes, on a fresh HOME and over an
# installed store; with --no-hooks the same config installs, left as it was,
# and agent-director list loads it. defaults in a comment, as part of a longer
# key or under another table merges as before.
#
# Merge modes (b.ojn): a hooks-on re-install under umask 022 or 000 leaves
# settings.json (a symlinked one too) and config.toml at the modes they had,
# config.toml's .bak copy at the same, also over an earlier run's .new and .bak
# leftovers; each new file and copy is owner-only until its chmod, already has
# its mode when moved into place, and no cp -p is needed (NFS homes).
# settings.json, which can hold tokens, gets no .bak (b.f3n).
#
# Symlinked merge files (b.nw5): a hooks-on install writes through a symlinked
# settings.json and config.toml, absolute or a chain of relative links, to the
# file at the end, and keeps every link; a dangling settings.json link gets the
# file it names created. A link it cannot write through (its links loop, or the
# target's directory is missing) stops the install in pre-flight, settings.json
# with exit 4 and config.toml with exit 5, before anything on disk changes; with
# --no-hooks neither link is checked. A link into a directory it cannot write
# in, and following that refusal's advice, is advice_follow.sh's J20.
#
# settings.json the merge once left without the hooks (b.zbg): a hooks-on
# install over an empty or whitespace-only settings.json, or one whose
# SessionStart or compact SessionEnd entry holds the help hook in an object,
# leaves one JSON document holding both hooks in lists. One
# that is not valid JSON stops the install with exit 4, left as it was with
# nothing beside it. Several documents, refused, are advice_follow.sh's J21.
#
# Re-run (b.pye): a hooks-on re-run with no flags after a clean install
# returns 0, copies both binaries again (new files, new inodes) and leaves the
# merged files as they were, config.toml after a .bak; neither it nor --help
# mentions "already installed", and --help says the steps run again, only
# config.toml after a fresh .bak (b.f3n).
#
# The test passes an explicit tag (`v0.11.0-fake`, a release that ships
# agent-director-admin) so install.sh skips the tag-resolve step and
# nothing reaches the network.
#
# Sandbox only: it builds and runs agent-director binaries (b.8dr). make
# test-sandbox runs it through retry_test.go; alone, run
#   make sandbox CMD="bash test/install-sh/retry.sh"
# Every install.sh run gets its own HOME under a private temp root, `env -i`
# and a PATH with fakes first (claude, an instant sleep so the backoffs cost
# no wall time, and file(1) when the image lacks it). A supported host's
# refusal fails the suite; other refused hosts print one
# "retry.sh: SKIP: <reason>" line and exit 77.

set -uo pipefail

if [[ "${AGENT_DIRECTOR_TEST_SANDBOX:-}" != 1 ]]; then
    echo "retry.sh: refusing to run outside the sandbox (AGENT_DIRECTOR_TEST_SANDBOX=1 unset);" \
        "run: make sandbox CMD=\"bash test/install-sh/retry.sh\"" >&2
    exit 1
fi

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HERE/../.." && pwd)"
INSTALL_SRC="${REPO_ROOT}/skills/install-agent-director/install.sh"
FAKE_CURL="${HERE}/fake-curl.sh"
ROOT="$(mktemp -d -t ad-install-retry.XXXXXX)"
trap 'chmod -R u+rwX "$ROOT" 2>/dev/null; rm -rf "$ROOT"; [[ -z "${SQLITERC_OURS:-}" ]] || rm -f "$PW_SQLITERC"' EXIT

die() { echo "retry.sh: setup failed: $*" >&2; exit 1; }

[[ -x "$INSTALL_SRC" ]] || die "install.sh missing or not executable: $INSTALL_SRC"
[[ -x "$FAKE_CURL" ]] || die "fake-curl.sh missing or not executable: $FAKE_CURL"

# install.sh runs from a copy outside any git checkout, as from a release
# tarball: from this checkout, a linked worktree too (b.go9), its source-tree
# version check would refuse BIN, which no checkout's HEAD built.
INSTALL_SH="$ROOT/loose/skills/install-agent-director/install.sh"
mkdir -p "${INSTALL_SH%/*}" && cp "$INSTALL_SRC" "$INSTALL_SH" || die "copy install.sh to $INSTALL_SH"
# schedule/ beside it, as the skill's directory has it (b.wur): without it the
# install's schedule step fetches the files through the fake curl, whose
# download count these cases pin.
cp -R "$REPO_ROOT/skills/install-agent-director/schedule" "${INSTALL_SH%/*}/schedule" || die "copy schedule/ beside $INSTALL_SH"

# Ask the installer: a missing binary stops an admitted host before any write.
HOST_ARCH="$(uname -s)/$(uname -m)"
mkdir -p "$ROOT/gate-home" "$ROOT/tmp"
gate_err="$(env -i HOME="$ROOT/gate-home" PATH="$PATH" TMPDIR="$ROOT/tmp" \
    bash "$INSTALL_SH" --binary "$ROOT/no-such-binary" --no-hooks --no-symlink 2>&1 >/dev/null)"
gate_rc=$?
if [[ "$gate_rc" -eq 2 && "$gate_err" == *"install.sh: unsupported host: $HOST_ARCH."* ]]; then
    case "$HOST_ARCH" in
        Linux/x86_64|Linux/aarch64|Darwin/arm64) die "install.sh refused supported host $HOST_ARCH: $gate_err" ;;
    esac
    echo "retry.sh: SKIP: install.sh refuses $HOST_ARCH hosts; retry tests need a supported host"
    printf '%s\n' "$gate_err" | sed 's/^/    /'
    exit 77
fi

# The two asset bodies, stamped as one build of a 0.11.0 release (the same
# version and a commit), as the /release skill builds them.
VERSION_PKG=github.com/gabemahoney/agent-director/internal/version
STAMP="-X $VERSION_PKG.Version=0.11.0-fake -X $VERSION_PKG.Commit=5eedfa4e5eedfa4e5eedfa4e5eedfa4e5eedfa4e"
BIN="$ROOT/bin/agent-director"
ADMIN="$ROOT/bin/agent-director-admin"
(cd "$REPO_ROOT" && CGO_ENABLED=0 go build -ldflags "$STAMP" -o "$BIN" ./cmd/agent-director) || die "go build"
(cd "$REPO_ROOT" && CGO_ENABLED=0 go build -ldflags "$STAMP" -o "$ADMIN" ./cmd/agent-director-admin) || die "go build (admin)"
BIN_SHA="$(sha256sum "$BIN" | cut -d' ' -f1)"
ADMIN_SHA="$(sha256sum "$ADMIN" | cut -d' ' -f1)"
WRONG_SHA="$(printf '0%.0s' {1..64})"
[[ "$BIN_SHA" =~ ^[0-9a-f]{64}$ && "$ADMIN_SHA" =~ ^[0-9a-f]{64}$ ]] || die "sha256sum the assets"

# Fakes, first on install.sh's PATH.
FAKES="$ROOT/fakes"
mkdir -p "$FAKES" "$ROOT/tmp"
fake() { cat >"$FAKES/$1"; chmod 0755 "$FAKES/$1"; }
fake claude <<'EOF'
#!/bin/bash
# `mcp get` finds no registration (non-zero), as Claude Code does for a server
# it does not know; install.sh reads any other answer as a registration in
# another form. Every other call answers as before: its version line, exit 0.
if [[ "${1:-}" == mcp && "${2:-}" == get ]]; then
    echo "No MCP server found with name: ${3:-}" >&2
    exit 1
fi
echo "0.0.0 (fake claude, b.kym install-sh retry)"
EOF
fake sleep <<'EOF'
#!/bin/bash
exit 0
EOF
if ! command -v file >/dev/null 2>&1; then
    # For an image without file(1), describe ELF the way it does, enough
    # for install.sh's architecture probe.
    fake file <<'EOF'
#!/bin/bash
p="${!#}"
hex() { od -An -tx1 -j "$1" -N "$2" "$p" | tr -d ' \n'; }
case "$(hex 0 4)" in
    7f454c46)
        case "$(hex 18 2)" in 3e00) m=x86-64 ;; b700) m="ARM aarch64" ;; *) m="machine 0x$(hex 18 2)" ;; esac
        echo "ELF 64-bit LSB executable, ${m}, version 1 (SYSV), statically linked" ;;
    cffaedfe) echo "Mach-O 64-bit executable" ;;
    *) echo "data" ;;
esac
EOF
fi

pass=0
fail=0
report() {
    local name="$1" got="$2" want="$3"
    if [[ "$got" == "$want" ]]; then
        pass=$((pass+1))
        printf '  PASS  %-50s got=%s\n' "$name" "$got"
    else
        fail=$((fail+1))
        printf '  FAIL  %-50s got=%s  want=%s\n' "$name" "$got" "$want"
    fi
}

# new_home <name>: a fresh HOME in H, and the files of the run named <name>:
# ERR (its stderr), OUT (its stdout) and STATE (the download count).
H="" RC=0 ERR="" OUT="" STATE="" PATH_PREFIX="" SQLITERC="" UMASK="" HOOKS=""
JOURNAL_WINDOW=0 JOURNAL_RUN=0
new_home() {
    H="$(mktemp -d "$ROOT/home.XXXXXX")"
    STATE="$ROOT/$1.count" ERR="$ROOT/$1.err" OUT="$ROOT/$1.out"
    JOURNAL_WINDOW=0
}

# run_install <fail-first> <fail-match> <install.sh args...>: install.sh
# <args> under H, with --no-hooks unless HOOKS is set, the first <fail-first>
# downloads of the assets whose name matches the glob <fail-match> answering
# 404, PATH_PREFIX (when set) first on its PATH, SQLITERC (when set) as the
# ~/.sqliterc its sqlite3 sees (sqliterc_on), and UMASK (when set) as its
# umask; sets RC. OUT and ERR are created before UMASK applies.
run_install() {
    local fail_first="$1" fail_match="$2"; shift 2
    [[ -n "$HOOKS" ]] || set -- --no-hooks "$@"
    if [[ "$JOURNAL_WINDOW" == 1 ]]; then
        JOURNAL_RUN=$((JOURNAL_RUN+1))
        set -- --journal-maintenance-window --journal-roots-complete \
            --journal-backup "$ROOT/journal-backup-$JOURNAL_RUN" "$@"
    fi
    (
        [[ -z "$UMASK" ]] || umask "$UMASK"
        env -i HOME="$H" PATH="${PATH_PREFIX:+$PATH_PREFIX:}$FAKES:$PATH" TMPDIR="$ROOT/tmp" \
            ${SQLITERC:+"AGENT_DIRECTOR_TEST_SQLITERC=$SQLITERC"} \
            INSTALL_SH_TEST_CURL_OVERRIDE="$FAKE_CURL" \
            INSTALL_SH_TEST_CRONTAB="$ROOT/no-such-crontab" INSTALL_SH_TEST_SYSTEMCTL="$ROOT/no-such-systemctl" \
            INSTALL_SH_TEST_CRON_RUNNING=1 INSTALL_SH_TEST_PASSWD_HOME="$H" \
            FAKE_CURL_STATE_FILE="$STATE" \
            FAKE_CURL_FAIL_FIRST="$fail_first" \
            FAKE_CURL_FAIL_MATCH="$fail_match" \
            FAKE_CURL_BODY_SOURCE="$BIN" \
            FAKE_CURL_ADMIN_BODY_SOURCE="$ADMIN" \
            bash "$INSTALL_SH" "$@"
    ) >"$OUT" 2>"$ERR"
    RC=$?
}

# report_installed <name>: BIN and ADMIN are installed under H, at 0755.
report_installed() {
    local c="$H/.config/agent-director/bin/agent-director" a="$H/.config/agent-director/admin/agent-director-admin"
    report "$1-binary-installed" "$(cmp -s "$c" "$BIN" && stat -L -c %a "$c")" "755"
    report "$1-admin-binary-installed" "$(cmp -s "$a" "$ADMIN" && stat -L -c %a "$a")" "755"
}

# report_refused <name> <want-rc> <want-first-stderr-line>: the run exited
# <want-rc> with that refusal first on stderr, installed nothing under H and
# left no download in TMPDIR.
report_refused() {
    report "$1-exit-code" "$RC" "$2"
    report "$1-first-stderr-line" "$(head -n 1 "$ERR")" "$3"
    report "$1-nothing-installed" "$(ls -A "$H")" ""
    report "$1-no-download-left" "$(compgen -G "$ROOT/tmp/agent-director*")" ""
}

# scenario <name> <fail-first> <fail-match> <want-downloads> [<tag>]: one
# install, then its exit code, download count, retry lines and installed
# binaries.
scenario() {
    local name="$1" fail_first="$2" fail_match="$3" want_downloads="$4" tag="${5:-v0.11.0-fake}"
    new_home "$name"
    run_install "$fail_first" "$fail_match" --from-release "$tag" --no-symlink
    report "$name-exit-code" "$RC" "0"
    report "$name-download-count" "$(cat "$STATE" 2>/dev/null)" "$want_downloads"
    report "$name-retry-log-line-count" "$(grep -c "asset not yet available" "$ERR")" "$fail_first"
    report_installed "$name"
}

# refused <name> <tag>: --from-release <tag>, a release before 0.11.0, whose
# agent-director-admin asset 404s: exit 3 after one download per asset, no
# retry line or gh fallback, the refusal as the first stderr line, and
# nothing installed (b.vqr).
refused() {
    local name="$1" tag="$2"
    new_home "$name"
    run_install 5 'agent-director-admin-*' --from-release "$tag" --no-symlink
    report_refused "$name" 3 "install.sh: --from-release: release $tag has no agent-director-admin binary; refusing to install."
    report "$name-download-count" "$(cat "$STATE" 2>/dev/null)" "2"
    report "$name-retry-log-line-count" "$(grep -c "asset not yet available" "$ERR")" "0"
    report "$name-gh-fallback-line-count" "$(grep -c "gh release download" "$ERR")" "0"
}

# hash_refused <name> <want-downloads> <want-first-stderr-line> <hash flags...>:
# --from-release with a wrong hash: exit 3 after <want-downloads> downloads,
# that mismatch first on stderr, nothing installed (b.vqr).
hash_refused() {
    local name="$1" want_downloads="$2" want_line="$3"; shift 3
    new_home "$name"
    run_install 0 '*' --from-release v0.11.0-fake --no-symlink "$@"
    report_refused "$name" 3 "$want_line"
    report "$name-download-count" "$(cat "$STATE" 2>/dev/null)" "$want_downloads"
}

# symlinked <name> <dir>: after a successful --from-release install under H,
# <dir> holds agent-director, linked to the installed binary, and nothing
# else, so no agent-director-admin (b.vqr).
symlinked() {
    report "$1-exit-code" "$RC" "0"
    report_installed "$1"
    report "$1-path-dir-entries" "$(ls -A "$2")" "agent-director"
    report "$1-symlink-target" "$(readlink "$2/agent-director")" "$H/.config/agent-director/bin/agent-director"
}

echo "[b.kym install-sh retry] start"

# Baseline: the retry wrapper must not regress the happy path; one
# download per asset.
scenario happy-path 0 '*' 2
# The install root is ~/.config/agent-director (b.9r1): a fresh install makes
# only that directory, and ~/.config at 0700 when it was missing; the default
# store and its list open land there, and no other directory is made in HOME.
new_home fresh-config-missing
run_install 0 '*' --from-release v0.11.0-fake --no-symlink
report fresh-config-missing-exit-code "$RC" "0"
report fresh-config-missing-home-entries "$(ls -A "$H")" ".config"
report fresh-config-missing-config-entries "$(ls -A "$H/.config")" "agent-director"
report fresh-config-missing-config-mode "$(stat -c %a "$H/.config")" "700"
report fresh-config-missing-root-mode "$(stat -c %a "$H/.config/agent-director")" "700"
report fresh-config-missing-store-at-new-root "$([[ -f "$H/.config/agent-director/state.db" ]] && echo yes)" "yes"
report_installed fresh-config-missing
# An ~/.config the operator made keeps its mode.
new_home fresh-config-present
mkdir -m 0755 "$H/.config"
config_mode="$(stat -c %a "$H/.config")"
run_install 0 '*' --from-release v0.11.0-fake --no-symlink
report fresh-config-present-exit-code "$RC" "0"
report fresh-config-present-config-mode "$(stat -c %a "$H/.config")" "$config_mode"
report fresh-config-present-config-entries "$(ls -A "$H/.config")" "agent-director"
report fresh-config-present-home-entries "$(ls -A "$H")" ".config"
# Two 404s of agent-director, then success: two visible retry lines.
scenario retry-2 2 'agent-director-[!a]*' 4
# All 5 attempts allowed; 4 fail, the 5th succeeds: exactly 4 retry lines
# (no log after the last allowed attempt).
scenario retry-4 4 'agent-director-[!a]*' 6
# The admin asset propagates later than agent-director (b.vqr): its own
# downloads retry the same way, for a release from 0.11.0 on and for a
# tag install.sh cannot read a version from.
scenario admin-retry-2 2 'agent-director-admin-*' 4
scenario admin-retry-2-v1 2 'agent-director-admin-*' 4 v1.0.0
scenario admin-retry-2-unparsed 2 'agent-director-admin-*' 4 nightly-20261003
# A release before 0.11.0 has no admin asset to wait for (b.vqr); v0.0.x
# counts as one.
refused admin-refused-v0.10.0 v0.10.0
refused admin-refused-0.9.12 0.9.12
refused admin-refused-v0.0.0 v0.0.0-fake

# Both hashes right: both assets verified and installed (b.vqr).
new_home sha-both-right
run_install 0 '*' --from-release v0.11.0-fake --no-symlink --sha256 "$BIN_SHA" --admin-sha256 "$ADMIN_SHA"
report sha-both-right-exit-code "$RC" "0"
report sha-both-right-verified-lines "$(grep -cxE '  (sha256  |admin sha256): verified' "$OUT")" "2"
report_installed sha-both-right
# A wrong hash for either asset installs neither; a wrong agent-director hash
# is caught before agent-director-admin is downloaded.
hash_refused sha-wrong-admin 2 "install.sh: --from-release: admin sha256 mismatch" --sha256 "$BIN_SHA" --admin-sha256 "$WRONG_SHA"
hash_refused sha-wrong-main 1 "install.sh: --from-release: sha256 mismatch" --sha256 "$WRONG_SHA" --admin-sha256 "$ADMIN_SHA"
# Either hash flag without --from-release is a bad flag (exit 2).
for flag in --sha256 --admin-sha256; do
    new_home "no-release$flag"
    run_install 0 '*' --binary "$BIN" --admin-binary "$ADMIN" --no-symlink "$flag" "$ADMIN_SHA"
    report_refused "no-release$flag" 2 "install.sh: $flag only applies with --from-release"
done

# agent-director-admin never goes on PATH (b.vqr): not with --symlink-dir,
# and not with the default, ~/.local/bin when it is on PATH.
new_home symlink-dir
mkdir "$H/links"
run_install 0 '*' --from-release v0.11.0-fake --symlink-dir "$H/links"
symlinked symlink-dir "$H/links"
new_home symlink-default
mkdir -p "$H/.local/bin"
PATH_PREFIX="$H/.local/bin"
run_install 0 '*' --from-release v0.11.0-fake
PATH_PREFIX=""
symlinked symlink-default "$H/.local/bin"

# locking_sqlite3 <db>: a sqlite3 in $ROOT/locking that first has another
# sqlite3 process take <db>'s exclusive lock and hold it for 1 s, then runs the
# real one; each call logs "held <ms>" (or "no lock <ms>") to $ROOT/locks.log,
# <ms> being how long the real one took (b.ady). The holder runs with -bail, so
# it marks the lock held only once BEGIN EXCLUSIVE has succeeded.
locking_sqlite3() {
    mkdir -p "$ROOT/locking"
    {
        printf '#!/bin/bash\nSQLITE=%q SLEEP=%q DB=%q LOG=%q\n' \
            "$(type -P sqlite3)" "$(type -P sleep)" "$1" "$ROOT/locks.log"
        cat <<'EOF'
[[ "${!#}" == 'PRAGMA user_version;' ]] || exec "$SQLITE" "$@"
# This seam holds the original for the two runtime version reads only. The
# pre-flight read opens its private snapshot copy, named by its path (read-write,
# b.x9o F1); snapshot locking is exercised by the real held-writer move/store
# tests. b.zsj's -readonly move-time reads of the original pass through too.
for arg; do [[ "$arg" == -readonly || "$arg" == */agent-director.read.*/state.db ]] && exec "$SQLITE" "$@"; done
mark="$LOG.$$" lock=held
( { printf 'PRAGMA locking_mode=EXCLUSIVE;\nBEGIN EXCLUSIVE;\nSELECT 1;\n.system touch %s\n' "$mark"; "$SLEEP" 1; echo 'COMMIT;'; } \
    | "$SQLITE" -batch -init /dev/null -bail "$DB" >/dev/null 2>&1 ) &
holder=$!
# Reap the whole owned pipeline even when the foreground query fails early.
# Record query elapsed time before this wait, preserving the lock oracle.
trap 'wait "$holder"' EXIT
for _ in {1..300}; do [[ -e "$mark" ]] && break; "$SLEEP" 0.01; done
[[ -e "$mark" ]] || lock="no lock"
start="${EPOCHREALTIME//[!0-9]/}"
"$SQLITE" "$@"
rc=$?
echo "$lock $(( (${EPOCHREALTIME//[!0-9]/} - start) / 1000 ))" >>"$LOG"
exit "$rc"
EOF
    } >"$ROOT/locking/sqlite3"
    chmod 0755 "$ROOT/locking/sqlite3"
}

# Genuine released journal fixture; later schema hops do not change its stamp.
PRE_CUTOVER_SCHEMA=15

# pre_cutover_store <db> <current>: replace an owned, closed fixture with the
# genuine pre-cutover schema. All old callers have returned; no other roots
# exist outside this fixture HOME, and real admin inventory remains enabled.
exempt_teardown() {
    # These cases exercise exempt migration. Explicit non-purge teardown is
    # the supported way back to that path; simply replacing a DB under a
    # versioned program layout must never make a later install migrate it.
    if [[ -e "$H/.config/agent-director/install-contract.json" ]]; then
        env -i HOME="$H" PATH="$FAKES:$PATH" \
            INSTALL_SH_TEST_CRONTAB="$ROOT/no-such-crontab" INSTALL_SH_TEST_SYSTEMCTL="$ROOT/no-such-systemctl" \
            bash "$REPO_ROOT/skills/install-agent-director/uninstall.sh" >"$ROOT/exempt-teardown.out" 2>"$ROOT/exempt-teardown.err" || die "non-purge exempt setup"
    fi
}

pre_cutover_store() {
    exempt_teardown
    rm -f "$1" "$1-wal" "$1-shm"
    (umask 077; sqlite3 -batch -init /dev/null "$1" <"$HERE/testdata/pre-cutover-v15.sql") || die "create pre-cutover store"
    sqlite3 -batch -init /dev/null "$1" 'PRAGMA journal_mode=WAL;' >/dev/null || die "initialize fixture WAL mode"
    [[ "$(sqlite3 -batch -init /dev/null "$1" 'PRAGMA user_version;')" == "$PRE_CUTOVER_SCHEMA" ]] || die "pre-cutover fixture is not v15"
    chmod 0600 "$1" || die "private fixture store"
    JOURNAL_WINDOW=1
}

# older_store <name>: a first install under a new HOME, then a genuine
# pre-cutover store so the next install migrates it; sets db and schema.
older_store() {
    new_home "$1"
    db="$H/.config/agent-director/state.db"
    run_install 0 '*' --from-release v0.11.0-fake --no-symlink
    report "$1-first-install-exit-code" "$RC" "0"
    schema="$(sqlite3 -batch -init /dev/null "$db" 'PRAGMA user_version;')"
    cp -p "$db" "$ROOT/current-fixture.db" || die "retain current store for sentinel control"
    pre_cutover_store "$db" "$schema"
}

# report_upgraded <name>: the upgrade of an older_store exited 0, its step-2
# read authorized v15→v<schema>, its step-5 read verified v<schema>,
# and no migrate-authorized file is left.
report_upgraded() {
    report "$1-exit-code" "$RC" "0"
    report "$1-step2-read" "$(grep -cF "authorized migration v$PRE_CUTOVER_SCHEMA→v$schema " "$OUT")" "1"
    report "$1-step5-read" "$(grep -cF "migration verified — state.db now at v$schema" "$OUT")" "1"
    report "$1-no-sentinel-left" "$(ls -A "$H/.config/agent-director" | grep '^migrate-authorized')" ""
}

# An upgrade of the genuine preceding schema whose user_version reads each
# meet a briefly held store lock reads the right versions, before and after
# the migrating open (b.ady).
older_store locked-store
locking_sqlite3 "$db"
PATH_PREFIX="$ROOT/locking"
run_install 0 '*' --from-release v0.11.0-fake --no-symlink
PATH_PREFIX=""
report locked-store-reads "$(sed 's/ [0-9]*$//' "$ROOT/locks.log" | paste -sd,)" "held,held"
# Each read started with the lock held for about 1 s more, so one that returned
# in under 0.5 s never waited for it.
echo "  info  locked-store read times (ms): $(awk '{print $NF}' "$ROOT/locks.log" | paste -sd,)"
report locked-store-reads-waited "$(awk '{print ($NF >= 500 ? "waited" : "returned after " $NF " ms")}' "$ROOT/locks.log" | paste -sd,)" "waited,waited"
report_upgraded locked-store

# The sandbox user's ~/.sqliterc: sqlite3 looks for it in the passwd home
# before $HOME, so no test HOME hides it (b.hk7).
pw_home="$(getent passwd "$(id -u)" | cut -d: -f6)"
[[ -n "$pw_home" ]] || die "uid $(id -u) has no passwd entry, or one with no home directory (getent passwd); the ~/.sqliterc checks need the passwd home sqlite3 reads"
PW_SQLITERC="$pw_home/.sqliterc"
SQLITERC_OURS=""

# sqliterc_on: under the lock readme_store_id_test.go also takes, write
# PW_SQLITERC so that it runs $AGENT_DIRECTOR_TEST_SQLITERC; a sqlite3 started
# without that variable (in the test packages running beside this one) sees no
# change. Never replaces a file already there. sqliterc_off undoes it.
sqliterc_on() {
    exec {SQLITERC_LOCK}>>"${TMPDIR:-/tmp}/agent-director-sqliterc.lock" && flock "$SQLITERC_LOCK" \
        || die "lock ${TMPDIR:-/tmp}/agent-director-sqliterc.lock"
    (set -o noclobber; cat >"$PW_SQLITERC") <<'EOF' || die "cannot create $PW_SQLITERC (it exists, which this never replaces, or cannot be written; reason above)"
.read '|printf "%s\n" "$AGENT_DIRECTOR_TEST_SQLITERC"'
EOF
    SQLITERC_OURS=1
}
sqliterc_off() {
    rm -f "$PW_SQLITERC"
    SQLITERC_OURS=""
    exec {SQLITERC_LOCK}>&-
}

# An upgrade under a ~/.sqliterc that changes what sqlite3 prints reads the
# right versions, before and after the migrating open (b.hk7). <bare> is what
# a plain sqlite3 read prints under it (V the version), showing it applies.
for spec in '.headers on|user_version,V' '.mode json|[{"user_version":V}]'; do
    rc="${spec%%|*}" bare="${spec#*|}"
    name="${rc#.}" && name="sqliterc-${name// /-}"
    older_store "$name"
    sqliterc_on
    SQLITERC="$rc"
    report "$name-bare-read" "$(AGENT_DIRECTOR_TEST_SQLITERC="$rc" sqlite3 "$db" 'PRAGMA user_version;' | paste -sd,)" \
        "${bare//V/$PRE_CUTOVER_SCHEMA}"
    run_install 0 '*' --from-release v0.11.0-fake --no-symlink
    SQLITERC=""
    sqliterc_off
    report_upgraded "$name"
done

# report_clean_run <name>: the last run printed state.db's schema version as
# v<schema>, no "Permission denied", and left no temp file (b.7j2).
report_clean_run() {
    report "$1-schema-shown" "$(grep -c "^  state.db: .* (schema v$schema)\$" "$OUT")" "1"
    report "$1-permission-denied" "$(grep -c "Permission denied" "$ERR")" "0"
    report "$1-no-temp-left" "$(compgen -G "$ROOT/tmp/agent-director*")" ""
}

# Under a umask that takes away the owner's own bits, a fresh --from-release
# install and an upgrade that migrates both succeed: the downloads land, and
# steps 2 and 5 read state.db's version (b.7j2).
for mask in 0777 0222; do
    older_store "umask-$mask-upgrade"
    UMASK="$mask"
    run_install 0 '*' --binary "$BIN" --admin-binary "$ADMIN" --no-symlink
    UMASK=""
    report_upgraded "umask-$mask-upgrade"
    report "umask-$mask-upgrade-user-version" "$(sqlite3 -batch -init /dev/null "$db" 'PRAGMA user_version;')" "$schema"
    report_clean_run "umask-$mask-upgrade"

    new_home "umask-$mask-fresh"
    UMASK="$mask"
    run_install 0 '*' --from-release v0.11.0-fake --no-symlink
    UMASK=""
    report "umask-$mask-fresh-exit-code" "$RC" "0"
    report_installed "umask-$mask-fresh"
    report_clean_run "umask-$mask-fresh"
done

# A hooks-on install with no ~/.claude creates it and settings.json with the
# owner's access under any umask, and group/other bits as the operator's umask
# allows: <umask>:<~/.claude mode>/<settings.json mode> (b.7j2). Only the
# permission bits count: ~/.claude inherits a setgid bit from a setgid TMPDIR.
HOOKS=1
for spec in 0777:700/600 077:700/600 0227:750/640; do
    mask="${spec%%:*}"
    new_home "umask-$mask-hooks"
    UMASK="$mask"
    run_install 0 '*' --binary "$BIN" --admin-binary "$ADMIN" --no-symlink
    UMASK=""
    report "umask-$mask-hooks-exit-code" "$RC" "0"
    report "umask-$mask-hooks-claude-modes" \
        "$(stat -c %a "$H/.claude" "$H/.claude/settings.json" 2>/dev/null | sed 's/^.*\(...\)$/\1/' | paste -sd/)" \
        "${spec#*:}"
done
HOOKS=""

# An upgrade whose step-3 mv cannot move the migration sentinel into place
# stops there, and leaves no sentinel temp file behind (b.hk7).
older_store sentinel-mv-fails
mkdir -p "$ROOT/mv-fails"
cat >"$ROOT/mv-fails/mv" <<EOF
#!/bin/bash
[[ "\${!#}" == */migrate-authorized ]] && { echo "mv: b.hk7 stand-in cannot move to \${!#}" >&2; exit 1; }
exec $(type -P mv) "\$@"
EOF
chmod 0755 "$ROOT/mv-fails/mv"
PATH_PREFIX="$ROOT/mv-fails"
run_install 0 '*' --from-release v0.11.0-fake --no-symlink
PATH_PREFIX=""
report sentinel-mv-fails-stopped-at-mv "$RC $(grep -c "b.hk7 stand-in" "$ERR")" "1 1"
report sentinel-mv-fails-nothing-left "$(ls -A "$H/.config/agent-director" | grep '^migrate-authorized')" ""

# A sentinel left beside the store from before that the step-3 probe does not
# consume (b.dzw): at a v0 store (created, not migrated), a current one (never
# read) and, not matching, an older one (the probe refuses; step 3 writes its
# own). Step 3 and step 5 read as with no sentinel.
for name in v0 current older-mismatched; do
    older_store "leftover-sentinel-$name"
    sentinel="$H/.config/agent-director/migrate-authorized" from=$PRE_CUTOVER_SCHEMA left=migrate-authorized
    lines="  schema  : state.db at v$schema; no migration authorization needed"
    case "$name" in
        v0)
            rm -f "$db"* && : >"$db"
            lines="  schema  : state.db at v0; no migration authorization needed" ;;
        current)
            rm -f "$db" "$db-wal" "$db-shm"
            cp -p "$ROOT/current-fixture.db" "$db" || die "restore genuine current store" ;;
        older-mismatched)
            from=$((PRE_CUTOVER_SCHEMA - 1)) left=""
            lines="  schema  : authorized migration v$PRE_CUTOVER_SCHEMA→v$schema (sentinel $sentinel)|  schema  : migration verified — state.db now at v$schema" ;;
    esac
    printf '{"from": %d, "to": %d}\n' "$from" "$schema" >"$sentinel"
    run_install 0 '*' --from-release v0.11.0-fake --no-symlink
    report "leftover-sentinel-$name-exit-code" "$RC" "0"
    report "leftover-sentinel-$name-schema-lines" "$(grep '^  schema  : ' "$OUT" | paste -sd'|')" "$lines"
    report "leftover-sentinel-$name-user-version" "$(sqlite3 -batch -init /dev/null "$db" 'PRAGMA user_version;')" "$schema"
    report "leftover-sentinel-$name-sentinel" "$(ls -A "$H/.config/agent-director" | grep '^migrate-authorized')" "$left"
done

# with_config <content>: H's ~/.config/agent-director/config.toml holds <content>
# (printf %b).
with_config() {
    mkdir -p "$H/.config/agent-director"
    printf '%b\n' "$1" >"$H/.config/agent-director/config.toml"
}

# local_install: install BIN and ADMIN under H; sets RC.
local_install() { run_install 0 '*' --binary "$BIN" --admin-binary "$ADMIN" --no-symlink "$@"; }

# db_path_upgrade <name> <db> <shown> <dir>: under H's config, a fresh install
# then an upgrade from the genuine preceding schema; <db> is the store install.sh
# must read, authorize and verify (b.2io), <shown> how its messages name it
# ("state.db" for the default, otherwise its path) and <dir> the clean directory
# whose migrate-authorized authorizes it. Only a store outside the default
# prints a "store" pre-flight line, and no other state.db appears.
db_path_upgrade() {
    local name="$1" db="$2" shown="$3" dir="$4" v store_line="" default="$H/.config/agent-director/state.db"
    [[ "$shown" == state.db ]] || store_line="  store   : $db ([store] db_path in $H/.config/agent-director/config.toml)"
    local_install
    report "$name-fresh-exit-code" "$RC" "0"
    report "$name-fresh-store-line" "$(grep '^  store   : ' "$OUT")" "$store_line"
    report "$name-fresh-create-read" "$(grep -cxF "  schema  : no existing $shown — fresh create on first open" "$OUT")" "1"
    v="$(sqlite3 -batch -init /dev/null "$db" 'PRAGMA user_version;')"
    report "$name-fresh-read" "$(grep '^  state\.db: ' "$OUT" | sed 's/^  state\.db: [0-7]* at //')" "$db (schema v$v)"
    pre_cutover_store "$db" "$v"
    local_install
    report "$name-upgrade-exit-code" "$RC" "0"
    report "$name-upgrade-store-line" "$(grep '^  store   : ' "$OUT")" "$store_line"
    report "$name-upgrade-sentinel-beside-db" \
        "$(grep -cxF "  schema  : authorized migration v$PRE_CUTOVER_SCHEMA→v$v (sentinel $dir/migrate-authorized)" "$OUT")" "1"
    report "$name-upgrade-verified" "$(grep -cxF "  schema  : migration verified — $shown now at v$v" "$OUT")" "1"
    report "$name-upgrade-user-version" "$(sqlite3 -batch -init /dev/null "$db" 'PRAGMA user_version;')" "$v"
    report "$name-upgrade-sentinel-consumed" "$(compgen -G "$dir/migrate-authorized*"; compgen -G "$H/.config/agent-director/migrate-authorized*")" ""
    if [[ "$db" -ef "$default" ]]; then
        report "$name-store-is-default" "$(compgen -G "$H/.config/agent-director/*.db")" "$default"
    else
        report "$name-no-default-store" "$(compgen -G "$default*")" ""
    fi
}

# [store] db_path moves the store out of ~/.config/agent-director (b.2io): written
# with ~/, as an absolute path that is not clean (used as written, as the
# binary does), or relative to ~/.config/agent-director; each installs fresh and
# then upgrades with a migration authorized beside that store.
new_home db-path-tilde
with_config '[store]\ndb_path = "~/custom/agents.db"'
db_path_upgrade db-path-tilde "$H/custom/agents.db" "$H/custom/agents.db" "$H/custom"
new_home db-path-absolute
with_config "[store]\ndb_path = '$H//custom/./agents.db' # moved"
db_path_upgrade db-path-absolute "$H//custom/./agents.db" "$H//custom/./agents.db" "$H/custom"
new_home db-path-relative
with_config '[defaults]\nrelay_mode = "off"\n\n[store]\ndb_path = "../../custom/agents.db"'
db_path_upgrade db-path-relative "$H/custom/agents.db" "$H/custom/agents.db" "$H/custom"
# The default store reads, and is named, as before, with no config, an empty
# db_path or one that cleans to the default.
for spec in "none|" 'empty|[store]\ndb_path = ""' 'unclean|[store]\ndb_path = "~/.config/agent-director/./state.db"'; do
    new_home "db-path-default-${spec%%|*}"
    [[ "${spec%%|*}" == none ]] || with_config "${spec#*|}"
    db_path_upgrade "db-path-default-${spec%%|*}" "$H/.config/agent-director/state.db" state.db "$H/.config/agent-director"
done

# A stale default state.db beside the db_path store (b.2io): the upgrade
# migrates the db_path store and verifies it, and leaves state.db alone.
new_home db-path-stale-default
with_config '[store]\ndb_path = "real.db"'
local_install
report db-path-stale-default-first-install-exit-code "$RC" "0"
real="$H/.config/agent-director/real.db" stale="$H/.config/agent-director/state.db"
v="$(sqlite3 -batch -init /dev/null "$real" 'PRAGMA user_version;')"
pre_cutover_store "$real" "$v"
sqlite3 -batch -init /dev/null "$stale" "CREATE TABLE stale (x); PRAGMA user_version = $((v - 1));"
stale_sum="$(sha256sum "$stale")"
local_install
report db-path-stale-default-exit-code "$RC" "0"
report db-path-stale-default-no-false-failure "$(grep -c "FAILED" "$ERR")" "0"
report db-path-stale-default-verified "$(grep -cxF "  schema  : migration verified — $real now at v$v" "$OUT")" "1"
report db-path-stale-default-real-version "$(sqlite3 -batch -init /dev/null "$real" 'PRAGMA user_version;')" "$v"
report db-path-stale-default-stale-untouched "$(sha256sum "$stale")" "$stale_sum"
report db-path-stale-default-sentinel-consumed "$(compgen -G "$H/.config/agent-director/migrate-authorized*")" ""

# A sqlite3 in $ROOT/timeout-log that logs the value of each -cmd it is given
# to $ROOT/timeouts.log, then runs the real one (b.c7f).
mkdir -p "$ROOT/timeout-log"
{
    printf '#!/bin/bash\nSQLITE=%q LOG=%q\n' "$(type -P sqlite3)" "$ROOT/timeouts.log"
    cat <<'EOF'
[[ "${!#}" == 'PRAGMA user_version;' ]] || exec "$SQLITE" "$@"
prev=""
for a; do [[ "$prev" == -cmd ]] && printf '%s\n' "$a" >>"$LOG"; prev="$a"; done
exec "$SQLITE" "$@"
EOF
} >"$ROOT/timeout-log/sqlite3"
chmod 0755 "$ROOT/timeout-log/sqlite3"

# [store] busy_timeout_ms (b.c7f): preflight and both runtime version reads wait as
# long as agent-director's store connections do: the configured busy timeout,
# or the default for no key or 0. Per case <name>|<config>|<ms>.
while IFS='|' read -r -u 3 name config ms; do
    name="busy-timeout-$name"
    older_store "$name"
    [[ -z "$config" ]] || with_config "$config"
    : >"$ROOT/timeouts.log"
    PATH_PREFIX="$ROOT/timeout-log"
    local_install
    PATH_PREFIX=""
    report_upgraded "$name"
    report "$name-read-timeouts" "$(paste -sd, "$ROOT/timeouts.log")" ".timeout $ms,.timeout $ms,.timeout $ms"
done 3<<'EOF'
none||10000
zero|[store]\nbusy_timeout_ms = 0|10000
set|[store]\nbusy_timeout_ms = 1_234 # ms|1234
crlf-beside-db-path|[store]\r\ndb_path = "~/.config/agent-director/state.db"\r\nbusy_timeout_ms = 2500\r|2500
EOF

# The step-2 runtime read gives up on a held lock with busy_timeout_ms = 1
# (b.c7f). Stage the store past preflight: the agent-rename gate shares that
# budget as a whole-snapshot deadline (b.ubd).
older_store busy-timeout-short-locked
with_config '[store]\nbusy_timeout_ms = 1'
short_locked_store="$(mktemp -d "$ROOT/short-locked-store.XXXXXX")" || die "stage short-timeout store"
for suffix in '' -wal -shm; do
    if [[ -e "$db$suffix" ]]; then
        mv "$db$suffix" "$short_locked_store/state.db$suffix" || die "stage $db$suffix"
    fi
done
rm -f "$ROOT/locks.log"
locking_sqlite3 "$db"
{
    printf '#!/bin/bash\nMV=%q STAGED=%q DB=%q TARGET=%q\n' \
        "$(type -P mv)" "$short_locked_store" "$db" "$H/.config/agent-director/admin/agent-director-admin"
    cat <<'EOF'
"$MV" "$@" || exit "$?"
if [[ "$#" -eq 2 && "$1" == "$TARGET".tmp.* && "$2" == "$TARGET" && ! -e "$STAGED/restored" ]]; then
    for suffix in '' -wal -shm; do
        if [[ -e "$STAGED/state.db$suffix" ]]; then
            "$MV" "$STAGED/state.db$suffix" "$DB$suffix" || exit "$?"
        fi
    done
    : >"$STAGED/restored"
fi
EOF
} >"$ROOT/locking/mv"
chmod 0755 "$ROOT/locking/mv"
PATH_PREFIX="$ROOT/locking"
local_install
PATH_PREFIX=""
report busy-timeout-short-locked-exit-code "$RC" "5"
report busy-timeout-short-locked-first-stderr-line "$(head -n 1 "$ERR")" "install.sh: reading state.db's schema version FAILED"
report busy-timeout-short-locked-reads "$(sed 's/ [0-9]*$//' "$ROOT/locks.log" | paste -sd,)" "held"
report busy-timeout-short-locked-step2-failure "$(grep -cxF '  failed, so the install could not tell whether state.db needs a migration.' "$ERR")" "1"
report busy-timeout-short-locked-no-migration-authorized "$(grep -cxF '  No migration was authorized.' "$ERR")" "1"
report busy-timeout-short-locked-no-gate-failure "$(grep -cxF '  failed, so the install could not tell whether config.toml and the templates need the agent-rename migration.' "$ERR")" "0"
report busy-timeout-short-locked-preflight-ok "$(grep -cxF 'install.sh: pre-flight OK' "$OUT")" "1"
report busy-timeout-short-locked-store-restored "$(test -f "$short_locked_store/restored" && echo yes)" "yes"
report busy-timeout-short-locked-nothing-authorized "$(ls -A "$H/.config/agent-director" | grep '^migrate-authorized')" ""
# The stand-in has reaped its holder; the refused read changed no schema.
report busy-timeout-short-locked-user-version "$(sqlite3 -batch -init /dev/null -cmd '.timeout 5000' "$db" 'PRAGMA user_version;')" "$PRE_CUTOVER_SCHEMA"

# snap: every path under H with its type, mode, size, mtime and link target,
# and every file's sha256.
snap() {
    (cd "$H" && find . -printf '%p %y %m %s %T@ %l\n' | sort && find . -type f -exec sha256sum {} + | sort)
}

# preflight_refused <name> <config> <line> [<first stderr line>]: install.sh
# (hooks on, --keep-prior) under H's <config> stops in pre-flight with exit 5,
# that refusal (the db_path reader's when not given) first on stderr, naming
# the config file and its line <line>, and leaves H and TMPDIR as they were
# (b.2io, b.whe).
preflight_refused() {
    local name="$1" before
    with_config "$2"
    before="$(snap)"
    HOOKS=1
    local_install --keep-prior
    HOOKS=""
    report "$name-exit-code" "$RC" "5"
    report "$name-first-stderr-line" "$(head -n 1 "$ERR")" \
        "${4:-install.sh: cannot tell which store database agent-director opens; refusing to install.}"
    report "$name-names-config" "$(grep -cxF "  config  : $H/.config/agent-director/config.toml" "$ERR")" "1"
    report "$name-names-line" "$(grep -cxF "  line $3" "$ERR")" "1"
    report "$name-no-pre-flight-ok" "$(grep -c "pre-flight OK" "$OUT")" "0"
    report "$name-home-unchanged" "$(diff <(echo "$before") <(snap) >/dev/null && echo same)" "same"
    report "$name-no-temp-left" "$(compgen -G "$ROOT/tmp/agent-director*")" ""
}

# A db_path install.sh cannot read stops the install before anything on disk
# changes: on a fresh HOME, and over an installed store (b.2io).
new_home db-path-refused-fresh
preflight_refused db-path-refused-fresh '[store]\ndb_path = "C:\\\\agents\\\\state.db"' '2  : db_path = "C:\\agents\\state.db"'
new_home db-path-refused-installed
local_install
report db-path-refused-installed-first-install-exit-code "$RC" "0"
# This store-resolution refusal belongs to exempt installation. Keep the
# installed DB/config while explicit teardown removes versioned evidence.
exempt_teardown
preflight_refused db-path-refused-installed '[defaults]\nrelay_mode = "off"\n[Store]\ndb_path = "/elsewhere/agents.db"' '3  : [Store]'

# shown <file>: <file>'s bytes on one line, as cat -A shows them (^M a CR,
# M-oM-;M-? a UTF-8 BOM, $ a line end), its lines joined by |.
shown() { cat -A "$1" | paste -sd'|'; }

# ad_list: H's installed agent-director list; prints 0, or its exit code and
# output.
ad_list() {
    local out rc
    out="$(env -i HOME="$H" PATH="$FAKES:$PATH" TMPDIR="$ROOT/tmp" "$H/.config/agent-director/bin/agent-director" list 2>&1)"
    rc=$?
    if [[ "$rc" -eq 0 ]]; then echo 0; else echo "$rc $out"; fi
}

# A hooks-on install merges inject_help_hook = true into the [defaults] table
# however its header is spelled, in any letter case, and uninstall.sh takes it
# out again (b.onv, b.hhk). Per case <name>|<config>|<merged>|<uninstalled>
# (printf %b, a newline added): two installs both leave <merged>,
# agent-director list loads it, and uninstall.sh leaves <uninstalled> (<config>
# when empty, an empty line when -).
UNINSTALL_SH="${REPO_ROOT}/skills/install-agent-director/uninstall.sh"
HOOKS=1
while IFS='|' read -r -u 3 name config merged uninstalled; do
    name="merge-$name"
    new_home "$name"
    with_config "$config"
    cfg="$H/.config/agent-director/config.toml"
    local_install
    rc="$RC" first="$(shown "$cfg")"
    local_install
    want="$(shown <(printf '%b\n' "$merged"))"
    report "$name-exit-codes" "$rc $RC" "0 0"
    report "$name-config" "$first" "$want"
    report "$name-config-reinstalled" "$(shown "$cfg")" "$want"
    report "$name-list" "$(ad_list)" "0"
    env -i HOME="$H" PATH="$FAKES:$PATH" INSTALL_SH_TEST_CRONTAB="$ROOT/no-such-crontab" INSTALL_SH_TEST_SYSTEMCTL="$ROOT/no-such-systemctl" \
        bash "$UNINSTALL_SH" >"$OUT" 2>"$ERR"
    report "$name-uninstall-exit-code" "$?" "0"
    left="${uninstalled:-$config}"
    [[ "$uninstalled" == - ]] && left=""
    report "$name-config-uninstalled" "$(shown "$cfg")" "$(shown <(printf '%b\n' "$left"))"
done 3<<'EOF'
spaced|[ defaults ]\nrelay_mode = "off"|[ defaults ]\nrelay_mode = "off"\ninject_help_hook = true|
comment|[defaults] # mine\nrelay_mode = "off"|[defaults] # mine\nrelay_mode = "off"\ninject_help_hook = true|
indented-key-false|\t [defaults]\t# mine\ninject_help_hook = false\nrelay_mode = "off"|\t [defaults]\t# mine\ninject_help_hook = true\nrelay_mode = "off"|\t [defaults]\t# mine\nrelay_mode = "off"
then-table|[ defaults ] # c\n[relay]\npoll_base_ms = 100|[ defaults ] # c\ninject_help_hook = true\n[relay]\npoll_base_ms = 100|
then-indented-table|[defaults]\nrelay_mode = "off"\n  [relay]\n  poll_base_ms = 100|[defaults]\nrelay_mode = "off"\ninject_help_hook = true\n  [relay]\n  poll_base_ms = 100|
bom|\xef\xbb\xbf[defaults]\nrelay_mode = "off"|\xef\xbb\xbf[defaults]\nrelay_mode = "off"\ninject_help_hook = true|
crlf|[ defaults ]\r\nrelay_mode = "off"\r|[ defaults ]\r\nrelay_mode = "off"\r\ninject_help_hook = true\r|
exact|[defaults]\nrelay_mode = "off"|[defaults]\nrelay_mode = "off"\ninject_help_hook = true|
no-defaults|[defaultsx]\nrelay_mode = "off"|[defaultsx]\nrelay_mode = "off"\n\n[defaults]\ninject_help_hook = true|
key-in-other-table|[defaultsx]\nINJECT_HELP_HOOK = false\nrelay_mode = "off"|[defaultsx]\nINJECT_HELP_HOOK = false\nrelay_mode = "off"\n\n[defaults]\ninject_help_hook = true|
defaults-key-elsewhere|# defaults = { relay_mode = "on" }\ndefaults_x = 1\n[relay]\ndefaults = 1|# defaults = { relay_mode = "on" }\ndefaults_x = 1\n[relay]\ndefaults = 1\n\n[defaults]\ninject_help_hook = true|
case-header|[Defaults]\ninject_help_hook = false|[Defaults]\ninject_help_hook = true|-
case-key|[defaults]\nINJECT_HELP_HOOK = false|[defaults]\ninject_help_hook = true|-
case-header-no-key|[Defaults]\nrelay_mode = "off"\n[relay]\npoll_base_ms = 100|[Defaults]\nrelay_mode = "off"\ninject_help_hook = true\n[relay]\npoll_base_ms = 100|
case-first-table|[ DEFAULTS ] # mine\nrelay_mode = "off"\n[defaults]\nexpire_retention_days = 7|[ DEFAULTS ] # mine\nrelay_mode = "off"\ninject_help_hook = true\n[defaults]\nexpire_retention_days = 7|
case-key-in-later-table|[Defaults]\nrelay_mode = "off"\n[relay]\npoll_base_ms = 100\n[defaults]\nInject_Help_Hook = false|[Defaults]\nrelay_mode = "off"\n[relay]\npoll_base_ms = 100\n[defaults]\ninject_help_hook = true|[Defaults]\nrelay_mode = "off"\n[relay]\npoll_base_ms = 100
case-longer-key|[Defaults]\nINJECT_HELP_HOOKS = 1|[Defaults]\nINJECT_HELP_HOOKS = 1\ninject_help_hook = true|
b33h-key-comment|[defaults]\n  INJECT_HELP_HOOK = false # mine\nrelay_mode = "off"|[defaults]\n  inject_help_hook = true # mine\nrelay_mode = "off"|[defaults]\nrelay_mode = "off"
b33h-crlf-rewrite|[defaults]\r\ninject_help_hook = false\r\nrelay_mode = "off"\r|[defaults]\r\ninject_help_hook = true\r\nrelay_mode = "off"\r|[defaults]\r\nrelay_mode = "off"\r
b33h-crlf-append|[ defaults ]\r\nrelay_mode = "off"\r|[ defaults ]\r\nrelay_mode = "off"\r\ninject_help_hook = true\r|
b33h-crlf-new-table|[relay]\r\npoll_base_ms = 100\r|[relay]\r\npoll_base_ms = 100\r\n\r\n[defaults]\r\ninject_help_hook = true\r|
b33h-uninstall-comments|[defaults]\n# operator note\ninject_help_hook = false\n# another\n[relay]\npoll_base_ms = 100|[defaults]\n# operator note\ninject_help_hook = true\n# another\n[relay]\npoll_base_ms = 100|[defaults]\n# operator note\n# another\n[relay]\npoll_base_ms = 100
b33h-header-comment|[defaults] # keep me\ninject_help_hook = false|[defaults] # keep me\ninject_help_hook = true|[defaults] # keep me
b33h-comment-only-table|[defaults]\n# only a comment\n[relay]\npoll_base_ms = 100|[defaults]\n# only a comment\ninject_help_hook = true\n[relay]\npoll_base_ms = 100|
EOF
HOOKS=""

# A hooks-on install over a config that sets defaults as a key before any
# header (an inline table, in any letter case, right after a UTF-8 BOM or
# indented after a comment and a blank line, CRLF) stops in pre-flight (exit 5)
# and changes nothing: the [defaults] the merge would add leaves a file
# agent-director refuses (b.whe). The refusal names the line without its BOM
# or CR. Per case <name>|<store>|<config>|<line>: <store> fresh or installed (a
# --no-hooks install first). The plain inline table is J16's first case in
# advice_follow.sh.
while IFS='|' read -r -u 3 name store config line; do
    name="merge-refused-$name"
    new_home "$name"
    if [[ "$store" == installed ]]; then
        local_install
        report "$name-first-install-exit-code" "$RC" "0"
    fi
    preflight_refused "$name" "$config" "$line" \
        "install.sh: cannot merge inject_help_hook = true into config.toml's [defaults] table; refusing to install."
done 3<<'EOF'
bom-crlf|fresh|\xef\xbb\xbfdefaults = { relay_mode = "off" }\r\n[relay]\r\npoll_base_ms = 100\r|1  : defaults = { relay_mode = "off" }
case|installed|Defaults = { inject_help_hook = false }\n[relay]\npoll_base_ms = 100|1  : Defaults = { inject_help_hook = false }
indented-crlf|fresh|# mine\r\n\r\n  defaults={}\r\n[relay]\r\npoll_base_ms = 100\r|3  :   defaults={}
EOF

# With --no-hooks the config is never merged and agent-director loads it, so
# the same config installs and is left as it was (b.whe).
new_home merge-no-hooks-inline
with_config 'defaults = { relay_mode = "off" }\n[relay]\npoll_base_ms = 100'
cfg="$H/.config/agent-director/config.toml"
before="$(shown "$cfg")"
local_install
report merge-no-hooks-inline-exit-code "$RC" "0"
report merge-no-hooks-inline-config "$(shown "$cfg")" "$before"
report merge-no-hooks-inline-no-backup "$(compgen -G "$cfg.*")" ""
report merge-no-hooks-inline-list "$(ad_list)" "0"

# Stand-ins for the b.ojn re-installs: an mv that logs "<target name> <mode>"
# of each new settings.json or config.toml it moves into place, a chmod that
# logs "<target name> <mode>" of each of their .new and .bak files before
# changing it (so a settings.json.bak, which b.f3n stopped, shows up), a cp that
# fails on -p or -a as on an NFS home (LP#2087769), and a date that names every
# .bak copy with BAK_STAMP.
KEEP="$ROOT/keep-mode" BAK_STAMP=20260101-000000
mkdir -p "$KEEP"
{
    printf '#!/bin/bash\nMV=%q LOG=%q\n' "$(type -P mv)" "$KEEP/mv.log"
    cat <<'EOF'
t="${!#}"
case "$t" in */settings.json|*/config.toml) echo "${t##*/} $(stat -c %a "${@: -2:1}")" >>"$LOG" ;; esac
exec "$MV" "$@"
EOF
} >"$KEEP/mv"
{
    printf '#!/bin/bash\nCHMOD=%q LOG=%q\n' "$(type -P chmod)" "$KEEP/chmod.log"
    cat <<'EOF'
t="${!#}"
case "$t" in */settings.json.new|*/config.toml.new|*/settings.json.bak.*|*/config.toml.bak.*) echo "${t##*/} $(stat -c %a "$t")" >>"$LOG" ;; esac
exec "$CHMOD" "$@"
EOF
} >"$KEEP/chmod"
{
    printf '#!/bin/bash\nCP=%q\n' "$(type -P cp)"
    cat <<'EOF'
for a; do [[ "$a" =~ ^(-[^-]*[ap]|--preserve|--archive) ]] && { echo "cp: b.ojn stand-in cannot preserve attributes here" >&2; exit 1; }; done
exec "$CP" "$@"
EOF
} >"$KEEP/cp"
{
    printf '#!/bin/bash\nDATE=%q BAK_STAMP=%q\n' "$(type -P date)" "$BAK_STAMP"
    cat <<'EOF'
[[ "$*" == '+%Y%m%d-%H%M%S' ]] && exec echo "$BAK_STAMP"
exec "$DATE" "$@"
EOF
} >"$KEEP/date"
chmod 0755 "$KEEP/mv" "$KEEP/chmod" "$KEEP/cp" "$KEEP/date"

# A hooks-on re-install keeps the modes of the settings.json and config.toml it
# merges into, and gives config.toml's .bak copy the same (b.ojn); each .new is
# 600 and the .bak its original's owner bits until chmod gives it its mode.
# settings.json gets no .bak (b.f3n). Per case
# <name>|<umask>|<config mode>|<settings mode>|<setup>: after a first install,
# both files get unmerged contents at those modes, and a re-install under
# <umask> merges them. <setup> symlink makes both files links to files in
# ~/dotfiles, which the merge writes through, keeping each link (b.nw5);
# leftovers adds 0666 junk at both .new names and config.toml's .bak.BAK_STAMP.
HOOKS=1
while IFS='|' read -r -u 3 name mask cmode smode setup; do
    name="keep-mode-$name"
    new_home "$name"
    local_install
    rc="$RC" cfg="$H/.config/agent-director/config.toml" sj="$H/.claude/settings.json"
    if [[ "$setup" == symlink ]]; then
        mkdir "$H/dotfiles"
        for f in "$cfg" "$sj"; do
            mv "$f" "$H/dotfiles/${f##*/}" && ln -s "$H/dotfiles/${f##*/}" "$f"
        done
    fi
    printf '[defaults]\nrelay_mode = "off"\n' >"$cfg"
    printf '{"theme":"dark"}\n' >"$sj"
    chmod "$cmode" "$cfg" && chmod "$smode" "$sj"
    if [[ "$setup" == leftovers ]]; then
        for f in "$cfg.new" "$cfg.bak.$BAK_STAMP" "$sj.new"; do
            echo junk >"$f" && chmod 0666 "$f"
        done
    fi
    : >"$KEEP/mv.log"
    : >"$KEEP/chmod.log"
    UMASK="$mask" PATH_PREFIX="$KEEP"
    local_install
    UMASK="" PATH_PREFIX=""
    report "$name-exit-codes" "$rc $RC" "0 0"
    report "$name-no-cp-p" "$(grep -c 'b.ojn stand-in' "$ERR")" "0"
    report "$name-modes" "$(stat -L -c %a "$cfg" "$sj" "$cfg.bak.$BAK_STAMP" 2>/dev/null | paste -sd/)" \
        "$cmode/$smode/$cmode"
    report "$name-written-owner-only" "$(sort "$KEEP/chmod.log" | paste -sd,)" \
        "config.toml.bak.$BAK_STAMP ${cmode:0:1}00,config.toml.new 600,settings.json.new 600"
    report "$name-new-file-modes" "$(sort "$KEEP/mv.log" | paste -sd,)" "config.toml $cmode,settings.json $smode"
    report "$name-no-temp-left" "$(compgen -G "$cfg.new"; compgen -G "$sj.new"; compgen -G "$H/dotfiles/*.new")" ""
    report "$name-merged" \
        "$(grep -cx 'inject_help_hook = true' "$cfg") $(jq -c '[.theme, (.hooks.SessionStart | length), (.hooks.SessionEnd | length)]' "$sj" 2>&1)" \
        '1 ["dark",1,1]'
    report "$name-backups" "$(cat "$cfg.bak.$BAK_STAMP" 2>&1 | paste -sd'|')" '[defaults]|relay_mode = "off"'
    if [[ "$setup" == symlink ]]; then
        report "$name-links-kept" "$(readlink "$cfg" "$sj" | paste -sd,)" "$H/dotfiles/config.toml,$H/dotfiles/settings.json"
    fi
done 3<<'EOF'
private|022|600|600|
group|022|640|660|
read-only|000|400|400|
symlink|022|600|600|symlink
leftovers|022|600|600|leftovers
EOF

# A hooks-on install writes through a settings.json and config.toml at the end
# of a chain of two relative links, the first through .., keeping every link as
# it was (b.nw5).
new_home link-chain
cfg="$H/.config/agent-director/config.toml" sj="$H/.claude/settings.json"
mkdir -p "$H/.config/agent-director" "$H/.claude" "$H/dotfiles/real"
printf '[defaults]\nrelay_mode = "off"\n' >"$H/dotfiles/real/config.toml"
printf '{"theme":"dark"}\n' >"$H/dotfiles/real/settings.json"
up=../..
for f in "$cfg" "$sj"; do
    ln -s "real/${f##*/}" "$H/dotfiles/${f##*/}" && ln -s "$up/dotfiles/${f##*/}" "$f"
    up=..
done
local_install
report link-chain-exit-code "$RC" "0"
report link-chain-links-kept "$(readlink "$cfg" "$H/dotfiles/config.toml" "$sj" "$H/dotfiles/settings.json" | paste -sd,)" \
    "../../dotfiles/config.toml,real/config.toml,../dotfiles/settings.json,real/settings.json"
report link-chain-merged \
    "$(grep -cx 'inject_help_hook = true' "$H/dotfiles/real/config.toml") $(jq -c '[.theme, (.hooks.SessionStart | length), (.hooks.SessionEnd | length)]' "$H/dotfiles/real/settings.json" 2>&1)" \
    '1 ["dark",1,1]'
report link-chain-no-temp-left \
    "$(compgen -G "$cfg.new"; compgen -G "$sj.new"; compgen -G "$H/dotfiles/*.new"; compgen -G "$H/dotfiles/real/*.new")" ""

# A dangling settings.json link gets the file it names created, holding the
# hooks, and is kept (b.nw5).
new_home link-dangling
sj="$H/.claude/settings.json"
mkdir -p "$H/.claude" "$H/dotfiles"
ln -s "$H/dotfiles/settings.json" "$sj"
local_install
report link-dangling-exit-code "$RC" "0"
report link-dangling-link-kept "$(readlink "$sj")" "$H/dotfiles/settings.json"
report link-dangling-merged "$(jq -c '[(.hooks.SessionStart | length), (.hooks.SessionEnd | length)]' "$H/dotfiles/settings.json" 2>&1)" '[1,1]'

# A settings.json (exit 4) or config.toml (exit 5, ErrConfigMalformed) link the
# merge cannot write through stops the install in pre-flight, naming the link,
# its target and why, and leaves H as it was: nothing installed, no state.db, no
# other file created and every link as it was (b.nw5). Per case <file>|<setup>:
# loop, two relative links naming each other; missing-dir, a link into a
# ~/dotfiles that does not exist. read-only is J20's: advice_follow.sh refuses
# a link into a 0555 directory for each file before following its advice.
while IFS='|' read -r -u 3 file setup; do
    name="link-$setup-${file%.*}"
    new_home "$name"
    link="$H/.claude/$file" rc=4 last="  Nothing was installed or changed. Re-run this install after the change." up=..
    if [[ "$file" == config.toml ]]; then
        link="$H/.config/agent-director/$file" rc=5 last="install.sh: err_name=ErrConfigMalformed" up=../..
    fi
    target="$H/dotfiles/$file"
    mkdir -p "${link%/*}"
    # refusal: the refusal's first lines, joined by |; lines: how many.
    refusal="install.sh: cannot merge into $link through its symlink; refusing to install.|  link    : $link" lines=4
    case "$setup" in
        loop)
            mkdir "$H/dotfiles"
            ln -s "$up/dotfiles/$file" "$link" && ln -s "../${link#"$H/"}" "$target"
            refusal+="|  The links loop: following them never reaches a file (more than 40 links)." lines=3 ;;
        missing-dir)
            ln -s "$target" "$link"
            refusal+="|  target  : $target|  There is no directory $H/dotfiles to hold the target (a dotfiles repository not cloned yet, say)." ;;
    esac
    before="$(snap)"
    local_install
    report "$name-exit-code" "$RC" "$rc"
    report "$name-refusal" "$(head -n "$lines" "$ERR" | paste -sd'|')" "$refusal"
    report "$name-last-stderr-line" "$(tail -n 1 "$ERR")" "$last"
    report "$name-no-pre-flight-ok" "$(grep -c "pre-flight OK" "$OUT")" "0"
    report "$name-home-unchanged" "$(diff <(echo "$before") <(snap) | paste -sd'|')" ""
done 3<<'EOF'
settings.json|loop
settings.json|missing-dir
config.toml|loop
config.toml|missing-dir
EOF
HOOKS=""

# With --no-hooks neither file is merged, so neither link is checked: a
# settings.json whose links loop and a config.toml linked into a missing
# directory install, both left as they were (b.nw5).
new_home link-no-hooks
cfg="$H/.config/agent-director/config.toml" sj="$H/.claude/settings.json"
mkdir -p "$H/.config/agent-director" "$H/.claude" "$H/dotfiles"
ln -s ../dotfiles/settings.json "$sj" && ln -s ../.claude/settings.json "$H/dotfiles/settings.json"
ln -s "$H/nowhere/config.toml" "$cfg"
local_install
report link-no-hooks-exit-code "$RC" "0"
report_installed link-no-hooks
report link-no-hooks-links-kept "$(readlink "$sj" "$H/dotfiles/settings.json" "$cfg" | paste -sd,)" \
    "../dotfiles/settings.json,../.claude/settings.json,$H/nowhere/config.toml"
report link-no-hooks-not-checked "$(grep -c 'through its symlink' "$ERR")" "0"

# A hooks-on install over a settings.json holding no JSON document (empty, or
# only whitespace, as touch leaves it) merges it as {}, and one whose
# SessionStart or compact SessionEnd entry holds the help hook in an object,
# which Claude Code never runs, gets a runnable entry beside it (b.zbg). Each
# prints "hooks : injected" and leaves one
# document whose SessionStart (<starts> entries) and compact SessionEnd lists
# each hold the help hook once. Per case <name>|<settings.json> (printf %b,
# @CMD@ the help hook's command)|<starts>.
HOOKS=1
while IFS='|' read -r -u 3 name settings starts; do
    name="settings-$name"
    new_home "$name"
    sj="$H/.claude/settings.json" c="$H/.config/agent-director/bin/agent-director help"
    mkdir -p "$H/.claude"
    printf '%b' "${settings//@CMD@/$c}" >"$sj"
    local_install
    report "$name-exit-code" "$RC" "0"
    report "$name-injected-line" "$(grep -cxF "  hooks   : injected into $sj" "$OUT")" "1"
    report "$name-merged" "$(jq -sc --arg c "$c" '[length, (.[0].hooks.SessionStart | length),
        ([.[0].hooks.SessionStart[] | .hooks | arrays | .[].command] == [$c]),
        ([.[0].hooks.SessionEnd[] | select(.matcher == "compact") | .hooks | arrays | .[].command] == [$c])]' "$sj" 2>&1)" \
        "[1,$starts,true,true]"
done 3<<'EOF'
empty||1
whitespace| \n\t\n|1
entry-hooks-object|{"hooks":{"SessionStart":[{"hooks":{"x":{"type":"command","command":"@CMD@"}}}]}}\n|2
end-entry-hooks-object|{"hooks":{"SessionEnd":[{"matcher":"compact","hooks":{"x":{"type":"command","command":"@CMD@"}}}]}}\n|1
EOF

# A hooks-on install over a settings.json that is not valid JSON, all of it or
# after a first document, stops with exit 4 and says so on its last stderr line,
# prints no "hooks : injected", and leaves the file byte for byte with nothing
# beside it: no .bak, no .new (b.zbg: the document count is what reads it as
# JSON now). Per case <name>|<settings.json> (printf %b).
while IFS='|' read -r -u 3 name settings; do
    name="settings-$name"
    new_home "$name"
    sj="$H/.claude/settings.json"
    mkdir -p "$H/.claude"
    printf '%b' "$settings" >"$sj"
    cp "$sj" "$ROOT/$name.before"
    local_install
    report "$name-exit-code" "$RC" "4"
    report "$name-last-stderr-line" "$(tail -n 1 "$ERR")" "install.sh: ~/.claude/settings.json is not valid JSON"
    report "$name-not-injected" "$(grep -c 'hooks   : injected' "$OUT")" "0"
    report "$name-unchanged" "$(cmp -s "$sj" "$ROOT/$name.before" && echo same)" "same"
    report "$name-nothing-beside" "$(compgen -G "$sj.*")" ""
done 3<<'EOF'
invalid|{\n
invalid-after-document|{"theme":"dark"}\n{\n
EOF
HOOKS=""

# A later no-flag rerun (b.pye) finds the canonical pair, reuses the retained
# build and keeps effective references physically unchanged, without backups.
new_home rerun-no-flags
mkdir -p "$H/.local/bin"
HOOKS=1 PATH_PREFIX="$H/.local/bin"
run_install 0 '*' --from-release v0.11.0-fake
rc="$RC" merged="$(cat "$H/.claude/settings.json" "$H/.config/agent-director/config.toml" | sha256sum)"
bin_ino="$(stat -c %i "$H/.config/agent-director/bin/agent-director")"
admin_ino="$(stat -c %i "$H/.config/agent-director/admin/agent-director-admin")"
run_install 0 '*'
HOOKS="" PATH_PREFIX=""
report rerun-no-flags-exit-codes "$rc $RC" "0 0"
report_installed rerun-no-flags
report rerun-no-flags-permanent-entries-unchanged \
    "$([[ "$(stat -c %i "$H/.config/agent-director/bin/agent-director")" != "$bin_ino" ]] && echo new || echo same) $([[ "$(stat -c %i "$H/.config/agent-director/admin/agent-director-admin")" != "$admin_ino" ]] && echo new || echo same)" "same same"
report rerun-no-flags-merged-unchanged "$(cat "$H/.claude/settings.json" "$H/.config/agent-director/config.toml" | sha256sum)" "$merged"
report rerun-no-flags-backups "$(compgen -G "$H/.config/agent-director/config.toml.bak.*" | wc -l)" "0"
report rerun-no-flags-already-installed "$(cat "$OUT" "$ERR" | grep -c 'already installed')" "0"
run_install 0 '*' --help
report help-exit-code "$RC" "0"
report help-idempotent-steps-run-again \
    "$(tr '\n' ' ' <"$OUT" | grep -cF 'Its steps run again: the binaries are copied again (with --keep-prior, not snapshotted: any earlier .prior files are kept), config.toml and the templates are migrated only while the store is below the rename'"'"'s version (a re-run that crosses the rename again changes nothing already migrated and makes no new copy of it), the store is opened (a state.db already at its target version is not migrated) and, with hooks on, settings.json and config.toml are merged again (no hook is added twice), config.toml after a fresh timestamped .bak.')" "1"
report help-already-installed "$(grep -c 'already installed' "$OUT")" "0"

# b.dut: a literal install path survives both hook shells. Also pin the
# raw-command upgrade, idempotence, uninstall symmetry and --no-hooks advice.
# Keep these in the existing harness so they share its binaries and fixtures.
fake bdut-marker <<'EOF'
#!/bin/sh
: > "$BDUT_MARKER"
EOF
bdut_help_entries() {
    local phase="$1"
    report "$name-$phase-commands" \
        "$(jq -c '[
            [.hooks.SessionStart[].hooks[].command | select(endswith(" help"))],
            [.hooks.SessionEnd[].hooks[].command | select(endswith(" help"))],
            [.hooks.SessionEnd[] | select(.matcher == "compact") | .hooks[].command | select(endswith(" help"))]
        ]' "$sj")" "$(jq -cn --arg c "$quoted" '[[$c],[$c],[$c]]')"
}
HOOKS=1
# read uses spaces as separators; whitespace is deliberately only in Go's
# matrix, since install.sh refuses whitespace in an install path.
# '?' is covered only by internal/spawn/settings_help_quote_test.go: '?' in HOME fails store open (ErrStoreOpen) before hooks matter, a separate defect.
while read -r -u 3 name leaf; do
    name="help-quote-$name"
    new_home "$name"
    H="$H/$leaf"
    mkdir -p "$H/.claude"
    sj="$H/.claude/settings.json"
    printf '%s\n' '{"theme":"dark","hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"printf user-start"}]}],"SessionEnd":[{"matcher":"logout","hooks":[{"type":"command","command":"printf user-end"}]}]}}' >"$sj"
    raw="$H/.config/agent-director/bin/agent-director help"
    if [[ "$name" == help-quote-plain ]]; then
        quoted="$raw"
    else
        # Independent POSIX single-quote oracle, including embedded quotes.
        quoted="'${H//\'/\'\\\'\'}/.config/agent-director/bin/agent-director' help"
    fi
    local_install
    report "$name-install-exit-code" "$RC" "0"
    if [[ "$RC" -ne 0 ]]; then
        printf '%s\n' "$name: install refused; stderr follows:" >&2
        cat "$ERR" >&2
        exit 1
    fi
    bdut_help_entries fresh
    command_text="$(jq -r '[.hooks.SessionStart[].hooks[].command | select(endswith(" help"))][0]' "$sj")"
    want_help="$ROOT/$name.help"
    # env treats even an absolute path containing '=' as an assignment.
    # Pass the literal binary path as a shell positional argument instead.
    env -i HOME="$H" PATH="$FAKES:$PATH" TMPDIR="$ROOT/tmp" \
        sh -c 'exec "$1" help' sh "$H/.config/agent-director/bin/agent-director" >"$want_help" 2>&1
    report "$name-direct-help-exit-code" "$?" "0"
    for shell in sh bash; do
        marker="$ROOT/$name-$shell.injected"
        got_help="$ROOT/$name-$shell.help"
        (cd "$H" && env -i HOME="$H" PATH="$FAKES:$PATH" TMPDIR="$ROOT/tmp" \
            BDUT_VALUE=expanded BDUT_MARKER="$marker" "$shell" -c "$command_text") >"$got_help" 2>&1
        report "$name-$shell-exit-code" "$?" "0"
        report "$name-$shell-output-is-help" "$(cmp -s "$got_help" "$want_help" && echo same || echo differs)" same
        report "$name-$shell-no-injection" "$([[ -e "$marker" ]] && echo injected || echo absent)" absent
    done
    local_install
    report "$name-reinstall-exit-code" "$RC" "0"
    bdut_help_entries reinstall

    # Model an older install's raw shell form without changing unrelated hooks.
    jq --arg raw "$raw" '(.hooks[][].hooks[].command) |=
        (if endswith(" help") then $raw else . end)' "$sj" >"$sj.new" && mv "$sj.new" "$sj"
    local_install
    report "$name-upgrade-raw-exit-code" "$RC" "0"
    bdut_help_entries upgrade-raw

    # Leave both spellings for uninstall, including when they differ. The
    # quoted entries are seeded explicitly so cleanup is tested even on red.
    jq --arg raw "$raw" --arg quoted "$quoted" '
        (.hooks[][].hooks[].command) |= (if endswith(" help") then $quoted else . end)
        | .hooks.SessionStart += [{hooks:[{type:"command",command:$raw}]}]
        | .hooks.SessionEnd += [{matcher:"compact",hooks:[{type:"command",command:$raw}]}]
    ' "$sj" >"$sj.new" && mv "$sj.new" "$sj"
    env -i HOME="$H" PATH="$FAKES:$PATH" TMPDIR="$ROOT/tmp" \
        INSTALL_SH_TEST_CRONTAB="$ROOT/no-such-crontab" INSTALL_SH_TEST_SYSTEMCTL="$ROOT/no-such-systemctl" \
        bash "$UNINSTALL_SH" >"$OUT" 2>"$ERR"
    report "$name-uninstall-exit-code" "$?" "0"
    report "$name-uninstall-keeps-only-user-settings" \
        "$(jq -c '[.theme,[.hooks.SessionStart[].hooks[].command],[.hooks.SessionEnd[] | [.matcher,.hooks[].command]]]' "$sj")" \
        '["dark",["printf user-start"],[["logout","printf user-end"]]]'

    # Trigger the symlink refusal and follow its --no-hooks alternative.
    mv "$sj" "$sj.saved"
    ln -s "$H/missing-dotfiles/settings.json" "$sj"
    local_install
    report "$name-advice-refusal-exit-code" "$RC" "4"
    report "$name-advice-names-quoted-command" \
        "$(grep -cxF "  \"$quoted\"; in config.toml," "$ERR")" "1"
    local_install --no-hooks
    report "$name-advice-no-hooks-exit-code" "$RC" "0"
    report "$name-advice-keeps-settings-link" "$(readlink "$sj")" "$H/missing-dotfiles/settings.json"
done 3<<'EOF'
plain plain_@%+=:,-.
dollar h$BDUT_VALUE
single-quote h'q
double-quote h"q
backtick h`bdut-marker`
semicolon h;bdut-marker;#
ampersand h&bdut-marker;#
pipe h|bdut-marker;#
backslash h\q
star h*q
hash h#q
bang h!q
substitution h$(bdut-marker)
bracket h[q]
tilde ~h
less-than h<q
greater-than h>q
EOF

# b.dut: coalesce mixed raw/quoted spellings within and across groups without
# dropping sibling hooks, retained options, or a non-compact SessionEnd group.
name=help-quote-mixed-upgrade
new_home "$name"
H="$H/h'q"
mkdir -p "$H"
local_install
report "$name-first-install-exit-code" "$RC" "0"
sj="$H/.claude/settings.json"
raw="$H/.config/agent-director/bin/agent-director help"
quoted="'${H//\'/\'\\\'\'}/.config/agent-director/bin/agent-director' help"
jq -n --arg raw "$raw" --arg quoted "$quoted" '{
    theme:"mixed-upgrade", permissions:{allow:["Bash(ls:*)"]},
    hooks:{
        SessionStart:[
            {matcher:"startup", label:"keep-start", hooks:[
                {type:"command",command:$raw,timeout:37,async:true},
                {type:"command",command:"printf start-user",timeout:11},
                {type:"command",command:$quoted,timeout:99}]},
            {label:"duplicate-start", hooks:[{type:"command",command:$quoted}]},
            {label:"keep-later-start", hooks:[
                {type:"command",command:$raw},
                {type:"command",command:"printf later-start-user",timeout:13}]}],
        SessionEnd:[
            {matcher:"logout", label:"untouched", hooks:[
                {type:"command",command:$raw,timeout:23},
                {type:"command",command:$quoted,timeout:29},
                {type:"command",command:"printf logout-user"}]},
            {matcher:"compact", label:"keep-end", hooks:[
                {type:"command",command:$raw,timeout:41,async:false},
                {type:"command",command:"printf end-user",timeout:17},
                {type:"command",command:$quoted,timeout:101}]},
            {matcher:"compact", label:"duplicate-end", hooks:[{type:"command",command:$raw}]},
            {matcher:"compact", label:"keep-later-end", hooks:[
                {type:"command",command:$quoted},
                {type:"command",command:"printf later-end-user",timeout:19}]}]
    }
}' >"$sj"
local_install
report "$name-reinstall-exit-code" "$RC" "0"
report "$name-whole-settings" "$(jq -cS . "$sj")" \
    "$(jq -cnS --arg raw "$raw" --arg quoted "$quoted" '{
        theme:"mixed-upgrade", permissions:{allow:["Bash(ls:*)"]},
        hooks:{
            SessionStart:[
                {matcher:"startup", label:"keep-start", hooks:[
                    {type:"command",command:$quoted,timeout:37,async:true},
                    {type:"command",command:"printf start-user",timeout:11}]},
                {label:"keep-later-start", hooks:[{type:"command",command:"printf later-start-user",timeout:13}]}],
            SessionEnd:[
                {matcher:"logout", label:"untouched", hooks:[
                    {type:"command",command:$raw,timeout:23},
                    {type:"command",command:$quoted,timeout:29},
                    {type:"command",command:"printf logout-user"}]},
                {matcher:"compact", label:"keep-end", hooks:[
                    {type:"command",command:$quoted,timeout:41,async:false},
                    {type:"command",command:"printf end-user",timeout:17}]},
                {matcher:"compact", label:"keep-later-end", hooks:[{type:"command",command:"printf later-end-user",timeout:19}]}]
        }
    }')"
HOOKS=""

echo "[b.kym install-sh retry] summary: $pass passed, $fail failed"

if [[ "$fail" -ne 0 ]]; then
    # Dump the last stderr for triage on failure.
    echo "--- last stderr ---" >&2
    cat "$ERR" >&2 || true
    exit 1
fi
exit 0
