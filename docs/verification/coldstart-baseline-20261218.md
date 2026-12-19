# Real H100 cold-start baseline, December 18, 2026

One fresh worker on stage reached admittable in **557.353 seconds (9m17s)**. The previous same-image Reality Quest run recorded **19m22s**, so this observation is about 52% shorter (2.09 times as fast). This is one sample against a historical run, not a controlled A/B or a latency distribution. The earlier ADR-150 estimate of 6–8 minutes was optimistic for this run.

| Phase | December 17 production | December 18 stage |
| --- | ---: | ---: |
| Machine provisioning through enrollment | 102 s | 147.059 s |
| Worker weights through verification | 287 s | 52.535 s |
| Image pull | 584 s | 292.444 s |
| Replica artifact verification | 14 s | 13.874 s |
| Container creation | 71 s | 3.484 s |
| Application startup | 103 s | 97.371 s |
| Gateway path probe | included in total | 0.256 s |
| Intent to admittable | 1162 s | 557.353 s |

Weights and image now overlap. Their start offsets are 149.247 and 149.332 seconds, respectively. Do not add their durations. The replica waited another 239.869 seconds for image pull after weights completed. The measured weight phase averages about 334 MB/s, compared with the earlier 61 MB/s. Container creation also improved substantially. Image pull remains the largest measured phase, followed by provisioning/enrollment and model initialization. Image download, extraction, CPU and filesystem costs are combined in this phase, so this observation alone does not identify the remaining image-pull limit.

## Exact scope

- Branch `codex/cold-start-diagnosis`, candidate `deb4a673471f-dirty`. Documentation changes account for the source dirty marker at build. The pre-existing root binary was preserved.
- Linux agent SHA-256 `3ee648f3c4673a84b5d62af7b0fdce565b2a253561cc8d14f8bd08cbd77739ae`, native CLI SHA-256 `fccb38bd1b6a067864d83292398d9fb93c8ceb64005ddc28860084b491583f1d`. Both independently checked against the release manifest after the wrapper failed at its final relative-path log statement.
- Stage was rebuilt and booted with explicit user approval. Terraform added 199 resources. Five service hosts and RDS are retained. No prod execution.
- One H100 SXM, preset `1gpu-16vcpu-200gb`, instance `computeinstance-e00q7c32cvwn3ax0k6`, allocation `stage-nebius-h100-d902afc1147b64ae`. Provider readback confirms 465 GiB `NETWORK_SSD_NON_REPLICATED`, managed encryption, source image `computeimage-e00q00k3ynmtj8rs8k`.
- Intent at 16:00:06.813589 UTC. Initial readiness at 16:09:23.910550 and admittable at 16:09:24.166563 UTC.
- App `reality-quest-vision`, revision `rev_efef98c4233e844a9330f2e28a734d9bfe033d551fe883f98228b13722b0d7ac`, organization `org_d7f79bf1bd5c6300bca60ce70a6dcc36eaa993573deefb0963873ecbfe6fc867`.
- Exact image digest `893ad97e9a16d0eacf0846746879a98bab2d0d72df2f0d90062522373b3583ea` matches the historical cu129/torchcodec fix. Artifact identity `18455e2446e5d674db768d672335de525cf3a5fa379f3dea87673716114c6c34`, 17,545,914,364 bytes imported. No warmup hook.

## Useful inference and probe limitation

The first probe was incorrectly invoked from the repository directory. CLI protocol selection defaults to WebSocket without an app project, despite a supplied HTTP body. The attempt at 16:09:25.372298 UTC failed with HTTP 503 after 120.601 seconds and the replica recycled. This was a measurement-script error. Initial ready/admittable milestones remain valid, but **clean first useful output from the initial process was not measured**.

The corrected probe ran from the app project using HTTP streaming after recycle, on generation 2 of the same worker. It sent a generated 32×32 red PNG and asked for its color. The model answered **Red**, the stream ended with `[DONE]`, and the command succeeded. At 16:11:44.011331 UTC, grant took 140 ms, first response bytes 606 ms, and stream completion 728 ms. These are first-byte timing and complete response timing after recycle, not an independently timed first nonempty semantic token or a cold-worker TTFT claim. Final readback found one ready replica, zero open sessions and no recent startup failures.

## Selected-path correction

The initial public import failed with `import_capacity_unavailable`, downloaded zero bytes, and logged `needed_bytes=4999831048`. Live `/tmp` was 4,099,837,952 bytes of tmpfs while root disk had about 83 GB free. Earlier preparation work moved its scratch to disk and later streamed its verification. Public import retained a separate one-file temporary staging path through `os.TempDir`.

API bootstrap now provides a private state directory `sema-artifact-import` with `TMPDIR=/var/lib/sema-artifact-import`. A matching systemd drop-in was applied on stage and the API restarted. The retry imported 17.55 GB in 476.874 seconds. This initial import and subsequent API verification precede worker intent and are excluded from 557.353 seconds. Fresh deploy users also experience these preparation costs.

The focused agent, artifact and Nebius-provider Go suites passed. The bootstrap renderer suite passed 19 tests including the new disk-scratch regression. No binary changes were needed for the scratch correction. The stage runtime uses a systemd drop-in while future bootstraps render the setting directly.

## Next bounded work

The measured priority is reducing the remaining 292-second image phase. Qualify preloaded engine layers on the worker image and retained-host cache hits. Capture download/extraction/CPU/I/O separately before selecting further image-path changes. Retained enrolled hosts can also remove the measured 147-second provisioning interval on cache hits. Even with those removed, this workload spent 97 seconds initializing, so process reuse or separately qualified snapshot restoration is needed for starts measured in seconds. No snapshot or retained-GPU speed claim is established here.

Stage and the H100 are intentionally left running under the user's keep instruction. No automatic teardown was performed.

## Evidence

Raw credential-free records are in [coldstart-baseline-20261218](coldstart-baseline-20261218/). The [preflight chronology](coldstart-baseline-preflight-20261218.md) records failures and recovery. Historical comparison comes from [the production run review](2026-12-17-prod-customer-run-review.md), [ADR-150](../adr/0150-cold-start-minutes.md) and [the exact image record](vllm-cu129-torchcodec-20261217.md).
