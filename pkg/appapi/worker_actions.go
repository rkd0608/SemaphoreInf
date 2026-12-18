package appapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// workerActionStore is the organization-authorized drain and replace surface (P22-C1).
type workerActionStore interface {
	DrainOrgWorker(context.Context, string, string, string, string) (appdir.WorkerRelease, error)
	ReplaceOrgWorker(context.Context, string, string, string, string, bool) (appdir.WorkerReplacement, error)
	OrgWorkerReplacement(context.Context, string, string, string, string) (appdir.WorkerReplacement, error)
}

func (s *Server) workerActionRoutes(mux *http.ServeMux, store workerActionStore) {
	mux.HandleFunc("POST /v1/orgs/{org}/workers/{worker}/drain", func(w http.ResponseWriter, r *http.Request) {
		q, ok := consoleQuery(w, r, "app")
		if !ok {
			return
		}
		id := r.PathValue("worker")
		receipt, err := store.DrainOrgWorker(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), id)
		if err == nil {
			w.Header().Set("Location", "/v1/orgs/"+url.PathEscape(r.PathValue("org"))+"/workers/"+url.PathEscape(id))
		}
		s.orgReply(w, http.StatusAccepted, receipt, err)
	})
	mux.HandleFunc("POST /v1/orgs/{org}/workers/{worker}/replace", func(w http.ResponseWriter, r *http.Request) {
		q, ok := consoleQuery(w, r, "app", "allow_gap")
		if !ok {
			return
		}
		allowGap := q.Get("allow_gap")
		if allowGap != "" && allowGap != "true" && allowGap != "false" {
			reply(w, http.StatusBadRequest, nil, "allow_gap must be true or false")
			return
		}
		replacement, err := store.ReplaceOrgWorker(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), r.PathValue("worker"), allowGap == "true")
		if errors.Is(err, appdir.ErrReplaceGapUnconfirmed) {
			replyCode(w, codeReplaceGap, nil, "scaling.max_replicas leaves no room for a second worker, so replacing drains this worker first: confirm the gap with allow_gap=true")
			return
		}
		s.orgReply(w, http.StatusAccepted, replacement, err)
	})
	mux.HandleFunc("GET /v1/orgs/{org}/workers/{worker}/replacement", func(w http.ResponseWriter, r *http.Request) {
		q, ok := consoleQuery(w, r, "app")
		if !ok {
			return
		}
		replacement, err := store.OrgWorkerReplacement(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), r.PathValue("worker"))
		s.orgReply(w, http.StatusOK, replacement, err)
	})
}
