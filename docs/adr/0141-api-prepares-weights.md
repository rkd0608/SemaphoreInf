# ADR-141 — The API prepares every revision's weights itself

Status — accepted by the user, 2026-12-16. Built and tested on local Postgres and MinIO; not yet
seen on prod.

## Context

A revision with weights cannot be scheduled until its weights are prepared: downloaded from the
hosted store, every file checked against the manifest, and a prepared receipt recorded. Only
then does the controller ask a provider for a GPU.

Automatic preparation existed only inside the build service, and only for revisions made by a
hosted build. Prod runs no build service. So every GPU app with weights on prod, whether its
weights were uploaded or imported from Hugging Face, sat at `preparation: pending` and
`waiting_for_replica` until an operator ran `POST /v1/artifact-preparation/jobs` and
`sema-app prepare-artifacts` on the API host. The customer saw a deploy that never finished and
no reason why.

## Decision

- Every API host scans for active or desired revisions that declare weights and have no
  prepared receipt, and prepares them, one revision at a time. Deploy path does not matter.
- The existing job row is the lease: a host prepares a revision only if it can enroll the live
  job, so several API hosts never prepare the same revision at once.
- A revision gets three attempts. A retryable failure waits 30 s, then 60 s; a permanent one
  (weights over the limit, a digest mismatch) stops at once. Migration 0103 keeps attempts, the
  last reason and the retry time on the job row.
- App status says `preparing`, `retrying` or `failed`, and `preparation_failure` gives the
  reason, instead of `pending` forever.
- Prod turns it on in the bootstrap: a private systemd state directory on the API host's 80 GB
  root volume, and a 48 GiB limit for one revision's weights.
- The build service's own preparer and the operator endpoint stay as they are.

## Consequences

- A deploy with weights goes from import to a GPU request with no operator step.
- The API host's disk and network now carry weight downloads. One at a time, 48 GiB at most,
  scratch removed after each attempt. Larger models need a bigger volume or a separate preparer.
- A revision that used its attempts stays `failed` until it is redeployed or an operator enrolls
  a job by hand.
