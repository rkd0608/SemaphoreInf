package appdir

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

type hostMachineFake struct {
	mu                              sync.Mutex
	gate, createError, observeError error
	creates                         int
	resources                       map[string]HostMachineResource
	empty                           bool
}

func (p *hostMachineFake) ValidateLaunch(context.Context, HostSpec) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.gate
}
func (p *hostMachineFake) CreateHost(_ context.Context, h WorkerHost) (HostMachineReceipt, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.creates++
	if !p.empty {
		p.resources[h.Spec.ID] = HostMachineResource{Host: h.Spec.ID, Ref: "vm-" + h.Spec.ID, Profile: h.Spec.Profile, Placement: h.Spec.Placement}
	}
	return HostMachineReceipt{Operation: "operation-one"}, p.createError
}
func (p *hostMachineFake) ObserveHost(_ context.Context, h WorkerHost) ([]HostMachineResource, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.observeError != nil {
		return nil, p.observeError
	}
	if r, ok := p.resources[h.Spec.ID]; ok {
		return []HostMachineResource{r}, nil
	}
	return []HostMachineResource{}, nil
}

func coldHostFixture(t *testing.T) (*hostFixture, *HostAcquirer, *hostMachineFake, *HostPoolProvider, HostCapacityNeed) {
	t.Helper()
	f := newHostFixtureWith(t, false)
	cfg := HostPoolConfig{Pool: "cold-pool", Provider: f.host.Provider, PhysicalProfile: f.host.Profile, Placement: f.host.Placement, GPUType: f.host.GPUType, DefaultResources: HostResources{1000, 1 << 30, 10 << 30}, PortStart: 28000, PortEnd: 28031}
	machine := &hostMachineFake{resources: map[string]HostMachineResource{}}
	build := func(id, org string) (HostSpec, error) {
		s := f.host
		s.ID = id
		s.Pool = cfg.Pool
		s.Organization = org
		return s, nil
	}
	a, err := NewHostAcquirer(f.s, cfg, HostLimits{2, 16, 2000}, build, machine)
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewHostPoolProvider(f.s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SetHostCapacityRequester(a); err != nil {
		t.Fatal(err)
	}
	if err := p.BindController(f.ctx, f.alloc.member); err != nil {
		t.Fatal(err)
	}
	return f, a, machine, p, HostCapacityNeed{Organization: f.org, GPUs: 1, Resources: cfg.DefaultResources}
}

func TestPgHostColdAcquisitionCoalescesDemandAndRecordsBeforeDispatch(t *testing.T) {
	f, a, machine, _, need := coldHostFixture(t)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := a.EnsureHostCapacity(f.ctx, f.alloc.member, need)
			if err != nil && !errors.Is(err, ErrStateConflict) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	machine.mu.Lock()
	creates := machine.creates
	machine.mu.Unlock()
	if creates != 1 {
		t.Fatal("demand launched duplicate hosts", creates)
	}
	var state, op string
	var issued bool
	if err := f.s.pool.QueryRow(f.ctx, `SELECT state,create_operation,create_issued_at IS NOT NULL FROM app_worker_hosts WHERE pool='cold-pool'`).Scan(&state, &op, &issued); err != nil || state != "booting" || !issued || op != "operation-one" {
		t.Fatal("missing durable create evidence", state, op, issued, err)
	}
	var hosts int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_worker_hosts WHERE pool='cold-pool'`).Scan(&hosts); err != nil || hosts != 1 {
		t.Fatal(hosts, err)
	}
}

func TestPgHostColdAcquisitionUnknownOutcomeNeverDispatchesAgain(t *testing.T) {
	f, a, machine, _, need := coldHostFixture(t)
	machine.createError = errors.New("lost create reply")
	if err := a.EnsureHostCapacity(f.ctx, f.alloc.member, need); err == nil {
		t.Fatal("ambiguous create reported success")
	}
	if err := a.EnsureHostCapacity(f.ctx, f.alloc.member, need); err != nil {
		t.Fatal("owned inventory did not reconcile lost reply", err)
	}
	machine.mu.Lock()
	creates := machine.creates
	machine.mu.Unlock()
	if creates != 1 {
		t.Fatal("ambiguous create retried", creates)
	}
}

func TestPgHostColdAcquisitionQualificationAndPartialInventoryRemainHeld(t *testing.T) {
	f, a, machine, _, need := coldHostFixture(t)
	machine.gate = errors.New("image provenance unknown")
	if err := a.EnsureHostCapacity(f.ctx, f.alloc.member, need); err == nil {
		t.Fatal("unqualified host launch allowed")
	}
	if machine.creates != 0 {
		t.Fatal("provider called before qualification")
	}
	machine.gate = nil
	machine.empty = true
	machine.observeError = errors.New("second inventory page unavailable")
	if err := a.EnsureHostCapacity(f.ctx, f.alloc.member, need); err == nil {
		t.Fatal("partial inventory accepted")
	}
	machine.observeError = nil
	if err := a.ReconcileHosts(f.ctx, f.alloc.member); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT state FROM app_worker_hosts WHERE pool='cold-pool'`).Scan(&state); err != nil || state != "unknown" || machine.creates != 1 {
		t.Fatal("absence freed or recreated uncertain host", state, machine.creates, err)
	}
	usage, err := f.s.HostPoolUsage(f.ctx, f.alloc.member, "cold-pool", f.org)
	if err != nil || usage.Machines != 1 || usage.GPUs != 8 || usage.HourlyCostMicros != 1000 || usage.ReadyFreeGPUs != 0 {
		t.Fatal("unknown physical exposure disappeared", usage, err)
	}
}

func TestPgHostPoolColdDemandDoesNotPretendWorkloadIsRunning(t *testing.T) {
	f, _, machine, p, _ := coldHostFixture(t)
	f.alloc.cfg.Provider = p
	for i := 0; i < 2; i++ {
		allocation, err := f.allocate()
		if err != nil || allocation.State != AllocFailed {
			t.Fatal("cold machine was advertised as a ready workload", allocation, err)
		}
	}
	if machine.creates != 1 {
		t.Fatal("repeated logical demand duplicated machine", machine.creates)
	}
	if err := p.SetHostCapacityRequester(nil); !errors.Is(err, ErrInvalid) {
		t.Fatal("mutable runtime acquisition wiring accepted", err)
	}
}

func TestPgHostCreateOperationSurvivesObservationBeforeReceipt(t *testing.T) {
	f := newHostFixtureWith(t, false)
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_worker_hosts SET create_operation='' WHERE host_id=$1`, f.host.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.recordHostOperation(f.ctx, f.alloc.member, f.host.ID, "late-operation"); err != nil {
		t.Fatal("late create receipt refused after independent VM read", err)
	}
	if err := f.s.ObserveHostCreated(f.ctx, f.alloc.member, f.host.ID, "vm-eight", ""); err != nil {
		t.Fatal(err)
	}
	var operation string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT create_operation FROM app_worker_hosts WHERE host_id=$1`, f.host.ID).Scan(&operation); err != nil || operation != "late-operation" {
		t.Fatal("observation erased durable operation", operation, err)
	}
	if err := f.s.recordHostOperation(f.ctx, f.alloc.member, f.host.ID, "different-operation"); !errors.Is(err, ErrStateConflict) {
		t.Fatal("operation identity changed", err)
	}
}

func TestPgHostPendingDemandRefusesPoolCapDrift(t *testing.T) {
	f, a, machine, _, need := coldHostFixture(t)
	machine.gate = errors.New("qualification held")
	_ = a.EnsureHostCapacity(f.ctx, f.alloc.member, need)
	a.limits.Machines++
	if err := a.EnsureHostCapacity(f.ctx, f.alloc.member, need); !errors.Is(err, ErrStateConflict) {
		t.Fatal("pending demand accepted changed pool caps", err)
	}
	if machine.creates != 0 {
		t.Fatal("changed caps dispatched a provider create")
	}
}

// Plan 38 M1: one replica's host demand is bounded by the spec's per-replica maximum, not by
// the larger number of devices a host may report.
func TestHostCapacityNeedIsBoundedByTheReplicaMaximum(t *testing.T) {
	a := &HostAcquirer{}
	need := HostCapacityNeed{Organization: "org-one", GPUs: appspec.MaxGPUsPerReplica + 1, Resources: HostResources{1000, 1 << 30, 10 << 30}}
	if err := a.EnsureHostCapacity(t.Context(), Member{}, need); !errors.Is(err, ErrInvalid) {
		t.Fatal("a replica asked one host for more GPUs than a spec allows", err)
	}
}
