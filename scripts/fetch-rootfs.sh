#!/usr/bin/env bash
# Downloads and extracts an Alpine minirootfs once into $NEN_ROOT/rootfs/alpine.
set -euo pipefail

NEN_ROOT="${NEN_ROOT:-/var/lib/nen}"
ALPINE_VER="${ALPINE_VER:-3.20}"
ARCH="${ARCH:-$(uname -m)}"
case "$ARCH" in
  x86_64)  A=x86_64  ;;
  aarch64|arm64) A=aarch64 ;;
  *) echo "unsupported arch: $ARCH" >&2; exit 1 ;;
esac

DEST="$NEN_ROOT/rootfs/alpine"
if [ -x "$DEST/bin/sh" ]; then
  echo "rootfs already present: $DEST"
  exit 0
fi

URL="https://dl-cdn.alpinelinux.org/alpine/v${ALPINE_VER%.*}/releases/${A}/alpine-minirootfs-${ALPINE_VER}.0-${A}.tar.gz"
mkdir -p "$DEST"
echo "fetching $URL"
curl -fsSL "$URL" | tar -xz -C "$DEST"
echo "rootfs ready: $DEST"
