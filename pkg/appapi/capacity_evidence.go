package appapi

import (
	"context"
	"crypto/subtle"
	"net/http"
	"net/url"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type capacityEvidenceStore interface {
	ReadCapacityEvidence(context.Context, string, string, time.Time, time.Time) (appdir.CapacityEvidence, error)
}

func (s *Server) capacityEvidenceRoute(mux *http.ServeMux, store capacityEvidenceStore) {
	mux.HandleFunc("GET /v1/operator/orgs/{org}/apps/{app}/capacity-evidence", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "operator credential required")
			return
		}
		q, queryErr := url.ParseQuery(r.URL.RawQuery)
		from, e1 := time.Parse(time.RFC3339Nano, q.Get("from"))
		to, e2 := time.Parse(time.RFC3339Nano, q.Get("to"))
		if queryErr != nil || e1 != nil || e2 != nil || len(q) != 2 || len(q["from"]) != 1 || len(q["to"]) != 1 {
			reply(w, http.StatusBadRequest, nil, "one from and to timestamp required")
			return
		}
		out, err := store.ReadCapacityEvidence(r.Context(), r.PathValue("org"), r.PathValue("app"), from, to)
		s.orgReply(w, http.StatusOK, out, err)
	})
}
