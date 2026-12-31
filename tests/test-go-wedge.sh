#!/usr/bin/env bash
# Go daemon keepalive and teardown after a frozen cell VM.
set -euo pipefail
cd "$(dirname "$0")/.."
box="$PWD/bin/hurdbox-go"
backend=${HURDBOX_CELL:-subhurd}
scratch=$(mktemp -d "/tmp/opencode/hurdbox-go-wedge-${backend}.XXXXXX")
export SCRATCH="$scratch" HURDBOX_CONFIG="$scratch/config" HURDBOX_ROOT="${HURDBOX_ROOT:-/home/tony/dev/irc/hurdbox}" HURDBOX_PROXY_POLICY=allow-all
mkdir -p "$scratch/workspace"
cleanup() {
  rc=$?
  if [[ -f "$scratch/state/vms/hb-demo/vm.pid" ]]; then kill -CONT "$(cat "$scratch/state/vms/hb-demo/vm.pid")" 2>/dev/null || true; fi
  "$box" sandbox down demo >/dev/null 2>&1 || true
  "$box" daemon stop --force >/dev/null 2>&1 || true
  if (( rc == 0 )); then rm -rf "$scratch"; else echo "wedge scratch kept at $scratch" >&2; fi
  exit "$rc"
}
trap cleanup EXIT
"$box" sandbox up demo "$scratch/workspace" --backend "$backend"
cell="$scratch/state/cells/demo"
qpid=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["vm"]["pid"])' "$cell/meta.json")
timeout 120 "$box" sandbox run demo 'touch /workspace/wedge-started; sleep 300' >"$scratch/run.out" 2>"$scratch/run.err" &
run_pid=$!
for _ in $(seq 1 200); do [[ -e "$scratch/workspace/wedge-started" ]] && break; sleep 0.1; done
[[ -e "$scratch/workspace/wedge-started" ]]
kill -STOP "$qpid"
t0=$(date +%s)
set +e
wait "$run_pid"
run_rc=$?
set -e
elapsed=$(( $(date +%s) - t0 ))
printf 'WEDGE_RUN_RC=%s ELAPSED=%ss\n' "$run_rc" "$elapsed"
[[ "$run_rc" != 0 && "$run_rc" != 124 && "$elapsed" -lt 65 ]]
out=$(timeout 120 "$box" sandbox down demo)
grep -F 'sandbox: down (demo)' <<<"$out" >/dev/null
[[ ! -e "$cell" ]]
[[ ! -e "$scratch/state/relays/demo" ]]
[[ ! -e "$scratch/state/vms/hb-demo/vm.pid" ]]
printf 'GO_WEDGE_TEST_OK backend=%s\n' "$backend"
