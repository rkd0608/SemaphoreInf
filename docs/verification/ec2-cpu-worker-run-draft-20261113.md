# Hosted CPU dedicated-worker run: draft packet, 2026-11-13

**Status:** backlog, at the user's request on 2026-11-13, while they set up a domain and an OIDC
client. Draft: not executable, not approved and not frozen. No AWS resource has been
created and no budget is reserved. Machine-readable form:
[ec2-cpu-worker-run-draft-20261113.json](ec2-cpu-worker-run-draft-20261113.json).

## What the run would prove

The run would prove, on one private CPU EC2 instance, the path that passed locally with Docker:

- the pinned AMI and the agent digest check at boot;
- launch by the scaler through `controller --provider ec2`;
- EC2 instance-identity enrollment over the SSM relay;
- epoch-bound artifact and secret delivery;
- the egress-confined exact replica;
- mutual TLS gateway-path and native probes;
- one granted echo session with recycle;
- teardown verified by tag.

It would not prove GPU workers, multiple replicas, production storage policy or an external
pilot.

## Why it cannot run yet

| ID | Prerequisite | How it gets settled |
|---|---|---|
| P1 | AWS infrastructure definition | **Done offline:** [Terraform](../../infra/terraform/hosted-cpu-run/README.md) validates with the pinned AWS provider v5.100.0. Five `terraform test` runs with a mocked provider pass, and a worker-route mutation was caught. Nothing is planned against AWS or applied |
| P2 | Sign-in for hosted organizations | **Decided:** your own OIDC provider through the existing hosted sign-in, with no new code. It must advertise PKCE `S256`, for example Google or Okta. Cognito is excluded because its discovery document omits that field |
| P3 | TLS trust for the control URL | **Decided:** a public ACM certificate on your domain, with split-horizon DNS (public load balancer for users, internal load balancer for workers, same name) |
| P4 | Control-plane AWS credentials | **Done:** `<PREFIX>_CREDENTIALS=instance-role` for the launcher, observer and artifact store, with tests against a fake metadata service |
| P5 | Run orchestrator | **Built and dry-run:** [orchestration](../../infra/hosted-run/README.md). 21 tests and a 9-stage CLI dry run pass with verified teardown and no cloud contact |

## Shape of the run

- **Resources:** three instances (`t3.small` AMI build, `t3.medium` control plane, `t3.small`
  worker), one AMI and snapshot, three interface endpoints in one availability zone, an S3
  gateway endpoint, one versioned bucket, the security groups, subnet, VPC and IAM role. There
  are no public IPs and no NAT gateway.
- **Stop conditions:** the run stops and tears down on any failed criterion, after a 4-hour wall
  clock, on any untagged resource in the run's VPC, or on charges beyond the envelope. There are
  no retries.
- **Teardown verification:** every resource type is described filtered by the run tag, and each
  listing must be empty. The listings are kept in the report.
- **Credentials:** process environment only, in least-privilege sets for provisioning,
  launching, observation and the SSM relay. Fresh credentials are required.

## Why this path needs no rework

P2 and P3 use code paths that already exist and match production. A private bootstrap mode and
a private CA would have been throwaway work.

## Cost

The estimate is about $0.65 at remembered us-east-1 on-demand prices, **not verified against
current pricing**. The NAT gateway and the two load balancers account for most of the increase. The proposed envelope is $5.00. It would raise cumulative reservations from
$254.31 to $259.31 only after the frozen packet is approved.
