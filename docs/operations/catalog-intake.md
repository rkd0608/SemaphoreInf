# Catalog intake: from a Hub release to a draft wrapper

Plan 39 R6. Operator runbook and agent workflow for turning a new open-model release on Hugging
Face into a catalog release record (ADR-152 §4.1), a licence proposal (ADR-152 §5) and a draft
wrapper ready for review. **Nothing here deploys, builds images, downloads weights or spends
money.** The watcher is off by default: it runs only when an operator starts it.

## 1. Pieces

| Piece | Where | What it does |
|---|---|---|
| Watcher | `sema-app catalog-intake run` (`pkg/modelintake`) | Reads public Hub metadata (model info, file tree, card) for repos matching filters; writes or updates the release record; records a popularity reading; proposes a licence class; optionally drafts a wrapper |
| Licence evidence | `pkg/modelintake/licence.go` | Card tag (and `license_name` when the tag is `other`); licence text from the Hub LICENSE file, else the official GitHub repo at a pinned commit (found from the card), else the lab licence page (`license_link`); base-model licences; narrowing wording ("released for research", "non-commercial", …) |
| Store | migrations 0116 (intake readings, popularity, cursors) and 0117 (licence proposals), `pkg/directory/appdir/catalog_intake.go`, `catalog_licence_proposal.go` | Idempotent upserts; every write audited in `catalog_audit` |
| Operator API | `/v1/operator/catalog/...` (admin token) | `GET releases?source&repo&revision&weights_digest`, `PUT releases/{id}/intake`, `GET/PUT intake/cursors/{watcher}/{filter}`, `POST/GET releases/{id}/licence-proposals`, `POST licence-proposals/{id}/decision` |
| Draft templates | `pkg/modelintake/drafts/` (embedded) | `engines.json` engine profiles; `Dockerfile.tmpl`, `conformance.sh.tmpl`, `REVIEW.md.tmpl` |

## 2. Running the watcher

The CLI talks to the operator API; credentials come only from the process environment.

```bash
export SEMA_API_URL=https://...        # loopback http is allowed for local runs
export SEMA_APP_ADMIN_TOKEN=...        # never on the command line, never in files
export GITHUB_TOKEN=...                # optional: lifts GitHub's 60 requests/hour anonymous limit
```

One-off intake of named repos, with drafts:

```bash
sema-app catalog-intake run --repo Qwen/Qwen3-Omni-30B-A3B-Instruct --draft-dir drafts --adapter-commit <40-hex semafore-engines commit>
```

Filters (followed orgs and pipeline tags); `--default-filters` adds `any-to-any`, `audio-to-audio`
and `text-to-speech`:

```bash
sema-app catalog-intake run --default-filters --filter author:nvidia --min-likes 20 --first-run 14d --watch 30m
```

- **Idempotent.** A release is found by (source, repo, revision), else by weights digest (a
  card-only commit does not make a new release). A repeated reading changes nothing but a new
  popularity row.
- **Resumable.** Each filter keeps a cursor (`catalog_intake_cursors`, high-water `lastModified`).
  Repos are processed oldest first and the cursor advances after each one. A retryable failure
  (network, 429/5xx after retries, the operator API, the draft writer) stops that filter's pass,
  so the next run starts at that repo; a permanent one (a malformed or oversized response) is
  reported as `failed` and passed, so one bad repo cannot hold back every newer one. If the
  listing needs more than `MaxPages` pages to reach the cursor, the run prints `truncated`,
  processes the newest repos and leaves the cursor alone. `run` exits non-zero when any repo
  failed; `--watch` logs an outage and tries again at the next tick.
- **Stable proposals.** The evidence hash covers what a decision rests on: declared licence,
  licence text SHA-256 (of the page's text, not its markup, for lab pages), families, narrowing,
  base-model licences, gating. It leaves out commits that moved without the terms moving and
  transient read problems, so a re-run proposes nothing new.
- **Bounded history.** At most one popularity reading an hour is kept per release; the release
  row always holds the newest. Times more than 5 minutes ahead of the store's clock are refused.
- **Safe fetches.** Licence pages come from untrusted cards: https only, public addresses only
  (checked after DNS resolution), https-only redirects. Tokens go only to their own API host.
- **Rate-limited.** Hub requests stay under 500 per 300 s; 429 and 5xx are retried with
  Retry-After or backoff; responses are size-capped. Weights are never fetched: sizes and SHA-256s
  come from the tree's LFS metadata.
- `--min-likes` applies to pipeline filters only; followed orgs are taken regardless.
  Explicit `--repo` always runs.

## 3. Licence decision

The watcher only **proposes**. The release record keeps the class R4's intake classifier gives it
(today `needs_review` unless the Hub LICENSE file matches the declared permissive id) until an
operator decides:

```bash
sema-app catalog-intake proposals --release rel_...
sema-app catalog-intake decide --proposal lp_... --confirm [--class CLASS] --reviewer NAME --reason "..."
sema-app catalog-intake decide --proposal lp_... --reject --reviewer NAME --reason "..."
```

Rules (ADR-152 §5): any conflict proposes `needs_review`; confirming `needs_review` is refused
(decide a class or reject). A confirmed `commercial` or `non_commercial` is applied to the release
through R4's recorded licence review. `commercial_conditions` and `needs_agreement` are recorded
as confirmed but **not applied** (`applied = false`) until R4's licence-record migration widens
`catalog_releases.licence_class`; re-deciding then applies them. Families (NVIDIA Open Model
Licence, CC-BY-4.0, OpenMDW, LFM Open, Llama Community) are matched client-side from
`DefaultFamilies()` until R4's family templates land; none is marked approved.

## 4. Wrapper-drafting workflow (agent or operator)

Input: a release record with a proposal. Output: a directory of files for review. The watcher
writes the first draft when `--draft-dir` is set; an agent then finishes it.

1. **Generate.** `--draft-dir DIR --adapter-commit SHA` writes `DIR/<owner>-<name>/<sha12>/`:
   `app.json` (app spec with `session.realtime_adapter`, GPU type and count, artifact manifest),
   `artifact-source.json` (Hub import pinned to the revision), `Dockerfile` (stock engine from
   `engines.json`, R2's `semafore-realtime` adapter built from the pinned semafore-engines commit),
   `conformance.sh` (R2's suite via `sema-bench realtime conformance`), `REVIEW.md` (checklist),
   `release.json` (the record as written). An existing draft directory is never overwritten.
2. **Engine.** If `REVIEW.md` §3 says the adapter has no binding for the model, add one in
   semafore-engines `engines/realtime` (capabilities; turn or duplex), commit, and re-draft with the
   new `--adapter-commit`. Prefer the stock engine (vLLM-Omni) over the lab's code when both work.
3. **GPU fit.** The draft estimates weights × 1.3 against 80 GB per GPU and doubles the count until
   it fits; confirm against the engine's documented memory need and context length.
4. **Pins.** Replace `PIN_AT_BUILD` (image digests) when building and `sha256:PIN_AT_PACKAGING`
   (small non-LFS files, and every file of a gated repo whose tree hides LFS hashes) when packaging.
   `app.json` must then pass `sema-app` spec validation.
5. **Conformance.** Run `conformance.sh` against a replica you started (paid runs need approval
   under the project's rules); keep the report and its SHA-256 for the revision record.
6. **Price inputs and samples.** `sessions_per_replica` is a placeholder (8) until the
   capacity-at-SLO benchmark; the price follows ADR-152's cost-plus rule. Record a short sample
   conversation for the model page.
7. **Review.** Work through every box in `REVIEW.md`. The release stays `new` until packaging
   starts; nothing is listed until R4's licence gate and the release pipeline pass.

## 5. Known limits (2026-12-17)

- Gated repos (e.g. PersonaPlex) answer 401 for the card and mask LFS hashes in anonymous trees:
  no narrowing-wording check and no weights pins from metadata. The proposal records the gap.
- R4's intake classifier needs a matching Hub LICENSE file, so releases whose licence text lives
  on GitHub or a lab page enter `needs_review` and move only on an operator decision.
- The likes bar can skip a repo that becomes popular later than the cursor; run with `--repo`, or
  lower `--first-run`/`--min-likes`, to catch it.

Dry run evidence: [`docs/results/2026-12-17-r6-intake-dryrun/`](../results/2026-12-17-r6-intake-dryrun/README.md).
