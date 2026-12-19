package appdir

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

type fakeHoldings struct {
	held  map[string]HostHoldings
	err   error
	asked []string
}

func (f *fakeHoldings) Holdings(_ context.Context, org, revision string, hosts []string) (map[string]HostHoldings, error) {
	if org == "" || revision == "" {
		return nil, ErrInvalid
	}
	f.asked = slices.Clone(hosts)
	return f.held, f.err
}

func warmHosts() []hostCandidate {
	return []hostCandidate{
		{id: "h-cold", order: 0, free: 1},
		{id: "h-files", order: 1, free: 4},
		{id: "h-snap-big", order: 2, free: 8},
		{id: "h-snap", order: 3, free: 2},
		{id: "h-full", order: 4, free: 0},
	}
}

func warmIDs(c []hostCandidate) []string {
	out := make([]string, len(c))
	for i, h := range c {
		out[i] = h.id
	}
	return out
}

var catalogOnly = func(req CreateRequest) bool { return req.App == "catalog-tts" }

func TestWarmPlacementTierOrder(t *testing.T) {
	h := &fakeHoldings{held: map[string]HostHoldings{
		"h-files": {Files: true}, "h-snap-big": {Snapshot: true, Files: true}, "h-snap": {Snapshot: true, Files: true},
	}}
	w := &WarmPlacement{Enabled: true, Holdings: h, SnapshotAllowed: catalogOnly}
	req := CreateRequest{Organization: "org", Revision: "rev-1", App: "catalog-tts"}
	plan := w.Plan(context.Background(), req, "H100", warmHosts(), 1)
	got := make([]string, len(plan.Hosts))
	kinds := make([]PlacementKind, len(plan.Hosts))
	for i, c := range plan.Hosts {
		got[i], kinds[i] = c.Host.id, c.Kind
	}
	// Snapshot hosts first (best fit inside the tier: 2 free before 8), then files, then cold;
	// the full host never appears.
	if want := []string{"h-snap", "h-snap-big", "h-files", "h-cold"}; !slices.Equal(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
	if want := []PlacementKind{PlacementSnapshotHost, PlacementSnapshotHost, PlacementFileHost, PlacementColdHost}; !slices.Equal(kinds, want) {
		t.Errorf("kinds %v, want %v", kinds, want)
	}
	if plan.Hosts[0].Expected != DefaultExpectedStarts[PlacementSnapshotHost] || plan.NewVM != DefaultExpectedStarts[PlacementNewVM] {
		t.Errorf("default estimates not applied: %+v new VM %v", plan.Hosts[0], plan.NewVM)
	}
	if slices.Contains(h.asked, "h-full") {
		t.Error("holdings were asked about a host that cannot fit")
	}
}

func TestWarmPlacementSnapshotTierNeedsPermission(t *testing.T) {
	h := &fakeHoldings{held: map[string]HostHoldings{"h-snap": {Snapshot: true}, "h-files": {Files: true}}}
	for name, w := range map[string]*WarmPlacement{
		"nil policy":        {Enabled: true, Holdings: h},
		"customer revision": {Enabled: true, Holdings: h, SnapshotAllowed: catalogOnly},
	} {
		plan := w.Plan(context.Background(), CreateRequest{Organization: "org", Revision: "rev-1", App: "customer-app"}, "H100", warmHosts(), 1)
		for _, c := range plan.Hosts {
			if c.Kind == PlacementSnapshotHost {
				t.Errorf("%s: snapshot tier used: %+v", name, c)
			}
			if c.Host.id == "h-snap" && c.Kind != PlacementFileHost {
				t.Errorf("%s: a snapshot host without permission should still count as holding files: %+v", name, c)
			}
		}
	}
}

func TestWarmPlacementMeasuredEstimatesOrderWithinTier(t *testing.T) {
	m := &MeasuredStarts{MinSamples: 3}
	for _, d := range []time.Duration{20, 22, 30} {
		if err := m.Record("rev-1", "H100", PlacementFileHost, d*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	h := &fakeHoldings{held: map[string]HostHoldings{"h-files": {Files: true}}}
	w := &WarmPlacement{Enabled: true, Holdings: h, Estimates: m}
	plan := w.Plan(context.Background(), CreateRequest{Organization: "org", Revision: "rev-1"}, "H100", warmHosts(), 1)
	if plan.Hosts[0].Host.id != "h-files" || plan.Hosts[0].Expected != 30*time.Second {
		t.Errorf("measured p95 not used: %+v", plan.Hosts[0])
	}
	if plan.Hosts[1].Expected != DefaultExpectedStarts[PlacementColdHost] {
		t.Errorf("unmeasured tier lost its default: %+v", plan.Hosts[1])
	}
	// Another GPU type has no samples and falls back to defaults.
	plan = w.Plan(context.Background(), CreateRequest{Organization: "org", Revision: "rev-1"}, "L40S", warmHosts(), 1)
	if plan.Hosts[0].Expected != DefaultExpectedStarts[PlacementFileHost] {
		t.Errorf("estimate leaked across GPU types: %+v", plan.Hosts[0])
	}
}

func TestWarmPlacementHoldingsOutageFallsBackToBestFit(t *testing.T) {
	h := &fakeHoldings{err: errors.New("holdings store down")}
	w := &WarmPlacement{Enabled: true, Holdings: h}
	plan := w.Plan(context.Background(), CreateRequest{Organization: "org", Revision: "rev-1"}, "H100", warmHosts(), 1)
	if plan.HoldingsErr == nil {
		t.Error("holdings outage not recorded")
	}
	got := make([]string, len(plan.Hosts))
	for i, c := range plan.Hosts {
		got[i] = c.Host.id
		if c.Kind != PlacementColdHost {
			t.Errorf("host %s placed as %s during an outage", c.Host.id, c.Kind)
		}
	}
	if want := warmIDs(rankHosts(warmHosts(), 1)); !slices.Equal(got, want) {
		t.Errorf("outage order %v, want best fit %v", got, want)
	}
}

func TestOrderHostsInactiveIsBestFit(t *testing.T) {
	want := warmIDs(rankHosts(warmHosts(), 2))
	h := &fakeHoldings{held: map[string]HostHoldings{"h-cold": {Snapshot: true}}}
	for name, w := range map[string]*WarmPlacement{
		"nil":         nil,
		"disabled":    {Enabled: false, Holdings: h},
		"no holdings": {Enabled: true},
	} {
		if got := warmIDs(w.orderHosts(context.Background(), CreateRequest{Organization: "o", Revision: "r"}, "H100", warmHosts(), 2)); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	w := &WarmPlacement{Enabled: true, Holdings: &fakeHoldings{held: map[string]HostHoldings{"h-snap-big": {Files: true}}}}
	got := warmIDs(w.orderHosts(context.Background(), CreateRequest{Organization: "o", Revision: "r"}, "H100", warmHosts(), 2))
	if got[0] != "h-snap-big" || len(got) != len(want) {
		t.Errorf("active order %v", got)
	}
	if got := warmIDs((&WarmPlacement{Enabled: true, Holdings: h}).orderHosts(context.Background(), CreateRequest{Organization: "o", Revision: "r"}, "H100", warmHosts(), 16)); len(got) != 0 {
		t.Errorf("no host fits 16 GPUs, got %v", got)
	}
}

func TestMeasuredStarts(t *testing.T) {
	m := &MeasuredStarts{Window: 20}
	if _, ok := m.ExpectedStart("r", "H100", PlacementSnapshotHost); ok {
		t.Error("estimate without samples")
	}
	for i := 1; i <= 25; i++ {
		if err := m.Record("r", "H100", PlacementSnapshotHost, time.Duration(i)*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	// Window 20 keeps samples 6..25; p95 of 20 values is the 19th: 24 s.
	if d, ok := m.ExpectedStart("r", "H100", PlacementSnapshotHost); !ok || d != 24*time.Second {
		t.Errorf("p95 %v %v", d, ok)
	}
	for _, bad := range []struct {
		kind PlacementKind
		d    time.Duration
		rev  string
	}{{"other", time.Second, "r"}, {PlacementNewVM, 0, "r"}, {PlacementNewVM, 25 * time.Hour, "r"}, {PlacementNewVM, time.Second, ""}} {
		if err := m.Record(bad.rev, "H100", bad.kind, bad.d); err == nil {
			t.Errorf("bad sample %+v accepted", bad)
		}
	}
}

func TestWarmPlacementFlag(t *testing.T) {
	for v, want := range map[string]bool{"1": true, "true": true, "": false, "no": false} {
		t.Setenv(WarmPlacementFlagEnv, v)
		if WarmPlacementEnabledFromEnv() != want {
			t.Errorf("%q: want %v", v, want)
		}
	}
	t.Setenv(WarmPlacementFlagEnv, "")
	p := &HostPoolProvider{}
	w := &WarmPlacement{Enabled: true, Holdings: &fakeHoldings{}}
	if err := p.SetWarmPlacement(w); err != nil {
		t.Fatal(err)
	}
	if p.warm.active() {
		t.Error("warm placement active without the flag")
	}
	t.Setenv(WarmPlacementFlagEnv, "1")
	w2 := &WarmPlacement{Enabled: true, Holdings: &fakeHoldings{}}
	if err := p.SetWarmPlacement(w2); err != nil || !p.warm.active() {
		t.Errorf("flag on: %v active=%v", err, p.warm.active())
	}
	if err := p.SetWarmPlacement(&WarmPlacement{Enabled: true}); err == nil {
		t.Error("warm placement without holdings accepted")
	}
	if err := p.SetWarmPlacement(nil); err == nil {
		t.Error("nil warm placement accepted")
	}
}

// stuckHoldings never answers and ignores its context.
type stuckHoldings struct{ release chan struct{} }

func (s stuckHoldings) Holdings(context.Context, string, string, []string) (map[string]HostHoldings, error) {
	<-s.release
	return map[string]HostHoldings{"h-files": {Files: true}}, nil
}

func TestWarmPlacementHoldingsTimeout(t *testing.T) {
	stuck := stuckHoldings{release: make(chan struct{})}
	defer close(stuck.release)
	w := &WarmPlacement{Enabled: true, Holdings: stuck, HoldingsTimeout: 50 * time.Millisecond}
	req := CreateRequest{Organization: "org", Revision: "rev-1"}
	start := time.Now()
	plan := w.Plan(context.Background(), req, "H100", warmHosts(), 1)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("plan waited %s for a stuck holdings lookup", elapsed)
	}
	if !errors.Is(plan.HoldingsErr, context.DeadlineExceeded) {
		t.Errorf("holdings error %v", plan.HoldingsErr)
	}
	for _, c := range plan.Hosts {
		if c.Kind != PlacementColdHost {
			t.Errorf("host %s placed as %s without holdings", c.Host.id, c.Kind)
		}
	}
	if len(plan.Hosts) != 4 {
		t.Errorf("best-fit fallback lost hosts: %d", len(plan.Hosts))
	}
}
