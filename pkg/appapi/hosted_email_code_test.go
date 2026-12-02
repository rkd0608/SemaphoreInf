package appapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWindowLimiter(t *testing.T) {
	l := newWindowLimiter(time.Minute)
	now := time.Now()
	for i := range 3 {
		if !l.allow("k", 3, now.Add(time.Duration(i)*time.Second)) {
			t.Fatalf("event %d refused inside the limit", i)
		}
	}
	if l.allow("k", 3, now.Add(10*time.Second)) {
		t.Fatal("fourth event in the window was allowed")
	}
	if !l.allow("other", 3, now) {
		t.Fatal("limits leaked across keys")
	}
	if !l.allow("k", 3, now.Add(61*time.Second)) {
		t.Fatal("window did not slide")
	}
}

func TestClientAddress(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.RemoteAddr = "10.0.0.5:4321"
	if got := clientAddress(r); got != "10.0.0.5" {
		t.Fatalf("socket peer = %q", got)
	}
	// The balancer appends the real peer; anything before it came from the client.
	r.Header.Add("X-Forwarded-For", "203.0.113.9, 198.51.100.7")
	if got := clientAddress(r); got != "198.51.100.7" {
		t.Fatalf("forwarded peer = %q", got)
	}
}

func TestPgHostedEmailCodeSignIn(t *testing.T) {
	store, _ := pilotTestStoreWithDSN(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0018_app_hosted_identity.sql",
		migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql",
		migrations+"0022_app_service_key_permissions.sql", migrations+"0020_app_invitation_lifecycle.sql",
		migrations+"0026_app_cli_auth.sql", migrations+"0055_cli_session_lifetime.sql",
		migrations+"0057_hosted_session_revocation.sql", migrations+"0058_cli_device_sign_in.sql"); err != nil {
		t.Fatal(err)
	}
	const clientID, clientSecret = "sema-fixture", "fixture-client-secret"
	api := httptest.NewUnstartedServer(nil)
	defer api.Close()
	origin := "https://" + api.Listener.Addr().String()
	provider, _ := startOIDCProvider(t, clientID, clientSecret, origin+oidcCallback)
	s, err := New(store, "admin-token-for-the-email-code-sign-in-test", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.enableHostedOrganizations(t.Context(), OIDCConfig{
		Issuer: provider.URL, Origin: origin, ClientID: clientID, ClientSecret: clientSecret,
		Connections: map[string]string{"email": "email"}, OpenSignup: true,
	}, bytes.Repeat([]byte{31}, 32), *provider.Client()); err != nil {
		t.Fatal(err)
	}
	api.Config.Handler = s.Handler()
	api.StartTLS()
	client := api.Client()
	post := func(path, requestOrigin string, cookie *http.Cookie, body any, status int) (*http.Response, map[string]any) {
		t.Helper()
		data, _ := json.Marshal(body)
		r, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, api.URL+path, bytes.NewReader(data))
		if requestOrigin != "" {
			r.Header.Set("Origin", requestOrigin)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var out envelope
		_ = json.NewDecoder(res.Body).Decode(&out)
		if res.StatusCode != status {
			t.Fatalf("POST %s returned %d (%s), want %d", path, res.StatusCode, out.Error, status)
		}
		got, _ := out.Data.(map[string]any)
		return res, got
	}

	// The console learns it should collect the code itself.
	res, err := client.Get(api.URL + "/v1/auth/providers")
	if err != nil {
		t.Fatal(err)
	}
	var offered envelope
	_ = json.NewDecoder(res.Body).Decode(&offered)
	_ = res.Body.Close()
	if offered.Data.(map[string]any)["emailCode"] != true {
		t.Fatalf("providers did not offer email codes: %v", offered.Data)
	}

	start := map[string]string{"email": "Ada@Example.test"}
	post(emailCodeStartPath, "", nil, start, http.StatusForbidden)
	post(emailCodeStartPath, "https://evil.test", nil, start, http.StatusForbidden)
	post(emailCodeStartPath, origin, nil, map[string]string{"email": "not-an-address"}, http.StatusBadRequest)
	post(emailCodeStartPath, origin, nil, map[string]any{"email": "ada@example.test", "extra": 1}, http.StatusBadRequest)
	if _, sent := post(emailCodeStartPath, origin, nil, start, http.StatusAccepted); sent["email"] != "ada@example.test" {
		t.Fatalf("start echoed %v", sent)
	}

	verify := func(code, ret string) map[string]string {
		return map[string]string{"email": "ada@example.test", "code": code, "return": ret}
	}
	post(emailCodeVerifyPath, "https://evil.test", nil, verify(fixtureEmailCode, "/"), http.StatusForbidden)
	post(emailCodeVerifyPath, origin, nil, verify("12ab", "/"), http.StatusBadRequest)
	post(emailCodeVerifyPath, origin, nil, verify("000000", "/"), http.StatusUnauthorized)
	res, done := post(emailCodeVerifyPath, origin, nil, verify(fixtureEmailCode, "/cli/authorize?code=ABCD-EFGH"), http.StatusOK)
	if done["return"] != "/cli/authorize?code=ABCD-EFGH" {
		t.Fatalf("verify returned %v, want the CLI approval page", done)
	}
	session := secureAuthCookie(t, res, sessionCookie)

	// The cookie is a normal console session: it creates the first organization.
	_, org := post("/v1/orgs", origin, session, map[string]string{"name": "Ada Labs"}, http.StatusCreated)
	if org["role"] != "owner" {
		t.Fatalf("email sign-up did not own its organization: %v", org)
	}
	if _, back := post(emailCodeVerifyPath, origin, nil, verify(fixtureEmailCode, "https://evil.test/x"), http.StatusOK); back["return"] != "/" {
		t.Fatalf("an off-site return was kept: %v", back)
	}

	// Tokens that fail verification never become sessions.
	for _, email := range []string{"unverified@example.test", "other@example.test"} {
		post(emailCodeStartPath, origin, nil, map[string]string{"email": email}, http.StatusAccepted)
		post(emailCodeVerifyPath, origin, nil, map[string]string{"email": email, "code": fixtureEmailCode}, http.StatusBadGateway)
	}

	// Each address gets a few codes and a few guesses per window.
	for range emailCodeSends - 1 {
		post(emailCodeStartPath, origin, nil, start, http.StatusAccepted)
	}
	post(emailCodeStartPath, origin, nil, start, http.StatusTooManyRequests)
	guess := map[string]string{"email": "guess@example.test", "code": "111111"}
	for range emailCodeTries {
		post(emailCodeVerifyPath, origin, nil, guess, http.StatusUnauthorized)
	}
	guess["code"] = fixtureEmailCode
	post(emailCodeVerifyPath, origin, nil, guess, http.StatusTooManyRequests)
}
