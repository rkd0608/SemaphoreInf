package provisioning

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSnapshotRefusesUnboundStaleAndIncompleteSupply(t *testing.T) {
	now := time.Now()
	scope := Scope{Provider: "test", Profile: "immutable", Placement: "zone", Epoch: 2}
	ready := Snapshot{Version: Version, Scope: scope, ObservedAt: now, ExpiresAt: now.Add(time.Minute), Facts: readyFacts(1)}
	if reason := ready.Reason(scope, now); reason != "" {
		t.Fatal(reason)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Snapshot)
	}{
		{"expired", func(s *Snapshot) { s.ExpiresAt = now }},
		{"future", func(s *Snapshot) { s.ObservedAt = now.Add(time.Second) }},
		{"long ttl", func(s *Snapshot) { s.ExpiresAt = now.Add(6 * time.Minute) }},
		{"old epoch", func(s *Snapshot) { s.Scope.Epoch-- }},
		{"other image profile", func(s *Snapshot) { s.Scope.Profile = "other" }},
		{"other provider", func(s *Snapshot) { s.Scope.Provider = "other" }},
		{"other zone", func(s *Snapshot) { s.Scope.Placement = "other" }},
		{"denied", func(s *Snapshot) { s.Facts.Account = Denied }},
		{"unknown quota", func(s *Snapshot) { s.Facts.Quota = Unknown }},
		{"zero headroom", func(s *Snapshot) { s.Facts.AvailableMachines = 0 }},
		{"negative headroom", func(s *Snapshot) { s.Facts.AvailableMachines = -1 }},
		{"failed", func(s *Snapshot) { s.Failed = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := ready
			tc.mutate(&s)
			if s.Reason(scope, now) == "" {
				t.Fatal("unsafe supply accepted")
			}
		})
	}
}

func TestOperatorQuotaExpiryOverridesPositiveSupplyCache(t *testing.T) {
	now := time.Now()
	scope := Scope{"digitalocean", "profile", "region", 1}
	s := Snapshot{Version: Version, Scope: scope, ObservedAt: now, ExpiresAt: now.Add(time.Minute), Facts: readyFacts(1), Evidence: Evidence{QuotaSource: "operator_receipt", ReceiptSHA256: strings.Repeat("a", 64), ObservedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Second)}}
	if s.Reason(scope, now) != "" {
		t.Fatal(s.Reason(scope, now))
	}
	if s.Reason(scope, now.Add(2*time.Second)) != "quota_evidence_stale" {
		t.Fatal("cached supply outlived its operator quota evidence")
	}
}

type observerFunc func(context.Context) (Facts, error)

func (f observerFunc) ObserveSupply(ctx context.Context) (Facts, error) { return f(ctx) }
func TestMonitorBoundsReadSanitizesFailureAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m, err := NewMonitor(Scope{"fixture", "profile", "zone", 1}, observerFunc(func(ctx context.Context) (Facts, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 15*time.Second {
			t.Error("unbounded read")
		}
		return readyFacts(20), errors.New("private-provider-message-and-token")
	}))
	if err != nil {
		t.Fatal(err)
	}
	if m.Reason(time.Now()) != "unobserved" {
		t.Fatal("new monitor was ready")
	}
	if err := m.Run(ctx, func(_ context.Context, s Snapshot) error {
		if !s.Failed || s.Facts.Account != Unknown || s.Facts.AvailableMachines != 0 {
			t.Error("failed partial result retained")
		}
		cancel()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if m.Reason(time.Now()) != "observation_failed" {
		t.Fatal(m.Snapshot())
	}
}

func TestMonitorDoesNotPublishAfterPersistenceFence(t *testing.T) {
	m, _ := NewMonitor(Scope{"fixture", "profile", "zone", 1}, observerFunc(func(context.Context) (Facts, error) { return readyFacts(1), nil }))
	fenced := errors.New("fenced")
	if err := m.Run(t.Context(), func(context.Context, Snapshot) error { return fenced }); !errors.Is(err, fenced) {
		t.Fatal(err)
	}
	if m.Reason(time.Now()) == "" {
		t.Fatal("fenced observer authorized start")
	}
}

func readyFacts(machines int64) Facts {
	return Facts{Account: Ready, Image: Ready, Quota: Ready, Offered: Ready, AvailableMachines: machines}
}

func TestPhysicalStockIsSeparateFromQuotaAndNotAReservation(t *testing.T) {
	now := time.Now()
	scope := Scope{"fixture", "profile", "zone", 1}
	for _, state := range []State{"", Unknown, Ready, Denied, "invalid"} {
		f := readyFacts(8)
		f.Capacity = state
		s := Snapshot{Version: Version, Scope: scope, ObservedAt: now, ExpiresAt: now.Add(time.Minute), Facts: f}
		want := ""
		if state == Denied {
			want = "capacity_denied"
		}
		if state == "invalid" {
			want = "observation_failed"
		}
		if got := s.Reason(scope, now); got != want {
			t.Fatalf("%q: %q != %q", state, got, want)
		}
		if state != "invalid" {
			s.Facts.AvailableMachines = 0
			if s.Reason(scope, now) != "quota_exhausted" {
				t.Fatal("stock overrode exhausted quota")
			}
		}
	}
}
