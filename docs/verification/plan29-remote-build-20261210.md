# Remote build implementation and paid qualification

2026-12-10 ET. Implementation and local evidence; no paid resource started, AMI baked,
cloud image published or hosted qualification claimed in this work.

The subsequent [AMI bake and GPU preparation](plan29-bake-gpu-preparation-20261210.md) adds
offline pinned bake packs, mandatory image-ingredient/readback checks and the separate
`pre-m0-remote-build-gpu` real-model row. Neither hosted row nor the bake has run.

## Customer path

`sema-app deploy --remote-build` captures source, uploads the immutable archive, and waits on
one durable deployment operation. It never invokes customer-side Docker or BuildKit. Existing
local builds and `--no-build` remain available. The remote builder is a disposable CPU worker;
the resulting hosted app can request the existing CPU/GPU and transport profiles.

The command uses the existing resumable artifact uploader or public import before registering
a weighted release. The operation binds the exact artifact manifest, source, deployment spec
and build-service configuration. Weights stay out of the build context and guest. After verified
OCI publication, the server adopts the image into the initial or candidate revision and performs
trusted, byte-verified weight preparation. The existing rollout reconciler handles readiness
and promotion. A disconnected client does not own those server steps.

Private `.sema/remote-deployments/` receipts precede submission and contain no grants, cloud
credentials or registry passwords. Repeating the same source recovers the existing operation;
`--new-build` explicitly requests another build after it finishes. A request key can recover a
lost registration response without reconstructing the old working tree. Changed source cannot
replace a still-running operation.

```sh
sema-app deploy --remote-build
sema-app deploy-operation find --org ORG --app APP --key KEY_FROM_RECEIPT
sema-app deploy-operation status --org ORG --app APP --operation OP
sema-app deploy-operation wait --org ORG --app APP --operation OP
sema-app deploy-operation logs --org ORG --app APP --operation OP --after -1
sema-app deploy-operation cancel --org ORG --app APP --operation OP
```

Logs are sequenced, replayable and bounded to 10 MiB per job. They require `logs:read`; a key
with deployment/status permission can still deploy without reading logs. Explicit log reads
keep their authorization refusal. Terminal control characters are removed from displayed build
output. Raw log pages encode bytes as JSON base64. Source policy **2** excludes `.sema` as well
as the existing credentials/weights exclusions. Old policy-1 manifests require fresh capture;
the reviewed CLI, API and guest binary must be upgraded together.

## Server and guest binding

The API opts in with `--source-root` and a credential-free JSON file named by
`SEMA_BUILD_CONFIG`. The file names these fields:

| Field | Required input |
| --- | --- |
| `profile` | `account`, `region`, immutable `image`, `subnet`, `security_group`, `root_device`, `namespace` |
| `ami_manifest_sha256` | Reviewed manifest digest covering base/kernel/packages, six binary pins, bootstrap/network recipe and supervisor public key |
| `supervisor_public_key` | Ed25519 public key baked into that AMI; the service uses its signer through `SSH_AUTH_SOCK` |
| `transfer_origin`, `transfer_listen` | Dedicated HTTPS origin and numeric private listener, on port 443 for the supplied network recipe |
| `tls_cert`, `tls_key` | Operator-owned certificate/key paths; guest OS trust must validate that certificate |
| `preparation_root`, `preparation_max_bytes` | Separate existing private scratch and explicit maximum bundle bytes; required to admit weights |

The source root must be durable private storage, separate from serving artifacts. A replicated
API must share retained source/export storage. The preparation volume must have capacity for
the configured concurrent bundles. Qualification uses one fixed API/build binding; no config
or IAM/network changes occur during its frozen run.

Only separate process-environment `SEMA_BUILD_EC2_ACCESS_KEY`, `_SECRET_KEY`, `_SESSION_TOKEN`
credentials reach the trusted supervisor. The reviewed launcher policy needs scoped lifecycle
and child cleanup plus inventory and `GetConsoleOutput`; qualification inventory additionally
needs `DescribeSecurityGroupRules`. No instance role, registry password, source grant or private
key is passed through EC2 user-data/metadata. Worker metadata is disabled in `RunInstances`.

The automatic supervisor claims queued work, renews independently of slow build/publication I/O,
and admits at most two unresolved builds globally and one per organization. It never repeats
an uncertain launch or guest command. Lost/expired attempts retain the slot and storage pin
until positive VM/child cleanup. Queued cancellations/expiry settle without launching. A job is
bound to its configuration digest; a differently configured supervisor cannot claim it. Keep
the original frozen binding available to reconcile its workers after a configuration change.

The AMI recipe installs a forced-command private SSH endpoint. Each fresh VM generates a host
key and publishes only that public key to its own console. The supervisor binds inventory,
account, instance, private address and console key before delivering one scoped grant on SSH
stdin. Missing/ambiguous console output refuses. Source and output grants are distinct. Only
the trusted external publisher has registry authority and adopts a verified exact OCI image.

The recipe requires six checksummed binaries, `supervisor.pub`, `transfer-ipv4` and `dns-ipv4`.
Rootless BuildKit uses a Unix socket, native snapshotter and fixed Linux amd64 target; the
profile has 4 CPUs, 7 GiB daemon memory, 40 GiB encrypted disposable root storage, a 20-minute
build limit and 30-minute guest service lifetime. A separate Terraform network module allows
SSH only from the supervisor group and HTTPS only to the transfer `/32` and at most 50 reviewed
public dependency CIDRs. Private/metadata egress is also blocked on the guest. VPC resolver DNS
is an explicit exception, not evidence of unrestricted private TCP access. Cache and build-secret
delivery remain outside ADR-124's initial remote profile.

Source/exports and logs retain their existing terminal windows and unresolved-cleanup pins.
Weight verification scratch is deleted on completion; expired orphan scratch is swept only
after two hours and a negative live-preparation lookup. A preparation interrupted by an API
process loss waits for its existing grant deadline before replacement, rather than reissuing a
live token. Its deployment deadline remains bounded. Model bytes are never executed on the API.

AWS reference behavior: [console output](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_GetConsoleOutput.html)
is instance-bound base64 output; [security group rules](https://docs.aws.amazon.com/vpc/latest/userguide/security-group-rules.html)
are allow rules, aggregate across attached groups, and do not filter VPC resolver DNS. The native
qualification reads every page and rejects extra/default egress, public ingress or another group.

## Local evidence and limits

- Full affected Go race suites passed; real PostgreSQL integration covers automatic dispatch,
  publication, failure/cancel, lost acknowledgement, log ownership, configuration fencing and
  positive cleanup. `go vet` passed.
- Real local BuildKit v0.30.0 ran the source-transfer/build/export/publication path. Daemon image:
  `moby/buildkit@sha256:0168606be2315b7c807a03b3d8aa79beefdb31c98740cebdffdfeebf31190c9f`.
  Official Darwin arm64 client archive SHA-256:
  `0ceb020e2e38bc54348230faa1f281b29cb78588552b8820f453deb3784f3acb`.
- The combined local rehearsal uses a compiled CLI with empty `PATH`, PostgreSQL, versioned
  MinIO, a loopback registry and real BuildKit. It uploads source/weights, adopts exact output,
  prepares verified weights, disconnects, and recovers without a second build. A GPU spec is
  preserved as data. A test agent supplies CPU readiness; no customer image or GPU is executed.
- Python harness validation: **1307 passed, 7 skipped**; focused new guards/index: **29 passed**.
- The existing private source/output and corrupt-OCI refusal regressions remain in that run.
  Terraform network checks use a mock provider; guest shell syntax passes. Those checks do not
  prove a booted AMI, real rootless RUN isolation or live provider cleanup.

The AMI recipe has not produced a qualified AMI. No real model/GPU deployment, hosted useful
output, private VM policy or independent developer run is claimed. Plan 29's broader named
environments, full supplied-image/weight operation and independent workflow gates remain open.

## Paid-run wiring, held

The unified offline index now includes **`remote-build`**, selecting
**`pre-m0-remote-builds`** in `infra/localstack/staging_suite.py`. It is opt-in and does not
change M0/default schedules. It requires `--keep`, pinned guest/network/workload sources and a
`plan29_remote_build` section, copied and validated by freeze:

- Exact service/config and AMI manifest hashes, namespace, AMI, AWS account/region, private
  subnet/build and supervisor groups, transfer IPv4, and reviewed public dependency CIDRs.
- One pinned public `docker.io/library/python@sha256:...` base, the existing pinned CPU weight
  fixture, and a reachable private control-plane TCP probe distinct from allowed transfer.
- `timeout_s` of 300-1800 and a wall-clock allowance of at least `4*timeout_s+600` seconds.

Before submission the runner checks the actual service identity and all security-group rule
pages. Each attempt first establishes that the private denial probe is reachable from the
trusted API host. The real build must then fail to connect to that destination and metadata.

The native cases are: weighted success with Docker-free disconnect/reconnect and repeated
deploy, Dockerfile failure, explicit cancellation during an observed RUN, and termination of
the exact observed running build VM. The success case checks the served image/revision, weight
preparation, useful output and usage. A foreign organization's key must fail status/log/cancel
access. Every terminal case requires operation cleanup confirmation and a full scoped provider
inventory with no tagged children. Missing/skipped/failing evidence cannot become qualification.

The future setup still needs a fresh reviewed image bake, independent network, persistent
storage, configured service/signing channel, current dependency destinations, exact artifacts
and explicit paid authorization covering these CPU build workers and faults. Nothing in this
document or the offline index authorizes execution. One real model bundle and GPU-serving proof
remain separate Plan 28/29/M0 gates; the CPU weight fixture does not substitute for them.
