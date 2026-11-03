# 08 — Agent Workforce Plan & Code Rules

*How we spawn coding agents, how they coordinate, and the tech-hygiene rules each one inherits.*

## 1. Structure: waves, not a swarm

| Rule | Value | Why |
|---|---|---|
| Concurrent agents | **2–4 max** (2 on correctness core, up to 4 in feature waves) | Beyond 3–4 in one codebase: integration-review cost + merge conflicts exceed gains; each agent also has context limits, so more agents ⇒ thinner briefs ⇒ rework |
| Orchestrator | **1 coordinator (me)**: dispatches briefs, merges, reviews critical paths, updates ADRs | Agents don't talk to each other; they talk through contracts + the task backlog |
| Wave schedule | Below | Follows the dependency graph: nothing touches another package except via protobuf + defined interfaces |

## 2. Agent roster (≈10 hires over 24 weeks, waves of 2–4)

| Wave | Agent | Owns (packages) | Depends on | Concurrency |
|---|---|---|---|---|
| 0 | **Scaffold** | repo bootstrap, CI, proto codegen, ALL lint/format configs, arch-boundary tests (depguard etc.), .editorconfig, pre-commit | — | 1 |
| 1 | **Core** | `protocol`, `directory` (epochs/leases/sweep), `auth` (min) | scaffold | 1 (solitary: correctness core gets a single writer) |
| 1 | **Sim** | `bench` harness skeleton, deterministic fleet simulator, chaos-inject script format, report format (05 §7) | scaffold | ∥ with Core (no shared files) |
| 2 | **Gateway** | `gateway` (WS/WebRTC term, buffers, epoch filter, lead sampling, playback.ack) | protocol (W1), directory client API | 3-way wave: Gateway ∥ Runner-Agent ∥ Adapter |
| 2 | **RunnerAgent** | `agent` + `runner` (supervision, revive-self-fence, state tiering, fenced ticks, manifest protocols) | protocol, adapter spec | ∥ |
| 2 | **Adapter** | `adapters/vllm-omni` (sidecar Omni/e2e-duplex; embedded exception path), conformance suite G1–G7 runnable per model | protocol, pinned engine image | ∥ |
| 3 | **Scheduler** | `admission` + `placement` (PURE core) + simulated-fleet property tests + packer | directory, fleet inventory (W1–2) | 3-way wave |
| 3 | **Economics** | `metering` + `billing` (fenced tick ingest, idempotent fold invariants, price book) | protocol, directory | ∥ |
| 3 | **DevEx** | `sdk-py`, generated `sdk-ts`, `cli` skeleton | protocol only | ∥ |
| 4 | **Integration** | cross-boundary chaos wiring (CH-01..30), runbooks, dashboards, Grafana, OTel config | everything W1–3 | 2 |
| 5 | **Console** | `semaphore-console` (Session Economics hero screen) | protocol, ClickHouse schema | 2 |
| 6 | **Pixel** | world/AR-video adapter (Track-A winner) + conformance | adapter suite | 1 |

Sequencing law: **no Wave-N agent starts until its dependencies pass their mocks/tests in CI.** The
wall between agents is generated protobuf + package interfaces; humans/agents never edit across walls.

## 3. Coordination rules (how agents work *with* each other)

1. **Single-writer per package.** Ownership is physical: one agent owns directories; others file
   cross-package requests in `TASKS.md` (backlog with owner + status), never edit owned code.
2. **Contract changes are ADR-gated.** Any change to protobuf or a package's public interface requires
   an ADR line + coordinator approval before either side implements. No silent contract drift.
3. **Every agent brief contains exactly:** plan files to read (README + 03 + its domain file),
   package scope, definition-of-done (incl. minimal verification), forbidden paths, and the two or
   three concrete outputs. Briefs are short on purpose — long briefs are rework.
4. **Integration gates.** Each wave merge triggers coordinator-run integration tests + a CH-scenario
   slice; nothing merges to `main` beyond a wave unless green. Agent PRs never review each other.
5. **Correctness-critical review by orchestrator only.** `directory`, `metering` get human-coordinator
   line review (invariants I1–I6). Everything else relies on gates.
6. **Evidence over done-ness.** "Done" = described DoD verified in CI, not prose claims.
7. **Repo journal.** Agents append discovered constraints/edge cases to `DECISIONS-journal.md` per
   package; coordinator folds into ADRs weekly.

## 4. Tech-hygiene rulebook (every agent inherits; scaffold seeds all configs)

| Stack | Modern standard (enforced) | Explicitly banned / deprecated (lint errors) |
|---|---|---|
| Go 1.24+ | `log/slog`; `any` not `interface{}`; generics where clean; `for range` over int; `min/max` builtins; `errors.Join`; `context` in every I/O path; **golangci-lint v2** + depguard arch tests + gci/gofumpt formatting | `ioutil.*`, `strings.Title`, `os/exec` w/o CommandContext; `panic` outside lib init; global mutable state; naked returns in complex funcs |
| Python 3.12+ matching pinned engine interpreter | **ruff** (lint+format), **uv** for deps, pydantic v2, dataclasses, asyncio TaskGroups (structured concurrency), PEP 695 type params where clean, `asyncio.run` not `get_event_loop` | `pkg_resources`, `setup.py`, `imp`, bare `except:`, mutable default args, `typing.Optional[...]` where `X \| None` cleaner, unversioned pins |
| TypeScript 5.x strict (console/SDK ts) | tsconfig strict + noUncheckedIndexedAccess; Vite; generated code never hand-edited | `var`, `any` w/o eslint-disable justification, unsafe `as` casts on wire types |
| Protobuf (all wires) | `buf` with lint + breaking-change detect; comments-as-docs; semver + platform events registry | hand-rolled JSON contracts as authority; unversioned field changes |
| SQL/postgres 16 | migrations as versioned files; CI-run on ephemeral DB | ad-hoc schema edits; per-session rows in ClickHouse without TTLs |
| Infra | Terraform/OpenTofu pinned modules; providers.yaml only place provider names appear | provider names outside `infra/providers.yaml` |
| Repo hygiene | per-package README ≤ 1 screen; functions ≤ ~50 lines guidance; no TODO w/o issue ref; ADR for cross-cutting changes | god packages; wrap-import cycles (depguard fails CI) |
| Engine bindings | vLLM-Omni *documented surfaces only* (ADR-006); capability flags described negotiated; pinned images per adapter | importing `vllm_omni.*` internals; version-string branching; forks/vendored source |

## 5. PR quality gates (CI must pass; no exceptions)
build + unit + property ▸ ruff/gofumpt/tsc format check ▸ arch-boundary tests (depguard: transport→service→domain only; directory-only DB access; placement pure) ▸ schema migrate up/down on ephemeral DB ▸ coverage floor: 85% `directory`/`placement`/`metering`, 75% elsewhere ▸ protobuf breaking-change zero ▸ ADR present for interface changes ▸ Task linked & scoped (orphan PRs rejected).

## 6. Spawn-brief template (used for every agent)
```
Agent: <name>            Wave: <n>       Concurrency: <k>
Read first: plan/README.md, plan/03-decisions.md, plan/<domain>.md, plan/08 (this doc)
Owns: <package paths>    Forbidden: <other agents' packages>
DoD: <3–6 concrete, CI-verifiable outputs>
Evidence: <exact tests/scenarios that prove DoD>
No-go rules: from 08 §3/§4 (copy-paste)
```

## 7. Effort estimate (agent-hours, not calendar-weeks)
Wave 0–1 ≈ 8% total effort (highest leverage) · Wave 2 ≈ 30% (three-way parallel: the big plateau) ·
Wave 3 ≈ 25% · Waves 4–6 ≈ 35% (integration + pilots + hardening). Calendar compression from
parallelization: ~1.9–2.3× vs sequential, *if* wave gates are respected — ignoring them erases the gain.
