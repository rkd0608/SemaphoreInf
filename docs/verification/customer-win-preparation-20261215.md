# Customer-win preparation, 2026-12-15 ET

Continues the user's accepted [bounded metrics/economics slice](../plan/customer-win-20261214.md),
including Reality Quest. This checkpoint closes the selected final-source local admission
comparison and fixes an observed Model API integration defect. It does not establish a hosted
performance/economics win, GPU readiness or an admission-default change.

## Product behavior and local qualification

Model API speech previously converted every engine refusal to502. It now preserves429 busy
and503 unavailable with a bounded1–60s `Retry-After`; missing/invalid hints default to1s.
An engine422 becomes a safe400 request error; transport/internal errors remain502. Engine
response bodies stay private and no audio is written before a refusal. Credit holds are
released at zero charge. Console and public-key routes use the same behavior.

The existing Model API contract now explicitly requests `stream=true`, `response_format=wav`
from its configured speech engine. This does not change the public request schema or the SDK's
external OpenAI speech compatibility. Reality Quest uses ordinary app-session grants and PCM;
it does not pass its model requests through this credit/WAV endpoint.

Both complete affected local profiles pass on identical migration prerequisites:

- Go and function:459 test/subtest passes and26 explicit optional skips each across `pkg/modelapi`,
  `pkg/directory/appdir` and `pkg/appapi`, with the race detector. Included API tests verify eight
  engine-refusal receipts across console/public routes, zero holds/charges and private error bodies.
- C2: four gateways and800 clients, in org-quota, app-quota and replica-capacity phases. Both modes
  have zero violating snapshots, zero observer errors and final held count0.
- L1: both16-cell matrices complete with1.3ms injected RTT and the same race instrumentation.
  All gateway epochs remain unchanged and fenced samples are0. Measured SELECT1 RTT p50 is
  1.683ms for Go and1.667ms for function. This is sequential local evidence, not hosted P8.
- Affected Go vet passes. Each private PostgreSQL cluster stopped and its disposable data was
  removed after process-exit confirmation; logs and all outcomes are retained.

Representative L1 admission p50/p99 milliseconds (all cells are in the receipt):

| Shape and load | Go | Function |
|---|---:|---:|
| 2 replicas×32 slots, quota,1 client |14.463 /28.501|4.531 /10.156|
| 2×32, quota,16 clients |60.308 /86.350|4.485 /12.204|
| 2×32, quota,64 clients |310.066 /441.859|65.686 /216.329|
| 32×2, quota,64 clients |305.306 /493.995|56.556 /66.272|

Function reduces the local central-path work, but its worst64-client p99 still reaches216.329ms.
No tail or production-capacity claim follows. Go remains default; WebRTC/resident fallback and
all hosted promotion gates remain. The old M0 failures are not reclassified.

The Linux F4 reply-blackhole run was initially blocked at its first `docker info` call. It
never compiled, built an image or attempted a container create. After the read-only cleanup
inspection also hung, only the owned wrapper/CLI child was stopped and the registration settled.
The user subsequently authorized a Docker Desktop restart. Normal restart timed out while
stopping processes; the supported force-stop/start succeeded and restored daemon responsiveness.
No user containers, volumes or images were deleted by the restart.

The first executable F4 failed its typed-refusal assertion:33 TCP timeout errors reached callers
before their request contexts expired. All safety invariants and final release checks passed.
The admission classifier now maps this network timeout to the existing overload/slow-database
refusal while preserving its cause; cancelled requests and non-timeout errors retain their behavior.
Four focused race tests pass in each Go/function profile, including real PostgreSQL lock timeout,
request cancellation, wrapped network timeout and breaker recovery; vet passes. The broad profiles
and L1 above predate this narrow correction and were not repeated afterward.

The unchanged F4 test now passes on local Linux arm64/PostgreSQL17.12: four gateways,800 clients,
a25s reply drop,1190 independent snapshots, zero invariant violations, zero snapshot errors,
four breaker openings and no untyped errors.751 admissions occur in the fault phase, with8533
typed overload refusals. Both recovery windows admit sessions; final holds, sessions, orphaned
grants and waiters are0. The measured transaction rate returns within the existing2× baseline
guard after the fault. This is bounded recovery evidence, not low-latency proof: fault-phase
successful-admission p99 is14.482s and the longest setup attempt23.246s.

F4 is a CGO0 Linux function-profile run, without the race detector; other affected checks above
use it. The operator host's firewall was never targeted. Both exact owned test containers,
anonymous volumes and temporary image tags are removed and their absence independently checked.
All registered jobs and private databases are settled in this session; no successor was dispatched.

## Reality Quest package review

Read the exact clean checkout supplied by the user, commit
`149a5c43a6cc09c85918d7c2faadb8256ef238cd`, branch `codex/deployment-packages`:
`/Users/rakshitdwivedi/.codex/visualizations/2026/12/10/01a26213-a050-72e1-b6f0-2c76dd0e658a/reality-quest`.
No app or engine repository files were changed.

| Package | Preserved model/contract | Artifact bytes | GPU/image status |
|---|---|---:|---|
| vision | Qwen3-VL-8B-Instruct, revision`0c351dd0…`,15 files |17,545,914,364|one H100/one slot; pinned vLLM image|
| TTS | Qwen3-TTS-12Hz-1.7B-CustomVoice, revision`0c0e3051…`,12 files |4,520,217,432|one H100/one slot; final wrapper image not frozen|
| ASR | pinned Dropbox CTranslate2 Whisper Turbo conversion,6 files |1,621,667,428|one H100/one slot; final image not frozen|
| game | published SDK0.1.1, native WebSocket session, restart after session |no GPU model bundle|CPU; runtime targets and scoped secret versions still need binding|

Source descriptors, manifest lengths/hashes, revision locks and file counts agree. Total GPU-model
artifact bytes are23,687,799,224. A fresh native candidate CLI validates the full vision spec at
canonical digest`18d5341f219399a19dd0fbb888f46f8a86154e83156de2efb38662a7ac7ac02e`.
This is metadata validation, not a model transfer. Large GPU weights were neither downloaded
nor read for this review; no model inference ran.

Existing prepared customer contexts also rehash without mismatch: game42 files, ASR5 and TTS180.
The prepared game's `quest/` sources match the current app checkout. These are credential-free
build inputs, not published images or hosted deployments; the small game pack includes its
already pinned public CPU VAD asset. Source and runtime receipt status are retained separately.

The TTS package pins engine`f0a83799d022c220ff048ae17e498067721d38e3`, before the newer R2/Omni
engine work. Its source object exists locally. Newer engine results cannot be attributed to that
image or game without an explicit pin change and qualification. The connector requests24kHz
mono s16le PCM, speaker`aiden`, explicit streaming, a playful instruction and a160-token cap.
Keep settings matched within any comparison; the Seed-TTS engine method remains its separate
frozen benchmark. The generic platform stream route forwards application status/body opaquely.

The CPU game allows150s including preparation, with a60s gameplay clock. Voice grant issuance
is bounded by5s, TTS by20s and ASR by12s. The initial warm game trial therefore needs verified
model readiness before granting the CPU game session. Vision currently requests one warm
replica; speech profiles use `min_warm=0`. Freeze an explicit trial warm/idle policy and its full
cost, rather than silently changing profiles or attempting to hide startup behind those deadlines.
Three isolated H100 model services remain the full-game profile; sequential one-H100 component
qualification does not establish simultaneous capacity or authorize co-location.

Existing per-game performance exports already provide bounded frame, grant, ASR/TTS, first PCM,
SDK event and scheduled-playback measurements plus safe session/request IDs. Reuse those metrics.
First PCM, scheduled playback and actual acoustic output are distinct; never subtract browser
and server monotonic clocks or unmatched percentiles. No new telemetry service is needed.

## Next bounded work

The selected local admission and Model API checks are complete. Prepare the existing Plan33 E0b component comparison
and the separately scoped one-player Reality Quest smoke with actual image/source/configuration
and full capacity/cost review. Preserve the normal CLI, verified artifacts, per-app grants,
scoped secrets and media-in-memory contracts. A game passes only with the selected real models,
correct lock behavior, useful output, interruption/end/release and reconciled usage.

Remaining: actual ASR/TTS/game registry references, current worker image/platform source review,
hosted delivery/readiness, current capacity and exact launch inputs, and fresh paid approval.
Warm-host architecture and other optimization stay deferred unless this selected path requires
them or an actual run identifies them as the bottleneck.

Exact local source identities, all raw L1/C2 data, test/binary/log hashes, package manifests and
retained failures are in the [receipt](customer-win-preparation-20261215.json). No paid/cloud
operation, Git publication or model/hardware change occurred in this checkpoint.
