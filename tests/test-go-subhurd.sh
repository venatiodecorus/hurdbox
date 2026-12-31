#!/usr/bin/env bash
# Go daemon subhurd integration: up/run/enter/restart/down on a throwaway VM.
set -euo pipefail
cd "$(dirname "$0")/.."
box="$PWD/bin/hurdbox-go"
scratch=$(mktemp -d /tmp/opencode/hurdbox-go-subhurd-test.XXXXXX)
export SCRATCH="$scratch" HURDBOX_CONFIG="$scratch/config" HURDBOX_ROOT="${HURDBOX_ROOT:-/home/tony/dev/irc/hurdbox}"
export HURDBOX_PROXY_POLICY=allow-all
workspace="$scratch/workspace"
mkdir -p "$workspace"
printf 'host-before\n' >"$workspace/host-file"

cleanup() {
  rc=$?
  "$box" sandbox down demo >/dev/null 2>&1 || true
  "$box" daemon stop --force >/dev/null 2>&1 || true
  if (( rc == 0 )); then
    rm -rf "$scratch"
  else
    echo "go subhurd test scratch kept at $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

[[ -x "$box" ]] || { echo "build $box first (make build)" >&2; exit 1; }
timeout 600 "$box" sandbox up demo "$workspace"
cell="$scratch/state/cells/demo"
[[ -d "$cell" ]]
python3 - "$cell/meta.json" <<'PY'
import json, sys
meta = json.load(open(sys.argv[1]))
assert not meta["created_at"].startswith("0001-"), meta["created_at"]
assert meta["state"] == "ready", meta
assert meta["vm"]["pid"] > 0 and meta["ninep"]["pid"] > 0 and meta["proxy"]["pid"] > 0
print(json.dumps({"vm_pid": meta["vm"]["pid"], "ninep_pid": meta["ninep"]["pid"], "proxy_pid": meta["proxy"]["pid"]}))
PY

rc=0
out=$(timeout 45 "$box" sandbox run demo 'set -e; test "$(cat /workspace/host-file)" = host-before; printf "guest-write\n" > /workspace/guest-file; echo RUN_OK; exit 37') || rc=$?
[[ "$rc" == 37 ]]
grep -Fx RUN_OK <<<"$out" >/dev/null
grep -Fx guest-write "$workspace/guest-file" >/dev/null
stdout=$(timeout 45 "$box" sandbox run demo 'printf stdout-line; printf stderr-line >&2' 2>"$scratch/stderr")
[[ "$stdout" == stdout-line ]]
grep -Fx stderr-line "$scratch/stderr" >/dev/null

# A forced daemon stop leaves the VM/services alive; the next client adopts them.
qpid=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["vm"]["pid"])' "$cell/meta.json")
proxy_pid=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["proxy"]["pid"])' "$cell/meta.json")
ninep_pid=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["ninep"]["pid"])' "$cell/meta.json")
"$box" daemon stop --force >/dev/null
for _ in $(seq 1 50); do
  [[ ! -S "$scratch/daemon.sock" ]] && break
  sleep 0.1
done
[[ ! -S "$scratch/daemon.sock" ]]
kill -0 "$qpid"
kill -0 "$proxy_pid"
kill -0 "$ninep_pid"
timeout 45 "$box" sandbox run demo 'echo ADOPTED_RUN_OK' | grep -Fx ADOPTED_RUN_OK >/dev/null
[[ "$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["vm"]["pid"])' "$cell/meta.json")" == "$qpid" ]]
[[ "$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["proxy"]["pid"])' "$cell/meta.json")" == "$proxy_pid" ]]
[[ "$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["ninep"]["pid"])' "$cell/meta.json")" == "$ninep_pid" ]]

python3 - "$box" "$workspace" <<'PY'
import os, pty, select, sys, time
box, workspace = sys.argv[1:]
pid, fd = pty.fork()
if pid == 0:
    os.execve(box, [box, "sandbox", "enter", "demo"], os.environ)
out = b""
sent = False
status = None
deadline = time.time() + 40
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
if status != 0 or b"ENTER_MARK_OK" not in out or b"/workspace" not in out:
    print(f"\nenter failed: status={status}", file=sys.stderr)
    sys.exit(1)
PY

"$box" sandbox list | grep -Fx demo >/dev/null
timeout 120 "$box" sandbox down demo
[[ ! -e "$cell" ]]
for pid in "$qpid" "$proxy_pid" "$ninep_pid"; do
  if [[ -r "/proc/$pid/stat" ]]; then
    [[ "$(awk '{print $3}' "/proc/$pid/stat")" == Z ]]
  fi
done
[[ -z "$("$box" sandbox list)" ]]
printf 'GO_SUBHURD_TEST_OK\n'
