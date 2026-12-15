# Next measured customer win, 2026-12-14 ET

User direction: pursue defensible realtime performance and economics without expanding the
architecture ahead of evidence; include Reality Quest. This bounds the next slice of Plans31/33
and the existing Reality Quest deployment work. It creates no new platform, engine family,
infrastructure mode or paid authorization.

## Workload and evidence

Use the existing Qwen3-TTS comparison as the controlled component experiment, through ordinary
Semafore apps and the existing `sema-bench --mode external` method in Plan33 E0b. Reality Quest
is the application acceptance case: its vision, ASR and TTS services must support a useful game
interaction through the normal SDK/session path. A successful TTS request alone cannot qualify
Reality Quest's complete interaction.

The engine repository has newer evidence than Plan33's E0a summary. Its December13 R2 record
reports p95 audible TTFA46.0ms for ours vs44.9ms for Nari at20 requests/sec, a statistical tie.
At30/40 requests/sec ours failed14.4%/35.2%, while Nari failed every request in those scoped
runs. Both still qualify at20, not30, under that experiment's1%-failure capacity rule. These
are single-seed bare-engine reference results, not a credited through-Semafore win. The WER
outlier and later unqualified length guard remain explicit. Source:
`/Users/rakshitdwivedi/semafore-engines/docs/results/2026-12-13-r2-h100.md`.

The December14/15 engine continuation also records newer Omni/H200 component checks. Those
are independent engineering evidence, not a full-game or serving benchmark. Do not restart
older engine work from stale platform summaries. Keep GPU-step changes in the engine repo and
admission, lifecycle, delivery and metering here.

Reality Quest is now reviewed locally at commit
`149a5c43a6cc09c85918d7c2faadb8256ef238cd`, clean on `codex/deployment-packages`, in the
user-supplied checkout. The four packages are `deploy/game`, `deploy/vision`, `deploy/asr` and
`deploy/tts`. Their [December15 package review](../verification/customer-win-preparation-20261215.md)
records exact manifests, source hashes, route contracts and remaining image/hosted gates.
The earlier GitHub404 is resolved as a context blocker by reading these local sources.

The selected model inventories total23,687,799,224 bytes: vision17,545,914,364; TTS4,520,217,432;
ASR1,621,667,428. Each current GPU app requests one H100/one session, separately. The game
is a CPU WebSocket app with a150s grant/session maximum, including preparation, and a60s game
clock. Speech grants have5s issuance deadlines, TTS20s total and ASR12s total deadlines.
Models must be verified warm before minting the bounded game session for the initial warm
trial. TTS/ASR `min_warm=0` needs an explicit reviewed warm/idle policy; no profile was changed.
Cold/startup and idle costs still count and cold behavior is a separate observation.

The app's TTS pin is engine`f0a83799d022c220ff048ae17e498067721d38e3`, with24kHz mono PCM,
`stream=true`, `non_streaming_mode=false`, speaker`aiden`, a playful instruction and a160-token
bound. Those are ordinary per-app HTTP-stream/session-grant requests. The Model API credit
endpoint uses its own WAV request contract. Neither a different engine's result nor a WAV
Model API test establishes the game's PCM behavior. Keep game and benchmark request settings
matched within each comparison; no implicit pin upgrade or benchmark-method change.

The game already exposes bounded frame/grant/ASR/TTS/first-PCM and scheduled-playback metrics
with safe request/session IDs. Reuse them; no telemetry service is needed. Scheduled playback
and first PCM remain distinct from actual audible output. Full game/model/media and hosted
release/metering proof remain open. Latest M0 teardown supersedes older kept-stack assumptions.

## Minimal next work

1. Finish the outstanding final-source Go/function admission equivalence, C2 quota/capacity
   invariants, paired L1 and the isolated Linux F4 fault. December15: both profiles, C2 and L1
   completed locally. After the user-approved Docker recovery, F4 exposed untyped TCP timeouts;
   the bounded classifier correction and unchanged Linux fault assertion now pass. All owned
   resources are settled. These close the selected existing local safety/recovery requirements. Do not add another generic fault matrix or redesign admission.
2. Fix the observed Model API integration defects: preserve429/503 refusal semantics with a
   bounded retry hint, retain502 for transport/internal faults, map422 to a safe request error,
   release the credit hold without charging, and explicitly request streaming WAV from its
   configured speech engine. Keep raw engine error bodies private. The existing SDK's external
   OpenAI compatibility is a separate contract; do not add engine-specific request fields there.
   December15: implemented and verified on both routes/profiles; eight refused requests settle
   with zero holds/charges. See the preparation receipt for exact proof limits.
3. Prepare the existing through-Semafore TTS baseline with matched model/image/hardware,
   prompt/quality set, seeds and load shape. Keep session-grant creation/admission timing visible
   separately from onset TTFA. Preserve failures and refused demand. Do not translate requests/sec
   directly into concurrent session slots; qualify the active-concurrency trace and declared ceiling.
4. Review Reality Quest's actual deployment packages alongside that candidate. Reuse the TTS
   component only if its model/revision/interface matches the game. Preserve the game's current
   model/hardware contracts. The retained full-game profile uses three isolated GPU model
   services; a one-H100 sequential component benchmark does not authorize their simultaneous
   capacity, co-location or a model swap. Quote the full-game smoke separately before paid work.
5. After source/image and exact scope review, request fresh approval for the smallest hosted
   window that answers the component comparison and the separately scoped game smoke. Keep
   launched resources until the user requests teardown.

## Scorecard and stop rule

| Question | Evidence required |
|---|---|
| Does the component deliver more usable output per dollar? | Quality-qualified generated audio-minutes/GPU-hour and cost/generated audio-minute; audible TTFA p50/p95, stream gaps, offered/completed/refused/failed counts |
| Does the platform improve session economics? | Existing Plan28 useful session-minutes/GPU-hour and cost/successful minute, with the same quality, latency and cadence envelope; existing25% advantage gate over matched dedicated and naive packing remains |
| Does idle/startup waste erase the advantage? | Complete physical GPU lifecycle, warm idle, recycle, startup and uncertainty intervals plus attributed CPU, storage and network cost; distinguish estimates from invoice reconciliation |
| Can Reality Quest use it? | Predeclared game task/quality checks, input-to-useful spoken or visual response, interruption/reconnect outcome, client session IDs joined to usage, and complete model-service/idle cost for the same window |

Reuse `infra/localstack/economics.py` for session/resource/cost reconciliation and the engine
benchmark's audible onset/WER method. Generated audio duration is a separate workload unit;
faster synthesis must not look worse because its connection is shorter, or better because
failed/idle GPU time vanished. No new scorecard service or benchmark runner is needed.

A win needs matched quality and failure bounds; successful responses under heavy overload
alone do not establish capacity. Freeze the success rules before seeing the result. If the
baseline misses, identify the largest measured waste or quality bottleneck, make one targeted
change and rerun the same comparison. Reassess after that result rather than expanding scope.

Warm-host provider wiring, snapshots, broad sharing, multi-provider scheduling and predictive
capacity stay deferred unless this selected experiment needs them or measures them as the
limiting cost/latency. Their existing safety contracts are retained. Basic hosted delivery,
authorization and correctness failures must be resolved before collecting a winning-metric claim.


## Cold-start priority update, December15

The user's explicit request to build Modal/Reactor-level cold starts makes the bounded Plan31
M3 retained-host/cache/snapshot path active. This supersedes the earlier deferral of that path
pending the economics experiment alone. Existing qualification, safety, exact paid approval and
complete cost rules remain. TTS and Reality Quest are still the selected useful-output workloads;
no silent model pin upgrade or broader shared-host rollout is authorized by this priority change.
