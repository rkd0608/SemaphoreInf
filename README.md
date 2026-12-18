# SemaphoreInf — Platform

> Bring us a stateful realtime model. We turn it into a production session endpoint and maximize
> the number of **reliable session-minutes you can serve per GPU**.

Persistent-state session cloud: control plane + execution fabric for long-lived, stateful AI
sessions (full-duplex omni + realtime world models) on replaceable engines (vLLM-Omni first).

**Shared project memory:** start with [`docs/context/`](docs/context/README.md) for the product vision,
dated evidence/status and the complete user-supplied research corpus. [`AGENTS.md`](AGENTS.md) points
future agents to the same context; research hypotheses are distinguished from adopted decisions.

**Execution contract:** everything in [`docs/plan/`](./docs/plan/) — start with
[`docs/plan/README.md`](./docs/plan/README.md). Decisions live as ADRs in [`docs/adr/`](./docs/adr/).

## Repository layout

| Path | Contents |
|---|---|
| `protocol/` | `buf` protobuf sources — the contract wall between all components (`semaphore-session-protocol v0.x`) |
| `cmd/` | Go binaries: `sema-cp` (control plane, modular monolith), `sema-gateway`, `sema-agent`, `sema` (CLI) |
| `pkg/` | Go packages: `directory`, `admission`, `placement`, `fleet`, `metering`, `billing`, `auth` (+ generated `pkg/protocol/*pb`) |
| `runner/` | Python `sema-runner` — engine client + adapter host, checkpoint hooks, self-fencing |
| `adapters/` | Python model adapters + adapter spec conformance suite (G1–G7) |
| `bench/` | Benchmark harness + deterministic fleet simulator + chaos scenarios (CH-01..30) |
| `sdk-py/` | Python SDK (generated types from protocol) |
| `console/` | TS console — Session Economics hero screen |
| `infra/` | Provider registry (`providers.yaml` — the only place provider names appear), Terraform, dev compose |
| `docs/` | ADRs, the plan set, agent workforce rules |

**Architecture note (deviation from plan 02 §2):** Go lives in **one module at the repo root**
(`cmd/` = deployables, `pkg/` = the sema-cp packages) instead of nesting a `controlplane/` module.
Same properties as ADR-001 (one correct-modular-binary), simpler CI. The plan doc remains the
conceptual source of truth for package responsibilities.

## Getting started

```bash
make dev          # postgres16 + clickhouse in docker
make buf-install  # one-time: install buf (codegen needs it)
make generate     # proto -> Go code into pkg/protocol/
make lint test    # go vet/test + ruff
```

## Local Wave-2 session

```bash
make setup-wave2
make test-wave2
# Set a local resume token before starting the fake-engine endpoint:
export SEMA_DEV_RESUME_TOKEN=choose-a-local-token
make dev-session
```

The local endpoint is `ws://127.0.0.1:8080/v1/legacy-realtime/demo`. It launches the Python fake runner,
relays generated protobuf envelopes, and supports playback acknowledgments and authorized resume.
It is a local integration environment; real model/GPU qualification is tracked separately.

## Local lifecycle API

`go run ./cmd/sema-cp --dev-fake --init-db` runs the loopback-only session create/status/close API
with real Postgres ownership/capacity and simulated execution. Requires `SEMA_DEV_PG` and a random
`SEMA_DEV_API_TOKEN` of at least 32 characters. This does not serve model inference.
See [setup, evidence and limits](docs/verification/session-lifecycle.md).

`--dev-python` connects the same lifecycle to actual Python FakeEngine processes and authenticated
WebSocket streaming. It verifies readiness and propagates renewed leases.
See [managed Python setup and limits](docs/verification/managed-python-streaming.md); this uses no GPU,
and resident managed resume now passes locally. Production agent RPC remains open.
See [managed resume evidence](docs/verification/managed-resume.md).

`sema-cp --dev-agent` and `sema-agent --dev-python` now exercise lifecycle calls across separate
processes with mutual TLS and independent lease confirmation. Media now crosses that RPC boundary with bounded queues, lease checks and explicit stream-gap errors.
See [RPC setup](docs/verification/agent-lifecycle-rpc.md) and [media proof/limits](docs/verification/agent-media-rpc.md).

Encrypted shared checkpoint storage now has a library implementation and local cross-process
FakeEngine proof using Postgres plus an S3/KMS emulator. See [checkpoint evidence and local checks](docs/verification/encrypted-checkpoints.md).
Automatic managed recovery and actual cloud/GPU checkpoint qualification remain open.

The normal Python runner entry point now uses the pinned real sidecar. `sema-agent --engine-config`
requires real binding/model readiness and runs through authenticated RPC. FakeEngine is confined to
the explicit testing module/dev mode. See [real-runner setup and GPU blockers](docs/verification/real-runner-readiness.md).
The offline GPU seal preflight fails before spending when required state contracts/probes are absent.
Real native-stop verification, production CP policy and GPU end-to-end qualification remain open.

Healthy native stop is now implemented and locally verified through an exact engine release ACK;
hardware resource reuse and crashed-worker discovery still need qualification. See the
[Wave-2 run contract and what it would prove](docs/verification/wave2-run-contract.md).

Native replay-journal acknowledgements now follow authenticated gateway receipts for all output types,
separately from heard playback. See [receipt evidence](docs/verification/native-event-receipts.md).
The user selected full prerequisites before another GPU baseline; no new compute allowance exists.

The user has authorized experimental vLLM-Omni changes. The
[engine/platform scale plan](docs/plan/09-engine-and-platform-scale.md) defines the staged build.
A [release-safety correction](docs/verification/engine-release-extension.md) now requires explicit
successful cleanup: the current image's session.closed alone is insufficient. A reproducible experimental
patch is in [engine/](engine/README.md); no image has been built and GPU allocation remains blocked.

The [engine-state source foundation](docs/verification/engine-state-foundation.md) now includes bounded
model/worker diagnostics, a native status query and an exclusive idle-turn pause/resume coordinator.
104 CPU checks cover the reviewed source paths. Complete state support and independent resource-absence
verification remain open; the entire patch series is required and cannot yet qualify a GPU run.
The third patch added [acknowledged SHM cleanup](docs/verification/confirmed-shm-cleanup.md) with
134 CPU checks at that milestone. See the [remaining closeout gates](docs/verification/wave2-closeout-checklist.md).
The fourth patch adds [paused scheduler/KV inspection and finished-state settlement](docs/verification/scheduler-ownership.md);
185 CPU checks passed at that milestone. Whole-session release and checkpoint/restore remain open.
The fifth patch adds [receiver-thread drain confirmation](docs/verification/receiver-drain.md).
The sixth adds [worker receive generation fencing](docs/verification/worker-receive-generation.md);
227 CPU checks passed at that milestone. The seventh adds
[worker payload-loop idle observation](docs/verification/worker-payload-idle.md); 261 checks passed
at that milestone. The eighth adds [async-output work ownership](docs/verification/async-output-ownership.md);
285 checks passed at that milestone. The ninth adds
[idle worker feedback retirement](docs/verification/idle-worker-feedback.md); 331 checks passed at that
milestone. The tenth adds [disabled native-KV observation](docs/verification/disabled-native-kv.md);
396 checks passed at that milestone. The eleventh adds
[connector-local SHM mapping ownership](docs/verification/local-shm-mappings.md) and paused native
mapping retirement; 442 checks passed at that milestone. The twelfth adds
[scheduler chunk-transport idle observation](docs/verification/chunk-transport-idle.md), including
retirement of the last request/task held by idle loops and buffered exception logs; 493 checks passed
at that milestone. The thirteenth adds [idle vocoder reference retirement](docs/verification/vocoder-reference-retirement.md).
548 checks passed at that milestone. The fourteenth adds
[private Whole-Euler graph retirement](docs/verification/private-codec-graph-retirement.md), with the
opt-in flag off by default and CUDA behavior still untested; 590 checks passed at that milestone.
The fifteenth adds [private HiFT/CFM-step graph retirement](docs/verification/auxiliary-codec-graph-retirement.md).
627 checks passed at that milestone. These flags also remain off. The sixteenth adds
[terminal private Flow encoder graph retirement](docs/verification/encoder-graph-retirement.md).
672 checks passed at that milestone. Retired encoder wrappers require a rebuilt stage before serving;
actual CUDA behavior remains untested and the option defaults off.
The seventeenth adds [idle built-in sampling cache retirement](docs/verification/idle-sampling-processors.md),
with unknown custom state refused and fixed buffers preserved; 712 checks passed at that milestone.
The eighteenth adds [opt-in local output-prefix drain](docs/verification/local-output-prefix.md).
733 checks passed at that milestone, including real local ZeroMQ. A local frame-release receipt
does not establish queue-tail absence, peer delivery or heard output; the option defaults off.
The nineteenth adds [opt-in local execution-Future ownership](docs/verification/execution-future-ownership.md).
The current CPU suite passes 763 checks. Registered Futures must complete normally and retire; external
result aliases, callback-private state and whole-session release remain unverified. Defaults stay off.
Worker-wide absence, restore and integrated GPU qualification are still pending.

## Status

- Waves 0-1: scaffold, typed protocol, directory and simulator catalog implemented.
- Wave 2: local transport/runner/adapter integration passes; real GPU and production transport/storage
  qualification remain outstanding. See [verification](docs/verification/wave2.md) and [GPU gate](adapters/GPU.md).
- Wave 3: conservative admission and the pure placement core are implemented and locally verified.
  A durable activation/reservation foundation now passes real Postgres tests; production agent RPC/real-runner
  integration, learned admission, metering/billing and DevEx remain. Local authenticated lifecycle
  and simulated-agent reconciliation now pass; see [lifecycle evidence](docs/verification/session-lifecycle.md).
  See [activation evidence](docs/verification/durable-activation.md).
  See [scheduler evidence and limits](docs/verification/wave3-core.md); `make test-placement` runs its
  cloud-free tests.
- `TASKS.md` is the current board; older plan status prose describes the original design snapshot.
