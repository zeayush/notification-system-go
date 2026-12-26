SHELL        := /bin/bash
COMPOSE      := docker compose -f deploy/docker-compose.yml
BENCH        := $(COMPOSE) -f deploy/compose.bench.yml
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

# testcontainers looks for Docker at /var/run/docker.sock, not at the active
# docker context (Colima, Docker Desktop, ...), so pass that on. The override is
# the socket's path inside the VM, which its clean-up container mounts.
.PHONY: test
test: ## All tests, including integration tests (needs Docker)
	DOCKER_HOST="$${DOCKER_HOST:-$$(docker context inspect --format '{{.Endpoints.docker.Host}}')}" \
	TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE="$${TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE:-/var/run/docker.sock}" \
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

.PHONY: test-client
test-client: ## The SDK module on its own (pkg/client)
	cd pkg/client && go test -race -shuffle=on -count=1 ./...

.PHONY: e2e
e2e: ## End-to-end tests: the bench stack, driven through pkg/client (test/e2e)
	$(BENCH) up -d --build
	$(wait_ready)
	go test -tags e2e -count=1 -v ./test/e2e/...

.PHONY: smoke
smoke: ## Done-when checks so far: compose + migrate + API + sink + worker + curl
	bash scripts/smoke.sh

# --- the whole system in compose (Day 10) -------------------------------------

define wait_ready
	@for _ in $$(seq 120); do curl -fsS http://127.0.0.1:8080/readyz >/dev/null 2>&1 && exit 0; sleep 1; done; \
	  echo "API not ready on :8080 after 120s (docker compose logs api-1)"; exit 1
endef

.PHONY: up-all
up-all: ## Everything in compose: 2 APIs behind lb on :8080, 2 workers, sink, prometheus (:9091)
	$(COMPOSE) up -d --build
	$(wait_ready)

.PHONY: bench
bench: ## up-all with every provider pointed at the sink (deploy/compose.bench.yml)
	$(BENCH) up -d --build
	$(wait_ready)

.PHONY: down-all
down-all: ## Stop everything, volumes included (a clean slate for the next run)
	$(COMPOSE) --profile grafana down -v

.PHONY: seed
seed: ## Load users: SEED_FLAGS="--users 1000000 --truncate" (default 1M, seed 42)
	go run ./cmd/seed $(SEED_FLAGS)

.PHONY: loadgen
loadgen: ## Open-loop transactional load against lb: LOADGEN_FLAGS="-rate 500 -duration 2m"
	go run ./cmd/loadgen rps -key "$$ADMIN_BOOTSTRAP_KEY" $(LOADGEN_FLAGS)

.PHONY: probe
probe: ## OTP latency probe until Ctrl-C: PROBE_FLAGS="-label idle"
	go run ./cmd/loadgen otp-probe -key "$$ADMIN_BOOTSTRAP_KEY" $(PROBE_FLAGS)

.PHONY: invariants
invariants: ## Broadcast invariants: make invariants BID=<broadcast id>
	@test -n "$(BID)" || { echo "usage: make invariants BID=<broadcast id>"; exit 2; }
	$(COMPOSE) exec -T postgres psql -X -U notify -d notify -v bid=$(BID) < scripts/invariants.sql

.PHONY: crosscheck
crosscheck: ## Postgres vs the sink's ledger: make crosscheck BID=<id>
	@test -n "$(BID)" || { echo "usage: make crosscheck BID=<notification id>"; exit 2; }
	bash scripts/crosscheck.sh $(BID)

# --- demos (Day 11): each narrates, waits, and exits 0 only if it passed -------

.PHONY: demo
demo: ## Phone + SMS + email from one send (real providers, see the runbook)
	bash scripts/demo.sh

.PHONY: demo-failover
demo-failover: ## MSG91 fails → Twilio takes over → breaker closes again
	bash scripts/demo-failover.sh

.PHONY: demo-broadcast
demo-broadcast: ## 1M broadcast with the OTP probe running alongside
	bash scripts/demo-broadcast.sh

.PHONY: demo-redis-loss
demo-redis-loss: ## Redis wiped mid-broadcast: 0 missing, duplicates counted
	bash scripts/demo-redis-loss.sh

.PHONY: demo-unsubscribe
demo-unsubscribe: ## Unsubscribe mid-broadcast: the rest of that user's deliveries are skipped
	bash scripts/demo-unsubscribe.sh
