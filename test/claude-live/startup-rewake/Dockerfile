FROM node:22-bookworm-slim
ARG GO_VERSION=1.27.3
ARG GO_SHA256_AMD64=65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40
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
 && retry_apt base sh -c 'apt-get update && apt-get install -y --no-install-recommends tmux python3 tini ca-certificates curl procps jq sqlite3 git' \
 && rm -rf /var/lib/apt/lists/*
RUN npm install -g @anthropic-ai/claude-code@2.1.332
RUN curl -fsSL --retry 5 -o /tmp/go.tgz "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz" \
 && echo "${GO_SHA256_AMD64}  /tmp/go.tgz" | sha256sum -c - \
 && tar -C /usr/local -xzf /tmp/go.tgz && rm /tmp/go.tgz
ADD source.tar /src/
COPY REVISION /src/REVISION
ENV GOTOOLCHAIN=local GOMAXPROCS=2 GOFLAGS=-p=1
RUN cd /src && CGO_ENABLED=0 /usr/local/go/bin/go build -o /usr/local/bin/agent-director ./cmd/agent-director \
 && rm -rf /root/go /root/.cache
RUN useradd -m -s /bin/bash sandbox \
 && mkdir -p /sandbox-tmp /work/project /work/homes /home/sandbox/.cache/go-build /home/sandbox/.config /home/sandbox/.local/share /home/sandbox/.bun/install/cache \
 && chown -R sandbox:sandbox /sandbox-tmp /home/sandbox /work && chmod 0700 /sandbox-tmp
COPY runner.py sibling.py evidence.py entry.py selection.json /opt/
ENV TMPDIR=/sandbox-tmp AGENT_DIRECTOR_TEST_SANDBOX=1
WORKDIR /work/project
ENTRYPOINT ["/usr/bin/tini", "--", "python3", "/opt/entry.py"]
CMD ["python3", "/opt/runner.py"]
