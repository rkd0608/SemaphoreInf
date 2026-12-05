# Plan 30: Semafore Runtime SDK (Rust core, Python first, TypeScript next)

Status: accepted by the user, 2026-12-04 ET. S0 (governance) is done with this document and
[ADR-125](../adr/0125-rust-core-for-semafore-runtime-sdk.md). S1 implementation has started under `sdk/`; see [S1 progress](#s1-progress).
It lifts the Plan 29 SDK-implementation deferral for S1 only. Hosted and GPU work keeps the existing
fresh-approval rule.

## Context

The platform already runs any realtime model as a black-box container (ADR-056). It handles grants, admission, resident reattach, playback accounting and usage. What developers still lack is a way to **build agents** on it. They need an agent that:
- perceives continuously;
- coordinates several models;
- runs fast and slow reasoning together;
- survives interruptions;
- manages context;
- executes tools safely.

Plan 29 D1–D5 (`docs/plan/29-agent-runtime-contract.md`) already drafted this runtime's semantics:
- the wire protocol (`runtime.hello`/`welcome`, `output.delta`/`invalidated` carrying `generation` and `context_version`);
- the task state machine and the action state machine;
- `command_id` dedupe and `attachment_epoch` fencing;
- media budgets and conformance cases.

Nothing is implemented yet: `sdk-py/` is an empty placeholder, there is no agent loop, no VAD and no tool calling, and there is no Rust. ADR-005 allows Rust only for three narrow platform triggers.

Plan 30 turns the D1–D5 contract into a product: **Semafore Runtime**. It is an open-source Rust kernel with Python bindings first and TypeScript later. It runs anywhere and gets extra capabilities when deployed on Semafore. Plan 30 also defines a bounded first build slice.

### User decisions (2026-12-04)
- **Where it runs:** anywhere (laptop, self-hosted, any cloud), with Semafore-only extras: grants, resident reattach, GPU placement, playback ledger.
- **Models in v1:** self-hosted on Semafore GPUs (vLLM-omni sidecar wire), hosted APIs, and bring-your-own Python model code.
- **API style:** a high-level `Agent` with handlers, on a Rust stream graph that supports concurrent streams, feedback loops, and dynamic task creation and cancellation. It is not a static DAG.
- **First demo:** a voice + vision assistant.
- **Repo:** a monorepo `sdk/` under Apache-2.0, split into its own repo later.
- **Naming:** `semafore` everywhere. `pip install semafore` and `import semafore`; Rust crates `semafore-*`; npm `@semafore/runtime` and `@semafore/client`. Name availability is checked in S0.

### Defaults (accepted with the plan; revisit with evidence)
- **One session per process by default.** This matches `sessions_per_replica: 1` and recycle. The kernel still supports many sessions per process, for CPU agents that use only hosted APIs.
- **Slow results may be spoken in a later generation** only after a dependency check passes, as D3 allows. Otherwise they only update context.
- **Bring-your-own GPU models run in a subprocess by default** (`isolate="process"`), so torch never stalls handlers. In-process is opt-in.
- **Python ≥3.11, abi3 wheels.** Free-threaded 3.13t is evaluated later.
- **`semafore dev`** allows an unauthenticated attach on loopback only, with emulated epochs and grants.
- **The low-level Python `Graph` API ships as experimental in S1.** Rust tests carry the graph proof.

## Architecture

### Two planes (the key design choice)
1. **Control plane: one `SessionReducer` per session.**
   - It is single-threaded and deterministic: `Event → (State', [Effect])`. It is D3's "serialized state transition loop".
   - It is the only writer of: generation, context versions, task and action state, the command ledger and graph topology.
   - It never awaits Python or models. A model or handler call is an `Effect`, and its result comes back later as an `Event`.
2. **Data plane: a dynamic stream graph.** Nodes are async actors with typed ports, and edges are bounded channels. Frames flow here: audio, video and tokens.

This split meets the user's graph requirement without letting a general cyclic graph own correctness:
- **Concurrent streams:** every node is its own tokio task, and every track is its own stream.
- **Feedback loops:** cycles are allowed. Each cycle must contain at least one non-blocking edge (`Latest`, `DropOldest` or `Sample`). Blocking edges must stay a DAG, and this is checked on every topology change. `feedback()` has no default policy, so the developer must choose one. Feedback can also go through the reducer as an event, for example "TTS played" → AEC reference / context. Example loops are agent output → self-monitoring → re-plan, and world-model frame → perception → action.
- **Dynamic topology:** `TopologyOp{AddNode, Connect, Feedback, Remove}` are reducer commands. Each one bumps `topology_version`. Nodes read their routes from an `ArcSwap` snapshot. Removing a node cancels its scope, and its queued frames are counted as gaps, never dropped silently.
- **Dynamic tasks and cancellation:** the scope tree is `Session → {Generation scope (responsive output), Task scopes}`.
  - An interrupt cancels the generation scope.
  - Background tasks are **not** children of a generation. Each one declares `survives: turn | interrupt | detach` (`turn` is the default) and is checked against its dependencies instead of being cancelled.
- **Cancellation versus fencing:** cancellation is a best-effort way to save compute. Fencing is mandatory and happens at exactly **two commit points**:
  - the egress `Sink`, which lets no output from an old generation reach the client;
  - the `ContextStore` commit, which accepts a result only if its dependencies are unchanged.

### Kernel abstractions frozen for S1 (`semafore-core`)
| Abstraction | Semantics |
|---|---|
| `Clock` (Real / Virtual) | The only source of time, deadlines and TTLs. |
| `SessionReducer` | Deterministic single writer; `Event → (State', [Effect])`. |
| `Generation(u64)` | Advanced only by the reducer, on interrupt or a new turn. |
| `ContextStore{Key, Version, Deps, seq}` | Versions are kept per key. `validate(deps)` detects stale results. On the wire, `context_version` is the commit sequence number. |
| `Frame<T>{stream, seq, ts_ticks, gen, deps, payload}` | Payload is `bytes::Bytes` or a typed value. Zero-copy to Python via the buffer protocol. |
| `Edge{cap, Policy::{Block, DropOldest, Latest, Sample(hz)}}` | Bounded. Every drop is counted and reported as an `observation.gap` or a metric. |
| `Node` | Async actor with typed ports, a `Lane` and a parent `Scope`. |
| `Scope{Session \| Generation \| Task}` | Cancellation tree with token, joinset and resource budget. |
| `Task{id, deps, origin_gen, deadline, lane, survives}` | The D3 state machine exactly. |
| `Lane` | Control > Responsive > Perception > Background. Each lane is a bounded queue with its own semaphore permits, and Control's permit is reserved. |
| `Sink` / `Fence` | The only ways out: client egress and context commit. |
| `CommandLedger` | `command_id` dedupe per command window. A changed body is a conflict; an expired window returns `command_expired`. |
| `AttachmentGate` | Refuses writes from a stale `attachment_epoch`, before the dedupe lookup. |

### How the six capabilities map onto the kernel
| Capability | Mechanism |
|---|---|
| **Continuous perception** | `Perceiver` nodes per track use a sampling policy (`sample_hz`, `max_age`, byte budget, coalescing). Changes are committed to versioned keys (`scene.objects`, `user.intent`, `transcript`). Change events can trigger tasks proactively, without waiting for the user to speak. |
| **Model coordination** | Capability-declared model traits: `RealtimeDuplex`, `ChatLLM`, `STT`, `TTS`, `VLM`, `WorldModel`, `Embed`. Each declares what it can cancel, overlap and resume, reusing the `ModelProfile` shape from `adapters/src/semaphore_adapters/model_profile.py`. A `Router` picks a model by lane, latency budget and capability. |
| **Fast / slow reasoning** | `fast` runs on the Responsive lane: turn-taking, short answers, backchannel ("let me check"). `slow` runs as Background tasks with dependencies and deadlines; their results go to the context store and the fast loop decides when to speak them. Foreground capacity stays reserved, and background concurrency is bounded. |
| **Interruptions** | A `TurnManager` combines VAD, endpointing and barge-in policy. An interrupt advances the generation, flushes queued output, asks the model to cancel when it can, and trims the conversation to the **heard** prefix using the playback ledger (`playback.ack`, ADR-079). |
| **Context management** | One versioned store holds the conversation timeline (heard and unheard), perception state, working memory and summaries. A `ContextPolicy` builds each model's prompt within a token budget (window, summarization, pinned facts). Snapshots by version support replay and `runtime.snapshot`. |
| **Tool execution** | `@agent.tool` gets a JSON Schema from type hints. Tools have an effect class: `read` (runs immediately on the Background lane) or `write` (follows D4: proposal → policy or confirmation → durable claim → execution → reconciliation, with idempotency keys and an `unknown` state). Read-only in S1; durable actions in S3. |

Beyond the six: **observability** (`tracing` + OpenTelemetry spans per session, generation, task and action, Pipecat-style TTFB/TTFA metrics, no raw media by default), **deterministic replay and evals** (record the event log and re-run it on the virtual clock), and later **multi-agent** (an agent is a node, so agents compose as subgraphs).

### Crates (S1 keeps five; the rest arrive with their milestone)
- `semafore-core`: kernel and context store (above).
- `semafore-protocol`: serde types for the Plan 29 wire. These are the authority; the generated JSON Schema is committed to `protocol/runtime/v1/`, and CI fails if it drifts or breaks compatibility (the same discipline buf applies to the protobufs).
- `semafore-server`: WebSocket transport, the `runtime.hello`/`welcome` negotiation, Semafore grant and epoch integration (from `SEMA_*` env when deployed), and dev attach locally.
- `semafore-models`: an OpenAI-compatible streaming chat provider (it also covers vLLM on Semafore) and a scripted `FakeModel`.
  - S2 adds the realtime duplex providers in Rust: OpenAI Realtime, Gemini Live, and the Semafore vLLM-omni sidecar, ported from `adapters/.../sidecar.py` and tested for parity against it.
  - Long-tail providers (Anthropic, Deepgram, ElevenLabs, Cartesia) start in Python behind the same trait. A provider moves to Rust when TypeScript needs it.
- `semafore-py`: PyO3 + pyo3-async-runtimes bindings. The kernel runs on its own tokio runtime and never holds the GIL. Python handlers run on one dedicated asyncio thread, with Rust → Python calls going through `call_soon_threadsafe` and a oneshot channel.
- Later: `semafore-media` (S2: PCM, Opus, resampling, Silero VAD via `ort`, jitter buffer, turn detection), `semafore-actions` (S3: D4 store on SQLite locally, Postgres on Semafore), WebRTC via `str0m` (S3), `semafore-node` via napi-rs (S4).

### Developer API (Python)
```python
import semafore as sf

agent = sf.Agent(
    name="kitchen-helper",
    fast=sf.models.openai_compatible("qwen2.5-7b", base_url=...),   # S2: sf.models.openai.Realtime / sf.models.semafore("qwen3-omni")
    slow=sf.models.anthropic.Chat("claude-opus-5-5"),
    perception=[sf.perceive.Camera(sample_hz=1, max_age=2.0, model=sf.models.vlm(...))],
    turns=sf.turns.Default(interruptible=True),          # S2: vad=sf.vad.Silero()
    context=sf.context.Window(max_tokens=8000, summarize=True),
)

@agent.tool(effect="read")
async def lookup_recipe(name: str) -> dict: ...

@agent.on("scene.changed")
async def on_scene(ctx: sf.Context, change):
    if change.significant:
        ctx.spawn(identify_object, deps=[change.key], lane="background",
                  deadline=5.0, survives="interrupt")

async def identify_object(ctx: sf.Context):
    result = await ctx.models.slow.complete(ctx.prompt(include=["scene.objects"]))
    ctx.commit("scene.identified", result)              # fenced: refused if deps changed

if __name__ == "__main__":
    sf.run(agent)       # locally: `semafore dev` WS server; on Semafore: reads grants/epochs from env
```
Low-level (experimental in S1):
```python
g = sf.Graph()
cam = g.input("video.in")
det = g.add(MyDetector(isolate="process"), cam, policy="latest")
g.feedback(det.out, planner.hint, policy="latest")   # no default policy: you must choose one
```
Client side: `semafore.client.connect_agent(...)` replaces the `sdk-py/` placeholder, following D5's sketch. A pure-TypeScript `@semafore/client` for browsers ships in S2. It does not need the Rust core.

## Repo layout
- `sdk/Cargo.toml` (workspace) and `sdk/rust-toolchain.toml`
- `sdk/crates/semafore-{core,protocol,server,models,py}`
- `sdk/python/`: maturin project; dist and import `semafore`
- `sdk/templates/agent-starter/`: `Dockerfile` + `app.json` deployable with the existing `sema-app deploy`
- `sdk/examples/`: the text form of the voice + vision assistant (S1), the full demo (S2)
- `protocol/runtime/v1/`: committed JSON Schemas, plus `protocol/runtime/conformance/` with language-neutral JSON transcripts that TypeScript reuses later
- Retire `sdk-py/`; leave `adapters/` (platform adapter contract, consumed by `semafore-models`) and `runner/` (platform engine supervisor) unchanged.
- CI (`.github/workflows/ci.yml`):
  - a path-filtered `sdk-rust` job: fmt, `clippy -D warnings`, nextest, cargo-deny;
  - an `sdk-py` job: `maturin develop`, pytest, and the existing `ruff.toml`;
  - wheels (linux x86_64 and aarch64, macOS arm64) built with maturin-action, on tags only;
  - a Makefile target `sdk-test`.

## Milestones
| # | Scope | Exit criteria |
|---|---|---|
| **S0** Governance | ADR-125 (narrows ADR-005: Rust allowed for the open-source SDK and runtime only; Go control plane and gateway unchanged; reasons: one kernel shared with TypeScript, media hot path, concurrency without the GIL). Plan 30 doc in `docs/plan/30-semafore-runtime-sdk.md`, indexed in `docs/plan/README.md`; Plan 29 links to it; Plan 29's "SDK implementation deferred" is lifted for S1. Name check on PyPI, crates.io and npm. | Docs merged; names reserved or alternatives recorded |
| **S1** Kernel + text/synthetic vision | The five crates; Python `Agent` / `@tool(effect="read")` / `on` / `ctx.spawn` / `ctx.commit` / `sf.run`; `semafore dev`; negotiation with explicit refusal of unsupported required features; `replay_unavailable`; OpenAI-compatible and fake models; synthetic camera frames; text version of the demo; starter deployed through the real gateway | All conformance cases below pass; one end-to-end session through `sema-app deploy` on local or CPU-hosted infrastructure (no paid run without fresh approval) |
| **S2** Voice + vision demo | `semafore-media` (VAD, Opus, turn detection, playback ledger and heard-prefix trimming); Rust realtime providers (OpenAI Realtime, Gemini Live, Semafore vLLM-omni sidecar passing `adapters/conformance`); Python long-tail providers; `@semafore/client` for browsers (WebSocket audio + camera); real camera sampling | The demo works in a browser. Interrupt-to-invalidation and first post-interrupt output are measured. GPU run only with fresh approval. |
| **S3** Durable actions + continuity | D4 actions (SQLite / Postgres), confirmation through the customer backend, WebRTC (`str0m`), resident reattach + `runtime.replay`/`snapshot`, world-model adapter shape | The D4 failure matrix passes against a fake provider; reattach advances the epoch with replay |
| **S4** TypeScript runtime | `semafore-node` (napi-rs) with the same Agent API; conformance transcripts reused | The TypeScript agent passes the same transcripts |

## S1 conformance and test harness
- **Deterministic simulator** (`semafore_core::testing::Sim`):
  - current-thread tokio with `start_paused`, a `VirtualClock` and seeded tie-breaking;
  - a scripted `FakeModel` (tokens at virtual times, configurable cancel-ack delay);
  - a `FakeTransport` that records the wire transcript.
  - Python reaches it through `semafore.testing.simulate(agent, script)`, using an asyncio loop whose time comes from the kernel clock.
- **Property tests (proptest)** over random interrupt, observation and result timings. Invariants:
  - no delta from an old generation after `invalidated`;
  - every queue stays within its cap;
  - every drop is reported;
  - every task reaches a terminal state;
  - no blocking cycle can be built.
- **loom tests** for `Edge` and `CommandLedger`.
- **Conformance cases** (from Plan 29 D5, as JSON transcripts):
  - interrupt during a slow result or active output;
  - visual flood with a slow control consumer (bounded memory, gaps visible);
  - negotiation refusal and skippable optional features;
  - duplicate `command_id` (same outcome, no repeated work); changed body is a conflict;
  - stale `attachment_epoch` refused;
  - feedback loop under load (no deadlock);
  - dynamic spawn and cancel, and removing a node mid-stream;
  - a slow result accepted across a generation only when its deps are unchanged;
  - a Python handler holding the GIL for 2 s while invalidation latency stays within budget;
  - fast model → read-only tool round trip.

## Repo rules that apply
- Single writer per checkout (`tools/agent_harness.py`); register any job before starting it.
- No paid AWS or Nebius run without fresh explicit approval; credentials only in the process environment.
- Report implemented behavior, local evidence and hosted evidence separately in `docs/context/STATUS.md`.

## Verification
- `make sdk-test` runs `cargo fmt --check`, `cargo clippy -D warnings`, `cargo nextest run` (property and loom included) and `pytest sdk/python/tests`.
- `python -m semafore.testing.conformance protocol/runtime/conformance/` passes every transcript.
- `semafore dev sdk/examples/kitchen_helper.py`, then the Python client sends text and synthetic frames, interrupts mid-answer, and sees `output.invalidated` with no later stale deltas.
- `sema-app deploy` the starter with the existing echo-path tooling. Connect with a fresh grant and get useful output. Check the usage row joins to the serving revision.
- The schema-drift CI check fails when a Rust protocol type changes without regenerating `protocol/runtime/v1/`.

## S1 progress

2026-12-04 ET, local evidence only (no hosted or GPU run). Committed and pushed on `checkpoint/2026-11-08-black-box-platform`.

| Part | State |
|---|---|
| `semafore-protocol` | Plan 29 wire types, `runtime.hello` negotiation, committed schemas in `protocol/runtime/v1/` with a drift test (checked to fail when a type changes without regeneration). `model_failed` error code added. |
| `semafore-core` | `SessionReducer` (egress and commit fences, generation per turn/interrupt, D3 task machine, bounded background lane, deadlines, attachment gate before command dedupe, explicit `replay_unavailable` + snapshot, task arguments, `OutputFailed` → `runtime.error model_failed` with `same_command` retry, transport rejects), per-key `ContextStore`, bounded `Edge` policies, `Topology` cycle rule, dynamic `Graph`, transcript harness. Fixed a race in `Graph::remove`: inbound edges are now closed before the node is cancelled, so the drop report cannot miss queued frames (it failed about 1 run in 11 on the multi-threaded runtime; 40 clean runs after). |
| `semafore-models` | `ChatModel` trait with declared capabilities; OpenAI-compatible streaming (OpenAI, vLLM, vLLM on Semafore) with tool-call assembly and prompt cancellation; scripted `FakeModel`. The API key stays in the process environment and is hidden from `Debug`. |
| `semafore-server` | Session driver: runs the reducer on tokio, a 50 ms deadline tick, model rounds with up to 4 tool rounds per output, tasks and change handlers as separate tasks with per-generation and per-task cancellation, conversation history (an interrupted reply keeps what was sent; S2 trims to the played prefix), context rendered into the prompt, provider error bodies logged but never sent to the client, and disconnect with `control_overflow` when a client stops reading. WebSocket transport: `/health`, upgrade on any other path, `runtime.hello` within 5 s, typed refusals, 16 KiB frame limit with `frame_too_large`, binary frames refused, session ID and epoch from `X-Semaphore-Resident-*` when present, loopback bind unless `SEMAFORE_HOST` is set. |
| `semafore-py` + `sdk/python` | PyO3 0.30 abi3 module `semafore._native` built with maturin. `sf.Agent`, `@agent.tool` (schema from type hints; `effect="write"` refused until durable actions), `@agent.on(pattern)`, `ctx.spawn(fn, reads=, survives=, deadline=, **args)`, fenced `TaskContext.commit` vs unconditional `Context.commit`, `ctx.models.slow.complete()`, `sf.models.openai_compatible/fake/echo`, `sf.run`, `semafore.client.connect_agent` (native WebSocket, no third-party Python packages), `semafore.testing` (transcripts, `serve_in_thread`), and the `semafore dev|serve|chat|conformance` command. Python handlers run on one asyncio loop; the GIL is taken only on blocking threads, and dropping a Rust-side call cancels the Python task. |
| Tests | Rust: 59 passing (adds server driver and WebSocket tests: streaming, interrupt fence, tool round trip, perception task fenced by a newer frame, model failure, overflow disconnect, gateway headers, negotiation refusal, malformed/binary/oversized frames, health). Python: 8 passing, including all 5 conformance transcripts through the binding and the GIL test: a handler that holds the GIL and blocks its loop for 2 s while an interrupt is acknowledged with `output.invalidated` in 22–50 ms (budget 250 ms; the test asserts the hog was running). |
| Demo and starter | `sdk/examples/kitchen_helper.py` + `synthetic_camera.py` run end to end offline: an identify task is fenced as `obsolete` by a newer camera frame, a recipe tool round trip, and an interrupt mid-answer. `sdk/templates/agent-starter` (agent, `Dockerfile`, `app.json`) was exercised with its container command (`semafore serve`) locally, not as an image. 2026-12-04: the starter now builds from its own directory, as `sema-app run` and `deploy` do. The old Dockerfile copied `Cargo.toml`, `crates/` and `python/` from `sdk/`, so a project build would have failed. `vendor-sdk.sh` puts a `semafore` sdist in `vendor/` (gitignored), and the Dockerfile compiles it in the maturin stage until `semafore` is on PyPI. The sdist contains all five workspace crates and built and imported from source in a fresh venv. The image built and deployed on 2026-12-04 (see the S1 exit row). |
| CI | `sdk-rust` job (fmt, clippy `-D warnings`, tests, loom models), `sdk-deny` job (`cargo-deny-action`) and `sdk-py` job (maturin develop, pytest, conformance CLI); `make sdk-test` includes `sdk-py-test` and `sdk-loom`, `make sdk-deny` runs cargo-deny. None of these jobs has run in GitHub yet. |
| Python virtual clock (2026-12-04) | `semafore.testing.simulate(agent, steps, until_ms=)` runs one session on a paused current-thread tokio runtime. Python handlers run on a virtual asyncio loop whose `time()` is the kernel clock. Steps use the conformance format, and the result is a list of `{"at_ms", "frame"}`. The rule is that virtual time advances only while Python is idle. While Python is busy, a `spawn_blocking` waiter inhibits tokio's auto-advance. The loop's selector reports `idle(deadline)`, and Rust marks Python busy after posting each handler call or cancellation (`crates/semafore-py/src/sim.rs`). Tests (`python/tests/test_simulate.py`, 5, 30/30 stress runs): 120 virtual seconds run in well under a second and repeat exactly; `asyncio.sleep(30)` in a task finishes at exactly 30,100 ms; a newer camera frame fences that result as `obsolete`; 0.3 s of real blocking in a handler leaves `loop.time()` unchanged; an interrupt at 2,500 ms invalidates the reply with no later delta. Limit: anything awaited outside the simulation (an HTTP model, `Model.complete` on the global runtime) is noticed by polling and is not deterministic. |
| Deviations | The experimental Python `Graph` API is not exposed yet. |
| Loom (2026-12-04) | `src/sync.rs` swaps the edge's `Arc`, `Mutex` and atomics for loom's under `--cfg semafore_loom` (a custom name: plain `--cfg loom` switches tokio into its internal loom mode, which does not build). `tests/loom_edge.rs` has 5 models: shedding senders account for every item, close racing send never loses an item, item then last-sender close, item alone wakes a waiting receiver, blocked sender woken by receive. All pass. tokio `Notify` is not instrumented and runs as single steps. The tests use a strict `block_on` because loom's own models spurious wakeups and hides lost wakeups. Mutation check: creating the `Notified` future after the empty check (and removing the `notify_one` permit) fails the isolated-wakeup model; loom 0.7.3 reports it as abort 134 (stack overflow while unwinding the deadlock panic). Moving only `enable()` is not a bug, because `Notified` sees `notify_waiters` calls made after its creation. |
| cargo-deny (2026-12-04) | `sdk/deny.toml`: permissive license allowlist compatible with Apache-2.0, RustSec advisories, yanked crates denied, wildcards denied, crates.io only. `cargo deny check` (0.22.3): advisories ok, bans ok, licenses ok, sources ok. Internal path dependencies now carry `version = "0.1.0"` (crates.io requires it). `tokio-tungstenite` moved from 0.30 to 0.29 to match axum, with no source change; duplicate-version warnings dropped from 13 to 5. |
| Name check (2026-12-04, unauthenticated registry reads) | Unregistered: PyPI `semafore`; crates.io `semafore`, `semafore-core`, `semafore-protocol`, `semafore-models`, `semafore-server`, `semafore-py`; npm `semafore`, `@semafore/runtime`, `@semafore/client` (all HTTP 404). The npm `@semafore` scope has 0 packages, but whether a user or org holds it needs an authenticated `npm org create`. **GitHub `semafore` is taken** by an unrelated personal account (created 2011, 0 public repos), so `repository = "https://github.com/semafore/semafore"` in `sdk/Cargo.toml` points into someone else's namespace and must change before any publish. `semafore-app`, `semafore-dev` and `semaforeapp` are free on GitHub. Nothing was registered. **User decision 2026-12-04:** the SDK repository is named `semafore-sdk` (a repository name, not an account). `sdk/Cargo.toml` points at `github.com/rkd0608/semafore-sdk`, under the account that holds this repository; it did not exist when checked and has not been created. The user confirmed the PyPI and npm names are available; registering them is deferred. |
| Local gateway session (2026-12-04, Docker-free) | `sema-app gateway --spec … --dev-command` (CLI built from this checkout) ran the starter as a process behind the real admitted gateway, with tenant `local-dev` and throwaway loopback tokens. The scratch spec used absolute command paths. Two sessions through `ws://127.0.0.1:18080/v1/apps/agent-starter/sessions` with the SDK client (`Authorization: Bearer`): the gateway-issued resident session IDs (`sess_2bcc8745f4300000`, `sess_2bcf6b1910a00000`) reached the runtime, negotiation gave `text.control` + `task.status`, the echo reply was correct (attach 2–6 ms, reply 91 ms with the 20 ms/word echo), `restart_after_session` recycled the process after each session (pid 59022 → 59049 → 59314, healthy each time), and the usage journal wrote one `client_disconnected` record per session. Observation: the usage record's `session_id` is a separate gateway key, not the resident `sess_…` ID. This is the real gateway path, but not `sema-app deploy`, so the S1 exit criterion stays open. |
| Deployed session, S1 exit (2026-12-04, local stack) | Docker Desktop's VM failed after the disk filled; after the user restarted it, the corrupted build cache was pruned. `./vendor-sdk.sh` and `docker buildx build --platform linux/amd64` built `sema-local/agent-starter:dev` (58.9 MB), and the container alone answered `/health` with 200. `infra/localstack/stack.py rehearse` (run `20261204-2236-a886`) started the local platform; the user signed in through Auth0 with `sema-app auth login` and created org `s1-sdk-rehearsal`. `sema-app deploy` from a copy of the starter built, pushed to the platform registry and went live (revision `rev_2d3d793b9ab9…`, 1 slot). An app-scoped `sessions:mint` service key minted one-use grants (minting as the signed-in owner is refused with 403, as the quickstart says). Two sessions with the SDK client over `wss://api.sema.localhost:8443/v1/apps/agent-starter/sessions`: negotiation gave `text.control` + `task.status`, the echo reply was correct (whole session 0.36 s and 0.29 s), and the second ran after the `restart_after_session` recycle. `sema-app app usage` counts 2 sessions (0.006 session-minutes); the per-row join to the serving revision was not checked, because that command shows only the aggregate. **Fix found by this run:** the Python client could not open `wss://` at all, because `tokio-tungstenite` was built without TLS. `semafore-py` now enables `rustls-tls-native-roots` (rustls with the aws-lc-rs provider that reqwest already brings); a private CA is trusted through `SSL_CERT_FILE`. The first `sema-app auth login` reported "could not reach the hosted authentication API" once; the identical retry worked, cause not found. **S1 is complete on local infrastructure.** |
| Left after S1 | Create the `semafore-sdk` repository and reserve the PyPI, crates.io and npm names when the user is ready. CI jobs have not run in GitHub yet. Hosted (AWS/Nebius) evidence is not part of S1 and needs fresh approval. The local stack stays up until the user says to tear it down. |
