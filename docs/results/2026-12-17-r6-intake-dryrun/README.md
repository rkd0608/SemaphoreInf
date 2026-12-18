# Plan 39 R6 intake dry run (2026-12-17)

The done-gate for R6, run on **live public Hugging Face and GitHub metadata**. The target was a
local scratch Postgres 17 (migrations through 0116, including R4's 0115 licence records) behind a
loopback `sema-app api`. Proposals are R4's proposed licence records. No weights
were downloaded, nothing was deployed, and there was no paid run. The runbook is in
[`docs/operations/catalog-intake.md`](../../operations/catalog-intake.md).

## Commands

```bash
sema-app catalog-intake run --repo Qwen/Qwen3-Omni-30B-A3B-Instruct --repo openbmb/MiniCPM-o-4_5 \
  --repo higurashi-ai/Haru-4B --repo nvidia/personaplex-7b-v1 \
  --draft-dir docs/results/2026-12-17-r6-intake-dryrun/drafts \
  --adapter-commit e79666fc3aff9fbffb536cdc1f9ef1dc7ab5de6f --json        # run1.json
# the same again, table output                                              # run2-idempotent.txt
sema-app catalog-intake run --filter author:higurashi-ai --filter pipeline:audio-to-audio \
  --min-likes 20 --first-run 72h --max-repos 60                             # run3-filters.txt
```

## Release records

| Repo | Revision | Modality | Size | Params | Likes | DL 30d | Declared | Hub LICENSE | Gated | Base model |
|---|---|---|---|---|---|---|---|---|---|---|
| Qwen/Qwen3-Omni-30B-A3B-Instruct | `26291f793822` | speech_to_speech | 70.5 GB | 35.3B | 1069 | 308587 | apache-2.0 (tag `other` + `license_name`) | no | no | — |
| openbmb/MiniCPM-o-4_5 | `fb09628e98b1` | speech_to_speech | 20.0 GB | 9.4B | 1217 | 144125 | apache-2.0 | no | no | — |
| higurashi-ai/Haru-4B | `8d6e83bcd370` | speech_to_speech | 10.6 GB | 5.3B | 1476 | 19234 | apache-2.0 | no | no | — |
| nvidia/personaplex-7b-v1 | `fdaf4090a61c` | speech_to_speech | 17.1 GB | 8.4B | 3079 | 313323 | nvidia-open-model-license | no | auto | kyutai/moshiko-pytorch-bf16 (cc-by-4.0) |

None of the four has a LICENSE file on the Hub. R4's intake classifier therefore records all four
as `needs_review` (its backfilled record says "no official licence text is recorded"). The
proposal below is a proposed R4 licence record (ids 2, 4, 6, 8) that an operator confirms.

## Proposed licence classes

| Model | Proposed | Family | Why |
|---|---|---|---|
| Qwen3-Omni-30B-A3B | **commercial** | — | Card `license_name: apache-2.0`. The card links github.com/QwenLM/Qwen3-Omni; its LICENSE at pinned commit `e4235853` reads Apache-2.0. No narrowing wording. |
| MiniCPM-o 4.5 | **commercial** | — | Card tag apache-2.0. The card's explicit licence link is OpenBMB/MiniCPM-V; its LICENSE at `c3386128` reads Apache-2.0. No narrowing wording. |
| Haru-4B | **needs_review** | — | Card tag apache-2.0, and higurashi-ai/Haru LICENSE at `91b24507` is Apache-2.0. The card says "released for research" twice, which counts as narrowing wording and so as a conflict. |
| PersonaPlex-7B | **commercial_conditions** | nvidia-open-model, cc-by-4.0 | The declared NVIDIA Open Model License matches the family. Its text comes from the card's `license_link` (nvidia.com) and carries the family marker. The base model kyutai/moshiko is cc-by-4.0, which adds that family's conditions. The repo is gated, so the card itself could not be read; this is recorded as a problem. |

This matches the positions expected in Plan 39. R4's own classifier, run on the same proposed
evidence, recorded no conflict for Qwen3-Omni or MiniCPM-o, the research wording for Haru-4B, and
for PersonaPlex two conflicts for the operator: the CC-BY-4.0 base licence "needs review" and the
gated repo. Each draft's `REVIEW.md` holds the full reasons and
evidence; `run1.json` holds the proposal payloads.

## Draft wrappers (`drafts/`)

| Model | GPUs (H100 80 GB) | Adapter binding | Files left to pin at packaging |
|---|---|---|---|
| Qwen3-Omni | 2 (engine profile, TP 2) | `vllm-omni-qwen3-omni` | 8 small files |
| MiniCPM-o 4.5 | 1 | none yet (needs one in semafore-engines) | 18 |
| Haru-4B | 1 | none yet (lab vLLM-Omni plugin) | 2 |
| PersonaPlex-7B | 1 | `vllm-omni-personaplex` | 11 (gated tree hides LFS hashes) |

Each draft has `app.json` (it passes `appspec.Parse` once the placeholders are filled; this is
covered by the unit tests), `artifact-source.json`, `Dockerfile`, `conformance.sh`, `REVIEW.md` and
`release.json`.

## Idempotency and filters

- **Second run of the same four repos:** every action was `updated`, with the same release ids and
  the same proposed record ids (the evidence hash is tagged in each record's note, since R4's
  records do not dedupe). Popularity keeps one reading an hour per release.
- **Live filter pass** (`author:higurashi-ai`, `pipeline:audio-to-audio`, 72 h, at least 20 likes):
  it listed 60 repos, created 5 releases and skipped 55 for falling below the likes bar. It took
  about 75 s at the Hub's rate limit. The database then held 9 releases, 9 proposed records and 9
  popularity readings.
- **Lab licence pages are hashed by their text, not their bytes:** one fetch of the NVIDIA page
  hashed differently at the same length, which proposed PersonaPlex again.
