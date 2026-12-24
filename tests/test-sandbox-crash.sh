#!/usr/bin/env bash
# Integration check: if a sandbox VM dies, sandbox down still removes the
# saved cell, relay, VM state and services instead of hanging or refusing.
set -euo pipefail
cd "$(dirname "$0")/.."
unset NO_PROXY no_proxy ALL_PROXY all_proxy

repo=$PWD
box="$repo/bin/hurdbox"
name=crashcheck
vm_name=crash-check
scratch=$(mktemp -d /tmp/opencode/hurdbox-crash.XXXXXX)
export SCRATCH="$scratch" VM_NAME="$vm_name"
unset HURDBOX_PROXY_CONFIG HURDBOX_PROXY_POLICY_FILE HURDBOX_PROXY_POLICY || true
mkdir -p "$scratch/workspace"
cell="$scratch/overlay-sandboxes/$name"

cleanup() {
  rc=$?
  if [[ -d "$cell" ]]; then
    timeout 120 "$box" sandbox down "$name" >/dev/null 2>&1 || true
  fi
  if [[ -f "$scratch/$vm_name/vm.pid" ]]; then
    kill -KILL "$(cat "$scratch/$vm_name/vm.pid")" 2>/dev/null || true
  fi
  if (( rc == 0 )); then
    rm -rf "$scratch"
  else
    echo "crash test scratch kept at $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

timeout 345 "$box" sandbox up "$name" "$scratch/workspace"
qpid=$(cat "$scratch/$vm_name/vm.pid")
p9_pid=$(awk '{print $1}' "$cell/9p.pid")
relay_dir=$(cat "$cell/relays")
test -d "$relay_dir"
test -d "$cell"

kill -KILL "$qpid"
for _ in $(seq 1 50); do
  kill -0 "$qpid" 2>/dev/null || break
  sleep 0.1
done
! kill -0 "$qpid" 2>/dev/null

rc=0
out=$(timeout 100 "$box" sandbox down "$name" 2>"$scratch/down.err") || rc=$?
printf 'CRASH_DOWN_RC=%s STDOUT=<%s>\\n' "$rc" "$out"
sed 's/^/  /' "$scratch/down.err"
test "$rc" = 0
grep -F "VM for $name is not running; discarding its state" "$scratch/down.err" >/dev/null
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
printf 'SANDBOX_CRASH_TEST_OK\n'
