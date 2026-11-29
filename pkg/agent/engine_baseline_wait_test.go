package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

// M2: the recycle's device_baseline step reports its passes, so a slow release can be split
// into memory still held, compute processes still listed, and sampling cost.
func TestBaselineWaitReportsItsPasses(t *testing.T) {
	samples, lists := 0, 0
	s := &EngineSupervisor{
		Launch: testLaunch(),
		Poll:   5 * time.Millisecond,
		Sample: func(context.Context, []string) (map[string]int, error) {
			samples++
			if samples <= 2 { // memory still held for two passes
				return map[string]int{"0": 60000, "1": 60000}, nil
			}
			return map[string]int{"0": 4, "1": 4}, nil
		},
		Processes: func(context.Context, []string) (map[string]int, error) {
			lists++
			if lists == 1 { // one pass where a compute process is still listed
				return map[string]int{"0": 1, "1": 0}, nil
			}
			return map[string]int{"0": 0, "1": 0}, nil
		},
		baseline: map[string]int{"0": 4, "1": 4},
	}
	if s.LastBaselineWait() != nil {
		t.Fatal("a wait reported before any wait")
	}
	if err := s.awaitBaseline(context.Background()); err != nil {
		t.Fatal(err)
	}
	w := s.LastBaselineWait()
	if w == nil || !w.Accepted || w.Passes != 4 || w.MemoryPasses != 2 || w.ProcessPasses != 1 {
		t.Fatalf("unexpected wait: %+v", w)
	}
	if w.PollMs != 5 || w.TotalMs < 3*w.PollMs || w.SampleMs < 0 || w.ProcessListMs < 0 {
		t.Fatalf("unexpected timings: %+v", w)
	}
	w.Passes = 99
	if s.LastBaselineWait().Passes != 4 {
		t.Fatal("LastBaselineWait returned shared state")
	}
}

func TestBaselineWaitIsRecordedWhenItFails(t *testing.T) {
	launch := testLaunch()
	launch.BaselineWaitS = 0
	s := &EngineSupervisor{
		Launch: launch,
		Poll:   time.Millisecond,
		Sample: func(context.Context, []string) (map[string]int, error) {
			return map[string]int{"0": 60000, "1": 60000}, nil
		},
		baseline: map[string]int{"0": 4, "1": 4},
	}
	err := s.awaitBaseline(context.Background())
	if err == nil || !strings.Contains(err.Error(), "baseline") {
		t.Fatalf("expected a baseline refusal: %v", err)
	}
	if w := s.LastBaselineWait(); w == nil || w.Accepted || w.MemoryPasses != w.Passes || w.Passes < 1 {
		t.Fatalf("unexpected failed wait: %+v", w)
	}
}
