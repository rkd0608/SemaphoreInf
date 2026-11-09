package loadtest

import (
	"math"
	"sort"
	"time"
)

// UsageRow is one metered session as the tenant usage endpoint reports it.
type UsageRow struct {
	SessionID      string    `json:"session_id"`
	App            string    `json:"app"`
	Reason         string    `json:"reason"`
	SessionMinutes float64   `json:"session_minutes"`
	StartedAt      time.Time `json:"started_at"`
}

// Allocation is one provider allocation from the ledger (operator view).
type Allocation struct {
	ID        string    `json:"allocation_id"`
	App       string    `json:"app"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Summary aggregates outcomes and latencies.
type Summary struct {
	Total, OK        int
	Failures         map[string]int `json:"failures"`
	SuccessRate      float64        `json:"success_rate"`
	QueueWaitP50MS   float64        `json:"queue_wait_p50_ms"`
	QueueWaitP95MS   float64        `json:"queue_wait_p95_ms"`
	FirstMediaP50MS  float64        `json:"first_media_p50_ms"`
	FirstMediaP95MS  float64        `json:"first_media_p95_ms"`
	MaxReceiveGapP95 float64        `json:"max_receive_gap_p95_ms"`
}

// UsageCheck is the exactly-once reconciliation of harness sessions against metered usage.
type UsageCheck struct {
	Matched      int      `json:"matched"`
	Missing      []string `json:"missing"`
	Duplicate    []string `json:"duplicate"`
	Unattributed []string `json:"unattributed"`
	Clean        bool     `json:"clean"`
}

// Cost is an estimate from declared prices and the allocation ledger, never billing.
type Cost struct {
	Basis                         string  `json:"basis"`
	WindowHours                   float64 `json:"window_hours"`
	ReplicaHours                  float64 `json:"replica_hours"`
	EstimatedUSD                  float64 `json:"estimated_usd"`
	SuccessfulSessionMinutes      float64 `json:"successful_session_minutes"`
	USDPerSuccessfulSessionMinute float64 `json:"usd_per_successful_session_minute"`
	WarmIdleUSDPerHour            float64 `json:"warm_idle_usd_per_hour"`
}

// Report is the harness output, bound to the exact workload by its hash.
type Report struct {
	WorkloadSHA256 string     `json:"workload_sha256"`
	StartedAt      time.Time  `json:"started_at"`
	EndedAt        time.Time  `json:"ended_at"`
	Summary        Summary    `json:"summary"`
	Usage          UsageCheck `json:"usage"`
	Cost           *Cost      `json:"cost,omitempty"`
	Sessions       []Result   `json:"sessions"`
}

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	return sorted[int(math.Ceil(p*float64(len(sorted))))-1]
}

// Build aggregates results, reconciles usage, and (when allocations are given) estimates cost.
func Build(w Workload, sha string, start, end time.Time, results []Result, usage []UsageRow, allocations []Allocation) Report {
	rep := Report{WorkloadSHA256: sha, StartedAt: start, EndedAt: end, Sessions: results}
	s := Summary{Total: len(results), Failures: map[string]int{}}
	var waits, firsts, gaps []float64
	connected := map[string]bool{}
	ok := map[string]bool{}
	for _, r := range results {
		if r.SessionID != "" {
			connected[r.SessionID] = true
			waits = append(waits, r.QueueWaitMS)
		}
		if r.Outcome == OutcomeOK {
			s.OK++
			ok[r.SessionID] = true
			firsts = append(firsts, r.FirstMediaMS)
			gaps = append(gaps, r.MaxGapMS)
		} else {
			s.Failures[r.Outcome]++
		}
	}
	if s.Total > 0 {
		s.SuccessRate = float64(s.OK) / float64(s.Total)
	}
	s.QueueWaitP50MS, s.QueueWaitP95MS = percentile(waits, 0.5), percentile(waits, 0.95)
	s.FirstMediaP50MS, s.FirstMediaP95MS = percentile(firsts, 0.5), percentile(firsts, 0.95)
	s.MaxReceiveGapP95 = percentile(gaps, 0.95)
	rep.Summary = s

	// Every connected session (whatever its outcome) must be metered exactly once; usage the
	// harness did not create inside its window is unattributed. Nothing is dropped.
	counts := map[string]int{}
	successMinutes := 0.0
	for _, u := range usage {
		if u.App != w.App {
			continue
		}
		counts[u.SessionID]++
		if !connected[u.SessionID] && !u.StartedAt.Before(start) && !u.StartedAt.After(end) {
			rep.Usage.Unattributed = append(rep.Usage.Unattributed, u.SessionID)
		}
		if ok[u.SessionID] && counts[u.SessionID] == 1 {
			successMinutes += u.SessionMinutes
		}
	}
	for id := range connected {
		switch counts[id] {
		case 0:
			rep.Usage.Missing = append(rep.Usage.Missing, id)
		case 1:
			rep.Usage.Matched++
		default:
			rep.Usage.Duplicate = append(rep.Usage.Duplicate, id)
		}
	}
	sort.Strings(rep.Usage.Missing)
	sort.Strings(rep.Usage.Duplicate)
	sort.Strings(rep.Usage.Unattributed)
	rep.Usage.Clean = len(rep.Usage.Missing)+len(rep.Usage.Duplicate)+len(rep.Usage.Unattributed) == 0

	if allocations != nil {
		window := end.Sub(start).Hours()
		replica := 0.0
		for _, a := range allocations {
			if a.App != w.App {
				continue
			}
			from, to := a.CreatedAt, end
			if a.State == "terminated" || a.State == "failed" || a.State == "absent" {
				to = a.UpdatedAt
			}
			from, to = maxTime(from, start), minTime(to, end)
			if to.After(from) {
				replica += to.Sub(from).Hours()
			}
		}
		c := &Cost{
			Basis:       "estimate from declared prices and the allocation ledger; not billing",
			WindowHours: window, ReplicaHours: replica, SuccessfulSessionMinutes: successMinutes,
			WarmIdleUSDPerHour: float64(w.MinWarm) * w.Prices.GPUHourUSD,
		}
		c.EstimatedUSD = replica*w.Prices.GPUHourUSD + window*w.Prices.ControlPlaneHourUSD
		if successMinutes > 0 {
			c.USDPerSuccessfulSessionMinute = c.EstimatedUSD / successMinutes
		}
		rep.Cost = c
	}
	return rep
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
