package main

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/gateway"
)

// apiReadyCache is how long one database ping answers the API's /readyz.
const apiReadyCache = time.Second

type pinger interface {
	Ping(context.Context) error
}

// apiReadiness answers the API's load balancer check (hardening E14): 200 while the
// database answers a ping, 503 when it does not or once the API is stopping. With every API
// host failing (a database outage) the balancer fails open and routes to all of them.
type apiReadiness struct {
	stopping context.Context
	db       pinger
	cache    time.Duration

	mu      sync.Mutex
	checked time.Time
	ok      bool
}

func newAPIReadiness(stopping context.Context, db pinger, cache time.Duration) *apiReadiness {
	return &apiReadiness{stopping: stopping, db: db, cache: cache}
}

func (r *apiReadiness) ready(ctx context.Context) bool {
	if r.stopping.Err() != nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Since(r.checked) < r.cache {
		return r.ok
	}
	ping, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	r.ok, r.checked = r.db.Ping(ping) == nil, time.Now()
	return r.ok
}

// wrap serves /readyz and passes every other path to api.
func (r *apiReadiness) wrap(api http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != gateway.ReadinessPath {
			api.ServeHTTP(w, req)
			return
		}
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !r.ready(req.Context()) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
}
