#!/usr/bin/env bash
# Installs the Azure CLI in a Debian lane container from Microsoft's package
# for one pinned version, kept only when its sha256 matches the pin. The
# sha256 values are the ones the repository's Packages index publishes;
# bumping the version without new lines here fails the install.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
version='2.94.1-1~bookworm'
arch="$(dpkg --print-architecture)"
case "${version}_${arch}" in
  '2.94.1-1~bookworm_amd64') want=f729542fcfcdeab9e5c34cd34d4e8ac4109cad749927a32090b68818277cb12a ;;
  '2.94.1-1~bookworm_arm64') want=669984c6fc502bb4406417c3fd308ea20eaea0c96a7ac52efe27f007cac1b552 ;;
  *) echo "no pinned sha256 for azure-cli ${version} on ${arch}" >&2; exit 1 ;;
esac
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
deb="azure-cli_${version}_${arch}.deb"
"$here/fetch-verified.sh" "https://packages.microsoft.com/repos/azure-cli/pool/main/a/azure-cli/$deb" "$want" "$tmp/$deb"
# World-readable so apt's unprivileged fetcher can read the local package.
chmod 644 "$tmp/$deb"; chmod 755 "$tmp"
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "$tmp/$deb"
