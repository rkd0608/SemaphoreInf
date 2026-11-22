# R6 worker-start fixes, 2026-11-22

Local verification only; no cloud resources or new run authorization.

The staging controller launch and cleanup policies now accept the run's exact cluster
and placement clusters (`<run_id>-*`) using StringLike. The API's cluster-scoped SSM
permission uses the same boundary. Worker teardown queries use both cluster values
for instances, volumes and interfaces; the legacy single-worker observer remains exact.
The offline policy test asserts these three bounded condition lists. The simulated
teardown test checks the cluster filters used for instance and child-resource cleanup.

Nebius freeze checks require a positive image `status.min_disk_size_bytes` and refuse
an undersized boot disk. This field is confirmed in the pinned gosdk ImageStatus schema.
Boundary tests cover exact fit, a one-byte excess, 30 GiB versus 20 GiB, and missing/zero
metadata. The adapter logs the allocation ID and underlying provider error on failed
creates. Its existing classifier already preserves the wrapped provider error; a fake
RPC refusal test verifies both its classification and the logged cause.

Verification: 47 focused Python tests pass; all six mocked Terraform cases pass;
`go test -race ./pkg/provider/nebiusprov` passes, including the logging regression;
Python lint and diff whitespace checks pass. Terraform and Go fake servers required
local socket access outside the default sandbox. No provider APIs were invoked.

Prepared inputs: `dist/r6-session.XEf6El/nebius-r6e.json`, disk_gib 30, preserving r6d.
Prepared local pack: `dist/w0-assets-20261122-r6e`, copied from r6c's pinned fixture
assets with newly compiled CLI and console-enabled linux/amd64 agent. Agent SHA256:
`88115d03a7ca1eb17974cfb5cf88c8fc68599f4259bd257288b3a8aabb68c6c6`.

This is NOT a frozen runnable R6 packet. The existing Nebius image embeds agent
5512bda5…, so it cannot verify against this new agent digest. Build and qualify a new
Nebius image from this exact pack under a separate reviewed/approved image-build
packet, then re-freeze R6 using fresh read-only cloud checks. Do not modify the old
image reference or plan digest to imply compatibility, and do not launch a paid run
without fresh approval. Existing failed-run evidence and inputs remain intact.

## Pre-commit verification follow-up

The `/verify pre-commit` procedure was read from the user's verify command. Build
and console TypeScript checks pass; all 31 Go packages with tests pass under the
full `go test -race ./...` suite. The combined harness/R6 Python selection passes
92 tests. Touched Python lint, Go vet, credential-pattern scan and diff whitespace
checks pass; no console.log calls were found in console/src. Coverage was not
measured by this run (the recorded local Go coverage-tool limitation remains).
The installed golangci-lint v2.15.0 was built with Go 1.26 and panicked on Go 1.27
sources. Rebuilding that same pinned version with Go 1.27 into /private/tmp allowed
it to run; its two test-format findings were corrected, then provider lint passed
with zero issues. User's hook configuration and root sema-app binary stay unstaged.

Nebius MCP startup was verified separately by a real initialize/list-tools exchange:
MCP SDK 1.16.0 requires an older Pydantic private API; Pydantic >=2.11,<2.12 resolves
the import failure. Set NEBIUS_CLI_BIN to the installed ~/.local/bin/nebius (the
server's default ~/.nebius/bin/nebius does not exist here). The corrected Codex
launcher retains SAFE_MODE=true. No credential values were stored or logged.
