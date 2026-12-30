#!/usr/bin/env bash
# Crush coding agent running on the native GNU/Hurd static port
# (../crush-hurd, github.com/venatiodecorus/crush-hurd).
# The binary is staged into the throwaway VM before the cell boots.
if [[ "${HURDBOX_CELL:-subhurd}" == podman ]]; then
  AGENT_CMD=(/opt/hurdbox/agents/crush/bin/crush)
else
  AGENT_CMD=(/opt/hurdbox/agents/crush/bin/crush-hurd)
fi
AGENT_ENV=(
  CRUSH_GLOBAL_CONFIG=/tmp/hurdbox-crush/config
  CRUSH_GLOBAL_DATA=/tmp/hurdbox-crush/data
  CRUSH_CACHE_DIR=/tmp/hurdbox-crush/cache
  CRUSH_DATA_DIR=/tmp/hurdbox-crush/project
  CRUSH_DISABLE_PROVIDER_AUTO_UPDATE=1
  CRUSH_DISABLE_METRICS=1
  DO_NOT_TRACK=1
)
AGENT_MASKS=()
AGENT_PRELUDE='
mkdir -p "$CRUSH_GLOBAL_CONFIG" "$CRUSH_GLOBAL_DATA" "$CRUSH_CACHE_DIR" "$CRUSH_DATA_DIR"
chmod 700 "$CRUSH_GLOBAL_CONFIG" "$CRUSH_GLOBAL_DATA" "$CRUSH_CACHE_DIR" "$CRUSH_DATA_DIR"
cat >"$CRUSH_GLOBAL_CONFIG/crush.json" <<CONFIG
{
  "providers": {
    "openai": {
      "base_url": "$HURDBOX_PROXY_URL/api.openai.com/v1",
      "api_key": "$OPENAI_API_KEY"
    },
    "anthropic": {
      "base_url": "$HURDBOX_PROXY_URL/api.anthropic.com",
      "api_key": "$ANTHROPIC_API_KEY"
    }
  },
  "options": {
    "disable_provider_auto_update": true,
    "disable_metrics": true
  }
}
CONFIG
chmod 600 "$CRUSH_GLOBAL_CONFIG/crush.json"
'

agent_stage() {
  local vm=$1 tmp=$2 crush_bin bin_name=hurd
  if [[ "${HURDBOX_CELL:-subhurd}" == podman ]]; then
    crush_bin=${HURDBOX_CRUSH_LINUX_BIN:-${HURDBOX_CRUSH_BIN:-/usr/bin/crush}}
    [[ -f "$crush_bin" && -x "$crush_bin" ]] || {
      echo "agent crush: Linux Crush binary not found at $crush_bin (set HURDBOX_CRUSH_LINUX_BIN)" >&2
      return 1
    }
    echo "agent crush: staging Linux Crush binary for the container image" >&2
    timeout 240 "$vm" put "$crush_bin" /tmp/hurdbox-crush.bin </dev/null
    timeout 180 "$vm" run 'set -e
      mkdir -p /opt/hurdbox/agents/crush/bin
      mv /tmp/hurdbox-crush.bin /opt/hurdbox/agents/crush/bin/crush
      chmod 0755 /opt/hurdbox/agents/crush/bin/crush
      test -x /opt/hurdbox/agents/crush/bin/crush' </dev/null
    return
  fi
  crush_bin=${HURDBOX_CRUSH_BIN:-${CRUSH:-$REPO_ROOT/../crush-hurd}/build/crush-hurd}
  [[ -f "$crush_bin" && -x "$crush_bin" ]] || {
    echo "agent crush: Hurd Crush binary not found at $crush_bin (set HURDBOX_CRUSH_BIN or CRUSH)" >&2
    return 1
  }
  echo "agent crush: staging Hurd Crush binary" >&2
  timeout 240 "$vm" put "$crush_bin" /tmp/hurdbox-crush.bin </dev/null
  timeout 180 "$vm" run 'set -e
    mkdir -p /opt/hurdbox/agents/crush/bin
    mv /tmp/hurdbox-crush.bin /opt/hurdbox/agents/crush/bin/crush-hurd
    chmod 0755 /opt/hurdbox/agents/crush/bin/crush-hurd
    /opt/hurdbox/agents/crush/bin/crush-hurd --version' </dev/null
}
