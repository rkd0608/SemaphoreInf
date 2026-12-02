package appapi

import (
	"context"
	"crypto/subtle"
	"net/http"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type sessionTimingStore interface {
	RecordSessionTiming(context.Context, []appdir.SessionTimingInput) error
	OrgSessionTiming(context.Context, string, string, string, string) (appdir.SessionTimingRecord, error)
}

func (s *Server) sessionTimingOperatorRoute(mux *http.ServeMux, store sessionTimingStore) {
	mux.Handle("POST /v1/operator/session-timing", s.withOrgRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "operator credential required")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 24<<10)
		var body struct {
			Sessions []appdir.SessionTimingInput `json:"sessions"`
		}
		if !decodeOrgBody(r, &body) {
			reply(w, http.StatusBadRequest, nil, "invalid session timing batch")
			return
		}
		err := store.RecordSessionTiming(r.Context(), body.Sessions)
		s.orgReply(w, http.StatusOK, map[string]int{"observations": len(body.Sessions)}, err)
	})))
}

func (s *Server) sessionTimingTenantRoute(mux *http.ServeMux, store sessionTimingStore) {
	mux.HandleFunc("GET /v1/orgs/{org}/apps/{app}/telemetry/sessions/{session}", func(w http.ResponseWriter, r *http.Request) {
		record, err := store.OrgSessionTiming(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.PathValue("session"))
		s.orgReply(w, http.StatusOK, record, err)
	})
}
