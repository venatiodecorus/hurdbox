#!/usr/bin/env bash
# Summarize a TAP file: counts plus every failure with its first error line, so triage
# can start without scrolling the raw log.
#   scripts/summarize-tap.sh results/suite-*.tap
set -euo pipefail
[ $# -ge 1 ] || { echo "usage: $0 <suite.tap>" >&2; exit 2; }
f=$1
pass=$(grep -ac "^ok " "$f" || true)
fail=$(grep -ac "^not ok " "$f" || true)
skip=$(grep -ac "^ok .* # SKIP" "$f" || true)
todo=$(grep -ac "^not ok .* # TODO" "$f" || true)
echo "pass=$pass fail=$fail skip=$skip todo=$todo  ($f)"
echo "=== failures (first error line each):"
(grep -an "^not ok " "$f" || true) | while IFS= read -r line; do
  n=${line%%:*}; rest=${line#*:}
  name=$(echo "$rest" | sed 's/^not ok [0-9]* //')
  err=$(sed -n "$((n+1)),$((n+80))p" "$f" | grep -am1 -E "Error|error:|assert|Abort|Segmentation|Killed|timeout" || true)
  printf '%-70s %s\n' "${name:0:70}" "${err:0:90}"
done
