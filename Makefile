SHELL := /bin/sh

BUFD ?= protocol

.PHONY: all generate buf-install lint fmt test test-pg vet dev down

all: lint test

## One-time: install buf for proto codegen (Wave 0 note: local machine lacks buf)
buf-install:
	@echo "Installing buf via Homebrew..."
	brew install buf

## Generate Go pb bindings from protocol/proto -> pkg/protocol/
generate:
	cd $(BUFD) && buf generate

vet:
	go vet ./...

lint: vet
	ruff check .

fmt:
	go fmt ./...
	ruff format .

## Unit + race tests (Go) — python suites arrive with runner/adapters waves
test:
	go test -race ./...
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
