#!/bin/sh
if [ "$#" -eq 1 ] && [ "$1" = --version ]; then
  printf '%s\n' 'codex-cli 0.165.0'
  exit 0
fi
exec '/home/tests/ad-test/cr-e37i/bin/codex' "$@"
