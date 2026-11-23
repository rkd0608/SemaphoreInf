# R7 startup and Nebius IAM verification

2026-11-23. The retry4 report measured 15m34s for infrastructure, 6m33s for the
AWS CPU worker AMI, and 3m48s for role setup. The prepared gpu-echo revision
then hit repeated Nebius create denials throughout its slot wait. See the
[hosted diagnosis and trace IDs](r7-retry4-nebius-create-denied-20261123.md).

New R7 freezes omit the AWS CPU worker builder and bake. Terraform keeps the
relay and five AWS control-plane hosts. The EC2 offering check covers service
and relay types, and the retry4 topology now needs 21 Standard vCPUs instead of
22. The controller catalog and API identity verifier receive the Nebius worker
profile without an EC2 worker AMI. AWS worker suites still provision their
builder. Historical frozen plans that included the builder remain recognizable.

TURN and analytics bootstrap concurrently. The API starts after analytics and
finishes the database migration before the two gateways and controller start
in parallel. The relay finishes before these roles start. The runner prints role
start and completion times. The exact wall-clock benefit needs a hosted run.
The 6m33s is the measured duration of the phase removed from the prior run.

The Nebius adapter preserves a definite `PERMISSION_DENIED` as a specific
provider failure. A single-placement fleet exposes it immediately as a revision
placement block. The staging slot wait already stops on that block. The refused
create releases its reservation, and a later successful create clears the
block. Multi-placement fleets can still try another placement. This avoids
running out the full wait after a repeat of retry4's denial.

## IAM findings

Rechecked the exact principal from the create audit, `nebius-controller-sa`
(`serviceaccount-e00txs1ygf4hhjpqxr`), with read-only Nebius calls.

- It has been a member of the `editors` group since `2026-11-17T13:10:45Z`.
  The group has an `editor` access permit on tenant `tenant-e00m5gz4brmqv4maec`
  from the same date. The failing project is a child of that tenant.
- Nebius lists Compute VM creation under the general `editor` role in its
  [role reference](https://docs.nebius.com/iam/authorization/roles).
- Read-only impersonation of that controller successfully fetched the attached
  worker service account and the retained L40S image in the failing project.
  This establishes visibility to those two resources. The audit still provides
  only the generic `PERMISSION_DENIED` on create, with no denied action or resource.

These findings rule out the proposed absence of any create-capable group permit.
The new evidence does not identify authorization for attaching the account or
another resource on the request. The CLI offers no dry-run flag for this create.
Send Nebius the request and trace IDs in the hosted diagnosis and ask which
action and resource failed the check. Apply the specific grant they identify, if
needed, and prove one controller-identity launch with the worker identity
attached and verified cleanup before another full staging run.

## Credential and scope follow-up

The key registered in retry4 as `accesskey-e00p8aw2btgpsdnk58` is the per-run
Object Storage signing key. `create_run_access_key()` stores it in the two
placement S3 environment variables. The Compute client reads the controller's
authorized key file through `SEMA_NEBIUS_SERVICE_ACCOUNT_FILE`. The pinned Go SDK
exchanges that credential for a bearer token with a process-local cache. Nebius
documents these as separate credentials in its [access key guide](https://docs.nebius.com/iam/service-accounts/access-keys).

Read-only audit checks around the first and last denials showed successful
Compute list requests and denied creates with matching masked credential values
in each window. The first and last masked values also matched. The audit exposes
neither token issue/expiry claims nor the failed policy check. Matching masked
values alone cannot prove the underlying tokens were identical. The group
membership and grant predate the newly booted controller by six days. Ordinary
propagation after creating the storage key has no connection to Compute auth.

The tenant Editor role explicitly covers VM creation, subnet use and assignment
of security groups to VMs. The generic create denial could arise during a check
on a referenced resource, such as the attached worker account, but the audit
does not establish which check failed. The provider trace is the next source
for the denied action and resource. See [Nebius role permissions](https://docs.nebius.com/iam/authorization/roles)
and [audit event fields](https://docs.nebius.com/audit-logs/events/reference).

## Verification

- Simulated R7 freeze and plan validation using archived release bytes as test
  fixtures, fake AWS discovery and stubbed Nebius discovery. It required 21
  Standard vCPUs and excluded the distinct builder and worker instance types
  from EC2 offering discovery.
- All seven mocked Terraform scenarios pass. An existing listener assertion
  now names all three session routes, including the already deployed template's
  HTTP streaming route. No route source changed.
- Focused Go tests pass with local PostgreSQL. The first provider denial is
  visible immediately and clears on success after cooldown.
- 110 Python tests pass, one skipped, including the parallel role dependency
  test and the Nebius role payload without an AWS AMI. The parallel wrapper had
  inherited ignored SIGINT on the first run. The final invocation restored
  Python's normal SIGINT handler for the teardown test.

No IAM changes or paid resources were created. A new hosted packet still needs
fresh release provenance and an agent/image receipt that agrees with its frozen
worker inputs. The retry4 suite claim has been consumed.
