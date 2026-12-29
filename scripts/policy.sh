#!/usr/bin/env bash
# Workspace network-policy presets. Source from bash scripts; all messages go
# to stderr so prompt callers can capture the chosen preset on stdout.

POLICY_PRESETS=(allow-all default-allowlist deny-all)

policy_is_preset() {
  case "${1:-}" in
    allow-all|default-allowlist|deny-all) return 0 ;;
    *) return 1 ;;
  esac
}

policy_workspace_file() {
  local config_dir=$1 workspace=$2 key
  key=$(printf '%s' "$workspace" | sha256sum | cut -d' ' -f1)
  printf '%s/workspaces/%s.policy\n' "$config_dir" "$key"
}

workspace_policy_get() {
  local config_dir=$1 workspace=$2 file preset
  file=$(policy_workspace_file "$config_dir" "$workspace") || return 1
  [[ -f "$file" ]] || return 1
  IFS= read -r preset <"$file" || return 1
  policy_is_preset "$preset" || return 1
  printf '%s\n' "$preset"
}

workspace_policy_set() {
  local config_dir=$1 workspace=$2 preset=$3 dir file
  dir="$config_dir/workspaces"
  file=$(policy_workspace_file "$config_dir" "$workspace") || return 1
  mkdir -p -- "$dir" && chmod 700 -- "$dir" 2>/dev/null || return 1
  printf '%s\n%s\n' "$preset" "$workspace" >"$file.tmp" || return 1
  chmod 600 -- "$file.tmp" 2>/dev/null || true
  mv -- "$file.tmp" "$file"
}

prompt_workspace_policy() {
  local config_dir=$1 workspace=$2 choice attempt
  [[ -n "$workspace" ]] || return 1
  echo "hurdbox: new workspace: $workspace" >&2
  echo "hurdbox: select a network security posture:" >&2
  echo "  1) allow-all          all outbound traffic allowed" >&2
  echo "  2) default-allowlist  default deny, common AI provider endpoints allowed" >&2
  echo "  3) deny-all           all outbound traffic denied unless explicitly allowed" >&2
  for attempt in 1 2 3; do
    printf 'hurdbox: choice [2]: ' >&2
    if ! IFS= read -r choice; then
      echo >&2
      echo "hurdbox: no choice read; run interactively or set HURDBOX_PROXY_POLICY=allow-all|default-allowlist|deny-all" >&2
      return 1
    fi
    case "${choice:-2}" in
      1|allow-all|open) choice=allow-all ;;
      2|default-allowlist|default|allowlist|balanced) choice=default-allowlist ;;
      3|deny-all|locked) choice=deny-all ;;
      *) echo "hurdbox: invalid choice: ${choice:-<empty>}" >&2; continue ;;
    esac
    workspace_policy_set "$config_dir" "$workspace" "$choice" || {
      echo "hurdbox: could not save workspace policy under $config_dir" >&2
      return 1
    }
    printf '%s\n' "$choice"
    return 0
  done
  echo "hurdbox: too many invalid choices" >&2
  return 1
}
