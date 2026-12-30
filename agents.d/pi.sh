#!/usr/bin/env bash
# Pi coding agent running on the Hurd Node.js port (../node-hurd) for subhurd
# cells, or on the preloaded Linux node runtimes in the Podman cell image.
# Runtime files are staged into the throwaway VM and read-only inside the cell.
if [[ "${HURDBOX_CELL:-subhurd}" == podman ]]; then
  AGENT_CMD=(
    /usr/local/bin/node
    /opt/hurdbox/agents/pi/modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js
  )
else
  AGENT_CMD=(
    /opt/hurdbox/agents/pi/node/bin/node
    /opt/hurdbox/agents/pi/modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js
  )
fi
AGENT_ENV=(
  PI_OFFLINE=1
  PI_TELEMETRY=0
  PI_CODING_AGENT_DIR=/tmp/hurdbox-pi
)
AGENT_MASKS=()
AGENT_PRELUDE='
mkdir -p "$PI_CODING_AGENT_DIR"
chmod 700 "$PI_CODING_AGENT_DIR"
cat >"$PI_CODING_AGENT_DIR/models.json" <<MODELS
{
  "providers": {
    "openai": { "baseUrl": "$HURDBOX_PROXY_URL/api.openai.com/v1" },
    "anthropic": { "baseUrl": "$HURDBOX_PROXY_URL/api.anthropic.com" }
  }
}
MODELS
chmod 600 "$PI_CODING_AGENT_DIR/models.json"
'

agent_stage() {
  local vm=$1 tmp=$2 pi_root node_tar ver agent_root
  if [[ -n "${HURDBOX_PI_MODULES:-}" ]]; then
    pi_root=$HURDBOX_PI_MODULES
  else
    agent_root=${HURDBOX_PI_AGENT_DIR:-$HOME/.pi/agent}
    read -r ver <"$agent_root/install/current-version" || {
      echo "agent pi: cannot read Pi version from $agent_root/install/current-version" >&2
      return 1
    }
    pi_root="$agent_root/install/releases/$ver/node_modules"
  fi
  [[ -f "$pi_root/@earendil-works/pi-coding-agent/dist/bundle/cli.js" ]] || {
    echo "agent pi: Pi bundle not found under $pi_root" >&2
    return 1
  }
  (cd "$pi_root" && find . -mindepth 1 -maxdepth 1 -printf '%P\n' |
    tar -czf "$tmp/pi-modules.tgz" -T -)
  if [[ "${HURDBOX_CELL:-subhurd}" == podman ]]; then
    echo "agent pi: staging Linux Pi modules for the container image" >&2
    timeout 120 "$vm" put "$tmp/pi-modules.tgz" /tmp/hurdbox-pi.tgz </dev/null
    timeout 180 "$vm" run 'set -e
      mkdir -p /opt/hurdbox/agents/pi/modules
      rm -rf /opt/hurdbox/agents/pi/modules/*
      tar -C /opt/hurdbox/agents/pi/modules -xzf /tmp/hurdbox-pi.tgz
      rm -f /tmp/hurdbox-pi.tgz
      test -f /opt/hurdbox/agents/pi/modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js' </dev/null
    return
  fi
  node_tar=${HURDBOX_NODE_HURD_TARBALL:-}
  if [[ -z "$node_tar" ]]; then
    node_tar=$(find "$REPO_ROOT/../node-hurd/dist" -maxdepth 1 \
      -name 'node-*-hurd-x64.tar.gz' -printf '%T@ %p\n' 2>/dev/null |
      sort -nr | head -1 | cut -d' ' -f2- || true)
  fi
  [[ -n "$node_tar" && -f "$node_tar" ]] || {
    echo "agent pi: Hurd Node.js tarball not found (set HURDBOX_NODE_HURD_TARBALL)" >&2
    return 1
  }
  echo "agent pi: staging Hurd Node.js and Pi runtime" >&2
  timeout 120 "$vm" put "$node_tar" /tmp/hurdbox-node.tar.gz </dev/null
  timeout 120 "$vm" put "$tmp/pi-modules.tgz" /tmp/hurdbox-pi.tgz </dev/null
  timeout 180 "$vm" run 'set -e
    mkdir -p /opt/hurdbox/agents/pi/node /opt/hurdbox/agents/pi/modules
    tar -C /opt/hurdbox/agents/pi/node --strip-components=1 -xzf /tmp/hurdbox-node.tar.gz
    tar -C /opt/hurdbox/agents/pi/modules -xzf /tmp/hurdbox-pi.tgz
    rm -f /tmp/hurdbox-node.tar.gz /tmp/hurdbox-pi.tgz
    /opt/hurdbox/agents/pi/node/bin/node --version' </dev/null
}
