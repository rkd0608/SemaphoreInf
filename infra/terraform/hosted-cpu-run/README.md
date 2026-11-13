# Hosted CPU dedicated-worker run: infrastructure

Terraform for the first hosted dedicated-worker run. It has never been planned against AWS or
applied, and nothing in AWS exists. Applying needs an approved run packet
([draft](../../../docs/verification/ec2-cpu-worker-run-draft-20261113.md)).

## Checks, 2026-11-13

- `terraform init` installed `hashicorp/aws` v5.100.0, signed by HashiCorp.
  `.terraform.lock.hcl` pins its hashes. The plugin directory stays out of the repository
  (`TF_DATA_DIR` pointed at a scratch path).
- `terraform validate` passes, and `terraform fmt -check` is clean.
- `terraform test` passes 5 of 5 runs with a mocked AWS provider: no credentials, no network
  calls. It asserts these properties:
  - the worker route table has no route, the worker subnet assigns no public addresses, and only
    the control plane egresses through NAT;
  - the SSM endpoints are private-DNS endpoints in the worker subnet, and S3 is reached through
    the gateway endpoint;
  - the public load balancer accepts only `operator_cidr`, both listeners are HTTPS with the
    TLS 1.3 policy, and the API name resolves to the internal load balancer inside the VPC;
  - worker egress targets only the internal API, the SSM endpoints and S3, and worker ingress
    comes only from the gateway on the ingress port;
  - the control instance requires IMDSv2 with hop limit 1, is private and has an encrypted
    volume; the bucket blocks all public access and is versioned;
  - the control role terminates only `semaphore:cluster=<run_id>` instances and passes only the
    worker role;
  - an invalid `run_id` is refused.
- A mutation run that added an internet route to the worker route table failed the network
  check, and the file was restored byte for byte.
- The tests found one real fragility. The certificate-validation records were keyed on a
  value that can be unknown until apply, which can break a first plan. They are now keyed on
  `api_domain`.

```sh
TF_DATA_DIR=/path/outside/repo terraform init -backend=false
TF_DATA_DIR=/path/outside/repo terraform validate
TF_DATA_DIR=/path/outside/repo terraform test
```

## Shape

- **Public subnets:** the public API load balancer (only `operator_cidr` may connect) and the NAT
  gateway.
- **Control subnets:** the control instance, which egresses through NAT to the OIDC provider,
  STS and EC2, and the internal API load balancer.
- **Worker subnet:** no internet route. Workers reach only the internal API load balancer, the S3
  gateway endpoint and the SSM interface endpoints.
- **One name, two paths.** `api_domain` carries a public ACM certificate. A private hosted zone
  resolves the same name to the internal load balancer inside the VPC. Users and workers
  therefore both verify a publicly trusted certificate, and no private CA is needed.
- **IAM.** Workers get Systems Manager only. The control instance role can launch and terminate
  only instances tagged `semaphore:cluster=<run_id>`, observe instances, pass only the worker
  role, and use only the run bucket. The control plane uses the role through
  `<PREFIX>_CREDENTIALS=instance-role`, so no AWS key is copied to any instance.
- **Tags.** Every resource carries `semaphore:run=<run_id>`. Workers launched by the controller
  carry `semaphore:cluster=<run_id>`, because the run ID is also the cluster name.

## Inputs you provide

- `api_domain` and `public_zone_id`: a domain in a Route 53 public hosted zone you control.
- `operator_cidr`: the address range you will sign in and test from.
- An OIDC provider whose discovery document advertises PKCE `S256`, such as Google or Okta.
  Amazon Cognito currently omits that field and is refused by the API's startup check. The
  client ID and secret are process-only settings on the control plane, never Terraform
  variables.

## Never commit state

State can contain resource details and must stay out of the repository. It belongs with the
run, and it is destroyed at teardown.
