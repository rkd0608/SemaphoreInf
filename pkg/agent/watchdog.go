package agent

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"
)

// SuspicionKind enumerates gray-failure evidence classes (plan 06 §1.7: "up" is not "good";
// plan 02 §11: watchdog over CPU iowait, ECC, heartbeat_lost_s → suspicion tokens → cordon).
type SuspicionKind string

const (
	// SuspicionCPU marks sustained CPU iowait saturation (wedged device/IO path).
	SuspicionCPU SuspicionKind = "cpu_iowait_saturation"
	// SuspicionGPUWedged marks a GPU that draws power but produces no useful work.
	SuspicionGPUWedged SuspicionKind = "gpu_wedged"
	// SuspicionECCCorrected marks an abnormal rate of correctable ECC errors (F11 precursor).
	SuspicionECCCorrected SuspicionKind = "ecc_corrected_burst"
	// SuspicionECCUncorrected marks uncorrectable ECC errors — immediate cordon evidence.
	SuspicionECCUncorrected SuspicionKind = "ecc_uncorrected"
	// SuspicionHeartbeatLost marks control-plane heartbeat loss beyond the health bound.
	SuspicionHeartbeatLost SuspicionKind = "heartbeat_lost"
)

// HealthThresholds are the gray-failure bounds. Defaults come from the plan 02 §12 broker
// health block (cpu_iowait_pct: 15, gpu_util_floor: 0.05, heartbeat_lost_s: 60); ECC bounds
// extend F11's DCGM counters (plan 08 §4: no magic values inline in logic).
type HealthThresholds struct {
	CPUIowaitPctMax   float64
	GPUUtilFloor      float64
	HeartbeatLostSMax float64
	ECCCorrectedMax   uint64
	// MinSuspiciousStreakToCordon is the hysteresis before cordon (plan 06 §1.6: bounded
	// degradation; one noisy sample must not flap a host out of the placement pool).
	MinSuspiciousStreakToCordon int
}

// DefaultThresholds restates the plan 02 §12 health block plus the F11 ECC posture.
func DefaultThresholds() HealthThresholds {
	return HealthThresholds{
		CPUIowaitPctMax:             15.0,
		GPUUtilFloor:                0.05,
		HeartbeatLostSMax:           60.0,
		ECCCorrectedMax:             100,
		MinSuspiciousStreakToCordon: 3,
	}
}

// HealthSample is one observation of host health (mesh into the fleet inventory, plan 02 §9
// gpu_inventory.health_state). Negative values are a bug in the collector, not a judgment
// call, and are rejected at construction boundary of the source seam.
type HealthSample struct {
	ExpectedWork   bool // low utilization is suspicious only while useful work is expected
	CPUIowaitPct   float64
	GPUUtil        float64 // engine utilization fraction in [0,1]
	ECCCorrected   uint64  // correctable errors observed in the current window
	ECCUncorrected uint64
	HeartbeatLostS float64
}

// validate rejects collector garbage loudly (plan 06 §1.5 fail-fast-with-reason).
func (s HealthSample) validate() error {
	for _, bad := range []struct {
		name string
		v    float64
	}{
		{"cpu_iowait_pct", s.CPUIowaitPct},
		{"gpu_util", s.GPUUtil},
		{"heartbeat_lost_s", s.HeartbeatLostS},
	} {
		if math.IsNaN(bad.v) || math.IsInf(bad.v, 0) || bad.v < 0 {
			return fmt.Errorf("watchdog: invalid %s %v", bad.name, bad.v)
		}
	}
	return nil
}

// Suspicion is one reason-coded gray-failure token (plan 02 §11; 06 F24 CH-22).
type Suspicion struct {
	Kind     SuspicionKind
	Observed float64
	Limit    float64
	Detail   string
	At       time.Time // injected-clock domain
}

// HealthSource is the watchdog ingestion seam. Production implementors: DCGM + procfs/node
// exporter collectors; tests inject deterministic fakes (pure, no sleeps — plan 05 §2).
type HealthSource interface {
	Sample(ctx context.Context) (HealthSample, error)
}

// CordonSink records cordon decisions (plan 02 §11 → fleet inventory health_state; CH-09/22).
type CordonSink interface {
	Cordon(hostID, reason string, at time.Time)
}

// HostRef names the host the watchdog stands over.
type HostRef struct {
	HostID string
}

// Watchdog turns HealthSource samples into suspicion tokens and cordon decisions, with
// hysteresis state kept local and mutex-protected (race-clean per plan 05 §1 I6-adjacent
// purity: same script, same orders, every run).
type Watchdog struct {
	Host     HostRef
	Source   HealthSource
	Sink     CordonSink
	Th       HealthThresholds
	Clk      Clock
	mu       sync.Mutex
	streak   int
	cordoned bool
}

// Evaluate is the pure token function: one sample → zero or more suspicion tokens, in a
// fixed deterministic order (garbage rejected before judgment, plan 05 §2 determinism).
func (w *Watchdog) Evaluate(s HealthSample) ([]Suspicion, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	now := w.Clk.Now()
	var toks []Suspicion
	if s.CPUIowaitPct > w.Th.CPUIowaitPctMax {
		toks = append(toks, Suspicion{Kind: SuspicionCPU, Observed: s.CPUIowaitPct, Limit: w.Th.CPUIowaitPctMax, At: now})
	}
	if s.ExpectedWork && s.GPUUtil < w.Th.GPUUtilFloor {
		toks = append(toks, Suspicion{Kind: SuspicionGPUWedged, Observed: s.GPUUtil, Limit: w.Th.GPUUtilFloor, Detail: "util below wedged-GPU floor (02 §12)", At: now})
	}
	if s.ECCCorrected > w.Th.ECCCorrectedMax {
		toks = append(toks, Suspicion{Kind: SuspicionECCCorrected, Observed: float64(s.ECCCorrected), Limit: float64(w.Th.ECCCorrectedMax), At: now})
	}
	if s.ECCUncorrected > 0 {
		toks = append(toks, Suspicion{Kind: SuspicionECCUncorrected, Observed: float64(s.ECCUncorrected), At: now})
	}
	if s.HeartbeatLostS > w.Th.HeartbeatLostSMax {
		toks = append(toks, Suspicion{Kind: SuspicionHeartbeatLost, Observed: s.HeartbeatLostS, Limit: w.Th.HeartbeatLostSMax, At: now})
	}
	return toks, nil
}

// Observe pulls one sample through the seam, folds it into the suspicion streak, and drives
// the cordon decision with hysteresis (plan 06 §1.7 tokens→cordon BEFORE sessions are lost).
// Source failures are returned, never folded into suspicion (a collector outage is not
// gray-failure evidence about the GPU — conflating them would cordon healthy hosts).
func (w *Watchdog) Observe(ctx context.Context) (Observation, error) {
	sample, err := w.Source.Sample(ctx)
	if err != nil {
		return Observation{}, fmt.Errorf("watchdog: source: %w", err)
	}
	toks, err := w.Evaluate(sample)
	if err != nil {
		return Observation{}, err
	}
	return w.fold(toks), nil
}

// Observation reports the derivative state of one observation.
type Observation struct {
	Tokens   []Suspicion
	Streak   int
	Cordoned bool
	Reason   string // cordon reason code when Cordoned
}

// fold advances the streak and, on crossing the hysteresis bound, cordons through the sink
// exactly once (idempotent cordon: repeat evidence must not spam the fleet ledger, 06 §1.3).
func (w *Watchdog) fold(toks []Suspicion) Observation {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(toks) == 0 {
		w.streak = 0
		return Observation{Streak: 0, Cordoned: w.cordoned}
	}
	if w.cordoned {
		return Observation{Tokens: toks, Streak: w.streak, Cordoned: true, Reason: "already_cordoned"}
	}
	w.streak++
	reason := foldReason(toks)
	if (w.streak >= w.Th.MinSuspiciousStreakToCordon || reason == "suspicion:ecc_uncorrected") && w.Sink != nil {
		w.cordoned = true
		w.Sink.Cordon(w.Host.HostID, reason, w.Clk.Now())
	}
	return Observation{Tokens: toks, Streak: w.streak, Cordoned: w.cordoned, Reason: reason}
}

// foldReason picks the highest-severity token kind as the cordon reason (uncorrected ECC
// outranks everything — F11's fastest escalation).
func foldReason(toks []Suspicion) string {
	rank := map[SuspicionKind]int{
		SuspicionECCUncorrected: 5,
		SuspicionHeartbeatLost:  4,
		SuspicionGPUWedged:      3,
		SuspicionCPU:            2,
		SuspicionECCCorrected:   1,
	}
	best, rbest := "", -1
	for _, t := range toks {
		if r := rank[t.Kind]; r > rbest {
			best, rbest = string(t.Kind), r
		}
	}
	return "suspicion:" + best
}
