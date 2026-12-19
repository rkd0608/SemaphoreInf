package appdir

import "testing"

func TestMeasuredColdStartReplacesTheFixedEstimate(t *testing.T) {
	for name, tc := range map[string]struct {
		samples  []float64
		want     int64
		measured bool
	}{
		"none":        {nil, CatalogColdStartSeconds, false},
		"too few":     {[]float64{300, 310}, CatalogColdStartSeconds, false},
		"p95 rounded": {[]float64{220.2, 240.5, 557.35, 230, 250}, 558, true},
		"floor":       {[]float64{5, 6, 7}, MinCatalogColdStartSeconds, true},
		"ceiling":     {[]float64{9000, 9100, 9200}, MaxCatalogColdStartSeconds, true},
	} {
		got, measured := measuredColdStart(tc.samples)
		if got != tc.want || measured != tc.measured {
			t.Errorf("%s: %d %v, want %d %v", name, got, measured, tc.want, tc.measured)
		}
	}
	samples := []float64{3, 2, 1}
	_, _ = measuredColdStart(samples)
	if samples[0] != 3 {
		t.Fatal("the caller's samples must not be reordered")
	}
}

func TestPgCatalogStartChargesTheMeasuredP95(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	if err := f.Migrate(ctx, catalogMigrations+"0035_replica_timeline.sql", catalogMigrations+"0036_allocation_timeline.sql"); err != nil {
		t.Fatal(err)
	}
	f.reviewedGPUCost(t, "H100", 3_600_000) // $3.60/h: 1,000 micros a second
	const app = "catalog-qwen-m-20261217"
	f.servingModel(t, "qwen/m", "2026-12-17", "apache-2.0", app, false)
	start := func() CatalogStartDecision {
		t.Helper()
		f.exec(t, `UPDATE catalog_start_requests SET requested_at = requested_at - interval '3 hours'`)
		d, err := f.RecordCatalogStartRequest(ctx, CatalogStartRequest{Model: "qwen/m", Revision: "2026-12-17", OrgID: "org_x", Purpose: "api"})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := start(); d.EstimatedCostMicros != 1_000*CatalogColdStartSeconds {
		t.Fatalf("without measurements the fixed estimate holds: %+v", d)
	}
	// Three fresh starts of the revision took 200, 240 and 300 seconds to admittable.
	for i, took := range []int{200, 240, 300} {
		id := "alloc-measured-" + string(rune('a'+i))
		f.exec(t, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch,
  created_at, updated_at, org_id, profile_id, placement, reservation, org_revision_id)
VALUES ($1,'local',$2,'spec-a','running','ctl',1, clock_timestamp(), clock_timestamp(), $3,'local-h100','local',
  '{"instances":1,"gpu_count":1,"gpu_type":"H100","hourly_cost_micros":1}', 'rev-measured')`, id, app, f.org)
		f.exec(t, `DELETE FROM app_allocation_timeline WHERE allocation_id=$1`, id)
		f.exec(t, `INSERT INTO app_allocation_timeline (allocation_id, name, at) VALUES ($1, $2, clock_timestamp() - make_interval(secs => $3))`,
			id, LaunchIntent, took)
		f.exec(t, `INSERT INTO app_members (member_id, kind, epoch, address, renewed_at, expires_at)
VALUES ($1,'agent',1,'127.0.0.1',clock_timestamp(),clock_timestamp()+interval '1 hour')`, id)
		f.exec(t, `INSERT INTO app_replicas (replica_id, app, agent_id, agent_epoch, endpoint, capacity, spec_sha256, state, generation, restart_after_session)
VALUES ($1, $2, $3, 1, 'http://127.0.0.1:9/x', 1, 'spec-a', 'ready', 1, false)`, id+"-r", app, id)
		f.exec(t, `DELETE FROM app_replica_timeline WHERE replica_id=$1`, id+"-r")
		f.exec(t, `INSERT INTO app_replica_timeline (replica_id, agent_epoch, generation, kind, name, at) VALUES ($1, 1, 1, 'gateway_path', 'healthy', clock_timestamp())`, id+"-r")
	}
	// The p95 of three is the slowest; a second of test latency may round it up.
	if d := start(); d.EstimatedCostMicros < 1_000*300 || d.EstimatedCostMicros > 1_000*302 {
		t.Fatalf("the measured p95 is charged: %+v", d)
	}
	// Starts that restored a startup cache are fast, but the next start may miss: they never
	// lower the charge.
	if err := f.Migrate(ctx, catalogMigrations+"0128_startup_caches.sql"); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		id := "alloc-hit-" + string(rune('a'+i))
		f.exec(t, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch,
  created_at, updated_at, org_id, profile_id, placement, reservation, org_revision_id)
VALUES ($1,'local',$2,'spec-a','running','ctl',1, clock_timestamp(), clock_timestamp(), $3,'local-h100','local',
  '{"instances":1,"gpu_count":1,"gpu_type":"H100","hourly_cost_micros":1}', 'rev-measured')`, id, app, f.org)
		f.exec(t, `INSERT INTO app_allocation_timeline (allocation_id, name, at) VALUES ($1, $2, clock_timestamp() - interval '40 seconds')`, id, LaunchIntent)
		f.exec(t, `INSERT INTO app_members (member_id, kind, epoch, address, renewed_at, expires_at)
VALUES ($1,'agent',1,'127.0.0.1',clock_timestamp(),clock_timestamp()+interval '1 hour')`, id)
		f.exec(t, `INSERT INTO app_replicas (replica_id, app, agent_id, agent_epoch, endpoint, capacity, spec_sha256, state, generation, restart_after_session)
VALUES ($1, $2, $3, 1, 'http://127.0.0.1:9/x', 1, 'spec-a', 'ready', 1, false)`, id+"-r", app, id)
		f.exec(t, `INSERT INTO app_replica_timeline (replica_id, agent_epoch, generation, kind, name, at) VALUES ($1, 1, 1, 'startup_cache', 'hit', clock_timestamp())`, id+"-r")
		f.exec(t, `INSERT INTO app_replica_timeline (replica_id, agent_epoch, generation, kind, name, at) VALUES ($1, 1, 1, 'gateway_path', 'healthy', clock_timestamp())`, id+"-r")
	}
	if d := start(); d.EstimatedCostMicros < 1_000*300 || d.EstimatedCostMicros > 1_000*302 {
		t.Fatalf("cache hits lowered the charge: %+v", d)
	}
}
