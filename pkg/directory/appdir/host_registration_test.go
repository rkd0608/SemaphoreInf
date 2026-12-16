package appdir

import (
	"errors"
	"sync"
	"testing"
)

func TestPgReviewedHostRegistrationIsAtomicAndNeverReady(t *testing.T) {
	f := newHostFixtureWith(t, false)
	spec := f.host
	spec.ID = "reviewed-one"
	limits := HostLimits{2, 16, 2000}
	identity := HostIdentity{Ref: "vm-reviewed", Profile: spec.Profile, Placement: spec.Placement, PrivateHost: "10.0.0.8"}
	h, err := f.s.RegisterReviewedHost(f.ctx, f.alloc.member, spec, limits, 1, identity)
	if err != nil || h.State != "booting" || h.Ref != identity.Ref {
		t.Fatalf("%+v %v", h, err)
	}
	var issued bool
	if err := f.s.pool.QueryRow(f.ctx, `SELECT create_issued_at IS NOT NULL FROM app_worker_hosts WHERE host_id=$1`, spec.ID).Scan(&issued); err != nil || issued {
		t.Fatal("registration recorded a provider create", issued, err)
	}
	if _, err := f.s.RegisterReviewedHost(f.ctx, f.alloc.member, spec, limits, 1, identity); err != nil {
		t.Fatal("not idempotent", err)
	}
	other := identity
	other.Ref = "vm-other"
	if _, err := f.s.RegisterReviewedHost(f.ctx, f.alloc.member, spec, limits, 1, other); !errors.Is(err, ErrStateConflict) {
		t.Fatal("ref replaced", err)
	}
	if _, err := f.s.RegisterReviewedHost(f.ctx, f.alloc.member, spec, limits, 2, identity); !errors.Is(err, ErrFenced) {
		t.Fatal("epoch replaced", err)
	}
	bad := spec
	bad.ID = "rolled-back"
	bad.Pool = "rollback-pool"
	if _, err := f.s.RegisterReviewedHost(f.ctx, f.alloc.member, bad, limits, 2, identity); err == nil {
		t.Fatal("invalid registration succeeded")
	}
	var count int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_worker_hosts WHERE host_id='rolled-back'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed registration leaked capacity", count, err)
	}
	changed := spec
	changed.Resources.CPUMilli++
	if _, err := f.s.RegisterReviewedHost(f.ctx, f.alloc.member, changed, limits, 1, identity); err == nil {
		t.Fatal("spec drift accepted")
	}
	if _, err := f.s.ReserveHostAssignment(f.ctx, f.alloc.member, HostAssignmentRequest{Host: spec.ID, HostEpoch: 1, Allocation: "not-enrolled", Resources: HostResources{1000, 1 << 30, 1 << 30}, Port: 24000, AppPort: 24001}); err == nil {
		t.Fatal("registration granted capacity without enrollment")
	}
}
func TestPgReviewedHostRegistrationRejectsUncertaintyAndStaleController(t *testing.T) {
	f := newHostFixtureWith(t, false)
	spec := f.host
	spec.ID = "uncertain-host"
	limits := HostLimits{2, 16, 2000}
	identity := HostIdentity{Ref: "vm-uncertain", Profile: spec.Profile, Placement: spec.Placement, PrivateHost: "10.0.0.8"}
	if _, err := f.s.CreateHostIntent(f.ctx, f.alloc.member, spec, limits); err != nil {
		t.Fatal(err)
	}
	if err := f.s.MarkHostCreateIssued(f.ctx, f.alloc.member, spec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RegisterReviewedHost(f.ctx, f.alloc.member, spec, limits, 1, identity); !errors.Is(err, ErrStateConflict) {
		t.Fatal("unresolved create adopted", err)
	}
	stale := f.alloc.member
	stale.Epoch++
	if _, err := f.s.RegisterReviewedHost(f.ctx, stale, spec, limits, 1, identity); !errors.Is(err, ErrFenced) {
		t.Fatal("stale controller accepted", err)
	}
}
func TestPgReviewedHostRegistrationSerializesPoolBudget(t *testing.T) {
	f := newHostFixtureWith(t, false)
	var wg sync.WaitGroup
	var mu sync.Mutex
	success := 0
	for _, name := range []string{"reviewed-a", "reviewed-b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			spec := f.host
			spec.ID = name
			_, err := f.s.RegisterReviewedHost(f.ctx, f.alloc.member, spec, HostLimits{2, 16, 2000}, 1, HostIdentity{Ref: "vm-" + name, Profile: spec.Profile, Placement: spec.Placement, PrivateHost: "10.0.0.8"})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				success++
			} else if !errors.Is(err, ErrOrgQuota) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if success != 1 {
		t.Fatal("pool overcommitted", success)
	}
}
