# Local provider preflight and conformance

2026-11-16. The first PROV-05 and PROV-07 slices and the PROV-06 error
contract were verified locally.

- **PROV-05.** The EC2 AMI script and enrolled worker share the Docker init
  and UID mapping probe. The AMI script and boot data keep the agent digest
  check ahead of execution. Simulated Docker and NVIDIA commands exercised
  the CPU path and the GPU manifest, including a daemon without remapping,
  a failed runtime probe, toolkit drift, and a different device inside
  the CDI container. The GPU AMI build and verification on H100 remain
  open. [ADR-086](../adr/0086-shared-worker-runtime-preflight.md)
- **PROV-06.** Simulated EC2 replies distinguish capacity, provider quota,
  invalid launch profile and ambiguity. PostgreSQL verified that a quota
  rejection left a slot available for another app in the same pass.
  The lost-surge and lost-scale-out scenarios kept uncertain intents charged
  until independent reconciliation. Prometheus reported the fixed reason
  without using provider response text. [ADR-087](../adr/0087-provider-create-outcomes.md)
- **PROV-07.** The reusable lifecycle check ran both a successful create
  and a lost reply after a committed create against the EC2 response
  fixture. It followed an empty page with a continuation token, found the
  same worker by cluster, allocation and instance, and verified terminal
  state and idempotent cleanup of a detached child. The directory's existing
  CORE-05e matrix covers independently injected allocator faults.
  [Shared check](../../pkg/provider/internal/conformance/machine.go) ·
  [EC2 fixture](../../pkg/provider/ec2prov/conformance_test.go) ·
  [Fleet matrix](local-fleet-acceptance.md)

The W0 script uses the approved CPU release to exercise create through the
controller, list by tag, inspect by exact ID, terminate, and verify tagged
teardown. It saves `w0-<transport>-machine.json` for each fixture and the
run-level teardown verdict. The simulated run produced both receipts and
refused a different allocation's tag before enrollment. The live W0
verdict and equivalent fixtures for a second machine adapter remain open.
[Testing 18](../plan/testing-18.md)

The focused adapter tests and full Go race suite passed with local
PostgreSQL and MinIO. Go vet, shell syntax checks, and the staging and
hosted CPU runner tests passed. All registered local verification jobs
were settled.
