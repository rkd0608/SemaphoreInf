package appdir

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Refused admissions as scaler demand (hardening 2026-12-17; ADR-129 §3's demand signal). A
// refused request removes its waiter before answering, so without this the scaler saw demand
// only while a session was still waiting and a burst that was refused never added capacity.
// Gateways count capacity refusals per app in memory and add them to app_refusal_demand every
// flush interval (one statement for every app, not one write per refusal); the score decays
// with a half-life, and the scaler adds it to held sessions and waiters when the policy is on.

const (
	defaultRefusalHalfLife = time.Minute
	defaultRefusalFlush    = 2 * time.Second
	defaultRefusalMaxStep  = 2
	// refusalNoise is the decayed score below which refusals no longer count: a residue from
	// a burst long ago must not keep a replica up.
	refusalNoise = 0.5
)

// capacityRefusal reports whether an admission error means there was no capacity for the app:
// a typed capacity refusal, a full queue, or no capacity. Quotas, pauses and database failures
// are not demand for more workers.
func capacityRefusal(err error) bool {
	var refusal *appcontrol.CapacityRefusal
	if errors.As(err, &refusal) {
		return refusal.Code == appcontrol.CapacityBusy || refusal.Code == appcontrol.CapacityStarting
	}
	return errors.Is(err, appcontrol.ErrQueueFull) || errors.Is(err, appcontrol.ErrCapacity) || errors.Is(err, ErrNoCapacity)
}

type refusalKey struct{ org, app string }

// refusalRecorder sums one gateway's capacity refusals per app until the next flush.
type refusalRecorder struct {
	mu      sync.Mutex
	pending map[refusalKey]int
}

func newRefusalRecorder() *refusalRecorder {
	return &refusalRecorder{pending: map[refusalKey]int{}}
}

func (r *refusalRecorder) note(org, app string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.pending[refusalKey{org, app}]++
	r.mu.Unlock()
}

func (r *refusalRecorder) take() map[refusalKey]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.pending
	r.pending = map[refusalKey]int{}
	return out
}

// putBack returns counts a failed flush could not write, so the next flush adds them.
func (r *refusalRecorder) putBack(counts map[refusalKey]int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, n := range counts {
		r.pending[k] += n
	}
}

// run flushes every interval until ctx ends. A failed flush keeps its counts for the next one.
func (r *refusalRecorder) run(ctx context.Context, store *Store, every, halfLife time.Duration, log func(error)) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		counts := r.take()
		if len(counts) == 0 {
			continue
		}
		call, cancel := context.WithTimeout(ctx, every)
		err := store.RecordRefusals(call, counts, halfLife)
		cancel()
		if err != nil {
			r.putBack(counts)
			if ctx.Err() == nil {
				log(err)
			}
		}
	}
}

// RecordRefusals adds refusal counts to each app's decayed score in one statement. Rows are
// written in key order, so concurrent flushes from several gateways never deadlock.
func (s *Store) RecordRefusals(ctx context.Context, counts map[refusalKey]int, halfLife time.Duration) error {
	if len(counts) == 0 {
		return nil
	}
	if halfLife <= 0 {
		halfLife = defaultRefusalHalfLife
	}
	keys := make([]refusalKey, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].org != keys[j].org {
			return keys[i].org < keys[j].org
		}
		return keys[i].app < keys[j].app
	})
	orgs, apps, ns := make([]string, len(keys)), make([]string, len(keys)), make([]float64, len(keys))
	for i, k := range keys {
		orgs[i], apps[i], ns[i] = k.org, k.app, float64(counts[k])
	}
	_, err := s.pool.Exec(ctx, `
INSERT INTO app_refusal_demand (org_id, app, score, updated_at)
SELECT o, a, n, clock_timestamp() FROM unnest($1::text[], $2::text[], $3::float8[]) AS t(o, a, n)
ON CONFLICT (org_id, app) DO UPDATE SET
  score = app_refusal_demand.score
          * power(0.5, GREATEST(0, extract(epoch FROM clock_timestamp() - app_refusal_demand.updated_at)) / $4)
          + EXCLUDED.score,
  updated_at = clock_timestamp()`, orgs, apps, ns, halfLife.Seconds())
	if err != nil {
		return fmt.Errorf("record refusal demand: %w", err)
	}
	return nil
}

// refusalScores reads every app's refusal score decayed to now; scores below the noise floor
// are left out.
func (s *Store) refusalScores(ctx context.Context, halfLife time.Duration) (map[refusalKey]float64, error) {
	if halfLife <= 0 {
		halfLife = defaultRefusalHalfLife
	}
	rows, err := s.pool.Query(ctx, `
SELECT org_id, app, score * power(0.5, GREATEST(0, extract(epoch FROM clock_timestamp() - updated_at)) / $1)
FROM app_refusal_demand
WHERE updated_at > clock_timestamp() - make_interval(secs => $1 * 20)`, halfLife.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read refusal demand: %w", err)
	}
	defer rows.Close()
	out := map[refusalKey]float64{}
	for rows.Next() {
		var k refusalKey
		var score float64
		if err := rows.Scan(&k.org, &k.app, &score); err != nil {
			return nil, err
		}
		if score >= refusalNoise {
			out[k] = score
		}
	}
	return out, rows.Err()
}

// catalogServingTiers maps each live, paid catalog model's serving app to its serving tier
// (ADR-152). Test models and models that are not live are left out.
func (s *Store) catalogServingTiers(ctx context.Context) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `
SELECT r.app, r.serving_tier FROM catalog_revisions r JOIN catalog_models m ON m.model_id = r.model_id
WHERE r.state = 'serving' AND m.status = 'live' AND NOT m.test_mode`)
	if err != nil {
		return nil, fmt.Errorf("read catalog serving tiers: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var app, tier string
		if err := rows.Scan(&app, &tier); err != nil {
			return nil, err
		}
		out[app] = tier
	}
	return out, rows.Err()
}

// DemandPolicy is the scaler's optional demand inputs. Its zero value is today's behaviour.
type DemandPolicy struct {
	// RefusalDemand adds recently refused admissions to demand. Gateways must record them
	// (GatewayConfig.RefusalDemand) for it to see any.
	RefusalDemand bool
	// RefusalHalfLife is the refusal score's half-life; zero means one minute. Gateways and the
	// controller must use the same value.
	RefusalHalfLife time.Duration
	// RefusalMaxStep caps how many replicas refusals alone may add to an app; zero means 2.
	RefusalMaxStep int
	// CatalogTiers lists the serving tiers (preview, tuned) whose live paid catalog apps get
	// CatalogMinWarm and CatalogHeadroomPercent. Empty applies neither.
	CatalogTiers           []string
	CatalogMinWarm         int
	CatalogHeadroomPercent int
}

func (p DemandPolicy) catalogEnabled() bool {
	return len(p.CatalogTiers) > 0 && (p.CatalogMinWarm > 0 || p.CatalogHeadroomPercent > 0)
}

// demandSignals is what the policy adds to one pass's demand.
type demandSignals struct {
	refusals map[refusalKey]float64
	tiers    map[string]string
}

func (s *Store) readDemandSignals(ctx context.Context, p DemandPolicy) (demandSignals, error) {
	var out demandSignals
	var err error
	if p.RefusalDemand {
		if out.refusals, err = s.refusalScores(ctx, p.RefusalHalfLife); err != nil {
			return out, err
		}
	}
	if p.catalogEnabled() {
		if out.tiers, err = s.catalogServingTiers(ctx); err != nil {
			return out, err
		}
	}
	return out, nil
}

// desiredReplicas is the replica count one app's demand asks for, before the max_replicas cap:
// held sessions and waiters, plus recent refusals (at most maxStep replicas' worth), at least
// the warm floor, and with headroom above the held sessions when the app or its catalog tier
// asks for it. replacing adds pending replaces.
func desiredReplicas(d preparedDemand, signals demandSignals, p DemandPolicy, replacing int) int {
	capacity := max(1, d.spec.Capacity())
	base := (d.held + d.waiters + capacity - 1) / capacity
	replicas := base
	if score := signals.refusals[refusalKey{d.rec.TenantID, d.rec.App}]; score > 0 {
		step := p.RefusalMaxStep
		if step <= 0 {
			step = defaultRefusalMaxStep
		}
		units := d.held + d.waiters + int(math.Ceil(score))
		replicas = min((units+capacity-1)/capacity, base+step)
	}
	minWarm, headroom := d.spec.Scaling.MinWarm, d.spec.Scaling.HeadroomPercent
	if tier, ok := signals.tiers[d.rec.App]; ok && p.catalogEnabled() {
		for _, t := range p.CatalogTiers {
			if t == tier {
				minWarm, headroom = max(minWarm, p.CatalogMinWarm), max(headroom, p.CatalogHeadroomPercent)
			}
		}
	}
	if headroom > 0 && d.held > 0 {
		// Enough slots for held × (1 + headroom), rounded up.
		wanted := (d.held*(100+headroom) + 99) / 100
		replicas = max(replicas, (wanted+capacity-1)/capacity)
	}
	return max(minWarm, replicas) + replacing
}

// PruneRefusalDemand deletes refusal scores untouched for idle (decayed to nothing, or the app
// is gone) and answers how many it removed.
func (s *Store) PruneRefusalDemand(ctx context.Context, idle time.Duration) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM app_refusal_demand WHERE updated_at <= clock_timestamp()-make_interval(secs=>$1)`, idle.Seconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
