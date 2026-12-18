# 07 - Hyperscaler GPU facts for cold start and warm pool design

Research date: 2026-12-18. Web research only; no cloud resources or accounts were created.
Scope: AWS EC2, Google Cloud Compute Engine, Azure VMs, Oracle OCI, for H100/H200/B200 and the
L40S/L4/A10G inference tier, as they bear on Semafore's VM path (provision, boot, driver init,
image pull, weight download, engine start) and a warm host pool.

Marking:
- No mark = read on the official page (fetched in full or in the part quoted).
- **[snippet]** = seen only in search-result snippets or third-party pages, not on the official page.
- **[unverified]** = from general knowledge, not re-checked today.
- Source dates: AWS and GCP docs pages show no date, so they are "live docs, read 2026-12-18".
  Azure Learn pages carry an `updated_at`, quoted where used.

---

## Summary matrix (provider x 10 items)

| # | Item | AWS EC2 | Google Cloud | Azure | Oracle OCI |
|---|---|---|---|---|---|
| 1 | Smallest H100 / H200 unit | **H100: 1 GPU** `p5.4xlarge` (SXM, 132 SM). On-Demand/Spot/SP only in London, Mumbai, Jakarta, Tokyo, Sao Paulo; Capacity Blocks in US-East-1/2, US-West-2 and others. **H200: 8 only** (p5e/p5en) | **H100: 1 GPU** `a3-highgpu-1g` (SXM), but **1g/2g/4g are Spot or Flex-start only**. On-demand H100 starts at 8 GPUs. **H200: 8 only** (A3 Ultra, no unreserved on-demand) | **H100: 1 GPU** `NC40ads_H100_v5` = **H100 NVL 94 GB** (PCIe card, 132 SM [snippet]). ND H100 v5 (SXM) 8 only. **H200: 8 only** | **H100: 8 only** (`BM.GPU.H100.8`, bare metal). VM.GPU.H100.1 was announced in 2024 [snippet] but is **not on the current shapes page**. H200: 8 only (BM) |
| 2 | Local NVMe | p5.48x/p5e/p5en: 8 x 3.84 TB; p5.4x: 1 x 3.84 TB; p6-b200: 8 x 3.84 TB; g6e: 250 GB-7.6 TB; g5: 250 GB-7.6 TB. **Lost on stop.** No MB/s published | A3 High/Mega 8g: 16 x 375 GiB = 6,000 GiB (6,240 MiB/s read); A3 Ultra/A4: 32 disks = 12,000 GiB (12,480 MiB/s read); a3-highgpu-1g 750 GiB. **Discarded on stop** by default; preserve is Preview | ND H100 v5 and ND H200 v5: 8 NVMe, 28 TiB total + 1 TiB temp disk; NC40ads: 3,576 GiB temp disk. **Not kept on deallocate/hibernate** | BM.GPU.H100.8: 16 x 3.84 TB; H200/B200: 8 x 3.84 TB. Kept on stop, **and billing continues** |
| 3 | Network block storage | gp3: 80k IOPS / 2,000 MiB/s per volume; io2: 256k / 4,000 MiB/s. Instance EBS caps: p5.48x 80 Gbps, p5en 100 Gbps, p5.4x 10 Gbps | Hyperdisk Balanced 160k / 2,400 MiB/s; Extreme 350k / 5,000 MiB/s; Hyperdisk ML read-only multi-attach (up to 2,500 VMs) | Premium SSD v2: 80k / 2,000 MB/s per disk. **VM caps: ND H100 v5 and ND H200 v5 only 40,800 IOPS / 612 MBps uncached**; NC40ads 100k / 3,000 MBps | Per volume up to 300k IOPS / 2,680 MB/s (UHP 120 VPU). BM per-instance example 6 GB/s |
| 4 | Provisioning time | Generic VM p50 ~34 s (third-party, not GPU). No official GPU figure | Generic VM p50 ~100 s (third-party). GPU: anecdotes only | Generic VM p50 ~72-86 s (third-party). GPU: "2-4 min in constrained regions" [snippet, no method] | No public figure found |
| 5 | Custom image + own driver | Yes. Public NVIDIA driver, AWS S3 driver or DLAMI. Custom AMIs fine (Capacity Block docs mention custom AMI on P5 + EFA) | Yes. You install the driver yourself (script, startup script, COS extension), or use Google images | Yes, but Microsoft says only its documented install steps are supported. NVIDIA GPU Driver Extension exists. Gen2 VMs only | Yes. Oracle GPU images carry drivers; custom imports "often fail to boot on bare metal" (Oracle blog) [snippet] |
| 6 | Stop/start, hibernate | Stop = disk + EIP billing only; instance store wiped; new host; no capacity guarantee. **Hibernate: no P/G families**, RAM < 150 GiB | Stop = disks/IPs billed; restart only if zone has capacity or a reservation. **GPU VMs cannot be suspended** | Deallocate = disks/IPs only; temp/NVMe lost. Hibernate only NVv4 and NVadsA10 v5 (<= 112 GB RAM); no capacity guarantee | **Non-A10 GPU shapes keep billing when stopped** (GPUs and NVMe preserved). Must terminate to stop billing |
| 7 | Capacity models | On-Demand, Spot, Savings Plans, ODCR [unverified for P5], **Capacity Blocks** (1-64 instances, start up to 8 weeks ahead, no cancel, ends 11:30 UTC) | On-demand (8g only), Spot, **Flex-start / DWS (up to 7 days)**, reservations, **calendar mode (1-90 days)** [snippet], capacity blocks, CUDs. A3 Ultra/A4: no unreserved on-demand | Pay-as-you-go, Spot, Reserved Instances (no capacity guarantee). **On-demand capacity reservation does not support ND-series or NCads H100 v5** | On-demand, capacity reservations (billed from creation; unused at 85% [snippet]), preemptible (50% off, **no bare metal**) [snippet] |
| 8 | Billing granularity | Per second, 60 s minimum (Linux) | Per second, 1 min minimum | **Per minute**, rounded down [snippet] | Per second; **VM 1 min minimum, bare metal 1 hour minimum** [snippet] |
| 9 | Object store + egress | S3 up to 100 Gb/s per instance (CRT/Mountpoint). Internet egress $0.09/GB first 10 TB [snippet]; inter-region $0.01-0.02/GB [snippet] | GCS to Google services 200 Gbps per project per region default [snippet]. Egress $0.12/GiB 0-1 TiB (premium); NA-NA inter-region $0.02/GiB [snippet] | Blob account egress default 50 Gbps in many regions [snippet, inconsistent]. Egress $0.087/GB first 10 TB; NA inter-region $0.02/GB [snippet] | 10 TB/month egress free, then ~$0.0085/GB (2020 figure) [snippet] |
| 10 | Native fast-start | EBS fast snapshot restore; Provisioned Rate for Volume Initialization (100-300 MiB/s); ASG warm pools (Stopped/Hibernated); SageMaker Fast Model Loader; S3 CRT/Mountpoint | GKE image streaming; GKE secondary boot disks (cached pulls "a few seconds"); Hyperdisk ML; Anywhere Cache | ACR artifact streaming for AKS (Premium ACR; preview status unclear) | No GPU-specific fast-start feature found |

---

## Facts that matter most for cold start design

1. **Smallest H100 unit.** One GPU exists on AWS (`p5.4xlarge`, SXM), GCP (`a3-highgpu-1g`, SXM)
   and Azure (`NC40ads_H100_v5`, NVL). It does not exist on OCI today: OCI's H100 is bare metal,
   8 GPUs. But each single-GPU option comes with a catch:
   - AWS: On-Demand only outside the US. In the US it is Capacity Blocks only.
   - GCP: Spot or Flex-start only, with no on-demand.
   - Azure: it is the NVL part, and on-demand capacity reservations do not cover it.

   **H200 is 8-GPU only on every provider.** A design that assumes "1 H100 on demand, anywhere"
   holds only on AWS non-US regions and on Azure NC.
2. **Local NVMe is ephemeral on stop at AWS, GCP and Azure.** A stopped warm host keeps its boot
   or EBS disk and nothing else. Weights cached on local NVMe must be refetched after every
   stop/start. On OCI the NVMe survives a stop, but the instance keeps billing at the full GPU
   rate. So a "stopped warm pool" is a disk-only cache on three clouds, and on OCI it saves
   nothing.
3. **Stop/start billing.** AWS, GCP and Azure stop charging for compute when the VM is stopped or
   deallocated; you pay for disks and IPs. None of them guarantees capacity on restart unless you
   hold a reservation. GPU hibernation (keeping RAM) is not available for H100-class VMs on any of
   the four.
4. **Provisioning times are not published for GPU instances.** Third-party generic-VM medians are
   AWS ~34 s, Azure ~72-86 s and GCP ~100 s, measured from API call to reachable, in 2026. For GPU
   VMs, Modal (Dec 2025, clouds anonymised) reports 2-3 min boot on one hyperscaler and just under
   2 min on another, using its own image. Model-load and warmup time dominate after that: H Company
   on p5.48xlarge measured 6:45 to 14:56 cold-to-ready. Semafore must measure launch-to-ready per
   SKU itself.
5. **Driver control.** All four allow your own image with your own driver. Azure says unsupported
   install methods are unsupported. OCI bare-metal custom imports are fragile. 8-GPU HGX systems
   also need NVIDIA Fabric Manager that matches the driver version [unverified]. So the driver,
   Fabric Manager and container toolkit belong in the baked image, not in boot-time installs.
6. **Remote disk can be the bottleneck.** On Azure ND H100 v5 and ND H200 v5, uncached remote disk
   is capped at 612 MBps per VM, so a 140 GB checkpoint takes about 230 s. Load from local NVMe or
   Blob instead. On AWS, gp3 tops out at 2,000 MiB/s (about 70 s for 140 GB). An EBS volume
   restored from a snapshot is lazily loaded unless you use FSR or a provisioned initialization
   rate, and the rate is capped at 300 MiB/s (about 8 min for 140 GB).

---

## AWS EC2

### 1. Smallest unit, GPU variant
| Instance | GPUs | GPU | Local NVMe | EBS bw | Network |
|---|---|---|---|---|---|
| p5.4xlarge | 1 | H100 80 GB HBM3 | 1 x 3.84 TB | 10 Gbps | 100 Gbps EFA (no GPUDirect RDMA) |
| p5.48xlarge | 8 | H100 | 8 x 3.84 TB | 80 Gbps | 3,200 Gbps EFA |
| p5e.48xlarge | 8 | H200 141 GB | 8 x 3.84 TB | 80 Gbps | 3,200 Gbps |
| p5en.48xlarge | 8 | H200 | 8 x 3.84 TB | 100 Gbps | 3,200 Gbps |
| p6-b200.48xlarge | 8 | B200 (1,432 GB total) | 8 x 3.84 TB | 100 Gbps | 3.2 Tbps |
| p6-b300.48xlarge | 8 | B300 (2,144 GB total) | 8 x 3.84 TB | 100 Gbps | 6.4 Tbps |

- Sources: https://aws.amazon.com/ec2/instance-types/p5/ and https://aws.amazon.com/ec2/instance-types/p6/
  (live, read 2026-12-18). P5 is HGX H100 SXM, so 132 SMs [unverified on page; AWS page says "H100"].
- p5.4xlarge GA 2025-08-12. Capacity Blocks: US East (N. Virginia, Ohio), US West (Oregon),
  London, Mumbai, Sydney, Tokyo, Sao Paulo. **On-Demand, Spot, Savings Plans: London, Mumbai,
  Jakarta, Tokyo, Sao Paulo only.**
  https://aws.amazon.com/about-aws/whats-new/2025/08/amazon-p5-single-gpu-instances-now-available
- The Capacity Blocks doc (live) lists p5.4xlarge, p5/p5e/p5en.48xlarge, p6-b200, p6-b300 and
  p7-rubin.48xlarge (us-west-2).
- L40S: g6e.xlarge to g6e.16xlarge have 1 GPU with 250-1,900 GB NVMe; g6e.12x/24x have 4 GPUs and
  3,800 GB; g6e.48x has 8 GPUs and 7,600 GB. https://aws.amazon.com/ec2/instance-types/g6e/
- A10G: g5.xlarge to g5.16xlarge have 1 GPU with 250-1,900 GB NVMe; g5.48x has 8 GPUs and
  7,600 GB (2 x 3,800). https://aws.amazon.com/ec2/instance-types/g5/

### 2. Local NVMe
- Sizes are in the table above. AWS's product pages publish no sequential MB/s for P5 instance
  store.
- Lost on stop: the stop docs list "Data stored on the instance store volumes" under "Resources
  lost". https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/how-ec2-instance-stop-start-works.html

### 3. EBS
- gp3/gp3a: 80,000 IOPS and 2,000 MiB/s, 1 GiB-64 TiB. io2/io2a: 256,000 IOPS and 4,000 MiB/s.
  st1: 500 MiB/s. https://docs.aws.amazon.com/ebs/latest/userguide/ebs-volume-types.html (live).
  New since 2025: Adaptive Volumes (gp3a/io2a) bill only for used capacity and give more
  predictable initialization times.
- Instance-level EBS caps are in the table above. p5.4xlarge is only 10 Gbps, about 1.25 GB/s.
- Volumes restored from a snapshot load lazily from S3. Options to avoid that:
  - **Provisioned Rate for Volume Initialization**: 100-300 MiB/s, per-GiB fee, 5,000 MiB/s
    regional cumulative quota.
  - Fast snapshot restore: the volume is fully initialized at creation.

  https://docs.aws.amazon.com/ebs/latest/userguide/initalize-volume.html

### 4. Provisioning / boot time
- No AWS-published GPU launch-to-ready figure.
- Third-party continuous benchmark (posted 2026-04-19, testing since Jan 2026, 3 regions,
  instance types not stated): EC2 VM p50 ~34 s from API to reachable, 99.8% success.
  https://codango.com/we-ran-7600-cloud-provisioning-tests-across-aws-azure-and-gcp-heres-what-we-found/
- H Company (2026-07-08, p5.48xlarge, Kubernetes + vLLM): 6:45 (8B) to 14:56 (235B) cold-to-ready
  before warm-path optimization. Cold image pull added about 150 s. Provisioning and driver init
  were not broken out. https://hcompany.ai/booting-fast-and-slow
- AWS blog: Run:ai Model Streamer default settings took 80-460 s to load 60-200 GiB from S3 to GPU
  on p5.48xlarge [snippet].
  https://aws.amazon.com/blogs/containers/fast-model-loading-for-ai-inference-on-amazon-eks
- GPU Operator driver compile adds 2-3 min to node boot (TheNewStack) [snippet; the page returned
  403].

### 5. Images and drivers
- Three options: a public NVIDIA driver, an AWS-hosted driver, or an AWS AMI with the driver
  preinstalled (DLAMI). P5, P5e, P5en, P6 take Tesla drivers only.
  https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/install-nvidia-driver.html
- Custom AMIs are explicitly supported. The Capacity Blocks doc says: "For P5 instances using a
  custom AMI, ensure that you have the required software and configuration for EFA."
- Fabric Manager is needed on 8-GPU NVSwitch systems [unverified here].

### 6. Stop / start / hibernate
- Stopped: "You are not charged for usage or data transfer fees for a stopped instance. Charges are
  incurred to store Amazon EBS storage volumes."
- Starting: billed for at least 1 minute, then per second. "In most cases, the instance is
  migrated to a new underlying host computer."
- In a placement group, "the start fails if there isn't enough capacity".

  https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/how-ec2-instance-stop-start-works.html
- **Hibernation: no P or G families are in the supported list.** Linux RAM must be under 150 GiB.
  https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/hibernating-prerequisites.html
- ASG warm pools: instances can wait Stopped, Running or Hibernated. "With stopped instances, you
  pay only for the volumes that you use and the Elastic IP addresses." AWS also warns: "You could
  also experience cold starts if an Availability Zone is out of capacity."
  https://docs.aws.amazon.com/autoscaling/ec2/userguide/ec2-auto-scaling-warm-pools.html

### 7. Capacity
- **Capacity Blocks for ML:**
  - Up to 64 instances per block and 256 across blocks.
  - Start up to 8 weeks ahead; offerings can start in as soon as 30 minutes.
  - Blocks end at 11:30 UTC; termination begins at 11:00 UTC on the last day.
  - No cancellations; no placement groups; launches must target the reservation ID.
  - Does not count against On-Demand limits.

  https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/ec2-capacity-blocks.html
- On-demand H100/H200 quota approvals are reported to need support tickets, taking days to weeks
  [snippet, third-party].
- p5.48xlarge on-demand, Spot and ODCR support [unverified today].

### 8. Billing
- "By the hour or second (minimum of 60 seconds)". Per second for Linux, Windows, RHEL and Ubuntu
  Pro; SLES is billed by the hour. https://aws.amazon.com/ec2/pricing/on-demand/

### 9. Object storage and egress
- S3 to one instance: up to 100 Gb/s with parallel requests (the CRT is on by default on P4d/P5;
  Mountpoint uses it) [snippet of the AWS perf guide].
  https://docs.aws.amazon.com/AmazonS3/latest/userguide/optimizing-performance.html
- Internet egress [snippet, third-party]: 100 GB/month free, then $0.09/GB for the first 10 TB,
  $0.085/GB for the next 40 TB, $0.07/GB for the next 100 TB, $0.05/GB above 150 TB. The official
  page did not render the tiers.
- Inter-region: $0.01-0.02/GB depending on the Region pair [snippet].

### 10. Native fast-start
- EBS fast snapshot restore and Provisioned Rate for Volume Initialization (see item 3).
- ASG warm pools (see item 6).
- SageMaker Fast Model Loader (Dec 2024): streams weights from S3 to the accelerator; AWS claims
  "up to 15 times faster" [snippet].
  https://aws.amazon.com/blogs/machine-learning/introducing-fast-model-loader-in-sagemaker-inference-accelerate-autoscaling-for-your-large-language-models-llms-part-1

---

## Google Cloud (Compute Engine)

### 1. Smallest unit, GPU variant
| Machine | GPUs | GPU | Local SSD | Max net |
|---|---|---|---|---|
| a3-highgpu-1g / 2g / 4g / 8g | 1/2/4/8 | H100 80 GB SXM | 750 / 1,500 / 3,000 / 6,000 GiB | 25 / 50 / 100 / 1,000 Gbps |
| a3-megagpu-8g | 8 | H100 SXM | 6,000 GiB | 1,800 Gbps |
| a3-edgegpu-8g | 8 | H100 SXM | 6,000 GiB | 400 (800) Gbps |
| a3-ultragpu-8g | 8 | H200 141 GB | 12,000 GiB | 3,600 Gbps |
| a4-highgpu-8g | 8 | B200 | 12,000 GiB | 3,600 Gbps |
| G2 (L4) | 1/2/4/8 | L4 | up to 3,000 GiB | 100 Gbps |

- Sources: https://docs.cloud.google.com/compute/docs/accelerator-optimized-machines and
  https://docs.cloud.google.com/compute/docs/gpus (live, read 2026-12-18). The docs say A3 Mega,
  High and Edge use "NVIDIA H100 SXM GPUs", so 132 SMs.
- **a3-highgpu-1g, 2g and 4g "must" be created as Spot or Flex-start VMs.** "Unreserved on-demand
  capacity isn't available for A3 High machine types with fewer than eight GPUs."
- A3 Ultra and A4 can only be obtained by reserving capacity, Spot, Flex-start or a MIG resize
  request. Neither has unreserved on-demand.

### 2. Local SSD
- A3 High and Mega 8g auto-attach 16 disks: 6,000 GiB, 1.6M read IOPS, 6,240 MiB/s read,
  3,120 MiB/s write.
- A3 Ultra and A4 attach 32 disks: 12,000 GiB, 12,480 MiB/s read, 6,240 MiB/s write.
- G2 tops out at 8 disks: 3,000 GiB, 2,650 MiB/s read.
- A3, A4 and G2 are not Titanium SSD series.

  https://docs.cloud.google.com/compute/docs/disks/local-ssd
- Stop or suspend discards Local SSD data by default. Preserving it (`--discard-local-ssd=false`)
  is **Preview**, not available on Titanium SSD types, and the preserved data counts against
  persistent-disk quota. Stopping from the guest OS discards the data.
  https://docs.cloud.google.com/compute/docs/instances/stop-start-instance
- Host maintenance: A3 Ultra and A4 do "Stop and restart with Local SSD data persistence" with
  90-day notice. A3 High and Mega on-demand stop and restart with 7-day notice; with capacity
  blocks, Local SSD persists.

### 3. Block storage (Hyperdisk)
- Per-volume maximums:

  | Type | Max IOPS | Max throughput |
  |---|---|---|
  | Balanced | 160,000 | 2,400 MiB/s |
  | Extreme | 350,000 | 5,000 MiB/s |
  | Throughput | n/a | 2,400 MiB/s |
  | ML | n/a | read-only multi-attach to up to 2,500 instances |

- Hyperdisk ML: the limitations section says attach to at most 100 VMs every 30 s.
- Extreme on A3 needs at least 104 vCPUs, so it is not available on a3-highgpu-1g or 2g.
- A3 and A4 per-instance Hyperdisk caps were not listed on the page.

  https://docs.cloud.google.com/compute/docs/disks/hyperdisks

### 4. Provisioning time
- Third-party generic GCE VM p50 ~100 s, 98.5% success (2026; see the AWS section for source).
- GPU anecdotes, unverified and without method [snippet]:
  - "GCP A3 instances spun up in 45-90 seconds".
  - A Lambda review says "GCP A3 averaging 4 minutes 41 seconds".
- Google's driver script reboots the VM and "takes some time"; no duration is given.
  https://docs.cloud.google.com/compute/docs/gpus/install-drivers-gpu

### 5. Images and drivers
- Customers install drivers themselves: the Google install script, a startup-script install, or
  `cos-extensions install gpu` on Container-Optimized OS. They can also bake the driver into a
  custom image. https://docs.cloud.google.com/compute/docs/gpus/install-drivers-gpu
- Custom images are standard. A3, A3 Ultra and A4 do not support Windows.

### 6. Stop / suspend
- Stopped: "you continue to incur charges for any disks, disk snapshots, or external IP
  addresses". Restart works "only if the zone has sufficient available resources or if you have
  reserved capacity in that zone."
- Uptime billing ends at STOPPING (pricing page).

  https://docs.cloud.google.com/compute/docs/instances/stop-start-instance and
  https://cloud.google.com/compute/vm-instance-pricing
- **Suspend is not supported for "Instances that have GPUs or TPUs attached"** or for instances
  with more than 208 GB of memory. https://docs.cloud.google.com/compute/docs/instances/suspend-resume-instance

### 7. Capacity
- Options: on-demand (8g only for H100), Spot (up to 91% off), Flex-start, reservations, future
  reservations (calendar mode and capacity blocks), resource-based CUDs.
- **Flex-start (DWS):** runs up to 7 days, then stops or deletes per the termination action.
  Requests queue until capacity appears in your window [snippet].
  https://docs.cloud.google.com/compute/docs/instances/about-flex-start-vms
- **Calendar mode** [snippet]:
  - 1-90 day reservations; availability visible up to 60 days ahead for GPUs.
  - Approval within a minute.
  - Start must be at least 87 h after the request (from the Japanese page; not confirmed in
    English).

  https://cloud.google.com/compute/docs/instances/future-reservations-calendar-mode-overview
- "Reserved resources are billed at standard rates, whether they are started or not" (pricing
  page).

### 8. Billing
- "All vCPUs, GPUs, and GB of memory are charged a minimum of 1 minute ... After 1 minute,
  instances are charged in 1 second increments." https://cloud.google.com/compute/gpus-pricing

### 9. Object storage and egress
- Cloud Storage to Google services (Compute Engine): 200 Gbps per project per region by default,
  and 50 Gbps from multi-region buckets [snippet, community post]. Quota can be raised.
  https://docs.cloud.google.com/storage/docs/bandwidth-usage
- Premium Tier internet egress [snippet; Feb 2024 announcement]: $0.12/GiB for 0-1 TiB,
  $0.11 for 1-10 TiB, $0.085 above 10 TiB. North America to North America inter-region:
  $0.02/GiB. https://cloud.google.com/vpc/pricing-announce

### 10. Native fast-start
- GKE image streaming.
- GKE secondary boot disks: preload container images or data. "No more than a few seconds,
  regardless of image size" for cached pulls on Standard; the example pull took 0.88 s. The disk
  image cannot be updated on existing nodes.
  https://docs.cloud.google.com/kubernetes-engine/docs/how-to/data-container-image-preloading
- Hyperdisk ML for shared read-only weights.
- Anywhere Cache for GCS.

---

## Azure

### 1. Smallest unit, GPU variant
| Size | GPUs | GPU | Temp/NVMe | Remote disk (uncached) | Network |
|---|---|---|---|---|---|
| Standard_NC40ads_H100_v5 | 1 | H100 NVL 94 GB (PCIe card) | 1 x 3,576 GiB temp | 100,000 IOPS / 3,000 MBps | 40 Gbps |
| Standard_NC80adis_H100_v5 | 2 | H100 NVL | 1 x 7,152 GiB | 240,000 / 7,000 MBps | 80 Gbps |
| Standard_ND96isr_H100_v5 | 8 | H100 80 GB (SXM, NVLink 4) | 1,024 GiB temp + 8 NVMe = 28 TiB | **40,800 / 612 MBps** | 80 Gbps + 8 x 400 Gb IB |
| Standard_ND96isr_H200_v5 | 8 | H200 141 GB | 1,024 GiB temp + 8 NVMe = 28 TiB | **40,800 / 612 MBps** | 80 Gbps + 8 x 400 Gb IB |

- Sources:
  - NC H100 v5: https://learn.microsoft.com/en-us/azure/virtual-machines/sizes/gpu-accelerated/ncadsh100v5-series (updated_at 2026-07-28)
  - ND H100 v5: https://learn.microsoft.com/azure/virtual-machines/sizes/gpu-accelerated/ndh100v5-series (updated_at 2026-09-27)
  - ND H200 v5: https://learn.microsoft.com/en-us/azure/virtual-machines/sizes/gpu-accelerated/nd-h200-v5-series (updated_at 2026-11-20)
- H100 NVL has 132 SMs, the same as SXM; PCIe H100 has 114 [snippet; secondary sources]. Note
  Modal measured NVL against SXM on matmul: "405 vs. 678 TF/s (-40.3%)" (it did not name the
  clouds). https://modal.com/blog/gpu-health
- All three series: Gen2 only, no live migration, ephemeral OS disk supported.

### 2. Local NVMe / temp
- Sizes are in the table above. Temp and NVMe disks are not persistent. Hibernation does not keep
  temp disk data ("Data in the temporary disk isn't persisted").
  https://learn.microsoft.com/en-us/azure/virtual-machines/hibernate-resume

### 3. Managed disks
- Premium SSD v2: up to 80,000 IOPS and 2,000 MB/s, 1 GiB-64 TiB. 3,000 IOPS and 125 MB/s
  baseline are free. Cannot be an OS disk or go into Compute Gallery.
- Ultra Disk: up to 400,000 IOPS and 10,000 MB/s; data disks only, created empty.
- Premium SSD P80: 20,000 IOPS, 900 MB/s.

  https://learn.microsoft.com/en-us/azure/virtual-machines/disks-types (updated_at 2026-11-20)
- **The VM cap dominates on ND: 612 MBps uncached.** Load weights from NVMe or Blob, not from a
  managed disk.

### 4. Provisioning time
- Third-party generic Azure VM p50 ~72-86 s, 99.7% success (2026; see above).
- "Azure ND H100 v5 took 2-4 minutes in constrained regions" [snippet, no method].

### 5. Images and drivers
- There is an NVIDIA GPU Driver Extension, and manual CUDA install is documented for NCads H100
  v5. But Microsoft warns: "Installing NVIDIA drivers by using methods other than those outlined
  in this article might result in failure ... Microsoft and NVIDIA don't support this
  installation."
  https://learn.microsoft.com/en-us/azure/virtual-machines/linux/n-series-driver-setup (updated_at 2026-11-30)
- NCads H100 v5 "requires the use of Generation 2 VMs and marketplace images" [snippet]. Custom
  Compute Gallery images built from marketplace bases are the normal route [unverified].

### 6. Stop / deallocate / hibernate
- "Stopped (Allocated)" is billed. "Deallocated" is not billed, but disks and networking still
  are. https://learn.microsoft.com/en-us/azure/virtual-machines/states-billing (updated_at 2026-06-24)
- Hibernation is supported only on NVv4 and NVadsA10 v5 among GPU series (up to 112 GB RAM), not
  on NC/ND H100. "There's no capacity guarantee", and capacity reservations do not cover
  hibernated VMs. https://learn.microsoft.com/en-us/azure/virtual-machines/hibernate-resume (updated_at 2025-10-27)

### 7. Capacity
- On-demand capacity reservation: no term, billed at the VM rate whether used or not.
  **"Support for other VM series isn't currently available: ND-series, NCads H100 v5-series"**.
  Not available for Spot.
  https://learn.microsoft.com/en-us/azure/virtual-machines/capacity-reservation-overview (updated_at 2026-11-23)
- Reserved Instances give a billing discount only: "don't guarantee capacity".
- So for H100/H200 on Azure there is no self-serve capacity guarantee. That is an account-team
  matter [inference].

### 8. Billing
- Per minute, rounded down to whole minutes [snippet; Azure pricing pages and blog].
  https://azure.microsoft.com/en-us/pricing/details/virtual-machines/linux/

### 9. Object storage and egress
- Standard GPv2 / Blob account egress: 50 Gbps default in many regions; higher on request
  [snippet, figures inconsistent].
  https://learn.microsoft.com/en-us/azure/storage/common/scalability-targets-standard-account
- Internet egress from North America or Europe [snippet]: first 100 GB free, then $0.087/GB for
  the next 10 TB, then $0.083, $0.07, $0.05. Inter-region within North America $0.02/GB;
  intercontinental $0.05/GB. https://azure.microsoft.com/en-us/pricing/details/bandwidth/

### 10. Native fast-start
- ACR artifact streaming on AKS: streams only the layers needed at start. Needs Premium ACR and
  Ubuntu 22.04/20.04 or Azure Linux node pools. Preview vs GA status is unclear [snippet].
  https://learn.microsoft.com/azure/aks/artifact-streaming

---

## Oracle OCI

### 1. Smallest unit
| Shape | GPUs | Local NVMe | Network |
|---|---|---|---|
| BM.GPU.H100.8 | 8 x H100 80 GB | 16 x 3.84 TB | 1 x 100 Gbps + 8 x 2 x 200 Gbps RDMA |
| BM.GPU.H200.8 | 8 x H200 141 GB | 8 x 3.84 TB | 1 x 200 Gbps + 8 x 400 Gbps RDMA |
| BM.GPU.B200.8 | 8 x B200 180 GB | 8 x 3.84 TB | 2 x 200 Gbps + 8 x 400 Gbps RDMA |
| BM.GPU.L40S.4 | 4 x L40S 48 GB | 2 x 3.84 TB | 1 x 200 Gbps + 800 Gbps RDMA |
| VM.GPU.A10.1 / .2 | 1 / 2 x A10 24 GB | block only | 24 / 48 Gbps |

- Source: https://docs.oracle.com/en-us/iaas/Content/Compute/References/computeshapes.htm (live,
  read 2026-12-18). The VM GPU shapes listed there are VM.GPU2, VM.GPU3 and VM.GPU.A10 only.
- VM.GPU.H100.1 (1 x H100, 2 x 3.84 TB NVMe) was announced as "coming soon" in 2024 [snippet]. It
  is **not on the current shapes page**, so treat it as unavailable. VM.GPU.L40S.x exists only in
  Compute Cloud@Customer [snippet].

### 2. Local NVMe
- Sizes are in the table above. NVMe is "preserved" across stop, which is why billing continues
  (item 6). No published throughput was found.

### 3. Block volumes
- Per-volume performance by level:

  | Level | Max IOPS | Max MB/s |
  |---|---|---|
  | Balanced (default) | 25,000 | 480 |
  | Higher Performance | 50,000 | 680 |
  | Ultra High Performance (120 VPU/GB) | 300,000 | 2,680 |

- UHP needs multipath attachments.
- Per-instance example: BM.GPU.A10.4 allows 1.3M IOPS and 6 GB/s. VMs get 120 MB/s per Gbps of
  NIC bandwidth, up to 4,000 MB/s.

  https://docs.oracle.com/en-us/iaas/Content/Block/Concepts/blockvolumeperformance.htm

### 4. Provisioning time
- No public figure found for BM.GPU.H100.8. Bare-metal boot is generally slower than VM boot
  [unverified]. Measure it.

### 5. Images and drivers
- Oracle's GPU node images ship with the NVIDIA driver, container toolkit and MOFED preinstalled.
  Custom images are allowed, but an Oracle blog says imported images "often fail to boot on bare
  metal" (iSCSI boot and cloud-init are the usual fixes) [snippet].
  https://blogs.oracle.com/cloud-infrastructure/enabling-external-custom-images-virtual-and-bare-metal

### 6. Stop / start
- "For all other GPU shapes [other than VM.GPU.A10], billing continues for stopped instances
  because GPU resources are preserved." Dense I/O, HPC and bare-metal Optimized shapes also keep
  billing because NVMe is preserved. To stop billing you must terminate.
  https://docs.oracle.com/en-us/iaas/Content/Compute/Tasks/resource-billing-stopped-instances.htm
- So **stop/start gives no saving on OCI H100/H200**. A warm host on OCI is a running host.

### 7. Capacity [snippet]
- Capacity reservations are billed from creation; unused reserved capacity is priced at 85% of
  the instance rate.
- Preemptible instances are 50% off, but do not support bare metal and cannot be combined with
  reservations. So there is no preemptible H100 on OCI.

  https://docs.oracle.com/en-us/iaas/Content/Compute/Tasks/reserve-capacity.htm and
  https://docs.oracle.com/iaas/Content/Compute/Concepts/preemptible.htm

### 8. Billing [snippet]
- Per second since April 2020. VMs (including GPU VMs) have a 1-minute minimum; **bare metal has
  a 1-hour minimum**.
  https://blogs.oracle.com/cloud-infrastructure/post/announcing-per-second-billing-for-compute-and-autonomous-database

### 9. Egress [snippet]
- First 10 TB/month of internet egress free, then about $0.0085/GB (2020 Oracle deck; check the
  current price list). Intra-region transfer is free.
  https://www.oracle.com/cloud/networking/virtual-cloud-network/pricing/ (403 to fetcher)

### 10. Native fast-start
- No GPU-specific fast-start or image-streaming feature found.

---

## Arithmetic for weight loading (illustrative, 140 GB checkpoint)

| Path | Rate | Time |
|---|---|---|
| AWS gp3 at max | 2,000 MiB/s | ~67 s |
| AWS snapshot volume with provisioned init | 300 MiB/s | ~7.4 min |
| AWS p5.4xlarge instance EBS cap | 10 Gbps (~1.25 GB/s) | ~112 s |
| S3 to p5.48xlarge, ideal | 100 Gb/s (~12.5 GB/s) | ~11 s |
| H Company measured S3 FUSE on p5 (397B FP8) | measured | 593 s |
| GCP A3 8g local SSD | 6,240 MiB/s read | ~21 s |
| Azure ND H100 v5 remote disk | 612 MBps | ~229 s |
| OCI UHP block volume at max | 2,680 MB/s | ~52 s |

These are pure rate arithmetic. Real loads add parsing, CUDA context creation and warmup:
H Company saw DeepGEMM JIT take up to 58% of its boot timeline.

## Open items (measure, do not assume)
1. Launch-to-SSH and launch-to-`nvidia-smi` for p5.4xlarge, p5.48xlarge, a3-highgpu-1g/8g,
   NC40ads_H100_v5, ND96isr_H100_v5 and BM.GPU.H100.8, including Fabric Manager start on the
   8-GPU parts.
2. Real stop-to-start time and capacity-error rate for a stopped GPU warm pool on AWS, GCP and
   Azure. Capacity on restart is not guaranteed anywhere.
3. Whether GCP's Preview Local SSD preserve-on-stop works on A3 High (not Titanium, so not
   excluded) and what it costs.
4. Azure H100 capacity guarantees, given that ODCR does not support ND or NCads H100 v5.
5. Current egress tiers from the official pricing pages; most egress numbers above are snippets.
