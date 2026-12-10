#!/usr/bin/env bash
# Downloads and extracts an Alpine minirootfs once into $NEN_ROOT/rootfs/alpine.
set -euo pipefail

NEN_ROOT="${NEN_ROOT:-/var/lib/nen}"
ALPINE_VER="${ALPINE_VER:-3.20}" # minor series: 3.20 -> /alpine/v3.20/
ARCH="${ARCH:-$(uname -m)}"
case "$ARCH" in
  x86_64)  A=x86_64  ;;
  aarch64|arm64) A=aarch64 ;;
  *) echo "unsupported arch: $ARCH" >&2; exit 1 ;;
esac

BASE="https://dl-cdn.alpinelinux.org/alpine/v${ALPINE_VER}/releases/${A}"
DEST="$NEN_ROOT/rootfs/alpine"

if [ -x "$DEST/bin/sh" ]; then
  echo "rootfs already present: $DEST"
  exit 0
fi

# Pick the newest point release the mirror actually publishes; fall back to .0.
TARBALL=$(curl -fsSL "$BASE/" \
  | grep -o "alpine-minirootfs-${ALPINE_VER}\.[0-9]*-${A}\.tar\.gz" \
  | sort -uV | tail -1) || true
TARBALL="${TARBALL:-alpine-minirootfs-${ALPINE_VER}.0-${A}.tar.gz}"

tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT

echo "fetching $BASE/$TARBALL"
curl -fsSL "$BASE/$TARBALL" -o "$tmp"
tar -tzf "$tmp" >/dev/null # verify the archive before touching DEST
mkdir -p "$DEST"
tar -xzf "$tmp" -C "$DEST"
echo "rootfs ready: $DEST"
