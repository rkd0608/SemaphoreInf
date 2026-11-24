# R7 fast iteration on one H100 staging environment

2026-11-24. Proposed development and qualification workflow for the selected Nebius H100 path.

The last H100 run spent 16m19s applying infrastructure and 7m37s starting roles. The first
worker took 1m51s from accepted create to successful provider completion. Cloud-init reported
the bootstrap format problem about 30 seconds later, but the suite waited until the controller
released the allocation roughly 11 minutes after create. The target is to do the 24-minute
staging setup once per approved debugging window and surface a worker failure as soon as there
is decisive boot or enrollment evidence. [H100 result and diagnosis](../verification/r7-nebius-capacity-20261124.md).

## Before starting staging

1. **Fix both known blockers together.** Render the Nebius worker bootstrap as valid
   `#cloud-config` with a root-only script and an explicit command to run it. Test the rendered
   document and invoke the extracted script against a local stub so we can catch syntax errors,
   hash failures and a missing agent invocation. Give the Nebius worker an explicit TLS control
   origin for worker requests. Inventory all routes the agent needs from claim through lease
   renewal, artifact verification and replica readiness. Use an allowlisted worker entry point
   with its own listener or equivalent boundary, a default deny action, and the existing
   allocation proof and rate limits. Verify that it cannot route customer or operator endpoints.
   [Nebius user data](https://docs.nebius.com/compute/virtual-machines/create) · [AWS listener rules](https://docs.aws.amazon.com/elasticloadbalancing/latest/application/listener-rules.html).
2. **Make boot evidence actionable.** Parse the Nebius serial CLI's multiple JSON records and
   collect them by instance ID during provisioning. Emit credential-free milestones for provider
   create, cloud-init script entry, runtime verification, TLS, claim, join, heartbeat, and replica
   readiness. Join the serial and API records on allocation and provider instance IDs. Surface
   a definite format error or permanent refusal immediately while retaining the existing
   authoritative cleanup, fencing and retry behavior for ambiguous or transient failures.
3. **Freeze and rehearse locally.** Validate the route and its deny cases in Terraform, exercise
   the bootstrap payload, and run the R7 harness and three image-proof checks. Freeze the exact
   H100 artifacts after the fixes. The current receipt binds one specific worker binary and
   runtime profile. Reuse it only when those pins match; otherwise one new real-device bake is
   part of the approved window. Check live capacity, image slots and the current ledger before
   launch.

## One approved staging window

1. **Bring up staging once and sign in once.** Retain the same API origin, database, CLI profile
   and disposable test organization. Add a pre-workload session check on attach so a still-valid
   CLI session can be reused. Prompt for Auth0 only when the legitimate session is missing or
   refused. The current `Suite.organization()` starts a new sign-in in a fresh process, so this
   reuse must be implemented and tested. The initial browser approval stays human.
   [ADR-098](../adr/0098-cli-sign-in-through-the-console.md).
2. **Start with one real GPU Echo worker.** Publish the frozen fixture and require evidence for
   create, bootstrap, enrollment, ready and one public-ingress echo round trip. Skip the longer
   workload measurements until those stages succeed. Use the same placement and normal
   controller path as full R7. The first success criterion is a usable GPU session. Timing is a
   development target, measured from deployment to either first echo or a named failed stage.
3. **Iterate at the failed step.** Retain a failed environment for diagnosis and stop launching
   workloads while it is being inspected. Record the exact failure and the fix. For a harness or
   fixture change, validate the new inputs and replay the affected workload on the existing
   stack with a fresh revision or disposable fixture as appropriate. Reuse the registered
   environment and its authenticated profile. For controller or API changes, add a limited
   staging redeploy path that verifies affected roles, code hashes, configuration and rollback
   before starting a new allocation. Build this when a controller/API iteration is actually
   needed. Existing `--attach` only resumes the live environment and rejects deployed artifact
   drift. Changes to network topology or other infrastructure still go through a reviewed plan.
   [Current attach implementation](../../infra/localstack/staging_suite.py).
4. **Run full R7 after the smoke succeeds.** Run GPU Echo, Speaches STT and the streaming LLM
   in order, collecting GPU-01 through GPU-04 on the final pinned candidate. If the staging
   revisions stayed identical to the frozen candidate, keep the stack and run the remaining
   measurements in the same suite or an explicit continuation that revalidates the pins.
   After any development redeploy, validate the final deployed manifests against a fresh freeze
   before counting qualification. Use a clean launch if the deployed state cannot be proved.
   Keep separate results for exploratory runs and the final qualification.

## Boundaries and first deliverable

- Approve a window with a wall-clock limit, an aggregate budget and an explicit limit on worker
  launches. Use one GPU at a time. Start only the approved resources and stop initiating work at
  the deadline. Failed suites remain registered and notify the operator for manual teardown.
  Successful qualification uses verified teardown. Record cleanup and reservations in the ledger.
- Implement the two fixes, the serial capture correction, and the short GPU Echo stage first.
  Reuse the current launcher and keep-on-failure behavior. The single live window should first
  show a named boot/enrollment outcome and then proceed directly to the full R7 measurements
  if the smoke passes. Defer an always-on staging service, general hot redeploy tooling and
  separating controller and worker image build pipelines until measured iteration needs them.
- A full R7 result requires the accepted device proof, real workload output, recycle baseline,
  timing agreement and verified cleanup. Local checks and the smoke have narrower claims.

## First implementation pass

The Nebius launch payload now uses a private cloud-config script. The tests parse the generated
YAML and run the script with a stub whose digest matches the declared agent. GPU staging adds
an HTTPS worker listener on port 8443. Only the prepared worker's POST routes are forwarded;
the default response is 404. The customer listener on 443 retains the operator address rule.
The worker listener uses the live allocation proof and worker credential checks in the API.

The slot wait now collects safe boot milestones from Nebius serial JSON records. It reports
definite bootstrap, runtime and enrollment failures during provisioning. The first successful
GPU Echo measurement is recorded before the remaining lifecycle cycles. Runs kept after failure
preserve the failed fixture for inspection, subject to the controller's normal dead-worker
cleanup. An attached run reuses a still-valid CLI session and the same test organization, and
preserves prior attempts by allocating a fresh app name and work directory.

Go tests for Nebius, the app API and `sema-app` passed, as did seven mocked Terraform checks
and 119 Python checks with one skip. Candidate `dist/r7-session-20261124-h100-fast` passed the
offline launcher, simulated suite freeze and three live public registry proofs. The candidate
has a new agent digest and needs a new hardware bake. Nebius reported high H100 availability
and three of five image slots used at preflight. No resources were created. The $10 bake and
$20 suite still require fresh approval. General in-place API and controller redeploy remains
deferred.

## First live run with the fast-iteration packet

The approved H100 bake passed. The hosted run reached the GPU Echo worker with one Chrome
approval. Cloud-init parsed the generated config and invoked `runcmd`, then the worker script
failed with `Permission denied` before agent startup. The exact serial message was available
about 30 seconds after VM creation. The runner returned `never_ready` nine minutes after the
message because the live parser did not recognize it. The parser now surfaces that message as
a definite bootstrap failure. The successful H100 bake and the retained run are recorded in the
[verification report](../verification/r7-nebius-capacity-20261124.md).

The failed GPU Echo app is suspended, with its revision and the AWS staging stack retained.
A tested patch passes the private runtime script to `/bin/sh`. The frozen R7 runner requires
its pinned release sources and artifacts when attaching. A controller change would invalidate
qualification against the old plan. The next bounded development run needs a verified controller-only rollout
and a targeted smoke on the retained environment, subject to fresh authorization. Qualification
requires an exact matching plan and real-device receipt for the final release.
