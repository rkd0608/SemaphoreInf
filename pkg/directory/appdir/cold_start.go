package appdir

import (
	"context"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// Cold start by step (Plan 22 A2/A4): the launch milestones already recorded in migration 0036's
// allocation timeline and migration 0035's replica timeline, aggregated per organization and app
// over a fixed window. Every duration is measured on the directory's clock, so steps are
// comparable and a missing milestone is absent rather than zero.

// coldStartOrder is the launch narrative in the order a worker walks it.
var coldStartOrder = []string{
	LaunchProviderRunning, LaunchChallengeIssued, LaunchCredentialRedeemed, LaunchAgentJoined,
	LaunchArtifactGrants, LaunchArtifactVerified, LaunchReplicaClaimed, LaunchAdmittable,
}

// ColdStartStep is one launch milestone's duration across recent launches.
type ColdStartStep struct {
	Name       string  `json:"name"`
	Count      int     `json:"count"`
	P50Seconds float64 `json:"p50_seconds"`
	P95Seconds float64 `json:"p95_seconds"`
}

// ConsoleColdStart is the cold-start-by-step card: per-step medians and the whole launch.
type ConsoleColdStart struct {
	From                 time.Time       `json:"from"`
	To                   time.Time       `json:"to"`
	Window               string          `json:"window"`
	App                  string          `json:"app,omitempty"`
	Launches             int             `json:"launches"`
	AdmittableP50Seconds *float64        `json:"admittable_p50_seconds,omitempty"`
	AdmittableP95Seconds *float64        `json:"admittable_p95_seconds,omitempty"`
	Steps                []ColdStartStep `json:"steps"`
}

// maxColdStartLaunches bounds one read; recent launches are kept when the window has more.
const maxColdStartLaunches = 500

// ConsoleColdStart aggregates launches that started in the window (ADR-102 scope).
func (s *Store) ConsoleColdStart(ctx context.Context, token, org, app, window string) (ConsoleColdStart, error) {
	preset, ok := ConsoleWindow(window)
	if !ok {
		return ConsoleColdStart{}, ErrWindowInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, consoleReadTimeout)
	defer cancel()
	var out ConsoleColdStart
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		out.From = now.Add(-preset).UTC().Truncate(time.Microsecond)
		out.To = now.UTC().Truncate(time.Microsecond)
		out.Window, out.App = window, scoped
		out.Steps = []ColdStartStep{}
		out.Launches, out.Steps, out.AdmittableP50Seconds, out.AdmittableP95Seconds, err = coldStartSteps(ctx, tx, org, scoped, out.From, out.To)
		return err
	})
	return out, err
}

func coldStartSteps(ctx context.Context, tx pgx.Tx, org, app string, from, to time.Time) (int, []ColdStartStep, *float64, *float64, error) {
	rows, err := tx.Query(ctx, `
SELECT allocation_id FROM app_allocations
WHERE org_id=$1 AND ($2='' OR app=$2) AND org_revision_id IS NOT NULL
  AND created_at >= $3 AND created_at < $4
ORDER BY created_at DESC LIMIT $5`, org, app, from, to, maxColdStartLaunches)
	if err != nil {
		return 0, nil, nil, nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, nil, nil, nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, nil, nil, nil, err
	}
	if len(ids) == 0 {
		return 0, []ColdStartStep{}, nil, nil, nil
	}
	events := map[string][]AllocationEvent{}
	rows, err = tx.Query(ctx, `
SELECT allocation_id, name, at FROM app_allocation_timeline
WHERE allocation_id = ANY($1) ORDER BY allocation_id, seq`, ids)
	if err != nil {
		return 0, nil, nil, nil, err
	}
	for rows.Next() {
		var id string
		var e AllocationEvent
		if err := rows.Scan(&id, &e.Name, &e.At); err != nil {
			rows.Close()
			return 0, nil, nil, nil, err
		}
		events[id] = append(events[id], e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, nil, nil, nil, err
	}
	type milestones struct{ claimed, admittable *time.Time }
	replica := map[string]milestones{}
	rows, err = tx.Query(ctx, `
SELECT r.agent_id,
       min(t.at) FILTER (WHERE t.kind='state' AND t.name='starting'),
       min(t.at) FILTER (WHERE t.kind='gateway_path')
FROM app_replica_timeline t JOIN app_replicas r ON r.replica_id=t.replica_id
WHERE r.agent_id = ANY($1) AND r.org_revision_id IS NOT NULL
GROUP BY r.agent_id`, ids)
	if err != nil {
		return 0, nil, nil, nil, err
	}
	for rows.Next() {
		var id string
		var m milestones
		if err := rows.Scan(&id, &m.claimed, &m.admittable); err != nil {
			rows.Close()
			return 0, nil, nil, nil, err
		}
		replica[id] = m
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, nil, nil, nil, err
	}
	stepValues := map[string][]float64{}
	var admittable []float64
	launches := make([]*AllocationLaunch, 0, len(ids))
	for _, id := range ids {
		m := replica[id]
		if launch := launchTimings(events[id], m.claimed, m.admittable); launch != nil {
			launches = append(launches, launch)
		}
	}
	for _, launch := range launches {
		for _, milestone := range launch.Milestones {
			stepValues[milestone.Name] = append(stepValues[milestone.Name], milestone.StepSeconds)
		}
		if launch.AdmittableSeconds != nil {
			admittable = append(admittable, *launch.AdmittableSeconds)
		}
	}
	return len(launches), coldStartStepsOf(stepValues, admittable), percentileOf(admittable, 50), percentileOf(admittable, 95), nil
}

// coldStartStepsOf orders the aggregated step values and computes nearest-rank medians.
func coldStartStepsOf(stepValues map[string][]float64, admittable []float64) []ColdStartStep {
	steps := make([]ColdStartStep, 0, len(coldStartOrder))
	for _, name := range coldStartOrder {
		values := stepValues[name]
		if len(values) == 0 {
			continue
		}
		sort.Float64s(values)
		steps = append(steps, ColdStartStep{
			Name: name, Count: len(values),
			P50Seconds: percentileSeconds(values, 50), P95Seconds: percentileSeconds(values, 95),
		})
	}
	return steps
}

func percentileOf(values []float64, p int) *float64 {
	if len(values) == 0 {
		return nil
	}
	sort.Float64s(values)
	v := percentileSeconds(values, p)
	return &v
}

// percentileSeconds is the nearest-rank percentile of sorted values (p in 0..100).
func percentileSeconds(sorted []float64, p int) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := (p*len(sorted) + 99) / 100
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}
