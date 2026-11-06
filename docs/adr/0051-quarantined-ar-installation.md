# ADR-051 — Register a parked native AR request while keeping the target quarantined

Status: Experimental source implemented and CPU-tested, 2026-11-05. Extends
[ADR-050](0050-native-ar-request-state.md); full recovery and GPU qualification remain open.

## Selected-path requirement

Detached request/RNG and fresh KV pages cannot accept a native streaming continuation until scheduler
and worker owners are installed consistently. Native waiting-for-streaming-input requests belong in
`kv_holding_waiting` and `deferred_waiting`, with the waiting-input counter incremented. They do not
need a runnable InputBatch row while parked; the native next-input path rebuilds that row from cached
state. Creating a runnable row at installation would add unnecessary work and weaken quarantine.

## Decision

Add private `worker/ar_restore_install.py` with NativeARInstallation. A trusted caller retains an
exclusive target input/output/lease gate for the transaction's lifetime. The class accepts an already
verified native KV reservation and its staged metadata. It requires the selected synchronous
OmniARScheduler, native queue dispatch, PAUSED_ALL, empty relevant queues/maps/batch updates, no pending
native work, matching loaded configuration/worker wrapper and an idle output registry. Unknown or
incompatible state refuses. This helper is not yet wired to a native/public all-stage restore utility.

Before installation, verify mutable staged owners against the original request-component digest.
A fixed native Request shadow normalizes only its staging status/computed frontier for that check;
physical target page IDs are intentionally excluded. Preserve the staged process RNG in the commitment,
without applying it to the live process. Changed causal tokens, tensors or private RNG must not install
against the old KV component. Coherence across separately captured component generations still needs
the future all-stage barrier/manifest; equal identities/frontiers alone cannot establish it.

Register the actual native Request/CachedRequestState, fresh target page IDs and intermediate-data
aliases. Set WAITING_FOR_STREAMING_REQ, its empty streaming queue and the exact waiting-input counter,
then use native `_enqueue_waiting_request` to establish both blocked/holding memberships. Verify owners
and retained page ownership after synchronization. Leave InputBatch empty, process RNG unapplied and
the target paused/nonemitting. No method activates the model or grants platform authority.

The KV transaction has an explicit installed phase. Its standalone discard refuses registered owners.
A confirmed parked installation can detach its queue/map references while quarantined, return the KV
transaction to the isolated phase, and invoke verified zero/native free. Partial writes, changed owners,
failed fences or ambiguous cleanup retain uncertainty and capacity; no blind retry or destructor frees
state. A positive installed receipt revalidates the registered owners rather than returning cached
success after another actor has changed them. Reconciliation of an uncertain installation remains a
separate controller requirement, not an automatic rollback claim.

## Native continuation boundary

The CPU test calls actual Omni/native add/update methods, allocates the extra native page needed by
the append and executes the native worker streaming update/InputBatch builder. It verifies tokens,
computed frontier, physical page row, sampling settings and retained generator identity/state. This
executes metadata transformations only, with scheduler pause restored and no model inference or
production activation. A parked-only receipt cannot certify a request advanced by this external code.

The pinned native worker updater does not replace mixed token/embedding masks on append. This
installation path therefore refuses non-None prompt masks, even though the portable request codec
can stage them faithfully. Supporting that native continuation requires a separately tested change;
it must not silently inherit support from a successful component round trip. Runtime compatibility
for the actual MiniCPM candidate remains to be attested.

## Evidence and remaining gates

[CPU evidence](../verification/quarantined-ar-installation.md) covers the parked lifecycle, native
next-input preparation and failure retention. Runtime construction/configuration, authority and device
fences remain isolated. No weights, full serving engine or CUDA execution is exercised.

Next: actual Thinker/audio-stage apply, all-stage authority/frontier/state validation and activation,
process RNG installation, native/runner control wiring and useful model continuation. Independent
whole-session release verification, private heard-context/memory probes, runtime/image/harness work
and approved bounded GPU qualification remain open. This ADR adds no model class, new acceptance gate,
compute permission, or promise of a final fix before hardware testing.
