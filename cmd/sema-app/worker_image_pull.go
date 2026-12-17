package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"time"
)

// workerImagePullReporter tells the platform how the worker's image prefetch goes (ADR-150),
// so the allocation's start timeline shows the pull beside the weight download. Reports are
// best effort: a failed report never fails the pull.
func workerImagePullReporter(allocation, token string) func(context.Context, string) {
	if token == "" {
		return nil
	}
	return func(ctx context.Context, state string) {
		api, err := artifactPreparationClient("/v1/worker-enrollment/"+url.PathEscape(allocation), token)
		if err != nil {
			slog.Warn("image pull report failed", "state", state, "error", err)
			return
		}
		defer api.http.CloseIdleConnections()
		body, _ := json.Marshal(map[string]string{"state": state})
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := api.request(ctx, http.MethodPost, "/image_pull", body, -1, nil); err != nil {
			slog.Warn("image pull report failed", "state", state, "error", err)
		}
	}
}
