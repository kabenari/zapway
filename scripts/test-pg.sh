#!/usr/bin/env bash
# Run the tests that need Postgres. With ZW_TEST_POSTGRES_DSN (a postgres:// URL)
# they use that server; each test creates and drops its own schema. Without it a
# throwaway container is started on a free loopback port and removed afterwards.
set -euo pipefail
cd "$(dirname "$0")/.."

if [ -z "${ZW_TEST_POSTGRES_DSN:-}" ]; then
	name="zapway-test-pg-$$"
	docker run -d --rm --name "$name" -e POSTGRES_HOST_AUTH_METHOD=trust -p 127.0.0.1::5432 postgres:16-alpine >/dev/null
	trap 'docker stop "$name" >/dev/null' EXIT
	for _ in $(seq 60); do
		# Over TCP: the server the image runs during setup only has a socket.
		if docker exec "$name" pg_isready -q -h 127.0.0.1 -U postgres; then break; fi
		sleep 1
	done
	port="$(docker port "$name" 5432/tcp | head -n 1)"
	export ZW_TEST_POSTGRES_DSN="postgres://postgres@127.0.0.1:${port##*:}/postgres?sslmode=disable"
fi

go test -race -count=1 ./internal/store/... ./internal/requestlog/... ./internal/admin/... ./cmd/gateway/...
