# Makefile for the VPN service.
# Loads .env if present so DATABASE_URL etc. are available to migration targets.

-include .env
export

BIN_DIR        := ./bin
MIGRATIONS_DIR := ./migrations
COMPOSE_FILE   := deploy/docker-compose.yml
COMPOSE        := docker compose -f $(COMPOSE_FILE)

.PHONY: help dev stop migrate-up migrate-down migrate-create test lint build tidy

help: ## Show available targets
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z_-]+:.*##/ {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

dev: ## Bring the local docker-compose stack up in the background
	$(COMPOSE) up -d

stop: ## Tear the local docker-compose stack down
	$(COMPOSE) down

migrate-up: ## Apply all pending migrations
	@test -n "$(DATABASE_URL)" || (echo "DATABASE_URL is not set"; exit 1)
	migrate -path $(MIGRATIONS_DIR) -database "$(DATABASE_URL)" up

migrate-down: ## Roll back the most recent migration
	@test -n "$(DATABASE_URL)" || (echo "DATABASE_URL is not set"; exit 1)
	migrate -path $(MIGRATIONS_DIR) -database "$(DATABASE_URL)" down 1

migrate-create: ## Create a new migration pair: make migrate-create name=add_foo
	@test -n "$(name)" || (echo "Usage: make migrate-create name=<migration_name>"; exit 1)
	migrate create -ext sql -dir $(MIGRATIONS_DIR) -seq $(name)

test: ## Run the full test suite
	go test ./...

lint: ## Run golangci-lint
	golangci-lint run

build: ## Build all service binaries into ./bin
	@mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/bot    ./cmd/bot
	go build -o $(BIN_DIR)/worker ./cmd/worker
	go build -o $(BIN_DIR)/admin  ./cmd/admin

tidy: ## Tidy go.mod / go.sum
	go mod tidy
