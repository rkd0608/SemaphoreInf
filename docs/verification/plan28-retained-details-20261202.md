# Declared retained-resource inventory, 2026-12-02 ET

Local implementation and simulated tests only; no live provider queries or cloud changes.
This extends the earlier scoped inventory without changing its full-inventory verdict to true.

The applied Terraform output now declares exact native lookup targets: database identifier,
load balancer ARNs, fixture repository and artifact bucket. Closeout additionally reads:

- RDS instance metadata and every snapshot page for the declared database;
- each declared load balancer through the native ELB API;
- every fixture image metadata page from ECR;
- all artifact object versions and delete markers, advancing both S3 pagination markers.

Whole provider pages are saved and hashed by the existing collector. Repeated/malformed tokens,
missing declared database/load balancer identities, denied calls and incomplete scope remain
errors or explicit gaps. No absent resource is inferred from tag discovery. Older applied stacks
without the new output retain a coverage gap. S3's two-marker contract follows the
[official ListObjectVersions documentation](https://docs.aws.amazon.com/cli/latest/reference/s3api/list-object-versions.html).

45 local collector/dispatch/closeout tests passed, including version pagination, preserved full
records, denied calls, missing targets and raw receipt checks. Log:
`/private/tmp/p28-all-case-prep-20261201/retained-details-tests.log`.
Terraform formatting and offline validation passed with the cached AWS provider; no plan/apply.
The first test collection failed due to an import path in the new test, corrected before this gate.

Still outside this increment: IAM objects, dynamic per-app ECR repositories, other buckets,
Nebius object versions/registry/network/IAM resources, complete backup coverage and invoices.
The inventory remains scoped to the frozen account, Region and Nebius project. A later paid
campaign still needs a full declared inventory contract and exact source freeze. No full retained
inventory or economic qualification is claimed.
