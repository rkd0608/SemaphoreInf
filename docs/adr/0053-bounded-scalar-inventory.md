# ADR-053 — Bound scalar inventory work independently of metadata size

Status: experimental source correction and CPU regression verified, 2026-11-06. A bounded H100
retest is underway; no full checkpoint or production qualification follows from this change.

## Observed failure

[The owned-turn GPU attempt](../verification/gpu-checkpoint-20261106e.json) successfully submitted
six new audio chunks and observed two fresh, naturally completed responses in the same native session.
The live worker inventory then exceeded `state_inventory_metadata_limit` while recursively expanding
the CachedRequestState's scalar token sequences. The metadata-only diagnostic created an individual
node for every scalar, although their values were already redacted. The 32-KiB worker metadata bound
could therefore reject an ordinary request long before the declared context capacity.

## Correction

Patch 27 compacts containers of at least 32 exact immutable scalar leaves (`None`, bool, int, float)
into length and per-type counts. It emits no scalar values. Container identity/alias references are
preserved; tensors, arrays, tasks, arbitrary objects and subclasses do not become scalar summaries.
Mixed containers retain ordinary traversal and unknown-owner detection. The existing node, depth,
metadata, serialized-result and failure-poisoning limits remain.

A separate cumulative scan budget bounds collection work across all roots: 262,144 charged entry
visits by default, configurable only as an exact positive integer up to 1,048,576. A sequence reserves
two passes for classification plus fallback; a dictionary reserves three visits per entry for its
key/value traversal. Growth or length changes during traversal refuse rather than escaping the bound.
This is a finite read-only diagnostic, not a checkpoint value codec or host-heap/allocator measurement.

The diagnostic is constructed per inspection and discarded; its new counters do not become session
checkpoint owners. The causal owner ledger remains 84 owners / 915 fields. The ordered patch manifest
advances to v0.26 and the profile provenance lock is refreshed without changing deployment policy.
No complete inventory, release, recovery or admission capability flag is promoted.

## Validation

Large-scalar regressions failed on v0.25 with the same metadata-limit error. The fix passes 2,048-
and 40,960-element list/tuple/set/frozenset cases within the original 32-KiB metadata bound, preserving
aliases, content privacy and unknown mixed owners. Cross-root scan exhaustion poisons the result;
invalid scan limits refuse. Existing storage alias, unsupported tensor/layout, cycle, depth, node,
serialized-size, unknown-owner and live-task checks still pass.

All **1,072 full engine CPU checks** pass in 92.87 seconds, including patch replay and inventories.
All **69 validation-harness checks** pass. The harness also waits briefly for known pre-dispatch busy
owners only after independently verifying that native phase/generation remain unchanged and running;
unknown or uncertain effects never retry. Every refusal is retained in its final report. This is control
settling within one attempt, not an automatic GPU allocation retry.

The remaining hardware run must establish actual owned-state inventory/capture and post-resume model
audio. Full all-stage restoration, private heard context, release verification and continuous-hour
qualification remain separate unpassed gates.
