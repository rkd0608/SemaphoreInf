package appapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/telemetry"
)

// consoleStore is the organization-scoped console reads (ADR-102).
type consoleStore interface {
	ConsoleScope(ctx context.Context, token, org, app string) (string, error)
	ConsoleSummary(ctx context.Context, token, org, app string) (appdir.ConsoleSummary, error)
	ConsoleSessions(ctx context.Context, token, org, app, state, cursor string) (appdir.ConsoleSessionPage, error)
	ConsoleSession(ctx context.Context, token, org, app, session string) (appdir.ConsoleSession, error)
	ConsoleActivity(ctx context.Context, token, org, app string, before int64) (appdir.ConsoleActivityPage, error)
	ConsoleWorkers(ctx context.Context, token, org, app string) ([]appdir.ConsoleWorker, error)
	ConsoleWorker(ctx context.Context, token, org, app, worker string) (appdir.ConsoleWorker, error)
	ConsoleCosts(ctx context.Context, token, org, app, window string) (appdir.ConsoleCost, error)
	ConsoleColdStart(ctx context.Context, token, org, app, window string) (appdir.ConsoleColdStart, error)
	ConsoleCostBudget(ctx context.Context, token, org, app string) (appdir.CostBudget, error)
	SetConsoleCostBudget(ctx context.Context, token, org, app string, limit int64, alertPercent int) (appdir.CostBudget, error)
	StreamEvents(ctx context.Context, org, app string, after appdir.StreamCursor, since time.Duration) (appdir.StreamPage[appdir.ConsoleEvent], error)
}

// SeriesReader serves chart windows from the time-series store.
type SeriesReader interface {
	Series(ctx context.Context, q telemetry.SeriesQuery) (telemetry.Series, error)
}

// EnableConsoleSeries lets /series read the time-series store; without it /series answers 503.
func (s *Server) EnableConsoleSeries(r SeriesReader) { s.series = r }

// consoleQuery accepts only the named parameters, each at most once; app must be a valid name.
func consoleQuery(w http.ResponseWriter, r *http.Request, allowed ...string) (url.Values, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	ok := err == nil
	for key, values := range query {
		known := false
		for _, a := range allowed {
			known = known || key == a
		}
		ok = ok && known && len(values) == 1 && len(values[0]) <= 512
	}
	if app := query.Get("app"); ok && query.Has("app") && !validName(app) {
		ok = false
	}
	if rev := query.Get("revision"); ok && query.Has("revision") && !validRevision(rev) {
		ok = false
	}
	if !ok {
		w.Header().Set("Cache-Control", "no-store")
		reply(w, http.StatusBadRequest, nil, "unknown, repeated or invalid query parameter")
	}
	return query, ok
}

func validRevision(rev string) bool {
	if rev == "" || len(rev) > 80 {
		return false
	}
	for _, c := range rev {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func (s *Server) consoleReadRoutes(mux *http.ServeMux, store consoleStore) {
	mux.HandleFunc("GET /v1/orgs/{org}/summary", func(w http.ResponseWriter, r *http.Request) {
		if q, ok := consoleQuery(w, r, "app"); ok {
			v, err := store.ConsoleSummary(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"))
			s.orgReply(w, http.StatusOK, v, err)
		}
	})
	mux.HandleFunc("GET /v1/orgs/{org}/sessions", func(w http.ResponseWriter, r *http.Request) {
		if q, ok := consoleQuery(w, r, "app", "state", "cursor"); ok {
			v, err := store.ConsoleSessions(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), q.Get("state"), q.Get("cursor"))
			s.orgReply(w, http.StatusOK, v, err)
		}
	})
	mux.HandleFunc("GET /v1/orgs/{org}/sessions/{session}", func(w http.ResponseWriter, r *http.Request) {
		if q, ok := consoleQuery(w, r, "app"); ok {
			v, err := store.ConsoleSession(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), r.PathValue("session"))
			s.orgReply(w, http.StatusOK, v, err)
		}
	})
	mux.HandleFunc("GET /v1/orgs/{org}/workers", func(w http.ResponseWriter, r *http.Request) {
		if q, ok := consoleQuery(w, r, "app"); ok {
			v, err := store.ConsoleWorkers(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"))
			s.orgReply(w, http.StatusOK, map[string]any{"workers": v}, err)
		}
	})
	mux.HandleFunc("GET /v1/orgs/{org}/workers/{worker}", func(w http.ResponseWriter, r *http.Request) {
		if q, ok := consoleQuery(w, r, "app"); ok {
			v, err := store.ConsoleWorker(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), r.PathValue("worker"))
			s.orgReply(w, http.StatusOK, v, err)
		}
	})
	mux.HandleFunc("GET /v1/orgs/{org}/activity", func(w http.ResponseWriter, r *http.Request) {
		q, ok := consoleQuery(w, r, "app", "before")
		if !ok {
			return
		}
		var before int64
		if q.Has("before") {
			var err error
			if before, err = strconv.ParseInt(q.Get("before"), 10, 64); err != nil || before <= 0 {
				s.orgReply(w, 0, nil, appdir.ErrInvalid)
				return
			}
		}
		v, err := store.ConsoleActivity(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), before)
		s.orgReply(w, http.StatusOK, v, err)
	})
	// The live event stream (ADR-103): commit-ordered, resumable with Last-Event-ID.
	mux.HandleFunc("GET /v1/orgs/{org}/events/stream", func(w http.ResponseWriter, r *http.Request) {
		q, ok := consoleQuery(w, r, "app", "cursor", "since")
		if !ok {
			return
		}
		org, token := r.PathValue("org"), bearer(r)
		var scoped string
		authorize := func(ctx context.Context) error {
			var err error
			scoped, err = store.ConsoleScope(ctx, token, org, q.Get("app"))
			return err
		}
		s.serveStream(w, r, authorize, func(ctx context.Context, c appdir.StreamCursor, since time.Duration) ([]streamFrame, appdir.StreamCursor, bool, error) {
			page, err := store.StreamEvents(ctx, org, scoped, c, since)
			if err != nil {
				return nil, c, false, err
			}
			frames := make([]streamFrame, len(page.Rows))
			for i, row := range page.Rows {
				frames[i] = streamFrame{event: streamEventsKind, data: row.Row, cursor: row.Cursor}
			}
			return frames, page.Cursor, page.Gap, nil
		}, nil)
	})
	// Attributed cost and the period budget (ADR-108, P22-A5).
	// Cold start by step (P22-A2/A4): launch milestones from the directory timelines.
	mux.HandleFunc("GET /v1/orgs/{org}/cold-start", func(w http.ResponseWriter, r *http.Request) {
		if q, ok := consoleQuery(w, r, "app", "window"); ok {
			window := q.Get("window")
			if window == "" {
				window = "24h"
			}
			v, err := store.ConsoleColdStart(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), window)
			s.orgReply(w, http.StatusOK, v, err)
		}
	})
	mux.HandleFunc("GET /v1/orgs/{org}/costs", func(w http.ResponseWriter, r *http.Request) {
		if q, ok := consoleQuery(w, r, "app", "window"); ok {
			window := q.Get("window")
			if window == "" {
				window = "24h"
			}
			v, err := store.ConsoleCosts(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), window)
			s.orgReply(w, http.StatusOK, v, err)
		}
	})
	mux.HandleFunc("GET /v1/orgs/{org}/costs/budget", func(w http.ResponseWriter, r *http.Request) {
		if q, ok := consoleQuery(w, r, "app"); ok {
			v, err := store.ConsoleCostBudget(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"))
			s.orgReply(w, http.StatusOK, v, err)
		}
	})
	mux.HandleFunc("PUT /v1/orgs/{org}/costs/budget", func(w http.ResponseWriter, r *http.Request) {
		q, ok := consoleQuery(w, r, "app")
		if !ok {
			return
		}
		var body struct {
			LimitMicros  *int64 `json:"limit_micros"`
			AlertPercent *int   `json:"alert_percent"`
		}
		if !decodeOrgBody(r, &body) || body.LimitMicros == nil || body.AlertPercent == nil {
			reply(w, http.StatusBadRequest, nil, "limit_micros and alert_percent required")
			return
		}
		v, err := store.SetConsoleCostBudget(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), *body.LimitMicros, *body.AlertPercent)
		s.orgReply(w, http.StatusOK, v, err)
	})
	mux.HandleFunc("GET /v1/orgs/{org}/series", func(w http.ResponseWriter, r *http.Request) {
		q, ok := consoleQuery(w, r, "app", "revision", "window")
		if !ok {
			return
		}
		window := q.Get("window")
		if window == "" {
			window = "1h"
		}
		if _, known := telemetry.Windows[window]; !known {
			s.orgReply(w, 0, nil, errors.Join(appdir.ErrInvalid, telemetry.ErrBadWindow))
			return
		}
		// Authorize first: an unauthorized caller learns nothing about the time-series store.
		scoped, err := store.ConsoleScope(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"))
		if err != nil {
			s.orgReply(w, 0, nil, err)
			return
		}
		if s.series == nil {
			w.Header().Set("Cache-Control", "no-store")
			reply(w, http.StatusServiceUnavailable, nil, "time series unavailable")
			return
		}
		series, err := s.series.Series(r.Context(), telemetry.SeriesQuery{Org: r.PathValue("org"), App: scoped, Revision: q.Get("revision"), Window: window})
		if err != nil {
			s.log.Warn("time series read failed", "error", err)
			w.Header().Set("Cache-Control", "no-store")
			reply(w, http.StatusServiceUnavailable, nil, "time series unavailable")
			return
		}
		s.orgReply(w, http.StatusOK, series, nil)
	})
}
