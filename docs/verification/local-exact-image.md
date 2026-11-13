# Exact image identity for local organization revisions

The organization deployment API accepts an optional `image_proof` with the initial deploy or
the staged deployment request. The app spec's `image` field supplies the source digest pin.
Use base64 strings for the exact registry bytes. For a single-platform manifest supply `root`
and `config`. For an index also supply `manifest` for its Linux amd64 child. The API verifies
the source hash, descriptor digests and sizes, and the config platform. It rejects ambiguous
amd64 children and an index whose selected child or config fails verification.
[OCI descriptors](https://specs.opencontainers.org/image-spec/descriptor/) · [OCI distribution](https://specs.opencontainers.org/distribution-spec/)

The revision records `resolved_image.reference`, `resolved_image.config_digest`, and
`resolved_image.platform` alongside the canonical spec digest and secret version references.
The local worker claims that revision and creates a stopped container using the child reference
and `linux/amd64`. Before process start it verifies Docker's reported identity against the
manifest or config digest. Rollback copies the stored image identity into the new revision.
The API verifies caller-supplied documents without contacting a registry. Docker fetches image
layers by the child digest when the local cache needs them.

## Verification, 2026-11-12

The working tree was based on `52f8f0b36189`. The PostgreSQL 17.11 integration test passed
five race-enabled runs. It verified source and child digest refusals, platform and ambiguity
refusals, stable idempotent staging, exact worker claim, and historical pins on rollback. The
test supplied registry document fixtures and simulated the database readiness transition.

The local Docker proof used Docker Engine 29.5.3 on an ARM64 host. The public Python echo
fixture resolved to Linux amd64 child `sha256:b95327ce1439e687237841b0210677aeadd62d55a060a5f6bcb9c15bf6251dd3`
and config `sha256:b4403f3b7acf5e0700a5dd4e7ab01456d62b557a208a04f8a42d3470d93b5730`.
The daemon reported the child manifest digest as the stopped container's image identity.
The cold-pull test also exposed stderr progress beside the stdout container ID. The launch
path now reads the create receipt from stdout and accepts the verified Docker manifest or
config identity. A fault fixture returns a different identity and confirms that start is refused.
The real Docker WebSocket test passed after those changes.

The integrated PostgreSQL and Docker rollout passed two race-enabled runs with the pinned image
and unchanged revision inputs in the worker. The local rollout worker received the persisted
pin on every claim, including rollback. New sessions reached fresh processes after promotion,
rollback, recycle, and cold resume. Existing WebSockets kept their original process across
revision switches. A candidate that exited during startup failed once while the active revision
kept serving. A simulated failure to confirm stop held the slot until a subsequent cleanup
succeeded. PostgreSQL shutdown and absence of the labelled test containers were confirmed.
The full Go race suite and `go vet ./...` passed with PostgreSQL available.

The later [local artifact bundle proof](local-artifact-bundles.md) adds prepared read-only mounts
and exact bytes through rollback. [Durable startup reports](local-startup-reports.md) retain the
failing phase and bounded output after cleanup. The later [local runtime secret proof](local-runtime-secrets.md)
combined the image and bundle with a pinned dummy secret. Workload-specific preparation, GPU and
hosted qualification remain open.
[Revision test](../../pkg/appapi/release_image_test.go) · [Docker test](../../pkg/agent/app_replica_test.go) · [Integrated rollout](../../pkg/appapi/local_rollout_test.go)
