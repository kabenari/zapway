#!/usr/bin/env bash
# Run every not-yet-done work item of a milestone, in order. Stops at the first failure.
# Usage: scripts/agent/run-milestone.sh M0 [extra flags passed to run-item.sh, e.g. --yes --commit]
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

[[ $# -ge 1 ]] || { echo "usage: $0 <M0|M1|...> [run-item flags]" >&2; exit 1; }
MS="$1"; shift

for id in $(jq -r --arg m "$MS" '.items[] | select(.milestone == $m and .status != "done") | .id' docs/work-items.json); do
  echo "=== WI-$id ==="
  scripts/agent/run-item.sh "$id" "$@"
done
echo "milestone $MS: all items done"
