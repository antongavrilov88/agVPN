# Makefile for the VPN service.
# Loads .env if present so DATABASE_URL etc. are available to migration targets.

-include .env
export

BIN_DIR        := ./bin
MIGRATIONS_DIR := ./migrations
COMPOSE_FILE   := deploy/docker-compose.yml
COMPOSE        := docker compose -f $(COMPOSE_FILE)
TF_DIR         := deploy/terraform/environments/prod

.PHONY: help dev stop migrate-up migrate-down migrate-create test lint build tidy \
        tf-init tf-plan tf-apply tf-replace-node node-logs verify-transport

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

# --- Terraform / deploy targets (Step 8B) ---
#
# All tf-* recipes read AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY from
# the ambient shell env (used by the s3 backend to talk to DO Spaces).
# Export them ONCE in your shell — do NOT pass them as make vars; that
# would put credentials into `ps` for any local user.
#
# `tf-destroy` is deliberately absent. To destroy prod, run
#   cd $(TF_DIR) && terraform destroy -var-file=terraform.tfvars
# directly. Typo-protection through inconvenience.

tf-init: ## Initialize Terraform (DO Spaces backend)
	cd $(TF_DIR) && terraform init

tf-plan: ## Show the planned changes for prod
	cd $(TF_DIR) && terraform plan -var-file=terraform.tfvars

tf-apply: ## Apply the prod plan
	cd $(TF_DIR) && terraform apply -var-file=terraform.tfvars

tf-replace-node: ## Force Droplet replacement (after provision_node.sh or template change)
	cd $(TF_DIR) && terraform apply -replace='module.vpn_node.digitalocean_droplet.node' -var-file=terraform.tfvars

node-logs: ## Tail cloud-init log on the node. Usage: make node-logs NODE_IP=...
	@test -n "$(NODE_IP)" || (echo "Usage: make node-logs NODE_IP=<droplet-ip>"; exit 1)
	ssh root@$(NODE_IP) "tail -f /var/log/vpn-provision.log"

# Automated TRANSPORT_VERIFY.md steps 1-3. Steps 4-8 require node SSH.
# Step 3 accepts ONLY 200 or 400 (X-Ray responding). 404 is a Caddy
# routing failure per docs/TRANSPORT_VERIFY.md §3, NOT a pass.
verify-transport: ## Check fake site / robots / XHTTP path. Usage: make verify-transport NODE_DOMAIN=... SECRET_PATH=...
	@test -n "$(NODE_DOMAIN)" || (echo "Usage: make verify-transport NODE_DOMAIN=<fqdn> SECRET_PATH=<slug>"; exit 1)
	@test -n "$(SECRET_PATH)" || (echo "Usage: make verify-transport NODE_DOMAIN=<fqdn> SECRET_PATH=<slug>"; exit 1)
	@echo "=== Step 1: HTTPS fake site ===" && \
	  STATUS=$$(curl -sk -o /dev/null -w "%{http_code}" https://$(NODE_DOMAIN)/) && \
	  { [ "$$STATUS" = "200" ] && echo "PASS ($$STATUS)"; } || { echo "FAIL ($$STATUS)"; exit 1; }
	@echo "=== Step 2: robots.txt ===" && \
	  STATUS=$$(curl -sk -o /dev/null -w "%{http_code}" https://$(NODE_DOMAIN)/robots.txt) && \
	  { [ "$$STATUS" = "200" ] && echo "PASS ($$STATUS)"; } || { echo "FAIL ($$STATUS)"; exit 1; }
	@echo "=== Step 3: XHTTP inbound through Caddy ===" && \
	  STATUS=$$(curl -sk -o /dev/null -w "%{http_code}" https://$(NODE_DOMAIN)/$(SECRET_PATH)/) && \
	  { { [ "$$STATUS" = "200" ] || [ "$$STATUS" = "400" ]; } && echo "PASS ($$STATUS)"; } || { echo "FAIL ($$STATUS) — expected 200 or 400, anything else (notably 404) means Caddy routing did not match"; exit 1; }
	@echo "Steps 4-8 require SSH to node — see docs/TRANSPORT_VERIFY.md"
