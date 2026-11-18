package appdir

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ErrOrgQuota means one more allocation would exceed an organization or app fleet limit.
// The scaler counts the refusal and retries on a later pass.
var ErrOrgQuota = errors.New("appdir: organization fleet quota reached")

// FleetLimits are operator-owned limits for an organization or app. Zero means no limit.
type FleetLimits struct {
	MaxAllocations       int            `json:"max_allocations"`
	MaxGPUs              int            `json:"max_gpus"`
	MaxHourlyCostMicros  int64          `json:"max_hourly_cost_micros"`
	MaxCreatesPerMinute  int            `json:"max_creates_per_minute"`
	MaxStagedDeployments int            `json:"max_staged_deployments"`
	MaxGPUsByType        map[string]int `json:"max_gpus_by_type,omitempty"`
}

// FleetLimitsUpdate changes only the supplied limits; a zero value clears that limit.
type FleetLimitsUpdate struct {
	MaxAllocations       *int            `json:"max_allocations"`
	MaxGPUs              *int            `json:"max_gpus"`
	MaxHourlyCostMicros  *int64          `json:"max_hourly_cost_micros"`
	MaxCreatesPerMinute  *int            `json:"max_creates_per_minute"`
	MaxStagedDeployments *int            `json:"max_staged_deployments"`
	MaxGPUsByType        map[string]*int `json:"max_gpus_by_type"`
}

// FleetUsage includes staged deployments and reservations held by pending, running,
// unknown and stopping allocations.
type FleetUsage struct {
	Allocations       int            `json:"allocations"`
	GPUs              int            `json:"gpus"`
	HourlyCostMicros  int64          `json:"hourly_cost_micros"`
	CreatesLastMinute int            `json:"creates_last_minute"`
	StagedDeployments int            `json:"staged_deployments"`
	GPUsByType        map[string]int `json:"gpus_by_type,omitempty"`
}

// OrgFleet is the operator view of fleet limits and current usage in one scope.
type OrgFleet struct {
	Limits FleetLimits `json:"limits"`
	Usage  FleetUsage  `json:"usage"`
}

// reservationUnits are the units one allocation holds, recorded in its reservation.
type reservationUnits struct {
	Instances        int    `json:"instances"`
	GPUCount         int    `json:"gpu_count"`
	GPUType          string `json:"gpu_type"`
	HourlyCostMicros int64  `json:"hourly_cost_micros"`
}

// quotaRefusal returns why one more allocation of want would exceed the limits, or "".
func quotaRefusal(l FleetLimits, used FleetUsage, want reservationUnits) string {
	typeLimit, typeUsed := l.MaxGPUsByType[want.GPUType], used.GPUsByType[want.GPUType]
	switch {
	case l.MaxAllocations > 0 && used.Allocations+want.Instances > l.MaxAllocations:
		return fmt.Sprintf("allocations %d+%d exceed %d", used.Allocations, want.Instances, l.MaxAllocations)
	case l.MaxGPUs > 0 && used.GPUs+want.GPUCount > l.MaxGPUs:
		return fmt.Sprintf("GPUs %d+%d exceed %d", used.GPUs, want.GPUCount, l.MaxGPUs)
	case want.GPUCount > 0 && typeLimit > 0 && typeUsed+want.GPUCount > typeLimit:
		return fmt.Sprintf("%s GPUs %d+%d exceed %d", want.GPUType, typeUsed, want.GPUCount, typeLimit)
	case l.MaxHourlyCostMicros > 0 && want.HourlyCostMicros > l.MaxHourlyCostMicros-used.HourlyCostMicros:
		return fmt.Sprintf("hourly cost %d+%d micros exceeds %d", used.HourlyCostMicros, want.HourlyCostMicros, l.MaxHourlyCostMicros)
	case l.MaxCreatesPerMinute > 0 && used.CreatesLastMinute >= l.MaxCreatesPerMinute:
		return fmt.Sprintf("%d creates in the last minute reach %d", used.CreatesLastMinute, l.MaxCreatesPerMinute)
	}
	return ""
}

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func fleetLimits(ctx context.Context, q queryer, org, app string) (FleetLimits, error) {
	var limits FleetLimits
	err := q.QueryRow(ctx, `
SELECT COALESCE(max_allocations,0), COALESCE(max_gpus,0), COALESCE(max_hourly_cost_micros,0),
       COALESCE(max_creates_per_minute,0), COALESCE(max_staged_deployments,0), max_gpus_by_type
FROM app_org_fleet_limits WHERE org_id=$1 AND app=$2`, org, app).Scan(
		&limits.MaxAllocations, &limits.MaxGPUs, &limits.MaxHourlyCostMicros, &limits.MaxCreatesPerMinute,
		&limits.MaxStagedDeployments, &limits.MaxGPUsByType)
	return limits, err
}

// fleetUsage counts reservations across clusters. Very old reservations recorded no GPU or cost.
func fleetUsage(ctx context.Context, q queryer, org, app string) (FleetUsage, error) {
	var usage FleetUsage
	err := q.QueryRow(ctx, `
WITH reservations AS (
  SELECT state IN ('intent','running','unknown','terminating') AS live, created_at,
         NULLIF(reservation,'')::jsonb AS units
  FROM app_allocations WHERE org_id=$1 AND NOT orphan AND ($2='' OR app=$2)
    AND (state IN ('intent','running','unknown','terminating') OR created_at>now()-interval '1 minute')
), usage AS (
  SELECT live, created_at, COALESCE((units->>'gpu_count')::int,0) AS gpus,
         COALESCE((units->>'hourly_cost_micros')::bigint,0) AS cost, units->>'gpu_type' AS gpu_type
  FROM reservations
), gpu_totals AS (
  SELECT gpu_type, sum(gpus) AS gpus
  FROM usage WHERE live AND gpu_type<>'' AND gpus>0 GROUP BY gpu_type
)
SELECT count(*) FILTER (WHERE live)::int,
  COALESCE(sum(gpus) FILTER (WHERE live),0)::int,
  COALESCE(sum(cost) FILTER (WHERE live),0)::bigint,
  count(*) FILTER (WHERE created_at > now() - interval '1 minute')::int,
  (SELECT jsonb_object_agg(gpu_type,gpus) FROM gpu_totals)
FROM usage`, org, app).Scan(
		&usage.Allocations, &usage.GPUs, &usage.HourlyCostMicros, &usage.CreatesLastMinute, &usage.GPUsByType)
	return usage, err
}

// checkFleetQuotas is called under the allocator's organization lock. The first
// check is the aggregate budget, the second is the app's independent budget.
func checkFleetQuotas(ctx context.Context, q queryer, org, app string, units reservationUnits) error {
	for _, scope := range []string{"", app} {
		limits, err := fleetLimits(ctx, q, org, scope)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		usage, err := fleetUsage(ctx, q, org, scope)
		if err != nil {
			return err
		}
		if reason := quotaRefusal(limits, usage, units); reason != "" {
			if scope != "" {
				return fmt.Errorf("%w: app %s: %s", ErrOrgQuota, scope, reason)
			}
			return fmt.Errorf("%w: %s", ErrOrgQuota, reason)
		}
	}
	return nil
}

// OrgFleet is called only by the trusted operator API.
func (s *Store) OrgFleet(ctx context.Context, org string) (OrgFleet, error) {
	return s.Fleet(ctx, org, "")
}

// Fleet reports the selected app or organization policy and usage to the operator.
func (s *Store) Fleet(ctx context.Context, org, app string) (OrgFleet, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_organizations o WHERE o.org_id=$1
  AND ($2='' OR EXISTS (SELECT 1 FROM app_registry WHERE tenant_id=o.org_id AND app=$2)))`, org, app).Scan(&exists); err != nil {
		return OrgFleet{}, err
	}
	if !exists {
		return OrgFleet{}, ErrNotFound
	}
	limits, err := fleetLimits(ctx, s.pool, org, app)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return OrgFleet{}, err
	}
	usage, err := fleetUsage(ctx, s.pool, org, app)
	if err != nil {
		return OrgFleet{}, err
	}
	err = s.pool.QueryRow(ctx, `SELECT count(*) FROM app_org_deployment_operations
WHERE org_id=$1 AND ($2='' OR app=$2) AND state='staged'`, org, app).Scan(&usage.StagedDeployments)
	return OrgFleet{Limits: limits, Usage: usage}, err
}

// UpdateOrgFleetLimits sets operator-owned fleet limits; only supplied fields change and zero
// clears one. Live allocations are never stopped by a lower limit: it applies to new creates.
func (s *Store) UpdateOrgFleetLimits(ctx context.Context, org string, u FleetLimitsUpdate) error {
	return s.UpdateFleetLimits(ctx, org, "", u)
}

// UpdateFleetLimits patches an operator policy. Staging already has a fixed per-app cap of one.
func (s *Store) UpdateFleetLimits(ctx context.Context, org, app string, u FleetLimitsUpdate) error {
	if !u.valid() || (app != "" && u.MaxStagedDeployments != nil) {
		return ErrOrgConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var archiving bool
	err = tx.QueryRow(ctx, "SELECT archive_requested_at IS NOT NULL FROM app_organizations WHERE org_id=$1 FOR UPDATE", org).Scan(&archiving)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if archiving {
		return ErrOrgArchiving
	}
	if app != "" {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_registry WHERE tenant_id=$1 AND app=$2)`, org, app).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
	}
	var gpuLimits any
	if len(u.MaxGPUsByType) != 0 {
		limits := make(map[string]int)
		err := tx.QueryRow(ctx, `SELECT max_gpus_by_type FROM app_org_fleet_limits WHERE org_id=$1 AND app=$2`, org, app).Scan(&limits)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		for gpuType, cap := range u.MaxGPUsByType {
			if *cap == 0 {
				delete(limits, gpuType)
			} else {
				limits[gpuType] = *cap
			}
		}
		gpuLimits = limits
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO app_org_fleet_limits (org_id,max_allocations,max_gpus,max_hourly_cost_micros,max_creates_per_minute,max_staged_deployments,max_gpus_by_type,app)
VALUES ($1,NULLIF($2::integer,0),NULLIF($3::integer,0),NULLIF($4::bigint,0),NULLIF($5::integer,0),NULLIF($6::integer,0),COALESCE($7::jsonb,'{}'::jsonb),$8)
ON CONFLICT (org_id,app) DO UPDATE SET
  max_allocations=CASE WHEN $2::integer IS NULL THEN app_org_fleet_limits.max_allocations ELSE EXCLUDED.max_allocations END,
  max_gpus=CASE WHEN $3::integer IS NULL THEN app_org_fleet_limits.max_gpus ELSE EXCLUDED.max_gpus END,
  max_hourly_cost_micros=CASE WHEN $4::bigint IS NULL THEN app_org_fleet_limits.max_hourly_cost_micros ELSE EXCLUDED.max_hourly_cost_micros END,
  max_creates_per_minute=CASE WHEN $5::integer IS NULL THEN app_org_fleet_limits.max_creates_per_minute ELSE EXCLUDED.max_creates_per_minute END,
  max_staged_deployments=CASE WHEN $6::integer IS NULL THEN app_org_fleet_limits.max_staged_deployments ELSE EXCLUDED.max_staged_deployments END,
  max_gpus_by_type=COALESCE($7::jsonb,app_org_fleet_limits.max_gpus_by_type),
  updated_at=now()`, org, u.MaxAllocations, u.MaxGPUs, u.MaxHourlyCostMicros, u.MaxCreatesPerMinute, u.MaxStagedDeployments, gpuLimits, app); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
DELETE FROM app_org_fleet_limits WHERE org_id=$1 AND app=$2 AND max_allocations IS NULL AND max_gpus IS NULL
  AND max_hourly_cost_micros IS NULL AND max_creates_per_minute IS NULL AND max_staged_deployments IS NULL
  AND max_gpus_by_type='{}'::jsonb`, org, app); err != nil {
		return err
	}
	target := app
	if target == "" {
		target = org
	}
	if err := auditOrg(ctx, tx, org, orgActor{kind: "operator", id: "platform-admin"}, "fleet_limit.set", target); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (u FleetLimitsUpdate) valid() bool {
	for gpuType, cap := range u.MaxGPUsByType {
		if gpuType == "" || strings.TrimSpace(gpuType) != gpuType || strings.ContainsAny(gpuType, "\x00\r\n") ||
			cap == nil || *cap < 0 || *cap > math.MaxInt32 {
			return false
		}
	}
	small := func(v *int) bool { return v == nil || (*v >= 0 && *v <= math.MaxInt32) }
	return (u.MaxAllocations != nil || u.MaxGPUs != nil || u.MaxHourlyCostMicros != nil || u.MaxCreatesPerMinute != nil || u.MaxStagedDeployments != nil || len(u.MaxGPUsByType) != 0) &&
		small(u.MaxAllocations) && small(u.MaxGPUs) && small(u.MaxCreatesPerMinute) && small(u.MaxStagedDeployments) &&
		(u.MaxHourlyCostMicros == nil || *u.MaxHourlyCostMicros >= 0)
}
