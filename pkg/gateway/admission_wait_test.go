package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/sessionclient"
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
		"maximum":   {"86400000", "", 24 * time.Hour, false},
		"overflow":  {"18446744073710", "", 0, true},
		"max int":   {"9223372036854775807", "", 0, true},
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

func TestAdmissionOverloadIsATypedRefusal(t *testing.T) {
	for _, err := range []error{appcontrol.ErrOverloaded, fmt.Errorf("%w: internal database detail", appcontrol.ErrOverloaded)} {
		w := httptest.NewRecorder()
		writeAdmissionError(w, err, err.Error())
		if w.Header().Get("Content-Type") != "application/json" || strings.Contains(w.Body.String(), "internal database detail") {
			t.Fatalf("unsafe or untyped overload response: %s", w.Body.String())
		}
		refused := sessionclient.RefusalFrom(w.Result())
		if refused.Status != http.StatusServiceUnavailable || refused.Code != appcontrol.AdmissionOverloaded ||
			refused.RetryAfter != time.Second || refused.SessionID != "" || sessionclient.TransientRefusal(refused) {
			t.Fatalf("incorrectly handled overload: %+v", refused)
		}
	}
}

// A session admitted and then refused (its relay could not be set up) is in the usage export
// as unconnected, so the refusal names it: a client can match the record to its attempt
// (2026-11-18 turn-outage run: two such sessions were unattributed).
func TestRefusalAfterAdmissionNamesTheSession(t *testing.T) {
	w := httptest.NewRecorder()
	id := strings.Repeat("ab", 16)
	err := &appcontrol.AdmittedRefusal{SessionID: id, Err: appcontrol.ErrRelayUnavailable}
	writeAdmissionError(w, err, publicAdmissionError(err))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Semaphore-Session-ID") != id {
		t.Fatalf("status %d session header %q", w.Code, w.Header().Get("X-Semaphore-Session-ID"))
	}
	var body struct {
		OK         bool   `json:"ok"`
		Error      string `json:"error"`
		SessionID  string `json:"session_id"`
		RetryAfter int    `json:"retry_after_seconds"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.OK || body.SessionID != id ||
		body.Error != appcontrol.ErrRelayUnavailable.Error() || body.RetryAfter != 0 {
		t.Fatalf("refusal body %s %v", w.Body.String(), err)
	}
}
