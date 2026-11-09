# Resident native-session release verifier

2026-11-07. Patch **0050**, extension **v0.49**, for the user-selected
`RESIDENT_ONLY` Wave-2 closeout. This is a source implementation with CPU evidence;
**native release has not passed on H100**. The latest hardware result remains the
[v0.48 capture and resident continuation run](gpu-settlement-capture-20261107c.json),
whose native close was unconfirmed. Exact all-stage restore remains parked.

## Requirement and observed failures

The session manager already requires `verify_session_released(...) is True` before
releasing native capacity. The orchestrator inherited the default implementation,
which always returns false. All completed H100 runs therefore retained an honest
`native_worker_and_transfer_absence_unconfirmed` result. An empty scheduler or
container termination cannot satisfy this requirement.

Source review also found concrete gaps on this selected path:

- Local output-frame and execution-Future observation existed behind opt-in flags
  absent from the frozen deployment. Their observation is now required by the
  pinned MiniCPM revision, eager V1, single-sequence TP1/PP1/DP1 source path. The
  deploy configuration, sampling, precision, graph policy and workload are unchanged.
- The event-driven orchestrator reader and dispatcher retained their last output
  in suspended local variables and a completed `Task` result. The actual source
  loop now drops those references before waiting again. A CPU weak-reference test
  proves retirement without a second output overwriting the first.
- Stage0's normal finish removes its session but retains last-step row payloads
  and deferred samples. Talker finish defers request-map cleanup. Code2Wav keeps
  runtime voice references warm. Explicit post-finish retirement precedes, and is
  separate from, the subsequent absence census.

These changes implement the accepted native-release requirement; they do not add
optional deployment modes or pursue exact-state restoration.

## Release sequence

The manager has already stopped the runner, aborted submitted requests and
performed logical cleanup. The verifier then holds the same exclusive native
admission gate. It refuses unrelated sessions, admission work, missing stages,
distributed execution and changed ownership.

1. Await actual stage-transfer cleanup tasks; their best-effort scheduling alone
   is not evidence of completion.
2. On each stage, native `wait` pause allows already-finished request notifications
   to retire worker state; `keep` then establishes the idle observation boundary.
   No live request is cancelled or marked finished by the verifier.
3. Run explicit guarded retirement. A device fence precedes model reference
   retirement. Talker requires its real finish notification. Stage0 session maps
   must already be empty before last-step references may be discarded. Runtime
   vocoder references use the existing confirmed file/cache retirement operation.
   Failed retirement latches worker output-registry uncertainty.
4. Make two complete all-stage passes. Every pass independently reads the owner
   domains below, with exact stage/rank/session/request-set/profile binding. Missing,
   malformed, stale, partial and numerically forged boolean receipts refuse.
5. Observe the actual frontend queues, reader/dispatcher work, output-processor
   maps and CFG output owners. The pinned vLLM decoder task must retain only a
   metadata-only utility response, with no auxiliary buffers or model output.
6. Reopen the stage schedulers while holding the native admission gate. The manager
   releases its reservation only after this and its existing barrier finalization
   succeed. Failure, cancellation or an unknown result keeps capacity held. A later
   cleanup attempt must obtain fresh evidence; positive receipts are not cached.

| Domain | Required observation |
|---|---|
| Scheduler and KV | No requests, waiting/running/deferred/finished/late-work owners; no encoder-cache owners; no request-to-page mappings or pending COW/offload work; every non-null pool page has zero references and the complete free-page count reconciles; prefix caching is disabled. |
| Worker and batch | Actual empty request/intermediate/encoder/sampling ownership, no pending execute state, no last-step feedback, and no residual built-in sampler views. Unknown processor layouts refuse. |
| Model | Stage0 sessions/row/pending/vision-prefetch owners absent; every Talker request map, deferred cleanup and codec slot absent; Code2Wav requests/runtime prompts/prefetch absent and effective graph wrappers absent. Only the pinned default voice may remain in static vocoder caches. |
| Worker transfers | Existing output-work registry, payload-loop fences, declared maps, local SHM mapping confirmation and disabled native-KV-manager observation. Unknown custom worker callbacks refuse. |
| Scheduler transfers | Actual adapter idle fences, complete declared maps, tracked SHM names/mappings, and MiniCPM sender codec/stream-record maps; only the pinned supported sender callback is accepted. |
| Execution and output | Actual registered execute/sample Futures retired; core batch queues empty; FIFO output-prefix/frame/serialization-buffer confirmation; frontend dispatcher, reader, decoder and output-processor observations. |

A component receipt keeps its original narrow scope. The complete result requires
all domains and the final frontend observation together. In particular the output
prefix alone still denies queue-tail, peer-delivery and heard-output proof. The
session producers are separately retired and paused before that prefix is used.

## What stays resident

Weights, pinned static reference assets, the unowned KV backing pool and fixed
scratch allocations remain allocated for reuse. Released codec slots and input
batch backing may retain old bytes until rewritten. This verifier is **not** memory
sanitization, a CUDA allocator-free measurement, an admission memory profile,
process-loss recovery, or proof of arbitrary external aliases. Frontend terminal
and delivery metadata is not a device-capacity reservation. Private heard-context
and memory measurement remain separate resident-tier gates.

The existing client close deadline and positive `resources_released=true` criterion
are unchanged. A slow or failed native close remains a failed release observation.
No device/process termination can turn it into a pass.

## CPU verification and next hardware gate

Focused checks execute real pinned scheduler/KV dataclasses, model finish/retirement
methods, worker batch/sampling owners, the event-driven orchestration loop and the
vLLM output-handler coroutine. Transport/device calls are collaborators where the
CPU host cannot supply the loaded H100 model; these are not hardware evidence.
Tests include a KV page with an orphan reference, reinserted owners after cleanup,
live-request and missing-finish refusals, stale/wrong-stage/partial receipts,
timeout/cancellation, private output-frame retention and device-fence uncertainty.

All **1,517 engine CPU checks** pass across split runs and the SHM-access reruns;
all **271 validation checks** pass. The complete 50-patch / 63-file source series
reproduces; reviewed-source/owner checks, affected lint and whitespace checks pass.
The frozen resolved profile hash is unchanged at `9ac5b4db…`. Restricted local POSIX
SHM failures are rerun with actual local SHM access; no test is skipped or mocked
to turn those environment denials into a pass.

The prepared short H100 command adds `--require-native-release` to the existing
bounded `settlement_capture` workload. Its evaluation fails without a positive
native-close acknowledgement even if serving, capture and resident continuation
pass. This is a stronger additional gate; it cannot qualify Wave 2 or Gate A.
The run still needs its own single-claim `campaign_*_authorization`, current pins,
resource registration and post-run budget reconciliation. Credentials are used
only in the launcher's process environment.

No cloud allocation has occurred for v0.49. Cumulative reserved compute remains
**$121.076665**, conservative envelopes rather than billed spend.


## H100 v0.49 result and patch 0051

The [first mandatory-release gate](gpu-native-release-20261107.json) **failed**, as required: exact-image CPU/source canaries, serving/history, settled component capture, resident resume and a naturally completed distinct follow-up passed, but native close rejected `invalid_state_inventory_request_ids` before the per-stage census. Both containers terminated; the engine stopped and the same H100 returned to 4 MiB. Its full $1.266667 reservation is retained; cumulative reservations are **$122.343332**. No native release or hour pass is claimed.

The native resource registry is keyed by `(stage_id, request_id)`. One shared pipeline ID can be submitted in one stage and merely reserved in another. Each filtered list is unique; their concatenation need not be. A CPU regression using the actual native resource methods and manager close path reproduces the hardware error. Patch **0051 / v0.50** forms a stable unique union only at that manager verification seam. Per-stage cleanup actions, ownership checks and duplicate rejection at private utility boundaries remain unchanged. All 52 affected release/manager checks pass; 51 patches / 63 files reproduce, with the frozen profile unchanged. The full v0.49 CPU suite and the 271 validation checks remain the preceding baseline; no whole v0.50 suite rerun is claimed. A new single-claim short gate is prepared under `campaign_v050_close_identity_union_authorization`; it has not run yet.


## H100 v0.50 result and v0.51 diagnostic

The [v0.50 gate](gpu-native-release-20261107b.json) also **failed** at `invalid_state_inventory_request_ids`, before the all-stage census. The duplicate-union fix is a real CPU regression fix, **not the established hardware root cause**. Serving/history, capture and productive resident continuation still pass. Both owned containers terminated, the process stopped and its H100 returned to 4 MiB. Cumulative reservations are **$123.609999**.

Patch **0052 / v0.51** makes this existing refusal precise and value-free: container kind, count, duplicate count, or invalid item ordinal/length. The accepted list bounds and all absence criteria are unchanged. CPU tests also exercise an empty actual native resource registry through the real manager close path: strict validation refuses and capacity stays held. That is a possible input shape, not a claim about the unobserved hardware shape. All **106 affected engine checks** and **272 validation checks** pass. A mandatory exact-image CPU canary verifies the new `count=0` refusal before any GPU phase. The fresh `campaign_v051_close_shape_diagnostic_authorization` is for one bounded reproduction to distinguish the actual cause; it is not a retry of an unchanged candidate and does not assert a release fix.


## H100 v0.51 confirms count=0; v0.52 ordered-close correction

The [v0.51 diagnostic](gpu-native-release-20261107c.json) confirms `invalid_state_inventory_request_ids:count=0` at native close. Exact-image shape canary, serving/capture/productive resident continuation pass. Both containers terminated, process stopped and H100 returned to 4 MiB. All three failed gate reservations remain, cumulative **$124.876666**. Native absence has still not been verified.

The ordered wire handler awaited runner teardown before delegating to the manager. Cancellation can prune native resource bindings during that teardown, leaving the later manager snapshot empty. A regression executes the actual ordered handler, manager control/close/finalization and native resource-pruning method; it reproduces the same empty-list refusal. Patch **0053 / v0.52** marks closing, finishes the current mailbox item and delegates to the manager without performing teardown first. The manager captures actual IDs before it owns teardown. An actual mailbox-loop test proves no subsequent input is handled after the close command. Strict nonempty utility validation, global absence requirements and the client deadline remain unchanged.

All **108 affected engine checks** and **272 validation checks** pass. 53 patches / 63 files reproduce; owner/source/profile/lint checks pass and the profile remains `9ac5b4db…`. The exact-image CPU gate now also executes the actual ordered-close handler with a collaborator manager and requires the handoff marker before H100. A fresh unclaimed `campaign_v052_ordered_close_snapshot_authorization` covers one $1.266667 short gate; no v0.52 hardware result is asserted yet.


## H100 v0.52 result; record-only stop (2026-11-07)

The [v0.52 mandatory-release gate](gpu-native-release-20261107d.json) **failed**.
Both installed CPU canaries passed. Serving/history, native controls, settled
component capture and productive resident pause/resume passed. The ordered-close
handoff progressed beyond the earlier empty-list failure and reached stage-2
`omni_retire_finished_session_owners`; `inspect_scheduler` refused
`session_release:finished_output_ledger`. This identifies the failing guard, not
the underlying ledger condition. No complete all-stage absence proof was obtained;
native release remains unverified. Gate A has not been attempted in this campaign.

The launcher exited. CPU sandbox `sb-01M6VT1ZA9E4WXDXJA5YSX6PW3` and GPU sandbox
`sb-3IyPc7u6RfmbA0qj3EXmjf` both report `sandbox_terminated=true`. The engine
stopped, and the same H100 returned to **4 MiB** used. This infrastructure cleanup
is separate from native session release. Its single claim is consumed and its
$1.266667 envelope retained; cumulative reserved compute is **$126.143333**,
not verified billed spend.

At the user's request, work stops after recording the result and reconciling
resources. No fix, further source investigation, new allocation or successor
dispatch is performed. Candidate remains v0.52 / 53 patches; next patch remains
0054 if work is later resumed. Exact restore stays parked, and the continuous
3,600 s session and other resident-tier proofs remain open.


## v0.52 `finished_output_ledger`: CPU diagnosis (2026-11-07, no fix applied)

Engineering resumed for diagnosis only, at the user's direction. **Finding: the verifier's
assumption is wrong for stage 2; this is not retained session ownership.**

Source trace on the pinned trees (vLLM `5df63a72`, engine base `5917730a` + 0001–0053):

- vLLM `Scheduler.__init__` sets `finished_req_ids_dict = defaultdict(set) if include_finished_set
  else None` (`vllm/v1/core/sched/scheduler.py:122`). It exists only for multi-engine (DP) clients.
- `EngineCoreProc.__init__` has no `include_finished_set` parameter and does not pass it, so
  `EngineCore` uses its default `False`. `StageEngineCoreProc` subclasses `EngineCoreProc` and never
  sets it. On the frozen DP1 profile every stage core therefore starts with **`None`**.
- `OmniARScheduler` (stages 0 and 1) unconditionally replaces it with `defaultdict(set)`
  (`omni_ar_scheduler.py:161`). `OmniGenerationScheduler` (stage 2) and `OmniSchedulerMixin` never
  assign it; the mixin's drain (`_attach_finished_request_sets`) returns early when it is falsy. So
  stage 2 **keeps no finished-output ledger by construction**: there is no owner to retain.
- `inspect_scheduler` requires `type(finished) in (dict, defaultdict)` on every stage
  (`session_release.py:185`), so stage 2 refuses before looking at any request. The close sequence
  retires stages in order 0, 1, 2; stages 0 and 1 passed this check on H100 with their dicts empty.
- CPU blind spot: the release test fixture (`infra/engine/tests/test_session_release.py`, `native`)
  sets `finished_req_ids_dict = defaultdict(set)` for every stage, including stage 2.

CPU reproduction (scratch test, not added to the repository suite; kept with the session notes as
`test_stage2_ledger_repro.py`): the real `inspect_scheduler` with stage-2 state and `None` raises
exactly `session_release:finished_output_ledger`; the same state with an empty dict passes every
other scheduler check; and AST checks of the pinned sources confirm each construction fact above.
All three pass alongside the existing 44 release tests.

**Patch 0054 / v0.53 (user-directed, 2026-11-07).** The ledger expectation is now per stage
instead of relaxed. Stages 0/1 still require an existing ledger whose per-client sets are all
empty. Stage 2 requires the attribute to exist with value exactly `None`; any dict there, even an
empty one, refuses as an undeclared owner (v0.52 would have accepted it). A missing attribute
refuses on every stage. All refusals keep the name `session_release:finished_output_ledger`; no
other census check changed.

Tests (`infra/engine/tests/test_session_release.py`): the census passes each stage shaped as its
pinned constructor leaves it; eight undeclared or undrained ledger shapes refuse without being
mutated; a missing attribute refuses on all three stages; and an AST regression ties the per-stage
shapes to the pinned vLLM and vLLM-Omni constructors, so a source change that alters them fails
here first. Against v0.52 (base + 0001–0053) three of these fail exactly as predicted: stage 2 with
`None` refuses (the H100 failure), and stage 2 with an empty dict is wrongly accepted (two cases).

Verification: the full engine CPU suite passes **1,542** checks (two halves, 708 + 834) and
validation passes **272**. Patch 0054 re-applies on base + 0001–0053 and reproduces the candidate
file byte for byte; a fresh checkout reproduces 54 patches / 63 files; the owner inventory matches
(85 owners, 950 fields); lint/format pass; the profile lock is regenerated with the resolved profile
unchanged (`9ac5b4db…`). No hardware was run.

This unblocks only the next census check. Later stage-2 checks (worker receipt, execution futures,
chunk adapter, output prefix) and the frontend census have not yet run on H100, so native release
stays unproved until a fresh gate passes end to end.


## Patch 0055 / v0.54: one failed census reports every refusing owner (2026-11-07, CPU only)

Each H100 gate so far surfaced one refusal and stopped (v0.49–v0.52). Patch 0055 makes a failed
release census report everything that still refuses in the same run. **Outcome semantics are
unchanged:** any refusal fails the release, holds the native admission gate and retains capacity;
the scheduler resumes only after a clean census.

- **Independent probes.** The scheduler, core, worker, model and frontend censuses run each owner
  check as its own probe. A probe still stops at its own first refusal, so a guard keeps protecting
  the checks that depend on it (e.g. a malformed KV block list skips the page checks).
- **Fatal preconditions stay fatal.** Request-ID validation, binding/profile identity, execution
  policy, idle local control, worker layout and device fence, pause/keep/resume acks and the
  orchestrator's ownership check (`owner_changed`) still raise immediately. Cancellation is a
  `BaseException` and is never recorded.
- **All stages, both passes.** The orchestrator retires and observes stages 0, 1 and 2 even after an
  earlier stage refuses. Each stage's retirement remains guarded by that stage's own scheduler
  census, as before. Second-pass refusals are labelled `pass2:` only when the first pass did not
  already show them.
- **Value-free reasons.** Reasons are code constants and declared owner names, labelled by stage
  (`stage2:owner_remaining:_states`, `stage0:retire:finished_output_ledger`). Text that does not
  match that shape (anything that could name a request) reduces to the exception type or
  `unparsed_refusal`. The list is deduplicated and bounded at 32 entries plus `more=N`. A single
  refusal keeps its historical message, so earlier reports and tests read the same.
- **Report path.** The orchestrator logs one `session_release_census_refused:` line (also on an
  incomplete census, marked `incomplete`). The checkpoint job copies the last such line from the
  full engine log into the GPU result as `native_release_refusals`, re-applying the same value-free
  filter.

Tests: `infra/engine/tests/test_release_census_report.py` (10) covers multi-owner scheduler and
worker refusals without mutation, guarded probes, value-free parsing including RPC-wrapped text,
the bound, an AST check that every declared reason survives RPC parsing, cross-stage collection
with the gate held and no resume, second-pass labelling, and `owner_changed` still stopping at
once. Nine of the ten fail on v0.53 (the guarded-probe test passes on both).
`infra/validation/tests/test_release_refusals.py` (2) covers report extraction.

Verification: full engine CPU suite **1,552** (two halves, 747 + 805) and validation
**274** pass. Patch 0055 re-applies on base + 0001–0054 and reproduces both files byte for byte; a
fresh checkout reproduces 55 patches / 63 files; the owner inventory matches (85 owners, 950
fields); lint/format pass; the profile lock is regenerated with the resolved profile unchanged
(`9ac5b4db…`). No hardware was run. Not yet done: an exact-image CPU canary for the census report,
which the next gate's plan should require before the H100 phase.


## H100 v0.54 result: all remaining refusals in one run (2026-11-07)

The [v0.54 mandatory-release gate](gpu-native-release-20261107e.json) **failed**, as a diagnostic it
did its job. All three installed CPU canaries passed (request shape, ordered-close handoff and the
new census report). Serving/history, native controls, settled component capture and productive
resident pause/resume passed. The stage-2 `finished_output_ledger` refusal is gone (patch 0054
confirmed on hardware). The census then reported **seven refusals in one run** (`native_release_refusals`):

| Refusal | Initial read-only classification (not yet diagnosed) |
|---|---|
| `stage0/1/2:chunk_adapter:ImportError` | Verifier bug since patch 0050: it imports `stage_input_processors.minicpmo_4_5`, but the module is `minicpmo_4_5_omni`. Never reached on hardware before. |
| `stage1:worker_custom_callback` | The stage-1 runner's connector runtime installs a configured `_custom_process_func`; the verifier assumed none. Likely a verifier assumption; whether the callback holds per-session state is unchecked. |
| `stage2:retire:nondefault_vocoder_cache` and `stage2:nondefault_vocoder_cache` | The Code2Wav vocoder prompt/setup cache holds an identity other than the pinned default (`prompt_cache_id`, default `HT_ref_audio`). **Possibly real retained session voice data**; needs source diagnosis. |
| `stage2:payload_transport:RuntimeError:output_work_not_settled` | Very likely downstream: a failed retirement latches the stage's output registry as uncertain by design, and stage-2 retirement failed on the vocoder cache. |

Native release remains unproved; Gate A not attempted. The CPU sandbox
`sb-01M6VYFG9JF0D3022EET50ZN8Q` and GPU sandbox `sb-9VMGzwzfGIy6ty0Zdwp9Ha` report
`sandbox_terminated=true`; the engine stopped and the same H100 returned to **4 MiB**. The single
claim is consumed and its $1.266667 envelope retained; cumulative reserved compute is
**$127.41**, not billed spend. Per the user's instruction, no patch follows until they review this.



## v0.54 `nondefault_vocoder_cache`: CPU diagnosis (2026-11-07, no fix applied)

**Finding: a verifier mismatch, not retained session voice data.** The census accepts only one
default voice identity; the model itself creates a second one at startup.

Source trace (engine base `5917730a` + 0001–0055):

- Code2Wav's configured default is `_default_prompt_id = "HT_ref_audio"` with the shipped prompt WAV
  (`minicpmo_4_5_code2wav.py:546`). Placeholder pre-warm items use exactly that pair.
- `_normalized_default_prompt()` folds the shipped default onto the request-reference grid and
  caches it as `default-ref-<sha256(normalized default)[:24]>-<sr>` with a file in the runtime prompt
  directory (`:560–600`). It falls back to `HT_ref_audio` only when the shipped asset cannot be
  read or is empty.
- Startup graph precapture calls `backend.prepare_prompt(*normalized default)` (`:1957–1959`), so
  `_prompt_features` (and any setup state built from it) holds the `default-ref-…` identity
  **before any session exists**. Requests without a reference voice resolve to the same identity
  (`_resolve_prompt`, `:695`).
- Per-session reference voices are `runtime-ref-…` entries. `retire_idle_runtime_prompts`
  (`:1372–1515`) evicts every one of them from both backend caches and refuses orphan
  `runtime-ref-…` keys, but deliberately leaves non-runtime identities.
- The worker census `_vocoder_cache_default_only` then requires every remaining key's cache id to
  equal `_default_prompt_id`, so the startup `default-ref-…` entry refuses: at retirement
  (`stage2:retire:nondefault_vocoder_cache`) and again at census.
- No producer in the MiniCPM-o pipeline sets request `prompt_cache_id`/`prompt_wav` metadata (only
  the Code2Wav payload contract lists them), so in this deployment a session cannot introduce a
  non-runtime identity. The census should still refuse any identity the model did not derive
  itself.
- `stage2:payload_transport:RuntimeError:output_work_not_settled` follows from the same failure:
  `retire_worker` latches the output registry as uncertain on any retirement exception, and
  `inspect_payload_transport_idle` calls `registry.require_idle()`, which refuses while latched
  (`async_output_ownership.py:59–63`). It cannot be told apart from genuinely pending output work
  by its message; if it persists once retirement passes, it is real.

CPU reproduction (scratch test kept with the session notes as
`test_default_voice_census_repro.py`): the real `_normalized_default_prompt` yields a
`default-ref-…` id ≠ `HT_ref_audio`; with that startup entry plus a finished session's
`runtime-ref-…` entry, the real `retire_idle_runtime_prompts` evicts only the session entry; the
real worker check then refuses exactly `session_release:nondefault_vocoder_cache` for both caches.
A control with only the `HT_ref_audio` pair passes.

Proposed correction (not applied): accept exactly the two identities the model derives itself:
`(_default_prompt_id, _default_prompt_wav)` and the memoized normalized default
`(_default_prompt_normalized[1], _default_prompt_normalized[0])`. Compare the full pair
(id and path), not the id alone and not a `default-ref-` prefix, so any other identity still
refuses. The same patch would fix the verifier's chunk-adapter import (`minicpmo_4_5_omni`) and
decide the stage-1 configured connector callback from source.


## Patch 0056 / v0.55: census accepts only source-derived identities (2026-11-07, CPU only)

Corrects the three verifier causes from the v0.54 H100 run. Pass/fail semantics and every other
check are unchanged.

- **Sender import.** The chunk-adapter check imported `stage_input_processors.minicpmo_4_5`, which
  does not exist; it now imports the pinned `…minicpmo_4_5_omni` module through `sender_callback()`.
  This was latent since patch 0050 because no earlier gate reached it, and no CPU test exercised it.
- **Stage-1 worker sender (diagnosed from source).** With `async_chunk`, the pinned pipeline
  (`minicpmo_4_5/pipeline.py`, `stage_config._select_processor_funcs`) configures stage 1's payload
  runtime with `tts2code2wav_async_chunk`, the same module-level function the scheduler adapter
  uses. Its per-request state goes to the caller's `request_payload` and `code_prompt_token_ids`,
  which the worker runtime aliases to `_send_side_request_payload` and `_code_prompt_token_ids`;
  the runtime's payload census already requires both empty (it passed for stage 1 on H100). The
  census now requires stage 1 to hold exactly that function with no batch peer (none exists), and
  every other stage to hold none.
- **Default voice.** The vocoder caches may hold only the model's configured default pair
  `(_default_prompt_id, _default_prompt_wav)` or its memoized normalized default, matched on the
  full (id, WAV) pair. The startup `default-ref-…` entry passes; a session voice, another
  `default-ref-…` id, the configured id with another file, or a normalized id the model never
  memoized still refuse. `output_work_not_settled` gets no change: it should clear once stage-2
  retirement passes, and is real if it persists.

Tests: `infra/engine/tests/test_release_identities.py` (16): source checks for the module, the
pipeline's stage-1 sender and the payload aliases; adapter and worker sender acceptance and
refusal per stage; both default voices accepted and five other voice identities refused. Seven
fail on v0.54 as predicted. A new installed-image canary (`native_release_source_identity_canary`)
imports the real sender module in the exact image and checks both identity rules before any GPU
is allocated; the launcher requires it with the earlier three.

Verification: full engine CPU suite **1,568** (747 + 821) and validation **274** pass; patch 0056
re-applies on base + 0001–0055 and reproduces both files byte for byte; a fresh checkout reproduces
56 patches / 63 files; the owner inventory matches (85 owners, 950 fields); lint/format pass; the
profile lock is regenerated with the resolved profile unchanged (`9ac5b4db…`). No hardware was run.


## H100 v0.55 result: native release PASSES (2026-11-07)

The [v0.55 mandatory-release gate](gpu-native-release-20261107f.json) **passed**: the first
hardware proof that a closed resident session releases natively on the frozen exact-H100 profile.

- All four installed CPU canaries passed before the GPU was allocated (request shape,
  ordered-close handoff, census report and source identity, including the real sender import).
- Serving/history, native controls, settled component capture and productive resident
  pause/resume passed (first audio 6.5 s, resume 17.6 ms, probe 73.5 s).
- **`native_release_status: pass`.** Ordered close retired stages 0–2, and two complete passes of
  the independent census (scheduler, KV, worker, model, payload transport, execution futures,
  chunk adapter, output prefix) plus the frontend census found no session owner; the scheduler then
  resumed and the slot was released. `output_work_not_settled` did not recur, confirming it was the
  retirement latch.
- The CPU sandbox `sb-01M6W23TCZ342E1AQKB6NJF4B3` and GPU sandbox `sb-vOWN9HTmc7bGAArGZnPU9W` report
  `sandbox_terminated=true`; the engine stopped and the same H100 returned to **4 MiB**.

Scope: one short session on one profile. This proves native release after a single paused and
resumed session; it is not Gate A (continuous 3,600 s), not slot reuse by a second session, not
memory sanitization or a device allocator free (weights, the static default voice, the KV pool and
unbound scratch stay resident by design) and not production qualification. Cumulative reserved
compute is **$128.676667**, not billed spend.

