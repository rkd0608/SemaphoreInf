package appdir

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

// GPU samples (ADR-107, P22-A4): the agent on each worker reports its devices every ten seconds;
// the directory keeps the latest reading and a short trend, and the console reads both.

const (
	maxWorkerGPUs     = 16
	maxGPUNameBytes   = 128
	gpuHistoryPoints  = 90 // fifteen minutes at the agent's ten-second interval
	minGPUSampleEvery = 5 * time.Second
	gpuRowKeep        = 24 * time.Hour
)

// GPUReading is one device at one moment, as the agent read it. Unsupported readings are nil.
type GPUReading struct {
	Index       int      `json:"index"`
	Name        string   `json:"name"`
	UtilPct     float64  `json:"util_pct"`
	MemUsedMiB  int64    `json:"mem_used_mib"`
	MemTotalMiB int64    `json:"mem_total_mib"`
	TempC       *float64 `json:"temp_c,omitempty"`
	PowerW      *float64 `json:"power_w,omitempty"`
	UUID        string   `json:"uuid,omitempty"` // optional for older agents
	// DriverVersion and CUDAVersion are the host's NVIDIA driver and the newest CUDA version it
	// supports (optional for older agents).
	DriverVersion string `json:"driver_version,omitempty"`
	CUDAVersion   string `json:"cuda_version,omitempty"`
	// ComputeCap and SMCount identify the GPU SKU for startup caches (ADR-153; optional for
	// older agents).
	ComputeCap string `json:"compute_cap,omitempty"`
	SMCount    int    `json:"sm_count,omitempty"`
}

// GPUPoint is one point of a worker's trend: mean use and memory across its devices.
type GPUPoint struct {
	At          time.Time `json:"t"`
	UtilPct     float64   `json:"util_pct"`
	MemUsedMiB  int64     `json:"mem_used_mib"`
	MemTotalMiB int64     `json:"mem_total_mib"`
}

// WorkerGPU is what the console shows for a worker's devices.
type WorkerGPU struct {
	SampledAt time.Time    `json:"sampled_at"`
	GPUs      []GPUReading `json:"gpus"`
	History   []GPUPoint   `json:"history,omitempty"`
}

// GPUSampleResult says whether the directory wants samples from this worker at all.
type GPUSampleResult struct {
	Off bool `json:"off,omitempty"`
}

// GPUSampleDirectory accepts a worker's GPU readings from its agent.
type GPUSampleDirectory interface {
	PutGPUSample(ctx context.Context, m Member, gpus []GPUReading) (GPUSampleResult, error)
}

func validGPUSample(gpus []GPUReading) error {
	if len(gpus) == 0 || len(gpus) > maxWorkerGPUs {
		return fmt.Errorf("%w: between 1 and %d devices", ErrInvalid, maxWorkerGPUs)
	}
	seen := map[int]bool{}
	seenUUID := map[string]bool{}
	for _, g := range gpus {
		switch {
		case g.Index < 0 || g.Index >= 64 || seen[g.Index]:
			return fmt.Errorf("%w: device index", ErrInvalid)
		case g.UUID != "" && (!hostGPUUUID.MatchString(g.UUID) || seenUUID[g.UUID]):
			return fmt.Errorf("%w: device uuid", ErrInvalid)
		case len(g.Name) > maxGPUNameBytes || !printable(g.Name):
			return fmt.Errorf("%w: device name", ErrInvalid)
		case g.UtilPct < 0 || g.UtilPct > 100:
			return fmt.Errorf("%w: utilization", ErrInvalid)
		case g.MemTotalMiB <= 0 || g.MemTotalMiB > 1<<24 || g.MemUsedMiB < 0 || g.MemUsedMiB > g.MemTotalMiB:
			return fmt.Errorf("%w: memory", ErrInvalid)
		case g.TempC != nil && (*g.TempC < -40 || *g.TempC > 150):
			return fmt.Errorf("%w: temperature", ErrInvalid)
		case g.PowerW != nil && (*g.PowerW < 0 || *g.PowerW > 5000):
			return fmt.Errorf("%w: power", ErrInvalid)
		case g.DriverVersion != "" && !driverVersion.MatchString(g.DriverVersion):
			return fmt.Errorf("%w: driver version", ErrInvalid)
		case g.CUDAVersion != "" && !driverVersion.MatchString(g.CUDAVersion):
			return fmt.Errorf("%w: cuda version", ErrInvalid)
		case g.ComputeCap != "" && !computeCapability.MatchString(g.ComputeCap):
			return fmt.Errorf("%w: compute capability", ErrInvalid)
		case g.SMCount < 0 || g.SMCount > 1024:
			return fmt.Errorf("%w: sm count", ErrInvalid)
		}
		seen[g.Index] = true
		if g.UUID != "" {
			seenUUID[g.UUID] = true
		}
	}
	return nil
}

// driverVersion is a dotted numeric version such as 570.86.15 or 12.8.
var driverVersion = regexp.MustCompile(`^[0-9]{1,4}(\.[0-9]{1,4}){0,3}$`)

// computeCapability is a CUDA compute capability such as 9.0.
var computeCapability = regexp.MustCompile(`^[0-9]{1,2}\.[0-9]{1,2}$`)

func printable(s string) bool {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// PutGPUSample keeps a reading from the agent in its current epoch for its own running
// organization worker. Readings closer together than minGPUSampleEvery are accepted and ignored.
func (s *Store) PutGPUSample(ctx context.Context, m Member, gpus []GPUReading) (GPUSampleResult, error) {
	if err := validGPUSample(gpus); err != nil {
		return GPUSampleResult{}, err
	}
	var util float64
	var used, total int64
	for _, g := range gpus {
		util += g.UtilPct
		used += g.MemUsedMiB
		total += g.MemTotalMiB
	}
	util /= float64(len(gpus))
	body, err := json.Marshal(gpus)
	if err != nil {
		return GPUSampleResult{}, err
	}
	var result GPUSampleResult
	err = s.inTx(ctx, m, func(tx pgx.Tx) error {
		var running bool
		if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM app_allocations
  WHERE allocation_id=$1 AND org_id IS NOT NULL AND state IN ('running','unknown'))`, m.ID).Scan(&running); err != nil {
			return err
		}
		if !running {
			result.Off = true
			return nil
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO app_worker_gpu AS w (allocation_id, agent_epoch, sampled_at, gpus, history)
VALUES ($1, $2, now(), $3, jsonb_build_array(jsonb_build_object('t', now(), 'util_pct', $4::float8, 'mem_used_mib', $5::bigint, 'mem_total_mib', $6::bigint)))
ON CONFLICT (allocation_id) DO UPDATE SET agent_epoch=EXCLUDED.agent_epoch, sampled_at=EXCLUDED.sampled_at, gpus=EXCLUDED.gpus,
  history = (SELECT COALESCE(jsonb_agg(p ORDER BY n), '[]'::jsonb) FROM (
    SELECT p, n FROM jsonb_array_elements(w.history || EXCLUDED.history) WITH ORDINALITY AS h(p, n)
    ORDER BY n DESC LIMIT $7) newest)
WHERE w.sampled_at <= now() - make_interval(secs => $8::float8) AND w.agent_epoch <= EXCLUDED.agent_epoch`,
			m.ID, m.Epoch, body, util, used, total, gpuHistoryPoints, minGPUSampleEvery.Seconds()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM app_worker_gpu WHERE sampled_at < now() - make_interval(secs => $1::float8)`, gpuRowKeep.Seconds())
		return err
	})
	return result, err
}

// scanWorkerGPU decodes a joined reading; a worker that never reported has none.
func scanWorkerGPU(sampled *time.Time, gpus, history []byte) (*WorkerGPU, error) {
	if sampled == nil || len(gpus) == 0 {
		return nil, nil
	}
	out := &WorkerGPU{SampledAt: *sampled}
	if err := json.Unmarshal(gpus, &out.GPUs); err != nil {
		return nil, fmt.Errorf("appdir: worker gpus: %w", err)
	}
	if len(history) > 0 {
		if err := json.Unmarshal(history, &out.History); err != nil {
			return nil, fmt.Errorf("appdir: worker gpu history: %w", err)
		}
	}
	return out, nil
}
