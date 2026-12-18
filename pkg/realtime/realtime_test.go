package realtime

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestParseModelRef(t *testing.T) {
	tests := []struct {
		raw  string
		want ModelRef
		ok   bool
	}{
		{"qwen/qwen3-omni", ModelRef{Raw: "qwen/qwen3-omni", Kind: RefCatalog, Owner: "qwen", Name: "qwen3-omni"}, true},
		{"qwen/qwen3-omni@2026-12-17", ModelRef{Raw: "qwen/qwen3-omni@2026-12-17", Kind: RefCatalog, Owner: "qwen", Name: "qwen3-omni", Revision: "2026-12-17"}, true},
		{"nvidia/personaplex-7b-v1.0", ModelRef{Raw: "nvidia/personaplex-7b-v1.0", Kind: RefCatalog, Owner: "nvidia", Name: "personaplex-7b-v1.0"}, true},
		{"my-voice-app", ModelRef{Raw: "my-voice-app", Kind: RefApp, App: "my-voice-app"}, true},
		{"a", ModelRef{Raw: "a", Kind: RefApp, App: "a"}, true},
		{"", ModelRef{}, false},
		{"Qwen/qwen3-omni", ModelRef{}, false},
		{"qwen/Qwen3", ModelRef{}, false},
		{"qwen/", ModelRef{}, false},
		{"/qwen3", ModelRef{}, false},
		{"-qwen/x", ModelRef{}, false},
		{"qwen/.x", ModelRef{}, false},
		{"qwen/x/y", ModelRef{}, false},
		{"qwen/x@2026-13-01", ModelRef{}, false},
		{"qwen/x@2026-1-01", ModelRef{}, false},
		{"qwen/x@", ModelRef{}, false},
		{"qwen/x@2026-12-17@2026-12-18", ModelRef{}, false},
		{"app-", ModelRef{}, false},
		{"tts.model", ModelRef{}, false},
		{strings.Repeat("a", 40) + "/x", ModelRef{}, false},
		{"q/" + strings.Repeat("n", 65), ModelRef{}, false},
		{strings.Repeat("a", 64), ModelRef{}, false},
		{"a b", ModelRef{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			got, err := ParseModelRef(tt.raw)
			if !tt.ok {
				if !errors.Is(err, ErrInvalidModel) {
					t.Fatalf("ParseModelRef(%q) error = %v, want invalid_model", tt.raw, err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("ParseModelRef(%q) = %+v, %v; want %+v", tt.raw, got, err, tt.want)
			}
		})
	}
}

func TestModelRefAlias(t *testing.T) {
	ref, _ := ParseModelRef("qwen/qwen3-omni@2026-12-17")
	if ref.Alias() != "qwen/qwen3-omni" || !ref.Pinned() {
		t.Fatalf("alias %q pinned %v", ref.Alias(), ref.Pinned())
	}
	app, _ := ParseModelRef("voice")
	if app.Alias() != "voice" || app.Pinned() {
		t.Fatalf("app alias %q pinned %v", app.Alias(), app.Pinned())
	}
}

func TestErrorIsMatchesByCode(t *testing.T) {
	err := fmt.Errorf("resolve: %w", ErrModelRetired.With("use qwen/qwen3-omni@2027-01-01", "model"))
	if !errors.Is(err, ErrModelRetired) || errors.Is(err, ErrModelNotFound) {
		t.Fatal("errors.Is must match by code only")
	}
	var typed *Error
	if !errors.As(err, &typed) || typed.Status != http.StatusGone || typed.Message == ErrModelRetired.Message {
		t.Fatalf("typed = %+v", typed)
	}
	if ErrModelRetired.Message != "" {
		t.Fatal("With must not mutate the sentinel")
	}
}

func TestErrorTypes(t *testing.T) {
	for _, tt := range []struct {
		err  *Error
		want string
	}{
		{ErrInvalidModel, "invalid_request_error"},
		{ErrModelNotFound, "invalid_request_error"},
		{ErrInvalidAPIKey, "authentication_error"},
		{ErrInsufficientCredit, "permission_error"},
		{ErrNotLicensedForAPI, "permission_error"},
		{ErrConcurrencyLimit, "rate_limit_error"},
		{ErrCapacityBusy, "server_error"},
	} {
		if got := tt.err.Type(); got != tt.want {
			t.Errorf("%s type = %q, want %q", tt.err.Code, got, tt.want)
		}
	}
}

func TestClaimsRoundTrip(t *testing.T) {
	ends := time.Date(2026, 12, 17, 21, 10, 0, 0, time.UTC)
	in := Claims{
		SessionID: strings.Repeat("a", 32), ModelRef: "qwen/qwen3-omni", ResolvedModel: "qwen/qwen3-omni@2026-12-17",
		Credential: CredentialGrant, Purpose: PurposeAPI, EndUserID: "user-1", Transport: TransportWebSocket,
		Limits:  Limits{MaxSessionSeconds: 600, IdleTimeoutSeconds: 120, FirstEventTimeoutSeconds: 10, EndsAt: ends},
		Preset:  json.RawMessage(`{"instructions":"hi"}`),
		Locked:  []string{"model", "instructions"},
		Billing: Billing{Metered: true},
	}
	value, err := EncodeClaims(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(value, "=+/") {
		t.Fatalf("claims must be base64url without padding: %q", value)
	}
	out, err := DecodeClaims(value)
	if err != nil {
		t.Fatal(err)
	}
	if out.V != ClaimsVersion || out.SessionID != in.SessionID || !out.Limits.EndsAt.Equal(ends) || string(out.Preset) != string(in.Preset) || len(out.Locked) != 2 {
		t.Fatalf("round trip = %+v", out)
	}
}

func TestClaimsEmptyPresetAndLocked(t *testing.T) {
	value, err := EncodeClaims(Claims{SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := DecodeClaims(value)
	if string(out.Preset) != "{}" || out.Locked == nil || len(out.Locked) != 0 {
		t.Fatalf("empty preset/locked = %s %v", out.Preset, out.Locked)
	}
}

func TestClaimsTooLarge(t *testing.T) {
	big, _ := json.Marshal(map[string]string{"instructions": strings.Repeat("x", MaxClaimsHeaderBytes)})
	if _, err := EncodeClaims(Claims{Preset: big}); !errors.Is(err, ErrClaimsTooLarge) {
		t.Fatalf("err = %v, want too large", err)
	}
}

func TestNewControlToken(t *testing.T) {
	a, err := NewControlToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewControlToken()
	if len(a) != 64 || a == b {
		t.Fatalf("tokens %q %q", a, b)
	}
}

func TestControlMessageShape(t *testing.T) {
	deadline := time.Date(2026, 12, 17, 20, 52, 0, 0, time.UTC)
	left := int64(120000)
	data, err := json.Marshal(ControlMessage{V: 1, MessageID: "c_1", SessionID: "s", Type: ControlGoingAway, Reason: ReasonDrain, Deadline: &deadline, TimeLeftMS: &left})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"v":1,"message_id":"c_1","session_id":"s","type":"going_away","reason":"drain","deadline":"2026-12-17T20:52:00Z","time_left_ms":120000}`
	if string(data) != want {
		t.Fatalf("got %s", data)
	}
}

func TestSimulateClaimRoundTripAndOmittedWhenEmpty(t *testing.T) {
	plain, err := EncodeClaims(Claims{SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if decoded, _ := base64.RawURLEncoding.DecodeString(plain); strings.Contains(string(decoded), "simulate") {
		t.Fatalf("simulate sent on a live session: %s", decoded)
	}
	header, err := EncodeClaims(Claims{SessionID: "s", Simulate: json.RawMessage(`{"outcome":"model_error","after_s":3}`)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeClaims(header)
	if err != nil || string(got.Simulate) != `{"outcome":"model_error","after_s":3}` {
		t.Fatalf("simulate %s %v", got.Simulate, err)
	}
}

func TestStartRefusalsAreTyped(t *testing.T) {
	if !errors.Is(ErrStartLimitReached.With("x", "model"), ErrStartLimitReached) || ErrStartLimitReached.Type() != "rate_limit_error" {
		t.Fatal("start_limit_reached")
	}
	if ErrStartUnavailable.Status != 503 {
		t.Fatal("start_unavailable")
	}
}

func TestLicenceClassAPIOpen(t *testing.T) {
	open := map[LicenceClass]bool{
		LicenceCommercial:           true,
		LicenceCommercialConditions: true,
		LicenceNeedsAgreement:       false,
		LicenceNonCommercial:        false,
		LicenceNeedsReview:          false,
		"":                          false,
	}
	for class, want := range open {
		if got := class.APIOpen(); got != want {
			t.Errorf("%q.APIOpen() = %v, want %v", class, got, want)
		}
	}
}
