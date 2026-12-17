# ADR-145 — Deploy refuses a GPU image built for a newer CUDA than the fleet's drivers

Status — proposed, 2026-12-16. Built and tested on local Postgres 16; not yet on prod, and off
there until the provider catalog declares a driver fact (see Rollout).

## Context

On 2026-12-16 the vLLM v0.35.0 image (`CUDA_VERSION=13.2.1`, `NVIDIA_REQUIRE_CUDA=cuda>=13.2`)
was deployed to H100 workers. Every GPU worker image pins driver 575.57.08
(`infra/worker-ami/gpu/*.json`, enforced by the worker preflight), which supports CUDA 12.9 at
most. The app could never start; we learnt that only after two hours and two H100s. ADR-144
stops the crash loop after it starts. This ADR refuses the release before it starts, when the
platform already holds both facts: the image's CUDA from its verified image proof, and each
placement's driver from the provider catalog.

## Decision

- **Image fact.** `appspec.ImageProof.CUDA()` reads the image config that `Resolve` verified
  against the digest: `CUDA_VERSION` (set by NVIDIA's CUDA base images), else the `cuda>=X.Y`
  term of `NVIDIA_REQUIRE_CUDA`. An image that names neither is unknown and never refused.
  A label naming the image's own tag (`ai.vllm.image.tag`) is kept only when it is a plain
  `repo:tag`, for the message.
- **Fleet fact.** A provider catalog profile may carry
  `"cuda": {"driver_max": "12.9"}` — the newest CUDA its driver supports — and, only when an
  operator has verified NVIDIA's forward-compatibility libraries on those workers,
  `"forward_compatible_major": 13`. The API reads it from `SEMA_ARTIFACT_PLACEMENT_CATALOG`; the
  controller parses and validates it but does not use it.
- **Rule.** For a GPU revision with a known image CUDA, the candidates are the catalog's GPU
  placements the revision could run on (`AllowsProvider` and `AllowsGPU`). Stage and deploy are
  refused (`image_cuda_incompatible`, HTTP 422) only when there is at least one candidate and
  every candidate is known to be too old: image major > `driver_max` major and > any declared
  forward-compatible major. Majors only, because CUDA minor-version compatibility lets a 12.x
  driver run any 12.y toolkit build.
- **The image's own forward compatibility.** vLLM images ship NVIDIA's forward-compatibility
  libraries (`VLLM_CUDA_COMPATIBILITY_PATH`) behind `VLLM_ENABLE_CUDA_COMPATIBILITY`. When the
  image config or the app's env turns it on, the image is not refused; ADR-144 catches it at
  start-up if it still fails. v0.35.0 ships it off (`=0`), which is what crashed on 2026-12-16.
- **Unknown never refuses.** A candidate with no `cuda` fact, a profile whose catalog entry does
  not say its provider and GPU (host pools, local placements: counted as a candidate for every
  revision), a catalog with no fact at all, an unreadable version, or a revision no placement
  could run — each lets the release through to the existing paths.
- **Message.** It names the image's CUDA and where it came from, each candidate placement's
  driver CUDA, and, for a vLLM image on a CUDA 12 fleet, the `-cu129` build of the same version
  with "check that the tag exists" (we do not query the registry).

## Safety

The check runs after the caller is authorised to deploy for the org, before any revision row
is written, and only on stage and deploy with an image proof; a caller who may not deploy
never learns the fleet's driver facts. It cannot touch a serving revision, a worker or another
organization: it reads only the caller's request and process-wide catalog facts. Rollback re-uses a revision that already ran
and is not checked.

## Rollout

Off until a fact exists. After the binary that understands the `cuda` field is live on both the
API and the controller (older binaries reject unknown catalog fields), an operator adds
`"cuda": {"driver_max": "12.9"}` to each GPU profile in the prod `providers.json` — all four
worker images pin 575.57.08 — and updates `infra/validation/staging_nebius.py fleet_catalog`
to emit it. That step is not part of this change.

**Update 2026-12-17 (ADR-148):** the catalog generators now derive `cuda.driver_max` from the
profile each placement's image was baked from. Revisions record their image's CUDA, and the
allocator routes by it. ADR-149 adds a local warning before upload, and the refusal now names the
catalog engine to use.

## Not covered

- Images that ship CUDA without NVIDIA's env (some PyTorch wheels bundle it); ADR-144 catches
  those at run time.
- The API reads the whole `SEMA_ARTIFACT_PLACEMENT_CATALOG`; the controller runs the profiles
  `--provider-profile` selects from its catalog. If those files ever diverge, the API's set of
  candidates is wrong; operators should point both at the same file (not verified on prod).
- The driver fact is declared, not measured. A worker reporting its driver at enrolment would
  make it exact; the worker preflight already refuses a driver other than the pinned one.
