package snapshot

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// FactsReader reads HostFacts for a replica's GPUs. nvidia-smi reports name, compute
// capability, UUID and driver, but not the SM count; SMCounts holds it per UUID, filled once
// per host by a CUDA probe (the spike runner asks torch inside the engine container). A GPU
// without a known SM count yields an incomplete fact, which Compatible never matches.
type FactsReader struct {
	NvidiaSMI         string // default "nvidia-smi"
	CRIU              string // default "criu"
	CudaCheckpointBin string // default "cuda-checkpoint"
	Runner            Runner
	SMCounts          map[string]int
	// Runsc, when set, makes the facts gVisor's: the runsc release and the nvproxy ABI
	// replace the CRIU and cuda-checkpoint versions.
	Runsc *Runsc
}

var (
	cudaVersionRE = regexp.MustCompile(`CUDA Version:\s*([0-9]+\.[0-9]+)`)
	versionRE     = regexp.MustCompile(`[0-9]+\.[0-9]+(\.[0-9]+)?`)
)

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// Read returns the facts of the given GPUs in the given order.
func (f FactsReader) Read(ctx context.Context, uuids []string) (HostFacts, error) {
	if len(uuids) == 0 {
		return HostFacts{}, errors.New("snapshot: facts need the replica's GPU UUIDs")
	}
	smi := orDefault(f.NvidiaSMI, "nvidia-smi")
	out, err := f.Runner.Run(ctx, smi, "--query-gpu=name,compute_cap,uuid,driver_version", "--format=csv,noheader")
	if err != nil {
		return HostFacts{}, fmt.Errorf("snapshot: read GPU facts: %w", err)
	}
	gpus, driver, err := ParseGPUFacts(out)
	if err != nil {
		return HostFacts{}, err
	}
	header, err := f.Runner.Run(ctx, smi)
	if err != nil {
		return HostFacts{}, fmt.Errorf("snapshot: read CUDA version: %w", err)
	}
	m := cudaVersionRE.FindSubmatch(header)
	if m == nil {
		return HostFacts{}, errors.New("snapshot: nvidia-smi reported no CUDA version")
	}
	facts := HostFacts{Driver: driver, CUDA: string(m[1])}
	for _, u := range uuids {
		i := slices.IndexFunc(gpus, func(g GPUFacts) bool { return g.UUID == u })
		if i < 0 {
			return HostFacts{}, fmt.Errorf("snapshot: GPU %s is not on this host", u)
		}
		g := gpus[i]
		g.SMCount = f.SMCounts[u]
		facts.GPUs = append(facts.GPUs, g)
	}
	if f.Runsc != nil {
		v, err := f.Runsc.Version(ctx)
		if err != nil {
			return HostFacts{}, fmt.Errorf("snapshot: read runsc version: %w", err)
		}
		c, err := f.Runsc.Policy.Resolve(driver)
		if err != nil {
			return HostFacts{}, err
		}
		if c.Flag != f.Runsc.NvproxyDriverVersion {
			return HostFacts{}, &FallbackError{Reason: ReasonNvproxyDriver, Err: fmt.Errorf(
				"runsc runs with nvproxy ABI flag %q but the policy wants %q for host driver %s", f.Runsc.NvproxyDriverVersion, c.Flag, driver)}
		}
		facts.Runtime, facts.Runsc = RuntimeRunsc, v
		facts.NvproxyABI, facts.NvproxyForced, facts.NvproxyOverride = c.ABI, c.Forced, c.Overridden
		return facts, nil
	}
	facts.CRIU = f.toolVersion(ctx, orDefault(f.CRIU, "criu"), "--version")
	facts.CudaCheckpoint = f.toolVersion(ctx, orDefault(f.CudaCheckpointBin, "cuda-checkpoint"), "--help")
	return facts, nil
}

// toolVersion returns the first version-like token a tool prints, or "" if it cannot run.
func (f FactsReader) toolVersion(ctx context.Context, bin, arg string) string {
	out, err := f.Runner.Run(ctx, bin, arg)
	if err != nil {
		return ""
	}
	return versionRE.FindString(string(out))
}

// ParseGPUFacts parses `nvidia-smi --query-gpu=name,compute_cap,uuid,driver_version
// --format=csv,noheader`. Every device must report the same driver.
func ParseGPUFacts(out []byte) ([]GPUFacts, string, error) {
	var gpus []GPUFacts
	driver := ""
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, ",")
		if len(fields) != 4 {
			return nil, "", fmt.Errorf("snapshot: GPU facts line %q has %d fields, want 4", line, len(fields))
		}
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
		}
		if !strings.HasPrefix(fields[2], "GPU-") {
			return nil, "", fmt.Errorf("snapshot: GPU facts line %q has no UUID", line)
		}
		if driver != "" && fields[3] != driver {
			return nil, "", errors.New("snapshot: devices report different drivers")
		}
		driver = fields[3]
		gpus = append(gpus, GPUFacts{Name: fields[0], ComputeCap: fields[1], UUID: fields[2]})
	}
	if len(gpus) == 0 {
		return nil, "", errors.New("snapshot: nvidia-smi listed no GPU")
	}
	return gpus, driver, nil
}
