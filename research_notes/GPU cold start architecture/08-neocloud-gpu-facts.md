# 08: Per-provider GPU facts for cold start and warm-pool design (neoclouds)

Researched 2026-12-18 from the web. Read-only; no accounts, resources or API calls against any provider.

How to read this:
- Every fact has a source URL. "Fetched" means I read the page on 2026-12-18. Page dates are given where the page shows one; most official docs and pricing pages show none.
- **[snippet]** means the fact came from a search-engine summary of that URL, not from my own read of the page. Treat it as unverified.
- **[unverified]** means a third-party, marketing, or inferred claim.
- **[first-party]** means a measurement in this repository, not web research.
- Prices are list prices on 2026-12-18, before tax, and change often. Per-GPU prices for multi-GPU instances are derived (instance price / GPU count) unless the page lists them per GPU.
- AWS is out of scope for this note.

---

## 1. Summary matrix

Smallest H100 unit, local NVMe, stop/start, billing, images, egress and H100 price. "1x" means a one-GPU instance can be rented.

| Provider | Smallest H100 unit (variant) | Smallest H200 / B200 unit | Local NVMe on GPU instance | Stop: compute billing / GPU kept? | Billing granularity | Custom image / driver control | Object storage egress | H100 on-demand list price |
|---|---|---|---|---|---|---|---|---|
| **Nebius** | 1x SXM (`gpu-h100-sxm`, eu-north1 only) | H200 1x SXM (4 regions); B200 1x SXM | **None on H100/H200.** Local SSD only on B300 8x (6 × 3.84 TB), wiped on stop | Stops; GPU returns to shared pool; disks billed | Per second | Yes: from disk, snapshot or imported qcow2/vmdk/vhd/raw; Packer. Stock images: driver 570 / 580 / latest | Network egress free. Object Standard $0.015/GiB; Enhanced and Intelligent free | **$4.50/GPU-h** |
| **Crusoe** | **8x only** (SXM5, `h100-80gb-sxm-ib.8x`) | H200 8x; B200 8x; GB200 4x | 8 × 960 GB (H100); 8 × 1.92 TB (H200/B200). Erased on stop/start | On-demand: compute not billed; 128 GB OS disk billed. Reservations billed regardless | Per hour "or per second" | Custom image from a stopped VM's boot disk only; no import documented. Stock images: driver 580.105–580.178, CUDA 13.0.2 | Free ingress and egress | $4.50/GPU-h ($36/h minimum) |
| **CoreWeave** | **8x node** (HGX, via CKS) | H200 8x; B200 8x; GB200 4x | 61.44 TB per H100/H200/B200 node | No stop; scale node pool down. Node reboot ~10+ min, reconfigure ~1 h | Invoiced in hours; attribution every 30 s | CoreWeave manages node image and GPU Operator; no BYO node image found | Free egress | $64.56/node = $8.07/GPU-h |
| **Lambda** | 1x SXM ($4.89) or 1x PCIe ($3.79) | B200 1x; GH200 1x; no H200 listed | 2.75 TiB (1x H100 SXM); 22 TiB (8x) | **No stop/suspend**: launch, restart, terminate only [snippet] | 1-minute increments [snippet] | Lambda Stack images; no BYO image found | No ingress/egress charges [snippet] | $4.89 (1x SXM), $4.59 (8x) |
| **Scaleway** | 1x **PCIe** (H100-1-80G); SXM from 2x | B300 8x only | Scratch NVMe: 3 TB (H100-1), 3.2 TB (SXM-2), 12.8 TB (SXM-8). Erased by full stop/start | Compute billing stops; storage + IP billed; hypervisor released | **Hourly** | Yes: snapshot → image; qcow2 import from object storage [snippet]. GPU OS 13 (Ubuntu 24.04) | 75 GB/month free, then €0.01/GB [snippet] | €2.87/h (1x PCIe); €3.17/GPU-h (SXM-8) |
| **DigitalOcean** | 1x HGX (SXM) | H200 1x; B300 8x (spot preview) | Scratch 5 TiB (1x) / 40 TiB (8x), "non-persistent" | **Powered-off GPU Droplets stay fully billed** | Per second, 60 s / $0.01 minimum | Yes: custom image import (raw, qcow2, vhdx, vdi, vmdk, ≤100 GB) and snapshots [snippet] | Spaces: 1 TiB/month included, then $0.01/GiB | $4.41 (1x), $35.28 (8x) |
| **Vultr** | **8x only** (HGX) | B200 8x; B300 8x (no price) | 13 TB (8x H100) | **Stopped GPU instances billed at full rate** | Hourly; 730 h monthly cap | Custom ISO and snapshots; GPU-enabled images with drivers [snippet] | $0.01/GB after pooled free allowance [snippet] | $4.45/GPU-h ($35.60/h minimum) |
| **Hyperstack** | 1x **PCIe** ($2.70); NVLink and SXM 8x | H200 8x; B200 (unit not stated) | 750 GB ephemeral (1x H100 PCIe) [snippet] | SHUTOFF fully billed; **HIBERNATED releases GPU**, root disk billed, ephemeral lost | Per minute | Custom images from snapshots; images with R535/R550/R570/R595 drivers [snippet] | Free ingress and egress | $2.70 (PCIe 1x); $3.84 (SXM) |
| **RunPod Pods** | 1x SXM / PCIe / NVL | H200 1x; B200 1x | Container disk + volume disk (host-local); no size table read | Stop releases GPU; volume disk billed at $0.20/GB-mo; restart may get zero GPUs | Per second | **Containers only**; host driver fixed; filter hosts by `allowedCudaVersions` [snippet] | Not stated on pages read | $4.39 SXM, $2.89 PCIe, $3.19 NVL |
| **Voltage Park** | 1x (Ethernet VM, HGX H100 SXM5) | B200/GB200/B300 long-term contract only | 19.2 TB per 8x node (5 × 3.2 TB data + 3.2 TB boot) | Not documented | Not stated ("1 hour" example) | Not documented | "No hidden ingress, egress" costs | $1.99 (Ethernet), $2.49 (IB, 8+ GPUs), from page structured data |

### Provisioning-time evidence (create to usable)

| Provider | Number | Source quality |
|---|---|---|
| Nebius 1x H100 SXM | 102 s (prod, 2026-12-17) and 147.059 s (stage, 2026-12-18) from intent to agent enrollment, our own worker image | **[first-party]** `docs/verification/coldstart-baseline-20261218.md` |
| Voltage Park | "Self-serve. Up within 15 mins" (bare metal); VMs "Pre-booted and ready for near-instant deployment" | vendor claim |
| DigitalOcean | "Get a GPU Droplet running in under a minute"; also "Powering GPU Droplets on and off ... may be slow, especially for 8 GPU Droplets" | vendor claim [snippet]; limits doc (fetched) |
| CoreWeave | Reboot ~10+ min; reconfigure reboot ~1 h+; replacement without prefill leaves a 20–40 min capacity gap | official docs (fetched) |
| RunPod | Image pull "seconds if cached on the host, 30 to 90 seconds if not"; serverless worker marked unhealthy after 7 min cold start | RunPod blog and docs [snippet] |
| Lambda | Only a 2023 forum report of a slow `gpu_1x_h100_pcie` boot ending in "alert" | anecdotal [snippet] |
| Crusoe, Scaleway, Vultr, Hyperstack | No published number found | gap |

### Fast-start / serverless features offered by the provider itself

| Provider | Feature | What it does for cold start |
|---|---|---|
| RunPod | Serverless FlashBoot; cached models; network volumes with S3 API | Resume a paused worker; place workers where the model is cached. Image pull and model-cache load before worker start are not billed |
| CoreWeave | Tensorizer; AI Object Storage with LOTA node-local cache | Streamed weight loading; LOTA claims up to 7 GB/s per GPU (reads only) [snippet] |
| Nebius | Serverless AI (Devlabs, jobs, endpoints) on managed VMs; Token Factory dedicated endpoints | Per-second billing; no cold-start or scale-to-zero feature documented |
| Crusoe | Self-serve deployment endpoints (H100 $6.30, H200 $7.50, B200 $10.20 per GPU-h) | No fast-start mechanism documented |
| DigitalOcean | Inference-optimized NVIDIA image with Docker and vLLM | Preinstalled stack only |
| Vultr | Serverless Inference ($0.01–$3.10 per M tokens) | Token API, not BYO containers |
| Lambda, Scaleway, Hyperstack, Voltage Park | None found or not researched | — |

---

## 2. Facts that matter most for cold start design

1. **The rentable unit differs by provider.** One-GPU H100 VMs exist at Nebius, Lambda, Scaleway (PCIe), DigitalOcean, Hyperstack (PCIe), RunPod and Voltage Park. Crusoe, CoreWeave and Vultr sell H100 only as 8-GPU units; Hyperstack's SXM and NVLink H100s are 8-GPU too. On those, the smallest warm host costs $35–65 per hour, and a host must pack several 1-GPU replicas to make economic sense. This fits the GPU-set scheduling model (declared GPU count 1–8 per replica).
2. **"H100" covers different chips.** SXM5 has 132 SMs and 3.35 TB/s HBM3; PCIe has 114 SMs [snippet]; NVL has 94 GB at 3.9 TB/s (NVIDIA page, fetched). Scaleway's and Hyperstack's 1-GPU H100s are PCIe, and Lambda and RunPod sell both. Compiled artifacts and benchmark results (TensorRT engines, torch.compile/inductor caches, tuned kernel configs) should be keyed to SKU and SM count, not to "H100".
3. **Stopping releases the GPU and stops compute billing only at some providers.** Nebius, Crusoe (on-demand), Scaleway, RunPod Pods and Hyperstack (HIBERNATE only) do this, and keep the boot or volume disk billed. DigitalOcean, Vultr and Hyperstack SHUTOFF keep billing in full while stopped. Lambda has no stop at all. CoreWeave has no stop; you scale the node pool. Where it is documented, no provider guarantees on-demand capacity on restart: Nebius returns GPUs to a shared pool, RunPod can restart with zero GPUs, and Hyperstack restore depends on stock.
4. **Local NVMe does not survive a stop.** Nebius local SSD, Crusoe ephemeral, Scaleway scratch, Hyperstack ephemeral and RunPod container disk are all wiped. A stopped-host cache tier therefore has to live on the boot or network disk. A running warm host can use local NVMe.
5. **On Nebius H100/H200, disk size sets disk speed.** There is no local NVMe on those platforms. `network_ssd_non_replicated` and `io_m3` give 110 MiB/s read and 82 MiB/s write per 93 GiB unit, up to 2 GiB/s per disk. Derived: reaching the read cap needs ≥19 units (1,767 GiB) and the write cap ≥25 units (2,325 GiB). Our measured stage host uses 465 GiB non-replicated (5 units), which works out to about 550 MiB/s read and 410 MiB/s write. That is consistent with the image-pull phase dominating the measured 557 s cold start. A 2,325 GiB non-replicated disk costs about $123/month (about $0.17/h, derived from $0.053/GiB-month), which is small next to $4.50/h for the GPU.
6. **Egress costs decide where a shared weight origin can live.** Egress is free at Crusoe, CoreWeave, Lambda, Hyperstack, Voltage Park, Nebius networking and Nebius Enhanced/Intelligent object storage. Nebius Standard object storage charges $0.015/GiB. DigitalOcean, Vultr and Scaleway charge about $0.01/GB beyond their allowances. Derived: one pull of our 17.5 GB artifact from a paid origin costs about $0.18–0.26, so a per-provider regional mirror pays for itself quickly.
7. **Hourly billing penalizes short burst hosts.** Scaleway and Vultr bill by the hour. Lambda and Hyperstack bill per minute. Nebius, DigitalOcean (60 s minimum), RunPod and Crusoe bill per second.
8. **Driver control.** We can ship our own boot image on Nebius (import or Packer), DigitalOcean (import), Scaleway (qcow2 import), Crusoe (snapshot a configured VM, region-scoped), Hyperstack (snapshot), and Vultr (ISO or snapshot). We cannot on CoreWeave (managed GPU Operator), RunPod (containers on a fixed host driver), and probably Lambda (no BYO image found). Stock driver baselines vary: Nebius 570/580, Crusoe 580.x, DigitalOcean 575.51.03 [snippet], Hyperstack R535–R595 [snippet]. A worker image therefore has to tolerate driver floors from 535 up to 580+, or the agent has to check the host driver before placing work.

---

## 3. Per-provider detail

### 3.1 Nebius AI Cloud

1. **Smallest units.** H100 NVLink `gpu-h100-sxm`, preset `1gpu-16vcpu-200gb`, in eu-north1. H200 `gpu-h200-sxm` 1gpu-16vcpu-200gb in eu-north1, eu-north2, eu-west1 and us-central1. B200 `gpu-b200-sxm` 1gpu-20vcpu-224gb in us-central1 (`-a` variant in me-west1). B300 1gpu-24vcpu-346gb. L40S PCIe 1gpu-8vcpu-32gb. All B/H platforms are SXM. Source: https://docs.nebius.com/compute/virtual-machines/types (fetched; no page date).
2. **Disks.** Source: https://docs.nebius.com/compute/storage/types (fetched).
   - `network_ssd`: 32 GiB unit; 15 MiB/s read and 15 MiB/s write, 1,000/1,000 IOPS per unit; per-disk cap 1 GiB/s read, 450 MiB/s write, 20k IOPS; erasure-coded.
   - `network_ssd_non_replicated`: 93 GiB unit; 110 MiB/s read, 82 MiB/s write, 28,000/5,600 IOPS per unit; per-disk cap 2 GiB/s read and write, 75k IOPS; no redundancy.
   - `network_ssd_io_m3`: the same performance as non_replicated, mirrored three ways.
   - Local SSD: 3.5 TiB per disk, peak 6.8 GB/s read and 2.6 GB/s write; ephemeral, erased on stop or delete. Only on `gpu-b300-sxm` `8gpu-192vcpu-2768gb` (6 × 3.84 TB) in uk-south1, eu-west2 and us-north1; data is lost on host or disk failure. Source: https://docs.nebius.com/compute/storage/local-disks (fetched).
   - Shared filesystem: each 4 TiB adds 3.70 GiB/s read and 1.89 GiB/s write; tested up to 15 GiB/s read and 10 GiB/s write per client.
   - No per-VM disk cap is stated.
3. **Provisioning time.** No published figure. **[first-party]** 102 s and 147 s intent-to-enrollment for 1x H100 with a 465 GiB non-replicated boot disk.
4. **Images and drivers.** Stock Ubuntu 24.04 images: `ubuntu24.04-cuda12` (CUDA 12.8, driver 570.x), `ubuntu24.04-cuda13.0` (CUDA 13.0, driver 580.x), and `ubuntu24.04-cuda13-latest` (latest; changes over time). `ubuntu22.04-cuda12` is deprecated. Source: https://docs.nebius.com/compute/storage/boot-disk-images (fetched). Custom images can be made from a boot disk, a snapshot, or an uploaded file (BIOS mode, AMD64/ARM64; .vmdk, .vhd, .raw or .qcow2), and with a Packer plugin. Image families resolve to the latest image. Source: https://docs.nebius.com/compute/storage/custom-disk-images and /import-image [snippet].
5. **Stop/start.** "Computing resources of stopped VMs are not charged"; volumes, including local SSD, are billed whether or not they are attached. Source: https://docs.nebius.com/compute/resources/pricing (fetched). Without a reservation, GPU capacity comes from a shared pool and returns to it when the VM stops, so restart is not guaranteed [snippet: https://docs.nebius.com/compute/virtual-machines/reservations]. Stopping from inside the guest does not stop charges: https://docs.nebius.com/compute/virtual-machines/stop-start (fetched).
6. **Capacity.** Shared on-demand pool. Reservations are capacity block groups requested through a Nebius manager, with policy auto/forbid/strict, and are not available to preemptible VMs. Quotas cap GPUs on regular VMs, and reserved GPUs do not count against them. A capacity advisor shows on-demand, preemptible and reserved availability by region and preset [snippet]. Preemptible (spot) prices change "as often as every 15 minutes" and are uncapped; you can set a max price. Commitments are through sales only.
7. **Billing.** "Billing unit: 1 second", priced per hour. Since 2025-10-01, B200/H200/H100/L40S VMs are billed as one unified item. Sources: pricing page (fetched); https://docs.nebius.com/signup-billing/billing-changes-oct-2025 [snippet].
8. **Object storage.** S3-compatible. Standard and Intelligent are capped at 20 GBps per tenant per region. Enhanced Throughput is unthrottled, with up to 10x throughput per GiB stored versus Standard and about 2x better latency on large objects (same region), and free egress. Source: https://docs.nebius.com/object-storage/storage-classes (fetched). Prices: Standard $0.0147/GiB-month with $0.015/GiB egress; Intelligent free egress; Enhanced $0.11/GiB-month with free egress; network egress and ingress free. Source: https://nebius.com/prices (fetched). The quotas page lists a 1 TiB per-region total for Enhanced objects; the snippet was truncated, so default vs hard limit is unknown [snippet].
9. **Serverless and prices.** Serverless AI runs Devlabs, jobs and endpoints on managed VMs with per-second billing. A stopped endpoint is billed for neither compute nor storage. No cold-start features are documented. Source: https://docs.nebius.com/serverless/overview (fetched). Available in all regions except eu-north2 [snippet]. On-demand per GPU-hour: H100 $4.50, H200 $5.40, B200 $8.50, B300 $9.50, RTX PRO 6000 $1.80, L40S $1.35 plus CPU and RAM. Preemptible from $0.79 (H100/H200) and $0.99 (B200/B300).

### 3.2 Crusoe Cloud

1. **Smallest units.** H100 `h100-80gb-sxm-ib.8x` (176 vCPU, 960 GB RAM, 8 × 960 GB ephemeral NVMe) is 8x only. H200 8x (2,000 GB RAM, 8 × 1.92 TB). B200 8x (3,000 GB, 8 × 1.92 TB). GB200 NVL 4x. L40S 1/2/4/8/10x with no local NVMe. A100 PCIe 1/2/4/8x (1–8 × 960 GB); A100 SXM 8x. Source: https://docs.crusoe.ai/compute/virtual-machines/overview (fetched).
2. **Disks.** Ephemeral disks are erased on host reboot, on VM stop/start, and on failure, but not on a guest reboot. Persistent disks: 1 GiB–10 TiB, up to 16 per VM including the 128 GB OS disk, $0.08/GiB-month. Shared disks: 1–1,000 TiB, up to 8 per VM, $0.07/GiB-month. The docs give no IOPS or MB/s figures. Source: https://docs.crusoe.ai/storage/disks/overview (fetched). The support FAQ gives shared-disk performance per TiB as 200 MB/s read, 40 MB/s write and 1.2k 4k IOPS [snippet: https://support.crusoecloud.com/hc/en-us/articles/29766365219355]. Persistent disks run on Lightbits NVMe/TCP; the only latency figure (<500 µs) is Lightbits' own, not Crusoe's. Source: https://www.crusoe.ai/resources/blog/how-we-built-it-block-storage-for-ai-ml-workloads-powered-by-lightbits (dated 2023-08-01).
3. **Provisioning time.** None published.
4. **Images.** Curated Ubuntu 24.04 images per SKU, for example `ubuntu24.04-nvidia-b.h100.1.0` (driver 580.167, CUDA 13.0.2), H200/A100/L40S on 580.105, and GB200/GB300 on 580.178. Ubuntu 22.04 images are approaching EOL. Custom images can only be made from a stopped VM's boot disk, are scoped to one project and region, and take "a few minutes". No import is documented. Sources: https://docs.crusoe.ai/compute/images/overview and /managing-images (fetched).
5. **Stop/start.** "Stopped VMs aren't billed for hourly compute charges"; the OS disk stays billed. Reserved VMs are billed for the whole commitment whatever their state. Ephemeral NVMe is erased on stop/start. Capacity on restart is not documented.
6. **Capacity.** On-demand. Reservations through sales. Spot is "contact sales or support", is preemptible, and has no published notice period. Source: https://docs.crusoe.ai/usage-billing/spot (fetched).
7. **Billing.** On-demand billed "per-hour (or per-second)", no minimum. Source: https://crusoe.ai/cloud/pricing (fetched).
8. **Object storage.** S3-compatible, Limited Availability (contact Crusoe), with no tiering and no published throughput [snippet: https://docs.crusoecloud.com/storage/object-storage/overview]. $0.06/GiB-month. "Crusoe Cloud does not charge for network ingress or egress."
9. **Serverless and prices.** No serverless VM product; self-serve deployment endpoints are priced separately. On-demand per GPU-hour: H100 $4.50, H200 $5.40, B200 $8.50, L40S $1.50, A100 SXM $2.30, MI300X $3.45. GB200 through sales. Third-party posts disagree on earlier H100 prices ($3.90) [unverified].

### 3.3 CoreWeave

1. **Smallest units.** HGX H100, H200, B200 and B300 nodes are 8 GPUs. GB200 and GB300 are 4 GPUs (2 superchips). GH200 is 1. "Inference single GPU" prices (H100 $8.07) are only for CoreWeave inference-platform customers. Source: https://www.coreweave.com/pricing (fetched).
2. **Local storage.** 61.44 TB per H100/H200/B200 node; 7.68 TB per L40S/A100 node. Distributed File Storage $0.07/GB-month. Persistence of local NVMe on scale-down is not documented (nodes are drained and removed).
3. **Provisioning time.** Node "reboot only" ~10 min or more; "reconfigure reboot" (OS image or driver update) ~1 h or more; replacement without prefill can leave a 20–40 min capacity gap. Source: https://docs.coreweave.com/products/cks/nodes/nodes-and-node-pools (fetched). Autoscaling uses the Cluster Autoscaler on node pools, is unsupported on GB200/GB300, and disables prefill when on [snippet: /cks/nodes/autoscaling].
4. **Images and drivers.** "CoreWeave manages the NVIDIA GPU Operator on your behalf"; OS image and driver updates arrive by reconfigure reboot. No BYO node image found. CKS nodes are generally described as bare metal [unverified; not stated on the page read].
5. **Stop/start.** Not offered; scale the node pool down and nodes are cordoned, drained and removed.
6. **Capacity.** Reserved (flat rate every hour, guaranteed), Flex reservations (holding rate plus usage rate, guaranteed peak), On-Demand (no guarantee; "may not be available" at peak), and Spot (reclaimable). Reserved capacity is up to 60% below on-demand. Source: https://docs.coreweave.com/platform/capacity-plans (fetched).
7. **Billing.** Invoices itemized by SKU in hours, with usage attributed every 30 s.
8. **Object storage.** AI Object Storage: Hot $0.06, Warm $0.03, Cold $0.015 per GB-month. Egress, IOPS and internet transfer are free. LOTA is a node-local caching proxy that accelerates GETs only. CoreWeave reports 7.02 GB/s per GPU over InfiniBand on 16 Blackwell Ultra nodes, 2.81 GB/s over Ethernet, and about 1.2 GiB/s per node while the cache fills [snippet: https://coreweave.com/blog/caios-achieves-7-gb-s-per-gpu-on-nvidia-blackwell-ultra].
9. **Fast start and prices.** Tensorizer streams serialized weights into GPU memory; vLLM supports it; CoreWeave claims best-case ~5 s for multi-billion-parameter models [snippet: https://docs.coreweave.com/machine-learning-and-ai/inference/tensorizer]. H100 node $64.56/h on-demand ($8.07/GPU-h) and $22.24/h spot. H200 $65.12; B200 $115.04.

### 3.4 Lambda (On-Demand Cloud, 1-Click Clusters)

1. **Smallest units.** 1x H100 SXM (26 vCPU, 225 GiB, 2.75 TiB SSD) at $4.89. 1x H100 PCIe (1 TiB) at $3.79. 2x and 4x H100 SXM at $4.79 and $4.69. 8x HGX H100 (22 TiB) at $4.59 per GPU-hour. 1x B200 at $7.99. 1x GH200 at $2.59. No H200 listed. 1-Click Clusters run 16–256+ GPUs, from 2 weeks to 1 year (H100 $6.16→$5.54, B200 $9.86→$8.87). Source: https://lambda.com/pricing (fetched).
2. **Storage.** The local SSD sizes above; whether the root volume is ephemeral is not stated. Persistent filesystems mount at `/lambda/nfs/<name>`, are billed per GB-month in hourly increments (example rate $0.20/GiB-month, actual price shown at creation), cannot move between regions, and have an S3 adapter in some regions [snippet: https://docs.lambdalabs.com/public-cloud/filesystems].
3. **Provisioning time.** Nothing published; only a 2023 forum report of a slow `gpu_1x_h100_pcie` boot [snippet].
4. **Images.** Lambda Stack 24.04 (`lambda-stack-24-04`, x86-64 and arm64), 22.04, and Legacy; alternative base images through the API. No driver version is published and no BYO image was found [snippet: https://docs.lambda.ai/public-cloud/on-demand/].
5. **Stop/start.** "Lambda Cloud instances can only be launched, restarted, or terminated" [snippet: older docs.lambdalabs.com page]. Guest `shutdown` puts the instance in Alert status and billing continues.
6. **Capacity.** On-demand; reserved capacity through sales.
7. **Billing.** One-minute increments; billing starts once health checks pass and ends at termination [snippet: https://docs.lambda.ai/public-cloud/on-demand/billing].
8. **Object storage.** No S3 object store found; filesystems only. "Not charged for ingress or egress" [snippet].
9. **Fast start.** None found.

### 3.5 Scaleway

1. **Smallest units.** H100-1-80G is **PCIe**: 24 vCPU, 240 GB, €2.87/h. H100-2-80G is PCIe (€5.73/h). H100-SXM-2/4/8-80G cost €6.62, €12.77 and €25.33 per hour. L40S-1-48G €1.47/h. B300-SXM-8-288G €60/h. RTX6000B-1-96G €2.88/h. All are in PAR-2 only (PAR-1 shows "not available"). Source: https://www.scaleway.com/en/pricing/gpu/?zone=fr-par-2 (scraped).
2. **Storage.** Scratch NVMe is added automatically on B300, H100, H100-SXM and L40S: up to 3 TB (H100-1), 6 TB (H100-2), 3.2/6.4/12.8 TB (SXM-2/4/8) and 24 TB (B300-8). A full stop/start erases it; a reboot or "stop in place" keeps it. No snapshots. Source: https://www.scaleway.com/en/docs/gpu/how-to/use-scratch-storage-h100-instances/ (reviewed 2025-12-04; scraped). Block Storage: sbs_5k and sbs_15k (IOPS) on NVMe, 5 GB–15 TB, triple-replicated; 15K needs ≥3 Gbps of instance block bandwidth; no MB/s published [snippet: block-storage FAQ].
3. **Provisioning time.** None published.
4. **Images.** GPU OS 13, based on Ubuntu 24.04, with "the latest version of the NVIDIA open-source drivers", Docker and the NVIDIA Container Toolkit; exact driver version not found [snippet]. Custom images: qcow2 upload to object storage → snapshot import (1 GB–1 TB, same region) → image [snippet: https://www.scaleway.com/en/docs/instances/api-cli/snapshot-import-export-feature/].
5. **Stop/start.** Stopped means the hypervisor is released and compute billing stops; kept local volumes, Block Storage and flexible IPs stay billed. You can also archive local storage to a snapshot. Source: https://www.scaleway.com/en/docs/instances/reference-content/instance-states.md (posted 2026-04-03; scraped). Capacity on restart is not documented.
6. **Capacity.** On-demand. GPU instances are excluded from savings plans (which give up to 25% off). Source: understanding-instance-pricing.md (validated 2025-08-19; scraped).
7. **Billing.** "Instances are billed per hour"; power-off pauses billing. Same source.
8. **Object storage.** S3-compatible. One Zone IA egress: 75 GB/month free, then €0.01/GB; intra-region transfer free [snippet: https://www.scaleway.com/en/pricing/storage/]. No throughput figure found.
9. **Fast start.** Not researched (Scaleway also has managed inference products).

### 3.6 DigitalOcean GPU Droplets

1. **Smallest units.** H100 1x (20 vCPU, 240 GiB, 720 GiB NVMe boot, 5 TiB NVMe scratch) [snippet: DO product page]. H200 1x. L40S, RTX 4000 and RTX 6000 1x only. 8x for H100, H200, MI300X and MI325X. B300 8x as spot (public preview). Prices: H100 $4.41 (8x $35.28), H200 $4.47 (8x $35.76), L40S $1.57, MI300X $2.59, B300 spot $6.17. Source: https://docs.digitalocean.com/products/droplets/details/pricing/ (fetched).
2. **Disks.** Boot disk is "local, persistent": 720 GiB (1x H100/H200), 2,046 GiB (8x), 500 GiB (L40S). Scratch is "local, non-persistent": 5 TiB (1x) or 40 TiB (8x) on H100/H200/MI300X/MI325X, none on L40S. Source: https://docs.digitalocean.com/products/droplets/details/features/ (fetched). Volumes: Standard volumes reach 10,000 IOPS / 450 MB/s on dedicated Droplets (15,000 / 525 MB/s burst), 1 GiB–16 TiB; GPU Droplets are not mentioned. Source: https://docs.digitalocean.com/products/volumes/details/limits/ (fetched).
3. **Provisioning time.** "Under a minute" (marketing) [snippet]. Power on/off "may be slow, especially for 8 GPU Droplets". Max 10 Droplets created at once. GPU Droplets cannot be resized. Source: https://docs.digitalocean.com/products/droplets/details/limits/ (fetched).
4. **Images.** AI/ML-ready NVIDIA and AMD images. The inference-optimized NVIDIA image is Ubuntu 24.04 with CUDA 12.9 and driver 575.51.03 (undated) [snippet]. Custom image import from a URL: raw, qcow2, vhdx, vdi or vmdk, under 100 GB decompressed. GPU Droplet snapshots can be reused as base images [snippet: gradient-sdk / recommended-gpu-setup].
5. **Stop/start.** "You are still billed for GPU Droplets that are powered off"; the GPU stays reserved on the hypervisor until the Droplet is destroyed. So a stopped host is not a cheap warm tier here.
6. **Capacity.** On-demand; spot GPU Droplets in public preview, priced daily; contract plans through sales. Multi-node needs support enablement.
7. **Billing.** Per second, with a minimum of 60 s or $0.01.
8. **Object storage.** Spaces: $5/month for 250 GiB and 1,024 GiB outbound transfer, then $0.02/GiB-month and $0.01/GiB egress; inbound free; same-region Spaces↔Droplet free for listed pairs. Source: https://docs.digitalocean.com/products/spaces/details/pricing/ (fetched). Network: 10 Gbps public, 25 Gbps VPC.
9. **Fast start.** Only the inference-optimized vLLM image.

### 3.7 Vultr Cloud GPU

1. **Smallest units.** HGX H100 **8x only** (216 vCPU, 1,914 GB, 13 TB local) at $4.450/GPU-h. HGX B200 8x at $8.490. L40S 1/2/4/8x at $1.671/GPU-h. A100 PCIe 1x at $2.397. MI300X/MI325X/MI355X 8x. GB300, B300 and MI455X listed without price. The second storage-like column (2–60 TB) appears to be transfer allowance [unverified]. Source: https://www.vultr.com/pricing/gpu/ ("Last updated December 10, 2026"; scraped).
2. **Storage.** Local NVMe as above. Block storage performance not researched.
3. **Provisioning time.** None published.
4. **Images.** "GPU enabled" images with preinstalled drivers; custom ISO upload from a URL; snapshots can be redeployed [snippet: https://docs.vultr.com/products/compute/instances/cloud-gpu/provisioning]. Vultr does not support custom installations on GPU instances [snippet].
5. **Stop/start.** "Yes, an instance incurs the same charges as an active instance. Destroy the instance to avoid incurring additional charges." Source: https://docs.vultr.com/products/compute/instances/cloud-gpu/faq.md (updated 2026-11-04; scraped).
6. **Capacity.** On-demand; volume pricing through sales.
7. **Billing.** Hourly, capped at 730 h/month for GPU instances [snippet: billing FAQ].
8. **Object storage.** Four tiers with per-subscription gateway limits: Standard 800 ops/s / 600 MiB/s; Premium 1,000 / 800 MiB/s; Performance (NVMe) 4,000 / 1,000 MiB/s; Accelerated (NVMe) 10,000 ops/s / 5,000 MiB/s. Accelerated measured 4,184 MiB/s GET at 10 MB objects. Source: https://docs.vultr.com/products/storage/object-storage/storage-performance-object-storage (updated 2026-12-12; scraped). Bandwidth overage $0.01/GB worldwide; free allowance pooled across instances [snippet: https://docs.vultr.com/support/platform/billing/what-is-the-bandwidth-overage-rate].
9. **Fast start.** Serverless Inference is a token API.

### 3.8 Hyperstack (NexGen Cloud)

1. **Smallest units.** H100 PCIe 1x (`n3-H100x1`: 28 vCPU, 180 GB RAM, 100 GB root, 750 GB ephemeral) [snippet: https://docs.hyperstack.cloud/docs/hardware/flavors/]. H100 NVLink and H100 SXM 8x; H200 SXM 8x; A100 1x; L40 1x. Source: https://www.hyperstack.cloud/gpu-pricing (fetched).
2. **Storage.** Ephemeral disk is included with GPU flavors and lost on hibernate. Shared volumes $0.000096774/GB-h. Object storage $0.000019397/GB-h. No performance figures found.
3. **Provisioning time.** None published.
4. **Images.** Ubuntu 22.04 with R535 (CUDA 12.2), R550 (12.4) and R570 (12.8); Ubuntu 24.04 with R570 and R595 (CUDA 13.2, CANADA-1); vanilla images; custom images from snapshots [snippet: https://docs.hyperstack.cloud/docs/virtual-machines/images].
5. **Stop/start.** SHUTOFF: "Billing continues for all resources". HIBERNATED: flavor resources, including the GPU, are de-allocated and not billed; root disk billed; public IP released unless `retain_ip=true`. Source: https://docs.hyperstack.cloud/docs/billing/states-and-billing (fetched). Restore depends on stock availability [snippet: hibernation doc].
6. **Capacity.** On-demand, Reserved ("Contract Accounts"; H100 from $1.75, H100 SXM from $2.72), Spot (H100 PCIe $2.00).
7. **Billing.** On-demand "Billed per minute".
8. **Egress.** "Ingress and egress traffic are completely free."
9. **Prices.** H100 PCIe $2.70, H100 NVLink $2.80, H100 SXM $3.84, H200 SXM $5.00, B200 $7.00. The page does not say clearly whether these are per GPU or per node.

### 3.9 RunPod (Pods, Serverless, Instant Clusters as supply)

1. **Smallest units.** Secure Cloud Pods, 1 GPU each: H100 SXM $4.39/h, H100 PCIe $2.89, H100 NVL $3.19, H200 $5.29, B200 $8.99. Serverless: H100 $5.89/h, H200 $6.99, B200 $12.19, L40S-class $1.89. Clusters: H100 SXM $5.27/GPU-h, H200 $6.35. Source: https://www.runpod.io/pricing (fetched). These are higher than many third-party RunPod quotes; Community Cloud was not shown.
2. **Storage.** Container disk $0.10/GB-month, cleared on stop. Volume disk $0.10/GB-month running and $0.20 idle. Network volumes: Standard $0.09/GB-month and 200–400 MB/s ("up to 10 GB/s peak"); High-performance ($0.14) up to 3x throughput and 4x IOPS in some data centers. A network volume pins workers to one data center, has an S3-compatible API, needs support beyond 4 TB, and is Secure Cloud only. Source: https://docs.runpod.io/storage/network-volumes (fetched).
3. **Provisioning time.** Image pull is seconds when cached and 30–90 s when not [snippet: RunPod blog]. Serverless workers are marked unhealthy after 7 min (`RUNPOD_INIT_TIMEOUT` raises it) [snippet].
4. **Images and drivers.** Container images only. The host driver is RunPod's; `allowedCudaVersions` restricts placement to hosts with given CUDA versions, including on resume [snippet: https://docs.runpod.io/sdks/graphql/manage-pods]. No VM image or agent boot control, so our host agent would run as a container (or not at all) on RunPod.
5. **Stop/start.** "Stopping a Pod releases the GPU and preserves data in /workspace (volume disk)." Volume disk stays billed. A restart from stopped can come back with zero GPUs, and the REST `start` fails with 400 when the GPUs are gone. Restart in place keeps the GPU. Source: https://docs.runpod.io/pods/manage-pods (fetched).
6. **Capacity.** On-demand pools; Instant Clusters run 2–8 nodes (16–64 GPUs; up to 512 GPUs through sales), need the $250 usage tier, and have 3,200 Gbps networking for H100/H200/B200. Source: https://docs.runpod.io/instant-clusters (fetched).
7. **Billing.** Pods per second. Serverless "rounded up to the nearest second", from worker start to stop; image pull and model-cache loading before start are not billed. Source: https://docs.runpod.io/serverless/pricing (fetched).
8. **Object storage.** No general object store; S3 API on network volumes. Egress not stated on the pages read (RunPod has advertised no ingress/egress fees elsewhere [unverified]).
9. **Fast start.** FlashBoot and cached models; see `01-platforms-serverless.md`.

### 3.10 Voltage Park

1. **Smallest units.** On-demand Ethernet tier: "1-1016 HGX H100 GPUs". InfiniBand tier: 8–1016. Long-term reserve 32–8,000+. B200/GB200/B300/GB300 long-term contract only. Source: https://voltagepark.com/product/on-demand-hgx-h100s (scraped). Structured data on that page gives $1.99/h (Ethernet) and $2.49/h (InfiniBand); the visible text says "Contact for pricing". https://www.voltagepark.com/pricing (fetched) says "rent one H100 GPU for 1 hour starting at $1.99".
2. **Node spec.** 8x H100 SXM5, 1 TB DDR5, 19.2 TB NVMe (5 × 3.2 TB data + 3.2 TB boot), 100 Gbps public (best effort). VMs only on 100 Gbps Ethernet; bare metal adds 3.2 Tbps InfiniBand. Source: https://support.voltagepark.com/article/deploy-gp-us (updated 2025-08-12; the help center is branded Lightning AI).
3. **Provisioning time.** VMs "Pre-booted and ready for near-instant deployment"; on-demand "Up within 15 mins". The API docs mention an "instant VM" preset deploying "in seconds" [snippet].
4–7. **Images, stop/start, capacity, billing.** Not documented on the pages read. "No minimum terms."
8. **Egress.** "No hidden ingress, egress or support costs."

---

## 4. Gaps and what to check next

- **Measured create-to-SSH times** exist only for Nebius (our own). Crusoe, Scaleway, DigitalOcean and Vultr need a timed create with our image before warm-pool sizing.
- **Capacity on restart after stop** is undocumented everywhere it matters (Nebius, Crusoe, Scaleway). A stopped-host tier should be treated as best-effort and backed by a fallback to fresh provisioning.
- **Crusoe persistent disk throughput** and **Scaleway block MB/s** are unpublished; benchmark with fio before choosing a cache location.
- **Lambda custom images** and the **Lambda Stack driver version** were not confirmed.
- **DigitalOcean driver version** (575.51.03) comes from an undated snippet.
- The **Hyperstack price basis** (per GPU vs per node) is ambiguous on the pricing page.
- **RunPod egress** was not stated on the pages read.
- Not researched: Scaleway and Hyperstack managed inference, Vultr block storage, and DigitalOcean Spaces throughput limits.
