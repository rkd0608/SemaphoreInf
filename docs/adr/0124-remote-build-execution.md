# ADR-124 Remote source build execution

Status — implementation direction selected during Plan 29 continuation, 2026-12-03 ET.
Local source capture, CLI preview/archive, source registration, verified upload, target reservations,
registry access accounting, executor leases, launch reconciliation, verified OCI publication and
the guest build command are implemented. Real BuildKit output reached the published revision in
the local API test. The first EC2 lifecycle adapter passes simulated-provider checks. The local
attempt transfer now connects source receipt to independently published guest output. Disposable
VM isolation and hosted infrastructure remain open and retain the project's review and launch
approval requirements.

## Local source verification

`sema-app image snapshot --context .` prints the canonical manifest, total source bytes and
source digest as JSON. Add `--file build/Dockerfile` to choose a Dockerfile or
`--archive /path/to/new-source.tar` to write the captured bytes to a new private archive.
The archive output includes its own transport digest. Existing destination files are refused.
The command requires filesystem access and computes hashes locally.

The [capture and extraction package](../../pkg/buildsource/snapshot.go) applies the pinned
Docker ignore matcher and mandatory exclusions. It captures bytes into private scratch,
validates file identity, rejects links, bounds traversal and archive output, and verifies the
manifest, entry ordering, modes and file/archive hashes on extraction. Partial extraction is
removed on failure. Capture scratch is released on command exit.

The [regression tests](../../pkg/buildsource/snapshot_test.go) exercise deterministic identity,
project edits after capture, Dockerfile-specific ignore precedence, exclusions after negation,
link refusal, Unicode/case and file/directory collisions, oversized files, long archive paths,
cancellation, corrupt data, traversal, extra entries, unsupported extensions and cleanup.
The [CLI test](../../cmd/sema-app/image_snapshot_test.go) uses the command dispatcher and
checks preview/archive identity and refusal to overwrite.

The local upload route below consumes these archives. Hosted source storage, job orchestration
and VM execution remain later stages of this decision.

## Local source registration and access accounting

Migration 0083 adds durable source intents and a global app-name reservation. The local managed
API accepts `POST /v1/orgs/{org}/apps/{app}/deploy-operations/source` with an `Idempotency-Key`
and a JSON body containing `source` (the snapshot manifest), `spec` and optional
`secret_versions`. The current spec template uses the existing valid, artifact-free CPU
WebSocket contract, including its image field. The future publication stage must replace that
field with the verified build result in this same operation before creating its revision.

Registration checks the manifest policy and digest and records the expected app incarnation
or unclaimed/fully retired name. It creates a managed parent in `running/awaiting_source`
with no revision and no traffic commit. The returned `Location` supports ordinary operation
status and cancellation. Status includes `source_sha256`. The manifest is an input declaration;
only the future upload verifier can establish the source receipt from uploaded bytes.

The request body is bounded to 4 MiB. Each organization can have two pending source registrations,
each with a one-hour deadline. Same-key replay returns the existing operation, including terminal
outcomes. Changed input conflicts. Cancellation releases the target transactionally. The regular
reconciler fails an expired, revoked or changed target and releases its reservation. Legacy
app creation, supplied-image deployment and registry access consult the reservation, so they
cannot consume a source operation's name. A different organization cannot reserve that held name.

Registry credential requests now record an access intent before calling the issuer. With migration
0083 installed, an ambiguous issuer response retains a conservative 24-hour expiry bound.
Configured issuers must bound any credential minted by the call to that interval. A confirmed
reply replaces the bound with its actual expiry; an out-of-bound reply is refused and its
reported expiry remains recorded. Neither credentials nor tokens are persisted in this ledger.
The existing per-app issuance rate, actor/app scope and storage cap still apply.

Retired repository removal waits while access is live. Reuse of a fully retired name therefore
waits for both access expiry and repository removal. Registration for an unused/retired name
also refuses outstanding access. Current active apps can register source while their own earlier
access remains live, with retirement still gated on that access. Source registration grants
no upload or execution access. Upload access is a separate recorded grant described below.

The [PostgreSQL integration check](../../pkg/appapi/build_sources_test.go) passed with the race
detector. It covers registration/status across pool replacement, replay/conflict, foreign
reservation, legacy-create and push refusal, cancellation, pending-source quota, revocation,
retired identity binding, and repository removal held through uncertain access until expiry.
Existing managed-deploy, registry, delete, incarnation and migration checks passed in the same
local run. This evidence uses the local API and PostgreSQL, with remote build proof still open.

## Verified local source upload

Start the local organization API with `--source-root /absolute/private/source-directory`.
Create that persistent directory with mode 0700 before startup. It holds source separately from
model artifact storage. Source registration and supplied-image paths work without this option;
upload routes are available when the source store is configured.

After registration, call `POST {operation Location}/source-upload` with deployment-write authority
and `{"archive_sha256":"sha256:…","archive_bytes":1234}`. Use the digest from
`image snapshot --archive` and its actual byte length. The response's `Location` is the
`PUT /v1/build-source-uploads/{id}` destination; the response also contains a one-use bearer token.
This authorizes that upload only. It cannot create a revision or invoke an executor.

Migration 0084 persists the grant's token hash, org, operation, archive digest/length, state and
expiry before returning it. A grant lasts up to ten minutes, bounded by the operation deadline.
Only one unexpired pending/in-flight attempt can exist per operation. Claiming a grant serializes
with cancellation, archive and target checks. Body bytes and socket read time are bounded by
declared archive size and grant expiry. The receiver verifies the registered manifest,
file hashes and whole transport digest through `buildsource.Extract`.

Each attempt has a separate private on-disk namespace. Verification failure removes partial files
and marks the attempt failed where possible. Obtain a new grant to retry the entire archive.
An expired grant cannot commit, and a replacement cannot overwrite its predecessor's files.
If a grant response is lost, write authority remains recorded until expiry; a replacement can
be issued afterward. Partial-file resumption is outside this first bounded path.

Successful extraction is followed by a fresh transaction checking the grant, initiating actor,
operation and target again. It records the verified upload ID and changes the parent reason to
`awaiting_executor`. Reconcile a lost success reply through operation status and another
authenticated grant request, which returns the existing verified receipt with no new token.
The app and revision remain uncreated at this point.

Cancellation can release an app target while an old upload unwinds because the request has
authority only over its own attempt namespace. It cannot qualify source for a replacement
operation. A known database refusal discards the extracted result. An ambiguous database
response retains the directory for readback and cleanup, preserving a possibly committed receipt.

The normal API sweeper removes abandoned namespaces after grant expiry plus one hour and verified
source after its parent has been terminal for at least 24 hours. A live parent pins verified
source. Cleanup records success after deletion, so failed removal remains retryable.
Executor claim now verifies retained inputs before handoff. Power-loss durability, hosted object grants,
storage backpressure and cloud delivery remain unqualified or unimplemented.

The [upload integration test](../../pkg/appapi/build_source_uploads_test.go) passed with local
PostgreSQL and the race detector. It sends an archive larger than 256 KiB over real loopback
HTTP, verifies retained bytes and restart readback, rejects corrupt/foreign/replayed/expired
grants, races cancellation with body receipt and exercises retention cleanup.

## Local executor lease authority

Migration 0085 creates one queued build job in the same transaction as the source receipt,
backfilling verified running operations on migration. Operation status includes `build_job_id`.
The source root enables three supervisor routes, authenticated with the operator credential.

- `POST /v1/operator/build-jobs/{job}/claim` admits a queued job and returns its source receipt,
  monotonic attempt fence and lease credential. The API verifies the exact retained tree before
  handing it off, including refusal of additional files that Docker ignore rules would conceal.
- `POST …/renew` accepts `fence` and `lease`. A lease lasts at most 30 seconds and is bounded
  by the job deadline. The supervisor should renew every five seconds. Cancellation, actor
  revocation, target change and an expired lease refuse renewal.
- `POST …/stopped` accepts the exact `fence` and `confirmed_stopped: true`. This is a trusted
  supervisor assertion about the stopped attempt. A wrong fence or missing confirmation refuses.
  Repeating a confirmed stop is idempotent.

The job deadline is the earlier of the parent deadline and 30 minutes after verified receipt.
One leased or lost job occupies the organization's executor slot. The sweeper marks a lease
lost when it expires or its parent terminates. A lost lease cannot be renewed or automatically
reclaimed. Its slot and source-retention pin survive until the exact attempt's stop confirmation.
This preserves capacity and input ownership while external termination is uncertain.

The stop path records a failed outcome when the parent is still in its build stage. After image
handoff the attempt stops independently and the parent continues through revision readiness.
The supervisor routes establish job admission and fencing. The optional adapter below adds launch reconciliation.
The source verification regression includes altered bytes and additional ignored/private files.

[Lease-loss PostgreSQL test](../../pkg/directory/appdir/build_jobs_test.go) ·
[Supervisor route integration](../../pkg/appapi/build_source_uploads_test.go) ·
[Retained-source check](../../pkg/buildsource/verify_test.go).

## Launch admission and reconciliation

Migration 0086 persists the attempt identity, job fence, launch state and opaque provider handle.
The supervisor commits launch intent before invoking `Start`. Only the transaction that inserts
that intent receives permission to call `Start`. Every later reconciliation uses the same
attempt identity for inspection or termination, including after a lost launch response.

An API embedding a trusted adapter can enable it with `EnableLocalBuildExecutor`.
With that binding, `POST /v1/operator/build-jobs/{job}/reconcile` accepts the current
`fence` and `lease`, under operator authentication. The initial call validates retained
source and the lease before invoking the adapter. The server's normal CLI configuration
currently has no build executor provider binding.

The adapter implements `Start`, `Inspect` and `Stop`. Its observations bind the exact attempt
and a stable provider handle. Observed states are running, stopped and unknown. Missing or
pending provider state is unknown. A stopped observation must guarantee that a delayed create
for the same attempt cannot later launch a resource. Provider implementations need to establish
that guarantee through their create/cancel/readback contract.

A lost or invalid response remains unresolved and returns HTTP 202 requiring reconciliation.
The supervisor never infers termination from an API error or retries `Start` for that attempt.
After cancellation or lease loss, it persists stop intent before invoking `Stop`.
An uncertain stop keeps both the slot and retained inputs. A confirmed stop records the
terminal observation and confirms the job stopped. Recovery also finishes that confirmation
if a prior writer committed only the observation.

The [API integration fixture](../../pkg/appapi/build_execution_test.go) starts one real trusted
test subprocess and loses its launch reply. API replacement and repeated inspection find that
same process. The first stop is uncertain; the second kills and waits for the owned child.
The [launch-admission regression](../../pkg/directory/appdir/build_execution_test.go) also
checks a writer stopping immediately after committing intent, before any observed `Start`.
The successor inspects and cancels that identity while capacity remains held.

These local PostgreSQL/HTTP race checks establish supervisor lifecycle behavior with fixture
adapters. Isolated customer builds and provider-backed VM cleanup remain open.

## Local OCI publication and handoff

With a trusted local executor and configured registry issuer, `PUT /v1/operator/build-jobs/{job}/export`
accepts an OCI layout tar with `Content-Length`, `X-Archive-SHA256`, `X-Build-Attempt`,
`X-Build-Fence` and `X-Build-Lease`. The operator credential authorizes the request. The job
must have a running launch on the current attempt, a live lease, the initiating actor's deploy
authority and the original target reservation. The ordinary CLI API has no executor binding.

The receiver writes allowed layout entries to private scratch and checks the archive and blob
SHA-256s, sizes, descriptor graph, media types and platform. It accepts one `linux/amd64` image
and checks the descriptor-linked image config. Manifests and configs use the existing exact-image
proof limit of 128 KiB. The OCI index limit is 4 MiB. Layer files stay opaque. The archive storage
is request-scoped. The supervisor can resend the identical tar to reconcile an unresolved result.

Migration 0087 records the export identity, source receipt, operation, job, attempt, fence and
planned attempt tag before registry access. Issuance uses the existing expiry ledger. The publisher
looks up the exact tag before writing and reads back the actual manifest and config bytes afterward.
HTTP 202 leaves publication unresolved when readback is unavailable. A matching tag is adopted and a
conflicting tag fails the parent. Cancellation of a pre-creation publication holds an unused app
name through its outstanding publication access. The hosted registry binding still needs immutable attempt tags,
independently scoped output grants and retained export storage with crash cleanup.

The publication receipt commits before revision handoff. The same managed operation creates or
stages the digest-pinned image under the original target lock. Staging preserves the current active
revision until the candidate passes readiness. Operation status carries the source digest, job and
published image. Attempt cleanup retains its slot and source pin until confirmed stopped and
continues independently of readiness after handoff.

The [fixture checks](../../pkg/appapi/build_publication_test.go) exercise archive refusal and
scratch cleanup, then publish a single-layer OCI image to a loopback registry with PostgreSQL 17.11
and the race detector. They cover uncertain readback, replacement API adoption without another
image write, an already-conflicting tag, initial and staged handoff, claimed image identity,
candidate cancellation, executor cleanup and name reuse after an abandoned publication's access
expires. Readiness is reported by a trusted local fixture.
Actual image startup, hosted output storage and provider cleanup remain ahead of qualification.

## Build worker command

The [worker command](../../cmd/sema-app/build_worker.go) accepts a retained source directory,
canonical manifest and digest, a `buildctl` path and digest, and the attempt's local Unix socket.
It supplies the fixed `linux/amd64` target and the daemon's built-in `dockerfile.v0` frontend.
The [runner](../../pkg/buildworker/build.go) rechecks the source, refuses alternate frontend
directives, and starts `buildctl` with an empty Docker configuration and a minimal environment.
The build has a 20-minute deadline, an 8 GiB export cap, and a separate 10 MiB log channel.
The command streams a private OCI tar to stdout. The supervisor checks its exit status before
submitting the tar for independent verification and publication.

`build-worker --transfer-stdin --scratch /absolute/private/scratch --buildctl /absolute/buildctl
--buildctl-sha256 sha256:… --socket /absolute/buildkit.sock` runs the guest transfer workflow.
The supervisor supplies a JSON document over stdin with `url`, `source_sha256`, `source_token`,
`output_token` and `expires_at`. The URL identifies `/v1/build-transfers/{id}` on the private
listener. The guest validates the manifest digest, downloads the complete tar and its digest
trailer, extracts into private scratch, builds and uploads the resulting OCI tar once. Stdout
then returns the archive digest and byte count. The guest removes scratch on success and failure.
Redirects are refused, and HTTP transfer is limited to numeric loopback for local tests.
Production transfer uses HTTPS. The credentials travel through the private input channel.

The [publication fixture](../../pkg/appapi/build_publication_test.go) ran the compiled worker with
BuildKit v0.30.0 through the existing local Docker Desktop daemon. The worker solved the uploaded
`FROM scratch` fixture from the leased, retained tree, and the separate publisher wrote and read
back the OCI image in the loopback registry. PostgreSQL recorded the exact image on the original
operation's revision. The fixture exercises real Dockerfile solving and real registry traffic.
Readiness remains a trusted report in this rehearsal. A dedicated rootless daemon and VM pin,
network boundaries, attempt-scoped storage, hosted log replay and confirmed outer deletion still
need the provider binding. Dockerfile frontend and client flags follow the upstream
[BuildKit reference](https://github.com/moby/buildkit/blob/v0.30.0/docs/reference/buildctl.md).

The [guest image recipe](../../infra/build-ami/README.md) now verifies operator-supplied binary
pins, creates a fresh build account with subordinate IDs, installs a rootless systemd service
and provides the one-attempt stdin entry point. Its daemon uses the native snapshotter, a pinned
OCI runtime and explicit CPU, memory, process and time limits. Shell syntax checks passed on
macOS. The recipe has yet to produce or boot an AMI. A rootless `RUN` test, external egress
enforcement, private grant delivery and confirmed destruction remain required on the selected VM.

## EC2 build VM lifecycle

The first provider binding uses the existing EC2 query and inventory code with a separate build
profile. One launch requests one `c7i.xlarge` with the configured build AMI, private subnet and
security group. Metadata is disabled. The VM has a 40 GiB encrypted gp3 root disk and a private
interface, both marked for deletion on termination. The launch includes no instance profile, key
pair or user data. The configured AMI must contain the pinned rootless guest and one EBS disk.
The source/output relay and the network policy are still required before enabling this profile.
[EC2 instance specifications](https://aws.amazon.com/ec2/instance-types/compute-optimized/) ·
[RunInstances](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_RunInstances.html).

Migration 0088 commits dispatch permission immediately before the one provider create. Stop can
permanently fence an unsent create. After dispatch, a definite EC2 refusal or positive termination
readback is required to release the attempt. The adapter identifies the VM by the attempt's
client token and resource tags and checks its account, subnet and configured profile. Keep this
configuration available until its dispatched attempts settle. The same token is used for readback
and launch correlation. EC2 idempotency is zonal when a subnet is supplied, and DescribeInstances
is eventually consistent, so an empty listing after dispatch preserves the original slot.
[EC2 idempotency](https://docs.aws.amazon.com/ec2/latest/devguide/ec2-api-idempotency.html) ·
[DescribeInstances](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_DescribeInstances.html).

The adapter checks for the terminated VM and reconciles its tagged children before reporting
stopped. While a tagged disk or interface remains, including after a delete request, the attempt
stays unresolved. The generic operator stop assertion cannot release an outstanding EC2 dispatch.
The [EC2 fixture](../../pkg/provider/ec2prov/build_executor_test.go) and
[PostgreSQL regression](../../pkg/directory/appdir/build_vm_dispatch_test.go) cover a delayed
create, definitive refusal, lost create reply, paged recovery and residual scratch. These tests
use simulated EC2 responses. The API has no default EC2 build configuration. Hosted source/output
transfer from EC2, the pinned AMI, egress enforcement and actual provider cleanup remain to be proved.

## Attempt-scoped source and output transfer

The operator waits for a running attempt, then posts the attempt ID, fence and lease to
`/v1/operator/build-jobs/{job}/transfers`. Migration 0089 records one grant pair for that exact
attempt. Only hashes are kept in PostgreSQL. The source credential and output credential are
separate and expire by the job deadline. Repeating issuance retrieves the existing grant ID and
state without reissuing either credential.

The guest listener exposes `/v1/build-transfers/{transfer}/manifest`, `/source` and `/output`.
The trusted deploy API and the guest listener are separate. Source reads require the source
credential, the original verified manifest and a live lease on the same attempt. The source tar
is generated from the retained tree with file identity verification and emits `X-Archive-SHA256`
as a trailer after the complete byte stream. The guest waits for that trailer and uses
`buildsource.Extract` against the independently checked manifest and source digest.

The output credential gets one bounded PUT. The receiver checks the archive length and SHA-256,
stores the exact bytes in the attempt's private namespace, and revalidates the target, actor,
attempt and lease before committing the receipt. An interrupted or cancelled transfer cannot
qualify output. A failed upload needs a new build operation on this first path. Only committed
receipts reach the trusted publisher, and the operator calls
`/v1/operator/build-jobs/{job}/transfers/{transfer}/publish` with the lease. Existing OCI
verification and digest-pinned revision handoff still apply. API replacement can resume
publication from stored bytes. The local sweeper retains committed output through the live
operation and for at least 24 hours after terminal state, while unresolved attempts retain ownership.

The [loopback proof](../../pkg/appapi/build_publication_test.go) runs the compiled transfer mode
through source download, extraction, real local BuildKit and OCI upload over the separate guest
listener. PostgreSQL and the registry proof cover cross-use refusal, output
replay refusal, bad bytes, cancellation during receipt, and same-operation publication after API
replacement. The test uses the local Docker Desktop daemon and a local readiness fixture. The
pinned EC2 image, setup that delivers these grants to it over a private channel, egress policy,
hosted storage, and live VM destruction proof remain open. The
[guest refusal checks](../../pkg/buildworker/transfer_test.go) cover redirect refusal, a missing
completion trailer and scratch cleanup. The test asserts that the compiled guest's logs and
receipt contain neither attempt credential.

## Decision

Use one disposable Linux VM per build attempt with a pinned rootless BuildKit toolchain and
an explicit CPU, memory, disk and deadline envelope. The control plane schedules builds using
durable database jobs. A trusted publisher outside the customer VM verifies an OCI image export
and publishes through the existing app registry. It binds the output to the current build fence
before the managed deployment may consume it.

The first supported image target is the existing `linux/amd64` exact-image contract. Start
with public base images and dependencies, no imported build cache, and no injected build secrets.
Design the later secret and cache modes below now so they cannot silently inherit broad access.
Customer code and Dockerfile commands execute only in the build VM.

| Considered execution choice | Assessment |
| --- | --- |
| Shared persistent BuildKit daemon | Shares daemon, kernel, scratch and cache across customer attempts. Additional isolation and cleanup proof would be required before sharing. |
| Existing release packaging runner | Its operator access and input contract serve platform releases. Admitting customer Dockerfiles would change that trust boundary. |
| One disposable Linux VM per attempt | Selected. Reuses familiar machine lifecycle concepts and gives each attempt its own kernel and scratch, with creation/termination overhead to measure. |
| MicroVM or managed build service | A later provider binding can use these where it satisfies the same isolation, bounded identity, output verification and destruction contract. |

The threat model includes a malicious Dockerfile, compromised frontend or build daemon, hostile
source archive and OCI export, forked background processes, metadata probes, oversized output
and a worker that reports completion after cancellation. Treat the entire customer VM and its
messages as untrusted. The publisher validates claimed output; it never executes it.

## Current source and reuse boundaries

| Component | Source finding | Decision |
| --- | --- | --- |
| Local build | `runImageBuild` invokes Docker buildx with BuildKit and optional environment-backed secrets. Secret-backed console output is suppressed. | Preserve its entry point. Remote source upload and execution receive their own validated request; a customer with no Docker must be able to use it. |
| Publication | `publishWithCredential`, image proof collection and `appregistry.Issuer` produce and validate immutable image references. | Reuse image verification and registry layout in the publisher. Keep push authority out of the VM. |
| Registry lifecycle | Credential authorization is audited before issuance. App retirement removes the name-keyed repository after drain and retention. | Add a durable publication/access reservation before any external issuance or publication. Audit alone cannot gate retirement. |
| Managed operation | The M1 parent starts with a supplied image, creates a revision atomically and reconciles database-only work. | Extend it with pre-revision intent and a linked build job. Preserve the current supplied-image path and its transaction boundaries. |
| Artifact service | Verified weights, upload grants, imports and placement copies have their own authorities and quotas. | Keep weight upload separate. Source snapshots use a dedicated private source prefix and never qualify as model artifacts. |
| Operator packaging | Existing worker-image builder and platform release packaging execute operator-owned inputs. | Customer build execution gets its own provider boundary, credentials and lifecycle. |

[Local build](../../cmd/sema-app/image.go) · [Deployment flow](../../cmd/sema-app/deploy.go) ·
[Registry issuance](../../pkg/appapi/registry_push.go) ·
[Credential gate](../../pkg/directory/appdir/registry_push.go) ·
[Retirement](../../pkg/directory/appdir/org_app_delete.go) ·
[Managed operations](../../pkg/directory/appdir/managed_deployments.go).

## Isolation and substrate

Use a dedicated one-attempt VM with fresh encrypted scratch and an unprivileged build account.
Rootless BuildKit runs with its process sandbox enabled. No host Docker socket, serving-worker
identity, controller token, cloud account credential or unrelated disk enters the VM.
The provider supplies no general machine identity usable by build commands. Block metadata
destinations at the network boundary, including link-local and IPv6 equivalents.

The initial provider-neutral executor contract is `start(attempt_identity, verified_inputs, bounds)`,
`inspect(attempt_identity)`, `cancel(attempt_identity)` and `confirm_destroyed(attempt_identity)`.
The trusted supervisor reports a safe result and export receipt. Attempt identity includes org,
target reservation, job, attempt and fence. A local process or Docker fixture can establish the
job protocol; VM isolation needs a separate real executor test.

Pin the VM image, kernel, BuildKit daemon, Dockerfile frontend and supervisor identities in each
attempt receipt. Permit the operator-pinned frontend only. Reject custom `#syntax` frontends,
extra build contexts and insecure entitlements in the first implementation. Pass only typed build
parameters through argument arrays. No customer text is interpolated into a shell launch command.

Initial qualification bounds are 4 vCPU, 8 GiB memory, 40 GiB scratch including output,
20 minutes execution, 30 minutes total job lifetime and zero GPU. Limit each organization to
one running build and two pending builds. These are configurable qualification defaults, with
hard operator maximums. A retry keeps the original job deadline. Count resources until outer
termination is confirmed, even after a terminal job result. VM creation retries require an
authoritative absent result or an idempotent provider operation, following the existing provider
create reconciliation principle.

Permit DNS only through the configured resolver and outbound HTTPS to public destinations.
The external egress proxy validates each connection and DNS resolution, including redirects,
and blocks private, loopback, link-local and platform service ranges. Enforce byte and connection
limits and expose a dependency-refused reason. A Dockerfile's `RUN` network uses this boundary.
Allowing public HTTPS means source can be sent to a customer-selected public service, so source
and secret handling must reflect that capability. Build output can contain customer source.
The provider implementation must demonstrate enforcement before it is enabled for customer jobs.

BuildKit documents rootless networking limitations and recommends a separate network namespace.
Its process-sandbox disabling option permits access to other daemon-container processes and is
discouraged. These facts support using a VM plus an external network policy as the build boundary.
[BuildKit rootless guide](https://github.com/moby/buildkit/blob/master/docs/rootless.md).

## Source identity, transfer and extraction

The client resolves the chosen project root once, applies Docker context ignore semantics, then
mandatory private-data exclusions. Honor the selected Dockerfile's ignore file when present,
otherwise `.dockerignore`. Apply mandatory exclusions after negation rules, and include the
selected Dockerfile and applicable ignore file in the source manifest. A mandatory-excluded
Dockerfile fails explicitly. Show paths and byte totals in a source preview through the same
snapshot function used by submit.

Mandatory exclusions cover version-control internals, `.env` and `.env.*`, common credential
directories (`.aws`, `.ssh`, `.docker`, `.kube`, `.config/gcloud`), repository runtime/handover
directories, any directory component named `weights`, and file suffixes `.safetensors`, `.gguf`,
`.ggml`, `.pt`, `.pth`, `.ckpt`, `.onnx` and `.bin` (case-insensitive). The credential-directory
and private runtime components apply at any depth. Private runtime components include
`.agent-harness`, `.codex` and `.claude`. These exclusions remain in the versioned policy
even when an ignore file negates them. A source policy error explains that model weights belong in the
artifact upload path. Paths with other names can contain sensitive data; filename policy cannot
identify arbitrary secrets. The client has no automatic permission to read outside the project.

Version 1 limits are 10,000 files, 64 MiB per file, 256 MiB total regular-file bytes and
272 MiB uncompressed archive bytes, with 4 KiB maximum path length and 64 components. Use a
portable UTF-8 relative slash-path representation and reject absolute paths, empty components,
`.`, `..`, backslashes, control bytes, Windows drive/UNC spellings and conflicting file/directory
paths. Reject symbolic links, hard-link aliases (link count greater than one), devices, FIFOs
and sockets. Reject duplicate and case-fold-colliding paths so the snapshot has one portable meaning.

Capture from a root-scoped file descriptor with link refusal at every component. Each included
file is copied into private local snapshot scratch while hashing and counting bytes. Compare
file identity and metadata before and after reading, and reject detected changes. Read the
scratch copy when uploading; never re-open the project path for the final archive. This records
the bytes actually captured, with no promise of a globally atomic live-directory snapshot.
The user can retry a project-change error after stopping its local writer.

The canonical manifest records policy version, selected Dockerfile path and sorted entries of
path, size, SHA-256 and executable bit. Its digest identifies the source. Normalize file modes
to 0644/0755 and omit original owners and timestamps. Hash the canonical manifest and the
transport archive separately. Build settings, target platform and toolchain pin remain part of
the build-request identity. Unused source files still affect the snapshot digest.

Upload to an immutable org/target-reservation/snapshot prefix with expiring grants bound to exact
objects, lengths and checksums. Verify the complete archive and manifest before publishing a
source receipt. Grant issuance alone provides no source receipt. Use existing object-storage
adapters, with a separate source authority and accounting. The extraction receiver enforces the
same limits, checks entry order/type/mode/digest against the manifest and rejects extra entries,
duplicate names and unsupported archive extensions. Extract only into new private scratch with
exclusive file creation and no symlink traversal. Never use shell `tar` on the submitted archive.

Interrupted uploads can reuse completed verified snapshot objects. No partial-file resumption
is required for this bounded first version. Source submission expires after one hour without a
completed receipt and releases only its own reservation after grants expire. A forged receipt,
foreign snapshot, ignored mandatory file and path change during capture must fail before execution.

## Build job and parent operation

The remote CLI first snapshots and registers an immutable source request using a stable operation
key, then uploads under that request and seals its source receipt. Registration creates the
pre-revision managed parent and source/build intent before any VM launch. This requires extending
the M1 parent schema, whose current revision and incarnation fields are mandatory. Replaying the
same registration returns its upload status and parent. Reusing a key with changed source or build
settings conflicts. Closing the CLI leaves accepted work observable by operation ID.

Persist build job identity, actor/scope, target reservation, source receipt, toolchain/limits,
attempt fence, deadline, execution handle, output receipt, publication intent and cleanup status.
Use queued, running, cancelling, succeeded, failed and cancelled states with stage reasons.
Each worker claim advances a fence and obtains a 30-second lease, renewed every five seconds.
On renewal failure the supervisor stops accepting work and requests worker shutdown. The
control plane still verifies outer destruction. A new claim can only adopt verified completed
output or start a replacement after proving the old attempt stopped.

Stages are source verification, executor create/reconcile, execution, export verification,
publication and deployment handoff. Record intent before each external mutation. An attempt
deadline or lost handle can produce `outcome_unknown` with cleanup held. A safe failed build
does not silently rebuild under mutable dependencies. A user retry after terminal failure gets
a fresh operation key. Automatic infrastructure retries are bounded to two attempts when
readback confirms execution never began; each attempt has its own evidence.

Before starting or publishing, revalidate actor authority and target reservation under org locks.
After a verified image is published, the parent feeds its immutable reference and proof to the
existing initial or staged revision transaction. Avoid a second managed submission with a new
key. Preserve the original parent identity through source, build, prepare and serving readiness.
Record source/build success separately from a subsequent deployment failure.

## Image export, publication and retirement

BuildKit exports an OCI layout archive through a job-scoped output channel. The VM receives
authority to write only its attempt's private export objects. It has no registry push credential.
The trusted receiver checks total size, archive paths/types, declared descriptors, SHA-256
digests, sizes, media types, platform and config. Bound descriptors, nesting and blob bytes.
Initial caps are 8 GiB total archive bytes, 4 GiB per blob, 1 MiB config, 4 MiB per manifest/index,
4,096 descriptors and depth four. Count decoded descriptor content before allocating it.
Reuse the existing OCI/image-proof libraries where their APIs permit bounded untrusted parsing.
Do not unpack or run layer contents in the publisher.

The publisher verifies the export object identities in its own storage and constructs the
image proof. A VM's self-reported digest cannot authorize publication. The OCI layout spec
defines descriptor-linked, content-addressed blobs, and BuildKit supports an OCI tar output.
[OCI image layout](https://github.com/opencontainers/image-spec/blob/main/image-layout.md) ·
[BuildKit OCI output](https://github.com/moby/buildkit/blob/master/README.md#oci-tarball).

Reuse the per-app registry and existing deploy-time organization ownership check. A publication
intent names one immutable tag derived from job, attempt and fence. Before a push, record the
target reservation, tag, verified manifest/config digests and a conservative access expiry. The
publisher receives the existing scoped credential in process memory, and persists only its access
reservation. A lost push response reads that exact tag and compares both digests. A matching tag
is adopted; a conflicting tag fails. An absent tag permits retry only while the publication fence
and target are current. Old publishers cannot make a new revision eligible.

Add a name-scoped target reservation before any pre-creation publication. It records org,
app, expected current/retired incarnation (or an unclaimed name), and one writer generation.
First-deploy and legacy-create transactions must check it as well as app registry ownership.
The managed parent binds the resulting app incarnation in the same transaction that creates it.
Foreign org names and retirement in progress refuse the reservation. Deletion fences the
reservation and cancels linked work; it never redirects the result to a new incarnation.

Retirement must inspect outstanding publication and upload access under the same lifecycle locks.
Before calling an issuer, store an issuance intent with a maximum credential lifetime. If the reply
is lost, retain that maximum rather than assuming no credential exists. After a known reply,
record the verified expiry. Repository deletion/name reuse waits for access expiry or demonstrated
revocation, unresolved pushes and cleanup owners. Service-key revocation fences new work but does
not revoke an already issued registry credential. Existing local CLI registry issuance must join
this ledger too, otherwise it can race name retirement alongside remote builds.

Source and output upload grants receive the same intent/expiry treatment in their scoped namespace.
Job/attempt prefixes prevent a late source writer from overwriting a new incarnation's snapshot.
Existing name-keyed artifact upload grants still need a lifecycle fence before name reuse; completed
content addressed blobs can remain reusable only after fresh verification under the new request.
Model artifact completion, reuse and placement remain in their existing authorities.

Pin the verified export, image and source while a nonterminal parent references them. Pinning
and retention claims serialize in the storage authority before scheduling deletion. A publisher's
successful result may coexist with `cleanup.needs_attention`. Releasing references cannot imply
that a VM or issued credential vanished. Retired revision image rules still apply after handoff.
This contract adds explicit access accounting to the existing soft registry storage cap.

## Logs, secrets and cache

Use a bounded persisted event stream per job with server-assigned sequence numbers and attempt IDs.
Append under the current worker fence and cap total stored logs at 10 MiB, truncating with a durable
marker while consuming/discarding further bytes. Escape control sequences for console rendering.
Status and terminal result survive missing logs. A reconnect requests a cursor and sees events
or an explicit retention-gap marker. Persist diagnostic codes without raw provider errors.

Keep source/export objects for 24 hours after terminal completion when unreferenced. Keep safe
job status and terminal metadata for 30 days. Keep operation-key tombstones to prevent silent reuse.
Retain access intents and unresolved cleanup beyond those windows until they are reconciled.
Delete source, logs and exports through scoped retention jobs; report pending deletion.

The initial remote path rejects build-secret requests explicitly. Existing local secret builds
remain available. Later remote secrets need per-job authorization, ephemeral delivery directly
to the VM, versioned references in request identity and no plaintext persistence. Arbitrary
Dockerfile commands that receive a secret can copy it into an image or send it over allowed
egress. Suppress all customer build stdout/stderr and disable cache export for that mode, as
the current local secret-build path does for logs. Never claim secret absence from arbitrary
layers based on redaction or the use of a BuildKit secret mount.

Start cold with no customer cache import/export or reused scratch. The VM and its scratch remain
one-attempt resources. Later cache requires a namespace including org, target reservation, frontend
and build settings, verified descriptors, retention and storage caps. Secret-bearing attempts cannot
export into a shared cache. Cache misses are ordinary execution, and cache authorization failures
are explicit. Mutable package dependencies still make identical source insufficient for deterministic
rebuilds. Record resolved base/frontend inputs and the build receipt without making that claim.

## Implementation order and acceptance

2026-12-10 implementation update: the normal CLI remote-build branch, automatic supervisor,
configuration-bound queue, sequenced logs, hosted spec/weight handoff and trusted weight
preparation are connected. One operator-keyed AMI exposes a forced-command SSH channel with
a fresh per-VM console-bound host key; attempt grants never enter user-data or metadata. The
independent SG recipe and guest firewall restrict private egress separately. The compiled CLI,
real local BuildKit, PostgreSQL and MinIO workflow has local evidence; the AMI has not been
baked/qualified and no paid run was started. Source policy 2 adds `.sema` to mandatory exclusions.
See [the current verification and hosted row](../verification/plan29-remote-build-20261210.md).

1. Implement source capture, canonical manifest, preview and bounded extraction using the same
   policy. Test adversarial archives, link/path changes, case collisions, sensitive-path exclusions
   and unchanged-byte identity. Wire this into the existing deploy entry point when submitting source.
2. Extend the managed parent for pre-revision stages, job leases and target/access reservations.
   Cover request replay, cancellation, stale leases, old app IDs, late credentials and retention races.
   Reuse database rollout transactions. The local M1 supplied-image lane is the compatibility check.
3. Implement the supervised executor protocol and trusted OCI publisher, first with a local CPU
   fixture, then one disposable VM using an explicit provider binding. Verify denied metadata/private
   egress, worker destruction, corrupt export refusal and exact image proof adoption.
4. Qualify the full CLI workflow from a customer process with Docker unavailable. It uploads source,
   streams bounded logs, returns early on interrupt, reconnects to the same job, deploys the image
   and receives useful output. Exercise build failure, cancel, lost worker and foreign-source/output
   refusals. Join operation, job, source, image, revision and usage identities.

The provider binding, current image/toolchain pins and bounded topology are concrete inputs to a
later reviewed hosted proposal. This decision does not qualify a remote build service.
