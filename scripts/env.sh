# Single source of truth for this repo's paths. Source it; never hand-set these.
#   HURDKIT  the hurdkit checkout — read-only for us (never edited, never pushed from here)
#   SCRATCH  throwaway VM files (overlays, pidfile, serial log) — never inside hurdkit
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export HURDKIT="${HURDKIT:-$(cd "$REPO_ROOT/../hurdkit" && pwd)}"
export SCRATCH="${SCRATCH:-/tmp/opencode/hurdbox}"
