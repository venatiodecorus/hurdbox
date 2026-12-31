#!/usr/bin/env bash
# Integration check: a CLI sandbox can reach only its workspace and proxy,
# while a separate host fixture stays unreachable directly from the guest.
set -euo pipefail
cd "$(dirname "$0")/.."
unset NO_PROXY no_proxy ALL_PROXY all_proxy

repo=$PWD
box="$repo/bin/hurdbox"
name=clicheck
vm_name=egress-check
scratch=$(mktemp -d /tmp/opencode/hurdbox-egress.XXXXXX)
export SCRATCH="$scratch" VM_NAME="$vm_name" HURDBOX_PROXY_UPSTREAM_SCHEME=http
export HURDBOX_PROXY_CONFIG="$scratch/fixture-config"
mkdir -p "$HURDBOX_PROXY_CONFIG" "$scratch/workspace"
printf 'outside-workspace-sentinel\n' >"$scratch/outside-host-secret"

secret='fixture-provider-token-only'
printf '127.0.0.1=%s\n' "$secret" >"$HURDBOX_PROXY_CONFIG/secrets"
chmod 600 "$HURDBOX_PROXY_CONFIG/secrets"
printf 'deny 127.0.0.1\n' >"$HURDBOX_PROXY_CONFIG/policy"
printf 'allow 127.0.0.1\n' >"$scratch/cell-policy"
export HURDBOX_PROXY_POLICY_FILE="$scratch/cell-policy"

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])'
}
port=$(free_port)
blocked_port=$(free_port)
python3 tests/dummy_upstream.py --listen "127.0.0.1:$port" &
upstream_pid=$!
python3 tests/dummy_upstream.py --listen "127.0.0.1:$blocked_port" &
blocked_pid=$!
cell="$scratch/overlay-sandboxes/$name"

cleanup() {
  rc=$?
  if [[ -f "$cell/vm" ]]; then
    timeout 120 "$box" sandbox down "$name" >/dev/null 2>&1 || true
  fi
  kill "$upstream_pid" "$blocked_pid" 2>/dev/null || true
  wait "$upstream_pid" "$blocked_pid" 2>/dev/null || true
  rm -f "$HURDBOX_PROXY_CONFIG/secrets"
  if (( rc == 0 )); then
    rm -rf "$scratch"
  else
    echo "egress test scratch kept at $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

for ((attempt=0; attempt<30; attempt++)); do
  curl --noproxy '*' -fsS --max-time 1 "http://127.0.0.1:$port/echo" >/dev/null 2>&1 &&
    curl --noproxy '*' -fsS --max-time 1 "http://127.0.0.1:$blocked_port/echo" >/dev/null 2>&1 &&
    break
  sleep 0.1
done
curl --noproxy '*' -fsS --max-time 1 "http://127.0.0.1:$port/echo" >/dev/null
curl --noproxy '*' -fsS --max-time 1 "http://127.0.0.1:$blocked_port/echo" >/dev/null

timeout 345 "$box" sandbox up "$name" "$scratch/workspace"
qpid=$(cat "$scratch/$vm_name/vm.pid")
cmdline=$(tr '\0' '\n' < "/proc/$qpid/cmdline")
grep -Fx -- '-set' <<<"$cmdline" >/dev/null
grep -Fx 'netdev.net0.restrict=on' <<<"$cmdline" >/dev/null
grep -Fx 'netdev.net0.ipv6=off' <<<"$cmdline" >/dev/null
grep -E '^netdev\.net0\.guestfwd=tcp:10\.0\.2\.2:[0-9]+-cmd:/tmp/opencode/hurdbox-relay\.[[:alnum:]]{6}/(9p|proxy)$' \
  <<<"$cmdline" >/dev/null
relay_dir=$(cat "$cell/relays")
grep -F ' -N 127.0.0.1 ' "$relay_dir/9p" >/dev/null
grep -F ' -N 127.0.0.1 ' "$relay_dir/proxy" >/dev/null

printf 'host-before\n' >"$scratch/workspace/host-file"
outside_q=$(printf '%q' "$scratch/outside-host-secret")
timeout 25 "$box" sandbox run "$name" \
  "set -e; test \"\$(cat /workspace/host-file)\" = host-before; \
   test ! -e $outside_q; \
   printf \"guest-write\\n\" > /workspace/guest-file"
grep -Fx guest-write "$scratch/workspace/guest-file" >/dev/null

rc=0
blocked=$(timeout 15 "$box" sandbox run "$name" \
  "curl --noproxy '*' -sS --max-time 5 -w 'HTTP=%{http_code}' http://10.0.2.2:$blocked_port/echo" \
  2>"$scratch/blocked.err") || rc=$?
printf 'DIRECT_HOST_FIXTURE_RC=%s %s\n' "$rc" "$blocked"
sed 's/^/  /' "$scratch/blocked.err"
[[ "$blocked" == HTTP=000 && ( "$rc" == 7 || "$rc" == 28 ) ]]
curl --noproxy '*' -fsS --max-time 1 "http://127.0.0.1:$blocked_port/echo" >/dev/null

proxy_pid=$(awk '{print $1}' "$cell/proxy.pid")
proxy_port=$(cat "$cell/proxy-port")
out=$(timeout 25 "$box" sandbox run "$name" \
  "set -eu
  test \"\$HURDBOX_PROXY_URL\" = http://10.0.2.2:$proxy_port
  curl --noproxy '*' -fsS --max-time 7 -H 'Authorization: Bearer client-dummy' \
    \"\$HURDBOX_PROXY_URL/127.0.0.1:$port/echo\"")
grep -F '"Authorization": "Bearer [REDACTED]"' <<<"$out" >/dev/null
if grep -F -e "$secret" -e client-dummy <<<"$out"; then
  echo 'guest output contained a credential' >&2
  exit 1
fi
denied=$(timeout 25 "$box" sandbox run "$name" \
  'curl --noproxy "*" -sS --max-time 7 -o /dev/null -w "%{http_code}" "$HURDBOX_PROXY_URL/notallowed.test/echo"')
printf 'UNLISTED_HTTP_STATUS=%s\n' "$denied"
test "$denied" = 403
grep -E 'ALLOW GET 127\.0\.0\.1 /echo -> 200 .*cred=yes' "$cell/proxy.log" >/dev/null
grep -E 'DENY GET notallowed\.test /echo -> 403 .*cred=no' "$cell/proxy.log" >/dev/null

vm_port=$(awk '{print $2}' "$cell/vm")
p9_pid=$(awk '{print $1}' "$cell/9p.pid")
timeout 100 "$box" sandbox down "$name"
test ! -e "$cell"
test ! -e "$relay_dir"
test ! -e "$scratch/$vm_name/vm.pid"
test ! -e "$scratch/$vm_name/vm.monitor.sock"
test -z "$(ss -H -ltn "sport = :$proxy_port")"
test -z "$(ss -H -ltn "sport = :$vm_port")"
for pid in "$proxy_pid" "$p9_pid" "$qpid"; do
  if [[ -r "/proc/$pid/stat" ]]; then
    test "$(awk '{print $3}' "/proc/$pid/stat")" = Z
  fi
done

# A per-cell policy inside the shared workspace would let the guest allow itself.
printf 'allow 127.0.0.1\n' >"$scratch/workspace/bad-policy"
rc=0
HURDBOX_PROXY_POLICY_FILE="$scratch/workspace/bad-policy" \
  timeout 15 "$box" sandbox up "$name" "$scratch/workspace" \
  >"$scratch/bad-policy.out" 2>&1 || rc=$?
test "$rc" != 0
grep -F 'per-cell policy file must be outside the shared workspace' "$scratch/bad-policy.out" >/dev/null
test ! -e "$cell"
test ! -e "$scratch/$vm_name/vm.pid"
printf 'SANDBOX_EGRESS_TEST_OK\n'
