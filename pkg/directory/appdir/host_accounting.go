package appdir

import (
	"context"
	"github.com/jackc/pgx/v5"
	"math/big"
)

// HostCapacityUsage is physical exposure, separate from logical app GPU quotas.
// Unknown/quarantined hosts keep their full reservation. Hourly values are
// declared estimates, never invoices or a claim of measured billed spend.
type HostCapacityUsage struct {
	Machines      int64 `json:"machines"`
	GPUs          int64 `json:"physical_gpus"`
	AssignedGPUs  int64 `json:"assigned_gpus"`
	ReadyFreeGPUs int64 `json:"ready_free_gpus"`
	// QuarantinedGPUs are faulted devices kept out of placement (Plan 38 M4), including those an
	// operator is returning to service until the host confirms; never free.
	QuarantinedGPUs      int64         `json:"quarantined_gpus"`
	HourlyCostMicros     int64         `json:"declared_hourly_exposure_micros"`
	IdleHourlyCostMicros int64         `json:"declared_unassigned_hourly_micros"`
	Resources            HostResources `json:"physical_resources"`
	AssignedResources    HostResources `json:"assigned_resources"`
}

func (s *Store) HostPoolUsage(ctx context.Context, c Member, pool, org string) (HostCapacityUsage, error) {
	var out HostCapacityUsage
	err := s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT h.gpu_count,h.cpu_milli,h.memory_bytes,h.disk_bytes,h.hourly_cost_micros,h.state,COALESCE(m.expires_at>clock_timestamp(),false),COALESCE(a.gpus,0),COALESCE(a.cpu,0),COALESCE(a.memory,0),COALESCE(a.disk,0),(SELECT count(*) FROM app_host_devices d WHERE d.host_id=h.host_id AND d.health<>'healthy'),(SELECT count(*) FROM app_host_devices d WHERE d.host_id=h.host_id AND d.health<>'healthy' AND d.allocation_id IS NULL) FROM app_worker_hosts h LEFT JOIN app_members m ON m.member_id=h.host_id AND m.epoch=h.agent_epoch AND m.kind='host' LEFT JOIN LATERAL(SELECT sum(cardinality(gpu_uuids)) gpus,sum(cpu_milli) cpu,sum(memory_bytes) memory,sum(disk_bytes) disk FROM app_host_assignments WHERE host_id=h.host_id AND state<>'released') a ON true WHERE h.pool=$1 AND h.org_id=$2 AND h.controller_id=$3 AND h.controller_epoch=$4 AND h.state<>'retired' ORDER BY h.host_id LIMIT 10001`, pool, org, c.ID, c.Epoch)
		if err != nil {
			return err
		}
		defer rows.Close()
		totals := make([]big.Int, 12)
		for rows.Next() {
			var state string
			var g, cpu, mem, disk, cost, used, acpu, amem, adisk, quarantined, quarantinedFree int64
			var healthy bool
			if err := rows.Scan(&g, &cpu, &mem, &disk, &cost, &state, &healthy, &used, &acpu, &amem, &adisk, &quarantined, &quarantinedFree); err != nil {
				return err
			}
			out.Machines++
			if out.Machines > 10000 || g < used+quarantinedFree || cpu < acpu || mem < amem || disk < adisk || cpu <= 0 || cost < 0 {
				return ErrInvalid
			}
			free := int64(0)
			if healthy && state == "ready" {
				free = g - used - quarantinedFree
			}
			// Attribute GPU hosts by reserved GPU share, CPU-only hosts by CPU share.
			// Integer remainder stays idle. This is an estimate, not a billing policy.
			denominator, numerator := g, used
			if g == 0 {
				denominator, numerator = cpu, acpu
			}
			attributed := new(big.Int).Mul(big.NewInt(cost), big.NewInt(numerator))
			attributed.Quo(attributed, big.NewInt(denominator))
			idle := cost - attributed.Int64()
			values := []int64{g, used, free, cost, idle, cpu, mem, disk, acpu, amem, adisk, quarantined}
			for i, v := range values {
				totals[i].Add(&totals[i], big.NewInt(v))
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for i := range totals {
			if !totals[i].IsInt64() {
				return ErrInvalid
			}
		}
		out.GPUs = totals[0].Int64()
		out.AssignedGPUs = totals[1].Int64()
		out.ReadyFreeGPUs = totals[2].Int64()
		out.HourlyCostMicros = totals[3].Int64()
		out.IdleHourlyCostMicros = totals[4].Int64()
		out.Resources = HostResources{totals[5].Int64(), totals[6].Int64(), totals[7].Int64()}
		out.AssignedResources = HostResources{totals[8].Int64(), totals[9].Int64(), totals[10].Int64()}
		out.QuarantinedGPUs = totals[11].Int64()
		return nil
	})
	if err != nil {
		return HostCapacityUsage{}, err
	}
	return out, nil
}

func (p *HostPoolProvider) CapacityUsage(ctx context.Context, org string) (HostCapacityUsage, error) {
	return p.store.HostPoolUsage(ctx, p.actor(), p.cfg.Pool, org)
}
