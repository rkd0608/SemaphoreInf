SHELL := /bin/sh

BUFD ?= protocol

.PHONY: all generate buf-install lint fmt test vet dev down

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

## Unit + property tests (Go) — python suites arrive with runner/adapters waves
test:
	go test ./...
	ruff check .

## Dev data plane: postgres16 + clickhouse + minio
dev:
	docker compose -f infra/docker-compose.dev.yml up -d

down:
	docker compose -f infra/docker-compose.dev.yml down -v
