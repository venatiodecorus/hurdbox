#!/usr/bin/env bash
# Run an agent inside an existing staged cell, keep the cell after exit, then relaunch.
set -euo pipefail
cd "$(dirname "$0")/.."
box="$PWD/bin/hurdbox"
backend=${HURDBOX_CELL:-subhurd}
scratch=$(mktemp -d "/tmp/opencode/hurdbox-go-cell-agent-${backend}.XXXXXX")
export SCRATCH="$scratch" HURDBOX_CONFIG="$scratch/config" HURDBOX_ROOT="${HURDBOX_ROOT:-/home/tony/dev/irc/hurdbox}"
export HURDBOX_AGENTS_DIR="$scratch/agents" HURDBOX_PROXY_POLICY=allow-all
workspace="$scratch/workspace"
mkdir -p "$workspace" "$HURDBOX_AGENTS_DIR"
printf 'host-file\n' >"$workspace/host-file"
cleanup() {
  rc=$?
  "$box" sandbox down demo >/dev/null 2>&1 || true
  "$box" daemon stop --force >/dev/null 2>&1 || true
  if (( rc == 0 )); then rm -rf "$scratch"; else echo "cell-agent scratch kept at $scratch" >&2; fi
  exit "$rc"
}
trap cleanup EXIT
cat >"$HURDBOX_AGENTS_DIR/fixture.toml" <<'EOF'
name = "fixture"
description = "existing-cell fixture"
[subhurd]
cmd = ["/bin/bash"]
[podman]
cmd = ["/bin/bash"]
EOF
timeout 600 "$box" sandbox up demo "$workspace" "$workspace" --backend "$backend" --policy allow-all --agent fixture
cell="$scratch/state/cells/demo"
python3 - "$cell/meta.json" <<'PY'
import json, sys
meta = json.load(open(sys.argv[1]))
assert meta["agent"] == "fixture", meta
assert meta["state"] == "ready", meta
PY
rc=0
out=$(timeout 60 "$box" agent run --cell demo fixture -c 'test "$PWD" = "$1" && test "$(cat host-file)" = host-file && echo EXISTING_OK; exit 7' fixture "$workspace" </dev/null 2>"$scratch/run1.err") || rc=$?
[[ "$rc" == 7 ]] || { echo "agent rc=$rc" >&2; cat "$scratch/run1.err" >&2; printf 'stdout=<%s>\n' "$out" >&2; exit 1; }
grep -Fx EXISTING_OK <<<"$out" >/dev/null
[[ "$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["state"])' "$cell/meta.json")" == ready ]]
timeout 60 "$box" agent run --cell demo fixture -c 'echo RELAUNCH_OK' </dev/null | grep -Fx RELAUNCH_OK >/dev/null
python3 - "$scratch/state/cells/demo/meta.json" <<'PY'
import json, sys
meta = json.load(open(sys.argv[1]))
assert meta["state"] == "ready"
assert meta["active_runs"] == 0, meta
PY
"$box" agent runs --json | python3 -c 'import json,sys; runs=json.load(sys.stdin)["runs"]; assert len(runs)==2 and all(r["cell_id"]=="demo" and r["state"]=="exited" for r in runs), runs'
timeout 120 "$box" sandbox down demo
[[ ! -e "$cell" ]]
printf 'GO_CELL_AGENT_TEST_OK backend=%s\n' "$backend"
