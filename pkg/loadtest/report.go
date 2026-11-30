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
	EndedAt        time.Time `json:"ended_at"`
	Unconnected    bool      `json:"unconnected,omitempty"`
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
	Total, OK           int
	Failures            map[string]int `json:"failures"`
	SuccessRate         float64        `json:"success_rate"`
	Offered             int            `json:"offered"`
	Admitted            int            `json:"admitted"`
	AdmittedSuccessRate float64        `json:"admitted_success_rate"`
	PlannedAbandons     int            `json:"planned_abandons"`
	PlannedDrops        int            `json:"planned_drops"`
	StateLosses         int            `json:"state_losses"`
	FailedMinutes       float64        `json:"failed_minutes"`
	DeniedMinutes       float64        `json:"denied_minutes"`
	Admission           Distribution   `json:"admission_ms"`
	SignalingAttach     Distribution   `json:"signaling_attach_ms"`
	PeerReady           Distribution   `json:"peer_ready_ms"`
	FirstUseful         Distribution   `json:"first_useful_ms"`
	ReceiveGap          Distribution   `json:"max_receive_gap_ms"`
	QueueWaitP50MS      float64        `json:"queue_wait_p50_ms"`
	QueueWaitP95MS      float64        `json:"queue_wait_p95_ms"`
	FirstMediaP50MS     float64        `json:"first_media_p50_ms"`
	FirstMediaP95MS     float64        `json:"first_media_p95_ms"`
	MaxReceiveGapP95    float64        `json:"max_receive_gap_p95_ms"`
}

type Distribution struct {
	Samples int     `json:"samples"`
	P50     float64 `json:"p50"`
	P95     float64 `json:"p95"`
	P99     float64 `json:"p99"`
	Max     float64 `json:"max"`
}

// UsageCheck is the exactly-once reconciliation of harness sessions against metered usage.
type UsageCheck struct {
	ReadFailed                 bool               `json:"read_failed,omitempty"`
	Matched                    int                `json:"matched"`
	Missing                    []string           `json:"missing"`
	Duplicate                  []string           `json:"duplicate"`
	DuplicateAttemptIDs        []string           `json:"duplicate_attempt_ids"`
	Unattributed               []string           `json:"unattributed"`
	UnexpectedUnconnected      []string           `json:"unexpected_unconnected"`
	UnexpectedConnected        []string           `json:"unexpected_connected"`
	ClientDurationDeltaSeconds map[string]float64 `json:"client_duration_delta_seconds,omitempty"`
	EndReasons                 map[string]string  `json:"end_reasons,omitempty"`
	Clean                      bool               `json:"clean"`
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
	WorkloadSHA256  string                     `json:"workload_sha256"`
	ArrivalSHA256   string                     `json:"arrival_sha256,omitempty"`
	StartedAt       time.Time                  `json:"started_at"`
	EndedAt         time.Time                  `json:"ended_at"`
	Summary         Summary                    `json:"summary"`
	Usage           UsageCheck                 `json:"usage"`
	Cost            *Cost                      `json:"cost,omitempty"`
	Sessions        []Result                   `json:"sessions"`
	Generator       Generator                  `json:"generator"`
	Timing          *TimingSummary             `json:"timing,omitempty"`
	DirectWebSocket *DirectWebSocketComparison `json:"direct_websocket,omitempty"`
	DirectStream    *DirectStreamComparison    `json:"direct_stream,omitempty"`
}

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	return sorted[int(math.Ceil(p*float64(len(sorted))))-1]
}

func distribution(values []float64) Distribution {
	if len(values) == 0 {
		return Distribution{}
	}
	sort.Float64s(values)
	at := func(p float64) float64 { return values[int(math.Ceil(p*float64(len(values))))-1] }
	return Distribution{Samples: len(values), P50: at(.50), P95: at(.95), P99: at(.99), Max: values[len(values)-1]}
}

// Build aggregates results, reconciles usage, and (when allocations are given) estimates cost.
func Build(w Workload, sha string, start, end time.Time, results []Result, usage []UsageRow, allocations []Allocation) Report {
	rep := Report{WorkloadSHA256: sha, StartedAt: start, EndedAt: end, Sessions: results, Generator: generatorStats(results, nil)}
	rep.ArrivalSHA256 = w.ArrivalSHA256()
	s := Summary{Total: len(results), Failures: map[string]int{}}
	var firsts, gaps, admission, attach, peerReady, useful, observedGaps []float64
	connected := map[string]Result{}
	duplicateAttempts := map[string]bool{}
	for _, r := range results {
		if r.SessionID != "" {
			if _, seen := connected[r.SessionID]; seen {
				duplicateAttempts[r.SessionID] = true
			}
			connected[r.SessionID] = r
			// A session refused after admission (its ID came with the refusal) has no wait.
			if r.Outcome != OutcomeRefused {
				admission = append(admission, r.QueueWaitMS)
			}
		}
		if w.Transport == "webrtc" && !r.AdmittedAt.IsZero() && !r.UpgradedAt.IsZero() {
			attach = append(attach, ms(r.UpgradedAt.Sub(r.AdmittedAt)))
			if !r.PeerReadyAt.IsZero() {
				peerReady = append(peerReady, ms(r.PeerReadyAt.Sub(r.UpgradedAt)))
			}
		}
		if !r.FirstMediaAt.IsZero() {
			if !r.FirstInputAt.IsZero() {
				useful = append(useful, r.FirstUsefulMS)
			}
			observedGaps = append(observedGaps, r.MaxGapMS)
		}
		if r.StateLost {
			s.StateLosses++
		}
		switch r.Outcome {
		case OutcomeAbandoned:
			s.PlannedAbandons++
			continue
		case OutcomePlannedDrop:
			s.PlannedDrops++
			continue
		case OutcomeGeneratorLimited, OutcomeCancelled:
			s.Failures[r.Outcome]++
			continue
		}
		s.Offered++
		if r.SessionID != "" {
			s.Admitted++
		}
		if r.Outcome == OutcomeOK {
			s.OK++
			firsts = append(firsts, r.FirstMediaMS)
			gaps = append(gaps, r.MaxGapMS)
		} else {
			s.Failures[r.Outcome]++
			if r.Outcome == OutcomeRefused {
				s.DeniedMinutes += r.PlannedSeconds / 60
			} else if r.SessionID != "" {
				s.FailedMinutes += max(0, r.PlannedSeconds-r.HealthySeconds) / 60
			}
		}
	}
	if s.Offered > 0 {
		s.SuccessRate = float64(s.OK) / float64(s.Offered)
	}
	if s.Admitted > 0 {
		s.AdmittedSuccessRate = float64(s.OK) / float64(s.Admitted)
	}
	s.Admission, s.FirstUseful, s.ReceiveGap = distribution(admission), distribution(useful), distribution(observedGaps)
	s.SignalingAttach, s.PeerReady = distribution(attach), distribution(peerReady)
	s.QueueWaitP50MS, s.QueueWaitP95MS = s.Admission.P50, s.Admission.P95
	s.FirstMediaP50MS, s.FirstMediaP95MS = percentile(firsts, 0.5), percentile(firsts, 0.95)
	s.MaxReceiveGapP95 = percentile(gaps, 0.95)
	rep.Summary = s
	rep.Timing = summarizeTiming(results)

	// Every connected session (whatever its outcome) must be metered exactly once; usage the
	// harness did not create inside its window is unattributed. Nothing is dropped.
	rows := map[string]UsageRow{}
	counts := map[string]int{}
	successMinutes := 0.0
	for _, u := range usage {
		if u.App != w.App {
			continue
		}
		counts[u.SessionID]++
		rows[u.SessionID] = u
		if _, offered := connected[u.SessionID]; !offered && !u.StartedAt.Before(start) && !u.StartedAt.After(end) {
			rep.Usage.Unattributed = append(rep.Usage.Unattributed, u.SessionID)
		}
	}
	for id, r := range connected {
		switch counts[id] {
		case 0:
			rep.Usage.Missing = append(rep.Usage.Missing, id)
		case 1:
			u := rows[id]
			if r.ExpectUnconnected && !u.Unconnected {
				rep.Usage.UnexpectedConnected = append(rep.Usage.UnexpectedConnected, id)
				continue
			}
			if u.Unconnected && (r.Outcome == OutcomeOK || r.Outcome == OutcomePlannedDrop || !r.FirstMediaAt.IsZero()) {
				rep.Usage.UnexpectedUnconnected = append(rep.Usage.UnexpectedUnconnected, id)
				continue
			}
			rep.Usage.Matched++
			if u.Reason != "" {
				if rep.Usage.EndReasons == nil {
					rep.Usage.EndReasons = map[string]string{}
				}
				rep.Usage.EndReasons[id] = u.Reason
			}
			if !u.Unconnected && !r.UpgradedAt.IsZero() && !r.ServiceEndedAt.IsZero() {
				if rep.Usage.ClientDurationDeltaSeconds == nil {
					rep.Usage.ClientDurationDeltaSeconds = map[string]float64{}
				}
				rep.Usage.ClientDurationDeltaSeconds[id] = math.Abs(u.SessionMinutes*60 - r.ServiceEndedAt.Sub(r.UpgradedAt).Seconds())
			}
			if r.Outcome == OutcomeOK {
				successMinutes += u.SessionMinutes
			}
		default:
			rep.Usage.Duplicate = append(rep.Usage.Duplicate, id)
		}
	}
	for id := range duplicateAttempts {
		rep.Usage.DuplicateAttemptIDs = append(rep.Usage.DuplicateAttemptIDs, id)
	}
	sort.Strings(rep.Usage.Missing)
	sort.Strings(rep.Usage.Duplicate)
	sort.Strings(rep.Usage.DuplicateAttemptIDs)
	sort.Strings(rep.Usage.Unattributed)
	sort.Strings(rep.Usage.UnexpectedUnconnected)
	sort.Strings(rep.Usage.UnexpectedConnected)
	rep.Usage.Clean = len(rep.Usage.Missing)+len(rep.Usage.Duplicate)+len(rep.Usage.DuplicateAttemptIDs)+len(rep.Usage.Unattributed)+
		len(rep.Usage.UnexpectedUnconnected)+len(rep.Usage.UnexpectedConnected) == 0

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
