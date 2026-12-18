package agent

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Image pull states a prefetch reports to the platform (appdir.RecordWorkerImagePull).
const (
	ImagePullStarted = "started"
	ImagePullPulled  = "pulled"
	ImagePullFailed  = "failed"
)

// imagePrefetchTimeout bounds a pull nobody waits for. The agent's own wait is bounded by
// the replica's startup deadline.
const imagePrefetchTimeout = time.Hour

// Prefetch retries: a pull that fails (a registry hiccup, a token race) is tried again with
// backoff before the agent's own pull is left to do it.
const (
	imagePrefetchAttempts = 3
	imagePrefetchBackoff  = 5 * time.Second
)

// ImagePrefetch pulls a revision's verified image from its placement mirror while the worker
// downloads the weights (ADR-150), instead of after them. The pull is the same digest-pinned
// pull the agent's pull step runs, with the same credential, so it adds no trust: the agent
// joins it, and the container is still created only from the verified manifest or config and
// only after the weights verify.
type ImagePrefetch struct {
	auth     PlacementRegistryAuth
	report   func(ctx context.Context, state string)
	pull     func(ctx context.Context, docker, image string, auth appsecret.RegistryAuth) error
	inspect  func(ctx context.Context, image string) error
	timeout  time.Duration
	attempts int
	backoff  time.Duration

	mu  sync.Mutex
	cur *prefetchRun
}

// prefetchRun is one prefetch of one reference. err is the pull's own result, set before done
// closes; abandoned records that a start stopped waiting for it, which is not the pull's result.
type prefetchRun struct {
	ref       string
	done      chan struct{}
	cancel    context.CancelFunc
	err       error
	abandoned bool
}

// NewImagePrefetch pulls with auth's placement credential. report, when set, is told each
// state; it is best effort and must not block for long.
func NewImagePrefetch(auth PlacementRegistryAuth, report func(context.Context, string)) *ImagePrefetch {
	return NewImagePrefetchWith(auth, report, PullWithAuth, dockerImagePresent)
}

// NewImagePrefetchWith is NewImagePrefetch with the pull and the presence check supplied.
func NewImagePrefetchWith(auth PlacementRegistryAuth, report func(context.Context, string),
	pull func(ctx context.Context, docker, image string, auth appsecret.RegistryAuth) error,
	inspect func(ctx context.Context, image string) error,
) *ImagePrefetch {
	if report == nil {
		report = func(context.Context, string) {}
	}
	return &ImagePrefetch{auth: auth, report: report, pull: pull, inspect: inspect, timeout: imagePrefetchTimeout,
		attempts: imagePrefetchAttempts, backoff: imagePrefetchBackoff}
}

// Start begins pulling image in the background and reports whether a pull is running or done
// for it. A running or successful prefetch of the same reference is kept. A failed or abandoned
// one is started again, and a prefetch of another reference (a worker that rejoined for a new
// revision) is cancelled and replaced. Only a placement mirror pull this credential serves is
// prefetched; anything else is left to the agent's pull step. ctx bounds the pull's lifetime.
func (p *ImagePrefetch) Start(ctx context.Context, image *appspec.ResolvedImage, source string) bool {
	if p == nil || p.auth == nil || image == nil || image.PullReference == "" || image.ValidateFor(source) != nil {
		return false
	}
	ref := image.Pull()
	p.mu.Lock()
	defer p.mu.Unlock()
	if cur := p.cur; cur != nil {
		select {
		case <-cur.done:
			if cur.ref == ref && cur.err == nil {
				return true
			}
		default:
			if cur.ref == ref && !cur.abandoned {
				return true
			}
			cur.cancel()
		}
	}
	auth, ok, err := p.auth(ref)
	if err != nil || !ok {
		return false
	}
	pullCtx, cancel := context.WithTimeout(ctx, p.timeout)
	run := &prefetchRun{ref: ref, done: make(chan struct{}), cancel: cancel}
	p.cur = run
	go p.run(ctx, pullCtx, run, auth)
	return true
}

// run pulls on pullCtx, retrying a failed pull with backoff; worker is the process context, so a
// pull stopped by the worker's own shutdown is not reported as failed. The reported state is the
// pull's own result: a pull that succeeded as a start gave up waiting is still "pulled".
func (p *ImagePrefetch) run(worker, pullCtx context.Context, run *prefetchRun, auth appsecret.RegistryAuth) {
	defer close(run.done)
	defer run.cancel()
	p.report(pullCtx, ImagePullStarted)
	began := time.Now()
	var err error
	for attempt := range max(1, p.attempts) {
		if attempt > 0 {
			select {
			case <-time.After(p.backoff << (attempt - 1)):
			case <-pullCtx.Done():
			}
			if pullCtx.Err() != nil {
				break
			}
		}
		if err = p.pull(pullCtx, "docker", run.ref, auth); err == nil || pullCtx.Err() != nil {
			break
		}
		slog.Warn("image prefetch attempt failed", "attempt", attempt+1, "error", err)
	}
	p.mu.Lock()
	run.err = err
	p.mu.Unlock()
	if err != nil {
		slog.Warn("image prefetch failed; the agent will pull again", "error", err, "seconds", time.Since(began).Seconds())
		if worker.Err() == nil {
			p.report(context.WithoutCancel(pullCtx), ImagePullFailed)
		}
		return
	}
	slog.Info("image prefetched", "seconds", time.Since(began).Seconds())
	p.report(context.WithoutCancel(pullCtx), ImagePullPulled)
}

// Ready waits for the prefetch of ref and reports whether the image is present. It returns
// false, and the caller pulls itself, when no prefetch of ref ran, the prefetch failed, the
// image is gone, or ctx ends first. A prefetch that outlives a start's wait is abandoned, so
// the next start pulls on its own instead of waiting for a stalled pull again.
func (p *ImagePrefetch) Ready(ctx context.Context, ref string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	run := p.cur
	p.mu.Unlock()
	if run == nil || run.ref != ref {
		return false
	}
	select {
	case <-run.done:
	case <-ctx.Done():
		select {
		case <-run.done: // finished as the wait ended; the presence check below decides
		default:
			p.mu.Lock()
			run.abandoned = true
			p.mu.Unlock()
			run.cancel()
			return false
		}
	}
	p.mu.Lock()
	err := run.err
	p.mu.Unlock()
	return err == nil && p.inspect(ctx, ref) == nil
}

// dockerImagePresent reports whether the daemon holds image.
func dockerImagePresent(ctx context.Context, image string) error {
	cmd := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", image)
	cmd.Env = dockerCommandEnvironment()
	if err := cmd.Run(); err != nil {
		return errors.New("image prefetch: pulled image is not present")
	}
	return nil
}
