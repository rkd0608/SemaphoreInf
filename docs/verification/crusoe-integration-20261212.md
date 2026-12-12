# Crusoe integration checkpoint, 2026-12-12 ET

Writer claimed fresh released handover d1d15ab2d99bb38dc11f819d. User requests Crusoe integration,
reports requesting eight H100s, and supplies existing ~/.crusoe/config for API access. No keys
copied into repository, logs or worker configuration. No live resource mutations performed.

Implemented foundation: fixed-host signed HMAC API client, no redirects, bounded request/response
bodies, safe status-only API errors, strict project scope and quota decoding, and complete bounded
VM pagination with repeated-token/duplicate-resource refusal. Correct signing uses unpadded
base64url per Crusoe's official Python example. Local race/unit and vet checks pass; latest wrapper
sema-providers-ccvglx8u settled after child exit. No provider factory or creation/enrollment path is
enabled by this foundation. End-to-end integration is incomplete.

Read-only live discovery succeeded for organization ebd79c37-e598-4b32-b6d0-5d57176afd0f:
project organic-climate-111, ID a5e9b16c-20c0-47ee-b0c6-83a71477af82. Project quota fields use decimal
strings despite the published integer schema; strict decoding supports both without rounding,
overflow or treating missing facts as permission. H100 quota max/used/available are all0.
Custom images, instance templates, persistent SSD disks and persistent SSD storage also have max0.
H100 type returned in this project's complete type catalog: h100-80gb-sxm-ib.8x, num_gpu8,
cpu_cores176, memory_gb960. This does not establish physical capacity or access in every region.

Current app placement requires exact GPU count (pkg/appspec/placement.go AllowsGPU). Current
allocation is VM-bound and app/revision-bound. An eight-GPU VM does not satisfy the selected
one-H100 model profiles unchanged. ADR-131 accepts a generic shared-host direction but explicitly
says not built, with isolation, placement and performance qualification gates. User explicitly
instructed proceeding with the eight-H100 VM and reusable production provider architecture.
[ADR-138](../adr/0138-provider-host-capacity-and-workload-placement.md) records that direction,
the bounded whole-GPU/same-organization first path and the required shared-host implementation.
No application GPU-count, model or precision change is implied.

Remaining gates: durable host/assignment authority and multi-device worker execution; project
image/template/storage allowances needed by the final recipe; exact immutable image provenance
(VM template ID is readable, template currently exposes image names); network/boot image/profile inputs; full adapter lifecycle,
registry/enrollment wiring, fault conformance and actual reviewed GPU acceptance. Do not replace
image proof with a claimed startup-script hash or infer one-GPU quotas from the eight-GPU type.

## Capacity and production boundary checkpoint

Extended source adds typed whole-machine catalog/capacity reads, exact project/type/location
binding, strict GPU-shape matching and provider-defined quota joins. One eight-H100 VM consumes
two quota slices. Available-machine quota headroom is `floor(min(available,max-used)/num_slices)`;
missing/zero/overflowed slice facts, untracked/incomplete quota and conflicting capacity rows
never become permission. A positive stock counter is only availability, not exact inventory.

The live API returned identical repeated product/location rows. The first strict observer refused
them. After reading the whole raw response, we added conservative deduplication: exact facts
collapse without summing; different stock/quota/slice facts for the same location refuse the
observation. A credential-free recorded raw body is in
`pkg/provider/crusoeprov/testdata/h100-capacities-20261212.json` and exercised in tests.

The shared readiness contract now optionally reports physical `capacity`. Empty/unknown retains
the existing bounded-create behavior once required facts pass; a fresh definitive denial refuses
new starts as `capacity_denied`. Quota and its headroom remain independent. Existing freshness,
epoch, concurrency, failed-observation and reservation semantics are unchanged. This adds no
live permission and enables no Crusoe creation or enrollment.

Read-only live observation completed 2026-12-12T05:26:18Z. The complete filtered capacity result
covered three returned locations: `us-east1-a`, `us-southcentral1-a`, `eu-iceland1-a`. Every location
reported quantity0, num_slices2 and the same exact H100 quota type. Independently joined project
quota gave zero slices/zero machines. This is a current scoped result, not a global stock claim.
Complete selected-project VM inventory, custom-image list and template list were each empty.
No resource or permission changed. Supply reports explicitly keep image unknown; even positive
quota/stock fixtures cannot pass the shared launch gate without independent image proof.

Local verification: `go test -race -count=1 ./pkg/provider/... ./pkg/provisioning` and vet passed;
allocator supply/readiness/fleet/snapshot/quota regression selection passed. Final wrapper
`sema-providers-d481u0dj` settled after children exited. First broad attempt was blocked by sandbox
loopback bind restrictions in existing AWS/Nebius fake-server tests; the authorized local rerun
with loopback access passed. No real PostgreSQL, cloud lifecycle or hardware proof is claimed
from this regression selection. Live read-only wrapper `sema-crusoe-readonly-2yg9ggya` settled.

Tests cover two-slice conversion, partial-slice/zero-quota exhaustion, availability bounded by
max-used, zero physical stock independent of quota, missing quota mapping, numeric overflow,
wrong project/type/device count, incomplete shapes, missing/conflicting capacity and recorded
duplicates. Existing client tests preserve signing, byte/redirect/path/credential privacy controls.

Implementation sequence and acceptance are in
[Plan35](../plan/35-provider-hosts-and-workload-allocations.md). The
[prepared setup questions](crusoe-setup-request-20261212.md) identify external prerequisites.
Host sharing remains planned; adapter lifecycle, independent boot-image enrollment and end-to-end
GPU acceptance remain unimplemented/unqualified. No benchmark-specific or application-specific
provider behavior was added.

## Shared-host continuation

The user's subsequent instruction authorizes continuing generic shared-host execution while
provider answers are pending. Local durable host/assignment authority, whole-host preflight,
container GPU-device inspection and further Crusoe VM/template/operation readback are now
implemented and checked. See the [shared-host checkpoint](shared-host-authority-20261212.md)
for exact proof and remaining execution/adapter wiring. Crusoe launch and enrollment remain
disabled; no provider fact was replaced with a fixture or operator assertion.


## Authenticated runtime and generic acquisition continuation

The [subsequent runtime continuation](shared-host-runtime-20261212.md) implements the separate
host/child identity and execution path, warm placement, generic coalesced cold-host controller,
resource enforcement, physical exposure accounting and host-loss fencing locally. It supersedes
the earlier unimplemented-runtime statements here, without promoting their proof scope.
Crusoe still has no enabled physical create/lifecycle/enrollment factory while actual boot-image
provenance and private-creation semantics remain unresolved. Public v1/v1alpha5 documentation
was rechecked; a custom-image create parameter is not proof of what a returned VM actually booted.
A subsequent read-only refresh at2026-12-12T15:01:39Z again found0 quota headroom slices,
quantity0 in all three returned H100 locations, and empty selected-project VM/template/image
inventories. No resource or permission was changed; see the runtime receipt for raw-log identity.
