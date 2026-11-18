package appdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Organization cache volumes (ADR-065): block volumes that hold one organization's artifact
// file store and move between that organization's dedicated workers.

// Cache volume observations.
const (
	CacheDetached = "detached"
	CacheAttached = "attached"
	CacheAbsent   = "absent"
)

// DefaultCacheVolumeRetention is how long an unused volume stays in the pool.
const DefaultCacheVolumeRetention = 7 * 24 * time.Hour

// CacheVolumeLease names the volume a prepared worker must mount as its artifact store. An
// empty ProviderRef asks the provider to create the volume with the instance, tagged with ID.
type CacheVolumeLease struct {
	ID          string `json:"id"`
	ProviderRef string `json:"provider_ref,omitempty"`
}

// CacheObservation is the provider's view of one volume, found by its platform ID tag.
type CacheObservation struct {
	Ref, State, Organization, AttachedTo string
}

// CacheVolumeProvider is implemented by providers that can carry cache volumes. Inspect and
// Delete find a volume by its platform ID; Delete is idempotent.
type CacheVolumeProvider interface {
	CacheVolumeZone() string
	InspectCacheVolume(ctx context.Context, volumeID string) (CacheObservation, error)
	DeleteCacheVolume(ctx context.Context, volumeID string) error
}

func (a *Allocator) cacheProvider() (CacheVolumeProvider, bool) {
	p, ok := a.cfg.Provider.(CacheVolumeProvider)
	return p, ok && a.cfg.CacheVolumesPerOrg > 0
}

// pickCacheVolume runs inside the intent transaction, under the organization's fleet lock. It
// locks the most recently released available volume of the organization and zone, or reserves
// a new one below the organization's limit. existing reports which.
func (a *Allocator) pickCacheVolume(ctx context.Context, tx pgx.Tx, org string) (lease *CacheVolumeLease, existing bool, err error) {
	p, ok := a.cacheProvider()
	if !ok {
		return nil, false, nil
	}
	var id, ref string
	err = tx.QueryRow(ctx, `
SELECT volume_id, provider_ref FROM app_org_cache_volumes
WHERE org_id=$1 AND cluster=$2 AND zone=$3 AND state='available'
ORDER BY released_at DESC NULLS LAST, volume_id LIMIT 1
FOR UPDATE SKIP LOCKED`, org, a.cfg.Cluster, p.CacheVolumeZone()).Scan(&id, &ref)
	if err == nil {
		return &CacheVolumeLease{ID: id, ProviderRef: ref}, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, err
	}
	// Quarantined volumes count: they may still exist and hold the organization's data.
	var held int
	if err := tx.QueryRow(ctx, `
SELECT count(*)::int FROM app_org_cache_volumes WHERE org_id=$1 AND cluster=$2 AND state<>'deleted'`,
		org, a.cfg.Cluster).Scan(&held); err != nil {
		return nil, false, err
	}
	if held >= a.cfg.CacheVolumesPerOrg {
		return nil, false, nil
	}
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, false, err
	}
	return &CacheVolumeLease{ID: "cv_" + hex.EncodeToString(raw[:])}, false, nil
}

// leaseCacheVolume records the lease after the intent row exists, in the same transaction.
func (a *Allocator) leaseCacheVolume(ctx context.Context, tx pgx.Tx, org, allocation string, lease *CacheVolumeLease, existing bool) error {
	if lease == nil {
		return nil
	}
	if existing {
		tag, err := tx.Exec(ctx, `
UPDATE app_org_cache_volumes SET state='leased', allocation_id=$2, leased_at=clock_timestamp(), detail='', updated_at=clock_timestamp()
WHERE volume_id=$1 AND state='available'`, lease.ID, allocation)
		if err == nil && tag.RowsAffected() != 1 {
			err = ErrStateConflict
		}
		return err
	}
	p, _ := a.cacheProvider()
	_, err := tx.Exec(ctx, `
INSERT INTO app_org_cache_volumes (volume_id,org_id,cluster,zone,state,allocation_id,leased_at)
VALUES ($1,$2,$3,$4,'leased',$5,clock_timestamp())`, lease.ID, org, a.cfg.Cluster, p.CacheVolumeZone(), allocation)
	return err
}

// endRefusedLease ends the lease of an allocation whose create the provider refused: nothing
// was attached, so an existing volume returns to the pool and a planned one is dropped.
func (a *Allocator) endRefusedLease(ctx context.Context, allocation string) error {
	if _, ok := a.cacheProvider(); !ok {
		return nil
	}
	_, err := a.cfg.Store.pool.Exec(ctx, `
UPDATE app_org_cache_volumes
SET state=CASE WHEN provider_ref IS NULL THEN 'deleted' ELSE 'available' END,
    allocation_id=NULL, released_at=clock_timestamp(), detail='create refused', updated_at=clock_timestamp()
WHERE allocation_id=$1 AND state='leased'`, allocation)
	return err
}

type cacheVolumeRow struct {
	id, org, ref, state, allocationState string
}

// reconcileCacheVolumes records provider references, releases leases of terminal workers only
// after a confirmed detach, quarantines wrong observations, and deletes expired volumes.
func (a *Allocator) reconcileCacheVolumes(ctx context.Context) error {
	p, ok := a.cacheProvider()
	if !ok {
		return nil
	}
	retention := a.cfg.CacheVolumeRetention
	if retention <= 0 {
		retention = DefaultCacheVolumeRetention
	}
	if _, err := a.cfg.Store.pool.Exec(ctx, `
UPDATE app_org_cache_volumes v SET state='releasing', updated_at=clock_timestamp()
FROM app_allocations al
WHERE v.cluster=$1 AND v.state='leased' AND al.allocation_id=v.allocation_id AND al.state IN ('terminated','failed','absent')`,
		a.cfg.Cluster); err != nil {
		return err
	}
	if _, err := a.cfg.Store.pool.Exec(ctx, `
UPDATE app_org_cache_volumes SET state='deleting', detail='retention expired', updated_at=clock_timestamp()
WHERE cluster=$1 AND state='available' AND released_at < clock_timestamp()-make_interval(secs => $2)`,
		a.cfg.Cluster, retention.Seconds()); err != nil {
		return err
	}
	rows, err := a.cfg.Store.pool.Query(ctx, `
SELECT v.volume_id, v.org_id, COALESCE(v.provider_ref,''), v.state, COALESCE(al.state,'')
FROM app_org_cache_volumes v LEFT JOIN app_allocations al ON al.allocation_id=v.allocation_id
WHERE v.cluster=$1 AND (v.state IN ('releasing','deleting') OR (v.state='leased' AND v.provider_ref IS NULL))
ORDER BY v.volume_id`, a.cfg.Cluster)
	if err != nil {
		return err
	}
	volumes, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (cacheVolumeRow, error) {
		var v cacheVolumeRow
		err := r.Scan(&v.id, &v.org, &v.ref, &v.state, &v.allocationState)
		return v, err
	})
	if err != nil {
		return err
	}
	var first error
	for _, v := range volumes {
		if err := a.settleCacheVolume(ctx, p, v); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (a *Allocator) settleCacheVolume(ctx context.Context, p CacheVolumeProvider, v cacheVolumeRow) error {
	if v.state == "deleting" {
		call, cancel := a.call(ctx)
		err := p.DeleteCacheVolume(call, v.id)
		cancel()
		if err != nil {
			return fmt.Errorf("delete cache volume %s: %w", v.id, err)
		}
	}
	call, cancel := a.call(ctx)
	obs, err := p.InspectCacheVolume(call, v.id)
	cancel()
	if err != nil {
		return fmt.Errorf("inspect cache volume %s: %w", v.id, err)
	}
	foreign := obs.State != CacheAbsent && obs.Organization != v.org
	switch {
	case v.state == "deleting":
		if obs.State == CacheAbsent {
			return a.moveCacheVolume(ctx, v, "deleted", "", "deleted after retention")
		}
		return nil
	case v.state == "leased":
		// A running worker's volume: record the reference the provider assigned.
		if obs.State != CacheAbsent && !foreign {
			_, err := a.cfg.Store.pool.Exec(ctx, `
UPDATE app_org_cache_volumes SET provider_ref=$2, updated_at=clock_timestamp()
WHERE volume_id=$1 AND state='leased' AND provider_ref IS NULL`, v.id, obs.Ref)
			return err
		}
		return nil
	case foreign:
		return a.moveCacheVolume(ctx, v, "quarantined", "", "provider reports another organization")
	case obs.State == CacheAbsent && v.ref == "":
		// Planned with an instance that never created it.
		return a.moveCacheVolume(ctx, v, "deleted", "", "never created")
	case obs.State == CacheAbsent:
		return a.moveCacheVolume(ctx, v, "quarantined", "", "volume missing after its worker ended")
	case obs.State == CacheDetached:
		return a.moveCacheVolume(ctx, v, "available", obs.Ref, "")
	}
	// Still attached after its worker is terminal: keep it out of the pool and retry.
	_, err = a.cfg.Store.pool.Exec(ctx, `
UPDATE app_org_cache_volumes SET detail=$2, updated_at=clock_timestamp() WHERE volume_id=$1 AND state='releasing'`,
		v.id, "still attached to "+obs.AttachedTo)
	return err
}

// moveCacheVolume ends a lease, compare-and-set on the observed state.
func (a *Allocator) moveCacheVolume(ctx context.Context, v cacheVolumeRow, to, ref, detail string) error {
	_, err := a.cfg.Store.pool.Exec(ctx, `
UPDATE app_org_cache_volumes
SET state=$3, provider_ref=COALESCE(NULLIF($4,''),provider_ref), allocation_id=NULL,
    released_at=CASE WHEN $3='available' THEN clock_timestamp() ELSE released_at END,
    detail=$5, updated_at=clock_timestamp()
WHERE volume_id=$1 AND state=$2`, v.id, v.state, to, ref, detail)
	return err
}
