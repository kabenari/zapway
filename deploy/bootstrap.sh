#!/usr/bin/env bash
# Registers the compose stack's Ollama model and mints a virtual key through the
# admin API. Idempotent for the provider and the model. A key's plaintext can be
# shown only once, so a key is minted only when none named "quickstart" exists,
# or when --new-key is passed.
#
# Usage:
#   bash deploy/bootstrap.sh [--new-key]
#   eval "$(bash deploy/bootstrap.sh)"        # exports GW_KEY and SMOKE_MODELS
#
# Human text goes to stderr; stdout carries only the two export lines, and only
# when a key was minted.
#
# Inputs, in this order: the environment, then deploy/.env (parsed, never
# sourced): GW_ADMIN_EMAIL, GW_ADMIN_PASSWORD, ZW_OLLAMA_MODEL.
# Overrides: GW_URL (default http://127.0.0.1:8080), GW_ADMIN_URL (default
# http://127.0.0.1:8081), BOOTSTRAP_PROVIDER_SLUG (default ollama),
# BOOTSTRAP_BASE_URL (default http://ollama:11434/v1: what the gateway
# container sees, not the host; it must include /v1).
#
# Exit codes: 0 success, 1 API failure, 2 missing tools or inputs.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../scripts/smoke/lib.sh
. "$here/../scripts/smoke/lib.sh"

log() { printf '%s\n' "$*" >&2; }
die() { log "bootstrap: $*"; exit "${2:-1}"; }

new_key=0
for arg in "$@"; do
  case "$arg" in
    --new-key) new_key=1 ;;
    -h | --help) sed -n '2,20p' "${BASH_SOURCE[0]}" >&2; exit 0 ;;
    *) die "unknown argument: $arg" 2 ;;
  esac
done

need curl && need jq || die "curl and jq are required" 2

# env_file_value NAME prints the value of NAME from deploy/.env, if any. The
# file is parsed with grep, never sourced, so nothing in it can run.
env_file_value() {
  [[ -f "$here/.env" ]] || return 0
  { grep -m1 "^$1=" "$here/.env" || true; } | cut -d= -f2- | tr -d '\r'
}
# setting NAME prefers the environment, then deploy/.env.
setting() {
  local v="${!1:-}"
  [[ -n "$v" ]] || v="$(env_file_value "$1")"
  printf '%s' "$v"
}

email="$(setting GW_ADMIN_EMAIL)"
password="$(setting GW_ADMIN_PASSWORD)"
model="$(setting ZW_OLLAMA_MODEL)"
model="${model:-llama3.2:1b}"
if [[ -z "$email" || -z "$password" ]]; then
  if [[ ! -f "$here/.env" ]]; then
    die "deploy/.env not found: run deploy/init-env.sh" 2
  fi
  die "GW_ADMIN_EMAIL and GW_ADMIN_PASSWORD are not set in the environment or deploy/.env" 2
fi
export GW_ADMIN_EMAIL="$email" GW_ADMIN_PASSWORD="$password"

GW_URL="${GW_URL:-http://127.0.0.1:8080}"
GW_ADMIN_URL="${GW_ADMIN_URL:-http://127.0.0.1:8081}"
A="$GW_ADMIN_URL/api/v1"
provider_slug="${BOOTSTRAP_PROVIDER_SLUG:-ollama}"
base_url="${BOOTSTRAP_BASE_URL:-http://ollama:11434/v1}"

token=""
logout() {
  [[ -n "$token" ]] || return 0
  http POST "$A/auth/logout" "" "authorization: Bearer $token"
  token=""
}
trap logout EXIT

# --- Log in. The password never goes on a command line: jq reads it from the
# environment and curl reads the body from a private (0600) temp file.
lf="$(mktemp)"
bf="$(mktemp)"
jq -nc '{email: env.GW_ADMIN_EMAIL, password: env.GW_ADMIN_PASSWORD}' >"$lf"
code="$(curl -sS --max-time "$SMOKE_TIMEOUT" -H 'content-type: application/json' -o "$bf" -w '%{http_code}' \
  --data-binary @"$lf" "$A/auth/login" 2>/dev/null)" || code=000
rm -f "$lf"
if [[ "$code" != 200 ]]; then
  rm -f "$bf"
  die "admin login failed (HTTP $code): is the stack up, and are the credentials in deploy/.env the ones the gateway started with?"
fi
token="$(jq -r '.token // empty' "$bf")"
rm -f "$bf"
[[ -n "$token" ]] || die "admin login returned no session token"
AH="authorization: Bearer $token"

# find_id PATH JQ_PREDICATE prints the id of the first item for which the jq
# predicate holds, paging with limit and after. Prints nothing when none match.
# A failed request ends the script.
find_id() {
  local path="$1" pred="$2" after="" url found next sep
  while :; do
    sep='?'
    [[ "$path" == *\?* ]] && sep='&'
    url="$A/$path${sep}limit=100"
    [[ -n "$after" ]] && url="$url&after=$after"
    http GET "$url" "" "$AH"
    [[ "$HTTP_CODE" == 200 ]] || die "GET /$path failed (HTTP $HTTP_CODE): $(short_err)"
    found="$(jq -r "[.data[] | select($pred)][0].id // empty" <<<"$HTTP_BODY")"
    if [[ -n "$found" ]]; then printf '%s' "$found"; return 0; fi
    next="$(jq -r '.next_after // empty' <<<"$HTTP_BODY")"
    [[ -n "$next" ]] || return 0
    after="$next"
  done
}

# --- Provider.
provider_id="$(find_id providers ".slug == \"$provider_slug\"")"
if [[ -z "$provider_id" ]]; then
  # Ollama needs no credential, so none is created.
  http POST "$A/providers" "$(jq -nc --arg s "$provider_slug" --arg u "$base_url" \
    '{slug:$s, type:"openai-compatible", name:"Ollama (compose)", base_url:$u, settings:{auth_mode:"none"}}')" "$AH"
  [[ "$HTTP_CODE" == 201 ]] || die "create provider failed (HTTP $HTTP_CODE): $(short_err)"
  provider_id="$(jq -r .id <<<"$HTTP_BODY")"
  log "created provider $provider_slug ($base_url)"
else
  log "provider $provider_slug already exists"
fi

# --- Model.
model_id="$(find_id "models?provider_id=$provider_id" ".name == \"$model\"")"
if [[ -z "$model_id" ]]; then
  http POST "$A/models" "$(jq -nc --arg p "$provider_id" --arg m "$model" '{provider_id:$p, name:$m, upstream_id:$m}')" "$AH"
  [[ "$HTTP_CODE" == 201 ]] || die "create model failed (HTTP $HTTP_CODE): $(short_err)"
  log "created model $provider_slug/$model"
else
  log "model $provider_slug/$model already exists"
fi
slug="$provider_slug/$model"

# --- Key. Its plaintext is returned exactly once, by the create call.
key_name="quickstart"
existing_key="$(find_id keys ".name == \"$key_name\"")"
if [[ -n "$existing_key" && "$new_key" != 1 ]]; then
  log "a key named \"$key_name\" already exists and its plaintext cannot be shown again."
  log "Run with --new-key to mint another, or create one in the admin UI."
  exit 0
fi
[[ "$new_key" == 1 && -n "$existing_key" ]] && key_name="quickstart-$(date +%s)"
# Every limit is required. This is a local key, so each one is stated as unlimited.
http POST "$A/keys" "$(jq -nc --arg n "$key_name" \
  '{name:$n, allowed_models:["*"], rate_limits:{rpm:0,tpm:0}, expires_at:null, unlimited_budget:true}')" "$AH"
[[ "$HTTP_CODE" == 201 ]] || die "create key failed (HTTP $HTTP_CODE): $(short_err)"
key="$(jq -r .key <<<"$HTTP_BODY")"
[[ -n "$key" ]] || die "create key returned no plaintext key"
log "created key \"$key_name\""

# The snapshot rebuild is asynchronous, so the new key is unknown to the data
# plane for a moment. Poll until it stops answering 401. The probe asks for a
# model that does not exist: a known key then gets 404 straight away, without
# running the model.
ready=0
for _ in $(seq 1 20); do
  http POST "$GW_URL/v1/chat/completions" "$(chat_body "$provider_slug/bootstrap-probe" false)" "authorization: Bearer $key"
  if [[ "$HTTP_CODE" != 401 ]]; then ready=1; break; fi
  sleep 0.25
done
[[ "$ready" == 1 ]] || log "warning: the data plane still answers 401 for the new key after 5 s; it may need a moment more"

log "ready: call it with  curl $GW_URL/v1/chat/completions -H \"authorization: Bearer \$GW_KEY\" ..."
printf 'export GW_KEY=%s\n' "$key"
printf 'export SMOKE_MODELS=%s\n' "$slug"
