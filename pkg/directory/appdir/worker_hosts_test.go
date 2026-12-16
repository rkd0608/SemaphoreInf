package appdir

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

type hostAssignProvider struct {
	*preparedFake
	assign func(context.Context, CreateRequest) (CreateResult, error)
}

func (p *hostAssignProvider) CreatePreparedRevision(ctx context.Context, r CreateRequest) (CreateResult, error) {
	return p.assign(ctx, r)
}
func (p *hostAssignProvider) LaunchProfile() (string, string) {
	return "hostpool:" + strings.Repeat("d", 64), "fixture-pool"
}

type hostFixture struct {
	*preparedFleet
	host        HostSpec
	agent       Member
	revision    string
	assignments sync.Map
	port        atomic.Int32
}

func newHostFixture(t *testing.T) *hostFixture {
	return newHostFixtureWith(t, true)
}
func newHostFixtureWith(t *testing.T, ready bool) *hostFixture {
	t.Helper()
	return newHostFixtureGPUs(t, ready, 1)
}

// newHostFixtureGPUs is an 8-GPU host whose app asks for gpusPerReplica GPUs per replica.
func newHostFixtureGPUs(t *testing.T, ready bool, gpusPerReplica int) *hostFixture {
	t.Helper()
	p := &hostAssignProvider{preparedFake: &preparedFake{fakeProvider: newFake(), revisions: map[string]string{}}}
	f := &hostFixture{preparedFleet: newPreparedFleetWith(t, p)}
	if err := f.s.Migrate(f.ctx, "../../../infra/migrations/0093_worker_hosts.sql", "../../../infra/migrations/0094_host_enrollment.sql", "../../../infra/migrations/0095_host_runtime_ports.sql", "../../../infra/migrations/0101_host_device_health.sql", "../../../infra/migrations/0102_host_device_clear.sql"); err != nil {
		t.Fatal(err)
	}
	spec := f.spec
	spec.GPU = appspec.GPU{Type: "H100", Count: gpusPerReplica}
	spec.Scaling.MaxReplicas = 16
	staged, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, "host-gpu", f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	f.prepare(staged.RevisionID)
	f.revision = staged.RevisionID
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_org_revision_state SET active_revision_id=$1,desired_revision_id=$1 WHERE org_id=$2 AND app=$3`, f.revision, f.org, fleetApp); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_registry SET spec=$2::jsonb,spec_sha256=$3 WHERE app=$1`, fleetApp, string(f.specJSON(spec)), f.digest(spec)); err != nil {
		t.Fatal(err)
	}
	f.spec = spec
	f.host = HostSpec{ID: "host-eight", Pool: "fixture", Organization: f.org, Provider: "fixture", Profile: "fixture:" + strings.Repeat("c", 64), Placement: "account/zone/network", GPUType: "H100", GPUs: 8, Resources: HostResources{8000, 8 << 30, 80 << 30}, HourlyCostMicros: 1000, LaunchConfigSHA256: strings.Repeat("e", 64), AgentSHA256: strings.Repeat("a", 64), RuntimeProfileSHA256: strings.Repeat("b", 64)}
	h, err := f.s.CreateHostIntent(f.ctx, f.alloc.member, f.host, HostLimits{2, 16, 2000})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.MarkHostCreateIssued(f.ctx, f.alloc.member, f.host.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.ObserveHostCreated(f.ctx, f.alloc.member, f.host.ID, "vm-eight", "operation-one"); err != nil {
		t.Fatal(err)
	}
	if ready {
		f.agent, err = f.s.Join(f.ctx, KindHost, f.host.ID, "private", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		devices := []string{}
		for i := 0; i < 8; i++ {
			devices = append(devices, fmt.Sprintf("GPU-%08x-1234-1234-1234-123456789abc", i))
		}
		if err := f.s.RecordHostInventory(f.ctx, f.alloc.member, f.agent, f.host.ID, h.Epoch, devices); err != nil {
			t.Fatal(err)
		}
	}
	f.port.Store(18000)
	p.assign = func(ctx context.Context, r CreateRequest) (CreateResult, error) {
		port := int(f.port.Add(1))
		a, err := f.s.ReserveHostAssignment(ctx, f.alloc.member, HostAssignmentRequest{Host: f.host.ID, HostEpoch: h.Epoch, Allocation: r.AllocationID, Resources: HostResources{1000, 1 << 30, 10 << 30}, Port: port, AppPort: port + 2000})
		if err != nil {
			return CreateResult{}, err
		}
		f.assignments.Store(r.AllocationID, a)
		return CreateResult{Ref: "assignment/" + r.AllocationID}, nil
	}
	return f
}

func (f *hostFixture) allocate() (Allocation, error) {
	return f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, f.revision, 16)
}
func (f *hostFixture) assignment(t *testing.T, id string) HostAssignment {
	t.Helper()
	a, ok := f.assignments.Load(id)
	if !ok {
		t.Fatal("assignment missing", id)
	}
	return a.(HostAssignment)
}

func TestPgSharedHostRacingAllocationsReserveDistinctGPUsAndExactBudgets(t *testing.T) {
	f := newHostFixture(t)
	var wg sync.WaitGroup
	var good atomic.Int32
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Go(func() {
			a, err := f.allocate()
			if err != nil {
				errs <- err
				return
			}
			if a.State == AllocRunning {
				good.Add(1)
			} else if a.State != AllocUnknown {
				errs <- fmt.Errorf("unexpected allocation state %s", a.State)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if good.Load() != 8 {
		t.Fatalf("running %d, expected exactly eight", good.Load())
	}
	h, assignments, err := f.s.ReadHostAssignments(f.ctx, f.alloc.member, f.host.ID)
	if err != nil || h.State != "ready" || len(assignments) != 8 {
		t.Fatal(h, assignments, err)
	}
	seen := map[string]bool{}
	for _, a := range assignments {
		if len(a.Devices) != 1 || seen[a.Devices[0]] {
			t.Fatal("GPU reused", a)
		}
		seen[a.Devices[0]] = true
	}
	var cpu, memory, disk int64
	if err := f.s.pool.QueryRow(f.ctx, `SELECT sum(cpu_milli),sum(memory_bytes),sum(disk_bytes) FROM app_host_assignments WHERE state<>'released'`).Scan(&cpu, &memory, &disk); err != nil {
		t.Fatal(err)
	}
	if cpu != 8000 || memory != 8<<30 || disk != 80<<30 {
		t.Fatal(cpu, memory, disk)
	}
}

// Plan 38 M1: a replica's GPU set is reserved whole or not at all. Racing 4-GPU replicas on an
// 8-GPU host place exactly two disjoint sets; release returns a set whole.
func TestPgSharedHostReservesWholeGPUSetsAndReleasesThemWhole(t *testing.T) {
	f := newHostFixtureGPUs(t, true, 4)
	var wg sync.WaitGroup
	var good atomic.Int32
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Go(func() {
			a, err := f.allocate()
			if err != nil {
				errs <- err
				return
			}
			if a.State == AllocRunning {
				good.Add(1)
			} else if a.State != AllocUnknown {
				errs <- fmt.Errorf("unexpected allocation state %s", a.State)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if good.Load() != 2 {
		t.Fatalf("running %d four-GPU replicas on eight GPUs, expected exactly two", good.Load())
	}
	_, assignments, err := f.s.ReadHostAssignments(f.ctx, f.alloc.member, f.host.ID)
	if err != nil || len(assignments) != 2 {
		t.Fatal(assignments, err)
	}
	seen := map[string]bool{}
	for _, a := range assignments {
		if len(a.Devices) != 4 {
			t.Fatal("partial GPU set reserved", a.Devices)
		}
		for _, d := range a.Devices {
			if seen[d] {
				t.Fatal("GPU in two sets", d)
			}
			seen[d] = true
		}
	}
	var partial int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_host_devices WHERE allocation_id IS NOT NULL GROUP BY allocation_id HAVING count(*)<>4`).Scan(&partial); err == nil {
		t.Fatal("an allocation holds a partial set", partial)
	}
	a := assignments[0]
	if err := f.s.RecordHostAssignmentStarted(f.ctx, f.agent, a); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RequestHostAssignmentRelease(f.ctx, f.alloc.member, a); err != nil {
		t.Fatal(err)
	}
	clean := HostCleanupResult{ContainerGone: true, AncillaryGone: true, NoGPUProcesses: true, GPUBaseline: true, ContainerName: a.ContainerName, Devices: a.Devices}
	short := clean
	short.Devices = a.Devices[:3]
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, f.agent, a, short); err == nil {
		t.Fatal("release confirmed for part of the GPU set")
	}
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, f.agent, a, clean); err != nil {
		t.Fatal(err)
	}
	var free int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_host_devices WHERE allocation_id IS NULL`).Scan(&free); err != nil || free != 4 {
		t.Fatal("released set did not return whole", free, err)
	}
}

func TestPgSharedHostReleaseRequiresCurrentHostAndActualCleanupConfirmation(t *testing.T) {
	f := newHostFixture(t)
	allocation, err := f.allocate()
	if err != nil {
		t.Fatal(err)
	}
	a := f.assignment(t, allocation.ID)
	if err := f.s.RecordHostAssignmentStarted(f.ctx, f.agent, a); err != nil {
		t.Fatal(err)
	}
	changed := a
	changed.Resources.CPUMilli++
	if err := f.s.RecordHostAssignmentStarted(f.ctx, f.agent, changed); err == nil {
		t.Fatal("changed resource command accepted")
	}
	if err := f.s.RequestHostAssignmentRelease(f.ctx, f.alloc.member, a); err != nil {
		t.Fatal(err)
	}
	clean := HostCleanupResult{ContainerGone: true, AncillaryGone: true, NoGPUProcesses: true, GPUBaseline: true, ContainerName: a.ContainerName, Devices: a.Devices}
	uncertain := clean
	uncertain.NoGPUProcesses = false
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, f.agent, a, uncertain); err == nil {
		t.Fatal("uncertain GPU release accepted")
	}
	uncertain = clean
	uncertain.AncillaryGone = false
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, f.agent, a, uncertain); err == nil {
		t.Fatal("unconfirmed secret/network/artifact cleanup accepted")
	}
	_, held, err := f.s.ReadHostAssignments(f.ctx, f.alloc.member, f.host.ID)
	if err != nil || len(held) != 1 {
		t.Fatal(held, err)
	}
	stale := a
	stale.Epoch++
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, f.agent, stale, clean); err == nil {
		t.Fatal("wrong assignment epoch accepted")
	}
	wrong := clean
	wrong.ContainerName = "another-container"
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, f.agent, a, wrong); err == nil {
		t.Fatal("wrong container cleanup accepted")
	}
	wrong = clean
	wrong.Devices = []string{"GPU-ffffffff-1234-1234-1234-123456789abc"}
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, f.agent, a, wrong); err == nil {
		t.Fatal("sibling GPU cleanup accepted")
	}
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, f.agent, a, clean); err != nil {
		t.Fatal(err)
	}
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, f.agent, a, clean); err != nil {
		t.Fatal("release retry", err)
	}
	_, held, err = f.s.ReadHostAssignments(f.ctx, f.alloc.member, f.host.ID)
	if err != nil || len(held) != 0 {
		t.Fatal(held, err)
	}
	var free int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_host_devices WHERE allocation_id IS NULL`).Scan(&free); err != nil || free != 8 {
		t.Fatal(free, err)
	}
}

func TestPgSharedHostDrainAndRestartKeepReservationsAndFenceOldOwners(t *testing.T) {
	f := newHostFixture(t)
	allocation, err := f.allocate()
	if err != nil {
		t.Fatal(err)
	}
	a := f.assignment(t, allocation.ID)
	if err := f.s.DrainHost(f.ctx, f.alloc.member, f.host.ID); err != nil {
		t.Fatal(err)
	}
	next, err := f.allocate()
	if err != nil || next.State != AllocUnknown {
		t.Fatal("draining host accepted work", next, err)
	}
	newController, err := f.s.Join(f.ctx, KindController, f.alloc.member.ID, "c1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecoverHostOwner(f.ctx, newController, f.host.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RequestHostAssignmentRelease(f.ctx, f.alloc.member, a); !errors.Is(err, ErrFenced) {
		t.Fatal("old controller", err)
	}
	if err := f.s.RecordHostAssignmentStarted(f.ctx, f.agent, a); !errors.Is(err, ErrFenced) {
		t.Fatal("old dispatch", err)
	}
	h, held, err := f.s.ReadHostAssignments(f.ctx, newController, f.host.ID)
	if err != nil || h.State != "quarantined" || len(held) != 1 || held[0].State != "quarantined" {
		t.Fatal(h, held, err)
	}
	var free int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_host_devices WHERE allocation_id IS NULL`).Scan(&free); err != nil || free != 7 {
		t.Fatal("restart freed held GPU", free, err)
	}
}

func TestPgSharedHostIntentCapsAndActorKindCannotBeBypassed(t *testing.T) {
	f := newHostFixture(t)
	spec := f.host
	spec.ID = "host-extra"
	if _, err := f.s.CreateHostIntent(f.ctx, f.alloc.member, spec, HostLimits{3, 24, 3000}); !errors.Is(err, ErrStateConflict) {
		t.Fatal("pool config drift bypass", err)
	}
	if _, err := f.s.CreateHostIntent(f.ctx, f.alloc.member, spec, HostLimits{2, 16, 2000}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.MarkHostCreateIssued(f.ctx, f.alloc.member, spec.ID); err != nil {
		t.Fatal(err)
	}
	spec.ID = "host-third"
	if _, err := f.s.CreateHostIntent(f.ctx, f.alloc.member, spec, HostLimits{2, 16, 2000}); !errors.Is(err, ErrOrgQuota) {
		t.Fatal("unknown host reservation lost", err)
	}
	if err := f.s.MarkHostCreateIssued(f.ctx, f.alloc.member, f.host.ID); !errors.Is(err, ErrStateConflict) {
		t.Fatal("create repeated", err)
	}
	forged := f.agent
	forged.Kind = KindController
	if _, err := f.s.CreateHostIntent(f.ctx, forged, spec, HostLimits{2, 16, 2000}); !errors.Is(err, ErrFenced) {
		t.Fatal("host actor promoted", err)
	}
	other, err := f.s.CreateOrganization(f.ctx, f.key, "other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_worker_hosts SET org_id=$2,spec=jsonb_set(spec,'{Organization}',to_jsonb($2::text)) WHERE host_id=$1`, f.host.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	a, err := f.allocate()
	if err != nil || a.State != AllocUnknown {
		t.Fatal("cross-org placement", a, err)
	}
}

func TestPgSharedHostEachResourceBudgetRefusesBeforeDispatch(t *testing.T) {
	for _, resource := range []string{"cpu", "memory", "disk"} {
		t.Run(resource, func(t *testing.T) {
			f := newHostFixture(t)
			budget := HostResources{1000, 1 << 30, 10 << 30}
			switch resource {
			case "cpu":
				budget.CPUMilli = f.host.Resources.CPUMilli + 1
			case "memory":
				budget.MemoryBytes = f.host.Resources.MemoryBytes + 1
			case "disk":
				budget.DiskBytes = f.host.Resources.DiskBytes + 1
			}
			p := f.alloc.cfg.Provider.(*hostAssignProvider)
			p.assign = func(ctx context.Context, r CreateRequest) (CreateResult, error) {
				_, err := f.s.ReserveHostAssignment(ctx, f.alloc.member, HostAssignmentRequest{Host: f.host.ID, HostEpoch: 1, Allocation: r.AllocationID, Resources: budget, Port: 18900, AppPort: 20900})
				return CreateResult{}, err
			}
			a, err := f.allocate()
			if err != nil || a.State != AllocUnknown {
				t.Fatal(a, err)
			}
			_, held, err := f.s.ReadHostAssignments(f.ctx, f.alloc.member, f.host.ID)
			if err != nil || len(held) != 0 {
				t.Fatal("unplaceable assignment persisted", held, err)
			}
		})
	}
}

func TestPgSharedHostReleaseCannotRetireBusyReplicaOrAffectSibling(t *testing.T) {
	f := newHostFixture(t)
	first, err := f.allocate()
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.allocate()
	if err != nil {
		t.Fatal(err)
	}
	a := f.assignment(t, first.ID)
	b := f.assignment(t, second.ID)
	agent, err := f.s.Join(f.ctx, KindAgent, first.ID, "private", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddReplica(f.ctx, agent, Replica{ID: "busy", App: fleetApp, SpecSHA256: first.SpecSHA256, Endpoint: "https://private:18443", Capacity: 1}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_replicas SET held=1 WHERE replica_id='busy'`); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RequestHostAssignmentRelease(f.ctx, f.alloc.member, a); !errors.Is(err, ErrStateConflict) {
		t.Fatal("busy replica retired", err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_replicas SET held=0 WHERE replica_id='busy'`); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RequestHostAssignmentRelease(f.ctx, f.alloc.member, a); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecordHostAssignmentStarted(f.ctx, f.agent, b); err != nil {
		t.Fatal("sibling could not start", err)
	}
	_, held, err := f.s.ReadHostAssignments(f.ctx, f.alloc.member, f.host.ID)
	if err != nil || len(held) != 2 {
		t.Fatal("release request freed capacity", held, err)
	}
}

func TestPgSharedHostMigrationReplayPreservesLiveHostAndAssignments(t *testing.T) {
	f := newHostFixture(t)
	allocation, err := f.allocate()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Migrate(f.ctx, "../../../infra/migrations/0006_app_allocations.sql", "../../../infra/migrations/0093_worker_hosts.sql"); err != nil {
		t.Fatal("startup migration replay failed", err)
	}
	h, held, err := f.s.ReadHostAssignments(f.ctx, f.alloc.member, f.host.ID)
	if err != nil || h.State != "ready" || len(held) != 1 || held[0].Allocation != allocation.ID {
		t.Fatal(h, held, err)
	}
}
