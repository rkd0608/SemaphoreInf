package loadtest

import (
	"errors"
	"math"
	"math/rand/v2"
	"time"
)

// Profile enables open-loop arrivals and a repeatable mixture of client behaviors.
type Profile struct {
	Seed              uint64              `json:"seed"`
	Arrival           string              `json:"arrival"`
	BurstSize         int                 `json:"burst_size,omitempty"`
	Length            *LengthDistribution `json:"length,omitempty"`
	AbandonPercent    float64             `json:"abandon_percent,omitempty"`
	ReconnectPercent  float64             `json:"reconnect_percent,omitempty"`
	LateAttachPercent float64             `json:"late_attach_percent,omitempty"`
	ReconnectDelayMS  int                 `json:"reconnect_delay_ms,omitempty"`
}

type LengthDistribution struct {
	Kind          string  `json:"kind"`
	MinSeconds    float64 `json:"min_seconds"`
	MaxSeconds    float64 `json:"max_seconds"`
	MedianSeconds float64 `json:"median_seconds,omitempty"`
	P90Seconds    float64 `json:"p90_seconds,omitempty"`
}

func (p Profile) validate(w Workload) error {
	switch p.Arrival {
	case "fixed":
		if p.BurstSize != 0 {
			return errors.New("workload: burst_size requires burst arrivals")
		}
	case "poisson":
		if w.ArrivalIntervalMS <= 0 || p.BurstSize != 0 {
			return errors.New("workload: Poisson arrivals need a positive mean interval")
		}
	case "burst":
		if w.ArrivalIntervalMS <= 0 || p.BurstSize < 2 || p.BurstSize > w.Sessions {
			return errors.New("workload: burst arrivals need a positive interval and a burst_size from 2 to sessions")
		}
	default:
		return errors.New("workload: profile arrival must be fixed, poisson or burst")
	}
	if !(p.AbandonPercent >= 0 && p.ReconnectPercent >= 0 && p.LateAttachPercent >= 0 &&
		p.AbandonPercent+p.ReconnectPercent+p.LateAttachPercent <= 100) ||
		p.ReconnectDelayMS < 0 || p.ReconnectDelayMS > 3600*1000 {
		return errors.New("workload: behavior percentages must sum to at most 100 and reconnect delay must be 0 to 3600000 ms")
	}
	if p.LateAttachPercent > 0 && (w.Transport != "webrtc" || w.DialTimeoutS <= 29) {
		return errors.New("workload: late attachments require WebRTC and dial_timeout_s above 29")
	}
	if d := p.Length; d != nil {
		if w.SessionSeconds != 0 || !(d.MinSeconds >= .001 && d.MinSeconds < d.MaxSeconds && d.MaxSeconds <= 24*3600) {
			return errors.New("workload: distributed length requires min_seconds < max_seconds and omits session_seconds")
		}
		switch d.Kind {
		case "uniform":
			if d.MedianSeconds != 0 || d.P90Seconds != 0 {
				return errors.New("workload: uniform length uses its bounds")
			}
		case "lognormal":
			if !(d.MinSeconds <= d.MedianSeconds && d.MedianSeconds < d.P90Seconds && d.P90Seconds <= d.MaxSeconds) {
				return errors.New("workload: lognormal length requires min <= median < p90 <= max")
			}
		default:
			return errors.New("workload: length kind must be uniform or lognormal")
		}
	}
	return nil
}

type behavior int

const (
	serveSession behavior = iota
	abandonSession
	dropSession
)

type sessionPlan struct {
	offset, duration time.Duration
	behavior         behavior
	attachDelayMS    int
}

// Plans are drawn before the run so goroutine scheduling cannot change the workload.
func (w Workload) plan() []sessionPlan {
	plans := make([]sessionPlan, w.Sessions)
	if w.Arrivals != nil {
		for i, a := range w.Arrivals {
			plans[i] = sessionPlan{offset: time.Duration(a.OffsetMS) * time.Millisecond, duration: time.Duration(a.DurationMS) * time.Millisecond}
		}
		return plans
	}
	interval := time.Duration(w.ArrivalIntervalMS) * time.Millisecond
	fixedLength := time.Duration(w.SessionSeconds * float64(time.Second))
	p := w.Profile
	if p == nil {
		for i := range plans {
			plans[i].duration = fixedLength
		}
		return plans
	}
	arrivals := rand.New(rand.NewPCG(p.Seed, 1))
	lengths := rand.New(rand.NewPCG(p.Seed, 2))
	behaviors := rand.New(rand.NewPCG(p.Seed, 3))
	attachments := rand.New(rand.NewPCG(p.Seed, 4))
	var offset time.Duration
	for i := range plans {
		if i > 0 {
			switch p.Arrival {
			case "poisson":
				offset += time.Duration(arrivals.ExpFloat64() * float64(interval))
			case "burst":
				if i%p.BurstSize == 0 {
					offset += interval
				}
			default:
				offset += interval
			}
		}
		plans[i] = sessionPlan{offset: offset, duration: fixedLength}
		if p.Length != nil {
			plans[i].duration = p.Length.sample(lengths)
		}
		draw := 100 * behaviors.Float64()
		switch {
		case draw < p.AbandonPercent:
			plans[i].behavior = abandonSession
		case draw < p.AbandonPercent+p.ReconnectPercent:
			plans[i].behavior = dropSession
		case draw < p.AbandonPercent+p.ReconnectPercent+p.LateAttachPercent:
			plans[i].attachDelayMS = 25000 + attachments.IntN(4001)
		}
	}
	return plans
}

func (d LengthDistribution) sample(r *rand.Rand) time.Duration {
	var seconds float64
	if d.Kind == "uniform" {
		seconds = d.MinSeconds + r.Float64()*(d.MaxSeconds-d.MinSeconds)
	} else {
		// The standard normal's 90th percentile sets the untruncated log-normal spread.
		sigma := math.Log(d.P90Seconds/d.MedianSeconds) / 1.2815515655446004
		seconds = d.MedianSeconds * math.Exp(sigma*r.NormFloat64())
	}
	return time.Duration(min(max(seconds, d.MinSeconds), d.MaxSeconds) * float64(time.Second))
}
