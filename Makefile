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

## Per-package coverage gate: run with SEMA_TEST_PG set and make setup-wave2 first.
## ≥85% directory/placement/metering, ≥75% other first-party packages.
coverage:
	@SEMA_TEST_PYTHON=$(CURDIR)/runner/.venv/bin/python go test -race -covermode=atomic -coverprofile=coverage.out \
		$(shell go list ./pkg/... | grep -v /pkg/protocol/)
	python3 tools/check_go_coverage.py coverage.out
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

## Install the local Wave-2 Python runtime and generated protocol package.
setup-wave2:
	uv sync --project runner --locked

## Unit, real localhost WebSocket, Python-process integration, and local conformance gates.
test-wave2:
	runner/.venv/bin/python -m pytest -c adapters/pyproject.toml adapters/tests bench/tests
	SEMA_TEST_PYTHON=$(CURDIR)/runner/.venv/bin/python go test -race ./...
	runner/.venv/bin/python -m semaphore_adapters.conformance

## Regenerate both language bindings from the same protobuf contract.
generate-python:
	protoc -I protocol/proto --python_out=protocol/python \
		protocol/proto/semaphore/session/v0/events.proto \
		protocol/proto/semaphore/session/v0/session.proto \
		protocol/proto/semaphore/metering/v0/tick.proto

## Explicitly fake local endpoint (set SEMA_DEV_RESUME_TOKEN first).
dev-session:
	go run ./cmd/sema-gateway --dev

.PHONY: test-placement
## Pure conservative admission/placement tests; no database, GPU or credentials needed.
test-placement:
	go test -race ./pkg/admission ./pkg/placement


.PHONY: test-gpu-probes
## Local qualification-probe checks. Requires uv sync --project infra/validation --locked.
## This target never starts a cloud job or uses GPU credentials.
test-gpu-probes:
	infra/validation/.venv/bin/python -m pytest infra/validation/tests -q

.PHONY: test-agent-harness
## Local handover/ownership tests; no chat creation, credentials or cloud jobs.
test-agent-harness:
	infra/validation/.venv/bin/python -m pytest tools/tests/test_agent_harness.py -q

.PHONY: test-engine-patch
## CPU isolation of the actual patched source methods; not full engine/CUDA qualification.
test-engine-patch:
	@test -n "$(SEMA_ENGINE_SOURCE)" || (echo "Set SEMA_ENGINE_SOURCE to the pinned patched engine checkout"; exit 1)
	SEMA_ENGINE_SOURCE="$(SEMA_ENGINE_SOURCE)" runner/.venv/bin/python -m pytest infra/engine/tests -q

.PHONY: test-engine-state check-engine-inventory
## Full local engine-extension CPU checks need a supported Python with real torch/numpy.
test-engine-state:
	@test -n "$(SEMA_ENGINE_SOURCE)" || (echo "Set SEMA_ENGINE_SOURCE to the pinned patched checkout"; exit 1)
	@test -n "$(SEMA_VLLM_SOURCE)" || (echo "Set SEMA_VLLM_SOURCE to the pinned reviewed dependency checkout"; exit 1)
	@test -n "$(SEMA_ENGINE_PYTHON)" || (echo "Set SEMA_ENGINE_PYTHON to the pinned CPU test environment"; exit 1)
	@test -n "$(SEMA_PROCESSOR_SOURCE)" || (echo "Set SEMA_PROCESSOR_SOURCE to the pinned processing_minicpmo.py"; exit 1)
	"$(SEMA_ENGINE_PYTHON)" -c 'import sys, torch, numpy, msgspec, pytest, zmq; assert (3, 11) <= sys.version_info[:2] < (3, 14); assert torch.__version__.split("+")[0] == "2.13.0"; assert numpy.__version__ == "2.3.5"; assert msgspec.__version__ == "0.20.0"; assert pytest.__version__ == "9.2.0"; assert zmq.__version__ == "27.2.0"; assert zmq.zmq_version() == "4.3.5"'
	python3 tools/prepare_engine_checkout.py --source "$(SEMA_ENGINE_SOURCE)" --vllm-source "$(SEMA_VLLM_SOURCE)"
	python3 tools/check_engine_inventory.py --source "$(SEMA_ENGINE_SOURCE)"
	python3 tools/check_engine_inventory.py --source "$(SEMA_VLLM_SOURCE)" --ledger engine/vllm-state-owners.json
	SEMA_ENGINE_SOURCE="$(SEMA_ENGINE_SOURCE)" SEMA_VLLM_SOURCE="$(SEMA_VLLM_SOURCE)" SEMA_PROCESSOR_SOURCE="$(SEMA_PROCESSOR_SOURCE)" "$(SEMA_ENGINE_PYTHON)" -m pytest infra/engine/tests -q

check-engine-inventory:
	@test -n "$(SEMA_ENGINE_SOURCE)" || (echo "Set SEMA_ENGINE_SOURCE to the pinned patched checkout"; exit 1)
	python3 tools/check_engine_inventory.py --source "$(SEMA_ENGINE_SOURCE)"

.PHONY: test-activation
## Real Postgres transaction tests; explicit DSN required so these cannot silently skip.
test-activation:
	@test -n "$(SEMA_TEST_PG)" || (echo "Set SEMA_TEST_PG to a disposable local Postgres database"; exit 1)
	go test -race ./pkg/directory -run PgActivation -count=1 -v

.PHONY: rpc-tools generate-agent-rpc
## Pinned official generators; install once before make generate.
rpc-tools:
	go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1

## Run from protocol so buf's repo-root-relative output paths remain correct.
generate-agent-rpc:
	cd protocol && PATH="$(HOME)/go/bin:$$PATH" buf generate

## Semafore Runtime SDK (Plan 30): fmt, clippy, tests, schema drift and conformance
.PHONY: sdk-test sdk-py-test sdk-schemas sdk-loom sdk-deny sdk-models sdk-pg-test sdk-gateway-webrtc-test sdk-node-test
sdk-test: sdk-py-test sdk-ts-test sdk-node-test sdk-loom sdk-models
	cd sdk && cargo fmt --all --check && cargo clippy --workspace --all-targets --all-features -- -D warnings && cargo test --workspace --all-features

## Test assets, cached in sdk/target/models: the pinned Silero VAD model (MIT, verified by
## SHA-256) and, on macOS, a short synthesized utterance for the Silero speech tests.
SILERO_URL := https://raw.githubusercontent.com/snakers4/silero-vad/v6.3/src/silero_vad/data/silero_vad_16k_op15.onnx
SILERO_SHA256 := 59892301a48e373121ff29ef512598b4e5ff7ebba1a461e05d490fb3c21b354b
SDK_MODELS := sdk/target/models
sdk-models:
	mkdir -p $(SDK_MODELS)
	@if ! echo "$(SILERO_SHA256)  $(SDK_MODELS)/silero_vad_16k_op15.onnx" | shasum -a 256 -c --status 2>/dev/null; then \
		curl -sSfL -o $(SDK_MODELS)/silero.tmp "$(SILERO_URL)" && \
		echo "$(SILERO_SHA256)  $(SDK_MODELS)/silero.tmp" | shasum -a 256 -c --status && \
		mv $(SDK_MODELS)/silero.tmp $(SDK_MODELS)/silero_vad_16k_op15.onnx || { rm -f $(SDK_MODELS)/silero.tmp; echo "Silero model download or checksum failed"; exit 1; }; \
	fi
	@if command -v say >/dev/null && [ ! -f $(SDK_MODELS)/speech.wav ]; then \
		say -o $(SDK_MODELS)/speech.wav --file-format=WAVE --data-format=LEI16@16000 \
			"Hello, can you hear me? I would like to book a table for two tonight."; \
	fi

## Loom model checks of the edge protocol (separate target dir: the cfg rebuilds every crate)
sdk-loom:
	cd sdk && RUSTFLAGS="--cfg semafore_loom" CARGO_TARGET_DIR=target/loom cargo test -p semafore-core --test loom_edge --release

## semafore-actions against PostgreSQL 17 with verified TLS, in a throwaway local container
## (see sdk/scripts/pg_test.sh; CI runs the same script)
sdk-pg-test:
	sdk/scripts/pg_test.sh

## Licenses, advisories, bans and sources (needs `cargo install cargo-deny --locked`)
sdk-deny:
	cd sdk && cargo deny check

## Build the Python bindings into sdk/python/.venv and run pytest
sdk-py-test:
	cd sdk/python && test -x .venv/bin/python || python3 -m venv .venv
	cd sdk/python && if command -v uv >/dev/null; then uv pip install -q --python .venv/bin/python maturin pytest anthropic httpx sqlalchemy; else .venv/bin/python -m pip install -q maturin pytest anthropic httpx sqlalchemy; fi
	cd sdk/python && env -u CONDA_PREFIX VIRTUAL_ENV=$$PWD/.venv .venv/bin/maturin develop -q && .venv/bin/python -m pytest -q

## @semafore/client (browser client): typecheck and tests, including against the runtime
## through the Python fixture agent (needs sdk-py-test first)
sdk-ts-test: sdk-py-test
	cd sdk/typescript/client && npm ci --ignore-scripts --no-audit --no-fund && npm run typecheck && npm test

## @semafore/runtime (TypeScript agents on the kernel): build the napi binding, typecheck,
## then the conformance transcripts and live sessions through @semafore/client
sdk-node-test:
	cd sdk/typescript/runtime && npm ci --ignore-scripts --no-audit --no-fund && npm run build:native && npm run typecheck && npm test

## The real gateway in front of a real SDK runtime over WebRTC (admission, signaling proxy,
## ICE, protocol on the data channel). Needs sdk-py-test first; localhost only.
sdk-gateway-webrtc-test:
	SEMAFORE_SDK_PYTHON=$(CURDIR)/sdk/python/.venv/bin/python go test -race -count=1 -run TestSDKRuntimeBehindGatewayWebRTC ./pkg/gateway/

## Regenerate protocol/runtime/v1 after changing semafore-protocol types
sdk-schemas:
	cd sdk && SEMAFORE_BLESS=1 cargo test -p semafore-protocol --test wire committed_schemas_match_types
