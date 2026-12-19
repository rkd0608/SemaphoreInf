package appdir

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// A worker's start timeline for app status (ADR-150): how long each phase of its first start
// took, so a slow phase or a regression is obvious without reading raw events. Phases can
// overlap: the image pull runs while the weights download.
const (
	PhaseMachineBoot   = "machine_boot"
	PhaseWeights       = "weights"
	PhaseImagePull     = "image_pull"
	PhaseImagePullWait = "image_pull_wait"

	// maxStatusTimelines bounds the allocations one status read times.
	maxStatusTimelines = 10
)

// TimelinePhase is one phase of a start. StartSeconds is its offset from the start; Seconds is
// nil while the phase is still running.
type TimelinePhase struct {
	Name         string   `json:"name"`
	StartSeconds float64  `json:"start_seconds"`
	Seconds      *float64 `json:"seconds,omitempty"`
	// Bytes is the size moved in the phase, when known (the weights).
	Bytes  int64 `json:"bytes,omitempty"`
	Failed bool  `json:"failed,omitempty"`
}

// StartTimeline is a worker's first start, from the recorded intent to its first replica
// passing a gateway probe.
type StartTimeline struct {
	StartedAt         time.Time       `json:"started_at"`
	Phases            []TimelinePhase `json:"phases"`
	ReadySeconds      *float64        `json:"ready_seconds,omitempty"`
	AdmittableSeconds *float64        `json:"admittable_seconds,omitempty"`
	// StartupCache is the first replica's startup cache outcome: hit, miss or captured.
	StartupCache string `json:"startup_cache,omitempty"`
}

// startTimeline builds a worker's timeline from its allocation events and its first replica's
// first cold start. weightBytes is the size of the revision's weights, 0 when unknown.
func startTimeline(events []AllocationEvent, first *ReplicaStart, weightBytes int64) *StartTimeline {
	at := map[string]time.Time{}
	for _, e := range events {
		if _, seen := at[e.Name]; !seen {
			at[e.Name] = e.At
		}
	}
	intent, ok := at[LaunchIntent]
	if !ok {
		return nil
	}
	t := &StartTimeline{StartedAt: intent, Phases: []TimelinePhase{}}
	span := func(name string, from time.Time, to *time.Time) *TimelinePhase {
		p := TimelinePhase{Name: name, StartSeconds: from.Sub(intent).Seconds()}
		if to != nil {
			p.Seconds = secondsBetween(from, *to)
		}
		t.Phases = append(t.Phases, p)
		return &t.Phases[len(t.Phases)-1]
	}
	end := func(names ...string) *time.Time {
		for _, n := range names {
			if v, ok := at[n]; ok {
				return &v
			}
		}
		return nil
	}
	span(PhaseMachineBoot, intent, end(LaunchAgentJoined))
	if from, ok := at[LaunchArtifactGrants]; ok {
		span(PhaseWeights, from, end(LaunchArtifactVerified)).Bytes = weightBytes
	}
	// The replica's own pull step only waited for the prefetch when the prefetch succeeded.
	_, prefetched := at[LaunchImagePulled]
	if from, ok := at[LaunchImagePullStarted]; ok {
		p := span(PhaseImagePull, from, end(LaunchImagePulled, LaunchImagePullFailed))
		_, failed := at[LaunchImagePullFailed]
		p.Failed = failed && !prefetched
	}
	if first == nil {
		return t
	}
	t.StartupCache = first.StartupCache
	offset := first.StartedAt
	for _, step := range first.Steps {
		name := step.Name
		if prefetched && name == string(appcontrol.StartupPull) {
			// The replica only waited for the pull that started with the weights.
			name = PhaseImagePullWait
		}
		p := TimelinePhase{Name: name, StartSeconds: offset.Sub(intent).Seconds(), Seconds: step.Seconds}
		t.Phases = append(t.Phases, p)
		if step.Seconds == nil {
			break
		}
		offset = offset.Add(time.Duration(*step.Seconds * float64(time.Second)))
	}
	if first.ReadySeconds != nil {
		t.ReadySeconds = secondsBetween(intent, first.StartedAt.Add(time.Duration(*first.ReadySeconds*float64(time.Second))))
	}
	if first.AdmittableSeconds != nil {
		t.AdmittableSeconds = secondsBetween(intent, first.StartedAt.Add(time.Duration(*first.AdmittableSeconds*float64(time.Second))))
	}
	return t
}

// readStartTimeline reads one allocation's start timeline inside a status read. It returns nil
// for an allocation with no recorded intent or a directory without the timelines.
func readStartTimeline(ctx context.Context, tx pgx.Tx, allocation, revision string, weightBytes int64) (*StartTimeline, error) {
	rows, err := tx.Query(ctx, `SELECT name,at FROM app_allocation_timeline WHERE allocation_id=$1 ORDER BY seq LIMIT $2`,
		allocation, maxLaunchEvents)
	if err != nil {
		return nil, fmt.Errorf("appdir: read allocation timeline: %w", err)
	}
	events, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AllocationEvent])
	if err != nil {
		return nil, fmt.Errorf("appdir: read allocation timeline: %w", err)
	}
	if len(events) == 0 {
		return nil, nil
	}
	// The allocation's first replica start: the replica whose starting state came first.
	rows, err = tx.Query(ctx, `
SELECT t.generation,t.kind,t.name,t.at FROM app_replica_timeline t
WHERE t.replica_id=(
  SELECT f.replica_id FROM app_org_revisions v
  JOIN app_replicas r ON r.app=v.app AND r.org_revision_id=v.revision_id
  JOIN app_replica_timeline f ON f.replica_id=r.replica_id
  WHERE v.revision_id=$3 AND r.agent_id=$1 AND f.kind='state' AND f.name='starting'
  ORDER BY f.at,f.seq LIMIT 1)
ORDER BY t.seq LIMIT $2`, allocation, maxTimelineEvents, revision)
	if err != nil {
		return nil, fmt.Errorf("appdir: read replica timeline: %w", err)
	}
	replica, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReplicaEvent, error) {
		var e ReplicaEvent
		err := row.Scan(&e.Generation, &e.Kind, &e.Name, &e.At)
		return e, err
	})
	if err != nil {
		return nil, fmt.Errorf("appdir: read replica timeline: %w", err)
	}
	var first *ReplicaStart
	for _, start := range startTimings(replica) {
		if start.Kind == StartCold {
			first = &start
			break
		}
	}
	return startTimeline(events, first, weightBytes), nil
}

// hasStartTimelines reports whether the directory has both timelines (migrations 0035, 0036).
func hasStartTimelines(ctx context.Context, tx pgx.Tx) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT to_regclass('app_allocation_timeline') IS NOT NULL
  AND to_regclass('app_replica_timeline') IS NOT NULL`).Scan(&ok)
	return ok, err
}
