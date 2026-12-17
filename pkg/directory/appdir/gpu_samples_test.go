package appdir

import (
	"errors"
	"testing"
)

func h100(util float64, used int64) GPUReading {
	return GPUReading{Index: 0, Name: "NVIDIA H100 80GB HBM3", UtilPct: util, MemUsedMiB: used, MemTotalMiB: 81559}
}

func TestPgGPUSamplesReachTheWorkerReadAndStayFenced(t *testing.T) {
	ctx := t.Context()
	f := newConsoleFixture(t, ctx)
	if _, err := f.s.pool.Exec(ctx, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch, org_id, profile_id, placement)
VALUES ($1, 'c', $2, 'x', 'running', 'ctl', 1, $3, 'h100', 'aws/us-east-1')`, f.agent.ID, f.app, f.org); err != nil {
		t.Fatal(err)
	}
	first := h100(87, 61234)
	first.DriverVersion, first.CUDAVersion = "570.86.15", "12.8"
	res, err := f.s.PutGPUSample(ctx, f.agent, []GPUReading{first})
	if err != nil || res.Off {
		t.Fatalf("put %+v %v", res, err)
	}
	// A second sample inside the minimum interval is accepted and ignored.
	if _, err := f.s.PutGPUSample(ctx, f.agent, []GPUReading{h100(5, 100)}); err != nil {
		t.Fatal(err)
	}
	w, err := f.s.ConsoleWorker(ctx, f.owner, f.org, "", f.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w.GPU == nil || len(w.GPU.GPUs) != 1 || w.GPU.GPUs[0].UtilPct != 87 || len(w.GPU.History) != 1 || w.GPU.History[0].UtilPct != 87 ||
		w.GPU.GPUs[0].DriverVersion != "570.86.15" || w.GPU.GPUs[0].CUDAVersion != "12.8" {
		t.Fatalf("gpu %+v", w.GPU)
	}
	// The history keeps the newest points in order, bounded.
	for i := range gpuHistoryPoints + 5 {
		if _, err := f.s.pool.Exec(ctx, `UPDATE app_worker_gpu SET sampled_at = sampled_at - interval '1 minute'`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.PutGPUSample(ctx, f.agent, []GPUReading{h100(float64(i%100), 1000)}); err != nil {
			t.Fatal(err)
		}
	}
	w, err = f.s.ConsoleWorker(ctx, f.owner, f.org, "", f.agent.ID)
	if err != nil || w.GPU == nil || len(w.GPU.History) != gpuHistoryPoints {
		t.Fatalf("history %+v %v", w.GPU, err)
	}
	if last := w.GPU.History[len(w.GPU.History)-1]; last.UtilPct != float64((gpuHistoryPoints+4)%100) {
		t.Fatalf("newest point %+v", last)
	}
	list, err := f.s.ConsoleWorkers(ctx, f.owner, f.org, "")
	if err != nil || len(list) != 1 || list[0].GPU == nil || len(list[0].GPU.History) != 0 {
		t.Fatalf("list carries the latest reading without history: %+v %v", list, err)
	}
	// An earlier epoch of the same agent is fenced.
	stale := f.agent
	stale.Epoch--
	if _, err := f.s.PutGPUSample(ctx, stale, []GPUReading{h100(1, 1)}); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale epoch: %v", err)
	}
	// A worker that is not an organization allocation has nothing to report into.
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_allocations SET state='terminated' WHERE allocation_id=$1`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_worker_gpu SET sampled_at = sampled_at - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	if res, err := f.s.PutGPUSample(ctx, f.agent, []GPUReading{h100(1, 1)}); err != nil || !res.Off {
		t.Fatalf("stopped worker: %+v %v", res, err)
	}
}

func TestValidGPUSampleRefusesNonsense(t *testing.T) {
	temp, hot, power := 60.0, 400.0, -1.0
	for name, gpus := range map[string][]GPUReading{
		"none":          nil,
		"util":          {h100(101, 1)},
		"used past":     {h100(1, 90000)},
		"no total":      {{Name: "x", MemTotalMiB: 0}},
		"long name":     {{Name: string(make([]byte, 200)), MemTotalMiB: 1}},
		"control chars": {{Name: "a\x1bb", MemTotalMiB: 1}},
		"same index":    {h100(1, 1), h100(2, 2)},
		"too hot":       {{Name: "x", MemTotalMiB: 1, TempC: &hot}},
		"negative watt": {{Name: "x", MemTotalMiB: 1, TempC: &temp, PowerW: &power}},
		"driver text":   {{Name: "x", MemTotalMiB: 1, DriverVersion: "570.86; rm -rf"}},
		"cuda text":     {{Name: "x", MemTotalMiB: 1, CUDAVersion: "12.8-beta"}},
	} {
		if err := validGPUSample(gpus); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	many := make([]GPUReading, maxWorkerGPUs+1)
	for i := range many {
		many[i] = GPUReading{Index: i, Name: "x", MemTotalMiB: 1}
	}
	if err := validGPUSample(many); !errors.Is(err, ErrInvalid) {
		t.Errorf("too many: %v", err)
	}
	if err := validGPUSample([]GPUReading{h100(50, 1), {Index: 1, Name: "x", MemTotalMiB: 1, TempC: &temp}}); err != nil {
		t.Errorf("valid sample refused: %v", err)
	}
}
