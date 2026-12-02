package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/semaphoreinf/platform/pkg/appauth"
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

// consoleAPI fakes the hosted API's device sign-in (ADR-098) and session routes.
type consoleAPI struct {
	t                 *testing.T
	token, device     string
	userCode          string
	pendingPolls      int
	slowDowns         int
	decision          atomic.Value // "", "approved", "denied", "expired"
	valid, failLogout atomic.Bool
	foreignPage       bool
	besidePage        bool // the API names its console host (api.* → console.*)
	label             atomic.Value
}

func (f *consoleAPI) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" {
		f.t.Error("authentication backchannel sent a query string or cookie")
	}
	reply := func(status int, data any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": status == http.StatusOK, "data": data})
	}
	origin := "https://" + r.Host
	switch r.Method + " " + r.URL.Path {
	case "POST " + appauth.CLIDevicePath:
		var start appauth.CLIDeviceStart
		if err := json.NewDecoder(r.Body).Decode(&start); err != nil || r.Header.Get("Authorization") != "" {
			reply(http.StatusBadRequest, nil)
			return
		}
		f.label.Store(start.Device)
		page := origin + appauth.ConsoleAuthorizePath
		if f.foreignPage {
			page = "https://phish.example.test" + appauth.ConsoleAuthorizePath
		}
		if f.besidePage {
			page = consoleOrigin(origin) + appauth.ConsoleAuthorizePath
		}
		reply(http.StatusOK, appauth.CLIDeviceGrant{
			DeviceCode: f.device, UserCode: f.userCode, VerificationURI: page,
			VerificationURIComplete: page + "?code=" + f.userCode, ExpiresAt: time.Now().Add(time.Minute), IntervalSeconds: 1,
		})
	case "POST " + appauth.CLIDeviceTokenPath:
		var poll appauth.CLIDevicePoll
		if err := json.NewDecoder(r.Body).Decode(&poll); err != nil || poll.DeviceCode != f.device {
			reply(http.StatusBadRequest, nil)
			return
		}
		if f.pendingPolls > 0 {
			f.pendingPolls--
			reply(http.StatusOK, map[string]string{"status": "pending"})
			return
		}
		if f.slowDowns > 0 {
			f.slowDowns--
			reply(http.StatusTooManyRequests, map[string]string{"status": "slow_down"})
			return
		}
		switch f.decision.Load() {
		case "denied":
			reply(http.StatusForbidden, map[string]string{"status": "denied"})
		case "expired":
			reply(http.StatusGone, map[string]string{"status": "expired"})
		default:
			f.valid.Store(true)
			reply(http.StatusOK, map[string]any{"status": "approved", "token": f.token, "expires_at": time.Now().Add(time.Hour)})
		}
	case "GET " + appauth.SessionPath:
		if r.Header.Get("Authorization") != "Bearer "+f.token || !f.valid.Load() {
			reply(http.StatusUnauthorized, nil)
			return
		}
		reply(http.StatusOK, map[string]string{"email": "pilot@example.test", "subject": "oid_pilot"})
	case "POST " + appauth.LogoutPath:
		if r.Header.Get("Authorization") != "Bearer "+f.token {
			f.t.Error("logout did not send the saved CLI credential")
			reply(http.StatusUnauthorized, nil)
			return
		}
		if f.failLogout.Load() {
			reply(http.StatusServiceUnavailable, nil)
			return
		}
		f.valid.Store(false)
		reply(http.StatusOK, nil)
	default:
		http.NotFound(w, r)
	}
}

func TestCLIAuthConsoleSignInAndCredentialLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	waits := 0
	devicePollWait = func(ctx context.Context, d time.Duration) error {
		waits++
		if d < time.Second {
			t.Errorf("polled after %v, sooner than the server's interval", d)
		}
		return ctx.Err()
	}
	t.Cleanup(func() { devicePollWait = sleepCtx })
	fake := &consoleAPI{t: t, token: appauth.CLITokenPrefix + oauth2.GenerateVerifier(), device: "dc_" + oauth2.GenerateVerifier(), userCode: "HJKD-QWPT", pendingPolls: 2, slowDowns: 1}
	api := httptest.NewTLSServer(http.HandlerFunc(fake.serve))
	defer api.Close()
	client := hostedHTTPClient()
	client.Transport = api.Client().Transport
	var opened []string
	open := func(_ context.Context, target string) error {
		opened = append(opened, target)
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
	if credentials.entries[api.URL] != fake.token || !fake.valid.Load() {
		t.Fatal("CLI did not save the session for the exact origin")
	}
	// The console page opens with the code; the terminal shows both, never the secret codes.
	if len(opened) != 1 || opened[0] != api.URL+appauth.ConsoleAuthorizePath+"?code=HJKD-QWPT" {
		t.Fatalf("opened %v", opened)
	}
	if !strings.Contains(stderr.String(), "HJKD-QWPT") || !strings.Contains(stderr.String(), api.URL+appauth.ConsoleAuthorizePath) {
		t.Fatalf("terminal did not show the code and page:\n%s", stderr.String())
	}
	if fake.label.Load() != runtime.GOOS+"/"+runtime.GOARCH {
		t.Fatalf("device label %v", fake.label.Load())
	}
	// Two pending polls and one slow-down: four waits, the slow-down one longer.
	if waits != 4 {
		t.Fatalf("%d waits", waits)
	}
	if err := run("whoami", api.URL); err != nil || !strings.Contains(stdout.String(), "pilot@example.test") {
		t.Fatalf("whoami failed: %v", err)
	}
	if err := run("whoami", "https://other.example.test"); !errors.Is(err, errNoCLICredential) {
		t.Fatalf("other origin reused the session: %v", err)
	}
	fake.failLogout.Store(true)
	if err := run("logout", api.URL); err == nil || credentials.entries[api.URL] != fake.token {
		t.Fatal("failed revocation did not preserve the local session for retry")
	}
	fake.failLogout.Store(false)
	if err := run("logout", api.URL); err != nil || fake.valid.Load() || credentials.entries[api.URL] != "" {
		t.Fatalf("logout did not revoke and remove the credential: %v", err)
	}
	credentials.saveErr = errors.New("fixture keyring write failed")
	if err := run("login", api.URL); !errors.Is(err, credentials.saveErr) || fake.valid.Load() {
		t.Fatalf("failed save left a live remote session: %v", err)
	}
	credentials.saveErr = nil
	if strings.Contains(stdout.String()+stderr.String(), fake.token) || strings.Contains(stdout.String()+stderr.String(), fake.device) {
		t.Fatal("CLI printed a credential or the polling code")
	}
	// No browser available (a remote shell): the page and code are printed and polling goes on.
	noBrowser := func(context.Context, string) error { return errors.New("no display") }
	if _, err := consoleCLILogin(ctx, api.URL, client, noBrowser, io.Discard, ""); err != nil {
		t.Fatalf("sign-in without a browser: %v", err)
	}
	for decision, want := range map[string]string{"denied": "denied in the console", "expired": "expired"} {
		fake.decision.Store(decision)
		if _, err := consoleCLILogin(ctx, api.URL, client, open, io.Discard, ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", decision, err)
		}
	}
	// A grant pointing the browser at another origin is refused before anything opens.
	fake.decision.Store("")
	fake.foreignPage = true
	before := len(opened)
	if _, err := consoleCLILogin(ctx, api.URL, client, open, io.Discard, ""); err == nil || len(opened) != before {
		t.Fatalf("followed a foreign approval page: %v", err)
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

// A split deployment: the CLI talks to api.*, and sign-in approval opens on console.* beside it.
func TestCLIAuthOpensTheConsoleHostBesideTheAPI(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	devicePollWait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	t.Cleanup(func() { devicePollWait = sleepCtx })
	for _, tt := range []struct {
		name    string
		foreign bool
	}{{"console host beside the API", false}, {"unrelated host", true}} {
		t.Run(tt.name, func(t *testing.T) {
			fake := &consoleAPI{t: t, token: appauth.CLITokenPrefix + oauth2.GenerateVerifier(), device: "dc_" + oauth2.GenerateVerifier(), userCode: "HJKD-QWPT", besidePage: !tt.foreign, foreignPage: tt.foreign}
			api := httptest.NewTLSServer(http.HandlerFunc(fake.serve))
			defer api.Close()
			// Every host dials the test server; its certificate is not for these names.
			transport := api.Client().Transport.(*http.Transport).Clone()
			transport.TLSClientConfig.InsecureSkipVerify = true
			transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, api.Listener.Addr().String())
			}
			client := hostedHTTPClient()
			client.Transport = transport
			var opened []string
			open := func(_ context.Context, target string) error { opened = append(opened, target); return nil }
			var stdout, stderr bytes.Buffer
			err := executeCLIAuth(ctx, "login", "https://api.example.test", client, fixtureCLICredentials{entries: map[string]string{}}, open, &stdout, &stderr, true, "")
			if tt.foreign {
				if err == nil || len(opened) != 0 {
					t.Fatalf("a page on an unrelated host was accepted: %v %v", err, opened)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(opened) != 1 || opened[0] != "https://console.example.test"+appauth.ConsoleAuthorizePath+"?code=HJKD-QWPT" {
				t.Fatalf("opened %v", opened)
			}
		})
	}
}
