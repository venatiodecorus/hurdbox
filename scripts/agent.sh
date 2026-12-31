#!/usr/bin/env bash
# Launch a coding agent in a fresh restricted cell. See agents.d/<agent>.sh.
#
# The host working directory is mounted at the same path in the cell, the
# credential proxy supplies provider URLs and injects real keys on the host,
# and the cell and its dedicated VM are torn down when the agent exits.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/env.sh"
export HURDBOX_CELL="${HURDBOX_CELL:-subhurd}"

fail() { echo "agent: $*" >&2; exit 1; }
usage() {
  echo "usage: hurdbox <agent> [ARGS...]" >&2
  echo "agents:" >&2
  local d f
  d="${HURDBOX_AGENTS_DIR:-$REPO_ROOT/agents.d}"
  for f in "$d"/*.sh; do
    [[ -f "$f" ]] || continue
    f=${f##*/}
    echo "  ${f%.sh}" >&2
  done
  exit 2
}

agent=${1:-}
if [[ $# -gt 0 ]]; then shift; fi
[[ -n "$agent" ]] || usage
case "$agent" in
  -*|*[!A-Za-z0-9_-]*) usage ;;
esac
agents_dir="${HURDBOX_AGENTS_DIR:-$REPO_ROOT/agents.d}"
definition="$agents_dir/$agent.sh"
[[ -f "$definition" && -r "$definition" ]] || usage

AGENT_CMD=()
AGENT_ENV=()
AGENT_MASKS=()
AGENT_PRELUDE=
# shellcheck source=/dev/null
source "$definition"
(( ${#AGENT_CMD[@]} )) || fail "$agent does not define AGENT_CMD"

workspace=$(pwd -P)
[[ "$workspace" != / ]] || fail "cannot run an agent from /"
[[ "$workspace" != *$'\n'* ]] || fail "workspace path must not contain a newline"

export HURDBOX_PROXY_CONFIG="${HURDBOX_PROXY_CONFIG:-${HURDBOX_CONFIG:-$HOME/.config/hurdbox}}"
mkdir -p -- "$HURDBOX_PROXY_CONFIG"
chmod 700 "$HURDBOX_PROXY_CONFIG" 2>/dev/null || true

name="agent-${agent}-$$"
state="$SCRATCH/overlay-sandboxes"
stage_tmp=
mask_tmp=

cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  if [[ -d "$state/$name" ]]; then
    if ! timeout 150 "$REPO_ROOT/scripts/sandbox.sh" down "$name" >&2; then
      echo "agent: teardown failed for $name" >&2
      if (( rc == 0 )); then rc=1; fi
    fi
  fi
  [[ -z "$stage_tmp" ]] || rm -rf -- "$stage_tmp"
  [[ -z "$mask_tmp" ]] || rm -f -- "$mask_tmp"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if (( ${#AGENT_MASKS[@]} )); then
  mask_tmp=$(mktemp "${TMPDIR:-/tmp}/hurdbox-agent-mask.XXXXXX")
  for mask_path in "${AGENT_MASKS[@]}"; do
    [[ "$mask_path" == /* && "$mask_path" != *$'\n'* ]] ||
      fail "invalid mask path: $mask_path"
    printf '%s\n' "$mask_path" >>"$mask_tmp"
  done
  export HURDBOX_MASK_FILE="$mask_tmp"
else
  unset HURDBOX_MASK_FILE
fi

if declare -F agent_stage >/dev/null; then
  export REPO_ROOT
  stage_tmp=$(mktemp -d "${SCRATCH}/agent-stage.XXXXXX")
  stage_hook="$stage_tmp/hook.sh"
  printf 'source %q\nagent_stage "$1" "$2"\n' "$definition" >"$stage_hook"
  export HURDBOX_PRE_CELL_HOOK="$stage_hook" HURDBOX_STAGE_DIR="$stage_tmp"
fi
"$REPO_ROOT/scripts/sandbox.sh" up "$name" "$workspace" "$workspace" >&2

remote_cmd="cd -- $(printf '%q' "$workspace")
: \"\${HURDBOX_PROXY_URL:?credential proxy is required}\"
export OPENAI_API_KEY=dummy
export OPENAI_BASE_URL=\"\$HURDBOX_PROXY_URL/api.openai.com/v1\"
export ANTHROPIC_API_KEY=dummy
export ANTHROPIC_BASE_URL=\"\$HURDBOX_PROXY_URL/api.anthropic.com\"
"
for env_entry in "${AGENT_ENV[@]}"; do
  remote_cmd+="export $(printf '%q' "$env_entry")"$'\n'
done
if [[ -n "$AGENT_PRELUDE" ]]; then
  remote_cmd+="$AGENT_PRELUDE"$'\n'
fi
cmd_words=()
for word in "${AGENT_CMD[@]}" "$@"; do
  cmd_words+=("$(printf '%q' "$word")")
done
remote_cmd+="exec ${cmd_words[*]}"$'\n'

rc=0
"$REPO_ROOT/scripts/sandbox.sh" run "$name" "$remote_cmd" || rc=$?
exit "$rc"
