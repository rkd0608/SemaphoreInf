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

// ImagePrefetch pulls a revision's verified image from its placement mirror while the worker
// downloads the weights (ADR-150), instead of after them. The pull is the same digest-pinned
// pull the agent's pull step runs, with the same credential, so it adds no trust: the agent
// joins it, and the container is still created only from the verified manifest or config and
// only after the weights verify.
type ImagePrefetch struct {
	auth    PlacementRegistryAuth
	report  func(ctx context.Context, state string)
	pull    func(ctx context.Context, docker, image string, auth appsecret.RegistryAuth) error
	inspect func(ctx context.Context, image string) error
	timeout time.Duration

	mu     sync.Mutex
	ref    string
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

// errPrefetchAbandoned marks a prefetch a start gave up waiting for.
var errPrefetchAbandoned = errors.New("image prefetch: abandoned by a start that timed out waiting")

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
	return &ImagePrefetch{auth: auth, report: report, pull: pull, inspect: inspect, timeout: imagePrefetchTimeout}
}

// Start begins pulling image in the background, once per pull reference, and reports whether
// a pull is running or done for it. Only a placement mirror pull this credential serves is
// prefetched; anything else is left to the agent's pull step. ctx bounds the pull's lifetime.
func (p *ImagePrefetch) Start(ctx context.Context, image *appspec.ResolvedImage, source string) bool {
	if p == nil || p.auth == nil || image == nil || image.PullReference == "" || image.ValidateFor(source) != nil {
		return false
	}
	ref := image.Pull()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done != nil {
		return p.ref == ref
	}
	auth, ok, err := p.auth(ref)
	if err != nil || !ok {
		return false
	}
	pullCtx, cancel := context.WithTimeout(ctx, p.timeout)
	p.ref, p.done, p.cancel = ref, make(chan struct{}), cancel
	go p.run(ctx, pullCtx, ref, auth, p.done)
	return true
}

// run pulls on pullCtx; worker is the process context, so a pull stopped by the worker's own
// shutdown is not reported as failed.
func (p *ImagePrefetch) run(worker, pullCtx context.Context, ref string, auth appsecret.RegistryAuth, done chan struct{}) {
	defer close(done)
	defer p.cancel()
	p.report(pullCtx, ImagePullStarted)
	began := time.Now()
	err := p.pull(pullCtx, "docker", ref, auth)
	p.mu.Lock()
	if p.err == nil {
		p.err = err
	}
	err = p.err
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
	done, same, cancel := p.done, p.ref == ref, p.cancel
	p.mu.Unlock()
	if done == nil || !same {
		return false
	}
	select {
	case <-done:
	case <-ctx.Done():
		select {
		case <-done: // finished as the wait ended; the presence check below decides
		default:
			p.mu.Lock()
			if p.err == nil {
				p.err = errPrefetchAbandoned
			}
			p.mu.Unlock()
			cancel()
			return false
		}
	}
	p.mu.Lock()
	err := p.err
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
