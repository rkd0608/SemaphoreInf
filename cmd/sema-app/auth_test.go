package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appauth"
	"golang.org/x/oauth2"
)

type fixtureCLICredentials struct {
	entries map[string]string
	saveErr error
}

func (f fixtureCLICredentials) load(_ context.Context, origin string) (string, error) {
	if token, ok := f.entries[origin]; ok {
		return token, nil
	}
	return "", errNoCLICredential
}

func (f fixtureCLICredentials) save(_ context.Context, origin, token string) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	f.entries[origin] = token
	return nil
}

func (f fixtureCLICredentials) remove(_ context.Context, origin string) error {
	delete(f.entries, origin)
	return nil
}

func TestCLIAuthBrowserAndCredentialLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	code, token := oauth2.GenerateVerifier(), appauth.CLITokenPrefix+oauth2.GenerateVerifier()
	var attempt atomic.Pointer[url.URL]
	var valid, failLogout atomic.Bool
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" {
			t.Error("authentication backchannel sent a query string or cookie")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST " + appauth.CLIExchangePath:
			var exchange appauth.CLIExchange
			q := attempt.Load().Query()
			if err := json.NewDecoder(r.Body).Decode(&exchange); err != nil || exchange.Code != code ||
				exchange.RedirectURI != q.Get("redirect_uri") || oauth2.S256ChallengeFromVerifier(exchange.Verifier) != q.Get("code_challenge") ||
				exchange.Device != runtime.GOOS+"/"+runtime.GOARCH ||
				r.Header.Get("Authorization") != "" {
				t.Error("invalid CLI code exchange")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			valid.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": appauth.CLISession{Token: token, ExpiresAt: time.Now().Add(time.Minute)}})
		case "GET " + appauth.SessionPath:
			if r.Header.Get("Authorization") != "Bearer "+token || !valid.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"email": "pilot@example.test", "subject": "oid_pilot"}})
		case "POST " + appauth.LogoutPath:
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Error("logout did not send the saved CLI credential")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if failLogout.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			valid.Store(false)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	client := hostedHTTPClient()
	client.Transport = api.Client().Transport
	open := func(ctx context.Context, target string) error {
		u, err := url.Parse(target)
		if err != nil || u.Path != appauth.CLILoginPath || u.Scheme != "https" || u.Query().Get("code_challenge_method") != "S256" ||
			!appauth.LoopbackRedirect(u.Query().Get("redirect_uri")) || u.Query().Has("code_verifier") {
			t.Fatal("browser URL omitted loopback PKCE authorization parameters")
		}
		attempt.Store(u)
		callback := func(host, state string, status int) {
			t.Helper()
			q := url.Values{"state": {state}, "code": {code}}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.Query().Get("redirect_uri")+"?"+q.Encode(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if host != "" {
				req.Host = host
			}
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			_, _ = io.Copy(io.Discard, res.Body)
			if res.StatusCode != status || res.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("loopback callback returned %d, want %d", res.StatusCode, status)
			}
		}
		callback("unexpected.example.test", u.Query().Get("state"), http.StatusNotFound)
		callback("", oauth2.GenerateVerifier(), http.StatusBadRequest)
		callback("", u.Query().Get("state"), http.StatusOK)
		callback("", u.Query().Get("state"), http.StatusBadRequest)
		return nil
	}
	credentials := fixtureCLICredentials{entries: map[string]string{}}
	var stdout, stderr bytes.Buffer
	run := func(action, origin string) error {
		return executeCLIAuth(ctx, action, origin, client, credentials, open, &stdout, &stderr, true, "")
	}
	if err := run("login", api.URL); err != nil {
		t.Fatal(err)
	}
	if credentials.entries[api.URL] != token || !valid.Load() {
		t.Fatal("CLI did not save the session for the exact origin")
	}
	if err := run("whoami", api.URL); err != nil || !strings.Contains(stdout.String(), "pilot@example.test") {
		t.Fatalf("whoami failed: %v", err)
	}
	if err := run("whoami", "https://other.example.test"); !errors.Is(err, errNoCLICredential) {
		t.Fatalf("other origin reused the session: %v", err)
	}
	failLogout.Store(true)
	if err := run("logout", api.URL); err == nil || credentials.entries[api.URL] != token {
		t.Fatal("failed revocation did not preserve the local session for retry")
	}
	failLogout.Store(false)
	if err := run("logout", api.URL); err != nil || valid.Load() || credentials.entries[api.URL] != "" {
		t.Fatalf("logout did not revoke and remove the credential: %v", err)
	}
	credentials.saveErr = errors.New("fixture keyring write failed")
	if err := run("login", api.URL); !errors.Is(err, credentials.saveErr) || valid.Load() {
		t.Fatalf("failed save left a live remote session: %v", err)
	}
	if strings.Contains(stdout.String()+stderr.String(), token) || strings.Contains(stdout.String()+stderr.String(), code) {
		t.Fatal("CLI printed a credential or authorization code")
	}
	denied := func(ctx context.Context, target string) error {
		u, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		q := url.Values{"state": {u.Query().Get("state")}, "error": {appauth.CLISignInDenied}}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.Query().Get("redirect_uri")+"?"+q.Encode(), nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("denial callback returned %d", res.StatusCode)
		}
		return nil
	}
	if _, err := browserCLILogin(ctx, api.URL, client, denied, io.Discard, ""); err == nil || err.Error() != "browser sign-in was declined" || valid.Load() {
		t.Fatalf("browser denial did not end sign-in without a session: %v", err)
	}
}

func TestHostedCLIRefusesRedirect(t *testing.T) {
	var reached atomic.Bool
	foreign := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	defer foreign.Close()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, foreign.URL, http.StatusTemporaryRedirect)
	}))
	defer api.Close()
	client := hostedHTTPClient()
	client.Transport = api.Client().Transport
	token := appauth.CLITokenPrefix + oauth2.GenerateVerifier()
	if err := authRequest(t.Context(), client, http.MethodPost, api.URL+appauth.LogoutPath, token, nil, nil); err == nil || reached.Load() {
		t.Fatal("authenticated CLI request followed a redirect")
	}
}

func TestMacOSCLICredentialStore(t *testing.T) {
	origin := os.Getenv("SEMA_TEST_MACOS_CLI_CREDENTIAL_ORIGIN")
	if runtime.GOOS != "darwin" || origin == "" {
		t.Skip("requires an unlocked macOS Keychain and a disposable fixture origin")
	}
	if !appauth.HTTPSOrigin(origin) || !strings.HasSuffix(origin, ".example.test") {
		t.Fatal("credential fixture requires a disposable example.test origin")
	}
	store := osCLICredentials{}
	if _, err := store.load(t.Context(), origin); !errors.Is(err, errNoCLICredential) {
		t.Fatalf("credential fixture entry must be absent before testing: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := store.remove(ctx, origin); err != nil {
			t.Errorf("remove fixture credential: %v", err)
		}
		if _, err := store.load(ctx, origin); !errors.Is(err, errNoCLICredential) {
			t.Errorf("fixture credential absence unconfirmed: %v", err)
		}
	})
	for range 2 {
		token := appauth.CLITokenPrefix + oauth2.GenerateVerifier()
		if err := store.save(t.Context(), origin, token); err != nil {
			t.Fatal(err)
		}
		if got, err := store.load(t.Context(), origin); err != nil || got != token {
			t.Fatalf("credential round trip failed: %v", err)
		}
	}
}
