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

## Amendment — 2026-12-17: weights up to 128 GiB; the API host keeps no copy (Plan 39 B4)

Status — proposed 2026-12-17 for Plan 39 R0. Built and tested locally (Go unit tests, local
Postgres); not deployed, not seen on prod. Needs the user's review.

### Context

Plan 39's first pilot, Qwen3-Omni, is 70.5 GB of BF16 weights (65.7 GiB). Two caps refused it:

1. `appspec.MaxArtifactBytes`, **32 GiB**: every manifest over it failed validation in the CLI,
   API and worker, before the 48 GiB limit was ever consulted.
2. This ADR's **48 GiB** limit on the API host, set because preparation downloaded the whole
   revision to the host's 80 GB root volume.

The host's copy was never used. The prepared receipt records the manifest's digest; the host
downloaded each file, checked its SHA-256, and deleted the scratch. Workers download and verify
again before they mount anything. Only the hashing mattered.

### Decision

- **The API host verifies by streaming.** `appartifact.VerifyObjects` hashes each signed object
  version as it arrives: four files at once, up to four 16 MiB parts of each in flight and hashed
  in order from memory (at most 256 MiB buffered), so one large file still uses several streams
  and writes nothing to disk. It returns the manifest digest, as before. A digest mismatch is
  still permanent (`preparation_digest`); a download error still retries.
  `preparation_space` no longer happens on the API host.
- **The platform ceiling rises to 128 GiB** (`appspec.MaxArtifactBytes`). Bounds derived from it
  scale with it: the object receipt reader 16 → 64 MiB, the grant JSON limit 32 → 128 MiB (up to
  8,448 part versions), the per-org pending public-import reservation stays `2 ×` the ceiling.
- **The prod bootstrap cap becomes 128 GiB** (`SEMA_ARTIFACT_PREPARATION_MAX_BYTES`), equal to
  the ceiling. It stays a separate setting so an operator can hold it lower.
- **The per-model bound is the worker's disk.** A Nebius H100 worker has a 465 GiB boot disk
  (ADR-150) holding the image, extraction, logs and the weights; 128 GiB of weights leaves room.
  A worker that runs out of disk fails its start, and the crash-loop guard (ADR-144) stops the
  revision after three identical failures. There is no deploy-time check that a revision's
  weights fit the placement's disk; that is a follow-up, not part of R0.

### Why not the alternatives

- *A bigger API host volume.* It costs every hour, ties model size to one host's disk, and with
  several API hosts each needs it. It changes prod infrastructure, which needs approval.
- *A per-model cap in the catalog.* A model's size is already in its manifest; what varies is the
  machine it lands on. That bound belongs to placement, not to the model.
- *Raising only the 48 GiB setting.* Useless while the 32 GiB validator refuses first.

### Consequences

- Revisions between 32 and 128 GiB validate, import, prepare and are offered to workers. Nothing
  bigger than 17.5 GB has been prepared on prod; the first 70 GB preparation is unmeasured.
- **Open: the ten-minute window.** The API host signs every part's grant once, valid for at most
  ten minutes, under a 20-minute job lease that is never renewed. Every byte must therefore arrive
  within about ten minutes: 70.5 GB needs about 120 MB/s sustained. Prod's API host (m5.xlarge,
  about 1.25 Gbit/s baseline, about 156 MB/s) fits in roughly 7.5 minutes if S3 keeps up; stage's
  t3.large (about 512 Mbit/s baseline) would need about 18 minutes and fail every attempt with
  `preparation_download`. The fix is to renew the lease and re-sign grants while a preparation is
  making progress. It changes this ADR's job fencing, so it is left for a decision, and must land
  before Qwen3-Omni is prepared on stage or on a slower host.
- Workers: at the 61 MB/s seen on 2026-12-17 a 70 GB revision takes about 19 minutes; at ADR-150's
  410 MiB/s disk about 3 minutes, network permitting. Worker grants have the same ten-minute
  signing; how workers refresh them was not checked for this amendment.
- The API host's network still carries every byte once per preparation. Its disk does not.
- Old binaries keep preparing into scratch. The state directory and hourly scratch cleanup stay.
- Public import still stages one file at a time on the importing host and refuses up front when
  free scratch is below the largest file plus 256 MiB (`pkg/appapi/artifact_imports.go`),
  unchanged. A single file near 128 GiB needs that much scratch there. Qwen3-Omni's largest shard
  is about 5 GB.
- Verification: `pkg/appartifact/verify_objects_test.go` (intact, corrupt object, corrupt part,
  mismatched grants), `pkg/appspec/artifacts_test.go` (Qwen3-Omni total, 128 GiB boundary),
  `pkg/appapi/large_artifact_preparation_test.go` and `managed_preparation_outcomes_test.go`.

## Amendment 2 — 2026-12-17: a preparation keeps its lease while it makes progress (Plan 39 B4)

Status: proposed. Requested by the Plan 39 planning session on the user's behalf; it closes the
"ten-minute window" left open by the first amendment.

### Context

Three clocks ended a weight preparation, whatever its progress:

1. The preparation job lease (`app_org_artifact_preparation.expires_at`, 20 minutes, never
   renewed), also the deadline of the preparation's context.
2. A managed deployment's preparation claim (`app_managed_deployments.preparation_lease_until`,
   20 minutes, never renewed); the runner cancels work whose claim has lapsed.
3. The download grants, signed once, each valid for at most ten minutes. A signed GET is checked
   when it starts, so every part had to start within ten minutes of signing.

70.5 GB (Qwen3-Omni) at stage's ~60 MB/s needs about 18 minutes, so it failed every attempt.

### Decision

Fencing stays: one token per job, a lapsed lease is never revived, completion still requires the
live token and the issued-grants mark. What changes is that a **live owner that is making
progress renews its own authority**:

- Every 5 minutes, if bytes were verified since the last check, the preparer renews the job lease
  to 20 minutes from now (`Store.RenewArtifactPreparation`: only the live token of an unfinished,
  unexpired job) and, for a managed deployment, its claim (`Store.RenewManagedBuildPreparation`:
  only the claiming attempt, never past the operation's deadline).
- No progress since the last check means no renewal: a stalled preparer's lease lapses after at
  most 20 minutes, exactly as before, and another API host may take over.
- A failed renewal of either is not retried into the past: the context ends at the last known
  expiry, the attempt fails `preparation_download` and releases its token, as any failed attempt.
- No lease runs past 4 hours from the start of the attempt (`preparationCeiling`; 128 GiB at
  10 MB/s is about 3.6 hours): a renewal that would end later is not made.
- The preparer tracks its lease on its own clock and never later than the database's: each lease
  ends at most 20 minutes after this host asked for it, so a host whose clock runs behind the
  database's cannot keep working past its lease.
- A store that cannot renew managed claims keeps the claim's own deadline, as before.
- Grants are re-signed (`appartifact.VerifyObjectsRenewing`) once the set in hand is 8 minutes
  old. Each is still signed no further than the lease's current expiry and at most ten minutes, so
  a grant never outlives the authority that issued it. A fetch already started finishes on the
  grant it began with. The re-signed set must have the same shape (single object or parts) as the
  first; anything else fails the attempt.
- The issued-grants mark is now written before the first signing rather than after it; completion
  still requires it, and writing it first only errs on the side of "grants may exist".

### Consequences

- A preparation is bounded by progress, the 4-hour ceiling and the operation's deadline, not by
  one lease or one grant. Stage can prepare Qwen3-Omni; a slower host takes longer, not forever.
- The DB load is one renewal per active preparation per 5 minutes, and one re-signing (one
  receipt read plus local presigning) per 8 minutes.
- Worker-side grants (workers materializing weights) are unchanged by this amendment; whether a
  worker refreshes its grants on a long download is still unchecked (first amendment).
- Verification: `pkg/appartifact/verify_objects_test.go`
  (`TestVerifyObjectsRenewingOutlivesOneGrant`: a fake store that refuses fetches started after
  the grant's deadline fails with one signing and succeeds with re-signing),
  `pkg/appapi/preparation_lease_test.go` (renews only with progress; a lost job, a lost claim or
  the ceiling lets it lapse), `pkg/directory/appdir/preparation_renewal_test.go` (only the live
  owner renews; a lapsed or finished job is refused; a claim never passes its deadline).
