#!/usr/bin/env bash
# usage: hurdbox sandbox up NAME [DIR [MOUNTPOINT]]  boot a cell with DIR mounted (default /workspace)
#        hurdbox sandbox run NAME CMD    run a command in the cell
#        hurdbox sandbox enter NAME      open an interactive shell
#        hurdbox sandbox status NAME     report cell readiness
#        hurdbox sandbox down NAME       delete the cell and its dedicated VM
#        hurdbox sandbox list            list locally managed cells
# Set HURDBOX_PROXY_CONFIG to opt in to a host-side proxy configuration.
# HURDBOX_PROXY_UPSTREAM_SCHEME defaults to https; use http for a local fixture.
# HURDBOX_MASK_FILE is an optional host file of extra first-boot cell masks.
# HURDBOX_PROXY_POLICY selects the proxy preset (allow-all|default-allowlist|deny-all).
# Without it, the first run in a workspace prompts and saves its selection.
# HURDBOX_PROXY_POLICY_FILE overrides the config-dir policy file for this cell.
set -euo pipefail
umask 077
source "$(dirname "${BASH_SOURCE[0]}")/env.sh"
source "$(dirname "${BASH_SOURCE[0]}")/policy.sh"

action=${1:-}
backend=${HURDBOX_CELL:-}
if [[ -z "$backend" && "$action" != list && "${2:-}" =~ ^[a-z0-9_-]+$ ]]; then
  backend_file="$SCRATCH/overlay-sandboxes/$2/backend"
  if [[ -f "$backend_file" ]]; then
    IFS= read -r backend < "$backend_file" || backend=
  fi
fi
case "${backend:-subhurd}" in
  podman) exec bash "$REPO_ROOT/scripts/sandbox-podman.sh" "$@" ;;
  subhurd) ;;
  *) echo "sandbox: unknown HURDBOX_CELL: ${backend:-}" >&2; exit 2 ;;
esac

vm="$REPO_ROOT/scripts/vm.sh"
state="$SCRATCH/overlay-sandboxes"
base=/var/lib/subhurds

fail() { echo "sandbox: $*" >&2; exit 1; }
usage() { sed -n '2,12s/^# //p' "$0" >&2; exit 2; }
guest() { timeout 60 "$vm" run "$@" </dev/null; }

process_info() {
  local stat
  local -a fields
  read -r stat < "/proc/$1/stat" || return 1
  read -ra fields <<< "${stat##*) }"
  printf '%s %s\n' "${fields[0]}" "${fields[19]}"
}

process_start() {
  local state start
  read -r state start < <(process_info "$1") || return 1
  printf '%s\n' "$start"
}

start_service() {
  local service=$1 ready=$2 pid started attempt
  shift 2
  nohup "$@" >"$cell/$service.log" 2>&1 </dev/null 9>&- &
  pid=$!
  started=$(process_start "$pid" 2>/dev/null) || started=
  printf '%s %s\n' "$pid" "$started" >"$cell/$service.pid"
  for ((attempt=0; attempt<40; attempt++)); do
    grep -q "$ready" "$cell/$service.log" && return
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.1
  done
  fail "$service failed to start: $(cat "$cell/$service.log")"
}

stop_service() {
  local service=$1 pid started attempt state
  if [[ -f "$cell/$service.pid" ]] && read -r pid started < "$cell/$service.pid" &&
     [[ "$pid" =~ ^[1-9][0-9]+$ && "$started" =~ ^[0-9]+$ &&
        "$(process_start "$pid" 2>/dev/null)" == "$started" ]]; then
    kill "$pid" 2>/dev/null || true
    for ((attempt=0; attempt<50; attempt++)); do
      state=$(process_info "$pid" 2>/dev/null) || break
      [[ "${state#* }" == "$started" && "${state%% *}" != Z ]] || break
      sleep 0.1
    done
    state=$(process_info "$pid" 2>/dev/null) || state=
    if [[ "${state#* }" == "$started" && "${state%% *}" != Z ]]; then
      kill -KILL "$pid" 2>/dev/null || true
      for ((attempt=0; attempt<20; attempt++)); do
        state=$(process_info "$pid" 2>/dev/null) || state=
        [[ "${state#* }" == "$started" && "${state%% *}" != Z ]] || break
        sleep 0.1
      done
    fi
    wait "$pid" 2>/dev/null || true
    state=$(process_info "$pid" 2>/dev/null) || state=
    if [[ "${state#* }" == "$started" && "${state%% *}" != Z ]]; then
      echo "sandbox: $service process $pid did not stop" >&2
      return 1
    fi
  fi
  return 0
}

cleanup() {
  local rc=0 relay_dir qemu_pid= vm_state_dir attempt
  stop_service proxy || rc=1
  stop_service 9p || rc=1
  if [[ -e "$cell/owns-vm" ]]; then
    vm_state_dir="$SCRATCH/$VM_NAME"
    [[ "$VM_NAME" != hurdbox ]] || vm_state_dir="$SCRATCH"
    [[ -f "$vm_state_dir/vm.pid" ]] && qemu_pid=$(cat "$vm_state_dir/vm.pid" 2>/dev/null || true)
    if ! "$vm" down; then
      echo "sandbox: vm down failed for $VM_NAME" >&2
      rc=1
    fi
    if [[ -n "$qemu_pid" ]] && kill -0 "$qemu_pid" 2>/dev/null; then
      kill -KILL "$qemu_pid" 2>/dev/null || true
      for ((attempt=0; attempt<30; attempt++)); do
        kill -0 "$qemu_pid" 2>/dev/null || break
        sleep 0.1
      done
      if kill -0 "$qemu_pid" 2>/dev/null; then
        echo "sandbox: qemu pid $qemu_pid did not stop" >&2
        rc=1
      fi
    fi
    for f in vm.pid vm.monitor.sock vm.snapshot.qcow2 vm.port vm.meta; do
      if [[ -e "$vm_state_dir/$f" ]]; then
        echo "sandbox: VM state file remains: $vm_state_dir/$f" >&2
        rc=1
      fi
    done
  fi
  if [[ -f "$cell/relays" ]]; then
    if read -r relay_dir < "$cell/relays" &&
       [[ "$relay_dir" =~ ^/tmp/opencode/hurdbox-relay\.[[:alnum:]]{6}$ ]]; then
      rm -f -- "$relay_dir/9p" "$relay_dir/proxy" || rc=1
      rmdir -- "$relay_dir" || rc=1
    else
      echo "sandbox: invalid relay record in $cell/relays" >&2
      rc=1
    fi
  fi
  if (( rc == 0 )); then
    rm -rf -- "$cell" || rc=1
  else
    echo "sandbox: cleanup incomplete; keeping $cell" >&2
  fi
  return "$rc"
}

allow_loopback() {
  local service=$1 port=$2
  # QEMU_EXTRA is split on whitespace by hurdkit; this relay path has none.
  printf '#!/usr/bin/env bash\nexec %q -N 127.0.0.1 %s\n' "$netcat" "$port" >"$relay_dir/$service"
  chmod 700 "$relay_dir/$service"
  net_options+=" -set netdev.net0.guestfwd=tcp:10.0.2.2:$port-cmd:$relay_dir/$service"
}

add_cell() {
  local mask_arg=
  [[ -n "${mask_guest:-}" ]] && mask_arg="--mask-file $mask_guest"
  timeout 85 "$vm" run "rc=0
    timeout --foreground 75 $base/bin/subhurd-add $mask_arg $name </dev/null >/tmp/hurdbox-add.log 2>&1 || rc=\$?
    cat /tmp/hurdbox-add.log
    exit \"\$rc\"" </dev/null
}

delete_cell() {
  # The VM is private to this cell, so collecting orphaned uppers is safe.
  guest "set -e
    slot=\$(awk '/^slot / {print \$2}' $base/$name/config)
    timeout 15 $base/bin/subhurd-del $name
    clean=0
    for attempt in 1 2 3 4 5; do
      timeout 15 $base/bin/subhurd-gc
      if test ! -e $base/$name && test ! -e $base/upper-store/upper/$name &&
         test ! -e $base/upper-store/work/$name && test ! -e $base/.slots/\"\$slot\"; then
        clean=1
        break
      fi
      sleep 1
    done
    if test \"\$clean\" != 1; then
      echo \"sandbox: cell residue after subhurd-del/gc\" >&2
      ls -ld $base/$name $base/upper-store/upper/$name $base/upper-store/work/$name \
        $base/.slots/\"\$slot\" 2>&1 >&2 || true
      exit 1
    fi"
}

connect_cell() {
  local deadline=$1 port
  local -a launcher=()
  shift
  [[ -z "$deadline" ]] || launcher=(timeout "$deadline")
  port=$(cat "$cell/splice-port")
  [[ "$port" =~ ^[0-9]{1,5}$ ]] || fail "invalid splice port for $name"
  "${launcher[@]}" ssh -i "$HURDKIT/img/keys/root_p384" -p "$port" \
    -o BatchMode=yes -o IdentitiesOnly=yes -o ConnectTimeout=10 \
    -o ServerAliveInterval=10 -o ServerAliveCountMax=3 -o TCPKeepAlive=yes \
    -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR \
    -o "ProxyCommand=$(printf '%q ' "$vm" forward "127.0.0.1:$port")" \
    "$@" root@127.0.0.1 "${remote[@]}"
}

action=${1:-}
if [[ "$action" == list && $# == 1 ]]; then
  for entry in "$state"/*/vm; do
    [[ -f "$entry" ]] || continue
    entry=${entry%/vm}
    printf '%s\n' "${entry##*/}"
  done
  exit 0
fi
name=${2:-}
case "$name" in
  ''|*[!a-z0-9_-]*|-*|*-|eph-*) usage ;;
esac
cell="$state/$name"
shift 2

if [[ "$action" == up || "$action" == down ]]; then
  mkdir -p "$state"
  exec 9>"$state/.lock"
  flock -x 9
fi

if [[ "$action" == up ]]; then
  [[ $# -le 2 ]] || usage
  workspace=$(cd -- "${1:-.}" && pwd -P)
  mountpoint=${2:-/workspace}
  [[ "$mountpoint" == /* && "$mountpoint" != / ]] ||
    fail "cell mount point must be an absolute path other than /"
  outside_workspace() {
    case "$(realpath -m -- "$1")" in
      "$workspace"|"${workspace%/}/"*) return 1 ;;
    esac
  }
  proxy_config="${HURDBOX_PROXY_CONFIG:-}"
  if [[ -n "$proxy_config" ]]; then
    proxy_config=$(cd -- "$proxy_config" && pwd -P)
    for config_path in "$proxy_config" "$proxy_config/policy" "$proxy_config/secrets"; do
      outside_workspace "$config_path" ||
        fail "proxy configuration must be outside the shared workspace"
    done
  fi
  proxy_policy_file=
  if [[ -n "${HURDBOX_PROXY_POLICY_FILE:-}" ]]; then
    [[ -f "$HURDBOX_PROXY_POLICY_FILE" && -r "$HURDBOX_PROXY_POLICY_FILE" ]] ||
      fail "per-cell policy file is not readable: $HURDBOX_PROXY_POLICY_FILE"
    proxy_policy_file=$(realpath -m -- "$HURDBOX_PROXY_POLICY_FILE")
    outside_workspace "$proxy_policy_file" ||
      fail "per-cell policy file must be outside the shared workspace"
  fi
  if [[ -n "${HURDBOX_PROXY_POLICY:-}" ]]; then
    proxy_policy=$HURDBOX_PROXY_POLICY
  elif [[ -z "$proxy_config" ]]; then
    proxy_policy=default-allowlist
  elif [[ -n "$proxy_policy_file" ]]; then
    proxy_policy=$(workspace_policy_get "$proxy_config" "$workspace" || printf '%s\n' default-allowlist)
  else
    if ! proxy_policy=$(workspace_policy_get "$proxy_config" "$workspace"); then
      proxy_policy=$(prompt_workspace_policy "$proxy_config" "$workspace") ||
        fail "could not select a network policy for new workspace '$workspace'"
    fi
  fi
  policy_is_preset "$proxy_policy" ||
    fail "invalid HURDBOX_PROXY_POLICY: $proxy_policy (want allow-all, default-allowlist, or deny-all)"
  export VM_NAME="${VM_NAME:-hurdbox-$name}"
  case "$VM_NAME" in
    ''|*[!A-Za-z0-9._-]*|.*) fail "invalid VM name: $VM_NAME" ;;
  esac
  vm_state="$SCRATCH/$VM_NAME"
  [[ "$VM_NAME" != hurdbox ]] || vm_state="$SCRATCH"
  [[ ! -e "$vm_state/vm.meta" && ! -e "$vm_state/vm.pid" ]] ||
    fail "VM '$VM_NAME' is already allocated"
  netcat=$(command -v nc) || fail "OpenBSD nc is required for restricted VM networking"
  mkdir "$cell" || fail "'$name' already exists"
  printf 'subhurd\n' >"$cell/backend"
  trap 'rc=$?; if (( rc )); then cleanup; fi; exit "$rc"' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  # A collision fails at bind, before the cell is booted.
  p9_port=$((5700 + $(printf '%s' "$VM_NAME" | cksum | cut -d' ' -f1) % 400))
  start_service 9p '^9p-server: serving ' \
    python3 "$HURDKIT/toolchain/9p-server.py" "$workspace" "127.0.0.1:$p9_port"
  mkdir -p /tmp/opencode
  relay_dir=$(mktemp -d /tmp/opencode/hurdbox-relay.XXXXXX)
  printf '%s\n' "$relay_dir" >"$cell/relays"
  net_options='-set netdev.net0.restrict=on -set netdev.net0.ipv6=off'
  allow_loopback 9p "$p9_port"
  if [[ -n "$proxy_config" ]]; then
    proxy_args=(python3 "$REPO_ROOT/proxy/credproxy.py" --listen 127.0.0.1:0
      --policy "$proxy_policy" --config-dir "$proxy_config"
      --upstream-scheme "${HURDBOX_PROXY_UPSTREAM_SCHEME:-https}")
    [[ -z "$proxy_policy_file" ]] || proxy_args+=(--policy-file "$proxy_policy_file")
    start_service proxy '^credproxy: listening on ' "${proxy_args[@]}"
    proxy_port=$(sed -n 's/^credproxy: listening on 127\.0\.0\.1:\([0-9]\{1,5\}\) .*/\1/p' "$cell/proxy.log")
    [[ "$proxy_port" =~ ^[1-9][0-9]{0,4}$ ]] || fail "proxy did not report a listener port"
    printf '%s\n' "$proxy_port" >"$cell/proxy-port"
    allow_loopback proxy "$proxy_port"
  fi

  export BASE_IMG="${BASE_IMG:-$HURDKIT/img/hurd.vm.qcow2}" CPU_NUM="${CPU_NUM:-2}"
  touch "$cell/owns-vm"
  AUX_DISK_SIZE_GB= HOSTFWDS= QEMU_EXTRA="$net_options" "$vm" up </dev/null 9>&-
  printf '%s %s\n' "$VM_NAME" "$(cat "$vm_state/vm.port")" >"$cell/vm"
  mask_guest=
  if [[ -n "${HURDBOX_MASK_FILE:-}" ]]; then
    [[ -f "$HURDBOX_MASK_FILE" && -r "$HURDBOX_MASK_FILE" ]] ||
      fail "mask file is not readable: $HURDBOX_MASK_FILE"
    mask_guest="/tmp/hurdbox-mask-$name"
    timeout 60 "$vm" put "$HURDBOX_MASK_FILE" "$mask_guest" </dev/null 9>&-
  fi
  bash "$REPO_ROOT/scripts/deploy-subhurd.sh" </dev/null 9>&-

  if [[ -n "${HURDBOX_PRE_CELL_HOOK:-}" ]]; then
    bash "$HURDBOX_PRE_CELL_HOOK" "$vm" "${HURDBOX_STAGE_DIR:?}" >&2 ||
      fail "pre-cell hook failed"
  fi

  guest "nohup sh -c '$base/bin/subhurd-net-setup --apply </dev/null; echo NET_RC:\$?' \
    </dev/null >/tmp/hurdbox-net.log 2>&1 &"
  ready=false
  for ((attempt=0; attempt<30; attempt++)); do
    if timeout 4 "$vm" run 'grep -qx NET_RC:0 /tmp/hurdbox-net.log' </dev/null 2>/dev/null; then
      ready=true
      break
    fi
    sleep 1
  done
  "$ready" || fail "network setup failed: $(guest 'cat /tmp/hurdbox-net.log')"
  if ! add_cell >"$cell/boot.log" 2>&1; then
    cat "$cell/boot.log" >&2
    grep -q 'overlayfs: mounting read-only:' "$cell/boot.log" || fail "cell boot failed"
    echo "sandbox: retrying with a fresh overlay upper" >&2
    delete_cell
    add_cell
  else
    cat "$cell/boot.log"
  fi
  guest "awk '/^port / {print \$2}' $base/$name/config" >"$cell/splice-port"

  mount_q=$(printf '%q' "$mountpoint")
  remote=("set -e
    mkdir -p $mount_q || { echo \"sandbox: mkdir $mount_q failed\" >&2; exit 1; }
    settrans -ca $mount_q /hurd/9pfs 10.0.2.2:$p9_port </dev/null >/tmp/hurdbox-9p.log 2>&1 ||
      { cat /tmp/hurdbox-9p.log >&2; exit 1; }
    ls -a $mount_q >/dev/null || { echo \"sandbox: listing $mount_q failed\" >&2; exit 1; }")
  mount_rc=0
  connect_cell 35 -n || mount_rc=$?
  if (( mount_rc )); then
    echo "sandbox: workspace mount command exited $mount_rc" >&2
    guest "cat /tmp/hurdbox-9p.log 2>&1 || true; ls -ld $mount_q 2>&1 || true" >&2 || true
    fail "could not mount workspace for '$name'"
  fi
  if [[ -n "$proxy_config" ]]; then
    echo "sandbox: provider proxy at http://10.0.2.2:$proxy_port"
  fi
  echo "sandbox: up ($name, $workspace -> $mountpoint)"
  exit 0
fi

[[ -f "$cell/vm" ]] || fail "'$name' is not running"
read -r VM_NAME SSH_PORT < "$cell/vm"
export VM_NAME SSH_PORT
remote=()
case "$action" in
  run)
    [[ $# -gt 0 ]] || usage
    if [[ $# == 1 ]]; then remote=("$1"); else remote=("$(printf '%q ' "$@")"); fi
    if [[ -f "$cell/proxy-port" ]]; then
      proxy_port=$(cat "$cell/proxy-port")
      [[ "$proxy_port" =~ ^[1-9][0-9]{0,4}$ ]] || fail "invalid proxy port for $name"
      remote=("export HURDBOX_PROXY_URL=http://10.0.2.2:$proxy_port; ${remote[0]}")
    fi
    tty=()
    [[ -t 0 ]] && tty=(-t)
    connect_cell '' "${tty[@]}"
    ;;
  enter)
    [[ $# == 0 ]] || usage
    if [[ -f "$cell/proxy-port" ]]; then
      proxy_port=$(cat "$cell/proxy-port")
      [[ "$proxy_port" =~ ^[1-9][0-9]{0,4}$ ]] || fail "invalid proxy port for $name"
      remote=("export HURDBOX_PROXY_URL=http://10.0.2.2:$proxy_port; exec \"\${SHELL:-/bin/bash}\" -i")
    fi
    connect_cell '' -t
    ;;
  status)
    [[ $# == 0 ]] || usage
    guest "$base/bin/subhurd-status $name"
    ;;
  down)
    [[ $# == 0 ]] || usage
    rc=0
    read -r cell_vm_name _ < "$cell/vm"
    vm_state_dir="$SCRATCH/$cell_vm_name"
    [[ "$cell_vm_name" != hurdbox ]] || vm_state_dir="$SCRATCH"
    qemu_pid=$(cat "$vm_state_dir/vm.pid" 2>/dev/null || true)
    if [[ -n "$qemu_pid" ]] && kill -0 "$qemu_pid" 2>/dev/null; then
      if timeout 12 "$vm" run true </dev/null >/dev/null 2>&1; then
        delete_cell || rc=$?
      else
        echo "sandbox: VM for $name is not responding; discarding its state" >&2
      fi
    else
      echo "sandbox: VM for $name is not running; discarding its state" >&2
    fi
    cleanup || rc=1
    (( rc == 0 )) || fail "cell cleanup failed"
    echo "sandbox: down ($name)"
    ;;
  *) usage ;;
esac
