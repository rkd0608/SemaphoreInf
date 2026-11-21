# Handover, 2026-11-20 — Plan 22 (MVP backend, real console data, AWS and Nebius GPUs)

From writer `claude-staging-fixes-20261118`. The plan is
[docs/plan/22-mvp-backend-and-providers.md](../plan/22-mvp-backend-and-providers.md); its build
notes are the detailed record and win over this summary. Plan 18
([18-platform-blueprint.md](../plan/18-platform-blueprint.md)) carries one progress note per
Plan 22 piece under PROV-03/04/07/08, OPS-08/09, LOG-01/02 and CONSOLE-02.

## Where things stand

Everything below is built and verified **locally only** (Postgres, ClickHouse and Docker on
this Mac). Nothing has run on AWS or Nebius in Plan 22. All commits are on `main` and on
`checkpoint/2026-11-08-black-box-platform`.

| Item | Commit | Box | What is still open before it can be ticked |
|---|---|---|---|
| A0 mockup | b1d73cb | ticked | — (approved by the user 2026-11-20) |
| A1 outbox + ClickHouse | 46332f6, bc703ee | open | Local load run: ClickHouse counts equal Postgres exactly; ClickHouse down a minute loses nothing. Waiting and deployment events built (0072); gateway refusal events open. |
| A2 console read API | 3d9a061 | ticked | — (mockup numbers all served; stack runs with ClickHouse) |
| A3 live event stream | 8250cd5 | ticked | — |
| A4 measurements | 3de2c5e | open | Acceptance run against a load client on real GPUs (needs approval); cold start by step is built. |
| A5 cost | 8a836c5 | open | Reconciling against a real provider invoice and the load run on real GPUs (needs approval). |
| A6 live app logs | 07a956f, 763b423 | open | `deploy --follow` streams start-up output; contained fleet agent and the live within-2-s run open. |
| B1 adapter contract | 764fd73 | ticked | — (live EC2 smoke stays under Plan 18 PROV-07) |
| B2 GPU worker image, AWS L4/A10G profile | debd896, c82a314, 1a7030e | open | GPU bootstrap with pinned driver/toolkit/CDI, L4/A10G profiles, AWS catalog examples and CORE-06a desk review built. AMI bake (artifacts+credentials+approval) and one run open. |
| B3 Nebius adapter | 5d235a1, debd896 | open | Boot image recipe built (`infra/worker-image-nebius`), not built on Nebius. Live CPU run, then one L40S run. |
| B4 images and weights per placement | 1211b10, c7c8bdb | open | All local pieces built (copies, routing, readiness image check, registry mirror, Nebius VM-token pulls, cleanup, per-file reuse; migrations 0067-0071). Live Nebius run open. |
| B5 secret delivery | 3e1af21 | ticked | — (hosted KMS stays under CORE-02e) |
| B6 multi-placement fleet | c85c69b | open | Test that warm floors hold per pool; price from measured supply; per-cluster gauges in fleet mode; live two-cloud run. |
| C1 drain and replace | 56b475e | ticked | — (browser test of the buttons is under D1) |
| C2 test hygiene / CI lane | 380dea5 | ticked | — (the coverage gate is a separate long-standing quality item) |
| D1 console screens | e032418, 3de2c5e | open | Browser tests against a seeded local stack; cold start (A4), spend (A5) and drain/replace (C1) screens are built. |

Suggested order: A5 cost → cold start by step (finishes A2/A4 screens) → C1 → B2 → the A1 load
run and D1 seeded-stack browser tests → C2 → B4, B5. Live runs only with fresh approval.

## A4 details the next writer needs

- Gateway timing: `pkg/gateway/app_metrics.go` (relayTimeline), `app_proxy.go`
  (`AppTimingAuthority`); store `pkg/directory/appdir/session_measures.go`; migration
  `infra/migrations/0064_session_measures.sql` (session columns, end-event fields, and the
  `app_worker_gpu` table). Session p50/p95 use nearest rank; summary and chart medians are
  interpolated (`quantileExactInclusive`).
- GPU: agent parser `pkg/agent/gpu.go` (`nvidia-smi`, not NVML bindings, to keep cgo out);
  loop `pkg/directory/appdir/agent_gpu.go` (10 s, stops on a host without GPUs, backs off 5 min
  when the directory says off); store `gpu_samples.go` (latest + 90-point trend, ≥5 s apart,
  epoch-fenced, rows older than a day deleted); agent call `gpu_sample` on both token and
  prepared-worker paths; wiring `cmd/sema-app/event_shipper.go` (`sampleHostGPUs`).
- The prepared-worker API assertion for `gpu_sample` sits in
  `pkg/appapi/worker_readiness_test.go`, which only runs with `SEMA_TEST_MINIO` set; MinIO is
  not running locally and pulling it needs the network. `pkg/appapi/gpu_sample_test.go` covers
  the handler without it.
- Plan 18 OPS-09 still needs samples bound to replica generation and session intervals, and
  an overhead test.

## Limits and rules (all still in force)

- No paid AWS or Nebius run without fresh, explicit, per-run approval from the user.
  Credentials live only in the process environment, never in files or chat. Register every
  resource in `active_resources` before starting it.
- Live and staging tests are paused because of the user's network; verify locally.
- Customers never choose a cloud. No `--provider nebius` flag; Nebius is only a catalog entry
  (`"provider": "nebius"`) and the fleet routes automatically.
- Console: keep the existing console's exact look; lean pages, detail nested one click down;
  no new screen designs without a mockup the user approves.
- Every piece: tests first, an ADR for each design decision (next free number: ADR-108), local
  verification, run /verify before code commits, one commit
  `<type>: <description>` ending with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`,
  then `git push origin HEAD:main` and `git push origin HEAD`. Never force.
- Same dirty checkout; no worktree; never reset, stash or switch branches. Do not commit the
  prebuilt `sema-app` binary at the repo root (modified before this work); build with
  `go build -o /dev/null ./cmd/sema-app`.
- Close a plan box only when its full acceptance passes; otherwise add a progress note.
- Keep `docs/context/CONTINUATION_STATE.json` under 64,000 bytes and re-pin evidence hashes.
- Do not remind the user to revoke Modal tokens. Keep working past 90% usage; never switch to
  paid credits.

## How to verify locally

```sh
docker ps   # semaphore-dev-postgres-1 (5432) and semaphore-dev-clickhouse-1 (8123) must be up
SEMA_TEST_PG='postgres://semaphore:semaphore@localhost:5432/sessions?sslmode=disable' \
SEMA_TEST_CLICKHOUSE=http://localhost:8123 SEMA_CLICKHOUSE_USER=semaphore SEMA_CLICKHOUSE_PASSWORD=semaphore \
  go test -race -count=1 ./...
GOTOOLCHAIN=go1.26.10 ~/go/bin/golangci-lint run --new-from-rev=HEAD ./...
(cd console && npx tsc --noEmit && npx vitest run && npm run build)
```

Set environment variables inline (zsh does not word-split a `$E` variable). The repo-wide lint
has about 65 older findings; only new findings in touched files must be zero. The console demo
runs from `.claude/launch.json` (`console-demo`, port 5179); in demo mode, reloading a
session's URL directly shows "not found" because fixtures regenerate — click through instead.
New migrations must be added to the migration lists in tests and in `cmd/sema-app/durable.go`.

## Update, 2026-11-20 evening (writer `claude-b079babf-601a-425e-b2fa-43daaef80ae8`)

Committed locally, **not pushed**: `512c4f4` (echo fixture restored; 138fa07 had broken
`pkg/agent`), `debd896` (Nebius worker image recipe), `c7c8bdb` (P22-B4 placement copies). The
user asked to commit; pushing (`git push origin HEAD:main` and `git push origin HEAD`) still needs
their go-ahead. The root `sema-app` binary stays uncommitted on purpose.

- **Storage decision (user, 2026-11-20):** per-placement copies on both clouds for the long term
  (cold start, per-start egress, private images without AWS credentials on Nebius); S3-direct is
  the fallback for a profile without an `artifacts` block. One control plane on AWS; Nebius runs
  only GPU workers.
- **Nebius live runs need:** a controller service account key, a worker security group (TCP
  18443 from the gateways only), a versioned Object Storage bucket with a bucket-scoped static
  key, a Container Registry with a push credential, a pull-only service account attached to
  worker VMs, L40S quota in `eu-north1` (API shows no explicit limit), a control plane Nebius can
  reach over HTTPS (AWS staging, paused), the image built from the recipe, and per-run approval.
  Project `project-e00grpdppr00rfn67esey8`, subnet `vpcsubnet-e00brjgpz749kg4r52`; no bucket,
  registry or worker security group exists yet (read-only check, 2026-11-20).
- **Nebius MCP server and CLI** are set up for this Mac (see the user memory
  `nebius-mcp-setup`): CLI symlinked from `dist/nebius-tools/nebius`, pydantic pin, no
  `--refresh-package`. The CLI profile `semaphoreinf` is signed in.
- **Known pre-existing failure:** `TestPgScopedSessionGrantsAcrossGateways` fails its compiled
  WebSocket load-burst check on untouched HEAD too (the second session retries for capacity
  and succeeds instead of being refused). Not caused by this work; not fixed.
- **Real MinIO runs:** the local MinIO binary is `dist/localstack/bin/minio`; the job wrapper
  copy in the session scratchpad points at it (the old scratch path no longer exists). Disk was
  at 100% once (MinIO HTTP 507); the Go build cache was cleared to free space.
