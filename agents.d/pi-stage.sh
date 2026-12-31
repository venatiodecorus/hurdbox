#!/bin/sh
# Stage the Pi runtime into the booted throwaway VM before cell startup.
set -eu
repo_root=${HURDBOX_ROOT:-$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)}
tmp=$HURDBOX_STAGE_DIR
if [ -n "${HURDBOX_PI_MODULES:-}" ]; then
  pi_root=$HURDBOX_PI_MODULES
else
  agent_root=${HURDBOX_PI_AGENT_DIR:-$HOME/.pi/agent}
  read -r ver <"$agent_root/install/current-version"
  pi_root="$agent_root/install/releases/$ver/node_modules"
fi
if [ ! -f "$pi_root/@earendil-works/pi-coding-agent/dist/bundle/cli.js" ]; then
  echo "agent pi: Pi bundle not found under $pi_root" >&2
  exit 1
fi
(cd "$pi_root" && find . -mindepth 1 -maxdepth 1 -printf '%P\n' | tar -czf "$tmp/pi-modules.tgz" -T -)
if [ "$HURDBOX_BACKEND" = podman ]; then
  "$HURDBOX_VM_HELPER" put "$tmp/pi-modules.tgz" /tmp/hurdbox-pi.tgz
  "$HURDBOX_VM_HELPER" run 'set -e
    mkdir -p /opt/hurdbox/agents/pi/modules
    rm -rf /opt/hurdbox/agents/pi/modules/*
    tar -C /opt/hurdbox/agents/pi/modules -xzf /tmp/hurdbox-pi.tgz
    rm -f /tmp/hurdbox-pi.tgz
    test -f /opt/hurdbox/agents/pi/modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js'
  exit 0
fi
node_tar=${HURDBOX_NODE_HURD_TARBALL:-}
if [ -z "$node_tar" ]; then
  node_tar=$(find "$repo_root/../node-hurd/dist" -maxdepth 1 -name 'node-*-hurd-x64.tar.gz' -printf '%T@ %p\n' 2>/dev/null | sort -nr | head -1 | cut -d' ' -f2-)
fi
if [ -z "$node_tar" ] || [ ! -f "$node_tar" ]; then
  echo "agent pi: Hurd Node.js tarball not found (set HURDBOX_NODE_HURD_TARBALL)" >&2
  exit 1
fi
"$HURDBOX_VM_HELPER" put "$node_tar" /tmp/hurdbox-node.tar.gz
"$HURDBOX_VM_HELPER" put "$tmp/pi-modules.tgz" /tmp/hurdbox-pi.tgz
"$HURDBOX_VM_HELPER" run 'set -e
  mkdir -p /opt/hurdbox/agents/pi/node /opt/hurdbox/agents/pi/modules
  tar -C /opt/hurdbox/agents/pi/node --strip-components=1 -xzf /tmp/hurdbox-node.tar.gz
  tar -C /opt/hurdbox/agents/pi/modules -xzf /tmp/hurdbox-pi.tgz
  rm -f /tmp/hurdbox-node.tar.gz /tmp/hurdbox-pi.tgz
  /opt/hurdbox/agents/pi/node/bin/node --version'
