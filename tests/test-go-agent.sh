#!/usr/bin/env bash
# Go agent fixture integration: prelude/env/masks/proxy/exit and reattach.
set -euo pipefail
cd "$(dirname "$0")/.."
unset NO_PROXY no_proxy ALL_PROXY all_proxy
box="$PWD/bin/hurdbox-go"
scratch=$(mktemp -d /tmp/opencode/hurdbox-go-agent-test.XXXXXX)
export SCRATCH="$scratch" HURDBOX_CONFIG="$scratch/config" HURDBOX_ROOT="${HURDBOX_ROOT:-/home/tony/dev/irc/hurdbox}"
export HURDBOX_AGENTS_DIR="$scratch/agents" HURDBOX_PROXY_UPSTREAM_SCHEME=http
mkdir -p "$HURDBOX_CONFIG" "$HURDBOX_AGENTS_DIR" "$scratch/workspace"
workspace="$scratch/workspace"
printf 'host-before\n' >"$workspace/host-file"

cleanup() {
  rc=$?
  for dir in "$scratch"/state/cells/agent-*; do
    [[ -d "$dir" ]] && "$box" sandbox down "${dir##*/}" >/dev/null 2>&1 || true
  done
  [[ -z "${upstream_pid:-}" ]] || kill "$upstream_pid" 2>/dev/null || true
  "$box" daemon stop --force >/dev/null 2>&1 || true
  if (( rc == 0 )); then
    rm -rf "$scratch"
  else
    echo "go agent test scratch kept at $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

cat >"$HURDBOX_AGENTS_DIR/fixture.toml" <<'EOF'
name = "fixture"
description = "integration fixture"
masks = ["/etc/motd"]
prelude = '''
mkdir -p "$HURDBOX_FIXTURE_CONFIG"
printf "%s\n" "$HURDBOX_PROXY_URL" > "$HURDBOX_FIXTURE_CONFIG/proxy-url"
'''

[env]
HURDBOX_FIXTURE_ENV = "from-definition"
HURDBOX_FIXTURE_CONFIG = "/tmp/hurdbox-fixture-config"

[subhurd]
cmd = ["/bin/bash"]

[podman]
cmd = ["/bin/bash"]
EOF

"$box" config secret set 127.0.0.1 <<<'fixture-provider-token-only' >/dev/null
"$box" config policy allow 127.0.0.1 >/dev/null
(cd "$workspace" && "$box" config policy preset deny-all >/dev/null)
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')
python3 tests/dummy_upstream.py --listen "127.0.0.1:$port" &
upstream_pid=$!
for _ in $(seq 1 50); do
  curl --noproxy '*' -fsS --max-time 1 "http://127.0.0.1:$port/echo" >/dev/null 2>&1 && break
  sleep 0.1
done
curl --noproxy '*' -fsS "http://127.0.0.1:$port/echo" >/dev/null

script='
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
out=$(cd "$workspace" && timeout 600 "$box" fixture -c "$script" fixture "$workspace" "$port" </dev/null 2>"$scratch/agent.err") || rc=$?
[[ "$rc" == 37 ]] || { cat "$scratch/agent.err" >&2; exit 1; }
grep -F FIXTURE_AGENT_OK <<<"$out" >/dev/null
grep -F '"Authorization": "Bearer [REDACTED]"' <<<"$out" >/dev/null
! grep -F -e fixture-provider-token-only -e client-dummy <<<"$out" >/dev/null
grep -Fx guest-agent-write "$workspace/agent-file" >/dev/null
"$box" agent list | grep -F fixture >/dev/null

# Killing the attached CLI detaches but does not kill the agent or its cell.
"$box" agent run --workspace "$workspace" fixture -c 'echo DETACH_START; sleep 12; echo DETACH_DONE' >"$scratch/first.out" 2>"$scratch/first.err" &
client_pid=$!
for _ in $(seq 1 1200); do
  grep -q DETACH_START "$scratch/first.out" 2>/dev/null && break
  sleep 0.1
done
grep -q DETACH_START "$scratch/first.out"
run_id=$("$box" agent runs --json | python3 -c 'import json,sys; runs=json.load(sys.stdin)["runs"]; print([r["id"] for r in runs if r["state"] == "running"][-1])')
cell_id=$("$box" agent runs --json | python3 -c 'import json,sys; runs=json.load(sys.stdin)["runs"]; print([r["cell_id"] for r in runs if r["state"] == "running"][-1])')
kill -KILL "$client_pid"
wait "$client_pid" 2>/dev/null || true
sleep 1
"$box" agent attach "$run_id" >"$scratch/reattach.out" 2>"$scratch/reattach.err"
grep -q DETACH_START "$scratch/reattach.out"
grep -q DETACH_DONE "$scratch/reattach.out"
for _ in $(seq 1 100); do
  [[ ! -d "$scratch/state/cells/$cell_id" ]] && break
  sleep 0.1
done
[[ ! -d "$scratch/state/cells/$cell_id" ]]
"$box" agent runs --json | python3 -c 'import json,sys; runs=json.load(sys.stdin)["runs"]; assert any(r["state"] == "exited" and r["exit_code"] == 0 for r in runs), runs'
printf 'GO_AGENT_FIXTURE_TEST_OK\n'
