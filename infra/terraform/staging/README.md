# Staging infrastructure

This Terraform root pins the expected AWS account and defines the W0 network
across two availability zones. Public subnets reach an internet gateway.
Private service subnets use one NAT gateway for this window. Worker subnets
have no default route and use private endpoints for Systems Manager and S3.
The root includes a private, versioned artifact bucket and calls the
[TURN module](../modules/staging-turn/README.md).

Public and internal HTTPS load balancers use the same DNS-validated API
certificate. Workers resolve the API hostname to the private load balancer.
The public listener routes session endpoints to two gateways in distinct zones.
Separate hosts run the API and controller. Their PostgreSQL database uses
encrypted Multi-AZ RDS with backups and an RDS-managed password. W0 specifies
no final snapshot on teardown. [RDS PostgreSQL TLS](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/PostgreSQL.Concepts.General.SSL.html)

Run setup will upload the pinned Linux executable at `bootstrap/sema-app` and
create a run-scoped SSM SecureString at `/semaphore/<run-id>/turn-control-token`
using the default SSM KMS key. Its value is 32 random bytes encoded as 64 lowercase
hex characters. The gateway and relay must read the same value. The relay IAM
role can read the exact bootstrap object and run's token and export the relay
certificate. It explicitly denies reads of other SSM parameters.
[SSM SecureString](https://docs.aws.amazon.com/systems-manager/latest/userguide/secure-string-parameter-kms-encryption.html)

After SSM reports the relay online, the run setup will invoke
[`turn-bootstrap.sh`](../../staging/turn-bootstrap.sh) on that host as root.
Pass the run ID, region, artifact bucket, frozen binary SHA-256, and the
hostname, private IP, port range, and validated certificate ARN from
`relay_settings`. The script validates the binary and the certificate chain,
hostname, and private key. It installs the leaf and chain and the decrypted
key in root-only runtime storage. Systemd starts the relay as a dynamic user and
hands it the TLS files. W0 bootstraps each new relay host for the window.
[ACM certificate export](https://docs.aws.amazon.com/acm/latest/userguide/export-public-certificate.html)

[`bootstrap_staging`](../../validation/staging_boot.py) uploads the pinned
executable and RDS trust bundle, creates the role-scoped runtime parameters,
and starts the relay, API, gateways, and controller. The API migrates RDS first.
Services use `sslmode=verify-full`. The Auth0 secret goes only into the API's
runtime parameter. The gateway reads the shared TURN token separately. The
worker AMI setup supports ECR pulls from the window's immutable fixture
repository via private ECR and S3 endpoints.
[ECR private endpoints](https://docs.aws.amazon.com/AmazonECR/latest/userguide/vpc-endpoints.html)

[`join_w0_observations`](../../validation/staging_evidence.py) validates the
two client reports against exactly-once usage and verified worker lifecycle observations.
It prices the worker intervals at the frozen regional hourly estimate. The runner
ingests the settled session timing observations and retains the receipt. [AWS EC2 pricing example](https://docs.aws.amazon.com/prescriptive-guidance/latest/optimize-costs-microsoft-workloads/right-size-selection.html)

## Run W0

On this checkout, the current verified assets are in `dist/w0-assets-20261116-provider`.
The launcher defaults to that pack and accepts `W0_ARTIFACTS` for a later rebuild.
The supplied staging settings are in `dist/w0-config-20261116.json`. The
launch script needs a temporary AWS role session in the terminal.
If the temporary role is configured as a named AWS CLI profile, the launcher
can load that profile directly and refresh credentials during the run.
When IAM Identity Center is disabled, use the official workspace-local
AWS CLI to sign in with the existing AWS console identity.

```sh
./dist/w0-aws-cli/aws login --profile w0-console --region us-east-1
AWS_PROFILE=w0-console ./dist/start-w0-20261116.sh
```

Select the staging account and its deployment identity during browser
sign-in. The launcher checks the account before applying the stack.
[AWS CLI console sign-in](https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-sign-in.html)

```sh
./dist/start-w0-20261116.sh
```

```sh
AWS_PROFILE=your-staging-profile ./dist/start-w0-20261116.sh
```

It asks for the W0 tester's exact Auth0 `user_id` to authorize organization
creation. If the launch terminal routes differently from the test browser,
set `W0_OPERATOR_CIDR` to the browser's public IPv4 CIDR first. The script
uses read-only AWS queries to select supported database and AMI versions
and freeze the packet, then prompts securely for the Auth0 secret. Complete
browser sign-in when the staged API is healthy. The runner drives the pinned
fixture release, both sessions, usage and worker evidence, and teardown.
The session directory contains the packet, client and relay observations,
and the teardown verdict. `run/result.json` records the resolved configuration,
including the EC2 types, gateway count, peak vCPU requirement, observed quota,
availability zones, database class and version, and worker AMI when built.

### Capacity parameters

Pass the same flags to the local launcher or directly to
`infra/validation/staging_freeze.py`. Both modes use the same Terraform root
and W0 fixture assertions.

```sh
AWS_PROFILE=w0-console ./dist/start-w0-20261116.sh --standard-vcpus 8
AWS_PROFILE=w0-console ./dist/start-w0-20261116.sh --standard-vcpus 12
python3 infra/validation/staging_capacity.py --window w2
python3 infra/validation/staging_capacity.py --window w3 --worker-count 2
```

The 8-vCPU setting uses four `t2.small` service hosts, a `t3.small` TURN
host, and a `t3.small` builder or fixture worker. The 12-vCPU setting uses
`t3.small` throughout. In both cases the builder terminates before fixture
workers start, and the fixture workers run sequentially. Freeze checks the
applied Standard quota and the selected instance offerings in the chosen zones.
An offering check establishes catalog placement eligibility, while the launch
still depends on available capacity. Compare timings with instance types labeled.

Override the defaults with `--gateway-count`, `--service-type`, `--relay-type`,
`--builder-type`, and `--worker-type`. For a non-default fixture worker, pass
`--worker-hourly-cost-micros` to freeze the cost rate. Capacity preview computes
Standard and P-family vCPU requirements separately. For the H100 profile,
W2 previews one `p5.4xlarge` and W3 previews two. The W0 launcher runs CPU
fixtures only. W1-W3 preview values currently size a proposed run, and the
respective load and GPU launch paths need their own qualification.

## Offline verification

Terraform format and validation passed under AWS provider 6.17.0 on
2026-11-16. Four tests passed across this root and the relay module with the
AWS provider mocked. They verify private worker routes, API session routing,
database isolation and backups, scoped registry pulls and TURN access.
Shell syntax and offline bootstrap fixtures passed. The relay fixture used
real OpenSSL with a fixture CA. The service fixture used the compiled CLI to
generate ingress credentials and stubbed AWS and systemd. Four evidence-join
tests covered the happy path and refusal of mismatched revisions, duplicate
billing rows, and missing decoded WebRTC output.
The simulated full sequence also verified teardown on a failed session.
A local Chrome, TURN and PostgreSQL run verified the selected TURN path and
both decoded fixture colors. The release archives and both final CLI
binaries were built locally and checked against the release manifest.
Live SSM, certificate issuance, service startup, and browser media remain
part of W0.

## Local AWS login compatibility

An AWS CLI login can work while a pinned Terraform provider fails to resolve its
`login_session`. Launch staging commands through `tools/with_staging_auth.py`:

```sh
python3 tools/with_staging_auth.py \
  --profile w0-console --expected-account 014498623375 \
  --state-dir dist/staging-auth -- terraform -chdir=infra/terraform/staging plan
```

The wrapper verifies the AWS account, then provides a refreshable credential_process
bridge to the original CLI profile. Only configuration is written; credentials stay
in process pipes. It preserves the target's terminal and signals. Optional
`--nebius-profile`, `--nebius-project` and `--nebius-image` verify the selected image
before a multi-provider launch. Read-only Terraform planning is a required consumer
preflight; successful CLI STS alone is insufficient. See the
[staging authentication evidence](../../../docs/verification/staging-auth-20261122.md).
