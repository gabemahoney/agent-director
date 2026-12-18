# The existing project snapshot tool supplies source.tar and source-identity.json.
# Build only on the scheduler; runtime has no network and never starts Claude.
FROM golang:1.27.3-bookworm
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
 && retry_apt base sh -c 'apt-get update && apt-get install -y --no-install-recommends jq tini' && rm -rf /var/lib/apt/lists/* \
 && useradd --create-home --shell /bin/bash builder
COPY source.tar /opt/snapshot/source.tar
COPY source-identity.json /opt/snapshot/source-identity.json
RUN mkdir -p /work /out /go/pkg/mod /home/builder/.cache/go-build \
 && tar -xf /opt/snapshot/source.tar -C /work \
 && chown -R builder:builder /work /out /go /home/builder
USER builder
ENV HOME=/home/builder AGENT_DIRECTOR_TEST_SANDBOX=1 GOTOOLCHAIN=local GOMAXPROCS=2 GOFLAGS=-p=1
WORKDIR /work
RUN go mod download
CMD ["/usr/bin/tini", "--", "bash", "/work/test/claude-live/prepare.sh", "/work", "/opt/snapshot/source-identity.json", "/opt/snapshot/source.tar", "/out/kit", "linux/amd64"]
