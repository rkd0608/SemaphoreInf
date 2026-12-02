package appapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// placementCopyStore reads the placement copy a fleet worker runs from (ADR-112, R6 MC-05).
type placementCopyStore interface {
	WorkerPlacementCopy(context.Context, string) (string, *appdir.PlacementArtifact, error)
}

type workerReleaseStore interface {
	RequestPreparedWorkerRelease(context.Context, string) (appdir.WorkerRelease, error)
	PreparedWorkerStatus(context.Context, string) (appdir.PreparedWorkerStatus, error)
}

func (s *Server) workerReleaseRoutes(mux *http.ServeMux, store workerReleaseStore) {
	const root = "/v1/operator/allocations/"
	operator := func(next http.HandlerFunc) http.Handler {
		return s.withOrgRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
				reply(w, http.StatusUnauthorized, nil, "operator credential required")
				return
			}
			next(w, r)
		}))
	}
	mux.Handle("POST "+root+"{allocation}/release", operator(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("allocation")
		receipt, err := store.RequestPreparedWorkerRelease(r.Context(), id)
		switch {
		case err == nil:
			w.Header().Set("Location", root+url.PathEscape(id))
			reply(w, http.StatusAccepted, receipt, "")
		case errors.Is(err, appdir.ErrNotFound):
			reply(w, http.StatusNotFound, nil, "prepared allocation not found")
		case errors.Is(err, appdir.ErrStateConflict):
			reply(w, http.StatusConflict, nil, "allocation is no longer eligible for release")
		default:
			s.fail(w, err)
		}
	}))
	if copies, ok := s.store.(placementCopyStore); ok {
		// The catalog placement a worker was made on and that placement's copy of its revision:
		// an empty placement means the worker reads the platform store.
		mux.Handle("GET "+root+"{allocation}/placement-copy", operator(func(w http.ResponseWriter, r *http.Request) {
			placement, copied, err := copies.WorkerPlacementCopy(r.Context(), r.PathValue("allocation"))
			switch {
			case err == nil:
				reply(w, http.StatusOK, map[string]any{"placement": placement, "copy": copied}, "")
			case errors.Is(err, appdir.ErrNotFound):
				reply(w, http.StatusNotFound, nil, "allocation not found")
			default:
				s.fail(w, err)
			}
		}))
	}
	mux.Handle("GET "+root+"{allocation}", operator(func(w http.ResponseWriter, r *http.Request) {
		status, err := store.PreparedWorkerStatus(r.Context(), r.PathValue("allocation"))
		switch {
		case err == nil:
			reply(w, http.StatusOK, status, "")
		case errors.Is(err, appdir.ErrNotFound):
			reply(w, http.StatusNotFound, nil, "prepared allocation not found")
		default:
			s.fail(w, err)
		}
	}))
}
