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
  `POST /v1/embeddings`, audio (`/v1/audio/speech`,
  `/v1/audio/transcriptions`), `POST /v1/decisions` and `GET /v1/models`.
- **Governance in the open-source core.** Virtual keys, allow and deny lists,
  budgets, and request and token rate limits.
- **Private by default.** Prompts and responses are not stored.

## What is in it

Virtual keys with budgets and RPM/TPM limits; aliases and routing configs
(fallback, load balancing, conditions, retries, timeouts); credential pools;
usage analytics with CSV export; and an admin UI with a playground.

On Kubernetes, use the [Helm chart](deploy/helm/zapway/README.md).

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
empty, so costs are not counted, and a key, team or organisation with a money
budget is refused (403 `model_unpriced`) until the model has a price: see
[Pricing a model](#pricing-a-model).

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

#### Limit policies

In the admin UI a key gets its limits from a named policy (Policies page): allowed
and denied models, requests and tokens per minute, budgets (per key, or one pot
shared by the policy's keys) and request logging. Editing a policy changes every
key on it. A key's owner can ask for another policy; an admin approves or rejects
it. Upgrading changes no existing key: each keeps its own limits until an admin
gives it a policy. A shared budget without a provider appears as a shared policy
that cannot be given to a key until its models and rate limits are filled in.
The API still accepts limits stated on a key, as below.

#### Upgrading: every key now needs limits

A virtual key works only when its own limits are all stated: allowed models,
requests and tokens per minute, and a budget. A limit you do not want is stated
as such (`["*"]`, `0`, `"unlimited_budget": true`); leaving one out is never read
as unlimited. There is no automatic migration.

1. After upgrading, keys without complete limits answer 403 `key_limits_missing`.
   The Keys page marks them "No limits: refused" (API: `"has_limits": false`).
2. For each, pick a policy under Keys, Settings, or call the API. The key
   string does not change, and existing keys keep their expiry (or none).

   ```bash
   curl -s -X PUT $A/keys/$KEY_ID/limits -H "$H" -H 'content-type: application/json' \
     -d '{"allowed_models":["*"],"rate_limits":{"rpm":60,"tpm":100000},"budgets":[{"period":"monthly","limit_usd":10}]}'
   ```

3. Review organisation and team policies. Limits now combine to the strictest: a
   model must be allowed at every level that has a list (include any alias
   clients call by name), the lowest non-zero rpm and tpm apply, and `strict`
   enforcement at any level wins.
4. Scripts that create keys must send the limits and `expires_at` (`null` for
   never). See [First admin and the admin API](#first-admin-and-the-admin-api).
5. Price your models before keeping a budget (below).

Also new: `n` is at most 128 and the output token limit at most 1,000,000, and a
failed call that reached the provider still counts against the rate limits.

#### Provider limits

On a provider's page (or `PUT $A/providers/{id}/limits` and
`.../credentials/{cred_id}/limits`) set requests per minute, tokens per minute
and a budget for the whole provider and for each of its keys. They count every
caller. A full key is skipped for the next one; when none has room the request
follows its fallback config or gets 429 `provider_limit_exceeded`. A budget
needs a price for every model called. Each attempt reserves its estimated tokens
and cost first, so a budget can be passed only by how far those estimates were
low.

#### Headroom routing

A config with `"strategy":{"mode":"headroom"}` sends each call where there is
room, and moves on before a limit is hit:

```json
{"strategy": {"mode": "headroom", "saver": {"at_percent": 80, "model": "openai/small"}},
 "targets": [{"model": "openai/gpt", "weight": 2}, {"model": "azure/gpt", "weight": 1}]}
```

For each request, from memory only:

1. **Saver** (optional). Once the caller's budget (key, service account, team or
   shared budget) is `at_percent` used, the saver model replaces the targets, if
   the key may use it and it has a price. At 100% the call is refused as before.
2. **Commitment.** A target whose provider has a commitment or credit with money
   left comes first, the one ending soonest first, while it has 5% room or more.
3. **Room.** Otherwise targets share the calls by weight times room. Room is read
   from the provider limits above and from the provider's rate limit reply
   headers. With no information the weights alone decide.

A request moved to the saver model does not go back to the normal targets if the
saver fails; while the saver's circuit is open, the normal targets are used.

A failed call goes to the next target, only before the first byte. The reply
header `x-gw-route-reason` and the log detail say why: `budget_saver`,
`commitment`, `room` or `weights`.

Set a commitment or credit on a provider's page (or `PUT
$A/providers/{id}/commitment`). Its used amount is an estimate: **only calls
through this gateway are counted.** The `commitment` alert warns when a
commitment will not be used up, or a credit is 90% used or will run out early.
Room and reply headers are counted per replica.

#### Pricing a model

The shipped price list is empty, so a finite budget refuses every model that has
no price. Set one on the model when you add it, in USD per 1 million tokens,
copied from the vendor's price page. A price of `0`, set on purpose, counts as
priced.

```bash
curl -s $A/models -H "$H" -H 'content-type: application/json' \
  -d "{\"provider_id\":\"$PID\",\"name\":\"llama3.2\",\"pricing_override\":{\"input_per_mtok\":0,\"output_per_mtok\":0}}"
```

For a model that already exists, send the same `pricing_override` with
`PATCH $A/models/{id}`. To price many at once, use the
[override file](configs/README.md#the-override-file).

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
  host instead, register the provider with `BOOTSTRAP_BASE_URL=http://localhost:11434/v1`
  and start the gateway with `GW_ALLOWED_PRIVATE_HOSTS=localhost` (see
  [Provider addresses](#provider-addresses)).
- `deploy/.env` holds `GW_MASTER_KEY`. Back it up: without it, stored provider
  credentials are unreadable and the gateway refuses to start.
- Data lives in the `gateway-data` volume (SQLite, WAL), which must be a local
  Docker volume, not a network filesystem. `docker compose -f deploy/docker-compose.yml down -v`
  resets everything. `make compose-down` keeps the volumes.
- Another model: set `ZW_OLLAMA_MODEL` in `deploy/.env`. GPU passthrough is not
  included; add a compose override file with the device reservation.
- `make compose-verify` runs the end-to-end proof against the running stack.

### Build and run

Requires Go 1.26.12+ and [golangci-lint](https://golangci-lint.run) v2 for `make lint`.

```bash
make build   # bin/gateway
make run     # build, then run with text logs; pass flags with ARGS="-data-addr :9000"
make check   # build, vet, lint, sqlc drift check, test (what CI runs)
```

Flags (each also reads a `GW_*` environment variable; a flag beats the environment):
`-data-addr` (`GW_DATA_ADDR`), `-admin-addr` (`GW_ADMIN_ADDR`), `-log-level`
(`GW_LOG_LEVEL`), `-log-format` (`GW_LOG_FORMAT`), `-shutdown-timeout`
(`GW_SHUTDOWN_TIMEOUT`), `-db-path` (`GW_DB_PATH`, default `data/zapway.db`; the
SQLite file is created and migrated at startup), `-body-read-timeout`
(`GW_BODY_READ_TIMEOUT`, default `60s`: how long a request body may take to
arrive), `-version`.

Request hardening, set in a key's policy (`PUT /api/v1/keys/{id}/policy`):

- Request fields the gateway does not know are not forwarded to the provider,
  and the response carries `x-gw-warning: fields_dropped`. This includes paid
  options such as `service_tier`, `web_search_options` and audio output. List
  names in `extra_fields` (`["*"]` for any) to forward them.
- A key may have 100 requests in flight; more get a 429. Set
  `rate_limits.max_parallel` to change it (0 means no limit).

Claude Code and the Anthropic SDKs use `POST /v1/messages` (and
`/v1/messages/count_tokens`), with the gateway key as a bearer token or
`x-api-key`:

```bash
export ANTHROPIC_BASE_URL=http://localhost:8080
export ANTHROPIC_AUTH_TOKEN="$GW_KEY"
```

Give the model names Claude Code sends (for example `claude-sonnet-4-6`) as
aliases to your Claude targets, or pick a slug with `--model`. On this endpoint:

- Hosted tools (web search, code execution and others billed beyond tokens) are
  refused unless the key's `extra_fields` lists `tool:<type without date>`, for
  example `tool:web_search` for Claude Code's WebSearch.
- `anthropic-beta` values that could raise the price are dropped
  (`x-gw-warning: betas_dropped`) unless it lists `beta:<name without date>`.

This has been tested against a fake Bedrock only, not yet against AWS.

`POST /v1/responses` works with any chat target. On OpenAI and Azure OpenAI the
provider keeps the response, and `previous_response_id` follow-ups go back to the
same target and credential, with no fallback:

- Only the key that created a response can continue it, for 30 days. Any other id
  gets `previous_response_not_found`; a target that is down gets a 503
  `affinity_target_unavailable`. Another replica learns of a response only when it
  restarts.
- Responses are not kept by translated targets (`x-gw-warning: store_ignored`),
  under `zero_retention`, or with `store: false`.
- Because tenants can share a provider credential, references to other provider
  state are refused: `conversation`, `item_reference` and other id-only items,
  stored `prompt` templates and `file_id` (the last two unless the key's
  `extra_fields` lists them). Retrieving, deleting and cancelling responses, and
  `background`, are not offered.
- Hosted tools need `tool:<type without date>` in `extra_fields`, as above.

This has been tested against a fake OpenAI only.

The admin listener defaults to `127.0.0.1:8081`, so only this machine can reach
it (the data plane defaults to `:8080`, all interfaces). To reach the admin UI,
API or `/metrics` from another host, set `-admin-addr :8081`, and protect the
port. The Docker image already sets `GW_ADMIN_ADDR=:8081`; publish it on the
host's loopback as shown above. The SQLite database and its `-wal` and `-shm`
files are kept readable by their owner only (0600).

`GW_MASTER_KEY` (environment only, no flag) encrypts provider credentials at
rest. It must be standard base64 of 32 random bytes; generate one with
`openssl rand -base64 32`. It is optional until credentials are stored; a set
but malformed value stops startup.

#### Rotating the master key

1. Generate the new key: `openssl rand -base64 32`.
2. Set `GW_MASTER_KEY` to the new key and `GW_MASTER_KEY_PREVIOUS` to the old
   one, and restart **every** replica. Credentials written under either key work.
3. With the same environment (and `-db-path`, if you set one), run the command
   below. It re-encrypts every credential in one transaction: all or nothing.

   ```bash
   gateway -reencrypt-credentials
   # Docker Compose:
   docker compose -f deploy/docker-compose.yml run --rm gateway -reencrypt-credentials
   ```

4. Remove `GW_MASTER_KEY_PREVIOUS` and restart. The old key is no longer needed
   for the live database.

Keep the old key with any backup taken before step 3, which still needs it. If
the old key leaked, rotate the provider API keys too: re-encrypting does not
protect copies of the old database.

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
- Provider limits (set on a provider's page) are counted the same way: each
  replica allows the full limit. Divide a limit by the number of replicas.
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

### Teams, users and budgets

Admins manage them in the UI (Teams, Users) or the API. A key created for a
team spends from the team's budget and the organisation's, on top of its own
limits:

```bash
curl -s -X PUT $A/teams/$TEAM_ID/budgets/monthly -H "$H" -H 'content-type: application/json' \
  -d '{"limit_usd":100}'
```

The organisation's is at `$A/org/budgets/monthly`; `DELETE` removes one. A new
budget counts spend from the moment it is set, and while one applies, models
without a price are refused. The rate limits in a team or organisation policy
apply to each key on its own: they are not a shared total. Disabling a user
does not disable their keys.

#### Shared and provider budgets

A shared budget is a named limit that any number of keys spend from, as one
total. Give it a `provider_id` and only calls that provider serves count.

```bash
curl -s -X POST $A/shared-budgets -H "$H" -H 'content-type: application/json' \
  -d '{"name":"azure cap","provider_id":"'$PROVIDER_ID'","budgets":[{"period":"monthly","limit_usd":500}]}'
```

Attach keys with `budget_ids` in `POST /keys` or `PUT /keys/{id}/limits` (absent
keeps the attachments, `[]` removes them). A key may have up to 20, and every
applying budget is checked: its own, shared, team, service account and
organisation. A shared budget without a provider also satisfies the key's
budget requirement; a provider one does not.

When a provider budget is spent, requests move to the config's other
deployments, and get 429 when there is none. A shared budget cannot be deleted
while a key uses it, nor a provider while a budget names it.

#### Budget alerts

Every budget (key, service account, team, organisation, shared and provider) can
raise an alert at 50%, 80% and 100% of its limit, once per threshold per period.
Alerts go to the channels added on the **Alerts** page (see below), and to the
channels set through the environment:

| Variable | Channel |
|---|---|
| `GW_ALERT_WEBHOOK_URL` | JSON `POST` with `text`, `threshold`, `scope`, `name`, `period`, `limit_usd`, `spent_usd` and `reset_at` |
| `GW_ALERT_SLACK_WEBHOOK_URL` | Slack incoming webhook |
| `GW_ALERT_SMTP_ADDR` | email through this `host:port` (465 is implicit TLS, otherwise STARTTLS) |
| `GW_ALERT_SMTP_USERNAME`, `GW_ALERT_SMTP_PASSWORD` | SMTP login (`PLAIN`), only over TLS |
| `GW_ALERT_EMAIL_FROM`, `GW_ALERT_EMAIL_TO` | sender, and recipients separated by commas |

A private or loopback webhook or mail server must be listed in
`GW_ALLOWED_PRIVATE_HOSTS`. Budgets are checked every 10 seconds, away from the
request path. When several thresholds are crossed at once, one alert names the
highest. Strict enforcement refuses requests before spend reaches the limit, so
a budget that is at least 80% spent and refuses one counts as 100%. A channel
that fails is retried on its own for a day; the others are not sent it again.
A `total` budget alerts once per threshold ever, also after its limit is raised.
When first turned on, budgets already past a threshold alert once.

#### Alert channels

Admins add channels on the **Alerts** page (`/api/v1/alert-channels`): Slack,
email, PagerDuty, Microsoft Teams, or a webhook of your own. No restart is
needed. Each channel picks what it gets: budget thresholds, model watch
problems, security findings, finished skill runs and benchmarks, a provider
that is down, many server errors, and policy requests. PagerDuty takes only the
alerts that can end, and closes the incident when they do. A channel may name
teams: a team's alerts then go only to the channels that name it. The channels
from `GW_ALERT_*` are listed there too, read only, and get budget, model watch,
skill run and security finding alerts as before.

- Saving a channel needs `GW_MASTER_KEY`. Web addresses, keys and passwords are
  stored encrypted and never shown again. Use **Test** to see the real answer.
- Private and loopback addresses are refused unless listed in
  `GW_ALLOWED_PRIVATE_HOSTS`; only those may use plain `http`.
- A webhook gets JSON signed in the Standard Webhooks way (`webhook-id`,
  `webhook-timestamp`, `webhook-signature`). The signing secret is shown once.
- A failed delivery is retried with growing waits for a day. The History tab
  shows each attempt and is kept for 90 days.

#### Settings

The **Settings** page turns the security checks and the model watch on or off and
sets how long request logs are kept, without a restart. A value set by a flag or
environment variable on the server wins and is shown as locked. Keeping logs for
fewer days asks for confirmation, because it deletes rows.

#### Service accounts

A service account is an identity for a program, owned by a team. It cannot sign
in, and its keys keep working when the person who made it leaves. Disabling the
account stops all its keys. It can have its own policy and budgets
(`$A/service-accounts/{id}/policy` and `/budgets/{period}`), shared by its keys.

```bash
curl -s -X POST $A/service-accounts -H "$H" -H 'content-type: application/json' \
  -d '{"team_id":"'$TEAM_ID'","name":"nightly-job"}'
```

Create its keys with `service_account_id` in `POST /keys`. Analytics can group
by `service_account`.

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

### MCP servers

Register remote MCP servers (Streamable HTTP) on the **MCP servers** page, then
give each key the servers it may use; a key has none until then. Clients connect
to `/mcp` on the data-plane address with their virtual key and see each tool as
`<server>__<tool>`.

```bash
curl -s "$GW_URL/mcp" -H "Authorization: Bearer $GW_KEY" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

- A server's credential is stored encrypted (needs `GW_MASTER_KEY`), is sent
  only to that server, and is removed from anything the server sends back.
- Private and link-local addresses need `GW_ALLOWED_PRIVATE_HOSTS`, as for
  providers. Redirects are not followed.
- Tool calls count against the key's request rate and parallel limits, not its
  budgets. Guardrails check arguments and results. Arguments and results are not
  stored.
- Only tools are proxied: no resources, prompts, or server requests for input.
  Per-tool rules are not included.

### Skills

The **Skills** page keeps skills in the open
[Agent Skills format](https://agentskills.io/specification): write a
`SKILL.md`, or import and export a zip of the skill folder.

- A member or admin writes skills. A new version is a draft only its author (and
  admins) see. Submitted and approved by an admin, it is shared. Editing makes a
  new draft; the approved version stays until the new one is approved.
- **Test** sends the instructions and one input to a model on a virtual key. An
  unapproved version runs only for its author on their own key. No tool is
  offered.
- Scripts and other files are kept and exported unchanged. Nothing is ever run.
- Limits: zip 2 MiB, 4 MiB unpacked, 1 MiB per file, 100 files. Links, paths
  leaving the folder and clashing names are refused.
- Skills are stored in the database as written, not encrypted. Do not put
  secrets in them.

### Async jobs

`POST /v1/jobs` with a virtual key takes
`{"endpoint": "/v1/chat/completions", "request": {...}, "webhook_url": "https://..."}`
and answers 202 with a job id. The endpoint may also be `/v1/messages`,
`/v1/responses` or `/v1/embeddings`; streaming is refused. Poll
`GET /v1/jobs/{id}` (the reply is in `response`), or cancel with
`POST /v1/jobs/{id}/cancel`. A job is visible to the key that made it only.

The budget is reserved when the job is submitted and charged when it runs.
Failed attempts that used nothing are retried twice. A job whose gateway died
while running it ends as `interrupted` and is not sent again. A key may have
100 unfinished jobs; a request may be 1 MiB.

Jobs need `GW_MASTER_KEY`. The request (after guardrails) is stored encrypted
until the job ends, the reply and webhook address encrypted until the job is
deleted: `GW_JOB_RETENTION_HOURS`, default 24, at most 168. `zero_retention`
keys cannot use jobs.

A webhook carries the job's id and status, never the reply. The submission's
reply holds `webhook_secret` once; check
`X-Gw-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, t + "." + body)>`.
Webhooks never go to private addresses, whatever `GW_ALLOWED_PRIVATE_HOSTS` says.

### Guardrails

A `guardrails` list in an organisation, team, service account or key policy
checks what goes to a provider and what comes back. The rules of all those
levels apply together. Set it with the admin API; there is no UI form yet.

```json
{"guardrails": [
  {"type": "pii", "entities": ["email", "credit_card"], "action": "redact"},
  {"type": "regex", "pattern": "acct-[0-9]+", "action": "block", "on": "output"},
  {"type": "blocked_words", "words": ["project tundra"], "action": "audit"},
  {"type": "max_tokens", "limit": 8000, "action": "block", "on": "input"}
]}
```

| Field | Values |
|---|---|
| `type` | `regex` (RE2 `pattern`), `pii` (`entities`: `email`, `credit_card`, `ssn`, `phone`, `ip_address`; default all), `blocked_words` (`words`: whole words, any case), `max_tokens` (`limit`, estimated tokens of text) |
| `action` | `block`, `redact` (not for `max_tokens`), `audit` |
| `on` | `input`, `output`, `both` (default) |
| `buffer` | `full`: release nothing of a stream until all of it has been checked |
| `on_error` | what happens to content a rule cannot read: `block` (default) or `allow` |

- A blocked request gets 400 `content_blocked`. A blocked reply comes back with
  no content and `finish_reason: content_filter` (`stop_reason: refusal` on
  `/v1/messages`). On a stream the reply ends there.
- Streams keep the last 256 characters back, so a match split across chunks is
  redacted. A longer match can leak its start. Tool call arguments are held
  until complete.
- Cached replies are checked again on every read.
- Images, audio and PDF files are not inspected. Token-array embeddings input
  cannot be read, so it is refused unless every rule says `on_error: allow`.
- Matched text is never logged. The log line and the `gw.guardrail` usage tag
  (`blocked`, `terminated`, `redacted`, `audit`, `skipped`) name the rule and
  count only. The request log keeps the redacted text, and no bodies at all
  after a block or an audit match.

### Security checks

Every five minutes the gateway looks at stored usage totals and settings,
without AI and without calling out: a key spending or calling far more than it
normally does, jumps in errors or refusals, first use of a model, unusual hours,
dormant keys waking up, and unsafe settings. Findings are listed on the Security
page and change nothing. Turn the checks off with `GW_SECURITY_CHECKS=off`
(flag `-security-checks`).

The same page can check the gateway's own components for reported
vulnerabilities. This is off until an admin allows it there, because it needs
the internet: once a day the gateway downloads the public
[OSV](https://osv.dev) lists for Go and npm (the npm one is about 230 MB) and
the project's GitHub advisories, and matches them locally. Nothing about the
installation is sent. A failed download keeps the last copy and the page shows
its age.

### Model watch

The Models page also lists set-up models that their provider removed, is
retiring or does not offer in their region, and models set up twice, and sends
each once through the budget alert channels. To do that the gateway reads each
provider's model list once a day with its stored credentials (Bedrock needs
`bedrock:ListFoundationModels`). Nothing is changed or disabled. A public
retirement feed, deprecations.info, adds shutdown dates only after an admin
allows it on that page. Turn the model watch off with `GW_MODEL_WATCH=off`
(flag `-model-watch`).

### Smart routing: request types

Models > Smart routing shows what kind of requests your keys send. It watches
only: no request is changed or delayed.

A switched-on key's chat completions, messages and responses requests are
labelled after the reply, by a decision model you choose, with two questions: how
hard is it, and what kind of task is it. The labels are paid by a key you choose,
under its limits and a daily cap in USD that holds over all replicas.

What is sent: the last user message, up to three earlier ones and the start of
the system prompt, 4,000 characters at most. Never files, tool results or
replies. Nothing is sent for a request whose text the built-in personal-data and
secrets rules match anywhere, for a zero-retention key, or when the key does not
allow the decision model. Those rules do not find names, addresses or other
free-form personal data, and the decision provider may keep what it is sent.

No request text is stored: a row holds the labels, the model that served it,
token counts and costs, and is removed after 90 days. Requests still waiting are
lost on shutdown. The estimated saving compares labelled requests only with the
cheaper models you name; it does not measure the quality of their answers.

### Smart routing: route by request type

A routing config with `"mode": "smart"` picks a model per conversation. It names
two to four targets, weakest first, a default, a decision model and a table
from the type of a request (kind and difficulty) to a target. Set it up under
Models > Smart routing, or write the JSON. It starts switched off (`share: 0`);
the share is the part of conversations that are routed by type. In JSON, give
every target `max_input_tokens` (and `tools` and `images`): a model the price
catalogue does not know is otherwise never picked.

Before the request goes on, the decision model reads the same text as above,
under the calling key's budget. The request waits for at most the config's time
limit (300 ms unless set) and then takes the default. The same happens when the
model fails or is unsure, and private text, zero-retention keys and keys that do
not allow the decision model are never sent. Later messages of a conversation
never move to a weaker model, and every target still has to pass the key's
allow and deny lists. Embeddings, audio, jobs and skills get the default.

Each choice is recorded without any text for 90 days, and the response carries
`x-gw-smart-route: <target>; <reason>`. A benchmark of a smart config sets it
beside the default model and beside random picks at the same cost.

### Audio and decisions

- `POST /v1/audio/speech` and `POST /v1/audio/transcriptions` take OpenAI's
  format. Providers: `openai`, `elevenlabs`, `deepgram`. Audio is streamed out
  as it arrives and is never stored; request logging does not apply to audio.
- Set a model price with `per_million_characters` (speech) or `per_minute`
  (transcription). Under a budget a model without one is refused.
- ElevenLabs takes a voice ID as `voice`; OpenAI voice names use the provider's
  default voice ID. A Deepgram voice is part of the model name, so `voice` is
  ignored and the reply carries `x-gw-warning: voice_ignored`.
- Transcription returns `json`, `text` or `verbose_json`. The upload is limited
  by `GW_MAX_BODY_BYTES` (20 MiB by default).
- Input guardrails cannot read audio, so a transcription is refused unless every
  input rule says `on_error: allow`.
- `POST /v1/decisions` takes OpenAI's format and serves `openai`, `gemini` and
  `typesafe`. Gemini takes text and inline images, TypeSafe text only; what a
  provider cannot take is refused. Price decision models by input token, with
  `output_per_mtok: 0` where output is free.
- None of these adapters has been run against the live service.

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

Logging in:

- After 30 failed logins in 15 minutes an address gets 429 (10 for one email).
  Behind a reverse proxy all users share the proxy's address unless it is in
  `GW_TRUSTED_PROXIES`.
- An email with more than 10 failures is answered slowly (up to 5 seconds) but
  never locked.
- The session cookie is marked `Secure` when `GW_PUBLIC_URL` is `https://` (or
  the gateway serves TLS itself). For this cookie `X-Forwarded-Proto` is not
  read, so set `GW_PUBLIC_URL` when a TLS proxy is in front.
- A browser gets the session only as a cookie. Other clients also get `token`
  in the login body.
- Change your own password under "Change password" in the UI, or with
  `POST /api/v1/auth/password`. It signs out your other sessions.
- A request with more than one `Authorization` header gets a 400 on both ports.

### Sign-in protections

- **Two-step login.** Each user turns it on from "Two-step login" in the UI,
  with any authenticator app (6 digits, 30 seconds), and gets ten recovery
  codes, shown once. It needs `GW_MASTER_KEY`. "Require two-step login" on the
  Security page makes every local user set it up at their next visit. SSO users
  use their provider's.
- **Lost phone.** Sign in with a recovery code, or another admin presses "Reset
  two-step" on the Users page.
- **Locked out entirely.** On the server, with the gateway's database settings
  in the environment:

  ```bash
  gateway -recover-admin you@example.com                            # binary
  docker compose exec gateway /gateway -recover-admin you@example.com  # compose
  ```

  It prints a new password, removes that user's two-step login, makes them an
  enabled admin and ends their sessions.
- **Forgot password.** Offered on the sign-in page when SMTP is set
  (`GW_ALERT_SMTP_ADDR`, `GW_ALERT_EMAIL_FROM` and `GW_ALERT_EMAIL_TO`, as for
  budget alerts) and
  `GW_ADMIN_URL` is the address of the admin UI. The link works once, for 30
  minutes, and does not skip two-step login.
- **Passwords** that are common or easy to guess are refused when set, from a
  list in the binary. Passwords already in use keep working.
- **Behind a reverse proxy** set `GW_TRUSTED_PROXIES` to its addresses (IPs or
  CIDRs), so that login limits, key address rules and the audit log see the
  caller. Forwarding headers from anyone else are ignored. The admin plane sends
  HSTS when `GW_ADMIN_URL` is `https://` or a trusted proxy says the request
  was.
- **Allowed addresses.** A key can be limited to IPs or CIDRs on its page.
- **Wrong keys** on the data plane are counted per address: past 20 a minute
  the answer is slowed and becomes 429. Valid keys are unaffected. The count is
  `zapway_auth_failures_total`; 100 an hour from one address is a security
  finding.
- **Security findings** of medium or high severity are sent once to the alert
  channels set on the server and to those added on the Alerts page for security
  findings.

### Auto-protect and the emergency stop

Both are on the Security page.

- **Auto-protect** is off by default. When on, a key is paused if, within one
  clock hour, it spends more than max(5 x its usual busy hour, $5) or makes
  more than max(5 x usual, 500) requests, **and** uses a model it had not used
  in 30 days or calls from a new network (IPv4 /24, IPv6 /64). A key younger
  than 7 days or with under 24 active hours is never paused. It is judged each
  minute and needs the security checks. "Record only" shows what would have
  been paused and changes nothing; networks are stored only while the mode is
  not off.
- A paused key gets 403 `key_paused`. The reason is shown on the Security page
  and the key's page, sent to the alert channels, and mailed to the key's owner
  when SMTP is set. An admin resumes it (it is then not judged for 24 hours) or
  exempts it.
- **Emergency stop** refuses every model call with 503 `traffic_stopped` on
  every replica, until an admin starts traffic again. The admin UI, and MCP
  tool calls, keep working. A replica takes a moment to see it.

### Self-test

The Security page has a **Self-test** for admins, and so does the command line:

```sh
gwctl selftest                                              # settings checks
gwctl selftest -key KEY_ID -model provider/name -yes        # plus prompt attacks
```

It checks that model, admin and metrics routes refuse callers without
credentials, and looks for admins without two-step login, keys without a budget
or rate limit, plain HTTP, provider keys older than 90 days and allowed private
hosts. It tests only the gateway it runs in, changes no setting and exits
non-zero on a failure. The sample prompt attacks call a model: the key you name
pays, and the estimate is shown first. For an attack test from outside, on a
throwaway copy, see `docs/guidelines/attack-testing.md`.

### Provider addresses

The gateway refuses to connect to cloud metadata, link-local, `0.0.0.0` and
other reserved addresses. Private, loopback and carrier-grade NAT (`100.64/10`)
addresses are refused too, unless you allow the host. The check is on the
resolved IP of every new connection, so a DNS name cannot get around it.

`GW_ALLOWED_PRIVATE_HOSTS` (flag `-allowed-private-hosts`) is a comma separated
list of host names as written in the base URL, IP addresses or CIDR ranges,
without ports or wildcards:

```bash
GW_ALLOWED_PRIVATE_HOSTS=localhost make run                      # Ollama on this machine
GW_ALLOWED_PRIVATE_HOSTS=ollama.lan,10.2.0.0/16 make run         # a LAN server and a subnet
```

Compose sets it to `ollama`. A private endpoint (Azure Private Link, a VPC
endpoint) needs its host listed. Metadata and link-local addresses cannot be
allowed. With `HTTP_PROXY` set, the gateway also resolves each target itself
before handing it to the proxy.

Upgrading: a provider already saved with a private or loopback address stops
connecting until its host is listed.

Managed identity (Azure), Application Default Credentials and impersonation
(Vertex), and IAM role and assume role (Bedrock) send the gateway's own cloud
identity, so there is no secret to enter again. In these modes the base URL must
be the vendor's HTTPS domain: `*.openai.azure.com`,
`*.cognitiveservices.azure.com`, `*.services.ai.azure.com` (and their `.us` and
`.cn` forms), `*.googleapis.com`, or `bedrock-runtime` and its VPC endpoints.
Any other host, such as an API Management or proxy address, must be listed by the
operator in `GW_ALLOWED_IDENTITY_HOSTS` (flag `-allowed-identity-hosts`, exact
host names, comma separated). It cannot be set through the admin API. A provider
already saved with another host stops serving until it is listed.

Changing a provider's host, auth mode, region or cloud requires entering all its
stored credentials again.

Quickstart (needs `GW_MASTER_KEY` set, to store the provider credential, and
`GW_ALLOWED_PRIVATE_HOSTS=localhost` for a local Ollama):

```bash
A=http://localhost:8081/api/v1
TOKEN=$(curl -s $A/auth/login -H 'content-type: application/json' \
  -d "{\"email\":\"$GW_ADMIN_EMAIL\",\"password\":\"$GW_ADMIN_PASSWORD\"}" | jq -r .token)
H="authorization: Bearer $TOKEN"
PID=$(curl -s $A/providers -H "$H" -H 'content-type: application/json' \
  -d '{"slug":"ollama","type":"openai-compatible","base_url":"http://localhost:11434/v1","settings":{"auth_mode":"none"}}' | jq -r .id)
curl -s $A/models -H "$H" -H 'content-type: application/json' \
  -d "{\"provider_id\":\"$PID\",\"name\":\"llama3.2\"}"
# Every limit is required. Prints the gw-... key once.
curl -s $A/keys -H "$H" -H 'content-type: application/json' -d '{"name":"dev","allowed_models":["*"],
  "rate_limits":{"rpm":0,"tpm":0},"expires_at":null,"unlimited_budget":true}'
```

A new key reaches the data plane after the next config snapshot publish
(typically milliseconds).

`make sqlc` regenerates the typed queries in `internal/store/sqlstore/sqlcgen`
(the output is committed); `make sqlc-check` fails if it is stale.

## Admin UI

The admin listener (`:8081`) serves a React app that is embedded in the binary.
Open <http://localhost:8081/> (from another host, see `-admin-addr` above) and log in with the local admin you bootstrapped with
`GW_ADMIN_EMAIL` and `GW_ADMIN_PASSWORD`. From there you can add providers,
credentials and models, and create, disable and delete virtual keys. Creating a
key asks for its models, rate limits, budget and expiry, each with a value or a
ticked "No limit". A new key is shown once, in a dialog.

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
