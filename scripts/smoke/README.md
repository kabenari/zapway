# Smoke tests

Two scripts, both driven by `scripts/smoke/.env` (copy from `.env.example`; gitignored).

| Script | What it checks | Needs the gateway? |
|---|---|---|
| `providers.sh` | Calls each provider **directly** (chat + stream) to prove your credentials and model names work | No; use it today |
| `smoke.sh` | End-to-end through a running gateway: health, auth, `/v1/models`, chat, streaming + usage, Messages, Responses, embeddings, `x-gw-*` headers | Yes |

```bash
cp scripts/smoke/.env.example scripts/smoke/.env   # fill in keys
make smoke-providers                               # or: scripts/smoke/providers.sh openai ollama
make smoke                                         # gateway must be running
```

A provider or check group runs only when its env vars are set; everything else
prints `SKIP`. Exit code is non-zero if any check fails, so both scripts work in CI.

Secrets are passed to `curl` through a temp header file, never on the command
line, and responses are not logged unless `SMOKE_VERBOSE=1`.

## Ollama and the Go live test

`providers.sh ollama` checks Ollama with `curl`. The same `OLLAMA_URL` and
`OLLAMA_MODEL` also feed the Go live test of the `openai-compatible` adapter,
which is opt-in with `ZW_LIVE_OLLAMA=1` and skips otherwise:

```bash
scripts/smoke/providers.sh ollama   # direct curl check
make live-ollama                    # adapter check (ZW_LIVE_OLLAMA=1 is set by the target)
```

## Azure OpenAI and Azure AI Foundry (WI-18)

Three direct sections plus two Go live tests, all opt-in:

```bash
scripts/smoke/providers.sh azure        # Azure OpenAI, api-key header
scripts/smoke/providers.sh azure-entra  # Azure OpenAI, Entra bearer from `az account get-access-token`
scripts/smoke/providers.sh foundry      # Foundry, AZURE_FOUNDRY_* variables
make live-azure-openai                  # adapter check; sets ZW_LIVE_AZURE_OPENAI=1
make live-azure-foundry                 # adapter check; sets ZW_LIVE_AZURE_FOUNDRY=1
```

The Go live tests run `chat`, `stream`, `tools`, `bad_key` and `cancel`. They add
`entra_client_secret` when `AZURE_TENANT_ID`, `AZURE_CLIENT_ID` and
`AZURE_CLIENT_SECRET` are set, and `entra_managed_identity` with `ZW_LIVE_AZURE_MI=1`
(on an Azure host only). A `SKIP` is not verification.

## Chat and stream groups (WI-8)

`POST /v1/chat/completions` is live, so `smoke.sh` has these checks:

| Group | Checks |
|---|---|
| `auth` | no key → 401 with `x-gw-trace-id`; bad key → 401; virtual key rejected on the admin plane |
| `chat` | unknown model → 404 `model_not_found`; per model: 200 with content, `usage.total_tokens > 0`, `x-gw-trace-id` present, `x-gw-provider` equals the slug prefix of the model |
| `stream` | per model: SSE events, a usage chunk, and a terminating `data: [DONE]` |

The admin API (WI-10) now creates keys; see the Admin group below. `scripts/seed`
still works offline and writes a dev
org, an `openai-compatible` provider, one model and a virtual key straight
into the SQLite file. Run it with the gateway stopped, then start the gateway
(change notification is in-process, so a running gateway will not see the rows):

```bash
go run ./scripts/seed -db data/zapway.db -base-url http://localhost:11434/v1 -model llama3.2
# prints:  key: gw-...   model: ollama/llama3.2
GW_ALLOWED_PRIVATE_HOSTS=localhost make run &   # without it, loopback providers are refused
GW_KEY=<printed key> SMOKE_MODELS=ollama/llama3.2 SMOKE_ONLY=ops,auth,chat,stream make smoke
```

`-base-url` must include the `/v1` suffix: the adapter appends `/chat/completions`.
`-api-key-env VAR` adds an encrypted credential read from that variable and needs `GW_MASTER_KEY`.

## Request types (WI-87)

The admin group reads the request type setup and summary and checks that a bad
setup is refused; it makes no paid call. The live check of a real decision model
is `make live-request-types` with `DECISION_TYPE`, `DECISION_MODEL` and
`DECISION_API_KEY` set.

## Admin group (WI-10)

Drives the admin API end to end against a running gateway. It needs
`GW_ADMIN_EMAIL` and `GW_ADMIN_PASSWORD` in the smoke environment (the same
values the gateway bootstrapped with) and `GW_MASTER_KEY` on the gateway; it
prints `SKIP` when the admin variables are unset.

Checks: log in and read `/auth/me`; create a provider, a credential (the secret
must not be echoed), a model and a key (`GET` must not return the plaintext);
the data plane accepts the key (any non-401 passes, 200 when `OLLAMA_URL` and
`OLLAMA_MODEL` point at a live server, 502 otherwise); delete the key and the
data plane rejects it. The data-plane calls retry for up to 5 seconds because
the snapshot rebuild is asynchronous. Everything created is deleted at the end,
and the password is never put on a command line.

```bash
GW_URL=http://127.0.0.1:18080 GW_ADMIN_URL=http://127.0.0.1:18081 SMOKE_ONLY=ops,auth,admin make smoke
```

The group also covers the playground (WI-25): `/playground/info`, a run without a
key or config is refused, and a run as a new key streams and ends with a
`gw.trace` frame. The stream check prints `SKIP` without a live upstream.

It also checks login hardening (WI-43): two `Authorization` headers are refused
on both ports, a browser login returns no token, and a password change ends the
user's other sessions. The cookie check assumes `GW_PUBLIC_URL` is not an
`https://` URL while the smoke run uses plain HTTP.

It also checks key limits (WI-41): a key cannot be created without them or have
them removed, a model outside the key's list is refused, so is an unpriced model
under a budget, and at rpm 1 the second call is a 429.

It also checks roles (WI-27): it creates a throwaway viewer, confirms it can
read but not create a key even with forged identity headers, and deletes it.

It also checks datasets (WI-76): a bad CSV is refused with the row, and a
dataset is created, given a second version and deleted. Benchmarks (WI-77) are
estimated and started with a cap below the first call, so the run ends `partial`
with nothing sent upstream.

## UI group (WI-11)

Checks the admin UI that is embedded in the binary. It needs only `curl` and
`grep` (plus `jq` for the login body) and runs against `GW_ADMIN_URL`.

Checks: `GET /` is `text/html` with `<div id="root">` (a 503 fails with "UI not
built into this binary: run make build-ui"); the first `/assets/*.js` the page
references is JavaScript and `immutable`; the deep link `/providers` returns the
page; a missing asset is 404 and not HTML; the data plane's `/` is not HTML;
`/api/v1/keys` without a session is still a 401 JSON. With `GW_ADMIN_EMAIL` and
`GW_ADMIN_PASSWORD` set it also runs the cookie session the page uses: log in
into a temporary cookie jar, `GET /auth/me` is 200, logout is 204 and `me` is
401 again. Without them that check prints `SKIP`. The password is never on a
command line, and the temp files are removed when the check ends.

```bash
GW_URL=http://127.0.0.1:18080 GW_ADMIN_URL=http://127.0.0.1:18081 SMOKE_ONLY=ops,auth,ui make smoke
```

## Usage group (WI-9)

Every request emits a usage event; a batch writer folds events into per-minute
rows in `usage_rollups` every 1 s (or 500 events). The `usage` group checks that
rows appear. It is opt-in: it runs only when `SMOKE_DB` points at the gateway's
SQLite file and `sqlite3` is installed, and prints `SKIP` otherwise. It waits 2 s
after the other checks, one flush interval, so keep `usage` last in `SMOKE_ONLY`
and run it after `chat`/`stream`.

| Group | Checks |
|---|---|
| `usage` | `select sum(requests) from usage_rollups where granularity='minute' and tag=''` is greater than 0 |

```bash
GW_KEY=<key> SMOKE_MODELS=ollama/llama3.2 SMOKE_DB=data/zapway.db SMOKE_ONLY=ops,auth,chat,stream,usage make smoke
sqlite3 data/zapway.db "select bucket_start,key_id,provider,model,status,requests,input_tokens,output_tokens from usage_rollups where tag=''"
```

Totals must filter `tag=''`: tag-slice rows overlap the total row.

### Cost checks (WI-13, opt-in)

Set `SMOKE_PRICED=1` when the smoke models have a price (the shipped catalogue,
`pricing.override.yaml` beside the database, or a per-model `pricing_override`).
The `chat` group then expects an `x-gw-cost` header on the non-stream response
(streams never carry it), and the `usage` group, with `SMOKE_DB`, expects
`select sum(cost_nanousd) from usage_rollups where granularity='minute' and tag=''`
to be greater than 0. An unpriced model has no header and cost 0, so leave
`SMOKE_PRICED` unset for those. Not part of CI.

```bash
printf 'version: 1\ncurrency: USD\nupdated: 2026-12-01\nmodels:\n  - provider: openai-compatible\n    id: llama3.2\n    input_per_mtok: 0.10\n    output_per_mtok: 0.20\n' > data/pricing.override.yaml
make run &
GW_KEY=<key> SMOKE_PRICED=1 SMOKE_MODELS=ollama/llama3.2 SMOKE_DB=data/zapway.db SMOKE_ONLY=ops,auth,chat,stream,usage make smoke
```

## Compose stack (WI-12)

`deploy/verify.sh` (`make compose-verify`) runs this suite against the Docker
Compose stack: it checks both services are healthy, mints a key with
`deploy/bootstrap.sh --new-key`, runs `SMOKE_ONLY=ops,auth,ui,chat,stream` for
`ollama/<model>`, restarts the gateway to prove the key survives on the `/data`
volume, and scans the gateway log for the password, master key and key plaintext.

## Models and embeddings (WI-22)

The `models` group asserts that `/v1/models` is an OpenAI list (`object=list`,
every entry `object=model`) and that every slug in `SMOKE_MODELS` is listed. Set
`SMOKE_DENIED_MODEL` to a slug the operator has already denied for `GW_KEY` and
the group also asserts it is absent. There is no admin endpoint to create a
policy yet, so the allow/deny rules themselves are proved by the request-level
tests. The `embeddings` group runs for each slug in `SMOKE_EMBED_MODELS`: a
string input (non-empty `data`, numeric `usage.prompt_tokens`) and an array
input (two vectors). Both groups SKIP without `GW_KEY`; `embeddings` does nothing
without `SMOKE_EMBED_MODELS`.

```bash
GW_KEY=<key> SMOKE_MODELS=ollama/llama3.2 SMOKE_EMBED_MODELS=ollama/nomic-embed-text SMOKE_ONLY=models,embeddings make smoke
```

## Growing the suite

Each work item that adds a reachable surface adds its checks to `smoke.sh` (see
AGENTS.md, Definition of done). Groups map to milestones:

| Group | Arrives with |
|---|---|
| `ops`, `auth`, `chat`, `stream` | M0 (WI-8, WI-10) |
| `admin` | M0 (WI-10) |
| `models`, `embeddings` | M1 (WI-22) |
| `messages`, `responses` | M2 (WI-32, WI-33) |
| `/metrics` | M2 (WI-30) |
