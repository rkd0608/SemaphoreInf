package appapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// leaseStore renews a job lease by `extend` each time, counting renewals.
type leaseStore struct {
	artifactPreparationStore
	mu      sync.Mutex
	renewed int
	extend  time.Duration
	err     error
}

func (l *leaseStore) RenewArtifactPreparation(context.Context, string, string) (time.Time, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return time.Time{}, l.err
	}
	l.renewed++
	return time.Now().Add(l.extend), nil
}

func (l *leaseStore) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.renewed
}

// ADR-141 amendment 2: the lease is renewed only while bytes arrive, a failing renewal (or a
// failing operation claim) lets it lapse, and nothing renews past the ceiling.
func TestPreparationLeaseRenewsOnlyWithProgress(t *testing.T) {
	cases := []struct {
		name       string
		progress   bool
		storeErr   error
		opErr      error
		ceiling    time.Duration
		wantAlive  bool
		wantRenews bool
	}{
		{"progress keeps it", true, nil, nil, time.Hour, true, true},
		{"no progress lapses", false, nil, nil, time.Hour, false, false},
		{"lost job lapses", true, appdir.ErrUnauthorized, nil, time.Hour, false, false},
		{"lost operation claim lapses", true, nil, errors.New("claim lapsed"), time.Hour, false, true},
		{"ceiling lapses", true, nil, nil, time.Nanosecond, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				preparationRenewEvery: 20 * time.Millisecond, preparationCeiling: c.ceiling}
			store := &leaseStore{extend: 150 * time.Millisecond, err: c.storeErr}
			var op func(context.Context) error
			if c.opErr != nil {
				op = func(context.Context) error { return c.opErr }
			}
			job := appdir.ArtifactPreparationJob{ID: "prep_1", Token: "apj_x", ExpiresAt: time.Now().Add(150 * time.Millisecond)}
			lease := s.holdPreparationLease(t.Context(), store, job, op)
			defer lease.stop()
			stopFeeding := make(chan struct{})
			if c.progress {
				go func() {
					ticker := time.NewTicker(5 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-stopFeeding:
							return
						case <-ticker.C:
							lease.addProgress(1)
						}
					}
				}()
			}
			time.Sleep(400 * time.Millisecond) // well past the first 150 ms lease
			close(stopFeeding)
			if alive := lease.ctx.Err() == nil; alive != c.wantAlive {
				t.Fatalf("alive %v, want %v (renewals %d)", alive, c.wantAlive, store.count())
			}
			if renews := store.count() > 0; renews != c.wantRenews {
				t.Fatalf("renewals %d, want any=%v", store.count(), c.wantRenews)
			}
			if c.wantAlive && !lease.Expires().After(job.ExpiresAt) {
				t.Fatalf("expiry not moved: %v", lease.Expires())
			}
		})
	}
}
