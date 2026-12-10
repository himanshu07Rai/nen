#!/usr/bin/env bash
# End-to-end story on a Linux host as root. Assumes `make build` already ran.
set -euo pipefail

BIN=${BIN:-./bin/nen}
ROOTFS=${ROOTFS:-/var/lib/nen/rootfs/alpine}
ID=${ID:-demo-oom}

$BIN doctor

if ! curl -sf localhost:7070/v1/health >/dev/null; then
  echo "starting daemon..."
  $BIN daemon -no-llm &
  sleep 1
fi

$BIN rm "$ID" >/dev/null 2>&1 || true
$BIN create -id "$ID" -rootfs "$ROOTFS" -mem 4194304 -- /bin/sh -c 'echo ready; while :; do :; done'
$BIN start "$ID"
echo "sampling for 8s..."
sleep 8

echo
echo "=== ps ==="
$BIN ps
echo
echo "=== findings ==="
$BIN findings "$ID"
echo
echo "=== ask ==="
$BIN ask -c "$ID" "why is $ID unhealthy?"
echo
echo "=== pending actions ==="
$BIN actions
echo
echo "Approve one with: $BIN approve <id>"
