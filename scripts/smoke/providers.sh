#!/usr/bin/env bash
# Direct provider checks: call each upstream WITHOUT the gateway to prove the
# credentials and model names you plan to configure actually work.
# A provider runs only when its env vars are set (see .env.example).
#
# Usage: scripts/smoke/providers.sh [provider ...]
#   providers: openai anthropic gemini azure azure-entra foundry compat ollama bedrock vertex
set -uo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
load_env
need curl || { echo "curl required"; exit 2; }
need jq || { echo "jq required"; exit 2; }

ONLY=("$@")
want() { [[ ${#ONLY[@]} -eq 0 ]] && return 0; local p; for p in "${ONLY[@]}"; do [[ "$p" == "$1" ]] && return 0; done; return 1; }

# OpenAI-compatible chat + stream against BASE (…/v1 style, without /chat/completions)
openai_like() { # label base model tokenfield headers...
  local label="$1" base="$2" model="$3" tf="$4"; shift 4
  http POST "$base/chat/completions" "$(chat_body "$model" false "$tf")" "$@"
  check_openai_chat "$label chat ($model)"
  http POST "$base/chat/completions" "$(chat_body "$model" true "$tf")" "$@"
  check_sse "$label stream ($model)" openai
}

if want openai; then
  section "OpenAI"
  if [[ -n "${OPENAI_API_KEY:-}" ]]; then
    openai_like openai "${OPENAI_BASE_URL:-https://api.openai.com/v1}" "${OPENAI_MODEL:-gpt-5-mini}" max_completion_tokens \
      "authorization: Bearer $OPENAI_API_KEY"
  else skip openai "OPENAI_API_KEY not set"; fi
fi

if want anthropic; then
  section "Anthropic"
  if [[ -n "${ANTHROPIC_API_KEY:-}" ]]; then
    M="${ANTHROPIC_MODEL:-claude-haiku-5-5}"
    H=("x-api-key: $ANTHROPIC_API_KEY" "anthropic-version: 2023-06-01")
    B="$(jq -nc --arg m "$M" --arg p "$PROMPT_TEXT" '{model:$m,max_tokens:32,messages:[{role:"user",content:$p}]}')"
    http POST https://api.anthropic.com/v1/messages "$B" "${H[@]}"
    if [[ "$HTTP_CODE" == 200 ]]; then
      pass "anthropic messages ($M)" "${HTTP_MS}ms → $(jq -r '.content[0].text' <<<"$HTTP_BODY" | head -c 40)"
    else fail "anthropic messages ($M)" "HTTP $HTTP_CODE: $(short_err)"; fi
    http POST https://api.anthropic.com/v1/messages "$(jq -c '.stream=true' <<<"$B")" "${H[@]}"
    check_sse "anthropic stream ($M)" anthropic
  else skip anthropic "ANTHROPIC_API_KEY not set"; fi
fi

if want gemini; then
  section "Google Gemini (AI Studio, native generateContent)"
  if [[ -n "${GEMINI_API_KEY:-}" ]]; then
    M="${GEMINI_MODEL:-gemini-2.5-flash}"
    GB="https://generativelanguage.googleapis.com/v1beta/models/$M"
    B="$(jq -nc --arg p "$PROMPT_TEXT" '{contents:[{role:"user",parts:[{text:$p}]}],generationConfig:{maxOutputTokens:64}}')"
    http POST "$GB:generateContent" "$B" "x-goog-api-key: $GEMINI_API_KEY"
    if [[ "$HTTP_CODE" == 200 ]]; then
      pass "gemini generateContent ($M)" "${HTTP_MS}ms → $(jq -r '.candidates[0].content.parts[0].text // empty' <<<"$HTTP_BODY" | head -c 40)"
    else fail "gemini generateContent ($M)" "HTTP $HTTP_CODE: $(short_err)"; fi
    http POST "$GB:streamGenerateContent?alt=sse" "$B" "x-goog-api-key: $GEMINI_API_KEY"
    check_sse "gemini stream ($M)" gemini
  else skip gemini "GEMINI_API_KEY not set"; fi
fi

if want azure; then
  section "Azure OpenAI"
  if [[ -n "${AZURE_OPENAI_ENDPOINT:-}" && -n "${AZURE_OPENAI_API_KEY:-}" && -n "${AZURE_OPENAI_DEPLOYMENT:-}" ]]; then
    V="${AZURE_OPENAI_API_VERSION:-2024-10-21}"
    U="${AZURE_OPENAI_ENDPOINT%/}/openai/deployments/$AZURE_OPENAI_DEPLOYMENT/chat/completions?api-version=$V"
    B="$(chat_body "$AZURE_OPENAI_DEPLOYMENT" false max_completion_tokens | jq -c 'del(.model)')"
    http POST "$U" "$B" "api-key: $AZURE_OPENAI_API_KEY"
    check_openai_chat "azure chat ($AZURE_OPENAI_DEPLOYMENT)"
    http POST "$U" "$(jq -c '.stream=true | .stream_options={include_usage:true}' <<<"$B")" "api-key: $AZURE_OPENAI_API_KEY"
    check_sse "azure stream ($AZURE_OPENAI_DEPLOYMENT)" openai
  else skip azure "AZURE_OPENAI_ENDPOINT / _API_KEY / _DEPLOYMENT not set"; fi
fi

if want azure-entra; then
  section "Azure OpenAI (Entra ID bearer token from the az CLI)"
  if [[ -n "${AZURE_OPENAI_ENDPOINT:-}" && -n "${AZURE_OPENAI_DEPLOYMENT:-}" ]] && need az; then
    TOKEN="$(az account get-access-token --resource https://cognitiveservices.azure.com --query accessToken --output tsv 2>/dev/null)"
    if [[ -z "$TOKEN" ]]; then fail "azure-entra token" "az account get-access-token failed; run: az login"; else
      V="${AZURE_OPENAI_API_VERSION:-2024-10-21}"
      U="${AZURE_OPENAI_ENDPOINT%/}/openai/deployments/$AZURE_OPENAI_DEPLOYMENT/chat/completions?api-version=$V"
      B="$(chat_body "$AZURE_OPENAI_DEPLOYMENT" false max_completion_tokens | jq -c 'del(.model)')"
      http POST "$U" "$B" "authorization: Bearer $TOKEN"
      check_openai_chat "azure-entra chat ($AZURE_OPENAI_DEPLOYMENT)"
      http POST "$U" "$(jq -c '.stream=true | .stream_options={include_usage:true}' <<<"$B")" "authorization: Bearer $TOKEN"
      check_sse "azure-entra stream ($AZURE_OPENAI_DEPLOYMENT)" openai
    fi
  else skip azure-entra "AZURE_OPENAI_ENDPOINT / _DEPLOYMENT not set or az CLI missing"; fi
fi

if want foundry; then
  section "Azure AI Foundry (model inference)"
  # AZURE_FOUNDRY_ENDPOINT is the inference base URL, including any /models prefix.
  if [[ -n "${AZURE_FOUNDRY_ENDPOINT:-}" && -n "${AZURE_FOUNDRY_API_KEY:-}" && -n "${AZURE_FOUNDRY_MODEL:-}" ]]; then
    V="${AZURE_FOUNDRY_API_VERSION:-2024-05-01-preview}"
    U="${AZURE_FOUNDRY_ENDPOINT%/}/chat/completions"; [[ -n "$V" ]] && U="$U?api-version=$V"
    KH="api-key: $AZURE_FOUNDRY_API_KEY"
    [[ "${AZURE_FOUNDRY_KEY_HEADER:-api-key}" == bearer ]] && KH="authorization: Bearer $AZURE_FOUNDRY_API_KEY"
    B="$(chat_body "$AZURE_FOUNDRY_MODEL" false max_tokens)"
    http POST "$U" "$B" "$KH"
    check_openai_chat "foundry chat ($AZURE_FOUNDRY_MODEL)"
    http POST "$U" "$(jq -c '.stream=true | .stream_options={include_usage:true}' <<<"$B")" "$KH"
    check_sse "foundry stream ($AZURE_FOUNDRY_MODEL)" openai
  else skip foundry "AZURE_FOUNDRY_ENDPOINT / _API_KEY / _MODEL not set"; fi
fi

if want compat; then
  section "OpenAI-compatible (Groq, Together, vLLM, …)"
  if [[ -n "${OPENAI_COMPAT_BASE_URL:-}" && -n "${OPENAI_COMPAT_MODEL:-}" ]]; then
    H=(); [[ -n "${OPENAI_COMPAT_API_KEY:-}" ]] && H=("authorization: Bearer $OPENAI_COMPAT_API_KEY")
    openai_like compat "${OPENAI_COMPAT_BASE_URL%/}" "$OPENAI_COMPAT_MODEL" max_tokens "${H[@]}"
  else skip compat "OPENAI_COMPAT_BASE_URL / _MODEL not set"; fi
fi

if want ollama; then
  section "Ollama"
  if [[ -n "${OLLAMA_URL:-}" ]]; then
    M="${OLLAMA_MODEL:-llama3.2}"
    http GET "${OLLAMA_URL%/}/api/tags" ""
    if [[ "$HTTP_CODE" == 200 ]] && jq -e --arg m "$M" '.models[]? | select(.name|startswith($m))' <<<"$HTTP_BODY" >/dev/null; then
      pass "ollama model present ($M)"
      openai_like ollama "${OLLAMA_URL%/}/v1" "$M" max_tokens
    else
      fail "ollama model present ($M)" "HTTP $HTTP_CODE or model missing; run: ollama pull $M"
    fi
  else skip ollama "OLLAMA_URL not set"; fi
fi

if want bedrock; then
  section "AWS Bedrock (Converse via aws CLI, default credential chain)"
  if [[ -n "${BEDROCK_MODEL:-}" ]] && need aws; then
    R="${AWS_REGION:-${AWS_DEFAULT_REGION:-us-east-1}}"
    ID_ARN="$(aws sts get-caller-identity --query Arn --output text 2>/dev/null)" \
      && pass "bedrock identity" "$ID_ARN" || fail "bedrock identity" "aws sts get-caller-identity failed"
    start=$(date +%s)
    if OUT="$(aws bedrock-runtime converse --region "$R" --model-id "$BEDROCK_MODEL" \
          --messages "$(jq -nc --arg p "$PROMPT_TEXT" '[{role:"user",content:[{text:$p}]}]')" \
          --inference-config '{"maxTokens":32}' --output json 2>&1)"; then
      pass "bedrock converse ($BEDROCK_MODEL)" "$(( $(date +%s)-start ))s → $(jq -r '.output.message.content[0].text' <<<"$OUT" | head -c 40)"
    else fail "bedrock converse ($BEDROCK_MODEL)" "$(head -c 200 <<<"$OUT")"; fi
    # The identity above is the one the iam_role mode resolves (default chain).
    # With BEDROCK_ROLE_ARN set, also show the identity the assume_role mode gets.
    if [[ -n "${BEDROCK_ROLE_ARN:-}" ]]; then
      if AR_ARN="$(aws sts assume-role --role-arn "$BEDROCK_ROLE_ARN" --role-session-name zapway-smoke \
            --query AssumedRoleUser.Arn --output text 2>&1)"; then
        pass "bedrock assume-role identity" "$AR_ARN"
      else fail "bedrock assume-role identity" "$(head -c 200 <<<"$AR_ARN")"; fi
    fi
    # converse-stream: the CLI has no streaming subcommand for bedrock-runtime, so
    # check the stream endpoint with a signed curl when --aws-sigv4 is available.
    if need curl && [[ -n "${AWS_ACCESS_KEY_ID:-}" && -n "${AWS_SECRET_ACCESS_KEY:-}" ]]; then
      ESC="$(jq -rn --arg m "$BEDROCK_MODEL" '$m|@uri')"
      B="$(jq -nc --arg p "$PROMPT_TEXT" '{messages:[{role:"user",content:[{text:$p}]}],inferenceConfig:{maxTokens:32}}')"
      HDR=(); [[ -n "${AWS_SESSION_TOKEN:-}" ]] && HDR=(-H "x-amz-security-token: $AWS_SESSION_TOKEN")
      CODE="$(curl -s -o /dev/null -w '%{http_code}' --max-time 60 --aws-sigv4 "aws:amz:$R:bedrock" \
        --user "$AWS_ACCESS_KEY_ID:$AWS_SECRET_ACCESS_KEY" "${HDR[@]}" -H 'content-type: application/json' \
        -d "$B" "https://bedrock-runtime.$R.amazonaws.com/model/$ESC/converse-stream" 2>/dev/null)"
      [[ "$CODE" == 200 ]] && pass "bedrock converse-stream ($BEDROCK_MODEL)" "HTTP 200" \
        || fail "bedrock converse-stream ($BEDROCK_MODEL)" "HTTP $CODE"
    else skip "bedrock converse-stream" "needs curl and static AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY"; fi
  else skip bedrock "BEDROCK_MODEL not set or aws CLI missing"; fi
fi

if want vertex; then
  section "Google Vertex AI (gcloud ADC token)"
  if [[ -n "${VERTEX_PROJECT:-}" && -n "${VERTEX_MODEL:-}" ]] && need gcloud; then
    R="${VERTEX_REGION:-us-central1}"
    HOST="$R-aiplatform.googleapis.com"; [[ "$R" == global ]] && HOST="aiplatform.googleapis.com"
    TOKEN="$(gcloud auth print-access-token 2>/dev/null)"
    if [[ -z "$TOKEN" ]]; then fail "vertex token" "gcloud auth print-access-token failed"; else
      U="https://$HOST/v1/projects/$VERTEX_PROJECT/locations/$R/publishers/google/models/$VERTEX_MODEL:generateContent"
      B="$(jq -nc --arg p "$PROMPT_TEXT" '{contents:[{role:"user",parts:[{text:$p}]}],generationConfig:{maxOutputTokens:32}}')"
      http POST "$U" "$B" "authorization: Bearer $TOKEN"
      if [[ "$HTTP_CODE" == 200 ]]; then
        pass "vertex generateContent ($VERTEX_MODEL)" "${HTTP_MS}ms → $(jq -r '.candidates[0].content.parts[0].text' <<<"$HTTP_BODY" | head -c 40)"
      else fail "vertex generateContent ($VERTEX_MODEL)" "HTTP $HTTP_CODE: $(short_err)"; fi
      U="https://$HOST/v1/projects/$VERTEX_PROJECT/locations/$R/publishers/google/models/$VERTEX_MODEL:streamGenerateContent?alt=sse"
      http POST "$U" "$B" "authorization: Bearer $TOKEN"
      [[ "$HTTP_CODE" == 200 ]] && pass "vertex streamGenerateContent ($VERTEX_MODEL)" "HTTP 200" \
        || fail "vertex streamGenerateContent ($VERTEX_MODEL)" "HTTP $HTTP_CODE: $(short_err)"
      if [[ -n "${VERTEX_CLAUDE_MODEL:-}" ]]; then
        U="https://$HOST/v1/projects/$VERTEX_PROJECT/locations/$R/publishers/anthropic/models/$VERTEX_CLAUDE_MODEL:rawPredict"
        CB="$(jq -nc --arg p "$PROMPT_TEXT" '{anthropic_version:"vertex-2023-10-16",max_tokens:32,messages:[{role:"user",content:$p}]}')"
        http POST "$U" "$CB" "authorization: Bearer $TOKEN"
        if [[ "$HTTP_CODE" == 200 ]]; then
          pass "vertex rawPredict ($VERTEX_CLAUDE_MODEL)" "${HTTP_MS}ms → $(jq -r '.content[0].text' <<<"$HTTP_BODY" | head -c 40)"
        else fail "vertex rawPredict ($VERTEX_CLAUDE_MODEL)" "HTTP $HTTP_CODE: $(short_err)"; fi
      fi
      # The identity the gateway's Test connection reports for this token.
      WHO="$(gcloud config get-value account 2>/dev/null)"
      [[ -n "$WHO" ]] && pass "vertex caller identity" "$WHO" || skip "vertex caller identity" "gcloud account not set"
    fi
  else skip vertex "VERTEX_PROJECT / VERTEX_MODEL not set or gcloud missing"; fi
fi

summary
