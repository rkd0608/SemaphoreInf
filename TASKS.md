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
- [x] **Core agent:** directory pkg — epoch ledger (CAS insert on (session_id, lease_epoch)),
      lease heartbeats, expiry sweeper, invariants I1–I6 unit tests
      → DONE in 2 commits: MemLedger + CAS + sweeper detection-only (I1/I2/I4/F9 under `-race`),
        then PgLedger+ADR-005 integration: one shared invariant exerciser passes BOTH
        implementations (32-way CAS race through the Postgres PK guard included).
        `make test-pg` runs it; CI runs it against a postgres:16 service (ADR-005).
        NOTE: pgx v5.12 requires go ≥1.25 → module bumped go 1.25.0 (CI updated to match).
- [x] **Core agent:** protocol v0 finalization — typed event vocabulary (OpenAI-Realtime-aligned
      + platform events), envelope rules (02 §5)
      → DONE: `events.proto` — StateLossReason/RejectionReason enums + ResumeRequest/
        ResumeAccepted/StateLost/PlaybackAck/SessionTakenOver; Envelope grew a typed
        `oneof platform_event` (additive, FILE-breaking safe). OpenAI-aligned media/text
        stays JSON-over-payload_json per decision in events.proto header comment.
        buf lint STANDARD green (PACKAGE_VERSION_SUFFIX off, documented: v0 is pre-1.0 by design).
        PlaybackAck wired now = the playback-ledger contract Wave 2 builds against (ADR-011).
- [x] **Sim agent:** bench deterministic fleet simulator skeleton + scenario format harness
      → DONE (merge gate passed: 12 pytest + ruff green, verified independently by coordinator).
        FleetSnapshot/SimClock/5 fault injectors/CH-01..30 declarative catalog (CH→I1–I6+B1–B4
        mapping auditable per plan 05). Scaffold stub `bench/scenarios/` removed at merge.
        Seams (`apply_fault`, `script_for`, `catalog.run`) raise NotImplementedError → Wave 4.

## Wave 2 — Transport (concurrency 3)  [UNBLOCKED 2026-11-03: Wave 1 green — MemLedger is the
      dev-time authority mock + typed event contract landed; GPU nodes still pending founder]
      Lanes running (background agents): Gateway (pkg/gateway), RunnerAgent (pkg/agent + runner/),
      Adapter (adapters/). Wall = ADR-013. All three never commit (coordinator gates + commits).
- [~] **Coordinator:** merge gate — full sweep + depguard arch-boundary rules enabled in
      .golangci.yml once lane package sets stabilize (plan 08 §5: transport→service→domain,
      directory-only DB access, placement pure). CI go-lint job (golangci v2.15) landed.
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
