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
	// createPlacement is where a create lands; it differs from fakePlacement only to model a
	// resource in the wrong account or subnet.
	createPlacement string
	children        []*fakeChild
	// leak maps a child kind to the state it is left in when its resource terminates
	// (available is deletable, detaching is not); other kinds are deleted with the resource.
	leak         map[string]string
	inventoryErr error
	deletes      []string
	// deleteFails refuses that many child deletions, as a busy or throttled provider would.
	deleteFails int
	// createVisibility models a provider whose read surface cannot observe a resource while
	// its create operation is pending: created resources stay invisible to the listing and
	// both inspections until revealCreate is called (Nebius during its ~104s create op).
	hiddenCreate bool
	// unobservable marks resources invisible to the listing AND both inspections, as a
	// provider whose read surface cannot see an in-flight create (migration 0073 tests).
	unobservable map[string]bool
	// create operation state, consulted through CreateConcluded (migration 0073). Defaults
	// mirror a concluded, successful create so existing tests keep today's behavior.
	opConcluded, opCreated, opErr bool
}

type fakeChild struct {
	allocation, owner string
	ChildResource
}

const fakePlacement = "acct-1/region-1/subnet-a"

func newPhasedFake() *phasedFake {
	return &phasedFake{
		resources: map[string]*ProviderResource{}, profile: "profile-a", createProfile: "profile-a", mode: "ok", pageSize: 2,
		hidden: map[string]bool{}, unobservable: map[string]bool{}, createPlacement: fakePlacement, leak: map[string]string{},
		opConcluded: true, opCreated: true,
	}
}

// revealCreate makes resources created while hiddenCreate was set observable, as a provider's
// listing does once its create operation completes.
func (f *phasedFake) revealCreate() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for ref := range f.unobservable {
		delete(f.unobservable, ref)
	}
}

func (f *phasedFake) addLocked(tag, phase, profile string) string {
	f.seq++
	ref := fmt.Sprintf("vm-%03d", f.seq)
	f.resources[ref] = &ProviderResource{
		AllocationID: tag, Ref: ref, Phase: phase, Running: phase == PhaseRunning || phase == PhasePending,
		Profile: profile, Placement: f.createPlacement,
	}
	f.order = append(f.order, ref)
	for _, kind := range []string{"volume", "network-interface"} {
		f.children = append(f.children, &fakeChild{
			allocation: tag, owner: ref,
			ChildResource: ChildResource{Kind: kind, Ref: kind + "-" + ref, State: "in-use"},
		})
	}
	return ref
}

// endLocked makes a resource terminal and settles its children by the leak rules.
func (f *phasedFake) endLocked(ref string) {
	if r, ok := f.resources[ref]; ok {
		r.Phase, r.Running = PhaseTerminal, false
	}
	for _, c := range f.children {
		if c.owner != ref || c.Gone {
			continue
		}
		if state, leaked := f.leak[c.Kind]; leaked {
			c.State, c.Deletable = state, state == "available"
			continue
		}
		c.State, c.Gone, c.Deletable = "deleted", true, false
	}
}

func (f *phasedFake) ExpectedChildren() []string { return []string{"volume", "network-interface"} }

func (f *phasedFake) InspectChildren(_ context.Context, _, allocation string) ([]ChildResource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inventoryErr != nil {
		return nil, f.inventoryErr
	}
	var out []ChildResource
	for _, c := range f.children {
		if c.allocation == allocation {
			out = append(out, c.ChildResource)
		}
	}
	return out, nil
}

func (f *phasedFake) DeleteChild(_ context.Context, child ChildResource) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes = append(f.deletes, child.Ref)
	if f.deleteFails > 0 {
		f.deleteFails--
		return errors.New("volume busy")
	}
	for _, c := range f.children {
		if c.Ref == child.Ref {
			c.State, c.Gone, c.Deletable = "deleted", true, false
		}
	}
	return nil
}

// vanish removes a resource from the provider entirely, as an aged-out terminated instance.
func (f *phasedFake) vanish(ref string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endLocked(ref)
	delete(f.resources, ref)
	f.hidden[ref] = true
}

// end makes one resource terminal outside any release.
func (f *phasedFake) end(ref string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endLocked(ref)
}

func (f *phasedFake) Create(_ context.Context, req CreateRequest) (CreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates++
	switch f.mode {
	case "ambiguous_absent":
		return CreateResult{}, errors.New("create reply lost")
	case "ambiguous_created":
		ref := f.addLocked(req.AllocationID, PhasePending, f.createProfile)
		if f.hiddenCreate {
			f.unobservable[ref] = true
		}
		return CreateResult{}, errors.New("create reply lost")
	case "ambiguous_duplicate":
		f.addLocked(req.AllocationID, PhaseRunning, f.createProfile)
		f.addLocked(req.AllocationID, PhaseRunning, f.createProfile)
		return CreateResult{}, errors.New("create reply lost")
	}
	ref := f.addLocked(req.AllocationID, PhasePending, f.createProfile)
	if f.hiddenCreate {
		f.unobservable[ref] = true
	}
	return CreateResult{Ref: ref, Operation: "op-" + ref}, nil
}

func (f *phasedFake) ListPage(_ context.Context, _, token string) ([]ProviderResource, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var visible []ProviderResource
	for _, ref := range f.order {
		if !f.hidden[ref] && !f.unobservable[ref] {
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
	if f.unobservable[ref] {
		return ProviderResource{}, false, nil // unobservable while its create op is pending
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
		if f.unobservable[ref] {
			continue
		}
		if r := f.resources[ref]; r.AllocationID == allocation {
			out = append(out, *r)
		}
	}
	return out, nil
}

// CreateConcluded reports the recorded create operation's state (migration 0073).
func (f *phasedFake) CreateConcluded(_ context.Context, _ string) (concluded, created bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opConcluded, f.opCreated, nil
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
	for ref, r := range f.resources {
		if r.Phase == PhaseStopping {
			f.endLocked(ref)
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
	if len(stX.RequestSHA256) != 64 || stX.ProviderToken != x.ID || stX.ProfileID != "profile-a" || stX.Placement != fakePlacement ||
		stX.Reservation != `{"instances":1,"gpu_count":0,"gpu_type":"","hourly_cost_micros":0}` || stX.ExpectedChildren != "network-interface,volume" {
		t.Fatalf("intent identity not recorded: %+v", stX)
	}
	if stX.RequestSHA256 == stY.RequestSHA256 {
		t.Fatal("two allocations share a request hash")
	}
	for _, column := range []string{"request_sha256", "provider_token", "profile_id", "placement", "reservation", "expected_children"} {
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
	p.vanish(y.Ref)
	if r := reconcileOnce(t, a); r.Exited != 1 || state(t, a, y.ID).State != AllocTerminating {
		t.Fatalf("authoritative absence: %+v %+v", r, state(t, a, y.ID))
	}
	if r := reconcileOnce(t, a); r.Confirmed != 1 || state(t, a, y.ID).State != AllocTerminated {
		t.Fatalf("exit without leftover children was not confirmed: %+v", r)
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

func TestPgReleaseWaitsUntilNoOwnedChildRemains(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	x, err := a.Allocate(ctx, testApp, 1)
	if err != nil {
		t.Fatal(err)
	}
	// The instance terminates but leaves its volume detached: the release is not confirmed and
	// quota stays held until the allocator has deleted it and observed it gone.
	p.leak["volume"] = "available"
	if err := a.Release(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	p.settleAll()
	r := reconcileOnce(t, a)
	if r.Confirmed != 0 || r.CleanupPending != 1 || len(p.deletes) != 1 || p.deletes[0] != "volume-"+x.Ref {
		t.Fatalf("leftover child: %+v deletes=%v", r, p.deletes)
	}
	if st := state(t, a, x.ID); st.State != AllocTerminating || st.ObservedPhase != ObservedCleanupPending {
		t.Fatalf("cleanup-pending release: %+v", st)
	}
	if _, err := a.Allocate(ctx, testApp, 1); !errors.Is(err, ErrNoCapacity) {
		t.Fatal("quota was released while an owned child remained")
	}
	if r := reconcileOnce(t, a); r.Confirmed != 1 || state(t, a, x.ID).State != AllocTerminated {
		t.Fatalf("release not confirmed after the child was gone: %+v", r)
	}

	// A child that cannot be deleted yet is not deleted, and an inventory failure confirms nothing.
	p.leak["volume"] = "available"
	p.leak["network-interface"] = "detaching"
	y, err := a.Allocate(ctx, testApp, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Release(ctx, y.ID); err != nil {
		t.Fatal(err)
	}
	p.settleAll()
	p.inventoryErr = errors.New("describe throttled")
	if r, err := a.Reconcile(ctx); err == nil || r.Confirmed != 0 || r.Uncertain != 1 {
		t.Fatalf("inventory failure: %+v %v", r, err)
	}
	p.inventoryErr = nil
	deletes := len(p.deletes)
	if r := reconcileOnce(t, a); r.CleanupPending != 1 || len(p.deletes) != deletes+1 || p.deletes[deletes] != "volume-"+y.Ref {
		t.Fatalf("only the detached child may be deleted: %+v %v", r, p.deletes)
	}
	if r := reconcileOnce(t, a); r.CleanupPending != 1 || state(t, a, y.ID).State != AllocTerminating {
		t.Fatalf("a stuck interface released quota: %+v", r)
	}
	p.mu.Lock()
	for _, c := range p.children {
		if c.Ref == "network-interface-"+y.Ref {
			c.State, c.Deletable = "available", true
		}
	}
	p.mu.Unlock()
	reconcileOnce(t, a)
	if r := reconcileOnce(t, a); r.Confirmed != 1 || state(t, a, y.ID).State != AllocTerminated {
		t.Fatalf("release after the interface detached: %+v", r)
	}
}

func TestPgUnexpectedExitStillCleansOwnedChildren(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	x, err := a.Allocate(ctx, testApp, 1)
	if err != nil {
		t.Fatal(err)
	}
	p.leak["volume"] = "available"
	p.end(x.Ref)
	if r := reconcileOnce(t, a); r.Exited != 1 || state(t, a, x.ID).State != AllocTerminating {
		t.Fatalf("unexpected exit: %+v %+v", r, state(t, a, x.ID))
	}
	if _, err := a.Allocate(ctx, testApp, 1); !errors.Is(err, ErrNoCapacity) {
		t.Fatal("an exited allocation released quota before its children were checked")
	}
	if r := reconcileOnce(t, a); r.CleanupPending != 1 || len(p.deletes) != 1 {
		t.Fatalf("leaked volume after exit: %+v %v", r, p.deletes)
	}
	if r := reconcileOnce(t, a); r.Confirmed != 1 || state(t, a, x.ID).State != AllocTerminated {
		t.Fatalf("exit cleanup not confirmed: %+v", r)
	}
}

func TestPgResourceInAnotherPlacementIsNotAdopted(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	p.mode, p.createPlacement = "ambiguous_created", "acct-2/region-1/subnet-a"
	x, err := a.Allocate(ctx, testApp, 2)
	if err != nil {
		t.Fatal(err)
	}
	if r := reconcileOnce(t, a); r.Adopted != 0 || r.Orphans != 1 || state(t, a, x.ID).State != AllocUnknown {
		t.Fatalf("wrong placement: %+v", r)
	}
	all, err := a.Allocations(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	quarantined := 0
	for _, y := range all {
		if y.Orphan && y.QuarantineReason == QuarantineWrongPlacement {
			quarantined++
		}
	}
	if quarantined != 1 {
		t.Fatalf("wrong-placement resource was not quarantined with its reason: %+v", all)
	}
	// Its leaked volume keeps the allocation charged until it is deleted and observed gone.
	p.leak["volume"] = "available"
	p.settleAll()
	if r := reconcileOnce(t, a); r.CleanupPending != 1 || state(t, a, x.ID).State != AllocUnknown {
		t.Fatalf("quarantined resource's child: %+v %+v", r, state(t, a, x.ID))
	}
	reconcileOnce(t, a)
	if st := state(t, a, x.ID); st.State != AllocTerminated || p.live() != 0 {
		t.Fatalf("wrong-placement allocation settled as %s", st.State)
	}
}

// withoutCreateObserver hides a provider's operation capability behind explicit interface
// embedding, as a provider whose create is synchronous or that exposes no operation API.
type withoutCreateObserver struct {
	Provider
	Inspector
	PagedLister
}

// TestPgInFlightCreateIsNeverAborted reproduces R7 retry7: the create API accepted, the
// operation still running, the read surface (listing and both inspections) cannot see the
// resource, and the row older than the absence grace. The row must stay running and the
// controller must never terminate its own in-flight create; adoption follows once the
// operation concludes and the resource becomes observable.
func TestPgInFlightCreateIsNeverAborted(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	p.hiddenCreate = true // invisible to listing, get-by-name and get-by-id
	p.opConcluded = false // the create operation is still running
	a := newAllocator(t, s, p)
	ctx := context.Background()
	x, err := a.Allocate(ctx, testApp, 3)
	if err != nil || x.State != AllocRunning || x.Ref == "" {
		t.Fatalf("allocate %+v %v", x, err)
	}
	if st := state(t, a, x.ID); st.CreateOperation == "" || st.CreateIssuedAt.IsZero() {
		t.Fatalf("create issuance was not recorded: %+v", st)
	}
	time.Sleep(400 * time.Millisecond) // the row ages past the 300ms absence grace
	r := reconcileOnce(t, a)
	if r.Absent != 0 || r.Exited != 0 {
		t.Fatalf("in-flight create judged absent/exited: %+v", r)
	}
	if st := state(t, a, x.ID); st.State != AllocRunning || st.ObservedPhase == ObservedAbsent {
		t.Fatalf("in-flight create settled as %s/%s", st.State, st.ObservedPhase)
	}
	if len(p.terminates) != 0 {
		t.Fatalf("the controller terminated its own in-flight create: %v", p.terminates)
	}
	p.opConcluded = true // the operation completes; the resource becomes observable
	p.revealCreate()
	reconcileOnce(t, a)
	if st := state(t, a, x.ID); st.State != AllocRunning || st.ObservedPhase != PhasePending {
		t.Fatalf("concluded create was not adopted: %s/%s", st.State, st.ObservedPhase)
	}
}

// TestPgCreateWindowShieldsInFlightCreate covers providers without an operation capability:
// a create issued inside the configured window shields the row from absence even though the
// row is older than the grace and invisible, and stops shielding once the window passes.
func TestPgCreateWindowShieldsInFlightCreate(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	p.hiddenCreate = true
	wrapped := withoutCreateObserver{Provider: p, Inspector: p, PagedLister: p}
	a := newAllocator(t, s, wrapped)
	a.cfg.CreateWindow = time.Second
	ctx := context.Background()
	x, err := a.Allocate(ctx, testApp, 3)
	if err != nil || x.State != AllocRunning {
		t.Fatalf("allocate %+v %v", x, err)
	}
	time.Sleep(400 * time.Millisecond) // past the 300ms grace, inside the 1s window
	reconcileOnce(t, a)
	if st := state(t, a, x.ID); st.State != AllocRunning {
		t.Fatalf("create inside the window was judged %s", st.State)
	}
	if len(p.terminates) != 0 {
		t.Fatalf("terminated inside the window: %v", p.terminates)
	}
	p.revealCreate() // the resource becomes observable; adoption does not wait for the window
	reconcileOnce(t, a)
	if st := state(t, a, x.ID); st.State != AllocRunning || st.ObservedPhase != PhasePending {
		t.Fatalf("observable create was not adopted: %s/%s", st.State, st.ObservedPhase)
	}
	// Past the window an invisible resource is absent again, so a genuinely lost create
	// still resolves instead of holding quota forever.
	p.hiddenCreate = true
	p.opConcluded, p.opCreated = false, false // pretend the op never produced a resource
	y, err := a.Allocate(ctx, testApp, 3)
	if err != nil || y.State != AllocRunning {
		t.Fatalf("second allocate %+v %v", y, err)
	}
	time.Sleep(1200 * time.Millisecond) // past both the window and the grace
	r := reconcileOnce(t, a)
	if st := state(t, a, y.ID); st.State != AllocTerminated {
		t.Fatalf("create past the window stayed %s", st.State)
	}
	_ = r
}

// TestPgConcludedFailedCreateSettles pins the negative half of the operation judgment: an
// operation that concluded without producing a resource does not shield the row, so a real
// failure still resolves instead of holding quota forever.
func TestPgConcludedFailedCreateSettles(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	x, err := a.Allocate(ctx, testApp, 3)
	if err != nil || x.State != AllocRunning || x.Ref == "" {
		t.Fatalf("allocate %+v %v", x, err)
	}
	p.vanish(x.Ref)     // the operation concluded unsuccessfully: no resource exists
	p.opCreated = false // and the provider reports it produced nothing
	time.Sleep(400 * time.Millisecond)
	reconcileOnce(t, a) // first pass confirms child cleanup; the row is terminating
	reconcileOnce(t, a)
	if st := state(t, a, x.ID); st.State != AllocTerminated {
		t.Fatalf("failed create did not settle: %s", st.State)
	}
}

// observerOnly wraps the fake with an operation capability but no Inspector, as a provider
// that can query its create operations but cannot look resources up directly.
type observerOnly struct {
	Provider
	CreateObserver
	PagedLister
}

// TestPgPendingCreateShieldsAgainstTerminalListingMatch pins the shield's placement: an
// unresolved create is uncertain even when the listing shows a terminal resource for the
// tag, because the operation's own conclusion must reconcile it first.
func TestPgPendingCreateShieldsAgainstTerminalListingMatch(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	p.hiddenCreate = false
	p.opConcluded = false // the create operation is still running
	a := newAllocator(t, s, p)
	ctx := context.Background()
	x, err := a.Allocate(ctx, testApp, 3)
	if err != nil || x.State != AllocRunning {
		t.Fatalf("allocate %+v %v", x, err)
	}
	p.end(x.Ref) // the listing shows the resource terminal while the op is pending
	time.Sleep(400 * time.Millisecond)
	r := reconcileOnce(t, a)
	if r.Uncertain != 1 || r.Exited != 0 || state(t, a, x.ID).State != AllocRunning {
		t.Fatalf("a pending create was settled against a terminal listing match: %+v %+v", r, state(t, a, x.ID))
	}
	if len(p.terminates) != 0 {
		t.Fatalf("terminated while the create was pending: %v", p.terminates)
	}
	p.opConcluded = true // the operation concludes; the listing decides from here
	reconcileOnce(t, a)  // first pass confirms child cleanup; the row is terminating
	reconcileOnce(t, a)
	if st := state(t, a, x.ID); st.State != AllocTerminated {
		t.Fatalf("concluded op did not settle from the terminal listing: %s", st.State)
	}
	// The stopped/stopping adoption path is row-ending too: a pending create shields it.
	p.opConcluded = false
	y, err := a.Allocate(ctx, testApp, 3)
	if err != nil || y.State != AllocRunning {
		t.Fatalf("second allocate %+v %v", y, err)
	}
	p.setPhase(y.Ref, PhaseStopped) // the listing shows the resource stopped
	r = reconcileOnce(t, a)
	if r.Uncertain != 1 || r.Stopped != 0 || state(t, a, y.ID).State != AllocRunning {
		t.Fatalf("pending create settled against a stopped listing match: %+v %+v", r, state(t, a, y.ID))
	}
	if len(p.terminates) > 1 { // the first allocation's settle may have terminated once
		t.Fatalf("terminated while the create was pending: %v", p.terminates)
	}
	p.opConcluded = true
	reconcileOnce(t, a)
	if st := state(t, a, y.ID); st.State != AllocTerminating {
		t.Fatalf("concluded op did not adopt the stopped resource for termination: %s", st.State)
	}
}

// TestPgPendingCreateShieldsWithoutInspector pins the same invariant for a provider that
// cannot inspect directly: an unresolved create must not be terminated as an unexpected exit.
func TestPgPendingCreateShieldsWithoutInspector(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	p.hiddenCreate = true // invisible to the listing; the provider has no direct inspection
	p.opConcluded = false
	wrapped := observerOnly{Provider: p, CreateObserver: p, PagedLister: p}
	a := newAllocator(t, s, wrapped)
	ctx := context.Background()
	x, err := a.Allocate(ctx, testApp, 3)
	if err != nil || x.State != AllocRunning {
		t.Fatalf("allocate %+v %v", x, err)
	}
	time.Sleep(400 * time.Millisecond)
	r := reconcileOnce(t, a)
	if r.Uncertain != 1 || r.Exited != 0 || state(t, a, x.ID).State != AllocRunning {
		t.Fatalf("pending create without an inspector was settled: %+v %+v", r, state(t, a, x.ID))
	}
	if len(p.terminates) != 0 {
		t.Fatalf("terminated while the create was pending: %v", p.terminates)
	}
}
