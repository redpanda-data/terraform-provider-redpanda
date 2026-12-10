#!/usr/bin/env bash
# Exercises scripts/fetch-verified.sh against a local file URL: a matching
# sha256 installs the asset, a wrong one refuses it and leaves no file behind.
set -u
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
printf 'release asset bytes\n' > "$tmp/asset"
if command -v sha256sum >/dev/null 2>&1; then good=$(sha256sum "$tmp/asset" | cut -d ' ' -f 1); else good=$(shasum -a 256 "$tmp/asset" | cut -d ' ' -f 1); fi
bad=0000000000000000000000000000000000000000000000000000000000000000
fails=0; fail() { echo "FAIL: $1"; fails=$((fails + 1)); }

"$here/fetch-verified.sh" "file://$tmp/asset" "$good" "$tmp/out-good" >/dev/null 2>&1 || fail "matching hash: exit $?"
[ -f "$tmp/out-good" ] && cmp -s "$tmp/asset" "$tmp/out-good" || fail "matching hash: asset not installed intact"

"$here/fetch-verified.sh" "file://$tmp/asset" "$bad" "$tmp/out-bad" >/dev/null 2>&1 && fail "wrong hash: exit 0"
[ -e "$tmp/out-bad" ] && fail "wrong hash: a file was left at the destination"

"$here/fetch-verified.sh" "file://$tmp/missing" "$good" "$tmp/out-missing" >/dev/null 2>&1 && fail "missing asset: exit 0"
[ -e "$tmp/out-missing" ] && fail "missing asset: a file was left at the destination"

if [ $fails -eq 0 ]; then echo "fetch-verified: all checks passed"; else echo "fetch-verified: $fails check(s) failed"; exit 1; fi
