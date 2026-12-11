# Artifact bundles up to 32 GiB

2026-12-10 ET. Selected-path failure: Reality Quest's pinned
`Qwen/Qwen3-VL-8B-Instruct` revision
`0c351dd01ed87e9c1b53cbc748cba10e6187ff3b` declares 15 files totaling
17,545,914,364 bytes. The installed v0.1.0 CLI refuses the former 8 GiB
manifest cap. This change retains verified artifact delivery, separate from OCI images.

## Changed contract

- One manifest permits 1–256 files and at most **32 GiB (34,359,738,368 bytes)**.
  Negative sizes and aggregate overflow still refuse before addition. File paths,
  canonical identity, exact length/SHA-256 verification and immutable version receipts
  retain their existing rules. Valid manifests below the old cap keep the same identity.
- Public import admission permits four outstanding jobs and **64 GiB per organization**
  in queued/running/cancelling work, preserving room for two maximum-size bundles.
  Admission remains serialized under the organization lock; cancellation releases only
  the appropriate job's reservation. No database schema or existing rows are rewritten.
- Resumable hosted upload status reads all chunk listing pages within the manifest's
  part-count bound. A 32 GiB/256-file manifest can need 2,303 parts (16 MiB each,
  with an object for each empty file). The previous one-page assumption allowed only
  the former maximum of 767 parts. Repeated/missing continuation tokens and scans
  beyond the bound refuse; a missing or short part still stops contiguous progress.
- Object/blob receipts have a 16 MiB bounded reader, allowing 2,303 supported version
  identifiers of up to 1,024 bytes including JSON escaping. Preparation/worker grant
  replies and grant stdin have a separate 32 MiB cap for the expanded signed metadata.
  Ordinary CLI artifact replies retain their 256 KiB limit.

## Deployment and capacity requirements

These source changes do not update a hosted service or the published v0.1.0 release.
The CLI, API/preparer, placement copy service and worker CLI must use compatible rebuilt
source. Existing object stores must remain private and versioned. No live policy, endpoint,
capacity, source-host allowlist or storage inventory was checked or changed for this fix.

Managed remote builds still require an explicit `preparation_max_bytes` in
`SEMA_BUILD_CONFIG`, exposed as `weight_preparation_max_bytes` in build service information.
For this manifest the configured cap must be at least **17,545,914,364**, or **34,359,738,368**
for the full contract. A lower configured cap must still refuse. The managed preparer
runs up to two jobs concurrently, so operators must reserve their combined scratch demand
and keep headroom for the service, logs, image/build data and other consumers. No default
hosted cap or scratch allocation was silently raised.

Public import stages one file at a time and checks free scratch for the largest declared
file plus 256 MiB. Reserve independent scratch per runner; multiple processes cannot rely
on the same free-space observation. Its 90-minute fetch budget, two-hour durable job
window, lease fencing and five-attempt ceiling remain bounded. Worker/preparation grants
still expire after at most ten minutes. A larger supported manifest does not promise that
all networks can deliver it inside that budget. Keep measured throughput, placement-copy
budgets and worker readiness deadlines in the exact hosted freeze.

The worker's artifact directory must fit the full bundle plus retained verified blobs and
other revisions. These host files are mounted read-only; the container's strict-profile
1 GiB `/tmp` allowance is independent. Provider boot-disk/profile sizing must also account
for images, extraction, logs and the OS. Do not download the full model onto the operator
Mac to validate manifest metadata.

Build source limits and OCI export limits are separate: source capture remains bounded by
256 MiB of regular files / 272 MiB of uncompressed archive, and the verified OCI export
retains its 8 GiB archive / 4 GiB per-blob caps. Migration 0089's 8 GiB archive check and
`pkg/buildexport` are unchanged. Weights continue through artifact preparation.

## Local verification

The affected race suite passed: **75 test/subtest results passed, 2 skipped** across
`pkg/appspec`, `pkg/appartifact`, `pkg/appapi`, `pkg/directory/appdir` and `cmd/sema-app`.
Private loopback PostgreSQL exercised selected-model import admission, two 32 GiB
reservations, byte/count refusal, cancellation, durable leases and the CLI byte path.
The skipped tests were the optional MinIO versioned-preparation and hosted-upload fixtures.
`go vet` passed for all five packages; the CLI build and `git diff --check` passed.
The first sandboxed initdb attempt failed on shared-memory permission; its registration
was settled. The approved local retry passed and stopped PostgreSQL before settlement.

The complete Reality Quest spec **validates successfully**, with 15 files totaling
17,545,914,364 bytes; its largest file is 4,999,831,048 bytes. This is a metadata result.
Canonical spec SHA-256: `18d5341f219399a19dd0fbb888f46f8a86154e83156de2efb38662a7ac7ac02e`.
Raw spec SHA-256: `3fb75b037be77d7160752d1e29b6dc1c2eddc49dd3bdf10980f30883acce2f6f`.

Built CLI: `/tmp/sema-app-artifacts32-reviewed-20261210` (`dev darwin/arm64`, Go 1.27.4).
SHA-256: `ff8f2d10567cb0789bfb4579c1fb8dc0c440a9e2c1f1edf35b785f4714efaee6`.
The existing root binary and installed release were preserved.
Source base: `58b79456a29cad92a12dddabe431a325aba25463` as the base for the bounded reviewed change; Git refs identify subsequent publication.
Canonical source-file hash-map SHA-256:
`0d5ad72d3883d9ec03eb6aafa94db830b05a1fdfc646712adf9af9f284ee048c`.
The per-file identities and test/log references are in
`dist/artifact-limit-20261210/verification.json` (local, ignored artifact).

Maximum-size tests simulate metadata and part listings using shared fixture buffers;
they do not transfer or hash 32 GiB. Existing small-payload delivery, corruption, tenant,
retry/reuse, public import and placement tests verify the actual byte path locally.
No GPU inference, real full-model transfer or hosted qualification is claimed.

## Review follow-up, 2026-12-10 ET

The coordinator reviewed the concrete bounded delta and lifted publication hold after
two specific boundary additions. The focused race run passed 6 test/subtest results,
including missing/repeated pagination cursors and oversized valid-JSON grant replies
on both preparation endpoints. Vet and reviewed CLI rebuild passed. The first sandboxed
HTTP attempt could not bind loopback; its local registration settled. The permitted
local retry passed, and no job remains active from either verification wrapper.
