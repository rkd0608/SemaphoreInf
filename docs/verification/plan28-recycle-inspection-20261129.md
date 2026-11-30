# Plan 28 R2 — One fresh container inspection per replacement

Date: 2026-11-29 ET. Scope: common replacement-container preparation in slice 3.
This is a CPU fixture comparison, not GPU or real Docker timing.

## Preceding slice-2 rehearsal

Operator run `/tmp/sema-public-import-verification.R4a199` completed with exit code 0.
The selected race suites passed in `appartifact`, `appapi`, `appdir` and `cmd/sema-app`,
including new retention SQL, job/API lifecycle, CLI public-source/reuse checks and the
existing PostgreSQL project upload/deploy checks. Submitted source hashes were unchanged.
PostgreSQL's shutdown is logged, its PID file is absent and the harness has no remaining
registration. This qualifies that selected local revision, not hosted public-CDN/model
serving or the later agent change below.

## Observed repeated work and change

The existing replacement path separately inspected the created container's exact image,
artifact bind mount, private-secret volume mount and full security profile. All four
queries concern the same stopped, newly created container. A replica with only a profile
check already used one query.

The new path reads one fresh full Docker inspection per created container. Image identity,
prepared-mount identity/access and profile checks use two typed validation views decoded
from those same bytes. The prepared-mount view retains an absent RW field as unknown and
refuses it. No inspection is cached across creates/recycles. The secret helper is a different
container and retains its own fresh inspection. Runtime-stop/state inspection also remains
separate because it observes a different lifecycle boundary.

All image, mount, capability, namespace, user and resource-limit checks remain. Artifact
bytes are still fully verified each create; a read-only customer mount is not treated as
proof of immutable host content. GPU sampling, memory tolerance, process-exit checks,
readiness and release/admission rules are unchanged. No model/engine branch is added.

The combined Docker call is charged to the first inspection's startup phase (image when
an exact image is verified); subsequent mount/profile validation is in memory. Individual
phase durations therefore redistribute; compare the full preparation subpath as well as
phase labels. This does not explain the earlier ~4.5-second GPU-baseline wait.

## Before/after evidence

The test executes the real container-preparation path with a fake Docker executable,
20 ms injected per inspection, a four-byte verified artifact and a placeholder secret
volume. No real container or engine starts. Five samples per arm used ordinary Go tests
without `-race`; the prior implementation was measured before editing its source.

| Measure | Before | After |
| --- | ---: | ---: |
| Docker inspect invocations, image + both mounts + profile | 4 | 1 |
| Fixture preparation median, ms | 365.259 | 224.006 |
| Fixture preparation min–max, ms | 322.076–377.769 | 200.031–315.412 |
| Samples | 5 | 5 |

[Raw samples and production-source hashes](plan28-recycle-inspection-20261129.json).
Elapsed time includes local subprocess scheduling and fixture work. This small synthetic
comparison is not an end-to-end recycle improvement, production tail estimate, cost saving
or extrapolation to any GPU. The robust result is eliminating redundant runtime queries
while preserving their validation gates.

## Regression checks

Focused agent tests passed with the race detector (10.230 s package result). They cover
wrong image/source/volume, writable or missing access, duplicate/overlapping/missing mounts,
unexpected mounts, privileged profile, malformed inspection, and changed profile at the
next replacement. Existing profile/ICE argument checks, baseline diagnostics, residue,
lingering compute processes, restart failure and cancellation checks also passed.
`go vet ./pkg/agent ./cmd/sema-app`, shell syntax and whitespace checks passed.

These tests used local subprocesses and fake devices/runtime responses. No GPU probe,
model payload, Docker daemon, cloud/provider operation or paid launch was used. All
registered local jobs settled. The operator wrapper now inventories `pkg/agent` sources
and includes these checks for a later combined rehearsal.

## Remaining proof

Actual Docker replacement and real GPU timing remain open. The GPU query path has not been
optimized: its contribution needs real per-phase/probe observations in the combined campaign.
Do not reduce release checks or skip host artifact verification on speculation. Worker source
changed, so a fresh pinned worker bake and exact-diff review are required before a paid run.
Warm-capacity experiment controls can now be prepared under Plan 28 slice 4, without choosing
new defaults before the cost-versus-waiting results.
