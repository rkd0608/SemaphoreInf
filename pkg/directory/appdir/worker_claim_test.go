package appdir

import (
	"errors"
	"testing"
	"time"
)

// ADR-091: a worker claims its own enrollment. The claim target is the allocation's recorded
// provider resource and launch profile, read only while the allocation may still enroll.
func TestPgWorkerClaimTargetIsTheRecordedResourceWhileEnrollable(t *testing.T) {
	f := newPreparedFleet(t)
	worker, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, f.active(), 2)
	if err != nil || worker.State != AllocRunning || worker.Ref == "" {
		t.Fatalf("allocate: %+v %v", worker, err)
	}
	q, err := f.s.WorkerClaimTarget(f.ctx, worker.ID)
	if err != nil || q.Allocation != worker.ID || q.ProviderRef != worker.Ref || q.Nonce != "" {
		t.Fatalf("claim target: %+v %v", q, err)
	}
	if left := time.Until(q.ExpiresAt); left <= 0 || left > time.Minute {
		t.Fatalf("a claim proof must be fresh: expires in %s", left)
	}
	if _, err := f.s.WorkerClaimTarget(f.ctx, "alloc-unknown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown allocation: %v", err)
	}
	if _, err := f.s.RequestPreparedWorkerRelease(f.ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.WorkerClaimTarget(f.ctx, worker.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a draining worker could still claim enrollment: %v", err)
	}
}
