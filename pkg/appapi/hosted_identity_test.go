package appapi

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5" //nolint:depguard // test fixture opens a private schema
	"golang.org/x/oauth2"

	"github.com/semaphoreinf/platform/pkg/appauth"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

const appCLIIdle, appCLIAbsolute = appdir.CLIIdle, appdir.CLIAbsolute

const fixtureEmailCode = "246810"

// hashedCredential is how the directory stores a session credential.
func hashedCredential(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:])
}

func TestPgHostedOIDCOrganizationSignIn(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql"); err != nil {
		t.Fatal(err)
	}
	localToken, _, err := store.IssueLocalIdentity(t.Context(), "local-owner", "pilot@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(t.Context(), migrations+"0018_app_hosted_identity.sql", migrations+"0018_app_hosted_identity.sql", migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql", migrations+"0020_app_invitation_lifecycle.sql", migrations+"0026_app_cli_auth.sql", migrations+"0026_app_cli_auth.sql", migrations+"0055_cli_session_lifetime.sql", migrations+"0057_hosted_session_revocation.sql", migrations+"0058_cli_device_sign_in.sql", migrations+"0055_cli_session_lifetime.sql", migrations+"0057_hosted_session_revocation.sql", migrations+"0058_cli_device_sign_in.sql"); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(t.Context()) }()
	const clientID, clientSecret = "sema-fixture", "fixture-client-secret"
	api := httptest.NewUnstartedServer(nil)
	defer api.Close()
	origin := "https://" + api.Listener.Addr().String()
	provider, exchanges := startOIDCProvider(t, clientID, clientSecret, origin+oidcCallback)
	s, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{29}, 32)
	if err := s.enableHostedOrganizations(t.Context(), OIDCConfig{
		Issuer: provider.URL, Origin: origin, ClientID: clientID, ClientSecret: clientSecret, PilotSubjects: []string{"pilot"},
	}, key, *provider.Client()); err != nil {
		t.Fatal(err)
	}
	api.Config.Handler = s.Handler()
	api.StartTLS()
	client := *api.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request := func(method, path, requestOrigin, bearer string, cookie *http.Cookie, body any, status int) (*http.Response, any) {
		t.Helper()
		var data []byte
		if body != nil {
			var err error
			data, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		r, err := http.NewRequestWithContext(t.Context(), method, api.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if requestOrigin != "" {
			r.Header.Set("Origin", requestOrigin)
		}
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != status {
			t.Fatalf("%s %s returned %d, want %d", method, strings.Split(path, "?")[0], res.StatusCode, status)
		}
		var result envelope
		if strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
			if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
		}
		return res, result.Data
	}
	authorizeFrom := func(path, subject, email, fault string) (*http.Cookie, string) {
		t.Helper()
		res, _ := request(http.MethodGet, path, "", "", nil, nil, http.StatusFound)
		cookie := secureAuthCookie(t, res, loginCookie)
		authorizeURL, err := res.Location()
		if err != nil || authorizeURL.String() == "" || !strings.HasPrefix(authorizeURL.String(), provider.URL+"/authorize?") {
			t.Fatal("login did not redirect to the configured authorization endpoint")
		}
		params := authorizeURL.Query()
		if params.Get("code_challenge_method") != "S256" || params.Get("nonce") == "" || params.Get("state") == "" {
			t.Fatal("login omitted S256, nonce or state")
		}
		params.Set("fixture_subject", subject)
		params.Set("fixture_email", email)
		params.Set("fixture_fault", fault)
		authorizeURL.RawQuery = params.Encode()
		browser := *provider.Client()
		browser.CheckRedirect = client.CheckRedirect
		res, err = browser.Get(authorizeURL.String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		callback, err := res.Location()
		if err != nil || res.StatusCode != http.StatusFound || callback.Host != api.Listener.Addr().String() {
			t.Fatal("provider did not redirect to the registered callback")
		}
		return cookie, callback.RequestURI()
	}
	authorize := func(subject, email, fault string) (*http.Cookie, string) {
		t.Helper()
		return authorizeFrom("/v1/auth/login", subject, email, fault)
	}
	complete := func(browser *http.Cookie, callback string) *http.Cookie {
		t.Helper()
		res, _ := request(http.MethodGet, callback, "", "", browser, nil, http.StatusSeeOther)
		// Plan 19: browser sign-in returns to the console at the origin's root, not to a JSON page.
		if res.Header.Get("Location") != "/" || res.Header.Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("callback redirected to %q, want the console root", res.Header.Get("Location"))
		}
		return secureAuthCookie(t, res, sessionCookie)
	}
	identity := func(cookie *http.Cookie) map[string]any {
		t.Helper()
		_, result := request(http.MethodGet, hostedSessionPath, "", "", cookie, nil, http.StatusOK)
		return result.(map[string]any)
	}
	request(http.MethodPost, "/v1/operator/local-identities", "", admin, nil, nil, http.StatusNotFound)
	request(http.MethodGet, "/v1/orgs", "", localToken, nil, nil, http.StatusUnauthorized)
	if _, err := store.CreateOrganization(t.Context(), localToken, "Local team"); err != nil {
		t.Fatalf("migrated local credential: %v", err)
	}

	browser, callback := authorize("pilot", "Pilot@example.test", "")
	request(http.MethodGet, callback, "", "", &http.Cookie{Name: loginCookie, Value: "other-browser"}, nil, http.StatusUnauthorized)
	request(http.MethodGet, callback+"&state=duplicate", "", "", browser, nil, http.StatusUnauthorized)
	if exchanges.Load() != 0 {
		t.Fatal("invalid browser or state reached token exchange")
	}
	pilot := complete(browser, callback)
	request(http.MethodGet, callback, "", "", browser, nil, http.StatusUnauthorized)
	if exchanges.Load() != 1 {
		t.Fatal("callback replay reached token exchange")
	}
	pilotID := identity(pilot)
	if pilotID["subject"] == "local-owner" || pilotID["email"] != "pilot@example.test" {
		t.Fatalf("wrong identity projection: %v", pilotID)
	}
	name := map[string]string{"name": "Hosted pilot"}
	request(http.MethodPost, "/v1/orgs", "", "", pilot, name, http.StatusForbidden)
	request(http.MethodPost, "/v1/orgs", "https://other.test", "", pilot, name, http.StatusForbidden)
	_, result := request(http.MethodPost, "/v1/orgs", origin, "", pilot, name, http.StatusCreated)
	org := result.(map[string]any)
	if org["role"] != "owner" {
		t.Fatalf("eligible pilot did not become the first owner: %v", org)
	}
	root := "/v1/orgs/" + org["id"].(string)
	request(http.MethodGet, root+"/members", "", s.hosted.credential(pilot.Value), nil, nil, http.StatusUnauthorized)

	// ADR-098: the CLI signs in by a code approved in the console; no local listener.
	_, started := request(http.MethodPost, appauth.CLIDevicePath, "", "", nil, appauth.CLIDeviceStart{Device: "build box"}, http.StatusOK)
	grant := started.(map[string]any)
	deviceCode, userCode := grant["device_code"].(string), grant["user_code"].(string)
	if !appauth.ValidDeviceCode(deviceCode) || len(userCode) != 9 ||
		grant["verification_uri_complete"] != origin+appauth.ConsoleAuthorizePath+"?code="+userCode {
		t.Fatalf("device grant %v", grant)
	}
	request(http.MethodPost, appauth.CLIDevicePath, "", "", nil, appauth.CLIDeviceStart{Device: "bad;label"}, http.StatusBadRequest)
	poll := appauth.CLIDevicePoll{DeviceCode: deviceCode}
	_, pending := request(http.MethodPost, appauth.CLIDeviceTokenPath, "", "", nil, poll, http.StatusOK)
	if pending.(map[string]any)["status"] != "pending" {
		t.Fatalf("pending poll %v", pending)
	}
	request(http.MethodPost, appauth.CLIDeviceTokenPath, "", "", nil, poll, http.StatusTooManyRequests)
	// Seeing and deciding need the browser session; a bearer token or another origin is refused.
	request(http.MethodGet, appauth.CLIDevicePath+"?code="+userCode, "", "", nil, nil, http.StatusUnauthorized)
	_, shown := request(http.MethodGet, appauth.CLIDevicePath+"?code="+strings.ToLower(userCode), "", "", pilot, nil, http.StatusOK)
	if shown.(map[string]any)["label"] != "build box" || shown.(map[string]any)["user_code"] != userCode {
		t.Fatalf("pending request %v", shown)
	}
	decision := appauth.CLIDeviceDecision{UserCode: userCode, Approve: true}
	request(http.MethodPost, appauth.CLIDeviceDecidePath, "https://other.test", "", pilot, decision, http.StatusForbidden)
	request(http.MethodPost, appauth.CLIDeviceDecidePath, origin, s.hosted.credential(pilot.Value), nil, decision, http.StatusForbidden)
	request(http.MethodPost, appauth.CLIDeviceDecidePath, origin, "", pilot, decision, http.StatusOK)
	request(http.MethodPost, appauth.CLIDeviceDecidePath, origin, "", pilot, decision, http.StatusNotFound)
	if _, err := db.Exec(t.Context(), "UPDATE app_cli_device_logins SET last_poll_at=clock_timestamp()-interval '1 minute'"); err != nil {
		t.Fatal(err)
	}
	_, approved := request(http.MethodPost, appauth.CLIDeviceTokenPath, "", "", nil, poll, http.StatusOK)
	deviceToken, _ := approved.(map[string]any)["token"].(string)
	if !appauth.ValidCLIToken(deviceToken) {
		t.Fatalf("approved poll %v", approved)
	}
	_, deviceIdentity := request(http.MethodGet, hostedSessionPath, "", deviceToken, nil, nil, http.StatusOK)
	if deviceIdentity.(map[string]any)["subject"] != pilotID["subject"] {
		t.Fatal("the device session is not the approver's")
	}
	if _, err := db.Exec(t.Context(), "UPDATE app_cli_device_logins SET last_poll_at=clock_timestamp()-interval '1 minute'"); err != nil {
		t.Fatal(err)
	}
	request(http.MethodPost, appauth.CLIDeviceTokenPath, "", "", nil, poll, http.StatusGone)
	request(http.MethodPost, appauth.LogoutPath, "", deviceToken, nil, nil, http.StatusOK)
	// Sign-in returns to the console page that asked, never off this origin or into the API.
	for target, want := range map[string]string{
		appauth.ConsoleAuthorizePath + "?code=" + userCode: appauth.ConsoleAuthorizePath + "?code=" + userCode,
		"//evil.test/x": "/", "https://evil.test/": "/", "/v1/orgs": "/",
	} {
		returning, back := authorizeFrom("/v1/auth/login?return="+url.QueryEscape(target), "pilot", "pilot@example.test", "")
		res, _ := request(http.MethodGet, back, "", "", returning, nil, http.StatusSeeOther)
		if res.Header.Get("Location") != want {
			t.Fatalf("return %q went to %q, want %q", target, res.Header.Get("Location"), want)
		}
	}

	const cliRedirect = "http://127.0.0.1:42310/callback"
	verifier, cliState := oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	paramsCLI := url.Values{
		"redirect_uri": {"http://127.0.0.1.attacker.test:42310/callback"},
		"state":        {cliState}, "code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)}, "code_challenge_method": {"S256"},
	}
	request(http.MethodGet, appauth.CLILoginPath+"?"+paramsCLI.Encode(), "", "", nil, nil, http.StatusBadRequest)
	paramsCLI.Set("redirect_uri", cliRedirect)
	loginCLI := appauth.CLILoginPath + "?" + paramsCLI.Encode()
	request(http.MethodGet, loginCLI+"&state="+cliState, "", "", nil, nil, http.StatusBadRequest)
	deniedBrowser, deniedCallback := authorizeFrom(loginCLI, "pilot", "pilot@example.test", "")
	denial, err := url.Parse(deniedCallback)
	if err != nil {
		t.Fatal(err)
	}
	denialQuery := denial.Query()
	denialQuery.Del("code")
	denialQuery.Set("error", "access_denied")
	denialQuery.Set("error_description", "private provider detail")
	denial.RawQuery = denialQuery.Encode()
	deniedReply, _ := request(http.MethodGet, denial.RequestURI(), "", "", deniedBrowser, nil, http.StatusSeeOther)
	deniedLocation, err := deniedReply.Location()
	if err != nil || deniedLocation.Query().Get("state") != cliState ||
		deniedLocation.Query().Get("error") != appauth.CLISignInDenied || len(deniedLocation.Query()) != 2 {
		t.Fatal("CLI denial did not return a bounded result to the original listener")
	}
	cliCode := func() string {
		t.Helper()
		cookie, callback := authorizeFrom(loginCLI, "pilot", "pilot@example.test", "")
		res, _ := request(http.MethodGet, callback, "", "", cookie, nil, http.StatusSeeOther)
		loc, err := res.Location()
		if err != nil || !strings.HasPrefix(loc.String(), cliRedirect+"?") || loc.Query().Get("state") != cliState ||
			!appauth.ValidNonce(loc.Query().Get("code")) || len(loc.Query()) != 2 || res.Header.Get("Referrer-Policy") != "no-referrer" {
			t.Fatal("CLI callback did not issue a code to the bound loopback listener")
		}
		for _, c := range res.Cookies() {
			if c.Name == sessionCookie {
				t.Fatal("CLI callback issued a browser session")
			}
		}
		request(http.MethodGet, callback, "", "", cookie, nil, http.StatusUnauthorized)
		return loc.Query().Get("code")
	}
	code := cliCode()
	badVerifier := appauth.CLIExchange{Code: code, Verifier: oauth2.GenerateVerifier(), RedirectURI: cliRedirect}
	request(http.MethodPost, appauth.CLIExchangePath, "", "", nil, badVerifier, http.StatusUnauthorized)
	wrongLoopback := appauth.CLIExchange{Code: code, Verifier: verifier, RedirectURI: "http://127.0.0.1:42311/callback"}
	request(http.MethodPost, appauth.CLIExchangePath, "", "", nil, wrongLoopback, http.StatusUnauthorized)
	// A device label outside the ADR-097 form is refused before the code is spent.
	badDevice := appauth.CLIExchange{Code: code, Verifier: verifier, RedirectURI: cliRedirect, Device: "bad\nlabel"}
	request(http.MethodPost, appauth.CLIExchangePath, "", "", nil, badDevice, http.StatusBadRequest)
	boundExchange := appauth.CLIExchange{Code: code, Verifier: verifier, RedirectURI: cliRedirect, Device: "work laptop"}
	cliReply, cliData := request(http.MethodPost, appauth.CLIExchangePath, "", "", nil, boundExchange, http.StatusOK)
	token, ok := cliData.(map[string]any)["token"].(string)
	if !ok || !appauth.ValidCLIToken(token) || cliReply.Header.Get("Cache-Control") != "no-store" || len(cliReply.Cookies()) != 0 {
		t.Fatal("invalid CLI token response")
	}
	request(http.MethodPost, appauth.CLIExchangePath, "", "", nil, boundExchange, http.StatusUnauthorized)
	_, listed := request(http.MethodGet, appauth.SessionsPath, "", token, nil, nil, http.StatusOK)
	rows, _ := listed.([]any)
	labelled := 0
	for _, row := range rows {
		if session := row.(map[string]any); session["current"] == true && session["kind"] == "cli" && session["label"] == "work laptop" {
			labelled++
		}
	}
	if labelled != 1 {
		t.Fatalf("CLI session list %v", listed)
	}
	_, cliIdentity := request(http.MethodGet, hostedSessionPath, "", token, nil, nil, http.StatusOK)
	if cliIdentity.(map[string]any)["subject"] != pilotID["subject"] {
		t.Fatal("CLI session did not resolve the existing provider identity")
	}
	// A CLI session lasts while it is used (ADR-092): idle expiry renews, the absolute cap does not.
	expires, _ := time.Parse(time.RFC3339Nano, cliData.(map[string]any)["expires_at"].(string))
	if left := time.Until(expires); left < appCLIIdle-time.Minute || left > appCLIIdle+time.Minute {
		t.Fatalf("CLI session expires in %s, want the %s idle window", left, appCLIIdle)
	}
	var kind string
	var absolute time.Time
	hash := hashedCredential(s.hosted.cliCredential(token))
	if err := db.QueryRow(t.Context(), "SELECT kind,absolute_expires_at FROM app_hosted_human_sessions WHERE token_hash=$1", hash).
		Scan(&kind, &absolute); err != nil || kind != "cli" || time.Until(absolute) < appCLIAbsolute-time.Hour {
		t.Fatalf("CLI session row: %q %s %v", kind, absolute, err)
	}
	if _, err := db.Exec(t.Context(), "UPDATE app_hosted_human_sessions SET expires_at=clock_timestamp()+interval '1 hour' WHERE token_hash=$1", hash); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, hostedSessionPath, "", token, nil, nil, http.StatusOK)
	if err := db.QueryRow(t.Context(), "SELECT expires_at FROM app_hosted_human_sessions WHERE token_hash=$1", hash).Scan(&expires); err != nil ||
		time.Until(expires) < appCLIIdle-time.Minute {
		t.Fatalf("a used CLI session was not renewed: %s %v", expires, err)
	}
	if _, err := db.Exec(t.Context(), "UPDATE app_hosted_human_sessions SET expires_at=clock_timestamp()+interval '1 hour', absolute_expires_at=clock_timestamp()+interval '2 hours' WHERE token_hash=$1", hash); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, hostedSessionPath, "", token, nil, nil, http.StatusOK)
	if err := db.QueryRow(t.Context(), "SELECT expires_at FROM app_hosted_human_sessions WHERE token_hash=$1", hash).Scan(&expires); err != nil ||
		time.Until(expires) > 2*time.Hour+time.Minute {
		t.Fatalf("renewal passed the absolute cap: %s %v", expires, err)
	}
	if _, err := db.Exec(t.Context(), "UPDATE app_hosted_human_sessions SET expires_at=clock_timestamp()-interval '1 second' WHERE token_hash=$1", hash); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, hostedSessionPath, "", token, nil, nil, http.StatusUnauthorized)
	if _, err := db.Exec(t.Context(), "UPDATE app_hosted_human_sessions SET expires_at=clock_timestamp()+interval '1 hour' WHERE token_hash=$1", hash); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, hostedSessionPath, "", s.hosted.cliCredential(token), nil, nil, http.StatusUnauthorized)
	request(http.MethodGet, hostedSessionPath, "", "", &http.Cookie{Name: sessionCookie, Value: token}, nil, http.StatusUnauthorized)
	request(http.MethodPatch, root, "", token, nil, map[string]string{"name": "Renamed by CLI"}, http.StatusOK)
	request(http.MethodPost, appauth.LogoutPath, "", token, pilot, nil, http.StatusOK)
	request(http.MethodGet, hostedSessionPath, "", token, nil, nil, http.StatusUnauthorized)
	request(http.MethodGet, root+"/members", "", token, nil, nil, http.StatusUnauthorized)
	identity(pilot)
	boundExchange.Code = cliCode()
	if _, err := db.Exec(t.Context(), "UPDATE app_cli_login_codes SET expires_at=clock_timestamp()-interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	request(http.MethodPost, appauth.CLIExchangePath, "", "", nil, boundExchange, http.StatusUnauthorized)
	boundExchange.Code = cliCode()
	updatedPilotBrowser, updatedPilotCallback := authorize("pilot", "updated-pilot@example.test", "")
	updatedPilot := complete(updatedPilotBrowser, updatedPilotCallback)
	_, cliData = request(http.MethodPost, appauth.CLIExchangePath, "", "", nil, boundExchange, http.StatusOK)
	updatedToken := cliData.(map[string]any)["token"].(string)
	_, cliIdentity = request(http.MethodGet, hostedSessionPath, "", updatedToken, nil, nil, http.StatusOK)
	if cliIdentity.(map[string]any)["subject"] != pilotID["subject"] || cliIdentity.(map[string]any)["email"] != "updated-pilot@example.test" {
		t.Fatal("redeeming a CLI code overwrote newer verified identity information")
	}
	request(http.MethodPost, appauth.LogoutPath, "", updatedToken, nil, nil, http.StatusOK)
	request(http.MethodPost, appauth.LogoutPath, origin, "", updatedPilot, nil, http.StatusOK)

	browser, callback = authorize("member", "pilot@example.test", "")
	member := complete(browser, callback)
	memberID := identity(member)
	if memberID["subject"] == pilotID["subject"] {
		t.Fatal("two provider subjects sharing an email were linked")
	}
	request(http.MethodPost, "/v1/orgs", origin, "", member, name, http.StatusForbidden)
	// Open sign-up: a newcomer who is not a listed pilot creates and owns an organization.
	s.hosted.openSignup = true
	newcomer := complete(authorize("newcomer", "newcomer@example.test", ""))
	_, opened := request(http.MethodPost, "/v1/orgs", origin, "", newcomer, map[string]string{"name": "Newcomer"}, http.StatusCreated)
	if own, _ := opened.(map[string]any); own["role"] != "owner" {
		t.Fatalf("open sign-up did not make the newcomer the owner: %v", opened)
	}
	s.hosted.openSignup = false
	request(http.MethodPost, "/v1/orgs", origin, "", member, name, http.StatusForbidden)
	request(http.MethodGet, root+"/members", "", "", member, nil, http.StatusNotFound)
	_, result = request(http.MethodPost, root+"/invitations", origin, "", pilot,
		map[string]string{"email": "pilot@example.test", "role": "viewer"}, http.StatusCreated)
	request(http.MethodPost, root+"/invitations/redeem", origin, "", member,
		map[string]any{"token": result.(map[string]any)["token"]}, http.StatusOK)
	request(http.MethodPost, root+"/ownership-transfer", origin, "", pilot,
		map[string]any{"subject": memberID["subject"]}, http.StatusOK)
	request(http.MethodGet, root+"/members", "", "", member, nil, http.StatusOK)

	browser, callback = authorize("member", "member@example.test", "")
	if got := identity(complete(browser, callback)); got["subject"] != memberID["subject"] || got["email"] != "member@example.test" {
		t.Fatalf("email change changed the internal subject: %v", got)
	}
	browser, callback = authorize("pilot", "pilot@example.test", "")
	_, otherCallback := authorize("pilot", "pilot@example.test", "")
	bound, err := url.Parse(callback)
	if err != nil {
		t.Fatal(err)
	}
	other, err := url.Parse(otherCallback)
	if err != nil {
		t.Fatal(err)
	}
	params := bound.Query()
	params.Set("code", other.Query().Get("code"))
	bound.RawQuery = params.Encode()
	request(http.MethodGet, bound.RequestURI(), "", "", browser, nil, http.StatusUnauthorized)
	for _, fault := range []string{"nonce", "unverified-email", "audience", "multi-audience", "issuer", "expired", "signature"} {
		browser, callback := authorize("pilot", "pilot@example.test", fault)
		res, _ := request(http.MethodGet, callback, "", "", browser, nil, http.StatusUnauthorized)
		for _, cookie := range res.Cookies() {
			if cookie.Name == sessionCookie {
				t.Fatalf("%s returned a session cookie", fault)
			}
		}
	}
	browser, callback = authorize("pilot", "pilot@example.test", "")
	if _, err := db.Exec(t.Context(), "UPDATE app_oidc_logins SET expires_at=clock_timestamp()-interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, callback, "", "", browser, nil, http.StatusUnauthorized)
	request(http.MethodPost, "/v1/auth/logout", "https://other.test", "", pilot, nil, http.StatusForbidden)
	identity(pilot)
	res, _ := request(http.MethodPost, "/v1/auth/logout", origin, "", pilot, nil, http.StatusOK)
	if cookies := res.Cookies(); len(cookies) != 1 || cookies[0].Name != sessionCookie || cookies[0].MaxAge >= 0 {
		t.Fatal("logout did not clear the browser session cookie")
	}
	request(http.MethodGet, hostedSessionPath, "", "", pilot, nil, http.StatusUnauthorized)
	if _, err := db.Exec(t.Context(), "UPDATE app_hosted_human_sessions SET expires_at=clock_timestamp()-interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, hostedSessionPath, "", "", member, nil, http.StatusUnauthorized)
}

func secureAuthCookie(t *testing.T, res *http.Response, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range res.Cookies() {
		if cookie.Name == name && cookie.Value != "" && cookie.Secure && cookie.HttpOnly && cookie.Path == "/" &&
			cookie.Domain == "" && cookie.SameSite == http.SameSiteLaxMode && cookie.MaxAge > 0 &&
			res.Header.Get("Cache-Control") == "no-store" {
			return cookie
		}
	}
	t.Fatalf("missing secure %s cookie", name)
	return nil
}

func startOIDCProvider(t *testing.T, clientID, clientSecret, redirectURI string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	type codeGrant struct{ subject, email, nonce, challenge, fault string }
	grants := map[string]codeGrant{}
	var mu sync.Mutex
	var exchanges atomic.Int32
	provider := httptest.NewUnstartedServer(nil)
	issuer := "https://" + provider.Listener.Addr().String()
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, payload any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	}
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
			"token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"}, "code_challenge_methods_supported": []string{"S256"},
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "fixture", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("redirect_uri") != redirectURI || q.Get("client_id") != clientID || q.Get("response_type") != "code" ||
			q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("nonce") == "" {
			http.Error(w, "invalid authorization request", http.StatusBadRequest)
			return
		}
		code := rand.Text()
		mu.Lock()
		grants[code] = codeGrant{q.Get("fixture_subject"), q.Get("fixture_email"), q.Get("nonce"), q.Get("code_challenge"), q.Get("fixture_fault")}
		mu.Unlock()
		callback := url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {issuer}}
		http.Redirect(w, r, redirectURI+"?"+callback.Encode(), http.StatusFound)
	})
	sign := func(claims map[string]any) (string, error) {
		payload, _ := json.Marshal(claims)
		token := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"fixture"}`)) + "." + base64.RawURLEncoding.EncodeToString(payload)
		digest := sha256.Sum256([]byte(token))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		return token + "." + base64.RawURLEncoding.EncodeToString(sig), err
	}
	// Auth0's passwordless API: every address gets fixtureEmailCode; "unverified@" addresses
	// come back with email_verified false and "other@" with another address.
	mux.HandleFunc("POST /passwordless/start", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["client_id"] != clientID || body["client_secret"] != clientSecret ||
			body["connection"] != "email" || body["send"] != "code" || body["email"] == "" {
			http.Error(w, "invalid passwordless start", http.StatusBadRequest)
			return
		}
		write(w, map[string]any{"email": body["email"]})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		exchanges.Add(1)
		if err := r.ParseForm(); err == nil && r.PostForm.Get("grant_type") == passwordlessGrant {
			f := r.PostForm
			if f.Get("client_id") != clientID || f.Get("client_secret") != clientSecret || f.Get("realm") != "email" {
				http.Error(w, "invalid passwordless token request", http.StatusBadRequest)
				return
			}
			if f.Get("otp") != fixtureEmailCode {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "Wrong email or verification code."})
				return
			}
			now, email := time.Now(), f.Get("username")
			claims := map[string]any{
				"iss": issuer, "sub": "email|" + email, "aud": clientID, "iat": now.Unix(), "exp": now.Add(time.Minute).Unix(),
				"email": email, "email_verified": !strings.HasPrefix(email, "unverified@"),
			}
			if strings.HasPrefix(email, "other@") {
				claims["email"] = "someone-else@example.test"
			}
			token, err := sign(claims)
			if err != nil {
				http.Error(w, "could not sign fixture token", http.StatusInternalServerError)
				return
			}
			write(w, map[string]string{"token_type": "Bearer", "access_token": "fixture-access", "id_token": token})
			return
		}
		id, secret, ok := r.BasicAuth()
		if err := r.ParseForm(); err != nil || !ok || id != clientID || secret != clientSecret ||
			r.PostForm.Get("redirect_uri") != redirectURI || r.PostForm.Get("grant_type") != "authorization_code" {
			http.Error(w, "invalid token request", http.StatusBadRequest)
			return
		}
		code := r.PostForm.Get("code")
		mu.Lock()
		grant, exists := grants[code]
		delete(grants, code)
		mu.Unlock()
		if !exists || oauth2.S256ChallengeFromVerifier(r.PostForm.Get("code_verifier")) != grant.challenge {
			http.Error(w, "invalid code or verifier", http.StatusBadRequest)
			return
		}
		now := time.Now()
		claims := map[string]any{
			"iss": issuer, "sub": grant.subject, "aud": clientID, "iat": now.Unix(), "exp": now.Add(time.Minute).Unix(),
			"nonce": grant.nonce, "email": grant.email, "email_verified": true,
		}
		switch grant.fault {
		case "nonce":
			claims["nonce"] = "other-nonce"
		case "unverified-email":
			claims["email_verified"] = false
		case "audience":
			claims["aud"] = "other-client"
		case "multi-audience":
			claims["aud"] = []string{clientID, "other-client"}
			claims["azp"] = clientID
		case "issuer":
			claims["iss"] = "https://other.test"
		case "expired":
			claims["exp"] = now.Add(-time.Minute).Unix()
		}
		payload, _ := json.Marshal(claims)
		token := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"fixture"}`)) + "." + base64.RawURLEncoding.EncodeToString(payload)
		digest := sha256.Sum256([]byte(token))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if err != nil {
			http.Error(w, "could not sign fixture token", http.StatusInternalServerError)
			return
		}
		if grant.fault == "signature" {
			sig[0] ^= 1
		}
		write(w, map[string]string{"token_type": "Bearer", "access_token": "fixture-access", "id_token": token + "." + base64.RawURLEncoding.EncodeToString(sig)})
	})
	provider.Config.Handler = mux
	provider.StartTLS()
	t.Cleanup(provider.Close)
	return provider, &exchanges
}
