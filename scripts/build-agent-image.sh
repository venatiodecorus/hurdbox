#!/usr/bin/env bash
# Build and save the minimal Linux agent image loaded by Podman cells.
# Output path defaults to $HURDBOX_PODMAN_CACHE/agent-image.tar (or
# HURDBOX_PODMAN_IMAGE_TAR).
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/env.sh"

cache="${HURDBOX_PODMAN_CACHE:-/tmp/opencode/hurdbox-podman-cache}"
out="${HURDBOX_PODMAN_IMAGE_TAR:-$cache/agent-image.tar}"
image="${HURDBOX_AGENT_IMAGE:-hurdbox-agent:latest}"

command -v docker >/dev/null 2>&1 ||
  { echo "build-agent-image: docker is required to build $image" >&2; exit 1; }
mkdir -p "$(dirname "$out")"
echo "hurdbox: building $image from $REPO_ROOT/image/agent" >&2
docker build -t "$image" "$REPO_ROOT/image/agent" >&2
tmp=$(mktemp "$(dirname "$out")/.agent-image.XXXXXX")
trap 'rm -f "$tmp"' EXIT
docker save -o "$tmp" "$image"
mv "$tmp" "$out"
trap - EXIT
printf '%s\n' "$out"
