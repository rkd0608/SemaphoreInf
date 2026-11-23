package appdir

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// fleetProvider is a prepared fake with a platform name and a switchable definite refusal.
type fleetProvider struct {
	*preparedFake
	name   string
	refuse ProviderCreateFailure
}

func (p *fleetProvider) ProviderName() string    { return p.name }
func (p *fleetProvider) ProfileGPU() appspec.GPU { return appspec.GPU{} }

func (p *fleetProvider) CreatePreparedRevision(ctx context.Context, req CreateRequest) (CreateResult, error) {
	p.mu.Lock()
	refuse := p.refuse
	p.mu.Unlock()
	if refuse != "" {
		return CreateResult{}, fmt.Errorf("%w: fixture refusal", refuse)
	}
	return p.preparedFake.CreatePreparedRevision(ctx, req)
}

func (p *fleetProvider) launched() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.revisions)
}

type fleetFixture struct {
	*preparedFleet
	cheap, dear *fleetProvider
	fleet       *Fleet
}

// newFleetFixture: one organization app, and two placements over the same PostgreSQL: a cheap
// "aws" placement and a dearer "nebius" one.
func newFleetFixture(t *testing.T, cheapCap, dearCap int) *fleetFixture {
	t.Helper()
	newProvider := func(name string) *fleetProvider {
		return &fleetProvider{preparedFake: &preparedFake{fakeProvider: newFake(), revisions: map[string]string{}}, name: name}
	}
	f := &fleetFixture{cheap: newProvider("aws"), dear: newProvider("nebius")}
	f.preparedFleet = newPreparedFleetWith(t, newProvider("unused"))
	clusters := []string{"fleet-aws", "fleet-nebius"}
	allocator := func(cluster string, p Provider, price int64) *Allocator {
		a, err := NewAllocator(f.ctx, AllocatorConfig{
			Store: f.s, Provider: p, Cluster: cluster, ID: "ctl-" + cluster, TTL: time.Minute,
			AbsentGrace: 300 * time.Millisecond, Pricing: Pricing{InstanceMicrosPerHour: price}, Fleet: clusters,
		})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	var err error
	f.fleet, err = NewFleet([]Placement{
		{Name: "nebius-l40s", Allocator: allocator("fleet-nebius", f.dear, 2_000_000), MaxAllocations: dearCap},
		{Name: "aws-l4", Allocator: allocator("fleet-aws", f.cheap, 1_000_000), MaxAllocations: cheapCap},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.cfg = ScalerConfig{MaxAllocations: 8, IdleAfter: time.Hour}
	return f
}

// scaling sets the app's warm floor and ceiling, which drive demand.
func (f *fleetFixture) scaling(minWarm, maxReplicas int) {
	f.t.Helper()
	if _, err := f.s.pool.Exec(f.ctx, `
UPDATE app_registry SET spec = jsonb_set(jsonb_set(spec::jsonb, '{scaling,min_warm}', to_jsonb($2::int)), '{scaling,max_replicas}', to_jsonb($3::int))
WHERE app=$1`, fleetApp, minWarm, maxReplicas); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fleetFixture) clusterCounts() map[string]int {
	f.t.Helper()
	rows, err := f.s.pool.Query(f.ctx, `SELECT cluster, count(*)::int FROM app_allocations WHERE state IN ('intent','running','unknown') GROUP BY cluster`)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var c string
		var n int
		if err := rows.Scan(&c, &n); err != nil {
			f.t.Fatal(err)
		}
		out[c] = n
	}
	return out
}

// stageProviderListed deploys, prepares and activates a revision only the named providers
// may serve, and points the app's demand (the registry spec) at it.
func (f *fleetFixture) stageProviderListedRevision(t *testing.T, name string, providers []string, minWarm, maxReplicas int) string {
	f.t.Helper()
	spec := f.spec
	spec.Scaling.MinWarm, spec.Scaling.MaxReplicas = minWarm, maxReplicas
	spec.Placement = &appspec.Placement{Providers: providers}
	staged, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, name, f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	f.prepare(staged.RevisionID)
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_org_revision_state SET active_revision_id=$1, desired_revision_id=$1 WHERE org_id=$2 AND app=$3`,
		staged.RevisionID, f.org, fleetApp); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_registry SET spec=$2::jsonb WHERE app=$1`, fleetApp, string(f.specJSON(spec))); err != nil {
		t.Fatal(err)
	}
	return staged.RevisionID
}

// revisionBlocks counts the revision-wide placement blocks passes have recorded.
func (f *fleetFixture) revisionBlocks(revision string) int {
	f.t.Helper()
	var n int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_org_placement_blocks WHERE revision_id=$1`, revision).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func TestPgFleetPlacesCheapestFirstAndFallsBackOnRefusal(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	f.scaling(2, 4)
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 2 {
		t.Fatalf("first pass: %+v %v", report, err)
	}
	if got := f.clusterCounts(); got["fleet-aws"] != 2 || got["fleet-nebius"] != 0 {
		t.Fatalf("not cheapest first: %v", got)
	}
	// AWS runs out of capacity: the next workers start on Nebius in the same pass, with no
	// customer action, and each attempt leaves one intent at most.
	f.cheap.mu.Lock()
	f.cheap.refuse = ProviderCapacityUnavailable
	f.cheap.mu.Unlock()
	f.scaling(4, 4)
	report, err = f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 2 || report.ProviderFailures.Capacity != 1 {
		t.Fatalf("fallback pass: %+v %v", report, err)
	}
	if got := f.clusterCounts(); got["fleet-aws"] != 2 || got["fleet-nebius"] != 2 {
		t.Fatalf("after fallback: %v", got)
	}
	// The refusing placement cools down: the next pass does not ask it again.
	f.scaling(5, 6)
	report, err = f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 1 || report.ProviderFailures.Capacity != 0 {
		t.Fatalf("cooling pass: %+v %v", report, err)
	}
	// After the cooldown the cheap placement is tried again first.
	f.fleet.now = func() time.Time { return time.Now().Add(time.Hour) }
	f.cheap.mu.Lock()
	f.cheap.refuse = ""
	f.cheap.mu.Unlock()
	f.scaling(6, 6)
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	if got := f.clusterCounts(); got["fleet-aws"] != 3 || got["fleet-nebius"] != 3 {
		t.Fatalf("after cooldown: %v", got)
	}
}

func TestPgFleetCountsLimitsAcrossPlacementsAndHonoursCaps(t *testing.T) {
	f := newFleetFixture(t, 1, 8) // the cheap placement holds one worker
	f.scaling(3, 3)               // the app allows 3 workers across the whole fleet
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 3 {
		t.Fatalf("pass: %+v %v", report, err)
	}
	if got := f.clusterCounts(); got["fleet-aws"] != 1 || got["fleet-nebius"] != 2 {
		t.Fatalf("caps or fleet limit not honoured: %v", got)
	}
	again, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || again.Allocated != 0 {
		t.Fatalf("second pass started more than the app allows: %+v %v", again, err)
	}
	// The app's ceiling holds across placements even when one placement is asked directly.
	cheap := f.fleet.Placements()[1].Allocator
	if _, err := cheap.AllocatePreparedRevision(f.ctx, f.org, fleetApp, f.active(), 3); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("a placement ignored workers on the other placement: %v", err)
	}
}

func TestPgFleetHonoursARevisionsProviderList(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	spec := f.spec
	spec.Scaling.MinWarm, spec.Scaling.MaxReplicas = 2, 2
	spec.Placement = &appspec.Placement{Providers: []string{"nebius"}}
	staged, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, "nebius-only", f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	f.prepare(staged.RevisionID)
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_org_revision_state SET active_revision_id=$1, desired_revision_id=$1 WHERE org_id=$2 AND app=$3`,
		staged.RevisionID, f.org, fleetApp); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_registry SET spec=$2::jsonb WHERE app=$1`, fleetApp, string(f.specJSON(spec))); err != nil {
		t.Fatal(err)
	}
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 2 {
		t.Fatalf("pass: %+v %v", report, err)
	}
	if got := f.clusterCounts(); got["fleet-aws"] != 0 || got["fleet-nebius"] != 2 || f.cheap.launched() != 0 {
		t.Fatalf("a nebius-only revision landed elsewhere: %v (aws launches %d)", got, f.cheap.launched())
	}
	// Only AWS left with room: the revision waits rather than run where it may not.
	f.dear.mu.Lock()
	f.dear.refuse = ProviderQuotaExceeded
	f.dear.mu.Unlock()
	f.scaling(3, 3)
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	if f.cheap.launched() != 0 {
		t.Fatal("a refusal on the allowed provider spilled onto a disallowed one")
	}
}

func TestPgFleetRetiresFromTheDearestPlacementFirst(t *testing.T) {
	f := newFleetFixture(t, 1, 8)
	f.scaling(3, 3)
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	// Every worker serves one idle, long-ready replica. The enrollment guard that keeps an
	// unverified worker's replica from becoming ready is off in this test's own schema.
	if _, err := f.s.pool.Exec(f.ctx, `ALTER TABLE app_replicas DISABLE TRIGGER USER`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `
INSERT INTO app_members (member_id, kind, epoch, address, expires_at, renewed_at)
SELECT allocation_id, 'agent', 1, '10.0.0.1', now() + interval '1 hour', now() FROM app_allocations WHERE state='running'
ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `
INSERT INTO app_replicas (replica_id, app, spec_sha256, agent_id, agent_epoch, endpoint, capacity, held, generation, restart_after_session, state, org_revision_id, updated_at)
SELECT 'r-' || allocation_id, app, spec_sha256, allocation_id, 1, 'https://10.0.0.1:1/echo', 1, 0, 1, false, 'ready', org_revision_id, now() - interval '2 hours'
FROM app_allocations WHERE state='running'`); err != nil {
		t.Fatal(err)
	}
	f.scaling(1, 3) // one worker is enough now
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Retired != 2 {
		t.Fatalf("retire pass: %+v %v", report, err)
	}
	if got := f.clusterCounts(); got["fleet-aws"] != 1 || got["fleet-nebius"] != 0 {
		t.Fatalf("kept the dearer workers: %v", got)
	}
}

func TestNewFleetRefusesAnInconsistentFleet(t *testing.T) {
	if _, err := NewFleet(nil); err == nil {
		t.Fatal("empty fleet accepted")
	}
	a := &Allocator{cfg: AllocatorConfig{Cluster: "x", Provider: &preparedFake{fakeProvider: newFake()}}}
	if _, err := NewFleet([]Placement{{Name: "p", Allocator: a, MaxAllocations: 1}, {Name: "q", Allocator: a, MaxAllocations: 1}}); err == nil {
		t.Fatal("two placements on one cluster accepted")
	}
	b := &Allocator{cfg: AllocatorConfig{Cluster: "y", Provider: &preparedFake{fakeProvider: newFake()}}}
	if _, err := NewFleet([]Placement{{Name: "p", Allocator: a, MaxAllocations: 1}, {Name: "q", Allocator: b, MaxAllocations: 1}}); err == nil {
		t.Fatal("placements that do not count each other accepted")
	}
	plain := &Allocator{cfg: AllocatorConfig{Cluster: "z", Provider: newFake()}}
	if _, err := NewFleet([]Placement{{Name: "p", Allocator: plain, MaxAllocations: 1}}); err == nil {
		t.Fatal("a placement without prepared revisions accepted")
	}
}

// R6 MC-03/05 (2026-11-22): on staging a revision confined to Nebius aborted with a
// revision-wide "provider profile cannot serve this revision" block while its only eligible
// placement was temporarily out. A placement skipped as cooling or full is a wait, so a
// disallowed placement's rejection must not become the revision's fatal block.
func TestPgFleetACooledEligiblePlacementIsAWaitNotARevisionBlock(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	revision := f.stageProviderListedRevision(t, "nebius-cooling", []string{"nebius"}, 1, 1)
	// The allowed placement has just refused definitively (R6's zero-quota region): it cools.
	f.fleet.cool("nebius-l40s", revision)
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	if f.cheap.launched() != 0 {
		t.Fatal("the confined revision spilled onto its disallowed provider")
	}
	if blocks := f.revisionBlocks(revision); blocks != 0 {
		t.Fatalf("a cooling eligible placement was recorded as a revision block: %d", blocks)
	}
	// Supply returns: the revision admits on its allowed placement once the cool-down ends.
	f.fleet.now = func() time.Time { return time.Now().Add(time.Hour) }
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 1 {
		t.Fatalf("admission after the cool-down: %+v %v", report, err)
	}
	if f.dear.launched() != 1 || f.cheap.launched() != 0 {
		t.Fatalf("the revision did not return to its allowed placement: aws=%d nebius=%d",
			f.cheap.launched(), f.dear.launched())
	}
}

// The same invariant with the eligible placement full instead of cooling (R6 listed both).
func TestPgFleetAFullEligiblePlacementIsAWaitNotARevisionBlock(t *testing.T) {
	f := newFleetFixture(t, 8, 1) // the allowed placement holds one worker
	revision := f.stageProviderListedRevision(t, "nebius-full", []string{"nebius"}, 1, 1)
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	if f.dear.launched() != 1 || f.cheap.launched() != 0 {
		t.Fatalf("the confined revision did not start on its allowed placement: aws=%d nebius=%d",
			f.cheap.launched(), f.dear.launched())
	}
	// More warm workers are wanted but the allowed placement is full: the fleet waits,
	// and the disallowed placement's rejection is not the revision's block.
	f.scaling(2, 2)
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	if f.cheap.launched() != 0 {
		t.Fatal("demand beyond the allowed placement's cap spilled onto a disallowed provider")
	}
	if blocks := f.revisionBlocks(revision); blocks != 0 {
		t.Fatalf("a full eligible placement was recorded as a revision block: %d", blocks)
	}
	// Capacity returns: the next worker admits on the allowed placement alone.
	f.fleet.placements[0].MaxAllocations = 2
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 1 {
		t.Fatalf("admission with room again: %+v %v", report, err)
	}
	if f.dear.launched() != 2 || f.cheap.launched() != 0 {
		t.Fatalf("the extra worker did not return to the allowed placement: aws=%d nebius=%d",
			f.cheap.launched(), f.dear.launched())
	}
}

// The other half of the R6 contract: a revision no placement can ever serve is still
// blocked, with the honest reason.
func TestPgFleetStillBlocksARevisionNoPlacementCanEverServe(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	revision := f.stageProviderListedRevision(t, "gcp-only", []string{"gcp"}, 1, 1)
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Unallocatable != 1 {
		t.Fatalf("pass: %+v %v", report, err)
	}
	var reason string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT reason FROM app_org_placement_blocks WHERE revision_id=$1`,
		revision).Scan(&reason); err != nil || !strings.Contains(reason, "does not allow this provider") {
		t.Fatalf("a permanently unplaceable revision was not blocked: %q %v", reason, err)
	}
}

func TestPgFleetSinglePlacementPermissionDenialIsVisibleImmediately(t *testing.T) {
	f := newFleetFixture(t, 1, 1)
	placement := f.fleet.placements[0]
	placement.Allocator.cfg.Fleet = []string{placement.Allocator.cfg.Cluster}
	fleet, err := NewFleet([]Placement{placement})
	if err != nil {
		t.Fatal(err)
	}
	revision := f.stageProviderListedRevision(t, "nebius-denied", []string{"nebius"}, 1, 1)
	f.dear.refuse = ProviderCreatePermissionDenied
	report, err := fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.ProviderFailures.PermissionDenied != 1 || f.revisionBlocks(revision) != 1 {
		t.Fatalf("the first denied create must expose the block: %+v %v", report, err)
	}
	if counts := f.clusterCounts(); counts[placement.Allocator.cfg.Cluster] != 0 {
		t.Fatalf("a definite refusal cannot hold a slot: %v", counts)
	}
	var reason string
	if err := f.s.pool.QueryRow(f.ctx, "SELECT reason FROM app_org_placement_blocks WHERE revision_id=$1", revision).Scan(&reason); err != nil ||
		!strings.Contains(reason, "permission_denied") {
		t.Fatalf("missing operator-visible permission denial: %q %v", reason, err)
	}
	f.dear.refuse = ""
	fleet.now = func() time.Time { return time.Now().Add(time.Hour) }
	report, err = fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 1 || f.revisionBlocks(revision) != 0 {
		t.Fatalf("the next successful create clears the block: %+v %v", report, err)
	}
}

// TestPgFleetWarmStartSlotBoundRefusalIsCounted pins the fleet-path half of the R7
// starvation signal (the controller runs RunFleet): a warm start whose revision's slot
// bound is fully held must be counted, warned once and exported, not silent.
func TestPgFleetWarmStartSlotBoundRefusalIsCounted(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	var logs bufLogger
	for _, pl := range f.fleet.Placements() {
		pl.Allocator.cfg.Logger = logs.logger()
	}
	f.scaling(1, 2)
	// Warm the floor: cheapest first, so the single worker lands on the aws placement.
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 1 {
		t.Fatalf("warm pass: %+v %v", report, err)
	}
	// Demand a second replica and hold both slots, then release the newest without
	// reconciling: the dead worker keeps its revision slot while demand waits — the R7 shape.
	// Both warm workers started cheapest-first, so they live on the aws placement.
	gateway, err := f.s.Join(f.ctx, KindGateway, "starve-gateway", "127.0.0.1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := f.s.AddWaiter(f.ctx, gateway, fleetApp, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if report, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil || report.Allocated != 1 {
		t.Fatalf("second warm pass: %+v %v", report, err)
	}
	var aws *Allocator
	for _, pl := range f.fleet.Placements() {
		if pl.Name == "aws-l4" {
			aws = pl.Allocator
		}
	}
	if aws == nil {
		t.Fatal("no aws placement")
	}
	all, err := aws.Allocations(f.ctx, fleetApp)
	if err != nil || len(all) != 2 {
		t.Fatalf("aws allocations: %v %v", all, err)
	}
	if err := aws.Release(f.ctx, all[1].ID); err != nil {
		t.Fatal(err)
	}
	report, err = f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if report.NoCapacity != 1 {
		t.Fatalf("starved warm start: %+v, want NoCapacity 1", report)
	}
	const slotWait = "slot bound fully held"
	if !logs.has(slotWait) {
		t.Fatalf("starvation was not logged: lines=%q", logs.lines())
	}
	if n := logs.count(slotWait); n != 1 {
		t.Fatalf("warn fired %d times in one episode, want 1: lines=%q", n, logs.lines())
	}

	// Reconcile frees the slot; the warm start succeeds and ends the episode. Releasing
	// the new worker again starves a fresh episode and warns a second time, proving the
	// create cleared the first episode's flag.
	if _, err := aws.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if report, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil || report.Allocated != 1 || report.NoCapacity != 0 {
		t.Fatalf("post-reconcile pass: %+v %v", report, err)
	}
	if n := logs.count(slotWait); n != 1 {
		t.Fatalf("warn should stay at 1 after a successful create, got %d", n)
	}
	all, err = aws.Allocations(f.ctx, fleetApp)
	if err != nil {
		t.Fatal(err)
	}
	second := ""
	for _, x := range all {
		if x.State == "running" {
			second = x.ID
		}
	}
	if second == "" {
		t.Fatalf("no running aws allocation: %v", all)
	}
	if err := aws.Release(f.ctx, second); err != nil {
		t.Fatal(err)
	}
	if report, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil || report.NoCapacity != 1 {
		t.Fatalf("second-episode pass: %+v %v", report, err)
	}
	if n := logs.count(slotWait); n != 2 {
		t.Fatalf("fresh episode should warn again: got %d warns, want 2", n)
	}

	// The controller's scale_decisions metric exports the signal. The metric input is the
	// second starved pass's report (starved), not any later shadowed report.
	m, _ := newControllerMetrics(t)
	m.observeScale(ScaleReport{NoCapacity: 1}, nil, time.Second)
	if exported := testutil.ToFloat64(m.scaleDecisions.WithLabelValues("no_capacity")); exported != 1 {
		t.Fatalf("scale_decisions no_capacity = %v, want 1", exported)
	}
}
