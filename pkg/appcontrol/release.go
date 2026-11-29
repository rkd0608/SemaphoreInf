package appcontrol

// BaselineWait describes one attempt to verify device release after a process stops.
// Durations use the worker's monotonic clock.
type BaselineWait struct {
	Passes        int     `json:"passes"`
	MemoryPasses  int     `json:"memory_passes"`
	ProcessPasses int     `json:"process_passes"`
	SampleMs      float64 `json:"sample_ms"`
	ProcessListMs float64 `json:"process_list_ms"`
	TotalMs       float64 `json:"total_ms"`
	PollMs        float64 `json:"poll_ms"`
	Accepted      bool    `json:"accepted"`
}

// ReleaseEvidence is structured worker evidence for one recycle's device check.
// Residue is used minus baseline MiB per device, recorded only on accepted release.
type ReleaseEvidence struct {
	ResidueMiB map[string]int `json:"release_residue_mib,omitempty"`
	Wait       BaselineWait   `json:"release_baseline_wait"`
}
