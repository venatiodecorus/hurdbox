#!/usr/bin/env bash
# Throwaway VMs for this repo, on top of hurdkit's hurd_vm.sh. The staged image is only
# ever the backing file of an overlay under $SCRATCH, so it stays untouched.
#
#   vm.sh up | down | status | list
#   vm.sh ssh <cmd...>          interactive / one-off shell (no exit-status handling)
#   vm.sh run <cmd...>          run in the guest; the guest's exit status is returned
#   vm.sh put <local> <remote>  vm.sh get <remote> <local>     (single files)
#   vm.sh putdir <local-dir> <remote-dir>                      (directory, via tar)
#   vm.sh forward HOST:PORT    forward stdio through the VM's SSH server
#
# Multiple VMs can run at once: every command acts on ONE instance, selected by VM_NAME
# (default "hurdbox", which keeps flat state and SSH port 3350). A named instance keeps its
# state under $SCRATCH/<name>/ (overlay, pidfile, serial log, monitor socket) and derives a
# deterministic SSH port in 3800-4199 from the name; set SSH_PORT explicitly to pick a
# specific port. The default port and named range are deliberately disjoint from node-hurd's
# (3344, 3400-3799), so VMs from both repos can run side by side.
#
#   VM_NAME=sbx-dev CPU_NUM=2 scripts/vm.sh up      # a second, independent VM
#   VM_NAME=sbx-dev scripts/vm.sh run 'uname -a'    # talk to that one
#   scripts/vm.sh list                              # every instance and whether it is up
#
# Boot settings (environment): VM_NAME (alias NAME), BASE_IMG, MODE, RAM_MB, CPU_NUM,
# SSH_PORT, QEMU_EXTRA, AUX_DISK_SIZE_GB, AUX_REUSE, AUX_IMG. The aux image defaults
# to the instance directory so separate VMs never share an ext2 store.
set -euo pipefail
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/env.sh"

VM_NAME="${VM_NAME:-${NAME:-hurdbox}}"
case "$VM_NAME" in
  ''|*[!A-Za-z0-9._-]*|.*) echo "vm: invalid VM_NAME '$VM_NAME' (letters, digits, '.', '_', '-' only)" >&2; exit 2 ;;
esac

SSH_HOST=127.0.0.1
BASE_IMG="${BASE_IMG:-$HURDKIT/img/hurd.packages.qcow2}"
# The stock packages image only boots with its IDE root disk: its bootstrap ignores virtio-blk.
# The hurdkit image (hurd.vm.qcow2) ships the virtio drivers and boots in virtio mode.
case "$BASE_IMG" in *hurd.vm.qcow2) DEFAULT_MODE=virtio ;; *) DEFAULT_MODE=rumpdisk ;; esac
MODE="${MODE:-$DEFAULT_MODE}"
RAM_MB="${RAM_MB:-4096}"
CPU_NUM="${CPU_NUM:-1}"
KEY="$HURDKIT/img/keys/root_p384"

# Per-instance state. The default instance keeps flat state directly under $SCRATCH
# (vm.pid, vm.snapshot.qcow2, ...); named instances nest one level down.
if [ "$VM_NAME" = "hurdbox" ]; then
  IDIR="$SCRATCH"
else
  IDIR="$SCRATCH/$VM_NAME"
fi
mkdir -p "$IDIR"
PIDFILE="$IDIR/vm.pid" TMPIMG="$IDIR/vm.snapshot.qcow2"
SERIAL_LOG="$IDIR/vm-serial.log" MONITOR="$IDIR/vm-monitor.sock"
PORT_FILE="$IDIR/vm.port" META_FILE="$IDIR/vm.meta"
AUX_IMG="${AUX_IMG:-$IDIR/vm.aux.qcow2}"
AUX_DISK_SIZE_GB="${AUX_DISK_SIZE_GB:-}"
AUX_REUSE="${AUX_REUSE:-0}"

# SSH port: explicit SSH_PORT wins; the default instance uses 3350; named instances derive
# a stable port from their name so separate shells (and make targets) agree without any
# shared state. `up` records the chosen port in $PORT_FILE for `list`.
if [ -z "${SSH_PORT:-}" ]; then
  if [ "$VM_NAME" = "hurdbox" ]; then
    SSH_PORT=3350
  else
    SSH_PORT=$((3800 + $(printf '%s' "$VM_NAME" | cksum | cut -d' ' -f1) % 400))
  fi
fi

# Host keys change with every overlay and the password is the published one, so key checking
# is disabled exactly as in hurdkit's own scripts.
SSH_OPTIONS=(-i "$KEY" -p "$SSH_PORT" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null
     -o LogLevel=ERROR -o IdentitiesOnly=yes -o ConnectTimeout=10)
SSH=(ssh "${SSH_OPTIONS[@]}" "root@$SSH_HOST")
SCP=(scp -q -i "$KEY" -P "$SSH_PORT" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null
     -o LogLevel=ERROR -o IdentitiesOnly=yes -o ConnectTimeout=10)

alive() { "${SSH[@]}" -o BatchMode=yes true 2>/dev/null; }
qpid() { [ -f "$PIDFILE" ] && cat "$PIDFILE" 2>/dev/null || true; }
pid_alive() { local p; p="$(qpid)"; [ -n "$p" ] && kill -0 "$p" 2>/dev/null; }

instance_port() {  # $1 = instance dir, $2 = default port
  if [ -f "$1/vm.port" ]; then cat "$1/vm.port" 2>/dev/null
  else printf '%s' "$2"; fi
}

cmd="${1:-}"; [ $# -gt 0 ] && shift
case "$cmd" in
  up)
    if pid_alive; then echo "vm: already up (name $VM_NAME, port $SSH_PORT, pid $(qpid))"; exit 0; fi
    if alive; then
      echo "vm: port $SSH_PORT already answers SSH but instance '$VM_NAME' has no live qemu" >&2
      echo "    (another VM_NAME instance or a stale VM squats the port; pick another SSH_PORT)" >&2
      exit 1
    fi
    if [ ! -f "$BASE_IMG" ]; then echo "vm: missing image $BASE_IMG" >&2; exit 1; fi
    rm -f "$PIDFILE" "$MONITOR"
    if [ -z "$AUX_DISK_SIZE_GB" ] && [ "$AUX_IMG" = "$IDIR/vm.aux.qcow2" ]; then
      rm -f "$AUX_IMG"
    fi
    printf '%s\n' "$SSH_PORT" > "$PORT_FILE"
    printf 'BASE_IMG=%s\nMODE=%s\nRAM_MB=%s\nCPU_NUM=%s\nAUX_DISK_SIZE_GB=%s\n' \
        "$BASE_IMG" "$MODE" "$RAM_MB" "$CPU_NUM" "$AUX_DISK_SIZE_GB" > "$META_FILE"
    # env(1) so an unset QEMU_EXTRA simply adds no argument.
    env NAME="$VM_NAME" SSH_PORT="$SSH_PORT" SSH_HOST="$SSH_HOST" BASE_IMG="$BASE_IMG" \
        RAM_MB="$RAM_MB" CPU_NUM="$CPU_NUM" TMPIMG="$TMPIMG" PIDFILE="$PIDFILE" \
        SERIAL_LOG="$SERIAL_LOG" MONITOR="$MONITOR" DAEMONIZE=1 WAIT_SSH="${WAIT_SSH:-12m}" \
        AUX_IMG="$AUX_IMG" AUX_DISK_SIZE_GB="$AUX_DISK_SIZE_GB" AUX_REUSE="$AUX_REUSE" \
        ${QEMU_EXTRA:+QEMU_EXTRA="$QEMU_EXTRA"} "$HURDKIT/scripts/hurd_vm.sh" "$MODE"
    ;;
  down)
    pid="$(qpid)"
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      # A stopped QEMU cannot handle SIGTERM until continued.
      kill -CONT "$pid" 2>/dev/null || true
      for _ in $(seq 1 30); do kill -0 "$pid" 2>/dev/null || break; sleep 1; done
      if kill -0 "$pid" 2>/dev/null; then
        kill -KILL "$pid" 2>/dev/null || true
        for _ in $(seq 1 5); do kill -0 "$pid" 2>/dev/null || break; sleep 1; done
      fi
      if kill -0 "$pid" 2>/dev/null; then
        echo "vm: qemu pid $pid did not exit" >&2
        exit 1
      fi
    fi
    rm -f "$TMPIMG" "$PIDFILE" "$MONITOR" "$PORT_FILE" "$META_FILE"
    [ "$AUX_IMG" = "$IDIR/vm.aux.qcow2" ] && rm -f "$AUX_IMG"
    # Drop the now-empty instance dir for named instances; the default lives in $SCRATCH itself.
    [ "$VM_NAME" != "hurdbox" ] && rmdir "$IDIR" 2>/dev/null || true
    echo "vm: down (name $VM_NAME, port $SSH_PORT)"
    ;;
  status)
    if pid_alive; then echo "vm: up (name $VM_NAME, port $SSH_PORT, pid $(qpid), $(basename "$BASE_IMG"), mode $MODE)"
    elif alive; then echo "vm: up (name $VM_NAME, port $SSH_PORT, reachable; no live pidfile)"
    else echo "vm: down (name $VM_NAME, port $SSH_PORT)"; fi ;;
  list)
    found=0
    for d in "$SCRATCH" "$SCRATCH"/*/; do
      [ -d "$d" ] || continue
      d="${d%/}"
      # An instance dir has our pidfile (or port/meta records); skip unrelated scratch dirs.
      if [ ! -f "$d/vm.pid" ] && [ ! -f "$d/vm.port" ] && [ ! -f "$d/vm.meta" ]; then continue; fi
      found=1
      if [ "$d" = "$SCRATCH" ]; then nm=hurdbox; defport=3350; else nm="$(basename "$d")"; defport=$((3800 + $(printf '%s' "$nm" | cksum | cut -d' ' -f1) % 400)); fi
      prt="$(instance_port "$d" "$defport")"
      pid=""; [ -f "$d/vm.pid" ] && pid="$(cat "$d/vm.pid" 2>/dev/null || true)"
      if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then st="up (pid $pid)"; else st="down"; fi
      img=""; [ -f "$d/vm.meta" ] && img="$(sed -n 's/^BASE_IMG=//p' "$d/vm.meta" | head -1)"
      printf '%-24s port=%-6s %-14s %s\n' "$nm" "$prt" "$st" "${img:+$(basename "$img")}"
    done
    [ "$found" = 1 ] || echo "vm: no instances under $SCRATCH"
    ;;
  forward) exec ssh "${SSH_OPTIONS[@]}" -o BatchMode=yes -W "$1" "root@$SSH_HOST" ;;
  ssh) exec "${SSH[@]}" "$@" ;;
  run) "${SSH[@]}" "$@" ;;
  put) "${SCP[@]}" "$1" "root@$SSH_HOST:$2" ;;
  get) "${SCP[@]}" "root@$SSH_HOST:$1" "$2" ;;
  putdir) tar -C "$1" -cf - . | "${SSH[@]}" "mkdir -p '$2' && tar -C '$2' -xf -" ;;
  *) sed -n '2,24p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
