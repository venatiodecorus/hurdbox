#!/usr/bin/env bash
# Go daemon cleanup after a killed cell VM (subhurd or Podman via HURDBOX_CELL).
set -euo pipefail
cd "$(dirname "$0")/.."
box="$PWD/bin/hurdbox-go"
backend=${HURDBOX_CELL:-subhurd}
scratch=$(mktemp -d "/tmp/opencode/hurdbox-go-crash-${backend}.XXXXXX")
export SCRATCH="$scratch" HURDBOX_CONFIG="$scratch/config" HURDBOX_ROOT="${HURDBOX_ROOT:-/home/tony/dev/irc/hurdbox}" HURDBOX_PROXY_POLICY=allow-all
mkdir -p "$scratch/workspace"
cleanup() {
  rc=$?
  "$box" sandbox down demo >/dev/null 2>&1 || true
  "$box" daemon stop --force >/dev/null 2>&1 || true
  if (( rc == 0 )); then rm -rf "$scratch"; else echo "crash scratch kept at $scratch" >&2; fi
  exit "$rc"
}
trap cleanup EXIT
"$box" sandbox up demo "$scratch/workspace" --backend "$backend"
cell="$scratch/state/cells/demo"
qpid=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["vm"]["pid"])' "$cell/meta.json")
p9pid=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["ninep"]["pid"])' "$cell/meta.json")
kill -KILL "$qpid"
for _ in $(seq 1 50); do ! kill -0 "$qpid" 2>/dev/null && break; sleep 0.1; done
! kill -0 "$qpid" 2>/dev/null
out=$(timeout 120 "$box" sandbox down demo)
grep -F 'sandbox: down (demo)' <<<"$out" >/dev/null
[[ ! -e "$cell" ]]
[[ ! -e "$scratch/state/relays/demo" ]]
[[ ! -e "$scratch/state/vms/hb-demo/vm.pid" ]]
[[ ! -e "$scratch/state/vms/hb-demo/vm.snapshot.qcow2" ]]
if [[ -r "/proc/$p9pid/stat" ]]; then [[ "$(awk '{print $3}' "/proc/$p9pid/stat")" == Z ]]; fi
printf 'GO_CRASH_TEST_OK backend=%s\n' "$backend"
