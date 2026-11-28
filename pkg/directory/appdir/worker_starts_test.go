package appdir

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Plan 24 B1: a benchmark reads every recycle of a lane, with its steps, not only the
// status's last maxReportedStarts.
func TestPgPreparedWorkerStartsReturnsEveryRecycleWithItsSteps(t *testing.T) {
	f := newPreparedFleet(t)
	f.scale(ScaleReport{Allocated: 1})
	allocation := f.open()[f.active()][0]
	m := f.ready(allocation, "timed-replica")
	const recycles = maxReportedStarts + 2
	steps := []appcontrol.StartupPhase{appcontrol.RecycleStop, appcontrol.RecycleBaseline, appcontrol.RecycleReplace, appcontrol.StartupApplication}
	for i := 0; i < recycles; i++ {
		for _, step := range [][2]string{{StateReady, StateDraining}, {StateDraining, StateRecycling}} {
			if err := f.s.Transition(f.ctx, m, "timed-replica", step[0], step[1]); err != nil {
				t.Fatalf("recycle %d %s->%s: %v", i, step[0], step[1], err)
			}
		}
		for _, phase := range steps {
			if err := f.s.inTx(f.ctx, m, func(tx pgx.Tx) error {
				return recordRecyclePhase(f.ctx, tx, m, "timed-replica", phase)
			}); err != nil {
				t.Fatalf("recycle %d step %s: %v", i, phase, err)
			}
		}
		if err := f.s.Transition(f.ctx, m, "timed-replica", StateRecycling, StateReady); err != nil {
			t.Fatalf("recycle %d ready: %v", i, err)
		}
	}
	starts, err := f.s.PreparedWorkerStarts(f.ctx, allocation)
	if err != nil {
		t.Fatal(err)
	}
	var recycled []ReplicaStart
	for _, s := range starts["timed-replica"] {
		if s.Kind == StartRecycle {
			recycled = append(recycled, s)
		}
	}
	if len(recycled) != recycles {
		t.Fatalf("recycles returned: %d, want %d (%+v)", len(recycled), recycles, starts)
	}
	for i, s := range recycled {
		if s.Outcome != StateReady || s.ReadySeconds == nil || len(s.Steps) < len(steps) {
			t.Fatalf("recycle %d: %+v", i, s)
		}
		for j, phase := range steps {
			if s.Steps[j].Name != string(phase) || s.Steps[j].Seconds == nil {
				t.Fatalf("recycle %d step %d: %+v, want %s timed", i, j, s.Steps[j], phase)
			}
		}
	}
	status, err := f.s.PreparedWorkerStatus(f.ctx, allocation)
	if err != nil || len(status.Replicas) != 1 || len(status.Replicas[0].Starts) != maxReportedStarts {
		t.Fatalf("the status keeps its own bound: %+v %v", status, err)
	}
	if _, err := f.s.PreparedWorkerStarts(f.ctx, "no-such-allocation"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown allocation: %v", err)
	}
}
