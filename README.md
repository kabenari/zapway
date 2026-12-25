# zapway

A self-hosted, OpenAI-compatible AI gateway in one Go binary, with its own admin UI.

> **Status: pre-release.** No version has been published yet; the
> [changelog](CHANGELOG.md) describes what `v0.1.0` will contain. No provider
> adapter has been verified against a live service (see [Providers](#providers)).

## Why

- **One binary, zero required dependencies.** SQLite is built in, and so is the
  admin UI.
- **Providers behind one slug.** `azure-prod/gpt-5`, `bedrock/claude-sonnet`,
  `ollama/llama3.2`. Apps do not change code when you swap models.
- **OpenAI-compatible.** `POST /v1/chat/completions` (with streaming),
  `POST /v1/embeddings` and `GET /v1/models`.
- **Governance in the open-source core.** Virtual keys, allow and deny lists,
  budgets, and request and token rate limits.
- **Private by default.** Prompts and responses are not stored.

## What is in it

Virtual keys with budgets and RPM/TPM limits; aliases and routing configs
(fallback, load balancing, conditions, retries, timeouts); credential pools;
usage analytics with CSV export; and an admin UI with a playground.

Not built yet: the Anthropic Messages and OpenAI Responses endpoints, OIDC login
and roles, Postgres and Redis, request-body tracing, circuit breakers,
caching, guardrails, budget alerts, an audit log, GitOps `apply` and a Helm
chart.

## Providers

| Type | Service | Status |
|---|---|---|
| `openai` | OpenAI | not verified live |
| `openai-compatible` | Ollama, vLLM and other compatible servers | not verified live |
| `azure-openai` | Azure OpenAI | not verified live |
| `azure-foundry` | Azure AI Foundry | not verified live |
| `bedrock` | AWS Bedrock | not verified live |
| `vertex` | Google Vertex AI | not verified live |
| `anthropic` | Anthropic | not verified live |
| `gemini` | Google Gemini (AI Studio) | not verified live |

"Not verified live" means the adapter passes the recorded-fixture conformance
suite, with fixtures written from the vendor's documentation, but has not been
run against the real service. Please report what breaks.

The built-in price catalogue ([`configs/pricing.yaml`](configs/pricing.yaml)) is
empty, so costs and money budgets count nothing until you set a price on a model
(`pricing_override`) or supply an override file.

## Run a release

These steps apply once a version is published. Replace `0.1.0` with the version
you want. To run from source today, see [Compose with Ollama](#quickstart).

### Docker image

Write the three settings to a private file, so that no secret lands in your
shell history, then start the container:

```bash
(umask 077; printf 'GW_MASTER_KEY=%s\nGW_ADMIN_EMAIL=%s\nGW_ADMIN_PASSWORD=%s\n' \
  "$(openssl rand -base64 32)" "you@example.com" "$(openssl rand -base64 24)" > zapway.env)

docker run -d --name zapway --env-file zapway.env -v zapway-data:/data \
  -p 127.0.0.1:8080:8080 -p 127.0.0.1:8081:8081 ghcr.io/zapway/zapway:0.1.0
```

Open <http://localhost:8081/> and log in with the email and password from
`zapway.env`. Add a provider (with its credential), add or import a model, and
create a virtual key. Then call it, using your own slug and the key you were
shown:

```bash
read -rs GW_KEY   # paste the gw-... key, then press Enter
curl -s localhost:8080/v1/chat/completions -H "authorization: Bearer $GW_KEY" \
  -H 'content-type: application/json' \
  -d '{"model":"<provider-slug>/<model>","messages":[{"role":"user","content":"Say hi"}]}'
```

`zapway.env` holds `GW_MASTER_KEY`. Back it up: without it, stored provider
credentials are unreadable and the gateway refuses to start.

### Binary

Each release has `linux` and `darwin` archives for `amd64` and `arm64`, a
`SHA256SUMS` file and its signature. Download the archive you need with those two
files, then check the signature (with [cosign](https://docs.sigstore.dev/)) and
the checksum before unpacking:

```bash
cosign verify-blob SHA256SUMS --bundle SHA256SUMS.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity https://github.com/zapway/zapway/.github/workflows/release.yml@refs/tags/v0.1.0
sha256sum -c --ignore-missing SHA256SUMS   # macOS: shasum -a 256 -c --ignore-missing SHA256SUMS
tar -xzf zapway_0.1.0_linux_amd64.tar.gz
```

Run `./gateway` from the unpacked folder with the same three variables in its
environment. The database is created at `data/zapway.db` (`GW_DB_PATH`).

### Verify the image

```bash
cosign verify ghcr.io/zapway/zapway:0.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity https://github.com/zapway/zapway/.github/workflows/release.yml@refs/tags/v0.1.0
```

### Upgrading

Stop the gateway, back up the data directory (the `zapway-data` volume, mounted
at `/data`, or the Postgres database) and `GW_MASTER_KEY`, then start the new version on the same data.
Database migrations run at startup.

## Quickstart

Compose with Ollama, built from source. This stack has not yet been run end to
end against a live model.

With Docker (and `bash`, `curl`, `jq`; Windows users run these in WSL), from a clone:

```bash
deploy/init-env.sh      # writes deploy/.env with a fresh master key and admin password
make compose-up         # builds the image and starts the gateway next to Ollama
eval "$(deploy/bootstrap.sh)"   # registers ollama/llama3.2:1b and exports GW_KEY (shown once)
curl -s localhost:8080/v1/chat/completions -H "authorization: Bearer $GW_KEY" \
  -H 'content-type: application/json' \
  -d '{"model":"ollama/llama3.2:1b","messages":[{"role":"user","content":"Say hi"}]}'
```

The first `make compose-up` downloads the model (about 1.3 GB), so it can take
minutes; the command returns once both services are healthy.

To run a released image instead of building one, set `ZW_IMAGE=ghcr.io/zapway/zapway`
and `ZW_TAG` to the version in `deploy/.env`, and use
`docker compose -f deploy/docker-compose.yml up -d --no-build --wait` in place of
`make compose-up`.

Notes:

- Both ports are published on `127.0.0.1` only. Set `ZW_PUBLISH_HOST=0.0.0.0` in
  `deploy/.env` to expose them, and keep the original `Host` header if a reverse
  proxy sits in front of the admin port (see Admin UI below).
- Ollama is not published: it has no auth, and the gateway reaches it at
  `http://ollama:11434/v1` on the compose network. If you run the gateway on the
  host instead, register the provider with `BOOTSTRAP_BASE_URL=http://localhost:11434/v1`.
- `deploy/.env` holds `GW_MASTER_KEY`. Back it up: without it, stored provider
  credentials are unreadable and the gateway refuses to start.
- Data lives in the `gateway-data` volume (SQLite, WAL), which must be a local
  Docker volume, not a network filesystem. `docker compose -f deploy/docker-compose.yml down -v`
  resets everything. `make compose-down` keeps the volumes.
- Another model: set `ZW_OLLAMA_MODEL` in `deploy/.env`. GPU passthrough is not
  included; add a compose override file with the device reservation.
- `make compose-verify` runs the end-to-end proof against the running stack.

### Build and run

Requires Go 1.25+ and [golangci-lint](https://golangci-lint.run) v2 for `make lint`.

```bash
make build   # bin/gateway
make run     # build, then run with text logs; pass flags with ARGS="-data-addr :9000"
make check   # build, vet, lint, sqlc drift check, test (what CI runs)
```

Flags (each also reads a `GW_*` environment variable; a flag beats the environment):
`-data-addr` (`GW_DATA_ADDR`), `-admin-addr` (`GW_ADMIN_ADDR`), `-log-level`
(`GW_LOG_LEVEL`), `-log-format` (`GW_LOG_FORMAT`), `-shutdown-timeout`
(`GW_SHUTDOWN_TIMEOUT`), `-db-path` (`GW_DB_PATH`, default `data/zapway.db`; the
SQLite file is created and migrated at startup), `-version`.

`GW_MASTER_KEY` (environment only, no flag) encrypts provider credentials at
rest. It must be standard base64 of 32 random bytes; generate one with
`openssl rand -base64 32`. It is optional until credentials are stored; a set
but malformed value stops startup.

### Postgres

SQLite is the default. Set `GW_DATABASE_URL` (environment only, because it holds
a password) to keep the same data in Postgres 16 or newer:

```bash
GW_DATABASE_URL='postgres://zapway:...@db.internal:5432/zapway?sslmode=verify-full'
```

`-db-path` then holds no data. Migrations run at startup, under a lock, so
replicas may start together. Each process keeps one `LISTEN` connection to learn
of config changes made by the others, and a transaction-mode pooler such as
PgBouncer breaks it: connect directly or use session mode. There is no tool to
move data from SQLite.

Several replicas on one database share keys, providers, configs, policies, users
and usage analytics. **They do not share the rest**, so read this before adding a
second one:

- Admin sessions are per process: route a client to one replica. A password
  change ends the user's sessions only on the replica that served it; a
  disabled or deleted user is refused everywhere.
- Rate limits and login throttling apply per replica, so N replicas allow N
  times the limit.
- Budgets are not safe: each replica counts only its own spend and overwrites
  the stored total with it. N replicas can spend N times a budget, and a restart
  starts from whichever replica wrote last.
- Circuit breaker and credential cooldown state, and `/metrics`, are per replica.
- All replicas need the same `GW_MASTER_KEY` and pricing override file.
- Upgrade them together: an old binary refuses to start on a newer schema.

`make test-pg` runs the store tests against Postgres.

### Metrics and traces

`GET /metrics` on the admin listener (`:8081`, never the data plane) serves
Prometheus metrics. It is open like the health probes; set `GW_METRICS_TOKEN` to
require `Authorization: Bearer <token>`. Labels carry surface, provider, model,
outcome, status and error kind, never keys, users or request tags.

Set `OTEL_EXPORTER_OTLP_ENDPOINT` (for example `http://localhost:4318`) to export
one span per request over OTLP/HTTP with OpenTelemetry GenAI attributes. The
standard `OTEL_*` variables apply (headers, sampler, service name; default
`zapway`). The span's trace id is the response's `x-gw-trace-id`. Spans carry no
request or response bodies. OTLP over gRPC is not supported.

### Request logging and zero retention

Request and response bodies are not stored unless you ask. It takes both of:

1. A log database: `GW_LOG_DATABASE_URL`, or `GW_DATABASE_URL` when unset. It
   can sit beside a SQLite config store. Without either, nothing is stored.
2. `"tracing": true` in the policy of an organisation (`/api/v1/org/policy`), a
   team (`/api/v1/teams/{id}/policy`) or a key (`/api/v1/keys/{id}/policy`, or
   Keys, Settings in the UI). The most specific one that says wins.

`"zero_retention": true` at **any** of those levels keeps no content, whatever
the others say, and sends native `/v1/responses` calls with `store: false`.
Switching it on does not delete rows already stored.

Logged rows are partitioned by day and deleted after `GW_LOG_RETENTION_DAYS`
(default 7, at most 365). Each body is cut at 256 KiB. Headers are never
stored, and MCP server tokens and tool headers inside a body are redacted;
anything else a user typed is stored as plain text, so protect that database.
Only admins can read the log (UI: Logs). Under load, bodies are dropped before
anything else, so the log is not an audit trail. OTLP spans and metrics carry no
content and are not affected by these settings.

### First admin and the admin API

The admin plane (`:8081`) serves a REST API under `/api/v1`, described by an
OpenAPI 3.1 document at `GET /api/v1/openapi.yaml`. On first start the gateway
creates the first admin from two environment variables (there is no flag for the
password, because flags show in `ps`):

| Variable | Meaning |
|---|---|
| `GW_ADMIN_EMAIL` (flag `-admin-email`) | email of the first admin |
| `GW_ADMIN_PASSWORD` | its password, 12 to 256 characters; set both or neither |
| `GW_SESSION_TTL` (flag `-session-ttl`) | admin session lifetime, default `12h`, at most `30d` |
| `GW_PUBLIC_URL` (flag `-public-url`) | URL clients use to reach the data plane, shown in the playground code snippets; unset, the UI guesses the page host on port 8080 |

They are used only while no admin exists: a later start never changes an
existing admin, so you can remove them from the environment afterwards. Without
them the gateway still starts, but warns and the admin API cannot be used.
Sessions are kept in memory, so a restart logs everyone out.

Quickstart (needs `GW_MASTER_KEY` set, to store the provider credential):

```bash
A=http://localhost:8081/api/v1
TOKEN=$(curl -s $A/auth/login -H 'content-type: application/json' \
  -d "{\"email\":\"$GW_ADMIN_EMAIL\",\"password\":\"$GW_ADMIN_PASSWORD\"}" | jq -r .token)
H="authorization: Bearer $TOKEN"
PID=$(curl -s $A/providers -H "$H" -H 'content-type: application/json' \
  -d '{"slug":"ollama","type":"openai-compatible","base_url":"http://localhost:11434/v1","settings":{"auth_mode":"none"}}' | jq -r .id)
curl -s $A/models -H "$H" -H 'content-type: application/json' \
  -d "{\"provider_id\":\"$PID\",\"name\":\"llama3.2\"}"
curl -s $A/keys -H "$H" -H 'content-type: application/json' -d '{"name":"dev"}'   # prints the gw-... key once
```

A new key reaches the data plane after the next config snapshot publish
(typically milliseconds).

`make sqlc` regenerates the typed queries in `internal/store/sqlstore/sqlcgen`
(the output is committed); `make sqlc-check` fails if it is stale.

## Admin UI

The admin listener (`:8081`) serves a React app that is embedded in the binary.
Open `http://<host>:8081/` and log in with the local admin you bootstrapped with
`GW_ADMIN_EMAIL` and `GW_ADMIN_PASSWORD`. From there you can add providers,
credentials and models, and create, disable and delete virtual keys. A new key is
shown once, in a dialog.

The UI is built with Node but needs no Node to run:

```bash
make build-ui   # npm ci, build the UI into internal/admin/dist, then build bin/gateway
```

A plain `make build` embeds whatever is in `internal/admin/dist`. On a clone that
has not run `make ui` that is nothing, and `GET /` answers 503 with a notice (the
API and probes keep working). Development loop: run the gateway on `:8081`, then
`make ui-dev` for the Vite server on `:5173`, which proxies `/api` to it. If you
put a reverse proxy in front of the admin listener, keep the original `Host`
header: writes made with the session cookie are checked by comparing `Origin` with
`Host`, and a rewritten `Host` makes them fail with 403. After you change
`internal/admin/openapi.yaml`, run `make ui-api` to regenerate the TypeScript
client (`make check` fails until you do).

## Licence

The core is [Apache-2.0](LICENSE). The [`ee/`](ee/) folder is reserved for
enterprise features under a separate source-available licence. It holds no code
today and its [licence](ee/LICENSE) has not been drafted. Licences of the
third-party components in a release are in
[THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES).

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). Coding agents start with [AGENTS.md](AGENTS.md).
Security issues: [SECURITY.md](SECURITY.md).
