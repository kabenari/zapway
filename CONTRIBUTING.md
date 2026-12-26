# Contributing to zapway

Thanks for helping. This file covers how to propose, build and submit changes.

## Before you start

- Read [AGENTS.md](AGENTS.md): it holds the repo map, commands and hard rules
  (they apply to humans too).
- Open an issue, or pick an open one, before you start.
- Larger changes need a plan first: copy [`docs/plans/TEMPLATE.md`](docs/plans/TEMPLATE.md)
  to `docs/plans/<topic>.md` and paste it into a draft PR (`docs/` is gitignored
  apart from the guidelines and the plan template).

## Development setup

Requirements: Go 1.26.12+, `golangci-lint`, Node 22+ for the admin UI, and Docker
for the compose stack. After a dependency change, run `make notices`.

```bash
make check     # build, vet, lint, tests: what CI runs
make test      # unit tests only
```

## Adding a provider

Follow [docs/guidelines/providers.md](docs/guidelines/providers.md). A provider
PR touches only `providers/<id>/`, `providers/all/all.go`, `configs/pricing.yaml`
and the smoke script.

## Pull requests

- One logical change per PR; link the issue (maintainers: the work item, `WI-16`).
- Conventional commit titles: `feat(router): ...`, `fix(policy): ...`,
  `docs: ...`, `test: ...`, `chore: ...`.
- `make check` must pass. Add tests for new behaviour and a failing test for bug fixes.
- Update docs when behaviour changes, and the plan's Execution log if there is a plan.
- Sign off your commits (`git commit -s`) to certify the
  [Developer Certificate of Origin](https://developercertificate.org/).

## Enterprise code

Code in `ee/` is under a separate source-available license. Contributions there
are welcome but require agreeing to that license. OSS packages must never import `ee/`.

## Using AI coding agents

Allowed and encouraged. You are responsible for every line you submit: read it,
run it, and make sure it follows [AGENTS.md](AGENTS.md). Agent runs use
`scripts/agent/run-item.sh`; see [docs/plans/README.md](docs/plans/README.md).

## Code of conduct

Participation is governed by our [Code of Conduct](CODE_OF_CONDUCT.md).
