#!/bin/sh
# Installs redis-top from the GitHub release:
#   curl -fsSL https://raw.githubusercontent.com/WahidinAji/redis-top/main/install.sh | sh
# Set VERSION=v0.1.0 to pin a release, or BIN_DIR to install somewhere other than /usr/local/bin.
set -eu

REPO=WahidinAji/redis-top
VERSION=${VERSION:-latest}
BIN_DIR=${BIN_DIR:-/usr/local/bin}

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case $(uname -m) in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) echo "redis-top: unsupported CPU $(uname -m)" >&2; exit 1 ;;
esac
asset=redis-top-$os-$arch

if [ "$VERSION" = latest ]; then
	base=https://github.com/$REPO/releases/latest/download
else
	base=https://github.com/$REPO/releases/download/$VERSION
fi

fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL -o "$2" "$1"
	else
		wget -qO "$2" "$1"
	fi
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "Downloading $asset ($VERSION)"
fetch "$base/$asset" "$tmp/$asset"
fetch "$base/checksums.txt" "$tmp/checksums.txt"

if command -v sha256sum >/dev/null 2>&1; then
	(cd "$tmp" && grep " $asset\$" checksums.txt | sha256sum -c - >/dev/null)
elif command -v shasum >/dev/null 2>&1; then
	(cd "$tmp" && grep " $asset\$" checksums.txt | shasum -a 256 -c - >/dev/null)
else
	echo "redis-top: no sha256sum or shasum, skipping checksum check" >&2
fi

chmod +x "$tmp/$asset"
mkdir -p "$BIN_DIR" 2>/dev/null || true
sudo=
if [ ! -w "$BIN_DIR" ] && [ "$(id -u)" -ne 0 ]; then
	sudo=sudo
fi
$sudo mkdir -p "$BIN_DIR"
$sudo mv "$tmp/$asset" "$BIN_DIR/redis-top"

echo "Installed $BIN_DIR/redis-top. Run: redis-top"
