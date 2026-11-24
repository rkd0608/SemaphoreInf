# R7 permission test: attached-SA create after project-admin grant

2026-11-23 America/New_York (Nebius timestamps UTC Nov 24). Environment: **real Nebius eu-north1,
real paid create**, executed by the writer session under fresh user approval (one bounded L40S
create, ~$0.05 estimate). This proves the IAM path only; it is **not** R7 suite qualification.

## Verdict: PERMISSION_DENIED is gone for VM-with-attached-SA creates

One `gpu-l40s-a` `1gpu-8vcpu-32gb` instance with the exact retry6 request shape was created
successfully, authenticated as the controller SA:

- Instance `computeinstance-e00nwf00e206hzv4v8`, name `permtest-20261123-195742`, parent
  `project-e00grpdppr00rfn67esey8`, subnet `vpcsubnet-e00brjgpz749kg4r52`, boot disk 60 GiB
  NETWORK_SSD from retained image `computeimage-e00sgpthhg16d48gpv`,
  `service_account_id: serviceaccount-e00cr8zx214mm31x8b` (the attachment that was denied).
- Caller: controller SA impersonated per command via `nebius -I serviceaccount-e00txs1ygf4hhjpqxr`
  (access-token auth; no credentials left on disk by this test).
- Audit event `245617db-3fe6-4676-85f8-a07cdf210df6`
  (`ai.nebius.compute.computeinstance.create`, 2026-11-24T00:57:43Z): subject
  `serviceaccount-e00txs1ygf4hhjpqxr`, response payload present (operation
  `computeoperation-e00psqmgwkcgbmqy33` accepted). Window saved in
  `dist/r7-permtest-20261124/audit-create-window.json`.
- Instance reached `RUNNING` (create.json), then was deleted at 01:00:35Z. Teardown verified:
  0 instances, 0 disks in the project (`permtest.sh` run transcript and the list outputs).
  Actual cost ≈ 3 min × L40S ≈ $0.07 (billed spend; budget reservations unchanged).

## Why this answers the R7 question

Retry4/5/6 all failed at the controller's first worker create with `PERMISSION_DENIED`
(audit-confirmed, e.g. request `60cadb1f-9371-456b-a630-f9f5c1adf1b1` in
`r7-retry6-readonly-denial-20261123.md`). The only change between retry6 and this test is the
user-approved project-admin grant (group `group-e00ktavt21ama35vsh`, permit
`accesspermit-e00kw7te7fpwwmtqam`, controller SA membership). Same caller, same project, same
region, same shape, same attachment: now accepted. The documented admin requirement for
creating a VM with an attached service account was the blocker, and the grant fixes it.

## CPU test attempt (not the blocker for R7)

A minimal `cpu-e2` `2vcpu-8gb` create with the attached SA failed earlier with
`ResourceExhausted: compute.instance.non-gpu.vcpu (limit 0, requested 2)` at container
`tenant-e00m5gz4brmqv4maec`. Live quota read (full page, no continuation token):
tenant `compute.instance.non-gpu.vcpu` is 0 in eu-north1 (200 in eu-south1/eu-west1/eu-west2/
me-west1/uk-south1/uk-south2/us-north1; 0 in us-central1). This blocks CPU-only VMs in
eu-north1 regardless of IAM, and is a separate account-config fact. R7 workers are GPU
instances and consume `compute.instance.gpu.l40s` (limit 8, usage 0.00% at tenant and project).
The quota rejection reaching ResourceExhausted also implies authorization passed on that CPU
attempt, consistent with the grant being effective.

## Tooling note

`permtest.sh` mis-detected success because the CLI prints a "waiting for operation" line before
the JSON; the ID parse failed and the script exited without deleting. The instance was deleted
manually within ~3 minutes of creation. Script retained as-is for the record; the manual
delete and the verified-empty lists are the authoritative cleanup evidence.

## Remaining risk

The full R7 suite (fleet bootstrap, artifact copy, serving, GPU-01..04 checks) remains
unqualified. Retry5/retry6 suite claims stay consumed; a fresh single-attempt R7 continuation
on the retained image needs user direction and explicit paid-run approval.
