package appapi

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// ADR-141 amendment 2 (2026-12-17): a weight preparation keeps its authority while it makes
// progress. A revision that streams for longer than one lease (70.5 GB takes about 18 minutes
// on stage) renews the job lease, and the managed operation's claim, every few minutes while
// bytes keep arriving, and re-signs its download grants before they expire. A preparer that
// stops making progress stops renewing, so its lease lapses as before and another API host may
// take over; a lapsed lease is never revived. No lease outlives preparationCeiling.
const (
	preparationRenewEvery   = 5 * time.Minute
	preparationGrantRefresh = 8 * time.Minute // grants live at most ten minutes
	preparationCeiling      = 4 * time.Hour
)

// preparationRenewer is the optional store side of lease renewal.
type preparationRenewer interface {
	RenewArtifactPreparation(ctx context.Context, id, token string) (time.Time, error)
}

// preparationLease cancels its context when the lease it holds expires unrenewed.
type preparationLease struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	expires time.Time
	timer   *time.Timer
	bytes   atomic.Int64
	done    chan struct{}
	stopped sync.Once
}

// holdPreparationLease starts the renewal loop for job. renewOperation, when not nil, also
// extends the claim of the operation the preparation runs for; its failure ends the lease.
func (s *Server) holdPreparationLease(parent context.Context, store artifactPreparationStore, job appdir.ArtifactPreparationJob, renewOperation func(context.Context) error) *preparationLease {
	ctx, cancel := context.WithCancel(parent)
	// Expiry is tracked on this host's clock, never later than the database's: a lease is at
	// most ArtifactPreparationLease from when this host asked for it, so a host whose clock
	// runs behind the database's cannot keep working past its lease.
	expires := job.ExpiresAt
	if local := time.Now().Add(appdir.ArtifactPreparationLease); local.Before(expires) {
		expires = local
	}
	l := &preparationLease{cancel: cancel, expires: expires, done: make(chan struct{})}
	l.ctx = appartifact.WithDownloadProgress(ctx, l.addProgress)
	l.timer = time.AfterFunc(time.Until(expires), cancel)
	renewer, ok := store.(preparationRenewer)
	every, ceiling := s.preparationRenewEvery, s.preparationCeiling
	if every <= 0 {
		every = preparationRenewEvery
	}
	if ceiling <= 0 {
		ceiling = preparationCeiling
	}
	if !ok {
		return l
	}
	started := time.Now()
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		var seen int64
		for {
			select {
			case <-l.done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			now := l.bytes.Load()
			// No progress, or a renewal would run past the ceiling: let the lease lapse.
			if now == seen || time.Since(started)+appdir.ArtifactPreparationLease > ceiling {
				continue
			}
			seen = now
			renew, stop := context.WithTimeout(ctx, 10*time.Second)
			sent := time.Now()
			expires, err := renewer.RenewArtifactPreparation(renew, job.ID, job.Token)
			if local := sent.Add(appdir.ArtifactPreparationLease); err == nil && local.Before(expires) {
				expires = local
			}
			if err == nil && renewOperation != nil {
				err = renewOperation(renew)
			}
			stop()
			if err != nil {
				s.log.Warn("weight preparation lease not renewed", "job", job.ID, "error", err.Error())
				continue
			}
			l.mu.Lock()
			l.expires = expires
			l.timer.Reset(time.Until(expires))
			l.mu.Unlock()
		}
	}()
	return l
}

// addProgress counts bytes a download wrote under the lease's context.
func (l *preparationLease) addProgress(n int64) { l.bytes.Add(n) }

// Expires is the lease's current end; grants are signed no further.
func (l *preparationLease) Expires() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.expires
}

func (l *preparationLease) stop() {
	l.stopped.Do(func() {
		close(l.done)
		l.mu.Lock()
		l.timer.Stop()
		l.mu.Unlock()
		l.cancel()
	})
}
