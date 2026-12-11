package appapi

import (
	"context"
	"crypto/subtle"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"net/http"
)

type providerSupplyStore interface {
	ReadProviderSupply(context.Context) ([]appdir.ProviderSupplyDiagnostic, error)
}

func (s *Server) providerSupplyRoute(mux *http.ServeMux, store providerSupplyStore) {
	mux.HandleFunc("GET /v1/operator/provider-supply", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if s.adminToken == "" || subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "operator credential required")
			return
		}
		if r.URL.RawQuery != "" {
			reply(w, http.StatusBadRequest, nil, "no query parameters accepted")
			return
		}
		out, err := store.ReadProviderSupply(r.Context())
		s.orgReply(w, http.StatusOK, out, err)
	})
}
