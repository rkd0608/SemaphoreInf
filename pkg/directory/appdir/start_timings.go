package appdir

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// The cold-start ledger. Migration 0035 appends one row to app_replica_timeline for each
// startup phase, state change, gateway-path admission and first held session of an
// organization replica. startTimings turns that timeline into timed starts.

const (
	timelineState       = "state"
	timelinePhase       = "phase"
	timelineGatewayPath = "gateway_path"
	timelineSession     = "session"
	timelineHealthy     = "healthy"
	timelineHeld        = "held"

	// StartCold is a replica's first start; StartRecycle is a restart between sessions.
	StartCold    = "cold_start"
	StartRecycle = "recycle"

	// StepRecycle spans recycling to ready; StepGatewayProbe spans ready to admittable.
	StepRecycle      = "recycle"
	StepGatewayProbe = "gateway_path_probe"

	// StartAdmittable means a gateway reached the replica at this generation. A start may
	// also end ready (no gateway path), in a terminal replica state, or still be in progress.
	StartAdmittable = "admittable"
	StartInProgress = "in_progress"

	// maxTimelineEvents bounds one status read across all of an allocation's replicas.
	maxTimelineEvents = 1024
	// maxReportedStarts keeps only the most recent starts of one replica in a status.
	maxReportedStarts = 4
)

// ReplicaEvent is one timeline row.
type ReplicaEvent struct {
	Generation      int64
	Kind            string
	Name            string
	At              time.Time
	ReleaseEvidence *appcontrol.ReleaseEvidence
}

// StartStep is one timed part of a start. Seconds is nil while the step is still running.
type StartStep struct {
	Name    string   `json:"name"`
	Seconds *float64 `json:"seconds,omitempty"`
}

// ReplicaStart is one cold start or recycle of a replica, measured on the directory's clock.
type ReplicaStart struct {
	Kind            string                      `json:"kind"`
	Generation      int64                       `json:"generation"`
	StartedAt       time.Time                   `json:"started_at"`
	Outcome         string                      `json:"outcome"`
	Steps           []StartStep                 `json:"steps"`
	ReleaseEvidence *appcontrol.ReleaseEvidence `json:"release_evidence,omitempty"`
	// ReadySeconds is the time to the ready state, AdmittableSeconds to a passed gateway
	// probe, and IdleSeconds the warm wait from then until the first session was held.
	ReadySeconds      *float64 `json:"ready_seconds,omitempty"`
	AdmittableSeconds *float64 `json:"admittable_seconds,omitempty"`
	IdleSeconds       *float64 `json:"idle_seconds,omitempty"`
	// StartupCache is the start's cache outcome (ADR-153): hit, miss or captured; empty for
	// a revision without a startup cache.
	StartupCache string `json:"startup_cache,omitempty"`
}

func secondsBetween(from, to time.Time) *float64 {
	v := to.Sub(from).Seconds()
	return &v
}

// startBuilder accumulates one start. openedAt is when the running step began, servingAt
// when the replica became usable, and closed marks that no further step belongs to it.
type startBuilder struct {
	start     ReplicaStart
	openedAt  time.Time
	servingAt time.Time
	closed    bool
}

func newStartBuilder(kind string, e ReplicaEvent) *startBuilder {
	b := &startBuilder{start: ReplicaStart{
		Kind: kind, Generation: e.Generation, StartedAt: e.At, Outcome: StartInProgress, Steps: []StartStep{},
	}}
	if kind == StartRecycle {
		b.open(StepRecycle, e.At)
	}
	return b
}

func (b *startBuilder) closeStep(at time.Time) {
	if n := len(b.start.Steps); n > 0 && b.start.Steps[n-1].Seconds == nil {
		b.start.Steps[n-1].Seconds = secondsBetween(b.openedAt, at)
	}
}

func (b *startBuilder) open(name string, at time.Time) {
	b.closeStep(at)
	b.start.Steps = append(b.start.Steps, StartStep{Name: name})
	b.openedAt = at
}

// apply folds one event into the start.
func (b *startBuilder) apply(e ReplicaEvent) {
	switch {
	case e.Kind == timelineStartupCache:
		// A capture lands after the start is admittable; it still belongs to this start.
		b.start.StartupCache = e.Name
	case e.Kind == "release" && !b.closed:
		b.start.ReleaseEvidence = e.ReleaseEvidence
	case e.Kind == timelineSession:
		if !b.servingAt.IsZero() && b.start.IdleSeconds == nil {
			b.start.IdleSeconds = secondsBetween(b.servingAt, e.At)
		}
		b.finish()
	case b.closed:
	case e.Kind == timelinePhase:
		// A reported first step replaces the single unsplit recycle step.
		if n := len(b.start.Steps); n == 1 && b.start.Steps[0].Name == StepRecycle && b.start.Steps[0].Seconds == nil {
			b.start.Steps[0].Name = e.Name
			return
		}
		b.open(e.Name, e.At)
	case e.Kind == timelineState && e.Name == StateReady:
		b.start.Generation = e.Generation
		b.start.ReadySeconds = secondsBetween(b.start.StartedAt, e.At)
		b.start.Outcome = StateReady
		b.servingAt = e.At
		b.open(StepGatewayProbe, e.At)
	case e.Kind == timelineGatewayPath:
		b.closeStep(e.At)
		b.start.AdmittableSeconds = secondsBetween(b.start.StartedAt, e.At)
		b.start.Outcome = StartAdmittable
		b.servingAt = e.At
		b.closed = true
	case e.Kind == timelineState && e.Name != StateStarting:
		if b.start.Outcome == StartInProgress {
			b.closeStep(e.At)
			b.start.Outcome = e.Name
		}
		b.finish()
	}
}

// finish ends the start. A probe that never passed is dropped: the replica served, or
// stopped, without a recorded gateway path.
func (b *startBuilder) finish() {
	if n := len(b.start.Steps); n > 0 && b.start.Steps[n-1].Seconds == nil && b.start.Steps[n-1].Name == StepGatewayProbe {
		b.start.Steps = b.start.Steps[:n-1]
	}
	b.closed = true
}

// startTimings splits one replica's ordered timeline into its starts.
func startTimings(events []ReplicaEvent) []ReplicaStart {
	var (
		out []ReplicaStart
		cur *startBuilder
	)
	flush := func() {
		if cur != nil {
			out = append(out, cur.start)
		}
	}
	for _, e := range events {
		if e.Kind == timelineState && (e.Name == StateStarting || e.Name == StateRecycling) {
			if cur != nil {
				cur.apply(e)
			}
			flush()
			kind := StartCold
			if e.Name == StateRecycling {
				kind = StartRecycle
			}
			cur = newStartBuilder(kind, e)
			continue
		}
		if cur != nil {
			cur.apply(e)
		}
	}
	flush()
	return out
}

// replicaTimelines returns the ordered timeline of each listed replica at its current epoch,
// keeping the most recent events when the bound is exceeded.
func (s *Store) replicaTimelines(ctx context.Context, replicas []string) (map[string][]ReplicaEvent, error) {
	out := map[string][]ReplicaEvent{}
	if len(replicas) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
SELECT replica_id,generation,kind,name,at,release_evidence FROM (
 SELECT t.seq,t.replica_id,t.generation,t.kind,t.name,t.at,to_jsonb(t)->'release_evidence' AS release_evidence
 FROM app_replica_timeline t
 JOIN app_replicas r ON r.replica_id=t.replica_id AND r.agent_epoch=t.agent_epoch
 WHERE t.replica_id=ANY($1) ORDER BY t.seq DESC LIMIT $2) recent
ORDER BY seq`, replicas, maxTimelineEvents)
	if err != nil {
		return nil, fmt.Errorf("appdir: read replica timeline: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id string
			e  ReplicaEvent
		)
		if err := rows.Scan(&id, &e.Generation, &e.Kind, &e.Name, &e.At, &e.ReleaseEvidence); err != nil {
			return nil, fmt.Errorf("appdir: scan replica timeline: %w", err)
		}
		out[id] = append(out[id], e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("appdir: read replica timeline: %w", err)
	}
	return out, nil
}

// recentStarts returns the last few starts of one replica's timeline.
func recentStarts(events []ReplicaEvent) []ReplicaStart {
	starts := startTimings(events)
	if len(starts) > maxReportedStarts {
		starts = starts[len(starts)-maxReportedStarts:]
	}
	return starts
}

// validRecyclePhase accepts only the platform's recycle step codes.
func validRecyclePhase(phase appcontrol.StartupPhase) bool {
	switch phase {
	case appcontrol.StartupArtifacts, appcontrol.RecycleStop, appcontrol.RecycleBaseline,
		appcontrol.RecycleProcesses, appcontrol.RecycleReplace, appcontrol.StartupApplication, appcontrol.StartupWarmup:
		return true
	}
	return false
}

// recordRecyclePhase stores the step of a recycle the member's own epoch is running.
func recordRecyclePhase(ctx context.Context, tx pgx.Tx, m Member, id string, phase appcontrol.StartupPhase) error {
	if !validRecyclePhase(phase) {
		return ErrStateConflict
	}
	tag, err := tx.Exec(ctx, `UPDATE app_replicas SET org_recycle_phase=$4,updated_at=now()
WHERE replica_id=$1 AND agent_id=$2 AND agent_epoch=$3 AND state='recycling' AND org_revision_id IS NOT NULL`,
		id, m.ID, m.Epoch, phase)
	if err != nil {
		return fmt.Errorf("appdir: record recycle step: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrStateConflict
	}
	return nil
}

// RecordRecyclePhase times one step of a local replica's recycle.
func (d LocalRolloutDirectory) RecordRecyclePhase(ctx context.Context, m Member, id string, phase appcontrol.StartupPhase) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error { return recordRecyclePhase(ctx, tx, m, id, phase) })
}

// RecordRecyclePhase times one step of a prepared worker's recycle.
func (d PreparedWorkerDirectory) RecordRecyclePhase(ctx context.Context, m Member, id string, phase appcontrol.StartupPhase) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error { return recordRecyclePhase(ctx, tx, m, id, phase) })
}

// Launch milestones of a prepared allocation. The first six are rows of migration 0036's
// app_allocation_timeline; the last two come from the allocation's replica timelines.
const (
	LaunchIntent             = AllocIntent
	LaunchProviderRunning    = AllocRunning
	LaunchChallengeIssued    = "challenge_issued"
	LaunchCredentialRedeemed = "credential_redeemed"
	LaunchAgentJoined        = "agent_joined"
	LaunchArtifactGrants     = "artifact_grants_issued"
	LaunchArtifactVerified   = "artifact_verified"
	LaunchReplicaClaimed     = "replica_claimed"
	LaunchAdmittable         = StartAdmittable

	maxLaunchEvents = 256
)

// AllocationEvent is one allocation timeline row.
type AllocationEvent struct {
	Name string
	At   time.Time
}

// LaunchMilestone is the first time a launch reached a point, measured from the recorded
// intent and from the milestone before it.
type LaunchMilestone struct {
	Name               string    `json:"name"`
	At                 time.Time `json:"at"`
	SinceIntentSeconds float64   `json:"since_intent_seconds"`
	StepSeconds        float64   `json:"step_seconds"`
}

// AllocationLaunch times an allocation's first launch on the directory's clock, from the
// recorded intent to the first admittable replica.
type AllocationLaunch struct {
	StartedAt         time.Time         `json:"started_at"`
	Milestones        []LaunchMilestone `json:"milestones"`
	AdmittableSeconds *float64          `json:"admittable_seconds,omitempty"`
}

// launchTimings keeps the first occurrence of each milestone after the intent, in time
// order. Later epochs repeat the join and verification; they are not part of the launch.
func launchTimings(events []AllocationEvent, claimed, admittable *time.Time) *AllocationLaunch {
	launched := map[string]bool{
		LaunchProviderRunning: true, LaunchChallengeIssued: true, LaunchCredentialRedeemed: true,
		LaunchAgentJoined: true, LaunchArtifactGrants: true, LaunchArtifactVerified: true,
		LaunchImagePullStarted: true, LaunchImagePulled: true, LaunchImagePullFailed: true,
	}
	var (
		launch *AllocationLaunch
		points []AllocationEvent
		seen   = map[string]bool{}
	)
	for _, e := range events {
		switch {
		case launch == nil && e.Name == LaunchIntent:
			launch = &AllocationLaunch{StartedAt: e.At, Milestones: []LaunchMilestone{}}
		case launch != nil && launched[e.Name] && !seen[e.Name]:
			seen[e.Name] = true
			points = append(points, e)
		}
	}
	if launch == nil {
		return nil
	}
	if claimed != nil {
		points = append(points, AllocationEvent{Name: LaunchReplicaClaimed, At: *claimed})
	}
	if admittable != nil {
		points = append(points, AllocationEvent{Name: LaunchAdmittable, At: *admittable})
		launch.AdmittableSeconds = secondsBetween(launch.StartedAt, *admittable)
	}
	sort.SliceStable(points, func(i, j int) bool { return points[i].At.Before(points[j].At) })
	previous := launch.StartedAt
	for _, e := range points {
		launch.Milestones = append(launch.Milestones, LaunchMilestone{
			Name: e.Name, At: e.At,
			SinceIntentSeconds: e.At.Sub(launch.StartedAt).Seconds(), StepSeconds: e.At.Sub(previous).Seconds(),
		})
		previous = e.At
	}
	return launch
}

// allocationLaunch reads one allocation's launch from its timeline and its replicas'.
func (s *Store) allocationLaunch(ctx context.Context, allocation string) (*AllocationLaunch, error) {
	// An older schema has no launch ledger; the worker is still readable without one.
	var hasTimeline bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass('app_allocation_timeline') IS NOT NULL
  AND to_regclass('app_replica_timeline') IS NOT NULL`).Scan(&hasTimeline); err != nil {
		return nil, err
	}
	if !hasTimeline {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT name,at FROM app_allocation_timeline WHERE allocation_id=$1 ORDER BY seq LIMIT $2`,
		allocation, maxLaunchEvents)
	if err != nil {
		return nil, fmt.Errorf("appdir: read allocation timeline: %w", err)
	}
	defer rows.Close()
	var events []AllocationEvent
	for rows.Next() {
		var e AllocationEvent
		if err := rows.Scan(&e.Name, &e.At); err != nil {
			return nil, fmt.Errorf("appdir: scan allocation timeline: %w", err)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("appdir: read allocation timeline: %w", err)
	}
	var claimed, admittable *time.Time
	err = s.pool.QueryRow(ctx, `
SELECT min(t.at) FILTER (WHERE t.kind='state' AND t.name='starting'),
       min(t.at) FILTER (WHERE t.kind='gateway_path')
FROM app_replica_timeline t JOIN app_replicas r ON r.replica_id=t.replica_id
WHERE r.agent_id=$1 AND r.org_revision_id IS NOT NULL`, allocation).Scan(&claimed, &admittable)
	if err != nil {
		return nil, fmt.Errorf("appdir: read first replica start: %w", err)
	}
	return launchTimings(events, claimed, admittable), nil
}
