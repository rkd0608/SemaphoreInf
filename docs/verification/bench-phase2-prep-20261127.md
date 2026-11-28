# Plan-23 Phase 2 prep (offline) — 2026-11-27

Local only: no cloud call, no paid run, nothing committed. The user tore down the Phase 1
stack and raw container before this session. The agent read Nebius back as empty (project
`project-e00grpdppr00rfn67esey8`: no instances, no disks). The AWS readback was blocked because
the AWS MCP credentials had expired, so the AWS side rests on the user's verification.

## 1. Speaches fixture: `turn_detection: null` rejected (R8 zero-chunk cause)

- **Cause, from the pinned source** (speaches `3fd886e0…`, v0.8.1, `src/speaches/types/realtime.py`):
  `PartialSession.turn_detection` is `TurnDetection | NotGiven`, so `null` fails validation.
  The session default is server VAD with `create_response=True`, which would start an LLM
  response after every transcript. `TurnDetection.prefix_padding_ms` is required, yet
  `handle_session_update_event` reports it as unsupported whenever `turn_detection` is set,
  then still applies the update.
- **Fix** (`apps/fixtures/r7-client/main.go`): `sessionUpdate` sends a complete
  `TurnDetection` (`server_vad`, `create_response=false`, threshold 0.9, padding 0, silence
  550 ms, all Speaches defaults). `setupEvent` tolerates exactly the pinned `prefix_padding_ms`
  notice before `session.updated` and fails on any other error. The fixture still commits the
  buffer itself. On the first and only append, server VAD can at most emit `speech_started`.
- **Gates:** `go vet` clean; `go test -race ./apps/fixtures/r7-client/` passes (2 new tests).
  The exact emitted message was validated against the pinned `TurnDetection`/`PartialSession`
  models with pydantic 2.14.2: accepted, and the old `null` form is still rejected.
- **Not verified live:** that the transcript arrives end to end on Speaches. That needs the
  Phase 2 run.

## 2. HTTP LLM: 11.47 GB runtime pull exceeded the 600 s startup limit

- **Decision: bake the runtime images for the benchmark** (plan 23 §7, "cold-start decision").
  Model weights already arrive separately as an artifact (`/semaphore/artifacts/model`,
  Qwen2.5-0.5B ≈ 1 GB). The slow part is the vLLM image (11.47 GB compressed).
- **Why a bake helps:** a worker's mirror pull must carry the verified upstream manifest digest
  (`pkg/appspec/image_proof.go` `ValidateFor`), so its layers are byte-identical to the upstream
  image. Pre-pulling the upstream digest during the bake should leave the runtime pull with only
  the manifest and config to fetch. **Unverified until the run:** layer reuse across the two
  repository names. The bake receipt records the image IDs, and the run's `image_pull` phase
  timing will show it.
- **Change:** `nebius_gpu_bake.py` accepts an optional `prepull_images` list (unique,
  digest-pinned, only images from `apps/fixtures/r7-models.json`, at most 4). Such a plan must
  use a 120 GiB builder disk (60 otherwise; the runner previously hard-coded `"60"` in the disk
  create). It passes the refs shell-quoted, extends the provision bound by 1800 s, and records
  `prepulled_images` in the receipt. `provision-r7-gpu.sh` re-validates each ref, then runs
  `timeout 1800 docker pull` and `docker image inspect`.
- **Consequence:** an image baked on a 120 GiB disk needs worker templates with `disk_gib ≥ 120`
  (`staging_nebius.py` refuses less). A new bench template is required.
- **Gates:** 4 new pytest functions (9 cases); validation suite 562 passed, 7 skipped; the provision guard was
  exercised in isolation (pinned ref accepted, tag ref refused with exit 1, empty list a no-op);
  `bash -n` clean.

## 3. Phase 1 completion: recycle as a distribution (`bench-recycle`)

- Phase 1's `bench-echo` deployed with the default `recycle="reuse"`, so it never restarted
  the container between sessions. Recycle was therefore never exercised.
- `bench-recycle` deploys the same echo app with `recycle="restart_after_session"` and runs a
  closed loop (concurrency 1, no profile, no arrival interval). `pkg/loadtest` then starts each
  session the moment the previous one releases its slot, so each later session's `queue_wait_ms`
  is hang-up → admitted (recycle plus admission). 31 sessions give n=30. Failed sessions are
  refused, not dropped.
- The same mechanism on the LLM app measures the "weights present" cold start (a vLLM restart
  with image and weights on disk) as a distribution, with no repeated VM creates.
- The bench lane now runs `bench-echo,bench-recycle`; the report lists one benchmark per workload.
- **Gates:** 5 new pytest tests plus 1 new lane-validation test; localstack suite 189 passed;
  validation suite 562 passed, 7 skipped.

## Code review (code-reviewer agent, static) and fixes

Verdict before the fixes: 0 critical, 2 high, 4 medium. All were fixed and re-tested.

- **HIGH, the recycle load budget:** the generator budget was planned from 31 × 2 s of
  service, which hits the 3600 s floor while waiting on restarts. `planned_load_seconds` and
  `load()` now take `per_session_allowance_s`, and `bench-recycle` plans 90 s per recycle.
  A slower average stops the load, which is itself a finding.
- **HIGH, the worker disk vs the 120 GiB pre-pull image:** `bench_launch.check_worker_disk`
  now refuses at freeze, offline, a template whose `disk_gib` is below the bake receipt's
  `image_min_disk_size_bytes`. The existing live preflight check (`staging_nebius.py`) remains.
- **MEDIUM:**
  - The provision bound is now 1800 s per pre-pulled image.
  - `sudo env R7_PREPULL_IMAGES=…` is used, so sudoers need not allow `VAR=value`.
  - The receipt records each image's ID and the repo digest carrying its manifest
    (`prepulled_record`), and refuses missing or malformed lines.
  - The approval scope and `--rerun` help now name both workloads.
- **Ruled out from the pinned source:** Speaches publishes the `prefix_padding_ms` notice
  before `session.updated`. A test now covers that exact sequence.
- **Noted, not changed:** `queue_wait_ms` starts after the grant is minted, so the recycle
  number slightly under-counts hang-up → request by one grant round trip.

Gates after the fixes: `go test -race ./apps/fixtures/r7-client/` ok; validation 567 passed,
7 skipped; localstack 190 passed; ruff is clean on the changed code apart from lines that were
already too long before this session.

## 4. Phase 2 direct arm (built offline)

- **Load client (`pkg/loadtest`):** `stream_timing` on an http_stream probe records each
  session's TTFT and SSE data events per second.
  - TTFT runs from the admitted attempt's request send to the first matched chunk. On the
    platform arm that includes gateway admission inside the request; there is no separate
    upgrade.
  - SSE events are counted across chunk boundaries; `[DONE]` and comment lines are skipped.
  - `direct_stream_url` runs the same schedule against the raw container: no credential, no
    session header, and pairs by index (`CompareDirectStream`, `report.direct_stream`).
  - Same validation as the WebSocket arm: https to any host, or http only to numeric loopback.
- **Raw vLLM (`raw_vllm.py`, `raw_container.py --mode vllm --bake <dir>`):**
  - Boots one L40S from the pre-pull bake image (driver, Docker, the vLLM runtime).
  - Downloads the Qwen weights at the pinned revision and checks each file's size and SHA-256
    against the frozen model manifest.
  - Runs the platform's exact LLM command, shared via `llm_fixture.py` (the regenerated
    platform spec is byte-identical), plus the vLLM TLS flags on port 8765, so the in-region
    client admission is unchanged.
  - Files the container reads live under world-readable `/srv/raw-llm`, because the worker's
    Docker remaps user namespaces.
  - The generated download script was run locally against a test HTTP server: valid files are
    written 0644; a hash mismatch and an oversize file are refused. Both generated shell
    commands pass `bash -n`.
- **Workloads (`gpu_workers.py`):**
  - `bench-llm`: a warm replica (`reuse`), n=100, a greedy 128-token streamed completion with
    `ignore_eos`. Per arm it reports TTFT (direct, proxied, per-quantile overhead, paired
    deltas) and tokens/s. Any answer that is not 128 events is refused.
  - `bench-llm-recycle`: `restart_after_session`, closed loop, n=30, which is the
    weights-present cold start. It shares `recycle_lane` with `bench-recycle`.
- **Launcher lanes:** `phase1` (echo overhead + recycle, wss echo raw container) and `phase2`
  (`bench-llm`, `bench-recycle`, `bench-llm-recycle`, https vLLM raw container).
  `--lane/--bake/--nebius-template` at freeze; the template is now pinned into the plan's sources.
- **Gates:**
  - Go: `go test -race` on `pkg/loadtest`, the r7-client fixture and `cmd/sema-app` all pass;
    golangci-lint reports 0 issues on `pkg/loadtest`; the real packages build. (`go build ./...`
    also trips on `dist/bench-load-client-20261127/src`, an old provenance copy that is not a
    package.)
  - Python: validation 590 passed, 7 skipped; localstack 198 passed.

## Second code review (direct arm) and fixes

Verdict before the fixes: 0 critical, 1 high, 5 medium, 3 low. All were fixed and re-tested.

- **HIGH:** `--client-up` still required a `wss://` raw endpoint, so Phase 2 could not stage the
  client. It now applies the lane's scheme (`check_raw_endpoint`); phase 1 is `wss://` only.
- **Token-rate bias:** events coalesced into the first read share one timestamp and were
  counted as free tokens, and this differs per arm (a proxy coalesces more). The rate now
  excludes the first read's events, and `stream_span_ms` is recorded.
- **Container profile:** the raw arm now matches the platform app container
  (`pkg/agent/container_profile.go`, `app_replica.go`): `--init`, `no-new-privileges`, the same
  five dropped capabilities, and the one-slot default limits. The CPU, memory, PID and shm
  values are computed on the raw VM from its own `docker info`, with the formula of
  `cmd/sema-app/container_limits.go`. No `--slot-*` flags are set on bench workers.
  `LIMITS_PY` is tested on two host sizes.
- **Warm-up and slack:** `bench-llm` runs 120 sessions per arm and ignores the first 10
  (first-request init, prefix cache). The other 110 leave slack over n ≥ 100. Paired TTFT
  deltas are recomputed over the measured indices only.
- **Token-count assumption:** the raw start now ends with a smoke check. It sends the exact
  bench request (`llm_fixture.BENCH_REQUEST`, also used by `gpu_workers.llm_probe`) and requires
  exactly 129 `data:` events (128 tokens plus `[DONE]`) before any lane spends on it.
- **Low:**
  - The health loop fails fast when the container stops and bounds each probe (`curl -m 5`).
  - The direct stream comparison refuses a profile and pairs first attempts only.
  - A comment explains the deliberately world-readable throwaway TLS key.
- **Check:** the generated start script was run with stub `sudo`, `docker`, `curl` and
  `openssl`. A healthy container ran with platform limits (`--cpus 7.75 --memory 32256m` for
  8 CPUs and 32 GiB) and 129 events, exit 0. A dead container exited 1 on the first poll, with
  its logs. A 100-token stream exited 1.
- **Gates:** `go test -race` passes for `pkg/loadtest` and `cmd/sema-app`; golangci-lint reports
  0 issues; validation 594 passed, 7 skipped; localstack 199 passed.

## Still to build before the Phase 2 paid run

1. ~~Direct HTTP arm~~, ~~raw vLLM~~, ~~bench-llm / bench-llm-recycle~~: built (section 4).
2. ~~A second code review of section 4~~: done, all findings fixed (see above).
3. Paid sequence, each step needs your approval:
   1. The L40S pre-pull bake (`prepull_images`: vLLM + Speaches, 120 GiB).
   2. A 120 GiB worker template.
   3. The raw vLLM container (`--mode vllm --bake`).
   4. Freeze a `phase2` campaign.
   5. A reviewer pass and a delta list against run-bench-7.
   6. One launch.
4. Per-session gateway upstream-dial and first-response logging for the bimodal 30 ms step.
5. Rebuild the in-region load client from current sources: it must carry `stream_timing`
   and `direct_stream_url`.
