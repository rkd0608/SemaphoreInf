package appdir

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Controller metrics (OPS-04 slice 2, ADR-066). Labels carry fixed codes only; every fleet
// figure is scoped to the controller's own cluster, so two controllers never report the
// same allocation or replica.

const (
	passRenew     = "renew"
	passReconcile = "reconcile"
	passScale     = "scale"
	passRefresh   = "refresh"

	// maxTimedStarts bounds one refresh's timeline read; the rest wait for the next tick.
	maxTimedStarts = 1000
	// defaultDriftEvery spaces the usage drift checks, which read recent sessions.
	defaultDriftEvery = 30 * time.Second
)

var (
	liveAllocationStates = []string{AllocIntent, AllocRunning, AllocUnknown, AllocTerminating}
	replicaStates        = []string{"starting", "ready", "draining", "recycling", "retiring", "failed", "lost"}
	startBuckets         = []float64{.5, 1, 2, 5, 10, 30, 60, 120, 300, 600, 1200, 1800, 3600}
	passBuckets          = []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30}
)

func replicaStateLabel(state string) string {
	for _, s := range replicaStates {
		if s == state {
			return s
		}
	}
	return "other"
}

// startLabel maps the state a start began in to its kind.
func startLabel(began string) string {
	switch began {
	case "starting", StartCold:
		return StartCold
	case "recycling", StartRecycle:
		return StartRecycle
	}
	return "other"
}

// ControllerMetrics instruments the scaler, the reconciler and the cluster's fleet. A nil
// *ControllerMetrics records nothing.
type ControllerMetrics struct {
	scaleDecisions    *prometheus.CounterVec
	providerFailures  *prometheus.CounterVec
	reconcileOutcomes *prometheus.CounterVec
	uncertain         prometheus.Gauge
	cleanupPending    prometheus.Gauge
	passSeconds       *prometheus.HistogramVec
	passErrors        *prometheus.CounterVec
	leaseLosses       prometheus.Counter
	suspectLosses     prometheus.Counter
	allocations       *prometheus.GaugeVec
	quarantined       prometheus.Gauge
	oldestTerminating prometheus.Gauge
	replicas          *prometheus.GaugeVec
	readySlots        prometheus.Gauge
	heldSessions      prometheus.Gauge
	warmIdle          prometheus.Gauge
	startSeconds      *prometheus.HistogramVec
	launchSeconds     prometheus.Histogram
	unsettled         prometheus.Gauge
	usageMismatch     prometheus.Gauge
	orphanedOpen      prometheus.Gauge

	mu        sync.Mutex
	watermark int64
	primed    bool
	// driftEvery spaces the usage drift checks; driftAt is the last one.
	driftEvery time.Duration
	driftAt    time.Time
}

// NewControllerMetrics registers the controller metrics on reg.
func NewControllerMetrics(reg prometheus.Registerer) (*ControllerMetrics, error) {
	m := &ControllerMetrics{
		scaleDecisions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_controller_scale_decisions_total",
			Help: "Scaler decisions by fixed code (allocated, retired, released_dead, released_stale, candidate_allocated, surge_refused, quota_refused, unallocatable).",
		}, []string{"decision"}),
		providerFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_controller_provider_create_failures_total",
			Help: "Provider create outcomes without a usable receipt, by fixed reason.",
		}, []string{"reason"}),
		reconcileOutcomes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_controller_reconcile_outcomes_total",
			Help: "Reconciliation outcomes by fixed code (adopted, absent, exited, confirmed, quarantined, terminate_retry, stopped).",
		}, []string{"outcome"}),
		uncertain: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_controller_uncertain_allocations",
			Help: "Ledger rows the last reconciliation pass could not settle.",
		}),
		cleanupPending: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_controller_cleanup_pending_allocations",
			Help: "Allocations whose main resource is gone but an owned child remained in the last pass.",
		}),
		passSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "semaphore_controller_pass_seconds", Help: "Duration of controller passes.", Buckets: passBuckets,
		}, []string{"pass"}),
		passErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_controller_pass_errors_total", Help: "Controller passes that returned an error.",
		}, []string{"pass"}),
		suspectLosses: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "semaphore_controller_suspect_workers_lost_total",
			Help: "Workers a gateway marked suspect that the provider confirmed no longer run (ADR-093).",
		}),
		leaseLosses: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "semaphore_controller_lease_lost_total",
			Help: "Times this controller was fenced or lost its lease and stopped scaling.",
		}),
		allocations: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "semaphore_controller_allocations", Help: "Live allocations of the cluster by state (quarantined orphans excluded).",
		}, []string{"state"}),
		quarantined: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_controller_quarantined_allocations", Help: "Quarantined provider resources of the cluster not yet terminal.",
		}),
		oldestTerminating: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_controller_oldest_terminating_seconds",
			Help: "Cleanup lag: how long the cluster's oldest terminating allocation has waited for confirmation (0 when none).",
		}),
		replicas: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "semaphore_controller_replicas", Help: "Replicas on the cluster's workers by state (removed excluded).",
		}, []string{"state"}),
		readySlots: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_controller_ready_slots", Help: "Free session slots on ready replicas of the cluster.",
		}),
		heldSessions: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_controller_held_sessions", Help: "Sessions held on replicas of the cluster.",
		}),
		warmIdle: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_controller_warm_idle_replicas", Help: "Ready replicas of the cluster holding no session.",
		}),
		startSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "semaphore_controller_start_seconds",
			Help:    "Replica start to admittable (passed gateway probe), by kind: cold_start or recycle.",
			Buckets: startBuckets,
		}, []string{"start"}),
		launchSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "semaphore_controller_launch_seconds",
			Help:    "Allocation intent to its first admittable replica.",
			Buckets: startBuckets,
		}),
		unsettled: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_controller_unsettled_sessions",
			Help: "Connected sessions on the cluster that ended over a minute ago without a usage row (should be 0).",
		}),
		usageMismatch: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_controller_usage_mismatched_sessions",
			Help: "Usage rows on the cluster whose times or minutes disagree with their session by over a second (should be 0).",
		}),
		orphanedOpen: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_controller_orphaned_open_sessions",
			Help: "Open sessions pinned to a replica lost or removed over a minute ago (should be 0).",
		}),
		driftEvery: defaultDriftEvery,
	}
	for _, c := range []prometheus.Collector{
		m.scaleDecisions, m.providerFailures, m.reconcileOutcomes, m.uncertain, m.cleanupPending, m.passSeconds,
		m.passErrors, m.leaseLosses, m.suspectLosses, m.allocations, m.quarantined, m.oldestTerminating, m.replicas, m.readySlots,
		m.heldSessions, m.warmIdle, m.startSeconds, m.launchSeconds, m.unsettled, m.usageMismatch, m.orphanedOpen,
	} {
		if err := reg.Register(c); err != nil {
			return nil, fmt.Errorf("controller metrics: %w", err)
		}
	}
	return m, nil
}

func (m *ControllerMetrics) pass(name string, err error, took time.Duration) {
	m.passSeconds.WithLabelValues(name).Observe(took.Seconds())
	if err != nil {
		m.passErrors.WithLabelValues(name).Inc()
	}
}

// observeScale records one scale pass.
func (m *ControllerMetrics) observeScale(r ScaleReport, err error, took time.Duration) {
	if m == nil {
		return
	}
	for decision, n := range map[string]int{
		"allocated": r.Allocated, "retired": r.Retired, "released_dead": r.ReleasedDead, "released_stale": r.ReleasedStale,
		"released_operator":   r.ReleasedOperator,
		"candidate_allocated": r.CandidateAllocated, "surge_refused": r.SurgeRefused, "quota_refused": r.QuotaRefused,
		"unallocatable": r.Unallocatable, "no_capacity": r.NoCapacity,
	} {
		m.scaleDecisions.WithLabelValues(decision).Add(float64(n))
	}
	for reason, n := range map[ProviderCreateFailure]int{
		ProviderCapacityUnavailable:    r.ProviderFailures.Capacity,
		ProviderQuotaExceeded:          r.ProviderFailures.Quota,
		ProviderInvalidProfile:         r.ProviderFailures.InvalidProfile,
		ProviderCreateAmbiguous:        r.ProviderFailures.Ambiguous,
		ProviderCreateRejected:         r.ProviderFailures.Rejected,
		ProviderCreatePermissionDenied: r.ProviderFailures.PermissionDenied,
	} {
		m.providerFailures.WithLabelValues(string(reason)).Add(float64(n))
	}
	m.pass(passScale, err, took)
}

// observeReconcile records one reconciliation pass.
func (m *ControllerMetrics) observeReconcile(r ReconcileReport, err error, took time.Duration) {
	if m == nil {
		return
	}
	for outcome, n := range map[string]int{
		"adopted": r.Adopted, "absent": r.Absent, "exited": r.Exited, "confirmed": r.Confirmed,
		"quarantined": r.Orphans, "terminate_retry": r.TerminateRetries, "stopped": r.Stopped,
	} {
		m.reconcileOutcomes.WithLabelValues(outcome).Add(float64(n))
	}
	m.uncertain.Set(float64(r.Uncertain))
	m.cleanupPending.Set(float64(r.CleanupPending))
	m.pass(passReconcile, err, took)
}

func (m *ControllerMetrics) renewFailed() {
	if m == nil {
		return
	}
	m.passErrors.WithLabelValues(passRenew).Inc()
}

func (m *ControllerMetrics) suspectsLost(n int) {
	if m == nil {
		return
	}
	m.suspectLosses.Add(float64(n))
}

func (m *ControllerMetrics) leaseLost() {
	if m == nil {
		return
	}
	m.leaseLosses.Inc()
}

// refresh reads the cluster's fleet gauges and times the starts the timeline recorded since
// the last refresh. The first refresh only sets the timeline watermark, so history is never
// replayed. A start whose timeline row commits after a later one was read can be missed;
// the ledger stays the authority for exact timings.
func (m *ControllerMetrics) refresh(ctx context.Context, a *Allocator) error {
	if m == nil {
		return nil
	}
	started := time.Now()
	err := m.readFleet(ctx, a)
	if err == nil {
		err = m.timeStarts(ctx, a)
	}
	if err == nil {
		err = m.readDrift(ctx, a)
	}
	m.pass(passRefresh, err, time.Since(started))
	return err
}

func (m *ControllerMetrics) readFleet(ctx context.Context, a *Allocator) error {
	pool, cluster := a.cfg.Store.pool, a.cfg.Cluster
	counts := map[string]float64{}
	rows, err := pool.Query(ctx, `SELECT state, count(*) FROM app_allocations WHERE cluster=$1 AND NOT orphan GROUP BY state`, cluster)
	if err != nil {
		return fmt.Errorf("allocation gauges: %w", err)
	}
	for rows.Next() {
		var state string
		var n int64
		if err := rows.Scan(&state, &n); err != nil {
			rows.Close()
			return fmt.Errorf("allocation gauges: %w", err)
		}
		counts[state] = float64(n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("allocation gauges: %w", err)
	}
	var quarantined int64
	var lag float64
	if err := pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE orphan AND state NOT IN ('terminated','failed','absent')),
       COALESCE(EXTRACT(EPOCH FROM now() - min(CASE WHEN state='terminating' AND NOT orphan THEN COALESCE(
           (SELECT max(t.at) FROM app_allocation_timeline t WHERE t.allocation_id=x.allocation_id AND t.name='terminating'),
           x.updated_at) END)), 0)::float8
FROM app_allocations x WHERE cluster=$1`, cluster).Scan(&quarantined, &lag); err != nil {
		return fmt.Errorf("cleanup lag: %w", err)
	}
	replicas := map[string]float64{}
	var slots, held, idle float64
	rows, err = pool.Query(ctx, `
SELECT r.state, count(*),
       COALESCE(sum(r.capacity - r.held) FILTER (WHERE r.state='ready'), 0),
       COALESCE(sum(r.held), 0),
       count(*) FILTER (WHERE r.state='ready' AND r.held=0)
FROM app_replicas r JOIN app_allocations x ON x.allocation_id=r.agent_id AND x.cluster=$1
WHERE r.state <> 'removed' GROUP BY r.state`, cluster)
	if err != nil {
		return fmt.Errorf("replica gauges: %w", err)
	}
	for rows.Next() {
		var state string
		var n, free, h, empty int64
		if err := rows.Scan(&state, &n, &free, &h, &empty); err != nil {
			rows.Close()
			return fmt.Errorf("replica gauges: %w", err)
		}
		replicas[replicaStateLabel(state)] += float64(n)
		slots, held, idle = slots+float64(free), held+float64(h), idle+float64(empty)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("replica gauges: %w", err)
	}
	for _, state := range liveAllocationStates {
		m.allocations.WithLabelValues(state).Set(counts[state])
	}
	m.quarantined.Set(float64(quarantined))
	m.oldestTerminating.Set(lag)
	for _, state := range append(replicaStates, "other") {
		m.replicas.WithLabelValues(state).Set(replicas[state])
	}
	m.readySlots.Set(slots)
	m.heldSessions.Set(held)
	m.warmIdle.Set(idle)
	return nil
}

// timeStarts observes each passed gateway probe on the cluster's workers once: the start it
// ends (from the replica's last starting or recycling state), and for a worker's first
// admittable replica, its launch from allocation intent.
func (m *ControllerMetrics) timeStarts(ctx context.Context, a *Allocator) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	pool := a.cfg.Store.pool
	if !m.primed {
		if err := pool.QueryRow(ctx, `SELECT COALESCE(max(seq), 0) FROM app_replica_timeline`).Scan(&m.watermark); err != nil {
			return fmt.Errorf("timeline watermark: %w", err)
		}
		m.primed = true
		return nil
	}
	rows, err := pool.Query(ctx, `
SELECT g.seq, s.name, EXTRACT(EPOCH FROM g.at - s.at)::float8,
       (s.name = 'starting' AND NOT EXISTS (
           SELECT 1 FROM app_replica_timeline e JOIN app_replicas er ON er.replica_id = e.replica_id
           WHERE er.agent_id = x.allocation_id AND e.kind = 'gateway_path' AND e.seq < g.seq)),
       EXTRACT(EPOCH FROM g.at - x.created_at)::float8
FROM app_replica_timeline g
JOIN app_replicas r ON r.replica_id = g.replica_id
JOIN app_allocations x ON x.allocation_id = r.agent_id AND x.cluster = $1
JOIN LATERAL (
    SELECT t.name, t.at FROM app_replica_timeline t
    WHERE t.replica_id = g.replica_id AND t.kind = 'state' AND t.name IN ('starting','recycling') AND t.seq < g.seq
    ORDER BY t.seq DESC LIMIT 1) s ON true
WHERE g.kind = 'gateway_path' AND g.name = 'healthy' AND g.seq > $2
ORDER BY g.seq LIMIT $3`, a.cfg.Cluster, m.watermark, maxTimedStarts)
	if err != nil {
		return fmt.Errorf("start timings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var began string
		var startSeconds, launchSeconds float64
		var firstLaunch bool
		if err := rows.Scan(&seq, &began, &startSeconds, &firstLaunch, &launchSeconds); err != nil {
			return fmt.Errorf("start timings: %w", err)
		}
		m.startSeconds.WithLabelValues(startLabel(began)).Observe(startSeconds)
		if firstLaunch {
			m.launchSeconds.Observe(launchSeconds)
		}
		m.watermark = seq
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("start timings: %w", err)
	}
	return nil
}

// readDrift counts accounting faults on the cluster's sessions, at most every driftEvery.
// Settlement writes a session's end and its usage row in one statement, so each count should
// stay 0; ended sessions are checked over the last day, open sessions always.
func (m *ControllerMetrics) readDrift(ctx context.Context, a *Allocator) error {
	m.mu.Lock()
	due := m.driftAt.IsZero() || time.Since(m.driftAt) >= m.driftEvery
	if due {
		m.driftAt = time.Now()
	}
	m.mu.Unlock()
	if !due {
		return nil
	}
	var unsettled, mismatched, orphaned int64
	if err := a.cfg.Store.pool.QueryRow(ctx, `
SELECT
  count(*) FILTER (WHERE s.state = 'ended' AND s.started_at IS NOT NULL AND u.session_id IS NULL
                     AND s.ended_at < now() - interval '1 minute'),
  count(*) FILTER (WHERE u.session_id IS NOT NULL AND (
                     u.started_at IS DISTINCT FROM s.started_at OR u.ended_at IS DISTINCT FROM s.ended_at
                     OR abs(u.session_minutes * 60 - EXTRACT(EPOCH FROM (u.ended_at - u.started_at))) > 1)),
  count(*) FILTER (WHERE s.state <> 'ended' AND r.state IN ('lost','removed')
                     AND r.updated_at < now() - interval '1 minute')
FROM app_sessions s
JOIN app_replicas r ON r.replica_id = s.replica_id
JOIN app_allocations x ON x.allocation_id = r.agent_id AND x.cluster = $1
LEFT JOIN app_usage u ON u.session_id = s.session_id
WHERE s.state <> 'ended' OR s.ended_at > now() - interval '1 day'`, a.cfg.Cluster).Scan(&unsettled, &mismatched, &orphaned); err != nil {
		return fmt.Errorf("usage drift: %w", err)
	}
	m.unsettled.Set(float64(unsettled))
	m.usageMismatch.Set(float64(mismatched))
	m.orphanedOpen.Set(float64(orphaned))
	return nil
}
