#!/usr/bin/env bash
# Complete raw Docker rows before get/get-many reads their Current Conversation.
# Future Docker cases needing a published conversation for raw-seeded rows
# must reuse this helper.
# Mirrors insertBusySendConversation (busy_send_launch_writes.go) and the
# provider fallback in busySendProviderSQL (busy_send_schema.go). Keep the
# fixture's recorded coverage; this adds no Launch, route, delivery or Notes.
# Fixture catalogue: docs/architecture.md, "Published conversations for raw rows".
# Each ID must name exactly one unbound row; any mismatch aborts its transaction.
set -euo pipefail
[[ ${AGENT_DIRECTOR_TEST_HARNESS:-} == 1 ]] || { echo 'Docker harness required' >&2; exit 1; }
[[ $# -ge 2 ]] || { echo 'usage: bind-conversation.sh DB INSTANCE_ID...' >&2; exit 1; }
db="$1"
shift
for id in "$@"; do
    id="${id//\'/\'\'}"
    conversation="$(cat /proc/sys/kernel/random/uuid)"
    at="$(date +%s%3N)"
    /opt/driver/sql.sh -bail "$db" "BEGIN IMMEDIATE;
        CREATE TEMP TABLE binding_counts (
            inserted INTEGER CONSTRAINT \"bind-conversation.sh: expected exactly one inserted conversation (missing, already-bound or repeated instance ID)\" CHECK (inserted = 1),
            updated INTEGER CONSTRAINT \"bind-conversation.sh: expected exactly one updated spawns row\" CHECK (updated = 1)
        );
        INSERT INTO busy_conversations
            (conversation_id, store_id, instance_id, generation, publication,
             provider, busy_send, recorded_at_ms, published_at_ms)
        SELECT '$conversation', (SELECT value FROM store_meta WHERE key = 'store_id'),
            s.instance_id,
            (SELECT COALESCE(MAX(generation), 0) + 1 FROM busy_conversations WHERE instance_id = s.instance_id),
            'published', CASE WHEN COALESCE(s.agent, '') = '' THEN 'claude' ELSE s.agent END,
            s.busy_send, $at, $at
        FROM spawns s WHERE s.instance_id = '$id' AND s.busy_conversation_id IS NULL;
        INSERT INTO binding_counts (inserted) VALUES (changes());
        UPDATE spawns SET busy_conversation_id = '$conversation'
        WHERE instance_id = '$id' AND busy_conversation_id IS NULL;
        UPDATE binding_counts SET updated = changes();
        COMMIT;"
done
