#!/bin/sh
# aux-setup — prepare the aux disk as one ext2 filesystem mounted at /aux.
#
# All guest state (the root template + cell stores + scripts/keys/logs) lives
# there; the motherhurd root fs is a throwaway overlay. Store files are built
# with ext2fs -s (synchronous io-path writes) and copied with dd + sync + an
# aux fs cycle — the discipline that keeps nested stores coherent
# (results/cell-2026-12-23.md, ancillary #23).
# Idempotent: mounts the fs if it is not up; reformats only when told to.
set -e
REFORMAT="${1:-}"
if [ "$REFORMAT" = "reformat" ]; then
  settrans -g -f /aux 2>/dev/null || true
  mke2fs -F /dev/wd1
fi
fsysopts /aux >/dev/null 2>&1 || {
  mkdir -p /aux
  settrans -ca /aux /hurd/ext2fs /dev/wd1 >/dev/null 2>&1 </dev/null
}
mkdir -p /aux/hurdbox
echo AUX-READY
