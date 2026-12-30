#!/usr/bin/env bash
# Podman backend CLI lifecycle check: same CLI up/status/list/run/enter/down,
# persisted backend selection, same-path workspace under /tmp (with a space),
# tmpfs /tmp, immediate workspace write-back and TTY enter.
set -euo pipefail
cd "$(dirname "$0")/.."
unset NO_PROXY no_proxy ALL_PROXY all_proxy
unset HURDBOX_CELL HURDBOX_PROXY_CONFIG HURDBOX_PROXY_POLICY HURDBOX_PROXY_POLICY_FILE \
  HURDBOX_MASK_FILE HURDBOX_PRE_CELL_HOOK HURDBOX_STAGE_DIR || true

repo=$PWD
box="$repo/bin/hurdbox"
name=clicheck
vm_name=podman-cli-check
scratch=$(mktemp -d /tmp/opencode/hurdbox-podman-cli.XXXXXX)
export SCRATCH="$scratch" VM_NAME="$vm_name"
workspace="$scratch/workspace with space"
mkdir -p "$workspace"
printf 'host-before\n' >"$workspace/host-file"
cell="$scratch/overlay-sandboxes/$name"

cleanup() {
  rc=$?
  if [[ -d "$cell" ]]; then
    env -u HURDBOX_CELL timeout 120 "$box" sandbox down "$name" >/dev/null 2>&1 || \
      HURDBOX_CELL=podman timeout 120 "$box" sandbox down "$name" >/dev/null 2>&1 || true
  fi
  if (( rc == 0 )); then
    rm -rf "$scratch"
  else
    echo "podman CLI test scratch kept at $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

HURDBOX_CELL=podman timeout 345 "$box" sandbox up "$name" "$workspace" "$workspace"

status=$(env -u HURDBOX_CELL timeout 20 "$box" sandbox status "$name")
printf 'STATUS=%s\n' "$status"
grep -F "$name" <<<"$status" >/dev/null
grep -F running <<<"$status" >/dev/null
env -u HURDBOX_CELL timeout 20 "$box" sandbox list | grep -Fx "$name" >/dev/null

ws_q=$(printf '%q' "$workspace")
env -u HURDBOX_CELL timeout 30 "$box" sandbox run "$name" \
  "set -e
   test -d /tmp
   grep -q ' /tmp tmpfs ' /proc/mounts
   test \"\$(cat $ws_q/host-file)\" = host-before
   printf 'guest-write\\n' > $ws_q/guest-file"
grep -Fx guest-write "$workspace/guest-file" >/dev/null

printf 'host-after\n' >"$workspace/host-file"
out=$(env -u HURDBOX_CELL timeout 30 "$box" sandbox run "$name" \
  "cat $ws_q/host-file")
grep -Fx host-after <<<"$out" >/dev/null

python3 - "$box" "$name" "$workspace" "$scratch" "$vm_name" <<'PY'
import os, pty, select, sys, time

box, name, workspace, scratch, vm_name = sys.argv[1:]
env = dict(os.environ, SCRATCH=scratch, VM_NAME=vm_name)
env.pop("HURDBOX_CELL", None)
pid, fd = pty.fork()
if pid == 0:
    os.execve(box, [box, "sandbox", "enter", name], env)
out = b""
sent = False
deadline = time.time() + 30
status = None
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.5)
    if r:
        try:
            data = os.read(fd, 4096)
        except OSError:
            break
        if not data:
            break
        out += data
        if not sent and (b"#" in out or b"$" in out):
            os.write(fd, b"echo ENTER_MARK_OK; pwd; exit\n")
            sent = True
    try:
        wpid, status = os.waitpid(pid, os.WNOHANG)
    except ChildProcessError:
        status = -1
        break
    if wpid == pid:
        break
if status is None:
    try:
        _, status = os.waitpid(pid, 0)
    except ChildProcessError:
        status = -1
try:
    while True:
        r, _, _ = select.select([fd], [], [], 0.2)
        if not r:
            break
        data = os.read(fd, 4096)
        if not data:
            break
        out += data
except OSError:
    pass
sys.stdout.buffer.write(out)
if status != 0:
    print(f"\nenter pty status={status}", file=sys.stderr)
    sys.exit(1)
if b"ENTER_MARK_OK" not in out or workspace.encode() not in out:
    print("\nenter output missing marker or workspace path", file=sys.stderr)
    sys.exit(1)
PY

relay_dir=$(cat "$cell/relays")
test -d "$relay_dir"
env -u HURDBOX_CELL timeout 100 "$box" sandbox down "$name"
test ! -e "$cell"
test ! -e "$relay_dir"
test ! -e "$scratch/$vm_name/vm.pid"
test ! -e "$scratch/$vm_name/vm.monitor.sock"
test ! -e "$scratch/$vm_name/vm.snapshot.qcow2"
if env -u HURDBOX_CELL timeout 20 "$box" sandbox list | grep -Fx "$name" >/dev/null; then
  echo "cell still listed after down" >&2
  exit 1
fi
printf 'SANDBOX_PODMAN_CLI_TEST_OK\n'
