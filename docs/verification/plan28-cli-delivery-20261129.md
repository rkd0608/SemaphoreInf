# Plan 28 CLI delivery and upload reuse — 2026-11-29 ET

This continues Plan 28 slice 2 (D2/D3), after the selected durable import-job gate in
[the import evidence](plan28-public-import-20261129.md). It is local implementation
and fixture evidence, not a hosted deployment or performance result.

## Normal deploy and source descriptions

`sema-app deploy` checks for `artifact-source.json` beside `app.json`. If present, it
validates a public-source description against the already-pinned artifact manifest,
submits the durable import, waits for verified success, then deploys that exact artifact
ID. This path needs no local weight files. Without the source description, the existing
local/private weight-directory flow remains. Explicit `--weights` plus a public source
is refused, as is a source file without a manifest.

The source resolver does no network discovery. It accepts an explicit HTTPS file map
and revision label, or constructs URLs for a Hugging Face model repository at a full
40-character commit. It refuses mutable branch/tag references and mixed source modes.
The manifest's sizes and SHA-256 hashes still need to be supplied. Source metadata,
model architecture and model payloads do not enter platform routing or engine selection.
The connector uses the official [Hub revision/download contract](https://huggingface.co/docs/huggingface_hub/en/guides/download).
Actual public Hub/CDN compatibility is unproved by these tests.

`artifact import`, `artifact import-status` and `artifact import-cancel` provide explicit
operations. Waiting validates job ID, organization, app, state and final manifest ID.
Ctrl-C/timeouts stop waiting without cancelling a durable job. Progress and timing
reports retain the job ID, not source URLs; the deploy trace separates `artifact_import`
from `artifact_upload`. HTTP 202 is accepted only for import submission, not ordinary
uploads. [Quickstart](../quickstart.md#import-public-weights-during-deploy).

## One blob store for ordinary uploads and imports

New ordinary object uploads verify their exact chunk versions, then promote verified
files into the existing organization's versioned blob layout. Completion publishes a
blob-layout receipt understood by grants and placement copies. Upload status reports
fully cached files at their completed offset, so a new manifest sends only changed files.
Public import can reuse an uploaded file, and an ordinary upload can reuse a public-imported
file, including across apps within one organization. Other organizations cannot use it.
Old completed bundle layouts remain readable; no historical backfill is performed.

Promotion currently makes an additional storage read/write copy. Original upload chunks
remain under their existing retention lifecycle. This creates preparation and storage
costs that must be measured; no net speedup or cost saving is claimed. Terminal job metadata
and orphan/chunk/blob retention still need their separate cleanup policy.

## Validation and limits

On the final relevant Go diff:

- Focused CLI resolver/import/deploy-flow tests passed with `-race -count=1`
  (`cmd/sema-app`, 1.876 s package result).
- `TestUploadBlobReuse|TestPublicImport|TestLocalStore` passed with `-race -count=1`
  (`pkg/appartifact`, 1.744 s package result).
- `go vet ./cmd/sema-app ./pkg/appartifact`, `bash -n tools/verify_public_import_jobs.sh`
  and `git diff --check` passed.

CLI checks cover source-mode selection before side effects, mutable-source refusal,
credential/query/unknown-field refusal, async polling and scope/digest checks, interruption,
job failure sanitization, and preservation of ordinary-upload HTTP response semantics.
Storage checks exercise the real object SDK against an in-memory versioned-store fixture:
changed-file upload progress, bidirectional upload/import reuse, corrupt-byte refusal and
tenant separation, alongside existing public import and multipart checks.

Broader CLI regexes initially selected pre-existing listener-based tests and failed to bind
under this execution sandbox; those were not product failures or passing evidence. Parallel
cold race builds then exhausted scratch disk. Both compiler processes exited. The agent
removed only its disposable `/tmp/sema-plan28-import-go-cache` duplicate (about 1.3 GiB) and
reused the operator run's existing Go cache, then ran the focused checks sequentially.
Verification logs, repository artifacts and benchmark/model assets were preserved. About
2.1 GiB free was observed afterward; this does not satisfy an 8 GiB weight-import scratch
reservation on this machine.

No new PostgreSQL or live MinIO result is claimed for this change. The earlier durable-job
SQL/API gate remains evidence for its tested revision; the latest CLI/storage changes need
broader local rehearsal before hosted qualification. The operator verification wrapper now
includes the new tests and existing project-deploy/upload checks for that later rehearsal.
No container, model download, paid launch, cloud deployment or provider teardown occurred.
All registered local jobs settled. Source changes remain uncommitted: this environment still
cannot create `.git/index.lock`. The root binary and hook backup remain excluded.
