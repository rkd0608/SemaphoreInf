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
		return usageError("usage: sema-app app|org|invite|org-key|org-secret|deployment|session <action>")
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
	worker := flags.String("worker", "", "app drain|replace: worker (allocation) ID")
	allowGap := flags.Bool("allow-gap", false, "app replace: accept a gap in service when scaling.max_replicas leaves no room for a second worker")
	after := flags.String("after", "", "next_after cursor for an organization app list or usage page")
	refs := flags.String("secret-versions", "", "comma-separated local secret version IDs")
	imageProof := flags.String("image-proof", "", "exact registry document proof file for organization deployment")
	artifactID := flags.String("artifact", "", "reuse a verified artifact bundle for organization deployment")
	follow := flags.Bool("follow", false, "app logs|deploy --org: stream the app's output live (Ctrl-C to stop)")
	var deleteWait time.Duration
	var deleteYes bool
	if command == "app" && verb == "delete" {
		flags.DurationVar(&deleteWait, "wait", 10*time.Minute, "app delete: how long to wait for confirmed retirement (0 returns after the request)")
		flags.BoolVar(&deleteYes, "yes", false, "app delete: delete without asking (required when not run in a terminal)")
	}
	followSince := flags.Int("since", 3600, "app logs --follow: first show the last this many seconds (0-3600)")
	textView := flags.Bool("text", false, "app diagnostics: plain text instead of JSON")
	windowFrom := flags.String("from", "", "app usage: settled export window start, RFC 3339 UTC (with --to)")
	windowTo := flags.String("to", "", "app usage: settled export window end, exclusive, RFC 3339 UTC (with --from)")
	exportCSV := flags.Bool("csv", false, "app usage: the settled export as CSV (needs --from and --to)")
	jsonOutput := jsonOutputFlag(flags)
	if command == "app" {
		scopeFlagHelp(flags, appActionFlags[verb])
	}
	if err := parseAutomationFlags(flags, args[1:]); err != nil {
		return err
	}
	base := apiBase()
	if base == "" {
		return usageError("SEMA_API_URL is required (or sign in once with sema-app auth login)")
	}
	if command == "app" {
		// Inside a project directory, app.json supplies --spec and --name (Plan 26 J2).
		project, found, err := workingProject()
		if err != nil {
			return err
		}
		applyAppDefaults(verb, spec, name, project, found)
		switch verb {
		case "deploy", "list", "status", "logs", "diagnostics", "usage", "pause", "resume", "suspend", "drain", "replace", "delete":
			*org = orgFor(*org, base)
		}
	}
	if *jsonOutput && (*textView || *exportCSV) {
		return usageError("--output json cannot be combined with --text or --csv")
	}
	followSet := false
	flags.Visit(func(f *flag.Flag) { followSet = followSet || f.Name == "since" })
	deployFollow := command == "app" && verb == "deploy" && *follow
	if (*follow || followSet) && command+" "+verb != "app logs" && !deployFollow {
		return usageError("--follow and --since apply to app logs and app deploy")
	}
	if deployFollow && *org == "" {
		return usageError("app deploy --follow requires --org")
	}
	if followSet && !*follow {
		return usageError("--since needs --follow")
	}
	if *followSince < 0 || *followSince > 3600 {
		return usageError("--since must be 0 to 3600 seconds")
	}
	if *textView && command+" "+verb != "app diagnostics" {
		return usageError("--text applies only to app diagnostics")
	}
	exportWindow := *windowFrom != "" || *windowTo != ""
	if (exportWindow || *exportCSV) && command+" "+verb != "app usage" {
		return usageError("--from, --to and --csv apply only to app usage")
	}
	if exportWindow || *exportCSV {
		if *windowFrom == "" || *windowTo == "" || *org == "" {
			return usageError("the usage export needs --org, --from and --to")
		}
		for _, value := range []string{*windowFrom, *windowTo} {
			if _, err := time.Parse(time.RFC3339Nano, value); err != nil || !strings.HasSuffix(value, "Z") {
				return fmt.Errorf("%q is not an RFC 3339 UTC timestamp ending in Z", value)
			}
		}
		if *after != "" {
			return usageError("--after pages usage; the export window takes no cursor")
		}
	}
	token := os.Getenv("SEMA_API_KEY")
	var method, path string
	var body any
	var orgRoot string
	if *org != "" {
		switch command + " " + verb {
		case "app deploy", "app list", "app status", "app logs", "app diagnostics", "app usage", "app pause", "app resume", "app suspend", "app drain", "app replace", "app delete":
			orgRoot = "/v1/orgs/" + url.PathEscape(*org)
		default:
			return usageError("--org is unsupported for this command")
		}
	}
	if *worker != "" && (command != "app" || (verb != "drain" && verb != "replace")) {
		return usageError("--worker applies only to app drain and app replace")
	}
	if *after != "" && (orgRoot == "" || (verb != "list" && verb != "usage") || (verb == "usage" && *name != "")) {
		return usageError("--after requires app list --org or app usage --org without --name")
	}
	if *refs != "" && (*org == "" || verb != "deploy") {
		return usageError("--secret-versions requires app deploy --org")
	}
	if *imageProof != "" && (orgRoot == "" || verb != "deploy") {
		return usageError("--image-proof requires app deploy --org")
	}
	if *artifactID != "" && (orgRoot == "" || command != "app" || verb != "deploy") {
		return usageError("--artifact requires app deploy --org")
	}
	switch command + " " + verb {
	case "tenant create":
		token, method, path, body = os.Getenv("SEMA_APP_ADMIN_TOKEN"), "POST", "/v1/tenants", map[string]string{"tenant": *name}
	case "agent-token create":
		token, method, path, body = os.Getenv("SEMA_APP_ADMIN_TOKEN"), "POST", "/v1/agent-tokens", map[string]string{"agent_id": *name}
	case "app deploy":
		if *spec == "" {
			return usageError("app deploy requires --spec")
		}
		data, err := os.ReadFile(*spec)
		if err != nil {
			return err
		}
		var parsed struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil || parsed.Name == "" {
			return usageError("spec must be JSON with a name")
		}
		payload := map[string]any{"spec": json.RawMessage(data)}
		if *org != "" {
			if *server != "" || *user != "" {
				return usageError("local organization deployments support prebuilt public CPU images")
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
			*name = parsed.Name // the link names the deployed app
			break
		}
		if *server != "" {
			payload["registry_auth"] = appsecret.RegistryAuth{Server: *server, Username: *user, Token: os.Getenv("SEMA_REGISTRY_TOKEN")}
		}
		method, path, body = "PUT", "/v1/apps/"+parsed.Name, payload
	case "app list":
		method, path = "GET", orgRoot+"/apps"
	case "app status":
		if *name == "" {
			return usageError("app status requires --name")
		}
		method, path = "GET", "/v1/apps/"+*name
		if *org != "" {
			path = orgRoot + "/apps/" + url.PathEscape(*name) + "?view=runtime"
		}
	case "app pause", "app resume", "app suspend":
		if *org == "" || *name == "" {
			return usageError("--org and --name are required")
		}
		method, path = "POST", orgRoot+"/apps/"+url.PathEscape(*name)+"/"+verb
	case "app drain", "app replace":
		if orgRoot == "" || *name == "" || *worker == "" {
			return usageError("app " + verb + " requires --org, --name and --worker")
		}
		method, path = "POST", orgRoot+"/workers/"+url.PathEscape(*worker)+"/"+verb+"?app="+url.QueryEscape(*name)
		if *allowGap {
			if verb != "replace" {
				return usageError("--allow-gap applies only to app replace")
			}
			path += "&allow_gap=true"
		}
	case "app logs":
		if *follow {
			if orgRoot == "" || *name == "" {
				return usageError("app logs --follow requires --org and --name")
			}
			return runFollowLogs(base, *org, *name, token, followOptions{since: *followSince, json: *jsonOutput, out: os.Stdout, errOut: os.Stderr})
		}
		method, path = "GET", "/v1/apps/"+*name+"/logs"
		if orgRoot != "" {
			if *name == "" {
				return usageError("--name is required for app logs --org")
			}
			path = orgRoot + "/apps/" + url.PathEscape(*name) + "/logs"
		}
	case "app diagnostics":
		// Platform events and failure reports (ADR-067); app output in them is marked untrusted.
		if orgRoot == "" || *name == "" {
			return usageError("app diagnostics requires --org and --name")
		}
		method, path = "GET", orgRoot+"/apps/"+url.PathEscape(*name)+"/diagnostics"
		if *textView {
			path += "?format=text"
		}
	case "app delete":
		if *name == "" {
			return usageError("app delete requires --name (or run it inside the app's project)")
		}
		if err := confirmAppDelete(*name, deleteYes, terminalDeletePrompt()); err != nil {
			return err
		}
		if orgRoot != "" {
			// An organization delete drains, then confirms retirement (Plan 26 J3c).
			if *name == "" {
				return usageError("app delete requires --name (or run it inside the app's project)")
			}
			return runOrgAppDelete(base, *org, *name, token, deleteWait, *jsonOutput, os.Stdout)
		}
		method, path = "DELETE", "/v1/apps/"+*name
	case "app usage":
		method, path = "GET", orgRoot+"/usage"
		if orgRoot != "" && exportWindow {
			// The settled export (OPS-01): whole sessions by end time in [from, to).
			query := url.Values{"from": {*windowFrom}, "to": {*windowTo}}
			if *name != "" {
				query.Set("app", *name)
			}
			path = orgRoot + "/usage/report"
			if *exportCSV {
				path += ".csv"
			}
			path += "?" + query.Encode()
		} else if orgRoot != "" && *name != "" {
			path += "?app=" + url.QueryEscape(*name)
		}
	default:
		return fmt.Errorf("unknown command %q", command+" "+verb)
	}
	if *org != "" {
		if *after != "" {
			path += "?after=" + url.QueryEscape(*after)
		}
		link := func(reply []byte) string { return consoleLink(base, command, verb, *org, *name, reply) }
		if *exportCSV {
			link = nil // the CSV is the whole output
		}
		if err := callOrganizationAPI(method, base, path, token, body, orgAPIOptions{json: *jsonOutput, link: link, screen: screenFor(command, verb, *exportCSV, *textView)}, osCLICredentials{}); err != nil {
			return err
		}
		if deployFollow {
			// Stream the new revision's start-up output through the same resumable log stream.
			return runFollowLogs(base, *org, *name, token, followOptions{since: *followSince, json: *jsonOutput, out: os.Stdout, errOut: os.Stderr})
		}
		return nil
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	data, err := requestCLIAPI(ctx, client, method, url, token, body, idempotencyKey, false)
	if data != nil {
		return errors.Join(err, printCLIResult(data))
	}
	return err
}

// errAPIUnreachable is a request that got no response; a caller may retry it.
var errAPIUnreachable = errors.New("could not reach the organization API")

func requestCLIAPI(ctx context.Context, client *http.Client, method, endpoint, token string, body any, idempotencyKey string, scoped bool) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		if !scoped {
			return nil, err
		}
		return nil, errors.New("invalid organization API URL")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		if !scoped {
			return nil, err
		}
		recordOrgAPIFailure("request", orgAPITransportClass(err), method, nil)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errAPIUnreachable
	}
	defer func() { _ = resp.Body.Close() }()
	if scoped && resp.StatusCode >= 300 {
		recordOrgAPIFailure("response", "http", method, resp)
		reason, code := apiErrorDetail(resp.Body)
		return nil, cliHTTPError{
			api: "organization API", status: resp.StatusCode, reason: reason, code: code, requestID: responseRequestID(resp),
			retryable: resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get("Retry-After") != "",
		}
	}
	// Twenty 64 KiB log tails can expand up to sixfold when JSON-escaped.
	const maxResponse = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		if scoped {
			recordOrgAPIFailure("body", orgAPITransportClass(err), method, resp)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("could not read the organization API response")
		}
		return nil, err
	}
	if len(data) > maxResponse {
		return nil, errors.New("API response exceeded the local CLI limit")
	}
	if resp.StatusCode >= 300 {
		return data, fmt.Errorf("api returned %s", resp.Status)
	}
	return data, nil
}

func printCLIResult(data []byte) error { return printCLIResultTo(os.Stdout, data) }

func printCLIResultTo(out io.Writer, data []byte) error {
	var pretty bytes.Buffer
	if json.Indent(&pretty, data, "", "  ") == nil {
		data = pretty.Bytes()
	}
	_, err := fmt.Fprintln(out, string(data))
	return err
}
