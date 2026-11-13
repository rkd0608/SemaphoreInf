# Pinned runtime secrets on the local exact worker

The local rollout worker reads secret versions from its fenced starting or recycling replica. A
single PostgreSQL snapshot checks the agent epoch, exact active or desired revision, organization,
app, and enabled versions. The local organization key authenticates each encrypted value against
its organization, app, name, and version. A runtime bundle can contain one version per secret name.

The worker delivers the values on stdin to an isolated, independently pinned Linux helper. The
helper verifies that the volume is tmpfs before writing. Docker mounts the volume read-only in the
workload at `/run/semaphore/secrets`, with one file per name. The tmpfs uses `noswap`. The helper
stops once the workload is healthy. Recycle stops the previous workload, reauthorizes the versions,
and populates a fresh tmpfs instance. Cleanup removes the helper, container, and owned volume.
[Docker local volume options](https://docs.docker.com/reference/cli/docker/volume/create/)

The app receives secret files. The worker keeps their values out of Docker arguments and the
container environment. The local profile disables persistent Docker logging for secret-bearing
workloads, since app output could include the values. Startup reports still record the failing
phase and safe reason. [Startup reports](local-startup-reports.md)

## Run the local path

Configure the same `SEMA_APP_LOCAL_ORG_SECRET_KEY` in the local organization API and the trusted
local rollout agent. Create a version with `sema-app org-secret create` and supply its value through
stdin. Use `--image-proof` and `--secret-versions` when deploying or staging the exact revision.

```sh
sema-app app deploy --org "$org" --spec "$spec" --image-proof "$proof" \
  --secret-versions "$version"
sema-app org-secret disable --org "$org" --app "$app" --version "$version"
```

An organization owner or administrator can disable a version. The action is idempotent and
audited. Subsequent delivery, promotion, and rollback check the enabled state. Stopping or
replacing an already-running workload is a separate action, because it may already have read the
value.

## Verification, 2026-11-12

Three race-enabled runs passed on PostgreSQL 17.11 and Docker on an arm64 Mac, at base
`52f8f0b36189` with working-tree changes. The rollout used a pinned Linux amd64 image, prepared artifact, and
dummy secret. An unprivileged app verified the read-only tmpfs and the exact one-file payload.
WebSockets proved original and rotated versions through promotion, historical rollback, recycle
into a fresh process, and cold resume. Docker inspection verified the logging configuration and
absence of the dummy value from the workload command and environment. A foreign app's version was
refused, and a candidate disabled after staging failed in `secret_delivery` before its app started.
The prior revision kept serving. The same rollout retained durable artifact and early-process-exit
reports and confirmed cleanup. [Integrated proof](../../pkg/appapi/local_rollout_test.go)

PostgreSQL refused a disabled version at recycle and fenced a different agent epoch. Docker reaped
an orphaned helper and its volume while preserving an unrelated volume. The CLI tests covered image
proof on both initial deploy and stage. The full Go race suite and `go vet ./...` passed. PostgreSQL
stopped, and the wrapper confirmed removal of the labelled containers, volumes, and fixture storage.
[Recycle proof](../../pkg/appapi/release_image_test.go) · [Reaper proof](../../pkg/agent/runtime_secrets_test.go)

Hosted KMS-backed delivery, explicit environment delivery, and hosted worker isolation remain open.
