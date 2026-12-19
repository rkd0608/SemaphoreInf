package ec2prov

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strconv"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/provider/scratch"
)

// Worker storage (ADR-153 scratch tier, report §11.3). Without a block-device mapping a worker
// gets the AMI's default root volume, and a gp3 volume without a throughput setting runs at its
// 125 MiB/s baseline: the disk bound that made a Nebius start take 19 minutes (ADR-150). Every
// worker therefore gets an explicit, encrypted gp3 root volume sized from the revision's bytes
// with provisioned throughput and IOPS, and a machine with enough NVMe instance store keeps its
// weights and startup caches there instead.
//
// gp3 limits (Amazon EBS User Guide, "General Purpose SSD volumes", read 2026-12-18): 3,000 IOPS
// and 125 MiB/s included; up to 80,000 IOPS at most 500 IOPS per GiB; up to 2,000 MiB/s at most
// 0.25 MiB/s per provisioned IOPS. The defaults stay inside the older 16,000 IOPS / 1,000 MiB/s
// limits so they are valid in every Region and on Outposts. Sizes stay within the long-standing
// 16 TiB gp3 maximum. An instance's own EBS bandwidth can be lower than the volume's (g5.xlarge:
// up to 3.5 Gbps, g6.xlarge: up to 5 Gbps), which is one more reason to prefer instance store.
const (
	gp3MinIOPS        = 3000
	gp3MaxIOPS        = 80000
	gp3MinMiBps       = 125
	gp3MaxMiBps       = 2000
	gp3IOPSPerGiB     = 500
	gp3MiBpsPerIOPS4  = 4 // throughput <= IOPS / 4 (0.25 MiB/s per IOPS)
	gp3MaxGiB         = 16384
	initMinMiBps      = 100
	initMaxMiBps      = 300
	defaultRootDevice = "/dev/xvda" // Amazon Linux 2023, the base of every worker image

	gpuRootMiBps  = 1000
	gpuRootIOPS   = 16000
	gpuRootMinGiB = 200 // the GPU image carries the driver stack and pre-pulled engine layers
	gpuRootMaxGiB = 4096
	cpuRootMiBps  = 250
	cpuRootIOPS   = 3000
	cpuRootMinGiB = 40
	cpuRootMaxGiB = 1024
)

// RootVolume tunes the worker's gp3 root volume. Zero fields take the GPU or CPU defaults.
type RootVolume struct {
	// Device is the AMI's root device name: /dev/xvda (Amazon Linux 2023) or /dev/sda1. A
	// mapping under any other name would add an empty volume instead of resizing the root.
	Device string `json:"device,omitempty"`
	// ThroughputMiBps is the provisioned throughput, 125-2000 MiB/s.
	ThroughputMiBps int64 `json:"throughput_mibps,omitempty"`
	// IOPS is the provisioned IOPS, 3000-80000, at least four per MiB/s of throughput.
	IOPS int64 `json:"iops,omitempty"`
	// InitializationMiBps, when set (100-300 MiB/s), asks EBS to hydrate the volume from the
	// AMI snapshot at that rate, so pre-pulled image layers read at full speed sooner instead of
	// being fetched from S3 on first access. It is billed per snapshot GiB and is off by default.
	InitializationMiBps int64 `json:"initialization_mibps,omitempty"`
}

func (p LaunchProfile) rootDevice() string {
	if p.RootVolume.Device != "" {
		return p.RootVolume.Device
	}
	return defaultRootDevice
}

func (p LaunchProfile) rootPerformance() (mibps, iops int64) {
	mibps, iops = cpuRootMiBps, cpuRootIOPS
	if p.GPU.Count > 0 {
		mibps, iops = gpuRootMiBps, gpuRootIOPS
	}
	if p.RootVolume.ThroughputMiBps != 0 {
		mibps = p.RootVolume.ThroughputMiBps
	}
	if p.RootVolume.IOPS != 0 {
		iops = p.RootVolume.IOPS
	}
	return mibps, iops
}

// scratchTier is the profile's storage as a scratch tier: its declared instance store, and a
// gp3 root volume between the floor (raised so the IOPS-per-GiB rule holds) and the cap.
func (p LaunchProfile) scratchTier() scratch.Tier {
	minGiB, maxGiB := int64(cpuRootMinGiB), int64(cpuRootMaxGiB)
	if p.GPU.Count > 0 {
		minGiB, maxGiB = gpuRootMinGiB, gpuRootMaxGiB
	}
	if p.Scratch.MinGiB != 0 {
		minGiB = p.Scratch.MinGiB
	}
	if p.Scratch.MaxGiB != 0 {
		maxGiB = p.Scratch.MaxGiB
	}
	mibps, iops := p.rootPerformance()
	minGiB = max(minGiB, (iops+gp3IOPSPerGiB-1)/gp3IOPSPerGiB)
	tier := scratch.GP3Tier(minGiB, maxGiB, mibps)
	tier.LocalNVMeGiB = p.Scratch.LocalNVMeGiB
	return tier
}

func (p LaunchProfile) validateStorage() error {
	switch p.RootVolume.Device {
	case "", "/dev/xvda", "/dev/sda1":
	default:
		return errors.New("EC2 root_volume device must be /dev/xvda or /dev/sda1")
	}
	mibps, iops := p.rootPerformance()
	if mibps < gp3MinMiBps || mibps > gp3MaxMiBps || iops < gp3MinIOPS || iops > gp3MaxIOPS || mibps*gp3MiBpsPerIOPS4 > iops {
		return errors.New("EC2 root_volume needs gp3 throughput 125-2000 MiB/s and IOPS 3000-80000, with at most 0.25 MiB/s per IOPS")
	}
	if r := p.RootVolume.InitializationMiBps; r != 0 && (r < initMinMiBps || r > initMaxMiBps) {
		return errors.New("EC2 root_volume initialization_mibps must be 100-300")
	}
	if err := p.Scratch.Validate(); err != nil {
		return err
	}
	if p.Scratch.TargetFillSeconds != 0 {
		return errors.New("EC2 scratch: gp3 throughput does not scale with size, so target_fill_seconds does not apply")
	}
	if p.Scratch.MaxGiB > gp3MaxGiB || p.Scratch.MinGiB > gp3MaxGiB {
		return errors.New("EC2 scratch: the root volume is at most 16384 GiB")
	}
	return p.scratchTier().Validate()
}

// StoragePlan is what one worker launch gets: where its weights land and its root volume.
type StoragePlan struct {
	// Scratch is where weights and startup caches land (local NVMe or the root volume).
	Scratch scratch.Plan
	// RootGiB, ThroughputMiBps and IOPS describe the gp3 root volume. With local NVMe it holds
	// only the OS and Docker (image layers and writable layers), so it is sized for those.
	RootGiB         int64
	ThroughputMiBps int64
	IOPS            int64
}

// LocalScratch reports whether the boot script must mount the instance store.
func (s StoragePlan) LocalScratch() bool { return s.Scratch.Kind == scratch.LocalNVMe }

// StoragePlan sizes a revision's storage from its spec (weights and reserved disk; image and
// startup cache estimated until the create request carries their sizes).
func (p LaunchProfile) StoragePlan(spec appspec.Spec) (StoragePlan, error) {
	tier, bytes := p.scratchTier(), scratch.FromSpec(spec)
	plan, err := scratch.ScratchPlan(tier, bytes)
	if err != nil {
		return StoragePlan{}, err
	}
	mibps, iops := p.rootPerformance()
	out := StoragePlan{Scratch: plan, RootGiB: plan.SizeGiB, ThroughputMiBps: mibps, IOPS: iops}
	if plan.Kind == scratch.LocalNVMe {
		root, err := scratch.NetworkPlan(tier, scratch.RevisionBytes{ImageCompressed: bytes.ImageCompressed, AppDisk: bytes.AppDisk})
		if err != nil {
			return StoragePlan{}, err
		}
		out.RootGiB = root.SizeGiB
	}
	return out, nil
}

// DeclaresStorage reports whether the profile opted into the ADR-153 root-volume mapping. It is
// opt-in because a mapped size below the AMI snapshot's size makes RunInstances refuse the
// launch, and an unencrypted snapshot copied with Encrypted=true may need KMS permissions the
// launcher role lacks; a profile declares root_volume or scratch only once both are checked.
func (p LaunchProfile) DeclaresStorage() bool {
	return p.RootVolume != (RootVolume{}) || p.Scratch != (scratch.Config{})
}

// setBlockDeviceMapping adds the root volume to a RunInstances form. Instance store needs no
// mapping: on Nitro instances NVMe instance store volumes are attached automatically and a
// mapping for them has no effect (EC2 User Guide, "Add instance store volumes").
func (p LaunchProfile) setBlockDeviceMapping(form url.Values, plan StoragePlan) {
	const prefix = "BlockDeviceMapping.1."
	form.Set(prefix+"DeviceName", p.rootDevice())
	form.Set(prefix+"Ebs.VolumeType", "gp3")
	form.Set(prefix+"Ebs.VolumeSize", strconv.FormatInt(plan.RootGiB, 10))
	form.Set(prefix+"Ebs.Iops", strconv.FormatInt(plan.IOPS, 10))
	form.Set(prefix+"Ebs.Throughput", strconv.FormatInt(plan.ThroughputMiBps, 10))
	form.Set(prefix+"Ebs.DeleteOnTermination", "true")
	form.Set(prefix+"Ebs.Encrypted", "true")
	if r := p.RootVolume.InitializationMiBps; r != 0 {
		form.Set(prefix+"Ebs.VolumeInitializationRate", strconv.FormatInt(r, 10))
	}
}

// logStoragePlan records the storage a launch gets. A plan that does not fit is a warning,
// not a refusal: its requirement includes estimated image and cache sizes.
func logStoragePlan(ctx context.Context, allocation string, plan StoragePlan) {
	attrs := []any{"allocation", allocation, "scratch", plan.Scratch.Kind, "scratch_gib", plan.Scratch.SizeGiB,
		"required_gib", plan.Scratch.RequiredGiB, "root_gib", plan.RootGiB, "root_mibps", plan.ThroughputMiBps, "root_iops", plan.IOPS}
	if !plan.Scratch.Fits {
		slog.WarnContext(ctx, "EC2 root volume is capped below the revision's estimated need", attrs...)
		return
	}
	slog.InfoContext(ctx, "EC2 storage plan", attrs...)
}

// instanceStoreSetup mounts the machine's NVMe instance store as the artifact root, striped
// with mdadm when there are several and mdadm is present. Instance store is blank at every
// boot, so it is formatted each time. Without a usable device the artifacts stay on the root
// volume, which is sized for them only when the plan chose it, so the worker logs the fallback.
// Docker's data root stays on the root volume, where the image's pre-pulled base layers are.
const instanceStoreSetup = `install -d -m 0700 /var/lib/semaphore/artifacts
scratch=''
for model in /sys/block/nvme*n1/device/model; do
  [ -r "$model" ] || continue
  case $(cat "$model") in *'Instance Storage'*) dev=${model%/device/model}; scratch="$scratch /dev/${dev##*/}" ;; esac
done
# shellcheck disable=SC2086 # device paths have no spaces; splitting is intended
set -- $scratch
if [ "$#" -gt 1 ] && command -v mdadm >/dev/null; then
  if mdadm --create /dev/md/semaphore-scratch --run --level=0 --raid-devices="$#" "$@"; then set -- /dev/md/semaphore-scratch; else set -- "$1"; fi
fi
if [ "$#" -ge 1 ] && mkfs.xfs -f -q "$1" && mount -o noatime "$1" /var/lib/semaphore/artifacts; then
  chmod 0700 /var/lib/semaphore/artifacts
else
  echo 'semaphore: no usable instance store; artifacts stay on the root volume' >&2
fi
`
