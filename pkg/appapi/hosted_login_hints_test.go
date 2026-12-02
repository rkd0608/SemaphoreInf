package appapi

import (
	"net/url"
	"testing"

	"golang.org/x/oauth2"
)

func hintIdentity(connections map[string]string) *hostedIdentity {
	return &hostedIdentity{
		connections: connections,
		oauth: oauth2.Config{
			ClientID: "client", RedirectURL: "https://semafore.app/v1/auth/callback",
			Endpoint: oauth2.Endpoint{AuthURL: "https://auth.semafore.app/authorize"},
		},
	}
}

func TestLoginHints(t *testing.T) {
	h := hintIdentity(map[string]string{"google": "google-oauth2", "github": "github", "email": "email"})
	tests := []struct {
		name  string
		query string
		want  map[string]string
		gone  []string
		err   bool
	}{
		{name: "plain sign-in adds nothing", query: "", gone: []string{"connection", "screen_hint", "login_hint"}},
		{name: "provider maps to its connection", query: "provider=github", want: map[string]string{"connection": "github"}},
		{name: "google uses the configured connection name", query: "provider=google", want: map[string]string{"connection": "google-oauth2"}},
		{name: "sign-up asks for the sign-up screen", query: "intent=signup", want: map[string]string{"screen_hint": "signup"}},
		{name: "sign-in intent adds nothing", query: "intent=login", gone: []string{"screen_hint"}},
		{name: "email code carries the address", query: "provider=email&login_hint=Ada%40Example.test", want: map[string]string{"connection": "email", "login_hint": "ada@example.test"}},
		{name: "unknown provider is refused", query: "provider=okta", err: true},
		{name: "repeated provider is refused", query: "provider=github&provider=google", err: true},
		{name: "unknown intent is refused", query: "intent=admin", err: true},
		{name: "invalid email hint is refused", query: "provider=email&login_hint=not-an-email", err: true},
		{name: "email hint without the email provider is refused", query: "provider=github&login_hint=a%40b.test", err: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q, err := url.ParseQuery(tt.query)
			if err != nil {
				t.Fatal(err)
			}
			opts, err := h.loginHints(q)
			if tt.err {
				if err == nil {
					t.Fatalf("loginHints(%q) accepted, want refusal", tt.query)
				}
				return
			}
			if err != nil {
				t.Fatalf("loginHints(%q): %v", tt.query, err)
			}
			u, err := url.Parse(h.oauth.AuthCodeURL("state", opts...))
			if err != nil {
				t.Fatal(err)
			}
			got := u.Query()
			for k, v := range tt.want {
				if got.Get(k) != v {
					t.Errorf("%s = %q, want %q", k, got.Get(k), v)
				}
			}
			for _, k := range tt.gone {
				if got.Has(k) {
					t.Errorf("%s present, want absent", k)
				}
			}
		})
	}
}

func TestLoginHintsWithoutConnections(t *testing.T) {
	q := url.Values{"provider": {"github"}}
	if _, err := hintIdentity(nil).loginHints(q); err == nil {
		t.Fatal("provider accepted with no connections configured")
	}
}

func TestValidConnections(t *testing.T) {
	tests := []struct {
		name string
		in   map[string]string
		ok   bool
	}{
		{"none", nil, true},
		{"auth0 defaults", map[string]string{"google": "google-oauth2", "github": "github", "email": "email", "sso": "northwind-saml"}, true},
		{"key with capitals", map[string]string{"Google": "google-oauth2"}, false},
		{"empty connection", map[string]string{"google": ""}, false},
		{"connection with space", map[string]string{"google": "google oauth"}, false},
		{"too many", func() map[string]string {
			m := map[string]string{}
			for _, k := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} {
				m[k] = k
			}
			return m
		}(), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := validConnections(tt.in); got != tt.ok {
				t.Fatalf("validConnections = %v, want %v", got, tt.ok)
			}
		})
	}
}

func TestLoginProviders(t *testing.T) {
	h := hintIdentity(map[string]string{"github": "github", "email": "email", "google": "google-oauth2"})
	got := h.loginProviders()
	want := []string{"email", "github", "google"}
	if len(got.Providers) != len(want) {
		t.Fatalf("providers = %v, want %v", got.Providers, want)
	}
	for i := range want {
		if got.Providers[i] != want[i] {
			t.Fatalf("providers = %v, want %v", got.Providers, want)
		}
	}
	if !got.Signup {
		t.Fatal("signup should be offered by the hosted provider")
	}
}
