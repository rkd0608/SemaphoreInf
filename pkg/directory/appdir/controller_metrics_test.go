package appdir

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/semaphoreinf/platform/pkg/ingress"
)

func histogramCount(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) uint64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var n uint64
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
	metric:
		for _, metric := range family.GetMetric() {
			for _, pair := range metric.GetLabel() {
				if want, ok := labels[pair.GetName()]; ok && want != pair.GetValue() {
					continue metric
				}
			}
			n += metric.GetHistogram().GetSampleCount()
		}
	}
	return n
}

func newControllerMetrics(t *testing.T) (*ControllerMetrics, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	m, err := NewControllerMetrics(reg)
	if err != nil {
		t.Fatal(err)
	}
	return m, reg
}

func TestControllerMetricsCountPassReports(t *testing.T) {
	m, reg := newControllerMetrics(t)
	m.observeScale(ScaleReport{
		Allocated: 2, QuotaRefused: 1, SurgeRefused: 1, ReleasedDead: 1,
		ProviderFailures: ProviderCreateFailures{Capacity: 1, Quota: 2, Ambiguous: 3},
	}, nil, 30*time.Millisecond)
	m.observeReconcile(ReconcileReport{Adopted: 1, Orphans: 2, Uncertain: 3, CleanupPending: 2}, errors.New("provider list: page 2 failed"), 10*time.Millisecond)
	m.observeReconcile(ReconcileReport{Confirmed: 1, Uncertain: 1}, nil, 10*time.Millisecond)
	for decision, want := range map[string]float64{"allocated": 2, "quota_refused": 1, "surge_refused": 1, "released_dead": 1, "retired": 0} {
		if got := testutil.ToFloat64(m.scaleDecisions.WithLabelValues(decision)); got != want {
			t.Fatalf("decision %s = %v, want %v", decision, got, want)
		}
	}
	for reason, want := range map[ProviderCreateFailure]float64{
		ProviderCapacityUnavailable: 1, ProviderQuotaExceeded: 2, ProviderCreateAmbiguous: 3, ProviderInvalidProfile: 0,
	} {
		if got := testutil.ToFloat64(m.providerFailures.WithLabelValues(string(reason))); got != want {
			t.Fatalf("provider reason %s = %v, want %v", reason, got, want)
		}
	}
	for outcome, want := range map[string]float64{"adopted": 1, "quarantined": 2, "confirmed": 1} {
		if got := testutil.ToFloat64(m.reconcileOutcomes.WithLabelValues(outcome)); got != want {
			t.Fatalf("outcome %s = %v, want %v", outcome, got, want)
		}
	}
	// Row counts of the last pass are gauges, not running totals.
	if got := testutil.ToFloat64(m.uncertain); got != 1 {
		t.Fatalf("uncertain = %v", got)
	}
	if got := testutil.ToFloat64(m.cleanupPending); got != 0 {
		t.Fatalf("cleanup pending = %v", got)
	}
	if got := testutil.ToFloat64(m.passErrors.WithLabelValues("reconcile")); got != 1 {
		t.Fatalf("reconcile errors = %v", got)
	}
	if n := histogramCount(t, reg, "semaphore_controller_pass_seconds", map[string]string{"pass": "reconcile"}); n != 2 {
		t.Fatalf("reconcile pass observations = %d", n)
	}
	if n := histogramCount(t, reg, "semaphore_controller_pass_seconds", map[string]string{"pass": "scale"}); n != 1 {
		t.Fatalf("scale pass observations = %d", n)
	}
}

func TestControllerMetricsLabelsStayBounded(t *testing.T) {
	if replicaStateLabel("ready") != "ready" || replicaStateLabel("tenant-9") != "other" {
		t.Fatal("replica state label not bounded")
	}
	if startLabel(StartRecycle) != "recycle" || startLabel("starting") != "cold_start" || startLabel("x") != "other" {
		t.Fatal("start label not bounded")
	}
	var nilMetrics *ControllerMetrics
	nilMetrics.observeScale(ScaleReport{Allocated: 1}, nil, time.Second)
	nilMetrics.observeReconcile(ReconcileReport{}, nil, time.Second)
	nilMetrics.leaseLost()
	if err := nilMetrics.refresh(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

// startReplica enrolls the allocation's worker and takes one replica through starting, ready
// and a passed gateway probe, as a prepared worker and a gateway would.
func startReplica(f *preparedFleet, allocation, replica string) Member {
	f.t.Helper()
	var ref, revision, specSHA string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT provider_ref,org_revision_id,spec_sha256 FROM app_allocations WHERE allocation_id=$1`,
		allocation).Scan(&ref, &revision, &specSHA); err != nil {
		f.t.Fatal(err)
	}
	m, err := f.s.Join(f.ctx, KindAgent, allocation, "127.0.0.1", time.Hour)
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`INSERT INTO app_worker_enrollment (allocation_id,provider_ref,challenge,challenge_expires_at,public_key,agent_epoch,artifact_verified_epoch,artifact_verified_at)
VALUES ($1,$2,'wn_'||$1,now(),'key-'||$1,$3,$3,now())`, allocation, ref, m.Epoch)
	f.exec(`INSERT INTO app_replicas (replica_id,app,spec_sha256,agent_id,agent_epoch,endpoint,capacity,restart_after_session,state,org_revision_id,ingress_identity)
VALUES ($1,$2,$3,$4,$5,'https://127.0.0.1:18443',1,true,'starting',$6,$7)`,
		replica, fleetApp, specSHA, allocation, m.Epoch, revision, ingress.WorkerIdentity(allocation, m.Epoch))
	time.Sleep(20 * time.Millisecond)
	f.exec(`UPDATE app_replicas SET state='ready' WHERE replica_id=$1`, replica)
	f.exec(`UPDATE app_replicas SET gateway_path_generation=generation WHERE replica_id=$1`, replica)
	return m
}

// The controller's fleet gauges and start histograms come from the ledger and the timeline,
// scoped to its cluster, and each start is observed once.
func TestPgControllerMetricsReadTheFleetAndTimeStarts(t *testing.T) {
	f := newPreparedFleet(t)
	m, reg := newControllerMetrics(t)
	if err := m.refresh(f.ctx, f.alloc); err != nil { // the first refresh only sets the watermark
		t.Fatal(err)
	}
	f.scale(ScaleReport{Allocated: 1})
	f.scale(ScaleReport{})
	var allocation string
	for _, ids := range f.open() {
		allocation = ids[0]
	}
	startReplica(f, allocation, "timed")
	// A recycle between sessions: draining, recycling, then ready at the next generation.
	f.exec(`UPDATE app_replicas SET state='draining' WHERE replica_id='timed'`)
	f.exec(`UPDATE app_replicas SET state='recycling' WHERE replica_id='timed'`)
	time.Sleep(20 * time.Millisecond)
	f.exec(`UPDATE app_replicas SET state='ready', generation=generation+1 WHERE replica_id='timed'`)
	f.exec(`UPDATE app_replicas SET gateway_path_generation=generation WHERE replica_id='timed'`)
	// Another cluster's controller and allocation are never counted in this cluster's figures.
	other, err := NewAllocator(f.ctx, AllocatorConfig{Store: f.s, Provider: newFake(), Cluster: "c2", ID: "ctl-c2", TTL: time.Minute, AbsentGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Allocate(f.ctx, AppRecord{App: "other-cluster-app", SpecSHA256: "spec-z", Spec: []byte(`{}`)}, 2); err != nil {
		t.Fatal(err)
	}

	if err := m.refresh(f.ctx, f.alloc); err != nil {
		t.Fatal(err)
	}
	if got := testutil.ToFloat64(m.allocations.WithLabelValues(AllocRunning)); got != 1 {
		t.Fatalf("running allocations = %v", got)
	}
	if got := testutil.ToFloat64(m.replicas.WithLabelValues("ready")); got != 1 {
		t.Fatalf("ready replicas = %v", got)
	}
	if got := testutil.ToFloat64(m.readySlots); got != 1 {
		t.Fatalf("ready slots = %v", got)
	}
	if got := testutil.ToFloat64(m.warmIdle); got != 1 {
		t.Fatalf("warm idle replicas = %v", got)
	}
	for _, start := range []string{"cold_start", "recycle"} {
		if n := histogramCount(t, reg, "semaphore_controller_start_seconds", map[string]string{"start": start}); n != 1 {
			t.Fatalf("%s observations = %d", start, n)
		}
	}
	if n := histogramCount(t, reg, "semaphore_controller_launch_seconds", nil); n != 1 {
		t.Fatalf("launch observations = %d", n)
	}
	// A second refresh sees no new events: nothing is observed twice.
	if err := m.refresh(f.ctx, f.alloc); err != nil {
		t.Fatal(err)
	}
	if n := histogramCount(t, reg, "semaphore_controller_start_seconds", nil); n != 2 {
		t.Fatalf("starts observed twice: %d", n)
	}
	// A release shows as terminating with its cleanup lag until the provider confirms.
	if err := f.alloc.Release(f.ctx, allocation); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := m.refresh(f.ctx, f.alloc); err != nil {
		t.Fatal(err)
	}
	if got := testutil.ToFloat64(m.allocations.WithLabelValues(AllocTerminating)); got != 1 {
		t.Fatalf("terminating allocations = %v", got)
	}
	if got := testutil.ToFloat64(m.allocations.WithLabelValues(AllocRunning)); got != 0 {
		t.Fatalf("running allocations after release = %v", got)
	}
	if got := testutil.ToFloat64(m.oldestTerminating); got <= 0 {
		t.Fatalf("oldest terminating = %v", got)
	}
}

// RunScaler feeds the metrics every tick and counts the lease loss that ends it.
func TestPgRunScalerReportsPassesAndLeaseLoss(t *testing.T) {
	f := newPreparedFleet(t)
	m, reg := newControllerMetrics(t)
	cfg := f.cfg
	cfg.Tick, cfg.Metrics = 20*time.Millisecond, m
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- RunScaler(ctx, cfg) }()
	deadline := time.Now().Add(5 * time.Second)
	for testutil.ToFloat64(m.scaleDecisions.WithLabelValues("allocated")) < 1 || testutil.ToFloat64(m.allocations.WithLabelValues(AllocRunning)) < 1 {
		if time.Now().After(deadline) {
			t.Fatal("scaler metrics never showed the warm-floor allocation")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := histogramCount(t, reg, "semaphore_controller_pass_seconds", map[string]string{"pass": "scale"}); n == 0 {
		t.Fatal("no scale pass timed")
	}
	// A new controller with the same identity fences the running one.
	newAllocator(t, f.s, f.provider)
	select {
	case err := <-done:
		if !errors.Is(err, ErrFenced) {
			t.Fatalf("scaler ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fenced scaler kept running")
	}
	if got := testutil.ToFloat64(m.leaseLosses); got != 1 {
		t.Fatalf("lease losses = %v", got)
	}
}

// Usage drift gauges count accounting faults that the settlement path should never leave:
// an ended connected session without usage, usage that disagrees with its session, and an
// open session pinned to a replica that is gone.
func TestPgControllerMetricsReportUsageDrift(t *testing.T) {
	f := newPreparedFleet(t)
	m, _ := newControllerMetrics(t)
	m.driftEvery = 0 // check on every refresh
	f.scale(ScaleReport{Allocated: 1})
	f.scale(ScaleReport{})
	var allocation string
	for _, ids := range f.open() {
		allocation = ids[0]
	}
	startReplica(f, allocation, "drift")
	gw, err := f.s.Join(f.ctx, KindGateway, "drift-gateway", "127.0.0.1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	session := func(id, state string, started, ended any) {
		f.exec(`INSERT INTO app_sessions (session_id,tenant_id,app,replica_id,generation,gateway_id,gateway_epoch,state,admitted_at,started_at,ended_at,end_reason)
VALUES ($1,'t',$2,'drift',1,$3,$4,$5,now()-interval '10 minutes',$6,$7,CASE WHEN $5='ended' THEN 'closed' END)`,
			id, fleetApp, gw.ID, gw.Epoch, state, started, ended)
	}
	tenMin, fiveMin := time.Now().Add(-10*time.Minute), time.Now().Add(-5*time.Minute)
	// Healthy: settled with matching usage, and an admission that never connected.
	session("settled", "ended", tenMin, fiveMin)
	f.exec(`INSERT INTO app_usage (session_id,tenant_id,app,replica_id,started_at,ended_at,session_minutes,reason)
VALUES ('settled','t',$1,'drift',$2,$3,5,'closed')`, fleetApp, tenMin, fiveMin)
	session("never-connected", "ended", nil, fiveMin)
	if err := m.refresh(f.ctx, f.alloc); err != nil {
		t.Fatal(err)
	}
	for _, g := range []prometheus.Gauge{m.unsettled, m.usageMismatch, m.orphanedOpen} {
		if got := testutil.ToFloat64(g); got != 0 {
			t.Fatalf("healthy ledger reports drift %v", got)
		}
	}
	// Faults: an ended session never metered, usage minutes that disagree, and an open
	// session on a replica lost two minutes ago.
	session("unmetered", "ended", tenMin, fiveMin)
	session("mismatched", "ended", tenMin, fiveMin)
	f.exec(`INSERT INTO app_usage (session_id,tenant_id,app,replica_id,started_at,ended_at,session_minutes,reason)
VALUES ('mismatched','t',$1,'drift',$2,$3,9,'closed')`, fleetApp, tenMin, fiveMin)
	session("stranded", "connected", tenMin, nil)
	f.exec(`UPDATE app_replicas SET state='lost', updated_at=now()-interval '2 minutes' WHERE replica_id='drift'`)
	if err := m.refresh(f.ctx, f.alloc); err != nil {
		t.Fatal(err)
	}
	for name, g := range map[string]prometheus.Gauge{"unsettled": m.unsettled, "mismatched": m.usageMismatch, "orphaned open": m.orphanedOpen} {
		if got := testutil.ToFloat64(g); got != 1 {
			t.Fatalf("%s sessions = %v", name, got)
		}
	}
}
