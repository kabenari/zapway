# Shared helpers for smoke scripts. Source, don't execute.
# shellcheck shell=bash

PASS=0 FAIL=0 SKIP=0
FAILED_CHECKS=()
SMOKE_TIMEOUT="${SMOKE_TIMEOUT:-60}"
SMOKE_VERBOSE="${SMOKE_VERBOSE:-0}"
PROMPT_TEXT='Reply with exactly the word: pong'

c_green=$'\033[32m' c_red=$'\033[31m' c_yellow=$'\033[33m' c_dim=$'\033[2m' c_off=$'\033[0m'
[[ -t 1 ]] || { c_green='' c_red='' c_yellow='' c_dim='' c_off=''; }

pass() { PASS=$((PASS+1)); printf '  %sPASS%s  %s %s\n' "$c_green" "$c_off" "$1" "${c_dim}${2:-}${c_off}"; }
fail() { FAIL=$((FAIL+1)); FAILED_CHECKS+=("$1"); printf '  %sFAIL%s  %s %s\n' "$c_red" "$c_off" "$1" "${2:-}"; }
skip() { SKIP=$((SKIP+1)); printf '  %sSKIP%s  %s %s\n' "$c_yellow" "$c_off" "$1" "${c_dim}${2:-}${c_off}"; }
section() { printf '\n%s\n' "$1"; }

# Load scripts/smoke/.env if present (never committed).
load_env() {
  local f; f="$(dirname "${BASH_SOURCE[0]}")/.env"
  if [[ -f "$f" ]]; then set -a; . "$f"; set +a; fi
}

now_ms() { perl -MTime::HiRes=time -e 'printf "%d", time*1000'; }

need() { command -v "$1" >/dev/null 2>&1; }

# http METHOD URL [BODY] [header lines...]
# Headers are passed through a file descriptor so secrets never show up in `ps`.
# Sets: HTTP_CODE, HTTP_BODY, HTTP_HEADERS, HTTP_MS
http() {
  local method="$1" url="$2" body="${3:-}"; shift 3 || shift $#
  local hdr bodyf hdrf start end
  hdr="$(mktemp)"; bodyf="$(mktemp)"; hdrf="$(mktemp)"
  printf '%s\n' "$@" >"$hdr"
  start=$(now_ms)
  if [[ -n "$body" ]]; then
    HTTP_CODE=$(curl -sS -X "$method" --max-time "$SMOKE_TIMEOUT" -H @"$hdr" -H 'content-type: application/json' \
      -D "$hdrf" -o "$bodyf" -w '%{http_code}' --data-binary "$body" "$url" 2>/dev/null) || HTTP_CODE=000
  else
    HTTP_CODE=$(curl -sS -X "$method" --max-time "$SMOKE_TIMEOUT" -H @"$hdr" \
      -D "$hdrf" -o "$bodyf" -w '%{http_code}' "$url" 2>/dev/null) || HTTP_CODE=000
  fi
  end=$(now_ms)
  HTTP_MS=$(( end - start ))
  HTTP_BODY="$(cat "$bodyf")"; HTTP_HEADERS="$(cat "$hdrf")"
  rm -f "$hdr" "$bodyf" "$hdrf"
  [[ "$SMOKE_VERBOSE" == 1 ]] && printf '%s\n%s\n' "${c_dim}$HTTP_CODE $url" "${HTTP_BODY:0:400}${c_off}" >&2
  return 0
}

header_value() { grep -i "^$1:" <<<"$HTTP_HEADERS" | head -1 | cut -d: -f2- | tr -d '\r' | sed 's/^ //'; }

short_err() { jq -r '(.error.message // .error // .message // .) | tostring' <<<"$HTTP_BODY" 2>/dev/null | head -c 200 || head -c 200 <<<"$HTTP_BODY"; }

# Assert an OpenAI-style chat completion response.
check_openai_chat() {
  local name="$1" text
  if [[ "$HTTP_CODE" != 200 ]]; then fail "$name" "HTTP $HTTP_CODE: $(short_err)"; return; fi
  text="$(jq -r '.choices[0].message.content // empty' <<<"$HTTP_BODY")"
  local usage; usage="$(jq -r '.usage.total_tokens // empty' <<<"$HTTP_BODY")"
  if [[ -z "$text" ]]; then fail "$name" "empty content"; return; fi
  pass "$name" "${HTTP_MS}ms tokens=${usage:-?} → ${text:0:40}"
}

# Assert an SSE stream body (OpenAI chat or Anthropic messages).
check_sse() {
  local name="$1" kind="$2" events
  if [[ "$HTTP_CODE" != 200 ]]; then fail "$name" "HTTP $HTTP_CODE: $(short_err)"; return; fi
  events=$(grep -c '^data:' <<<"$HTTP_BODY" || true)
  if [[ "$events" -lt 2 ]]; then fail "$name" "only $events SSE events"; return; fi
  case "$kind" in
    openai) grep -q '^data: \[DONE\]' <<<"$HTTP_BODY" || { fail "$name" "no [DONE] terminator"; return; } ;;
    anthropic) grep -q 'message_stop' <<<"$HTTP_BODY" || { fail "$name" "no message_stop event"; return; } ;;
    gemini) grep -q '"finishReason"' <<<"$HTTP_BODY" || { fail "$name" "no finishReason in the stream"; return; } ;;
    responses) grep -q 'response.completed' <<<"$HTTP_BODY" || { fail "$name" "no response.completed event"; return; } ;;
  esac
  pass "$name" "${HTTP_MS}ms events=$events"
}

chat_body() { # model stream(true/false) [token-field]
  jq -nc --arg m "$1" --argjson s "$2" --arg p "$PROMPT_TEXT" --arg f "${3:-max_tokens}" \
    '{model:$m, stream:$s, messages:[{role:"user",content:$p}]} + {($f): 32}
     + (if $s then {stream_options:{include_usage:true}} else {} end)'
}

summary() {
  printf '\n%s passed, %s failed, %s skipped\n' "$PASS" "$FAIL" "$SKIP"
  if [[ $FAIL -gt 0 ]]; then printf '  failed: %s\n' "${FAILED_CHECKS[@]}"; return 1; fi
}
