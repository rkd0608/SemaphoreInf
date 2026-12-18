package appdir

import (
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func demandFor(held, waiters, capacity, minWarm, headroom int) preparedDemand {
	var d preparedDemand
	d.rec.TenantID, d.rec.App = "org_a", "app"
	d.held, d.waiters = held, waiters
	d.spec = appspec.Spec{SessionsPerReplica: capacity, Scaling: appspec.Scaling{MinWarm: minWarm, MaxReplicas: 64, HeadroomPercent: headroom}}
	return d
}

// The policy's zero value asks for exactly what it did before; each input adds only its part.
func TestDesiredReplicas(t *testing.T) {
	key := refusalKey{"org_a", "app"}
	cases := []struct {
		name    string
		d       preparedDemand
		signals demandSignals
		policy  DemandPolicy
		want    int
	}{
		{"today", demandFor(3, 1, 2, 1, 0), demandSignals{}, DemandPolicy{}, 2},
		{"warm floor", demandFor(0, 0, 2, 1, 0), demandSignals{}, DemandPolicy{}, 1},
		{"refusals add demand", demandFor(2, 0, 2, 0, 0), demandSignals{refusals: map[refusalKey]float64{key: 1.2}}, DemandPolicy{RefusalDemand: true}, 2},
		{"refusals step is capped", demandFor(2, 0, 1, 0, 0), demandSignals{refusals: map[refusalKey]float64{key: 50}}, DemandPolicy{RefusalDemand: true, RefusalMaxStep: 3}, 5},
		{"app headroom", demandFor(10, 0, 4, 0, 20), demandSignals{}, DemandPolicy{}, 3},
		{"no headroom with nothing held", demandFor(0, 0, 4, 0, 20), demandSignals{}, DemandPolicy{}, 0},
		{"catalog tier floor and headroom", demandFor(5, 0, 5, 0, 0), demandSignals{tiers: map[string]string{"app": "tuned"}},
			DemandPolicy{CatalogTiers: []string{"tuned"}, CatalogMinWarm: 1, CatalogHeadroomPercent: 20}, 2},
		{"catalog floor with no sessions", demandFor(0, 0, 5, 0, 0), demandSignals{tiers: map[string]string{"app": "tuned"}},
			DemandPolicy{CatalogTiers: []string{"tuned"}, CatalogMinWarm: 1}, 1},
		{"other tier untouched", demandFor(0, 0, 5, 0, 0), demandSignals{tiers: map[string]string{"app": "preview"}},
			DemandPolicy{CatalogTiers: []string{"tuned"}, CatalogMinWarm: 1}, 0},
	}
	for _, c := range cases {
		if got := desiredReplicas(c.d, c.signals, c.policy, 0); got != c.want {
			t.Errorf("%s: desired %d, want %d", c.name, got, c.want)
		}
	}
	if got := desiredReplicas(demandFor(0, 0, 1, 0, 0), demandSignals{}, DemandPolicy{}, 1); got != 1 {
		t.Errorf("a pending replace adds one: %d", got)
	}
}

func TestCapacityRefusalClassification(t *testing.T) {
	for err, want := range map[error]bool{
		&appcontrol.CapacityRefusal{Code: appcontrol.CapacityBusy}:        true,
		&appcontrol.CapacityRefusal{Code: appcontrol.CapacityStarting}:    true,
		&appcontrol.CapacityRefusal{Code: appcontrol.AdmissionOverloaded}: false,
		appcontrol.ErrQueueFull:     true,
		appcontrol.ErrSessionQuota:  false,
		appcontrol.ErrOverloaded:    false,
		appcontrol.ErrAppPaused:     false,
		errors.New("database down"): false,
	} {
		if got := capacityRefusal(err); got != want {
			t.Errorf("%v: %v, want %v", err, got, want)
		}
	}
}

// Refusals from several gateways add into one decaying score per app; a failed flush keeps its
// counts; the scaler reads the decayed score and adds a worker for the refused demand.
func TestPgRefusalDemandScalesUp(t *testing.T) {
	f := newPreparedFleet(t, 4)
	if err := f.s.Migrate(f.ctx, "../../../infra/migrations/0125_refusal_demand.sql"); err != nil {
		t.Fatal(err)
	}
	f.scale(ScaleReport{Allocated: 1}) // the warm floor of the example app
	revision := f.active()
	f.ready(f.open()[revision][0], "warm-replica")
	// Every slot is held, as when refusals happen.
	f.exec(`UPDATE app_replicas SET held=capacity WHERE replica_id='warm-replica'`)

	key := refusalKey{f.org, fleetApp}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f.s.RecordRefusals(f.ctx, map[refusalKey]int{key: 1, {f.org, "other"}: 1}, time.Minute); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	scores, err := f.s.refusalScores(f.ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got := scores[key]; math.Abs(got-4) > 0.1 {
		t.Fatalf("score %v, want about 4", got)
	}
	// Today's policy ignores refusals: held sessions fill the one worker exactly.
	f.scale(ScaleReport{})
	f.cfg.Demand = DemandPolicy{RefusalDemand: true, RefusalMaxStep: 1}
	f.scale(ScaleReport{Allocated: 1})
	if n := len(f.open()[revision]); n != 2 {
		t.Fatalf("refused demand did not add a worker: %d", n)
	}

	// An old score decays below the noise floor and no longer counts.
	f.exec(`UPDATE app_refusal_demand SET updated_at = now() - interval '10 minutes'`)
	scores, err = f.s.refusalScores(f.ctx, time.Minute)
	if err != nil || len(scores) != 0 {
		t.Fatalf("decayed scores %v %v", scores, err)
	}

	// A flush that fails keeps its counts for the next one.
	r := newRefusalRecorder()
	r.note(f.org, fleetApp)
	r.note(f.org, fleetApp)
	counts := r.take()
	r.putBack(counts)
	if again := r.take(); again[key] != 2 {
		t.Fatalf("put back %v", again)
	}
}

// With ShortWait, a session is refused at once when the next replica is not expected within
// it, with a Retry-After of that estimate; otherwise it waits no longer than the short wait.
func TestShortWaitRefusal(t *testing.T) {
	now := time.Now()
	g := &Gateway{cfg: GatewayConfig{ShortWait: 8 * time.Second}}
	far := AdmissionOutlook{Coming: true, TypicalStart: 20 * time.Minute, ComingSince: now.Add(-time.Minute)}
	w := &admissionWait{g: g, started: now}
	var refusal *appcontrol.CapacityRefusal
	if err := w.shortWaitRefusal(far, now); !errors.As(err, &refusal) || refusal.Code != appcontrol.CapacityStarting || refusal.RetryAfter < 18*time.Minute {
		t.Fatalf("a replica 19 minutes away: %v", err)
	}
	near := AdmissionOutlook{Coming: true, TypicalStart: 30 * time.Second, ComingSince: now.Add(-25 * time.Second)}
	w = &admissionWait{g: g, started: now}
	if err := w.shortWaitRefusal(near, now); err != nil {
		t.Fatalf("a replica 5 s away refused: %v", err)
	}
	if err := w.shortWaitRefusal(near, now.Add(9*time.Second)); !errors.As(err, &refusal) {
		t.Fatalf("waited past the short wait: %v", err)
	}
	off := &admissionWait{g: &Gateway{}, started: now}
	if err := off.shortWaitRefusal(far, now); err != nil {
		t.Fatalf("short wait off still refused: %v", err)
	}
}

// The failover ride is bounded by its own limit and by the client's deadline.
func TestFailoverRideLimit(t *testing.T) {
	now := time.Now()
	w := &admissionWait{g: &Gateway{cfg: GatewayConfig{FailoverRide: 30 * time.Second}}, started: now, deadline: now.Add(10 * time.Second)}
	if !w.ridingFailover() || !w.rideLimit().Equal(now.Add(10*time.Second)) {
		t.Fatalf("ride limit %v", w.rideLimit())
	}
	if (&admissionWait{g: &Gateway{}}).ridingFailover() {
		t.Fatal("ride on by default")
	}
}
