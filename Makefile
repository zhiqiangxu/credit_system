SHELL := /bin/bash
DB_URL ?= postgres://credit:credit@localhost:5432/credit?sslmode=disable

.PHONY: up down logs migrate migrate-down run build test test-unit test-integration tidy fmt vet smoke

up:
	docker compose up -d postgres

down:
	docker compose down

logs:
	docker compose logs -f

migrate:
	@if ! command -v migrate >/dev/null; then \
	  echo "Installing golang-migrate..."; \
	  go install -tags 'postgres' github.com/golang-migrate/migrate/v4/cmd/migrate@latest; \
	fi
	migrate -database "$(DB_URL)" -path migrations up

migrate-down:
	migrate -database "$(DB_URL)" -path migrations down 1

run:
	DATABASE_URL=$(DB_URL) ENV=dev GATEWAY_WEBHOOK_SECRET=dev-webhook-secret-change-me PORT=8080 go run ./cmd/server

build:
	CGO_ENABLED=0 go build -o bin/server ./cmd/server

test:
	go test -race -timeout 120s ./...

test-unit:
	go test -race -timeout 30s ./tests/unit/...

test-integration:
	go test -race -timeout 120s ./tests/integration/...

tidy:
	go mod tidy

fmt:
	gofmt -w -s .

vet:
	go vet ./...

# End-to-end smoke test via curl. Requires `make up && make migrate && make run` running in another shell.
smoke:
	./scripts/smoke.sh
