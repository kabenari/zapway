VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT)

# sqlc is a codegen tool, not a module dependency. SQLC_VERSION is the pinned
# version; the generated code records it, so a different version shows as drift.
# CI installs the binary with sqlc-dev/setup-sqlc at the same version and sets
# SQLC=sqlc. Locally the default builds the pinned version on demand.
SQLC_VERSION := 1.31.1
SQLC ?= go run github.com/sqlc-dev/sqlc/cmd/sqlc@v$(SQLC_VERSION)

GOVULNCHECK_VERSION := 1.11.0

.DEFAULT_GOAL := help
.PHONY: help build vet test test-pg lint fmt sqlc sqlc-check vulncheck ui-vulncheck migrate-check conformance live-judge live-guardrails live-ollama live-anthropic live-gemini live-azure-openai live-azure-foundry live-bedrock live-vertex live-request-types check run smoke smoke-providers agent-status agent-plan agent-run \
	ui-deps ui ui-api ui-api-check ui-test ui-check ui-dev build-ui \
	docker-build compose-check compose-up compose-down compose-verify \
	notices notices-check release-snapshot

help: ## List targets
	@grep -hE '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "} {printf "  %-16s %s\n", $$1, $$2}'

build: ## Build bin/gateway and bin/gwctl
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/gateway ./cmd/gateway
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/gwctl ./cmd/gwctl

vet: ## go vet
	go vet ./...

test: ## Unit tests with the race detector
	go test -race -count=1 ./...

lint: ## golangci-lint
	golangci-lint run

fmt: ## Format code with golangci-lint
	golangci-lint fmt

sqlc: ## Regenerate internal/store/sqlstore/sqlcgen from migrations and queries
	$(SQLC) generate

sqlc-check: ## Fail if the committed sqlc output is stale
	$(SQLC) diff

# Neither vulnerability check is part of `check`: both need the network.
vulncheck: ## Fail on a known vulnerability reachable from the Go code
	go run golang.org/x/vuln/cmd/govulncheck@v$(GOVULNCHECK_VERSION) ./...

ui-vulncheck: ## Fail on a known vulnerability in the UI's npm packages
	cd ui && npm audit --audit-level=low

# Without a server of your own this starts a throwaway Postgres in Docker.
test-pg: ## Run the store and admin tests against Postgres (ZW_TEST_POSTGRES_DSN, or Docker)
	bash scripts/test-pg.sh

migrate-check: ## Apply all migrations to a fresh database, then Down and Up
	go test -race -count=1 -run 'TestMigrations' ./internal/store/sqlite/...

conformance: ## Replay recorded fixtures against every provider (the fake and providers/*)
	go test -race -count=1 -run Conformance ./pkg/provider/... ./providers/...

live-judge: ## Ask a real model about the AI judge's hostile set: GW_URL=... GW_KEY=... JUDGE_MODEL=provider/model make live-judge
	ZW_LIVE_JUDGE=1 go test -count=1 -run LiveJudge -v ./internal/guardcheck/

live-guardrails: ## Call the real guardrail services; each is skipped without its ZW_LIVE_<SERVICE>_<FIELD> variables
	ZW_LIVE_GUARDRAILS=1 go test -count=1 -run LiveGuardrails -v ./internal/guardcheck/services/all/

live-ollama: ## Run the openai-compatible adapter against a real Ollama: make live-ollama OLLAMA_URL=http://localhost:11434 OLLAMA_MODEL=llama3.2
	ZW_LIVE_OLLAMA=1 OLLAMA_URL='$(or $(OLLAMA_URL),http://localhost:11434)' OLLAMA_MODEL='$(or $(OLLAMA_MODEL),llama3.2)' \
		go test -race -count=1 -run LiveOllama -v ./providers/openaicompat/

live-anthropic: ## Run the anthropic adapter against the real API: ANTHROPIC_API_KEY=... make live-anthropic ANTHROPIC_MODEL=claude-haiku-5-5
	ZW_LIVE_ANTHROPIC=1 ANTHROPIC_MODEL='$(or $(ANTHROPIC_MODEL),claude-haiku-5-5)' \
		go test -race -count=1 -run LiveAnthropic -v ./providers/anthropic/

live-gemini: ## Run the gemini adapter against the real API: GEMINI_API_KEY=... make live-gemini GEMINI_MODEL=gemini-2.5-flash
	ZW_LIVE_GEMINI=1 GEMINI_MODEL='$(or $(GEMINI_MODEL),gemini-2.5-flash)' \
		go test -race -count=1 -run LiveGemini -v ./providers/gemini/

live-azure-openai: ## Run the azure-openai adapter against a real resource: AZURE_OPENAI_ENDPOINT=... AZURE_OPENAI_API_KEY=... AZURE_OPENAI_DEPLOYMENT=... make live-azure-openai
	ZW_LIVE_AZURE_OPENAI=1 go test -race -count=1 -run LiveAzureOpenAI -v ./providers/azureopenai/

live-azure-foundry: ## Run the azure-foundry adapter against a real endpoint: AZURE_FOUNDRY_ENDPOINT=... AZURE_FOUNDRY_API_KEY=... AZURE_FOUNDRY_MODEL=... make live-azure-foundry
	ZW_LIVE_AZURE_FOUNDRY=1 go test -race -count=1 -run LiveAzureFoundry -v ./providers/azurefoundry/

live-bedrock: ## Run the bedrock adapter against a real account (default credential chain): AWS_REGION=us-east-1 BEDROCK_MODEL=<model id> make live-bedrock
	ZW_LIVE_BEDROCK=1 go test -race -count=1 -run LiveBedrock -v ./providers/bedrock/

live-vertex: ## Run the vertex adapter against a real project (ADC by default): VERTEX_PROJECT=... VERTEX_REGION=us-central1 VERTEX_MODEL=gemini-2.5-flash make live-vertex
	ZW_LIVE_VERTEX=1 go test -race -count=1 -run LiveVertex -v ./providers/vertex/

live-request-types: ## Label the built-in rows with a real decision model (paid): DECISION_TYPE=openai DECISION_MODEL=<model> DECISION_API_KEY=... make live-request-types
	ZW_LIVE_REQUEST_TYPES=1 go test -count=1 -run LiveRequestTypes -v ./internal/reqtypes/

check: build vet lint sqlc-check test ## Everything CI runs

# The UI needs Node only to build. `make build` and `make check` stay Go-only and
# embed whatever is in internal/admin/dist (the real UI after `make ui`, else a
# 503 notice). npm never runs install scripts. CI also sets --engine-strict (Node
# 22, from ui/.nvmrc); locally the flag is off so an odd Node release that a dev
# dependency does not list (vitest skips Node 25) still builds. See ui/README.md.
NPM_CI_FLAGS ?= --ignore-scripts

ui-deps: ## Install the UI's npm dependencies (npm ci)
	cd ui && npm ci $(NPM_CI_FLAGS)

ui: ui-deps ## Build the UI into internal/admin/dist (keeps .gitkeep)
	find internal/admin/dist -mindepth 1 ! -name .gitkeep -delete
	cd ui && npm run build

ui-api: ## Regenerate ui/src/api/schema.d.ts from internal/admin/openapi.yaml
	cd ui && npm run api

ui-api-check: ## Fail if the generated UI API client is stale
	cd ui && npm run api:check

ui-test: ## UI typecheck, lint and unit tests
	cd ui && npm run typecheck && npm run lint && npm test

ui-check: ui-deps ui-api-check ui-test ui ## Everything the UI CI job runs

ui-dev: ## Vite dev server on :5173, proxying /api to 127.0.0.1:8081
	cd ui && npm run dev

build-ui: ui build ## Build the UI, then the gateway with it embedded

run: build ## Build and run locally: make run ARGS="-data-addr :9000"
	./bin/gateway -log-format text $(ARGS)

smoke: ## End-to-end checks against a running gateway
	@bash scripts/smoke/smoke.sh

smoke-providers: ## Call providers directly to verify credentials
	@bash scripts/smoke/providers.sh

notices: ## Regenerate THIRD_PARTY_NOTICES (needs ui/node_modules: make ui-deps)
	go run ./scripts/release/notices

notices-check: ## Fail if THIRD_PARTY_NOTICES is stale
	go run ./scripts/release/notices -check

release-snapshot: ## Build the release archives into dist/ (run `make ui` first): make release-snapshot VERSION=v0.1.0-dev
	VERSION='$(VERSION)' COMMIT='$(COMMIT)' bash scripts/release/build.sh

# The compose stack (WI-12). The compose file lives in deploy/, so every command
# names it. `make check` stays Docker-free: `go test ./deploy/...` runs inside
# `make test`, and compose-check adds the `docker compose config` validation.
COMPOSE := docker compose -f deploy/docker-compose.yml

docker-build: ## Build the gateway image (zapway/gateway:dev); needs Docker, not Node or Go
	docker build -f deploy/Dockerfile --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t zapway/gateway:dev .

compose-check: ## Validate the compose file and the deploy invariants; no Docker daemon needed
	GW_MASTER_KEY=x GW_ADMIN_EMAIL=x GW_ADMIN_PASSWORD=x $(COMPOSE) config -q
	go test -race -count=1 ./deploy/... ./cmd/gateway/...

compose-up: ## Build and start the gateway and Ollama, and wait until both are healthy (the first start pulls the model)
	ZW_VERSION=$(VERSION) ZW_COMMIT=$(COMMIT) $(COMPOSE) up -d --build --wait --wait-timeout 1200

compose-down: ## Stop the stack and keep its volumes (down -v is the reset)
	$(COMPOSE) down

compose-verify: ## Prove the M0 exit against the running stack
	bash deploy/verify.sh

agent-status: ## Show work-item status
	@bash scripts/agent/status.sh $(M)

agent-plan: ## Plan one work item: make agent-plan WI=1
	@bash scripts/agent/run-item.sh $(WI) --plan-only

agent-run: ## Plan + execute one work item: make agent-run WI=1
	@bash scripts/agent/run-item.sh $(WI)
