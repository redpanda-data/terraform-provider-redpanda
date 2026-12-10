#!/usr/bin/env bash
# A lane installs a tool only from a pinned, hash-checked source: no script
# piped from the network into a shell, and no pip install without hashes.
set -u
cd "$(dirname "$0")/.." || exit 1
fails=0; fail() { echo "FAIL: $1"; fails=$((fails + 1)); }
hits() { grep -nE "$1" .buildkite/pipeline.yml; }
if out=$(hits '(curl|wget)[^#]*\|[[:space:]]*(sudo[[:space:]]+)?(ba|z|da)?sh'); then fail "a step pipes a download into a shell:"$'\n'"$out"; fi
if out=$(hits 'pip3? install' | grep -v -- '--require-hashes'); then fail "a pip install runs without --require-hashes:"$'\n'"$out"; fi
if [ $fails -eq 0 ]; then echo "pipeline installs: all checks passed"; else echo "pipeline installs: $fails check(s) failed"; exit 1; fi
