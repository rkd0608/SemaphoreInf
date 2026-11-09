# S3 Moshi attempt 2 — PASS (2026-11-08)

The corrected second and final approved attempt **passes the second-stack/full-duplex technical
proof**. Kyutai Moshi's unmodified PyTorch/aiohttp stack ran on one H100 80GB through the deploy
API, contained agent and unchanged durable WebSocket gateway. Both sessions received decoded
non-silent audio while the probe was still sending input. This supersedes attempt 1's failure
for the corrected probe only; the failed report remains retained.

[Original successful report](gpu-s3-moshi-20261108b.json), bound to
[proposal b](s3-moshi-plan-20261108b.json), records:

| Check | Observed result |
|---|---|
| Run / reservation | `600a5d3bf8724019a08145434b5f64a6` / `77f37889f0c2446592916cc800957bb2` |
| Container | `sb-m2c5XT3gnchw5TjHNeLUyR` |
| App spec digest | `4ed343a0421dd9f260a96eec1144b1f6e6b7be99defea2c8751b6d5748c3bec9` |
| Each session | Handshake; 250 input frames; audio overlaps input; 54,446 output Opus bytes |
| Each decoded output | 956,160 PCM bytes; peak PCM16 12,473 (non-silent) |
| Fresh session generations | `1,2`; generation 3 became ready after the second close |
| Restarts | Automatic restart after each session; agent GPU idle-baseline guards passed |
| Usage | Exactly 2 sessions, 0.7014726333333334 session-minutes |
| Retirement | App deleted, no open sessions, model listener stopped |
| Inner cleanup | Confirmed by job |
| Outer cleanup | Alive before explicit termination; launcher confirmed terminal status |

A separate read-only provider poll independently confirmed terminal exit **137**. All owned
resources are resolved. A temporary Modal status-connection error occurred while waiting for the
job; read-only monitoring showed the existing sandbox still running. No replacement or retry was
created. The original job returned exit 0 and its run/spec/container-bound report passed.

Read-only diagnostics observed H100 80GB hardware, 4 MiB before load and 17,745 MiB during audio
processing. These are snapshots, not a performance benchmark. The final report confirms the
agent's GPU-baseline release guard; it does not retain numeric per-restart memory samples.

## Meaning and limits

This technical proof closes the second-stack check folded from S1 into S3 and completes the
bounded B5 black-box serving proof alongside Qwen. Moshi has its own PyTorch server and native
Opus WebSocket protocol, independent of Qwen/vLLM-Omni. No model-specific platform code or engine
patch was added. The only model-facing correction was the validation client's sphn API use,
proved on CPU before this attempt.

The stimulus is a synthetic tone, not a conversation quality or intelligibility benchmark. The
duplex result means output Opus audio arrived during ongoing input and decoded output was
non-silent. It does not establish human playback, application quality, latency/SLOs, multi-node
operations, GPU autoscaling, private-registry pulling for Moshi or production qualification.
The control plane shares the sandbox for this proof. The upstream Dockerfile's base,
dependencies and weights remain mutable; the context is pinned, not a reproducible registry
digest. Prior Qwen and CPU evidence retain their own scope.

**S3 remains active:** independent outsider onboarding from the quickstart is not completed by
an agent-authored harness run. S4 does not start until that remaining S3 proof exists. No additional
GPU attempt is authorized by this success.

## Budget

The user explicitly approved this corrected run with “ok continue” in reply to the second-attempt
proposal. Its single-use authorization is now consumed. Additional reserved sandbox compute:
**$10**. Cumulative reserved compute: **$212.809999**, not actual billed spend; image-build charges
remain unverified. Credentials were used only in process environments and are absent from project
artifacts. No code changed during or after the successful allocation.
