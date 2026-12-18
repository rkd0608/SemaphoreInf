package appapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// The console's funnel ingestion (Plan 39 R5b): POST /v1/orgs/{org}/funnel {event, model?} from
// a signed-in user's browser. Off unless EnableConsoleFunnel ran (SEMA_CONSOLE_FUNNEL=1).

type funnelStore interface {
	RecordFunnelEvent(ctx context.Context, token, org string, in appdir.FunnelEventInput) (bool, error)
}

var _ funnelStore = (*appdir.Store)(nil)

// EnableConsoleFunnel serves the funnel route. Organizations must be enabled.
func (s *Server) EnableConsoleFunnel() error {
	store, ok := s.store.(funnelStore)
	if !ok || s.orgs == nil {
		return errors.New("appapi: the console funnel needs organizations and the event outbox")
	}
	s.funnel = store
	return nil
}

func (s *Server) consoleFunnelRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/orgs/{org}/funnel", func(w http.ResponseWriter, r *http.Request) {
		var in appdir.FunnelEventInput
		if !decodeOrgBody(r, &in) {
			reply(w, http.StatusBadRequest, nil, "body must be {event, model?}")
			return
		}
		recorded, err := s.funnel.RecordFunnelEvent(r.Context(), bearer(r), r.PathValue("org"), in)
		if errors.Is(err, appdir.ErrFunnelInvalid) {
			w.Header().Set("Cache-Control", "no-store")
			reply(w, http.StatusBadRequest, nil, "unknown funnel event or malformed model")
			return
		}
		s.orgReply(w, http.StatusAccepted, map[string]bool{"recorded": recorded}, err)
	})
}
