package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
)

type failedCheckpoint struct{}

func (failedCheckpoint) Flush(context.Context, string, string) error { return errors.New("disk full") }

type parkRecorder struct{ called bool }

func (p *parkRecorder) Park(context.Context, string, string) error { p.called = true; return nil }

func TestFenceParksAfterCheckpointFailure(t *testing.T) {
	p := &parkRecorder{}
	r := &Reviver{Ledger: directory.NewMemLedger(), Clk: ClockFunc(time.Now), Checkpointer: failedCheckpoint{}, Park: p}
	gate := NewEmissionGate("unknown", "r")
	outcome, err := r.Revive(context.Background(), SessionRef{SessionID: "unknown", RunnerID: "r"}, gate)
	if err == nil || outcome.Outcome != ReviveFenced || !p.called {
		t.Fatal("checkpoint failure bypassed park")
	}
	if _, err := gate.Admit(); err == nil {
		t.Fatal("failed checkpoint reopened emission")
	}
}

func TestExecRuntimeKillIsIdempotent(t *testing.T) {
	r := &ExecRuntime{Command: func(ProcessSpec) (string, []string) { return "/bin/cat", nil }}
	lease := directory.Epoch{SessionID: "s", OwnerRunner: "r", Epoch: 1}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	proc, err := r.Spawn(ctx, ProcessSpec{SessionID: "s", RunnerID: "r", LeaseEpoch: 1}, lease)
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Kill(ctx); err != nil {
		t.Fatal(err)
	}
	if err := proc.Kill(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPreviouslyLiveGateRejectsEmissionAtTTL(t *testing.T) {
	ledger := directory.NewMemLedger()
	clock := NewFixedClock(time.Unix(100, 0))
	_, err := ledger.TryBump(context.Background(), "s", 0, directory.ReasonSessionCreate, "a", "r", clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	gate := NewEmissionGate("s", "r")
	r := &Reviver{Ledger: ledger, Clk: clock}
	if _, err := r.Revive(context.Background(), SessionRef{SessionID: "s", RunnerID: "r"}, gate); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Admit(); err != nil {
		t.Fatal(err)
	}
	clock.Advance(directory.DefaultLeaseTTL)
	if _, err := gate.Admit(); err == nil {
		t.Fatal("live gate survived a GC pause past TTL")
	}
}

type cordonRecorder struct{ calls int }

func (c *cordonRecorder) Cordon(string, string, time.Time) { c.calls++ }
func TestIdleGPUHealthyAndUncorrectedECCImmediate(t *testing.T) {
	sink := &cordonRecorder{}
	w := &Watchdog{Clk: ClockFunc(time.Now), Th: DefaultThresholds(), Sink: sink}
	tokens, err := w.Evaluate(HealthSample{GPUUtil: 0})
	if err != nil || len(tokens) != 0 {
		t.Fatal("idle GPU treated as wedged")
	}
	tokens, err = w.Evaluate(HealthSample{ECCUncorrected: 1})
	if err != nil {
		t.Fatal(err)
	}
	w.fold(tokens)
	if sink.calls != 1 {
		t.Fatal("uncorrected ECC did not cordon immediately")
	}
	w.fold(tokens)
	if sink.calls != 1 {
		t.Fatal("duplicate cordon")
	}
}
