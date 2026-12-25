#!/bin/bash
# Entrypoint of the compose `ollama` service: serve, wait until the server
# answers, pull ZW_OLLAMA_MODEL, then stay up with the server. The compose
# healthcheck is "the model is listed", so the service reports healthy only
# once the pull has finished.
#
# Invoked as `/bin/bash /entrypoint.sh`, so it does not need an executable bit.
set -euo pipefail

: "${ZW_OLLAMA_MODEL:?ZW_OLLAMA_MODEL must name the model to pull}"

ollama serve &
pid=$!

# Forward termination to the server so `docker stop` is clean.
stop() {
  kill -TERM "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
  exit 0
}
trap stop TERM INT

ready=0
for _ in $(seq 1 120); do
  if ollama list >/dev/null 2>&1; then
    ready=1
    break
  fi
  sleep 1
done
if [ "$ready" -ne 1 ]; then
  echo "ollama server did not become ready within 120 s" >&2
  exit 1
fi

# A failed pull exits non-zero: the container restarts and the log shows why.
ollama pull "$ZW_OLLAMA_MODEL"

wait "$pid"
