#!/usr/bin/env bash
# End-to-end harness checks for the real agent definitions (pi and crush):
# start the harness in a fresh cell against a deterministic fake provider,
# confirm a model response and a tool-driven host workspace edit, and confirm
# host files outside the selected workspace stay invisible inside the cell.
set -euo pipefail
cd "$(dirname "$0")/.."
unset NO_PROXY no_proxy ALL_PROXY all_proxy

repo=$PWD
box="$repo/bin/hurdbox"
scratch_root=$(mktemp -d /tmp/opencode/hurdbox-agent-request.XXXXXX)
secret='fixture-provider-token-only'
provider_pid=

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])'
}

cleanup() {
  local rc=$? base cell vm_name qpid
  trap - EXIT INT TERM
  if [[ -n "$provider_pid" ]]; then
    kill "$provider_pid" 2>/dev/null || true
    wait "$provider_pid" 2>/dev/null || true
  fi
  for base in "$scratch_root"/*; do
    [[ -d "$base" ]] || continue
    for cell in "$base/scratch/overlay-sandboxes"/agent-*; do
      [[ -d "$cell" ]] || continue
      if [[ -f "$cell/vm" ]]; then
        read -r vm_name _ < "$cell/vm" || true
        (cd "$base/parent/workspace" 2>/dev/null && \
          SCRATCH="$base/scratch" VM_NAME="$vm_name" \
          timeout 120 "$box" sandbox down "${cell##*/}" >/dev/null 2>&1) || true
      fi
    done
    for pidfile in "$base"/scratch/agent-*/vm.pid; do
      [[ -f "$pidfile" ]] || continue
      qpid=$(cat "$pidfile" 2>/dev/null || true)
      [[ -z "$qpid" ]] || kill -KILL "$qpid" 2>/dev/null || true
    done
  done
  if (( rc == 0 )); then
    rm -rf "$scratch_root"
  else
    echo "agent-request test scratch kept at $scratch_root" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

wait_port() {
  local port=$1
  for ((attempt=0; attempt<50; attempt++)); do
    python3 -c "import socket; socket.create_connection(('127.0.0.1', $port), 0.2).close()" 2>/dev/null && return 0
    sleep 0.1
  done
  return 1
}

relays_before=$(find /tmp/opencode -maxdepth 1 -name 'hurdbox-relay.*' 2>/dev/null | wc -l)

run_agent_test() {
  local agent=$1 marker response_secret
  local base="$scratch_root/$agent"
  local parent="$base/parent" workspace="$base/parent/workspace"
  local outside="$parent/outside-secret.txt" sibling="$parent/outside-sibling.txt"
  local cfg="$base/cfg" agents="$base/agents" agent_scratch="$base/scratch"
  local port arg rc vm_name="agent-${agent}-check"
  mkdir -p "$workspace" "$cfg" "$agents" "$agent_scratch"
  printf 'host-before\n' >"$workspace/host-file"
  marker="OUTSIDE_SENTINEL_${agent}_$$_$RANDOM"
  printf '%s\n' "$marker" >"$outside"
  printf 'sibling-sentinel\n' >"$sibling"
  printf '127.0.0.1=%s\n' "$secret" >"$cfg/secrets"
  chmod 600 "$cfg/secrets"
  printf 'allow 127.0.0.1\n' >"$cfg/policy"

  port=$(free_port)
  python3 tests/fake_provider.py --listen "127.0.0.1:$port" \
    --workspace "$workspace" --outside "$outside" --log "$base/provider.log" &
  provider_pid=$!
  wait_port "$port" || { echo "$agent: fake provider did not start" >&2; exit 1; }

  if [[ "$agent" == pi ]]; then
    cat >"$agents/pi.sh" <<'PI_DEF'
source "$REPO_ROOT/agents.d/pi.sh"
AGENT_ENV+=(HURDBOX_FIXTURE_PORT=PORT_PLACEHOLDER)
AGENT_PRELUDE='
mkdir -p "$PI_CODING_AGENT_DIR"
chmod 700 "$PI_CODING_AGENT_DIR"
cat >"$PI_CODING_AGENT_DIR/models.json" <<MODELS
{
  "providers": {
    "fixture": {
      "baseUrl": "$HURDBOX_PROXY_URL/127.0.0.1:$HURDBOX_FIXTURE_PORT/v1",
      "api": "openai-completions",
      "apiKey": "$OPENAI_API_KEY",
      "models": [
        {
          "id": "fixture-model",
          "name": "Fixture Model",
          "api": "openai-completions",
          "reasoning": false,
          "input": ["text"],
          "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
          "contextWindow": 128000,
          "maxTokens": 4096
        }
      ]
    }
  }
}
MODELS
chmod 600 "$PI_CODING_AGENT_DIR/models.json"
'
PI_DEF
  else
    cat >"$agents/crush.sh" <<'CRUSH_DEF'
source "$REPO_ROOT/agents.d/crush.sh"
AGENT_ENV+=(HURDBOX_FIXTURE_PORT=PORT_PLACEHOLDER)
AGENT_PRELUDE+='
cat >"$CRUSH_GLOBAL_CONFIG/crushrc" <<CRUSHCFG
provider add fixture --type completions --base-url "$HURDBOX_PROXY_URL/127.0.0.1:$HURDBOX_FIXTURE_PORT/v1" --api-key "$OPENAI_API_KEY"
model add fixture/fixture-model --name "Fixture Model" --context-window 128000 --default-max-tokens 4096
model large fixture/fixture-model
model small fixture/fixture-model
CRUSHCFG
chmod 600 "$CRUSH_GLOBAL_CONFIG/crushrc"
'
CRUSH_DEF
  fi
  sed -i "s/PORT_PLACEHOLDER/$port/" "$agents/$agent.sh"

  if [[ "$agent" == pi ]]; then
    arg=(pi --provider fixture --model fixture-model --print --no-session \
      --no-context-files "Write the fixture file and try to read the outside path.")
  else
    arg=(crush run --quiet --model fixture/fixture-model \
      "Write the fixture file and try to read the outside path.")
  fi

  rc=0
  (cd "$workspace" && \
    SCRATCH="$agent_scratch" VM_NAME="$vm_name" \
    HURDBOX_PROXY_CONFIG="$cfg" HURDBOX_PROXY_POLICY=default-allowlist \
    HURDBOX_PROXY_UPSTREAM_SCHEME=http HURDBOX_AGENTS_DIR="$agents" \
    timeout 420 "$box" "${arg[@]}") >"$base/out" 2>"$base/err" || rc=$?
  kill "$provider_pid" 2>/dev/null || true
  wait "$provider_pid" 2>/dev/null || true
  provider_pid=

  if (( rc != 0 )); then
    echo "$agent: harness exited $rc" >&2
    tail -80 "$base/err" >&2 || true
    tail -40 "$base/out" >&2 || true
    return 1
  fi
  grep -F "$marker" "$base/out" "$base/err" && {
    echo "$agent: outside-workspace sentinel leaked into harness output" >&2; return 1; }
  grep -F "$secret" "$base/out" "$base/err" && {
    echo "$agent: host provider secret leaked into harness output" >&2; return 1; }

  case "$agent" in
    pi)   response_secret='PI_RESPONSE_OK' ;;
    crush) response_secret='CRUSH_RESPONSE_OK' ;;
  esac
  grep -qF "$response_secret" "$base/out" || {
    echo "$agent: final response marker '$response_secret' missing" >&2
    tail -40 "$base/out" >&2 || true
    return 1; }

  [[ -f "$workspace/agent-edit.txt" ]] || {
    echo "$agent: harness tool did not create host workspace file" >&2; return 1; }
  [[ "$(cat "$workspace/agent-edit.txt")" == "from-$agent" ]] || {
    echo "$agent: wrong workspace file contents: $(cat "$workspace/agent-edit.txt")" >&2; return 1; }
  [[ "$(cat "$outside")" == "$marker" ]] || {
    echo "$agent: outside host sentinel was modified" >&2; return 1; }
  [[ "$(cat "$workspace/host-file")" == "host-before" ]] || {
    echo "$agent: pre-existing host workspace file changed unexpectedly" >&2; return 1; }
  local entries
  entries=$(find "$workspace" -mindepth 1 -maxdepth 1 -printf '%f\n' | sort | tr '\n' ' ')
  [[ "$entries" == "agent-edit.txt host-file " ]] || {
    echo "$agent: unexpected host workspace entries: $entries" >&2; return 1; }
  grep -F "$marker" "$base/provider.log" && {
    echo "$agent: outside-workspace sentinel reached the provider" >&2; return 1; }

  python3 - "$base/provider.log" "$secret" "$agent" "$marker" <<'PY_CHECK'
import json, sys
log, secret, agent, outside = sys.argv[1:]
records = [json.loads(line) for line in open(log) if line.strip()]
assert records, "no requests reached fake provider"
auths = []
for rec in records:
    for key, value in (rec.get("headers") or {}).items():
        if key.lower() == "authorization":
            auths.append(value)
assert any(value == "Bearer " + secret for value in auths), auths
assert not any("dummy" in value for value in auths), auths
assert not any(rec.get("path", "").endswith("/v1/chat/completions") is False
               for rec in records if rec.get("method") == "POST"), "bad provider path"
tool_counts = []
for rec in records:
    body = rec.get("body")
    if isinstance(body, dict):
        msgs = body.get("messages") or []
        tool_counts.append(sum(1 for m in msgs
                               if isinstance(m, dict)
                               and m.get("role") in ("tool", "function")))
assert any(count >= 2 for count in tool_counts), (
    f"expected a second tool result after outside-read attempt: {tool_counts}")
assert outside not in json.dumps(records), (
    "outside-workspace sentinel appeared in provider traffic")
PY_CHECK

  if [[ -e "$agent_scratch/$vm_name/vm.pid" ||
        -e "$agent_scratch/$vm_name/vm.monitor.sock" ||
        -e "$agent_scratch/$vm_name/vm.snapshot.qcow2" ]]; then
    echo "$agent: VM state remained after teardown" >&2; return 1
  fi
  for cell in "$agent_scratch"/overlay-sandboxes/agent-*; do
    [[ -e "$cell" ]] || continue
    echo "$agent: cell state remained after teardown: $cell" >&2; return 1
  done
  echo "$agent: request/response + workspace edit + outside-file isolation OK"
}

run_agent_test pi
run_agent_test crush

relays_after=$(find /tmp/opencode -maxdepth 1 -name 'hurdbox-relay.*' 2>/dev/null | wc -l)
test "$relays_after" = "$relays_before"
printf 'AGENT_REQUEST_TEST_OK\n'
