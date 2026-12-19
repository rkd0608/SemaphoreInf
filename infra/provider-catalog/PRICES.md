# Provider prices: review ledger

The catalog JSON decodes strictly (`cmd/sema-app/provider_catalog.go`), so it cannot carry review
state. This ledger records, per profile price, where it came from and whether the user has
reviewed it. ADR-152 §6 and Plan 39 B8 §9.3 price only from a **reviewed** provider price; a row
marked unreviewed must not feed a published price until the user signs it off here.

| Profile (file) | GPU | Price used | Source, as read | Status |
|---|---|---|---|---|
| `aws-l4` (`aws-gpu-l4.json`) | L4 | $0.8058/h instance (`g6.xlarge`) | AWS on-demand, 2026-11-20 (Plan 22) | in use before this ledger |
| `aws-a10g` (`aws-gpu-a10g.json`) | A10G | $1.006/h instance (`g5.xlarge`) | AWS on-demand, 2026-11-20 (Plan 22) | in use before this ledger |
| `nebius-h100` (`nebius-gpu-h100.example.json`) | H100 SXM 80 GB, `gpu-h100-sxm/1gpu-16vcpu-200gb` | $4.50/h (`instance_micros_per_hour: 4500000`; the preset's vCPU and RAM are included) | [nebius.com/prices](https://nebius.com/prices), "NVIDIA HGX H100 … On-demand, GPU-hour $4.50", read 2026-12-18 (Plan 40 catalog session); matches `research_notes/Realtime video and world models/market_and_pricing.md` | **unreviewed: needs the user's review** |

The Nebius profile is an example like `neocloud-gpu.example.json`: project, subnet and security
group are placeholders, and the agent digest is zeros. Its image and GPU profile are the serving
`h100-r575` variant in `infra/worker-image-nebius/images.json` (CUDA driver max 12.9). It loads
through the controller's catalog parser (checked 2026-12-18).

## Market references (no profile possible)

These are not catalog entries: there is no provider adapter for them, and the catalog refuses an
unknown provider. They are recorded so a review can compare.

| Provider | GPU | Price | Source, as read | Status |
|---|---|---|---|---|
| RunPod Secure Cloud | H100 SXM 80 GB | $4.39/h (Community $2.69/h, Serverless $5.89/h) | RunPod catalog API (`NVIDIA H100 80GB HBM3`), read 2026-12-18; matches `market_and_pricing.md` (pricing page "Updated December 15, 2026") | reference only, unreviewed |

## Reviewing a row

The user reviews a price by editing its Status to `reviewed by <name>, <date>` in the same change
that sets the profile's real identifiers, or by stating it in chat for an agent to record. No agent
may mark a row reviewed on its own.
