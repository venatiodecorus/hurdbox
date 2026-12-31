# Single source of truth for this repo's sibling checkout paths.
# Override any path by exporting the named variable before invoking hurdbox.
#   HURDKIT    hurdkit fork: VM images, cross toolchain, keys, hurd_vm.sh, 9p host server
#   HURD       Hurd fork source: boot/server fixes (also synced into hurdkit 3p/hurd)
#   SUBHURD    subhurd fork: lifecycle tools and bootstrap/ext2fs/startup artifacts
#   OVERLAYFS  overlayfs checkout: overlayfs.static translator source
#   HKPROC     hkproc fork: hardened proc (optional runtime; used by subhurd smoke)
#   CRUSH      crush-hurd checkout: static Crush harness binary (build/crush-hurd)
#   PODMAN     Podman Hurd fork checkout (Podman cell build input)
#   GVISOR     gVisor Hurd fork checkout (runsc/gVisor stage build input)
#   HURDBOX_HURD_GO     Hurd Go toolchain (default ../hurdkit-go)
#   HURDBOX_HURD_CC     x86_64-gnu cross gcc (default ~/opt/x86_64-gnu/bin/x86_64-gnu-gcc)
#   SCRATCH    throwaway VM files (overlays, pidfile, serial log) — never inside HURDKIT
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]:-$0}")/.." && pwd)"

sibling_path() {
  local var=$1 default=$2 value
  value="$(printenv "$var" 2>/dev/null || true)"
  [[ -n "$value" ]] || value="$REPO_ROOT/../$default"
  if [[ -d "$value" ]]; then
    cd -- "$value" && pwd
  else
    printf '%s\n' "$value"
  fi
}

export HURDKIT="$(sibling_path HURDKIT hurdkit)"
export HURD="$(sibling_path HURD hurd)"
export SUBHURD="$(sibling_path SUBHURD subhurd-fork)"
export OVERLAYFS="$(sibling_path OVERLAYFS overlayfs)"
export HKPROC="$(sibling_path HKPROC hkproc-fork)"
export CRUSH="$(sibling_path CRUSH crush-hurd)"
export PODMAN="$(sibling_path PODMAN podman)"
export GVISOR="$(sibling_path GVISOR gvisor)"
export HURDBOX_HURD_GO="${HURDBOX_HURD_GO:-$REPO_ROOT/../hurdkit-go}"
export HURDBOX_HURD_CC="${HURDBOX_HURD_CC:-$HOME/opt/x86_64-gnu/bin/x86_64-gnu-gcc}"
export SCRATCH="${SCRATCH:-/tmp/opencode/hurdbox}"
