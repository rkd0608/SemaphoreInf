package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appauth"
	"golang.org/x/oauth2"
)

var errNoCLICredential = errors.New("no CLI session for this origin. Run sema-app auth login")

type cliCredentialStore interface {
	load(context.Context, string) (string, error)
	save(context.Context, string, string) error
	remove(context.Context, string) error
}

const cliAuthUsage = "usage: sema-app auth login [--device NAME]|logout|sessions [revoke ID|revoke --others] [--origin HTTPS_ORIGIN]"

func runCLIAuth(args []string) error {
	action, flagsArgs := "whoami", args[1:]
	if args[0] == "auth" {
		if len(args) < 2 || (args[1] != "login" && args[1] != "logout" && args[1] != "sessions") {
			return errors.New(cliAuthUsage)
		}
		action, flagsArgs = args[1], args[2:]
	}
	var sessions cliSessionsRequest
	if action == "sessions" && len(flagsArgs) > 0 && flagsArgs[0] == "revoke" {
		sessions.revoke, flagsArgs = true, flagsArgs[1:]
		if len(flagsArgs) > 0 && !strings.HasPrefix(flagsArgs[0], "-") {
			sessions.id, flagsArgs = flagsArgs[0], flagsArgs[1:]
		}
	}
	flags := flag.NewFlagSet("sema-app "+action, flag.ContinueOnError)
	origin := flags.String("origin", "", "hosted HTTPS origin (defaults to SEMA_API_URL)")
	device := flags.String("device", "", "login: a label for this session in `auth sessions` (default: this CLI's OS/architecture)")
	others := flags.Bool("others", false, "sessions revoke: end every session except this one")
	jsonOutput := jsonOutputFlag(flags)
	if err := parseAutomationFlags(flags, flagsArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *origin == "" {
		*origin = os.Getenv("SEMA_API_URL")
	}
	if flags.NArg() != 0 || !appauth.HTTPSOrigin(*origin) {
		return usageError("set --origin or SEMA_API_URL to an exact HTTPS origin")
	}
	sessions.others = *others
	if err := sessions.validate(action); err != nil {
		return err
	}
	if *device != "" && action != "login" {
		return usageError("--device applies to auth login only")
	}
	if *device != "" && !validDeviceLabel(*device) {
		return usageError("--device takes 1 to 64 letters, digits, spaces or ._/-")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if action != "whoami" {
		lock, err := lockCLIAuth(*origin)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	client := hostedHTTPClient()
	defer client.CloseIdleConnections()
	if action == "sessions" {
		return executeCLISessions(ctx, *origin, client, osCLICredentials{}, sessions, os.Stdout, *jsonOutput)
	}
	return executeCLIAuth(ctx, action, *origin, client, osCLICredentials{}, openCLIAuthBrowser, os.Stdout, os.Stderr, *jsonOutput, *device)
}

func executeCLIAuth(ctx context.Context, action, origin string, client *http.Client, credentials cliCredentialStore,
	openBrowser func(context.Context, string) error, stdout, stderr io.Writer, jsonOutput bool, device string) error {
	token, err := credentials.load(ctx, origin)
	if err != nil && !errors.Is(err, errNoCLICredential) {
		return err
	}
	switch action {
	case "login":
		fresh, err := browserCLILogin(ctx, origin, client, openBrowser, stderr, deviceLabel(device))
		if err != nil {
			return err
		}
		if err := credentials.save(ctx, origin, fresh); err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			return errors.Join(err, authRequest(cleanup, client, http.MethodPost, origin+appauth.LogoutPath, fresh, nil, nil))
		}
		if token != "" && token != fresh {
			if err := authRequest(ctx, client, http.MethodPost, origin+appauth.LogoutPath, token, nil, nil); err != nil {
				return fmt.Errorf("new CLI session saved but revoking the previous session failed: %w", err)
			}
		}
		if jsonOutput {
			return json.NewEncoder(stdout).Encode(map[string]string{"origin": origin, "status": "signed_in"})
		}
		_, err = fmt.Fprintln(stdout, "Signed in to", origin)
		return err
	case "logout":
		if token != "" {
			if err := authRequest(ctx, client, http.MethodPost, origin+appauth.LogoutPath, token, nil, nil); err != nil {
				return err
			}
			if err := credentials.remove(ctx, origin); err != nil {
				return err
			}
		}
		if jsonOutput {
			return json.NewEncoder(stdout).Encode(map[string]string{"origin": origin, "status": "signed_out"})
		}
		_, err = fmt.Fprintln(stdout, "Signed out of", origin)
		return err
	case "whoami":
		if token == "" {
			return errNoCLICredential
		}
		identity := struct {
			Origin  string `json:"origin"`
			Subject string `json:"subject"`
			Email   string `json:"email"`
		}{Origin: origin}
		if err := authRequest(ctx, client, http.MethodGet, origin+appauth.SessionPath, token, nil, &identity); err != nil {
			return err
		}
		if identity.Subject == "" || identity.Email == "" {
			return errors.New("hosted API returned an incomplete identity")
		}
		identity.Origin = origin
		return json.NewEncoder(stdout).Encode(identity)
	default:
		return errors.New("unknown CLI authentication action")
	}
}

func browserCLILogin(ctx context.Context, origin string, client *http.Client, openBrowser func(context.Context, string) error, stderr io.Writer, device string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("start CLI browser callback: %w", err)
	}
	host := listener.Addr().String()
	redirect := "http://" + host + appauth.CLICallbackPath
	state, verifier := oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	codes := make(chan string, 1)
	var accepted atomic.Bool
	server := &http.Server{
		ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second, MaxHeaderBytes: 8192,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			if r.Method != http.MethodGet || r.Host != host || r.URL.EscapedPath() != appauth.CLICallbackPath {
				http.NotFound(w, r)
				return
			}
			q, err := url.ParseQuery(r.URL.RawQuery)
			code := q.Get("code")
			authorized := len(q["code"]) == 1 && appauth.ValidNonce(code)
			denied := len(q["error"]) == 1 && q.Get("error") == appauth.CLISignInDenied
			if err != nil || len(q) != 2 || len(q["state"]) != 1 ||
				subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 || (!authorized && !denied) ||
				!accepted.CompareAndSwap(false, true) {
				http.Error(w, "Invalid sign-in callback", http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, "Return to the SemaphoreInf CLI to finish signing in.\n")
			_ = http.NewResponseController(w).Flush()
			codes <- code
		}),
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	defer server.Close()
	query := url.Values{"redirect_uri": {redirect}, "state": {state}, "code_challenge_method": {"S256"},
		"code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)}}
	loginURL := origin + appauth.CLILoginPath + "?" + query.Encode()
	if err := openBrowser(ctx, loginURL); err != nil {
		fmt.Fprintln(stderr, "Could not open your browser. Open this URL to sign in:")
	} else {
		fmt.Fprintln(stderr, "If your browser does not open, visit:")
	}
	fmt.Fprintln(stderr, loginURL)
	var code string
	select {
	case code = <-codes:
		if code == "" {
			return "", errors.New("browser sign-in was declined")
		}
	case <-ctx.Done():
		return "", fmt.Errorf("waiting for browser sign-in: %w", ctx.Err())
	case <-done:
		return "", errors.New("CLI browser callback stopped before sign-in")
	}
	var session appauth.CLISession
	if err := authRequest(ctx, client, http.MethodPost, origin+appauth.CLIExchangePath, "",
		appauth.CLIExchange{Code: code, Verifier: verifier, RedirectURI: redirect, Device: device}, &session); err != nil {
		return "", err
	}
	if !appauth.ValidCLIToken(session.Token) || !session.ExpiresAt.After(time.Now()) {
		return "", errors.New("hosted API returned an invalid CLI session")
	}
	return session.Token, nil
}

// openCLIAuthBrowser opens sign-in. BROWSER, when set, names an absolute program that receives
// the URL as its only argument, with no shell; the local stack uses it for a separate Chrome
// profile that trusts its test CA. Otherwise the system opener runs.
func openCLIAuthBrowser(ctx context.Context, target string) error {
	program := os.Getenv("BROWSER")
	if program != "" && !filepath.IsAbs(program) {
		return errors.New("BROWSER must be an absolute program path")
	}
	if program == "" {
		var err error
		if program, err = systemBrowserOpener(); err != nil {
			return err
		}
	}
	cmd := exec.CommandContext(ctx, program, target)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func systemBrowserOpener() (string, error) {
	switch runtime.GOOS {
	case "darwin":
		return "/usr/bin/open", nil
	case "linux":
		return "xdg-open", nil
	}
	return "", errors.New("automatic browser launch is unavailable")
}

func hostedHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func authRequest(ctx context.Context, client *http.Client, method, endpoint, token string, body, data any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return errors.New("invalid hosted authentication URL")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("could not reach the hosted authentication API")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return cliHTTPError{api: "hosted authentication API", status: resp.StatusCode}
	}
	if data != nil {
		envelope := struct {
			Data any `json:"data"`
		}{Data: data}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAuthResponse+1))
		if err != nil || len(raw) > maxAuthResponse || json.Unmarshal(raw, &envelope) != nil {
			return errors.New("invalid response from the hosted authentication API")
		}
	}
	return nil
}
