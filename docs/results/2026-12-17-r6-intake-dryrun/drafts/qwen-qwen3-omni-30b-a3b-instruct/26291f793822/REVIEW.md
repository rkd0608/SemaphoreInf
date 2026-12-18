# Review: Qwen/Qwen3-Omni-30B-A3B-Instruct @ `26291f793822` (draft 2026-12-18)

Drafted by the Plan 39 R6 intake from public Hub metadata. Nothing here is built, priced or
deployed. Work through every box; the release stays `new` until packaging starts.

| | |
|---|---|
| Release | `rel_6e7b78e28d187a26f97d` (Qwen/Qwen3-Omni-30B-A3B-Instruct at `26291f793822fb6be9555850f06dfe95f2d7e695`) |
| Catalog model | `qwen/qwen3-omni-30b-a3b-instruct`, app `catalog-qwen-qwen3-omni-30b-a3b-instruct-20261218` |
| Pipeline / library | any-to-any / transformers |
| Popularity at intake | 1069 likes, 308587 downloads in 30 days |
| Engine | vllm-omni 0.34.0, turn |

## 1. Licence (ADR-152 §5)

- Proposed class: **`commercial`**.
  The release record holds `needs_review` until an operator decides.
- Declared: `apache-2.0` (card tag `other`, license_name `apache-2.0`).
  Hub LICENSE file: none (not a blocker when another official source carries the text).
- Licence text: github https://github.com/QwenLM/Qwen3-Omni/blob/e4235853125589c789f06a2dd83e9f4126df5e9d/LICENSE (pinned `e42358531255`), sha256 `8d5eb5f806d0`, reads as `apache-2.0`.

Reasons:

- declared apache-2.0 (card tag "other"); the card text link (github.com/QwenLM/Qwen3-Omni) text at https://github.com/QwenLM/Qwen3-Omni/blob/e4235853125589c789f06a2dd83e9f4126df5e9d/LICENSE is apache-2.0 (sha256 8d5eb5f806d0)

- [ ] Read the licence text at the pinned source; it matches the declared licence.
- [ ] Conflicts resolved (or the class stays `needs_review` / is set stricter).
- [ ] Decide the proposed licence record (R4, 0115): `sema-app catalog-intake decide --proposal RECORD_ID (--confirm | --reject) --reviewer NAME --reason TEXT`
      (records: `sema-app catalog-intake proposals --release rel_6e7b78e28d187a26f97d`). A different class is a
      licence record of its own (`POST /v1/operator/catalog/releases/rel_6e7b78e28d187a26f97d/licence-records`);
      `commercial_conditions` needs its family approved first, and loosening a class needs the
      user-held licence approval token.

## 2. GPU fit

- Weights 70.5 GB; with 1.3× headroom about 91.7 GB → **2 × H100 80 GB** per replica.
- [ ] Confirm against the engine's documented memory need and context length; adjust `gpu.count`.
- [ ] `sessions_per_replica` is a placeholder (8): set it from the capacity-at-SLO benchmark.

## 3. Engine and adapter
- Turn-based; vLLM-Omni 0.34 has no input transcription for Qwen3-Omni (R2 hand-over).
- [ ] Pin the base image digest (`PIN_AT_BUILD` in Dockerfile and app.json) when building.
- [ ] Adapter commit `e79666fc3aff` is the one the conformance run used.

## 4. Weights import pin

- `artifact-source.json` imports from the Hub at `26291f793822fb6be9555850f06dfe95f2d7e695` (no local upload).
- app.json pins 23 files: 15 by the Hub's LFS SHA-256, 8 small files marked
  `sha256:PIN_AT_PACKAGING` (fill in their SHA-256 when packaging).
- [ ] No placeholder left; total within 128 GiB.

## 5. Conformance

- [ ] `./conformance.sh ws://HOST:8000/v1/realtime` on a replica you started (R2's suite); keep the report and its SHA-256
      for the revision record. Real models need `SPEECH_WAV`.
- [ ] Capabilities in `session.created` match what the catalog will list.

## 6. Price inputs (ADR-152 §6.2)

- GPU: 2 × H100; reviewed provider cost from `app_gpu_prices` (operator).
- Sessions per replica at the latency bar: from the capacity benchmark (not the placeholder).
- Preview margin 50% (floor 40%), utilisation 50% for scale-to-zero previews; loss cap $300/model/month.
- [ ] Price record added (`POST /v1/operator/catalog/prices`), or the model is playground-only.

## 7. Samples

- [ ] Two or three short samples recorded from the conformance replica (`PUT …/revisions/{date}/samples`).
