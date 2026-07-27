.PHONY: help up down logs build run test tidy fmt vet check clean

help: ## Show available targets
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2}'

up: ## Start Neo4j and Postgres
	docker compose up -d
	@echo "waiting for healthchecks..."
	@docker compose ps

down: ## Stop datastores (volumes preserved)
	docker compose down

logs: ## Tail datastore logs
	docker compose logs -f

build: ## Build the API server (cgo required for tree-sitter)
	CGO_ENABLED=1 go build -o bin/petfolio ./cmd/petfolio

run: ## Run the API server
	CGO_ENABLED=1 go run ./cmd/petfolio

test: ## Run all Go tests
	CGO_ENABLED=1 go test ./... -count=1

tidy: ## Sync go.mod/go.sum
	go mod tidy

fmt: ## Format Go sources
	go fmt ./...

vet: ## Static analysis
	CGO_ENABLED=1 go vet ./...

check: fmt vet test ## Format, vet and test

clean: ## Remove build artifacts
	rm -rf bin/
