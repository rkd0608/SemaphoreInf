# Talker and Code2Wav request components (patches 48–49, 2026-11-07)

Status: engine extension `semaphore-session-state-v0.48-experimental`, 49 patches / 60 files. The
resolved deploy profile is unchanged (`9ac5b4db…`).
- **H100, v0.47** (`gpu-settlement-capture-20261107b.json`): the Talker request component was captured
  (218,750 B) at the settled boundary. The Code2Wav request refused `request_worker_prompt_length`.
- **Patch 49** corrects that: Code2Wav's runner never recomputes the cached prompt length per chunk
  (see below).
- **H100, v0.48** (`gpu-settlement-capture-20261107c.json`): **pass.** The Talker request
  (218,654 B) and Code2Wav request (16,683 B) were captured with every other stage component at the
  same settled boundary. The session then resumed and answered a distinct follow-up.

Inputs: the value-free shapes observed on exact H100
([stage12-native-request-shapes-20261107.md](stage12-native-request-shapes-20261107.md)) and the
engine source that writes and reads every field.

## One codec, three profiles

`vllm_omni/worker/request_state.py` is generalized by stage profile, not forked.

| Profile | Magic | Native type | Waiting status | Frontier | KV groups | Buffers |
|---|---|---|---|---|---|---|
| `stage0` (default) | `SEMAREQ\x01` | `Request` | `WAITING_FOR_STREAMING_REQ` | AR | 1 | captured raw (unchanged) |
| `talker` | `SEMARQ1\x01` | `OmniRequest` | `WAITING_FOR_STREAMING_REQ` | AR | 1 | classified |
| `code2wav` | `SEMARQ2\x01` | `OmniRequest` | `WAITING_FOR_CHUNK` | chunk | 0 | classified |

- **Stage0 bytes are unchanged.** The same fixture exported through the patch-47 and patch-48 codecs
  gives identical bytes (SHA-256 `971c28c9…08b7c`, 19,575 B). A permanent test pins that digest.
- **Bindings.** The Talker profile uses the Talker binding (`talker_capture.talker_binding`). Code2Wav
  has its own: session, profile, model revision and `num_audio_tokens`. The portable binding names
  the component kind, so a Talker image cannot be staged as Stage0, as Code2Wav or for another
  session.
- **Tokens.** Stage-1/2 prompts hold dummy zeros and codec ids, so ids are bounded by
  `num_audio_tokens`. Prompt embeddings are not allowed (the model builds them).
- **Code2Wav frontier.** The chunk adapter replaces the prompt with each chunk, resets
  `num_computed_tokens` and leaves `_all_token_ids` at the pre-warm placeholder (H100: 1 id, prompt
  27). The rule: the current chunk is the prompt and is computed whole; no output ids.
- **Code2Wav worker prompt length (patch 49).** `GPUGenerationModelRunner._update_request_states`
  assigns each chunk's prompt to the cached request but never recomputes `num_prompt_tokens`;
  `InputBatch.add_request` derives its own length. The stale value is engine state: it is captured
  as-is and restored exactly. The AR runners keep it exact, so Stage0 and the Talker still require
  `num_prompt_tokens == len(prompt_token_ids)`.
- **Seeded generator.** The Talker samples with `RANDOM_SEED` through vLLM's sampler, so the
  `CachedRequestState` generator is session state and is captured; the restored generator continues
  the source stream. The model-owned `_request_generators` must already be empty at the boundary
  (patch 44). Process RNG is captured with each request component, as for Stage0; it is staged,
  never applied.
- **Packed lists.** Stage-1/2 images pack homogeneous float or int lists of 8+ items as one exact
  float64/int64 vector (thinker hidden rows, prompt ids). Decoding restores Python lists bit for bit
  and refuses any other encoding of such a list.

## Buffer classification

vLLM-Omni keeps a `model_intermediate_buffer` on the native request and another on the worker.
`vllm_omni/worker/request_buffer.py` classifies every key; an unknown key refuses by name.

| Class | Keys | Source evidence | Treatment |
|---|---|---|---|
| state | `meta.streaming_condition_seq`, `meta.next_stage_prompt_len`, `stream_output`, `native_duplex`, `duplex.{data_plane,epoch,turn_id}`, Talker `audio_state` copy | the next condition must advance the sequence by one and reads the previous length (`_update_native_talker_prompt`, chunk adapter) | captured |
| turn | `ids.*`, `prompt_token_ids`, `llm_output_*`, `hidden_states.tts`, `codes.audio`, other handoff `meta`; all Code2Wav chunk `meta` | the Talker worker merges payloads key by key (`_update_intermediate_buffer`), so an omitted key keeps its old value and the next condition reads it (`ids.streaming_prompt_previous_codes`; llm2tts rewrites `meta.turn_end` for this reason) | captured; turn must be settled |
| step | `request_id`, `duplex_token_offset`, `duplex_prompt_len`, `_omni_*`, `generated_len`, `meta.num_processed_tokens`, `meta.resumable` | stamped by `OmniGPUModelRunner` before every model read; resume bookkeeping is carried, never read | captured; scalars only |
| identity | `global_request_id`, `request_id`, `meta.request_id`, `meta.req_id`, `duplex.session_id` | `build_duplex_intermediate_buffer`, chunk sender | captured; must name this request or session |
| derived | `duplex.session_config`, `duplex.runtime_config` | `_native_duplex_data_plane_metadata` copies the session's own configuration | **excluded**; SHA-256 commitment |
| asset | `codes.ref`, `meta.ref_audio_sr` | `set_ref_audio`; `ref_audio_data` is the same waveform as base64 float32 | **excluded**; content commitment |

The Talker's `_gpu_slot` is a process-local slot index and is refused in the buffer copy.

**Settled boundary.**
- Talker: the native and worker buffers name the same condition. The route also requires it to be
  the Talker's committed `condition_seq`.
- Code2Wav: `is_segment_finished` is true, and `last_chunk`, `stream_finished` and
  `tts_is_last_chunk` are true when present. Code2Wav drops its stream state exactly on the last
  chunk, and the route also requires that vocoder state to be absent.

**Restore inputs.** Staging requires a value for every commitment, matched by digest under its class,
with each supplied value used exactly once. Order, types and content must match. Commitments are
allowed only at classified buffer paths; one anywhere else (sampling, RNG, other native fields)
refuses before any supplied value is materialized, and sampling is rebuilt before binding. The
Code2Wav connector endpoint (`payload_sender_info`) is validated, never copied, and staging requires
the target's own endpoint; verification compares the staged request with it. A Talker route refuses
when the model holds no committed condition. `describe_request_component` lists the commitments to
supply, value-free.

## Routes

- `omni_capture_talker_request_component` (stage-1 core) and
  `omni_capture_code2wav_request_component` (stage-2 core).
- Both run only from a paused local core with no queued work. They pass the scheduler's own request
  to one worker call, so they require the in-process executor; Stage0's check is shared as
  `stage0_capture.require_local_executor`.
- Talker: the frozen stage-1 policy and the scheduler page plan are rechecked around the copy.
- Code2Wav: the frozen stage-2 policy, an idle owner thread and no per-request vocoder work.
- Results carry false checkpoint, admission and install claims.

## Evidence

- `infra/engine/tests/test_stage12_request_component.py`: 44 tests, run on all four KV layouts of
  the shared fixture (176 cases). They cover round trips, every named refusal, cross-profile and
  cross-session staging, endpoint rebind and verification, packed-list canonicality, commitments
  planted outside the buffers, the Stage0 golden and both routes through the real worker/core
  methods and `UniProcExecutor`.
- An independent read-only review found one high issue (a forged component could plant
  commitments outside the buffers and force repeated materialization of a supplied value) and
  three smaller ones (an unnamed `TypeError` on a non-integer condition sequence, a vacuous
  route check without a committed condition, an endpoint not re-verified after staging). All four
  are fixed with tests. Its suggestion to tie Code2Wav `all_ids` to the prompt length contradicts
  the H100 shape; the pre-warm rule is documented in the code instead.
- Full suites: 1,483 engine CPU, 269 validation and 69 adapter tests pass.
- Patch 48 re-applies on base + 0001–0047 and reproduces all six files; patch 49 re-applies on top. The owner ledger checks
  clean (84 owners, 919 fields).
- The ADR-055 package declares the two request captures, routed to the new utilities and bounded
  at 64 MiB. The tier stays `RESIDENT_ONLY`: capture is not durability.

## Not done

- Restore routing: worker registration of the staged requests, Code2Wav chunk-receiver
  re-registration with the new endpoint, and one atomic activation across stages.
- Process RNG activation.
- **Stage-1 sender stream record (newly identified gap).** `tts2code2wav_async_chunk` keeps its
  per-request record in the stage-1 transfer manager (`cache_epoch`, `chunk_seq`,
  `last_closed_condition`, `last_terminal_turn`, left context). It fences stale outputs and orders
  Code2Wav chunks. It is connector-owned session state that no request component covers yet.
- Tensors inside the request buffers restore on CPU, as for Stage0. The Talker's buffer
  `audio_state` is a stale copy; the model's own store wins on read and is restored by the
  model-state component.
