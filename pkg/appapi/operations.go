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
	// App output is untrusted and opt-in (ADR-067): off until a deploy:write actor sets a
	// retention of 1-720 hours; 0 turns it off and deletes what was stored.
	mux.HandleFunc("GET /v1/orgs/{org}/apps/{app}/app-output", func(w http.ResponseWriter, r *http.Request) {
		setting, err := s.orgs.OrgAppOutput(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"))
		s.orgReply(w, http.StatusOK, setting, err)
	})
	mux.HandleFunc("PUT /v1/orgs/{org}/apps/{app}/app-output", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RetentionHours *int `json:"retention_hours"`
		}
		if !decodeOrgBody(r, &body) || body.RetentionHours == nil {
			reply(w, http.StatusBadRequest, nil, "retention_hours (0-720) required")
			return
		}
		setting, err := s.orgs.SetOrgAppOutput(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), *body.RetentionHours)
		s.orgReply(w, http.StatusOK, setting, err)
	})
	// Diagnostics (OPS-03): platform events and failure reports, as JSON or ?format=text.
	mux.HandleFunc("GET /v1/orgs/{org}/apps/{app}/diagnostics", func(w http.ResponseWriter, r *http.Request) {
		format := r.URL.Query().Get("format")
		if (format != "" && format != "text") || len(r.URL.Query()) > 1 {
			w.Header().Set("Cache-Control", "no-store")
			reply(w, http.StatusBadRequest, nil, "format must be text or omitted")
			return
		}
		view, err := s.orgs.OrgAppDiagnostics(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"))
		if err != nil || format == "" {
			s.orgReply(w, http.StatusOK, view, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write([]byte(view.Text()))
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
