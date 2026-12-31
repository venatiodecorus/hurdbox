#!/usr/bin/env bash
# Real-binary Go core smoke test: auto-start, config/secrets, events, restart, stop.
set -euo pipefail
cd "$(dirname "$0")/.."

box="$PWD/bin/hurdbox-go"
scratch=$(mktemp -d /tmp/opencode/hurdbox-core-cli.XXXXXX)
export SCRATCH="$scratch"
export HURDBOX_CONFIG="$scratch/config"
mkdir -p "$scratch/workspace"

cleanup() {
  rc=$?
  "$box" daemon stop --force >/dev/null 2>&1 || true
  if (( rc == 0 )); then
    rm -rf "$scratch"
  else
    echo "go core CLI test scratch kept at $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

[[ -x "$box" ]] || { echo "build $box first (make build)" >&2; exit 1; }
out=$("$box" config show --json)
grep -F '"revision": 1' <<<"$out" >/dev/null
status=$("$box" daemon status --json)
grep -F '"api_version": 1' <<<"$status" >/dev/null
[[ -S "$scratch/daemon.sock" ]]
[[ -f "$scratch/daemon.pid" ]]

printf '%s\n' 'fixture-secret-never-print' | "$box" config secret set api.example.com >/dev/null
[[ "$("$box" config secret list)" == api.example.com ]]
! "$box" config secret list | grep -F 'fixture-secret-never-print' >/dev/null
[[ "$(stat -c %a "$HURDBOX_CONFIG/secrets.toml")" == 600 ]]
"$box" config secret delete api.example.com >/dev/null
[[ -z "$("$box" config secret list)" ]]

"$box" config policy allow api.example.com >/dev/null
"$box" config policy deny blocked.example >/dev/null
(cd "$scratch/workspace" && "$box" config policy preset deny-all >/dev/null)
[[ "$(cd "$scratch/workspace" && "$box" config policy preset)" == deny-all ]]
"$box" config show | grep -F 'api.example.com' >/dev/null
"$box" config show | grep -F 'preset = "deny-all"' >/dev/null
"$box" sandbox list --json | grep -F '"cells": []' >/dev/null

"$box" daemon stop >/dev/null
for _ in $(seq 1 50); do
  [[ ! -S "$scratch/daemon.sock" && ! -e "$scratch/daemon.pid" ]] && break
  sleep 0.1
done
[[ ! -S "$scratch/daemon.sock" ]]
[[ ! -e "$scratch/daemon.pid" ]]
! "$box" daemon status >/dev/null 2>&1

# A later client auto-starts a fresh daemon and sees persisted config.
[[ "$(cd "$scratch/workspace" && "$box" config policy preset)" == deny-all ]]
"$box" daemon stop >/dev/null
for _ in $(seq 1 50); do
  [[ ! -S "$scratch/daemon.sock" ]] && break
  sleep 0.1
done
[[ ! -S "$scratch/daemon.sock" ]]
printf 'GO_CORE_CLI_TEST_OK\n'
