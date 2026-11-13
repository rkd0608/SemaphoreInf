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
	"strings"
	"unicode/utf8"

	"github.com/semaphoreinf/platform/pkg/appauth"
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
	app := flags.String("app", "", "app name allowed to reference the secret")
	spec := flags.String("spec", "", "spec file for deployment stage")
	imageProof := flags.String("image-proof", "", "exact registry document proof file for deployment stage")
	artifactID := flags.String("artifact", "", "reuse a verified artifact bundle for deployment stage")
	refs := flags.String("secret-versions", "", "comma-separated secret version IDs")
	idempotencyKey := flags.String("idempotency-key", "", "stable request key for a staged deployment or rollback")
	operation := flags.String("operation", "", "deployment operation ID")
	revision := flags.String("revision", "", "app revision ID")
	secretVersion := flags.String("version", "", "secret version ID to disable")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *artifactID != "" && (command != "deployment" || verb != "stage") {
		return errors.New("--artifact requires deployment stage")
	}
	base := strings.TrimRight(os.Getenv("SEMA_API_URL"), "/")
	if base == "" {
		return errors.New("SEMA_API_URL is required")
	}
	token := os.Getenv("SEMA_API_KEY")
	if command == "local-identity" {
		token = os.Getenv("SEMA_APP_ADMIN_TOKEN")
	}
	root := "/v1/orgs"
	if *org != "" {
		root += "/" + url.PathEscape(*org)
	} else if command != "local-identity" && (command != "org" || (verb != "create" && verb != "list")) {
		return errors.New("--org is required")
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
			return errors.New("--name is required")
		}
		method, path, body = "PATCH", root, map[string]string{"name": *name}
	case "org member-role":
		if *subject == "" || *role == "" {
			return errors.New("--subject and --role are required")
		}
		method, path, body = "PUT", root+"/members/"+url.PathEscape(*subject)+"/role", map[string]string{"role": *role}
	case "org member-remove":
		if *subject == "" {
			return errors.New("--subject is required")
		}
		method, path = "DELETE", root+"/members/"+url.PathEscape(*subject)
	case "org transfer-ownership":
		if *subject == "" {
			return errors.New("--subject is required")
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
		if *app == "" || *maxDuration < 0 || *maxDuration > 86400 {
			return errors.New("session grant requires --app and an optional --max-duration-s from 1 to 86400")
		}
		method, path = "POST", root+"/apps/"+url.PathEscape(*app)+"/session-grants"
		body = map[string]int{"max_duration_s": *maxDuration}
	case "org-key list":
		method, path = "GET", root+"/keys"
	case "org-key revoke":
		if *keyID == "" {
			return errors.New("--key is required")
		}
		method, path = "DELETE", root+"/keys/"+url.PathEscape(*keyID)
	case "org-secret create":
		if *app == "" || *name == "" {
			return errors.New("--app and --name are required")
		}
		const maxValue = 16 << 10
		value, err := io.ReadAll(io.LimitReader(os.Stdin, maxValue+1))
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
			return errors.New("--app and --version are required")
		}
		method, path = "POST", root+"/apps/"+url.PathEscape(*app)+"/secret-versions/"+url.PathEscape(*secretVersion)+"/disable"
	case "deployment stage":
		if *spec == "" || *idempotencyKey == "" {
			return errors.New("--spec and --idempotency-key are required")
		}
		data, err := os.ReadFile(*spec)
		if err != nil {
			return err
		}
		var parsed struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil || parsed.Name == "" {
			return errors.New("spec must be JSON with a name")
		}
		payload := map[string]any{"spec": json.RawMessage(data)}
		if *artifactID != "" {
			payload["artifact_id"] = *artifactID
		}
		if err := addImageProof(payload, *imageProof); err != nil {
			return err
		}
		if *refs != "" {
			payload["secret_versions"] = strings.Split(*refs, ",")
		}
		method, path, body = "POST", root+"/apps/"+url.PathEscape(parsed.Name)+"/deployments", payload
	case "deployment list", "deployment status", "deployment cancel", "deployment promote", "deployment revision", "deployment rollback":
		if *app == "" {
			return errors.New("--app is required")
		}
		method, path = "GET", root+"/apps/"+url.PathEscape(*app)+"/deployments"
		switch verb {
		case "status", "cancel", "promote":
			if *operation == "" {
				return errors.New("--operation is required")
			}
			path += "/" + url.PathEscape(*operation)
			if verb != "status" {
				method, path = "POST", path+"/"+verb
			}
		case "revision", "rollback":
			if *revision == "" {
				return errors.New("--revision is required")
			}
			path = root + "/apps/" + url.PathEscape(*app) + "/revisions/" + url.PathEscape(*revision)
			if verb == "rollback" {
				if *idempotencyKey == "" {
					return errors.New("--idempotency-key is required")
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
	return callOrganizationAPI(method, base, path, token, body, *idempotencyKey, osCLICredentials{})
}

func callOrganizationAPI(method, base, path, token string, body any, idempotencyKey string, credentials cliCredentialStore) error {
	client, token, err := organizationAPIClient(context.Background(), base, token, credentials)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	return apiCallWithClient(client, method, base+path, token, body, idempotencyKey)
}

func organizationAPIClient(ctx context.Context, base, token string, credentials cliCredentialStore) (*http.Client, string, error) {
	u, err := url.Parse(base)
	if err == nil && net.ParseIP(u.Hostname()).IsLoopback() && (u.Scheme == "http" || token != "") {
		if token == "" {
			return nil, "", errors.New("SEMA_API_KEY is required for local organization commands")
		}
		client, err := localOrganizationHTTPClient(base)
		return client, token, err
	}
	if !appauth.HTTPSOrigin(base) {
		return nil, "", errors.New("organization commands require a hosted HTTPS origin or a numeric loopback SEMA_API_URL")
	}
	if token == "" {
		token, err = credentials.load(ctx, base)
		if err != nil {
			return nil, "", err
		}
	} else if !strings.HasPrefix(token, "svc_") {
		return nil, "", errors.New("hosted SEMA_API_KEY must be a scoped organization service key")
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
	defer proof.Close()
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
