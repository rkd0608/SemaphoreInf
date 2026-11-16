# Local provider profile catalog and placement proof

2026-11-16. [ADR-080](../adr/0080-provider-profile-catalog.md) was exercised with
the compiled Go packages, PostgreSQL and a simulated EC2 HTTP transport.

| Check | Observed result |
| --- | --- |
| Catalog and provider registry | The controller loaded and selected a named EC2 profile and its declared price. It refused duplicate profile names, unknown providers, a missing selection, mixed provider selection, invalid zone and GPU declarations, negative pricing and an unexpected credential field. Existing EC2 environment configuration passed. |
| Exact placement | Simulated EC2 refused GPU mismatches, a matching GPU shape while slots are CPU-only, and WebRTC without an ICE UDP port. A valid CPU request sent the configured availability zone, and an independently observed instance in another zone did not match the allocator placement. |
| Allocation fence | Real PostgreSQL refused both active and staged incompatible revisions before creating any intent or calling the injected provider. The scaler counted the refusals and kept running. A matching profile recorded the exact prepared revision and allowed one create. |

The focused race suite and the full `go test -p 1 -race -count=1 ./...` suite passed
at base `ddae5d495639` with the profile changes. The full run used PostgreSQL, MinIO,
Docker, Chrome and the compiled CLI. Vet passed and both wrappers confirmed cleanup.
EC2 requests and observations were simulated. Live profile validation and GPU worker
qualification have their own gates.
