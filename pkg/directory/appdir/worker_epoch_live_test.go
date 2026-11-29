package appdir

import (
	"errors"
	"testing"
	"time"
)

func TestPgPreparedWorkerEpochLiveOnlyForTheCurrentEpochOfARunningAllocation(t *testing.T) {
	f := newPreparedFleet(t)
	f.cfg.MaxAllocations = 1
	f.cfg.StaleGrace = time.Minute
	f.scale(ScaleReport{Allocated: 1})
	id := f.open()[f.active()][0]
	worker := f.ready(id, "live-replica")
	if err := f.s.PreparedWorkerEpochLive(f.ctx, id, worker.Epoch); err != nil {
		t.Fatalf("current epoch: %v", err)
	}
	if err := f.s.PreparedWorkerEpochLive(f.ctx, id, worker.Epoch+1); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("other epoch: %v", err)
	}
	if err := f.s.PreparedWorkerEpochLive(f.ctx, "no-such-allocation", worker.Epoch); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unknown allocation: %v", err)
	}
	f.exec("UPDATE app_allocations SET state='terminating' WHERE allocation_id='" + id + "'")
	if err := f.s.PreparedWorkerEpochLive(f.ctx, id, worker.Epoch); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("stopped allocation: %v", err)
	}
}
