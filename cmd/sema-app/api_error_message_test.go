package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

type diagnosticTransport func(*http.Request) (*http.Response, error)

func (transport diagnosticTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestOrganizationAPIFailureDiagnosticContainsOnlySafeFields(t *testing.T) {
	t.Setenv("SEMA_API_DIAGNOSTICS", "1")
	log, err := os.CreateTemp(t.TempDir(), "api-diagnostic")
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	stderr := os.Stderr
	os.Stderr = log
	defer func() { os.Stderr = stderr }()
	requestID := "req_" + strings.Repeat("A", 26)
	for _, tc := range []struct {
		err   error
		class string
	}{
		{&net.DNSError{Err: "private-cause", Name: "internal-name"}, "dns"},
		{&net.OpError{Op: "dial", Err: errors.New("private-cause")}, "connect"},
		{&tls.CertificateVerificationError{Err: errors.New("private-cause")}, "tls"},
		{context.DeadlineExceeded, "deadline"},
		{io.EOF, "transport"},
		{nil, "http"},
	} {
		client := &http.Client{Transport: diagnosticTransport(func(*http.Request) (*http.Response, error) {
			if tc.err != nil {
				return nil, tc.err
			}
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     http.Header{"X-Request-Id": []string{requestID}},
				Body:       io.NopCloser(strings.NewReader("private-cause")),
			}, nil
		})}
		_, err := requestCLIAPI(t.Context(), client, http.MethodGet,
			"https://private-host/private-path", "private-token", nil, "", true)
		if tc.err != nil && !errors.Is(err, errAPIUnreachable) {
			t.Fatalf("safe error changed: %v", err)
		}
	}
	if _, err := log.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private-") || strings.Contains(string(data), "internal-name") {
		t.Fatal("diagnostic contained a private request value")
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	classes := []string{"dns", "connect", "tls", "deadline", "transport", "http"}
	if len(lines) != len(classes) {
		t.Fatalf("unexpected diagnostic count: %s", data)
	}
	for i, line := range lines {
		var event map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "sema-api-diagnostic ")), &event); err != nil {
			t.Fatal(err)
		}
		if event["class"] != classes[i] || event["event_id"] == "" || event["method"] != "GET" {
			t.Fatalf("unexpected event: %v", event)
		}
		if classes[i] == "http" && (event["status"] != float64(http.StatusForbidden) || event["request_id"] != requestID) {
			t.Fatalf("HTTP correlation missing: %v", event)
		}
	}
}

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
