package appapi

import (
	"context"
	"net/http"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// logStreamStore follows an app's output (ADR-103, P22-A6).
type logStreamStore interface {
	LogStreamScope(ctx context.Context, token, org, app string) (string, bool, error)
	StreamLogs(ctx context.Context, org, app string, after appdir.StreamCursor, since time.Duration) (appdir.StreamPage[appdir.LogBatchView], error)
}

// logStreamNotice tells a follower that the app's output collection is off.
type logStreamNotice struct {
	Output string `json:"output"`
	Hint   string `json:"hint"`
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
		var enabled bool
		authorize := func(ctx context.Context) error {
			var err error
			scoped, enabled, err = store.LogStreamScope(ctx, token, org, app)
			return err
		}
		opening := func() []streamFrame {
			if enabled {
				return nil
			}
			return []streamFrame{{event: "notice", data: logStreamNotice{
				Output: "off", Hint: "app output collection is off; turn it on with app output --retention-hours",
			}}}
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
		}, opening)
	})
}
