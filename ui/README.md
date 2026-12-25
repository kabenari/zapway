# zapway admin UI

React + Vite + TypeScript (strict), TanStack Router and Query, Tailwind v4 and
shadcn-style components. It is built into `../internal/admin/dist` and embedded
in the gateway binary with `go:embed`. Node is needed to build it, never to run
the gateway.

## Commands (run from the repo root)

| Task | Command |
|---|---|
| Install dependencies | `make ui-deps` |
| Production build into `internal/admin/dist` | `make ui` |
| Typecheck, lint, unit tests | `make ui-test` |
| Everything the CI `ui` job runs | `make ui-check` |
| Dev server on `:5173` (proxies `/api` to `127.0.0.1:8081`) | `make ui-dev` |
| Regenerate the API client after changing `openapi.yaml` | `make ui-api` |
| UI plus gateway in one binary | `make build-ui` |

Node 22 or newer (`.nvmrc`). The Makefile runs `npm ci --ignore-scripts`
(`NPM_CI_FLAGS`); CI adds `--engine-strict`. If a package ever needs an install
script, record why instead of dropping the flag. `ui/.npmrc` is not used: the
flags live in the Makefile and CI. Dependencies are pinned exactly in
`package.json` and `package-lock.json`.

## Rules

- **Never hand-write a request.** Every call goes through `src/api/client.ts`,
  typed from `src/api/schema.d.ts`. That file is generated from
  `internal/admin/openapi.yaml` by `make ui-api`; do not edit it. A Go test
  (`TestUIAPIClientIsCurrent`) compares `src/api/openapi.sha256` with the spec, so
  a spec change that skipped regeneration fails `make check`.
- **The browser persists nothing** (spec D6): no `localStorage`, `sessionStorage`,
  `document.cookie` or `console.*`, and no `dangerouslySetInnerHTML`. Secrets live
  only in component state and the request. `src/rules.test.ts` enforces this.
- The session is the `HttpOnly` cookie. The login response's `token` is dropped.
- In dev the Vite proxy keeps the browser's `Host` header (`changeOrigin: false`),
  because the API checks `Origin` against `Host` for cookie-authenticated writes.

## Layout

```
src/api/        generated schema, client, TanStack Query hooks
src/components/ AppShell, SecretOnce, ConfirmDialog, ErrorNotice, ui/ (shadcn-style)
src/pages/      Login, Providers, ProviderDetail, Keys, RoleNotice
src/test/       fake admin API (typed from the schema), render helper
```

`go.mod` here is a nested module that keeps the Go tool out of `node_modules`.
