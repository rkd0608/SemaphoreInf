package appapi

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type countingRenewer struct{ n atomic.Int32 }

func (r *countingRenewer) Renew(context.Context, appdir.Member) error {
	r.n.Add(1)
	return nil
}

// A weight check longer than the lease keeps the lease alive, and renewals stop with it.
func TestJoinWorkKeepsTheLeaseAlivePastItsTTL(t *testing.T) {
	r := &countingRenewer{}
	stop := keepLeaseDuring(context.Background(), r, appdir.Member{ID: "a", Epoch: 1}, 300*time.Millisecond)
	time.Sleep(time.Second) // more than three leases of work
	stop()
	got := r.n.Load()
	if got < 5 {
		t.Fatalf("renewed %d times during a 1s hook with a 300ms lease", got)
	}
	time.Sleep(300 * time.Millisecond)
	if r.n.Load() != got {
		t.Fatal("renewals continued after the hook finished")
	}
}
