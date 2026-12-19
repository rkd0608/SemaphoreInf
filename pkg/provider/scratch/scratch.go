// Package scratch plans a worker's scratch tier (ADR-153 "Scratch tier", report §11.3–11.4):
// the disk a revision's weights, image layers and startup cache land on during a cold start.
//
// The rule is "use the fastest scratch the machine has": local NVMe (instance store) when the
// machine has enough of it, otherwise a network disk sized from the revision's bytes. A network
// disk whose throughput scales with its size (Nebius NVMe-backed disks, per 93 GiB unit) is
// rounded up to whole units between a floor and a cap; one with provisioned throughput (EC2 gp3)
// is sized in GiB. Everything here is a pure function of the provider profile's tier and the
// revision's bytes, so it is table-tested offline and adapters only translate the plan into
// their own API fields.
package scratch

import (
	"errors"
	"fmt"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// GiB and MiB are binary units; provider sizes and throughputs are quoted in them.
const (
	GiB int64 = 1 << 30
	MiB int64 = 1 << 20
)

// Kind is the scratch medium a plan selects.
type Kind string

const (
	// LocalNVMe is the machine's own NVMe (instance store): fastest, wiped when the VM stops.
	LocalNVMe Kind = "local_nvme"
	// NetworkDisk is a network block device (Nebius boot disk, EC2 gp3 root volume).
	NetworkDisk Kind = "network_disk"
)

// Estimates used where the platform does not yet know a revision's bytes at launch time. The
// GPU image estimate covers the measured vLLM cu129 catalog image (~11.5 GB compressed,
// ADR-150) with margin. A startup cache is counted only for a revision that declares one, at
// its declared limit (appspec StartupCache.Limit).
const (
	DefaultGPUImageCompressedBytes = 16 * GiB
	DefaultCPUImageCompressedBytes = 2 * GiB
)

// Sizing factors. A pulled image holds its compressed blobs while it unpacks to roughly twice
// their size, so 3x covers the peak. A startup cache can exist three times at once: the fetched
// archive, the restored writable copy, and the archive a capture writes. Each is bounded by the
// cache's limit (the archive is compressed, so never much larger than its content). The reserve
// is the OS, Docker's own state and logs. Headroom keeps the disk below the fill level where
// filesystems and Docker slow down.
const (
	ImageExpansion     = 3
	StartupCacheCopies = 3
	SystemReserveGiB   = 30
	HeadroomPercent    = 25
	// MaxTargetFillSeconds bounds a tier's optional fill-time target.
	MaxTargetFillSeconds = 3600
	// maxRevisionBytes bounds each input so the arithmetic cannot overflow (1 PiB).
	maxRevisionBytes int64 = 1 << 50
)

// RevisionBytes are the bytes one replica start writes to scratch.
type RevisionBytes struct {
	// Weights is the verified artifact bundle (appspec.ArtifactManifest), written once.
	Weights int64
	// ImageCompressed is the compressed size of the app image's layers.
	ImageCompressed int64
	// StartupCache is the startup cache's limit (ADR-153); 0 for a revision without one.
	StartupCache int64
	// AppDisk is the writable disk the app reserves (appspec.Resources.DiskBytes).
	AppDisk int64
}

// Estimate fills the image size the platform does not know at launch with the defaults above.
func Estimate(weights int64, gpu bool) RevisionBytes {
	if !gpu {
		return RevisionBytes{Weights: weights, ImageCompressed: DefaultCPUImageCompressedBytes}
	}
	return RevisionBytes{Weights: weights, ImageCompressed: DefaultGPUImageCompressedBytes}
}

// FromSpec reads what a parsed app spec declares (artifact sizes, reserved disk and the startup
// cache's limit) and estimates the image size, which is not on the spec.
func FromSpec(spec appspec.Spec) RevisionBytes {
	var weights int64
	if spec.Artifacts != nil {
		for _, f := range spec.Artifacts.Files {
			weights += f.Size
		}
	}
	b := Estimate(weights, spec.GPU.Count > 0)
	if spec.Resources != nil {
		b.AppDisk = spec.Resources.DiskBytes
	}
	if spec.Startup != nil && spec.Startup.Cache != nil {
		b.StartupCache = spec.Startup.Cache.Limit()
	}
	return b
}

// Validate refuses negative or absurd sizes.
func (b RevisionBytes) Validate() error {
	for _, v := range []int64{b.Weights, b.ImageCompressed, b.StartupCache, b.AppDisk} {
		if v < 0 || v > maxRevisionBytes {
			return errors.New("scratch: revision bytes must be 0-1 PiB each")
		}
	}
	return nil
}

// RequiredGiB is the capacity a start needs, with headroom, rounded up to whole GiB.
func (b RevisionBytes) RequiredGiB() int64 {
	raw := b.Weights + b.ImageCompressed*ImageExpansion + b.StartupCache*StartupCacheCopies + b.AppDisk +
		SystemReserveGiB*GiB
	return ceilDiv(raw*(100+HeadroomPercent), 100*GiB)
}

// FetchBytes is what a cold start downloads and writes: weights, compressed layers and cache.
func (b RevisionBytes) FetchBytes() int64 { return b.Weights + b.ImageCompressed + b.StartupCache }

// Tier is a provider profile's scratch capability: what local NVMe the machine has and how
// its network disk scales. Adapters build it from provider facts and the profile's Config.
type Tier struct {
	// LocalNVMeGiB is the machine's local NVMe capacity usable as scratch; 0 means none.
	LocalNVMeGiB int64 `json:"local_nvme_gib,omitempty"`
	// LocalNVMeMiBps, when known, is that NVMe's sequential throughput.
	LocalNVMeMiBps int64 `json:"local_nvme_mibps,omitempty"`
	// MinGiB and MaxGiB bound the network disk; both are multiples of UnitGiB.
	MinGiB int64 `json:"min_gib"`
	MaxGiB int64 `json:"max_gib"`
	// UnitGiB is the network disk's allocation unit (Nebius NVMe-backed: 93; gp3: 1).
	UnitGiB int64 `json:"unit_gib"`
	// ReadMiBpsPerUnit and WriteMiBpsPerUnit describe a disk whose throughput scales with
	// size; FixedMiBps one whose throughput is provisioned. Set one model, not both.
	ReadMiBpsPerUnit  int64 `json:"read_mibps_per_unit,omitempty"`
	WriteMiBpsPerUnit int64 `json:"write_mibps_per_unit,omitempty"`
	FixedMiBps        int64 `json:"fixed_mibps,omitempty"`
	// MaxMiBps caps a scaling disk's throughput (Nebius: about 2 GiB/s); 0 means no cap.
	MaxMiBps int64 `json:"max_mibps,omitempty"`
	// TargetFillSeconds, when set on a scaling disk, grows the disk until writing the
	// revision's fetched bytes takes at most this long, within MaxGiB. It trades disk cost
	// for cold-start time and is off by default.
	TargetFillSeconds int64 `json:"target_fill_seconds,omitempty"`
}

// Validate checks the tier is internally consistent.
func (t Tier) Validate() error {
	switch {
	case t.UnitGiB < 1:
		return errors.New("scratch: unit_gib must be at least 1")
	case t.MinGiB < 1 || t.MaxGiB < t.MinGiB:
		return errors.New("scratch: network disk needs 1 <= min_gib <= max_gib")
	case t.MinGiB%t.UnitGiB != 0 || t.MaxGiB%t.UnitGiB != 0:
		return fmt.Errorf("scratch: min_gib and max_gib must be multiples of %d GiB", t.UnitGiB)
	case t.ReadMiBpsPerUnit < 0 || t.WriteMiBpsPerUnit < 0 || t.FixedMiBps < 0 || t.MaxMiBps < 0:
		return errors.New("scratch: throughputs must not be negative")
	case t.FixedMiBps > 0 && (t.ReadMiBpsPerUnit > 0 || t.WriteMiBpsPerUnit > 0):
		return errors.New("scratch: a disk has either fixed or per-unit throughput, not both")
	case t.LocalNVMeGiB < 0 || t.LocalNVMeMiBps < 0:
		return errors.New("scratch: local NVMe capacity and throughput must not be negative")
	case t.TargetFillSeconds < 0 || t.TargetFillSeconds > MaxTargetFillSeconds:
		return fmt.Errorf("scratch: target_fill_seconds must be 0-%d", MaxTargetFillSeconds)
	case t.TargetFillSeconds > 0 && t.WriteMiBpsPerUnit == 0:
		return errors.New("scratch: a fill-time target needs a disk whose write throughput scales with size")
	}
	return nil
}

// Plan is the scratch a start gets.
type Plan struct {
	Kind Kind `json:"kind"`
	// SizeGiB is the scratch capacity: the local NVMe used, or the network disk to create.
	SizeGiB int64 `json:"size_gib"`
	// RequiredGiB is what the revision needs with headroom.
	RequiredGiB int64 `json:"required_gib"`
	// ReadMiBps and WriteMiBps are the expected sequential throughputs; 0 means unknown.
	ReadMiBps  int64 `json:"read_mibps"`
	WriteMiBps int64 `json:"write_mibps"`
	// ThroughputMiBps is the slower of the two, which bounds a download-then-load start.
	ThroughputMiBps int64 `json:"throughput_mibps"`
	// Fits is false when the cap left less than RequiredGiB. The plan is still the largest
	// allowed disk: the requirement includes estimates, so adapters warn rather than refuse.
	Fits bool `json:"fits"`
}

// ScratchPlan picks local NVMe when the machine has enough for the revision, else the network
// disk NetworkPlan sizes.
func ScratchPlan(t Tier, b RevisionBytes) (Plan, error) {
	if err := t.Validate(); err != nil {
		return Plan{}, err
	}
	if err := b.Validate(); err != nil {
		return Plan{}, err
	}
	required := b.RequiredGiB()
	if t.LocalNVMeGiB > 0 && t.LocalNVMeGiB >= required {
		return Plan{Kind: LocalNVMe, SizeGiB: t.LocalNVMeGiB, RequiredGiB: required,
			ReadMiBps: t.LocalNVMeMiBps, WriteMiBps: t.LocalNVMeMiBps, ThroughputMiBps: t.LocalNVMeMiBps, Fits: true}, nil
	}
	return NetworkPlan(t, b)
}

// NetworkPlan sizes the network disk alone, ignoring any local NVMe: the revision's required
// capacity (or the fill-time target's size, if larger), at least MinGiB, rounded up to whole
// units and capped at MaxGiB.
func NetworkPlan(t Tier, b RevisionBytes) (Plan, error) {
	if err := t.Validate(); err != nil {
		return Plan{}, err
	}
	if err := b.Validate(); err != nil {
		return Plan{}, err
	}
	required := b.RequiredGiB()
	size := max(required, t.MinGiB)
	if t.TargetFillSeconds > 0 {
		writeMiBps := ceilDiv(ceilDiv(b.FetchBytes(), MiB), t.TargetFillSeconds)
		size = max(size, ceilDiv(writeMiBps, t.WriteMiBpsPerUnit)*t.UnitGiB)
	}
	size = min(ceilDiv(size, t.UnitGiB)*t.UnitGiB, t.MaxGiB)
	p := Plan{Kind: NetworkDisk, SizeGiB: size, RequiredGiB: required, Fits: size >= required}
	if t.FixedMiBps > 0 {
		p.ReadMiBps, p.WriteMiBps = t.FixedMiBps, t.FixedMiBps
	} else {
		units := size / t.UnitGiB
		p.ReadMiBps, p.WriteMiBps = capped(units*t.ReadMiBpsPerUnit, t.MaxMiBps), capped(units*t.WriteMiBpsPerUnit, t.MaxMiBps)
	}
	p.ThroughputMiBps = min(p.ReadMiBps, p.WriteMiBps)
	return p, nil
}

// Config is the scratch capability a provider profile declares (JSON "scratch"). Each adapter
// documents which fields it honours and combines them with its provider's disk facts.
type Config struct {
	// LocalNVMeGiB is the instance store the profile's machine type has (0: none).
	LocalNVMeGiB int64 `json:"local_nvme_gib,omitempty"`
	// MinGiB and MaxGiB override the adapter's network disk floor and cap (0: default).
	MinGiB int64 `json:"min_gib,omitempty"`
	MaxGiB int64 `json:"max_gib,omitempty"`
	// TargetFillSeconds turns on fill-time sizing for scaling disks (see Tier).
	TargetFillSeconds int64 `json:"target_fill_seconds,omitempty"`
}

// Validate checks the fields' own ranges; adapters add provider limits.
func (c Config) Validate() error {
	switch {
	case c.LocalNVMeGiB < 0 || c.LocalNVMeGiB > maxRevisionBytes/GiB:
		return errors.New("scratch: local_nvme_gib must be 0-1048576")
	case c.MinGiB < 0 || c.MaxGiB < 0 || (c.MaxGiB > 0 && c.MaxGiB < c.MinGiB):
		return errors.New("scratch: min_gib and max_gib must be non-negative with min_gib <= max_gib")
	case c.TargetFillSeconds < 0 || c.TargetFillSeconds > MaxTargetFillSeconds:
		return fmt.Errorf("scratch: target_fill_seconds must be 0-%d", MaxTargetFillSeconds)
	}
	return nil
}

// Nebius NVMe-backed disks (network_ssd_non_replicated, network_ssd_io_m3) are allocated in
// 93 GiB units, each giving about 110 MiB/s read and 82 MiB/s write, up to about 2 GiB/s near
// 25 units (2,325 GiB). Linear scaling past 5 units (465 GiB, the size measured in ADR-150) is
// Nebius's published model and has not been measured by us.
const (
	NebiusNVMeUnitGiB       = 93
	NebiusNVMeReadMiBps     = 110
	NebiusNVMeWriteMiBps    = 82
	NebiusNVMeMaxMiBps      = 2048
	NebiusNVMeDefaultMaxGiB = 25 * NebiusNVMeUnitGiB
)

// NebiusNVMeTier is a Nebius NVMe-backed boot disk between minGiB and maxGiB (0: the larger
// of minGiB and 2,325 GiB). Both must be multiples of 93 GiB.
func NebiusNVMeTier(minGiB, maxGiB int64) Tier {
	if maxGiB == 0 {
		maxGiB = max(minGiB, NebiusNVMeDefaultMaxGiB)
	}
	return Tier{MinGiB: minGiB, MaxGiB: maxGiB, UnitGiB: NebiusNVMeUnitGiB,
		ReadMiBpsPerUnit: NebiusNVMeReadMiBps, WriteMiBpsPerUnit: NebiusNVMeWriteMiBps, MaxMiBps: NebiusNVMeMaxMiBps}
}

// GP3Tier is an EC2 gp3 volume between minGiB and maxGiB with provisioned throughput.
func GP3Tier(minGiB, maxGiB, throughputMiBps int64) Tier {
	return Tier{MinGiB: minGiB, MaxGiB: maxGiB, UnitGiB: 1, FixedMiBps: throughputMiBps}
}

func ceilDiv(a, b int64) int64 {
	if a <= 0 {
		return 0
	}
	return (a + b - 1) / b
}

func capped(v, limit int64) int64 {
	if limit > 0 {
		return min(v, limit)
	}
	return v
}
