SHELL        := /bin/bash
COMPOSE      := docker compose -f deploy/docker-compose.yml
GO_TEST_FLAGS := -race -shuffle=on -count=1

# Load .env (if present) into the environment of every recipe.
ifneq (,$(wildcard .env))
include .env
export
endif

.DEFAULT_GOAL := help

.PHONY: help
help: ## List targets
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z0-9_-]+:.*##/ {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.PHONY: up
up: ## Start Postgres, Redis and Mailpit (dev slice)
	$(COMPOSE) up -d --wait postgres redis mailpit

.PHONY: down
down: ## Stop the dev stack (keeps volumes)
	$(COMPOSE) down

.PHONY: logs
logs: ## Follow logs of the dev stack
	$(COMPOSE) logs -f

.PHONY: migrate
migrate: ## Apply migrations and bootstrap the admin key against $$DATABASE_URL
	go run ./cmd/migrate

.PHONY: key
key: ## Print a fresh API key (use it as ADMIN_BOOTSTRAP_KEY)
	@go run ./cmd/migrate keygen

.PHONY: tracking-key
tracking-key: ## Print a fresh tracking key entry (use it as TRACKING_KEYS)
	@printf '1:%s\n' "$$(head -c 32 /dev/urandom | base64 | tr -d '\n')"

.PHONY: run-api
run-api: ## Run the API with .env loaded
	go run ./cmd/api

.PHONY: run-worker
run-worker: ## Run the worker (pools, mover, sweeper) with .env loaded
	go run ./cmd/worker

.PHONY: run-sink
run-sink: ## Run the fake provider: HTTP on :8090 (SINK_URL's default), SMTP on :2525
	go run ./cmd/sink -addr :8090 -smtp-addr :2525

.PHONY: build
build: ## Compile every package
	go build ./...

.PHONY: test
test: ## All tests, including integration tests (needs Docker)
	go test $(GO_TEST_FLAGS) ./...

.PHONY: test-unit
test-unit: ## Unit tests only (integration tests skip under -short)
	go test -short $(GO_TEST_FLAGS) ./...

.PHONY: lint
lint: ## golangci-lint v2
	golangci-lint run ./...

.PHONY: tidy
tidy: ## go mod tidy, then fail if go.mod or go.sum changed
	go mod tidy
	git diff --exit-code go.mod go.sum

.PHONY: smoke
smoke: ## Done-when checks so far: compose + migrate + API + sink + worker + curl
	bash scripts/smoke.sh
