#!/usr/bin/env bash
# Plan and execute one work item with headless Claude Code.
# Usage: scripts/agent/run-item.sh <id> [--plan-only|--exec-only] [--yes] [--force] [--commit] [--no-branch]
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

MODEL="${AGENT_MODEL:-claude-sonnet-5-5}"
BUDGET="${AGENT_BUDGET_USD:-5}"
EFFORT="${AGENT_EFFORT:-high}"
ITEMS="docs/work-items.json"
RUNS=".agent-runs"

die() { echo "error: $*" >&2; exit 1; }
log() { printf '\033[1;34m[WI-%s]\033[0m %s\n' "$ID" "$*"; }

[[ $# -ge 1 ]] || die "usage: $0 <id> [--plan-only|--exec-only] [--yes] [--force] [--commit] [--no-branch]"
ID="$1"; shift
[[ "$ID" =~ ^[0-9]+$ ]] || die "id must be a number"
PLAN_ONLY=0 EXEC_ONLY=0 YES=0 FORCE=0 COMMIT=0 BRANCH=1
for a in "$@"; do
  case "$a" in
    --plan-only) PLAN_ONLY=1 ;;
    --exec-only) EXEC_ONLY=1 ;;
    --yes) YES=1 ;;
    --force) FORCE=1 ;;
    --commit) COMMIT=1 ;;
    --no-branch) BRANCH=0 ;;
    *) die "unknown flag $a" ;;
  esac
done

for t in claude jq git go; do command -v "$t" >/dev/null || die "$t not found"; done

ITEM="$(jq -c --argjson id "$ID" '.items[] | select(.id == $id)' "$ITEMS")"
[[ -n "$ITEM" ]] || die "work item $ID not found in $ITEMS"
NNN="$(printf '%03d' "$ID")"
PLAN="docs/plans/WI-${NNN}.md"
TITLE="$(jq -r '.title' <<<"$ITEM")"
SLUG="$(jq -r '.title' <<<"$ITEM" | tr -d '`' | tr '[:upper:]' '[:lower:]' | sed -E 's/[^a-z0-9]+/-/g; s/^-+//' | cut -d- -f1-4 | sed -E 's/-+$//')"
mkdir -p "$RUNS"
TS="$(date +%Y%m%d-%H%M%S)"

set_status() {
  local tmp; tmp="$(mktemp)"
  jq --argjson id "$ID" --arg s "$1" --arg p "$PLAN" \
    '(.items[] | select(.id == $id)) |= (.status = $s | .plan = $p)' "$ITEMS" >"$tmp" && mv "$tmp" "$ITEMS"
}

# Claude Code refuses to start inside another session; strip that marker.
run_claude() { env -u CLAUDECODE -u CLAUDE_CODE_ENTRYPOINT claude "$@"; }

# 1. Dependencies
if [[ $FORCE -eq 0 ]]; then
  UNMET="$(jq -r --argjson id "$ID" '
    (.items | map({key: (.id|tostring), value: .status}) | from_entries) as $st
    | .items[] | select(.id == $id) | .needs[] | select($st[tostring] != "done") | "WI-\(.)"' "$ITEMS" | paste -sd, -)"
  [[ -z "$UNMET" ]] || die "unmet dependencies: $UNMET (use --force to override)"
fi

# 2. Plan
if [[ $EXEC_ONLY -eq 0 ]]; then
  NEEDS_PLANS="$(jq -r '.needs[]' <<<"$ITEM" | while read -r n; do printf 'docs/plans/WI-%03d.md ' "$n"; done)"
  PROMPT="$(sed -e "s|{{ID}}|$NNN|g" -e "s|{{NEEDS_PLANS}}|${NEEDS_PLANS:-none}|g" scripts/agent/plan-prompt.md)"
  PROMPT="${PROMPT//\{\{ITEM_JSON\}\}/$(jq . <<<"$ITEM")}"
  log "planning with $MODEL (budget \$$BUDGET)…"
  OUT="$RUNS/WI-${NNN}-${TS}-plan.json"
  run_claude -p "$PROMPT" --model "$MODEL" --effort "$EFFORT" --max-budget-usd "$BUDGET" \
    --output-format json \
    --allowedTools "Read" "Grep" "Glob" "Bash(ls:*)" "Bash(git log:*)" "Bash(go list:*)" "Bash(go doc:*)" \
    --disallowedTools "Edit" "Write" "NotebookEdit" >"$OUT" || die "planning run failed; see $OUT"
  RESULT="$(jq -r '.result // empty' "$OUT")"
  # Drop anything the model printed before the title line.
  RESULT="$(awk 'f||/^# WI-/{f=1; print}' <<<"$RESULT")"
  [[ "$RESULT" == "# WI-"* ]] || die "plan output did not start with '# WI-'; raw output in $OUT"
  printf '%s\n' "$RESULT" >"$PLAN"
  set_status planned
  log "plan written to $PLAN (cost \$$(jq -r '.total_cost_usd // "?"' "$OUT"))"
fi

[[ $PLAN_ONLY -eq 1 ]] && exit 0
[[ -f "$PLAN" ]] || die "no plan at $PLAN; run without --exec-only first"

# 3. Review pause
if [[ $YES -eq 0 && -t 0 ]]; then
  read -r -p "Review $PLAN. Execute it now? [y/N] " ans
  [[ "$ans" =~ ^[Yy]$ ]] || { log "stopped before execution"; exit 0; }
fi

# 4. Branch
if [[ $BRANCH -eq 1 ]]; then
  [[ -d .git ]] || git init -q
  B="wi/${NNN}-${SLUG}"
  if git show-ref --verify --quiet "refs/heads/$B"; then git checkout -q "$B"; else git checkout -q -b "$B"; fi
  log "on branch $B"
fi

# 5. Execute
set_status in_progress
PROMPT="$(sed -e "s|{{ID}}|$NNN|g" scripts/agent/exec-prompt.md)"
[[ -z "${AGENT_NOTE:-}" ]] || PROMPT+=$'\n\nExtra instructions from the reviewer (these override the plan where they conflict):\n'"$AGENT_NOTE"
log "executing with $MODEL (budget \$$BUDGET)…"
OUT="$RUNS/WI-${NNN}-${TS}-exec.json"
run_claude -p "$PROMPT" --model "$MODEL" --effort "$EFFORT" --max-budget-usd "$BUDGET" \
  --output-format json --permission-mode acceptEdits \
  --allowedTools "Read" "Edit" "Write" "Grep" "Glob" \
    "Bash(go:*)" "Bash(gofmt:*)" "Bash(goimports:*)" "Bash(golangci-lint:*)" "Bash(make:*)" \
    "Bash(mkdir:*)" "Bash(ls:*)" "Bash(cat:*)" "Bash(chmod:*)" "Bash(git status:*)" "Bash(git diff:*)" \
    "Bash(curl:*)" "Bash(./bin/*)" "Bash(sleep:*)" "Bash(kill:*)" "Bash(docker compose:*)" \
    "Bash(scripts/smoke/*)" "Bash(bash scripts/smoke/*)" "Bash(bash -n:*)" "Bash(shellcheck:*)" \
    "Bash(actionlint:*)" "Bash(ruby -ryaml:*)" "Bash(env GW_*)" \
    "Bash(npm:*)" "Bash(npx:*)" "Bash(node:*)" "Bash(docker build:*)" "Bash(docker images:*)" "Bash(docker ps:*)" "Bash(docker logs:*)" \
  >"$OUT" || { set_status blocked; die "execution run failed; see $OUT"; }
jq -r '.result // empty' "$OUT" | tail -n 20
log "execution cost \$$(jq -r '.total_cost_usd // "?"' "$OUT")"

# 6. Gate
log "gate: make check"
GATE_LOG="$RUNS/WI-${NNN}-${TS}-gate.log"
if [[ -f Makefile ]] && grep -q '^check:' Makefile; then GATE=(make check); else GATE=(bash -c 'go build ./... && go vet ./... && go test -race ./...'); fi
if "${GATE[@]}" >"$GATE_LOG" 2>&1; then
  PLAN_STATUS="$(grep -m1 -iE '^- \*\*Status:\*\*' "$PLAN" | sed -E 's/.*Status:\*\* *//' | tr '[:upper:]' '[:lower:]')"
  if [[ "$PLAN_STATUS" == blocked* ]]; then
    set_status blocked
    die "gate passed but the plan says '$PLAN_STATUS' → blocked (see the Result section of $PLAN)"
  fi
  set_status done
  log "gate passed → done"
else
  set_status blocked
  tail -n 30 "$GATE_LOG"
  die "gate failed → blocked (full log: $GATE_LOG)"
fi

# 7. Commit (opt-in)
if [[ $COMMIT -eq 1 ]]; then
  git add -A
  git commit -q -s -m "feat: WI-${ID} ${TITLE//\`/}" -m "Plan: ${PLAN}"
  log "committed on $(git branch --show-current)"
fi
