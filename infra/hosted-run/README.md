# Hosted CPU dedicated-worker run: orchestration

`infra/validation/ec2_run.py` drives the run described in the
[draft packet](../../docs/verification/ec2-cpu-worker-run-draft-20261113.md). Nothing here has
touched AWS.

## Modes

```sh
python infra/validation/ec2_run.py --plan PLAN --binary sema-app-linux-amd64            # validate offline
python infra/validation/ec2_run.py --plan PLAN --binary sema-app-linux-amd64 --dry-run  # simulated cloud
```

`--run` additionally requires all of the following:

- a fresh, unclaimed, plan-pinned, single-use `campaign_ec2_*_authorization` in
  `docs/verification/gpu-budget.json`;
- an allowance that covers the envelope;
- process-only AWS credentials and `SEMA_OIDC_CLIENT_SECRET`;
- an owner and an output path.

It registers the run in the active-resource list before creating anything. The registration
clears only after teardown is verified empty.

## Stages (one attempt, stop on the first failure)

1. **infrastructure:** `terraform apply` of `infra/terraform/hosted-cpu-run` with the run
   variables.
2. **upload:** the verified agent, these scripts and the migrations go to the run bucket. The
   OIDC client secret is stored as a run-scoped SSM SecureString, sent on stdin, never in argv.
3. **ami:** a temporary build instance runs `infra/worker-ami/provision.sh` against the same
   agent digest. `create-image` and its snapshot are tagged with the run.
4. **control_plane:** `control-boot.sh` runs on the control instance over SSM with non-secret
   inputs only. Every secret is generated there or read from the SecureString, and stays in a
   root-only tmpfs.
5. **release:** you sign in once (`sema-app auth login --origin https://API_DOMAIN`). The
   planned `sema-app` release commands run, then `control-admin.sh prepare` runs the artifact
   preparation job on the control instance.
6. **worker:** the scaler launches exactly one worker for `min_warm`.
7. **enroll:** `control-admin.sh relay` runs `worker-relay --ssm-instance` on the control
   instance, so the admin token never leaves it.
8. **session:** the planned granted session goes through the public gateway.
9. **egress:** from the app container, instance metadata and the internet must be unreachable.

**Teardown always runs:**

- terminate instances tagged `semaphore:run` or `semaphore:cluster`;
- deregister images and delete snapshots;
- delete the SecureString;
- `terraform destroy`;
- require empty listings from the tagging API, from EC2 instances and from images.

## Verification, 2026-11-13

- **Unit tests.** `infra/validation/tests/test_ec2_run.py` passed 23 of 23 against
  `ec2_run_simulated.py`. They cover these cases:
  - a full pass with verified teardown, and the OIDC secret only on stdin, never in argv;
  - a failure injected at each of 8 stages, each still tearing down verified empty;
  - a denied egress path and a second worker failing the run;
  - leftover tagged resources marking cleanup uncertain;
  - a detached worker volume deleted before a verified teardown, and a stuck one marking cleanup
    uncertain (worker volumes and interfaces carry the cluster tag, not the run tag);
  - the wall-clock limit;
  - plan, binary, source and input drift refused before anything runs;
  - the single-use, plan-pinned ledger claim, and registration semantics.
- **CLI dry run.** A placeholder plan with the real reproducible linux/amd64 agent and the
  pinned scripts passed all 9 stages with verified teardown and `cloud_contacted: false`.
- **Static checks.** `ruff check` and `ruff format --check` are clean. The scripts pass `sh -n`.
  `terraform validate` and 5 of 5 offline Terraform tests pass with the relay and parameter IAM
  added, and with the 2026-11-13 child-cleanup permissions (tag the volume and interface on
  launch, describe them, and delete only this run's tagged children).

## Limits

- The simulated cloud models command ordering and state, not AWS behaviour.
- The control boot script, the admin helper and the release commands have only been checked for
  syntax and sequence, never run on an instance.
- The postgres and proxy image digests, the base AMI and the release commands are filled in at
  freeze time.
- The AMI build instance reuses the control role for this one run; a dedicated builder role is
  narrower.
