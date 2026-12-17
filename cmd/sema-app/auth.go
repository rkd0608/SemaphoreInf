package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/appauth"
)

var errNoCLICredential = errors.New("no CLI session for this origin. Run sema-app auth login")

type cliCredentialStore interface {
	load(context.Context, string) (string, error)
	save(context.Context, string, string) error
	remove(context.Context, string) error
}

const cliAuthUsage = "usage: sema-app auth login [--device NAME] [--org ORG_ID]|logout|sessions [revoke ID|revoke --others] [--origin HTTPS_ORIGIN]"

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
	name := "sema-app auth " + action
	switch action {
	case "whoami":
		name = "sema-app whoami"
	case "sessions":
		name = "sema-app auth sessions [revoke ID]"
	}
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	origin := flags.String("origin", "", "hosted HTTPS origin (defaults to SEMA_API_URL, then the remembered origin)")
	orgChoice := flags.String("org", "", "login: the organization to use by default (default: your only one, or your previous choice)")
	device := flags.String("device", "", "login: a label for this session in sema-app auth sessions (default: this CLI's OS/architecture)")
	others := flags.Bool("others", false, "sessions revoke: end every session except this one")
	jsonOutput := jsonOutputFlag(flags)
	scopeFlagHelp(flags, authActionFlags[action])
	if err := parseAutomationFlags(flags, flagsArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *origin == "" {
		*origin = apiBase()
	}
	*origin = strings.TrimRight(*origin, "/")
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
	if *orgChoice != "" && action != "login" {
		return usageError("--org applies to auth login only")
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
		defer func() { _ = lock.Close() }()
	}
	client := hostedHTTPClient()
	defer client.CloseIdleConnections()
	if action == "sessions" {
		return executeCLISessions(ctx, *origin, client, osCLICredentials{}, sessions, os.Stdout, *jsonOutput)
	}
	if err := executeCLIAuth(ctx, action, *origin, client, osCLICredentials{}, openCLIAuthBrowser, os.Stdout, os.Stderr, *jsonOutput, *device); err != nil {
		return err
	}
	switch action {
	case "login":
		// Signed in: remember the origin and organization so later commands need no flags.
		if err := rememberLogin(ctx, client, *origin, *orgChoice, os.Stderr); err != nil {
			return fmt.Errorf("signed in, but could not remember your organization: %w", err)
		}
	case "logout":
		if err := forgetLoginOrg(*origin); err != nil {
			return err
		}
	}
	return nil
}

func executeCLIAuth(ctx context.Context, action, origin string, client *http.Client, credentials cliCredentialStore,
	openBrowser func(context.Context, string) error, stdout, stderr io.Writer, jsonOutput bool, device string,
) error {
	token, err := credentials.load(ctx, origin)
	if err != nil && !errors.Is(err, errNoCLICredential) {
		return err
	}
	switch action {
	case "login":
		fresh, err := consoleCLILogin(ctx, origin, client, openBrowser, stderr, deviceLabel(device))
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
		if m := writerMode(stdout); m.Interactive {
			_, err = fmt.Fprintln(stdout, m.Glyph(term.GlyphDone)+" "+m.Paint(term.ToneText, "Signed in to ")+m.Bold(hostOf(origin))+"\n"+m.Next("sema-app init my-app", "start here"))
			return err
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
		if m := writerMode(stdout); m.Interactive {
			_, err = fmt.Fprintln(stdout, m.Glyph(term.GlyphDone)+" "+m.Paint(term.ToneText, "Signed out of ")+m.Bold(hostOf(origin))+"  "+
				m.Paint(term.ToneDim, m.Text("· this device's session ended"))+"\n"+m.Next("sema-app auth login", "sign back in"))
			return err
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
			Org     string `json:"org,omitempty"`
		}{Origin: origin}
		if err := authRequest(ctx, client, http.MethodGet, origin+appauth.SessionPath, token, nil, &identity); err != nil {
			return err
		}
		if identity.Subject == "" || identity.Email == "" {
			return errors.New("hosted API returned an incomplete identity")
		}
		identity.Origin = origin
		identity.Org = defaultOrg("", os.Getenv("SEMA_ORG"), origin, currentCLIContext())
		if m := writerMode(stdout); m.Interactive && !jsonOutput {
			_, err := fmt.Fprintln(stdout, whoamiCard(m, origin, identity.Email, identity.Subject, identity.Org))
			return err
		}
		return json.NewEncoder(stdout).Encode(identity)
	default:
		return errors.New("unknown CLI authentication action")
	}
}

// consoleCLILogin signs the CLI in through the console (ADR-098): it asks the API for a short
// code, opens the console's approval page when it can and always prints it, then polls until
// a signed-in person approves or denies it there. Nothing listens on this machine, so it works
// over a remote shell. It returns the new CLI token.
func consoleCLILogin(ctx context.Context, origin string, client *http.Client, openBrowser func(context.Context, string) error, stderr io.Writer, device string) (string, error) {
	var grant appauth.CLIDeviceGrant
	if err := authRequest(ctx, client, http.MethodPost, origin+appauth.CLIDevicePath, "", appauth.CLIDeviceStart{Device: device}, &grant); err != nil {
		return "", err
	}
	// The approval page is on the API's own host or on its console host beside it.
	page := origin + appauth.ConsoleAuthorizePath
	if beside := consoleOrigin(origin) + appauth.ConsoleAuthorizePath; grant.VerificationURI == beside {
		page = beside
	}
	if !appauth.ValidDeviceCode(grant.DeviceCode) || grant.VerificationURI != page ||
		!strings.HasPrefix(grant.VerificationURIComplete, page+"?code=") || len(grant.UserCode) != 9 ||
		grant.IntervalSeconds < 1 || grant.IntervalSeconds > 60 || !grant.ExpiresAt.After(time.Now()) {
		return "", errors.New("hosted API returned an invalid sign-in code")
	}
	ctx, cancel := context.WithDeadline(ctx, grant.ExpiresAt.Add(time.Minute))
	defer cancel()
	// Terminal notes: a failed write must not stop the sign-in.
	m := writerMode(stderr)
	opened := openBrowser(ctx, grant.VerificationURIComplete) == nil
	if m.Interactive {
		printLoginPrompt(m, stderr, page, grant.UserCode, opened)
		waiting := m.Spin(stderr, "waiting for approval · Ctrl-C to cancel")
		defer waiting.Stop("")
	} else {
		_, _ = fmt.Fprintf(stderr, "To sign in, open %s and confirm the code %s\n", page, grant.UserCode)
		if !opened {
			_, _ = fmt.Fprintln(stderr, "(Could not open a browser here: open the page on any device where you can sign in.)")
		}
		_, _ = fmt.Fprintln(stderr, "Waiting for approval in the console…")
	}
	interval := time.Duration(grant.IntervalSeconds) * time.Second
	for {
		if err := devicePollWait(ctx, interval); err != nil {
			return "", fmt.Errorf("waiting for approval in the console: %w", err)
		}
		var result struct {
			Status    string    `json:"status"`
			Token     string    `json:"token"`
			ExpiresAt time.Time `json:"expires_at"`
		}
		err := authRequest(ctx, client, http.MethodPost, origin+appauth.CLIDeviceTokenPath, "", appauth.CLIDevicePoll{DeviceCode: grant.DeviceCode}, &result)
		var status cliHTTPError
		switch {
		case errors.As(err, &status) && status.status == http.StatusTooManyRequests:
			interval += 5 * time.Second // slow_down: the server's interval was not respected
		case errors.As(err, &status) && status.status == http.StatusForbidden:
			return "", errors.New("sign-in was denied in the console")
		case errors.As(err, &status) && status.status == http.StatusGone:
			return "", errors.New("the sign-in code expired or was already used; run sema-app auth login again")
		case err != nil && ctx.Err() == nil && !errors.As(err, &status):
			// A dropped connection: keep polling until the code expires.
		case err != nil:
			return "", err
		case result.Status == "approved":
			if !appauth.ValidCLIToken(result.Token) || !result.ExpiresAt.After(time.Now()) {
				return "", errors.New("hosted API returned an invalid CLI session")
			}
			return result.Token, nil
		case result.Status != "pending":
			return "", errors.New("hosted API returned an unknown sign-in status")
		}
	}
}

// devicePollWait waits between sign-in polls; tests replace it.
var devicePollWait = sleepCtx

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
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
		Transport:     hostedTransport,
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
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		reason, code := apiErrorDetail(resp.Body)
		return cliHTTPError{api: "hosted authentication API", status: resp.StatusCode, reason: reason, code: code, requestID: responseRequestID(resp)}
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
