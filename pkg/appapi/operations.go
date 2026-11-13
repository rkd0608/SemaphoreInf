package appapi

import (
	"net/http"
	"net/url"
)

func (s *Server) organizationOperationsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/orgs/{org}/apps", func(w http.ResponseWriter, r *http.Request) {
		_, after, ok := operationsQuery(w, r, false)
		if !ok {
			return
		}
		page, err := s.orgs.OrgApps(r.Context(), bearer(r), r.PathValue("org"), after)
		s.orgReply(w, http.StatusOK, page, err)
	})
	mux.HandleFunc("GET /v1/orgs/{org}/apps/{app}/logs", func(w http.ResponseWriter, r *http.Request) {
		logs, err := s.orgs.OrgAppLogs(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"))
		s.orgReply(w, http.StatusOK, logs, err)
	})
	mux.HandleFunc("GET /v1/orgs/{org}/usage", func(w http.ResponseWriter, r *http.Request) {
		app, after, ok := operationsQuery(w, r, true)
		if !ok {
			return
		}
		page, err := s.orgs.OrgUsage(r.Context(), bearer(r), r.PathValue("org"), app, after)
		s.orgReply(w, http.StatusOK, page, err)
	})
	mux.HandleFunc("GET /v1/orgs/{org}/usage/report", func(w http.ResponseWriter, r *http.Request) {
		s.orgUsageReport(w, r, false)
	})
	mux.HandleFunc("GET /v1/orgs/{org}/usage/report.csv", func(w http.ResponseWriter, r *http.Request) {
		s.orgUsageReport(w, r, true)
	})
}

func operationsQuery(w http.ResponseWriter, r *http.Request, allowApp bool) (app, after string, ok bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	app, after = query.Get("app"), query.Get("after")
	if err == nil && len(query) <= 1 &&
		(len(query) == 0 || (len(query["after"]) == 1 && validName(after)) ||
			(allowApp && len(query["app"]) == 1 && validName(app))) {
		return app, after, true
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, http.StatusBadRequest, nil, "use one valid after cursor or supported app filter")
	return "", "", false
}
