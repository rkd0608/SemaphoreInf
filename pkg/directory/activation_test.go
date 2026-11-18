package directory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/admission"
	"github.com/semaphoreinf/platform/pkg/placement"
)

func activationRequest(id string) ActivationRequest {
	return ActivationRequest{Placement: placement.Request{SessionID: id, ProfileKey: "profile-1", Pool: "pool", Zone: "zone", Transport: "ws"}, TenantID: "tenant", ModelRevision: "model@1", SLOProfile: "interactive", MemoryPolicy: "bounded", PriceListVersion: 1, OwnerAgent: "agent", OwnerRunner: "runner:" + id}
}

func activationProfiles(native bool) map[string]admission.Profile {
	return map[string]admission.Profile{"profile-1": {Key: "profile-1", GPUClass: "test", Transport: "ws", Measured: true, FixedBytes: 10, SessionP95Bytes: 10, PauseCapable: native, MultiSession: native, NativeBudgetBytes: 60, NativeSessionCap: 3}}
}

func emptyActivationFleet() placement.FleetSnapshot {
	return placement.FleetSnapshot{Hosts: []placement.Host{{ID: "gpu-1", Pool: "pool", Zone: "zone", GPUClass: "test", MemoryBytes: 100, Healthy: true}}}
}

func activationLedger(t *testing.T) *PgLedger {
	t.Helper()
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("SEMA_TEST_PG required for real transaction tests")
	}
	_, ledger, cleanup := newTestPg(t, context.Background(), dsn)
	t.Cleanup(cleanup)
	p := ledger.(*PgLedger)
	if err := p.SeedFleet(context.Background(), emptyActivationFleet()); err != nil {
		t.Fatal(err)
	}
	return p
}

func assertNoActivation(t *testing.T, p *PgLedger) {
	t.Helper()
	fleet, err := p.Fleet(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if fleet.Revision != 0 || len(fleet.Reservations) != 0 || fleet.Hosts[0].ReservedBytes != 0 {
		t.Fatalf("capacity leaked: %+v", fleet)
	}
	var count int
	if err = p.pool.QueryRow(context.Background(), `SELECT count(*) FROM sessions`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("session leaked: count=%d err=%v", count, err)
	}
}

func TestPgActivationLifecycle(t *testing.T) {
	ctx := context.Background()
	p := activationLedger(t)
	now := time.Now().UTC()
	req := activationRequest("session")
	receipt, err := p.Activate(ctx, 0, req, activationProfiles(false), now)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Epoch.Epoch != 1 || receipt.FleetRevision != 1 || !receipt.Reservation.Exclusive {
		t.Fatalf("bad receipt: %+v", receipt)
	}
	pending, err := p.PendingActivations(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	// A fresh process can discover the committed intent after a lost response.
	reopened, err := NewPgLedger(ctx, os.Getenv("SEMA_TEST_PG"), DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	retry, err := reopened.Activate(ctx, 999, req, nil, now.Add(time.Second))
	if err != nil || !reflect.DeepEqual(retry, receipt) {
		t.Fatalf("retry=%+v err=%v", retry, err)
	}
	changed := req
	changed.TenantID = "other"
	if _, err = p.Activate(ctx, 1, changed, activationProfiles(false), now); !errors.Is(err, ErrActivationConflict) {
		t.Fatal(err)
	}
	if err = p.MarkActive(ctx, "session", "tenant", "wrong", 1, now); !errors.Is(err, ErrNotOwner) {
		t.Fatal(err)
	}
	if err = p.MarkActive(ctx, "session", "tenant", req.OwnerRunner, 2, now); !errors.Is(err, ErrNotOwner) {
		t.Fatal(err)
	}
	if err = p.MarkActive(ctx, "session", "tenant", req.OwnerRunner, 1, now.Add(DefaultLeaseTTL)); !errors.Is(err, ErrNotOwner) {
		t.Fatal(err)
	}
	for range 2 {
		if err = p.MarkActive(ctx, "session", "tenant", req.OwnerRunner, 1, now); err != nil {
			t.Fatal(err)
		}
	}
	pending, err = p.PendingActivations(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	if _, err = p.TryBump(ctx, "session", 1, ReasonReassign, "other", "other", now); !errors.Is(err, ErrManagedActivation) {
		t.Fatal(err)
	}
	if err = p.Release(ctx, "session", "tenant", req.OwnerRunner, 1, false, now); !errors.Is(err, ErrExecutionNotStopped) {
		t.Fatal(err)
	}
	if err = p.Release(ctx, "session", "tenant", req.OwnerRunner, 2, true, now); !errors.Is(err, ErrNotOwner) {
		t.Fatal(err)
	}
	if err = p.Release(ctx, "session", "other", req.OwnerRunner, 1, true, now); !errors.Is(err, ErrNotOwner) {
		t.Fatal(err)
	}
	for range 2 {
		if err = p.Release(ctx, "session", "tenant", req.OwnerRunner, 1, true, now); err != nil {
			t.Fatal(err)
		}
	}
	fleet, err := p.Fleet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fleet.Revision != 2 || len(fleet.Reservations) != 0 || fleet.Hosts[0].ReservedBytes != 0 || fleet.Hosts[0].Exclusive {
		t.Fatalf("release: %+v", fleet)
	}
	if err = p.Heartbeat(ctx, "session", req.OwnerRunner, now.Add(-time.Second)); err == nil {
		t.Fatal("closed heartbeat revived lease")
	}
	if _, err = p.Activate(ctx, 2, req, activationProfiles(false), now); !errors.Is(err, ErrSessionClosed) {
		t.Fatal(err)
	}
	current, err := p.Current(ctx, "session")
	if err != nil || !current.ExpiredAt(now) {
		t.Fatalf("not fenced: %+v %v", current, err)
	}
}

func TestPgActivationRace(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(fmt.Sprint(same), func(t *testing.T) {
			ctx := context.Background()
			p := activationLedger(t)
			now := time.Now()
			var wg sync.WaitGroup
			results := make(chan error, 16)
			for i := range 16 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					id := fmt.Sprint(i)
					if same {
						id = "same"
					}
					_, err := p.Activate(ctx, 0, activationRequest(id), activationProfiles(false), now)
					results <- err
				}()
			}
			wg.Wait()
			close(results)
			success := 0
			for err := range results {
				if err == nil {
					success++
				} else if !errors.Is(err, ErrFleetRevision) {
					t.Fatal(err)
				}
			}
			want := 1
			if same {
				want = 16
			}
			if success != want {
				t.Fatalf("success=%d want=%d", success, want)
			}
			fleet, err := p.Fleet(ctx)
			if err != nil || fleet.Revision != 1 || len(fleet.Reservations) != 1 || fleet.Hosts[0].ReservedBytes != 20 {
				t.Fatalf("race leaked: %+v %v", fleet, err)
			}
		})
	}
}

func TestPgActivationRollbackAndRejection(t *testing.T) {
	ctx := context.Background()
	p := activationLedger(t)
	req := activationRequest("rollback")
	now := time.Now()
	if _, err := p.Activate(ctx, 1, req, activationProfiles(false), now); !errors.Is(err, ErrFleetRevision) {
		t.Fatal(err)
	}
	assertNoActivation(t, p)
	profiles := activationProfiles(false)
	profile := profiles["profile-1"]
	profile.Measured = false
	profiles[profile.Key] = profile
	var rejected *AdmissionError
	if _, err := p.Activate(ctx, 0, req, profiles, now); !errors.As(err, &rejected) || rejected.Reason != admission.Unmeasured {
		t.Fatalf("rejection: %v", err)
	}
	assertNoActivation(t, p)
	// Force failure at the final audit write, after both capacity and epoch writes.
	if _, err := p.pool.Exec(ctx, `ALTER TABLE session_events ADD CONSTRAINT activation_test_failure CHECK (kind <> 'RESERVED')`); err != nil {
		t.Fatal(err)
	}
	_, activationErr := p.Activate(ctx, 0, req, activationProfiles(false), now)
	if _, err := p.pool.Exec(ctx, `ALTER TABLE session_events DROP CONSTRAINT activation_test_failure`); err != nil {
		t.Fatal(err)
	}
	if activationErr == nil {
		t.Fatal("expected audit failure")
	}
	assertNoActivation(t, p)
	if _, err := p.Activate(ctx, 0, req, activationProfiles(false), now); err != nil {
		t.Fatal(err)
	}
	// Dedicated/non-pausable profile cannot consume remaining memory on an occupied host.
	if _, err := p.Activate(ctx, 1, activationRequest("second"), activationProfiles(false), now); !errors.As(err, &rejected) || rejected.Reason != admission.NoEligibleHost {
		t.Fatalf("dedicated rejection: %v", err)
	}
	fleet, err := p.Fleet(ctx)
	if err != nil || len(fleet.Reservations) != 1 {
		t.Fatalf("rejection mutated: %+v %v", fleet, err)
	}
}

func TestPgActivationSharedRelease(t *testing.T) {
	ctx := context.Background()
	p := activationLedger(t)
	now := time.Now()
	for i := range 3 {
		if _, err := p.Activate(ctx, uint64(i), activationRequest(fmt.Sprint(i)), activationProfiles(true), now); err != nil {
			t.Fatal(err)
		}
	}
	// Release founder first: container budget remains charged exactly once to a survivor.
	for i := range 3 {
		id := fmt.Sprint(i)
		if err := p.Release(ctx, id, "tenant", "runner:"+id, 1, true, now); err != nil {
			t.Fatal(err)
		}
		fleet, err := p.Fleet(ctx)
		if err != nil {
			t.Fatal(err)
		}
		want := uint64(60)
		if i == 2 {
			want = 0
		}
		if fleet.Hosts[0].ReservedBytes != want || len(fleet.Reservations) != 2-i {
			t.Fatalf("bad shared release: %+v", fleet)
		}
		var charged uint64
		for _, r := range fleet.Reservations {
			charged += r.Bytes
		}
		if charged != want {
			t.Fatalf("budget charge=%d want=%d", charged, want)
		}
	}
}

func TestPgActivationFailureBoundaries(t *testing.T) {
	ctx := context.Background()
	p := activationLedger(t)
	now := time.Now()
	req := activationRequest("failure-boundaries")
	invalid := req
	invalid.TenantID = ""
	if _, err := p.Activate(ctx, 0, invalid, activationProfiles(false), now); err == nil {
		t.Fatal("invalid metadata accepted")
	}
	if err := p.Release(ctx, "missing", "tenant", "runner", 1, true, now); !errors.Is(err, ErrUnknownSession) {
		t.Fatal(err)
	}
	if err := p.Release(ctx, "missing", "tenant", "runner", 1, true, time.Time{}); err == nil {
		t.Fatal("zero release time accepted")
	}
	for _, bad := range []placement.FleetSnapshot{
		{Reservations: []placement.Reservation{{SessionID: "bad"}}},
		{Hosts: []placement.Host{{ReservedBytes: 1}}},
		{Hosts: []placement.Host{{ID: "bad"}}},
	} {
		if err := p.SeedFleet(ctx, bad); err == nil {
			t.Fatal("invalid seed accepted")
		}
	}
	if err := p.SeedFleet(ctx, emptyActivationFleet()); err == nil {
		t.Fatal("seed overwrote inventory")
	}
	rejected := &AdmissionError{Reason: admission.Capacity}
	if rejected.Error() == "" {
		t.Fatal("missing diagnostic")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.Activate(cancelled, 0, req, nil, now); err == nil {
		t.Fatal("cancelled create succeeded")
	}
	if _, err := p.Fleet(cancelled); err == nil {
		t.Fatal("cancelled read succeeded")
	}
	if _, err := p.PendingActivations(cancelled); err == nil {
		t.Fatal("cancelled pending read succeeded")
	}
	if err := p.MarkActive(cancelled, "missing", "tenant", "runner", 1, now); err == nil {
		t.Fatal("cancelled ready succeeded")
	}
	if err := p.Release(cancelled, "missing", "tenant", "runner", 1, true, now); err == nil {
		t.Fatal("cancelled release succeeded")
	}
	if _, err := p.TryBump(cancelled, "missing", 0, ReasonSessionCreate, "agent", "runner", now); err == nil {
		t.Fatal("cancelled bump succeeded")
	}
	assertNoActivation(t, p)
	receipt, err := p.Activate(ctx, 0, req, activationProfiles(false), now)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := p.PendingActivations(ctx)
	if err != nil || len(pending) != 1 || pending[0].Request != req {
		t.Fatalf("launch inputs not durable: %v %v", pending, err)
	}
	// A failed release must retain capacity and a usable current owner.
	if _, err = p.pool.Exec(ctx, `ALTER TABLE session_events ADD CONSTRAINT release_test_failure CHECK (kind <> 'CLOSED')`); err != nil {
		t.Fatal(err)
	}
	releaseErr := p.Release(ctx, req.Placement.SessionID, req.TenantID, req.OwnerRunner, 1, true, now)
	if _, err = p.pool.Exec(ctx, `ALTER TABLE session_events DROP CONSTRAINT release_test_failure`); err != nil {
		t.Fatal(err)
	}
	if releaseErr == nil {
		t.Fatal("expected failed audit write")
	}
	fleet, err := p.Fleet(ctx)
	if err != nil || fleet.Revision != 1 || len(fleet.Reservations) != 1 {
		t.Fatalf("partial release: %+v %v", fleet, err)
	}
	current, err := p.Current(ctx, req.Placement.SessionID)
	if err != nil || !current.ExpiresAt.Equal(receipt.Epoch.ExpiresAt.Truncate(time.Microsecond)) {
		t.Fatalf("release expired owner on rollback: %+v %v", current, err)
	}
	// Expiry retains capacity until the agent confirms execution has stopped.
	expiredRetry, err := p.Activate(ctx, 0, req, nil, now.Add(time.Hour))
	if err != nil || !expiredRetry.Epoch.ExpiredAt(now.Add(time.Hour)) {
		t.Fatalf("retry silently refreshed lease: %+v %v", expiredRetry, err)
	}
	if err = p.Release(ctx, req.Placement.SessionID, req.TenantID, req.OwnerRunner, 1, true, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
}
