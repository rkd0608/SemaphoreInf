package nebiusprov

import (
	"errors"
	"fmt"

	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"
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
	nvmeDiskUnitGiB = 93
)

var bootDiskTypes = map[string]compute.DiskSpec_DiskType{
	"":                compute.DiskSpec_NETWORK_SSD,
	DiskNetworkSSD:    compute.DiskSpec_NETWORK_SSD,
	DiskNonReplicated: compute.DiskSpec_NETWORK_SSD_NON_REPLICATED,
	DiskIOM3:          compute.DiskSpec_NETWORK_SSD_IO_M3,
}

func (p Profile) validateBootDisk() error {
	if p.DiskGiB < 20 || p.DiskGiB > 4096 {
		return errors.New("nebius profile: boot disk must be 20-4096 GiB")
	}
	if _, ok := bootDiskTypes[p.DiskType]; !ok {
		return fmt.Errorf("nebius profile: disk_type must be %s, %s or %s", DiskNetworkSSD, DiskNonReplicated, DiskIOM3)
	}
	if p.nvmeDisk() && p.DiskGiB%nvmeDiskUnitGiB != 0 {
		return fmt.Errorf("nebius profile: a %s boot disk must be a multiple of %d GiB", p.DiskType, nvmeDiskUnitGiB)
	}
	return nil
}

func (p Profile) nvmeDisk() bool { return p.DiskType == DiskNonReplicated || p.DiskType == DiskIOM3 }

// bootDiskSpec is the managed boot disk a worker VM is created with. Network SSD disks are
// always encrypted; the NVMe-backed types are encrypted only on request, so a profile that
// names one asks for platform-managed encryption, keeping customer weights encrypted at rest.
func (p Profile) bootDiskSpec() *compute.DiskSpec {
	spec := &compute.DiskSpec{
		Size:   &compute.DiskSpec_SizeGibibytes{SizeGibibytes: p.DiskGiB},
		Type:   bootDiskTypes[p.DiskType],
		Source: &compute.DiskSpec_SourceImageId{SourceImageId: p.ImageID},
	}
	if p.nvmeDisk() {
		spec.DiskEncryption = &compute.DiskEncryption{Type: compute.DiskEncryption_DISK_ENCRYPTION_MANAGED}
	}
	return spec
}
