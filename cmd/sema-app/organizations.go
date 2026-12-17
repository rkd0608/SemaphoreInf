package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/appauth"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func runOrganizationClient(command string, args []string) error {
	verb := args[0]
	flags := flag.NewFlagSet("sema-app "+command+" "+verb, flag.ContinueOnError)
	org := flags.String("org", "", "organization ID")
	name := flags.String("name", "", "organization, service key or secret name")
	subject := flags.String("subject", "", "local identity or organization member subject")
	email := flags.String("email", "", "local identity or invite email")
	role := flags.String("role", "", "invite or member role (invite default: viewer)")
	keyID := flags.String("key", "", "service key ID for revocation")
	scopes := flags.String("scopes", "", "comma-separated service key scopes")
	ttl := flags.Int("ttl-seconds", 0, "service key lifetime, default one day")
	maxDuration := flags.Int("max-duration-s", 0, "maximum connected session duration for a session grant")
	sessionID := flags.String("session", "", "session ID for termination")
	output := jsonOutputFlag(flags)
	var sessionEndWait time.Duration
	if command == "session" && verb == "end" {
		flags.DurationVar(&sessionEndWait, "wait", 0, "maximum wait for session and relay cleanup (e.g. 30s)")
	}
	app := flags.String("app", "", "app name allowed to reference the secret")
	spec := flags.String("spec", "", "spec file for deployment stage")
	imageProof := flags.String("image-proof", "", "exact registry document proof file for deployment stage")
	artifactID := flags.String("artifact", "", "deployment stage: the verified artifact bundle to bind (default: the one the spec's manifest pins)")
	refs := flags.String("secret-versions", "", "comma-separated secret version IDs")
	idempotencyKey := flags.String("idempotency-key", "", "stable request key for a staged deployment or rollback")
	operation := flags.String("operation", "", "deployment operation ID")
	revision := flags.String("revision", "", "app revision ID")
	secretVersion := flags.String("version", "", "secret version ID to disable")
	scopeFlagHelp(flags, orgActionFlags[command+" "+verb])
	if err := parseAutomationFlags(flags, args[1:]); err != nil {
		return err
	}
	if sessionEndWait < 0 {
		return usageError("--wait must be nonnegative")
	}
	if *artifactID != "" && (command != "deployment" || verb != "stage") {
		return usageError("--artifact requires deployment stage")
	}
	base := apiBase()
	if base == "" {
		return usageError("SEMA_API_URL is required (or sign in once with sema-app auth login)")
	}
	if command == "org" && verb == "use" {
		if flags.NArg() != 1 || *org != "" {
			return usageError("usage: sema-app org use ORG_ID")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return useOrg(ctx, base, flags.Arg(0), os.Stdout)
	}
	if command != "local-identity" && (command != "org" || (verb != "create" && verb != "list")) {
		*org = orgFor(*org, base)
	}
	if (command == "deployment" || command == "session" || command == "org-secret") && *app == "" {
		if project, found, err := workingProject(); err != nil {
			return err
		} else if found {
			*app = project.name
		}
	}
	token := os.Getenv("SEMA_API_KEY")
	if command == "local-identity" {
		token = os.Getenv("SEMA_APP_ADMIN_TOKEN")
	}
	root := "/v1/orgs"
	if *org != "" {
		root += "/" + url.PathEscape(*org)
	} else if command != "local-identity" && (command != "org" || (verb != "create" && verb != "list")) {
		return usageError("--org is required")
	}
	var method, path string
	var body any
	switch command + " " + verb {
	case "local-identity issue":
		method, path, body = "POST", "/v1/operator/local-identities", map[string]string{"subject": *subject, "email": *email}
	case "org create":
		method, path, body = "POST", "/v1/orgs", map[string]string{"name": *name}
	case "org list":
		method, path = "GET", "/v1/orgs"
	case "org members":
		method, path = "GET", root+"/members"
	case "org rename":
		if *name == "" {
			return usageError("--name is required")
		}
		method, path, body = "PATCH", root, map[string]string{"name": *name}
	case "org member-role":
		if *subject == "" || *role == "" {
			return usageError("--subject and --role are required")
		}
		method, path, body = "PUT", root+"/members/"+url.PathEscape(*subject)+"/role", map[string]string{"role": *role}
	case "org member-remove":
		if *subject == "" {
			return usageError("--subject is required")
		}
		method, path = "DELETE", root+"/members/"+url.PathEscape(*subject)
	case "org transfer-ownership":
		if *subject == "" {
			return usageError("--subject is required")
		}
		method, path, body = "POST", root+"/ownership-transfer", map[string]string{"subject": *subject}
	case "org audit":
		method, path = "GET", root+"/audit"
	case "org archive":
		method, path = "POST", root+"/archive"
	case "org archive-status":
		method, path = "GET", root+"/archive"
	case "invite create":
		if *role == "" {
			*role = "viewer"
		}
		method, path, body = "POST", root+"/invitations", map[string]string{"email": *email, "role": *role}
	case "invite redeem":
		method, path, body = "POST", root+"/invitations/redeem", map[string]string{"token": os.Getenv("SEMA_INVITE_TOKEN")}
	case "org-key create":
		method, path = "POST", root+"/keys"
		key := map[string]any{"name": *name, "scopes": strings.Split(*scopes, ","), "ttl_seconds": *ttl}
		if *app != "" {
			key["app"] = *app
		}
		body = key
	case "session grant":
		if !appspec.ValidName(*app) || *maxDuration < 0 || *maxDuration > 86400 || flags.NArg() != 0 {
			return usageError("session grant requires --app and an optional --max-duration-s from 1 to 86400")
		}
		method, path = "POST", root+"/apps/"+url.PathEscape(*app)+"/session-grants"
		body = map[string]int{"max_duration_s": *maxDuration}
	case "session end":
		if !appspec.ValidName(*app) || !appcontrol.ValidSessionID(*sessionID) || flags.NArg() != 0 {
			return usageError("session end requires --app and --session with a 32-character session ID")
		}
		method, path = "POST", root+"/apps/"+url.PathEscape(*app)+"/sessions/"+*sessionID+"/end"
	case "org-key list":
		method, path = "GET", root+"/keys"
	case "org-key revoke":
		if *keyID == "" {
			return usageError("--key is required")
		}
		method, path = "DELETE", root+"/keys/"+url.PathEscape(*keyID)
	case "org-secret create":
		if *app == "" || *name == "" {
			return usageError("--app and --name are required")
		}
		const maxValue = 16 << 10
		value, err := readSecretValue(*name, maxValue)
		if err != nil {
			return err
		}
		if len(value) == 0 || len(value) > maxValue || !utf8.Valid(value) {
			return errors.New("read a UTF-8 secret value of 1 to 16384 bytes from stdin")
		}
		method, path = "POST", root+"/secrets/"+url.PathEscape(*name)+"/versions"
		body = map[string]string{"app": *app, "value": string(value)}
	case "org-secret disable":
		if *app == "" || *secretVersion == "" {
			return usageError("--app and --version are required")
		}
		method, path = "POST", root+"/apps/"+url.PathEscape(*app)+"/secret-versions/"+url.PathEscape(*secretVersion)+"/disable"
	case "deployment stage":
		if *spec == "" || *idempotencyKey == "" {
			return usageError("--spec and --idempotency-key are required")
		}
		data, err := os.ReadFile(*spec)
		if err != nil {
			return err
		}
		var parsed struct {
			Name      string                    `json:"name"`
			Artifacts *appspec.ArtifactManifest `json:"artifacts"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil || parsed.Name == "" {
			return usageError("spec must be JSON with a name")
		}
		payload := map[string]any{"spec": json.RawMessage(data)}
		resolved, err := stageArtifactID(*artifactID, parsed.Artifacts)
		if err != nil {
			return err
		}
		if resolved != "" {
			payload["artifact_id"] = resolved
		}
		if err := addImageProof(payload, *imageProof); err != nil {
			return err
		}
		if *refs != "" {
			payload["secret_versions"] = strings.Split(*refs, ",")
		}
		method, path, body = "POST", root+"/apps/"+url.PathEscape(parsed.Name)+"/deployments", payload
		*app = parsed.Name // the link names the staged app
	case "deployment list", "deployment status", "deployment cancel", "deployment promote", "deployment revision", "deployment rollback":
		if *app == "" {
			return usageError("--app is required")
		}
		method, path = "GET", root+"/apps/"+url.PathEscape(*app)+"/deployments"
		switch verb {
		case "status", "cancel", "promote":
			if *operation == "" {
				return usageError("--operation is required")
			}
			path += "/" + url.PathEscape(*operation)
			if verb != "status" {
				method, path = "POST", path+"/"+verb
			}
		case "revision", "rollback":
			if *revision == "" {
				return usageError("--revision is required")
			}
			path = root + "/apps/" + url.PathEscape(*app) + "/revisions/" + url.PathEscape(*revision)
			if verb == "rollback" {
				if *idempotencyKey == "" {
					return usageError("--idempotency-key is required")
				}
				method, path = "POST", path+"/rollback"
			}
		}
	default:
		return fmt.Errorf("unknown organization command %q", command+" "+verb)
	}
	if command == "local-identity" {
		if token == "" {
			return errors.New("SEMA_APP_ADMIN_TOKEN is required for local identity bootstrap")
		}
		return callLocalOrganizationAPI(method, base, path, token, body, *idempotencyKey)
	}
	if err := callOrganizationAPI(method, base, path, token, body, orgAPIOptions{
		json: *output, deploymentStatus: command == "deployment" && verb == "status",
		sessionEndWait: sessionEndWait, idempotencyKey: *idempotencyKey, screen: command + " " + verb,
		link: func(reply []byte) string { return consoleLink(base, command, verb, *org, *app, reply) },
	}, osCLICredentials{}); err != nil {
		return err
	}
	if command == "org" && verb == "create" && token == "" && orgFor("", base) == "" && appauth.HTTPSOrigin(base) {
		// A signed-in person's first organization becomes the default, so the next command
		// needs no --org. Failing to remember it does not undo the create.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		client := hostedHTTPClient()
		defer client.CloseIdleConnections()
		if err := rememberLogin(ctx, client, base, "", os.Stderr); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "warning: could not remember the new organization:", err)
		}
	}
	return nil
}

type orgAPIOptions struct {
	json, deploymentStatus bool
	// link names the console page for a successful reply (ADR-099); nil for none.
	link           func(reply []byte) string
	sessionEndWait time.Duration
	idempotencyKey string
	// screen names how a terminal shows the reply (screens.go); empty prints the JSON.
	screen string
}

func callOrganizationAPI(method, base, path, token string, body any, opts orgAPIOptions, credentials cliCredentialStore) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	timeout := opts.sessionEndWait
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client, token, err := organizationAPIClient(ctx, base, token, credentials)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	for {
		var data []byte
		if kind := completeCLIReportKind(method, path); kind != "" {
			data, err = requestCompleteCLIReport(ctx, client, base+path, token, kind)
		} else {
			data, err = requestCLIAPI(ctx, client, method, base+path, token, body, opts.idempotencyKey, true)
		}
		if err != nil {
			return err
		}
		if opts.json && !json.Valid(data) {
			return errors.New("organization API did not return JSON")
		}
		if opts.sessionEndWait > 0 {
			var receipt struct {
				Data struct {
					Phase string `json:"phase"`
				} `json:"data"`
			}
			if json.Unmarshal(data, &receipt) != nil || (receipt.Data.Phase != "ending" && receipt.Data.Phase != "ended") {
				return errors.New("organization API did not return a session end receipt")
			}
			if receipt.Data.Phase == "ending" {
				if err := waitForSessionEndPoll(ctx); err != nil {
					return err
				}
				continue
			}
		}
		if opts.link != nil {
			data = withConsoleLink(data, opts.link(data), opts.json, os.Stderr)
		}
		screen := opts.screen
		if opts.json {
			screen = ""
		}
		if err := printReply(os.Stdout, screen, data); err != nil {
			return err
		}
		if opts.deploymentStatus {
			var result struct {
				Data struct {
					State string `json:"state"`
				} `json:"data"`
			}
			if json.Unmarshal(data, &result) == nil && result.Data.State == "failed" {
				return errors.New("deployment operation failed")
			}
		}
		return nil
	}
}

func waitForSessionEndPoll(ctx context.Context) error {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for session end: %w", ctx.Err())
	}
}

// stageArtifactID is the artifact bundle a staged spec binds. A spec's pinned manifest names its
// bundle (uploaded or imported), so --artifact is needed only to check that it is that one; the API
// still verifies the bundle is complete before it stages the revision.
func stageArtifactID(flag string, manifest *appspec.ArtifactManifest) (string, error) {
	if manifest == nil {
		return flag, nil
	}
	id, err := manifest.Digest()
	if err != nil {
		return flag, nil // the API refuses an invalid manifest with its own reason
	}
	if flag != "" && flag != id {
		return "", usageError(fmt.Sprintf("--artifact %s is not the bundle the spec's artifact manifest pins (%s); drop --artifact to use the pinned one", flag, id))
	}
	return id, nil
}

func organizationAPIClient(ctx context.Context, base, token string, credentials cliCredentialStore) (*http.Client, string, error) {
	u, err := url.Parse(base)
	if err == nil && net.ParseIP(u.Hostname()).IsLoopback() && (u.Scheme == "http" || token != "") {
		if token == "" {
			return nil, "", fmt.Errorf("%w: SEMA_API_KEY is required for local organization commands", errNoOrganizationCredential)
		}
		client, err := localOrganizationHTTPClient(base)
		return client, token, err
	}
	if !appauth.HTTPSOrigin(base) {
		return nil, "", usageError("organization commands require a hosted HTTPS origin or a numeric loopback SEMA_API_URL")
	}
	if token == "" {
		token, err = credentials.load(ctx, base)
		if err != nil {
			return nil, "", err
		}
	} else if !strings.HasPrefix(token, "svc_") {
		return nil, "", fmt.Errorf("%w: hosted SEMA_API_KEY must be a scoped organization service key", errNoOrganizationCredential)
	}
	return hostedHTTPClient(), token, nil
}

func addImageProof(payload map[string]any, filename string) error {
	if filename == "" {
		return nil
	}
	raw, err := readImageProof(filename)
	if err != nil {
		return err
	}
	payload["image_proof"] = raw
	return nil
}

func readImageProof(filename string) (json.RawMessage, error) {
	proof, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer func() { _ = proof.Close() }()
	const maxProofBytes = 550 << 10
	raw, err := io.ReadAll(io.LimitReader(proof, maxProofBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxProofBytes || !json.Valid(raw) {
		return nil, errors.New("image proof must be bounded JSON")
	}
	return raw, nil
}

func callLocalOrganizationAPI(method, base, path, token string, body any, idempotencyKey string) error {
	client, err := localOrganizationHTTPClient(base)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	return apiCallWithClient(client, method, base+path, token, body, idempotencyKey)
}

func localOrganizationHTTPClient(base string) (*http.Client, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !net.ParseIP(u.Hostname()).IsLoopback() ||
		u.User != nil || u.Path != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("local organization commands require a numeric loopback SEMA_API_URL")
	}
	// Local credentials and write-only secret values must stay on the configured loopback origin.
	return &http.Client{
		Transport: &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// readSecretValue reads the secret from stdin: as typed with echo off when stdin is a
// terminal, otherwise exactly the bytes piped in, as before.
func readSecretValue(name string, limit int) ([]byte, error) {
	if term.IsTerminal(os.Stdin) {
		value, err := term.ReadHidden(os.Stdin, os.Stderr, "Value for "+name+" (hidden; or pipe it in): ", limit)
		return []byte(value), err
	}
	return io.ReadAll(io.LimitReader(os.Stdin, int64(limit)+1))
}
