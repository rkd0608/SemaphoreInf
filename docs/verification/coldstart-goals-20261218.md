# Semafore startup goals, December 18, 2026

The user reaffirmed the black-box platform direction in ADR-056. Customers can bring their own container and app spec. A catalog entry, engine adapter, warmup hook or snapshot must remain optional. Use Reality Quest as a regression workload. Keep application names, model-specific commands and image pins out of scheduling and launch logic.

## Proposed engineering targets

Measure from customer demand through the first meaningful application output, including queueing, admission and fallback. Use the workload's own validator, such as a playable audio frame, valid vision answer or first generated token. Record the first byte separately. Start from a deployed revision and report first deployment, import and preparation separately.

| Starting state | Target | Purpose |
| --- | --- | --- |
| No provisioned GPU, unseen image | Report full latency by compressed bytes, weights and GPU count | Track misses without hiding provider provisioning |
| Enrolled host, cached files, fresh process | 15 s p95 for representative single-GPU 8B workloads | Plan 37 warm-host goal |
| Enrolled host, compatible local snapshot | 5 s p95 on qualified workloads | Stretch goal requiring restore and correctness tests |
| Already serving | Measure application deadline success | Reality Quest camera needs a complete game result within 1.5 s including client overhead |

Vendor measurements use different boundaries. [Modal](https://modal.com/blog/gpu-mem-snapshots) reports 5 s P0 for a 0.5B model with snapshots. This is a directional comparison only. No shared industry p95 threshold is assumed.

## First experiment

On the [measured stage case](coldstart-baseline-20261218.md), aim for an image phase under 30 s and under 6 minutes from allocation to admittable. Holding all other timings constant, eliminating the 239.869 s residual image wait leaves 317.484 s. Larger boot images may increase provisioning. Repeat with the correct HTTP client from the first process and include useful output. A single observation cannot establish p95.

The GPU bake accepts approved upstream images from a hash-pinned engine catalog for the selected GPU alongside existing fixture runtimes. Select exact upstream references in the existing prepull_images field and pin pkg/engines/catalog.json in the plan files. Omission preserves the ordinary path. Keep the app manifest verification and compatibility layers. A cache miss proceeds through the existing mirror pull. No private app layers or weights belong in a shared boot image.

Local validation passed 21 bake tests and offline plan validation individually for all three current H100 catalog entries. The [layer comparison](coldstart-layer-match-20261218.json) checked the public manifest hash, catalog index binding and deployed app manifest digest. All 40 base descriptors matched in order, leaving 11,190,487 compressed bytes. Actual layer reuse and elapsed savings require a new worker image and fresh stage run. No paid bake or deployment occurred in this step. The runner still refuses unresolved active resources.

## Broader qualification

Compare first-seen and repeated custom images, with and without separate weights, across CPU HTTP, streaming speech, vision, text generation and multi-GPU workloads. Exercise the supported transports including WebSocket and WebRTC. Include an uncatalogued runtime in each relevant comparison. Report p50, p95, sample size, failures, fallbacks, hit rate and idle cost by workload and starting state. Measure image download and extraction separately. Prioritize generic content-addressed layer reuse, tenant-scoped weight reuse and placement on already enrolled hosts. Confirm correct output, clean session state and isolation before enabling a fast path. Multi-GPU and custom runtime performance remain unqualified.
