# Engineering guidelines

## Go

- Go 1.26.12+, one module: `github.com/zapway/zapway` (rename when the org is final).
- `gofmt` + `goimports`; `golangci-lint` config in `.golangci.yml` is the bar.
- Package names are short nouns (`router`, `policy`), never `util` or `common`.
- `internal/` for everything except the provider contract in `pkg/provider`.
- Accept interfaces, return structs. Define an interface where it is *used*,
  except the shared contracts (`store.Store`, `provider.Provider`).
- `context.Context` is the first parameter of anything that does I/O or can block.
- No global mutable state. Wire dependencies in `cmd/gateway/main.go`.
- No `init()` side effects except provider registration.
- Generics only when they remove real duplication.

## Errors

- Wrap with `fmt.Errorf("op: %w", err)`; check with `errors.Is` / `errors.As`.
- Provider errors are normalised to `gwerr.Error` with a kind:
  `retryable | auth | quota | bad_request | upstream`. The router decides on kind,
  never on string matching.
- Client-facing errors use the caller's API surface format (OpenAI or Anthropic error JSON).
- Never `panic` on request paths. Recover in the top-level handler and return 500.

## Logging and telemetry

- `log/slog`, JSON in production, text in dev. Keys are `snake_case`.
- Every request log line carries `trace_id`.
- Never log: request/response bodies, `Authorization` / `x-api-key` headers,
  provider credentials, `GW_MASTER_KEY`. Use `redact.Header()` helpers.
- Metrics: Prometheus, low-cardinality labels only (no `user_id`, no `key_id`).

## Hot path (data plane)

- No database calls, no synchronous network calls except the provider call and
  explicitly configured guardrail hooks (which run with a deadline).
- Allocation-conscious in streaming code: reuse buffers, don't re-marshal SSE
  chunks on the native path.
- Every outbound call has a timeout from config; default 30s request, 10s connect.
- One tuned `http.Transport` per provider (HTTP/2, connection pool sized from config).

## Concurrency

- Bounded channels everywhere; document what happens when full
  (usage pipeline: drop bodies first, never counters).
- Every goroutine has an owner that can stop it via context.
- `go test -race` must pass.

## Security

- Constant-time comparison for key hashes.
- Admin and data planes on separate listeners; admin endpoints require a session
  or admin token, never a virtual key.
- Validate and size-limit all input (default body limit 20 MiB, configurable).
- SSRF: provider base URLs are admin-set only; `/passthrough` never accepts a
  caller-supplied host.

## Approved dependencies

stdlib `net/http`, `log/slog` · `github.com/jackc/pgx/v5` · `modernc.org/sqlite` ·
`github.com/pressly/goose/v3` · `sqlc` (codegen) · `github.com/coreos/go-oidc/v3` ·
`golang.org/x/time/rate` · `github.com/aws/aws-sdk-go-v2` · `github.com/Azure/azure-sdk-for-go/sdk/azidentity` ·
`golang.org/x/oauth2/google` · OpenTelemetry Go SDK · `github.com/prometheus/client_golang` ·
`github.com/redis/go-redis/v9` (cluster mode only) · `gopkg.in/yaml.v3`.

Anything else: justify in the plan (what it replaces, licence, maintenance status).
Licences must be Apache-2.0, MIT, BSD or MPL-2.0 compatible.

## Frontend (`ui/`)

TypeScript strict, React + Vite, TanStack Router + Query, shadcn/ui + Tailwind,
ECharts, Monaco. The API client is generated from the admin OpenAPI spec; never
hand-write fetch calls to admin endpoints. Provider setup forms render from
provider manifests.
