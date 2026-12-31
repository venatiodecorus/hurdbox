#!/usr/bin/env bash
# Deploy the Podman/gVisor Hurd stack into a fresh Hurdbox VM.
#
# Prints the loaded agent image reference on stdout; progress goes to stderr.
# Env overrides (all optional):
#   HURDBOX_PODMAN_ARTIFACT_DIR  dir with podman, conmon-hurd, catatonit
#   HURDBOX_PODMAN_STAGE_TGZ     gVisor stage tarball
#   HURDBOX_PODMAN_IMAGE_TAR     prebuilt Linux agent image tar (or .tar.gz)
#   HURDBOX_PODMAN_CACHE         host artifact cache (default /tmp/opencode/hurdbox-podman-cache)
#   HURDBOX_HURD_GO              Hurd Go toolchain (default ../hurdkit-go)
#   HURDBOX_HURD_CC              x86_64-gnu cross gcc (default ~/opt/x86_64-gnu/bin/x86_64-gnu-gcc)
#   PODMAN / GVISOR              sibling fork checkouts (default ../podman, ../gvisor)
#   HURDBOX_GVISOR_REF           gVisor branch/ref to stage (default hurdbox-cell)
#   HURDBOX_PODMAN_MIN_FREE_MB   fail below this free MB on /opt/hurdbox (default 256)
#   HURDBOX_PODMAN_WARN_FREE_MB  warn below this free MB on /opt/hurdbox (default 512)
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/env.sh"

vm="$REPO_ROOT/scripts/vm.sh"
podman_repo="${PODMAN:-$REPO_ROOT/../podman}"
gvisor_repo="${GVISOR:-$REPO_ROOT/../gvisor}"
go_root="${HURDBOX_HURD_GO:-$REPO_ROOT/../hurdkit-go}"
cross_cc="${HURDBOX_HURD_CC:-$HOME/opt/x86_64-gnu/bin/x86_64-gnu-gcc}"
cache="${HURDBOX_PODMAN_CACHE:-/tmp/opencode/hurdbox-podman-cache}"
gvisor_ref="${HURDBOX_GVISOR_REF:-hurdbox-cell}"

mkdir -p "$SCRATCH" "$cache"
staging=$(mktemp -d "$SCRATCH/podman-deploy.XXXXXX")
trap 'rm -rf -- "$staging"' EXIT

artifact_dir="${HURDBOX_PODMAN_ARTIFACT_DIR:-}"
if [[ -n "$artifact_dir" ]]; then
  [[ -x "$artifact_dir/podman" && -x "$artifact_dir/conmon-hurd" &&
     -f "$artifact_dir/catatonit" ]] ||
    { echo "deploy-podman: incomplete HURDBOX_PODMAN_ARTIFACT_DIR: $artifact_dir" >&2; exit 1; }
else
  artifact_dir="$cache/artifacts"
  if [[ ! -x "$artifact_dir/podman" || ! -x "$artifact_dir/conmon-hurd" ||
        ! -f "$artifact_dir/catatonit" ]]; then
    [[ -x "$podman_repo/hack/hurd-build.sh" ]] ||
      { echo "deploy-podman: Podman fork build script missing: $podman_repo/hack/hurd-build.sh" >&2; exit 1; }
    [[ -x "$go_root/bin/go" ]] ||
      { echo "deploy-podman: Hurd Go toolchain not found: $go_root" >&2; exit 1; }
    [[ -x "$cross_cc" ]] ||
      { echo "deploy-podman: cross gcc not found: $cross_cc" >&2; exit 1; }
    echo "hurdbox: building Podman Hurd artifacts" >&2
    GOROOT="$go_root" CC="$cross_cc" OUT="$artifact_dir" \
      GOCACHE="${GOCACHE:-/tmp/opencode/gocache-hurd-podman}" \
      "$podman_repo/hack/hurd-build.sh" >&2
  fi
fi

stage="${HURDBOX_PODMAN_STAGE_TGZ:-}"
if [[ -z "$stage" ]]; then
  stage="$cache/gvisor-stage.tgz"
  if [[ ! -s "$stage" ]]; then
    [[ -x "$gvisor_repo/sync-go-export-hurd.sh" ]] ||
      { echo "deploy-podman: gVisor fork sync script missing: $gvisor_repo/sync-go-export-hurd.sh" >&2; exit 1; }
    [[ -x "$go_root/bin/go" && -x "$cross_cc" ]] ||
      { echo "deploy-podman: Hurd Go toolchain/cross gcc not found" >&2; exit 1; }
    echo "hurdbox: building gVisor Hurd stage" >&2
    GOROOT="$go_root" CC="$cross_cc" GVISOR="$gvisor_repo" \
      HURD_REF="$gvisor_ref" STAGE_TGZ="$stage" \
      GO_EXPORT="${GO_EXPORT:-$cache/gvisor-go-export}" \
      GOCACHE="${GOCACHE:-/tmp/opencode/gocache-hurd-gvisor}" \
      "$gvisor_repo/sync-go-export-hurd.sh" >&2
  fi
fi
[[ -s "$stage" ]] || { echo "deploy-podman: stage tarball missing: $stage" >&2; exit 1; }

image_tar="${HURDBOX_PODMAN_IMAGE_TAR:-$cache/agent-image.tar}"
if [[ ! -f "$image_tar" ]]; then
  [[ -x "$REPO_ROOT/scripts/build-agent-image.sh" && -f "$REPO_ROOT/image/agent/Dockerfile" ]] ||
    { echo "deploy-podman: agent image build files missing" >&2; exit 1; }
  command -v docker >/dev/null 2>&1 ||
    { echo "deploy-podman: agent image tar not found and docker is unavailable (set HURDBOX_PODMAN_IMAGE_TAR or run scripts/build-agent-image.sh): $image_tar" >&2; exit 1; }
  echo "hurdbox: building agent image tar" >&2
  HURDBOX_PODMAN_CACHE="$cache" HURDBOX_PODMAN_IMAGE_TAR="$image_tar" \
    "$REPO_ROOT/scripts/build-agent-image.sh" >&2
fi
[[ -f "$image_tar" ]] ||
  { echo "deploy-podman: agent image tar not found (set HURDBOX_PODMAN_IMAGE_TAR): $image_tar" >&2; exit 1; }

min_free_mb="${HURDBOX_PODMAN_MIN_FREE_MB:-256}"
warn_free_mb="${HURDBOX_PODMAN_WARN_FREE_MB:-512}"
[[ "$min_free_mb" =~ ^[1-9][0-9]*$ ]] ||
  { echo "deploy-podman: HURDBOX_PODMAN_MIN_FREE_MB must be a positive integer: $min_free_mb" >&2; exit 1; }
[[ "$warn_free_mb" =~ ^[1-9][0-9]*$ ]] ||
  { echo "deploy-podman: HURDBOX_PODMAN_WARN_FREE_MB must be a positive integer: $warn_free_mb" >&2; exit 1; }

cat >"$staging/install.sh" <<'INSTALL'
#!/bin/sh
set -e
min_free_mb=$1
warn_free_mb=$2
mkdir -p /usr/local/bin /usr/local/libexec/podman /usr/libexec/podman \
  /etc/containers /run/podman-runroot /opt/hurdbox/podman-storage /opt/hurdbox/agents
tar -xzf /tmp/hurdbox-podman-stage.tgz -C /usr/local/bin
install -m 0755 /tmp/hurdbox-conmon-hurd /usr/local/libexec/podman/conmon
install -m 0755 /tmp/hurdbox-catatonit /usr/local/libexec/podman/catatonit
install -m 0755 /tmp/hurdbox-catatonit /usr/libexec/podman/catatonit
install -m 0755 /tmp/hurdbox-podman /usr/local/bin/podman
cat > /etc/containers/storage.conf <<'EOF'
[storage]
driver = "vfs"
graphroot = "/opt/hurdbox/podman-storage"
runroot = "/run/podman-runroot"
EOF
cat > /etc/containers/policy.json <<'EOF'
{"default":[{"type":"insecureAcceptAnything"}]}
EOF
/usr/local/bin/podman load -i /opt/hurdbox/agent-image.tar >/tmp/hurdbox-load.log 2>&1
ref=$(sed -n 's/^Loaded image: //p' /tmp/hurdbox-load.log | tail -1)
test -n "$ref" || { cat /tmp/hurdbox-load.log >&2; exit 1; }
printf '%s\n' "$ref" > /tmp/hurdbox-image-ref
rm -f /tmp/hurdbox-podman-stage.tgz /tmp/hurdbox-conmon-hurd \
  /tmp/hurdbox-catatonit /tmp/hurdbox-podman /opt/hurdbox/agent-image.tar
/usr/local/bin/podman version >/dev/null
free_mb=$(df -Pk /opt/hurdbox | awk 'NR==2 {print int($4/1024)}')
case "$free_mb" in
  ''|*[!0-9]*)
    echo "hurdbox-deploy: could not determine free space on /opt/hurdbox" >&2
    exit 1 ;;
esac
if [ "$free_mb" -lt "$min_free_mb" ]; then
  echo "hurdbox-deploy: ERROR: ${free_mb} MB free on /opt/hurdbox, below required ${min_free_mb} MB (use HURDBOX_PODMAN_AUX_DISK_GB=<GB> or a smaller image)" >&2
  exit 1
fi
if [ "$free_mb" -lt "$warn_free_mb" ]; then
  echo "hurdbox-deploy: WARNING: ${free_mb} MB free on /opt/hurdbox (< ${warn_free_mb} MB); container start may run out of disk" >&2
fi
echo "$ref"
INSTALL
chmod 755 "$staging/install.sh"

timeout 20 "$vm" run 'mkdir -p /opt/hurdbox' </dev/null
timeout 120 "$vm" put "$stage" /tmp/hurdbox-podman-stage.tgz
timeout 120 "$vm" put "$artifact_dir/conmon-hurd" /tmp/hurdbox-conmon-hurd
timeout 120 "$vm" put "$artifact_dir/podman" /tmp/hurdbox-podman
timeout 60 "$vm" put "$artifact_dir/catatonit" /tmp/hurdbox-catatonit
timeout 600 "$vm" put "$image_tar" /opt/hurdbox/agent-image.tar
timeout 60 "$vm" put "$staging/install.sh" /tmp/hurdbox-podman-install.sh
timeout 300 "$vm" run "set -e; sh /tmp/hurdbox-podman-install.sh $min_free_mb $warn_free_mb" </dev/null
