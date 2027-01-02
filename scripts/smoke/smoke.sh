#!/usr/bin/env bash
# Gateway smoke test: end-to-end checks against a RUNNING zapway gateway.
# Checks for surfaces that don't exist yet are skipped via SMOKE_ONLY.
#
# Usage: scripts/smoke/smoke.sh
# Env (see .env.example):
#   GW_URL            data plane   (default http://localhost:8080)
#   GW_ADMIN_URL      admin plane  (default http://localhost:8081)
#   GW_KEY            a virtual key (gw-...) allowed to call the models below
#   SMOKE_MODELS            comma-separated slugs/aliases for /v1/chat/completions
#   SMOKE_MESSAGES_MODELS   slugs for /v1/messages     (M2+)
#   SMOKE_RESPONSES_MODELS  slugs for /v1/responses    (M2+)
#   SMOKE_EMBED_MODELS      slugs for /v1/embeddings   (M1+)
#   SMOKE_SPEECH_MODELS     slugs for /v1/audio/speech (WI-58); SMOKE_VOICE sets the voice
#   SMOKE_TRANSCRIBE_MODELS slugs for /v1/audio/transcriptions; needs SMOKE_AUDIO_FILE
#   SMOKE_DECISION_MODELS   slugs for /v1/decisions    (WI-59)
#   SMOKE_DENIED_MODEL      a slug the operator already denied for GW_KEY; the models group asserts it is not listed (WI-22)
#   SMOKE_DB          path of the gateway's SQLite file; enables the usage rollup check (needs sqlite3)
#   GW_ADMIN_EMAIL, GW_ADMIN_PASSWORD   the bootstrap admin; enables the admin group (SKIP when unset).
#                     Also needs GW_MASTER_KEY set on the gateway. With OLLAMA_URL and OLLAMA_MODEL
#                     set, the key's data-plane call must return 200; otherwise any non-401 passes.
#   SMOKE_PRICED      set to 1 when the smoke models are priced: the chat group then expects x-gw-cost
#                     and, with SMOKE_DB, the usage group expects cost_nanousd > 0 (WI-13)
#   GW_METRICS_TOKEN  the gateway's scrape token, when it was started with one (WI-30)
#   SMOKE_ONLY        comma list of groups: ops,auth,admin,ui,models,chat,stream,messages,responses,embeddings,audio,decisions,jobs,mcp,usage
set -uo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
load_env
need curl && need jq || { echo "curl and jq required"; exit 2; }

GW_URL="${GW_URL:-http://localhost:8080}"
GW_ADMIN_URL="${GW_ADMIN_URL:-http://localhost:8081}"
ONLY="${SMOKE_ONLY:-ops,auth,admin,ui,models,chat,stream,messages,responses,embeddings,audio,decisions,jobs,mcp,usage}"
on() { [[ ",$ONLY," == *",$1,"* ]]; }
# Every key states its limits (WI-41). These say "unlimited" for each.
ANY_LIMITS='"allow":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true'
key_body() { # name
  jq -nc --arg n "$1" '{name:$n, allowed_models:["*"], rate_limits:{rpm:0,tpm:0}, expires_at:null, unlimited_budget:true}'
}
split() { tr ',' '\n' <<<"${1:-}" | sed '/^$/d'; }
AUTH=("authorization: Bearer ${GW_KEY:-}")

gw_headers() { # name
  local t c p; t="$(header_value x-gw-trace-id)"; c="$(header_value x-gw-cost)"; p="$(header_value x-gw-provider)"
  if [[ -n "$t" ]]; then pass "$1 gateway headers" "trace=$t provider=${p:-?} cost=${c:-?}"
  else fail "$1 gateway headers" "x-gw-trace-id missing"; fi
}

if on ops; then
  section "Ops"
  for p in healthz readyz; do
    http GET "$GW_URL/$p" ""
    [[ "$HTTP_CODE" == 200 ]] && pass "/$p" "${HTTP_MS}ms" || fail "/$p" "HTTP $HTTP_CODE"
  done
  http GET "$GW_URL/metrics" ""
  [[ "$HTTP_CODE" == 404 ]] && pass "data plane has no /metrics" || fail "data plane has no /metrics" "HTTP $HTTP_CODE"
  http GET "$GW_ADMIN_URL/metrics" "" ${GW_METRICS_TOKEN:+"authorization: Bearer $GW_METRICS_TOKEN"}
  [[ "$HTTP_CODE" == 200 && "$HTTP_BODY" == *go_goroutines* ]] && pass "admin /metrics" || fail "admin /metrics" "HTTP $HTTP_CODE"
  http GET "$GW_ADMIN_URL/healthz" ""
  [[ "$HTTP_CODE" == 200 ]] && pass "admin /healthz" || fail "admin /healthz" "HTTP $HTTP_CODE"
  http GET "$GW_ADMIN_URL/readyz" ""
  [[ "$HTTP_CODE" == 200 ]] && pass "admin /readyz" || fail "admin /readyz" "HTTP $HTTP_CODE"
fi

if on auth; then
  section "Auth"
  first_model="${SMOKE_MODELS:-smoke-no-model/none}" # SMOKE_MODELS may be unset when only ops,auth,admin run
  B="$(chat_body "${first_model%%,*}" false)"
  http POST "$GW_URL/v1/chat/completions" "$B"
  [[ "$HTTP_CODE" == 401 ]] && pass "no key → 401" || fail "no key → 401" "got HTTP $HTTP_CODE"
  [[ -n "$(header_value x-gw-trace-id)" ]] && pass "401 carries x-gw-trace-id" || fail "401 carries x-gw-trace-id" "header missing"
  http POST "$GW_URL/v1/chat/completions" "$B" "authorization: Bearer gw-invalid-smoke-key"
  [[ "$HTTP_CODE" == 401 ]] && pass "bad key → 401" || fail "bad key → 401" "got HTTP $HTTP_CODE"
  http GET "$GW_ADMIN_URL/api/v1/keys" "" "${AUTH[@]}"
  [[ "$HTTP_CODE" == 401 || "$HTTP_CODE" == 403 ]] && pass "virtual key rejected on admin plane" \
    || fail "virtual key rejected on admin plane" "got HTTP $HTTP_CODE"
fi

# WI-27: a viewer may read and may not write, and identity headers change
# nothing. Uses and removes a throwaway user; its password is never on a command
# line. Reads AH and A from admin_smoke.
admin_wi27() {
  local uid="" vtok="" email="smoke-viewer-$$@example.invalid" pw
  pw="smoke-$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
  uid="$(SMOKE_E="$email" SMOKE_P="$pw" jq -nc '{email: env.SMOKE_E, name: "smoke", role: "viewer", password: env.SMOKE_P}' \
    | curl -sS --max-time "$SMOKE_TIMEOUT" -H @<(printf '%s\n' "$AH") -H 'content-type: application/json' --data-binary @- "$A/users" 2>/dev/null | jq -r '.id // empty')"
  if [[ -z "$uid" ]]; then fail "admin create viewer" "no id"; return; fi
  pass "admin create viewer"
  vtok="$(SMOKE_E="$email" SMOKE_P="$pw" jq -nc '{email: env.SMOKE_E, password: env.SMOKE_P}' \
    | curl -sS --max-time "$SMOKE_TIMEOUT" -H 'content-type: application/json' --data-binary @- "$A/auth/login" 2>/dev/null | jq -r '.token // empty')"
  if [[ "$vtok" == zws_* ]]; then
    local VH="authorization: Bearer $vtok"
    http GET "$A/keys" "" "$VH"
    [[ "$HTTP_CODE" == 200 ]] && pass "viewer reads keys" || fail "viewer reads keys" "HTTP $HTTP_CODE"
    http POST "$A/keys" '{"name":"smoke-viewer"}' "$VH" "x-gw-role: admin" "x-forwarded-user: $GW_ADMIN_EMAIL"
    [[ "$HTTP_CODE" == 403 ]] && pass "viewer write refused despite identity headers" || fail "viewer write refused" "HTTP $HTTP_CODE"
  else fail "viewer login" "no session token"; fi
  http DELETE "$A/users/$uid" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] && pass "admin delete viewer" || fail "admin delete viewer" "HTTP $HTTP_CODE"
}

# WI-43: one Authorization header only, no token in a browser's login body, and
# a password change that ends the user's other sessions. Uses and removes a
# throwaway viewer; no password goes on a command line. Reads AH and A from
# admin_smoke.
admin_wi43() {
  local uid="" email="smoke-wi43-$$@example.invalid" pw pw2 t1 t2 code
  http GET "$A/auth/me" "" "$AH" "$AH"
  [[ "$HTTP_CODE" == 400 ]] && pass "admin refuses two Authorization headers" || fail "admin refuses two Authorization headers" "HTTP $HTTP_CODE"
  http GET "$GW_URL/v1/models" "" "authorization: Bearer gw-a" "authorization: Bearer gw-b"
  [[ "$HTTP_CODE" == 400 ]] && pass "data plane refuses two Authorization headers" || fail "data plane refuses two Authorization headers" "HTTP $HTTP_CODE"

  pw="smoke-$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
  pw2="smoke-$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
  uid="$(SMOKE_E="$email" SMOKE_P="$pw" jq -nc '{email: env.SMOKE_E, name: "smoke", role: "viewer", password: env.SMOKE_P}' \
    | curl -sS --max-time "$SMOKE_TIMEOUT" -H @<(printf '%s\n' "$AH") -H 'content-type: application/json' --data-binary @- "$A/users" 2>/dev/null | jq -r '.id // empty')"
  if [[ -z "$uid" ]]; then fail "password change user" "no id"; return; fi
  # smoke_login EMAIL PASSWORD [curl args] prints the login response body.
  smoke_login() {
    SMOKE_E="$1" SMOKE_P="$2" jq -nc '{email: env.SMOKE_E, password: env.SMOKE_P}' \
      | curl -sS --max-time "$SMOKE_TIMEOUT" -H 'content-type: application/json' "${@:3}" --data-binary @- "$A/auth/login" 2>/dev/null
  }
  smoke_login "$email" "$pw" -H "origin: $GW_ADMIN_URL" | jq -e '.user.id and (has("token") | not)' >/dev/null 2>&1 \
    && pass "browser login body has no token" || fail "browser login body has no token"
  t1="$(smoke_login "$email" "$pw" | jq -r '.token // empty')"
  t2="$(smoke_login "$email" "$pw" | jq -r '.token // empty')"
  code="$(SMOKE_C="$pw" SMOKE_N="$pw2" jq -nc '{current_password: env.SMOKE_C, new_password: env.SMOKE_N}' \
    | curl -sS --max-time "$SMOKE_TIMEOUT" -H @<(printf 'authorization: Bearer %s\n' "$t1") -H 'content-type: application/json' \
      -o /dev/null -w '%{http_code}' --data-binary @- "$A/auth/password" 2>/dev/null)" || code=000
  [[ "$code" == 204 ]] && pass "password change" || fail "password change" "HTTP $code"
  http GET "$A/auth/me" "" "authorization: Bearer $t2"
  [[ "$HTTP_CODE" == 401 ]] && pass "password change ends other sessions" || fail "password change ends other sessions" "HTTP $HTTP_CODE"
  http GET "$A/auth/me" "" "authorization: Bearer $t1"
  [[ "$HTTP_CODE" == 200 ]] && pass "password change keeps the calling session" || fail "password change keeps the calling session" "HTTP $HTTP_CODE"
  unset -f smoke_login
  http DELETE "$A/users/$uid" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] || fail "password change user removed" "HTTP $HTTP_CODE"
}

# WI-55: team budgets and the team filter on keys. Uses and removes a throwaway
# team. Reads AH and A from admin_smoke.
admin_wi55() {
  local tid=""
  http POST "$A/teams" "$(jq -nc --arg s "smoke-team-$$" '{slug:$s}')" "$AH"
  if [[ "$HTTP_CODE" != 201 ]]; then fail "admin create team" "HTTP $HTTP_CODE: $(short_err)"; return; fi
  tid="$(jq -r .id <<<"$HTTP_BODY")"; pass "admin create team"
  http PUT "$A/teams/$tid/budgets/monthly" '{"limit_usd":5}' "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "set team budget" || fail "set team budget" "HTTP $HTTP_CODE: $(short_err)"
  http GET "$A/teams/$tid/budgets" "" "$AH"
  jq -e '.data[0].limit_usd == 5' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "read team budget" || fail "read team budget" "HTTP $HTTP_CODE"
  http DELETE "$A/teams/$tid/budgets/monthly" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] && pass "remove team budget" || fail "remove team budget" "HTTP $HTTP_CODE"
  http GET "$A/org/budgets" "" "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "read organisation budgets" || fail "read organisation budgets" "HTTP $HTTP_CODE"
  http GET "$A/keys?team_id=$tid" "" "$AH"
  jq -e '.data == []' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "keys filtered by team" || fail "keys filtered by team" "HTTP $HTTP_CODE"
  http DELETE "$A/teams/$tid" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] || fail "smoke team removed" "HTTP $HTTP_CODE"
}

# WI-56: a team's service account with a key and a budget. Removes what it
# creates. Reads AH and A from admin_smoke.
admin_wi56() {
  local tid="" sid="" kid=""
  http POST "$A/teams" "$(jq -nc --arg s "smoke-sa-team-$$" '{slug:$s}')" "$AH"
  if [[ "$HTTP_CODE" != 201 ]]; then fail "service account team" "HTTP $HTTP_CODE: $(short_err)"; return; fi
  tid="$(jq -r .id <<<"$HTTP_BODY")"
  http POST "$A/service-accounts" "$(jq -nc --arg t "$tid" --arg n "smoke-sa-$$" '{team_id:$t,name:$n}')" "$AH"
  if [[ "$HTTP_CODE" == 201 ]]; then
    sid="$(jq -r .id <<<"$HTTP_BODY")"; pass "admin create service account"
    http POST "$A/keys" "$(key_body "smoke-sa-key-$$" | jq -c --arg s "$sid" '. + {service_account_id:$s}')" "$AH"
    if [[ "$HTTP_CODE" == 201 ]]; then
      kid="$(jq -r .id <<<"$HTTP_BODY")"; pass "create service account key"
    else fail "create service account key" "HTTP $HTTP_CODE: $(short_err)"; fi
    http PUT "$A/service-accounts/$sid/budgets/monthly" '{"limit_usd":5}' "$AH"
    [[ "$HTTP_CODE" == 200 ]] && pass "set service account budget" || fail "set service account budget" "HTTP $HTTP_CODE: $(short_err)"
    http PATCH "$A/service-accounts/$sid" '{"disabled":true}' "$AH"
    [[ "$HTTP_CODE" == 200 ]] && pass "disable service account" || fail "disable service account" "HTTP $HTTP_CODE"
    http GET "$A/analytics/usage?group_by=service_account" "" "$AH"
    [[ "$HTTP_CODE" == 200 ]] && pass "usage by service account" || fail "usage by service account" "HTTP $HTTP_CODE"
    [[ -n "$kid" ]] && http DELETE "$A/keys/$kid" "" "$AH"
    http DELETE "$A/service-accounts/$sid" "" "$AH"
    [[ "$HTTP_CODE" == 204 ]] && pass "delete service account" || fail "delete service account" "HTTP $HTTP_CODE: $(short_err)"
  else fail "admin create service account" "HTTP $HTTP_CODE: $(short_err)"; fi
  http DELETE "$A/teams/$tid" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] || fail "service account team removed" "HTTP $HTTP_CODE"
}

# WI-54: a shared budget on a key, which cannot be deleted while used. Removes
# what it creates. Reads AH and A from admin_smoke.
admin_wi54() {
  local bid="" kid=""
  http POST "$A/shared-budgets" "$(jq -nc --arg n "smoke-shared-$$" '{name:$n, budgets:[{period:"monthly",limit_usd:5}]}')" "$AH"
  if [[ "$HTTP_CODE" != 201 ]]; then fail "admin create shared budget" "HTTP $HTTP_CODE: $(short_err)"; return; fi
  bid="$(jq -r .id <<<"$HTTP_BODY")"; pass "admin create shared budget"
  http POST "$A/keys" "$(key_body "smoke-shared-key-$$" | jq -c --arg b "$bid" 'del(.unlimited_budget) + {budget_ids:[$b]}')" "$AH"
  if [[ "$HTTP_CODE" == 201 ]]; then
    kid="$(jq -r .id <<<"$HTTP_BODY")"; pass "create key on shared budget"
    http DELETE "$A/shared-budgets/$bid" "" "$AH"
    [[ "$HTTP_CODE" == 409 ]] && pass "shared budget in use stays" || fail "shared budget in use stays" "HTTP $HTTP_CODE"
    http DELETE "$A/keys/$kid" "" "$AH"
  else fail "create key on shared budget" "HTTP $HTTP_CODE: $(short_err)"; fi
  http DELETE "$A/shared-budgets/$bid" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] && pass "delete shared budget" || fail "delete shared budget" "HTTP $HTTP_CODE: $(short_err)"
}

# WI-65: a key given a limit policy alone, its key page, and the policy in use
# refusing deletion. Removes what it creates. Reads AH and A from admin_smoke.
admin_wi65() {
  local pid="" kid=""
  http POST "$A/limit-policies" "$(jq -nc --arg n "smoke-policy-$$" '{name:$n, budget_mode:"per_key", allowed_models:["*"], rate_limits:{rpm:60,tpm:0}, budgets:[{period:"monthly",limit_usd:5}]}')" "$AH"
  if [[ "$HTTP_CODE" != 201 ]]; then fail "admin create policy" "HTTP $HTTP_CODE: $(short_err)"; return; fi
  pid="$(jq -r .id <<<"$HTTP_BODY")"; pass "admin create policy"
  http POST "$A/keys" "$(jq -nc --arg n "smoke-policy-key-$$" --arg p "$pid" '{name:$n, policy_id:$p, expires_at:null}')" "$AH"
  if [[ "$HTTP_CODE" == 201 ]]; then
    kid="$(jq -r .id <<<"$HTTP_BODY")"; pass "create key from a policy alone"
    http GET "$A/keys/$kid/limits" "" "$AH"
    jq -e '.rpm == 60 and .budgets[0].limit_usd == 5' <<<"$HTTP_BODY" >/dev/null 2>&1 \
      && pass "key page shows the policy's limits" || fail "key page shows the policy's limits" "HTTP $HTTP_CODE"
    http GET "$A/keys/$kid/usage" "" "$AH"
    [[ "$HTTP_CODE" == 200 ]] && pass "key usage" || fail "key usage" "HTTP $HTTP_CODE: $(short_err)"
    http GET "$A/keys/$kid/requests" "" "$AH"
    [[ "$HTTP_CODE" == 200 ]] && pass "key recent requests" || fail "key recent requests" "HTTP $HTTP_CODE: $(short_err)"
    http DELETE "$A/limit-policies/$pid" "" "$AH"
    [[ "$HTTP_CODE" == 409 ]] && pass "policy in use stays" || fail "policy in use stays" "HTTP $HTTP_CODE"
    http DELETE "$A/keys/$kid" "" "$AH"
  else fail "create key from a policy alone" "HTTP $HTTP_CODE: $(short_err)"; fi
  http DELETE "$A/limit-policies/$pid" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] && pass "delete policy" || fail "delete policy" "HTTP $HTTP_CODE: $(short_err)"
}

# WI-84: limits on the provider admin_create_chain made, set, read and removed.
# Reads AH, A and id_p from admin_smoke.
admin_wi84() {
  http PUT "$A/providers/$id_p/limits" '{"rpm":1000,"budget_usd":5,"budget_period":"monthly"}' "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "set provider limits" || fail "set provider limits" "HTTP $HTTP_CODE: $(short_err)"
  http GET "$A/providers/$id_p/limits" "" "$AH"
  jq -e '.provider.rpm == 1000 and .provider.budget_usd == 5 and (.credentials | type == "array")' <<<"$HTTP_BODY" >/dev/null 2>&1 \
    && pass "read provider limits and usage" || fail "read provider limits and usage" "HTTP $HTTP_CODE: $(short_err)"
  http PUT "$A/providers/$id_p/limits" '{}' "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "remove provider limits" || fail "remove provider limits" "HTTP $HTTP_CODE: $(short_err)"
}

# WI-86: a commitment on the same provider, set, read and removed.
# Reads AH, A and id_p from admin_smoke.
admin_wi86() {
  http PUT "$A/providers/$id_p/commitment" '{"kind":"credit","amount_usd":100,"starts_at":"2020-01-01T00:00:00Z","ends_at":"2099-01-01T00:00:00Z"}' "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "set provider commitment" || fail "set provider commitment" "HTTP $HTTP_CODE: $(short_err)"
  http GET "$A/providers/$id_p/commitment" "" "$AH"
  jq -e '.commitment.amount_usd == 100 and (.commitment.used_usd | type == "number")' <<<"$HTTP_BODY" >/dev/null 2>&1 \
    && pass "read provider commitment" || fail "read provider commitment" "HTTP $HTTP_CODE: $(short_err)"
  http DELETE "$A/providers/$id_p/commitment" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] && pass "remove provider commitment" || fail "remove provider commitment" "HTTP $HTTP_CODE: $(short_err)"
}

# WI-48: the security findings endpoint. Read-only. Reads AH and A from
# admin_smoke.
admin_wi48() {
  http GET "$A/security/findings" "" "$AH"
  jq -e '.data | type == "array"' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "security findings listed" || fail "security findings listed" "HTTP $HTTP_CODE: $(short_err)"
  # WI-49: read only, so a smoke run never starts a download.
  http GET "$A/security/advisories" "" "$AH"
  jq -e '(.enabled | type == "boolean") and .components > 0' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "advisory status listed" || fail "advisory status listed" "HTTP $HTTP_CODE: $(short_err)"
  # WI-66: the model watch. Read-only.
  http GET "$A/model-watch" "" "$AH"
  jq -e '(.problems | type == "array") and (.feed.enabled | type == "boolean")' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "model watch listed" || fail "model watch listed" "HTTP $HTTP_CODE: $(short_err)"
}

# WI-81: sign-in protections. Reads only, except one create that must be refused.
# Reads AH and A from admin_smoke.
admin_wi81() {
  http GET "$A/auth/options"
  jq -e '.password_reset | type == "boolean"' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "sign-in options" || fail "sign-in options" "HTTP $HTTP_CODE: $(short_err)"
  http GET "$A/auth/two-step" "" "$AH"
  jq -e '.enabled | type == "boolean"' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "two-step status" || fail "two-step status" "HTTP $HTTP_CODE: $(short_err)"
  http POST "$A/users" "$(jq -nc --arg e "smoke-common-$$@example.com" '{email: $e, name: "smoke", role: "viewer", password: "password1234"}')" "$AH"
  [[ "$HTTP_CODE" == 400 ]] && pass "common password refused" || fail "common password refused" "HTTP $HTTP_CODE"
}

# WI-82: auto-protect and the emergency stop. Read-only: a smoke run never stops
# traffic. Reads AH and A from admin_smoke.
admin_wi82() {
  http GET "$A/protection" "" "$AH"
  jq -e '(.mode | type == "string") and (.keys | type == "array")' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "auto-protect status" || fail "auto-protect status" "HTTP $HTTP_CODE: $(short_err)"
  http POST "$A/traffic/stop" '{"confirm":"no"}' "$AH"
  [[ "$HTTP_CODE" == 400 ]] && pass "unconfirmed stop refused" || fail "unconfirmed stop refused" "HTTP $HTTP_CODE"
}

# WI-83: the self-test only reads. The prompt attacks cost money and are not run.
admin_wi83() {
  http POST "$A/security/self-test" "" "$AH"
  jq -e '(.checks | length) == 8 and (.not_checked | length) > 0' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "security self-test" || fail "security self-test" "HTTP $HTTP_CODE: $(short_err)"
}

# WI-85: alert channels and settings. Nothing is sent: the Test button is not
# pressed. Needs GW_MASTER_KEY on the gateway. Reads AH and A from admin_smoke.
admin_wi85() {
  local b id
  b="$(jq -nc --arg n "smoke-$$" '{type:"webhook", name:$n, kinds:["provider_down"], url:"https://hooks.example.com/smoke-alert-path"}')"
  http POST "$A/alert-channels" "$b" "$AH"
  id="$(jq -r '.id // empty' <<<"$HTTP_BODY" 2>/dev/null)"
  [[ "$HTTP_CODE" == 201 && "$(jq -r .host <<<"$HTTP_BODY")" == hooks.example.com ]] && pass "alert channel is created" \
    || fail "alert channel is created" "HTTP $HTTP_CODE: $(short_err)"
  http GET "$A/alert-channels" "" "$AH"
  [[ "$HTTP_CODE" == 200 && "$HTTP_BODY" != *smoke-alert-path* && "$HTTP_BODY" != *whsec_* ]] && pass "channel secrets are not returned" \
    || fail "channel secrets are not returned" "HTTP $HTTP_CODE"
  [[ -n "$id" ]] && http DELETE "$A/alert-channels/$id" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] && pass "alert channel deleted" || fail "alert channel deleted" "HTTP $HTTP_CODE"
  http POST "$A/alert-channels" "${b/hooks.example.com/10.0.0.1}" "$AH"
  [[ "$HTTP_CODE" == 400 ]] && pass "channel with a private address is refused" || fail "channel with a private address is refused" "HTTP $HTTP_CODE"
  http GET "$A/alert-history" "" "$AH"
  jq -e '.data | type == "array"' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "alert history listed" || fail "alert history listed" "HTTP $HTTP_CODE: $(short_err)"
  http GET "$A/settings" "" "$AH"
  jq -e '(.security_checks.value | type == "boolean") and .log_retention.days > 0' <<<"$HTTP_BODY" >/dev/null 2>&1 \
    && pass "settings listed" || fail "settings listed" "HTTP $HTTP_CODE: $(short_err)"
}

# WI-87: request types. Nothing is saved and no paid call is made. Reads AH and
# A from admin_smoke.
admin_wi87() {
  http GET "$A/request-types/settings" "" "$AH"
  jq -e '(.enabled | type == "boolean") and (.answers.difficulty | length) >= 2' <<<"$HTTP_BODY" >/dev/null 2>&1 \
    && pass "request type settings listed" || fail "request type settings listed" "HTTP $HTTP_CODE: $(short_err)"
  http GET "$A/request-types/models" "" "$AH"
  jq -e '.data | type == "array"' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "decision models listed" || fail "decision models listed" "HTTP $HTTP_CODE: $(short_err)"
  http GET "$A/request-types/summary" "" "$AH"
  jq -e '.labelled >= 0' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "request type summary listed" || fail "request type summary listed" "HTTP $HTTP_CODE: $(short_err)"
  http PUT "$A/request-types/settings" '{"enabled":true,"share":0,"daily_cap_usd":1}' "$AH"
  [[ "$HTTP_CODE" == 400 || "$HTTP_CODE" == 409 ]] && pass "a bad request type setup is refused" || fail "a bad request type setup is refused" "HTTP $HTTP_CODE"
}

# WI-88: a smart config with the share off, so nothing is sent anywhere. The
# models and the decision model are made up; the config is deleted again. Reads
# AH and A from admin_smoke.
admin_wi88() { # provider slug
  local b id
  b="$(jq -nc --arg n "smoke-smart-$$" --arg m "$1/smoke-model" --arg p "$1" '{name:$n, body:{
    strategy:{mode:"smart", smart:{decision:{model:$m, receivers:[$p]}, share:0, default:"small",
      answers:{difficulty:[{value:"simple",description:"d"},{value:"hard",description:"d"}], kinds:[{value:"chat",description:"d"},{value:"code",description:"d"}]},
      table:{chat:{hard:"big"}}}},
    targets:[{name:"small",model:$m},{name:"big",model:$m}]}}')"
  http POST "$A/configs" "$b" "$AH"
  id="$(jq -r '.id // empty' <<<"$HTTP_BODY" 2>/dev/null)"
  [[ "$HTTP_CODE" == 201 ]] && pass "smart config is created" || fail "smart config is created" "HTTP $HTTP_CODE: $(short_err)"
  http GET "$A/request-types/picks?config_id=$id&limit=5" "" "$AH"
  jq -e '.data | type == "array"' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "route picks listed" || fail "route picks listed" "HTTP $HTTP_CODE: $(short_err)"
  http GET "$A/request-types/picks/summary?config_id=$id" "" "$AH"
  jq -e '.requests >= 0 and .dropped >= 0' <<<"$HTTP_BODY" >/dev/null 2>&1 && pass "route pick summary listed" || fail "route pick summary listed" "HTTP $HTTP_CODE: $(short_err)"
  [[ -n "$id" ]] && http DELETE "$A/configs/$id" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] && pass "smart config deleted" || fail "smart config deleted" "HTTP $HTTP_CODE"
}

# WI-10: drives the admin API end to end. Everything it creates is deleted at the
# end. The data plane picks up admin writes after the next snapshot publish, so
# the data-plane calls retry for up to 5 seconds (20 x 250ms).
admin_smoke() {
  local A="$GW_ADMIN_URL/api/v1" slug="smoke-$$" tok key="" id_p="" id_k="" lf bf code i
  local upstream="${OLLAMA_URL:-http://127.0.0.1:9}" upstream_model="${OLLAMA_MODEL:-smoke-model}"

  # The password never goes on a command line: jq reads it from the environment
  # and curl reads the body from a private temp file.
  lf="$(mktemp)"; bf="$(mktemp)"
  jq -nc '{email: env.GW_ADMIN_EMAIL, password: env.GW_ADMIN_PASSWORD}' >"$lf"
  code=$(curl -sS --max-time "$SMOKE_TIMEOUT" -H 'content-type: application/json' -o "$bf" -w '%{http_code}' \
    --data-binary @"$lf" "$A/auth/login" 2>/dev/null) || code=000
  rm -f "$lf"
  if [[ "$code" != 200 ]]; then fail "admin login" "HTTP $code"; rm -f "$bf"; return; fi
  tok="$(jq -r '.token // empty' "$bf")"; rm -f "$bf"
  [[ "$tok" == zws_* ]] && pass "admin login" "session token issued" || { fail "admin login" "no session token"; return; }
  local AH="authorization: Bearer $tok"

  http GET "$A/auth/me" "" "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "admin /auth/me" || fail "admin /auth/me" "HTTP $HTTP_CODE"

  if admin_create_chain; then
    admin_check_key
  fi
  [[ -n "$id_p" ]] && admin_wi24
  [[ -n "$id_p" ]] && admin_wi25
  [[ -n "$id_p" ]] && admin_wi29
  [[ -n "$id_p" ]] && admin_wi41
  admin_wi27
  admin_wi43
  admin_wi54
  admin_wi65
  admin_wi55
  admin_wi56
  admin_wi40
  admin_wi48
  admin_wi81
  admin_wi82
  admin_wi83
  admin_wi76
  admin_wi85
  admin_wi87
  [[ -n "$id_p" ]] && admin_wi77
  [[ -n "$id_p" ]] && admin_wi84
  [[ -n "$id_p" ]] && admin_wi86
  [[ -n "$id_p" ]] && admin_wi88 "$slug"

  # WI-23: group sums must add up to the totals, whatever traffic the gateway has.
  http GET "$A/analytics/usage?group_by=team,model&limit=1000" "" "$AH"
  if [[ "$HTTP_CODE" == 200 ]] && jq -e '.truncated or (([.groups[].stats.requests] | add // 0) == .totals.requests)' <<<"$HTTP_BODY" >/dev/null; then
    pass "analytics group sums match totals" "$(jq -r .totals.requests <<<"$HTTP_BODY") requests"
  else fail "analytics group sums match totals" "HTTP $HTTP_CODE"; fi
  http GET "$A/analytics/usage.csv?group_by=model" "" "$AH"
  [[ "$HTTP_CODE" == 200 && "$(header_value content-type)" == text/csv* ]] \
    && pass "analytics CSV export" || fail "analytics CSV export" "HTTP $HTTP_CODE"

  # WI-39: the login above and the key create left events, and no password is in them.
  http GET "$A/audit?action=user.login&limit=1" "" "$AH"
  if [[ "$HTTP_CODE" == 200 && "$(jq -r '.data | length' <<<"$HTTP_BODY")" == 1 ]]; then pass "audit records the login"
  else fail "audit records the login" "HTTP $HTTP_CODE: $(short_err)"; fi
  http GET "$A/audit?limit=1000" "" "$AH"
  [[ "$HTTP_CODE" == 200 ]] && jq -e 'any(.data[]; .action == "key.create")' <<<"$HTTP_BODY" >/dev/null \
    && ! grep -qF -e "$GW_ADMIN_PASSWORD" -e 'smoke-not-a-real-key' <<<"$HTTP_BODY" \
    && pass "audit records writes without secrets" || fail "audit records writes without secrets" "HTTP $HTTP_CODE"

  # Cleanup always runs. Deleting the provider cascades to credentials and models.
  # WI-67. A skill is written, exported and removed; nothing in it runs.
  http POST "$A/skills" '{"skill_md":"---\nname: smoke-skill\ndescription: Smoke test.\n---\nSay ok.\n"}' "$AH"
  if [[ "$HTTP_CODE" == 201 ]]; then
    local id_s; id_s="$(jq -r '.id' <<<"$HTTP_BODY")"
    http GET "$A/skills/$id_s/versions/1/export" "" "$AH"
    [[ "$HTTP_CODE" == 200 ]] && pass "skill write and export" || fail "skill export" "HTTP $HTTP_CODE"
    # WI-69. No key, no run.
    http POST "$A/skill-runs" "{\"skill_id\":\"$id_s\",\"version\":1,\"model\":\"a/b\",\"input\":\"x\"}" "$AH"
    [[ "$HTTP_CODE" == 400 ]] && pass "a skill run needs a key" || fail "skill run without a key" "HTTP $HTTP_CODE"
    # WI-71. The shipped skills are listed.
    http GET "$A/default-skills" "" "$AH"
    [[ "$HTTP_CODE" == 200 ]] && pass "default skills" || fail "default skills" "HTTP $HTTP_CODE"
    # WI-70. A key lists what runs by itself on it.
    if [[ -n "$id_k" ]]; then
      http GET "$A/keys/$id_k/skill-triggers" "" "$AH"
      [[ "$HTTP_CODE" == 200 || "$HTTP_CODE" == 503 ]] && pass "skills on a key" || fail "skills on a key" "HTTP $HTTP_CODE"
    fi
    http DELETE "$A/skills/$id_s" "" "$AH"
  else fail "skill create" "HTTP $HTTP_CODE"; fi
  # WI-68. A tool is proposed, approved and removed; a private address is refused.
  http POST "$A/tools" '{"name":"smoke_tool","kind":"web","description":"Smoke test.","method":"GET","url":"http://169.254.169.254/x"}' "$AH"
  [[ "$HTTP_CODE" == 400 ]] && pass "a tool cannot reach a private address" || fail "private tool address" "HTTP $HTTP_CODE"
  http POST "$A/tools" '{"name":"smoke_tool","kind":"web","description":"Smoke test.","method":"GET","url":"https://example.com/x"}' "$AH"
  if [[ "$HTTP_CODE" == 201 ]]; then
    local id_tl; id_tl="$(jq -r '.id' <<<"$HTTP_BODY")"
    http POST "$A/tools/$id_tl/approve" '{"revision":1}' "$AH"
    [[ "$HTTP_CODE" == 200 && "$(jq -r '.status' <<<"$HTTP_BODY")" == approved ]] && pass "tool propose and approve" || fail "tool approve" "HTTP $HTTP_CODE: $(short_err)"
    http DELETE "$A/tools/$id_tl" "" "$AH"
  else fail "tool propose" "HTTP $HTTP_CODE: $(short_err)"; fi
  [[ -n "$id_k" ]] && http DELETE "$A/keys/$id_k" "" "$AH"
  [[ -n "$id_p" ]] && http DELETE "$A/providers/$id_p" "" "$AH"
  http POST "$A/auth/logout" "" "$AH"
}

# WI-76: a bad file is refused by row, a dataset is versioned and deleted. The
# team it needs is removed at the end.
admin_wi76() {
  local id_t id_ds
  http POST "$A/teams" "$(jq -nc --arg s "ds-$slug" '{slug:$s}')" "$AH"
  [[ "$HTTP_CODE" == 201 ]] || { fail "dataset team" "HTTP $HTTP_CODE: $(short_err)"; return; }
  id_t="$(jq -r .id <<<"$HTTP_BODY")"
  http POST "$A/datasets" "$(jq -nc --arg t "$id_t" '{team_id:$t,name:"smoke",format:"csv",content:"prompt\nok\n \n"}')" "$AH"
  [[ "$HTTP_CODE" == 400 && "$HTTP_BODY" == *"row 2"* ]] && pass "bad dataset file names the row" || fail "bad dataset file" "HTTP $HTTP_CODE"
  http POST "$A/datasets" "$(jq -nc --arg t "$id_t" '{team_id:$t,name:"smoke",format:"csv",content:"prompt,expected\nSay ok,ok\n"}')" "$AH"
  if [[ "$HTTP_CODE" == 503 || "$HTTP_BODY" == *master_key_not_configured* ]]; then skip "datasets" "no GW_MASTER_KEY"
  elif [[ "$HTTP_CODE" != 201 ]]; then fail "dataset create" "HTTP $HTTP_CODE: $(short_err)"
  else
    id_ds="$(jq -r .id <<<"$HTTP_BODY")"
    http POST "$A/datasets/$id_ds/versions" '{"base_version":1,"format":"rows","rows":[{"prompt":"Say ok"},{"prompt":"Say no"}]}' "$AH"
    [[ "$HTTP_CODE" == 201 && "$(jq -r '.versions | length' <<<"$HTTP_BODY")" == 2 ]] && pass "dataset versions" || fail "dataset versions" "HTTP $HTTP_CODE"
    http DELETE "$A/datasets/$id_ds" "" "$AH"
    [[ "$HTTP_CODE" == 204 ]] && pass "dataset delete" || fail "dataset delete" "HTTP $HTTP_CODE"
  fi
  http DELETE "$A/teams/$id_t" "" "$AH"
}

# WI-77: a benchmark is priced and started, and a cap below its first call stops
# it as partial, so nothing is sent upstream. No model or key is changed.
admin_wi77() {
  local id_t id_ds id_bk id_b="" m body i before
  http POST "$A/teams" "$(jq -nc --arg s "bm-$slug" '{slug:$s}')" "$AH"
  [[ "$HTTP_CODE" == 201 ]] || { fail "benchmark team" "HTTP $HTTP_CODE: $(short_err)"; return; }
  id_t="$(jq -r .id <<<"$HTTP_BODY")"
  http POST "$A/datasets" "$(jq -nc --arg t "$id_t" '{team_id:$t,name:"smoke",format:"rows",rows:[{prompt:"Say ok"}]}')" "$AH"
  if [[ "$HTTP_BODY" == *master_key_not_configured* ]]; then skip "benchmarks" "no GW_MASTER_KEY"; http DELETE "$A/teams/$id_t" "" "$AH"; return; fi
  id_ds="$(jq -r .id <<<"$HTTP_BODY")"
  for m in bm-a bm-b; do
    http POST "$A/models" "$(jq -nc --arg p "$id_p" --arg n "$m" '{provider_id:$p,name:$n,pricing_override:{input_per_mtok:1,output_per_mtok:1}}')" "$AH"
  done
  http POST "$A/keys" "$(key_body "bm-$slug")" "$AH"
  id_bk="$(jq -r .id <<<"$HTTP_BODY")"
  body="$(jq -nc --arg d "$id_ds" --arg k "$id_bk" --arg s "$slug" \
    '{dataset_id:$d,key_id:$k,models:[$s+"/bm-a",$s+"/bm-b"],scorer:"exact",cost_cap_usd:0.000000001}')"
  # The data plane learns of the new models with the next snapshot.
  for i in $(seq 20); do
    http POST "$A/benchmarks/estimate" "$body" "$AH"
    [[ "$HTTP_CODE" == 200 ]] && break
    sleep 0.25
  done
  [[ "$HTTP_CODE" == 200 && "$(jq -r .calls <<<"$HTTP_BODY")" == 2 ]] && pass "benchmark estimate" || fail "benchmark estimate" "HTTP $HTTP_CODE: $(short_err)"
  http GET "$A/models?limit=1000" "" "$AH"; before="$HTTP_BODY"
  http POST "$A/benchmarks" "$body" "$AH"
  if [[ "$HTTP_CODE" == 201 ]]; then
    id_b="$(jq -r .id <<<"$HTTP_BODY")"
    for i in $(seq 20); do
      http GET "$A/benchmarks/$id_b" "" "$AH"
      [[ "$(jq -r .status <<<"$HTTP_BODY")" == partial ]] && break
      sleep 0.25
    done
    [[ "$(jq -r '.status + " " + .stop_reason' <<<"$HTTP_BODY")" == "partial cost_cap" ]] \
      && pass "benchmark stops at its cost cap" || fail "benchmark stops at its cost cap" "$(jq -r .status <<<"$HTTP_BODY")"
    http GET "$A/benchmarks/$id_b/export" "" "$AH"
    [[ "$HTTP_CODE" == 200 && "$(header_value content-type)" == text/csv* ]] && pass "benchmark export" || fail "benchmark export" "HTTP $HTTP_CODE"
    http DELETE "$A/benchmarks/$id_b" "" "$AH"
    http GET "$A/models?limit=1000" "" "$AH"
    [[ "$HTTP_BODY" == "$before" ]] && pass "benchmark changes no model" || fail "benchmark changes no model"
  else fail "benchmark create" "HTTP $HTTP_CODE: $(short_err)"; fi
  http DELETE "$A/datasets/$id_ds" "" "$AH"
  http DELETE "$A/keys/$id_bk" "" "$AH"
  http DELETE "$A/teams/$id_t" "" "$AH"
}

# WI-40: a dry run reports the change and writes nothing.
admin_wi40() {
  local b
  b="$(jq -nc --arg s "apply-$slug" '{teams:[{slug:$s}]}')"
  http POST "$A/apply?dry_run=true" "$b" "$AH"
  if [[ "$HTTP_CODE" == 200 ]] && jq -e '.dry_run and (.changes | length) == 1' <<<"$HTTP_BODY" >/dev/null; then pass "apply dry run"
  else fail "apply dry run" "HTTP $HTTP_CODE: $(short_err)"; fi
}

admin_create_chain() {
  http POST "$A/providers" "$(jq -nc --arg s "$slug" --arg u "$upstream/v1" \
    '{slug:$s, type:"openai-compatible", base_url:$u, settings:{auth_mode:"api_key"}}')" "$AH"
  if [[ "$HTTP_CODE" != 201 ]]; then fail "admin create provider" "HTTP $HTTP_CODE: $(short_err)"; return 1; fi
  id_p="$(jq -r .id <<<"$HTTP_BODY")"; pass "admin create provider" "$slug"

  http POST "$A/providers/$id_p/credentials" '{"label":"smoke","secret":"smoke-not-a-real-key"}' "$AH"
  if [[ "$HTTP_CODE" == 201 ]]; then
    jq -e 'has("secret") | not' <<<"$HTTP_BODY" >/dev/null \
      && pass "admin create credential" "secret not echoed" || fail "admin create credential" "response contains secret"
  else fail "admin create credential" "HTTP $HTTP_CODE: $(short_err) (set GW_MASTER_KEY)"; return 1; fi

  http POST "$A/models" "$(jq -nc --arg p "$id_p" --arg u "$upstream_model" '{provider_id:$p, name:"smoke-model", upstream_id:$u}')" "$AH"
  if [[ "$HTTP_CODE" != 201 ]]; then fail "admin create model" "HTTP $HTTP_CODE: $(short_err)"; return 1; fi
  pass "admin create model" "$(jq -r .slug <<<"$HTTP_BODY")"

  http POST "$A/keys" "$(key_body smoke)" "$AH"
  if [[ "$HTTP_CODE" != 201 ]]; then fail "admin create key" "HTTP $HTTP_CODE: $(short_err)"; return 1; fi
  id_k="$(jq -r .id <<<"$HTTP_BODY")"; key="$(jq -r .key <<<"$HTTP_BODY")"
  pass "admin create key" "$(jq -r .prefix <<<"$HTTP_BODY")..."
  http GET "$A/keys/$id_k" "" "$AH"
  jq -e 'has("key") | not' <<<"$HTTP_BODY" >/dev/null \
    && pass "admin GET key hides plaintext" || fail "admin GET key hides plaintext" "plaintext returned"
}

# WI-29: the request log. Without a log database only the shape is checked. With
# one, a key with tracing on leaves a row with its bodies, and zero_retention on
# the same key stops the next one.
admin_wi29() {
  local id3="" key3="" trace i
  http GET "$A/logs" "" "$AH"
  if [[ "$HTTP_CODE" != 200 ]] || ! jq -e '(.data | type == "array") and (.sink_configured | type == "boolean")' <<<"$HTTP_BODY" >/dev/null; then
    fail "admin logs" "HTTP $HTTP_CODE: $(short_err)"; return
  fi
  jq -e 'all(.data[]; has("request") | not)' <<<"$HTTP_BODY" >/dev/null \
    && pass "admin logs list has no bodies" || fail "admin logs list has no bodies"
  jq -e .sink_configured <<<"$HTTP_BODY" >/dev/null || { skip "request logging" "no log database configured"; return; }

  http POST "$A/keys" "$(key_body smoke-trace)" "$AH"
  if [[ "$HTTP_CODE" != 201 ]]; then fail "request logging key" "HTTP $HTTP_CODE"; return; fi
  id3="$(jq -r .id <<<"$HTTP_BODY")"; key3="$(jq -r .key <<<"$HTTP_BODY")"
  http PUT "$A/keys/$id3/policy" "{$ANY_LIMITS,\"tracing\":true}" "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "admin turn tracing on" || fail "admin turn tracing on" "HTTP $HTTP_CODE: $(short_err)"
  sleep 1 # snapshot publish
  http POST "$GW_URL/v1/chat/completions" "$(chat_body "$slug/smoke-model" false)" "authorization: Bearer $key3"
  trace="$(header_value x-gw-trace-id)"
  for i in $(seq 1 20); do
    http GET "$A/logs/$trace" "" "$AH"
    [[ "$HTTP_CODE" == 200 ]] && break
    sleep 0.25
  done
  if [[ "$HTTP_CODE" == 200 ]] && jq -e '(.request | contains("pong")) and (.response | length > 0)' <<<"$HTTP_BODY" >/dev/null \
    && ! grep -qF "$key3" <<<"$HTTP_BODY"; then
    pass "traced request is logged with bodies, without the key"
  else fail "traced request is logged with bodies, without the key" "HTTP $HTTP_CODE"; fi

  http PUT "$A/keys/$id3/policy" "{$ANY_LIMITS,\"tracing\":true,\"zero_retention\":true}" "$AH"
  sleep 1
  http POST "$GW_URL/v1/chat/completions" "$(chat_body "$slug/smoke-model" false)" "authorization: Bearer $key3"
  trace="$(header_value x-gw-trace-id)"
  sleep 2 # longer than the pipeline's flush interval
  http GET "$A/logs/$trace" "" "$AH"
  [[ "$HTTP_CODE" == 404 ]] && pass "zero_retention request is not logged" || fail "zero_retention request is not logged" "HTTP $HTTP_CODE"
  http DELETE "$A/keys/$id3" "" "$AH"
}

# WI-41: a key states every limit, and the gateway holds it to them. Uses the
# provider and the unpriced model admin_create_chain made; removes its own key.
admin_wi41() {
  local id4="" key4="" i b
  http POST "$A/keys" '{"name":"smoke-nolimits"}' "$AH"
  if [[ "$HTTP_CODE" == 400 ]]; then pass "key without limits is not created"
  else
    fail "key without limits is not created" "HTTP $HTTP_CODE"
    [[ "$HTTP_CODE" == 201 ]] && http DELETE "$A/keys/$(jq -r .id <<<"$HTTP_BODY")" "" "$AH"
  fi
  http POST "$A/keys" "$(key_body smoke-wi41)" "$AH"
  if [[ "$HTTP_CODE" != 201 ]]; then fail "limits key" "HTTP $HTTP_CODE: $(short_err)"; return; fi
  id4="$(jq -r .id <<<"$HTTP_BODY")"; key4="$(jq -r .key <<<"$HTTP_BODY")"
  jq -e '.has_limits == true' <<<"$HTTP_BODY" >/dev/null && pass "new key has_limits" || fail "new key has_limits"
  http PUT "$A/keys/$id4/policy" '{}' "$AH"
  [[ "$HTTP_CODE" == 400 ]] && pass "key limits cannot be removed" || fail "key limits cannot be removed" "HTTP $HTTP_CODE"
  b="$(chat_body "$slug/smoke-model" false)"

  http PUT "$A/keys/$id4/limits" '{"allowed_models":["smoke-none/none"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}' "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "admin set key limits" || fail "admin set key limits" "HTTP $HTTP_CODE: $(short_err)"
  for i in $(seq 1 20); do
    http POST "$GW_URL/v1/chat/completions" "$b" "authorization: Bearer $key4"
    [[ "$HTTP_CODE" == 403 ]] && break
    sleep 0.25
  done
  [[ "$HTTP_CODE" == 403 ]] && pass "model outside the key's list → 403" || fail "model outside the key's list → 403" "HTTP $HTTP_CODE"

  http PUT "$A/keys/$id4/limits" '{"allowed_models":["*"],"rate_limits":{"rpm":0,"tpm":0},"budgets":[{"period":"monthly","limit_usd":1}]}' "$AH"
  sleep 1 # snapshot publish
  http POST "$GW_URL/v1/chat/completions" "$b" "authorization: Bearer $key4"
  [[ "$HTTP_CODE" == 403 && "$(jq -r '.error.code // empty' <<<"$HTTP_BODY" 2>/dev/null)" == model_unpriced ]] \
    && pass "unpriced model under a budget → 403 model_unpriced" || fail "unpriced model under a budget → 403" "HTTP $HTTP_CODE: $(short_err)"
  http DELETE "$A/keys/$id4/budgets/monthly" "" "$AH"
  [[ "$HTTP_CODE" == 400 ]] && pass "last budget stays" || fail "last budget stays" "HTTP $HTTP_CODE"

  # WI-47: send a field the gateway does not know.
  http PUT "$A/keys/$id4/limits" '{"allowed_models":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}' "$AH"
  sleep 1
  http POST "$GW_URL/v1/chat/completions" "$(jq -c '. + {x_smoke:1}' <<<"$b")" "authorization: Bearer $key4"
  [[ "$(header_value x-gw-warning)" == fields_dropped ]] && pass "unknown request field is dropped" \
    || fail "unknown request field is dropped" "HTTP $HTTP_CODE, x-gw-warning '$(header_value x-gw-warning)'"
  # WI-37: a blocked request never reaches the provider.
  http PUT "$A/keys/$id4/policy" "{$ANY_LIMITS,\"guardrails\":[{\"type\":\"regex\",\"pattern\":\"smoke-blocked\",\"action\":\"block\"}]}" "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "admin set guardrails" || fail "admin set guardrails" "HTTP $HTTP_CODE: $(short_err)"
  sleep 1
  http POST "$GW_URL/v1/chat/completions" "$(jq -c '.messages[0].content = "smoke-blocked"' <<<"$b")" "authorization: Bearer $key4"
  [[ "$HTTP_CODE" == 400 && "$(jq -r '.error.code // empty' <<<"$HTTP_BODY" 2>/dev/null)" == content_blocked ]] \
    && pass "guardrail blocks the request" || fail "guardrail blocks the request" "HTTP $HTTP_CODE: $(short_err)"
  # WI-78: a named guardrail, made, switched on for the key, and removed.
  local grl
  http POST "$A/guardrails" "{\"name\":\"smoke-$$\",\"template\":\"custom\",\"rules\":[{\"type\":\"regex\",\"pattern\":\"smoke-named\",\"action\":\"block\"}],\"targets\":[{\"scope\":\"key\",\"scope_id\":\"$id4\"}]}" "$AH"
  grl="$(jq -r '.id // empty' <<<"$HTTP_BODY" 2>/dev/null)"
  [[ "$HTTP_CODE" == 201 && "$(jq -r .enabled <<<"$HTTP_BODY")" == false ]] && pass "named guardrail is created off" \
    || fail "named guardrail is created off" "HTTP $HTTP_CODE: $(short_err)"
  http PATCH "$A/guardrails/$grl" '{"enabled":true}' "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "named guardrail switched on" || fail "named guardrail switched on" "HTTP $HTTP_CODE: $(short_err)"
  sleep 1
  http POST "$GW_URL/v1/chat/completions" "$(jq -c '.messages[0].content = "smoke-named"' <<<"$b")" "authorization: Bearer $key4"
  [[ "$HTTP_CODE" == 400 && "$(jq -r '.error.code // empty' <<<"$HTTP_BODY" 2>/dev/null)" == content_blocked ]] \
    && pass "named guardrail blocks the request" || fail "named guardrail blocks the request" "HTTP $HTTP_CODE: $(short_err)"
  http DELETE "$A/guardrails/$grl" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] && pass "named guardrail deleted" || fail "named guardrail deleted" "HTTP $HTTP_CODE"
  # WI-79: a check by a web service, saved off; a private address is refused.
  local check='{"kind":"webhook","on":"both","mode":"record","on_error":"allow","timeout_ms":2000,"settings":{"url":"https://hooks.example.com/check"}}'
  http POST "$A/guardrails" "{\"name\":\"smoke-hook-$$\",\"template\":\"custom\",\"check\":$check}" "$AH"
  grl="$(jq -r '.id // empty' <<<"$HTTP_BODY" 2>/dev/null)"
  [[ "$HTTP_CODE" == 201 && "$(jq -r .receiver <<<"$HTTP_BODY")" == hooks.example.com ]] && pass "web service check is created" \
    || fail "web service check is created" "HTTP $HTTP_CODE: $(short_err)"
  http DELETE "$A/guardrails/$grl" "" "$AH"
  http POST "$A/guardrails" "{\"name\":\"smoke-private-$$\",\"template\":\"custom\",\"check\":${check/hooks.example.com/10.0.0.1}}" "$AH"
  [[ "$HTTP_CODE" == 400 ]] && pass "check with a private address is refused" || fail "check with a private address is refused" "HTTP $HTTP_CODE"
  # WI-80: the outside services are offered, and a region cannot name a host.
  http GET "$A/guardrails/kinds" "" "$AH"
  [[ "$(jq -r '[.data[] | select(.outside) | .id] | join(",")' <<<"$HTTP_BODY" 2>/dev/null)" == azure-content-safety,bedrock,lakera,model-armor,openai-moderation,presidio ]] \
    && pass "outside guardrail services are listed" || fail "outside guardrail services are listed" "HTTP $HTTP_CODE"
  local aws='{"kind":"bedrock","on":"both","mode":"record","on_error":"allow","timeout_ms":2000,"settings":{"region":"us-east-1.example.com","guardrail_id":"abc","version":"1"}}'
  http POST "$A/guardrails" "{\"name\":\"smoke-region-$$\",\"template\":\"custom\",\"check\":$aws,\"secrets\":{\"access_key_id\":\"smoke\",\"secret_access_key\":\"smoke\"}}" "$AH"
  [[ "$HTTP_CODE" == 400 ]] && pass "check with an odd region is refused" || fail "check with an odd region is refused" "HTTP $HTTP_CODE"
  http PUT "$A/keys/$id4/limits" '{"allowed_models":["*"],"rate_limits":{"rpm":1,"tpm":0},"unlimited_budget":true}' "$AH"
  # Earlier failures may have opened the circuit (30s), and a request with no
  # target is refused before it counts against the rate limit.
  sleep 31
  http POST "$GW_URL/v1/chat/completions" "$b" "authorization: Bearer $key4"
  http POST "$GW_URL/v1/chat/completions" "$b" "authorization: Bearer $key4"
  [[ "$HTTP_CODE" == 429 ]] && pass "rpm 1: the second call → 429" || fail "rpm 1: the second call → 429" "HTTP $HTTP_CODE"
  http DELETE "$A/keys/$id4" "" "$AH"
}

# chat_with_key retries while the data plane still answers 401 (snapshot not yet
# published) or, after a delete, until it does.
chat_with_key() { # want401(true|false)
  local i
  for i in $(seq 1 20); do
    http POST "$GW_URL/v1/chat/completions" "$(chat_body "$slug/smoke-model" false)" "authorization: Bearer $key"
    if [[ "$1" == true ]]; then [[ "$HTTP_CODE" == 401 ]] && return 0; else [[ "$HTTP_CODE" != 401 ]] && return 0; fi
    sleep 0.25
  done
  return 1
}

admin_check_key() {
  if chat_with_key false; then
    pass "admin key accepted by the data plane" "HTTP $HTTP_CODE (200 with a live upstream, 502 without one)"
  else fail "admin key accepted by the data plane" "still 401 after 5s"; fi
  http DELETE "$A/keys/$id_k" "" "$AH"
  if [[ "$HTTP_CODE" == 204 ]]; then id_k=""; pass "admin delete key"; else fail "admin delete key" "HTTP $HTTP_CODE"; return; fi
  if chat_with_key true; then pass "admin key rejected after delete" "HTTP 401"
  else fail "admin key rejected after delete" "HTTP $HTTP_CODE"; fi
}

# WI-24: connection test, discovery, a config and an alias routed on the data
# plane, and key policy and budget. Uses the provider admin_create_chain made and
# removes everything else it creates.
admin_wi24() {
  local alias="smoke-alias-$$" id_c="" id_a="" id_k2="" key2="" i
  http POST "$A/providers/$id_p/test" '{}' "$AH"
  if [[ "$HTTP_CODE" == 200 ]] && jq -e '.status | IN("ok","failed","unsupported")' <<<"$HTTP_BODY" >/dev/null \
    && ! grep -q 'smoke-not-a-real-key' <<<"$HTTP_BODY"; then
    pass "admin test connection" "$(jq -r .status <<<"$HTTP_BODY"), secret not echoed"
  else fail "admin test connection" "HTTP $HTTP_CODE: $(short_err)"; fi
  http GET "$A/providers/$id_p/upstream-models" "" "$AH"
  [[ "$HTTP_CODE" == 200 || "$HTTP_CODE" == 502 ]] \
    && pass "admin upstream models" "HTTP $HTTP_CODE (502 without a live upstream)" || fail "admin upstream models" "HTTP $HTTP_CODE"
  http POST "$A/providers/$id_p/models/import" '{"models":[{"upstream_id":"smoke-import"}]}' "$AH"
  [[ "$HTTP_CODE" == 200 && "$(jq -r '.created | length' <<<"$HTTP_BODY")" == 1 ]] \
    && pass "admin import models" || fail "admin import models" "HTTP $HTTP_CODE: $(short_err)"

  # WI-57: a model test answers 200 either way, and never echoes the secret.
  http POST "$A/models/$(jq -r '.created[0].id' <<<"$HTTP_BODY")/test" "" "$AH"
  if [[ "$HTTP_CODE" == 200 ]] && jq -e '.status | IN("ok","failed","unsupported")' <<<"$HTTP_BODY" >/dev/null \
    && ! grep -q 'smoke-not-a-real-key' <<<"$HTTP_BODY"; then
    pass "admin test model" "$(jq -r .status <<<"$HTTP_BODY"), secret not echoed"
  else fail "admin test model" "HTTP $HTTP_CODE: $(short_err)"; fi

  # WI-53: one public name over two deployments, without a hand-written config.
  http POST "$A/model-deployments" "$(jq -nc --arg n "smoke-model-$$" --arg a "$slug/smoke-model" --arg b "$slug/smoke-import" \
    '{name:$n, deployments:[{model:$a, weight:2}, {model:$b}]}')" "$AH"
  if [[ "$HTTP_CODE" == 201 ]]; then
    pass "admin create model deployment"
    http DELETE "$A/model-deployments/$(jq -r .id <<<"$HTTP_BODY")" "" "$AH"
    [[ "$HTTP_CODE" == 204 ]] && pass "admin delete model deployment" || fail "admin delete model deployment" "HTTP $HTTP_CODE"
  else fail "admin create model deployment" "HTTP $HTTP_CODE: $(short_err)"; fi

  http POST "$A/configs" "$(jq -nc --arg n "smoke-$$" --arg m "$slug/smoke-model" \
    '{name:$n, body:{cache:{mode:"simple",ttl_s:60}, strategy:{mode:"fallback"}, targets:[{model:$m}]}}')" "$AH"
  if [[ "$HTTP_CODE" != 201 ]]; then fail "admin create config" "HTTP $HTTP_CODE: $(short_err)"; return; fi
  id_c="$(jq -r .id <<<"$HTTP_BODY")"; pass "admin create config"
  http POST "$A/configs" '{"name":"smoke-bad","body":{"targets":[]}}' "$AH"
  [[ "$HTTP_CODE" == 400 ]] && pass "admin rejects an invalid config" || fail "admin rejects an invalid config" "HTTP $HTTP_CODE"
  http POST "$A/aliases" "$(jq -nc --arg n "$alias" --arg c "$id_c" '{name:$n, config_id:$c}')" "$AH"
  if [[ "$HTTP_CODE" == 201 ]]; then id_a="$(jq -r .id <<<"$HTTP_BODY")"; pass "admin create alias" "$alias"
  else fail "admin create alias" "HTTP $HTTP_CODE: $(short_err)"; fi

  http POST "$A/keys" "$(key_body smoke-wi24)" "$AH"
  id_k2="$(jq -r .id <<<"$HTTP_BODY")"; key2="$(jq -r .key <<<"$HTTP_BODY")"
  # 401 until the snapshot has the key, 404 until it has the alias. Anything else
  # means the alias resolved (200 with a live upstream, 502 without one).
  for i in $(seq 1 20); do
    http POST "$GW_URL/v1/chat/completions" "$(chat_body "$alias" false)" "authorization: Bearer $key2"
    [[ "$HTTP_CODE" != 401 && "$HTTP_CODE" != 404 ]] && break
    sleep 0.25
  done
  [[ "$HTTP_CODE" != 401 && "$HTTP_CODE" != 404 && "$HTTP_CODE" != 000 ]] \
    && pass "alias routes on the data plane" "HTTP $HTTP_CODE" || fail "alias routes on the data plane" "HTTP $HTTP_CODE: $(short_err)"
  # WI-36: only a successful reply is cached, so this needs a live upstream.
  if [[ "$HTTP_CODE" == 200 ]]; then
    http POST "$GW_URL/v1/chat/completions" "$(chat_body "$alias" false)" "authorization: Bearer $key2"
    [[ "$HTTP_CODE" == 200 && "$(header_value x-gw-cache)" == hit ]] \
      && pass "repeated request is a cache hit" || fail "repeated request is a cache hit" "HTTP $HTTP_CODE, x-gw-cache '$(header_value x-gw-cache)'"
  fi

  http PUT "$A/keys/$id_k2/policy" "{$ANY_LIMITS,\"deny\":[\"$alias\"]}" "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "admin set key policy" || fail "admin set key policy" "HTTP $HTTP_CODE: $(short_err)"
  for i in $(seq 1 20); do
    http POST "$GW_URL/v1/chat/completions" "$(chat_body "$alias" false)" "authorization: Bearer $key2"
    [[ "$HTTP_CODE" == 403 ]] && break
    sleep 0.25
  done
  [[ "$HTTP_CODE" == 403 ]] && pass "key deny list blocks the alias" || fail "key deny list blocks the alias" "HTTP $HTTP_CODE"
  http PUT "$A/keys/$id_k2/budgets/monthly" '{"limit_usd":5}' "$AH"
  [[ "$HTTP_CODE" == 200 ]] && pass "admin set key budget" || fail "admin set key budget" "HTTP $HTTP_CODE: $(short_err)"

  http DELETE "$A/configs/$id_c" "" "$AH"
  [[ "$HTTP_CODE" == 409 ]] && pass "config in use is not deleted" || fail "config in use is not deleted" "HTTP $HTTP_CODE"
  [[ -n "$id_a" ]] && http DELETE "$A/aliases/$id_a" "" "$AH"
  [[ -n "$id_k2" ]] && http DELETE "$A/keys/$id_k2" "" "$AH"
  http DELETE "$A/configs/$id_c" "" "$AH"
  [[ "$HTTP_CODE" == 204 ]] && pass "admin delete config and alias" || fail "admin delete config and alias" "HTTP $HTTP_CODE"
}

# WI-25: the playground runs a request as a key and streams it, ending with a
# trace frame. Uses the provider and model admin_create_chain made.
admin_wi25() {
  local id_k3="" body i
  http GET "$A/playground/info" "" "$AH"
  [[ "$HTTP_CODE" == 200 ]] && jq -e 'has("data_plane_url")' <<<"$HTTP_BODY" >/dev/null \
    && pass "playground info" || fail "playground info" "HTTP $HTTP_CODE"
  http POST "$A/keys" "$(key_body smoke-wi25)" "$AH"
  id_k3="$(jq -r .id <<<"$HTTP_BODY")"
  body="$(jq -nc --arg m "$slug/smoke-model" '{request:{model:$m, messages:[{role:"user",content:"Say ok."}], max_tokens:16}}')"
  http POST "$A/playground/run" "$body" "$AH"
  [[ "$HTTP_CODE" == 400 ]] && pass "playground needs a key or a config" || fail "playground needs a key or a config" "HTTP $HTTP_CODE"
  body="$(jq -c --arg k "$id_k3" '. + {key_id:$k}' <<<"$body")"
  # 404 until the snapshot has the key.
  for i in $(seq 1 20); do
    http POST "$A/playground/run" "$body" "$AH"
    [[ "$HTTP_CODE" != 404 ]] && break
    sleep 0.25
  done
  if [[ "$HTTP_CODE" == 200 ]]; then
    [[ "$(header_value content-type)" == text/event-stream* ]] && grep -q '^event: gw.trace' <<<"$HTTP_BODY" \
      && grep -q '"latency_ms"' <<<"$HTTP_BODY" && pass "playground stream ends with a trace" \
      || fail "playground stream ends with a trace" "no gw.trace frame"
  elif [[ "$HTTP_CODE" == 502 ]]; then skip "playground stream" "no live upstream (set OLLAMA_URL and OLLAMA_MODEL)"
  else fail "playground stream" "HTTP $HTTP_CODE: $(short_err)"; fi
  # WI-57: embeddings run through the same identity; 502 or 400 without a live upstream.
  http POST "$A/playground/embed" "$(jq -nc --arg k "$id_k3" --arg m "$slug/smoke-model" '{key_id:$k, model:$m, input:"ok"}')" "$AH"
  [[ "$HTTP_CODE" != 401 && "$HTTP_CODE" != 403 && "$HTTP_CODE" != 404 && "$HTTP_CODE" != 500 && "$HTTP_CODE" != 000 ]] \
    && pass "playground embedding" "HTTP $HTTP_CODE" || fail "playground embedding" "HTTP $HTTP_CODE: $(short_err)"
  [[ -n "$id_k3" ]] && http DELETE "$A/keys/$id_k3" "" "$AH"
}

if on admin; then
  section "Admin API"
  if [[ -z "${GW_ADMIN_EMAIL:-}" || -z "${GW_ADMIN_PASSWORD:-}" ]]; then
    skip "admin API" "GW_ADMIN_EMAIL / GW_ADMIN_PASSWORD not set"
  else
    admin_smoke
  fi
fi

# WI-11: the embedded admin UI. Needs only curl and grep. The cookie-session
# round trip is the same flow the page uses: log in, then call the API with the
# cookie and no Authorization header.
ui_smoke() {
  local base="$GW_ADMIN_URL" asset ct lf bf jar code
  http GET "$base/" ""
  if [[ "$HTTP_CODE" == 503 ]]; then fail "ui GET /" "UI not built into this binary: run make build-ui"; return
  elif [[ "$HTTP_CODE" != 200 ]]; then fail "ui GET /" "HTTP $HTTP_CODE"; return; fi
  if [[ "$(header_value content-type)" == text/html* ]] && grep -qF '<div id="root">' <<<"$HTTP_BODY"; then
    pass "ui GET / is the app shell" "text/html with #root"
  else fail "ui GET / is the app shell" "content-type '$(header_value content-type)' or no #root"; fi

  asset="$(grep -oE '/assets/[^"]+\.js' <<<"$HTTP_BODY" | head -1)"
  if [[ -z "$asset" ]]; then fail "ui script asset" "index.html references no /assets/*.js"
  else
    http GET "$base$asset" ""
    ct="$(header_value content-type)"
    if [[ "$HTTP_CODE" == 200 && "$ct" == *javascript* && "$(header_value cache-control)" == *immutable* ]]; then
      pass "ui $asset" "javascript, immutable"
    else fail "ui $asset" "HTTP $HTTP_CODE, content-type '$ct', cache-control '$(header_value cache-control)'"; fi
  fi

  http GET "$base/providers" ""
  [[ "$HTTP_CODE" == 200 && "$(header_value content-type)" == text/html* ]] \
    && pass "ui deep link /providers" "SPA fallback" || fail "ui deep link /providers" "HTTP $HTTP_CODE"
  http GET "$base/assets/does-not-exist.js" ""
  [[ "$HTTP_CODE" == 404 && "$(header_value content-type)" != text/html* ]] \
    && pass "ui missing asset is 404, not HTML" || fail "ui missing asset is 404, not HTML" "HTTP $HTTP_CODE"

  http GET "$GW_URL/" ""
  [[ "$(header_value content-type)" != text/html* ]] \
    && pass "ui is admin-only" "data plane / is not HTML (HTTP $HTTP_CODE)" || fail "ui is admin-only" "data plane served HTML"
  http GET "$base/api/v1/keys" ""
  [[ "$HTTP_CODE" == 401 && "$(header_value content-type)" == application/json* ]] \
    && pass "ui api without a session" "401 JSON" || fail "ui api without a session" "HTTP $HTTP_CODE"

  if [[ -z "${GW_ADMIN_EMAIL:-}" || -z "${GW_ADMIN_PASSWORD:-}" ]]; then
    skip "ui cookie session" "GW_ADMIN_EMAIL / GW_ADMIN_PASSWORD not set"; return
  fi
  # The password is never on a command line; the body and cookie files are private (mktemp is 0600).
  lf="$(mktemp)"; bf="$(mktemp)"; jar="$(mktemp)"
  trap 'rm -f "$lf" "$bf" "$jar"' RETURN
  jq -nc '{email: env.GW_ADMIN_EMAIL, password: env.GW_ADMIN_PASSWORD}' >"$lf"
  code=$(curl -sS --max-time "$SMOKE_TIMEOUT" -c "$jar" -H 'content-type: application/json' -o "$bf" -w '%{http_code}' \
    --data-binary @"$lf" "$base/api/v1/auth/login" 2>/dev/null) || code=000
  if [[ "$code" != 200 ]]; then fail "ui cookie login" "HTTP $code"; return; fi
  grep -q 'zw_session' "$jar" && pass "ui cookie login" "zw_session cookie set" || { fail "ui cookie login" "no cookie"; return; }
  code=$(curl -sS --max-time "$SMOKE_TIMEOUT" -b "$jar" -o /dev/null -w '%{http_code}' "$base/api/v1/auth/me" 2>/dev/null) || code=000
  [[ "$code" == 200 ]] && pass "ui cookie GET /auth/me" || fail "ui cookie GET /auth/me" "HTTP $code"
  code=$(curl -sS --max-time "$SMOKE_TIMEOUT" -b "$jar" -X POST -o /dev/null -w '%{http_code}' "$base/api/v1/auth/logout" 2>/dev/null) || code=000
  [[ "$code" == 204 ]] && pass "ui cookie logout" || fail "ui cookie logout" "HTTP $code"
  code=$(curl -sS --max-time "$SMOKE_TIMEOUT" -b "$jar" -o /dev/null -w '%{http_code}' "$base/api/v1/auth/me" 2>/dev/null) || code=000
  [[ "$code" == 401 ]] && pass "ui session revoked" "me is 401 again" || fail "ui session revoked" "HTTP $code"
}

if on ui; then
  section "Admin UI"
  ui_smoke
fi

[[ -n "${GW_KEY:-}" ]] || { section "Model calls"; skip "model calls" "GW_KEY not set"; summary; exit $?; }

if on models; then
  section "Models"
  http GET "$GW_URL/v1/models" "" "${AUTH[@]}"
  if [[ "$HTTP_CODE" == 200 ]]; then
    pass "/v1/models" "$(jq -r '[.data[].id] | join(", ") | .[0:80]' <<<"$HTTP_BODY")"
    jq -e '.object == "list" and (.data | type == "array") and all(.data[]; .object == "model")' <<<"$HTTP_BODY" >/dev/null 2>&1 \
      && pass "/v1/models shape" "object=list, every entry object=model" \
      || fail "/v1/models shape" "want object=list and data[] entries with object=model"
    for m in $(split "${SMOKE_MODELS:-}"); do
      jq -e --arg m "$m" 'any(.data[]; .id == $m)' <<<"$HTTP_BODY" >/dev/null 2>&1 \
        && pass "/v1/models lists $m" || fail "/v1/models lists $m" "not in the list (is the key allowed to use it?)"
    done
    # Opt-in (WI-22): a model the operator already denied for this key.
    if [[ -n "${SMOKE_DENIED_MODEL:-}" ]]; then
      jq -e --arg m "$SMOKE_DENIED_MODEL" 'any(.data[]; .id == $m) | not' <<<"$HTTP_BODY" >/dev/null 2>&1 \
        && pass "/v1/models omits denied $SMOKE_DENIED_MODEL" || fail "/v1/models omits denied $SMOKE_DENIED_MODEL" "it is listed"
    fi
  else fail "/v1/models" "HTTP $HTTP_CODE: $(short_err)"; fi
fi

if on chat && [[ -n "${SMOKE_MODELS:-}" ]]; then
  section "Chat: unknown model"
  http POST "$GW_URL/v1/chat/completions" "$(chat_body "smoke-no-such-provider/none" false)" "${AUTH[@]}"
  if [[ "$HTTP_CODE" == 404 && "$(jq -r '.error.code // empty' <<<"$HTTP_BODY" 2>/dev/null)" == model_not_found ]]; then
    pass "unknown model → 404 model_not_found"
  else fail "unknown model → 404 model_not_found" "got HTTP $HTTP_CODE: $(short_err)"; fi
fi

for m in $(split "${SMOKE_MODELS:-}"); do
  section "Chat: $m"
  if on chat; then
    http POST "$GW_URL/v1/chat/completions" "$(chat_body "$m" false)" "${AUTH[@]}"
    check_openai_chat "chat $m"
    if [[ "$HTTP_CODE" == 200 ]]; then
      gw_headers "chat $m"
      [[ "$(jq -r '.usage.total_tokens // 0' <<<"$HTTP_BODY" 2>/dev/null)" -gt 0 ]] \
        && pass "chat $m usage.total_tokens > 0" || fail "chat $m usage.total_tokens > 0" "usage missing or zero"
      want="${m%%/*}"; got="$(header_value x-gw-provider)"
      [[ "$got" == "$want" ]] && pass "chat $m x-gw-provider = $want" || fail "chat $m x-gw-provider = $want" "got '${got:-}'"
      # Opt-in (WI-13): only a priced model carries x-gw-cost, so this needs a price
      # from the catalogue, the override file or a per-model pricing_override.
      if [[ "${SMOKE_PRICED:-}" == 1 ]]; then
        got="$(header_value x-gw-cost)"
        [[ "$got" =~ ^[0-9]+\.[0-9]{9}$ ]] && pass "chat $m x-gw-cost present" "$got" \
          || fail "chat $m x-gw-cost present" "got '${got:-}' (is the model priced?)"
      fi
    fi
  fi
  if on stream; then
    http POST "$GW_URL/v1/chat/completions" "$(chat_body "$m" true)" "${AUTH[@]}"
    check_sse "stream $m" openai
    if [[ "$HTTP_CODE" == 200 ]]; then
      grep -q '^data: \[DONE\]' <<<"$HTTP_BODY" \
        && pass "stream $m ends with [DONE]" || fail "stream $m ends with [DONE]" "no data: [DONE] frame"
      grep '^data: {' <<<"$HTTP_BODY" | sed 's/^data: //' | jq -se 'map(.usage // empty) | length > 0' >/dev/null \
        && pass "stream $m usage chunk" || fail "stream $m usage chunk" "no usage in stream"
    fi
  fi
done

if on messages; then
  for m in $(split "${SMOKE_MESSAGES_MODELS:-}"); do
    section "Anthropic Messages: $m"
    B="$(jq -nc --arg m "$m" --arg p "$PROMPT_TEXT" '{model:$m,max_tokens:32,messages:[{role:"user",content:$p}]}')"
    http POST "$GW_URL/v1/messages" "$B" "x-api-key: $GW_KEY" "anthropic-version: 2023-06-01"
    [[ "$HTTP_CODE" == 200 ]] && pass "messages $m" "${HTTP_MS}ms → $(jq -r '.content[0].text' <<<"$HTTP_BODY" | head -c 40)" \
      || fail "messages $m" "HTTP $HTTP_CODE: $(short_err)"
    http POST "$GW_URL/v1/messages" "$(jq -c '.stream=true' <<<"$B")" "x-api-key: $GW_KEY" "anthropic-version: 2023-06-01"
    check_sse "messages stream $m" anthropic
    http POST "$GW_URL/v1/messages/count_tokens" "$(jq -c 'del(.max_tokens)' <<<"$B")" "x-api-key: $GW_KEY" "anthropic-version: 2023-06-01"
    [[ "$HTTP_CODE" == 200 && "$(jq -r '.input_tokens' <<<"$HTTP_BODY")" -gt 0 ]] && pass "count_tokens $m" "${HTTP_MS}ms" \
      || fail "count_tokens $m" "HTTP $HTTP_CODE: $(short_err)"
  done
fi

if on responses; then
  for m in $(split "${SMOKE_RESPONSES_MODELS:-}"); do
    section "OpenAI Responses: $m"
    B="$(jq -nc --arg m "$m" --arg p "$PROMPT_TEXT" '{model:$m,input:$p,max_output_tokens:32,store:false}')"
    http POST "$GW_URL/v1/responses" "$B" "${AUTH[@]}"
    [[ "$HTTP_CODE" == 200 ]] && pass "responses $m" "${HTTP_MS}ms" || fail "responses $m" "HTTP $HTTP_CODE: $(short_err)"
    http POST "$GW_URL/v1/responses" "$(jq -c '.stream=true' <<<"$B")" "${AUTH[@]}"
    check_sse "responses stream $m" responses
    # A stored response continues on its target; an unknown id is refused.
    http POST "$GW_URL/v1/responses" "$(jq -c '.store=true' <<<"$B")" "${AUTH[@]}"
    id="$(jq -r '.id // empty' <<<"$HTTP_BODY")"
    http POST "$GW_URL/v1/responses" "$(jq -c --arg id "$id" '.previous_response_id=$id' <<<"$B")" "${AUTH[@]}"
    if [[ "$HTTP_CODE" == 200 ]]; then pass "responses follow-up $m" "${HTTP_MS}ms"
    elif [[ "$HTTP_CODE" == 400 && "$(jq -r '.error.code' <<<"$HTTP_BODY")" == previous_response_not_found ]]; then
      pass "responses follow-up $m" "not stored by this target"
    else fail "responses follow-up $m" "HTTP $HTTP_CODE: $(short_err)"; fi
    http POST "$GW_URL/v1/responses" "$(jq -c '.previous_response_id="resp_unknown"' <<<"$B")" "${AUTH[@]}"
    [[ "$HTTP_CODE" == 400 ]] && pass "responses unknown id $m" || fail "responses unknown id $m" "HTTP $HTTP_CODE: $(short_err)"
  done
fi

if on audio; then
  for m in $(split "${SMOKE_SPEECH_MODELS:-}"); do
    section "Speech: $m"
    out="$(mktemp)"
    code="$(curl -sS -o "$out" -w '%{http_code}' "$GW_URL/v1/audio/speech" "${AUTH[@]}" -H 'Content-Type: application/json' \
      -d "$(jq -nc --arg m "$m" --arg v "${SMOKE_VOICE:-alloy}" '{model:$m,input:"smoke test",voice:$v}')")"
    [[ "$code" == 200 && -s "$out" ]] && pass "speech $m" "$(wc -c <"$out" | tr -d ' ') bytes" || fail "speech $m" "HTTP $code"
    rm -f "$out"
  done
  for m in $(split "${SMOKE_TRANSCRIBE_MODELS:-}"); do
    section "Transcription: $m"
    out="$(mktemp)"
    code="$(curl -sS -o "$out" -w '%{http_code}' "$GW_URL/v1/audio/transcriptions" "${AUTH[@]}" \
      -F "model=$m" -F "file=@${SMOKE_AUDIO_FILE:-}")"
    [[ "$code" == 200 ]] && jq -e '.text | type == "string"' "$out" >/dev/null 2>&1 \
      && pass "transcription $m" || fail "transcription $m" "HTTP $code"
    rm -f "$out"
  done
fi

if on decisions; then
  for m in $(split "${SMOKE_DECISION_MODELS:-}"); do
    section "Decisions: $m"
    http POST "$GW_URL/v1/decisions" "$(jq -nc --arg m "$m" '{model:$m,input:"The parcel arrived broken.",questions:[{type:"predicate",name:"damaged",instructions:"Is something damaged?"}]}')" "${AUTH[@]}"
    if [[ "$HTTP_CODE" == 200 ]] && jq -e '.answers[0].probability | type == "number"' <<<"$HTTP_BODY" >/dev/null 2>&1; then
      pass "decisions $m" "${HTTP_MS}ms"
    else fail "decisions $m" "HTTP $HTTP_CODE: $(short_err)"; fi
  done
fi

if on embeddings; then
  for m in $(split "${SMOKE_EMBED_MODELS:-}"); do
    section "Embeddings: $m"
    http POST "$GW_URL/v1/embeddings" "$(jq -nc --arg m "$m" '{model:$m,input:"smoke test"}')" "${AUTH[@]}"
    if [[ "$HTTP_CODE" == 200 ]]; then
      pass "embeddings $m" "dims=$(jq '.data[0].embedding | length' <<<"$HTTP_BODY")"
      jq -e '(.data | length > 0) and (.usage.prompt_tokens | type == "number")' <<<"$HTTP_BODY" >/dev/null 2>&1 \
        && pass "embeddings $m shape" "data non-empty, usage.prompt_tokens is a number" \
        || fail "embeddings $m shape" "want non-empty data[] and numeric usage.prompt_tokens"
    else fail "embeddings $m" "HTTP $HTTP_CODE: $(short_err)"; fi
    http POST "$GW_URL/v1/embeddings" "$(jq -nc --arg m "$m" '{model:$m,input:["smoke one","smoke two"]}')" "${AUTH[@]}"
    if [[ "$HTTP_CODE" == 200 ]]; then
      jq -e '.data | length == 2' <<<"$HTTP_BODY" >/dev/null 2>&1 \
        && pass "embeddings $m array input" "2 vectors" || fail "embeddings $m array input" "want 2 vectors"
    else fail "embeddings $m array input" "HTTP $HTTP_CODE: $(short_err)"; fi
  done
fi

if on mcp; then
  # WI-63. The MCP endpoint answers a key; which tools it has depends on grants.
  section "MCP"
  http POST "$GW_URL/mcp" '{"jsonrpc":"2.0","id":1,"method":"ping"}'
  if [[ "$HTTP_CODE" == 401 ]]; then pass "mcp refuses a call without a key"; else fail "mcp without a key" "HTTP $HTTP_CODE"; fi
  http POST "$GW_URL/mcp" '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' "${AUTH[@]}"
  if [[ "$HTTP_CODE" == 200 ]]; then pass "mcp lists a key's tools"; else fail "mcp tools/list" "HTTP $HTTP_CODE"; fi
fi

if on jobs; then
  # WI-61. A job against the first chat model, when the gateway has jobs on.
  m="$(split "${SMOKE_MODELS:-}" | head -n 1)"
  if [[ -n "$m" ]]; then
    section "Async jobs: $m"
    http POST "$GW_URL/v1/jobs" "$(jq -nc --arg m "$m" '{endpoint:"/v1/chat/completions",request:{model:$m,messages:[{role:"user",content:"Say ok."}]}}')" "${AUTH[@]}"
    if [[ "$HTTP_CODE" == 503 ]]; then skip "jobs" "GW_MASTER_KEY is not set on the gateway"
    elif [[ "$HTTP_CODE" != 202 ]]; then fail "job submit" "HTTP $HTTP_CODE: $(short_err)"
    else
      id="$(jq -r .id <<<"$HTTP_BODY")"; status=queued
      for _ in $(seq 60); do
        http GET "$GW_URL/v1/jobs/$id" "" "${AUTH[@]}"
        status="$(jq -r .status <<<"$HTTP_BODY")"
        [[ "$status" == queued || "$status" == running ]] || break
        sleep 1
      done
      [[ "$status" == succeeded ]] && pass "job finishes" "$id" || fail "job finishes" "status $status"
    fi
  fi
fi

# Opt-in (WI-9): the usage pipeline flushes rollups every 1s, so after the chat
# checks one flush interval is enough. This is the only fixed delay in the suite;
# it is acceptable here because the target is a separate running process.
if on usage; then
  section "Usage rollups"
  if [[ -z "${SMOKE_DB:-}" ]]; then
    skip "usage rollups" "SMOKE_DB not set"
  elif ! need sqlite3; then
    skip "usage rollups" "sqlite3 not installed"
  elif [[ ! -f "$SMOKE_DB" ]]; then
    fail "usage rollups" "SMOKE_DB file not found: $SMOKE_DB"
  else
    sleep 2
    total="$(sqlite3 "$SMOKE_DB" "select coalesce(sum(requests),0) from usage_rollups where granularity='minute' and tag=''" 2>&1)"
    if [[ "$total" =~ ^[0-9]+$ && "$total" -gt 0 ]]; then pass "usage_rollups has requests" "sum=$total"
    else fail "usage_rollups has requests" "sum(requests) = '${total:-}'"; fi
    # Opt-in (WI-13): cost needs a priced model, so only check it with SMOKE_PRICED=1.
    if [[ "${SMOKE_PRICED:-}" == 1 ]]; then
      cost="$(sqlite3 "$SMOKE_DB" "select coalesce(sum(cost_nanousd),0) from usage_rollups where granularity='minute' and tag=''" 2>&1)"
      if [[ "$cost" =~ ^[0-9]+$ && "$cost" -gt 0 ]]; then pass "usage_rollups has cost" "sum=$cost nano-USD"
      else fail "usage_rollups has cost" "sum(cost_nanousd) = '${cost:-}' (is the model priced?)"; fi
    fi
  fi
fi

summary
