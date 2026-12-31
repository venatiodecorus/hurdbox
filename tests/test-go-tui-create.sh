#!/usr/bin/env bash
# Reproduce TUI cell creation from a linked worktree without HURDBOX_ROOT.
set -euo pipefail
cd "$(dirname "$0")/.."
box="$PWD/bin/hurdbox"
scratch=$(mktemp -d /tmp/opencode/hurdbox-tui-create.XXXXXX)
export SCRATCH="$scratch" HURDBOX_CONFIG="$scratch/config"
workspace="$scratch/workspace"
mkdir -p "$workspace"
cleanup() {
  rc=$?
  for cell in $("$box" sandbox list 2>/dev/null); do "$box" sandbox down "$cell" >/dev/null 2>&1 || true; done
  "$box" daemon stop --force >/dev/null 2>&1 || true
  if (( rc == 0 )); then rm -rf "$scratch"; else echo "tui create scratch kept at $scratch" >&2; fi
  exit "$rc"
}
trap cleanup EXIT

python3 - "$box" "$workspace" <<'PY'
import os, pty, select, sys, time, glob, json
box, workspace = sys.argv[1:]
pid, fd = pty.fork()
if pid == 0:
    env = dict(os.environ)
    for key in ("HURDBOX_ROOT", "HURDKIT", "HURD", "SUBHURD", "OVERLAYFS"):
        env.pop(key, None)
    os.chdir(workspace)
    os.execve(box, [box, "tui"], env)
out = bytearray()
status = None
created = False
removed = False
deadline = time.time() + 240
while time.time() < deadline:
    ready, _, _ = select.select([fd], [], [], 0.25)
    if ready:
        try:
            data = os.read(fd, 8192)
        except OSError:
            break
        if not data:
            break
        out.extend(data)
        text = out.decode("utf-8", "replace")
        if b"No cells" in out and not created:
            os.write(fd, b"c")
            time.sleep(0.2)
            os.write(fd, b"\t" * 7)
            os.write(fd, b"\r")  # enter on the last field submits the form
            created = True
        cell_dirs = glob.glob(os.path.join(os.environ["SCRATCH"], "state", "cells", "*"))
        ready_cell = False
        for cell_dir in cell_dirs:
            try:
                with open(os.path.join(cell_dir, "meta.json")) as f:
                    meta = json.load(f)
                    ready_cell = (meta.get("state") == "ready" and meta.get("agent") == "pi") or ready_cell
            except (OSError, json.JSONDecodeError):
                pass
        if created and not removed and ready_cell:
            os.write(fd, b"d")
            removed = True
        elif removed and not cell_dirs:
            os.write(fd, b"q")
    try:
        got, current_status = os.waitpid(pid, os.WNOHANG)
    except ChildProcessError:
        status = 0
        break
    if got == pid:
        status = current_status
        break
if status is None:
    try:
        _, status = os.waitpid(pid, 0)
    except ChildProcessError:
        status = 0
text = out.decode("utf-8", "replace")
if status != 0 or not created or not removed or b"No cells" not in out:
    print(text)
    raise SystemExit(f"TUI create failed: status={status}, created={created}, removed={removed}")
if b"No such file or directory" in out or b"worktrees/hurdkit" in out:
    print(text)
    raise SystemExit("worktree sibling path regression remains")
print("GO_TUI_CREATE_TEST_OK")
PY
