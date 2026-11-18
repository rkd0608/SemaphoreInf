package gateway

import (
	"net/http"
	"sync/atomic"
)

// ReadinessPath is the gateway's load balancer health check (ADR-094).
const ReadinessPath = "/readyz"

// Readiness answers 200 only while the gateway is serving: serving reports true and Fail has
// not been called. A load balancer stops routing to a gateway that answers 503.
type Readiness struct {
	serving func() bool
	failed  atomic.Bool
}

// NewReadiness reports serving() until Fail. A nil serving is always true.
func NewReadiness(serving func() bool) *Readiness {
	if serving == nil {
		serving = func() bool { return true }
	}
	return &Readiness{serving: serving}
}

// Fail makes every later check answer 503, before the gateway starts refusing sessions.
func (r *Readiness) Fail() { r.failed.Store(true) }

func (r *Readiness) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case r.failed.Load():
		http.Error(w, "draining", http.StatusServiceUnavailable)
	case !r.serving():
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	default:
		_, _ = w.Write([]byte("ready\n"))
	}
}

// WithReadiness serves the readiness check beside handler on one listener.
func WithReadiness(readiness *Readiness, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ReadinessPath {
			readiness.ServeHTTP(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})
}
