package appapi

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOrganizationRequestLogUsesTheServerRequestID(t *testing.T) {
	var output bytes.Buffer
	server := &Server{log: slog.New(slog.NewJSONHandler(&output, nil))}
	mux := http.NewServeMux()
	mux.Handle("POST /v1/orgs/{org}/probe", server.withOrgRequestID(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusForbidden)
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Fatal(err)
			}
		},
	)))
	req := httptest.NewRequest(http.MethodPost, "/v1/orgs/hidden-org/probe?query=hidden-query", strings.NewReader("hidden-body"))
	req.Header.Set("Authorization", "Bearer hidden-token")
	req.Header.Set("X-Request-ID", "forged-id")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, req)
	var event struct {
		RequestID string `json:"request_id"`
		Route     string `json:"route"`
		Status    int    `json:"status"`
	}
	if err := json.Unmarshal(output.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(event.RequestID, "req_") || event.RequestID != response.Header().Get("X-Request-ID") ||
		event.Status != http.StatusForbidden || event.Route != "POST /v1/orgs/{org}/probe" {
		t.Fatalf("unexpected request record: %+v", event)
	}
	if strings.Contains(output.String(), "hidden-") || strings.Contains(output.String(), "forged-id") {
		t.Fatal("request log contained private request input")
	}
}
