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
   so MC-01..04 run before any spend; MC-05 needs the real Nebius registry.

## Progress

- 2026-11-22, local harness (uncommitted while R5 runs): `local` workers can be catalog
  placements (`provider_name` `local-<name>`, own worker directory, `refuse_file` for a definite
  capacity refusal; `cmd/sema-app/local_catalog.go`, tested). The local stack starts a two-
  placement fleet (`aws-sim` 23000, `nebius-sim` 30000 µ$/h, cap 2 each) when a selected
  workload needs placements; allocations carry their placement. Workloads MC-01..06
  (`infra/localstack/multicloud.py`, row `r6`) with pure checks tested; MC-05 needs a target with
  placement copies (staging). Not yet rehearsed: waiting for R5 to finish, since a busy local
  stack could disturb R5's client-side timing.
- Staging gaps 1-4, 7 wait until R5 finishes: the running suite reads `infra/staging/*.sh` at
  role startup.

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
