# ADR-027 — Experimental engine extensions for session qualification

Status: Authorized local development and implementation plan, 2026-11-04. No production image or
complete state capability is qualified.

Implementation update: [ADR-028](0028-engine-state-foundation.md) adds the first source-state primitives
and supersedes cleanup-only sufficiency below with independent worker/transfer absence verification.
Apply the entire patch series; the initial resource-signal patch alone is not a supported candidate.

2026-12-08 update: [ADR-136](0136-first-party-realtime-engines.md) widens engine extension from
experimental to product for first-party engines, which live in the separate `semafore-engines`
repository (Plan 33). This vLLM-Omni patch series stays experimental and is not their base.

## Decision and authority

The user authorized modifying vLLM-Omni to fit SemaphoreInf and asked for a careful scale plan.
This supersedes ADR-006's blanket no-fork restriction for **experimental engine-extension development**.
Retain the sidecar boundary, model-neutral platform contracts, immutable image/source pins and
conformance-on-upgrade requirements. A private extension is possible without an upstream merge.
No upstream publication, push, external message, paid build or GPU allocation is authorized here.

Keep upstream source in a separate checkout, with reproducible reviewed patches in `engine/`.
The platform repository contains the integration and patch series, not a second copy of the engine.
Use the exact reviewed release as the base. Keep extension development separate from the current
production candidate; do not change `infra/validation/pins.json` until an image exists and its identity
and behavior have been checked. A patch file is not a built image or a capability attestation.

The extension owns tensor/session mechanics only. Postgres retains platform ownership authority;
placement never branches on model names; unsupported state owners fail explicitly. New experimental
capabilities remain disabled until their actual implementation and required tests exist. Declaring
an interface, serializing a transcript or passing a test double cannot unlock the full GPU seal.

The implementation sequence and scale gates are in
[the engine/platform build plan](../plan/09-engine-and-platform-scale.md). Long-term private-fork
maintenance and any upstream contribution are later decisions, not automatic consequences of this work.

## Immediate safety correction

Inspection and isolated execution of the pinned engine manager establish that `session.closed` can
be emitted in a `finally` after failed stage cleanup, while the native admission slot remains held.
ADR-025's inference that an identity-matching terminal proves release was too strong.

The experimental patch adds `resources_released`: only successful runner teardown, stage cleanup
and slot release can set it true. The platform requires the literal boolean true for the exact native
session; legacy/missing/false values retain capacity. This supersedes the release-proof assumption in
ADR-025. It does not attest to whole-device free memory, zeroization or crashed-execution discovery.
The current unpatched image does not emit this extension and cannot satisfy the strengthened stop proof.

## Maintenance and qualification

Record base commit, patch hashes, image digest, dependency/deploy configuration, schema and conformance
results for each candidate. Review upstream changes before rebase; never carry a patch by blind context
matching or silently downgrade snapshot schemas. Keep a reference image and a tested rollback path;
incompatible live state requires draining or an explicit loss policy. Full upstream runtime tests,
accelerator tests and our integrated fault/soak gates remain required before production qualification.
