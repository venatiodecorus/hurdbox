#!/usr/bin/env bash
# Integration check: a frozen sandbox VM makes sandbox run return on SSH
# keepalive and lets sandbox down discard the VM and its state cleanly.
set -euo pipefail
cd "$(dirname "$0")/.."
unset NO_PROXY no_proxy ALL_PROXY all_proxy

repo=$PWD
box="$repo/bin/hurdbox"
name=wedgecheck
vm_name=wedge-check
scratch=$(mktemp -d /tmp/opencode/hurdbox-wedge.XXXXXX)
export SCRATCH="$scratch" VM_NAME="$vm_name"
unset HURDBOX_PROXY_CONFIG HURDBOX_PROXY_POLICY_FILE HURDBOX_PROXY_POLICY || true
mkdir -p "$scratch/workspace"
cell="$scratch/overlay-sandboxes/$name"

cleanup() {
  rc=$?
  if [[ -f "$scratch/$vm_name/vm.pid" ]]; then
    qpid=$(cat "$scratch/$vm_name/vm.pid" 2>/dev/null || true)
    [[ -z "$qpid" ]] || kill -CONT "$qpid" 2>/dev/null || true
  fi
  if [[ -d "$cell" ]]; then
    timeout 120 "$box" sandbox down "$name" >/dev/null 2>&1 || true
  fi
  if [[ -f "$scratch/$vm_name/vm.pid" ]]; then
    kill -KILL "$(cat "$scratch/$vm_name/vm.pid")" 2>/dev/null || true
  fi
  if (( rc == 0 )); then
    rm -rf "$scratch"
  else
    echo "wedge test scratch kept at $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

timeout 345 "$box" sandbox up "$name" "$scratch/workspace"
qpid=$(cat "$scratch/$vm_name/vm.pid")
p9_pid=$(awk '{print $1}' "$cell/9p.pid")
relay_dir=$(cat "$cell/relays")
marker="$scratch/workspace/wedge-started"

timeout 75 "$box" sandbox run "$name" "touch /workspace/wedge-started; sleep 300" \
  >"$scratch/run.out" 2>"$scratch/run.err" &
run_pid=$!
for _ in $(seq 1 150); do
  [[ -e "$marker" ]] && break
  sleep 0.1
done
test -e "$marker"

kill -STOP "$qpid"
t0=$(date +%s)
set +e
wait "$run_pid"
run_rc=$?
set -e
run_elapsed=$(( $(date +%s) - t0 ))
printf 'WEDGE_RUN_RC=%s ELAPSED=%ss\n' "$run_rc" "$run_elapsed"
sed 's/^/  /' "$scratch/run.err"
test "$run_rc" != 0
test "$run_rc" != 124
test "$run_elapsed" -lt 65

t0=$(date +%s)
out=$(timeout 100 "$box" sandbox down "$name" 2>"$scratch/down.err")
down_elapsed=$(( $(date +%s) - t0 ))
printf 'WEDGE_DOWN_ELAPSED=%ss STDOUT=<%s>\n' "$down_elapsed" "$out"
sed 's/^/  /' "$scratch/down.err"
grep -F "VM for $name is not responding; discarding its state" "$scratch/down.err" >/dev/null
grep -F "sandbox: down ($name)" <<<"$out" >/dev/null
test ! -e "$cell"
test ! -e "$relay_dir"
test ! -e "$scratch/$vm_name/vm.pid"
test ! -e "$scratch/$vm_name/vm.monitor.sock"
test ! -e "$scratch/$vm_name/vm.snapshot.qcow2"
for pid in "$p9_pid" "$qpid"; do
  if [[ -r "/proc/$pid/stat" ]]; then
    test "$(awk '{print $3}' "/proc/$pid/stat")" = Z
  fi
done
if pgrep -af "$relay_dir" >/dev/null; then
  echo "relay process survived: $(pgrep -af "$relay_dir")" >&2
  exit 1
fi
printf 'SANDBOX_WEDGE_TEST_OK\n'
