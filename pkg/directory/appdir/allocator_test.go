package appdir

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeProvider models every create outcome ADR-059 distinguishes.
type fakeProvider struct {
	mu         sync.Mutex
	resources  map[string]*ProviderResource
	seq        int
	creates    int
	mode       string // ok | not_created | ambiguous_created | ambiguous_absent | duplicate
	termFails  int
	endpoint   string
	beforeDone func() // runs after creating, before Create returns (late-result races)
}

func newFake() *fakeProvider {
	return &fakeProvider{resources: map[string]*ProviderResource{}, mode: "ok"}
}

func (f *fakeProvider) add(tag string) string {
	f.seq++
	ref := fmt.Sprintf("sb-%d", f.seq)
	f.resources[ref] = &ProviderResource{AllocationID: tag, Ref: ref, Running: true}
	return ref
}

func (f *fakeProvider) Create(_ context.Context, req CreateRequest) (CreateResult, error) {
	f.mu.Lock()
	f.creates++
	mode := f.mode
	var ref string
	switch mode {
	case "ok", "ambiguous_created":
		ref = f.add(req.AllocationID)
	case "duplicate":
		ref = f.add(req.AllocationID)
		f.add(req.AllocationID)
	}
	hook := f.beforeDone
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	switch mode {
	case "not_created":
		return CreateResult{}, ErrNotCreated
	case "ambiguous_created", "ambiguous_absent":
		return CreateResult{}, errors.New("create reply lost: timeout")
	}
	return CreateResult{Ref: ref, Endpoint: f.endpoint}, nil
}

func (f *fakeProvider) List(context.Context, string) ([]ProviderResource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ProviderResource
	for _, r := range f.resources {
		out = append(out, *r)
	}
	return out, nil
}

func (f *fakeProvider) Terminate(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.termFails > 0 {
		f.termFails--
		return errors.New("provider terminate error")
	}
	if r, ok := f.resources[ref]; ok {
		r.Running = false
	}
	return nil
}

func (f *fakeProvider) running() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.resources {
		if r.Running {
			n++
		}
	}
	return n
}

func newAllocator(t *testing.T, s *Store, p Provider) *Allocator {
	t.Helper()
	a, err := NewAllocator(context.Background(), AllocatorConfig{Store: s, Provider: p, Cluster: "c1", ID: "ctl", TTL: time.Minute, AbsentGrace: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

var testApp = AppRecord{App: "echo", SpecSHA256: "spec-a", Spec: []byte(`{}`)}

func state(t *testing.T, a *Allocator, id string) Allocation {
	t.Helper()
	all, err := a.Allocations(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range all {
		if x.ID == id {
			return x
		}
	}
	t.Fatalf("allocation %s not in ledger", id)
	return Allocation{}
}

func TestPgAllocateReleaseAndConfirm(t *testing.T) {
	s, p := newTestStore(t), newFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	x, err := a.Allocate(ctx, testApp, 2)
	if err != nil || x.State != AllocRunning || x.Ref == "" {
		t.Fatalf("allocate %+v %v", x, err)
	}
	if err := a.Release(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	if st := state(t, a, x.ID); st.State != AllocTerminating {
		t.Fatalf("released row %s, want terminating until the provider confirms", st.State)
	}
	if _, err := a.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if st := state(t, a, x.ID); st.State != AllocTerminated || p.running() != 0 || p.creates != 1 {
		t.Fatalf("after confirm: %s running=%d creates=%d", st.State, p.running(), p.creates)
	}
}

func TestPgDefiniteCreateFailureFreesCapacity(t *testing.T) {
	s, p := newTestStore(t), newFake()
	a := newAllocator(t, s, p)
	p.mode = "not_created"
	x, err := a.Allocate(context.Background(), testApp, 1)
	if err != nil || x.State != AllocFailed {
		t.Fatalf("%+v %v", x, err)
	}
	p.mode = "ok"
	if y, err := a.Allocate(context.Background(), testApp, 1); err != nil || y.State != AllocRunning {
		t.Fatalf("capacity not freed by a definite failure: %+v %v", y, err)
	}
}

func TestPgAmbiguousCreateIsNeverRetriedAndResolvedOnlyByObservation(t *testing.T) {
	s, p := newTestStore(t), newFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	p.mode = "ambiguous_created"
	x, err := a.Allocate(ctx, testApp, 1)
	if err != nil || x.State != AllocUnknown {
		t.Fatalf("%+v %v", x, err)
	}
	if _, err := a.Allocate(ctx, testApp, 1); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("an unknown allocation did not count against max_replicas: %v", err)
	}
	if p.creates != 1 {
		t.Fatalf("create was repeated (%d calls)", p.creates)
	}
	if r, err := a.Reconcile(ctx); err != nil || r.Adopted != 1 {
		t.Fatalf("reconcile %+v %v", r, err)
	}
	if st := state(t, a, x.ID); st.State != AllocRunning || st.Ref == "" {
		t.Fatalf("ambiguous create not adopted: %+v", st)
	}

	// Ambiguous with nothing created: stays unknown inside the grace window, then absent.
	p.mode = "ambiguous_absent"
	other := AppRecord{App: "other", SpecSHA256: "spec-b", Spec: []byte(`{}`)}
	y, _ := a.Allocate(ctx, other, 1)
	if _, err := a.Reconcile(ctx); err != nil || state(t, a, y.ID).State != AllocUnknown {
		t.Fatal("concluded absence before the grace period")
	}
	time.Sleep(400 * time.Millisecond)
	if r, err := a.Reconcile(ctx); err != nil || r.Absent != 1 || state(t, a, y.ID).State != AllocAbsent {
		t.Fatalf("absence not concluded after grace: %+v %v", r, err)
	}
	if p.creates != 2 {
		t.Fatalf("creates %d, want exactly one per allocation", p.creates)
	}
}

func TestPgControllerRestartFencesTheOldOneAndResumesFromTheLedger(t *testing.T) {
	s, p := newTestStore(t), newFake()
	ctx := context.Background()
	old := newAllocator(t, s, p)
	running, _ := old.Allocate(ctx, testApp, 3)
	p.mode = "ambiguous_created"
	unknown, _ := old.Allocate(ctx, testApp, 3)
	fresh := newAllocator(t, s, p) // same controller ID: new epoch
	if err := old.Release(ctx, running.ID); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale controller wrote after restart: %v", err)
	}
	if r, err := fresh.Reconcile(ctx); err != nil || r.Adopted != 1 {
		t.Fatalf("restart reconcile %+v %v", r, err)
	}
	for _, id := range []string{running.ID, unknown.ID} {
		if st := state(t, fresh, id); st.State != AllocRunning {
			t.Fatalf("%s is %s after restart", id, st.State)
		}
	}
	if err := fresh.Release(ctx, running.ID); err != nil {
		t.Fatal(err)
	}
}

func TestPgDuplicateAndLateResultsLeaveNoUnownedResource(t *testing.T) {
	s, p := newTestStore(t), newFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	p.mode = "duplicate"
	x, err := a.Allocate(ctx, testApp, 2)
	if err != nil || x.State != AllocRunning {
		t.Fatalf("%+v %v", x, err)
	}
	if p.running() != 2 {
		t.Fatal("fake did not duplicate")
	}
	if r, err := a.Reconcile(ctx); err != nil || r.Orphans != 1 {
		t.Fatalf("duplicate not adopted as orphan: %+v %v", r, err)
	}
	if _, err := a.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if p.running() != 1 {
		t.Fatalf("%d provider resources running, want only the owned one", p.running())
	}

	// Late result: reconciliation adopts the allocation while Create is still in flight.
	p.mode = "ok"
	p.beforeDone = func() {
		p.beforeDone = nil
		if _, err := a.Reconcile(ctx); err != nil {
			t.Error(err)
		}
	}
	y, err := a.Allocate(ctx, testApp, 3)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := a.Allocations(ctx, "")
	orphans := 0
	for _, z := range all {
		if z.Orphan {
			orphans++
		}
	}
	if st := state(t, a, y.ID); st.State != AllocRunning || st.Ref != y.Ref || orphans != 1 {
		t.Fatalf("late same-ref result mishandled: %+v orphans=%d", st, orphans)
	}
}

func TestPgFailedTerminationStaysVisibleAndIsRetried(t *testing.T) {
	s, p := newTestStore(t), newFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	x, _ := a.Allocate(ctx, testApp, 1)
	p.termFails = 2
	if err := a.Release(ctx, x.ID); err == nil {
		t.Fatal("failed termination reported success")
	}
	if st := state(t, a, x.ID); st.State != AllocTerminating {
		t.Fatalf("failed termination not kept visible: %s", st.State)
	}
	if r, _ := a.Reconcile(ctx); r.TerminateRetries != 1 {
		t.Fatalf("termination not retried: %+v", r)
	}
	if _, err := a.Allocate(ctx, testApp, 1); !errors.Is(err, ErrNoCapacity) {
		t.Fatal("a still-terminating allocation did not count against capacity")
	}
	_, _ = a.Reconcile(ctx) // retry succeeds
	if _, err := a.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if st := state(t, a, x.ID); st.State != AllocTerminated || p.running() != 0 {
		t.Fatalf("termination never confirmed: %s running=%d", st.State, p.running())
	}
}

func TestPgTaggedResourceWithoutLedgerRowIsAdoptedAndTerminated(t *testing.T) {
	s, p := newTestStore(t), newFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	p.mu.Lock()
	p.add("c1-from-an-unrecorded-past")
	p.mu.Unlock()
	if r, err := a.Reconcile(ctx); err != nil || r.Orphans != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	_, _ = a.Reconcile(ctx)
	if p.running() != 0 {
		t.Fatal("orphan left running")
	}
	all, _ := a.Allocations(ctx, "")
	if len(all) != 1 || !all[0].Orphan || all[0].State != AllocTerminated {
		t.Fatalf("orphan not visible in the ledger: %+v", all)
	}
}

// A provider tunnel address recorded at create is what the allocated agent's replica advertises.
func TestPgProviderAssignedEndpointIsWhatGatewaysUse(t *testing.T) {
	s, p := newTestStore(t), newFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	p.endpoint = "https://abc123.tunnel.example"
	spec := []byte(`{"name":"echo","image":"python@sha256:` + strings.Repeat("a", 64) + `","command":["python"],"port":8765,"path":"/echo","protocol":"websocket","health":{"path":"/health","startup_timeout_s":30},"gpu":{"type":"","count":0},"sessions_per_replica":1,"session":{"idle_timeout_s":30,"max_duration_s":60},"recycle":"restart_after_session","scaling":{"min_warm":1,"max_replicas":1}}`)
	if _, err := s.CreateTenant(ctx, "t"); err != nil {
		t.Fatal(err)
	}
	rec, err := s.Deploy(ctx, "t", "echo", spec, "spec-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	x, err := a.Allocate(ctx, rec, 1)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := s.Join(ctx, KindAgent, x.ID, "inside-the-sandbox", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, r, ok, err := s.ClaimSlot(ctx, agent, SlotClaim{Slot: Slot{SpecSHA256: "spec-a"}, ReplicaID: "r1", Host: "inside-the-sandbox"})
	if err != nil || !ok || r.Endpoint != "https://abc123.tunnel.example/echo" {
		t.Fatalf("claim %+v ok=%v err=%v", r, ok, err)
	}
}
