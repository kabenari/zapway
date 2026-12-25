#!/usr/bin/env bash
# Proves the M0 exit against a RUNNING compose stack: an Ollama model is
# callable by slug from a virtual key, streaming and non-streaming.
#
# Usage (from the repo root, after `make compose-up`):
#   bash deploy/verify.sh
#
# Steps: both services healthy and both planes ready; bootstrap a fresh key;
# the ops/auth/ui/chat/stream smoke groups; the key survives a gateway restart
# (the /data volume is writable by the non-root user); the gateway log holds no
# secret. Exit 0 prints the M0 verdict line; exit 1 names the first failure.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/.." && pwd)"
# shellcheck source=../scripts/smoke/lib.sh
. "$root/scripts/smoke/lib.sh"

compose_file="$here/docker-compose.yml"
compose() { docker compose -f "$compose_file" "$@"; }
die() { printf 'verify: FAIL: %s\n' "$*" >&2; exit 1; }

# --- 1. Preconditions.
need curl && need jq && need docker || die "curl, jq and docker are required"
[[ -f "$here/.env" ]] || die "deploy/.env not found: run deploy/init-env.sh"

# env_file_value NAME prints NAME from deploy/.env (parsed, never sourced).
env_file_value() { { grep -m1 "^$1=" "$here/.env" || true; } | cut -d= -f2- | tr -d '\r'; }
setting() { local v="${!1:-}"; [[ -n "$v" ]] || v="$(env_file_value "$1")"; printf '%s' "$v"; }

host="$(setting ZW_PUBLISH_HOST)"
[[ -z "$host" || "$host" == 0.0.0.0 ]] && host=127.0.0.1
export GW_URL="http://$host:$(setting ZW_DATA_PORT)"
export GW_ADMIN_URL="http://$host:$(setting ZW_ADMIN_PORT)"
[[ "$GW_URL" == *: ]] && GW_URL="${GW_URL}8080"
[[ "$GW_ADMIN_URL" == *: ]] && GW_ADMIN_URL="${GW_ADMIN_URL}8081"
export GW_URL GW_ADMIN_URL
GW_ADMIN_EMAIL="$(setting GW_ADMIN_EMAIL)"
GW_ADMIN_PASSWORD="$(setting GW_ADMIN_PASSWORD)"
GW_MASTER_KEY="$(setting GW_MASTER_KEY)"
export GW_ADMIN_EMAIL GW_ADMIN_PASSWORD
model="$(setting ZW_OLLAMA_MODEL)"
model="${model:-llama3.2:1b}"
slug="ollama/$model"

# --- 2. Health.
section "Health"
# `compose ps --format json` prints one JSON object per line (or one array,
# depending on the compose version); jq -s plus flatten handles both.
health="$(compose ps --format json 2>/dev/null | jq -s -r 'flatten | .[] | "\(.Service)=\(.Health)"')" \
  || die "docker compose ps failed: is the stack up? (make compose-up)"
for svc in gateway ollama; do
  if grep -qx "$svc=healthy" <<<"$health"; then pass "service $svc is healthy"
  else fail "service $svc is healthy" "got: $(grep "^$svc=" <<<"$health" || echo 'not running')"; fi
done
for url in "$GW_URL" "$GW_ADMIN_URL"; do
  http GET "$url/readyz" ""
  [[ "$HTTP_CODE" == 200 ]] && pass "GET $url/readyz" || fail "GET $url/readyz" "HTTP $HTTP_CODE"
done
[[ $FAIL -eq 0 ]] || { summary; die "the stack is not healthy"; }

# --- 3. Bootstrap. Mints a fresh key: its plaintext is shown once, here.
section "Bootstrap"
exports="$(bash "$here/bootstrap.sh" --new-key)" || die "deploy/bootstrap.sh failed"
eval "$exports"
[[ -n "${GW_KEY:-}" && "${SMOKE_MODELS:-}" == "$slug" ]] || die "bootstrap did not export GW_KEY and SMOKE_MODELS=$slug"
export GW_KEY SMOKE_MODELS
pass "bootstrap minted a key for $slug"

# --- 4. Smoke. A generous timeout: the first request loads the model.
section "Smoke"
if SMOKE_TIMEOUT="${SMOKE_TIMEOUT:-180}" SMOKE_ONLY=ops,auth,ui,chat,stream bash "$root/scripts/smoke/smoke.sh"; then
  pass "smoke ops,auth,ui,chat,stream"
else
  fail "smoke ops,auth,ui,chat,stream" "see the FAIL lines above"
fi

# --- 5. Persistence: the same key must work after a restart.
section "Persistence"
if compose restart gateway >/dev/null 2>&1; then
  if curl -fsS --max-time 5 --retry 30 --retry-delay 1 --retry-connrefused --retry-all-errors \
    -o /dev/null "$GW_URL/readyz" 2>/dev/null; then
    SMOKE_TIMEOUT=180 http POST "$GW_URL/v1/chat/completions" "$(chat_body "$slug" false)" "authorization: Bearer $GW_KEY"
    [[ "$HTTP_CODE" == 200 ]] && pass "same key answers 200 after a gateway restart" "${HTTP_MS}ms" \
      || fail "same key answers 200 after a gateway restart" "HTTP $HTTP_CODE: $(short_err)"
  else
    fail "gateway ready after restart" "/readyz did not answer within 30 s"
  fi
else
  fail "docker compose restart gateway" "command failed"
fi

# --- 6. Secrets. The patterns go through a private file, not a command line.
section "Secrets"
pf="$(mktemp)"
trap 'rm -f "$pf"' EXIT
printf '%s\n' "$GW_ADMIN_PASSWORD" "$GW_MASTER_KEY" "$GW_KEY" >"$pf"
if compose logs --no-color gateway >"$pf.log" 2>&1; then
  if grep -qFf "$pf" "$pf.log"; then fail "gateway log holds no secret" "a secret appears in the log"
  else pass "gateway log holds no admin password, master key or virtual key"; fi
else
  fail "gateway log holds no secret" "docker compose logs failed"
fi
rm -f "$pf.log"

# --- 7. Verdict.
summary || die "see the FAIL lines above"
printf '\nM0 exit: %s answered through a virtual key (chat + stream)\n' "$slug"
