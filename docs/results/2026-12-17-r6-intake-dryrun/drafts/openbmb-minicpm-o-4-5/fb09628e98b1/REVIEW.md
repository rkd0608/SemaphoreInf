# Review: openbmb/MiniCPM-o-4_5 @ `fb09628e98b1` (draft 2026-12-18)

Drafted by the Plan 39 R6 intake from public Hub metadata. Nothing here is built, priced or
deployed. Work through every box; the release stays `new` until packaging starts.

| | |
|---|---|
| Release | `rel_15fc97c89e0ee0b0d1a1` (openbmb/MiniCPM-o-4_5 at `fb09628e98b1f55d8d5b863e0eccfcdd11bff499`) |
| Catalog model | `openbmb/minicpm-o-4-5`, app `catalog-openbmb-minicpm-o-4-5-20261218` |
| Pipeline / library | any-to-any / transformers |
| Popularity at intake | 1217 likes, 144125 downloads in 30 days |
| Engine | vllm-omni 0.34.0, duplex |

## 1. Licence (ADR-152 §5)

- Proposed class: **`commercial`**.
  The release record holds `needs_review` until an operator decides.
- Declared: `apache-2.0` (card tag `apache-2.0`).
  Hub LICENSE file: none (not a blocker when another official source carries the text).
- Licence text: github https://github.com/OpenBMB/MiniCPM-V/blob/c338612890a93889f08be0155c62706c6e4d00ef/LICENSE (pinned `c338612890a9`), sha256 `186c8635e1f8`, reads as `apache-2.0`.

Reasons:

- declared apache-2.0 (card tag "apache-2.0"); the card text link (github.com/OpenBMB/MiniCPM-V) text at https://github.com/OpenBMB/MiniCPM-V/blob/c338612890a93889f08be0155c62706c6e4d00ef/LICENSE is apache-2.0 (sha256 186c8635e1f8)

- [ ] Read the licence text at the pinned source; it matches the declared licence.
- [ ] Conflicts resolved (or the class stays `needs_review` / is set stricter).
- [ ] Decide the proposed licence record (R4, 0115): `sema-app catalog-intake decide --proposal RECORD_ID (--confirm | --reject) --reviewer NAME --reason TEXT`
      (records: `sema-app catalog-intake proposals --release rel_15fc97c89e0ee0b0d1a1`). A different class is a
      licence record of its own (`POST /v1/operator/catalog/releases/rel_15fc97c89e0ee0b0d1a1/licence-records`);
      `commercial_conditions` needs its family approved first, and loosening a class needs the
      user-held licence approval token.

## 2. GPU fit

- Weights 20.0 GB; with 1.3× headroom about 26.0 GB → **1 × H100 80 GB** per replica.
- [ ] Confirm against the engine's documented memory need and context length; adjust `gpu.count`.
- [ ] `sessions_per_replica` is a placeholder (8): set it from the capacity-at-SLO benchmark.

## 3. Engine and adapter
- vLLM-Omni supports MiniCPM-o 4.5 duplex (121 ms median at 8 sessions on one H100, vLLM blog 2026-11-26).
- **R2's adapter has no adapter binding for this model yet** (`--engine` takes echo, fake-*, vllm-omni-qwen3-omni,
  vllm-omni-personaplex). Add one in semafore-engines `engines/realtime` (capabilities, turn or duplex mode)
  and pin the new commit in the Dockerfile.
- [ ] Pin the base image digest (`PIN_AT_BUILD` in Dockerfile and app.json) when building.
- [ ] Adapter commit `e79666fc3aff` is the one the conformance run used.

## 4. Weights import pin

- `artifact-source.json` imports from the Hub at `fb09628e98b1f55d8d5b863e0eccfcdd11bff499` (no local upload).
- app.json pins 43 files: 25 by the Hub's LFS SHA-256, 18 small files marked
  `sha256:PIN_AT_PACKAGING` (fill in their SHA-256 when packaging).
- [ ] No placeholder left; total within 128 GiB.

## 5. Conformance

- [ ] `./conformance.sh ws://HOST:8000/v1/realtime` on a replica you started (R2's suite); keep the report and its SHA-256
      for the revision record. Real models need `SPEECH_WAV`.
- [ ] Capabilities in `session.created` match what the catalog will list.

## 6. Price inputs (ADR-152 §6.2)

- GPU: 1 × H100; reviewed provider cost from `app_gpu_prices` (operator).
- Sessions per replica at the latency bar: from the capacity benchmark (not the placeholder).
- Preview margin 50% (floor 40%), utilisation 50% for scale-to-zero previews; loss cap $300/model/month.
- [ ] Price record added (`POST /v1/operator/catalog/prices`), or the model is playground-only.

## 7. Samples

- [ ] Two or three short samples recorded from the conformance replica (`PUT …/revisions/{date}/samples`).
