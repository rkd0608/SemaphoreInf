package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GPU samples on the worker (ADR-107, P22-A4): the agent reads every device through nvidia-smi
// and reports the reading; nothing here is interpreted beyond parsing.

// MaxGPUs bounds the devices one worker or host reports. It is larger than the per-replica
// maximum (appspec.MaxGPUsPerReplica): a host may carry more GPUs than one replica uses.
const MaxGPUs = 16

// ErrNoGPUTool means the host has no nvidia-smi: a CPU worker, or a driver that is not installed.
var ErrNoGPUTool = errors.New("gpu: nvidia-smi is not available")

// GPUReading is one device at one moment. Readings a device does not support stay nil.
type GPUReading struct {
	Index       int      `json:"index"`
	Name        string   `json:"name"`
	UtilPct     float64  `json:"util_pct"`
	MemUsedMiB  int64    `json:"mem_used_mib"`
	MemTotalMiB int64    `json:"mem_total_mib"`
	TempC       *float64 `json:"temp_c,omitempty"`
	PowerW      *float64 `json:"power_w,omitempty"`
	UUID        string   `json:"uuid,omitempty"` // the device's stable identity; indexes can change
	// DriverVersion and CUDAVersion are the host's NVIDIA driver and the newest CUDA version it
	// supports, so an image built for a newer CUDA is caught before it crash-loops.
	DriverVersion string `json:"driver_version,omitempty"`
	CUDAVersion   string `json:"cuda_version,omitempty"`
	// ComputeCap ("9.0") and SMCount (132 on an H100 SXM) key the startup cache (ADR-153);
	// empty and 0 when they cannot be read.
	ComputeCap string `json:"compute_cap,omitempty"`
	SMCount    int    `json:"sm_count,omitempty"`
}

const gpuQuery = "index,name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw,uuid"

var gpuUUID = regexp.MustCompile(`^GPU-[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$`)

// SetReadings keeps the readings of one replica's GPU set, in device order (Plan 38 M4). A GPU
// of the set that is missing is left out: health reporting, not sampling, handles a lost GPU.
func SetReadings(all []GPUReading, set []string) ([]GPUReading, error) {
	var out []GPUReading
	for _, r := range all {
		if slices.Contains(set, r.UUID) {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("gpu: no reading for the replica's GPUs")
	}
	return out, nil
}

// SampleGPUs reads every device once, or only the given GPUs (index or UUID), so a faulted GPU
// outside the set cannot fail the reading (Plan 38 M4).
func SampleGPUs(ctx context.Context, nvidiaSMI string, only ...string) ([]GPUReading, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, nvidiaSMI, nvidiaSMITarget(only, "--query-gpu="+gpuQuery, "--format=csv,noheader,nounits")...).Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %v", ErrNoGPUTool, err)
		}
		return nil, fmt.Errorf("gpu: nvidia-smi failed: %w", err)
	}
	readings, err := ParseGPUQuery(out)
	if err != nil {
		return nil, err
	}
	driver, cuda := hostDriver(ctx, nvidiaSMI)
	for i := range readings {
		readings[i].DriverVersion, readings[i].CUDAVersion = driver, cuda
	}
	withGPUFacts(readings, hostComputeCaps(ctx, nvidiaSMI))
	return readings, nil
}

// The driver does not change while the host runs, so it is read once per nvidia-smi path.
var (
	driverMu   sync.Mutex
	driverSeen = map[string][2]string{}
	// driverMissed holds when a failed read may be tried again, so a faulted GPU or a slow
	// nvidia-smi costs one query per driverRetryAfter, not one per sample.
	driverMissed = map[string]time.Time{}
)

const driverRetryAfter = 5 * time.Minute

// hostDriver returns the NVIDIA driver version and the newest CUDA version it supports, as
// `nvidia-smi -q` prints them; empty when they cannot be read. A failed read is retried on the
// next sample after driverRetryAfter.
func hostDriver(ctx context.Context, nvidiaSMI string) (driver, cuda string) {
	driverMu.Lock()
	defer driverMu.Unlock()
	if v, ok := driverSeen[nvidiaSMI]; ok {
		return v[0], v[1]
	}
	if retry, ok := driverMissed[nvidiaSMI]; ok && time.Now().Before(retry) {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, nvidiaSMI, "-q").Output()
	if err == nil {
		driver, cuda = ParseDriverQuery(out)
	}
	if driver == "" {
		driverMissed[nvidiaSMI] = time.Now().Add(driverRetryAfter)
		return "", ""
	}
	delete(driverMissed, nvidiaSMI)
	driverSeen[nvidiaSMI] = [2]string{driver, cuda}
	return driver, cuda
}

var driverField = regexp.MustCompile(`(?m)^\s*(Driver Version|CUDA Version)\s*:\s*([0-9]{1,4}(?:\.[0-9]{1,4}){0,3})\s*$`)

// ParseDriverQuery reads the driver and CUDA versions from `nvidia-smi -q` output.
func ParseDriverQuery(out []byte) (driver, cuda string) {
	for _, m := range driverField.FindAllSubmatch(out, -1) {
		switch string(m[1]) {
		case "Driver Version":
			if driver == "" {
				driver = string(m[2])
			}
		case "CUDA Version":
			if cuda == "" {
				cuda = string(m[2])
			}
		}
	}
	return driver, cuda
}

// ParseGPUQuery reads nvidia-smi's CSV for gpuQuery, one device per line.
func ParseGPUQuery(out []byte) ([]GPUReading, error) {
	var readings []GPUReading
	for _, line := range bytes.Split(bytes.TrimSpace(out), []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		r, err := parseGPULine(string(line))
		if err != nil {
			return nil, err
		}
		readings = append(readings, r)
		if len(readings) > MaxGPUs {
			return nil, fmt.Errorf("gpu: more than %d devices", MaxGPUs)
		}
	}
	if len(readings) == 0 {
		return nil, errors.New("gpu: nvidia-smi reported no device")
	}
	return readings, nil
}

func parseGPULine(line string) (GPUReading, error) {
	f := strings.Split(line, ",")
	if len(f) != 8 {
		return GPUReading{}, fmt.Errorf("gpu: %d fields, want 8", len(f))
	}
	for i := range f {
		f[i] = strings.TrimSpace(f[i])
	}
	var r GPUReading
	var err error
	if r.Index, err = strconv.Atoi(f[0]); err != nil || r.Index < 0 {
		return r, fmt.Errorf("gpu: index %q", f[0])
	}
	r.Name = f[1]
	if r.UtilPct, err = strconv.ParseFloat(f[2], 64); err != nil || r.UtilPct < 0 || r.UtilPct > 100 {
		return r, fmt.Errorf("gpu: utilization %q", f[2])
	}
	if r.MemUsedMiB, err = strconv.ParseInt(f[3], 10, 64); err != nil || r.MemUsedMiB < 0 {
		return r, fmt.Errorf("gpu: memory used %q", f[3])
	}
	if r.MemTotalMiB, err = strconv.ParseInt(f[4], 10, 64); err != nil || r.MemTotalMiB <= 0 || r.MemUsedMiB > r.MemTotalMiB {
		return r, fmt.Errorf("gpu: memory total %q", f[4])
	}
	r.TempC, r.PowerW = optionalReading(f[5]), optionalReading(f[6])
	if r.UUID = f[7]; !gpuUUID.MatchString(r.UUID) {
		return r, fmt.Errorf("gpu: uuid %q", f[7])
	}
	return r, nil
}

// optionalReading is nil for "[N/A]", "[Not Supported]" and anything else that is not a number.
func optionalReading(s string) *float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &v
}
