# Sandbox execution image (b.nh2) — the container boundary that makes it
# safe to run the agent-director test suite (and ANY built artifact) without
# risking the developer's real agent-director directory (~/.agent-director or
# ~/.config/agent-director; a host may hold either).
#
# b.8dr incident: `bun test` on a schema-bumping branch opened and silently
# auto-migrated the LIVE ~/.agent-director/state.db (v2→v3), breaking every
# consumer of the installed binary. Host-side $HOME redirects don't hold — a
# test that skips the redirect, an absolute path to the real store, or a child
# binary started with the host's environment still opens the real store — and
# the store chmods the DB 0600 on every open. A container whose HOME has
# NEITHER directory is the only boundary that holds. See the "Sandboxed
# execution" section of docs/engineering-guide.md.
#
# Distinct from test/Dockerfile (the Claude-Code testplan-driver harness):
# this image carries the go+bun toolchain and historical Go modules the suite
# needs and bakes NO host paths, so it is reusable by CI unchanged. Run it via
# the Makefile's `make test-sandbox` / `make sandbox-shell` / `make sandbox`
# targets, which supply the pod-required flags and mounts.
#
# Runs as a non-root `sandbox` user (uid 1000). The Makefile invokes podman
# with --userns=keep-id, which maps this container uid directly to the invoking
# host user (also uid 1000), so the bind-mounted host caches/worktree are
# writable. Running non-root (rather than as container-root, which keep-id
# would also map to the host user) is deliberate: tests that assert a
# filesystem permission is DENIED (e.g. internal/trail's read-only-dir case)
# only behave correctly for an unprivileged process — root bypasses DAC checks.
# sandbox's HOME (/home/sandbox) contains neither ~/.agent-director nor
# ~/.config/agent-director, so the isolation
# invariant holds; the go smoke canary resolves that home via user.Current()
# (/etc/passwd) and stays green as long as nothing writes there.

FROM debian:bookworm-slim

# The suites are tested on Debian 12 only (SRD SR-4.1). The bookworm-slim tag
# is not digest-pinned, so if it ever moves to another Debian major, or the
# base is not Debian, stop here before anything is installed rather than
# silently test another platform. /etc/os-release is read as data, never
# sourced. test/Dockerfile runs the same check.
RUN os_id=; os_version_id=; \
    if [ -r /etc/os-release ]; then \
        while IFS='=' read -r key value || [ -n "$key" ]; do \
            value=${value#[\"\']}; value=${value%[\"\']}; \
            case "$key" in \
                ID) os_id=$value ;; \
                VERSION_ID) os_version_id=$value ;; \
            esac; \
        done < /etc/os-release; \
        found="ID=${os_id:-<unset>} VERSION_ID=${os_version_id:-<unset>}"; \
    else \
        found="no readable /etc/os-release"; \
    fi; \
    if [ "$os_id" != debian ] || [ "$os_version_id" != 12 ]; then \
        echo "ERROR: base image is $found; this image requires Debian 12 (ID=debian VERSION_ID=12)" >&2; \
        exit 1; \
    fi

# Go toolchain version. Pinned to match the go.mod `go` directive (go 1.27.3),
# the same release the sibling test/Dockerfile pins. Release binaries are built
# in this image, so it is also the release toolchain: darwin binaries need Go
# 1.24 or later for the LC_UUID load command macOS 26's dyld requires (b.jh2).
#
# Bump policy for GO_VERSION + GO_SHA256_AMD64 / _ARM64:
#   1. Pick the desired version on https://go.dev/dl/ (keep in lockstep with
#      the `go` directive in go.mod).
#   2. Update GO_VERSION here.
#   3. Fetch the per-arch SHA256s from
#      https://go.dev/dl/?mode=json&include=all (filter by version +
#      "linux-amd64.tar.gz" / "linux-arm64.tar.gz").
#   4. Replace GO_SHA256_AMD64 + GO_SHA256_ARM64 below.
#   5. Rebuild the image; the in-container sha256sum check verifies the
#      tarball before extraction, so a stale SHA fails loudly.
ARG GO_VERSION=1.27.3
ARG GO_SHA256_AMD64=65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40
ARG GO_SHA256_ARM64=a06e99309dbcbdca1a8ccd2282c3ee146e55930886e26b4f1193269587165f49

# Bun runtime version. Pinned to match the sibling test/Dockerfile; the bun
# installer script is SHA-verified below before it is executed.
ARG BUN_VERSION=1.3.13
# SHA256 of https://bun.sh/install (the version-agnostic installer shell
# script — it downloads whichever BUN_VERSION is passed as its argument).
# Pinning it closes the "curl | bash" supply-chain hole: the script is
# fetched, verified, then run from a local file. The installer is versioned
# independently of BUN_VERSION, so a mismatch means the upstream installer
# changed — re-fetch, re-review, and update this pin (the build fails loudly
# on mismatch, so a stale pin is caught rather than silently trusted).
ARG BUN_INSTALL_SHA256=04882bf41679d49d9af108657a1e5515bf04fdf2940d12c0d0b1e5d79dc53be8

# Node.js version. Required even though the client runtime is bun: the TS
# README-snippet test typechecks via `tsc`, whose shebang is `/usr/bin/env
# node`. Installed from the official nodejs.org tarball, SHA-pinned per arch —
# same verify-then-extract pattern as the Go toolchain above (no curl|bash).
#
# Bump policy (mirror the Go block): pick a version on https://nodejs.org/dist/,
# update NODE_VERSION, then take the linux-x64 / linux-arm64 `.tar.xz` hashes
# from https://nodejs.org/dist/v<version>/SHASUMS256.txt into the two vars.
# The in-container sha256sum check verifies the tarball before extraction, so a
# stale SHA fails loudly.
ARG NODE_VERSION=20.19.5
ARG NODE_SHA256_AMD64=315046739a513a70e03a4a55a8afda8cf979f30852e576075c340084e3f8ac0f
ARG NODE_SHA256_ARM64=d462267863ae8ee556039ebdf559055a8ec562c633889ef1403f3adb449ba1dd

ENV DEBIAN_FRONTEND=noninteractive \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8

# Bound retries and abort stalled downloads while allowing large archives to
# keep transferring. File output prevents duplicated bytes on a partial retry.
ARG CURL_FETCH_FLAGS="-fsSL --retry 5 --retry-delay 2 --retry-all-errors --retry-max-time 120 --connect-timeout 15 --speed-limit 1024 --speed-time 30"

# Retry whole apt operations: mirror sync errors require a fresh update.
RUN retry_apt() { \
        label=$1; \
        shift; \
        attempt=1; \
        max_attempts=4; \
        first_wait=10; \
        second_wait=30; \
        third_wait=60; \
        while :; do \
            printf 'apt: %s attempt %s/%s\n' "$label" "$attempt" "$max_attempts" >&2; \
            if "$@"; then \
                return 0; \
            else \
                rc=$?; \
            fi; \
            printf 'apt: %s attempt %s/%s failed rc=%s\n' "$label" "$attempt" "$max_attempts" "$rc" >&2; \
            if [ "$attempt" -ge "$max_attempts" ]; then \
                return "$rc"; \
            fi; \
            case "$attempt" in \
                1) wait_seconds=$first_wait ;; \
                2) wait_seconds=$second_wait ;; \
                3) wait_seconds=$third_wait ;; \
            esac; \
            sleep "$wait_seconds" || return "$?"; \
            attempt=$((attempt + 1)); \
        done; \
    } \
 && retry_apt base sh -c 'apt-get update \
 && apt-get install -y --no-install-recommends \
        build-essential \
        ca-certificates \
        curl \
        file \
        git \
        jq \
        make \
        procps \
        python3 \
        sqlite3 \
        strace \
        tmux \
        unzip \
        xz-utils' \
 && rm -rf /var/lib/apt/lists/* \
 # ── Node.js (SHA-pinned tarball per arch; no curl|bash) ──────────────────
 && arch=$(dpkg --print-architecture) \
 && case "$arch" in \
        amd64) node_arch="x64";   node_sha256="${NODE_SHA256_AMD64}" ;; \
        arm64) node_arch="arm64"; node_sha256="${NODE_SHA256_ARM64}" ;; \
        *) echo "ERROR: no pinned NODE_SHA256 for arch=$arch" >&2; exit 1 ;; \
    esac \
 && curl ${CURL_FETCH_FLAGS} -o /tmp/node.tar.xz "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${node_arch}.tar.xz" \
 && echo "${node_sha256}  /tmp/node.tar.xz" | sha256sum -c - \
 && tar -C /usr/local --strip-components=1 -xJf /tmp/node.tar.xz \
 && rm /tmp/node.tar.xz \
 && node --version \
 # ── Go toolchain (SHA-pinned per arch; reuses $arch from above) ──────────
 && case "$arch" in \
        amd64) go_sha256="${GO_SHA256_AMD64}" ;; \
        arm64) go_sha256="${GO_SHA256_ARM64}" ;; \
        *) echo "ERROR: no pinned GO_SHA256 for arch=$arch" >&2; exit 1 ;; \
    esac \
 && curl ${CURL_FETCH_FLAGS} -o /tmp/go.tgz "https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz" \
 && echo "${go_sha256}  /tmp/go.tgz" | sha256sum -c - \
 && tar -C /usr/local -xzf /tmp/go.tgz \
 && rm /tmp/go.tgz \
 && ln -s /usr/local/go/bin/go /usr/local/bin/go \
 && go version \
 # ── Bun runtime (installer SHA-verified before execution) ───────────────
 && curl ${CURL_FETCH_FLAGS} -o /tmp/bun-install.sh https://bun.sh/install \
 && echo "${BUN_INSTALL_SHA256}  /tmp/bun-install.sh" | sha256sum -c - \
 && BUN_INSTALL=/opt/bun bash /tmp/bun-install.sh "bun-v${BUN_VERSION}" \
 && rm /tmp/bun-install.sh \
 && ln -s /opt/bun/bin/bun /usr/local/bin/bun \
 && bun --version \
 # Non-root user with a real /etc/passwd home that has NEITHER ~/.agent-director
 # nor ~/.config/agent-director.
 # uid 1000 matches the host user the podman leg maps in (--userns=keep-id).
 && useradd --create-home --shell /bin/bash --uid 1000 sandbox \
 # Pre-create the HOME cache dirs and make the HOME tree group-writable by
 # group 0 (root group). The docker leg runs the container as an arbitrary host
 # uid that is not 1000, so it cannot write this uid-1000-owned HOME by user
 # perms; the Makefile pairs its `--user` with `--group-add 0`, and these gid-0
 # write bits then let that process populate GOPATH/GOCACHE/bun cache. (The
 # podman leg maps to uid 1000 via keep-id and owns HOME outright, so it does
 # not rely on this.) Engine-agnostic: no host or engine specifics are baked in;
 # the bind-mounted caches are host-owned at runtime.
 && mkdir -p /home/sandbox/go /home/sandbox/.cache/go-build /home/sandbox/.bun/install/cache \
 && chgrp -R 0 /home/sandbox \
 && chmod -R g=u /home/sandbox

# Offline install-sh tests build the revisions in release-revisions.txt.
# Keep this list covering every module/version in those revisions' go.sum;
# TestGenuineReleaseModulesInSandboxImage checks it. The list stays inline:
# consumers also build this Dockerfile text without repository files in context.
ARG INSTALL_SH_RELEASE_MODULES="\
    github.com/BurntSushi/toml@v1.4.0 \
    github.com/dustin/go-humanize@v1.0.1 \
    github.com/google/pprof@v0.0.0-20240409012703-83162a5b38cd \
    github.com/google/uuid@v1.6.0 \
    github.com/hashicorp/golang-lru/v2@v2.0.7 \
    github.com/mattn/go-isatty@v0.0.20 \
    github.com/ncruces/go-strftime@v0.1.9 \
    github.com/pmezard/go-difflib@v1.0.0 \
    github.com/remyoudompheng/bigfft@v0.0.0-20230129092748-24d4a6f8daec \
    golang.org/x/mod@v0.16.0 \
    golang.org/x/sync@v0.6.0 \
    golang.org/x/sys@v0.6.0 \
    golang.org/x/sys@v0.22.0 \
    golang.org/x/tools@v0.19.0 \
    modernc.org/cc/v4@v4.21.4 \
    modernc.org/ccgo/v4@v4.19.2 \
    modernc.org/fileutil@v1.3.0 \
    modernc.org/gc/v2@v2.4.1 \
    modernc.org/gc/v3@v3.0.0-20240107210532-573471604cb6 \
    modernc.org/libc@v1.55.3 \
    modernc.org/mathutil@v1.6.0 \
    modernc.org/memory@v1.8.0 \
    modernc.org/opt@v0.1.3 \
    modernc.org/sortutil@v1.2.0 \
    modernc.org/sqlite@v1.34.0 \
    modernc.org/strutil@v1.2.0 \
    modernc.org/token@v1.1.0"
RUN mkdir -p /go/pkg/mod \
 && GOMODCACHE=/go/pkg/mod GOTOOLCHAIN=local go mod download ${INSTALL_SH_RELEASE_MODULES} \
 && chown -R sandbox:0 /go \
 && chmod -R a+rX /go

USER sandbox
# HOME=/home/sandbox has neither directory (see header). The Go/bun cache env
# vars point at the mount targets the Makefile supplies so a warm host cache
# makes the suite fast. Its read-write module-cache mount hides the image's
# historical modules; make sandbox keeps network access for cache misses.
ENV HOME=/home/sandbox \
    PATH=/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin \
    GOPATH=/home/sandbox/go \
    GOMODCACHE=/go/pkg/mod \
    GOCACHE=/home/sandbox/.cache/go-build \
    BUN_INSTALL_CACHE_DIR=/home/sandbox/.bun/install/cache
WORKDIR /work

CMD ["/bin/bash"]
