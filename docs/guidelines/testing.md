# Testing guidelines

## Layers

| Layer | Where | Runs in | Network |
|---|---|---|---|
| Unit | `*_test.go` next to code | `make test` (CI) | None |
| Store | `internal/store/storetest` shared suite, run against SQLite and Postgres | `make test` (SQLite), `make test-pg` (Postgres via Docker) | Local DB only |
| Provider conformance | `providers/<id>/testdata/*.json` replayed by `pkg/provider/conformance` | `make test` | None (recorded fixtures) |
| Live adapter check | `providers/<id>/live_test.go`, opt-in by env var (`make live-ollama`) | By hand or a nightly job | A real server you run; skips otherwise |
| Integration | `//go:build integration`, real binary + fake upstreams | `make test-integration` | Loopback only |
| Smoke | `scripts/smoke/smoke.sh` against a running gateway | `make smoke` | Real providers, opt-in by env |

CI runs unit, store (both backends), conformance and integration. Smoke runs
only by hand or in a nightly job with real credentials.

## Rules

- Table-driven tests; name cases by behaviour (`"fallback skips open circuit"`).
- No sleeps for synchronisation. Use channels, `testing/synctest`, or fake clocks.
- Fake upstreams with `httptest.Server`; never call a real provider in `make test`.
- Every bug fix starts with a failing test.
- Assert on behaviour and public API, not on private fields.
- Golden files under `testdata/`, regenerated with `go test ./... -update`.
- `go test -race -count=1` must pass.
- Hot-path invariant tests: a store wrapper that fails the test on any call
  while a request is in flight.

## Provider fixtures

- Recorded with `go run ./scripts/record -provider <id>` against a real
  account (the credential comes only from `ZW_RECORD_SECRET`), then
  **scrubbed**: no keys, account ids, request ids that identify a tenant, or
  customer content. Use synthetic prompts. The recorder keeps only
  `Content-Type` and `Retry-After`, replaces the credential, and warns about
  identifying keys; a human reviews every recorded fixture.
- Each provider covers: chat, stream, tools, error (401, 429, 5xx) and usage.
- Every `testdata/` folder has a `PROVENANCE.md` that marks each fixture
  **recorded** or **hand-written** (see
  [providers.md](providers.md#recorded-versus-hand-written)).
- Fixture schema and `-update`: see [providers.md](providers.md#fixtures).

## Coverage

No hard percentage gate. New packages aim for meaningful coverage of branches
on the request path; the reviewer checks for untested error paths.
