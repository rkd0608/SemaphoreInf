# TASKS.md — agent board (waves per docs/plan/08-agent-workforce.md)

Rule: single-writer per package; cross-package needs get filed here, never edited directly.
Statuses: [ ] todo · [~] in progress · [x] done (with evidence link)

---

## Wave 0 — Scaffold (concurrency 1)
- [x] Repo tree + git init + plan docs imported into docs/plan/
- [x] CI workflow stub (go build/test, buf lint, ruff)
- [x] Lint/format configs: .golangci.yml, ruff.toml, .editorconfig
- [x] protocol/ buf skeleton + session + metering protos (contract wall v0)
- [x] cmd/ stubs (sema-cp, sema-gateway, sema-agent) + pkg/ doc-only stubs
- [x] runner/ + adapters/ + bench/ python package skeletons (ruff-managed)
- [x] infra/ providers.yaml + dev compose + terraform placeholder
- [x] docs/adr/0001..0012 from plan 03
- [x] Install buf on dev machine (`make buf-install`) and run first `make generate` — DONE: buf 1.75.0 + protoc-gen-go v1.36.12 via go install; `make green` verified `CODEGEN_BUILD_GREEN`

## Wave 1 — Core (concurrency 2)  [blocked by: buf generate green in CI]
- [~] **Core agent:** directory pkg — epoch ledger (CAS insert on (session_id, lease_epoch)),
      lease heartbeats, expiry sweeper, invariants I1–I6 unit tests
      → STEP 1 DONE (MemLedger + CAS + sweeper detection-only; I1/I2/I4/F9 green under `-race`).
        Remaining in Wave 1 Core: Postgres CAS adapter + typed event vocabulary finalization.
- [ ] **Core agent:** protocol v0 finalization — typed event vocabulary (OpenAI-Realtime-aligned
      + platform events), envelope rules (02 §5)
- [~] **Sim agent:** bench deterministic fleet simulator skeleton + scenario format harness

## Wave 2 — Transport (concurrency 3)  [blocked by: Wave 1 mocks green]
- [ ] Gateway (WS per-event ≤1ms budget; epoch filter O(1); playback.ack ingestion)
- [ ] Agent+Runner (supervision, revive-self-fence CH-07, snapshot manifest-last)
- [ ] Adapter vLLM-Omni sidecar omni (MiniCPM-o 4.5 first) + G1 protocol conformance runnable

## Wave 3 — Intelligence (concurrency 3)  [blocked by: Wave 2 integration slice green]
- [ ] Admission + placement pure core + property tests (I-invariants, D7 α=0.80)
- [ ] Metering ingest + billing fold (idempotence property tests)
- [ ] SDK py/ts + CLI skeleton

## Wave 4 — Integration (concurrency 2)  [blocked by: Wave 3]
- [ ] Chaos CH-01..CH-30 wired in GPU CI; runbooks R1..R8 drafted
- [ ] OTel/Prom/ClickHouse dashboards (cardinality rule: no session labels in Prometheus)

## Wave 5 — Product (concurrency 2)  [blocked by: Wave 4]
- [ ] Console Session Economics v1
- [ ] World-model adapter (Track-A candidate from week-0) — moved to Wave 6 if Track-A pending

## Standing
- [ ] Decide provider quotes → sign Slot A/B (owner: founder; blocks GPU CI)
- [ ] Week-0 Track D: 10 interviews booked
