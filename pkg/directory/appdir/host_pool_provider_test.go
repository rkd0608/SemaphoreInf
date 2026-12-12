package appdir

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestPgHostPoolPlacesWarmAllocationsAndRetiresOnlyWorkloads(t *testing.T) {
	f, host, _, _ := enrollHostFixture(t)
	pool, err := NewHostPoolProvider(f.s, HostPoolConfig{Pool: f.host.Pool, Provider: f.host.Provider, PhysicalProfile: f.host.Profile, Placement: f.host.Placement, GPUType: f.host.GPUType, DefaultResources: HostResources{1000, 1 << 30, 10 << 30}, PortStart: 24000, PortEnd: 24031})
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.BindController(f.ctx, f.alloc.member); err != nil {
		t.Fatal(err)
	}
	f.alloc.cfg.Provider = pool
	usage, err := pool.CapacityUsage(f.ctx, f.org)
	if err != nil || usage.GPUs != 8 || usage.AssignedGPUs != 0 || usage.ReadyFreeGPUs != 8 || usage.HourlyCostMicros != 1000 || usage.IdleHourlyCostMicros != 1000 {
		t.Fatal("idle physical exposure", usage, err)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	var allocations []Allocation
	var failed []error
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, err := f.allocate()
			mu.Lock()
			defer mu.Unlock()
			if err != nil || a.State != AllocRunning {
				failed = append(failed, err)
			} else {
				allocations = append(allocations, a)
			}
		}()
	}
	wg.Wait()
	if len(failed) > 0 || len(allocations) != 8 {
		t.Fatal("warm pool race", len(allocations), failed)
	}
	commands, err := f.s.HostCommands(f.ctx, host.Token)
	if err != nil || len(commands) != 8 {
		t.Fatal(commands, err)
	}
	ports := map[int]bool{}
	devices := map[string]bool{}
	for _, a := range commands {
		if a.ValidateReservation() != nil || ports[a.Port] || ports[a.AppPort] || len(a.Devices) != 1 || devices[a.Devices[0]] {
			t.Fatal("overlapping or invalid reservation", a)
		}
		ports[a.Port] = true
		ports[a.AppPort] = true
		devices[a.Devices[0]] = true
	}
	extra, err := f.allocate()
	if err != nil || extra.State != AllocFailed {
		t.Fatal("exhausted pool did not refuse definitively", extra, err)
	}
	usage, err = pool.CapacityUsage(f.ctx, f.org)
	if err != nil || usage.GPUs != 8 || usage.AssignedGPUs != 8 || usage.ReadyFreeGPUs != 0 || usage.HourlyCostMicros != 1000 || usage.IdleHourlyCostMicros != 0 {
		t.Fatal("logical work double-counted physical exposure", usage, err)
	}
	first := allocations[0]
	if err := pool.Terminate(f.ctx, first.Ref); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ReadHostChallenge(f.ctx, host.Member.ID, "wrong"); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	// Workload termination cannot destroy or retire its physical parent, and no
	// reservation is returned until authenticated cleanup reaches the API.
	h, held, err := f.s.ReadHostAssignments(f.ctx, f.alloc.member, f.host.ID)
	if err != nil || h.State != "ready" || len(held) != 8 {
		t.Fatal(h, held, err)
	}
	resources, err := pool.List(f.ctx, f.alloc.cfg.Cluster)
	if err != nil || len(resources) != 8 {
		t.Fatal(resources, err)
	}
}

func TestPgHostFailureQuarantinesWholeHostWithoutFreeingDevices(t *testing.T) {
	f, host, _, _ := enrollHostFixture(t)
	a, err := f.allocate()
	if err != nil {
		t.Fatal(err)
	}
	assignment := f.assignment(t, a.ID)
	token, err := f.s.DelegateHostAssignment(f.ctx, host.Token, a.ID, assignment.Epoch, newOrgID("aw_"))
	if err != nil {
		t.Fatal(err)
	}
	worker, err := f.s.JoinPreparedWorker(f.ctx, a.ID, token.Token, host.PrivateHost, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_members SET expires_at=clock_timestamp()-interval '1 second' WHERE member_id=$1`, host.Member.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.QuarantineFailedHosts(f.ctx, f.alloc.member, f.host.Pool); err != nil {
		t.Fatal(err)
	}
	if err := f.s.QuarantineFailedHosts(f.ctx, f.alloc.member, f.host.Pool); err != nil {
		t.Fatal("repeat failure sweep", err)
	}
	h, held, err := f.s.ReadHostAssignments(f.ctx, f.alloc.member, f.host.ID)
	if err != nil || h.State != "quarantined" || h.Epoch != assignment.HostEpoch+1 || len(held) != 1 || held[0].State != "quarantined" {
		t.Fatal(h, held, err)
	}
	if err := f.s.PreparedWorkerEpochLive(f.ctx, a.ID, worker.Member.Epoch); !errors.Is(err, ErrFenced) {
		t.Fatal("lost parent kept worker authority", err)
	}
	var reserved int
	if err := f.s.pool.QueryRow(context.Background(), `SELECT count(*) FROM app_host_devices WHERE allocation_id=$1`, a.ID).Scan(&reserved); err != nil || reserved != 1 {
		t.Fatal("uncertain GPU freed", reserved, err)
	}
}

func TestPgHostPoolRestartRefusesUnreviewedProfileDrift(t *testing.T) {
	f, host, _, _ := enrollHostFixture(t)
	cfg := HostPoolConfig{Pool: f.host.Pool, Provider: f.host.Provider, PhysicalProfile: f.host.Profile, Placement: f.host.Placement, GPUType: f.host.GPUType, DefaultResources: HostResources{1000, 1 << 30, 10 << 30}, PortStart: 26000, PortEnd: 26031}
	pool, err := NewHostPoolProvider(f.s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.BindController(f.ctx, f.alloc.member); err != nil {
		t.Fatal(err)
	}
	f.alloc.cfg.Provider = pool
	a, err := f.allocate()
	if err != nil || a.State != AllocRunning {
		t.Fatal(a, err)
	}
	next, err := f.s.Join(f.ctx, KindController, f.alloc.member.ID, "controller", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	changed := cfg
	changed.DefaultResources.MemoryBytes *= 2
	drift, err := NewHostPoolProvider(f.s, changed)
	if err != nil {
		t.Fatal(err)
	}
	if err := drift.BindController(f.ctx, next); !errors.Is(err, ErrStateConflict) {
		t.Fatal("existing workloads adopted under a changed class", err)
	}
	if err := f.s.RenewHost(f.ctx, host.Token, time.Minute); err != nil {
		t.Fatal("refused configuration drift stopped healthy host", err)
	}
	if err := pool.BindController(f.ctx, next); err != nil {
		t.Fatal("unchanged class could not adopt", err)
	}
}
