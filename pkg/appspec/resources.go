package appspec

import "errors"

// Resources is an optional total per-replica reservation, independent of provider
// VM size. Omission preserves old spec digests and operator profile defaults.
type Resources struct {
	// CPUMilli is CPU in thousandths of a core; at least 1.
	CPUMilli int64 `json:"cpu_milli"`
	// MemoryBytes is memory in bytes; at least 1 MiB.
	MemoryBytes int64 `json:"memory_bytes"`
	// DiskBytes is local disk in bytes; at least 1 MiB.
	DiskBytes int64 `json:"disk_bytes"`
}

func (r Resources) Validate() error {
	if r.CPUMilli < 1 || r.CPUMilli > 1<<40 || r.MemoryBytes < 1<<20 || r.MemoryBytes > 1<<60 || r.DiskBytes < 1<<20 || r.DiskBytes > 1<<60 {
		return errors.New("app spec: resources require positive bounded CPU milliunits, memory bytes and disk bytes")
	}
	return nil
}
