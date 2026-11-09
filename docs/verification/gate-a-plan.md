# Gate A plan: one continuous 3,600 s native session (2026-11-07)

Status: **tooling built on CPU (2026-11-07), no run yet.** See "Built" at the end. Each paid run below
needs the user's go-ahead, its own single-claim `campaign_*_authorization`, `active_resources`
registration and a report to the user before the next step.

## What Gate A must show

From the [run contract](wave2-run-contract.md), on the frozen exact-H100 profile (`9ac5b4db…`) and the
current candidate (v0.55, native release proved for one short session in
[gpu-native-release-20261107f.json](gpu-native-release-20261107f.json)):

| Criterion | Bound |
|---|---|
| One native session, same engine session identity throughout | ≥ 3,600 s wall clock; no hidden restart, stitched sessions or retries |
| Paced input | max input gap ≤ 2.5 s (1 s speech/silence chunks on a 30 s cycle) |
| Recurring useful output | max output gap ≤ 90 s |
| Stable memory | device samples ≤ 10 s apart; ≤ 2 GiB growth after a 300 s warmup; no near-limit host RAM |
| Complete telemetry | final report with the full sample series, even if the stream to the launcher breaks |
| Confirmed native release | the v0.55 independent all-stage + frontend census passes at close |

It does not show: slot reuse (separate verdict below), Gate B density, latency SLOs, acoustic
quality, persistent private context, or production qualification.

## Why long sessions should work on this profile

The Stage0 Thinker runs a **sliding duplex window** (96 prefix tokens + 6,000 window tokens, rebuilt at
an 8,000-token high-water mark; `minicpmo_4_5_omni.py:191–219`), so its context stays bounded within
`max_model_len` 40,960. The rebuild path (`omni_ar_scheduler.py`, streaming prompt replacement) only
runs once the window fills, so a short session never exercises it. That is the main new risk, and
the fail-fast run is sized to hit it several times.

## The earlier 1,383 s stop (attempt 6, 2026-11-04)

Facts from [gpu-attempt-06.md](gpu-attempt-06.md) and its diagnostics:

- That run used the **stock pinned engine**, not our patches or frozen profile.
- Engine healthy after 339 s; soak reached 1,383 s (439 audio chunks) with no early-stop failure.
- The container ran 1,930.7 s against a configured 4,800 s lifetime, so it was **not** the lifetime.
- The launcher received `ConflictError: Modal Sandbox is shutting down`, so the shutdown began
  **before** the launcher's own cleanup.
- Retained status: `GENERIC_STATUS_TERMINATED`, "Container terminated due to user termination
  request", exit 137, read only after cleanup.
- Modal's idle timeout counts a running `exec` as activity
  ([sandbox docs](https://modal.com/docs/guide/sandboxes#timeouts)), and the soak `exec` was running,
  so the 60 s idle timeout is unlikely.
- An extra JSONL recorder was stopped manually mid-run; the soak continued afterwards.

**Unresolved.** Not supported by the evidence: lifetime, idle timeout, a proven OOM. Remaining
candidates: an external stop (dashboard/CLI or a side action), a provider-side termination reported
as a user request, or something on the launcher host. Local tests cannot settle this, so the plan
adds instrumentation that distinguishes these candidates rather than claiming a fix.

## Work before any paid run (CPU only, no spend)

1. **`continuous_session` scenario on the checkpoint path.** Reuse `probe.continuous_soak` and
   `qualification.SoakEvidence` (bounds above) against the patched server and frozen deploy profile,
   with a duration parameter (900 or 3,600), mandatory native release at the end and the existing
   GPU and cgroup host-RAM samplers. The old `run.py`/`job.py` soak path starts the stock engine and
   cannot carry Gate A.
2. **Telemetry that survives a broken stream.** The probe writes a rolling progress file in the
   container cache every 60 s, and the launcher retrieves it on any failure, as attempt-6's local
   hardening did for `run.py`.
3. **Shutdown diagnosis built into the launcher.** Before any cleanup, record the sandbox `poll()`
   result, the provider task status/result and the last progress checkpoint. Then record cleanup
   separately. Today `checkpoint.py` terminates without capturing provider status first.
4. **Lifetimes sized to the run.** GPU sandbox lifetime = startup (≤ 600 s) + duration + release and
   report (≤ 480 s) + exec margin (60 s): **2,100 s** for 900 s, **4,800 s** for 3,600 s; exec timeouts aligned;
   no side execs or recorders during the run.
5. **Launcher host.** Keep this Mac awake for the whole run and launch from one process; do not use
   it for anything else that could interrupt the stream.
6. **Window observability.** Count duplex window rebuilds in the report (from an existing
   engine-side counter or log line, value-free), so the fail-fast run proves it slid.
7. **Slot reuse verdict.** After release passes, open one short second session (≤ 120 s, real
   output) in the same allocation and release it. This is reported separately and never changes the
   Gate A verdict.
8. CPU tests for the scenario, limits, envelopes and failure paths, plus an in-image canary for the
   scenario wiring; both required before a GPU is allocated.

## Paid runs (each single-claim, no retries)

| Run | What | GPU lifetime | Envelope (Modal list rates: $1.50/h CPU, $7/h GPU) |
|---|---|---|---|
| R1 fail-fast | 900 s continuous session, release, slot reuse | 2,100 s | **$4.18** (CPU $0.10 + GPU $4.08) |
| R2 Gate A | 3,600 s continuous session, release, slot reuse | 4,800 s | **$9.43** (CPU $0.10 + GPU $9.33) |

Cumulative reservations would go from **$128.68** to about **$132.86** after R1 and **$142.29** after R2
(envelopes, not billed spend).

**Stop rules.**

- If R1 fails, diagnose on CPU and report; no R2 until it passes.
- If R2 stops externally again, the new pre-cleanup status record is the evidence. Report it before
  any rerun; never retry blindly.
- A pass is reported with the full sample series and its bounds, never rounded up to "persistent
  sessions work" beyond one hour on this profile.

## Size

Steps 1–8 are roughly one to two focused days of CPU work, mostly reuse of existing probe, evidence
and launcher code. R1 then takes about 30 minutes of wall time, and R2 about 85 minutes.

## Built (2026-11-07, CPU only)

- `infra/validation/checkpoint_continuous.py`: runs `probe.continuous_soak` on the patched frozen
  profile for `continuous_fail_fast` (900 s) or `continuous_hour` (3,600 s), writes a bounded
  progress file atomically every 60 s, judges Gate A (bounded session **and** native release), then
  runs the separate slot-reuse session only if release passed. `self_check()` is its in-image canary.
- `probe.continuous_soak` takes an optional progress callback; default behaviour is unchanged.
- `checkpoint_job.py`: dispatches the two scenarios with a 600 s startup bound and a 480 s tail,
  counts window reanchors from the engine log, attaches the last progress on failure, and runs
  the continuous canary (self-check plus the installed reanchor log line) on CPU in the image.
- `checkpoint.py`: `--continuous-fail-fast` / `--continuous-hour` plans (mandatory release
  required), limits `(240 s, 2,100 s, $4.183333)` and `(240 s, 4,800 s, $9.433333)`, the continuous
  canary required before GPU (the settlement canary only for settling scenarios), provider
  `poll()` recorded **before** every cleanup, and the progress file read back when the stream breaks.
- Engine patch **0057** (v0.56): one value-free INFO line per applied Stage-0 window compaction
  (`count`, `delta`). No behaviour change. 57 patches / 64 files reproduce; profile unchanged.
- Tests: `infra/validation/tests/test_continuous_session.py` (20) and
  `infra/engine/tests/test_window_reanchor_log.py` (1, fails on v0.55). Full suites: **1,569**
  engine CPU and **294** validation pass.

## R1 attempts (2026-11-07): both stopped before any GPU allocation

| Report | What happened | Fix |
|---|---|---|
| [r1](gpu-gate-a-20261107-r1.json) | CPU job wrote no report: the new `checkpoint_continuous.py` was not in the launcher's `HARNESS` upload list, so the job could not import it. | Added to `HARNESS`, plus a test that every validation module the job imports is uploaded (fails on the old list); the shipped bundle alone imports the job. |
| [r1b](gpu-gate-a-20261107-r1b.json) | The installed CPU canary exited non-zero. Only the last 4,000 characters of stderr were kept, and they were faulthandler's periodic slow-import stack dumps, so the cause is not recorded. Suspected: the new canary step imported `window_kv` through the heavy `duplex` package. | The canary now reads the installed `window_kv.py` text instead of importing it; failures record the exit code and stderr with the periodic dumps removed. |

Both CPU sandboxes terminated (provider `poll()` before cleanup: running) and no H100 was used. Each
claim keeps its $4.183333 reservation by the ledger's conservative rule, so cumulative reservations are
**$137.043333**, though only two short CPU containers ran. 298 validation checks pass. A third R1
claim waits for the user's go-ahead.

## Correctness review before any further claim (2026-11-07)

At the user's request, I reviewed the Gate A path end to end before spending again.

**Found and fixed**

- **The R1b canary failure, reproduced.** The installed CPU canary runs in a subprocess whose
  `PYTHONPATH` was only the bundle root. The new Gate A module imports the session driver, which
  needs our `semaphore` packages; in the image those exist only in the bundle (`runner/src`,
  `protocol/python`, `adapters/src`). Locally the validation venv has them installed in editable
  mode, which hid the failure. Mimicking the image (`-S`, third-party site-packages without `.pth`
  files) reproduces `No module named 'semaphore'` with the old path and imports cleanly with the
  job's own source paths. The canary subprocess now uses the same `SOURCE_PATHS` as the GPU phase.
  A permanent test performs that image-like import both ways.
- **Telemetry could fail the session.** The progress file lived on the shared `/cache` volume (a
  rename there was unproven), and a write error would have escaped into the session loop. It now
  lives on container-local `/tmp`, and every write is best-effort: failures are counted in the
  progress data and never reach the session.

**Checked and found correct**

- The engine accepts the session config the soak changes (`listen_only` is the default overlap
  policy; `temperature` is parsed). Prepare writes `/cache/qualification-input.pcm`; the reference
  voice comes from the model assets.
- The job process imports cleanly under image-like conditions (it inserts its own source paths).
- Time bounds nest: session + 420 s inside the job's session + 480 s, inside the exec's lifetime − 60 s.
- **Rehearsal:** 900 simulated seconds through the real `continuous_soak` loop with a fake engine
  wire passes. One session, input every second, ≥ 90 memory samples, about 15 progress writes with
  the latest on disk, release, then the slot-reuse session.

**Known workload risk (not a code defect).** The soak repeats the same pinned question every 30 s.
Earlier Wave-2 work found that an identical repeat of an *unanswered* question can go unanswered.
Attempt 6 nonetheless produced recurring audio for 23 minutes with this exact workload. R1's 90 s
output-gap bound is the check for it.

**New: CPU-only rehearsal (`--cpu-rehearsal`).** Runs just the prepare phase and every installed
canary in the exact image, reserving only the CPU envelope ($0.10, `gpu: false`). It never touches a
GPU claim. This is the only way to prove the image-dependent parts before booking an H100.

305 validation checks pass; engine sources are unchanged since patch 0057.

## R1 result (third claim, 2026-11-07): FAIL at 483 s on input cadence; release and reuse pass

[gpu-gate-a-20261107-r1c.json](gpu-gate-a-20261107-r1c.json). All five installed canaries passed;
engine ready in 211 s.

| Check | Result |
|---|---|
| Continuous session (900 s) | **Fail at 482.8 s**: `input_cadence_gap`, max input gap 7.449 s (limit 2.5 s) |
| Recurring output | 141 audio chunks; max output gap 25.9 s (limit 90 s) |
| Memory | 54,073 MiB at start, 59,859 by 300 s (warmup), 59,881 at end: flat after warmup |
| Native release at close | **Pass** |
| Slot reuse | **Pass** (second session: real audio, its own native release) |
| Window reanchors | 0 in 483 s |
| Cleanup | both sandboxes terminated (provider `poll()` before cleanup: running); H100 back to 4 MiB |

**Main finding: answers take longer to finish turn by turn within one session.** The engine's per-turn
timing (question every 30 s; see the correction in the diagnosis below; these are wall times
including waiting, not compute):

| Turn (one per ~30 s) | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | 10 | 11 | 12 | 13 | 14 | 15 | 16 |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| Talker (stage 1) s | 2.51 | 2.52 | 3.18 | 2.95 | 3.44 | 3.07 | 3.36 | 2.79 | 4.89 | 3.66 | 6.64 | 7.27 | 8.12 | 8.63 | 12.21 | 15.02 |
| Thinker (stage 0) s | 2.26 | 2.21 | 2.42 | 2.58 | 2.65 | 2.48 | 2.45 | 2.70 | 2.87 | 2.88 | 3.50 | 3.12 | 3.32 | 3.81 | 3.76 | 3.89 |

A fresh session on the same engine afterwards took 1.0 s in stage 1, so the growth is
per-session, not device or process degradation. At this rate the Talker would overrun the 30 s
question cycle within minutes, so a 3,600 s run cannot pass as things stand. The 7.4 s input stall
coincides with 10–15 s turns; whether the client loop or the engine's append path blocked is not
yet established. Not diagnosed yet; no patch applied. Cumulative reservations **$141.226666**, not
billed spend.

## R1 slowdown: CPU and log diagnosis (2026-11-07, no fix applied)

**Correction.** The per-stage numbers in `[OmniTiming]` are **wall time since that stage's request was
submitted or bound** (`stage_pool.build_stage_metrics`: `now - submit_ts`), not compute. In duplex,
every input append resets stage 0's submit time (`duplex_orchestrator.py:809`), and stage 1's clock
starts when the turn's stage-1 request is bound at prewarm (`duplex_orchestrator.py:237`;
`orchestrator._prewarm_async_chunk_stages`). So "the Talker computes more slowly each turn" is not
established; turn 16's stage-1 time (15.0 s) even exceeds its end-to-end total (9.5 s).

**What the data does establish.**
- Output per turn was constant: audio deltas arrived at ~17.5 per minute, ~1 s each (134,400 bytes
  per 3 chunks at 24 kHz), so about 8.8 s of audio per turn throughout. Answers did not get longer.
- The time from the end of the question to the end of the answer (`total`) rose from 3.4 s to ~10 s.
  The pipeline's output throughput per turn therefore fell about threefold within one session.
- Most of the growth appears at stage 1: the stage-1 finish moved out by ~12.5 s over 16 turns, while
  the Thinker's finish (stage 0, since the last append) moved out by ~1.6 s.
- A fresh session afterwards was fast, so the cause accumulates per session.

**Ruled out from source.**
- Talker repetition penalty: scores a fixed 16-code window.
- Talker prompt and KV across turns: replaced at each native assistant turn start (`replace_streaming_prompt`).
- Code2Wav flow caches: trimmed to `prompt_len + 100` frames.
- Code2Wav HiFT caches: keep only the last `mel_cache_len` / `source_cache_len`.
- Stage-0 audio-encoder KV: resets at the encoder's 1,500 positions; no reset warning was logged.
- Heard-history calibration: no calibration lines in the full log.

**Full engine log.** Read from the shared cache volume (read-only, no container), kept as
[gpu-gate-a-20261107-r1c-engine.log](gpu-gate-a-20261107-r1c-engine.log). 338 lines; no warnings or
errors during the session; per-turn timing lines only.

**Not yet identified.** Which component's throughput fell (Talker decode per frame, back-pressure
from Code2Wav, Thinker condition delivery, or the API server's event loop), and whether the 7.4 s
input stall was the client loop or the engine's append path. The existing evidence cannot separate
these, because every stage timing is wall time that includes waiting on its neighbours.

**What would decide it (proposed, not built).** One instrumented short run with value-free counters:
- Talker frames and mean decode-step time per turn.
- Code2Wav processing time per chunk.
- Thinker tokens per turn, context length and step time.
- The API server's event-loop lag.
- The client's per-append latency and per-response audio duration.

