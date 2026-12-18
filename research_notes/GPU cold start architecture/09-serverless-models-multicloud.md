# 09 - Serverless GPU inference on other people's clouds: capacity, billing, scale-down, multi-cloud

Research date: 2026-12-18. Web research only. No cloud resources or accounts were created.

Question: should Semafore's model hosting be "serverless", given that Semafore owns no GPUs and will
provision VMs from several clouds (AWS, Nebius, Crusoe, Scaleway, DigitalOcean, later others)? How do
the serverless GPU companies that also do not own GPUs source capacity, what do they bill, and how do
they run across clouds?

Evidence labels:
- No label: read on the cited page (fetched 2026-12-18 unless another date is given).
- **[snippet]**: seen only in a search-result snippet or summary; the page itself was not read.
- **[analyst]**: third-party estimate (Sacra, Contrary, vendor comparison pages), not a company disclosure.
- **[unverified]**: from memory or inference; not confirmed by any source read today.

---

## 0. Summary table

| Company | Capacity source | Multi-cloud? | Bills cold start? | Bills idle / keep-warm? | Default scale-down (idle window) | Dedicated offering |
|---|---|---|---|---|---|---|
| **Modal** | Rents only. Says it has no data centers; "17 cloud providers" incl. neoclouds; AWS, GCP, OCI named by Sacra/Oracle. Models 1-yr vs 3-yr reservation blend | Yes, LP solver over prices, quotas and observed supply | **Yes, from container start**: "bills you during application load time". Machine allocation is hidden behind a platform buffer of idle GPUs | **Yes**: idle time inside `scaledown_window` and all `min_containers` time | `scaledown_window` = **60 s** (2 s to 60 min) | No separate SKU. `min_containers`/`buffer_containers` act as warm capacity; Enterprise gets volume pricing. Region pin costs 1.15x-1.75x; non-preemptible 3x |
| **Baseten** | Rents only ("asset-light"). Multi-cloud Capacity Management (MCM) over "20+ clouds and dozens of regions" (blog); "10+" (docs) [snippet] | Yes: global control plane plus per-cloud Kubernetes workload planes | **Yes**: "billed during startup even though it isn't serving" | **Yes**: replicas billed per minute while running, so the scale-down delay is billed too (inferred) | Scale-down delay **900 s** (300 s for BIS-LLM); min replicas 0; max 1 | Dedicated deployments are the main product (per-minute per instance). "Production scale" tier adds reserved/priority compute. Self-hosted and hybrid via MCM |
| **fal** | Rents. "Global fleet of GPUs across many clouds" (Tigris, via VentureBeat); DigitalOcean is a named supplier; AWS "preferred cloud provider" from May 2026 | Yes | **Partly**: PENDING and DOCKER_PULL are **not** billed; SETUP (`setup()` model load) **is** | **Yes**: IDLE incl. `keep_alive`, DRAINING, TERMINATING billed | `keep_alive` default not documented | Reserved GPUs at a lower contract rate, with burst to per-second; hourly "Compute" instances |
| **Replicate** (Cloudflare since Nov 2025) | Not disclosed [unverified]; moving onto Cloudflare infrastructure (SiliconANGLE) | Not disclosed | Public models: **no** (setup free). Private models/deployments: **yes** | Public: **no**. Private/deployments: **yes**, all online time | "A few minutes" idle, then down to min instances (default 0) | Deployments (dedicated, min/max instances) |
| **Together AI** | Hybrid. Own DCs (Maryland, Sweden, Memphis planned) plus rented CoreWeave/Lambda [analyst/snippet]; 100k-GPU European build with Hypertec/5C [snippet] | Partly (own plus neocloud) | Dedicated: not stated | Dedicated: per minute per running replica; stops when scaled down | Dedicated auto-shutdown **60 min** inactivity [snippet of settings doc] | Dedicated endpoints/DMI (per GPU-minute) vs serverless per-token |
| **Fireworks** | Rents. "Virtual Cloud": 18 regions / 8 providers at GA (Jun 2025) [snippet]; "30+ regions across dozens of cloud providers" (Sep 2026); Crusoe named [snippet] | Yes, multi-region deployments by default (GLOBAL/US/EU/APAC/CANADA) | **No**: "No charge for On Demand start-up time" | **Yes**: GPU-seconds while replicas are active | Scale to zero after **1 h** idle; zero-replica deployments deleted after 7 days | On-demand deployments (per GPU-second) vs serverless per-token. Region-restricted 1.5x |
| **RunPod** | Secure Cloud in "T3/T4 data centers" (owners not named) plus Community Cloud peer-to-peer hosts (closed to new hosts) | Its own federation of DC partners/hosts; not a public-cloud overlay | **Yes**: billed from worker start incl. model load into VRAM; image pull and pre-start model caching not billed | **Yes**: idle-timeout wait billed | Idle timeout **5 s** | Active workers (always on, discounted; 40% in an older blog [snippet]); Pods; reserved clusters |
| **Cerebrium** | Mostly AWS regions plus Nebius (`provider = "nebius"` for us-central1, eu-north1) | Yes (AWS plus Nebius) | **No** for spin-up/environment/storage; **yes** for model init code | Yes, implied ("configure a machine to stay running, compute is billed") | `cooldown` default not documented (examples 60 s / 600 s) | `protected` tier at 2x vs default `interruptible`; min replicas |
| **Beam** (beta9 OSS) | Not disclosed. Moved from mostly one cloud to many for cost/availability; beta9 lets users attach their own compute | Yes (and BYO compute) | **No** for machine start and image pull; **yes** for `on_start` | **Yes**: `keep_warm_seconds` billed | **180 s** endpoints/ASGI/**realtime**; 10 s task queues; 600 s pods | Persistent VMs/pods; private pools |
| **DeepInfra** | Own hardware in US data centers [snippet] | No | Not stated | **Yes**: "pay for GPU uptime regardless of traffic" | min_instances 0 allowed; default not stated | Custom-model deployments per GPU-hour; per-token public models |
| **Koyeb** (Mistral since Feb 2026 [snippet]) | Not disclosed | Not disclosed | Deep-sleep wake takes 1-5 s (new VM); billing not stated | No charge while asleep | **5 min** idle (changeable on paid plans) | Always-on instances |
| **Lightning AI** | Marketplace: AWS, GCP, Lambda, Nebius, Nscale, Voltage Park, Lightning Cloud (Aug 2025) | Yes (marketplace) | Not researched in depth | Not researched in depth | Not researched | On-demand or reserved through the marketplace |
| **SkyPilot / SkyServe** (OSS) | Your own accounts across ~25 providers (AWS, GCP, Azure, OCI, Nebius, RunPod, Lambda, CoreWeave, Kubernetes...). Crusoe, Scaleway, DigitalOcean not listed | Yes, cheapest region/cloud with capacity | N/A (you pay the clouds directly) | N/A | Downscale delay **1200 s**, upscale 300 s; scale to zero supported | N/A |
| **Google Cloud Run GPU** | Google's own (L4, RTX PRO 6000) | No | Instance-based billing required; GPU billed for whole instance lifecycle (~5 s instance start) | Min instances billed at full rate even when idle. Idle instance kept up to 15 min [snippet]; whether non-min idle is billed for GPU is unclear | Up to 15 min idle [snippet] | Zonal redundancy on (reserved failover capacity, higher price) vs off |
| **Azure Container Apps serverless GPU** | Microsoft's own (A100, T4) | No | Per-second while replicas run | Idle replicas may bill at a lower "idle" rate (general ACA rule) | Cooldown **300 s** (last replica to 0); min 0 / max 10 | Dedicated GPU workload profiles |

---

## 1. Capacity sourcing

### Modal
- **Rents everything, from many providers.** Modal co-founder Akshat Bubna on Latent Space (Jul 2026):
  "We don't have our own data centers", "We just run across a lot of neo clouds", and a pool
  spanning "17 cloud providers". The team models "the blend between one year and three-year
  reservations", so the supply is reserved commitments, not only on-demand. A "compute strategy" team
  does forecasting and capacity bets. https://www.latent.space/p/modal2026 (2026-07-08)
- Sacra [analyst]: capacity "automatically selected from AWS, GCP, and Oracle Cloud Infrastructure"; ARR
  about $1B by Oct 2026 (estimate). https://sacra.com/research/modal-labs . Oracle PR (2024-09-10):
  Modal selected OCI [snippet].
  https://www.oracle.com/news/announcement/ocw24-modal-labs-selects-oracle-as-its-cloud-infrastructure-provider-of-choice-2024-09-10/
- 20VC interview as reported by FourWeekMBA (Nov 2026) [snippet, secondhand from machine captions]:
  GPU lead times of 3-4 months; orders sized for 30-40% monthly growth. Same coverage says the CEO
  thinks the economics are "shifting toward ownership" [snippet/analyst].
- **Resource solver** ("Linear programming for fun and profit", Colin Weld and Irfan Sharif, 2025-05-07,
  https://modal.com/blog/resource-solver):
  - A Google GLOP linear program, run continuously. Inputs: demand, per-cloud instance prices ("change
    by the minute"), availability, performance, CPU/RAM needs, regional limits, GPU fallback preference
    lists. Output: a delta of instance types to launch or terminate.
  - **Failure feedback**: a failed launch is treated as a provider capacity limit. The observed
    per-instance-type limit becomes a solver constraint, so later launches go to types that still have
    supply.
  - Modal keeps a **buffer of idle GPUs** so new containers start at once while scale-up runs in
    parallel; "this costs money". Buffer size is a solver input.
  - Claims the solver saves "millions of dollars a year". Example: H200s once available at about 20%
    below the H100 going rate.
- **"How we achieved truly serverless GPUs"** (Frye, Belotti, Bernhardsson, Bubna, 2026-05-12,
  https://modal.com/blog/truly-serverless-gpus):
  - Modal "aggregates capacity from many providers to ensure low costs and high availability".
  - The LP minimises cost while covering **requested plus buffer GPUs**, assuming 8 GPUs per instance.
    It ingests observed supply, because providers don't always have capacity at the advertised prices
    and regions.
  - A small shared pool of **healthy idle GPUs** takes new replicas, which removes "tens of minutes" of
    instance allocation and health checks from replica spin-up. New devices are added asynchronously
    and released when the buffer grows too large.
  - Boot-time GPU health check, continuous monitoring, weekly deep diagnostics. The Xid error rate per
    GPU-hour differs by cloud and is "far from negligible".
- Earlier essay (Bernhardsson, 2024-10-25,
  https://modal.com/blog/the-future-of-ai-needs-more-flexible-gpu-capacity): "supply pooling" means
  multiple regions, mixed GPU generations and several cloud vendors. A bin-packing optimisation runs
  every minute. Reservations stay cheapest but will not be "the default way" to get capacity.

### Baseten
- **MCM** (William Lau et al., 2025-06-23, updated 2026-11-02,
  https://www.baseten.co/blog/how-we-built-multi-cloud-capacity-management/): "20+ clouds and dozens of
  regions", "thousands of GPUs". Built on Kubernetes in a **hub-and-spoke** design: a global control plane
  places replicas, local Kubernetes clusters ("workload planes") execute and report capacity, utilisation
  and demand. Capacity comes before proximity. Failover to another cloud "within minutes". Compliance-locked
  workloads never leave their region or provider. Providers are not named (AWS us-east-1 and GCP
  us-west4/us-central1 appear as examples).
- NVIDIA case study [snippet]: "thousands of GPUs within less than five minutes" from a global pool.
  https://www.nvidia.com/en-us/case-studies/baseten-cloud-scaling-ai-inference
- Baseten's own book, "Inference Engineering" ch. 7.3
  (https://www.baseten.co/inference-engineering/book/07-production/multi-cloud-capacity-management/):
  - Three supplier types: hyperscalers, neoclouds (CoreWeave and Nebius named) and resellers.
  - **Recommended blend: a low-cost reserved baseline, with on-demand and spot for peaks.**
  - Hyperscalers give the newest GPUs to large long-term reservations, so several providers may be
    needed to get GPUs in the right regions.
  - Rule of thumb of about 5 ms per time zone crossed. Expect about 1 GPU failure per 50k GPU-hours;
    cordon failing nodes.
- Sacra [analyst]: asset-light, "more than 15 providers", allocation by availability and price; ARR
  about $600M (Mar 2026). https://sacra.com/research/baseten
- MCM also runs in a customer's VPC (self-hosted) and in hybrid mode, so a customer can use existing
  cloud commitments and burst onto Baseten capacity [snippet of docs/blog].

### fal
- Rents. VentureBeat (2026-05-19): AWS became fal's "preferred cloud provider" as a "global scale and
  reliability layer" for its existing serverless infrastructure. Tigris describes fal as running a
  "global fleet of GPUs across many clouds". Prior suppliers are not named.
  https://venturebeat.com/technology/aws-nabs-white-hot-gen-ai-media-creation-startup-fal-becoming-its-preferred-cloud-provider
- DigitalOcean customer page: fal runs models on DO GPUs, calls DO "one of the most reliable providers we
  worked with", and will keep moving work to DO "as long as we get capacity".
  https://www.digitalocean.com/customers/fal
- fal sells reserved GPUs (contract term) that **burst** to per-second capacity.
  https://fal.ai/docs/documentation/serverless/pricing.md

### Replicate
- Acquired by Cloudflare (announced 2025-11-17). The platform is moving onto Cloudflare infrastructure;
  the catalog is coming to Workers AI.
  https://www.cloudflare.com/en-gb/press/press-releases/2025/cloudflare-to-acquire-replicate-to-build-the-most-seamless-ai-cloud-for-developers/ ,
  https://blog.cloudflare.com/replicate-joins-cloudflare [snippet],
  https://siliconangle.com/2025/11/17/cloudflare-acquires-ai-deployment-startup-replicate/ [snippet]
- Its underlying GPU suppliers were not found in any source read today [unverified].

### Together AI
- Moving from renting to owning: own DCs in Maryland and Sweden (Memphis planned), over 200 MW [snippet,
  Sacra]. Most GPU capacity has historically come from CoreWeave and Lambda [analyst]. European build with
  Hypertec and 5C for up to 100k Blackwell-class GPUs through 2028 [snippet, AI Magazine].
  https://sacra.com/research/together-ai ,
  https://aimagazine.com/news/together-ai-open-source-ai-cloud-hits-us-8-3bn-valuation

### Fireworks
- "Virtual Cloud" GA on 2025-06-16: 18+ regions across 8 cloud providers, with BYOC [snippet].
  https://fireworks.ai/blog/fireworks-virtual-cloud
- Multi-region deployments (blog, 2026-09-28): a `GLOBAL` deployment draws "compatible GPU capacity from
  many regions behind one endpoint"; "30+ regions across dozens of cloud providers". Placement is planned
  ahead of traffic, respecting accelerator type, quota, cost guardrails, reliability tiers and residency.
  Seven-day observation: 99.992% request success multi-cluster vs 99.269% single region.
  https://fireworks.ai/blog/multi-region-deployment.md
- Crusoe customer story: Fireworks runs large-scale capacity on Crusoe Cloud across regions [snippet].
  https://www.crusoe.ai/resources/customers/fireworks

### RunPod
- Secure Cloud runs in "T3/T4 data centers"; Community Cloud is "peer-to-peer providers". RunPod "is no
  longer accepting new hosts for Community Cloud". https://docs.runpod.io/pods/choose-a-pod
- Whether Secure Cloud is owned or partner-hosted is disputed between sources [snippet/analyst].

### Others
- **Cerebrium**: most regions on AWS. "Some regions run on cloud providers other than AWS: when pinning
  `us-central1` or `eu-north1`, set `provider = "nebius"`."
  https://cerebrium.ai/docs/deployments/multi-region-deployment.md
- **Beam**: moved from mostly one cloud to "many clouds" for cost and GPU availability. beta9 lets users
  "add their own compute" across any cloud, on-prem or hybrid (Tigris case study, 2024-12-12).
  https://dev.to/tigrisdata/how-beam-runs-gpus-anywhere-1ajj
- **DeepInfra**: runs on its own hardware in US data centers [snippet].
  https://docs.deepinfra.com/private-models/custom-llms.md
- **Koyeb**: acquired by Mistral AI on 2026-02-17, to become part of Mistral Compute [snippet, several
  outlets]. https://www.koyeb.com/blog/koyeb-is-joining-mistral-ai-to-build-the-future-of-ai-infrastructure
- **Lightning AI**: GPU marketplace (2025-08-19) with AWS, GCP, Lambda, Nebius, Nscale, Voltage Park and
  Lightning Cloud; on-demand or reserved. https://siliconangle.com/?p=707625
- **NVIDIA DGX Cloud Lepton** (a capacity aggregator, relevant as a possible supply source): NCP partners
  include CoreWeave, Crusoe, Lambda, Nebius, Nscale, Scaleway, Together, Fluidstack; AWS and Azure added
  later. Supports on-demand, long-term or bring-your-own clusters [snippet].
  https://nvidianews.nvidia.com/news/nvidia-announces-dgx-cloud-lepton-to-connect-developers-to-nvidias-global-compute-ecosystem
  NVCF (DGX Cloud Serverless Inference) runs on "CSP environments, NVIDIA Cloud Partners (NCPs), or on
  prem", scales to zero, and has "no extra cost for cold-boot start times".
  https://developer.nvidia.com/dgx-cloud/serverless-inference
- **SkyPilot** (OSS): SkyServe places replicas "where they are cheapest with available GPUs" across your
  own accounts. Supported: AWS, GCP, Azure, OCI, Nebius, RunPod, Lambda, CoreWeave, Kubernetes, Slurm,
  Vast, Fluidstack and more. **Crusoe, Scaleway and DigitalOcean are not listed.**
  https://docs.skypilot.ai/en/latest/getting-started/installation.html ,
  https://docs.skypilot.ai/en/latest/serving/sky-serve.html
- **Cloud Run GPU / Azure Container Apps serverless GPU**: run on the hyperscaler's own fleet, single
  cloud. Cloud Run: L4 and RTX PRO 6000, at most one GPU per instance, quota in milliGPUs (3 GPUs
  auto-granted per region with zonal redundancy off).
  https://docs.cloud.google.com/run/docs/configuring/services/gpu . ACA: A100 and T4, no multi-GPU or
  fractional GPU. https://learn.microsoft.com/en-us/azure/container-apps/gpu-serverless-overview

---

## 2. What is billed in serverless mode

The common line: **the platform absorbs machine provisioning and image pull; the customer pays from
the moment their code starts (model load), through idle keep-warm, until shutdown.** Public/shared
model APIs are per-token or per-output, and the platform absorbs all idle.

| Platform | Machine provision / image pull | Customer init / model load | Idle keep-warm | Granularity | Source |
|---|---|---|---|---|---|
| Modal | Hidden behind the shared idle buffer; "containers spin up and down in 1-2 seconds" | **Billed** ("bills you during application load time") | **Billed** (60 s default) | per second, higher of requested and used CPU/mem | https://modal.com/pricing , https://modal.com/docs/guide/cold-start |
| Baseten | **Billed** from replica start ("billed during startup") | Billed | Billed while the replica runs (incl. 900 s scale-down delay, inferred) | per minute | https://docs.baseten.co/deployment/autoscaling |
| fal | **Not billed** (PENDING, DOCKER_PULL); 5xx not charged | **Billed** (SETUP = `setup()`) | **Billed** (IDLE incl. keep_alive, DRAINING, TERMINATING) | per second; multi-GPU = count x duration | https://fal.ai/docs/documentation/serverless/pricing.md |
| RunPod | Image pull and pre-start model caching **not billed** | **Billed** from worker start, incl. loading the model into VRAM and any handler download from HF | **Billed** during idle timeout (5 s) | per second, rounded up | https://docs.runpod.io/serverless/pricing , https://docs.runpod.io/serverless/endpoints/endpoint-configurations.md |
| Beam | **Not billed** ("waiting for a machine to start or pulling your container image") | **Billed** (`on_start`) | **Billed** (`keep_warm_seconds`) | per second (ms claimed in marketing) | https://docs.beam.cloud/v2/resources/pricing-and-billing.md |
| Cerebrium | **Not billed** ("Cold-start time is not billed": servers, environment, storage) | **Billed** (model init) | Billed when configured to stay running | per second | https://cerebrium.ai/docs/calculating-cost.md |
| Fireworks (on-demand) | **Not billed** ("No charge for On Demand start-up time") | Not billed (start-up) | Billed while replicas active (scale to zero after 1 h) | per GPU-second | https://fireworks.ai/pricing , https://docs.fireworks.ai/guides/ondemand-deployments.md |
| Replicate public models | Free | Free (setup) | Free | active time only | https://replicate.com/docs/topics/billing |
| Replicate private / deployments | Billed | Billed | Billed | per second | same |
| Together dedicated | Not stated | Not stated | Per minute per running replica; stops at scale-down | per minute | https://docs.together.ai/docs/dedicated-endpoints |
| DeepInfra custom | Not stated | Not stated | Billed ("GPU uptime regardless of traffic") | per GPU-hour (minute granularity per third parties [snippet]) | https://docs.deepinfra.com/private-models/custom-llms.md |
| Cloud Run GPU | Instance-based billing; GPU billed for the whole instance lifecycle | Billed | Min instances billed at full rate even idle | per second | https://docs.cloud.google.com/run/docs/configuring/services/gpu |
| ACA serverless GPU | Per-second while replicas run; scale to zero = no charge | Billed | Possibly a lower "idle" rate (general ACA rule) | per second | https://learn.microsoft.com/en-us/azure/container-apps/scale-app |
| NVCF | "no extra cost for cold-boot start times" | - | - | - | https://developer.nvidia.com/dgx-cloud/serverless-inference |

**Minimums and plan structure**
- Modal: Starter $0/month with $30 free credit and 10 GPU concurrency; Team $250/month with $100
  credit and 50 GPU concurrency; Enterprise custom. No per-instance minimum runtime.
- Modal multipliers: **region selection 1.15x (broad) to 1.75x (narrow)**; **non-preemptible 3x**.
  https://modal.com/pricing , https://modal.com/docs/guide/region-selection
- Fireworks: **region-restricted 1.5x**. Cerebrium: **`protected` 2x** vs default `interruptible`.
  These are explicit prices for removing the platform's freedom to move, preempt or place work.
- RunPod: default spend limit of $80/hour, raised with paid tiers.

**Spot list prices seen today (per GPU-hour, accessed 2026-12-18)**
- Modal H100 $0.001192/s ≈ **$4.29/h**; B200 ≈ $7.49/h; L4 ≈ $0.74/h (plus CPU and memory billed separately).
- Baseten dedicated H100 $0.10833/min ≈ **$6.50/h**; B200 ≈ $9.98/h; L4 ≈ $1.70/h (CPU/mem bundled).
- Fireworks on-demand H100 **$8.00/h**; B200 $13.00/h.
- RunPod serverless H100 **$5.89/h** vs Secure Cloud pod $4.39/h (≈1.34x serverless premium on the same vendor).
- fal H100 per-second **$4.50/h** vs reserved $2.49/h; B200 $7.99 vs $5.49 (fal page dated 2026-11-16).
  https://fal.ai/learn/serverless/dedicated-gpus-vs-serverless-inference-break-even

---

## 3. Default scale-down windows, min replicas, warm capacity

| Platform | Default idle window | Range | Min replicas default | Warm-capacity knobs |
|---|---|---|---|---|
| Modal | 60 s `scaledown_window` | 2 s - 60 min; may scale down early when heavily over-provisioned | 0 | `min_containers` (floor, billed), `buffer_containers` (extra idle headroom while active) |
| Baseten | 900 s scale-down delay (300 s BIS-LLM) | 0-3600 s | 0 (max 1) | min replicas; target utilisation 70%; concurrency target 1; autoscaling window 60 s |
| RunPod | 5 s idle timeout | configurable | 0 active | Active workers (always on, discounted); FlashBoot (retain worker state); up to 3 GPU types as fallback; queue-delay scaler 4 s; max workers 3 |
| Beam | 180 s endpoints/realtime; 10 s task queues; 600 s pods | configurable | - | `keep_warm_seconds` |
| fal | not documented | - | - | `min_concurrency` (warm floor), `keep_alive`, `scaling_delay` |
| Cerebrium | not documented (examples 60 / 600 s) | - | not documented | `min_replicas`, `scaling_buffer`; default metric concurrency_utilization at 100% target |
| Fireworks | 1 h to zero | configurable | 0 | min replica count; 503 returned while scaling from zero |
| Together dedicated | 60 min inactive auto-stop [snippet] | 0 disables | - | replicas min/max |
| Koyeb | 5 min | changeable on Pro/Scale/Enterprise | - | Deep Sleep (1-5 s wake, new VM) vs Light Sleep (200 ms snapshot; CPU only) |
| Replicate | "a few minutes" | - | 0 | Deployment min/max instances |
| SkyServe | downscale 1200 s, upscale 300 s | configurable | user-set | spot plus on-demand fallback |
| Cloud Run GPU | up to 15 min idle [snippet] | - | 0 | min instances (billed at full rate) |
| ACA | 300 s cooldown (last replica only) | - | 0 (max 10) | min replicas |

Sources: modal.com/docs/guide/cold-start; docs.baseten.co/deployment/autoscaling;
docs.runpod.io/serverless/endpoints/endpoint-configurations.md; docs.beam.cloud pricing-and-billing;
fal.ai/docs/documentation/serverless/faq.md; cerebrium.ai/docs/scaling/scaling-apps.md;
docs.fireworks.ai/guides/ondemand-deployments.md; docs.together.ai (settings) [snippet];
koyeb.com/docs/run-and-scale/scale-to-zero; replicate.com/docs/topics/billing;
docs.skypilot.ai/en/latest/serving/autoscaling.html; learn.microsoft.com/.../scale-app.

Observed spread: **5 s (RunPod) to 60 s (Modal) to 3-15 min (Beam, Koyeb, Baseten, Cloud Run) to 1 h
(Fireworks, Together)**. Platforms with fast restore (Modal snapshots, RunPod FlashBoot) default short;
platforms with slow model loads (LLM-heavy Baseten, Fireworks, Together) default long.

---

## 4. Multi-cloud specifics

### Heterogeneous GPUs, drivers, hosts
- **Modal pins one driver everywhere**: NVIDIA driver 620.70.10 and CUDA Driver API 13.5 "installed on all
  Modal machines with access to GPUs". https://modal.com/docs/guide/cuda . GPU memory snapshots need
  recent drivers. CPU snapshots depend on host CPU features (one instance type lacks an instruction), so
  heterogeneous fleets need **several snapshots per deployment**. GPU snapshots are single-GPU only;
  multi-GPU NCCL can deadlock when paused. Containers run under gVisor `runsc` with `nvproxy`.
  https://modal.com/blog/truly-serverless-gpus
- **Azure ACA** documents its driver family (570 → 580, CUDA 12.x → 13.x), rolls it region by region and
  tells users to pin their own CUDA runtime in the image. That is the "platform owns driver, image owns
  CUDA runtime" contract. https://learn.microsoft.com/en-us/azure/container-apps/gpu-serverless-overview
- **Fireworks** scheduler matches accelerator types and hardware requirements. Baseten uses Kubernetes
  workload planes per cloud. RunPod lets the user list up to 3 GPU types in priority order.
- Modal's Xid error rates differ by cloud, so per-cloud health gating is required.

### Weight and image distribution
- **Modal**: lazy FUSE image filesystem (a few-MB index loads in ~100 ms; files fetched on read). Tiered
  content-addressed cache: page cache → local SSD → **availability-zone cache → regional CDN** → blob
  storage. Read-ahead raised from 128 KB to 32 MB; gzip dropped (DEFLATE ~100 MB/s cap). Weights load
  at a few GB/s; an in-zone weight server (>3x) or RDMA (>10x) are "doable, but expensive" and still in
  progress. vLLM boot 95.7 s → 13.8 s, SGLang 83.7 s → 17.5 s with snapshots.
  https://modal.com/blog/truly-serverless-gpus
- **Baseten BDN**: weights mirrored once into Baseten blob storage at deploy time, then node NVMe → cluster
  peer cache → mirrored origin, with consistent hashing and **single-flight per cluster** (each file
  fetched once per cluster, not per pod). Deduplication across fine-tunes. >2 GB/s to H100 nodes [snippet].
  https://www.baseten.co/blog/how-the-baseten-delivery-network-bdn-makes-cold-starts-fast/ ,
  https://docs.baseten.co/development/model/bdn.md
- **Cerebrium**: per-region `/persistent-storage` volumes, not replicated. "Region-local caches, such as
  model weights downloaded on first load, fill independently per region". There is also a
  `/global-persistent-storage` with per-region read caching.
- **Fireworks**: Alluxio distributed cache across 10+ clouds and 15+ regions; 70 GB+ models had caused
  "tens of thousands of dollars in yearly egress costs" and hours-long loads. Reports "1TB/s+ model
  deployment throughput" (talk, 2026-01-15).
  https://www.alluxio.io/videos/tech-talk-how-fireworks-ai-achieves-1tb-s-throughput-for-model-deployment-across-multi-cloud-gpu-infrastructure
- **Beam**: weights in Tigris (globally replicated object storage that moves data by access pattern);
  "egress costs were a non-starter". https://dev.to/tigrisdata/how-beam-runs-gpus-anywhere-1ajj
- **fal**: `/data` volume behind local NVMe → datacenter cache → global object store; FlashPack weight
  loading. https://fal.ai/docs/documentation/serverless/faq.md
- **Azure ACA**: image streaming (Premium ACR) plus storage mounts for weights.
- **Billing tie-in**: RunPod, fal, Beam and Cerebrium explicitly do not bill image pull or pre-start
  caching, but do bill a handler that downloads weights itself (RunPod). This pushes users toward the
  platform's cache and keeps the platform responsible for distribution speed.

### Scheduling by price and availability
- Modal: an LP over live prices, quotas and **observed** supply, with failed launches fed back as limits;
  GPU fallback lists; regional constraints priced as a surcharge.
- Baseten: global scheduler weighing distance to users, company region priority and customer constraints;
  capacity before proximity. Sacra says availability and pricing [analyst].
- Fireworks: placement planned ahead across the broadest eligible pool; DNS → nearest healthy gateway →
  pre-published routes; retry elsewhere if the request is retryable.
- SkyServe: cheapest cloud/region with capacity; relaunches failed replicas.
- Cerebrium: `region = "global"` for any region with capacity; narrowing provider or region "increases the
  likelihood of request queuing".

---

## 5. Published economics

- **Utilisation**: Modal cites <70% GPU allocation utilisation at peak for most organisations (2024 State
  of AI Infrastructure) and "closer to 10-20%" in the real world. It defines GPU Allocation Utilisation =
  GPU-seconds running application code ÷ GPU-seconds paid for, and says "100% utilization is generally
  a mirage". Modal publishes no figure of its own. https://modal.com/blog/truly-serverless-gpus
- Bernhardsson (2024): large reserved clusters are often below 50% utilised; daily cycles alone push
  peak-sized fleets below 50%. A service needing 10 GPUs at 100% realistically needs 12-15 (60-75%).
  **Demand pooling across tenants** is the mechanism that lets a platform reserve less in aggregate.
  https://modal.com/blog/the-future-of-ai-needs-more-flexible-gpu-capacity
- **Who pays for warm buffers**: platform-level idle buffers (Modal) are a platform cost ("this costs
  money") recovered through the list-price premium over raw cloud rates. Customer-specific warmth
  (`min_containers`, `keep_alive`, `keep_warm_seconds`, active workers, min replicas, scale-down delay) is
  billed to the customer on every platform reviewed.
- **Serverless premium vs reserved** (fal's own prices, 2026-11-16): H100 per-second 1.81x reserved,
  B200 1.46x. Break-even utilisation is 55% (H100) and 69% (B200). fal recommends reserving the daily
  floor and bursting on per-second; its example cuts cost about 28%.
  https://fal.ai/learn/serverless/dedicated-gpus-vs-serverless-inference-break-even
- **Margins**: no company publishes a gross margin. Sacra says Baseten keeps "strong gross margins" through
  weight caching, orchestration and multi-cloud placement, and flags price-competition compression risk
  [analyst]. Modal says capacity management is how it gets "great unit, economics" (Latent Space, Jul
  2026) and that the solver saves "millions of dollars a year".
- **Supply contracts**: Modal blends 1-yr and 3-yr reservations (Latent Space). Baseten's book recommends
  a reserved baseline with on-demand and spot peaks. Lead times are 3-4 months [snippet, secondhand].

---

## 6. "Serverless" vs "dedicated" as the vendors draw it

- **Replicate**: public models are shared-pool serverless (pay only active time; you may hit cold boots or
  queueing). Private models and **deployments** are dedicated hardware where you pay all online time.
  Well-tuned deployments are "usually only marginally more expensive". Fast-booting fine-tunes run on a
  shared base-model pool and bill active time only.
- **Together**: serverless = per-token on shared models; dedicated (DMI) = per GPU-minute on reserved
  hardware with no hard rate limits, fine-tunes, and the same API, so customers prototype on serverless
  and move to dedicated without code changes. Dedicated is "cheaper at high utilization".
- **Fireworks**: serverless per-token (with a Spot tier at 50% off that can return 429s) vs on-demand
  deployments per GPU-second, with scale to zero after 1 h.
- **Baseten**: Model APIs (per-token, shared) vs dedicated deployments (per-minute instances, autoscaling,
  scale to zero allowed). "Production scale" adds reserved/priority compute and custom regions.
- **Modal**: no separate dedicated SKU. Every function is serverless; dedicated behaviour comes from
  `min_containers`, region pinning (1.15-1.75x) and non-preemptible (3x). Enterprise buys volume and
  concurrency.
- **RunPod**: Flex workers (scale to zero) vs Active workers (always on, discounted) inside the same
  endpoint, plus Pods and reserved clusters.
- **fal**: Model APIs (per output) vs Serverless (your own app, per second) vs reserved GPUs (contract,
  with burst) vs hourly Compute instances.
- **Cloud Run**: zonal redundancy on means reserved failover capacity at a higher per-second rate.

Pattern for who gets which: **spiky, low or unknown volume and developers go to serverless/per-token;
steady volume above roughly 50-70% utilisation, latency SLOs, compliance or fine-tunes go to dedicated
or reserved floors with serverless burst on top.**

---

## 7. Implications for Semafore (multi-cloud realtime speech/multimodal)

These are inferences from the evidence above, not vendor statements.

1. **"Serverless" is a billing and capacity contract, not a requirement to own GPUs.** Modal, Baseten,
   Fireworks, fal, Cerebrium and Beam all run serverless on rented capacity from many clouds. The common
   parts are:
   - a global control plane that chooses cloud, region and instance type by price and **observed**
     availability, feeding failed launches back as limits (Modal);
   - per-cloud workload planes that execute and report (Baseten hub-and-spoke);
   - a reserved baseline plus on-demand/spot burst on the supply side.
   RunPod-only testing is one supplier; the same control-plane abstraction should treat RunPod, AWS,
   Nebius, Crusoe, Scaleway and DigitalOcean as interchangeable pools with per-pool price, quota,
   observed-capacity and health records.
2. **Hide VM provisioning behind a platform-paid warm pool; bill customers from model load.** Every
   platform reviewed either absorbs machine allocation and image pull (fal, Beam, RunPod, Cerebrium,
   Fireworks, NVCF) or hides it behind a shared idle buffer (Modal). Customers are billed from their own
   init or model load (Modal, fal, RunPod, Beam, Cerebrium, Baseten) and for idle keep-warm. Multi-minute
   VM boots on neoclouds are only acceptable to customers if a **platform warm pool per GPU type per
   region group** absorbs them, funded by margin and sized by the solver.
3. **Realtime changes the idle-window economics.** Realtime sessions are long-lived and stateful, and a
   mid-session cold start is fatal. Beam already gives realtime endpoints a longer default (180 s vs 10 s
   for queues). Realtime also cannot use preemptible capacity for live sessions, so Modal's 3x
   non-preemptible and Cerebrium's 2x protected multipliers show the true cost. Interruptible/spot is
   viable only for **new-session overflow** or batch, not for in-flight streams.
4. **Price the loss of pool fungibility.** Region or provider pinning (Modal 1.15-1.75x, Fireworks 1.5x)
   is a published pattern for customers who need data residency or a particular cloud. A multi-cloud
   Semafore can default to "any compliant region in a geography", which matters for realtime latency
   (~5 ms per time zone), and charge a premium for narrow pins.
5. **Standardise the host contract, not the cloud.** Pin one NVIDIA driver family across all suppliers
   (Modal: one driver on every GPU machine; ACA: driver family per platform, CUDA runtime in the image).
   Health-gate GPUs per cloud (Xid rates vary). Expect per-host-type snapshots if snapshotting is used.
   Multi-GPU snapshot restore is not solved even at Modal.
6. **Weights and images: per-cloud/per-region caches with single-flight fill.** All serious players use
   node NVMe → cluster/AZ cache → regional cache → one origin (Modal, Baseten BDN, fal, Fireworks/Alluxio,
   Beam/Tigris), because cross-cloud egress for 10-70 GB weights is a material cost (Fireworks: tens of
   thousands of dollars a year before caching). Do not bill customers for platform-side image pull or
   weight caching (RunPod, fal, Beam convention), but do bill handler-side downloads.
7. **Offer both modes on the same API**, as Together, Fireworks, Baseten and Replicate do:
   - **serverless**: per-second, scale to zero, short default idle window, billed min-replica floor
     optional;
   - **dedicated**: reserved replicas (per-second or per-minute), no cold starts, burst into serverless
     above the floor.
   Use the vendors' break-even framing (dedicated wins above ~55-70% utilisation) to steer customers.
   Catalog/tuned models fit the per-unit (per-token or per-audio-second) model, where the platform
   absorbs all idle and pools demand across tenants.
8. **Open-source building blocks**: SkyPilot already supports AWS, Nebius and RunPod (not Crusoe, Scaleway
   or DigitalOcean) and has cheapest-region placement with spot fallback and scale to zero, but its
   defaults (300 s up / 1200 s down) are batch-oriented, not realtime. NVCF and DGX Cloud Lepton are
   NVIDIA-run aggregators across NCPs (Nebius, Crusoe, Scaleway, Lambda...) and could be one more supply
   source, not the control plane.

## Gaps and open items
- No vendor publishes its own utilisation or gross margin. The Sacra/20VC figures are estimates or secondhand.
- Default values not documented: fal `keep_alive`, Cerebrium `cooldown`, Fireworks scale-down window.
- Not confirmed: whether Cloud Run bills GPU idle minutes before scale-down for non-min instances;
  Replicate's underlying GPU suppliers; who owns RunPod Secure Cloud DCs; the current RunPod active-worker
  discount (40% per an older blog).
- Lightning AI serverless billing was not researched in depth.
