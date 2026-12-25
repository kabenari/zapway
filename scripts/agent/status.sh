#!/usr/bin/env bash
# Print work-item status as a table. Usage: scripts/agent/status.sh [M0|M1|...]
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
jq -r --arg m "${1:-}" '
  .items[] | select($m == "" or .milestone == $m)
  | [("WI-" + (.id|tostring)), .milestone, .status, (if (.needs|length)==0 then "-" else (.needs|map(tostring)|join(",")) end), (.title|gsub("`";"")|.[0:70])]
  | @tsv' docs/work-items.json | column -t -s $'\t'
