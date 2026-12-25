# AGENTS.md

Instructions for any coding agent (and human) working in this repo. Read this
file fully before touching code. `CLAUDE.md` imports it.

## What this is

**zapway** is a self-hosted, OpenAI-compatible AI gateway shipped as one Go
binary with an embedded admin UI. SQLite by default; Postgres, Redis, OTEL
and ClickHouse are opt-in.

## Sources of truth (in priority order)

The spec, work items and per-item plans are maintainer-only: they are gitignored
and absent from a public clone, so `scripts/agent/` and the work-item workflow
below need them. Without them, work from the issue and `docs/guidelines/`.

1. `docs/spec/SPEC.md` — the product and technical spec. The **Gap decisions**
   section (D1–D7) overrides anything earlier in the spec that contradicts it.
   The live copy is a Claude Doc; `SPEC.md` is its exported snapshot.
2. `docs/work-items.json` — the 40 work items, their order, dependencies,
   "done when" criteria and status.
3. `docs/plans/WI-NNN.md` — the approved plan for one work item.
4. `docs/guidelines/` — how we write Go, tests and provider plugins.

Never edit `SPEC.md` to make your code fit. If the spec is wrong or
ambiguous, write it under **Spec deviations** in the plan and stop for review.

## Repo map

```
cmd/gateway/          main: flags, wiring, both listeners
internal/
  dataplane/          ingress handlers per API surface, middleware chain
  canonical/          internal request/response types, translators, content view
  router/             config resolution, strategies, circuit breaker, retries
  policy/             auth, key cache, budgets, rate limiters
  credpool/           per-provider credential pool: weighted round-robin, per-key cooldown
  secrets/            AES-GCM credential encryption, virtual-key generation and hashing
  guardrails/         hook pipeline + built-ins
  cache/              exact (memory/redis), semantic interface
  telemetry/          usage events, batch writer, rollups, OTEL exporter
  store/              interface + sqlite/ + postgres/ + migrations/
  snapshot/           immutable in-memory config snapshot built from the store; the only config source on the hot path
  admin/              admin REST API, OpenAPI spec, apply/GitOps
  health/             liveness/readiness probes shared by both planes
  auth/               sessions, OIDC
  pricing/            model catalogue, override merge, cost per event (nano-USD)
pkg/gwerr/            normalised provider error (Kind, Error); stdlib only
pkg/provider/         public plugin contract (importable by out-of-tree plugins)
  conformance/        fixture-replay harness every adapter must pass
  providertest/       in-tree fake provider that proves the harness
providers/<id>/       one folder per provider: manifest.yaml, adapter.go, testdata/
providers/internal/sse/  shared SSE frame reader for provider adapters (stdlib only)
providers/internal/azure/  shared Azure wrapper over openaicompat: URL shape, API-key and Entra ID auth
configs/              pricing.yaml (model catalogue + default prices) and the Go package that embeds it
ee/                   enterprise code (source-available license, not Apache)
ui/                   React app, built into internal/admin/dist via go:embed
deploy/               Dockerfile, docker-compose, helm/
scripts/agent/        plan/execute agent runner
scripts/smoke/        end-to-end smoke tests against a running gateway
scripts/release/      tag check, release archives and THIRD_PARTY_NOTICES generator
docs/                 spec, plans, guidelines
```

## Commands

| Task | Command |
|---|---|
| Build | `make build` |
| Unit tests | `make test` |
| Lint | `make lint` |
| Everything CI runs | `make check` |
| Provider conformance only | `make conformance` |
| Run locally | `make run` |
| Smoke test a running gateway | `make smoke` (see `scripts/smoke/README.md`) |
| Build the admin UI into `internal/admin/dist` (needs Node 22+) | `make ui` |
| Everything the UI CI job runs | `make ui-check` |
| Build the UI, then the gateway with it embedded | `make build-ui` |
| Build the gateway image (needs Docker) | `make docker-build` |
| Start the gateway + Ollama stack (needs `deploy/.env` from `deploy/init-env.sh`) | `make compose-up` |
| Prove the M0 exit against the running stack | `make compose-verify` |
| Regenerate `THIRD_PARTY_NOTICES` after a dependency change (needs `make ui-deps`) | `make notices` |
| Build release archives locally (after `make ui`) | `make release-snapshot VERSION=v0.1.0-dev` |
| Plan one work item | `scripts/agent/run-item.sh <id> --plan-only` |
| Plan + execute one work item | `scripts/agent/run-item.sh <id>` |

Some targets appear as their work item lands (for example `make run` after
WI-1). If a command does not exist yet, say so; don't invent one.

## Work-item workflow

1. Pick the lowest-numbered `todo` item whose `needs` are all `done`.
2. **Plan** — write `docs/plans/WI-NNN.md` from `docs/plans/TEMPLATE.md`.
   No code changes in this phase.
3. **Execute** — implement exactly the plan. If reality forces a change,
   update the plan's **Deviations** section as you go.
4. **Verify** — `make check` must pass, plus the item's "done when" criterion.
5. **Record** — fill the plan's **Execution log** and **Result**; set the item's
   `status` in `docs/work-items.json` (`done` or `blocked`).

One work item per change. Do not start the next item in the same run.

## Hard rules

These come from the spec. Breaking one is a bug even if tests pass.

- **The hot path never touches the database.** Request handling reads only the
  in-memory config snapshot. Every write (usage, logs, traces, audit) leaves the
  request through the async pipeline.
- **No request/response bodies are persisted** unless tracing is enabled for
  that scope and `zero_retention` is false (D6 cache: memory/Redis only, TTL-capped).
- **Secrets are never logged and never returned by the API** after creation.
  Provider credentials are AES-GCM encrypted with `GW_MASTER_KEY`; virtual keys
  are stored as SHA-256 hashes.
- **Fallback and retry only before the first byte** reaches the client.
- **Slugs split on the first `/` only** (`huggingface/meta-llama/Llama-3.1-8B`).
- **No per-request config override** (`x-gw-config` does not exist).
- **Stdlib first.** New dependencies need a one-line justification in the plan.
  The approved stack is listed in `docs/guidelines/engineering.md`.
- **Enterprise code lives only in `ee/`.** OSS packages must not import `ee/`.
- **Providers are plugins.** A provider change touches only `providers/<id>/`
  unless the plan says why the contract must change.

## Definition of done (every work item)

- [ ] `make check` passes (build, `go vet`, lint, unit tests with `-race`).
- [ ] The work item's "done when" criterion is shown to hold (test or command
      output quoted in the Execution log).
- [ ] New exported identifiers have doc comments.
- [ ] New behaviour has tests; provider adapters pass the conformance suite.
- [ ] Smoke checks for the touched surface are added to `scripts/smoke/` once
      that surface is reachable.
- [ ] Plan's Execution log and Result filled; `docs/work-items.json` updated.
- [ ] No secrets, real API keys or customer data in code, fixtures or logs.

## Git

- Branch per item: `wi/NNN-short-slug`.
- Conventional commits: `feat(router): weighted load balancing (WI-16)`.
- Agents do not push, tag or merge. A human reviews every item.
