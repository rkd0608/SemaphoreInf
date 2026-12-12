// Package provisioning defines provider-neutral, bounded supply observations. Observations
// are advisory gates for new machines; they never release an existing allocation reservation.
package provisioning

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

const Version = 1

// A process can observe at most four providers concurrently, including queued refreshes.
var readSlots = make(chan struct{}, 4)

type State string

const (
	Unknown State = "unknown"
	Ready   State = "ready"
	Denied  State = "denied"
)

// Facts contain only fixed states and integer counts, never provider error text or credentials.
// Offered describes the product in this zone, not a guarantee of physical stock.
type Facts struct {
	Account State `json:"account"`
	Image   State `json:"image"`
	Quota   State `json:"quota"`
	Offered State `json:"offered"`
	// Capacity is an optional, fresh physical-stock observation. Empty/unknown
	// permits a bounded attempt; a definitive denial blocks new creates. Positive
	// stock is not a reservation and is never counted as exact fleet inventory.
	Capacity          State `json:"capacity,omitempty"`
	AvailableMachines int64 `json:"available_machines"`
}

func (f Facts) Validate() error {
	for _, s := range []State{f.Account, f.Image, f.Quota, f.Offered} {
		if s != Unknown && s != Ready && s != Denied {
			return errors.New("invalid supply state")
		}
	}
	if f.AvailableMachines < 0 {
		return errors.New("invalid supply count")
	}
	if f.Capacity != "" && f.Capacity != Unknown && f.Capacity != Ready && f.Capacity != Denied {
		return errors.New("invalid capacity state")
	}
	return nil
}

// Scope binds a result to one immutable launch configuration and one controller incarnation.
type Scope struct {
	Provider  string `json:"provider"`
	Profile   string `json:"profile"`
	Placement string `json:"placement"`
	Epoch     int64  `json:"epoch"`
}

func (s Scope) Valid() bool {
	return s.Provider != "" && len(s.Provider) <= 32 && s.Profile != "" && len(s.Profile) <= 512 && s.Placement != "" && len(s.Placement) <= 1024 && s.Epoch > 0 && !strings.ContainsAny(s.Provider+s.Profile+s.Placement, "\x00\r\n\t")
}

type Snapshot struct {
	Version    int       `json:"version"`
	Scope      Scope     `json:"scope"`
	ObservedAt time.Time `json:"observed_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	Facts      Facts     `json:"facts"`
	Failed     bool      `json:"failed"`
	Evidence   Evidence  `json:"evidence,omitzero"`
}

type Evidence struct {
	QuotaSource   string    `json:"quota_source"`
	ReceiptSHA256 string    `json:"receipt_sha256,omitempty"`
	ObservedAt    time.Time `json:"observed_at,omitzero"`
	ExpiresAt     time.Time `json:"expires_at,omitzero"`
}
type EvidenceObserver interface{ SupplyEvidence() Evidence }

// Reason returns a fixed diagnostic. Unknown actual stock may still be attempted: only a
// definitive provider refusal proves a create impossible. Required facts must be fresh.
func (s Snapshot) Reason(scope Scope, now time.Time) string {
	if s.Version != Version || s.Scope != scope || !scope.Valid() {
		return "unobserved"
	}
	if s.ObservedAt.After(now) || !now.Before(s.ExpiresAt) || s.ExpiresAt.Sub(s.ObservedAt) > 5*time.Minute {
		return "stale"
	}
	if s.Failed || s.Facts.Validate() != nil {
		return "observation_failed"
	}
	if s.Facts.Quota == Ready && s.Evidence.QuotaSource == "operator_receipt" {
		e := s.Evidence
		if !evidenceDigest.MatchString(e.ReceiptSHA256) || e.ObservedAt.After(now) || !now.Before(e.ExpiresAt) || e.ExpiresAt.Sub(e.ObservedAt) > 24*time.Hour {
			return "quota_evidence_stale"
		}
	}
	for _, v := range []struct {
		name  string
		state State
	}{{"account", s.Facts.Account}, {"image", s.Facts.Image}, {"quota", s.Facts.Quota}, {"offering", s.Facts.Offered}} {
		if v.state != Ready {
			return v.name + "_" + string(v.state)
		}
	}
	if s.Facts.AvailableMachines == 0 {
		return "quota_exhausted"
	}
	if s.Facts.Capacity == Denied {
		return "capacity_denied"
	}
	return ""
}

// Observer performs read-only provider calls with the supplied deadline. Implementations
// must fully read bounded pagination or return an error, without partial ready results.
type Observer interface {
	ObserveSupply(context.Context) (Facts, error)
}

// Monitor owns one observer loop. It never runs on session admission or the scale hot path.
// One in-flight read per profile, bounded timeout, fixed refresh and expiry prevent storms.
type Monitor struct {
	scope    Scope
	observer Observer
	mu       sync.RWMutex
	snapshot Snapshot
}

func (m *Monitor) Scope() Scope { return m.scope }

func NewMonitor(scope Scope, observer Observer) (*Monitor, error) {
	if !scope.Valid() || observer == nil {
		return nil, errors.New("supply monitor requires a bound scope and observer")
	}
	return &Monitor{scope: scope, observer: observer}, nil
}

func (m *Monitor) Snapshot() Snapshot          { m.mu.RLock(); defer m.mu.RUnlock(); return m.snapshot }
func (m *Monitor) Reason(now time.Time) string { return m.Snapshot().Reason(m.scope, now) }

// Run publishes even failed reads, replacing previous positives immediately. Persistence
// errors abort the loop so a fenced controller cannot keep publishing observations.
func (m *Monitor) Run(ctx context.Context, publish func(context.Context, Snapshot) error) error {
	for {
		started := time.Now()
		call, cancel := context.WithTimeout(ctx, 15*time.Second)
		var facts Facts
		var err error
		select {
		case readSlots <- struct{}{}:
			facts, err = m.observer.ObserveSupply(call)
			<-readSlots
		case <-call.Done():
			err = call.Err()
		}
		cancel()
		if ctx.Err() != nil {
			return nil
		}
		s := Snapshot{Version: Version, Scope: m.scope, ObservedAt: started, ExpiresAt: started.Add(time.Minute), Facts: facts, Failed: err != nil || facts.Validate() != nil}
		s.Evidence = Evidence{QuotaSource: "provider_api"}
		if provider, ok := m.observer.(EvidenceObserver); ok {
			s.Evidence = provider.SupplyEvidence()
		}
		if s.Failed {
			s.Facts = Facts{Account: Unknown, Image: Unknown, Quota: Unknown, Offered: Unknown}
		}
		// Publish in memory only after the durable epoch fence accepts the observation.
		if publish != nil {
			persist, stop := context.WithTimeout(ctx, 5*time.Second)
			err := publish(persist, s)
			stop()
			if err != nil {
				m.mu.Lock()
				m.snapshot = Snapshot{}
				m.mu.Unlock()
				return err
			}
		}
		m.mu.Lock()
		m.snapshot = s
		m.mu.Unlock()
		timer := time.NewTimer(30 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}
