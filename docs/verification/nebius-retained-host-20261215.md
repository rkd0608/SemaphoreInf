# Nebius retained-host enrollment preparation

December 15, 2026. Local implementation only. This advances the selected Plan31 M3
same-org retained-host path. No provider call, VM installation, GPU execution,
paid launch, cache reuse or startup performance qualification occurred.

`pkg/provider/nebiusprov/host_identity.go` adds a distinct retained-host profile.
The profile identity hashes the complete machine profile, exact network ID and
reviewed security-rule fingerprint. It requires private outbound-link networking.
The host-bound credential uses a separate HMAC domain from ordinary allocation
workers. The shared-worker reader now decodes its 64 lowercase hex characters
into 32 raw key bytes before proving the host challenge. Existing ordinary worker
proofs retain their ASCII-hex behavior. No deployed host credentials were migrated.

The API observer reads the instance, its actual managed boot disk, subnet, security
group and all security-rule pages. It checks project/name/host label, running and
non-reconciling state, platform/preset/service account, one private NIC without
aliases/public IP, one managed read-write disk attachment, exact source image and
size from Disk.Get, matching private network and exact ready rule specs. Secondary
disks/filesystems, repeated page tokens, duplicate rule IDs, missing pages and
partial/error results refuse. Provider read errors remain unavailable evidence,
never proof of absence. The policy fingerprint is deterministic protobuf rule
spec serialization, hex-encoded and sorted, then JSON-array SHA-256. It excludes
resource IDs/status and preserves rule priority/direction/protocol. Compute it
with `NetworkPolicyDigest` only after reading every page and reviewing the policy;
a matching digest alone does not establish that the policy is safe.

## Configuration and bootstrap

The API reads `SEMA_HOST_NEBIUS_PROFILE_FILE` (unset by default). It contains a
`RetainedHostProfile`: `machine` is the existing Nebius Profile JSON plus
`network_id` and `network_policy_sha256`. Offline validation precedes loading the
launch key or SDK. The observer uses the existing environment-only
`SEMA_NEBIUS_LAUNCH_KEY` and `SEMA_NEBIUS_SERVICE_ACCOUNT_FILE`. API host enrollment
also needs hosted organization/process-key configuration, hosted artifact storage
and the existing ingress CA cert/key. Missing prerequisites refuse startup.
It does not require an ordinary-worker identity observer to sign child ingress.

The offline command is:

```sh
sema-app nebius-host-bootstrap --profile /private/operator/host-profile.json \
  --config /private/operator/shared-worker.json --output /private/operator/host-cloud-config.yaml
```

The config is a private sharedWorkerConfig JSON. Its profile/placement come from
`RetainedHostProfile.Identity()`, its host epoch and provider ref from the reviewed
host registration, and its agent/runtime digests match the machine profile.
Paths are fixed to `/var/lib/semaphore/artifacts`,
`/var/lib/semaphore/host/state.json` and
`/var/lib/semaphore/host/launch-credential`. It emits a new mode0600 cloud-config
outside the invoking checkout and prints only the launch-config digest. The output
contains a host credential and must stay private/outside source control. It writes
private config/credential files, verifies the agent binary and installs a systemd
supervisor for the existing shared-worker. The baked image must already provide
Docker/userns remapping, the pinned binary and the qualified GPU/CDI runtime.
The command performs no provisioning, installation or SDK calls.

Before enabling a reviewed host, its durable HostSpec/limits, controller authority,
issued marker and observed provider ref must be recorded through the existing
`CreateHostIntent`, `MarkHostCreateIssued` and `ObserveHostCreated` boundary.
The HostSpec must carry the exact physical profile, agent/runtime/config digests,
organization, pool, resources, GPUs and placement. This change adds no operator
registration CLI or provider create adapter; ordinary `hostpool` remains the
virtual allocation provider. `HostAcquirer` remains available for a later qualified
physical adapter. An unregistered host cannot enroll. No profile is enabled here.

## Local evidence and next gate

Focused race regression checks passed in nebiusprov, appapi and sema-app, including
the existing Nebius conformance/private checks and host enrollment/shared-worker
checks. New tests cover the independent read path, paged policy, wrong image,
foreign attachment, extra disk, public address, shape and label drift, altered
policy, page error/loop, worker/other-host proofs and expiry. Bootstrap tests check
frozen config, private paths, raw32 credential interoperability and disabled/invalid
observer behavior. Vet and diff whitespace checks pass. The first sandbox attempt
could not write the default Go cache, and a later sandbox run could not bind test
loopback sockets; the successful race run used the existing temporary cache and
approved local loopback permissions. Source/log hashes are in the companion JSON.

Next: prepare the exact reviewed-host registration/bootstrap packet, then qualify
actual GPU/CDI/baseline, payload/secret/sibling/network isolation and supervisor/
agent-restart authority before performance claims or enabled profiles. The systemd
unit is preparation, not proof of reboot/re-enrollment recovery. Verified image/
weight cache reuse and snapshot feasibility follow. Fresh explicit paid approval
and the existing exact-source review gates still apply. Reality Quest remains
application acceptance on its selected model-service footprint.
