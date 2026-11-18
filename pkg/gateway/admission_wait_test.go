package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// ADR-090: the client states its own admission deadline; the platform parameter never reaches
// the black-box app; a capacity refusal says why and when to retry.
func TestClientMaxWaitFromHeaderOrQuery(t *testing.T) {
	for name, tc := range map[string]struct {
		header, query string
		want          time.Duration
		bad           bool
	}{
		"none":      {"", "", 0, false},
		"header":    {"1500", "", 1500 * time.Millisecond, false},
		"query":     {"", "sema_max_wait_ms=250", 250 * time.Millisecond, false},
		"both":      {"1", "sema_max_wait_ms=2", 0, true},
		"zero":      {"0", "", 0, true},
		"negative":  {"-5", "", 0, true},
		"not a num": {"soon", "", 0, true},
		"too long":  {"86400001", "", 0, true},
	} {
		r := httptest.NewRequest(http.MethodGet, "/v1/apps/echo/sessions?"+tc.query, nil)
		if tc.header != "" {
			r.Header.Set("Sema-Max-Wait-Ms", tc.header)
		}
		got, err := clientMaxWait(r)
		if (err != nil) != tc.bad || got != tc.want {
			t.Errorf("%s: %v %v, want %v bad=%v", name, got, err, tc.want, tc.bad)
		}
	}
}

func TestPlatformQueryIsNotForwardedToTheApp(t *testing.T) {
	for raw, want := range map[string]string{
		"":                                    "",
		"room=7":                              "room=7",
		"sema_max_wait_ms=900":                "",
		"room=7&sema_max_wait_ms=900&lang=en": "room=7&lang=en",
		"sema%5Fmax%5Fwait%5Fms=900&x=1":      "x=1",
		"sema_max_wait_msx=1":                 "sema_max_wait_msx=1",
	} {
		if got := withoutPlatformQuery(raw); got != want {
			t.Errorf("withoutPlatformQuery(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestCapacityRefusalSaysWhyAndWhen(t *testing.T) {
	w := httptest.NewRecorder()
	refusal := &appcontrol.CapacityRefusal{Code: appcontrol.CapacityBusy, RetryAfter: 4200 * time.Millisecond}
	writeAdmissionError(w, refusal, refusal.Error())
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "5" {
		t.Fatalf("status %d Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	var body struct {
		OK         bool   `json:"ok"`
		Code       string `json:"code"`
		RetryAfter int    `json:"retry_after_seconds"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.OK || body.Code != appcontrol.CapacityBusy || body.RetryAfter != 5 {
		t.Fatalf("refusal body %s %v", w.Body.String(), err)
	}
	plain := httptest.NewRecorder()
	writeAdmissionError(plain, appcontrol.ErrCapacity, "capacity")
	if plain.Code != http.StatusServiceUnavailable || plain.Header().Get("Retry-After") != "1" {
		t.Fatalf("plain capacity error %d %q", plain.Code, plain.Header().Get("Retry-After"))
	}
}
