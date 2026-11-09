# v0.30 H100 settlement/capture diagnostic — result, 2026-11-06

This is the single authorized attempt (`turn_latch_diagnostic_authorization`, reservation
`6fc41b391a4c4976b889474634801e11`, $1.266667, one attempt, no retries) from the
[proposal](turn-latch-readiness-evidence-20261106.md). Raw report:
[gpu-settlement-capture-20261106c.json](gpu-settlement-capture-20261106c.json), SHA256
`23efede9cf03d14df4dabac4b7852925f585344644dda632194b760889c45f03`. Status: **fail** (no qualification claim).

## What happened

| Step | Result |
|---|---|
| CPU prepare, exact image (sandbox `sb-01M6S3SKS1YRYCRJC6QYQ4BPTB`) | pass: source/dependency hashes, bridge, binding and settlement canaries |
| H100 80GB startup (sandbox `sb-w1tZCz7jX5tJZqs4OxapW4`) | model server ready after 217 s |
| Serving/history, pre-capture turn | pass: 6 input chunks, 2 fresh naturally completed responses, simulated playback confirmed |
| All-stage keep-pause | pass: frontier `input_seq 8`, `accepted_model_output_seq 38` |
| **Initial worker readiness** | **held** (no refusal, so no latch evidence was emitted) |
| **Dedicated Stage0 host settlement** | **pass**: validated `settled` receipt bound to operation, lease/state generation, frontier, profile and request |
| Read-only Stage0 component export | **refused `audio_cache_byte_budget`** |
| Capture/resume/continuation | not reached; native close unconfirmed (as designed after a failed capture) |
| Cleanup | both sandboxes recorded terminated; GPU memory 4 MiB before and after |

This is the **first hardware pass of the ADR-054 settlement provider**: a real CUDA pending owner was
fenced, committed once and verified, with the receipt validated. It does not qualify capture, restore
or continuation.

## The v0.28 readiness refusal

Readiness held this time on the same profile, workload and probe. Two readings remain:

- The v0.28 refusal depended on the run, for example sampled turn behavior that ended a response
  without a committed `<|turn_eos|>`.
- An unobserved condition that this run did not hit.

Its cause remains **unknown**, so it is not considered resolved. Patch 31 stays in place so that a
recurrence reports the latch evidence. A future readiness refusal must be treated as that open
condition. It must not be retried blindly.

## New selected-path blocker: Stage0 component sizing

`capture_worker_component` calls `export_stage0_state` with
`CodecLimits(max_bytes=MAX_COMPONENT_BYTES)`, where `MAX_COMPONENT_BYTES = 64 MiB`
(`vllm_omni/worker/stage0_capture.py`). `_state_values` then requires:

    cache.length * num_layers * 2 * embed_dim * 4 <= limits.max_bytes

The pinned streaming audio encoder has 24 layers and width 1024, with up to 500 positions. Its
`StreamingAudioKVCache.history()` returns the **buffer's own dtype (bf16 on CUDA, 2 bytes per
element)**. The check therefore prices the cache at twice its real size and refuses any committed
length above about 341 positions. A full 500-position bf16 history is 46.9 MiB.

Correcting only the element size would not settle this. Context embeddings, the audio buffer and the
prepared inputs share the same fixed 64 MiB component cap (`component_byte_budget`). Longer sessions
would reach that cap through context growth. The hardware supplied an observed failure, which makes
the open item "bounded full-size transport/resource sizing" concrete for this path.

### Correction to specify before implementation

1. Price every tensor by its actual `element_size()` (the KV history estimate already does this).
   Never assume float32.
2. Replace the fixed 64 MiB worker cap with a bound derived from the frozen profile's declared maxima:
   - audio KV: `max_positions × layers × 2 × width × dtype size`;
   - context rows: `max_context_rows` against the actual model width and dtype;
   - audio samples and prepared inputs.

   Record the derived bound and its inputs in the profile lock and the capture binding. Capture
   should refuse a profile whose worst case exceeds the transport/host budget at startup or binding
   time, not mid-session.
3. Regression cases:
   - a full 500-position bf16 cache exports and round-trips on CPU;
   - a just-over-bound component still refuses;
   - a float32 cache is priced at 4 bytes per element;
   - a profile-derived bound mismatch refuses;
   - an oversized context refuses before any host copy.

   Keep the existing tensor-count, metadata and node bounds.

After that, a later bounded hardware attempt would exercise capture, resident resume and fresh audio.
That attempt needs new authorization, because the ceiling is fully reserved: $58.676662 of $58.676662.

## Budget and resources

Total reserved compute is **$58.676662**, equal to the raised ceiling. No allowance remains.
`actual_billing_verified` is still false. There are no active resources. Termination is taken from
the launcher's recorded confirmation. No independent Modal API listing was made after the run.
