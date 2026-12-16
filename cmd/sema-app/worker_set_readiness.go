package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Multi-GPU set readiness (Plan 38 M2). A set that the container runtime can expose may still
// be unable to run a tensor-parallel engine: on NVSwitch hosts the fabric manager must have
// registered every GPU, every pair must be linked and allowed peer access, and a collective
// across the whole set must reach the bandwidth the host was bought for. These parsers read
// nvidia-smi and nccl-tests output; the preflight refuses the host on any doubt.

const (
	maxReadinessOutput = 1 << 20
	// setReadinessBudget is the extra preflight time a set gets for its checks: three host
	// nvidia-smi reads and one short all-reduce container.
	setReadinessBudget = 30 * time.Second
	// The collective probe: one process drives every GPU of the set (-g), 1 GiB all-reduce,
	// 5 warm-up and 20 timed iterations, results checked (-c 1).
	allReduceBytes = "1G"
)

var (
	nvlinkCell   = regexp.MustCompile(`^NV[0-9]{1,2}$`)
	pinnedImage  = regexp.MustCompile(`^[^\s@]+@sha256:[a-f0-9]{64}$`)
	interconnect = map[string]bool{"nvswitch": true, "pcie": true}
)

func (p *workerGPUProfile) validateSet() error {
	if p.GPUCount <= 1 {
		if p.Interconnect != "" || p.CollectiveProbeImage != "" || p.MinAllReduceBusGBps != 0 {
			return errors.New("worker preflight: set readiness fields need a multi-GPU profile")
		}
		return nil
	}
	if !interconnect[p.Interconnect] {
		return errors.New("worker preflight: a multi-GPU profile must declare interconnect nvswitch or pcie")
	}
	if !pinnedImage.MatchString(p.CollectiveProbeImage) || len(p.CollectiveProbeImage) > 512 {
		return errors.New("worker preflight: a multi-GPU profile must pin its collective probe image by digest")
	}
	if !(p.MinAllReduceBusGBps > 0 && p.MinAllReduceBusGBps < 10000) {
		return errors.New("worker preflight: a multi-GPU profile must pin a positive all-reduce bandwidth floor")
	}
	return nil
}

// verifyWorkerSetReadiness checks that the attested set can run a tensor-parallel engine. On an
// NVSwitch host the fabric manager must have registered every GPU and every pair must have
// NVLink and peer access; on any host one all-reduce across the whole set, in one container
// injected exactly as a replica is, must return correct results above the profile's floor.
// It returns what it measured, for the host's enrollment inventory; hosts is in nvidia-smi
// index order, the order of the link matrix.
func verifyWorkerSetReadiness(ctx context.Context, p *workerGPUProfile, hosts []workerGPU, probe []string) (*appdir.HostGPUTopology, error) {
	n := len(hosts)
	r := &appdir.HostGPUTopology{Interconnect: p.Interconnect}
	for _, h := range hosts {
		r.Order = append(r.Order, h.UUID)
	}
	topo, err := workerPreflightCommand(ctx, "nvidia-smi", "topo", "-m")
	if err != nil {
		return nil, errors.New("GPU topology unavailable")
	}
	if r.Links, err = readGPUMatrix(topo, n); err != nil {
		return nil, fmt.Errorf("GPU topology: %w", err)
	}
	if p.Interconnect == "nvswitch" {
		fabric, err := workerPreflightCommand(ctx, "nvidia-smi", "-q")
		if err != nil {
			return nil, errors.New("GPU fabric state unavailable")
		}
		if err := requireFabricRegistered(fabric, n); err != nil {
			return nil, err
		}
		if err := requireNVLinkMesh(r.Links); err != nil {
			return nil, err
		}
		p2p, err := workerPreflightCommand(ctx, "nvidia-smi", "topo", "-p2p", "r")
		if err != nil {
			return nil, errors.New("GPU peer access unavailable")
		}
		m, err := readGPUMatrix(p2p, n)
		if err != nil {
			return nil, fmt.Errorf("GPU peer access: %w", err)
		}
		if err := requirePeerAccess(m); err != nil {
			return nil, err
		}
	}
	args := append(append([]string(nil), probe...), "--shm-size=1g", "--gpus", `"device=`+strings.Join(r.Order, ",")+`"`,
		"--entrypoint", "all_reduce_perf", p.CollectiveProbeImage,
		"-b", allReduceBytes, "-e", allReduceBytes, "-g", strconv.Itoa(n), "-w", "5", "-n", "20", "-c", "1")
	out, err := workerPreflightCommand(ctx, "docker", args...)
	if err != nil {
		return nil, errors.New("the collective probe could not run on the whole set")
	}
	if r.AllReduceBusGBps, err = readAllReduceBusBW(out); err != nil {
		return nil, err
	}
	if r.AllReduceBusGBps < p.MinAllReduceBusGBps {
		return nil, fmt.Errorf("all-reduce bus bandwidth %.1f GB/s is below the profile's %.1f GB/s", r.AllReduceBusGBps, p.MinAllReduceBusGBps)
	}
	return r, nil
}

// requireFabricRegistered reads `nvidia-smi -q` and requires exactly gpus Fabric sections, each
// with State "Completed" and Status "Success" (the fabric manager registered the GPU with the
// NVSwitch fabric). A down or mismatched fabric manager leaves the state in progress or N/A.
func requireFabricRegistered(raw string, gpus int) error {
	if len(raw) > maxReadinessOutput {
		return errors.New("fabric state output is too large")
	}
	type fabric struct{ state, status string }
	var sections []fabric
	in := -1
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if trimmed == "Fabric" {
			sections = append(sections, fabric{})
			in = indent
			continue
		}
		if in < 0 {
			continue
		}
		if trimmed == "" || indent <= in {
			in = -1
			continue
		}
		key, value, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		cur := &sections[len(sections)-1]
		switch strings.TrimSpace(key) {
		case "State":
			cur.state = strings.TrimSpace(value)
		case "Status":
			cur.status = strings.TrimSpace(value)
		}
	}
	if len(sections) != gpus {
		return fmt.Errorf("fabric state reported for %d GPUs, want %d", len(sections), gpus)
	}
	for i, s := range sections {
		if s.state != "Completed" || s.status != "Success" {
			return fmt.Errorf("GPU %d is not registered with the NVLink fabric (state %q, status %q): is the fabric manager running at the driver's version?", i, s.state, s.status)
		}
	}
	return nil
}

// readGPUMatrix reads the GPU-by-GPU block of `nvidia-smi topo -m` or `nvidia-smi topo -p2p r`:
// rows GPU0..GPU(n-1), each with n cells; the diagonal is X. Other rows and columns (NICs,
// affinity, the legend) are ignored.
func readGPUMatrix(raw string, gpus int) ([][]string, error) {
	if len(raw) > maxReadinessOutput || gpus < 2 || gpus > 16 {
		return nil, errors.New("invalid GPU matrix bound")
	}
	matrix := make([][]string, gpus)
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		// The header names the columns (GPU0 GPU1 ...); a row's second field is a cell.
		if len(fields) < 2 || !strings.HasPrefix(fields[0], "GPU") || strings.HasPrefix(fields[1], "GPU") {
			continue
		}
		row, err := strconv.Atoi(strings.TrimPrefix(fields[0], "GPU"))
		if err != nil {
			continue
		}
		if row < 0 || row >= gpus || matrix[row] != nil {
			return nil, fmt.Errorf("unexpected or repeated GPU row %q", fields[0])
		}
		if len(fields) < gpus+1 {
			return nil, fmt.Errorf("GPU row %d has %d cells, want %d", row, len(fields)-1, gpus)
		}
		matrix[row] = fields[1 : gpus+1]
		if matrix[row][row] != "X" {
			return nil, fmt.Errorf("GPU row %d has no self cell on the diagonal", row)
		}
	}
	for i, row := range matrix {
		if row == nil {
			return nil, fmt.Errorf("GPU row %d is missing", i)
		}
	}
	return matrix, nil
}

// requireNVLinkMesh requires every pair of the set to be joined by NVLink (NV# cells), as on
// an NVSwitch baseboard. A PCIe hop (SYS, NODE, PHB, PXB, PIX) between two GPUs of one set
// would cut all-reduce bandwidth by an order of magnitude.
func requireNVLinkMesh(matrix [][]string) error {
	return requireEveryPair(matrix, "NVLink", func(cell string) bool { return nvlinkCell.MatchString(cell) })
}

// requirePeerAccess requires `nvidia-smi topo -p2p r` to report OK for every pair.
func requirePeerAccess(matrix [][]string) error {
	return requireEveryPair(matrix, "peer access", func(cell string) bool { return cell == "OK" })
}

func requireEveryPair(matrix [][]string, what string, ok func(string) bool) error {
	for i, row := range matrix {
		for j, cell := range row {
			if i != j && !ok(cell) {
				return fmt.Errorf("GPU %d and GPU %d lack %s (%s)", i, j, what, cell)
			}
		}
	}
	return nil
}

// readAllReduceBusBW reads nccl-tests all_reduce_perf output. Every measured row must report
// zero wrong elements, the out-of-bounds summary must be "0 OK", and the average bus
// bandwidth (GB/s) is returned.
func readAllReduceBusBW(raw string) (float64, error) {
	if len(raw) > maxReadinessOutput {
		return 0, errors.New("collective output is too large")
	}
	bw, verified, rows := -1.0, false, 0
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "# Out of bounds values"):
			_, value, _ := strings.Cut(trimmed, ":")
			verified = strings.TrimSpace(value) == "0 OK"
		case strings.HasPrefix(trimmed, "# Avg bus bandwidth"):
			_, value, _ := strings.Cut(trimmed, ":")
			v, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
				return 0, errors.New("unreadable all-reduce bus bandwidth")
			}
			bw = v
		case startsWithDigit(trimmed):
			// A result row: size count type redop root time algbw busbw #wrong time algbw busbw
			// #wrong. Other lines (NCCL INFO/WARN logging on stdout) are not results.
			f := strings.Fields(trimmed)
			if len(f) != 13 {
				return 0, fmt.Errorf("unexpected all-reduce row %q", trimmed)
			}
			if f[8] != "0" || f[12] != "0" {
				return 0, errors.New("all-reduce produced wrong elements")
			}
			rows++
		}
	}
	if !verified || rows == 0 {
		return 0, errors.New("all-reduce results were not verified")
	}
	if bw < 0 {
		return 0, errors.New("all-reduce reported no bus bandwidth")
	}
	return bw, nil
}

func startsWithDigit(s string) bool {
	return s != "" && s[0] >= '0' && s[0] <= '9'
}
