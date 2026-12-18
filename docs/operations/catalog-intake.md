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
| Store | migration 0116 (intake readings, popularity, cursors), `pkg/directory/appdir/catalog_intake.go`; licence records and families are R4's (0115, `catalog_licence.go`) | Idempotent upserts; every write audited in `catalog_audit` |
| Operator API | `/v1/operator/catalog/...` (admin token) | Intake: `GET releases?source&repo&revision&weights_digest`, `PUT releases/{id}/intake`, `GET/PUT intake/cursors/{watcher}/{filter}`. R4's, used by intake: `POST releases/{id}/licence-proposals`, `GET releases/{id}/licence-records`, `GET licence-families`; by the operator: `GET licence-proposals`, `POST licence-proposals/{record}/confirm\|reject` |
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

The watcher only **proposes**: it writes a proposed licence record through R4's
`POST /releases/{id}/licence-proposals` (0115), once per evidence hash (tagged in the record's
note), with the class, the family and the evidence checklist (declared tag, text source pinned
with its SHA-256, base model and its licence, narrowing wording). Reasons, conflicts, further
families and read problems go in the note. Families come from R4's `GET /licence-families`;
`DefaultFamilies()` only adds the marker text and official URLs. The watcher never confirms,
never approves a family and never holds the licence approval token.

An operator decides:

```bash
sema-app catalog-intake proposals                      # every open proposal
sema-app catalog-intake proposals --release rel_...    # one release's licence records
sema-app catalog-intake decide --proposal RECORD_ID --confirm --reviewer NAME --reason "..."
sema-app catalog-intake decide --proposal RECORD_ID --reject --reviewer NAME --reason "..."
```

R4's rules apply (ADR-152 §5 as amended): evidence-based `commercial` confirms with the operator
token alone; `commercial_conditions` needs its family approved first; a decision that loosens a
class needs the user-held `SEMA_LICENCE_APPROVAL_TOKEN`, which `decide` sends from the
operator's environment only when set. To decide a different class than proposed, record it with
`POST /releases/{id}/licence-records`.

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
- A release enters `needs_review` until a licence record is decided: intake's proposal carries the
  GitHub or lab-page text, and the operator's confirmation moves the class.
- The likes bar can skip a repo that becomes popular later than the cursor; run with `--repo`, or
  lower `--first-run`/`--min-likes`, to catch it.

Dry run evidence: [`docs/results/2026-12-17-r6-intake-dryrun/`](../results/2026-12-17-r6-intake-dryrun/README.md).
