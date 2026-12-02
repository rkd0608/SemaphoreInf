# AWS delivery and audit

Instantiate this Terraform module once for staging and once for production. Use distinct
state, deployment projects, API and download origins, and roles for the two environments.
Each environment gets manually triggered frontend, backend, CLI, and all-component
pipelines. All builds share the selected source commit. The all-component lane runs the
backend deployment before the frontend and CLI. Production pauses for approval after
packaging. CodePipeline shows progress and links each CodeBuild action to its logs.
[CodePipeline execution view](https://docs.aws.amazon.com/codepipeline/latest/userguide/executions-view.html)

## Bind an environment

Supply the authorized GitHub CodeConnections ARN, repository, private artifact bucket, and
pipeline and build role ARNs. Complete the connection in AWS if it is pending. Give the
package project read access to its input artifact and write access to its output artifact
and environment-specific log group. Give the pipeline role access to the repository and
the exact package and deployment projects. Each deployment project uses its own
environment-specific permissions, with a CODEPIPELINE input and CloudWatch build logs.
[GitHub connection setup](https://docs.aws.amazon.com/codepipeline/latest/userguide/connections-github.html)

Each deployment project receives exactly one package and the target environment,
component, source commit, and pipeline execution ID. Before touching the target, compare
`component.txt` and `commit.txt` to the supplied values and run `sha256sum --check SHA256SUMS`
from the artifact root. Serialize updates per component and environment across individual
and all-component executions. Log the previous artifact, candidate checksum, target,
health verification, and effective deployed artifact. A failed health verification needs
to fail the CodeBuild action.

| Component | Package | Deployment target contract |
| --- | --- | --- |
| Frontend | `site/` | Publish the versioned console assets, then switch the entry page at the environment's console origin. The existing API serves embedded assets. Independent releases require routing console assets to the separate origin while preserving the API paths and same-origin login. |
| Backend | `sema-linux`, `migrations/` | Roll out to the environment's service fleet, record migration and service health, and verify the effective binary checksum. |
| CLI | `downloads/` | Publish the immutable version and verify checksums before switching the download origin's `latest` file. Set `ReleaseVersion` when starting the CLI or all-component lane. |

The target bindings are inputs to this module. The repository's disposable staging runner
does not supply persistent production target projects or a standalone console origin.
Pick and verify those before applying the delivery module. Keep this separate from the
approved disposable test stack.

## Trace a release or request

- Start with **CodePipeline → execution → Timeline** for the commit, action, approval
  and outcome. Packaging logs are under `/semaphore/<environment>/delivery/build`.
  CloudTrail Event history provides the AWS principal and management API call for the
  last 90 days in the relevant Region. An ongoing audit archive needs a trail or event
  data store. [CloudTrail event history](https://docs.aws.amazon.com/awscloudtrail/latest/userguide/view-cloudtrail-events.html)
- Enable `central_service_logs` in the staging freeze configuration to send the API,
  controller and gateways' `sema-stage.service` journals to
  `/semaphore/staging/<run>/<role>`. Streams identify the host. Each structured
  application event carries the environment, service and release binary SHA-256.
  Verify forwarding from each selected role on the approved live run.
  [CloudWatch Agent journald collection](https://docs.aws.amazon.com/AmazonCloudWatch/latest/monitoring/CloudWatch-Agent-Configuration-File-Details.html)
- Take the server's `X-Request-ID` from the CLI diagnostic or browser network panel,
  then search the API group for that ID. Request-completion events carry status and
  duration. The same ID joins any existing organization audit entry for the action.
  The request summary logs the registered route rather than the concrete URL, and
  omits query strings, headers and payloads.

```text
fields @timestamp, @logStream, @message
| filter @message like /req_REPLACE_WITH_REQUEST_ID/
| sort @timestamp asc
```

Staging application logs have 30-day retention. The build groups use 30 days for
staging and 90 days for production. The existing console's application-output logs and
organization audit feed remain tenant-scoped. Centralized worker, database, relay,
browser error, and production runtime collection need their own target wiring and live
readback. Archive evidence before an explicitly approved staging teardown.

## Local verification, 2026-12-02 ET

Terraform validated both the delivery and staging configurations using the cached AWS
provider. The affected Go packages passed, including a request-log test for the server
request ID, final HTTP status, streaming flush and exclusion of request contents.
Staging bootstrap and freeze tests passed 51 cases with one optional skip.

The CPU candidate with logging code and the embedded console is at
`dist/cli-console-logged-20261202`. All 11 artifact hashes and all build source pins
matched. The release manifest SHA-256 is
`57aa187ad46f33eb856b153b710059329f968b26434af11b4051a37c091b1aea`.
AWS target binding and log delivery still require hosted verification.
