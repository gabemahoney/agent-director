#!/usr/bin/env bash
# advice_follow.sh — b.fji literal-follow tests for install.sh's own advice
# (advice inventory J1-J34 and J48, J26 retired, and G8 for the binary's ErrOldLayout). Each test
# triggers one install.sh refusal, checks the advice text word for word, does
# exactly what the text says (re-runs the same command, runs the advised
# command, puts the missing tool on PATH) and checks the promised outcome.
#
# Sandbox only: it builds and runs agent-director binaries. make test-sandbox
# runs it through advice_follow_test.go; alone, run
#   make test-install-sh-advice
# or make sandbox CMD="bash test/install-sh/advice_follow.sh". Every
# install.sh run gets its own HOME under a private temp root, PATH holding only
# a toolbox of links and fakes (fake claude, file when the image lacks it, curl
# that never touches the network, an instant sleep) and `env -i`, so nothing
# can reach the real ~/.config/agent-director.
#
# ADVICE_FOLLOW_ONLY=<extended regex> runs only the tests whose names match.
# ADVICE_FOLLOW_PRIOR_STORE supplies the genuine S-1 DB for J7's migrating
# probe; TestAdviceFollow_J7_MigratedProbeReadRerun prepares it automatically.
# Optional ADVICE_FOLLOW_TS_HELPER names a same-source helper already built in
# the sandbox; otherwise this script builds it once with its other fixtures.
# The guarded J24 regression requires v0.7.8 and v0.11.1 and fails if either
# tag is absent. Other historical move cases (J23-J25, G8) use v0.11.1 and skip
# with the reason when that tag is absent.
#
# Advice that does not work as written is a known-broken test: it is skipped
# unless AGENT_DIRECTOR_RUN_KNOWN_BROKEN_ADVICE=1, which runs it and shows it
# fail.
#
# The tests run install.sh unmodified. A refusal of Linux/x86_64,
# Linux/aarch64 or Darwin/arm64 fails the suite. Other refused hosts print one
# "advice_follow.sh: SKIP: <reason>" line and exit SKIP_RC (77), which
# advice_follow_test.go reports as a skip, never a pass.

set -uo pipefail

if [[ "${AGENT_DIRECTOR_TEST_SANDBOX:-}" != 1 ]]; then
    echo "advice_follow.sh: refusing to run outside the sandbox (AGENT_DIRECTOR_TEST_SANDBOX=1 unset);" \
        "run: make sandbox CMD=\"bash test/install-sh/advice_follow.sh\"" >&2
    exit 1
fi

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HERE/../.." && pwd)"
INSTALL_SRC="$REPO_ROOT/skills/install-agent-director/install.sh"
SQLITE="$(command -v sqlite3)"
ROOT="$(mktemp -d -t ad-advice-install.XXXXXX)"
trap 'chmod -R u+rwX "$ROOT" 2>/dev/null; rm -rf "$ROOT"' EXIT

die() { echo "advice_follow.sh: setup failed: $*" >&2; exit 1; }

# ---- host gate -------------------------------------------------------------

# Ask install.sh itself whether it accepts this host: a fresh HOME under the
# private root and a --binary that does not exist, so on a host it accepts the
# run stops at a later refusal and installs nothing.
SKIP_RC=77
HOST_ARCH="$(uname -s)/$(uname -m)"
mkdir -p "$ROOT/gate-home" "$ROOT/tmp"
gate_err="$(cd "$ROOT" && env -i HOME="$ROOT/gate-home" PATH="$PATH" TMPDIR="$ROOT/tmp" \
    bash "$INSTALL_SRC" --binary "$ROOT/no-such-binary" --no-hooks --no-symlink 2>&1 >/dev/null)"
gate_rc=$?
if [[ "$gate_rc" -eq 2 && "$gate_err" == *"install.sh: unsupported host: $HOST_ARCH."* ]]; then
    case "$HOST_ARCH" in
        Linux/x86_64|Linux/aarch64|Darwin/arm64) die "install.sh refused supported host $HOST_ARCH: $gate_err" ;;
    esac
    echo "advice_follow.sh: SKIP: install.sh refuses $HOST_ARCH hosts; J tests need a supported host"
    printf '%s\n' "$gate_err" | sed 's/^/    /'
    exit "$SKIP_RC"
fi

# The wrong-architecture binary (J4) is the current one with its ELF machine
# field set to the other of the two architectures the sandbox image is built for.
case "$HOST_ARCH" in
    Linux/x86_64) WRONG_MACHINE='\xb7\x00' WRONG_NAME=aarch64 ;; # EM_AARCH64
    Linux/aarch64) WRONG_MACHINE='\x3e\x00' WRONG_NAME=x86-64 ;; # EM_X86_64
    *) echo "advice_follow.sh: unsupported sandbox host $HOST_ARCH (want Linux/x86_64 or Linux/aarch64)" >&2; exit 1 ;;
esac

# ---- binaries -------------------------------------------------------------

mkdir -p "$ROOT/bin" "$ROOT/tmp" "$ROOT/runs" "$ROOT/aside"
# The fake release --from-release installs: from 0.11.0 on, so it ships
# agent-director-admin (b.vqr).
REL_TAG=v0.11.0-fake
BIN="$ROOT/bin/agent-director"
BIN_OLD="$ROOT/bin/agent-director-old"
BIN_NEWER="$ROOT/bin/agent-director-newer"
WRONG_ARCH="$ROOT/bin/agent-director-$WRONG_NAME"
# The operator tool agent-director-admin (b.vqr), built from the same source
# with the same stamps (version and commit), as one build stamps both:
# ADMIN pairs with BIN (and BIN_NEWER, whose stamp is BIN's), ADMIN_OLD with
# BIN_OLD; install.sh installs a pair only when the stamps match and carry a
# commit. ADMIN_OTHER_COMMIT has BIN's version and another commit; NO_VERSION
# is a binary for this host with no version verb; BIN_PLAIN and ADMIN_PLAIN
# are plain `go build`s, stamped commit "unknown".
ADMIN="$ROOT/bin/agent-director-admin"
ADMIN_OLD="$ROOT/bin/agent-director-admin-old"
ADMIN_OTHER_COMMIT="$ROOT/bin/agent-director-admin-other-commit"
NO_VERSION="$ROOT/bin/no-version-verb"
BIN_PLAIN="$ROOT/bin/agent-director-plain"
ADMIN_PLAIN="$ROOT/bin/agent-director-admin-plain"
WRONG_ARCH_ADMIN="$ROOT/bin/agent-director-admin-$WRONG_NAME"
VERSION_PKG=github.com/gabemahoney/agent-director/internal/version
CUR_COMMIT=c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0
OLD_COMMIT=01d01d01d01d01d01d01d01d01d01d01d01d01d0
OTHER_COMMIT=0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e
STAMP="-X $VERSION_PKG.Version=0.0.2-advice -X $VERSION_PKG.Commit=$CUR_COMMIT"
STAMP_OLD="-X $VERSION_PKG.Version=0.0.1-advice-old -X $VERSION_PKG.Commit=$OLD_COMMIT"
STAMP_OTHER="-X $VERSION_PKG.Version=0.0.2-advice -X $VERSION_PKG.Commit=$OTHER_COMMIT"
# These synthetic releases exercise the legacy advice (including repeated
# store migration and .prior rollback), not the versioned-install procedure.
# Preserve that capability boundary explicitly: only their admin command
# registration/help omits the four version commands. Store/restore code stays
# real and current. Decision 14 permits these candidates only without layout
# evidence; staged_* tests cover capable candidates and later installs.
sed -E '/^[[:space:]]*"(version-facts|publish-version|rollback-version|list-versions)":/d' \
    "$REPO_ROOT/cmd/agent-director-admin/main.go" >"$ROOT/legacy-admin-main.go"
cat >"$ROOT/legacy-admin-help.go" <<'EOF'
package adminapi

func init() {
    legacy := make([]Verb, 0, len(Verbs))
    for _, verb := range Verbs {
        switch verb.Name {
        case "version-facts", "publish-version", "rollback-version", "list-versions":
        default:
            legacy = append(legacy, verb)
        }
    }
    Verbs = legacy
}
EOF
jq -n --arg main "$REPO_ROOT/cmd/agent-director-admin/main.go" --arg replacement "$ROOT/legacy-admin-main.go" \
    --arg help "$REPO_ROOT/internal/adminapi/advice_legacy_fixture.go" --arg added "$ROOT/legacy-admin-help.go" \
    '{Replace: {($main): $replacement, ($help): $added}}' >"$ROOT/legacy-admin-overlay.json"
# go_build <ldflags> <out> <package>: CGO_ENABLED=0 go build in the repo.
go_build() {
    local overlay=()
    [[ "$3" != ./cmd/agent-director-admin ]] || overlay=(-overlay "$ROOT/legacy-admin-overlay.json")
    (cd "$REPO_ROOT" && CGO_ENABLED=0 go build "${overlay[@]}" -ldflags "$1" -o "$2" "$3") || die "go build $2"
}
go_build "$STAMP" "$BIN" ./cmd/agent-director
go_build "$STAMP_OLD" "$BIN_OLD" ./cmd/agent-director
cmp -s "$BIN" "$BIN_OLD" && die "old and current binaries are identical"
go_build "$STAMP" "$ADMIN" ./cmd/agent-director-admin
go_build "$STAMP_OLD" "$ADMIN_OLD" ./cmd/agent-director-admin
go_build "$STAMP_OTHER" "$ADMIN_OTHER_COMMIT" ./cmd/agent-director-admin
go_build "" "$BIN_PLAIN" ./cmd/agent-director
go_build "" "$ADMIN_PLAIN" ./cmd/agent-director-admin
TS_HELPER="${ADVICE_FOLLOW_TS_HELPER:-$ROOT/bin/ts-helper}"
if [[ -z "${ADVICE_FOLLOW_TS_HELPER:-}" ]]; then
    go_build "" "$TS_HELPER" ./test/smoke/ts-helper
fi
[[ -x "$TS_HELPER" ]] || die "missing test helper: $TS_HELPER"
cp "$(type -P true)" "$NO_VERSION" || die "copy true(1)"
BIN_SHA="$(sha256sum "$BIN" | cut -d' ' -f1)"
ADMIN_SHA="$(sha256sum "$ADMIN" | cut -d' ' -f1)"
[[ "$BIN_SHA" =~ ^[0-9a-f]{64}$ && "$ADMIN_SHA" =~ ^[0-9a-f]{64}$ ]] || die "sha256sum the release assets"
# A wrong-arch binary as file(1) sees it: the ELF machine field says $WRONG_NAME.
cp "$BIN" "$WRONG_ARCH"
printf "$WRONG_MACHINE" | dd of="$WRONG_ARCH" bs=1 seek=18 conv=notrunc status=none || die "patch e_machine"
cp "$ADMIN" "$WRONG_ARCH_ADMIN"
printf "$WRONG_MACHINE" | dd of="$WRONG_ARCH_ADMIN" bs=1 seek=18 conv=notrunc status=none || die "patch e_machine (admin)"
# BIN_NUL and ADMIN_NUL: BIN and ADMIN with one NUL byte appended (different
# bytes, the same stamps), so either can replace its half of the pair alone (J11).
BIN_NUL="$ROOT/bin/agent-director-nul"
ADMIN_NUL="$ROOT/bin/agent-director-admin-nul"
{ cp "$BIN" "$BIN_NUL" && printf '\0' >>"$BIN_NUL" && cp "$ADMIN" "$ADMIN_NUL" && printf '\0' >>"$ADMIN_NUL"; } \
    || die "NUL-appended binaries"

# SCHEMA is the schema version $BIN writes; BIN_NEWER is the same source with
# one more (store.go swapped in through a build overlay, the tree untouched).
mkdir -p "$ROOT/probe-home"
HOME="$ROOT/probe-home" "$BIN" list >/dev/null || die "probe list"
SCHEMA="$("$SQLITE" -batch -init /dev/null "$ROOT/probe-home/.config/agent-director/state.db" 'PRAGMA user_version;')"
# The genuine pre-cutover fixture remains v15 across later schema hops.
PRE_CUTOVER_SCHEMA=15
[[ "$SCHEMA" =~ ^[0-9]+$ ]] || die "read schema version: $SCHEMA"
sed -E "s/^const schemaVersion = [0-9]+$/const schemaVersion = $((SCHEMA + 1))/" \
    "$REPO_ROOT/internal/store/store.go" >"$ROOT/store-newer.go"
grep -qx "const schemaVersion = $((SCHEMA + 1))" "$ROOT/store-newer.go" || die "no schemaVersion const in store.go"
printf '{"Replace":{"%s":"%s"}}\n' "$REPO_ROOT/internal/store/store.go" "$ROOT/store-newer.go" >"$ROOT/overlay.json"
(cd "$REPO_ROOT" && CGO_ENABLED=0 go build -overlay "$ROOT/overlay.json" -ldflags "$STAMP" -o "$BIN_NEWER" ./cmd/agent-director) \
    || die "go build (newer)"

# FAKE_AD (J17, J22): a binary for this host stamped as ADMIN, so install.sh
# installs it as agent-director; its `list` does what $HOME/fake-list says
# (j17_fake), for the store-open outcomes the real binary does not give.
FAKE_AD="$ROOT/bin/agent-director-fake"
# FAKE_AROUND: its `list` in mode "around" (J22): BIN's own, with
# $HOME/fake-before sourced before it and $HOME/fake-after after it succeeds,
# each once, as a config edit or a cleanup between install.sh's pre-flight
# and its step 5 would.
FAKE_AROUND="$ROOT/fake-list-around.sh"
cat >"$FAKE_AROUND" <<EOF
#!/bin/bash
if [[ -e "\$HOME/fake-before" ]]; then . "\$HOME/fake-before"; rm "\$HOME/fake-before"; fi
"$BIN" "\$@" || exit
if [[ -e "\$HOME/fake-after" ]]; then . "\$HOME/fake-after"; rm "\$HOME/fake-after"; fi
EOF
chmod 0755 "$FAKE_AROUND" || die "chmod $FAKE_AROUND"
mkdir -p "$ROOT/fake-ad"
{ echo "module fakead"; grep -m1 '^go ' "$REPO_ROOT/go.mod"; } >"$ROOT/fake-ad/go.mod" || die "fake go.mod"
cat >"$ROOT/fake-ad/main.go" <<'EOF'
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

var version, commit, around, administrator, noConfigDir string

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		if noConfigDir == "1" {
			fmt.Printf("{\"version\":%q,\"commit\":%q}\n", version, commit)
		} else {
			fmt.Printf("{\"version\":%q,\"commit\":%q,\"config_dir\":\"~/.config/agent-director\"}\n", version, commit)
		}
		return
	}
	mode, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), "fake-list"))
	// The runtime's no-store outcome must not replace admin help/capability
	// responses. All admin commands still delegate to the real legacy admin.
	if administrator == "1" {
		mode = []byte("around")
	}
	switch string(mode) {
	case "ok": // exit 0, no store created
	case "around": // FAKE_AROUND does the list
		err := syscall.Exec(around, append([]string{around}, os.Args[1:]...), os.Environ())
		fmt.Fprintln(os.Stderr, "fake agent-director:", err)
		os.Exit(1)
	case "odd-name":
		fmt.Fprintln(os.Stderr, `{"err_name":"ErrOdd\ninstall.sh: err_name=ErrVersionUnreadable","err_description":"fake"}`)
		os.Exit(1)
	case "other-name": // an err_name install.sh's own remedies do not name
		fmt.Fprintln(os.Stderr, `{"err_name":"ErrSchemaMigrationRequired","err_description":"fake"}`)
		os.Exit(1)
	default: // a Go panic: no error envelope
		fmt.Fprint(os.Stderr, "panic: fake agent-director\n\ngoroutine 1 [running]:\nmain.main()\n")
		os.Exit(2)
	}
}
EOF
(cd "$ROOT/fake-ad" && CGO_ENABLED=0 go build -ldflags "-X main.version=0.0.2-advice -X main.commit=$CUR_COMMIT -X main.around=$FAKE_AROUND" -o "$FAKE_AD" .) \
    || die "go build (fake agent-director)"

# J22's after-open move also surrounds the administrator open now used for
# pre-cutover stores. Delegate to the real administrator, preserving inventory,
# backup and transaction checks; inject the fixture move only after success,
# and never after a snapshot, pre-flight's migrate-journal --check-only or
# its predates probe (migrate-journal --help), none of which opens the store.
FAKE_ADMIN="$ROOT/bin/admin-around"
FAKE_ADMIN_AROUND="$ROOT/fake-admin-around.sh"
cat >"$FAKE_ADMIN_AROUND" <<EOF
#!/bin/bash
"$ADMIN" "\$@" || exit
for arg in "\$@"; do [[ "\$arg" == snapshot-store || "\$arg" == --check-only || "\$arg" == --help ]] && exit 0; done
if [[ -e "\$HOME/fake-after" ]]; then . "\$HOME/fake-after"; rm "\$HOME/fake-after"; fi
EOF
chmod 0755 "$FAKE_ADMIN_AROUND" || die "chmod $FAKE_ADMIN_AROUND"
(cd "$ROOT/fake-ad" && CGO_ENABLED=0 go build -ldflags "-X main.version=0.0.2-advice -X main.commit=$CUR_COMMIT -X main.around=$FAKE_ADMIN_AROUND -X main.administrator=1" -o "$FAKE_ADMIN" .) \
    || die "go build (administrator after-open fixture)"

# ---- install.sh copies ----------------------------------------------------

# install_copy <dest>: install.sh, byte for byte, at dest.
install_copy() {
    mkdir -p "$(dirname "$1")" || die "mkdir for $1"
    cp "$INSTALL_SRC" "$1" || die "copy install.sh to $1"
    # schedule/ beside it, as the skill's directory has it (b.wur).
    rm -rf "$(dirname "$1")/schedule"
    cp -R "$REPO_ROOT/skills/install-agent-director/schedule" "$(dirname "$1")/schedule" || die "copy schedule/ beside $1"
}

# LOOSE: install.sh outside any git checkout, with no bin/ beside it.
LOOSE="$ROOT/loose/skills/install-agent-director/install.sh"
install_copy "$LOOSE"
# TREE: a git checkout of the module (so `make build` and the source-tree
# version check work) with install.sh at its usual place.
TREE="$ROOT/tree"
TREE_SH="$TREE/skills/install-agent-director/install.sh"
mkdir -p "$TREE"
(cd "$REPO_ROOT" && tar -cf - --exclude=pkg/ts-bun-client go.mod go.sum Makefile cmd internal pkg) \
    | tar -xf - -C "$TREE" || die "copy module"
# The Makefile reads the package version when it is parsed.
mkdir -p "$TREE/pkg/ts-bun-client" && cp "$REPO_ROOT/pkg/ts-bun-client/package.json" "$TREE/pkg/ts-bun-client/"
install_copy "$TREE_SH"
git -C "$TREE" init -q && git -C "$TREE" add -A \
    && git -C "$TREE" -c user.name=advice -c user.email=advice@example.invalid -c commit.gpgsign=false \
        commit -qm tree || die "git init tree"
# TREE_PHYS: TREE's physical path, which install.sh's build advice names (b.3qt).
TREE_PHYS="$(cd -P "$TREE" && pwd -P)" || die "resolve $TREE"
# CHECKOUT: the placeholder for the operator's checkout in the build advice of
# an install.sh in none; a test following that advice puts TREE in its place.
CHECKOUT="<path-to-agent-director-checkout>"
# TREE_LINKED: a linked worktree of TREE outside it (its .git a file, b.go9),
# whose path has a space for the build advice to quote (b.3qt); detached, as git
# refuses a branch name with a space. J1 and J5 build in it.
TREE_LINKED="$ROOT/tree linked"
git -C "$TREE" worktree add -q --detach "$TREE_LINKED" || die "git worktree add $TREE_LINKED"

# ---- toolbox: the only PATH install.sh sees --------------------------------

TOOLBOX="$ROOT/toolbox"
mkdir -p "$TOOLBOX"
IFS=: read -r -a path_dirs <<<"$PATH"
for d in "${path_dirs[@]}"; do
    for f in "$d"/*; do
        n="${f##*/}"
        [[ -f "$f" && -x "$f" ]] || continue
        [[ -e "$TOOLBOX/$n" || -L "$TOOLBOX/$n" ]] || ln -s "$f" "$TOOLBOX/$n"
    done
done
rm -f "$TOOLBOX/agent-director" "$TOOLBOX/gh" "$TOOLBOX/claude" "$TOOLBOX/curl" "$TOOLBOX/sleep"

fake() { cat >"$TOOLBOX/$1"; chmod 0755 "$TOOLBOX/$1"; }
fake claude <<'EOF'
#!/bin/bash
printf '%s\n' "$*" >>"$HOME.claude-calls"
echo "0.0.0 (fake claude, b.fji install-sh tests)"
EOF
fake sleep <<'EOF'
#!/bin/bash
exit 0
EOF
# curl: install.sh's download wrapper (-w ... -o) answers FAKE_CURL_STATUS with
# FAKE_CURL_BODY on 200, and for the agent-director-admin asset
# FAKE_CURL_ADMIN_STATUS (FAKE_CURL_STATUS when empty) with
# FAKE_CURL_ADMIN_BODY; J24 can supply the genuine bridge installer and pair
# for their exact pinned URLs. The latest-release API answers FAKE_CURL_API_TAG
# or 404s. Nothing reaches the network.
fake curl <<'EOF'
#!/bin/bash
out="" url="" has_w=0
while [[ $# -gt 0 ]]; do
    case "$1" in
        -o) out="$2"; shift 2 ;;
        -w) has_w=1; shift 2 ;;
        --retry) shift 2 ;;
        -*) shift ;;
        *) url="$1"; shift ;;
    esac
done
if [[ "$url" == https://raw.githubusercontent.com/gabemahoney/agent-director/v0.11.1/skills/install-agent-director/install.sh \
    && -n "${FAKE_CURL_BRIDGE_SCRIPT:-}" ]]; then
    cp "$FAKE_CURL_BRIDGE_SCRIPT" "$out"
    exit $?
fi
if [[ "$has_w" -eq 1 ]]; then
    status="${FAKE_CURL_STATUS:-200}" body="$FAKE_CURL_BODY"
    if [[ "${url##*/}" == agent-director-admin-* ]]; then
        status="${FAKE_CURL_ADMIN_STATUS:-$status}" body="$FAKE_CURL_ADMIN_BODY"
    fi
    if [[ "$url" == https://github.com/gabemahoney/agent-director/releases/download/v0.11.1/* \
        && -n "${FAKE_CURL_BRIDGE_BIN:-}" ]]; then
        body="$FAKE_CURL_BRIDGE_BIN"
        [[ "${url##*/}" != agent-director-admin-* ]] || body="$FAKE_CURL_BRIDGE_ADMIN"
    fi
    if [[ "$status" == 200 ]]; then cp "$body" "$out"; printf 200; exit 0; fi
    : >"$out"; printf '%s' "$status"; exit 22
fi
case "$url" in
    https://api.github.com/*/releases/latest)
        if [[ -n "${FAKE_CURL_API_TAG:-}" ]]; then printf '{"tag_name":"%s"}\n' "$FAKE_CURL_API_TAG"; exit 0; fi
        echo "curl: (22) The requested URL returned error: 404" >&2; exit 22 ;;
esac
echo "fake curl: unexpected call: $url" >&2
exit 7
EOF
if ! command -v file >/dev/null 2>&1; then
    # For an image without file(1), describe the headers as the real tool does.
    fake file <<'EOF'
#!/bin/bash
p="${!#}"
hex() { od -An -tx1 -j "$1" -N "$2" "$p" | tr -d ' \n'; }
case "$(hex 0 4)" in
    7f454c46)
        bits=32; [[ "$(hex 4 1)" == 02 ]] && bits=64
        endian=LSB; [[ "$(hex 5 1)" == 02 ]] && endian=MSB
        machine="$(hex 18 2)"
        [[ "$endian" != MSB ]] || machine="${machine:2:2}${machine:0:2}"
        case "$machine" in 3e00) m=x86-64 ;; b700) m="ARM aarch64" ;; 2800) m=ARM ;; *) m="machine 0x$machine" ;; esac
        echo "ELF ${bits}-bit ${endian} executable, ${m}, version 1 (SYSV), statically linked" ;;
    cffaedfe)
        m=""; [[ "$(hex 4 4)" != 0c000001 ]] || m=" arm64"
        echo "Mach-O 64-bit${m} executable" ;;
    *) echo "data" ;;
esac
EOF
fi
GH_FAKE="$ROOT/gh-fake"
cat >"$GH_FAKE" <<'EOF'
#!/bin/bash
[[ "${1:-} ${2:-}" == "release download" ]] || { echo "fake gh: unsupported: $*" >&2; exit 1; }
out="" pattern=""
while [[ $# -gt 0 ]]; do case "$1" in -O) out="$2"; shift 2 ;; -p) pattern="$2"; shift 2 ;; *) shift ;; esac; done
body="$FAKE_CURL_BODY"
[[ "$pattern" == agent-director-admin-* ]] && body="$FAKE_CURL_ADMIN_BODY"
cp "$body" "$out"
EOF
chmod 0755 "$GH_FAKE"
# Directories a test puts before the toolbox on PATH (PATH_EXTRA): one with
# the fake gh, one with an agent-director (the old one) and no
# agent-director-admin, which is never on PATH (b.vqr).
GH_DIR="$ROOT/gh-on-path" ON_PATH="$ROOT/ad-on-path"
mkdir -p "$GH_DIR" "$ON_PATH"
ln -s "$GH_FAKE" "$GH_DIR/gh" && ln -s "$BIN_OLD" "$ON_PATH/agent-director" || die "PATH_EXTRA dirs"
# sqlite3 stand-in for J7: on call number FAKE_SQLITE3_FAIL_CALL it prints
# FAKE_SQLITE3_ERR on stderr, then FAKE_SQLITE3_ANSWER on stdout (each through
# printf %b, so \n breaks a line, and only when set), and exits
# FAKE_SQLITE3_RC; every other call runs the real one. SHIM_LOCK_ERR (exit 5)
# is the error of a sqlite3 whose busy timeout ran out under a lock.
SHIM_LOCK_ERR="Error: in prepare, database is locked (5)"
SQLITE_SHIM="$ROOT/sqlite3-shim"
cat >"$SQLITE_SHIM" <<EOF
#!/bin/bash
# Count only the intended query boundary. J7 defaults to version reads;
# J24 names the live-row SELECT, independently of version/authority reads.
if [[ "\${!#}" != *"\${FAKE_SQLITE3_MATCH:-user_version}"* ]]; then exec "$SQLITE" "\$@"; fi
# Runtime version faults must reach the actual before/after-open connection,
# while the gate case explicitly selects its private snapshot query, named by
# the copy's path (opened read-write, b.x9o F1). b.zsj's -readonly move-time
# reads of the original are in neither phase.
if [[ "\${FAKE_SQLITE3_MATCH:-user_version}" == user_version ]]; then
    phase=runtime
    for arg in "\$@"; do [[ "\$arg" == -readonly ]] && phase=original; done
    for arg in "\$@"; do [[ "\$arg" == */agent-director.read.*/state.db ]] && phase=preflight; done
    [[ "\$phase" == "\${FAKE_SQLITE3_PHASE:-runtime}" ]] || exec "$SQLITE" "\$@"
fi
n=\$(( \$(cat "\$FAKE_SQLITE3_COUNT" 2>/dev/null || echo 0) + 1 ))
echo "\$n" >"\$FAKE_SQLITE3_COUNT"
if [[ "\$n" == "\${FAKE_SQLITE3_FAIL_CALL:-0}" ]]; then
    [[ -z "\${FAKE_SQLITE3_ERR:-}" ]] || printf '%b\n' "\$FAKE_SQLITE3_ERR" >&2
    [[ -z "\${FAKE_SQLITE3_ANSWER:-}" ]] || printf '%b\n' "\$FAKE_SQLITE3_ANSWER"
    exit "\${FAKE_SQLITE3_RC:-0}"
fi
exec "$SQLITE" "\$@"
EOF
chmod 0755 "$SQLITE_SHIM"
# mktemp_fails <dir> <glob> <error>: a mktemp stand-in in <dir> (a test puts
# <dir> on PATH_EXTRA) that, for a template matching <glob>, logs the template
# to <dir>.refusals and fails as mktemp does with <error>; every other call
# runs the real one.
mktemp_fails() {
    mkdir -p "$1" || die "mkdir $1"
    cat >"$1/mktemp" <<EOF
#!/bin/bash
if [[ "\${!#}" == $2 ]]; then
    echo "\${!#}" >>"$1.refusals"
    echo "mktemp: failed to create file via template '\${!#}': $3" >&2
    exit 1
fi
exec "$(type -P mktemp)" "\$@"
EOF
    chmod 0755 "$1/mktemp" || die "chmod $1/mktemp"
}
# J7: every temp file install.sh asks for in TMPDIR, as in a full TMPDIR
# (b.wfe, b.rfn).
MKTEMP_FAILS="$ROOT/mktemp-fails" MKTEMP_REFUSALS="$ROOT/mktemp-fails.refusals"
mktemp_fails "$MKTEMP_FAILS" 'agent-director*' "No space left on device"
# J15: the step-3 sentinel's temp file, as in a store directory one cannot write
# (b.2io).
SENTINEL_MKTEMP_FAILS="$ROOT/mktemp-sentinel-fails"
mktemp_fails "$SENTINEL_MKTEMP_FAILS" '*/migrate-authorized.tmp.*' "Permission denied"

# ---- harness ---------------------------------------------------------------

pass=0 fail=0 skip=0 skip_broken=0 skip_tag=0
# T_SKIPPED: 0 ran, 1 skipped as known-broken advice, 2 skipped for a git tag
# the checkout lacks.
T_FAILED=0 T_SKIPPED=0 RUN_N=0 RC=0 OUT="" ERR=""
FAKE_CURL_STATUS=200 FAKE_CURL_ADMIN_STATUS="" FAKE_CURL_API_TAG="" FAKE_SQLITE3_FAIL_CALL=0 FAKE_SQLITE3_ANSWER=""
FAKE_SQLITE3_ERR="" FAKE_SQLITE3_RC=0 FAKE_SQLITE3_MATCH=user_version FAKE_SQLITE3_PHASE=runtime PATH_EXTRA=""
# The schedule step's stand-ins (b.wur): CRONTAB_STAND_IN names a crontab program
# (none: a path that does not exist), CRON_RUNNING says a cron daemon runs.
CRONTAB_STAND_IN="" CRON_RUNNING=1

bad() { echo "    FAIL: $*"; T_FAILED=1; }

# known_broken <id> <why>: skip the rest of this test unless the gate is set.
known_broken() {
    if [[ "${AGENT_DIRECTOR_RUN_KNOWN_BROKEN_ADVICE:-}" != 1 ]]; then
        echo "    SKIP: b.fji $1: advice does not work as written: $2"
        T_SKIPPED=1
        return 1
    fi
}

# new_home: a new HOME under the private root; its name holds HOME_TAG when set.
new_home() {
    local h
    h="$(mktemp -d "$ROOT/home.${HOME_TAG:-}XXXXXX")"
    printf '%s' "$h"
}

# run_in <home> <cwd> <cmd...>: run cmd with only the install env (PATH the
# toolbox, after PATH_EXTRA when set); sets RC, OUT and ERR. Refuses any HOME
# outside the private root.
run_in() {
    local home="$1" cwd="$2"; shift 2
    [[ "$home" == "$ROOT"/home.* ]] || { echo "refusing HOME outside the test root: $home" >&2; exit 1; }
    RUN_N=$((RUN_N + 1))
    OUT="$ROOT/runs/$RUN_N.out" ERR="$ROOT/runs/$RUN_N.err"
    (cd "$cwd" && env -i HOME="$home" PATH="${PATH_EXTRA:+$PATH_EXTRA:}$TOOLBOX" TMPDIR="$ROOT/tmp" \
        INSTALL_SH_TEST_CRONTAB="${CRONTAB_STAND_IN:-$ROOT/no-such-crontab}" INSTALL_SH_TEST_SYSTEMCTL="$ROOT/no-such-systemctl" \
        INSTALL_SH_TEST_CRON_RUNNING="$CRON_RUNNING" INSTALL_SH_TEST_PASSWD_HOME="$home" \
        INSTALL_SH_TEST_CURL_OVERRIDE="$TOOLBOX/curl" FAKE_CURL_BODY="$BIN" FAKE_CURL_ADMIN_BODY="$ADMIN" \
        FAKE_CURL_STATUS="$FAKE_CURL_STATUS" FAKE_CURL_ADMIN_STATUS="$FAKE_CURL_ADMIN_STATUS" \
        FAKE_CURL_API_TAG="$FAKE_CURL_API_TAG" \
        FAKE_CURL_BRIDGE_SCRIPT="${FAKE_CURL_BRIDGE_SCRIPT:-}" \
        FAKE_CURL_BRIDGE_BIN="${FAKE_CURL_BRIDGE_BIN:-}" FAKE_CURL_BRIDGE_ADMIN="${FAKE_CURL_BRIDGE_ADMIN:-}" \
        FAKE_SQLITE3_FAIL_CALL="$FAKE_SQLITE3_FAIL_CALL" FAKE_SQLITE3_ANSWER="$FAKE_SQLITE3_ANSWER" \
        FAKE_SQLITE3_ERR="$FAKE_SQLITE3_ERR" FAKE_SQLITE3_RC="$FAKE_SQLITE3_RC" FAKE_SQLITE3_COUNT="$home.sqlite3-calls" \
        FAKE_SQLITE3_MATCH="$FAKE_SQLITE3_MATCH" FAKE_SQLITE3_PHASE="$FAKE_SQLITE3_PHASE" \
        "$@") >"$OUT" 2>"$ERR"
    RC=$?
}
run() { local home="$1"; shift; run_in "$home" "$ROOT" "$@"; }

# These fixtures own a maintained empty-input boundary. Give every advised
# retry a new exclusive backup destination; old completed copies are retained.
# J34 uses run directly to test absent authorization and additional roots.
run_journal() {
    local home="$1"; shift
    run "$home" "$@" --journal-maintenance-window --journal-roots-complete \
        --journal-backup "$home.journal-backup-$RUN_N"
}

# journal_verify <home> [<legacy root>...]: the journal actions' last step as
# written, "run migrate-journal with a new --backup-dir until it exits 0 with
# authority "sqlite"": the installed administrator over home's store with the
# window flags, the same additional roots and a new backup. It fails the case
# unless that holds.
journal_verify() {
    local home="$1" root args=(); shift
    for root in "$@"; do args+=(--legacy-root "$root"); done
    run "$home" "$home/.config/agent-director/admin/agent-director-admin" \
        --store-path "$home/.config/agent-director/state.db" migrate-journal \
        --maintenance-window --roots-complete --backup-dir "$home.verify-backup-$RUN_N" "${args[@]}"
    expect_rc 0 "migrate-journal after the installer re-run" || return 1
    jq -e '.authority == "sqlite"' "$OUT" >/dev/null || bad "migrate-journal after the installer re-run: $(flat "$OUT")"
}

# Build closed fixture databases from genuine pre-cutover schemas, never by
# lowering the stamp of a native-authoritative store. These are empty test
# replacements; production recovery must restore the stopped-writer backup.
pre_cutover_store() {
    local db="$1" fixture="${2:-$HERE/testdata/pre-cutover-v15.sql}"
    rm -f "$db" "$db-wal" "$db-shm"
    "$SQLITE" -batch -init /dev/null "$db" <"$fixture" || return 1
    # Released stores use WAL. Finish setup and close the connection before
    # byte snapshots; a DELETE fixture would exercise the ordinary WAL-init
    # header change instead of sentinel-failure preservation (J15).
    "$SQLITE" -batch -init /dev/null "$db" 'PRAGMA journal_mode=WAL;' >/dev/null || return 1
    chmod 600 "$db"
}

# run_advised <home> <cwd> <command text>: run an advised command as written,
# its words split as a shell splits them (quotes and backslashes, as printf %q
# writes a path with a space); "a && b" runs b only if a succeeds, and a part
# `cd <dir>` moves the cwd of the parts after it. make runs in
# the caller's own env (it needs the Go toolchain and caches); everything else
# in the install env. A part that does not parse (a <placeholder> left in it)
# fails the test with RC 255.
run_advised() {
    local home="$1" cwd="$2" part rest="$3" words
    while [[ -n "$rest" ]]; do
        part="${rest%% && *}"
        [[ "$part" == "$rest" ]] && rest="" || rest="${rest#* && }"
        words=()
        if ! eval "words=($part)" 2>/dev/null || [[ ${#words[@]} -eq 0 ]]; then
            bad "advised command does not parse as shell words: $part"
            RC=255
            return 0
        fi
        if [[ "${words[0]}" == cd ]]; then
            # `cd <dir> && ...`: the later parts run there (b.wur: the schedule
            # warning's re-run command starts with the directory the install ran in).
            if [[ ${#words[@]} -ne 2 || ! -d "${words[1]}" ]]; then
                bad "advised cd does not name one directory that exists: $part"
                RC=255
                return 0
            fi
            cwd="${words[1]}"
            continue
        fi
        if [[ "${words[0]}" == make ]]; then
            RUN_N=$((RUN_N + 1)); OUT="$ROOT/runs/$RUN_N.out" ERR="$ROOT/runs/$RUN_N.err"
            (cd "$cwd" && "${words[@]}") >"$OUT" 2>"$ERR"; RC=$?
        else
            run_in "$home" "$cwd" "${words[@]}"
        fi
        [[ "$RC" -eq 0 ]] || return 0
    done
}

flat() { tr '\n' ' ' <"$1" | tr -s ' '; }

expect_rc() {
    [[ "$RC" == "$1" ]] && return 0
    bad "exit $RC; want $1 ($2)"
    sed 's/^/      stderr: /' "$ERR" | tail -n 15
    return 1
}
# expect_exit5 <err_name> <what>: exit 5 (else as expect_rc), its stderr's
# last line `install.sh: err_name=<err_name>` and no other line its cause
# line's shape (b.cfq).
expect_exit5() {
    expect_rc 5 "$2" || return 1
    local want="install.sh: err_name=$1" last n
    last="$(tail -n 1 "$ERR")" n="$(grep -c '^install\.sh: err_name=' "$ERR")"
    [[ "$last" == "$want" ]] || bad "$2: last stderr line \"$last\"; want \"$want\""
    [[ "$n" == 1 ]] || bad "$2: $n cause lines; want 1: $(grep '^install\.sh: err_name=' "$ERR" | paste -sd'|')"
}
expect_advice() {
    local text
    text="$(flat "$ERR")"
    [[ "$text" == *"$1"* ]] || bad "stderr lacks the advice \"$1\": $text"
}

# expect_refusal_action <action>: the first ErrJournalMigrationRefused
# envelope on stderr carries exactly this refusal action, decoded from its
# JSON (word for word, quotes included).
expect_refusal_action() {
    local got
    got="$(jq -Rr 'fromjson? | select(.err_name == "ErrJournalMigrationRefused") | .details.refusal.action' "$ERR" | head -n 1)"
    [[ "$got" == "$1" ]] || bad "relayed refusal action \"$got\"; want \"$1\""
}

# advice_after <marker>: the rest of the first stderr line holding marker
# (fails when there is none).
advice_after() {
    local line
    line="$(grep -m1 -F -- "$1" "$ERR")" || return 1
    printf '%s' "${line#*"$1"}"
}
# line_after <marker>: the stderr line after the first one holding marker, trimmed.
line_after() {
    local line
    line="$(grep -m1 -F -A1 -- "$1" "$ERR" | tail -n1)"
    line="${line#"${line%%[![:space:]]*}"}"
    printf '%s' "$line"
}

# expect_installed <home> <src> <admin-src>: src installed as agent-director,
# admin-src as agent-director-admin in its own 0700 directory (b.vqr), and a
# state.db.
expect_installed() {
    local home="$1" src="$2" admin_src="$3" c="$1/.config/agent-director/bin/agent-director"
    local a="$1/.config/agent-director/admin/agent-director-admin"
    [[ -x "$c" ]] || { bad "no installed binary at $c"; return; }
    cmp -s "$c" "$src" || bad "installed binary is not $src"
    [[ -x "$a" ]] || { bad "no installed agent-director-admin at $a"; return; }
    cmp -s "$a" "$admin_src" || bad "installed agent-director-admin is not $admin_src"
    [[ "$(stat -c %a "${a%/*}")" == 700 ]] || bad "${a%/*} has mode $(stat -c %a "${a%/*}"); want 700"
    [[ "$(stat -Lc %a "$a")" == 755 ]] || bad "$a's executable has mode $(stat -Lc %a "$a"); want 755"
    [[ -f "$home/.config/agent-director/state.db" ]] || bad "no state.db after install"
}

# expected_help_command <home>: independent oracle for b.dut shell text.
# A plain path stays bare; otherwise POSIX single quotes preserve it literally.
expected_help_command() {
    local bin="$1/.config/agent-director/bin/agent-director" LC_ALL=C
    if [[ "$bin" =~ ^[A-Za-z0-9_@%+=:,./-]+$ ]]; then
        printf '%s help' "$bin"
    else
        printf "'%s' help" "${bin//\'/\'\\\'\'}"
    fi
}

# hooks_injected <home>: home's settings.json is one JSON document holding both
# `agent-director help` hooks, SessionStart and SessionEnd reason=compact, each
# in an entry's hooks list (an entry that is null, or has no list, is passed over).
hooks_injected() {
    jq -se --arg c "$(expected_help_command "$1")" 'length == 1 and (.[0]
        | any(.hooks.SessionStart[]; any(.hooks | arrays | .[]; .command == $c))
        and any(.hooks.SessionEnd[]; .matcher == "compact" and any(.hooks | arrays | .[]; .command == $c)))' \
        "$1/.claude/settings.json" >/dev/null 2>&1
}

# expect_nothing_installed <home>: neither binary was installed.
expect_nothing_installed() {
    [[ ! -e "$1/.config/agent-director/bin/agent-director" ]] || bad "agent-director installed after the refusal"
    [[ ! -e "$1/.config/agent-director/admin/agent-director-admin" ]] || bad "agent-director-admin installed after the refusal"
}
db_version() { "$SQLITE" -batch -init /dev/null "$1/.config/agent-director/state.db" 'PRAGMA user_version;'; }
sentinel() { printf '%s' "$1/.config/agent-director/migrate-authorized"; }

run_test() {
    T_FAILED=0 T_SKIPPED=0 FAKE_CURL_STATUS=200 FAKE_CURL_ADMIN_STATUS="" FAKE_CURL_API_TAG="" FAKE_SQLITE3_FAIL_CALL=0
    FAKE_SQLITE3_ANSWER="" FAKE_SQLITE3_ERR="" FAKE_SQLITE3_RC=0 FAKE_SQLITE3_MATCH=user_version FAKE_SQLITE3_PHASE=runtime PATH_EXTRA="" CRONTAB_STAND_IN="" CRON_RUNNING=1
    FAKE_CURL_BRIDGE_SCRIPT="" FAKE_CURL_BRIDGE_BIN="" FAKE_CURL_BRIDGE_ADMIN=""
    echo "=== RUN   $1"
    "$1"
    if [[ "$T_FAILED" -ne 0 ]]; then
        fail=$((fail + 1)); echo "--- FAIL: $1"
    elif [[ "$T_SKIPPED" -ne 0 ]]; then
        skip=$((skip + 1)); echo "--- SKIP: $1"
        if [[ "$T_SKIPPED" -eq 2 ]]; then
            skip_tag=$((skip_tag + 1))
        else
            skip_broken=$((skip_broken + 1))
        fi
    else
        pass=$((pass + 1)); echo "--- PASS: $1"
    fi
}

# ---- J1: --from-release, no release published -------------------------------

# J1: "point at local binaries: bash <$0 %q> --binary <path> --admin-binary
# <path>", from LOOSE and from a copy in no checkout whose path has a space,
# which the advice quotes (b.3qt).
test_J1_NoReleasePointAtLocalBinaries() {
    local h sh cmd spaced="$ROOT/loose spaced/skills/install-agent-director/install.sh"
    install_copy "$spaced"
    for sh in "$LOOSE" "$spaced"; do
        h="$(new_home)"
        run "$h" bash "$sh" --from-release --no-hooks --no-symlink
        expect_rc 3 "$sh: no release published" || continue
        expect_advice "point at local binaries: bash $(printf '%q' "$sh") --binary <path> --admin-binary <path>"
        cmd="$(advice_after "point at local binaries: ")" || { bad "$sh: no advised command"; continue; }
        cmd="${cmd/--binary <path>/--binary $BIN}"
        run_advised "$h" "$ROOT" "${cmd/--admin-binary <path>/--admin-binary $ADMIN}"
        expect_rc 0 "$sh: advised: $cmd" && expect_installed "$h" "$BIN" "$ADMIN"
    done
}

# J1: "build from source: make -C <checkout %q> build && bash <$0 %q>", run and
# followed outside any checkout (b.3qt): a checkout's install.sh names it (TREE,
# and TREE_LINKED, whose path has a space); a copy in no checkout (LOOSE) or in
# another repo (a dotfiles ~/.claude) names CHECKOUT and its install.sh, here TREE.
test_J1_NoReleaseBuildFromSource() {
    local c h sh tree want cmd
    for c in tree linked loose dotfiles; do
        h="$(new_home)" tree="$TREE"
        case "$c" in
            tree) sh="$TREE_SH" ;;
            linked) tree="$TREE_LINKED" sh="$TREE_LINKED/skills/install-agent-director/install.sh" ;;
            loose) sh="$LOOSE" ;;
            dotfiles) sh="$(j5_dotfiles "$h" claude)" || { bad "$c: dotfiles repo"; continue; } ;;
        esac
        want="make -C $CHECKOUT build && bash $CHECKOUT/skills/install-agent-director/install.sh"
        if [[ "$c" == tree || "$c" == linked ]]; then
            want="make -C $(printf '%q' "$(cd -P "$tree" && pwd -P)") build && bash $(printf '%q' "$sh")"
        fi
        run "$h" bash "$sh" --from-release --no-hooks --no-symlink
        expect_rc 3 "$c: no release published" || continue
        expect_advice "build from source: $want"
        cmd="$(advice_after "build from source: ")" || { bad "$c: no advised command"; continue; }
        run_advised "$h" "$ROOT" "${cmd//"$CHECKOUT"/$TREE}"
        expect_rc 0 "$c: advised: $cmd" && expect_installed "$h" "$tree/bin/agent-director" "$tree/bin/agent-director-admin"
    done
}

# ---- J2: --from-release download failed after retries ------------------------

# J2: "wait a few minutes and re-run this command"
test_J2_DownloadFailedWaitAndRerun() {
    local h argv=(bash "$LOOSE" --from-release "$REL_TAG" --no-hooks --no-symlink)
    h="$(new_home)"
    FAKE_CURL_STATUS=404
    run "$h" "${argv[@]}"
    expect_rc 3 "asset 404 on every attempt" || return
    expect_advice "wait a few minutes and re-run this command"
    FAKE_CURL_STATUS=200 # the CDN caught up
    run "$h" "${argv[@]}"
    expect_rc 0 "re-run after the asset appeared" && expect_installed "$h" "$BIN" "$ADMIN"
}

# J2: "wait a few minutes and re-run this command" when only the
# agent-director-admin asset of a release from 0.11.0 on is not there yet:
# nothing is installed, and the re-run once it appears installs both (b.vqr).
test_J2_AdminAssetMissingWaitAndRerun() {
    local h argv=(bash "$LOOSE" --from-release "$REL_TAG" --no-hooks --no-symlink)
    h="$(new_home)"
    FAKE_CURL_ADMIN_STATUS=404
    run "$h" "${argv[@]}"
    expect_rc 3 "admin asset 404 on every attempt" || return
    expect_advice "asset : agent-director-admin-"
    expect_advice "wait a few minutes and re-run this command"
    expect_nothing_installed "$h"
    FAKE_CURL_ADMIN_STATUS="" # the CDN caught up
    run "$h" "${argv[@]}"
    expect_rc 0 "re-run after the admin asset appeared" && expect_installed "$h" "$BIN" "$ADMIN"
}

# J2: "install `gh` and re-run (gh's auth path propagates faster)"
test_J2_DownloadFailedInstallGhAndRerun() {
    local h argv=(bash "$LOOSE" --from-release "$REL_TAG" --no-hooks --no-symlink)
    h="$(new_home)"
    FAKE_CURL_STATUS=404
    run "$h" "${argv[@]}"
    expect_rc 3 "asset 404 on every attempt" || return
    expect_advice 'install `gh` and re-run'
    ln -s "$GH_FAKE" "$TOOLBOX/gh"
    run "$h" "${argv[@]}" # curl still gets 404
    rm -f "$TOOLBOX/gh"
    expect_rc 0 "re-run with gh on PATH" && expect_installed "$h" "$BIN" "$ADMIN"
    expect_advice 'trying `gh release download` fallback'
}

# J2: "run: bash $0 --binary <path-to-downloaded-agent-director> --admin-binary
# <path-to-downloaded-agent-director-admin>" (404/403) and "Suggested fallback:
# ... bash $0 --binary <...> --admin-binary <...>" (other).
test_J2_DownloadFailedRunWithBinaries() {
    local status h cmd
    local advised="bash $LOOSE --binary <path-to-downloaded-agent-director> --admin-binary <path-to-downloaded-agent-director-admin>"
    for status in 404 500; do
        h="$(new_home)"
        FAKE_CURL_STATUS=$status
        run "$h" bash "$LOOSE" --from-release "$REL_TAG" --no-hooks --no-symlink
        expect_rc 3 "asset HTTP $status" || return
        if [[ "$status" == 404 ]]; then
            expect_advice "download the binaries manually from"
            expect_advice "and run: $advised"
            cmd="$(advice_after "and run: ")" || { bad "no advised command"; return; }
        else
            expect_advice "Suggested fallback: download the assets manually and re-run with $advised"
            cmd="$(line_after "Suggested fallback: download the assets manually and re-run with")"
        fi
        cmd="${cmd//<path-to-downloaded-agent-director-admin>/$ADMIN}"
        run_advised "$h" "$ROOT" "${cmd//<path-to-downloaded-agent-director>/$BIN}"
        expect_rc 0 "HTTP $status advised: $cmd" && expect_installed "$h" "$BIN" "$ADMIN"
    done
}

# ---- J3: no source binary ------------------------------------------------------

# J3: "Pass --binary <path> to override." when only agent-director is missing
# (none beside the script, on PATH or installed): --admin-binary given, or
# the installed skill with its main binary removed (b.rdy). This refusal leaves
# everything unchanged; --binary alone then installs with the selected admin.
test_J3_NoSourceBinaryPassBinary() {
    local how h admin before
    local -a argv
    for how in --admin-binary installed; do
        if [[ "$how" == installed ]]; then
            j3_installed_skill "$BIN_NUL" "$ADMIN_NUL" || continue
            h="$J3H" admin="$ADMIN_NUL" argv=(bash "$J3SK") PATH_EXTRA=""
            rm "$J11C" || { bad "remove installed main binary"; continue; }
        else
            h="$(new_home)" admin="$ADMIN" argv=(bash "$LOOSE" --admin-binary "$ADMIN" --no-hooks --no-symlink)
        fi
        before="$(j14_snap "$h")"
        run "$h" "${argv[@]}"
        expect_rc 3 "$how: no agent-director source binary" || continue
        expect_advice "install.sh: no source binary found."
        expect_advice "Tried: $h/.config/agent-director/bin/agent-director"
        expect_advice "Pass --binary <path> to override."
        grep -qF "no source binaries found" "$ERR" && bad "$how: the refusal for both binaries came: $(flat "$ERR")"
        [[ "$(j14_snap "$h")" == "$before" ]] || bad "$how: the refusal changed $h: $(diff <(echo "$before") <(j14_snap "$h"))"
        run "$h" "${argv[@]}" --binary "$BIN"
        expect_rc 0 "$how: re-run with --binary" || continue
        expect_installed "$h" "$BIN" "$admin"
        [[ "$how" != installed ]] || grep -qxF "  admin source: $J11A" "$OUT" \
            || bad "$how: no \"admin source: $J11A\" line: $(flat "$OUT")"
    done
}

# j3_pass_both <home> <cmd...>: check the one refusal for both missing
# binaries names the installed agent-director-admin it tried (b.azo) and
# advises "Pass --binary <path> --admin-binary <path> (both from the same
# build) to override.", re-run cmd with those flags, the paths one build's,
# and check both are installed (b.vqr).
j3_pass_both() {
    local h="$1" flags extra; shift
    expect_advice "Tried: $h/.config/agent-director/admin/agent-director-admin"
    expect_advice "Pass --binary <path> --admin-binary <path> (both from the same build) to override."
    expect_nothing_installed "$h"
    flags="$(advice_after "Pass ")" || { bad "no advised flags"; return; }
    flags="${flags% (both from the same build) to override.}"
    flags="${flags/--binary <path>/--binary $BIN}"
    read -r -a extra <<<"${flags/--admin-binary <path>/--admin-binary $ADMIN}"
    run "$h" "$@" "${extra[@]}"
    expect_rc 0 "re-run with ${extra[*]}" && expect_installed "$h" "$BIN" "$ADMIN"
}

# J3: neither binary beside the script, no agent-director on PATH and no
# agent-director-admin installed: one refusal names both (b.vqr, b.azo).
test_J3_NoSourceBinariesPassBoth() {
    local h argv=(bash "$LOOSE" --no-hooks --no-symlink)
    h="$(new_home)"
    run "$h" "${argv[@]}"
    expect_rc 3 "no source binaries" || return
    expect_advice "install.sh: no source binaries found: no agent-director-admin beside the script or installed, and no agent-director beside the script, on PATH or installed."
    expect_advice "Tried: command -v agent-director"
    expect_advice "Tried: $h/.config/agent-director/bin/agent-director"
    j3_pass_both "$h" "${argv[@]}"
}

# J3: the same refusal when agent-director is found only on PATH and no
# agent-director-admin is installed: it is not used, with nothing to pair with
# it (b.vqr, b.azo).
test_J3_PathOnlyPassBoth() {
    local h argv=(bash "$LOOSE" --no-hooks --no-symlink)
    h="$(new_home)"
    PATH_EXTRA="$ON_PATH"
    run "$h" "${argv[@]}"
    expect_rc 3 "agent-director on PATH only" || return
    expect_advice "install.sh: no source binaries found: no agent-director-admin beside the script or installed, and no agent-director beside the script."
    expect_advice "Found on PATH, not used: $ON_PATH/agent-director (no agent-director-admin to pair with it)"
    j3_pass_both "$h" "${argv[@]}"
}

# J3: "Pass --admin-binary <path> to override." with --binary alone and no
# agent-director-admin installed, naming the installed path it tried (b.vqr,
# b.azo).
test_J3_NoAdminBinaryPassAdminBinary() {
    local h argv=(bash "$LOOSE" --binary "$BIN" --no-hooks --no-symlink)
    h="$(new_home)"
    run "$h" "${argv[@]}"
    expect_rc 3 "no agent-director-admin source binary" || return
    expect_advice "install.sh: no agent-director-admin source binary found."
    expect_advice "Tried: $h/.config/agent-director/admin/agent-director-admin"
    expect_advice "Pass --admin-binary <path> to override."
    expect_nothing_installed "$h"
    run "$h" "${argv[@]}" --admin-binary "$ADMIN"
    expect_rc 0 "re-run with --admin-binary" && expect_installed "$h" "$BIN" "$ADMIN"
}

# j3_installed_skill [<bin> <admin>]: a new HOME in J3H with bin and admin
# (default BIN and ADMIN) installed, hooks off, by J3SK, the installed skill's
# copy of install.sh (outside any checkout); ~/.local/bin, PATH_EXTRA, holds
# the symlink that install made.
j3_installed_skill() {
    J3H="$(new_home)" J3SK="$J3H/.claude/skills/install-agent-director/install.sh"
    install_copy "$J3SK"
    mkdir -p "$J3H/.local/bin" && PATH_EXTRA="$J3H/.local/bin"
    run "$J3H" bash "$J3SK" --binary "${1:-$BIN}" --admin-binary "${2:-$ADMIN}" --no-hooks
    expect_rc 0 "first install" || return 1
    j11_paths "$J3H"
    [[ "$(readlink "$J3H/.local/bin/agent-director")" == "$J11C" ]] || { bad "no ~/.local/bin/agent-director symlink to $J11C"; return 1; }
}

# b.rdy: without PATH or flags, the installed pair is its own source. A
# repeated exempt install preserves bytes and skips redundant .prior copies.
test_J3_InstalledSkillNotOnPathUsesInstalledBinaries() {
    j3_installed_skill || return
    PATH_EXTRA=""
    run "$J3H" bash "$J3SK"
    expect_rc 0 "installed skill re-run, no flags, agent-director not on PATH" || return
    grep -qxF "  source  : $J11C" "$OUT" || bad "wrong installed main source: $(flat "$OUT")"
    grep -qxF "  admin source: $J11A" "$OUT" || bad "wrong installed admin source: $(flat "$OUT")"
    expect_installed "$J3H" "$BIN" "$ADMIN"
    run "$J3H" bash "$J3SK" --keep-prior
    expect_rc 0 "same installed pair with --keep-prior" || return
    expect_installed "$J3H" "$BIN" "$ADMIN"
    j11_not_snapshotted "prior   " none "$J11_SAME_PAIR"
    j11_not_snapshotted "admin prior" none "$J11_SAME_PAIR"
    [[ ! -e "$J11C.prior" && ! -e "$J11A.prior" ]] || bad "same pair created .prior copies"
    rm "$J11A" || { bad "remove installed admin binary"; return; }
    run "$J3H" bash "$J3SK"
    expect_rc 3 "installed main without admin" || return
    expect_advice "install.sh: no agent-director-admin source binary found."
    expect_advice "Pass --admin-binary <path> to override."
    run "$J3H" bash "$J3SK" --admin-binary "$ADMIN"
    expect_rc 0 "restore admin alongside installed main" || return
    expect_installed "$J3H" "$BIN" "$ADMIN"
}

# J3 does not come on a re-run of the installed skill, outside any checkout,
# with agent-director found on PATH or given as --binary alone (b.azo): it is
# paired with the installed agent-director-admin (same build), both installed
# and the hooks injected. With --binary of another agent-director and
# --keep-prior, the installed agent-director-admin is both the source and the
# snapshot target: both binaries are snapshotted, it and its .prior are both
# the one installed before, and rolling both back restores that pair.
test_J3_InstalledSkillRerunPairsInstalledAdmin() {
    local spec how src want
    local -a argv
    for spec in "PATH||$BIN" "--binary|$BIN_NUL|$BIN_NUL"; do
        IFS='|' read -r how src want <<<"$spec"
        j3_installed_skill || continue
        argv=(bash "$J3SK")
        if [[ -n "$src" ]]; then argv+=(--binary "$src" --keep-prior); else src="$J3H/.local/bin/agent-director"; fi
        run "$J3H" "${argv[@]}"
        expect_rc 0 "$how: re-run with no --admin-binary" || continue
        grep -qxF "  source  : $src" "$OUT" || bad "$how: no \"source  : $src\" line: $(flat "$OUT")"
        grep -qxF "  admin source: $J11A" "$OUT" || bad "$how: no \"admin source: $J11A\" line: $(flat "$OUT")"
        expect_installed "$J3H" "$want" "$ADMIN"
        [[ "$(stat -Lc %a "$J11C")" == 755 ]] || bad "$how: $J11C's executable has mode $(stat -Lc %a "$J11C"); want 755"
        hooks_injected "$J3H" || bad "$how: hooks not injected: $(cat "$J3H/.claude/settings.json" 2>&1)"
        [[ "$how" == --binary ]] || continue
        grep -qxF "  prior   : snapshotted to $J11C.prior" "$OUT" \
            || bad "$how: no agent-director prior line: $(grep -F "prior" "$OUT" | tr '\n' '|')"
        grep -qxF "  admin prior: snapshotted to $J11A.prior" "$OUT" \
            || bad "$how: no agent-director-admin prior line: $(grep -F "prior" "$OUT" | tr '\n' '|')"
        cmp -s "$J11C.prior" "$BIN" || bad "$how: $J11C.prior is missing or not the agent-director installed before"
        cmp -s "$J11A.prior" "$ADMIN" || bad "$how: $J11A.prior is missing or not the agent-director-admin installed before"
        j11_roll_back_both "$J3H" 0.0.2-advice "$how" || continue
        cmp -s "$J11C" "$BIN" || bad "$how: rolled-back agent-director is not the one installed before"
        cmp -s "$J11A" "$ADMIN" || bad "$how: rolled-back agent-director-admin is not the one installed before"
    done
}

# J3: the refusal for both binaries names the in-repo paths it tried as
# <root>/bin/..., with no ../.. (b.j6w), from install.sh's usual place and
# through a symlinked skill directory (whose ../.. is the real root). With the
# binaries put at those paths, the re-run's "source  :" and "admin source:"
# name them the same way.
test_J3_TriedPathsResolved() {
    local dir sh h root="$ROOT/j3-tried"
    install_copy "$root/skills/install-agent-director/install.sh"
    mkdir -p "$ROOT/j3-tried-link/skills" \
        && ln -s "$root/skills/install-agent-director" "$ROOT/j3-tried-link/skills/install-agent-director" \
        || { bad "symlink the skill directory"; return; }
    root="$(cd -P "$root" && pwd -P)"
    for dir in j3-tried j3-tried-link; do
        sh="$ROOT/$dir/skills/install-agent-director/install.sh" h="$(new_home)"
        rm -rf "$root/bin"
        run "$h" bash "$sh" --no-hooks --no-symlink
        expect_rc 3 "$dir: no source binaries" || continue
        expect_advice "Tried: $h/.config/agent-director/bin/agent-director"
        grep -qxF "  Tried: $root/bin/agent-director" "$ERR" \
            || bad "$dir: no \"Tried: $root/bin/agent-director\" line: $(flat "$ERR")"
        grep -qxF "  Tried: $root/bin/agent-director-admin" "$ERR" \
            || bad "$dir: no \"Tried: $root/bin/agent-director-admin\" line: $(flat "$ERR")"
        { mkdir -p "$root/bin" && cp "$BIN" "$root/bin/agent-director" && cp "$ADMIN" "$root/bin/agent-director-admin"; } \
            || { bad "$dir: put the binaries at the paths tried"; continue; }
        run "$h" bash "$sh" --no-hooks --no-symlink
        expect_rc 0 "$dir: re-run with the binaries at the paths tried" || continue
        grep -qxF "  source  : $root/bin/agent-director" "$OUT" \
            || bad "$dir: no \"source  : $root/bin/agent-director\" line: $(flat "$OUT")"
        grep -qxF "  admin source: $root/bin/agent-director-admin" "$OUT" \
            || bad "$dir: no \"admin source: $root/bin/agent-director-admin\" line: $(flat "$OUT")"
        expect_installed "$h" "$BIN" "$ADMIN"
    done
}

# ---- J4: wrong-architecture binary flags ----------------------------------------

# J4: "Did you pass the wrong --binary?" / "--admin-binary?" (b.vqr).
# Both Linux hosts reject all four classes; each refusal is followed with the
# native pair. Synthetic headers test the probe, not native ARM execution.
test_J4_ArchMismatchRightBinary() {
    local h flag kind wrong desc want_format want_machine binary admin want
    local native_machine=x86-64
    [[ "$HOST_ARCH" != Linux/aarch64 ]] || native_machine="ARM aarch64"
    # A complete ELF header in the declared byte order, with no program or
    # section tables. Merely flipping EI_DATA would corrupt e_machine too.
    python3 - "$BIN" "$ROOT/bin" <<'PY' || { bad "build J4 synthetic headers"; return; }
from pathlib import Path
import struct, sys
native = Path(sys.argv[1]).read_bytes()
machine = struct.unpack_from('<H', native, 18)[0]
root = Path(sys.argv[2])
headers = {
    'big-endian': b'\x7fELF\x02\x02\x01' + bytes(9)
        + struct.pack('>HHIQQQIHHHHHH', 2, machine, 1, 0, 0, 0, 0, 64, 0, 0, 0, 0, 0),
    'arm32': b'\x7fELF\x01\x01\x01' + bytes(9)
        + struct.pack('<HHIIIIIHHHHHH', 2, 40, 1, 0, 0, 0, 0, 52, 0, 0, 0, 0, 0),
    'macho': struct.pack('<IIIIII', 0xfeedfacf, 0x0100000c, 0, 2, 0, 0) + bytes(32),
}
for name, header in headers.items():
    path = root / name
    path.write_bytes(header)
    path.chmod(0o755)
PY
    for flag in --binary --admin-binary; do
        for kind in wrong-machine big-endian arm32 macho; do
            wrong="$ROOT/bin/$kind"
            case "$kind" in
                wrong-machine)
                    wrong="$WRONG_ARCH"
                    [[ "$flag" != --admin-binary ]] || wrong="$WRONG_ARCH_ADMIN"
                    want_format='ELF 64-bit LSB' want_machine="$WRONG_NAME" ;;
                big-endian) want_format='ELF 64-bit MSB' want_machine="$native_machine" ;;
                arm32) want_format='ELF 32-bit LSB' want_machine=ARM ;;
                macho) want_format='Mach-O 64-bit' want_machine=arm64 ;;
            esac
            desc="$("$TOOLBOX/file" -L -b "$wrong")" || { bad "file $kind"; continue; }
            [[ "$desc" == *"$want_format"* && "$desc" == *"$want_machine"* ]] \
                || { bad "$kind fixture: [$desc]; want $want_format and $want_machine"; continue; }
            h="$(new_home)" binary="$BIN" admin="$ADMIN"
            if [[ "$flag" == --binary ]]; then binary="$wrong"; else admin="$wrong"; fi
            run "$h" bash "$LOOSE" --binary "$binary" --admin-binary "$admin" --no-hooks --no-symlink
            expect_rc 2 "$flag $kind on $HOST_ARCH" || continue
            want="install.sh: $flag $wrong: architecture mismatch (binary appears to be ${desc:0:80}; host is $HOST_ARCH). Did you pass the wrong $flag?"
            grep -qxF "$want" "$ERR" || bad "$flag $kind: missing exact probe message: $(flat "$ERR")"
            expect_advice "Did you pass the wrong $flag?"
            expect_nothing_installed "$h"
            run "$h" bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-hooks --no-symlink
            expect_rc 0 "re-run with the right $flag after $kind" && expect_installed "$h" "$BIN" "$ADMIN"
        done
    done
}

# ---- J5: source-tree version check -------------------------------------------------

# j5_stale: put a binary not built from the tree's HEAD at the tree's bin/ and
# run install.sh on it from outside the tree; leaves the J5 refusal in RC/ERR.
j5_stale() {
    mkdir -p "$TREE/bin" && cp "$BIN" "$TREE/bin/agent-director" && cp "$ADMIN" "$TREE/bin/agent-director-admin"
    run "$1" bash "$TREE_SH" --binary "$TREE/bin/agent-director" --no-hooks --no-symlink
    expect_rc 3 "stale binary" || return 1
    expect_advice "rebuild it first: make -C $TREE_PHYS build"
    expect_advice "or download release: rerun with --from-release (omit --binary)"
}

# J5: "rebuild it first: make -C <checkout> build", followed outside the
# checkout (b.3qt), over an installed pair of another build: the checkout's
# agent-director-admin is used, not the installed one (b.azo).
test_J5_StaleBinaryMakeBuild() {
    local h want; h="$(new_home)"; j11_paths "$h"
    run "$h" bash "$LOOSE" --binary "$BIN_OLD" --admin-binary "$ADMIN_OLD" --no-hooks --no-symlink
    expect_rc 0 "install the old pair" || return
    j5_stale "$h" || return
    local cmd; cmd="$(advice_after "rebuild it first:")" || { bad "no advised command"; return; }
    run_advised "$h" "$ROOT" "$cmd"
    expect_rc 0 "advised: $cmd" || return
    run "$h" bash "$TREE_SH" --binary "$TREE/bin/agent-director" --no-hooks --no-symlink
    expect_rc 0 "re-run after make build" || return
    want="$TREE_PHYS/bin/agent-director-admin" # no ../.. (b.j6w)
    grep -qxF "  admin source: $want" "$OUT" \
        || bad "no \"admin source: $want\" line, not the installed $J11A: $(flat "$OUT")"
    expect_installed "$h" "$TREE/bin/agent-director" "$TREE/bin/agent-director-admin"
}

# J5: "or download release: rerun with --from-release (omit --binary)"
test_J5_StaleBinaryFromRelease() {
    local h; h="$(new_home)"
    j5_stale "$h" || return
    FAKE_CURL_API_TAG="$REL_TAG"
    run "$h" bash "$TREE_SH" --no-hooks --no-symlink --from-release
    expect_rc 0 "rerun with --from-release, no --binary" && expect_installed "$h" "$BIN" "$ADMIN"
}

# j5_worktree <worktree> <what> [<skill dir>]: J5 from a git worktree of TREE,
# with the in-repo build (b.go9), running install.sh from skill dir (default
# the worktree's own) outside any checkout. A stale pair in its bin/ is
# refused, naming the worktree's own HEAD and physical path (b.1rs), and the
# advice make -C that path, quoted for a shell (b.3qt); after following it
# from the same directory, the same command installs the rebuilt pair.
j5_worktree() {
    local wt="$1" what="$2" h head cmd root
    local -a argv=(bash "${3:-$wt/skills/install-agent-director}/install.sh" --no-hooks --no-symlink)
    h="$(new_home)"
    head="$(git -C "$wt" rev-parse HEAD)" || { bad "$what: git rev-parse HEAD"; return; }
    root="$(cd -P "$wt" && pwd -P)" || { bad "$what: resolve $wt"; return; }
    mkdir -p "$wt/bin" && cp "$BIN" "$wt/bin/agent-director" && cp "$ADMIN" "$wt/bin/agent-director-admin" \
        || { bad "$what: put the stale pair in bin/"; return; }
    run "$h" "${argv[@]}"
    expect_rc 3 "$what: stale binary" || return
    grep -qxF "install.sh: source-tree version check failed." "$ERR" || bad "$what: no check-failed line: $(flat "$ERR")"
    grep -qxF "  HEAD    : $head ($root)" "$ERR" \
        || bad "$what: \"$(grep -m1 '^  HEAD    : ' "$ERR")\"; want \"  HEAD    : $head ($root)\""
    expect_advice "rebuild it first: make -C $(printf '%q' "$root") build"
    expect_nothing_installed "$h"
    cmd="$(advice_after "rebuild it first:")" || { bad "$what: no advised command"; return; }
    run_advised "$h" "$ROOT" "$cmd"
    expect_rc 0 "$what: advised: $cmd" || return
    run "$h" "${argv[@]}"
    expect_rc 0 "$what: re-run after make build" || return
    grep -qxF "  version-check: binary commit matches HEAD ($head)" "$OUT" \
        || bad "$what: no version-check line for $head: $(grep -F 'version-check' "$OUT")"
    expect_installed "$h" "$wt/bin/agent-director" "$wt/bin/agent-director-admin"
}

# J5: "rebuild it first: make -C <checkout> build", in TREE_LINKED, a linked
# worktree outside any other checkout, whose .git is a file (b.go9): the stale
# pair is refused, not skipped; its path has a space, which the advice quotes,
# so a shell runs it as one word (b.3qt).
test_J5_LinkedWorktreeMakeBuild() {
    j5_worktree "$TREE_LINKED" "linked worktree"
}

# J5: "rebuild it first: make -C <checkout> build", in a worktree nested
# inside TREE and one commit ahead of it (b.go9): the check uses the
# worktree's HEAD, not TREE's, and the advice names the worktree.
test_J5_NestedWorktreeMakeBuild() {
    local wt="$TREE/.claude/worktrees/nested"
    git -C "$TREE" worktree add -q "$wt" \
        && git -C "$wt" -c user.name=advice -c user.email=advice@example.invalid -c commit.gpgsign=false \
            commit -q --allow-empty -m nested || { bad "nested worktree $wt"; return; }
    j5_worktree "$wt" "nested worktree"
}

# J5: "rebuild it first: make -C <checkout> build", through a symlink to a
# worktree's skill directory (b.1rs), run and followed outside the checkout, as
# from ~ (b.3qt): the check and the advice use the checkout install.sh takes
# bin/ from, though no checkout encloses the link.
test_J5_SymlinkedSkillMakeBuild() {
    local wt="$ROOT/tree-symlinked" link="$ROOT/j5-link/skills/install-agent-director"
    git -C "$TREE" worktree add -q "$wt" && mkdir -p "${link%/*}" \
        && ln -s "$wt/skills/install-agent-director" "$link" || { bad "worktree $wt linked at $link"; return; }
    j5_worktree "$wt" "symlinked skill" "$link"
}

# j5_dotfiles <home> <layout>: a dotfiles repo with one commit and a copy of
# install.sh in it, whose path it prints. Layouts: home (~ is the repo, the
# installed skill under ~/.claude), claude (~/.claude is), claude-worktree
# (~/.claude is a linked worktree of a repo outside ~, its .git a file),
# source (~ is, and holds an agent-director tree ~/src/ad with no .git),
# source-empty-git (as source, ~/src/ad/.git an empty directory, not a repo).
j5_dotfiles() {
    local h="$1" repo="$1" skill="$1/.claude/skills/install-agent-director"
    case "$2" in
        claude) repo="$h/.claude" ;;
        claude-worktree) repo="$h.dotfiles" ;;
        source*) skill="$h/src/ad/skills/install-agent-director" ;;
    esac
    mkdir -p "$repo" && git -C "$repo" init -q \
        && git -C "$repo" -c user.name=advice -c user.email=advice@example.invalid -c commit.gpgsign=false \
            commit -q --allow-empty -m dotfiles || return 1
    case "$2" in
        claude-worktree) git -C "$repo" worktree add -q --detach "$h/.claude" >/dev/null || return 1 ;;
        source) mkdir -p "$h/src/ad/cmd/agent-director" || return 1 ;;
        source-empty-git) mkdir -p "$h/src/ad/cmd/agent-director" "$h/src/ad/.git" || return 1 ;;
    esac
    install_copy "$skill/install.sh"
    printf '%s' "$skill/install.sh"
}

# J5 does not come from a copy of install.sh in a dotfiles repo (b.1rs): not
# the installed skill, and not an agent-director tree in it whose own .git is
# missing or not a repo. Neither is a checkout of agent-director's source, so a
# pair the repo's HEAD did not build, given as --binary and --admin-binary,
# installs.
test_J5_DotfilesSkillNotChecked() {
    local layout h sh
    for layout in home claude claude-worktree source source-empty-git; do
        h="$(new_home)"
        sh="$(j5_dotfiles "$h" "$layout")" || { bad "$layout: dotfiles repo"; continue; }
        run "$h" bash "$sh" --binary "$BIN" --admin-binary "$ADMIN" --no-hooks --no-symlink
        expect_rc 0 "$layout: --binary from $sh" || continue
        expect_installed "$h" "$BIN" "$ADMIN"
    done
}

# ---- J6: store open failed after install ------------------------------------------

# Fail after the current hop's first DDL. Older hops use a conflicting column;
# the native cutover uses an aborting authority-marker trigger on the genuine
# pre-cutover database. Repair removes only the injected fault.
j6_break_hop() {
    case "$SCHEMA" in
        14)
            J6_FIRST_COLUMN=permission_epoch J6_CONFLICT_COLUMN=observation_version
            "$SQLITE" -batch -init /dev/null "$1" "ALTER TABLE spawns DROP COLUMN permission_epoch;
                ALTER TABLE spawns DROP COLUMN observation_version;
                ALTER TABLE spawns DROP COLUMN display_observation;
                ALTER TABLE spawns DROP COLUMN display_exit;
                ALTER TABLE spawns DROP COLUMN idle_screen_timeout_seconds;
                ALTER TABLE spawns DROP COLUMN pane_sha256;
                ALTER TABLE spawns DROP COLUMN pane_since_ms;
                ALTER TABLE spawns DROP COLUMN pane_epoch;
                ALTER TABLE permission_requests DROP COLUMN owner_launch_token;
                ALTER TABLE permission_requests DROP COLUMN owner_permission_epoch;
                ALTER TABLE permission_requests DROP COLUMN admitted_at;
                ALTER TABLE permission_requests DROP COLUMN fallback_at;
                ALTER TABLE permission_requests DROP COLUMN fallback_basis;" || return 1
            ;;
        15)
            J6_FIRST_COLUMN=codex_turn J6_CONFLICT_COLUMN=codex_turn_ended
            "$SQLITE" -batch -init /dev/null "$1" "ALTER TABLE spawns DROP COLUMN codex_turn;
                ALTER TABLE spawns DROP COLUMN codex_turn_ended;" || return 1
            ;;
        16|17|18|19|20|21)
            local installed
            installed="$("$TS_HELPER" install-write-failure --store "$1" \
                --kind input-authority --id native_input_authority)" || return 1
            J6_FAILURE_HANDLE="$(jq -er '.handle' <<<"$installed")" || return 1
            ;;
        *) bad "j6_break_hop has no failure injection for v$SCHEMA"; return 1 ;;
    esac
    if [[ "$SCHEMA" -lt 16 ]]; then
        "$SQLITE" -batch -init /dev/null "$1" "ALTER TABLE spawns ADD COLUMN $J6_CONFLICT_COLUMN TEXT GENERATED ALWAYS AS (NULL) VIRTUAL;" || return 1
    fi
    "$SQLITE" -batch -init /dev/null "$1" "
        INSERT INTO spawns(instance_id,state,cwd,tmux_session_name,relay_mode,agent,family_state,family_settled_state,family_changed_ms) VALUES ('j6','ended','/tmp','ad-j6','off','claude','waiting','waiting',0);
        INSERT INTO permission_requests(instance_id,request_token,tool_name,tool_input,main_turn_end_eligible) VALUES ('j6','aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa','Bash','{}',1);"
}
j6_repair_hop() {
    if [[ "$SCHEMA" -ge 16 ]]; then
        "$TS_HELPER" remove-write-failure --store "$1" --handle "$J6_FAILURE_HANDLE" >/dev/null
    else
        "$SQLITE" -batch -init /dev/null "$1" "ALTER TABLE spawns DROP COLUMN $J6_CONFLICT_COLUMN;"
    fi
}

# j6_expect_step_failed: the relayed refusal is the cutover's statements
# failing before its commit: schema_step_failed with its own action, nothing
# committed.
J6_ACTION="fix what stopped the schema step, such as disk space, write access or a schema changed by hand, keep the maintenance window, then re-run this release's installer with a new --journal-backup, which finishes any pending schema step, then run migrate-journal with a new --backup-dir until it exits 0 with authority \"sqlite\""
j6_expect_step_failed() {
    expect_advice '"reason":"schema_step_failed"'
    expect_refusal_action "$J6_ACTION"
    expect_advice '"cutover":"not_committed","steps_committed":false'
}

j6_assert_rollback() {
    local db="$J6H/.config/agent-director/state.db"
    [[ "$(db_version "$J6H")" == $PRE_CUTOVER_SCHEMA ]] || bad "failed migration stamped v$SCHEMA"
    [[ "$("$SQLITE" -batch -init /dev/null "$db" '.sha3sum --schema')" == "$J6_BEFORE" ]] || bad "failed migration changed schema or data"
    if [[ "$SCHEMA" -ge 16 ]]; then
        [[ "$("$SQLITE" -batch -init /dev/null "$db" "SELECT count(*) FROM sqlite_master WHERE name IN ('input_launches','input_attempts','input_imports'); SELECT count(*) FROM store_meta WHERE key='native_input_authority';")" == $'0\n0' ]] \
            || bad "failed cutover retained native DDL or authority"
    else
        [[ "$("$SQLITE" -batch -init /dev/null "$db" "SELECT count(*) FROM pragma_table_info('spawns') WHERE name='$J6_FIRST_COLUMN';")" == 0 ]] \
            || bad "failed migration retained its first column addition ($J6_FIRST_COLUMN)"
    fi
}

# j6_failing_migration [pre-0.11.0]: install BIN_OLD and ADMIN_OLD (with
# pre-0.11.0, then make that an install from before 0.11.0: j11_pre_admin),
# lay a genuine pre-cutover store with an injected transactional failure
# (j6_break_hop), and run J6ARGV, an upgrade with --keep-prior, into that
# failure; leaves HOME in J6H.
j6_failing_migration() {
    J6H="$(new_home)"
    run "$J6H" bash "$LOOSE" --binary "$BIN_OLD" --admin-binary "$ADMIN_OLD" --no-hooks --no-symlink
    expect_rc 0 "first install" || return 1
    if [[ "${1:-}" == pre-0.11.0 ]]; then j11_pre_admin "$J6H" || return 1; fi
    pre_cutover_store "$J6H/.config/agent-director/state.db" || { bad "damage store"; return 1; }
    j6_break_hop "$J6H/.config/agent-director/state.db" || { bad "damage store"; return 1; }
    J6_BEFORE="$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" '.sha3sum --schema')"
    J6ARGV=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --keep-prior --no-hooks --no-symlink)
    run_journal "$J6H" "${J6ARGV[@]}"
    if [[ "${1:-}" == pre-0.11.0 ]]; then
        expect_exit5 ErrJournalMigrationRefused "migration step fails and restores" || return 1
        expect_advice "install.sh: the cutover was refused before changing the previous install's store; the previous install was put back as it was before the run."
        expect_advice "Fix the reported cause, then re-run this release's installer with a new backup directory:"
        cmp -s "$J6H/.config/agent-director/bin/agent-director" "$BIN_OLD" || bad "restore did not put back the old CLI"
        [[ ! -e "$J6H/.config/agent-director/admin/agent-director-admin" ]] || bad "restore retained the newly installed administrator"
        [[ ! -e "$(sentinel "$J6H")" ]] || bad "restore retained the run's sentinel"
    else
        expect_exit5 ErrJournalMigrationIncomplete "migration step fails" || return 1
        expect_advice "install.sh: the cutover did not commit; this release stays installed."
        expect_advice "The administrator installed before the run ($J6H/.config/agent-director/admin/agent-director-admin) does not predate the cutover, so there is no earlier release to put back."
        expect_advice "To complete forward, fix the reported cause, then re-run this release's installer with a new backup directory:"
        expect_installed "$J6H" "$BIN" "$ADMIN"
        [[ -f "$(sentinel "$J6H")" ]] || bad "the authorized migration's sentinel is gone after the failed open"
    fi
    j6_expect_step_failed
    j6_assert_rollback
}

# J6: "fix what stopped the schema step, such as disk space, write access or a
# schema changed by hand, keep the maintenance window, then re-run this
# release's installer with a new --journal-backup, which finishes any pending
# schema step, then run migrate-journal with a new --backup-dir until it exits
# 0 with authority "sqlite"", the relayed schema_step_failed action. Repeat the
# failing transaction with a fresh exclusive backup, then remove only the
# injected fault, re-run the installer and then migrate-journal. The sentinel alone
# cannot authorize the early probe (b.7b4, b.dzw; native cutover contract).
test_J6_MigrationFailedRerunRetries() {
    j6_failing_migration || return
    run_journal "$J6H" "${J6ARGV[@]}" # the cause still holds: the same refusal
    expect_exit5 ErrJournalMigrationIncomplete "re-run while the step's cause still holds" || return
    j6_expect_step_failed
    expect_advice "To complete forward, fix the reported cause, then re-run this release's installer with a new backup directory:"
    j6_assert_rollback
    [[ "$(db_version "$J6H")" == $PRE_CUTOVER_SCHEMA ]] || bad "store moved off v$PRE_CUTOVER_SCHEMA on a failed re-run"
    j6_repair_hop "$J6H/.config/agent-director/state.db" || { bad "repair store"; return; }
    run_journal "$J6H" "${J6ARGV[@]}"
    expect_rc 0 "re-run once the cause is gone" || return
    [[ "$(db_version "$J6H")" == "$SCHEMA" ]] || bad "store at v$(db_version "$J6H"); want v$SCHEMA"
    [[ ! -e "$(sentinel "$J6H")" ]] || bad "sentinel not consumed by the successful migration"
    [[ "$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" "SELECT main_turn_end_eligible FROM permission_requests WHERE instance_id='j6';")" == 1 ]] \
        || bad "corrected retry did not preserve the historical main request"
    [[ "$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" "SELECT count(*) FROM pragma_table_info('spawns') WHERE name IN ('codex_startup','claude_capacity') AND type='TEXT' AND \"notnull\"=0 AND dflt_value IS NULL;")" == 2 ]] \
        || bad "corrected retry did not add both nullable provenance columns"
    [[ "$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" "SELECT codex_startup IS NULL AND claude_capacity IS NULL FROM spawns WHERE instance_id='j6';")" == 1 ]] \
        || bad "corrected retry fabricated provenance for the historical spawn"
    [[ "$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" "SELECT family_state || '|' || family_settled_state || '|' || family_changed_ms FROM spawns WHERE instance_id='j6';")" == 'waiting|waiting|0' ]] \
        || bad "corrected retry changed the historical row's family history"
    if [[ "$SCHEMA" == 14 ]]; then
        [[ "$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" "SELECT permission_epoch=0 AND observation_version=0 AND display_observation IS NULL AND display_exit IS NULL AND idle_screen_timeout_seconds IS NULL AND pane_sha256 IS NULL AND pane_since_ms IS NULL AND pane_epoch IS NULL FROM spawns WHERE instance_id='j6';")" == 1 ]] \
            || bad "corrected retry fabricated permission observations, a pane baseline or a timeout override for the historical spawn"
        [[ "$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" "SELECT owner_launch_token IS NULL AND owner_permission_epoch IS NULL AND admitted_at IS NULL AND fallback_at IS NULL AND fallback_basis IS NULL FROM permission_requests WHERE instance_id='j6';")" == 1 ]] \
            || bad "corrected retry fabricated historical ownership or fallback facts"
    fi
    if [[ "$SCHEMA" == 15 || "$SCHEMA" -ge 16 ]]; then
        [[ "$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" "SELECT count(*) FROM pragma_table_info('spawns') WHERE name IN ('codex_turn','codex_turn_ended') AND type='TEXT' AND \"notnull\"=0 AND dflt_value IS NULL;")" == 2 ]] \
            || bad "corrected retry did not add both nullable Codex turn columns"
        [[ "$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" "SELECT codex_turn IS NULL AND codex_turn_ended IS NULL FROM spawns WHERE instance_id='j6';")" == 1 ]] \
            || bad "corrected retry fabricated a Codex turn for the historical spawn"
    fi
    if [[ "$SCHEMA" -ge 19 ]]; then
        [[ "$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" "SELECT count(*) FROM pragma_table_info('spawns') WHERE name IN ('state_evidence','settled_evidence','process_evidence','display_evidence') AND type='TEXT' AND \"notnull\"=0 AND dflt_value IS NULL;")" == 4 ]] \
            || bad "corrected retry did not add the three nullable evidence columns"
        [[ "$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" "SELECT state_evidence IS NULL AND settled_evidence IS NULL AND process_evidence IS NULL AND display_evidence IS NULL FROM spawns WHERE instance_id='j6';")" == 1 ]] \
            || bad "corrected retry fabricated main-field evidence for the historical spawn"
    fi
    if [[ "$SCHEMA" -ge 21 ]]; then
        [[ "$("$SQLITE" -batch -init /dev/null "$J6H/.config/agent-director/state.db" "SELECT count(*) FROM spawns s JOIN busy_conversations c ON c.conversation_id = s.busy_conversation_id JOIN busy_send_launches l ON l.conversation_id = c.conversation_id WHERE s.instance_id='j6' AND c.publication='published' AND l.phase='current' AND l.kind='migrated' AND s.turn_starts=0;")" == 1 ]] \
            || bad "corrected retry did not record the historical spawn's one conversation and current Launch"
    fi
    local ran="  schema  : authorized migration v$PRE_CUTOVER_SCHEMA→v$SCHEMA (sentinel $(sentinel "$J6H"))"
    grep -qxF "$ran" "$OUT" || bad "no \"$ran\" line: $(grep -F "  schema  : " "$OUT")"
    grep -qF "no migration authorization needed" "$OUT" && bad "step 3 says no migration was needed after its probe ran one"
    grep -qxF "  schema  : migration verified — state.db now at v$SCHEMA" "$OUT" \
        || bad "step 5 did not verify the migration the probe ran: $(flat "$OUT")"
    journal_verify "$J6H"
}

# J6 with --keep-prior: re-running as advised keeps the rollback copies of the
# pair installed before this install and says so (b.2wk); rolling both back
# then restores that pair, stamps matching.
test_J6_RerunKeepsPriorRollbackCopy() {
    j6_failing_migration || return
    j11_paths "$J6H"
    cmp -s "$J11C.prior" "$BIN_OLD" || bad "first run did not snapshot the old agent-director"
    cmp -s "$J11A.prior" "$ADMIN_OLD" || bad "first run did not snapshot the old agent-director-admin"
    run_journal "$J6H" "${J6ARGV[@]}"
    expect_exit5 ErrJournalMigrationIncomplete "advised re-run while the step's cause still holds" || return
    j11_not_snapshotted "prior   " "kept $J11C.prior" "$J11_SAME_PAIR"
    j11_not_snapshotted "admin prior" "kept $J11A.prior" "$J11_SAME_PAIR"
    cmp -s "$J11C.prior" "$BIN_OLD" \
        || bad "after the advised re-run agent-director.prior is no longer the pre-install binary (rollback copy lost)"
    cmp -s "$J11A.prior" "$ADMIN_OLD" \
        || bad "after the advised re-run agent-director-admin.prior is no longer the pre-install binary (rollback copy lost)"
    j11_roll_back_both "$J6H" 0.0.1-advice-old
}

# J6 with --keep-prior on an upgrade from before 0.11.0
# (test_J11_KeepPriorNoAdminRemoveIt's setup): each refusal restores the old
# CLI and removes the added administrator and sentinel. A retry snapshots the
# restored CLI again; fixing only the reported cause then completes the upgrade.
test_J6_RerunPreAdminUpgradeKeepsRemoveAdvice() {
    j6_failing_migration pre-0.11.0 || return
    j11_paths "$J6H"
    grep -qxF "  prior   : snapshotted to $J11C.prior" "$OUT" || bad "first run: no agent-director prior line: $(flat "$OUT")"
    grep -qxF "  admin prior: none (no agent-director-admin was installed); to roll back, remove $J11A" "$OUT" \
        || bad "first run: no remove-it admin prior line: $(flat "$OUT")"
    run_journal "$J6H" "${J6ARGV[@]}"
    expect_exit5 ErrJournalMigrationRefused "advised re-run while the step's cause still holds" || return
    grep -qxF "  prior   : snapshotted to $J11C.prior" "$OUT" || bad "retry did not snapshot the restored CLI"
    grep -qxF "  admin prior: none (no agent-director-admin was installed); to roll back, remove $J11A" "$OUT" || bad "retry did not recognize the absent administrator"
    cmp -s "$J11C.prior" "$BIN_OLD" \
        || bad "after the advised re-run agent-director.prior is no longer the pre-install binary (rollback copy lost)"
    [[ ! -e "$J11A.prior" ]] || bad "the advised re-run left $J11A.prior, which would pair wrongly"
    cmp -s "$J11C" "$BIN_OLD" || bad "restored agent-director is not the old one"
    [[ ! -e "$J11A" ]] || bad "agent-director-admin left after the restore"
    [[ ! -e "$(sentinel "$J6H")" ]] || bad "sentinel left after the restore"
    j6_assert_rollback
    j6_repair_hop "$J6H/.config/agent-director/state.db" || { bad "repair store"; return; }
    run_journal "$J6H" "${J6ARGV[@]}"
    expect_rc 0 "retry after the cause is fixed" || return
    expect_installed "$J6H" "$BIN" "$ADMIN"
    [[ "$(db_version "$J6H")" == "$SCHEMA" ]] || bad "successful retry did not finish migration"
}

# J6: "If state.db is NEWER than this binary (ErrSchemaMismatch), install a
# newer agent-director instead."
test_J6_NewerStoreInstallNewer() {
    local h; h="$(new_home)"
    run "$h" bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-hooks --no-symlink
    expect_rc 0 "first install" || return
    "$SQLITE" -batch -init /dev/null "$h/.config/agent-director/state.db" "PRAGMA user_version = $((SCHEMA + 1));"
    run "$h" bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-hooks --no-symlink
    expect_exit5 ErrSchemaMismatch "store newer than the binary" || return
    local none="  schema  : state.db at v$((SCHEMA + 1)); no migration authorization needed"
    grep -qxF "$none" "$OUT" || bad "no \"$none\" line: $(grep -F "  schema  : " "$OUT")"
    expect_advice "ErrSchemaMismatch"
    expect_advice "If state.db is NEWER than this binary (ErrSchemaMismatch), install a newer agent-director instead."
    run "$h" bash "$LOOSE" --binary "$BIN_NEWER" --admin-binary "$ADMIN" --no-hooks --no-symlink
    expect_rc 0 "install a newer agent-director" && expect_installed "$h" "$BIN_NEWER" "$ADMIN"
    run "$h" "$h/.config/agent-director/bin/agent-director" list
    expect_rc 0 "list with the newer binary"
}

# ---- J7: migration verification failed, or state.db's version unreadable ------

J7ARGV=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-hooks --no-symlink)
# J7FULL: J7ARGV with the steps after step 5 that it skips run too: hook
# injection, the config.toml merge and MCP registration. A test makes it its
# J7ARGV with `local -a J7ARGV=("${J7FULL[@]}")`.
J7FULL=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-symlink --register-mcp)

# j7_config: when J7_BUSY_MS is set, J7H's config.toml sets [store]
# busy_timeout_ms to it, the wait the reads and the check commands install.sh
# prints use (b.c7f).
j7_config() {
    [[ -n "${J7_BUSY_MS:-}" ]] || return 0
    mkdir -p "$J7H/.config/agent-director" && printf '[store]\nbusy_timeout_ms = %s\n' "$J7_BUSY_MS" >"$J7H/.config/agent-director/config.toml"
}

# j7_timeout: the busy timeout install.sh's check commands wait (.timeout):
# J7_BUSY_MS, or the default.
j7_timeout() { printf '%s' "${J7_BUSY_MS:-10000}"; }

# j7_installed: a new HOME in J7H (with j7_config's config) with J7ARGV installed.
j7_installed() {
    J7H="$(new_home)"
    j7_config
    run_journal "$J7H" "${J7ARGV[@]}"
    expect_rc 0 "first install"
}

# j7_older_store: j7_installed, then a genuine pre-cutover fixture so the next
# explicitly authorized install migrates it.
j7_older_store() {
    j7_installed || return 1
    pre_cutover_store "$J7H/.config/agent-director/state.db"
}

# Rename advice needs a store preceding the immutable v8→v9 naming hop.
j7_pre_rename_store() {
    j7_installed || return 1
    local hop
    hop="$(sed -n 's/^AGENT_RENAME_HOP_VERSION=\([0-9][0-9]*\)$/\1/p' "$INSTALL_SRC")"
    [[ "$hop" == 9 ]] || { bad "unexpected agent-rename hop: $hop"; return 1; }
    pre_cutover_store "$J7H/.config/agent-director/state.db" "$HERE/testdata/v0.11.1-store.sql" || return 1
    PRE_RENAME_SCHEMA=$(db_version "$J7H")
}

# j7_run <call> [<answer> [<stderr> [<status> [<query substring> [<phase>]]]]]:
# run J7ARGV in J7H with matching sqlite3 call <call>
# (default match user_version: 1 is step 2's existing-store read, the next step
# 5's; 0 none) printing <stderr> on stderr, then <answer>, and exiting <status>
# (default 0). Given no <stderr> and an empty or no <answer>, it fails as when a
# lock outlasts its busy timeout.
j7_run() {
    ln -sf "$SQLITE_SHIM" "$TOOLBOX/sqlite3"
    FAKE_SQLITE3_FAIL_CALL="$1" FAKE_SQLITE3_ANSWER="${2:-}" FAKE_SQLITE3_ERR="" FAKE_SQLITE3_RC=0
    FAKE_SQLITE3_MATCH="${5:-user_version}" FAKE_SQLITE3_PHASE="${6:-runtime}"
    if [[ $# -ge 3 ]]; then
        FAKE_SQLITE3_ERR="$3" FAKE_SQLITE3_RC="${4:-0}"
    elif [[ -z "$FAKE_SQLITE3_ANSWER" ]]; then
        FAKE_SQLITE3_ERR="$SHIM_LOCK_ERR" FAKE_SQLITE3_RC=5
    fi
    rm -f "$J7H.sqlite3-calls" # count from 1
    run_journal "$J7H" "${J7ARGV[@]}"
    ln -sf "$SQLITE" "$TOOLBOX/sqlite3"
    FAKE_SQLITE3_FAIL_CALL=0 FAKE_SQLITE3_ANSWER="" FAKE_SQLITE3_ERR="" FAKE_SQLITE3_RC=0 FAKE_SQLITE3_MATCH=user_version FAKE_SQLITE3_PHASE=runtime
}

# j7_verify_fails <version>: an older store, and an install whose verification
# read answers <version>: exit 5, step 5's failure, ErrSchemaVerifyFailed.
j7_verify_fails() {
    j7_older_store || return 1
    j7_run 2 "$1"
    expect_exit5 ErrSchemaVerifyFailed "verification read answered \"$1\"" || return 1
    expect_advice "schema migration verification FAILED"
}

# j7_unreadable <advice> [<next>]: <next> (default: sqlite3's own error,
# indented) the line after the <unreadable> line, <advice> word for word, and no
# pointer to a human (time may resolve a lock, b.ady).
j7_unreadable() {
    local reason want="${2:-    $SHIM_LOCK_ERR}"
    reason="$(grep -xF -A1 "  actual   user_version: <unreadable>" "$ERR" | tail -n +2)"
    [[ "$reason" == "$want" ]] || bad "the line after \"<unreadable>\" is \"$reason\"; want \"$want\""
    expect_advice "$1"
    if grep -qF "contact the maintainers" "$ERR"; then
        bad "the unreadable-version failure tells the operator to contact the maintainers"
    fi
}

# j7_schema_unreadable: stdout's state.db line shows <unreadable>, never a bare
# "(schema v)" (b.n5a).
j7_schema_unreadable() {
    grep -qF "at $J7H/.config/agent-director/state.db (schema <unreadable>)" "$OUT" \
        || bad "no \"(schema <unreadable>)\" state.db line: $(flat "$OUT")"
}

# j7_warned <next>: step 5's warning for a read that gave no version with no
# migration expected, its advice word for word, <next> (as for j7_unreadable)
# the line after "<unreadable>", no failure wording, stdout's state.db line at
# <unreadable>, and the install carried on past step 5: hooks, this run's
# config.toml merge and MCP preservation advice done (J7FULL), with no
# add/remove for the stand-in's unreadable registration, and the install's last
# line printed (b.xd9).
j7_warned() {
    local want="install.sh: warning: state.db's schema version is unreadable after the store open" db line
    db="$(printf %q "$J7H/.config/agent-director/state.db")"
    [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
    j7_unreadable "The store open (agent-director list) succeeded and no migration was authorized, so the install carries on. Check the version later with: sqlite3 -batch -init /dev/null -cmd \".timeout $(j7_timeout)\" $db \"PRAGMA user_version;\"" "$1"
    # The schedule warning (b.wur) that ends stderr when nothing is scheduled is
    # not about this step: look at what comes before it.
    if sed '/^install\.sh: WARNING: could not find active --schedule entries for both /,$d' "$ERR" | grep -qiE 'FAILED|could not|re-run'; then
        bad "the warning speaks as if the install failed: $(flat "$ERR")"
    fi
    j7_schema_unreadable
    for line in "  hooks   : injected into $J7H/.claude/settings.json" \
        "  mcp     : could not read the registration from this directory as one this installer can re-point (it names the old directory's binary with other arguments or an environment, or its text was not as expected); it was left as it is. To re-point one that names the old directory (use the scope that 'mcp get agent-director' shows, and keep any arguments or environment you set):" \
        "install.sh: done. Try: $(expected_help_command "$J7H")"; do
        grep -qxF "$line" "$OUT" || bad "no \"$line\" line: the install stopped at step 5: $(flat "$OUT")"
    done
    for line in "    claude mcp remove agent-director -s <scope>" \
        "    claude mcp add agent-director -s <scope> -- $(printf %q "$J7H/.config/agent-director/bin/agent-director") serve --stdio"; do
        grep -qxF "$line" "$OUT" || bad "no manual repoint advice: $line"
    done
    grep -qxF 'mcp get agent-director' "$J7H.claude-calls" || bad "MCP registration was not checked"
    if grep -qE '^mcp (add|remove)( |$)' "$J7H.claude-calls"; then
        bad "the unreadable registration was changed instead of preserved"
    fi
    grep -qE '^  config  : (merged|created) ' "$OUT" \
        || bad "no \"config  : merged/created\" line: this run skipped the config merge: $(flat "$OUT")"
    expect_installed "$J7H" "$BIN" "$ADMIN"
}

# j7_mismatch: j7_verify_fails with the verification read answering the
# pre-migration version; checks its advice (state.db's path shell-quoted).
j7_mismatch() {
    local t="$SCHEMA" a="$PRE_CUTOVER_SCHEMA" db
    j7_verify_fails "$a" || return 1
    db="$(printf %q "$J7H/.config/agent-director/state.db")"
    expect_advice "actual user_version: $a"
    expect_advice "The store open (agent-director list) succeeded, and a successful open leaves state.db at v$t: any authorized migration has run, and its sentinel is consumed. Yet the read after the open gives v$a: state.db changed after the open, or the read is wrong. Check its version now: sqlite3 -batch -init /dev/null -cmd \".timeout $(j7_timeout)\" $db \"PRAGMA user_version;\" A re-run of this install reads the version again: below v$t it brings state.db to v$t again, above v$t it stops at the store open (ErrSchemaMismatch), and at v$t it finishes the install. If a re-run fails this same way, contact the maintainers."
}

# j7_rerun_verified: re-run J7ARGV with the real sqlite3; it reads and verifies
# the migrated store.
j7_rerun_verified() {
    run_journal "$J7H" "${J7ARGV[@]}"
    expect_rc 0 "$1" || return
    grep -qF "(schema v$SCHEMA)" "$OUT" || bad "the re-run did not read the store's version: $(flat "$OUT")"
    [[ "$(db_version "$J7H")" == "$SCHEMA" ]] || bad "store at v$(db_version "$J7H"); want v$SCHEMA"
}

# J7: "A re-run of this install reads the version again: below v<T> it
# brings state.db to v<T> again, above v<T> it stops at the store open
# (ErrSchemaMismatch), and at v<T> it finishes the install." with state.db set
# to each after a readable user_version != target (b.wt9). Contacting the
# maintainers is a human step; not followed.
test_J7_VersionMismatchRerun() {
    local version
    for version in $PRE_CUTOVER_SCHEMA $((SCHEMA + 1)) "$SCHEMA"; do
        j7_mismatch || continue
        if ((version < SCHEMA)); then
            pre_cutover_store "$J7H/.config/agent-director/state.db" || continue
        else
            "$SQLITE" -batch -init /dev/null "$J7H/.config/agent-director/state.db" "PRAGMA user_version = $version;"
        fi
        if ((version > SCHEMA)); then
            run_journal "$J7H" "${J7ARGV[@]}"
            expect_exit5 ErrSchemaMismatch "v$version: re-run" || continue
            [[ "$(line_after "install.sh: store open (agent-director list) failed after install")" == *'"err_name":"ErrSchemaMismatch"'* ]] \
                || bad "v$version: the re-run did not stop at the store open with ErrSchemaMismatch: $(flat "$ERR")"
            [[ "$(db_version "$J7H")" == "$version" ]] || bad "v$version: store moved to v$(db_version "$J7H")"
            continue
        fi
        j7_rerun_verified "v$version: re-run" || continue
        if ((version < SCHEMA)); then
            grep -qF "authorized migration v$version→v$SCHEMA " "$OUT" || bad "v$version: the re-run did not authorize the migration: $(flat "$OUT")"
            [[ ! -e "$(sentinel "$J7H")" ]] || bad "v$version: sentinel left after the re-run"
        fi
    done
}

# J7: "a successful open leaves state.db at v<T>: any authorized migration has
# run, and its sentinel is consumed. ... Check its version now:
# <command>" (a readable user_version != target, b.wt9): run the command as
# printed, under a plain HOME and one whose path holds shell characters, and
# with [store] busy_timeout_ms set, whose wait the command takes (b.c7f).
test_J7_VersionMismatchCheckVersion() {
    local HOME_TAG J7_BUSY_MS spec cmd
    for spec in "|" "\$x\`y\`'q\"z.|" "|1234"; do
        IFS='|' read -r HOME_TAG J7_BUSY_MS <<<"$spec"
        j7_mismatch || continue
        grep -qF "authorized migration v$PRE_CUTOVER_SCHEMA→v$SCHEMA " "$OUT" || bad "HOME $J7H: the install authorized no migration: $(flat "$OUT")"
        if compgen -G "$(sentinel "$J7H")*" >/dev/null; then
            bad "HOME $J7H: the sentinel was not consumed: $(compgen -G "$(sentinel "$J7H")*")"
        fi
        cmd="$(line_after "Check its version now:")"
        [[ -n "$cmd" ]] || { bad "HOME $J7H: no advised check command"; continue; }
        run "$J7H" bash -c "$cmd"
        expect_rc 0 "advised: $cmd" || continue
        [[ "$(cat "$OUT")" == "$SCHEMA" ]] || bad "HOME $J7H: the advised check prints \"$(cat "$OUT")\"; want $SCHEMA (state.db at v$SCHEMA)"
    done
}

# J7: "Check the version later with: <command>" when step 5's read of a fresh
# or already-current store, no migration expected, gives no version: it fails
# (a lock outlasting its busy timeout) or prints no whole number (JSON, b.hk7).
# The install warns and carries on (b.xd9). Once the read works, the command
# as printed prints the store's version: each case under a plain HOME, and a
# fresh store's failed read under one whose path holds shell characters (the
# quoting depends on neither the store nor the read's output), and with
# [store] busy_timeout_ms set, whose wait the command takes (b.c7f). A current
# store's JSON read: test_J7_NotAVersionAfterOpenRerun's re-run.
test_J7_UnreadableAfterOpenCheckVersion() {
    local -a J7ARGV=("${J7FULL[@]}") # the steps after step 5 run too
    local HOME_TAG J7_BUSY_MS spec store answer call what cmd json="[{\"user_version\":$SCHEMA}]"
    for spec in "|fresh||" "|current||" "|fresh|$json|" "\$x\`y\`'q\"z.|fresh||" "|fresh||1234" "|current||2500"; do
        IFS='|' read -r HOME_TAG store answer J7_BUSY_MS <<<"$spec"
        case "$store" in
            fresh) J7H="$(new_home)" call=1; j7_config ;; # no state.db: step 5's read is the first
            current) j7_installed || continue; call=2 ;;
        esac
        what="$store store, step 5's read failed"
        [[ -n "$answer" ]] && what="$store store, step 5's read printed \"$answer\""
        j7_run "$call" "$answer"
        expect_rc 0 "$what" || continue
        j7_warned "    ${answer:-$SHIM_LOCK_ERR}"
        cmd="$(line_after "Check the version later with:")"
        [[ -n "$cmd" ]] || { bad "HOME $J7H, $what: no advised check command"; continue; }
        run "$J7H" bash -c "$cmd"
        expect_rc 0 "HOME $J7H, $what: advised: $cmd" || continue
        [[ "$(cat "$OUT")" == "$SCHEMA" ]] || bad "HOME $J7H, $what: the advised check prints \"$(cat "$OUT")\"; want $SCHEMA (state.db at v$SCHEMA)"
    done
}

# J7: "Re-running this install retries the read." when step 2's or step 5's
# read fails: it exits nonzero (under a lock, or after printing a version, which
# then counts for nothing, alone or after an error) or exits 0 printing nothing.
# The report shows all the read printed, in order, and no pointer to a human
# (time may resolve a lock, b.ady). A failed step-2 read names state.db, does not
# take it for a fresh create and authorizes nothing, the store left as it was
# (b.n5a). TMPDIR is full throughout: the reads need no temp file, so mktemp is
# never asked for one there, sqlite3's error is still shown, and the re-run
# verifies the store (b.wfe, b.rfn). Per case <call>|<stdout>|<stderr>|<status>.
test_J7_FailedReadRerun() {
    local call out err rc what want could printed
    while IFS='|' read -r call out err rc <&3; do
        what="read $call (stdout \"$out\", stderr \"$err\", exit $rc)"
        PATH_EXTRA=""
        j7_older_store || continue
        PATH_EXTRA="$MKTEMP_FAILS"
        rm -f "$MKTEMP_REFUSALS"
        j7_run "$call" "$out" "$err" "$rc"
        expect_exit5 ErrVersionUnreadable "$what" || continue
        want="install.sh: reading state.db's schema version FAILED"
        could="tell whether state.db needs a migration. No migration was authorized."
        if [[ "$call" == 2 ]]; then
            want="install.sh: schema migration verification FAILED" could="check the migration."
            j7_schema_unreadable
        else
            grep -qxF "  state.db: $J7H/.config/agent-director/state.db" "$ERR" || bad "$what: the failure does not name state.db: $(flat "$ERR")"
            if grep -qF "no existing state.db" "$OUT"; then
                bad "$what: an existing state.db reported as a fresh create: $(flat "$OUT")"
            fi
            [[ ! -e "$(sentinel "$J7H")" ]] || bad "$what: a migration was authorized without the store's version"
            [[ "$(db_version "$J7H")" == $PRE_CUTOVER_SCHEMA ]] || bad "$what: store moved off v$PRE_CUTOVER_SCHEMA: v$(db_version "$J7H")"
        fi
        [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "$what: first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
        grep -qxF "  actual   user_version: <unreadable>" "$ERR" || bad "$what: no <unreadable> line: $(flat "$ERR")"
        printed="$({ [[ -z "$err" ]] || echo "$err"; [[ -z "$out" ]] || echo "$out"; } | sed 's/^/    /')"
        [[ "$(j7_shown)" == "$printed" ]] \
            || bad "$what: the report shows \"$(j7_shown)\" under \"<unreadable>\"; want all the read printed, \"$printed\""
        expect_advice "Reading state.db's user_version failed, so the install could not $could Re-running this install retries the read."
        if grep -qF "contact the maintainers" "$ERR"; then
            bad "$what: the failure tells the operator to contact the maintainers"
        fi
        j7_rerun_verified "$what: re-run, TMPDIR still full" || continue
        if [[ "$call" == 1 ]]; then
            grep -qxF "  schema  : migration verified — state.db now at v$SCHEMA" "$OUT" \
                || bad "$what: the re-run did not verify the migration: $(flat "$OUT")"
        fi
        if [[ -s "$MKTEMP_REFUSALS" ]]; then
            bad "$what: install.sh asked mktemp for a temp file in TMPDIR: $(paste -sd' ' "$MKTEMP_REFUSALS")"
        fi
    done 3<<EOF
1||$SHIM_LOCK_ERR|5
1|$PRE_CUTOVER_SCHEMA||10
1|$PRE_CUTOVER_SCHEMA|Error: stepping, disk I/O error (10)|10
2||$SHIM_LOCK_ERR|5
2|$SCHEMA||10
2|||0
EOF
}

# j7_shown: the lines the report (a failure's, or step 5's warning) shows under
# "<unreadable>": all the read printed, stderr and stdout as they came.
j7_shown() {
    awk '/^  (Reading state\.db|The store open)/ { f = 0 } f; $0 == "  actual   user_version: <unreadable>" { f = 1 }' "$ERR"
}

# j7_not_a_version <answer> <cause>: the report of a read that printed <answer>
# (printf %b) shows it under "<unreadable>", gives <cause> and the advice word
# for word, names the sqlite3 on PATH, and never feeds <answer> to a printf %d,
# the version compare or a sentinel (b.hk7).
j7_not_a_version() {
    local want
    want="$(printf '%b\n' "$1" | sed 's/^/    /')"
    [[ "$(j7_shown)" == "$want" ]] || bad "the report shows \"$(j7_shown)\" under \"<unreadable>\"; want the read's output \"$want\""
    expect_advice "$2 sqlite3 on PATH: $TOOLBOX/sqlite3 A re-run gets the same output unless that sqlite3 or state.db changes."
    if grep -qF -e "invalid number" -e "contact the maintainers" "$ERR"; then
        bad "the read's output reached a printf %d or the version compare: $(flat "$ERR")"
    fi
    if [[ "${3:-}" == retained_sentinel ]]; then
        [[ "$(cat "$(sentinel "$J7H")")" == "$J7_RETAINED_SENTINEL" ]] || bad "preexisting current-store sentinel changed"
    elif compgen -G "$(sentinel "$J7H")*" >/dev/null; then
        bad "left in ~/.config/agent-director: $(compgen -G "$(sentinel "$J7H")*")"
    fi
}

# j7_rerun_same <want> <call> [<answer> [<stderr> [<status>]]]: re-run j7_run
# with the arguments after <want>, those the last j7_run had, so with that
# sqlite3 and state.db: exit 0 when <want> is 0, else exit 5 with cause <want>,
# showing the same output.
j7_rerun_same() {
    local want="$1" shown what="re-run with that sqlite3 and state.db unchanged"
    shown="$(j7_shown)"
    shift
    j7_run "$@"
    if [[ "$want" == 0 ]]; then
        expect_rc 0 "$what" || return 1
    else
        expect_exit5 "$want" "$what" || return 1
    fi
    [[ "$(j7_shown)" == "$shown" ]] || bad "the re-run shows \"$(j7_shown)\" under \"<unreadable>\"; the first run showed \"$shown\""
}

# J7: "A re-run gets the same output unless that sqlite3 or state.db changes."
# when step 2's read prints no whole number: a sqlite3 printing a header line
# (as a .headers on ~/.sqliterc does) or a leading zero (08, which printf %d
# rejects as octal; 010, which it reads as 8), one exiting 0 that prints a
# notice on stderr before the version (as -init does without -batch; it joins
# the output, b.rfn), or a store at user_version -1 (which the agent-rename
# gate reads first, as sqlite3, so its own report is the one shown). Nothing is authorized;
# once the one named changes, the re-run migrates (b.hk7). Per case
# <changed>|<stdout>|<stderr>.
test_J7_NotAVersionBeforeOpenRerun() {
    local spec changed call answer err printed stand_in version could want="install.sh: reading state.db's schema version FAILED"
    for spec in "sqlite3|user_version\n$PRE_CUTOVER_SCHEMA|" "sqlite3|08|" "sqlite3|010|" \
        "sqlite3|$PRE_CUTOVER_SCHEMA|-- Loading resources from /dev/null" "state.db|-1|"; do
        IFS='|' read -r changed answer err <<<"$spec"
        printed="${err:+$err\n}$answer" # stderr first, as the stand-in prints them
        j7_older_store || continue
        if [[ "$changed" == sqlite3 ]]; then
            version=$PRE_CUTOVER_SCHEMA call=1 stand_in="$answer"
        else
            version="$answer" call=0 stand_in=""
            "$SQLITE" -batch -init /dev/null "$J7H/.config/agent-director/state.db" "PRAGMA user_version = $version;"
        fi
        j7_run "$call" "$stand_in" "$err" 0
        expect_exit5 ErrVersionUnreadable "step 2's read printed \"$printed\"" || continue
        [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "\"$printed\": first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
        # A store at -1 is no version the gate reads from the file's header
        # (it falls back to sqlite3), so the gate's own report is the one
        # shown, before anything changes; the others reach step 2's read.
        if [[ "$changed" == state.db ]]; then
            could="tell whether config.toml and the templates need the agent-rename migration. Nothing was installed or changed."
        else
            could="tell whether state.db needs a migration. No migration was authorized."
        fi
        j7_not_a_version "$printed" "Reading state.db's user_version printed the output above, not a whole number (0 or more), so the install could not $could"
        j7_rerun_same ErrVersionUnreadable "$call" "$stand_in" "$err" 0 || continue
        [[ "$(db_version "$J7H")" == "$version" ]] || bad "\"$printed\": store moved off v$version: v$(db_version "$J7H")"
        if [[ "$changed" == state.db ]]; then
            pre_cutover_store "$J7H/.config/agent-director/state.db"
        fi
        j7_rerun_verified "\"$printed\": re-run once $changed changed"
    done
}

# J7: "A re-run gets the same output unless that sqlite3 or state.db changes."
# when step 5's read prints no whole number (a sqlite3 printing JSON, as a
# .mode json ~/.sqliterc does, or the target version with a leading zero,
# which the version compare holds different from the target) after an open
# that migrated an older store. That open left state.db at the target, so the
# re-run expects no migration: it shows the same output in step 5's warning
# and finishes the install (b.xd9). The re-run with the real sqlite3 at that
# path verifies it (b.hk7). Fresh and current stores:
# test_J7_UnreadableAfterOpenCheckVersion.
test_J7_NotAVersionAfterOpenRerun() {
    local -a J7ARGV=("${J7FULL[@]}") # the re-run's steps after step 5 run too
    local answer want="install.sh: schema migration verification FAILED"
    for answer in "[{\"user_version\":$SCHEMA}]" "0$SCHEMA"; do
        j7_older_store || continue
        j7_run 2 "$answer"
        expect_exit5 ErrVersionUnreadable "older store, step 5's read printed \"$answer\"" || continue
        [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "\"$answer\": first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
        j7_schema_unreadable
        j7_not_a_version "$answer" "Reading state.db's user_version printed the output above, not a whole number (0 or more), so the install could not check the migration."
        j7_rerun_same 0 2 "$answer" || continue # step 2's read is the first
        j7_warned "    $answer"
        j7_rerun_verified "\"$answer\", re-run with the real sqlite3"
    done
}

# J7: "Re-running this install retries the read." and "A re-run gets the same
# output unless that sqlite3 or state.db changes." when step 3's read after a
# successful probe with a preexisting sentinel gives no version: exit 5 with
# no step-3 verdict (b.dzw). A current store with a stale sentinel reaches this
# retained installer path. The native-input cutover cannot run at the probe;
# J6 and J34 separately assert that it requires the administrator boundary.
# The re-run reads the current store; it does not identify a prior migration.
test_J7_UnreadableAfterProbeRerun() {
    local -a J7ARGV
    local answer before J7_RETAINED_SENTINEL could="tell whether the probe (agent-director list) ran a migration. A sentinel written before this install was beside state.db, and it may have authorized one."
    for answer in "" "[{\"user_version\":$SCHEMA}]"; do
        J7ARGV=("${J7FULL[@]}")
        j7_installed || continue
        J7_RETAINED_SENTINEL="{\"from\":$PRE_CUTOVER_SCHEMA,\"to\":$SCHEMA}"
        printf '%s' "$J7_RETAINED_SENTINEL" >"$(sentinel "$J7H")"
        before="$("$SQLITE" -batch -init /dev/null "$J7H/.config/agent-director/state.db" '.sha3sum --schema')"
        j7_run 2 "$answer" # step 2's read, then step 3's after the probe
        expect_exit5 ErrVersionUnreadable "step 3's read after the probe answered \"$answer\"" || continue
        [[ "$(head -n 1 "$ERR")" == "install.sh: reading state.db's schema version FAILED" ]] \
            || bad "\"$answer\": first stderr line \"$(head -n 1 "$ERR")\""
        grep -qxF "  state.db: $J7H/.config/agent-director/state.db" "$ERR" || bad "\"$answer\": the failure does not name state.db: $(flat "$ERR")"
        if grep -qF "  schema  : " "$OUT"; then
            bad "\"$answer\": a step-3 verdict after its read gave no version: $(grep -F "  schema  : " "$OUT")"
        fi
        if [[ -z "$answer" ]]; then
            j7_unreadable "Reading state.db's user_version failed, so the install could not $could Re-running this install retries the read."
            j7_rerun_same ErrVersionUnreadable 2 "$answer" || continue
            j7_rerun_verified "re-run once the read works"
        else
            j7_not_a_version "$answer" "Reading state.db's user_version printed the output above, not a whole number (0 or more), so the install could not $could" retained_sentinel
            j7_rerun_same ErrVersionUnreadable 2 "$answer" || continue
            j7_rerun_verified "\"$answer\", re-run with the real sqlite3"
        fi
        [[ "$(cat "$(sentinel "$J7H")")" == "$J7_RETAINED_SENTINEL" ]] || bad "current store consumed a stale sentinel"
        [[ "$("$SQLITE" -batch -init /dev/null "$J7H/.config/agent-director/state.db" '.sha3sum --schema')" == "$before" ]] || bad "probe-read failure/retry changed current schema or data"
    done
}

# b.6mh: unlike the stale-sentinel case above, an exact sentinel on a
# non-crossing S-1 store lets the probe migrate and consume it before the
# second sqlite3 read fails. The Go driver supplies a genuine released DB;
# standalone runs may supply the same ADVICE_FOLLOW_PRIOR_STORE fixture.
test_J7_MigratedProbeReadRerun() {
    if [[ -z "${ADVICE_FOLLOW_PRIOR_STORE:-}" ]]; then
        echo "    SKIP: run TestAdviceFollow_J7_MigratedProbeReadRerun for the genuine prior-store fixture"
        T_SKIPPED=2
        return
    fi
    local -a J7ARGV=("${J7FULL[@]}")
    local answer db prior=$((SCHEMA - 1))
    for answer in "" "[{\"user_version\":$SCHEMA}]"; do
        j7_installed || continue
        db="$J7H/.config/agent-director/state.db"
        "$SQLITE" -batch -init /dev/null "$ADVICE_FOLLOW_PRIOR_STORE" ".backup \"$db\"" \
            || { bad "copy genuine prior store"; continue; }
        [[ "$(db_version "$J7H")" == "$prior" && "$prior" -ge 16 ]] \
            || { bad "fixture must be a non-crossing v$prior store"; continue; }
        printf '{"from":%s,"to":%s}' "$prior" "$SCHEMA" >"$(sentinel "$J7H")"
        j7_run 2 "$answer"
        expect_exit5 ErrVersionUnreadable "migrating probe, read answered \"$answer\"" || continue
        expect_advice "tell whether the probe (agent-director list) ran a migration."
        if grep -qF "  schema  : " "$OUT"; then
            bad "post-probe read failure printed a step-3 verdict: $(flat "$OUT")"
        fi
        [[ "$(db_version "$J7H")" == "$SCHEMA" ]] || bad "probe did not migrate to v$SCHEMA"
        [[ ! -e "$(sentinel "$J7H")" ]] || bad "probe did not consume its exact sentinel"
        if [[ -z "$answer" ]]; then
            expect_advice "Re-running this install retries the read."
        else
            expect_advice "A re-run gets the same output unless that sqlite3 or state.db changes."
        fi
        expect_advice "A re-run reads the version again; a successful store open leaves state.db at the version this agent-director expects. A re-run that finishes therefore leaves it at that version."
        expect_advice 'If this probe migrated state.db, it consumed the sentinel. A re-run cannot identify that migration: it reports "no migration authorization needed" and prints no "migration verified".'
        j7_rerun_verified "migrating probe, re-run with working sqlite3" || continue
        grep -qxF "  schema  : state.db at v$SCHEMA; no migration authorization needed" "$OUT" \
            || bad "re-run did not report the current store without migration authorization: $(flat "$OUT")"
        if grep -qF "migration verified" "$OUT"; then
            bad "re-run claimed to identify the earlier probe's migration: $(flat "$OUT")"
        fi
    done
}

# J7: "Re-running this install retries the read." when the agent-rename gate's
# own read of an existing store fails (a lock outlasting its busy timeout). The
# gate queries its private snapshot: here a rollback journal with a zeroed
# header sits beside the store, as journal_mode=PERSIST leaves one. The report
# names state.db and its cause, nothing under HOME changes and nothing is
# migrated; the re-run, the lock gone, reads again and migrates config.toml, the
# template and the store.
test_J7_GateReadFailedRerun() {
    local h cfg tpl before
    local could="tell whether config.toml and the templates need the agent-rename migration. Nothing was installed or changed."
    j7_pre_rename_store || return
    h="$J7H" cfg="$J7H/.config/agent-director/config.toml" tpl="$J7H/.config/agent-director/templates/t1.toml"
    mkdir -p "${tpl%/*}"
    printf '[defaults]\ndisable_askuserquestion = true\n' >"$cfg"
    printf 'claude_args = ["--a"]\n' >"$tpl"
    head -c 512 /dev/zero >"$h/.config/agent-director/state.db-journal"
    before="$(j14_snap "$h")"
    j7_run 1 "" "$SHIM_LOCK_ERR" 5 user_version preflight
    expect_exit5 ErrVersionUnreadable "the gate's read failed" || return
    [[ "$(head -n 1 "$ERR")" == "install.sh: reading state.db's schema version FAILED" ]] \
        || bad "first stderr line \"$(head -n 1 "$ERR")\""
    grep -qxF "  state.db: $h/.config/agent-director/state.db" "$ERR" || bad "the failure does not name state.db: $(flat "$ERR")"
    j7_unreadable "Reading state.db's user_version failed, so the install could not $could Re-running this install retries the read."
    [[ "$(j14_snap "$h")" == "$before" ]] || bad "the refusal changed $h: $(diff <(echo "$before") <(j14_snap "$h"))"
    [[ "$(db_version "$h")" == $PRE_RENAME_SCHEMA ]] || bad "store moved off v$PRE_RENAME_SCHEMA: v$(db_version "$h")"
    j7_rerun_verified "re-run once the read works" || return
    grep -qxF "disable_ask_user = true" "$cfg" || bad "the re-run did not migrate config.toml: $(paste -sd'|' "$cfg")"
    [[ "$(<"$tpl")" == "$(printf 'agent_args = ["--a"]\nagent = "claude"')" ]] || bad "the re-run did not migrate the template: $(paste -sd'|' "$tpl")"
}

# ---- J8: required tool missing ---------------------------------------------------

# J8 (b.ufx): "Install <tool> via your package manager ..." and friends: put the tool
# on PATH and re-run the same command. Claude Code is no required tool: a PATH
# without it is J27's "neither agent" refusal, with Codex or [launch] as ways
# on.
test_J8_MissingToolProvideAndRerun() {
    local tool want h argv
    while IFS='|' read -r tool want; do
        h="$(new_home)"
        argv=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-hooks --no-symlink)
        [[ "$tool" == curl ]] && argv=(bash "$LOOSE" --from-release "$REL_TAG" --no-hooks --no-symlink)
        [[ "$tool" == awk ]] && argv=(bash "$LOOSE" --from-release "$REL_TAG" --sha256 "$BIN_SHA" --admin-sha256 "$ADMIN_SHA" --no-hooks --no-symlink)
        mv "$TOOLBOX/$tool" "$ROOT/aside/$tool"
        run "$h" "${argv[@]}"
        mv "$ROOT/aside/$tool" "$TOOLBOX/$tool"
        expect_rc 2 "$tool missing" || continue
        grep -qxF 'install.sh: required tools not found on PATH:' "$ERR" || bad "$tool: missing aggregate header"
        grep -qxF "  $tool" "$ERR" || bad "$tool: missing tool entry"
        expect_advice "$want"
        grep -qxF "  $want" "$ERR" || bad "$tool: advice is not an exact line"
        run "$h" "${argv[@]}"
        expect_rc 0 "re-run with $tool on PATH" || continue
        grep -qx "install.sh: pre-flight OK" "$OUT" || bad "$tool: no \"pre-flight OK\" after the re-run"
        expect_installed "$h" "$BIN" "$ADMIN"
    done <<'EOF'
tmux|Install tmux via your package manager (apt/brew/dnf/etc.).
jq|Install jq via your package manager (we use it to safely edit settings.json).
file|Install file via your package manager (apt install file / brew install file-formula / dnf install file). Required for the --binary architecture probe.
sqlite3|Install sqlite3 via your package manager (apt install sqlite3 / brew install sqlite / dnf install sqlite). Required to read state.db's schema version for the migration flow.
curl|--from-release downloads via curl; install it via your package manager.
cp|Install cp from the coreutils package (apt/brew/dnf install coreutils; macOS supplies the standard utility).
awk|Install an awk package (apt install mawk / brew install gawk / dnf install gawk).
grep|Install grep via your package manager (apt/dnf install grep; macOS supplies it).
sed|Install sed via your package manager (apt/dnf install sed; macOS supplies it).
cmp|Install diffutils via your package manager (apt/dnf install diffutils; macOS supplies cmp).
find|Install findutils via your package manager (apt/dnf install findutils; macOS supplies find).
EOF
}

# J8 (b.ufx): either advertised SHA implementation is sufficient. Remove both,
# then restore only the chosen command and verify both downloaded assets.
test_J8_MissingChecksumProvideEitherAndRerun() {
    local tool h argv
    local want='Checksum verification needs either sha256sum (coreutils package) or shasum (Perl / libdigest-sha-perl package).'
    for tool in sha256sum shasum; do
        h="$(new_home)"
        argv=(bash "$LOOSE" --from-release "$REL_TAG" --sha256 "$BIN_SHA" --admin-sha256 "$ADMIN_SHA" --no-hooks --no-symlink)
        mv "$TOOLBOX/sha256sum" "$ROOT/aside/sha256sum"
        mv "$TOOLBOX/shasum" "$ROOT/aside/shasum"
        run "$h" "${argv[@]}"
        expect_rc 2 "both checksum tools missing"
        grep -qxF 'install.sh: required tools not found on PATH:' "$ERR" || bad "missing aggregate header"
        grep -qxF '  sha256sum or shasum' "$ERR" || bad "missing checksum alternatives entry"
        grep -qxF "  $want" "$ERR" || bad "checksum advice is not an exact line"
        mv "$ROOT/aside/$tool" "$TOOLBOX/$tool"
        run "$h" "${argv[@]}"
        # Restore the other command even when the recovery assertions fail.
        if [[ "$tool" == sha256sum ]]; then
            mv "$ROOT/aside/shasum" "$TOOLBOX/shasum"
        else
            mv "$ROOT/aside/sha256sum" "$TOOLBOX/sha256sum"
        fi
        expect_rc 0 "re-run with only $tool on PATH" || continue
        [[ "$(grep -cxE '  (sha256  |admin sha256): verified' "$OUT")" == 2 ]] || bad "$tool: both assets not verified: $(flat "$OUT")"
        expect_installed "$h" "$BIN" "$ADMIN"
    done
}

# ---- J9: agent-director and agent-director-admin stamps differ or carry no commit (b.vqr)

# J9: "rebuild both first:  make -C <checkout> build": a fresh agent-director
# beside a stale agent-director-admin in the tree's bin/, run and followed
# outside the tree (b.3qt).
test_J9_StampMismatchMakeBuild() {
    local h; h="$(new_home)"
    run_advised "$h" "$TREE" "make build"
    expect_rc 0 "make build in the tree" || return
    cp "$ADMIN_OLD" "$TREE/bin/agent-director-admin"
    local argv=(bash "$TREE_SH" --binary "$TREE/bin/agent-director" --no-hooks --no-symlink)
    run "$h" "${argv[@]}"
    expect_rc 3 "stale agent-director-admin" || return
    expect_advice "install.sh: agent-director and agent-director-admin version stamps differ; refusing to install."
    expect_advice "(0.0.1-advice-old $OLD_COMMIT)"
    expect_advice "rebuild both first: make -C $TREE_PHYS build"
    expect_nothing_installed "$h"
    local cmd; cmd="$(advice_after "rebuild both first:")" || { bad "no advised command"; return; }
    run_advised "$h" "$ROOT" "$cmd"
    expect_rc 0 "advised: $cmd" || return
    run "$h" "${argv[@]}"
    expect_rc 0 "re-run after make build" && expect_installed "$h" "$TREE/bin/agent-director" "$TREE/bin/agent-director-admin"
}

# J9: "or download release: rerun with --from-release (omit --binary and
# --admin-binary)", for an agent-director-admin whose stamp differs from
# agent-director's in version and commit, in commit only, or that has no
# version verb at all: each refused, naming both stamps, with nothing
# installed.
test_J9_StampMismatchFromRelease() {
    local h i admins=("$ADMIN_OLD" "$ADMIN_OTHER_COMMIT" "$NO_VERSION")
    local stamps=("0.0.1-advice-old $OLD_COMMIT" "0.0.2-advice $OTHER_COMMIT" "<no version stamp>")
    for i in "${!admins[@]}"; do
        h="$(new_home)"
        FAKE_CURL_API_TAG=""
        run "$h" bash "$LOOSE" --binary "$BIN" --admin-binary "${admins[$i]}" --no-hooks --no-symlink
        expect_rc 3 "agent-director-admin stamped (${stamps[$i]})" || continue
        expect_advice "install.sh: agent-director and agent-director-admin version stamps differ; refusing to install."
        expect_advice "agent-director : $BIN (0.0.2-advice $CUR_COMMIT)"
        expect_advice "agent-director-admin: ${admins[$i]} (${stamps[$i]})"
        expect_advice "or download release: rerun with --from-release (omit --binary and --admin-binary)"
        expect_nothing_installed "$h"
        FAKE_CURL_API_TAG="$REL_TAG"
        run "$h" bash "$LOOSE" --no-hooks --no-symlink --from-release
        expect_rc 0 "(${stamps[$i]}) rerun with --from-release, no --binary or --admin-binary" && expect_installed "$h" "$BIN" "$ADMIN"
    done
}

# j9_installed_mismatch <how>: j3_installed_skill with BIN_NUL and ADMIN_NUL
# (BIN and ADMIN's stamps, other bytes), then a re-run of J3SK, J9ARGV, that
# pairs the installed agent-director-admin with BIN_OLD, from another build,
# found on PATH (<how> PATH) or given as --binary (<how> --binary) (b.azo):
# check it is refused, naming both stamps, with nothing changed on disk.
j9_installed_mismatch() {
    local src="$ON_PATH/agent-director" before
    j3_installed_skill "$BIN_NUL" "$ADMIN_NUL" || return 1
    J9ARGV=(bash "$J3SK")
    if [[ "$1" == PATH ]]; then PATH_EXTRA="$ON_PATH:$PATH_EXTRA"; else J9ARGV+=(--binary "$BIN_OLD") src="$BIN_OLD"; fi
    before="$(j14_snap "$J3H")"
    run "$J3H" "${J9ARGV[@]}"
    expect_rc 3 "$1: agent-director from another build" || return 1
    expect_advice "install.sh: agent-director and agent-director-admin version stamps differ; refusing to install."
    expect_advice "agent-director : $src (0.0.1-advice-old $OLD_COMMIT)"
    expect_advice "agent-director-admin: $J11A (0.0.2-advice $CUR_COMMIT)"
    [[ "$(j14_snap "$J3H")" == "$before" ]] || bad "$1: the refusal changed $J3H: $(diff <(echo "$before") <(j14_snap "$J3H"))"
}

# J9: "or download release: rerun with --from-release (omit --binary and
# --admin-binary)" in j9_installed_mismatch's refusal: the advised re-run
# installs the release's pair over the installed one.
test_J9_InstalledAdminStampMismatchFromRelease() {
    local how
    for how in PATH --binary; do
        j9_installed_mismatch "$how" || continue
        expect_advice "or download release: rerun with --from-release (omit --binary and --admin-binary)"
        FAKE_CURL_API_TAG="$REL_TAG"
        run "$J3H" bash "$J3SK" --from-release
        FAKE_CURL_API_TAG=""
        expect_rc 0 "$how: rerun with --from-release, no --binary" && expect_installed "$J3H" "$BIN" "$ADMIN"
    done
}

# J9 (b.oo9): from an installed skill, follow the whole build-and-install
# command, replacing only the checkout placeholder; retain the old PATH or
# explicit --binary source so reusing it would fail again.
test_J9_InstalledAdminStampMismatchMakeBuild() {
    local how cmd
    for how in PATH --binary; do
        j9_installed_mismatch "$how" || continue
        expect_advice "rebuild both first: make -C $CHECKOUT build && bash $CHECKOUT/skills/install-agent-director/install.sh"
        cmd="$(advice_after "rebuild both first:")" || { bad "$how: no advised command"; continue; }
        run_advised "$J3H" "$ROOT" "${cmd//"$CHECKOUT"/$TREE}"
        expect_rc 0 "$how: advised: $cmd" && expect_installed "$J3H" "$TREE/bin/agent-director" "$TREE/bin/agent-director-admin"
    done
}

# J9 (b.oo9): unstamped binaries outside the checkout remain untouched by
# make build. The printed command must install the rebuilt pair from TREE.
test_J9_NoCommitStampMakeBuild() {
    local h; h="$(new_home)"
    run "$h" bash "$LOOSE" --binary "$BIN_PLAIN" --admin-binary "$ADMIN_PLAIN" --no-hooks --no-symlink
    expect_rc 3 "no commit stamp" || return
    local want="install.sh: agent-director and agent-director-admin carry no commit stamp, so they cannot be shown to come from the same build; refusing to install."
    [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
    expect_advice "agent-director-admin: $ADMIN_PLAIN (dev unknown)"
    expect_advice "rebuild both first: make -C $CHECKOUT build && bash $CHECKOUT/skills/install-agent-director/install.sh"
    expect_nothing_installed "$h"
    local cmd; cmd="$(advice_after "rebuild both first:")" || { bad "no advised command"; return; }
    run_advised "$h" "$ROOT" "${cmd//"$CHECKOUT"/$TREE}"
    expect_rc 0 "advised: $cmd" && expect_installed "$h" "$TREE/bin/agent-director" "$TREE/bin/agent-director-admin"
}

# J9 (b.oo9): either binary can lack config_dir despite matching commit
# stamps. Follow the printed build-and-install command from no checkout.
test_J9_NoConfigDirMakeBuild() {
    local old="$ROOT/bin/no-config-dir" h which main admin cmd
    (cd "$ROOT/fake-ad" && CGO_ENABLED=0 go build -ldflags "-X main.version=0.0.2-advice -X main.commit=$CUR_COMMIT -X main.noConfigDir=1" -o "$old" .) \
        || { bad "go build (no config_dir fixture)"; return; }
    for which in main admin; do
        h="$(new_home)" main="$BIN" admin="$ADMIN"
        if [[ "$which" == main ]]; then main="$old"; else admin="$old"; fi
        run "$h" bash "$LOOSE" --binary "$main" --admin-binary "$admin" --no-hooks --no-symlink
        expect_rc 3 "$which lacks config_dir" || continue
        expect_advice "install.sh: a binary to install is from an earlier release (its version output lacks config_dir ~/.config/agent-director); refusing to install."
        expect_advice "build both binaries from it: make -C $CHECKOUT build && bash $CHECKOUT/skills/install-agent-director/install.sh"
        expect_nothing_installed "$h"
        cmd="$(advice_after "build both binaries from it:")" || { bad "$which: no advised command"; continue; }
        run_advised "$h" "$ROOT" "${cmd//"$CHECKOUT"/$TREE}"
        expect_rc 0 "$which: advised: $cmd" && expect_installed "$h" "$TREE/bin/agent-director" "$TREE/bin/agent-director-admin"
    done
}

# ---- J10: --from-release of a release before 0.11.0 (b.vqr) ------------------

# J10: "install this release or later: bash $0 --from-release <tag of this
# release or later>" and "or install an earlier release with that release's own
# install.sh (that release's install.sh must support this host), fetched from
# its tag, rather than this one": the missing
# agent-director-admin asset of a release before 0.11.0 is refused at once, with
# no retry and no gh fallback (gh on PATH) and nothing installed; the advised
# release installs both. (The advice names no 0.11.x tag: every 0.11.x is
# refused, as it has no config_dir.)
test_J10_PreAdminReleaseInstallNewer() {
    local h cmd tag=v0.10.0
    h="$(new_home)"
    run "$h" bash "$LOOSE" --help
    expect_rc 0 "install.sh --help" || return
    [[ "$(flat "$OUT")" == *"~/.config/agent-director (an earlier release). Only without layout evidence, install that release with its own install.sh, fetched from its tag and supporting this host; this check reads no store."* ]] \
        || bad "--help lacks exit 3's host-qualified earlier-installer advice: $(flat "$OUT")"
    PATH_EXTRA="$GH_DIR"
    FAKE_CURL_ADMIN_STATUS=404
    run "$h" bash "$LOOSE" --from-release "$tag" --no-hooks --no-symlink
    expect_rc 3 "release $tag, no agent-director-admin asset" || return
    local want="install.sh: --from-release: release $tag has no agent-director-admin binary; refusing to install."
    [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
    grep -qF "asset not yet available" "$ERR" && bad "the agent-director-admin asset was retried"
    grep -qF "gh release download" "$ERR" && bad "the gh fallback was tried"
    expect_advice "- install this release or later: bash $LOOSE --from-release <tag of this release or later>"
    expect_advice "- or install an earlier release with that release's own install.sh (that release's install.sh must support this host), fetched from its tag, rather than this one"
    expect_nothing_installed "$h"
    cmd="$(advice_after "install this release or later: ")" || { bad "no advised command"; return; }
    FAKE_CURL_ADMIN_STATUS="" # the release this install.sh belongs to ships agent-director-admin
    run_advised "$h" "$ROOT" "${cmd/<tag of this release or later>/$REL_TAG}"
    expect_rc 0 "advised: $cmd" && expect_installed "$h" "$BIN" "$ADMIN"
}

# ---- J11: --keep-prior rollback (b.vqr) ------------------------------------------

# j11_paths <home>: set J11C and J11A, the installed agent-director and
# agent-director-admin under home.
j11_paths() {
    J11C="$1/.config/agent-director/bin/agent-director" J11A="$1/.config/agent-director/admin/agent-director-admin"
}

# The reasons --keep-prior gives for snapshotting neither binary (b.2wk): the
# installed pair is already the one being installed, or agent-director is and
# no agent-director-admin is installed.
J11_SAME_PAIR="the installed agent-director and agent-director-admin are already the ones being installed"
J11_SAME_NO_ADMIN="the installed agent-director is already the one being installed, and no agent-director-admin is installed"

# j11_not_snapshotted <label> <outcome> <reason> [<advice>]: stdout has
# --keep-prior's <label> line for a pair it did not snapshot; outcome is
# "kept <target>.prior" or "none", advice what follows the parenthesis.
j11_not_snapshotted() {
    local line="  $1: $2 (not snapshotted: $3)${4:-}"
    grep -qxF "$line" "$OUT" || bad "no \"$line\" line: $(grep -F "prior" "$OUT" | tr '\n' '|')"
}

# j11_pre_admin <home>: make the install under home look like one from before
# 0.11.0: no agent-director-admin, and a stale agent-director-admin.prior.
j11_pre_admin() {
    j11_paths "$1"
    rm -f "$J11A" && cp "$ADMIN" "$J11A.prior" || { bad "make the pre-0.11.0 install"; return 1; }
}

# j11_roll_back_both <home> <version> [<context>]: roll both binaries back with
# `mv <target>.prior <target>`; the rolled-back pair must be a matching pair,
# both version stamps (version and commit) the same and naming <version>.
j11_roll_back_both() {
    local t stamp ctx="${3:+$3: }"
    for t in "$J11C" "$J11A"; do
        mv "$t.prior" "$t" || { bad "${ctx}mv $t.prior $t"; return 1; }
    done
    run "$1" "$J11C" version
    stamp="$(cat "$OUT")"
    [[ "$stamp" == *"\"$2\""* ]] || bad "${ctx}rolled-back agent-director version: $stamp; want $2"
    run "$1" "$J11A" version
    [[ "$(cat "$OUT")" == "$stamp" ]] || bad "${ctx}rolled-back stamps differ: agent-director $stamp, agent-director-admin $(cat "$OUT")"
}

# J11: "Roll back with `mv <target>.prior <target>`" (--keep-prior, install.sh
# --help): an upgrade with --keep-prior snapshots both binaries, and rolling
# both back restores the old pair, whose version stamps match.
test_J11_KeepPriorRollBackBoth() {
    local h t; h="$(new_home)"; j11_paths "$h"
    run "$h" bash "$LOOSE" --help
    expect_rc 0 "install.sh --help" || return
    [[ "$(flat "$OUT")" == *'Roll back with `mv <target>.prior <target>`.'* ]] || bad "--help lacks the rollback advice: $(flat "$OUT")"
    run "$h" bash "$LOOSE" --binary "$BIN_OLD" --admin-binary "$ADMIN_OLD" --no-hooks --no-symlink
    expect_rc 0 "install the old pair" || return
    run "$h" bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --keep-prior --no-hooks --no-symlink
    expect_rc 0 "upgrade with --keep-prior" || return
    grep -qxF "  prior   : snapshotted to $J11C.prior" "$OUT" || bad "no agent-director prior line: $(flat "$OUT")"
    grep -qxF "  admin prior: snapshotted to $J11A.prior" "$OUT" || bad "no agent-director-admin prior line: $(flat "$OUT")"
    for t in "$J11C" "$J11A"; do
        [[ "$(stat -c %a "$t.prior")" == 755 ]] || bad "$t.prior has mode $(stat -c %a "$t.prior"); want 755"
    done
    j11_roll_back_both "$h" 0.0.1-advice-old || return
    cmp -s "$J11C" "$BIN_OLD" || bad "rolled-back agent-director is not the old one"
    cmp -s "$J11A" "$ADMIN_OLD" || bad "rolled-back agent-director-admin is not the old one"
}

# CR5-1: --keep-prior must consume the selected pair before overwriting its
# source files with the installed pair, even through aliases outside the root.
test_J11_KeepPriorSourcesFromPrior() {
    local shell how h c a evidence
    local shells=(bash)
    [[ -z "${AD_TEST_BASH32:-}" ]] || shells+=("$AD_TEST_BASH32")
    for shell in "${shells[@]}"; do
        for how in direct external-alias; do
            echo "    CR5-1: $shell, $how"
            h="$(new_home)"; j11_paths "$h"
            # The shared synthetic admins omit version commands: B is a
            # current-schema legacy install, and the selected older pair A
            # remains valid without establishing publication evidence.
            run "$h" "$shell" "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-hooks --no-symlink
            expect_rc 0 "$shell/$how: install pair B" || continue
            expect_installed "$h" "$BIN" "$ADMIN"
            for evidence in install-contract.json install-initialization.json current versions publications install.lock; do
                [[ ! -e "$h/.config/agent-director/$evidence" && ! -L "$h/.config/agent-director/$evidence" ]] \
                    || { bad "$shell/$how: fixture has layout evidence $evidence"; return; }
            done
            [[ ! -L "$J11C" && ! -L "$J11A" ]] || { bad "$shell/$how: fixture canonical pair is linked"; return; }
            cp "$BIN_OLD" "$J11C.prior" && cp "$ADMIN_OLD" "$J11A.prior" \
                || { bad "$shell/$how: seed pair A in .prior"; return; }
            c="$J11C.prior" a="$J11A.prior"
            if [[ "$how" == external-alias ]]; then
                c="$h/runtime-input" a="$h/admin-input"
                ln -s "$J11C.prior" "$c" && ln -s "$J11A.prior" "$a" \
                    || { bad "$shell/$how: alias .prior inputs"; return; }
            fi
            run "$h" "$shell" "$LOOSE" --keep-prior --binary "$c" --admin-binary "$a" --no-hooks --no-symlink
            expect_rc 0 "$shell/$how: install pair A from .prior" || continue
            # Compare with immutable originals outside the overwritten input
            # paths, so installing B again cannot satisfy these assertions.
            expect_installed "$h" "$BIN_OLD" "$ADMIN_OLD"
            cmp -s "$J11C.prior" "$BIN" || bad "$shell/$how: runtime .prior does not hold pair B"
            cmp -s "$J11A.prior" "$ADMIN" || bad "$shell/$how: admin .prior does not hold pair B"
        done
    done
}

# J11: "Both binaries are snapshotted ..., so rolling back both restores a
# matching pair" (install.sh --help) when only one of the pair changes: the
# snapshot is decided for the pair, not per binary (b.2wk). After an upgrade
# with --keep-prior, installing a pair that differs from the installed one in
# agent-director alone, or in agent-director-admin alone, snapshots both again,
# to the pair installed before this run, and rolling both back restores it.
test_J11_KeepPriorOneChangedSnapshotsBoth() {
    local spec c a changed h
    for spec in "$BIN_NUL|$ADMIN|agent-director" "$BIN|$ADMIN_NUL|agent-director-admin"; do
        IFS='|' read -r c a changed <<<"$spec"
        h="$(new_home)"; j11_paths "$h"
        run "$h" bash "$LOOSE" --binary "$BIN_OLD" --admin-binary "$ADMIN_OLD" --no-hooks --no-symlink
        expect_rc 0 "install the old pair" || continue
        run "$h" bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --keep-prior --no-hooks --no-symlink
        expect_rc 0 "upgrade with --keep-prior" || continue
        run "$h" bash "$LOOSE" --binary "$c" --admin-binary "$a" --keep-prior --no-hooks --no-symlink
        expect_rc 0 "$changed alone changed, with --keep-prior" || continue
        expect_installed "$h" "$c" "$a"
        grep -qxF "  prior   : snapshotted to $J11C.prior" "$OUT" \
            || bad "$changed alone changed: no agent-director prior line: $(grep -F "prior" "$OUT" | tr '\n' '|')"
        grep -qxF "  admin prior: snapshotted to $J11A.prior" "$OUT" \
            || bad "$changed alone changed: no agent-director-admin prior line: $(grep -F "prior" "$OUT" | tr '\n' '|')"
        cmp -s "$J11C.prior" "$BIN" || bad "$changed alone changed: agent-director.prior is not the agent-director installed before"
        cmp -s "$J11A.prior" "$ADMIN" || bad "$changed alone changed: agent-director-admin.prior is not the agent-director-admin installed before"
        j11_roll_back_both "$h" 0.0.2-advice "$changed alone changed"
    done
}

# J11: "A re-install of the same pair (agent-director already byte-identical to
# the one being installed, and agent-director-admin either byte-identical too
# or not installed) is not snapshotted" (install.sh --help, b.2wk):
# re-installing the installed pair with --keep-prior and no .prior yet says so
# for both binaries and creates no .prior; so does a re-install with
# agent-director-admin gone, which installs it again.
test_J11_KeepPriorSamePairNotSnapshotted() {
    local h t; h="$(new_home)"; j11_paths "$h"
    local argv=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-hooks --no-symlink)
    run "$h" bash "$LOOSE" --help
    expect_rc 0 "install.sh --help" || return
    [[ "$(flat "$OUT")" == *"A re-install of the same pair (agent-director already byte-identical to the one being installed, and agent-director-admin either byte-identical too or not installed) is not snapshotted, so the .prior files from the earlier run are kept."* ]] \
        || bad "--help lacks the not-snapshotted sentence: $(flat "$OUT")"
    run "$h" "${argv[@]}"
    expect_rc 0 "install the pair" || return
    run "$h" "${argv[@]}" --keep-prior
    expect_rc 0 "re-install the pair with --keep-prior" || return
    expect_installed "$h" "$BIN" "$ADMIN"
    j11_not_snapshotted "prior   " none "$J11_SAME_PAIR"
    j11_not_snapshotted "admin prior" none "$J11_SAME_PAIR"
    rm "$J11A" || { bad "rm $J11A"; return; }
    run "$h" "${argv[@]}" --keep-prior
    expect_rc 0 "re-install with --keep-prior, agent-director-admin gone" || return
    expect_installed "$h" "$BIN" "$ADMIN"
    j11_not_snapshotted "prior   " none "$J11_SAME_NO_ADMIN"
    j11_not_snapshotted "admin prior" none "$J11_SAME_NO_ADMIN"
    for t in "$J11C" "$J11A"; do
        [[ ! -e "$t.prior" ]] || bad "$t.prior created for a binary that was not replaced"
    done
}

# J11: "to roll back, remove <agent-director-admin>" (--keep-prior on an
# upgrade from before 0.11.0, with no agent-director-admin installed): a stale
# agent-director-admin.prior is removed, and rolling back as printed restores
# the old agent-director with no agent-director-admin.
test_J11_KeepPriorNoAdminRemoveIt() {
    local h line got; h="$(new_home)"; j11_paths "$h"
    run "$h" bash "$LOOSE" --binary "$BIN_OLD" --admin-binary "$ADMIN_OLD" --no-hooks --no-symlink
    expect_rc 0 "install the old pair" || return
    j11_pre_admin "$h" || return
    run "$h" bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --keep-prior --no-hooks --no-symlink
    expect_rc 0 "upgrade with --keep-prior" || return
    expect_installed "$h" "$BIN" "$ADMIN"
    [[ ! -e "$J11A.prior" ]] || bad "the stale $J11A.prior is still there"
    line="  admin prior: none (no agent-director-admin was installed); to roll back, remove $J11A"
    grep -qxF "$line" "$OUT" || bad "no \"$line\" line: $(flat "$OUT")"
    got="$(grep -m1 -F "to roll back, remove " "$OUT")" || return
    mv "$J11C.prior" "$J11C" || bad "mv $J11C.prior $J11C"
    rm "${got##*to roll back, remove }" || bad "remove ${got##*to roll back, remove }"
    cmp -s "$J11C" "$BIN_OLD" || bad "rolled-back agent-director is not the old one"
    [[ ! -e "$J11A" ]] || bad "agent-director-admin left after the rollback"
}

# ---- J12: one of --sha256 and --admin-sha256 (b.vqr) -----------------------------

# j12_one_hash <home> <flag>: --from-release with only <flag> (the right hash):
# exit 2 with the refusal and its advice, and nothing installed. Leaves the
# command in J12ARGV.
j12_one_hash() {
    local h="$1" flag="$2" other=--sha256 unverified=agent-director hex="$ADMIN_SHA"
    if [[ "$flag" == --sha256 ]]; then
        other=--admin-sha256 unverified=agent-director-admin hex="$BIN_SHA"
    fi
    J12ARGV=(bash "$LOOSE" --from-release "$REL_TAG" --no-hooks --no-symlink "$flag" "$hex")
    run "$h" "${J12ARGV[@]}"
    expect_rc 2 "$flag alone" || return 1
    local want="install.sh: $flag without $other would install $unverified unverified; refusing to install."
    [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
    expect_advice "Pass $other <hex> too (the sha256 of the $unverified release asset), or neither flag to skip verification."
    expect_nothing_installed "$h"
}

# J12: "Pass --admin-sha256 <hex> too (the sha256 of the agent-director-admin
# release asset)" (and the mirror for --sha256): re-run with the advised flag
# and the named asset's sha256; both are verified and installed.
test_J12_OneHashPassTheOther() {
    local flag h rest asset hex
    for flag in --sha256 --admin-sha256; do
        h="$(new_home)"
        j12_one_hash "$h" "$flag" || continue
        rest="$(advice_after "Pass ")" || { bad "no advised flag"; continue; }
        asset="${rest#*(the sha256 of the }"
        case "${asset%% release asset)*}" in
            agent-director) hex="$BIN_SHA" ;;
            agent-director-admin) hex="$ADMIN_SHA" ;;
            *) bad "the advice names no release asset: $rest"; continue ;;
        esac
        run "$h" "${J12ARGV[@]}" "${rest%% *}" "$hex"
        expect_rc 0 "$flag, then the advised ${rest%% *}" || continue
        expect_installed "$h" "$BIN" "$ADMIN"
        [[ "$(grep -cxE '  (sha256  |admin sha256): verified' "$OUT")" == 2 ]] || bad "$flag: both assets not verified: $(flat "$OUT")"
    done
}

# J12: "or neither flag to skip verification": re-run without the hash flag;
# both are installed, unverified.
test_J12_OneHashPassNeither() {
    local flag h
    for flag in --sha256 --admin-sha256; do
        h="$(new_home)"
        j12_one_hash "$h" "$flag" || continue
        run "$h" "${J12ARGV[@]:0:${#J12ARGV[@]}-2}"
        expect_rc 0 "$flag dropped" || continue
        expect_installed "$h" "$BIN" "$ADMIN"
        grep -q ": verified$" "$OUT" && bad "$flag dropped: a verified line with no hash given: $(flat "$OUT")"
    done
}

# ---- J13: config file refused (b.7b4) ---------------------------------------------

# J13: "Fix what the error above names in the config file, then re-run this
# install." The envelope is the only per-key advice ("A missing key, or 0, gives
# the default." for a refused value), which the remove and zero fixes follow;
# install.sh's own blanket "A missing key gives that key's default; for a
# refused value, so does 0." contradicted it and is gone (b.xbh). A fresh, older or
# current store: the refusal speaks only of the config and authorizes nothing;
# fixing what the envelope names at the printed path and re-running installs,
# migrating an older store. The syntax error is a bad value, which install.sh's
# own [store] db_path reader passes over (b.2io), so the binary's refusal is the
# one reached; so is a [store] busy_timeout_ms the binary refuses, which
# install.sh's own reader reads as the default (b.c7f).
test_J13_ConfigRefusedFixAndRerun() {
    local spec store config named fix before path key gone
    local want="install.sh: agent-director refused its config file (ErrConfigMalformed)"
    local none="  schema  : state.db at v$SCHEMA; no migration authorization needed"
    for spec in \
        "fresh|[defaults]\nexpire_retention_days = -1|[defaults] expire_retention_days = -1|remove" \
        "older|[defaults]\nexpire_retention_days = -1|[defaults] expire_retention_days = -1|zero" \
        "current|[tmux]\nquery_timeout_ms = -5|[tmux] query_timeout_ms = -5|zero" \
        "older|[store]\nbusy_timeout_ms = -5|[store] busy_timeout_ms = -5|zero" \
        "fresh|[store]\nbusy_timeout_ms = 2147483648|[store] busy_timeout_ms = 2147483648|remove" \
        "older|[defaults]\nrelay_mode = off|toml: line 2 (last key|syntax"; do
        IFS='|' read -r store config named fix <<<"$spec"
        case "$store" in
            fresh) J7H="$(new_home)" before=none; mkdir -p "$J7H/.config/agent-director" ;;
            older) j7_older_store || continue; before=$PRE_CUTOVER_SCHEMA ;;
            current) j7_installed || continue; before="$SCHEMA" ;;
        esac
        printf '%b\n' "$config" >"$J7H/.config/agent-director/config.toml"
        run_journal "$J7H" "${J7ARGV[@]}"
        expect_exit5 ErrConfigMalformed "$store store, config \"$named\"" || continue
        [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "$store, \"$named\": first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
        grep -qF '  {"err_name":"ErrConfigMalformed",' "$ERR" || bad "$store, \"$named\": no ErrConfigMalformed envelope: $(flat "$ERR")"
        expect_advice "$named"
        expect_advice "Fix what the error above names in the config file, then re-run this install."
        # The remove and zero fixes follow the envelope's own per-key sentence.
        [[ "$fix" == syntax ]] || expect_advice "A missing key, or 0, gives the default."
        for gone in "A missing key gives that key's default" "so does 0"; do
            [[ "$(flat "$ERR")" != *"$gone"* ]] || bad "$store, \"$named\": install.sh's removed advice \"$gone\" is back: $(flat "$ERR")"
        done
        if grep -qiE 'state\.db|migrat|ErrSchemaMismatch' "$ERR"; then
            bad "$store, \"$named\": the config refusal speaks of the store: $(flat "$ERR")"
        fi
        if grep -qE '^  schema  : (state\.db|authorized)' "$OUT"; then
            bad "$store, \"$named\": a step-3 verdict on a store the probe never opened: $(grep -F "  schema  : " "$OUT")"
        fi
        [[ ! -e "$(sentinel "$J7H")" ]] || bad "$store, \"$named\": a migration was authorized under a refused config"
        if [[ "$before" == none ]]; then
            [[ ! -e "$J7H/.config/agent-director/state.db" ]] || bad "$store, \"$named\": state.db created under a refused config"
        elif [[ "$(db_version "$J7H")" != "$before" ]]; then
            bad "$store, \"$named\": store moved off v$before: v$(db_version "$J7H")"
        fi
        path="$(advice_after "  config  : ")" || { bad "$store, \"$named\": no config line"; continue; }
        [[ "$path" == "$J7H/.config/agent-director/config.toml" ]] || bad "$store, \"$named\": config line names $path"
        key="${named#*] }"
        key="${key%% =*}"
        case "$fix" in
            remove) sed -i "/^$key = /d" "$path" ;;
            zero) sed -i "s/^$key = .*/$key = 0/" "$path" ;;
            syntax) sed -i 's/^relay_mode = off$/relay_mode = "off"/' "$path" ;;
        esac
        j7_rerun_verified "$store store, re-run after the $fix fix of \"$named\"" || continue
        expect_installed "$J7H" "$BIN" "$ADMIN"
        [[ ! -e "$(sentinel "$J7H")" ]] || bad "$store, \"$named\": sentinel left after the re-run"
        if [[ "$store" == older ]]; then
            grep -qF "authorized migration v$PRE_CUTOVER_SCHEMA→v$SCHEMA " "$OUT" \
                || bad "$store, \"$named\": the re-run did not authorize the pending migration: $(flat "$OUT")"
        elif [[ "$store" == current ]]; then
            # The probe opened the store (no err_name): step 3 says nothing to authorize.
            grep -qxF "$none" "$OUT" || bad "$store, \"$named\": no \"$none\" line: $(grep -F "  schema  : " "$OUT")"
        fi
    done
}

# ---- J14: [store] db_path install.sh cannot read (b.2io) ---------------------------

# j14_snap <home>: every path under home with its type, mode, size and mtime,
# and every file's sha256.
j14_snap() {
    (cd "$1" && find . -printf '%p %y %m %s %T@\n' | sort && find . -type f -exec sha256sum {} + | sort)
}

# j14_config <home> <config> <fixed>: write home's config.toml: <config>
# through printf %b, or a directory for <directory>, or for <unreadable> <fixed>
# with no read permission.
j14_config() {
    local cfg="$1/.config/agent-director/config.toml"
    case "$2" in
        '<directory>') mkdir "$cfg" ;;
        '<unreadable>') printf '%b\n' "$3" >"$cfg" && chmod 000 "$cfg" ;;
        *) printf '%b\n' "$2" >"$cfg" ;;
    esac
}

# keep_older <db>: lay and mark a genuine pre-cutover fixture at <db>, so a
# later check can tell it was migrated in place rather than replaced.
keep_older() {
    pre_cutover_store "$1" && "$SQLITE" -batch -init /dev/null "$1" "CREATE TABLE kept_store (x);" || bad "mark the store at $1"
}
# is_kept <db>: 1 when the store at <db> is one keep_older marked, else 0.
is_kept() { "$SQLITE" -batch -init /dev/null "$1" "SELECT count(*) FROM sqlite_master WHERE name = 'kept_store';"; }

# expect_store <home> <db> <context> [migrated]: after a successful install, the
# store at <db> is at v$SCHEMA and the only one under <home>, with no sentinel
# left beside it or in ~/.config/agent-director; with "migrated", it is the one
# keep_older marked, migrated in place by a migration the run authorized beside it.
expect_store() {
    local h="$1" db="$2" ctx="$3" dir="${2%/*}"
    [[ "$("$SQLITE" -batch -init /dev/null "$db" 'PRAGMA user_version;')" == "$SCHEMA" ]] || bad "$ctx: no store at v$SCHEMA at $db"
    [[ "$(find "$h" -type f -name '*.db')" == "$db" ]] || bad "$ctx: stores under HOME: $(find "$h" -type f -name '*.db' | tr '\n' ' '); want only $db"
    if compgen -G "$dir/migrate-authorized*" >/dev/null || compgen -G "$h/.config/agent-director/migrate-authorized*" >/dev/null; then
        bad "$ctx: sentinel left: $(compgen -G "$dir/migrate-authorized*"; compgen -G "$h/.config/agent-director/migrate-authorized*")"
    fi
    [[ "${4:-}" == migrated ]] || return 0
    [[ "$(is_kept "$db")" == 1 ]] || bad "$ctx: the store at $db is not the one there before"
    grep -qxF "  schema  : authorized migration v$PRE_CUTOVER_SCHEMA→v$SCHEMA (sentinel $dir/migrate-authorized)" "$OUT" \
        || bad "$ctx: the run did not authorize the migration beside $db: $(flat "$OUT")"
}

# J14: each reason install.sh gives for a config.toml its [store] db_path
# reader cannot read, word for word, then "Nothing was installed or changed.
# Re-run this install after the change.": the refusal changes nothing under
# HOME; making the change the reason names (one row per alternative it offers)
# and re-running installs, with the store at <db> and no other. A row's store:
#   fresh       none before the refusal;
#   older       one version back, installed under the changed config (for a
#               config agent-director refuses);
#   kept        the store agent-director itself made under the refused config,
#               set one version back: the change must keep it there, migrated
#               in place;
#   kept:<path> as kept, made at <path> (printf %b), where the reason says
#               the change leaves it: it stays as it was, and <db> is new.
test_J14_DbPathRefusedFixAndRerun() {
    local store broken advice fixed db h cfg before kept kept_sum
    local want="install.sh: cannot tell which store database agent-director opens; refusing to install."
    while IFS='|' read -r store broken advice fixed db <&3; do
        h="$(new_home)" cfg="$h/.config/agent-director/config.toml" db="$h/$db" kept=""
        mkdir -p "$h/.config/agent-director"
        case "$store" in
            older)
                printf '%b\n' "$fixed" >"$cfg"
                run_journal "$h" "${J7ARGV[@]}"
                expect_rc 0 "\"$broken\": first install" || continue
                kept="$db" ;;
            kept|kept:*)
                j14_config "$h" "$broken" "$fixed"
                run "$h" "$BIN" list
                expect_rc 0 "\"$broken\": agent-director list under the refused config" || continue
                kept="$db"
                [[ "$store" == kept ]] || kept="$h/$(printf '%b' "${store#kept:}")"
                if [[ ! -f "$kept" ]]; then
                    bad "\"$broken\": under the refused config agent-director made no store at $kept: $(cd "$h" && find . -type f | tr '\n' ' ')"
                    continue
                fi ;;
        esac
        if [[ -n "$kept" ]]; then
            keep_older "$kept"
            kept_sum="$(sha256sum "$kept")"
        fi
        j14_config "$h" "$broken" "$fixed"
        if [[ "$broken" == '<unreadable>' && -r "$cfg" ]]; then
            bad "\"$broken\": a mode-000 config.toml is readable here (running as root?); the row cannot run"
            continue
        fi
        before="$(j14_snap "$h")"
        run_journal "$h" "${J7ARGV[@]}"
        expect_exit5 ErrConfigMalformed "config \"$broken\"" || continue
        [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "\"$broken\": first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
        expect_advice "$advice"
        expect_advice "Nothing was installed or changed. Re-run this install after the change."
        [[ "$(j14_snap "$h")" == "$before" ]] || bad "\"$broken\": the refusal changed $h: $(diff <(echo "$before") <(j14_snap "$h"))"
        case "$broken" in
            '<directory>') rmdir "$cfg" && printf '%b\n' "$fixed" >"$cfg" ;;
            '<unreadable>') chmod 600 "$cfg" ;;
            *) printf '%b\n' "$fixed" >"$cfg" ;;
        esac
        run_journal "$h" "${J7ARGV[@]}"
        expect_rc 0 "\"$broken\": re-run after the change to \"$fixed\"" || continue
        if [[ -n "$kept" && "$kept" == "$db" ]]; then
            expect_store "$h" "$db" "\"$broken\"" migrated
            continue
        fi
        expect_store "$h" "$db" "\"$broken\""
        if [[ -n "$kept" ]]; then
            [[ "$(sha256sum "$kept")" == "$kept_sum" ]] || bad "\"$broken\": the store agent-director kept at $kept changed"
            [[ "$(is_kept "$db")" == 0 ]] || bad "\"$broken\": the store at $db is the one kept at $kept"
        fi
    done 3<<'EOF'
kept|[store]\ndb_path = """~/custom/s.db"""|This line holds """ or ''', which install.sh reads as the start of a multi-line string. Write each value on one line, as a "..." or '...' string, with no """ or ''' anywhere on the line.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|\xff\xfe[store]\ndb_path = "~/custom/s.db"|This line starts with the bytes FF FE or FE FF, a UTF-16 byte-order mark, which install.sh does not read. Remove those two bytes: agent-director skips them, so it reads the file the same without them.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[Store]\ndb_path = "~/custom/s.db"|agent-director reads this header as [store]: its TOML decoder matches names regardless of letter case. Write it as [store].|[store]\ndb_path = "~/custom/s.db"|custom/s.db
fresh|[store]\n[defaults]\nrelay_mode = "off"\n[store]\ndb_path = "~/custom/s.db"|This is a second [store] header, and agent-director refuses a table defined twice. Move the lines under it, up to the next header, to under the first [store] header, then remove this header.|[store]\ndb_path = "~/custom/s.db"\n[defaults]\nrelay_mode = "off"|custom/s.db
fresh|[[store]]\ndb_path = "~/custom/s.db"|This makes store an array of tables ([[name]]), and agent-director reads [store] only as one table, so it refuses the file. Write it as [store].|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[store]\n[[hooks]]\ndb_path = "~/custom/s.db"\n[defaults]\nrelay_mode = "off"|This is an array of tables ([[name]]), which agent-director does not read: it ignores the lines under this header, or refuses the file. Remove the header and the lines under it, up to the next header.|[store]\n[defaults]\nrelay_mode = "off"|.config/agent-director/state.db
kept|["store"]\ndb_path = "~/custom/s.db"|agent-director reads this header as [store]: a quoted name is the same as the bare one, and its TOML decoder matches names regardless of letter case. Write it as [store].|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|["defaults"]\nrelay_mode = "off"\n[store]\ndb_path = "~/custom/s.db"|A quoted table name is the same as the bare one. Write it as [defaults], without the quotes.|[defaults]\nrelay_mode = "off"\n[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[store]\n["a b"]\ndb_path = "~/custom/s.db"\n[defaults]\nrelay_mode = "off"|agent-director reads no table with this name, so it ignores the lines under this header. Remove the header and the lines under it, up to the next header.|[store]\n[defaults]\nrelay_mode = "off"|.config/agent-director/state.db
kept|[store]\n[store.extra]\ndb_path = "~/custom/s.db"|This header names a table within a table ([a.b]), which agent-director does not read: it ignores the lines under this header, or refuses the file. Remove the header and the lines under it, up to the next header.|[store]|.config/agent-director/state.db
older|[defaults\nrelay_mode = "off"\n[store]\ndb_path = "~/custom/s.db"|This line starts with [ but is not a table header install.sh can read: a missing ], say, a quoted name holding an escape (\), or part of an array value that spans lines. Correct the header to [name], with the name bare, or write the array on one line.|[defaults]\nrelay_mode = "off"\n[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|["st\\u006fre"]\ndb_path = "~/custom/s.db"|This line starts with [ but is not a table header install.sh can read: a missing ], say, a quoted name holding an escape (\), or part of an array value that spans lines. Correct the header to [name], with the name bare, or write the array on one line.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[defaults]\nnotes = [\n  ["a"],\n]\n[store]\ndb_path = "~/custom/s.db"|This line starts with [ but is not a table header install.sh can read: a missing ], say, a quoted name holding an escape (\), or part of an array value that spans lines. Correct the header to [name], with the name bare, or write the array on one line.|[defaults]\nnotes = [["a"]]\n[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|"store" = { db_path = "~/custom/s.db" }|This sets store as a key (an inline table, say) rather than under a [store] header. Remove this line. If it sets db_path, set db_path under the file's [store] header instead, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[store]\n"db_path" = "~/custom/s.db"|agent-director reads this key as db_path: a quoted key is the same as the bare one, and its TOML decoder matches names regardless of letter case. Write it as db_path.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[defaults]\n"relay_mode" = "off"\n[store]\ndb_path = "~/custom/s.db"|A quoted key is the same as the bare one. Write it as relay_mode, without the quotes.|[defaults]\nrelay_mode = "off"\n[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[store]\n"db path" = "~/custom/s.db"|agent-director reads no key with this name, so it ignores this line. Remove it.|[store]|.config/agent-director/state.db
kept|store.db_path = "~/custom/s.db"|This sets a store key as a dotted key (store.db_path = ..., say) rather than under a [store] header. Move this line, without the store. prefix, to under the file's [store] header, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|defaults.relay_mode = "off"\n[store]\ndb_path = "~/custom/s.db"|Before any header, a dotted key a.b = value sets b under [a]. Move this line, without the defaults. prefix, to under the file's [defaults] header, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.|[store]\ndb_path = "~/custom/s.db"\n[defaults]\nrelay_mode = "off"|custom/s.db
kept|"a b".c = 1\n[store]\ndb_path = "~/custom/s.db"|agent-director reads no table with this key's first name, so it ignores this line. Remove it.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[store]\nx.db_path = "~/custom/s.db"|This dotted key sets a key in a table within a table, which agent-director does not read: it ignores this line, or refuses the file. Remove it.|[store]|.config/agent-director/state.db
kept|[defaults]\nnotes = [\n  "a",\n]\n[store]\ndb_path = "~/custom/s.db"|This line is not a blank line, a # comment, a [name] header or a name = value line: part of a value that spans lines (an array, say), a quoted name holding an escape (\), or a typo. Write each value on one line, write the name bare, without quotes or escapes, or correct the typo.|[defaults]\nnotes = ["a"]\n[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[store]\n"db\\u005fpath" = "~/custom/s.db"|This line is not a blank line, a # comment, a [name] header or a name = value line: part of a value that spans lines (an array, say), a quoted name holding an escape (\), or a typo. Write each value on one line, write the name bare, without quotes or escapes, or correct the typo.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
fresh|[store]\ndb_path "~/custom/s.db"|This line is not a blank line, a # comment, a [name] header or a name = value line: part of a value that spans lines (an array, say), a quoted name holding an escape (\), or a typo. Write each value on one line, write the name bare, without quotes or escapes, or correct the typo.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|store = { db_path = "~/custom/s.db" }|This sets store as a key (an inline table, say) rather than under a [store] header. Remove this line. If it sets db_path, set db_path under the file's [store] header instead, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[store]\nDB_PATH = "~/custom/s.db"|agent-director reads this key as db_path: its TOML decoder matches names regardless of letter case. Write it as db_path.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
fresh|[store]\ndb_path = "~/custom/s.db"\ndb_path = "~/other/s.db"|This sets db_path a second time. Keep one.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[store]\ndb_path = "~/custom/\\u0073.db"|db_path's "..." value holds a backslash, which starts an escape. Write the path without escapes; in single quotes ('...') a backslash or a double quote is literal.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
kept|[store]\ndb_path = "~/cus\\\\tom/s.db"|db_path's "..." value holds a backslash, which starts an escape. Write the path without escapes; in single quotes ('...') a backslash or a double quote is literal.|[store]\ndb_path = '~/cus\\tom/s.db'|cus\tom/s.db
fresh|[store]\ndb_path = ~/custom/s.db|db_path's value is not a one-line "..." or '...' string, optionally followed by a # comment. Write it in that form.|[store]\ndb_path = '~/custom/s.db' # moved|custom/s.db
kept:custom/s.db\t|[store]\ndb_path = "~/custom/s.db\t"|db_path's value holds a control character, such as a tab. install.sh cannot install with one in the store path, so remove it. agent-director then opens the path without it, not any store it already keeps at this one.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
fresh|[store]\ndb_path = "~/custom/s.db?mode=ro"|db_path's value holds a '?'. agent-director's store open reads everything from the first '?' on as SQLite options, so it would not open this path. Use a path without '?'.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
fresh|<directory>|It is not a readable file (a directory, say, or a file without read permission), so agent-director cannot load it either. Make it one.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
fresh|<unreadable>|It is not a readable file (a directory, say, or a file without read permission), so agent-director cannot load it either. Make it one.|[store]\ndb_path = "~/custom/s.db"|custom/s.db
EOF
}

# J14: each reason install.sh gives for a config.toml whose [launch] claude_path
# or codex_path its reader cannot read (SR-5.0, SR-11.1), word for word, under
# the headline "cannot tell which programs agent-director launches (the [launch]
# table); refusing to install." (exit 5, ErrConfigMalformed), then the closing
# note that says what install.sh reads and "Nothing was installed or changed.
# Re-run this install after the change.": the refusal changes nothing under
# HOME; the change the reason names, made as the row's <fixed>, and a re-run
# install, leaving config.toml as <fixed> (--no-hooks never edits it) and a
# store at the default path.
test_J14_LaunchRefusedFixAndRerun() {
    local broken advice fixed h cfg before
    local want="install.sh: cannot tell which programs agent-director launches (the [launch] table); refusing to install."
    local note='install.sh reads [launch] claude_path, codex_path and cursor_path itself, to choose the Claude Code program it runs and to see which agents are installed, and reads only this form of the file: blank lines, # comments, [name] headers and name = value lines, a name being letters, digits, _ and -, with claude_path, codex_path and cursor_path under [launch] set to a one-line "..." holding no backslash, or '"'"'...'"'"', and an optional # comment after it. A value is an absolute path or starts with ~/; an empty "" counts as unset.'
    while IFS='|' read -r broken advice fixed <&3; do
        h="$(new_home)" cfg="$h/.config/agent-director/config.toml"
        mkdir -p "$h/.config/agent-director"
        printf '%b\n' "$broken" >"$cfg"
        before="$(j14_snap "$h")"
        run_journal "$h" "${J7ARGV[@]}"
        expect_exit5 ErrConfigMalformed "launch config \"$broken\"" || continue
        [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "\"$broken\": first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
        expect_advice "config : $cfg"
        expect_advice "$advice"
        expect_advice "$note"
        expect_advice "Nothing was installed or changed. Re-run this install after the change."
        [[ "$(j14_snap "$h")" == "$before" ]] || bad "\"$broken\": the refusal changed $h: $(diff <(echo "$before") <(j14_snap "$h"))"
        printf '%b\n' "$fixed" >"$cfg"
        run_journal "$h" "${J7ARGV[@]}"
        expect_rc 0 "\"$broken\": re-run after the change to \"$fixed\"" || continue
        [[ "$(cat "$cfg")" == "$(printf '%b' "$fixed")" ]] || bad "\"$broken\": config.toml is not the fixed one after the install: $(cat "$cfg")"
        [[ "$("$SQLITE" -batch -init /dev/null "$h/.config/agent-director/state.db" 'PRAGMA user_version;')" == "$SCHEMA" ]] \
            || bad "\"$broken\": no store at v$SCHEMA at the default path"
    done 3<<'EOF'
[Launch]\nclaude_path = ""|agent-director reads this header as [launch]: its TOML decoder matches names regardless of letter case. Write it as [launch].|[launch]\nclaude_path = ""
["launch"]\nclaude_path = ""|agent-director reads this header as [launch]: a quoted name is the same as the bare one, and its TOML decoder matches names regardless of letter case. Write it as [launch].|[launch]\nclaude_path = ""
[[launch]]\nclaude_path = ""|This makes launch an array of tables ([[name]]), and agent-director reads [launch] only as one table, so it refuses the file. Write it as [launch].|[launch]\nclaude_path = ""
[launch]\n[defaults]\nrelay_mode = "off"\n[launch]\nclaude_path = ""|This is a second [launch] header, and agent-director refuses a table defined twice. Move the lines under it, up to the next header, to under the first [launch] header, then remove this header.|[launch]\nclaude_path = ""\n[defaults]\nrelay_mode = "off"
[launch]\nclaude_path = ""\nclaude_path = ""|This sets claude_path a second time. Keep one.|[launch]\nclaude_path = ""
[launch]\ncodex_path = ""\ncodex_path = ""|This sets codex_path a second time. Keep one.|[launch]\ncodex_path = ""
[launch]\nCLAUDE_PATH = ""|agent-director reads this key as claude_path: its TOML decoder matches names regardless of letter case. Write it as claude_path.|[launch]\nclaude_path = ""
[launch]\n"codex_path" = ""|agent-director reads this key as codex_path: a quoted key is the same as the bare one, and its TOML decoder matches names regardless of letter case. Write it as codex_path.|[launch]\ncodex_path = ""
launch = { claude_path = "" }|This sets launch as a key (an inline table, say) rather than under a [launch] header. Remove this line. If it sets claude_path, codex_path or cursor_path, set it under the file's [launch] header instead, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.|[launch]\nclaude_path = ""
launch.claude_path = ""|This sets a launch key as a dotted key (launch.claude_path = ..., say) rather than under a [launch] header. Move this line, without the launch. prefix, to under the file's [launch] header, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.|[launch]\nclaude_path = ""
[launch]\nclaude_path = bin/claude|claude_path's value is not a one-line "..." or '...' string, optionally followed by a # comment. Write it in that form.|[launch]\nclaude_path = '' # unset
[launch]\ncodex_path = "/c\\\\x"|codex_path's "..." value holds a backslash, which starts an escape. Write the path without escapes; in single quotes ('...') a backslash or a double quote is literal.|[launch]\ncodex_path = ''
[launch]\nclaude_path = "/x\t"|claude_path's value holds a control character, such as a tab. install.sh cannot install with one in the program's path, so remove it. agent-director then launches the path without it.|[launch]\nclaude_path = ""
[launch]\nclaude_path = "bin/claude"|claude_path's value is not an absolute path or a path starting with ~/, which agent-director refuses (a blank value, a relative path, ~ alone and ~user/... are refused too). Write the program's absolute path, or one starting with ~/, or remove this line to launch claude by its name on the PATH; an empty "" counts as unset.|[launch]
[launch]\ncodex_path = "~codex/x"|codex_path's value is not an absolute path or a path starting with ~/, which agent-director refuses (a blank value, a relative path, ~ alone and ~user/... are refused too). Write the program's absolute path, or one starting with ~/, or remove this line to launch codex by its name on the PATH; an empty "" counts as unset.|[launch]
[launch]\ncursor_path = "bin/agent"|cursor_path's value is not an absolute path or a path starting with ~/, which agent-director refuses (a blank value, a relative path, ~ alone and ~user/... are refused too). Write the program's absolute path, or one starting with ~/, or remove this line to launch agent by its name on the PATH; an empty "" counts as unset.|[launch]
EOF
}

# named_line <config>: set NAMED_N to the number of the line ERR's
# "  line N  : " names and NAMED_LINE to that line of <config>; fails when ERR
# names none.
named_line() {
    local -a lines
    NAMED_N="$(sed -n 's/^  line \([0-9][0-9]*\)  : .*/\1/p' "$ERR")"
    [[ "$NAMED_N" =~ ^[0-9]+$ ]] || { bad "the refusal names no line: $(flat "$ERR")"; return 1; }
    mapfile -t lines <"$1"
    NAMED_LINE="${lines[NAMED_N - 1]}"
}

# move_under <config> <n> <table> <line>...: take line <n> out of <config> and
# put the <line>s right after its [<table>] header, or after a [<table>] added
# at the end of the file when it has none.
move_under() {
    local cfg="$1" n="$2" table="$3" line placed=0
    local -a lines
    shift 3
    mapfile -t lines <"$cfg"
    unset 'lines[n - 1]'
    for line in "${lines[@]}"; do
        printf '%s\n' "$line"
        if [[ "$placed" -eq 0 && "$line" == "[$table]" ]]; then
            [[ "$#" -eq 0 ]] || printf '%s\n' "$@"
            placed=1
        fi
    done >"$cfg"
    [[ "$placed" -eq 1 ]] || printf '%s\n' "[$table]" "$@" >>"$cfg"
}

# j14_move_line <config>: do to <config> what ERR's "Move this line, without
# the <a>. prefix, to under the file's [<t>] header, adding that header at the
# end of the file if the file has none. Add no header in this line's place"
# says, for the line ERR names: take it out, drop <a>., and put the rest right
# after the [<t>] header, or after a [<t>] added at the end of the file.
j14_move_line() {
    local cfg="$1" prefix table moved
    local re="Move this line, without the ([^ ]+) prefix, to under the file's \\[([^]]+)\\] header, adding that header at the end of the file if the file has none\\. Add no header in this line's place"
    [[ "$(flat "$ERR")" =~ $re ]] || { bad "no move-this-line advice: $(flat "$ERR")"; return 1; }
    prefix="${BASH_REMATCH[1]}" table="${BASH_REMATCH[2]}"
    named_line "$cfg" || return 1
    moved="${NAMED_LINE#"$prefix"}"
    [[ "$moved" != "$NAMED_LINE" ]] || { bad "line $NAMED_N, \"$NAMED_LINE\", does not start with $prefix"; return 1; }
    move_under "$cfg" "$NAMED_N" "$table" "$moved"
}

# J14: "Move this line, without the <a>. prefix, to under the file's [<a>]
# header, adding that header at the end of the file if the file has none. Add
# no header in this line's place ..." followed in turn for two dotted keys
# before any header, defaults.relay_mode then store.db_path, over the older
# store agent-director keeps at that db_path. Each refusal changes nothing; the
# install after the last move migrates that store in place, and makes no
# default store.
test_J14_DottedKeysMoveInTurn() {
    local h cfg db line advice before
    h="$(new_home)" cfg="$h/.config/agent-director/config.toml" db="$h/custom/s.db"
    mkdir -p "$h/.config/agent-director"
    printf '%s\n' 'defaults.relay_mode = "on"' 'store.db_path = "~/custom/s.db"' >"$cfg"
    run "$h" "$BIN" list
    expect_rc 0 "agent-director list under the refused config" || return
    [[ -f "$db" ]] || { bad "under the refused config agent-director made no store at $db"; return; }
    keep_older "$db"
    while IFS='|' read -r line advice <&3; do
        before="$(j14_snap "$h")"
        run_journal "$h" "${J7ARGV[@]}"
        expect_exit5 ErrConfigMalformed "config line 1 \"$line\"" || return
        expect_advice "line 1 : $line"
        expect_advice "$advice"
        [[ "$(j14_snap "$h")" == "$before" ]] || bad "\"$line\": the refusal changed $h: $(diff <(echo "$before") <(j14_snap "$h"))"
        j14_move_line "$cfg" || return
    done 3<<'EOF'
defaults.relay_mode = "on"|Before any header, a dotted key a.b = value sets b under [a]. Move this line, without the defaults. prefix, to under the file's [defaults] header, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.
store.db_path = "~/custom/s.db"|This sets a store key as a dotted key (store.db_path = ..., say) rather than under a [store] header. Move this line, without the store. prefix, to under the file's [store] header, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.
EOF
    run_journal "$h" "${J7ARGV[@]}"
    expect_rc 0 "re-run after both moves, config: $(flat "$cfg")" || return
    expect_store "$h" "$db" "after both moves" migrated
}

# J14 (b.a9g): quoted and case-variant first parts need the line's literal
# prefix in the move advice. Each row has its own config to avoid duplicate
# keys; following the advice must migrate the custom store in place.
test_J14_QuotedDottedKeysMoveInTurn() {
    local table line advice h cfg db before
    while IFS='|' read -r table line advice <&3; do
        h="$(new_home)" cfg="$h/.config/agent-director/config.toml" db="$h/custom/s.db"
        mkdir -p "$h/.config/agent-director"
        printf '%s\n' "$line" >"$cfg"
        if [[ "$table" == defaults ]]; then
            printf '%s\n' '[store]' 'db_path = "~/custom/s.db"' >>"$cfg"
        fi
        run "$h" "$BIN" list
        expect_rc 0 "agent-director list under the refused config: $line" || continue
        [[ -f "$db" ]] || { bad "under the refused config agent-director made no store at $db"; continue; }
        keep_older "$db"
        before="$(j14_snap "$h")"
        run_journal "$h" "${J7ARGV[@]}"
        expect_exit5 ErrConfigMalformed "config line 1 \"$line\"" || continue
        expect_advice "line 1 : $line"
        expect_advice "$advice"
        [[ "$(j14_snap "$h")" == "$before" ]] || bad "\"$line\": the refusal changed $h: $(diff <(echo "$before") <(j14_snap "$h"))"
        j14_move_line "$cfg" || continue
        run_journal "$h" "${J7ARGV[@]}"
        expect_rc 0 "re-run after moving $line, config: $(flat "$cfg")" || continue
        expect_store "$h" "$db" "after moving $line" migrated
    done 3<<'EOF'
defaults|"defaults".relay_mode = "on"|Before any header, a dotted key a.b = value sets b under [a]. Move this line, without the "defaults". prefix, to under the file's [defaults] header, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.
defaults|'defaults'.relay_mode = "on"|Before any header, a dotted key a.b = value sets b under [a]. Move this line, without the 'defaults'. prefix, to under the file's [defaults] header, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.
store|STORE.db_path = "~/custom/s.db"|This sets a store key as a dotted key (store.db_path = ..., say) rather than under a [store] header. Move this line, without the STORE. prefix, to under the file's [store] header, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.
store|"store".db_path = "~/custom/s.db"|This sets a store key as a dotted key (store.db_path = ..., say) rather than under a [store] header. Move this line, without the "store". prefix, to under the file's [store] header, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too.
EOF
}

# ---- J15: no temp file for the migration sentinel (b.2io) -------------------------

# J15: "Fix what mktemp's error names (a directory you cannot write, say, or a
# full disk), then re-run this install: it authorizes the migration again." An
# upgrade of the default store, and of one [store] db_path moves, whose mktemp
# cannot create the sentinel's temp file beside the store: nothing authorized,
# nothing left beside the store and the store unchanged; with mktemp working
# again, the re-run migrates it.
test_J15_SentinelTempFailedFixAndRerun() {
    local spec h db shown sentinel sum logical_sum backup
    for spec in '|.config/agent-director/state.db' '[store]\ndb_path = "~/custom/s.db"|custom/s.db'; do
        PATH_EXTRA=""
        h="$(new_home)" db="$h/${spec#*|}" shown=state.db
        sentinel="${db%/*}/migrate-authorized"
        mkdir -p "$h/.config/agent-director"
        if [[ -n "${spec%%|*}" ]]; then
            printf '%b\n' "${spec%%|*}" >"$h/.config/agent-director/config.toml"
            shown="$db"
        fi
        run_journal "$h" "${J7ARGV[@]}"
        expect_rc 0 "$shown: first install" || continue
        keep_older "$db"
        [[ "$("$SQLITE" -batch -init /dev/null "$db" 'PRAGMA journal_mode;')" == wal ]] || { bad "$shown: fixture is not a closed released WAL store"; continue; }
        sum="$(sha256sum "$db")"
        logical_sum="$("$SQLITE" -batch -init /dev/null "$db" '.sha3sum --schema')"
        PATH_EXTRA="$SENTINEL_MKTEMP_FAILS"
        backup="$h.journal-backup-$RUN_N"
        run_journal "$h" "${J7ARGV[@]}"
        expect_exit5 ErrSchemaVerifyFailed "$shown: mktemp fails beside the sentinel" || continue
        # Its error is above: mktemp's own, naming a template no one can predict.
        [[ "$(head -n 2 "$ERR")" == "mktemp: failed to create file via template '$sentinel.tmp.XXXXXX': Permission denied"$'\n'"install.sh: writing the migration sentinel FAILED" ]] \
            || bad "$shown: stderr does not open with mktemp's error for $sentinel.tmp.XXXXXX, then the failure: $(head -n 2 "$ERR" | tr '\n' '|')"
        expect_advice "sentinel: $sentinel mktemp could not create a temp file beside it (its error is above), so no migration was authorized: $shown is still at v$PRE_CUTOVER_SCHEMA. The new agent-director does not open it until it is at v$SCHEMA. Fix what mktemp's error names (a directory you cannot write, say, or a full disk), then re-run this install: it authorizes the migration again."
        if compgen -G "$sentinel*" >/dev/null; then
            bad "$shown: left beside the store: $(compgen -G "$sentinel*")"
        fi
        [[ "$(sha256sum "$db")" == "$sum" ]] || bad "$shown: the store changed"
        [[ "$("$SQLITE" -batch -init /dev/null "$db" '.sha3sum --schema')" == "$logical_sum" ]] || bad "$shown: schema/data changed"
        [[ ! -e "$backup/COMPLETE" ]] || bad "$shown: failed sentinel authorized completed cutover backup"
        PATH_EXTRA="" # what mktemp's error named is fixed
        run_journal "$h" "${J7ARGV[@]}"
        expect_rc 0 "$shown: re-run with mktemp working" || continue
        expect_store "$h" "$db" "$shown" migrated
        grep -qxF "  schema  : migration verified — $shown now at v$SCHEMA" "$OUT" \
            || bad "$shown: the re-run did not verify the migration: $(flat "$OUT")"
    done
}

# ---- J16: config.toml sets defaults as a key, hooks on (b.whe) --------------------

# j16_move_keys <config>: do to <config> what ERR's "Remove this line, and set
# each key it sets under the file's [defaults] header instead, adding that
# header at the end of the file if the file has none." says, for the inline
# table on the line ERR names: take the line out, and put each key = value it
# holds right after the [defaults] header, or after a [defaults] added at the
# end of the file.
j16_move_keys() {
    local body pair
    local -a pairs keys=()
    named_line "$1" || return 1
    body="${NAMED_LINE#*\{}" && body="${body%\}*}"
    [[ "$body" != "$NAMED_LINE" ]] || { bad "line $NAMED_N, \"$NAMED_LINE\", holds no inline table"; return 1; }
    IFS=, read -r -a pairs <<<"$body"
    for pair in "${pairs[@]}"; do
        pair="${pair#"${pair%%[![:space:]]*}"}" && pair="${pair%"${pair##*[![:space:]]}"}"
        [[ -z "$pair" ]] || keys+=("$pair")
    done
    move_under "$1" "$NAMED_N" defaults "${keys[@]}"
}

# J16: "Remove this line, and set each key it sets under the file's [defaults]
# header instead, adding that header at the end of the file if the file has
# none. Add no header in this line's place ..." With hooks on, a config setting
# defaults as an inline table before any header, in any letter case, is refused
# and left as it was; doing that, the re-run installs, merges
# inject_help_hook = true into [defaults], and agent-director list loads the
# config. A quoted "defaults" gets the db_path reader's "Write it as defaults,
# without the quotes." first, which, followed, leads here. Per case
# <config>|<name the case sentence gives>|<config after the re-run> (printf %b).
test_J16_DefaultsKeyMoveUnderHeader() {
    local -a J7ARGV=("${J7FULL[@]}") # hooks on: the config.toml merge runs
    local h cfg config reads_as merged before
    local want="install.sh: cannot merge inject_help_hook = true into config.toml's [defaults] table; refusing to install."
    while IFS='|' read -r config reads_as merged <&3; do
        h="$(new_home)" cfg="$h/.config/agent-director/config.toml"
        mkdir -p "$h/.config/agent-director"
        printf '%b\n' "$config" >"$cfg"
        if [[ "$config" == '"defaults"'* ]]; then
            before="$(j14_snap "$h")"
            run_journal "$h" "${J7ARGV[@]}"
            expect_exit5 ErrConfigMalformed "config \"$config\"" || continue
            expect_advice "A quoted key is the same as the bare one. Write it as defaults, without the quotes."
            [[ "$(j14_snap "$h")" == "$before" ]] || bad "\"$config\": the refusal changed $h: $(diff <(echo "$before") <(j14_snap "$h"))"
            named_line "$cfg" || continue
            sed -i "${NAMED_N}s/\"defaults\"/defaults/" "$cfg"
        fi
        before="$(j14_snap "$h")"
        run_journal "$h" "${J7ARGV[@]}"
        expect_exit5 ErrConfigMalformed "config \"$(flat "$cfg")\"" || continue
        [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "\"$config\": first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
        expect_advice "line 1 : $(head -n 1 "$cfg")"
        [[ -z "$reads_as" ]] \
            || expect_advice "agent-director reads $reads_as as defaults: its TOML decoder matches names regardless of letter case."
        expect_advice "This sets defaults as a key (an inline table, say) rather than under a [defaults] header. With hooks on, install.sh sets inject_help_hook = true under a [defaults] header and edits no table set as a key: the header it would add can leave a file agent-director refuses. Remove this line, and set each key it sets under the file's [defaults] header instead, adding that header at the end of the file if the file has none. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too."
        expect_advice "Nothing was installed or changed. Re-run this install after the change."
        [[ "$(j14_snap "$h")" == "$before" ]] || bad "\"$config\": the refusal changed $h: $(diff <(echo "$before") <(j14_snap "$h"))"
        j16_move_keys "$cfg" || continue
        run_journal "$h" "${J7ARGV[@]}"
        expect_rc 0 "\"$config\": re-run after the move, config: $(flat "$cfg")" || continue
        expect_installed "$h" "$BIN" "$ADMIN"
        [[ "$(<"$cfg")" == "$(printf '%b' "$merged")" ]] \
            || bad "\"$config\": config after the re-run: $(paste -sd'|' "$cfg"); want $(printf '%b' "$merged" | paste -sd'|')"
        run "$h" "$h/.config/agent-director/bin/agent-director" list
        expect_rc 0 "\"$config\": agent-director list after the re-run"
    done 3<<'EOF'
defaults = { relay_mode = "off" }\n[relay]\npoll_base_ms = 100||[relay]\npoll_base_ms = 100\n[defaults]\nrelay_mode = "off"\ninject_help_hook = true
Defaults = { inject_help_hook = false, relay_mode = "off" }\n[defaults]\nexpire_retention_days = 7|Defaults|[defaults]\ninject_help_hook = true\nrelay_mode = "off"\nexpire_retention_days = 7
"defaults" = { relay_mode = "off" }||[defaults]\nrelay_mode = "off"\ninject_help_hook = true
EOF
}

# ---- J17: exit 5's cause line (b.cfq) ----------------------------------------------

# j17_remedy <err_name>: what a caller of install.sh does after an exit 5 whose
# cause line names <err_name>, from the name alone, as SKILL.md's "Exit 5's cause
# line" table (and --help) maps it: rerun, fix-config, fix-template (--help: "fix
# the template the message names, then re-run"), newer-binary, stop for a human,
# apply-message (ErrMoveConflict: the message names the cause and its remedy;
# apply it, rename never delete, then re-run), stop-agents (ErrAgentsLive: stop
# whatever runs against the old directory, then re-run), fix-cause (ErrMoveFailed:
# fix the cause the message names, then re-run), or, for any other name,
# rerun-once (stop if the re-run fails with that name). test_J17 reads the names
# from SKILL.md's table and fails on one that falls to rerun-once here.
j17_remedy() {
    case "$1" in
        ErrVersionUnreadable) echo rerun ;;
        ErrConfigMalformed) echo fix-config ;;
        ErrTemplateMalformed) echo fix-template ;;
        ErrSchemaMismatch) echo newer-binary ;;
        ErrSchemaVerifyFailed) echo stop ;;
        ErrJournalMigrationRefused) echo fix-cutover ;;
        ErrJournalMigrationIncomplete) echo complete-forward ;;
        ErrMoveConflict) echo apply-message ;;
        ErrAgentsLive) echo stop-agents ;;
        ErrMoveFailed) echo fix-cause ;;
        *) echo rerun-once ;;
    esac
}

# j17_table_names: the err_name of every row of SKILL.md's "Exit 5's cause line"
# table (the row "any other name" has none), one per line.
j17_table_names() {
    local line in=0 name
    while IFS= read -r line; do
        if [[ "$line" == "### Exit 5's cause line" ]]; then in=1; continue; fi
        [[ "$in" -eq 1 ]] || continue
        [[ "$line" != "#"* ]] || break
        if [[ "$line" =~ ^\|\ \`(Err[A-Za-z]+)\` ]]; then name="${BASH_REMATCH[1]}"; echo "$name"; fi
    done <"$REPO_ROOT/skills/install-agent-director/SKILL.md"
}

# The setups for test_J17's cases: each leaves an exit 5 of J7ARGV in J7H.
# j17_lock: step 2's read of an older store fails as under a held lock.
j17_lock() { j7_older_store && j7_run 1; }
# j17_config_refused: an older store under a config agent-director refuses.
j17_config_refused() {
    j7_older_store || return 1
    printf '[defaults]\nexpire_retention_days = -1\n' >"$J7H/.config/agent-director/config.toml"
    run_journal "$J7H" "${J7ARGV[@]}"
}
# j17_template_refused: an older store under a template the agent-rename
# migration refuses (two claude_args lines). The headline's @J7H@ is J7H.
j17_template_refused() {
    j7_pre_rename_store || return 1
    mkdir -p "$J7H/.config/agent-director/templates" || return 1
    printf 'claude_args = ["--a"]\nclaude_args = ["--b"]\n' >"$J7H/.config/agent-director/templates/t.toml" || return 1
    run_journal "$J7H" "${J7ARGV[@]}"
}
# j17_newer_store: a store one version newer than BIN.
j17_newer_store() {
    j7_installed || return 1
    "$SQLITE" -batch -init /dev/null "$J7H/.config/agent-director/state.db" "PRAGMA user_version = $((SCHEMA + 1));"
    run_journal "$J7H" "${J7ARGV[@]}"
}
# j17_mismatch: an older store whose step-5 read gives the pre-migration version.
j17_mismatch() { j7_older_store && j7_run 2 "$PRE_CUTOVER_SCHEMA"; }
# The canonical cutover failure fixture preserves the complete old schema/data
# and uses the shared write-failure handle, never another trigger definition.
j17_journal_refused() {
    j6_failing_migration "$@" || return 1
    J7H="$J6H" J7ARGV=("${J6ARGV[@]}")
}
# j17_fake <mode>: a fresh install of FAKE_AD, J7ARGV with FAKE_AD as
# --binary, whose `list` does <mode>; J17_RELAY is that list's stderr with
# every line indented two spaces, as step 4 relays a failed open's.
j17_fake() {
    J7H="$(new_home)"
    printf '%s' "$1" >"$J7H/fake-list"
    J7ARGV=(bash "$LOOSE" --binary "$FAKE_AD" --admin-binary "$ADMIN" --no-hooks --no-symlink)
    J17_RELAY="$(env -i HOME="$J7H" "$FAKE_AD" list 2>&1 >/dev/null | sed 's/^/  /')"
    run_journal "$J7H" "${J7ARGV[@]}"
}

# The move setups reuse the J23-J25 ones (old_home, MOVE_ARGV; defined below,
# before any test runs): each leaves an exit 5 of MOVE_ARGV in J7H.
# j17_both_dirs: the old directory and a new one both exist (J23's both-present).
j17_both_dirs() {
    J7H="$(new_home)" J7ARGV=("${MOVE_ARGV[@]}")
    old_home "$J7H"
    mkdir -p "$J7H/.config/agent-director/templates" || return 1
    printf '# the new config\n' >"$J7H/.config/agent-director/config.toml"
    run_journal "$J7H" "${J7ARGV[@]}"
}
# j17_both_dirs_template: the same, the new directory holding only a template
# (what the table says make-template made; the CLI's make-template is refused
# with ErrOldLayout on an old-only host, so the file is written directly, as
# J23's templ case does); J17_COPY is the template to copy back after the move.
j17_both_dirs_template() {
    J7H="$(new_home)" J7ARGV=("${MOVE_ARGV[@]}") J17_COPY=mine.toml
    old_home "$J7H"
    mkdir -p "$J7H/.config/agent-director/templates" || return 1
    printf '# made by make-template\n' >"$J7H/.config/agent-director/templates/mine.toml"
    run_journal "$J7H" "${J7ARGV[@]}"
}
# j17_agents_live: a process running the old binary (a copy of sleep as the old
# directory's bin/agent-director, J24's); J17_PID is its pid.
j17_agents_live() {
    local phys i
    J7H="$(new_home)" J7ARGV=("${MOVE_ARGV[@]}")
    old_home "$J7H"
    cp "$(type -P sleep)" "$J7H/.agent-director/bin/agent-director" || return 1
    phys="$(cd -P "$J7H/.agent-director" && pwd -P)/bin/agent-director"
    "$J7H/.agent-director/bin/agent-director" 600 &
    J17_PID=$!
    for i in $(seq 100); do
        [[ "$(readlink "/proc/$J17_PID/exe")" == "$phys" ]] && break
        sleep 0.05
    done
    run_journal "$J7H" "${J7ARGV[@]}"
}
# j17_fifo: a fifo in the old directory (J25's), which the move cannot copy.
j17_fifo() {
    J7H="$(new_home)" J7ARGV=("${MOVE_ARGV[@]}")
    old_home "$J7H"
    mkfifo "$J7H/.agent-director/odd.fifo" || return 1
    run_journal "$J7H" "${J7ARGV[@]}"
}
# j17_reap: stop the process j17_agents_live started, if it still runs.
j17_reap() {
    [[ -z "$J17_PID" ]] || { kill "$J17_PID" 2>/dev/null; wait "$J17_PID" 2>/dev/null; }
    J17_PID=""
}

# J17: "Every exit 5 ends with one line on stderr, its last, naming the cause:
# `install.sh: err_name=<Name>`. Branch on <Name>, never on the text above it"
# (install.sh --help). Per case <setup>|<headline>|<Name>|<config fix>: the
# exit 5 <setup> leaves has <headline> on stderr (the site the case is for) and
# one cause line, its last, naming <Name>. The remedy is chosen from that line
# alone (j17_remedy) and followed: rerun runs J7ARGV again with the lock gone,
# fix-config applies the sed <config fix> to config.toml and re-runs (fix-template
# applies the same sed to the template the headline names: ErrTemplateMalformed,
# --help's "fix the template the message names, then re-run"),
# fix-cutover and complete-forward clear only the injected fault and re-run
# with a fresh backup, preserving the first; the relayed action then verifies;
# newer-binary installs BIN_NEWER; the move names (the table's rows): apply-message
# runs the commands the message advises under the marker <config fix> gives, as
# written (both directories, the new one holding only a template: it is set aside, then the template copied back),
# stop-agents stops the process the message lists, fix-cause removes the fifo
# the message names; each then installs, the move done. rerun-once runs J7ARGV
# again, which, the cause unchanged, fails with the same name: then, as for
# stop, it is a human's turn. The FAKE_AD cases: no store after an open that
# succeeded, and a failed open whose stderr (relayed below <headline>, every
# line indented) holds no envelope (a multi-line panic), one whose err_name is
# no Err... name (one holding a cause line, which must stay inside the
# envelope), or one with an err_name install.sh's own remedies do not name.
test_J17_ExitFiveCauseLineDecidesRemedy() {
    local setup headline name fix cause remedy want_bin want_v relayed fifo tname J17_RELAY J17_PID="" J17_COPY="" aside backup before
    local -a words seen=() argv0=("${J7ARGV[@]}")
    local -a J7ARGV # j17_fake sets its own
    run "$(new_home)" bash "$LOOSE" --help
    expect_rc 0 "install.sh --help" || return
    [[ "$(flat "$OUT")" == *'Every exit 5 ends with one line on stderr, its last, naming the cause: `install.sh: err_name=<Name>`. Branch on <Name>, never on the text above it. ErrVersionInstallRefused preserves the admin publication details; unreadable or interrupted output means an unknown outcome, not rollback. Correct the cause and rerun the same install with the same tag, pair and flags for forward recovery: docs/operator-actions.md "Recovering a versioned install". Other causes: ErrVersionUnreadable (re-run unless the read reports ErrUnknownVerb), ErrConfigMalformed (fix config.toml, then re-run), ErrSchemaMismatch (install a newer agent-director), ErrSchemaVerifyFailed (needs a human), ErrMoveConflict (the directory layout cannot be moved as it is: the message names the one cause and its remedy; change nothing else, apply the remedy, re-run), ErrAgentsLive (an agent or an agent-director process runs against the old ~/.agent-director, or its live rows could not be read: stop whatever starts agents, then every agent, every serve and every caller, and re-run; a re-run reads the rows again), ErrMoveFailed (moving ~/.agent-director to ~/.config/agent-director failed before the rename, a full disk being the usual cause: the partial new directory was removed and the old directory is untouched; fix the cause and re-run), or, when the store open fails another way, agent-director'"'"'s own err_name. ErrTemplateMalformed is agent-director'"'"'s own catalogued name (errnames.Catalog); fix the template the message names, then re-run. ErrMoveConflict, ErrAgentsLive and ErrMoveFailed come from the move of AD'"'"'s directory (SR-11.7), which this release makes once on an upgrade from a release that kept its files in ~/.agent-director, before any binary is replaced; ErrMoveConflict and ErrAgentsLive are raised in pre-flight, changing nothing. They are install.sh'"'"'s own names, as ErrVersionUnreadable is, not agent-director'"'"'s. An upgrade that crosses the native-input journal cutover adds three: ErrJournalMigrationRefused (pre-flight refused, or the cutover refused and the installer put the previous install back: the install is as before the run; fix the reported cause, then re-run with a new --journal-backup directory), ErrJournalMigrationIncomplete (the install did not finish successfully, though the cutover may have committed, and this release stays installed; follow the message, then docs/operator-actions.md "install.sh stops with ErrJournalMigrationIncomplete") and ErrSchemaVerifyFailed for a restore that could not finish (needs a human; put the listed copies back as docs/operator-actions.md "Putting back a kept install" describes). ErrJournalMigrationIncomplete is install.sh'"'"'s own name.'* ]] \
        || bad "--help lacks the cause-line contract: $(flat "$OUT")"
    [[ "$(flat "$OUT")" == *'ErrUpgradeRefused is also install.sh'*'found live rows (agents_live) or could not read them (agent_rows_unreadable). Pre-flight changed nothing; follow the envelope'* ]] \
        || bad "--help lacks the exempt live-row refusal: $(flat "$OUT")"
    while IFS='|' read -r setup headline name fix <&3; do
        j17_reap
        J7ARGV=("${argv0[@]}") J17_RELAY="" J17_COPY="" aside=""
        read -r -a words <<<"$setup"
        "${words[@]}" || { bad "$setup: setup failed"; continue; }
        headline="${headline//@J7H@/$J7H}"
        expect_exit5 "$name" "$setup" || continue
        grep -qxF "$headline" "$ERR" || bad "$setup: no \"$headline\" line: $(flat "$ERR")"
        if [[ -n "$J17_RELAY" ]]; then
            relayed="$(grep -m1 -xF -A"$(wc -l <<<"$J17_RELAY")" "$headline" "$ERR" | tail -n +2)"
            [[ "$relayed" == "$J17_RELAY" ]] \
                || bad "$setup: below \"$headline\": $(paste -sd'|' <<<"$relayed"); want the open's stderr, every line indented two spaces: $(paste -sd'|' <<<"$J17_RELAY")"
        fi
        cause="$(tail -n 1 "$ERR")"
        remedy="$(j17_remedy "${cause#install.sh: err_name=}")"
        seen+=("$name")
        want_bin="$BIN" want_v="$SCHEMA"
        case "$remedy" in
            rerun) run_journal "$J7H" "${J7ARGV[@]}" ;;
            fix-config)
                sed -i "$fix" "$J7H/.config/agent-director/config.toml"
                run_journal "$J7H" "${J7ARGV[@]}" ;;
            fix-template)
                # The template the headline names (no other file is touched), then re-run.
                [[ "$headline" == "install.sh: template "*" sets claude_args more than once; refusing to install." ]] || bad "$setup: the headline does not name a template: $headline"
                sed -i "$fix" "$J7H/.config/agent-director/templates/t.toml"
                run_journal "$J7H" "${J7ARGV[@]}" ;;
            newer-binary)
                want_bin="$BIN_NEWER" want_v=$((SCHEMA + 1))
                run "$J7H" bash "$LOOSE" --binary "$BIN_NEWER" --admin-binary "$ADMIN" --no-hooks --no-symlink ;;
            fix-cutover|complete-forward)
                if [[ "$remedy" == fix-cutover ]]; then
                    expect_advice "Fix the reported cause, then re-run this release's installer with a new backup directory:"
                else
                    expect_advice "To complete forward, fix the reported cause, then re-run this release's installer with a new backup directory:"
                fi
                j6_expect_step_failed
                j6_assert_rollback
                backup="$J7H.journal-backup-$((RUN_N - 1))"
                [[ -f "$backup/COMPLETE" ]] || { bad "$setup: no stopped-writer backup"; continue; }
                before="$(j14_snap "$backup")"
                j6_repair_hop "$J7H/.config/agent-director/state.db" || { bad "$setup: resolve reported cause"; continue; }
                run_journal "$J7H" "${J7ARGV[@]}"
                [[ "$(j14_snap "$backup")" == "$before" ]] || bad "$setup: retry changed the original backup"
                [[ -f "$J7H.journal-backup-$((RUN_N - 1))/COMPLETE" ]] || bad "$setup: no new verification backup"
                [[ ! -e "$(sentinel "$J7H")" ]] || bad "$setup: successful verification left the sentinel"
                expect_rc 0 "$setup: the installer re-run" || continue
                journal_verify "$J7H" # then migrate-journal, as the action says
                ;;
            apply-message)
                # The message names the cause and its remedy: its commands, as written, under the marker in <config fix> (a
                # rename, never a delete), then the re-run.
                [[ -z "$J17_COPY" ]] || aside="$(aside_of "$fix")"
                follow_cmds "$J7H" "$fix" || continue
                run_journal "$J7H" "${J7ARGV[@]}" ;;
            stop-agents)
                # Stop what runs against the old directory (here the one process the message lists), then re-run.
                [[ -n "$J17_PID" ]] || { bad "$setup: no process to stop"; continue; }
                [[ "$(flat "$ERR")" == *"Processes running the old binary (pid, executable): $J17_PID "* ]] \
                    || bad "$setup: the message does not list pid $J17_PID: $(flat "$ERR")"
                j17_reap
                run_journal "$J7H" "${J7ARGV[@]}" ;;
            fix-cause)
                # The cause the message names, a fifo to remove or move out of the old directory, then the re-run.
                fifo="$(sed -n "s|^install\.sh: moving .* failed: cannot copy \(.*\): it is not a regular file.*|\1|p" "$ERR")"
                [[ -n "$fifo" ]] || { bad "$setup: the message names no cause to fix: $(flat "$ERR")"; continue; }
                run_advised "$J7H" "$ROOT" "rm -- $(printf '%q' "$fifo")"
                expect_rc 0 "$setup: remove $fifo" || continue
                run_journal "$J7H" "${J7ARGV[@]}" ;;
            rerun-once)
                expect_advice "re-running this install will retry it."
                run_journal "$J7H" "${J7ARGV[@]}"
                expect_exit5 "${cause#install.sh: err_name=}" "$setup: re-run once after \"$cause\""
                continue ;;
            stop) continue ;;
        esac
        expect_rc 0 "$setup: $remedy after \"$cause\"" || continue
        expect_installed "$J7H" "$want_bin" "$ADMIN"
        [[ "$(db_version "$J7H")" == "$want_v" ]] || bad "$setup: store at v$(db_version "$J7H") after $remedy; want v$want_v"
        if [[ "$remedy" == apply-message && -n "$J17_COPY" ]]; then # "copy any template wanted from it into the moved directory"
            cp "$aside/templates/$J17_COPY" "$J7H/.config/agent-director/templates/" || bad "$setup: copy $J17_COPY from $aside"
            [[ -f "$J7H/.config/agent-director/templates/$J17_COPY" ]] || bad "$setup: $J17_COPY is not in the moved directory"
        fi
    done 3<<'EOF'
j17_lock|install.sh: reading state.db's schema version FAILED|ErrVersionUnreadable|
j17_config_refused|install.sh: agent-director refused its config file (ErrConfigMalformed)|ErrConfigMalformed|/^expire_retention_days = /d
j17_template_refused|install.sh: template @J7H@/.config/agent-director/templates/t.toml sets claude_args more than once; refusing to install.|ErrTemplateMalformed|/^claude_args = \["--b"\]$/d
j17_newer_store|install.sh: store open (agent-director list) failed after install|ErrSchemaMismatch|
j17_mismatch|install.sh: schema migration verification FAILED|ErrSchemaVerifyFailed|
j17_journal_refused|install.sh: the cutover did not commit; this release stays installed.|ErrJournalMigrationIncomplete|
j17_journal_refused pre-0.11.0|install.sh: the cutover was refused before changing the previous install's store; the previous install was put back as it was before the run.|ErrJournalMigrationRefused|
j17_fake ok|install.sh: state.db was not created by the store open|ErrSchemaVerifyFailed|
j17_fake panic|install.sh: store open (agent-director list) failed after install|ErrStoreOpen|
j17_fake odd-name|install.sh: store open (agent-director list) failed after install|ErrStoreOpen|
j17_fake other-name|install.sh: store open (agent-director list) failed after install|ErrSchemaMigrationRequired|
j17_both_dirs|install.sh: both @J7H@/.agent-director and @J7H@/.config/agent-director exist; refusing to install.|ErrMoveConflict|If the old directory holds the install in use, set the new one aside; the re-run moves the old directory in:
j17_both_dirs_template|install.sh: both @J7H@/.agent-director and @J7H@/.config/agent-director exist; refusing to install.|ErrMoveConflict|If the old directory holds the install in use, set the new one aside; the re-run moves the old directory in:
j17_agents_live|install.sh: AD's old directory is in use; refusing to upgrade while an agent or agent-director process runs.|ErrAgentsLive|
j17_fifo|install.sh: moving @J7H@/.agent-director to @J7H@/.config/agent-director failed: cannot copy @J7H@/.agent-director/odd.fifo: it is not a regular file, a directory or a link (a fifo, a socket or a device, say). Remove it or move it out of @J7H@/.agent-director, then re-run|ErrMoveFailed|
EOF
    j17_reap
    # SKILL.md's legacy rows each have a j17_remedy case and a row above.
    # The publication row is exercised with capable pairs by
    # TestStagedPublicationOutcomes and TestStagedDocumentUpgradeRollbackRecovery.
    # ErrUpgradeRefused needs a genuine v20 install: TestUpgradeLiveRows
    # exercises its live/unreadable refusals and the file-only exclusion;
    # TestAdviceFollow_J46_CrossingLiveRows follows the shared stop/sweep advice.
    while IFS= read -r tname; do
        [[ "$tname" != ErrVersionInstallRefused && "$tname" != ErrUpgradeRefused ]] || continue
        [[ "$(j17_remedy "$tname")" != rerun-once ]] || bad "SKILL.md's exit-5 table has $tname, which j17_remedy has no case for"
        [[ " ${seen[*]} " == *" $tname "* ]] || bad "SKILL.md's exit-5 table has $tname, which no J17 row triggers"
    done < <(j17_table_names)
    [[ "$(j17_table_names | wc -l)" -ge 8 ]] || bad "read only $(j17_table_names | wc -l) names from SKILL.md's exit-5 table"
}

# ---- J18: settings.json of another shape, hooks on (b.cfq, b.dzu) ------------------

# J18: "It is valid JSON, but not an object whose hooks hold event lists, the
# shape Claude Code reads. Fix it, then re-run this install." Or, when the event
# lists are lists but hold an entry, or an entry's hooks list a hook, that is
# neither an object nor null (b.dzu): "It is valid JSON, and its hooks hold event
# lists, but an entry in an event list, or a hook in an entry's hooks list, is
# not an object, the shape Claude Code reads. Not an object:", each such value's
# path on a line of its own, then "Fix it, then re-run this install." A file
# wrong on both sides gets the first. A hooks-on install over such a
# settings.json exits 4, the hook merge failure, with jq's error on the line
# above its headline and no exit-5 cause line, and leaves the file byte for
# byte with nothing beside it; rewritten to that shape (for the second, the
# listed values taken out, nulls kept), the re-run injects both hooks. Per case
# <settings.json>|<fixed>|<paths listed, none for the first>, @CMD@ the help
# hook's command: a SessionStart object holding that hook is not the hook
# already there (b.zbg).
test_J18_SettingsShapeFixAndRerun() {
    local -a argv=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-symlink) # hooks on
    local -a paths
    local h sj settings fixed odd above
    local want="install.sh: cannot merge the hooks into ~/.claude/settings.json (jq's error is above)"
    local outer="It is valid JSON, but not an object whose hooks hold event lists, the shape Claude Code reads."
    local inner="It is valid JSON, and its hooks hold event lists, but an entry in an event list, or a hook in an entry's hooks list, is not an object, the shape Claude Code reads. Not an object:"
    while IFS='|' read -r settings fixed odd <&3; do
        h="$(new_home)" sj="$h/.claude/settings.json"
        settings="${settings//@CMD@/$h/.config/agent-director/bin/agent-director help}"
        fixed="${fixed//@CMD@/$h/.config/agent-director/bin/agent-director help}"
        mkdir -p "$h/.claude" && printf '%s\n' "$settings" >"$sj"
        run "$h" "${argv[@]}"
        expect_rc 4 "settings.json $settings" || continue
        if [[ -z "$odd" ]]; then
            expect_advice "$want $outer Fix it, then re-run this install."
            [[ "$(flat "$ERR")" != *"Not an object:"* ]] || bad "$settings: lists values for an outer shape: $(flat "$ERR")"
        else
            read -r -a paths <<<"$odd"
            expect_advice "$want $inner $odd Fix it, then re-run this install."
            [[ "$(grep -xE '    \.hooks\.\S+' "$ERR")" == "$(printf '    %s\n' "${paths[@]}")" ]] \
                || bad "$settings: want each of \"$odd\" on a line of its own, indented 4: $(paste -sd'|' "$ERR")"
            [[ "$(flat "$ERR")" != *"$outer"* ]] || bad "$settings: the outer-shape text for values in the lists: $(flat "$ERR")"
        fi
        above="$(grep -m1 -xF -B1 "$want" "$ERR" | head -n 1)"
        [[ "$above" == "jq: error"* ]] || bad "$settings: the line above \"$want\" is not jq's error: $(paste -sd'|' "$ERR")"
        # The merge's error only: the query that lists the paths fails too on
        # some outer shapes ([] and {"hooks":"x"}), and its error stays hidden.
        [[ "$(grep -c '^jq: error' "$ERR")" == 1 ]] || bad "$settings: want one jq error, the merge's: $(paste -sd'|' "$ERR")"
        if grep -q '^install\.sh: err_name=' "$ERR"; then
            bad "$settings: an exit-5 cause line on exit 4: $(flat "$ERR")"
        fi
        cmp -s "$sj" <(printf '%s\n' "$settings") || bad "$settings: settings.json changed: $(<"$sj")"
        if compgen -G "$sj.*" >/dev/null; then
            bad "$settings: left beside settings.json: $(compgen -G "$sj.*")"
        fi
        printf '%s\n' "$fixed" >"$sj"
        run "$h" "${argv[@]}"
        expect_rc 0 "$settings fixed to $fixed: re-run" || continue
        hooks_injected "$h" || bad "$settings fixed to $fixed: hooks not injected: $(<"$sj")"
    done 3<<'EOF'
[]|{}|
{"hooks":"x"}|{"hooks":{}}|
{"hooks":{"SessionEnd":{}}}|{"hooks":{"SessionEnd":[]}}|
{"hooks":{"SessionStart":{"x":{"hooks":[{"type":"command","command":"@CMD@"}]}}}}|{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"@CMD@"}]}]}}|
{"hooks":{"SessionStart":["x"],"SessionEnd":{}}}|{"hooks":{"SessionStart":[],"SessionEnd":[]}}|
{"hooks":{"SessionStart":["x"]}}|{"hooks":{"SessionStart":[]}}|.hooks.SessionStart[0]
{"hooks":{"SessionStart":[{"hooks":["x"]}]}}|{"hooks":{"SessionStart":[{"hooks":[]}]}}|.hooks.SessionStart[0].hooks[0]
{"hooks":{"SessionStart":[null,{"hooks":[null]}],"SessionEnd":[{"matcher":"compact","hooks":[null,{},"y"]},2]}}|{"hooks":{"SessionStart":[null,{"hooks":[null]}],"SessionEnd":[{"matcher":"compact","hooks":[null,{}]}]}}|.hooks.SessionEnd[0].hooks[2] .hooks.SessionEnd[1]
{"hooks":{"SessionStart":[1,{"hooks":[{},false]}],"SessionEnd":[{"hooks":["y"]}]}}|{"hooks":{"SessionStart":[{"hooks":[{}]}],"SessionEnd":[{"hooks":[]}]}}|.hooks.SessionStart[0] .hooks.SessionStart[1].hooks[1] .hooks.SessionEnd[0].hooks[0]
EOF
}

# J18: "Only a value the merge reads stops it, so such a file can still
# install." (SKILL.md, b.dzu) A hooks-on install over a settings.json holding a
# value that is neither an object nor null where the merge does not read it
# exits 0, injects both hooks and keeps that value as it was. Per case
# <settings.json>|<path>|<its value> (@CMD@ the help hook's command): the hooks
# list of a SessionEnd entry whose matcher is not "compact", and a SessionStart
# entry after the one holding the help hook, where `any` has stopped.
test_J18_UnreadValueStillMerges() {
    local -a argv=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-symlink) # hooks on
    local h sj settings path value got
    while IFS='|' read -r settings path value <&3; do
        h="$(new_home)" sj="$h/.claude/settings.json"
        settings="${settings//@CMD@/$h/.config/agent-director/bin/agent-director help}"
        mkdir -p "$h/.claude" && printf '%s\n' "$settings" >"$sj"
        run "$h" "${argv[@]}"
        expect_rc 0 "settings.json $settings" || continue
        hooks_injected "$h" || bad "$settings: hooks not injected: $(<"$sj")"
        got="$(jq -c "$path" "$sj")"
        [[ "$got" == "$value" ]] || bad "$settings: $path is $got; want $value, as it was: $(<"$sj")"
    done 3<<'EOF'
{"hooks":{"SessionEnd":[{"hooks":["y"]}]}}|.hooks.SessionEnd[0]|{"hooks":["y"]}
{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"@CMD@"}]},"x"]}}|.hooks.SessionStart[1]|"x"
EOF
}

# ---- J19: [store] busy_timeout_ms install.sh cannot read (b.c7f) -------------------

# J19: each reason install.sh gives for a [store] busy_timeout_ms line it cannot
# read, word for word, naming the line, then "Nothing was installed or changed.
# Re-run this install after the change.": the refusal changes nothing under
# HOME; making the change the reason names and re-running installs, and
# agent-director loads the changed config. Per row
# <store>|<config>|<line>|<reason>|<changed config> (printf %b): <store> fresh,
# or older (installed under the changed config, then set one version back,
# which the re-run migrates in place).
test_J19_BusyTimeoutRefusedFixAndRerun() {
    local store broken line advice fixed h cfg db before
    local want="install.sh: cannot tell how long agent-director waits for a locked store database; refusing to install."
    while IFS='|' read -r store broken line advice fixed <&3; do
        h="$(new_home)" cfg="$h/.config/agent-director/config.toml" db="$h/.config/agent-director/state.db"
        mkdir -p "$h/.config/agent-director"
        if [[ "$store" == older ]]; then
            printf '%b\n' "$fixed" >"$cfg"
            run_journal "$h" "${J7ARGV[@]}"
            expect_rc 0 "\"$broken\": first install" || continue
            keep_older "$db"
        fi
        printf '%b\n' "$broken" >"$cfg"
        before="$(j14_snap "$h")"
        run_journal "$h" "${J7ARGV[@]}"
        expect_exit5 ErrConfigMalformed "config \"$broken\"" || continue
        [[ "$(head -n 1 "$ERR")" == "$want" ]] || bad "\"$broken\": first stderr line \"$(head -n 1 "$ERR")\"; want \"$want\""
        expect_advice "config : $cfg line $line"
        expect_advice "$advice"
        expect_advice "Nothing was installed or changed. Re-run this install after the change."
        [[ "$(j14_snap "$h")" == "$before" ]] || bad "\"$broken\": the refusal changed $h: $(diff <(echo "$before") <(j14_snap "$h"))"
        printf '%b\n' "$fixed" >"$cfg"
        run_journal "$h" "${J7ARGV[@]}"
        expect_rc 0 "\"$broken\": re-run after the change to \"$fixed\"" || continue
        if [[ "$store" == older ]]; then
            expect_store "$h" "$db" "\"$broken\"" migrated
        else
            expect_store "$h" "$db" "\"$broken\""
        fi
        run "$h" "$h/.config/agent-director/bin/agent-director" list
        expect_rc 0 "\"$broken\": agent-director list after the change"
    done 3<<'EOF'
fresh|[store]\nBUSY_TIMEOUT_MS = 2500|2 : BUSY_TIMEOUT_MS = 2500|agent-director reads this key as busy_timeout_ms: its TOML decoder matches names regardless of letter case. Write it as busy_timeout_ms.|[store]\nbusy_timeout_ms = 2500
older|[defaults]\nrelay_mode = "off"\n[store]\nbusy_timeout_ms = 2500\nbusy_timeout_ms = 3000|5 : busy_timeout_ms = 3000|This sets busy_timeout_ms a second time. Keep one.|[defaults]\nrelay_mode = "off"\n[store]\nbusy_timeout_ms = 2500
older|[store]\nbusy_timeout_ms = "2500"|2 : busy_timeout_ms = "2500"|busy_timeout_ms's value is not a whole number in decimal digits, such as 10000, optionally followed by a # comment. Write it in that form, without quotes, a decimal point or a 0x, 0o or 0b prefix.|[store]\nbusy_timeout_ms = 2500
fresh|[store]\nbusy_timeout_ms = 2.5e3|2 : busy_timeout_ms = 2.5e3|busy_timeout_ms's value is not a whole number in decimal digits, such as 10000, optionally followed by a # comment. Write it in that form, without quotes, a decimal point or a 0x, 0o or 0b prefix.|[store]\nbusy_timeout_ms = 2500
fresh|[store]\nbusy_timeout_ms = 0x9c4 # ms|2 : busy_timeout_ms = 0x9c4 # ms|busy_timeout_ms's value is not a whole number in decimal digits, such as 10000, optionally followed by a # comment. Write it in that form, without quotes, a decimal point or a 0x, 0o or 0b prefix.|[store]\nbusy_timeout_ms = 2500 # ms
EOF
}

# ---- J20: a symlinked settings.json or config.toml install.sh cannot write through (b.nw5)

# J20: "Fix the link so it reaches a file in a directory you can write in. Or
# re-run this install with --no-hooks, which edits neither file, and add what
# the merges add where the files come from ..." With hooks on, a settings.json
# (exit 4) or config.toml (exit 5) linked to a file in a 0555 directory (a
# stand-in for a read-only /nix/store) is refused, changing nothing under HOME.
# Per file, each way out: fix-link points the link at a copy in a directory one
# can write in, and the re-run merges through it, keeping the link; no-hooks
# re-runs with --no-hooks, which leaves the link and its file alone, then adds
# to that file what the advice names, after which a hooks-on install over it
# finds nothing to add.
test_J20_LinkUnwritableFixOrNoHooks() {
    local -a argv=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-symlink) # hooks on
    local file follow h dir link store plain before added now
    for file in settings.json config.toml; do
        for follow in fix-link no-hooks; do
            h="$(new_home)" store="$h/store" dir="$h/.claude" plain='{"theme":"dark"}'
            [[ "$file" == settings.json ]] || dir="$h/.config/agent-director" plain='[defaults]\nrelay_mode = "off"'
            link="$dir/$file"
            mkdir -p "$dir" "$store" && printf '%b\n' "$plain" >"$store/$file" && ln -s "$store/$file" "$link" \
                && chmod 0555 "$store" || { bad "$file, $follow: setup failed"; continue; }
            before="$(j14_snap "$h")"
            run "$h" "${argv[@]}"
            if [[ "$file" == settings.json ]]; then
                expect_rc 4 "$file linked into a read-only directory" || continue
            else
                expect_exit5 ErrConfigMalformed "$file linked into a read-only directory" || continue
            fi
            [[ "$(head -n 1 "$ERR")" == "install.sh: cannot merge into $link through its symlink; refusing to install." ]] \
                || bad "$file: first stderr line \"$(head -n 1 "$ERR")\""
            expect_advice "link : $link target : $store/$file The target's directory, $store, cannot be written in (a read-only file system, say, such as home-manager's /nix/store). With hooks on, install.sh writes its merges into the file a symlinked settings.json or config.toml resolves to, keeping the link. Fix the link so it reaches a file in a directory you can write in. Or re-run this install with --no-hooks, which edits neither file, and add what the merges add where the files come from (your dotfiles or home-manager configuration, say): in settings.json, a SessionStart hook and a SessionEnd hook with matcher \"compact\", each a command hook running \"$(expected_help_command "$h")\"; in config.toml, inject_help_hook = true under [defaults]. Nothing was installed or changed. Re-run this install after the change."
            [[ "$(j14_snap "$h")" == "$before" ]] || bad "$file: the refusal changed $h: $(diff <(echo "$before") <(j14_snap "$h"))"
            if [[ "$follow" == fix-link ]]; then
                mkdir "$h/dotfiles" && cp "$store/$file" "$h/dotfiles/$file" && ln -sfn "$h/dotfiles/$file" "$link"
                run "$h" "${argv[@]}"
                expect_rc 0 "$file: re-run after fixing the link" || continue
                expect_installed "$h" "$BIN" "$ADMIN"
                [[ "$(readlink "$link")" == "$h/dotfiles/$file" ]] || bad "$file: the re-run left the link naming \"$(readlink "$link")\""
                if [[ "$file" == settings.json ]]; then
                    hooks_injected "$h" || bad "$file: hooks not merged through the fixed link: $(<"$h/dotfiles/$file")"
                else
                    grep -qx 'inject_help_hook = true' "$h/dotfiles/$file" || bad "$file: key not merged through the fixed link: $(<"$h/dotfiles/$file")"
                fi
                continue
            fi
            run "$h" "${argv[@]}" --no-hooks
            expect_rc 0 "$file: re-run with --no-hooks" || continue
            expect_installed "$h" "$BIN" "$ADMIN"
            [[ "$(readlink "$link")" == "$store/$file" && "$(<"$store/$file")" == "$(printf '%b' "$plain")" ]] \
                || bad "$file: --no-hooks changed the link or its file: $(readlink "$link"), $(<"$store/$file")"
            # Add what the advice names where the file comes from: the store,
            # rebuilt, and left writable so the install below can show it adds
            # nothing (settings.json compared as JSON, as the merge rewrites it).
            chmod 0755 "$store"
            if [[ "$file" == settings.json ]]; then
                added="$(jq --arg c "$(expected_help_command "$h")" '
                    .hooks.SessionStart += [{hooks: [{type: "command", command: $c}]}]
                    | .hooks.SessionEnd += [{matcher: "compact", hooks: [{type: "command", command: $c}]}]' "$store/$file")"
                printf '%s\n' "$added" >"$store/$file"
                added="$(jq -S . "$store/$file")"
            else
                printf 'inject_help_hook = true\n' >>"$store/$file"
                added="$(<"$store/$file")"
            fi
            run "$h" "${argv[@]}"
            expect_rc 0 "$file: hooks-on install over what the advice added" || continue
            [[ "$file" == settings.json ]] && now="$(jq -S . "$store/$file")" || now="$(<"$store/$file")"
            [[ "$now" == "$added" ]] || bad "$file: the merge added to what the advice named: $(<"$store/$file")"
            run "$h" "$h/.config/agent-director/bin/agent-director" list
            expect_rc 0 "$file: agent-director list after the advice's additions"
        done
    done
}

# ---- J21: settings.json holding several JSON documents, hooks on (b.zbg) -----------

# J21: "Each is valid JSON, but the file must hold one JSON object, the shape
# Claude Code reads. Fix it, then re-run this install." A hooks-on install over
# a settings.json holding several JSON documents exits 4, naming how many, with
# no exit-5 cause line and no "hooks : injected", and leaves the file byte for
# byte with nothing beside it; rewritten as one object, the re-run injects both
# hooks. Per case <settings.json>|<documents>|<fixed> (printf %b).
test_J21_SettingsDocumentsFixAndRerun() {
    local -a argv=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-symlink) # hooks on
    local h sj settings docs fixed want
    while IFS='|' read -r settings docs fixed <&3; do
        h="$(new_home)" sj="$h/.claude/settings.json"
        want="install.sh: cannot merge the hooks into ~/.claude/settings.json: it holds $docs JSON documents"
        mkdir -p "$h/.claude" && printf '%b\n' "$settings" >"$sj"
        run "$h" "${argv[@]}"
        expect_rc 4 "settings.json $settings" || continue
        grep -qxF "$want" "$ERR" || bad "$settings: no stderr line \"$want\": $(paste -sd'|' "$ERR")"
        expect_advice "$want Each is valid JSON, but the file must hold one JSON object, the shape Claude Code reads. Fix it, then re-run this install."
        if grep -q '^install\.sh: err_name=' "$ERR"; then
            bad "$settings: an exit-5 cause line on exit 4: $(flat "$ERR")"
        fi
        if grep -q 'hooks   : injected' "$OUT"; then
            bad "$settings: \"hooks : injected\" printed on the refusal"
        fi
        cmp -s "$sj" <(printf '%b\n' "$settings") || bad "$settings: settings.json changed: $(<"$sj")"
        if compgen -G "$sj.*" >/dev/null; then
            bad "$settings: left beside settings.json: $(compgen -G "$sj.*")"
        fi
        printf '%b\n' "$fixed" >"$sj"
        run "$h" "${argv[@]}"
        expect_rc 0 "$settings fixed to $fixed: re-run" || continue
        hooks_injected "$h" || bad "$settings fixed to $fixed: hooks not injected: $(<"$sj")"
    done 3<<'EOF'
{} {}|2|{}
{"theme":"dark"}\n{"hooks":{}}\n{}|3|{"theme":"dark","hooks":{}}
EOF
}

# ---- J22: no store where install.sh expects one after the open (b.iks) -------------

# J22: "Check db_path in the config file, and whether anything (a cleanup, say)
# removed or moved the store. To keep a moved store's sessions, put it back at
# the state.db path above first: with no store there, a re-run creates a new,
# empty one. Then re-run this install: it reads db_path again and opens the
# store there. If a re-run fails this same way, ... contact the maintainers."
# An install of FAKE_AD whose open succeeds and leaves no store at the state.db
# path, per <cause>:
#   db-path   db_path changed to ~/custom/s.db between pre-flight and the open
#             (a fresh install), which made the store there: the config file
#             names it, and the re-run installs over that store;
#   moved     after the open migrated an older store, a cleanup moved it away:
#             put back, the re-run installs over that same store;
#   custom    as moved, with db_path set to ~/custom/s.db before the first
#             install: the headline and the state.db line name that path, not
#             state.db, and the store put back there is the one installed over;
#   not-back  as moved, not put back: the re-run makes a new store, and the
#             moved one stays as it was;
#   none      the open makes no store: db_path is unset, nothing moved one, and
#             the re-run fails the same way. Contacting the maintainers is a
#             human step; not followed.
test_J22_NoStoreAfterOpenCheckAndRerun() {
    local -a J7ARGV=(bash "$LOOSE" --binary "$FAKE_AD" --admin-binary "$FAKE_ADMIN" --no-hooks --no-symlink)
    local cause h db cfg moved set_to want_set name put_back moved_sum first
    for cause in db-path moved custom not-back none; do
        h="$(new_home)" db="$h/.config/agent-director/state.db" cfg="$h/.config/agent-director/config.toml"
        moved="$h/attic/state.db.bak" want_set="" name="state.db"
        printf around >"$h/fake-list"
        case "$cause" in
            db-path)
                want_set='"~/custom/s.db"'
                printf '[store]\ndb_path = %s\n' "$want_set" >"$h/changed.toml"
                echo 'mv "$HOME/changed.toml" "$HOME/.config/agent-director/config.toml"' >"$h/fake-before" ;;
            moved | custom | not-back)
                if [[ "$cause" == custom ]]; then
                    want_set='"~/custom/s.db"' db="$h/custom/s.db" name="$h/custom/s.db"
                    mkdir -p "$h/.config/agent-director"
                    printf '[store]\ndb_path = %s\n' "$want_set" >"$cfg"
                fi
                run_journal "$h" "${J7ARGV[@]}"
                expect_rc 0 "$cause: first install" || continue
                keep_older "$db"
                printf 'mkdir "$HOME/attic" && mv "%s" "$HOME/attic/state.db.bak"\n' "$db" >"$h/fake-after" ;;
            none) printf ok >"$h/fake-list" ;;
        esac
        run_journal "$h" "${J7ARGV[@]}"
        expect_exit5 ErrSchemaVerifyFailed "$cause: no store after the open" || continue
        [[ "$(head -n 1 "$ERR")" == "install.sh: $name was not created by the store open" ]] \
            || bad "$cause: first stderr line \"$(head -n 1 "$ERR")\"; want \"install.sh: $name was not created by the store open\""
        expect_advice "state.db: $db config : $cfg The store open (agent-director list) succeeded, yet there is no store at the state.db path above, where install.sh expected it. agent-director opens its store at [store] db_path in the config file above (~/.config/agent-director/state.db when unset), and install.sh read that file before the open. So either db_path changed since and agent-director opened a store somewhere else, or something removed or moved the store after the open. Check db_path in the config file, and whether anything (a cleanup, say) removed or moved the store. To keep a moved store's sessions, put it back at the state.db path above first: with no store there, a re-run creates a new, empty one. Then re-run this install: it reads db_path again and opens the store there. If a re-run fails this same way, the installed agent-director does not open its store where this install.sh expects it: contact the maintainers."
        # Check db_path in the config file the advice names.
        set_to="$(sed -n 's/^db_path = //p' "$(advice_after "  config  : ")" 2>/dev/null)"
        [[ "$set_to" == "$want_set" ]] || bad "$cause: db_path in the config file is \"$set_to\"; want \"$want_set\""
        put_back="$(advice_after "  state.db: ")" || { bad "$cause: no state.db line"; continue; }
        [[ "$put_back" == "$db" ]] || bad "$cause: the state.db line names \"$put_back\"; want \"$db\""
        # db_path changed after pre-flight: the re-run opens the store there.
        if [[ "$cause" == db-path ]]; then db="$h/custom/s.db"; fi
        case "$cause" in
            moved | custom) mv "$moved" "$put_back" || { bad "$cause: put the store back at $put_back"; continue; } ;;
            not-back) moved_sum="$(sha256sum "$moved")" ;;
            none) [[ -z "$(find "$h" -type f -name '*.db*')" ]] || bad "$cause: a store under HOME: $(find "$h" -type f -name '*.db*')" ;;
        esac
        first="$ERR"
        run_journal "$h" "${J7ARGV[@]}"
        if [[ "$cause" == none ]]; then
            expect_exit5 ErrSchemaVerifyFailed "$cause: re-run" || continue
            cmp -s "$first" "$ERR" || bad "$cause: the re-run failed another way: $(diff "$first" "$ERR")"
            continue
        fi
        expect_rc 0 "$cause: re-run" || continue
        grep -qF " at $db (schema v$SCHEMA)" "$OUT" || bad "$cause: the re-run did not open the store at $db: $(flat "$OUT")"
        expect_store "$h" "$db" "$cause: re-run"
        case "$cause" in
            moved | custom) [[ "$(is_kept "$db")" == 1 ]] || bad "$cause: the store at $db is not the one put back" ;;
            not-back)
                [[ "$(is_kept "$db")" == 0 ]] || bad "$cause: the store at $db is the moved one, not a new one"
                [[ "$(sha256sum "$moved")" == "$moved_sum" ]] || bad "$cause: the moved store changed" ;;
        esac
    done
}

# ---- J23-J25, G8: the move of ~/.agent-director (SR-11.7) --------------------------

# The old layout's binary and store come from genuine releases, built from
# their git tags the first time a test needs them (most tests never
# do): a current binary refuses an old-layout home (ErrOldLayout), so only the
# old one can run the `find-missing` ErrAgentsLive advises, and only it makes a
# store in the shape the move carries over. Most cases skip without their
# tag; the guarded-release regression requires its tag so it cannot skip.
old_release_tag() {
    awk -v role="$1" '
        $1 == role { if (NF != 2 || found++) exit 1; tag = $2 }
        END {
            if (found != 1 || tag !~ /^v[0-9]+\.[0-9]+\.[0-9]+$/) exit 1
            print tag
        }
    ' "$HERE/release-revisions.txt"
}
OLD_REL_TAG=""
OLD_REL_BIN=""
OLD_REL_STORE=""
OLD_REL_ADMIN=""
OLD_REL_INSTALL=""

# need_old_release [role] [with-admin|check-only]: select the declared release (default:
# advice), build its binary and empty store once per revision, and set OLD_REL_*.
# with-admin additionally builds its matching operator binary for an install.
# check-only requires the tag without building or running anything from it.
# Return 1 when the checkout lacks the tag; build or setup failures are fatal.
need_old_release() {
    local role="${1:-advice}" src h commit build_started
    OLD_REL_TAG="$(old_release_tag "$role")" || die "read $role tag from release-revisions.txt"
    OLD_REL_BIN="$ROOT/bin/agent-director-$OLD_REL_TAG"
    OLD_REL_STORE="$ROOT/old-release-$OLD_REL_TAG.db"
    OLD_REL_ADMIN="$ROOT/bin/agent-director-admin-$OLD_REL_TAG"
    src="$ROOT/old-release-$OLD_REL_TAG-src" h="$ROOT/old-release-$OLD_REL_TAG-home"
    OLD_REL_INSTALL="$src/skills/install-agent-director/install.sh"
    if ! commit="$(git -C "$REPO_ROOT" rev-parse -q --verify "refs/tags/$OLD_REL_TAG^{commit}" 2>/dev/null)"; then
        return 1
    fi
    [[ "${2:-}" != check-only ]] || return 0
    if [[ ! -x "$OLD_REL_BIN" || ! -f "$OLD_REL_STORE" ]]; then
        mkdir -p "$src" "$h" || die "mkdir for $OLD_REL_TAG"
        git -C "$REPO_ROOT" archive "$OLD_REL_TAG" | tar -x -C "$src" || die "extract $OLD_REL_TAG"
        build_started=$SECONDS
        (cd "$src" && CGO_ENABLED=0 go build -ldflags "-X $VERSION_PKG.Version=${OLD_REL_TAG#v} -X $VERSION_PKG.Commit=$commit" \
            -o "$OLD_REL_BIN" ./cmd/agent-director) || die "go build $OLD_REL_TAG"
        echo "    historical build: $OLD_REL_TAG agent-director $((SECONDS - build_started)) s"
        mkdir -p "$h/.agent-director" || die "mkdir $h/.agent-director"
        HOME="$h" "$OLD_REL_BIN" list >/dev/null || die "$OLD_REL_TAG list"
        "$SQLITE" -batch -init /dev/null "$h/.agent-director/state.db" ".backup \"$OLD_REL_STORE\"" || die "copy the $OLD_REL_TAG store"
    fi
    if [[ "${2:-}" == with-admin && ! -x "$OLD_REL_ADMIN" ]]; then
        build_started=$SECONDS
        (cd "$src" && CGO_ENABLED=0 go build -ldflags "-X $VERSION_PKG.Version=${OLD_REL_TAG#v} -X $VERSION_PKG.Commit=$commit" \
            -o "$OLD_REL_ADMIN" ./cmd/agent-director-admin) || die "go build $OLD_REL_TAG administrator"
        echo "    historical build: $OLD_REL_TAG agent-director-admin $((SECONDS - build_started)) s"
    fi
}

# old_release_or_skip: need_old_release, or skip the rest of this test.
old_release_or_skip() {
    need_old_release && return 0
    echo "    SKIP: git tag $OLD_REL_TAG is not in this checkout: the old layout's binary and store are built from it"
    T_SKIPPED=2
    return 1
}

# old_home<home> [store]: <home>/.agent-director as an install of the previous
# release left it: bin/agent-director, a config.toml and a template. With
# `store` the binary is that release's own and state.db its (empty) store;
# without, the binary is only a file and there is no store, so the install
# makes a new one.
old_home() {
    local o="$1/.agent-director"
    mkdir -p "$o/bin" "$o/templates" || die "mkdir $o"
    chmod 00700 "$o"
    if [[ "${2:-}" == store ]]; then
        cp "$OLD_REL_BIN" "$o/bin/agent-director" && cp "$OLD_REL_STORE" "$o/state.db" && chmod 0600 "$o/state.db" \
            || die "old_home $1: store"
    else
        cp "$BIN_OLD" "$o/bin/agent-director" || die "old_home $1: binary"
    fi
    printf '# the old config\n' >"$o/config.toml"
    printf '# the old template\n' >"$o/templates/t1.toml"
}

# old_row <home> <id> <state>: a row in <home>'s old store with no running
# agent, as after a crash. Use only columns shared by the guarded releases
# and v0.11.1: v0.7.8 has no pid or proc_starttime columns (b.ifp).
old_row() {
    "$SQLITE" -batch -init /dev/null "$1/.agent-director/state.db" "INSERT INTO spawns (claude_instance_id, state, cwd, tmux_session_name, relay_mode)
        VALUES ('$2', '$3', '/tmp', 's-$2', 'off');" || die "old_row $2"
}

# MOVE_ARGV: the install the move tests run, as often as they re-run it.
MOVE_ARGV=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-hooks --no-symlink)

# cmds_after <marker>: the commands the last run's stderr advises under its
# first line holding marker: the lines after it indented four spaces (the
# message indents two, the command two more), each trimmed.
cmds_after() {
    awk -v m="$1" 'f { if ($0 ~ /^    [^ ]/) { sub(/^ +/, ""); print; next } exit } index($0, m) { f = 1 }' "$ERR"
}

# aside_of <marker>: the last word of the first command under marker, the name
# a `mv` advised there sets a directory aside to.
aside_of() {
    local c
    local -a w
    c="$(cmds_after "$1" | head -n 1)"
    eval "w=($c)"
    printf '%s' "${w[${#w[@]} - 1]}"
}

# follow_cmds <home> <marker>: run, as written and in order, every command
# advised under marker; each must succeed. Fails (the test is told) with none.
follow_cmds() {
    local cmd n=0
    while IFS= read -r cmd; do
        n=$((n + 1))
        run_advised "$1" "$ROOT" "$cmd"
        expect_rc 0 "advised: $cmd" || return 1
    done < <(cmds_after "$2")
    [[ "$n" -gt 0 ]] || { bad "no command advised under \"$2\": $(flat "$ERR")"; return 1; }
}

# move_refused <home> <headline> [<phrase>...]: MOVE_ARGV in <home> exits 5,
# ErrMoveConflict, with the headline on a line of its own and each phrase in
# the message (spaces squeezed, lines joined), and changes nothing: the home is
# as it was.
move_refused() {
    local h="$1" headline="$2" before p
    shift 2
    before="$(j14_snap "$h")"
    run_journal "$h" "${MOVE_ARGV[@]}"
    expect_exit5 ErrMoveConflict "$headline" || return 1
    grep -qxF "install.sh: $headline" "$ERR" || { bad "no \"install.sh: $headline\" line: $(flat "$ERR")"; return 1; }
    expect_advice "Nothing was installed or changed. Re-run this install after the change."
    for p in "$@"; do expect_advice "$p"; done
    [[ "$(j14_snap "$h")" == "$before" ]] || bad "$headline: the refusal changed the home: $(diff <(printf '%s\n' "$before") <(j14_snap "$h") | head -n 6)"
}

# moved <home> <what> [<db>]: the last run (the re-run) exited 0 having moved
# the old directory: both binaries installed in the new one, which holds the old
# config.toml and template and a store at the current schema (<db>, default
# state.db), the old directory kept under its .pre-move name and the marker gone.
# Sets KEPT to the kept directory; call it directly, never in a subshell, which
# would lose its failures.
KEPT=""
moved() {
    local h="$1" n="$h/.config/agent-director" db="${3:-$h/.config/agent-director/state.db}"
    local -a kepts
    KEPT=""
    expect_rc 0 "$2: re-run" || return 1
    if [[ -z "${3:-}" ]]; then
        expect_installed "$h" "$BIN" "$ADMIN"
    else # [store] db_path puts the store elsewhere: the binaries only
        cmp -s "$n/bin/agent-director" "$BIN" && cmp -s "$n/admin/agent-director-admin" "$ADMIN" || bad "$2: the binaries are not installed in $n"
    fi
    kepts=("$h"/.agent-director.pre-move-*)
    if [[ ${#kepts[@]} -ne 1 || ! -d "${kepts[0]}" ]]; then
        bad "$2: the kept directories are ${kepts[*]}; want one $h/.agent-director.pre-move-<time>"
        return 1
    fi
    KEPT="${kepts[0]}"
    [[ ! -e "$h/.agent-director" ]] || bad "$2: $h/.agent-director is still there"
    [[ ! -e "$n/.move-incomplete" ]] || bad "$2: the marker is still in $n"
    [[ "$("$SQLITE" -batch -init /dev/null "$db" 'PRAGMA user_version;')" == "$SCHEMA" ]] || bad "$2: the store $db is not at v$SCHEMA"
    grep -qF "kept    : $KEPT" "$OUT" || bad "$2: the run does not say it kept $KEPT: $(flat "$OUT")"
}

# ---- J23: ErrMoveConflict ---------------------------------------------------

# J23: "<headline>; refusing to install." with the cause and its remedy:
# "Remove it, or fix it so it names a directory, then re-run: rm -- <new>",
# "Rename it aside, or fix it so it is a directory, then re-run: mv -- <new>
# <new>.aside-<time>", "Remove it, then re-run: rm -- <old>". Each is run as
# written, in the install's env; the re-run makes a fresh install (nothing to move).
test_J23_NewDirDanglingOrNotADirectory() {
    local h new cause cmd
    for cause in dangling file; do
        h="$(new_home)" new="$h/.config/agent-director"
        mkdir -p "$h/.config"
        if [[ "$cause" == dangling ]]; then
            ln -s "$h/nowhere" "$new"
            move_refused "$h" "$new is a dangling link; refusing to install." \
                "It points at $h/nowhere, which does not exist. Remove it, or fix it so it names a directory, then re-run:" || continue
            follow_cmds "$h" "Remove it, or fix it so it names a directory, then re-run:" || continue
            [[ ! -L "$new" ]] || bad "$cause: the link is still there"
        else
            printf 'not a directory\n' >"$new"
            move_refused "$h" "$new is not a directory; refusing to install." \
                "AD keeps its files in a directory there (or a link to one). Rename it aside, or fix it so it is a directory, then re-run:" || continue
            cmd="$(aside_of "Rename it aside, or fix it so it is a directory, then re-run:")"
            follow_cmds "$h" "Rename it aside, or fix it so it is a directory, then re-run:" || continue
            [[ "$(cat "$cmd")" == "not a directory" ]] || bad "$cause: the aside $cmd does not hold the file"
        fi
        run_journal "$h" "${MOVE_ARGV[@]}"
        expect_rc 0 "$cause: re-run" || continue
        expect_installed "$h" "$BIN" "$ADMIN"
        [[ -d "$new" && ! -L "$new" ]] || bad "$cause: $new is not a directory after the re-run"
        [[ "$(db_version "$h")" == "$SCHEMA" ]] || bad "$cause: the new store is not at v$SCHEMA"
    done
}

# J23: "<old> is a dangling link; refusing to install." ... "Remove it, then
# re-run: rm -- <old>": a link that is not the compatibility link; the re-run is
# a fresh install.
test_J23_OldDirDanglingLink() {
    local h="$(new_home)" old
    old="$h/.agent-director"
    ln -s "$h/nowhere" "$old"
    move_refused "$h" "$old is a dangling link; refusing to install." \
        "It points at $h/nowhere, which does not exist, and is not the compatibility link to $h/.config/agent-director. Remove it, then re-run:" || return
    follow_cmds "$h" "Remove it, then re-run:" || return
    [[ ! -L "$old" ]] || bad "the link is still there"
    run_journal "$h" "${MOVE_ARGV[@]}"
    expect_rc 0 "re-run" || return
    expect_installed "$h" "$BIN" "$ADMIN"
    [[ "$(db_version "$h")" == "$SCHEMA" ]] || bad "the new store is not at v$SCHEMA"
    [[ -z "$(find "$h" -maxdepth 1 -name '.agent-director*')" ]] || bad "a fresh install left: $(find "$h" -maxdepth 1 -name '.agent-director*')"
}

# J23: both directories present: "Set one aside, then re-run. If the old
# directory holds the install in use, set the new one aside; the re-run moves
# the old directory in: mv -- <new> <new>.aside-<time>" / "Otherwise (the new one
# holds the install in use), set the old one aside: mv -- <old>
# <old>.aside-<time>". Per case <which branch>, followed as written, then the
# re-run:
#   new    the first branch: the old directory is moved in, the new one is the
#          aside, still as it was;
#   old    the second: the install goes into the new directory, which the re-run
#          leaves as it was, and the old one is the aside, as it was;
#   templ  the first, for a new directory holding only a template make-template
#          made: after it, "copy any template you want from it into the moved
#          directory" (cp from the aside) puts the template in the moved one.
test_J23_BothPresentSetOneAside() {
    local h old new branch aside before_old before_new first second note
    first="If the old directory holds the install in use, set the new one aside; the re-run moves the old directory in:"
    second="Otherwise (the new one holds the install in use), set the old one aside:"
    note="A new directory holding only what make-template created (a templates directory, say) next to a real old install is the first case: set it aside, and copy any template you want from it into the moved directory afterwards."
    for branch in new old templ; do
        h="$(new_home)" old="$h/.agent-director" new="$h/.config/agent-director"
        old_home "$h"
        mkdir -p "$new/templates"
        if [[ "$branch" == templ ]]; then
            printf '# made by make-template\n' >"$new/templates/mine.toml"
        else
            printf '# the new config\n' >"$new/config.toml"
        fi
        before_old="$(j14_snap "$old")" before_new="$(j14_snap "$new")"
        move_refused "$h" "both $old and $new exist; refusing to install." \
            "This release moves the old directory into the new place, so only one of them may be there. Set one aside, then re-run. $first" \
            "$second" "$note" || continue
        if [[ "$branch" == old ]]; then
            aside="$(aside_of "$second")"
            follow_cmds "$h" "$second" || continue
        else
            aside="$(aside_of "$first")"
            follow_cmds "$h" "$first" || continue
        fi
        [[ -d "$aside" ]] || { bad "$branch: the aside $aside is not there"; continue; }
        run_journal "$h" "${MOVE_ARGV[@]}"
        if [[ "$branch" == old ]]; then
            expect_rc 0 "$branch: re-run" || continue
            expect_installed "$h" "$BIN" "$ADMIN"
            [[ "$(j14_snap "$aside")" == "$before_old" ]] || bad "$branch: the old directory, set aside, changed"
            [[ "$(cat "$new/config.toml")" == "# the new config" ]] || bad "$branch: the new directory's config.toml changed"
            [[ ! -e "$h/.agent-director" ]] || bad "$branch: $h/.agent-director is back"
            [[ -z "$(find "$h" -maxdepth 1 -name '.agent-director.pre-move-*')" ]] || bad "$branch: a move ran"
            [[ "$(db_version "$h")" == "$SCHEMA" ]] || bad "$branch: the new store is not at v$SCHEMA"
            continue
        fi
        moved "$h" "$branch" || continue
        [[ "$(j14_snap "$aside")" == "$before_new" ]] || bad "$branch: the new directory, set aside, changed"
        [[ "$(cat "$new/config.toml")" == "# the old config" ]] || bad "$branch: the moved config.toml is not the old one"
        [[ "$(cat "$new/templates/t1.toml")" == "# the old template" ]] || bad "$branch: the old template did not move"
        if [[ "$branch" == templ ]]; then
            [[ ! -e "$new/templates/mine.toml" ]] || bad "$branch: the set-aside template is in the moved directory already"
            cp "$aside/templates/mine.toml" "$new/templates/" || bad "$branch: copy the template from $aside"
            [[ "$(cat "$new/templates/mine.toml")" == "# made by make-template" ]] || bad "$branch: the copied template differs"
        fi
    done
}

# J23: a link the move will not follow: "<path> is a link; refusing to install.
# ... Replace the link with a copy of what it points at, re-run, and make the
# link again in the new directory afterwards if you want it:" then the cp, rm
# (a directory) or mv, as written. Per case <what is the link>: the old directory
# itself, its config.toml, its templates directory, an entry of that, or the
# store (a link to a file inside the old directory). Each re-run moves the copy
# the commands made into the new directory, as a file or directory, no link,
# with what the link led to, and leaves the target where it was. The templates
# the move carries are migrated for the agent rename on the way (agent = "claude"
# added, a copy kept), the config.toml too if it names the old key.
test_J23_LinkInOldDirCopyAndRerun() {
    local h o n what link target before_target want_head marker
    marker="Replace the link with a copy of what it points at, re-run, and make the link again in the new directory afterwards if you want it:"
    old_release_or_skip || return
    for what in dir config templates template store; do
        h="$(new_home)" o="$h/.agent-director" n="$h/.config/agent-director"
        old_home "$h" store
        want_head=""
        case "$what" in
            dir)
                link="$o" target="$h/elsewhere" want_head="$o is a link; refusing to install."
                mv "$o" "$target" && ln -s "$target" "$link" ;;
            config)
                link="$o/config.toml" target="$h/cfg-target.toml" want_head="$o/config.toml is a link; refusing to install."
                mv "$link" "$target" && ln -s "$target" "$link" ;;
            templates)
                link="$o/templates" target="$h/tpl-target" want_head="$o/templates is a link; refusing to install."
                mv "$link" "$target" && ln -s "$target" "$link" ;;
            template)
                link="$o/templates/t2.toml" target="$h/t2-target.toml" want_head="template $o/templates/t2.toml is a link; refusing to install."
                printf '# a linked template\n' >"$target" && ln -s "$target" "$link" ;;
            store)
                link="$o/state.db" target="$o/store-real.db" want_head="the store $o/state.db is a link; refusing to install."
                mv "$link" "$target" && ln -s "$target" "$link" ;;
        esac || { bad "$what: set up the link"; continue; }
        before_target="$(link_target_sum "$target")"
        move_refused "$h" "$want_head" "$marker" || continue
        follow_cmds "$h" "$marker" || continue
        [[ ! -L "$link" ]] || { bad "$what: $link is still a link after the advised commands"; continue; }
        run_journal "$h" "${MOVE_ARGV[@]}"
        moved "$h" "$what" || continue
        [[ ! -L "$n" && ! -L "$n/config.toml" && ! -L "$n/templates" && ! -L "$n/templates/t1.toml" && ! -L "$n/state.db" ]] \
            || bad "$what: the new directory holds a link: $(find "$n" -type l)"
        [[ "$(cat "$n/config.toml")" == "# the old config" ]] || bad "$what: the moved config.toml is not the old one"
        # The moved templates are migrated for the agent rename (they hold no agent key, so each gains agent = "claude"),
        # each after a copy of the bytes it had.
        [[ "$(cat "$n/templates/t1.toml")" == "# the old template"$'\n''agent = "claude"' ]] || bad "$what: the old template did not move, migrated: $(cat "$n/templates/t1.toml")"
        [[ "$(cat "$n"/templates/t1.toml.pre-agent-rename.*)" == "# the old template" ]] || bad "$what: the old template has no copy of its bytes"
        [[ "$what" != template ]] || [[ "$(cat "$n/templates/t2.toml")" == "# a linked template"$'\n''agent = "claude"' ]] || bad "$what: the linked template is not copied as a file, migrated: $(cat "$n/templates/t2.toml")"
        # What a link led to is where it was (the store's target moves with the old directory).
        [[ "$what" == store ]] || [[ "$(link_target_sum "$target")" == "$before_target" ]] || bad "$what: the link's target $target changed"
    done
}

# link_target_sum <path>: the checksum of a file, or of every file under a directory.
link_target_sum() {
    if [[ -d "$1" ]]; then (cd "$1" && find . -type f -exec sha256sum {} + | sort); else sha256sum "$1"; fi
}

# J23: "cannot place [store] db_path <path> against the old directory; refusing
# to install. ... Create the directory, or correct the value in <config>, then
# re-run: mkdir -p -- <dir>": a db_path whose directory (inside the old
# directory) is missing. The re-run moves, with the key rewritten to the new
# directory, where the store is made.
test_J23_PathKeyUnresolvableMakeDirAndRerun() {
    local h o n key marker
    h="$(new_home)" o="$h/.agent-director" n="$h/.config/agent-director"
    old_home "$h"
    key="$o/data/s.db"
    printf '[store]\ndb_path = "%s"\n' "$key" >"$o/config.toml"
    marker="Create the directory, or correct the value in $o/config.toml, then re-run:"
    move_refused "$h" "cannot place [store] db_path $key against the old directory; refusing to install." \
        "Its directory, $o/data, is missing or cannot be read, so install.sh cannot tell whether the path is inside $o, which the move needs to know. $marker" || return
    follow_cmds "$h" "$marker" || return
    [[ -d "$o/data" ]] || bad "$o/data was not made"
    run_journal "$h" "${MOVE_ARGV[@]}"
    moved "$h" "key" "$n/data/s.db" || return
    grep -qxF "db_path = \"$n/data/s.db\"" "$n/config.toml" || bad "the moved config.toml does not name the new store: $(cat "$n/config.toml")"
}

# ---- J24: ErrAgentsLive -----------------------------------------------------

# agents_live_refused <home> <headline>: MOVE_ARGV exits 5, ErrAgentsLive, the
# headline first and the old binary and store named, changing nothing.
agents_live_refused() {
    local h="$1" before after
    before="$(j14_snap "$h")"
    run_journal "$h" "${MOVE_ARGV[@]}"
    expect_exit5 ErrAgentsLive "$2" || return 1
    [[ "$(head -n 1 "$ERR")" == "install.sh: AD's old directory is in use; refusing to upgrade while an agent or agent-director process runs." ]] \
        || bad "$2: first stderr line \"$(head -n 1 "$ERR")\""
    expect_advice "old binary: $h/.agent-director/bin/agent-director old store : $h/.agent-director/state.db"
    expect_advice "Nothing was installed or changed. Re-run this install after the change."
    after="$(j14_snap "$h")"
    [[ "$after" == "$before" ]] || bad "$2: the refusal changed the home: $(diff <(printf '%s\n' "$before") <(printf '%s\n' "$after") | head -n 6)"
}

# J24: follow the printed backup/bridge (for a guarded schema), reconciliation
# and live-row inspection before retrying the move. No agent or caller runs.
# Both the backup and the migrated store retain the rows' history (b.ifp).
j24_spawn_history() {
    local db="$1" idcol="${2:-claude_instance_id}" sessioncol="${3:-claude_session_id}"
    "$SQLITE" -batch -init /dev/null -separator '|' "$db" \
        "SELECT $idcol, COALESCE(parent_id, ''), COALESCE($sessioncol, ''), COALESCE(jsonl_path, ''), labels FROM spawns ORDER BY $idcol;"
}

j24_live_row_find_missing_then_rerun() {
    local h o rows marker inspection bridge_marker advice_file schema source_tag history backup backups=0 quoted_bin
    h="$(new_home)" o="$h/.agent-director"
    printf -v quoted_bin '%q' "$o/bin/agent-director"
    old_home "$h" store
    old_row "$h" id-gone working
    old_row "$h" id-ended ended
    "$SQLITE" -batch -init /dev/null "$o/state.db" "
        UPDATE spawns SET claude_session_id = 'session-' || claude_instance_id,
            jsonl_path = '/retained/' || claude_instance_id || '.jsonl', labels = '{\"team\":\"recovery\"}';
        UPDATE spawns SET parent_id = 'id-ended' WHERE claude_instance_id = 'id-gone';" || die "seed J24 history"
    history="$(j24_spawn_history "$o/state.db")" || die "read J24 history"
    schema="$("$SQLITE" -batch -init /dev/null "$o/state.db" 'PRAGMA user_version;')" || die "read J24 schema"
    source_tag="$OLD_REL_TAG"
    marker="Reconcile rows only after establishing their agents have exited:"
    inspection="Check the rows left live; do not upgrade while any remain. A missing row is not proof of process exit:"
    agents_live_refused "$h" "a live row" || return
    advice_file="$ERR"
    expect_advice "Rows in a live state (state, instance id): working id-gone Stop whatever starts agents (a scheduler, a loop, a caller), then every agent, every serve and every caller, and re-run this install from a shell AD did not start."
    expect_advice "Establish that every agent, serve and caller has stopped. Run recovery as the agents' user in their tmux environment, and keep them stopped until this install finishes."
    expect_advice "$marker"
    expect_advice "$inspection"
    [[ "$(flat "$ERR")" != *"id-ended"* ]] || bad "the row that ended is listed as live"
    [[ "$(flat "$ERR")" != *"Processes running the old binary"* ]] || bad "a process is listed: $(flat "$ERR")"
    if [[ "$schema" == 1 || "$schema" == 2 ]]; then
        case "$HOST_ARCH" in
            Linux/x86_64|Darwin/arm64) ;;
            *)
                grep -qxF "  v0.11.1's installer does not run on this host (it supports Linux/x86_64 and Darwin/arm64); leave this install refused." "$ERR" \
                    || bad "the unsupported bridge host lacks its exact refusal advice"
                [[ "$(flat "$ERR")" != *"--from-release v0.11.1"* ]] || bad "an unsupported host was offered a bridge install"
                [[ "$(flat "$ERR")" != *".backup"* ]] || bad "an unsupported host was offered a store backup"
                # agents_live_refused above verifies exit 5, ErrAgentsLive and
                # the whole home unchanged. Do not follow the guarded sweep.
                return
                ;;
        esac
        expect_advice "v0.11.1's installer requires claude on PATH even with --no-hooks."
        bridge_marker="The old store is schema v${schema}; its find-missing may leave stopped agents' rows live. First back up the store and install v0.11.1 with its own installer (stop if any command fails):"
        expect_advice "$bridge_marker"
        follow_cmds "$h" "$bridge_marker" || return
        cmp -s "$o/bin/agent-director" "$FAKE_CURL_BRIDGE_BIN" || bad "the bridge main binary was not installed"
        cmp -s "$o/admin/agent-director-admin" "$FAKE_CURL_BRIDGE_ADMIN" || bad "the matching bridge administrator was not installed"
        [[ ! -e "$h/.config/agent-director" ]] || bad "the bridge moved the old directory"
        for backup in "$h"/agent-director-recovery-*/state.db; do
            [[ -f "$backup" ]] || continue
            backups=$((backups + 1))
            [[ "$(j24_spawn_history "$backup")" == "$history" ]] || bad "the pre-bridge backup lost history"
            [[ "$("$SQLITE" -batch -init /dev/null "$backup" 'PRAGMA user_version;')" == "$schema" ]] || bad "the backup is not the original schema"
            [[ "$("$SQLITE" -batch -init /dev/null "$backup" "SELECT state FROM spawns WHERE claude_instance_id = 'id-gone';")" == working ]] \
                || bad "the backup did not precede reconciliation"
            cmp -s "${backup%/*}/install.sh" "$FAKE_CURL_BRIDGE_SCRIPT" || bad "recovery did not fetch the pinned installer"
        done
        [[ "$backups" == 1 ]] || bad "want one retained pre-bridge backup, got $backups"
    else
        [[ "$(flat "$ERR")" != *"--from-release v0.11.1"* ]] || bad "a newer old store was told to install the bridge"
    fi
    ERR="$advice_file"
    [[ "$(line_after "$marker")" == "$quoted_bin find-missing" ]] || bad "the find-missing line is \"$(line_after "$marker")\"; want \"$quoted_bin find-missing\""
    follow_cmds "$h" "$marker" || return
    [[ "$(jq -c '{count,ids}' "$OUT")" == '{"count":1,"ids":["id-gone"]}' ]] \
        || bad "$source_tag recovery returned $(cat "$OUT"); want count 1 and ids [\"id-gone\"]"
    rows="$("$SQLITE" -batch -init /dev/null -separator ' ' "$o/state.db" \
        'SELECT claude_instance_id, state FROM spawns ORDER BY claude_instance_id;' | paste -sd'|')"
    [[ "$rows" == "id-ended ended|id-gone missing" ]] \
        || bad "$source_tag rows after advised find-missing: \"$rows\"; want id-ended ended|id-gone missing"
    [[ "$(j24_spawn_history "$o/state.db")" == "$history" ]] || bad "reconciliation lost history"
    ERR="$advice_file"
    [[ "$(line_after "$inspection")" == "$quoted_bin list --state pending,waiting,working,check_permission,ask_user" ]] \
        || bad "the live-row inspection command differs from the documented command"
    follow_cmds "$h" "$inspection" || return
    [[ "$(jq -c '.spawns' "$OUT")" == '[]' ]] || bad "inspection still found live rows: $(cat "$OUT")"
    run_journal "$h" "${MOVE_ARGV[@]}"
    moved "$h" "re-run" || return
    run "$h" "$BIN" list
    expect_rc 0 "list after the move" || return
    rows="$(jq -r '.spawns[] | "\(.instance_id) \(.state)"' "$OUT" | sort | paste -sd'|')"
    [[ "$rows" == "id-ended ended|id-gone missing" ]] || bad "rows after the move: \"$rows\"; want id-ended ended|id-gone missing"
    [[ "$(j24_spawn_history "$h/.config/agent-director/state.db" instance_id session_id)" == "$history" ]] \
        || bad "the migrated store lost ids, parent links, session/transcript references or labels"
}

test_J24_LiveRowFindMissingThenRerun() {
    old_release_or_skip || return
    j24_live_row_find_missing_then_rerun
}

# b.ifp: the same printed recovery must work on a genuine guarded release.
# Run in an isolated container with no inherited instance-id-bearing processes:
# clearing only this invocation's environment cannot empty the old global probe.
test_J24_GuardedReleaseFindMissingThenRerun() {
    need_old_release advice check-only || die "required bridge tag $OLD_REL_TAG is not in this checkout"
    case "$HOST_ARCH" in
        Linux/x86_64|Darwin/arm64)
            need_old_release advice with-admin || die "required bridge tag $OLD_REL_TAG is not in this checkout"
            FAKE_CURL_BRIDGE_BIN="$OLD_REL_BIN" FAKE_CURL_BRIDGE_ADMIN="$OLD_REL_ADMIN" FAKE_CURL_BRIDGE_SCRIPT="$OLD_REL_INSTALL"
            ;;
    esac
    need_old_release advice-guarded || die "required regression tag $OLD_REL_TAG is not in this checkout"
    j24_live_row_find_missing_then_rerun
}

# J24: a process running the old binary (a serve, say; here a copy of sleep as
# the old directory's bin/agent-director). "Stop ... every serve ... and
# re-run this install": the process the refusal lists is stopped (its pid read
# from the message), then the re-run moves.
test_J24_RunningOldBinaryStopItThenRerun() {
    local h o pid listed phys i
    h="$(new_home)" o="$h/.agent-director"
    old_home "$h"
    cp "$(type -P sleep)" "$o/bin/agent-director" || { bad "copy sleep"; return; }
    phys="$(cd -P "$o" && pwd -P)/bin/agent-director"
    "$o/bin/agent-director" 600 &
    pid=$!
    for i in $(seq 100); do
        [[ "$(readlink "/proc/$pid/exe")" == "$phys" ]] && break
        sleep 0.05
    done
    agents_live_refused "$h" "a process"
    expect_advice "Processes running the old binary (pid, executable): $pid $phys A Claude Code session's own MCP server (agent-director serve --stdio) is one such process: it runs the old binary until that session ends. Stop whatever starts agents"
    listed="$(grep -A1 -F "  Processes running the old binary (pid, executable):" "$ERR" | tail -n 1 | awk '{print $1}')"
    [[ "$listed" == "$pid" ]] || bad "the process listed is \"$listed\"; want $pid"
    [[ "$(flat "$ERR")" != *"Rows in a live state"* ]] || bad "a row is listed as live: $(flat "$ERR")"
    kill "$listed" 2>/dev/null
    wait "$pid" 2>/dev/null
    ! kill -0 "$pid" 2>/dev/null || bad "pid $pid still runs after it was stopped"
    run_journal "$h" "${MOVE_ARGV[@]}"
    moved "$h" "re-run"
}

# J24: rows that could not be read (the store busy past its busy timeout): "The
# live rows could not be read (...), so the install cannot tell whether an agent
# runs. A re-run reads them again. sqlite3 said:" with sqlite3's own error
# below, and no advice to stop anything. The advised plain re-run reads them,
# finds none and moves.
test_J24_UnreadableRowsPlainRerun() {
    local h before
    old_release_or_skip || return
    h="$(new_home)"
    old_home "$h" store
    before="$(j14_snap "$h")"
    J7H="$h" J7ARGV=("${MOVE_ARGV[@]}")
    j7_run 1 "" "$SHIM_LOCK_ERR" 5 'SELECT state,'
    [[ "$(cat "$h.sqlite3-calls")" == 1 ]] || bad "live-row failure did not reach exactly the intended query"
    expect_exit5 ErrAgentsLive "unreadable rows" || return
    expect_advice "The live rows could not be read (the store was busy past its busy timeout of 10000 ms, or is unreadable), so the install cannot tell whether an agent runs. A re-run reads them again. sqlite3 said: $SHIM_LOCK_ERR Nothing was installed or changed. Re-run this install after the change."
    [[ "$(flat "$ERR")" != *"Stop whatever starts agents"* ]] || bad "a read that failed advises stopping agents: $(flat "$ERR")"
    [[ ! -e "$h/.config" ]] || bad "the refusal made $h/.config"
    [[ "$(j14_snap "$h")" == "$before" ]] || bad "unreadable live-row refusal changed the old install: $(diff <(printf '%s\n' "$before") <(j14_snap "$h"))"
    run_journal "$h" "${MOVE_ARGV[@]}"
    moved "$h" "re-run"
}

# ---- J25: ErrMoveFailed -----------------------------------------------------

# cp_fails <dir> <glob>: a cp stand-in in <dir> (a test puts <dir> on PATH_EXTRA)
# that, for a destination matching <glob>, fails as cp does on a full disk; every
# other call runs the real one.
cp_fails() {
    mkdir -p "$1" || die "mkdir $1"
    cat >"$1/cp" <<EOF
#!/bin/bash
if [[ "\${!#}" == $2 ]]; then
    echo "cp: error writing '\${!#}': No space left on device" >&2
    exit 1
fi
exec "$(type -P cp)" "\$@"
EOF
    chmod 0755 "$1/cp" || die "chmod $1/cp"
}
CP_FAILS="$ROOT/cp-fails"
cp_fails "$CP_FAILS" '*/.config/agent-director/*'

# J25: "moving <old> to <new> failed: <cause>", "The partial <new> was removed
# (and so was ~/.config, when the move had created it); <old> was not changed."
# and "A full disk is the usual cause: free some space (or fix the cause above),
# then re-run this install." The cause is fixed as it says, then the re-run
# moves. Per case <cause>:
#   fifo  a fifo in the old directory ("Remove it or move it out of <old>, then
#         re-run"): it is removed, and the kept directory has no fifo;
#   disk  a copy into the new directory fails with "No space left on device":
#         the space is freed (the failing cp is gone).
test_J25_MoveFailedFixCauseAndRerun() {
    local h o n cause before fifo head
    for cause in fifo disk; do
        h="$(new_home)" o="$h/.agent-director" n="$h/.config/agent-director"
        old_home "$h"
        if [[ "$cause" == fifo ]]; then
            mkfifo "$o/odd.fifo" || { bad "mkfifo"; continue; }
        else
            PATH_EXTRA="$CP_FAILS"
        fi
        before="$(j14_snap "$o")"
        run_journal "$h" "${MOVE_ARGV[@]}"
        expect_exit5 ErrMoveFailed "$cause" || continue
        head="$(head -n 1 "$ERR")"
        if [[ "$cause" == fifo ]]; then
            [[ "$head" == "install.sh: moving $o to $n failed: cannot copy $o/odd.fifo: it is not a regular file, a directory or a link (a fifo, a socket or a device, say). Remove it or move it out of $o, then re-run" ]] \
                || bad "$cause: first stderr line \"$head\""
        else
            [[ "$head" == "cp: error writing '$n/"* ]] || bad "$cause: first stderr line \"$head\"; want cp's own error"
            grep -q "^install\.sh: moving $o to $n failed: cannot copy $o/.* to $n/" "$ERR" || bad "$cause: no \"moving ... failed: cannot copy\" line: $(flat "$ERR")"
        fi
        expect_advice "The partial $n was removed (and so was ~/.config, when the move had created it); $o was not changed. A full disk is the usual cause: free some space (or fix the cause above), then re-run this install."
        [[ ! -e "$h/.config" ]] || bad "$cause: $h/.config is left"
        [[ "$(j14_snap "$o")" == "$before" ]] || bad "$cause: the old directory changed: $(diff <(printf '%s\n' "$before") <(j14_snap "$o") | head -n 6)"
        [[ -z "$(find "$h" -maxdepth 1 -name '.agent-director.pre-move-*')" ]] || bad "$cause: a kept directory was made"
        if [[ "$cause" == fifo ]]; then
            fifo="$(sed -n "s|^install\.sh: moving .* failed: cannot copy \(.*\): it is not a regular file.*|\1|p" "$ERR")"
            run_advised "$h" "$ROOT" "rm -- $(printf '%q' "$fifo")"
            expect_rc 0 "$cause: remove the fifo" || continue
        else
            PATH_EXTRA=""
        fi
        run_journal "$h" "${MOVE_ARGV[@]}"
        moved "$h" "$cause" || continue
        [[ ! -e "$KEPT/odd.fifo" && ! -e "$n/odd.fifo" ]] || bad "$cause: the fifo is still there"
        [[ "$(cat "$n/config.toml")" == "# the old config" ]] || bad "$cause: the moved config.toml is not the old one"
    done
}

# J26 is retired (not reused): install.sh no longer refuses an absolute or ~/ path
# key that reaches outside the old directory through a link inside it, so it gives
# no advice to follow; the move rewrites the key (TestMovePathKeyOutwardRewritten).

# ---- J27: no supported agent found (SR-11.1) -----------------------------

# j27_toolbox: a TOOLBOX without Claude, Codex or Cursor, in $ROOT/toolbox-no-agents, for
# a test that makes it its own with `local TOOLBOX`; every other tool is the
# same link or fake.
j27_toolbox() {
    local f
    rm -rf "$ROOT/toolbox-no-agents" && mkdir -p "$ROOT/toolbox-no-agents" || return 1
    for f in "$ROOT/toolbox"/*; do
        [[ "${f##*/}" == claude || "${f##*/}" == codex || "${f##*/}" == agent || "${f##*/}" == cursor ]] && continue
        ln -s "$(readlink -f "$f")" "$ROOT/toolbox-no-agents/${f##*/}" || return 1
    done
}

# j27_codex <dir>: a codex in <dir> that, if run, leaves <dir>/ran (install.sh
# must never run it: codex --version writes files in the Codex folder, RN-24).
j27_codex() {
    mkdir -p "$1" && printf '#!/bin/bash\ntouch "%s/ran"\necho "codex 0.0.0"\n' "$1" >"$1/codex" && chmod 0755 "$1/codex"
}

j27_cursor() {
    mkdir -p "$ROOT/cursor-on-path" && printf '#!/bin/bash\ntouch "%s/ran"\nexit 73\n' "$ROOT/cursor-on-path" >"$ROOT/cursor-on-path/agent" && chmod 0755 "$ROOT/cursor-on-path/agent"
}

# j27_refused <home> <claude reason> <codex reason> [old]: the refusal of an
# install of J7ARGV with no agent: exit 2, headline, a reason per agent, the
# advice word for word, and nothing changed. With a fourth argument, `old`, the
# home is an old-layout one (the move is due): MOVE_ARGV runs and the advice
# names the OLD directory's config.toml, the file pre-flight read.
j27_refused() {
    local h="$1" cfg="$1/.config/agent-director/config.toml" before
    local -a argv=("${J7ARGV[@]}")
    if [[ "${4:-}" == old ]]; then
        cfg="$1/.agent-director/config.toml"
        argv=("${MOVE_ARGV[@]}")
    fi
    before="$(j14_snap "$h")"
    run "$h" "${argv[@]}"
    expect_rc 2 "no agent: ${2}" || return 1
    [[ "$(head -n 1 "$ERR")" == "install.sh: no supported agent (Claude Code, Codex or Cursor) was found; refusing to install." ]] \
        || bad "first stderr line \"$(head -n 1 "$ERR")\""
    expect_advice "Claude Code: $2 Codex : $3 Cursor : ${5:-agent is not on PATH, and [launch] cursor_path is not set} agent-director launches Claude Code, Codex and Cursor agents and needs at least one of them. Install one, then re-run this install: Claude Code: https://claude.com/claude-code, with claude on PATH, or its absolute path as claude_path under [launch] in $cfg. Codex: see Requirements in docs/install.md (https://github.com/gabemahoney/agent-director/blob/main/docs/install.md), with codex on PATH, or its absolute path as codex_path under [launch] in $cfg. Cursor: install the standalone agent program (https://cursor.com/install), with agent on PATH, or its absolute path as cursor_path under [launch] in $cfg. The Cursor editor's cursor command does not count. Nothing was installed or changed. Re-run this install after the change."
    [[ "$(j14_snap "$h")" == "$before" ]] || bad "the refusal changed $h: $(diff <(echo "$before") <(j14_snap "$h"))"
    expect_nothing_installed "$h"
}

# J27, the move due: an old-layout home with no agent. The refusal names the OLD
# directory's config.toml (the file pre-flight read; the new one is not made
# yet), and nothing moves. Following the advice to the letter (claude_path, or
# codex_path, under [launch] there) and re-running installs and completes the
# move: no ErrMoveConflict, the line carried to the new config.toml.
test_J27_MoveDueNeitherAgentOldConfigAdvice() {
    local h which key claude="$ROOT/toolbox/claude" codex="$ROOT/codex-on-path/codex" prog
    local TOOLBOX
    j27_toolbox || { bad "make the toolbox without agents"; return; }
    TOOLBOX="$ROOT/toolbox-no-agents"
    j27_codex "$ROOT/codex-on-path" || { bad "make the fake codex"; return; }
    j27_cursor || { bad "make the fake Cursor agent"; return; }
    for which in claude codex cursor; do
        h="$(new_home)" key="${which}_path"
        old_home "$h"
        rm -f "$ROOT/codex-on-path/ran"
        j27_refused "$h" "claude is not on PATH, and [launch] claude_path is not set" "codex is not on PATH, and [launch] codex_path is not set" old || continue
        [[ ! -e "$h/.config/agent-director" ]] || bad "$which: the refusal made $h/.config/agent-director"
        grep -qF "$h/.agent-director/config.toml" "$ERR" || bad "$which: the advice does not name the old directory's config.toml"
        [[ "$(flat "$ERR")" != *"$h/.config/agent-director/config.toml"* ]] || bad "$which: the advice names the new directory's config.toml: $(flat "$ERR")"
        prog="$claude"
        [[ "$which" == codex ]] && prog="$codex"
        [[ "$which" == cursor ]] && prog="$ROOT/cursor-on-path/agent"
        printf '\n[launch]\n%s = "%s"\n' "$key" "$prog" >>"$h/.agent-director/config.toml"
        run_journal "$h" "${MOVE_ARGV[@]}"
        moved "$h" "$which: the re-run after the old config.toml names the program" || continue
        [[ "$(flat "$ERR")" != *"ErrMoveConflict"* ]] || bad "$which: the re-run refuses with ErrMoveConflict"
        grep -qxF "$key = \"$prog\"" "$h/.config/agent-director/config.toml" \
            || bad "$which: the moved config.toml does not hold the advised line: $(cat "$h/.config/agent-director/config.toml")"
        [[ "$(grep -c 'no supported agent (Claude Code, Codex or Cursor)' "$ERR")" == 0 ]] || bad "$which: the re-run still refuses for no agent"
        [[ ! -e "$ROOT/codex-on-path/ran" ]] || bad "$which: install.sh ran codex"
        [[ ! -e "$ROOT/cursor-on-path/ran" ]] || bad "$which: install.sh ran Cursor"
    done
}

# J27: "no supported agent (Claude Code, Codex or Cursor) was found; refusing to install." (exit 2)
# with a reason per agent, then the ways to put one in place: Claude Code with
# claude on PATH, or its absolute path as claude_path under [launch] in
# config.toml; Codex with codex on PATH, or its absolute path as codex_path
# there; Cursor with agent on PATH or cursor_path there. Each way is followed
# in a new home with no agent on PATH, and the re-run
# installs, naming the agent it found (the program for Claude Code, its path and
# "version not checked" for Codex, which is never run). The Requirements section
# the Codex advice points at (docs/install.md) is there.
test_J27_NeitherAgentFollowEachWay() {
    local h way cfg root claude="$ROOT/toolbox/claude" codex="$ROOT/codex-on-path/codex" none
    local TOOLBOX
    j27_toolbox || { bad "make the toolbox without agents"; return; }
    TOOLBOX="$ROOT/toolbox-no-agents"
    j27_codex "$ROOT/codex-on-path" || { bad "make the fake codex"; return; }
    mkdir -p "$ROOT/claude-on-path" && ln -sf "$claude" "$ROOT/claude-on-path/claude" || { bad "link the fake claude"; return; }
    grep -qx '## Requirements' "$REPO_ROOT/docs/install.md" || bad "docs/install.md has no \"## Requirements\" section for the Codex advice to point at"
    j27_cursor || { bad "make the fake Cursor agent"; return; }
    for way in claude-on-path claude-path codex-on-path codex-path cursor-on-path cursor-path; do
        h="$(new_home)" root="$h/.config/agent-director" cfg="$h/.config/agent-director/config.toml"
        rm -f "$ROOT/codex-on-path/ran"
        PATH_EXTRA=""
        j27_refused "$h" "claude is not on PATH, and [launch] claude_path is not set" "codex is not on PATH, and [launch] codex_path is not set" || continue
        mkdir -p "$root"
        case "$way" in
            claude-on-path) PATH_EXTRA="$ROOT/claude-on-path" ;;
            claude-path) printf '[launch]\nclaude_path = "%s"\n' "$claude" >"$cfg" ;;
            codex-on-path) PATH_EXTRA="$ROOT/codex-on-path" ;;
            codex-path) printf '[launch]\ncodex_path = "%s"\n' "$codex" >"$cfg" ;;
            cursor-on-path) PATH_EXTRA="$ROOT/cursor-on-path" ;;
            cursor-path) printf '[launch]\ncursor_path = "%s"\n' "$ROOT/cursor-on-path/agent" >"$cfg" ;;
        esac
        run_journal "$h" "${J7ARGV[@]}"
        expect_rc 0 "$way: the re-run" || continue
        expect_installed "$h" "$BIN" "$ADMIN"
        case "$way" in
            claude-*)
                grep -qxF "  claude  : 0.0.0 (fake claude, b.fji install-sh tests) (program: $claude)" "$OUT" \
                    || grep -qxF "  claude  : 0.0.0 (fake claude, b.fji install-sh tests) (program: $ROOT/claude-on-path/claude)" "$OUT" \
                    || bad "$way: no claude line naming the program: $(grep -F '  claude  :' "$OUT")"
                grep -qxF "  codex   : not installed (codex is not on PATH, and [launch] codex_path is not set)" "$OUT" \
                    || bad "$way: no \"codex : not installed\" line: $(grep -F '  codex   :' "$OUT")" ;;
            codex-*)
                grep -qxF "  codex   : $codex (version not checked: codex --version writes files in the Codex folder, so install.sh does not run it; check it yourself with: $codex --version)" "$OUT" \
                    || bad "$way: no codex line naming the path: $(grep -F '  codex   :' "$OUT")"
                grep -qxF "  claude  : not installed (claude is not on PATH, and [launch] claude_path is not set)" "$OUT" \
                    || bad "$way: no \"claude : not installed\" line: $(grep -F '  claude  :' "$OUT")"
                [[ ! -e "$ROOT/codex-on-path/ran" ]] || bad "$way: install.sh ran codex" ;;
            cursor-*)
                grep -qxF "  cursor  : $ROOT/cursor-on-path/agent (presence only; version and compatibility not checked; agent was not run)" "$OUT" || bad "$way: missing Cursor presence summary"
                [[ ! -e "$ROOT/cursor-on-path/ran" ]] || bad "$way: install.sh ran Cursor" ;;
        esac
        none="$(grep -c 'no supported agent (Claude Code, Codex or Cursor)' "$ERR")"
        [[ "$none" == 0 ]] || bad "$way: the re-run still refuses for no agent"
    done
    PATH_EXTRA=""
}

# J27: "[launch] claude_path = "<path>" names no executable file, and claude is
# not on PATH" (the reason for an agent whose launch path is set but names no
# executable file): correcting the path to the program, in config.toml, and
# re-running installs, with the program named in the claude line.
test_J27_LaunchPathNamesNothingCorrectItAndRerun() {
    local h cfg claude="$ROOT/toolbox/claude" which key
    local TOOLBOX
    j27_toolbox || { bad "make the toolbox without agents"; return; }
    TOOLBOX="$ROOT/toolbox-no-agents"
    j27_codex "$ROOT/codex-on-path" || { bad "make the fake codex"; return; }
    j27_cursor || { bad "make the fake Cursor agent"; return; }
    for which in claude codex cursor; do
        h="$(new_home)" cfg="$h/.config/agent-director/config.toml" key="${which}_path"
        mkdir -p "$h/.config/agent-director"
        printf '[launch]\n%s = "%s"\n' "$key" "$h/nope/$which" >"$cfg"
        if [[ "$which" == claude ]]; then
            j27_refused "$h" "[launch] claude_path = \"$h/nope/claude\" names no executable file, and claude is not on PATH" "codex is not on PATH, and [launch] codex_path is not set" || continue
            printf '[launch]\nclaude_path = "%s"\n' "$claude" >"$cfg"
        elif [[ "$which" == codex ]]; then
            j27_refused "$h" "claude is not on PATH, and [launch] claude_path is not set" "[launch] codex_path = \"$h/nope/codex\" names no executable file, and codex is not on PATH" || continue
            printf '[launch]\ncodex_path = "%s"\n' "$ROOT/codex-on-path/codex" >"$cfg"
        else
            j27_refused "$h" "claude is not on PATH, and [launch] claude_path is not set" "codex is not on PATH, and [launch] codex_path is not set" "" "[launch] cursor_path = \"$h/nope/cursor\" names no executable file, and agent is not on PATH" || continue
            printf '[launch]\ncursor_path = "%s"\n' "$ROOT/cursor-on-path/agent" >"$cfg"
        fi
        run_journal "$h" "${J7ARGV[@]}"
        expect_rc 0 "$which: the re-run after the path is corrected" || continue
        expect_installed "$h" "$BIN" "$ADMIN"
        grep -qF "(program: $claude)" "$OUT" || [[ "$which" != claude ]] || bad "$which: the claude line does not name $claude: $(grep -F '  claude  :' "$OUT")"
        [[ ! -e "$ROOT/cursor-on-path/ran" ]] || bad "$which: install.sh ran Cursor"
    done
}

# ---- J28: config.toml refused by the agent-rename migration (SR-11.2) ------------

# j28_keep_first <config>: do to <config> what ERR's "Keep one of these lines,
# named disable_ask_user, and delete the others" says: keep the first line
# ERR's "  line N  : " lines name, as disable_ask_user, and delete the rest.
j28_keep_first() {
    local -a nums script=()
    local n
    mapfile -t nums < <(sed -n 's/^  line \([0-9][0-9]*\)  : .*/\1/p' "$ERR")
    [[ ${#nums[@]} -ge 2 ]] || { bad "the refusal names fewer than two lines: $(flat "$ERR")"; return 1; }
    script=(-e "${nums[0]}s/disable_askuserquestion/disable_ask_user/I")
    for n in "${nums[@]:1}"; do script+=(-e "${n}d"); done
    sed -i "${script[@]}" "$1"
}

# J28: "config.toml sets the question-tool key more than once under [defaults];
# refusing to install." (exit 5, ErrConfigMalformed) with every line that sets it
# ("config : <file>", "line N : <text>"), then "This release renamed the key
# disable_askuserquestion to disable_ask_user and reads it once, under the new
# name. Keep one of these lines, named disable_ask_user, and delete the others.",
# the pointer into docs/operator-actions.md, and "Nothing was installed or
# changed. Re-run this install after the change." Per case <config>|<config
# after the advice>: the store is at the version before, the refusal changes
# nothing; the advice followed (the first line kept, renamed, the rest deleted)
# gives <config after>, and the re-run installs, migrates the store, and leaves
# config.toml as that (--no-hooks never merges it) with no copy of it.
test_J28_QuestionToolKeyTwiceKeepOneAndRerun() {
    local config want before cfg i text
    while IFS='|' read -r config want <&3; do
        j7_pre_rename_store || return
        cfg="$J7H/.config/agent-director/config.toml"
        printf '%b\n' "$config" >"$cfg"
        before="$(j14_snap "$J7H")"
        run_journal "$J7H" "${J7ARGV[@]}"
        expect_exit5 ErrConfigMalformed "config \"$config\"" || continue
        [[ "$(head -n 1 "$ERR")" == "install.sh: config.toml sets the question-tool key more than once under [defaults]; refusing to install." ]] \
            || bad "\"$config\": first stderr line \"$(head -n 1 "$ERR")\""
        expect_advice "config : $cfg"
        while IFS=: read -r i text; do
            expect_advice "line $i : $text"
        done < <(grep -n 'disable_ask' "$cfg")
        expect_advice "This release renamed the key disable_askuserquestion to disable_ask_user and reads it once, under the new name. Keep one of these lines, named disable_ask_user, and delete the others. See \"\`install.sh\` refuses config.toml or a template\" in docs/operator-actions.md. Nothing was installed or changed. Re-run this install after the change."
        [[ "$(j14_snap "$J7H")" == "$before" ]] || bad "\"$config\": the refusal changed $J7H: $(diff <(echo "$before") <(j14_snap "$J7H"))"
        [[ "$(db_version "$J7H")" == "$PRE_RENAME_SCHEMA" ]] || bad "\"$config\": the store is at v$(db_version "$J7H") after the refusal"
        j28_keep_first "$cfg" || continue
        [[ "$(<"$cfg")" == "$(printf '%b' "$want")" ]] || bad "\"$config\": after the advice config.toml is: $(paste -sd'|' "$cfg"); want $(printf '%b' "$want" | paste -sd'|')"
        run_journal "$J7H" "${J7ARGV[@]}"
        expect_rc 0 "\"$config\": re-run after keeping one line" || continue
        [[ "$(db_version "$J7H")" == "$SCHEMA" ]] || bad "\"$config\": store at v$(db_version "$J7H") after the re-run"
        [[ "$(<"$cfg")" == "$(printf '%b' "$want")" ]] || bad "\"$config\": config.toml after the install: $(paste -sd'|' "$cfg")"
        compgen -G "$cfg.pre-agent-rename.*" >/dev/null && bad "\"$config\": a copy of a config.toml the migration did not change: $(compgen -G "$cfg.pre-agent-rename.*")"
    done 3<<'EOF'
[defaults]\ndisable_askuserquestion = true\ndisable_askuserquestion = false|[defaults]\ndisable_ask_user = true
[defaults]\nrelay_mode = "off"\ndisable_askuserquestion = true\ndisable_ask_user = false|[defaults]\nrelay_mode = "off"\ndisable_ask_user = true
[defaults]\ndisable_ask_user = false\nrelay_mode = "off"\ndisable_askuserquestion = true|[defaults]\ndisable_ask_user = false\nrelay_mode = "off"
[defaults]\ndisable_ask_user = true\ndisable_ask_user = true|[defaults]\ndisable_ask_user = true
EOF
}

# J28: "config.toml sets defaults as a key and names disable_askuserquestion in
# it; refusing to install." (exit 5, ErrConfigMalformed), for a config.toml
# whose first line sets defaults as an inline table naming the old key, with
# "also sets defaults as a key ..." for a second such line. Its advice is
# "Remove this line, and set disable_ask_user on its own line under the file's
# [defaults] header instead, adding that header at the end of the file if the
# file has none, together with each other key this line sets. Add no header in
# this line's place". Per case <hooks>|<config>|<config after the advice>:
# with --no-hooks this refusal is the install's first; with hooks on, the merge's
# own (J16) comes first and its advice (the keys under [defaults], the old key
# still named) is followed, and the migration then renames the key on the way,
# the merge adding inject_help_hook. The re-run installs, with the key written
# once, as disable_ask_user, and the store migrated.
test_J28_InlineDefaultsNamingOldKeyMoveUnderHeader() {
    local hooks config want cfg before line first
    local -a argv
    local head="install.sh: config.toml sets defaults as a key and names disable_askuserquestion in it; refusing to install."
    local advice="This release renames disable_askuserquestion only on its own line under a [defaults] header, and rewrites no table set as a key (an inline table, say), so the file would be refused after the upgrade. Remove this line, and set disable_ask_user on its own line under the file's [defaults] header instead, adding that header at the end of the file if the file has none, together with each other key this line sets. Add no header in this line's place: the lines below it, up to the next header, would fall under that header too. See \"\`install.sh\` refuses config.toml or a template\" in docs/operator-actions.md. Nothing was installed or changed. Re-run this install after the change."
    while IFS='|' read -r hooks config want <&3; do
        j7_pre_rename_store || return
        cfg="$J7H/.config/agent-director/config.toml"
        argv=("${J7ARGV[@]}")
        [[ "$hooks" == off ]] || argv=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-symlink)
        printf '%b\n' "$config" >"$cfg"
        before="$(j14_snap "$J7H")"
        run_journal "$J7H" "${argv[@]}"
        expect_exit5 ErrConfigMalformed "hooks $hooks, config \"$config\"" || continue
        if [[ "$hooks" == off ]]; then
            grep -qxF "$head" "$ERR" || bad "hooks off, \"$config\": no \"$head\" line: $(flat "$ERR")"
            expect_advice "config : $cfg"
            while IFS=: read -r first line; do
                expect_advice "line $first : $line"
            done < <(grep -n 'disable_askuserquestion' "$cfg")
            expect_advice "$advice"
            if [[ "$config" == *'\nDefaults'* ]]; then
                grep -qxF "install.sh: config.toml also sets defaults as a key and names disable_askuserquestion in it; refusing to install." "$ERR" \
                    || bad "no \"also sets defaults as a key\" refusal for the second line: $(flat "$ERR")"
            fi
        else
            grep -qxF "install.sh: cannot merge inject_help_hook = true into config.toml's [defaults] table; refusing to install." "$ERR" \
                || bad "hooks on: no merge refusal first: $(flat "$ERR")"
            expect_advice "line 1 : $(head -n 1 "$cfg")"
            expect_advice "Remove this line, and set each key it sets under the file's [defaults] header instead, adding that header at the end of the file if the file has none."
        fi
        [[ "$(j14_snap "$J7H")" == "$before" ]] || bad "hooks $hooks, \"$config\": the refusal changed $J7H: $(diff <(echo "$before") <(j14_snap "$J7H"))"
        printf '%b\n' "$want" >"$cfg"
        run_journal "$J7H" "${argv[@]}"
        expect_rc 0 "hooks $hooks, \"$config\": re-run after the advice" || continue
        [[ "$(db_version "$J7H")" == "$SCHEMA" ]] || bad "hooks $hooks: store at v$(db_version "$J7H") after the re-run"
        grep -qxF 'disable_ask_user = true' "$cfg" || bad "hooks $hooks: config.toml has no disable_ask_user = true: $(paste -sd'|' "$cfg")"
        [[ "$(grep -ci 'disable_askuserquestion' "$cfg")" == 0 ]] || bad "hooks $hooks: config.toml still names the old key: $(paste -sd'|' "$cfg")"
        if [[ "$hooks" == off ]]; then
            [[ "$(<"$cfg")" == "$(printf '%b' "$want")" ]] || bad "hooks off: config.toml after the install: $(paste -sd'|' "$cfg")"
        else
            grep -qxF 'inject_help_hook = true' "$cfg" || bad "hooks on: the merge did not set inject_help_hook: $(paste -sd'|' "$cfg")"
            grep -qxF 'relay_mode = "off"' "$cfg" || bad "hooks on: the key set beside the old one is gone: $(paste -sd'|' "$cfg")"
        fi
    done 3<<'EOF'
off|defaults = { disable_askuserquestion = true, relay_mode = "off" }\n[relay]\npoll_base_ms = 100|[relay]\npoll_base_ms = 100\n[defaults]\ndisable_ask_user = true\nrelay_mode = "off"
off|defaults = { disable_askuserquestion = true }\nDefaults = { relay_mode = "off", disable_askuserquestion = false }|[defaults]\ndisable_ask_user = true\nrelay_mode = "off"
on|defaults = { disable_askuserquestion = true, relay_mode = "off" }\n[relay]\npoll_base_ms = 100|[relay]\npoll_base_ms = 100\n[defaults]\ndisable_askuserquestion = true\nrelay_mode = "off"
EOF
}

# ---- J29: a template the agent-rename migration refuses (SR-11.2) ---------------

# J29: each refusal of a template before its first [table] header (exit 5,
# ErrTemplateMalformed): "template <file> holds a line the migration cannot
# read" (a quoted name, a value that goes on to the next line), "sets claude_args
# more than once" and "sets both claude_args and agent_args", each with
# "template: <file>", its "line N : <text>" lines, its own advice word for word,
# the pointer into docs/operator-actions.md and "Nothing was installed or
# changed. Re-run this install after the change." Per case <template>|<headline
# tail>|<advice>|<template after the advice>: the refusal changes nothing and
# leaves the store at its version; the advice followed and the install re-run,
# the template is migrated (claude_args is agent_args, agent = "claude" added)
# with a copy of the bytes it had, and the store at the new version.
test_J29_TemplateRefusedFollowAdviceAndRerun() {
    local template tail advice want file before
    while IFS='|' read -r template tail advice want <&3; do
        j7_pre_rename_store || return
        file="$J7H/.config/agent-director/templates/t.toml"
        mkdir -p "${file%/*}" && printf '%b\n' "$template" >"$file" || { bad "write the template"; continue; }
        before="$(j14_snap "$J7H")"
        run_journal "$J7H" "${J7ARGV[@]}"
        expect_exit5 ErrTemplateMalformed "template \"$template\"" || continue
        [[ "$(head -n 1 "$ERR")" == "install.sh: template $file $tail; refusing to install." ]] \
            || bad "\"$template\": first stderr line \"$(head -n 1 "$ERR")\"; want \"install.sh: template $file $tail; refusing to install.\""
        grep -qxF "  template: $file" "$ERR" || bad "\"$template\": no \"  template: $file\" line: $(flat "$ERR")"
        expect_advice "$advice See \"\`install.sh\` refuses config.toml or a template\" in docs/operator-actions.md. Nothing was installed or changed. Re-run this install after the change."
        [[ "$(j14_snap "$J7H")" == "$before" ]] || bad "\"$template\": the refusal changed $J7H: $(diff <(echo "$before") <(j14_snap "$J7H"))"
        [[ "$(db_version "$J7H")" == "$PRE_RENAME_SCHEMA" ]] || bad "\"$template\": the store is at v$(db_version "$J7H") after the refusal"
        printf '%b\n' "$want" >"$file"
        run_journal "$J7H" "${J7ARGV[@]}"
        expect_rc 0 "\"$template\": re-run after the advice" || continue
        [[ "$(db_version "$J7H")" == "$SCHEMA" ]] || bad "\"$template\": store at v$(db_version "$J7H") after the re-run"
        [[ "$(<"$file")" == "$(printf '%b' "$want" | sed 's/^claude_args/agent_args/')"$'\n''agent = "claude"' ]] \
            || bad "\"$template\": the migrated template is: $(paste -sd'|' "$file")"
        [[ "$(cat "$file".pre-agent-rename.*)" == "$(printf '%b' "$want")" ]] \
            || bad "\"$template\": the copy of the template is not the bytes it had: $(cat "$file".pre-agent-rename.* 2>&1 | paste -sd'|')"
    done 3<<'EOF'
"claude_args" = ["--a"]|holds a line the migration cannot read|line 1 : "claude_args" = ["--a"] The migration reads the lines of a template before its first [table] header as blank lines, # comments and name = value lines (a bare name, a value that ends on the line), and this line is none of those (a quoted or dotted name, or a value that goes on to the next line, say). Rewrite it as one bare name = value line, then re-run.|claude_args = ["--a"]
claude_args = [\n  "--a",\n]|holds a line the migration cannot read|line 1 : claude_args = [ The migration reads the lines of a template before its first [table] header as blank lines, # comments and name = value lines (a bare name, a value that ends on the line), and this line is none of those (a quoted or dotted name, or a value that goes on to the next line, say). Rewrite it as one bare name = value line, then re-run.|claude_args = ["--a"]
claude_args = ["--a"]\nclaude_args = ["--b"]|sets claude_args more than once|line 1 : claude_args = ["--a"] line 2 : claude_args = ["--b"] This release renamed claude_args to agent_args and reads it once. Keep one of these lines, named agent_args, and delete the others.|agent_args = ["--a"]
claude_args = ["--a"]\nagent_args = ["--b"]|sets both claude_args and agent_args|line 1 : claude_args = ["--a"] line 2 : agent_args = ["--b"] This release renamed claude_args to agent_args and reads one of them. Keep one line, named agent_args, and delete the other.|agent_args = ["--b"]
EOF
}

# J29: "cannot read <file>, which the agent-rename migration reads; refusing to
# install." for a template with no read permission (exit 5, ErrTemplateMalformed),
# then "Make it readable by you, then re-run this install." Made readable (chmod
# u+r) and re-run, the install migrates it.
test_J29_TemplateUnreadableMakeReadableAndRerun() {
    local file before
    j7_pre_rename_store || return
    file="$J7H/.config/agent-director/templates/t.toml"
    mkdir -p "${file%/*}" && printf 'claude_args = ["--a"]\n' >"$file" && chmod 000 "$file" || { bad "write the template"; return; }
    if [[ -r "$file" ]]; then
        bad "a mode-000 template is readable here (running as root?); the case cannot run"
        return
    fi
    before="$(j14_snap "$J7H" 2>/dev/null)"
    run_journal "$J7H" "${J7ARGV[@]}"
    expect_exit5 ErrTemplateMalformed "an unreadable template" || return
    [[ "$(head -n 1 "$ERR")" == "install.sh: cannot read $file, which the agent-rename migration reads; refusing to install." ]] \
        || bad "first stderr line \"$(head -n 1 "$ERR")\""
    expect_advice "Make it readable by you, then re-run this install. Nothing was installed or changed. Re-run this install after the change."
    [[ "$(j14_snap "$J7H" 2>/dev/null)" == "$before" ]] || bad "the refusal changed $J7H: $(diff <(echo "$before") <(j14_snap "$J7H" 2>/dev/null))"
    chmod u+r "$file"
    run_journal "$J7H" "${J7ARGV[@]}"
    expect_rc 0 "re-run after the template is made readable" || return
    [[ "$(db_version "$J7H")" == "$SCHEMA" ]] || bad "store at v$(db_version "$J7H") after the re-run"
    grep -qxF 'agent_args = ["--a"]' "$file" || bad "the template is not migrated: $(paste -sd'|' "$file")"
}

# ---- J30: a config.toml or template the migration must change, behind a link it cannot write through

# J30: "cannot migrate <file> through its symlink; refusing to install." (exit 5:
# ErrConfigMalformed for config.toml, ErrTemplateMalformed for a template) for a
# link to a file in a directory that cannot be written in, with "link : <file>",
# "target : <file it resolves to>", the reason, and the advice: "Fix the link so
# it reaches a file in a directory you can write in. Or make the rename yourself
# where the file comes from ...". The refusal never offers --no-hooks as the way
# out (the migration runs with it too) and changes nothing. j30_case <kind> <way>
# runs it for a config.toml or a template and follows one way: fix-link makes the
# link reach a file in a writable directory (the install migrates that file,
# keeping the link, the old target untouched); rename-yourself makes the rename
# in the target itself (the install then changes nothing in it and finishes). The
# store is migrated after either.
j30_case() {
    local kind="$1" way="$2" root file target dotfiles err before sum
    j7_pre_rename_store || return 1
    root="$J7H/.config/agent-director" dotfiles="$J7H/dotfiles"
    mkdir -p "$dotfiles" "$root/templates" || { bad "make the directories"; return 1; }
    if [[ "$kind" == config ]]; then
        file="$root/config.toml" target="$dotfiles/config.toml" err=ErrConfigMalformed
        printf '[defaults]\ndisable_askuserquestion = true\n' >"$target"
    else
        file="$root/templates/t.toml" target="$dotfiles/t.toml" err=ErrTemplateMalformed
        printf 'claude_args = ["--a"]\n' >"$target"
    fi
    ln -sf "$target" "$file" && chmod 0555 "$dotfiles" || { bad "$kind: link the file"; return 1; }
    before="$(j14_snap "$J7H")"
    run_journal "$J7H" "${J7ARGV[@]}"
    expect_exit5 "$err" "$kind, $way: a link into $dotfiles" || return 1
    [[ "$(head -n 1 "$ERR")" == "install.sh: cannot migrate $file through its symlink; refusing to install." ]] \
        || bad "$kind: first stderr line \"$(head -n 1 "$ERR")\""
    grep -qxF "  link    : $file" "$ERR" || bad "$kind: no link line: $(flat "$ERR")"
    grep -qxF "  target  : $target" "$ERR" || bad "$kind: no target line: $(flat "$ERR")"
    expect_advice "The target's directory, $dotfiles, cannot be written in (a read-only file system, say, such as home-manager's /nix/store). The agent-rename migration rewrites this file (config.toml's disable_askuserquestion key, a template's claude_args and agent), with or without --no-hooks, writing into the file a symlink resolves to and keeping the link. Fix the link so it reaches a file in a directory you can write in. Or make the rename yourself where the file comes from (your dotfiles or home-manager configuration, say): in config.toml, disable_askuserquestion becomes disable_ask_user; in a template, claude_args becomes agent_args and a line agent = \"claude\" goes among the lines before its first [table] header when it has no agent. See \"\`install.sh\` refuses config.toml or a template\" in docs/operator-actions.md. Nothing was installed or changed. Re-run this install after the change."
    ! grep -qF "re-run this install with --no-hooks" "$ERR" || bad "$kind: the refusal offers --no-hooks as the way out: $(flat "$ERR")"
    [[ "$(j14_snap "$J7H")" == "$before" ]] || bad "$kind: the refusal changed $J7H: $(diff <(echo "$before") <(j14_snap "$J7H"))"
    case "$way" in
        fix-link)
            sum="$(sha256sum "$target" | cut -d' ' -f1)"
            mkdir -p "$J7H/writable" && cp "$target" "$J7H/writable/" && ln -sf "$J7H/writable/${target##*/}" "$file" \
                || { bad "$kind: point the link at a writable directory"; return 1; }
            run_journal "$J7H" "${J7ARGV[@]}"
            expect_rc 0 "$kind: re-run after the link reaches a writable directory" || return 1
            [[ "$(sha256sum "$target" | cut -d' ' -f1)" == "$sum" ]] || bad "$kind: the old target changed"
            target="$J7H/writable/${target##*/}" ;;
        rename-yourself)
            chmod u+w "$dotfiles"
            if [[ "$kind" == config ]]; then
                sed -i 's/disable_askuserquestion/disable_ask_user/' "$target"
            else
                sed -i 's/^claude_args/agent_args/' "$target" && printf 'agent = "claude"\n' >>"$target"
            fi
            chmod 0555 "$dotfiles"
            sum="$(sha256sum "$target" | cut -d' ' -f1)"
            run_journal "$J7H" "${J7ARGV[@]}"
            expect_rc 0 "$kind: re-run after the rename is made in the target" || return 1
            [[ "$(sha256sum "$target" | cut -d' ' -f1)" == "$sum" ]] || bad "$kind: the install changed the target made by hand" ;;
    esac
    [[ -L "$file" ]] || bad "$kind, $way: $file is no longer a link"
    [[ "$(db_version "$J7H")" == "$SCHEMA" ]] || bad "$kind, $way: store at v$(db_version "$J7H") after the re-run"
    if [[ "$kind" == config ]]; then
        grep -qxF 'disable_ask_user = true' "$target" || bad "$kind, $way: $target: $(paste -sd'|' "$target")"
    else
        grep -qxF 'agent_args = ["--a"]' "$target" && grep -qxF 'agent = "claude"' "$target" || bad "$kind, $way: $target: $(paste -sd'|' "$target")"
    fi
    chmod -R u+rwX "$J7H"
}

test_J30_MigrationLinkUnwritableFixTheLink() {
    local kind
    for kind in config template; do j30_case "$kind" fix-link; done
}

# J30, the advice's second way: the rename is made in the target, and the install
# writes nothing for a file that needs no change, so a link into an unwritable
# directory does not stop it.
test_J30_MigrationLinkUnwritableRenameYourself() {
    local kind
    for kind in config template; do j30_case "$kind" rename-yourself; done
}

# ---- J31: a migration write that fails after the binary swap (SR-11.2) ----------

# J31: "the agent-rename migration could not write <file>; stopping before the
# store is opened." (exit 1, no err_name line) when the move of a template's
# new bytes over it fails (a full disk), with "file : <file>", "error : <the
# error>", "<file> is as it was, and every copy this install made is kept.", and
# the two ways on: "fix the cause, then run this release's install.sh again. It
# completes the migration: it changes nothing in a file already migrated and
# makes no new backup of one, and then it migrates the store." or the way back
# to the previous release (docs/operator-actions.md, not followed here: it is a
# manual procedure). The first way is followed: config.toml and the first
# template were migrated before the failure and keep their one copy; the file
# that failed is as it was, with the copy made of it, and no .new left; the
# store was not opened (still before the rename hop). The re-run, the cause gone,
# migrates the rest, adds no copy of the files already migrated, and migrates
# the store.
test_J31_MigrationWriteFailsFixCauseAndRerun() {
    local root cfg t1 t2 cfg_baks t1_baks
    j7_pre_rename_store || return
    root="$J7H/.config/agent-director" cfg="$root/config.toml" t1="$root/templates/t1.toml" t2="$root/templates/t2.toml"
    mkdir -p "$root/templates" "$ROOT/mv-fails" || { bad "make the directories"; return; }
    cat >"$ROOT/mv-fails/mv" <<EOF
#!/bin/bash
for a in "\$@"; do
    if [[ "\$a" == *templates/t2.toml.new ]]; then
        echo "mv: cannot move '\$a' to '\${!#}': No space left on device" >&2
        exit 1
    fi
done
exec "$(type -P mv)" "\$@"
EOF
    chmod 0755 "$ROOT/mv-fails/mv" || { bad "make the mv stand-in"; return; }
    printf '[defaults]\ndisable_askuserquestion = true\n' >"$cfg"
    printf 'claude_args = ["--a"]\n' >"$t1"
    printf 'claude_args = ["--b"]\n' >"$t2"
    PATH_EXTRA="$ROOT/mv-fails"
    run_journal "$J7H" "${J7ARGV[@]}"
    PATH_EXTRA=""
    expect_rc 1 "the move of $t2's new bytes fails" || return
    grep -qxF "install.sh: the agent-rename migration could not write $t2; stopping before the store is opened." "$ERR" \
        || bad "no \"could not write\" headline: $(flat "$ERR")"
    ! grep -q '^install\.sh: err_name=' "$ERR" || bad "exit 1 carries a cause line: $(grep '^install\.sh: err_name=' "$ERR")"
    grep -qxF "  file    : $t2" "$ERR" || bad "no file line: $(flat "$ERR")"
    grep -qxF "  error   : mv: cannot move '$t2.new' to '$t2': No space left on device" "$ERR" || bad "no error line: $(flat "$ERR")"
    expect_advice "$t2 is as it was, and every copy this install made is kept. The new binaries are already installed, and the store is not opened. Either: - fix the cause, then run this release's install.sh again. It completes the migration: it changes nothing in a file already migrated and makes no new backup of one, and then it migrates the store. Or - take the way back to the previous release: see \"Going back to the previous release\" and \"A migration write failed after the binary swap\" in docs/operator-actions.md."
    expect_installed "$J7H" "$BIN" "$ADMIN"
    [[ "$(db_version "$J7H")" == "$PRE_RENAME_SCHEMA" ]] || bad "the store was opened: v$(db_version "$J7H")"
    [[ "$(<"$t2")" == 'claude_args = ["--b"]' ]] || bad "$t2 is not as it was: $(paste -sd'|' "$t2")"
    [[ ! -e "$t2.new" ]] || bad "$t2.new is left"
    [[ "$(cat "$t2".pre-agent-rename.* 2>&1)" == 'claude_args = ["--b"]' ]] || bad "no copy of $t2 as it was: $(cat "$t2".pre-agent-rename.* 2>&1)"
    grep -qxF 'disable_ask_user = true' "$cfg" || bad "config.toml was not migrated before the failure: $(paste -sd'|' "$cfg")"
    grep -qxF 'agent_args = ["--a"]' "$t1" || bad "$t1 was not migrated before the failure: $(paste -sd'|' "$t1")"
    cfg_baks="$(compgen -G "$cfg.pre-agent-rename.*" | sort)" t1_baks="$(compgen -G "$t1.pre-agent-rename.*" | sort)"
    [[ "$(wc -l <<<"$cfg_baks")" == 1 && "$(wc -l <<<"$t1_baks")" == 1 ]] || bad "copies: config $cfg_baks; t1 $t1_baks"
    run_journal "$J7H" "${J7ARGV[@]}"
    expect_rc 0 "re-run with the cause gone" || return
    [[ "$(db_version "$J7H")" == "$SCHEMA" ]] || bad "store at v$(db_version "$J7H") after the re-run"
    grep -qxF 'agent_args = ["--b"]' "$t2" || bad "$t2 is not migrated by the re-run: $(paste -sd'|' "$t2")"
    [[ "$(compgen -G "$cfg.pre-agent-rename.*" | sort)" == "$cfg_baks" ]] || bad "the re-run made a new copy of config.toml: $(compgen -G "$cfg.pre-agent-rename.*")"
    [[ "$(compgen -G "$t1.pre-agent-rename.*" | sort)" == "$t1_baks" ]] || bad "the re-run made a new copy of $t1: $(compgen -G "$t1.pre-agent-rename.*")"
}

# ---- J32: HOME unset, empty or relative ---------------------------------------

# J32: "install.sh: HOME is unset, empty or not an absolute path (HOME='<value>').
# Run install.sh with HOME set to the user's home directory, for example
# HOME=/home/alice." (exit 2, first thing, nothing created: not under the
# cwd, not at /.config). The advice is followed as written: HOME is set to an
# absolute directory (the example's /home/alice is the user's home; here the
# case's own) and the same command is run again; it succeeds and installs. Run
# with env -i, so HOME is truly unset, for each of unset, empty and relative.
test_J32_HomeNotAbsoluteSetItAndRerun() {
    local h cwd how env_home shown before_root
    h="$(new_home)"
    for how in unset empty relative; do
        cwd="$ROOT/j32-cwd-$how"
        mkdir -p "$cwd" "$ROOT/tmp" || { bad "make $cwd"; return; }
        before_root="$(ls -ld /.config 2>&1)"
        case "$how" in
            unset) env_home=() shown="" ;;
            empty) env_home=(HOME=) shown="" ;;
            relative) env_home=(HOME=relative/home) shown="relative/home" ;;
        esac
        RUN_N=$((RUN_N + 1))
        OUT="$ROOT/runs/$RUN_N.out" ERR="$ROOT/runs/$RUN_N.err"
        (cd "$cwd" && env -i PATH="$TOOLBOX" TMPDIR="$ROOT/tmp" "${env_home[@]}" "${J7ARGV[@]}") >"$OUT" 2>"$ERR"
        RC=$?
        expect_rc 2 "HOME $how" || return
        [[ "$(<"$ERR")" == "install.sh: HOME is unset, empty or not an absolute path (HOME='$shown'). Run install.sh with HOME set to the user's home directory, for example HOME=/home/alice." ]] \
            || bad "HOME $how: stderr is \"$(flat "$ERR")\""
        [[ ! -s "$OUT" ]] || bad "HOME $how: stdout is not empty: $(cat "$OUT")"
        [[ -z "$(ls -A "$cwd")" ]] || bad "HOME $how: the refusal created $(ls -A "$cwd" | paste -sd' ') in the cwd"
        [[ "$(ls -ld /.config 2>&1)" == "$before_root" ]] || bad "HOME $how: /.config was touched"
        [[ -z "$(ls -A "$h")" ]] || bad "HOME $how: the refusal created $(ls -A "$h" | paste -sd' ') in $h"
    done
    # The advice, followed: the same command with HOME set to the user's home.
    run_journal "$h" "${J7ARGV[@]}"
    expect_rc 0 "the same install with HOME set" || return
    expect_installed "$h" "$BIN" "$ADMIN"
    run_journal "$h" "${J7ARGV[@]}"
    expect_rc 0 "the install run again" || return
    expect_installed "$h" "$BIN" "$ADMIN"
}

# ---- G8: ErrOldLayout -------------------------------------------------------

# G8: store: "this host still has the old agent-director directory and no store
# in ~/.config/agent-director; run this release's install.sh to move it". A
# built binary's verb (list) under a home with only the old directory exits 1
# with that envelope and makes nothing; install.sh is run as advised (this
# release's, with its binaries), and the same verb then succeeds and lists the
# old store's rows.
test_G8_OldLayoutRunInstallShThenVerbSucceeds() {
    local h before rows
    old_release_or_skip || return
    h="$(new_home)"
    old_home "$h" store
    old_row "$h" id-ended ended
    old_row "$h" id-gone missing
    before="$(j14_snap "$h")"
    run "$h" "$BIN" list
    expect_rc 1 "list under the old layout" || return
    [[ -z "$(cat "$OUT")" ]] || bad "stdout is not empty: $(cat "$OUT")"
    [[ "$(jq -r .err_name "$ERR")" == ErrOldLayout ]] || bad "err_name is \"$(jq -r .err_name "$ERR")\"; want ErrOldLayout: $(cat "$ERR")"
    [[ "$(jq -r .err_description "$ERR")" == "store: this host still has the old agent-director directory and no store in ~/.config/agent-director; run this release's install.sh to move it" ]] \
        || bad "err_description is \"$(jq -r .err_description "$ERR")\""
    [[ "$(j14_snap "$h")" == "$before" ]] || bad "the refusal changed the home: $(diff <(printf '%s\n' "$before") <(j14_snap "$h") | head -n 6)"
    run_journal "$h" "${MOVE_ARGV[@]}"
    moved "$h" "install.sh as advised" || return
    run "$h" "$BIN" list
    expect_rc 0 "list after install.sh" || return
    rows="$(jq -r '.spawns[] | "\(.instance_id) \(.state)"' "$OUT" | sort | paste -sd'|')"
    [[ "$rows" == "id-ended ended|id-gone missing" ]] || bad "rows after the move: \"$rows\"; want id-ended ended|id-gone missing"
}

# ---- J33: the schedule warning (b.wur) -----------------------------------------

# J33: an install that sets no schedule up ends with a warning on stderr: "These
# crontab lines (crontab -e, as that user) run this install's binary:" and the
# two lines, then "Copy the rendered cron lines above" and the supported unit
# recovery verb, followed by the command that installs them: `cd <the
# directory the install ran in> && bash <this script> <its arguments...>
# --schedule`, every word shell-quoted (here a script path and a directory with a
# space, and relative --binary and --admin-binary paths that only resolve in that
# directory). Followed as written, from another directory, the command is run
# again: it succeeds, and the crontab holds the two lines the warning printed,
# word for word, and nothing else of ours; the install it repeats is the same one
# (the same binaries and flags), and the warning is gone. Run from that other
# directory without the cd, the same words fail (the relative paths do not
# resolve), which is what the cd is for.
test_J33_ScheduleWarningFollowTheRerunCommand() {
    local h sh cmd want a l1 l2 canon crontab_file text n d elsewhere
    sh="$ROOT/loose spaced/skills/install-agent-director/install.sh"
    install_copy "$sh"
    h="$(new_home)"
    canon="$h/.config/agent-director/bin/agent-director"
    crontab_file="$ROOT/j33-crontab.txt"
    rm -f "$crontab_file"
    cat >"$ROOT/j33-crontab" <<EOF
#!/bin/bash
f="$crontab_file"
case "\$1" in
-l) [[ -f "\$f" ]] || { echo "no crontab for tester" >&2; exit 1; }; cat "\$f" ;;
-) cat >"\$f" ;;
-r) rm -f "\$f" ;;
*) exit 2 ;;
esac
EOF
    chmod 0755 "$ROOT/j33-crontab" || { bad "make the crontab stand-in"; return; }
    CRONTAB_STAND_IN="$ROOT/j33-crontab"
    # The install runs in $d, with the binaries beside it, named relative to it.
    d="$ROOT/j33 cwd"
    elsewhere="$ROOT/j33-elsewhere"
    mkdir -p "$d" "$elsewhere" || { bad "make the working directories"; return; }
    cp "$BIN" "$d/ad-main" && cp "$ADMIN" "$d/ad-admin" || { bad "copy the binaries into $d"; return; }
    local -a argv=(--binary ./ad-main --admin-binary ./ad-admin --no-hooks --no-symlink)
    run_in "$h" "$d" bash "$sh" "${argv[@]}"
    expect_rc 0 "a plain install with nothing scheduled" || return
    grep -qxF "install.sh: WARNING: could not find active --schedule entries for both agent-director's sweep and expire jobs." "$ERR" \
        || bad "no schedule warning: $(flat "$ERR")"
    # The lines, as printed: the tmux directory in PATH, the installed binary,
    # the marker; no HOME (it is the passwd home here).
    l1="$(line_after "These crontab lines (crontab -e, as that user) run this install's binary:")"
    l2="$(grep -m1 -F -A2 -- "These crontab lines (crontab -e, as that user) run this install's binary:" "$ERR" | tail -n1)"
    l2="${l2#"${l2%%[![:space:]]*}"}"
    [[ "$l1" == "*/2 * * * * PATH="*":/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin $canon sweep >/dev/null # agent-director-schedule" ]] \
        || bad "the sweep line is \"$l1\""
    [[ "$l2" == "17 3 * * * PATH="*":/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin $canon expire >/dev/null # agent-director-schedule" ]] \
        || bad "the expire line is \"$l2\""
    [[ "$l1" != *" HOME="* ]] || bad "the lines carry HOME, which is the passwd entry's: $l1"
    # The command, word for word: cd to where the install ran, the script, every
    # argument as given and shell-quoted, --schedule last. No "run it from" note.
    want="cd $(printf '%q' "$d") && bash $(printf '%q' "$sh")"
    for a in "${argv[@]}"; do want="$want $(printf '%q' "$a")"; done
    want="$want --schedule"
    cmd="$(line_after "agents run as:")"
    [[ "$cmd" == "$want" ]] || bad "the advised command is \"$cmd\"; want \"$want\""
    expect_advice "(--schedule uses cron when crontab works here and a cron daemon runs, else systemd user timers, else it installs nothing.)"
    ! grep -qF "run it from" "$ERR" || bad "the warning still carries a run-it-from note: $(flat "$ERR")"
    [[ ! -e "$crontab_file" ]] || bad "the plain install wrote the crontab"
    # Without the cd the same words, run from another directory, do not resolve
    # the relative paths: the install is refused and no schedule is added.
    run_in "$h" "$elsewhere" bash "$sh" "${argv[@]}" --schedule
    [[ "$RC" -ne 0 ]] || bad "the install ran from $elsewhere without the cd, where ./ad-main does not exist"
    [[ ! -e "$crontab_file" ]] || bad "the install without the cd wrote the crontab"
    # Follow it, literally, from another directory.
    run_advised "$h" "$elsewhere" "$cmd"
    expect_rc 0 "the advised command: $cmd" || return
    expect_installed "$h" "$BIN" "$ADMIN"
    ! grep -q 'WARNING' "$ERR" || bad "the advised install still warns: $(flat "$ERR")"
    grep -qF "  schedule: cron: sweep every 2 minutes and expire daily at 03:17 added to this user's crontab, each line tagged # agent-director-schedule." "$OUT" \
        || bad "stdout does not say the schedule was added: $(flat "$OUT")"
    [[ -f "$crontab_file" ]] || { bad "the advised command wrote no crontab"; return; }
    text="$(<"$crontab_file")"
    grep -qxF "$l1" "$crontab_file" || bad "the crontab lacks the sweep line the warning printed: $text"
    grep -qxF "$l2" "$crontab_file" || bad "the crontab lacks the expire line the warning printed: $text"
    n="$(grep -c 'agent-director-schedule' "$crontab_file")"
    [[ "$n" == 3 ]] || bad "$n lines carry the marker (the two jobs and the header comment); want 3: $text"
    # And once more: the same command changes nothing.
    cp "$crontab_file" "$ROOT/j33-crontab.before"
    run_advised "$h" "$elsewhere" "$cmd"
    expect_rc 0 "the advised command again" || return
    cmp -s "$crontab_file" "$ROOT/j33-crontab.before" || bad "the repeat changed the crontab: $(diff "$ROOT/j33-crontab.before" "$crontab_file")"
    grep -qF "nothing changed" "$OUT" || bad "the repeat does not say nothing changed: $(flat "$OUT")"
}

# J34: "To fix: establish the maintenance window (stop old mutators and
# prevent new old-binary invocations through committed verification), then
# pass --maintenance-window (install.sh: --journal-maintenance-window)", then
# the relayed old_or_unverified_mutators action "stop each listed agent_director_mutator (…);
# keep the maintenance window, then re-run this release's installer with a new
# --journal-backup, …, then run migrate-journal with a new --backup-dir until
# it exits 0 with authority "sqlite"". A preexisting sentinel never authorizes
# the probe: without journal flags pre-flight's --check-only refuses, changing
# nothing.
test_J34_JournalMaintenanceStopAndRestartVerification() {
    local h db prior before extra backup writer input_fd output_fd answer
    h="$(new_home)" db="$h/.config/agent-director/state.db"
    extra="$h/custom-input" backup="$h/journal-backup"
    mkdir -p "${db%/*}" "$extra" || { bad "make private roots"; return; }
    chmod 700 "${db%/*}" "$extra"
    "$SQLITE" -batch -init /dev/null "$db" <"$HERE/testdata/v0.11.1-store.sql" >/dev/null || { bad "load released fixture"; return; }
    chmod 600 "$db"
    prior="$("$SQLITE" -batch -init /dev/null "$db" 'PRAGMA user_version')"
    before="$(sha256sum "$db")"
    printf '{"from":%s,"to":%s}' "$prior" "$SCHEMA" >"$(sentinel "$h")"
    for answer in first repeat; do
        run "$h" "${J7ARGV[@]}"
        expect_exit5 ErrJournalMigrationRefused "$answer without maintained boundary" || return
        expect_advice "install.sh: pre-flight refused the journal flags (agent-director-admin migrate-journal --check-only) Nothing was installed or changed."
        expect_advice "To fix: establish the maintenance window (stop old mutators and prevent new old-binary invocations through committed verification), then pass --maintenance-window (install.sh: --journal-maintenance-window)"
        expect_advice "Then re-run this release's installer, with a new --journal-backup directory."
        grep -F '"reason":"maintenance_boundary_required"' "$ERR" >/dev/null || bad "no relayed maintenance_boundary_required refusal: $(flat "$ERR")"
        [[ "$(sha256sum "$db")" == "$before" ]] || bad "the sentinel let the early probe migrate"
        [[ -e "$(sentinel "$h")" ]] || bad "the pre-flight refusal consumed the sentinel"
        [[ ! -e "$backup" ]] || bad "the pre-flight refusal made the backup directory"
    done
    # A real still-running incompatible executable, even without an open DB FD.
    cp /bin/cat "$ROOT/agent-director-inflight" || { bad "copy mutator fixture"; return; }
    coproc JOURNAL_WRITER { exec "$ROOT/agent-director-inflight"; }
    writer=$JOURNAL_WRITER_PID input_fd=${JOURNAL_WRITER[1]} output_fd=${JOURNAL_WRITER[0]}
    printf 'ready\n' >&"$input_fd"
    read -r -t 5 answer <&"$output_fd" || bad "mutator did not start"
    [[ "$answer" == ready ]] || bad "mutator readiness"
    for answer in first repeat; do
        run "$h" "${J7ARGV[@]}" --journal-maintenance-window --journal-roots-complete --journal-backup "$backup" --journal-legacy-root "$extra"
        expect_exit5 ErrJournalMigrationRefused "$answer with incompatible process" || true
        expect_advice "install.sh: pre-flight holder check refused (agent-director-admin migrate-journal --check-only --store-path) Nothing was installed or changed."
        expect_advice "Then re-run this release's installer, with a new --journal-backup directory."
        ! grep -qF 'install.sh: pre-flight OK' "$OUT" || bad "incompatible process passed pre-flight"
        [[ ! -e "$h/.config/agent-director/bin/agent-director" && ! -e "$h/.config/agent-director/admin/agent-director-admin" ]] || bad "refusal retained binaries absent before the run"
        [[ "$(cat "$(sentinel "$h")")" == "{\"from\":$prior,\"to\":$SCHEMA}" ]] || bad "refusal did not restore the original sentinel"
        grep -F 'old_or_unverified_mutators' "$ERR" >/dev/null || bad "refused before process inventory: $(flat "$ERR")"
        expect_refusal_action "stop each listed agent_director_mutator (an agent-director program or a process holding the store or a file under a legacy root); each may run again once the cutover is verified; keep the maintenance window, then re-run this release's installer with a new --journal-backup, which finishes any pending schema step, then run migrate-journal with a new --backup-dir until it exits 0 with authority \"sqlite\""
        expect_advice '"cutover":"not_committed","steps_committed":false'
        kill -0 "$writer" || bad "verification killed the writer"
        [[ "$(sha256sum "$db")" == "$before" ]] || bad "live mutator did not prevent cutover"
        [[ ! -e "$backup/COMPLETE" ]] || bad "live mutator allowed completed backup"
    done
    # Follow the instruction literally: stop the listed process and await its
    # exit, re-run the installer with a new --journal-backup, then run
    # migrate-journal with a new --backup-dir.
    exec {input_fd}>&-
    wait "$writer" || bad "writer did not exit cleanly"
    exec {output_fd}<&-
    [[ ! -e "$backup" ]] || bad "the refused runs made the backup directory"
    backup="$h/journal-backup-2"
    run "$h" "${J7ARGV[@]}" --journal-maintenance-window --journal-roots-complete --journal-backup "$backup" --journal-legacy-root "$extra"
    expect_rc 0 "same authorized install after actual writer exit" || return
    [[ "$("$SQLITE" -batch -init /dev/null "$db" 'PRAGMA user_version')" == "$SCHEMA" ]] || bad "schema not current"
    [[ "$("$SQLITE" -batch -init /dev/null "$db" "SELECT value FROM store_meta WHERE key='native_input_authority'")" == sqlite-v1:* ]] || bad "no committed input authority"
    [[ -f "$backup/COMPLETE" && -d "$backup/legacy-2" ]] || bad "backup lacks completion or extra root"
    [[ "$("$SQLITE" -batch -init /dev/null "$backup/database" 'PRAGMA user_version')" == "$prior" ]] || bad "backup is not the prior database"
    [[ ! -e "$(sentinel "$h")" ]] || bad "authorized migration did not consume sentinel"
    journal_verify "$h" "$extra"
    run "$h" "$BIN" list
    expect_rc 0 "ordinary runtime after committed verification"
}

# ---- J48: copies of settings.json that earlier releases kept (b.f3n) -----------

# J48: "  settings: copies of settings.json that earlier releases kept may hold its
# secrets (tokens, say) and can be deleted: <paths>", each path shell-quoted.
# Under a HOME whose path holds shell characters (no blank: install.sh refuses
# an install path holding whitespace), a hooks-on install over a settings.json
# holding an env token, beside two settings.json.bak.<ts> copies an earlier
# release kept and a user's own settings.json.bak.before-mcp,
# prints the line once, on stdout, naming exactly the two copies as the shell
# reads the list, and keeps all three files. With exactly the named paths
# deleted, the re-run succeeds and names no copy; settings.json keeps its env
# and both hooks, and the user's file is as it was. uninstall.sh's copy of the
# line, followed under a HOME holding a space too: uninstall_test.go's
# TestAdviceFollow_J48_UninstallDeleteNamedCopiesAndRerun.
test_J48_OldSettingsCopiesDeleteAndRerun() {
    local -a argv=(bash "$LOOSE" --binary "$BIN" --admin-binary "$ADMIN" --no-symlink) # hooks on
    local HOME_TAG="j34,o'q\"\$x\`y\`." h sj own seed line list f token=PLACEHOLDER-TOKEN-not-a-secret-f3n
    local phrase="  settings: copies of settings.json that earlier releases kept may hold its secrets (tokens, say) and can be deleted:"
    local -a copies named
    h="$(new_home)" sj="$h/.claude/settings.json" own="$h/.claude/settings.json.bak.before-mcp" seed="$h.settings"
    copies=("$sj.bak.20240101-000000" "$sj.bak.20250101-000000")
    mkdir -p "$h/.claude" || { bad "make $h/.claude"; return; }
    printf '{"env":{"GH_TOKEN":"%s"}}\n' "$token" >"$seed"
    for f in "$sj" "${copies[@]}" "$own"; do
        cp "$seed" "$f" || { bad "seed $f"; return; }
    done
    run "$h" "${argv[@]}"
    expect_rc 0 "a hooks-on install beside the old copies" || return
    [[ "$(cat "$OUT" "$ERR" | grep -c 'settings\.json\.bak')" == 1 ]] \
        || bad "want one line naming copies: $(grep -h 'settings\.json\.bak' "$OUT" "$ERR" | paste -sd'|')"
    line="$(grep -m1 -F -- "$phrase" "$OUT")"
    [[ "$line" == "$phrase"* ]] || { bad "stdout lacks a line starting \"$phrase\": $(flat "$OUT")"; return; }
    list="${line#"$phrase"}" named=()
    eval "named=($list)" 2>/dev/null || { bad "the list does not parse as shell words: $list"; return; }
    [[ "$(printf '%s\n' "${named[@]}")" == "$(printf '%s\n' "${copies[@]}")" ]] \
        || bad "the line names $(printf '[%s]' "${named[@]}"); want $(printf '[%s]' "${copies[@]}")"
    for f in "${copies[@]}" "$own"; do
        cmp -s "$f" "$seed" || bad "the install changed or removed $f"
    done
    # Delete what the line names, as the shell reads it, and run the install again.
    rm -- "${named[@]}" || { bad "delete the named copies"; return; }
    run "$h" "${argv[@]}"
    expect_rc 0 "the re-run after deleting the named copies" || return
    ! grep -q 'settings\.json\.bak' "$OUT" "$ERR" || bad "the re-run still names copies: $(grep -h 'settings\.json\.bak' "$OUT" "$ERR")"
    hooks_injected "$h" || bad "settings.json lacks the hooks: $(<"$sj")"
    [[ "$(jq -r .env.GH_TOKEN "$sj")" == "$token" ]] || bad "settings.json lost its env: $(<"$sj")"
    cmp -s "$own" "$seed" || bad "the user's $own changed or is gone"
    [[ "$(compgen -G "$sj.bak.*")" == "$own" ]] || bad "settings.json.bak.* now: $(compgen -G "$sj.bak.*" | paste -sd'|'); want the user's file alone"
}

echo "[b.fji install-sh advice-follow] start (schema v$SCHEMA)"
for t in $(declare -F | awk '{print $3}' | grep '^test_'); do
    # ADVICE_FOLLOW_ONLY=<extended regex> runs only the tests whose names match.
    if [[ -n "${ADVICE_FOLLOW_ONLY:-}" ]] && ! [[ "$t" =~ $ADVICE_FOLLOW_ONLY ]]; then continue; fi
    run_test "$t"
done
echo "[b.fji install-sh advice-follow] summary: $pass passed, $fail failed, $skip skipped ($skip_broken known-broken, $skip_tag for a missing git tag)"
[[ "$fail" -eq 0 ]]
