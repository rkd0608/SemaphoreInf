# Licence records: Plan 40 world and avatar models (2026-12-18)

Collected 2026-12-18 by the Plan 40 catalog session (an agent). **Not reviewed.** The records are
code in `pkg/modelintake/plan40_licences.go` (`Plan40LicenceRecords`), locked by
`plan40_licences_test.go`. Classes follow ADR-152 §5. Each record's class is the strictest class
among its **binding** components: what runs in the serving path as upstream ships it, plus terms
that attach to the weights (base model, training data). `RemedyClass` is the class after a named
change that nobody has built or checked yet.

## Summary

| Model | Class as shipped | Review | Why | After remedy |
|---|---|---|---|---|
| Waypoint-1.5-1B | commercial | yes | Apache tag and card line, but no licence text anywhere official; the Hub repo's .py files are GPL-3.0 | n/a |
| Matrix-Game 3.5 | **non_commercial** | yes | documented depth model DA3NESTED-GIANT-LARGE-1.1 is CC-BY-NC-4.0 | commercial (swap to an Apache DA3 checkpoint) |
| Matrix-Game 2.0 | commercial_conditions | yes | MIT, but base SkyReels-V2-I2V-1.3B is under the Skywork Community License | n/a |
| SoulX-FlashHead Lite | **non_commercial** | yes | its VAE is the LTX-Video 0.9 VAE, research-only RAIL-M | commercial (serve FlashHead Pro, Wan VAE) |
| MuseTalk 1.5 | needs_review | yes | MIT weights; HDTF training-data caveat; S3FD weights state no licence | commercial_conditions |
| Ditto (fallback) | **non_commercial** | yes | shipped path runs InsightFace detector and 106-landmark models | commercial (MediaPipe swap, Plan 40's plan) |

Plan 40 §B: "Any non_commercial finding stops that model." Three do as shipped. Plan 40's
"Ready for the paid run" line ("none is non_commercial") is not met until the remedies are built and
re-recorded.

## Waypoint-1.5-1B: commercial, review

- Weights: `Overworld/Waypoint-1.5-1B@391f92827075edcf4a8b3c8a2ddae010698f8636`, tag `apache-2.0`,
  card "License: Apache 2". No LICENSE file on the Hub; Overworld has no weights repo on GitHub, so no
  official licence text exists (ADR-152 §5 needs one: review).
- VAE: taehv1_5 (`vae/` in the same repo), from madebyollin/taehv, MIT
  (`madebyollin/taehv@9055eee0`, LICENSE sha256 `532f9e39…`).
- Code in the Hub repo (`transformer/model.py`, `vae/ae_model.py`, `modular_blocks.py`,
  `__init__.py`): "GNU General Public License … version 3 … or any later version" headers. Not
  binding if the engine uses its own port; ADR-136 amendment 5 bars GPL from shipped images.
- Reference runtime `Overworldai/world_engine@68b31639` GPL-3.0 (sha256 `8ceb4b9e…`); baseline only,
  as a separate process. NVIDIA FlashDreams (`@056824f5`) is mostly Apache-2.0 with per-file
  exceptions (its LICENSE says so).
- Training data undisclosed ("nearly 100× more data than Waypoint-1"). Card out-of-scope uses
  (impersonation, minors, IP) go into customer terms.

## Matrix-Game 3.5: non_commercial as shipped

- Weights: `RiemannDynamics/Matrix-Game-3.5-Distilled@0b38ca0b…` and `-Base@c3b0c9c5…`, tag
  `apache-2.0`, no Hub LICENSE file. Code and text: `Riemann-Dynamics/Matrix-Game-3.5@fbf7def0`,
  Apache-2.0 (LICENSE sha256 `d43b9611…`).
- Base: Wan2.2-TI2V-5B (DiT scaffold, VAE, umT5-xxl), `Wan-AI/Wan2.2-TI2V-5B@921dbaf3` apache-2.0;
  `Wan-Video/Wan2.2@1ea34ff4` LICENSE.txt Apache-2.0.
- **Depth:** the README's step 3 downloads `depth-anything/DA3NESTED-GIANT-LARGE-1.1`
  (`@b2359bdf`, `license: cc-by-nc-4.0`), "shared dependencies for both inference paths". Apache-2.0
  alternatives: `DA3METRIC-LARGE@4010e39f`, `DA3-LARGE-1.1@0e109ae3`, `DA3-BASE`, `DA3-SMALL`. The
  DA3 code is Apache-2.0. Whether Mosaic Memory keeps its quality with them is untested.
- Provenance: Riemann-Dynamics' relation to Skywork (Matrix-Game 1-3, 4) is not stated.

## Matrix-Game 2.0: commercial_conditions, review

- Weights: `Skywork/Matrix-Game-2.0@08c42d1a…`, tag `mit`, no Hub LICENSE file. Code
  `SkyworkAI/Matrix-Game@51913b2b` MIT (sha256 `ee101bfb…`).
- Base (card `base_model`): `Skywork/SkyReels-V2-I2V-1.3B-540P@e86231f3`, `license: other`,
  `license_name: skywork-license`. Its LICENSE links the **Skywork Community License**
  (`SkyworkAI/Skywork@9c0d593e`, PDF sha256 `3b81e9d5…`): commercial use allowed; revocable;
  no military or unlawful use; give users the source and a copy; "Skywork Inside" labelling for
  derivatives published open source or on leaderboards; PRC law. It reaches "Model Derivatives".
  It is not a catalog licence family yet: it needs the user's one-time family review.
- VAE and image encoder: Wan2.1 VAE and open-clip xlm-roberta-large-vit-huge-14 (Wan2.1's bundle),
  Apache-2.0 (`Wan-Video/Wan2.1@9737cba9`).
- Training data: Minecraft (MineRL), GTA, Temple Run footage: game IP risk (inference).

## SoulX-FlashHead Lite: non_commercial as shipped

- Weights `Soul-AILab/SoulX-FlashHead-1_3B@74d81686…` (`Model_Lite`), card `license: other` with a
  component list: DiT Apache-2.0, VAE_WAN Apache-2.0, VAE_LTX "RAIL-M", wav2vec2-base-960h
  Apache-2.0; "Lite variant requires complying to Open-RAIL-M terms". GitHub
  `Soul-AILab/SoulX-FlashHead@8ca0f753` LICENSE Apache-2.0.
- **VAE_LTX** `diffusion_pytorch_model.safetensors` sha256
  `265ca87cb5dff5e37f924286e957324e282fe7710a952a7dafc0df43883e2010`, byte-identical to
  `Lightricks/LTX-Video` `vae/diffusion_pytorch_model.safetensors` (present since 2024-12-19,
  `@00a16e12`): the LTX-Video 0.9 VAE. Lightricks' card maps 2B v0.9 to
  `ltx-video-2b-v0.9.license.txt` (`@8984fa25`, sha256 `dec00419…`), a **RAIL-M dated 2024-11-22**
  whose copyright and patent grants are "only for the Permitted Purpose", defined as "academic or
  research purposes only, and explicitly excludes commercialization". The identical text was
  uploaded as `License.txt` on release day (`@3f60e879`). v0.9.1 carries the same restriction;
  commercial Open RAIL-M begins at v0.9.5 (2025-03-05).
- Disagreement: the LTX card linked the Apache code licence at release and switched to the model
  licence on 2025-02-04; FlashHead's card calls it Open-RAIL-M. The strictest reading binds.
- Face crop: MediaPipe (Apache-2.0). No InsightFace.
- Remedy: FlashHead **Pro** (VAE_WAN, Apache throughout per the card), or a Lightricks licence.

## MuseTalk 1.5: needs_review

- Weights `TMElyralab/MuseTalk@b32b9e5e…` (`musetalkV15/unet.pth`), Hub `LICENSE.txt` MIT
  (sha256 `b3cbfe52…`, byte-identical to GitHub `TMElyralab/MuseTalk@69963839`), `NOTICE`
  (sha256 `68a140e5…`). Card: "The MuseTalk 1.5 model is released under the MIT License".
- VAE sd-vae-ft-mse (MIT tag, `@31f26fde`); whisper-tiny encoder (openai/whisper MIT; HF
  `openai/whisper-tiny` tags apache-2.0, both permissive); face-parse-bisenet MIT
  (`zllrunning/face-parsing.PyTorch@d2e684cf`); DWPose Apache-2.0 (`yzd-v/DWPose@1a714410`).
- **S3FD** (via face-alignment, BSD-3-Clause code): NOTICE lists `yxlijun/S3FD.pytorch` with no
  licence; that repo and `sfzhang15/SFD` carry none. It runs at avatar preparation, which is per
  session for a customer's reference image (ADR-155 §5). Swap for MediaPipe BlazeFace.
- **Training data:** "Model weight available trained on the HDTF and private dataset. Please,
  communicate with the HDTF owner about commercialization issues." HDTF
  (`MRzzm/HDTF@bbde889b`): annotations CC-BY-4.0, code GPL-3.0, videos are third parties' YouTube
  uploads. Plan 40 keeps Ditto as the fallback if this check fails.

## Ditto: non_commercial as shipped

- Weights `digital-avatar/ditto-talkinghead@e4a2f603…`: no card tag, Hub LICENSE Apache-2.0
  (sha256 `43070e2d…`, identical to GitHub `antgroup/ditto-talkinghead@c3e47eee`).
- `core/atomic_components/source2info.py` builds `InsightFaceDet` and `Landmark106` (InsightFace
  `det_10g` / `2d106det`, shipped in the Hub repo) for avatar registration. InsightFace README
  (`@c183a873`): models "available for non-commercial research purposes only". LivePortrait's
  LICENSE (`@9b294b3d`, MIT) tells commercial users to "remove and replace InsightFace's detection
  models".
- MediaPipe BlazeFace / face mesh / face_landmarker (Apache-2.0) are already in the code path
  (`Landmark478`). The HuBERT streaming encoder's upstream checkpoint is not named.
- Remedy: replace both InsightFace models with MediaPipe (Plan 40's "Ditto with a MediaPipe
  detector"); untested whether `Landmark106` can be dropped without quality loss.

## Method

Hugging Face API (`/api/models/<id>`) for revision SHAs, tags and file lists; files read with
`/resolve/<sha>/<path>` and hashed. GitHub API for default-branch commit SHAs and LICENSE blobs,
read at that commit. LTX-Video history from `/api/models/Lightricks/LTX-Video/commits/main`.
Sources older than their pinned commit were not checked for later changes.
