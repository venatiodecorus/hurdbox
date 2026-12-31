#!/bin/sh
# Stage Crush into the booted throwaway VM before cell startup.
set -eu
repo_root=${HURDBOX_ROOT:-$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)}
if [ "$HURDBOX_BACKEND" = podman ]; then
  crush_bin=${HURDBOX_CRUSH_LINUX_BIN:-${HURDBOX_CRUSH_BIN:-/usr/bin/crush}}
  if [ ! -f "$crush_bin" ] || [ ! -x "$crush_bin" ]; then
    echo "agent crush: binary not found or not executable at $crush_bin" >&2
    exit 1
  fi
  "$HURDBOX_VM_HELPER" put "$crush_bin" /tmp/hurdbox-crush.bin
  "$HURDBOX_VM_HELPER" run 'set -e
    mkdir -p /opt/hurdbox/agents/crush/bin
    mv /tmp/hurdbox-crush.bin /opt/hurdbox/agents/crush/bin/crush
    chmod 0755 /opt/hurdbox/agents/crush/bin/crush
    test -x /opt/hurdbox/agents/crush/bin/crush'
  exit 0
fi
crush_bin=${HURDBOX_CRUSH_BIN:-${CRUSH:-$repo_root/../crush-hurd}/build/crush-hurd}
if [ ! -f "$crush_bin" ] || [ ! -x "$crush_bin" ]; then
  echo "agent crush: Hurd Crush binary not found at $crush_bin" >&2
  exit 1
fi
"$HURDBOX_VM_HELPER" put "$crush_bin" /tmp/hurdbox-crush.bin
"$HURDBOX_VM_HELPER" run 'set -e
  mkdir -p /opt/hurdbox/agents/crush/bin
  mv /tmp/hurdbox-crush.bin /opt/hurdbox/agents/crush/bin/crush-hurd
  chmod 0755 /opt/hurdbox/agents/crush/bin/crush-hurd
  /opt/hurdbox/agents/crush/bin/crush-hurd --version'
