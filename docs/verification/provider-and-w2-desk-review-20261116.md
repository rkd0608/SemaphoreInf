# Provider portability and W2 desk review

2026-11-16. Inputs: [Plan 18](../plan/18-platform-blueprint.md),
[ADR-082](../adr/0082-machine-provider-boundary.md), and the
[W0/W1/W2 acceptance log](../plan/testing-18.md). No account quota, capacity,
credentials, or environment were queried for this review. No cloud action or
change to the staged order follows from the catalog findings.

## CORE-06a: candidate, with selection still open

| Requirement | EC2 target | Nebius comparison |
| --- | --- | --- |
| Exact shape | AWS lists `p5.4xlarge` with one H100, 80 GiB of accelerator memory and 16 vCPUs. It is the current candidate for one dedicated worker. [AWS specification](https://docs.aws.amazon.com/ec2/latest/instancetypes/ac.html) | Nebius lists an 80 GB single H100 preset, `1gpu-16vcpu-200gb`, in `eu-north1`. Its published US regions do not list H100. It cannot be substituted in the same US placement profile. [Nebius types](https://docs.nebius.com/compute/virtual-machines/types) · [regions](https://docs.nebius.com/overview/regions) |
| Idempotency and placement | The current adapter binds one client token to the request and pinned subnet/zone. AWS treats explicit subnet or AZ as zonal idempotency; never retry into a different zone with the token. The adapter still needs an explicit numeric launch-template version and verification that the launched resource carries it. [EC2 idempotency](https://docs.aws.amazon.com/ec2/latest/devguide/ec2-api-idempotency.html) · [launch templates](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/launch-instances-from-launch-template.html) | The API advertises an idempotency header; operation status and request-to-instance recovery need adapter evidence. [Nebius API](https://github.com/nebius/api#idempotency) |
| Identity and routing | Local proof binds enrollment to the allocated instance, observed private address and expected ingress ports. W0 must prove the TCP and UDP paths in AWS. [Local proof](local-worker-private-route.md) | The compute schema supports private interface addresses, labels and a service account. Those fields don't establish one-instance proof-of-possession or the private TURN path. Do not enroll from a self-reported IP or use a shared account token as proof. [Nebius instance schema](https://docs.nebius.com/terraform-provider/reference/resources/compute_v1alpha1_instance) |
| Termination | Keep quota held until the exact VM and owned children are terminal. Use direct observation when tag inventory lags. Stopped is not terminated. [EC2 consistency](https://docs.aws.amazon.com/ec2/latest/devguide/eventual-consistency.html) · [instance state](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_DescribeInstances.html) | Verify the exact VM is gone and its owned disk and network resources are separately settled. An operation receipt or a stopped state is insufficient. [Nebius instance API](https://github.com/nebius/api/blob/main/nebius/compute/v1/instance.proto) |
| Supply and total cost | At freeze, pin one offered AZ and check applied P-family headroom, available supply, exact Linux On-Demand rate, AMI, root and cache disks, registry/artifact transfer, network and shared staging costs. | Project availability, the equivalent price and storage/network terms, and identity and cleanup remain unverified. A different region changes both latency and estate assumptions. |

The [prior Modal Moshi proof](s3-moshi-result-20261108b.md) ran native Opus
on H100 with snapshots of 4 MiB idle and 17,745 MiB during the probe.
That makes it a candidate to evaluate for this device class; it does not pin
a new registry image or establish EC2 driver, memory-margin, latency or cold
start results. The historical S5 proposal remains historical. The hosted
canary and lead customer workload are still open.

## PROV-05 through PROV-07

| Item | Evidence in this checkout | Next concrete gate |
| --- | --- | --- |
| PROV-05 | EC2's CPU recipe checks the agent digest, Docker user namespace mapping and init process; EC2 user data checks the digest before starting the agent. | Extract the provider-independent preflight, keeping package installation/image creation in the EC2 builder. Define the GPU image manifest (driver/toolkit/CDI and exact device) and refuse mismatches before admission. Do not advertise GPU readiness from a CPU fixture. |
| PROV-06 | The allocator distinguishes definitely-not-created from uncertainty. EC2 recognizes capacity and quota error codes as definite rejection, but the controller has no stable reason type for them. | Introduce fixed reasons for capacity, quota, invalid profile and ambiguous outcome without weakening release fencing. Assert the quota and capacity distinctions survive a controller pass and appear in bounded diagnostics. |
| PROV-07 | EC2 tests simulate HTTP responses for launch, observation and teardown, and CORE-05e has broader fake fleet faults. The W0 runner shows scripted create/list/inspect/terminate and direct cleanup checks in simulation. | Pull one reusable runner around the narrow machine contract: exact-request binding, no duplicate on lost acknowledgment, false-absence refusal, verified route binding and terminal parent plus children. Run it with EC2 recorded responses first. The live smoke belongs to its approved staging window. |

## W2 preflight dependencies

1. Bind the Linux/amd64 worker agent and exact GPU AMI/launch profile to the
   single-H100 candidate. Prove the restrictive container configuration,
   single-device visibility, health and baseline reset with the dedicated
   CUDA canary. Wire the preflight into the existing prepared-worker gate,
   which currently refuses GPU revisions.
2. Prepare one pinned real voice image and immutable weight manifest for the
   existing artifact path. Compare cold and warm cache only after the verified
   EBS attach/mount and detach lifecycle in [ADR-065](../adr/0065-organization-cache-volumes.md).
   Preserve the approved transport and require fresh decoded output and exactly
   one settled row for each of two generations.
3. Add OPS-09 observations bound to the discovered GPU and allocation/replica.
   Join INTEL-01 and INTEL-03 fixture decisions to independent outcomes under
   INTEL-08 before learning influences placement. Keep fixture evidence separate
   from single-GPU and two-VM results.
4. Freeze the exact provider, workload, fault schedule, stop conditions, full
   rate estimate, and cleanup verification. W2 needs its own approval;
   the W0 authorization is for its CPU rehearsal.

No provider is selected by this note. None of these desk checks qualifies the
GPU workload or licenses a second adapter.
