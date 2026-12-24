#!/bin/sh
# Build the subhurd root template (an ext2 file store) inside the motherhurd.
# Recipe proven by phase 0 (results/spike1-2026-12-23.md, results/spike3-2026-12-23.md).
#
#   roots/build-root.sh [STORE] [SIZE_MB]     (run inside the guest)
#   FORCE=1 roots/build-root.sh ...           (rebuild even if present)
#
# Idempotent: skips the build when the store exists unless FORCE=1.
# Per-sandbox state (ssh keys, ip) is NOT baked in — the runner injects it.
set -e
STORE="${1:-/dev/wd1s1}"
SIZE="${2:-600}"
case "$STORE" in
  /dev/*) IS_DEVICE=1 ;;
  *) IS_DEVICE=0 ;;
esac
[ "$IS_DEVICE" = 0 ] && [ -f "$STORE" ] && [ -z "${FORCE:-}" ] && { echo "template exists: $STORE (FORCE=1 to rebuild)"; exit 0; }

mkdir -p "$(dirname "$STORE")"
if [ "$IS_DEVICE" = 0 ]; then
  rm -f "$STORE"
  echo "== creating ${SIZE}M store"
  dd if=/dev/zero of="$STORE" bs=1024k count="$SIZE" status=none
fi
# Device-backed stores (aux-disk partitions) need no dd: mke2fs the partition
# directly. This is the whole point — no nested ext2fs, no pager/io coherence
# traps (results/cell-2026-12-23.md, ancillary #23).
mke2fs -F "$STORE"

M=/root/hurdbox/.tplmnt
rm -rf "$M"; mkdir -p "$M"
# Plain nested mount: the builder's writes land in the backer's pager cache;
# the CALLER must cycle the aux fs afterward so they reach the io-path/disk
# view before any dd copy reads the template (ancillary #23; the -T typed
# file: form corrupts directories at this store size — see results/cell log).
settrans -ca "$M" /hurd/ext2fs -s "$STORE"

echo "== populating"
mkdir -p "$M/usr" "$M/etc/hurd" "$M/etc/ssh" "$M/servers/socket" "$M/tmp" "$M/var/lib" \
         "$M/run/sshd" "$M/dev" "$M/root/.ssh" "$M/lib" "$M/var/log"
chmod 700 "$M/run/sshd"
cp -a /hurd "$M/"
mkdir -p "$M/usr/lib" "$M/usr/bin" "$M/usr/sbin" "$M/usr/libexec"
cp -a /usr/lib/x86_64-gnu "$M/usr/lib/"

# Toolchain: shell + coreutils + Hurd tools + bash (for /dev/tcp probing) + ssh.
for b in dash ls cat echo cp mv rm mkdir rmdir pwd sed grep date sleep env true \
         false uname head tail touch chmod chown stat readlink ln dd ps which \
         bash settrans fsysopts showtrans sync ssh ssh-keygen scp; do
  src=$(readlink -f "/usr/bin/$b" 2>/dev/null || true)
  [ -n "$src" ] && cp -a "$src" "$M/usr/bin/$b"
done
ln -sf dash "$M/usr/bin/sh"
cp -a /usr/sbin/console-run /usr/sbin/sshd "$M/usr/sbin/"
# OpenSSH 10 splits privsep helpers into /usr/lib/openssh; without them sshd
# starts and immediately exits ("sshd-auth does not exist").
mkdir -p "$M/usr/lib"
cp -a /usr/lib/openssh "$M/usr/lib/"

# Debian alternatives symlinks dangle in a minimal root: resolve them.
for b in ps; do
  src=$(readlink -f "/usr/bin/$b" 2>/dev/null || true)
  [ -n "$src" ] && cp -a "$src" "$M/usr/bin/$b"
done

# runsystem: startup execs /usr/libexec/runsystem (via console-run); it is
# pushed next to this script, so resolve it relative to our own directory.
SRCD=$(cd "$(dirname "$0")" && pwd)
install -m 755 "$SRCD/runsystem" "$M/etc/hurd/runsystem"ln -sf /etc/hurd/runsystem "$M/usr/libexec/runsystem"
ln -sf ../sbin/console-run "$M/usr/libexec/console-run"

# Loader: binaries want /lib/ld-x86-64.so.1; root keeps /lib a real dir.
ln -sf /usr/lib/x86_64-gnu/ld-x86-64.so.1 "$M/lib/ld-x86-64.so.1"
ln -sf /usr/lib/x86_64-gnu/ld-x86-64.so.1 "$M/lib/ld.so.1"
ln -sf usr/bin "$M/bin"
ln -sf usr/sbin "$M/sbin"
ln -sf /run "$M/var/run"

cp -a /etc/passwd /etc/group "$M/etc/"
printf 'nameserver 10.0.2.3\n' > "$M/etc/resolv.conf"
# Debian's sshd refuses to start without a config file (and would default to
# PAM, which the cell does not have); per-run overrides come via sshd -o.
cat > "$M/etc/ssh/sshd_config" <<'SSHD'
# minimal hurdbox cell sshd config; per-run options come via sshd -o flags
HostKey /etc/ssh/ssh_host_ed25519_key
HostKey /etc/ssh/ssh_host_rsa_key
UsePAM no
PermitRootLogin without-password
PasswordAuthentication no
SSHD
chmod 644 "$M/etc/ssh/sshd_config"
chmod 700 "$M/root/.ssh"
touch "$M/root/.ssh/authorized_keys"
chmod 600 "$M/root/.ssh/authorized_keys"

# Device nodes + passive translators (fire inside the subhurd on first lookup).
mknod "$M/dev/console" c 0 0
mknod "$M/dev/null" c 0 0
mknod "$M/dev/time" c 0 0
settrans -c "$M/dev/time" /hurd/storeio --no-cache time
mknod "$M/dev/random" c 0 0
settrans -c "$M/dev/random" /hurd/random --seed-file /var/lib/random-seed
ln -sf random "$M/dev/urandom"

# Bootstrap handshake nodes (missing /servers/exec aborts the exec bootstrap).
touch "$M/servers/exec" "$M/servers/startup" "$M/servers/socket/1"

echo "== syncing + detaching"
sync
settrans -g "$M"
rmdir "$M" 2>/dev/null || true
e2fsck -fp "$STORE"
echo "TEMPLATE-DONE $STORE"
