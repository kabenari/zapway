# Changelog

Notable changes, newest first. Versions follow [Semantic Versioning](https://semver.org).
Until 1.0, a minor release may change behaviour.

## [Unreleased]

### Added

- Two-step login (authenticator app and one-time recovery codes), which an
  admin can require; `gateway -recover-admin <email>` for a locked-out admin;
  "forgot password" by e-mail when SMTP and `GW_ADMIN_URL` are set.
- Allowed source addresses per key, a limit on wrong keys on the data plane,
  `GW_TRUSTED_PROXIES`, and HSTS behind HTTPS.
- Security findings of medium or high severity are sent to the alert channels.
  A webhook that receives budget alerts now receives these too, with
  `"type": "security_finding"`.
- Common passwords are refused when a password is set.
- Security self-test on the Security page and as `gwctl selftest`.
- Auto-protect, off by default, which pauses a key whose use looks stolen, and
  an emergency stop for all model traffic.
- MCP gateway: register remote MCP servers, give keys access to them, and reach
  their tools at `/mcp` with a virtual key; try them with a model on the MCP
  servers page.
- Skills library: write, version, approve, import and export skills in the Agent
  Skills format. Members can now open the Skills page. Nothing in a skill is run.
- Async jobs: `POST /v1/jobs`, polled or announced by a signed webhook, kept
  encrypted for 24 hours.
- Users and teams on the admin API, with three fixed roles (admin, member,
  viewer) enforced on every route. Login stays a local email and password.
- Postgres as an optional config store (`GW_DATABASE_URL`), with config
  changes reaching every gateway on the same database. Sessions, rate limits and
  budget spend are still per process.
- Request logging: `tracing` and `zero_retention` in org, team and key
  policies, a Postgres request log with daily partitions and a retention period
  (`GW_LOG_DATABASE_URL`, `GW_LOG_RETENTION_DAYS`), and a Logs page. A gateway
  with `GW_DATABASE_URL` creates the log table on upgrade; nothing is stored
  until a policy turns tracing on.
- Prometheus `/metrics` on the admin listener, and OTLP/HTTP trace export with
  OpenTelemetry GenAI attributes.

## [0.1.0]

First release.

### Added

- OpenAI-compatible `/v1/chat/completions` (with streaming), `/v1/embeddings`
  and `/v1/models`, addressed by `provider/model` slugs and aliases.
- Providers: OpenAI, OpenAI-compatible servers, Azure OpenAI, Azure AI Foundry,
  AWS Bedrock, Google Vertex AI, Anthropic and Google Gemini.
- Virtual keys with allow and deny lists, required metadata, budgets and
  request and token rate limits.
- Routing configs: fallback, load balancing, conditions, retries and timeouts;
  credential pools with per-key cooldown.
- Usage rollups with cost, an analytics API, and CSV export.
- Admin API (OpenAPI 3.1) and an embedded admin UI with provider, model, key and
  config pages, analytics and a playground.
- Multi-arch container image, binaries for Linux and macOS, and third-party
  licence notices.

### Known limits

- No provider adapter has been verified against a live service.
- The built-in price catalogue is empty; set prices per model or in an override
  file.
- One organisation, local admin login only, and SQLite only.
- Admin sessions are held in memory, so a restart logs everyone out.
