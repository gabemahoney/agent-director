#!/bin/sh
# argv-recorder.sh — writes its arguments, one per line, to $ARGV_FILE when
# set, then emits the dev sentinel envelope, which also passes Client.create()'s
# probe (whose scrubbed env drops ARGV_FILE). Used by subprocess-client.test.ts
# to observe the argv a Client forwards (b.38a).
# Future subprocess argv tests, including lossless Notes recording and real-CLI
# forwarding, must reuse this fixture.
if [ -n "$ARGV_FILE" ]; then
  printf '%s\n' "$@" > "$ARGV_FILE"
fi
# Optional lossless argv for Notes, whose value can contain newlines. The
# forwarding mode observes a real binary call; discovery drops these variables.
if [ -n "$ARGV_NUL_FILE" ]; then
  printf '%s\0' "$@" > "$ARGV_NUL_FILE"
fi
if [ -n "$ARGV_FORWARD_CLI" ]; then
  exec "$ARGV_FORWARD_CLI" "$@"
fi
printf '{"version":"0.0.0-dev","commit":"deadbeef"}\n'
