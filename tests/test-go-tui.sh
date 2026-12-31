#!/usr/bin/env bash
# Real-binary Bubble Tea smoke test: render cells/agents/policy and quit cleanly.
set -euo pipefail
cd "$(dirname "$0")/.."
box="$PWD/bin/hurdbox-go"
scratch=$(mktemp -d /tmp/opencode/hurdbox-go-tui-test.XXXXXX)
export SCRATCH="$scratch" HURDBOX_CONFIG="$scratch/config" HURDBOX_ROOT="${HURDBOX_ROOT:-/home/tony/dev/irc/hurdbox}"
cleanup() {
  rc=$?
  "$box" daemon stop --force >/dev/null 2>&1 || true
  if (( rc == 0 )); then rm -rf "$scratch"; else echo "go tui test scratch kept at $scratch" >&2; fi
  exit "$rc"
}
trap cleanup EXIT

python3 - "$box" <<'PY'
import os, pty, select, sys, time
box = sys.argv[1]
pid, fd = pty.fork()
if pid == 0:
    os.execve(box, [box, "tui"], os.environ)
out = b""
deadline = time.time() + 15
sent_tabs = False
status = None
while time.time() < deadline:
    ready, _, _ = select.select([fd], [], [], 0.25)
    if ready:
        try:
            data = os.read(fd, 8192)
        except OSError:
            break
        if not data:
            break
        out += data
        if b"No cells" in out and not sent_tabs:
            os.write(fd, b"\t")
            time.sleep(0.2)
            os.write(fd, b"\t\t")
            time.sleep(0.2)
            os.write(fd, b"q")
            sent_tabs = True
    try:
        got, status = os.waitpid(pid, os.WNOHANG)
    except ChildProcessError:
        status = 0
        break
    if got == pid:
        break
if status is None:
    try:
        _, status = os.waitpid(pid, 0)
    except ChildProcessError:
        status = 0
text = out.decode("utf-8", "replace")
for marker in ("No cells", "Cells", "Agents", "Runs", "Policy", "Secrets", "Preferences"):
    if marker not in text:
        print(text)
        raise SystemExit(f"missing TUI marker: {marker}")
if status != 0 or not sent_tabs:
    print(text)
    raise SystemExit(f"TUI did not exit cleanly: status={status}, tabs={sent_tabs}")
print("GO_TUI_TEST_OK")
PY
