# Review: higurashi-ai/Haru-4B @ `8d6e83bcd370` (draft 2026-12-18)

Drafted by the Plan 39 R6 intake from public Hub metadata. Nothing here is built, priced or
deployed. Work through every box; the release stays `new` until packaging starts.

| | |
|---|---|
| Release | `rel_1f996de3692f485b0368` (higurashi-ai/Haru-4B at `8d6e83bcd3701a76fc27a764965665da1df7da78`) |
| Catalog model | `higurashi-ai/haru-4b`, app `catalog-higurashi-ai-haru-4b-20261218` |
| Pipeline / library | audio-to-audio / (none) |
| Popularity at intake | 1476 likes, 19234 downloads in 30 days |
| Engine | vllm-omni 0.34.0, duplex |

## 1. Licence (ADR-152 §5)

- Proposed class: **`needs_review`**.
  The release record holds `needs_review` until an operator decides.
- Declared: `apache-2.0` (card tag `apache-2.0`).
  Hub LICENSE file: none (not a blocker when another official source carries the text).
- Licence text: github https://github.com/higurashi-ai/Haru/blob/91b2450779f1afdf1a877d7e3ff08c519ab50995/LICENSE (pinned `91b2450779f1`), sha256 `c71d239df917`, reads as `apache-2.0`.

Reasons:

- declared apache-2.0 (card tag "apache-2.0"); the card text link (github.com/higurashi-ai/Haru) text at https://github.com/higurashi-ai/Haru/blob/91b2450779f1afdf1a877d7e3ff08c519ab50995/LICENSE is apache-2.0 (sha256 c71d239df917)

Conflicts (any conflict means review, ADR-152 §5):

- model card says "released for research": "y people do on a phone call. It is a pretrained base model, released for research. - **Native full-duplex at 7.5 Hz.** E"
- model card says "released for research": "5 Hz | ## Limitations Haru-4B is a pretrained base model, released for research. It holds a natural conversation, but i"

- [ ] Read the licence text at the pinned source; it matches the declared licence.
- [ ] Conflicts resolved (or the class stays `needs_review` / is set stricter).
- [ ] Decide the proposed licence record (R4, 0115): `sema-app catalog-intake decide --proposal RECORD_ID (--confirm | --reject) --reviewer NAME --reason TEXT`
      (records: `sema-app catalog-intake proposals --release rel_1f996de3692f485b0368`). A different class is a
      licence record of its own (`POST /v1/operator/catalog/releases/rel_1f996de3692f485b0368/licence-records`);
      `commercial_conditions` needs its family approved first, and loosening a class needs the
      user-held licence approval token.

## 2. GPU fit

- Weights 10.5 GB; with 1.3× headroom about 13.7 GB → **1 × H100 80 GB** per replica.
- [ ] Confirm against the engine's documented memory need and context length; adjust `gpu.count`.
- [ ] `sessions_per_replica` is a placeholder (8): set it from the capacity-at-SLO benchmark.

## 3. Engine and adapter
- About 12 GB of GPU memory per the card; served through the lab's vLLM-Omni plugin.
- **R2's adapter has no adapter binding for this model yet** (`--engine` takes echo, fake-*, vllm-omni-qwen3-omni,
  vllm-omni-personaplex). Add one in semafore-engines `engines/realtime` (capabilities, turn or duplex mode)
  and pin the new commit in the Dockerfile.
- [ ] Pin the base image digest (`PIN_AT_BUILD` in Dockerfile and app.json) when building.
- [ ] Adapter commit `e79666fc3aff` is the one the conformance run used.

## 4. Weights import pin

- `artifact-source.json` imports from the Hub at `8d6e83bcd3701a76fc27a764965665da1df7da78` (no local upload).
- app.json pins 4 files: 2 by the Hub's LFS SHA-256, 2 small files marked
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
