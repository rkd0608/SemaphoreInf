# Reality Quest hosted Semafore pilot proposal

2026-12-10 ET. The user subsequently authorized deploying the Semafore stack. Exact
frozen-source/plan review and scoped live-change gates still apply; no teardown.
The latest suspension/GPU-route update below supersedes the original placement proposal. This follows the
[verified artifact-limit fix](artifact-limit-20261210.md).

## Bootstrap boundary

Reality Quest's Qwen3-VL service should deploy **through Semafore** as an ordinary
container/spec/artifact bundle. Semafore's own API, controller, gateways, database,
registry/storage and provider integration must first be bootstrapped using the existing
infrastructure code. The current platform does not bootstrap its control plane through
an absent instance of itself. The browser's camera/JPEG application remains a customer
client of the resulting authenticated HTTP-stream session endpoint.

The December 4 [pilot teardown record](semafore-pilot-20261202.md#stockholm-h100-launch-on-december-4)
and its linked `aws-teardown-verification.json` record removal of that run's AWS compute,
load balancers, database and pilot API/console DNS records. Shared landing/installer
records were retained. That is historical evidence, not a fresh complete account inventory.
Fresh local DNS lookups on December 10 failed for both `api.semafore.app` and
`console.semafore.app` with `nodename nor servname provided, or not known`.

## Recommended first placement

Reuse the existing IaC/runbooks and provider boundary with the selected H100 app contract.
No currently deployed Semafore stack is assumed; the user confirms none is deployed. Use AWS
**Stockholm (`eu-north-1`)** for the control plane, with one **Nebius `eu-north1` H100**
worker. Nebius documents `eu-north1` as **Finland**, not Stockholm; older repository
run names that call both Stockholm do not establish that they are in the same city.
[AWS region](https://docs.aws.amazon.com/global-infrastructure/latest/regions/aws-regions.html),
[Nebius regions](https://docs.nebius.com/overview/regions).

| Layer | Concrete proposed scope | Existing implementation |
| --- | --- | --- |
| Control plane | One API, one controller, one ClickHouse analytics host; one gateway for the first bounded single-user pilot (`gateway_count=1`). Use two gateways for the existing failover/M0 qualification topology. | `infra/terraform/staging/services.tf`; no new collocated process mode |
| AWS compute | Explicit `t3.small` service/relay types as the existing supported pilot baseline; review memory and measured CPU credit behavior before increasing traffic. With one gateway and no AWS worker builder, the offline resolver calculates 10 Standard vCPUs. | `staging_capacity.resolve`; budget is a proposal, not a live quota read |
| Database | Private encrypted PostgreSQL 17 Multi-AZ, proposed non-burstable `db.m6i.large`; freeze an actually orderable patch release and explicit D6 connection budget/readback. | `infra/terraform/staging/data.tf`, `staging_database.py` |
| Edge | Existing HTTPS ALBs, validated API/console hosts, private service network and NAT. The staging root also includes its TURN relay; do not assume an unimplemented switch to omit it. Qwen's HTTP stream does not itself need WebRTC/TURN. | `edge.tf`, `network.tf`, staging TURN module |
| GPU | One `gpu-h100-sxm`, `1gpu-16vcpu-200gb`, one session slot, `max_allocations=1`; retain the app's `H100`, `min_warm=1`, `max_replicas=1`. | `staging_nebius.py`, `pkg/provider/nebiusprov`, supplied app spec |
| Worker disk | Propose 128 GiB encrypted host disk, subject to actual image minimum and free-space readback; budget 17.55 GB of model bytes, OCI image/extraction, OS/logs and retained artifacts. Do not copy the old 60 GiB fixture size without checking this inventory. | Existing `disk_gib` profile setting, no new disk mode |
| Worker network | Existing ADR-120 private worker/outbound mTLS link mode, dedicated no-ingress worker SG and frozen destination allowlist. Hosted private-path proof is still open. | `worker_links`, `private=true`, `worker_path=link`, `resolve_private_egress` |
| Artifacts | Private versioned platform store, one verified placement copy in Nebius storage, then verified read-only worker mount. Pinned OCI image remains separate. | Existing import/upload/completion/placement/preparation path |

This is a minimal supported pilot topology, not a production HA claim. It excludes benchmark
load-client infrastructure, direct-control GPU machines, a second model/worker, an unrelated
GPU comparison, and a remote-build VM. The supplied image is already digest-pinned, so an
OCI build is not required merely to run this spec. Do not introduce a new all-Nebius control
plane, Kubernetes deployment or unqualified AWS GPU alternative to solve this bootstrap.

## Fresh read-only checks and limits

- AWS MCP service-documentation/skill tools are unavailable in this session. Local
  `aws-compute` and `aws-networking` skills and the existing runbooks were read; official
  region/capacity documentation was checked. No AWS SDK or IaC was changed for this proposal.
- The sandboxed AWS identity attempt could not reach the sign-in token endpoint. The
  same read outside that network restriction returned exactly:
  `Your session has expired. Please reauthenticate using 'aws login'.`
  That blocks current AWS resource, DNS ownership, quota, AZ and RDS orderability inventory.
  No other account/region check overrides this error; no sign-in was performed.
- The bounded Nebius `capacity resource-advice list --all` read, with browser opening
  disabled, returned exit 7 and no capacity receipt. URL-bearing authentication/network
  diagnostics were suppressed; no fresh available-GPU count is claimed. No interactive
  login, capacity reservation or create was performed.
- Historical Nebius cleanup-only resources remain registered under their original owners.
  They are not an available worker pool for this pilot and must not be repurposed or deleted.
- Capacity advice, even when restored, is timestamped advice and does not guarantee a launch.
  [Provider contract](https://docs.nebius.com/compute/virtual-machines/capacity-advisor).

## Exact prerequisites before a launch proposal can be approved

1. Restore operator read sessions separately. Read all relevant pages of the selected AWS
   account/region inventory and Nebius tenant/project inventory. Reconcile known retained
   resources, image quota and project/subnet/SG/service-account identities without changing
   them. Refresh H100 capacity advice and confirm AWS Standard quota, AZ offerings and RDS
   orderability. Choose final IDs only from those receipts.
2. Package current Linux platform binaries and bake/verify a worker image that contains the
   artifact fix, binding agent hash, GPU runtime/profile, image ID and root disk. The old bake
   has a different source identity. Freeze the actual image and permissions; historical
   bakes and local fixture passes do not qualify this image or Qwen model on GPU.
3. Review the scoped private-worker IAM/egress proposal and its host registry/storage/control
   dependencies. Existing Plan 27 live permission changes and private hosted proof remain
   open. The prior direct-control ingress denial is historical; do not work around it by
   opening broad ingress or reusing retained direct-control machines.
4. Prepare the exact current staging inputs, immutable artifact pack, database budget and
   read-only Terraform plan through `tools/with_staging_auth.py`; use the existing
   `staging_freeze.py`, `staging_boot.py`, `staging_nebius.py` and Terraform staging root.
   Fresh runtime keys and the database need fresh provisioning; the old disabled/pending
   deletion KMS key must not be reused. Plan review must enumerate DNS, certificates, IAM,
   resource creates and retention behavior before any paid apply.
5. Freeze source-host policy and CPU preparation/storage capacity. The current staging boot
   wiring enables public imports only in the `cpu-product-load` window and pins only
   `huggingface.co`; the generic API supports an explicit multi-host allowlist. An ordinary
   GPU pilot must explicitly wire the existing import capability and review the pinned file
   URLs and actual CDN redirect hosts. Out-of-list redirects must continue to refuse.
   This wiring is a remaining prerequisite, not implemented or silently broadened here.
   The largest selected file is 4,999,831,048 bytes; public-import scratch must have at least
   that plus 256 MiB available. The service root disk currently inherits the AMI size with
   no explicit volume size, so freeze adequate API scratch instead of assuming it fits.
   An operator CPU-preparation job also needs room for the full bundle and headroom.
   For managed remote deployment, explicit `preparation_max_bytes` must be at least
   17,545,914,364; a 32 GiB cap supports the full new bundle contract. The existing staging
   bootstrap does not itself wire `SEMA_BUILD_CONFIG`; do not assume managed remote builds
   are enabled. The existing trusted operator preparation command can serve a prebuilt-image
   pilot without provisioning a remote builder.
6. Review HTTPS/API/console DNS and Auth0 callback/organization-pilot configuration. Validate
   the applied health, login and CLI device flow before model deployment. CLI credentials
   belong only in the user's normal secure runtime flow, never in specs or evidence files.
7. After fresh explicit approval of exact paid scope and reviewed/frozen inputs, deploy and
   retain the platform (`--keep`; no automatic teardown). Then use the rebuilt Semafore CLI
   to import the pinned artifacts, create/deploy the supplied model spec, finish trusted
   CPU/placement preparation, and let Semafore allocate the single H100 worker. Verify
   ready/health plus one authenticated image request, actual model output, usage and session
   release. This first successful GPU request is still unproved. Leave a separately agreed
   retain/stop policy for the warm worker; `min_warm=1` represents continuing capacity demand.

No approval is being requested against placeholder inputs. The concrete execution packet
and saved plan must be reviewable before the final paid/DNS/IAM approval step. The source
fix, successful metadata validation and this bounded proposal can be reviewed now.

## Prepared recipe: server-side public import, prebuilt image

This recipe is **not executed**. It becomes executable only after the hosted prerequisites
and exact launch approvals above. It uses existing CLI/API commands, not a new deployment mode.
The credential-free local packet is `dist/reality-quest-hosted-20261210/`:

- `project/app.json`: a byte-identical copy of the camera repo's prepared spec.
- `project/artifact-source.json`: the supported source descriptor below.
- `recipe-inputs.json`: hashes binding the input spec, lock and complete inventory.

All 15 paths, sizes and SHA-256 values in `source-files.json` match `app.json`;
the pinned revision matches `source.lock.json`. The copied spec also validates with
`/tmp/sema-app-artifacts32-reviewed-20261210` and canonical spec digest
`18d5341f219399a19dd0fbb888f46f8a86154e83156de2efb38662a7ac7ac02e`.
There are no weight payloads in this packet.

```json
{
  "huggingface": {
    "repository": "Qwen/Qwen3-VL-8B-Instruct",
    "revision": "0c351dd01ed87e9c1b53cbc748cba10e6187ff3b"
  }
}
```

`resolveArtifactSource` constructs one URL for each pinned manifest path:
`https://huggingface.co/Qwen/Qwen3-VL-8B-Instruct/resolve/0c351dd01ed87e9c1b53cbc748cba10e6187ff3b/PATH`.
The CLI submits metadata, polls the durable import job, and checks the returned artifact ID.
The hosted CPU importer fetches each file, verifies length/SHA-256, publishes organization
blobs and commits a versioned receipt. No model bytes need to transit or reside on the Mac.
The exact source/CDN allowlist must first be reviewed and wired as described above; it
cannot be inferred from the source descriptor alone. Do not permit arbitrary hosts or
persist signed redirect URLs. The current campaign-only `huggingface.co` setting is not
evidence that these large files' redirects will work.

After the platform is running, an authenticated developer can use the following commands.
`RQ_ORG_ID` and `RQ_ARTIFACT_ID` represent real returned IDs, not new credentials. The first
command below is device sign-in, performed only after the origin and Auth0 callback work.
Commands are shown separately so successful import and the chosen revision can be inspected.

```sh
/tmp/sema-app-artifacts32-reviewed-20261210 auth login --origin https://api.semafore.app
/tmp/sema-app-artifacts32-reviewed-20261210 org use "$RQ_ORG_ID"
cd /Users/rakshitdwivedi/SemaphoreInf/dist/reality-quest-hosted-20261210/project
/tmp/sema-app-artifacts32-reviewed-20261210 artifact import --org "$RQ_ORG_ID" --spec app.json --source artifact-source.json --wait 2h
```

Read the successful import's `artifact_id` into `RQ_ARTIFACT_ID`. The next supported
command submits the prebuilt image/spec with that completed bundle and returns the revision
without waiting for readiness. Keep the exact returned `desired_revision_id` for preparation.
The operator must verify the pinned image/architecture proof or the API's registry readback
before adopting it; a manifest's validity alone does not establish image runtime compatibility.

```sh
/tmp/sema-app-artifacts32-reviewed-20261210 app deploy --org "$RQ_ORG_ID" --spec app.json --artifact "$RQ_ARTIFACT_ID" --output json
/tmp/sema-app-artifacts32-reviewed-20261210 app status --org "$RQ_ORG_ID" --name reality-quest-vision --output json
```

The equivalent high-level developer command is `sema-app deploy --no-build --timeout 2h`
from that directory. It automatically imports from the descriptor, submits the spec and waits.
It still needs operator/managed preparation to be running on the hosted side. It does not
make that prerequisite disappear or imply that an operator should download the model locally.

The trusted hosted operator enrolls preparation with the API host's existing runtime admin
identity, using this exact endpoint and JSON shape (substitute returned IDs):

```text
POST /v1/artifact-preparation/jobs
{"organization":"ORG_ID","app":"reality-quest-vision","revision":"REVISION_ID","reuse_prepared":true}
```

If the response already has `prepared_at`, reuse that exact receipt. Otherwise supply its
short-lived token as `SEMA_ARTIFACT_JOB_TOKEN` only in the CPU preparer's process environment,
and run a Linux CLI built from the same fixed source on the **hosted CPU preparation host**:

```sh
/opt/semaphore/sema-app prepare-artifacts --job "$RQ_PREPARATION_JOB_ID" --artifact-root /var/lib/semaphore-artifact-preparation
```

The root must already exist with mode 0700 on an explicitly provisioned disk, with more
than the full 17,545,914,364-byte bundle available plus headroom/retained files. The command
uses `SEMA_API_URL`, fetches exact version grants and reports completion only after independent
verification. Never put job tokens or grants in the prepared packet or shell script.
`infra/staging/operator.sh prepare` currently hardcodes `/run/semaphore-service/prepare`;
do **not** invoke that wrapper unchanged for this large model without verifying its backing
filesystem/capacity. The generic command's explicit disk-backed root is supported now; an
operator-wrapper adjustment or dedicated hosted preparer is required to integrate that choice.
This is an additional observed source constraint, not a claim that the hosted disk is sized.

After the exact revision is prepared, the existing controller copies the verified bundle and
pinned image to its approved Nebius placement. The allocated worker fetches only version-pinned
placement grants, verifies its own mounted files and reports readiness; it does not fetch from
Hugging Face. Inspect the same desired/active revision, ready slot and session response before
calling deployment successful. The customer request to test is one image completion through
Semafore, followed by usage/session-release checks.

Import status/cancel are explicit and do not require redownloading on the Mac:

```sh
/tmp/sema-app-artifacts32-reviewed-20261210 artifact import-status --org "$RQ_ORG_ID" --app reality-quest-vision --job "$RQ_IMPORT_JOB_ID"
```

The separate `artifact import-cancel` command is available if the operator/user actually
chooses cancellation; stopping the CLI wait alone leaves the durable import running.

For a future Dockerfile build, the existing alternative is `deploy --remote-build` with the
same source descriptor and a configured build service. It uploads the bounded source archive,
imports public weights server-side and schedules managed revision preparation with the explicit
`weight_preparation_max_bytes` cap. It requires a Dockerfile and cannot be combined with
`--no-build`. That service is not currently bootstrapped by staging; adding a builder is
unnecessary for this already-pinned image. Neither path requires local 17.5 GB weight staging.

## Latest deployment authorization and provider blocker, 2026-12-10 ET

The user explicitly authorized getting the stack deployed, then reported that the Nebius
account is suspended. Nebius authentication attempts are stopped; historical cleanup-only
resources remain untouched. Do not start a paid control plane solely for this model until
there is a usable reviewed GPU placement. Contact
[Nebius support](https://docs.nebius.com/overview/support) to confirm the suspension reason,
restoration requirements, retained-resource state/data retention and whether charges continue.
No suspension cause or resource/charge consequence is inferred from the report alone.

Current AWS identity now succeeds for expected account `014498623375`; no new login was
started by this chat. All-page readback in `dist/reality-quest-hosted-20261210/readback/`
shows no EC2 instances, load balancers or RDS databases in `eu-north-1`, and only its default
VPC. The exact shared hosted zone exists, without API/console/TURN records. Standard vCPU
quota is 32. PostgreSQL 17.12 on Multi-AZ `db.m6i.large` is orderable; `t3.small` is offered in
all three Stockholm AZs. These are selected-scope observations, not account-wide absence.
The older expired-session paragraph records a superseded observation, not the current blocker.

The already-implemented EC2 adapter has a pinned H100 profile path. Current AWS API readback
confirms `p5.4xlarge` is one H100 with 81,920 MiB GPU memory and 16 vCPUs, catalog-offered in
all three Stockholm AZs. Offerings do not guarantee live capacity. Exact On-Demand P quota
`L-417A185B` has `Value=0.0` in the four checked regions: `eu-north-1`, `us-east-1`,
`us-east-2`, `us-west-2`. One such worker needs at least 16 P-family vCPUs. No quota request,
reservation or launch was made. No claim about unchecked Regions is made.

An AWS fallback would therefore need a reviewed 16-vCPU P quota increase in the chosen
region and a current-source GPU worker AMI/profile with actual H100 preflight. The EC2
adapter/source recipe is present, but its H100 worker image and real hosted path are not
qualified by local fixtures. Do not switch the model, precision or GPU type to evade either
provider's blocker. AWS is a candidate fallback using the existing adapter, not an already
ready launch. Final provider/region choice is pending the user's direction; no new provider
integration or paid control-plane allocation is being started while both routes are blocked.
