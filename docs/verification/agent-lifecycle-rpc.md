# Authenticated CP-agent lifecycle RPC - local proof

Verified 2026-11-04. Generated protobuf/gRPC, mutual TLS, actual separate Go binaries, Postgres 17 and
Python FakeEngine. No GPU/cloud allocation, external source upload or production deployment.
[ADR-021](../adr/0021-authenticated-agent-lifecycle-rpc.md).

This records the lifecycle milestone. Its media limitation is superseded by
[bounded media RPC proof](agent-media-rpc.md); the same process smoke now exercises streaming/resume.

## Boundary delivered

The control plane retains session transactions and lifecycle decisions. Its runtime adapter calls a
separate agent for ready, adopt, publish-lease, resident rebind and stop. The agent owns Python child
processes and calls the CP's separate lease authority before every act. It has no database credentials
and never treats a supplied execution reference as an ownership grant.

Mutual TLS verifies both certificate chains and exact configured SPIFFE-style URI identities. CP and
agent roles are distinct. The CP confirmation service scopes every lookup to the agent identity bound
to that endpoint. Confirmation checks session, epoch, runner, model and lifecycle status; expired work
may be stopped but not started, adopted or rebound. TLS is mandatory in these RPC modes.

Unary handlers, client calls and handshakes have bounded timeouts. Messages are capped at 64 KiB and
streams at 16 per connection. Errors expose stable status codes, not database/process/certificate details.
Retry does not infer success: failed/ambiguous ready leaves intent pending, and unconfirmed stop retains
capacity. Reusing a live exact-generation registry is safe; losing the process registry is still an explicit
reconciliation problem, not permission to blindly start another runner.

**Lifecycle only:** --dev-agent does not expose remote media or a WebSocket runner mesh. The existing
--dev-python mode continues to support local authenticated streaming/resume. Remote lifecycle ACTIVE
means the separate Python FakeEngine acknowledged readiness, not that production model inference or
remote media delivery is qualified.

## Validation

- Real mTLS gRPC tests exercise both directions: CP -> agent operation -> independent CP confirmation.
- Wrong-role CA-signed peers, missing certificates, untrusted CAs and wrong server identities are rejected.
- Forged epoch/model, invalid operations and mismatched/absent confirmations cannot reach execution.
- Authority timeout/disconnect cannot confirm readiness; agent disconnect cannot confirm a stop.
  Oversized requests hit the configured message cap. Internal error details remain absent from replies.
- Postgres + actual Python integration creates, adopts, renews and rebinds through RPC. Disconnecting
  the agent leaves DRAINING and capacity reserved; a new RPC endpoint over the same live registry can
  confirm stop, reap the child and release capacity. This does not simulate agent-process state recovery.
- A separate-process smoke builds and runs sema-cp and sema-agent with ephemeral CA/role certificates,
  creates/retries a session, observes Python readiness, closes it and verifies clean binary shutdown with
  no unreleased session. Certificates/keys live only in the test's automatically removed temporary directories.
- Full local Go race suite passes. RPC package coverage 95.4%, directory 85.9%, agent 85.8%, gateway 78.8%,
  sessions 84.0%, runnerlink 88.5%, admission 100%, placement 97.6%; required floors pass.
- Go lint/format, protobuf lint and repository Ruff checks pass. The separate-binary test is wired into
  the main CI race job using its PostgreSQL service; no remote CI result is claimed.

All local child processes, binaries and disposable database were stopped after validation. No runtime
credentials, test private keys or extra JSONL progress records were saved to the repository.

## Reproduce without provisioning certificates manually

The process smoke creates its own ephemeral identities. Use a fresh disposable database: directory
fixtures truncate test tables. Install the local Python runner first (`make setup-wave2`). Then:

```sh
go build -o /tmp/sema-cp ./cmd/sema-cp
go build -o /tmp/sema-agent ./cmd/sema-agent
# Set SEMA_TEST_PG to your disposable local database DSN.
SEMA_TEST_PYTHON="$PWD/runner/.venv/bin/python" \
SEMA_TEST_BIN_CP=/tmp/sema-cp SEMA_TEST_BIN_AGENT=/tmp/sema-agent \
go test -race ./pkg/directory -run TestSeparateProcessAgentRPC -count=1 -v
```

`make rpc-tools` installs pinned protobuf/gRPC generators. `make generate-agent-rpc` regenerates Go and
Python contract types from protocol/buf.gen.yaml (no Python gRPC runtime is required by this Go-agent slice).
The local generation check used buf 1.75.0, protoc-gen-go 1.36.12 and protoc-gen-go-grpc 1.5.1.

## Run a longer-lived local pair

Provide a local test CA and two identities. Each leaf needs server/client auth usage, the endpoint IP/DNS
SAN and its exact configured role URI. Keep private keys outside the repo. Shared environment names:

- SEMA_RPC_CA: local test CA file.
- SEMA_CP_URI and SEMA_AGENT_URI: distinct exact peer certificate URIs.
- SEMA_RPC_CERT and SEMA_RPC_KEY: this process's own identity files (different for CP and agent).

In the CP environment also set SEMA_DEV_PG and a random SEMA_DEV_API_TOKEN (32+ characters), then:

```sh
go run ./cmd/sema-cp --dev-agent --init-db
```

In the agent environment, with its own certificate/key and the same CA/URI configuration:

```sh
go run ./cmd/sema-agent --dev-python
```

Defaults: HTTP 127.0.0.1:8090, CP lease RPC 127.0.0.1:8091, agent lifecycle RPC 127.0.0.1:8092.
The single configured agent/host are local-fake-agent/local-fake-host. All development listeners and
configured RPC destinations must be loopback. Start both processes before creating a fake session;
unknown pre-existing leases after an agent restart are intentionally not treated as proof of absence.

Use the same authenticated POST/GET/DELETE lifecycle calls as the local service. Stop/close sessions
while the agent is available. If the agent disappears before its stop ACK, the reservation remains;
an agent restart does not prove the old execution absent. Operator/provider reconciliation is still needed.

## Dependency and source checks

The final runtime pin is gRPC-Go **1.84.0**, compatible with this repository's Go 1.25. It includes the
published transport fixes described by the maintainers' [HTTP/2 fragmentation advisory](https://github.com/grpc/grpc-go/security/advisories/GHSA-vp52-pcj8-j9qc)
and [missing-authority advisory](https://github.com/grpc/grpc-go/security/advisories/GHSA-2v4p-qf9q-27wj).
The initial draft pin was replaced before exposing/testing the transport; the latest 1.85.0 module
requires Go 1.26. This is dependency selection, not a comprehensive vulnerability audit.
Implementation references: [official Go generation guide](https://grpc.io/docs/languages/go/quickstart/)
and [gRPC authentication guide](https://grpc.io/docs/guides/auth/).

## Remaining Wave-2 work

Bounded streaming Envelope RPC, stream disconnect/gap recovery, durable provider execution discovery,
agent registration/health/drain, CA issuance/rotation/revocation operations, production tenant/session
credentials, object-store encryption and real-engine/GPU qualification remain open. This proves a local
mutually authenticated lifecycle boundary, not a production-sealed Wave 2 or real-GPU continuity.
