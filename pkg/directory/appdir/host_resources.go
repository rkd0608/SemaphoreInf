package appdir

import "github.com/semaphoreinf/platform/pkg/appspec"

const (
	HostAllocationHelperCPUMilli  int64 = 250
	HostAllocationHelperMemory    int64 = 256 << 20
	HostAllocationStorageOverhead int64 = 64 << 20
)

// HostWorkloadResources subtracts helpers, artifacts and bounded logs from a
// total reservation. Node OS/image-cache management reserves are separate policy.
func HostWorkloadResources(spec appspec.Spec, total HostResources) (HostResources, error) {
	if !total.valid() {
		return HostResources{}, ErrInvalid
	}
	var artifact int64
	if spec.Artifacts != nil {
		if spec.Artifacts.Validate() != nil {
			return HostResources{}, ErrInvalid
		}
		for _, f := range spec.Artifacts.Files {
			artifact += f.Size
		}
	}
	budget := HostResources{total.CPUMilli - HostAllocationHelperCPUMilli, total.MemoryBytes - HostAllocationHelperMemory, total.DiskBytes - artifact - HostAllocationStorageOverhead}
	if budget.CPUMilli < 1 || budget.MemoryBytes < 128<<20 || budget.DiskBytes < 1<<20 {
		return HostResources{}, ErrPlacementUnavailable
	}
	return budget, nil
}
