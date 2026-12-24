#!/usr/bin/env bash
# Deploy the subhurd payload into a fresh Hurdbox VM.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/env.sh"

subhurd="$REPO_ROOT/../subhurd"
vm="$REPO_ROOT/scripts/vm.sh"

mkdir -p "$SCRATCH"
staging=$(mktemp -d "$SCRATCH/subhurd-deploy.XXXXXX")
trap 'rm -rf -- "$staging"' EXIT
payload="$staging/payload"

boot="${BOOT:-}"
if [[ -z "$boot" ]]; then
  mkdir -p "$staging/source" "$staging/build"
  git -C "$HURDKIT/3p/hurd" archive HEAD | tar -xf - -C "$staging/source"
  patch --batch --forward -d "$staging/source" -p1 < "$REPO_ROOT/patches/hurd-boot-priority-fallback.patch"
  ln -s "$subhurd/patches" "$staging/patches"
  echo "hurdbox: building patched boot"
  if ! make -C "$staging" -f "$subhurd/Makefile" boot \
      "HURD=$staging/source" "HURDKIT_DIR=$HURDKIT" > "$staging/boot.log" 2>&1; then
    tail -60 "$staging/boot.log" >&2
    exit 1
  fi
  boot="$staging/build/hurd-boot/boot/boot"
fi

# Use the upstream install manifest, without rebuilding the sibling checkout.
make -C "$subhurd" -o all install "DESTDIR=$payload" "HURDKIT_DIR=$HURDKIT" "BOOT=$boot"
install -m 0755 "$REPO_ROOT/../overlayfs/overlayfs.static" "$payload/hurd/overlayfs"
install -m 0755 "$subhurd/build/ext2fs.static.patched" "$payload/hurd/ext2fs.static"
install -m 0755 "$subhurd/build/startup.static.patched" "$payload/hurd/startup"
install -m 0755 "$HURDKIT/build/hurd-servers/pfinet/pfinet" "$payload/hurd/pfinet"

tar -C "$payload" -cf - hurd var | timeout 120 "$vm" run 'set -e
  b=/var/lib/subhurds
  if ! mkdir "$b"; then
    echo "hurdbox: could not reserve $b; deploy onto a fresh VM" >&2
    exit 1
  fi
  tar --no-overwrite-dir -C / -xf -
  test -s "$b/bootstrap.img"
  for f in "$b/bin/boot" "$b/bin/subhurd-top" "$b/bin/subhurd-proc-list" \
           /hurd/overlayfs /hurd/ext2fs.static /hurd/startup /hurd/pfinet; do
    test -x "$f"
  done
  "$b/bin/subhurd-add" --help >/dev/null
  echo "hurdbox: subhurd payload installed"'
