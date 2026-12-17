FROM debian:bookworm-slim

# The suites are tested on Debian 12 only (SRD SR-4.1). The bookworm-slim tag
# is not digest-pinned, so if it ever moves to another Debian major, or the
# base is not Debian, stop here before anything is installed rather than
# silently test another platform. /etc/os-release is read as data, never
# sourced. test/sandbox/Dockerfile runs the same check.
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

# Pin to README's minimum Claude Code version. Before merging a bump, run
# harness-smoke and epic-05-stop: smoke-1 checks the exact version;
# pause-5 exercises real-Claude settings and its SessionStart hook.
# See docs/architecture.md "Pinned Claude Code version".
ARG CLAUDE_CODE_VERSION=2.1.280

# Go toolchain version. Used by the epic-13-release testplan, which
# runs `make release-binaries` inside the container to verify the
# cross-compile pipeline produces the four supported artifacts. Bump
# in lockstep with the project's go.mod `go` directive.
#
# Bump policy for GO_VERSION + GO_SHA256_AMD64 / _ARM64:
#   1. Pick the desired version on https://go.dev/dl/
#   2. Update GO_VERSION here AND `go` directive in go.mod
#   3. Fetch the per-arch SHA256s from
#      https://go.dev/dl/?mode=json&include=all (filter by version +
#      "linux-amd64.tar.gz" / "linux-arm64.tar.gz")
#   4. Replace GO_SHA256_AMD64 + GO_SHA256_ARM64 below
#   5. Rebuild the image; the in-container sha256sum check verifies
#      the tarball before extraction, so a stale SHA fails loudly.
ARG GO_VERSION=1.27.3
ARG GO_SHA256_AMD64=65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40
ARG GO_SHA256_ARM64=a06e99309dbcbdca1a8ccd2282c3ee146e55930886e26b4f1193269587165f49

# Bun runtime version. Used by the ts-bun-lib testplan and any future Epic
# that exercises the TypeScript/Bun client library inside the container.
# Pinned for reproducibility; bump requires re-running ts-bun-lib testplan.
ARG BUN_VERSION=1.3.13

# The previous release, baked in whole under /opt/previous-release for the
# epic-12-install cases that upgrade from, and go back to, the old layout
# (the directory ~/.agent-director, before AD moved to ~/.config/agent-director;
# b.ssz). It holds the release's own install.sh, fetched from its tag, and
# both release assets for the image's architecture, the file names the
# release skill publishes (agent-director-linux-<arch>,
# agent-director-admin-linux-<arch>). None of it is on PATH, so no other
# slug sees it. test/driver/old-layout.sh is the one helper that uses it.
#
# Bump policy for PREV_RELEASE_TAG and the five sha256 pins below: v0.11.1 is
# the last release that keeps its files in ~/.agent-director, and the cases
# model that layout, so do not bump the tag unless the new previous release
# still does. To change it:
#   1. Set PREV_RELEASE_TAG.
#   2. PREV_INSTALL_SH_SHA256: `git show <tag>:skills/install-agent-director/install.sh | sha256sum`.
#   3. The per-arch asset pins: `gh release view <tag> --repo gabemahoney/agent-director
#      --json assets -q '.assets[]|[.name,.digest]|@tsv'` (the digest is the sha256).
#   4. Rebuild the image; the in-container sha256sum checks fail loudly on a
#      stale pin. Then re-run epic-12-install: the old-layout helper's
#      assumptions (verbs, flags, files) come from this release.
ARG PREV_RELEASE_TAG=v0.11.1
ARG PREV_INSTALL_SH_SHA256=c9fd83e3660c9b3cb0f4fd92c841d7cc227bd8ec008f667a338c6619f539b873
ARG PREV_SHA256_AMD64=5a39cbaf3be9ef11e616032a21b291ecc0a41b1e83891f23e8be09c5df458a20
ARG PREV_SHA256_ARM64=e8280209940ef26f348ce7befeca84314c602119ec5510c87850753b2117fdba
ARG PREV_ADMIN_SHA256_AMD64=b315a7657338f9fe89ede1a6fee6dff832e4d8351f46a6af9814596138ec829c
ARG PREV_ADMIN_SHA256_ARM64=100155f1006f5f4b03e6b59844c831f94fa0fe384b461152543095c9d4a8d369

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
        binutils \
        build-essential \
        ca-certificates \
        curl \
        file \
        git \
        gnupg \
        jq \
        make \
        procps \
        sqlite3 \
        tmux \
        unzip' \
 && curl ${CURL_FETCH_FLAGS} -o /tmp/nodesource-setup.sh https://deb.nodesource.com/setup_20.x \
 # NodeSource setup can report success after an internal apt failure. \
 # Debian bookworm nodejs is v18, so require the intended major after install. \
 && retry_apt nodesource sh -c 'apt-get update \
        && bash /tmp/nodesource-setup.sh \
        && apt-get update \
        && apt-get install -y --no-install-recommends nodejs \
        && node_version=$(node --version) \
        && case "$node_version" in \
            v20.*) ;; \
            *) echo "ERROR: expected Node.js v20, got $node_version" >&2; exit 1 ;; \
        esac' \
 && rm /tmp/nodesource-setup.sh \
 && mkdir -p -m 755 /etc/apt/keyrings \
 && curl ${CURL_FETCH_FLAGS} -o /etc/apt/keyrings/githubcli-archive-keyring.gpg \
        https://cli.github.com/packages/githubcli-archive-keyring.gpg \
 && chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg \
 && echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" \
        > /etc/apt/sources.list.d/github-cli.list \
 && retry_apt github-cli sh -c 'apt-get update \
        && apt-get install -y --no-install-recommends gh' \
 && rm -rf /var/lib/apt/lists/* \
 && npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && curl ${CURL_FETCH_FLAGS} -o /tmp/bun-install.sh https://bun.sh/install \
 && BUN_INSTALL=/opt/bun bash /tmp/bun-install.sh "bun-v${BUN_VERSION}" \
 && rm /tmp/bun-install.sh \
 && ln -s /opt/bun/bin/bun /usr/local/bin/bun \
 && bun --version \
 && arch=$(dpkg --print-architecture) \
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
 && useradd --create-home --shell /bin/bash --uid 1000 tester

# The previous release (see PREV_RELEASE_TAG above): its install.sh and both
# assets, each checked against its pin before it is kept. Its own files, so a
# case runs the release exactly as an operator on it would.
RUN arch=$(dpkg --print-architecture) \
 && case "$arch" in \
        amd64) prev_sha="${PREV_SHA256_AMD64}"; prev_admin_sha="${PREV_ADMIN_SHA256_AMD64}" ;; \
        arm64) prev_sha="${PREV_SHA256_ARM64}"; prev_admin_sha="${PREV_ADMIN_SHA256_ARM64}" ;; \
        *) echo "ERROR: no pinned PREV_SHA256 for arch=$arch" >&2; exit 1 ;; \
    esac \
 && base="https://github.com/gabemahoney/agent-director/releases/download/${PREV_RELEASE_TAG}" \
 && mkdir -p /opt/previous-release \
 && curl ${CURL_FETCH_FLAGS} -o /opt/previous-release/install.sh \
        "https://raw.githubusercontent.com/gabemahoney/agent-director/${PREV_RELEASE_TAG}/skills/install-agent-director/install.sh" \
 && echo "${PREV_INSTALL_SH_SHA256}  /opt/previous-release/install.sh" | sha256sum -c - \
 && curl ${CURL_FETCH_FLAGS} -o /opt/previous-release/agent-director "${base}/agent-director-linux-${arch}" \
 && echo "${prev_sha}  /opt/previous-release/agent-director" | sha256sum -c - \
 && curl ${CURL_FETCH_FLAGS} -o /opt/previous-release/agent-director-admin "${base}/agent-director-admin-linux-${arch}" \
 && echo "${prev_admin_sha}  /opt/previous-release/agent-director-admin" | sha256sum -c - \
 && printf '%s\n' "${PREV_RELEASE_TAG}" > /opt/previous-release/TAG \
 && chmod 0755 /opt/previous-release /opt/previous-release/install.sh /opt/previous-release/agent-director /opt/previous-release/agent-director-admin \
 && chmod 0644 /opt/previous-release/TAG

# Cache mixed-version build modules before any changing source or binary layer.
# The standalone slug uses this cache offline at /opt/mixed-version-modules.
COPY go.mod go.sum /opt/mixed-version-source/
RUN cd /opt/mixed-version-source \
 && GOMODCACHE=/opt/mixed-version-modules go mod download \
 && chmod -R a+rX /opt/mixed-version-modules

# pc.01 runs with networking disabled. Resolve build/consumer dependencies and
# build the actual public tarball here, including declaration emission. Keep a
# complete input manifest so a stale image cannot validate newer mounted source.
COPY pkg/ts-bun-client/package.json pkg/ts-bun-client/bun.lock pkg/ts-bun-client/bunfig.toml pkg/ts-bun-client/build.ts pkg/ts-bun-client/tsconfig.json pkg/ts-bun-client/tsconfig.typecheck.json pkg/ts-bun-client/version-floor.json pkg/ts-bun-client/README.md /opt/cursor-pane-bun/source/pkg/ts-bun-client/
COPY pkg/ts-bun-client/src /opt/cursor-pane-bun/source/pkg/ts-bun-client/src
COPY pkg/api/errnames/catalog.json /opt/cursor-pane-bun/source/pkg/api/errnames/catalog.json
RUN cd /opt/cursor-pane-bun/source/pkg/ts-bun-client \
 && { printf '%s\0' package.json bun.lock bunfig.toml build.ts tsconfig.json tsconfig.typecheck.json version-floor.json README.md ../api/errnames/catalog.json; find src -type f -print0; } \
      | sort -z | xargs -0 sha256sum > /opt/cursor-pane-bun/source-sha256 \
 && bun install --frozen-lockfile --no-progress \
 && bun run build \
 && mkdir /opt/cursor-pane-bun/pack /opt/cursor-pane-bun/consumer \
 && bun pm pack --destination /opt/cursor-pane-bun/pack \
 && cd /opt/cursor-pane-bun/consumer \
 && printf '{"name":"pane-controls-consumer","type":"module"}\n' > package.json \
 && set -- /opt/cursor-pane-bun/pack/*.tgz \
 && test "$#" = 1 && test -f "$1" \
 && bun add "$1" --no-progress \
 && test -s node_modules/agent-director/dist/index.js \
 && test -s node_modules/agent-director/dist/index.d.ts \
 && chmod -R a+rX /opt/cursor-pane-bun

# Pre-built binary + driver assets are produced by the host Makefile.
COPY go.mod go.sum /opt/cursor-resume-fixture/
COPY internal/testsupport/cursorfix/nativecheckpoint /opt/cursor-resume-fixture/internal/testsupport/cursorfix/nativecheckpoint
COPY test/driver/cursor-resume-native /opt/cursor-resume-fixture/test/driver/cursor-resume-native
RUN cd /opt/cursor-resume-fixture \
 && GOPROXY=off GOSUMDB=off CGO_ENABLED=0 go build -o /usr/local/bin/cursor-resume-native ./test/driver/cursor-resume-native \
 && sha256sum go.mod go.sum internal/testsupport/cursorfix/nativecheckpoint/encode.go test/driver/cursor-resume-native/main.go > source-sha256

COPY bin/agent-director /usr/local/bin/agent-director
# The operator tool agent-director-admin (b.vqr), from the same `make build`
# so its version stamp matches, kept off PATH as install.sh keeps it. At
# /opt/bin, install.sh's in-repo fallback (<script dir>/../../bin) finds it
# for the bundled /opt/skills copy, as /work/source/bin holds it for the
# source mount's; test plans run it by this full path.
COPY bin/agent-director-admin /opt/bin/agent-director-admin
COPY test/driver /opt/driver
# Mixed-version T4 builds from these final immutable inputs, never a host mount.
# The standalone slug runs offline as tester using the module cache above and
# writes only its own build/overlay directories. Reuse the already
# built shipped TS client instead of installing a second copy at runtime.
COPY cmd /opt/mixed-version-source/cmd
COPY internal /opt/mixed-version-source/internal
COPY pkg /opt/mixed-version-source/pkg
COPY test /opt/mixed-version-source/test
RUN cp -a /opt/cursor-pane-bun/source/pkg/ts-bun-client/dist /opt/mixed-version-source/pkg/ts-bun-client/ \
 && chmod -R a+rX /opt/mixed-version-source
# The install skill ships alongside the binary so the epic-12-install
# testplan can exercise it without a separate mount. Path mirrors the
# repo layout (`skills/install-agent-director/`) so test scripts can
# reference it portably.
COPY skills /opt/skills
RUN chmod 0755 /usr/local/bin/agent-director /opt/bin/agent-director-admin \
 && chmod -R 0755 /opt/driver \
 && chown -R tester:tester /opt/driver \
 && chmod -R 0755 /opt/skills \
 && chown -R tester:tester /opt/skills

USER tester
# AGENT_DIRECTOR_TEST_HARNESS=1 marks this container as the Docker test
# harness. /opt/driver/db-reset.sh, which ends every tmux server the user runs
# and deletes ~/.config/agent-director/state.db, refuses to run without it, so it
# cannot do that on a host (b.8yq). Like the sandbox's
# AGENT_DIRECTOR_TEST_SANDBOX it is an accident-prevention gate, not a
# security boundary.
ENV HOME=/home/tester \
    PATH=/usr/local/bin:/usr/bin:/bin \
    AGENT_DIRECTOR_TEST_HARNESS=1
WORKDIR /home/tester

CMD ["/opt/driver/run-testplan.sh"]
