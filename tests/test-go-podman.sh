#!/usr/bin/env bash
# Go daemon Podman integration: same-path workspace, tmpfs /tmp, TTY, cleanup.
set -euo pipefail
cd "$(dirname "$0")/.."
box="$PWD/bin/hurdbox-go"
scratch=$(mktemp -d /tmp/opencode/hurdbox-go-podman-test.XXXXXX)
export SCRATCH="$scratch" HURDBOX_CONFIG="$scratch/config" HURDBOX_ROOT="${HURDBOX_ROOT:-/home/tony/dev/irc/hurdbox}"
export HURDBOX_PROXY_POLICY=allow-all
workspace="$scratch/workspace with space"
mkdir -p "$workspace"
printf 'host-before\n' >"$workspace/host-file"

cleanup() {
  rc=$?
  "$box" sandbox down demo >/dev/null 2>&1 || true
  "$box" daemon stop --force >/dev/null 2>&1 || true
  if (( rc == 0 )); then
    rm -rf "$scratch"
  else
    echo "go podman test scratch kept at $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

[[ -x "$box" ]] || { echo "build $box first (make build)" >&2; exit 1; }
timeout 600 "$box" sandbox up demo "$workspace" "$workspace" --backend podman
cell="$scratch/state/cells/demo"
[[ -d "$cell" ]]
"$box" sandbox status demo --json | grep -F '"backend": "podman"' >/dev/null
ws_q=$(printf '%q' "$workspace")
timeout 60 "$box" sandbox run demo "set -e
  test -d /tmp
  grep -q ' /tmp tmpfs ' /proc/mounts
  test \"\$(cat $ws_q/host-file)\" = host-before
  printf 'guest-write\n' > $ws_q/guest-file
  echo PODMAN_RUN_OK"
grep -Fx guest-write "$workspace/guest-file" >/dev/null
printf 'host-after\n' >"$workspace/host-file"
timeout 60 "$box" sandbox run demo "cat $ws_q/host-file" | grep -Fx host-after >/dev/null

python3 - "$box" "$workspace" <<'PY'
import os, pty, select, sys, time
box, workspace = sys.argv[1:]
pid, fd = pty.fork()
if pid == 0:
    os.execve(box, [box, "sandbox", "enter", "demo"], os.environ)
out = b""
sent = False
status = None
deadline = time.time() + 45
while time.time() < deadline:
    ready, _, _ = select.select([fd], [], [], 0.5)
    if ready:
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
        got, status = os.waitpid(pid, os.WNOHANG)
    except ChildProcessError:
        status = 0
        break
    if got == pid:
        break
if status is None:
    _, status = os.waitpid(pid, 0)
try:
    while True:
        ready, _, _ = select.select([fd], [], [], 0.2)
        if not ready:
            break
        data = os.read(fd, 4096)
        if not data:
            break
        out += data
except OSError:
    pass
sys.stdout.buffer.write(out)
if status != 0 or b"ENTER_MARK_OK" not in out or workspace.encode() not in out:
    print(f"\nenter failed: status={status}", file=sys.stderr)
    sys.exit(1)
PY

"$box" sandbox list | grep -Fx demo >/dev/null
timeout 120 "$box" sandbox down demo
[[ ! -e "$cell" ]]
[[ -z "$("$box" sandbox list)" ]]
printf 'GO_PODMAN_TEST_OK\n'
