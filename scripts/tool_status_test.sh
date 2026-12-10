#!/usr/bin/env bash
# A tool binary with no verified marker must be replaced without being run:
# each install task's status checks have to reach the marker check before
# any check that executes the binary. The planted binaries record a run.
set -u
cd "$(dirname "$0")/.." || exit 1
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
fails=0; fail() { echo "FAIL: $1"; fails=$((fails + 1)); }
goreleaser_version=$(sed -n 's/^  GORELEASER_VERSION: *//p' .tasks/tools.yml)
plant() { mkdir -p "$(dirname "$1")"; printf '#!/bin/sh\ntouch "%s/ran-%s"\n' "$tmp" "$2" > "$1"; chmod +x "$1"; }
plant "$tmp/bin/terraform" terraform
plant "$tmp/bin/golangci-lint" golangci-lint
plant "$tmp/go/bin/go" go
plant "$tmp/tools/goreleaser/$goreleaser_version/goreleaser" goreleaser
for tool in terraform golangci-lint go goreleaser; do
  if task --status "tools:install:$tool" BUILD_ROOT="$tmp" >/dev/null 2>&1; then fail "$tool: an unverified binary counts as installed"; fi
  [ -e "$tmp/ran-$tool" ] && fail "$tool: the status check ran an unverified binary"
done
if [ $fails -eq 0 ]; then echo "tool status: all checks passed"; else echo "tool status: $fails check(s) failed"; exit 1; fi
