package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestPhaseLinesAreParsedAcrossWrites(t *testing.T) {
	p := NewStartupProgress()
	for _, chunk := range []string{
		"loading model\nSEMAPHORE_PHASE imp", "ort start\r\n",
		"SEMAPHORE_PHASE import end elapsed_ms=812 token=never-kept\n",
		"  SEMAPHORE_PHASE weights start\n",                        // not at line start: ignored
		"SEMAPHORE_PHASE Compile start\n",                          // invalid name: ignored
		"SEMAPHORE_PHASE compile begin\n",                          // invalid event: ignored
		"SEMAPHORE_PHASE " + strings.Repeat("x", 600) + " start\n", // too long: ignored
		"SEMAPHORE_PHASE graphs start", "\n",
	} {
		if n, err := p.Write([]byte(chunk)); err != nil || n != len(chunk) {
			t.Fatalf("write %d %v", n, err)
		}
	}
	got := p.Drain()
	want := []PhaseEvent{{"import", true}, {"import", false}, {"graphs", true}}
	if len(got) != len(want) {
		t.Fatalf("events %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event %d: %+v want %+v", i, got[i], want[i])
		}
	}
	if len(p.Drain()) != 0 {
		t.Fatal("drain must empty the queue")
	}
}

func TestPhaseQueueIsBounded(t *testing.T) {
	p := NewStartupProgress()
	for range maxPhaseEvents + 10 {
		_, _ = p.Write([]byte("SEMAPHORE_PHASE warmup start\n"))
	}
	if n := len(p.Drain()); n != maxPhaseEvents {
		t.Fatalf("kept %d events", n)
	}
}

func TestStartupExpiry(t *testing.T) {
	base := time.Unix(1_000_000, 0)
	clock := base
	p := &StartupProgress{now: func() time.Time { return clock }}
	p.Reset()
	budget, limit, silence := 60*time.Second, 2*time.Hour, 30*time.Second
	// Without progress watching the fixed budget alone decides.
	var none *StartupProgress
	if none.Expired(base.Add(59*time.Second), base, budget, limit, 0) || !none.Expired(base.Add(61*time.Second), base, budget, limit, 0) {
		t.Fatal("fixed budget")
	}
	// Silence fails a start inside the budget: a wedged JIT is caught early.
	if !p.Expired(base.Add(31*time.Second), base, budget, limit, silence) {
		t.Fatal("silence must fail the start")
	}
	// Progress keeps a start alive past the budget.
	for at := 20 * time.Second; at <= 10*time.Minute; at += 20 * time.Second {
		clock = base.Add(at)
		p.Touch()
		if p.Expired(clock.Add(time.Second), base, budget, limit, silence) {
			t.Fatalf("progressing start expired at %v", at)
		}
	}
	// The hard ceiling holds even with progress.
	clock = base.Add(limit + time.Second)
	p.Touch()
	if !p.Expired(clock, base, budget, limit, silence) {
		t.Fatal("ceiling must hold")
	}
}

func progressSupervisor(t *testing.T, healthy func(context.Context, string) error, silence time.Duration) *EngineSupervisor {
	t.Helper()
	launch := testLaunch()
	launch.GPUs, launch.CPUOnly, launch.StartupTimeoutS = nil, true, 1
	return &EngineSupervisor{
		Launch: launch, Healthy: healthy, Poll: 10 * time.Millisecond,
		Sample:   func(context.Context, []string) (map[string]int, error) { return map[string]int{}, nil },
		Progress: NewStartupProgress(), ProgressSilence: silence, ProgressLimit: time.Minute,
	}
}

func TestProgressExtendsTheStartBudget(t *testing.T) {
	began := time.Now()
	var phases []PhaseEvent
	var s *EngineSupervisor
	s = progressSupervisor(t, func(context.Context, string) error {
		// The engine reports a phase on every probe and is ready after twice the budget.
		_, _ = s.Progress.Write([]byte("SEMAPHORE_PHASE compile start\n"))
		if time.Since(began) > 2*time.Second {
			return nil
		}
		return errors.New("not yet")
	}, 500*time.Millisecond)
	s.OnPhase = func(e PhaseEvent) { phases = append(phases, e) }
	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("a progressing start failed: %v", err)
	}
	t.Cleanup(func() { _ = s.StopAndVerify(context.Background()) })
	if len(phases) == 0 || phases[0] != (PhaseEvent{"compile", true}) {
		t.Fatalf("phases not handed over: %+v", phases)
	}
}

func TestSilenceFailsTheStartEarly(t *testing.T) {
	s := progressSupervisor(t, func(context.Context, string) error { return errors.New("not yet") }, 300*time.Millisecond)
	s.Launch.StartupTimeoutS = 30
	began := time.Now()
	err := s.Start(context.Background())
	if !errors.Is(err, appcontrol.ErrStartupHealthTimeout) {
		t.Fatalf("got %v", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("silence was not caught early: %v", took)
	}
}

func TestReady503CountsAsProgress(t *testing.T) {
	var ready atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if ready.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	p := NewStartupProgress()
	p.last = time.Unix(0, 0)
	probe := progressHealthy(p)
	if err := probe(context.Background(), server.URL); err == nil {
		t.Fatal("503 is not healthy")
	}
	if time.Since(p.Last()) > time.Minute {
		t.Fatal("503 must count as progress")
	}
	ready.Store(true)
	if err := probe(context.Background(), server.URL); err != nil {
		t.Fatal(err)
	}
}

func TestEnginePhaseNames(t *testing.T) {
	if EnginePhase("weights") != "engine_weights" || !appcontrol.ValidEnginePhase(EnginePhase("weights")) {
		t.Fatal("engine phase naming")
	}
	for _, bad := range []appcontrol.StartupPhase{"engine_", "engine_Bad", "weights", "engine_custom", "engine_" + appcontrol.StartupPhase(strings.Repeat("a", 40))} {
		if appcontrol.ValidEnginePhase(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}
