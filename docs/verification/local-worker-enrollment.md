# Allocation-bound worker enrollment, artifact delivery and readiness

The prepared-revision allocator records the organization, revision, artifact digest, and provider
reference. Its create request carries release identity and does not carry the generic agent bearer.
The worker enrollment API is enabled only when hosted object storage and an identity verifier are
configured. The legacy allocator and agent API still use their existing credentials.

The trusted operator relays a worker-generated Ed25519 public key to
`POST /v1/worker-enrollment/{allocation}/challenge`. The broker creates a two-minute challenge for
a running, non-orphan allocation and uses its recorded provider reference. The worker signs the
allocation, provider reference, nonce, and public key. For EC2, it also presigns
`GetCallerIdentity` using the instance identity role, with the challenge binding in a signed header.
The broker checks the returned principal and independently requests `DescribeInstances` for that
instance. It compares account, AMI, instance type, subnet, VPC, instance profile, and private
addressing to its configured launch profile. Only a successful, single-use redemption returns a
twenty-minute artifact credential. PostgreSQL stores its hash.
[EC2 instance identity roles](https://docs.aws.amazon.com/en_eu/AWSEC2/latest/UserGuide/iam-roles-for-amazon-ec2.html) ·
[DescribeInstances](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_DescribeInstances.html)

The API reads EC2 settings from `SEMA_WORKER_EC2_REGION`, `SEMA_WORKER_EC2_ACCOUNT`,
`SEMA_WORKER_EC2_AMI`, `SEMA_WORKER_EC2_TYPE`, `SEMA_WORKER_EC2_SUBNET`,
`SEMA_WORKER_EC2_VPC`, and `SEMA_WORKER_EC2_INSTANCE_PROFILE`. The observer uses process-only
`SEMA_WORKER_EC2_ACCESS_KEY`, `SEMA_WORKER_EC2_SECRET_KEY`, and optional
`SEMA_WORKER_EC2_SESSION_TOKEN`.

Trusted bootstrap supplies the worker credential as `SEMA_WORKER_ARTIFACT_TOKEN` and runs
`sema-app prepare-artifacts --allocation "$allocation" --artifact-root "$store"` against
`SEMA_API_URL`. The broker rechecks allocation and revision state, signs only the versions from
the completed receipt, and accepts the exact verification report after issuing grants. The
command verifies the spec, manifest, and every file before publishing the local bundle. A worker
credential cannot use the generic agent API or request another allocation's bundle.

## Verification, 2026-11-12

The local proof uses real MinIO, PostgreSQL, the compiled artifact command, and a fake provider.
It covers operator authorization, recorded provider identity, one-use redemption, foreign and
CPU-job credential refusal, premature or mismatched verification, and access after allocation
release. The EC2 verifier tests use simulated STS and EC2 responses and check nonce binding,
the destination allowlist, and launch-profile mismatch.
[Broker integration](../../pkg/appapi/object_artifacts_test.go) ·
[EC2 verifier test](../../pkg/provider/ec2prov/identity_test.go)

Three focused race runs, the full PostgreSQL-backed Go race suite, vet, and module verification
passed. The wrapper stopped MinIO and PostgreSQL and removed their temporary stores.

The 2026-11-12 proof ended at artifact delivery and its durable verification record. Live AWS
identity was outside that rehearsal.

## Epoch-bound readiness, 2026-11-13

The worker credential now also starts the allocation's agent epoch through
`POST /v1/worker-enrollment/{allocation}/join`. The member ID is the allocation ID. Each join
settles the previous incarnation's replicas, records the new epoch on the enrollment row and
rotates an epoch-bound agent credential. It also clears the earlier verification record. The
`artifacts/verified` report is accepted only while that joined epoch holds a live lease, and it
records `artifact_verified_epoch`. A report before join is refused.

The epoch credential works only on the agent API, only for its own allocation and epoch, and only
while that epoch is current and the allocation is running. Lease liveness is checked per
operation, so a lapsed lease returns the fenced code and a late leave is a no-op, as for other
agents. It cannot call the generic join. It
dispatches to a prepared-worker directory. That directory reports no claim until the current epoch
has verified the bundle, and it allows one replica per epoch. The replica row carries the
allocation's exact revision and spec. Revisions with runtime secrets are refused until hosted
secret delivery exists (CORE-02e). Prepared slots currently run CPU revisions only.

Migration `0029_app_worker_readiness.sql` adds a PostgreSQL trigger that guards every entry into
`ready` for a replica whose agent is a prepared allocation. This covers the prepared directory,
the generic agent API, and direct writes. The allocation must be running and not orphaned. The
replica's app, revision and spec must equal the allocation's. The revision row must exist with
that spec. Its epoch must equal the live member epoch, the joined enrollment epoch and the
verification epoch, with verification recorded under the enrollment's provider reference. A
refused row is skipped, so the caller receives the existing state-conflict error. Other agents are
unaffected. `PreparedWorkerClient` provides the matching `AgentDirectory` over HTTP for the trusted
agent loop. [Store and directory](../../pkg/directory/appdir/worker_readiness.go) ·
[API and client](../../pkg/appapi/worker_readiness.go) ·
[Trigger](../../infra/migrations/0029_app_worker_readiness.sql)

### Verification

The broker integration test now drives the prepared worker over plain-HTTP loopback after delivery
([readiness checks](../../pkg/appapi/worker_readiness_test.go)). It ran on 2026-11-13 against
disposable loopback PostgreSQL 17.11 and MinIO. MinIO was built offline from the cached
`RELEASE.2025-10-15T17-29-55Z` module source with Go 1.25.0 (darwin/arm64, SHA-256
`cf07eec77f66e403b90a19ee097379f830f755463c9fa1f93b863bfee458b0b4`). This differs from the
2026-11-12 build hash because the build path differed. The test passed once with in-process
verification and once with the compiled `sema-app prepare-artifacts --allocation` command
(SHA-256 `4c09c06590e1b060540cf5b7760d2dbb97d0edadfe42babca7406b41123ef0ec`).

It verified these refusals:

- An exact verification report before join, a foreign credential, a short lease and a foreign
  allocation join.
- A generic join with the epoch credential.
- A claim before verification and a second claim in the same epoch.
- Readiness of a replica row altered to another spec or with no revision.
- Readiness after the verification epoch was cleared.
- After rejoin: readiness from the previous epoch, the rotated-out credential, and a current
  credential naming the stale epoch. The rejoin also left the old replica `lost`.
- A claim by the new epoch before reverification.
- A generic incarnation of the same member, for both a plain replica and one carrying the exact
  revision without verification. That generic join also invalidated the prepared epoch
  credential.
- A join after allocation release.

The positive path claimed the exact revision and spec with the resolved image. A reverified
current epoch moved `starting` to `ready`, and the agent's replica list reported it ready and
current.

A mutation run made the trigger always accept. The test then failed at the forged-spec readiness
check, which shows the trigger enforces that check. The migration was restored byte for byte.
The full PostgreSQL- and MinIO-backed Go race suite with the compiled binary, `go vet`, `gofmt`
and `go mod verify` passed. `golangci-lint` reported no findings in the new files. Existing
findings elsewhere remain. The wrapper stopped PostgreSQL and MinIO and removed their data
directories after every run. The local job was settled through the harness.

## Trusted guest bootstrap, 2026-11-13

`sema-app prepared-worker` is the trusted agent of one enrolled allocation. It receives only
`SEMA_API_URL` (HTTPS or numeric loopback) and the enrollment credential
`SEMA_WORKER_ARTIFACT_TOKEN`. It has no database or generic agent credential. It runs the
ordinary agent loop with `PreparedWorkerClient`, one CPU slot, and the exact-replica path with the
worker's artifact store. [Command](../../cmd/sema-app/prepared_worker.go)

```sh
SEMA_API_URL=... SEMA_WORKER_ARTIFACT_TOKEN=... \
  sema-app prepared-worker --allocation "$allocation" --artifact-root "$store" --base-port 18080
```

Each join, including a rejoin after fencing, runs artifact delivery and verification for the new
epoch inside `Join` before the loop can claim. The bundle is downloaded only when absent. An
existing bundle is rechecked file by file. A refused or released enrollment exits instead of
rejoining, because it needs a fresh enrollment. The default migration list now includes 0029.

### Verification

With `SEMA_TEST_DOCKER` and the compiled binary set, the broker integration test runs the
bootstrap against the loopback API with a fresh artifact store and real Docker 29.5.3. The exact
linux/amd64 echo image ran under emulation on arm64. The binary SHA-256 was
`036026fe06895030f5719eff2e9454b3bfcc80c2a7df16252083869cc1a779bd`.

The bootstrap did the following:

- Joined a new epoch and downloaded the bundle from MinIO.
- Recorded verification for that epoch.
- Started one exact container with the bundle mounted read-only at `/semaphore/artifacts`.
- Moved the exact revision and spec to `ready`, and the replica served an echo request.

The test then expired the lease. The bootstrap self-fenced and rejoined with a new epoch. It
rechecked the existing bundle for that epoch and readied a fresh replica, with exactly one
container. SIGTERM exited cleanly, removed the container, left no ready replica and ended the
lease. Stderr did not contain the enrollment credential.

The first Docker run exposed a defect. The lease lapsed while Docker stopped the container, and the
final leave returned 401. The epoch credential now resolves while its epoch is current. The
lapsed-lease case returns the fenced code, and a late leave is a no-op. A deterministic check
covers this. A test-only data race on the subprocess output buffer was also fixed. Four
subsequent focused race runs passed. The full PostgreSQL- and MinIO-backed race suite with the
compiled binary, `go vet`, `go mod verify` and `gofmt` passed. That suite ran without
`SEMA_TEST_DOCKER`. `golangci-lint` reported no findings in the new files. The wrapper removed
PostgreSQL, MinIO, their data and every `artifact-proof-*` container. A manual Docker listing
confirmed none remained. The local job was settled.

## Gateway path, 2026-11-13

Admission needed no change. A granted session selects a `ready` replica of the app's active
revision and registry spec at a live agent epoch. A prepared replica qualifies only after the
readiness trigger accepted it.

The Docker bootstrap test now starts a real durable gateway in process with session grants. It
issues an app-bound session key and a 30-second grant, and opens a WebSocket session at
`/v1/apps/{app}/sessions` with the bearer grant. The test verified these steps:

- The session reached the prepared replica's exact container and echoed a binary frame.
- PostgreSQL recorded the session as `connected` on that replica.
- After a normal close, the session ended under the app's `restart_after_session` policy.
- The replica recycled back to `ready` with the next generation under the same epoch. That
  recycle passed the readiness trigger again.
- The app's per-process health identity changed, which confirms a fresh process.

The fenced rejoin and clean stop then ran as before. The gateway closed and left its membership.

Three race-enabled Docker runs passed, the last with the final code. The full PostgreSQL- and
MinIO-backed race suite without Docker, `go vet`, `go mod verify` and `gofmt` passed.
`golangci-lint` reported no findings in the new code. The wrapper removed every service and
`artifact-proof-*` container. A manual listing confirmed none remained. The job was settled.

## Worker-side challenge relay, 2026-11-13

`sema-app prepared-worker --enroll-stdio` enrolls itself. The trusted operator relay is any
channel that connects the worker's stdout and stdin to an operator holding the operator
credential. The worker runs this sequence:

1. It generates an Ed25519 key in memory.
2. It writes one JSON line to stdout containing only `allocation_id` and `public_key`.
3. It reads one bounded JSON challenge line from stdin, with a deadline.
4. It refuses the challenge unless it names this allocation and key, carries a `wn_` nonce, is
   unexpired, and names the provider resource the worker runs as.
5. It signs the binding, adds the provider proof and redeems the one-use challenge.

The private key and the redeemed credential stay in process memory. They never enter the
environment, files or logs. Supplying `SEMA_WORKER_ARTIFACT_TOKEN` together with `--enroll-stdio`
is refused. [Command](../../cmd/sema-app/prepared_worker.go)

```sh
sema-app prepared-worker --enroll-stdio --identity ec2 --allocation "$allocation" \
  --artifact-root "$store" --base-port 18080
```

The EC2 identity uses IMDSv2 only at `169.254.169.254`, with no proxy and no redirects. It reads
the instance ID and region, and refuses a challenge naming another instance. It reads the EC2
instance identity role credentials and refuses credentials that expire within a minute. It then
signs the existing challenge-bound STS proof. [EC2 worker identity](../../pkg/provider/ec2prov/worker.go)
· [Instance identity roles](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/iam-roles-for-amazon-ec2.html#ec2-instance-identity-roles)

The `local-test` identity mirrors the local fixture verifier. It is accepted only with a numeric
loopback API and an explicit `--provider-ref`. It carries no authority, because a hosted control
plane verifies the provider's own identity.

### Verification

- **EC2 prover unit test.** A fake IMDSv2 server served metadata only to its session token. The
  worker-produced proof was accepted by the verifier with simulated STS and DescribeInstances
  responses, and the STS request carried the instance role's session token. The prover refused a
  foreign instance, nearly expired credentials, and non-link-local or non-loopback origins.
  [Test](../../pkg/provider/ec2prov/worker_test.go)
- **Relay unit test.** A real redeem round trip verified the signature against the relayed public
  key. The worker refused another key, another allocation, an expired challenge, another provider
  resource, a non-nonce and a closed relay, and none of these reached redeem. It also refused the
  local-test identity against an HTTPS API and an EC2 identity with a caller-chosen provider
  reference. [Test](../../cmd/sema-app/prepared_worker_test.go)
- **Docker integration.** The integration test expired the earlier test credential and started
  the bootstrap without `SEMA_WORKER_ARTIFACT_TOKEN`. The test acted as the operator relay: it
  created the challenge with the operator credential and passed it back. The bootstrap then
  redeemed, joined and verified the bundle, and served the gateway session and recycle. It
  completed the fenced rejoin and the clean stop. The expired credential's join and a replayed
  challenge request were refused. Stdout carried only the relay request, and stderr contained no
  worker credential.

The Docker test passed three times, the last with the final binary (SHA-256
`08b5c5423837b7722363a70983fa2b0959b288c2d1b5c4170794a4d470e0f5d5`). The non-Docker path also
passed. The full PostgreSQL- and MinIO-backed race suite without Docker, `go vet`,
`go mod verify` and `gofmt` passed. `golangci-lint` reported no findings in the new code. The
wrapper removed every service and `artifact-proof-*` container, a manual listing confirmed none
remained, and each local job was settled.

## Gateway-to-worker mutual TLS, 2026-11-13 (CORE-02d local)

The control plane holds an ingress CA (`SEMA_WORKER_INGRESS_CA_CERT` and `_KEY`, PEM files).
Worker enrollment now refuses to start without it. Every prepared-worker join carries a fresh
P-256 key request. The API checks the request's signature before it starts the epoch, then
signs a 12-hour TLS server certificate. The certificate's only identity is
`semaphore://allocation/{allocation}/epoch/{epoch}`, and the join returns it with the CA.
[Ingress package](../../pkg/ingress/ingress.go) · [Join](../../pkg/appapi/worker_enrollment.go)

The worker ingress has these properties ([worker ingress](../../pkg/ingress/worker.go)):

- It runs inside `prepared-worker` on `--ingress-port` and requires TLS 1.3.
- It serves only the certificate of the current epoch, and nothing before the first join.
- It accepts only client certificates from the same CA that carry `semaphore://gateway` with
  client-auth usage.
- For each request it confirms through the epoch credential that the named replica is ready at
  the named generation in the current epoch.
- It strips every `X-Semaphore-*` header and forwards only to the app's loopback-published port.

A prepared replica's endpoint is now always `https`. The claim records its ingress identity in
`app_replicas.ingress_identity` (migration 0030). The readiness trigger now also requires an
`https` endpoint and exactly that allocation and epoch identity.

For organization apps, admission returns the identity, and the lease carries it with the replica
and generation. A gateway dials such a lease only over TLS with its client certificate
(`SEMA_GATEWAY_INGRESS_CA`, `_CERT` and `_KEY`). It checks the chain to the CA and accepts only
the exact admitted identity instead of a hostname, and it sends the replica and generation
headers. It never falls back to plaintext: without an ingress credential, a bound lease is
refused with 502 before any upstream contact.

### Verification

- **Ingress unit tests.**
  - Nothing was served before a certificate was installed.
  - A bound request was forwarded, and no platform header reached the app.
  - The ingress refused: a missing binding, another replica, a stale or invalid generation, a
    client without a certificate, a gateway certificate from another CA, a worker certificate
    presented as a gateway credential, and plain HTTP.
  - The gateway refused another epoch's or another allocation's identity.
  - Rotation stopped serving the old epoch.
  - The ingress refused to install a certificate for another identity or for a key it did not
    generate.
  - The authority refused a mismatched CA key, invalid requests, non-P-256 keys, non-platform
    identities and lifetimes over 24 hours.

  [Test](../../pkg/ingress/ingress_test.go)
- **Integration test (PostgreSQL and MinIO).** A join without a key request, or with a forged
  one, was refused before starting an epoch. Readiness refused a replica whose identity named
  another epoch, whose identity was cleared, or whose endpoint was downgraded to `http`. A
  mutation run that removed the trigger's ingress clause failed the forged-identity check, and
  the migration was restored byte for byte.
- **Docker integration.**
  - The relay-enrolled bootstrap advertised `https://127.0.0.1:{ingress}/echo`.
  - Plain HTTP to the ingress did not reach the app.
  - The granted WebSocket session went through the gateway over mutual TLS, echoed, ended and
    recycled the replica as before.
  - A gateway without ingress credentials received 502 for the same app, and its session ended
    without recorded upstream contact.
  - After the fenced rejoin, the previous epoch's identity was no longer served. The new epoch's
    identity forwarded a request for the current generation, and a request naming another
    generation got 409.
  - Clean stop and cleanup followed.
- **Credential loading test.** The API refused enrollment without the CA files. The gateway
  refused a partial credential and loaded a complete one.
  [Test](../../cmd/sema-app/prepared_worker_test.go)

Two Docker race runs passed with binary SHA-256
`37d1abc606991deb0fde6fed84e1b4a45db8643db4613d43198fb1f0392db38b`. Later edits touched only
test files. The full PostgreSQL- and MinIO-backed race suite without Docker, `go vet`,
`go mod verify` and `gofmt` passed. All organization test schemas now include migration 0030.
`golangci-lint` reported no findings in new code. Two existing `CloseNow` findings in the proxy
are unchanged lines. The wrapper removed every service and container, and the job was settled.

Process note: one non-Docker PostgreSQL and MinIO run started before its local-job registration.
The wrapper confirmed its cleanup. Every later run was registered first.

## Hosted runtime secret delivery, 2026-11-13 (CORE-02e local)

Prepared workers now run revisions that pin secret versions.

- **Claim.** The claim response carries `RuntimeSecrets`, so a remote agent cannot start such a
  revision without loading them. Before this change the flag was unexported and invisible to
  remote agents.
- **Request.** The worker requests values with `POST /v1/agent/secrets` using its epoch
  credential. Generic agent credentials always receive 409.
- **Authorization.** The control plane rechecks the running allocation, its exact revision and
  spec, and that the pinned versions are enabled. The request must name this epoch's own
  replica while it is `starting` or `recycling`.
- **Decryption.** The control plane opens each version with its organization secret key, bound
  to the version's identity. That key stands in for a KMS decrypt. Responses are `no-store`,
  the server clears values after encoding, and the hosted API requires HTTPS.
- **Worker.** `prepared-worker` reuses the existing agent path: per-container read-only tmpfs
  files, no persistent Docker logging, reauthorization at every start and recycle, and reaping
  of labelled secret volumes.

[Delivery query](../../pkg/directory/appdir/runtime_secrets.go) ·
[Route and client](../../pkg/appapi/worker_readiness.go)

### Verification

The integration fixture now deploys the prepared revision with one pinned secret version.

**PostgreSQL and MinIO path.**

- The claim required runtime secrets, and the starting replica received exactly the pinned value.
- Delivery was refused for another replica, for a generic agent credential, for the current
  credential naming another epoch, and for a replica already `ready`.
- Delivery was also refused to a superseded epoch after rejoin.
- A mutation run that removed the `starting`/`recycling` condition failed the ready-replica
  check. The source was restored byte for byte.

**Docker path.**

- The relay-enrolled bootstrap received the secret through its epoch credential and started the
  exact container with `/run/semaphore/secrets` mounted read-only. The app read the exact value.
- The value was absent from the container environment and the worker's stderr. The container's
  log driver was `none`.
- The gateway session, recycle, mutual TLS checks and rejoin followed. Each recycle reauthorized
  the secret.
- After the owner disabled the version and the epoch was fenced, the worker's join was refused
  with 409. No new epoch, replica or container started.
- After stop and one control-plane sweep, no app container, secret helper or secret volume
  remained.

Two defects in the new test were found and fixed. First, the fixture created a secret with an
invalid file name directly through the store. The agent correctly refused it, and the fixture now
uses a valid name. Second, the container count included the per-replica secret helper. The test
now counts app containers by label and requires every labelled container and volume to be gone
at stop. The join refusal for a disabled version is now mapped to 409 instead of being logged as
a server error.

Four Docker race runs passed. The last used the final binary, SHA-256
`75aeea1185dcfcf7f6a1084cfb913c89368e92fd4f08b75bc0093d5ae81887ce`. The full PostgreSQL- and
MinIO-backed race suite without Docker, `go vet`, `go mod verify` and `gofmt` passed.
`golangci-lint` reported no findings in changed code. The wrapper now also removes labelled test
volumes. The job was registered before each run and settled after.

## Prepared-worker lifecycle and adversarial checks, 2026-11-13 (CORE-02f local)

The startup reporter and retirement interfaces are now exported. A remote prepared worker
implements them through its epoch credential, and the agent loop uses them unchanged.

- **Startup reports.** Each startup phase and the terminal report are stored against this
  epoch's own starting replica. Only the platform's phase and reason codes are accepted, never
  free text. A bare `starting→failed` is recorded as `phase_failed`.
- **Stop confirmation.** A replica that is no longer current, because the allocation or revision
  changed or the app was suspended, first moves to `retiring` and stays non-admittable. The
  worker stops the container, and only that confirmation marks the replica `removed`. A rejoin
  removes earlier epochs only after the host reaps its labelled containers. The generic path
  used to mark `removed` before the container was closed.
- **Operator status.** `GET /v1/worker-enrollment/{allocation}/status` (operator credential)
  reports the lifecycle phase: `booting`, `enrolling`, `waiting_for_agent`,
  `verifying_artifacts`, `waiting_for_claim`, `starting`, `ready`, `serving`, `draining`,
  `recycling`, `retiring`, `failed`, `cleanup_pending` or `stopped`. It also reports the
  enrollment and verification timestamps, the challenge, credential and lease deadlines, and
  each replica's state, generation, startup phase and safe failure reason. It never includes
  provider error text, credentials or app output.

[Lifecycle](../../pkg/directory/appdir/worker_lifecycle.go)

### Verification

**PostgreSQL and MinIO path.**

- Status moved through `waiting_for_agent`, `verifying_artifacts`, `waiting_for_claim`,
  `starting` and `ready` at the expected points, and reported `stopped` or `cleanup_pending`
  after release.
- A recorded startup failure appeared in status with its phase, reason and time. The failed slot
  was cleared before the next claim.
- Refused writes: an unknown phase, a free-text reason, a superseded epoch's phase write, and
  retirement of a current replica.

**Docker path.**

- The remote agent recorded its startup phases through `application_startup`, and status
  reported `serving` during the gateway session.
- After the fenced rejoin, the earlier epoch's replica was `removed` once the host confirmed the
  reap.
- **Corrupt bundle.** After one file was altered and the epoch fenced, every following join
  refused the bundle with a manifest mismatch. Nothing claimed or started, and status stayed at
  `verifying_artifacts`. After the exact bytes were restored, a newer epoch served again.
- **Suspension.** After the app was suspended, the worker retired its replica, stopped the
  container and confirmed the stop. The replica went through `retiring` to `removed`, never
  `lost`. Suspension then completed, and resume was accepted. A fresh replica became ready in
  the same epoch.
- **Wiped scratch.** After the bundle was deleted and the epoch fenced, the next join downloaded
  the pinned object versions again, recorded verification for its own epoch, and became ready.
- The secret-disable block and clean stop followed.

A mutation run that skipped the `removed` update in `ConfirmStopped` failed the suspension
check, and the source was restored byte for byte.

**Docker Desktop finding.** In an earlier ordering, the wipe ran right after a container that
had mounted the same bundle path was removed. Docker Desktop for macOS then reported the
republished directory as missing ("bind source path does not exist"), although the worker had
verified it on the host. A standalone reproduction confirmed this file-sharing behavior on
macOS. Linux worker hosts mount directly. The test now accepts either a ready replica or a
remotely recorded `container_creation` failure, and logs which occurred. Both final runs reached
ready.

Three final Docker race runs passed with binary SHA-256
`305f0c65b3e091a8a1a20900d271a29dcdcc6e17456d589356f7c1b9672d1915`, which a clean rebuild
reproduced. The full PostgreSQL- and MinIO-backed race suite without Docker, `go vet`,
`go mod verify` and `gofmt` passed. `golangci-lint` reported no findings in changed code. The
wrapper removed every service, container and volume, and the job was settled.

## Gateway-path health before admission, 2026-11-13 (CORE-02f local)

A prepared replica in `ready` is not admittable until a gateway has probed the app's declared
health path through the replica's mutual TLS route, at the replica's current generation.

- **Probe.** A gateway configured with an ingress credential runs the probe beside lease
  renewal, never blocking it. The request carries the exact epoch identity and the replica and
  generation headers. The worker ingress forwards it only after confirming that generation is
  serving.
- **Record.** The result is written under the gateway's live lease, and only for the exact
  replica generation, epoch and identity that was probed. A failure records a fixed code
  (`unreachable`, `timeout`, `unhealthy_status` or `invalid_target`) and is retried at most once
  per second.
- **Admission.** For organization apps, admission requires
  `gateway_path_generation = generation` on any replica with an ingress identity. Every recycle
  therefore needs a new passing probe.
- **Status.** The lifecycle status reports `gateway_path_pending` until the probe passes, plus
  the probe time and failure code per replica.
- **Command.** `durable-gateway` uses the same `SEMA_GATEWAY_INGRESS_*` credential to probe and
  to dial. [Probe](../../pkg/directory/appdir/gateway_probe.go) ·
  [Migration 0030](../../infra/migrations/0030_app_replica_ingress.sql)

### Verification

- In the PostgreSQL path, readiness without a gateway reported `gateway_path_pending`.
- In the Docker path, the first ready replica was `gateway_path_pending`, with its startup phases
  recorded.
- A gateway holding a credential from another CA recorded `unreachable`. Its granted admission
  for the app was refused, and the status stayed pending.
- The real gateway's probe then passed with a timestamp, and the phase became `ready`. The
  granted session then ran, with `serving` reported during the session.
- After the restart-after-session recycle, the next generation was not admittable until the
  gateway probed it again. The no-credential gateway check, rejoin rotation, corrupt and repair,
  suspension, wipe, disable and stop checks followed.

A mutation run that removed the admission clause failed the unprobed-admission check. The
source was restored byte for byte.

Two final Docker race runs passed with binary SHA-256
`828b36e364cbd29dac1582f066fef5ff29f321553393288fd1b6406e616fe06a`, which a clean rebuild
reproduced. The full PostgreSQL- and MinIO-backed race suite without Docker, `go vet`,
`go mod verify` and `gofmt` passed. `golangci-lint` reported no findings in changed code. The
job was registered first and settled.

## Workload-native probe, 2026-11-13 (CORE-02f local)

A WebSocket app spec may declare an optional `probe`: the message to send (opaque bytes, base64
in JSON), the reply prefix it must produce, optional `"text": true`, and `timeout_s` of 1–60.
Both messages are limited to 4 KiB. Specs without a probe keep their canonical digest; a spec
with one binds it. The platform assigns no meaning to the bytes.
[Spec](../../pkg/appspec/appspec.go) · [Quickstart field](../quickstart.md)

After the health probe passes, the gateway opens the app's WebSocket path through the same
mutual TLS route, with the exact identity, replica and generation. It sends the declared
message and requires a reply of the same type that starts with the declared bytes. Only then is
the generation admittable. The native result has its own generation column and status flag. A
failure records `native_probe_unreachable`, `native_probe_timeout` or `native_probe_mismatch`.
[Probe](../../pkg/directory/appdir/gateway_probe.go)

### Verification

- **Spec unit tests.** Omitting the probe left the digest unchanged; adding one changed it. The
  spec refused: empty or oversized messages, a missing or excessive timeout, invalid UTF-8 for
  text, unknown fields, null values, and non-WebSocket protocols.
  [Test](../../pkg/appspec/probe_test.go)
- **Probe unit tests.** These ran against a real worker ingress with mutual TLS in front of a
  fixture app. The health and native exchange passed for an echo. They reported
  `unhealthy_status` for a failing health path and `unreachable` for another epoch's identity.
  They reported `native_probe_mismatch` for different bytes or another message type, and
  `native_probe_timeout` when no reply came. [Test](../../pkg/directory/appdir/gateway_probe_test.go)
- **Docker integration.** The fixture app declares a probe that the echo server answers. Every
  admittable generation had both the health probe and the native exchange verified, including
  after recycle and rejoin.

Two final Docker race runs passed with binary SHA-256
`c39747b8ed9336864ddd837b1df8fe4f3cc09c75ad4e81769340c31181b6a6e2`, which a clean rebuild
reproduced. The full PostgreSQL- and MinIO-backed race suite without Docker, `go vet`,
`go mod verify` and `gofmt` passed. `golangci-lint` reported no findings in changed code. The
job was registered and settled.

Boundaries:

- The native probe uses the app process before its first user session. With
  `restart_after_session`, the first user therefore reaches a process that has answered the
  probe. The quickstart tells customers to choose a message that is safe to send before their
  first user.
- No integration run produced a native failure, because the echo app always matches. The unit
  tests cover the failure codes.

## Operator tooling, 2026-11-13

Three commands cover the operator side of the dedicated-worker path.
[Commands](../../cmd/sema-app/ingress_ops.go)

```sh
# Once, on the control plane: a new ingress CA in a private directory.
sema-app ingress-ca init --dir /etc/semaphore/ingress-ca --days 365
# API: SEMA_WORKER_INGRESS_CA_CERT=.../ca.pem SEMA_WORKER_INGRESS_CA_KEY=.../ca-key.pem

# Per gateway, renewed at most every 30 days. Prints the three SEMA_GATEWAY_INGRESS_* paths.
sema-app ingress-ca gateway-cert --ca-dir /etc/semaphore/ingress-ca --out-dir /etc/semaphore/gateway-a --days 30

# Per worker enrollment, connected to the worker's stdout and stdin by a trusted channel.
SEMA_API_URL=... SEMA_APP_ADMIN_TOKEN=... sema-app worker-relay --allocation "$allocation"
```

- **Key files.** The commands create files with exclusive create, so they never replace an
  existing CA or credential. Each directory must have no group or other access. Keys are
  written with mode 0600 and never printed; the output lists paths and the expiry only.
- **Lifetimes.** Gateway certificates may now last up to 30 days. Worker epoch certificates stay
  limited to 24 hours.
- **Relay.** `worker-relay` accepts exactly one line naming its own allocation and an Ed25519
  key, with no unknown fields, before contacting the control plane. It writes a challenge only
  when the reply binds the same allocation and key.

### Verification

- **Command unit tests.**
  - The CA and key were written with modes 0644 and 0600, and the output carried no key
    material.
  - The commands refused to overwrite an existing CA or gateway credential, to write into a
    group-readable directory, and to issue a gateway certificate for more than 30 days.
  - The issued files loaded through the same loaders the API and `durable-gateway` use.
  - `worker-relay` refused another allocation, a short key, an extra field and an empty relay,
    and none of these reached the control plane. It also refused a rejected operator credential
    and a challenge returned for a different key.

  [Test](../../cmd/sema-app/ingress_ops_test.go)
- **Docker integration.** The test now uses the compiled `worker-relay` as the operator relay.
  The worker enrolled through it and completed the whole chain. A relay started for another
  allocation was refused with no output.

Two Docker race runs passed with binary SHA-256
`bc62128284b9d55c44a4869a875e88f8511f58578f1cb7b033c072b14a34d574`, which a clean rebuild
reproduced. The full PostgreSQL- and MinIO-backed race suite without Docker, `go vet`,
`go mod verify` and `gofmt` passed. `golangci-lint` reported no findings in new code. The job
was registered and settled.

## Worker network profile and default-deny egress, 2026-11-13 (CORE-02d local)

**EC2 launch profile.** The verifier now pins exactly one worker security group
(`SEMA_WORKER_EC2_SECURITY_GROUP`). It also requires IMDSv2 tokens, a metadata hop limit of 1
and an enabled metadata endpoint, and refuses any public address on a network interface. These
add to the existing account, AMI, type, subnet, VPC, profile and private-address checks. The
security group's own rules are an operator responsibility. They should allow inbound traffic
only from gateway ingress and outbound traffic only to the control plane and artifact store,
and the verifier does not yet read them. [Verifier](../../pkg/provider/ec2prov/identity.go)

**Workload egress.** For prepared workers, the app container now joins only its own `--internal`
Docker network and publishes no port. A platform forwarder publishes the declared port on host
loopback and can connect only to the app. It uses the pinned helper image and runs as `nobody`,
read-only, with no capabilities and no logs. Before the app starts, the launcher verifies three
placements from inspect:

- the network is internal;
- the app is on that network alone;
- the forwarder is on it and the default bridge.

Close removes the forwarder, then the network. A rejoin reaps labelled networks after their
containers. Other exact replicas are unchanged unless they opt in. [Egress](../../pkg/agent/egress.go)

### Verification

- **EC2 unit tests.** A simulated DescribeInstances response that drifted from the profile was
  refused for each of these: another security group, an extra security group, optional IMDS
  tokens, a hop limit of 2, and a public interface address. The worker-side IMDS proof test uses
  the pinned profile. [Test](../../pkg/provider/ec2prov/identity_test.go)
- **Probe on this host.** A standalone run confirmed the pattern before implementation. The host
  reached the app through the forwarder. From the app container, instance metadata, `1.1.1.1`,
  `host.docker.internal`, the bridge gateway and external DNS were all unreachable.
- **Docker integration.** The app container had exactly one network, and it was internal. From
  inside the app, these paths were all refused:
  - instance metadata, `1.1.1.1:443` and `8.8.8.8:53`;
  - the test's own PostgreSQL and MinIO through `host.docker.internal`, the bridge gateway and
    the Docker Desktop host address;
  - DNS for `example.com` and `host.docker.internal`.

  Serving, gateway sessions over mutual TLS, recycle, rejoin, corrupt and repair, suspension,
  wipe, disable and stop all worked through the forwarder. No labelled container, volume or
  network remained after stop.

Two defects were found and fixed in the test. First, the slower fenced shutdown (forwarder and
network teardown) outran a fixed eight-second window in the corrupt-bundle check. The check now
waits for the refusal itself, while still asserting that nothing starts. Second, the fixture
controller's one-minute lease, which nothing renews, expired once the chain ran past 60 seconds,
and `allocator.Release` then returned "member fenced". The fixture now uses a ten-minute lease.

After both fixes, five Docker race runs passed, the last at 61 seconds, with binary SHA-256
`16aa81dbfb154f77db4bfdc2d0aa9a7a1d0c95b1531893232eb562753873a265`, which a clean rebuild
reproduced. The full PostgreSQL- and MinIO-backed race suite without Docker, `go vet`,
`go mod verify` and `gofmt` passed. `golangci-lint` reported no findings in new code. One
existing `resp.Body.Close` finding in the verifier's fetch helper remains. The wrapper now
also removes labelled test networks. The job was registered and settled.

Boundaries:

- Peer isolation follows from per-replica networks but was not exercised with two replicas.
- Per-destination egress allowlists (with DNS and redirect protection) are not built, so an app
  that needs outbound access cannot yet declare it.
- The forwarder is Python on the pinned helper image. It is not hardened for high connection
  counts.
- The security group's rules and the private subnet's routing are not verified from AWS.

## EC2 prepared-worker launcher, simulated, 2026-11-13

`ec2prov.Launcher` is an `appdir.PreparedRevisionProvider`. It refuses generic creates and any
request without the exact prepared revision, artifact digest and resolved image, or one that
carries a generic agent token. A refused request never reaches EC2.
[Launcher](../../pkg/provider/ec2prov/launcher.go)

Each prepared allocation becomes one `RunInstances` call:

- The pinned AMI and instance type, and the instance profile.
- One network interface in the pinned private subnet with exactly the worker security group, no
  public address, and deleted with the instance.
- IMDSv2 required with a hop limit of 1, and termination on shutdown.
- Allocation and cluster tags, and the allocation ID as the idempotent client token.

The request is signed with process-only launcher credentials, separate from the identity
observer's.

**User data.** It holds no credentials. It checks the SHA-256 of the trusted agent baked into
the AMI and creates private relay FIFOs. It then reads the private address from IMDSv2 and starts
`prepared-worker --enroll-stdio --identity ec2` with the control URL, allocation and ports. All
values are validated, so nothing can break the shell quoting.

**Errors.** Known request rejections, such as capacity, limits, invalid parameters or
authorization, are reported as definitely not created. Unknown client errors, server errors,
lost responses and receipts without an instance stay ambiguous, so the allocator reconciles
them by tag instead of retrying. `List` filters by cluster tag across all live instance states,
and `Terminate` treats an instance that no longer exists as terminated.

### Verification

- **Launcher unit tests** against a simulated EC2 Query API.
  [Test](../../pkg/provider/ec2prov/launcher_test.go)
  - The tests checked every `RunInstances` field and the SigV4 signature scope.
  - The user data passed `sh -n` and contained the pinned digest check and the worker command.
  - No credential or token marker, access key, launcher secret or session token appeared in the
    request body or user data.
  - The launcher refused non-prepared requests and unsafe profiles: plain-HTTP or quoted control
    URLs, an unpinned agent, path traversal, shared ports, no security group, and an unsafe AMI.
  - The tests checked the definite and ambiguous error classes, tag-scoped listing, idempotent
    termination, and that an invalid reference never reaches EC2.
- **Allocator test against PostgreSQL** with the launcher on a simulated EC2 endpoint. The
  allocator allocated the prepared revision as one tagged, client-token-bound instance and
  recorded it as running. A second allocation over capacity created nothing. Reconciliation found
  no orphan or absent instance, and release terminated exactly that instance.
  [Test](../../pkg/appapi/ec2_allocation_test.go)

The full Docker chain passed again with binary SHA-256
`39f04b2d4f58224928029bcbb91c8113a115ee1d1b8d6bc676b70f0a8d2ac9bb`. The full PostgreSQL- and
MinIO-backed race suite without Docker, `go vet`, `go mod verify` and `gofmt` passed.
`golangci-lint` reported no findings in new code. No AWS endpoint was contacted, and the job was
registered and settled.

Boundaries:

- The SSM relay and the AMI recipe exist but have run only against simulations and local
  shells.
- The AMI with the pinned agent, the security group rules and subnet routing, and a live
  RunInstances call have not been built or verified.

## Scaler-driven prepared allocation and EC2 controller, 2026-11-13

**Scaler.** When the controller's provider supports prepared revisions, each scale pass also
covers organization apps that are open for admission.

- **Demand.** The pass reads held sessions and live waiters, including queued session grants,
  and counts dedicated workers already allocated for the active revision in this cluster.
- **Allocation.** It allocates the active prepared revision up to `max(min_warm, demand)`, within
  `max_replicas` and the cluster cap. A revision whose artifacts are unprepared, whose pinned
  secrets are unavailable, or which no longer exists is skipped and counted, not logged as a
  controller error.
- **Retirement.** An idle worker is retired atomically, then its instance is terminated.
- **Unchanged.** Legacy apps and providers without prepared-revision support behave as before.
  Stale and dead allocations follow the existing release rules.

[Scaler](../../pkg/directory/appdir/scaler_prepared.go)

**Controller.** `sema-app controller --provider ec2` builds the launcher from these settings:

- the same `SEMA_WORKER_EC2_*` profile the API's identity verifier uses;
- `SEMA_EC2_CONTROL_URL`, `SEMA_EC2_AGENT_PATH`, `SEMA_EC2_AGENT_SHA256`, `SEMA_EC2_APP_PORT` and
  `SEMA_EC2_INGRESS_PORT`;
- process-only `SEMA_EC2_LAUNCHER_*` credentials, refused when they match the observer's
  credentials.

### Verification

- **Controller unit test.** The controller refused to start without launcher credentials, with
  the observer's credentials reused, with a plain-HTTP control URL, with an unpinned agent, with
  no security group, and with shared ports. It accepted a valid profile.
  [Test](../../cmd/sema-app/ec2_controller_test.go)
- **PostgreSQL scaler test** with simulated EC2. While the app was suspended, a pass allocated
  nothing. After resume, one pass launched one worker for `min_warm`, and the next pass launched
  nothing more. Release terminated it. [Test](../../pkg/appapi/ec2_allocation_test.go)

The full Docker chain passed again with binary SHA-256
`0a9c06d84b6920d7bcf194aaf86c52627ecc31666bda58c34cd2c56f452bf1f5`. The full PostgreSQL- and
MinIO-backed race suite without Docker, including the existing legacy scaling tests, passed,
along with `go vet`, `go mod verify` and `gofmt`. `golangci-lint` reported no findings in changed
code. No AWS endpoint was contacted, and the job was registered and settled.

Boundary: no test yet exercises demand above `min_warm` from queued grants, or idle retirement of a
prepared worker. Both reuse the legacy paths, which are tested for legacy apps.

## Worker AMI recipe and hosted relay channel, 2026-11-13

**Boot script fix.** The earlier user data opened the relay FIFOs with plain read and write
redirections. That would have blocked the agent before any relay attached, because opening a
FIFO waits for the other end. The FIFOs are now opened read-write, so the worker's key line
waits in the pipe buffer and its challenge read waits for the relay's write. A shell
reproduction showed this on macOS and in the pinned Linux image: the relay read the key line and
the worker received the challenge, with no deadlock.

**Hosted relay.** `ec2prov.SSMRelay` uses Systems Manager Run Command (`AWS-RunShellScript`) on
exactly one instance.

- **Read.** One command reads the worker's key line with a 60-second timeout.
- **Write.** A second command writes the challenge back base64-encoded, so its content can never
  become shell syntax on the instance.
- **Command.** `sema-app worker-relay --ssm-instance <id>` runs the same checked relay as the
  stdio mode. It delivers the challenge only if the challenge names that exact instance. It uses
  process-only `SEMA_SSM_*` operator credentials.
- **Payloads.** Both payloads, the public key and the challenge, are non-secret by design, so
  SSM command history may retain them.

[SSM relay](../../pkg/provider/ec2prov/ssm_relay.go)

**AMI recipe.** `infra/worker-ami/provision.sh` covers Amazon Linux 2023 x86_64.

- It verifies the uploaded agent against `AGENT_SHA256` and installs it at
  `/opt/semaphore/sema-app`.
- It installs and enables Docker and the SSM agent, and pre-pulls the pinned helper image.
- It removes SSH authorized keys, build-host credentials and cloud-init state, and writes no
  credentials.

The README lists the private-subnet, security group, VPC endpoint, IMDS and instance-profile
requirements. The AMI has not been built. [AMI](../../infra/worker-ami/README.md)

### Verification

- **SSM relay test** against a simulated Systems Manager endpoint that acts as the instance.
  [Test](../../pkg/provider/ec2prov/ssm_relay_test.go)
  - The read returned the worker line, after polling through `InProgress`.
  - The exact write command ran in a real shell against a real FIFO. A hostile challenge
    containing quotes, `$(id)`, backticks and a `touch` arrived byte for byte, and nothing ran.
  - The relay refused a multi-line challenge and an invalid instance, reported a `TimedOut`
    command, and refused an empty worker line.
- **Operator relay test.** The worker received the challenge for that instance. A challenge
  naming another instance was not delivered, and a failed read never reached the control plane.
- **AMI test.** The script passes `sh -n`. Its helper image equals the agent's pinned
  `secretHelperManifest`. It contains the digest check, the SSM enable and the key removal, and
  no credential references. [Test](../../pkg/agent/worker_ami_test.go)
- **Launcher test.** The rendered user data now requires the read-write FIFO opens.

The full Docker chain passed with binary SHA-256
`ac918fb85803dac8eaed3f7ec0339569b699ea05412817152d21e8274ccf567c`. Afterwards a lint fix only
regrouped imports in `launcher.go`, which shifts line tables, so the rebuilt hash is
`0d38a44fc07cc37236080227ce9f9d6dcba90530be945d811f4283fbfb1c4873`. The full PostgreSQL- and
MinIO-backed race suite without Docker, `go vet`, `go mod verify` and `gofmt` passed.
`golangci-lint` reported no findings in new code. No AWS endpoint was contacted, and the job was
registered and settled.

### Remaining boundary

This is local evidence with a fake provider and a loopback API. `worker-relay` exists, but the
hosted channel that connects it to a worker (for example a provider run-command service) does
not. A worker whose credential expires after 20 minutes exits on its next rejoin and must be
re-enrolled by restarting it. The EC2 prover ran only against fake IMDS and simulated AWS
responses. The gateway reached the replica over plain loopback HTTP, with no private subnet or
mutual TLS. Other boundaries remain open:

- Live EC2 launch, live instance identity, and the hosted operator relay.
- Credential rotation within one epoch. The epoch credential lives as long as its epoch.
- The rest of CORE-02d: per-destination egress allowlists, live verification of the subnet
  routing and security group rules, and a two-replica peer test. Also open are renewal
  of the 12-hour epoch certificate within one epoch, CA rotation, gateway certificate
  certificate renewal without restart, and keeping the CA key in a KMS or HSM.
- The rest of CORE-02e: a KMS-backed decrypt in place of the control plane's organization key,
  and the explicit environment delivery option. Separate registry and build secrets, and the
  incident runbook for values an app already read, are also open.
- GPU slots.
- The remaining CORE-02f items:
  - denied network paths;
  - `validated`, `prepared` and `waiting for capacity` reported for the revision rather than
    the allocation;
  - stored deadlines for each phase.
