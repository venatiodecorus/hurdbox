#!/usr/bin/env bash
# Integration check: hurdbox <agent> mounts the workspace at the same path,
# loads agent env/config/masks, routes dummy keys through the host proxy, and
# tears the cell and VM down when the agent exits.
set -euo pipefail
cd "$(dirname "$0")/.."
unset NO_PROXY no_proxy ALL_PROXY all_proxy

repo=$PWD
box="$repo/bin/hurdbox"
scratch=$(mktemp -d /tmp/opencode/hurdbox-agent-test.XXXXXX)
export SCRATCH="$scratch" VM_NAME=agent-check HURDBOX_PROXY_UPSTREAM_SCHEME=http
export HURDBOX_PROXY_POLICY=default-allowlist
export HURDBOX_PROXY_CONFIG="$scratch/proxy-config"
export HURDBOX_AGENTS_DIR="$scratch/agents"
mkdir -p "$HURDBOX_PROXY_CONFIG" "$HURDBOX_AGENTS_DIR"
workspace="$scratch/workspace with space"
mkdir -p "$workspace"
printf 'host-before\n' >"$workspace/host-file"

secret='fixture-provider-token-only'
printf '127.0.0.1=%s\n' "$secret" >"$HURDBOX_PROXY_CONFIG/secrets"
chmod 600 "$HURDBOX_PROXY_CONFIG/secrets"
printf 'allow 127.0.0.1\n' >"$HURDBOX_PROXY_CONFIG/policy"

cat >"$HURDBOX_AGENTS_DIR/fixture.sh" <<'EOF'
AGENT_CMD=(/bin/bash)
AGENT_ENV=(
  HURDBOX_FIXTURE_ENV=from-definition
  HURDBOX_FIXTURE_CONFIG=/tmp/hurdbox-fixture-config
)
AGENT_MASKS=(/etc/motd)
AGENT_PRELUDE='
mkdir -p "$HURDBOX_FIXTURE_CONFIG"
printf "%s\n" "$HURDBOX_PROXY_URL" > "$HURDBOX_FIXTURE_CONFIG/proxy-url"
'
EOF

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])'
}
port=$(free_port)
python3 tests/dummy_upstream.py --listen "127.0.0.1:$port" &
upstream_pid=$!
for ((attempt=0; attempt<30; attempt++)); do
  curl --noproxy '*' -fsS --max-time 1 "http://127.0.0.1:$port/echo" >/dev/null 2>&1 && break
  sleep 0.1
done
curl --noproxy '*' -fsS --max-time 1 "http://127.0.0.1:$port/echo" >/dev/null

cleanup() {
  rc=$?
  for cell in "$scratch"/overlay-sandboxes/agent-fixture-*; do
    [[ -d "$cell" ]] && timeout 120 "$box" sandbox down "${cell##*/}" >/dev/null 2>&1 || true
  done
  kill "$upstream_pid" 2>/dev/null || true
  wait "$upstream_pid" 2>/dev/null || true
  rm -f "$HURDBOX_PROXY_CONFIG/secrets"
  if (( rc == 0 )); then
    rm -rf "$scratch"
  else
    echo "agent test scratch kept at $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

relays_before=$(find /tmp/opencode -maxdepth 1 -name 'hurdbox-relay.*' 2>/dev/null | wc -l)
fixture_script='
set -eu
expected_ws=$1; port=$2
test "$PWD" = "$expected_ws"
test "$HURDBOX_FIXTURE_ENV" = from-definition
test "$HURDBOX_PROXY_URL" = "$(cat "$HURDBOX_FIXTURE_CONFIG/proxy-url")"
test "$(stat -c %s /etc/motd)" = 0
test "$OPENAI_API_KEY" = dummy
test "$OPENAI_BASE_URL" = "$HURDBOX_PROXY_URL/api.openai.com/v1"
test "$ANTHROPIC_API_KEY" = dummy
test "$ANTHROPIC_BASE_URL" = "$HURDBOX_PROXY_URL/api.anthropic.com"
test "$(cat host-file)" = host-before
printf "guest-agent-write\n" > agent-file
curl --noproxy "*" -fsS --max-time 7 -H "Authorization: Bearer client-dummy" \
  "$HURDBOX_PROXY_URL/127.0.0.1:$port/echo"
echo
echo FIXTURE_AGENT_OK
exit 37
'
rc=0
out=$(cd "$workspace" && timeout 345 "$box" fixture -c "$fixture_script" fixture "$workspace" "$port" \
  < /dev/null 2>"$scratch/agent.err") || rc=$?
printf 'AGENT_RC=%s\n' "$rc"
if (( rc != 37 )); then
  cat "$scratch/agent.err" >&2
fi
test "$rc" = 37
grep -Fx 'FIXTURE_AGENT_OK' <<<"$out" >/dev/null
grep -F '"Authorization": "Bearer [REDACTED]"' <<<"$out" >/dev/null
if grep -F -e "$secret" -e client-dummy <<<"$out"; then
  echo 'agent output contained a credential' >&2
  exit 1
fi
grep -Fx guest-agent-write "$workspace/agent-file" >/dev/null

relays_after=$(find /tmp/opencode -maxdepth 1 -name 'hurdbox-relay.*' 2>/dev/null | wc -l)
test "$relays_after" = "$relays_before"
test ! -e "$scratch/agent-check/vm.pid"
test ! -e "$scratch/agent-check/vm.monitor.sock"
test ! -e "$scratch/agent-check/vm.snapshot.qcow2"
for cell in "$scratch"/overlay-sandboxes/agent-fixture-*; do
  test ! -e "$cell"
done
printf 'AGENT_LAUNCH_TEST_OK\n'
