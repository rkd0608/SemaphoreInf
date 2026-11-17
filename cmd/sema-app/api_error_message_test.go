package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A refused organization request must say why. The API's error is a fixed message; the CLI
// shows it bounded and stripped of control characters, and keeps the exit-code classification.
func TestOrganizationAPIErrorIncludesTheAPIReason(t *testing.T) {
	for name, tc := range map[string]struct {
		body, want, absent string
	}{
		"reason":         {`{"ok":false,"data":null,"error":"image registry must be reachable by workers"}`, "image registry must be reachable by workers", ""},
		"terminal codes": {`{"ok":false,"error":"bad\u001b[31m value\nnext"}`, "bad [31m value next", "\x1b"},
		"not json":       {`<html>oops</html>`, "organization API returned HTTP 400", "html"},
		"long":           {`{"ok":false,"error":"` + strings.Repeat("x", 2000) + `"}`, strings.Repeat("x", 300) + "…", strings.Repeat("x", 301)},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(tc.body))
		}))
		_, err := requestCLIAPI(t.Context(), server.Client(), http.MethodPost, server.URL, "token", nil, "", true)
		server.Close()
		var api cliHTTPError
		if !errors.As(err, &api) || api.status != http.StatusBadRequest {
			t.Fatalf("%s: error lost its HTTP classification: %v", name, err)
		}
		if !strings.Contains(err.Error(), tc.want) || (tc.absent != "" && strings.Contains(err.Error(), tc.absent)) {
			t.Errorf("%s: error %q", name, err)
		}
	}
}
