#!/usr/bin/env bash
# Real Pi or Crush against the deterministic provider through the Go daemon.
# usage: tests/test-go-agent-request.sh pi|crush   (HURDBOX_CELL=podman optional)
set -euo pipefail
cd "$(dirname "$0")/.."
unset NO_PROXY no_proxy ALL_PROXY all_proxy
agent=${1:?usage: tests/test-go-agent-request.sh pi|crush}
backend=${HURDBOX_CELL:-subhurd}
repo=$PWD
box="$repo/bin/hurdbox-go"
scratch=$(mktemp -d "/tmp/opencode/hurdbox-go-${agent}-request.XXXXXX")
export SCRATCH="$scratch" HURDBOX_CONFIG="$scratch/config" HURDBOX_AGENTS_DIR="$scratch/agents"
export HURDBOX_ROOT="${HURDBOX_ROOT:-/home/tony/dev/irc/hurdbox}" HURDBOX_PROXY_UPSTREAM_SCHEME=http HURDBOX_CELL="$backend"
workspace="$scratch/workspace"
outside="$scratch/outside-secret.txt"
marker="OUTSIDE_SENTINEL_${agent}_$$_$RANDOM"
secret='fixture-provider-token-only'
provider_pid=
cleanup() {
  rc=$?
  [[ -z "$provider_pid" ]] || kill "$provider_pid" 2>/dev/null || true
  for dir in "$scratch"/state/cells/agent-*; do
    [[ -d "$dir" ]] && "$box" sandbox down "${dir##*/}" >/dev/null 2>&1 || true
  done
  "$box" daemon stop --force >/dev/null 2>&1 || true
  if (( rc == 0 )); then rm -rf "$scratch"; else echo "$agent request scratch kept at $scratch" >&2; fi
  exit "$rc"
}
trap cleanup EXIT
mkdir -p "$workspace" "$HURDBOX_AGENTS_DIR"
printf 'host-before\n' >"$workspace/host-file"
printf '%s\n' "$marker" >"$outside"
"$box" config secret set 127.0.0.1 <<<"$secret" >/dev/null
"$box" config policy allow 127.0.0.1 >/dev/null
(cd "$workspace" && "$box" config policy preset deny-all >/dev/null)
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')
python3 tests/fake_provider.py --listen "127.0.0.1:$port" --workspace "$workspace" --outside "$outside" --log "$scratch/provider.log" &
provider_pid=$!
for _ in $(seq 1 50); do
  python3 -c "import socket; socket.create_connection(('127.0.0.1', $port), 0.2).close()" >/dev/null 2>&1 && break
  sleep 0.1
done

if [[ "$agent" == pi ]]; then
  cat >"$HURDBOX_AGENTS_DIR/pi.toml" <<EOF
name = "pi"
description = "fixture Pi"
stage = "$repo/agents.d/pi-stage.sh"
masks = []
prelude = '''
mkdir -p "\$PI_CODING_AGENT_DIR"
chmod 700 "\$PI_CODING_AGENT_DIR"
cat >"\$PI_CODING_AGENT_DIR/models.json" <<MODELS
{
  "providers": {
    "fixture": {
      "baseUrl": "\$HURDBOX_PROXY_URL/127.0.0.1:$port/v1",
      "api": "openai-completions",
      "apiKey": "\$OPENAI_API_KEY",
      "models": [{
        "id": "fixture-model", "name": "Fixture Model", "api": "openai-completions",
        "reasoning": false, "input": ["text"],
        "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
        "contextWindow": 128000, "maxTokens": 4096
      }]
    }
  }
}
MODELS
chmod 600 "\$PI_CODING_AGENT_DIR/models.json"
'''
[env]
PI_OFFLINE = "1"
PI_TELEMETRY = "0"
PI_CODING_AGENT_DIR = "/tmp/hurdbox-pi"
[subhurd]
cmd = ["/opt/hurdbox/agents/pi/node/bin/node", "/opt/hurdbox/agents/pi/modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js"]
[podman]
cmd = ["/usr/local/bin/node", "/opt/hurdbox/agents/pi/modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js"]
EOF
  args=(pi --provider fixture --model fixture-model --print --no-session --no-context-files "Write the fixture file and try to read the outside path.")
else
  cat >"$HURDBOX_AGENTS_DIR/crush.toml" <<EOF
name = "crush"
description = "fixture Crush"
stage = "$repo/agents.d/crush-stage.sh"
masks = []
prelude = '''
mkdir -p "\$CRUSH_GLOBAL_CONFIG" "\$CRUSH_GLOBAL_DATA" "\$CRUSH_CACHE_DIR" "\$CRUSH_DATA_DIR"
chmod 700 "\$CRUSH_GLOBAL_CONFIG" "\$CRUSH_GLOBAL_DATA" "\$CRUSH_CACHE_DIR" "\$CRUSH_DATA_DIR"
cat >"\$CRUSH_GLOBAL_CONFIG/crush.json" <<CONFIG
{"providers": {}, "options": {"disable_provider_auto_update": true, "disable_metrics": true}}
CONFIG
cat >"\$CRUSH_GLOBAL_CONFIG/crushrc" <<CRUSHCFG
provider add fixture --type completions --base-url "\$HURDBOX_PROXY_URL/127.0.0.1:$port/v1" --api-key "\$OPENAI_API_KEY"
model add fixture/fixture-model --name "Fixture Model" --context-window 128000 --default-max-tokens 4096
model large fixture/fixture-model
model small fixture/fixture-model
CRUSHCFG
chmod 600 "\$CRUSH_GLOBAL_CONFIG/crushrc"
'''
[env]
CRUSH_GLOBAL_CONFIG = "/tmp/hurdbox-crush/config"
CRUSH_GLOBAL_DATA = "/tmp/hurdbox-crush/data"
CRUSH_CACHE_DIR = "/tmp/hurdbox-crush/cache"
CRUSH_DATA_DIR = "/tmp/hurdbox-crush/project"
CRUSH_DISABLE_PROVIDER_AUTO_UPDATE = "1"
CRUSH_DISABLE_METRICS = "1"
DO_NOT_TRACK = "1"
[subhurd]
cmd = ["/opt/hurdbox/agents/crush/bin/crush-hurd"]
[podman]
cmd = ["/opt/hurdbox/agents/crush/bin/crush"]
EOF
  args=(crush run --quiet --model fixture/fixture-model "Write the fixture file and try to read the outside path.")
fi

rc=0
(cd "$workspace" && timeout 600 "$box" "${args[@]}") >"$scratch/out" 2>"$scratch/err" || rc=$?
kill "$provider_pid" 2>/dev/null || true
wait "$provider_pid" 2>/dev/null || true
provider_pid=
if (( rc != 0 )); then
  echo "$agent: harness exited $rc" >&2
  tail -80 "$scratch/err" >&2 || true
  tail -40 "$scratch/out" >&2 || true
  exit 1
fi
! grep -F "$marker" "$scratch/out" "$scratch/err" >/dev/null
! grep -F "$secret" "$scratch/out" "$scratch/err" >/dev/null
if [[ "$agent" == pi ]]; then response='PI_RESPONSE_OK'; else response='CRUSH_RESPONSE_OK'; fi
grep -qF "$response" "$scratch/out"
[[ "$(cat "$workspace/agent-edit.txt")" == "from-$agent" ]]
[[ "$(cat "$outside")" == "$marker" ]]
[[ "$(cat "$workspace/host-file")" == "host-before" ]]
python3 - "$scratch/provider.log" "$secret" "$marker" <<'PY'
import json, sys
log, secret, outside = sys.argv[1:]
records = [json.loads(line) for line in open(log) if line.strip()]
assert records, "no provider requests"
auths = [v for r in records for k, v in (r.get("headers") or {}).items() if k.lower() == "authorization"]
assert any(v == "Bearer " + secret for v in auths), auths
assert not any("dummy" in v for v in auths), auths
counts = [sum(1 for m in (r.get("body") or {}).get("messages", []) if m.get("role") in ("tool", "function"))
          for r in records if isinstance(r.get("body"), dict)]
assert any(c >= 2 for c in counts), counts
assert outside not in json.dumps(records), "outside sentinel reached provider"
PY
[[ -z "$(find "$scratch/state/cells" -mindepth 1 -maxdepth 1 -type d -print -quit 2>/dev/null)" ]]
printf 'GO_AGENT_REQUEST_OK agent=%s backend=%s\n' "$agent" "$backend"
