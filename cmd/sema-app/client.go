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
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appsecret"
)

// Customer and operator CLI over the deploy API. Credentials come from the environment:
// SEMA_API_URL, SEMA_API_KEY (tenant), SEMA_APP_ADMIN_TOKEN (operator), SEMA_REGISTRY_TOKEN.
var clientCommands = map[string]bool{"app": true, "tenant": true, "agent-token": true}

func runClient(command string, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sema-app app deploy|list|status|logs|delete|usage, or sema-app tenant create")
	}
	verb := args[0]
	flags := flag.NewFlagSet("sema-app "+command+" "+verb, flag.ContinueOnError)
	spec := flags.String("spec", "", "app spec file to deploy")
	name := flags.String("name", "", "app or tenant name")
	server := flags.String("registry-server", "", "private registry host, e.g. ghcr.io")
	user := flags.String("registry-user", "", "private registry username (token from SEMA_REGISTRY_TOKEN)")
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
		if *server != "" {
			payload["registry_auth"] = appsecret.RegistryAuth{Server: *server, Username: *user, Token: os.Getenv("SEMA_REGISTRY_TOKEN")}
		}
		method, path, body = "PUT", "/v1/apps/"+parsed.Name, payload
	case "app list":
		method, path = "GET", "/v1/apps"
	case "app status":
		method, path = "GET", "/v1/apps/"+*name
	case "app logs":
		method, path = "GET", "/v1/apps/"+*name+"/logs"
	case "app delete":
		method, path = "DELETE", "/v1/apps/"+*name
	case "app usage":
		method, path = "GET", "/v1/usage"
	default:
		return fmt.Errorf("unknown command %q", command+" "+verb)
	}
	if token == "" {
		return errors.New("credentials missing: set SEMA_API_KEY (or SEMA_APP_ADMIN_TOKEN for tenant create)")
	}
	return apiCall(method, base+path, token, body)
}

func apiCall(method, url, token string, body any) error {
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
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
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
