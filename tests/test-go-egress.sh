#!/usr/bin/env bash
# Go restricted-egress and proxy policy gate (subhurd or HURDBOX_CELL=podman).
set -euo pipefail
cd "$(dirname "$0")/.."
unset NO_PROXY no_proxy ALL_PROXY all_proxy
box="$PWD/bin/hurdbox-go"
backend=${HURDBOX_CELL:-subhurd}
scratch=$(mktemp -d "/tmp/opencode/hurdbox-go-egress-${backend}.XXXXXX")
export SCRATCH="$scratch" HURDBOX_CONFIG="$scratch/config" HURDBOX_ROOT="${HURDBOX_ROOT:-/home/tony/dev/irc/hurdbox}" HURDBOX_PROXY_UPSTREAM_SCHEME=http
mkdir -p "$scratch/workspace"
printf 'outside-workspace-sentinel\n' >"$scratch/outside-host-secret"
secret='fixture-provider-token-only'
upstream_pid= blocked_pid=
cleanup() {
  rc=$?
  "$box" sandbox down demo >/dev/null 2>&1 || true
  "$box" sandbox down rejected >/dev/null 2>&1 || true
  "$box" daemon stop --force >/dev/null 2>&1 || true
  [[ -z "$upstream_pid" ]] || kill "$upstream_pid" 2>/dev/null || true
  [[ -z "$blocked_pid" ]] || kill "$blocked_pid" 2>/dev/null || true
  if (( rc == 0 )); then rm -rf "$scratch"; else echo "egress scratch kept at $scratch" >&2; fi
  exit "$rc"
}
trap cleanup EXIT
"$box" config secret set 127.0.0.1 <<<"$secret" >/dev/null
"$box" config policy deny 127.0.0.1 >/dev/null
printf 'allow 127.0.0.1\n' >"$scratch/cell-policy"
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')
blocked_port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')
python3 tests/dummy_upstream.py --listen "127.0.0.1:$port" & upstream_pid=$!
python3 tests/dummy_upstream.py --listen "127.0.0.1:$blocked_port" & blocked_pid=$!
for _ in $(seq 1 50); do
  curl --noproxy '*' -fsS --max-time 1 "http://127.0.0.1:$port/echo" >/dev/null 2>&1 &&
    curl --noproxy '*' -fsS --max-time 1 "http://127.0.0.1:$blocked_port/echo" >/dev/null 2>&1 && break
  sleep 0.1
done
"$box" sandbox up demo "$scratch/workspace" --backend "$backend" --policy-file "$scratch/cell-policy"
cell="$scratch/state/cells/demo"
qpid=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["vm"]["pid"])' "$cell/meta.json")
cmdline=$(tr '\0' '\n' <"/proc/$qpid/cmdline")
grep -Fx 'netdev.net0.restrict=on' <<<"$cmdline" >/dev/null
grep -Fx 'netdev.net0.ipv6=off' <<<"$cmdline" >/dev/null
grep -E '^netdev\.net0\.guestfwd=tcp:10\.0\.2\.2:[0-9]+-cmd:.*/(9p|proxy)$' <<<"$cmdline" >/dev/null
printf 'host-before\n' >"$scratch/workspace/host-file"
outside_q=$(printf '%q' "$scratch/outside-host-secret")
timeout 40 "$box" sandbox run demo "set -e; test \"\$(cat /workspace/host-file)\" = host-before; test ! -e $outside_q; printf 'guest-write\n' > /workspace/guest-file"
grep -Fx guest-write "$scratch/workspace/guest-file" >/dev/null
rc=0
blocked=$(timeout 30 "$box" sandbox run demo "curl --noproxy '*' -sS --max-time 5 -w 'HTTP=%{http_code}' http://10.0.2.2:$blocked_port/echo" 2>"$scratch/blocked.err") || rc=$?
[[ "$blocked" == HTTP=000 && ( "$rc" == 7 || "$rc" == 28 ) ]]
proxy_port=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["proxy"]["host_port"])' "$cell/meta.json")
out=$(timeout 40 "$box" sandbox run demo "set -eu; test \"\$HURDBOX_PROXY_URL\" = http://10.0.2.2:$proxy_port; curl --noproxy '*' -fsS --max-time 7 -H 'Authorization: Bearer client-dummy' \"\$HURDBOX_PROXY_URL/127.0.0.1:$port/echo\"")
grep -F '"Authorization": "Bearer [REDACTED]"' <<<"$out" >/dev/null
! grep -F -e "$secret" -e client-dummy <<<"$out" >/dev/null
denied=$(timeout 40 "$box" sandbox run demo 'curl --noproxy "*" -sS --max-time 7 -o /dev/null -w "%{http_code}" "$HURDBOX_PROXY_URL/notallowed.test/echo"')
[[ "$denied" == 403 ]]
grep -E 'ALLOW GET 127\.0\.0\.1 /echo -> 200 .*cred=yes' "$cell/logs/proxy.log" >/dev/null
grep -E 'DENY GET notallowed\.test /echo -> 403 .*cred=no' "$cell/logs/proxy.log" >/dev/null
printf 'allow 127.0.0.1\n' >"$scratch/workspace/bad-policy"
set +e
"$box" sandbox up rejected "$scratch/workspace" --backend "$backend" --policy-file "$scratch/workspace/bad-policy" >"$scratch/rejected.out" 2>&1
rc=$?
set -e
[[ "$rc" != 0 ]]
grep -F 'per-cell policy file must be outside the shared workspace' "$scratch/rejected.out" >/dev/null
[[ ! -e "$scratch/state/cells/rejected" ]]
timeout 120 "$box" sandbox down demo
[[ ! -e "$cell" ]]
[[ ! -e "$scratch/state/relays/demo" ]]
[[ ! -e "$scratch/state/vms/hb-demo/vm.pid" ]]
printf 'GO_EGRESS_TEST_OK backend=%s\n' "$backend"
