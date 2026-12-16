# Reviewed retained-host registration and qualification preparation

December 15, 2026. Local implementation and preparation only. No VM was registered
against a live provider, no host installed, no GPU used and no paid resource launched.
This follows [the bootstrap/observer slice](nebius-retained-host-20261215.md) and the
accepted Plan31 M3 bounded same-org host-reuse comparison.

## Why these checks exist

Registration binds a provider VM to one organization, controller incarnation,
physical profile, private network, resource budget and exact host bootstrap. It
prevents an arbitrary machine or stale controller from becoming usable capacity.
GPU qualification checks actual device access and clean GPU reuse. Isolation checks
that allocation payloads, secrets, writable state and traffic cannot cross into the
host or its sibling. Restart qualification checks that losing the controller,
supervisor or machine cannot resurrect stale authority, duplicate work or mark
uncertain capacity free. Retaining a host is useful only if reuse keeps those rules.
These are finite safety/behavior gates, separate from startup latency and cost proof.

## Registration path

`hostpool` configuration accepts optional `retained_hosts` entries; omission keeps
its earlier warm-capacity behavior. Each entry contains:

- `profile`: the complete Nebius RetainedHostProfile, including reviewed image,
  preset, network ID and ready security-rule fingerprint.
- `worker`: the exact private sharedWorkerConfig used by `nebius-host-bootstrap`.
- `organization`, `hourly_cost_micros`, and `limits` (existing HostLimits JSON:
  `Machines`, `GPUs`, `HourlyCostMicros`). Unknown prices keep economics unqualified.

All entries validate offline before any SDK/credential loading, share one exact
pool limit policy and match the pool's physical class/placement/GPU type. The
controller factory rejects duplicate host IDs/references and bounds the list to16.
HostSpec is derived from those inputs, including the worker's canonical config
hash; it cannot silently diverge from the bootstrap. Runtime credentials never
appear in the catalog or registration inputs.

The existing allocator joins its controller lease, then the provider's
`BindController` reuses existing owner-recovery rules and independently inspects
each listed VM with the same image/network observer as enrollment. The inspection
must finish within15s per host and the controller lease must still be live at the
transaction; an expired lease refuses. Registration runs under that existing
controller, not a separate command joining/fencing it.

`Store.RegisterReviewedHost` atomically applies organization/pool budget accounting
and binds an existing VM in `booting`. It creates no VM, records no provider-create
issued marker, and does not make capacity ready. Idempotent repetition requires
identical spec, ref, epoch and limits. Unknown physical creates, quarantined/retired
hosts and stale controller/host epochs refuse; operator intervention cannot erase
uncertainty through this path. Existing provider-ref uniqueness also applies.
Authenticated API enrollment and matching device inventory remain required before
allocation placement. There is no registration HTTP endpoint for customer callers.

This is trusted controller configuration, not permission to admit an arbitrary
profile or launch hardware. Keep the optional list absent until the exact host,
image/runtime, network policy and source review are complete. A registration failure
can leave an earlier successfully registered entry booting; it does not release or
pretend to roll back that capacity. The first qualification selects one host.

## Offline qualification packet

The new command reads local files, hashes them, validates exact binary/runtime pins
and writes a new private JSON preparation packet. It has no execution mode and
performs no SDK, database, SSH or provisioning work:

```sh
sema-app retained-host-qualification \
  --pool-config /private/operator/hostpool.json \
  --binary /private/operator/sema-host-agent-linux-amd64 \
  --gpu-profile /private/operator/gpu-runtime.json \
  --probe-spec /private/operator/one-gpu-probe.json \
  --output /private/operator/host-qualification.json
```

This pool-config is the standalone hostpool `config` object from the provider
catalog. Select exactly one reviewed pre-provisioned host, a one-GPU probe matching
its GPU type, and an immutable probe image reference. The binary must be the Linux
binary baked into the reviewed image, not the macOS preparation CLI. The private
bootstrap credential is deliberately excluded from the packet. Every row remains
`pending`; the packet explicitly records `prepared_not_executed`, pending live
provider observation, required source review and `not_granted` paid authorization.
It is not an automatic approval, runner or qualification receipt.

| Row | Exercise | Required observable result |
|---|---|---|
| identity | Independent full VM/disk/network read, register, then enroll actual agent | Exact pins/epochs; booting before enrollment; ready only after authenticated inventory |
| gpu | Two successive useful one-GPU allocations on the same host | Assigned UUID/CDI and effective device permissions; distinct allocations/processes; no remaining GPU process and baseline memory within frozen tolerance before reuse |
| isolation | GPU allocation plus a same-org CPU sibling using synthetic canaries | Effective cgroups/userns/mounts; CPU sibling cannot open GPU devices/socket; host/sibling secrets/payloads inaccessible; denied metadata/sibling/unapproved traffic; allowed serving; writable state absent on reuse; surviving sibling useful output |
| cleanup-fault | Leave test-owned GPU work or cleanup residue | Release remains unconfirmed; devices/reservations held; further placement refuses; never reset/kill sibling GPU work; only independent clean readback permits release |
| controller-restart | Restart controller during active test allocation | Old epoch fenced; same physical host adopted; no duplicate accounting/work; surviving useful output |
| agent-restart | Restart host supervisor during active allocation and after clean release | Actual state reconciled; expired/fenced tokens rejected; interruption retained; useful next allocation or explicit fail-closed quarantine with held capacity |
| host-reboot | Reboot selected VM only after execution approval | Provider identity rechecked; stale authority rejected; no free devices before clean readback; useful next allocation or explicit quarantine; all interruptions/failures/resource time retained |

The single-GPU path can test denied GPU access from a CPU sibling. It does not prove
filtering between two GPU allocations on distinct physical devices; that requires a
separate multi-GPU profile/row before making that claim. Likewise, fail-closed
quarantine after supervisor loss proves safety, not successful recovery or session
continuity. Do not turn a quarantined run into a performance success. Preserve host
state, failed logs and reservations for diagnosis; no deletion/reset to make a row
pass. The systemd unit alone proves none of the restart rows.

Use synthetic canaries, not real customer payloads/secrets. Bound each exercise to
the selected test host/allocations, retain raw machine and database readback, source/
image/config pins, all offered work and outcomes, and explicit cleanup/retention
receipts. Startup/idle cost, misses, failures and interruptions remain in the later
A/B comparison. No automatic VM teardown is authorized by this plan.

## Local checks and remaining inputs

Real temporary PostgreSQL/race checks pass for registration atomicity/idempotency,
no early readiness, ref/spec/epoch refusal, rollback, unresolved-create refusal,
stale controller fencing and racing pool caps, plus the existing host lifecycle
checks. The private server was stopped and its harness registration settled.
Focused observer/API/manager/bootstrap/configuration race checks and vet pass.
The offline packet tests keep all rows pending and reject binary/probe/GPU drift.
The compiled public CLI smoke test initially found both new command names missing
from the top-level registry. That wiring omission is fixed; public-entry tests and
actual compiled help for both commands now pass. macOS CLI and static Linux amd64
agent builds pass; Go emitted a nonfatal denied module-stat-cache write warning.
The companion JSON records source/log/build identities and proof limits.

No current live Nebius host/image/network readback or reviewed GPU probe image was
supplied in this continuation. Therefore no production host configuration was
invented, enabled or installed, and no fully frozen hardware packet is claimed.
The preparation command is ready for those exact reviewed inputs. Live qualification
still requires the existing exact-source review, fresh concrete paid approval and
resource ownership/retention controls. Reality Quest remains application acceptance
after the generic retained-host safety path, on its accepted service footprint.
