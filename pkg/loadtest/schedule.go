package loadtest

import (
	"context"
	"runtime"
	"sync"
	"syscall"
	"time"
)

// GrantIssuer mints a one-use grant for one attempt. A replacement always asks again.
type GrantIssuer func(context.Context) (string, error)

// Generator records the conditions under which the load was actually offered.
type Generator struct {
	CPUPercent         *float64 `json:"cpu_percent,omitempty"`
	SendLatenessP99    int      `json:"send_lateness_p99_ms"`
	SendSamples        int      `json:"send_samples"`
	MissedSendTicks    int      `json:"missed_send_ticks"`
	SkippedArrivals    int      `json:"skipped_arrivals"`
	ArrivalSamples     int      `json:"arrival_samples"`
	ArrivalLatenessP99 float64  `json:"arrival_lateness_p99_ms"`
	GeneratorBound     bool     `json:"generator_bound"`
	BrowserCPUIncluded bool     `json:"browser_cpu_included,omitempty"`
}

// A bounded histogram tracks observed and missed sends through the full run. The
// last bucket includes every delay of at least one second.
type lateness [1001]int

func (h *lateness) record(delay time.Duration, count int) {
	h[min(len(h)-1, int((max(delay, 0)+time.Millisecond-1)/time.Millisecond))] += count
}

func generatorStats(results []Result, cpu *float64) Generator {
	s := Generator{CPUPercent: cpu}
	var sends lateness
	var arrivals []float64
	for _, r := range results {
		if r.ArrivalLatenessMS != nil {
			arrivals = append(arrivals, *r.ArrivalLatenessMS)
		}
		if r.Outcome == OutcomeGeneratorLimited {
			s.SkippedArrivals++
		}
		s.MissedSendTicks += r.MissedSendTicks
		if r.sendLateness != nil {
			for i, n := range r.sendLateness {
				sends[i] += n
				s.SendSamples += n
			}
		}
	}
	rank := (99*s.SendSamples + 99) / 100
	for i, n := range sends {
		rank -= n
		if rank <= 0 {
			s.SendLatenessP99 = i
			break
		}
	}
	s.ArrivalSamples, s.ArrivalLatenessP99 = len(arrivals), percentile(arrivals, .99)
	s.GeneratorBound = s.SkippedArrivals > 0 || s.SendLatenessP99 > 10 || s.ArrivalLatenessP99 > 10 || (cpu != nil && *cpu > 70)
	return s
}

func processCPU(who int) (time.Duration, bool) {
	var r syscall.Rusage
	if err := syscall.Getrusage(who, &r); err != nil {
		return 0, false
	}
	return time.Duration(r.Utime.Nano() + r.Stime.Nano()), true
}

type attemptRunner func(ctx context.Context, r Result, duration time.Duration, action behavior) Result

// Execute runs a workload and measures the load generator. An optional grant issuer
// selects the reference WebSocket client and organization authentication.
func Execute(ctx context.Context, w Workload, key string, issue GrantIssuer) ([]Result, Generator) {
	return runSchedule(ctx, w, func(ctx context.Context, r Result, duration time.Duration, action behavior) Result {
		return webSocketAttempt(ctx, w, key, issue, r, duration, action)
	})
}

// ExecuteStream runs an HTTP-streaming workload (CORE-03f): one admitted streaming request
// per session, with the same admission contract and grant issuance as WebSocket load.
func ExecuteStream(ctx context.Context, w Workload, key string, issue GrantIssuer) ([]Result, Generator) {
	return runSchedule(ctx, w, func(ctx context.Context, r Result, duration time.Duration, action behavior) Result {
		return httpStreamAttempt(ctx, w, key, issue, r, duration, action)
	})
}

func runSchedule(ctx context.Context, w Workload, run attemptRunner) ([]Result, Generator) {
	ownCPU, ownOK := processCPU(syscall.RUSAGE_SELF)
	start := time.Now()
	plans := w.plan()
	results := make([][]Result, len(plans))
	slots := make(chan struct{}, w.Concurrency)
	var workers sync.WaitGroup
	openLoop := w.Profile != nil || w.Arrivals != nil
	var reportMu sync.Mutex
	report := func(r Result) {
		if w.OnResult != nil {
			reportMu.Lock()
			defer reportMu.Unlock()
			w.OnResult(r)
		}
	}
	for index, plan := range plans {
		at := time.Now()
		if openLoop {
			at = start.Add(plan.offset)
		}
		r := Result{Index: index, Attempt: 1, ScheduledAt: at, PlannedSeconds: plan.duration.Seconds(), AttachDelayMS: plan.attachDelayMS}
		if !waitUntil(ctx, at) || !takeGeneratorSlot(ctx, slots, openLoop) {
			outcome, reason := OutcomeGeneratorLimited, "generator concurrency limit"
			if ctx.Err() != nil {
				outcome, reason = OutcomeCancelled, "run cancelled before start"
			}
			results[index] = []Result{r.finish(outcome, reason)}
			report(results[index][0])
			continue
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { <-slots }()
			if openLoop {
				delay := ms(max(time.Since(r.ScheduledAt), 0))
				r.ArrivalLatenessMS = &delay
			}
			runLength := plan.duration
			if plan.behavior == dropSession {
				runLength = plan.duration / 2
			}
			first := run(ctx, r, runLength, plan.behavior)
			results[index] = append(results[index], first)
			report(first)
			if first.Outcome != OutcomePlannedDrop {
				return
			}
			remaining := plan.duration - runLength
			replacement := Result{
				Index: index, Attempt: 2, PlannedSeconds: remaining.Seconds(), ReplacementOf: first.SessionID,
				ScheduledAt: first.EndedAt.Add(time.Duration(w.Profile.ReconnectDelayMS) * time.Millisecond),
			}
			if waitUntil(ctx, replacement.ScheduledAt) {
				replacement = run(ctx, replacement, remaining, serveSession)
			} else {
				replacement = replacement.finish(OutcomeCancelled, "run cancelled before replacement")
			}
			replacement.StateLost = replacement.SessionID != "" && replacement.SessionID != first.SessionID
			results[index] = append(results[index], replacement)
			report(replacement)
		}()
		if !openLoop && w.ArrivalIntervalMS > 0 && index+1 < len(plans) {
			waitUntil(ctx, time.Now().Add(time.Duration(w.ArrivalIntervalMS)*time.Millisecond))
		}
	}
	workers.Wait()
	flat := make([]Result, 0, len(plans))
	for _, records := range results {
		flat = append(flat, records...)
	}
	var cpu *float64
	if after, ok := processCPU(syscall.RUSAGE_SELF); ownOK && ok {
		percent := cpuPercent(after-ownCPU, time.Since(start))
		cpu = &percent
	}
	return flat, generatorStats(flat, cpu)
}

func cpuPercent(used, wall time.Duration) float64 {
	return 100 * float64(used) / float64(max(wall, time.Nanosecond)) / float64(runtime.GOMAXPROCS(0))
}

func takeGeneratorSlot(ctx context.Context, slots chan struct{}, openLoop bool) bool {
	if openLoop {
		select {
		case slots <- struct{}{}:
			return true
		default:
			return false
		}
	}
	select {
	case <-ctx.Done():
		return false
	case slots <- struct{}{}:
		return true
	}
}

func waitUntil(ctx context.Context, at time.Time) bool {
	if ctx.Err() != nil {
		return false
	}
	if delay := time.Until(at); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
		}
	}
	return ctx.Err() == nil
}
