#!/usr/bin/env bash
# Regenerate docs/work-items/ (one markdown file per work item + an index) from docs/work-items.json.
# Safe to re-run any time; the JSON stays the source of truth.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
OUT=docs/work-items
mkdir -p "$OUT"
rm -f "$OUT"/WI-*.md

jq -c '.items[]' docs/work-items.json | while read -r it; do
  id=$(jq -r .id <<<"$it"); nnn=$(printf '%03d' "$id")
  jq -r --arg nnn "$nnn" '
    "# WI-\($nnn): \(.title)\n",
    "| Field | Value |", "| --- | --- |",
    "| Milestone | \(.milestone) |",
    "| Status | \(.status) |",
    "| Needs | \(if (.needs|length)==0 then "none" else (.needs|map("[WI-\(. | tostring | ("00"+.)[-3:])](WI-\(. | tostring | ("00"+.)[-3:]).md)")|join(", ")) end) |",
    "| Done when | \(.done_when) |",
    "| Plan | \(if .plan then "[\(.plan)](../plans/WI-\($nnn).md)" else "not planned yet" end) |"
  ' <<<"$it" >"$OUT/WI-$nnn.md"
done

{
  echo "# Work items"
  echo
  echo "Generated from \`docs/work-items.json\` by \`scripts/agent/export-items.sh\`; don't edit by hand."
  echo
  jq -r '
    (.items | length) as $n
    | (.items | map(select(.status=="done")) | length) as $d
    | "\($n) work items, \($d) done.\n",
      "| # | Milestone | Status | Needs | Work item |", "| --- | --- | --- | --- | --- |",
      (.items[] | "| [WI-\(.id|tostring|("00"+.)[-3:])](WI-\(.id|tostring|("00"+.)[-3:]).md) | \(.milestone) | \(.status) | \(if (.needs|length)==0 then "—" else (.needs|map(tostring)|join(", ")) end) | \(.title) |")
  ' docs/work-items.json
  echo
  echo "M4 (Enterprise) is not broken into work items yet: license JWT and \`ee/\` wiring, SAML + SCIM, custom RBAC, Redis cluster mode, semantic cache, managed guardrails, SIEM export, secret-manager references."
} >"$OUT/README.md"

echo "wrote $(ls "$OUT"/WI-*.md | wc -l | tr -d ' ') work items to $OUT/"
