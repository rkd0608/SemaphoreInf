# TASKS.md — agent board (waves per docs/plan/08-agent-workforce.md)

Rule: single-writer per package; cross-package needs get filed here, never edited directly.
Statuses: [ ] todo · [~] in progress · [x] done (with evidence link)

2026-11-06 latest evidence: [final paired resident comparison](docs/verification/final-resident-comparison-20261106.md)
passes actual-image CPU preflight and H100 unpaused/control versus keep-pause/resume with completed
new audio, confirmed simulated playback and advancing native counters. All owned containers
terminated; 147 harness tests pass. This is narrow resident continuation, not Wave-2 closeout.
Next selected-path provider: deferred host-sample settlement with uncertainty/resume fencing.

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

## Wave 2 — Transport (local integration complete; GPU qualification pending)

Resumed and verified 2026-11-03. ADR-014 records integration/recovery boundaries.
Evidence and reproduction: [docs/verification/wave2.md](docs/verification/wave2.md).

Next bounded milestone: [scope control](docs/verification/wave2-scope-control.md). Freeze one supported
candidate deployment/state-provider map, then demonstrate the actual engine state round trip or report
the concrete missing provider. Additional component work must map to that path or an observed safety
failure. Full closeout criteria and paid-run blocks remain unchanged.

- [x] Freeze the explicit one-session V1 development profile and resolved inheritance configuration,
      including graph/codec/processor policy; [map actual state providers](docs/verification/wave2-state-provider-map.md).
      Five focused CPU checks pass; native typed config, runtime propagation and image attestation remain open.
- [x] First feasibility review: complete coordinated export/import/activation is absent. Existing mel
      snapshot, inspection and cleanup helpers cannot provide an all-stage state round trip.
- [x] Implement the first actual Thinker/streaming frontend CPU component export and detached import,
      including pinned processor snapshot/configuration and explicit audio-encoder KV. Sixteen focused
      checks / 784 full CPU checks pass; [evidence](docs/verification/stage0-component-state-codec.md).
      CUDA/opaque caches, distinct storage views and unknown dynamic fields refuse; no serving activation.
- [ ] Establish actual selected-runtime state survivors at the idle boundary and implement their
      providers: AR KV/input/generators, Talker/Code2Wav and device transfer/fences. Bind the Stage0 codec
      to native settled capture/apply; attest real processor/model/config dependencies.
- [x] Add private keep-paused native → local UniProc → worker → Stage0 component capture, preserving
      resident requests/slots/KV. [Evidence](docs/verification/stage0-worker-capture.md): 31 focused CPU
      checks. This is a private CPU entry; frontend authority/frontiers/publication, GPU copies and
      worker restore/activation remain open. No new full checkpoint or GPU capability is enabled.
- [x] Add scheduler-planned committed full-attention KV capture and detached logical-page restore,
      verifying native layouts and the authoritative frontier. Explicit Stage0 host copies are authored.
      [CPU evidence](docs/verification/ar-kv-component.md): 893 full checks pass; no CUDA execution or
      native target activation is qualified. Component byte limits remain engineering guards.
- [x] Add isolated native full-attention target reservation, fresh page mapping, verified copy/readback
      and zero/free discard. [Evidence](docs/verification/native-kv-target.md): 32 focused / 925 full
      CPU checks. Caller-supplied native Request and exclusive target barrier required; metadata/RNG,
      worker registration, native restore control and all-stage activation remain missing. CUDA unqualified.
- [x] Add private paused native/worker request metadata capture, detached native Request/CachedRequestState
      and advanced private RNG restoration, with process RNG staged but not installed. Cross-check KV
      frontiers before native reservation and bind the actual native worker wrapper. [Evidence](docs/verification/native-ar-request-state.md):
      88 focused request / 36 updated KV target cases; 1,017 full CPU checks. No worker registration,
      global RNG application, all-stage activation or GPU qualification is claimed.
- [x] Add quarantined parked AR registration and verified detach: native queues/wait count/cache owners,
      staged-component commitment revalidation and explicit KV handoff. Native next-input batch/page-table/
      sampling preparation retains the advanced private generator. [Evidence](docs/verification/quarantined-ar-installation.md):
      40 new / 164 affected / 1,057 full CPU checks. No native/public restore endpoint, model/audio-stage
      activation or GPU qualification is enabled; mixed-prompt-mask installation explicitly refuses.
- [ ] Complete the selected native target path: native/runner all-stage restore wiring, process RNG application,
      remaining position/device restore and coordinated activation, Talker/Code2Wav state (or verified drained-state
      reconstruction), all-component validation and atomic activation. Bound large-state transport/
      host/device workspaces against the actual measured qualification profile.
- [ ] Demonstrate one actual all-stage state round trip and continuation with coherent input/output/
      heard frontiers. Establish surviving KV/codec/RNG state at the selected boundary; no FakeEngine/
      transcript substitute or assumed empty components.

- [x] Coordinator local merge gate: Go race tests + isolated Postgres, Python tests,
      executable G1-G7 local suite, protocol generation/lint, format/lint and depguard walls.
- [x] Gateway local WS: directory-authorized epochs, bounded ordered buffers, playback receipts/acks,
      authorized resume/takeover, session + tenant reconnect caps, fenced metering sink, replay limits.
- [x] Agent+Runner local slice: Go process supervision/runtime, TTL-aware emission gates,
      refresh-or-fence/park, Python generated envelopes + ticks, manifest-last NVMe snapshots,
      verified restore + old-owner rejection. Go gateway → Python runner integration passes.
- [x] Adapter local slice: strict profiles, fake-engine semantics, executable G1-G7 local suite,
      documented vLLM-Omni WS binding + real-engine runner mapping (tested against a local WS server).
- [x] Real-engine smoke on one H100: audio generation, engine-resident reconnect and explicit
      truncating playback acknowledgment passed. See docs/verification/gpu-validation-status.md.
      Cold startup 391.471s; first audio 4.509s; resume 19.834ms (loopback only). GPU stopped.
- [x] Prepare bounded history inspection, continuous single-session soak and lifecycle probes;
      36 local validation checks pass, including cumulative-duration mapping and late-ACK history.
      GPU attempt 4 timed out on history acceptance; cancelled-item filter fixed locally, not GPU-retested.
      Attempt 5: public stored-item prefix and late-ACK proof passed on H100. Soak aborted at
      91.467s on missing recurring output. All containers stopped; no retry authorized.
      Corrected question fixture/turn protocol verified locally, not GPU-retested.
      $18.83 reserved of $19.20 approved; full state/pause/allocator hooks required (ADR-016).
- [ ] GPU qualification: measured profiles, 60-minute soak, final heard-history reconstruction,
      actual export/restore/pause hooks and real G1-G7 evidence. See adapters/GPU.md.
- [x] Encrypted shared checkpoint foundation: immutable S3 state/manifest, per-checkpoint AES-GCM
      with KMS wrapping, Postgres-fenced final publication and verified previous-checkpoint fallback.
      Real Postgres + local S3/KMS emulator + two Python FakeEngine processes pass; see ADR-023 and
      docs/verification/encrypted-checkpoints.md. Library/test integration only.
- [ ] Managed checkpoint capture/apply/recovery integration, host I/O/concurrency/retention budgets,
      tenant-scoped cloud KMS/bucket policy, key operations and real provider qualification.
- [x] Real-engine default runner entry and configured real-agent execution mode: immutable pin/binding
      readiness, asynchronous output, idle lease watchdog, native receipt verification and bounded
      playback retention. FakeEngine remains explicit test/dev execution only. Local native WebSocket
      protocol fixture tests pass; see ADR-024 and docs/verification/real-runner-readiness.md.
- [x] Offline GPU seal preflight and launcher refusal before reservation/auth/upload; baseline hour
      clearly separated from full Wave-2 qualification. Current result is blocked, not sealed.
- [ ] Real all-stage engine state/quiesce/pause/export/import, unknown-worker native-removal verifier
      and GPU release qualification; required before full managed recovery qualification.
      Successful cleanup requires the experimental contract below; no fake state substitute is allowed.
- [x] Correct native-release safety: matching session.closed alone cannot free capacity. Require literal
      resources_released=true for the exact native session plus runner reap; legacy/failed cleanup
      retains reservations. Local source-method, real runner and Postgres checks pass; see ADR-027.
- [ ] Build/qualify the experimental engine cleanup image, verify actual native reuse and implement
      unknown-worker/removal reconciliation. Current pinned image lacks the stronger release proof.
- [x] Written Wave-2 full-run vs baseline acceptance and Gate-B thesis comparison, with a bounded
      offline cost preview. No new budget approved/reserved and no GPU run launched by preparation.
- [x] Native journal consumption receipts through gateway -> authenticated dedicated RPC -> supervised
      real process -> native session.event_ack. All output types, ordered digest checks, client-control
      rejection, old-agent fail-closed behavior and bounded pending events pass locally; see ADR-026.
- [ ] Complete real engine state extension described in docs/verification/engine-state-extension-workplan.md;
      public plugin bookkeeping is not a complete KV/codec/RNG snapshot. No full state capability exists.
- [x] User-authorized experimental engine path and detailed staged scale/build plan:
      docs/plan/09-engine-and-platform-scale.md; reproducible cleanup patch in engine/.
- [ ] Execute E1-E5: complete owner inventory, safe barrier/resume, state codecs/staged import,
      private heard-context + allocation instrumentation and configured integrated qualification harness.
- [x] First source state foundation: 42-owner / 408-field drift ledger, bounded model/selected-worker
      metadata, private native inspect/query and exclusive idle-turn barrier/resume. 104 CPU checks;
      exact patch replay verified. E1/E2 remain partial. See ADR-028 and engine-state-foundation.md.
- [x] Preserve uncertain native capacity across explicit close, started-open rollback, request cleanup
      and failed stage reopen; require independent worker/transfer absence before release.
- [ ] Implement the independent native worker/transfer absence verifier (currently false), complete
      scheduler/shared-codec ownership and wire/heard barrier frontiers before complete export/import.
- [x] Paused scheduler/KV ownership census through every exclusive native stage, deferred-free detection,
      exact-stage report validation and native lease recheck. Guarded core/worker/Talker finished-state
      settlement requires existing finish notifications and pre/post device/ownership fences. Four-patch
      source candidate passes 185 CPU checks. Separate vLLM owner ledger: 12 owners / 238 fields.
      E1 remains partial; no checkpoint, full absence or GPU readiness claim. See ADR-030.
- [x] Receiver-thread drain acknowledgement after in-flight polls, fenced re-registration, stale queue
      purge, remaining-owner refusal and bounded cancellation. Five patches pass 203 CPU checks; Omni
      ledger 49 owners / 491 fields. Chunk-adapter scope only; full worker absence remains false. ADR-031.
- [x] Reproduce and fence late worker connector payload publication after cancellation/replacement,
      including same-object reuse and binding changes. Six patches reconstruct; 227 CPU checks pass.
      Omni ledger 52 owners / 563 fields. Worker drain, full absence and restore remain open. ADR-032.
- [x] Observe worker payload receive/send iteration frames and declared maps from a paused local stage;
      refuse active I/O/callbacks, remaining evidence, unknown layouts and changed ownership. Seven
      patches reconstruct; 261 CPU checks pass. Omni ledger 53 owners / 569 fields. Async model outputs,
      transfer internals, complete absence and restore remain open. See ADR-033.
- [x] Track V1 worker output work before execute/sample through successful async get_output, covering
      detached AR builders, generation wrappers and D2H snapshot waits. Pending, abandoned and failed
      outputs block idle observation. Eight patches pass 285 CPU checks; Omni ledger 59 owners / 606
      fields, dependency 15 / 264. No complete output/device absence claim. See ADR-034.
- [ ] Complete output/batch/device and payload-connector ownership; attest the disabled native-KV
      mode in the actual candidate. Enabled KV-transfer drain needs implementation if configured.
      Implement verified uncertain-worker reconciliation; abandoned/error outputs have no reset/reap path.
- [x] Retire six selected last-step feedback references behind output/payload, batch-update, device
      and native scheduler fences. Recognize constructor-disabled payload runtimes; refuse required
      missing/partial runtimes. Nine patches pass 331 CPU checks; Omni ledger 60 / 623, vLLM 17 / 288.
      Fixed buffers, processor-private state and whole-session absence remain open. See ADR-035.
- [x] Observe the disabled native-KV component, including startup routing metadata, typed manager and
      alias/callback/resource checks, with paused worker/native fences. Ten patches pass 396 CPU checks;
      Omni ledger 63 / 655, vLLM 17 / 288. Enabled transfer modes, payload connector internals and whole
      session absence remain open. See ADR-036.
- [x] Track connector-local SHM mappings before construction through confirmed close, retaining partial
      and uncertain outcomes; expose retirement through paused native/worker/payload fences. Eleven
      patches pass 442 CPU checks; Omni ledger 64 / 663, vLLM 17 / 288. Peer/other connector and decoded
      payload ownership, complete absence and restore remain open. See ADR-037.
- [x] Retire scheduler chunk-transport loop frames before idle waits and failed-request traceback
      references from log arguments. Observe declared adapter data, queues/failures/confirmations,
      tracked-name ledger and local mappings through paused native controls with loop/ownership
      fences. Twelve patches pass 493 CPU checks; Omni ledger 64 / 664, vLLM 17 / 288. Callback-private
      state, other processes, whole-session cleanup and checkpoint/restore remain open. See ADR-038.
- [x] Retire tracked idle vocoder runtime reference files and declared feature/setup cache entries
      behind worker/native output/payload/device/scheduler checks. Preserve normal warm caching and
      refuse uncertain/active/unknown owners. Thirteen patches pass 548 CPU checks; Omni ledger
      65 / 698, vLLM 17 / 288. Shared codec/graph aliases, complete cleanup and restore remain open.
      See ADR-039.
- [x] Add opt-in separate private Whole-Euler arena/slot graph lifetimes and guarded idle graph/
      arena/unowned-slot retirement. Poison uncertain capture/sync/reset state and block reuse.
      Fourteen patches pass 590 CPU checks; Omni ledger 69 / 762, vLLM 17 / 288. CUDA capture/reset,
      HiFT/encoder/other codec owners, complete release and restore remain open. The flag defaults
      off and is not in the platform image. See ADR-040.
- [x] Add opt-in private HiFT/CFM-step graph generations and guarded pair retirement through the
      native/worker/model controls. Retain uncertain warmup/capture/reset ownership; refuse incomplete
      caches. Fifteen patches replay; 627 CPU checks pass. Omni ledger 72 / 811, vLLM 17 / 288.
      Defaults stay off and CUDA remains untested. Encoder shared/exact/sentinel graphs, global
      verification, complete release and restore remain open. See ADR-041.
- [x] Add opt-in terminal Flow encoder shared/exact/sentinel graph retirement, partial-capture ownership
      and concurrent/terminal execution guards. Deduplicate backend aliases through native/worker/model
      controls; refuse unknown/uncertain owners and require a rebuilt stage after close. Sixteen patches
      replay; 672 CPU checks pass. Omni ledger 75 / 854, vLLM 17 / 288. Defaults stay off and CUDA is
      untested. Other owners, global absence verification, complete release and restore remain open.
      See ADR-042.
- [x] Add idle built-in sampling processor request/cache-reference validation and explicit retirement
      behind worker/native scheduler/output/payload/device fences. Refuse unknown/custom/live owners
      and poison uncertainty; preserve fixed buffers and ordinary later updates. Seventeen patches
      replay; 712 CPU checks pass. Omni ledger 75 / 854, vLLM 21 / 305. Fixed buffers, executor/output
      and external aliases, whole-session absence and complete state recovery remain open. See ADR-043.
- [x] Add opt-in output-thread per-frame ownership and bounded Future-based local prefix drain.
      Return from payload frames before queue waits; wait for all earlier trackers and clear retained
      serialization buffers before confirmation. Unknown failure retains owners and signals core failure.
      Eighteen patches replay; 733 CPU checks pass, including real local ZeroMQ and pinned encoder code.
      Omni ledger 79 / 874, vLLM 21 / 305. Defaults stay off; queue tails, executor Future/callback/result
      owners, fixed buffers, complete cleanup and state recovery remain open. See ADR-044.
- [x] Add opt-in local execute/sample Future registration, normal-completion/object-retirement checks
      and native empty-batch-queue observation that fences new tracked launches. Preserve Future APIs
      and phase locks; reject unknown executors and retain uncertainty on cancellation/error/abandonment.
      Reentrant metadata locks handle GC callbacks during allocation. Nineteen patches replay; 763 CPU
      checks pass, including pinned core step/batch-queue methods. Omni 82 / 883, vLLM 21 / 305.
      Defaults stay off. External result/callback owners, fixed buffers, complete cleanup/state recovery
      and integrated GPU qualification remain open. See ADR-045.
- [x] First acknowledged transfer cleanup: preserve partial-write/cleanup evidence, await sender-thread
      marker through native Future utility, require explicit ID binding and bound cancelled markers.
      134 CPU checks pass, including 30 real POSIX/thread cleanup checks. Names-only scope; complete
      absence verifier remains false. See ADR-029 and docs/verification/confirmed-shm-cleanup.md.
- [ ] Production transport/storage qualification: lifecycle/media gRPC now passes locally with mTLS;
      production agent/directory identities, WebRTC media path, cloud storage and provider deployment
      remain. Local tests do not certify these production paths.

## Wave 3 — Intelligence (concurrency 3) [local/mock dependencies green; GPU qualification still pending]
- [x] Conservative admission + pure placement core: D7 α=0.80, measured-profile rejection,
      Shape-A container budgets/caps, isolated Shape-B costs, non-pausable dedicated GPUs,
      deterministic fleet properties and fault snapshots. Evidence: docs/verification/wave3-core.md.
- [x] Enforce per-package coverage floors in CI; directory loss/recovery-wire regressions pass.
- [x] Durable capacity + directory-epoch activation foundation: atomic RESERVED intent, identical retry,
      ready ACK, stop-confirmed release and shared-budget accounting. Real Postgres race/rollback tests.
      See docs/verification/durable-activation.md and ADR-017. Internal API only, not serving integration.
- [x] Authenticated local lifecycle HTTP service + agent start/adopt/stop reconciliation controller.
      Real Postgres integration and runnable --dev-fake service pass; execution is simulated.
      See docs/verification/session-lifecycle.md and ADR-018.
- [x] Local managed Python runner ready/lease handshake + authenticated gateway streaming.
      Actual FakeEngine child, Postgres and HTTP/WebSocket tests pass; renewed lease reaches child.
      See docs/verification/managed-python-streaming.md. No GPU or production RPC qualification.
- [x] Local capacity-preserving managed resident resume/epoch rebind and replay proof.
      CAS contention, rollback, failed-rebind retry, real Python/WebSocket handoff and stale-owner
      fencing pass. See docs/verification/managed-resume.md and ADR-020.
- [ ] Durable cross-gateway replay/recovery and production resume credentials/agent RPC qualification.
- [x] Generated CP-agent lifecycle gRPC + independent lease-confirmation RPC with mutual TLS.
      Separate Go binaries, Postgres and Python FakeEngine pass; disconnects retain capacity.
      See docs/verification/agent-lifecycle-rpc.md and ADR-021. Lifecycle-only local qualification.
- [x] Bounded authenticated Envelope media RPC: Relay consumption ACK + single-consumer Watch,
      epoch-aware fencing, explicit terminal gap/overflow handling and separate-binary Python streaming.
      See docs/verification/agent-media-rpc.md and ADR-022.
- [ ] Durable stream-gap/cross-gateway recovery and exactly-once input/replay qualification.
- [ ] Production agent registration/PKI/fleet ops + real-engine runner integration, recoverable execution registry,
      execution-failure/state-lost reporting, production tenant identity, multi-agent routing and managed takeover,
      measured-profile ingestion/freshness, tenant quotas and learned SLO frontier from real traces.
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

Current GPU activity (2026-11-04): none. Corrected attempt 6 was interrupted after a
23-minute/439-audio-chunk checkpoint; Modal reported sandbox shutdown. Original cause unresolved.
All containers stopped. Reservations $28.67 of $29.20 approved; no retry authorized.
See docs/verification/gpu-attempt-06.md. Full-hour and engine-state qualification remain open.
