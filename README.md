# SemaphoreInf — Platform

> Bring us a stateful realtime model. We turn it into a production session endpoint and maximize
> the number of **reliable session-minutes you can serve per GPU**.

Persistent-state session cloud: control plane + execution fabric for long-lived, stateful AI
sessions (full-duplex omni + realtime world models) on replaceable engines (vLLM-Omni first).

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
make dev          # postgres16 + clickhouse + minio in docker
make buf-install  # one-time: install buf (codegen needs it)
make generate     # proto -> Go code into pkg/protocol/
make lint test    # go vet/test + ruff
```

## Status

- **Wave 0 (Scaffold):** in progress — this tree, CI, lint configs, protocol v0 skeleton, ADRs 0001–0012.
- **Wave 1 (Core):** next — `protocol` v0 finalization + `directory` (epoch ledger, CAS inserts, sweeper) ∥ `bench/sim` skeleton.
- See `TASKS.md` for the live wave/board state and `docs/plan/08-agent-workforce.md` for the workforce rules.
