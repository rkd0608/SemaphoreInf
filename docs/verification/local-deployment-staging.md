# Local deployment staging

Verified 2026-11-11 on the bounded CPU path for [Gate B](../adr/0064-revision-promotion-and-admission.md).
It covers revision recording, operation status, cancellation, transactional admission,
readiness-gated promotion and rollback, and app-level pause, suspend and resume.

## Walkthrough

Stop the older local organization API before applying the migration. Run the new binary's
`migrate` command and restart the loopback API from the
[organization walkthrough](local-organization-onboarding.md). Existing organization-managed
apps are backfilled with an active revision. First-time app registration and exact retries still
use `app deploy --org`. Use a stage request for replacements. The active revision stays in use
while the candidate is staged.

```sh
sema-app deployment stage --org "$sema_local_org" --spec /tmp/echo-next.json \
  --idempotency-key echo-next-001 --secret-versions "$sema_local_secret"
sema-app deployment list --org "$sema_local_org" --app echo
sema-app deployment status --org "$sema_local_org" --app echo --operation "$sema_local_operation"
sema-app deployment revision --org "$sema_local_org" --app echo --revision "$sema_local_revision"
sema-app deployment cancel --org "$sema_local_org" --app echo --operation "$sema_local_operation"
```

Use an existing `echo` spec as the starting point for the candidate and set
`sema_local_operation` and `sema_local_revision` from the stage response. The API returns HTTP
202 and an operation URL. Reuse the same request key for a retry of the same configuration.
The retry returns the existing operation with its current state. Reusing the key for another
configuration returns a conflict. Staging a new candidate supersedes the previously staged one.
Canceling the current candidate restores the desired pointer to the active revision and
retains operation and revision history.

## Warm and promote locally

The opt-in local worker uses two CPU slots for one named organization app. It holds one
replica per revision and excludes these apps from the generic worker and provider scaler.
Use a CPU app spec with `min_warm` at most one and a local image available to Docker.
Run the current migrations with the older local API and agent stopped.

```sh
sema-app agent --local-rollout-app echo --slots 2 --base-port 8765
sema-app deployment status --org "$sema_local_org" --app echo --operation "$sema_local_operation"
sema-app deployment promote --org "$sema_local_org" --app echo --operation "$sema_local_operation"
```

Use a free consecutive port pair. The worker's member identity is derived from the app name.
The status shows `candidate_ready` once the exact staged revision has a ready replica and a
live agent lease. Promotion returns a conflict while the candidate is unready. When promotion
commits, new admissions target the new revision and existing sessions keep their worker until
they end. If candidate startup fails, the operation records failure and keeps the active
revision serving.

## Roll back locally

Use `app status --org "$sema_local_org" --name echo` to capture a serving revision ID before
promoting its replacement. After applying the current migrations, stage that earlier revision.

```sh
sema-app deployment rollback --org "$sema_local_org" --app echo \
  --revision "$sema_previous_revision" --idempotency-key echo-restore-001
sema-app deployment status --org "$sema_local_org" --app echo --operation "$sema_rollback_operation"
sema-app deployment promote --org "$sema_local_org" --app echo --operation "$sema_rollback_operation"
```

Set `sema_rollback_operation` from the accepted response. The operation records
`rollback_source_revision_id` and a new `revision_id` for the candidate. The current revision
continues serving until the fresh candidate is ready and promotion commits. A historical
secret reference points to the original version even after rotation. Missing or disabled
references block promotion. The local worker verifies reference metadata. The hosted path
still needs runtime secret injection and immutable image resolution for tags.

## Pause, suspend and resume

Use a scoped credential with `deploy:write`. A pause stops new and queued admissions and
keeps warm capacity. A suspend also drains the admitted sessions and stops the workers after
the last session releases. Open WebSockets continue on their assigned workers in either mode.

```sh
sema-app app pause --org "$sema_local_org" --name echo
sema-app app suspend --org "$sema_local_org" --name echo
sema-app app status --org "$sema_local_org" --name echo
sema-app app resume --org "$sema_local_org" --name echo
```

Watch `traffic_phase` in app status. Suspension moves through `draining` and `cleanup_pending`
to `suspended`. Resume returns a conflict while a suspension is still draining or waiting for
a stop receipt. Resuming a suspended app can return `warming`. The gateway admits sessions
once the active revision has a ready worker and a free slot. An accepted response for ongoing
drain, cleanup or warmup includes the app status URL in its `Location` header.

## Evidence

- The PostgreSQL API check migrated a Gate A app twice, retained its active revision, and
  verified retry identity through a new API instance, changed-body refusal, cross-organization
  refusal, supersession, cancellation and retained revision history.
- The gateway test queued a request against a full serving replica, advanced the legacy
  registry to a ready revision, and confirmed the queued request used the new replica and
  session settings. The original session held its slot and metered once when released.
  A separate queued request observed app deletion and was refused.
- A real CLI and loopback API passed stage, status and cancel using a scoped service key.
  Existing organization, legacy deployment, admission, fencing and usage checks also passed.
- Tests used an isolated Linux PostgreSQL 16 container with networking disabled except its
  own loopback. Cleanup was verified.
- The rollout proof passed in the focused suite and three repeat runs. It used the same
  worker reconciliation and health-check path with two
  actual CPU echo subprocesses. The gateway used a test-only authenticator. With the old
  replica at capacity, a second WebSocket was refused even after a same-digest candidate
  became ready. After promotion, new traffic reached the candidate and the original
  WebSocket kept exchanging messages with the old worker. The old listener stopped after
  close. A deliberately failing replacement started once, settled as failed, and left
  the promoted worker serving. Hosted session credentials and Docker/GPU fleet rollout
  remain separate verification work.
- The rollback proof used a private socket-only PostgreSQL 17 instance and the same two real
  CPU echo subprocesses. After rotation, rollback restored the original secret version
  reference and staged a fresh revision. A rebuilt API handler returned the same operation on
  retry. New WebSockets reached the restored worker after promotion. The live WebSocket stayed
  on its prior worker, which stopped listening after the session closed.
- A PostgreSQL regression refused rollback with a deploy-only key when the historical revision
  required secret binding. Disabling that version after the candidate was ready blocked
  promotion and a fresh rollback request. The serving revision retained its settings. A
  loopback CLI check verified the rollback route and idempotency header.
- The real CPU echo workers served existing WebSockets through pause and suspend. New
  WebSockets were refused, pause retained warm capacity, and resume after suspension started
  a fresh worker on the same active revision. A deliberately failed stop was retried. App
  status stayed `cleanup_pending` and refused resume until the real worker shut down. Both
  local worker ports were closed at confirmed suspension.
- The PostgreSQL queue test made a slot available after pausing and verified that a queued
  request was refused. It also checked cross-organization refusal, one usage row for the
  completed session, and fencing across a simulated agent rejoin. The lost worker stayed
  pending until the test recorded the new epoch's reap receipt. The live gateway used test
  authentication. Hosted session credentials and provider fleet lifecycle remain open.
- The final API, directory, CLI, gateway, app-control and agent suites passed three
  race-enabled runs. The private PostgreSQL 17 instance was stopped afterward.
