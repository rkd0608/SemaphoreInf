package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// A refused progress report (the Nebius edge answered an unlisted route with a plain 404) is
// logged at WARN, once per interval, instead of vanishing at DEBUG.
func TestRefusedWeightProgressWarnsRateLimited(t *testing.T) {
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer server.Close()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(previous)
	interval, warnEvery := weightProgressInterval, weightProgressWarnEvery
	weightProgressInterval, weightProgressWarnEvery = 5*time.Millisecond, time.Hour
	defer func() { weightProgressInterval, weightProgressWarnEvery = interval, warnEvery }()

	api := artifactClient{http: server.Client(), base: server.URL, token: "aw_fixture"}
	stop := api.reportWeightProgress(context.Background(), []appspec.ArtifactFile{{Path: "w", Size: 100}})
	for i := 0; posts.Load() < 3 && i < 200; i++ {
		weightBytes.Add(1)
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	if posts.Load() < 3 {
		t.Fatalf("only %d progress posts", posts.Load())
	}
	out := logs.String()
	if n := strings.Count(out, "weight progress report failed"); n != 1 || !strings.Contains(out, "level=WARN") || !strings.Contains(out, "404") {
		t.Fatalf("want one WARN naming the 404, got %d:\n%s", n, out)
	}
}
