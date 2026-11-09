package appapi

import (
	"context"
	"crypto/subtle"
	"net/http"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// ReportStore backs the load harness's reconciliation endpoints (ADR-062).
type ReportStore interface {
	UsageSessions(ctx context.Context, tenant, app string) ([]appdir.UsageSession, error)
	AllocationTimeline(ctx context.Context, cluster string) ([]appdir.AllocationTime, error)
}

func (s *Server) reportRoutes(mux *http.ServeMux, rs ReportStore) {
	// Tenant-scoped: a tenant only ever sees its own sessions.
	mux.HandleFunc("GET /v1/usage/sessions", s.tenant(func(w http.ResponseWriter, r *http.Request, tenant string) {
		rows, err := rs.UsageSessions(r.Context(), tenant, r.URL.Query().Get("app"))
		if err != nil {
			s.fail(w, err)
			return
		}
		reply(w, http.StatusOK, rows, "")
	}))
	// Operator-only: the allocation ledger is infrastructure cost, not tenant data.
	mux.HandleFunc("GET /v1/operator/allocations", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "admin token required")
			return
		}
		cluster := r.URL.Query().Get("cluster")
		if cluster == "" {
			reply(w, http.StatusBadRequest, nil, "cluster query parameter required")
			return
		}
		rows, err := rs.AllocationTimeline(r.Context(), cluster)
		if err != nil {
			s.fail(w, err)
			return
		}
		reply(w, http.StatusOK, rows, "")
	})
}
