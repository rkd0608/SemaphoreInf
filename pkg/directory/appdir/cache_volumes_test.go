package appdir

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// cacheCloud is a prepared-worker provider with organization cache volumes. A volume created
// with an instance, or attached to one, detaches when that instance terminates.
type cacheCloud struct {
	*preparedFake
	vmu      sync.Mutex
	volumes  map[string]*fakeVolume // by volume ID (the platform's tag)
	requests []*CacheVolumeLease
	vseq     int
	deletes  []string
}

type fakeVolume struct {
	ref, org, attachedTo string
	gone                 bool
}

func newCacheCloud() *cacheCloud {
	return &cacheCloud{preparedFake: &preparedFake{fakeProvider: newFake(), revisions: map[string]string{}}, volumes: map[string]*fakeVolume{}}
}

func (c *cacheCloud) CacheVolumeZone() string { return "zone-a" }

func (c *cacheCloud) PreparedWorkerCapabilities() PreparedWorkerCapabilities {
	caps := c.preparedFake.PreparedWorkerCapabilities()
	caps.CacheVolumes = true
	return caps
}

func (c *cacheCloud) CreatePreparedRevision(ctx context.Context, req CreateRequest) (CreateResult, error) {
	result, err := c.preparedFake.CreatePreparedRevision(ctx, req)
	c.vmu.Lock()
	defer c.vmu.Unlock()
	c.requests = append(c.requests, req.CacheVolume)
	if err == nil && req.CacheVolume != nil {
		v, ok := c.volumes[req.CacheVolume.ID]
		if !ok {
			c.vseq++
			v = &fakeVolume{ref: fmt.Sprintf("vol-%d", c.vseq), org: req.Organization}
			c.volumes[req.CacheVolume.ID] = v
		}
		v.attachedTo = req.AllocationID
	}
	return result, err
}

func (c *cacheCloud) Terminate(ctx context.Context, ref string) error {
	err := c.preparedFake.Terminate(ctx, ref)
	c.fakeProvider.mu.Lock()
	tag := ""
	if r, ok := c.resources[ref]; ok {
		tag = r.AllocationID
	}
	c.fakeProvider.mu.Unlock()
	c.vmu.Lock()
	for _, v := range c.volumes {
		if v.attachedTo == tag {
			v.attachedTo = ""
		}
	}
	c.vmu.Unlock()
	return err
}

func (c *cacheCloud) InspectCacheVolume(_ context.Context, id string) (CacheObservation, error) {
	c.vmu.Lock()
	defer c.vmu.Unlock()
	v, ok := c.volumes[id]
	switch {
	case !ok || v.gone:
		return CacheObservation{State: CacheAbsent}, nil
	case v.attachedTo != "":
		return CacheObservation{Ref: v.ref, State: CacheAttached, Organization: v.org, AttachedTo: v.attachedTo}, nil
	}
	return CacheObservation{Ref: v.ref, State: CacheDetached, Organization: v.org}, nil
}

func (c *cacheCloud) DeleteCacheVolume(_ context.Context, id string) error {
	c.vmu.Lock()
	defer c.vmu.Unlock()
	c.deletes = append(c.deletes, id)
	if v, ok := c.volumes[id]; ok {
		v.gone = true
	}
	return nil
}

type cacheRow struct {
	id, state, ref, allocation string
}

func cacheVolumes(t *testing.T, s *Store) []cacheRow {
	t.Helper()
	rows, err := s.pool.Query(t.Context(), `
SELECT volume_id,state,COALESCE(provider_ref,''),COALESCE(allocation_id,'') FROM app_org_cache_volumes ORDER BY created_at, volume_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []cacheRow
	for rows.Next() {
		var r cacheRow
		if err := rows.Scan(&r.id, &r.state, &r.ref, &r.allocation); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func newCacheFleet(t *testing.T, perOrg int) (*preparedFleet, *cacheCloud) {
	t.Helper()
	cloud := newCacheCloud()
	f := newPreparedFleetWith(t, cloud)
	if err := f.s.Migrate(f.ctx, "../../../infra/migrations/0038_org_cache_volumes.sql"); err != nil {
		t.Fatal(err)
	}
	alloc, err := NewAllocator(f.ctx, AllocatorConfig{
		Store: f.s, Provider: cloud, Cluster: "c1", ID: "ctl-cache", TTL: time.Minute, AbsentGrace: 300 * time.Millisecond,
		CacheVolumesPerOrg: perOrg, CacheVolumeRetention: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.alloc = alloc
	f.cfg.Allocator = alloc
	return f, cloud
}

func (f *preparedFleet) activeRevision() string {
	f.t.Helper()
	var revision string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT active_revision_id FROM app_org_revision_state WHERE org_id=$1 AND app=$2`, f.org, fleetApp).Scan(&revision); err != nil {
		f.t.Fatal(err)
	}
	return revision
}

// releaseAndSettle releases an allocation and reconciles until its cache volume settles.
func (f *preparedFleet) releaseAndSettle(id string) {
	f.t.Helper()
	if err := f.alloc.Release(f.ctx, id); err != nil {
		f.t.Fatal(err)
	}
	for range 3 {
		if _, err := f.alloc.Reconcile(f.ctx); err != nil {
			f.t.Fatal(err)
		}
	}
}

// A worker leases a cache volume of its own organization at intent. It returns to the pool
// only after the worker is terminal and the volume observed detached, then the next worker of
// the organization gets the same volume.
func TestPgCacheVolumeLeasedAtIntentAndReturnedAfterConfirmedDetach(t *testing.T) {
	f, cloud := newCacheFleet(t, 1)
	revision := f.activeRevision()
	first, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, revision, 4)
	if err != nil {
		t.Fatal(err)
	}
	volumes := cacheVolumes(t, f.s)
	if len(volumes) != 1 || volumes[0].state != "leased" || volumes[0].allocation != first.ID ||
		cloud.requests[0] == nil || cloud.requests[0].ID != volumes[0].id || cloud.requests[0].ProviderRef != "" {
		t.Fatalf("first lease: %+v request %+v", volumes, cloud.requests[0])
	}
	// The organization's only volume is leased: the next worker starts without a cache.
	second, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, revision, 4)
	if err != nil {
		t.Fatal(err)
	}
	if cloud.requests[1] != nil || len(cacheVolumes(t, f.s)) != 1 {
		t.Fatalf("second worker over the volume limit: %+v", cloud.requests[1])
	}
	// While the first worker is still running, reconciliation records the provider reference
	// and keeps the lease.
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if v := cacheVolumes(t, f.s)[0]; v.state != "leased" || v.ref != "vol-1" {
		t.Fatalf("running worker's volume: %+v", v)
	}
	f.releaseAndSettle(first.ID)
	if v := cacheVolumes(t, f.s)[0]; v.state != "available" || v.allocation != "" || v.ref != "vol-1" {
		t.Fatalf("volume after confirmed detach: %+v", v)
	}
	third, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, revision, 4)
	if err != nil {
		t.Fatal(err)
	}
	if r := cloud.requests[2]; r == nil || r.ID != cacheVolumes(t, f.s)[0].id || r.ProviderRef != "vol-1" {
		t.Fatalf("reuse request %+v", r)
	}
	if v := cacheVolumes(t, f.s)[0]; v.state != "leased" || v.allocation != third.ID {
		t.Fatalf("reused volume %+v", v)
	}
	_ = second
}

// A volume still attached after its worker ends stays out of the pool; a volume found missing
// or carrying another organization's tag is quarantined and never leased again.
func TestPgCacheVolumeReleaseNeedsTheRightObservation(t *testing.T) {
	f, cloud := newCacheFleet(t, 1)
	revision := f.activeRevision()
	first, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, revision, 4)
	if err != nil {
		t.Fatal(err)
	}
	id := cacheVolumes(t, f.s)[0].id
	// The instance ends but the provider still reports the volume attached.
	cloud.vmu.Lock()
	stuck := cloud.volumes[id].attachedTo
	cloud.vmu.Unlock()
	if err := f.alloc.Release(f.ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	cloud.vmu.Lock()
	cloud.volumes[id].attachedTo = stuck
	cloud.vmu.Unlock()
	for range 3 {
		if _, err := f.alloc.Reconcile(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if v := cacheVolumes(t, f.s)[0]; v.state != "releasing" {
		t.Fatalf("attached volume released: %+v", v)
	}
	// It reappears tagged for another organization: quarantined.
	cloud.vmu.Lock()
	cloud.volumes[id].attachedTo, cloud.volumes[id].org = "", "org_other"
	cloud.vmu.Unlock()
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if v := cacheVolumes(t, f.s)[0]; v.state != "quarantined" || v.allocation != "" {
		t.Fatalf("foreign-tagged volume: %+v", v)
	}
	// A quarantined volume is never leased; with the limit used, the next worker has none.
	if _, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, revision, 4); err != nil {
		t.Fatal(err)
	}
	if r := cloud.requests[len(cloud.requests)-1]; r != nil {
		t.Fatalf("quarantined volume leased or limit exceeded: %+v", r)
	}
}

// A create the provider refused leaves nothing attached: a volume that existed returns to the
// pool at once, and a volume that was to be created with the instance is dropped.
func TestPgCacheVolumeLeaseEndsWithARefusedCreate(t *testing.T) {
	f, cloud := newCacheFleet(t, 1)
	revision := f.activeRevision()
	cloud.mode = "not_created"
	if _, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, revision, 4); err != nil {
		t.Fatal(err)
	}
	if volumes := cacheVolumes(t, f.s); len(volumes) != 1 || volumes[0].state != "deleted" || volumes[0].allocation != "" {
		t.Fatalf("new volume after a refused create: %+v", volumes)
	}
	cloud.mode = "ok"
	first, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, revision, 4)
	if err != nil {
		t.Fatal(err)
	}
	f.releaseAndSettle(first.ID)
	cloud.mode = "not_created"
	if _, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, revision, 4); err != nil {
		t.Fatal(err)
	}
	var available int
	for _, v := range cacheVolumes(t, f.s) {
		if v.state == "available" {
			available++
		}
	}
	if available != 1 {
		t.Fatalf("existing volume after a refused create: %+v", cacheVolumes(t, f.s))
	}
}

// Volumes never cross organizations: the lease skips another organization's volume, and the
// database refuses leasing one to another organization's allocation.
func TestPgCacheVolumeNeverCrossesOrganizations(t *testing.T) {
	// Three: the first lease, the other zone's volume, and room for one more.
	f, cloud := newCacheFleet(t, 3)
	revision := f.activeRevision()
	f.exec(`INSERT INTO app_org_cache_volumes (volume_id,org_id,cluster,zone,provider_ref,state) VALUES ('cv_foreign','org_other','c1','zone-a','vol-foreign','available')`)
	first, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, revision, 4)
	if err != nil {
		t.Fatal(err)
	}
	if r := cloud.requests[0]; r == nil || r.ID == "cv_foreign" || r.ProviderRef != "" {
		t.Fatalf("lease took another organization's volume: %+v", r)
	}
	// Free the allocation's own lease first, so only the organization check can refuse.
	f.exec(`UPDATE app_org_cache_volumes SET state='available', provider_ref='vol-own', allocation_id=NULL WHERE allocation_id=$1`, first.ID)
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_org_cache_volumes SET state='leased', allocation_id=$1, leased_at=now() WHERE volume_id='cv_foreign'`, first.ID); err == nil {
		t.Fatal("database leased a volume to another organization's allocation")
	}
	// Another zone's volume is skipped as well.
	f.exec(`INSERT INTO app_org_cache_volumes (volume_id,org_id,cluster,zone,provider_ref,state) VALUES ('cv_zone_b',$1,'c1','zone-b','vol-b','available')`, f.org)
	if _, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, revision, 4); err != nil {
		t.Fatal(err)
	}
	if r := cloud.requests[1]; r == nil || r.ID == "cv_zone_b" {
		t.Fatalf("lease took another zone's volume: %+v", r)
	}
}

// Volumes unused for the retention period are deleted, and recorded deleted only once the
// provider no longer reports them.
func TestPgCacheVolumeRetention(t *testing.T) {
	f, cloud := newCacheFleet(t, 1)
	first, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, f.activeRevision(), 4)
	if err != nil {
		t.Fatal(err)
	}
	f.releaseAndSettle(first.ID)
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if v := cacheVolumes(t, f.s)[0]; v.state != "available" || len(cloud.deletes) != 0 {
		t.Fatalf("fresh volume deleted: %+v %v", v, cloud.deletes)
	}
	f.exec(`UPDATE app_org_cache_volumes SET released_at=now()-interval '2 hours'`)
	for range 2 {
		if _, err := f.alloc.Reconcile(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if v := cacheVolumes(t, f.s)[0]; v.state != "deleted" || len(cloud.deletes) != 1 {
		t.Fatalf("expired volume: %+v deletes=%v", v, cloud.deletes)
	}
}
