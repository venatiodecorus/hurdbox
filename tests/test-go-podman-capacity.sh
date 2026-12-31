#!/usr/bin/env bash
# Go Podman capacity gates: preflight, failed-start reset, aux disk and down reset.
set -euo pipefail
cd "$(dirname "$0")/.."
box="$PWD/bin/hurdbox-go"
scratch=$(mktemp -d /tmp/opencode/hurdbox-go-capacity.XXXXXX)
export SCRATCH="$scratch" HURDBOX_CONFIG="$scratch/config" HURDBOX_ROOT="${HURDBOX_ROOT:-/home/tony/dev/irc/hurdbox}"
export HURDBOX_PROXY_POLICY=allow-all HURDBOX_CELL=podman
workspace="$scratch/workspace"
mkdir -p "$workspace"
printf 'host-before\n' >"$workspace/host-file"
large_tag=hurdbox-capacity-large:test
cleanup() {
  rc=$?
  for cell in capfail capstart capaux; do "$box" sandbox down "$cell" >/dev/null 2>&1 || true; done
  for dir in "$scratch"/state/cells/agent-*; do [[ -d "$dir" ]] && "$box" sandbox down "${dir##*/}" >/dev/null 2>&1 || true; done
  "$box" daemon stop --force >/dev/null 2>&1 || true
  docker rmi -f "$large_tag" >/dev/null 2>&1 || true
  if (( rc == 0 )); then rm -rf "$scratch"; else echo "capacity scratch kept at $scratch" >&2; fi
  exit "$rc"
}
trap cleanup EXIT

cache="${HURDBOX_PODMAN_CACHE:-/tmp/opencode/hurdbox-podman-cache}"
test -s "$cache/agent-image.tar"
builddir="$scratch/docker-build"
mkdir -p "$builddir"
cat >"$builddir/Dockerfile.large" <<'EOF'
FROM hurdbox-agent:latest
RUN dd if=/dev/zero of=/opt/large-payload bs=1M count=300
EOF
docker build -q -t "$large_tag" -f "$builddir/Dockerfile.large" "$builddir" >/dev/null
docker save -o "$scratch/large-image.tar" "$large_tag"
large_size=$(stat -c %s "$scratch/large-image.tar")
minimal_size=$(stat -c %s "$cache/agent-image.tar")
[[ "$large_size" -gt $((minimal_size + 100000000)) ]]

set +e
HURDBOX_PODMAN_MIN_FREE_MB=1000000 timeout 600 "$box" sandbox up capfail "$workspace" >"$scratch/preflight.out" 2>&1
rc=$?
set -e
[[ "$rc" != 0 ]]
grep -F 'below required 1000000 MB' "$scratch/preflight.out" >/dev/null
[[ ! -e "$scratch/state/cells/capfail" ]]
[[ ! -e "$scratch/state/vms/hb-capfail/vm.pid" ]]
[[ ! -e "$scratch/state/vms/hb-capfail/vm.snapshot.qcow2" ]]

# A custom stage hook creates an untracked clone and removes all images, forcing start failure.
mkdir -p "$scratch/agents"
cat >"$scratch/fail-stage.sh" <<'EOF'
#!/bin/sh
set -eu
"$HURDBOX_VM_HELPER" run 'set -e
  mkdir -p /opt/hurdbox/podman-storage/vfs/dir/orphan-fail
  dd if=/dev/zero of=/opt/hurdbox/podman-storage/vfs/dir/orphan-fail/blob bs=1M count=8 >/dev/null 2>&1
  /usr/local/bin/podman rmi -af >/dev/null 2>&1'
EOF
chmod +x "$scratch/fail-stage.sh"
cat >"$scratch/agents/fail.toml" <<EOF
name = "fail"
description = "capacity failure fixture"
stage = "$scratch/fail-stage.sh"
masks = []
[subhurd]
cmd = ["/bin/true"]
[podman]
cmd = ["/bin/true"]
EOF
set +e
HURDBOX_AGENTS_DIR="$scratch/agents" HURDBOX_PODMAN_WARN_FREE_MB=1000000 \
  "$box" agent run --workspace "$workspace" fail >"$scratch/broken.out" 2>&1
rc=$?
set -e
[[ "$rc" != 0 ]]
grep -F 'start Podman container' "$scratch/broken.out" >/dev/null
[[ ! -e "$scratch/state/cells/agent-fail-"* ]]
[[ ! -e "$scratch/state/vms/hb-agent-fail-"*"/vm.pid" ]]

HURDBOX_PODMAN_AUX_DISK_GB=2 HURDBOX_PODMAN_IMAGE_TAR="$scratch/large-image.tar" \
  timeout 600 "$box" sandbox up capaux "$workspace" "$workspace"
cell="$scratch/state/cells/capaux"
[[ -f "$scratch/state/vms/hb-capaux/vm.aux.qcow2" ]]
vm_port=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["vm"]["ssh_port"])' "$cell/meta.json")
device=$("$box" _vm-helper --ssh-port "$vm_port" --key "$HURDBOX_ROOT/../hurdkit/img/keys/root_p384" run "df -Pk /opt/hurdbox | awk 'NR==2 {print \$1}'")
[[ "$device" == /dev/wd1 ]]
ws_q=$(printf '%q' "$workspace")
"$box" sandbox run capaux "set -e; test \"\$(cat $ws_q/host-file)\" = host-before; printf 'guest-write\n' > $ws_q/guest-file"
grep -Fx guest-write "$workspace/guest-file" >/dev/null
"$box" _vm-helper --ssh-port "$vm_port" --key "$HURDBOX_ROOT/../hurdkit/img/keys/root_p384" run 'set -e
  mkdir -p /opt/hurdbox/podman-storage/vfs/dir/orphan-test
  dd if=/dev/zero of=/opt/hurdbox/podman-storage/vfs/dir/orphan-test/blob bs=1M count=16 >/dev/null 2>&1
  test -f /opt/hurdbox/podman-storage/vfs/dir/orphan-test/blob'
timeout 120 "$box" sandbox down capaux
[[ ! -e "$cell" ]]
[[ ! -e "$scratch/state/vms/hb-capaux/vm.aux.qcow2" ]]
[[ ! -e "$scratch/state/vms/hb-capaux/vm.pid" ]]
printf 'GO_PODMAN_CAPACITY_TEST_OK\n'
