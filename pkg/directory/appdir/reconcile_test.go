package appdir

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"
)

// phasedFake models a cloud provider with paged, eventually consistent listings, explicit
// phases, launch profiles and direct inspection (CORE-05a).
type phasedFake struct {
	mu        sync.Mutex
	resources map[string]*ProviderResource
	order     []string
	seq       int
	creates   int
	// profile is the launch profile the allocator records; createProfile is what a create
	// actually launches (they differ only to model a wrong-profile resource).
	profile, createProfile string
	// mode is ok, ambiguous_created, ambiguous_absent or ambiguous_duplicate.
	mode       string
	pageSize   int
	failPage   int
	repeatPage bool
	hidden     map[string]bool
	inspectErr error
	terminates []string
}

const fakePlacement = "acct-1/region-1/subnet-a"

func newPhasedFake() *phasedFake {
	return &phasedFake{resources: map[string]*ProviderResource{}, profile: "profile-a", createProfile: "profile-a", mode: "ok", pageSize: 2, hidden: map[string]bool{}}
}

func (f *phasedFake) addLocked(tag, phase, profile string) string {
	f.seq++
	ref := fmt.Sprintf("vm-%03d", f.seq)
	f.resources[ref] = &ProviderResource{AllocationID: tag, Ref: ref, Phase: phase, Running: phase == PhaseRunning || phase == PhasePending, Profile: profile}
	f.order = append(f.order, ref)
	return ref
}

func (f *phasedFake) Create(_ context.Context, req CreateRequest) (CreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates++
	switch f.mode {
	case "ambiguous_absent":
		return CreateResult{}, errors.New("create reply lost")
	case "ambiguous_created":
		f.addLocked(req.AllocationID, PhasePending, f.createProfile)
		return CreateResult{}, errors.New("create reply lost")
	case "ambiguous_duplicate":
		f.addLocked(req.AllocationID, PhaseRunning, f.createProfile)
		f.addLocked(req.AllocationID, PhaseRunning, f.createProfile)
		return CreateResult{}, errors.New("create reply lost")
	}
	return CreateResult{Ref: f.addLocked(req.AllocationID, PhasePending, f.createProfile)}, nil
}

func (f *phasedFake) ListPage(_ context.Context, _, token string) ([]ProviderResource, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var visible []ProviderResource
	for _, ref := range f.order {
		if !f.hidden[ref] {
			visible = append(visible, *f.resources[ref])
		}
	}
	start := 0
	if token != "" {
		var err error
		if start, err = strconv.Atoi(token); err != nil {
			return nil, "", err
		}
	}
	if f.failPage == start/f.pageSize+1 {
		return nil, "", errors.New("throttled")
	}
	end := min(start+f.pageSize, len(visible))
	next := ""
	if end < len(visible) {
		next = strconv.Itoa(end)
		if f.repeatPage {
			next = "0" // the first page again: a token the pass has already followed
		}
	}
	return visible[start:end], next, nil
}

func (f *phasedFake) List(context.Context, string) ([]ProviderResource, error) {
	return nil, errors.New("the allocator must page through a paged provider")
}

func (f *phasedFake) InspectRef(_ context.Context, ref string) (ProviderResource, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inspectErr != nil {
		return ProviderResource{}, false, f.inspectErr
	}
	r, ok := f.resources[ref]
	if !ok {
		return ProviderResource{}, false, nil
	}
	return *r, true, nil
}

func (f *phasedFake) InspectAllocation(_ context.Context, _, allocation string) ([]ProviderResource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inspectErr != nil {
		return nil, f.inspectErr
	}
	var out []ProviderResource
	for _, ref := range f.order {
		if r := f.resources[ref]; r.AllocationID == allocation {
			out = append(out, *r)
		}
	}
	return out, nil
}

// Terminate starts shutting a resource down; settle makes it terminal, as a later poll would.
func (f *phasedFake) Terminate(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.terminates = append(f.terminates, ref)
	if r, ok := f.resources[ref]; ok && r.Phase != PhaseTerminal {
		r.Phase, r.Running = PhaseStopping, false
	}
	return nil
}

func (f *phasedFake) LaunchProfile() (string, string) { return f.profile, fakePlacement }

func (f *phasedFake) setPhase(ref, phase string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resources[ref].Phase = phase
	f.resources[ref].Running = phase == PhaseRunning || phase == PhasePending
}

// settleAll makes every shutting-down resource terminal.
func (f *phasedFake) settleAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.resources {
		if r.Phase == PhaseStopping {
			r.Phase = PhaseTerminal
		}
	}
}

func (f *phasedFake) live() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.resources {
		if r.Phase != PhaseTerminal {
			n++
		}
	}
	return n
}

func reconcileOnce(t *testing.T, a *Allocator) ReconcileReport {
	t.Helper()
	r, err := a.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("reconcile: %+v %v", r, err)
	}
	return r
}

func TestPgIntentRecordsAnImmutableRequestIdentity(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	x, err := a.Allocate(ctx, testApp, 3)
	if err != nil {
		t.Fatal(err)
	}
	y, err := a.Allocate(ctx, testApp, 3)
	if err != nil {
		t.Fatal(err)
	}
	stX, stY := state(t, a, x.ID), state(t, a, y.ID)
	if len(stX.RequestSHA256) != 64 || stX.ProviderToken != x.ID || stX.ProfileID != "profile-a" || stX.Placement != fakePlacement {
		t.Fatalf("intent identity not recorded: %+v", stX)
	}
	if stX.RequestSHA256 == stY.RequestSHA256 {
		t.Fatal("two allocations share a request hash")
	}
	for _, column := range []string{"request_sha256", "provider_token", "profile_id", "placement"} {
		if _, err := s.pool.Exec(ctx, `UPDATE app_allocations SET `+column+`='changed' WHERE allocation_id=$1`, x.ID); err == nil {
			t.Fatalf("intent %s was rewritten", column)
		}
	}
	// A provider without a launch profile still records the request hash and token.
	legacy := newAllocator(t, s, newFake())
	z, err := legacy.Allocate(ctx, AppRecord{App: "other", SpecSHA256: "spec-b", Spec: []byte(`{}`)}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if st := state(t, legacy, z.ID); len(st.RequestSHA256) != 64 || st.ProviderToken != z.ID || st.ProfileID != "" {
		t.Fatalf("legacy intent identity: %+v", st)
	}
}

func TestPgIncompleteListingConcludesNothing(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	// Three running workers fill pages one and two; an ambiguous create leaves nothing.
	var running []Allocation
	for range 3 {
		x, err := a.Allocate(ctx, testApp, 5)
		if err != nil {
			t.Fatal(err)
		}
		running = append(running, x)
	}
	p.mode = "ambiguous_absent"
	lost, err := a.Allocate(ctx, testApp, 5)
	if err != nil || lost.State != AllocUnknown {
		t.Fatalf("%+v %v", lost, err)
	}
	time.Sleep(400 * time.Millisecond)
	p.failPage = 2
	if r, err := a.Reconcile(ctx); err == nil || r != (ReconcileReport{}) {
		t.Fatalf("a failed page still produced conclusions: %+v %v", r, err)
	}
	p.failPage, p.repeatPage = 0, true
	if _, err := a.Reconcile(ctx); err == nil {
		t.Fatal("a listing that repeats its page token was accepted")
	}
	p.repeatPage = false
	for _, x := range running {
		if st := state(t, a, x.ID); st.State != AllocRunning {
			t.Fatalf("worker on a later page was concluded %s", st.State)
		}
	}
	if st := state(t, a, lost.ID); st.State != AllocUnknown {
		t.Fatalf("absence concluded from an incomplete listing: %s", st.State)
	}
	// A complete listing plus an authoritative inspection concludes the lost create absent.
	r := reconcileOnce(t, a)
	if r.Absent != 1 || state(t, a, lost.ID).State != AllocAbsent || state(t, a, lost.ID).ObservedPhase != ObservedAbsent {
		t.Fatalf("absence not concluded: %+v %+v", r, state(t, a, lost.ID))
	}
	for _, x := range running {
		if st := state(t, a, x.ID); st.State != AllocRunning || st.ObservedPhase != PhasePending {
			t.Fatalf("paged worker observation: %+v", st)
		}
	}
	if p.creates != 4 {
		t.Fatalf("creates %d, want one per allocation", p.creates)
	}
}

func TestPgListingLagNeedsDirectInspection(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	x, err := a.Allocate(ctx, testApp, 3)
	if err != nil {
		t.Fatal(err)
	}
	// A fresh resource missing from the listing is not concluded gone.
	p.hidden[x.Ref] = true
	if r := reconcileOnce(t, a); r.Uncertain != 1 || r.Exited != 0 || state(t, a, x.ID).State != AllocRunning {
		t.Fatalf("listing lag on a fresh resource: %+v", r)
	}
	time.Sleep(400 * time.Millisecond)
	// Inspection finds it running, then cannot answer: neither ends the allocation.
	if r := reconcileOnce(t, a); r.Exited != 0 || state(t, a, x.ID).ObservedPhase != PhasePending {
		t.Fatalf("inspected resource was not kept: %+v %+v", r, state(t, a, x.ID))
	}
	p.inspectErr = errors.New("inspection throttled")
	if r, err := a.Reconcile(ctx); err == nil || r.Uncertain != 1 || state(t, a, x.ID).State != AllocRunning {
		t.Fatalf("an inspection failure concluded something: %+v %v", r, err)
	}
	p.inspectErr = nil

	// A release whose resource lags out of the listing is confirmed only by inspection, and
	// only once the resource is terminal.
	if err := a.Release(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	if r := reconcileOnce(t, a); r.Confirmed != 0 || state(t, a, x.ID).State != AllocTerminating || state(t, a, x.ID).ObservedPhase != PhaseStopping {
		t.Fatalf("a shutting-down resource confirmed the release: %+v %+v", r, state(t, a, x.ID))
	}
	if _, err := a.Allocate(ctx, AppRecord{App: "echo", SpecSHA256: "spec-a", Spec: []byte(`{}`)}, 1); !errors.Is(err, ErrNoCapacity) {
		t.Fatal("quota was released before termination was confirmed")
	}
	p.settleAll()
	if r := reconcileOnce(t, a); r.Confirmed != 1 {
		t.Fatalf("terminal resource did not confirm: %+v", r)
	}
	if st := state(t, a, x.ID); st.State != AllocTerminated || st.Detail != "termination confirmed by direct inspection" {
		t.Fatalf("confirmation: %+v", st)
	}

	// Authoritative absence of a once-running resource is an unexpected exit.
	y, err := a.Allocate(ctx, testApp, 3)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	p.mu.Lock()
	delete(p.resources, y.Ref)
	p.mu.Unlock()
	p.hidden[y.Ref] = true
	if r := reconcileOnce(t, a); r.Exited != 1 || state(t, a, y.ID).State != AllocTerminated {
		t.Fatalf("authoritative absence: %+v", r)
	}
}

func TestPgStoppedResourceIsTerminatedNotForgotten(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	x, err := a.Allocate(ctx, testApp, 1)
	if err != nil {
		t.Fatal(err)
	}
	p.setPhase(x.Ref, PhaseStopped)
	r := reconcileOnce(t, a)
	if r.Stopped != 1 || r.Exited != 0 || len(p.terminates) != 1 || p.terminates[0] != x.Ref {
		t.Fatalf("stopped resource was not terminated: %+v %v", r, p.terminates)
	}
	if st := state(t, a, x.ID); st.State != AllocTerminating {
		t.Fatalf("stopped resource left as %s", st.State)
	}
	if _, err := a.Allocate(ctx, testApp, 1); !errors.Is(err, ErrNoCapacity) {
		t.Fatal("a stopping resource stopped counting against capacity")
	}
	reconcileOnce(t, a)
	p.settleAll()
	if r := reconcileOnce(t, a); r.Confirmed != 1 || state(t, a, x.ID).State != AllocTerminated || p.live() != 0 {
		t.Fatalf("stopped resource release not confirmed: %+v", r)
	}
}

func TestPgAdoptsOnlyAUniqueResourceWithTheRecordedProfile(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	// Two live resources carry one allocation's tag: neither is adopted, both are quarantined.
	p.mode = "ambiguous_duplicate"
	dup, err := a.Allocate(ctx, testApp, 3)
	if err != nil || dup.State != AllocUnknown {
		t.Fatalf("%+v %v", dup, err)
	}
	r := reconcileOnce(t, a)
	if r.Adopted != 0 || r.Uncertain != 1 || r.Orphans != 2 || state(t, a, dup.ID).State != AllocUnknown {
		t.Fatalf("duplicates: %+v %+v", r, state(t, a, dup.ID))
	}
	// A resource tagged for an allocation but launched from another profile is not adopted.
	p.mode, p.createProfile = "ambiguous_created", "profile-b"
	wrong, err := a.Allocate(ctx, testApp, 3)
	if err != nil {
		t.Fatal(err)
	}
	if r := reconcileOnce(t, a); r.Adopted != 0 || r.Orphans != 1 || state(t, a, wrong.ID).State != AllocUnknown {
		t.Fatalf("wrong profile: %+v", r)
	}
	reasons := map[string]int{}
	all, err := a.Allocations(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range all {
		if x.Orphan {
			reasons[x.QuarantineReason]++
		}
	}
	if reasons[QuarantineDuplicate] != 2 || reasons[QuarantineWrongProfile] != 1 || len(reasons) != 2 {
		t.Fatalf("quarantine reasons: %v", reasons)
	}
	// Once every quarantined resource is terminal, both rows settle and capacity frees.
	p.settleAll()
	reconcileOnce(t, a)
	reconcileOnce(t, a)
	if st := state(t, a, dup.ID); st.State != AllocTerminated {
		t.Fatalf("duplicate allocation settled as %s", st.State)
	}
	if st := state(t, a, wrong.ID); st.State != AllocTerminated || p.live() != 0 {
		t.Fatalf("wrong-profile allocation settled as %s, live=%d", st.State, p.live())
	}
	// A unique resource with the recorded profile is adopted.
	p.createProfile = "profile-a"
	good, err := a.Allocate(ctx, testApp, 3)
	if err != nil {
		t.Fatal(err)
	}
	if r := reconcileOnce(t, a); r.Adopted != 1 || state(t, a, good.ID).State != AllocRunning {
		t.Fatalf("unique match not adopted: %+v", r)
	}
	// An untracked resource and one outliving its settled allocation are quarantined.
	p.mu.Lock()
	p.addLocked("c1-unrecorded", PhaseRunning, "profile-a")
	p.addLocked(dup.ID, PhaseRunning, "profile-a")
	p.mu.Unlock()
	if r := reconcileOnce(t, a); r.Orphans != 2 {
		t.Fatalf("unowned resources: %+v", r)
	}
	all, _ = a.Allocations(ctx, "")
	reasons = map[string]int{}
	for _, x := range all {
		if x.Orphan {
			reasons[x.QuarantineReason]++
		}
	}
	if reasons[QuarantineUntracked] != 1 || reasons[QuarantinePostTerminal] != 1 {
		t.Fatalf("unowned reasons: %v", reasons)
	}
}
