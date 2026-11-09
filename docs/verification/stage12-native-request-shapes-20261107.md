# Stage-1/2 native request shapes at the settled H100 boundary (2026-11-07)

Source: `gpu-settlement-capture-20261107a.json` (engine v0.45, one exact H100). The report comes from
the value-free `omni_describe_native_requests` diagnostic: names, kinds, extents, counters and
flags only. It contains no ids, text, audio or sampling values. These facts drive the Talker and
Code2Wav request components; nothing here is a codec yet.

## The same run also showed

| Component | Result |
|---|---|
| Stage0 settle and capture (Thinker, AR KV, AR request) | pass |
| Talker model state (`omni_capture_talker_component`) | pass, 5,679 bytes |
| Talker KV (`omni_capture_talker_kv_component`) | pass, 5,469,700 bytes |
| Code2Wav boundary evidence | refused: `stage_capture_execution_policy` |
| Resident resume, then distinct follow-up | answered and completed naturally in 58 s |

**Talker KV size.** 89 tokens × 20 layers × 12 KV heads × 64 dims × K/V × bf16 = 5,468,160 bytes,
plus metadata. This confirms the full-attention layout that `tts_config.attention_type` declares.

**Code2Wav refusal.** The frozen profile leaves stage-2 async scheduling to the engine default, but
the route required `False`. Patch 47 makes the policy per stage and accepts an empty async batch
queue. It is CPU-tested; it has not been re-run on hardware.

## Stage 1 (Talker): `OmniRequest`

- **Lifecycle:** `WAITING_FOR_STREAMING_REQ`, resumable, `session_id` none.
- **Frontier:** 65 prompt tokens, 90 total token ids, 89 computed tokens (one sampled token not yet
  computed), no in-flight or placeholder tokens, `max_tokens` 8,192.
- **Sampling:** `RANDOM_SEED`. A per-request generator is therefore session state, as it is for
  Stage0.
- **Not used:** `prompt_embeds`, `prompt_embeds_payload`, `additional_information` and
  `payload_sender_info` are all none.

`model_intermediate_buffer` keys:
- `ids` (`prompt` 4,067 ints, `output` 3, `tts` 1);
- `prompt_token_ids` (4,067);
- `llm_output_token_ids` (3) and `llm_output_text` (1 string);
- `hidden_states.tts` (a list);
- `codes.ref`, 96,256 floats: the reference voice, a shared asset by content;
- `meta`: turn start/end, `streaming_condition_seq`, `streaming_prompt_recompute`,
  `next_stage_prompt_len`, `ref_audio_sr` and similar;
- `duplex`: `session_id`, `epoch`, `turn_id`, `session_config` and `runtime_config` (the latter
  includes `ref_audio_data` and `instructions`);
- `global_request_id`, `stream_output` and `native_duplex`.

## Stage 2 (Code2Wav): `OmniRequest`

- **Lifecycle:** `WAITING_FOR_CHUNK`, resumable, `GREEDY`, 27 prompt tokens, 27 computed,
  `max_tokens` 65,536, no KV.
- **Connector endpoint:** `payload_sender_info` holds `host` and `zmq_port`. This is process-local,
  so a restore target must rebind it and never copy it.
- **`model_intermediate_buffer.meta`:** `chunk_seq`, `cache_epoch`, `left_context_size`, codec frame
  counts, duplex turn and epoch, last-chunk flags, and two 0-dim bool tensors
  (`is_segment_finished`, `stream_finished`).

## Consequences for the request components

1. **The Stage0 request codec cannot be reused as-is.** Its field allowlist, `WAITING_FOR_STREAMING_REQ`
   requirement and prompt checks fit stage 1 only partly. Stage 2 waits in a different state
   (`WAITING_FOR_CHUNK`).
2. **Each buffer key needs a classification:**
   - session state to capture (the token frontier, the generator, `streaming_condition_seq`);
   - derivable on restore (`duplex.session_config` and `runtime_config` come from the session's own
     configuration);
   - a shared asset (`codes.ref`);
   - turn-scoped (`llm_output_*`, `hidden_states.tts`, per-turn `meta`), which must be empty or
     settled at an idle boundary or provably unused by the next turn.
3. **Content-bearing keys.** `llm_output_text`, `instructions` and `ref_audio_data` carry user or
   session content. They belong in the encrypted component, never in any diagnostic.
