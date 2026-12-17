package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// weightProgressInterval is how often a worker tells the platform how far its weight download
// has come.
var weightProgressInterval = 5 * time.Second

// weightProgressWarnEvery limits failed progress reports to one warning a minute.
var weightProgressWarnEvery = time.Minute

// weightBytes counts the weight bytes this worker has downloaded. One worker process prepares
// one revision, so a process-wide counter is enough.
var weightBytes atomic.Int64

// reportWeightProgress posts the download progress until the returned stop is called, then
// posts it once more. Reports are best effort: a failed report never fails the download.
func (api artifactClient) reportWeightProgress(ctx context.Context, files []appspec.ArtifactFile) (stop func()) {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	weightBytes.Store(0)
	if total <= 0 {
		return func() {}
	}
	var lastWarn time.Time
	post := func(ctx context.Context) {
		done := min(weightBytes.Load(), total)
		body, _ := json.Marshal(map[string]int64{"downloaded_bytes": done, "total_bytes": total})
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := api.request(ctx, http.MethodPost, "/artifacts/progress", body, -1, nil); err != nil {
			// Visible, but at most once a minute: a refused route would otherwise warn every tick.
			if time.Since(lastWarn) >= weightProgressWarnEvery {
				lastWarn = time.Now()
				slog.Warn("weight progress report failed", "downloaded_bytes", done, "total_bytes", total, "error", err)
			}
		}
	}
	finished := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		tick := time.NewTicker(weightProgressInterval)
		defer tick.Stop()
		last := int64(-1)
		for {
			select {
			case <-finished:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
				if n := weightBytes.Load(); n != last {
					last = n
					post(ctx)
				}
			}
		}
	}()
	return func() {
		close(finished)
		<-exited
		post(context.WithoutCancel(ctx))
	}
}
