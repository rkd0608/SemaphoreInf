package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWorkerImagePullReporterPostsTheStateWithTheWorkerToken(t *testing.T) {
	var got []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/worker-enrollment/worker-1/image_pull" || r.Header.Get("Authorization") != "Bearer aw_fixture" {
			t.Errorf("unexpected request %s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		var body struct{ State string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		got = append(got, body.State)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer server.Close()
	t.Setenv("SEMA_API_URL", server.URL)
	report := workerImagePullReporter("worker-1", "aw_fixture")
	report(t.Context(), "started")
	report(t.Context(), "pulled")
	if len(got) != 2 || got[0] != "started" || got[1] != "pulled" {
		t.Fatalf("reported %v", got)
	}
	if workerImagePullReporter("worker-1", "") != nil {
		t.Fatal("a worker without a token reports")
	}
	// A failing platform never fails the pull: the report only logs.
	server.Close()
	report(t.Context(), "failed")
}
