package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"strconv"
	"strings"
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
}

const gpuQuery = "index,name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw"

// SampleGPUs reads every device once.
func SampleGPUs(ctx context.Context, nvidiaSMI string) ([]GPUReading, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, nvidiaSMI, "--query-gpu="+gpuQuery, "--format=csv,noheader,nounits").Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %v", ErrNoGPUTool, err)
		}
		return nil, fmt.Errorf("gpu: nvidia-smi failed: %w", err)
	}
	return ParseGPUQuery(out)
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
	if len(f) != 7 {
		return GPUReading{}, fmt.Errorf("gpu: %d fields, want 7", len(f))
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
