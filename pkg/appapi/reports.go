package appapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// ReportStore backs the load harness's reconciliation endpoints (ADR-062).
type ReportStore interface {
	UsageSessions(ctx context.Context, tenant, app string) ([]appdir.UsageSession, error)
	AllocationTimeline(ctx context.Context, cluster string) ([]appdir.AllocationTime, error)
	PlatformIntegrity(ctx context.Context) (appdir.PlatformIntegrity, error)
	DatabaseStatements(ctx context.Context, limit int) ([]appdir.DatabaseStatement, error)
	ResetDatabaseStatements(ctx context.Context) error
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
	// Operator-only: what is left open or doubly owned, across every tenant. Every environment
	// checks it after load and faults, so it must not need database access.
	mux.HandleFunc("GET /v1/operator/integrity", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "admin token required")
			return
		}
		counts, err := rs.PlatformIntegrity(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		reply(w, http.StatusOK, counts, "")
	})
	// Operator-only: the platform database's slowest statements, for runs where the database
	// is not reachable from the harness. 409 when pg_stat_statements is not loaded.
	mux.HandleFunc("GET /v1/operator/database/statements", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "admin token required")
			return
		}
		rows, err := rs.DatabaseStatements(r.Context(), 15)
		if errors.Is(err, appdir.ErrStatementsUnavailable) {
			reply(w, http.StatusConflict, nil, err.Error())
			return
		}
		if err != nil {
			s.fail(w, err)
			return
		}
		reply(w, http.StatusOK, rows, "")
	})
	mux.HandleFunc("POST /v1/operator/database/statements/reset", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "admin token required")
			return
		}
		err := rs.ResetDatabaseStatements(r.Context())
		if errors.Is(err, appdir.ErrStatementsUnavailable) {
			reply(w, http.StatusConflict, nil, err.Error())
			return
		}
		if err != nil {
			s.fail(w, err)
			return
		}
		reply(w, http.StatusOK, map[string]bool{"reset": true}, "")
	})
}
