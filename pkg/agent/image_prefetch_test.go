package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

const (
	prefetchSource = "registry.example.test/org/app@sha256:" + "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	prefetchMirror = "cr.eu-north1.nebius.cloud/mirror/app@sha256:" + "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
)

func prefetchImage() *appspec.ResolvedImage {
	return &appspec.ResolvedImage{
		Reference: prefetchSource, ConfigDigest: "sha256:" + strings.Repeat("c", 64),
		Platform: appspec.ExactImagePlatform, PullReference: prefetchMirror,
	}
}

type prefetchHarness struct {
	p       *ImagePrefetch
	mu      sync.Mutex
	pulls   []string
	states  []string
	release chan error
	present bool
}

func newPrefetchHarness(t *testing.T) *prefetchHarness {
	t.Helper()
	h := &prefetchHarness{release: make(chan error, 1), present: true}
	auth := func(image string) (appsecret.RegistryAuth, bool, error) {
		if !strings.HasPrefix(image, "cr.") {
			return appsecret.RegistryAuth{}, false, nil
		}
		return appsecret.RegistryAuth{Server: "cr.eu-north1.nebius.cloud", Username: "iam", Token: "t"}, true, nil
	}
	h.p = NewImagePrefetch(auth, func(_ context.Context, state string) {
		h.mu.Lock()
		h.states = append(h.states, state)
		h.mu.Unlock()
	})
	h.p.backoff = time.Millisecond
	h.p.pull = func(ctx context.Context, _, image string, _ appsecret.RegistryAuth) error {
		h.mu.Lock()
		h.pulls = append(h.pulls, image)
		h.mu.Unlock()
		select {
		case err := <-h.release:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	h.p.inspect = func(context.Context, string) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !h.present {
			return errors.New("absent")
		}
		return nil
	}
	return h
}

func (h *prefetchHarness) snapshot() ([]string, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.pulls...), append([]string(nil), h.states...)
}

func TestImagePrefetchPullsOnceAndTheAgentJoinsIt(t *testing.T) {
	h := newPrefetchHarness(t)
	ctx := t.Context()
	if !h.p.Start(ctx, prefetchImage(), prefetchSource) || !h.p.Start(ctx, prefetchImage(), prefetchSource) {
		t.Fatal("prefetch of the placement mirror did not start")
	}
	joined := make(chan bool)
	go func() { joined <- h.p.Ready(ctx, prefetchMirror) }()
	select {
	case <-joined:
		t.Fatal("the agent did not wait for the running pull")
	case <-time.After(50 * time.Millisecond):
	}
	h.release <- nil
	if !<-joined {
		t.Fatal("a finished prefetch was not ready")
	}
	pulls, states := h.snapshot()
	if len(pulls) != 1 || pulls[0] != prefetchMirror {
		t.Fatalf("pulls = %v, want one pull of the mirror", pulls)
	}
	if strings.Join(states, ",") != "started,pulled" {
		t.Fatalf("reported states = %v", states)
	}
}

func TestImagePrefetchFallsBackToTheAgentsPull(t *testing.T) {
	t.Run("failed pull", func(t *testing.T) {
		h := newPrefetchHarness(t)
		h.p.Start(t.Context(), prefetchImage(), prefetchSource)
		for range imagePrefetchAttempts {
			h.release <- errors.New("registry refused")
		}
		if h.p.Ready(t.Context(), prefetchMirror) {
			t.Fatal("a failed prefetch was reported ready")
		}
		pulls, states := h.snapshot()
		if strings.Join(states, ",") != "started,failed" || len(pulls) != imagePrefetchAttempts {
			t.Fatalf("reported states = %v after %d pulls", states, len(pulls))
		}
	})
	t.Run("image gone", func(t *testing.T) {
		h := newPrefetchHarness(t)
		h.p.Start(t.Context(), prefetchImage(), prefetchSource)
		h.release <- nil
		h.mu.Lock()
		h.present = false
		h.mu.Unlock()
		if h.p.Ready(t.Context(), prefetchMirror) {
			t.Fatal("an absent image was reported ready")
		}
	})
	t.Run("another reference", func(t *testing.T) {
		h := newPrefetchHarness(t)
		h.p.Start(t.Context(), prefetchImage(), prefetchSource)
		h.release <- nil
		if h.p.Ready(t.Context(), prefetchSource) {
			t.Fatal("a prefetch answered for an image it did not pull")
		}
	})
	t.Run("deadline abandons a stalled pull", func(t *testing.T) {
		h := newPrefetchHarness(t)
		h.p.Start(t.Context(), prefetchImage(), prefetchSource)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		if h.p.Ready(ctx, prefetchMirror) {
			t.Fatal("ready before the pull finished")
		}
		// The stalled pull is cancelled (the fake returns only on release or cancellation),
		// and the next start does not wait for it again.
		next, stop := context.WithTimeout(t.Context(), 5*time.Second)
		defer stop()
		if h.p.Ready(next, prefetchMirror) || next.Err() != nil {
			t.Fatalf("a later start rejoined the abandoned pull: %v", next.Err())
		}
		if _, states := h.snapshot(); strings.Join(states, ",") != "started,failed" {
			t.Fatalf("reported states = %v", states)
		}
	})
	t.Run("worker shutdown is not a failure", func(t *testing.T) {
		h := newPrefetchHarness(t)
		worker, shutdown := context.WithCancel(t.Context())
		h.p.Start(worker, prefetchImage(), prefetchSource)
		shutdown()
		if h.p.Ready(t.Context(), prefetchMirror) {
			t.Fatal("a cancelled pull was ready")
		}
		if _, states := h.snapshot(); strings.Join(states, ",") != "started" {
			t.Fatalf("reported states = %v", states)
		}
	})
	t.Run("never started", func(t *testing.T) {
		var nilPrefetch *ImagePrefetch
		if nilPrefetch.Ready(t.Context(), prefetchMirror) || nilPrefetch.Start(t.Context(), prefetchImage(), prefetchSource) {
			t.Fatal("a nil prefetch claimed work")
		}
		h := newPrefetchHarness(t)
		if h.p.Ready(t.Context(), prefetchMirror) {
			t.Fatal("ready without a prefetch")
		}
	})
}

// Only a verified placement mirror this credential serves is prefetched.
func TestImagePrefetchStartsOnlyVerifiedMirrorPulls(t *testing.T) {
	noMirror := prefetchImage()
	noMirror.PullReference = ""
	otherDigest := prefetchImage()
	otherDigest.PullReference = "cr.eu-north1.nebius.cloud/mirror/app@sha256:" + strings.Repeat("b", 64)
	foreign := prefetchImage()
	foreign.PullReference = "registry.example.test/org/app@sha256:" + strings.Repeat("a1", 32)
	for name, image := range map[string]*appspec.ResolvedImage{
		"no image": nil, "no mirror": noMirror, "mirror of another manifest": otherDigest, "not a placement registry": foreign,
	} {
		h := newPrefetchHarness(t)
		if h.p.Start(t.Context(), image, prefetchSource) {
			t.Errorf("%s: prefetch started", name)
		}
		if pulls, _ := h.snapshot(); len(pulls) != 0 {
			t.Errorf("%s: pulled %v", name, pulls)
		}
	}
	h := newPrefetchHarness(t)
	if h.p.Start(t.Context(), prefetchImage(), "registry.example.test/other/app@sha256:"+strings.Repeat("a1", 32)) {
		t.Error("a mirror of another source image was prefetched")
	}
	h.p.auth = nil
	if h.p.Start(t.Context(), prefetchImage(), prefetchSource) {
		t.Error("prefetch without a placement credential")
	}
}

// A failed pull is retried with backoff before the prefetch gives up.
func TestImagePrefetchRetriesAFailedPull(t *testing.T) {
	h := newPrefetchHarness(t)
	h.p.Start(t.Context(), prefetchImage(), prefetchSource)
	h.release <- errors.New("registry hiccup")
	h.release <- nil
	if !h.p.Ready(t.Context(), prefetchMirror) {
		t.Fatal("a pull that succeeded on retry was not ready")
	}
	pulls, states := h.snapshot()
	if len(pulls) != 2 || strings.Join(states, ",") != "started,pulled" {
		t.Fatalf("pulls %v states %v", pulls, states)
	}
}

// A failed prefetch does not stick: a later start (a rejoin) prefetches again, and a rejoin for
// another revision's image replaces a prefetch still running for the old one.
func TestImagePrefetchStartsAgainAfterFailureOrANewReference(t *testing.T) {
	h := newPrefetchHarness(t)
	h.p.attempts = 1
	h.p.Start(t.Context(), prefetchImage(), prefetchSource)
	h.release <- errors.New("registry refused")
	if h.p.Ready(t.Context(), prefetchMirror) {
		t.Fatal("failed prefetch ready")
	}
	if !h.p.Start(t.Context(), prefetchImage(), prefetchSource) {
		t.Fatal("a failed prefetch was not started again")
	}
	h.release <- nil
	if !h.p.Ready(t.Context(), prefetchMirror) {
		t.Fatal("the second prefetch was not ready")
	}
	if pulls, _ := h.snapshot(); len(pulls) != 2 {
		t.Fatalf("pulls %v", pulls)
	}

	digest := strings.Repeat("d4", 32)
	other := &appspec.ResolvedImage{
		Reference: "registry.example.test/org/app@sha256:" + digest, ConfigDigest: "sha256:" + strings.Repeat("e", 64),
		Platform: appspec.ExactImagePlatform, PullReference: "cr.eu-north1.nebius.cloud/mirror/app@sha256:" + digest,
	}
	h2 := newPrefetchHarness(t)
	h2.p.Start(t.Context(), prefetchImage(), prefetchSource)
	if !h2.p.Start(t.Context(), other, other.Reference) {
		t.Fatal("a rejoin for a new image did not prefetch it")
	}
	h2.release <- nil
	if !h2.p.Ready(t.Context(), other.Pull()) {
		t.Fatal("the new reference was not ready")
	}
	if h2.p.Ready(t.Context(), prefetchMirror) {
		t.Fatal("the replaced reference still answered")
	}
}

// A pull that finishes as a start gives up waiting reports what it did: pulled, not failed.
func TestImagePrefetchAbandonedButPulledReportsPulled(t *testing.T) {
	h := newPrefetchHarness(t)
	finished := make(chan struct{})
	h.p.pull = func(ctx context.Context, _, image string, _ appsecret.RegistryAuth) error {
		<-ctx.Done() // the start's wait ended and cancelled us, but the image had already landed
		close(finished)
		return nil
	}
	h.p.Start(t.Context(), prefetchImage(), prefetchSource)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if h.p.Ready(ctx, prefetchMirror) {
		t.Fatal("ready before the pull finished")
	}
	<-finished
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, states := h.snapshot(); len(states) == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, states := h.snapshot(); strings.Join(states, ",") != "started,pulled" {
		t.Fatalf("reported states = %v", states)
	}
}
