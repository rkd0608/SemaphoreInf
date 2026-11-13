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
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appsecret"
)

// Customer and operator CLI over the deploy API. Hosted organization commands can use a
// saved human session or a service key from the environment.
var clientCommands = map[string]bool{
	"app": true, "tenant": true, "agent-token": true,
	"local-identity": true, "org": true, "invite": true, "org-key": true, "org-secret": true, "deployment": true,
	"session": true,
}

func runClient(command string, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sema-app app|tenant|local-identity|org|invite|org-key|org-secret|deployment|session <action>")
	}
	switch command {
	case "local-identity", "org", "invite", "org-key", "org-secret", "deployment", "session":
		return runOrganizationClient(command, args)
	}
	verb := args[0]
	if command == "app" {
		switch verb {
		case "run":
			return runLocalApp(args[1:])
		case "test":
			return runAppTest(args[1:], os.Stdout)
		}
	}
	flags := flag.NewFlagSet("sema-app "+command+" "+verb, flag.ContinueOnError)
	spec := flags.String("spec", "", "app spec file to deploy")
	name := flags.String("name", "", "app or tenant name")
	server := flags.String("registry-server", "", "private registry host, e.g. ghcr.io")
	user := flags.String("registry-user", "", "private registry username (token from SEMA_REGISTRY_TOKEN)")
	org := flags.String("org", "", "organization ID for scoped app commands")
	after := flags.String("after", "", "next_after cursor for an organization app list or usage page")
	refs := flags.String("secret-versions", "", "comma-separated local secret version IDs")
	imageProof := flags.String("image-proof", "", "exact registry document proof file for organization deployment")
	artifactID := flags.String("artifact", "", "reuse a verified artifact bundle for organization deployment")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	base := strings.TrimRight(os.Getenv("SEMA_API_URL"), "/")
	if base == "" {
		return errors.New("SEMA_API_URL is required")
	}
	token := os.Getenv("SEMA_API_KEY")
	var method, path string
	var body any
	var orgRoot string
	if *org != "" {
		switch command + " " + verb {
		case "app deploy", "app list", "app status", "app logs", "app usage", "app pause", "app resume", "app suspend":
			orgRoot = "/v1/orgs/" + url.PathEscape(*org)
		default:
			return errors.New("--org is unsupported for this command")
		}
	}
	if *after != "" && (orgRoot == "" || (verb != "list" && verb != "usage") || (verb == "usage" && *name != "")) {
		return errors.New("--after requires app list --org or app usage --org without --name")
	}
	if *refs != "" && (*org == "" || verb != "deploy") {
		return errors.New("--secret-versions requires app deploy --org")
	}
	if *imageProof != "" && (orgRoot == "" || verb != "deploy") {
		return errors.New("--image-proof requires app deploy --org")
	}
	if *artifactID != "" && (orgRoot == "" || command != "app" || verb != "deploy") {
		return errors.New("--artifact requires app deploy --org")
	}
	switch command + " " + verb {
	case "tenant create":
		token, method, path, body = os.Getenv("SEMA_APP_ADMIN_TOKEN"), "POST", "/v1/tenants", map[string]string{"tenant": *name}
	case "agent-token create":
		token, method, path, body = os.Getenv("SEMA_APP_ADMIN_TOKEN"), "POST", "/v1/agent-tokens", map[string]string{"agent_id": *name}
	case "app deploy":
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
		if *org != "" {
			if *server != "" || *user != "" {
				return errors.New("local organization deployments support prebuilt public CPU images")
			}
			if *refs != "" {
				payload["secret_versions"] = strings.Split(*refs, ",")
			}
			if *artifactID != "" {
				payload["artifact_id"] = *artifactID
			}
			if err := addImageProof(payload, *imageProof); err != nil {
				return err
			}
			method, path, body = "PUT", orgRoot+"/apps/"+url.PathEscape(parsed.Name), payload
			break
		}
		if *server != "" {
			payload["registry_auth"] = appsecret.RegistryAuth{Server: *server, Username: *user, Token: os.Getenv("SEMA_REGISTRY_TOKEN")}
		}
		method, path, body = "PUT", "/v1/apps/"+parsed.Name, payload
	case "app list":
		method, path = "GET", orgRoot+"/apps"
	case "app status":
		method, path = "GET", "/v1/apps/"+*name
		if *org != "" {
			path = orgRoot + "/apps/" + url.PathEscape(*name)
		}
	case "app pause", "app resume", "app suspend":
		if *org == "" || *name == "" {
			return errors.New("--org and --name are required")
		}
		method, path = "POST", orgRoot+"/apps/"+url.PathEscape(*name)+"/"+verb
	case "app logs":
		method, path = "GET", "/v1/apps/"+*name+"/logs"
		if orgRoot != "" {
			if *name == "" {
				return errors.New("--name is required for app logs --org")
			}
			path = orgRoot + "/apps/" + url.PathEscape(*name) + "/logs"
		}
	case "app delete":
		method, path = "DELETE", "/v1/apps/"+*name
	case "app usage":
		method, path = "GET", orgRoot+"/usage"
		if orgRoot != "" && *name != "" {
			path += "?app=" + url.QueryEscape(*name)
		}
	default:
		return fmt.Errorf("unknown command %q", command+" "+verb)
	}
	if *org != "" {
		if *after != "" {
			path += "?after=" + url.QueryEscape(*after)
		}
		return callOrganizationAPI(method, base, path, token, body, "", osCLICredentials{})
	}
	if token == "" {
		return errors.New("credentials missing: set SEMA_API_KEY (or SEMA_APP_ADMIN_TOKEN for tenant create)")
	}
	return apiCall(method, base+path, token, body)
}

func apiCall(method, url, token string, body any) error {
	return apiCallWithClient(http.DefaultClient, method, url, token, body, "")
}

func apiCallWithClient(client *http.Client, method, url, token string, body any, idempotencyKey string) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	// Twenty 64 KiB log tails can expand up to sixfold when JSON-escaped.
	const maxResponse = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return err
	}
	if len(data) > maxResponse {
		return errors.New("API response exceeded the local CLI limit")
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, data, "", "  ") == nil {
		data = pretty.Bytes()
	}
	fmt.Println(string(data))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("api returned %s", resp.Status)
	}
	return nil
}
