# 06: Budget arithmetic behind the report

The report's projections and cost figures come from the inputs below. Everything here is arithmetic on measured or cited inputs; nothing new was measured.

## Inputs

| Input | Value | Source |
|---|---|---|
| Nebius H100 cost (planning) | ~$3.0 per GPU-hour | Plan 39 (`docs/plan/39-open-model-releases.md:255`: one idle 2×H100 is about $4,400 a month at about $3/GPU-hour). No reviewed price exists yet (B8 §9.3). |
| Nebius H100 on-demand list price | $4.50 per GPU-hour; preemptible from $0.79 | https://docs.nebius.com/compute/resources/pricing (checked 2026-12-18). Multiply every $3.0 figure below by 1.5 for list price. |
| RunPod H100 SXM (secure) | $4.39/h observed | `semafore-engines/docs/CONTINUATION.md` (pod rows, 2026-12-18) |
| Stage fresh start | 557.353 s; provisioning 147.059, weights 52.535 (334 MB/s), image 292.444 (239.869 after weights), verify 13.874, create 3.484, app 97.371, probe 0.256 | `docs/verification/coldstart-baseline-20261218.md` |
| Worker disk | 465 GiB non-replicated: 5 units × (82 MiB/s write, 110 MiB/s read) ≈ 410 / 550 MiB/s; $0.053 per GiB-month | ADR-150 |
| App-only layers after preloading the catalog base | 11,190,487 bytes | `docs/verification/coldstart-layer-match-20261218.json` |
| Compile-cache hit saving (vLLM, small models) | 8–15 s | MLSys 2026 paper, note 03 |
| Our TTS warm-cache start | 37–41 s (10 s polling) | note 05 |
| `--idle-after` default | 1 min | `cmd/sema-app/durable.go:89` |
| Loss-cap start estimate | 20 × 60 s | `catalog_start.go:21` |
| Qwen3-Omni-30B-A3B weights | about 65–70 GB, 15 bf16 shards (**to confirm from the index**) | model card; `run_o2.sh:43` |

## Fresh-VM projection, 1×H100, stage case

```
provisioning            100–150 s   (unchanged)
max(weights, image, cache)  ~55 s   weights 52.5 s measured; image 11 MB + extraction (≤30 s target); cache ≤10 GB at 334 MB/s ≈ ≤30 s, concurrent
verify                     14 s     (0 if verification during download is accepted)
create                    3.5 s
app startup              ≤45 s      97 s − no JIT − cache hit − early bind (estimate; phase 1/2 paid checks confirm)
---------------------------------
total                   ~220–270 s  (≤ 4.5 min)
```

The weights, image and cache share one disk. If they contend, the concurrent phase is bounded by about 17.5 GB + 25 GB unpacked + cache ≈ 45–50 GB of writes at 410 MiB/s, about 110–120 s, which gives a ~5 min total. That is why the p95 target is ≤ 5 min and why disk sizing matters.

## Disk throughput for large weights

| Disk (non-replicated) | Write / read | 70 GB write | 70 GB read | Cost |
|---|---|---:|---:|---:|
| 465 GiB (5 units) | 410 / 550 MiB/s | ~163 s | ~121 s | ~$0.034/h |
| 930 GiB (10 units) | 820 / 1,100 MiB/s | ~81 s | ~61 s | ~$0.068/h |

Linear scaling past 5 units is unverified; the phase 3 disk check measures it.

## Loss per cold start (1 GPU at $3.0/h)

| Start | Duration | GPU cost |
|---|---:|---:|
| Loss-cap estimate | 1,200 s | $1.00 |
| Stage measured | 557 s | $0.46 |
| After phase 3 | ~270 s | $0.22 |
| Pool hit (marginal) | ~75 s | $0.06 |

$300 cap ÷ $0.22 ≈ 1,360 starts a month; ÷ $1.00 = 300.

## Illustrative utilisation of one isolated 3-minute session

utilisation = 3 ÷ (start + 3 + idle-after 1). This counts only the replica (not retire cooldown or machine release) and is illustrative, not a forecast.

| Start | Utilisation |
|---|---:|
| 9.3 min (today) | 3 / 13.3 ≈ 23% |
| 4.5 min | 3 / 8.5 ≈ 35% |
| 1.25 min (pool hit) | 3 / 5.25 ≈ 57% |

## Warm floor per model

- Dedicated: 1 H100 × $3.0 × 730 h ≈ $2,190 a month.
- Shared pool host across k single-GPU previews: $2,190 ÷ k; k = 5 gives ≈ $440 per model.

## Paid check estimates (none run)

| Check | Hardware | Hours | Rate | ≈ Cost |
|---|---|---:|---:|---:|
| Phase 1 engines, cold vs cache | RunPod 1×H100 | 3 | $4.39 | $13 |
| Phase 1 Omni on 2 GPUs | RunPod 2×H100 | 1 | $8.78 | $9 |
| Phase 2 startup cache on stage | Nebius 1×H100 | 3 | $3.0 | $10 |
| Phase 3 bake | Nebius | — | — | $10 (ADR-150 quote) |
| Phase 3 disk throughput | Nebius 1×H100 | 1.5 | $3.0 | $5 |
| Phase 3 ≥5-sample start series | Nebius 1×H100 | 3 | $3.0 | $10 |
| Phase 4 host qualification | Nebius 1×H100 | 6 | $3.0 | $20 |
| Phase 4 parked-VM test | Nebius 1×H100 | 1.5 | $3.0 | $5 |
| Phase 5 spike | 1×H100 | 8–24 | $3.0–4.39 | $25–75 |

Stage service hosts and storage come on top of the GPU line items.
