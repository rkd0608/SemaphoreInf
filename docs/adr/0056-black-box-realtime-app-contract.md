# ADR-056 — Black-box realtime app contract (base tier)

Status: **Accepted** (2026-11-07, user decision).

## Context

The platform was built to understand each model's internals: engine patches, state capture, a
model-specific release census. On MiniCPM-o that produced real proofs, but every fix exposed the next
model-specific problem, and a second model would need the same depth of work. The user's requirement:

> "if a customer brings a model that is a real time model be it realtime voice ai model, realtime
> world model or anything, they should be able to spin it up through our platform and not worry
> about it at all" — think in terms of how Modal solved it: it does not ask what kind of model you have.

## Decision

1. **The base contract is a black-box container.** A customer declares an **app spec**:
   - the container image (pinned by digest) and start command;
   - the listening port and protocol: WebSocket, WebRTC signalling or HTTP streaming;
   - a health check;
   - GPU type and count per replica;
   - sessions per replica (default 1, which is dedicated);
   - an idle timeout and a recycle policy.

   Nothing else is required: no engine, architecture or protocol of ours.
2. **The platform provides realtime session infrastructure around the box.**
   - It admits each client session and pins it to one replica for its lifetime.
   - It enforces the declared capacity and keeps warm replicas.
   - It proxies bytes without interpreting them, detects session end and recycles the replica (a
     restart, with the GPU confirmed back at its idle baseline, by default).
   - It meters session-minutes and scales on session demand.
3. **Deeper integration is opt-in, never a gate.** Our session protocol, the playback ledger,
   pause/resume, state checkpoints and measured packing profiles unlock better economics (Gates B
   and C). Existing engine work, including MiniCPM-o state capture and native release, belongs to
   that tier.
4. **No model names, engines or protocols in base-tier platform code.**

## Consequences

**Reused.**
- Control-plane sessions, admission, placement, leases and fencing.
- Agent supervision.
- The process-restart release with a GPU-baseline check (plan 10, M2). It applies to any container
  unchanged.
- Metering.

**Changed.**
- The gateway gains a **pass-through** mode: raw WebSocket or HTTP-stream bytes, with session
  accounting only. The protobuf runner becomes the opt-in path.
- The agent runs containers rather than `vllm serve`.
- The model package (plan 10, M1) remains as the opt-in tier's descriptor. The app spec is the base.

**Gates.** Gate D ("second model in under 5 engineer-days") becomes measurable as "an unseen model
onboarded by writing only an app spec". The MiniCPM-o Gate A work stays paused.

**Not claimed.** Black-box hosting alone is not the moat ([product vision](../context/PRODUCT_VISION.md));
the session-economics tiers are. Multi-tenant isolation, private image registries and regional
placement are required product work, not delivered by this decision.

**Supersedes in part.**
- The vision's "qualified execution classes" framing, now limited to the opt-in tier.
- The rule that "no measured profile means rejection" for black-box apps, which use their declared
  capacity instead.
