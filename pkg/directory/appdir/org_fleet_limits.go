package appdir

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
)

// ErrOrgQuota means one more allocation would exceed an organization's fleet limits. Nothing
// was created; the scaler counts the refusal and retries on a later pass.
var ErrOrgQuota = errors.New("appdir: organization fleet quota reached")

// FleetLimits are operator-owned per-organization allocation limits (CORE-05b). Zero means no
// limit. They bound concurrent allocations, GPUs and hourly cost across every cluster, and
// the rate of new creates.
type FleetLimits struct {
	MaxAllocations      int   `json:"max_allocations"`
	MaxGPUs             int   `json:"max_gpus"`
	MaxHourlyCostMicros int64 `json:"max_hourly_cost_micros"`
	MaxCreatesPerMinute int   `json:"max_creates_per_minute"`
}

// FleetLimitsUpdate changes only the supplied limits; a zero value clears that limit.
type FleetLimitsUpdate struct {
	MaxAllocations      *int   `json:"max_allocations"`
	MaxGPUs             *int   `json:"max_gpus"`
	MaxHourlyCostMicros *int64 `json:"max_hourly_cost_micros"`
	MaxCreatesPerMinute *int   `json:"max_creates_per_minute"`
}

// FleetUsage is what an organization's allocations hold. Pending, unknown and stopping
// allocations count: an ambiguous create or an unconfirmed release may still be running.
type FleetUsage struct {
	Allocations       int   `json:"allocations"`
	GPUs              int   `json:"gpus"`
	HourlyCostMicros  int64 `json:"hourly_cost_micros"`
	CreatesLastMinute int   `json:"creates_last_minute"`
}

// OrgFleet is the operator view of one organization's limits and current usage.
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
	switch {
	case l.MaxAllocations > 0 && used.Allocations+want.Instances > l.MaxAllocations:
		return fmt.Sprintf("allocations %d+%d exceed %d", used.Allocations, want.Instances, l.MaxAllocations)
	case l.MaxGPUs > 0 && used.GPUs+want.GPUCount > l.MaxGPUs:
		return fmt.Sprintf("GPUs %d+%d exceed %d", used.GPUs, want.GPUCount, l.MaxGPUs)
	case l.MaxHourlyCostMicros > 0 && used.HourlyCostMicros+want.HourlyCostMicros > l.MaxHourlyCostMicros:
		return fmt.Sprintf("hourly cost %d+%d micros exceeds %d", used.HourlyCostMicros, want.HourlyCostMicros, l.MaxHourlyCostMicros)
	case l.MaxCreatesPerMinute > 0 && used.CreatesLastMinute >= l.MaxCreatesPerMinute:
		return fmt.Sprintf("%d creates in the last minute reach %d", used.CreatesLastMinute, l.MaxCreatesPerMinute)
	}
	return ""
}

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// orgFleet reads an organization's limits and usage. A reservation recorded before CORE-05b
// counts as one instance with no GPU and no cost.
func orgFleet(ctx context.Context, q queryer, org string) (OrgFleet, error) {
	var f OrgFleet
	err := q.QueryRow(ctx, `
SELECT COALESCE(max_allocations,0), COALESCE(max_gpus,0), COALESCE(max_hourly_cost_micros,0), COALESCE(max_creates_per_minute,0)
FROM app_org_fleet_limits WHERE org_id=$1`, org).Scan(
		&f.Limits.MaxAllocations, &f.Limits.MaxGPUs, &f.Limits.MaxHourlyCostMicros, &f.Limits.MaxCreatesPerMinute)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return f, err
	}
	err = q.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE live)::int,
  COALESCE(sum(gpus) FILTER (WHERE live),0)::int,
  COALESCE(sum(cost) FILTER (WHERE live),0)::bigint,
  count(*) FILTER (WHERE created_at > now() - interval '1 minute')::int
FROM (SELECT state IN ('intent','running','unknown','terminating') AS live, created_at,
        COALESCE((NULLIF(reservation,'')::jsonb->>'gpu_count')::int,0) AS gpus,
        COALESCE((NULLIF(reservation,'')::jsonb->>'hourly_cost_micros')::bigint,0) AS cost
      FROM app_allocations WHERE org_id=$1 AND NOT orphan) x`, org).Scan(
		&f.Usage.Allocations, &f.Usage.GPUs, &f.Usage.HourlyCostMicros, &f.Usage.CreatesLastMinute)
	return f, err
}

// OrgFleet is called only by the trusted operator API.
func (s *Store) OrgFleet(ctx context.Context, org string) (OrgFleet, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_organizations WHERE org_id=$1)`, org).Scan(&exists); err != nil {
		return OrgFleet{}, err
	}
	if !exists {
		return OrgFleet{}, ErrNotFound
	}
	return orgFleet(ctx, s.pool, org)
}

// UpdateOrgFleetLimits sets operator-owned fleet limits; only supplied fields change and zero
// clears one. Live allocations are never stopped by a lower limit: it applies to new creates.
func (s *Store) UpdateOrgFleetLimits(ctx context.Context, org string, u FleetLimitsUpdate) error {
	if !u.valid() {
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
	if _, err := tx.Exec(ctx, `
INSERT INTO app_org_fleet_limits (org_id,max_allocations,max_gpus,max_hourly_cost_micros,max_creates_per_minute)
VALUES ($1,NULLIF($2::integer,0),NULLIF($3::integer,0),NULLIF($4::bigint,0),NULLIF($5::integer,0))
ON CONFLICT (org_id) DO UPDATE SET
  max_allocations=CASE WHEN $2::integer IS NULL THEN app_org_fleet_limits.max_allocations ELSE EXCLUDED.max_allocations END,
  max_gpus=CASE WHEN $3::integer IS NULL THEN app_org_fleet_limits.max_gpus ELSE EXCLUDED.max_gpus END,
  max_hourly_cost_micros=CASE WHEN $4::bigint IS NULL THEN app_org_fleet_limits.max_hourly_cost_micros ELSE EXCLUDED.max_hourly_cost_micros END,
  max_creates_per_minute=CASE WHEN $5::integer IS NULL THEN app_org_fleet_limits.max_creates_per_minute ELSE EXCLUDED.max_creates_per_minute END,
  updated_at=now()`, org, u.MaxAllocations, u.MaxGPUs, u.MaxHourlyCostMicros, u.MaxCreatesPerMinute); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
DELETE FROM app_org_fleet_limits WHERE org_id=$1 AND max_allocations IS NULL AND max_gpus IS NULL
  AND max_hourly_cost_micros IS NULL AND max_creates_per_minute IS NULL`, org); err != nil {
		return err
	}
	if err := auditOrg(ctx, tx, org, orgActor{kind: "operator", id: "platform-admin"}, "fleet_limit.set", org); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (u FleetLimitsUpdate) valid() bool {
	small := func(v *int) bool { return v == nil || (*v >= 0 && *v <= math.MaxInt32) }
	return (u.MaxAllocations != nil || u.MaxGPUs != nil || u.MaxHourlyCostMicros != nil || u.MaxCreatesPerMinute != nil) &&
		small(u.MaxAllocations) && small(u.MaxGPUs) && small(u.MaxCreatesPerMinute) &&
		(u.MaxHourlyCostMicros == nil || *u.MaxHourlyCostMicros >= 0)
}
