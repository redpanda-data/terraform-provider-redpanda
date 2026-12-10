#!/usr/bin/env bash
# Downloads a release asset and keeps it only when its sha256 matches the pin.
# Usage: fetch-verified.sh <url> <sha256> <destination>
set -euo pipefail
url="$1" want="$2" out="$3"
tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT
curl -sSLf --retry 3 --retry-connrefused --retry-delay 2 -o "$tmp" "$url"
if command -v sha256sum >/dev/null 2>&1; then
  got="$(sha256sum "$tmp" | cut -d ' ' -f 1)"
else
  got="$(shasum -a 256 "$tmp" | cut -d ' ' -f 1)"
fi
if [ "$got" != "$want" ]; then
  echo "${url##*/} has sha256 $got, want $want; not installing it" >&2
  exit 1
fi
mv "$tmp" "$out"
