# R6 (multi-cloud) readiness plan

Draft, 2026-11-22. R6 is the sixth row of the [run matrix](22-real-environment-run-matrix.md):
MC-01..MC-06 with one staging control plane on AWS placing workers on AWS and Nebius. This page
lists what exists, what is missing and the decisions needed. Nothing here authorizes spend.

## What already exists (local)

- Nebius adapter (P22-B3, [ADR-105](../adr/0105-nebius-adapter.md)): create with idempotency key,
  allocation-bound launch credential, public address behind a gateway-only security group.
- Per-placement copies (P22-B4, [ADR-112](../adr/0112-placement-artifact-copies.md)): bundle copy
  to the placement's object store, image mirror into its registry, worker grants routed to the
  copy, running-image check before readiness, Nebius VM-token pulls, cleanup and blob reuse.
- Multi-placement fleet (P22-B6, [ADR-106](../adr/0106-multi-placement-fleet.md)): one
  controller over several catalog profiles; cheapest allowed placement with room; a definite
  refusal cools the placement for 2 minutes and the same pass tries the next; caps per placement.
- Nebius account pieces (2026-11-21): controller service-account key and registry push key in
  `~/.config/semaphore/nebius` (user-held), S3 key, bucket `nebius-controller-artifacts`,
  registry `e00pte19fe1b9448k3`, a security group allowing 18443 from anywhere.
- Worker boot image recipe `infra/worker-image-nebius/` (never built on Nebius).

## Gaps

**Staging control plane (code, local-testable)**

1. The staging controller runs the legacy single-provider path (`--provider ec2`,
   `infra/staging/service-bootstrap.sh`). It must boot as a fleet: a generated catalog with two
   profiles (`aws-cpu`: today's t2.small EC2 worker; `nebius-cpu`: `cpu-d3`/`2vcpu-8gb`), each
   with its declared price and cap, started with `--provider-catalog --provider-profile
   aws-cpu,nebius-cpu`.
2. Nebius credentials reach the controller only as process environment: the controller key, the
   placement object-store key and the registry push key (each under its own prefix, ADR-112).
3. The Nebius placement's `artifacts` block (bucket, region endpoint, registry repository).
4. Gateway-only ingress: Nebius workers are reached on their public address, port 18443. The
   security group must allow only the staging gateways' egress addresses (the NAT gateway's
   Elastic IPs, known after apply), set at run start and restored at teardown.

**Nebius environment (needs an approved Nebius run)**

5. Build the worker boot image on Nebius from the recipe; pin its image ID in the catalog.
6. Read-only preflight of project, subnet, security group, service account and the CPU preset
   (`infra/validation/nebius_preflight.py`). Needs the Nebius CLI signed in.

**Harness**

7. Freeze inputs for the Nebius placement (project, subnet, security group, image, service
   account, prices) bound into the plan hash; teardown that lists and verifies Nebius instances
   and disks carrying the run label, not only AWS.
8. Workloads, one per row:
   - MC-01: a revision allowed on both starts its worker on the cheaper allowed placement.
   - MC-02: the cheaper placement refuses (a profile whose preset has no quota gives a real
     definite refusal); the worker starts on the other in one intent, no customer action.
   - MC-03: a revision limited to one provider never lands on the other, even when that one
     is cheaper or refuses.
   - MC-04: per-placement caps hold; a cooled placement is used again after the 2-minute
     cool-down.
   - MC-05: the Nebius worker runs the revision's exact digest from the Nebius mirror and the
     Nebius copy of the bundle; it is never given an AWS endpoint or credential.
   - MC-06: warm floors and pools per placement are observable through the operator reads
     (OBS); pricing by measured supply is recorded, not gated.
9. Local rehearsal with two placements (two Docker profiles in one fleet, one forced to refuse),
   so MC-01..05 run before any spend; staging MC-05 still uses the real Nebius registry and
   object store.

## Progress

- 2026-11-22, local harness (uncommitted while R5 runs): `local` workers can be catalog
  placements (`provider_name` `local-<name>`, own worker directory, `refuse_file` for a definite
  capacity refusal; `cmd/sema-app/local_catalog.go`, tested). The local stack starts a two-
  placement fleet (`aws-sim` 23000, `nebius-sim` 30000 µ$/h, cap 2 each) when a selected
  workload needs placements; allocations carry their placement. Workloads MC-01..06
  (`infra/localstack/multicloud.py`, row `r6`) with pure checks tested.
- 2026-11-22, local MC-05 runs through MinIO: `nebius-sim` keeps a second versioned MinIO bucket
  (`sema-local-artifacts-nebius`) and its own repository (`127.0.0.1:5001/local-nebius/websocket`)
  in the local registry. The API routes its worker grants to that store and the controller copies
  the bundle and image there, so the same placement-copy path as staging is rehearsed without
  Nebius. Rehearsal `20261122-1250-531a` (after `20261122-1240-f125` exposed both defects):
  MC-01 7/7, MC-02 8/8, MC-03 7/7, MC-04 8/8, MC-05 8/8, MC-06 6/6, teardown verified.
- 2026-11-22, two fixes from the MinIO rehearsal: a placement artifact copy still running is a
  startup wait, not a placement block (the CLI failed MC-02 while the copy was pending; only a
  failed copy now records a block, and a successful copy clears it), and the real-worker MinIO
  fixture applies migrations 0067/0068/0070/0071, so its new placement-copy read passes.
- Staging gaps 1-4, 7 wait until R5 finishes: the running suite reads `infra/staging/*.sh` at
  role startup.

## Nebius side, read-only check (2026-11-22, CLI profile signed in)

Project `project-e00grpdppr00rfn67esey8` (`default-project-eu-north1`, region **eu-north1**),
subnet `vpcsubnet-e00brjgpz749kg4r52`, security group `nebius-worker-sg`
(`vpcsecuritygroup-e00ddc5a11j8qbt36f`, one rule: TCP 18443 from 0.0.0.0/0), service accounts
`nebius-controller-sa` (`serviceaccount-e00txs1ygf4hhjpqxr`) and `nebius-worker-sa`
(`serviceaccount-e00cr8zx214mm31x8b`), registry `semaphore-workers` (`registry-e00pte19fe1b9448k3`),
bucket `nebius-controller-artifacts`. No instances; no project images (the worker image is not
built). Staging is in us-east-1, so gateway-to-worker traffic crosses the Atlantic (~100 ms).

Credentials on this Mac (`~/.config/semaphore/nebius`): the controller service-account key (JSON)
and `registry-push.json` (830 bytes, not JSON; not read). **No Nebius object-store key is on this
Mac**, though the placement copy (and the API's worker grants) need one.

What the code needs: controller `SEMA_NEBIUS_SERVICE_ACCOUNT_FILE`, `SEMA_NEBIUS_LAUNCH_KEY` (64 hex,
shared with the API), object-store keys under the placement's `credentials_env` prefix, registry
`<prefix>_USERNAME/_PASSWORD`; API `SEMA_WORKER_NEBIUS_PROFILE_FILE`, the launch key and the key file
(worker verification), `SEMA_ARTIFACT_PLACEMENT_CATALOG` and the object-store keys (worker grants).

## Per-run Nebius credentials (user decision 2026-11-22), built locally

- **Registry:** the controller authenticates to the Nebius registry as its service account with a
  freshly minted IAM token per session (username `iam`, per Nebius docs); catalog registry block
  `"auth": "nebius-service-account"` (Nebius placements only). No push key is stored.
- **Object store:** `staging_nebius.create_run_access_key` creates an access key for
  `nebius-controller-sa` with `--expires-at` set to the run deadline and inline secret delivery;
  teardown deletes it and checks it is gone.
- **Delivery:** the secrets travel in a per-run SSM SecureString (`/semaphore/<run>/nebius-runtime`),
  the existing runtime-settings path teardown already deletes, instead of a new Secrets Manager
  secret (same properties, no new IAM or Terraform state).
- **Worker ingress:** a rule's spec cannot be edited in place, so each run creates its own worker
  security group (TCP 18443 from the staging NAT address only, all egress), deleted at teardown;
  the standing `nebius-worker-sg` (open to 0.0.0.0/0) is no longer used by runs. Terraform now
  outputs that address (`control_settings.egress_ip`).
- **Catalog:** `staging_nebius.fleet_catalog` builds the two-placement catalog; a shared fixture
  (`infra/validation/testdata/staging-fleet-catalog.json`) is pinned by the Python test and read
  by the controller in `TestStagingFleetCatalogFixture`.
- **Wired into the run (9ebebf9):** `staging_freeze.py --suite --nebius <ids.json>` checks every
  Nebius reference read-only and pins it; boot creates the group and key (IDs saved as they
  appear) and hands the hosts a digest-pinned catalog plus the `nebius-runtime` SecureString; the
  host bootstrap starts the controller as a fleet and gives the API its Nebius verifier (tested
  by running the bootstrap's own Python); teardown, after AWS is destroyed, deletes the run's
  Nebius VMs, disks, key and group and lists them again.
- **Refusing placement and placement reads (74a956d):** `nebius-refusing` (eu-north1 CPU, zero
  quota, cheapest, cap 1, no copies) joins the catalog when the `--nebius` file has a `refusing`
  block; the freeze refuses it if the region's CPU quota would admit the preset. MC-02 uses it,
  MC-03 is confined by provider, MC-04 on staging shows the cool-down as refused attempts at least
  2 minutes apart, MC-01/MC-06 ignore it. The operator ledger names each worker's
  `catalog_placement` and `running_image`; `GET /v1/operator/allocations/{id}/placement-copy`
  gives MC-05 the copy. The staging target reads the ledger per placement cluster.
- Open: the Nebius worker image build run in us-north1 (its image ID goes into the `--nebius`
  file), then the R6 freeze and approved run. The local rehearsal is complete
  (`20261122-1250-531a`).

## Quota finding (2026-11-22, read-only `nebius quotas quota-allowance list`)

`compute.instance.non-gpu.vcpu` is **0 in eu-north1** (also eu-north2, us-central1) and 200 in
us-north1, eu-west1, eu-south1, eu-west2, uk-south1/2 and me-west1. eu-north1 holds the GPU
quota (8 each of L40S, H100, H200), so it stays R7's region, but a Nebius CPU worker cannot run
there. The tenant has a default project in every region. A quota refusal maps to
`quota_exceeded` (a definite refusal) if Nebius rejects the create synchronously.

**Probe, 2026-11-22 12:04 UTC (user approved):** one `compute instance create` in eu-north1
(`cpu-d3`/`2vcpu-8gb`, managed 20 GiB boot disk from the public `ubuntu22.04-driverless` family,
default subnet) was refused in 2 s with `ResourceExhausted` and a structured `QuotaFailure`
(`compute.instance.non-gpu.vcpu`, limit 0, requested 2); request `46b2dfb5-92e5-456d-a077-78dde1642477`.
Instances and disks in the project: 0 before, 0 after, so no boot disk is left behind. The
adapter's `classifyCreate` checks `QuotaFailure` first and returns `quota_exceeded`, a definite
refusal: the fleet cools the placement and tries the next in the same pass.

User chose a real zero-quota refusal for MC-02/MC-04 (2026-11-22); with this finding the
eu-north1 CPU profile is that refusing placement, and the working Nebius CPU placement needs a
region with CPU quota.

## us-north1 setup (user approved 2026-11-22; created and verified read-only)

The working Nebius CPU placement is **us-north1** (200 vCPU quota, nearer the us-east-1 staging
gateways). Project `project-u02jzrx9ig00hqks709xw6` (`default-project-us-north1`), subnet
`vpcsubnet-u02fg4djc9ej0xaw06`, network `vpcnetwork-u02e3pfgf9619xxxz0`. Created:

| Resource | ID |
|---|---|
| worker service account `nebius-worker-sa` | `serviceaccount-u02wj08z7q6m3y2tmp` |
| registry `semaphore-workers` (`cr.us-north1.nebius.cloud`) | `registry-u02w23yaxnw6np1c8w` |
| bucket `nebius-controller-artifacts-us-north1` (versioning ENABLED) | `storagebucket-u028010983888440010098` |
| group `semaphore-registry-pullers` | `group-u02jzn596gbdh72kyr` |
| access permit: group → registry `viewer` | `accesspermit-u02fsfv7wr3n1kdtq8` |
| membership: worker SA in the group | `groupmembership-u02n0bve18kdam6z0h` |

The controller reuses `nebius-controller-sa` (`serviceaccount-e00txs1ygf4hhjpqxr`, eu-north1 project),
whose key is on this Mac: it is in the tenant-wide `editors` group (editor on the whole tenant),
so it can act in us-north1. That grant is broad and predates R6; narrowing it to the two projects
is a follow-up. eu-north1 (CPU quota 0) becomes the real refusing placement for MC-02/MC-04.

## Decisions (user, 2026-11-22: the four recommendations below)

1. **Nebius worker type for R6**: CPU `cpu-d3`/`2vcpu-8gb` (cheap; GPUs are R7). Recommended.
2. **Credential delivery** of the three Nebius keys to the staging controller: a per-run AWS
   Secrets Manager secret created at run start and deleted at teardown (as the database secret
   is read today), or an SSM SecureString. Secrets Manager recommended.
3. **Order**: build the Nebius worker image as its own small approved run first, then R6.
   Recommended, so an image problem does not cost a full staging run.
4. **Access**: renew the Nebius CLI sign-in (`nebius iam whoami` opens auth.nebius.com, profile
   `semaphoreinf`); the Nebius MCP server also failed to connect in this session.

## Estimate (rough, not frozen)

Staging as for R4 (about 1.5 h) plus Nebius CPU VMs for minutes at a time; the Nebius share is
cents. The image build run is one small VM for well under an hour.

## Run s5-20261122-1526-cecc: copy refusal diagnosis (2026-11-22, Claude)

Teardown verified empty. All six MC workloads failed on `placement nebius-cpu artifact copy:
placement store did not accept the copy`. The store's own error was lost:
`PreparePlacementArtifacts` reported the placement missing without keeping `Copy`'s error, and
the controller host is gone. Now the report keeps each cause for the controller's
`placement artifact copy failed` warning (the organization-facing block reason stays generic),
and the harness appends those controller lines to the workload error.

Read-only: bucket `nebius-controller-artifacts-us-north1` is ACTIVE, versioning ENABLED,
endpoint `storage.us-north1.nebius.cloud` (matches the catalog). Unconfirmed candidates:
1. SDK s3 v1.114 over HTTPS sends aws-chunked trailing checksums on PutObject; the local
   MinIO rehearsal is plain HTTP and never exercised that path.
2. Conditional writes (`If-None-Match: *`) on receipts and blob receipts.
3. The image mirror: ECR read or the push to `cr.us-north1.nebius.cloud/<registry>/apps`.

Next: a user-approved Nebius-only probe (short-lived access key, a tiny bundle copy and image
mirror against the real bucket and registry, then delete), or a re-frozen R6 rerun with a new
pack that carries this logging.

### Live probe nebius-copy-probe-20261122-174256 (user approved): cause confirmed

`infra/validation/nebius_copy_probe.py` against the real us-north1 bucket and registry. Every
PutObject to `nebius-controller-artifacts-us-north1` (default or when-required checksums,
SHA-256 content checksum, If-None-Match) and the real CopyBundle returned
`400 QuotaLimitExceeded: Quota "storage.bucket.size.standard" limit exceeded: used 0 of 0`.
The CLI quota listing carries no limit values at all (the console shows eu-north1 Standard at
10 TiB), so it proves nothing about limits; the server's `used 0 of 0` is the evidence. The registry mirror with the controller SA tokens passes (mirror, delete, gone).
Cleanup verified: the access key is deleted, no object versions remain, the image is gone.

Fix: request a `storage.bucket.size.standard` allowance for us-north1 (a few GiB is ample),
rerun the probe until all 11 object steps pass, then build a new pack and re-freeze R6.

### Decision (user, 2026-11-22): eu-north1 bucket for the us-north1 workers

The us-north1 project has no bucket-size allowance; eu-north1 has 10 TiB of Standard storage.
The Nebius CPU workers and their registry stay in us-north1 (eu-north1 has no CPU quota and is
the refusing placement); their artifact store is the existing versioned eu-north1 bucket
`nebius-controller-artifacts` (`storagebucket-e006817520001626669047`, project
`project-e00grpdppr00rfn67esey8`). The run inputs gain `store: {project, region}`; the
per-run access key is made in that project. The split costs one cross-region bundle download
per worker boot; sessions never read the bucket. Inputs `dist/r6-session.XEf6El/nebius-r6d.json`
pass the read-only freeze checks. Next: the live probe against that bucket, then a new pack and
a re-frozen plan.

### Probe nebius-copy-probe-20261122-175846: eu-north1 store passes

Against `nebius-controller-artifacts` (eu-north1) with `nebius-r6d.json`: all 11 object steps
pass (default and when-required checksums, SHA-256 content checksum, If-None-Match and its
412 on overwrite, a real CopyBundle with either client), and the us-north1 registry mirror
passes. The default S3 client needs no change. Cleanup verified (access key deleted, no
object versions, probe image gone). Next: a new pack and a re-frozen R6 plan.

## Run s5-20261122-1811-b00f (plan fb72344f…, 2026-11-22): stopped early, no worker placed

Inputs `nebius-r6d.json` (us-north1 workers, eu-north1 store), pack `w0-assets-20261122-r6c`
reused (its agent is baked into the Nebius image). Infrastructure, AMI and role startup passed;
MC-01 failed at 19:02 UTC (`did not reach 1 slots in 600s`); the user had the run stopped during
MC-02 (SIGINT → verified teardown) because no placement could create a worker.

- **Nebius copy works:** the controller logged `placement artifact copy recorded
  placement=nebius-cpu` for MC-01 and MC-02 (the eu-north1 store decision holds).
- **AWS creates denied (confirmed, CloudTrail):** `RunInstances` → `Client.UnauthorizedOperation`
  for the run's controller role. `infra/terraform/staging/iam.tf` allows `RunInstances` only
  when `aws:RequestTag/semaphore:cluster` equals `var.run_id`, but the fleet tags each
  placement's cluster `<run_id>-<placement>` (`s5-20261122-1811-b00f-aws-cpu`). Terminate and
  the other lifecycle conditions use the same exact match. Fix: match `<run_id>` and
  `<run_id>-*`, and check that teardown listings cover per-placement cluster tags. The r6c run
  never reached a create, so this was hidden.
- **Nebius creates refused as `invalid_profile` (likely cause, read-only):** the worker image
  `computeimage-u02sbf72mcj47p2k7k` has `min_disk_size_bytes` 32212254720 (30 GiB) and the inputs
  ask for `disk_gib: 20`. The provider's error text is not logged (the classifier keeps only the
  category), so this is not confirmed. Ruled out: the run's security group (READY, same project
  and network as the subnet), the image (READY, AMD64, same project), the worker service account
  and the allocation-ID pattern. Fix: `disk_gib` ≥ 30; the freeze refuses a disk below the
  image's minimum; log the provider error with every create refusal.
- `nebius-refusing` refused as designed.

Outcome: `result.json` status `interrupted` (MC-01 failed, MC-02 interrupted); teardown
**verified empty** on the third attempt (the first two failed on network errors reaching the EC2
and IAM endpoints during `terraform destroy`); every AWS and Nebius listing is empty and no
resource stays registered. Also for the fix: `ec2_run.teardown` filters worker resources by
`semaphore:cluster=<run_id>`, which would miss per-placement clusters (`<run_id>-aws-cpu`); no
worker started in this run, so nothing leaked, but the filter must cover `<run_id>-*` before a
rerun.

### Local worker-start fixes (Codex, 2026-11-22)

Launch/cleanup/SSM IAM conditions and teardown filters now cover exact and per-placement
clusters. Freeze rejects disks smaller than the image minimum; create failures log their
provider cause. [Verification and prepared pack](../verification/r6-worker-start-fixes-20261122.md):
47 Python checks, six mocked Terraform cases and Nebius Go race tests pass. New inputs
`nebius-r6e.json` request 30 GiB. Local pack `w0-assets-20261122-r6e` contains agent
88115d03…, requiring a newly built Nebius image before R6 can be frozen. No paid run
or cloud image build was started; image-build and R6 approval remain separate gates.

### Final r6e attempt (Codex, 2026-11-22)

Run `s5-20261122-2030-94ab`, work `run-r6e-authfix`: **partial**. MC-01/02/04
complete (AWS served); MC-03/05 fail provider eligibility, underlying sequence unverified.
MC-06 is a confirmed harness mismatch: AWS peak workers 2 clamps the fleet app to 2 while
its deployment wait still demands 3. No timeout increase can fix that generated spec.
[Full result, evidence limits and prevention](../verification/r6-result-20261122.md).
Teardown verified empty on the first attempt across AWS and Nebius; no errors or registered
resources remain. Reusable Nebius CPU image retained intentionally. No retry started.
