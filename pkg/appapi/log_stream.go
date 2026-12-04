package appapi

import (
	"context"
	"net/http"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// logStreamStore follows an app's output (ADR-103, P22-A6).
type logStreamStore interface {
	LogStreamScope(ctx context.Context, token, org, app string) (string, error)
	StreamLogs(ctx context.Context, org, app string, after appdir.StreamCursor, since time.Duration) (appdir.StreamPage[appdir.LogBatchView], error)
}

func (s *Server) logStreamRoutes(mux *http.ServeMux, store logStreamStore) {
	mux.HandleFunc("GET /v1/orgs/{org}/apps/{app}/logs/stream", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := consoleQuery(w, r, "cursor", "since"); !ok {
			return
		}
		org, app, token := r.PathValue("org"), r.PathValue("app"), bearer(r)
		if !validName(app) {
			s.orgReply(w, 0, nil, appdir.ErrNotFound)
			return
		}
		var scoped string
		authorize := func(ctx context.Context) error {
			var err error
			scoped, err = store.LogStreamScope(ctx, token, org, app)
			return err
		}
		s.serveStream(w, r, authorize, func(ctx context.Context, c appdir.StreamCursor, since time.Duration) ([]streamFrame, appdir.StreamCursor, bool, error) {
			page, err := store.StreamLogs(ctx, org, scoped, c, since)
			if err != nil {
				return nil, c, false, err
			}
			frames := make([]streamFrame, len(page.Rows))
			for i, row := range page.Rows {
				frames[i] = streamFrame{event: streamLogsKind, data: row.Row, cursor: row.Cursor}
			}
			return frames, page.Cursor, page.Gap, nil
		}, nil)
	})
}
