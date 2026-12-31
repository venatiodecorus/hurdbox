#!/usr/bin/env bash
# Podman capacity checks: free-space preflight warning/error, failed-start and
# down cleanup of untracked vfs clones, and a larger-than-minimal image on an
# optional aux disk (/opt/hurdbox graphroot + agent staging).
set -euo pipefail
cd "$(dirname "$0")/.."
unset NO_PROXY no_proxy ALL_PROXY all_proxy
unset HURDBOX_CELL HURDBOX_PROXY_CONFIG HURDBOX_PROXY_POLICY HURDBOX_PROXY_POLICY_FILE \
  HURDBOX_MASK_FILE HURDBOX_PRE_CELL_HOOK HURDBOX_STAGE_DIR \
  HURDBOX_PODMAN_AUX_DISK_GB HURDBOX_PODMAN_MIN_FREE_MB HURDBOX_PODMAN_WARN_FREE_MB \
  HURDBOX_PODMAN_IMAGE_TAR || true

repo=$PWD
box="$repo/bin/hurdbox"
vm_script="$repo/scripts/vm.sh"
vm_name=podman-capacity-check
scratch=$(mktemp -d /tmp/opencode/hurdbox-podman-capacity.XXXXXX)
export SCRATCH="$scratch" VM_NAME="$vm_name"
workspace="$scratch/workspace"
mkdir -p "$workspace"
printf 'host-before\n' >"$workspace/host-file"

large_tag=hurdbox-capacity-large:test

cleanup() {
  rc=$?
  for cell in capfail capstart capaux; do
    if [[ -d "$scratch/overlay-sandboxes/$cell" ]]; then
      env -u HURDBOX_CELL -u HURDBOX_PODMAN_AUX_DISK_GB -u HURDBOX_PODMAN_IMAGE_TAR \
        timeout 120 "$box" sandbox down "$cell" >/dev/null 2>&1 || true
    fi
  done
  docker rmi -f "$large_tag" >/dev/null 2>&1 || true
  if (( rc == 0 )); then
    rm -rf "$scratch"
  else
    echo "podman capacity test scratch kept at $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

command -v docker >/dev/null 2>&1 || { echo "docker is required" >&2; exit 1; }
cache="${HURDBOX_PODMAN_CACHE:-/tmp/opencode/hurdbox-podman-cache}"
if ! docker image inspect hurdbox-agent:latest >/dev/null 2>&1; then
  HURDBOX_PODMAN_CACHE="$cache" bash scripts/build-agent-image.sh >/dev/null
fi
builddir="$scratch/docker-build"
mkdir -p "$builddir"
cat >"$builddir/Dockerfile.large" <<'EOF'
FROM hurdbox-agent:latest
RUN dd if=/dev/zero of=/opt/large-payload bs=1M count=300
EOF
docker build -q -t "$large_tag" -f "$builddir/Dockerfile.large" "$builddir" >/dev/null
docker save -o "$scratch/large-image.tar" "$large_tag"
large_size=$(stat -c %s "$scratch/large-image.tar")
minimal_size=$(stat -c %s "$cache/agent-image.tar" 2>/dev/null || echo 0)
test "$large_size" -gt $((minimal_size + 100000000))

# Preflight error below the configured minimum, with clean cell/VM teardown.
set +e
HURDBOX_CELL=podman HURDBOX_PODMAN_MIN_FREE_MB=1000000 \
  timeout 345 "$box" sandbox up capfail "$workspace" >"$scratch/preflight.out" 2>&1
rc=$?
set -e
test "$rc" != 0
grep -F 'below required 1000000 MB' "$scratch/preflight.out" >/dev/null
test ! -e "$scratch/overlay-sandboxes/capfail"
test ! -e "$scratch/$vm_name/vm.pid"
test ! -e "$scratch/$vm_name/vm.snapshot.qcow2"
test ! -e "$scratch/$vm_name/vm.aux.qcow2"

# Failed container start: warn on low space, fail clearly, and reset storage
# including a pre-created untracked vfs clone.
cat >"$scratch/fail-hook.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
vm=$1
"$vm" run 'set -e
  mkdir -p /opt/hurdbox/podman-storage/vfs/dir/orphan-fail
  dd if=/dev/zero of=/opt/hurdbox/podman-storage/vfs/dir/orphan-fail/blob bs=1M count=8 >/dev/null 2>&1
  /usr/local/bin/podman rmi -af >/dev/null 2>&1' </dev/null
EOF
set +e
HURDBOX_CELL=podman HURDBOX_PODMAN_WARN_FREE_MB=1000000 \
  HURDBOX_PRE_CELL_HOOK="$scratch/fail-hook.sh" HURDBOX_STAGE_DIR="$scratch" \
  timeout 345 "$box" sandbox up capstart "$workspace" >"$scratch/broken.out" 2>&1
rc=$?
set -e
test "$rc" != 0
grep -F 'warning:' "$scratch/broken.out" >/dev/null
grep -F 'podman container start failed' "$scratch/broken.out" >/dev/null
if grep -F 'podman storage cleanup failed' "$scratch/broken.out" >/dev/null; then
  cat "$scratch/broken.out" >&2
  exit 1
fi
test ! -e "$scratch/overlay-sandboxes/capstart"
test ! -e "$scratch/$vm_name/vm.pid"
test ! -e "$scratch/$vm_name/vm.snapshot.qcow2"
test ! -e "$scratch/$vm_name/vm.aux.qcow2"

# Larger image with the optional aux disk: graphroot and agents live on /dev/wd1.
HURDBOX_CELL=podman HURDBOX_PODMAN_AUX_DISK_GB=2 \
  HURDBOX_PODMAN_IMAGE_TAR="$scratch/large-image.tar" \
  timeout 480 "$box" sandbox up capaux "$workspace" "$workspace"
cell="$scratch/overlay-sandboxes/capaux"
aux_file="$scratch/$vm_name/vm.aux.qcow2"
test -f "$aux_file"
device=$(SCRATCH="$scratch" VM_NAME="$vm_name" \
  timeout 30 "$vm_script" run "df -Pk /opt/hurdbox | awk 'NR==2 {print \$1}'" </dev/null)
test "$device" = /dev/wd1

ws_q=$(printf '%q' "$workspace")
env -u HURDBOX_CELL timeout 30 "$box" sandbox run capaux \
  "set -e
   test \"\$(cat $ws_q/host-file)\" = host-before
   printf 'guest-write\\n' > $ws_q/guest-file"
grep -Fx guest-write "$workspace/guest-file" >/dev/null

# An untracked vfs clone must be removed by down's storage reset.
SCRATCH="$scratch" VM_NAME="$vm_name" timeout 30 "$vm_script" run 'set -e
  mkdir -p /opt/hurdbox/podman-storage/vfs/dir/orphan-test
  dd if=/dev/zero of=/opt/hurdbox/podman-storage/vfs/dir/orphan-test/blob bs=1M count=16 >/dev/null 2>&1
  test -f /opt/hurdbox/podman-storage/vfs/dir/orphan-test/blob' </dev/null

env -u HURDBOX_CELL timeout 120 "$box" sandbox down capaux
test ! -e "$cell"
test ! -e "$aux_file"
test ! -e "$scratch/$vm_name/vm.pid"
test ! -e "$scratch/$vm_name/vm.monitor.sock"
test ! -e "$scratch/$vm_name/vm.snapshot.qcow2"
printf 'SANDBOX_PODMAN_CAPACITY_TEST_OK\n'
