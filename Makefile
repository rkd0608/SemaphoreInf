SHELL := /bin/sh

BUFD ?= protocol
# golangci-lint v2 binary (installed via `make lint-install` or brew); override at invocation if needed
GOLANGCI ?= $(HOME)/go/bin/golangci-lint

.PHONY: all generate buf-install lint lint-install fmt test coverage test-pg vet dev down

all: lint test

## One-time: install buf for proto codegen (Wave 0 note: local machine lacks buf)
buf-install:
	@echo "Installing buf via Homebrew..."
	brew install buf

## One-time: golangci-lint v2 — the plan 08 §4 rulebook binary (pinned for CI/local parity)
lint-install:
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0

## Generate Go pb bindings from protocol/proto -> pkg/protocol/
generate:
	cd $(BUFD) && buf generate

vet:
	go vet ./...

lint: vet
	$(GOLANGCI) run
	$(GOLANGCI) fmt --diff
	ruff check .

fmt:
	go fmt ./...
	ruff format .

## Unit + race tests (Go) — python suites arrive with runner/adapters waves
test:
	go test -race ./...

## Coverage evidence trail (plan 08 §5 floors enforced once Wave-3 packages exist:
## ≥85% directory/placement/metering, ≥75% elsewhere; measured-only until then)
coverage:
	@go test -race -covermode=atomic -coverprofile=coverage.out \
		$(shell go list ./pkg/... | grep -v /pkg/protocol/)
	go tool cover -func=coverage.out | tail -8
	rm -f coverage.out
	ruff check .

## Directory Postgres integration (parity exerciser vs MemLedger): run `make dev` first
test-pg:
	SEMA_TEST_PG=postgres://semaphore:semaphore@localhost:5432/sessions?sslmode=disable \
		go test -race ./pkg/directory/ -run Pg -v

## Dev data plane: postgres16 + clickhouse (minio returns at Wave 2 with snapshot manifests)
dev:
	docker compose -f infra/docker-compose.dev.yml up -d

down:
	docker compose -f infra/docker-compose.dev.yml down -v
