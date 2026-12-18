# Review: nvidia/personaplex-7b-v1 @ `fdaf4090a61c` (draft 2026-12-18)

Drafted by the Plan 39 R6 intake from public Hub metadata. Nothing here is built, priced or
deployed. Work through every box; the release stays `new` until packaging starts.

| | |
|---|---|
| Release | `rel_4ad9411d62ffa0a09eef` (nvidia/personaplex-7b-v1 at `fdaf4090a61cb315c138a1faee287ffd6c716309`) |
| Catalog model | `nvidia/personaplex-7b-v1`, app `catalog-nvidia-personaplex-7b-v1-20261218` |
| Pipeline / library | audio-to-audio / moshi |
| Popularity at intake | 3079 likes, 313323 downloads in 30 days |
| Engine | vllm-omni 0.34.0, duplex |

## 1. Licence (ADR-152 §5)

- Proposed class: **`commercial_conditions`**, family `nvidia-open-model-license` (families nvidia-open-model-license, cc-by-4.0).
  The release record holds `needs_review` until an operator decides.
- Declared: `nvidia-open-model-license` (card tag `other`, license_name `nvidia-open-model-license`).
  Hub LICENSE file: none (not a blocker when another official source carries the text).
- Licence text: lab_page https://www.nvidia.com/en-us/agreements/enterprise-software/nvidia-open-model-license/, sha256 `a5b5428feccb`.
- Base model `kyutai/moshiko-pytorch-bf16`: declares `cc-by-4.0` at `2bfc9ae6e890`.

Reasons:

- declared nvidia-open-model-license matches family nvidia-open-model-license (pending its one-time family review); text from card license_link at https://www.nvidia.com/en-us/agreements/enterprise-software/nvidia-open-model-license/ (sha256 a5b5428feccb)
- base model kyutai/moshiko-pytorch-bf16@2bfc9ae6e890 declares cc-by-4.0: family cc-by-4.0's conditions also apply
- the Hub repo is gated (auto); its terms are the licence above

Evidence gaps:

- model card not read: gated: the Hub does not serve the card without accepting the repo's terms

- [ ] Read the licence text at the pinned source; it matches the declared licence.
- [ ] Conflicts resolved (or the class stays `needs_review` / is set stricter).
- [ ] The family template is approved (one-time review); its attribution, use restrictions and caps apply.
- [ ] Decide the proposed licence record (R4, 0115): `sema-app catalog-intake decide --proposal RECORD_ID (--confirm | --reject) --reviewer NAME --reason TEXT`
      (records: `sema-app catalog-intake proposals --release rel_4ad9411d62ffa0a09eef`). A different class is a
      licence record of its own (`POST /v1/operator/catalog/releases/rel_4ad9411d62ffa0a09eef/licence-records`);
      `commercial_conditions` needs its family approved first, and loosening a class needs the
      user-held licence approval token.

## 2. GPU fit

- Weights 17.1 GB; with 1.3× headroom about 22.3 GB → **1 × H100 80 GB** per replica.
- [ ] Confirm against the engine's documented memory need and context length; adjust `gpu.count`.
- [ ] `sessions_per_replica` is a placeholder (8): set it from the capacity-at-SLO benchmark.

## 3. Engine and adapter
- vLLM-Omni 0.34 docs disagree on PersonaPlex duplex: check session.created.capabilities from the real server before listing it (R2 hand-over).
- [ ] Pin the base image digest (`PIN_AT_BUILD` in Dockerfile and app.json) when building.
- [ ] Adapter commit `e79666fc3aff` is the one the conformance run used.

## 4. Weights import pin

- `artifact-source.json` imports from the Hub at `fdaf4090a61cb315c138a1faee287ffd6c716309` (no local upload).
- app.json pins 11 files: 0 by the Hub's LFS SHA-256, 11 small files marked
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
