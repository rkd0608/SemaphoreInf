package crusoeprov

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }
func fixture(context.Context) (Credentials, error) {
	return Credentials{"fixture", base64.RawURLEncoding.EncodeToString([]byte("fixture-secret"))}, nil
}
func TestSignedRequestCanonicalizesQuery(t *testing.T) {
	c, _ := NewClient(fixture, transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.cloud.crusoe.ai/v1/capacities?location=us-east1-a&product_name=h100.1x" {
			t.Fatal(r.URL)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer 1.0:fixture:uBmHacUFzgnmMp4kKVG-exfPFsCgqUStZFwRSznQjcE" {
			t.Fatal("signature differs from independent fixture")
		}
		if r.Header.Get("X-Crusoe-Timestamp") != "2026-12-11T00:00:00Z" {
			t.Fatal("timestamp")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"items":[]}`))}, nil
	}))
	c.now = func() time.Time { return time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) }
	var out map[string]any
	if err := c.Call(t.Context(), "GET", "/v1/capacities", url.Values{"product_name": {"h100.1x"}, "location": {"us-east1-a"}}, nil, &out); err != nil {
		t.Fatal(err)
	}
}
func TestResponseBoundsAndErrorsDoNotExposeProviderBodies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		length int64
	}{{"denied", 403, "private provider message", 24}, {"unknown_length", 200, strings.Repeat("x", maxResponse+1), -1}, {"known_length", 200, "", maxResponse + 1}, {"malformed", 200, "not JSON", 8}, {"redirect", 302, "private redirect", 16}} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c, _ := NewClient(fixture, transport(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: tc.status, ContentLength: tc.length, Body: io.NopCloser(strings.NewReader(tc.body)), Header: http.Header{"Location": {"https://other.invalid"}}}, nil
			}))
			var out any
			err := c.Call(t.Context(), "GET", "/v1/capacities", nil, nil, &out)
			if err == nil || strings.Contains(err.Error(), "private") || calls != 1 {
				t.Fatalf("refusal not safe: %v", err)
			}
			if tc.status == 403 {
				var api *APIError
				if !errors.As(err, &api) || api.Status != 403 {
					t.Fatal(err)
				}
			}
		})
	}
}
func TestInvalidRequestsRefuseBeforeCredentialsOrNetwork(t *testing.T) {
	calls := 0
	c, _ := NewClient(func(context.Context) (Credentials, error) {
		calls++
		return Credentials{}, errors.New("private secret error")
	}, nil)
	for _, path := range []string{"https://evil.invalid", "/v1/../other", "/v1/x?key=value", "/v1/%2e%2e/x"} {
		if c.Call(t.Context(), "GET", path, nil, nil, nil) == nil {
			t.Fatal(path)
		}
	}
	if calls != 0 {
		t.Fatal("invalid input touched credentials")
	}
	err := c.Call(t.Context(), "GET", "/v1/capacities", nil, nil, nil)
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
	if _, err := signature(Credentials{"bad\nheader", "x"}, "/v1/x", "", "GET", "now"); err == nil {
		t.Fatal("invalid header allowed")
	}
}
