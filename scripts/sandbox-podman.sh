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
# Set HURDBOX_PODMAN_AUX_DISK_GB=<GB> to attach an ext2 aux disk for the
# Podman graphroot and staged agents (/opt/hurdbox); default uses the VM root.
# HURDBOX_PODMAN_MIN_FREE_MB (default 256) fails preflight below that free space;
# HURDBOX_PODMAN_WARN_FREE_MB (default 512) warns below it.
# Cell backend: Podman Hurd container inside the dedicated Hurd VM.
set -euo pipefail
umask 077
source "$(dirname "${BASH_SOURCE[0]}")/env.sh"
source "$(dirname "${BASH_SOURCE[0]}")/policy.sh"

vm="$REPO_ROOT/scripts/vm.sh"
state="$SCRATCH/overlay-sandboxes"

fail() { echo "sandbox: $*" >&2; exit 1; }
usage() { sed -n '2,18s/^# //p' "$0" >&2; exit 2; }
guest() { timeout 60 "$vm" run "$@" </dev/null; }

check_podman_space() {
  local free_mb min_free_mb="${HURDBOX_PODMAN_MIN_FREE_MB:-256}"
  local warn_free_mb="${HURDBOX_PODMAN_WARN_FREE_MB:-512}"
  [[ "$min_free_mb" =~ ^[1-9][0-9]*$ ]] ||
    fail "HURDBOX_PODMAN_MIN_FREE_MB must be a positive integer: $min_free_mb"
  [[ "$warn_free_mb" =~ ^[1-9][0-9]*$ ]] ||
    fail "HURDBOX_PODMAN_WARN_FREE_MB must be a positive integer: $warn_free_mb"
  free_mb=$(guest "df -Pk /opt/hurdbox | awk 'NR==2 {print int(\$4/1024)}'") ||
    fail "could not check free space on /opt/hurdbox"
  [[ "$free_mb" =~ ^[0-9]+$ ]] ||
    fail "could not parse free space on /opt/hurdbox: '$free_mb'"
  if (( free_mb < min_free_mb )); then
    fail "podman preflight: ${free_mb} MB free on /opt/hurdbox, below required ${min_free_mb} MB (use HURDBOX_PODMAN_AUX_DISK_GB=<GB> or a smaller image)"
  fi
  if (( free_mb < warn_free_mb )); then
    echo "sandbox: warning: ${free_mb} MB free on /opt/hurdbox (< ${warn_free_mb} MB); container start may exhaust disk" >&2
  fi
}

reset_podman_storage() {
  guest "set -e
    timeout 20 /usr/local/bin/podman rm -f cell >/dev/null 2>&1 || true
    timeout 30 /usr/local/bin/podman system reset -f >/tmp/hurdbox-reset.log 2>&1
    for dir in /opt/hurdbox/podman-storage/vfs/dir/*; do
      test ! -e "\$dir" || { echo "sandbox: orphaned vfs clone: \$dir" >&2; exit 1; }
    done"
}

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
    for f in vm.pid vm.monitor.sock vm.snapshot.qcow2 vm.aux.qcow2 vm.port vm.meta; do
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

ssh_vm() {
  local deadline=$1 tty=$2 remote_cmd=$3 port
  local -a launcher=() tty_arg=()
  [[ -z "$deadline" ]] || launcher=(timeout "$deadline")
  read -r _ port < "$cell/vm"
  [[ "$port" =~ ^[0-9]{1,5}$ ]] || fail "invalid VM port for $name"
  [[ "$tty" == 0 ]] || tty_arg=(-t)
  "${launcher[@]}" ssh -i "$HURDKIT/img/keys/root_p384" -p "$port" \
    -o BatchMode=yes -o IdentitiesOnly=yes -o ConnectTimeout=10 \
    -o ServerAliveInterval=10 -o ServerAliveCountMax=3 -o TCPKeepAlive=yes \
    -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR \
    "${tty_arg[@]}" root@127.0.0.1 "$remote_cmd"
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
  mask_paths=()
  if [[ -n "${HURDBOX_MASK_FILE:-}" ]]; then
    [[ -f "$HURDBOX_MASK_FILE" && -r "$HURDBOX_MASK_FILE" ]] ||
      fail "mask file is not readable: $HURDBOX_MASK_FILE"
    while IFS= read -r line || [[ -n "$line" ]]; do
      [[ -n "$line" ]] && mask_paths+=("$line")
    done <"$HURDBOX_MASK_FILE"
  fi
  aux_gb="${HURDBOX_PODMAN_AUX_DISK_GB:-}"
  if [[ -n "$aux_gb" && ! "$aux_gb" =~ ^[1-9][0-9]*$ ]]; then
    fail "HURDBOX_PODMAN_AUX_DISK_GB must be a positive integer: $aux_gb"
  fi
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
  printf 'podman\n' >"$cell/backend"
  trap 'rc=$?; if (( rc )); then cleanup; fi; exit "$rc"' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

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
  AUX_DISK_SIZE_GB="$aux_gb" AUX_REUSE=0 AUX_IMG="$vm_state/vm.aux.qcow2" \
    HOSTFWDS= QEMU_EXTRA="$net_options" "$vm" up </dev/null 9>&-
  printf '%s %s\n' "$VM_NAME" "$(cat "$vm_state/vm.port")" >"$cell/vm"

  if [[ -n "$aux_gb" ]]; then
    guest "set -e
      mkdir -p /opt/hurdbox
      settrans -ca /opt/hurdbox /hurd/ext2fs /dev/wd1 >/tmp/hurdbox-aux.log 2>&1 </dev/null
      test \"\$(df -Pk /opt/hurdbox | awk 'NR==2 {print \$1}')\" = /dev/wd1" ||
      { guest 'cat /tmp/hurdbox-aux.log 2>&1 || true' >&2 || true; fail "could not mount Podman aux disk at /opt/hurdbox"; }
  fi

  image_ref=$(bash "$REPO_ROOT/scripts/deploy-podman.sh" 2>"$cell/deploy.log") ||
    { cat "$cell/deploy.log" >&2; fail "podman deploy failed"; }
  [[ -n "$image_ref" ]] || fail "podman deploy did not produce an image reference"
  printf '%s\n' "$image_ref" >"$cell/image-ref"
  printf '%s\n' "$mountpoint" >"$cell/mountpoint"

  if [[ -n "${HURDBOX_PRE_CELL_HOOK:-}" ]]; then
    bash "$HURDBOX_PRE_CELL_HOOK" "$vm" "${HURDBOX_STAGE_DIR:?}" >&2 ||
      fail "pre-cell hook failed"
  fi
  check_podman_space

  mount_q=$(printf '%q' "$mountpoint")
  mount_cmd="set -e
    mkdir -p -- $mount_q || { echo \"sandbox: mkdir mount point failed\" >&2; exit 1; }
    settrans -ca $mount_q /hurd/9pfs 10.0.2.2:$p9_port </dev/null >/tmp/hurdbox-9p.log 2>&1 ||
      { cat /tmp/hurdbox-9p.log >&2; exit 1; }
    ls -a -- $mount_q >/dev/null || { echo \"sandbox: listing workspace failed\" >&2; exit 1; }"
  if ! timeout 60 "$vm" run "$mount_cmd" </dev/null >"$cell/mount.log" 2>&1; then
    cat "$cell/mount.log" >&2
    guest "cat /tmp/hurdbox-9p.log 2>&1 || true; ls -ld $mount_q 2>&1 || true" >&2 || true
    fail "could not mount workspace for '$name'"
  fi

  img_q=$(printf '%q' "$image_ref")
  vol_q=$(printf '%q' "$mountpoint:$mountpoint:rw")
  agent_q=$(printf '%q' "/opt/hurdbox/agents:/opt/hurdbox/agents:ro")
  label_q=$(printf '%q' "io.hurdbox.cell=$name")
  # runsc normally backs /tmp with an internal tmpfs, but skips that when a
  # nested bind mount (a same-path workspace under /tmp) makes /tmp non-empty.
  # Ask for the tmpfs explicitly so agent state on /tmp (e.g. Crush SQLite WAL)
  # is not on 9pfs; skip it only when /tmp itself is the workspace mount.
  tmpfs_arg=
  [[ "$mountpoint" == /tmp ]] || tmpfs_arg="--tmpfs /tmp"
  start_cmd="set -e
    mkdir -p /opt/hurdbox/agents
    /usr/local/bin/podman run -d --name cell --label $label_q $tmpfs_arg --init --network=host \
      --workdir $mount_q -v $vol_q -v $agent_q $img_q /bin/sleep 2147483647"
  if ! timeout 180 "$vm" run "$start_cmd" </dev/null >"$cell/container.id" 2>&1; then
    cat "$cell/container.id" >&2
    reset_podman_storage || echo "sandbox: podman storage cleanup failed for '$name'" >&2
    fail "podman container start failed for '$name'"
  fi
  status=
  for ((attempt=0; attempt<20; attempt++)); do
    status=$(guest "/usr/local/bin/podman inspect -f '{{.State.Status}}' cell 2>/dev/null" || true)
    [[ "$status" == running ]] && break
    sleep 0.5
  done
  if [[ "$status" != running ]]; then
    reset_podman_storage || echo "sandbox: podman storage cleanup failed for '$name'" >&2
    fail "podman container for '$name' is not running (status '$status')"
  fi

  if (( ${#mask_paths[@]} )); then
    mask_script=
    for mask_path in "${mask_paths[@]}"; do
      mask_dir=$(dirname -- "$mask_path")
      qdir=$(printf '%q' "$mask_dir")
      qpath=$(printf '%q' "$mask_path")
      mask_script+="mkdir -p -- $qdir; : > $qpath; "
    done
    mask_q=$(printf '%q' "$mask_script")
    if ! timeout 60 "$vm" run "/usr/local/bin/podman exec cell /bin/sh -c $mask_q" </dev/null >/dev/null 2>&1; then
      fail "could not apply cell masks for '$name'"
    fi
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
case "$action" in
  run)
    [[ $# -gt 0 ]] || usage
    if [[ $# == 1 ]]; then cmd=$1; else cmd=$(printf '%q ' "$@"); fi
    mountpoint=$(cat "$cell/mountpoint")
    podman_args=(/usr/local/bin/podman exec -i)
    tty=0
    if [[ -t 0 ]]; then tty=1; podman_args+=(-t); fi
    podman_args+=(-w "$mountpoint")
    if [[ -f "$cell/proxy-port" ]]; then
      proxy_port=$(cat "$cell/proxy-port")
      [[ "$proxy_port" =~ ^[1-9][0-9]{0,4}$ ]] || fail "invalid proxy port for $name"
      podman_args+=(-e "HURDBOX_PROXY_URL=http://10.0.2.2:$proxy_port")
    fi
    podman_args+=(cell /bin/sh -c "$cmd")
    remote_cmd=$(printf '%q ' "${podman_args[@]}")
    ssh_vm '' "$tty" "$remote_cmd"
    ;;
  enter)
    [[ $# == 0 ]] || usage
    mountpoint=$(cat "$cell/mountpoint")
    podman_args=(/usr/local/bin/podman exec -it -w "$mountpoint")
    if [[ -f "$cell/proxy-port" ]]; then
      proxy_port=$(cat "$cell/proxy-port")
      [[ "$proxy_port" =~ ^[1-9][0-9]{0,4}$ ]] || fail "invalid proxy port for $name"
      podman_args+=(-e "HURDBOX_PROXY_URL=http://10.0.2.2:$proxy_port")
    fi
    podman_args+=(cell /bin/bash -i)
    remote_cmd=$(printf '%q ' "${podman_args[@]}")
    ssh_vm '' 1 "$remote_cmd"
    ;;
  status)
    [[ $# == 0 ]] || usage
    remote_cmd=$(printf '%q ' /usr/local/bin/podman inspect --format '{{.State.Status}}' cell)
    status=$(ssh_vm 20 0 "$remote_cmd") || fail "cell status failed for '$name'"
    echo "sandbox: podman $name: $status"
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
        guest "set -e
          timeout 45 /usr/local/bin/podman rm -f cell >/tmp/hurdbox-rm.log 2>&1 || true
          if test -n \"\$(timeout 10 /usr/local/bin/podman ps -aq 2>/dev/null)\"; then
            echo 'sandbox: podman containers remain after rm' >&2
            exit 1
          fi" || rc=$?
        if (( rc == 0 )); then
          reset_podman_storage || rc=$?
        fi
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
