# Plan 24a: what LiveKit and Pipecat teach us (study for plan 24)

Status: **study only** (2026-11-27). No code was copied or run. Sources were read at these
shallow-clone commits:

| Repository | Commit | License |
| --- | --- | --- |
| `livekit/livekit` (server, Go) | `e3aeda5` | Apache-2.0 |
| `livekit/agents` (Python) | `d49f126` | Apache-2.0 |
| `livekit/protocol` | `245a596` | Apache-2.0 |
| `pipecat-ai/pipecat` | `fed424b` | BSD-2-Clause |

We borrow ideas, not code. If code is ever ported, keep the license notice and attribution.

## 1. Bottom line

LiveKit keeps **only signature checks, in-memory state and one existing connection** on its
join path. Exact accounting and the database live elsewhere. Our session path does the
opposite: Postgres transactions plus a cross-region call back to the control plane on every
session. That is the whole ~62 ms.

The useful lessons, in priority order:

1. **Workers verify a signed ticket locally instead of calling back** (plan 24 A2).
2. **Keep one long-lived connection per worker and send work over it** instead of dialing per
   session (plan 24 A3).
3. **Let the worker do the admitting, from its own local state**, and keep the database for
   accounting off the critical path (plan 24 A4).
4. **Keep a warm template, and give each session a fresh instance made from it** (plan 24
   B4/B5). LiveKit does this for CPU processes with a forkserver. Our GPU version is
   checkpoint/restore.
5. **Measure the dispatch timeline per session, and whether it hit a warm instance** (plan 24
   A1).

Pipecat is mainly useful as a **realistic customer app** for benchmarks, and for **latency
metric naming**.

## 2. Findings, mapped to plan 24

### 2.1 Authorization at the node: verify locally (A2)

- `livekit/pkg/service/auth.go` (`APIKeyAuthMiddleware.ServeHTTP`) parses a JWT, looks up the
  API secret in memory and verifies the HMAC. There is **no call to a central service**.
- The only lookup on the path is a **revocation check**
  (`tokenRevocationStore.IsRoomParticipantRevoked`). It is keyed by participant and room,
  only revoked entries are stored, and they expire after token TTL + 70 s
  (`revoketokenclient.go`). If the store errors, LiveKit fails closed with 503.
- For agents, the server mints the job's token (`protoagent.BuildAgentToken`) and sends it with
  the assignment (`pkg/agent/worker.go` AssignJob).

**What to adopt.** After admission, the gateway signs a short-lived **upstream ticket** that
binds session ID, replica, generation, worker epoch identity and an expiry of a few seconds.
The worker ingress verifies it locally with a key it gets at enrollment (or the control-plane
public key). That replaces the per-request `Serving` → `Replicas` RPC
(`cmd/sema-app/prepared_worker.go:168`).

Revocation is mostly free for us. A replica that stops serving changes its generation, and the
agent knows that locally. So the ingress rejects any ticket for a generation it isn't running,
with no lookup at all. That is a stronger local check than LiveKit's, because the worker owns
the generation fact. The ADR must cover:
- key rotation per worker epoch;
- clock skew, since expiry should allow some leeway (LiveKit uses 1 min);
- replay: the ticket is single-use per session, and the ingress tracks recently seen session
  IDs until the ticket expires.

### 2.2 Persistent connection per worker (A3)

- An agent worker dials out once and keeps a WebSocket to the server. Job offers
  (`AvailabilityRequest`), answers and assignments all travel over it
  (`pkg/agent/worker.go`, `AssignJobTimeout` 10 s). No job pays for connection setup.
- Media nodes are likewise long-lived peers of the routing layer (`pkg/routing/redisrouter.go`
  keeps node keepalives and stats).

**What to adopt.** Our gateway → worker hop creates a new mTLS `http.Transport` per session
and closes it. The direct equivalent of LiveKit's design is a pooled transport per worker
identity with pre-warmed idle connections (plan 24 A3).

A bigger step is a multiplexed long-lived connection (HTTP/2 or a stream multiplexer) per
gateway–worker pair, with each session as a stream. That removes handshakes entirely, but it
changes the WebSocket upgrade path and how worker ingress isolates sessions. Do the pooled
version first and measure.

### 2.3 Admission: local and soft first, exact accounting off the path (A4)

- A room join (`pkg/service/rtcservice.go` startConnection → `roomallocator.go`
  SelectRoomNode → `redisrouter.go`) reads the room → node mapping, checks the node against
  configured limits using **stats the node published periodically** (`selector.LimitsReached`),
  and writes the mapping on first use. That's a handful of Redis operations and no
  transaction. Limits are soft and eventually consistent.
- For agents, the **worker** decides availability: the server offers a job, the worker answers
  from its own load (`load_threshold` 0.7 by default, CPU moving average, `_reserved_slots`
  for jobs it said yes to but hasn't launched).

**What to adopt, carefully.** We can't copy soft limits. A GPU slot is exclusive and metering
must be exact, so our Postgres `held` counter exists for a reason. Two options keep exactness
and move the cost:

- **(a) One round trip.** Do grant redemption, slot reservation and session insert in a single
  statement (a CTE or SQL function). Cache the app spec per revision in memory. Make
  `RemoveWaiter` asynchronous. Low risk; plan 24 A4 as written.
- **(b) Slot leases held by the gateway (new idea, needs an ADR).** Each gateway leases a small
  block of slots per replica from Postgres ahead of time (an epoch-fenced lease with expiry,
  like our membership leases). It then admits from memory and writes the session record to
  the database asynchronously, before the first byte reaches the app. Exactness holds because
  a slot belongs to exactly one gateway until its lease is released.

  Costs:
  - more complex failover, since an expired lease must reconcile its sessions;
  - slots that sit idle in one gateway's block while another gateway refuses.

  Consider it only if (a) doesn't reach under 5 ms.

### 2.4 Warm template, fresh instance per session (B4/B5)

- `livekit/agents` keeps `num_idle_processes` warm processes, by default min(CPUs, 4)
  (`worker.py`, `ipc/proc_pool.py`). A job takes one from the queue and the pool replenishes
  in the background. Every job gets a **fresh process**, and processes are not reused across
  jobs.
- On Linux the processes come from a **forkserver**. Imports, a cached SSL context and model
  weights are loaded once (`ipc/_preload.py`). `gc.freeze()` keeps the inherited pages shared
  copy-on-write (`ipc/_preload_freeze.py`). Without it, that warm-up would be a
  "100-500 ms stall at session start".
- Heavy models that every job needs can run in a **shared long-lived inference process**
  (`ipc/inference_executor.py`, `inference_proc_executor.py`). Only per-session state lives in
  the per-job process.
- The worker caps how many warm processes it keeps by remaining load
  (`set_target_idle_processes(available_job)`). It records per job whether a warm process was
  used (`launched_warm`) and the job timeline (`AcceptedAt`, `AssignedAt`, `launched_at`).

**What to adopt.**
- **B4 is confirmed in production.** Recycle happens off the admission path, with warm spares
  sized by remaining capacity. Report the **warm-hit rate** alongside recycle time.
- **B5 is the GPU form of the same idea.** You can't fork a CUDA context, so the "warm
  template" for a GPU container is a checkpoint image, restored per session. LiveKit gives no
  GPU evidence. Feasibility stays an open question for the spike.
- **The shared inference process raises a question about our isolation model.** LiveKit keeps
  model state shared and makes only session state fresh. For a black-box container we can't
  split the app ourselves. We *could* offer it as an opt-in tier: the app declares a model
  sidecar that survives recycles and a session process that doesn't. For vLLM that would make
  recycle about one process start instead of an engine boot. This needs a product decision,
  and it fits ADR-056's opt-in deeper-integration tier.

### 2.5 Timing (A1)

LiveKit's job state carries per-attempt `StartedAt` / `AcceptedAt` / `AssignedAt`, and the agents
pool records `launched_warm` plus launch time. That supports plan 24 A1: every session gets a
recorded timeline of its setup stages, plus a warm/cold flag.

## 3. Pipecat

- It's an in-app pipeline framework. The hosted platform (Pipecat Cloud) isn't in this repo,
  so it says little about orchestration.
- **As a benchmark app it is valuable.** Its services include local Whisper, Kokoro/Piper TTS,
  Ollama and OpenAI-compatible LLM endpoints (vLLM), plus WebSocket and WebRTC transports. One
  container running Whisper → Qwen on vLLM → Kokoro is the plan-23 "Alice" voice assistant as a
  true black box. It would exercise long sessions, GPU memory from three models and realistic
  recycle cost. Better for Phase 3 saturation and economics than echo or a single LLM.
- **Metric naming to copy.** `pipecat/metrics/metrics.py` separates TTFB from TTFA
  (TTFB + leading silence), and TTFAT (TTFB + thinking time). It reports each with its
  breakdown and warns not to aggregate a figure with the breakdown it mirrors. Name the A1
  setup timeline the same way: each stage plus the total it adds up to, never summed twice.

## 4. Changes to plan 24

| Plan 24 item | Change from this study |
| --- | --- |
| A1 | Add a warm/cold flag and a per-stage timeline modelled on LiveKit's job state. Use Pipecat-style names: total plus breakdown. |
| A2 | [ADR-117](../adr/0117-worker-local-serving-check.md) (proposed 2026-11-27) chooses a worker-local serving set instead. While the gateway is both the admitter and the mTLS principal, a gateway-signed ticket adds no authority; revisit if admission moves out of the gateway (A5). |
| A3 | Pooled per-identity transport first. A long-lived multiplexed connection is the follow-up if handshakes still show. |
| A4 | Option (a) one round trip first. Option (b) gateway-held slot leases only if (a) misses under 5 ms. |
| B4 | Warm spares sized by remaining capacity. Report the warm-hit rate. |
| B5 | Unchanged, a GPU spike. New opt-in alternative to consider: a model sidecar that survives recycles. |
| Phase 3 | Use a self-hosted Pipecat voice app (Whisper + vLLM + Kokoro) as the realistic workload. |
