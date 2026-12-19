package nebiusprov

import (
	"errors"
	"fmt"

	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/provider/scratch"
)

// Boot disk types a profile may name (ADR-150). A worker writes its weights and its image to
// the boot disk, so the disk's write bandwidth bounds a cold start: Network SSD gives
// 15 MiB/s per 32 GiB, while the NVMe-backed types give 82 MiB/s write and 110 MiB/s read per
// 93 GiB, up to 2 GiB/s.
const (
	DiskNetworkSSD    = "network_ssd"
	DiskNonReplicated = "network_ssd_non_replicated"
	DiskIOM3          = "network_ssd_io_m3"

	// nvmeDiskUnitGiB is the allocation unit of the NVMe-backed types; their size must be a
	// multiple of it.
	nvmeDiskUnitGiB = scratch.NebiusNVMeUnitGiB

	minBootDiskGiB = 20
	maxBootDiskGiB = 4096
)

var bootDiskTypes = map[string]compute.DiskSpec_DiskType{
	"":                compute.DiskSpec_NETWORK_SSD,
	DiskNetworkSSD:    compute.DiskSpec_NETWORK_SSD,
	DiskNonReplicated: compute.DiskSpec_NETWORK_SSD_NON_REPLICATED,
	DiskIOM3:          compute.DiskSpec_NETWORK_SSD_IO_M3,
}

func (p Profile) validateBootDisk() error {
	if p.DiskGiB < minBootDiskGiB || p.DiskGiB > maxBootDiskGiB {
		return errors.New("nebius profile: boot disk must be 20-4096 GiB")
	}
	if _, ok := bootDiskTypes[p.DiskType]; !ok {
		return fmt.Errorf("nebius profile: disk_type must be %s, %s or %s", DiskNetworkSSD, DiskNonReplicated, DiskIOM3)
	}
	if p.nvmeDisk() && p.DiskGiB%nvmeDiskUnitGiB != 0 {
		return fmt.Errorf("nebius profile: a %s boot disk must be a multiple of %d GiB", p.DiskType, nvmeDiskUnitGiB)
	}
	return p.validateScratch()
}

// validateScratch checks the profile's scratch capability (ADR-153). Nebius GPU presets have no
// local NVMe the launcher mounts, and disk_gib stays the floor, so only max_gib and
// target_fill_seconds may be set, and only on an NVMe-backed disk whose throughput scales with
// its size.
func (p Profile) validateScratch() error {
	c := p.Scratch
	if c == (scratch.Config{}) {
		return nil
	}
	if err := c.Validate(); err != nil {
		return fmt.Errorf("nebius profile: %w", err)
	}
	if c.LocalNVMeGiB != 0 || c.MinGiB != 0 {
		return errors.New("nebius profile: scratch takes max_gib and target_fill_seconds only; disk_gib is the floor")
	}
	if !p.nvmeDisk() {
		return fmt.Errorf("nebius profile: scratch sizing needs a %s or %s boot disk", DiskNonReplicated, DiskIOM3)
	}
	if c.MaxGiB != 0 && (c.MaxGiB < p.DiskGiB || c.MaxGiB > maxBootDiskGiB || c.MaxGiB%nvmeDiskUnitGiB != 0) {
		return fmt.Errorf("nebius profile: scratch max_gib must be a multiple of %d GiB between disk_gib and %d", nvmeDiskUnitGiB, maxBootDiskGiB)
	}
	return nil
}

// scratchTier is the profile's boot disk as a scratch tier. An NVMe-backed disk scales per
// 93 GiB unit from disk_gib up to the scratch cap (default 2,325 GiB, about 2 GiB/s); any
// other type stays exactly disk_gib, as before the scratch tier existed.
func (p Profile) scratchTier() scratch.Tier {
	if !p.nvmeDisk() {
		return scratch.Tier{MinGiB: p.DiskGiB, MaxGiB: p.DiskGiB, UnitGiB: 1}
	}
	tier := scratch.NebiusNVMeTier(p.DiskGiB, p.Scratch.MaxGiB)
	tier.TargetFillSeconds = p.Scratch.TargetFillSeconds
	return tier
}

// ScratchPlan is the boot disk a revision gets. A profile without a scratch block, starting a
// revision without a startup block, keeps exactly disk_gib, as before the scratch tier existed:
// growth is opt-in. Otherwise the disk is disk_gib unless the revision's bytes (weights and the
// startup cache limit from its spec, image estimated) or the fill-time target need more,
// rounded to whole units and capped. Once the controller passes the image's compressed size on
// the create request, it replaces the estimate (scratch.FromSpec).
func (p Profile) ScratchPlan(spec appspec.Spec) (scratch.Plan, error) {
	tier := p.scratchTier()
	if !p.growsBootDisk(spec) {
		tier.MaxGiB, tier.TargetFillSeconds = p.DiskGiB, 0
	}
	return scratch.ScratchPlan(tier, scratch.FromSpec(spec))
}

// growsBootDisk reports whether a start may get a boot disk larger than disk_gib: the profile
// declares scratch sizing, or the revision declares a startup cache that needs room.
func (p Profile) growsBootDisk(spec appspec.Spec) bool {
	return p.Scratch != (scratch.Config{}) || (spec.Startup != nil && spec.Startup.Cache != nil)
}

func (p Profile) nvmeDisk() bool { return p.DiskType == DiskNonReplicated || p.DiskType == DiskIOM3 }

// bootDiskSpec is the managed boot disk a worker VM is created with, sizeGiB large (the
// scratch plan's size). Network SSD disks are always encrypted; the NVMe-backed types are
// encrypted only on request, so a profile that names one asks for platform-managed encryption,
// keeping customer weights encrypted at rest.
func (p Profile) bootDiskSpec(sizeGiB int64) *compute.DiskSpec {
	spec := &compute.DiskSpec{
		Size:   &compute.DiskSpec_SizeGibibytes{SizeGibibytes: sizeGiB},
		Type:   bootDiskTypes[p.DiskType],
		Source: &compute.DiskSpec_SourceImageId{SourceImageId: p.ImageID},
	}
	if p.nvmeDisk() {
		spec.DiskEncryption = &compute.DiskEncryption{Type: compute.DiskEncryption_DISK_ENCRYPTION_MANAGED}
	}
	return spec
}
